"""Power-user /manager workbench, fault-injection controls, and /profiles/{id} routes."""

from __future__ import annotations

import uuid

import anyio
from fastapi import APIRouter, Form, HTTPException, Request
from fastapi.responses import RedirectResponse, Response
from fastapi.templating import Jinja2Templates

from stackbridge.domain import (
    FaultMode,
    GoalMode,
    GoalOverride,
    GoalSpec,
    OverrideAction,
    SkillLevel,
    SkillProfile,
    UserSkill,
    parse_level,
)
from stackbridge.llm.coach import Coach
from stackbridge.store import DEFAULT_PERSONA_ID, Store
from stackbridge.taxonomy.graph import SkillGraph
from stackbridge.taxonomy.presets import get_preset
from stackbridge.web.app import (
    apply_step_completion,
    apply_step_reopen,
    build_manager_context,
    build_quiz_context,
    evaluate_quiz_submission,
    get_workspace_or_404,
    is_hx_request,
    recompute_and_save,
    redirect_or_hx,
    resolve_cookie_workspace,
)

router = APIRouter()


@router.get("/manager")
def manager_redirect(request: Request) -> RedirectResponse:
    """Redirect /manager to the active cookie profile or default demo persona."""
    store: Store = request.app.state.store
    ws = resolve_cookie_workspace(request, store)
    if ws is not None:
        return RedirectResponse(url=f"/profiles/{ws.profile.id}", status_code=303)
    try:
        default_ws = store.get_workspace(DEFAULT_PERSONA_ID)
        return RedirectResponse(url=f"/profiles/{default_ws.profile.id}", status_code=303)
    except Exception:
        first_ws = store.get_workspace("")
        return RedirectResponse(url=f"/profiles/{first_ws.profile.id}", status_code=303)


@router.get("/profiles/{profile_id}")
def profile_workbench(request: Request, profile_id: str) -> Response:
    """Render the full manager workbench for profile_id."""
    templates: Jinja2Templates = request.app.state.templates
    ctx = build_manager_context(request, profile_id)
    if is_hx_request(request):
        return templates.TemplateResponse(request, "partials/workspace.html", ctx)
    return templates.TemplateResponse(request, "manager.html", ctx)


@router.post("/profiles")
def create_learner_profile(
    request: Request,
    name: str = Form(...),
    headline: str = Form(""),
    home_stack: str = Form(""),
    years_experience: float = Form(0.0),
) -> Response:
    """Create a new learner profile from the manager workbench."""
    store: Store = request.app.state.store
    clean_name = name.strip() or "New Learner"
    profile_id = f"learner-{uuid.uuid4().hex[:8]}"
    profile = SkillProfile(
        id=profile_id,
        name=clean_name,
        headline=headline.strip() or f"{home_stack.strip() or 'Software'} Engineer",
        home_stack=home_stack.strip(),
        years_experience=max(0.0, float(years_experience)),
    )
    store.create_profile(profile, [])
    return redirect_or_hx(
        request,
        f"/profiles/{profile_id}",
        "partials/workspace.html",
        build_manager_context(request, profile_id, flash_message=f"Created profile {clean_name}."),
    )


@router.post("/profiles/reset")
def reset_demo_profiles(request: Request) -> Response:
    """Reset the 3 seeded demo personas while preserving custom profiles."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    default_id = store.reset_demo_personas(graph)
    return redirect_or_hx(
        request,
        f"/profiles/{default_id}",
        "partials/workspace.html",
        build_manager_context(request, default_id, flash_message="Demo personas reset."),
    )


@router.post("/profiles/{profile_id}/skills")
def upsert_profile_skill(
    request: Request,
    profile_id: str,
    skill_id: int = Form(...),
    level: int = Form(2),
    years: float = Form(1.0),
) -> Response:
    """Add or update an owned skill on a profile and recompute the learning path."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    ws = get_workspace_or_404(store, profile_id)
    node = graph.get(skill_id)
    if node is None:
        raise HTTPException(status_code=400, detail=f"Unknown skill_id {skill_id}")

    lvl = parse_level(level)
    if lvl <= SkillLevel.NONE:
        lvl = SkillLevel.BEGINNER

    ws.profile.skills[skill_id] = UserSkill(
        skill_id=skill_id,
        skill_name=node.name,
        level=lvl,
        years=max(0.0, float(years)),
    )
    recompute_and_save(
        store,
        graph,
        ws.profile,
        ws.steps,
        f"added/updated {node.name} ({lvl.label})",
    )
    return redirect_or_hx(
        request,
        f"/profiles/{profile_id}",
        "partials/workspace.html",
        build_manager_context(request, profile_id, flash_message=f"Updated {node.name}."),
    )


@router.post("/profiles/{profile_id}/skills/{skill_id}/delete")
def delete_profile_skill(request: Request, profile_id: str, skill_id: int) -> Response:
    """Remove an owned skill from a profile and recompute the learning path."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    ws = get_workspace_or_404(store, profile_id)
    removed = ws.profile.skills.pop(skill_id, None)
    label = removed.skill_name if removed is not None else f"skill {skill_id}"
    recompute_and_save(store, graph, ws.profile, ws.steps, f"removed {label}")
    return redirect_or_hx(
        request,
        f"/profiles/{profile_id}",
        "partials/workspace.html",
        build_manager_context(request, profile_id, flash_message=f"Removed {label}."),
    )


@router.post("/profiles/{profile_id}/goal")
def update_profile_goal(
    request: Request,
    profile_id: str,
    preset_id: str = Form(""),
    goal_text: str = Form(""),
) -> Response:
    """Apply a curated preset or custom free-text goal to profile_id."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    coach: Coach = request.app.state.coach
    ws = get_workspace_or_404(store, profile_id)

    clean_text = goal_text.strip()
    clean_preset = preset_id.strip()

    if clean_text:
        targets, rationale = coach.interpret_goal(clean_text, ws.profile)
        ws.profile.goal = GoalSpec(
            mode=GoalMode.CUSTOM,
            preset_id="",
            title=clean_text[:80],
            description=rationale,
            targets=targets,
        )
        reason = "set custom goal"
        flash = "Applied custom goal."
    elif clean_preset:
        preset = get_preset(clean_preset)
        if preset is None:
            raise HTTPException(status_code=400, detail=f"Unknown preset {clean_preset!r}")
        ws.profile.goal = GoalSpec(
            mode=GoalMode.PRESET,
            preset_id=preset.id,
            title=preset.title,
            description=preset.description,
            targets=list(preset.targets),
        )
        reason = f"switched goal to {preset.title}"
        flash = f"Switched goal to {preset.title}."
    else:
        return redirect_or_hx(
            request,
            f"/profiles/{profile_id}",
            "partials/workspace.html",
            build_manager_context(request, profile_id),
        )

    ws.profile.overrides = {}
    recompute_and_save(store, graph, ws.profile, ws.steps, reason)
    return redirect_or_hx(
        request,
        f"/profiles/{profile_id}",
        "partials/workspace.html",
        build_manager_context(request, profile_id, flash_message=flash),
    )


@router.post("/profiles/{profile_id}/overrides")
def update_profile_override(
    request: Request,
    profile_id: str,
    action: str = Form(...),
    skill_id: int = Form(...),
    target_level: int = Form(2),
) -> Response:
    """Include, exclude, or clear a manual gap scope override."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    ws = get_workspace_or_404(store, profile_id)
    node = graph.get(skill_id)
    if node is None:
        raise HTTPException(status_code=400, detail=f"Unknown skill_id {skill_id}")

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

    recompute_and_save(store, graph, ws.profile, ws.steps, f"override {act} {node.name}")
    return redirect_or_hx(
        request,
        f"/profiles/{profile_id}",
        "partials/workspace.html",
        build_manager_context(request, profile_id, flash_message=f"Updated override for {node.name}."),
    )


@router.post("/profiles/{profile_id}/steps/{skill_id}/bridge")
def manager_generate_bridge(request: Request, profile_id: str, skill_id: int) -> Response:
    """Generate or refresh a Stack-Bridge analogy for a step in the manager workbench."""
    store: Store = request.app.state.store
    coach: Coach = request.app.state.coach
    ws = get_workspace_or_404(store, profile_id)
    target_step = next((s for s in ws.steps if s.skill_id == skill_id), None)
    if target_step is None:
        raise HTTPException(status_code=404, detail=f"Step {skill_id} not found")

    target_step.bridge = coach.generate_bridge(ws.profile, target_step)
    store.save_workspace(ws.profile, ws.steps)
    return redirect_or_hx(
        request,
        f"/profiles/{profile_id}",
        "partials/workspace.html",
        build_manager_context(
            request,
            profile_id,
            flash_message=f"Generated bridge guide for {target_step.skill_name}.",
        ),
    )


@router.get("/profiles/{profile_id}/steps/{skill_id}/quiz")
def manager_quiz_form(request: Request, profile_id: str, skill_id: int) -> Response:
    """Render the inline 2-question verification quiz for a step in manager view."""
    store: Store = request.app.state.store
    coach: Coach = request.app.state.coach
    templates: Jinja2Templates = request.app.state.templates
    ws = get_workspace_or_404(store, profile_id)
    target_step = next((s for s in ws.steps if s.skill_id == skill_id), None)
    if target_step is None:
        raise HTTPException(status_code=404, detail=f"Step {skill_id} not found")

    quiz = coach.generate_quiz(ws.profile, target_step)
    request.app.state.quiz_cache[(profile_id, skill_id)] = quiz

    ctx = build_quiz_context(
        request,
        quiz,
        profile_id=profile_id,
        action_url=f"/profiles/{profile_id}/steps/{skill_id}/quiz",
        complete_url=f"/profiles/{profile_id}/steps/{skill_id}/complete",
        hx_target="#workspace",
        hx_swap="outerHTML",
    )
    return templates.TemplateResponse(request, "partials/quiz.html", ctx)


@router.post("/profiles/{profile_id}/steps/{skill_id}/quiz")
def manager_quiz_submit(request: Request, profile_id: str, skill_id: int) -> Response:
    """Evaluate quiz answers in manager view; auto-complete if all answers match."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    coach: Coach = request.app.state.coach
    templates: Jinja2Templates = request.app.state.templates
    ws = get_workspace_or_404(store, profile_id)
    target_step = next((s for s in ws.steps if s.skill_id == skill_id), None)
    if target_step is None:
        raise HTTPException(status_code=404, detail=f"Step {skill_id} not found")

    form_data = anyio.from_thread.run(request.form)
    has_answers = "q0" in form_data or "q1" in form_data
    cache_key = (profile_id, skill_id)
    quiz = request.app.state.quiz_cache.get(cache_key)
    if quiz is None or not has_answers:
        quiz = coach.generate_quiz(ws.profile, target_step)
        request.app.state.quiz_cache[cache_key] = quiz

    if not has_answers:
        ctx = build_quiz_context(
            request,
            quiz,
            profile_id=profile_id,
            action_url=f"/profiles/{profile_id}/steps/{skill_id}/quiz",
            complete_url=f"/profiles/{profile_id}/steps/{skill_id}/complete",
            hx_target="#workspace",
            hx_swap="outerHTML",
        )
        return templates.TemplateResponse(request, "partials/quiz.html", ctx)

    selected, all_correct = evaluate_quiz_submission(quiz, form_data)
    if all_correct:
        request.app.state.quiz_cache.pop(cache_key, None)
        apply_step_completion(store, graph, profile_id, skill_id)
        if is_hx_request(request):
            return Response(status_code=200, headers={"HX-Redirect": f"/profiles/{profile_id}"})
        return RedirectResponse(url=f"/profiles/{profile_id}", status_code=303)

    ctx = build_quiz_context(
        request,
        quiz,
        profile_id=profile_id,
        action_url=f"/profiles/{profile_id}/steps/{skill_id}/quiz",
        complete_url=f"/profiles/{profile_id}/steps/{skill_id}/complete",
        hx_target="#workspace",
        hx_swap="outerHTML",
        submitted=True,
        selected=selected,
    )
    return templates.TemplateResponse(request, "partials/quiz.html", ctx)


@router.post("/profiles/{profile_id}/steps/{skill_id}/complete")
def manager_complete_step(request: Request, profile_id: str, skill_id: int) -> Response:
    """Mark a step complete from the manager workbench."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    apply_step_completion(store, graph, profile_id, skill_id)
    request.app.state.quiz_cache.pop((profile_id, skill_id), None)
    return redirect_or_hx(
        request,
        f"/profiles/{profile_id}",
        "partials/workspace.html",
        build_manager_context(request, profile_id, flash_message="Step marked completed."),
    )


@router.post("/profiles/{profile_id}/steps/{skill_id}/reopen")
def manager_reopen_step(request: Request, profile_id: str, skill_id: int) -> Response:
    """Reopen a completed step from the manager workbench."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    apply_step_reopen(store, graph, profile_id, skill_id)
    return redirect_or_hx(
        request,
        f"/profiles/{profile_id}",
        "partials/workspace.html",
        build_manager_context(request, profile_id, flash_message="Step reopened."),
    )


@router.post("/agent/fault")
def set_agent_fault(
    request: Request,
    profile_id: str = Form(""),
    mode: str = Form("none"),
) -> Response:
    """Set or clear simulated upstream LLM fault injection mode."""
    coach: Coach = request.app.state.coach
    try:
        fault = FaultMode(mode.strip().lower())
    except ValueError:
        fault = FaultMode.NONE
    coach.set_fault_mode(fault)

    target_id = profile_id.strip() or DEFAULT_PERSONA_ID
    return redirect_or_hx(
        request,
        f"/profiles/{target_id}",
        "partials/workspace.html",
        build_manager_context(request, target_id, flash_message=f"Fault mode set to {fault.value}."),
    )


@router.post("/agent/reset")
def reset_agent_circuit(request: Request, profile_id: str = Form("")) -> Response:
    """Reset the LLM circuit breaker and clear active faults."""
    coach: Coach = request.app.state.coach
    coach.reset_circuit()
    target_id = profile_id.strip() or DEFAULT_PERSONA_ID
    return redirect_or_hx(
        request,
        f"/profiles/{target_id}",
        "partials/workspace.html",
        build_manager_context(request, target_id, flash_message="Circuit breaker reset."),
    )
