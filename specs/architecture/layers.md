# Layers

## Context

sp4rk is a reusable agent-execution engine, split across **two Go modules**:

- **`github.com/v0lka/sp4rk`** — the engine: the root `Framework`, the ReAct executor, orchestration (conductor, planner, reflector, router), and the ONNX embedding subsystem.
- **`github.com/v0lka/fl1nt`** — the reusable primitive library the engine depends on (a published module required by `go.mod`): LLM providers, the tool system, memory/compaction, prompts, skills, subagent profiles, safe I/O, path/string utilities, process containment, ignore resolution, one-shot structured calls, and the security helpers.

The dependency arrow is one-directional: sp4rk imports fl1nt, never the reverse. Within sp4rk, the orchestration packages depend on `agent`, and `agent` depends on the fl1nt primitives through small interfaces. Respecting this hierarchy (across both modules) keeps each package focused and prevents the import cycles that would otherwise make the engine unmaintainable.

## Layer Diagram

```
┌──────────────────────────────────────────────────────────────────────┐
│  github.com/v0lka/sp4rk                     (engine module)          │
│                                                                       │
│  root                 Framework, Config, Execute, NewConductor,       │
│                        RunF/TaskF; owns shared infrastructure          │
│                        (llm.Router, tools.ToolRegistry, MCP gateway)   │
│    │                                                                  │
│    ▼                                                                  │
│  orchestration        Conductor, Blackboard, DAG, Checkpointer        │
│  planner              Planner (Plan/Replan/PlanContinuation)          │
│  agent/reflector      Reflector (failure analysis)                    │
│  agent/router         Router (request classification)                 │
│    │                                                                  │
│    ▼                                                                  │
│  agent                Executor loop, subagents, verify-on-edit,       │
│                        model override, watchdog (aliases fl1nt/agent) │
│  embedding            Embedder, chunker, ONNX runtime, tokenizer      │
└──────────────────────────────────┬───────────────────────────────────┘
                                   │ Go imports (sp4rk → fl1nt, never reverse)
                                   ▼
┌──────────────────────────────────────────────────────────────────────┐
│  github.com/v0lka/fl1nt                (primitive module)            │
│  agent          step/result types, executor-facing interfaces,       │
│                  Events contract, HITL, finish, checklist, tool cache │
│  llm            Router, providers (OpenAI Chat Completions, OpenAI    │
│                  Responses, Anthropic Messages, Google GenerateContent),│
│                  ModelRegistry, token counting, protocol detection    │
│  tools          ToolRegistry, Tool/ToolJudger interfaces, policy,     │
│                  symlink gate, pre-dispatch input validation          │
│  tools/builtins file/shell/search/web built-ins + websearch           │
│  tools/mcp      MCP gateway and dynamic tools                         │
│  tools/judgeprompts embedded LLM-judge system prompts (no engine dep) │
│  memory         ContextWindow, compaction strategies, Step model      │
│  prompt         Builder, SystemPromptBuilder                          │
│  skills         SkillManager, parser, resource tool                   │
│  agents         AgentManager, AGENT.md parser (Subagent Profiles)     │
│  oneshot        one-shot structured-output LLM client (over llm)      │
│  security       untrusted-content wrapping (prompt-injection defense) │
│  safeio         safe file read/write primitives (over pathutil)       │
│  appendcodec    append-safe compression codecs (gzip/zstd)            │
│  pathutil       pure path algorithmic primitives                      │
│  strutil        pure string utilities                                 │
│  sysproc        HideConsole, KillTree, process groups, Job Objects    │
│  ignore         multi-root .gitignore/.aiignore resolver              │
│  llmbudget      adaptive LLM request budgets (transport primitive)    │
│  llmtls         per-provider TLS pinning (transport primitive)        │
│  proxy          HTTP proxy resolution (transport primitive)           │
└──────────────────────────────────────────────────────────────────────┘
```

## Import Rules

The first table lists the packages of **this** module (their exact non-test import edges); the second lists the fl1nt primitives the engine consumes.

### sp4rk packages

| Package            | May Import                                                                                                        | Must NOT Import                              |
| ------------------ | ----------------------------------------------------------------------------------------------------------------- | -------------------------------------------- |
| root `sp4rk`       | `sp4rk/agent`, `sp4rk/agent/reflector`, `sp4rk/orchestration`, `sp4rk/planner`, `fl1nt/llm`, `fl1nt/memory`, `fl1nt/skills`, `fl1nt/tools`, `fl1nt/tools/builtins`, `fl1nt/tools/mcp` | `sp4rk/agent/router`, host code |
| `orchestration`    | `sp4rk/agent`, `fl1nt/appendcodec`, `fl1nt/llm`, `fl1nt/skills`, `fl1nt/strutil`, `fl1nt/tools`                  | `sp4rk/planner`, root                         |
| `planner`          | `sp4rk/agent`, `sp4rk/orchestration`, `fl1nt/llm`, `fl1nt/oneshot`, `fl1nt/prompt`, `fl1nt/skills`, `fl1nt/strutil`, `fl1nt/tools` | root                          |
| `agent`            | `fl1nt/agent`, `fl1nt/llm`, `fl1nt/strutil`, `fl1nt/tools`                                                       | `sp4rk/orchestration`, `sp4rk/planner`, `sp4rk/agent/router`, root |
| `agent/reflector`  | `sp4rk/agent`, `sp4rk/orchestration`, `fl1nt/llm`, `fl1nt/oneshot`, `fl1nt/prompt`, `fl1nt/security`, `fl1nt/tools` | `sp4rk/planner`, root                         |
| `agent/router`     | `sp4rk/agent`, `fl1nt/llm`, `fl1nt/oneshot`, `fl1nt/prompt`, `fl1nt/tools`                                       | `sp4rk/orchestration`, `sp4rk/planner`, root  |
| `embedding`        | `fl1nt/sysproc` + external libs (ONNX Runtime, tokenizer, chromem-go)                                             | every other engine package                    |
| `internal/*`       | standard library only (build/test infrastructure, not importable downstream)                                      | —                                            |

### fl1nt primitive packages (consumed by sp4rk)

| Package                    | May Import                                                                                  | Must NOT Import                          |
| -------------------------- | ------------------------------------------------------------------------------------------- | ---------------------------------------- |
| `llm`                      | `fl1nt/security`, `fl1nt/strutil` + external libs                                           | `fl1nt/agent`, `fl1nt/memory`, `fl1nt/tools`, `fl1nt/skills`, `sp4rk/*` |
| `tools`                    | `fl1nt/llm`, `fl1nt/memory` (the `ToolErrorKind`/`ToolResult` model), `fl1nt/pathutil`, `fl1nt/sysproc`, `flowsh/*` + stdlib | `fl1nt/agent`, `fl1nt/skills`, `sp4rk/*` |
| `tools/builtins`           | `fl1nt/agent` (meta-tool context types), `fl1nt/llm`, `fl1nt/pathutil`, `fl1nt/safeio`, `fl1nt/strutil`, `fl1nt/sysproc`, `fl1nt/tools` | `sp4rk/*` |
| `tools/builtins/websearch` | `fl1nt/tools`, `fl1nt/tools/builtins`                                                       | `fl1nt/agent`, `sp4rk/*`                 |
| `tools/mcp`                | `fl1nt/llm`, `fl1nt/sysproc`, `fl1nt/tools`, `fl1nt/tools/builtins`                          | `sp4rk/*`                                |
| `memory`                   | `fl1nt/llm`, `fl1nt/prompt`, `fl1nt/security`, `fl1nt/strutil`                              | `fl1nt/agent`, `fl1nt/tools`, `sp4rk/*`  |
| `agent`                    | `fl1nt/llm`, `fl1nt/memory`, `fl1nt/tools`                                                  | `sp4rk/*`                                |
| `skills`                   | `fl1nt/pathutil`, `fl1nt/safeio`, `fl1nt/tools`                                             | `fl1nt/agent`, `sp4rk/*`                 |
| `agents`                   | `fl1nt/safeio` + stdlib/YAML only                                                           | `fl1nt/tools`, `fl1nt/agent`, `sp4rk/*`  |
| `oneshot`                  | `fl1nt/llm` + stdlib only                                                                   | `sp4rk/*`                                |
| `ignore`                   | `fl1nt/pathutil`, `fl1nt/safeio`, doublestar                                                | `fl1nt/tools`, `sp4rk/*`                 |
| `appendcodec`              | `fl1nt/safeio`, gzip/zstd                                                                   | `sp4rk/*`                                |
| `safeio`                   | `fl1nt/pathutil` + stdlib only                                                              | `sp4rk/*`                                |
| `prompt`, `security`, `pathutil`, `strutil`, `sysproc`, `llmbudget`, `llmtls`, `proxy`, `tools/judgeprompts` | leaves / near-leaves only                    | any engine package                       |

> **Module boundary.** sp4rk is a standalone engine module. It cannot import any host-application package — an embedding application imports sp4rk, never the reverse. fl1nt is a standalone primitive module; it never imports sp4rk. These prohibitions are enforced by convention and by the import cycles they would otherwise create.

> **Leaf discipline.** `llm` and `tools` are intentionally near-leaf dependencies. They depend on each other (`tools` → `llm`) and on pure utilities/leaves (`security`, `pathutil`, `strutil`, `sysproc`). Keeping them free of orchestration and agent concerns is what lets the `Executor` consume them through small interfaces without dragging in the whole engine.

> **Intentional upward edge (within fl1nt).** `tools/builtins` imports `fl1nt/agent` because its meta-tool builtins — facts, checklist, workspace, tool-result-read, and attachments — need agent context types. No cycle arises because core `fl1nt/tools` does not import `fl1nt/tools/builtins` (and `fl1nt/agent` does not import `tools/builtins`). `fl1nt/agent` imports `fl1nt/memory` and `fl1nt/tools`; `fl1nt/memory` imports neither `agent` nor `tools`.

## Layer Responsibilities

### Root — Entry Point & Shared Infrastructure

The root package (`github.com/v0lka/sp4rk`) owns the `Framework`: a container that constructs and reuses shared infrastructure (the `llm.Router`, the `tools.ToolRegistry`, the MCP gateway, the tool-result cache — all fl1nt types) and produces conductors. `Framework.Execute` is the convenience path that spins up a `Conductor` and a per-task blackboard (a `CheckpointedBlackboard` when a `Checkpointer` is configured, else a `MapBlackboard`); `Framework.NewConductor` builds a reusable conductor for repeated use. `Config` is the single point where a host application wires its callbacks (confirm function, HITL handler, model selection; lifecycle events are supplied per run, not through `Config`). `RunF` is the fluent counterpart of `Framework.Execute` — a single ReAct loop configured declaratively through `RunBuilder` — and `TaskF`/`TaskBuilder` drive the Plan&Execute pipeline.

### Orchestration Layer (sp4rk)

- **`orchestration`** — provides the Plan&Execute primitives. The `Conductor` runs a single task step end-to-end as **one `Executor.Run`**: it resolves model metadata, builds a `ContextManager` and an `Executor`, runs the ReAct loop once, and maps the `ExecutorResult` onto an `ExecutionStatus`. The `Conductor` itself does **not** drive the multi-step Plan&Execute cycle — that coordination (planning, per-step `Conductor.Run` invocation, reflection, replan) is owned by the root `TaskBuilder` (see ADR-005). The package also holds the `Blackboard` (thread-safe shared task state), the `Plan`/`PlanStep` DAG types, the `Checkpointer` for persistence, `StepDumpTracker` for trajectory dumps, and `CheckpointedBlackboard`/`RestoreBlackboard` for state recovery.
- **`planner`** — `Planner.Plan` generates a `Plan` (a DAG of `PlanStep` values with summaries, descriptions, `DependsOn` dependencies, parallelism hints, estimated tools, and optional agent profiles); `Replan`/`PlanContinuation` regenerate plans accounting for completed steps and failures.
- **`agent/reflector`** — `Reflector.Reflect` analyzes an execution trajectory and prior reflections, then returns a `Reflection` with root cause, hypotheses, and a suggested action: `retry`, `replan`, or `abort`.
- **`agent/router`** — `Router.Route` classifies a user request with a single LLM call into `Domain` (`code`/`research`/`general`/`mixed`), `Complexity` (1–5), matched skills, optionally matched tools (semantic tool selection, opt-in via `SetToolMatching`), and a needs-clarification flag. The decision drives compaction strategy selection and planner mode.

### Agent Layer (sp4rk `agent` + fl1nt `agent`)

The ReAct loop, subagents, verify-on-edit, model-override callers, and the tool watchdog live in **`sp4rk/agent`** (`agent/executor.go`, `agent/executor_run.go`, `agent/subagent.go`, `agent/verify_on_edit.go`, `agent/llm_model_override.go`, `agent/tool_watchdog.go`). The type and interface half of the agent surface — the `Step`/`ExecutorResult`/`SubAgentResult` types, the executor-facing interfaces (`LLMCaller`, `ToolExecutor`, `ContextManager`), the `Events` contract, `HITLHandler`, `FinishTool`, the checklist parser, the tool cache, and the pause/timeout sentinels — lives in **`fl1nt/agent`** and is re-exported through `github.com/v0lka/sp4rk/agent/fl1nt.go` as a temporary strangler bridge (the historical `agent.*` spellings).

The `Executor` runs the ReAct loop (Reason → Act → Observe). Each iteration is a `Step` capturing the model's thought, the tool call, the observation, error/untrusted flags, images, and token usage. The executor manages the step budget, circuit breakers (consecutive identical calls, parse errors, truncation, fruitless results), the tool-result cache, and the `&lt;untrusted-content>` trust flag. `RunSubAgent` launches a separate executor on its own goroutine with its own `ContextManager` for parallel plan steps. The `FinishTool` signals task completion; the `Events` interface streams lifecycle events (`StepStart`, `Thought`, `ToolCall`, `ToolResult`, `ToolResultWithKind`/`ToolResultWithImages`, `AssistantChunk`, `SubAgentLaunch`, `ContextCompaction`, `Finishing`, etc.); `HITLHandler` provides human-in-the-loop hooks.

**Embedding** (`sp4rk/embedding`) — `Embedder` over ONNX Runtime; `chunker` for text segmentation; tokenizer. Thread-safe. It depends only on `fl1nt/sysproc` plus external libraries; it is not part of the engine's request path.

### Primitive Layer (fl1nt)

**`llm`** — provider abstraction. The `Router` routes a `ChatRequest` to the active provider/model under a `sync.RWMutex`. Providers implement OpenAI Chat Completions, OpenAI Responses API, Anthropic Messages, and Google GenerateContent. `ModelRegistry` catalogs models with metadata; token counting estimates usage.

**`tools`** — the `ToolRegistry` holds and executes tools. Defines the `Tool` interface, the `ToolPolicy` enum, the optional `ToolJudger` interface, `ConfirmFunc`/`ConfirmationRequest`/`ConfirmationResponse` for the confirmation flow, the symlink gate, and pre-dispatch input validation. The LLM-backed safety judge is **host material**: the library ships the `ToolJudger` contract and the embedded prompt templates (`fl1nt/tools/judgeprompts`), not a judge implementation. `tools/builtins` ships file, shell (`bash_exec`/`posh_exec`), search (`ripgrep`, `glob`), web, and agent-infrastructure tools. `tools/mcp` proxies external MCP servers and exposes their tools dynamically.

### Supporting Packages (fl1nt)

- **`memory`** — `ContextWindow` manages the LLM context window (`BuildPrompt`, `AddStep`, `Compact`, `CheckFill`). Compaction strategies: sliding window, summarization, hierarchical. Applies the `&lt;untrusted-content>` wrapping at prompt-build time when `InjectionDefenseEnabled` is set.
- **`prompt`** — `Builder` and `SystemPromptBuilder` compose system prompts from segments; sampling helpers. No engine-internal imports.
- **`skills`** — `SkillManager` scans and activates skills; the resource tool reads skill files. Imports `tools`, `pathutil`, and `safeio` only.
- **`agents`** — `AgentManager` discovers and parses **Subagent Profiles** (`AGENT.md` files declaring specialized subagent personas and tool budgets). Mirrors the `skills` Manager/Parser design but is self-contained: the Go standard library plus `gopkg.in/yaml.v3`, `log/slog`, and the engine's own `safeio` file-read primitive — no coupling to `tools`/`agent`/`orchestration`. A profile's body is the core directive applied when a subagent is launched under it; `PlanStep.Agent` targets a profile by name, resolved by the execution layer.
- **`security`** — prompt-injection defense primitives: `UntrustedTag`, `WrapUntrustedContent`, `StripUntrustedTags`.
- **`pathutil`** — pure path algorithmic primitives (containment checks, component splitting, prefix resolution). Zero engine-specific knowledge; usable from any layer.
- **`strutil`** — pure string utilities.
- **`sysproc`** — child-process console-window suppression (`HideConsole`) and process-tree containment (`AssignKillOnCloseJob`) for the SDK's spawned helper processes. On Windows `HideConsole` OR-edits `CREATE_NO_WINDOW` (0x08000000) into the child's `SysProcAttr.CreationFlags`, preventing a console window from flashing or staying open when a GUI-subsystem host spawns `posh_exec`/`ripgrep`, version probes (`envinfo`), the embedding package's `nvidia-smi` probes, or stdio MCP servers; on other platforms it is a no-op so callers apply it unconditionally without their own build tags. `AssignKillOnCloseJob` places a started process — and its descendant tree — into a kill-on-close Windows Job Object so that orphaned grandchildren (e.g. a browser and its console window launched by `posh_exec`'s PowerShell) cannot outlive the host; it requires Windows 8+ and is the complement to `HideConsole` (hide the window AND guarantee cleanup). On Unix-likes, `SetProcessGroup` (places a spawned child in its own process group at creation; no-op on Windows) plus `KillTree` (force-kills the child and its whole process group — the last-resort reaper for a child that ignores graceful shutdown) provide the analogous containment; `tools/mcp` applies both to stdio MCP server children so a launcher (`npx`, `pnpm dlx`, …) and the server it spawns die together. `HideConsole` imports only the Go standard library (`os/exec`, `syscall` under the `windows` build tag); `AssignKillOnCloseJob` additionally requires `golang.org/x/sys/windows`, confined to a `//go:build windows` file.
- **`ignore`** — multi-root `.gitignore`/`.aiignore` resolver. `Resolver` (single root) and `Multi` (multi-root) walk a root once, collecting ignore files from the root and every nested directory, and answer whether an absolute path is ignored. Each compiled pattern records its source ignore file (`.gitignore` or `.aiignore`), so `IgnoredByAIIgnore` — on both `Resolver` and `Multi` — reports verdicts sourced exclusively from `.aiignore` rules, excluding `.gitignore` rules. This serves a caller that already obtains a `.gitignore` verdict from git itself, which honours negation and the global gitignore the resolver does not: layering only `.aiignore` rules on top preserves git's un-ignore semantics (an OR-merge). `IgnoredByAIIgnore` is a separate capability, not part of the `IgnoreChecker` interface. Both `Resolver` and `Multi` satisfy `IgnoreChecker`, which the `tools` package defines itself (so `tools` never imports `ignore`); the host wires `ignore.Multi` into tool context via `tools.WithIgnoreChecker`, and `glob`/`ripgrep` consult it. `NewMulti` builds a `Multi` from roots and fails the whole workspace on any load error; `NewMultiFromResolvers` wraps pre-built resolvers without re-walking, for per-root error handling (skip a vanished or unreadable root instead of failing), and stores a filtered copy of the resolver slice (nil entries are silently dropped; returns `nil` when every entry is nil). `load()` prunes any ignored directory, so a nested `.aiignore` beneath a directory ignored only by `.gitignore` is never collected — a safe false negative for the OR-merge consumer, since git covers those paths. Negation patterns are unsupported (silently skipped). Imports `pathutil`, `safeio`, and an external glob library only.
- **`oneshot`** — the engine's single client for one-shot, structured-output LLM calls: send a request, parse the response into a typed value, and when the response is unparseable re-ask the model with a corrective nudge (exactly two nudges; the third consecutive failure is a final refusal resolved by `Options.OnFailure`). Imports only `llm` and the standard library, so any layer can use it. See [oneshot.md](../domains/oneshot.md).
- **`safeio`** — hardened, non-blocking filesystem opens and safe writes: a path is opened only after (or while) confirming it is a regular file, so a FIFO, socket, or device planted at an open path can never block the caller. Builds on `pathutil`. See [safeio.md](../domains/safeio.md).
- **`appendcodec`**, **`llmbudget`**, **`llmtls`**, **`proxy`** — transport and logging primitives (append-safe compressed logs; adaptive LLM request budgets; per-provider TLS pinning; HTTP proxy resolution). Consumed by the engine's dependency chain where needed (`orchestration` uses `appendcodec` for trajectory dumps).

## Key Boundary Packages

| Boundary                | Gateway                                  | Role                                                                   |
| ----------------------- | ---------------------------------------- | ---------------------------------------------------------------------- |
| host → engine           | `github.com/v0lka/sp4rk` root `Framework` | Constructs the engine; host wires callbacks via `Config`               |
| engine → primitives     | `github.com/v0lka/fl1nt`                 | The published primitive module; sp4rk imports it, never the reverse    |
| orchestration → agent   | `orchestration.Conductor`                | Creates an `Executor` per plan step and drives the ReAct loop          |
| agent → primitives      | `agent.Executor` via `LLMCaller`/`ToolExecutor` | Consumes `llm` and `tools` through small interfaces, not concrete types |
| context build → defense | `memory.ContextWindow`                   | Calls `security.WrapUntrustedContent` for untrusted tool output         |

## Invariants

- sp4rk has zero knowledge of any host-application concept; it is engine-generic.
- Import direction is strictly downward: sp4rk engine packages → fl1nt primitives. **fl1nt never imports sp4rk.**
- Within sp4rk: `orchestration` → `agent`; `planner` → `orchestration`/`agent`; the root may import all engine packages. No engine package imports `planner` except the root.
- `llm` never imports `agent`, `memory`, `tools`, `orchestration`, or `planner`.
- `tools` never imports `agent`, `orchestration`, or `planner`. Its `tools → memory` edge is intentional: the `ToolErrorKind`/`ToolResult` model lives in `fl1nt/memory`.
- `memory` never imports `agent` or `tools`; the agent → memory direction is the only one between them.
- `pathutil` and `strutil` are pure-logic leaves with no engine imports.
- `sysproc.HideConsole` is applied to every `exec.Cmd` the SDK spawns that is not an interactive pseudo-terminal session, so GUI-subsystem host applications never flash or leave open a console window for `posh_exec`, `ripgrep`, env-info version probes, the embedding package's `nvidia-smi` probes, or stdio MCP servers.
- `tools` never imports `ignore`; both packages define an `Ignored(absPath, isDir) bool` method/`IgnoreChecker` interface, and `ignore.Resolver`/`ignore.Multi` satisfy `tools.IgnoreChecker` structurally. The host (not the engine) wires the resolver into tool context.
- The host application imports sp4rk; sp4rk never imports the host application.
- The `Executor` consumes `llm` and `tools` only through the `LLMCaller`, `ToolExecutor`, and `ContextManager` interfaces, not concrete types.

## Anti-Patterns

- Importing `sp4rk` from any `fl1nt` package — inverts the module boundary and creates a cycle at the module level.
- Importing an orchestration package (`orchestration`, `planner`) from `agent` or a primitive package — breaks the downward-only rule and creates cycles.
- Making `memory` import `agent` — the real direction is `agent` → `memory`; the reverse would cycle.
- Adding host-application-specific behavior (session persistence, UI events, workspace policy) into an sp4rk package — these belong in the embedding application.
- Reaching for concrete `llm.Router` or `tools.ToolRegistry` types from the `Executor` instead of the small interfaces (`LLMCaller`, `ToolExecutor`).
- Giving `pathutil` or `strutil` any engine-specific knowledge — they must stay pure and reusable.

## Related Specs

- [data-flow.md](data-flow.md) - How a request travels through these layers
- [security-model.md](security-model.md) - Tool policies and prompt-injection defense at the engine boundary
- [../contracts/agent-execution.md](../contracts/agent-execution.md) - What a host application must provide
