package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"stackbridge/internal/domain"
	"stackbridge/internal/planner"
	"stackbridge/internal/store"
	"stackbridge/internal/taxonomy"
)

const maxFormBytes = 1 << 20 // 1 MiB

type apiHealthResponse struct {
	Status       string             `json:"status"`
	SkillsLoaded int                `json:"skills_loaded"`
	Agent        domain.AgentStatus `json:"agent"`
}

type apiProfileResponse struct {
	Profile   domain.SkillProfile `json:"profile"`
	GapReport domain.GapReport    `json:"gap_report"`
	Steps     []domain.PathStep   `json:"steps"`
	LastDiff  *domain.PathDiff    `json:"last_diff"`
	History   []domain.PathDiff   `json:"history"`
	Agent     domain.AgentStatus  `json:"agent"`
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	view, err := s.buildWorkspaceView(r.Context(), "", nil, nil)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	if isHTMX(r) {
		s.renderTemplate(w, http.StatusOK, "workspace", view)
		return
	}
	s.renderTemplate(w, http.StatusOK, "layout", view)
}

func (s *Server) handleGetProfile(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	view, err := s.buildWorkspaceView(r.Context(), profileID, nil, nil)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	if isHTMX(r) {
		s.renderTemplate(w, http.StatusOK, "workspace", view)
		return
	}
	s.renderTemplate(w, http.StatusOK, "layout", view)
}

func (s *Server) handleCreateProfile(w http.ResponseWriter, r *http.Request) {
	if err := parsePostForm(w, r); err != nil {
		http.Error(w, "invalid form payload", http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Error(w, "learner name is required", http.StatusBadRequest)
		return
	}
	headline := strings.TrimSpace(r.FormValue("headline"))
	if headline == "" {
		headline = "Software Engineer"
	}
	homeStack := strings.TrimSpace(r.FormValue("home_stack"))
	if homeStack == "" {
		homeStack = "General Software Engineering"
	}
	years := parseYearsField(r.FormValue("years_experience"), r.FormValue("years"))

	presetID := strings.TrimSpace(r.FormValue("preset_id"))
	preset, ok := taxonomy.GetPreset(presetID)
	if !ok {
		allPresets := taxonomy.Presets()
		if len(allPresets) == 0 {
			http.Error(w, "no role presets configured", http.StatusInternalServerError)
			return
		}
		preset = allPresets[0]
	}

	newID := fmt.Sprintf("learner-%s-%06d", slugifyID(name), time.Now().UTC().UnixNano()%1_000_000)
	profile := domain.SkillProfile{
		ID:              newID,
		Name:            name,
		Headline:        headline,
		HomeStack:       homeStack,
		YearsExperience: years,
		Skills:          make(map[int]domain.UserSkill),
		Goal: domain.GoalSpec{
			Mode:        domain.GoalModePreset,
			PresetID:    preset.ID,
			Title:       preset.Title,
			Description: preset.Description,
			Targets:     preset.Targets,
		},
		Overrides: make(map[int]domain.GoalOverride),
		UpdatedAt: time.Now().UTC(),
	}

	report := planner.AnalyzeGaps(s.graph, profile)
	steps, _ := planner.BuildPath(s.graph, profile, report, nil, "Created learner profile")

	if err := s.store.CreateProfile(r.Context(), profile, steps); err != nil {
		s.handleError(w, r, err)
		return
	}

	flash := &FlashMessage{
		Kind:  "success",
		Title: "Created new learner profile",
		Body:  fmt.Sprintf("Initialized %s targeting %s (%d steps).", profile.Name, preset.Title, len(steps)),
	}
	s.renderWorkspaceResponse(w, r, profile.ID, true, flash)
}

func (s *Server) handleDemoReset(w http.ResponseWriter, r *http.Request) {
	defaultID, err := s.store.ResetDemoPersonas(r.Context(), s.graph)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	s.coach.ResetCircuit()
	s.clearProfileQuizzes("")

	flash := &FlashMessage{
		Kind:  "info",
		Title: "Demo environment reset",
		Body:  "Restored seeded cross-stack personas and reset agent circuit breaker to CLOSED.",
	}
	s.renderWorkspaceResponse(w, r, defaultID, true, flash)
}

func (s *Server) handleUpdateMeta(w http.ResponseWriter, r *http.Request) {
	if err := parsePostForm(w, r); err != nil {
		http.Error(w, "invalid form payload", http.StatusBadRequest)
		return
	}
	profileID := strings.TrimSpace(r.PathValue("id"))
	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	if name := strings.TrimSpace(r.FormValue("name")); name != "" {
		ws.Profile.Name = name
	}
	ws.Profile.Headline = strings.TrimSpace(r.FormValue("headline"))
	ws.Profile.HomeStack = strings.TrimSpace(r.FormValue("home_stack"))
	ws.Profile.YearsExperience = parseYearsField(r.FormValue("years_experience"), r.FormValue("years"))
	ws.Profile.UpdatedAt = time.Now().UTC()

	// Recompute path so uncompleted fallback bridges reflect any HomeStack update (no PathDiff noise).
	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	steps, _ := planner.BuildPath(s.graph, ws.Profile, report, ws.Steps, "Updated profile metadata")

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, steps, nil); err != nil {
		s.handleError(w, r, err)
		return
	}

	flash := &FlashMessage{
		Kind:  "success",
		Title: "Profile updated",
		Body:  fmt.Sprintf("Saved profile details for %s.", ws.Profile.Name),
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleUpsertSkill(w http.ResponseWriter, r *http.Request) {
	if err := parsePostForm(w, r); err != nil {
		http.Error(w, "invalid form payload", http.StatusBadRequest)
		return
	}
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.FormValue("skill_id")))
	if err != nil || skillID <= 0 {
		http.Error(w, "valid skill_id is required", http.StatusBadRequest)
		return
	}
	node, ok := s.graph.Get(skillID)
	if !ok {
		http.Error(w, "skill_id not found in skills.json", http.StatusBadRequest)
		return
	}

	rawLevel, err := strconv.Atoi(strings.TrimSpace(r.FormValue("level")))
	if err != nil {
		rawLevel = int(domain.LevelIntermediate)
	}
	level := domain.ParseLevel(rawLevel)
	if level < domain.LevelBeginner {
		level = domain.LevelBeginner
	}
	years := parseYearsField(r.FormValue("years"), "")

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	if ws.Profile.Skills == nil {
		ws.Profile.Skills = make(map[int]domain.UserSkill)
	}
	ws.Profile.Skills[node.ID] = domain.UserSkill{
		SkillID:   node.ID,
		SkillName: node.Name,
		Level:     level,
		Years:     years,
	}
	ws.Profile.UpdatedAt = time.Now().UTC()

	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	steps, diff := planner.BuildPath(
		s.graph,
		ws.Profile,
		report,
		ws.Steps,
		fmt.Sprintf("Updated owned skill profile: %s (%s)", node.Name, level.String()),
	)

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, steps, &diff); err != nil {
		s.handleError(w, r, err)
		return
	}

	flash := &FlashMessage{
		Kind:  "success",
		Title: fmt.Sprintf("Saved %s (%s)", node.Name, level.String()),
		Body:  diff.Summary,
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleDeleteSkill(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("skillID")))
	if err != nil || skillID <= 0 {
		http.Error(w, "invalid skillID", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	skillName := fmt.Sprintf("Skill #%d", skillID)
	if node, ok := s.graph.Get(skillID); ok {
		skillName = node.Name
	} else if existing, ok := ws.Profile.Skills[skillID]; ok && existing.SkillName != "" {
		skillName = existing.SkillName
	}

	delete(ws.Profile.Skills, skillID)
	ws.Profile.UpdatedAt = time.Now().UTC()

	// If this skill had been marked completed in the learning path, reopen it when removed from owned skills.
	prevSteps := make([]domain.PathStep, len(ws.Steps))
	copy(prevSteps, ws.Steps)
	for i := range prevSteps {
		if prevSteps[i].SkillID == skillID && prevSteps[i].Status == domain.StepCompleted {
			prevSteps[i].Status = domain.StepPending
			prevSteps[i].CompletedAt = nil
		}
	}

	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	steps, diff := planner.BuildPath(
		s.graph,
		ws.Profile,
		report,
		prevSteps,
		fmt.Sprintf("Removed %s from owned skill profile", skillName),
	)

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, steps, &diff); err != nil {
		s.handleError(w, r, err)
		return
	}
	s.deleteCachedQuiz(ws.Profile.ID, skillID)

	flash := &FlashMessage{
		Kind:  "info",
		Title: fmt.Sprintf("Removed %s from profile", skillName),
		Body:  diff.Summary,
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleSetPresetGoal(w http.ResponseWriter, r *http.Request) {
	if err := parsePostForm(w, r); err != nil {
		http.Error(w, "invalid form payload", http.StatusBadRequest)
		return
	}
	profileID := strings.TrimSpace(r.PathValue("id"))
	presetID := strings.TrimSpace(r.FormValue("preset_id"))
	preset, ok := taxonomy.GetPreset(presetID)
	if !ok {
		http.Error(w, "unknown preset_id", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	keepOverrides := r.FormValue("keep_overrides") == "on" || r.FormValue("keep_overrides") == "true"
	if !keepOverrides {
		ws.Profile.Overrides = make(map[int]domain.GoalOverride)
	}
	ws.Profile.Goal = domain.GoalSpec{
		Mode:        domain.GoalModePreset,
		PresetID:    preset.ID,
		Title:       preset.Title,
		Description: preset.Description,
		Targets:     preset.Targets,
	}
	ws.Profile.UpdatedAt = time.Now().UTC()

	reason := fmt.Sprintf("Switched target goal to %s", preset.Title)
	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	steps, diff := planner.BuildPath(s.graph, ws.Profile, report, ws.Steps, reason)

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, steps, &diff); err != nil {
		s.handleError(w, r, err)
		return
	}
	s.clearProfileQuizzes(ws.Profile.ID)

	flash := &FlashMessage{
		Kind:  "success",
		Title: reason,
		Body:  preset.Description,
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleSetCustomGoal(w http.ResponseWriter, r *http.Request) {
	if err := parsePostForm(w, r); err != nil {
		http.Error(w, "invalid form payload", http.StatusBadRequest)
		return
	}
	profileID := strings.TrimSpace(r.PathValue("id"))
	goalText := strings.TrimSpace(r.FormValue("goal_text"))
	if goalText == "" {
		http.Error(w, "goal_text is required", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	targets, rationale, err := s.coach.InterpretGoal(r.Context(), goalText, ws.Profile)
	if err != nil || len(targets) == 0 {
		targets = s.graph.MatchFreeTextGoal(goalText)
		rationale = fmt.Sprintf("Mapped %q onto skills.json targets using deterministic taxonomy matching.", goalText)
	}

	// Enforce taxonomy invariant at web boundary as well: keep only valid skill IDs from skills.json.
	validTargets := make([]domain.TargetSkill, 0, len(targets))
	seen := make(map[int]bool, len(targets))
	for _, t := range targets {
		if _, ok := s.graph.Get(t.SkillID); !ok || seen[t.SkillID] {
			continue
		}
		seen[t.SkillID] = true
		lvl := domain.ParseLevel(int(t.TargetLevel))
		if lvl < domain.LevelBeginner {
			lvl = domain.LevelIntermediate
		}
		validTargets = append(validTargets, domain.TargetSkill{
			SkillID:     t.SkillID,
			TargetLevel: lvl,
		})
	}

	keepOverrides := r.FormValue("keep_overrides") == "on" || r.FormValue("keep_overrides") == "true"
	if !keepOverrides {
		ws.Profile.Overrides = make(map[int]domain.GoalOverride)
	}

	title := truncateText(goalText, 88)
	ws.Profile.Goal = domain.GoalSpec{
		Mode:        domain.GoalModeCustom,
		PresetID:    "",
		Title:       title,
		Description: rationale,
		Targets:     validTargets,
	}
	ws.Profile.UpdatedAt = time.Now().UTC()

	reason := fmt.Sprintf("Mapped custom goal: %s", title)
	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	steps, diff := planner.BuildPath(s.graph, ws.Profile, report, ws.Steps, reason)

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, steps, &diff); err != nil {
		s.handleError(w, r, err)
		return
	}
	s.clearProfileQuizzes(ws.Profile.ID)

	status := s.coach.Status()
	flashKind := "success"
	sourceTag := "Gemini 2.5 Flash"
	if status.LastSource != "gemini" {
		flashKind = "info"
		sourceTag = "Offline Deterministic Mapper"
	}
	flash := &FlashMessage{
		Kind:  flashKind,
		Title: fmt.Sprintf("Goal mapped via %s (%d target skills)", sourceTag, len(validTargets)),
		Body:  rationale,
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleUpsertOverride(w http.ResponseWriter, r *http.Request) {
	if err := parsePostForm(w, r); err != nil {
		http.Error(w, "invalid form payload", http.StatusBadRequest)
		return
	}
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.FormValue("skill_id")))
	if err != nil || skillID <= 0 {
		http.Error(w, "valid skill_id is required", http.StatusBadRequest)
		return
	}
	node, ok := s.graph.Get(skillID)
	if !ok {
		http.Error(w, "skill_id not found in skills.json", http.StatusBadRequest)
		return
	}

	rawAction := domain.OverrideAction(strings.TrimSpace(r.FormValue("action")))
	if rawAction != domain.OverrideInclude && rawAction != domain.OverrideExclude {
		http.Error(w, "action must be include or exclude", http.StatusBadRequest)
		return
	}

	targetLevel := domain.LevelIntermediate
	if rawAction == domain.OverrideInclude {
		if parsed, err := strconv.Atoi(strings.TrimSpace(r.FormValue("target_level"))); err == nil {
			targetLevel = domain.ParseLevel(parsed)
		}
		if targetLevel < domain.LevelBeginner {
			targetLevel = domain.LevelIntermediate
		}
	} else {
		targetLevel = domain.LevelNone
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	if ws.Profile.Overrides == nil {
		ws.Profile.Overrides = make(map[int]domain.GoalOverride)
	}
	ws.Profile.Overrides[node.ID] = domain.GoalOverride{
		SkillID:     node.ID,
		Action:      rawAction,
		TargetLevel: targetLevel,
	}
	ws.Profile.UpdatedAt = time.Now().UTC()

	var reason string
	if rawAction == domain.OverrideInclude {
		reason = fmt.Sprintf("Added %s (%s) to target scope", node.Name, targetLevel.String())
	} else {
		reason = fmt.Sprintf("Excluded %s from target scope", node.Name)
	}

	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	steps, diff := planner.BuildPath(s.graph, ws.Profile, report, ws.Steps, reason)

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, steps, &diff); err != nil {
		s.handleError(w, r, err)
		return
	}
	s.deleteCachedQuiz(ws.Profile.ID, node.ID)

	flash := &FlashMessage{
		Kind:  "info",
		Title: reason,
		Body:  diff.Summary,
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleClearOverride(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("skillID")))
	if err != nil || skillID <= 0 {
		http.Error(w, "invalid skillID", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	skillName := fmt.Sprintf("Skill #%d", skillID)
	if node, ok := s.graph.Get(skillID); ok {
		skillName = node.Name
	}
	delete(ws.Profile.Overrides, skillID)
	ws.Profile.UpdatedAt = time.Now().UTC()

	reason := fmt.Sprintf("Restored %s to default goal scope", skillName)
	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	steps, diff := planner.BuildPath(s.graph, ws.Profile, report, ws.Steps, reason)

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, steps, &diff); err != nil {
		s.handleError(w, r, err)
		return
	}

	flash := &FlashMessage{
		Kind:  "info",
		Title: reason,
		Body:  diff.Summary,
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleCoachBridge(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("skillID")))
	if err != nil || skillID <= 0 {
		http.Error(w, "invalid skillID", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	stepIdx := findStepIndex(ws.Steps, skillID)
	if stepIdx < 0 {
		http.Error(w, "learning path step not found", http.StatusNotFound)
		return
	}

	guide, err := s.coach.GenerateBridge(r.Context(), ws.Profile, ws.Steps[stepIdx])
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	steps := make([]domain.PathStep, len(ws.Steps))
	copy(steps, ws.Steps)
	steps[stepIdx].Bridge = guide

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, steps, nil); err != nil {
		s.handleError(w, r, err)
		return
	}

	agent := s.coach.Status()
	var flash *FlashMessage
	if guide.Source == "gemini" {
		flash = &FlashMessage{
			Kind:  "success",
			Title: fmt.Sprintf("Refreshed Stack Bridge for %s via Gemini 2.5 Flash", steps[stepIdx].SkillName),
			Body:  fmt.Sprintf("Grounded in %s (%dms).", strings.Join(guide.FromSkills, ", "), agent.LastLatencyMs),
		}
	} else {
		note := "Served deterministic cross-stack analogy via FallbackCoach."
		if agent.LastError != "" {
			note = fmt.Sprintf("Upstream degraded (%s) — served zero-breakage offline fallback.", agent.LastError)
		}
		flash = &FlashMessage{
			Kind:  "warning",
			Title: fmt.Sprintf("Stack Bridge for %s (Offline Fallback)", steps[stepIdx].SkillName),
			Body:  note,
		}
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleCompleteStep(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("skillID")))
	if err != nil || skillID <= 0 {
		http.Error(w, "invalid skillID", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	stepName, diff, err := s.completeProfileStep(r.Context(), ws, skillID, "")
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	flash := &FlashMessage{
		Kind:  "success",
		Title: fmt.Sprintf("Completed milestone: %s!", stepName),
		Body:  diff.Summary,
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) completeProfileStep(
	ctx context.Context,
	ws store.WorkspaceState,
	skillID int,
	customReason string,
) (string, domain.PathDiff, error) {
	stepIdx := findStepIndex(ws.Steps, skillID)
	if stepIdx < 0 {
		return "", domain.PathDiff{}, fmt.Errorf("%w: step %d", domain.ErrNotFound, skillID)
	}

	prevUpNext := ""
	for _, st := range ws.Steps {
		if st.Status == domain.StepUpNext {
			prevUpNext = st.SkillName
			break
		}
	}

	prevSteps := make([]domain.PathStep, len(ws.Steps))
	copy(prevSteps, ws.Steps)

	step := &prevSteps[stepIdx]
	wasAlreadyCompleted := step.Status == domain.StepCompleted
	now := time.Now().UTC()
	step.Status = domain.StepCompleted
	step.CompletedAt = &now

	if ws.Profile.Skills == nil {
		ws.Profile.Skills = make(map[int]domain.UserSkill)
	}
	currOwned := ws.Profile.Skills[skillID]
	upgradedLevel := step.TargetLevel
	if currOwned.Level > upgradedLevel {
		upgradedLevel = currOwned.Level
	}
	skillName := step.SkillName
	if node, ok := s.graph.Get(skillID); ok {
		skillName = node.Name
	}
	ws.Profile.Skills[skillID] = domain.UserSkill{
		SkillID:   skillID,
		SkillName: skillName,
		Level:     upgradedLevel,
		Years:     currOwned.Years,
	}
	ws.Profile.UpdatedAt = now

	reason := customReason
	if reason == "" {
		reason = fmt.Sprintf("Completed step: %s (%s)", skillName, step.TargetLevel.String())
	}

	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	newSteps, diff := planner.BuildPath(s.graph, ws.Profile, report, prevSteps, reason)
	if !wasAlreadyCompleted {
		if diff.PreviousNext == "" && prevUpNext != "" {
			diff.PreviousNext = prevUpNext
		}
		diff.HasChanges = true
	}

	if err := s.store.SaveWorkspace(ctx, ws.Profile, newSteps, &diff); err != nil {
		return "", domain.PathDiff{}, err
	}
	s.deleteCachedQuiz(ws.Profile.ID, skillID)
	return skillName, diff, nil
}

func (s *Server) handleReopenStep(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("skillID")))
	if err != nil || skillID <= 0 {
		http.Error(w, "invalid skillID", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	stepIdx := findStepIndex(ws.Steps, skillID)
	if stepIdx < 0 {
		http.Error(w, "learning path step not found", http.StatusNotFound)
		return
	}

	prevUpNext := ""
	for _, st := range ws.Steps {
		if st.Status == domain.StepUpNext {
			prevUpNext = st.SkillName
			break
		}
	}

	prevSteps := make([]domain.PathStep, len(ws.Steps))
	copy(prevSteps, ws.Steps)

	step := &prevSteps[stepIdx]
	wasCompleted := step.Status == domain.StepCompleted
	step.Status = domain.StepPending
	step.CompletedAt = nil

	// Revert profile skill proficiency back to step.FromLevel so gap analysis restores the step cleanly.
	if step.FromLevel <= domain.LevelNone {
		delete(ws.Profile.Skills, skillID)
	} else if curr, ok := ws.Profile.Skills[skillID]; ok {
		curr.Level = step.FromLevel
		ws.Profile.Skills[skillID] = curr
	} else {
		ws.Profile.Skills[skillID] = domain.UserSkill{
			SkillID:   skillID,
			SkillName: step.SkillName,
			Level:     step.FromLevel,
		}
	}
	ws.Profile.UpdatedAt = time.Now().UTC()

	reason := fmt.Sprintf("Reopened step: %s", step.SkillName)
	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	newSteps, diff := planner.BuildPath(s.graph, ws.Profile, report, prevSteps, reason)
	if wasCompleted {
		if diff.PreviousNext == "" && prevUpNext != "" {
			diff.PreviousNext = prevUpNext
		}
		diff.HasChanges = true
	}

	if err := s.store.SaveWorkspace(r.Context(), ws.Profile, newSteps, &diff); err != nil {
		s.handleError(w, r, err)
		return
	}
	s.deleteCachedQuiz(ws.Profile.ID, skillID)

	flash := &FlashMessage{
		Kind:  "info",
		Title: reason,
		Body:  diff.Summary,
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleGetQuiz(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("skillID")))
	if err != nil || skillID <= 0 {
		http.Error(w, "invalid skillID", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	stepIdx := findStepIndex(ws.Steps, skillID)
	if stepIdx < 0 {
		http.Error(w, "learning path step not found", http.StatusNotFound)
		return
	}

	quiz, err := s.coach.GenerateQuiz(r.Context(), ws.Profile, ws.Steps[stepIdx])
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	s.putCachedQuiz(ws.Profile.ID, skillID, quiz)

	qv := buildQuizView(ws.Profile.ID, quiz, nil, false, s.coach.Status())
	if isHTMX(r) {
		s.renderTemplate(w, http.StatusOK, "quiz", qv)
		return
	}

	fullView, err := s.buildWorkspaceView(r.Context(), ws.Profile.ID, nil, &qv)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	s.renderTemplate(w, http.StatusOK, "layout", fullView)
}

func (s *Server) handleSubmitQuiz(w http.ResponseWriter, r *http.Request) {
	if err := parsePostForm(w, r); err != nil {
		http.Error(w, "invalid form payload", http.StatusBadRequest)
		return
	}
	profileID := strings.TrimSpace(r.PathValue("id"))
	skillID, err := strconv.Atoi(strings.TrimSpace(r.PathValue("skillID")))
	if err != nil || skillID <= 0 {
		http.Error(w, "invalid skillID", http.StatusBadRequest)
		return
	}

	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		s.handleError(w, r, err)
		return
	}
	stepIdx := findStepIndex(ws.Steps, skillID)
	if stepIdx < 0 {
		http.Error(w, "learning path step not found", http.StatusNotFound)
		return
	}

	quiz, cached := s.getCachedQuiz(ws.Profile.ID, skillID)
	if !cached {
		quiz, err = s.coach.GenerateQuiz(r.Context(), ws.Profile, ws.Steps[stepIdx])
		if err != nil {
			s.handleError(w, r, err)
			return
		}
		s.putCachedQuiz(ws.Profile.ID, skillID, quiz)
	}

	selected := make(map[int]int, len(quiz.Questions))
	for i := range quiz.Questions {
		field := fmt.Sprintf("q%d", i)
		raw := strings.TrimSpace(r.FormValue(field))
		if raw == "" {
			selected[i] = -1
			continue
		}
		val, convErr := strconv.Atoi(raw)
		if convErr != nil {
			selected[i] = -1
			continue
		}
		selected[i] = val
	}

	qv := buildQuizView(ws.Profile.ID, quiz, selected, true, s.coach.Status())
	if !qv.AllCorrect {
		if isHTMX(r) {
			s.renderTemplate(w, http.StatusOK, "quiz", qv)
			return
		}
		fullView, err := s.buildWorkspaceView(r.Context(), ws.Profile.ID, nil, &qv)
		if err != nil {
			s.handleError(w, r, err)
			return
		}
		s.renderTemplate(w, http.StatusOK, "layout", fullView)
		return
	}

	reason := fmt.Sprintf("Verified & completed %s via %d/%d readiness quiz", ws.Steps[stepIdx].SkillName, qv.Score, qv.Total)
	stepName, diff, err := s.completeProfileStep(r.Context(), ws, skillID, reason)
	if err != nil {
		s.handleError(w, r, err)
		return
	}

	flash := &FlashMessage{
		Kind:  "success",
		Title: fmt.Sprintf("Readiness Quiz Passed (%d/%d) — %s Completed!", qv.Score, qv.Total, stepName),
		Body:  diff.Summary,
	}

	if isHTMX(r) {
		w.Header().Set("HX-Retarget", "#workspace")
		w.Header().Set("HX-Reswap", "outerHTML")
	}
	s.renderWorkspaceResponse(w, r, ws.Profile.ID, false, flash)
}

func (s *Server) handleSetFault(w http.ResponseWriter, r *http.Request) {
	if err := parsePostForm(w, r); err != nil {
		http.Error(w, "invalid form payload", http.StatusBadRequest)
		return
	}
	mode := domain.FaultMode(strings.TrimSpace(r.FormValue("mode")))
	switch mode {
	case domain.FaultNone, domain.FaultHTTP503, domain.FaultHTTP429, domain.FaultTimeout, domain.FaultCorruptJSON:
	default:
		http.Error(w, "invalid fault mode", http.StatusBadRequest)
		return
	}

	s.coach.SetFaultMode(mode)
	profileID := strings.TrimSpace(r.FormValue("profile_id"))

	var flash *FlashMessage
	if mode == domain.FaultNone {
		flash = &FlashMessage{
			Kind:  "success",
			Title: "Fault injection cleared",
			Body:  "Upstream LLM transport restored to healthy mode.",
		}
	} else {
		flash = &FlashMessage{
			Kind:  "warning",
			Title: fmt.Sprintf("Fault injection active: %s", mode),
			Body:  "Trigger any Gemini coaching, custom goal, or quiz action to observe retry backoff, circuit breaking, and FallbackCoach recovery.",
		}
	}
	s.renderWorkspaceResponse(w, r, profileID, false, flash)
}

func (s *Server) handleResetAgent(w http.ResponseWriter, r *http.Request) {
	_ = parsePostForm(w, r)
	s.coach.ResetCircuit()
	profileID := strings.TrimSpace(r.FormValue("profile_id"))

	flash := &FlashMessage{
		Kind:  "success",
		Title: "Circuit breaker reset to CLOSED",
		Body:  "Cleared fault injection and failure counters; live Gemini requests are re-enabled.",
	}
	s.renderWorkspaceResponse(w, r, profileID, false, flash)
}

func (s *Server) handleAPIHealth(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, apiHealthResponse{
		Status:       "ok",
		SkillsLoaded: len(s.graph.All()),
		Agent:        s.coach.Status(),
	})
}

func (s *Server) handleAPIProfile(w http.ResponseWriter, r *http.Request) {
	profileID := strings.TrimSpace(r.PathValue("id"))
	ws, err := s.store.GetWorkspace(r.Context(), profileID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "profile not found"})
			return
		}
		s.logger.Error("load workspace for api failed",
			slog.String("profile_id", profileID),
			slog.String("error", err.Error()),
		)
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}

	report := planner.AnalyzeGaps(s.graph, ws.Profile)
	s.writeJSON(w, http.StatusOK, apiProfileResponse{
		Profile:   ws.Profile,
		GapReport: report,
		Steps:     ws.Steps,
		LastDiff:  ws.LastDiff,
		History:   ws.History,
		Agent:     s.coach.Status(),
	})
}

func (s *Server) handleError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, domain.ErrInvalidInput):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		s.logger.Error("request failed",
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.String("error", err.Error()),
		)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func buildQuizView(
	profileID string,
	quiz domain.VerificationQuiz,
	selected map[int]int,
	submitted bool,
	agent domain.AgentStatus,
) QuizView {
	items := make([]QuizQuestionFeedback, 0, len(quiz.Questions))
	score := 0
	for i, q := range quiz.Questions {
		sel := -1
		if selected != nil {
			if v, ok := selected[i]; ok {
				sel = v
			}
		}
		correct := submitted && sel == q.CorrectIndex
		if correct {
			score++
		}
		items = append(items, QuizQuestionFeedback{
			Index:         i,
			FieldName:     fmt.Sprintf("q%d", i),
			Question:      q,
			SelectedIndex: sel,
			IsSubmitted:   submitted,
			IsCorrect:     correct,
		})
	}
	total := len(quiz.Questions)
	return QuizView{
		ProfileID:  profileID,
		Quiz:       quiz,
		Items:      items,
		Submitted:  submitted,
		Score:      score,
		Total:      total,
		AllCorrect: submitted && total > 0 && score == total,
		Agent:      agent,
	}
}

func findStepIndex(steps []domain.PathStep, skillID int) int {
	for i := range steps {
		if steps[i].SkillID == skillID {
			return i
		}
	}
	return -1
}

func parsePostForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	return r.ParseForm()
}

func parseYearsField(primary, fallback string) float64 {
	raw := strings.TrimSpace(primary)
	if raw == "" {
		raw = strings.TrimSpace(fallback)
	}
	if raw == "" {
		return 0
	}
	val, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0
	}
	if val > 60 {
		return 60
	}
	return math.Round(val*10) / 10
}

func slugifyID(input string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(input)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 24 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "custom"
	}
	return out
}

func truncateText(s string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(s))
	if maxRunes <= 1 || len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes-1]) + "…"
}
