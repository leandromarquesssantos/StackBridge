# StackBridge

**Build in: Go** (Go 1.22+ standard library, `html/template`, HTMX, pure-Go SQLite).

StackBridge builds adaptive learning paths for developers moving into an unfamiliar stack. It reads the Proxify `skills.json` taxonomy, finds what's missing (including prerequisite skills), orders a learning path, tracks progress, and uses a Gemini-powered coach that **keeps working when the LLM fails**.

## Run it locally

Requirements: Go 1.22+. No C compiler, no Node.js.

```bash
go run ./cmd/stackbridge
# open http://localhost:8080
```

| Setting | Env var | Flag | Default |
|---|---|---|---|
| Port | `PORT` | `-port` | `8080` |
| SQLite file | `DB_PATH` | `-db` | `stackbridge.db` |
| Taxonomy | `SKILLS_PATH` | `-skills` | `skills.json` |
| Gemini key (optional) | `GEMINI_API_KEY` | env only | unset |
| Gemini model | `GEMINI_MODEL` | env only | `gemini-2.5-flash` |

The key is read from the environment only, sent in a request header (never in the URL), and never logged or stored. Without a key the app still runs and uses a deterministic offline coach.

```bash
go vet ./...
go test ./...
```

## The five core capabilities

| Capability | Where to see it |
|---|---|
| Skill profile | Three seeded personas plus **+ New Learner**. Skills have level and years; the goal is a preset or free text. |
| Gap analysis | Missing / Level-up / Mastered, with `parent_id` prerequisites pulled in. Add or remove skills from the goal at any time. |
| Learning path | Topologically ordered steps (parents before children) with hours, a milestone task and a "Stack Bridge" analogy from your own skills. |
| Progress check | Complete a step by quiz or button. The next step unlocks, and a **Path Change** banner shows what was preserved, added, removed and what is next. |
| Agent feature | Gemini maps free-text goals, writes bridge coaching and generates 2-question quizzes. See resilience below. |

Extensions: live SVG skill graph, Stack Bridge cross-stack analogies, AI micro-verification quiz, live LLM fault injection.

## Resilience of the agent feature

Every Gemini call goes through `ResilientTransport` (`internal/llm/transport.go`):

- per-attempt timeout and exponential-backoff retry on `429`/`5xx`/network errors
- circuit breaker: `closed → open → half_open → closed`
- `FallbackCoach` returns deterministic coaching and quizzes, so the UI never breaks
- model output is validated against `skills.json`; hallucinated skill IDs are dropped

The top bar shows the live state (source, circuit, fault, last error). Use the fault buttons (503, 429, timeout, corrupt JSON) to simulate outages; they work even with no API key.

## 3-minute demo script

1. **Profile** (0:00): open Alex Rivera (TypeScript → Go); show skills and the goal.
2. **Gap + graph** (0:30): show the gap counts and the SVG graph; exclude one skill and add another.
3. **Path** (1:00): walk the ordered steps and a Stack Bridge card.
4. **Progress** (1:25): take the quiz and complete the step; the next one unlocks. Switch the goal and show the Path Change banner with preserved progress.
5. **Agent + failure** (2:00): enter a free-text goal; click *Simulate 503*, then *Coach*; show the circuit open and the fallback answer; click *Reset circuit*.

## Layout

```
cmd/stackbridge     entrypoint, config, graceful shutdown
internal/domain     pure types
internal/taxonomy   skills.json graph, presets, SVG layout
internal/planner    gap analysis, topological path, path diff (pure)
internal/store      SQLite persistence, demo personas
internal/llm        Gemini client, resilient transport, fallback coach
internal/web        HTTP handlers, HTMX templates
```

Decisions and their commits are in [.worklog/README.md](.worklog/README.md). Agent setup (Atelier skills and subagents) is in `.agents/`, `AGENTS.md`, `CONTEXT.md` and `docs/specs/`.
