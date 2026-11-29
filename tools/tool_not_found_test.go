package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// TestToolNotFoundResultAliasHints pins the full observed alias set: every
// alias whose canonical tool is available (and in scope — none is attached
// here, so availability alone decides) appends the canonical-catalog-name
// hint to the unchanged invalid_call result.
func TestToolNotFoundResultAliasHints(t *testing.T) {
	aliases := map[string]string{
		"bash":              "bash_exec",
		"run_command":       "bash_exec",
		"shell":             "bash_exec",
		"rg":                "ripgrep",
		"grep":              "ripgrep",
		"list_final_result": "read_final_result",
	}
	for name, canonical := range aliases {
		t.Run(name, func(t *testing.T) {
			result := ToolNotFoundResult(context.Background(), name, func(candidate string) bool {
				return candidate == canonical
			})
			if !result.IsError || result.ErrorKind != ToolErrorInvalidCall {
				t.Errorf("ToolNotFoundResult(%q) = %+v, want IsError with ErrorKind %q", name, result, ToolErrorInvalidCall)
			}
			if !strings.HasPrefix(result.Content, "tool not found: "+name) {
				t.Errorf("ToolNotFoundResult(%q).Content = %q, want the unchanged tool-not-found prefix", name, result.Content)
			}
			hint := fmt.Sprintf("; use the exact catalog name %q in batch.calls[].tool or as the direct tool call name", canonical)
			if !strings.Contains(result.Content, hint) {
				t.Errorf("ToolNotFoundResult(%q).Content = %q, want the alias hint %q", name, result.Content, hint)
			}
			if strings.Contains(result.Content, "functions. namespace") {
				t.Errorf("ToolNotFoundResult(%q).Content = %q, want no functions.-namespace tail on the alias hint", name, result.Content)
			}
		})
	}
}

// TestToolNotFoundResultAliasHintRespectsCatalogScope mirrors the functions.
// prefix gate: the canonical tool exists in the registry (available returns
// true) but sits outside this run's catalog scope, so the hint must never
// point outside the grant.
func TestToolNotFoundResultAliasHintRespectsCatalogScope(t *testing.T) {
	ctx := WithCatalogScope(context.Background(), []string{"read_file", "list_directory", "finish"})
	result := ToolNotFoundResult(ctx, "bash", func(string) bool { return true })
	if result.Content != "tool not found: bash" {
		t.Errorf("ToolNotFoundResult(bash, out-of-scope canonical) Content = %q, want the bare not-found without any hint", result.Content)
	}
}

// TestToolNotFoundResultAliasHintUnavailableCanonical mirrors the functions.
// prefix gate: an alias whose canonical tool fails the available predicate
// silently yields no hint.
func TestToolNotFoundResultAliasHintUnavailableCanonical(t *testing.T) {
	result := ToolNotFoundResult(context.Background(), "rg", func(string) bool { return false })
	if result.Content != "tool not found: rg" {
		t.Errorf("ToolNotFoundResult(rg, unavailable canonical) Content = %q, want the bare not-found without any hint", result.Content)
	}
	// Without an available predicate at all the gate refuses the same way.
	result = ToolNotFoundResult(context.Background(), "shell", nil)
	if result.Content != "tool not found: shell" {
		t.Errorf("ToolNotFoundResult(shell, nil available) Content = %q, want the bare not-found without any hint", result.Content)
	}
}

// TestToolNotFoundResultFunctionsPrefixPrecedence: "bash" is itself an alias,
// but the functions.-stripped candidate is available, so the prefix
// suggestion fires and no alias suggestion is appended.
func TestToolNotFoundResultFunctionsPrefixPrecedence(t *testing.T) {
	result := ToolNotFoundResult(context.Background(), "functions.bash", func(candidate string) bool {
		return candidate == "bash"
	})
	if !strings.Contains(result.Content, `"bash"`) || !strings.Contains(result.Content, "without adding the functions. namespace") {
		t.Errorf("ToolNotFoundResult(functions.bash) Content = %q, want the functions.-prefix hint for the stripped candidate", result.Content)
	}
	if strings.Contains(result.Content, "bash_exec") {
		t.Errorf("ToolNotFoundResult(functions.bash) Content = %q, want no alias hint alongside the prefix hint", result.Content)
	}
}

// TestExecuteAliasHintNeverDispatches wires the alias hint through the real
// registry path: the unknown name produces the invalid_call result with the
// hint and never dispatches the canonical tool.
func TestExecuteAliasHintNeverDispatches(t *testing.T) {
	reg := NewToolRegistry()
	executions := 0
	tool := newMockTool("bash_exec", "executes commands")
	tool.execFn = func(context.Context, json.RawMessage) (ToolResult, error) {
		executions++
		return ToolResult{Content: "executed"}, nil
	}
	reg.Register(tool)

	result, err := reg.Execute(context.Background(), "shell", json.RawMessage(`{}`))
	if err != nil || !result.IsError || result.ErrorKind != ToolErrorInvalidCall || !strings.Contains(result.Content, `"bash_exec"`) {
		t.Errorf("Execute(shell) = %+v, %v, want invalid_call with the bash_exec alias hint", result, err)
	}
	if executions != 0 {
		t.Errorf("executions = %d, want 0 (the alias hint never dispatches)", executions)
	}
}
