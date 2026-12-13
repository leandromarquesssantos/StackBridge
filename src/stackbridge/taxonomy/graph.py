"""Skill taxonomy graph loading, ancestor traversal, and free-text goal matching."""

from __future__ import annotations

import json
from pathlib import Path

from stackbridge.domain import InvalidInputError, SkillLevel, SkillNode, TargetSkill


def _sort_nodes_by_name(nodes: list[SkillNode]) -> None:
    nodes.sort(key=lambda n: (n.name.lower(), n.name, n.id))


class _KeywordRule:
    __slots__ = ("phrases", "targets")

    def __init__(self, phrases: tuple[str, ...], targets: tuple[TargetSkill, ...]) -> None:
        self.phrases = phrases
        self.targets = targets


_FREE_TEXT_RULES: tuple[_KeywordRule, ...] = (
    _KeywordRule(
        ("go", "golang"),
        (TargetSkill(52, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("postgres", "postgresql", "pg"),
        (TargetSkill(14, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("k8s", "kubernetes", "helm"),
        (
            TargetSkill(88, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("ts", "typescript"),
        (TargetSkill(26, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("js", "javascript"),
        (TargetSkill(7, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("nextjs", "next.js"),
        (
            TargetSkill(113, SkillLevel.INTERMEDIATE),
            TargetSkill(9, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("react", "reactjs", "react.js"),
        (TargetSkill(9, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("vue", "vuejs", "vue.js"),
        (TargetSkill(10, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("node", "nodejs", "node.js"),
        (TargetSkill(33, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("express", "expressjs", "express.js"),
        (TargetSkill(49, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("nest", "nestjs", "nest.js"),
        (TargetSkill(163, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("py", "python"),
        (TargetSkill(75, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("dotnet", ".net", "csharp", "c#"),
        (
            TargetSkill(91, SkillLevel.INTERMEDIATE),
            TargetSkill(156, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("spring", "spring boot", "jvm"),
        (
            TargetSkill(80, SkillLevel.INTERMEDIATE),
            TargetSkill(56, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("ci/cd", "cicd", "pipeline", "pipelines", "github actions"),
        (
            TargetSkill(1183, SkillLevel.INTERMEDIATE),
            TargetSkill(177, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("iac", "terraform", "infrastructure as code"),
        (
            TargetSkill(152, SkillLevel.INTERMEDIATE),
            TargetSkill(177, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("rag", "llm", "genai", "agent", "agents", "embeddings", "openai"),
        (
            TargetSkill(1319, SkillLevel.INTERMEDIATE),
            TargetSkill(1574, SkillLevel.INTERMEDIATE),
            TargetSkill(558, SkillLevel.INTERMEDIATE),
            TargetSkill(559, SkillLevel.INTERMEDIATE),
            TargetSkill(75, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("microservice", "microservices", "distributed"),
        (
            TargetSkill(71, SkillLevel.INTERMEDIATE),
            TargetSkill(377, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
            TargetSkill(233, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("api", "rest", "backend", "server"),
        (
            TargetSkill(377, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.INTERMEDIATE),
            TargetSkill(233, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("fullstack", "full-stack", "full stack"),
        (
            TargetSkill(26, SkillLevel.INTERMEDIATE),
            TargetSkill(9, SkillLevel.INTERMEDIATE),
            TargetSkill(113, SkillLevel.INTERMEDIATE),
            TargetSkill(377, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("frontend", "spa", "dashboard", "ui"),
        (
            TargetSkill(26, SkillLevel.INTERMEDIATE),
            TargetSkill(9, SkillLevel.INTERMEDIATE),
            TargetSkill(22, SkillLevel.INTERMEDIATE),
            TargetSkill(21, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("e2e", "end-to-end", "playwright", "test automation"),
        (
            TargetSkill(521, SkillLevel.INTERMEDIATE),
            TargetSkill(414, SkillLevel.INTERMEDIATE),
            TargetSkill(74, SkillLevel.INTERMEDIATE),
            TargetSkill(1183, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("observability", "monitoring", "sre", "platform"),
        (
            TargetSkill(134, SkillLevel.INTERMEDIATE),
            TargetSkill(88, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.INTERMEDIATE),
            TargetSkill(204, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("auth", "authentication", "jwt", "oauth"),
        (
            TargetSkill(1203, SkillLevel.INTERMEDIATE),
            TargetSkill(377, SkillLevel.INTERMEDIATE),
        ),
    ),
    _KeywordRule(
        ("cache", "caching", "redis"),
        (TargetSkill(19, SkillLevel.INTERMEDIATE),),
    ),
    _KeywordRule(
        ("queue", "messaging", "event-driven", "rabbitmq"),
        (TargetSkill(238, SkillLevel.INTERMEDIATE),),
    ),
)


def _normalize_goal_text(text: str) -> tuple[str, set[str]]:
    lower = text.lower()
    chars: list[str] = [" "]
    for ch in lower:
        if ch.isalnum() or ch in ".#+-/":
            chars.append(ch)
        else:
            chars.append(" ")
    chars.append(" ")

    raw_tokens = "".join(chars).split()
    tokens: set[str] = set()
    clean_words: list[str] = []

    for tok in raw_tokens:
        trimmed = tok.strip(".-/")
        if tok.startswith(".net"):
            trimmed = "." + tok[1:].strip(".-/")
        if not trimmed:
            continue
        tokens.add(trimmed)
        clean_words.append(trimmed)
        if "/" in trimmed:
            for part in trimmed.split("/"):
                p = part.strip(".-")
                if p:
                    tokens.add(p)

    return " " + " ".join(clean_words) + " ", tokens


def _matches_phrase_or_token(norm_phrase: str, tokens: set[str], candidate: str) -> bool:
    c = candidate.strip().lower()
    if not c:
        return False
    if " " in c:
        return f" {c} " in norm_phrase
    return c in tokens


class SkillGraph:
    """Indexes immutable SkillNode records and parent-child relationships from skills.json."""

    def __init__(
        self,
        nodes: dict[int, SkillNode],
        sorted_nodes: list[SkillNode],
        by_name: dict[str, int],
        children: dict[int, list[SkillNode]],
    ) -> None:
        self._nodes = nodes
        self._sorted = sorted_nodes
        self._by_name = by_name
        self._children = children

    @classmethod
    def load_from_file(cls, path: str | Path) -> SkillGraph:
        """Read and validate a taxonomy graph from a JSON file path."""
        data = Path(path).read_bytes()
        return cls.load_from_bytes(data)

    @classmethod
    def load_from_bytes(cls, data: bytes | str) -> SkillGraph:
        """Parse and validate a taxonomy graph from raw skills.json bytes or string."""
        try:
            raw = json.loads(data)
        except json.JSONDecodeError as exc:
            raise InvalidInputError(f"unmarshal skills json: {exc}") from exc

        if not isinstance(raw, list) or len(raw) == 0:
            raise InvalidInputError("empty skill taxonomy")

        nodes: dict[int, SkillNode] = {}
        sorted_nodes: list[SkillNode] = []
        by_name: dict[str, int] = {}
        children: dict[int, list[SkillNode]] = {}

        for item in raw:
            if not isinstance(item, dict):
                raise InvalidInputError("invalid skill node entry")
            raw_id = item.get("id")
            raw_name = item.get("name", "")
            raw_parent = item.get("parent_id")

            if not isinstance(raw_id, int) or isinstance(raw_id, bool):
                raise InvalidInputError(f"invalid skill node id={raw_id!r}")
            name = str(raw_name).strip()
            if raw_id <= 0 or not name:
                raise InvalidInputError(f"invalid skill node id={raw_id} name={raw_name!r}")
            if raw_id in nodes:
                raise InvalidInputError(f"duplicate skill id {raw_id}")

            parent_id: int | None = None
            if raw_parent is not None:
                if not isinstance(raw_parent, int) or isinstance(raw_parent, bool):
                    raise InvalidInputError(f"invalid parent_id {raw_parent!r} for skill {raw_id}")
                parent_id = raw_parent

            clean = SkillNode(id=raw_id, name=name, parent_id=parent_id)
            nodes[clean.id] = clean
            sorted_nodes.append(clean)
            by_name[clean.name.lower()] = clean.id

        graph = cls(nodes=nodes, sorted_nodes=sorted_nodes, by_name=by_name, children=children)

        for node in sorted_nodes:
            if node.parent_id is not None:
                if node.parent_id not in nodes:
                    raise InvalidInputError(
                        f"skill {node.id} ({node.name}) references missing parent_id {node.parent_id}"
                    )
                if graph._has_cycle(node.id):
                    raise InvalidInputError(
                        f"cycle detected involving skill {node.id} ({node.name})"
                    )
                children.setdefault(node.parent_id, []).append(node)

        _sort_nodes_by_name(sorted_nodes)
        for kids in children.values():
            _sort_nodes_by_name(kids)

        return graph

    def _has_cycle(self, start_id: int) -> bool:
        seen = {start_id}
        curr = self._nodes.get(start_id)
        while curr is not None and curr.parent_id is not None:
            pid = curr.parent_id
            if pid in seen:
                return True
            seen.add(pid)
            curr = self._nodes.get(pid)
        return False

    def all(self) -> list[SkillNode]:
        """Return all skills in the graph sorted alphabetically by name."""
        return list(self._sorted)

    def get(self, skill_id: int) -> SkillNode | None:
        """Look up a skill node by ID."""
        return self._nodes.get(skill_id)

    def find_by_name(self, name: str) -> SkillNode | None:
        """Look up a skill node case-insensitively by exact skill name."""
        skill_id = self._by_name.get(name.strip().lower())
        if skill_id is None:
            return None
        return self._nodes.get(skill_id)

    def children(self, skill_id: int) -> list[SkillNode]:
        """Return the direct child skills of skill_id sorted alphabetically by name."""
        return list(self._children.get(skill_id, ()))

    def ancestors(self, skill_id: int) -> list[SkillNode]:
        """Return all ancestors of skill_id ordered root-first down to immediate parent."""
        curr = self._nodes.get(skill_id)
        if curr is None or curr.parent_id is None:
            return []

        rev: list[SkillNode] = []
        seen = {skill_id}
        while curr.parent_id is not None:
            pid = curr.parent_id
            if pid in seen:
                break
            parent = self._nodes.get(pid)
            if parent is None:
                break
            seen.add(pid)
            rev.append(parent)
            curr = parent

        rev.reverse()
        return rev

    def depth(self, skill_id: int) -> int:
        """Return the 0-based tree depth of skill_id (0 for root skills)."""
        return len(self.ancestors(skill_id))

    def root_family(self, skill_id: int) -> str:
        """Return the root ancestor skill name for skill_id, or its own name if a root."""
        node = self.get(skill_id)
        if node is None:
            return ""
        anc = self.ancestors(skill_id)
        if not anc:
            return node.name
        return anc[0].name

    def grouped_by_family(self) -> list[tuple[str, list[SkillNode]]]:
        """Return skills grouped by root family for the onboarding wizard checklist."""
        groups: dict[str, list[SkillNode]] = {}
        for node in self._sorted:
            family = self.root_family(node.id)
            groups.setdefault(family, []).append(node)

        result: list[tuple[str, list[SkillNode]]] = []
        for family in sorted(groups, key=lambda f: (f.lower(), f)):
            members = sorted(
                groups[family],
                key=lambda n: (self.depth(n.id), n.name.lower(), n.name, n.id),
            )
            result.append((family, members))
        return result

    def match_free_text_goal(self, text: str) -> list[TargetSkill]:
        """Deterministically map a natural-language goal to validated target skills."""
        if not self._sorted:
            return []

        norm_phrase, token_set = _normalize_goal_text(text)
        base_level = SkillLevel.INTERMEDIATE
        if token_set & {"advanced", "senior", "architect", "expert", "staff", "principal"}:
            base_level = SkillLevel.ADVANCED
        elif token_set & {"beginner", "intro", "introduction", "basics", "fundamentals"}:
            base_level = SkillLevel.BEGINNER

        ordered_ids: list[int] = []
        levels: dict[int, SkillLevel] = {}

        def add_target(skill_id: int, lvl: SkillLevel) -> None:
            if skill_id not in self._nodes:
                return
            if skill_id in levels:
                if lvl > levels[skill_id]:
                    levels[skill_id] = lvl
                return
            levels[skill_id] = lvl
            ordered_ids.append(skill_id)

        # 1. Direct skill name matching against taxonomy nodes using token/phrase boundaries.
        for node in self._sorted:
            if _matches_phrase_or_token(norm_phrase, token_set, node.name.lower()):
                add_target(node.id, base_level)

        # 2. Ecosystem alias & intent phrase matching.
        for rule in _FREE_TEXT_RULES:
            for phrase in rule.phrases:
                if _matches_phrase_or_token(norm_phrase, token_set, phrase):
                    for idx, target in enumerate(rule.targets):
                        lvl = target.target_level
                        if idx == 0 and base_level == SkillLevel.ADVANCED:
                            lvl = SkillLevel.ADVANCED
                        elif base_level == SkillLevel.BEGINNER:
                            lvl = SkillLevel.BEGINNER
                        add_target(target.skill_id, lvl)
                    break

        # 3. Ecosystem completion so every free-text goal yields >= 4 coherent targets.
        for comp in self._infer_complements(ordered_ids):
            if len(ordered_ids) >= 4:
                break
            add_target(comp.skill_id, comp.target_level)

        # 4. Final safeguard if graph is tiny or custom without standard IDs.
        for node in self._sorted:
            if len(ordered_ids) >= 4:
                break
            add_target(node.id, SkillLevel.INTERMEDIATE)

        return [TargetSkill(skill_id=sid, target_level=levels[sid]) for sid in ordered_ids]

    def _infer_complements(self, matched_ids: list[int]) -> tuple[TargetSkill, ...]:
        families = {self.root_family(sid).lower() for sid in matched_ids}

        if families & {"javascript", "css", "html"}:
            return (
                TargetSkill(26, SkillLevel.INTERMEDIATE),
                TargetSkill(9, SkillLevel.INTERMEDIATE),
                TargetSkill(113, SkillLevel.INTERMEDIATE),
                TargetSkill(377, SkillLevel.INTERMEDIATE),
                TargetSkill(21, SkillLevel.BEGINNER),
            )
        if families & {"python", "ai", "rag"}:
            return (
                TargetSkill(75, SkillLevel.INTERMEDIATE),
                TargetSkill(430, SkillLevel.INTERMEDIATE),
                TargetSkill(1319, SkillLevel.INTERMEDIATE),
                TargetSkill(558, SkillLevel.INTERMEDIATE),
                TargetSkill(13, SkillLevel.BEGINNER),
            )
        if families & {"devops", "docker", "aws"}:
            return (
                TargetSkill(13, SkillLevel.INTERMEDIATE),
                TargetSkill(88, SkillLevel.INTERMEDIATE),
                TargetSkill(152, SkillLevel.INTERMEDIATE),
                TargetSkill(1183, SkillLevel.INTERMEDIATE),
                TargetSkill(204, SkillLevel.INTERMEDIATE),
            )
        if "qa" in families:
            return (
                TargetSkill(521, SkillLevel.INTERMEDIATE),
                TargetSkill(74, SkillLevel.INTERMEDIATE),
                TargetSkill(26, SkillLevel.INTERMEDIATE),
                TargetSkill(1183, SkillLevel.INTERMEDIATE),
                TargetSkill(233, SkillLevel.BEGINNER),
            )
        if families & {"java", ".net"}:
            return (
                TargetSkill(377, SkillLevel.INTERMEDIATE),
                TargetSkill(14, SkillLevel.INTERMEDIATE),
                TargetSkill(13, SkillLevel.INTERMEDIATE),
                TargetSkill(71, SkillLevel.INTERMEDIATE),
                TargetSkill(233, SkillLevel.BEGINNER),
            )
        return (
            TargetSkill(52, SkillLevel.INTERMEDIATE),
            TargetSkill(377, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.INTERMEDIATE),
            TargetSkill(233, SkillLevel.BEGINNER),
        )
