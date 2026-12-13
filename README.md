# StackBridge

**Built in: Python 3.12** (FastAPI, Jinja2, HTMX, stdlib `sqlite3`, `httpx`, Pydantic v2).

StackBridge builds adaptive, cross-stack learning paths over Proxify's `skills.json` taxonomy. It guides learners through a 5-step onboarding wizard into a focused learning loop with an in-context **Ask Coach**, while keeping a full `/manager` workbench for power-user controls and live LLM fault injection.

## Run it locally

Requirements: Python 3.12+.

```powershell
python -m venv .venv
.\.venv\Scripts\python.exe -m pip install -e ".[dev]"
.\.venv\Scripts\python.exe -m stackbridge --port 8090
# open http://localhost:8090
```

| Setting | Env var | CLI flag | Default |
|---|---|---|---|
| Port | `PORT` | `--port` | `8080` |
| SQLite file | `DB_PATH` | `--db` | `stackbridge.db` |
| Taxonomy | `SKILLS_PATH` | `--skills` | `skills.json` |
| Gemini key (optional) | `GEMINI_API_KEY` | env only | unset |
| Gemini model | `GEMINI_MODEL` | env only | `gemini-2.5-flash` |

`GEMINI_API_KEY` is read from the environment only, sent solely via the `x-goog-api-key` request header (never in URLs), and scrubbed from errors/logs. Without a key, StackBridge boots and runs cleanly using its deterministic offline coach.

```powershell
.\.venv\Scripts\python.exe -m ruff check src tests
.\.venv\Scripts\python.exe -m pytest
```

## The five core capabilities

| Capability | Where to see it |
|---|---|
| **Skill profile** | **Wizard Steps 1–2** (`/start/1`, `/start/2`): enter name, home stack, years, and tick owned skills with `Beginner`/`Intermediate`/`Advanced` levels (or 1-click **Try a demo learner**). |
| **Gap analysis** | **Wizard Step 4** (`/start/4`) & `/manager`: classifies `Missing`, `Level-Up`, and `Mastered` skills across `skills.json`, pulling in `parent_id` prerequisites with `+ Add` / `Remove` overrides. |
| **Learning path** | **Wizard Step 5** (`/start/5`) & `/learn/path`: topologically ordered steps (parents before children) with estimated hours, milestone tasks, and **Stack Bridge** analogies from your owned skills. |
| **Progress check** | **Focused Learning Loop** (`/learn`): single `Up Next` step card, 2-question readiness quiz or `Mark Complete`, live progress bar, and a **Path Change** diff banner when the path changes. |
| **Agent feature** | **Gemini Coach & Ask Coach** (`/start/3`, `/learn`, `/manager`): maps free-text goals, generates Stack-Bridge analogies & quizzes, answers `/learn/ask` questions, and degrades cleanly on failure. |

**Extensions:** Guided Onboarding Wizard (`/`), In-Context **Ask Coach** Q&A, Interactive SVG Skill Graph (`/manager`), Stack-Bridge Cross-Stack Analogies, AI Micro-Verification Quizzes, and Live LLM Fault-Injection Bar.

## Resilience of the agent feature

Every Gemini call flows through `ResilientTransport` (`src/stackbridge/llm/transport.py`):
- per-attempt timeout and exponential-backoff retry on `429`/`5xx`/network errors,
- thread-safe circuit breaker (`closed -> open -> half_open -> closed`),
- `FallbackCoach` returning taxonomy-grounded guidance, quizzes, and Ask Coach answers so the UI never breaks,
- Pydantic v2 schema validation dropping any hallucinated skill IDs outside `skills.json`.

In **Manager view** (`/manager`), the top bar surfaces live telemetry (`source`, `circuit`, `fault`, `last_error`) and lets you inject `503`, `429`, `timeout`, or `corrupt_json` outages even without an API key.

## 3-minute demo script

1. **Onboarding Wizard** (`0:00`): open `/` (`/start/1`), enter profile + home stack, tick/adjust skills on Step 2, enter a free-text goal on Step 3, add/remove a skill in Step 4 Gap Review, and build the path in Step 5.
2. **Focused Learning + Ask Coach** (`1:05`): on `/learn`, review the `Up Next` Stack Bridge card, ask the coach *"Why do I need SQL before PostgreSQL?"*, then pass the 2-question quiz to complete the step and unlock the next one.
3. **Manager View + Path Diff + Fault Injection** (`1:55`): click **Manager view** in the footer (`/manager`) to show the live SVG skill graph and Path Change banner; click **Simulate 503**, trigger **Coach with Gemini**, watch the circuit breaker + seamless offline fallback, then click **Reset Circuit**.

## Layout

```
src/stackbridge/
  domain.py          pure dataclasses, enums, domain errors
  taxonomy/          skills.json graph, presets, home-stack defaults, SVG layout
  planner.py         gap analysis, topological sort, progress-preserving PathDiff
  store.py           thread-safe stdlib sqlite3 repository + 3 seeded personas
  llm/               httpx ResilientTransport, Pydantic GeminiClient, FallbackCoach, Ask Coach
  web/               sync FastAPI routes (wizard, learn, manager, api) + Jinja2/HTMX templates
  __main__.py        CLI entrypoint (python -m stackbridge)
```

Decisions `D1`–`D12` and their commits are in [.worklog/README.md](.worklog/README.md) (the earlier Go implementation is preserved at git tag `go-final`). Atelier skills and subagent specs live in `.agents/`, `AGENTS.md`, `CONTEXT.md`, and `docs/specs/`.
