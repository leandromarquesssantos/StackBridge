"""JSON health and profile inspection API routes."""

from __future__ import annotations

from dataclasses import asdict
from typing import Any

from fastapi import APIRouter, Request

from stackbridge.planner import analyze_gaps
from stackbridge.store import Store
from stackbridge.taxonomy.graph import SkillGraph
from stackbridge.web.app import get_workspace_or_404

router = APIRouter()


@router.get("/api/health")
def api_health(request: Request) -> dict[str, Any]:
    """Return service health, taxonomy count, and scrubbed LLM agent telemetry."""
    graph: SkillGraph = request.app.state.graph
    coach = request.app.state.coach
    return {
        "status": "ok",
        "skills_count": len(graph.all()),
        "agent": asdict(coach.status()),
    }


@router.get("/api/profiles/{profile_id}")
def api_profile_detail(request: Request, profile_id: str) -> dict[str, Any]:
    """Return full JSON representation of a learner profile, gap report, and path steps."""
    store: Store = request.app.state.store
    graph: SkillGraph = request.app.state.graph
    coach = request.app.state.coach
    ws = get_workspace_or_404(store, profile_id)
    report = analyze_gaps(graph, ws.profile)
    return {
        "profile": asdict(ws.profile),
        "gaps": asdict(report),
        "steps": [asdict(s) for s in ws.steps],
        "last_diff": asdict(ws.last_diff) if ws.last_diff is not None else None,
        "agent": asdict(coach.status()),
    }
