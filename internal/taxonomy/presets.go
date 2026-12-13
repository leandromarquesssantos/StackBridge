package taxonomy

import "stackbridge/internal/domain"

var curatedPresets = []domain.RolePreset{
	{
		ID:          "go-cloud-microservices",
		Title:       "Go Cloud Microservices Backend",
		Category:    "Target Stack",
		Description: "Transition from OOP or dynamic scripting stacks into idiomatic Go services with REST APIs, PostgreSQL, Redis caching, Docker containers, and GitHub Actions CI.",
		Targets: []domain.TargetSkill{
			{SkillID: 52, TargetLevel: domain.LevelAdvanced},      // Golang
			{SkillID: 377, TargetLevel: domain.LevelIntermediate}, // REST API (parent: API 221)
			{SkillID: 71, TargetLevel: domain.LevelIntermediate},  // Microservices
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},  // PostgreSQL (parent: SQL 92)
			{SkillID: 19, TargetLevel: domain.LevelIntermediate},  // Redis
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},  // Docker
			{SkillID: 1183, TargetLevel: domain.LevelBeginner},    // GitHub Actions
		},
	},
	{
		ID:          "ai-rag-engineer",
		Title:       "Python AI & RAG Engineering",
		Category:    "Project Goal",
		Description: "Build production retrieval-augmented generation services using Python, FastAPI, OpenAI API, LangChain, prompt engineering, and PostgreSQL.",
		Targets: []domain.TargetSkill{
			{SkillID: 1319, TargetLevel: domain.LevelAdvanced},    // RAG
			{SkillID: 1574, TargetLevel: domain.LevelIntermediate}, // AI Engineering (parent: AI 1336)
			{SkillID: 558, TargetLevel: domain.LevelIntermediate}, // OpenAI API (parent: AI 1336)
			{SkillID: 559, TargetLevel: domain.LevelIntermediate}, // Prompt Engineering
			{SkillID: 430, TargetLevel: domain.LevelIntermediate}, // FastAPI (parent: Python 75)
			{SkillID: 612, TargetLevel: domain.LevelIntermediate}, // LangChain (parent: Python 75)
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},  // PostgreSQL (parent: SQL 92)
		},
	},
	{
		ID:          "k8s-platform-devops",
		Title:       "Cloud-Native Kubernetes & Terraform Platform",
		Category:    "Target Role",
		Description: "Architect automated cloud infrastructure, Kubernetes workloads, Grafana observability, Linux/Bash automation, and GitOps delivery pipelines.",
		Targets: []domain.TargetSkill{
			{SkillID: 88, TargetLevel: domain.LevelAdvanced},      // Kubernetes (parent: DevOps 177)
			{SkillID: 152, TargetLevel: domain.LevelIntermediate}, // Terraform (parent: DevOps 177)
			{SkillID: 134, TargetLevel: domain.LevelIntermediate}, // Grafana (parent: DevOps 177)
			{SkillID: 97, TargetLevel: domain.LevelIntermediate},  // Bash (parent: DevOps 177)
			{SkillID: 13, TargetLevel: domain.LevelAdvanced},      // Docker
			{SkillID: 204, TargetLevel: domain.LevelIntermediate}, // Linux
			{SkillID: 17, TargetLevel: domain.LevelIntermediate},  // AWS
			{SkillID: 1183, TargetLevel: domain.LevelIntermediate}, // GitHub Actions
		},
	},
	{
		ID:          "fullstack-nextjs-ts",
		Title:       "Full-Stack TypeScript & Next.js",
		Category:    "Target Stack",
		Description: "Ship modern full-stack web products with TypeScript, React.js, Next.js, Tailwind CSS, REST APIs, and PostgreSQL persistence.",
		Targets: []domain.TargetSkill{
			{SkillID: 26, TargetLevel: domain.LevelAdvanced},      // TypeScript (parent: JavaScript 7)
			{SkillID: 9, TargetLevel: domain.LevelIntermediate},   // React.js (parent: JavaScript 7)
			{SkillID: 113, TargetLevel: domain.LevelAdvanced},     // Next.js (ancestors: JavaScript 7 -> Node.js 33)
			{SkillID: 129, TargetLevel: domain.LevelIntermediate}, // Tailwind (parent: CSS 22)
			{SkillID: 21, TargetLevel: domain.LevelIntermediate},  // HTML
			{SkillID: 377, TargetLevel: domain.LevelIntermediate}, // REST API (parent: API 221)
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},  // PostgreSQL (parent: SQL 92)
		},
	},
	{
		ID:          "java-spring-enterprise",
		Title:       "Java & Spring Boot Distributed Services",
		Category:    "Target Stack",
		Description: "Design resilient JVM backend microservices with Spring Boot, RabbitMQ messaging, PostgreSQL, JWT security, and containerized deployment.",
		Targets: []domain.TargetSkill{
			{SkillID: 56, TargetLevel: domain.LevelAdvanced},      // Java
			{SkillID: 80, TargetLevel: domain.LevelAdvanced},      // Spring Boot (parent: Java 56)
			{SkillID: 71, TargetLevel: domain.LevelIntermediate},  // Microservices
			{SkillID: 238, TargetLevel: domain.LevelIntermediate}, // RabbitMQ (parent: DevOps 177)
			{SkillID: 14, TargetLevel: domain.LevelIntermediate},  // PostgreSQL (parent: SQL 92)
			{SkillID: 1203, TargetLevel: domain.LevelIntermediate}, // JWT
			{SkillID: 13, TargetLevel: domain.LevelIntermediate},  // Docker
		},
	},
	{
		ID:          "qa-playwright-automation",
		Title:       "End-to-End Playwright QA Architecture",
		Category:    "Target Role",
		Description: "Build reliable browser and API test automation frameworks with Playwright, TypeScript, Postman contract checks, and GitHub Actions CI.",
		Targets: []domain.TargetSkill{
			{SkillID: 521, TargetLevel: domain.LevelAdvanced},     // Playwright (ancestors: QA 386 -> Automation Testing 414)
			{SkillID: 74, TargetLevel: domain.LevelIntermediate},  // Postman (parent: QA 386)
			{SkillID: 26, TargetLevel: domain.LevelIntermediate},  // TypeScript (parent: JavaScript 7)
			{SkillID: 377, TargetLevel: domain.LevelIntermediate}, // REST API (parent: API 221)
			{SkillID: 1183, TargetLevel: domain.LevelIntermediate}, // GitHub Actions
			{SkillID: 233, TargetLevel: domain.LevelIntermediate}, // Git
		},
	},
}

// Presets returns a defensive copy of all curated role, stack, and project presets.
func Presets() []domain.RolePreset {
	out := make([]domain.RolePreset, len(curatedPresets))
	for i, p := range curatedPresets {
		targets := make([]domain.TargetSkill, len(p.Targets))
		copy(targets, p.Targets)
		p.Targets = targets
		out[i] = p
	}
	return out
}

// GetPreset looks up a curated preset by ID.
func GetPreset(id string) (domain.RolePreset, bool) {
	for _, p := range curatedPresets {
		if p.ID == id {
			targets := make([]domain.TargetSkill, len(p.Targets))
			copy(targets, p.Targets)
			p.Targets = targets
			return p, true
		}
	}
	return domain.RolePreset{}, false
}
