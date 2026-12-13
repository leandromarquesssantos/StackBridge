# StackBridge — Technical Design Specification

## 1. Problem & Goals

Developers moving into an unfamiliar technology stack need more than a flat tutorial list: they need to see how their existing strengths transfer, which foundational prerequisites from `skills.json` are missing, what order to learn them in, how progress adapts when requirements shift, and coaching that remains reliable even when an upstream LLM fails.

### Five Core Capabilities + Extensions
1. **Skill Profile**: Manage skills (`skills.json`), proficiency levels (`Beginner`, `Intermediate`, `Advanced`), years of experience, and goal (Role/Stack preset or free-text goal), plus 1-click realistic demo personas.
2. **Gap Analysis**: Compute `Missing`, `LevelUp`, and `Mastered` skills across `skills.json` including recursive `parent_id` prerequisites, with interactive `+ Add Skill` and `Remove / Restore` overrides.
3. **Learning Path**: Topologically sorted, dependency-aware roadmap where parents precede children, enriched with estimated effort, milestone exercises, and cross-stack **Stack Bridge** analogies.
4. **Progress Check & Path Diffing**: Track `Completed`, `Up Next`, and `Pending` steps; support direct completion or **2-question Micro-Verification Quiz**; preserve completed steps when the path changes and surface a clear **Path Change Impact (`PathDiff`)** summary.
5. **Agent Feature & Failure Resilience**: Google Gemini (`gemini-2.5-flash`) over stdlib `net/http` powers free-text goal mapping, personalized Stack-Bridge coaching, and micro-quizzes—protected by `ResilientTransport` (timeout, retry/backoff, circuit breaker, live fault injection) and `FallbackCoach`.
6. **Visual Skill Graph Extension**: Pure-Go server-rendered SVG DAG/tree highlighting mastered, level-up, missing, and active up-next nodes in real time.

## 2. Package Architecture

- `internal/domain`: Pure domain types, enums, sentinel errors, and interfaces.
- `internal/taxonomy`: Parses `skills.json`, validates graph integrity, indexes parent/child chains, provides curated Role/Stack presets, deterministic text-to-skill matching, and computes clean SVG node/edge coordinates for active subgraphs.
- `internal/planner`:
  - `AnalyzeGaps(tax, profile) GapReport`: Merges goal targets + ancestor prerequisites (at minimum `Beginner` or `TargetLevel-1`) + manual overrides; classifies gaps.
  - `BuildPath(tax, profile, report, prevSteps) ([]PathStep, PathDiff)`: Performs deterministic Kahn topological sort (ordered by tree depth, gap severity, and skill ID tie-break), carries over completed status, assigns `up_next` to the first incomplete step whose prerequisites are satisfied, and computes `PathDiff`.
- `internal/store`: Pure-Go SQLite (`modernc.org/sqlite`) repository with schema migrations, WAL mode, JSON/relational persistence of profiles, skills, goal overrides, steps, last `PathDiff`, cached `BridgeGuide` entries, and 3 seeded demo personas.
- `internal/llm`:
  - `ResilientTransport`: `http.RoundTripper` implementing fault injection (`none`, `http_503`, `http_429`, `timeout`, `corrupt_json`), per-attempt timeout, exponential backoff retries on `429`/`5xx`, and a thread-safe Circuit Breaker (`closed` $\rightarrow$ `open` after 2 consecutive failures $\rightarrow$ `half_open` after cooldown).
  - `GeminiClient`: Calls `POST /v1beta/models/{model}:generateContent` with `responseMimeType: "application/json"`, validates output strictly against `taxonomy`, and never logs API keys.
  - `FallbackCoach`: Wraps `GeminiClient` and falls back deterministically using taxonomy relationships and stack-family analogy templates, returning `AgentMeta` (`Source`, `CircuitState`, `FaultMode`, `DegradedReason`, `LatencyMs`).
- `internal/web`: Go 1.22+ `http.ServeMux`, embedded HTML templates (`html/template`), HTMX partial updates, interactive SVG graph, quiz modal/panel, and live Fault-Injection control bar.
- `cmd/stackbridge`: Wiring, CLI flags/env config (`PORT`, `DB_PATH`, `GEMINI_API_KEY`, `GEMINI_MODEL`), graceful shutdown.
