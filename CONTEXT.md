# StackBridge Domain Context

## Ubiquitous Language

- **SkillNode**: An immutable node loaded from `skills.json` (`ID`, `Name`, `ParentID`). Forms a forest of prerequisite trees where a non-null `ParentID` denotes a foundational parent skill (e.g., `JavaScript (7)` $\rightarrow$ `Node.js (33)` $\rightarrow$ `Next.js (113)`).
- **SkillLevel**: Discrete mastery tier: `0 = None`, `1 = Beginner`, `2 = Intermediate`, `3 = Advanced`.
- **SkillProfile**: A learner's identity (`ID`, `Name`, `Headline`, `YearsExperience`), map of owned skills (`SkillID -> SkillLevel`), active `GoalSpec`, and manual `GoalOverrides`.
- **GoalSpec**: What the learner wants to achieve — either a curated **Role/Stack Preset** (`PresetID`) or a **Custom Project / Stack Goal** (`GoalText`) mapped to target `(SkillID, TargetLevel)` pairs.
- **GoalOverride**: Explicit learner adjustment to the computed gap scope (`Include` with target level, or `Exclude` a skill).
- **GapItem & GapKind**:
  - `Mastered`: Learner's current `SkillLevel >= TargetLevel`.
  - `LevelUp`: Learner owns the skill (`SkillLevel > 0`) but below `TargetLevel`.
  - `Missing`: Learner does not yet own the skill (`SkillLevel == 0`).
  - `Reason`: Tracks whether a target skill came from the `Goal`, an `AncestorPrerequisite` (`parent_id` walk), or a manual `UserOverride`.
- **PathStep**: One topologically ordered learning milestone (`OrderIndex`, `SkillID`, `FromLevel`, `TargetLevel`, `Status` in `completed | up_next | locked`, `PrerequisiteIDs`, `EstimatedHours`, `MilestoneTask`, `BridgeAnalogy`).
- **PathDiff**: Audit summary produced whenever a learner's path recalculates after progress or scope changes (`PreservedCompleted`, `AddedSkills`, `RemovedSkills`, `PreviousNextSkill`, `NewNextSkill`, `Summary`).
- **BridgeGuide**: Personalized cross-stack explanation translating an unfamiliar target skill through analogies to the learner's highest-level owned skills.
- **VerificationQuiz**: Two-question practical readiness check allowing a learner to verify understanding before marking a `PathStep` complete.
- **AgentStatus & FaultMode**: Runtime telemetry reporting whether guidance came from `gemini` or `fallback`, current `CircuitState` (`closed`, `open`, `half_open`), active `FaultMode` (`none`, `http_503`, `http_429`, `timeout`, `corrupt_json`), and `DegradedReason`.

## Core Invariants

1. **Taxonomy Integrity**: Every `SkillID` stored in profiles, goals, gaps, or steps must exist in `skills.json`. Unknown IDs returned by an LLM are discarded at the parsing boundary.
2. **Prerequisite Ordering**: For every non-excluded ancestor `P` of target skill `C` in `skills.json`, if `P` has a gap (`CurrentLevel < RequiredFoundationLevel`), `P` must appear strictly before `C` in the `LearningPath`.
3. **Progress Preservation**: Recomputing a learning path after adding/removing skills or changing goals never erases completed steps; mastered skills remain satisfied and a `PathDiff` explains how remaining steps shifted.
4. **Zero-Breakage Fallback**: Any LLM failure (`429`, `5xx`, network timeout, malformed schema, open circuit, or missing `GEMINI_API_KEY`) degrades transparently to `FallbackCoach` without failing the HTTP request.
