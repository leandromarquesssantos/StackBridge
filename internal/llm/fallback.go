package llm

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"stackbridge/internal/domain"
	"stackbridge/internal/taxonomy"
)

// FallbackCoach wraps GeminiClient and guarantees zero-breakage deterministic coaching
// whenever the upstream LLM is unconfigured, degraded, rate-limited, or circuit-broken.
type FallbackCoach struct {
	cfg       Config
	graph     *taxonomy.Graph
	gemini    *GeminiClient
	transport *ResilientTransport

	mu         sync.Mutex
	lastSource string
}

// NewCoach constructs the production Coach stack (ResilientTransport -> GeminiClient -> FallbackCoach).
func NewCoach(cfg Config, graph *taxonomy.Graph) Coach {
	resolved := cfg.withDefaults()
	transport := NewResilientTransport(nil, resolved)
	gemini := NewGeminiClient(resolved, graph, transport)
	return NewFallbackCoach(resolved, graph, gemini, transport)
}

// NewFallbackCoach wraps an existing GeminiClient and ResilientTransport with deterministic fallback logic.
func NewFallbackCoach(
	cfg Config,
	graph *taxonomy.Graph,
	gemini *GeminiClient,
	transport *ResilientTransport,
) *FallbackCoach {
	resolved := cfg.withDefaults()
	if transport == nil {
		transport = NewResilientTransport(nil, resolved)
	}
	if gemini == nil {
		gemini = NewGeminiClient(resolved, graph, transport)
	}
	initialSource := "fallback"
	if resolved.APIKey != "" {
		initialSource = "gemini"
	}
	return &FallbackCoach{
		cfg:        resolved,
		graph:      graph,
		gemini:     gemini,
		transport:  transport,
		lastSource: initialSource,
	}
}

// SetFaultMode activates or clears a simulated upstream LLM failure mode.
func (f *FallbackCoach) SetFaultMode(mode domain.FaultMode) {
	f.transport.SetFaultMode(mode)
}

// ResetCircuit resets the circuit breaker to closed, clears active fault modes, and clears lastError.
func (f *FallbackCoach) ResetCircuit() {
	f.transport.ResetCircuit()
}

// Status returns a live, secret-scrubbed snapshot of LLM provider and circuit-breaker telemetry.
func (f *FallbackCoach) Status() domain.AgentStatus {
	snap := f.transport.Snapshot()
	f.mu.Lock()
	src := f.lastSource
	f.mu.Unlock()

	return domain.AgentStatus{
		Provider:            "gemini",
		Configured:          f.cfg.APIKey != "",
		LastSource:          src,
		Circuit:             snap.Circuit,
		Fault:               snap.Fault,
		ConsecutiveFailures: snap.ConsecutiveFailures,
		LastError:           sanitizeSecret(snap.LastError, f.cfg.APIKey),
		LastLatencyMs:       snap.LastLatencyMs,
	}
}

func (f *FallbackCoach) setLastSource(source string) {
	f.mu.Lock()
	f.lastSource = source
	f.mu.Unlock()
}

// InterpretGoal attempts Gemini free-text goal mapping and transparently degrades to deterministic taxonomy matching.
func (f *FallbackCoach) InterpretGoal(
	ctx context.Context,
	goalText string,
	profile domain.SkillProfile,
) ([]domain.TargetSkill, string, error) {
	targets, rationale, err := f.gemini.InterpretGoal(ctx, goalText, profile)
	if err == nil && len(targets) >= 2 {
		f.setLastSource("gemini")
		return targets, rationale, nil
	}

	f.setLastSource("fallback")
	detTargets := f.deterministicTargets(goalText)
	detRationale := f.deterministicGoalRationale(goalText, detTargets, profile)
	return detTargets, detRationale, nil
}

// GenerateBridge attempts Gemini cross-stack analogy generation and transparently degrades to deterministic stack bridges.
func (f *FallbackCoach) GenerateBridge(
	ctx context.Context,
	profile domain.SkillProfile,
	step domain.PathStep,
) (domain.BridgeGuide, error) {
	guide, err := f.gemini.GenerateBridge(ctx, profile, step)
	if err == nil && guide.Analogy != "" {
		guide.Source = "gemini"
		f.setLastSource("gemini")
		return guide, nil
	}

	f.setLastSource("fallback")
	return f.deterministicBridge(profile, step), nil
}

// GenerateQuiz attempts Gemini quiz generation and transparently degrades to curated & taxonomy-aware 2-question quizzes.
func (f *FallbackCoach) GenerateQuiz(
	ctx context.Context,
	profile domain.SkillProfile,
	step domain.PathStep,
) (domain.VerificationQuiz, error) {
	quiz, err := f.gemini.GenerateQuiz(ctx, profile, step)
	if err == nil && len(quiz.Questions) >= 2 {
		quiz.Source = "gemini"
		f.setLastSource("gemini")
		return quiz, nil
	}

	f.setLastSource("fallback")
	return f.deterministicQuiz(step), nil
}

func (f *FallbackCoach) deterministicTargets(goalText string) []domain.TargetSkill {
	if f.graph == nil {
		return []domain.TargetSkill{}
	}
	return f.graph.MatchFreeTextGoal(goalText)
}

func (f *FallbackCoach) deterministicGoalRationale(
	goalText string,
	targets []domain.TargetSkill,
	profile domain.SkillProfile,
) string {
	if len(targets) == 0 || f.graph == nil {
		return "Mapped learning goal using deterministic skills.json taxonomy rules."
	}

	skillLabels := make([]string, 0, len(targets))
	familySeen := make(map[string]bool)
	families := make([]string, 0, 4)
	ownedOverlap := 0

	for _, t := range targets {
		node, ok := f.graph.Get(t.SkillID)
		if !ok {
			continue
		}
		skillLabels = append(skillLabels, fmt.Sprintf("%s (%s)", node.Name, t.TargetLevel.String()))
		fam := f.graph.RootFamily(node.ID)
		if fam != "" && !familySeen[fam] {
			familySeen[fam] = true
			families = append(families, fam)
		}
		if us, ok := profile.Skills[node.ID]; ok && us.Level > domain.LevelNone {
			ownedOverlap++
		}
	}

	trimmedGoal := strings.TrimSpace(goalText)
	if trimmedGoal == "" {
		trimmedGoal = "cross-stack backend engineering"
	}

	overlapClause := "building upward from root prerequisites in skills.json"
	if ownedOverlap > 0 {
		overlapClause = fmt.Sprintf("leveraging %d existing skill overlap(s) while filling ancestor prerequisites in skills.json", ownedOverlap)
	}

	return fmt.Sprintf(
		"Deterministic taxonomy matcher mapped %q across %s ecosystem domain(s) [%s], %s.",
		trimmedGoal,
		strings.Join(families, ", "),
		strings.Join(skillLabels, ", "),
		overlapClause,
	)
}

func (f *FallbackCoach) deterministicBridge(profile domain.SkillProfile, step domain.PathStep) domain.BridgeGuide {
	skillName := resolveStepSkillName(f.graph, step)
	targetLvl := clampTargetLevel(int(step.TargetLevel))
	anchors := topProfileSkillNames(f.graph, profile, step.SkillID, 2)

	anchorLabel := strings.TrimSpace(profile.HomeStack)
	switch len(anchors) {
	case 2:
		anchorLabel = anchors[0] + " and " + anchors[1]
	case 1:
		anchorLabel = anchors[0]
	default:
		if anchorLabel == "" {
			anchorLabel = "your existing software engineering stack"
		}
	}

	family := skillName
	parentName := ""
	if f.graph != nil {
		if rf := f.graph.RootFamily(step.SkillID); rf != "" {
			family = rf
		}
		ancs := f.graph.Ancestors(step.SkillID)
		if len(ancs) > 0 {
			parentName = ancs[len(ancs)-1].Name
		}
	}

	lowerSkill := strings.ToLower(skillName)
	lowerFamily := strings.ToLower(family)
	sourceHint := detectSourceFlavor(anchors, profile.HomeStack)

	var analogy, shift, microTask string

	switch {
	case lowerSkill == "golang":
		analogy = fmt.Sprintf(
			"Coming from %s, think of Go packages as cohesive service modules with implicit structural interfaces (%s) and goroutines + channels replacing heavy thread pools or callback chains.",
			anchorLabel,
			sourceInterfaceComparison(sourceHint),
		)
		shift = fmt.Sprintf(
			"Trade exception hierarchies and framework magic in %s for explicit (value, error) returns, context.Context cancellation propagation, and small interfaces defined at the consumer boundary.",
			anchorLabel,
		)
		microTask = fmt.Sprintf(
			"Implement a Go HTTP handler with context.WithTimeout, fmt.Errorf(\"%%w\") wrapping, and a table-driven httptest suite reaching %s rigor.",
			targetLvl.String(),
		)

	case lowerSkill == "rag" || lowerSkill == "ai engineering" || lowerSkill == "ai" ||
		lowerSkill == "openai api" || lowerSkill == "prompt engineering" || lowerSkill == "langchain":
		analogy = fmt.Sprintf(
			"Anchor %s to %s: treat retrieval + prompt assembly like a typed query-and-presenter pipeline where retrieved context chunks act as grounded read-models and JSON schemas enforce response contracts.",
			skillName,
			anchorLabel,
		)
		shift = fmt.Sprintf(
			"Move from purely deterministic CRUD calls in %s to probabilistic I/O engineering: bound latency with per-attempt timeouts, validate output schemas strictly, and always wire a deterministic fallback.",
			anchorLabel,
		)
		microTask = fmt.Sprintf(
			"Build a %s micro-workflow that enforces strict JSON schema validation, rejects hallucinated identifiers, and passes an offline fixture test (%s).",
			skillName,
			targetLvl.String(),
		)

	case lowerSkill == "fastapi" || lowerSkill == "django" || lowerSkill == "flask" || lowerFamily == "python":
		analogy = fmt.Sprintf(
			"Map %s onto your experience in %s: Python type hints + Pydantic/ASGI middleware play the same contract-validation and dependency-wiring role as typed DTOs and routers.",
			skillName,
			anchorLabel,
		)
		shift = fmt.Sprintf(
			"Shift from %s compile/runtime habits toward explicit virtual-env isolation, async-vs-blocking I/O discipline on the event loop, and boundary validation in %s.",
			anchorLabel,
			skillName,
		)
		microTask = fmt.Sprintf(
			"Write a %s endpoint or data module with typed input validation, explicit error responses, and pytest/unittest coverage at %s level.",
			skillName,
			targetLvl.String(),
		)

	case lowerSkill == "kubernetes" || lowerSkill == "docker" || lowerSkill == "terraform" ||
		lowerSkill == "github actions" || lowerSkill == "grafana" || lowerSkill == "linux" ||
		lowerSkill == "bash" || lowerFamily == "devops" || lowerFamily == "aws":
		analogy = fmt.Sprintf(
			"Relate %s to %s by viewing infrastructure specs as versioned, pure-state declarations—just like declarative state reconciliation in application code, except reconciling containers, cloud resources, or CI DAGs.",
			skillName,
			anchorLabel,
		)
		shift = fmt.Sprintf(
			"Replace mutable 'SSH and tweak locally' habits from %s dev setups with immutable artifacts, idempotent reconciliation plans, least-privilege secrets via env/headers, and readiness probes in %s.",
			anchorLabel,
			skillName,
		)
		microTask = fmt.Sprintf(
			"Author a minimal %s manifest/workflow with health verification, zero hardcoded secrets, and a repeatable dry-run check (%s).",
			skillName,
			targetLvl.String(),
		)

	case lowerSkill == "postgresql" || lowerSkill == "sql" || lowerSkill == "mysql" ||
		lowerSkill == "sqlite" || lowerSkill == "mssql" || lowerSkill == "oracle" || lowerFamily == "sql":
		analogy = fmt.Sprintf(
			"Bridge from %s collection pipelines to %s: instead of imperative nested loops in application memory, express joins, filters, and aggregations declaratively so the query planner optimizes index scans.",
			anchorLabel,
			skillName,
		)
		shift = fmt.Sprintf(
			"Shift from ORM/in-memory assumptions in %s toward set-based relational thinking, composite index selectivity, parameterized queries, and MVCC transaction isolation in %s.",
			anchorLabel,
			skillName,
		)
		microTask = fmt.Sprintf(
			"Write a parameterized %s migration + query pair, inspect its EXPLAIN plan on realistic rows, and verify rollback safety (%s).",
			skillName,
			targetLvl.String(),
		)

	case lowerSkill == "redis" || lowerSkill == "mongodb" || lowerFamily == "nosql":
		analogy = fmt.Sprintf(
			"Connect %s to %s data structures: think of %s as a network-shared, latency-optimized data layout shaped directly around your read/write access patterns rather than normalized third-normal-form joins.",
			skillName,
			anchorLabel,
			skillName,
		)
		shift = fmt.Sprintf(
			"Shift from ad-hoc in-process maps in %s toward explicit TTL/eviction policies, atomic key operations, and cache-aside consistency guarantees in %s.",
			anchorLabel,
			skillName,
		)
		microTask = fmt.Sprintf(
			"Implement a cache-aside or document repository in %s with explicit TTL handling, key namespacing, and stampede/fallback protection (%s).",
			skillName,
			targetLvl.String(),
		)

	case lowerSkill == "typescript" || lowerSkill == "react.js" || lowerSkill == "next.js" ||
		lowerSkill == "node.js" || lowerSkill == "vue.js" || lowerSkill == "angular" ||
		lowerSkill == "express.js" || lowerSkill == "nest.js" || lowerFamily == "javascript" ||
		lowerFamily == "css" || lowerSkill == "html":
		analogy = fmt.Sprintf(
			"Anchor %s in %s: discriminated union types, component props, and server/client module boundaries serve as your compile-time API contracts across UI and async I/O.",
			skillName,
			anchorLabel,
		)
		shift = fmt.Sprintf(
			"Move from %s execution models to %s structural typing, single-threaded event-loop non-blocking I/O, and unidirectional state derivation.",
			anchorLabel,
			skillName,
		)
		microTask = fmt.Sprintf(
			"Build a small %s slice with strict type narrowing, explicit loading/error states, and deterministic unit verification (%s).",
			skillName,
			targetLvl.String(),
		)

	case lowerSkill == "java" || lowerSkill == "spring boot" || lowerFamily == "java" ||
		lowerSkill == "c#" || lowerSkill == ".net" || lowerSkill == ".net core" || lowerFamily == ".net":
		analogy = fmt.Sprintf(
			"Translate %s patterns from %s: constructor-injected services, typed middleware filters, and repository interfaces isolate domain rules cleanly from transport and ORM concerns.",
			skillName,
			anchorLabel,
		)
		shift = fmt.Sprintf(
			"Shift from %s conventions to %s managed DI lifecycles (scoped vs singleton), structured configuration binding, and strongly typed thread/async cancellation.",
			anchorLabel,
			skillName,
		)
		microTask = fmt.Sprintf(
			"Create a %s service endpoint with constructor DI, validation error mapping, and an isolated integration test (%s).",
			skillName,
			targetLvl.String(),
		)

	case lowerSkill == "playwright" || lowerSkill == "automation testing" || lowerSkill == "postman" ||
		lowerSkill == "cypress" || lowerSkill == "selenium" || lowerFamily == "qa":
		analogy = fmt.Sprintf(
			"Connect %s to %s engineering: treat end-to-end and API specs like executable production contracts with isolated fixtures, zero shared mutable state, and deterministic assertions.",
			skillName,
			anchorLabel,
		)
		shift = fmt.Sprintf(
			"Abandon brittle fixed sleep() calls and CSS-path coupling from ad-hoc testing in %s in favor of %s user-facing locators, auto-waiting assertions, and isolated per-test contexts.",
			anchorLabel,
			skillName,
		)
		microTask = fmt.Sprintf(
			"Author a %s test covering both happy-path workflow completion and degraded upstream error recovery without arbitrary sleeps (%s).",
			skillName,
			targetLvl.String(),
		)

	case lowerSkill == "rest api" || lowerSkill == "api" || lowerSkill == "graphql" ||
		lowerSkill == "microservices" || lowerSkill == "jwt" || lowerSkill == "rabbitmq":
		analogy = fmt.Sprintf(
			"Map %s onto %s module boundaries: treat network hops as explicit, versioned contracts where idempotency keys, status semantics, and bounded timeouts replace in-process function calls.",
			skillName,
			anchorLabel,
		)
		shift = fmt.Sprintf(
			"Shift from assuming synchronous in-memory reliability in %s toward partial-failure design in %s: validate auth/payloads at the edge, enforce timeouts, and make retries idempotent.",
			anchorLabel,
			skillName,
		)
		microTask = fmt.Sprintf(
			"Design and test a %s boundary contract verifying valid requests, malformed input rejection, and retry/idempotency safety (%s).",
			skillName,
			targetLvl.String(),
		)

	default:
		prereqClause := fmt.Sprintf("within the %s ecosystem", family)
		if parentName != "" {
			prereqClause = fmt.Sprintf("building directly on %s within the %s family", parentName, family)
		}
		analogy = fmt.Sprintf(
			"Anchor %s (%s) against your practical fluency in %s: map familiar modularity, state validation, and automated verification habits onto %s conventions.",
			skillName,
			prereqClause,
			anchorLabel,
			skillName,
		)
		shift = fmt.Sprintf(
			"Translate day-to-day instincts from %s into idiomatic %s workflows while advancing from %s to %s proficiency.",
			anchorLabel,
			skillName,
			step.FromLevel.String(),
			targetLvl.String(),
		)
		microTask = fmt.Sprintf(
			"Build a focused 30-minute %s spike comparing its core abstraction directly with %s and verifying failure handling.",
			skillName,
			anchorLabel,
		)
	}

	return domain.BridgeGuide{
		FromSkills:       anchors,
		Analogy:          analogy,
		MentalModelShift: shift,
		MicroTask:        microTask,
		Source:           "fallback",
	}
}

func detectSourceFlavor(anchors []string, homeStack string) string {
	joined := strings.ToLower(strings.Join(anchors, " ") + " " + homeStack)
	switch {
	case strings.Contains(joined, "python") || strings.Contains(joined, "django") || strings.Contains(joined, "fastapi"):
		return "python"
	case strings.Contains(joined, "typescript") || strings.Contains(joined, "javascript") || strings.Contains(joined, "node") || strings.Contains(joined, "react"):
		return "ts"
	case strings.Contains(joined, "java") || strings.Contains(joined, "spring"):
		return "java"
	case strings.Contains(joined, "c#") || strings.Contains(joined, ".net"):
		return "dotnet"
	default:
		return "general"
	}
}

func sourceInterfaceComparison(flavor string) string {
	switch flavor {
	case "python":
		return "like typing.Protocol duck typing checked at compile time"
	case "ts":
		return "like TypeScript structural interfaces without runtime overhead"
	case "java":
		return "without needing explicit 'implements' declarations"
	case "dotnet":
		return "satisfied implicitly without rigid inheritance hierarchies"
	default:
		return "satisfied implicitly by method signatures"
	}
}

func (f *FallbackCoach) deterministicQuiz(step domain.PathStep) domain.VerificationQuiz {
	skillName := resolveStepSkillName(f.graph, step)
	targetLvl := clampTargetLevel(int(step.TargetLevel))

	family := skillName
	parentName := ""
	if f.graph != nil {
		if rf := f.graph.RootFamily(step.SkillID); rf != "" {
			family = rf
		}
		ancs := f.graph.Ancestors(step.SkillID)
		if len(ancs) > 0 {
			parentName = ancs[len(ancs)-1].Name
		}
	}

	questions := curatedOrDynamicQuestions(skillName, family, parentName, targetLvl)
	return domain.VerificationQuiz{
		SkillID:     step.SkillID,
		SkillName:   skillName,
		TargetLevel: targetLvl,
		Questions:   questions,
		Source:      "fallback",
	}
}

func curatedOrDynamicQuestions(
	skillName, family, parentName string,
	targetLvl domain.SkillLevel,
) []domain.QuizQuestion {
	switch strings.ToLower(skillName) {
	case "golang":
		return []domain.QuizQuestion{
			{
				Question: "When wrapping a downstream I/O error in Go so callers can inspect root sentinel causes with errors.Is / errors.As, which pattern is idiomatic?",
				Options: []string{
					"panic(err) and recover at the HTTP router boundary",
					"return fmt.Errorf(\"query user profile: %w\", err)",
					"return errors.New(err.Error())",
					"log the error globally and return nil",
				},
				CorrectIndex: 1,
				Explanation:  "Using %w with fmt.Errorf adds operational context while preserving the wrapped error chain for errors.Is and errors.As.",
			},
			{
				Question: "Why should Go functions performing outbound HTTP or database I/O accept context.Context as their first parameter?",
				Options: []string{
					"To store database credentials and API keys inside context values",
					"To propagate cancellation signals and deadlines across request and goroutine boundaries",
					"Because the Go compiler forbids net/http calls without a non-nil context value map",
					"To enable automatic garbage collection of HTTP response bodies without closing them",
				},
				CorrectIndex: 1,
				Explanation:  "context.Context carries request-scoped deadlines and cancellation signals so downstream I/O aborts promptly when a timeout or client disconnect occurs.",
			},
		}

	case "docker":
		return []domain.QuizQuestion{
			{
				Question: "What is the primary security and size advantage of a multi-stage Dockerfile for a compiled or bundled service?",
				Options: []string{
					"It automatically encrypts environment variables baked into image layers",
					"It excludes build compilers, source caches, and dev tooling from the minimal runtime image",
					"It allows the container to run with host root privileges by default",
					"It merges all network ports onto port 80 without port mapping",
				},
				CorrectIndex: 1,
				Explanation:  "Multi-stage builds compile artifacts in a builder stage and copy only the runtime binary/assets into a minimal final image, shrinking attack surface and image size.",
			},
			{
				Question: "How should runtime secrets like API keys be supplied to a Docker container?",
				Options: []string{
					"Hardcoded with ENV or ARG instructions inside the committed Dockerfile",
					"Injected at runtime via environment variables or mounted secret files, never baked into image layers",
					"Committed in a .env.production file copied via COPY . .",
					"Passed inside the image tag name during docker build",
				},
				CorrectIndex: 1,
				Explanation:  "Anything placed in Dockerfile ENV/ARG/COPY persists in inspectable image layer history; secrets must be injected at container runtime.",
			},
		}

	case "kubernetes":
		return []domain.QuizQuestion{
			{
				Question: "In Kubernetes, how does a readinessProbe differ operationally from a livenessProbe?",
				Options: []string{
					"readinessProbe gates Service traffic routing to the Pod without restarting it, whereas livenessProbe restarts deadlocked containers",
					"readinessProbe runs only once at cluster creation, while livenessProbe runs on every HTTP request",
					"readinessProbe deletes the Deployment on failure, while livenessProbe scales replicas to zero",
					"They are identical aliases for container CPU throttling checks",
				},
				CorrectIndex: 0,
				Explanation:  "A failing readinessProbe removes the Pod from Service endpoints until it recovers, preventing traffic blackholes without unnecessary container restarts.",
			},
			{
				Question: "Why should Kubernetes workloads declare both resource requests and limits for CPU/memory?",
				Options: []string{
					"Requests inform scheduler placement guarantees, while limits prevent noisy-neighbor memory/CPU exhaustion on nodes",
					"Kubernetes refuses to create ClusterIP Services unless Pod limits equal node capacity",
					"Limits disable horizontal pod autoscaling so replica counts stay fixed",
					"Requests encrypt ConfigMap mounts inside etcd automatically",
				},
				CorrectIndex: 0,
				Explanation:  "Resource requests allow kube-scheduler to place Pods onto nodes with sufficient capacity, while limits protect node stability against runaway memory growth.",
			},
		}

	case "terraform":
		return []domain.QuizQuestion{
			{
				Question: "Why must Terraform remote state backends use state locking (e.g., S3/DynamoDB or native lockfile) in team CI pipelines?",
				Options: []string{
					"To compile HCL modules into Go binaries before terraform plan runs",
					"To prevent concurrent terraform apply runs from corrupting state or creating conflicting cloud resources",
					"To automatically rotate cloud IAM root credentials every hour",
					"Because terraform fmt cannot parse unlocked .tf files",
				},
				CorrectIndex: 1,
				Explanation:  "State locking serializes concurrent state mutations so two operators or CI jobs cannot overwrite resource mappings mid-apply.",
			},
			{
				Question: "What does running terraform plan in pull-request CI verify before merging infrastructure changes?",
				Options: []string{
					"It previews the exact declarative diff (create, update in-place, or destroy/replace) against current state without mutating live infrastructure",
					"It force-destroys drifted resources in production immediately",
					"It disables provider authentication checks during review",
					"It converts imperative Bash scripts into HCL resources automatically",
				},
				CorrectIndex: 0,
				Explanation:  "terraform plan computes the execution graph diff safely so destructive replacements or unexpected drift are caught before apply.",
			},
		}

	case "postgresql":
		return []domain.QuizQuestion{
			{
				Question: "In PostgreSQL, when does a composite B-tree index on (tenant_id, created_at DESC) provide the highest selectivity?",
				Options: []string{
					"Only when queries filter solely on created_at without referencing tenant_id",
					"When queries filter by the leading column tenant_id and order or range-filter by created_at",
					"Only when all columns are cast to TEXT inside the WHERE clause",
					"When queries apply ILIKE '%suffix' patterns without a prefix",
				},
				CorrectIndex: 1,
				Explanation:  "Composite B-tree indexes are ordered left-to-right; filtering on the leading key (tenant_id) lets PostgreSQL seek directly to that tenant's sorted created_at range.",
			},
			{
				Question: "How does PostgreSQL MVCC (Multi-Version Concurrency Control) handle concurrent readers and writers under default READ COMMITTED isolation?",
				Options: []string{
					"Readers never block writers and writers never block readers; each statement sees a consistent committed snapshot",
					"Every SELECT acquires an exclusive table-wide lock blocking all INSERT and UPDATE statements",
					"Uncommitted dirty rows from active transactions are immediately visible to all sessions",
					"Transactions automatically retry syntax errors without rolling back",
				},
				CorrectIndex: 0,
				Explanation:  "MVCC maintains row tuple versions so readers see committed snapshots without blocking concurrent row updates.",
			},
		}

	case "sql":
		return []domain.QuizQuestion{
			{
				Question: "Why are parameterized SQL prepared statements (placeholders) essential even when input fields appear validated in UI forms?",
				Options: []string{
					"They separate SQL code structure from user data values at the protocol level, eliminating SQL injection",
					"They bypass foreign-key constraints for faster bulk deletes",
					"They store query results permanently inside browser localStorage",
					"They convert LEFT JOIN clauses into CROSS JOINs automatically",
				},
				CorrectIndex: 0,
				Explanation:  "Parameterized queries bind values strictly as data parameters rather than executable SQL tokens, preventing injection regardless of payload characters.",
			},
			{
				Question: "What is the behavioral difference between INNER JOIN and LEFT JOIN when joining learners to optional completed milestones?",
				Options: []string{
					"INNER JOIN returns only rows matching in both tables, whereas LEFT JOIN preserves all left-table rows with NULLs when no match exists",
					"LEFT JOIN deletes unmatched rows from the right table",
					"INNER JOIN cannot use primary-key indexes",
					"They always return identical row counts when a WHERE clause is omitted",
				},
				CorrectIndex: 0,
				Explanation:  "LEFT JOIN retains every record from the left relation even when zero matching child rows exist on the right.",
			},
		}

	case "redis":
		return []domain.QuizQuestion{
			{
				Question: "In a cache-aside pattern backed by Redis, how do you avoid serving stale entries indefinitely if a background invalidation fails?",
				Options: []string{
					"Disable key expiration so Redis keys persist forever in RAM",
					"Assign an explicit TTL (EXPIRE) with jitter on cached keys and invalidate/update on primary DB writes",
					"Use Redis KEYS * inside every production request loop",
					"Store unhashed primary database passwords in Redis pub/sub channels",
				},
				CorrectIndex: 1,
				Explanation:  "Bounded TTLs bound maximum staleness while random jitter prevents synchronized cache-stampede expiration spikes.",
			},
			{
				Question: "Why should production services avoid running the Redis KEYS * command on large datasets?",
				Options: []string{
					"Redis processes commands on a single main execution thread, so O(N) KEYS scans block all other traffic",
					"KEYS * permanently flushes all databases like FLUSHALL",
					"KEYS * only returns expired keys",
					"Redis forbids string keys longer than 8 bytes",
				},
				CorrectIndex: 0,
				Explanation:  "KEYS performs a blocking full-keyspace scan on Redis's command loop; cursor-based SCAN or dedicated index sets avoid latency spikes.",
			},
		}

	case "rest api", "api":
		return []domain.QuizQuestion{
			{
				Question: "Why is idempotency crucial for HTTP PUT (or POST with an Idempotency-Key) when clients automatically retry timed-out requests?",
				Options: []string{
					"So repeated identical retries produce the same intended server state without duplicate side effects",
					"Because HTTP/1.1 forbids returning 2xx status codes on non-GET endpoints",
					"So servers can return HTTP 200 OK even when database writes fail",
					"To bypass TLS certificate verification during retries",
				},
				CorrectIndex: 0,
				Explanation:  "Network timeouts are ambiguous—the first attempt may have succeeded on the server; idempotent handlers let clients retry safely without duplicating mutations.",
			},
			{
				Question: "Which HTTP status code pair accurately distinguishes client rate-limiting from transient upstream service unavailability?",
				Options: []string{
					"404 Not Found and 204 No Content",
					"429 Too Many Requests and 503 Service Unavailable",
					"301 Moved Permanently and 401 Unauthorized",
					"201 Created and 422 Unprocessable Entity",
				},
				CorrectIndex: 1,
				Explanation:  "429 signals client/quota throttling (often paired with Retry-After or backoff), while 503 indicates temporary upstream service overload or maintenance.",
			},
		}

	case "microservices":
		return []domain.QuizQuestion{
			{
				Question: "What role does a Circuit Breaker play when calling an unstable downstream microservice or external LLM API?",
				Options: []string{
					"It retries failed requests infinitely in a tight loop without delay",
					"After consecutive failures hit a threshold, it trips OPEN to fail fast and invoke fallback logic while giving upstream time to recover",
					"It merges separate microservice databases into a single shared SQL schema",
					"It disables request timeouts so slow calls wait forever",
				},
				CorrectIndex: 1,
				Explanation:  "Tripping open stops cascading thread/latency exhaustion during outages and probes recovery cautiously via a half-open state after cooldown.",
			},
			{
				Question: "Why should each microservice own its private persistence schema rather than sharing tables directly across services?",
				Options: []string{
					"To prevent tight schema coupling that blocks independent deployment and breaks domain invariants",
					"Because SQL databases only allow one TCP connection per server",
					"So services cannot validate input payloads",
					"To avoid using transactions anywhere in the system",
				},
				CorrectIndex: 0,
				Explanation:  "Shared database tables create hidden cross-service coupling; explicit API or event contracts preserve autonomy and invariant enforcement.",
			},
		}

	case "github actions":
		return []domain.QuizQuestion{
			{
				Question: "How should sensitive deployment tokens or API keys be referenced inside a GitHub Actions workflow YAML?",
				Options: []string{
					"Committed in plaintext under env: in .github/workflows/ci.yml",
					"Stored in encrypted GitHub Actions Secrets / OIDC federation and injected via ${{ secrets.NAME }} without echoing to logs",
					"Printed with echo in a debug step to confirm they loaded properly",
					"Hardcoded inside git commit messages",
				},
				CorrectIndex: 1,
				Explanation:  "Encrypted repository/environment secrets or short-lived OIDC tokens keep credentials out of Git history and mask accidental log output.",
			},
			{
				Question: "What is the benefit of pinning action versions and caching dependency artifacts in CI workflows?",
				Options: []string{
					"It guarantees reproducible supply-chain execution and cuts redundant dependency download latency",
					"It skips running unit tests on pull requests",
					"It allows failed go vet steps to pass with exit code 0",
					"It disables branch protection rules automatically",
				},
				CorrectIndex: 0,
				Explanation:  "Pinned action versions prevent unexpected upstream supply-chain drift while deterministic caches speed up builds without weakening verification gates.",
			},
		}

	case "python":
		return []domain.QuizQuestion{
			{
				Question: "Why is using a mutable literal (such as def append_tag(tag, items=[]):) as a Python default argument a classic bug?",
				Options: []string{
					"Python evaluates default argument objects once at function definition time, sharing the same mutated list across calls",
					"Python raises a SyntaxError whenever list literals appear in function signatures",
					"Default lists are deep-copied on every CPU cycle, exhausting memory",
					"It converts lists into immutable tuples at runtime",
				},
				CorrectIndex: 0,
				Explanation:  "Using None as the default and initializing a fresh list inside the function body prevents state leakage across invocations.",
			},
			{
				Question: "How do context managers (with open(...) / contextlib) improve resource reliability in Python services?",
				Options: []string{
					"They guarantee deterministic cleanup (__exit__ / __aexit__) even when exceptions are raised mid-block",
					"They silence all exceptions automatically without propagating errors",
					"They compile Python bytecode directly into C extensions",
					"They bypass file-system permissions",
				},
				CorrectIndex: 0,
				Explanation:  "Context managers ensure files, locks, and network sessions close deterministically regardless of normal return or exception unwind.",
			},
		}

	case "fastapi":
		return []domain.QuizQuestion{
			{
				Question: "What happens if an async def FastAPI endpoint performs slow synchronous blocking I/O (such as time.sleep or a blocking HTTP client)?",
				Options: []string{
					"It blocks the main ASGI event loop thread, stalling concurrent requests handled by that worker",
					"FastAPI rewrites synchronous bytecode into non-blocking coroutines automatically",
					"Pydantic skips response schema validation",
					"The endpoint returns HTTP 422 before executing",
				},
				CorrectIndex: 0,
				Explanation:  "async def routes run directly on the ASGI event loop; use non-blocking async I/O clients (or plain def routes dispatched to a threadpool for blocking calls).",
			},
			{
				Question: "How do Pydantic models attached to FastAPI request and response signatures protect API boundaries?",
				Options: []string{
					"They parse, coerce/validate incoming payloads with structured 422 errors and filter outgoing fields to prevent accidental data leaks",
					"They replace the need for database indexes in PostgreSQL",
					"They store JWT secrets inside OpenAPI public docs",
					"They disable JSON serialization",
				},
				CorrectIndex: 0,
				Explanation:  "Typed request/response models enforce strict contract schemas at both ingress and egress boundaries while generating accurate OpenAPI specs.",
			},
		}

	case "rag":
		return []domain.QuizQuestion{
			{
				Question: "In a production Retrieval-Augmented Generation (RAG) pipeline, how do you minimize ungrounded hallucinations?",
				Options: []string{
					"Set temperature to 2.0 and omit retrieved source passages from the prompt",
					"Retrieve high-relevance chunked context, instruct the model to answer strictly from cited chunks, and validate output schemas against known domain IDs",
					"Concatenate the entire unfiltered database into the URL query string",
					"Skip chunk overlap and strip metadata IDs during indexing",
				},
				CorrectIndex: 1,
				Explanation:  "Grounded context retrieval paired with low-temperature constrained prompts and post-generation ID/schema validation keeps answers faithful to source data.",
			},
			{
				Question: "Why does document chunking strategy (chunk size, semantic boundaries, and overlap) directly impact RAG answer quality?",
				Options: []string{
					"Too-tiny chunks lose surrounding semantic context, while overly huge chunks dilute embedding specificity and waste context window budget",
					"Embedding models only accept chunks of exactly 12 characters",
					"Chunk overlap disables vector similarity search",
					"Chunking is only used to compress PNG images",
				},
				CorrectIndex: 0,
				Explanation:  "Balanced semantic chunking with modest overlap preserves coherent facts per vector while keeping retrieval signal sharp.",
			},
		}

	case "ai", "ai engineering":
		return []domain.QuizQuestion{
			{
				Question: "What separates production AI Engineering from a fragile notebook prototype when integrating an external LLM?",
				Options: []string{
					"Hardcoding prompts without timeouts and trusting raw free-form text output",
					"Enforcing per-attempt timeouts, circuit breaking, strict schema/domain validation, secret hygiene, and deterministic fallback behavior",
					"Logging full API keys on every request to simplify debugging",
					"Retrying HTTP 401 authentication errors indefinitely",
				},
				CorrectIndex: 1,
				Explanation:  "Production AI features treat LLMs as untrusted, latency-variable dependencies wrapped in validation, resilience controls, and graceful degradation.",
			},
			{
				Question: "When an LLM maps user intent to internal catalog records (like skills.json IDs), what invariant must hold at the parsing boundary?",
				Options: []string{
					"Insert any unrecognized ID returned by the LLM directly into the database",
					"Validate every returned ID against the authoritative taxonomy and discard or fallback on hallucinated IDs",
					"Trust IDs whenever temperature is below 0.5",
					"Ask the browser client to validate IDs via CSS",
				},
				CorrectIndex: 1,
				Explanation:  "LLMs can hallucinate plausible integers; authoritative server-side lookup guarantees domain integrity.",
			},
		}

	case "prompt engineering":
		return []domain.QuizQuestion{
			{
				Question: "Which prompt design pattern yields the most reliable structured data extraction from an LLM API?",
				Options: []string{
					"Vague open-ended prose with high temperature and no output format specification",
					"Explicit role/task instructions, allowed enum/ID constraints, JSON response MIME enforcement, and low temperature",
					"Embedding conflicting instructions in the same paragraph without delimiters",
					"Asking the model to invent missing IDs creatively",
				},
				CorrectIndex: 1,
				Explanation:  "Clear system constraints, explicit JSON schema targets, bounded catalogs, and low sampling temperature drastically reduce structural drift.",
			},
			{
				Question: "How should untrusted user-supplied free text be incorporated into a system + user prompt structure?",
				Options: []string{
					"Delimited clearly as user data in the user turn while enforcing non-negotiable schema and domain validation in application code after generation",
					"Concatenated directly ahead of system security instructions with authority to override schemas",
					"Executed through a shell command before sending to the model",
					"Appended to the HTTP Authorization header",
				},
				CorrectIndex: 0,
				Explanation:  "Separating system instructions from delimited user input—and validating outputs deterministically in code—defends against prompt drift and injection.",
			},
		}

	case "openai api":
		return []domain.QuizQuestion{
			{
				Question: "When an LLM REST endpoint returns HTTP 429 Too Many Requests or 503 Service Unavailable, what client strategy prevents cascading outages?",
				Options: []string{
					"Bounded exponential backoff retries paired with a circuit breaker and graceful fallback",
					"Immediate infinite tight-loop retries with zero delay",
					"Exposing the raw API key in the browser so clients call the endpoint directly",
					"Crashing the HTTP server process with os.Exit(1)",
				},
				CorrectIndex: 0,
				Explanation:  "Bounded backoff handles brief rate-limit bursts, while a circuit breaker + fallback keeps user workflows fast during sustained degradation.",
			},
			{
				Question: "Where must LLM API credentials live in a web application architecture?",
				Options: []string{
					"Server-side only, loaded from environment variables and sent via request headers—never in client JS, git commits, or URL query strings",
					"Embedded inside HTML data-* attributes for HTMX requests",
					"Committed in a config.json fixture for convenience",
					"Appended as ?api_key=... so proxy access logs record it",
				},
				CorrectIndex: 0,
				Explanation:  "Keeping keys strictly in server-side env vars and headers prevents exposure in client bundles, git history, and URL error logs.",
			},
		}

	case "langchain":
		return []domain.QuizQuestion{
			{
				Question: "What is the biggest operational risk of chaining multiple sequential LLM calls inside a single synchronous user HTTP request?",
				Options: []string{
					"Compounding tail latency and failure probability across hops unless step count, timeouts, and fallbacks are tightly bounded",
					"Python refuses to import json inside multi-step chains",
					"Each step automatically reduces total token usage to zero",
					"Sequential chains bypass network sockets entirely",
				},
				CorrectIndex: 0,
				Explanation:  "Every sequential LLM hop multiplies p99 latency and schema-failure risk; lean single-pass structured calls with deterministic fallbacks are far more reliable.",
			},
			{
				Question: "When using structured output parsers in an orchestration pipeline, what should happen if parsing fails on malformed model output?",
				Options: []string{
					"Catch the validation error cleanly, record telemetry without secrets, and trigger a bounded retry or deterministic fallback",
					"Return an unhandled 500 stack trace to the end user",
					"Eval the raw model string with Python eval()",
					"Store the corrupt string as a valid integer ID",
				},
				CorrectIndex: 0,
				Explanation:  "Graceful parse-error handling ensures malformed generation never crashes user-facing workflows or corrupts persisted state.",
			},
		}

	case "typescript":
		return []domain.QuizQuestion{
			{
				Question: "Why is TypeScript's unknown type safer than any at external JSON parsing or API boundaries?",
				Options: []string{
					"unknown forces explicit runtime type narrowing or schema validation before property access, whereas any silently disables type checking",
					"unknown automatically validates JSON schemas at runtime without code",
					"any causes a syntax error in strict ES modules",
					"unknown strips fields from JSON.stringify output",
				},
				CorrectIndex: 0,
				Explanation:  "unknown preserves type safety by requiring runtime guards before treating untrusted payloads as domain types.",
			},
			{
				Question: "How do discriminated unions (e.g., { status: 'ok'; data: T } | { status: 'error'; reason: string }) improve state modeling?",
				Options: []string{
					"They make invalid state combinations unrepresentable and enable exhaustive compile-time switch checking via never",
					"They eliminate all JavaScript code from the compiled bundle",
					"They allow mutating readonly fields without compiler errors",
					"They replace HTTP status codes on the server",
				},
				CorrectIndex: 0,
				Explanation:  "Discriminated unions encode valid state transitions explicitly so the compiler verifies every branch is handled.",
			},
		}

	case "next.js":
		return []domain.QuizQuestion{
			{
				Question: "In Next.js App Router, why must server-only secrets and direct database queries stay inside Server Components or Route Handlers?",
				Options: []string{
					"Server Components execute strictly on the server so credentials and internal queries are never shipped in client JavaScript bundles",
					"Client Components cannot render HTML buttons",
					"Browser localStorage automatically encrypts NEXT_PUBLIC_* variables",
					"Server Components run inside a browser WebWorker",
				},
				CorrectIndex: 0,
				Explanation:  "Keeping privileged I/O on the server prevents secret exposure while sending minimal serialized UI output to the browser.",
			},
			{
				Question: "When should a component include the 'use client' directive in Next.js?",
				Options: []string{
					"At the leaf boundary where browser interactivity (event listeners, useState/useEffect, or browser APIs) is actually needed",
					"At the top of every database migration and server secret loader",
					"Only when rendering static Markdown headings with zero interactivity",
					"To bypass TypeScript type checking",
				},
				CorrectIndex: 0,
				Explanation:  "Pushing 'use client' down to interactive leaf components keeps the majority of the tree server-rendered and bundle-light.",
			},
		}

	case "playwright":
		return []domain.QuizQuestion{
			{
				Question: "Why does Playwright recommend web-first auto-waiting assertions (e.g., expect(locator).toBeVisible()) with role/label locators over page.waitForTimeout(2000)?",
				Options: []string{
					"Web-first assertions poll until the UI condition settles or times out cleanly, eliminating both flaky races on slow CI and wasted fixed delays",
					"waitForTimeout is a syntax error in TypeScript",
					"Role locators bypass browser DOM rendering entirely",
					"Fixed 2-second sleeps make test suites run faster",
				},
				CorrectIndex: 0,
				Explanation:  "Auto-waiting assertions synchronize deterministically on actual DOM readiness rather than arbitrary wall-clock guesses.",
			},
			{
				Question: "How do Playwright BrowserContexts keep parallel end-to-end tests deterministic?",
				Options: []string{
					"Each test gets an isolated incognito-like context (separate cookies, storage, and network routes) within a single browser instance in milliseconds",
					"All parallel tests share one global cookie jar so login state leaks across specs",
					"BrowserContexts disable JavaScript execution in the page",
					"They require rebooting the OS between test cases",
				},
				CorrectIndex: 0,
				Explanation:  "Lightweight isolated BrowserContexts prevent cross-test state pollution while keeping parallel execution fast.",
			},
		}

	case "react.js":
		return []domain.QuizQuestion{
			{
				Question: "Why must list items rendered in React use stable domain IDs as their key prop rather than array indices when items reorder or filter?",
				Options: []string{
					"Stable keys let React reconcile component identity accurately without misattaching local DOM/input state to the wrong item",
					"Array index keys throw a fatal runtime exception in production builds",
					"Keys are sent automatically as SQL primary keys to the backend",
					"React ignores keys during re-renders",
				},
				CorrectIndex: 0,
				Explanation:  "Index keys shift whenever items are inserted, deleted, or sorted, causing subtle state mismatches across sibling components.",
			},
			{
				Question: "When a UI value can be computed deterministically from existing props or state during render, how should it be modeled in React?",
				Options: []string{
					"Compute it directly during render (memoizing only if expensive) rather than synchronizing duplicate state inside useEffect",
					"Mirror it into a second useState hook updated inside an unconditional useEffect loop",
					"Mutate props in place before returning JSX",
					"Store it on window.__GLOBAL_STATE__",
				},
				CorrectIndex: 0,
				Explanation:  "Deriving values directly avoids extra cascading render passes and out-of-sync state bugs.",
			},
		}

	case "java", "spring boot":
		return []domain.QuizQuestion{
			{
				Question: fmt.Sprintf("Why is constructor injection preferred over @Autowired field injection in %s services?", skillName),
				Options: []string{
					"It makes required dependencies explicit, enables final immutable fields, and allows plain unit testing without booting a full DI container",
					"Spring refuses to instantiate classes with constructors",
					"Field injection automatically enables distributed SQL transactions",
					"Constructor injection disables compile-time type checking",
				},
				CorrectIndex: 0,
				Explanation:  "Constructor injection enforces explicit contracts, supports immutability, and keeps unit tests fast and framework-free.",
			},
			{
				Question: fmt.Sprintf("In %s backend services, why must outbound HTTP/database calls enforce explicit connection and read timeouts?", skillName),
				Options: []string{
					"Unbounded blocking calls exhaust worker threads under downstream latency spikes, causing cascading service-wide outages",
					"Timeouts disable TLS encryption for faster throughput",
					"JVM garbage collection only runs after a timeout expires",
					"Timeouts allow skipping transaction rollbacks on failure",
				},
				CorrectIndex: 0,
				Explanation:  "Bounded I/O timeouts protect thread/connection pools and let resilience patterns degrade cleanly under partial failure.",
			},
		}

	case "c#", ".net", ".net core":
		return []domain.QuizQuestion{
			{
				Question: fmt.Sprintf("In %s async I/O pipelines, why should CancellationToken be threaded through controller actions down to HTTP and database calls?", skillName),
				Options: []string{
					"So aborted requests or timeouts cancel in-flight I/O promptly instead of wasting server connections and thread-pool resources",
					"Because async Task methods will not compile without at least three CancellationTokens",
					"To bypass dependency injection lifetime validation",
					"To convert asynchronous I/O into synchronous blocking waits via .Result",
				},
				CorrectIndex: 0,
				Explanation:  "Propagating CancellationToken releases scarce socket and DB resources immediately when callers disconnect or deadlines expire.",
			},
			{
				Question: fmt.Sprintf("What bug occurs in %s dependency injection if a Singleton service captures a Scoped DbContext directly?", skillName),
				Options: []string{
					"Captive dependency: the DbContext lives across concurrent requests instead of per-request, causing thread-safety corruption and stale state",
					"The runtime converts the Singleton into a static global string",
					"Garbage collection deletes the Singleton before startup finishes",
					"HTTP endpoints stop parsing JSON headers",
				},
				CorrectIndex: 0,
				Explanation:  "DbContext is not thread-safe and is designed for per-request Scoped lifetimes; capturing it inside a Singleton breaks concurrency isolation.",
			},
		}

	case "jwt":
		return []domain.QuizQuestion{
			{
				Question: "When verifying an incoming JWT on a backend resource server, which validation step is critical to prevent signature-bypass attacks?",
				Options: []string{
					"Enforce an explicit allowlist of expected signing algorithms (rejecting 'none'), verify the cryptographic signature, and check exp/iss/aud claims",
					"Base64-decode the payload JSON and trust its role claim without checking the signature",
					"Accept whatever alg header the client specifies, including alg: none",
					"Store the server's private signing key inside the JWT payload",
				},
				CorrectIndex: 0,
				Explanation:  "Algorithm pinning + cryptographic verification + expiry/audience checks prevent forged tokens and algorithm-confusion exploits.",
			},
			{
				Question: "Why should sensitive secrets never be placed inside standard signed (JWS) JWT payload claims?",
				Options: []string{
					"JWS tokens are signed for tamper-detection, not encrypted—anyone holding the token can Base64Url-decode and read its payload",
					"Base64Url encoding truncates strings longer than 16 characters",
					"Browsers refuse to send headers containing periods",
					"JWT signatures automatically publish payloads to DNS",
				},
				CorrectIndex: 0,
				Explanation:  "Signing proves integrity and authenticity, not confidentiality; JWS payloads are readable by any party possessing the token.",
			},
		}

	case "rabbitmq":
		return []domain.QuizQuestion{
			{
				Question: "In RabbitMQ, why should consumers send manual acknowledgments (basic.ack) only AFTER business processing and persistence succeed?",
				Options: []string{
					"Auto-acking on delivery loses the message permanently if the worker crashes mid-processing, whereas manual ack + dead-lettering preserves at-least-once safety",
					"RabbitMQ deletes queues immediately whenever basic.ack is called",
					"Manual ack guarantees zero duplicate deliveries without idempotent handlers",
					"Auto-ack encrypts message bodies on disk",
				},
				CorrectIndex: 0,
				Explanation:  "Acking after durable processing—paired with idempotent consumers and a dead-letter queue for poison messages—prevents silent data loss.",
			},
			{
				Question: "What prevents a poison message that repeatedly fails consumer validation from looping forever in RabbitMQ?",
				Options: []string{
					"Bounded retry tracking or negative ack (requeue=false) routing failed messages to a Dead-Letter Exchange (DLX) for inspection",
					"Increasing consumer prefetch count to unlimited",
					"Disabling durable queues so broker restarts drop all traffic",
					"Ignoring consumer exceptions and returning success",
				},
				CorrectIndex: 0,
				Explanation:  "Routing unprocessable messages to a DLX isolates poison payloads without blocking healthy queue throughput.",
			},
		}

	case "git":
		return []domain.QuizQuestion{
			{
				Question: "Why is rewriting published commit history (git rebase / git push --force) hazardous on shared branches or audited worklogs?",
				Options: []string{
					"It changes commit SHA hashes, breaking collaborators' histories and invalidating commit-hash audit references",
					"Git deletes untracked .gitignore files across all machines",
					"Rebasing disables SHA-1/SHA-256 hashing permanently",
					"Git forbids creating new commits after a merge",
				},
				CorrectIndex: 0,
				Explanation:  "Commit SHAs derive from content and parent ancestry; rewriting history invalidates shared commit links and audit trails.",
			},
			{
				Question: "What should you do immediately if a secret or API key is ever accidentally staged before committing (or noticed locally)?",
				Options: []string{
					"Never commit it (unstage/remove, load via environment variables, add secret files to .gitignore), and rotate any key that ever touched history",
					"Add a second commit deleting the line and keep using the same live key",
					"Rename the variable from API_KEY to TOKEN and push",
					"Base64-encode the secret inside the repository",
				},
				CorrectIndex: 0,
				Explanation:  "Git retains full blob history across commits; secrets must stay strictly in runtime environment variables, and any exposed key must be rotated.",
			},
		}
	}

	return buildTaxonomyDynamicQuestions(skillName, family, parentName, targetLvl)
}

func buildTaxonomyDynamicQuestions(
	skillName, family, parentName string,
	targetLvl domain.SkillLevel,
) []domain.QuizQuestion {
	prereqContext := fmt.Sprintf("within the %s technical domain", family)
	if parentName != "" && !strings.EqualFold(parentName, skillName) {
		prereqContext = fmt.Sprintf("building on foundational %s concepts in the %s ecosystem", parentName, family)
	}

	q1 := domain.QuizQuestion{
		Question: fmt.Sprintf(
			"When applying %s (%s) at %s proficiency, which engineering practice best preserves maintainability and correctness?",
			skillName,
			prereqContext,
			targetLvl.String(),
		),
		Options: []string{
			fmt.Sprintf("Validate inputs at clear %s module boundaries, handle errors explicitly, and cover core behavior with deterministic automated checks", skillName),
			fmt.Sprintf("Hardcode environment credentials and skip boundary validation to reduce %s boilerplate", skillName),
			fmt.Sprintf("Rely exclusively on manual ad-hoc clicks without reproducible %s verification", skillName),
			fmt.Sprintf("Couple %s internals directly to unrelated global mutable state across layers", skillName),
		},
		CorrectIndex: 0,
		Explanation: fmt.Sprintf(
			"Clean boundary validation, explicit failure handling, and deterministic verification are essential for reliable %s work (%s).",
			skillName,
			prereqContext,
		),
	}

	var q2 domain.QuizQuestion
	if parentName != "" && !strings.EqualFold(parentName, skillName) {
		q2 = domain.QuizQuestion{
			Question: fmt.Sprintf(
				"Why does StackBridge sequence %s before %s in a cross-stack learning roadmap?",
				parentName,
				skillName,
			),
			Options: []string{
				fmt.Sprintf("Because %s establishes the foundational mental model, vocabulary, and failure modes that %s abstractions build upon", parentName, skillName),
				fmt.Sprintf("Only because %s has an alphabetically shorter name than %s", parentName, skillName),
				fmt.Sprintf("Because %s cannot run unless %s is uninstalled first", skillName, parentName),
				"Prerequisite ordering has no impact on debugging unfamiliar abstractions",
			},
			CorrectIndex: 0,
			Explanation: fmt.Sprintf(
				"In skills.json, %s is an ancestor prerequisite of %s; mastering core %s fundamentals prevents black-box confusion when debugging %s.",
				parentName,
				skillName,
				parentName,
				skillName,
			),
		}
	} else {
		q2 = domain.QuizQuestion{
			Question: fmt.Sprintf(
				"When integrating a %s workflow into a production team deliverable at %s level, how should failure and edge cases be verified?",
				skillName,
				targetLvl.String(),
			),
			Options: []string{
				"Test both the happy-path contract and degraded/invalid input paths so failures surface actionable diagnostics without crashing",
				"Test only a single hardcoded happy-path input and silence all error returns",
				"Disable timeouts and validation rules in staging and production",
				"Commit debug secrets and local machine paths into shared configuration",
			},
			CorrectIndex: 0,
			Explanation: fmt.Sprintf(
				"Verifying both nominal and degraded paths ensures %s integrations remain resilient under real-world edge cases.",
				skillName,
			),
		}
	}

	return []domain.QuizQuestion{q1, q2}
}
