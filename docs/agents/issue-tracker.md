# Issue Tracker

## Tracker

- **Provider:** none (local Spec-backed `plan.json` + `.worklog/README.md`)
- **Location:** `docs/specs/2026-12-12-stackbridge/plan.json`
- **Tool or procedure:** local spec-backed workflow
- **Mirror Spec-backed tasks:** no

## Authority

`docs/specs/2026-12-12-stackbridge/plan.json` is the source of truth for Spec-backed task descriptions, dependencies, and validation.

## Constraints

- Every commit carrying out a decision must include `Decision: D<n>` trailer(s) matching `.worklog/README.md`.
- Do not store credentials, tokens, or personal details in repository files.
