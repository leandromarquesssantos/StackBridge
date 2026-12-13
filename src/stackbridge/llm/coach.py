"""Coach protocol, configuration, and factory for StackBridge LLM coaching."""

from __future__ import annotations

from dataclasses import dataclass
from typing import Protocol, runtime_checkable

from stackbridge.domain import (
    AgentStatus,
    BridgeGuide,
    CoachAnswer,
    FaultMode,
    PathStep,
    SkillProfile,
    TargetSkill,
    VerificationQuiz,
)
from stackbridge.taxonomy.graph import SkillGraph

DEFAULT_GEMINI_MODEL = "gemini-2.5-flash"
DEFAULT_GEMINI_BASE_URL = "https://generativelanguage.googleapis.com"
DEFAULT_ATTEMPT_TIMEOUT = 6.0
DEFAULT_MAX_RETRIES = 2
DEFAULT_FAILURE_THRESHOLD = 2
DEFAULT_COOLDOWN_PERIOD = 20.0
DEFAULT_BACKOFF_BASE = 0.1


@dataclass(frozen=True, slots=True)
class CoachConfig:
    """Configures the Gemini client, retry backoff, and circuit-breaker thresholds."""

    api_key: str = ""
    model: str = DEFAULT_GEMINI_MODEL
    base_url: str = DEFAULT_GEMINI_BASE_URL
    attempt_timeout: float = DEFAULT_ATTEMPT_TIMEOUT
    max_retries: int = DEFAULT_MAX_RETRIES
    failure_threshold: int = DEFAULT_FAILURE_THRESHOLD
    cooldown_period: float = DEFAULT_COOLDOWN_PERIOD
    backoff_base: float = DEFAULT_BACKOFF_BASE

    def with_defaults(self) -> CoachConfig:
        """Return a normalized CoachConfig with default values applied for unset fields."""
        api_key = self.api_key.strip()
        model = self.model.strip() or DEFAULT_GEMINI_MODEL
        base_url = self.base_url.strip().rstrip("/") or DEFAULT_GEMINI_BASE_URL
        attempt_timeout = self.attempt_timeout if self.attempt_timeout > 0 else DEFAULT_ATTEMPT_TIMEOUT
        max_retries = self.max_retries if self.max_retries >= 0 else DEFAULT_MAX_RETRIES
        failure_threshold = (
            self.failure_threshold if self.failure_threshold > 0 else DEFAULT_FAILURE_THRESHOLD
        )
        cooldown_period = (
            self.cooldown_period if self.cooldown_period > 0 else DEFAULT_COOLDOWN_PERIOD
        )
        backoff_base = self.backoff_base if self.backoff_base > 0 else DEFAULT_BACKOFF_BASE
        return CoachConfig(
            api_key=api_key,
            model=model,
            base_url=base_url,
            attempt_timeout=attempt_timeout,
            max_retries=max_retries,
            failure_threshold=failure_threshold,
            cooldown_period=cooldown_period,
            backoff_base=backoff_base,
        )


@runtime_checkable
class Coach(Protocol):
    """Provides AI-powered goal mapping, bridge analogies, quizzes, and Ask Coach."""

    def interpret_goal(
        self,
        goal_text: str,
        profile: SkillProfile,
    ) -> tuple[list[TargetSkill], str]:
        """Translate a free-text learning goal into validated taxonomy TargetSkills."""
        ...

    def generate_bridge(
        self,
        profile: SkillProfile,
        step: PathStep,
    ) -> BridgeGuide:
        """Generate a personalized cross-stack BridgeGuide for step."""
        ...

    def generate_quiz(
        self,
        profile: SkillProfile,
        step: PathStep,
    ) -> VerificationQuiz:
        """Generate a 2-question practical readiness quiz for step."""
        ...

    def ask(
        self,
        profile: SkillProfile,
        step: PathStep | None,
        question: str,
    ) -> CoachAnswer:
        """Answer a learner's free-form question grounded in profile and taxonomy."""
        ...

    def set_fault_mode(self, mode: FaultMode) -> None:
        """Activate or clear a simulated upstream LLM failure mode."""
        ...

    def reset_circuit(self) -> None:
        """Reset the circuit breaker to closed and clear active faults/errors."""
        ...

    def status(self) -> AgentStatus:
        """Return live, secret-scrubbed LLM provider and circuit-breaker telemetry."""
        ...


def new_coach(cfg: CoachConfig, graph: SkillGraph | None) -> Coach:
    """Construct the production Coach stack (ResilientTransport -> GeminiClient -> FallbackCoach)."""
    from stackbridge.llm.fallback import FallbackCoach
    from stackbridge.llm.gemini import GeminiClient
    from stackbridge.llm.transport import ResilientTransport

    resolved = cfg.with_defaults()
    transport = ResilientTransport(cfg=resolved)
    gemini = GeminiClient(cfg=resolved, graph=graph, transport=transport)
    return FallbackCoach(cfg=resolved, graph=graph, gemini=gemini, transport=transport)
