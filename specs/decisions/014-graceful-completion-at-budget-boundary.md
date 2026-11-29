# ADR-014: Graceful completion at the step-limit budget boundary

## Status

Accepted

## Context

The checklist finish-time sub-gates (missing-checklist, unchecked-items — "Enf-1"/"Enf-2") work by injecting a `[System]` nudge and rejecting the `finish` call, so the model spends one more step producing the checklist the gate demands. A related change (budget-edge stand-down + auto-close at accepted finish) already prevents the gates from demanding a retry on the last budgeted step. But a gap remains above the edge: when the gates fire **below** the budget edge, the follow-up work can burn every remaining step without the model ever re-finishing, and the loop lands on the step-limit boundary (`stepNum == effectiveMaxSteps+1`). If the host answers `Deny` — or the `OnStepLimit` callback fails, which the boundary treats as deny — the run ends `Finished: false` with an **empty output**, even though the model had already produced a complete, guard-approved answer that only checklist hygiene rejected. The host then surfaces a partial, empty result for work that was substantively done, and the auto-close never runs, so the persisted checklist stays dirty forever.

Two constraints shape the fix. First, the intercepted answer is not a bypass: the finish guard runs before both sub-gates in `handleFinishCall`, so an intercepted finish has already passed every completion precondition (e.g. no pending async delegations). Second, the answer must not outlive its validity: a later finish attempt whose guard is rejected (or which a mutation gate rejects) changes the completion picture, and a stale "I'm done" declaration must never resurrect at the boundary past a precondition the engine has since re-enforced. The circuit-breaker abort sites that also call `OnStepLimit` (truncation, parse errors, validation, fruitless loops, repeat loops) are a different situation entirely — there the model output is pathological and the denial means "stop", not "wrap up".

## Decision

Two decisions, recorded here as D4 and D5 (roadmap numbering).

**D4 — Record the guard-passed answer at the checklist-gate intercept.** When either checklist sub-gate intercepts a `finish`, `handleFinishCall` stores the parsed answer in `runState.pendingFinishAnswer`. The record exists only on paths where the finish guard already approved the completion. A subsequent finish-guard rejection **clears** the record, so a re-finish attempt can never salvage past a precondition the guard just enforced — and because the nudged follow-up work can itself change the guard's verdict (launching async delegations after the intercept), `gracefulCompletionAtBoundary` re-runs the guard at salvage time and refuses — clearing the record — on a rejection, so background work is never abandoned under a success status. The mutation gate is likewise re-checked at salvage time rather than at record time: the gate's one-shot nudge stops intercepting after its first attempt, so a later sub-gate record CAN sit ahead of a still-unmet mutation precondition — the salvage therefore refuses while `mutationRequired` is set and no successful mutating tool has executed, because the acceptance path would reject the very same finish as `Finished: false` with an abort reason (the historical partial stands and the replan keeps its truthful failure). Once a mutation has executed, `hasMutatingToolExecuted` stays true for the rest of the run and the check is inert. Each sub-gate fires at most once per run, so at most two answers are ever recorded and the last write wins.

**D5 — Salvage at the boundary deny/error only, never at a breaker.** In `handleStepLimitBoundary`, both run-ending outcomes — `StepLimitDeny` and an `OnStepLimit` callback error — check the pending answer first: a non-empty record whose guard and mutation preconditions still hold at salvage time ends the run via `gracefulCompletionAtBoundary` (`Finished: true`, the answer as the output with any pending verify-on-edit note flushed into it — the same `flushPendingVerifyOnEdit` seam the implicit-finish arms use, since a terminal return must not drop a pending verification — plus the same `autocompleteChecklistAtFinish` helper the acceptance path uses, and an `ExecutorDiagnostic` with event `graceful_completion_at_boundary`), returning `actionReturn` so `Run` yields the finished result. An empty record — or one refused by the salvage-time guard or mutation re-check — leaves both paths byte-identical to their previous behavior: deny breaks the loop into the historical `Finished: false`/empty-output resumable result, and the error branch installs the same partial result it always did. The circuit-breaker `OnStepLimit` call sites are untouched and never consult the pending answer.

## Consequences

Positive:

- A budget that dies one step after a hygiene intercept now yields the model's real answer instead of an empty partial — the host (e.g. the c0wrk Conductor) reports success, and the checklist closes so no stale open items survive the terminal state.
- The salvage reuses the accepted-finish auto-close verbatim (`StepTodoUpdateFunc` seam, full-list rebuild, no partial closes), so the persisted checklist stays reload-consistent in both paths.
- Deny-without-finish, breaker denials, and the callback-error shape are all behaviorally unchanged; no existing consumer of the partial result observes a difference unless a guard-passed answer was actually intercepted.

Negative / residual:

- The salvaged answer can be stale relative to the steps executed after the intercept (the model may have produced further work it never summarized). The executor judges the last guard-approved completion declaration to be a better terminal output than an empty partial; consumers needing the full narrative still receive the complete trajectory in `Steps`.
- `pendingFinishAnswer` is run-local `runState` state: a pause/resume across the boundary starts a fresh `Run` with an empty record, so a resumed run must re-finish to complete (resumability is unaffected; only the salvage memory is).
- One more `ExecutorDiagnostic` event name (`graceful_completion_at_boundary`) exists for hosts to ignore or surface.

## Alternatives Considered

- **Salvage at breaker denials too.** Rejected: a truncation/parse/fruitless abort means the model's recent output is broken; promoting any answer to a successful completion there would dress up a failure as a success and suppress the host's abort handling.
- **Re-prompt instead of salvage (ask the host for one grace step automatically).** Rejected: the host already answered the extension question at the boundary — silently overriding a `Deny` would defeat the point of the HITL budget control, and the granted step could again fail to produce a re-finish.
- **Clear the pending answer on any subsequent tool execution.** Rejected: the intercept nudge itself instructs productive follow-up (complete the checklist, then finish); the model doing exactly that must not destroy its own safety net, and the guard/mutation gates already cover the cases where a later attempt genuinely invalidates the declaration.
- **Persist the answer in the checkpoint for resume.** Rejected: the record is loop-local hygiene state, not task state; the resumed run re-finishes naturally, and carrying intercept-time memory across a pause would let an old declaration complete a run that resumed into different conditions.

## Related Specs

- [executor.md — § Checklist gate](../domains/orchestration/executor.md#checklist-gate): the Budget edge, Auto-close, and Graceful completion paragraphs.
- [conductor.md — Error Handling](../domains/orchestration/conductor.md#error-handling): the budget-exhausted mapping exception.
- Host-side record (not part of this spec set): the c0wrk application's decision log, ADR-053 "Silent Mode" § D7 — the silent-mode loop judge's completion-awareness (`allow_once` at a budget boundary whose evidence shows an engine-held-back, undelivered finish — a finish-intercept diagnostic after the final tool call, with no further tool activity beyond it), the judge-side complement to D4/D5.
