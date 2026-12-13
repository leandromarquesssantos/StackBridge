package domain

import (
	"errors"
	"time"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrInvalidInput = errors.New("invalid input")
)

// SkillLevel represents discrete mastery tiers for a skill.
type SkillLevel int

const (
	LevelNone         SkillLevel = 0
	LevelBeginner     SkillLevel = 1
	LevelIntermediate SkillLevel = 2
	LevelAdvanced     SkillLevel = 3
)

// String returns the human-readable label for a SkillLevel.
func (l SkillLevel) String() string {
	switch l {
	case LevelNone:
		return "None"
	case LevelBeginner:
		return "Beginner"
	case LevelIntermediate:
		return "Intermediate"
	case LevelAdvanced:
		return "Advanced"
	default:
		if l < LevelNone {
			return "None"
		}
		return "Advanced"
	}
}

// Valid reports whether l is within the defined [LevelNone, LevelAdvanced] range.
func (l SkillLevel) Valid() bool {
	return l >= LevelNone && l <= LevelAdvanced
}

// ParseLevel converts an integer to a SkillLevel clamped to [0, 3].
func ParseLevel(v int) SkillLevel {
	if v <= int(LevelNone) {
		return LevelNone
	}
	if v >= int(LevelAdvanced) {
		return LevelAdvanced
	}
	return SkillLevel(v)
}

// SkillNode is an immutable skill entry loaded from skills.json.
type SkillNode struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	ParentID *int   `json:"parent_id"`
}

// UserSkill represents a skill currently owned by a learner.
type UserSkill struct {
	SkillID   int        `json:"skill_id"`
	SkillName string     `json:"skill_name"`
	Level     SkillLevel `json:"level"`
	Years     float64    `json:"years"`
}

// TargetSkill pairs a taxonomy skill ID with a desired proficiency tier.
type TargetSkill struct {
	SkillID     int        `json:"skill_id"`
	TargetLevel SkillLevel `json:"target_level"`
}

// OverrideAction specifies whether a manual goal adjustment adds or excludes a skill.
type OverrideAction string

const (
	OverrideInclude OverrideAction = "include"
	OverrideExclude OverrideAction = "exclude"
)

// GoalOverride captures an explicit learner scope adjustment on top of a goal.
type GoalOverride struct {
	SkillID     int            `json:"skill_id"`
	Action      OverrideAction `json:"action"`
	TargetLevel SkillLevel     `json:"target_level"`
}

// GoalMode distinguishes curated presets from free-text custom goals.
type GoalMode string

const (
	GoalModePreset GoalMode = "preset"
	GoalModeCustom GoalMode = "custom"
)

// GoalSpec defines what the learner wants to accomplish.
type GoalSpec struct {
	Mode        GoalMode      `json:"mode"`
	PresetID    string        `json:"preset_id"`
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Targets     []TargetSkill `json:"targets"`
}

// SkillProfile holds a learner's identity, owned skills, active goal, and scope overrides.
type SkillProfile struct {
	ID              string               `json:"id"`
	Name            string               `json:"name"`
	Headline        string               `json:"headline"`
	HomeStack       string               `json:"home_stack"`
	YearsExperience float64              `json:"years_experience"`
	Skills          map[int]UserSkill    `json:"skills"`
	Goal            GoalSpec             `json:"goal"`
	Overrides       map[int]GoalOverride `json:"overrides"`
	UpdatedAt       time.Time            `json:"updated_at"`
}

// RolePreset is a curated target role, unfamiliar stack, or project blueprint.
type RolePreset struct {
	ID          string        `json:"id"`
	Title       string        `json:"title"`
	Category    string        `json:"category"`
	Description string        `json:"description"`
	Targets     []TargetSkill `json:"targets"`
}

// GapKind classifies a target skill relative to the learner's current level.
type GapKind string

const (
	GapMissing  GapKind = "missing"
	GapLevelUp  GapKind = "level_up"
	GapMastered GapKind = "mastered"
)

// GapSource indicates why a skill entered the effective target scope.
type GapSource string

const (
	SourceGoal         GapSource = "goal"
	SourcePrerequisite GapSource = "prerequisite"
	SourceManualAdd    GapSource = "manual_add"
)

// GapItem describes one analyzed skill requirement and its gap status.
type GapItem struct {
	SkillID       int        `json:"skill_id"`
	SkillName     string     `json:"skill_name"`
	ParentID      *int       `json:"parent_id"`
	CurrentLevel  SkillLevel `json:"current_level"`
	TargetLevel   SkillLevel `json:"target_level"`
	Kind          GapKind    `json:"kind"`
	Source        GapSource  `json:"source"`
	AncestorChain []string   `json:"ancestor_chain"`
}

// GapReport aggregates all classified gap items, excluded nodes, and summary counts.
type GapReport struct {
	Items         []GapItem   `json:"items"`
	Excluded      []SkillNode `json:"excluded"`
	MissingCount  int         `json:"missing_count"`
	LevelUpCount  int         `json:"level_up_count"`
	MasteredCount int         `json:"mastered_count"`
}

// StepStatus tracks learner progression along a learning path step.
type StepStatus string

const (
	StepCompleted StepStatus = "completed"
	StepUpNext    StepStatus = "up_next"
	StepPending   StepStatus = "pending"
)

// BridgeGuide translates an unfamiliar target skill via cross-stack analogies.
type BridgeGuide struct {
	FromSkills       []string `json:"from_skills"`
	Analogy          string   `json:"analogy"`
	MentalModelShift string   `json:"mental_model_shift"`
	MicroTask        string   `json:"micro_task"`
	Source           string   `json:"source"`
}

// QuizQuestion is one multiple-choice readiness verification prompt.
type QuizQuestion struct {
	Question     string   `json:"question"`
	Options      []string `json:"options"`
	CorrectIndex int      `json:"correct_index"`
	Explanation  string   `json:"explanation"`
}

// VerificationQuiz provides a short readiness check before completing a step.
type VerificationQuiz struct {
	SkillID     int            `json:"skill_id"`
	SkillName   string         `json:"skill_name"`
	TargetLevel SkillLevel     `json:"target_level"`
	Questions   []QuizQuestion `json:"questions"`
	Source      string         `json:"source"`
}

// PathStep is one topologically ordered milestone in a learning path.
type PathStep struct {
	OrderIndex        int         `json:"order_index"`
	SkillID           int         `json:"skill_id"`
	SkillName         string      `json:"skill_name"`
	Phase             string      `json:"phase"`
	FromLevel         SkillLevel  `json:"from_level"`
	TargetLevel       SkillLevel  `json:"target_level"`
	Status            StepStatus  `json:"status"`
	Source            GapSource   `json:"source"`
	PrerequisiteIDs   []int       `json:"prerequisite_ids"`
	PrerequisiteNames []string    `json:"prerequisite_names"`
	EstimatedHours    int         `json:"estimated_hours"`
	MilestoneTask     string      `json:"milestone_task"`
	Bridge            BridgeGuide `json:"bridge"`
	CompletedAt       *time.Time  `json:"completed_at,omitempty"`
}

// PathDiff summarizes how a learning path shifted when recomputed.
type PathDiff struct {
	HasChanges         bool      `json:"has_changes"`
	Reason             string    `json:"reason"`
	PreservedCompleted []string  `json:"preserved_completed"`
	AddedSkills        []string  `json:"added_skills"`
	RemovedSkills      []string  `json:"removed_skills"`
	PreviousNext       string    `json:"previous_next"`
	NewNext            string    `json:"new_next"`
	Summary            string    `json:"summary"`
	CreatedAt          time.Time `json:"created_at"`
}

// FaultMode configures simulated upstream LLM failure modes for resilience testing.
type FaultMode string

const (
	FaultNone        FaultMode = "none"
	FaultHTTP503     FaultMode = "http_503"
	FaultHTTP429     FaultMode = "http_429"
	FaultTimeout     FaultMode = "timeout"
	FaultCorruptJSON FaultMode = "corrupt_json"
)

// CircuitState represents the runtime state of the LLM circuit breaker.
type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
)

// AgentStatus exposes live LLM coaching & resilience telemetry to the UI.
type AgentStatus struct {
	Provider            string       `json:"provider"`
	Configured          bool         `json:"configured"`
	LastSource          string       `json:"last_source"`
	Circuit             CircuitState `json:"circuit"`
	Fault               FaultMode    `json:"fault"`
	ConsecutiveFailures int          `json:"consecutive_failures"`
	LastError           string       `json:"last_error"`
	LastLatencyMs       int64        `json:"last_latency_ms"`
}
