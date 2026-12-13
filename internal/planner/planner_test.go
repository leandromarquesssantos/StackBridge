package planner

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"stackbridge/internal/domain"
	"stackbridge/internal/taxonomy"
)

func loadTestGraph(t *testing.T) *taxonomy.Graph {
	t.Helper()
	path := filepath.Join("..", "..", "skills.json")
	g, err := taxonomy.LoadFromFile(path)
	if err != nil {
		t.Fatalf("LoadFromFile(%q) failed: %v", path, err)
	}
	return g
}

func TestAnalyzeGapsClassificationPrerequisitesAndOverrides(t *testing.T) {
	g := loadTestGraph(t)

	tests := []struct {
		name              string
		profile           domain.SkillProfile
		wantKinds         map[int]domain.GapKind
		wantLevels        map[int]domain.SkillLevel
		wantSources       map[int]domain.GapSource
		wantExcludedIDs   []int
		wantMissingCount  int
		wantLevelUpCount  int
		wantMasteredCount int
	}{
		{
			name: "classifies missing, level_up, mastered and injects multi-hop prerequisites",
			profile: domain.SkillProfile{
				ID:   "p1",
				Name: "Alex",
				Skills: map[int]domain.UserSkill{
					7:  {SkillID: 7, SkillName: "JavaScript", Level: domain.LevelAdvanced, Years: 5},  // Mastered (>= L2 prereq)
					33: {SkillID: 33, SkillName: "Node.js", Level: domain.LevelBeginner, Years: 1},    // LevelUp (L1 < L2 prereq for Next.js L3)
					52: {SkillID: 52, SkillName: "Golang", Level: domain.LevelBeginner, Years: 0.5},   // LevelUp (L1 < L2 goal)
				},
				Goal: domain.GoalSpec{
					Mode:  domain.GoalModeCustom,
					Title: "Next.js + Go + Postgres",
					Targets: []domain.TargetSkill{
						{SkillID: 113, TargetLevel: domain.LevelAdvanced},    // Next.js -> injects Node.js (33, L2) & JS (7, L2)
						{SkillID: 14, TargetLevel: domain.LevelIntermediate}, // PostgreSQL -> injects SQL (92, L1)
						{SkillID: 52, TargetLevel: domain.LevelIntermediate}, // Golang
						{SkillID: 999999, TargetLevel: domain.LevelAdvanced}, // Unknown ID must be discarded
					},
				},
			},
			wantKinds: map[int]domain.GapKind{
				7:   domain.GapMastered,
				33:  domain.GapLevelUp,
				113: domain.GapMissing,
				92:  domain.GapMissing,
				14:  domain.GapMissing,
				52:  domain.GapLevelUp,
			},
			wantLevels: map[int]domain.SkillLevel{
				7:   domain.LevelIntermediate,
				33:  domain.LevelIntermediate,
				113: domain.LevelAdvanced,
				92:  domain.LevelBeginner,
				14:  domain.LevelIntermediate,
				52:  domain.LevelIntermediate,
			},
			wantSources: map[int]domain.GapSource{
				7:   domain.SourcePrerequisite,
				33:  domain.SourcePrerequisite,
				113: domain.SourceGoal,
				92:  domain.SourcePrerequisite,
				14:  domain.SourceGoal,
				52:  domain.SourceGoal,
			},
			wantMissingCount:  3,
			wantLevelUpCount:  2,
			wantMasteredCount: 1,
		},
		{
			name: "applies manual include/raise and exclude overrides cleanly",
			profile: domain.SkillProfile{
				ID:   "p2",
				Name: "Sam",
				Goal: domain.GoalSpec{
					Mode: domain.GoalModePreset,
					Targets: []domain.TargetSkill{
						{SkillID: 521, TargetLevel: domain.LevelIntermediate}, // Playwright -> Automation Testing (414, L1) -> QA (386, L1)
						{SkillID: 19, TargetLevel: domain.LevelIntermediate},  // Redis (will be excluded)
					},
				},
				Overrides: map[int]domain.GoalOverride{
					19:  {SkillID: 19, Action: domain.OverrideExclude},                                        // Exclude Redis
					386: {SkillID: 386, Action: domain.OverrideExclude},                                       // Exclude ancestor QA
					13:  {SkillID: 13, Action: domain.OverrideInclude, TargetLevel: domain.LevelIntermediate}, // Manually add Docker
					521: {SkillID: 521, Action: domain.OverrideInclude, TargetLevel: domain.LevelAdvanced},    // Raise Playwright L2 -> L3
				},
			},
			wantKinds: map[int]domain.GapKind{
				414: domain.GapMissing, // Automation Testing raised to L2 because Playwright was raised to L3
				521: domain.GapMissing,
				13:  domain.GapMissing,
			},
			wantLevels: map[int]domain.SkillLevel{
				414: domain.LevelIntermediate,
				521: domain.LevelAdvanced,
				13:  domain.LevelIntermediate,
			},
			wantSources: map[int]domain.GapSource{
				414: domain.SourcePrerequisite,
				521: domain.SourceGoal,
				13:  domain.SourceManualAdd,
			},
			wantExcludedIDs:   []int{386, 19}, // QA, Redis
			wantMissingCount:  3,
			wantLevelUpCount:  0,
			wantMasteredCount: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report := AnalyzeGaps(g, tc.profile)

			if report.MissingCount != tc.wantMissingCount ||
				report.LevelUpCount != tc.wantLevelUpCount ||
				report.MasteredCount != tc.wantMasteredCount {
				t.Fatalf("counts = (missing=%d, levelUp=%d, mastered=%d), want (%d, %d, %d); items=%+v",
					report.MissingCount, report.LevelUpCount, report.MasteredCount,
					tc.wantMissingCount, tc.wantLevelUpCount, tc.wantMasteredCount, report.Items)
			}

			if len(report.Items) != len(tc.wantKinds) {
				t.Fatalf("len(report.Items) = %d, want %d: %+v", len(report.Items), len(tc.wantKinds), report.Items)
			}

			// Verify deterministic depth ascending sort.
			for i := 1; i < len(report.Items); i++ {
				dPrev := g.Depth(report.Items[i-1].SkillID)
				dCurr := g.Depth(report.Items[i].SkillID)
				if dPrev > dCurr {
					t.Errorf("report.Items not sorted by depth at %d: %s (depth %d) before %s (depth %d)",
						i, report.Items[i-1].SkillName, dPrev, report.Items[i].SkillName, dCurr)
				}
			}

			for _, item := range report.Items {
				if gotKind := item.Kind; gotKind != tc.wantKinds[item.SkillID] {
					t.Errorf("skill %d (%s) Kind = %q, want %q", item.SkillID, item.SkillName, gotKind, tc.wantKinds[item.SkillID])
				}
				if gotLvl := item.TargetLevel; gotLvl != tc.wantLevels[item.SkillID] {
					t.Errorf("skill %d (%s) TargetLevel = %v, want %v", item.SkillID, item.SkillName, gotLvl, tc.wantLevels[item.SkillID])
				}
				if gotSrc := item.Source; gotSrc != tc.wantSources[item.SkillID] {
					t.Errorf("skill %d (%s) Source = %q, want %q", item.SkillID, item.SkillName, gotSrc, tc.wantSources[item.SkillID])
				}
			}

			if len(report.Excluded) != len(tc.wantExcludedIDs) {
				t.Fatalf("len(report.Excluded) = %d, want %d (%+v)", len(report.Excluded), len(tc.wantExcludedIDs), report.Excluded)
			}
			for i, wantID := range tc.wantExcludedIDs {
				if report.Excluded[i].ID != wantID {
					t.Errorf("Excluded[%d].ID = %d, want %d", i, report.Excluded[i].ID, wantID)
				}
			}
		})
	}
}

func TestBuildPathTopologicalOrderAndUnlocking(t *testing.T) {
	g := loadTestGraph(t)

	// Learner is a C# / .NET developer moving into Playwright + Next.js.
	// C# (91, L3) and MSSQL (68, L3) are owned strengths for Stack Bridge analogies;
	// HTML (21, L2) is already mastered in baseline profile so it must NOT create a PathStep.
	profile := domain.SkillProfile{
		ID:        "dotnet-dev",
		Name:      "Jordan",
		HomeStack: "C# / .NET",
		Skills: map[int]domain.UserSkill{
			91: {SkillID: 91, SkillName: "C#", Level: domain.LevelAdvanced, Years: 6},
			68: {SkillID: 68, SkillName: "MSSQL", Level: domain.LevelAdvanced, Years: 5},
			21: {SkillID: 21, SkillName: "HTML", Level: domain.LevelIntermediate, Years: 4},
		},
		Goal: domain.GoalSpec{
			Mode:  domain.GoalModeCustom,
			Title: "Playwright + Next.js",
			Targets: []domain.TargetSkill{
				{SkillID: 521, TargetLevel: domain.LevelAdvanced},     // Playwright -> Automation Testing (414) -> QA (386)
				{SkillID: 113, TargetLevel: domain.LevelAdvanced},     // Next.js -> Node.js (33) -> JavaScript (7)
				{SkillID: 21, TargetLevel: domain.LevelIntermediate},  // HTML (baseline mastered!)
			},
		},
	}

	report := AnalyzeGaps(g, profile)
	steps, initialDiff := BuildPath(g, profile, report, nil, "initial")

	if initialDiff.HasChanges {
		t.Errorf("expected initial PathDiff.HasChanges = false when prevSteps is empty")
	}
	// Expected 6 actionable steps: QA, JavaScript, Automation Testing, Node.js, Next.js, Playwright (HTML omitted).
	if len(steps) != 6 {
		t.Fatalf("expected 6 learning steps (excluding baseline-mastered HTML), got %d: %+v", len(steps), steps)
	}

	indexByID := make(map[int]int, len(steps))
	stepByID := make(map[int]domain.PathStep, len(steps))
	upNextCount := 0
	for i, st := range steps {
		if st.OrderIndex != i+1 {
			t.Errorf("step %d has OrderIndex=%d, want %d", i, st.OrderIndex, i+1)
		}
		indexByID[st.SkillID] = i
		stepByID[st.SkillID] = st
		if st.Status == domain.StepUpNext {
			upNextCount++
		}
		if st.EstimatedHours < 3 || st.EstimatedHours > 12 {
			t.Errorf("step %s EstimatedHours = %d, want in [3, 12]", st.SkillName, st.EstimatedHours)
		}
		if st.Phase == "" || st.MilestoneTask == "" {
			t.Errorf("step %s missing Phase (%q) or MilestoneTask (%q)", st.SkillName, st.Phase, st.MilestoneTask)
		}
		if !slices.Equal(st.Bridge.FromSkills, []string{"C#", "MSSQL"}) {
			t.Errorf("step %s Bridge.FromSkills = %v, want [C# MSSQL]", st.SkillName, st.Bridge.FromSkills)
		}
	}

	if _, hasHTML := stepByID[21]; hasHTML {
		t.Errorf("baseline-mastered HTML (21) should not appear in learning path steps")
	}
	if upNextCount != 1 {
		t.Errorf("expected exactly 1 StepUpNext, got %d", upNextCount)
	}

	// Verify strict topological order: QA < Automation Testing < Playwright and JS < Node.js < Next.js.
	if !(indexByID[386] < indexByID[414] && indexByID[414] < indexByID[521]) {
		t.Errorf("QA chain out of topological order: QA=%d, AutoTest=%d, Playwright=%d",
			indexByID[386], indexByID[414], indexByID[521])
	}
	if !(indexByID[7] < indexByID[33] && indexByID[33] < indexByID[113]) {
		t.Errorf("JS chain out of topological order: JS=%d, Node=%d, Next=%d",
			indexByID[7], indexByID[33], indexByID[113])
	}
	if !slices.Equal(stepByID[521].PrerequisiteIDs, []int{386, 414}) {
		t.Errorf("Playwright PrerequisiteIDs = %v, want [386 414]", stepByID[521].PrerequisiteIDs)
	}
	if !slices.Equal(stepByID[113].PrerequisiteNames, []string{"JavaScript", "Node.js"}) {
		t.Errorf("Next.js PrerequisiteNames = %v, want [JavaScript Node.js]", stepByID[113].PrerequisiteNames)
	}

	// Now simulate completing the first up_next step (JavaScript 7) with an LLM-enriched BridgeGuide!
	completedTime := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	for i := range steps {
		if steps[i].SkillID == 7 {
			steps[i].Status = domain.StepCompleted
			steps[i].CompletedAt = &completedTime
			steps[i].Bridge = domain.BridgeGuide{
				FromSkills: []string{"C#", "MSSQL"},
				Analogy:    "Custom Gemini bridge analogy for JavaScript",
				Source:     "gemini",
			}
			profile.Skills[7] = domain.UserSkill{
				SkillID:   7,
				SkillName: "JavaScript",
				Level:     steps[i].TargetLevel,
			}
		}
	}

	reportAfterJS := AnalyzeGaps(g, profile)
	stepsAfterJS, diffAfterJS := BuildPath(g, profile, reportAfterJS, steps, "completed JavaScript")

	if len(stepsAfterJS) != 6 {
		t.Fatalf("completed step JavaScript must remain visible in []PathStep (want 6 steps, got %d)", len(stepsAfterJS))
	}
	if stepsAfterJS[0].SkillID != 7 || stepsAfterJS[0].Status != domain.StepCompleted {
		t.Errorf("expected JavaScript to remain at front as StepCompleted, got %+v", stepsAfterJS[0])
	}
	if stepsAfterJS[0].CompletedAt == nil || !stepsAfterJS[0].CompletedAt.Equal(completedTime) {
		t.Errorf("expected CompletedAt to be preserved, got %v", stepsAfterJS[0].CompletedAt)
	}
	if stepsAfterJS[0].Bridge.Source != "gemini" || !strings.Contains(stepsAfterJS[0].Bridge.Analogy, "Custom Gemini") {
		t.Errorf("expected enriched Gemini bridge to be preserved, got %+v", stepsAfterJS[0].Bridge)
	}
	if !diffAfterJS.HasChanges || !slices.Contains(diffAfterJS.PreservedCompleted, "JavaScript") {
		t.Errorf("expected diffAfterJS to record change & preserve JavaScript, got %+v", diffAfterJS)
	}
}

func TestPathDiffMidJourneyScopeChangesPreserveProgress(t *testing.T) {
	g := loadTestGraph(t)

	profile := domain.SkillProfile{
		ID:   "mid-journey",
		Name: "Priya",
		Skills: map[int]domain.UserSkill{
			75: {SkillID: 75, SkillName: "Python", Level: domain.LevelAdvanced, Years: 5},
		},
		Goal: domain.GoalSpec{
			Mode:  domain.GoalModeCustom,
			Title: "Go Service",
			Targets: []domain.TargetSkill{
				{SkillID: 13, TargetLevel: domain.LevelIntermediate}, // Docker
				{SkillID: 52, TargetLevel: domain.LevelIntermediate}, // Golang
				{SkillID: 19, TargetLevel: domain.LevelIntermediate}, // Redis
			},
		},
	}

	report1 := AnalyzeGaps(g, profile)
	steps1, _ := BuildPath(g, profile, report1, nil, "initial")
	if len(steps1) != 3 {
		t.Fatalf("expected 3 initial steps, got %d", len(steps1))
	}

	// Complete Docker (13) and Golang (52) so 2 / 3 steps are done and Redis is Up Next.
	now := time.Now().UTC()
	for i := range steps1 {
		if steps1[i].SkillID == 13 || steps1[i].SkillID == 52 {
			steps1[i].Status = domain.StepCompleted
			steps1[i].CompletedAt = &now
			profile.Skills[steps1[i].SkillID] = domain.UserSkill{
				SkillID:   steps1[i].SkillID,
				SkillName: steps1[i].SkillName,
				Level:     steps1[i].TargetLevel,
			}
		} else if steps1[i].SkillID == 19 {
			steps1[i].Status = domain.StepUpNext
		}
	}

	// Mid-journey scope shift: add PostgreSQL (14 -> pulls in prerequisite SQL 92) and exclude Redis (19).
	profile.Overrides = map[int]domain.GoalOverride{
		14: {SkillID: 14, Action: domain.OverrideInclude, TargetLevel: domain.LevelIntermediate},
		19: {SkillID: 19, Action: domain.OverrideExclude},
	}

	report2 := AnalyzeGaps(g, profile)
	steps2, diff := BuildPath(g, profile, report2, steps1, "added PostgreSQL and removed Redis")

	if !diff.HasChanges {
		t.Fatalf("expected diff.HasChanges = true, got false")
	}
	if len(diff.PreservedCompleted) != 2 ||
		!slices.Contains(diff.PreservedCompleted, "Docker") ||
		!slices.Contains(diff.PreservedCompleted, "Golang") {
		t.Errorf("PreservedCompleted = %v, want [Docker Golang]", diff.PreservedCompleted)
	}
	if !slices.Equal(diff.AddedSkills, []string{"SQL", "PostgreSQL"}) {
		t.Errorf("AddedSkills = %v, want [SQL PostgreSQL]", diff.AddedSkills)
	}
	if !slices.Equal(diff.RemovedSkills, []string{"Redis"}) {
		t.Errorf("RemovedSkills = %v, want [Redis]", diff.RemovedSkills)
	}
	if diff.PreviousNext != "Redis" || diff.NewNext != "SQL" {
		t.Errorf("Next shift = (%q -> %q), want (Redis -> SQL)", diff.PreviousNext, diff.NewNext)
	}
	if !strings.Contains(diff.Summary, "Preserved 2 completed steps") ||
		!strings.Contains(diff.Summary, "SQL") {
		t.Errorf("unexpected diff.Summary = %q", diff.Summary)
	}

	// Verify new steps list has 4 steps: Docker (completed), Golang (completed), SQL (up_next), PostgreSQL (pending).
	if len(steps2) != 4 {
		t.Fatalf("expected 4 steps after scope update, got %d: %+v", len(steps2), steps2)
	}
	if steps2[2].SkillName != "SQL" || steps2[2].Status != domain.StepUpNext {
		t.Errorf("steps2[2] = %+v, want SQL (up_next)", steps2[2])
	}
	if steps2[3].SkillName != "PostgreSQL" || steps2[3].Status != domain.StepPending {
		t.Errorf("steps2[3] = %+v, want PostgreSQL (pending)", steps2[3])
	}

	// Idempotent recomputation with zero changes should report HasChanges == false.
	_, unchangedDiff := BuildPath(g, profile, report2, steps2, "no-op check")
	if unchangedDiff.HasChanges {
		t.Errorf("expected idempotent BuildPath to report HasChanges=false, got %+v", unchangedDiff)
	}
}
