# sp4rk Agent SDK

> [!WARNING]
> **Early Alpha Stage** — This project is under active development and not yet stable.
> Features, APIs, and internal parts may change without notice.
> Use at your own risk. Do not rely on it for production or critical workflows.

A Go framework for building AI agent systems with **Plan & Execute orchestration**, tool integration, and multi-provider LLM support.

The SDK gives you an engine-grade foundation for agents that reason, act, and self-correct: a ReAct execution loop with cooperative pause, live user steering, resumable interjections, and optional verify-on-edit; a DAG-based planner; a reflector for failure analysis; purpose-aware multi-provider LLM routing; a thread-safe capability-grouped tool registry; Model Context Protocol (MCP) integration; context-window management with automatic compaction; human-in-the-loop hooks; structured event streaming; skill discovery; ONNX-based local embeddings; and prompt-injection defenses.

It is a standalone library with no opinion about your UI, storage, or deployment — wire it into a CLI, a desktop app, a server, or a test harness.

## Features

- **Multi-provider LLM routing** — Anthropic, OpenAI Chat Completions, OpenAI Responses, and Google generateContent behind a single `Router`. Purpose-aware sampling applies vendor presets to executor calls and deterministic profiles to routing, compaction, and summarization; provider adapters omit unsupported controls.
- **Custom & built-in tools** — implement the `tools.Tool` interface or use the bundled file, shell, search, web, and vector-search tools. Every tool declares a capability group used for fail-closed toolset selection and host policy; a thread-safe `ToolRegistry` holds them all.
- **MCP integration** — connect to stdio- or HTTP-based Model Context Protocol servers; their tools are discovered and proxied into the same registry as your built-ins.
- **Plan & Execute orchestration with DAG** — a `Planner` generates a directed-acyclic-graph of steps with dependencies and parallelism hints; a `Conductor` executes each step as its own ReAct loop, supports cooperative pause/resume, and can deliver one-shot resume interjections.
- **Reflector for self-correction** — when a step fails, a `Reflector` analyzes the trajectory and produces a structured reflection that drives retry or replan decisions.
- **Context window management with compaction** — a `ContextWindow` tracks fill percentage and triggers predictive, warning, or emergency compaction via sliding-window, summary, or hierarchical strategies. Tool-output pruning and history mutation keep replay cost bounded.
- **Human-in-the-loop and mechanical verification** — a `HITLHandler` intercepts tool calls for confirmation or modification and decides what happens when the step budget is reached. Optional verify-on-edit runs a trusted `EditVerifyRunner` once after each response group containing successful file edits.
- **Event streaming** — an `Events` interface streams every lifecycle event (thoughts, tool calls, results, context fill, compaction, sub-agent launches) for live observability.
- **Skill discovery** — a `SkillManager` discovers and parses Agent Skills (agentskills.io specification) from priority-ordered directories and exposes lightweight descriptors for routing.
- **Subagent Profiles** — an `AgentManager` discovers and parses `AGENT.md` profiles (specialized subagent personas and tool budgets) and serves their directive bodies; a `PlanStep.Agent` targets a named profile whose prompt/tools/max-steps/model are applied to the subagent executing that step.
- **ONNX embeddings** — a local `Embedder` runs jina-embeddings-v2-small-en through ONNX Runtime for vector search without external API calls.
- **Prompt injection defense** — untrusted tool output (web, MCP, filesystem) can be wrapped in `<untrusted-content>` boundary tags and sanitized before entering LLM context. The wrap is a `ContextWindow` opt-in (`InjectionDefenseEnabled`) that the framework does not set — see [Security](security.md).

- **Tool execution-context intelligence** — the per-tool `ToolJudger` heuristic and the fail-closed confirmation funnel gate mutating calls; `JudgeSeverity` keeps a strict, host-owned judge from auto-resolving hard findings such as blacklist, SSRF, or unassessable-input violations, while file-coherence and symlink checks protect session scope. The LLM-backed judge itself is host material, not SDK code. See [Tool Safety & Execution Context](tool-safety.md).

## Quick start

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/v0lka/sp4rk"
	"github.com/v0lka/sp4rk/agent"
	"github.com/v0lka/fl1nt/llm"
)

func main() {
	// 1. Create the Framework with a single Anthropic provider.
	fw, err := sp4rk.New(sp4rk.Config{
		LLM: sp4rk.LLMConfig{
			Providers: []llm.ProviderEntry{{
				Name:         "anthropic",
				ProviderType: "anthropic",
				APIKey:       os.Getenv("ANTHROPIC_API_KEY"),
				Models:       []string{"claude-sonnet-4-5"},
			}},
		},
	})
	if err != nil {
		log.Fatalf("failed to create framework: %v", err)
	}
	defer func() { _ = fw.Shutdown() }()

	// 2. Register the finish tool so it shows up in registry listings and
	//    descriptors. Completion does not depend on this: the executor appends
	//    the finish definition to every LLM request when absent and intercepts
	//    a finish call by name before dispatching to the registry.
	fw.ToolRegistry().Register(agent.NewFinishTool())

	// 3. Define a system prompt factory.
	systemPrompt := func(_ context.Context, _ string, _ llm.ModelMetadata) string {
		return "You are a helpful assistant. Answer concisely. " +
			"When you have a final answer, call the finish tool with it."
	}

	// 4. Execute a single user message.
	result, err := fw.Execute(
		context.Background(),
		systemPrompt,
		&agent.NoopEvents{}, // no event handling
		"What is the capital of France?",
	)
	if err != nil {
		log.Fatalf("execution failed: %v", err)
	}

	fmt.Println("Status:", result.Status)
	fmt.Println("Output:", result.Output)
}
```

Set an API key and run:

```bash
export ANTHROPIC_API_KEY="sk-ant-..."
go run main.go
```

## Table of contents

### Engine guides (this repository)

| Document | Description |
| --- | --- |
| [getting-started.md](getting-started.md) | Installation, configuration reference, and your first agent |
| [architecture.md](architecture.md) | Layered design, package relationships, data flow, and the ReAct loop |
| [fluent-api.md](fluent-api.md) | Fluent API in the root `sp4rk` package — method-chain builders, the `F` postfix, before/after, escape hatches |
| [agent-executor.md](agent-executor.md) | The `Executor`, ReAct lifecycle, cooperative pause/live steering, verify-on-edit, and circuit breakers |
| [subagents.md](subagents.md) | Parallel execution with subagent goroutines and trajectory capture |
| [orchestration.md](orchestration.md) | The `Conductor`, blackboard, pause/resume checkpoints, interjections, and single-task execution |
| [planner.md](planner.md) | DAG plan generation, step profiles, and replanning |
| [reflector.md](reflector.md) | Failure analysis and self-correction reflections |
| [embedding.md](embedding.md) | ONNX-based local embeddings and vector search |
| [events.md](events.md) | The orchestration-level extension of the event contract |
| [hitl.md](hitl.md) | Wiring a human-in-the-loop handler into a framework run |
| [agents.md](agents.md) | Applying a Subagent Profile when a subagent is launched |
| [mcp-integration.md](mcp-integration.md) | How the framework starts and stops the MCP gateway |

### fl1nt primitive guides (external)

These guides describe packages that live in the [`github.com/v0lka/fl1nt`](https://github.com/v0lka/fl1nt) module. The canonical copies are in fl1nt's documentation set. Where this repository still has a local page, it is a pointer retained so existing links resolve; the guides with no local page link straight to fl1nt.

| Document | Description |
| --- | --- |
| [llm-providers.md](llm-providers.md) → [fl1nt](https://github.com/v0lka/fl1nt/blob/main/docs/llm-providers.md) | Multi-provider routing, purpose-aware sampling, model registry, provider configuration |
| [tools.md](tools.md) → [fl1nt](https://github.com/v0lka/fl1nt/blob/main/docs/tools.md) | The `Tool` interface, capability groups, `ToolRegistry`, built-in tools, custom tools |
| [tool-safety.md](tool-safety.md) → [fl1nt](https://github.com/v0lka/fl1nt/blob/main/docs/tool-safety.md) | Advisory/strict `ToolJudge`, severity, judge reason codes, file coherence, symlink detection |
| [utilities.md](utilities.md) → [fl1nt](https://github.com/v0lka/fl1nt/blob/main/docs/utilities.md) | `pathutil`, `safeio`, `strutil`, `sysproc`, `ignore`, `appendcodec` |
| [memory.md](memory.md) → [fl1nt](https://github.com/v0lka/fl1nt/blob/main/docs/memory.md) | Context window management, compaction strategies, pruning |
| [prompt-building.md](prompt-building.md) → [fl1nt](https://github.com/v0lka/fl1nt/blob/main/docs/prompt-building.md) | The prompt `Builder`, cache breaks, substitutions |
| [skills.md](skills.md) → [fl1nt](https://github.com/v0lka/fl1nt/blob/main/docs/skills.md) | Skill discovery, parsing, and routing |
| [security.md](security.md) → [fl1nt](https://github.com/v0lka/fl1nt/blob/main/docs/security.md) | Prompt injection defense and untrusted-content wrapping |
| [fl1nt: agent.md](https://github.com/v0lka/fl1nt/blob/main/docs/agent.md) | The shared agent-loop vocabulary: `Step`, result types, loop-facing interfaces, `finish`, sentinels, circuit-breaker/truncation defaults, tool-result cache, context plumbing |
| [fl1nt: oneshot.md](https://github.com/v0lka/fl1nt/blob/main/docs/oneshot.md) | One-shot structured calls: the nudge ladder, failure policies, the parser toolkit |
| [fl1nt: llmbudget.md](https://github.com/v0lka/fl1nt/blob/main/docs/llmbudget.md) | Adaptive per-model request budgets: classes, estimator, escalation, the budget `RoundTripper` |
| [fl1nt: llmtls.md](https://github.com/v0lka/fl1nt/blob/main/docs/llmtls.md) | Per-provider TLS pinning: SPKI pins, proxy-wins, resolver table, fingerprint probing |
| [fl1nt: proxy.md](https://github.com/v0lka/fl1nt/blob/main/docs/proxy.md) | HTTP proxy infrastructure: transport composition, bypass matcher, CA trust, env export |
| [fl1nt: judgeprompts.md](https://github.com/v0lka/fl1nt/blob/main/docs/judgeprompts.md) | The embedded judge system prompts and how a judge is composed from them |

## Package map

**Extraction note.** Rows prefixed `fl1nt/…` are packages of the `github.com/v0lka/fl1nt` module, not of this one: sp4rk requires the published module and re-exports only historical spellings. Rows prefixed `…/` are sp4rk's own engine packages. The same split is stated in [AGENTS.md](../AGENTS.md).


| Package | Purpose |
| --- | --- |
| `github.com/v0lka/sp4rk` | Top-level `Framework`, `Config`, `New`, `Execute`, `NewConductor`, `Shutdown`; fluent builders `NewF`/`RunF`/`TaskF` + option/tool/MCP helpers (recommended entry point) |
| `…/agent` | ReAct `Executor` loop, cooperative pause/live-message hooks, verify-on-edit, resumable interjections, `Events`, `HITLHandler`, `FinishTool`, `RunSubAgent`, tool-result cache |
| `…/agent/reflector` | `Reflector` for execution failure analysis and self-correction |
| `…/agent/router` | `Router` that classifies requests by domain, complexity, and matched skills (optional semantic tool matching) |
| `fl1nt/…/llm` | `Router`, `Provider`, `ProviderEntry`, `CallPurpose`/`SamplingDefaults`, `ModelRegistry`, token counting, Anthropic/OpenAI/Google protocol adapters |
| `fl1nt/…/oneshot` | One-shot structured-output LLM calls with a parse-failure retry loop (`Do[T]`, `Options[T]`, `OnFailurePolicy`) plus tolerant response parsers; leaf package over `llm` |
| `fl1nt/…/tools` | `Tool` interface, `BaseTool`, capability groups, thread-safe `ToolRegistry`, `ToolPolicy`, `ToolDescriptor`, advisory/strict `ToolJudge`, file coherence, `EnvInfo`, symlink detection |
| `fl1nt/…/tools/builtins` | Built-in tools: file I/O, shell, glob, ripgrep, web fetch, vector search, facts, checklist; configurable limits/timeouts |
| `fl1nt/…/tools/builtins/websearch` | The `web_search` tool over a pluggable `SearchProvider` (Brave, Tavily, Exa, DuckDuckGo, SearXNG) |
| `fl1nt/…/tools/judgeprompts` | Embedded system-prompt text for the tool judges (`JudgeSystem`, `JudgeStrictSystem`, `StepLimitSystem`) via `//go:embed` only — no engine imports |
| `fl1nt/…/tools/mcp` | MCP `Gateway`, `Server`, `ServerEntry`, and tool proxying |
| `…/orchestration` | `Conductor`, `Blackboard`, `Plan`, DAG utilities, `Checkpointer`, orchestration interfaces |
| `…/planner` | `Planner`, `Config`, `PromptSet`, `AgentProfile` for DAG plan generation |
| `fl1nt/…/prompt` | Fluent prompt `Builder` with cache-break support and substitutions |
| `fl1nt/…/skills` | `SkillManager` for agentskills.io skill discovery, parsing, and serving |
| `fl1nt/…/agents` | `AgentManager` for Subagent Profile (`AGENT.md`) discovery, parsing, and serving |
| `fl1nt/…/memory` | `ContextWindow`, compaction strategies (sliding_window, summarization, hierarchical), pruning |
| `fl1nt/…/security` | Prompt-injection defense: `WrapUntrustedContent`, `StripUntrustedTags` |
| `…/embedding` | ONNX-based `Embedder`, `Tokenizer`, and chunker for local vector embeddings |
| `fl1nt/…/safeio` | Hardened, non-blocking filesystem I/O: `Open`/`OpenFile`/`OpenFileNoFollow` refuse FIFOs/sockets/devices instead of hanging inside `open(2)`, `ReadFile`/`ReadFileLimited` cap read size, `WriteFile`/`WriteFileAtomic`/`MkdirAllReal` reject planted symlinks |
| `fl1nt/…/appendcodec` | Append-safe compression codecs for rotation-style logs (`CodecNone`/`CodecGzip`/`CodecZstd`): `OpenAppend` verifies the existing file's magic, flushes every `Write`, and enforces one encoder per compressed path via an advisory file lock |
| `fl1nt/…/pathutil` | Reusable filesystem-path algorithms: `IsWithinPath`, `SplitPathComponents`, `ResolveExistingPrefix` |
| `fl1nt/…/strutil` | String helpers: `TruncateUTF8` and related utilities |
| `fl1nt/…/ignore` | Multi-root `.gitignore`/`.aiignore` resolver: `Resolver`, `Options`, `Multi`, `IgnoreChecker` |
| `fl1nt/…/sysproc` | Child-process containment: console-window suppression (`HideConsole`, which OR-edits `CREATE_NO_WINDOW` into `SysProcAttr.CreationFlags`), unix-only process-group placement (`SetProcessGroup`, a no-op on Windows) and cross-platform tree kill (`KillTree`: process-group `SIGKILL` on unix, `taskkill /T /F` on Windows), plus Windows process-tree containment (`AssignKillOnCloseJob`): assigns the already-started process and, by inheritance, its descendant tree to a kill-on-close Job Object; no-op elsewhere. `HideConsole` is stdlib-only; the Windows Job-Object helper depends on `golang.org/x/sys/windows` (behind a `//go:build windows` tag) |

## Prerequisites

- **Go 1.27.4+** — the SDK targets the Go version declared in its `go.mod` (`go 1.27.4`).
- **At least one LLM API key** — Anthropic (`ANTHROPIC_API_KEY`) or OpenAI (`OPENAI_API_KEY`). The framework requires at least one configured provider.
- **(Optional) ONNX Runtime** — only if you use the local embedding subsystem for vector search.

## Next steps

- Follow the [getting-started guide](getting-started.md) for a complete walkthrough with custom tools.
- Read the [architecture overview](architecture.md) to understand how the layers fit together.
- Browse the `examples/` directory for eleven self-contained programs that progress from a minimal agent through focused subsystem deep-dives to a full-stack system exercising every subsystem.
