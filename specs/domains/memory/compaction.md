# Compaction Strategies

> **Moved to fl1nt**: the implementation this document describes lives in the [fl1nt](https://github.com/v0lka/fl1nt) module (package `github.com/v0lka/fl1nt/memory`) since the fl1nt-extraction release window №1 (c0wrk ADR-140); sp4rk requires the published module and keeps only a temporary source-compatibility bridge for the historical spellings. **The canonical spec lives in the fl1nt spec system** since release window №3 (c0wrk [ADR-140 §8](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md), the spec split): [fl1nt/specs/domains/memory/compaction.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/memory/compaction.md). This document is retained as the sp4rk-side pointer and historical origin.

## Role

Compress conversation history when the context window approaches capacity, preserving the most relevant information for continued execution. Also covers tool-output pruning and regular history mutation, which run independently of fill-triggered compaction.

## Key Files

- `github.com/v0lka/sp4rk/memory` — `SlidingWindowStrategy`, `SummarizationStrategy`, `HierarchicalStrategy`, `NewCompactionStrategy`, `CompactionConfig`, `CompactionDeps`
- `github.com/v0lka/sp4rk/memory` — `CompactConversationHistory` (manual, message-level compaction), `PredictCompaction` (manual, prediction)
- `github.com/v0lka/sp4rk/memory` — `ContextWindow` (orchestrates pruning + strategy compaction), `CompactionThresholds`
- `github.com/v0lka/sp4rk/memory` — `ToolOutputPruning`, `HistoryMutation`
- `github.com/v0lka/sp4rk/agent` — `CompactionStrategy` interface, `Step`, `ToolResultCache`
- `github.com/v0lka/sp4rk/llm` — `TokenCounter`, `Message`

## Behavior

Three strategies implement the `agent.CompactionStrategy` interface. Each transforms a slice of steps into a smaller slice of messages.

### Sliding window

Keeps the first `KeepFirst` and last `KeepLast` steps, dropping the middle. A system message marks the gap. No LLM calls are required — the simplest and fastest strategy. If the total step count does not exceed `KeepFirst + KeepLast`, all steps are kept verbatim. Best for code tasks (recent edits must stay visible).

```
[sys] [step1] … [stepK] … [stepN-2] [stepN-1] [stepN]
      ├── keep_first ──┤ discard ├── keep_last ────────┤
```

### Summarization

Groups the oldest steps into blocks and uses an LLM (`Summarize` callback) to summarize each block into a compact system message. The most recent `KeepLast` steps are preserved verbatim. Each block's text is truncated to `MaxSummarizeTokens` before being sent; if summarization fails, a fallback indicator message is emitted. Best for research tasks (preserves synthesized findings).

### Hierarchical

Divides steps into three zones with different compression levels:

| Zone | Default ratio | Treatment |
| ---- | ------------- | --------- |
| Distant (oldest) | `0.4` | Aggressive summarization — large blocks (~15 steps), observations truncated to 60% of the base value. |
| Middle | `0.3` | Moderate summarization — smaller blocks (~5 steps). |
| Recent | `0.3` | Kept verbatim. |

Ratios are normalized to sum to `1.0`. For very small step counts (≤ 5), all steps are returned verbatim. Best for long-running complex tasks needing balanced retention.

### NewCompactionStrategy (factory)

```go
func NewCompactionStrategy(name string, cfg CompactionConfig, deps CompactionDeps) agent.CompactionStrategy
```

Recognized names: `"sliding_window"`, `"summarization"`, `"hierarchical"`; any other name falls back to `SlidingWindowStrategy`. `CompactionConfig` holds fields for all three strategies (only the relevant ones are used); `CompactionDeps` carries the `TokenCounter`, the `Summarize` callback, and `MaxSummarizeTokens` (default `16000`) required by the LLM-based strategies. Zero fields are defaulted: `sliding_window` applies `KeepFirst`→`3` and `KeepLast`→`10` (the unrecognized-name fallback strategy inherits these same defaults, so a zero-valued config always preserves a head and a tail of the step history rather than erasing it); `BlockSize`→`10`, `KeepLast`→`5`, `ObservationTruncate`→`500` for the LLM-based strategies; hierarchical ratios→`0.4/0.3/0.3`. With `deps.Summarize == nil`, the factory falls back to `SlidingWindowStrategy(keepFirst, keepLast)` for both `"summarization"` and `"hierarchical"`. A strategy constructed directly (`NewSummarizationStrategy`/`NewHierarchicalStrategy`) with a nil summarizer fails closed instead: `Compact` keeps the whole history verbatim, warns once, and the window stops shrinking until a summarizer is wired.

### CompactConversationHistory (manual, message-level)

```go
func CompactConversationHistory(ctx context.Context, msgs []llm.Message, strategy string, cfg CompactionConfig, deps CompactionDeps) ([]llm.Message, error)
```

Message-level counterpart to the step strategies for callers that hold raw conversation histories (user/assistant exchanges) rather than a `ContextWindow` — e.g. a session orchestrator compacting cross-task dialogue context on demand. Strategies reuse the same names, config fields, defaults, and zone semantics as `NewCompactionStrategy`:

- `sliding_window` — keep first `KeepFirst` + last `KeepLast` messages verbatim, one system note marks the omitted middle; no LLM call; a history with `len <= KeepFirst+KeepLast` is returned unchanged.
- `summarization` — keep last `KeepLast` messages verbatim; older messages grouped into `BlockSize` blocks, each summarized via `deps.Summarize` into a system message; `len <= KeepLast` is returned unchanged.
- `hierarchical` — distant zone (one aggressive summary block over the whole zone), middle zone (per-`BlockSize` summaries), recent zone verbatim; returned unchanged when both summary zones are empty.

This API is **purely structural**: each strategy applies its configured message-count window exactly — there is no token-budget sizing and no token trimming. The no-op decision is therefore made on message counts alone. Differences from the step-based path: unknown strategy names fail closed with an error (no silent fallback); LLM strategies require a non-nil `deps.Summarize` and propagate its error (but ONLY when there is something to summarize — a history the strategy would return verbatim needs no LLM); the input slice is never mutated; user messages with content blocks are flattened (`userMessageText`) before summarization; the very last message is always preserved.

### PredictCompaction (manual, prediction — no LLM, no mutation)

```go
func PredictCompaction(msgs []llm.Message, strategy string, cfg CompactionConfig, deps CompactionDeps) (CompactionPrediction, error)
```

A pure, no-LLM, no-mutation prediction of what a manual compaction would do, for hosts that want to decide button availability / surface a predicted reclaim number without running the strategy. `CompactionPrediction` carries:

- `Strategy` — the strategy name.
- `WillCompact` — an **exact** structural verdict: true exactly when applying the strategy right now would change the history (a non-empty summarized/omitted zone). It never depends on any forecast.
- `BeforeTokens` / `AfterTokens` / `Reclaim` — the token accounting. `AfterTokens` is an exact dry-run for `sliding_window` (`Exact == true` with a token counter); for the LLM-backed strategies it is a **forecast** derived from `deps.Forecast` (`Exact == false`). `Reclaim = BeforeTokens − AfterTokens` (0 when `!WillCompact`). A nil `TokenCounter` yields zero token fields but leaves `WillCompact` and `Exact` correct.
- `VerbatimTokens` — the exact token count of the messages the strategy keeps verbatim (the calibration anchor: `summarizedInput = BeforeTokens − VerbatimTokens`).
- `Exact` — true when `AfterTokens` is a deterministic dry-run rather than a forecast.

`CompactionDeps.Forecast` (`CompactionForecast`) holds the three compression-ratio forecasts (`SummarizationRatio`, `HierarchicalDistantRatio`, `HierarchicalMiddleRatio`); zero values fall back to conservative defaults (`0.3`, `0.15`, `0.3`). The ratios scale only the predicted `AfterTokens`/`Reclaim` — they never affect `WillCompact`. An unknown strategy fails closed with the same error as `CompactConversationHistory`.

### Tool-output pruning (separate mechanism)

`ToolOutputPruning` replaces individual tool-result bodies with a placeholder while keeping the surrounding assistant/tool message structure intact:

- The last `KeepLastN` tool-result steps are always protected; the protected-window start advances in `HistoryMutation.CohortSize`-sized cohorts (shared with history mutation, below), so the boundary jumps once per cohort instead of shifting one tool result per build.
- Any step whose tool name is in `ProtectedTools` is protected regardless of position.
- When context fill is below `ThresholdPercent`, **all** tool outputs are preserved (pruning skipped).
- Entire response groups are protected if any step in the group is protected.

This begins at the `Pruning.ThresholdPercent` floor (default `50`) and runs continuously above it on every `BuildPrompt`, independent of the `CheckFill` status; it is separate from strategy compaction (below), which is `CheckFill`-triggered.

### Regular history mutation (separate mechanism)

`HistoryMutation` runs on **every** `BuildPrompt` (not fill-triggered) to reduce O(n²) replay cost. Information is preserved — evicted content is recoverable via `agent.ToolResultCache`:

- **Cache reference eviction**: a tool result older than `ToolResultEvictionStep` steps with a `CacheHash` is replaced with a cache-reference nudge (`tool_result_read(hash=…, …)`). The boundary advances in `CohortSize`-sized cohorts: steps cross the threshold together in batches of K, and between cohort boundaries consecutive `BuildPrompt` calls keep a byte-stable request prefix, so provider auto prompt-caching is not invalidated on every turn. Values `<= 1` (unset) keep the legacy per-step advance; the host config layer defaults to `5`.
- **Step-status eviction**: `update_checklist` (bookkeeping) results are evicted immediately when `EvictStepStatus` is set.
- **Dedup repeated reads**: if the same file (same path + mtime → same cache hash) was read earlier, the later result is replaced with a cache reference.

Step-status eviction and dedup are same-build semantics: they never age across builds, so cohort quantization does not apply to them. Mutation runs **first** in message construction, before pruning and injection defense; pruning is skipped for outputs already replaced by a cache reference (overwriting the placeholder would destroy the cache hash and break recoverability).

### Trigger thresholds

```
Tool-output pruning:    continuous floor at Pruning.ThresholdPercent (default 50%).
                        Runs on every BuildPrompt once fill >= floor, independent
                        of the CheckFill status.

Strategy compaction:    CheckFill-driven; begins at "compact" (PredictivePercent,
                        default 85%). The same cw.Compact(ctx) runs for every
                        triggering status:
                            85% (compact)  92% (warning)  98% (emergency)  ->  identical action

Regular history mutation: runs on EVERY BuildPrompt (not fill-triggered)
```

### Per-step pruning overrides

A step may override pruning config via `PruningOverride{KeepLastN, ProtectedTools}` (zero values mean "use the global default"), typically derived from a step profile's role.

## Error Handling

- **Summarization failure**: a fallback indicator message is emitted instead of aborting.
- **Empty history**: compaction is a no-op (returns an empty slice, no error).
- **`budgetTokens` currently unused**: the parameter is part of the `CompactionStrategy.Compact` signature but is not honored by any shipped strategy (sliding-window, summarization, and hierarchical all use only `ctx` and `steps`).
- **Unrecognized domain→strategy**: `sliding_window` is the universal fallback.

## Invariants

- Compaction never removes the system prompt or the last message (current LLM turn) for factory-configured strategies (a directly constructed `SlidingWindowStrategy` with `KeepLast` 0 may drop the tail — a configuration its constructor documents as degenerate).
- Compaction preserves the untrusted-content boundary: after compaction, verbatim tool messages retained in the frozen prefix whose source step was flagged `IsUntrusted` are re-wrapped via `security.WrapUntrustedContent` (`memory.ContextWindow.wrapUntrustedInFrozenPrefix`). The summarization strategy likewise wraps untrusted observations. Untrusted content never re-enters LLM context raw after compaction.
- Tool-output pruning runs before strategy compaction.
- Protected tools are never pruned regardless of `KeepLastN`.
- Mutation runs before pruning; cache-reference placeholders are not overwritten.
- The eviction and pruning boundaries advance only at cohort boundaries: between boundaries consecutive `BuildPrompt` calls keep the shared prefix byte-stable (only new steps are appended), and each boundary moves exactly one cohort of `CohortSize` steps together.
- `Compact` recomputes fill from the compacted prefix (tracker synced via `Correct`) and returns the before/after percentages; the executor re-evaluates `CheckFill` on the next iteration and can still report `warning`/`emergency`/`reject` — the `reject` gate aborts the run instead of sending an over-limit request.

## Related Specs

- [README.md](README.md) — context management overview
- [../orchestration/executor.md](../orchestration/executor.md) — per-iteration fill check
- [../orchestration/conductor.md](../orchestration/conductor.md) — compaction strategy selection per run
- [../tool-system/README.md](../tool-system/README.md) — `ToolResultCache` and cache-reference recovery
