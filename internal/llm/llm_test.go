package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stackbridge/internal/domain"
	"stackbridge/internal/taxonomy"
)

func loadRealTaxonomy(t *testing.T) *taxonomy.Graph {
	t.Helper()
	path := filepath.Join("..", "..", "skills.json")
	g, err := taxonomy.LoadFromFile(path)
	if err != nil {
		t.Fatalf("load skills.json: %v", err)
	}
	return g
}

func sampleLearnerProfile() domain.SkillProfile {
	return domain.SkillProfile{
		ID:              "learner-1",
		Name:            "Alex Rivera",
		Headline:        "Senior Python & PostgreSQL Backend Engineer",
		HomeStack:       "Python / FastAPI / PostgreSQL",
		YearsExperience: 6,
		Skills: map[int]domain.UserSkill{
			75:  {SkillID: 75, SkillName: "Python", Level: domain.LevelAdvanced, Years: 6},
			430: {SkillID: 430, SkillName: "FastAPI", Level: domain.LevelAdvanced, Years: 3},
			14:  {SkillID: 14, SkillName: "PostgreSQL", Level: domain.LevelIntermediate, Years: 4},
		},
	}
}

func sampleGolangStep() domain.PathStep {
	return domain.PathStep{
		OrderIndex:  1,
		SkillID:     52,
		SkillName:   "Golang",
		Phase:       "Phase 1: Foundations",
		FromLevel:   domain.LevelNone,
		TargetLevel: domain.LevelIntermediate,
		Status:      domain.StepUpNext,
	}
}

func geminiEnvelope(t *testing.T, innerJSON string) string {
	t.Helper()
	payload := map[string]any{
		"candidates": []map[string]any{
			{
				"content": map[string]any{
					"parts": []map[string]string{
						{"text": innerJSON},
					},
				},
			},
		},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal gemini envelope: %v", err)
	}
	return string(b)
}

func TestCoach_HappyPathAndHeaderSecurity(t *testing.T) {
	graph := loadRealTaxonomy(t)
	profile := sampleLearnerProfile()
	step := sampleGolangStep()
	const fakeKey = "super-secret-test-key-999"

	var currentPayload atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/v1beta/models/gemini-2.5-flash:generateContent" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.RawQuery != "" || strings.Contains(r.URL.String(), fakeKey) {
			t.Errorf("API key or query string must NEVER appear in URL: %q", r.URL.String())
		}
		if gotKey := r.Header.Get("x-goog-api-key"); gotKey != fakeKey {
			t.Errorf("expected x-goog-api-key header %q, got %q", fakeKey, gotKey)
		}

		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		var reqObj geminiGenerateRequest
		if err := json.Unmarshal(bodyBytes, &reqObj); err != nil {
			t.Errorf("decode request json: %v", err)
		}
		if reqObj.GenerationConfig.ResponseMIMEType != "application/json" {
			t.Errorf("expected responseMimeType application/json, got %q", reqObj.GenerationConfig.ResponseMIMEType)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, geminiEnvelope(t, currentPayload.Load().(string)))
	}))
	defer srv.Close()

	coach := NewCoach(Config{
		APIKey:         fakeKey,
		BaseURL:        srv.URL,
		AttemptTimeout: 2 * time.Second,
		BackoffBase:    5 * time.Millisecond,
		CooldownPeriod: 40 * time.Millisecond,
	}, graph)

	t.Run("InterpretGoal filters hallucinated skill IDs and keeps valid targets", func(t *testing.T) {
		currentPayload.Store(`{
			"targets": [
				{"skill_id": 52, "target_level": 3},
				{"skill_id": 999999, "target_level": 2},
				{"skill_id": 88, "target_level": 2},
				{"skill_id": -42, "target_level": 1},
				{"skill_id": 13, "target_level": 2}
			],
			"rationale": "Selected Golang, Kubernetes, and Docker for cloud-native backend transition."
		}`)

		targets, rationale, err := coach.InterpretGoal(context.Background(), "Move from Python to Go on Kubernetes", profile)
		if err != nil {
			t.Fatalf("InterpretGoal returned unexpected error: %v", err)
		}
		if len(targets) != 3 {
			t.Fatalf("expected 3 validated targets after discarding hallucinated IDs, got %d: %+v", len(targets), targets)
		}
		wantIDs := []int{52, 88, 13}
		for i, want := range wantIDs {
			if targets[i].SkillID != want {
				t.Errorf("target[%d].SkillID = %d, want %d", i, targets[i].SkillID, want)
			}
		}
		if targets[0].TargetLevel != domain.LevelAdvanced {
			t.Errorf("expected Golang level Advanced, got %v", targets[0].TargetLevel)
		}
		if !strings.Contains(rationale, "Golang") {
			t.Errorf("unexpected rationale: %q", rationale)
		}
		st := coach.Status()
		if st.LastSource != "gemini" || st.Circuit != domain.CircuitClosed || !st.Configured {
			t.Errorf("unexpected status after gemini InterpretGoal: %+v", st)
		}
	})

	t.Run("InterpretGoal degrades to FallbackCoach if fewer than 2 valid targets survive", func(t *testing.T) {
		currentPayload.Store(`{
			"targets": [
				{"skill_id": 52, "target_level": 2},
				{"skill_id": 777777, "target_level": 2},
				{"skill_id": 888888, "target_level": 3}
			],
			"rationale": "Mostly hallucinated IDs."
		}`)

		targets, rationale, err := coach.InterpretGoal(context.Background(), "Build Golang and PostgreSQL microservices", profile)
		if err != nil {
			t.Fatalf("expected FallbackCoach to handle invalid target count cleanly, got: %v", err)
		}
		if len(targets) < 4 {
			t.Fatalf("expected fallback MatchFreeTextGoal to return >= 4 valid targets, got %d", len(targets))
		}
		for _, tgt := range targets {
			if _, ok := graph.Get(tgt.SkillID); !ok {
				t.Errorf("fallback returned unknown taxonomy ID %d", tgt.SkillID)
			}
		}
		if rationale == "" {
			t.Errorf("expected non-empty fallback rationale")
		}
		if got := coach.Status().LastSource; got != "fallback" {
			t.Errorf("expected LastSource=fallback, got %q", got)
		}
	})

	t.Run("GenerateBridge happy path", func(t *testing.T) {
		currentPayload.Store(`{
			"from_skills": ["Python", "FastAPI"],
			"analogy": "Treat Go net/http handlers like FastAPI routes without decorator magic.",
			"mental_model_shift": "Replace Python exceptions with explicit (val, err) returns.",
			"micro_task": "Write a table-driven Go handler test using httptest.NewRecorder."
		}`)

		guide, err := coach.GenerateBridge(context.Background(), profile, step)
		if err != nil {
			t.Fatalf("GenerateBridge failed: %v", err)
		}
		if guide.Source != "gemini" {
			t.Errorf("expected Source=gemini, got %q", guide.Source)
		}
		if len(guide.FromSkills) != 2 || guide.Analogy == "" || guide.MentalModelShift == "" || guide.MicroTask == "" {
			t.Errorf("incomplete bridge guide: %+v", guide)
		}
		if got := coach.Status().LastSource; got != "gemini" {
			t.Errorf("expected LastSource=gemini, got %q", got)
		}
	})

	t.Run("GenerateQuiz happy path", func(t *testing.T) {
		currentPayload.Store(`{
			"questions": [
				{
					"question": "How do you wrap an error while preserving errors.Is?",
					"options": ["panic(err)", "fmt.Errorf(\"ctx: %w\", err)", "fmt.Sprintf(\"%v\", err)", "ignore err"],
					"correct_index": 1,
					"explanation": "%w preserves the wrapped error chain."
				},
				{
					"question": "Where does context.Context belong in I/O method signatures?",
					"options": ["First parameter", "Struct field", "Global variable", "Return value"],
					"correct_index": 0,
					"explanation": "Go convention places ctx context.Context first."
				}
			]
		}`)

		quiz, err := coach.GenerateQuiz(context.Background(), profile, step)
		if err != nil {
			t.Fatalf("GenerateQuiz failed: %v", err)
		}
		if quiz.Source != "gemini" || len(quiz.Questions) != 2 {
			t.Fatalf("unexpected quiz output: %+v", quiz)
		}
		if quiz.SkillID != step.SkillID || quiz.SkillName != "Golang" {
			t.Errorf("unexpected quiz skill metadata: %+v", quiz)
		}
	})
}

func TestCoach_Transient503RecoveryViaRetry(t *testing.T) {
	graph := loadRealTaxonomy(t)
	profile := sampleLearnerProfile()
	step := sampleGolangStep()

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		body, _ := io.ReadAll(r.Body)
		if len(body) == 0 {
			t.Errorf("attempt %d received empty request body on retry", n)
		}
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"temporary 503 overload"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, geminiEnvelope(t, `{
			"from_skills": ["Python"],
			"analogy": "Recovered on retry!",
			"mental_model_shift": "Explicit errors.",
			"micro_task": "Run go test."
		}`))
	}))
	defer srv.Close()

	coach := NewCoach(Config{
		APIKey:           "retry-test-key",
		BaseURL:          srv.URL,
		MaxRetries:       2,
		FailureThreshold: 2,
		BackoffBase:      5 * time.Millisecond,
		CooldownPeriod:   40 * time.Millisecond,
	}, graph)

	guide, err := coach.GenerateBridge(context.Background(), profile, step)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected exactly 2 upstream attempts (1 failure + 1 retry), got %d", attempts.Load())
	}
	if guide.Source != "gemini" || guide.Analogy != "Recovered on retry!" {
		t.Fatalf("expected recovered gemini guide, got %+v", guide)
	}
	st := coach.Status()
	if st.Circuit != domain.CircuitClosed || st.ConsecutiveFailures != 0 || st.LastSource != "gemini" {
		t.Errorf("unexpected status after retry recovery: %+v", st)
	}
}

func TestCoach_CircuitBreakerLifecycle_OpenFastFailHalfOpenClose(t *testing.T) {
	graph := loadRealTaxonomy(t)
	profile := sampleLearnerProfile()
	step := sampleGolangStep()

	cases := []struct {
		name       string
		statusCode int
	}{
		{name: "persistent_503", statusCode: http.StatusServiceUnavailable},
		{name: "persistent_429", statusCode: http.StatusTooManyRequests},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			var healthy atomic.Bool
			var observedHalfOpen atomic.Bool
			var coach Coach

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if coach != nil && coach.Status().Circuit == domain.CircuitHalfOpen {
					observedHalfOpen.Store(true)
				}
				if !healthy.Load() {
					w.WriteHeader(tc.statusCode)
					_, _ = io.WriteString(w, `{"error":"sustained upstream failure"}`)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, geminiEnvelope(t, `{
					"from_skills": ["Python"],
					"analogy": "Healthy half-open probe succeeded.",
					"mental_model_shift": "Goroutines + channels.",
					"micro_task": "Verify circuit closed."
				}`))
			}))
			defer srv.Close()

			coach = NewCoach(Config{
				APIKey:           "cb-test-key",
				BaseURL:          srv.URL,
				MaxRetries:       2,
				FailureThreshold: 2,
				BackoffBase:      5 * time.Millisecond,
				CooldownPeriod:   40 * time.Millisecond,
			}, graph)

			// Call 1: exhausts 3 attempts (1 + 2 retries), degrades cleanly, consecutiveFailures = 1 (still closed).
			g1, err := coach.GenerateBridge(context.Background(), profile, step)
			if err != nil {
				t.Fatalf("call 1 must not fail caller: %v", err)
			}
			if g1.Source != "fallback" {
				t.Fatalf("call 1 expected fallback source, got %q", g1.Source)
			}
			if hits.Load() != 3 {
				t.Fatalf("call 1 expected 3 attempts, got %d", hits.Load())
			}
			if st := coach.Status(); st.Circuit != domain.CircuitClosed || st.ConsecutiveFailures != 1 {
				t.Fatalf("after call 1 expected CircuitClosed & failures=1, got %+v", st)
			}

			// Call 2: exhausts 3 more attempts (total 6), consecutiveFailures = 2 -> trips CircuitOpen!
			g2, err := coach.GenerateBridge(context.Background(), profile, step)
			if err != nil {
				t.Fatalf("call 2 must not fail caller: %v", err)
			}
			if g2.Source != "fallback" {
				t.Fatalf("call 2 expected fallback source, got %q", g2.Source)
			}
			if hits.Load() != 6 {
				t.Fatalf("call 2 expected 6 cumulative attempts, got %d", hits.Load())
			}
			if st := coach.Status(); st.Circuit != domain.CircuitOpen || st.ConsecutiveFailures != 2 {
				t.Fatalf("after call 2 expected CircuitOpen & failures=2, got %+v", st)
			}

			// Call 3 while open within cooldown: must short-circuit with 0 new server hits!
			g3, err := coach.GenerateBridge(context.Background(), profile, step)
			if err != nil {
				t.Fatalf("call 3 while circuit open must still succeed via FallbackCoach: %v", err)
			}
			if g3.Source != "fallback" {
				t.Fatalf("call 3 expected fallback source, got %q", g3.Source)
			}
			if hits.Load() != 6 {
				t.Fatalf("expected 0 upstream hits while circuit open, got %d total hits", hits.Load())
			}

			// Wait for cooldown so circuit transitions Open -> HalfOpen, and simulate failed probe first!
			time.Sleep(55 * time.Millisecond)
			g4, err := coach.GenerateBridge(context.Background(), profile, step)
			if err != nil || g4.Source != "fallback" {
				t.Fatalf("failed half-open probe must degrade cleanly: err=%v source=%q", err, g4.Source)
			}
			if !observedHalfOpen.Load() {
				t.Errorf("expected probe handler to observe CircuitHalfOpen during probe")
			}
			// Half-open allows only 1 probe request (not 3 retries!) and immediately re-opens on failure.
			if hits.Load() != 7 {
				t.Fatalf("expected exactly 1 probe hit in half-open (total 7), got %d", hits.Load())
			}
			if st := coach.Status(); st.Circuit != domain.CircuitOpen {
				t.Fatalf("expected failed half-open probe to immediately re-open circuit, got %+v", st)
			}

			// Wait for cooldown again, mark upstream healthy, and verify HalfOpen -> Closed recovery!
			observedHalfOpen.Store(false)
			healthy.Store(true)
			time.Sleep(55 * time.Millisecond)

			g5, err := coach.GenerateBridge(context.Background(), profile, step)
			if err != nil {
				t.Fatalf("recovery probe failed: %v", err)
			}
			if !observedHalfOpen.Load() {
				t.Errorf("expected recovery request to pass through CircuitHalfOpen")
			}
			if g5.Source != "gemini" {
				t.Fatalf("expected recovered guide from gemini, got %+v", g5)
			}
			if hits.Load() != 8 {
				t.Fatalf("expected single probe hit to close circuit (total 8), got %d", hits.Load())
			}
			if st := coach.Status(); st.Circuit != domain.CircuitClosed || st.ConsecutiveFailures != 0 || st.LastError != "" {
				t.Fatalf("expected clean CircuitClosed state after recovery, got %+v", st)
			}
		})
	}
}

func TestCoach_FaultInjectionModesWithoutAPIKey(t *testing.T) {
	graph := loadRealTaxonomy(t)
	profile := sampleLearnerProfile()
	step := sampleGolangStep()

	modes := []struct {
		name      string
		fault     domain.FaultMode
		tripsOpen bool
	}{
		{name: "no_key_fault_none", fault: domain.FaultNone, tripsOpen: false},
		{name: "no_key_fault_timeout", fault: domain.FaultTimeout, tripsOpen: true},
		{name: "no_key_fault_corrupt_json", fault: domain.FaultCorruptJSON, tripsOpen: false},
		{name: "no_key_fault_http_503", fault: domain.FaultHTTP503, tripsOpen: true},
		{name: "no_key_fault_http_429", fault: domain.FaultHTTP429, tripsOpen: true},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			coach := NewCoach(Config{
				APIKey:           "", // Explicitly empty API key!
				AttemptTimeout:   20 * time.Millisecond,
				MaxRetries:       2,
				FailureThreshold: 2,
				BackoffBase:      5 * time.Millisecond,
				CooldownPeriod:   40 * time.Millisecond,
			}, graph)

			coach.SetFaultMode(tc.fault)

			targets, rationale, err := coach.InterpretGoal(context.Background(), "Build Kubernetes and Terraform cloud platform", profile)
			if err != nil {
				t.Fatalf("InterpretGoal failed under %s: %v", tc.fault, err)
			}
			if len(targets) < 4 || rationale == "" {
				t.Fatalf("expected valid fallback goal targets & rationale, got len=%d rationale=%q", len(targets), rationale)
			}

			guide, err := coach.GenerateBridge(context.Background(), profile, step)
			if err != nil {
				t.Fatalf("GenerateBridge failed under %s: %v", tc.fault, err)
			}
			if guide.Source != "fallback" || guide.Analogy == "" || guide.MentalModelShift == "" || guide.MicroTask == "" {
				t.Fatalf("unexpected fallback bridge under %s: %+v", tc.fault, guide)
			}

			quiz, err := coach.GenerateQuiz(context.Background(), profile, step)
			if err != nil {
				t.Fatalf("GenerateQuiz failed under %s: %v", tc.fault, err)
			}
			if quiz.Source != "fallback" || len(quiz.Questions) != 2 {
				t.Fatalf("unexpected fallback quiz under %s: %+v", tc.fault, quiz)
			}

			st := coach.Status()
			if st.Configured {
				t.Errorf("expected Configured=false when APIKey is empty")
			}
			if st.LastSource != "fallback" {
				t.Errorf("expected LastSource=fallback, got %q", st.LastSource)
			}
			if st.LastError == "" {
				t.Errorf("expected informative LastError under %s, got empty string", tc.fault)
			}
			if tc.tripsOpen && st.Circuit != domain.CircuitOpen {
				t.Errorf("expected %s after >2 calls to trip circuit OPEN even without APIKey, got %s", tc.fault, st.Circuit)
			}

			coach.ResetCircuit()
			afterReset := coach.Status()
			if afterReset.Circuit != domain.CircuitClosed || afterReset.Fault != domain.FaultNone ||
				afterReset.ConsecutiveFailures != 0 || afterReset.LastError != "" {
				t.Errorf("ResetCircuit did not fully clear telemetry: %+v", afterReset)
			}
		})
	}
}

func TestCoach_NonRetryableClientErrorsAndSecretHygiene(t *testing.T) {
	graph := loadRealTaxonomy(t)
	profile := sampleLearnerProfile()
	step := sampleGolangStep()
	const secretKey = "super-secret-test-key-999"

	t.Run("400_401_403_are_not_retried_and_never_leak_secret", func(t *testing.T) {
		for _, statusCode := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden} {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(statusCode)
				// Even if a buggy proxy echoed the key in body, status must never expose it.
				_, _ = fmt.Fprintf(w, `{"error":"invalid key %s"}`, secretKey)
			}))

			coach := NewCoach(Config{
				APIKey:      secretKey,
				BaseURL:     srv.URL,
				MaxRetries:  2,
				BackoffBase: 5 * time.Millisecond,
			}, graph)

			guide, err := coach.GenerateBridge(context.Background(), profile, step)
			srv.Close()

			if err != nil || guide.Source != "fallback" {
				t.Fatalf("HTTP %d should degrade cleanly to fallback: err=%v source=%q", statusCode, err, guide.Source)
			}
			if hits.Load() != 1 {
				t.Errorf("HTTP %d must NOT be retried; expected 1 hit, got %d", statusCode, hits.Load())
			}
			if strings.Contains(coach.Status().LastError, secretKey) {
				t.Fatalf("SECRET LEAK detected in LastError for HTTP %d: %q", statusCode, coach.Status().LastError)
			}
		}
	})

	t.Run("secret_never_appears_across_all_failure_modes_and_network_errors", func(t *testing.T) {
		// Create and immediately close a server to trigger real *url.Error connection-refused errors.
		closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		closedURL := closedSrv.URL
		closedSrv.Close()

		// Also create a server returning corrupt JSON that maliciously embeds the secret inside JSON syntax error context.
		echoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":"bad-%s-json"}]}}]}`, secretKey)
		}))
		defer echoSrv.Close()

		failureConfigs := []struct {
			name    string
			baseURL string
			fault   domain.FaultMode
		}{
			{name: "connection_refused_url_error", baseURL: closedURL, fault: domain.FaultNone},
			{name: "corrupt_payload_echoing_secret", baseURL: echoSrv.URL, fault: domain.FaultNone},
			{name: "fault_503", baseURL: echoSrv.URL, fault: domain.FaultHTTP503},
			{name: "fault_429", baseURL: echoSrv.URL, fault: domain.FaultHTTP429},
			{name: "fault_timeout", baseURL: echoSrv.URL, fault: domain.FaultTimeout},
			{name: "fault_corrupt_json", baseURL: echoSrv.URL, fault: domain.FaultCorruptJSON},
		}

		for _, fc := range failureConfigs {
			t.Run(fc.name, func(t *testing.T) {
				coach := NewCoach(Config{
					APIKey:           secretKey,
					BaseURL:          fc.baseURL,
					AttemptTimeout:   20 * time.Millisecond,
					MaxRetries:       1,
					FailureThreshold: 2,
					BackoffBase:      5 * time.Millisecond,
					CooldownPeriod:   40 * time.Millisecond,
				}, graph)
				coach.SetFaultMode(fc.fault)

				// Run 3 calls to cover retry exhaustion AND open-circuit fast-fail states.
				for i := 0; i < 3; i++ {
					_, _, _ = coach.InterpretGoal(context.Background(), "golang postgres", profile)
					if lastErr := coach.Status().LastError; strings.Contains(lastErr, secretKey) {
						t.Fatalf("SECRET LEAK in Status().LastError on iteration %d (%s): %q", i, fc.name, lastErr)
					}
				}
			})
		}
	})
}

func TestFallbackCoach_EverySkillInTaxonomyProducesValidBridgeAndQuiz(t *testing.T) {
	graph := loadRealTaxonomy(t)
	profile := sampleLearnerProfile()
	coach := NewCoach(Config{APIKey: ""}, graph)

	allNodes := graph.All()
	if len(allNodes) == 0 {
		t.Fatal("expected non-empty skills.json taxonomy")
	}

	for _, node := range allNodes {
		step := domain.PathStep{
			OrderIndex:  1,
			SkillID:     node.ID,
			SkillName:   node.Name,
			FromLevel:   domain.LevelNone,
			TargetLevel: domain.LevelIntermediate,
			Status:      domain.StepUpNext,
		}

		bridge, err := coach.GenerateBridge(context.Background(), profile, step)
		if err != nil {
			t.Fatalf("GenerateBridge(%s [%d]) returned error: %v", node.Name, node.ID, err)
		}
		if bridge.Source != "fallback" || bridge.Analogy == "" || bridge.MentalModelShift == "" || bridge.MicroTask == "" {
			t.Fatalf("GenerateBridge(%s [%d]) produced incomplete guide: %+v", node.Name, node.ID, bridge)
		}

		quiz, err := coach.GenerateQuiz(context.Background(), profile, step)
		if err != nil {
			t.Fatalf("GenerateQuiz(%s [%d]) returned error: %v", node.Name, node.ID, err)
		}
		if quiz.Source != "fallback" || quiz.SkillID != node.ID || len(quiz.Questions) < 2 {
			t.Fatalf("GenerateQuiz(%s [%d]) invalid metadata/count: %+v", node.Name, node.ID, quiz)
		}
		for qi, q := range quiz.Questions {
			if q.Question == "" || len(q.Options) < 3 || q.CorrectIndex < 0 || q.CorrectIndex >= len(q.Options) || q.Explanation == "" {
				t.Fatalf("GenerateQuiz(%s [%d]) question[%d] invalid: %+v", node.Name, node.ID, qi, q)
			}
		}
	}
}

func TestCoach_RealUpstreamTimeoutAndCallerContextCancellation(t *testing.T) {
	graph := loadRealTaxonomy(t)
	profile := sampleLearnerProfile()
	step := sampleGolangStep()

	var serverHits atomic.Int32
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverHits.Add(1)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(150 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer slowSrv.Close()

	coach := NewCoach(Config{
		APIKey:           "timeout-key-123",
		BaseURL:          slowSrv.URL,
		AttemptTimeout:   15 * time.Millisecond,
		MaxRetries:       1,
		FailureThreshold: 2,
		BackoffBase:      5 * time.Millisecond,
		CooldownPeriod:   40 * time.Millisecond,
	}, graph)

	quiz, err := coach.GenerateQuiz(context.Background(), profile, step)
	if err != nil {
		t.Fatalf("expected fallback on real server timeout, got error: %v", err)
	}
	if quiz.Source != "fallback" || len(quiz.Questions) != 2 {
		t.Fatalf("expected valid fallback quiz on timeout, got %+v", quiz)
	}
	if serverHits.Load() != 2 {
		t.Errorf("expected 2 attempts (1 initial + 1 retry) on per-attempt timeout, got %d", serverHits.Load())
	}

	// Verify caller context cancellation aborts retry backoff promptly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	guide, err := coach.GenerateBridge(ctx, profile, step)
	if err != nil || guide.Source != "fallback" {
		t.Fatalf("expected clean fallback even when caller ctx is canceled: err=%v guide=%+v", err, guide)
	}
}

func TestCoach_ConcurrentAccessThreadSafety(t *testing.T) {
	graph := loadRealTaxonomy(t)
	profile := sampleLearnerProfile()
	step := sampleGolangStep()

	coach := NewCoach(Config{
		APIKey:           "",
		AttemptTimeout:   10 * time.Millisecond,
		MaxRetries:       1,
		FailureThreshold: 2,
		BackoffBase:      2 * time.Millisecond,
		CooldownPeriod:   15 * time.Millisecond,
	}, graph)

	done := make(chan struct{})
	for worker := 0; worker < 8; worker++ {
		go func(id int) {
			defer func() { done <- struct{}{} }()
			modes := []domain.FaultMode{
				domain.FaultNone,
				domain.FaultHTTP503,
				domain.FaultCorruptJSON,
				domain.FaultHTTP429,
			}
			for iter := 0; iter < 6; iter++ {
				coach.SetFaultMode(modes[(id+iter)%len(modes)])
				_, _ = coach.GenerateBridge(context.Background(), profile, step)
				_, _ = coach.GenerateQuiz(context.Background(), profile, step)
				_ = coach.Status()
				if iter%3 == 0 {
					coach.ResetCircuit()
				}
			}
		}(worker)
	}

	for i := 0; i < 8; i++ {
		<-done
	}
}

