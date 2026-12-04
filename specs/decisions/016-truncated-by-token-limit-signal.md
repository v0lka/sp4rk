# ADR-016: Truncated-by-token-limit signal on ChatResponse

## Status

Accepted

> **Moved to fl1nt.** This decision shapes a primitive owned by the fl1nt module, so its canonical record now lives in the fl1nt decision log: [fl1nt ADR-016](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/016-truncated-by-token-limit-signal.md). The text below is retained as the sp4rk-side historical origin; its file references resolve inside this repository. Do not extend or amend this copy — update the canonical record instead.

## Context

A provider ends generation either deliberately or because the response hit its output-token limit. The limit case matters operationally: truncated content, truncated tool-call arguments (which surface as invalid or repaired JSON through tool-call sanitation), and silent mid-sentence cuts all stem from it. `ChatResponse.StopReason` already carries a `max_tokens` vocabulary value — but it cannot carry the signal RELIABLY. Every converter forces `tool_use` whenever the response carries tool calls (Responses' `mapResponsesStopReason` checks `function_call` output items first; Google's `mapGoogleFinishReason` keys on `functionCall` parts), because the executor keys tool dispatch off `ToolCalls` presence rather than the stop reason. A response truncated mid-tool-call therefore reports `tool_use` and the truncation is indistinguishable from a deliberate stop exactly where it hurts most — malformed tool arguments. Chat Completions does keep `length` (mapped to `max_tokens`) even with tool calls present, so the signal's presence already varies by protocol today.

## Decision

`ChatResponse` gains an additive advisory field, `TruncatedByTokenLimit bool` (JSON `truncated_by_token_limit,omitempty`). Every converter sets it from the RAW wire truncation signal BEFORE any `tool_use` stop-reason override applies:

- OpenAI Chat Completions (sync and streaming): finish reason `length` (via the mapped `max_tokens` stop reason).
- OpenAI Responses API (sync and streaming): status `incomplete` with `incomplete_details.reason` `max_output_tokens` (`responsesTruncatedByTokenLimit`, the same predicate `mapResponsesStopReason` consults; the streaming finalizer's forced `tool_use` override leaves the flag untouched).
- Google `generateContent`: finishReason `MAX_TOKENS`.
- Anthropic Messages: `stop_reason` `max_tokens` (this converter applies no override).

The invariant: `StopReason` keeps its exact executor dispatch semantics (byte-identical mapping, pinned by the existing converter tests); truncation lives in a separate advisory field that every converter must set from the raw wire signal before the override. The field is metadata only — consumers must never branch dispatch control flow on it (dispatch keys off `ToolCalls`/`StopReason` exactly as before); the sanctioned consumer shape is observational enrichment — logging and prompt-facing remediation text — as the executor's truncation→parse-error remedy does.

Companion change on the same paths: `finalizeToolCallArguments` (the tool-call argument sanitation step) gains the provider's raw wire finish signal and the request's model ID, and the Warn record it emits for invalid or repaired arguments carries them as `finish`/`model` attributes — the operator's direct tell that arguments were cut off at the output limit. The c0wrk executor consumes the flag the same observational way: a truncated invalid parse-error call carries an extra hint to re-issue with a smaller payload (see [domains/orchestration/executor.md](../domains/orchestration/executor.md), the truncation→parse-error remedy) — prompt-text enrichment, not dispatch semantics.

## Consequences

- The truncation signal survives in the one case it was previously lost: output limit reached mid-tool-call on the Responses and Google protocols. Consumers (hosts, the c0wrk executor) can surface "generation hit the output limit" without re-deriving it from usage counters.
- Every future converter must set the flag from its raw wire signal before its stop-reason override — the domain spec's stop-reason mapping notes pin this per protocol, and the per-provider converter tests pin it behaviorally (flag true with tool calls present AND `StopReason` unchanged).
- The field is advisory: zero behavior change in the engine, `omitempty` in JSON, zero value safe for hosts that ignore it. Until a consumer adopts it, a truncated response behaves exactly as before.
- Providers that do not expose a truncation reason leave the flag false; it reports the provider's own signal, not a usage-derived heuristic.

## Alternatives Considered

- **Overload `StopReason`** (e.g. a `max_tokens_tool_use` value, or mapping to `max_tokens` even when tool calls are present) — rejected: every dispatch site keying off `StopReason`/`ToolCalls` semantics would need auditing, the executor's tool-use continuation flow would change behavior for every protocol (today only Chat Completions reports the truncation through the stop reason), and the byte-identical mapping guarantee would break.
- **Change executor control flow** (continue tool_use turns differently when truncated) — rejected: a behavior change far beyond the diagnostic gap; truncation handling policy belongs to the host, which this field arms without prescribing a response.
- **A `max_tokens`/output-limit config knob** (ask the model to stop earlier) — rejected: an output limit is a provider/model budget already configured per model (`ModelMetadata.OutputLimit`); a second knob would not restore the lost signal and adds tuning surface unrelated to observability.

## Related

- [contracts/llm-providers.md](../contracts/llm-providers.md) — `ChatResponse` interface contract
- [domains/llm-providers.md](../domains/llm-providers.md) — stop-reason mapping notes per protocol; tool-call argument sanitation (`finish`/`model` log attributes)
- [domains/orchestration/executor.md](../domains/orchestration/executor.md) — the truncation→parse-error remedy: the sanctioned observational consumer of the flag
- [ADR-015](./015-tool-result-image-channel.md) — precedent for additive advisory fields on the response/tool-result structs
