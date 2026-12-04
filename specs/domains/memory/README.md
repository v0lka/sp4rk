# Memory

> **Moved to fl1nt**: the implementation this document describes lives in the [fl1nt](https://github.com/v0lka/fl1nt) module (package `github.com/v0lka/fl1nt/memory`) since the fl1nt-extraction release window №1; sp4rk requires the published module and keeps only a temporary source-compatibility bridge for the historical spellings. **The canonical spec lives in the fl1nt spec system** since release window №3 (the spec split): [fl1nt/specs/domains/memory/README.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/memory/README.md). This document is retained as the sp4rk-side pointer and historical origin. File paths in this document are relative to the fl1nt module root.

## Purpose

Manages the agent's working memory during execution: a managed representation of the LLM context window, three pluggable compaction strategies, selective tool-output pruning, and regular history mutation that reduces the O(n²) replay cost of long conversations. Each run and each subagent gets its own isolated `ContextManager`.

## Key Files

- `memory/context.go` — `ContextWindow`, `ContextWindowConfig`, `NewContextWindow`, `BuildPrompt`/`AddStep`/`SeedSteps`/`SetPendingUserInterjection`/`ConsumePendingUserInterjection`/`Compact`/`CheckFill`, `CompactionThresholds`, `ToolOutputPruning`, `HistoryMutation`
- `memory/step.go` — `Step`, the `CompactionStrategy` interface, `CompactionResult`, `VulnerableOutput`, `FillCheck` (the `agent/types.go` aliases point here)
- `memory/compaction.go` — `NewCompactionStrategy` factory, `CompactionConfig`, `CompactionDeps`
- `memory/compaction_sliding.go` / `memory/compaction_summary.go` / `memory/compaction_hierarchy.go` — the three `CompactionStrategy` implementations
- `memory/compaction_conversation.go` — `CompactConversationHistory`, `PredictCompaction`, `ConversationHierarchicalZones`
- `memory/defaults.go` — `DefaultCompactionThresholds`, `DefaultToolOutputPruning`
- `security/wrap.go` — untrusted-content wrapping for tool output
- `llm/tokencount.go` / `llm/message.go` / `llm/modelregistry.go` — `TokenCounter`, `ContextTokenTracker`, `Message`, `ContentBlock`, `ModelMetadata`
- `prompt/builder.go` — `CacheBreakMarker` / `SplitCacheBreak`

## Core Types

```go
// Managed representation of the LLM context window.
type ContextWindow struct { /* unexported */ }

type ContextWindowConfig struct {
    SystemPrompt            string             // may contain a CacheBreakMarker
    ModelMeta               llm.ModelMetadata
    Tracker                 *llm.ContextTokenTracker // nil ⇒ discard tracker (accounting disabled)
    Thresholds              CompactionThresholds
    Strategy                CompactionStrategy  // nil ⇒ compaction disabled
    SafetyMarginPercent     int                       // default 5
    InjectionDefenseEnabled bool
    Pruning                 ToolOutputPruning
    MutationCohortSize      int                       // seeds HistoryMutation.CohortSize; <= 1 = legacy per-step advance
}

type CompactionStrategy interface {
    Compact(ctx context.Context, steps []Step, budgetTokens int) []llm.Message
}

type CompactionThresholds struct {
    PredictivePercent int // triggers "compact"
    WarningPercent    int // triggers "warning"
    EmergencyPercent  int // triggers "emergency"
}
```

## Flow

```
Executor.Run iteration
  │
  ├─ BuildPrompt()        → system message(s) → prior conversation → task → plan → step history
  │      └─ history mutation + tool-output pruning run here on EVERY call:
  │           pruning active whenever fill >= Pruning.ThresholdPercent (default 50%),
  │           independent of the CheckFill status below
  ├─ LLM call             → response tokens counted → tracker updated
  └─ CheckFill()          → status drives the response:
        ├─ "ok"          continue normally
        ├─ "compact"     strategy compaction runs (cw.Compact)
        ├─ "warning"     strategy compaction runs (cw.Compact) — same action as "compact"
        ├─ "emergency"   strategy compaction runs (cw.Compact) — same action as "compact"
        └─ "reject"      context too full even after compaction
```

`CheckFill` maps the current fill percentage to a status: `>= 100` ⇒ `reject`; `>= EmergencyPercent` ⇒ `emergency`; `>= WarningPercent` ⇒ `warning`; `>= PredictivePercent` ⇒ `compact`; otherwise `ok`.

History mutation and tool-output pruning are render-time transformations applied on every `BuildPrompt`, and neither depends on the `CheckFill` status. Both are skipped for protected indices — the last `Pruning.KeepLastN` tool results (cohort-quantized), `ProtectedTools`, and their response groups — so while fill is below `Pruning.ThresholdPercent` (when pruning is configured with a positive threshold) every tool result is protected and mutation is effectively suppressed too. With pruning disabled (`KeepLastN <= 0`) the index window protects nothing, so mutation applies to every tool result except the names in `Pruning.ProtectedTools` (that exemption is independent of `KeepLastN` and is checked inside the mutation step itself). Evicted content is preserved via the `agent.ToolResultCache` (recoverable via a `tool_result_read` tool).

When `SetPendingUserInterjection` holds a resume nudge, every `BuildPrompt` appends it as the final user message after the seeded step history. Prompt construction does not consume it: the executor calls `ConsumePendingUserInterjection` only after an LLM response succeeds. Therefore a context-window error followed by compaction and a second `BuildPrompt` retains the same nudge, while later successful turns do not repeat it.

### Content wrapping for untrusted tools

When `InjectionDefenseEnabled` is `true`, tool outputs from untrusted sources (flagged via the step's `IsUntrusted`) are wrapped in `<untrusted-content>` tags before becoming an LLM message. Wrapping happens after pruning/mutation and before message construction — the last point before content reaches the LLM API.

## Invariants

- Staying within the model's context limit is a design goal, not a hard guarantee: token estimates plus the safety margin make overflow unlikely, and the `CheckFill` `reject` gate aborts the run instead of sending an over-limit request; estimates may under-count, so a pathological wire request can still exceed the limit.
- The system prompt is always preserved (never compacted away); `BuildPrompt` splits it on `CacheBreakMarker` into multiple system messages for provider-level prompt caching.
- Compaction is triggered proactively (before overflow, not after).
- History mutation and pruning run first in message construction; outputs already replaced by a cache reference or step-status eviction text are not overwritten by the pruning placeholder.
- The eviction and pruning boundaries advance only at cohort boundaries (`HistoryMutation.CohortSize`; `<= 1` = legacy per-step): between boundaries consecutive `BuildPrompt` calls keep the shared prefix byte-stable (only new steps are appended), and each boundary moves exactly one cohort of K steps together.
- Every prefix-invalidating history rewrite — an eviction/pruning boundary move between builds, or a `Compact` freeze — bumps the mutation epoch (`ContextWindow.mutationEpoch`, stamped onto each `Step.MutationEpoch` at `AddStep`/`SeedSteps`). `BuildPrompt` renders a step's `ThinkingBlocks` only while its epoch matches the current one: a replayed Anthropic thinking block's signature is bound to the exact prefix it was generated against, so pre-mutation blocks are stripped from the replay ("strip the thinking blocks from the edited turn on"), and `Compact` additionally strips every block the strategies carried into the frozen prefix. `SeedSteps` re-baselines the boundary snapshot without counting the wholesale replacement as a mutation — a faithful resume keeps its seeded blocks valid.
- Entire response groups are protected if any step in the group is protected (prevents malformed assistant/tool message pairs).
- Each step/subagent has its own `ContextManager` (no sharing between parallel steps).
- `SeedSteps` wholesale-replaces the step history: it clears compaction state and recalculates the token-tracker delta for the batch, so fill accounting stays correct until the next `CorrectTokenCount`.
- A non-empty pending user interjection remains the final prompt message across repeated builds and is cleared only by explicit `ConsumePendingUserInterjection` after successful delivery.

## Configuration

`ContextWindowConfig` is the single source of memory tuning. Defaults:

| Parameter | Default | Description |
| --------- | ------- | ----------- |
| `SafetyMarginPercent` | `5` | Context window fraction reserved for counting inaccuracy. |
| `Thresholds.PredictivePercent` | `85` | Strategy compaction trigger — "compact" status (>=85%) runs `cw.Compact`. |
| `Thresholds.WarningPercent` | `92` | "warning" status — runs the same `cw.Compact` as "compact". |
| `Thresholds.EmergencyPercent` | `98` | "emergency" status — runs the same `cw.Compact` as "compact"/"warning". |
| `Pruning.KeepLastN` | `3` | Recent tool results always kept. Default comes from `DefaultToolOutputPruning()` / the host config layer — `NewContextWindow` leaves `Pruning` at its zero value, which disables pruning entirely. |
| `Pruning.ThresholdPercent` | `50` | Fill % below which pruning is skipped entirely. Same default source as `KeepLastN`; `0` with `KeepLastN > 0` bypasses the floor check — pruning is always active. |
| `ModelMeta.ContextWindow` (when 0) | `128000` | Fallback so compaction still works for unknown models. |
| `ModelMeta.OutputLimit` (when 0) | `4096` | Fallback output limit. |

`HistoryMutation` (set via `SetHistoryMutation`, before the first `BuildPrompt`):

| Field | Description |
| ----- | ----------- |
| `ToolResultEvictionStep` | Steps after which a tool result is replaced with a cache reference (`0` disables). |
| `EvictStepStatus` | Immediately evict `update_checklist` (bookkeeping) results; the legacy `set_step_status` tool name matches too. |
| `DedupRepeatedReads` | Replace duplicate file reads (same tool name + path + mtime + size → same cache hash) with a reference. |
| `CohortSize` | Quantum of the eviction/pruning boundary advance: the age-eviction boundary and the pruning `KeepLastN` window start move in K-sized cohorts, keeping the request prefix byte-stable between boundaries (provider prompt-cache friendly). `<= 1` (unset) = legacy per-step advance; the host config layer defaults to `5` (seedable via `ContextWindowConfig.MutationCohortSize`). Same-build mechanisms (step-status eviction, dedup) are not quantized. |
| `Logger` | Optional `*slog.Logger` for mutation diagnostics (`nil` = silent). |

`ToolOutputPruning` (see defaults above) additionally carries `ProtectedTools`, `PlaceholderText` (the text substituted for a pruned tool output; defaulted in `NewContextWindow` when empty), and an optional `Logger`. Its `KeepLastN` window start advances in the shared `HistoryMutation.CohortSize` cohorts.

## Extension Points

- **New compaction strategy**: implement `agent.CompactionStrategy` and register it in the `NewCompactionStrategy` factory (or pass it directly to `ContextWindowConfig.Strategy`).
- **Custom thresholds / pruning**: override compaction trigger percentages and `KeepLastN`/`ProtectedTools`.
- **Alternative token counter**: swap the `llm.TokenCounter` implementation; the `ContextTokenTracker` corrects estimates with API-reported actuals.
- **Prompt-setup methods**: `SetTask`, `SetTaskWithBlocks`, `SetPriorConversation`, `SetPlan`, `SetPendingUserInterjection`/`ConsumePendingUserInterjection`, and `SeedSteps` are plain exported `ContextWindow` methods wired directly by a consumer (no capability interface is involved). `SetTaskWithBlocks` carries structured content blocks (text + images) for a multimodal user message — `BuildPrompt` emits a `Message` with `ContentBlocks`, and `llm.NormalizeContentBlocks` falls back to the task text when the blocks carry no text block. `SeedSteps` wholesale-replaces the step history and clears compaction state, enabling resume from a checkpoint. The interjection pair keeps a one-shot resume nudge through reactive-compaction retries and retires it after successful delivery. `Tracker()`/`ContextTracker()` expose the underlying `llm.ContextTokenTracker`.
- **Optional capability interfaces**: an engine type-asserts — and wires when implemented — the three capabilities declared in `agent`: `agent.InterjectionConsumer` (`ConsumePendingUserInterjection`), `agent.ToolOverheadAware` (`SetToolOverhead`), and `agent.ContextWindowSizeProvider` (`ContextWindowSize`). The executor reports the estimated per-request tool-schema size via `SetToolOverhead` at the start of every `Run`; the reserve is subtracted from `EffectiveMax` (a `toolOverhead` term alongside the output limit and safety margin), clamped to 80% of the usable window, and stored atomically. `ContextWindowSize` advertises the model's context window for the executor's server-limit proximity diagnostic on each LLM call. `VulnerableOutputs()` — part of the `agent.ContextManager` interface — feeds the executor's pre-compaction nudge: a context-pressure warning listing tool outputs about to be pruned.

## Related Specs

- [compaction.md](compaction.md) — strategy details, pruning, history mutation
- [../prompt-building.md](../prompt-building.md) — `CacheBreakMarker` and provider-level prompt caching
