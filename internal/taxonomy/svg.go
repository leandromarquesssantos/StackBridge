package taxonomy

import (
	"fmt"
	"sort"

	"stackbridge/internal/domain"
)

const (
	svgNodeW   = 152
	svgNodeH   = 54
	svgHGap    = 24
	svgVGap    = 56
	svgPadX    = 28
	svgPadY    = 28
	svgBandGap = 44
	svgMaxRowW = 980
)

// SVGNode holds layout coordinates and visual status metadata for one skill node.
type SVGNode struct {
	SkillID     int    `json:"skill_id"`
	Name        string `json:"name"`
	X           int    `json:"x"`
	Y           int    `json:"y"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	StatusClass string `json:"status_class"`
	LevelBadge  string `json:"level_badge"`
}

// SVGEdge represents a directed parent-to-child prerequisite edge in the SVG diagram.
type SVGEdge struct {
	FromID int    `json:"from_id"`
	ToID   int    `json:"to_id"`
	X1     int    `json:"x1"`
	Y1     int    `json:"y1"`
	X2     int    `json:"x2"`
	Y2     int    `json:"y2"`
	PathD  string `json:"path_d"`
}

// SVGDiagram contains all positioned nodes, edges, and viewBox dimensions for rendering.
type SVGDiagram struct {
	Width  int       `json:"width"`
	Height int       `json:"height"`
	Nodes  []SVGNode `json:"nodes"`
	Edges  []SVGEdge `json:"edges"`
}

// BuildSVG computes a zero-overlap layered forest SVG diagram covering all skills in
// report.Items plus their taxonomy ancestors so prerequisite trees connect cleanly.
func BuildSVG(g *Graph, report domain.GapReport, steps []domain.PathStep) SVGDiagram {
	if g == nil || len(report.Items) == 0 {
		return SVGDiagram{
			Width:  640,
			Height: 160,
			Nodes:  []SVGNode{},
			Edges:  []SVGEdge{},
		}
	}

	activeNodes := make(map[int]domain.SkillNode)
	gapByID := make(map[int]domain.GapItem, len(report.Items))
	for _, item := range report.Items {
		gapByID[item.SkillID] = item
		node, ok := g.Get(item.SkillID)
		if !ok {
			continue
		}
		activeNodes[node.ID] = node
		for _, anc := range g.Ancestors(node.ID) {
			activeNodes[anc.ID] = anc
		}
	}

	if len(activeNodes) == 0 {
		return SVGDiagram{
			Width:  640,
			Height: 160,
			Nodes:  []SVGNode{},
			Edges:  []SVGEdge{},
		}
	}

	stepByID := make(map[int]domain.PathStep, len(steps))
	for _, st := range steps {
		stepByID[st.SkillID] = st
	}

	activeChildren := make(map[int][]domain.SkillNode)
	var roots []domain.SkillNode
	for _, node := range activeNodes {
		if node.ParentID != nil {
			if _, parentActive := activeNodes[*node.ParentID]; parentActive {
				activeChildren[*node.ParentID] = append(activeChildren[*node.ParentID], node)
				continue
			}
		}
		roots = append(roots, node)
	}

	for pid := range activeChildren {
		sortNodesByName(activeChildren[pid])
	}

	// Sort roots so connected multi-node trees appear first, then standalone roots alphabetically.
	sort.Slice(roots, func(i, j int) bool {
		hi := len(activeChildren[roots[i].ID]) > 0
		hj := len(activeChildren[roots[j].ID]) > 0
		if hi != hj {
			return hi
		}
		return roots[i].Name < roots[j].Name
	})

	widthMemo := make(map[int]int, len(activeNodes))
	var subtreeWidth func(id int) int
	subtreeWidth = func(id int) int {
		if w, ok := widthMemo[id]; ok {
			return w
		}
		kids := activeChildren[id]
		if len(kids) == 0 {
			widthMemo[id] = svgNodeW
			return svgNodeW
		}
		total := 0
		for i, k := range kids {
			if i > 0 {
				total += svgHGap
			}
			total += subtreeWidth(k.ID)
		}
		if total < svgNodeW {
			total = svgNodeW
		}
		widthMemo[id] = total
		return total
	}

	var subtreeMaxDepth func(id int) int
	subtreeMaxDepth = func(id int) int {
		kids := activeChildren[id]
		if len(kids) == 0 {
			return 0
		}
		maxChild := 0
		for _, k := range kids {
			if d := subtreeMaxDepth(k.ID); d > maxChild {
				maxChild = d
			}
		}
		return 1 + maxChild
	}

	placedByID := make(map[int]SVGNode, len(activeNodes))
	nodes := make([]SVGNode, 0, len(activeNodes))
	edges := make([]SVGEdge, 0, len(activeNodes))

	var placeSubtree func(id, leftX, bandTopY, localDepth int)
	placeSubtree = func(id, leftX, bandTopY, localDepth int) {
		node := activeNodes[id]
		subW := subtreeWidth(id)
		nodeX := leftX + (subW-svgNodeW)/2
		nodeY := bandTopY + localDepth*(svgNodeH+svgVGap)

		statusClass, levelBadge := classifySVGNode(id, gapByID, stepByID)
		svgNode := SVGNode{
			SkillID:     node.ID,
			Name:        node.Name,
			X:           nodeX,
			Y:           nodeY,
			Width:       svgNodeW,
			Height:      svgNodeH,
			StatusClass: statusClass,
			LevelBadge:  levelBadge,
		}
		placedByID[id] = svgNode
		nodes = append(nodes, svgNode)

		childLeft := leftX
		for _, child := range activeChildren[id] {
			cw := subtreeWidth(child.ID)
			placeSubtree(child.ID, childLeft, bandTopY, localDepth+1)
			placedChild := placedByID[child.ID]

			x1 := svgNode.X + svgNode.Width/2
			y1 := svgNode.Y + svgNode.Height
			x2 := placedChild.X + placedChild.Width/2
			y2 := placedChild.Y
			midY := (y1 + y2) / 2
			edges = append(edges, SVGEdge{
				FromID: svgNode.SkillID,
				ToID:   placedChild.SkillID,
				X1:     x1,
				Y1:     y1,
				X2:     x2,
				Y2:     y2,
				PathD:  fmt.Sprintf("M %d %d C %d %d, %d %d, %d %d", x1, y1, x1, midY, x2, midY, x2, y2),
			})

			childLeft += cw + svgHGap
		}
	}

	cursorX := svgPadX
	bandTopY := svgPadY
	currentBandMaxH := 0
	maxRight := 0

	for _, root := range roots {
		rw := subtreeWidth(root.ID)
		maxDepth := subtreeMaxDepth(root.ID)
		treeH := (maxDepth+1)*svgNodeH + maxDepth*svgVGap

		if cursorX > svgPadX && cursorX+rw+svgPadX > svgMaxRowW {
			bandTopY += currentBandMaxH + svgBandGap
			cursorX = svgPadX
			currentBandMaxH = 0
		}

		placeSubtree(root.ID, cursorX, bandTopY, 0)
		if cursorX+rw > maxRight {
			maxRight = cursorX + rw
		}
		if treeH > currentBandMaxH {
			currentBandMaxH = treeH
		}
		cursorX += rw + svgHGap
	}

	totalW := maxRight + svgPadX
	if totalW < 420 {
		totalW = 420
	}
	totalH := bandTopY + currentBandMaxH + svgPadY
	if totalH < 140 {
		totalH = 140
	}

	return SVGDiagram{
		Width:  totalW,
		Height: totalH,
		Nodes:  nodes,
		Edges:  edges,
	}
}

func classifySVGNode(
	id int,
	gapByID map[int]domain.GapItem,
	stepByID map[int]domain.PathStep,
) (statusClass string, levelBadge string) {
	item, hasGap := gapByID[id]
	step, hasStep := stepByID[id]

	if hasStep {
		switch step.Status {
		case domain.StepCompleted:
			lvl := step.TargetLevel
			if hasGap && item.CurrentLevel > lvl {
				lvl = item.CurrentLevel
			}
			return "mastered", fmt.Sprintf("L%d", lvl)
		case domain.StepUpNext:
			fromLvl := step.FromLevel
			if hasGap {
				fromLvl = item.CurrentLevel
			}
			return "up_next", fmt.Sprintf("L%d->L%d", fromLvl, step.TargetLevel)
		}
	}

	if hasGap {
		switch item.Kind {
		case domain.GapMastered:
			lvl := item.CurrentLevel
			if item.TargetLevel > lvl {
				lvl = item.TargetLevel
			}
			return "mastered", fmt.Sprintf("L%d", lvl)
		case domain.GapLevelUp:
			return "level_up", fmt.Sprintf("L%d->L%d", item.CurrentLevel, item.TargetLevel)
		default:
			return "missing", fmt.Sprintf("L%d->L%d", item.CurrentLevel, item.TargetLevel)
		}
	}

	// Ancestor included solely to connect an active subtree when excluded from gap scope.
	return "missing", "L0"
}
