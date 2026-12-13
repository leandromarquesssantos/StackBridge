"""SQLite persistence adapter for learner profiles, learning paths, and diff history."""

from __future__ import annotations

import json
import sqlite3
import threading
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Any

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
    TargetSkill,
    UserSkill,
    parse_level,
)
from stackbridge.planner import analyze_gaps, build_path
from stackbridge.taxonomy.graph import SkillGraph
from stackbridge.taxonomy.presets import get_preset

DEFAULT_PERSONA_ID = "persona-ts-to-go"

_SCHEMA_DDL = """
CREATE TABLE IF NOT EXISTS profiles (
    id                TEXT PRIMARY KEY,
    created_order     INTEGER NOT NULL,
    name              TEXT NOT NULL,
    headline          TEXT NOT NULL DEFAULT '',
    home_stack        TEXT NOT NULL DEFAULT '',
    years_experience  REAL NOT NULL DEFAULT 0,
    goal_mode         TEXT NOT NULL DEFAULT '',
    goal_preset_id    TEXT NOT NULL DEFAULT '',
    goal_title        TEXT NOT NULL DEFAULT '',
    goal_description  TEXT NOT NULL DEFAULT '',
    goal_targets_json TEXT NOT NULL DEFAULT '[]',
    updated_at        TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS profile_skills (
    profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    skill_id   INTEGER NOT NULL,
    skill_name TEXT NOT NULL,
    level      INTEGER NOT NULL,
    years      REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (profile_id, skill_id)
);

CREATE TABLE IF NOT EXISTS goal_overrides (
    profile_id   TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    skill_id     INTEGER NOT NULL,
    action       TEXT NOT NULL,
    target_level INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (profile_id, skill_id)
);

CREATE TABLE IF NOT EXISTS path_steps (
    profile_id              TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    skill_id                INTEGER NOT NULL,
    order_index             INTEGER NOT NULL,
    skill_name              TEXT NOT NULL,
    phase                   TEXT NOT NULL DEFAULT '',
    from_level              INTEGER NOT NULL DEFAULT 0,
    target_level            INTEGER NOT NULL DEFAULT 1,
    status                  TEXT NOT NULL,
    source                  TEXT NOT NULL DEFAULT '',
    prerequisite_ids_json   TEXT NOT NULL DEFAULT '[]',
    prerequisite_names_json TEXT NOT NULL DEFAULT '[]',
    estimated_hours         INTEGER NOT NULL DEFAULT 0,
    milestone_task          TEXT NOT NULL DEFAULT '',
    bridge_json             TEXT NOT NULL DEFAULT '{}',
    completed_at            TEXT,
    PRIMARY KEY (profile_id, skill_id)
);

CREATE INDEX IF NOT EXISTS idx_path_steps_profile_order
    ON path_steps(profile_id, order_index ASC, skill_id ASC);

CREATE TABLE IF NOT EXISTS path_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    diff_json  TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_path_events_profile_id
    ON path_events(profile_id, id DESC);
"""


@dataclass(slots=True)
class WorkspaceState:
    """Bundles a learner profile, ordered path steps, latest diff, and diff history."""

    profile: SkillProfile
    steps: list[PathStep]
    last_diff: PathDiff | None
    history: list[PathDiff]


@dataclass(frozen=True, slots=True)
class _OwnedSkillSeed:
    name: str
    level: SkillLevel
    years: float


@dataclass(frozen=True, slots=True)
class _PersonaBlueprint:
    id: str
    created_order: int
    name: str
    headline: str
    home_stack: str
    years_experience: float
    preset_id: str
    skills: tuple[_OwnedSkillSeed, ...]


_DEMO_BLUEPRINTS: tuple[_PersonaBlueprint, ...] = (
    _PersonaBlueprint(
        id="persona-ts-to-go",
        created_order=1,
        name="Alex Rivera",
        headline="Senior TypeScript & Node.js Engineer",
        home_stack="TypeScript (Node.js)",
        years_experience=5.0,
        preset_id="go-cloud-microservices",
        skills=(
            _OwnedSkillSeed("JavaScript", SkillLevel.ADVANCED, 5.0),
            _OwnedSkillSeed("TypeScript", SkillLevel.ADVANCED, 4.0),
            _OwnedSkillSeed("Node.js", SkillLevel.ADVANCED, 5.0),
            _OwnedSkillSeed("Express.js", SkillLevel.ADVANCED, 4.0),
            _OwnedSkillSeed("Git", SkillLevel.ADVANCED, 5.0),
            _OwnedSkillSeed("REST API", SkillLevel.INTERMEDIATE, 3.0),
            _OwnedSkillSeed("SQL", SkillLevel.BEGINNER, 1.0),
        ),
    ),
    _PersonaBlueprint(
        id="persona-py-to-ai",
        created_order=2,
        name="Maya Lin",
        headline="Python Data Analyst",
        home_stack="Python",
        years_experience=3.0,
        preset_id="ai-rag-engineer",
        skills=(
            _OwnedSkillSeed("Python", SkillLevel.INTERMEDIATE, 3.0),
            _OwnedSkillSeed("Pandas", SkillLevel.ADVANCED, 3.0),
            _OwnedSkillSeed("NumPy", SkillLevel.INTERMEDIATE, 2.0),
            _OwnedSkillSeed("SQL", SkillLevel.INTERMEDIATE, 3.0),
            _OwnedSkillSeed("Git", SkillLevel.INTERMEDIATE, 2.0),
        ),
    ),
    _PersonaBlueprint(
        id="persona-php-to-k8s",
        created_order=3,
        name="Samir Patel",
        headline="Backend PHP & Laravel Developer",
        home_stack="PHP",
        years_experience=6.0,
        preset_id="k8s-platform-devops",
        skills=(
            _OwnedSkillSeed("PHP", SkillLevel.ADVANCED, 6.0),
            _OwnedSkillSeed("Laravel", SkillLevel.ADVANCED, 5.0),
            _OwnedSkillSeed("MySQL", SkillLevel.ADVANCED, 5.0),
            _OwnedSkillSeed("Linux", SkillLevel.INTERMEDIATE, 3.0),
            _OwnedSkillSeed("Git", SkillLevel.ADVANCED, 6.0),
            _OwnedSkillSeed("Docker", SkillLevel.BEGINNER, 1.0),
        ),
    ),
)


class Store:
    """Thread-safe SQLite store for StackBridge workspaces."""

    def __init__(self, conn: sqlite3.Connection) -> None:
        self._conn: sqlite3.Connection | None = conn
        self._lock = threading.RLock()

    @classmethod
    def open(cls, dsn: str, graph: SkillGraph | None) -> Store:
        """Open a SQLite store, configure pragmas, create tables, and seed demo personas."""
        if not dsn or not dsn.strip():
            raise InvalidInputError("empty sqlite dsn")
        if graph is None:
            raise InvalidInputError("taxonomy graph is required")

        conn = sqlite3.connect(dsn, check_same_thread=False)
        try:
            conn.execute("PRAGMA journal_mode=WAL")
            conn.execute("PRAGMA foreign_keys=ON")
            conn.execute("PRAGMA busy_timeout=5000")
            conn.executescript(_SCHEMA_DDL)
            store = cls(conn)
            store.ensure_seeded(graph)
            return store
        except Exception:
            conn.close()
            raise

    def __enter__(self) -> Store:
        return self

    def __exit__(self, exc_type: Any, exc_val: Any, exc_tb: Any) -> None:
        self.close()

    def close(self) -> None:
        """Close the underlying SQLite connection if open."""
        with self._lock:
            if self._conn is not None:
                self._conn.close()
                self._conn = None

    def _require_conn(self) -> sqlite3.Connection:
        if self._conn is None:
            raise RuntimeError("sqlite store is closed")
        return self._conn

    def ensure_seeded(self, graph: SkillGraph | None) -> None:
        """Populate the 3 demo personas if the database has no profiles yet."""
        if graph is None:
            raise InvalidInputError("taxonomy graph is required")

        with self._lock:
            conn = self._require_conn()
            row = conn.execute("SELECT COUNT(1) FROM profiles").fetchone()
            count = int(row[0]) if row is not None else 0
            if count > 0:
                return
            self._seed_demo_personas(conn, graph)

    def reset_demo_personas(self, graph: SkillGraph | None) -> str:
        """Recreate the 3 demo personas while preserving any custom profiles."""
        if graph is None:
            raise InvalidInputError("taxonomy graph is required")

        with self._lock:
            conn = self._require_conn()
            self._seed_demo_personas(conn, graph)
            return DEFAULT_PERSONA_ID

    def list_profiles(self) -> list[SkillProfile]:
        """Return all stored profiles ordered deterministically with skills and overrides."""
        with self._lock:
            conn = self._require_conn()
            rows = conn.execute(
                """
                SELECT
                    id, name, headline, home_stack, years_experience,
                    goal_mode, goal_preset_id, goal_title, goal_description, goal_targets_json,
                    updated_at
                FROM profiles
                ORDER BY created_order ASC, name ASC, id ASC
                """
            ).fetchall()
            if not rows:
                return []

            profiles: list[SkillProfile] = []
            by_id: dict[str, SkillProfile] = {}
            for row in rows:
                profile = _profile_from_row(row)
                profiles.append(profile)
                by_id[profile.id] = profile

            skill_rows = conn.execute(
                """
                SELECT profile_id, skill_id, skill_name, level, years
                FROM profile_skills
                ORDER BY skill_id ASC
                """
            ).fetchall()
            for pid, skill_id, skill_name, lvl, years in skill_rows:
                target = by_id.get(pid)
                if target is not None:
                    sid = int(skill_id)
                    target.skills[sid] = UserSkill(
                        skill_id=sid,
                        skill_name=str(skill_name),
                        level=parse_level(int(lvl)),
                        years=float(years),
                    )

            ov_rows = conn.execute(
                """
                SELECT profile_id, skill_id, action, target_level
                FROM goal_overrides
                ORDER BY skill_id ASC
                """
            ).fetchall()
            for pid, skill_id, action, target_lvl in ov_rows:
                target = by_id.get(pid)
                if target is not None:
                    sid = int(skill_id)
                    target.overrides[sid] = GoalOverride(
                        skill_id=sid,
                        action=OverrideAction(str(action)),
                        target_level=parse_level(int(target_lvl)),
                    )

            return profiles

    def get_workspace(self, profile_id: str = "") -> WorkspaceState:
        """Load the full WorkspaceState for profile_id (or the first profile if empty)."""
        with self._lock:
            conn = self._require_conn()
            target_id = profile_id
            if not target_id:
                first = conn.execute(
                    "SELECT id FROM profiles ORDER BY created_order ASC, name ASC, id ASC LIMIT 1"
                ).fetchone()
                if first is None:
                    raise NotFoundError("no profiles available")
                target_id = str(first[0])

            row = conn.execute(
                """
                SELECT
                    id, name, headline, home_stack, years_experience,
                    goal_mode, goal_preset_id, goal_title, goal_description, goal_targets_json,
                    updated_at
                FROM profiles
                WHERE id = ?
                """,
                (target_id,),
            ).fetchone()
            if row is None:
                raise NotFoundError(f"profile {target_id!r} not found")

            profile = _profile_from_row(row)

            for skill_id, skill_name, lvl, years in conn.execute(
                """
                SELECT skill_id, skill_name, level, years
                FROM profile_skills
                WHERE profile_id = ?
                ORDER BY skill_id ASC
                """,
                (profile.id,),
            ).fetchall():
                sid = int(skill_id)
                profile.skills[sid] = UserSkill(
                    skill_id=sid,
                    skill_name=str(skill_name),
                    level=parse_level(int(lvl)),
                    years=float(years),
                )

            for skill_id, action, target_lvl in conn.execute(
                """
                SELECT skill_id, action, target_level
                FROM goal_overrides
                WHERE profile_id = ?
                ORDER BY skill_id ASC
                """,
                (profile.id,),
            ).fetchall():
                sid = int(skill_id)
                profile.overrides[sid] = GoalOverride(
                    skill_id=sid,
                    action=OverrideAction(str(action)),
                    target_level=parse_level(int(target_lvl)),
                )

            step_rows = conn.execute(
                """
                SELECT
                    order_index, skill_id, skill_name, phase, from_level, target_level,
                    status, source, prerequisite_ids_json, prerequisite_names_json,
                    estimated_hours, milestone_task, bridge_json, completed_at
                FROM path_steps
                WHERE profile_id = ?
                ORDER BY order_index ASC, skill_id ASC
                """,
                (profile.id,),
            ).fetchall()
            steps = [_step_from_row(r) for r in step_rows]

            event_rows = conn.execute(
                """
                SELECT diff_json, created_at
                FROM path_events
                WHERE profile_id = ?
                ORDER BY id DESC
                LIMIT 10
                """,
                (profile.id,),
            ).fetchall()
            history = [_diff_from_row(diff_json, created_raw) for diff_json, created_raw in event_rows]
            last_diff = history[0] if history else None

            return WorkspaceState(
                profile=profile,
                steps=steps,
                last_diff=last_diff,
                history=history,
            )

    def save_workspace(
        self,
        profile: SkillProfile,
        steps: list[PathStep],
        diff: PathDiff | None = None,
    ) -> None:
        """Persist profile, skills, overrides, path steps, and optional diff transactionally."""
        _validate_profile_identity(profile)

        with self._lock:
            conn = self._require_conn()
            now = datetime.now(UTC)
            try:
                conn.execute("BEGIN")
                row = conn.execute(
                    "SELECT COALESCE(MAX(created_order), 3) + 1 FROM profiles"
                ).fetchone()
                next_order = int(row[0]) if row is not None else 4

                _upsert_profile(conn, profile, next_order, now)
                _replace_profile_children(conn, profile, steps)

                if diff is not None and diff.has_changes:
                    created_at = _ensure_utc(diff.created_at) if diff.created_at else now
                    payload = _serialize_diff(diff, created_at)
                    conn.execute(
                        """
                        INSERT INTO path_events (profile_id, diff_json, created_at)
                        VALUES (?, ?, ?)
                        """,
                        (profile.id, payload, _format_ts(created_at)),
                    )

                conn.commit()
            except Exception:
                conn.rollback()
                raise

    def create_profile(self, profile: SkillProfile, steps: list[PathStep]) -> None:
        """Insert a new learner profile and its initial path steps transactionally."""
        _validate_profile_identity(profile)

        with self._lock:
            conn = self._require_conn()
            now = datetime.now(UTC)
            try:
                conn.execute("BEGIN")
                existing = conn.execute(
                    "SELECT COUNT(1) FROM profiles WHERE id = ?",
                    (profile.id,),
                ).fetchone()
                if existing is not None and int(existing[0]) > 0:
                    raise InvalidInputError(f"profile {profile.id!r} already exists")

                row = conn.execute(
                    "SELECT COALESCE(MAX(created_order), 3) + 1 FROM profiles"
                ).fetchone()
                next_order = int(row[0]) if row is not None else 4

                _insert_profile(conn, profile, next_order, now)
                _replace_profile_children(conn, profile, steps)
                conn.commit()
            except Exception:
                conn.rollback()
                raise

    def _seed_demo_personas(self, conn: sqlite3.Connection, graph: SkillGraph) -> None:
        now = datetime.now(UTC)
        seeds = _build_demo_workspaces(graph, now)
        try:
            conn.execute("BEGIN")
            for created_order, profile, steps in seeds:
                conn.execute("DELETE FROM profiles WHERE id = ?", (profile.id,))
                _insert_profile(conn, profile, created_order, now)
                _replace_profile_children(conn, profile, steps)
            conn.commit()
        except Exception:
            conn.rollback()
            raise


def _build_demo_workspaces(
    graph: SkillGraph,
    now: datetime,
) -> list[tuple[int, SkillProfile, list[PathStep]]]:
    out: list[tuple[int, SkillProfile, list[PathStep]]] = []
    for bp in _DEMO_BLUEPRINTS:
        preset = get_preset(bp.preset_id)
        if preset is None:
            raise InvalidInputError(f"unknown demo preset {bp.preset_id!r}")

        skills: dict[int, UserSkill] = {}
        for sk in bp.skills:
            node = graph.find_by_name(sk.name)
            if node is None:
                continue
            skills[node.id] = UserSkill(
                skill_id=node.id,
                skill_name=node.name,
                level=sk.level,
                years=sk.years,
            )

        targets = [t for t in preset.targets if graph.get(t.skill_id) is not None]
        if not targets:
            for node in graph.all():
                targets.append(TargetSkill(skill_id=node.id, target_level=SkillLevel.INTERMEDIATE))
                if len(targets) >= 2:
                    break

        profile = SkillProfile(
            id=bp.id,
            name=bp.name,
            headline=bp.headline,
            home_stack=bp.home_stack,
            years_experience=bp.years_experience,
            skills=skills,
            goal=GoalSpec(
                mode=GoalMode.PRESET,
                preset_id=preset.id,
                title=preset.title,
                description=preset.description,
                targets=targets,
            ),
            overrides={},
            updated_at=now,
        )
        report = analyze_gaps(graph, profile)
        steps, _ = build_path(graph, profile, report, None, "initial demo seed")
        out.append((bp.created_order, profile, steps))

    return out


def _validate_profile_identity(profile: SkillProfile) -> None:
    if not profile.id.strip():
        raise InvalidInputError("profile id is required")
    if not profile.name.strip():
        raise InvalidInputError("profile name is required")


def _ensure_utc(dt: datetime) -> datetime:
    if dt.tzinfo is None:
        return dt.replace(tzinfo=UTC)
    return dt.astimezone(UTC)


def _format_ts(dt: datetime) -> str:
    return _ensure_utc(dt).isoformat()


def _parse_ts(raw: str) -> datetime:
    return _ensure_utc(datetime.fromisoformat(raw))


def _serialize_targets(targets: list[TargetSkill]) -> str:
    return json.dumps(
        [{"skill_id": t.skill_id, "target_level": int(parse_level(int(t.target_level)))} for t in targets]
    )


def _deserialize_targets(raw: str) -> list[TargetSkill]:
    if not raw:
        return []
    data = json.loads(raw)
    if not isinstance(data, list):
        return []
    return [
        TargetSkill(
            skill_id=int(item["skill_id"]),
            target_level=parse_level(int(item.get("target_level", SkillLevel.INTERMEDIATE))),
        )
        for item in data
    ]


def _serialize_bridge(bridge: BridgeGuide) -> str:
    return json.dumps(
        {
            "from_skills": list(bridge.from_skills),
            "analogy": bridge.analogy,
            "mental_model_shift": bridge.mental_model_shift,
            "micro_task": bridge.micro_task,
            "source": bridge.source,
        }
    )


def _deserialize_bridge(raw: str) -> BridgeGuide:
    if not raw:
        return BridgeGuide()
    data = json.loads(raw)
    if not isinstance(data, dict):
        return BridgeGuide()
    from_skills = data.get("from_skills") or []
    return BridgeGuide(
        from_skills=[str(s) for s in from_skills],
        analogy=str(data.get("analogy", "")),
        mental_model_shift=str(data.get("mental_model_shift", "")),
        micro_task=str(data.get("micro_task", "")),
        source=str(data.get("source", "fallback")),
    )


def _serialize_diff(diff: PathDiff, created_at: datetime) -> str:
    return json.dumps(
        {
            "has_changes": bool(diff.has_changes),
            "reason": diff.reason,
            "preserved_completed": list(diff.preserved_completed),
            "added_skills": list(diff.added_skills),
            "removed_skills": list(diff.removed_skills),
            "previous_next": diff.previous_next,
            "new_next": diff.new_next,
            "summary": diff.summary,
            "created_at": _format_ts(created_at),
        }
    )


def _diff_from_row(diff_json: str, created_raw: str) -> PathDiff:
    data = json.loads(diff_json) if diff_json else {}
    raw_ts = data.get("created_at") or created_raw
    created_at = _parse_ts(str(raw_ts)) if raw_ts else None
    return PathDiff(
        has_changes=bool(data.get("has_changes", False)),
        reason=str(data.get("reason", "")),
        preserved_completed=[str(s) for s in (data.get("preserved_completed") or [])],
        added_skills=[str(s) for s in (data.get("added_skills") or [])],
        removed_skills=[str(s) for s in (data.get("removed_skills") or [])],
        previous_next=str(data.get("previous_next", "")),
        new_next=str(data.get("new_next", "")),
        summary=str(data.get("summary", "")),
        created_at=created_at,
    )


def _profile_from_row(row: tuple[Any, ...]) -> SkillProfile:
    (
        pid,
        name,
        headline,
        home_stack,
        years_experience,
        goal_mode_raw,
        goal_preset_id,
        goal_title,
        goal_description,
        goal_targets_json,
        updated_raw,
    ) = row

    goal_mode = GoalMode(str(goal_mode_raw)) if goal_mode_raw else GoalMode.PRESET
    updated_at = _parse_ts(str(updated_raw)) if updated_raw else None

    return SkillProfile(
        id=str(pid),
        name=str(name),
        headline=str(headline),
        home_stack=str(home_stack),
        years_experience=float(years_experience),
        skills={},
        goal=GoalSpec(
            mode=goal_mode,
            preset_id=str(goal_preset_id),
            title=str(goal_title),
            description=str(goal_description),
            targets=_deserialize_targets(str(goal_targets_json)),
        ),
        overrides={},
        updated_at=updated_at,
    )


def _step_from_row(row: tuple[Any, ...]) -> PathStep:
    (
        order_index,
        skill_id,
        skill_name,
        phase,
        from_lvl,
        target_lvl,
        status_raw,
        source_raw,
        prereq_ids_json,
        prereq_names_json,
        estimated_hours,
        milestone_task,
        bridge_json,
        completed_raw,
    ) = row

    prereq_ids = [int(x) for x in (json.loads(str(prereq_ids_json)) if prereq_ids_json else [])]
    prereq_names = [
        str(x) for x in (json.loads(str(prereq_names_json)) if prereq_names_json else [])
    ]
    completed_at = _parse_ts(str(completed_raw)) if completed_raw else None

    return PathStep(
        order_index=int(order_index),
        skill_id=int(skill_id),
        skill_name=str(skill_name),
        phase=str(phase),
        from_level=parse_level(int(from_lvl)),
        target_level=parse_level(int(target_lvl)),
        status=StepStatus(str(status_raw)),
        source=GapSource(str(source_raw)) if source_raw else GapSource.GOAL,
        prerequisite_ids=prereq_ids,
        prerequisite_names=prereq_names,
        estimated_hours=int(estimated_hours),
        milestone_task=str(milestone_task),
        bridge=_deserialize_bridge(str(bridge_json)),
        completed_at=completed_at,
    )


def _insert_profile(
    conn: sqlite3.Connection,
    profile: SkillProfile,
    created_order: int,
    default_now: datetime,
) -> None:
    updated_at = _ensure_utc(profile.updated_at) if profile.updated_at else default_now
    conn.execute(
        """
        INSERT INTO profiles (
            id, created_order, name, headline, home_stack, years_experience,
            goal_mode, goal_preset_id, goal_title, goal_description, goal_targets_json,
            updated_at
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        """,
        (
            profile.id,
            created_order,
            profile.name,
            profile.headline,
            profile.home_stack,
            profile.years_experience,
            str(profile.goal.mode),
            profile.goal.preset_id,
            profile.goal.title,
            profile.goal.description,
            _serialize_targets(profile.goal.targets),
            _format_ts(updated_at),
        ),
    )


def _upsert_profile(
    conn: sqlite3.Connection,
    profile: SkillProfile,
    created_order_if_new: int,
    default_now: datetime,
) -> None:
    updated_at = _ensure_utc(profile.updated_at) if profile.updated_at else default_now
    conn.execute(
        """
        INSERT INTO profiles (
            id, created_order, name, headline, home_stack, years_experience,
            goal_mode, goal_preset_id, goal_title, goal_description, goal_targets_json,
            updated_at
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET
            name = excluded.name,
            headline = excluded.headline,
            home_stack = excluded.home_stack,
            years_experience = excluded.years_experience,
            goal_mode = excluded.goal_mode,
            goal_preset_id = excluded.goal_preset_id,
            goal_title = excluded.goal_title,
            goal_description = excluded.goal_description,
            goal_targets_json = excluded.goal_targets_json,
            updated_at = excluded.updated_at
        """,
        (
            profile.id,
            created_order_if_new,
            profile.name,
            profile.headline,
            profile.home_stack,
            profile.years_experience,
            str(profile.goal.mode),
            profile.goal.preset_id,
            profile.goal.title,
            profile.goal.description,
            _serialize_targets(profile.goal.targets),
            _format_ts(updated_at),
        ),
    )


def _replace_profile_children(
    conn: sqlite3.Connection,
    profile: SkillProfile,
    steps: list[PathStep],
) -> None:
    conn.execute("DELETE FROM profile_skills WHERE profile_id = ?", (profile.id,))
    for key_id in sorted(profile.skills):
        us = profile.skills[key_id]
        sid = us.skill_id if us.skill_id != 0 else key_id
        conn.execute(
            """
            INSERT INTO profile_skills (profile_id, skill_id, skill_name, level, years)
            VALUES (?, ?, ?, ?, ?)
            """,
            (profile.id, sid, us.skill_name, int(parse_level(int(us.level))), us.years),
        )

    conn.execute("DELETE FROM goal_overrides WHERE profile_id = ?", (profile.id,))
    for key_id in sorted(profile.overrides):
        ov = profile.overrides[key_id]
        sid = ov.skill_id if ov.skill_id != 0 else key_id
        conn.execute(
            """
            INSERT INTO goal_overrides (profile_id, skill_id, action, target_level)
            VALUES (?, ?, ?, ?)
            """,
            (
                profile.id,
                sid,
                str(ov.action),
                int(parse_level(int(ov.target_level))),
            ),
        )

    conn.execute("DELETE FROM path_steps WHERE profile_id = ?", (profile.id,))
    for idx, st in enumerate(steps):
        order_idx = st.order_index if st.order_index > 0 else idx + 1
        completed_at = _format_ts(st.completed_at) if st.completed_at else None
        conn.execute(
            """
            INSERT INTO path_steps (
                profile_id, skill_id, order_index, skill_name, phase,
                from_level, target_level, status, source,
                prerequisite_ids_json, prerequisite_names_json,
                estimated_hours, milestone_task, bridge_json, completed_at
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            """,
            (
                profile.id,
                st.skill_id,
                order_idx,
                st.skill_name,
                st.phase,
                int(parse_level(int(st.from_level))),
                int(parse_level(int(st.target_level))),
                str(st.status),
                str(st.source),
                json.dumps(list(st.prerequisite_ids)),
                json.dumps(list(st.prerequisite_names)),
                st.estimated_hours,
                st.milestone_task,
                _serialize_bridge(st.bridge),
                completed_at,
            ),
        )
