# Subagent Profiles

> **Moved to fl1nt**: the implementation this document describes lives in the [fl1nt](https://github.com/v0lka/fl1nt) module (package `github.com/v0lka/fl1nt/agents`) since the fl1nt-extraction release window №1 (c0wrk ADR-140); sp4rk requires the published module and keeps only a temporary source-compatibility bridge for the historical spellings. **The canonical spec lives in the fl1nt spec system** since release window №3 (c0wrk [ADR-140 §8](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md), the spec split): [fl1nt/specs/domains/agents.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/agents.md). This document is retained as the sp4rk-side pointer and historical origin.

## Purpose

Discovery, parsing, and management of **Subagent Profiles** — `AGENT.md` documents that declare specialized subagent personas and tool budgets. A Subagent Profile is to a delegated subagent what a [Skill](skills.md) is to an activated skill: a named, directory-scoped declaration whose YAML frontmatter carries metadata and whose markdown body is the agent's core directive (the system prompt applied when a subagent is launched under that profile). `AgentManager` discovers profiles from configured directories, parses them, and serves their metadata/bodies. The package is intentionally self-contained — stdlib + `yaml.v3` + `log/slog` plus the leaf `sp4rk/safeio` read-hardening helper, with no engine imports beyond that leaf — and mirrors the `skills` package's Manager/Parser design.

## Key Files

- `github.com/v0lka/sp4rk/agents` — `AgentManager`, `NewAgentManager`, `Scan`, `List`, `Get`
- `github.com/v0lka/sp4rk/agents` (parsing) — `ParseAgent`, `ParseError`, `parseFrontmatter`
- `github.com/v0lka/sp4rk/agents` (types) — `Agent`, `AgentMetadata`, `AgentDescriptor`, `ToolPreference`, `ToolPreferenceWithError`, `RequiredSkills`, `ToolGroupTokens`, `NormalizeToolGroupToken`

## Core Types

```go
type AgentManager struct { /* unexported */ }

// A fully loaded Subagent Profile — metadata, directive body, and directory path.
type Agent struct {
    Metadata AgentMetadata
    Body     string // markdown body after the YAML frontmatter (the agent's core directive)
    DirPath  string // absolute path to the agent directory
}

type AgentMetadata struct {
    Name            string `yaml:"name"`                        // required
    Description     string `yaml:"description"`                 // required
    Tools           string `yaml:"tools,omitempty"`             // "all"(default) | "read-only" | comma-list of tool-group tokens
    MaxSteps        int    `yaml:"max-steps,omitempty"`         // ReAct cap; 0/absent = derive
    Model           string `yaml:"model,omitempty"`             // per-agent model override
    AllowRedelegate bool   `yaml:"allow-redelegate,omitempty"` // nested delegation (default false)
    Hidden          bool   `yaml:"hidden,omitempty"`            // hide from #-autocomplete (default false)
    Color           string `yaml:"color,omitempty"`             // UI accent color for the agent badge
    Skills          string `yaml:"skills,omitempty"`            // comma-list of skill names the subagent must have activated
}

// Lightweight discovery-time representation — what List() returns.
type AgentDescriptor struct {
    Name        string `json:"name"`
    Description string `json:"description"`
    Model       string `json:"model,omitempty"` // per-agent model override (mirrors AgentMetadata.Model)
    Hidden      bool   `json:"hidden,omitempty"`
}
```

## Flow

```
NewAgentManager(dirs []string, logger)        // dirs in priority order, highest first
  │
  ├─ Scan()                                   // clears catalog, then walks dirs in reverse
  │      priority order so higher-priority entries overwrite lower ones of the same
  │      name; an oversized AGENT.md (safeio.ErrTooLarge) is skipped at Warn
  │      ("skipped oversized agent"), an invalid AGENT.md (*ParseError) at Warn
  │      ("skipped invalid agent"), and a directory with no/unreadable AGENT.md
  │      at Debug
  │        ├─ follows directory symlinks (resolved via os.Stat)
  │        └─ ParseAgent each AGENT.md → validate → catalog (keyed by name)
  │
  ├─ List()  → []AgentDescriptor              // name + description + model + hidden flag
  └─ Get(name) → (*Agent, bool)               // full body + metadata
```

`Descriptor()` returns the lightweight `AgentDescriptor` for one agent; `List()` collects them for discovery (#-autocomplete and the "Available Subagents" UI), where hidden agents are filtered out by the consumer. `Get()` returns the full profile including hidden agents — hiding affects discovery only, never invocation.

## AGENT.md format & validation

A profile lives at `<agents-dir>/<name>/AGENT.md`. The file is YAML frontmatter (delimited by `---`) followed by a markdown body. `ParseAgent(agentMDPath, dirPath)` reads, splits, and validates it, returning a `*Agent` or a `*ParseError`. The file is read via `safeio.ReadFile` (regular files only — FIFOs/devices are refused without blocking; 10 MiB `safeio.DefaultMaxFileSize` cap): a read failure returns a wrapped error, not a `*ParseError`, while frontmatter/validation failures return `*ParseError`.

| Field | Rule |
| ----- | ---- |
| `name` | Required. Lowercase alphanumeric and hyphens, no leading/trailing hyphens (`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`). Must match the parent directory name. |
| `description` | Required (non-empty). |
| `skills` | Optional. Comma-list of skill names the subagent must have activated. Each name must match the `name` shape; an empty item, a duplicate, or an invalid name is a `ParseError`. |
| unknown keys | Silently ignored — not-yet-supported frontmatter fields (temperature/top-p, per-tool policy, mode, resources) do not break parsing. |

A profile whose `name` does not match its parent directory name is rejected. A missing opening or closing `---` frontmatter delimiter is a parse error; the `---` must be at the start of a line so that `---` inside YAML string values is not mistaken for a delimiter.

## ToolPreference

`ToolPreferenceWithError() (any, error)` is the strict translation API for the declarative `tools` field. Its result can be assigned directly to a delegation task's `tools` field (itself typed `any`), while invalid programmatic profiles fail closed:

| `tools` value | Returns | Meaning |
| ------------- | ------- | ------- |
| `""` or `"all"` (default; surrounding whitespace tolerated) | `nil`, no error | grant the full mutating toolset (resolver treats nil as all tools) |
| `"read-only"` | `"read-only"`, no error | the read-only preset — the resolver grants local-read + remote-read on top of the always-included `system` group, **no MCP** (the reference host resolves it this way) |
| comma-list of tool-group tokens (e.g. `"local-read,execute"`) | `[]string`, no error | granted capability groups (kebab-case; underscores normalize); the resolver always adds the `system` group on top. Valid tokens come from `ToolGroupTokens()` |
| unknown token, empty item, or duplicate group (after canonicalization, including mixed kebab/underscore spellings) | error | fail-closed: the token is never silently dropped — dropping every token would widen `nil` → full toolset |

AGENT.md files are validated at parse time (`validateToolsField` rejects the same shapes with a `ParseError`), so the error return matters for profiles built programmatically via the exported `Agent`/`AgentMetadata` types, which never pass through the parser. A delegating runtime propagates the error instead of applying a preference.

`ToolPreference() any` remains as a backward-compatible widening method. It delegates to `ToolPreferenceWithError` and discards the error, so an invalid programmatic field maps to `nil` (the resolver's full-toolset value). Security-sensitive and new callers always use `ToolPreferenceWithError`; the legacy method exists only to preserve the earlier exported API.

`ToolGroupTokens()` returns the accepted canonical kebab-case taxonomy, and `NormalizeToolGroupToken` trims input and canonicalizes underscore spellings before validation.

> Migration note: an earlier draft of the `tools:` field accepted comma-separated tool **names** (e.g. `edit_file,bash_exec`). That form is a `ParseError` — the field accepts group tokens only; express `edit_file,bash_exec` as `local-write,execute` (and `read_file` as `local-read`).

## RequiredSkills

`RequiredSkills() ([]string, error)` is the strict translation API for the declarative `skills` field — the list of skill names a subagent launched under this profile must have activated:

| `skills` value | Returns | Meaning |
| -------------- | ------- | ------- |
| `""` (absent or empty; surrounding whitespace tolerated) | `nil`, no error | the profile requires no particular skills (existing profiles are unaffected) |
| comma-list of skill names (e.g. `"code-review,git-conventions"`) | `[]string`, no error | the required skill names, trimmed |
| empty item (a stray comma), duplicate name, or invalid name | error | fail-closed: a typo fails the profile loudly rather than silently changing which skills the subagent gets |

Every item must match the agent-name pattern (lowercase alphanumeric with hyphens, no leading/trailing hyphens). AGENT.md files are validated at parse time (`validateSkillsField` rejects the same shapes with a `ParseError`), so an invalid profile is dropped from the catalog with a Warn instead of silently changing which skills a subagent gets; the error return matters for profiles built programmatically via the exported `Agent`/`AgentMetadata` types, which never pass through the parser. This package only parses the names — whether a named skill actually exists is resolved by the delegating runtime against its skill catalog at launch time.

## How a profile configures a subagent

When a subagent is launched under a named profile, the execution layer applies the profile's fields:

| Field | Applied as |
| ----- | ---------- |
| `Body` | the subagent's core directive / system prompt |
| `Tools` (`ToolPreferenceWithError`) | the subagent's tool-group budget; validation errors abort preference resolution rather than widening access |
| `Skills` (`RequiredSkills`) | the skill names the launched subagent must have activated; validation errors fail the profile rather than silently dropping skills |
| `MaxSteps` | the ReAct iteration cap (0/absent → derived from task complexity) |
| `Model` | forced via `agent.NewModelProviderOverrideCaller` (pins `req.Provider` + `req.Model` per call — see the router contract and [ADR-012](../decisions/012-per-request-provider-override.md)); the legacy model-only `agent.NewModelOverrideCaller` is kept and delegates with an empty provider. Carried on `AgentDescriptor.Model` for discovery-time visibility |
| `AllowRedelegate` | whether the subagent may launch further subagents |
| `Hidden` | discovery visibility only (does not affect invocation) |
| `Color` | UI badge accent (host/UI concern) |

`NewModelProviderOverrideCaller(inner LLMCaller, provider, model string)` pins `req.Provider` and/or `req.Model` on every call; each override applies independently and only when non-empty, and both empty returns `inner` unchanged, so the override applies conditionally without callers branching on it. It relies on the [LLM router contract](../contracts/llm-providers.md) that `req.Model` is only filled when empty — setting it beforehand bypasses the router's active-model selection for that caller — and that a non-empty `req.Provider` routes the call to the named configured provider (unknown name: immediate non-retryable error, zero attempts; see [ADR-012](../decisions/012-per-request-provider-override.md)). A caller whose model is pinned is immune to a mid-task `SetModel`; a provider-only pin (empty model) keeps routing to the named provider but its model keeps tracking the router's active model. `NewModelOverrideCaller(inner LLMCaller, model string)` is the legacy model-only form and never touches provider routing.

A plan step targets a profile via the `PlanStep.Agent` field (see [orchestration/planner.md](orchestration/planner.md)); the name is resolved by the execution layer (e.g. the Conductor's agent resolver).

## Invariants

- Directories are scanned in **reverse priority order** so higher-priority entries win on name collision (first occurrence / highest priority wins).
- `Scan` is idempotent (clears the catalog first); safe to call repeatedly.
- An existing `AGENT.md` that is oversized (`safeio.ErrTooLarge`) or fails parsing/validation is skipped with a Warn record; a directory without a readable `AGENT.md` is a non-agent and is skipped at Debug.
- Tool-group preferences are canonicalized and validated fail-closed by `ToolPreferenceWithError`; unknown, empty, duplicate, and mixed-preset lists return an error.
- Skill requirements are validated fail-closed by `RequiredSkills`/`validateSkillsField`; empty-item, duplicate, and invalid-name lists return an error.
- `Scan` follows directory symlinks.
- A profile's `name` must match its parent directory name.
- `List()` returns lightweight descriptors including hidden agents (the consumer filters hidden out); `Get()` returns the full profile for any name, hidden or not.
- Unknown frontmatter keys are ignored, not errors.

## Configuration

`NewAgentManager(dirs []string, logger)` takes discovery directories in priority order (highest first). A nil logger is tolerated and falls back to a default text handler. The host wires the manager and resolves profile names to profiles at execution time — the SDK's `AgentManager` only discovers/parses/serves; launching a subagent under a profile, applying its model/tools/max-steps, and enforcing `allow-redelegate` are execution-layer concerns (see [orchestration/subagents.md](orchestration/subagents.md)).

## Extension Points

- **Custom discovery**: pass a resolved directory list to `NewAgentManager`; layer multiple roots for priority overrides.
- **Additional frontmatter**: declare new fields in `AgentMetadata`; unknown keys are ignored until modeled, so profiles with not-yet-supported fields still parse.
- **Integration**: the host binds `AgentManager.Get(name)` to its delegation tool's agent resolver, mapping each profile field onto the subagent it launches.

## Related Specs

- [skills.md](skills.md) — the sibling package whose Manager/Parser design this mirrors
- [safeio.md](safeio.md) — read hardening behind AGENT.md reads
- [orchestration/subagents.md](orchestration/subagents.md) — the delegated-execution primitive a profile configures
- [orchestration/planner.md](orchestration/planner.md) — `PlanStep.Agent` targets a profile
- [../contracts/llm-providers.md](../contracts/llm-providers.md) — the model-override router contract `NewModelOverrideCaller` relies on
