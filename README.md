# sp4rk Agent SDK

> [!WARNING]
> **Early Alpha Stage** — This project is under active development and not yet stable.
> Features, APIs, and internal parts may change without notice.
> Use at your own risk. Do not rely on it for production or critical workflows.

A standalone Go SDK for building AI agent systems with Plan & Execute orchestration, tool integration, and multi-provider LLM support. Long-running runs can be paused and resumed, steered with live user messages at step boundaries, and configured to run a trusted verifier after file edits. Tool capability groups provide fail-closed selection and policy boundaries, while purpose-aware sampling separates creative executor calls from deterministic routing, compaction, and summarization calls.

sp4rk is the **engine layer of the v0lka agent stack**: the low-level primitives it stands on (path containment, hardened I/O, the tool registry and built-ins, LLM providers, memory/compaction, skills, Subagent Profiles, prompt building) live in the standalone [fl1nt](https://github.com/v0lka/fl1nt) module — sp4rk requires the published fl1nt module. The canonical specs for the primitive domains live in [fl1nt's spec system](https://github.com/v0lka/fl1nt/blob/main/specs/INDEX.md); this repository's specs cover the engine (orchestration, framework, embedding) and remain the canon for external consumers.

## Quick start

```go
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/v0lka/sp4rk"
)

func main() {
	// sp4rk.NewF is the fluent entry point; it returns a real *sp4rk.Framework
	// (the same type the classic sp4rk.New constructor returns). The finish tool
	// is auto-registered so the agent can signal completion.
	fw, err := sp4rk.NewF().
		Anthropic(os.Getenv("ANTHROPIC_API_KEY"), "claude-sonnet-4-5").
		Build()
	if err != nil {
		panic(err)
	}
	defer fw.Shutdown()

	// Run a single ReAct loop and return the original *orchestration.ExecutionResult.
	result, err := fw.RunF(context.Background()).
		System("You are a helpful assistant.").
		Ask("Write a hello world in Go")
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Output)
}
```

The fluent builders are part of the **root `sp4rk` package** (no separate import): they return the original SDK types (`*sp4rk.Framework`, `*orchestration.ExecutionResult`) and delegate every call to the underlying API, so you can mix fluent and classic code freely. For the classic `sp4rk.Config` API (full low-level control), see [Getting started](docs/getting-started.md).

> New here? Read the [Fluent API guide](docs/fluent-api.md) for the layer map, before/after comparisons, and when to reach for classic escapes.

## Documentation

Detailed guides live in [`docs/`](docs/). The engine guides are canonical here; the primitive guides were moved to the fl1nt documentation set, and the local pages are pointers that redirect there.

**Engine guides**

- [Getting started](docs/getting-started.md) — installation, configuration, first run
- [Architecture](docs/architecture.md) — layered design and package layout
- [Agent executor](docs/agent-executor.md) — the execution loop, cooperative pause/live steering, and verify-on-edit
- [Orchestration](docs/orchestration.md) — Plan & Execute mode, resumable checkpoints, and interjections
- [Planner](docs/planner.md) — plan generation
- [Reflector](docs/reflector.md) — self-reflection
- [Subagents](docs/subagents.md) — delegated execution
- [Embedding & vector search](docs/embedding.md) — semantic search
- [Human-in-the-loop](docs/hitl.md) — wiring a handler into a run
- [Events](docs/events.md) — the orchestration-level event extension
- [Subagent Profiles](docs/agents.md) — applying a profile at launch
- [MCP integration](docs/mcp-integration.md) — the framework's gateway lifecycle

**fl1nt primitive guides** (`github.com/v0lka/fl1nt`)

- [LLM providers](https://github.com/v0lka/fl1nt/blob/main/docs/llm-providers.md) — Anthropic, OpenAI (Chat Completions + Responses), Google (Gemini/Gemma), OpenAI-compatible endpoints, purpose-aware sampling, multi-protocol routing, and multimodal content blocks
- [Tools](https://github.com/v0lka/fl1nt/blob/main/docs/tools.md) — built-in tools, capability groups, and the registry
- [Tool safety](https://github.com/v0lka/fl1nt/blob/main/docs/tool-safety.md) — advisory/strict judging, escalation severity, and execution-context safety
- [Memory](https://github.com/v0lka/fl1nt/blob/main/docs/memory.md) — compaction and persistence
- [Security](https://github.com/v0lka/fl1nt/blob/main/docs/security.md) — tool policies and untrusted-content wrapping
- [Skills](https://github.com/v0lka/fl1nt/blob/main/docs/skills.md) — reusable skill packages
- [Prompt building](https://github.com/v0lka/fl1nt/blob/main/docs/prompt-building.md) — system prompt assembly
- [Utilities](https://github.com/v0lka/fl1nt/blob/main/docs/utilities.md) — path, string, process, and ignore helpers

Runnable examples are in [`examples/`](examples/).

## License

[MIT](LICENSE)
