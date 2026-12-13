package taxonomy

import (
	"path/filepath"
	"strings"
	"testing"

	"stackbridge/internal/domain"
)

func loadRealGraph(t *testing.T) *Graph {
	t.Helper()
	path := filepath.Join("..", "..", "skills.json")
	g, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("LoadFromFile(%q) failed: %v", path, err)
	}
	return g
}

func TestLoadRealSkillsJSONAndLookups(t *testing.T) {
	g := loadRealGraph(t)

	all := g.All()
	if len(all) != 100 {
		t.Fatalf("expected 100 skills in skills.json, got %d", len(all))
	}

	for i := 1; i < len(all); i++ {
		prev := strings.ToLower(all[i-1].Name)
		curr := strings.ToLower(all[i].Name)
		if prev > curr {
			t.Errorf("All() not sorted alphabetically at index %d: %q > %q", i, all[i-1].Name, all[i].Name)
		}
	}

	lookupTests := []struct {
		name     string
		query    string
		wantID   int
		wantName string
		wantOK   bool
	}{
		{name: "exact Golang", query: "Golang", wantID: 52, wantName: "Golang", wantOK: true},
		{name: "case-insensitive next.js", query: "  nExT.jS ", wantID: 113, wantName: "Next.js", wantOK: true},
		{name: "case-insensitive playwright", query: "playwright", wantID: 521, wantName: "Playwright", wantOK: true},
		{name: "unknown skill", query: "CobolOnRails", wantOK: false},
	}

	for _, tc := range lookupTests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := g.FindByName(tc.query)
			if ok != tc.wantOK {
				t.Fatalf("FindByName(%q) ok = %v, want %v", tc.query, ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if got.ID != tc.wantID || got.Name != tc.wantName {
				t.Errorf("FindByName(%q) = %+v, want ID=%d Name=%q", tc.query, got, tc.wantID, tc.wantName)
			}
			byID, idOK := g.Get(tc.wantID)
			if !idOK || byID.Name != tc.wantName {
				t.Errorf("Get(%d) = (%+v, %v), want Name=%q", tc.wantID, byID, idOK, tc.wantName)
			}
		})
	}

	sqlChildren := g.Children(92)
	if len(sqlChildren) < 4 {
		t.Fatalf("expected SQL (92) to have >= 4 children, got %d", len(sqlChildren))
	}
}

func TestLoadFromBytesValidationAndCycleGuard(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		wantErr bool
	}{
		{
			name:    "invalid json",
			payload: `[{"id": 1, "name": `,
			wantErr: true,
		},
		{
			name:    "empty array",
			payload: `[]`,
			wantErr: true,
		},
		{
			name:    "duplicate id",
			payload: `[{"id":1,"name":"Go","parent_id":null},{"id":1,"name":"Golang","parent_id":null}]`,
			wantErr: true,
		},
		{
			name:    "missing parent id",
			payload: `[{"id":10,"name":"PostgreSQL","parent_id":999}]`,
			wantErr: true,
		},
		{
			name:    "cycle in parent chain",
			payload: `[{"id":1,"name":"A","parent_id":2},{"id":2,"name":"B","parent_id":1}]`,
			wantErr: true,
		},
		{
			name:    "valid minimal tree",
			payload: `[{"id":1,"name":"SQL","parent_id":null},{"id":2,"name":"PostgreSQL","parent_id":1}]`,
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadFromBytes([]byte(tc.payload))
			if (err != nil) != tc.wantErr {
				t.Fatalf("LoadFromBytes() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}

	// White-box test ensuring Ancestors() itself terminates safely on an unvalidated cyclic graph.
	id1, id2 := 1, 2
	cyclic := &Graph{
		nodes: map[int]domain.SkillNode{
			1: {ID: 1, Name: "CycleA", ParentID: &id2},
			2: {ID: 2, Name: "CycleB", ParentID: &id1},
		},
	}
	anc := cyclic.Ancestors(1)
	if len(anc) != 1 || anc[0].ID != 2 {
		t.Fatalf("expected cycle-guarded Ancestors(1) to return [CycleB], got %+v", anc)
	}
}

func TestAncestorsDepthAndRootFamily(t *testing.T) {
	g := loadRealGraph(t)

	tests := []struct {
		name          string
		skillID       int
		wantAncestors []string // root-first down to immediate parent
		wantDepth     int
		wantFamily    string
	}{
		{
			name:          "Playwright -> Automation Testing -> QA (root-first)",
			skillID:       521,
			wantAncestors: []string{"QA", "Automation Testing"},
			wantDepth:     2,
			wantFamily:    "QA",
		},
		{
			name:          "Next.js -> Node.js -> JavaScript (root-first)",
			skillID:       113,
			wantAncestors: []string{"JavaScript", "Node.js"},
			wantDepth:     2,
			wantFamily:    "JavaScript",
		},
		{
			name:          "PostgreSQL -> SQL",
			skillID:       14,
			wantAncestors: []string{"SQL"},
			wantDepth:     1,
			wantFamily:    "SQL",
		},
		{
			name:          "Golang root skill",
			skillID:       52,
			wantAncestors: nil,
			wantDepth:     0,
			wantFamily:    "Golang",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			anc := g.Ancestors(tc.skillID)
			if len(anc) != len(tc.wantAncestors) {
				t.Fatalf("Ancestors(%d) len = %d (%+v), want %d (%v)", tc.skillID, len(anc), anc, len(tc.wantAncestors), tc.wantAncestors)
			}
			for i, wantName := range tc.wantAncestors {
				if anc[i].Name != wantName {
					t.Errorf("Ancestors(%d)[%d] = %q, want %q", tc.skillID, i, anc[i].Name, wantName)
				}
			}
			if gotDepth := g.Depth(tc.skillID); gotDepth != tc.wantDepth {
				t.Errorf("Depth(%d) = %d, want %d", tc.skillID, gotDepth, tc.wantDepth)
			}
			if gotFam := g.RootFamily(tc.skillID); gotFam != tc.wantFamily {
				t.Errorf("RootFamily(%d) = %q, want %q", tc.skillID, gotFam, tc.wantFamily)
			}
		})
	}
}

func TestPresetsAllReferenceValidSkills(t *testing.T) {
	g := loadRealGraph(t)
	presets := Presets()
	if len(presets) < 6 {
		t.Fatalf("expected at least 6 curated presets, got %d", len(presets))
	}

	seenIDs := make(map[string]bool)
	for _, p := range presets {
		t.Run(p.ID, func(t *testing.T) {
			if p.ID == "" || p.Title == "" || p.Category == "" || p.Description == "" {
				t.Fatalf("preset has empty metadata: %+v", p)
			}
			if seenIDs[p.ID] {
				t.Fatalf("duplicate preset ID %q", p.ID)
			}
			seenIDs[p.ID] = true

			lookedUp, ok := GetPreset(p.ID)
			if !ok || lookedUp.Title != p.Title {
				t.Fatalf("GetPreset(%q) = (%+v, %v)", p.ID, lookedUp, ok)
			}

			if len(p.Targets) < 5 {
				t.Errorf("preset %q should have at least 5 target skills, got %d", p.ID, len(p.Targets))
			}
			for _, target := range p.Targets {
				if _, exists := g.Get(target.SkillID); !exists {
					t.Errorf("preset %q references unknown SkillID %d not in skills.json", p.ID, target.SkillID)
				}
				if !target.TargetLevel.Valid() || target.TargetLevel == domain.LevelNone {
					t.Errorf("preset %q skill %d has invalid TargetLevel %v", p.ID, target.SkillID, target.TargetLevel)
				}
			}
		})
	}
}

func TestMatchFreeTextGoal(t *testing.T) {
	g := loadRealGraph(t)

	tests := []struct {
		name        string
		prompt      string
		wantPresent []int
		wantAbsent  []int
	}{
		{
			name:        "Go microservice with Postgres and CI/CD",
			prompt:      "Build a Go microservice with Postgres, Docker, and CI/CD pipelines",
			wantPresent: []int{52, 71, 14, 13, 1183}, // Golang, Microservices, PostgreSQL, Docker, GitHub Actions
		},
		{
			name:        "Kubernetes and Terraform cloud platform",
			prompt:      "Deploy k8s cluster with Terraform and Grafana observability",
			wantPresent: []int{88, 152, 134, 13}, // Kubernetes, Terraform, Grafana, Docker
		},
		{
			name:        "TypeScript and Next.js fullstack app",
			prompt:      "Ship a fullstack TS and Next.js web app with Tailwind",
			wantPresent: []int{26, 113, 129, 9}, // TypeScript, Next.js, Tailwind, React.js
			wantAbsent:  []int{1336},            // "Tailwind" must not falsely match "AI" (1336)
		},
		{
			name:        "Python AI RAG assistant",
			prompt:      "Build a Python RAG agent with OpenAI API and LangChain",
			wantPresent: []int{75, 1319, 558, 612}, // Python, RAG, OpenAI API, LangChain
		},
		{
			name:        "Vague or empty prompt still yields >= 4 valid skills",
			prompt:      "Help me become a stronger software engineer",
			wantPresent: []int{52, 377, 14, 13},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			targets := g.MatchFreeTextGoal(tc.prompt)
			if len(targets) < 4 {
				t.Fatalf("MatchFreeTextGoal(%q) returned %d targets, want >= 4", tc.prompt, len(targets))
			}

			gotIDs := make(map[int]domain.SkillLevel, len(targets))
			for _, target := range targets {
				if _, ok := g.Get(target.SkillID); !ok {
					t.Errorf("returned unknown SkillID %d not in skills.json", target.SkillID)
				}
				if gotIDs[target.SkillID] != 0 {
					t.Errorf("duplicate SkillID %d in result", target.SkillID)
				}
				gotIDs[target.SkillID] = target.TargetLevel
			}

			for _, wantID := range tc.wantPresent {
				if _, ok := gotIDs[wantID]; !ok {
					t.Errorf("MatchFreeTextGoal(%q) missing expected SkillID %d; got %+v", tc.prompt, wantID, targets)
				}
			}
			for _, absentID := range tc.wantAbsent {
				if _, ok := gotIDs[absentID]; ok {
					t.Errorf("MatchFreeTextGoal(%q) falsely matched SkillID %d", tc.prompt, absentID)
				}
			}
		})
	}
}

func TestBuildSVGLayoutAndZeroOverlap(t *testing.T) {
	g := loadRealGraph(t)

	// Include Next.js (113) without explicitly listing Node.js (33) in report.Items
	// to verify BuildSVG automatically pulls in ancestors and connects edges cleanly.
	report := domain.GapReport{
		Items: []domain.GapItem{
			{SkillID: 7, SkillName: "JavaScript", CurrentLevel: domain.LevelIntermediate, TargetLevel: domain.LevelIntermediate, Kind: domain.GapMastered},
			{SkillID: 26, SkillName: "TypeScript", CurrentLevel: domain.LevelBeginner, TargetLevel: domain.LevelAdvanced, Kind: domain.GapLevelUp},
			{SkillID: 113, SkillName: "Next.js", CurrentLevel: domain.LevelNone, TargetLevel: domain.LevelAdvanced, Kind: domain.GapMissing},
			{SkillID: 92, SkillName: "SQL", CurrentLevel: domain.LevelNone, TargetLevel: domain.LevelBeginner, Kind: domain.GapMissing},
			{SkillID: 14, SkillName: "PostgreSQL", CurrentLevel: domain.LevelNone, TargetLevel: domain.LevelIntermediate, Kind: domain.GapMissing},
			{SkillID: 52, SkillName: "Golang", CurrentLevel: domain.LevelNone, TargetLevel: domain.LevelIntermediate, Kind: domain.GapMissing},
		},
	}
	steps := []domain.PathStep{
		{OrderIndex: 1, SkillID: 92, SkillName: "SQL", FromLevel: domain.LevelNone, TargetLevel: domain.LevelBeginner, Status: domain.StepUpNext},
		{OrderIndex: 2, SkillID: 26, SkillName: "TypeScript", FromLevel: domain.LevelBeginner, TargetLevel: domain.LevelAdvanced, Status: domain.StepPending},
	}

	svg := BuildSVG(g, report, steps)
	// 6 report items + Node.js (33) ancestor = 7 SVG nodes.
	if len(svg.Nodes) != 7 {
		t.Fatalf("expected 7 SVG nodes (including ancestor Node.js), got %d: %+v", len(svg.Nodes), svg.Nodes)
	}
	if len(svg.Edges) != 4 {
		t.Fatalf("expected 4 SVG edges (JS->TS, JS->Node, Node->Next, SQL->Postgres), got %d: %+v", len(svg.Edges), svg.Edges)
	}

	byID := make(map[int]SVGNode, len(svg.Nodes))
	allowedStatus := map[string]bool{
		"mastered": true,
		"up_next":  true,
		"level_up": true,
		"missing":  true,
	}

	for i, n := range svg.Nodes {
		byID[n.SkillID] = n
		if !allowedStatus[n.StatusClass] {
			t.Errorf("node %s has invalid StatusClass %q", n.Name, n.StatusClass)
		}
		if n.LevelBadge == "" {
			t.Errorf("node %s has empty LevelBadge", n.Name)
		}
		if n.X < 0 || n.Y < 0 || n.X+n.Width > svg.Width || n.Y+n.Height > svg.Height {
			t.Errorf("node %s (%d,%d %dx%d) out of SVG bounds %dx%d", n.Name, n.X, n.Y, n.Width, n.Height, svg.Width, svg.Height)
		}

		// Pairwise bounding-box non-overlap assertion.
		for j := i + 1; j < len(svg.Nodes); j++ {
			m := svg.Nodes[j]
			overlapX := n.X < m.X+m.Width && m.X < n.X+n.Width
			overlapY := n.Y < m.Y+m.Height && m.Y < n.Y+n.Height
			if overlapX && overlapY {
				t.Errorf("SVG nodes %q (%+v) and %q (%+v) overlap", n.Name, n, m.Name, m)
			}
		}
	}

	if byID[7].StatusClass != "mastered" || byID[7].LevelBadge != "L2" {
		t.Errorf("JavaScript node = %+v, want StatusClass=mastered LevelBadge=L2", byID[7])
	}
	if byID[92].StatusClass != "up_next" || byID[92].LevelBadge != "L0->L1" {
		t.Errorf("SQL node = %+v, want StatusClass=up_next LevelBadge=L0->L1", byID[92])
	}
	if byID[26].StatusClass != "level_up" || byID[26].LevelBadge != "L1->L3" {
		t.Errorf("TypeScript node = %+v, want StatusClass=level_up LevelBadge=L1->L3", byID[26])
	}
	if byID[113].StatusClass != "missing" || byID[113].LevelBadge != "L0->L3" {
		t.Errorf("Next.js node = %+v, want StatusClass=missing LevelBadge=L0->L3", byID[113])
	}

	// Verify layered top-to-bottom parent < child Y positioning.
	for _, edge := range svg.Edges {
		parent := byID[edge.FromID]
		child := byID[edge.ToID]
		if parent.Y+parent.Height >= child.Y {
			t.Errorf("parent %s (Y=%d,H=%d) is not strictly above child %s (Y=%d)", parent.Name, parent.Y, parent.Height, child.Name, child.Y)
		}
	}
}
