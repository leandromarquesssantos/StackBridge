"""Resilient httpx transport with circuit breaker, retries, fault injection, and secret scrubbing."""

from __future__ import annotations

import re
import threading
import time
from dataclasses import dataclass

import httpx

from stackbridge.domain import CircuitState, FaultMode
from stackbridge.llm.coach import CoachConfig

_QUERY_KEY_PATTERN = re.compile(r"""(?i)([?&](?:api[_-]?)?key=)([^&\s"']+)""")
_RETRYABLE_STATUS_CODES = frozenset({429, 500, 502, 503, 504})


class CircuitOpenError(RuntimeError):
    """Raised when the LLM circuit breaker is open and rejecting upstream calls."""


@dataclass(frozen=True, slots=True)
class TransportSnapshot:
    """Atomic point-in-time view of ResilientTransport telemetry."""

    circuit: CircuitState
    fault: FaultMode
    consecutive_failures: int
    last_error: str
    last_latency_ms: int


def sanitize_secret(msg: str, secret: str = "") -> str:
    """Redact API keys and query-parameter secrets from telemetry and error strings."""
    out = msg.strip()
    if secret:
        out = out.replace(secret, "[REDACTED]")
    out = _QUERY_KEY_PATTERN.sub(r"\1[REDACTED]", out)
    if len(out) > 240:
        out = out[:240] + "..."
    return out


def sanitize_error(err: Exception, secret: str = "") -> Exception:
    """Return an exception whose message has any secret material redacted."""
    if isinstance(err, CircuitOpenError):
        return err
    raw = str(err)
    clean = sanitize_secret(raw, secret)
    if clean == raw:
        return err
    if isinstance(err, httpx.TimeoutException):
        return httpx.ReadTimeout(clean)
    if isinstance(err, TimeoutError):
        return TimeoutError(clean)
    return RuntimeError(clean)


class ResilientTransport(httpx.BaseTransport):
    """Wraps an httpx.BaseTransport with fault injection, retries, and a circuit breaker."""

    def __init__(
        self,
        base: httpx.BaseTransport | None = None,
        cfg: CoachConfig | None = None,
    ) -> None:
        self._base: httpx.BaseTransport = base if base is not None else httpx.HTTPTransport()
        resolved = (cfg or CoachConfig()).with_defaults()
        self._attempt_timeout = resolved.attempt_timeout
        self._max_retries = resolved.max_retries
        self._failure_threshold = resolved.failure_threshold
        self._cooldown_period = resolved.cooldown_period
        self._backoff_base = resolved.backoff_base
        self._redact_secret = resolved.api_key

        self._lock = threading.Lock()
        self._fault = FaultMode.NONE
        self._circuit = CircuitState.CLOSED
        self._half_open_probe_in_flight = False
        self._consecutive_failures = 0
        self._opened_at: float | None = None
        self._last_error = ""
        self._last_latency_ms = 0

    def close(self) -> None:
        """Close the underlying transport."""
        self._base.close()

    def set_fault_mode(self, mode: FaultMode) -> None:
        """Update the active fault-injection mode for live resilience testing."""
        try:
            validated = FaultMode(mode)
        except ValueError:
            validated = FaultMode.NONE
        with self._lock:
            self._fault = validated

    def fault_mode(self) -> FaultMode:
        """Return the currently active fault-injection mode."""
        with self._lock:
            return self._fault

    def reset_circuit(self) -> None:
        """Restore circuit breaker to closed, clear active faults, and reset error counters."""
        with self._lock:
            self._circuit = CircuitState.CLOSED
            self._fault = FaultMode.NONE
            self._half_open_probe_in_flight = False
            self._consecutive_failures = 0
            self._opened_at = None
            self._last_error = ""

    def snapshot(self) -> TransportSnapshot:
        """Return a thread-safe copy of transport telemetry."""
        with self._lock:
            return TransportSnapshot(
                circuit=self._circuit,
                fault=self._fault,
                consecutive_failures=self._consecutive_failures,
                last_error=self._last_error,
                last_latency_ms=self._last_latency_ms,
            )

    def is_open_within_cooldown(self) -> bool:
        """Report whether the circuit is open and its cooldown period has not elapsed."""
        with self._lock:
            if self._circuit != CircuitState.OPEN or self._opened_at is None:
                return False
            if (time.monotonic() - self._opened_at) < self._cooldown_period:
                self._last_error = "llm circuit breaker is open"
                self._last_latency_ms = 0
                return True
            return False

    def recover_idle_no_key_circuit(self) -> None:
        """Transition an expired open circuit to closed when no API key is configured."""
        with self._lock:
            if (
                self._circuit == CircuitState.OPEN
                and self._opened_at is not None
                and (time.monotonic() - self._opened_at) >= self._cooldown_period
            ):
                self._circuit = CircuitState.CLOSED
                self._half_open_probe_in_flight = False
                self._consecutive_failures = 0
                self._opened_at = None

    def set_status_note(self, note: str) -> None:
        """Record an informational degradation note without incrementing failure counters."""
        clean = sanitize_secret(note, self._redact_secret)
        with self._lock:
            self._last_error = clean
            self._last_latency_ms = 0

    def record_payload_error(self, err: Exception | str) -> None:
        """Record a response decode or schema validation failure in telemetry."""
        clean = sanitize_secret(str(err), self._redact_secret)
        with self._lock:
            self._last_error = clean

    def handle_request(self, request: httpx.Request) -> httpx.Response:
        """Execute request with fault injection, circuit breaking, timeouts, and retries."""
        start = time.monotonic()
        is_half_open_probe, allowed = self._acquire_circuit_slot(start)
        if not allowed:
            raise CircuitOpenError("llm circuit breaker is open")

        probe_settled = False
        try:
            max_attempts = 1 if is_half_open_probe else 1 + self._max_retries
            for attempt in range(max_attempts):
                if attempt > 0:
                    backoff = self._backoff_base * (2 ** (attempt - 1))
                    if backoff > 0:
                        time.sleep(backoff)

                attempt_request = self._with_attempt_timeout(request)
                try:
                    resp = self._execute_single_attempt(attempt_request)
                except Exception as exc:
                    clean_exc = sanitize_error(exc, self._redact_secret)
                    if attempt + 1 < max_attempts:
                        continue
                    latency_ms = int((time.monotonic() - start) * 1000)
                    self._record_failure(str(clean_exc), latency_ms, is_half_open_probe)
                    probe_settled = True
                    raise RuntimeError(f"llm transport attempt failed: {clean_exc}") from clean_exc

                if resp.status_code in _RETRYABLE_STATUS_CODES:
                    if attempt + 1 < max_attempts:
                        resp.close()
                        continue
                    latency_ms = int((time.monotonic() - start) * 1000)
                    self._record_failure(
                        f"upstream returned HTTP {resp.status_code}",
                        latency_ms,
                        is_half_open_probe,
                    )
                    probe_settled = True
                    return resp

                if resp.status_code >= 400:
                    latency_ms = int((time.monotonic() - start) * 1000)
                    msg = f"upstream client error HTTP {resp.status_code}"
                    if is_half_open_probe:
                        self._record_failure(msg, latency_ms, True)
                    else:
                        self._set_last_error_only(msg, latency_ms)
                    probe_settled = True
                    return resp

                latency_ms = int((time.monotonic() - start) * 1000)
                self._record_success(latency_ms)
                probe_settled = True
                return resp

            latency_ms = int((time.monotonic() - start) * 1000)
            msg = "exhausted transport attempts"
            self._record_failure(msg, latency_ms, is_half_open_probe)
            probe_settled = True
            raise RuntimeError(msg)
        finally:
            if is_half_open_probe and not probe_settled:
                with self._lock:
                    self._half_open_probe_in_flight = False

    def _with_attempt_timeout(self, request: httpx.Request) -> httpx.Request:
        extensions = dict(request.extensions)
        extensions["timeout"] = {
            "connect": self._attempt_timeout,
            "read": self._attempt_timeout,
            "write": self._attempt_timeout,
            "pool": self._attempt_timeout,
        }
        return httpx.Request(
            method=request.method,
            url=request.url,
            headers=request.headers,
            content=request.content,
            extensions=extensions,
        )

    def _acquire_circuit_slot(self, start: float) -> tuple[bool, bool]:
        with self._lock:
            if self._circuit == CircuitState.OPEN:
                if (
                    self._opened_at is not None
                    and (time.monotonic() - self._opened_at) < self._cooldown_period
                ):
                    self._last_error = "llm circuit breaker is open"
                    self._last_latency_ms = int((time.monotonic() - start) * 1000)
                    return False, False
                self._circuit = CircuitState.HALF_OPEN
                self._half_open_probe_in_flight = True
                return True, True
            if self._circuit == CircuitState.HALF_OPEN:
                if self._half_open_probe_in_flight:
                    self._last_error = "llm circuit breaker is open"
                    self._last_latency_ms = int((time.monotonic() - start) * 1000)
                    return False, False
                self._half_open_probe_in_flight = True
                return True, True
            return False, True

    def _execute_single_attempt(self, request: httpx.Request) -> httpx.Response:
        fault = self.fault_mode()
        if fault == FaultMode.HTTP_503:
            return httpx.Response(
                status_code=503,
                headers={"Content-Type": "application/json"},
                json={"error": {"code": 503, "message": "simulated 503 service unavailable"}},
                request=request,
            )
        if fault == FaultMode.HTTP_429:
            return httpx.Response(
                status_code=429,
                headers={"Content-Type": "application/json"},
                json={"error": {"code": 429, "message": "simulated 429 too many requests"}},
                request=request,
            )
        if fault == FaultMode.TIMEOUT:
            delay = min(self._attempt_timeout, 0.05) if self._attempt_timeout > 0 else 0.05
            time.sleep(delay)
            raise httpx.ReadTimeout("simulated upstream timeout", request=request)
        if fault == FaultMode.CORRUPT_JSON:
            return httpx.Response(
                status_code=200,
                headers={"Content-Type": "application/json"},
                content=b'{"candidates":[{"content":{"parts":[{"text":"{corrupt"',
                request=request,
            )
        return self._base.handle_request(request)

    def _record_success(self, latency_ms: int) -> None:
        with self._lock:
            self._circuit = CircuitState.CLOSED
            self._half_open_probe_in_flight = False
            self._consecutive_failures = 0
            self._opened_at = None
            self._last_error = ""
            self._last_latency_ms = latency_ms

    def _record_failure(self, err_msg: str, latency_ms: int, is_half_open_probe: bool) -> None:
        clean = sanitize_secret(err_msg, self._redact_secret)
        with self._lock:
            self._half_open_probe_in_flight = False
            self._consecutive_failures += 1
            self._last_error = clean
            self._last_latency_ms = latency_ms
            if is_half_open_probe or self._consecutive_failures >= self._failure_threshold:
                self._circuit = CircuitState.OPEN
                self._opened_at = time.monotonic()

    def _set_last_error_only(self, err_msg: str, latency_ms: int) -> None:
        clean = sanitize_secret(err_msg, self._redact_secret)
        with self._lock:
            self._last_error = clean
            self._last_latency_ms = latency_ms
