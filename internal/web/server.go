package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"

	"stackbridge/internal/domain"
	"stackbridge/internal/llm"
	"stackbridge/internal/planner"
	"stackbridge/internal/store"
	"stackbridge/internal/taxonomy"
)

//go:embed templates/*.html
var templatesFS embed.FS

type quizCacheKey struct {
	profileID string
	skillID   int
}

// FlashMessage surfaces immediate feedback after an interactive workspace action.
type FlashMessage struct {
	Kind  string
	Title string
	Body  string
}

// QuizQuestionFeedback pairs one quiz question with user submission and grading state.
type QuizQuestionFeedback struct {
	Index         int
	FieldName     string
	Question      domain.QuizQuestion
	SelectedIndex int
	IsSubmitted   bool
	IsCorrect     bool
}

// QuizView holds template data for rendering or grading an inline 2-question verification quiz.
type QuizView struct {
	ProfileID  string
	Quiz       domain.VerificationQuiz
	Items      []QuizQuestionFeedback
	Submitted  bool
	Score      int
	Total      int
	AllCorrect bool
	Agent      domain.AgentStatus
}

// StepView enriches a domain.PathStep with downstream unlock labels and any open inline quiz.
type StepView struct {
	Step       domain.PathStep
	Unlocks    []string
	ActiveQuiz *QuizView
}

// WorkspaceView aggregates all data needed to render the StackBridge dashboard for a learner.
type WorkspaceView struct {
	Profiles        []domain.SkillProfile
	Profile         domain.SkillProfile
	OwnedSkills     []domain.UserSkill
	AllSkills       []domain.SkillNode
	Presets         []domain.RolePreset
	GapReport       domain.GapReport
	SVG             taxonomy.SVGDiagram
	Steps           []StepView
	RawSteps        []domain.PathStep
	TotalSteps      int
	CompletedSteps  int
	ProgressPercent int
	RemainingHours  int
	CompletedHours  int
	UpNextStep      *domain.PathStep
	UpNextUnlocks   []string
	LastDiff        *domain.PathDiff
	History         []domain.PathDiff
	Agent           domain.AgentStatus
	Flash           *FlashMessage
}

// Server serves the StackBridge HTMX web application and JSON observability endpoints.
type Server struct {
	graph  *taxonomy.Graph
	store  *store.Store
	coach  llm.Coach
	logger *slog.Logger
	tmpl   *template.Template
	mux    *http.ServeMux

	quizMu    sync.RWMutex
	quizCache map[quizCacheKey]domain.VerificationQuiz
}

// NewServer wires embedded templates, dependencies, and Go 1.22+ ServeMux routes.
func NewServer(
	graph *taxonomy.Graph,
	st *store.Store,
	coach llm.Coach,
	logger *slog.Logger,
) (*Server, error) {
	if graph == nil {
		return nil, fmt.Errorf("%w: taxonomy graph is required", domain.ErrInvalidInput)
	}
	if st == nil {
		return nil, fmt.Errorf("%w: store is required", domain.ErrInvalidInput)
	}
	if coach == nil {
		return nil, fmt.Errorf("%w: llm coach is required", domain.ErrInvalidInput)
	}
	if logger == nil {
		logger = slog.Default()
	}

	tmpl, err := template.New("stackbridge").Funcs(templateFuncs()).ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse embedded templates: %w", err)
	}

	s := &Server{
		graph:     graph,
		store:     st,
		coach:     coach,
		logger:    logger,
		tmpl:      tmpl,
		mux:       http.NewServeMux(),
		quizCache: make(map[quizCacheKey]domain.VerificationQuiz),
	}
	s.registerRoutes()
	return s, nil
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux.HandleFunc("GET /profiles/{id}", s.handleGetProfile)
	s.mux.HandleFunc("POST /profiles", s.handleCreateProfile)
	s.mux.HandleFunc("POST /demo/reset", s.handleDemoReset)

	s.mux.HandleFunc("POST /profiles/{id}/meta", s.handleUpdateMeta)
	s.mux.HandleFunc("POST /profiles/{id}/skills", s.handleUpsertSkill)
	s.mux.HandleFunc("POST /profiles/{id}/skills/{skillID}/delete", s.handleDeleteSkill)
	s.mux.HandleFunc("POST /profiles/{id}/goal/preset", s.handleSetPresetGoal)
	s.mux.HandleFunc("POST /profiles/{id}/goal/custom", s.handleSetCustomGoal)

	s.mux.HandleFunc("POST /profiles/{id}/overrides", s.handleUpsertOverride)
	s.mux.HandleFunc("POST /profiles/{id}/overrides/{skillID}/clear", s.handleClearOverride)

	s.mux.HandleFunc("POST /profiles/{id}/steps/{skillID}/bridge", s.handleCoachBridge)
	s.mux.HandleFunc("POST /profiles/{id}/steps/{skillID}/complete", s.handleCompleteStep)
	s.mux.HandleFunc("POST /profiles/{id}/steps/{skillID}/reopen", s.handleReopenStep)
	s.mux.HandleFunc("GET /profiles/{id}/steps/{skillID}/quiz", s.handleGetQuiz)
	s.mux.HandleFunc("POST /profiles/{id}/steps/{skillID}/quiz", s.handleSubmitQuiz)

	s.mux.HandleFunc("POST /agent/fault", s.handleSetFault)
	s.mux.HandleFunc("POST /agent/reset", s.handleResetAgent)

	s.mux.HandleFunc("GET /api/health", s.handleAPIHealth)
	s.mux.HandleFunc("GET /api/profiles/{id}", s.handleAPIProfile)
}

// ServeHTTP dispatches HTTP requests with baseline security headers and panic recovery.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			s.logger.Error("recovered http handler panic",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Any("panic", rec),
			)
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}
	}()

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) buildWorkspaceView(
	ctx context.Context,
	profileID string,
	flash *FlashMessage,
	activeQuiz *QuizView,
) (WorkspaceView, error) {
	ws, err := s.store.GetWorkspace(ctx, profileID)
	if err != nil {
		return WorkspaceView{}, err
	}
	profiles, err := s.store.ListProfiles(ctx)
	if err != nil {
		return WorkspaceView{}, fmt.Errorf("list profiles: %w", err)
	}

	gapReport := planner.AnalyzeGaps(s.graph, ws.Profile)
	svgDiagram := taxonomy.BuildSVG(s.graph, gapReport, ws.Steps)

	owned := sortOwnedSkills(ws.Profile.Skills)

	// Map each step skill ID to immediate downstream steps that list it as a prerequisite.
	unlocksByID := make(map[int][]string, len(ws.Steps))
	for _, st := range ws.Steps {
		for _, pid := range st.PrerequisiteIDs {
			unlocksByID[pid] = append(unlocksByID[pid], st.SkillName)
		}
	}

	stepViews := make([]StepView, 0, len(ws.Steps))
	completedCount := 0
	remainingHours := 0
	completedHours := 0
	var upNext *domain.PathStep
	var upNextUnlocks []string

	for i := range ws.Steps {
		st := ws.Steps[i]
		if st.Status == domain.StepCompleted {
			completedCount++
			completedHours += st.EstimatedHours
		} else {
			remainingHours += st.EstimatedHours
		}
		if st.Status == domain.StepUpNext && upNext == nil {
			stepCopy := st
			upNext = &stepCopy
			upNextUnlocks = unlocksByID[st.SkillID]
		}

		var stepQuiz *QuizView
		if activeQuiz != nil && activeQuiz.Quiz.SkillID == st.SkillID {
			stepQuiz = activeQuiz
		}

		stepViews = append(stepViews, StepView{
			Step:       st,
			Unlocks:    unlocksByID[st.SkillID],
			ActiveQuiz: stepQuiz,
		})
	}

	// If Up Next doesn't directly gate a child tree node, show the next pending step in order.
	if upNext != nil && len(upNextUnlocks) == 0 {
		for _, st := range ws.Steps {
			if st.Status == domain.StepPending && st.OrderIndex > upNext.OrderIndex {
				upNextUnlocks = []string{st.SkillName + " (next milestone)"}
				break
			}
		}
	}

	totalSteps := len(ws.Steps)
	progressPct := 0
	if totalSteps > 0 {
		progressPct = (completedCount * 100) / totalSteps
	} else if gapReport.MasteredCount > 0 {
		progressPct = 100
	}

	return WorkspaceView{
		Profiles:        profiles,
		Profile:         ws.Profile,
		OwnedSkills:     owned,
		AllSkills:       s.graph.All(),
		Presets:         taxonomy.Presets(),
		GapReport:       gapReport,
		SVG:             svgDiagram,
		Steps:           stepViews,
		RawSteps:        ws.Steps,
		TotalSteps:      totalSteps,
		CompletedSteps:  completedCount,
		ProgressPercent: progressPct,
		RemainingHours:  remainingHours,
		CompletedHours:  completedHours,
		UpNextStep:      upNext,
		UpNextUnlocks:   upNextUnlocks,
		LastDiff:        ws.LastDiff,
		History:         ws.History,
		Agent:           s.coach.Status(),
		Flash:           flash,
	}, nil
}

func sortOwnedSkills(skills map[int]domain.UserSkill) []domain.UserSkill {
	out := make([]domain.UserSkill, 0, len(skills))
	for id, us := range skills {
		if us.SkillID == 0 {
			us.SkillID = id
		}
		out = append(out, us)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Level != out[j].Level {
			return out[i].Level > out[j].Level
		}
		if out[i].Years != out[j].Years {
			return out[i].Years > out[j].Years
		}
		li, lj := strings.ToLower(out[i].SkillName), strings.ToLower(out[j].SkillName)
		if li != lj {
			return li < lj
		}
		return out[i].SkillID < out[j].SkillID
	})
	return out
}

func isHTMX(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("HX-Request")), "true")
}

func (s *Server) renderWorkspaceResponse(
	w http.ResponseWriter,
	r *http.Request,
	profileID string,
	pushURL bool,
	flash *FlashMessage,
) {
	if !isHTMX(r) {
		target := "/profiles/" + profileID
		if strings.TrimSpace(profileID) == "" {
			target = "/"
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	view, err := s.buildWorkspaceView(r.Context(), profileID, flash, nil)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	if pushURL && view.Profile.ID != "" {
		w.Header().Set("HX-Push-Url", "/profiles/"+view.Profile.ID)
	}
	s.renderTemplate(w, http.StatusOK, "workspace", view)
}

func (s *Server) renderTemplate(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		s.logger.Error("execute html template failed",
			slog.String("template", name),
			slog.String("error", err.Error()),
		)
		http.Error(w, "template rendering error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, payload any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		s.logger.Error("encode json response failed", slog.String("error", err.Error()))
		http.Error(w, `{"error":"json encoding failed"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) putCachedQuiz(profileID string, skillID int, quiz domain.VerificationQuiz) {
	s.quizMu.Lock()
	s.quizCache[quizCacheKey{profileID: profileID, skillID: skillID}] = quiz
	s.quizMu.Unlock()
}

func (s *Server) getCachedQuiz(profileID string, skillID int) (domain.VerificationQuiz, bool) {
	s.quizMu.RLock()
	q, ok := s.quizCache[quizCacheKey{profileID: profileID, skillID: skillID}]
	s.quizMu.RUnlock()
	return q, ok
}

func (s *Server) deleteCachedQuiz(profileID string, skillID int) {
	s.quizMu.Lock()
	delete(s.quizCache, quizCacheKey{profileID: profileID, skillID: skillID})
	s.quizMu.Unlock()
}

func (s *Server) clearProfileQuizzes(profileID string) {
	s.quizMu.Lock()
	for k := range s.quizCache {
		if k.profileID == profileID || profileID == "" {
			delete(s.quizCache, k)
		}
	}
	s.quizMu.Unlock()
}

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"add":  func(a, b int) int { return a + b },
		"sub":  func(a, b int) int { return a - b },
		"join": strings.Join,
		"joinChain": func(ancestors []string, self string) string {
			if len(ancestors) == 0 {
				return ""
			}
			parts := make([]string, 0, len(ancestors)+1)
			parts = append(parts, ancestors...)
			parts = append(parts, self)
			return strings.Join(parts, " → ")
		},
		"truncateSVG": func(val string, maxRunes int) string {
			runes := []rune(strings.TrimSpace(val))
			if maxRunes <= 1 || len(runes) <= maxRunes {
				return string(runes)
			}
			return string(runes[:maxRunes-1]) + "…"
		},
		"formatYears": func(y float64) string {
			if y <= 0 {
				return "<1y"
			}
			rounded := math.Round(y*10) / 10
			if rounded == math.Trunc(rounded) {
				return fmt.Sprintf("%.0fy", rounded)
			}
			return fmt.Sprintf("%.1fy", rounded)
		},
		"levelShort": func(l domain.SkillLevel) string {
			return fmt.Sprintf("L%d", int(l))
		},
		"optionLetter": func(idx int) string {
			letters := []string{"A", "B", "C", "D", "E", "F"}
			if idx >= 0 && idx < len(letters) {
				return letters[idx]
			}
			return fmt.Sprintf("%d", idx+1)
		},
		"sourceLabel": func(src domain.GapSource) string {
			switch src {
			case domain.SourceGoal:
				return "Goal"
			case domain.SourcePrerequisite:
				return "Prerequisite"
			case domain.SourceManualAdd:
				return "Manual Add"
			default:
				return string(src)
			}
		},
		"gapKindLabel": func(k domain.GapKind) string {
			switch k {
			case domain.GapMissing:
				return "Missing"
			case domain.GapLevelUp:
				return "Level-Up"
			case domain.GapMastered:
				return "Mastered"
			default:
				return string(k)
			}
		},
		"stepStatusLabel": func(st domain.StepStatus) string {
			switch st {
			case domain.StepCompleted:
				return "COMPLETED"
			case domain.StepUpNext:
				return "UP NEXT"
			default:
				return "LOCKED / PENDING"
			}
		},
		"circuitLabel": func(c domain.CircuitState) string {
			switch c {
			case domain.CircuitOpen:
				return "OPEN"
			case domain.CircuitHalfOpen:
				return "HALF-OPEN"
			default:
				return "CLOSED"
			}
		},
		"faultLabel": func(m domain.FaultMode) string {
			switch m {
			case domain.FaultHTTP503:
				return "503 Outage"
			case domain.FaultHTTP429:
				return "429 Rate Limit"
			case domain.FaultTimeout:
				return "Timeout"
			case domain.FaultCorruptJSON:
				return "Corrupt JSON"
			default:
				return "Healthy (None)"
			}
		},
	}
}
