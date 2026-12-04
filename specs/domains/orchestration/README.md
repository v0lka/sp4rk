# Orchestration

## Purpose

The orchestration domain turns a single ReAct agent loop into a multi-step, self-correcting execution engine. It provides the shared state container (the **Blackboard**), the plan data model (a DAG of steps), the single-loop task owner (the **Conductor**), request classification (the **Router**), plan generation (the **Planner**), failure analysis (the **Reflector**), and delegated parallel execution (**subagents**). Inside the Conductor, planning, decomposition, interaction, and reflection ride as tool calls (meta-tools) rather than structural pipeline phases; the SDK's root `TaskF`/`TaskBuilder` composes the plan-and-execute outer loop — planner, one reusable Conductor driving each step, reflector — on top of these primitives for hosts that want an engine-provided pipeline (see [architecture/data-flow.md](../../architecture/data-flow.md)).

## Key Files

- `github.com/v0lka/sp4rk/orchestration` — Conductor, ConductorConfig, Blackboard interface + MapBlackboard, Plan/PlanStep data model, ExecutionStatus/ExecutionResult, DAG utilities, Checkpointer persistence, StepDumpTracker trajectory dumps
- `github.com/v0lka/sp4rk/agent` — Executor (the ReAct loop primitive), Events, HITLHandler, FinishTool, RunSubAgent/RunSubAgentsParallel, trajectory + store context helpers
- `github.com/v0lka/sp4rk/agent/router` — request classification (domain, complexity, skills; optional semantic tool matching)
- `github.com/v0lka/sp4rk/agent/reflector` — failure analysis producing a `Reflection`
- `github.com/v0lka/sp4rk/planner` — DAG plan generation, replanning, continuation
- `github.com/v0lka/fl1nt/agents` — Subagent Profile discovery/parsing (`AgentManager`), referenced when a `PlanStep.Agent` targets a named profile
- `github.com/v0lka/fl1nt/llm` — Router (LLM caller), ModelRegistry, token counting
- `github.com/v0lka/fl1nt/memory` — `ContextWindow` backing each Conductor run; `github.com/v0lka/fl1nt/agent` — the `ContextManager` interface it satisfies
- `github.com/v0lka/fl1nt/prompt` — system-prompt construction with cache-break support

## Core Types

```go
// The single-loop task owner. Wraps an agent.Executor and wires in
// blackboard-backed stores so context-aware tools see shared state.
type Conductor struct {
    cfg ConductorConfig
    mu  sync.RWMutex // unexported; guards SetReasoningEffort and SetModel for concurrent use
}

// Every dependency a Conductor needs, populated by the caller before Run.
type ConductorConfig struct {
    LLM                 agent.LLMCaller
    Tools               agent.ToolExecutor
    ToolRegistry        *tools.ToolRegistry
    TokenCounter        llm.TokenCounter
    Model               string
    ModelRegistry       *llm.ModelRegistry
    ContextFactory      ContextManagerFactory   // required
    SystemPrompt        SystemPromptFactory     // required
    MaxSteps            int                     // defaults to 80 when zero
    ToolResultBudget    agent.ToolResultBudget
    CircuitBreaker      agent.CircuitBreakerConfig
    HITLHandler         agent.HITLHandler
    ToolCache           *agent.ToolResultCache
    PerToolTruncation   map[string]agent.ToolTruncationConfig
    ReasoningEffort     string
    PreWarningPercent   int
    Streaming           bool
    NonCacheableTools   []string
    StopTools           []string
    ConversationHistory       []llm.Message
    ContentBlocks             []llm.ContentBlock
    ResumeSteps               []agent.Step
    PendingUserInterjection   string
    PauseChecker              func(context.Context) bool
    UserMessageSource         func(context.Context) string
    ToolCallTimeout           time.Duration
    ToolCallTimeoutExemptTools []string
    CompactOnStart            bool
    VerifyOnEdit              agent.EditVerifyRunner
    VerifyOnEditMaxOutputChars int
}

// Shared, thread-safe container for all task state.
type Blackboard interface {
    GetOriginalRequest() string
    SetOriginalRequest(req string)
    GetPlan() *Plan
    SetPlan(plan *Plan)
    GetStepResult(stepID string) (StepResult, bool)
    GetStepSummary(stepID string) string
    GetAllStepResults() map[string]StepResult
    SetStepResult(stepID, output string, err error, steps []agent.Step)
    GetReflections() []Reflection
    AddReflection(r Reflection)
    GetFinalResult() string
    SetFinalResult(result string)
    Search(query string) []BlackboardEntry
    StoreFact(fact Fact)
    SearchFacts(keywords []string) []Fact
    GetFacts() []Fact
    AddAttachment(a Attachment)
    GetAttachments() []Attachment
    GetAttachment(id string) (Attachment, bool)
    RemoveAttachment(id string) bool
}

// A DAG of execution steps.
type Plan struct {
    Steps              []PlanStep
    ExplorationContext string
}

// Typed terminal outcome — callers consult Status instead of parsing Output.
type ExecutionStatus string // "success" | "partial" | "failed" | "aborted" | "cancelled" | "paused"

type ExecutionResult struct {
    Output       string
    Plan         *Plan
    Blackboard   Blackboard
    AttemptCount int
    Reflections  []Reflection
    Status       ExecutionStatus
    FailedSteps  int
    Summary      string
    Steps        []agent.Step // `json:"-"`; resumable trajectory returned on pause and terminal paths
}
```

## Flow

The pipeline below is a **host-side integration example**: the SDK ships the classification primitive (`agent/router`'s `Route`) and the `Conductor`; the host application composes classify → domain→strategy mapping → `Conductor.Run`. Neither `HandleRequest` nor a domain→strategy table exists in the SDK.

```
Host application: HandleRequest(ctx, message, bb, availableTools)
│
├─ 1. Classify: router.Route(ctx, message, tools, history, skills)
│      → RoutingDecision { Domain, Complexity, MatchedSkills }
│
├─ 2. Select compaction strategy from Domain (code→sliding, research→summarization,
│      general/mixed→sliding, hierarchical when complexity >= 4)
│
├─ 3. Build a Conductor from ConductorConfig (LLM caller, tool executor,
│      context factory, system-prompt factory, MaxSteps, circuit breakers, HITL)
│
├─ 4. conductor.Run(ctx, message, bb, availableTools, events, strategy)
│      │
│      │  A single ReAct loop owns the task end-to-end. The host application
│      │  supplies tools — including, optionally, host-defined delegation,
│      │  planning, interaction, and reflection tools built atop these primitives.
│      │
│      ├─ reads state from the blackboard (facts, step outputs, plan)
│      ├─ consumes resume steps and an optional pending user interjection
│      ├─ polls pause and live-message hooks at each step boundary
│      ├─ calls the Executor's tools (filesystem, search, web, …)
│      ├─ runs configured post-edit verification after successful file edits
│      └─ finish ends the task with a final answer
│
└─ 5. Return ExecutionResult { Status, Output, Blackboard }
```

The Conductor is the only top-level execution entry point this domain exposes. Delegation (running isolated ReAct loops in goroutines) is a host concern that builds on `agent.RunSubAgent`/`RunSubAgentsParallel`; the engine itself is agnostic to whether a host chooses to delegate.

## Invariants

- Exactly one Conductor `Executor.Run` instance owns a given task from start to finish.
- `Conductor.Run` injects `StepOutputStore`, `FactStore`, `AttachmentStore`, and `FinalResultStore` adapters derived from the blackboard into `ctx`, so blackboard-backed tools read shared state.
- Routing always produces a valid domain from `{"code", "research", "general", "mixed"}` after validation.
- Complexity is always clamped to `[1, 5]`.
- `ExecutionResult.Status` is the typed success contract: callers consult it instead of parsing `Output`.
- The Conductor's `finish`-join guard rejects `finish` while a `PendingDelegations` registry (injected via `WithDelegationRegistry`) reports pending async work.
- In host integrations, the blackboard is created once per first request and restored for continuations via a `Checkpointer` (the SDK's `TaskF` creates a fresh blackboard per `Execute`).
- The `finish` tool is always available in every run (appended automatically if absent).
- A `ContextManager` returned by the factory that implements `TaskAware`/`BlockTaskAware`/`ConversationAware`/`TrackerProvider`/`StepSeedable`/`InterjectionAware` gets the corresponding capabilities wired; otherwise they are safely skipped, except `StepSeedable` which is required when `ResumeSteps` is set (else `Run` fails fast). The executor consumes a pending interjection through `agent.InterjectionConsumer` only after a successful LLM response.

## Configuration

`ConductorConfig` is the single source of Conductor tuning. Notable defaults:

| Field | Default | Description |
| ----- | ------- | ----------- |
| `MaxSteps` | `80` (when zero) | Per-run ReAct step budget. |
| `ReasoningEffort` | `""` | Reasoning effort passed to reasoning-capable models. |
| `PreWarningPercent` | `0` (disabled) | Context-fill percentage that triggers a pre-compaction `store_fact` nudge. |
| `CircuitBreaker` | `DefaultCircuitBreakerConfig()` — applied by the root `Framework`'s config normalization; a hand-built `ConductorConfig` zero value passes through to the executor and disables loop protection (every threshold is `> 0`-guarded) | Loop-protection thresholds (see [executor.md](executor.md)). |
| `ResumeSteps` | `nil` | Prior ReAct steps to resume from a checkpoint. When non-empty, `Run` seeds the `ContextManager` (via `StepSeedable`) and the `Executor` (via `WithResumeSteps`); the steps count against `MaxSteps`. Requires a `StepSeedable` `ContextManager` (see [conductor.md](conductor.md)). |
| `PendingUserInterjection` | `""` | One-shot resume nudge appended after seeded history; retained through reactive-compaction retries and consumed after the first successful LLM response. |
| `PauseChecker` / `UserMessageSource` | `nil` | Optional step-boundary callbacks. Pause is checked first; one live message is polled only when the run continues. The pause checker is additionally polled mid-tool-call on the executor's `toolWatchdogInterval` ticker. |
| `ToolCallTimeout` | `0` (disabled) | Per-tool-call ceiling installed via `SetToolCallTimeout`: a single tool call whose wait exceeds it is abandoned and the run returns an error wrapping `agent.ErrToolTimeout` (naming the tool). Interactive/long-running tools can be exempted via `SetToolCallTimeoutExempt` (see [executor.md](executor.md#per-tool-call-ceiling-and-watchdog)). |
| `StopTools` | `nil` | Ordinary (host-provided) tools wired to the executor via `SetStopTools` as turn terminators: a successful call to a listed tool ends the run with `Finished == true`; a failed call does not (see [executor.md](executor.md#finish-guard)). |
| `ToolCallTimeoutExemptTools` | `nil` | Tool names exempt from the `ToolCallTimeout` ceiling. `nil` keeps `agent.DefaultToolCallTimeoutExemptTools`; a non-nil slice (even empty) replaces the default set wholesale — but the wait tools (`wait`, `wait_for_one`, `wait_for_all`) are exempt regardless (`agent`'s `alwaysExemptWaitTools`), so a replacement can only add exemptions, never remove the waits'. |
| `CompactOnStart` | `false` | Forces one compaction pass on the `ContextManager` right after resume/nudge seeding, before the first LLM call, regardless of fill thresholds — manual compaction of a paused task (see [conductor.md](conductor.md#compact-on-start)). Emits `ContextCompaction` only when the pass reports a result; reactive executor compaction is unaffected. |
| `VerifyOnEdit` | `nil` | User-configured verifier run once per response group containing a successful `write_file`/`edit_file`; nil disables it. |
| `VerifyOnEditMaxOutputChars` | `<= 0` → `4000` | Unicode-safe cap for the injected verification output. |
| `Streaming` | `false` | Enables live LLM text streaming on the main-loop Executor: text deltas are forwarded as `agent.Events.AssistantChunk` as they arrive; `false` preserves the non-streaming behavior (see [executor.md](executor.md#streaming)). |
| `ConversationHistory` | `nil` | Prior conversation messages (previous exchanges) rendered before the current task via the `ConversationAware` capability. |
| `ContentBlocks` | `nil` | Structured content blocks (text + images) for the task user message. When non-empty, `Run` calls `SetTaskWithBlocks` via the `BlockTaskAware` capability so providers render a multimodal user message; `nil`/empty preserves the legacy text-only `SetTask` path. |
| `ContextFactory` / `SystemPrompt` | required | Both must be non-nil or `Run` returns an error. |
| `ModelRegistry` | optional | Resolves model metadata; an unknown model falls back to a usable metadata (`ContextWindow=128000`, `OutputLimit=4096`). |

## Extension Points

- **Custom `ContextManagerFactory`** for alternative memory/compaction strategies (see [../memory/README.md](../memory/README.md)).
- **Custom `SystemPromptFactory`** to assemble the system prompt from the step description and model metadata.
- **Custom `Planner` / `Reflector`** — implement the `orchestration.Planner` / `orchestration.Reflector` interfaces (the SDK provides reference implementations in `planner` / `agent/reflector`).
- **Custom `Blackboard`** persistence via the `Checkpointer` interface and `CheckpointedBlackboard`.
- **Custom `Events`** — embed `orchestration.NoopEvents` and override only the hooks you need (plan/step/reflection lifecycle).
- **Delegation tools** — the host wires `delegate`/`declare_plan`/`reflect`/`cancel_delegation` as ordinary tools; the engine exposes the primitives (`RunSubAgent`, `PendingDelegations`, `Planner`, `Reflector`) they are built on.
- **Own plan-and-execute loop** — hosts assembling results themselves use the DAG utilities: `BuildPlanExecutionSteps(completedList, plan)` converts completed plan steps into a reflector-facing `[]agent.Step` trajectory, using the real executor steps when a `CompletedStep` carries them and a summary step built from the completion output otherwise; `AggregateOutput(completedSteps, plan, preCompletedIDs)` joins the outputs of terminal steps (steps nothing depends on), falls back to all step outputs when no terminal outputs exist, and excludes `preCompletedIDs` so a continuation run returns only newly produced output. The SDK's own `TaskF` builds `ExecutionResult.Output` with `AggregateOutput`.
- **Subagent Profiles** — a `PlanStep.Agent` names a profile from `agents.AgentManager` whose directive/tools/model/max-steps/redelegation policy are applied to the subagent executing that step (see [../agents.md](../agents.md) and [subagents.md](subagents.md)).

## Related Specs

- [conductor.md](conductor.md) — the single-loop task owner
- [executor.md](executor.md) — the ReAct loop primitive the Conductor wraps
- [router.md](router.md) — request classification
- [planner.md](planner.md) — DAG plan generation
- [reflector.md](reflector.md) — failure analysis and self-correction
- [subagents.md](subagents.md) — delegated parallel execution primitive
- [../agents.md](../agents.md) — Subagent Profiles that configure a launched subagent
- [../memory/README.md](../memory/README.md) — context management backing each run
- [../memory/blackboard.md](../memory/blackboard.md) — shared task state container
