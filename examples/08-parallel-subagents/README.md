# Example 08 — Parallel Subagents

The SDK exposes a low-level **parallel-execution primitive** that no other
example touches: `RunSubAgent` / `RunSubAgentsParallel` from the engine's
`sp4rk/agent` package — imported as `sp4rkagent` in the code below, because the
shared agent vocabulary (`Events`, `SubAgentResult`, `TrajectoryStore`) comes
straight from `fl1nt/agent`. (The
`Conductor` and `fw.TaskF` execute plan steps **sequentially** — the
`PlanStep.Parallelizable` flag is defined but never consumed by the engine.)

This example demonstrates that primitive directly: two genuinely independent
file-generation tasks run **concurrently**, each in its own goroutine.

This example ships in **two variants**:

| Variant     | File            | Command                 | Notes                                            |
|-------------|-----------------|-------------------------|--------------------------------------------------|
| **Fluent**  | `main_fluent.go`| `go run -tags fluent .` | Fluent assembly (`NewF`) + classic `RunSubAgentsParallel` escape |
| **Classic** | `main.go`       | `go run .`              | Low-level: `RunSubAgent` per goroutine, each result stored at its task index, printed in input order |

See [`docs/subagents.md`](../../docs/subagents.md).

## What you will learn

- Why an `Executor` cannot be shared across goroutines (and why each subagent needs its own)
- How to build a per-subagent `Executor` + `ContextManager` via `fw.ContextFactory()`
- `RunSubAgent` (engine `agent` package — one subagent, returns a result **channel**) vs. `RunSubAgentsParallel` (many, blocks, input-order results)
- The `SubAgentResult` contract (`StepID`, `Output`, `Error`, `Steps`, `Summary`)

## The model

```
shared: Framework (Router, ToolRegistry, ContextManagerFactory)
        │
        ├── goroutine A: fresh Executor + fresh CM → RunSubAgent("go-app", …) → chA
        └── goroutine B: fresh Executor + fresh CM → RunSubAgent("py-app", …) → chB
                                                                  │
                          read <-chA / <-chB, gather results ─────┘
```

Each `RunSubAgent` call:

1. emits `SubAgentLaunch(stepID, taskDesc, model)` — `model` is the display-only
   model identity the host passed to `RunSubAgent`, or `""` for the host default;
   it never pins the model (see [`docs/subagents.md`](../../docs/subagents.md)),
2. injects the task description + step ID into the context,
3. runs `executor.Run` in the goroutine,
4. emits `SubAgentComplete(stepID, success, duration, errMsg)` — or, **instead**,
   `SubAgentPaused(stepID, duration)` when the run hit a cooperative pause
   (`agent.ErrPaused`), a recoverable checkpoint rather than a failure,
5. sends one `SubAgentResult` on a buffered (cap 1) channel and closes it.

The result channel is **always closed** (via `defer`), so receivers never block
forever — even after context cancellation.

### Manual vs. parallel collection

- **`RunSubAgent`** (classic variant) returns one channel per subagent. A
  `select`-based reader over those channels *would* let you observe results in
  **completion order** — but this example instead stores each result at its own
  pre-allocated task index (`results[i] = <-ch`, one writer per index) and then
  ranges over the slice, so the order it prints is **input order**, identical to
  `RunSubAgentsParallel`.
- **`RunSubAgentsParallel`** (fluent variant) collects all results and returns
  them in **input order**: a slow agent blocks later results from being returned.

## Run it

```bash
export ANTHROPIC_API_KEY="sk-ant-..."
cd examples/08-parallel-subagents
go run -tags fluent .   # or: go run .
```

Each subagent builds a self-contained mini-project in its own subdirectory
(`go-app/`, `py-app/`), reads the file back to verify, and calls `finish`.
Running the two concurrently roughly halves the wall-clock vs. doing them
sequentially — the example prints the elapsed time so the win is visible.

## Trajectory capture

To inspect *what* a subagent did, attach a `TrajectoryStore` to its context
before launching — the executor syncs its step history to it each iteration:

```go
store := &myTrajectoryStore{}                 // implements agent.TrajectoryStore
stepCtx := agent.WithTrajectoryStore(ctx, store)
ch := sp4rkagent.RunSubAgent(stepCtx, …)
// after <-ch: store.Steps() holds the full ReAct trajectory
```

The `Reflector` does **not** read this store: `Reflector.Reflect(ctx, trajectory, plan, prevReflections)` takes the trajectory as an explicit parameter (see example 06). The store exists so that *tools* running inside the loop — a host-supplied `reflect` tool, for instance — can read the current trajectory from context.
