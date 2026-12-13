package llm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"stackbridge/internal/domain"
)

// ErrCircuitOpen is returned when the LLM circuit breaker is open and rejecting upstream calls.
var ErrCircuitOpen = errors.New("llm circuit breaker is open")

var queryKeyPattern = regexp.MustCompile(`(?i)([?&](?:api[_-]?)?key=)([^&\s"']+)`)

// TransportSnapshot captures an atomic point-in-time view of ResilientTransport telemetry.
type TransportSnapshot struct {
	Circuit             domain.CircuitState
	Fault               domain.FaultMode
	ConsecutiveFailures int
	LastError           string
	LastLatencyMs       int64
}

// ResilientTransport wraps an http.RoundTripper with fault injection, per-attempt timeouts,
// exponential backoff retries, and a thread-safe circuit breaker.
type ResilientTransport struct {
	base             http.RoundTripper
	attemptTimeout   time.Duration
	maxRetries       int
	failureThreshold int
	cooldownPeriod   time.Duration
	backoffBase      time.Duration
	redactSecret     string

	mu                    sync.Mutex
	fault                 domain.FaultMode
	circuit               domain.CircuitState
	halfOpenProbeInFlight bool
	consecutiveFailures   int
	openedAt              time.Time
	lastError             string
	lastLatencyMs         int64
}

// NewResilientTransport constructs a ResilientTransport configured with sane defaults.
func NewResilientTransport(base http.RoundTripper, cfg Config) *ResilientTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	resolved := cfg.withDefaults()
	return &ResilientTransport{
		base:             base,
		attemptTimeout:   resolved.AttemptTimeout,
		maxRetries:       resolved.MaxRetries,
		failureThreshold: resolved.FailureThreshold,
		cooldownPeriod:   resolved.CooldownPeriod,
		backoffBase:      resolved.BackoffBase,
		redactSecret:     strings.TrimSpace(resolved.APIKey),
		fault:            domain.FaultNone,
		circuit:          domain.CircuitClosed,
	}
}

// SetFaultMode updates the active fault-injection mode for live resilience testing.
func (t *ResilientTransport) SetFaultMode(mode domain.FaultMode) {
	switch mode {
	case domain.FaultNone, domain.FaultHTTP503, domain.FaultHTTP429, domain.FaultTimeout, domain.FaultCorruptJSON:
	default:
		mode = domain.FaultNone
	}
	t.mu.Lock()
	t.fault = mode
	t.mu.Unlock()
}

// FaultMode returns the currently active fault-injection mode.
func (t *ResilientTransport) FaultMode() domain.FaultMode {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fault
}

// ResetCircuit restores the circuit breaker to closed, clears active faults, and resets error counters.
func (t *ResilientTransport) ResetCircuit() {
	t.mu.Lock()
	t.circuit = domain.CircuitClosed
	t.fault = domain.FaultNone
	t.halfOpenProbeInFlight = false
	t.consecutiveFailures = 0
	t.openedAt = time.Time{}
	t.lastError = ""
	t.mu.Unlock()
}

// Snapshot returns a thread-safe copy of transport telemetry.
func (t *ResilientTransport) Snapshot() TransportSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	return TransportSnapshot{
		Circuit:             t.circuit,
		Fault:               t.fault,
		ConsecutiveFailures: t.consecutiveFailures,
		LastError:           t.lastError,
		LastLatencyMs:       t.lastLatencyMs,
	}
}

// IsOpenWithinCooldown reports whether the circuit is open and its cooldown period has not yet elapsed.
func (t *ResilientTransport) IsOpenWithinCooldown() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.circuit != domain.CircuitOpen {
		return false
	}
	if time.Since(t.openedAt) < t.cooldownPeriod {
		t.lastError = ErrCircuitOpen.Error()
		t.lastLatencyMs = 0
		return true
	}
	return false
}

// RecoverIdleNoKeyCircuit transitions an expired open circuit back to closed when no API key
// is configured and fault injection is disabled, avoiding unauthenticated external probes.
func (t *ResilientTransport) RecoverIdleNoKeyCircuit() {
	t.mu.Lock()
	if t.circuit == domain.CircuitOpen && time.Since(t.openedAt) >= t.cooldownPeriod {
		t.circuit = domain.CircuitClosed
		t.halfOpenProbeInFlight = false
		t.consecutiveFailures = 0
		t.openedAt = time.Time{}
	}
	t.mu.Unlock()
}

// SetStatusNote records an informational degradation note without incrementing failure counters.
func (t *ResilientTransport) SetStatusNote(note string) {
	clean := sanitizeSecret(note, t.redactSecret)
	t.mu.Lock()
	t.lastError = clean
	t.lastLatencyMs = 0
	t.mu.Unlock()
}

// RecordPayloadError records a response decode or schema validation failure in telemetry.
func (t *ResilientTransport) RecordPayloadError(err error) {
	if err == nil {
		return
	}
	clean := sanitizeSecret(err.Error(), t.redactSecret)
	t.mu.Lock()
	t.lastError = clean
	t.mu.Unlock()
}

// RoundTrip executes req with fault injection, circuit breaking, per-attempt timeouts, and exponential backoff retries.
func (t *ResilientTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()

	var bodyBytes []byte
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			cleanErr := sanitizeError(err, t.redactSecret)
			t.setLastErrorOnly(cleanErr.Error(), time.Since(start).Milliseconds())
			return nil, fmt.Errorf("read request body: %w", cleanErr)
		}
		bodyBytes = data
	}

	isHalfOpenProbe, allowed := t.acquireCircuitSlot(start)
	if !allowed {
		return nil, ErrCircuitOpen
	}

	probeSettled := false
	defer func() {
		if isHalfOpenProbe && !probeSettled {
			t.mu.Lock()
			t.halfOpenProbeInFlight = false
			t.mu.Unlock()
		}
	}()

	maxAttempts := 1 + t.maxRetries
	if isHalfOpenProbe {
		maxAttempts = 1
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			backoff := t.backoffBase * time.Duration(1<<(attempt-1))
			if err := sleepWithContext(req.Context(), backoff); err != nil {
				cleanErr := sanitizeError(err, t.redactSecret)
				t.recordFailure(cleanErr.Error(), time.Since(start).Milliseconds(), isHalfOpenProbe)
				probeSettled = true
				return nil, fmt.Errorf("retry backoff canceled: %w", cleanErr)
			}
		}

		attemptCtx, cancel := context.WithTimeout(req.Context(), t.attemptTimeout)
		attemptReq := req.Clone(attemptCtx)
		if bodyBytes != nil {
			attemptReq.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			attemptReq.ContentLength = int64(len(bodyBytes))
		}

		resp, err := t.executeSingleAttempt(attemptReq)
		if err != nil {
			cancel()
			cleanErr := sanitizeError(err, t.redactSecret)
			canRetry := attempt+1 < maxAttempts && req.Context().Err() == nil
			if canRetry {
				continue
			}
			t.recordFailure(cleanErr.Error(), time.Since(start).Milliseconds(), isHalfOpenProbe)
			probeSettled = true
			return nil, fmt.Errorf("llm transport attempt failed: %w", cleanErr)
		}

		if isRetryableStatus(resp.StatusCode) {
			canRetry := attempt+1 < maxAttempts && req.Context().Err() == nil
			if canRetry {
				drainAndClose(resp.Body)
				cancel()
				continue
			}
			msg := fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode)
			t.recordFailure(msg, time.Since(start).Milliseconds(), isHalfOpenProbe)
			probeSettled = true
			resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}
			return resp, nil
		}

		if resp.StatusCode >= http.StatusBadRequest {
			msg := fmt.Sprintf("upstream client error HTTP %d", resp.StatusCode)
			if isHalfOpenProbe {
				t.recordFailure(msg, time.Since(start).Milliseconds(), true)
			} else {
				t.setLastErrorOnly(msg, time.Since(start).Milliseconds())
			}
			probeSettled = true
			resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}
			return resp, nil
		}

		t.recordSuccess(time.Since(start).Milliseconds())
		probeSettled = true
		resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}
		return resp, nil
	}

	err := errors.New("exhausted transport attempts")
	t.recordFailure(err.Error(), time.Since(start).Milliseconds(), isHalfOpenProbe)
	probeSettled = true
	return nil, err
}

func (t *ResilientTransport) acquireCircuitSlot(start time.Time) (isHalfOpenProbe bool, allowed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch t.circuit {
	case domain.CircuitOpen:
		if time.Since(t.openedAt) < t.cooldownPeriod {
			t.lastError = ErrCircuitOpen.Error()
			t.lastLatencyMs = time.Since(start).Milliseconds()
			return false, false
		}
		t.circuit = domain.CircuitHalfOpen
		t.halfOpenProbeInFlight = true
		return true, true
	case domain.CircuitHalfOpen:
		if t.halfOpenProbeInFlight {
			t.lastError = ErrCircuitOpen.Error()
			t.lastLatencyMs = time.Since(start).Milliseconds()
			return false, false
		}
		t.halfOpenProbeInFlight = true
		return true, true
	default:
		return false, true
	}
}

func (t *ResilientTransport) executeSingleAttempt(req *http.Request) (*http.Response, error) {
	switch t.FaultMode() {
	case domain.FaultHTTP503:
		return syntheticHTTPResponse(
			req,
			http.StatusServiceUnavailable,
			"503 Service Unavailable",
			`{"error":{"code":503,"message":"simulated 503 service unavailable"}}`,
		), nil
	case domain.FaultHTTP429:
		return syntheticHTTPResponse(
			req,
			http.StatusTooManyRequests,
			"429 Too Many Requests",
			`{"error":{"code":429,"message":"simulated 429 too many requests"}}`,
		), nil
	case domain.FaultTimeout:
		delay := t.attemptTimeout
		if delay <= 0 || delay > 50*time.Millisecond {
			delay = 50 * time.Millisecond
		}
		if err := sleepWithContext(req.Context(), delay); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("simulated upstream timeout: %w", context.DeadlineExceeded)
	case domain.FaultCorruptJSON:
		return syntheticHTTPResponse(
			req,
			http.StatusOK,
			"200 OK",
			`{"candidates":[{"content":{"parts":[{"text":"{corrupt"`,
		), nil
	default:
		return t.base.RoundTrip(req)
	}
}

func (t *ResilientTransport) recordSuccess(latencyMs int64) {
	t.mu.Lock()
	t.circuit = domain.CircuitClosed
	t.halfOpenProbeInFlight = false
	t.consecutiveFailures = 0
	t.openedAt = time.Time{}
	t.lastError = ""
	t.lastLatencyMs = latencyMs
	t.mu.Unlock()
}

func (t *ResilientTransport) recordFailure(errMsg string, latencyMs int64, isHalfOpenProbe bool) {
	clean := sanitizeSecret(errMsg, t.redactSecret)
	t.mu.Lock()
	t.halfOpenProbeInFlight = false
	t.consecutiveFailures++
	t.lastError = clean
	t.lastLatencyMs = latencyMs
	if isHalfOpenProbe || t.consecutiveFailures >= t.failureThreshold {
		t.circuit = domain.CircuitOpen
		t.openedAt = time.Now()
	}
	t.mu.Unlock()
}

func (t *ResilientTransport) setLastErrorOnly(errMsg string, latencyMs int64) {
	clean := sanitizeSecret(errMsg, t.redactSecret)
	t.mu.Lock()
	t.lastError = clean
	t.lastLatencyMs = latencyMs
	t.mu.Unlock()
}

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func syntheticHTTPResponse(req *http.Request, code int, status, body string) *http.Response {
	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode:    code,
		Status:        status,
		Header:        hdr,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func drainAndClose(rc io.ReadCloser) {
	if rc == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, 4096))
	_ = rc.Close()
}

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	once   sync.Once
	cancel context.CancelFunc
}

func (c *cancelOnCloseReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(c.cancel)
	return err
}

func sanitizeSecret(msg, secret string) string {
	out := strings.TrimSpace(msg)
	if secret != "" {
		out = strings.ReplaceAll(out, secret, "[REDACTED]")
	}
	out = queryKeyPattern.ReplaceAllString(out, "${1}[REDACTED]")
	if len(out) > 240 {
		out = out[:240] + "..."
	}
	return out
}

func sanitizeError(err error, secret string) error {
	if err == nil {
		return nil
	}
	raw := err.Error()
	clean := sanitizeSecret(raw, secret)
	if clean == raw {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", clean, context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", clean, context.Canceled)
	}
	if errors.Is(err, ErrCircuitOpen) {
		return ErrCircuitOpen
	}
	return errors.New(clean)
}
