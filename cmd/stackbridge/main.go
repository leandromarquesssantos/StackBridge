package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"stackbridge/internal/llm"
	"stackbridge/internal/store"
	"stackbridge/internal/taxonomy"
	"stackbridge/internal/web"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	if err := run(logger); err != nil {
		logger.Error("stackbridge terminated with error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	defaultPort := envOrDefault("PORT", "8080")
	defaultDB := envOrDefault("DB_PATH", "stackbridge.db")
	defaultSkills := envOrDefault("SKILLS_PATH", "skills.json")

	port := flag.String("port", defaultPort, "HTTP listen port (env: PORT)")
	dbPath := flag.String("db", defaultDB, "SQLite database file path (env: DB_PATH)")
	skillsPath := flag.String("skills", defaultSkills, "Path to skills.json taxonomy file (env: SKILLS_PATH)")
	flag.Parse()

	// Security rule: read GEMINI_API_KEY exclusively from environment variables — never from CLI flags, and never log it.
	apiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	geminiModel := envOrDefault("GEMINI_MODEL", "gemini-2.5-flash")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	graph, err := taxonomy.LoadFromFile(*skillsPath)
	if err != nil {
		return fmt.Errorf("load skill taxonomy: %w", err)
	}

	st, err := store.Open(ctx, *dbPath, graph)
	if err != nil {
		return fmt.Errorf("open sqlite store: %w", err)
	}
	defer func() {
		if closeErr := st.Close(); closeErr != nil {
			logger.Error("close sqlite store", slog.String("error", closeErr.Error()))
		}
	}()

	coach := llm.NewCoach(llm.Config{
		APIKey: apiKey,
		Model:  geminiModel,
	}, graph)

	webSrv, err := web.NewServer(graph, st, coach, logger)
	if err != nil {
		return fmt.Errorf("initialize web server: %w", err)
	}

	addr := normalizeListenAddr(*port)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           webSrv,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		BaseContext: func(_ net.Listener) context.Context {
			return ctx
		},
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("stackbridge server listening",
			slog.String("addr", addr),
			slog.String("url", "http://localhost:"+strings.TrimPrefix(addr, ":")),
			slog.String("db_path", *dbPath),
			slog.String("skills_path", *skillsPath),
			slog.Int("skills_loaded", len(graph.All())),
			slog.String("gemini_model", geminiModel),
			slog.Bool("gemini_configured", apiKey != ""),
		)
		if serveErr := httpSrv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("http listen and serve: %w", serveErr)
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutdown signal received; draining active HTTP connections")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if shutdownErr := httpSrv.Shutdown(shutdownCtx); shutdownErr != nil {
			return fmt.Errorf("graceful http shutdown: %w", shutdownErr)
		}
		return <-errCh
	}
}

func envOrDefault(key, fallback string) string {
	if val := strings.TrimSpace(os.Getenv(key)); val != "" {
		return val
	}
	return fallback
}

func normalizeListenAddr(port string) string {
	trimmed := strings.TrimSpace(port)
	if trimmed == "" {
		return ":8080"
	}
	if strings.Contains(trimmed, ":") {
		return trimmed
	}
	return ":" + trimmed
}
