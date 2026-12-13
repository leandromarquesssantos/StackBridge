"""Pure gap analysis and topological learning-path planning algorithms."""

from __future__ import annotations

from dataclasses import dataclass
from datetime import UTC, datetime

from stackbridge.domain import (
    BridgeGuide,
    GapItem,
    GapKind,
    GapReport,
    GapSource,
    OverrideAction,
    PathDiff,
    PathStep,
    SkillLevel,
    SkillNode,
    SkillProfile,
    StepStatus,
    parse_level,
)
from stackbridge.taxonomy.graph import SkillGraph


@dataclass(slots=True)
class _EffectiveTarget:
    level: SkillLevel
    source: GapSource


@dataclass(slots=True)
class _StepCandidate:
    id: int
    name: str
    from_level: SkillLevel
    target_level: SkillLevel
    kind: GapKind
    source: GapSource
    completed: bool
    has_prev: bool
    prev: PathStep | None


def _clamp_required_level(lvl: SkillLevel) -> SkillLevel:
    clamped = parse_level(int(lvl))
    if clamped < SkillLevel.BEGINNER:
        return SkillLevel.BEGINNER
    return clamped


def _gap_kind_priority(kind: GapKind) -> int:
    match kind:
        case GapKind.MISSING:
            return 0
        case GapKind.LEVEL_UP:
            return 1
        case GapKind.MASTERED:
            return 2
        case _:
            return 3


def analyze_gaps(graph: SkillGraph | None, profile: SkillProfile) -> GapReport:
    """Compute Missing, LevelUp, and Mastered skill requirements for a profile."""
    report = GapReport()
    if graph is None:
        return report

    excluded_ids: set[int] = set()
    for skill_id, ov in profile.overrides.items():
        if ov.action != OverrideAction.EXCLUDE:
            continue
        target_id = ov.skill_id if ov.skill_id != 0 else skill_id
        node = graph.get(target_id)
        if node is not None and node.id not in excluded_ids:
            excluded_ids.add(node.id)
            report.excluded.append(node)

    report.excluded.sort(key=lambda n: (n.name.lower(), n.id))

    effective: dict[int, _EffectiveTarget] = {}

    # 1. Direct goal targets.
    for target in profile.goal.targets:
        if graph.get(target.skill_id) is None or target.skill_id in excluded_ids:
            continue
        lvl = _clamp_required_level(target.target_level)
        if target.skill_id in effective:
            if lvl > effective[target.skill_id].level:
                effective[target.skill_id].level = lvl
            continue
        effective[target.skill_id] = _EffectiveTarget(level=lvl, source=GapSource.GOAL)

    # 2. Manual OverrideInclude additions or target-level raises.
    for skill_id, ov in profile.overrides.items():
        if ov.action != OverrideAction.INCLUDE:
            continue
        target_id = ov.skill_id if ov.skill_id != 0 else skill_id
        if graph.get(target_id) is None or target_id in excluded_ids:
            continue
        lvl = _clamp_required_level(ov.target_level)
        if target_id in effective:
            if lvl > effective[target_id].level:
                effective[target_id].level = lvl
            continue
        effective[target_id] = _EffectiveTarget(level=lvl, source=GapSource.MANUAL_ADD)

    # 3. Ancestor prerequisite injection: required level is max(BEGINNER, target_level - 1).
    direct_snapshot = [(sid, entry.level) for sid, entry in effective.items()]
    for active_id, active_level in direct_snapshot:
        req_level = parse_level(int(active_level) - 1)
        if req_level < SkillLevel.BEGINNER:
            req_level = SkillLevel.BEGINNER
        for anc in graph.ancestors(active_id):
            if anc.id in excluded_ids:
                continue
            if anc.id in effective:
                if req_level > effective[anc.id].level:
                    effective[anc.id].level = req_level
                continue
            effective[anc.id] = _EffectiveTarget(
                level=req_level,
                source=GapSource.PREREQUISITE,
            )

    # 4. Classify against learner's owned skill levels.
    for skill_id, entry in effective.items():
        node = graph.get(skill_id)
        if node is None:
            continue
        current = SkillLevel.NONE
        if skill_id in profile.skills:
            current = parse_level(int(profile.skills[skill_id].level))

        if current >= entry.level:
            kind = GapKind.MASTERED
            report.mastered_count += 1
        elif current > SkillLevel.NONE:
            kind = GapKind.LEVEL_UP
            report.level_up_count += 1
        else:
            kind = GapKind.MISSING
            report.missing_count += 1

        ancs = graph.ancestors(skill_id)
        chain = [a.name for a in ancs]
        report.items.append(
            GapItem(
                skill_id=node.id,
                skill_name=node.name,
                parent_id=node.parent_id,
                current_level=current,
                target_level=entry.level,
                kind=kind,
                source=entry.source,
                ancestor_chain=chain,
            )
        )

    # 5. Sort deterministically by depth ascending, GapKind severity priority, then Name.
    report.items.sort(
        key=lambda item: (
            graph.depth(item.skill_id),
            _gap_kind_priority(item.kind),
            item.skill_name.lower(),
            item.skill_id,
        )
    )
    return report


def build_path(
    graph: SkillGraph | None,
    profile: SkillProfile,
    report: GapReport,
    prev_steps: list[PathStep] | None = None,
    change_reason: str = "",
) -> tuple[list[PathStep], PathDiff]:
    """Build a topologically ordered learning roadmap and explanatory PathDiff."""
    prior = prev_steps or []
    if graph is None:
        return [], PathDiff(
            reason=change_reason,
            summary="Taxonomy graph unavailable.",
            created_at=datetime.now(UTC),
        )

    prev_by_id = {st.skill_id: st for st in prior}
    excluded_set = {ex.id for ex in report.excluded}

    candidates: dict[int, _StepCandidate] = {}
    for item in report.items:
        if graph.get(item.skill_id) is None:
            continue
        prev = prev_by_id.get(item.skill_id)
        has_prev = prev is not None
        was_completed = (
            prev is not None
            and prev.status == StepStatus.COMPLETED
            and (item.kind == GapKind.MASTERED or prev.target_level >= item.target_level)
        )

        # Baseline mastered skills (not completed as part of the path) do not need steps.
        if item.kind == GapKind.MASTERED and not was_completed:
            continue

        from_lvl = item.current_level
        target_lvl = item.target_level
        if was_completed and prev is not None:
            from_lvl = prev.from_level
            if prev.target_level > target_lvl:
                target_lvl = prev.target_level

        candidates[item.skill_id] = _StepCandidate(
            id=item.skill_id,
            name=item.skill_name,
            from_level=from_lvl,
            target_level=target_lvl,
            kind=item.kind,
            source=item.source,
            completed=was_completed,
            has_prev=has_prev,
            prev=prev,
        )

    # Preserve previously completed steps even if downstream goal targets shifted,
    # unless the learner explicitly excluded that skill.
    for prev in prior:
        if prev.status != StepStatus.COMPLETED or prev.skill_id in excluded_set:
            continue
        if prev.skill_id in candidates:
            continue
        node = graph.get(prev.skill_id)
        if node is None:
            continue
        user_lvl = SkillLevel.NONE
        if prev.skill_id in profile.skills:
            user_lvl = parse_level(int(profile.skills[prev.skill_id].level))
        if user_lvl >= prev.target_level and prev.target_level > SkillLevel.NONE:
            src = prev.source or GapSource.GOAL
            candidates[prev.skill_id] = _StepCandidate(
                id=node.id,
                name=node.name,
                from_level=prev.from_level,
                target_level=prev.target_level,
                kind=GapKind.MASTERED,
                source=src,
                completed=True,
                has_prev=True,
                prev=prev,
            )

    # Build DAG edges among active path candidates: every ancestor A in candidates precedes B.
    prereq_ids: dict[int, list[int]] = {}
    prereq_names: dict[int, list[str]] = {}
    dependents: dict[int, list[int]] = {}
    in_degree: dict[int, int] = {}

    for sid in candidates:
        prereq_ids[sid] = []
        prereq_names[sid] = []
        in_degree.setdefault(sid, 0)
        for anc in graph.ancestors(sid):
            if anc.id in candidates:
                prereq_ids[sid].append(anc.id)
                prereq_names[sid].append(anc.name)
                dependents.setdefault(anc.id, []).append(sid)
                in_degree[sid] += 1

    # Deterministic Kahn topological sort.
    ready = [sid for sid in candidates if in_degree[sid] == 0]

    def ready_sort_key(sid: int) -> tuple[int, int, int, int, str, int]:
        cand = candidates[sid]
        return (
            0 if cand.completed else 1,
            graph.depth(sid),
            _gap_kind_priority(cand.kind),
            0 if dependents.get(sid) else 1,
            cand.name.lower(),
            sid,
        )

    ordered_ids: list[int] = []
    while ready:
        ready.sort(key=ready_sort_key)
        pick = ready.pop(0)
        ordered_ids.append(pick)
        for dep in dependents.get(pick, ()):
            in_degree[dep] -= 1
            if in_degree[dep] == 0:
                ready.append(dep)

    completed_set = {sid for sid, cand in candidates.items() if cand.completed}
    top_skills = _top_owned_skill_names(graph, profile, 2)
    steps: list[PathStep] = []
    assigned_up_next = False

    for idx, sid in enumerate(ordered_ids):
        cand = candidates[sid]
        node = graph.get(sid)
        assert node is not None

        completed_at: datetime | None = None
        if cand.completed:
            status = StepStatus.COMPLETED
            if cand.prev is not None:
                completed_at = cand.prev.completed_at
        else:
            prereqs_done = all(pid in completed_set for pid in prereq_ids[sid])
            if not assigned_up_next and prereqs_done:
                status = StepStatus.UP_NEXT
                assigned_up_next = True
            else:
                status = StepStatus.PENDING

        depth = graph.depth(sid)
        phase = _assign_phase(depth, cand.target_level, cand.source, bool(dependents.get(sid)))
        hours = _estimate_hours(cand.from_level, cand.target_level, depth)

        milestone = _default_milestone_task(graph, node, cand.target_level)
        if cand.completed and cand.prev is not None and cand.prev.milestone_task:
            milestone = cand.prev.milestone_task

        bridge = _default_bridge_guide(
            graph, profile, node, cand.from_level, cand.target_level, top_skills
        )
        if (
            cand.has_prev
            and cand.prev is not None
            and cand.prev.bridge.analogy
            and (cand.prev.bridge.source == "gemini" or cand.completed)
        ):
            bridge = cand.prev.bridge

        steps.append(
            PathStep(
                order_index=idx + 1,
                skill_id=sid,
                skill_name=cand.name,
                phase=phase,
                from_level=cand.from_level,
                target_level=cand.target_level,
                status=status,
                source=cand.source,
                prerequisite_ids=prereq_ids[sid],
                prerequisite_names=prereq_names[sid],
                estimated_hours=hours,
                milestone_task=milestone,
                bridge=bridge,
                completed_at=completed_at,
            )
        )

    diff = _compute_path_diff(prior, steps, change_reason)
    return steps, diff


def _assign_phase(
    depth: int, target_level: SkillLevel, source: GapSource, has_dependents: bool
) -> str:
    if source == GapSource.PREREQUISITE or (
        depth == 0 and (target_level <= SkillLevel.BEGINNER or has_dependents)
    ):
        return "Phase 1: Foundations"
    if depth >= 2 or target_level >= SkillLevel.ADVANCED:
        return "Phase 3: Applied Architecture"
    return "Phase 2: Core Stack"


def _estimate_hours(from_level: SkillLevel, target_level: SkillLevel, depth: int) -> int:
    delta = max(int(target_level) - int(from_level), 1)
    hours = delta * 3 + int(target_level) + depth - 1
    return max(3, min(hours, 12))


def _top_owned_skill_names(
    graph: SkillGraph, profile: SkillProfile, limit: int
) -> list[str]:
    if not profile.skills or limit <= 0:
        return []

    owned: list[tuple[int, str, SkillLevel, float]] = []
    for sid, us in profile.skills.items():
        lvl = parse_level(int(us.level))
        if lvl <= SkillLevel.NONE:
            continue
        name = us.skill_name.strip()
        if not name:
            node = graph.get(sid) or graph.get(us.skill_id)
            if node is not None:
                name = node.name
        if not name:
            continue
        skill_id = us.skill_id if us.skill_id != 0 else sid
        owned.append((skill_id, name, lvl, us.years))

    owned.sort(key=lambda item: (-int(item[2]), -item[3], item[1].lower(), item[0]))
    return [item[1] for item in owned[:limit]]


def _default_milestone_task(
    graph: SkillGraph, node: SkillNode, target_level: SkillLevel
) -> str:
    family = graph.root_family(node.id).lower()
    lower_name = node.name.lower()
    lvl_label = target_level.label

    if lower_name == "golang":
        return (
            f"Build and test a concurrent Go HTTP service module at {lvl_label} "
            "proficiency using context cancellation, explicit error wrapping, and table-driven tests."
        )
    if family == "sql":
        return (
            f"Design parameterized {node.name} queries, schema migrations, and index plans "
            f"verified against transactional integration cases ({lvl_label})."
        )
    if lower_name == "docker" or family == "devops":
        return (
            f"Author a reproducible {node.name} configuration with health checks, "
            f"least-privilege defaults, and automated validation ({lvl_label})."
        )
    if family in ("javascript", "css") or lower_name == "html":
        return (
            f"Implement a typed, responsive {node.name} feature slice with clean state "
            f"boundaries and deterministic component tests ({lvl_label})."
        )
    if family in ("python", "ai") or lower_name in ("rag", "prompt engineering"):
        return (
            f"Build an evaluated {node.name} pipeline with structured schemas, "
            f"timeout/fallback guards, and reproducible fixtures ({lvl_label})."
        )
    if family == "qa":
        return (
            f"Create a deterministic {node.name} verification suite covering happy-path "
            f"contracts and failure assertions in CI ({lvl_label})."
        )
    if target_level == SkillLevel.BEGINNER:
        return (
            f"Build a focused starter exercise demonstrating core {node.name} syntax, "
            "workflow conventions, and local verification."
        )
    if target_level == SkillLevel.ADVANCED:
        return (
            f"Architect a production-grade {node.name} workflow handling failure modes, "
            "observability, and performance trade-offs."
        )
    return (
        f"Implement and test an integration-ready {node.name} component with explicit "
        "error handling and automated checks."
    )


def _default_bridge_guide(
    graph: SkillGraph,
    profile: SkillProfile,
    node: SkillNode,
    from_level: SkillLevel,
    target_level: SkillLevel,
    top_skills: list[str],
) -> BridgeGuide:
    anchors = [s for s in top_skills if s.lower() != node.name.lower()]
    if not anchors and top_skills:
        anchors = [top_skills[0]]

    anchor_text = profile.home_stack.strip()
    if len(anchors) == 2:
        anchor_text = f"{anchors[0]} and {anchors[1]}"
    elif len(anchors) == 1:
        anchor_text = anchors[0]
    elif not anchor_text:
        anchor_text = "your core engineering background"

    family = graph.root_family(node.id)
    family_lower = family.lower()

    if family_lower == "golang":
        shift = (
            f"Shift from exception hierarchies or dynamic dispatch in {anchor_text} "
            f"toward small interfaces, value semantics, and explicit (result, error) "
            f"control flow in {node.name}."
        )
    elif family_lower == "javascript":
        shift = (
            f"Shift from {anchor_text} runtime assumptions toward {node.name} "
            "event-loop async boundaries, structural typing, and declarative module composition."
        )
    elif family_lower in ("devops", "docker", "aws"):
        shift = (
            f"Shift from imperative local setup in {anchor_text} toward declarative, "
            f"idempotent {node.name} state definitions and observable failure recovery."
        )
    elif family_lower == "sql":
        shift = (
            f"Shift from in-memory collection filtering in {anchor_text} toward set-based "
            f"relational plans, indexing selectivity, and ACID isolation in {node.name}."
        )
    elif family_lower in ("ai", "python", "rag"):
        shift = (
            f"Shift from purely deterministic RPC calls in {anchor_text} toward "
            f"schema-validated {node.name} prompts, retrieval grounding, and graceful fallback contracts."
        )
    else:
        shift = (
            f"Translate architectural instincts from {anchor_text} into idiomatic "
            f"{node.name} conventions while moving from {from_level.label} to {target_level.label} mastery."
        )

    analogy = (
        f"Anchor {node.name} ({family} family) against your strengths in {anchor_text}: "
        f"map familiar request lifecycle, testing, and modularity patterns onto {node.name} idioms."
    )
    micro_task = (
        f"Spend 25 minutes implementing one small {node.name} concept side-by-side with how "
        f"you would express it in {anchor_text}, then verify edge-case behavior."
    )

    return BridgeGuide(
        from_skills=anchors,
        analogy=analogy,
        mental_model_shift=shift,
        micro_task=micro_task,
        source="fallback",
    )


def _compute_path_diff(
    prev_steps: list[PathStep], new_steps: list[PathStep], reason: str
) -> PathDiff:
    diff = PathDiff(
        reason=reason,
        created_at=datetime.now(UTC),
    )

    for st in new_steps:
        if st.status == StepStatus.UP_NEXT:
            diff.new_next = st.skill_name
            break

    if not prev_steps:
        diff.has_changes = False
        if not new_steps:
            diff.summary = (
                "All target skills are already mastered — no additional learning steps required."
            )
        elif diff.new_next:
            diff.summary = (
                f"Generated initial learning path with {len(new_steps)} steps; "
                f"next up is {diff.new_next}."
            )
        else:
            diff.summary = f"Generated learning path with {len(new_steps)} steps."
        return diff

    prev_by_id: dict[int, PathStep] = {}
    for st in prev_steps:
        prev_by_id[st.skill_id] = st
        if st.status == StepStatus.UP_NEXT and not diff.previous_next:
            diff.previous_next = st.skill_name

    new_by_id: dict[int, PathStep] = {}
    added_steps: list[PathStep] = []
    for st in new_steps:
        new_by_id[st.skill_id] = st
        prev = prev_by_id.get(st.skill_id)
        if prev is not None:
            if st.status == StepStatus.COMPLETED and prev.status == StepStatus.COMPLETED:
                diff.preserved_completed.append(st.skill_name)
        else:
            diff.added_skills.append(st.skill_name)
            added_steps.append(st)

    for prev in prev_steps:
        if prev.skill_id not in new_by_id:
            diff.removed_skills.append(prev.skill_name)

    has_changes = (
        bool(diff.added_skills)
        or bool(diff.removed_skills)
        or diff.previous_next != diff.new_next
        or len(prev_steps) != len(new_steps)
    )

    if not has_changes:
        for prev_st, new_st in zip(prev_steps, new_steps, strict=True):
            if (
                prev_st.skill_id != new_st.skill_id
                or prev_st.status != new_st.status
                or prev_st.target_level != new_st.target_level
            ):
                has_changes = True
                break

    diff.has_changes = has_changes
    if not has_changes:
        diff.summary = "Learning path unchanged."
        return diff

    clauses: list[str] = []
    preserved_count = len(diff.preserved_completed)
    if preserved_count == 1:
        clauses.append(f"Preserved 1 completed step ({diff.preserved_completed[0]})")
    elif preserved_count > 1:
        clauses.append(f"Preserved {preserved_count} completed steps")

    if added_steps:
        prereq_clause = _describe_inserted_prerequisite(added_steps, new_steps)
        if prereq_clause:
            clauses.append(prereq_clause)
        else:
            clauses.append(f"added {', '.join(diff.added_skills)}")

    if diff.removed_skills:
        clauses.append(f"removed {', '.join(diff.removed_skills)}")

    if diff.new_next:
        if diff.previous_next and diff.previous_next != diff.new_next:
            clauses.append(f"next up is now {diff.new_next} (was {diff.previous_next})")
        else:
            clauses.append(f"next up is now {diff.new_next}")
    elif new_steps:
        clauses.append("all learning path steps are now completed")

    summary = "; ".join(clauses)
    if summary:
        diff.summary = summary[0].upper() + summary[1:] + "."
    else:
        diff.summary = "Recalculated learning path order and progress."
    return diff


def _describe_inserted_prerequisite(
    added_steps: list[PathStep], new_steps: list[PathStep]
) -> str:
    if len(added_steps) == 1 and added_steps[0].source == GapSource.PREREQUISITE:
        prereq = added_steps[0]
        for st in new_steps:
            if prereq.skill_id in st.prerequisite_ids:
                return f"inserted prerequisite {prereq.skill_name} before {st.skill_name}"

    if len(added_steps) == 2:
        first, second = added_steps[0], added_steps[1]
        if first.source == GapSource.PREREQUISITE and first.skill_id in second.prerequisite_ids:
            return f"inserted prerequisite {first.skill_name} before {second.skill_name}"

    return ""
