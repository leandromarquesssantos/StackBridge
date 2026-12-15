"""Curated role/stack presets and home-stack defaults for the onboarding wizard."""

from __future__ import annotations

from stackbridge.domain import RolePreset, SkillLevel, TargetSkill

_CURATED_PRESETS: tuple[RolePreset, ...] = (
    RolePreset(
        id="go-cloud-microservices",
        title="Go Cloud Microservices Backend",
        category="Target Stack",
        description=(
            "Transition from OOP or dynamic scripting stacks into idiomatic Go services "
            "with REST APIs, PostgreSQL, Redis caching, Docker containers, and GitHub Actions CI."
        ),
        targets=[
            TargetSkill(52, SkillLevel.ADVANCED),
            TargetSkill(377, SkillLevel.INTERMEDIATE),
            TargetSkill(71, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
            TargetSkill(19, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.INTERMEDIATE),
            TargetSkill(1183, SkillLevel.BEGINNER),
        ],
    ),
    RolePreset(
        id="ai-rag-engineer",
        title="Python AI & RAG Engineering",
        category="Project Goal",
        description=(
            "Build production retrieval-augmented generation services using Python, "
            "FastAPI, OpenAI API, LangChain, prompt engineering, and PostgreSQL."
        ),
        targets=[
            TargetSkill(1319, SkillLevel.ADVANCED),
            TargetSkill(1574, SkillLevel.INTERMEDIATE),
            TargetSkill(558, SkillLevel.INTERMEDIATE),
            TargetSkill(559, SkillLevel.INTERMEDIATE),
            TargetSkill(430, SkillLevel.INTERMEDIATE),
            TargetSkill(612, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
        ],
    ),
    RolePreset(
        id="k8s-platform-devops",
        title="Cloud-Native Kubernetes & Terraform Platform",
        category="Target Role",
        description=(
            "Architect automated cloud infrastructure, Kubernetes workloads, Grafana "
            "observability, Linux/Bash automation, and GitOps delivery pipelines."
        ),
        targets=[
            TargetSkill(88, SkillLevel.ADVANCED),
            TargetSkill(152, SkillLevel.INTERMEDIATE),
            TargetSkill(134, SkillLevel.INTERMEDIATE),
            TargetSkill(97, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.ADVANCED),
            TargetSkill(204, SkillLevel.INTERMEDIATE),
            TargetSkill(17, SkillLevel.INTERMEDIATE),
            TargetSkill(1183, SkillLevel.INTERMEDIATE),
        ],
    ),
    RolePreset(
        id="fullstack-nextjs-ts",
        title="Full-Stack TypeScript & Next.js",
        category="Target Stack",
        description=(
            "Ship modern full-stack web products with TypeScript, React.js, Next.js, "
            "Tailwind CSS, REST APIs, and PostgreSQL persistence."
        ),
        targets=[
            TargetSkill(26, SkillLevel.ADVANCED),
            TargetSkill(9, SkillLevel.INTERMEDIATE),
            TargetSkill(113, SkillLevel.ADVANCED),
            TargetSkill(129, SkillLevel.INTERMEDIATE),
            TargetSkill(21, SkillLevel.INTERMEDIATE),
            TargetSkill(377, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
        ],
    ),
    RolePreset(
        id="java-spring-enterprise",
        title="Java & Spring Boot Distributed Services",
        category="Target Stack",
        description=(
            "Design resilient JVM backend microservices with Spring Boot, RabbitMQ "
            "messaging, PostgreSQL, JWT security, and containerized deployment."
        ),
        targets=[
            TargetSkill(56, SkillLevel.ADVANCED),
            TargetSkill(80, SkillLevel.ADVANCED),
            TargetSkill(71, SkillLevel.INTERMEDIATE),
            TargetSkill(238, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
            TargetSkill(1203, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.INTERMEDIATE),
        ],
    ),
    RolePreset(
        id="qa-playwright-automation",
        title="End-to-End Playwright QA Architecture",
        category="Target Role",
        description=(
            "Build reliable browser and API test automation frameworks with Playwright, "
            "TypeScript, Postman contract checks, and GitHub Actions CI."
        ),
        targets=[
            TargetSkill(521, SkillLevel.ADVANCED),
            TargetSkill(74, SkillLevel.INTERMEDIATE),
            TargetSkill(26, SkillLevel.INTERMEDIATE),
            TargetSkill(377, SkillLevel.INTERMEDIATE),
            TargetSkill(1183, SkillLevel.INTERMEDIATE),
            TargetSkill(233, SkillLevel.INTERMEDIATE),
        ],
    ),
)

_HOME_STACK_DEFAULTS: dict[str, tuple[tuple[int, SkillLevel], ...]] = {
    "TypeScript (Node.js)": (
        (7, SkillLevel.INTERMEDIATE),
        (26, SkillLevel.ADVANCED),
        (33, SkillLevel.INTERMEDIATE),
        (49, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "JavaScript (Node.js)": (
        (7, SkillLevel.ADVANCED),
        (33, SkillLevel.INTERMEDIATE),
        (49, SkillLevel.INTERMEDIATE),
        (9, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "Python": (
        (75, SkillLevel.ADVANCED),
        (430, SkillLevel.INTERMEDIATE),
        (14, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "PHP": (
        (1, SkillLevel.ADVANCED),
        (4, SkillLevel.INTERMEDIATE),
        (5, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "Java": (
        (56, SkillLevel.ADVANCED),
        (80, SkillLevel.INTERMEDIATE),
        (14, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "C# (.NET)": (
        (104, SkillLevel.INTERMEDIATE),
        (91, SkillLevel.ADVANCED),
        (156, SkillLevel.INTERMEDIATE),
        (68, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "Go": (
        (52, SkillLevel.ADVANCED),
        (377, SkillLevel.INTERMEDIATE),
        (14, SkillLevel.INTERMEDIATE),
        (13, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "Ruby": (
        (377, SkillLevel.INTERMEDIATE),
        (14, SkillLevel.INTERMEDIATE),
        (13, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "Rust": (
        (204, SkillLevel.INTERMEDIATE),
        (13, SkillLevel.INTERMEDIATE),
        (377, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "Kotlin": (
        (110, SkillLevel.INTERMEDIATE),
        (124, SkillLevel.ADVANCED),
        (377, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "Dart": (
        (186, SkillLevel.ADVANCED),
        (42, SkillLevel.INTERMEDIATE),
        (377, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
    "C / C++": (
        (90, SkillLevel.ADVANCED),
        (204, SkillLevel.INTERMEDIATE),
        (13, SkillLevel.INTERMEDIATE),
        (233, SkillLevel.INTERMEDIATE),
    ),
}


_CAREER_TRACKS: tuple[RolePreset, ...] = (
    RolePreset(
        id="career-devops",
        title="DevOps Engineer",
        category="Career Path",
        description=(
            "Auto-selects Linux, Docker, Kubernetes, Terraform, GitHub Actions, "
            "and Grafana observability for reliable CI/CD and cloud automation."
        ),
        targets=[
            TargetSkill(177, SkillLevel.ADVANCED),
            TargetSkill(13, SkillLevel.ADVANCED),
            TargetSkill(88, SkillLevel.INTERMEDIATE),
            TargetSkill(152, SkillLevel.INTERMEDIATE),
            TargetSkill(1183, SkillLevel.INTERMEDIATE),
            TargetSkill(204, SkillLevel.INTERMEDIATE),
            TargetSkill(134, SkillLevel.INTERMEDIATE),
        ],
    ),
    RolePreset(
        id="career-product-ops",
        title="Product Ops",
        category="Career Path",
        description=(
            "Auto-selects Agile, Scrum, Jira, Data Analytics, Power BI, SQL, and API "
            "literacy to connect product delivery with telemetry."
        ),
        targets=[
            TargetSkill(60, SkillLevel.INTERMEDIATE),
            TargetSkill(231, SkillLevel.ADVANCED),
            TargetSkill(232, SkillLevel.INTERMEDIATE),
            TargetSkill(225, SkillLevel.ADVANCED),
            TargetSkill(315, SkillLevel.INTERMEDIATE),
            TargetSkill(130, SkillLevel.INTERMEDIATE),
            TargetSkill(92, SkillLevel.BEGINNER),
            TargetSkill(221, SkillLevel.BEGINNER),
        ],
    ),
    RolePreset(
        id="career-fullstack",
        title="Full-Stack Developer",
        category="Career Path",
        description=(
            "Auto-selects TypeScript, React.js, Next.js, Node.js, REST APIs, "
            "PostgreSQL, Docker, and Git for end-to-end web delivery."
        ),
        targets=[
            TargetSkill(26, SkillLevel.ADVANCED),
            TargetSkill(9, SkillLevel.INTERMEDIATE),
            TargetSkill(113, SkillLevel.INTERMEDIATE),
            TargetSkill(33, SkillLevel.INTERMEDIATE),
            TargetSkill(377, SkillLevel.INTERMEDIATE),
            TargetSkill(14, SkillLevel.INTERMEDIATE),
            TargetSkill(13, SkillLevel.BEGINNER),
            TargetSkill(233, SkillLevel.INTERMEDIATE),
        ],
    ),
    RolePreset(
        id="career-ai-solutions",
        title="AI Solutions Engineer",
        category="Career Path",
        description=(
            "Auto-selects Python, AI Engineering, Prompt Engineering, OpenAI API, "
            "LangChain, and RAG to ship production LLM solutions."
        ),
        targets=[
            TargetSkill(75, SkillLevel.INTERMEDIATE),
            TargetSkill(1336, SkillLevel.INTERMEDIATE),
            TargetSkill(1574, SkillLevel.INTERMEDIATE),
            TargetSkill(559, SkillLevel.ADVANCED),
            TargetSkill(558, SkillLevel.INTERMEDIATE),
            TargetSkill(612, SkillLevel.INTERMEDIATE),
            TargetSkill(1319, SkillLevel.ADVANCED),
        ],
    ),
    RolePreset(
        id="career-project-manager",
        title="Project Manager",
        category="Career Path",
        description=(
            "Auto-selects Project Management, Agile, Scrum, Jira, MS 365, "
            "Data Analytics, and GitHub Copilot for technical delivery leadership."
        ),
        targets=[
            TargetSkill(60, SkillLevel.ADVANCED),
            TargetSkill(231, SkillLevel.ADVANCED),
            TargetSkill(232, SkillLevel.ADVANCED),
            TargetSkill(225, SkillLevel.ADVANCED),
            TargetSkill(743, SkillLevel.INTERMEDIATE),
            TargetSkill(315, SkillLevel.BEGINNER),
            TargetSkill(1226, SkillLevel.BEGINNER),
        ],
    ),
)


def _clone_preset(p: RolePreset) -> RolePreset:
    return RolePreset(
        id=p.id,
        title=p.title,
        category=p.category,
        description=p.description,
        targets=list(p.targets),
    )


def presets() -> list[RolePreset]:
    """Return a defensive copy of all curated role, stack, and project presets."""
    return [_clone_preset(p) for p in _CURATED_PRESETS]


def career_tracks() -> list[RolePreset]:
    """Return curated career-path presets that auto-select skills to learn."""
    return [_clone_preset(p) for p in _CAREER_TRACKS]


def get_preset(preset_id: str) -> RolePreset | None:
    """Look up a curated preset or career track by ID."""
    for p in (*_CAREER_TRACKS, *_CURATED_PRESETS):
        if p.id == preset_id:
            return _clone_preset(p)
    return None


def home_stack_defaults() -> dict[str, list[tuple[int, SkillLevel]]]:
    """Return pre-ticked (skill_id, SkillLevel) suggestions keyed by home stack name."""
    return {stack: list(items) for stack, items in _HOME_STACK_DEFAULTS.items()}
