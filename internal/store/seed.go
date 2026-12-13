package store

import (
	"context"
	"fmt"
	"time"

	"stackbridge/internal/domain"
	"stackbridge/internal/planner"
	"stackbridge/internal/taxonomy"
)

// DefaultPersonaID is the primary seeded demo persona loaded by default.
const DefaultPersonaID = "persona-ts-to-go"

type ownedSkillSeed struct {
	name  string
	level domain.SkillLevel
	years float64
}

type personaBlueprint struct {
	id              string
	createdOrder    int
	name            string
	headline        string
	homeStack       string
	yearsExperience float64
	presetID        string
	skills          []ownedSkillSeed
}

var demoBlueprints = []personaBlueprint{
	{
		id:              "persona-ts-to-go",
		createdOrder:    1,
		name:            "Alex Rivera",
		headline:        "Senior TypeScript & Node.js Engineer",
		homeStack:       "TypeScript (Node.js)",
		yearsExperience: 5.0,
		presetID:        "go-cloud-microservices",
		skills: []ownedSkillSeed{
			{name: "JavaScript", level: domain.LevelAdvanced, years: 5.0},
			{name: "TypeScript", level: domain.LevelAdvanced, years: 4.0},
			{name: "Node.js", level: domain.LevelAdvanced, years: 5.0},
			{name: "Express.js", level: domain.LevelAdvanced, years: 4.0},
			{name: "Git", level: domain.LevelAdvanced, years: 5.0},
			{name: "REST API", level: domain.LevelIntermediate, years: 3.0},
			{name: "SQL", level: domain.LevelBeginner, years: 1.0},
		},
	},
	{
		id:              "persona-py-to-ai",
		createdOrder:    2,
		name:            "Maya Lin",
		headline:        "Python Data Analyst",
		homeStack:       "Python",
		yearsExperience: 3.0,
		presetID:        "ai-rag-engineer",
		skills: []ownedSkillSeed{
			{name: "Python", level: domain.LevelIntermediate, years: 3.0},
			{name: "Pandas", level: domain.LevelAdvanced, years: 3.0},
			{name: "NumPy", level: domain.LevelIntermediate, years: 2.0},
			{name: "SQL", level: domain.LevelIntermediate, years: 3.0},
			{name: "Git", level: domain.LevelIntermediate, years: 2.0},
		},
	},
	{
		id:              "persona-php-to-k8s",
		createdOrder:    3,
		name:            "Samir Patel",
		headline:        "Backend PHP & Laravel Developer",
		homeStack:       "PHP",
		yearsExperience: 6.0,
		presetID:        "k8s-platform-devops",
		skills: []ownedSkillSeed{
			{name: "PHP", level: domain.LevelAdvanced, years: 6.0},
			{name: "Laravel", level: domain.LevelAdvanced, years: 5.0},
			{name: "MySQL", level: domain.LevelAdvanced, years: 5.0},
			{name: "Linux", level: domain.LevelIntermediate, years: 3.0},
			{name: "Git", level: domain.LevelAdvanced, years: 6.0},
			{name: "Docker", level: domain.LevelBeginner, years: 1.0},
		},
	},
}

type seededWorkspace struct {
	createdOrder int
	profile      domain.SkillProfile
	steps        []domain.PathStep
}

// EnsureSeeded populates the 3 realistic demo personas and their computed initial learning paths
// when the database does not yet contain any profiles.
func (s *Store) EnsureSeeded(ctx context.Context, graph *taxonomy.Graph) error {
	if graph == nil {
		return fmt.Errorf("%w: nil taxonomy graph", domain.ErrInvalidInput)
	}

	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM profiles`).Scan(&count); err != nil {
		return fmt.Errorf("count existing profiles: %w", err)
	}
	if count > 0 {
		return nil
	}

	return s.seedDemoPersonas(ctx, graph)
}

// ResetDemoPersonas cleanly recreates the 3 default demo personas (wiping any accumulated
// overrides, progress, or diff events on them while leaving custom profiles intact)
// and returns DefaultPersonaID ("persona-ts-to-go").
func (s *Store) ResetDemoPersonas(ctx context.Context, graph *taxonomy.Graph) (string, error) {
	if graph == nil {
		return "", fmt.Errorf("%w: nil taxonomy graph", domain.ErrInvalidInput)
	}
	if err := s.seedDemoPersonas(ctx, graph); err != nil {
		return "", err
	}
	return DefaultPersonaID, nil
}

func (s *Store) seedDemoPersonas(ctx context.Context, graph *taxonomy.Graph) error {
	now := time.Now().UTC()
	seeds, err := buildDemoWorkspaces(graph, now)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin seed tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	for _, seed := range seeds {
		// Deleting from profiles cascades to profile_skills, goal_overrides, path_steps, and path_events.
		if _, err := tx.ExecContext(ctx, `DELETE FROM profiles WHERE id = ?`, seed.profile.ID); err != nil {
			return fmt.Errorf("delete existing persona %q: %w", seed.profile.ID, err)
		}
		if err := insertProfileTx(ctx, tx, seed.profile, seed.createdOrder, now); err != nil {
			return err
		}
		if err := replaceProfileChildrenTx(ctx, tx, seed.profile, seed.steps); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit seed tx: %w", err)
	}
	return nil
}

func buildDemoWorkspaces(graph *taxonomy.Graph, now time.Time) ([]seededWorkspace, error) {
	out := make([]seededWorkspace, 0, len(demoBlueprints))

	for _, bp := range demoBlueprints {
		preset, ok := taxonomy.GetPreset(bp.presetID)
		if !ok {
			return nil, fmt.Errorf("%w: unknown demo preset %q", domain.ErrInvalidInput, bp.presetID)
		}

		skills := make(map[int]domain.UserSkill, len(bp.skills))
		for _, sk := range bp.skills {
			node, exists := graph.FindByName(sk.name)
			if !exists {
				continue
			}
			skills[node.ID] = domain.UserSkill{
				SkillID:   node.ID,
				SkillName: node.Name,
				Level:     sk.level,
				Years:     sk.years,
			}
		}

		targets := make([]domain.TargetSkill, 0, len(preset.Targets))
		for _, t := range preset.Targets {
			if _, exists := graph.Get(t.SkillID); exists {
				targets = append(targets, t)
			}
		}
		// Defensive fallback if graph is a miniature synthetic fixture in unit tests.
		if len(targets) == 0 {
			for _, n := range graph.All() {
				targets = append(targets, domain.TargetSkill{
					SkillID:     n.ID,
					TargetLevel: domain.LevelIntermediate,
				})
				if len(targets) >= 2 {
					break
				}
			}
		}

		profile := domain.SkillProfile{
			ID:              bp.id,
			Name:            bp.name,
			Headline:        bp.headline,
			HomeStack:       bp.homeStack,
			YearsExperience: bp.yearsExperience,
			Skills:          skills,
			Goal: domain.GoalSpec{
				Mode:        domain.GoalModePreset,
				PresetID:    preset.ID,
				Title:       preset.Title,
				Description: preset.Description,
				Targets:     targets,
			},
			Overrides: make(map[int]domain.GoalOverride),
			UpdatedAt: now,
		}

		report := planner.AnalyzeGaps(graph, profile)
		steps, _ := planner.BuildPath(graph, profile, report, nil, "initial demo seed")

		out = append(out, seededWorkspace{
			createdOrder: bp.createdOrder,
			profile:      profile,
			steps:        steps,
		})
	}

	return out, nil
}
