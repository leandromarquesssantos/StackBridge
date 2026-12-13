package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stackbridge/internal/domain"
	"stackbridge/internal/llm"
	"stackbridge/internal/store"
	"stackbridge/internal/taxonomy"
	"stackbridge/internal/web"
)

const fakeTestAPIKey = "test-secret-gemini-key-do-not-leak-99182"

type healthPayload struct {
	Status       string             `json:"status"`
	SkillsLoaded int                `json:"skills_loaded"`
	Agent        domain.AgentStatus `json:"agent"`
}

type profileSnapshotPayload struct {
	Profile   domain.SkillProfile `json:"profile"`
	GapReport domain.GapReport    `json:"gap_report"`
	Steps     []domain.PathStep   `json:"steps"`
	LastDiff  *domain.PathDiff    `json:"last_diff"`
	History   []domain.PathDiff   `json:"history"`
	Agent     domain.AgentStatus  `json:"agent"`
}

type testEnv struct {
	graph       *taxonomy.Graph
	store       *store.Store
	coach       llm.Coach
	srv         *web.Server
	upstream    *httptest.Server
	llmRequests atomic.Int32
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	graph, err := taxonomy.LoadFromFile(filepath.Join("..", "..", "skills.json"))
	if err != nil {
		t.Fatalf("load skills.json: %v", err)
	}

	st, err := store.Open(context.Background(), ":memory:", graph)
	if err != nil {
		t.Fatalf("open in-memory sqlite store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})

	env := &testEnv{
		graph: graph,
		store: st,
	}

	env.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.llmRequests.Add(1)
		bodyBytes, _ := io.ReadAll(r.Body)
		prompt := string(bodyBytes)

		w.Header().Set("Content-Type", "application/json")
		var innerJSON string

		switch {
		case strings.Contains(prompt, "curriculum architect"):
			// Include one hallucinated skill_id (999999) to verify taxonomy boundary filtering.
			innerJSON = `{"targets":[{"skill_id":52,"target_level":3},{"skill_id":14,"target_level":2},{"skill_id":19,"target_level":2},{"skill_id":13,"target_level":2},{"skill_id":999999,"target_level":3}],"rationale":"Gemini mapped your cloud-native Go API goal to Golang, PostgreSQL, Redis, and Docker."}`
		case strings.Contains(prompt, "readiness assessor"):
			innerJSON = `{"questions":[{"question":"Which Go construct propagates request deadlines across HTTP and DB calls?","options":["sync.Mutex","context.Context","reflect.Value","unsafe.Pointer"],"correct_index":1,"explanation":"context.Context carries deadlines and cancellation signals across API boundaries."},{"question":"How should wrapped errors be formatted for errors.Is inspection?","options":["fmt.Sprintf","fmt.Errorf with %w","panic","os.Exit"],"correct_index":1,"explanation":"fmt.Errorf with %w preserves the underlying error chain."}]}`
		default:
			innerJSON = `{"from_skills":["TypeScript","Node.js"],"analogy":"Gemini bridge: map Express middleware pipelines directly to Go net/http Handler wrappers.","mental_model_shift":"Move from single-threaded Promise chains to goroutine-per-request concurrency with explicit error values.","micro_task":"Build an httptest-verified middleware enforcing a 2s context timeout."}`
		}

		envelope := map[string]any{
			"candidates": []map[string]any{
				{
					"content": map[string]any{
						"parts": []map[string]any{
							{"text": innerJSON},
						},
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(envelope)
	}))
	t.Cleanup(env.upstream.Close)

	env.coach = llm.NewCoach(llm.Config{
		APIKey:           fakeTestAPIKey,
		Model:            "gemini-2.5-flash",
		BaseURL:          env.upstream.URL,
		AttemptTimeout:   500 * time.Millisecond,
		MaxRetries:       1,
		FailureThreshold: 2,
		CooldownPeriod:   30 * time.Second,
		BackoffBase:      5 * time.Millisecond,
	}, graph)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := web.NewServer(graph, st, env.coach, logger)
	if err != nil {
		t.Fatalf("web.NewServer: %v", err)
	}
	env.srv = srv
	return env
}

func (e *testEnv) doForm(t *testing.T, method, path string, form url.Values, htmx bool) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)

	if strings.Contains(rec.Body.String(), fakeTestAPIKey) {
		t.Fatalf("SECURITY VIOLATION: response for %s %s leaked GEMINI_API_KEY", method, path)
	}
	return rec
}

func (e *testEnv) getJSONSnapshot(t *testing.T, profileID string) profileSnapshotPayload {
	t.Helper()
	rec := e.doForm(t, http.MethodGet, "/api/profiles/"+profileID, nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/profiles/%s status = %d, want 200; body=%s", profileID, rec.Code, rec.Body.String())
	}
	var snap profileSnapshotPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode profile snapshot JSON: %v", err)
	}
	return snap
}

func TestGetRootAndProfileWorkspace(t *testing.T) {
	env := newTestEnv(t)

	rec := env.doForm(t, http.MethodGet, "/", nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()

	requiredFragments := []string{
		`id="workspace"`,
		"Alex Rivera",
		"Go Cloud Microservices Backend",
		"<svg",
		"<path",
		"Gap Analysis",
		"Golang",
		"CLOSED",
	}
	for _, frag := range requiredFragments {
		if !strings.Contains(html, frag) {
			t.Errorf("GET / response missing expected fragment %q", frag)
		}
	}

	// Switch to second seeded persona via /profiles/{id}.
	recMaya := env.doForm(t, http.MethodGet, "/profiles/persona-py-to-ai", nil, false)
	if recMaya.Code != http.StatusOK {
		t.Fatalf("GET /profiles/persona-py-to-ai status = %d, want 200", recMaya.Code)
	}
	if !strings.Contains(recMaya.Body.String(), "Maya Lin") {
		t.Errorf("expected Maya Lin in /profiles/persona-py-to-ai response")
	}

	// Unknown profile returns 404.
	rec404 := env.doForm(t, http.MethodGet, "/profiles/unknown-persona-id", nil, false)
	if rec404.Code != http.StatusNotFound {
		t.Errorf("GET /profiles/unknown-persona-id status = %d, want 404", rec404.Code)
	}
}

func TestCapability1And2ProfileGoalsAndOverrides(t *testing.T) {
	env := newTestEnv(t)
	profileID := store.DefaultPersonaID

	// 1. Update profile metadata (verify standard non-HTMX 303 redirect behavior too).
	metaRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/meta", url.Values{
		"name":             {"Alex Rivera"},
		"headline":         {"Staff TypeScript Engineer Moving to Go"},
		"home_stack":       {"TypeScript & Node.js"},
		"years_experience": {"6.5"},
	}, false)
	if metaRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /meta (non-HTMX) status = %d, want 303", metaRec.Code)
	}

	// 2. Add an owned skill (Docker = 13 at Intermediate = 2) via HTMX.
	addSkillRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/skills", url.Values{
		"skill_id": {"13"},
		"level":    {"2"},
		"years":    {"1.5"},
	}, true)
	if addSkillRec.Code != http.StatusOK {
		t.Fatalf("POST /skills status = %d, want 200; body=%s", addSkillRec.Code, addSkillRec.Body.String())
	}
	snapAfterSkill := env.getJSONSnapshot(t, profileID)
	if got := snapAfterSkill.Profile.Skills[13]; got.Level != domain.LevelIntermediate {
		t.Fatalf("expected Docker (13) at Intermediate in profile skills, got %+v", got)
	}
	if snapAfterSkill.LastDiff == nil || !snapAfterSkill.LastDiff.HasChanges {
		t.Fatalf("expected PathDiff recorded after adding owned skill Docker, got %+v", snapAfterSkill.LastDiff)
	}

	// Delete an owned skill and verify removal.
	delSkillRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/skills/13/delete", nil, true)
	if delSkillRec.Code != http.StatusOK {
		t.Fatalf("POST /skills/13/delete status = %d, want 200", delSkillRec.Code)
	}
	snapAfterDel := env.getJSONSnapshot(t, profileID)
	if _, exists := snapAfterDel.Profile.Skills[13]; exists {
		t.Fatalf("expected Docker (13) deleted from owned skills")
	}

	// 3. Switch curated preset goal to Full-Stack TypeScript & Next.js.
	presetRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/goal/preset", url.Values{
		"preset_id": {"fullstack-nextjs-ts"},
	}, true)
	if presetRec.Code != http.StatusOK {
		t.Fatalf("POST /goal/preset status = %d, want 200", presetRec.Code)
	}
	if !strings.Contains(presetRec.Body.String(), "Switched target goal to Full-Stack TypeScript") {
		t.Errorf("expected PathDiff reason in workspace HTML after preset switch")
	}
	snapPreset := env.getJSONSnapshot(t, profileID)
	if snapPreset.Profile.Goal.PresetID != "fullstack-nextjs-ts" {
		t.Fatalf("Goal.PresetID = %q, want fullstack-nextjs-ts", snapPreset.Profile.Goal.PresetID)
	}

	// 4. Submit custom free-text goal interpreted by Gemini (filtering hallucinated ID 999999).
	customRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/goal/custom", url.Values{
		"goal_text": {"Build a cloud-native Go API with PostgreSQL, Redis, Docker, and GitHub Actions"},
	}, true)
	if customRec.Code != http.StatusOK {
		t.Fatalf("POST /goal/custom status = %d, want 200", customRec.Code)
	}
	if !strings.Contains(customRec.Body.String(), "Gemini mapped your cloud-native Go API goal") {
		t.Errorf("expected Gemini rationale in workspace HTML after custom goal")
	}
	snapCustom := env.getJSONSnapshot(t, profileID)
	if snapCustom.Profile.Goal.Mode != domain.GoalModeCustom {
		t.Fatalf("Goal.Mode = %q, want custom", snapCustom.Profile.Goal.Mode)
	}
	for _, tgt := range snapCustom.Profile.Goal.Targets {
		if tgt.SkillID == 999999 {
			t.Fatalf("hallucinated skill ID 999999 leaked into profile targets")
		}
	}

	// 5. Add manual include override (Kubernetes = 88 -> pulls in DevOps = 177 prerequisite) & exclude Redis (19).
	incRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/overrides", url.Values{
		"action":       {"include"},
		"skill_id":     {"88"},
		"target_level": {"2"},
	}, true)
	if incRec.Code != http.StatusOK {
		t.Fatalf("POST /overrides (include) status = %d, want 200", incRec.Code)
	}

	excRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/overrides", url.Values{
		"action":   {"exclude"},
		"skill_id": {"19"},
	}, true)
	if excRec.Code != http.StatusOK {
		t.Fatalf("POST /overrides (exclude) status = %d, want 200", excRec.Code)
	}

	snapOverrides := env.getJSONSnapshot(t, profileID)
	foundK8s, foundDevOpsPrereq, foundRedisExcluded := false, false, false
	for _, item := range snapOverrides.GapReport.Items {
		if item.SkillID == 88 && item.Source == domain.SourceManualAdd {
			foundK8s = true
		}
		if item.SkillID == 177 && item.Source == domain.SourcePrerequisite {
			foundDevOpsPrereq = true
		}
		if item.SkillID == 19 {
			t.Errorf("excluded Redis (19) should not appear in GapReport.Items")
		}
	}
	for _, ex := range snapOverrides.GapReport.Excluded {
		if ex.ID == 19 {
			foundRedisExcluded = true
		}
	}
	if !foundK8s || !foundDevOpsPrereq || !foundRedisExcluded {
		t.Fatalf("override flags mismatch: k8s=%v devopsPrereq=%v redisExcluded=%v",
			foundK8s, foundDevOpsPrereq, foundRedisExcluded)
	}

	// Clear Redis exclusion override and verify it returns to GapReport.Items.
	clearRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/overrides/19/clear", nil, true)
	if clearRec.Code != http.StatusOK {
		t.Fatalf("POST /overrides/19/clear status = %d, want 200", clearRec.Code)
	}
	snapCleared := env.getJSONSnapshot(t, profileID)
	if len(snapCleared.GapReport.Excluded) != 0 {
		t.Errorf("expected 0 excluded skills after clearing override, got %+v", snapCleared.GapReport.Excluded)
	}

	// 6. Create a brand-new learner profile via POST /profiles.
	createRec := env.doForm(t, http.MethodPost, "/profiles", url.Values{
		"name":             {"Priya Nair"},
		"headline":         {"Java Backend Engineer"},
		"home_stack":       {"Java & Spring"},
		"years_experience": {"4"},
		"preset_id":        {"go-cloud-microservices"},
	}, true)
	if createRec.Code != http.StatusOK {
		t.Fatalf("POST /profiles status = %d, want 200", createRec.Code)
	}
	if !strings.Contains(createRec.Body.String(), "Priya Nair") {
		t.Errorf("expected newly created profile Priya Nair in workspace HTML")
	}
}

func TestCapability3And4StepCompletionAndReopen(t *testing.T) {
	env := newTestEnv(t)
	// Maya Lin (persona-py-to-ai) has AI (1336) as root prerequisite unlocking AI Engineering (1574) & OpenAI API (558).
	profileID := "persona-py-to-ai"

	before := env.getJSONSnapshot(t, profileID)
	var upNextStep *domain.PathStep
	for i := range before.Steps {
		if before.Steps[i].Status == domain.StepUpNext {
			upNextStep = &before.Steps[i]
			break
		}
	}
	if upNextStep == nil {
		t.Fatalf("expected an up_next step on %s", profileID)
	}

	// Find a step that directly depends on upNextStep (if any) to verify prerequisite unlocking.
	dependentID := 0
	for _, st := range before.Steps {
		for _, pid := range st.PrerequisiteIDs {
			if pid == upNextStep.SkillID {
				dependentID = st.SkillID
				if st.Status != domain.StepPending {
					t.Fatalf("dependent step %s had status %s before parent completion, want pending", st.SkillName, st.Status)
				}
				break
			}
		}
		if dependentID != 0 {
			break
		}
	}

	completePath := fmt.Sprintf("/profiles/%s/steps/%d/complete", profileID, upNextStep.SkillID)
	compRec := env.doForm(t, http.MethodPost, completePath, nil, true)
	if compRec.Code != http.StatusOK {
		t.Fatalf("POST %s status = %d, want 200", completePath, compRec.Code)
	}

	after := env.getJSONSnapshot(t, profileID)
	if len(after.Steps) != len(before.Steps) {
		t.Fatalf("expected completed step to remain in Steps list: len before=%d, after=%d", len(before.Steps), len(after.Steps))
	}

	foundCompleted := false
	var newUpNext *domain.PathStep
	for i := range after.Steps {
		st := after.Steps[i]
		if st.SkillID == upNextStep.SkillID {
			foundCompleted = true
			if st.Status != domain.StepCompleted || st.CompletedAt == nil {
				t.Fatalf("expected step %d to be StepCompleted with CompletedAt, got %+v", st.SkillID, st)
			}
		}
		if st.Status == domain.StepUpNext {
			newUpNext = &after.Steps[i]
		}
	}
	if !foundCompleted {
		t.Fatalf("completed step %d missing from Steps", upNextStep.SkillID)
	}
	if newUpNext == nil || newUpNext.SkillID == upNextStep.SkillID {
		t.Fatalf("expected progress to advance to a new up_next step, got %+v", newUpNext)
	}

	// Complete any remaining root steps until dependentID unlocks to up_next!
	if dependentID != 0 {
		unlocked := false
		for guard := 0; guard < len(after.Steps); guard++ {
			currSnap := env.getJSONSnapshot(t, profileID)
			var currNext *domain.PathStep
			for i := range currSnap.Steps {
				if currSnap.Steps[i].SkillID == dependentID && currSnap.Steps[i].Status == domain.StepUpNext {
					unlocked = true
					break
				}
				if currSnap.Steps[i].Status == domain.StepUpNext {
					currNext = &currSnap.Steps[i]
				}
			}
			if unlocked || currNext == nil {
				break
			}
			p := fmt.Sprintf("/profiles/%s/steps/%d/complete", profileID, currNext.SkillID)
			if r := env.doForm(t, http.MethodPost, p, nil, true); r.Code != http.StatusOK {
				t.Fatalf("POST %s failed: %d", p, r.Code)
			}
		}
		if !unlocked {
			t.Fatalf("expected dependent step %d to unlock to up_next once prerequisites completed", dependentID)
		}
	}

	// Reopen the originally completed step and verify it transitions back from completed!
	reopenPath := fmt.Sprintf("/profiles/%s/steps/%d/reopen", profileID, upNextStep.SkillID)
	reopenRec := env.doForm(t, http.MethodPost, reopenPath, nil, true)
	if reopenRec.Code != http.StatusOK {
		t.Fatalf("POST %s status = %d, want 200", reopenPath, reopenRec.Code)
	}
	reopenedSnap := env.getJSONSnapshot(t, profileID)
	for _, st := range reopenedSnap.Steps {
		if st.SkillID == upNextStep.SkillID && st.Status == domain.StepCompleted {
			t.Fatalf("expected reopened step %d to no longer be completed", st.SkillID)
		}
		if dependentID != 0 && st.SkillID == dependentID && st.Status == domain.StepUpNext {
			t.Fatalf("expected dependent step %d to lock back to pending when prerequisite reopened", dependentID)
		}
	}
}

func TestExtension3VerificationQuizFlow(t *testing.T) {
	env := newTestEnv(t)
	profileID := store.DefaultPersonaID

	snap := env.getJSONSnapshot(t, profileID)
	var targetStep domain.PathStep
	for _, st := range snap.Steps {
		if st.Status == domain.StepUpNext {
			targetStep = st
			break
		}
	}
	if targetStep.SkillID == 0 {
		t.Fatal("expected non-zero up_next step")
	}

	quizURL := fmt.Sprintf("/profiles/%s/steps/%d/quiz", profileID, targetStep.SkillID)

	// 1. Fetch 2-question quiz partial.
	getRec := env.doForm(t, http.MethodGet, quizURL, nil, true)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", quizURL, getRec.Code)
	}
	if !strings.Contains(getRec.Body.String(), "context.Context") {
		t.Errorf("expected Gemini quiz question in GET %s HTML", quizURL)
	}

	// 2. Submit wrong answers (q0=0, q1=0 instead of 1, 1) -> shows explanations, does NOT complete step.
	wrongRec := env.doForm(t, http.MethodPost, quizURL, url.Values{
		"q0": {"0"},
		"q1": {"0"},
	}, true)
	if wrongRec.Code != http.StatusOK {
		t.Fatalf("POST %s (wrong answers) status = %d, want 200", quizURL, wrongRec.Code)
	}
	wrongHTML := wrongRec.Body.String()
	if !strings.Contains(wrongHTML, "context.Context carries deadlines") ||
		!strings.Contains(wrongHTML, "Complete Anyway") {
		t.Errorf("expected explanation and Complete Anyway option on wrong quiz submission, got: %s", wrongHTML)
	}

	afterWrong := env.getJSONSnapshot(t, profileID)
	for _, st := range afterWrong.Steps {
		if st.SkillID == targetStep.SkillID && st.Status == domain.StepCompleted {
			t.Fatalf("step %d should NOT be marked completed on wrong quiz answers", targetStep.SkillID)
		}
	}

	// 3. Submit right answers (q0=1, q1=1) -> marks step completed and retargets #workspace.
	rightRec := env.doForm(t, http.MethodPost, quizURL, url.Values{
		"q0": {"1"},
		"q1": {"1"},
	}, true)
	if rightRec.Code != http.StatusOK {
		t.Fatalf("POST %s (right answers) status = %d, want 200", quizURL, rightRec.Code)
	}
	if got := rightRec.Header().Get("HX-Retarget"); got != "#workspace" {
		t.Errorf("HX-Retarget = %q, want #workspace", got)
	}

	afterRight := env.getJSONSnapshot(t, profileID)
	completed := false
	for _, st := range afterRight.Steps {
		if st.SkillID == targetStep.SkillID && st.Status == domain.StepCompleted {
			completed = true
		}
	}
	if !completed {
		t.Fatalf("expected step %d to be marked completed after passing quiz", targetStep.SkillID)
	}
	if lvl := afterRight.Profile.Skills[targetStep.SkillID].Level; lvl < targetStep.TargetLevel {
		t.Errorf("expected profile skill %d upgraded to >= %v, got %v", targetStep.SkillID, targetStep.TargetLevel, lvl)
	}
}

func TestCapability5FaultInjectionAndCircuitBreaker(t *testing.T) {
	env := newTestEnv(t)
	profileID := store.DefaultPersonaID
	snap := env.getJSONSnapshot(t, profileID)
	stepID := snap.Steps[0].SkillID

	// 1. Activate http_503 fault mode via POST /agent/fault.
	faultRec := env.doForm(t, http.MethodPost, "/agent/fault", url.Values{
		"mode":       {string(domain.FaultHTTP503)},
		"profile_id": {profileID},
	}, true)
	if faultRec.Code != http.StatusOK {
		t.Fatalf("POST /agent/fault status = %d, want 200", faultRec.Code)
	}

	bridgeURL := fmt.Sprintf("/profiles/%s/steps/%d/bridge", profileID, stepID)

	// 2. Trigger bridge coaching twice to hit FailureThreshold (2) and trip circuit OPEN.
	for attempt := 1; attempt <= 2; attempt++ {
		rec := env.doForm(t, http.MethodPost, bridgeURL, nil, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("bridge coaching attempt %d during 503 outage returned HTTP %d, want 200 graceful fallback", attempt, rec.Code)
		}
	}

	// Verify UI and JSON health both report OPEN circuit and fallback coaching.
	afterOutage := env.getJSONSnapshot(t, profileID)
	if afterOutage.Agent.Circuit != domain.CircuitOpen {
		t.Fatalf("Agent.Circuit = %q, want %q", afterOutage.Agent.Circuit, domain.CircuitOpen)
	}
	if afterOutage.Agent.Fault != domain.FaultHTTP503 {
		t.Fatalf("Agent.Fault = %q, want %q", afterOutage.Agent.Fault, domain.FaultHTTP503)
	}
	if afterOutage.Agent.LastSource != "fallback" {
		t.Fatalf("Agent.LastSource = %q, want fallback", afterOutage.Agent.LastSource)
	}
	if afterOutage.Steps[0].Bridge.Source != "fallback" || afterOutage.Steps[0].Bridge.Analogy == "" {
		t.Fatalf("expected non-empty fallback bridge guide persisted, got %+v", afterOutage.Steps[0].Bridge)
	}

	uiRec := env.doForm(t, http.MethodGet, "/profiles/"+profileID, nil, false)
	if !strings.Contains(uiRec.Body.String(), "OPEN") {
		t.Errorf("expected OPEN circuit badge in rendered HTML during tripped circuit")
	}

	// 3. Reset circuit breaker via POST /agent/reset and confirm live Gemini coaching resumes.
	resetRec := env.doForm(t, http.MethodPost, "/agent/reset", url.Values{
		"profile_id": {profileID},
	}, true)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("POST /agent/reset status = %d, want 200", resetRec.Code)
	}

	liveRec := env.doForm(t, http.MethodPost, bridgeURL, nil, true)
	if liveRec.Code != http.StatusOK {
		t.Fatalf("POST %s after circuit reset status = %d, want 200", bridgeURL, liveRec.Code)
	}
	recovered := env.getJSONSnapshot(t, profileID)
	if recovered.Agent.Circuit != domain.CircuitClosed || recovered.Agent.Fault != domain.FaultNone {
		t.Fatalf("expected closed circuit and none fault after reset, got %+v", recovered.Agent)
	}
	if recovered.Steps[0].Bridge.Source != "gemini" {
		t.Fatalf("expected Gemini bridge after reset, got source=%q", recovered.Steps[0].Bridge.Source)
	}

	// 4. Verify POST /demo/reset resets demo personas cleanly.
	demoResetRec := env.doForm(t, http.MethodPost, "/demo/reset", nil, true)
	if demoResetRec.Code != http.StatusOK {
		t.Fatalf("POST /demo/reset status = %d, want 200", demoResetRec.Code)
	}
}

func TestJSONObservabilityEndpoints(t *testing.T) {
	env := newTestEnv(t)

	healthRec := env.doForm(t, http.MethodGet, "/api/health", nil, false)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /api/health status = %d, want 200", healthRec.Code)
	}
	if ct := healthRec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("GET /api/health Content-Type = %q, want application/json", ct)
	}

	var health healthPayload
	if err := json.Unmarshal(healthRec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode /api/health JSON: %v", err)
	}
	if health.Status != "ok" {
		t.Errorf("health.Status = %q, want ok", health.Status)
	}
	if health.SkillsLoaded != len(env.graph.All()) || health.SkillsLoaded == 0 {
		t.Errorf("health.SkillsLoaded = %d, want %d", health.SkillsLoaded, len(env.graph.All()))
	}
	if health.Agent.Provider != "gemini" || health.Agent.Circuit != domain.CircuitClosed {
		t.Errorf("unexpected health.Agent = %+v", health.Agent)
	}

	snap := env.getJSONSnapshot(t, store.DefaultPersonaID)
	if snap.Profile.ID != store.DefaultPersonaID {
		t.Errorf("snap.Profile.ID = %q, want %q", snap.Profile.ID, store.DefaultPersonaID)
	}
	if len(snap.GapReport.Items) == 0 || len(snap.Steps) == 0 {
		t.Errorf("expected non-empty gap_report and steps in /api/profiles/%s", strconv.Quote(store.DefaultPersonaID))
	}

	missingRec := env.doForm(t, http.MethodGet, "/api/profiles/does-not-exist", nil, false)
	if missingRec.Code != http.StatusNotFound {
		t.Errorf("GET /api/profiles/does-not-exist status = %d, want 404", missingRec.Code)
	}
}

func TestValidationNonHTMXAndAllFaultModes(t *testing.T) {
	env := newTestEnv(t)
	profileID := store.DefaultPersonaID
	snap := env.getJSONSnapshot(t, profileID)
	stepID := snap.Steps[0].SkillID

	t.Run("constructor_validation", func(t *testing.T) {
		if _, err := web.NewServer(nil, env.store, env.coach, nil); err == nil {
			t.Error("expected error when graph is nil")
		}
		if _, err := web.NewServer(env.graph, nil, env.coach, nil); err == nil {
			t.Error("expected error when store is nil")
		}
		if _, err := web.NewServer(env.graph, env.store, nil, nil); err == nil {
			t.Error("expected error when coach is nil")
		}
	})

	t.Run("input_validation_table", func(t *testing.T) {
		cases := []struct {
			name       string
			method     string
			path       string
			form       url.Values
			wantStatus int
		}{
			{
				name:       "empty_new_profile_name",
				method:     http.MethodPost,
				path:       "/profiles",
				form:       url.Values{"name": {"   "}},
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "unknown_skill_id_on_upsert",
				method:     http.MethodPost,
				path:       "/profiles/" + profileID + "/skills",
				form:       url.Values{"skill_id": {"999999"}, "level": {"2"}},
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "unknown_preset_id",
				method:     http.MethodPost,
				path:       "/profiles/" + profileID + "/goal/preset",
				form:       url.Values{"preset_id": {"non-existent-preset"}},
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "empty_custom_goal_text",
				method:     http.MethodPost,
				path:       "/profiles/" + profileID + "/goal/custom",
				form:       url.Values{"goal_text": {"  "}},
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "invalid_override_action",
				method:     http.MethodPost,
				path:       "/profiles/" + profileID + "/overrides",
				form:       url.Values{"skill_id": {"52"}, "action": {"destroy"}},
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "invalid_fault_mode",
				method:     http.MethodPost,
				path:       "/agent/fault",
				form:       url.Values{"mode": {"nuclear_meltdown"}},
				wantStatus: http.StatusBadRequest,
			},
			{
				name:       "unknown_step_id_on_bridge",
				method:     http.MethodPost,
				path:       "/profiles/" + profileID + "/steps/999999/bridge",
				form:       nil,
				wantStatus: http.StatusNotFound,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rec := env.doForm(t, tc.method, tc.path, tc.form, true)
				if rec.Code != tc.wantStatus {
					t.Errorf("%s %s status = %d, want %d", tc.method, tc.path, rec.Code, tc.wantStatus)
				}
			})
		}
	})

	t.Run("non_htmx_quiz_full_page_and_redirect", func(t *testing.T) {
		quizPath := fmt.Sprintf("/profiles/%s/steps/%d/quiz", profileID, stepID)

		getFull := env.doForm(t, http.MethodGet, quizPath, nil, false)
		if getFull.Code != http.StatusOK || !strings.Contains(getFull.Body.String(), "<!DOCTYPE html>") {
			t.Fatalf("non-HTMX GET quiz expected full HTML page 200 OK, got %d", getFull.Code)
		}

		wrongFull := env.doForm(t, http.MethodPost, quizPath, url.Values{"q0": {"0"}, "q1": {"0"}}, false)
		if wrongFull.Code != http.StatusOK || !strings.Contains(wrongFull.Body.String(), "Explanation:") {
			t.Fatalf("non-HTMX POST wrong quiz expected 200 OK full page with explanation, got %d", wrongFull.Code)
		}

		rightFull := env.doForm(t, http.MethodPost, quizPath, url.Values{"q0": {"1"}, "q1": {"1"}}, false)
		if rightFull.Code != http.StatusSeeOther {
			t.Fatalf("non-HTMX POST passing quiz expected 303 See Other redirect, got %d", rightFull.Code)
		}
	})

	t.Run("all_fault_modes_graceful_fallback", func(t *testing.T) {
		modes := []domain.FaultMode{
			domain.FaultHTTP429,
			domain.FaultTimeout,
			domain.FaultCorruptJSON,
		}
		for _, mode := range modes {
			t.Run(string(mode), func(t *testing.T) {
				env.doForm(t, http.MethodPost, "/agent/reset", url.Values{"profile_id": {profileID}}, true)
				faultRec := env.doForm(t, http.MethodPost, "/agent/fault", url.Values{
					"mode":       {string(mode)},
					"profile_id": {profileID},
				}, true)
				if faultRec.Code != http.StatusOK {
					t.Fatalf("activate fault %s status = %d, want 200", mode, faultRec.Code)
				}

				goalRec := env.doForm(t, http.MethodPost, "/profiles/"+profileID+"/goal/custom", url.Values{
					"goal_text": {"Build Kubernetes Terraform platform with Docker"},
				}, true)
				if goalRec.Code != http.StatusOK {
					t.Fatalf("custom goal under fault %s status = %d, want 200 graceful fallback", mode, goalRec.Code)
				}
			})
		}
	})
}
