"""FastAPI application factory, Jinja2 setup, and shared workspace view helpers."""

from __future__ import annotations

from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

import jinja2
from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import RedirectResponse, Response
from fastapi.templating import Jinja2Templates

from stackbridge.domain import (
    CircuitState,
    CoachAnswer,
    GapReport,
    NotFoundError,
    PathDiff,
    PathStep,
    SkillLevel,
    SkillProfile,
    StepStatus,
    UserSkill,
    VerificationQuiz,
    parse_level,
)
from stackbridge.llm.coach import Coach
from stackbridge.planner import analyze_gaps, build_path
from stackbridge.store import DEFAULT_PERSONA_ID, Store, WorkspaceState
from stackbridge.taxonomy.graph import SkillGraph
from stackbridge.taxonomy.presets import career_tracks, presets
from stackbridge.taxonomy.svg import build_svg

PROFILE_COOKIE_NAME = "sb_profile"


@dataclass(frozen=True, slots=True)
class ServerConfig:
    """HTTP server binding and data path configuration."""

    host: str = "127.0.0.1"
    port: int = 8080
    db_path: str = "stackbridge.db"
    skills_path: str = "skills.json"


def _option_letter(idx: int) -> str:
    if 0 <= idx < 26:
        return chr(ord("A") + idx)
    return str(idx + 1)


def _circuit_label(state: CircuitState | str) -> str:
    val = str(state)
    if val == CircuitState.OPEN:
        return "OPEN"
    if val == CircuitState.HALF_OPEN:
        return "HALF-OPEN"
    return "CLOSED"


def _create_templates() -> Jinja2Templates:
    templates_dir = Path(__file__).resolve().parent / "templates"
    env = jinja2.Environment(
        loader=jinja2.FileSystemLoader(str(templates_dir)),
        autoescape=jinja2.select_autoescape(
            enabled_extensions=("html", "xml"),
            default_for_string=True,
            default=True,
        ),
    )
    env.globals["option_letter"] = _option_letter
    env.globals["circuit_label"] = _circuit_label
    return Jinja2Templates(env=env)


def create_app(
    graph: SkillGraph,
    store: Store,
    coach: Coach,
    *,
    close_store_on_shutdown: bool = False,
) -> FastAPI:
    """Create and configure the StackBridge FastAPI application."""

    @asynccontextmanager
    async def lifespan(app: FastAPI) -> AsyncIterator[None]:
        try:
            yield
        finally:
            if close_store_on_shutdown:
                app.state.store.close()

    app = FastAPI(title="StackBridge", version="0.2.0", lifespan=lifespan)
    app.state.graph = graph
    app.state.store = store
    app.state.coach = coach
    app.state.templates = _create_templates()
    app.state.ask_history = {}
    app.state.quiz_cache = {}

    from stackbridge.web.routes_api import router as api_router
    from stackbridge.web.routes_learn import router as learn_router
    from stackbridge.web.routes_manager import router as manager_router
    from stackbridge.web.routes_wizard import router as wizard_router

    app.include_router(wizard_router)
    app.include_router(learn_router)
    app.include_router(manager_router)
    app.include_router(api_router)
    return app


def is_hx_request(request: Request) -> bool:
    """Return True when the request was initiated by HTMX."""
    return request.headers.get("HX-Request", "").lower() == "true"


def resolve_cookie_workspace(request: Request, store: Store) -> WorkspaceState | None:
    """Load the WorkspaceState referenced by the sb_profile cookie, or None."""
    profile_id = request.cookies.get(PROFILE_COOKIE_NAME, "").strip()
    if not profile_id:
        return None
    try:
        return store.get_workspace(profile_id)
    except NotFoundError:
        return None


def get_workspace_or_404(store: Store, profile_id: str) -> WorkspaceState:
    """Load a workspace by ID or raise HTTP 404."""
    try:
        return store.get_workspace(profile_id)
    except NotFoundError as exc:
        raise HTTPException(status_code=404, detail=f"Profile {profile_id!r} not found") from exc


def recompute_and_save(
    store: Store,
    graph: SkillGraph,
    profile: SkillProfile,
    prev_steps: list[PathStep],
    reason: str,
) -> tuple[GapReport, list[PathStep], PathDiff]:
    """Recompute gap report and learning path, then persist transactionally."""
    report = analyze_gaps(graph, profile)
    steps, diff = build_path(graph, profile, report, prev_steps, reason)
    store.save_workspace(profile, steps, diff)
    return report, steps, diff


def apply_step_completion(
    store: Store,
    graph: SkillGraph,
    profile_id: str,
    skill_id: int,
) -> WorkspaceState:
    """Mark a path step completed, upgrade the learner's skill level, and recompute."""
    ws = get_workspace_or_404(store, profile_id)
    target_step = next((s for s in ws.steps if s.skill_id == skill_id), None)
    if target_step is None:
        raise HTTPException(status_code=404, detail=f"Step for skill {skill_id} not found")

    now = datetime.now(UTC)
    target_step.status = StepStatus.COMPLETED
    target_step.completed_at = now

    node = graph.get(skill_id)
    skill_name = node.name if node is not None else target_step.skill_name
    existing = ws.profile.skills.get(skill_id)
    new_level = target_step.target_level
    years = existing.years if existing is not None else 0.0
    if existing is not None and existing.level > new_level:
        new_level = existing.level

    ws.profile.skills[skill_id] = UserSkill(
        skill_id=skill_id,
        skill_name=skill_name,
        level=parse_level(int(new_level)),
        years=years,
    )

    _, steps, diff = recompute_and_save(
        store,
        graph,
        ws.profile,
        ws.steps,
        f"completed {skill_name}",
    )
    updated = store.get_workspace(ws.profile.id)
    updated.steps = steps
    if diff.has_changes:
        updated.last_diff = diff
    return updated


def apply_step_reopen(
    store: Store,
    graph: SkillGraph,
    profile_id: str,
    skill_id: int,
) -> WorkspaceState:
    """Reopen a completed path step and recompute path ordering."""
    ws = get_workspace_or_404(store, profile_id)
    target_step = next((s for s in ws.steps if s.skill_id == skill_id), None)
    if target_step is None:
        raise HTTPException(status_code=404, detail=f"Step for skill {skill_id} not found")

    target_step.status = StepStatus.PENDING
    target_step.completed_at = None

    existing = ws.profile.skills.get(skill_id)
    if existing is not None and existing.level >= target_step.target_level:
        downgraded = parse_level(int(target_step.from_level))
        if downgraded <= SkillLevel.NONE:
            ws.profile.skills.pop(skill_id, None)
        else:
            ws.profile.skills[skill_id] = UserSkill(
                skill_id=skill_id,
                skill_name=existing.skill_name,
                level=downgraded,
                years=existing.years,
            )

    _, steps, diff = recompute_and_save(
        store,
        graph,
        ws.profile,
        ws.steps,
        f"reopened {target_step.skill_name}",
    )
    updated = store.get_workspace(ws.profile.id)
    updated.steps = steps
    if diff.has_changes:
        updated.last_diff = diff
    return updated


def build_learn_context(
    request: Request,
    ws: WorkspaceState,
    *,
    flash_message: str = "",
) -> dict[str, Any]:
    """Assemble template context for the focused /learn and /learn/path views."""
    coach: Coach = request.app.state.coach
    ask_history: list[CoachAnswer] = request.app.state.ask_history.get(ws.profile.id, [])
    steps = ws.steps
    total_count = len(steps)
    completed_count = sum(1 for s in steps if s.status == StepStatus.COMPLETED)
    progress_pct = int((completed_count / total_count) * 100) if total_count > 0 else 100
    up_next = next((s for s in steps if s.status == StepStatus.UP_NEXT), None)
    completed_steps = [s for s in steps if s.status == StepStatus.COMPLETED]
    last_completed = (
        max(
            completed_steps,
            key=lambda s: (s.completed_at.timestamp() if s.completed_at else 0.0, s.order_index),
        )
        if completed_steps
        else None
    )
    remaining_hours = sum(s.estimated_hours for s in steps if s.status != StepStatus.COMPLETED)

    return {
        "request": request,
        "profile": ws.profile,
        "steps": steps,
        "up_next": up_next,
        "last_completed": last_completed,
        "completed_count": completed_count,
        "total_count": total_count,
        "progress_pct": progress_pct,
        "remaining_hours": remaining_hours,
        "last_diff": ws.last_diff,
        "agent": coach.status(),
        "ask_history": ask_history,
        "flash_message": flash_message,
    }


def build_manager_context(
    request: Request,
    profile_id: str = "",
    *,
    flash_message: str = "",
) -> dict[str, Any]:
    """Assemble template context for the full /manager workbench."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    coach: Coach = request.app.state.coach

    ws = get_workspace_or_404(store, profile_id)
    report = analyze_gaps(graph, ws.profile)
    svg = build_svg(graph, report, ws.steps)
    all_profiles = store.list_profiles()

    owned_skills = sorted(
        ws.profile.skills.values(),
        key=lambda s: (-int(s.level), s.skill_name.lower(), s.skill_id),
    )
    total_count = len(ws.steps)
    completed_count = sum(1 for s in ws.steps if s.status == StepStatus.COMPLETED)
    progress_pct = int((completed_count / total_count) * 100) if total_count > 0 else 100

    return {
        "request": request,
        "profile": ws.profile,
        "profiles": all_profiles,
        "owned_skills": owned_skills,
        "steps": ws.steps,
        "report": report,
        "svg": svg,
        "presets": career_tracks() + presets(),
        "all_skills": graph.all(),
        "last_diff": ws.last_diff,
        "history": ws.history,
        "agent": coach.status(),
        "completed_count": completed_count,
        "total_count": total_count,
        "progress_pct": progress_pct,
        "default_persona_id": DEFAULT_PERSONA_ID,
        "flash_message": flash_message,
    }


def build_quiz_context(
    request: Request,
    quiz: VerificationQuiz,
    *,
    profile_id: str,
    action_url: str,
    complete_url: str,
    hx_target: str,
    hx_swap: str,
    submitted: bool = False,
    selected: dict[int, int] | None = None,
) -> dict[str, Any]:
    """Build template context for rendering partials/quiz.html."""
    sel = selected or {}
    items: list[dict[str, Any]] = []
    score = 0
    for idx, q in enumerate(quiz.questions):
        chosen = sel.get(idx, -1)
        is_correct = submitted and chosen == q.correct_index
        if is_correct:
            score += 1
        items.append(
            {
                "index": idx,
                "field_name": f"q{idx}",
                "question": q,
                "selected_index": chosen,
                "is_submitted": submitted,
                "is_correct": is_correct,
            }
        )

    return {
        "request": request,
        "quiz": quiz,
        "profile_id": profile_id,
        "action_url": action_url,
        "complete_url": complete_url,
        "hx_target": hx_target,
        "hx_swap": hx_swap,
        "items": items,
        "submitted": submitted,
        "score": score,
        "total": len(quiz.questions),
    }


def evaluate_quiz_submission(
    quiz: VerificationQuiz,
    form_data: Any,
) -> tuple[dict[int, int], bool]:
    """Parse submitted quiz radio selections and return (selected_map, all_correct)."""
    selected: dict[int, int] = {}
    correct = 0
    for idx, q in enumerate(quiz.questions):
        raw = str(form_data.get(f"q{idx}", "-1")).strip()
        try:
            choice = int(raw)
        except ValueError:
            choice = -1
        selected[idx] = choice
        if choice == q.correct_index:
            correct += 1
    return selected, bool(quiz.questions) and correct == len(quiz.questions)


def redirect_or_hx(
    request: Request,
    redirect_url: str,
    template_name: str,
    context: dict[str, Any],
) -> Response:
    """Return an HTMX partial swap when HX-Request is set, otherwise a 303 redirect."""
    if is_hx_request(request):
        templates: Jinja2Templates = request.app.state.templates
        return templates.TemplateResponse(request, template_name, context)
    return RedirectResponse(url=redirect_url, status_code=303)
