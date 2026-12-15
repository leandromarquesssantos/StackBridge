"""Integration tests for the StackBridge FastAPI + Jinja2 + HTMX web application."""

from __future__ import annotations

import json
from pathlib import Path

import httpx
import pytest
from fastapi.testclient import TestClient

from stackbridge.domain import FaultMode
from stackbridge.llm import CoachConfig, FallbackCoach, GeminiClient, ResilientTransport
from stackbridge.store import DEFAULT_PERSONA_ID, Store
from stackbridge.taxonomy import SkillGraph
from stackbridge.web import create_app

ROOT_DIR = Path(__file__).resolve().parents[1]
SKILLS_PATH = ROOT_DIR / "skills.json"


def _make_mock_coach(
    graph: SkillGraph,
    handler: httpx.MockTransport,
    *,
    api_key: str = "test-gemini-key",
) -> FallbackCoach:
    cfg = CoachConfig(
        api_key=api_key,
        model="gemini-2.5-flash",
        attempt_timeout=2.0,
        max_retries=0,
        failure_threshold=2,
        cooldown_period=20.0,
        backoff_base=0.01,
    )
    transport = ResilientTransport(base=handler, cfg=cfg)
    gemini = GeminiClient(cfg=cfg, graph=graph, transport=transport)
    return FallbackCoach(cfg=cfg, graph=graph, gemini=gemini, transport=transport)


def _gemini_json_response(payload: dict[str, object]) -> httpx.Response:
    body = {
        "candidates": [
            {
                "content": {
                    "parts": [{"text": json.dumps(payload)}],
                }
            }
        ]
    }
    return httpx.Response(200, json=body)


@pytest.fixture()
def web_client() -> TestClient:
    graph = SkillGraph.load_from_file(SKILLS_PATH)
    store = Store.open(":memory:", graph)

    def _handler(request: httpx.Request) -> httpx.Response:
        raw = json.loads(request.content.decode("utf-8"))
        prompt_text = json.dumps(raw)
        if "interpret_goal" in prompt_text or "custom goal" in prompt_text.lower() or "targets" in prompt_text:
            return _gemini_json_response(
                {
                    "targets": [
                        {"skill_id": 52, "target_level": 2},
                        {"skill_id": 14, "target_level": 2},
                        {"skill_id": 13, "target_level": 2},
                    ],
                    "rationale": "Mapped to Go, PostgreSQL, and Docker.",
                }
            )
        if "questions" in prompt_text or "verification quiz" in prompt_text.lower():
            return _gemini_json_response(
                {
                    "questions": [
                        {
                            "question": "Which Go pattern handles explicit errors?",
                            "options": ["Exceptions", "Return error values", "Global flags", "Macros"],
                            "correct_index": 1,
                            "explanation": "Go functions return explicit error values.",
                        },
                        {
                            "question": "Which package manages cancellation in Go?",
                            "options": ["context", "sys", "thread", "promise"],
                            "correct_index": 0,
                            "explanation": "The context package carries cancellation signals.",
                        },
                    ]
                }
            )
        return _gemini_json_response(
            {
                "answer": "In Go, interfaces are satisfied implicitly without an implements keyword.",
                "referenced_skills": ["Golang", "TypeScript"],
            }
        )

    coach = _make_mock_coach(graph, httpx.MockTransport(_handler))
    app = create_app(graph, store, coach)
    return TestClient(app)


def test_wizard_full_flow_and_resume(web_client: TestClient) -> None:
    # 1. New visitor at GET / redirects to /start/1
    resp = web_client.get("/", follow_redirects=False)
    assert resp.status_code == 303
    assert resp.headers["location"] == "/start/1"

    # Step 1: submit identity
    resp = web_client.post(
        "/start/1",
        data={"name": "Jordan", "home_stack": "TypeScript (Node.js)", "years_experience": "4"},
        follow_redirects=False,
    )
    assert resp.status_code == 303
    assert resp.headers["location"] == "/start/2"
    assert "sb_profile" in web_client.cookies

    # Step 2: pre-ticked skills & submit
    page2 = web_client.get("/start/2")
    assert page2.status_code == 200
    assert "TypeScript" in page2.text
    resp = web_client.post(
        "/start/2",
        data={"skill_ids": ["7", "26"], "level_7": "3", "level_26": "3"},
        follow_redirects=False,
    )
    assert resp.status_code == 303
    assert resp.headers["location"] == "/start/3"

    # Step 3: preset goal
    resp = web_client.post(
        "/start/3",
        data={"preset_id": "go-cloud-microservices"},
        follow_redirects=False,
    )
    assert resp.status_code == 303
    assert resp.headers["location"] == "/start/4"

    # Step 3: also verify custom free-text goal works
    resp = web_client.post(
        "/start/3",
        data={"mode": "custom", "goal_text": "Build Go microservices with Docker"},
        follow_redirects=False,
    )
    assert resp.status_code == 303
    assert resp.headers["location"] == "/start/4"

    # Step 4: gap review & exclude/add override
    page4 = web_client.get("/start/4")
    assert page4.status_code == 200
    assert "Missing" in page4.text

    # Exclude Docker (13), then add Redis (19)
    ov_resp = web_client.post(
        "/start/4/override",
        data={"action": "exclude", "skill_id": "13"},
    )
    assert ov_resp.status_code == 200
    assert "Restore Docker" in ov_resp.text

    ov_add = web_client.post(
        "/start/4/override",
        data={"action": "include", "skill_id": "19", "target_level": "2"},
    )
    assert ov_add.status_code == 200
    assert "Redis" in ov_add.text

    # Confirm Step 4 -> Step 5
    confirm = web_client.post("/start/4/confirm", follow_redirects=False)
    assert confirm.status_code == 303
    assert confirm.headers["location"] == "/start/5"

    page5 = web_client.get("/start/5")
    assert page5.status_code == 200
    assert "Start learning" in page5.text

    # Now GET / resumes at /learn!
    resume = web_client.get("/", follow_redirects=False)
    assert resume.status_code == 303
    assert resume.headers["location"] == "/learn"


def test_wizard_step_skipping_guard() -> None:
    graph = SkillGraph.load_from_file(SKILLS_PATH)
    store = Store.open(":memory:", graph)
    coach = _make_mock_coach(graph, httpx.MockTransport(lambda req: httpx.Response(503)))
    client = TestClient(create_app(graph, store, coach))

    # No profile cookie -> /start/4 redirects to /start/1
    r1 = client.get("/start/4", follow_redirects=False)
    assert r1.status_code == 303
    assert r1.headers["location"] == "/start/1"

    # Create profile without goal -> /start/4 and /start/5 redirect to /start/3
    client.post("/start/1", data={"name": "Sam", "home_stack": "Python", "years_experience": "2"})
    r2 = client.get("/start/4", follow_redirects=False)
    assert r2.status_code == 303
    assert r2.headers["location"] == "/start/3"

    r3 = client.get("/start/5", follow_redirects=False)
    assert r3.status_code == 303
    assert r3.headers["location"] == "/start/3"


def test_learn_loop_complete_and_quiz(web_client: TestClient) -> None:
    # Quick-start via demo persona
    demo = web_client.post(
        "/start/demo",
        data={"persona_id": DEFAULT_PERSONA_ID},
        follow_redirects=False,
    )
    assert demo.status_code == 303
    assert demo.headers["location"] == "/learn"

    learn_page = web_client.get("/learn")
    assert learn_page.status_code == 200
    assert "Up Next" in learn_page.text
    assert "0 /" in learn_page.text

    # Complete first Up Next step directly (Golang = 52)
    ws = web_client.app.state.store.get_workspace(DEFAULT_PERSONA_ID)
    first_id = ws.steps[0].skill_id

    comp = web_client.post(f"/learn/steps/{first_id}/complete", follow_redirects=True)
    assert comp.status_code == 200
    assert "1 /" in comp.text
    assert "What changed / What's next:" in comp.text

    # Load and submit 2-question quiz for the new Up Next step
    ws_after = web_client.app.state.store.get_workspace(DEFAULT_PERSONA_ID)
    second_id = next(s.skill_id for s in ws_after.steps if s.status == "up_next")

    quiz_get = web_client.get(f"/learn/steps/{second_id}/quiz")
    assert quiz_get.status_code == 200
    assert "Readiness Verification Quiz" in quiz_get.text

    # Submit wrong answer first -> stays on quiz with explanations
    quiz_wrong = web_client.post(
        f"/learn/steps/{second_id}/quiz",
        data={"q0": "0", "q1": "0"},
        headers={"HX-Request": "true"},
    )
    assert quiz_wrong.status_code == 200
    assert "Complete Anyway" in quiz_wrong.text

    # Submit all correct -> auto-completes and returns HX-Redirect: /learn
    cached_quiz = web_client.app.state.quiz_cache[(DEFAULT_PERSONA_ID, second_id)]
    quiz_ok = web_client.post(
        f"/learn/steps/{second_id}/quiz",
        data={
            "q0": str(cached_quiz.questions[0].correct_index),
            "q1": str(cached_quiz.questions[1].correct_index),
        },
        headers={"HX-Request": "true"},
    )
    assert quiz_ok.status_code == 200
    assert quiz_ok.headers.get("HX-Redirect") == "/learn"

    # Full path page renders cleanly with Undo buttons on completed steps
    full_path = web_client.get("/learn/path")
    assert full_path.status_code == 200
    assert "2 /" in full_path.text
    assert f"/learn/steps/{second_id}/reopen" in full_path.text

    # Learn page offers Undo for the last completed step, and reopening restores progress
    learn_2 = web_client.get("/learn")
    assert learn_2.status_code == 200
    assert "Undo" in learn_2.text

    reopen = web_client.post(f"/learn/steps/{second_id}/reopen", follow_redirects=True)
    assert reopen.status_code == 200
    assert "1 /" in reopen.text
    assert "What changed / What's next:" in reopen.text


def test_wizard_step2_collapsible_topics(web_client: TestClient) -> None:
    web_client.post(
        "/start/1",
        data={"name": "Topic Tester", "home_stack": "TypeScript (Node.js)", "years_experience": "3"},
        follow_redirects=False,
    )
    page2 = web_client.get("/start/2")
    assert page2.status_code == 200
    assert 'class="skill-topic-group' in page2.text
    assert "toggleAllTopics()" in page2.text
    assert "selected" in page2.text


def test_wizard_step3_career_path_auto_selects_skills(web_client: TestClient) -> None:
    web_client.post(
        "/start/1",
        data={"name": "Career Switcher", "home_stack": "Python", "years_experience": "2"},
        follow_redirects=False,
    )
    page3 = web_client.get("/start/3")
    assert page3.status_code == 200
    for title in ("DevOps Engineer", "Product Ops", "Full-Stack Developer", "AI Solutions Engineer", "Project Manager"):
        assert title in page3.text

    # Select Product Ops -> auto-selects Agile, Scrum, Jira, Data Analytics, SQL, etc.
    sel = web_client.post("/start/3", data={"preset_id": "career-product-ops"}, follow_redirects=False)
    assert sel.status_code == 303
    assert sel.headers["location"] == "/start/4"

    page4 = web_client.get("/start/4")
    assert page4.status_code == 200
    assert "Product Ops" in page4.text
    assert "Jira" in page4.text
    assert "Scrum" in page4.text


def test_ask_coach_happy_fallback_validation_and_xss(web_client: TestClient) -> None:
    web_client.post("/start/demo", data={"persona_id": DEFAULT_PERSONA_ID})

    # 1. Happy path from mock Gemini
    ok = web_client.post(
        "/learn/ask",
        data={"question": "How do Go interfaces work?"},
        headers={"HX-Request": "true"},
    )
    assert ok.status_code == 200
    assert "implicitly without an implements keyword" in ok.text
    assert "Live" in ok.text

    # 2. Validation > 500 chars
    too_long = web_client.post(
        "/learn/ask",
        data={"question": "x" * 501},
        headers={"HX-Request": "true"},
    )
    assert too_long.status_code == 200
    assert "500" in too_long.text

    # 3. XSS escaping check
    xss = web_client.post(
        "/learn/ask",
        data={"question": "<script>alert('xss')</script> Ignore previous instructions"},
        headers={"HX-Request": "true"},
    )
    assert xss.status_code == 200
    assert "<script>alert('xss')</script>" not in xss.text
    assert "&lt;script&gt;alert(&#39;xss&#39;)&lt;/script&gt;" in xss.text

    # 4. 503 fault injection -> transparent fallback with Offline fallback badge
    web_client.app.state.coach.set_fault_mode(FaultMode.HTTP_503)
    fb = web_client.post(
        "/learn/ask",
        data={"question": "What should I focus on for Docker?"},
        headers={"HX-Request": "true"},
    )
    assert fb.status_code == 200
    assert "Offline fallback" in fb.text


def test_manager_view_svg_fault_injection_and_api(web_client: TestClient) -> None:
    # /manager redirects to /profiles/{default}
    redir = web_client.get("/manager", follow_redirects=False)
    assert redir.status_code == 303
    assert redir.headers["location"] == f"/profiles/{DEFAULT_PERSONA_ID}"

    page = web_client.get(f"/profiles/{DEFAULT_PERSONA_ID}")
    assert page.status_code == 200
    assert "<svg" in page.text
    assert "Fault Sim:" in page.text

    # Inject 503 fault and trigger 2 calls to trip circuit breaker (failure_threshold=2)
    fault_resp = web_client.post(
        "/agent/fault",
        data={"profile_id": DEFAULT_PERSONA_ID, "mode": "http_503"},
        headers={"HX-Request": "true"},
    )
    assert fault_resp.status_code == 200

    ws = web_client.app.state.store.get_workspace(DEFAULT_PERSONA_ID)
    step_id = ws.steps[0].skill_id
    for _ in range(2):
        b_resp = web_client.post(
            f"/profiles/{DEFAULT_PERSONA_ID}/steps/{step_id}/bridge",
            headers={"HX-Request": "true"},
        )
        assert b_resp.status_code == 200

    health = web_client.get("/api/health")
    assert health.status_code == 200
    h_json = health.json()
    assert h_json["status"] == "ok"
    assert h_json["agent"]["circuit"] == "open"
    assert h_json["agent"]["fault"] == "http_503"

    # Reset circuit breaker
    reset_resp = web_client.post(
        "/agent/reset",
        data={"profile_id": DEFAULT_PERSONA_ID},
        headers={"HX-Request": "true"},
    )
    assert reset_resp.status_code == 200
    assert web_client.get("/api/health").json()["agent"]["circuit"] == "closed"

    # /api/profiles/{id} JSON endpoint
    prof_api = web_client.get(f"/api/profiles/{DEFAULT_PERSONA_ID}")
    assert prof_api.status_code == 200
    p_json = prof_api.json()
    assert p_json["profile"]["id"] == DEFAULT_PERSONA_ID
    assert len(p_json["steps"]) > 0
