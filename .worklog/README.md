# Work log

Record the decisions that shaped your solution, and why you made them.

## About your build

| | |
|---|---|
| Stack you built in | Python 3.12 (FastAPI, Jinja2, HTMX, stdlib `sqlite3`, `httpx`, Pydantic v2) |
| Interface (API, CLI, UI, other) | Guided Onboarding Wizard (`/`) + Focused `/learn` Loop + `/manager` Workbench + JSON health/profile endpoints |
| Coding agent(s) and model(s) | Antigravity CLI with repo-local Atelier harness (`sentinel`, `oracle`, `architect`, `keymaker`) |
| LLM used in the agent feature | Google Gemini API (`gemini-2.5-flash`) with deterministic offline fallback |
| Extensions built, if any | Interactive SVG Skill Graph, Cross-Stack "Stack Bridge" Analogies, AI Micro-Verification Quizzes, In-Context Ask Coach, Live LLM Fault-Injection Bar |

## Decisions

### D1. Adopt repo-local Atelier spec-driven harness and specialist subagents
- **When:** day 1 | **Area:** agent setup
- **Choice:** Repo-local Atelier skills/agents in `.agents/`, `AGENTS.md`, `CONTEXT.md`, and `docs/specs/` driving `keymaker` TDD and `architect`/`oracle` reviews.
- **Why:** Keeps main context lean, enforces domain invariants before coding, and exposes the complete agent configuration in Git for review.
- **Commits:** `b53dc45`

### D2. Server-rendered HTML + HTMX + embedded SQLite (Go phase)
- **When:** day 1 | **Area:** architecture
- **Choice:** Built initial prototype with server-rendered templates + HTMX + local SQLite (later ported to Python in D9).
- **Why:** Eliminates separate JS build pipelines and keeps UI state consistent across replans.
- **Commits:** `b53dc45`

### D3. Level-aware ancestor gap resolution and progress-preserving topological diffing
- **When:** day 1 | **Area:** data & domain logic
- **Choice:** `Missing` / `LevelUp` / `Mastered` gap classification with recursive `parent_id` resolution, Kahn topological sort, completed-step preservation, and `PathDiff` audit summaries.
- **Why:** Ensures foundational parents precede dependent frameworks and explains mid-journey path shifts without losing completed work.
- **Commits:** `6fa16f0`

### D4. Embedded SQLite store with persisted path snapshots for replan diffing
- **When:** day 1 | **Area:** persistence
- **Choice:** Transactional SQLite repository (`profiles`, `profile_skills`, `goal_overrides`, `path_steps`, `path_events`) seeded with 3 realistic cross-stack personas.
- **Why:** Zero-setup local durability and atomic updates across profile, step progress, and diff history.
- **Commits:** `52035e2`

### D5. Custom HTTP Gemini client over vendor GenAI SDK
- **When:** day 1 | **Area:** agent integration
- **Choice:** Lean typed client sending `x-goog-api-key` header only, validating all returned skill IDs against `skills.json`.
- **Why:** Prevents API keys from leaking into URL errors and makes HTTP failure testing deterministic.
- **Commits:** `725d562`

### D6. Circuit-breaker transport, deterministic fallback coach, and live fault injection
- **When:** day 1 | **Area:** resilience
- **Choice:** Retry/backoff + `closed/open/half_open` circuit breaker + `503`/`429`/timeout/corrupt-JSON fault injector paired with `FallbackCoach`.
- **Why:** Guarantees uninterrupted UX during outages while surfacing honest degraded-mode telemetry (`AgentStatus`).
- **Commits:** `725d562`

### D7. Unified HTMX swap and server-rendered inline SVG skill graph
- **When:** day 1 | **Area:** interface
- **Choice:** Server-rendered HTMX partials and pure-backend Bezier `<svg>` layout with non-JS redirect fallback.
- **Why:** Eliminates DOM state drift across panels with zero frontend build tooling.
- **Commits:** `70123b0`, `a825ad3`

### D8. Wizard-first onboarding UX, `/learn` loop, Ask Coach, and `/manager` workbench
- **When:** day 2 | **Area:** product & interface
- **Context:** Full workbench overwhelmed new users; learners benefit from step-by-step onboarding and in-context Q&A.
- **Options considered:** Single dense dashboard; chat-only UI; 5-step guided wizard (`/start/1..5`) -> single-focus `/learn` loop with **Ask Coach** -> `/manager` full workbench.
- **Choice:** Wizard-first flow at `/` (cookie `sb_profile` for resume), focused `/learn` + `POST /learn/ask` with injection guard and taxonomy fallback, keeping full dashboard at `/manager`.
- **Why:** Makes the 5 core capabilities effortless to follow while preserving power-user and fault-injection controls in `/manager`.
- **Commits:** `c9a399e`

### D9. Port StackBridge to idiomatic Python (FastAPI + Jinja2 + `sqlite3` + `httpx`)
- **When:** day 2 | **Area:** architecture
- **Context:** Target submission stack is Python (`go-final` tag preserves the Go implementation in git history without rewriting commits).
- **Options considered:** Rewrite git history; keep both Go and Python in `main`; remove Go files in a new commit and rebuild cleanly in Python 3.12 with sync FastAPI, Jinja2, stdlib `sqlite3`, and `httpx`.
- **Choice:** Sync FastAPI + Jinja2 + HTMX + `sqlite3` + `httpx` + Pydantic v2, keeping full linear git history.
- **Why:** Keeps `main` 100% idiomatic Python while preserving git traceability (`go-final` tag + all `Decision:` trailers).
- **Agent's role:** Generated `tests/fixtures/parity.json` from Go before removing Go files, then scaffolded `pyproject.toml` and `src/stackbridge`.
- **Commits:** `9b85335`

### D10. Parity-fixture verification across Go-to-Python port
- **When:** day 2 | **Area:** testing
- **Context:** Porting the gap analyzer, topological sorter, and diff engine risked subtle ordering or edge-case drift.
- **Options considered:** Rewrite unit tests from memory; export deterministic JSON snapshots from `go-final` (`tests/fixtures/parity.json`) and assert exact Python parity.
- **Choice:** Exact snapshot parity suite (`tests/test_taxonomy_planner.py`) verifying 100 taxonomy nodes, 6 presets, 21 gap/path cases, and 3 multi-step completion sequences.
- **Why:** Guarantees zero behavioral regression in the functional core during the language migration.
- **Commits:** `6584c83`

### D11. `httpx` circuit-breaker transport, Pydantic v2 validation, and Ask Coach
- **When:** day 2 | **Area:** agent integration & resilience
- **Context:** Needed idiomatic Python LLM resilience, strict output schema validation, and in-context **Ask Coach** Q&A.
- **Options considered:** `google-genai` SDK; custom `httpx.BaseTransport` (retry/backoff, circuit breaker, fault injection) + Pydantic v2 models + `FallbackCoach`.
- **Choice:** Custom `httpx.BaseTransport` + Pydantic v2 + `Coach.ask` with 500-char validation, injection-hardened prompt, and taxonomy fallback.
- **Why:** Deterministic `MockTransport` testing, zero key leakage, and graceful degradation across all 100 `skills.json` nodes.
- **Commits:** `3e8c2bc`

### D12. Sync FastAPI + Jinja2 (`autoescape=True`) + HTMX for wizard, `/learn`, and `/manager`
- **When:** day 2 | **Area:** interface
- **Context:** Needed clean multi-step onboarding, focused `/learn` + Ask Coach Q&A, and power-user `/manager` workbench over sync `sqlite3`.
- **Options considered:** Async FastAPI + `aiosqlite`; sync FastAPI endpoints (`def`) with Jinja2 (`autoescape=True`) and HTMX partials.
- **Choice:** Sync FastAPI + Jinja2 + HTMX (`routes_wizard`, `routes_learn`, `routes_manager`, `routes_api`) with step-skipping guards and `303` non-JS fallback.
- **Why:** Matches single-connection SQLite locking safely, keeps XSS autoescaping enabled, and reuses one domain/planner core across both views.
- **Commits:** `c9a399e`
