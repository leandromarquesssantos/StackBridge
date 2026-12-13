package planner

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"stackbridge/internal/domain"
	"stackbridge/internal/taxonomy"
)

type effectiveTarget struct {
	level  domain.SkillLevel
	source domain.GapSource
}

// AnalyzeGaps computes Missing, LevelUp, and Mastered skill requirements for profile
// by combining goal targets, manual include/exclude overrides, and non-excluded taxonomy ancestors.
func AnalyzeGaps(g *taxonomy.Graph, profile domain.SkillProfile) domain.GapReport {
	report := domain.GapReport{
		Items:    []domain.GapItem{},
		Excluded: []domain.SkillNode{},
	}
	if g == nil {
		return report
	}

	excluded := make(map[int]bool)
	for skillID, ov := range profile.Overrides {
		if ov.Action != domain.OverrideExclude {
			continue
		}
		id := skillID
		if ov.SkillID != 0 {
			id = ov.SkillID
		}
		if node, ok := g.Get(id); ok && !excluded[node.ID] {
			excluded[node.ID] = true
			report.Excluded = append(report.Excluded, node)
		}
	}
	sort.Slice(report.Excluded, func(i, j int) bool {
		li := strings.ToLower(report.Excluded[i].Name)
		lj := strings.ToLower(report.Excluded[j].Name)
		if li != lj {
			return li < lj
		}
		return report.Excluded[i].ID < report.Excluded[j].ID
	})

	effective := make(map[int]effectiveTarget)

	// 1. Direct goal targets.
	for _, t := range profile.Goal.Targets {
		if _, ok := g.Get(t.SkillID); !ok || excluded[t.SkillID] {
			continue
		}
		lvl := clampRequiredLevel(t.TargetLevel)
		if curr, exists := effective[t.SkillID]; exists {
			if lvl > curr.level {
				curr.level = lvl
				effective[t.SkillID] = curr
			}
			continue
		}
		effective[t.SkillID] = effectiveTarget{
			level:  lvl,
			source: domain.SourceGoal,
		}
	}

	// 2. Manual OverrideInclude additions or target-level raises.
	for skillID, ov := range profile.Overrides {
		if ov.Action != domain.OverrideInclude {
			continue
		}
		id := skillID
		if ov.SkillID != 0 {
			id = ov.SkillID
		}
		if _, ok := g.Get(id); !ok || excluded[id] {
			continue
		}
		lvl := clampRequiredLevel(ov.TargetLevel)
		if curr, exists := effective[id]; exists {
			if lvl > curr.level {
				curr.level = lvl
				effective[id] = curr
			}
			continue
		}
		effective[id] = effectiveTarget{
			level:  lvl,
			source: domain.SourceManualAdd,
		}
	}

	// 3. Ancestor prerequisite injection: required level is max(LevelBeginner, targetLevel-1).
	directSnapshot := make([]struct {
		id    int
		level domain.SkillLevel
	}, 0, len(effective))
	for id, entry := range effective {
		directSnapshot = append(directSnapshot, struct {
			id    int
			level domain.SkillLevel
		}{id: id, level: entry.level})
	}

	for _, active := range directSnapshot {
		reqLevel := active.level - 1
		if reqLevel < domain.LevelBeginner {
			reqLevel = domain.LevelBeginner
		}
		for _, anc := range g.Ancestors(active.id) {
			if excluded[anc.ID] {
				continue
			}
			if curr, exists := effective[anc.ID]; exists {
				if reqLevel > curr.level {
					curr.level = reqLevel
					effective[anc.ID] = curr
				}
				continue
			}
			effective[anc.ID] = effectiveTarget{
				level:  reqLevel,
				source: domain.SourcePrerequisite,
			}
		}
	}

	// 4. Classify against learner's owned skill levels.
	report.Items = make([]domain.GapItem, 0, len(effective))
	for id, entry := range effective {
		node, ok := g.Get(id)
		if !ok {
			continue
		}
		current := domain.LevelNone
		if us, hasSkill := profile.Skills[id]; hasSkill {
			current = domain.ParseLevel(int(us.Level))
		}

		var kind domain.GapKind
		switch {
		case current >= entry.level:
			kind = domain.GapMastered
			report.MasteredCount++
		case current > domain.LevelNone:
			kind = domain.GapLevelUp
			report.LevelUpCount++
		default:
			kind = domain.GapMissing
			report.MissingCount++
		}

		ancs := g.Ancestors(id)
		chain := make([]string, len(ancs))
		for i, a := range ancs {
			chain[i] = a.Name
		}

		var parentCopy *int
		if node.ParentID != nil {
			pid := *node.ParentID
			parentCopy = &pid
		}

		report.Items = append(report.Items, domain.GapItem{
			SkillID:       node.ID,
			SkillName:     node.Name,
			ParentID:      parentCopy,
			CurrentLevel:  current,
			TargetLevel:   entry.level,
			Kind:          kind,
			Source:        entry.source,
			AncestorChain: chain,
		})
	}

	// 5. Sort deterministically by depth ascending, GapKind severity priority, then Name.
	sort.Slice(report.Items, func(i, j int) bool {
		a, b := report.Items[i], report.Items[j]
		da, db := g.Depth(a.SkillID), g.Depth(b.SkillID)
		if da != db {
			return da < db
		}
		pa, pb := gapKindPriority(a.Kind), gapKindPriority(b.Kind)
		if pa != pb {
			return pa < pb
		}
		la, lb := strings.ToLower(a.SkillName), strings.ToLower(b.SkillName)
		if la != lb {
			return la < lb
		}
		return a.SkillID < b.SkillID
	})

	return report
}

func clampRequiredLevel(lvl domain.SkillLevel) domain.SkillLevel {
	clamped := domain.ParseLevel(int(lvl))
	if clamped < domain.LevelBeginner {
		return domain.LevelBeginner
	}
	return clamped
}

func gapKindPriority(k domain.GapKind) int {
	switch k {
	case domain.GapMissing:
		return 0
	case domain.GapLevelUp:
		return 1
	case domain.GapMastered:
		return 2
	default:
		return 3
	}
}

type stepCandidate struct {
	id          int
	name        string
	fromLevel   domain.SkillLevel
	targetLevel domain.SkillLevel
	kind        domain.GapKind
	source      domain.GapSource
	completed   bool
	hasPrev     bool
	prev        domain.PathStep
}

// BuildPath constructs a topologically ordered learning roadmap from report and profile,
// preserving completed steps and enriched bridge guidance from prevSteps, unlocking the
// next actionable step, and returning an explanatory PathDiff.
func BuildPath(
	g *taxonomy.Graph,
	profile domain.SkillProfile,
	report domain.GapReport,
	prevSteps []domain.PathStep,
	changeReason string,
) ([]domain.PathStep, domain.PathDiff) {
	if g == nil {
		return []domain.PathStep{}, domain.PathDiff{
			Reason:             changeReason,
			PreservedCompleted: []string{},
			AddedSkills:        []string{},
			RemovedSkills:      []string{},
			Summary:            "Taxonomy graph unavailable.",
			CreatedAt:          time.Now().UTC(),
		}
	}

	prevByID := make(map[int]domain.PathStep, len(prevSteps))
	for _, st := range prevSteps {
		prevByID[st.SkillID] = st
	}

	excludedSet := make(map[int]bool, len(report.Excluded))
	for _, ex := range report.Excluded {
		excludedSet[ex.ID] = true
	}

	candidates := make(map[int]stepCandidate)
	for _, item := range report.Items {
		if _, ok := g.Get(item.SkillID); !ok {
			continue
		}
		prev, hasPrev := prevByID[item.SkillID]
		wasCompleted := hasPrev && prev.Status == domain.StepCompleted &&
			(item.Kind == domain.GapMastered || prev.TargetLevel >= item.TargetLevel)

		// Baseline mastered skills (not completed as part of the learning path) do not need steps.
		if item.Kind == domain.GapMastered && !wasCompleted {
			continue
		}

		fromLvl := item.CurrentLevel
		targetLvl := item.TargetLevel
		if wasCompleted {
			fromLvl = prev.FromLevel
			if prev.TargetLevel > targetLvl {
				targetLvl = prev.TargetLevel
			}
		}

		candidates[item.SkillID] = stepCandidate{
			id:          item.SkillID,
			name:        item.SkillName,
			fromLevel:   fromLvl,
			targetLevel: targetLvl,
			kind:        item.Kind,
			source:      item.Source,
			completed:   wasCompleted,
			hasPrev:     hasPrev,
			prev:        prev,
		}
	}

	// Preserve previously completed steps that the learner mastered via completion even if
	// downstream goal targets shifted, unless the learner explicitly excluded that skill.
	for _, prev := range prevSteps {
		if prev.Status != domain.StepCompleted || excludedSet[prev.SkillID] {
			continue
		}
		if _, already := candidates[prev.SkillID]; already {
			continue
		}
		node, ok := g.Get(prev.SkillID)
		if !ok {
			continue
		}
		userLvl := domain.LevelNone
		if us, hasSkill := profile.Skills[prev.SkillID]; hasSkill {
			userLvl = domain.ParseLevel(int(us.Level))
		}
		if userLvl >= prev.TargetLevel && prev.TargetLevel > domain.LevelNone {
			src := prev.Source
			if src == "" {
				src = domain.SourceGoal
			}
			candidates[prev.SkillID] = stepCandidate{
				id:          node.ID,
				name:        node.Name,
				fromLevel:   prev.FromLevel,
				targetLevel: prev.TargetLevel,
				kind:        domain.GapMastered,
				source:      src,
				completed:   true,
				hasPrev:     true,
				prev:        prev,
			}
		}
	}

	// Build DAG edges among active path candidates: every ancestor A in candidates precedes B.
	prereqIDs := make(map[int][]int, len(candidates))
	prereqNames := make(map[int][]string, len(candidates))
	dependents := make(map[int][]int, len(candidates))
	inDegree := make(map[int]int, len(candidates))

	for id := range candidates {
		prereqIDs[id] = []int{}
		prereqNames[id] = []string{}
		for _, anc := range g.Ancestors(id) {
			if _, inPath := candidates[anc.ID]; inPath {
				prereqIDs[id] = append(prereqIDs[id], anc.ID)
				prereqNames[id] = append(prereqNames[id], anc.Name)
				dependents[anc.ID] = append(dependents[anc.ID], id)
				inDegree[id]++
			}
		}
	}

	// Deterministic Kahn topological sort.
	ready := make([]int, 0, len(candidates))
	for id := range candidates {
		if inDegree[id] == 0 {
			ready = append(ready, id)
		}
	}

	compareReady := func(idA, idB int) bool {
		a, b := candidates[idA], candidates[idB]
		if a.completed != b.completed {
			return a.completed
		}
		da, db := g.Depth(idA), g.Depth(idB)
		if da != db {
			return da < db
		}
		pa, pb := gapKindPriority(a.kind), gapKindPriority(b.kind)
		if pa != pb {
			return pa < pb
		}
		unlocksA := len(dependents[idA]) > 0
		unlocksB := len(dependents[idB]) > 0
		if unlocksA != unlocksB {
			return unlocksA
		}
		la, lb := strings.ToLower(a.name), strings.ToLower(b.name)
		if la != lb {
			return la < lb
		}
		return idA < idB
	}

	orderedIDs := make([]int, 0, len(candidates))
	for len(ready) > 0 {
		sort.Slice(ready, func(i, j int) bool {
			return compareReady(ready[i], ready[j])
		})
		pick := ready[0]
		ready = ready[1:]
		orderedIDs = append(orderedIDs, pick)

		for _, dep := range dependents[pick] {
			inDegree[dep]--
			if inDegree[dep] == 0 {
				ready = append(ready, dep)
			}
		}
	}

	completedSet := make(map[int]bool, len(orderedIDs))
	for id, cand := range candidates {
		if cand.completed {
			completedSet[id] = true
		}
	}

	topSkills := topOwnedSkillNames(g, profile, 2)
	steps := make([]domain.PathStep, 0, len(orderedIDs))
	assignedUpNext := false

	for idx, id := range orderedIDs {
		cand := candidates[id]
		node, _ := g.Get(id)

		var status domain.StepStatus
		var completedAt *time.Time
		if cand.completed {
			status = domain.StepCompleted
			if cand.prev.CompletedAt != nil {
				ts := *cand.prev.CompletedAt
				completedAt = &ts
			}
		} else {
			prereqsDone := true
			for _, pid := range prereqIDs[id] {
				if !completedSet[pid] {
					prereqsDone = false
					break
				}
			}
			if !assignedUpNext && prereqsDone {
				status = domain.StepUpNext
				assignedUpNext = true
			} else {
				status = domain.StepPending
			}
		}

		depth := g.Depth(id)
		phase := assignPhase(depth, cand.targetLevel, cand.source, len(dependents[id]) > 0)
		hours := estimateHours(cand.fromLevel, cand.targetLevel, depth)

		milestone := defaultMilestoneTask(g, node, cand.targetLevel)
		if cand.completed && cand.prev.MilestoneTask != "" {
			milestone = cand.prev.MilestoneTask
		}

		bridge := defaultBridgeGuide(g, profile, node, cand.fromLevel, cand.targetLevel, topSkills)
		if cand.hasPrev && cand.prev.Bridge.Analogy != "" {
			if cand.prev.Bridge.Source == "gemini" || cand.completed {
				bridge = cand.prev.Bridge
			}
		}

		steps = append(steps, domain.PathStep{
			OrderIndex:        idx + 1,
			SkillID:           id,
			SkillName:         cand.name,
			Phase:             phase,
			FromLevel:         cand.fromLevel,
			TargetLevel:       cand.targetLevel,
			Status:            status,
			Source:            cand.source,
			PrerequisiteIDs:   prereqIDs[id],
			PrerequisiteNames: prereqNames[id],
			EstimatedHours:    hours,
			MilestoneTask:     milestone,
			Bridge:            bridge,
			CompletedAt:       completedAt,
		})
	}

	diff := computePathDiff(prevSteps, steps, changeReason)
	return steps, diff
}

func assignPhase(depth int, targetLevel domain.SkillLevel, source domain.GapSource, hasDependents bool) string {
	if source == domain.SourcePrerequisite || (depth == 0 && (targetLevel <= domain.LevelBeginner || hasDependents)) {
		return "Phase 1: Foundations"
	}
	if depth >= 2 || targetLevel >= domain.LevelAdvanced {
		return "Phase 3: Applied Architecture"
	}
	return "Phase 2: Core Stack"
}

func estimateHours(fromLevel, targetLevel domain.SkillLevel, depth int) int {
	delta := int(targetLevel) - int(fromLevel)
	if delta < 1 {
		delta = 1
	}
	hours := delta*3 + int(targetLevel) + depth - 1
	if hours < 3 {
		return 3
	}
	if hours > 12 {
		return 12
	}
	return hours
}

func topOwnedSkillNames(g *taxonomy.Graph, profile domain.SkillProfile, limit int) []string {
	if len(profile.Skills) == 0 || limit <= 0 {
		return []string{}
	}
	type owned struct {
		id    int
		name  string
		level domain.SkillLevel
		years float64
	}
	list := make([]owned, 0, len(profile.Skills))
	for id, us := range profile.Skills {
		lvl := domain.ParseLevel(int(us.Level))
		if lvl <= domain.LevelNone {
			continue
		}
		name := strings.TrimSpace(us.SkillName)
		if node, ok := g.Get(id); ok && name == "" {
			name = node.Name
		} else if node, ok := g.Get(us.SkillID); ok && name == "" {
			name = node.Name
		}
		if name == "" {
			continue
		}
		skillID := id
		if us.SkillID != 0 {
			skillID = us.SkillID
		}
		list = append(list, owned{
			id:    skillID,
			name:  name,
			level: lvl,
			years: us.Years,
		})
	}

	sort.Slice(list, func(i, j int) bool {
		if list[i].level != list[j].level {
			return list[i].level > list[j].level
		}
		if list[i].years != list[j].years {
			return list[i].years > list[j].years
		}
		li, lj := strings.ToLower(list[i].name), strings.ToLower(list[j].name)
		if li != lj {
			return li < lj
		}
		return list[i].id < list[j].id
	})

	out := make([]string, 0, limit)
	for _, item := range list {
		out = append(out, item.name)
		if len(out) == limit {
			break
		}
	}
	return out
}

func defaultMilestoneTask(g *taxonomy.Graph, node domain.SkillNode, targetLevel domain.SkillLevel) string {
	family := strings.ToLower(g.RootFamily(node.ID))
	lowerName := strings.ToLower(node.Name)

	switch {
	case lowerName == "golang":
		return fmt.Sprintf("Build and test a concurrent Go HTTP service module at %s proficiency using context cancellation, explicit error wrapping, and table-driven tests.", targetLevel.String())
	case family == "sql":
		return fmt.Sprintf("Design parameterized %s queries, schema migrations, and index plans verified against transactional integration cases (%s).", node.Name, targetLevel.String())
	case lowerName == "docker" || family == "devops":
		return fmt.Sprintf("Author a reproducible %s configuration with health checks, least-privilege defaults, and automated validation (%s).", node.Name, targetLevel.String())
	case family == "javascript" || family == "css" || lowerName == "html":
		return fmt.Sprintf("Implement a typed, responsive %s feature slice with clean state boundaries and deterministic component tests (%s).", node.Name, targetLevel.String())
	case family == "python" || family == "ai" || lowerName == "rag" || lowerName == "prompt engineering":
		return fmt.Sprintf("Build an evaluated %s pipeline with structured schemas, timeout/fallback guards, and reproducible fixtures (%s).", node.Name, targetLevel.String())
	case family == "qa":
		return fmt.Sprintf("Create a deterministic %s verification suite covering happy-path contracts and failure assertions in CI (%s).", node.Name, targetLevel.String())
	default:
		switch targetLevel {
		case domain.LevelBeginner:
			return fmt.Sprintf("Build a focused starter exercise demonstrating core %s syntax, workflow conventions, and local verification.", node.Name)
		case domain.LevelAdvanced:
			return fmt.Sprintf("Architect a production-grade %s workflow handling failure modes, observability, and performance trade-offs.", node.Name)
		default:
			return fmt.Sprintf("Implement and test an integration-ready %s component with explicit error handling and automated checks.", node.Name)
		}
	}
}

func defaultBridgeGuide(
	g *taxonomy.Graph,
	profile domain.SkillProfile,
	node domain.SkillNode,
	fromLevel, targetLevel domain.SkillLevel,
	topSkills []string,
) domain.BridgeGuide {
	anchors := make([]string, 0, 2)
	for _, s := range topSkills {
		if !strings.EqualFold(s, node.Name) {
			anchors = append(anchors, s)
		}
	}
	if len(anchors) == 0 && len(topSkills) > 0 {
		anchors = append(anchors, topSkills[0])
	}

	anchorText := strings.TrimSpace(profile.HomeStack)
	if len(anchors) == 2 {
		anchorText = anchors[0] + " and " + anchors[1]
	} else if len(anchors) == 1 {
		anchorText = anchors[0]
	} else if anchorText == "" {
		anchorText = "your core engineering background"
	}

	family := g.RootFamily(node.ID)
	var shift string
	switch strings.ToLower(family) {
	case "golang":
		shift = fmt.Sprintf("Shift from exception hierarchies or dynamic dispatch in %s toward small interfaces, value semantics, and explicit (result, error) control flow in %s.", anchorText, node.Name)
	case "javascript":
		shift = fmt.Sprintf("Shift from %s runtime assumptions toward %s event-loop async boundaries, structural typing, and declarative module composition.", anchorText, node.Name)
	case "devops", "docker", "aws":
		shift = fmt.Sprintf("Shift from imperative local setup in %s toward declarative, idempotent %s state definitions and observable failure recovery.", anchorText, node.Name)
	case "sql":
		shift = fmt.Sprintf("Shift from in-memory collection filtering in %s toward set-based relational plans, indexing selectivity, and ACID isolation in %s.", anchorText, node.Name)
	case "ai", "python", "rag":
		shift = fmt.Sprintf("Shift from purely deterministic RPC calls in %s toward schema-validated %s prompts, retrieval grounding, and graceful fallback contracts.", anchorText, node.Name)
	default:
		shift = fmt.Sprintf("Translate architectural instincts from %s into idiomatic %s conventions while moving from %s to %s mastery.", anchorText, node.Name, fromLevel.String(), targetLevel.String())
	}

	analogy := fmt.Sprintf("Anchor %s (%s family) against your strengths in %s: map familiar request lifecycle, testing, and modularity patterns onto %s idioms.", node.Name, family, anchorText, node.Name)
	microTask := fmt.Sprintf("Spend 25 minutes implementing one small %s concept side-by-side with how you would express it in %s, then verify edge-case behavior.", node.Name, anchorText)

	return domain.BridgeGuide{
		FromSkills:       anchors,
		Analogy:          analogy,
		MentalModelShift: shift,
		MicroTask:        microTask,
		Source:           "fallback",
	}
}

func computePathDiff(prevSteps, newSteps []domain.PathStep, reason string) domain.PathDiff {
	diff := domain.PathDiff{
		Reason:             reason,
		PreservedCompleted: []string{},
		AddedSkills:        []string{},
		RemovedSkills:      []string{},
		CreatedAt:          time.Now().UTC(),
	}

	for _, st := range newSteps {
		if st.Status == domain.StepUpNext {
			diff.NewNext = st.SkillName
			break
		}
	}

	if len(prevSteps) == 0 {
		diff.HasChanges = false
		if len(newSteps) == 0 {
			diff.Summary = "All target skills are already mastered — no additional learning steps required."
		} else if diff.NewNext != "" {
			diff.Summary = fmt.Sprintf("Generated initial learning path with %d steps; next up is %s.", len(newSteps), diff.NewNext)
		} else {
			diff.Summary = fmt.Sprintf("Generated learning path with %d steps.", len(newSteps))
		}
		return diff
	}

	prevByID := make(map[int]domain.PathStep, len(prevSteps))
	for _, st := range prevSteps {
		prevByID[st.SkillID] = st
		if st.Status == domain.StepUpNext && diff.PreviousNext == "" {
			diff.PreviousNext = st.SkillName
		}
	}

	newByID := make(map[int]domain.PathStep, len(newSteps))
	addedSteps := make([]domain.PathStep, 0)
	for _, st := range newSteps {
		newByID[st.SkillID] = st
		if prev, ok := prevByID[st.SkillID]; ok {
			if st.Status == domain.StepCompleted && prev.Status == domain.StepCompleted {
				diff.PreservedCompleted = append(diff.PreservedCompleted, st.SkillName)
			}
		} else {
			diff.AddedSkills = append(diff.AddedSkills, st.SkillName)
			addedSteps = append(addedSteps, st)
		}
	}

	for _, prev := range prevSteps {
		if _, ok := newByID[prev.SkillID]; !ok {
			diff.RemovedSkills = append(diff.RemovedSkills, prev.SkillName)
		}
	}

	hasChanges := len(diff.AddedSkills) > 0 ||
		len(diff.RemovedSkills) > 0 ||
		diff.PreviousNext != diff.NewNext ||
		len(prevSteps) != len(newSteps)

	if !hasChanges {
		for i := range newSteps {
			if prevSteps[i].SkillID != newSteps[i].SkillID ||
				prevSteps[i].Status != newSteps[i].Status ||
				prevSteps[i].TargetLevel != newSteps[i].TargetLevel {
				hasChanges = true
				break
			}
		}
	}
	diff.HasChanges = hasChanges

	if !hasChanges {
		diff.Summary = "Learning path unchanged."
		return diff
	}

	var clauses []string
	if n := len(diff.PreservedCompleted); n == 1 {
		clauses = append(clauses, fmt.Sprintf("Preserved 1 completed step (%s)", diff.PreservedCompleted[0]))
	} else if n > 1 {
		clauses = append(clauses, fmt.Sprintf("Preserved %d completed steps", n))
	}

	if len(addedSteps) > 0 {
		prereqClause := describeInsertedPrerequisite(addedSteps, newSteps)
		if prereqClause != "" {
			clauses = append(clauses, prereqClause)
		} else {
			clauses = append(clauses, fmt.Sprintf("added %s", strings.Join(diff.AddedSkills, ", ")))
		}
	}

	if len(diff.RemovedSkills) > 0 {
		clauses = append(clauses, fmt.Sprintf("removed %s", strings.Join(diff.RemovedSkills, ", ")))
	}

	if diff.NewNext != "" {
		if diff.PreviousNext != "" && diff.PreviousNext != diff.NewNext {
			clauses = append(clauses, fmt.Sprintf("next up is now %s (was %s)", diff.NewNext, diff.PreviousNext))
		} else {
			clauses = append(clauses, fmt.Sprintf("next up is now %s", diff.NewNext))
		}
	} else if len(newSteps) > 0 {
		clauses = append(clauses, "all learning path steps are now completed")
	}

	summary := strings.Join(clauses, "; ")
	if summary != "" {
		summary = strings.ToUpper(summary[:1]) + summary[1:] + "."
	} else {
		summary = "Recalculated learning path order and progress."
	}
	diff.Summary = summary
	return diff
}

func describeInsertedPrerequisite(addedSteps, newSteps []domain.PathStep) string {
	// Check if an added prerequisite precedes one of its dependents in newSteps.
	if len(addedSteps) == 1 && addedSteps[0].Source == domain.SourcePrerequisite {
		prereq := addedSteps[0]
		for _, st := range newSteps {
			for _, pid := range st.PrerequisiteIDs {
				if pid == prereq.SkillID {
					return fmt.Sprintf("inserted prerequisite %s before %s", prereq.SkillName, st.SkillName)
				}
			}
		}
	}
	// Or if 2 skills were added where one is a prerequisite of the other (e.g. adding PostgreSQL pulls in SQL).
	if len(addedSteps) == 2 {
		first, second := addedSteps[0], addedSteps[1]
		if first.Source == domain.SourcePrerequisite {
			for _, pid := range second.PrerequisiteIDs {
				if pid == first.SkillID {
					return fmt.Sprintf("inserted prerequisite %s before %s", first.SkillName, second.SkillName)
				}
			}
		}
	}
	return ""
}
