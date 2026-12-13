# StackBridge — Agent Engineering Guidelines

## Mission & Constraints

StackBridge builds adaptive, cross-stack learning paths over `skills.json` for developers moving into an unfamiliar stack, featuring a guided onboarding wizard, focused `/learn` loop with **Ask Coach**, and a full `/manager` workbench.

1. **Idiomatic Python 3.12+:** Sync FastAPI + Jinja2 (autoescape enabled) + HTMX, stdlib `sqlite3`, `httpx`, `pydantic` v2 at external boundaries, `dataclasses` + `StrEnum`/`IntEnum` in the domain core.
2. **Functional Core, Imperative Shell:**
   - Pure domain & graph algorithms live in `src/stackbridge/domain.py`, `taxonomy/`, and `planner.py` (zero SQL, HTTP, or LLM I/O).
   - I/O adapters live in `store.py`, `llm/`, and `web/`.
3. **Zero Secrets Anywhere:** Read `GEMINI_API_KEY` solely from environment variables at runtime. Never hardcode, persist, or log keys/headers. The app must boot and work cleanly even when `GEMINI_API_KEY` is unset.
4. **Resilient Agent UX:** Every Gemini call passes through `ResilientTransport` (per-attempt timeout, exponential backoff retry, circuit breaker, fault injection) and `FallbackCoach` so LLM outages never break user workflows.
5. **Worklog & Git Traceability:**
   - Log architectural decisions (`D1`, `D2`, …) in `.worklog/README.md` in the same or earlier commit as the code implementing them.
   - Keep `.worklog/README.md` under 200 lines total with zero personal names, emails, paths, or account IDs.
   - End every commit implementing a decision with git trailer lines (`Decision: D1`).
   - Never squash, rebase, or force-push git history.

## Verification Gates

Before marking any task complete:
- `.venv\Scripts\python.exe -m ruff check src tests`
- `.venv\Scripts\python.exe -m pytest`

## Agent skills

### Planning and implementation

Use `atelier-orchestrator` at the start of development work. It selects an Inline Plan for bounded
changes or a Spec-backed Plan when durable design and coordination artifacts are warranted.

### Subagents

Delegate subagent work as the Delegation section of `atelier-orchestrator` describes. Once the
design is settled, implementation goes to Keymaker through `code-subagents`.

### Issue tracking

Read `docs/agents/issue-tracker.md` when issue tracking is relevant. It defines this repository's
tracker workflow; `plan.json` remains authoritative for Spec-backed task details and dependencies.

### Domain documentation

Read `docs/agents/domain.md` before working in a domain area. It defines how to locate and use this
repository's context documents and ADRs.
