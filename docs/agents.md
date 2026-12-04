# Subagent Profiles in the Execution Layer

> **Moved to fl1nt.** Discovery, parsing, the `AGENT.md` format and the metadata API are documented in the fl1nt documentation set: [fl1nt/docs/agents.md](https://github.com/v0lka/fl1nt/blob/main/docs/agents.md). The `agents` package is part of `github.com/v0lka/fl1nt`.

What stays here is how a profile is applied when a subagent is actually launched.

## How a profile configures a subagent

When a subagent is launched under a named profile, the execution layer resolves the profile and applies its fields to the launched subagent:

| Profile field | Applied to the subagent as |
| --- | --- |
| `Body` | the subagent's core directive / system prompt (replaces the generic orchestrator default) |
| `Tools` (`ToolPreferenceWithError`) | the subagent's tool budget |
| `MaxSteps` | the ReAct iteration cap (0/absent → derived from task complexity) |
| `Model` | forced via `agent.NewModelProviderOverrideCaller` (pins `req.Provider` + `req.Model` per call — see the [LLM provider contract](https://github.com/v0lka/fl1nt/blob/main/docs/llm-providers.md) and [ADR-012](../specs/decisions/012-per-request-provider-override.md)); the legacy model-only `agent.NewModelOverrideCaller` is kept and delegates with an empty provider. Carried on `AgentDescriptor.Model` for discovery-time visibility |
| `AllowRedelegate` | whether the subagent may launch further subagents |
| `Hidden` | discovery visibility only (never blocks invocation) |
| `Color` | UI badge accent (host/UI concern) |

### Forcing a per-agent provider and model

`Model` is applied by wrapping the LLM caller so every call pins `req.Provider` and/or `req.Model` before the router resolves them:

```go
// agent.NewModelProviderOverrideCaller wraps an LLMCaller so each Call pins
// req.Provider and req.Model (each applies only when non-empty). The provider
// is a host-side routing decision (ADR-012) — profiles carry only model:.
caller := agent.NewModelProviderOverrideCaller(router, "openai_compatible", agentProfile.Model)
```

`NewModelProviderOverrideCaller(inner LLMCaller, provider, model string)` pins `req.Provider` and/or `req.Model` on every call; each override applies independently and only when non-empty, and both empty returns `inner` unchanged, so the override applies conditionally without callers branching on it. It relies on the [LLM router contract](https://github.com/v0lka/fl1nt/blob/main/docs/llm-providers.md) that `req.Model` is only filled when empty — setting it beforehand bypasses the router's active-model selection for that caller — and that a non-empty `req.Provider` routes the call to the named configured provider (unknown name: immediate non-retryable error, zero attempts; see [ADR-012](../specs/decisions/012-per-request-provider-override.md)). A caller whose model is pinned is immune to a mid-task `SetModel`; a provider-only pin (empty model) keeps routing to the named provider but its model keeps tracking the router's active model. `NewModelOverrideCaller(inner LLMCaller, model string)` is the legacy model-only form and never touches provider routing.

## Targeting a profile from a plan step

A plan step targets a profile via the `PlanStep.Agent` field (see [Planner](planner.md)). When non-empty, the step runs with that profile's system prompt, tools, max-steps, and model instead of the generic orchestrator defaults. The name is resolved by the **host's** execution layer — the SDK ships no resolver, and `orchestration.Conductor` passes `PlanStep.Agent` through untouched. `Agent` round-trips through JSON so a declared plan survives blackboard persistence and task continuation.

`Agent` and the existing `Profile` field are independent: `Profile` is typed `any` on `PlanStep` (it deserializes as `map[string]any`, and consumers convert it to a domain-specific profile such as `*planner.AgentProfile`) and carries inline step-level configuration on the plan object itself, while `Agent` targets a named, externally-declared profile by directory name.

