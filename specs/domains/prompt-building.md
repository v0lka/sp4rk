# Prompt Building

> **Moved to fl1nt**: the implementation this document describes lives in the [fl1nt](https://github.com/v0lka/fl1nt) module (package `github.com/v0lka/fl1nt/prompt`) since the fl1nt-extraction release window №1 (c0wrk ADR-140); sp4rk requires the published module and keeps only a temporary source-compatibility bridge for the historical spellings. **The canonical spec lives in the fl1nt spec system** since release window №3 (c0wrk [ADR-140 §8](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md), the spec split): [fl1nt/specs/domains/prompt-building.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/prompt-building.md). This document is retained as the sp4rk-side pointer and historical origin.

## Purpose

A fluent API for constructing prompts with first-class support for splitting stable (cacheable) and dynamic content so providers can apply prompt caching. Also provides family-aware sampling defaults. Host `SystemPromptFactory` implementations use these builders to assemble the prompts passed to the [Conductor](orchestration/conductor.md).

## Key Files

- `github.com/v0lka/sp4rk/prompt` — `Builder`, `NewBuilder`, `Core`/`Replace`/`ReplaceData`/`CacheBreak`/`Build`/`BuildParts`
- `github.com/v0lka/sp4rk/prompt` — `SystemPromptBuilder`, `NewSystemPromptBuilder`, `Dynamic`, `CacheBreakMarker`, `SplitCacheBreak`
- `github.com/v0lka/sp4rk/prompt` — `SamplingConfig`, `DefaultSampling`
- `github.com/v0lka/sp4rk/memory` — `ContextWindow.BuildPrompt` (splits on `CacheBreakMarker`)

## Core Types

```go
const CacheBreakMarker = "\x00CACHE_BREAK\x00"

type SamplingConfig struct {
    Temperature       *float64
    TopP              *float64
    TopK              *int
    RepetitionPenalty *float64
    PresencePenalty   *float64
    MaxTokens         *int
}
// Pointer fields indicate "set" vs "unset": nil means no override.
```

## Flow

```
SystemPromptFactory(ctx, stepDescription, modelMeta)
  │
  ├─ NewSystemPromptBuilder()
  │     ├─ Core(stable sections)…          // cacheable prefix
  │     ├─ CacheBreak()                    // boundary marker
  │     └─ Dynamic(per-request sections)…  // not cached
  ├─ Replace(trusted placeholders) / ReplaceData(untrusted values)
  └─ Build() → single string with CacheBreakMarker embedded
        │
        ▼
ContextWindow.BuildPrompt()
  └─ SplitCacheBreak(systemPrompt) → one system message per non-empty part
        → providers cache the stable prefix across turns
```

## Placeholder substitution

Placeholders are resolved iteratively during `Build()`/`BuildParts()`. The substitution loop runs up to **5 passes** (`maxSubstitutionPasses`), repeating until the text stabilizes or the cap is reached. This handles nested placeholders — e.g. when one substitution value itself contains another placeholder key. The pass cap prevents infinite loops from circular placeholder references.

### Trusted vs untrusted values

- **`Replace` / `ReplaceAll`** — trusted placeholders; substituted iteratively (re-scans replaced content). Intended for static prompt fragments that may legitimately reference other placeholders.
- **`ReplaceData` / `ReplaceDataAll`** — untrusted values (user input, conversation history, tool output, LLM-generated reflections). Applied **after** all trusted substitutions, in a **single pass** (left-to-right via `strings.Replacer`) — a placeholder name occurring inside an untrusted value is left as literal text. This closes the placeholder-injection vector.

Rule of thumb: `Replace` for static prompt fragments; `ReplaceData` for everything derived from external input.

## CacheBreak

`CacheBreak()` marks the boundary between stable and dynamic content. Sections added **before** form the stable (cacheable) part; sections added **after** form the dynamic part. `Build()` inserts `CacheBreakMarker` between them (or returns just the stable part when the dynamic part is empty), so the marker survives into the final string. `BuildParts()` returns the prompt split at the boundary as `(stable, dynamic)`; if no `CacheBreak` was set, `stable` contains the full prompt and `dynamic` is empty.

### Provider-level prompt caching

When a system prompt contains a `CacheBreakMarker`, downstream consumers split it into multiple system messages. Providers that support prompt caching (e.g. Anthropic's ephemeral cache control) can then cache the stable prefix across turns while the dynamic suffix changes per request — reducing latency and token cost for long-running sessions.

## Sampling Defaults

`DefaultSampling(family)` returns `SamplingConfig` advisory defaults — providers use them only when no explicit overrides are set.

| Family | Default |
| ------ | ------- |
| `anthropic`, `openai_codex`, `mistral`, `kimi` | all nil (provider self-selects or the model rejects overrides) |
| `openai_flagship`, `openai_standard` | Temperature 0.3 (reasoning members are filtered by model capabilities) |
| `google` | Temperature 1.0 (low values cause looping) |
| `deepseek` | Temperature 0.0 (coding/math; ignored when thinking enabled) |
| `qwen` | Temperature 1.0, TopP 0.95, TopK 20 (Qwen3.8 thinking-mode default; instruct-mode guidance is 0.7 / 0.80 / 20 + presence_penalty 1.5) |
| `glm` | Temperature 1.0, TopP 0.95, TopK 40 |
| default | Temperature 0.5, TopP 0.95 |

`DefaultSampling` is the vendor preset for executor/default calls. The host application converts its five generation knobs (`Temperature`, `TopP`, `TopK`, `RepetitionPenalty`, `PresencePenalty`) into `llm.SamplingDefaults` — the shape is duplicated across the boundary by design (the `llm` package cannot import `prompt`; no conversion exists inside the module, see the `llm.SamplingDefaults` doc); `MaxTokens` remains a prompt-level advisory field rather than part of `llm.SamplingDefaults`. The LLM Router applies that preset only for `CallPurposeExecutor` and the backward-compatible zero purpose. Routing, compaction, and summarization calls bypass it and use `llm.DeterministicTemperature` with family-safe floors (Google 1.0, Kimi 1.0, Qwen 0.6, otherwise 0.0).

## Invariants

- Trusted substitutions run iteratively (up to 5 passes); untrusted substitutions run once and never expand placeholders inside the value.
- `Build()` with a `CacheBreak` embeds `CacheBreakMarker` between stable and dynamic parts whenever both parts are non-empty (an empty dynamic part yields the bare stable part).
- `SplitCacheBreak` omits empty parts (returns one part when no marker, two when present).
- `DefaultSampling` returns `nil` fields (no override) for families with provider-managed defaults, and the Router applies the preset only to executor/default purposes.

## Configuration

There is no runtime configuration file for this package. Behavior is driven entirely by the builder API: which sections are `Core` (stable) vs `Dynamic`, where `CacheBreak()` is placed, and which substitutions are trusted (`Replace`) vs untrusted (`ReplaceData`). `DefaultSampling` is keyed by the model family resolved in the [llm](llm-providers.md) package.

## Extension Points

- **Custom `SystemPromptFactory`**: compose a `SystemPromptBuilder`, place `CacheBreak()` between stable and dynamic sections, and return `Build()`. The [Conductor](orchestration/conductor.md) receives model metadata so the prompt can adapt.
- **Custom sampling**: supply an `llm.SamplingFunc` returning `llm.SamplingDefaults` to `RouterConfig`, and set `ChatRequest.CallPurpose` so executor work receives the family preset while structured/persisted-output work receives deterministic sampling (see [llm-providers.md](llm-providers.md)).
- **Cache-aware ContextManager**: a custom `ContextManager` should split its system prompt on `CacheBreakMarker` (via `SplitCacheBreak`) into multiple system messages to benefit from provider caching.

## Related Specs

- [llm-providers.md](llm-providers.md) — `SamplingFunc` and family detection
- [memory/README.md](memory/README.md) — `ContextWindow.BuildPrompt` splits on the marker
- [orchestration/conductor.md](orchestration/conductor.md) — `SystemPromptFactory` consumers
