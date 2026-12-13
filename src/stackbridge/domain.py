"""Pure domain models, enums, and exceptions for StackBridge."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from enum import IntEnum, StrEnum


class NotFoundError(Exception):
    """Raised when a requested domain entity or skill cannot be found."""


class InvalidInputError(ValueError):
    """Raised when input data fails domain or taxonomy validation."""


class SkillLevel(IntEnum):
    """Discrete mastery tiers for a skill (0..3)."""

    NONE = 0
    BEGINNER = 1
    INTERMEDIATE = 2
    ADVANCED = 3

    @property
    def label(self) -> str:
        """Return the human-readable label for this mastery level."""
        match self:
            case SkillLevel.NONE:
                return "None"
            case SkillLevel.BEGINNER:
                return "Beginner"
            case SkillLevel.INTERMEDIATE:
                return "Intermediate"
            case SkillLevel.ADVANCED:
                return "Advanced"
            case _:
                return "None" if self < SkillLevel.NONE else "Advanced"


def parse_level(v: int) -> SkillLevel:
    """Convert an integer to a SkillLevel clamped to [0, 3]."""
    if v <= int(SkillLevel.NONE):
        return SkillLevel.NONE
    if v >= int(SkillLevel.ADVANCED):
        return SkillLevel.ADVANCED
    return SkillLevel(v)


class OverrideAction(StrEnum):
    """Specifies whether a manual goal adjustment adds or excludes a skill."""

    INCLUDE = "include"
    EXCLUDE = "exclude"


class GoalMode(StrEnum):
    """Distinguishes curated presets from free-text custom goals."""

    PRESET = "preset"
    CUSTOM = "custom"


class GapKind(StrEnum):
    """Classifies a target skill relative to the learner's current level."""

    MISSING = "missing"
    LEVEL_UP = "level_up"
    MASTERED = "mastered"


class GapSource(StrEnum):
    """Indicates why a skill entered the effective target scope."""

    GOAL = "goal"
    PREREQUISITE = "prerequisite"
    MANUAL_ADD = "manual_add"


class StepStatus(StrEnum):
    """Tracks learner progression along a learning path step."""

    COMPLETED = "completed"
    UP_NEXT = "up_next"
    PENDING = "pending"


class FaultMode(StrEnum):
    """Configures simulated upstream LLM failure modes for resilience testing."""

    NONE = "none"
    HTTP_503 = "http_503"
    HTTP_429 = "http_429"
    TIMEOUT = "timeout"
    CORRUPT_JSON = "corrupt_json"


class CircuitState(StrEnum):
    """Represents the runtime state of the LLM circuit breaker."""

    CLOSED = "closed"
    OPEN = "open"
    HALF_OPEN = "half_open"


@dataclass(frozen=True, slots=True)
class SkillNode:
    """An immutable skill entry loaded from skills.json."""

    id: int
    name: str
    parent_id: int | None = None


@dataclass(frozen=True, slots=True)
class UserSkill:
    """A skill currently owned by a learner."""

    skill_id: int
    skill_name: str = ""
    level: SkillLevel = SkillLevel.NONE
    years: float = 0.0


@dataclass(frozen=True, slots=True)
class TargetSkill:
    """Pairs a taxonomy skill ID with a desired proficiency tier."""

    skill_id: int
    target_level: SkillLevel = SkillLevel.INTERMEDIATE


@dataclass(frozen=True, slots=True)
class GoalOverride:
    """Explicit learner scope adjustment on top of a goal."""

    skill_id: int
    action: OverrideAction
    target_level: SkillLevel = SkillLevel.INTERMEDIATE


@dataclass(slots=True)
class GoalSpec:
    """Defines what the learner wants to accomplish."""

    mode: GoalMode = GoalMode.PRESET
    preset_id: str = ""
    title: str = ""
    description: str = ""
    targets: list[TargetSkill] = field(default_factory=list)


@dataclass(slots=True)
class SkillProfile:
    """Holds a learner's identity, owned skills, active goal, and scope overrides."""

    id: str
    name: str = ""
    headline: str = ""
    home_stack: str = ""
    years_experience: float = 0.0
    skills: dict[int, UserSkill] = field(default_factory=dict)
    goal: GoalSpec = field(default_factory=GoalSpec)
    overrides: dict[int, GoalOverride] = field(default_factory=dict)
    updated_at: datetime | None = None


@dataclass(frozen=True, slots=True)
class RolePreset:
    """A curated target role, unfamiliar stack, or project blueprint."""

    id: str
    title: str
    category: str
    description: str
    targets: list[TargetSkill] = field(default_factory=list)


@dataclass(frozen=True, slots=True)
class GapItem:
    """Describes one analyzed skill requirement and its gap status."""

    skill_id: int
    skill_name: str
    parent_id: int | None
    current_level: SkillLevel
    target_level: SkillLevel
    kind: GapKind
    source: GapSource
    ancestor_chain: list[str] = field(default_factory=list)


@dataclass(slots=True)
class GapReport:
    """Aggregates all classified gap items, excluded nodes, and summary counts."""

    items: list[GapItem] = field(default_factory=list)
    excluded: list[SkillNode] = field(default_factory=list)
    missing_count: int = 0
    level_up_count: int = 0
    mastered_count: int = 0


@dataclass(frozen=True, slots=True)
class BridgeGuide:
    """Translates an unfamiliar target skill via cross-stack analogies."""

    from_skills: list[str] = field(default_factory=list)
    analogy: str = ""
    mental_model_shift: str = ""
    micro_task: str = ""
    source: str = "fallback"


@dataclass(frozen=True, slots=True)
class QuizQuestion:
    """One multiple-choice readiness verification prompt."""

    question: str
    options: list[str]
    correct_index: int
    explanation: str


@dataclass(frozen=True, slots=True)
class VerificationQuiz:
    """Provides a short readiness check before completing a step."""

    skill_id: int
    skill_name: str
    target_level: SkillLevel
    questions: list[QuizQuestion] = field(default_factory=list)
    source: str = "fallback"


@dataclass(frozen=True, slots=True)
class CoachAnswer:
    """Grounded coaching answer to a learner's free-form question."""

    question: str
    answer: str
    source: str = "fallback"
    referenced_skills: list[str] = field(default_factory=list)


@dataclass(slots=True)
class PathStep:
    """One topologically ordered milestone in a learning path."""

    order_index: int
    skill_id: int
    skill_name: str
    phase: str
    from_level: SkillLevel
    target_level: SkillLevel
    status: StepStatus
    source: GapSource
    prerequisite_ids: list[int] = field(default_factory=list)
    prerequisite_names: list[str] = field(default_factory=list)
    estimated_hours: int = 3
    milestone_task: str = ""
    bridge: BridgeGuide = field(default_factory=BridgeGuide)
    completed_at: datetime | None = None


@dataclass(slots=True)
class PathDiff:
    """Summarizes how a learning path shifted when recomputed."""

    has_changes: bool = False
    reason: str = ""
    preserved_completed: list[str] = field(default_factory=list)
    added_skills: list[str] = field(default_factory=list)
    removed_skills: list[str] = field(default_factory=list)
    previous_next: str = ""
    new_next: str = ""
    summary: str = ""
    created_at: datetime | None = None


@dataclass(slots=True)
class AgentStatus:
    """Exposes live LLM coaching and resilience telemetry to the UI."""

    provider: str = "gemini"
    configured: bool = False
    last_source: str = "fallback"
    circuit: CircuitState = CircuitState.CLOSED
    fault: FaultMode = FaultMode.NONE
    consecutive_failures: int = 0
    last_error: str = ""
    last_latency_ms: int = 0
