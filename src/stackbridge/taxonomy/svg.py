"""Zero-overlap layered forest SVG diagram layout for skill prerequisite trees."""

from __future__ import annotations

from dataclasses import dataclass, field

from stackbridge.domain import GapItem, GapKind, GapReport, PathStep, SkillNode, StepStatus
from stackbridge.taxonomy.graph import SkillGraph, _sort_nodes_by_name

_SVG_NODE_W = 152
_SVG_NODE_H = 54
_SVG_H_GAP = 24
_SVG_V_GAP = 56
_SVG_PAD_X = 28
_SVG_PAD_Y = 28
_SVG_BAND_GAP = 44
_SVG_MAX_ROW_W = 980


@dataclass(frozen=True, slots=True)
class SVGNode:
    """Layout coordinates and visual status metadata for one skill node."""

    skill_id: int
    name: str
    x: int
    y: int
    width: int
    height: int
    status_class: str
    level_badge: str


@dataclass(frozen=True, slots=True)
class SVGEdge:
    """Directed parent-to-child prerequisite edge in the SVG diagram."""

    from_id: int
    to_id: int
    x1: int
    y1: int
    x2: int
    y2: int
    path_d: str


@dataclass(slots=True)
class SVGDiagram:
    """Positioned nodes, edges, and viewBox dimensions for SVG rendering."""

    width: int
    height: int
    nodes: list[SVGNode] = field(default_factory=list)
    edges: list[SVGEdge] = field(default_factory=list)


def _classify_svg_node(
    skill_id: int,
    gap_by_id: dict[int, GapItem],
    step_by_id: dict[int, PathStep],
) -> tuple[str, str]:
    item = gap_by_id.get(skill_id)
    step = step_by_id.get(skill_id)

    if step is not None:
        if step.status == StepStatus.COMPLETED:
            lvl = step.target_level
            if item is not None and item.current_level > lvl:
                lvl = item.current_level
            return "mastered", f"L{int(lvl)}"
        if step.status == StepStatus.UP_NEXT:
            from_lvl = item.current_level if item is not None else step.from_level
            return "up_next", f"L{int(from_lvl)}->L{int(step.target_level)}"

    if item is not None:
        if item.kind == GapKind.MASTERED:
            lvl = max(item.current_level, item.target_level)
            return "mastered", f"L{int(lvl)}"
        if item.kind == GapKind.LEVEL_UP:
            return "level_up", f"L{int(item.current_level)}->L{int(item.target_level)}"
        return "missing", f"L{int(item.current_level)}->L{int(item.target_level)}"

    return "missing", "L0"


def build_svg(
    graph: SkillGraph | None,
    report: GapReport,
    steps: list[PathStep],
) -> SVGDiagram:
    """Compute a zero-overlap layered forest SVG diagram covering report items and ancestors."""
    if graph is None or not report.items:
        return SVGDiagram(width=640, height=160)

    active_nodes: dict[int, SkillNode] = {}
    gap_by_id: dict[int, GapItem] = {}
    for item in report.items:
        gap_by_id[item.skill_id] = item
        node = graph.get(item.skill_id)
        if node is None:
            continue
        active_nodes[node.id] = node
        for anc in graph.ancestors(node.id):
            active_nodes[anc.id] = anc

    if not active_nodes:
        return SVGDiagram(width=640, height=160)

    step_by_id = {st.skill_id: st for st in steps}

    active_children: dict[int, list[SkillNode]] = {}
    roots: list[SkillNode] = []
    for node in active_nodes.values():
        if node.parent_id is not None and node.parent_id in active_nodes:
            active_children.setdefault(node.parent_id, []).append(node)
        else:
            roots.append(node)

    for kids in active_children.values():
        _sort_nodes_by_name(kids)

    roots.sort(key=lambda r: (0 if active_children.get(r.id) else 1, r.name))

    width_memo: dict[int, int] = {}

    def subtree_width(skill_id: int) -> int:
        if skill_id in width_memo:
            return width_memo[skill_id]
        kids = active_children.get(skill_id, [])
        if not kids:
            width_memo[skill_id] = _SVG_NODE_W
            return _SVG_NODE_W
        total = sum(subtree_width(k.id) for k in kids) + _SVG_H_GAP * (len(kids) - 1)
        total = max(total, _SVG_NODE_W)
        width_memo[skill_id] = total
        return total

    def subtree_max_depth(skill_id: int) -> int:
        kids = active_children.get(skill_id, [])
        if not kids:
            return 0
        return 1 + max(subtree_max_depth(k.id) for k in kids)

    placed_by_id: dict[int, SVGNode] = {}
    nodes: list[SVGNode] = []
    edges: list[SVGEdge] = []

    def place_subtree(skill_id: int, left_x: int, band_top_y: int, local_depth: int) -> None:
        node = active_nodes[skill_id]
        sub_w = subtree_width(skill_id)
        node_x = left_x + (sub_w - _SVG_NODE_W) // 2
        node_y = band_top_y + local_depth * (_SVG_NODE_H + _SVG_V_GAP)

        status_class, level_badge = _classify_svg_node(skill_id, gap_by_id, step_by_id)
        svg_node = SVGNode(
            skill_id=node.id,
            name=node.name,
            x=node_x,
            y=node_y,
            width=_SVG_NODE_W,
            height=_SVG_NODE_H,
            status_class=status_class,
            level_badge=level_badge,
        )
        placed_by_id[skill_id] = svg_node
        nodes.append(svg_node)

        child_left = left_x
        for child in active_children.get(skill_id, []):
            cw = subtree_width(child.id)
            place_subtree(child.id, child_left, band_top_y, local_depth + 1)
            placed_child = placed_by_id[child.id]

            x1 = svg_node.x + svg_node.width // 2
            y1 = svg_node.y + svg_node.height
            x2 = placed_child.x + placed_child.width // 2
            y2 = placed_child.y
            mid_y = (y1 + y2) // 2
            edges.append(
                SVGEdge(
                    from_id=svg_node.skill_id,
                    to_id=placed_child.skill_id,
                    x1=x1,
                    y1=y1,
                    x2=x2,
                    y2=y2,
                    path_d=f"M {x1} {y1} C {x1} {mid_y}, {x2} {mid_y}, {x2} {y2}",
                )
            )
            child_left += cw + _SVG_H_GAP

    cursor_x = _SVG_PAD_X
    band_top_y = _SVG_PAD_Y
    current_band_max_h = 0
    max_right = 0

    for root in roots:
        rw = subtree_width(root.id)
        max_depth = subtree_max_depth(root.id)
        tree_h = (max_depth + 1) * _SVG_NODE_H + max_depth * _SVG_V_GAP

        if cursor_x > _SVG_PAD_X and cursor_x + rw + _SVG_PAD_X > _SVG_MAX_ROW_W:
            band_top_y += current_band_max_h + _SVG_BAND_GAP
            cursor_x = _SVG_PAD_X
            current_band_max_h = 0

        place_subtree(root.id, cursor_x, band_top_y, 0)
        max_right = max(max_right, cursor_x + rw)
        current_band_max_h = max(current_band_max_h, tree_h)
        cursor_x += rw + _SVG_H_GAP

    total_w = max(max_right + _SVG_PAD_X, 420)
    total_h = max(band_top_y + current_band_max_h + _SVG_PAD_Y, 140)
    return SVGDiagram(width=total_w, height=total_h, nodes=nodes, edges=edges)
