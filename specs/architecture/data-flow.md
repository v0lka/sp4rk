# Data Flow

## Context

Understanding how data moves through sp4rk is essential for safely modifying any layer. This spec traces the major flows inside the engine — from a task entering via `Framework.Execute` through the ReAct loop, the Plan&Execute cycle, tool execution, blackboard state, and event emission. sp4rk is engine-only: a host application supplies the user message, the callbacks (`Events`, `ConfirmFunc`, `HITLHandler`), and the shared infrastructure; the flows below assume those are wired via `Config`.

## Request Lifecycle

A task enters the engine and flows downward through the layers:

```
host application: calls Framework.Execute(ctx, systemPrompt, events, userMessage) / RunF(ctx)… / TaskF(ctx, task)…
         │
         ▼
sp4rk root orchestration layer (TaskBuilder, in the root package)
  │  composes the Plan&Execute pipeline and drives it end-to-end:
  │
  ├─ 1. (optional) CLASSIFY — host-side composition: the host itself calls
  │      agent/router.Router.Route(ctx, msg, tools, history, skills); the
  │      root TaskBuilder never calls Route, and root never imports
  │      agent/router. The host threads the RoutingDecision
  │      {Domain, Complexity, MatchedSkills, NeedsClarification, MatchedTools*}
  │      into the pipeline: planner mode via planner.Config.DomainFromContext /
  │      ComplexityFromContext, compaction strategy via TaskBuilder .Compaction
  │        (code → sliding_window, research → summarization,
  │         general/mixed <4 → sliding_window, ≥4 → hierarchical)
  │      (* MatchedTools is populated only when semantic tool selection is enabled.)
  │
  ├─ 2. PLAN: planner.Planner.Plan → Plan (DAG of PlanSteps)
  │      → events: OnPlanGenerated(stepCount, steps) via orchestration.Events
  │      → blackboard: bb.SetPlan(plan)
  │
  ├─ 3. EXECUTE: for each ready step (in DAG order):
  │      └─ orchestration.Conductor.Run(ctx, step.Description, bb, tools, events, strategy)
  │           ├─ builds ONE ContextManager + ONE Executor
  │           └─ Executor.Run(ctx, tools, cm) — a single ReAct loop
  │                └─ LLM → ToolCall → Observe → repeat
  │                → events: AssistantChunk, ToolCall, ToolResult, Thought, ...
  │      → step results written to the Blackboard
  │      (in single-step mode step 1 is skipped and Conductor.Run runs once for
  │       the whole task; in multi-step mode it runs once per ready step)
  │
  ├─ 4. REFLECT (on failure): agent/reflector.Reflector.Reflect(ctx, trajectory, plan, prevReflections)
  │      → events: OnReflected(reflection, attempt, maxAttempts) via orchestration.Events
  │      → retry | replan (Planner.Replan → back to step 2) | abort
  │
  └─ 5. RETURN: ExecutionResult {Output, Blackboard, Status, Reflections}
         │
         ▼
host application: reads ExecutionResult, persists state, updates UI
```

`orchestration.Conductor.Run` is a **thin primitive**, not the pipeline driver. It builds one `ContextManager` and one `Executor`, calls `Executor.Run` exactly once, maps the result onto an `ExecutionStatus`, and returns an `ExecutionResult` — it performs no classification, planning, DAG iteration, or reflection. The classify/plan/execute/reflect/replan coordination above is owned by the root `TaskBuilder`, which calls `Conductor.Run` once per task (single-step) or once per ready step (multi-step). This matches [ADR-005](../decisions/005-conductor-orchestration-pipeline.md): *Conductor = a single `Executor.Run` that owns a task end-to-end*.

The six `ExecutionStatus` values are: `success` (loop finished), `partial` (step budget exhausted without finishing), `failed` (error), `cancelled` (context cancelled), `paused` (cooperative step-boundary checkpoint), and `aborted` (the root layer halts after the reflector recommends abort). `Conductor.Run` itself returns `success` / `partial` / `failed` / `cancelled` / `paused`; `aborted` is derived by the `TaskBuilder`'s terminal-status logic.

## Entry Points

There are two ways to run a task:

- **`Framework.Execute`** — the convenience path. The `Framework` creates a `Conductor` and a per-task blackboard (a `CheckpointedBlackboard` when a `Checkpointer` is configured, else a `MapBlackboard`), runs the task, and returns an `ExecutionResult`. Best for one-off tasks.
- **`Framework.NewConductor`** — returns a reusable `Conductor` already wired with the framework's shared infrastructure (LLM router, tool registry, tool cache). The host then calls `Conductor.Run` directly with its own `Blackboard`. Best for repeated or session-scoped use.

`RunF` is the fluent counterpart of `Framework.Execute` — a single ReAct loop configured declaratively through `RunBuilder`; `TaskF` drives the Plan&Execute pipeline through `TaskBuilder`.

## The ReAct Loop

The `Executor` (in `github.com/v0lka/sp4rk/agent`) runs a Reason → Act → Observe loop. Each iteration is a `Step`:

```
┌──────────────────────────────────────────────────┐
│  1. Check cancellation → cooperative pause       │
│     → poll one live user message                 │
│  2. ContextManager.BuildPrompt()                 │
│     └─ pending resume interjection is final user │
│  3. LLMCaller.Call(ctx, ChatRequest)             │
│      └─ llm.Router → active provider/model       │
│      └─ success consumes pending interjection;   │
│         context-window failure compacts + retries│
│  4. Parse response → Thought + ToolCall(s)       │
│  5. HITLHandler.OnToolCall() (if configured)     │
│      └─ may confirm / modify / reject            │
│  6. ToolExecutor.Execute() → tools.ToolRegistry  │
│  7. After a dirty response group, run one        │
│     configured verify-on-edit command            │
│  8. Record Observation in the Step               │
│     └─ trust flag + [verify_on_edit] note        │
│  9. ContextManager.AddStep()                     │
│ 10. CheckFill() → maybe Compact()                │
│ 11. Check circuit breakers → maybe nudge/abort   │
└──────────────────────────────────────────────────┘
            │
            ▼
   finish tool called?  ──yes──→  return (ExecutorResult.Finished = true)
            │ no
            ▼
   step budget left?    ──no──→  HITLHandler.OnStepLimit
            │ yes                     │ (grant or deny)
            ▼                          ▼
        next iteration            deny → return (Finished = false)
```

A `Step` captures one iteration:

```go
type Step struct {
    Thought          string
    ReasoningContent string
    ReasoningItems   []llm.ReasoningItem
    ThinkingBlocks   []llm.ThinkingBlock   // Anthropic thinking round-trip
    Action           llm.ToolCall
    Observation      string
    IsError          bool
    ErrorKind        ToolErrorKind         // typed error class of the result
    TokensUsed       int
    UserNudge        string
    ResponseGroup    int64
    IsUntrusted      bool
    CacheHash        string
    Images           []llm.ContentBlock    // multimodal tool result (ADR-015)
    MutationEpoch    int                   // history-mutation epoch marker
}
```

The loop terminates in one of four ways:

1. **Finish** — the agent calls the `finish` tool. `ExecutorResult.Finished` is `true`; `ExecutionResult.Status` is `"success"`.
2. **Budget exhausted** — `MaxSteps` iterations complete without a finish call. `HITLHandler.OnStepLimit` decides whether to grant more steps or stop. If denied, `Finished` is `false` and `Status` is `"partial"`.
3. **Circuit breaker** — consecutive identical calls, parse errors, truncation, or fruitless results trip an abort threshold, stopping the loop early.
4. **Cooperative pause** — the pause checker fires before the live-message poll at a step boundary. The executor returns `ErrPaused` plus the completed trajectory; the Conductor maps it to `"paused"`, preserves empty output, and leaves the host queue undrained for resume.

A resumed run may seed both prior `Step` values and `PendingUserInterjection`. The interjection remains the final user turn through reactive-compaction retries and is consumed only after one LLM response succeeds. Independently, verify-on-edit runs a host-configured command once per response group containing a successful `write_file`/`edit_file`; its capped note is part of the observation and is flushed before finish/pause.

## Plan & Execute Flow

For complex tasks, the **root orchestration layer (`TaskBuilder`)** composes three engine primitives — Planner, Conductor, and Reflector — into a plan→execute→reflect→replan cycle. The `Conductor` itself is the thin primitive described above (one `Executor.Run` per call); the `TaskBuilder` is what iterates the DAG and wires reflection around it.

```
   user message
        │
        ▼
   ┌─────────┐    Plan()     ┌──────────┐
   │ Planner │ ────────────→ │  Plan    │  (DAG of PlanSteps)
   └─────────┘               │  (DAG)   │
                             └────┬─────┘
                                  │ TaskBuilder runs each ready step
                                  ▼
                          ┌───────────────┐
                          │ Conductor.Run │  one step = one Executor.Run
                          │ (per step)    │  (a single ReAct loop)
                          └───────┬───────┘
                                  │ step failed?
                                  ▼
                          ┌───────────────┐
                          │  Reflector    │  analyzes trajectory
                          └───────┬───────┘
                                  │ Reflection
                                  ▼
                       retry  /  replan  /  abort
```

1. **Planner** — `Planner.Plan` generates a `Plan`: a DAG of `PlanStep` values, each with a summary, description, `DependsOn` dependencies, a parallelism hint, estimated tools, and an optional `AgentProfile`. The planner may run a short ReAct exploration loop first (informed-exploration mode) based on the router's domain/complexity decision.
2. **Conductor** — the `TaskBuilder` runs each ready step by calling `Conductor.Run`, which builds one `Executor` and runs a single ReAct loop (one `Executor.Run`). Steps are dispatched in DAG order, and the shipped `TaskBuilder` runs its ready-step set **sequentially**; parallel dispatch is an engine capability (`agent.RunSubAgent`/`agent.RunSubAgentsParallel`) that a host wires itself (see [Subagent Delegation Flow](#subagent-delegation-flow)). Results are written to the `Blackboard`.
3. **Reflector** — when a step fails, `Reflector.Reflect` examines the trajectory and prior reflections, then returns a `Reflection` with a root cause, hypotheses, and a suggested action: `"retry"`, `"replan"`, or `"abort"`.
4. **Retry/replan** — the `TaskBuilder` consults the reflection. A retry re-runs the step (up to the `TaskBuilder`'s retry budget — `TaskBuilder.MaxRetries`, default `2`). A replan asks the `Planner` to generate a new plan accounting for completed steps and the failure (bounded by `TaskBuilder.MaxReplans`, default `3`). An abort stops execution with `Status == "aborted"`.

## Subagent Delegation Flow

Parallelism within a plan is achieved by launching subagents rather than sharing a single executor. The dispatcher is **not** the shipped root `TaskBuilder` (which runs its ready-step set sequentially, one `Conductor.Run` at a time) — the fan-out below is the engine capability `agent.RunSubAgentsParallel(ctx, []agent.SubAgentTask, ...)`, which a host wires when it wants parallel steps:

```
parallel dispatcher (host wiring via agent.RunSubAgentsParallel) fans out ready steps
         │
         ▼
per task → agent.RunSubAgent(ctx, stepID, executor, cm, taskTools, taskDesc, model, emitter, todoUpdateFunc)
         │  (takes a pre-built *Executor + ContextManager; separate goroutine)
         ▼
events: SubAgentLaunch(step)   ← streamed to host
         │
         ▼
Executor.Run ReAct loop (independent of sibling subagents)
         │
         ▼
result written to shared Blackboard: bb.SetStepResult(stepID, output, err, steps)
         │
         ▼
events: SubAgentComplete(step)
```

The `Executor` is **not** thread-safe for concurrent loops on the same instance. Parallel steps always get separate executors and context managers, coordinated through the shared `Blackboard` rather than direct references.

## Event Flow

The `Events` interface (in `github.com/v0lka/sp4rk/agent`) is the engine's only channel for streaming lifecycle updates. The host application supplies an implementation; `NoopEvents` is the no-op default. Assistant-text streaming is opt-in (`agent.WithStreaming(true)` / `ConductorConfig.Streaming` / the fluent `.Streaming(true)`): when enabled, `AssistantChunk` carries each incremental LLM text delta as it arrives; otherwise it carries the full assistant text once, at finalization. `AssistantDone` is emitted exactly once per assistant response that ends the loop (implicit finish): a response that ends in tool calls delivers its streamed deltas — or nothing, when streaming is off — without an `AssistantDone` terminator; the stream state is reset only when `AssistantDone` is emitted (an implicit finish) or at Run exit, so a streaming consumer sees the deltas of successive tool-call turns accumulate into one live sequence — a later response does not itself open a fresh sequence. Both events are suppressed when `suppressAssistantEvents` is set.

```
Executor / Conductor / SubAgent (via Events interface)
         │  agent.Events: StepStart, Thought, ToolCall, ToolResult,
         │    StepComplete, SubAgentLaunch, SubAgentComplete, SubAgentPaused,
         │    AssistantChunk, AssistantDone, ContextFill, ContextCompaction,
         │    Finishing, ExecutorDiagnostic
         ▼
host-supplied Events implementation
         │
         ▼
host decides what to do: persist to storage, push to a UI, log, drop, ...
```

`SubAgentPaused(stepID, duration)` fires instead of `SubAgentComplete` when a subagent stops at a cooperative pause — a recoverable checkpoint, not a termination.

Plan/reflection lifecycle events — `OnPlanGenerated`, `OnStepStarted`, `OnStepCompleted`, `OnReflected`, `OnRetry`, `OnReplanFailed`, and the rest — are **not** on `agent.Events`. They are emitted through the separate `orchestration.Events` interface (in `github.com/v0lka/sp4rk/orchestration`), which **embeds** `agent.Events`. A host that participates in Plan&Execute implements `orchestration.Events`; the ReAct loop alone needs only `agent.Events`.

Event emission is **decoupled from persistence**. The engine emits events; it does not write task state to a database. If the host needs durable state, it persists on the `OnBlackboardChanged` callback (fired after every successful blackboard write — only when a `Checkpointer` is configured: the hook rides `CheckpointedBlackboard.SetOnChanged`, and an in-memory `MapBlackboard` emits no change notifications) or by reading the `ExecutionResult` / using a `Checkpointer`. This keeps sp4rk free of storage assumptions.

## Tool Execution Flow

```
Executor decides to call a tool
         │
         ▼
ToolExecutor.Execute(ctx, name, input)
         │
         ▼
tools.ToolRegistry.Execute(ctx, name, input)
  │
  ├─ 1. Lookup tool by name
  ├─ 2. Pre-dispatch input validation (ValidateToolInput, fail-open):
  │       structurally invalid input is rejected before any policy or
  │       override is consulted; built-in schemas are closed sets,
  │       MCP-proxied schemas open
  ├─ 3. (host-side enforcement — symlink gate, auto-approval — rides the
  │       ToolJudger/ConfirmFunc at policy-application time (step 5); a
  │       host may also wrap registry.Execute around the pipeline)
  ├─ 4. Resolve effective policy (per-tool override > tool default)
  ├─ 5. Apply policy:
  │      ├─ PolicyAlwaysAllow → execute (unless ToolJudger flags the call)
  │      ├─ PolicyAlwaysDeny  → return error ToolResult
  │      └─ PolicyUserConfirm → ConfirmFunc(ctx, ConfirmationRequest) blocks
  │                              until the host responds
  │             │ (on ConfirmAllowOnce)
  │             ▼
  │      tool.Execute(ctx, input) → ToolResult{Content, IsError}
  │
  └─ returns ToolResult
         │
         ▼ (back in Executor)
cache + two-stage truncation
  │
  ├─ Non-cacheable tools skip only the eager caching of small,
  │  untruncated results; any truncated result (cacheable or not)
  │  is cached on demand, its hash embedded in the truncation notice
  │  for tool_result_read recovery
  ├─ Store full result in ToolResultCache (key = shortest unique SHA256 prefix)
  ├─ Stage 1: per-tool line/byte truncation (fragmentation nudge with hash)
  └─ Stage 2: token-based ToolResultBudget hard cap
```

The registry is **fail-closed**: a `PolicyUserConfirm` tool is denied when no `ConfirmFunc` is configured, so an injected instruction cannot trigger a silent mutation in a default-configured engine. See [security-model.md](security-model.md).

## Blackboard Flow

The `Blackboard` is the thread-safe shared state for a Plan&Execute run:

```
root TaskBuilder — a Plan&Execute run
  │  (Conductor.Run is the single Executor.Run inside each step)
  │
  ├─ Receives/creates Blackboard (MapBlackboard, or CheckpointedBlackboard
  │   wrapping a store + Checkpointer)
  │
  ├─ Stores the Plan on the Blackboard
  │
  ├─ Each step executor:
  │   ├─ Reads prior step outputs only through the read_step_output
  │   │   tool adapter (NewStepOutputStore → bb.GetStepResult);
  │   │   the engine never injects dependency outputs automatically
  │   ├─ Writes own result:        bb.SetStepResult(stepID, output, err, steps)
  │   └─ Stores facts:             bb.StoreFact(fact)
  │
  ├─ Reflector reads: the failed attempt's trajectory, bb.GetPlan(),
  │   and the reflections accumulated so far
  │
  └─ Final: result returned via ExecutionResult (AggregateOutput);
      the engine never calls bb.SetFinalResult in the run path
       → OnBlackboardChanged notifies the host (fires only on a
         CheckpointedBlackboard — a Checkpointer must be configured)
```

Steps communicate through the blackboard: one step can `StoreFact` with keywords, and a later step can `SearchFacts` to retrieve it. The `OnBlackboardChanged` callback on `Config` fires after every successful write — but only when a `Checkpointer` is configured: the hook rides `CheckpointedBlackboard.SetOnChanged`, and an in-memory `MapBlackboard` emits no change notifications — enabling the host to react (live UI updates, persistence).

## Invariants

- Every task enters the engine through `Framework.Execute`, `Framework.NewConductor`, `RunF`, or `TaskF` — there is no back door into the `Executor`.
- The `Executor` consumes `llm` and `tools` only through the `LLMCaller`, `ToolExecutor`, and `ContextManager` interfaces.
- Event emission is the host's responsibility; the engine never writes task state to a database.
- A `Blackboard` is per-task, lifecycle-tied to a single run; it is never shared across tasks.
- Parallel steps run in separate subagent goroutines with their own `Executor` and `ContextManager`, coordinated only through the shared `Blackboard`.
- Tool execution is fail-closed for `PolicyUserConfirm` tools when no `ConfirmFunc` is configured.
- At every executor boundary, pause is evaluated before a live user-message source; a paused checkpoint never consumes the next queued message.
- A pending resume interjection is retired only after successful LLM delivery, and a pending post-edit verification is flushed before a paused or finished result returns to the host (the terminal arms that return no result do not flush).

## Anti-Patterns

### ❌ Bypassing the engine entry points

All tasks must go through `Framework.Execute` / `Framework.NewConductor` / `RunF` / `TaskF`. Constructing an `Executor` directly and skipping the `Conductor` loses event emission, the blackboard, and Plan&Execute coordination.

### ❌ Sharing a single Executor across parallel steps

The `Executor` owns one ReAct loop and is not safe for concurrent iteration. Parallel steps require separate executors launched via `RunSubAgent`, coordinated through the `Blackboard`.

### ❌ Treating event emission as persistence

The engine emits `Events` but does not durably store state. A host that relies on events alone will lose state on restart; it must persist via `OnBlackboardChanged`, a `Checkpointer`, or the returned `ExecutionResult`.

### ❌ Sharing a Blackboard across tasks

The `Blackboard` is per-task. Reusing it across tasks corrupts step dependency resolution and reflection data.

### ❌ Calling tools outside the registry

Tools must execute through `tools.ToolRegistry.Execute` so policy resolution, the judge gate, the confirmation flow, caching, and truncation all apply. Calling `tool.Execute` directly bypasses every safety check.

## Related Specs

- [layers.md](layers.md) - Package layers the data flows through
- [security-model.md](security-model.md) - Tool execution gating and prompt-injection defense
- [../domains/orchestration/README.md](../domains/orchestration/README.md) - Conductor pipeline detail
- [../contracts/agent-execution.md](../contracts/agent-execution.md) - Host callbacks (Events, ConfirmFunc, HITL)
