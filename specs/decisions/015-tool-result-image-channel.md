# ADR-015: Tool result image channel

## Status

Accepted

> **Moved to fl1nt.** This decision shapes a primitive owned by the fl1nt module, so its canonical record now lives in the fl1nt decision log: [fl1nt ADR-015](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/015-tool-result-image-channel.md). The text below is retained as the sp4rk-side historical origin; its file references resolve inside this repository. Do not extend or amend this copy — update the canonical record instead.

## Context

Multimodal image input existed only on the TASK side of the conversation: a host could feed a multimodal task via `ConductorConfig.ContentBlocks` → `BlockTaskAware.SetTaskWithBlocks`, and the task user message carried `llm.Message.ContentBlocks` through the prompt build. Tools, however, could return text only — a `tools.ToolResult` carried `Content string`, so a screenshot tool (or any tool returning visual artifacts) had to describe its images in prose or drop them entirely. Hosts wanting a vision loop (screenshot → analyze → act) had no engine-supported path for the result half of the round trip.

Two engine constraints shaped the solution:

- The executor's `ToolResultCache` is textual (it backs `tool_result_read` pagination of truncated results). Storing base64 image payloads there is out of scope for that cache's contract.
- History mutation (cohort-quantized eviction) replaces old tool results with a cache reference the model can resolve via `tool_result_read`. That recovery path does not exist for images — once evicted from the prompt, an image can only be recovered by calling the tool again.

## Decision

Tools may return visual content as an additive field on the existing result: `tools.ToolResult.Images []llm.ContentBlock` (image blocks satisfying the same `MediaType` + base64 contract as task blocks; the `tools → llm` import direction already exists). The executor threads the field onto `agent.Step.Images` at BOTH step-assembly sites — the standalone tool-call path and every `batch` sub-call — so the carriage is identical everywhere a tool result materializes.

`memory.ContextWindow` renders a step's images as `Message.ContentBlocks` on the tool-role message while the step's live observation is rendered (the text stays in `Content`; `NormalizeContentBlocks` re-attaches it as a text block at the provider boundary). When history mutation (age-based eviction or dedup) or output pruning replaces the rendered content, the images are dropped from the wire and an `[image evicted — re-call <tool>]` note is appended — naming the only recovery path, instead of the text path's cache reference. The empty `Images` field renders byte-identically to the legacy prompt (no `ContentBlocks` on tool messages).

Compaction flattens tool images to text: the verbatim frozen prefix (`stepsToMessages`) and the conversation-compaction block renderer append one `[image attached]` placeholder per image (mirroring the existing user-side `userMessageText` flattening), so a compacted history never carries base64 payloads.

Token accounting extends to tool images: `ContextTokenTracker.AddImageDelta(n)` charges the predictive counter's own per-image estimate (765 default, 85 for the Anthropic-family override — the same constants `CountMessages` applies), exposed via the optional `llm.ImageTokenEstimator` capability so custom counters can participate (a zero estimate disables image accounting, preserving the noop-tracker contract). `AddStep` and `SeedSteps` charge the delta for image-carrying steps.

## Consequences

- **Degradation labels carry the wire spelling and the untrusted boundary.** The synthetic turns re-emitting tool images on the text-only protocols (OpenAI Chat Completions, Responses, Google's adjacent-turn degradation) label each image via `ToolImageLabelText`: the tool name is the wire-mapped spelling the model saw in its own `function_call` (resolved from the assistant turn's call index through `mapping.wireFor`), and when the producing tool output was wrapped as untrusted (`Message.Untrusted` — set by `memory.ContextWindow` under exactly the condition the observation text is fenced), each label is wrapped in the `<untrusted-content>` boundary. Without it the degraded turn would deliver adversarial image content through the trusted user channel while the same result's text sits behind the fence one message earlier.

- A screenshot-style tool can complete the vision loop entirely through engine-supported channels, with no host-side prompt surgery.
- Images are prompt-resident only: eviction and pruning reclaim them deterministically and tell the model how to recover; compaction reclaims them wholesale.
- The provider layer initially rendered tool-role messages with content blocks as before (Anthropic's `tool_result` accepts image blocks; OpenAI-family tool messages degrade to their text content), so no provider change was required for the channel to exist. The per-protocol wire rendering (native `tool_result` images, OpenAI-family synthetic user turns, Google `functionResponse` parts / adjacent-turn degradation, and the registry-driven non-vision downgrade) landed as the follow-up step — see the multimodal section of [domains/llm-providers.md](../domains/llm-providers.md).
- `ToolResultCache` stays text-only; a replayed short-circuit result reproduces text but not images.

## Alternatives Considered

- **Cache images in `ToolResultCache`** — rejected: the cache is the `tool_result_read` text-pagination store; adding binary payloads would grow it unboundedly and complicate every consumer for a recovery path (image re-display) that a cheap re-call serves better.
- **Separate `ImageResult` tool interface** — rejected: a second interface fragments the carriage (executor, cache, context window would each need a second code path) and breaks the additive, zero-value-safe property of a plain struct field.
- **Keep images forever in the frozen compaction prefix** — rejected: the verbatim prefix would carry base64 payloads indefinitely, defeating compaction's reclaim purpose; flattening to `[image attached]` matches the established user-side precedent.

## Related

- [contracts/tools.md](../contracts/tools.md) — `ToolResult` interface contract
- [domains/tool-system/README.md](../domains/tool-system/README.md) — tool-system overview
- [domains/memory/compaction.md](../domains/memory/compaction.md) — history mutation and compaction context
