package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"stackbridge/internal/domain"
	"stackbridge/internal/taxonomy"
)

// WorkspaceState bundles a learner profile, their ordered learning path steps,
// the most recent path recalculation diff (if any), and recent diff history.
type WorkspaceState struct {
	Profile  domain.SkillProfile
	Steps    []domain.PathStep
	LastDiff *domain.PathDiff
	History  []domain.PathDiff
}

// Store persists learner profiles, learning paths, overrides, and path diff history in SQLite.
type Store struct {
	db *sql.DB
}

const schemaDDL = `
CREATE TABLE IF NOT EXISTS profiles (
	id                TEXT PRIMARY KEY,
	created_order     INTEGER NOT NULL,
	name              TEXT NOT NULL,
	headline          TEXT NOT NULL DEFAULT '',
	home_stack        TEXT NOT NULL DEFAULT '',
	years_experience  REAL NOT NULL DEFAULT 0,
	goal_mode         TEXT NOT NULL DEFAULT '',
	goal_preset_id    TEXT NOT NULL DEFAULT '',
	goal_title        TEXT NOT NULL DEFAULT '',
	goal_description  TEXT NOT NULL DEFAULT '',
	goal_targets_json TEXT NOT NULL DEFAULT '[]',
	updated_at        TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS profile_skills (
	profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
	skill_id   INTEGER NOT NULL,
	skill_name TEXT NOT NULL,
	level      INTEGER NOT NULL,
	years      REAL NOT NULL DEFAULT 0,
	PRIMARY KEY (profile_id, skill_id)
);

CREATE TABLE IF NOT EXISTS goal_overrides (
	profile_id   TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
	skill_id     INTEGER NOT NULL,
	action       TEXT NOT NULL,
	target_level INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (profile_id, skill_id)
);

CREATE TABLE IF NOT EXISTS path_steps (
	profile_id              TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
	skill_id                INTEGER NOT NULL,
	order_index             INTEGER NOT NULL,
	skill_name              TEXT NOT NULL,
	phase                   TEXT NOT NULL DEFAULT '',
	from_level              INTEGER NOT NULL DEFAULT 0,
	target_level            INTEGER NOT NULL DEFAULT 1,
	status                  TEXT NOT NULL,
	source                  TEXT NOT NULL DEFAULT '',
	prerequisite_ids_json   TEXT NOT NULL DEFAULT '[]',
	prerequisite_names_json TEXT NOT NULL DEFAULT '[]',
	estimated_hours         INTEGER NOT NULL DEFAULT 0,
	milestone_task          TEXT NOT NULL DEFAULT '',
	bridge_json             TEXT NOT NULL DEFAULT '{}',
	completed_at            TEXT,
	PRIMARY KEY (profile_id, skill_id)
);

CREATE INDEX IF NOT EXISTS idx_path_steps_profile_order
	ON path_steps(profile_id, order_index ASC, skill_id ASC);

CREATE TABLE IF NOT EXISTS path_events (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
	diff_json  TEXT NOT NULL,
	created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_path_events_profile_id
	ON path_events(profile_id, id DESC);
`

// Open opens a SQLite store at dsn, configures WAL/foreign_keys/busy_timeout pragmas,
// ensures schema tables exist, and seeds default demo personas on a fresh database.
func Open(ctx context.Context, dsn string, graph *taxonomy.Graph) (*Store, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("%w: empty sqlite dsn", domain.ErrInvalidInput)
	}
	if graph == nil {
		return nil, fmt.Errorf("%w: nil taxonomy graph", domain.ErrInvalidInput)
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dsn, err)
	}

	// Serialize access through a single connection for deterministic behavior across
	// :memory: databases, per-connection pragmas, and Windows file locking.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	pragmas := `
PRAGMA journal_mode=WAL;
PRAGMA foreign_keys=ON;
PRAGMA busy_timeout=5000;
`
	if _, err := db.ExecContext(ctx, pragmas); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("configure sqlite pragmas: %w", err)
	}

	if _, err := db.ExecContext(ctx, schemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite schema: %w", err)
	}

	s := &Store{db: db}
	if err := s.EnsureSeeded(ctx, graph); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("seed demo personas: %w", err)
	}

	return s, nil
}

// Close releases the underlying SQLite database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("close sqlite store: %w", err)
	}
	return nil
}

// ListProfiles returns all stored profiles ordered deterministically by created_order and name,
// populated with owned Skills, active Goal, and manual Overrides.
func (s *Store) ListProfiles(ctx context.Context) ([]domain.SkillProfile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id, name, headline, home_stack, years_experience,
			goal_mode, goal_preset_id, goal_title, goal_description, goal_targets_json,
			updated_at
		FROM profiles
		ORDER BY created_order ASC, name ASC, id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query profiles: %w", err)
	}

	var profiles []domain.SkillProfile
	indexByID := make(map[string]int)

	for rows.Next() {
		p, err := scanProfileRow(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		indexByID[p.ID] = len(profiles)
		profiles = append(profiles, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate profiles: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close profiles rows: %w", err)
	}

	if len(profiles) == 0 {
		return []domain.SkillProfile{}, nil
	}

	skillRows, err := s.db.QueryContext(ctx, `
		SELECT profile_id, skill_id, skill_name, level, years
		FROM profile_skills
		ORDER BY skill_id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query profile_skills: %w", err)
	}
	for skillRows.Next() {
		var pid string
		var us domain.UserSkill
		var lvl int
		if err := skillRows.Scan(&pid, &us.SkillID, &us.SkillName, &lvl, &us.Years); err != nil {
			_ = skillRows.Close()
			return nil, fmt.Errorf("scan profile_skill: %w", err)
		}
		us.Level = domain.ParseLevel(lvl)
		if idx, ok := indexByID[pid]; ok {
			profiles[idx].Skills[us.SkillID] = us
		}
	}
	if err := skillRows.Err(); err != nil {
		_ = skillRows.Close()
		return nil, fmt.Errorf("iterate profile_skills: %w", err)
	}
	if err := skillRows.Close(); err != nil {
		return nil, fmt.Errorf("close profile_skills rows: %w", err)
	}

	ovRows, err := s.db.QueryContext(ctx, `
		SELECT profile_id, skill_id, action, target_level
		FROM goal_overrides
		ORDER BY skill_id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query goal_overrides: %w", err)
	}
	for ovRows.Next() {
		var pid, action string
		var ov domain.GoalOverride
		var targetLvl int
		if err := ovRows.Scan(&pid, &ov.SkillID, &action, &targetLvl); err != nil {
			_ = ovRows.Close()
			return nil, fmt.Errorf("scan goal_override: %w", err)
		}
		ov.Action = domain.OverrideAction(action)
		ov.TargetLevel = domain.ParseLevel(targetLvl)
		if idx, ok := indexByID[pid]; ok {
			profiles[idx].Overrides[ov.SkillID] = ov
		}
	}
	if err := ovRows.Err(); err != nil {
		_ = ovRows.Close()
		return nil, fmt.Errorf("iterate goal_overrides: %w", err)
	}
	if err := ovRows.Close(); err != nil {
		return nil, fmt.Errorf("close goal_overrides rows: %w", err)
	}

	return profiles, nil
}

// GetWorkspace loads the full WorkspaceState for profileID. If profileID == "",
// it loads the first profile from ListProfiles. Returns domain.ErrNotFound when
// no matching profile exists.
func (s *Store) GetWorkspace(ctx context.Context, profileID string) (WorkspaceState, error) {
	if profileID == "" {
		profiles, err := s.ListProfiles(ctx)
		if err != nil {
			return WorkspaceState{}, err
		}
		if len(profiles) == 0 {
			return WorkspaceState{}, fmt.Errorf("%w: no profiles available", domain.ErrNotFound)
		}
		profileID = profiles[0].ID
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT
			id, name, headline, home_stack, years_experience,
			goal_mode, goal_preset_id, goal_title, goal_description, goal_targets_json,
			updated_at
		FROM profiles
		WHERE id = ?
	`, profileID)

	profile, err := scanProfileRow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return WorkspaceState{}, fmt.Errorf("%w: profile %q", domain.ErrNotFound, profileID)
		}
		return WorkspaceState{}, err
	}

	skillRows, err := s.db.QueryContext(ctx, `
		SELECT skill_id, skill_name, level, years
		FROM profile_skills
		WHERE profile_id = ?
		ORDER BY skill_id ASC
	`, profile.ID)
	if err != nil {
		return WorkspaceState{}, fmt.Errorf("query profile skills for %q: %w", profile.ID, err)
	}
	for skillRows.Next() {
		var us domain.UserSkill
		var lvl int
		if err := skillRows.Scan(&us.SkillID, &us.SkillName, &lvl, &us.Years); err != nil {
			_ = skillRows.Close()
			return WorkspaceState{}, fmt.Errorf("scan profile skill: %w", err)
		}
		us.Level = domain.ParseLevel(lvl)
		profile.Skills[us.SkillID] = us
	}
	if err := skillRows.Err(); err != nil {
		_ = skillRows.Close()
		return WorkspaceState{}, fmt.Errorf("iterate profile skills: %w", err)
	}
	if err := skillRows.Close(); err != nil {
		return WorkspaceState{}, fmt.Errorf("close profile skills rows: %w", err)
	}

	ovRows, err := s.db.QueryContext(ctx, `
		SELECT skill_id, action, target_level
		FROM goal_overrides
		WHERE profile_id = ?
		ORDER BY skill_id ASC
	`, profile.ID)
	if err != nil {
		return WorkspaceState{}, fmt.Errorf("query goal overrides for %q: %w", profile.ID, err)
	}
	for ovRows.Next() {
		var ov domain.GoalOverride
		var action string
		var targetLvl int
		if err := ovRows.Scan(&ov.SkillID, &action, &targetLvl); err != nil {
			_ = ovRows.Close()
			return WorkspaceState{}, fmt.Errorf("scan goal override: %w", err)
		}
		ov.Action = domain.OverrideAction(action)
		ov.TargetLevel = domain.ParseLevel(targetLvl)
		profile.Overrides[ov.SkillID] = ov
	}
	if err := ovRows.Err(); err != nil {
		_ = ovRows.Close()
		return WorkspaceState{}, fmt.Errorf("iterate goal overrides: %w", err)
	}
	if err := ovRows.Close(); err != nil {
		return WorkspaceState{}, fmt.Errorf("close goal overrides rows: %w", err)
	}

	stepRows, err := s.db.QueryContext(ctx, `
		SELECT
			order_index, skill_id, skill_name, phase, from_level, target_level,
			status, source, prerequisite_ids_json, prerequisite_names_json,
			estimated_hours, milestone_task, bridge_json, completed_at
		FROM path_steps
		WHERE profile_id = ?
		ORDER BY order_index ASC, skill_id ASC
	`, profile.ID)
	if err != nil {
		return WorkspaceState{}, fmt.Errorf("query path steps for %q: %w", profile.ID, err)
	}

	steps := make([]domain.PathStep, 0)
	for stepRows.Next() {
		st, err := scanPathStepRow(stepRows)
		if err != nil {
			_ = stepRows.Close()
			return WorkspaceState{}, err
		}
		steps = append(steps, st)
	}
	if err := stepRows.Err(); err != nil {
		_ = stepRows.Close()
		return WorkspaceState{}, fmt.Errorf("iterate path steps: %w", err)
	}
	if err := stepRows.Close(); err != nil {
		return WorkspaceState{}, fmt.Errorf("close path steps rows: %w", err)
	}

	eventRows, err := s.db.QueryContext(ctx, `
		SELECT diff_json, created_at
		FROM path_events
		WHERE profile_id = ?
		ORDER BY id DESC
		LIMIT 10
	`, profile.ID)
	if err != nil {
		return WorkspaceState{}, fmt.Errorf("query path events for %q: %w", profile.ID, err)
	}

	history := make([]domain.PathDiff, 0)
	for eventRows.Next() {
		var diffJSON, createdRaw string
		if err := eventRows.Scan(&diffJSON, &createdRaw); err != nil {
			_ = eventRows.Close()
			return WorkspaceState{}, fmt.Errorf("scan path event: %w", err)
		}
		var d domain.PathDiff
		if err := json.Unmarshal([]byte(diffJSON), &d); err != nil {
			_ = eventRows.Close()
			return WorkspaceState{}, fmt.Errorf("unmarshal path diff: %w", err)
		}
		normalizePathDiffSlices(&d)
		if d.CreatedAt.IsZero() && createdRaw != "" {
			if parsed, err := parseTimestamp(createdRaw); err == nil {
				d.CreatedAt = parsed
			}
		}
		history = append(history, d)
	}
	if err := eventRows.Err(); err != nil {
		_ = eventRows.Close()
		return WorkspaceState{}, fmt.Errorf("iterate path events: %w", err)
	}
	if err := eventRows.Close(); err != nil {
		return WorkspaceState{}, fmt.Errorf("close path events rows: %w", err)
	}

	var lastDiff *domain.PathDiff
	if len(history) > 0 {
		latest := history[0]
		lastDiff = &latest
	}

	return WorkspaceState{
		Profile:  profile,
		Steps:    steps,
		LastDiff: lastDiff,
		History:  history,
	}, nil
}

// SaveWorkspace upserts profile, replaces owned skills, goal overrides, and path steps,
// and appends a path_events record when diff != nil && diff.HasChanges — all in one transaction.
func (s *Store) SaveWorkspace(
	ctx context.Context,
	profile domain.SkillProfile,
	steps []domain.PathStep,
	diff *domain.PathDiff,
) error {
	if err := validateProfileIdentity(profile); err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save workspace tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	var nextOrder int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_order), 3) + 1 FROM profiles`).Scan(&nextOrder); err != nil {
		return fmt.Errorf("compute next profile order: %w", err)
	}

	now := time.Now().UTC()
	if err := upsertProfileTx(ctx, tx, profile, nextOrder, now); err != nil {
		return err
	}
	if err := replaceProfileChildrenTx(ctx, tx, profile, steps); err != nil {
		return err
	}

	if diff != nil && diff.HasChanges {
		entry := *diff
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = now
		} else {
			entry.CreatedAt = entry.CreatedAt.UTC()
		}
		normalizePathDiffSlices(&entry)

		diffBytes, err := json.Marshal(entry)
		if err != nil {
			return fmt.Errorf("marshal path diff: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO path_events (profile_id, diff_json, created_at)
			VALUES (?, ?, ?)
		`, profile.ID, string(diffBytes), formatTimestamp(entry.CreatedAt)); err != nil {
			return fmt.Errorf("insert path event: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit save workspace tx: %w", err)
	}
	return nil
}

// CreateProfile inserts a new learner profile and initial learning path steps transactionally.
func (s *Store) CreateProfile(
	ctx context.Context,
	profile domain.SkillProfile,
	steps []domain.PathStep,
) error {
	if err := validateProfileIdentity(profile); err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin create profile tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	var existing int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM profiles WHERE id = ?`, profile.ID).Scan(&existing); err != nil {
		return fmt.Errorf("check existing profile %q: %w", profile.ID, err)
	}
	if existing > 0 {
		return fmt.Errorf("%w: profile %q already exists", domain.ErrInvalidInput, profile.ID)
	}

	var nextOrder int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_order), 3) + 1 FROM profiles`).Scan(&nextOrder); err != nil {
		return fmt.Errorf("compute next profile order: %w", err)
	}

	now := time.Now().UTC()
	if err := insertProfileTx(ctx, tx, profile, nextOrder, now); err != nil {
		return err
	}
	if err := replaceProfileChildrenTx(ctx, tx, profile, steps); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create profile tx: %w", err)
	}
	return nil
}

func validateProfileIdentity(profile domain.SkillProfile) error {
	if strings.TrimSpace(profile.ID) == "" {
		return fmt.Errorf("%w: profile id is required", domain.ErrInvalidInput)
	}
	if strings.TrimSpace(profile.Name) == "" {
		return fmt.Errorf("%w: profile name is required", domain.ErrInvalidInput)
	}
	return nil
}

func marshalGoalTargets(targets []domain.TargetSkill) (string, error) {
	if targets == nil {
		targets = []domain.TargetSkill{}
	}
	b, err := json.Marshal(targets)
	if err != nil {
		return "", fmt.Errorf("marshal goal targets: %w", err)
	}
	return string(b), nil
}

func insertProfileTx(
	ctx context.Context,
	tx *sql.Tx,
	profile domain.SkillProfile,
	createdOrder int,
	defaultNow time.Time,
) error {
	targetsJSON, err := marshalGoalTargets(profile.Goal.Targets)
	if err != nil {
		return err
	}
	updatedAt := profile.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = defaultNow
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO profiles (
			id, created_order, name, headline, home_stack, years_experience,
			goal_mode, goal_preset_id, goal_title, goal_description, goal_targets_json,
			updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		profile.ID,
		createdOrder,
		profile.Name,
		profile.Headline,
		profile.HomeStack,
		profile.YearsExperience,
		string(profile.Goal.Mode),
		profile.Goal.PresetID,
		profile.Goal.Title,
		profile.Goal.Description,
		targetsJSON,
		formatTimestamp(updatedAt),
	)
	if err != nil {
		return fmt.Errorf("insert profile %q: %w", profile.ID, err)
	}
	return nil
}

func upsertProfileTx(
	ctx context.Context,
	tx *sql.Tx,
	profile domain.SkillProfile,
	createdOrderIfNew int,
	defaultNow time.Time,
) error {
	targetsJSON, err := marshalGoalTargets(profile.Goal.Targets)
	if err != nil {
		return err
	}
	updatedAt := profile.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = defaultNow
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO profiles (
			id, created_order, name, headline, home_stack, years_experience,
			goal_mode, goal_preset_id, goal_title, goal_description, goal_targets_json,
			updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			headline = excluded.headline,
			home_stack = excluded.home_stack,
			years_experience = excluded.years_experience,
			goal_mode = excluded.goal_mode,
			goal_preset_id = excluded.goal_preset_id,
			goal_title = excluded.goal_title,
			goal_description = excluded.goal_description,
			goal_targets_json = excluded.goal_targets_json,
			updated_at = excluded.updated_at
	`,
		profile.ID,
		createdOrderIfNew,
		profile.Name,
		profile.Headline,
		profile.HomeStack,
		profile.YearsExperience,
		string(profile.Goal.Mode),
		profile.Goal.PresetID,
		profile.Goal.Title,
		profile.Goal.Description,
		targetsJSON,
		formatTimestamp(updatedAt),
	)
	if err != nil {
		return fmt.Errorf("upsert profile %q: %w", profile.ID, err)
	}
	return nil
}

func replaceProfileChildrenTx(
	ctx context.Context,
	tx *sql.Tx,
	profile domain.SkillProfile,
	steps []domain.PathStep,
) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM profile_skills WHERE profile_id = ?`, profile.ID); err != nil {
		return fmt.Errorf("clear profile_skills for %q: %w", profile.ID, err)
	}
	if len(profile.Skills) > 0 {
		skillIDs := make([]int, 0, len(profile.Skills))
		for id := range profile.Skills {
			skillIDs = append(skillIDs, id)
		}
		sort.Ints(skillIDs)

		for _, keyID := range skillIDs {
			us := profile.Skills[keyID]
			sid := us.SkillID
			if sid == 0 {
				sid = keyID
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO profile_skills (profile_id, skill_id, skill_name, level, years)
				VALUES (?, ?, ?, ?, ?)
			`, profile.ID, sid, us.SkillName, int(domain.ParseLevel(int(us.Level))), us.Years); err != nil {
				return fmt.Errorf("insert profile_skill %d for %q: %w", sid, profile.ID, err)
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM goal_overrides WHERE profile_id = ?`, profile.ID); err != nil {
		return fmt.Errorf("clear goal_overrides for %q: %w", profile.ID, err)
	}
	if len(profile.Overrides) > 0 {
		ovIDs := make([]int, 0, len(profile.Overrides))
		for id := range profile.Overrides {
			ovIDs = append(ovIDs, id)
		}
		sort.Ints(ovIDs)

		for _, keyID := range ovIDs {
			ov := profile.Overrides[keyID]
			sid := ov.SkillID
			if sid == 0 {
				sid = keyID
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO goal_overrides (profile_id, skill_id, action, target_level)
				VALUES (?, ?, ?, ?)
			`, profile.ID, sid, string(ov.Action), int(domain.ParseLevel(int(ov.TargetLevel)))); err != nil {
				return fmt.Errorf("insert goal_override %d for %q: %w", sid, profile.ID, err)
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM path_steps WHERE profile_id = ?`, profile.ID); err != nil {
		return fmt.Errorf("clear path_steps for %q: %w", profile.ID, err)
	}
	for i, st := range steps {
		orderIdx := st.OrderIndex
		if orderIdx == 0 {
			orderIdx = i + 1
		}

		prereqIDs := st.PrerequisiteIDs
		if prereqIDs == nil {
			prereqIDs = []int{}
		}
		prereqIDsBytes, err := json.Marshal(prereqIDs)
		if err != nil {
			return fmt.Errorf("marshal prerequisite_ids for step %d: %w", st.SkillID, err)
		}

		prereqNames := st.PrerequisiteNames
		if prereqNames == nil {
			prereqNames = []string{}
		}
		prereqNamesBytes, err := json.Marshal(prereqNames)
		if err != nil {
			return fmt.Errorf("marshal prerequisite_names for step %d: %w", st.SkillID, err)
		}

		bridge := st.Bridge
		if bridge.FromSkills == nil {
			bridge.FromSkills = []string{}
		}
		bridgeBytes, err := json.Marshal(bridge)
		if err != nil {
			return fmt.Errorf("marshal bridge for step %d: %w", st.SkillID, err)
		}

		var completedAt sql.NullString
		if st.CompletedAt != nil && !st.CompletedAt.IsZero() {
			completedAt = sql.NullString{
				String: formatTimestamp(*st.CompletedAt),
				Valid:  true,
			}
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO path_steps (
				profile_id, skill_id, order_index, skill_name, phase,
				from_level, target_level, status, source,
				prerequisite_ids_json, prerequisite_names_json,
				estimated_hours, milestone_task, bridge_json, completed_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
			profile.ID,
			st.SkillID,
			orderIdx,
			st.SkillName,
			st.Phase,
			int(domain.ParseLevel(int(st.FromLevel))),
			int(domain.ParseLevel(int(st.TargetLevel))),
			string(st.Status),
			string(st.Source),
			string(prereqIDsBytes),
			string(prereqNamesBytes),
			st.EstimatedHours,
			st.MilestoneTask,
			string(bridgeBytes),
			completedAt,
		); err != nil {
			return fmt.Errorf("insert path_step %d for %q: %w", st.SkillID, profile.ID, err)
		}
	}

	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProfileRow(scanner rowScanner) (domain.SkillProfile, error) {
	var p domain.SkillProfile
	var goalMode, targetsJSON, updatedRaw string
	if err := scanner.Scan(
		&p.ID,
		&p.Name,
		&p.Headline,
		&p.HomeStack,
		&p.YearsExperience,
		&goalMode,
		&p.Goal.PresetID,
		&p.Goal.Title,
		&p.Goal.Description,
		&targetsJSON,
		&updatedRaw,
	); err != nil {
		return domain.SkillProfile{}, err
	}

	p.Goal.Mode = domain.GoalMode(goalMode)
	p.Goal.Targets = []domain.TargetSkill{}
	if targetsJSON != "" {
		if err := json.Unmarshal([]byte(targetsJSON), &p.Goal.Targets); err != nil {
			return domain.SkillProfile{}, fmt.Errorf("unmarshal goal targets for %q: %w", p.ID, err)
		}
		if p.Goal.Targets == nil {
			p.Goal.Targets = []domain.TargetSkill{}
		}
	}

	if updatedRaw != "" {
		ts, err := parseTimestamp(updatedRaw)
		if err != nil {
			return domain.SkillProfile{}, fmt.Errorf("parse updated_at for %q: %w", p.ID, err)
		}
		p.UpdatedAt = ts
	}

	p.Skills = make(map[int]domain.UserSkill)
	p.Overrides = make(map[int]domain.GoalOverride)
	return p, nil
}

func scanPathStepRow(scanner rowScanner) (domain.PathStep, error) {
	var st domain.PathStep
	var fromLvl, targetLvl int
	var status, source string
	var prereqIDsJSON, prereqNamesJSON, bridgeJSON string
	var completedRaw sql.NullString

	if err := scanner.Scan(
		&st.OrderIndex,
		&st.SkillID,
		&st.SkillName,
		&st.Phase,
		&fromLvl,
		&targetLvl,
		&status,
		&source,
		&prereqIDsJSON,
		&prereqNamesJSON,
		&st.EstimatedHours,
		&st.MilestoneTask,
		&bridgeJSON,
		&completedRaw,
	); err != nil {
		return domain.PathStep{}, fmt.Errorf("scan path step: %w", err)
	}

	st.FromLevel = domain.ParseLevel(fromLvl)
	st.TargetLevel = domain.ParseLevel(targetLvl)
	st.Status = domain.StepStatus(status)
	st.Source = domain.GapSource(source)

	st.PrerequisiteIDs = []int{}
	if prereqIDsJSON != "" {
		if err := json.Unmarshal([]byte(prereqIDsJSON), &st.PrerequisiteIDs); err != nil {
			return domain.PathStep{}, fmt.Errorf("unmarshal prerequisite_ids for step %d: %w", st.SkillID, err)
		}
		if st.PrerequisiteIDs == nil {
			st.PrerequisiteIDs = []int{}
		}
	}

	st.PrerequisiteNames = []string{}
	if prereqNamesJSON != "" {
		if err := json.Unmarshal([]byte(prereqNamesJSON), &st.PrerequisiteNames); err != nil {
			return domain.PathStep{}, fmt.Errorf("unmarshal prerequisite_names for step %d: %w", st.SkillID, err)
		}
		if st.PrerequisiteNames == nil {
			st.PrerequisiteNames = []string{}
		}
	}

	if bridgeJSON != "" {
		if err := json.Unmarshal([]byte(bridgeJSON), &st.Bridge); err != nil {
			return domain.PathStep{}, fmt.Errorf("unmarshal bridge for step %d: %w", st.SkillID, err)
		}
	}
	if st.Bridge.FromSkills == nil {
		st.Bridge.FromSkills = []string{}
	}

	if completedRaw.Valid && completedRaw.String != "" {
		ts, err := parseTimestamp(completedRaw.String)
		if err != nil {
			return domain.PathStep{}, fmt.Errorf("parse completed_at for step %d: %w", st.SkillID, err)
		}
		st.CompletedAt = &ts
	}

	return st, nil
}

func normalizePathDiffSlices(d *domain.PathDiff) {
	if d.PreservedCompleted == nil {
		d.PreservedCompleted = []string{}
	}
	if d.AddedSkills == nil {
		d.AddedSkills = []string{}
	}
	if d.RemovedSkills == nil {
		d.RemovedSkills = []string{}
	}
}

func formatTimestamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTimestamp(raw string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err == nil {
		return t.UTC(), nil
	}
	t, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}
