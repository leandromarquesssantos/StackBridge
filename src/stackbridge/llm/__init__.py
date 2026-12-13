"""Resilient Gemini coaching client, circuit-breaker transport, and offline fallback."""

from stackbridge.llm.coach import Coach, CoachConfig, new_coach
from stackbridge.llm.fallback import FallbackCoach
from stackbridge.llm.gemini import GeminiClient
from stackbridge.llm.transport import (
    CircuitOpenError,
    ResilientTransport,
    TransportSnapshot,
    sanitize_secret,
)

__all__ = [
    "CircuitOpenError",
    "Coach",
    "CoachConfig",
    "FallbackCoach",
    "GeminiClient",
    "ResilientTransport",
    "TransportSnapshot",
    "new_coach",
    "sanitize_secret",
]
