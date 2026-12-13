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
- **Commits:** `6fa16f0`
- **Looking back:** Keeping `planner` a pure functional core with zero I/O made edge-case testing fast and deterministic.

---

### D4. Embedded pure-Go SQLite store with persisted path snapshots for replan diffing

- **When:** day 1
- **Area:** persistence
- **Context:** Needed durable storage for profiles, owned skills, manual gap overrides, step progress, and path-change history without requiring Docker, Postgres, or CGO on evaluator machines.
- **Options considered:** In-memory map lost on restart; flat JSON file prone to concurrent write races; embedded pure-Go SQLite (`modernc.org/sqlite`) with WAL mode, relational tables, and `path_events` snapshots.
- **Choice:** Transactional SQLite repository (`internal/store`) using `modernc.org/sqlite` (`CGO_ENABLED=0`) seeded automatically with three realistic cross-stack personas.
- **Why:** Single-file local durability, atomic transactions across profile/override/step updates, and instant demo onboarding via seeded personas. Trade-off: serialized writer (`MaxOpenConns(1)`), ideal for local single-node usage.
- **Agent's role:** Keymaker implemented `sqlite.go`, `seed.go`, and table-driven tests across `:memory:` and temp-file databases, verifying taxonomy integrity and Windows file-handle cleanup.
- **Commits:** `52035e2`
- **Looking back:** Storing `path_events` directly alongside `path_steps` made mid-journey replan history survive restarts cleanly.

---

### D5. Custom stdlib `net/http` Gemini client over vendor GenAI SDK

- **When:** day 1
- **Area:** agent integration
- **Context:** Needed structured JSON calls to `gemini-2.5-flash` while keeping Go idiomaticity transparent and avoiding transitive dependency bloat.
- **Options considered:** Official `google.golang.org/genai` SDK (~30 transitive packages); lean typed client over Go stdlib `net/http` with header-only auth (`x-goog-api-key`) and `responseMimeType: "application/json"`.
- **Choice:** Custom stdlib `net/http` client in `internal/llm/gemini.go` validating every returned skill ID against `skills.json`.
- **Why:** Keeps `go.mod` minimal, prevents API keys from leaking into `*url.Error` strings, and makes HTTP failure testing deterministic via `httptest.NewServer`. Trade-off: manual request/response structs.
- **Agent's role:** Keymaker built `GeminiClient` with taxonomy-bound schema validation and secret-redaction checks.
- **Commits:** `725d562`
- **Looking back:** Stdlib `net/http` gave direct control over per-attempt context timeouts and transport hooks.

---

### D6. Circuit-breaker `RoundTripper`, deterministic fallback coach, and live fault injection

- **When:** day 1
- **Area:** resilience
- **Context:** LLM calls fail in production (`429`, `503`, timeouts, malformed JSON, missing keys), and evaluators explicitly test how the agent feature behaves when calls fail.
- **Options considered:** Surface an error toast blocking coaching actions; wrap `GeminiClient` in a retry + circuit-breaker `http.RoundTripper` and `FallbackCoach` decorator with UI-controllable fault injection.
- **Choice:** `ResilientTransport` (exponential backoff retry + `closed/open/half_open` circuit breaker + `503`/`429`/timeout/corrupt-JSON injector) paired with `FallbackCoach`.
- **Why:** Guarantees uninterrupted UX during outages while surfacing honest degraded-mode telemetry (`AgentStatus`) on screen.
- **Agent's role:** Keymaker implemented `transport.go`, `fallback.go`, and table-driven `httptest` tests across all fault modes and all 100 `skills.json` nodes.
- **Commits:** `725d562`
- **Looking back:** Running fault injection through `ResilientTransport` even without an API key makes failure demos reproducible anywhere.

---

### D7. Unified HTMX `#workspace` swap and server-rendered inline SVG skill graph

- **When:** day 1
- **Area:** interface
- **Context:** Completing steps, editing profile skills, changing overrides, or tripping LLM faults mutates multiple UI regions at once (SVG graph, gap counts, path diff banner, step cards, telemetry bar).
- **Options considered:** Client-side JS SPA state store + D3/Cytoscape graph bundle; fine-grained out-of-band HTMX swaps risking stale widgets; unified server-rendered `#workspace` HTMX swap with pure-Go `<svg>` layout and `303 See Other` progressive-enhancement fallback.
- **Choice:** Unified `#workspace` HTMX partial swap + dedicated inline `#quiz-slot-{id}` partials + pure-Go Bezier `<svg>` rendering.
- **Why:** Eliminates DOM state drift across panels while keeping zero frontend build tooling and fast sub-10ms Go template renders.
- **Agent's role:** Keymaker implemented `internal/web`, embedded HTML templates, `cmd/stackbridge`, and end-to-end `httptest` integration tests.
- **Commits:** `70123b0`
- **Looking back:** Unified server rendering kept every panel consistent across replans and fault-injection transitions.

---

## Anything else

- The final two review subagents (`architect`, `oracle`) hit a provider quota limit, so the closing review was done directly: `go vet`, `go test ./...`, a secret/personal-data scan and a live smoke test with an injected 503 (fallback served, error shown in the telemetry bar).
- Not tested against the live Gemini API (no key was used during development); the live path is covered by `httptest` servers only.
