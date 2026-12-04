# One-Shot Service Client

> **Moved to fl1nt**: the implementation this document describes lives in the [fl1nt](https://github.com/v0lka/fl1nt) module (package `github.com/v0lka/fl1nt/oneshot`) since the fl1nt-extraction release window №1; sp4rk requires the published module and keeps only a temporary source-compatibility bridge for the historical spellings. **The canonical spec lives in the fl1nt spec system** since release window №3 (the spec split): [fl1nt/specs/domains/oneshot.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/oneshot.md). This document is retained as the sp4rk-side pointer and historical origin. File paths in this document are relative to the fl1nt module root.

## Purpose

The `github.com/v0lka/fl1nt/oneshot` package is a leaf client for one-shot, structured-output LLM calls: send a request, parse the response into a typed value, and when the response is unparseable re-ask the model with a corrective nudge instead of failing silently. A caller — a host's classifier, summarizer or judge — issues its structured call through this package, so the parse-repair policy, failure handling and observability of structured calls are defined and tested in exactly one place. The package imports only `github.com/v0lka/fl1nt/llm` and the standard library.

## Key Files

- `oneshot/oneshot.go` - `Do`, `Caller`, `Parse`, `Options`, `OnFailurePolicy` — the retry loop and failure policies
- `oneshot/parse.go` - the parser toolkit: `CandidateTexts`, `Text`, `StripFence`, `StripReasoningPrefix`, `ParseJSON`, `ErrNoJSON`, `KeyLineParser`/`NewKeyLineParser`/`ParseKeyLines` (returning `[]KeyValue{Key, Value}`), `SplitInline`, `Marked`/`BetweenMarkers`, `Unquote`, `TrimEmphasis`, `StripLineDecoration`

## Core Types

```go
// The minimal LLM surface Do needs. *llm.Router and agent.LLMCaller both
// satisfy it, so hosts pass their existing caller without adaptation.
type Caller interface {
    Call(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error)
}

// A non-nil error marks the response unparseable and triggers the nudge loop.
// The error text is the caller's own parser diagnostics — format feedback,
// safe to log and to quote back to the model.
type Parse[T any] func(*llm.ChatResponse) (T, error)

// What Do returns after the final (third consecutive) parse failure.
type OnFailurePolicy int

const (
    OnFailureError    OnFailurePolicy = iota // default: propagate an error wrapping the last parse error
    OnFailureFallback                        // return Options.FallbackValue with a nil error
    OnFailureFailSafe                        // return Options.FallbackValue with a nil error, logged at Warn
)

type Options[T any] struct {
    Kind          string                      // log/dump label ("commit_message", "probe", …); empty renders as "call"
    Logger        *slog.Logger                // nil disables logging
    Dump          io.Writer                   // optional per-attempt JSONL records
    OnFailure     OnFailurePolicy
    FallbackValue T                           // returned when OnFailure is Fallback or FailSafe
    RetryHint     string                      // static format restatement inside the "[System]" nudge
    RetryHintFn   func(parseErr error) string // per-nudge hint rendered from the parse error; wins over RetryHint
}
```

## Flow

### The Do loop

`Do[T]` sends the request, parses the response, and on a parse failure retries with corrective nudges appended to the conversation:

```
attempt 1: [system, user]                                            → parse fail
attempt 2: [system, user, assistant(echo), user("[System] …")]       → parse fail
attempt 3: [system, user, assistant, user, assistant, user]          → final refusal
```

Exactly two nudges are issued (`maxParseRetries = 2`); the third consecutive parse failure is the final refusal, resolved by `Options.OnFailure`. Each nudge pairs an **assistant echo** of the model's own failed output (taken from `CandidateTexts`) with a **user message** starting with `[System]`:

> `[System] Your previous response could not be parsed.` + the retry hint + `Respond again with only the corrected answer, strictly following the required output format.`

The echo goes in as an assistant-role message — the model's own words, not prose quoted inside user/system text — so the retry shows the model what it produced without letting that (possibly untrusted-argument-echoing) text masquerade as instructions. The user nudge restates the required format via `RetryHint`, or, when `RetryHintFn` is set, via a hint rendered from the parse error that triggered it (callers whose corrective feedback depends on WHAT failed — e.g. distinguishing "invalid JSON" from "valid JSON but the wrong shape"). The appended messages keep roles alternating (`[system, user, assistant, user, …]`); some providers (Gemini) reject consecutive same-role messages. This repeats the executor's nudge convention: an operator-side `[System]` directive delivered through the user channel.

Failure semantics:

- **Transport errors** (the `caller.Call` error) are **never retried** — provider-level retry is the Router's policy; `Do` returns the error as-is. A nil response with a nil error is treated as a parse failure (retryable), not a transport error.
- A done context is checked before each attempt and returned as a transport error (no pointless extra call).
- **Final refusal**: `OnFailureError` wraps the last parse error and names the attempt count; `OnFailureFallback`/`OnFailureFailSafe` return `FallbackValue` with a nil error. `OnFailureFailSafe` documents the contract where the fallback is a typed SAFE value whose selection is a security decision (a confirmation verdict deferring to a human, a denial verdict stopping the run) — the policy exists so such call sites are greppable and reviewed as security decisions, and the substitution is logged at Warn.

`Do` is **metadata-agnostic**: it never touches sampling or reasoning metadata — `Temperature`, `ReasoningEffort`, `CallPurpose`, `MaxTokens` and friends are set by the caller on the request it passes in — it only appends nudge messages, and it never mutates the caller's request.

### Observability

`Do` logs one structured record per outcome (`kind`/`model`/`duration`/`outcome`/`attempt`; outcomes: `ok`, `transport_error`, `fallback`, `fail_safe`, `error`). Parse errors are logged at Debug — they are the caller's own parser diagnostics, not model output. Raw model output and provider error details are **never logged** (both can echo untrusted tool arguments — the judges' security posture). `Options.Dump` is the only full-payload channel: one best-effort JSONL record per attempt shaped like the executor's dump records (`{"ts","direction","attempt","data","error"}`); a host that already dumps at the caller level needs no `Options.Dump`, otherwise it wires `agent.DumpWriterFromContext(ctx)` in.

### The caller-side metadata profile

`Do` is deliberately metadata-agnostic, so the profile a structured call rides is set by the caller on the request it passes in. The profile this library documents and the in-package tests pin:

- **Caller** — anything satisfying `Caller`: `*llm.Router` (asserted by the compile-time check in `oneshot_test.go`) or an `agent.LLMCaller`, so a host passes its existing caller without an adapter.
- **Timeout** — the caller's ctx; `Do` creates no deadline of its own, and it returns early when the ctx is already done.
- **Sampling** — `Do` sets nothing. A caller that wants the model-catalog deterministic temperature sets `ChatRequest.Temperature` from `llm.DeterministicTemperature` (`0.0` default, `google`/`kimi` `1.0`, `qwen` `0.6`); sampling-field stripping for models that authoritatively cannot accept the parameter is the Router's job, not `Do`'s (see [../contracts/llm-providers.md](../contracts/llm-providers.md)).
- **Reasoning** — resolved by the caller with the model-aware `llm.ReasoningForCall(family, model, ReasoningTierOff)`: a native disable spelling when the model offers one, otherwise its cheapest enabled effort (GLM 5.3/Flash and Codex `low`; GPT-5 Pro `high`; GPT-5.2/5.4/5.5 Pro `medium`); `""` means send no reasoning field (fail-closed). `Do` never writes `ReasoningEffort`.
- **Token accounting** — a caller that owns a tracker wraps its inner caller in `llm.TrackingCaller`/`llm.NewTrackingCaller`; `Do` counts nothing itself.
- **Purpose** — `llm.CallPurposeRouting` is the purpose value this library documents for structured, decision-shaped calls.

### Call protocols covered by the package tests

`oneshot` ships no built-in call sites of its own; the behaviour below is what `oneshot_test.go` and `parse_test.go` pin, and it is the contract a new call site inherits.

| Scenario | Mechanism | Documented outcome |
| -------- | --------- | ------------------ |
| the response parses on the first attempt | any policy | the typed value, one `ok` log record, no nudge |
| one or two unparseable responses, then a parseable one | any policy | the typed value; each retry appends an assistant echo plus a `[System]` user nudge |
| three consecutive unparseable responses | `OnFailureError` (default) | an error wrapping the last parse error and naming the attempt count |
| three consecutive unparseable responses | `OnFailureFallback` | `Options.FallbackValue` with a nil error |
| three consecutive unparseable responses | `OnFailureFailSafe` | `Options.FallbackValue` with a nil error, logged at Warn |
| the nudge must vary with the failure | `Options.RetryHintFn` | a per-nudge hint rendered from the parse error, taking precedence over `RetryHint` |
| the caller's `Call` returns an error | any policy | the error returned as-is, never retried, details never logged |
| a nil response carries a nil error | any policy | treated as a parse failure and retried |
| the context is already done | any policy | the context error returned before an extra call |
| `Options.Dump` is set | any policy | one JSONL record per request and per response |

### Parser toolkit

The toolkit in `parse.go` covers, composable and mechanical:

- **`CandidateTexts` / `Text`** — response text fields in extraction priority order `Message.Content` → `Message.ReasoningContent` (DeepSeek-style) → `Reasoning` (OpenAI Responses API), covering models that put the answer in a reasoning field and leave `Content` empty; `Text` additionally strips a wrapping code fence (`StripFence`) and one conversational preamble (`StripReasoningPrefix`: "Sure, ", "Here's the commit message: ", …).
- **`ParseJSON[T]`** — runs `llm.ExtractJSON` per candidate field (recovering fenced blocks and JSON embedded in prose) and decodes the first clean field; `oneshot.ErrNoJSON` when there is nothing to decode.
- **`KeyLineParser` / `ParseKeyLines`** — KEY: value (or `KEY = value`) lines tolerating markdown decoration: `**VERDICT:**`, list markers, blockquotes, fence remnants, lowercase keys; key matching is case-insensitive with "extends" semantics (`reason` also matches `REASONING:`).
- **`SplitInline`** — a second KEY hiding inside a value line ("VERDICT: ALLOW — REASON: safe").
- **`Marked` / `BetweenMarkers`** — sentinel-marker extraction (`### X_START` … `### X_END`) across all candidate fields.
- **`TrimEmphasis` / `Unquote`** — decorative `**emphasis**`/backticks and one layer of matching quotes around a value.

The toolkit deliberately recovers text and key/value pairs only; domain semantics (which tokens mean which verdict, what counts as a safe default) stay with the caller.

## Invariants

- `Do` never retries transport errors; the `llm.Router` owns provider-level retry policy. A nil response with a nil error is a parse failure (retryable), never a transport error.
- Exactly two corrective nudges are issued; the third consecutive parse failure is the final refusal resolved by `Options.OnFailure`.
- Nudge messages keep roles alternating, and each nudge pairs an assistant echo of the model's own failed output with a `[System]`-prefixed user message.
- `Do` never mutates the caller's request and never sets sampling/reasoning metadata — the request's metadata profile is entirely the call site's.
- Log records carry no raw model output and no provider error details; parse-error diagnostics (caller-authored) are safe to log; `Options.Dump` is the only full-payload channel and is opt-in.
- `OnFailureFailSafe` exists for typed security fallbacks only; every fail-safe substitution is logged at Warn.
- The parser toolkit is mechanical: it recovers text and key/value pairs; verdict semantics and safe defaults stay with the caller.
- Candidate-field extraction order is `Content` → `ReasoningContent` → `Reasoning`, so responses whose answer landed in a reasoning field are still recoverable.

## Configuration

No configuration file — behavior is `Options` per call. The knobs:

- `Options.OnFailure` / `Options.FallbackValue` — final-refusal behavior per call site.
- `Options.RetryHint` / `Options.RetryHintFn` — nudge feedback text (static vs parse-error-driven).
- `Options.Kind` / `Logger` / `Dump` — observability.

The metadata profile (call purpose, catalog temperature, tier-Off reasoning, caller choice, tracker wrap) is code, not config: it is the caller-side profile above, owned by the call site (and, for sampling policy, by the `llm.Router` the caller passes in).

## Extension Points

- **New call sites**: define a `Parse[T]` composed from the toolkit, choose `OnFailure`, pass `Kind`/`Logger`/`Dump`, and follow the caller-side profile — a `Caller` (`*llm.Router` or `agent.LLMCaller`), the caller's ctx timeout, `llm.CallPurposeRouting`, tier-Off reasoning, and a tracker wrap when the site owns one.
- **`RetryHintFn`** — when corrective feedback must depend on what failed (distinct hints for distinct parse errors, the underlying error quoted verbatim).
- **New toolkit helpers** — add them when a new response-decoration failure mode appears; keep them mechanical and leave domain semantics at the call site.

## Related Specs

- [../contracts/llm-providers.md](../contracts/llm-providers.md) - the LLM boundary `Do` consumes: `ChatRequest`/`ChatResponse`, `CallPurpose`, deterministic temperatures, `ReasoningForCall`/`ReasoningTier`, `TrackingCaller`
