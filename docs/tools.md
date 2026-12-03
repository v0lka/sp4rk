# Tools

The `tools` package provides the tool abstraction, a thread-safe registry, and core types for agent tool execution. Tools are the agent's way of acting on the world — reading files, running commands, calling external APIs. Every tool implements a single `Tool` interface and is registered in a `ToolRegistry` that the executor consults at runtime.

```go
import "github.com/v0lka/sp4rk/tools"
```

## Tool interface

Every tool — whether built-in, custom, or proxied from an MCP server — implements the `Tool` interface:

```go
type Tool interface {
    Name() string
    Description() string
    InputSchema() json.RawMessage
    Execute(ctx context.Context, input json.RawMessage) (ToolResult, error)
    DefaultPolicy() ToolPolicy
    IsUntrusted() bool
}
```

`Group()` is deliberately **not** part of `Tool` — capability-group metadata is exposed through the OPTIONAL `GroupProvider` interface, so adding group awareness does not break existing tool implementations:

```go
type GroupProvider interface {
    Group() ToolGroup
}

// ToolGroupOf returns t's capability group, or "" when t does not implement GroupProvider.
func ToolGroupOf(t Tool) ToolGroup
```

| Method | Purpose |
| --- | --- |
| `Name()` | Unique tool identifier used by the LLM and registry. |
| `Description()` | Natural-language description shown to the LLM so it knows when to call the tool. |
| `InputSchema()` | JSON Schema (`json.RawMessage`) describing the tool's input parameters. |
| `Execute(ctx, input)` | Runs the tool with the given JSON input. Returns a `ToolResult` and/or an error. |
| `DefaultPolicy()` | The tool's default security policy (allow / deny / confirm). |
| `IsUntrusted()` | Reports whether the tool returns external/untrusted data (web, MCP, filesystem) that should be sanitized before being placed into LLM context. |
| `Group()` (optional, `GroupProvider`) | The tool's capability group (`ToolGroup`) — no "unknown" value; read it via `ToolGroupOf(t)`, which is fail-closed to the undeclared `""` group when the tool does not implement `GroupProvider`. An undeclared group matches no group allow-list (fail-closed). |

## ToolGroup

Every tool should declare exactly one capability group — a coarse, security-relevant taxonomy used for group-based toolset selection (read-only subagent budgets) and host-side policy (per-group allow/confirm/deny). Declaration is via the optional `GroupProvider` interface (`BaseTool` supplies it), read back with `ToolGroupOf`; a tool that does not declare one reports `""`, which matches no group allow-list (fail-closed). The groups (`tools/group.go`): `execute` (arbitrary shell), `local_read`, `local_write`, `remote_read`, `remote_write`, `system` (orchestration/state, no direct FS or network side effect), `local_mcp` (stdio MCP server), `remote_mcp` (http MCP server). Helpers: `AllToolGroups()`, `IsValidToolGroup(g)`, and `MCPToolGroup(transport)` (stdio → `local_mcp`, http → `remote_mcp`).

## BaseTool

`BaseTool` provides default implementations of `Name`, `Description`, `InputSchema`, `DefaultPolicy`, `IsUntrusted`, and `Group` so concrete tools only need to implement `Execute`. Embed it in your custom tool and set the relevant fields:

```go
type BaseTool struct {
    ToolName        string
    ToolDescription string
    Schema          json.RawMessage
    Policy          ToolPolicy
    Untrusted       bool      // marks output as external/untrusted for prompt-injection defense
    ToolGroup       ToolGroup // capability group; every tool must declare one (see [ToolGroup])
}
```

## ToolResult

```go
type ToolResult struct {
    Content string
    IsError bool
}
```

`Content` is the text returned to the agent. Set `IsError` to `true` when the tool ran but produced an error condition (e.g. a file was not found) — this is distinct from returning a Go `error`, which signals an infrastructure failure.

Two helpers construct error results consistently:

```go
// ErrorResult creates a ToolResult with IsError=true.
tools.ErrorResult("file not found: %s", path)

// ParseInputError returns a standard parse-error ToolResult.
tools.ParseInputError(err) // (ToolResult, error) — returns an error result, nil error
```

`ParseInputError` is the idiomatic response when `json.Unmarshal` of the tool input fails. It returns a `ToolResult` (with `IsError: true`) and a `nil` error, so the agent sees a clean error message rather than an infrastructure failure.

## ToolPolicy

`ToolPolicy` defines the security policy for a tool:

```go
const (
    PolicyAlwaysAllow ToolPolicy = iota // execute without confirmation
    PolicyAlwaysDeny                    // block execution
    PolicyUserConfirm                   // require user confirmation first
)
```

`ParseToolPolicy(s)` converts a config string to a constant. Recognized strings are `"always_allow"`, `"always_deny"`, and `"user_confirm"`; any other value defaults to `PolicyUserConfirm` (the safest option).

### ToolJudger (optional)

A tool with `PolicyAlwaysAllow` may optionally implement `ToolJudger` to provide tool-specific safety heuristics. When a `PolicyAlwaysAllow` tool implements `ToolJudger`, `ToolRegistry.Execute` calls `Judge` before execution; if it returns `Allow=false` with a non-empty `Reason`, the call is escalated to user confirmation via the registry's `ConfirmFunc` (and denied if none is configured — fail-closed).

```go
type JudgeSeverity int // JudgeSeverityHard (zero value, fail-closed) | JudgeSeveritySoft

// Stable, machine-checkable classification of the escalation reason — e.g.
// "command_blacklist", "ssrf_private_address", "outside_session_roots".
type JudgeReasonCode string

type JudgeOutcome struct {
    Allow      bool
    Reason     string
    Severity   JudgeSeverity
    ReasonCode JudgeReasonCode
}

type ToolJudger interface {
    Judge(ctx context.Context, input json.RawMessage) JudgeOutcome
}
```

`Severity` classifies the escalation for the host: **hard** marks a fired security control (shell blocklist pattern, a flowsh criterion, SSRF); **soft** marks a scope question (path containment, credential access) that a strict judge may resolve. Only the **canonical** hard codes are never auto-resolvable — the three hard-but-non-canonical flowsh codes (`command_unbounded_analysis`, `command_external_content_ingest`, `command_exec_outside_roots`) may be positively cleared by a strict judge (see `tools.IsCanonicalReasonCode`). `Allow=false` with an empty `Reason` means "no tool-specific concern" and the tool proceeds. The severity reaches the host via `ConfirmationRequest.JudgeSeverity`; `JudgeSeverityHard` is the zero value, so an unclassified escalation is treated as hard.

`ReasonCode` is the typed classification of the reason — the machine-checkable counterpart of the human-readable `Reason` prose, delivered to the host as `ConfirmationRequest.JudgeReasonCode`. It is a cross-repository contract: hosts key deterministic policy decisions off the code instead of matching prose, so a published code is never renamed or reused (new classifications add new codes), and the empty value means unclassified — hosts decide unclassified escalations by their own fail-closed policy. The built-in judges publish `command_blacklist`, `outside_session_roots`, `ssrf_private_address`, `ssrf_protection_degraded`, `unassessable_url`, `unassessable_path`, `git_internal_path`, and the flowsh criteria `command_exfil_flow`, `command_privilege_escalation`, `command_system_write`, `command_destructive_outside_roots`, `command_download_cradle`, `command_unbounded_analysis`, `command_external_content_ingest`, `credential_access`, `command_exec_outside_roots`, and `command_analysis_unavailable` (a failed analyzer — the shell Judge fails closed) (see [tool-safety.md](tool-safety.md#shell-command-analysis-flowsh)); `unresolvable_path_token` is retained as a published code for contract stability but is no longer fired by any built-in judge; `symlink_escape` is set by hosts that run symlink detection over tool input; `symlink_suspicious` is likewise retained for contract stability but no longer fired — the expansion-suspicion checks were removed from the symlink walk (see [decision 006](../specs/decisions/006-symlink-walk-literal-paths-only.md)), so dynamic constructs are the flowsh criteria's domain alone.

### ContentBackedReader (optional)

A read tool whose output is a **transformed representation** of the file (decoded, decrypted, or format-converted) rather than its raw bytes may optionally implement `ContentBackedReader`. When `IsContentBacked` reports `true` for a given input, the executor caches the result **in memory** (`CacheModeContentBacked`) instead of treating the file on disk as the cache backing store (`CacheModeDefault`, which `read_file` uses by default). The file-coherence metadata (path + mtime + size) is still attached, so source-file changes are detected — but `tool_result_read` paginates the transformed content rather than re-reading raw bytes from disk.

The decision is **per-input**, so one tool can return raw bytes for some files (plain text) and a transformed view for others (binary documents). Implementations must be cheap and side-effect free — the executor consults `IsContentBacked` on the caching hot path for every `read_file` result.

```go
type ContentBackedReader interface {
    IsContentBacked(ctx context.Context, input json.RawMessage) bool
}
```

## ToolDescriptor

`ToolDescriptor` is metadata-only (no execution capability) used by the Planner and Executor to reason about available tools without holding live `Tool` references:

```go
type ToolDescriptor struct {
    Name           string
    Description    string
    InputSchema    json.RawMessage
    Source         string             // "core" | <server-name>
    SourceCategory ToolSourceCategory // "core" | "mcp" (cached for fast checks)
    Group          ToolGroup          // capability group; the grouping key for group-based toolset selection
}
```

`Source` records where a tool came from. Built-in tools report `"core"`; MCP tools report their server name (e.g. `"filesystem"`). `SourceCategory` is a cached classification (`SourceCategoryCore` or `SourceCategoryMCP`) for fast routing checks. `Group` carries the capability group (populated from the live tool); an undeclared group (zero value `""`) matches no group-based allow-list — fail-closed by design.

## ToolRegistry

`ToolRegistry` stores all available tools and provides them to the executor. It is **thread-safe** via `sync.RWMutex`.

```go
registry := tools.NewToolRegistry()
```

| Method | Behavior |
| --- | --- |
| `Register(tool)` | Add a tool by its name (Core category). Overwrites an existing entry — including an MCP one — and clears its stale source/category metadata. |
| `RegisterWithSource(tool, source)` | Add a tool with an explicit source tag. Category inferred by legacy heuristic: sources prefixed `"mcp"` → MCP, else Core. |
| `RegisterWithSourceCategory(tool, source, category)` | Preferred for MCP gateways: stores the category explicitly, independent of the server name. Returns an error when an MCP tool would shadow a non-MCP tool. |
| `Unregister(name)` | Remove a tool by name. |
| `UnregisterBySource(source)` | Remove all tools registered with a given source. |
| `Get(name)` | Look up a tool by name; returns `(Tool, bool)`. |
| `List()` | Return `[]ToolDescriptor` for all registered tools. |
| `ListFiltered(excludeNames)` | Return descriptors for all tools except those in `excludeNames`. |
| `Execute(ctx, name, input)` | Look up and execute a tool **with fail-closed policy enforcement** (see below). |
| `GetToolSource(name)` | Return a tool's source (`"core"` or its source tag); `""` if not found. |
| `IsToolUntrusted(name)` | `true` if the tool's `IsUntrusted()` is true **or** its source category is MCP. |
| `CacheStrategy(ctx, name, input)` | Reports the cache mode for a tool's result: `CacheModeDefault` (existing heuristic, `read_file` is file-backed) or `CacheModeContentBacked` (result cached in memory). A read tool opts into the latter by implementing the optional `ContentBackedReader`. |
| `SetConfirmFunc(fn)` | Install the confirmation callback consulted for `PolicyUserConfirm` tools and judge-escalated calls. |
| `SetPolicyOverride(name, policy)` / `ClearPolicyOverride(name)` | Explicitly override (or restore) a tool's effective policy. |
| `SetLogger(l)` | Set the logger used for registration warnings. |

`Execute` applies fail-closed policy enforcement (see below) before invoking the tool. If the tool is not found it returns an error `ToolResult` rather than a Go error.

### Policy enforcement in Execute (fail-closed)

`Execute` resolves each tool's effective policy — the per-tool override set via `SetPolicyOverride`, or the tool's own `DefaultPolicy()` — and enforces it:

- **`PolicyAlwaysAllow`** — executes directly. If the tool implements `ToolJudger` and the judge flags the call, it is escalated to confirmation.
- **`PolicyAlwaysDeny`** — the call is rejected with an error result.
- **`PolicyUserConfirm`** — the registry's `ConfirmFunc` is consulted. **If no `ConfirmFunc` is configured, the call is DENIED** with an actionable error. Mutating tools never execute silently.

To run non-interactively (CI, batch jobs), either provide an auto-approving `ConfirmFunc` or explicitly relax individual tools:

```go
registry.SetPolicyOverride("bash_exec", tools.PolicyAlwaysAllow) // deliberate opt-in
```

Hosts that implement their own enforcement layer (e.g. a wrapping registry that shadows `Execute` and calls `tool.Execute` directly after its own checks) are unaffected — the SDK-level enforcement only applies to calls routed through `ToolRegistry.Execute`.

### Input validation in Execute (fail-open, default-on)

Before any policy or override is consulted, `Execute` validates the raw input against the tool's JSON Schema (`ValidateToolInput`): structurally invalid input — a missing required parameter, a wrong JSON type, or an unknown parameter — is rejected with an actionable `ToolResult` (`IsError=true`, no Go error) naming the offending parameter and the valid ones, so the model can fix the arguments and retry without reaching the confirmation flow or the tool itself.

Two properties matter when enabling it:

- **Default-on and cross-cutting.** It runs for *every* tool call routed through `Execute`, including MCP-proxied tools and meta-tool envelopes. Disable it per registry with `registry.SetInputValidationEnabled(false)` to restore the pre-validation behavior.
- **Fail-open.** Anything the validator does not model passes through: schemas with no `properties`, unparseable schemas, `$ref` subtrees, values nested beyond the depth cap, and — for a schema level that omits `additionalProperties` — the treated default. Built-in schemas use a **closed** default (unknown keys rejected; they declare every parameter), while MCP-proxied tools use the JSON Schema spec default of an **open** set (an external server schema frequently omits `additionalProperties` while still accepting extra arguments). An explicit `additionalProperties: false` closes the set either way. The exported `ValidateToolInput` always applies the closed built-in default; hosts that pre-validate before dispatch should use `ValidateToolInputForCategory(tool, schema, input, category)` to get the same category-dependent default `Execute` applies (open for `SourceCategoryMCP`).

See [specs/domains/tool-system/README.md](../specs/domains/tool-system/README.md) for the validator's full rule set.

### MCP shadowing protection

A tool whose source category is MCP may **not** overwrite an already-registered non-MCP tool of the same name. `RegisterWithSourceCategory` returns an error in that case; the legacy `RegisterWithSource` path likewise skips the registration and returns an error. A built-in tool can always replace an MCP tool (clearing the stale MCP source), and an MCP server re-registering its own tools (reconnect) is allowed.

## Context helpers

Several values are passed to tools through `context.Context` rather than tool parameters. This keeps the LLM-facing schema clean while giving tools access to session-scoped state.

```go
// Workspace path — used by file tools to resolve relative paths.
ctx = tools.WithWorkspacePath(ctx, "/path/to/workspace")
ws := tools.WorkspacePathFrom(ctx) // "" if not set

// Temporary directory — scratch space for intermediate artifacts.
ctx = tools.WithTempDir(ctx, tmpDir)
tmp := tools.TempDirFrom(ctx)

// Additional allowed roots — auxiliary working directories treated as equal
// peers of the workspace and temp dir by every path-containment check.
ctx = tools.WithAllowedRoots(ctx, []string{"/aux/work", "/aux/cache"})
roots := tools.SessionRoots(ctx) // deduplicated union of workspace + temp + allowed roots

// Task context — the current task description.
ctx = tools.WithTaskContext(ctx, taskDesc)
desc := tools.TaskContextFrom(ctx)
```

Built-in file tools retrieve the workspace path via `WorkspacePathFrom(ctx)`, so always attach it before executing tasks that touch the filesystem. Path-locality checks — the `ToolJudge` fast-path, symlink classification, and shell working-directory validation — consult `SessionRoots(ctx)`, so any auxiliary working directory must be attached via `WithAllowedRoots` to be treated as an equal peer of the workspace and temp directory.

### Filtering tools by profile

When routing work to a sub-agent or restricting which tools an agent may call, `FilterToolsByProfile` narrows a descriptor list to an allowlist:

```go
func FilterToolsByProfile(allTools []tools.ToolDescriptor, allowedNames []string) []tools.ToolDescriptor
```

- `nil` allowlist → returns all tools (no filtering);
- empty slice → returns no tools;
- otherwise → only descriptors whose `Name` is in the allowlist.

```go
// Expose only read-only tools to a planning sub-agent.
readOnly := tools.FilterToolsByProfile(
    registry.List(),
    []string{"read_file", "list_directory", "glob", "ripgrep"},
)
```

## Custom tool implementation

This is a step-by-step guide using a `calculator` tool that evaluates arithmetic expressions. The same pattern applies to any custom tool.

### 1. Define the tool struct, embedding `BaseTool`

Embedding `BaseTool` gives you `Name`, `Description`, `InputSchema`, `DefaultPolicy`, `IsUntrusted`, and `Group` for free — you only implement `Execute`.

```go
package main

import (
    "context"
    "encoding/json"
    "fmt"

    "github.com/v0lka/sp4rk/tools"
)

// CalculatorTool evaluates simple arithmetic expressions.
type CalculatorTool struct {
    *tools.BaseTool
}
```

### 2. Write a constructor that sets the `BaseTool` fields

Set `ToolName`, `ToolDescription`, `Schema` (a JSON Schema), `Policy`, and `ToolGroup` (every tool must declare its capability group — see [ToolGroup](#toolgroup)).

```go
func NewCalculatorTool() *CalculatorTool {
    return &CalculatorTool{BaseTool: &tools.BaseTool{
        ToolName:        "calculator",
        ToolDescription: "Evaluate an arithmetic expression (supports +, -, *, /, parentheses). Example: calculator(expression=\"15 * 37 + 4\")",
        Schema: json.RawMessage(`{
            "type": "object",
            "properties": {
                "expression": {
                    "type": "string",
                    "description": "The arithmetic expression to evaluate, e.g. \"2 + 3 * 4\""
                }
            },
            "required": ["expression"]
        }`),
        Policy:    tools.PolicyAlwaysAllow,
        ToolGroup: tools.GroupSystem,
    }}
}
```

### 3. Implement `Execute`

Parse the JSON input, validate it, perform the work, and return a `ToolResult`. Use `ParseInputError` for JSON parse failures and `ErrorResult` (or an `IsError` result) for logical errors.

```go
func (t *CalculatorTool) Execute(_ context.Context, input json.RawMessage) (tools.ToolResult, error) {
    var params struct {
        Expression string `json:"expression"`
    }
    if err := json.Unmarshal(input, &params); err != nil {
        return tools.ParseInputError(err)
    }
    if params.Expression == "" {
        return tools.ToolResult{Content: "validation error: expression is required", IsError: true}, nil
    }

    result, err := evaluate(params.Expression)
    if err != nil {
        return tools.ToolResult{Content: fmt.Sprintf("evaluation error: %v", err), IsError: true}, nil
    }
    return tools.ToolResult{Content: fmt.Sprintf("%s = %g", params.Expression, result)}, nil
}
```

> **Note on `evaluate`:** `evaluate` is not a sp4rk symbol — it is the arithmetic evaluator from the examples module ([`examples/02-custom-tools/calculator.go`](../examples/02-custom-tools/calculator.go)). Supply your own implementation for whatever expression syntax your tool accepts; the steps here only compile as a single `package main` once it is defined.

### 4. Register the tool and run

The agent can only use tools that are in the registry. Register your custom tool alongside any built-in tools and a `finish` tool (required for task completion).

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"

    "github.com/v0lka/sp4rk"
    "github.com/v0lka/sp4rk/agent"
    "github.com/v0lka/sp4rk/llm"
    "github.com/v0lka/sp4rk/tools"
    "github.com/v0lka/sp4rk/tools/builtins"
)

func main() {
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
        log.Fatal(err)
    }
    defer func() { _ = fw.Shutdown() }()

    registry := fw.ToolRegistry()

    // Built-in tools.
    registry.Register(builtins.NewReadFileTool())
    registry.Register(builtins.NewWriteFileTool())
    registry.Register(builtins.NewListDirectoryTool())
    // The finish tool is required for task completion.
    registry.Register(agent.NewFinishTool())

    // Our custom calculator tool.
    registry.Register(NewCalculatorTool())

    // Set up a workspace so file tools know where to read/write.
    workspaceDir, err := os.MkdirTemp("", "example-*")
    if err != nil {
        log.Fatal(err)
    }
    defer func() { _ = os.RemoveAll(workspaceDir) }()

    ctx := tools.WithWorkspacePath(context.Background(), workspaceDir)

    systemPrompt := func(_ context.Context, _ string, _ llm.ModelMetadata) string {
        return fmt.Sprintf("You are a coding assistant working in %s. "+
            "You have a calculator tool for arithmetic and file tools for "+
            "reading/writing files. Call finish with a summary when done.",
            workspaceDir)
    }

    task := "Use the calculator tool to compute 17 * 23 + 100, then write " +
        "the result to a file called 'result.txt' in the workspace. " +
        "Finally, read the file back to verify its contents."

    result, err := fw.Execute(ctx, systemPrompt, &agent.NoopEvents{}, task)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println("Status:", result.Status)
    fmt.Println("Output:", result.Output)
}
```

### Error handling summary

| Situation | Return |
| --- | --- |
| JSON input failed to parse | `tools.ParseInputError(err)` → error `ToolResult`, `nil` error |
| Validation failure (missing/invalid field) | `tools.ToolResult{Content: "...", IsError: true}, nil` |
| Logical failure (e.g. division by zero) | `tools.ToolResult{Content: "...", IsError: true}, nil` |
| Infrastructure failure (panic, broken invariant) | `tools.ToolResult{}, err` (a Go error) |

Returning a Go `error` signals that the executor should treat the failure as infrastructure-level (and potentially retry or reflect); an `IsError` result is a normal, reportable tool failure that the agent can reason about.

## Schema sanitization

`StripParamsFromSchema` removes named properties from a JSON Schema's `properties` object and (if present) from `required`:

```go
func StripParamsFromSchema(schema json.RawMessage, paramsToRemove map[string]bool) (json.RawMessage, error)
```

It is used to hide parameters from the LLM — e.g. a source-specific field an MCP server expects but the model should not be asked to fill. The MCP gateway applies it through `GatewayConfig.SchemaSanitizer` (see [MCP integration](mcp-integration.md)); hosts can also call it directly before exposing a schema. If `paramsToRemove` is empty the schema is returned unchanged; invalid JSON yields an error.

## Built-in tools reference

All tools in the `builtins` package, plus `web_search` from its `builtins/websearch` sub-package:

```go
import (
    "github.com/v0lka/sp4rk/tools/builtins"
    "github.com/v0lka/sp4rk/tools/builtins/websearch"
)
```

Two further engine-shipped tools are registered from their own packages rather than `builtins`: `finish` (from `agent`, via `agent.NewFinishTool()`) and `read_skill_resource` (from `skills`, via `skills.NewReadSkillResourceTool(resolver)`). Both declare the `system` group.

| Tool name | Constructor | Description |
| --- | --- | --- |
| `read_file` | `NewReadFileTool()` | Reads and returns the contents of a file at the given path. Supports pagination via optional line range parameters. Output includes a metadata header with the file name, returned line range, and total line count. |
| `write_file` | `NewWriteFileTool()` | Creates or overwrites a file with the provided content. Parent directories are created automatically if they do not exist. Prefer `edit_file` for targeted changes. |
| `edit_file` | `NewEditFileTool()` | Performs a find-and-replace edit on an existing file. Locates a single exact occurrence of `old_string` and replaces it with `new_string`. Fails if the match is not found or matches more than once. |
| `delete_file` | `NewDeleteFileTool()` | Deletes a single file at the specified path. Fails if the path points to a directory — use `delete_directory` for directories. |
| `list_directory` | `NewListDirectoryTool()` | Lists the immediate contents of a directory, returning each entry's name, type (file or dir), and size in bytes. Does not recurse into subdirectories. |
| `create_directory` | `NewCreateDirectoryTool()` | Creates a directory at the specified path, including any necessary parent directories (like `mkdir -p`). Succeeds silently if the directory already exists. |
| `delete_directory` | `NewDeleteDirectoryTool()` | Deletes a directory at the specified path. `recursive` is a required boolean with no default: `recursive: false` deletes only an empty directory (failing loudly on a non-empty one), `recursive: true` removes the directory and all its contents. |
| `glob` | `NewGlobTool()` | Find files and directories by name using glob patterns. Supports `**` for recursive directory matching. Honours `.gitignore` and `.aiignore` rules when an `IgnoreChecker` is plumbed through tool context (see [Ignore filtering](#ignore-filtering) below). Symlinked directories are not traversed, and each walk is bounded by a result cap, an entry budget, and a wall-clock timeout (`NewGlobToolWithLimits(GlobLimits)` / `DefaultGlobLimits()`); a bound that fires returns the partial matches with a warning rather than an error. |
| `ripgrep` | `NewRipgrepTool()` | Search file contents using regex or literal patterns. Returns matches in `file:line: content` format with optional context lines. `rg` honours `.gitignore` natively; `.aiignore` (root and nested) is additionally enforced via the context `IgnoreChecker` when present (see [Ignore filtering](#ignore-filtering) below). Skips binary files. |
| `batch` | `NewBatchTool()` | Execute multiple tool calls sequentially in one turn. All calls execute in order even if one fails — errors are captured per-call and do not abort the batch. |
| `update_checklist` | `NewUpdateChecklistTool()` | Update the checklist for the current step (or the task as a whole). Call first to initialize, then after completing each item. Update ONE item at a time — call it again immediately after each single sub-task rather than batching several checks, so progress stays visible incrementally. Uses ASCII checkboxes only. |
| `tool_result_read` | `NewToolResultReadTool()` | Read a previously cached tool result in fragments using the hash from a truncation nudge. Retrieves more content from a truncated output without re-executing the original tool. |
| `store_fact` | `NewStoreFactTool()` | Store a fact with 3–10 keywords for later retrieval by yourself or other agents. Records important discoveries, decisions, or intermediate results. Secret-like content is rejected with a safe category label rather than exposing the detector pattern. |
| `search_facts` | `NewSearchFactsTool()` | Search stored facts by keywords. Returns facts matching any of the given keywords, ranked by relevance (most keyword matches first). |
| `read_step_output` | `NewReadStepOutputTool()` | Read the complete output of a specific completed step by its ID. Use when a dependency step's summary is insufficient and the full, untruncated result is needed. |
| `list_step_outputs` | `NewListStepOutputsTool()` | List all available step outputs with short previews (up to 200 characters each). Use to discover which completed step results are available. |
| `read_final_result` | `NewReadFinalResultTool()` | Read the final result of the previously completed task on the blackboard. Use to retrieve a prior exchange's outcome when it is not visible in the conversation history. |
| `read_attachment` | `NewReadAttachmentTool()` | Read the markdown content of a user-attached file by its ID. The attachment IDs are provided in the user message; use this to inspect files the user attached to the conversation (e.g. PDFs, spreadsheets, images). |
| `web_fetch` | `NewWebFetchTool(limits WebFetchLimits)` | Fetch a web page by URL and convert its HTML content to markdown. Only HTTP/HTTPS URLs are supported. Requests time out after 30 seconds by default; up to 10 redirects are followed. Transient failures (transport errors, 408/429/5xx) are retried `WebFetchLimits.Retries` times (default 2; 0 disables retrying), each retry doubling the timeout. Supports paginated reading. An image URL — a payload whose `Content-Type` is `image/*` or whose magic bytes show png/jpeg/gif/webp (detection sniffs the payload; the header is never trusted for the decode decision — an `image/*` type outside png/jpeg/gif/webp, e.g. svg/bmp, routes to the image path and is refused there rather than converted) — is instead normalized to an RGB JPEG (long side ≤1568px, quality 90, transparency composited over white) and returned as one image block plus a short caption; image-path refusals and decode failures are execution-class errors. |
| `web_search` | `websearch.NewTool(provider, limits)` | Search the web and return a list of results with titles, URLs, and text snippets. Uses a pluggable `SearchProvider` — see [Web search providers](#web-search-providers) below. |
| `bash_exec` | `NewBashExecTool(blacklist []string) (*BashExecTool, error)` | Execute shell commands via `bash -c`. Use for build commands, running scripts, installing packages, git operations, and system tasks. Returns combined stdout and stderr. Commands time out after 60 seconds by default (configurable up to 120s). Available on Unix only (`!windows` build tag). The `blacklist` parameter is the **host-supplied** regex list (hosts typically ship it empty and call it the blocklist — no patterns ship in the engine); deterministic safety comes from the [flowsh criteria](tool-safety.md#shell-command-analysis-flowsh), which the host attaches per call. |
| `posh_exec` | `NewPoshExecTool(blacklist []string) (*PoshExecTool, error)` | Execute commands via `powershell.exe -NoProfile -NonInteractive -Command`. Windows counterpart of `bash_exec`: same blocklist/Judge model (host-supplied pattern list + flowsh criteria), timeout, and working-directory containment. Returns combined stdout and stderr. Commands time out after 60 seconds by default (configurable up to 120s). Available on Windows only (`windows` build tag). |
| `semantic_search` | `NewVectorSearchTool(searchFunc VectorSearchFunc, waitFunc VectorSearchWaitFunc)` | Search the project codebase using hybrid (vector + BM25) similarity matching. Finds code by meaning and intent as well as by literal symbol/keyword match. Returns file paths, line ranges, fused relevance scores, and content previews. |

> **Note on `semantic_search`:** the type is `VectorSearchTool`, but the name exposed to the LLM is `semantic_search`. Its constructor requires a `VectorSearchFunc` (performs the search) and a `VectorSearchWaitFunc` (blocks until the vector index is ready), both provided by the backend layer at wiring time.
>
> **Note on SSRF protection:** the `netcheck.go` file in the `builtins` package provides private-network detection helpers (`isPrivateIP`, `resolveHostIsPrivate`) consumed by `web_fetch` to guard against SSRF. It is not itself a registered tool.

### Ignore filtering

`glob` and `ripgrep` honour `.gitignore` and `.aiignore` rules through a single shared ignore authority — the `IgnoreChecker` plumbed through tool context by the host application. The checker is typically built from `ignore.Multi` over the workspace and any work-directory roots, so both tools agree on what is hidden.

```go
import (
    "github.com/v0lka/sp4rk/ignore"
    "github.com/v0lka/sp4rk/tools"
)

// Build a multi-root resolver over the workspace and a work directory.
checker, err := ignore.NewMulti(logger, workspace, workDir)
if err != nil {
    return err
}
// Attach it to tool context. glob/ripgrep consult tools.IgnoreCheckerFrom(ctx)
// and skip ignored paths.
ctx := tools.WithIgnoreChecker(ctx, checker)
```

Behaviour to keep in mind:

- **Opt-in, no regression.** `tools.IgnoreCheckerFrom(ctx)` returns `nil` when no checker is attached. Both tools then keep their pre-ignore behaviour (`rg` still honours `.gitignore` natively; `glob` does not filter). Wiring the checker is additive.
- **glob** resolves each `doublestar.GlobWalk` entry to an absolute path and drops it when `checker.Ignored(absEntry, isDir)` is true. An ignored entry returns plain `nil`, not `fs.SkipDir`, so the directory is *not* pruned: the walk still descends into it and each child is dropped individually by the same ancestor-aware checker. Ignored subtrees therefore still consume the `GlobLimits.MaxEntries` budget and the walk timeout.
- **ripgrep** relies on `rg`'s native `.gitignore` handling and additionally **post-filters** every emitted match *and* context-line path through the same `IgnoreChecker`. This catches `.aiignore` rules (root *and* nested) and any resolver-only rule `rg` cannot see. `rg` still searches the matched files; the tool discards their matches afterwards. For the typical secret-suppression use case (a few `.aiignore` entries) the cost is negligible.

See [Utilities → ignore](utilities.md#ignore) for the resolver's pattern semantics, limitations (negation patterns are unsupported), and its dependency on `pathutil` for symlink-aware path canonicalization.

### Tool name constants

The `tools` package exports name constants for tools that need special handling in the executor (truncation hints, caching, etc.):

```go
const (
    ToolReadFile  = "read_file"
    ToolWriteFile = "write_file"
    ToolEditFile  = "edit_file"
    ToolRipgrep   = "ripgrep"
    ToolGrep      = "grep"
    ToolGlob      = "glob"
    ToolWebFetch  = "web_fetch"
    ToolBashExec  = "bash_exec"
    ToolPoshExec  = "posh_exec"
    ToolBatch     = "batch"
    // ToolResultRead reads fragments of cached tool results by hash; the
    // executor rewrites its display name to "<original_tool> (cached)".
    ToolResultRead = "tool_result_read"
)
```

The package also exports `IsShellExecTool(name)`, reporting whether `name` is one of the shell-executing built-ins (`bash_exec`, `posh_exec`).

### Web search providers

The `web_search` tool lives in the `tools/builtins/websearch` sub-package and uses a pluggable `SearchProvider` interface so you can choose the backend that fits your needs:

```go
type SearchProvider interface {
    Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error)
    Name() string
}
```

Five providers are included:

| Provider | Constructor | API key required | Notes |
| --- | --- | --- | --- |
| **Brave** | `websearch.NewBraveProviderWithClient(apiKey, timeout, client)` | Yes (`BRAVE_API_KEY`) | Brave Search API |
| **Tavily** | `websearch.NewTavilyProviderWithClient(apiKey, timeout, client)` | Yes (`TAVILY_API_KEY`) | Tavily Search API |
| **Exa** | `websearch.NewExaProviderWithClient(apiKey, timeout, client)` | Yes (`EXA_API_KEY`) | Exa Search API |
| **DuckDuckGo** | `websearch.NewDuckDuckGoProviderWithClient(timeout, client)` | No | HTML scraping; no API key needed |
| **SearXNG** | `websearch.NewSearXNGProviderWithClient(baseURL, timeout, client)` | No | Self-hosted SearXNG instance's JSON API; an empty `baseURL` selects `websearch.DefaultSearxngBaseURL` (`http://127.0.0.1:8888`). The instance must enable JSON output (`settings.yml` → `search.formats: [html, json]`) |

Each constructor accepts a `time.Duration` timeout and an optional `*http.Client` (pass `nil` for the default client); the keyed providers take the API key first and SearXNG takes its instance base URL first. `Name()` returns `"brave"`, `"tavily"`, `"exa"`, `"duckduckgo"`, or `"searxng"`. All five refuse to follow HTTP redirects. The `SearchResult` struct is provider-agnostic:

```go
type SearchResult struct {
    Title   string
    URL     string
    Snippet string
}
```

**Usage example:**

```go
import (
    "github.com/v0lka/sp4rk/tools/builtins"
    "github.com/v0lka/sp4rk/tools/builtins/websearch"
)

// DuckDuckGo requires no API key — simplest setup
provider := websearch.NewDuckDuckGoProviderWithClient(
    30*time.Second, // timeout
    nil,            // default HTTP client
)
tool := websearch.NewTool(provider, builtins.DefaultWebSearchLimits())
registry.Register(tool)
```

The `WebSearchLimits` struct controls the default maximum result count and timeout:

```go
type WebSearchLimits struct {
    MaxResults int           // default: 5
    Timeout    time.Duration // default: 30s
}
```

Use `builtins.DefaultWebSearchLimits()` for sensible defaults, or construct a custom `WebSearchLimits` to override them (`websearch.Limits` is a type alias for it). The tool is constructed with `Untrusted: true` on its embedded `BaseTool`, so `IsUntrusted()` reports true — a `memory.ContextWindow` built with `InjectionDefenseEnabled: true` then wraps its output in `<untrusted-content>` tags as a prompt injection defense. That flag is a `ContextWindow`-level opt-in which `sp4rk.Framework` does not set, so on the Framework path the automatic wrap is off; call `security.WrapUntrustedContent` explicitly inside the tool's own `Execute` instead (see [Security](security.md)).

## Configurable limits & timeouts

Several built-in tools accept a limits/timeouts struct so you can cap resource use instead of relying on the defaults. Each comes with a `Default*` constructor and a `New*With…` tool constructor that takes the override:

```go
import "github.com/v0lka/sp4rk/tools/builtins"
```

### BashTimeouts (`bash_exec` / `posh_exec`)

```go
type BashTimeouts struct {
    MaxTimeout time.Duration // max allowed timeout for a command (default: 120s)
    WaitDelay  time.Duration // grace period for pipe readers after process kill (default: 5s)
}

func DefaultBashTimeouts() BashTimeouts

// Constructors that accept the override:
func NewBashExecToolWithTimeouts(blacklist []string, timeouts BashTimeouts) (*BashExecTool, error)
func NewPoshExecToolWithTimeouts(blacklist []string, timeouts BashTimeouts) (*PoshExecTool, error)

// Constructors that also pin the launch wrapper (an operator-supplied tools.ShellInvocation):
func NewBashExecToolWithInvocation(blacklist []string, timeouts BashTimeouts, invocation tools.ShellInvocation) (*BashExecTool, error)
func NewPoshExecToolWithInvocation(blacklist []string, timeouts BashTimeouts, invocation tools.ShellInvocation) (*PoshExecTool, error)
```

`NewBashExecTool(blacklist)` / `NewPoshExecTool(blacklist)` use `DefaultBashTimeouts()`.

### FileLimits (`read_file` / `edit_file`)

```go
type FileLimits struct {
    ReadDefaultLines int // lines returned when no explicit range is given (default: 2000)
    MaxLineBytes     int // per-line byte cap; overlong lines are truncated, 0 = no cap (default: 1 MiB)
    MaxWindowLines   int // hard cap on lines per call, even for explicit ranges, 0 = no cap (default: 50000)
    MaxEditFileBytes int // size cap on a file edit_file will read and rewrite; 0 falls back to safeio.ReadFile's DefaultMaxFileSize (10 MiB) (default: 64 MiB)
}

func DefaultFileLimits() FileLimits
func NewReadFileToolWithLimits(limits FileLimits) *ReadFileTool
func NewEditFileToolWithLimits(limits FileLimits) *EditFileTool
```

`NewReadFileTool()` and `NewEditFileTool()` use `DefaultFileLimits()`.

### RipgrepLimits (`ripgrep`)

```go
type RipgrepLimits struct {
    Timeout time.Duration // timeout for a search operation (default: 60s)
}

func DefaultRipgrepLimits() RipgrepLimits
func NewRipgrepToolWithLimits(limits RipgrepLimits) *RipgrepTool
func NewRipgrepToolWithPath(limits RipgrepLimits, rgPath string) *RipgrepTool // pin a specific rg binary
```

`NewRipgrepTool()` uses `DefaultRipgrepLimits()` and locates `rg` on `PATH`. `NewRipgrepToolWithPath` pins a specific binary path — useful when `rg` is bundled alongside your app rather than installed system-wide.

### WebFetchLimits (`web_fetch`)

```go
type WebFetchLimits struct {
    Timeout time.Duration // timeout for HTTP requests; doubled on each retry attempt (default: 30s)
    Retries int           // number of retries after the initial attempt; 0 disables retrying (default: 2)
}

func DefaultWebFetchLimits() WebFetchLimits
func NewWebFetchTool(limits WebFetchLimits) *WebFetchTool
func NewWebFetchToolWithClient(limits WebFetchLimits, client *http.Client) *WebFetchTool
```

A non-positive `Timeout` is replaced by `DefaultWebFetchLimits().Timeout` — unlike other knobs, "no limit" is never a valid `web_fetch` timeout.

The image path carries its own package-level bounds (`imageutil.go`), not `WebFetchLimits` fields: the payload cap mirrors the fetch body cap (`maxWebFetchBodyBytes` = 10 MiB), the decode ceiling is 8000px on either header dimension (refused via `image.DecodeConfig` before any pixel is decoded — a decompression guard, not a provider limit), and the normalized output long side is 1568px at JPEG quality 90. One image is returned per call; page line-range parameters do not apply to it.

### GlobLimits (`glob`)

```go
type GlobLimits struct {
    MaxEntries int           // max filesystem entries visited before the walk is aborted, 0 = no entry budget (default: 500000)
    MaxResults int           // max matching paths collected before the walk is aborted, 0 = unlimited (default: 10000)
    Timeout    time.Duration // wall-clock timeout for a single glob walk, 0 = no timeout (default: 30s)
}

func DefaultGlobLimits() GlobLimits
func NewGlobToolWithLimits(limits GlobLimits) *GlobTool
func NewGlobToolWithLimitsOverride(limits GlobLimits) *GlobTool // honours an all-zero struct verbatim (no default substitution)
```

`NewGlobTool()` uses `DefaultGlobLimits()`. `NewGlobToolWithLimits` replaces a completely zero `GlobLimits` with the defaults; `NewGlobToolWithLimitsOverride` performs no substitution, for a host that distinguishes "unset" from "explicitly zero on every knob".

> The `WebSearchLimits` struct follows the same pattern and is documented with `web_search` above.

## Related: execution-context intelligence

The `tools` package also ships centralized safety and context machinery consulted during tool execution: the **LLM-backed `ToolJudge`**, **file coherence** (cross-session conflict detection), **environment info (`EnvInfo`)**, and **symlink detection**. These are covered in [Tool Safety & Execution Context](tool-safety.md).
