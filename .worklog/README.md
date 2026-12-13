# Work log

Record the decisions that shaped your solution, and why you made them.

## About your build

| | |
|---|---|
| Stack you built in | Go (stdlib `net/http`, `html/template`, pure-Go SQLite `modernc.org/sqlite`) |
| Interface (API, CLI, UI, other) | Server-rendered Web UI (HTMX + SVG graph) + JSON health/telemetry endpoints |
| Coding agent(s) and model(s) | Antigravity CLI (Gemini 4 Carbon) with repo-local Atelier harness (`sentinel`, `oracle`, `architect`, `keymaker`) |
| LLM used in the agent feature | Google Gemini API (`gemini-2.5-flash`) with deterministic offline fallback |
| Extensions built, if any | Interactive SVG Skill Graph, Cross-Stack "Stack Bridge" Analogies, AI Micro-Verification Quizzes, Live LLM Fault-Injection Bar |

## Decisions

### D1. Adopt repo-local Atelier spec-driven harness and specialist subagents

- **When:** day 1
- **Area:** agent setup
- **Context:** Building a multi-layer system in an unfamiliar stack under time pressure risks ad-hoc agent edits, context bloat, and unverified edge cases.
- **Options considered:** Unstructured single-thread prompting; global machine-only harness config; repo-local Atelier (`martinffx/atelier`) spec workflow with `CONTEXT.md`, `plan.json`, and read/write-separated subagents.
- **Choice:** Repo-local Atelier skills/agents in `.agents/`, `AGENTS.md`, `CONTEXT.md`, and `docs/specs/` driving `keymaker` TDD implementation and `architect`/`oracle` reviews.
- **Why:** Keeps main context lean, enforces domain invariants before coding, and exposes the complete agent configuration in Git for review without modifying global machine settings.
- **Agent's role:** Researched Atelier's Antigravity integration, structured `CONTEXT.md` and `plan.json`, and configured role-restricted subagents.
- **Commits:** `b53dc45`
- **Looking back:** Upfront spec setup added one bootstrap commit but prevented domain drift across packages.

---

### D2. Pure-Go stdlib HTTP + HTMX + CGO-free SQLite architecture

- **When:** day 1
- **Area:** architecture
- **Context:** Needed an interactive UI easy to showcase in a 3-minute demo while keeping the repository authentically and idiomatically Go across Windows, macOS, and Linux.
- **Options considered:** Go JSON API + separate React/TypeScript SPA; CGO SQLite (`mattn/go-sqlite3`) + web framework; Go 1.22+ `net/http` + `html/template` + HTMX + pure-Go `modernc.org/sqlite`.
- **Choice:** Pure Go `net/http` + embedded `html/template` + HTMX + `modernc.org/sqlite` (`CGO_ENABLED=0` compatible).
- **Why:** Eliminates Node/npm and C-compiler toolchains so `go run ./cmd/stackbridge` works out of the box anywhere, and keeps 95%+ of code in idiomatic Go. Trade-off: HTML partial design requires clean server endpoints.
- **Agent's role:** Checked local Go 1.27 environment (no `gcc` installed), recommended CGO-free SQLite and stdlib ServeMux, and laid out functional-core vs imperative-shell boundaries.
- **Commits:** `b53dc45`
- **Looking back:** Avoiding CGO and a separate JS build step kept tests fast and deployment single-binary simple.

---

### D3. Level-aware ancestor gap resolution and progress-preserving topological diffing

- **When:** day 1
- **Area:** data & domain logic
- **Context:** `skills.json` only encodes `id`, `name`, and `parent_id`. A flat set difference misses foundational parent skills, partial proficiency gaps, and loses context when goals change mid-path.
- **Options considered:** Binary known/unknown skill diff regenerated from scratch; level-aware (`Beginner`/`Intermediate`/`Advanced`) recursive `parent_id` resolution + Kahn topological sort preserving completed steps and emitting a `PathDiff`.
- **Choice:** Level-aware ancestor gap analysis (`Missing`, `LevelUp`, `Mastered`) paired with a progress-preserving topological planner and `PathDiff` audit summary.
- **Why:** Ensures parents precede dependent frameworks (e.g. `SQL` before `PostgreSQL`), distinguishes level-ups from brand-new skills, and explains mid-journey path shifts without losing completed work.
- **Agent's role:** Keymaker implemented `internal/domain`, `internal/taxonomy` (including zero-overlap SVG layout), and `internal/planner` with table-driven unit tests against `skills.json`.
- **Commits:** pending
- **Looking back:** Keeping `planner` a pure functional core with zero I/O made edge-case testing fast and deterministic.
