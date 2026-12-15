package sp4rk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/sp4rk/orchestration"
)

// TestFramework_StopTools_Classic verifies the classic Config path preserves
// ExecutionConfig.StopTools (the field the conductor wiring reads).
func TestFramework_StopTools_Classic(t *testing.T) {
	fw, err := New(Config{
		LLM:       LLMConfig{Providers: []llm.ProviderEntry{dummyProvider()}},
		Execution: ExecutionConfig{StopTools: []string{"declare_done", "submit_verdict"}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = fw.Shutdown() })
	got := strings.Join(fw.cfg.Execution.StopTools, ",")
	if got != "declare_done,submit_verdict" {
		t.Errorf("ExecutionConfig.StopTools = %q, want %q", got, "declare_done,submit_verdict")
	}
}

// TestFramework_StopTools_WithConfigBase verifies a StopTools set on a base
// Config flows through the builder's mergeConfig untouched (escape hatch).
func TestFramework_StopTools_WithConfigBase(t *testing.T) {
	base := Config{
		LLM:       LLMConfig{Providers: []llm.ProviderEntry{dummyProvider()}},
		Execution: ExecutionConfig{StopTools: []string{"declare_done"}},
	}
	fw, err := NewF().Config(base).Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { _ = fw.Shutdown() })
	if len(fw.cfg.Execution.StopTools) != 1 || fw.cfg.Execution.StopTools[0] != "declare_done" {
		t.Errorf("ExecutionConfig.StopTools = %v, want [declare_done]", fw.cfg.Execution.StopTools)
	}

	// Default: no stop tools.
	def := testFramework(t)
	if len(def.cfg.Execution.StopTools) != 0 {
		t.Errorf("ExecutionConfig.StopTools = %v by default, want empty", def.cfg.Execution.StopTools)
	}
}

// declareDoneTool is a minimal host-provided ordinary tool used as a stop
// tool: executing it successfully is the run's turn boundary.
type declareDoneTool struct{}

func (declareDoneTool) Name() string        { return "declare_done" }
func (declareDoneTool) Description() string { return "Declare the task done." }
func (declareDoneTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"note":{"type":"string"}},"required":["note"]}`)
}
func (declareDoneTool) Execute(_ context.Context, input json.RawMessage) (tools.ToolResult, error) {
	var in struct {
		Note string `json:"note"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return tools.ParseInputError(err)
	}
	return tools.ToolResult{Content: "declared done: " + in.Note}, nil
}
func (declareDoneTool) DefaultPolicy() tools.ToolPolicy { return tools.PolicyAlwaysAllow }
func (declareDoneTool) IsUntrusted() bool               { return false }

// stopToolLLMStub serves one canned Chat Completions response: assistant text
// plus a declare_done tool call. One response is all a stop-tool run needs —
// the successful call terminates the loop.
func stopToolLLMStub(t *testing.T) *httptest.Server {
	t.Helper()
	body := `{"id":"x","object":"chat.completion","created":1,"model":"gpt-4o",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"Everything checks out; declaring done.",` +
		`"tool_calls":[{"id":"call-1","type":"function","function":{"name":"declare_done","arguments":"{\"note\":\"all good\"}"}}]},` +
		`"finish_reason":"tool_calls"}],` +
		`"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "chat/completions") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
}

// TestFramework_StopTools_ReachesExecutor is the acceptance-criterion test:
// Config.Execution.StopTools set on the Framework must reach the executor via
// NewConductor → Conductor.Run → agent.Executor.SetStopTools, proven end to
// end — a stubbed OpenAI-compatible endpoint returns a declare_done tool
// call, the tool executes successfully, and the run TERMINATES on it instead
// of looping: Status=success, Output=the tool's observation, Summary=the
// model's final text. Without the wiring, the loop would continue and the
// stub's single canned response would be exhausted (the run would error or
// return a non-terminal result).
func TestFramework_StopTools_ReachesExecutor(t *testing.T) {
	srv := stopToolLLMStub(t)
	t.Cleanup(srv.Close)

	fw, err := New(Config{
		LLM: LLMConfig{Providers: []llm.ProviderEntry{
			OpenAICompatible("stub", srv.URL, "test-key", "gpt-4o"),
		}},
		Execution: ExecutionConfig{StopTools: []string{"declare_done"}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = fw.Shutdown() })

	fw.ToolRegistry().Register(declareDoneTool{})

	result, err := fw.Execute(
		t.Context(),
		func(_ context.Context, _ string, _ llm.ModelMetadata) string { return "test system prompt" },
		nil,
		"do the thing",
	)
	if err != nil {
		t.Fatalf("Execute: unexpected error: %v", err)
	}
	if result == nil {
		t.Fatal("expected a non-nil result")
	}
	if result.Status != orchestration.ExecutionStatusSuccess {
		t.Errorf("Status = %q, want %q (a stop-tool run is Finished)", result.Status, orchestration.ExecutionStatusSuccess)
	}
	if !strings.Contains(result.Output, "declared done: all good") {
		t.Errorf("Output = %q, want the stop tool's observation %q", result.Output, "declared done: all good")
	}
	if !strings.Contains(result.Summary, "declaring done") {
		t.Errorf("Summary = %q, want the model's final text %q", result.Summary, "Everything checks out; declaring done.")
	}
}
