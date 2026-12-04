# Human-in-the-Loop in the Framework

> **Moved to fl1nt.** The `HITLHandler` interface, `HITLToolDecision`, `StepLimitResponse` and `NoopHITLHandler` are documented in the fl1nt documentation set: [fl1nt/docs/hitl.md](https://github.com/v0lka/fl1nt/blob/main/docs/hitl.md). The contract lives in `fl1nt/agent`, and `sp4rk/agent` re-exports it.

What stays here is how a handler is wired into a framework run.

## Integration

The HITL handler is passed to the framework via `Config.HITL`. A `nil` value uses the defaults (`NoopHITLHandler`).

```go
fw, err := sp4rk.New(sp4rk.Config{
    LLM: sp4rk.LLMConfig{
        Providers: []llm.ProviderEntry{{
            Name:         "anthropic",
            ProviderType: "anthropic",
            APIKey:       os.Getenv("ANTHROPIC_API_KEY"),
            Models:       []string{"claude-sonnet-4-5"},
        }},
    },
    Execution: sp4rk.ExecutionConfig{
        MaxSteps: 10, // low limit to demonstrate OnStepLimit
    },
    // HITL is the human-in-the-loop handler. Nil means defaults
    // (allow all tool calls, deny step extensions).
    HITL: NewConfirmingHITL([]string{
        "write_file",
        "delete_file",
        "create_directory",
        "bash_exec",
    }),
})
```

You can also set the handler directly on an `Executor` via `SetHITLHandler` (nil-safe):

```go
exec := agent.NewExecutor(/* ... */, agent.WithHITL(nil)) // nil handler → NoopHITLHandler
exec.SetHITLHandler(&myHITLHandler{})
```

> **`Config.HITL` does not discharge the registry's `PolicyUserConfirm` gate.** HITL runs first, at the executor level, and the registry's own confirmation gate still applies afterwards — so confirmation-gated built-ins (`write_file`, `delete_file`, `create_directory`, `bash_exec`) additionally need a `Config.ConfirmFunc` or a `registry.SetPolicyOverride(name, tools.PolicyAlwaysAllow)`, otherwise the registry denies the call even after the user approved it (see [policy enforcement in Execute](https://github.com/v0lka/fl1nt/blob/main/docs/tools.md#policy-enforcement-in-execute-fail-closed)).

## Complete ConfirmingHITL example

The following example implements a `ConfirmingHITL` handler that prompts on stdin whenever the agent tries to use a "dangerous" tool. It is interactive — it reads `y`/`n` from stdin.

```go
package main

import (
    "bufio"
    "context"
    "encoding/json"
    "fmt"
    "log"
    "os"
    "strings"

    "github.com/v0lka/sp4rk"
    "github.com/v0lka/sp4rk/agent"
    "github.com/v0lka/fl1nt/llm"
    "github.com/v0lka/fl1nt/tools"
    "github.com/v0lka/fl1nt/tools/builtins"
)

// ConfirmingHITL implements agent.HITLHandler. It allows all tool calls
// by default but prompts for confirmation on a configurable denylist of
// "dangerous" tool names.
type ConfirmingHITL struct {
    // DangerousTools lists tool names that require explicit confirmation.
    DangerousTools map[string]bool

    // reader is used for stdin prompts.
    reader *bufio.Reader
}

// NewConfirmingHITL creates a HITL handler that confirms calls to the
// given dangerous tool names.
func NewConfirmingHITL(dangerousTools []string) *ConfirmingHITL {
    dangerous := make(map[string]bool, len(dangerousTools))
    for _, name := range dangerousTools {
        dangerous[name] = true
    }
    return &ConfirmingHITL{
        DangerousTools: dangerous,
        reader:         bufio.NewReader(os.Stdin),
    }
}

// OnToolCall is invoked before every tool call that is dispatched to the
// registry (the finish and outer batch meta-tools are intercepted first;
// each batch sub-call is gated individually). It can:
//   - Allow the call as-is (Allow=true, ModifiedInput=nil)
//   - Deny the call (Allow=false)
//   - Modify the input (Allow=true, ModifiedInput=non-nil)
func (h *ConfirmingHITL) OnToolCall(_ context.Context, toolName string, input json.RawMessage) (*agent.HITLToolDecision, error) {
    // Non-dangerous tools are allowed immediately.
    if !h.DangerousTools[toolName] {
        return &agent.HITLToolDecision{Allow: true}, nil
    }

    // Pretty-print the tool call for the user.
    fmt.Printf("\n⚠️  APPROVAL REQUIRED\n")
    fmt.Printf("   Tool: %s\n", toolName)
    fmt.Printf("   Input: %s\n", formatJSON(input))
    fmt.Printf("   Allow? [y/N]: ")

    line, _ := h.reader.ReadString('\n')
    line = strings.TrimSpace(strings.ToLower(line))

    if line == "y" || line == "yes" {
        fmt.Printf("   ✅ Allowed\n")
        return &agent.HITLToolDecision{Allow: true, Reason: "user approved"}, nil
    }

    fmt.Printf("   ❌ Denied\n")
    return &agent.HITLToolDecision{
        Allow:  false,
        Reason: "user denied this tool call",
    }, nil
}

// OnStepLimit is invoked when the agent exhausts its step budget or a
// circuit breaker fires. The handler decides whether to grant more steps
// or terminate execution.
func (h *ConfirmingHITL) OnStepLimit(_ context.Context, currentStep, maxSteps int, reason string) (agent.StepLimitResponse, error) {
    fmt.Printf("\n⏰ STEP LIMIT REACHED (step %d/%d", currentStep, maxSteps)
    if reason != "" {
        fmt.Printf(", reason: %s", reason)
    }
    fmt.Printf(")\n   Grant one more step? [y/N]: ")

    line, _ := h.reader.ReadString('\n')
    line = strings.TrimSpace(strings.ToLower(line))

    if line == "y" || line == "yes" {
        fmt.Printf("   ✅ One more step granted\n")
        return agent.StepLimitAllowOnce, nil
    }

    fmt.Printf("   🛑 Execution stopped\n")
    return agent.StepLimitDeny, nil
}

// formatJSON pretty-prints a JSON RawMessage for display.
func formatJSON(raw json.RawMessage) string {
    var v any
    if err := json.Unmarshal(raw, &v); err != nil {
        return string(raw)
    }
    pretty, err := json.MarshalIndent(v, "   ", "  ")
    if err != nil {
        return string(raw)
    }
    return string(pretty)
}

func run() error {
    // Create the Framework with our custom HITL handler.
    // The handler is passed via Config.HITL.
    fw, err := sp4rk.New(sp4rk.Config{
        LLM: sp4rk.LLMConfig{
            Providers: []llm.ProviderEntry{{
                Name:         "anthropic",
                ProviderType: "anthropic",
                APIKey:       os.Getenv("ANTHROPIC_API_KEY"),
                Models:       []string{"claude-sonnet-4-5"},
            }},
        },
        Execution: sp4rk.ExecutionConfig{
            MaxSteps: 10, // low limit to demonstrate OnStepLimit
        },
        // HITL is the human-in-the-loop handler. Nil means defaults
        // (allow all tool calls, deny step extensions).
        HITL: NewConfirmingHITL([]string{
            "write_file",
            "delete_file",
            "create_directory",
            "bash_exec",
        }),
    })
    if err != nil {
        return fmt.Errorf("failed to create framework: %w", err)
    }
    defer func() { _ = fw.Shutdown() }()

    // Register tools — including dangerous ones that will trigger confirmation.
    registry := fw.ToolRegistry()
    registry.Register(builtins.NewReadFileTool())
    registry.Register(builtins.NewWriteFileTool())
    registry.Register(builtins.NewDeleteFileTool())
    registry.Register(builtins.NewListDirectoryTool())
    registry.Register(builtins.NewCreateDirectoryTool())
    registry.Register(agent.NewFinishTool())

    // Confirmation here is handled by the HITL handler at the executor level
    // (OnToolCall above). The registry itself is FAIL-CLOSED for
    // PolicyUserConfirm tools — write_file, delete_file and create_directory
    // all declare it — so without a ConfirmFunc it would deny them outright.
    // Relax the registry-level policy for exactly the tools the handler
    // already gates, so the user is asked once instead of the call being
    // denied after approval.
    for _, name := range []string{"write_file", "delete_file", "create_directory"} {
        registry.SetPolicyOverride(name, tools.PolicyAlwaysAllow)
    }

    // Set up workspace
    workspaceDir, err := os.MkdirTemp("", "sdk-example-hitl-*")
    if err != nil {
        return fmt.Errorf("failed to create temp dir: %w", err)
    }
    defer func() { _ = os.RemoveAll(workspaceDir) }()

    fmt.Printf("Workspace: %s\n", workspaceDir)
    fmt.Println("This example is INTERACTIVE — you will be asked to approve tool calls.")
    fmt.Println("Press y + Enter to allow, or just Enter to deny.")
    fmt.Println()

    ctx := tools.WithWorkspacePath(context.Background(), workspaceDir)

    systemPrompt := func(_ context.Context, _ string, _ llm.ModelMetadata) string {
        return fmt.Sprintf(`You are a file management assistant working in %s.
Create a file called "notes.txt" with some content, then delete it.
Use the available file tools. Call finish when done.`, workspaceDir)
    }

    task := "Create a file called notes.txt with the text 'Hello HITL!', then delete it."

    result, err := fw.Execute(ctx, systemPrompt, &agent.NoopEvents{}, task)
    if err != nil {
        return fmt.Errorf("execution failed: %w", err)
    }

    fmt.Println("\n═══════════════════════════════════════════")
    fmt.Println("Status:", result.Status)
    fmt.Println("Output:", result.Output)
    fmt.Println("═══════════════════════════════════════════")
    return nil
}

func main() {
    if err := run(); err != nil {
        log.Fatalf("%v", err)
    }
}
```

## Auto-approve pattern

For non-interactive deployments (e.g. CI or batch processing), you typically want to auto-approve tool calls while still enforcing a policy denylist. The embed-and-override pattern with `NoopHITLHandler` makes this concise:

```go
// autoApproveHITL allows everything except a configured denylist.
// OnStepLimit is inherited from NoopHITLHandler (denies extensions).
type autoApproveHITL struct {
    agent.NoopHITLHandler
    deniedTools map[string]bool
}

func (h *autoApproveHITL) OnToolCall(_ context.Context, name string, _ json.RawMessage) (*agent.HITLToolDecision, error) {
    if h.deniedTools[name] {
        return &agent.HITLToolDecision{Allow: false, Reason: name + " is blocked by policy"}, nil
    }
    return &agent.HITLToolDecision{Allow: true}, nil
}
```

Wire it into the framework the same way:

```go
fw, err := sp4rk.New(sp4rk.Config{
    // ...
    HITL: &autoApproveHITL{
        deniedTools: map[string]bool{"delete_directory": true}, // block destructive ops
    },
})
```

## Design notes

- **Every registry-dispatched tool call is intercepted.** `OnToolCall` fires before *every* tool the executor dispatches through the registry, including read-only ones. Filter by `toolName` if you only want to confirm destructive operations. The executor-intercepted meta-tools are the exception: `finish` is handled terminally before the hook, and `batch` is expanded first, with each sub-call then intercepted individually — so a gate wired for "all tool calls" never sees `finish`, nor the outer `batch` call itself.
- **Modification is powerful.** `ModifiedInput` lets you enforce invariants (e.g. clamping line ranges, redirecting paths) without denying the call. The modified input replaces the model's arguments verbatim.
- **Step-limit reasons.** When `OnStepLimit` fires with a non-empty `reason`, a circuit breaker (not plain budget exhaustion) triggered the pause. You can use this to decide whether more steps are likely to help. See [Agent Executor](agent-executor.md#circuit-breakers) for the breaker thresholds.
- **Promptness matters.** Because handlers run on the executor loop, a slow handler delays the entire agent. For interactive handlers, read input with a timeout or respect `ctx.Done()`.
