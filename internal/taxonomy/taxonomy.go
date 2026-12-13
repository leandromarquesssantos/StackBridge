package taxonomy

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode"

	"stackbridge/internal/domain"
)

// Graph indexes immutable SkillNode records and parent-child relationships from skills.json.
type Graph struct {
	nodes    map[int]domain.SkillNode
	sorted   []domain.SkillNode
	byName   map[string]int
	children map[int][]domain.SkillNode
}

// LoadFromFile reads and validates a taxonomy graph from a JSON file path.
func LoadFromFile(path string) (*Graph, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read skills file %q: %w", path, err)
	}
	return LoadFromBytes(data)
}

// LoadFromBytes parses and validates a taxonomy graph from raw skills.json bytes.
func LoadFromBytes(data []byte) (*Graph, error) {
	var raw []domain.SkillNode
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("unmarshal skills json: %w", err)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: empty skill taxonomy", domain.ErrInvalidInput)
	}

	g := &Graph{
		nodes:    make(map[int]domain.SkillNode, len(raw)),
		sorted:   make([]domain.SkillNode, 0, len(raw)),
		byName:   make(map[string]int, len(raw)),
		children: make(map[int][]domain.SkillNode),
	}

	for _, n := range raw {
		name := strings.TrimSpace(n.Name)
		if n.ID <= 0 || name == "" {
			return nil, fmt.Errorf("%w: invalid skill node id=%d name=%q", domain.ErrInvalidInput, n.ID, n.Name)
		}
		if _, exists := g.nodes[n.ID]; exists {
			return nil, fmt.Errorf("%w: duplicate skill id %d", domain.ErrInvalidInput, n.ID)
		}
		var parentCopy *int
		if n.ParentID != nil {
			pid := *n.ParentID
			parentCopy = &pid
		}
		clean := domain.SkillNode{
			ID:       n.ID,
			Name:     name,
			ParentID: parentCopy,
		}
		g.nodes[clean.ID] = clean
		g.sorted = append(g.sorted, clean)
		g.byName[strings.ToLower(clean.Name)] = clean.ID
	}

	// Validate parent references and cycle freedom.
	for _, n := range g.sorted {
		if n.ParentID != nil {
			if _, ok := g.nodes[*n.ParentID]; !ok {
				return nil, fmt.Errorf("%w: skill %d (%s) references missing parent_id %d", domain.ErrInvalidInput, n.ID, n.Name, *n.ParentID)
			}
		}
		if g.hasCycle(n.ID) {
			return nil, fmt.Errorf("%w: cycle detected involving skill %d (%s)", domain.ErrInvalidInput, n.ID, n.Name)
		}
		if n.ParentID != nil {
			g.children[*n.ParentID] = append(g.children[*n.ParentID], n)
		}
	}

	sortNodesByName(g.sorted)
	for pid := range g.children {
		sortNodesByName(g.children[pid])
	}

	return g, nil
}

func sortNodesByName(nodes []domain.SkillNode) {
	sort.Slice(nodes, func(i, j int) bool {
		li := strings.ToLower(nodes[i].Name)
		lj := strings.ToLower(nodes[j].Name)
		if li != lj {
			return li < lj
		}
		if nodes[i].Name != nodes[j].Name {
			return nodes[i].Name < nodes[j].Name
		}
		return nodes[i].ID < nodes[j].ID
	})
}

func (g *Graph) hasCycle(startID int) bool {
	seen := map[int]bool{startID: true}
	curr, ok := g.nodes[startID]
	for ok && curr.ParentID != nil {
		pid := *curr.ParentID
		if seen[pid] {
			return true
		}
		seen[pid] = true
		curr, ok = g.nodes[pid]
	}
	return false
}

// All returns all skills in the graph sorted alphabetically by Name.
func (g *Graph) All() []domain.SkillNode {
	if g == nil {
		return nil
	}
	out := make([]domain.SkillNode, len(g.sorted))
	copy(out, g.sorted)
	return out
}

// Get looks up a skill node by ID.
func (g *Graph) Get(id int) (domain.SkillNode, bool) {
	if g == nil {
		return domain.SkillNode{}, false
	}
	n, ok := g.nodes[id]
	return n, ok
}

// FindByName looks up a skill node case-insensitively by exact skill name.
func (g *Graph) FindByName(name string) (domain.SkillNode, bool) {
	if g == nil {
		return domain.SkillNode{}, false
	}
	key := strings.ToLower(strings.TrimSpace(name))
	id, ok := g.byName[key]
	if !ok {
		return domain.SkillNode{}, false
	}
	n, ok := g.nodes[id]
	return n, ok
}

// Children returns the direct child skills of id sorted alphabetically by Name.
func (g *Graph) Children(id int) []domain.SkillNode {
	if g == nil {
		return nil
	}
	kids := g.children[id]
	if len(kids) == 0 {
		return nil
	}
	out := make([]domain.SkillNode, len(kids))
	copy(out, kids)
	return out
}

// Ancestors returns all ancestors of id ordered root-first down to immediate parent.
// Includes a defensive cycle guard so even unvalidated graphs cannot loop infinitely.
func (g *Graph) Ancestors(id int) []domain.SkillNode {
	if g == nil {
		return nil
	}
	curr, ok := g.nodes[id]
	if !ok || curr.ParentID == nil {
		return nil
	}

	var rev []domain.SkillNode
	seen := map[int]bool{id: true}
	for curr.ParentID != nil {
		pid := *curr.ParentID
		if seen[pid] {
			break
		}
		parent, exists := g.nodes[pid]
		if !exists {
			break
		}
		seen[pid] = true
		rev = append(rev, parent)
		curr = parent
	}

	// Reverse in place so root is at index 0 and immediate parent is last.
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

// Depth returns the 0-based tree depth of id (0 for root skills).
func (g *Graph) Depth(id int) int {
	return len(g.Ancestors(id))
}

// RootFamily returns the name of the root ancestor skill for id, or id's own name if it is a root.
func (g *Graph) RootFamily(id int) string {
	n, ok := g.Get(id)
	if !ok {
		return ""
	}
	anc := g.Ancestors(id)
	if len(anc) == 0 {
		return n.Name
	}
	return anc[0].Name
}

type keywordRule struct {
	phrases []string
	targets []domain.TargetSkill
}

var freeTextRules = []keywordRule{
	{
		phrases: []string{"go", "golang"},
		targets: []domain.TargetSkill{
			{SkillID: 52, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"postgres", "postgresql", "pg"},
		targets: []domain.TargetSkill{
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"k8s", "kubernetes", "helm"},
		targets: []domain.TargetSkill{
			{SkillID: 88, TargetLevel: domain.LevelIntermediate},
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"ts", "typescript"},
		targets: []domain.TargetSkill{
			{SkillID: 26, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"js", "javascript"},
		targets: []domain.TargetSkill{
			{SkillID: 7, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"nextjs", "next.js"},
		targets: []domain.TargetSkill{
			{SkillID: 113, TargetLevel: domain.LevelIntermediate},
			{SkillID: 9, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"react", "reactjs", "react.js"},
		targets: []domain.TargetSkill{
			{SkillID: 9, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"vue", "vuejs", "vue.js"},
		targets: []domain.TargetSkill{
			{SkillID: 10, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"node", "nodejs", "node.js"},
		targets: []domain.TargetSkill{
			{SkillID: 33, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"express", "expressjs", "express.js"},
		targets: []domain.TargetSkill{
			{SkillID: 49, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"nest", "nestjs", "nest.js"},
		targets: []domain.TargetSkill{
			{SkillID: 163, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"py", "python"},
		targets: []domain.TargetSkill{
			{SkillID: 75, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"dotnet", ".net", "csharp", "c#"},
		targets: []domain.TargetSkill{
			{SkillID: 91, TargetLevel: domain.LevelIntermediate},
			{SkillID: 156, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"spring", "spring boot", "jvm"},
		targets: []domain.TargetSkill{
			{SkillID: 80, TargetLevel: domain.LevelIntermediate},
			{SkillID: 56, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"ci/cd", "cicd", "pipeline", "pipelines", "github actions"},
		targets: []domain.TargetSkill{
			{SkillID: 1183, TargetLevel: domain.LevelIntermediate},
			{SkillID: 177, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"iac", "terraform", "infrastructure as code"},
		targets: []domain.TargetSkill{
			{SkillID: 152, TargetLevel: domain.LevelIntermediate},
			{SkillID: 177, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"rag", "llm", "genai", "agent", "agents", "embeddings", "openai"},
		targets: []domain.TargetSkill{
			{SkillID: 1319, TargetLevel: domain.LevelIntermediate},
			{SkillID: 1574, TargetLevel: domain.LevelIntermediate},
			{SkillID: 558, TargetLevel: domain.LevelIntermediate},
			{SkillID: 559, TargetLevel: domain.LevelIntermediate},
			{SkillID: 75, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"microservice", "microservices", "distributed"},
		targets: []domain.TargetSkill{
			{SkillID: 71, TargetLevel: domain.LevelIntermediate},
			{SkillID: 377, TargetLevel: domain.LevelIntermediate},
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},
			{SkillID: 233, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"api", "rest", "backend", "server"},
		targets: []domain.TargetSkill{
			{SkillID: 377, TargetLevel: domain.LevelIntermediate},
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},
			{SkillID: 233, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"fullstack", "full-stack", "full stack"},
		targets: []domain.TargetSkill{
			{SkillID: 26, TargetLevel: domain.LevelIntermediate},
			{SkillID: 9, TargetLevel: domain.LevelIntermediate},
			{SkillID: 113, TargetLevel: domain.LevelIntermediate},
			{SkillID: 377, TargetLevel: domain.LevelIntermediate},
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"frontend", "spa", "dashboard", "ui"},
		targets: []domain.TargetSkill{
			{SkillID: 26, TargetLevel: domain.LevelIntermediate},
			{SkillID: 9, TargetLevel: domain.LevelIntermediate},
			{SkillID: 22, TargetLevel: domain.LevelIntermediate},
			{SkillID: 21, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"e2e", "end-to-end", "playwright", "test automation"},
		targets: []domain.TargetSkill{
			{SkillID: 521, TargetLevel: domain.LevelIntermediate},
			{SkillID: 414, TargetLevel: domain.LevelIntermediate},
			{SkillID: 74, TargetLevel: domain.LevelIntermediate},
			{SkillID: 1183, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"observability", "monitoring", "sre", "platform"},
		targets: []domain.TargetSkill{
			{SkillID: 134, TargetLevel: domain.LevelIntermediate},
			{SkillID: 88, TargetLevel: domain.LevelIntermediate},
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},
			{SkillID: 204, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"auth", "authentication", "jwt", "oauth"},
		targets: []domain.TargetSkill{
			{SkillID: 1203, TargetLevel: domain.LevelIntermediate},
			{SkillID: 377, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"cache", "caching", "redis"},
		targets: []domain.TargetSkill{
			{SkillID: 19, TargetLevel: domain.LevelIntermediate},
		},
	},
	{
		phrases: []string{"queue", "messaging", "event-driven", "rabbitmq"},
		targets: []domain.TargetSkill{
			{SkillID: 238, TargetLevel: domain.LevelIntermediate},
		},
	},
}

// MatchFreeTextGoal deterministically maps a natural-language learning goal to
// validated target skills from skills.json, always returning at least 4 sensible targets
// (when the taxonomy contains at least 4 nodes).
func (g *Graph) MatchFreeTextGoal(text string) []domain.TargetSkill {
	if g == nil || len(g.sorted) == 0 {
		return nil
	}

	normPhrase, tokenSet := normalizeGoalText(text)
	baseLevel := domain.LevelIntermediate
	if hasAnyToken(tokenSet, "advanced", "senior", "architect", "expert", "staff", "principal") {
		baseLevel = domain.LevelAdvanced
	} else if hasAnyToken(tokenSet, "beginner", "intro", "introduction", "basics", "fundamentals") {
		baseLevel = domain.LevelBeginner
	}

	var orderedIDs []int
	levels := make(map[int]domain.SkillLevel)
	addTarget := func(id int, lvl domain.SkillLevel) {
		if _, ok := g.nodes[id]; !ok {
			return
		}
		if prev, exists := levels[id]; exists {
			if lvl > prev {
				levels[id] = lvl
			}
			return
		}
		levels[id] = lvl
		orderedIDs = append(orderedIDs, id)
	}

	// 1. Direct skill name matching against taxonomy nodes using token/phrase boundaries.
	for _, node := range g.sorted {
		lowerName := strings.ToLower(node.Name)
		if matchesPhraseOrToken(normPhrase, tokenSet, lowerName) {
			addTarget(node.ID, baseLevel)
		}
	}

	// 2. Ecosystem alias & intent phrase matching.
	for _, rule := range freeTextRules {
		for _, phrase := range rule.phrases {
			if matchesPhraseOrToken(normPhrase, tokenSet, phrase) {
				for idx, t := range rule.targets {
					lvl := t.TargetLevel
					if idx == 0 && baseLevel == domain.LevelAdvanced {
						lvl = domain.LevelAdvanced
					} else if baseLevel == domain.LevelBeginner {
						lvl = domain.LevelBeginner
					}
					addTarget(t.SkillID, lvl)
				}
				break
			}
		}
	}

	// 3. Ecosystem completion so every free-text goal yields >= 4 coherent targets.
	complements := g.inferComplements(orderedIDs)
	for _, comp := range complements {
		if len(orderedIDs) >= 4 {
			break
		}
		addTarget(comp.SkillID, comp.TargetLevel)
	}

	// Final safeguard if graph is tiny or custom in unit tests without standard IDs.
	for _, node := range g.sorted {
		if len(orderedIDs) >= 4 {
			break
		}
		addTarget(node.ID, domain.LevelIntermediate)
	}

	out := make([]domain.TargetSkill, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		out = append(out, domain.TargetSkill{
			SkillID:     id,
			TargetLevel: levels[id],
		})
	}
	return out
}

func (g *Graph) inferComplements(matchedIDs []int) []domain.TargetSkill {
	families := make(map[string]bool)
	for _, id := range matchedIDs {
		families[strings.ToLower(g.RootFamily(id))] = true
	}

	switch {
	case families["javascript"] || families["css"] || families["html"]:
		return []domain.TargetSkill{
			{SkillID: 26, TargetLevel: domain.LevelIntermediate},  // TypeScript
			{SkillID: 9, TargetLevel: domain.LevelIntermediate},   // React.js
			{SkillID: 113, TargetLevel: domain.LevelIntermediate}, // Next.js
			{SkillID: 377, TargetLevel: domain.LevelIntermediate}, // REST API
			{SkillID: 21, TargetLevel: domain.LevelBeginner},      // HTML
		}
	case families["python"] || families["ai"] || families["rag"]:
		return []domain.TargetSkill{
			{SkillID: 75, TargetLevel: domain.LevelIntermediate},   // Python
			{SkillID: 430, TargetLevel: domain.LevelIntermediate},  // FastAPI
			{SkillID: 1319, TargetLevel: domain.LevelIntermediate}, // RAG
			{SkillID: 558, TargetLevel: domain.LevelIntermediate},  // OpenAI API
			{SkillID: 13, TargetLevel: domain.LevelBeginner},       // Docker
		}
	case families["devops"] || families["docker"] || families["aws"]:
		return []domain.TargetSkill{
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},   // Docker
			{SkillID: 88, TargetLevel: domain.LevelIntermediate},   // Kubernetes
			{SkillID: 152, TargetLevel: domain.LevelIntermediate},  // Terraform
			{SkillID: 1183, TargetLevel: domain.LevelIntermediate}, // GitHub Actions
			{SkillID: 204, TargetLevel: domain.LevelIntermediate},  // Linux
		}
	case families["qa"]:
		return []domain.TargetSkill{
			{SkillID: 521, TargetLevel: domain.LevelIntermediate},  // Playwright
			{SkillID: 74, TargetLevel: domain.LevelIntermediate},   // Postman
			{SkillID: 26, TargetLevel: domain.LevelIntermediate},   // TypeScript
			{SkillID: 1183, TargetLevel: domain.LevelIntermediate}, // GitHub Actions
			{SkillID: 233, TargetLevel: domain.LevelBeginner},      // Git
		}
	case families["java"] || families[".net"]:
		return []domain.TargetSkill{
			{SkillID: 377, TargetLevel: domain.LevelIntermediate}, // REST API
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},  // PostgreSQL
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},  // Docker
			{SkillID: 71, TargetLevel: domain.LevelIntermediate},  // Microservices
			{SkillID: 233, TargetLevel: domain.LevelBeginner},     // Git
		}
	default:
		return []domain.TargetSkill{
			{SkillID: 52, TargetLevel: domain.LevelIntermediate},  // Golang
			{SkillID: 377, TargetLevel: domain.LevelIntermediate}, // REST API
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},  // PostgreSQL
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},  // Docker
			{SkillID: 233, TargetLevel: domain.LevelBeginner},     // Git
		}
	}
}

func normalizeGoalText(text string) (string, map[string]bool) {
	lower := strings.ToLower(text)
	var b strings.Builder
	b.Grow(len(lower) + 2)
	b.WriteByte(' ')

	for _, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '#' || r == '+' || r == '-' || r == '/' {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	b.WriteByte(' ')

	rawTokens := strings.Fields(b.String())
	tokens := make(map[string]bool, len(rawTokens)*2)
	var cleanWords []string

	for _, tok := range rawTokens {
		trimmed := strings.Trim(tok, ".-/")
		// Preserve leading '.' for ".net" and trailing '#'/'+' for "c#"/"c++".
		if strings.HasPrefix(tok, ".net") {
			trimmed = "." + strings.Trim(tok[1:], ".-/")
		}
		if trimmed == "" {
			continue
		}
		tokens[trimmed] = true
		cleanWords = append(cleanWords, trimmed)
		// Also index slash-separated subtokens (except keep ci/cd whole too).
		if strings.Contains(trimmed, "/") {
			for _, part := range strings.Split(trimmed, "/") {
				p := strings.Trim(part, ".-")
				if p != "" {
					tokens[p] = true
				}
			}
		}
	}

	return " " + strings.Join(cleanWords, " ") + " ", tokens
}

func matchesPhraseOrToken(normPhrase string, tokens map[string]bool, candidate string) bool {
	c := strings.TrimSpace(strings.ToLower(candidate))
	if c == "" {
		return false
	}
	if strings.Contains(c, " ") {
		return strings.Contains(normPhrase, " "+c+" ")
	}
	return tokens[c]
}

func hasAnyToken(tokens map[string]bool, candidates ...string) bool {
	for _, c := range candidates {
		if tokens[c] {
			return true
		}
	}
	return false
}
