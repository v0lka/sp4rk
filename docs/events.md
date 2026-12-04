# Events

> **Moved to fl1nt.** The `Events` interface, the `NoopEvents` embedding pattern, streaming hooks, context-window monitoring and diagnostics are documented in the fl1nt documentation set: [fl1nt/docs/events.md](https://github.com/v0lka/fl1nt/blob/main/docs/events.md). The contract itself lives in `fl1nt/agent`, and `sp4rk/agent` re-exports it.

What stays here is the orchestration-level extension of that contract.

## orchestration.Events

The orchestration layer (planner → DAG → conductor → reflector) extends `Events` with additional hooks for plan-level lifecycle events. `orchestration.Events` embeds `agent.Events`, so any implementation must satisfy both interfaces.

```go
type Events interface {
    agent.Events
    OnPlanGenerated(stepCount int, steps []PlanStepEvent)
    OnStepStarted(stepID, description, summary string)
    OnStepCompleted(stepID string, success bool, duration time.Duration, errMsg string)
    OnReflected(reflection *Reflection, attempt, maxAttempts int)
    OnRetry(attempt, maxAttempts int)
    OnStepRetry(stepID string, attempt, maxAttempts int)
    OnService(content string)
    OnServiceMeta(content string, meta map[string]any)
    OnReplanFailed(err error)
    OnStepTodoUpdate(stepID string, items []agent.TodoItem)
}
```

| Method | Description |
|--------|-------------|
| `OnPlanGenerated(stepCount, steps)` | Fired when the planner produces a new DAG. `steps` is a slice of `PlanStepEvent` describing each step. |
| `OnStepStarted(stepID, description, summary)` | Fired when a plan step begins execution. |
| `OnStepCompleted(stepID, success, duration, errMsg)` | Fired when a plan step finishes. `errMsg` is non-empty on failure. |
| `OnReflected(reflection, attempt, maxAttempts)` | Fired after the reflector analyzes a failure and produces corrective insights. |
| `OnRetry(attempt, maxAttempts)` | Fired when the conductor retries a failed step. |
| `OnStepRetry(stepID, attempt, maxAttempts)` | Fired for a per-step retry, identifying which step is being retried. |
| `OnService(content)` | Fired for service messages (non-tool, non-assistant output shown to the user). |
| `OnServiceMeta(content, meta)` | Fired for service messages with structured metadata. |
| `OnReplanFailed(err)` | Fired when replanning after a failure itself fails. |
| `OnStepTodoUpdate(stepID, items)` | Fired when a step's checklist/to-do list is updated. |

### Implementing orchestration.Events

Because `orchestration.Events` embeds `agent.Events`, the embed-and-override pattern works here too — and the SDK already provides the no-op base: `orchestration.NoopEvents` embeds `agent.NoopEvents` and no-ops every orchestration-specific hook. Embed it and override what you need:

```go
type consoleEvents struct {
    orchestration.NoopEvents
}

func (e *consoleEvents) OnPlanGenerated(n int, steps []orchestration.PlanStepEvent) {
    fmt.Printf("\n📋 Plan: %d steps\n", n)
    for _, s := range steps {
        fmt.Printf("   • %s: %s\n", s.ID, s.Summary)
    }
}

func (e *consoleEvents) OnStepStarted(id, desc, summary string) {
    fmt.Printf("\n▶ %s: %s\n", id, summary)
}

func (e *consoleEvents) OnStepCompleted(id string, ok bool, d time.Duration, errMsg string) {
    if ok {
        fmt.Printf("  ✅ %s done (%v)\n", id, d)
    } else {
        fmt.Printf("  ❌ %s failed (%v): %s\n", id, d, errMsg)
    }
}

func (e *consoleEvents) OnReflected(r *orchestration.Reflection, attempt, maxAttempts int) {
    fmt.Printf("  🔍 reflection (attempt %d/%d): %s → %s\n",
        attempt, maxAttempts, r.Summary, r.SuggestedAction)
}
```

> `orchestration.NoopEvents` covers every `agent.Events` method (through its embedded `agent.NoopEvents`) plus every orchestration-specific method (`OnPlanGenerated`, `OnStepStarted`, etc.), so your type satisfies `orchestration.Events` with only the overrides you write.

## Optional interfaces: StepScopable and RetryScopable

Some event sinks want to scope events to a specific plan step or retry attempt. The `orchestration` package declares two optional interfaces for this; a host orchestrator can check for them and, if present, use them to produce scoped event emitters (the SDK does not itself type-assert `Events` against them).

```go
// StepScopable lets an Events implementation support scoping to a plan step.
type StepScopable interface {
    WithStepID(id string) Events
}

// RetryScopable lets an Events implementation tag events with a retry attempt.
type RetryScopable interface {
    WithRetryAttempt(attempt int) Events
}
```

- `WithStepID(id)` returns a new `Events` instance whose emissions are tagged with the given step ID. This is useful when a single sink handles multiple concurrent steps and needs to route events back to the right step.
- `WithRetryAttempt(attempt)` returns a new `Events` instance whose emissions are tagged with a retry attempt number, so retries can be distinguished from the original attempt.

These are **optional** — implementations that do not need scoping simply omit them. A host that performs the check falls back to the un-scoped emitter when the interfaces are not implemented.
