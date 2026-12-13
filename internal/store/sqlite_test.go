package store_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"stackbridge/internal/domain"
	"stackbridge/internal/planner"
	"stackbridge/internal/store"
	"stackbridge/internal/taxonomy"
)

func loadRealGraph(t *testing.T) *taxonomy.Graph {
	t.Helper()
	g, err := taxonomy.LoadFromFile(filepath.Join("..", "..", "skills.json"))
	if err != nil {
		t.Fatalf("load skills.json: %v", err)
	}
	return g
}

func openStoreBackends(t *testing.T, graph *taxonomy.Graph, fn func(t *testing.T, s *store.Store, dsn string)) {
	t.Helper()

	backends := []struct {
		name   string
		newDSN func(t *testing.T) string
	}{
		{
			name: "in_memory",
			newDSN: func(t *testing.T) string {
				return ":memory:"
			},
		},
		{
			name: "temp_file_db",
			newDSN: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "test.db")
			},
		},
	}

	for _, tc := range backends {
		t.Run(tc.name, func(t *testing.T) {
			dsn := tc.newDSN(t)
			s, err := store.Open(context.Background(), dsn, graph)
			if err != nil {
				t.Fatalf("Open(%q): %v", dsn, err)
			}
			closed := false
			t.Cleanup(func() {
				if !closed {
					if err := s.Close(); err != nil {
						t.Errorf("Close(%q) in cleanup: %v", dsn, err)
					}
				}
			})

			fn(t, s, dsn)

			closed = true
			if err := s.Close(); err != nil {
				t.Fatalf("Close(%q): %v", dsn, err)
			}
		})
	}
}

func TestOpenValidation(t *testing.T) {
	graph := loadRealGraph(t)
	ctx := context.Background()

	tests := []struct {
		name  string
		dsn   string
		graph *taxonomy.Graph
	}{
		{name: "empty_dsn", dsn: "   ", graph: graph},
		{name: "nil_graph", dsn: ":memory:", graph: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, err := store.Open(ctx, tc.dsn, tc.graph)
			if err == nil {
				_ = s.Close()
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("expected ErrInvalidInput, got %v", err)
			}
		})
	}
}

func TestAutomaticSeedingOfDemoPersonas(t *testing.T) {
	graph := loadRealGraph(t)

	type expectedPersona struct {
		id         string
		name       string
		headline   string
		homeStack  string
		years      float64
		presetID   string
		skillCount int
		skills     map[string]domain.SkillLevel
	}

	expected := []expectedPersona{
		{
			id:         "persona-ts-to-go",
			name:       "Alex Rivera",
			headline:   "Senior TypeScript & Node.js Engineer",
			homeStack:  "TypeScript (Node.js)",
			years:      5.0,
			presetID:   "go-cloud-microservices",
			skillCount: 7,
			skills: map[string]domain.SkillLevel{
				"JavaScript": domain.LevelAdvanced,
				"TypeScript": domain.LevelAdvanced,
				"Node.js":    domain.LevelAdvanced,
				"Express.js": domain.LevelAdvanced,
				"Git":        domain.LevelAdvanced,
				"REST API":   domain.LevelIntermediate,
				"SQL":        domain.LevelBeginner,
			},
		},
		{
			id:         "persona-py-to-ai",
			name:       "Maya Lin",
			headline:   "Python Data Analyst",
			homeStack:  "Python",
			years:      3.0,
			presetID:   "ai-rag-engineer",
			skillCount: 5,
			skills: map[string]domain.SkillLevel{
				"Python": domain.LevelIntermediate,
				"Pandas": domain.LevelAdvanced,
				"NumPy":  domain.LevelIntermediate,
				"SQL":    domain.LevelIntermediate,
				"Git":    domain.LevelIntermediate,
			},
		},
		{
			id:         "persona-php-to-k8s",
			name:       "Samir Patel",
			headline:   "Backend PHP & Laravel Developer",
			homeStack:  "PHP",
			years:      6.0,
			presetID:   "k8s-platform-devops",
			skillCount: 6,
			skills: map[string]domain.SkillLevel{
				"PHP":     domain.LevelAdvanced,
				"Laravel": domain.LevelAdvanced,
				"MySQL":   domain.LevelAdvanced,
				"Linux":   domain.LevelIntermediate,
				"Git":     domain.LevelAdvanced,
				"Docker":  domain.LevelBeginner,
			},
		},
	}

	openStoreBackends(t, graph, func(t *testing.T, s *store.Store, _ string) {
		ctx := context.Background()

		profiles, err := s.ListProfiles(ctx)
		if err != nil {
			t.Fatalf("ListProfiles: %v", err)
		}
		if len(profiles) != len(expected) {
			t.Fatalf("expected %d seeded personas, got %d", len(expected), len(profiles))
		}

		for i, exp := range expected {
			got := profiles[i]
			if got.ID != exp.id || got.Name != exp.name || got.Headline != exp.headline || got.HomeStack != exp.homeStack {
				t.Fatalf("persona[%d] identity mismatch: got %+v", i, got)
			}
			if got.YearsExperience != exp.years {
				t.Fatalf("persona[%d] years = %v, want %v", i, got.YearsExperience, exp.years)
			}
			if got.Goal.Mode != domain.GoalModePreset || got.Goal.PresetID != exp.presetID || len(got.Goal.Targets) == 0 {
				t.Fatalf("persona[%d] goal mismatch: %+v", i, got.Goal)
			}
			if got.Skills == nil || got.Overrides == nil {
				t.Fatalf("persona[%d] expected non-nil maps", i)
			}
			if len(got.Skills) != exp.skillCount {
				t.Fatalf("persona %s skills count = %d, want %d", exp.id, len(got.Skills), exp.skillCount)
			}

			// Verify every owned skill and goal target exists in skills.json.
			for id, us := range got.Skills {
				node, ok := graph.Get(id)
				if !ok {
					t.Fatalf("persona %s owns invalid skill ID %d", exp.id, id)
				}
				if wantLvl, exists := exp.skills[node.Name]; !exists || us.Level != wantLvl {
					t.Fatalf("persona %s skill %q level = %v, want %v (exists=%v)", exp.id, node.Name, us.Level, wantLvl, exists)
				}
			}
			for _, target := range got.Goal.Targets {
				if _, ok := graph.Get(target.SkillID); !ok {
					t.Fatalf("persona %s goal references invalid target ID %d", exp.id, target.SkillID)
				}
			}

			ws, err := s.GetWorkspace(ctx, exp.id)
			if err != nil {
				t.Fatalf("GetWorkspace(%q): %v", exp.id, err)
			}
			if len(ws.Steps) == 0 {
				t.Fatalf("persona %s expected non-empty computed learning path steps", exp.id)
			}
			if ws.LastDiff != nil {
				t.Fatalf("persona %s expected nil initial LastDiff, got %+v", exp.id, ws.LastDiff)
			}
			if len(ws.History) != 0 {
				t.Fatalf("persona %s expected empty initial History, got %d items", exp.id, len(ws.History))
			}

			seenOrder := make(map[int]int, len(ws.Steps))
			upNextCount := 0
			for idx, step := range ws.Steps {
				if step.OrderIndex != idx+1 {
					t.Fatalf("persona %s step[%d] OrderIndex = %d, want %d", exp.id, idx, step.OrderIndex, idx+1)
				}
				if _, ok := graph.Get(step.SkillID); !ok {
					t.Fatalf("persona %s step references invalid skill ID %d", exp.id, step.SkillID)
				}
				for _, pid := range step.PrerequisiteIDs {
					if _, seen := seenOrder[pid]; !seen {
						t.Fatalf("persona %s step %d (%s) appears before prerequisite %d", exp.id, step.SkillID, step.SkillName, pid)
					}
				}
				if step.Status == domain.StepUpNext {
					upNextCount++
				}
				seenOrder[step.SkillID] = step.OrderIndex
			}
			if upNextCount != 1 {
				t.Fatalf("persona %s expected exactly 1 up_next step, got %d", exp.id, upNextCount)
			}
		}
	})
}

func TestGetWorkspaceFallbackAndNotFound(t *testing.T) {
	graph := loadRealGraph(t)

	openStoreBackends(t, graph, func(t *testing.T, s *store.Store, _ string) {
		ctx := context.Background()

		ws, err := s.GetWorkspace(ctx, "")
		if err != nil {
			t.Fatalf("GetWorkspace(\"\"): %v", err)
		}
		if ws.Profile.ID != store.DefaultPersonaID {
			t.Fatalf("default profile ID = %q, want %q", ws.Profile.ID, store.DefaultPersonaID)
		}
		if ws.Profile.Skills == nil || ws.Profile.Overrides == nil {
			t.Fatalf("expected non-nil Skills and Overrides maps on default workspace")
		}

		_, err = s.GetWorkspace(ctx, "does-not-exist")
		if err == nil {
			t.Fatalf("expected ErrNotFound for missing profile ID")
		}
		if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("expected errors.Is(err, domain.ErrNotFound), got %v", err)
		}
	})
}

func TestSaveWorkspaceRoundTripAndHistory(t *testing.T) {
	graph := loadRealGraph(t)

	openStoreBackends(t, graph, func(t *testing.T, s *store.Store, _ string) {
		ctx := context.Background()

		ws, err := s.GetWorkspace(ctx, "persona-ts-to-go")
		if err != nil {
			t.Fatalf("GetWorkspace: %v", err)
		}

		// Modify profile metadata, owned skills, and manual goal overrides.
		profile := ws.Profile
		profile.Headline = "Principal TypeScript -> Go Engineer"
		profile.YearsExperience = 6.5

		dockerNode, ok := graph.FindByName("Docker")
		if !ok {
			t.Fatal("Docker not found in graph")
		}
		k8sNode, ok := graph.FindByName("Kubernetes")
		if !ok {
			t.Fatal("Kubernetes not found in graph")
		}
		redisNode, ok := graph.FindByName("Redis")
		if !ok {
			t.Fatal("Redis not found in graph")
		}

		profile.Skills[dockerNode.ID] = domain.UserSkill{
			SkillID:   dockerNode.ID,
			SkillName: dockerNode.Name,
			Level:     domain.LevelIntermediate,
			Years:     1.5,
		}
		profile.Overrides[k8sNode.ID] = domain.GoalOverride{
			SkillID:     k8sNode.ID,
			Action:      domain.OverrideInclude,
			TargetLevel: domain.LevelIntermediate,
		}
		profile.Overrides[redisNode.ID] = domain.GoalOverride{
			SkillID: redisNode.ID,
			Action:  domain.OverrideExclude,
		}

		// Mark first step completed with custom Gemini BridgeGuide and CompletedAt timestamp.
		steps := make([]domain.PathStep, len(ws.Steps))
		copy(steps, ws.Steps)

		completedAt := time.Date(2026, 12, 12, 18, 30, 45, 123456000, time.UTC)
		steps[0].Status = domain.StepCompleted
		steps[0].CompletedAt = &completedAt
		steps[0].Bridge = domain.BridgeGuide{
			FromSkills:       []string{"TypeScript", "Node.js"},
			Analogy:          "Compare Go http.Handler middleware composition with Express.js middleware chains.",
			MentalModelShift: "Move from async/await Promise chains to goroutine-per-request with context.Context.",
			MicroTask:        "Write an net/http middleware that attaches a request deadline via context.WithTimeout.",
			Source:           "gemini",
		}
		profile.Skills[steps[0].SkillID] = domain.UserSkill{
			SkillID:   steps[0].SkillID,
			SkillName: steps[0].SkillName,
			Level:     steps[0].TargetLevel,
			Years:     0.5,
		}

		// Recompute path preserving completed step + custom Gemini bridge guide.
		report := planner.AnalyzeGaps(graph, profile)
		recomputedSteps, diff := planner.BuildPath(graph, profile, report, steps, "completed first step and adjusted scope")
		if !diff.HasChanges {
			t.Fatalf("expected diff.HasChanges == true, got %+v", diff)
		}

		if err := s.SaveWorkspace(ctx, profile, recomputedSteps, &diff); err != nil {
			t.Fatalf("SaveWorkspace: %v", err)
		}

		// Saving with diff == nil or diff.HasChanges == false must not append noise events.
		if err := s.SaveWorkspace(ctx, profile, recomputedSteps, nil); err != nil {
			t.Fatalf("SaveWorkspace(nil diff): %v", err)
		}
		unchangedDiff := domain.PathDiff{HasChanges: false, Summary: "unchanged"}
		if err := s.SaveWorkspace(ctx, profile, recomputedSteps, &unchangedDiff); err != nil {
			t.Fatalf("SaveWorkspace(unchanged diff): %v", err)
		}

		reloaded, err := s.GetWorkspace(ctx, "persona-ts-to-go")
		if err != nil {
			t.Fatalf("GetWorkspace after save: %v", err)
		}

		if reloaded.Profile.Headline != profile.Headline || reloaded.Profile.YearsExperience != 6.5 {
			t.Fatalf("reloaded profile metadata mismatch: %+v", reloaded.Profile)
		}
		if gotDocker, ok := reloaded.Profile.Skills[dockerNode.ID]; !ok || gotDocker.Level != domain.LevelIntermediate || gotDocker.Years != 1.5 {
			t.Fatalf("reloaded Docker skill mismatch: %+v (ok=%v)", gotDocker, ok)
		}
		if gotInc, ok := reloaded.Profile.Overrides[k8sNode.ID]; !ok || gotInc.Action != domain.OverrideInclude || gotInc.TargetLevel != domain.LevelIntermediate {
			t.Fatalf("reloaded include override mismatch: %+v (ok=%v)", gotInc, ok)
		}
		if gotExc, ok := reloaded.Profile.Overrides[redisNode.ID]; !ok || gotExc.Action != domain.OverrideExclude {
			t.Fatalf("reloaded exclude override mismatch: %+v (ok=%v)", gotExc, ok)
		}

		if len(reloaded.Steps) != len(recomputedSteps) {
			t.Fatalf("reloaded steps count = %d, want %d", len(reloaded.Steps), len(recomputedSteps))
		}

		foundCompleted := false
		for _, st := range reloaded.Steps {
			if st.SkillID == steps[0].SkillID {
				foundCompleted = true
				if st.Status != domain.StepCompleted {
					t.Fatalf("completed step status = %s, want completed", st.Status)
				}
				if st.CompletedAt == nil || !st.CompletedAt.Equal(completedAt) {
					t.Fatalf("completed step CompletedAt = %v, want %v", st.CompletedAt, completedAt)
				}
				if !reflect.DeepEqual(st.Bridge, steps[0].Bridge) {
					t.Fatalf("completed step Bridge = %+v, want %+v", st.Bridge, steps[0].Bridge)
				}
			}
		}
		if !foundCompleted {
			t.Fatalf("expected completed step %d to be preserved in reloaded steps", steps[0].SkillID)
		}

		if reloaded.LastDiff == nil {
			t.Fatal("expected non-nil LastDiff after SaveWorkspace with changes")
		}
		if reloaded.LastDiff.Summary != diff.Summary || reloaded.LastDiff.Reason != diff.Reason {
			t.Fatalf("LastDiff mismatch: got %+v, want %+v", *reloaded.LastDiff, diff)
		}
		if len(reloaded.History) != 1 {
			t.Fatalf("History len = %d, want 1", len(reloaded.History))
		}

		// Record 11 more diff events (12 total) and confirm History caps at 10 newest-first.
		for i := 2; i <= 12; i++ {
			ev := domain.PathDiff{
				HasChanges:         true,
				Reason:             fmt.Sprintf("recalc-%d", i),
				PreservedCompleted: []string{steps[0].SkillName},
				AddedSkills:        []string{"Kubernetes"},
				RemovedSkills:      []string{},
				PreviousNext:       "API",
				NewNext:            "Golang",
				Summary:            fmt.Sprintf("Summary #%d", i),
				CreatedAt:          completedAt.Add(time.Duration(i) * time.Minute),
			}
			if err := s.SaveWorkspace(ctx, profile, recomputedSteps, &ev); err != nil {
				t.Fatalf("SaveWorkspace event %d: %v", i, err)
			}
		}

		capped, err := s.GetWorkspace(ctx, "persona-ts-to-go")
		if err != nil {
			t.Fatalf("GetWorkspace capped history: %v", err)
		}
		if len(capped.History) != 10 {
			t.Fatalf("expected History capped at 10 events, got %d", len(capped.History))
		}
		if capped.LastDiff == nil || capped.LastDiff.Reason != "recalc-12" {
			t.Fatalf("expected LastDiff to be recalc-12, got %+v", capped.LastDiff)
		}
		if capped.History[0].Reason != "recalc-12" || capped.History[9].Reason != "recalc-3" {
			t.Fatalf("unexpected newest-first history bounds: first=%q last=%q", capped.History[0].Reason, capped.History[9].Reason)
		}
	})
}

func TestCreateProfileAndResetDemoPersonas(t *testing.T) {
	graph := loadRealGraph(t)

	openStoreBackends(t, graph, func(t *testing.T, s *store.Store, _ string) {
		ctx := context.Background()

		// Create a brand-new custom learner profile.
		jsNode, _ := graph.FindByName("JavaScript")
		customTargets := graph.MatchFreeTextGoal("Build fullstack Next.js TypeScript dashboard with PostgreSQL")
		customProfile := domain.SkillProfile{
			ID:              "learner-jordan-custom",
			Name:            "Jordan Lee",
			Headline:        "Frontend Designer Moving Full-Stack",
			HomeStack:       "HTML/CSS & JavaScript",
			YearsExperience: 2.0,
			Skills: map[int]domain.UserSkill{
				jsNode.ID: {
					SkillID:   jsNode.ID,
					SkillName: jsNode.Name,
					Level:     domain.LevelBeginner,
					Years:     2.0,
				},
			},
			Goal: domain.GoalSpec{
				Mode:        domain.GoalModeCustom,
				Title:       "Full-Stack Next.js Dashboard",
				Description: "Build fullstack Next.js TypeScript dashboard with PostgreSQL",
				Targets:     customTargets,
			},
			Overrides: map[int]domain.GoalOverride{},
		}
		customReport := planner.AnalyzeGaps(graph, customProfile)
		customSteps, _ := planner.BuildPath(graph, customProfile, customReport, nil, "new profile")

		if err := s.CreateProfile(ctx, customProfile, customSteps); err != nil {
			t.Fatalf("CreateProfile: %v", err)
		}

		// Duplicate CreateProfile must return ErrInvalidInput rather than clobbering.
		if err := s.CreateProfile(ctx, customProfile, customSteps); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("expected ErrInvalidInput on duplicate CreateProfile, got %v", err)
		}

		profiles, err := s.ListProfiles(ctx)
		if err != nil {
			t.Fatalf("ListProfiles after CreateProfile: %v", err)
		}
		if len(profiles) != 4 || profiles[3].ID != customProfile.ID {
			t.Fatalf("expected custom profile at index 3 of 4 profiles, got %+v", profiles)
		}

		// Mutate Alex Rivera's demo persona and record a diff event.
		alexWS, err := s.GetWorkspace(ctx, store.DefaultPersonaID)
		if err != nil {
			t.Fatalf("GetWorkspace Alex: %v", err)
		}
		alexWS.Profile.Headline = "Modified Headline"
		alexWS.Profile.Overrides[jsNode.ID] = domain.GoalOverride{
			SkillID: jsNode.ID,
			Action:  domain.OverrideExclude,
		}
		mutDiff := domain.PathDiff{
			HasChanges: true,
			Reason:     "manual mutation",
			Summary:    "Mutated Alex workspace.",
		}
		if err := s.SaveWorkspace(ctx, alexWS.Profile, alexWS.Steps[:1], &mutDiff); err != nil {
			t.Fatalf("SaveWorkspace mutation: %v", err)
		}

		// Reset demo personas and verify Alex is restored cleanly while Jordan remains intact.
		defaultID, err := s.ResetDemoPersonas(ctx, graph)
		if err != nil {
			t.Fatalf("ResetDemoPersonas: %v", err)
		}
		if defaultID != "persona-ts-to-go" {
			t.Fatalf("ResetDemoPersonas returned %q, want %q", defaultID, "persona-ts-to-go")
		}

		resetAlex, err := s.GetWorkspace(ctx, defaultID)
		if err != nil {
			t.Fatalf("GetWorkspace after reset: %v", err)
		}
		if resetAlex.Profile.Headline != "Senior TypeScript & Node.js Engineer" {
			t.Fatalf("expected reset headline, got %q", resetAlex.Profile.Headline)
		}
		if len(resetAlex.Profile.Overrides) != 0 {
			t.Fatalf("expected 0 overrides after reset, got %d", len(resetAlex.Profile.Overrides))
		}
		if resetAlex.LastDiff != nil || len(resetAlex.History) != 0 {
			t.Fatalf("expected empty diff history after reset, got LastDiff=%+v History=%d", resetAlex.LastDiff, len(resetAlex.History))
		}
		if len(resetAlex.Steps) <= 1 {
			t.Fatalf("expected full initial step list restored after reset, got %d steps", len(resetAlex.Steps))
		}

		jordanWS, err := s.GetWorkspace(ctx, customProfile.ID)
		if err != nil {
			t.Fatalf("expected custom profile preserved across ResetDemoPersonas: %v", err)
		}
		if jordanWS.Profile.Name != "Jordan Lee" || len(jordanWS.Steps) != len(customSteps) {
			t.Fatalf("custom profile corrupted after reset: %+v", jordanWS)
		}
	})
}

func TestPersistenceAcrossReopenOnFileDB(t *testing.T) {
	graph := loadRealGraph(t)
	ctx := context.Background()
	dsn := filepath.Join(t.TempDir(), "reopen.db")

	s1, err := store.Open(ctx, dsn, graph)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}

	ws, err := s1.GetWorkspace(ctx, store.DefaultPersonaID)
	if err != nil {
		_ = s1.Close()
		t.Fatalf("GetWorkspace: %v", err)
	}
	ws.Profile.Headline = "Persisted Across Restart"
	diff := domain.PathDiff{
		HasChanges: true,
		Reason:     "restart persistence check",
		Summary:    "Saved before close.",
	}
	if err := s1.SaveWorkspace(ctx, ws.Profile, ws.Steps, &diff); err != nil {
		_ = s1.Close()
		t.Fatalf("SaveWorkspace: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}

	// Reopening the same file must NOT overwrite existing profiles via EnsureSeeded.
	s2, err := store.Open(ctx, dsn, graph)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	ws2, err := s2.GetWorkspace(ctx, store.DefaultPersonaID)
	if err != nil {
		_ = s2.Close()
		t.Fatalf("second GetWorkspace: %v", err)
	}
	if ws2.Profile.Headline != "Persisted Across Restart" {
		_ = s2.Close()
		t.Fatalf("Headline after reopen = %q, want %q", ws2.Profile.Headline, "Persisted Across Restart")
	}
	if ws2.LastDiff == nil || ws2.LastDiff.Summary != "Saved before close." {
		_ = s2.Close()
		t.Fatalf("LastDiff after reopen = %+v", ws2.LastDiff)
	}
	if err := s2.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
