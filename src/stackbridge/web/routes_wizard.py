"""Onboarding wizard routes (/ and /start/1..5)."""

from __future__ import annotations

import uuid

from fastapi import APIRouter, Form, Request
from fastapi.responses import RedirectResponse, Response
from fastapi.templating import Jinja2Templates

from stackbridge.domain import (
    GoalMode,
    GoalOverride,
    GoalSpec,
    OverrideAction,
    SkillLevel,
    SkillProfile,
    StepStatus,
    UserSkill,
    parse_level,
)
from stackbridge.llm.coach import Coach
from stackbridge.planner import analyze_gaps, build_path
from stackbridge.store import Store, WorkspaceState
from stackbridge.taxonomy.graph import SkillGraph
from stackbridge.taxonomy.presets import career_tracks, get_preset, home_stack_defaults, presets
from stackbridge.web.app import (
    PROFILE_COOKIE_NAME,
    recompute_and_save,
    resolve_cookie_workspace,
)

router = APIRouter()


def _set_profile_cookie(response: Response, profile_id: str) -> None:
    response.set_cookie(
        key=PROFILE_COOKIE_NAME,
        value=profile_id,
        httponly=True,
        samesite="lax",
        path="/",
    )


def _require_wizard_profile(
    request: Request,
    *,
    require_goal: bool = False,
) -> tuple[WorkspaceState | None, RedirectResponse | None]:
    store: Store = request.app.state.store
    ws = resolve_cookie_workspace(request, store)
    if ws is None:
        return None, RedirectResponse(url="/start/1", status_code=303)
    if require_goal and len(ws.profile.goal.targets) == 0:
        return None, RedirectResponse(url="/start/3", status_code=303)
    return ws, None


@router.get("/")
def root_redirect(request: Request) -> RedirectResponse:
    """Resume at /learn if cookie profile has an active goal, else start wizard at /start/1."""
    store: Store = request.app.state.store
    ws = resolve_cookie_workspace(request, store)
    if ws is not None and len(ws.profile.goal.targets) > 0:
        return RedirectResponse(url="/learn", status_code=303)
    return RedirectResponse(url="/start/1", status_code=303)


@router.get("/start/1")
def wizard_step_1(request: Request) -> Response:
    """Step 1: Identity, home stack, years of experience, or demo persona quick-start."""
    store: Store = request.app.state.store
    templates: Jinja2Templates = request.app.state.templates
    creating_new = request.query_params.get("new") == "1"

    ws = None if creating_new else resolve_cookie_workspace(request, store)
    profile = ws.profile if ws is not None else None
    demo_personas = [p for p in store.list_profiles() if p.id.startswith("persona-")]

    resp = templates.TemplateResponse(
        request,
        "wizard_1.html",
        {
            "request": request,
            "step_num": 1,
            "profile": profile,
            "creating_new": creating_new,
            "home_stacks": list(home_stack_defaults().keys()),
            "demo_personas": demo_personas,
            "error": "",
        },
    )
    if creating_new:
        resp.delete_cookie(PROFILE_COOKIE_NAME, path="/")
    return resp


@router.post("/start/demo")
def wizard_start_demo(request: Request, persona_id: str = Form(...)) -> RedirectResponse:
    """Quick-start using one of the seeded demo personas and jump straight to /learn."""
    store: Store = request.app.state.store
    try:
        ws = store.get_workspace(persona_id.strip())
    except Exception:
        return RedirectResponse(url="/start/1", status_code=303)

    resp = RedirectResponse(url="/learn", status_code=303)
    _set_profile_cookie(resp, ws.profile.id)
    return resp


@router.post("/start/1")
def wizard_step_1_submit(
    request: Request,
    name: str = Form(""),
    home_stack: str = Form(""),
    years_experience: float = Form(0.0),
    creating_new: str = Form(""),
) -> Response:
    """Create or update learner identity and advance to Step 2."""
    store: Store = request.app.state.store
    templates: Jinja2Templates = request.app.state.templates
    clean_name = name.strip()
    clean_stack = home_stack.strip()
    years = max(0.0, min(float(years_experience), 60.0))

    if not clean_name:
        demo_personas = [p for p in store.list_profiles() if p.id.startswith("persona-")]
        return templates.TemplateResponse(
            request,
            "wizard_1.html",
            {
                "request": request,
                "step_num": 1,
                "profile": None,
                "creating_new": creating_new == "1",
                "home_stacks": list(home_stack_defaults().keys()),
                "demo_personas": demo_personas,
                "error": "Please enter your name to continue.",
            },
        )

    existing_ws = None if creating_new == "1" else resolve_cookie_workspace(request, store)
    if existing_ws is not None:
        profile = existing_ws.profile
        profile.name = clean_name
        profile.home_stack = clean_stack
        profile.years_experience = years
        if not profile.headline:
            profile.headline = f"{clean_stack} Engineer" if clean_stack else "Software Engineer"
        store.save_workspace(profile, existing_ws.steps)
        profile_id = profile.id
    else:
        profile_id = f"learner-{uuid.uuid4().hex[:8]}"
        headline = f"{clean_stack} Engineer" if clean_stack else "Software Engineer"
        profile = SkillProfile(
            id=profile_id,
            name=clean_name,
            headline=headline,
            home_stack=clean_stack,
            years_experience=years,
        )
        store.create_profile(profile, [])

    resp = RedirectResponse(url="/start/2", status_code=303)
    _set_profile_cookie(resp, profile_id)
    return resp


@router.get("/start/2")
def wizard_step_2(request: Request) -> Response:
    """Step 2: Grouped skill checklist pre-ticked from home stack or owned skills."""
    ws, redir = _require_wizard_profile(request)
    if redir is not None:
        return redir
    assert ws is not None

    graph: SkillGraph = request.app.state.graph
    templates: Jinja2Templates = request.app.state.templates

    selected_levels: dict[int, int] = {}
    if ws.profile.skills:
        for sid, us in ws.profile.skills.items():
            selected_levels[sid] = int(us.level)
    elif ws.profile.home_stack in home_stack_defaults():
        for sid, lvl in home_stack_defaults()[ws.profile.home_stack]:
            selected_levels[sid] = int(lvl)

    return templates.TemplateResponse(
        request,
        "wizard_2.html",
        {
            "request": request,
            "step_num": 2,
            "profile": ws.profile,
            "families": graph.grouped_by_family(),
            "selected_levels": selected_levels,
        },
    )


@router.post("/start/2")
def wizard_step_2_submit(request: Request) -> Response:
    """Save selected owned skills and levels, then advance to Step 3."""
    ws, redir = _require_wizard_profile(request)
    if redir is not None:
        return redir
    assert ws is not None

    import anyio

    # Parse raw form synchronously via request._form or starlette form helper
    # Note: in sync FastAPI endpoints, request.form() is async; we use Form/anyio or Starlette's sync form?
    # Wait: let's check how sync endpoints read dynamic form fields in FastAPI!
    form_data = anyio.from_thread.run(request.form)

    graph: SkillGraph = request.app.state.graph
    store: Store = request.app.state.store

    new_skills: dict[int, UserSkill] = {}
    for raw_sid in form_data.getlist("skill_ids"):
        try:
            sid = int(str(raw_sid).strip())
        except ValueError:
            continue
        node = graph.get(sid)
        if node is None:
            continue
        raw_lvl = str(form_data.get(f"level_{sid}", int(SkillLevel.INTERMEDIATE))).strip()
        try:
            lvl_int = int(raw_lvl)
        except ValueError:
            lvl_int = int(SkillLevel.INTERMEDIATE)
        lvl = parse_level(lvl_int)
        if lvl <= SkillLevel.NONE:
            lvl = SkillLevel.BEGINNER
        new_skills[sid] = UserSkill(
            skill_id=sid,
            skill_name=node.name,
            level=lvl,
            years=ws.profile.years_experience,
        )

    ws.profile.skills = new_skills
    if ws.profile.goal.targets:
        recompute_and_save(store, graph, ws.profile, ws.steps, "updated owned skills in wizard")
    else:
        store.save_workspace(ws.profile, ws.steps)

    return RedirectResponse(url="/start/3", status_code=303)


@router.get("/start/3")
def wizard_step_3(request: Request) -> Response:
    """Step 3: Choose a curated preset or describe a custom goal in free text."""
    ws, redir = _require_wizard_profile(request)
    if redir is not None:
        return redir
    assert ws is not None

    graph: SkillGraph = request.app.state.graph
    tracks = []
    for p in career_tracks():
        names = [
            graph.get(t.skill_id).name
            for t in p.targets
            if graph.get(t.skill_id) is not None
        ]
        tracks.append({"preset": p, "skill_names": names})

    templates: Jinja2Templates = request.app.state.templates
    return templates.TemplateResponse(
        request,
        "wizard_3.html",
        {
            "request": request,
            "step_num": 3,
            "profile": ws.profile,
            "career_tracks": tracks,
            "presets": presets(),
            "error": "",
        },
    )


@router.post("/start/3")
def wizard_step_3_submit(
    request: Request,
    preset_id: str = Form(""),
    goal_text: str = Form(""),
    mode: str = Form(""),
) -> Response:
    """Apply selected preset or free-text goal via coach.interpret_goal, then advance to Step 4."""
    ws, redir = _require_wizard_profile(request)
    if redir is not None:
        return redir
    assert ws is not None

    graph: SkillGraph = request.app.state.graph
    store: Store = request.app.state.store
    coach: Coach = request.app.state.coach
    templates: Jinja2Templates = request.app.state.templates

    clean_text = goal_text.strip()
    clean_preset = preset_id.strip()

    if clean_text and (mode == "custom" or not clean_preset):
        targets, rationale = coach.interpret_goal(clean_text, ws.profile)
        ws.profile.goal = GoalSpec(
            mode=GoalMode.CUSTOM,
            preset_id="",
            title=clean_text[:80],
            description=rationale,
            targets=targets,
        )
        ws.profile.overrides = {}
        recompute_and_save(store, graph, ws.profile, ws.steps, "set custom goal in wizard")
        return RedirectResponse(url="/start/4", status_code=303)

    if clean_preset:
        preset = get_preset(clean_preset)
        if preset is not None:
            ws.profile.goal = GoalSpec(
                mode=GoalMode.PRESET,
                preset_id=preset.id,
                title=preset.title,
                description=preset.description,
                targets=list(preset.targets),
            )
            ws.profile.overrides = {}
            recompute_and_save(store, graph, ws.profile, ws.steps, f"selected preset {preset.title}")
            return RedirectResponse(url="/start/4", status_code=303)

    return templates.TemplateResponse(
        request,
        "wizard_3.html",
        {
            "request": request,
            "step_num": 3,
            "profile": ws.profile,
            "presets": presets(),
            "error": "Please select a target preset or describe your goal in your own words.",
        },
    )


def _render_wizard_4(request: Request, ws: WorkspaceState) -> Response:
    graph: SkillGraph = request.app.state.graph
    templates: Jinja2Templates = request.app.state.templates
    report = analyze_gaps(graph, ws.profile)
    steps = ws.steps
    if not steps and report.items:
        steps, _ = build_path(graph, ws.profile, report, ws.steps, "gap review")
    return templates.TemplateResponse(
        request,
        "wizard_4.html",
        {
            "request": request,
            "step_num": 4,
            "profile": ws.profile,
            "report": report,
            "steps": steps,
            "all_skills": graph.all(),
            "last_diff": ws.last_diff,
        },
    )


@router.get("/start/4")
def wizard_step_4(request: Request) -> Response:
    """Step 4: Gap review (Missing / Level-Up / Mastered) with Add/Exclude overrides."""
    ws, redir = _require_wizard_profile(request, require_goal=True)
    if redir is not None:
        return redir
    assert ws is not None
    return _render_wizard_4(request, ws)


@router.post("/start/4/override")
def wizard_step_4_override(
    request: Request,
    action: str = Form(...),
    skill_id: int = Form(...),
    target_level: int = Form(2),
) -> Response:
    """Add, exclude, or restore a skill in Step 4 gap review, saving PathDiff."""
    ws, redir = _require_wizard_profile(request, require_goal=True)
    if redir is not None:
        return redir
    assert ws is not None

    graph: SkillGraph = request.app.state.graph
    store: Store = request.app.state.store

    if graph.get(skill_id) is not None:
        act = action.strip().lower()
        if act == OverrideAction.EXCLUDE:
            ws.profile.overrides[skill_id] = GoalOverride(
                skill_id=skill_id,
                action=OverrideAction.EXCLUDE,
            )
        elif act == OverrideAction.INCLUDE:
            lvl = parse_level(target_level)
            if lvl < SkillLevel.BEGINNER:
                lvl = SkillLevel.BEGINNER
            ws.profile.overrides[skill_id] = GoalOverride(
                skill_id=skill_id,
                action=OverrideAction.INCLUDE,
                target_level=lvl,
            )
        elif act == "clear":
            ws.profile.overrides.pop(skill_id, None)

        _, steps, diff = recompute_and_save(
            store,
            graph,
            ws.profile,
            ws.steps,
            f"wizard gap override ({act})",
        )
        ws = store.get_workspace(ws.profile.id)
        ws.steps = steps
        if diff.has_changes:
            ws.last_diff = diff

    return _render_wizard_4(request, ws)


@router.post("/start/4/confirm")
def wizard_step_4_confirm(request: Request) -> RedirectResponse:
    """Finalize the learning path from Step 4 and proceed to Step 5."""
    ws, redir = _require_wizard_profile(request, require_goal=True)
    if redir is not None:
        return redir
    assert ws is not None

    graph: SkillGraph = request.app.state.graph
    store: Store = request.app.state.store
    recompute_and_save(store, graph, ws.profile, ws.steps, "confirmed learning path")
    return RedirectResponse(url="/start/5", status_code=303)


@router.get("/start/5")
def wizard_step_5(request: Request) -> Response:
    """Step 5: Ordered path summary, estimated hours, and Start Learning CTA."""
    ws, redir = _require_wizard_profile(request, require_goal=True)
    if redir is not None:
        return redir
    assert ws is not None

    templates: Jinja2Templates = request.app.state.templates
    total_hours = sum(s.estimated_hours for s in ws.steps if s.status != StepStatus.COMPLETED)
    return templates.TemplateResponse(
        request,
        "wizard_5.html",
        {
            "request": request,
            "step_num": 5,
            "profile": ws.profile,
            "steps": ws.steps,
            "total_hours": total_hours,
        },
    )
