"""Unit and persistence tests for stackbridge.store."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

from stackbridge.domain import (
    BridgeGuide,
    GapSource,
    GoalMode,
    GoalOverride,
    GoalSpec,
    InvalidInputError,
    NotFoundError,
    OverrideAction,
    PathDiff,
    PathStep,
    SkillLevel,
    SkillProfile,
    StepStatus,
    UserSkill,
)
from stackbridge.planner import analyze_gaps, build_path
from stackbridge.store import DEFAULT_PERSONA_ID, Store
from stackbridge.taxonomy import SkillGraph, get_preset

ROOT_DIR = Path(__file__).resolve().parents[1]
SKILLS_PATH = ROOT_DIR / "skills.json"


@pytest.fixture(scope="module")
def graph() -> SkillGraph:
    return SkillGraph.load_from_file(SKILLS_PATH)


@pytest.mark.parametrize("use_file", [False, True], ids=["memory", "tmp_file"])
def test_open_seeds_three_demo_personas_with_valid_paths(
    graph: SkillGraph, tmp_path: Path, use_file: bool
) -> None:
    dsn = str(tmp_path / "test.db") if use_file else ":memory:"

    with Store.open(dsn, graph) as store:
        profiles = store.list_profiles()
        assert [p.id for p in profiles] == [
            "persona-ts-to-go",
            "persona-py-to-ai",
            "persona-php-to-k8s",
        ]
        assert [p.name for p in profiles] == ["Alex Rivera", "Maya Lin", "Samir Patel"]

        for p in profiles:
            assert len(p.skills) > 0
            assert len(p.goal.targets) > 0
            ws = store.get_workspace(p.id)
            assert ws.profile.id == p.id
            assert len(ws.steps) > 0
            assert [s.order_index for s in ws.steps] == list(range(1, len(ws.steps) + 1))
            assert ws.steps[0].status == StepStatus.UP_NEXT
            assert ws.last_diff is None
            assert ws.history == []

        default_ws = store.get_workspace("")
        assert default_ws.profile.id == DEFAULT_PERSONA_ID

        with pytest.raises(NotFoundError):
            store.get_workspace("does-not-exist")

    if use_file:
        with Store.open(dsn, graph) as reopened:
            assert len(reopened.list_profiles()) == 3


def test_save_workspace_round_trip_and_history_cap(graph: SkillGraph, tmp_path: Path) -> None:
    db_path = tmp_path / "test.db"
    dsn = str(db_path)

    with Store.open(dsn, graph) as store:
        ws = store.get_workspace(DEFAULT_PERSONA_ID)
        profile = ws.profile
        steps = ws.steps

        # Modify skills and overrides.
        go_node = graph.get(52)
        docker_node = graph.find_by_name("Docker")
        assert go_node is not None
        assert docker_node is not None

        profile.skills[go_node.id] = UserSkill(
            skill_id=go_node.id,
            skill_name=go_node.name,
            level=SkillLevel.BEGINNER,
            years=0.5,
        )
        profile.overrides[go_node.id] = GoalOverride(
            skill_id=go_node.id,
            action=OverrideAction.INCLUDE,
            target_level=SkillLevel.ADVANCED,
        )
        profile.overrides[docker_node.id] = GoalOverride(
            skill_id=docker_node.id,
            action=OverrideAction.EXCLUDE,
            target_level=SkillLevel.NONE,
        )

        completed_ts = datetime(2026, 12, 13, 10, 30, 0, tzinfo=UTC)
        steps[0].status = StepStatus.COMPLETED
        steps[0].completed_at = completed_ts
        steps[0].bridge = BridgeGuide(
            from_skills=["TypeScript", "Node.js"],
            analogy="Go interfaces are structural like TypeScript interfaces.",
            mental_model_shift="Explicit error values replace try/catch.",
            micro_task="Write a small HTTP handler returning JSON.",
            source="gemini",
        )

        # Save once with no-op diff (should not record an event).
        store.save_workspace(profile, steps, PathDiff(has_changes=False, summary="ignored"))
        assert store.get_workspace(profile.id).history == []

        # Insert 12 diffs with has_changes=True; expect newest 10 retained in history.
        base_time = datetime(2026, 12, 13, 11, 0, 0, tzinfo=UTC)
        for i in range(12):
            diff = PathDiff(
                has_changes=True,
                reason=f"event-{i}",
                preserved_completed=[steps[0].skill_name],
                added_skills=[f"Skill-{i}"],
                removed_skills=[],
                previous_next="OldNext",
                new_next=f"Next-{i}",
                summary=f"Summary {i}",
                created_at=base_time + timedelta(minutes=i),
            )
            store.save_workspace(profile, steps, diff)

    # Reopen from disk to verify full persistence and clean Windows file handle release.
    with Store.open(dsn, graph) as reopened:
        loaded = reopened.get_workspace(DEFAULT_PERSONA_ID)
        assert loaded.profile.skills[go_node.id].level == SkillLevel.BEGINNER
        assert loaded.profile.overrides[go_node.id].action == OverrideAction.INCLUDE
        assert loaded.profile.overrides[go_node.id].target_level == SkillLevel.ADVANCED
        assert loaded.profile.overrides[docker_node.id].action == OverrideAction.EXCLUDE

        first_step = loaded.steps[0]
        assert first_step.status == StepStatus.COMPLETED
        assert first_step.completed_at == completed_ts
        assert first_step.bridge.from_skills == ["TypeScript", "Node.js"]
        assert first_step.bridge.source == "gemini"
        assert "structural" in first_step.bridge.analogy

        assert len(loaded.history) == 10
        assert [d.reason for d in loaded.history] == [f"event-{i}" for i in range(11, 1, -1)]
        assert loaded.last_diff is not None
        assert loaded.last_diff.reason == "event-11"
        assert loaded.last_diff.added_skills == ["Skill-11"]


def test_create_profile_and_reset_demo_personas_preserves_custom(
    graph: SkillGraph, tmp_path: Path
) -> None:
    dsn = str(tmp_path / "custom.db")
    preset = get_preset("fullstack-nextjs-ts")
    assert preset is not None

    python_node = graph.find_by_name("Python")
    assert python_node is not None

    custom_profile = SkillProfile(
        id="custom-learner-1",
        name="Jordan Blake",
        headline="Backend Python Developer",
        home_stack="Python",
        years_experience=4.0,
        skills={
            python_node.id: UserSkill(
                skill_id=python_node.id,
                skill_name=python_node.name,
                level=SkillLevel.ADVANCED,
                years=4.0,
            )
        },
        goal=GoalSpec(
            mode=GoalMode.PRESET,
            preset_id=preset.id,
            title=preset.title,
            description=preset.description,
            targets=[t for t in preset.targets if graph.get(t.skill_id) is not None],
        ),
        overrides={},
    )
    report = analyze_gaps(graph, custom_profile)
    custom_steps, _ = build_path(graph, custom_profile, report, None, "custom create")

    with Store.open(dsn, graph) as store:
        store.create_profile(custom_profile, custom_steps)
        with pytest.raises(InvalidInputError):
            store.create_profile(custom_profile, custom_steps)

        # Mutate a demo persona with an override and a diff event.
        demo_ws = store.get_workspace(DEFAULT_PERSONA_ID)
        demo_ws.profile.overrides[python_node.id] = GoalOverride(
            skill_id=python_node.id,
            action=OverrideAction.INCLUDE,
            target_level=SkillLevel.INTERMEDIATE,
        )
        store.save_workspace(
            demo_ws.profile,
            demo_ws.steps,
            PathDiff(has_changes=True, reason="demo mutation", summary="mutated"),
        )
        assert len(store.get_workspace(DEFAULT_PERSONA_ID).history) == 1

        # Reset demo personas: demo overrides/history cleared, custom profile untouched.
        default_id = store.reset_demo_personas(graph)
        assert default_id == DEFAULT_PERSONA_ID

        reset_demo = store.get_workspace(DEFAULT_PERSONA_ID)
        assert reset_demo.profile.overrides == {}
        assert reset_demo.history == []
        assert reset_demo.last_diff is None

        custom_ws = store.get_workspace("custom-learner-1")
        assert custom_ws.profile.name == "Jordan Blake"
        assert len(custom_ws.steps) == len(custom_steps)

        all_ids = [p.id for p in store.list_profiles()]
        assert all_ids == [
            "persona-ts-to-go",
            "persona-py-to-ai",
            "persona-php-to-k8s",
            "custom-learner-1",
        ]


def test_store_validation_errors(graph: SkillGraph) -> None:
    with pytest.raises(InvalidInputError):
        Store.open("", graph)
    with pytest.raises(InvalidInputError):
        Store.open(":memory:", None)

    with Store.open(":memory:", graph) as store:
        bad_profile = SkillProfile(id="", name="No ID")
        with pytest.raises(InvalidInputError):
            store.save_workspace(bad_profile, [])
        with pytest.raises(InvalidInputError):
            store.create_profile(bad_profile, [])

        bad_step = PathStep(
            order_index=1,
            skill_id=1,
            skill_name="X",
            phase="Core",
            from_level=SkillLevel.NONE,
            target_level=SkillLevel.BEGINNER,
            status=StepStatus.UP_NEXT,
            source=GapSource.GOAL,
        )
        with pytest.raises(InvalidInputError):
            store.create_profile(SkillProfile(id="valid-id", name="  "), [bad_step])
