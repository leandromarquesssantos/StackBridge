"""100% parity and unit tests for domain, taxonomy, SVG layout, and planner."""

from __future__ import annotations

import json
from datetime import UTC, datetime
from pathlib import Path

import pytest

from stackbridge.domain import (
    GoalMode,
    GoalOverride,
    GoalSpec,
    InvalidInputError,
    OverrideAction,
    PathDiff,
    PathStep,
    SkillLevel,
    SkillProfile,
    StepStatus,
    TargetSkill,
    UserSkill,
    parse_level,
)
from stackbridge.planner import analyze_gaps, build_path
from stackbridge.taxonomy import (
    SkillGraph,
    build_svg,
    get_preset,
    home_stack_defaults,
    presets,
)

ROOT_DIR = Path(__file__).resolve().parents[1]
PARITY_PATH = ROOT_DIR / "tests" / "fixtures" / "parity.json"
SKILLS_PATH = ROOT_DIR / "skills.json"


@pytest.fixture(scope="module")
def graph() -> SkillGraph:
    return SkillGraph.load_from_file(SKILLS_PATH)


@pytest.fixture(scope="module")
def parity_data() -> dict:
    return json.loads(PARITY_PATH.read_text(encoding="utf-8"))


def _profile_from_parity_input(graph: SkillGraph, raw_input: dict) -> SkillProfile:
    skills: dict[int, UserSkill] = {}
    for entry in raw_input.get("skills") or []:
        sid = entry["skill_id"]
        node = graph.get(sid)
        skills[sid] = UserSkill(
            skill_id=sid,
            skill_name=node.name if node else "",
            level=parse_level(entry["level"]),
            years=float(entry.get("years", 0)),
        )

    targets = [
        TargetSkill(skill_id=t["skill_id"], target_level=parse_level(t["target_level"]))
        for t in (raw_input.get("targets") or [])
    ]

    overrides: dict[int, GoalOverride] = {}
    for ov in raw_input.get("overrides") or []:
        sid = ov["skill_id"]
        overrides[sid] = GoalOverride(
            skill_id=sid,
            action=OverrideAction(ov["action"]),
            target_level=parse_level(ov.get("target_level", 0)),
        )

    return SkillProfile(
        id=raw_input["profile_id"],
        skills=skills,
        goal=GoalSpec(mode=GoalMode.PRESET, targets=targets),
        overrides=overrides,
    )


def _assert_case_matches(
    graph: SkillGraph,
    profile: SkillProfile,
    expected: dict,
    prev_steps: list[PathStep] | None = None,
    change_reason: str = "",
    prev_up_next: str = "",
    was_already_completed: bool = True,
) -> list[PathStep]:
    report = analyze_gaps(graph, profile)
    steps, diff = build_path(graph, profile, report, prev_steps=prev_steps, change_reason=change_reason)
    if not was_already_completed:
        if not diff.previous_next and prev_up_next:
            diff.previous_next = prev_up_next
        diff.has_changes = True

    actual_gaps = [
        {
            "skill_id": item.skill_id,
            "kind": str(item.kind),
            "source": str(item.source),
            "current": int(item.current_level),
            "target": int(item.target_level),
            "ancestor_chain": item.ancestor_chain,
        }
        for item in report.items
    ]
    assert actual_gaps == expected["gaps"]

    actual_excluded = [ex.id for ex in report.excluded]
    assert actual_excluded == (expected["excluded"] or [])

    assert [
        report.missing_count,
        report.level_up_count,
        report.mastered_count,
    ] == expected["counts_missing_levelup_mastered"]

    actual_steps = [
        {
            "order_index": st.order_index,
            "skill_id": st.skill_id,
            "phase": st.phase,
            "from_level": int(st.from_level),
            "target_level": int(st.target_level),
            "status": str(st.status),
            "source": str(st.source),
            "prerequisite_ids": st.prerequisite_ids,
            "estimated_hours": st.estimated_hours,
            "milestone_task": st.milestone_task,
            "bridge_from_skills": st.bridge.from_skills,
        }
        for st in steps
    ]
    assert actual_steps == expected["steps"]

    actual_diff = _serialize_diff(diff)
    assert actual_diff == expected["diff"]
    return steps


def _serialize_diff(diff: PathDiff) -> dict:
    return {
        "has_changes": diff.has_changes,
        "preserved_completed": diff.preserved_completed,
        "added_skills": diff.added_skills,
        "removed_skills": diff.removed_skills,
        "previous_next": diff.previous_next,
        "new_next": diff.new_next,
        "summary": diff.summary,
    }


def test_parity_presets(parity_data: dict) -> None:
    expected_presets = parity_data["presets"]
    actual_presets = presets()
    assert len(actual_presets) == len(expected_presets) == 6

    for exp in expected_presets:
        preset = get_preset(exp["id"])
        assert preset is not None
        assert preset.title == exp["title"]
        assert [
            {"skill_id": t.skill_id, "target_level": int(t.target_level)}
            for t in preset.targets
        ] == exp["targets"]


def test_parity_taxonomy_all_nodes(graph: SkillGraph, parity_data: dict) -> None:
    expected_nodes = parity_data["taxonomy"]
    assert len(expected_nodes) == 100
    assert len(graph.all()) == 100

    for exp in expected_nodes:
        sid = exp["skill_id"]
        ancestors = [a.id for a in graph.ancestors(sid)]
        assert ancestors == (exp["ancestors"] or [])
        assert graph.depth(sid) == exp["depth"]
        assert graph.root_family(sid) == exp["root_family"]


def test_parity_free_text_matches(graph: SkillGraph, parity_data: dict) -> None:
    cases = parity_data["free_text_matches"]
    assert len(cases) == 10

    for case in cases:
        targets = graph.match_free_text_goal(case["text"])
        actual = [
            {"skill_id": t.skill_id, "target_level": int(t.target_level)}
            for t in targets
        ]
        assert actual == case["targets"], f"mismatch for text: {case['text']!r}"


def test_parity_initial_cases(graph: SkillGraph, parity_data: dict) -> None:
    cases = parity_data["initial_cases"]
    assert len(cases) == 21

    for case in cases:
        profile = _profile_from_parity_input(graph, case["input"])
        _assert_case_matches(graph, profile, case["expected"])


def test_parity_completion_sequences(graph: SkillGraph, parity_data: dict) -> None:
    sequences = parity_data["completion_sequences"]
    assert len(sequences) == 3

    for seq in sequences:
        profile = _profile_from_parity_input(graph, seq["input"])
        steps = _assert_case_matches(graph, profile, seq["initial"])

        for seq_step in seq["steps"]:
            completed_id = seq_step["completed_skill_id"]
            now = datetime.now(UTC)
            prev_up_next = next(
                (st.skill_name for st in steps if st.status == StepStatus.UP_NEXT),
                "",
            )
            was_already_completed = False
            updated_steps: list[PathStep] = []
            for st in steps:
                if st.skill_id == completed_id:
                    was_already_completed = st.status == StepStatus.COMPLETED
                    node = graph.get(completed_id)
                    existing = profile.skills.get(completed_id)
                    years = existing.years if existing else 0.0
                    profile.skills[completed_id] = UserSkill(
                        skill_id=completed_id,
                        skill_name=node.name if node else st.skill_name,
                        level=st.target_level,
                        years=years,
                    )
                    st.status = StepStatus.COMPLETED
                    st.completed_at = now
                updated_steps.append(st)

            steps = _assert_case_matches(
                graph,
                profile,
                seq_step["expected"],
                prev_steps=updated_steps,
                change_reason=f"Completed {completed_id}",
                prev_up_next=prev_up_next,
                was_already_completed=was_already_completed,
            )


def test_svg_diagram_non_overlap_and_edges(graph: SkillGraph) -> None:
    preset = get_preset("fullstack-nextjs-ts")
    assert preset is not None
    profile = SkillProfile(
        id="svg-test",
        skills={
            7: UserSkill(skill_id=7, skill_name="JavaScript", level=SkillLevel.INTERMEDIATE),
        },
        goal=GoalSpec(mode=GoalMode.PRESET, preset_id=preset.id, targets=preset.targets),
    )
    report = analyze_gaps(graph, profile)
    steps, _ = build_path(graph, profile, report)
    diagram = build_svg(graph, report, steps)

    assert diagram.width >= 420
    assert diagram.height >= 140
    assert len(diagram.nodes) >= len(report.items)
    assert len(diagram.edges) > 0

    for i, a in enumerate(diagram.nodes):
        assert a.x >= 0
        assert a.y >= 0
        assert a.x + a.width <= diagram.width
        assert a.y + a.height <= diagram.height
        for b in diagram.nodes[i + 1 :]:
            no_overlap = (
                a.x + a.width <= b.x
                or b.x + b.width <= a.x
                or a.y + a.height <= b.y
                or b.y + b.height <= a.y
            )
            assert no_overlap, f"SVG nodes overlap: {a.name} and {b.name}"

    node_ids = {n.skill_id for n in diagram.nodes}
    for edge in diagram.edges:
        assert edge.from_id in node_ids
        assert edge.to_id in node_ids
        assert edge.path_d.startswith("M ")
        assert " C " in edge.path_d

    empty_diagram = build_svg(graph, analyze_gaps(graph, SkillProfile(id="empty")), [])
    assert empty_diagram.width == 640
    assert empty_diagram.height == 160
    assert empty_diagram.nodes == []
    assert empty_diagram.edges == []


def test_grouped_by_family_and_home_stack_defaults(graph: SkillGraph) -> None:
    grouped = graph.grouped_by_family()
    assert len(grouped) > 0
    seen_ids: set[int] = set()
    for family, members in grouped:
        assert family
        assert len(members) > 0
        assert members[0].name == family
        for m in members:
            assert m.id not in seen_ids
            seen_ids.add(m.id)
    assert len(seen_ids) == 100

    defaults = home_stack_defaults()
    for stack_name in ("TypeScript (Node.js)", "Python", "PHP", "Java", "C# (.NET)", "Go"):
        assert stack_name in defaults
        for sid, lvl in defaults[stack_name]:
            assert graph.get(sid) is not None
            assert SkillLevel.BEGINNER <= lvl <= SkillLevel.ADVANCED


def test_domain_skill_level_and_graph_validation() -> None:
    assert SkillLevel.NONE.label == "None"
    assert SkillLevel.BEGINNER.label == "Beginner"
    assert SkillLevel.INTERMEDIATE.label == "Intermediate"
    assert SkillLevel.ADVANCED.label == "Advanced"
    assert parse_level(-5) == SkillLevel.NONE
    assert parse_level(2) == SkillLevel.INTERMEDIATE
    assert parse_level(99) == SkillLevel.ADVANCED

    with pytest.raises(InvalidInputError):
        SkillGraph.load_from_bytes("[]")
    with pytest.raises(InvalidInputError):
        SkillGraph.load_from_bytes('[{"id": 1, "name": "A", "parent_id": 2}, {"id": 2, "name": "B", "parent_id": 1}]')
    with pytest.raises(InvalidInputError):
        SkillGraph.load_from_bytes('[{"id": 1, "name": "A", "parent_id": 999}]')
