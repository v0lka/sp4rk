# Agent Executor

The `agent` package provides the core **ReAct loop engine** — the component that drives an AI agent through iterative *Thought → Action → Observation* cycles until a task is finished or the step budget is exhausted. This document covers the `Executor`, the data types it produces and consumes, the circuit breakers that protect it, and the context-management interfaces it depends on.

> **Companion guide.** The fl1nt module documents the shared type vocabulary this executor speaks — `Step`, `ExecutorResult`, `LLMCaller`/`ToolExecutor`/`ContextManager`, `Events`, `HITLHandler`, `FinishTool`, the pause/timeout sentinels, the circuit-breaker and truncation defaults, and the context plumbing — in [fl1nt's agent guide](https://github.com/v0lka/fl1nt/blob/main/docs/agent.md). This page covers only what the sp4rk engine adds on top of it.

```go
import (
    "github.com/v0lka/sp4rk/agent"
    "github.com/v0lka/fl1nt/llm"
    "github.com/v0lka/fl1nt/tools"
)
```

## Overview

The `Executor` is the heart of the agent. Given a set of tools and a `ContextManager` (which owns the conversation history), it repeatedly:

1. Builds a prompt from the current context.
2. Calls the LLM.
3. Parses the response into a thought and zero or more tool calls.
4. Executes each tool call (subject to human-in-the-loop approval).
5. Records the observation back into the context.
6. Repeats — unless the agent calls the `finish` tool or a limit is hit.

Each iteration is represented as a `Step`. The full sequence of steps is returned in an `ExecutorResult`.

## The Executor

`Executor` runs the ReAct loop. It is **not safe for concurrent use on a single instance** — `Run` must be called one at a time. Orchestrators that need parallelism create a fresh `Executor` per step (see [Subagents](subagents.md)).

```go
type Executor struct {
    // ...configuration fields, set via NewExecutor and the Set* methods
}
```

### NewExecutor

`NewExecutor` constructs an `Executor` with the required dependencies and optional configuration supplied via functional options. Both the event emitter and the HITL handler are **nil-safe** — `nil` is replaced with `NoopEvents` and `NoopHITLHandler` respectively.

```go
func NewExecutor(
    llmRouter LLMCaller,            // the LLM provider/router to call
    toolRegistry ToolExecutor,      // tool execution + source/untrusted metadata
    maxSteps int,                   // hard cap on ReAct iterations
    opts ...Option,                 // optional configuration (see below)
) *Executor
```

Available options:

| Option | Purpose |
|--------|---------|
| `WithTokenCounter(c llm.TokenCounter)` | Token counting for context management. |
| `WithEvents(e Events)` | Lifecycle events (nil → `NoopEvents`). |
| `WithSuppressAssistantEvents(bool)` | Hide `AssistantChunk`/`AssistantDone` (for sub-steps). |
| `WithStreaming(bool)` | Stream LLM text deltas live as `AssistantChunk` events as they arrive (opt-in; off by default). |
| `WithToolResultBudget(b ToolResultBudget)` | Stage 2 token-based truncation. The zero value leaves the budget **disabled** (`HardCapTokens <= 0`) — pass `DefaultToolResultBudget()` explicitly for the SDK defaults (`sp4rk.New` does this for you via `ExecutionConfig.ToolResultBudget`). |
| `WithCircuitBreaker(c CircuitBreakerConfig)` | Loop-protection thresholds. Defaults to `DefaultCircuitBreakerConfig()` when unset. |
| `WithHITL(h HITLHandler)` | Human-in-the-loop hooks (nil → `NoopHITLHandler`). |
| `WithResumeSteps(steps []Step)` | Seeds prior ReAct steps so `Run` resumes from a checkpoint instead of starting fresh. The step counter starts at `len(steps)+1` and the full trajectory (seeded plus new steps) syncs to the `TrajectoryStore`. The resumed steps count against `maxSteps`; the caller must seed the `ContextManager` with the same steps (e.g. via `memory.ContextWindow.SeedSteps`). Nil/empty (or omitted) is the default fresh-start behavior. |
| `WithPauseChecker(func(context.Context) bool)` | Installs a cooperative pause signal checked once per step boundary, after cancellation and before live-message polling — and, since the tool-call watchdog, also polled on the executor's `toolWatchdogInterval` ticker while a tool call is in flight (so a long tool pauses without waiting for the boundary). A true return yields `ErrPaused`, `Finished: false`, and the resumable trajectory. |
| `WithUserMessageSource(func(context.Context) string)` | Polls a host-owned live-message queue once per step boundary. A non-empty return becomes the final user message in the next LLM request; at most one message is drained per boundary. |
| `WithToolCallTimeout(time.Duration)` | Per-tool-call ceiling: a single tool call whose wait exceeds the duration is abandoned and the tool's context is cancelled (a cooperative request — an uninterruptible tool may still finish) and `Run` returns an error wrapping `ErrToolTimeout`, named with the tool. Zero (default) disables it; `DefaultToolCallTimeout` (`5 * time.Minute`) is the recommended non-zero ceiling. `SetToolCallTimeout` mirrors it at runtime; `SetToolCallTimeoutExempt(names...)` replaces the set of interactive/long-running tools exempt from it, whose documented default is returned by `DefaultToolCallTimeoutExemptTools()`: `ask_user`, `declare_plan`, `delegate`, `execute_plan`, `propose_goal`, and the wait tools `wait`, `wait_for_one`, `wait_for_all`. The wait tools are exempt unconditionally — parking the loop on a wall-clock wait is their entire purpose — so a replacement set can only add exemptions and can never hand the waits to the ceiling. |

A minimal construction using the SDK defaults:

```go
exec := agent.NewExecutor(
    llmRouter,
    toolRegistry,
    25,                              // maxSteps
    agent.WithTokenCounter(tokenCounter),
    agent.WithEvents(&myEvents{}),   // Events implementation
    agent.WithToolResultBudget(agent.DefaultToolResultBudget()),
    // CircuitBreaker defaults to DefaultCircuitBreakerConfig() when omitted.
    // HITL defaults to NoopHITLHandler when omitted.
)
exec.SetLogger(slog.Default())
```

### Executor.Run

`Run` is the main execution method. The caller is responsible for setting up the task context (workspace path, task description, etc.) **before** calling `Run`.

```go
func (e *Executor) Run(
    ctx context.Context,
    taskTools []tools.ToolDescriptor,
    cw ContextManager,
) (*ExecutorResult, error)
```

- `ctx` — carries cancellation, workspace path, trajectory store, and other injected dependencies (see [Context helpers](#context-helpers)).
- `taskTools` — the tools available for this run. The `finish` tool is appended automatically if not already present.
- `cw` — the `ContextManager` that owns the prompt history and compaction logic.

Returns an `*ExecutorResult` and an error. A non-nil error normally indicates a fatal failure (LLM error, context cancellation). The recoverable exception is `ErrPaused`: `errors.Is(err, agent.ErrPaused)` is true, the result is non-nil, `Finished` is false, and `Steps` is a resumable checkpoint. A non-nil error can also wrap `agent.ErrToolTimeout` when a single tool call exceeded the per-tool-call ceiling (see [Per-tool-call ceiling](#per-tool-call-ceiling)) — the wait was abandoned and the tool's context was cancelled (a cooperative request, so an uninterruptible tool may still finish), so treat its side effects as possibly applied. A `nil` error with `Finished == false` means the step budget was exhausted or a circuit breaker aborted the loop.

```go
result, err := exec.Run(ctx, taskTools, cm)
if err != nil {
    return err
}
if !result.Finished {
    // budget exhausted or circuit breaker fired
    log.Printf("did not finish: %s", result.Output)
}
fmt.Println(result.Output)
```

### The ReAct loop lifecycle

Each iteration of `Run` proceeds as follows:

1. **Trajectory sync** — if a `TrajectoryStore` is in the context, the current step history is synced so tools (e.g. a reflector) can read it.
2. **Step-limit boundary** — if the step budget is reached, `OnStepLimit` is consulted via the HITL handler to decide whether to grant more steps.
3. **StepStart event and cancellation** — `emitter.StepStart(stepNum)` fires, then context cancellation is checked.
4. **Cooperative pause** — a configured pause checker runs. A true result returns `ErrPaused` with the trajectory collected so far; no live message is drained on that boundary. The checker is also polled *while a tool call is in flight* (on the executor's `toolWatchdogInterval` ticker, see [Per-tool-call ceiling](#per-tool-call-ceiling)), so a long tool reaches its checkpoint without waiting for the boundary.
5. **Live user message** — a configured source is polled. One non-empty message is recorded as a nudge-only step and becomes the final user message in this iteration's LLM request.
6. **LLM call** — the prompt is built from the context manager and sent to the LLM. If the provider reports a context-window-exceeded error, a reactive compaction is triggered and the call is retried. A pending resume interjection is consumed only after a successful response, so it remains present on the retry.
7. **Thought event** — `emitter.Thought(stepNum, content, reasoning)` fires with the model's reasoning and content, but only when at least one of them is non-empty.
8. **Implicit finish check** — if the model returns no tool calls, the executor checks whether this is a legitimate finish or a failure mode (e.g. printed tool-call syntax as text). A nudge may be injected to force an explicit `finish` call.
9. **Truncation detection** — if the stop reason is `max_tokens` and tool calls were present, the call was truncated; a nudge is injected and the truncation counter is checked against the circuit breaker.
10. **Tool execution** — each tool call is executed (after HITL approval). Results are truncated in two stages, cached if applicable, and recorded as observations. `ToolCall` and `ToolResult` events fire per call. If verify-on-edit is enabled, successful `write_file`/`edit_file` calls schedule one verification run at the end of the response group.
11. **StepComplete event** — `emitter.StepComplete(stepNum, duration)` fires.
12. **Compaction** — the context fill is checked and a `ContextFill` event fires on every completed step; if the reported status crosses a threshold, compaction runs and a `ContextCompaction` event fires.

The loop terminates on any of these paths:

- **Explicit `finish` tool call** — `Finished: true`, `Output` = the `answer` argument (subject to the finish guard and the mutation/checklist gates).
- **Host-designated stop tool** — a successful call to a `SetStopTools` tool ends the run with `Finished: true`, the tool's observation as `Output`, and the model's final text as `Summary`.
- **Implicit text-only finish** — no tool calls and the model stopped on its own: `Finished: true`, `Output` = the model's text (see [FinishTool](#finishtool)).
- **Cooperative pause** — the pause checker trips: `Run` returns `ErrPaused` alongside a result with `Finished: false` and the resumable trajectory.
- **Budget exhaustion** — `stepNum` exceeds the step limit and `OnStepLimit` grants no more steps: `Finished: false`, `Output` empty. One exception: when a checklist-gate-intercepted `finish` left a recorded guard-passed answer whose guard and mutation preconditions still hold at the boundary, the deny (or an `OnStepLimit` callback failure) completes the run gracefully instead — `Finished: true`, the recorded answer as `Output`, and the checklist auto-closed (sp4rk ADR-014, "Graceful completion at the budget boundary"; the full contract lives in the executor spec, § Checklist gate).
- **Circuit-breaker / syntax abort** — a breaker threshold is crossed, or the model repeatedly prints tool-call syntax as text: `Finished: false` with a short `Aborted: …` message in `Output`.
- **Fatal error** — LLM failure, cancellation, or a tool-call timeout: `Run` returns a `nil` result and a non-nil error.

## Pause, live steering, and resume interjections

These three mechanisms all deliver control at an LLM step boundary, but they have different ownership and lifetime:

- **Cooperative pause** — configure `WithPauseChecker` at construction or `SetPauseChecker` before `Run`. The checker runs after cancellation and before live-message polling, and is also polled on the executor's `toolWatchdogInterval` ticker while a tool call is in flight (keep it cheap and idempotent). When it returns true, `Run` returns `ErrPaused` and the completed trajectory without consuming a queued message. Resume by seeding both the executor (`WithResumeSteps`) and context manager (`SeedSteps`).
- **Live user messages** — configure `WithUserMessageSource` or `SetUserMessageSource`. The host callback drains at most one message per boundary; a non-empty value is recorded as `Step{UserNudge: msg}` and rendered as the final `{role:user}` message in the immediate LLM request. Delivery emits an `ExecutorDiagnostic` named `live_user_message`.
- **Resume interjection** — the Conductor sets a one-shot `PendingUserInterjection` on a context manager implementing `orchestration.InterjectionAware`. An executor recognizes `InterjectionConsumer` and retires the nudge only after a successful LLM response. If the first call fails with context overflow and triggers reactive compaction, the rebuilt prompt still contains the nudge.

```go
exec := agent.NewExecutor(router, registry, 25,
    agent.WithResumeSteps(checkpoint),
    agent.WithPauseChecker(func(context.Context) bool { return pause.Load() }),
    agent.WithUserMessageSource(func(context.Context) string {
        return liveQueue.PopOne() // "" when empty
    }),
)

cw.SeedSteps(checkpoint)
result, err := exec.Run(ctx, registry.List(), cw)
if errors.Is(err, agent.ErrPaused) {
    checkpoint = result.Steps
}
```

The callbacks must be cheap and safe to invoke from the `Run` goroutine. Queue persistence and undelivered-message handling remain host responsibilities.

## Per-tool-call ceiling

`WithToolCallTimeout` / `SetToolCallTimeout` bound a single tool call. The executor runs the call on a detached, panic-recovering goroutine and abandons the **wait** — cancelling the tool's derived call context (a cooperative request, so an uninterruptible tool may still finish) — when the ceiling fires, returning an error wrapping `agent.ErrToolTimeout` named with the tool (`tool "name": tool call timed out`). Treat the abandoned tool's side effects as having possibly occurred. Zero (the default) disables the ceiling; `agent.DefaultToolCallTimeout` (`5 * time.Minute`) is the recommended ceiling for callers that want the class-wide "no single tool call may block the loop indefinitely" guarantee. Interactive/long-running orchestration tools that block on a human or sub-work by design are exempt by default — `agent.DefaultToolCallTimeoutExemptTools()` returns that built-in set (`ask_user`, `declare_plan`, `delegate`, `execute_plan`, `propose_goal`, plus the wait tools `wait`, `wait_for_one`, `wait_for_all`) — and `SetToolCallTimeoutExempt(names...)` replaces it: a replacement can add a host's own long-running tools, but the wait tools' exemption is unconditional and can never be removed — not even by a cleared set, which bounds every ordinary tool again while the waits stay exempt. Resume a run that returned `ErrToolTimeout` only after reconciling the possibly-applied tool.

## Verify-on-edit

`SetVerifyOnEdit` installs a mechanical post-edit verifier (tests, lint, or build) supplied by trusted user configuration:

```go
func (e *Executor) SetVerifyOnEdit(runner EditVerifyRunner, maxOutputChars int)
```

```go
type EditVerifyRunner func(ctx context.Context) EditVerifyResult

type EditVerifyResult struct {
    Output   string
    ExitCode int
    TimedOut bool
    Timeout  time.Duration
    Err      error
}
```

A successful `write_file` or `edit_file` marks the current LLM response group dirty. The runner executes **once at the end of that group**, even when the response contains several edits. Failed edits, HITL-rejected edits, reads, deletes, directory operations, and shell calls do not schedule verification. Pending verification is flushed before terminal paths that bypass normal group completion, so a finish cannot silently skip it.

The formatted `[verify_on_edit]` note is appended to the final observation and visible both to the model and event consumers. Exit `0` records a pass; a positive exit code asks the model to fix failures; timeout, infrastructure failure (`Err`), or a negative/no exit status records that the edit was **not verified**. Output is trimmed and rune-safely capped; `maxOutputChars <= 0` selects `DefaultVerifyOnEditCap` (4000 characters). A nil runner disables the hook. The command itself must come from user/host configuration, never from model output.

## Step

A `Step` is a single iteration of the ReAct loop.

```go
type Step struct {
    Thought          string
    ReasoningContent string
    ReasoningItems   []llm.ReasoningItem
    Action           llm.ToolCall
    Observation      string
    IsError          bool
    TokensUsed       int
    UserNudge        string
    ResponseGroup    int64
    IsUntrusted      bool
    CacheHash        string
}
```

| Field | Description |
|-------|-------------|
| `Thought` | The model's textual response (the "thought" in ReAct). |
| `ReasoningContent` | Chain-of-thought text from reasoning models. Populated by providers that surface a separate reasoning channel. |
| `ReasoningItems` | Structured reasoning output items from the OpenAI Responses API. Each item carries an ID required to round-trip the reasoning chain across iterations. Empty for non-Responses-API providers. |
| `Action` | The `llm.ToolCall` the model chose to execute (tool name + arguments). |
| `Observation` | The tool result content, recorded back into the context as the next user/tool message. |
| `IsError` | `true` when the tool returned an error result. Used by the mutation gate to avoid counting failed mutating tools as successful mutations. |
| `TokensUsed` | Token usage for this step's LLM call. |
| `UserNudge` | An optional user message injected after the step's normal messages (e.g. step-limit nudges, circuit-breaker warnings). |
| `ResponseGroup` | Links steps that came from a single LLM response containing multiple tool calls. Steps sharing a non-zero value are rendered as one assistant message with multiple tool calls. Zero means a standalone step. |
| `IsUntrusted` | `true` when the observation came from an untrusted external source (web, MCP, filesystem). Such observations are wrapped in `<untrusted-content>` tags before entering the LLM context as a prompt-injection defense. |
| `CacheHash` | Abbreviated (git-style prefix) SHA-256 hash of the full (pre-truncation) tool result, stored in the `ToolResultCache`; unique within the session. Empty for non-cacheable tools whose result is **not** truncated, or when caching is disabled. A non-cacheable tool that *is* truncated is cached on demand (cache-on-truncate) and gets a hash, so the full result stays recoverable via `tool_result_read`. Used to replace old tool results with a cache reference, reducing replay cost. |

## ExecutorResult

The result of `Executor.Run`.

```go
type ExecutorResult struct {
    Output      string
    Steps       []Step
    Finished    bool
    AbortReason string
    Summary     string
}
```

- `Output` — the final answer (from the `finish` tool, or a stop tool's observation), or a short abort message when the run did not finish.
- `Steps` — the full sequence of executed steps.
- `Finished` — `true` if the agent terminated on `finish`, a host-designated stop tool, or an implicit text-only finish; `false` on a cooperative pause, budget exhaustion, a circuit-breaker abort, or when the mutation gate let a `finish` through without a successful mutation.
- `AbortReason` — a short, structured cause when `Finished` is `false` but `Output` holds a meaningful answer rather than an abort message (e.g. the mutation gate rejecting a finish). Empty when `Output` already carries the abort reason, or when the run finished.
- `Summary` — the model's own final text when the run terminated on a host-designated stop tool (see `SetStopTools`) rather than the inline `finish` tool; `Output` alone is then just the tool's short confirmation. Always empty for runs that do not end on a stop tool.

## FillCheck

`FillCheck` represents the result of a context-window fill check.

```go
type FillCheck struct {
    Percent float64
    Status  string // "ok", "compact", "warning", "emergency", "reject"
    Used    int
    Max     int
}
```

| Status | Meaning |
|--------|---------|
| `ok` | Context is comfortably within limits. |
| `compact` | Compaction should run to free space. |
| `warning` | Context is filling up; the executor compacts, same as for `compact`. |
| `emergency` | Context is nearly full; aggressive compaction is required. |
| `reject` | Context is too full to proceed even after compaction. |

`Used` and `Max` are the current and maximum token counts.

## FinishTool

`FinishTool` is the special tool that signals task completion. The executor appends it automatically to every run's tool set (unless a `finish` tool is already registered). When the model calls `finish`, the loop terminates with `Finished: true` and the tool's `answer` argument becomes `ExecutorResult.Output`.

```go
finishTool := agent.NewFinishTool()
registry.Register(finishTool)
```

The finish tool's input schema requires a single `answer` string. Internally, the tool unmarshals the input into an anonymous struct:

```go
var params struct {
    Answer string `json:"answer"`
}
```

**Why it is required:** an LLM that simply stops emitting tool calls has not necessarily completed the task — it may have hit a failure mode (e.g. printing tool-call syntax as text). That failure mode is caught on its own path: when tools are available and the response text contains tool-call syntax, the executor nudges up to three times (`tool_call_syntax_nudge`) and then aborts with `Finished: false` (`tool_call_syntax_abort`).

A genuine text-only response (no tool calls, `end_turn`) **is** accepted as an *implicit finish*: `Run` returns `Finished: true` with `Output` set to the model's text — plus any pending verify-on-edit note appended. The nudge demanding an explicit `finish` call (`executorFinishNudge`, reported as an `ExecutorDiagnostic` named `executor_finish_nudge`) fires **only** when the executor suppresses assistant events (`suppressAssistantEvents`, i.e. a plan step whose output needs structured capture) and **only once** per run; after that retry the text-only response is accepted regardless. A `finish` call that does arrive is still subject to the finish guard and the mutation/checklist gates.

## Checklist gate

When an `update_checklist` tool is present, the checklist gate nudges the model to keep its progress checklist current. It is enabled by default (`SetChecklistGateEnabled`, default `true`) and combines finish-time sub-gates with proactive mid-step nudges.

A **productive call** counts real work: any tool call except the empty-Action nudges, `finish`, and `update_checklist` itself (a bookkeeping call). The productive-call count drives the trivial-step test and the staleness counter, so updating the checklist never inflates either.

Finish-time sub-gates (each one nudge attempt before finish is accepted):

- **Missing-checklist** — a non-trivial step (more than `checklistTrivialThreshold`, 2, productive calls) that never called `update_checklist` successfully → a nudge is injected and the call retried.
- **Unchecked-items** — the last successful checklist still has unchecked items → a nudge is injected and the call retried.

Both sub-gates stand down when a retry no longer fits the budget: they fire only while `stepNum` is below `effectiveMaxSteps` (or steps are unlimited), so finishing on the step the current budget ends on is accepted directly. An accepted finish auto-closes the remaining unchecked items through the `update_checklist` host seam, and a budget deny at the step-limit boundary completes the run gracefully with the recorded answer of an intercepted finish — re-validated against the finish guard and the mutation gate at the boundary (sp4rk ADR-014, "Graceful completion at the budget boundary"; the full contract is the executor spec's § Checklist gate).

Proactive mid-step nudges (run after tool execution, before compaction):

- **Staleness nudge** — once a checklist exists, if the model makes `checklistStalenessThreshold` (3) or more productive calls since its last successful `update_checklist`, a nudge prompts an immediate incremental update. The counter resets after each update and the nudge is capped at `checklistStaleNudgeCap` (2) per step. Fired as an `ExecutorDiagnostic` with event `checklist_stale_nudge`.
- **Batching detection** — after each successful `update_checklist`, the new checklist is diffed against the previous one. Checking more than one previously-unchecked item at once appends a correction to that call's observation; checking exactly one earns brief positive reinforcement. The first (initialization) update is exempt. Batches fire an `ExecutorDiagnostic` with event `checklist_batched_update`.

These nudges steer the model toward updating the checklist incrementally — one item at a time, right after completing each sub-task — so progress stays visible throughout the step.

## Circuit breakers

`CircuitBreakerConfig` holds thresholds that protect the executor from unproductive infinite loops. When a threshold is crossed, the executor injects a nudge (a corrective system message) and, if the behavior persists, aborts the loop with `Finished: false`.

```go
type CircuitBreakerConfig struct {
    RepeatNudgeThreshold     int
    RepeatAbortThreshold     int
    TruncationAbortThreshold int
    ParseErrorAbortThreshold int

    ValidationErrorAbortThreshold int

    ContractRejectAbortThreshold int

    FruitlessNudgeThreshold int
    FruitlessAbortThreshold int
    FruitlessMaxResultLen   int

    SameToolRepeatNudgeThreshold int
    SameToolRepeatAbortThreshold int
    SameToolResultSizeDelta      int
}
```

| Field | Description |
|-------|-------------|
| `RepeatNudgeThreshold` | Consecutive identical tool calls (same name + same arguments) before a nudge is injected. |
| `RepeatAbortThreshold` | Consecutive identical tool calls before the loop aborts. |
| `TruncationAbortThreshold` | Consecutive `max_tokens`-truncated responses containing tool calls before abort. |
| `ParseErrorAbortThreshold` | Consecutive parse errors on the same tool before abort. |
| `ValidationErrorAbortThreshold` | Consecutive schema-validation rejections (registry pre-dispatch or batch pre-flight) before abort. Not keyed per tool — the measured failure ("cannot produce schema-valid input") is tool-agnostic. |
| `ContractRejectAbortThreshold` | Consecutive builtin-level `invalid_call` rejections on the same tool that are neither parse errors, schema-validation rejections, nor tool-not-found lookups before abort — a builtin's own argument contract rejecting well-formed JSON (e.g. `update_checklist`'s format validation, `edit_file`'s old_string mismatch). Keyed per tool like parse errors. |
| `FruitlessNudgeThreshold` | Consecutive minimal-result calls before a nudge. |
| `FruitlessAbortThreshold` | Consecutive minimal-result calls before abort. |
| `FruitlessMaxResultLen` | Result length at or below which a call is considered "fruitless". |
| `SameToolRepeatNudgeThreshold` | Same tool called with varied args but similar results, before a nudge. |
| `SameToolRepeatAbortThreshold` | Same-tool varied-args repetition before abort. |
| `SameToolResultSizeDelta` | Maximum result-length difference to consider results "similar". |

Use the SDK defaults unless you have a specific reason to tune:

```go
cfg := agent.DefaultCircuitBreakerConfig()
// RepeatNudgeThreshold: 3, RepeatAbortThreshold: 5, TruncationAbortThreshold: 3,
// ParseErrorAbortThreshold: 3, ValidationErrorAbortThreshold: 3,
// ContractRejectAbortThreshold: 3,
// FruitlessNudgeThreshold: 5, FruitlessAbortThreshold: 8,
// FruitlessMaxResultLen: 48, SameToolRepeatNudgeThreshold: 8,
// SameToolRepeatAbortThreshold: 12, SameToolResultSizeDelta: 128
```

## Tool result budget and truncation

Tool outputs are truncated in **two stages** to keep the context window manageable.

### Stage 1 — per-tool line/byte truncation

`ToolTruncationConfig` applies line- and byte-based limits *before* token-based budgeting. Byte truncation is UTF-8 safe (it walks back to the last valid codepoint boundary).

```go
type ToolTruncationConfig struct {
    MaxLines int // 0 = no line-based truncation
    MaxBytes int // 0 = no byte-based truncation
}
```

Configure per-tool defaults via `SetPerToolTruncation`. The SDK ships sensible defaults:

```go
// agent.DefaultToolTruncationConfig — a function returning a fresh map copy.
func DefaultToolTruncationConfig() map[string]ToolTruncationConfig {
    return map[string]ToolTruncationConfig{
        "read_file":      {MaxLines: 50000},
        "ripgrep":        {MaxLines: 5000},
        "glob":           {MaxLines: 5000},
        "list_directory": {MaxLines: 5000},
        "web_fetch":      {MaxBytes: 2097152}, // 2 MiB
        "bash_exec":      {MaxLines: 10000},
    }
}
```

### Stage 2 — token-based budget

`ToolResultBudget` caps how much of the context a single tool result may occupy.

```go
type ToolResultBudget struct {
    HardCapTokens   int     // absolute token cap per tool result
    MaxFillFraction float64 // max fraction of the context window a result may fill
}
```

```go
budget := agent.DefaultToolResultBudget()
// HardCapTokens: 30000, MaxFillFraction: 0.4
```

When a result exceeds the budget, it is truncated and a fragmentation nudge is appended telling the model how to retrieve the full output in fragments (see [Tool result cache](#tool-result-cache)).

## Tool result cache

`ToolResultCache` stores raw (pre-truncation) tool outputs indexed by `SHA256(toolName + "\x00" + content)`. When a result is truncated, the cache holds the full content and the executor appends a nudge instructing the model to retrieve fragments via a `tool_result_read` tool using the cache hash.

```go
cache := agent.NewToolResultCache(5 * time.Minute) // TTL for MCP-sourced entries
exec.SetToolCache(cache)
```

Key behaviors:

- **Hashing** — `ComputeToolResultHash(toolName, content)` returns the full hex SHA-256 built from the same formula `Store` uses internally; note that `Store` returns the **abbreviated** short hash (a session-unique prefix), not this full value. File-backed entries hash from metadata instead of content (`ComputeFileBackedHash`). Identical content from different tools gets different hashes.
- **Deduplication** — repeated identical calls produce the same hash; no duplicate entries.
- **File coherence** — for file-based tools (`read_file`, `write_file`, `edit_file`), the cache records the file path, mtime, and size. The check is `CheckCoherence(hash string) (valid bool, reason string)` — note the **two** return values: alongside `valid` you get a human-readable `reason`. It returns `false` in four cases: the hash resolves to no entry (`"cache entry not found"`), an MCP entry's TTL has elapsed (`"cache entry expired"`), the recorded file can no longer be stat'ed (`"file '<path>' no longer accessible: <err>"`), or the file's mtime or size differs from what was cached (`"file '<path>' has been modified since the result was cached"`). An entry with no recorded file path needs no coherence check and always returns `true, ""`.
- **MCP TTL** — MCP-sourced entries expire after the configured TTL. Non-MCP entries never expire. Expired entries are swept periodically.
- **Non-cacheable tools** — `defaultNonCacheableTools` excludes exactly ten SDK-provided meta-tools from **eager** caching, in declaration order: `tool_result_read`, `finish`, `read_step_output`, `list_step_outputs`, `read_final_result`, `read_attachment`, `store_fact`, `search_facts`, `update_checklist`, and `batch` (spelled `tools.ToolBatch`). A non-cacheable result that *is* truncated is still cached on demand — see [`Step.CacheHash`](#step). Add your own meta-tools via `AddNonCacheableTools`.

```go
// Exclude an application-layer meta-tool from caching.
exec.AddNonCacheableTools("delegate", "reflect")
```

## ContextManager interface

`ContextManager` is the interface the executor needs for context-window management. It owns the prompt history and the compaction strategy.

```go
type ContextManager interface {
    BuildPrompt() []llm.Message
    AddStep(step Step)
    Compact(ctx context.Context) *CompactionResult
    SetStrategy(strategy CompactionStrategy)
    CheckFill() FillCheck
    CorrectTokenCount(apiInputTokens int)
    FillPercent() float64
    AvailableTokens() int
    OutputLimit() int
    VulnerableOutputs() []VulnerableOutput
}
```

| Method | Description |
|--------|-------------|
| `BuildPrompt()` | Returns the current message history for the next LLM call. |
| `AddStep(step)` | Records a completed step (thought + action + observation) into the history. |
| `Compact(ctx)` | Runs the compaction strategy, returning before/after fill percentages. |
| `SetStrategy(strategy)` | Sets the `CompactionStrategy` used by `Compact`. |
| `CheckFill()` | Returns a `FillCheck` describing the current fill state. |
| `CorrectTokenCount(apiInputTokens)` | Reconciles the local token estimate with the actual count reported by the provider. |
| `FillPercent()` | Returns the current context fill as a percentage. |
| `AvailableTokens()` | Returns the number of tokens still available. |
| `OutputLimit()` | Returns the maximum output tokens the model may produce. |
| `VulnerableOutputs()` | Returns tool outputs that will be pruned on the next pruning cycle. |

### CompactionStrategy

`CompactionStrategy` defines an algorithm for compressing step history into a smaller set of messages when the context fills up.

```go
type CompactionStrategy interface {
    Compact(ctx context.Context, steps []Step, budgetTokens int) []llm.Message
}
```

A compaction produces a `CompactionResult` with before/after fill percentages:

```go
type CompactionResult struct {
    BeforePercent float64
    AfterPercent  float64
}
```

### VulnerableOutput

`VulnerableOutput` describes a tool output that will be pruned on the next pruning cycle. The pre-compaction nudge lists these so the model can preserve key findings (e.g. via a fact-store tool) before they are lost.

```go
type VulnerableOutput struct {
    ToolName  string
    InputHint string // human-readable summary of tool input (file path, pattern, etc.)
}
```

## LLMCaller and ToolExecutor interfaces

The executor depends on two narrow interfaces so it is decoupled from any specific LLM provider or tool registry.

```go
type LLMCaller interface {
    Call(ctx context.Context, req llm.ChatRequest) (resp *llm.ChatResponse, err error)
}

type ToolExecutor interface {
    Execute(ctx context.Context, name string, input json.RawMessage) (result tools.ToolResult, err error)
    GetToolSource(name string) string
    IsToolUntrusted(name string) bool
    CacheStrategy(ctx context.Context, name string, input json.RawMessage) tools.CacheMode
}
```

- `LLMCaller.Call` — sends a chat request and returns the response. The executor handles context-exceeded errors by triggering reactive compaction and retrying.
- `ToolExecutor.Execute` — runs a tool by name with raw JSON input.
- `GetToolSource` — returns the source of a tool (e.g. `"core"`, the MCP server name like `"filesystem"`); empty string if not found. Used to detect MCP tools for cache TTL handling.
- `IsToolUntrusted` — reports whether a tool's output is from an untrusted external source (MCP tools and tools flagged `IsUntrusted()`). Drives the `<untrusted-content>` wrapping of observations.
- `CacheStrategy` — reports the cache mode the executor should use for a tool's result: `tools.CacheModeDefault` keeps the existing heuristic (`read_file` is file-backed), while `tools.CacheModeContentBacked` caches the result in memory. A read tool opts into the latter by implementing `tools.ContentBackedReader`; this is a required method on the interface (return `CacheModeDefault` to preserve prior behavior).

## TrajectoryStore

`TrajectoryStore` is a mutable holder for the executor's current trajectory. The executor syncs its step history to the store at each loop iteration so tools (e.g. a reflector) can access the trajectory via context.

```go
type TrajectoryStore interface {
    Sync(steps []Step)
    Steps() []Step
}
```

Inject and retrieve a store through the context:

```go
ctx = agent.WithTrajectoryStore(ctx, &myTrajectoryStore{})
// ... inside a tool:
if ts := agent.TrajectoryStoreFromContext(ctx); ts != nil {
    steps := ts.Steps()
}
```

A minimal thread-safe implementation:

```go
type trajStore struct {
    mu    sync.Mutex
    steps []agent.Step
}

func (s *trajStore) Sync(steps []agent.Step) { s.mu.Lock(); s.steps = steps; s.mu.Unlock() }
func (s *trajStore) Steps() []agent.Step     { s.mu.Lock(); defer s.mu.Unlock(); return s.steps }
```

## Executor configuration methods

These setters configure optional behavior. Call them **before** `Run`.

| Method | Description |
|--------|-------------|
| `SetLogger(l *slog.Logger)` | Sets the structured logger. Defaults to a discard handler. |
| `SetReasoningEffort(effort string)` | Sets the reasoning effort passed to LLM calls (empty = no reasoning control). |
| `SetStreaming(stream bool)` | Stream LLM text deltas live as `AssistantChunk` events as they arrive — the runtime twin of [`WithStreaming(bool)`](#newexecutor) (opt-in; off by default). |
| `SetToolCache(cache *ToolResultCache)` | Sets the shared tool-result cache. All tool results are stored before truncation. |
| `SetPerToolTruncation(cfg map[string]ToolTruncationConfig)` | Sets per-tool Stage 1 truncation defaults. The provided map is deep-copied, so the caller may mutate it after the call. |
| `SetPreWarningPercent(percent int)` | Sets the context-fill percentage that triggers the pre-compaction `store_fact` warning nudge (0 = disabled). |
| `SetFinishGuard(fn func(ctx) error)` | Sets a callback invoked before finish is accepted. A non-nil error rejects finish with a nudge. Used to prevent abandoning pending async work. |
| `SetStopTools(names ...string)` | Registers ordinary tools as **turn terminators**: a successful call to a listed tool ends the run (`Finished=true`, the call's observation as the output) instead of continuing to the next step. A failed call never terminates the run. The terminator fires inside `batch` sub-calls too. It honours `SetFinishGuard` (a rejecting guard nudges and retries instead of terminating), and it records the model's final assistant text in `ExecutorResult.Summary` (a stop tool has no `answer` argument, so `Output` alone is just the tool's confirmation). Passing no names clears the set. |
| `AddNonCacheableTools(names ...string)` | Adds tool names to the non-cacheable set (extends SDK defaults). |
| `SetMutationRequired(required bool)` | When `true`, a `finish` with no successful mutating tool call is gated. Like the checklist gate this is a **soft** two-stage gate, not a permanent rejection: the first attempt injects a nudge (`executorMutationNudge`, diagnostic `mutation_gate_nudge`) and retries; on the second attempt the finish **is** accepted, but reported as `Finished: false` with `AbortReason` set to `"finish rejected: required mutation was not performed"` (diagnostic `mutation_gate_rejected`) so the orchestrator reflects/replans instead of recording success. |
| `SetChecklistGateEnabled(enabled bool)` | Enables/disables the checklist gate (default: enabled). |
| `SetPlanContext(stepID string, index, total int)` | Sets plan-step metadata for structured logging. |
| `SetHITLHandler(h HITLHandler)` | Sets the human-in-the-loop handler (nil-safe). |

### Finish guard example

The finish guard lets a caller block premature completion — for instance, to prevent an agent from finishing while async sub-tasks are still running:

```go
exec.SetFinishGuard(func(ctx context.Context) error {
    if pendingSubTasks() {
        return errors.New("async sub-tasks are still running; wait for them before finishing")
    }
    return nil
})
```

If the guard returns an error, finish is rejected and a nudge containing the error message is injected. Unlike the checklist gate, this is **not** a soft gate: the guard is consulted again on every subsequent `finish` attempt, so it keeps rejecting for as long as it returns an error.

## Context helpers

The executor reads several optional values from the context. These are injected by the caller or by the orchestration layer before `Run`.

| Helper | Purpose |
|--------|---------|
| `WithStepID(ctx, id)` / `StepIDFromContext(ctx)` | Attaches the current plan-step ID. |
| `WithTrajectoryStore(ctx, store)` / `TrajectoryStoreFromContext(ctx)` | Injects a trajectory store. |
| `WithToolResultCache(ctx, cache)` / `ToolResultCacheFromContext(ctx)` | Makes the cache available to the `tool_result_read` tool. |
| `WithPerToolTruncation(ctx, cfg)` / `PerToolTruncationFromContext(ctx)` | Shares truncation config with `tool_result_read` for `num_lines` enforcement. |
| `WithStepTodoUpdateFunc(ctx, fn)` / `StepTodoUpdateFuncFromContext(ctx)` | Callback for checklist/to-do updates. |
| `WithChecklistGuard(ctx, fn)` / `ChecklistGuardFromContext(ctx)` | Injects a `ChecklistGuardFunc(stepID string) string` consulted by the `update_checklist` tool after parsing succeeds and before the update callback runs. A non-empty return rejects the call with that message as an error result; an empty return allows it. Enforces invariants such as "no standalone checklist once a plan is declared" (`stepID` is empty for a plan-less checklist). |
| `WithDumpWriter(ctx, w)` / `DumpWriterFromContext(ctx)` | Injects an `io.Writer` for LLM request/response dumps. |

Additional stores for inter-step communication and user-provided context live in the `agent` package: `StepOutputStore`, `FactStore`, `AttachmentStore`, and `FinalResultStore`, each with a `With*`/`*FromContext` pair. `AttachmentStore` is read-only access to user-attached files (converted to markdown). See [Subagents](subagents.md) for how these are wired during parallel plan execution.

## LLM debugging callers

The executor talks to the model through the [`LLMCaller`](#llmcaller-and-toolexecutor-interfaces) interface, which makes it trivially wrappable. The `agent` package ships two debugging decorators you can stack onto the caller the executor receives — no changes to the executor itself:

```go
import "github.com/v0lka/sp4rk/agent"
```

### NewDumpCaller — full JSONL request/response dumps

```go
func NewDumpCaller(inner agent.LLMCaller, w io.Writer, logger *slog.Logger) agent.LLMCaller
```

Wraps `inner` so that every `Call` writes the **full, untruncated** `ChatRequest` and `ChatResponse` as JSONL records to `w`. Each record carries a UTC timestamp, a `direction` (`request`/`response`), the payload, and (for responses) an `error` field. Pass `nil` for `w` to no-op — `NewDumpCaller` returns `inner` unchanged, unwrapped. A `nil` `logger` is **not** a no-op: it is replaced with `slog.New(slog.DiscardHandler)` and JSONL dumping still happens; only the decorator's own diagnostic log lines are silenced. This decorator is independent of `WithDumpWriter` above: that helper only injects an `io.Writer` into the context, and the SDK executor itself never reads it back — `DumpWriterFromContext` is a seam for *your* call sites (cross-cutting calls that don't pass through the per-step caller pipeline). `NewDumpCaller` is what actually writes dumps, attaching the writer to the caller directly, with no context plumbing (e.g. when wiring an executor that runs many steps into one shared file).

### NewLoggingLLMCaller — structured token-usage logs

```go
func NewLoggingLLMCaller(inner agent.LLMCaller, provider string, logger *slog.Logger) agent.LLMCaller
```

Logs, at **DEBUG** level, the outgoing request (provider, model, message/tool counts) and the response token usage (input/output/total tokens, stop reason, tool-call count). A **failed** call is the exception: it is logged at **WARN** level (`"llm: call failed"`, with `provider` and `error`) so it stays visible at the default INFO level instead of being dropped with the DEBUG-only diagnostics. `provider` is a logical label (e.g. `"anthropic"`) used only for log attribution; a `nil` logger returns `inner` unchanged. Because the success-path logging is DEBUG-level, it is toggled purely by the logger's level — no code changes needed to enable it in production.

### Stacking and combining

Both decorators are transparent — they implement `LLMCaller` and forward the response/error untouched — so they compose freely and can be stacked with `llm.NewTrackingCaller` (for [usage tracking](https://github.com/v0lka/fl1nt/blob/main/docs/llm-providers.md#usage-tracking)):

```go
caller := agent.NewLoggingLLMCaller(
    agent.NewDumpCaller(rawCaller, dumpFile, logger),
    "anthropic",
    logger,
)
exec := agent.NewExecutor(caller, toolRegistry, 25)
```

For per-step dumps (one `step_<id>.jsonl` file per plan step), `orchestration` ships a [`StepDumpTracker`](orchestration.md) as a **host-side** building block: it opens, de-duplicates, and closes one writer per step ID. The `Conductor` does not open or consume those dumps — its `Cleanup` is a no-op, since per-step dump cleanup is owned by the session layer. Wiring is yours: open a writer per step and hand it to `NewDumpCaller`, typically from the planner's `CallerForStep` hook (or inject it with `WithDumpWriter` for call sites that read it back themselves).

## Putting it together

A complete standalone executor run:

```go
exec := agent.NewExecutor(
    llmRouter,
    toolRegistry,
    25,
    agent.WithTokenCounter(tokenCounter),
    agent.WithEvents(&myEvents{}),
    agent.WithToolResultBudget(agent.DefaultToolResultBudget()),
)
exec.SetLogger(logger)
exec.SetToolCache(agent.NewToolResultCache(5 * time.Minute))
exec.SetPerToolTruncation(agent.DefaultToolTruncationConfig())
exec.SetPreWarningPercent(80)

ctx := tools.WithWorkspacePath(context.Background(), workspaceDir)
ctx = agent.WithTrajectoryStore(ctx, &trajStore{})

result, err := exec.Run(ctx, taskTools, cm)
if err != nil {
    log.Fatalf("execution failed: %v", err)
}
fmt.Printf("finished=%v, steps=%d\n", result.Finished, len(result.Steps))
```
