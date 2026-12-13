"""Deterministic offline fallback coach wrapping GeminiClient."""

from __future__ import annotations

import threading

from stackbridge.domain import (
    AgentStatus,
    BridgeGuide,
    CoachAnswer,
    FaultMode,
    GapSource,
    InvalidInputError,
    PathStep,
    QuizQuestion,
    SkillLevel,
    SkillProfile,
    StepStatus,
    TargetSkill,
    VerificationQuiz,
)
from stackbridge.llm.coach import CoachConfig
from stackbridge.llm.gemini import (
    GeminiClient,
    clamp_target_level,
    describe_ancestors,
    resolve_step_skill_name,
    top_profile_skill_names,
    validate_ask_question,
)
from stackbridge.llm.transport import ResilientTransport, sanitize_secret
from stackbridge.taxonomy.graph import SkillGraph


class FallbackCoach:
    """Wraps GeminiClient and guarantees zero-breakage deterministic coaching."""

    def __init__(
        self,
        cfg: CoachConfig,
        graph: SkillGraph | None,
        gemini: GeminiClient | None = None,
        transport: ResilientTransport | None = None,
    ) -> None:
        self._cfg = cfg.with_defaults()
        self._graph = graph
        self._transport = transport if transport is not None else ResilientTransport(cfg=self._cfg)
        self._gemini = (
            gemini
            if gemini is not None
            else GeminiClient(cfg=self._cfg, graph=self._graph, transport=self._transport)
        )
        self._lock = threading.Lock()
        self._last_source = "gemini" if self._cfg.api_key else "fallback"

    def set_fault_mode(self, mode: FaultMode) -> None:
        """Activate or clear a simulated upstream LLM failure mode."""
        self._transport.set_fault_mode(mode)

    def reset_circuit(self) -> None:
        """Reset circuit breaker to closed, clear active faults, and clear last_error."""
        self._transport.reset_circuit()

    def status(self) -> AgentStatus:
        """Return a live, secret-scrubbed snapshot of LLM provider and circuit telemetry."""
        snap = self._transport.snapshot()
        with self._lock:
            src = self._last_source
        return AgentStatus(
            provider="gemini",
            configured=bool(self._cfg.api_key),
            last_source=src,
            circuit=snap.circuit,
            fault=snap.fault,
            consecutive_failures=snap.consecutive_failures,
            last_error=sanitize_secret(snap.last_error, self._cfg.api_key),
            last_latency_ms=snap.last_latency_ms,
        )

    def _set_last_source(self, source: str) -> None:
        with self._lock:
            self._last_source = source

    def interpret_goal(
        self,
        goal_text: str,
        profile: SkillProfile,
    ) -> tuple[list[TargetSkill], str]:
        """Attempt Gemini goal mapping and degrade transparently to deterministic matching."""
        try:
            targets, rationale = self._gemini.interpret_goal(goal_text, profile)
            if len(targets) >= 2:
                self._set_last_source("gemini")
                return targets, rationale
        except Exception:
            pass

        self._set_last_source("fallback")
        det_targets = self._deterministic_targets(goal_text)
        det_rationale = self._deterministic_goal_rationale(goal_text, det_targets, profile)
        return det_targets, det_rationale

    def generate_bridge(
        self,
        profile: SkillProfile,
        step: PathStep,
    ) -> BridgeGuide:
        """Attempt Gemini bridge generation and degrade transparently to deterministic bridges."""
        try:
            guide = self._gemini.generate_bridge(profile, step)
            if guide.analogy:
                self._set_last_source("gemini")
                return BridgeGuide(
                    from_skills=guide.from_skills,
                    analogy=guide.analogy,
                    mental_model_shift=guide.mental_model_shift,
                    micro_task=guide.micro_task,
                    source="gemini",
                )
        except Exception:
            pass

        self._set_last_source("fallback")
        return self._deterministic_bridge(profile, step)

    def generate_quiz(
        self,
        profile: SkillProfile,
        step: PathStep,
    ) -> VerificationQuiz:
        """Attempt Gemini quiz generation and degrade transparently to deterministic quizzes."""
        try:
            quiz = self._gemini.generate_quiz(profile, step)
            if len(quiz.questions) >= 2:
                self._set_last_source("gemini")
                return VerificationQuiz(
                    skill_id=quiz.skill_id,
                    skill_name=quiz.skill_name,
                    target_level=quiz.target_level,
                    questions=quiz.questions,
                    source="gemini",
                )
        except Exception:
            pass

        self._set_last_source("fallback")
        return self._deterministic_quiz(step)

    def ask(
        self,
        profile: SkillProfile,
        step: PathStep | None,
        question: str,
    ) -> CoachAnswer:
        """Answer a learner's question via Gemini or deterministic taxonomy-grounded fallback."""
        clean_question = validate_ask_question(question)
        try:
            answer = self._gemini.ask(profile, step, clean_question)
            if answer.answer:
                self._set_last_source("gemini")
                return CoachAnswer(
                    question=clean_question,
                    answer=answer.answer,
                    source="gemini",
                    referenced_skills=answer.referenced_skills,
                )
        except InvalidInputError:
            raise
        except Exception:
            pass

        self._set_last_source("fallback")
        return self._deterministic_ask(profile, step, clean_question)

    def _deterministic_ask(
        self,
        profile: SkillProfile,
        step: PathStep | None,
        question: str,
    ) -> CoachAnswer:
        lower_q = question.lower()
        anchors = top_profile_skill_names(
            self._graph, profile, step.skill_id if step is not None else 0, 2
        )

        if step is not None:
            skill_name = resolve_step_skill_name(self._graph, step)
            anc_nodes = self._graph.ancestors(step.skill_id) if self._graph is not None else []
            chain = describe_ancestors(self._graph, step.skill_id)
            target_lvl = clamp_target_level(int(step.target_level))
            step_refs = _dedupe_strings(
                [a.name for a in anc_nodes] + [skill_name] + anchors
            )
        else:
            skill_name = profile.goal.title.strip() or "your active goal"
            anc_nodes = []
            chain = skill_name
            target_lvl = SkillLevel.INTERMEDIATE
            goal_names = self._goal_skill_names(profile)
            step_refs = _dedupe_strings(goal_names + anchors)

        if any(kw in lower_q for kw in ("why", "prereq", "prerequisite", "before", "foundation")):
            if step is not None and anc_nodes:
                parent_name = anc_nodes[-1].name
                answer = (
                    f"In skills.json, {skill_name} builds on the prerequisite chain {chain}. "
                    f"Mastering {parent_name} before {skill_name} establishes the core mental model, "
                    f"terminology, and failure modes so you aren't debugging {skill_name} abstractions blind."
                )
            elif step is not None:
                answer = (
                    f"{skill_name} is a root skill in skills.json with no prior ancestor prerequisites, "
                    f"scheduled early so downstream skills in your path can build on a solid {target_lvl.label} foundation."
                )
            else:
                answer = (
                    f"StackBridge orders every prerequisite ancestor from skills.json strictly before its "
                    f"child skills in your roadmap ({', '.join(step_refs) or 'root foundations'})."
                )
            return CoachAnswer(
                question=question,
                answer=answer,
                source="fallback",
                referenced_skills=step_refs,
            )

        if any(kw in lower_q for kw in ("next", "after", "roadmap", "then")):
            goal_label = profile.goal.title.strip() or "your cross-stack goal"
            if step is not None:
                milestone = step.milestone_task.strip() or f"complete the {skill_name} hands-on check"
                answer = (
                    f"Your current step is {skill_name} ({step.from_level.label} -> {target_lvl.label}, "
                    f"phase: {step.phase}). Focus on: {milestone}. Once verified, your roadmap advances "
                    f"toward {goal_label}."
                )
            else:
                goal_skills = ", ".join(self._goal_skill_names(profile)) or goal_label
                answer = (
                    f"Your active roadmap targets {goal_label} ({goal_skills}). "
                    f"Start with the first uncompleted prerequisite step in your learning path."
                )
            return CoachAnswer(
                question=question,
                answer=answer,
                source="fallback",
                referenced_skills=step_refs,
            )

        if any(kw in lower_q for kw in ("how", "like", "analog", "compar", "similar")):
            bridge_step = step or self._synthetic_step_for_ask(profile)
            bridge = self._deterministic_bridge(profile, bridge_step)
            refs = _dedupe_strings(bridge.from_skills + [resolve_step_skill_name(self._graph, bridge_step)])
            answer = f"{bridge.analogy} Mental model shift: {bridge.mental_model_shift}"
            return CoachAnswer(
                question=question,
                answer=answer,
                source="fallback",
                referenced_skills=refs,
            )

        focus = (
            f"{skill_name} ({chain}, target {target_lvl.label})"
            if step is not None
            else f"{skill_name} ({', '.join(step_refs) or 'skills.json roadmap'})"
        )
        return CoachAnswer(
            question=question,
            answer=(
                f"Offline fallback coach can't answer open-ended questions outside your taxonomy path — "
                f"here's your current focus: {focus}."
            ),
            source="fallback",
            referenced_skills=step_refs,
        )

    def _goal_skill_names(self, profile: SkillProfile) -> list[str]:
        if self._graph is None:
            return []
        names: list[str] = []
        for t in profile.goal.targets:
            node = self._graph.get(t.skill_id)
            if node is not None:
                names.append(node.name)
        return names

    def _synthetic_step_for_ask(self, profile: SkillProfile) -> PathStep:
        if profile.goal.targets and self._graph is not None:
            first = profile.goal.targets[0]
            node = self._graph.get(first.skill_id)
            if node is not None:
                return PathStep(
                    order_index=1,
                    skill_id=node.id,
                    skill_name=node.name,
                    phase="Core",
                    from_level=SkillLevel.NONE,
                    target_level=first.target_level,
                    status=StepStatus.UP_NEXT,
                    source=GapSource.GOAL,
                )
        return PathStep(
            order_index=1,
            skill_id=0,
            skill_name=profile.goal.title.strip() or "Target Stack",
            phase="Core",
            from_level=SkillLevel.NONE,
            target_level=SkillLevel.INTERMEDIATE,
            status=StepStatus.UP_NEXT,
            source=GapSource.GOAL,
        )

    def _deterministic_targets(self, goal_text: str) -> list[TargetSkill]:
        if self._graph is None:
            return []
        return self._graph.match_free_text_goal(goal_text)

    def _deterministic_goal_rationale(
        self,
        goal_text: str,
        targets: list[TargetSkill],
        profile: SkillProfile,
    ) -> str:
        if not targets or self._graph is None:
            return "Mapped learning goal using deterministic skills.json taxonomy rules."

        skill_labels: list[str] = []
        families: list[str] = []
        family_seen: set[str] = set()
        owned_overlap = 0

        for t in targets:
            node = self._graph.get(t.skill_id)
            if node is None:
                continue
            skill_labels.append(f"{node.name} ({t.target_level.label})")
            fam = self._graph.root_family(node.id)
            if fam and fam not in family_seen:
                family_seen.add(fam)
                families.append(fam)
            us = profile.skills.get(node.id)
            if us is not None and us.level > SkillLevel.NONE:
                owned_overlap += 1

        trimmed_goal = goal_text.strip() or "cross-stack backend engineering"
        overlap_clause = "building upward from root prerequisites in skills.json"
        if owned_overlap > 0:
            overlap_clause = (
                f"leveraging {owned_overlap} existing skill overlap(s) while filling ancestor "
                "prerequisites in skills.json"
            )

        return (
            f"Deterministic taxonomy matcher mapped {trimmed_goal!r} across "
            f"{', '.join(families)} ecosystem domain(s) [{', '.join(skill_labels)}], {overlap_clause}."
        )

    def _deterministic_bridge(self, profile: SkillProfile, step: PathStep) -> BridgeGuide:
        skill_name = resolve_step_skill_name(self._graph, step)
        target_lvl = clamp_target_level(int(step.target_level))
        anchors = top_profile_skill_names(self._graph, profile, step.skill_id, 2)

        if len(anchors) == 2:
            anchor_label = f"{anchors[0]} and {anchors[1]}"
        elif len(anchors) == 1:
            anchor_label = anchors[0]
        else:
            anchor_label = profile.home_stack.strip() or "your existing software engineering stack"

        family = skill_name
        parent_name = ""
        if self._graph is not None:
            rf = self._graph.root_family(step.skill_id)
            if rf:
                family = rf
            ancs = self._graph.ancestors(step.skill_id)
            if ancs:
                parent_name = ancs[-1].name

        lower_skill = skill_name.lower()
        lower_family = family.lower()
        source_hint = _detect_source_flavor(anchors, profile.home_stack)

        if lower_skill == "golang":
            analogy = (
                f"Coming from {anchor_label}, think of Go packages as cohesive service modules with "
                f"implicit structural interfaces ({_source_interface_comparison(source_hint)}) and "
                "goroutines + channels replacing heavy thread pools or callback chains."
            )
            shift = (
                f"Trade exception hierarchies and framework magic in {anchor_label} for explicit "
                "(value, error) returns, context.Context cancellation propagation, and small interfaces "
                "defined at the consumer boundary."
            )
            micro_task = (
                'Implement a Go HTTP handler with context.WithTimeout, fmt.Errorf("%w") wrapping, '
                f"and a table-driven httptest suite reaching {target_lvl.label} rigor."
            )
        elif lower_skill in {"rag", "ai engineering", "ai", "openai api", "prompt engineering", "langchain"}:
            analogy = (
                f"Anchor {skill_name} to {anchor_label}: treat retrieval + prompt assembly like a typed "
                "query-and-presenter pipeline where retrieved context chunks act as grounded read-models "
                "and JSON schemas enforce response contracts."
            )
            shift = (
                f"Move from purely deterministic CRUD calls in {anchor_label} to probabilistic I/O "
                "engineering: bound latency with per-attempt timeouts, validate output schemas strictly, "
                "and always wire a deterministic fallback."
            )
            micro_task = (
                f"Build a {skill_name} micro-workflow that enforces strict JSON schema validation, "
                f"rejects hallucinated identifiers, and passes an offline fixture test ({target_lvl.label})."
            )
        elif lower_skill in {"fastapi", "django", "flask"} or lower_family == "python":
            analogy = (
                f"Map {skill_name} onto your experience in {anchor_label}: Python type hints + "
                "Pydantic/ASGI middleware play the same contract-validation and dependency-wiring role "
                "as typed DTOs and routers."
            )
            shift = (
                f"Shift from {anchor_label} compile/runtime habits toward explicit virtual-env isolation, "
                f"async-vs-blocking I/O discipline on the event loop, and boundary validation in {skill_name}."
            )
            micro_task = (
                f"Write a {skill_name} endpoint or data module with typed input validation, explicit "
                f"error responses, and pytest/unittest coverage at {target_lvl.label} level."
            )
        elif lower_skill in {
            "kubernetes",
            "docker",
            "terraform",
            "github actions",
            "grafana",
            "linux",
            "bash",
        } or lower_family in {"devops", "aws"}:
            analogy = (
                f"Relate {skill_name} to {anchor_label} by viewing infrastructure specs as versioned, "
                "pure-state declarations—just like declarative state reconciliation in application code, "
                "except reconciling containers, cloud resources, or CI DAGs."
            )
            shift = (
                f"Replace mutable 'SSH and tweak locally' habits from {anchor_label} dev setups with "
                "immutable artifacts, idempotent reconciliation plans, least-privilege secrets via "
                f"env/headers, and readiness probes in {skill_name}."
            )
            micro_task = (
                f"Author a minimal {skill_name} manifest/workflow with health verification, zero "
                f"hardcoded secrets, and a repeatable dry-run check ({target_lvl.label})."
            )
        elif lower_skill in {"postgresql", "sql", "mysql", "sqlite", "mssql", "oracle"} or lower_family == "sql":
            analogy = (
                f"Bridge from {anchor_label} collection pipelines to {skill_name}: instead of imperative "
                "nested loops in application memory, express joins, filters, and aggregations declaratively "
                "so the query planner optimizes index scans."
            )
            shift = (
                f"Shift from ORM/in-memory assumptions in {anchor_label} toward set-based relational "
                f"thinking, composite index selectivity, parameterized queries, and MVCC transaction "
                f"isolation in {skill_name}."
            )
            micro_task = (
                f"Write a parameterized {skill_name} migration + query pair, inspect its EXPLAIN plan "
                f"on realistic rows, and verify rollback safety ({target_lvl.label})."
            )
        elif lower_skill in {"redis", "mongodb"} or lower_family == "nosql":
            analogy = (
                f"Connect {skill_name} to {anchor_label} data structures: think of {skill_name} as a "
                "network-shared, latency-optimized data layout shaped directly around your read/write "
                "access patterns rather than normalized third-normal-form joins."
            )
            shift = (
                f"Shift from ad-hoc in-process maps in {anchor_label} toward explicit TTL/eviction "
                f"policies, atomic key operations, and cache-aside consistency guarantees in {skill_name}."
            )
            micro_task = (
                f"Implement a cache-aside or document repository in {skill_name} with explicit TTL "
                f"handling, key namespacing, and stampede/fallback protection ({target_lvl.label})."
            )
        elif lower_skill in {
            "typescript",
            "react.js",
            "next.js",
            "node.js",
            "vue.js",
            "angular",
            "express.js",
            "nest.js",
            "html",
        } or lower_family in {"javascript", "css"}:
            analogy = (
                f"Anchor {skill_name} in {anchor_label}: discriminated union types, component props, and "
                "server/client module boundaries serve as your compile-time API contracts across UI and async I/O."
            )
            shift = (
                f"Move from {anchor_label} execution models to {skill_name} structural typing, "
                "single-threaded event-loop non-blocking I/O, and unidirectional state derivation."
            )
            micro_task = (
                f"Build a small {skill_name} slice with strict type narrowing, explicit loading/error "
                f"states, and deterministic unit verification ({target_lvl.label})."
            )
        elif lower_skill in {"java", "spring boot", "c#", ".net", ".net core"} or lower_family in {"java", ".net"}:
            analogy = (
                f"Translate {skill_name} patterns from {anchor_label}: constructor-injected services, "
                "typed middleware filters, and repository interfaces isolate domain rules cleanly from "
                "transport and ORM concerns."
            )
            shift = (
                f"Shift from {anchor_label} conventions to {skill_name} managed DI lifecycles (scoped vs "
                "singleton), structured configuration binding, and strongly typed thread/async cancellation."
            )
            micro_task = (
                f"Create a {skill_name} service endpoint with constructor DI, validation error mapping, "
                f"and an isolated integration test ({target_lvl.label})."
            )
        elif lower_skill in {"playwright", "automation testing", "postman", "cypress", "selenium"} or lower_family == "qa":
            analogy = (
                f"Connect {skill_name} to {anchor_label} engineering: treat end-to-end and API specs like "
                "executable production contracts with isolated fixtures, zero shared mutable state, and "
                "deterministic assertions."
            )
            shift = (
                f"Abandon brittle fixed sleep() calls and CSS-path coupling from ad-hoc testing in "
                f"{anchor_label} in favor of {skill_name} user-facing locators, auto-waiting assertions, "
                "and isolated per-test contexts."
            )
            micro_task = (
                f"Author a {skill_name} test covering both happy-path workflow completion and degraded "
                f"upstream error recovery without arbitrary sleeps ({target_lvl.label})."
            )
        elif lower_skill in {"rest api", "api", "graphql", "microservices", "jwt", "rabbitmq"}:
            analogy = (
                f"Map {skill_name} onto {anchor_label} module boundaries: treat network hops as explicit, "
                "versioned contracts where idempotency keys, status semantics, and bounded timeouts "
                "replace in-process function calls."
            )
            shift = (
                f"Shift from assuming synchronous in-memory reliability in {anchor_label} toward "
                f"partial-failure design in {skill_name}: validate auth/payloads at the edge, enforce "
                "timeouts, and make retries idempotent."
            )
            micro_task = (
                f"Design and test a {skill_name} boundary contract verifying valid requests, malformed "
                f"input rejection, and retry/idempotency safety ({target_lvl.label})."
            )
        else:
            prereq_clause = f"within the {family} ecosystem"
            if parent_name:
                prereq_clause = f"building directly on {parent_name} within the {family} family"
            analogy = (
                f"Anchor {skill_name} ({prereq_clause}) against your practical fluency in {anchor_label}: "
                f"map familiar modularity, state validation, and automated verification habits onto "
                f"{skill_name} conventions."
            )
            shift = (
                f"Translate day-to-day instincts from {anchor_label} into idiomatic {skill_name} workflows "
                f"while advancing from {step.from_level.label} to {target_lvl.label} proficiency."
            )
            micro_task = (
                f"Build a focused 30-minute {skill_name} spike comparing its core abstraction directly "
                f"with {anchor_label} and verifying failure handling."
            )

        return BridgeGuide(
            from_skills=anchors,
            analogy=analogy,
            mental_model_shift=shift,
            micro_task=micro_task,
            source="fallback",
        )

    def _deterministic_quiz(self, step: PathStep) -> VerificationQuiz:
        skill_name = resolve_step_skill_name(self._graph, step)
        target_lvl = clamp_target_level(int(step.target_level))

        family = skill_name
        parent_name = ""
        if self._graph is not None:
            rf = self._graph.root_family(step.skill_id)
            if rf:
                family = rf
            ancs = self._graph.ancestors(step.skill_id)
            if ancs:
                parent_name = ancs[-1].name

        questions = _curated_or_dynamic_questions(skill_name, family, parent_name, target_lvl)
        return VerificationQuiz(
            skill_id=step.skill_id,
            skill_name=skill_name,
            target_level=target_lvl,
            questions=questions,
            source="fallback",
        )


def _dedupe_strings(items: list[str]) -> list[str]:
    seen: set[str] = set()
    out: list[str] = []
    for item in items:
        trimmed = item.strip()
        if not trimmed:
            continue
        key = trimmed.lower()
        if key in seen:
            continue
        seen.add(key)
        out.append(trimmed)
    return out


def _detect_source_flavor(anchors: list[str], home_stack: str) -> str:
    joined = (" ".join(anchors) + " " + home_stack).lower()
    if any(k in joined for k in ("python", "django", "fastapi")):
        return "python"
    if any(k in joined for k in ("typescript", "javascript", "node", "react")):
        return "ts"
    if any(k in joined for k in ("java", "spring")):
        return "java"
    if any(k in joined for k in ("c#", ".net")):
        return "dotnet"
    return "general"


def _source_interface_comparison(flavor: str) -> str:
    match flavor:
        case "python":
            return "like typing.Protocol duck typing checked at compile time"
        case "ts":
            return "like TypeScript structural interfaces without runtime overhead"
        case "java":
            return "without needing explicit 'implements' declarations"
        case "dotnet":
            return "satisfied implicitly without rigid inheritance hierarchies"
        case _:
            return "satisfied implicitly by method signatures"


_CURATED_QUIZ_BANK: dict[str, list[QuizQuestion]] = {
    "golang": [
        QuizQuestion(
            question="When wrapping a downstream I/O error in Go so callers can inspect root sentinel causes with errors.Is / errors.As, which pattern is idiomatic?",
            options=[
                "panic(err) and recover at the HTTP router boundary",
                'return fmt.Errorf("query user profile: %w", err)',
                "return errors.New(err.Error())",
                "log the error globally and return nil",
            ],
            correct_index=1,
            explanation="Using %w with fmt.Errorf adds operational context while preserving the wrapped error chain for errors.Is and errors.As.",
        ),
        QuizQuestion(
            question="Why should Go functions performing outbound HTTP or database I/O accept context.Context as their first parameter?",
            options=[
                "To store database credentials and API keys inside context values",
                "To propagate cancellation signals and deadlines across request and goroutine boundaries",
                "Because the Go compiler forbids net/http calls without a non-nil context value map",
                "To enable automatic garbage collection of HTTP response bodies without closing them",
            ],
            correct_index=1,
            explanation="context.Context carries request-scoped deadlines and cancellation signals so downstream I/O aborts promptly when a timeout or client disconnect occurs.",
        ),
    ],
    "docker": [
        QuizQuestion(
            question="What is the primary security and size advantage of a multi-stage Dockerfile for a compiled or bundled service?",
            options=[
                "It automatically encrypts environment variables baked into image layers",
                "It excludes build toolchains, compilers, and intermediate caches from the final runtime image",
                "It eliminates the need for EXPOSE or healthchecks in orchestration",
                "It allows containers to share the host kernel's root filesystem directly",
            ],
            correct_index=1,
            explanation="Multi-stage builds copy only the final binary/artifacts into a minimal runtime base, shrinking attack surface and image size.",
        ),
        QuizQuestion(
            question="Why should API keys and database passwords NEVER be placed in Dockerfile ENV or ARG instructions?",
            options=[
                "Docker refuses to build images when ENV contains uppercase characters",
                "ENV and ARG values are baked into image layer metadata and visible via docker history",
                "ENV variables cannot be read by non-root processes inside containers",
                "ARG disables layer caching for all subsequent RUN steps",
            ],
            correct_index=1,
            explanation="Image layers are inspectable and cacheable; secrets must be injected at runtime via environment/secret mounts.",
        ),
    ],
    "kubernetes": [
        QuizQuestion(
            question="How do Kubernetes readiness probes differ from liveness probes during a Pod's lifecycle?",
            options=[
                "Readiness failures remove the Pod from Service endpoints; liveness failures trigger a container restart",
                "Liveness failures scale the Deployment replicas to zero",
                "Readiness probes only run once during cluster creation",
                "Both probes always terminate and delete the Pod immediately",
            ],
            correct_index=0,
            explanation="Readiness controls traffic routing via Service endpoints, while liveness detects wedged processes needing a restart.",
        ),
        QuizQuestion(
            question="Why should Kubernetes workloads define both CPU/memory requests and limits?",
            options=[
                "So the scheduler places Pods on nodes with guaranteed capacity and prevents noisy-neighbor OOM cascades",
                "Because Kubernetes encrypts Pod traffic only when limits are set",
                "To bypass RBAC authorization checks in the kube-apiserver",
                "So ConfigMaps automatically reload without Pod restarts",
            ],
            correct_index=0,
            explanation="Requests guide kube-scheduler placement; limits bound node resource consumption.",
        ),
    ],
    "postgresql": [
        QuizQuestion(
            question="Why should application queries use parameterized placeholders ($1, $2) instead of string concatenation?",
            options=[
                "It prevents SQL injection and lets PostgreSQL reuse query plans cleanly",
                "It automatically creates B-tree indexes on every WHERE column",
                "It disables MVCC row locking for faster writes",
                "It converts JSONB columns into normalized tables",
            ],
            correct_index=0,
            explanation="Parameterized queries separate SQL syntax from untrusted data values, eliminating SQL injection.",
        ),
        QuizQuestion(
            question="When querying a multi-column filter WHERE org_id = $1 AND created_at > $2, what does EXPLAIN ANALYZE help you verify?",
            options=[
                "Whether the planner chooses an index scan over a full sequential scan and how many rows are filtered",
                "How many TLS certificates are stored on the database host",
                "Whether the database client is using HTTP/2",
                "How much browser localStorage the query consumes",
            ],
            correct_index=0,
            explanation="EXPLAIN ANALYZE shows actual execution nodes, row estimates vs actuals, and index usage.",
        ),
    ],
    "rag": [
        QuizQuestion(
            question="What is the primary engineering purpose of grounding an LLM response in retrieved taxonomy/document chunks plus strict JSON schema validation?",
            options=[
                "To prevent hallucinated IDs/claims from entering downstream state and ensure deterministic parsing",
                "To increase model temperature for more creative, unverified identifiers",
                "To bypass network timeouts and rate limits on upstream APIs",
                "To store user API keys inside prompt templates",
            ],
            correct_index=0,
            explanation="Retrieval grounds context while schema + taxonomy validation rejects hallucinated IDs before they corrupt application state.",
        ),
        QuizQuestion(
            question="How should an application handle upstream LLM 429/503 responses or malformed JSON in production?",
            options=[
                "Bound retries with backoff, trip a circuit breaker on repeated failures, and serve a deterministic fallback",
                "Retry infinitely in a tight loop without backoff",
                "Return HTTP 500 stack traces containing the raw API key to the browser",
                "Disable input validation when the LLM is slow",
            ],
            correct_index=0,
            explanation="Bounded retries, circuit breaking, and deterministic fallback keep user workflows reliable during AI outages.",
        ),
    ],
    "playwright": [
        QuizQuestion(
            question="Why should Playwright tests prefer user-facing locators (getByRole, getByLabel) and web-first assertions over fixed waitForTimeout() calls?",
            options=[
                "Web-first assertions auto-wait deterministically for UI state without flaky arbitrary sleeps or brittle CSS coupling",
                "waitForTimeout() disables Chromium's JavaScript engine",
                "getByRole automatically mocks all backend SQL queries",
                "CSS selectors cannot match buttons in headless mode",
            ],
            correct_index=0,
            explanation="Role/label locators reflect accessibility contracts and Playwright's auto-waiting eliminates race-condition sleeps.",
        ),
        QuizQuestion(
            question="What ensures multiple Playwright tests in a suite remain independent and repeatable?",
            options=[
                "Isolating browser contexts/storage and seeding or resetting deterministic test state per scenario",
                "Sharing one logged-in global tab and mutating the same record across all tests",
                "Ignoring console errors and HTTP 500 responses",
                "Running tests only in a specific alphabetical order",
            ],
            correct_index=0,
            explanation="Isolated browser contexts and clean state setup prevent cross-test pollution.",
        ),
    ],
    "git": [
        QuizQuestion(
            question="Why is rewriting published commit history (git rebase / git push --force) hazardous on shared branches or audited worklogs?",
            options=[
                "It changes commit SHA hashes, breaking collaborators' histories and invalidating commit-hash audit references",
                "Git deletes untracked .gitignore files across all machines",
                "Rebasing disables SHA-1/SHA-256 hashing permanently",
                "Git forbids creating new commits after a merge",
            ],
            correct_index=0,
            explanation="Commit SHAs derive from content and parent ancestry; rewriting history invalidates shared commit links and audit trails.",
        ),
        QuizQuestion(
            question="What should you do immediately if a secret or API key is ever accidentally staged before committing (or noticed locally)?",
            options=[
                "Never commit it (unstage/remove, load via environment variables, add secret files to .gitignore), and rotate any key that ever touched history",
                "Add a second commit deleting the line and keep using the same live key",
                "Rename the variable from API_KEY to TOKEN and push",
                "Base64-encode the secret inside the repository",
            ],
            correct_index=0,
            explanation="Git retains full blob history across commits; secrets must stay strictly in runtime environment variables, and any exposed key must be rotated.",
        ),
    ],
}


def _curated_or_dynamic_questions(
    skill_name: str,
    family: str,
    parent_name: str,
    target_lvl: SkillLevel,
) -> list[QuizQuestion]:
    curated = _CURATED_QUIZ_BANK.get(skill_name.lower())
    if curated is not None:
        return list(curated)

    prereq_context = f"within the {family} technical domain"
    if parent_name and parent_name.lower() != skill_name.lower():
        prereq_context = f"building on foundational {parent_name} concepts in the {family} ecosystem"

    q1 = QuizQuestion(
        question=(
            f"When applying {skill_name} ({prereq_context}) at {target_lvl.label} proficiency, "
            "which engineering practice best preserves maintainability and correctness?"
        ),
        options=[
            f"Validate inputs at clear {skill_name} module boundaries, handle errors explicitly, and cover core behavior with deterministic automated checks",
            f"Hardcode environment credentials and skip boundary validation to reduce {skill_name} boilerplate",
            f"Rely exclusively on manual ad-hoc clicks without reproducible {skill_name} verification",
            f"Couple {skill_name} internals directly to unrelated global mutable state across layers",
        ],
        correct_index=0,
        explanation=(
            f"Clean boundary validation, explicit failure handling, and deterministic verification are "
            f"essential for reliable {skill_name} work ({prereq_context})."
        ),
    )

    if parent_name and parent_name.lower() != skill_name.lower():
        q2 = QuizQuestion(
            question=f"Why does StackBridge sequence {parent_name} before {skill_name} in a cross-stack learning roadmap?",
            options=[
                f"Because {parent_name} establishes the foundational mental model, vocabulary, and failure modes that {skill_name} abstractions build upon",
                f"Only because {parent_name} has an alphabetically shorter name than {skill_name}",
                f"Because {skill_name} cannot run unless {parent_name} is uninstalled first",
                "Prerequisite ordering has no impact on debugging unfamiliar abstractions",
            ],
            correct_index=0,
            explanation=(
                f"In skills.json, {parent_name} is an ancestor prerequisite of {skill_name}; mastering core "
                f"{parent_name} fundamentals prevents black-box confusion when debugging {skill_name}."
            ),
        )
    else:
        q2 = QuizQuestion(
            question=(
                f"When integrating a {skill_name} workflow into a production team deliverable at "
                f"{target_lvl.label} level, how should failure and edge cases be verified?"
            ),
            options=[
                "Test both the happy-path contract and degraded/invalid input paths so failures surface actionable diagnostics without crashing",
                "Test only a single hardcoded happy-path input and silence all error returns",
                "Disable timeouts and validation rules in staging and production",
                "Commit debug secrets and local machine paths into shared configuration",
            ],
            correct_index=0,
            explanation=(
                f"Verifying both nominal and degraded paths ensures {skill_name} integrations remain "
                "resilient under real-world edge cases."
            ),
        )

    return [q1, q2]
