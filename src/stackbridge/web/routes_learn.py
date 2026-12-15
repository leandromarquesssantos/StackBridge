"""Focused /learn loop, inline verification quiz, and Ask Coach routes."""

from __future__ import annotations

import anyio
from fastapi import APIRouter, Form, HTTPException, Request
from fastapi.responses import RedirectResponse, Response
from fastapi.templating import Jinja2Templates

from stackbridge.domain import CoachAnswer, InvalidInputError, StepStatus
from stackbridge.llm.coach import Coach
from stackbridge.store import Store, WorkspaceState
from stackbridge.taxonomy.graph import SkillGraph
from stackbridge.web.app import (
    apply_step_completion,
    apply_step_reopen,
    build_learn_context,
    build_quiz_context,
    evaluate_quiz_submission,
    is_hx_request,
    redirect_or_hx,
    resolve_cookie_workspace,
)

router = APIRouter()


def _require_learn_workspace(
    request: Request,
) -> tuple[WorkspaceState | None, RedirectResponse | None]:
    store: Store = request.app.state.store
    ws = resolve_cookie_workspace(request, store)
    if ws is None:
        return None, RedirectResponse(url="/start/1", status_code=303)
    if len(ws.profile.goal.targets) == 0:
        return None, RedirectResponse(url="/start/3", status_code=303)
    return ws, None


@router.get("/learn")
def learn_home(request: Request) -> Response:
    """Focused learning loop showing progress, single Up Next step, and Ask Coach."""
    ws, redir = _require_learn_workspace(request)
    if redir is not None:
        return redir
    assert ws is not None

    templates: Jinja2Templates = request.app.state.templates
    return templates.TemplateResponse(request, "learn.html", build_learn_context(request, ws))


@router.get("/learn/path")
def learn_full_path(request: Request) -> Response:
    """Clean full ordered path overview linked from /learn."""
    ws, redir = _require_learn_workspace(request)
    if redir is not None:
        return redir
    assert ws is not None

    templates: Jinja2Templates = request.app.state.templates
    return templates.TemplateResponse(request, "learn_path.html", build_learn_context(request, ws))


@router.post("/learn/steps/{skill_id}/bridge")
def learn_refresh_bridge(request: Request, skill_id: int) -> Response:
    """Refresh the Stack-Bridge analogy for a step using the Coach."""
    ws, redir = _require_learn_workspace(request)
    if redir is not None:
        return redir
    assert ws is not None

    store: Store = request.app.state.store
    coach: Coach = request.app.state.coach
    target_step = next((s for s in ws.steps if s.skill_id == skill_id), None)
    if target_step is None:
        raise HTTPException(status_code=404, detail=f"Step {skill_id} not found")

    target_step.bridge = coach.generate_bridge(ws.profile, target_step)
    store.save_workspace(ws.profile, ws.steps)
    updated = store.get_workspace(ws.profile.id)

    return redirect_or_hx(
        request,
        "/learn",
        "learn.html",
        build_learn_context(request, updated, flash_message="Refreshed Stack-Bridge analogy."),
    )


@router.get("/learn/steps/{skill_id}/quiz")
def learn_quiz_form(request: Request, skill_id: int) -> Response:
    """Render the inline 2-question verification quiz for a step."""
    ws, redir = _require_learn_workspace(request)
    if redir is not None:
        return redir
    assert ws is not None

    coach: Coach = request.app.state.coach
    templates: Jinja2Templates = request.app.state.templates
    target_step = next((s for s in ws.steps if s.skill_id == skill_id), None)
    if target_step is None:
        raise HTTPException(status_code=404, detail=f"Step {skill_id} not found")

    quiz = coach.generate_quiz(ws.profile, target_step)
    request.app.state.quiz_cache[(ws.profile.id, skill_id)] = quiz

    ctx = build_quiz_context(
        request,
        quiz,
        profile_id=ws.profile.id,
        action_url=f"/learn/steps/{skill_id}/quiz",
        complete_url=f"/learn/steps/{skill_id}/complete",
        hx_target="#learn-main",
        hx_swap="outerHTML",
    )
    return templates.TemplateResponse(request, "partials/quiz.html", ctx)


@router.post("/learn/steps/{skill_id}/quiz")
def learn_quiz_submit(request: Request, skill_id: int) -> Response:
    """Evaluate quiz answers; auto-complete step when all answers are correct."""
    ws, redir = _require_learn_workspace(request)
    if redir is not None:
        return redir
    assert ws is not None

    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    coach: Coach = request.app.state.coach
    templates: Jinja2Templates = request.app.state.templates

    target_step = next((s for s in ws.steps if s.skill_id == skill_id), None)
    if target_step is None:
        raise HTTPException(status_code=404, detail=f"Step {skill_id} not found")

    form_data = anyio.from_thread.run(request.form)
    has_answers = "q0" in form_data or "q1" in form_data

    cache_key = (ws.profile.id, skill_id)
    quiz = request.app.state.quiz_cache.get(cache_key)
    if quiz is None or not has_answers:
        quiz = coach.generate_quiz(ws.profile, target_step)
        request.app.state.quiz_cache[cache_key] = quiz

    if not has_answers:
        ctx = build_quiz_context(
            request,
            quiz,
            profile_id=ws.profile.id,
            action_url=f"/learn/steps/{skill_id}/quiz",
            complete_url=f"/learn/steps/{skill_id}/complete",
            hx_target="#learn-main",
            hx_swap="outerHTML",
        )
        return templates.TemplateResponse(request, "partials/quiz.html", ctx)

    selected, all_correct = evaluate_quiz_submission(quiz, form_data)
    if all_correct:
        request.app.state.quiz_cache.pop(cache_key, None)
        apply_step_completion(store, graph, ws.profile.id, skill_id)
        if is_hx_request(request):
            return Response(status_code=200, headers={"HX-Redirect": "/learn"})
        return RedirectResponse(url="/learn", status_code=303)

    ctx = build_quiz_context(
        request,
        quiz,
        profile_id=ws.profile.id,
        action_url=f"/learn/steps/{skill_id}/quiz",
        complete_url=f"/learn/steps/{skill_id}/complete",
        hx_target="#learn-main",
        hx_swap="outerHTML",
        submitted=True,
        selected=selected,
    )
    return templates.TemplateResponse(request, "partials/quiz.html", ctx)


@router.post("/learn/steps/{skill_id}/complete")
def learn_complete_step(request: Request, skill_id: int) -> Response:
    """Mark a step completed, update progress, and advance to the next milestone."""
    ws, redir = _require_learn_workspace(request)
    if redir is not None:
        return redir
    assert ws is not None

    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    updated = apply_step_completion(store, graph, ws.profile.id, skill_id)
    request.app.state.quiz_cache.pop((ws.profile.id, skill_id), None)

    return redirect_or_hx(
        request,
        "/learn",
        "learn.html",
        build_learn_context(request, updated, flash_message="Milestone completed!"),
    )


@router.post("/learn/steps/{skill_id}/reopen")
def learn_reopen_step(request: Request, skill_id: int) -> Response:
    """Undo a completed step and return to it as an active milestone."""
    ws, redir = _require_learn_workspace(request)
    if redir is not None:
        return redir
    assert ws is not None

    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    updated = apply_step_reopen(store, graph, ws.profile.id, skill_id)
    node = graph.get(skill_id)
    skill_name = node.name if node else f"Skill #{skill_id}"

    return redirect_or_hx(
        request,
        "/learn",
        "learn.html",
        build_learn_context(
            request,
            updated,
            flash_message=f"Reopened {skill_name} — you can review or complete it again.",
        ),
    )


@router.post("/learn/ask")
def learn_ask_coach(request: Request, question: str = Form("")) -> Response:
    """Answer a learner's free-form question grounded in profile, current step, and taxonomy."""
    ws, redir = _require_learn_workspace(request)
    if redir is not None:
        return redir
    assert ws is not None

    coach: Coach = request.app.state.coach
    templates: Jinja2Templates = request.app.state.templates
    up_next = next((s for s in ws.steps if s.status == StepStatus.UP_NEXT), None)
    history: list[CoachAnswer] = request.app.state.ask_history.setdefault(ws.profile.id, [])

    try:
        answer = coach.ask(ws.profile, up_next, question)
    except InvalidInputError as exc:
        return templates.TemplateResponse(
            request,
            "partials/ask.html",
            {
                "request": request,
                "answer": None,
                "history": history,
                "error": str(exc),
                "question": question,
                "agent": coach.status(),
            },
        )

    history.insert(0, answer)
    del history[10:]

    return templates.TemplateResponse(
        request,
        "partials/ask.html",
        {
            "request": request,
            "answer": answer,
            "history": history,
            "error": "",
            "question": "",
            "agent": coach.status(),
        },
    )
