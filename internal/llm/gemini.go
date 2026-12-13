package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"stackbridge/internal/domain"
	"stackbridge/internal/taxonomy"
)

const (
	defaultGeminiModel      = "gemini-2.5-flash"
	defaultGeminiBaseURL    = "https://generativelanguage.googleapis.com"
	defaultAttemptTimeout   = 6 * time.Second
	defaultMaxRetries       = 2
	defaultFailureThreshold = 2
	defaultCooldownPeriod   = 20 * time.Second
	defaultBackoffBase      = 100 * time.Millisecond

	offlineCoachNote = "GEMINI_API_KEY not set — using deterministic offline coach"
)

var errAPIKeyNotSet = errors.New(offlineCoachNote)

// Coach provides AI-powered goal mapping, cross-stack bridge analogies, and readiness quizzes
// with live resilience controls and transparent offline fallback.
type Coach interface {
	InterpretGoal(ctx context.Context, goalText string, profile domain.SkillProfile) ([]domain.TargetSkill, string, error)
	GenerateBridge(ctx context.Context, profile domain.SkillProfile, step domain.PathStep) (domain.BridgeGuide, error)
	GenerateQuiz(ctx context.Context, profile domain.SkillProfile, step domain.PathStep) (domain.VerificationQuiz, error)
	SetFaultMode(mode domain.FaultMode)
	ResetCircuit()
	Status() domain.AgentStatus
}

// Config configures the Gemini client, retry backoff, and circuit-breaker thresholds.
type Config struct {
	APIKey           string
	Model            string        // defaults to "gemini-2.5-flash"
	BaseURL          string        // defaults to "https://generativelanguage.googleapis.com"
	AttemptTimeout   time.Duration // defaults to 6 * time.Second
	MaxRetries       int           // defaults to 2
	FailureThreshold int           // defaults to 2 consecutive failed operations to trip circuit open
	CooldownPeriod   time.Duration // defaults to 20 * time.Second
	BackoffBase      time.Duration // defaults to 100 * time.Millisecond
}

func (c Config) withDefaults() Config {
	c.APIKey = strings.TrimSpace(c.APIKey)
	c.Model = strings.TrimSpace(c.Model)
	if c.Model == "" {
		c.Model = defaultGeminiModel
	}
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if c.BaseURL == "" {
		c.BaseURL = defaultGeminiBaseURL
	}
	if c.AttemptTimeout <= 0 {
		c.AttemptTimeout = defaultAttemptTimeout
	}
	if c.MaxRetries <= 0 {
		c.MaxRetries = defaultMaxRetries
	}
	if c.FailureThreshold <= 0 {
		c.FailureThreshold = defaultFailureThreshold
	}
	if c.CooldownPeriod <= 0 {
		c.CooldownPeriod = defaultCooldownPeriod
	}
	if c.BackoffBase <= 0 {
		c.BackoffBase = defaultBackoffBase
	}
	return c
}

// GeminiClient invokes the Google Gemini REST API using stdlib net/http and validates outputs against skills.json.
type GeminiClient struct {
	cfg        Config
	graph      *taxonomy.Graph
	transport  *ResilientTransport
	httpClient *http.Client
}

// NewGeminiClient creates a GeminiClient backed by the provided ResilientTransport.
func NewGeminiClient(cfg Config, graph *taxonomy.Graph, transport *ResilientTransport) *GeminiClient {
	resolved := cfg.withDefaults()
	if transport == nil {
		transport = NewResilientTransport(nil, resolved)
	}
	return &GeminiClient{
		cfg:       resolved,
		graph:     graph,
		transport: transport,
		httpClient: &http.Client{
			Transport: transport,
		},
	}
}

type geminiGenerateRequest struct {
	SystemInstruction *geminiContent         `json:"systemInstruction,omitempty"`
	Contents          []geminiContent        `json:"contents"`
	GenerationConfig  geminiGenerationConfig `json:"generationConfig"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text string `json:"text"`
}

type geminiGenerationConfig struct {
	ResponseMIMEType string  `json:"responseMimeType"`
	Temperature      float64 `json:"temperature"`
}

type geminiGenerateResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
}

type interpretGoalResponse struct {
	Targets []struct {
		SkillID     int `json:"skill_id"`
		TargetLevel int `json:"target_level"`
	} `json:"targets"`
	Rationale string `json:"rationale"`
}

type bridgeGuideResponse struct {
	FromSkills       []string `json:"from_skills"`
	Analogy          string   `json:"analogy"`
	MentalModelShift string   `json:"mental_model_shift"`
	MicroTask        string   `json:"micro_task"`
}

type quizResponse struct {
	Questions []struct {
		Question     string   `json:"question"`
		Options      []string `json:"options"`
		CorrectIndex int      `json:"correct_index"`
		Explanation  string   `json:"explanation"`
	} `json:"questions"`
}

// InterpretGoal translates a free-text learning goal into validated taxonomy TargetSkills.
func (c *GeminiClient) InterpretGoal(
	ctx context.Context,
	goalText string,
	profile domain.SkillProfile,
) ([]domain.TargetSkill, string, error) {
	sysPrompt := "You are StackBridge's technical curriculum architect. " +
		"Select 4 to 8 target skills strictly from the provided skills.json catalog (id:name). " +
		"Never invent skill IDs outside the catalog. " +
		"Return strict JSON matching: {\"targets\":[{\"skill_id\":52,\"target_level\":2}],\"rationale\":\"...\"} " +
		"where target_level is 1 (Beginner), 2 (Intermediate), or 3 (Advanced)."

	userPrompt := fmt.Sprintf(
		"Learner goal: %q\nLearner current stack summary: %s\n\nAllowed skills.json catalog (id:name):\n%s",
		strings.TrimSpace(goalText),
		summarizeOwnedSkills(c.graph, profile, 6),
		buildCatalogPrompt(c.graph),
	)

	rawJSON, err := c.generateJSON(ctx, sysPrompt, userPrompt)
	if err != nil {
		return nil, "", err
	}

	var parsed interpretGoalResponse
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		cleanErr := sanitizeError(fmt.Errorf("decode goal interpretation json: %w", err), c.cfg.APIKey)
		c.transport.RecordPayloadError(cleanErr)
		return nil, "", cleanErr
	}

	var orderedIDs []int
	levels := make(map[int]domain.SkillLevel)
	var matchedNames []string

	for _, item := range parsed.Targets {
		if c.graph == nil {
			continue
		}
		node, ok := c.graph.Get(item.SkillID)
		if !ok {
			// Discard hallucinated skill IDs outside skills.json.
			continue
		}
		lvl := clampTargetLevel(item.TargetLevel)
		if prev, exists := levels[node.ID]; exists {
			if lvl > prev {
				levels[node.ID] = lvl
			}
			continue
		}
		levels[node.ID] = lvl
		orderedIDs = append(orderedIDs, node.ID)
		matchedNames = append(matchedNames, node.Name)
	}

	if len(orderedIDs) < 2 {
		valErr := fmt.Errorf("gemini returned fewer than 2 valid taxonomy target skills (got %d)", len(orderedIDs))
		c.transport.RecordPayloadError(valErr)
		return nil, "", valErr
	}

	targets := make([]domain.TargetSkill, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		targets = append(targets, domain.TargetSkill{
			SkillID:     id,
			TargetLevel: levels[id],
		})
	}

	rationale := strings.TrimSpace(parsed.Rationale)
	if rationale == "" {
		rationale = fmt.Sprintf("Mapped goal onto %s from skills.json.", strings.Join(matchedNames, ", "))
	}

	return targets, rationale, nil
}

// GenerateBridge produces a personalized cross-stack BridgeGuide grounded in the learner's strongest skills.
func (c *GeminiClient) GenerateBridge(
	ctx context.Context,
	profile domain.SkillProfile,
	step domain.PathStep,
) (domain.BridgeGuide, error) {
	skillName := resolveStepSkillName(c.graph, step)
	targetLevel := clampTargetLevel(int(step.TargetLevel))
	ancestors := describeAncestors(c.graph, step.SkillID)

	sysPrompt := "You are StackBridge's cross-stack engineering coach. " +
		"Translate the unfamiliar target skill through concrete architectural analogies to the learner's highest-level owned skills. " +
		"Return strict JSON matching: {\"from_skills\":[\"...\"],\"analogy\":\"...\",\"mental_model_shift\":\"...\",\"micro_task\":\"...\"}."

	userPrompt := fmt.Sprintf(
		"Learner background: %s (home stack: %s)\nOwned skills: %s\nTarget skill: %s (ID %d, %s -> %s, taxonomy chain: %s)",
		strings.TrimSpace(profile.Headline),
		strings.TrimSpace(profile.HomeStack),
		summarizeOwnedSkills(c.graph, profile, 5),
		skillName,
		step.SkillID,
		step.FromLevel.String(),
		targetLevel.String(),
		ancestors,
	)

	rawJSON, err := c.generateJSON(ctx, sysPrompt, userPrompt)
	if err != nil {
		return domain.BridgeGuide{}, err
	}

	var parsed bridgeGuideResponse
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		cleanErr := sanitizeError(fmt.Errorf("decode bridge guide json: %w", err), c.cfg.APIKey)
		c.transport.RecordPayloadError(cleanErr)
		return domain.BridgeGuide{}, cleanErr
	}

	analogy := strings.TrimSpace(parsed.Analogy)
	shift := strings.TrimSpace(parsed.MentalModelShift)
	microTask := strings.TrimSpace(parsed.MicroTask)
	if analogy == "" || shift == "" || microTask == "" {
		valErr := errors.New("gemini bridge guide missing required non-empty fields")
		c.transport.RecordPayloadError(valErr)
		return domain.BridgeGuide{}, valErr
	}

	fromSkills := make([]string, 0, len(parsed.FromSkills))
	for _, s := range parsed.FromSkills {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" {
			fromSkills = append(fromSkills, trimmed)
		}
	}
	if len(fromSkills) == 0 {
		fromSkills = topProfileSkillNames(c.graph, profile, step.SkillID, 2)
	}

	return domain.BridgeGuide{
		FromSkills:       fromSkills,
		Analogy:          analogy,
		MentalModelShift: shift,
		MicroTask:        microTask,
		Source:           "gemini",
	}, nil
}

// GenerateQuiz produces a 2-question practical readiness check for step.
func (c *GeminiClient) GenerateQuiz(
	ctx context.Context,
	profile domain.SkillProfile,
	step domain.PathStep,
) (domain.VerificationQuiz, error) {
	skillName := resolveStepSkillName(c.graph, step)
	targetLevel := clampTargetLevel(int(step.TargetLevel))
	ancestors := describeAncestors(c.graph, step.SkillID)

	sysPrompt := "You are StackBridge's practical engineering readiness assessor. " +
		"Write 2 scenario-based multiple-choice verification questions (4 options each) testing applied competence. " +
		"Return strict JSON matching: {\"questions\":[{\"question\":\"...\",\"options\":[\"A\",\"B\",\"C\",\"D\"],\"correct_index\":0,\"explanation\":\"...\"}]}."

	userPrompt := fmt.Sprintf(
		"Target skill: %s (ID %d, target proficiency: %s, taxonomy chain: %s)\nLearner home stack: %s",
		skillName,
		step.SkillID,
		targetLevel.String(),
		ancestors,
		summarizeOwnedSkills(c.graph, profile, 3),
	)

	rawJSON, err := c.generateJSON(ctx, sysPrompt, userPrompt)
	if err != nil {
		return domain.VerificationQuiz{}, err
	}

	var parsed quizResponse
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		cleanErr := sanitizeError(fmt.Errorf("decode verification quiz json: %w", err), c.cfg.APIKey)
		c.transport.RecordPayloadError(cleanErr)
		return domain.VerificationQuiz{}, cleanErr
	}

	if len(parsed.Questions) < 2 {
		valErr := fmt.Errorf("gemini quiz returned %d questions; expected at least 2", len(parsed.Questions))
		c.transport.RecordPayloadError(valErr)
		return domain.VerificationQuiz{}, valErr
	}

	questions := make([]domain.QuizQuestion, 0, len(parsed.Questions))
	for idx, q := range parsed.Questions {
		qText := strings.TrimSpace(q.Question)
		if qText == "" {
			valErr := fmt.Errorf("gemini quiz question %d has empty prompt", idx)
			c.transport.RecordPayloadError(valErr)
			return domain.VerificationQuiz{}, valErr
		}
		opts := make([]string, 0, len(q.Options))
		for _, opt := range q.Options {
			trimmed := strings.TrimSpace(opt)
			if trimmed == "" {
				valErr := fmt.Errorf("gemini quiz question %d contains an empty option", idx)
				c.transport.RecordPayloadError(valErr)
				return domain.VerificationQuiz{}, valErr
			}
			opts = append(opts, trimmed)
		}
		if len(opts) < 3 {
			valErr := fmt.Errorf("gemini quiz question %d has %d options; expected at least 3", idx, len(opts))
			c.transport.RecordPayloadError(valErr)
			return domain.VerificationQuiz{}, valErr
		}
		if q.CorrectIndex < 0 || q.CorrectIndex >= len(opts) {
			valErr := fmt.Errorf("gemini quiz question %d correct_index %d out of range [0,%d)", idx, q.CorrectIndex, len(opts))
			c.transport.RecordPayloadError(valErr)
			return domain.VerificationQuiz{}, valErr
		}
		questions = append(questions, domain.QuizQuestion{
			Question:     qText,
			Options:      opts,
			CorrectIndex: q.CorrectIndex,
			Explanation:  strings.TrimSpace(q.Explanation),
		})
	}

	return domain.VerificationQuiz{
		SkillID:     step.SkillID,
		SkillName:   skillName,
		TargetLevel: targetLevel,
		Questions:   questions,
		Source:      "gemini",
	}, nil
}

func (c *GeminiClient) generateJSON(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	if c.cfg.APIKey == "" && c.transport.FaultMode() == domain.FaultNone {
		if c.transport.IsOpenWithinCooldown() {
			return "", ErrCircuitOpen
		}
		c.transport.RecoverIdleNoKeyCircuit()
		c.transport.SetStatusNote(offlineCoachNote)
		return "", errAPIKeyNotSet
	}

	reqBody := geminiGenerateRequest{
		SystemInstruction: &geminiContent{
			Parts: []geminiPart{{Text: systemPrompt}},
		},
		Contents: []geminiContent{
			{
				Role:  "user",
				Parts: []geminiPart{{Text: userPrompt}},
			},
		},
		GenerationConfig: geminiGenerationConfig{
			ResponseMIMEType: "application/json",
			Temperature:      0.3,
		},
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		cleanErr := sanitizeError(fmt.Errorf("marshal gemini request: %w", err), c.cfg.APIKey)
		c.transport.RecordPayloadError(cleanErr)
		return "", cleanErr
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", c.cfg.BaseURL, url.PathEscape(c.cfg.Model))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		cleanErr := sanitizeError(fmt.Errorf("build gemini request: %w", err), c.cfg.APIKey)
		c.transport.RecordPayloadError(cleanErr)
		return "", cleanErr
	}

	req.Header.Set("Content-Type", "application/json")
	if c.cfg.APIKey != "" {
		// Security rule: transmit API key solely via header, never in URL query parameters.
		req.Header.Set("x-goog-api-key", c.cfg.APIKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", sanitizeError(err, c.cfg.APIKey)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		cleanErr := sanitizeError(fmt.Errorf("read gemini response: %w", err), c.cfg.APIKey)
		c.transport.RecordPayloadError(cleanErr)
		return "", cleanErr
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("gemini upstream returned HTTP %d", resp.StatusCode)
	}

	var envelope geminiGenerateResponse
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		cleanErr := sanitizeError(fmt.Errorf("decode gemini envelope json: %w", err), c.cfg.APIKey)
		c.transport.RecordPayloadError(cleanErr)
		return "", cleanErr
	}

	var textBuilder strings.Builder
	if len(envelope.Candidates) > 0 {
		for _, part := range envelope.Candidates[0].Content.Parts {
			textBuilder.WriteString(part.Text)
		}
	}

	cleaned := cleanJSONBlock(textBuilder.String())
	if cleaned == "" {
		emptyErr := errors.New("gemini response contained no candidate JSON text")
		c.transport.RecordPayloadError(emptyErr)
		return "", emptyErr
	}

	return cleaned, nil
}

func cleanJSONBlock(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if newline := strings.IndexByte(s, '\n'); newline >= 0 {
			s = s[newline+1:]
		} else {
			s = strings.TrimPrefix(s, "```json")
			s = strings.TrimPrefix(s, "```")
		}
		s = strings.TrimSpace(s)
		if strings.HasSuffix(s, "```") {
			s = strings.TrimSpace(strings.TrimSuffix(s, "```"))
		}
	}
	return s
}

func clampTargetLevel(v int) domain.SkillLevel {
	if v <= 0 {
		return domain.LevelIntermediate
	}
	lvl := domain.ParseLevel(v)
	if lvl < domain.LevelBeginner {
		return domain.LevelBeginner
	}
	return lvl
}

func buildCatalogPrompt(g *taxonomy.Graph) string {
	if g == nil {
		return ""
	}
	nodes := g.All()
	var b strings.Builder
	for i, n := range nodes {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%d:%s", n.ID, n.Name)
	}
	return b.String()
}

type rankedOwnedSkill struct {
	id    int
	name  string
	level domain.SkillLevel
	years float64
}

func rankProfileSkills(g *taxonomy.Graph, profile domain.SkillProfile, excludeID int) []rankedOwnedSkill {
	if len(profile.Skills) == 0 {
		return nil
	}
	ranked := make([]rankedOwnedSkill, 0, len(profile.Skills))
	for mapID, us := range profile.Skills {
		lvl := domain.ParseLevel(int(us.Level))
		if lvl <= domain.LevelNone {
			continue
		}
		id := mapID
		if us.SkillID != 0 {
			id = us.SkillID
		}
		if excludeID > 0 && id == excludeID {
			continue
		}
		name := strings.TrimSpace(us.SkillName)
		if name == "" && g != nil {
			if node, ok := g.Get(id); ok {
				name = node.Name
			}
		}
		if name == "" {
			continue
		}
		ranked = append(ranked, rankedOwnedSkill{
			id:    id,
			name:  name,
			level: lvl,
			years: us.Years,
		})
	}

	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].level != ranked[j].level {
			return ranked[i].level > ranked[j].level
		}
		if ranked[i].years != ranked[j].years {
			return ranked[i].years > ranked[j].years
		}
		li, lj := strings.ToLower(ranked[i].name), strings.ToLower(ranked[j].name)
		if li != lj {
			return li < lj
		}
		return ranked[i].id < ranked[j].id
	})
	return ranked
}

func topProfileSkillNames(g *taxonomy.Graph, profile domain.SkillProfile, excludeID, limit int) []string {
	if limit <= 0 {
		return []string{}
	}
	ranked := rankProfileSkills(g, profile, excludeID)
	if len(ranked) == 0 && excludeID > 0 {
		ranked = rankProfileSkills(g, profile, 0)
	}
	out := make([]string, 0, limit)
	for _, item := range ranked {
		out = append(out, item.name)
		if len(out) == limit {
			break
		}
	}
	return out
}

func summarizeOwnedSkills(g *taxonomy.Graph, profile domain.SkillProfile, limit int) string {
	ranked := rankProfileSkills(g, profile, 0)
	if len(ranked) == 0 {
		if hs := strings.TrimSpace(profile.HomeStack); hs != "" {
			return hs
		}
		return "general software engineering"
	}
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	parts := make([]string, 0, len(ranked))
	for _, s := range ranked {
		if s.years > 0 {
			parts = append(parts, fmt.Sprintf("%s (%s, %.1fy)", s.name, s.level.String(), s.years))
		} else {
			parts = append(parts, fmt.Sprintf("%s (%s)", s.name, s.level.String()))
		}
	}
	return strings.Join(parts, ", ")
}

func resolveStepSkillName(g *taxonomy.Graph, step domain.PathStep) string {
	name := strings.TrimSpace(step.SkillName)
	if name != "" {
		return name
	}
	if g != nil {
		if node, ok := g.Get(step.SkillID); ok {
			return node.Name
		}
	}
	return fmt.Sprintf("Skill #%d", step.SkillID)
}

func describeAncestors(g *taxonomy.Graph, skillID int) string {
	if g == nil {
		return "root"
	}
	ancs := g.Ancestors(skillID)
	if len(ancs) == 0 {
		if node, ok := g.Get(skillID); ok {
			return node.Name + " (root)"
		}
		return "root"
	}
	names := make([]string, 0, len(ancs)+1)
	for _, a := range ancs {
		names = append(names, a.Name)
	}
	if node, ok := g.Get(skillID); ok {
		names = append(names, node.Name)
	}
	return strings.Join(names, " -> ")
}
