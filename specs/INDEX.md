# Specs Index

> **Spec split (release window №3):** the primitive domains — safeio, pathutil, sysproc, strutil, appendcodec, ignore, prompt-building, llm-providers, oneshot, memory, skills, agents, the tool system (incl. builtins, mcp-gateway, websearch), and the tools/llm-providers contracts — are documented **canonically in the [fl1nt spec system](https://github.com/v0lka/fl1nt/blob/main/specs/INDEX.md)**. The sp4rk files below for those domains are retained as pointers and historical origin: nineteen of them each carry a **Moved to fl1nt** banner linking their canonical file. Four primitive domains have **no** sp4rk-side file at all — `security` and the descended transport trio (`llmbudget`, `llmtls`, `proxy`) — and are documented only in fl1nt ([security.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/security.md), [llmbudget.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/llmbudget.md), [llmtls.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/llmtls.md), [proxy.md](https://github.com/v0lka/fl1nt/blob/main/specs/domains/proxy.md)). The engine domains — orchestration (conductor/executor/router/planner/reflector/subagents), framework, embedding, the agent-execution contract, and the architecture layer — remain canonical in this set for sp4rk's external consumers. **ADR split:** a decision whose subject is a fl1nt primitive is canonical in the [fl1nt decision log](https://github.com/v0lka/fl1nt/blob/main/specs/INDEX.md) — 006, 007, 008, 010, 012, 013, 015 and 016 keep their numbers there, while sp4rk ADR-003 moved to [fl1nt ADR-011](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/011-mvdan-shell-parser-for-symlink-detection.md) because that number was already taken; every sp4rk copy carries a **Moved to fl1nt** banner. ADR-009 is split by layer: the transport half is canonical in fl1nt ([ADR-009](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/009-opt-in-request-scoped-streaming.md)), the executor opt-in half remains canonical here.

## Navigation by Task

| If your task involves...                                       | Read these specs                                                                |
| ------------------------------------------------------------- | ------------------------------------------------------------------------------- |
| sp4rk package layers, import rules                            | [architecture/layers.md](architecture/layers.md)                                |
| Framework, classic Config, fluent NewF/RunF/TaskF builders, root-package lifecycle and defaults | [domains/framework.md](domains/framework.md), [architecture/data-flow.md](architecture/data-flow.md), [architecture/layers.md](architecture/layers.md) |
| Request lifecycle inside the engine                           | [architecture/data-flow.md](architecture/data-flow.md)                          |
| Tool policies, confirmations, judge                           | [architecture/security-model.md](architecture/security-model.md)                |
| Tool capability groups, MCP group overrides, agent tool budgets | [contracts/tools.md](contracts/tools.md), [domains/tool-system/README.md](domains/tool-system/README.md), [domains/tool-system/mcp-gateway.md](domains/tool-system/mcp-gateway.md), [domains/agents.md](domains/agents.md) |
| ToolJudger escalation and host-side judge evaluation           | [architecture/security-model.md](architecture/security-model.md), [contracts/tools.md](contracts/tools.md), [domains/tool-system/README.md](domains/tool-system/README.md) |
| Prompt-injection defense, untrusted-content wrapping          | [architecture/security-model.md](architecture/security-model.md)                |
| Orchestration overview (Conductor pipeline)                   | [domains/orchestration/README.md](domains/orchestration/README.md)              |
| Conductor (runs a task end-to-end)                            | [domains/orchestration/conductor.md](domains/orchestration/conductor.md)        |
| ReAct loop, circuit breakers, step limits                     | [domains/orchestration/executor.md](domains/orchestration/executor.md), [decisions/014-graceful-completion-at-budget-boundary.md](decisions/014-graceful-completion-at-budget-boundary.md) |
| Request classification, domain/complexity                     | [domains/orchestration/router.md](domains/orchestration/router.md)              |
| Plan generation, DAG, replan                                  | [domains/orchestration/planner.md](domains/orchestration/planner.md)            |
| Failure analysis, retry/replan/abort                          | [domains/orchestration/reflector.md](domains/orchestration/reflector.md)        |
| Subagent delegation, parallel steps                           | [domains/orchestration/subagents.md](domains/orchestration/subagents.md)        |
| Resuming execution from a checkpoint (ResumeSteps, SeedSteps) | [domains/orchestration/conductor.md](domains/orchestration/conductor.md), [domains/orchestration/executor.md](domains/orchestration/executor.md), [domains/memory/README.md](domains/memory/README.md) |
| Manual compaction of a resumed task (CompactOnStart)         | [domains/orchestration/conductor.md](domains/orchestration/conductor.md)                                        |
| Cooperative pause, live user messages, resume interjections    | [architecture/data-flow.md](architecture/data-flow.md), [domains/orchestration/conductor.md](domains/orchestration/conductor.md), [domains/orchestration/executor.md](domains/orchestration/executor.md), [domains/memory/README.md](domains/memory/README.md) |
| Post-edit verification after write_file/edit_file              | [contracts/agent-execution.md](contracts/agent-execution.md), [domains/orchestration/executor.md](domains/orchestration/executor.md), [domains/orchestration/conductor.md](domains/orchestration/conductor.md) |
| Tool registry, execution pipeline, pre-dispatch input validation | [domains/tool-system/README.md](domains/tool-system/README.md)              |
| Structural tool-input validation (ValidateToolInput): closed-set schemas, fail-open rules, disable handle | [domains/tool-system/README.md](domains/tool-system/README.md) |
| Tool-result caching, file-backed vs content-backed modes      | [domains/orchestration/executor.md](domains/orchestration/executor.md), [domains/tool-system/README.md](domains/tool-system/README.md) |
| Adding/modifying built-in tools                               | [domains/tool-system/builtins.md](domains/tool-system/builtins.md)              |
| Web search tool, provider backends (Brave, DuckDuckGo, Exa, SearXNG, Tavily) | [domains/tool-system/websearch.md](domains/tool-system/websearch.md), [domains/tool-system/builtins.md](domains/tool-system/builtins.md) |
| Safe file reads/writes (regular-files-only, size caps, atomic publish) | [domains/safeio.md](domains/safeio.md)                                          |
| Append-safe compressed logging (appendcodec: gzip/zstd, xz rejected) | [domains/appendcodec.md](domains/appendcodec.md), [decisions/010-appendcodec-gzip-zstd-xz-rejected.md](decisions/010-appendcodec-gzip-zstd-xz-rejected.md) |
| UTF-8 string helpers (truncation, invisible content)           | [domains/strutil.md](domains/strutil.md)                                        |
| Path algorithms (symlink-aware containment, component splitting, case probing) | [domains/pathutil.md](domains/pathutil.md) |
| Child-process containment (console suppression, process groups, tree kill, Job Objects) | [domains/sysproc.md](domains/sysproc.md) |
| Ignore rules (.gitignore/.aiignore), glob & ripgrep filtering | [domains/ignore.md](domains/ignore.md), [architecture/layers.md](architecture/layers.md), [contracts/tools.md](contracts/tools.md), [domains/tool-system/builtins.md](domains/tool-system/builtins.md) |
| MCP servers, dynamic tools                                    | [domains/tool-system/mcp-gateway.md](domains/tool-system/mcp-gateway.md)        |
| Context window, compaction strategies                         | [domains/memory/compaction.md](domains/memory/compaction.md)                    |
| Blackboard, shared state, facts, attachments                  | [domains/memory/blackboard.md](domains/memory/blackboard.md)                    |
| LLM providers, router, model registry, tokens                 | [domains/llm-providers.md](domains/llm-providers.md)                            |
| LLM response streaming (opt-in delta delivery)                | [domains/llm-providers.md](domains/llm-providers.md), [contracts/llm-providers.md](contracts/llm-providers.md), [domains/orchestration/executor.md](domains/orchestration/executor.md), [decisions/009-opt-in-request-scoped-streaming.md](decisions/009-opt-in-request-scoped-streaming.md) |
| One-shot structured LLM calls, the parse-repair loop, failure policies | [domains/oneshot.md](domains/oneshot.md), [decisions/008-unified-oneshot-service-client.md](decisions/008-unified-oneshot-service-client.md) |
| Adding a new structured service call (router/planner/reflector/judge-style) | [domains/oneshot.md](domains/oneshot.md), [contracts/llm-providers.md](contracts/llm-providers.md) |
| Purpose-aware sampling and provider parameter filtering       | [contracts/llm-providers.md](contracts/llm-providers.md), [domains/llm-providers.md](domains/llm-providers.md), [domains/prompt-building.md](domains/prompt-building.md) |
| Multi-protocol routing (Responses/Anthropic/Google/Chat), multimodal content blocks | [domains/llm-providers.md](domains/llm-providers.md)                            |
| Tool results carrying images (vision loop), their eviction and compaction | [decisions/015-tool-result-image-channel.md](decisions/015-tool-result-image-channel.md), [contracts/tools.md](contracts/tools.md), [domains/tool-system/README.md](domains/tool-system/README.md) |
| Anthropic prompt caching (cache_control breakpoints) and thinking-block round-trip | [domains/llm-providers.md](domains/llm-providers.md), [decisions/013-anthropic-prompt-caching-thinking-carriage.md](decisions/013-anthropic-prompt-caching-thinking-carriage.md) |
| Output-token truncation signal on responses (tool_use stop-reason override) | [domains/llm-providers.md](domains/llm-providers.md), [contracts/llm-providers.md](contracts/llm-providers.md), [decisions/016-truncated-by-token-limit-signal.md](decisions/016-truncated-by-token-limit-signal.md) |
| Skill system, activation, resources                           | [domains/skills.md](domains/skills.md)                                          |
| Subagent Profiles, AGENT.md discovery, per-agent model/tools  | [domains/agents.md](domains/agents.md)                                          |
| Prompt builder, system-prompt composition                     | [domains/prompt-building.md](domains/prompt-building.md)                        |
| Embeddings, chunking, ONNX                                    | [domains/embedding.md](domains/embedding.md)                                    |
| GPU/CUDA inference, execution providers, GPU diagnostics      | [domains/embedding.md](domains/embedding.md), [decisions/011-runtime-hardware-cpu-degradation.md](decisions/011-runtime-hardware-cpu-degradation.md) |
| What an embedding application must provide (events, confirm)  | [contracts/agent-execution.md](contracts/agent-execution.md)                    |
| LLM provider contract                                         | [contracts/llm-providers.md](contracts/llm-providers.md)                        |
| Tool interface contract                                       | [contracts/tools.md](contracts/tools.md)                                        |
| "Why was X designed this way?"                                | [decisions/](decisions/)                                                        |

## Package Dependency Graph

sp4rk is the engine module (`github.com/v0lka/sp4rk`); it depends on the primitive module `github.com/v0lka/fl1nt`. Arrows show import direction (`A → B` means package A imports package B). The module arrow is one-way: sp4rk → fl1nt, never the reverse.

```
Engine — github.com/v0lka/sp4rk (Framework, Config, Execute, fluent builders) owns the
shared infrastructure (llm.Router, tools.ToolRegistry, MCP gateway, tool cache), creates
conductors, and imports every engine layer plus the fl1nt primitives it surfaces:

    root → agent, agent/reflector, orchestration, planner,
           fl1nt: llm, memory, skills, tools, tools/builtins, tools/mcp

Engine layers (import direction flows downward):

    orchestration   → agent, fl1nt: appendcodec, llm, skills, strutil, tools
    planner         → agent, orchestration, fl1nt: llm, oneshot, prompt, skills, strutil, tools
    agent           → fl1nt: agent, llm, strutil, tools
    agent/reflector → agent, orchestration, fl1nt: llm, oneshot, prompt, security, tools
    agent/router    → agent, fl1nt: llm, oneshot, prompt, tools
    embedding       → fl1nt: sysproc + external libs

fl1nt primitives (external module; never import sp4rk):

    agent                    → llm, memory, tools
    tools                    → llm, memory, pathutil, sysproc, flowsh
    tools/builtins           → agent, llm, pathutil, safeio, strutil, sysproc, tools
    tools/builtins/websearch → tools, tools/builtins
    tools/mcp                → llm, sysproc, tools, tools/builtins
    memory                   → llm, prompt, security, strutil
    skills                   → pathutil, safeio, tools
    agents                   → safeio
    ignore                   → pathutil, safeio
    oneshot                  → llm
    appendcodec              → safeio
    safeio                   → pathutil
    llm                      → security, strutil
    prompt, security, pathutil, strutil, sysproc, llmbudget, llmtls, proxy, tools/judgeprompts
                             → leaves / near-leaves only
```

Note the intentional `tools → memory` edge (the `ToolErrorKind`/`ToolResult` model) and the `agent → memory` direction (`memory` never imports `agent`). Supporting packages (`prompt`, `oneshot`, `skills`, `agents`, `security`, `embedding`, `pathutil`, `strutil`, `sysproc`, `ignore`, `safeio`, `appendcodec`) are consumed across layers and have no upward dependencies.

Import rule: within fl1nt, every arrow is one-way and no package imports sp4rk; `llm` and `tools` are near-leaf dependencies. Within sp4rk, no engine package imports `planner` except the root, and `agent` never imports `orchestration`.

## Spec Workflow and Format Reference

See [META.md](META.md) for document templates, naming rules, and update protocol.

## Directory Listing

### architecture/

- [layers.md](architecture/layers.md) - sp4rk package layers, import rules, responsibilities
- [data-flow.md](architecture/data-flow.md) - Request lifecycle, ReAct loop, Plan&Execute, event flow
- [security-model.md](architecture/security-model.md) - Tool policies, judge, confirmations, prompt-injection defense

### domains/orchestration/

- [README.md](domains/orchestration/README.md) - Orchestration domain overview (Conductor pipeline)
- [conductor.md](domains/orchestration/conductor.md) - Conductor that runs a single task end-to-end
- [executor.md](domains/orchestration/executor.md) - Executor ReAct loop primitive (shared by Conductor and subagents)
- [router.md](domains/orchestration/router.md) - Request classification, skill matching, and optional semantic tool matching
- [planner.md](domains/orchestration/planner.md) - Plan generation, DAG, replan
- [reflector.md](domains/orchestration/reflector.md) - Failure analysis and retry/replan/abort
- [subagents.md](domains/orchestration/subagents.md) - Subagent delegation and parallel step execution

### domains/tool-system/

- [README.md](domains/tool-system/README.md) - Tool registry, execution pipeline, and pre-dispatch input validation — **moved to fl1nt; canonical spec there**
- [builtins.md](domains/tool-system/builtins.md) - Built-in tool catalog and extension guide — **moved to fl1nt; canonical spec there**
- [mcp-gateway.md](domains/tool-system/mcp-gateway.md) - MCP server lifecycle and dynamic tools — **moved to fl1nt; canonical spec there**
- [websearch.md](domains/tool-system/websearch.md) - Web search tool and provider backends (Brave, DuckDuckGo, Exa, SearXNG, Tavily) — **moved to fl1nt; canonical spec there**

### domains/memory/

- [README.md](domains/memory/README.md) - Context management overview — **moved to fl1nt; canonical spec there**
- [compaction.md](domains/memory/compaction.md) - Compaction strategies and thresholds — **moved to fl1nt; canonical spec there**
- [blackboard.md](domains/memory/blackboard.md) - Shared task state, facts, checkpoints

### domains/ (single-file)

- [framework.md](domains/framework.md) - Framework, Config, and the fluent NewF/RunF/TaskF builders (root-package lifecycle, defaults, budgets)
- [llm-providers.md](domains/llm-providers.md) - Provider abstraction, router, model registry, token counting — **moved to fl1nt; canonical spec there**
- [oneshot.md](domains/oneshot.md) - One-shot structured-output LLM client: the Do loop, failure policies, parser toolkit, call-site catalog — **moved to fl1nt; canonical spec there**
- [skills.md](domains/skills.md) - Skill system, activation, resource access — **moved to fl1nt; canonical spec there**
- [agents.md](domains/agents.md) - Subagent Profiles (AGENT.md discovery, parsing, management) — **moved to fl1nt; canonical spec there**
- [prompt-building.md](domains/prompt-building.md) - Prompt builder and system-prompt composition — **moved to fl1nt; canonical spec there**
- [embedding.md](domains/embedding.md) - Embeddings, chunking, ONNX runtime
- [safeio.md](domains/safeio.md) - Safe file-read/write primitives (regular-files-only reads, size caps, atomic publish) — **moved to fl1nt; canonical spec there**
- [appendcodec.md](domains/appendcodec.md) - Append-safe compressed logging codecs (gzip/zstd; xz rejected), magic sniffing, exclusive locks, shared-stream joins — **moved to fl1nt; canonical spec there**
- [ignore.md](domains/ignore.md) - Multi-root .gitignore/.aiignore resolver behind glob and ripgrep filtering — **moved to fl1nt; canonical spec there**
- [pathutil.md](domains/pathutil.md) - Filesystem-path algorithms (symlink-aware containment, component splitting, case-insensitive probing) — **moved to fl1nt; canonical spec there**
- [sysproc.md](domains/sysproc.md) - Child-process containment (console suppression, process groups, tree kill, Job Objects) — **moved to fl1nt; canonical spec there**
- [strutil.md](domains/strutil.md) - UTF-8-safe string helpers (truncation, invisible content) — **moved to fl1nt; canonical spec there**

### contracts/

- [agent-execution.md](contracts/agent-execution.md) - What an embedding application provides (events, confirmations, HITL)
- [llm-providers.md](contracts/llm-providers.md) - LLM provider interface contract — **moved to fl1nt; canonical spec there**
- [tools.md](contracts/tools.md) - Tool and ToolJudger interface contract — **moved to fl1nt; canonical spec there**

### decisions/

- [_template.md](decisions/_template.md) - ADR template
- [001-separate-module.md](decisions/001-separate-module.md) - sp4rk as a separate Go module from any host application
- [002-skills-mcp-in-sdk.md](decisions/002-skills-mcp-in-sdk.md) - Skills and MCP gateway live in sp4rk
- [003-shell-parser-symlink-detection.md](decisions/003-shell-parser-symlink-detection.md) - mvdan.cc/sh/v3/syntax for symlink-traversal detection (**canonical: [fl1nt ADR-011](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/011-mvdan-shell-parser-for-symlink-detection.md)**)
- [004-application-concept-extraction.md](decisions/004-application-concept-extraction.md) - sp4rk sheds application-specific concepts
- [005-conductor-orchestration-pipeline.md](decisions/005-conductor-orchestration-pipeline.md) - Conductor-driven orchestration pipeline
- [006-symlink-walk-literal-paths-only.md](decisions/006-symlink-walk-literal-paths-only.md) - The symlink walk is a literal-path extractor (**canonical: [fl1nt ADR-006](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/006-symlink-walk-literal-paths-only.md)**)
- [007-c10-exec-scope-criterion.md](decisions/007-c10-exec-scope-criterion.md) - The C10 exec-scope criterion and digest v4 (**canonical: [fl1nt ADR-007](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/007-c10-exec-scope-criterion.md)**)
- [008-unified-oneshot-service-client.md](decisions/008-unified-oneshot-service-client.md) - Unified one-shot service client (**canonical: [fl1nt ADR-008](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/008-unified-oneshot-service-client.md)**)
- [009-opt-in-request-scoped-streaming.md](decisions/009-opt-in-request-scoped-streaming.md) - Opt-in request-scoped streaming channel (**primitive half canonical: [fl1nt ADR-009](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/009-opt-in-request-scoped-streaming.md); engine half below**)
- [010-appendcodec-gzip-zstd-xz-rejected.md](decisions/010-appendcodec-gzip-zstd-xz-rejected.md) - Append-safe codec writers: gzip and zstd, xz rejected (**canonical: [fl1nt ADR-010](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/010-appendcodec-gzip-zstd-xz-rejected.md)**)
- [011-runtime-hardware-cpu-degradation.md](decisions/011-runtime-hardware-cpu-degradation.md) - One-shot auto hardware→CPU degradation after consecutive inference failures
- [012-per-request-provider-override.md](decisions/012-per-request-provider-override.md) - Per-request provider override on ChatRequest (**canonical: [fl1nt ADR-012](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/012-per-request-provider-override.md)**)
- [013-anthropic-prompt-caching-thinking-carriage.md](decisions/013-anthropic-prompt-caching-thinking-carriage.md) - Anthropic cache-control breakpoints and thinking-block carriage on llm.Message (**canonical: [fl1nt ADR-013](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/013-anthropic-prompt-caching-thinking-carriage.md)**)
- [014-graceful-completion-at-budget-boundary.md](decisions/014-graceful-completion-at-budget-boundary.md) - Graceful completion at the step-limit budget boundary (salvage of a guard-passed intercepted finish)
- [015-tool-result-image-channel.md](decisions/015-tool-result-image-channel.md) - Tool result image channel (ToolResult.Images → Step.Images → tool-message ContentBlocks; re-call placeholder on eviction, [image attached] flattening on compaction) (**canonical: [fl1nt ADR-015](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/015-tool-result-image-channel.md)**)
- [016-truncated-by-token-limit-signal.md](decisions/016-truncated-by-token-limit-signal.md) - ChatResponse.TruncatedByTokenLimit: output-token truncation signal preserved separately from StopReason (set from the raw wire signal before every tool_use override) (**canonical: [fl1nt ADR-016](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/016-truncated-by-token-limit-signal.md)**)
