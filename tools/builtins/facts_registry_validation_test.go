package builtins

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/v0lka/sp4rk/tools"
)

// TestFactsTools_KeywordsSchemaDeclaresArrayOnly pins the narrowed schema:
// "keywords" declares the "array" type alone, so the catalog no longer
// whispers that a bare string form is acceptable. The decoders' comma-string
// coercion stays as silent defense-in-depth repair; the registry's
// pre-dispatch validation is the loud first gate that self-corrects the model.
func TestFactsTools_KeywordsSchemaDeclaresArrayOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		tool tools.Tool
	}{
		{"store_fact", NewStoreFactTool()},
		{"search_facts", NewSearchFactsTool()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var schema struct {
				Properties struct {
					Keywords struct {
						Type any `json:"type"`
					} `json:"keywords"`
				} `json:"properties"`
			}
			if err := json.Unmarshal(tc.tool.InputSchema(), &schema); err != nil {
				t.Fatalf("unmarshal %s schema: %v", tc.name, err)
			}
			typ, ok := schema.Properties.Keywords.Type.(string)
			if !ok {
				t.Fatalf("keywords.type = %v (%T), want the string \"array\" (no union)", schema.Properties.Keywords.Type, schema.Properties.Keywords.Type)
			}
			if typ != "array" {
				t.Errorf("keywords.type = %q, want \"array\"", typ)
			}
		})
	}
}

// TestFactsTools_RegistryRejectsStringKeywords verifies that the default
// execution path (ToolRegistry.Execute, which validates input before
// dispatch) rejects the comma-separated *string* form of "keywords" as an
// invalid_call carrying the schema digest, so the model rebuilds the call as
// a JSON array. The tools' own decoders still coerce that form when a call
// reaches them (defense-in-depth), but validation refuses it first.
func TestFactsTools_RegistryRejectsStringKeywords(t *testing.T) {
	tests := []struct {
		name string
		tool tools.Tool
		in   string
	}{
		{
			name: "store_fact",
			tool: NewStoreFactTool(),
			in:   `{"keywords":"auth, middleware, policy","content":"x"}`,
		},
		{
			name: "search_facts",
			tool: NewSearchFactsTool(),
			in:   `{"keywords":"auth, config"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := tools.NewToolRegistry()
			reg.Register(tt.tool)

			// ValidateInput is the executor's batch pre-flight hook: the
			// string form must fail there with a type-mismatch reason too.
			vErr := reg.ValidateInput(tt.tool.Name(), json.RawMessage(tt.in))
			if vErr == nil {
				t.Fatal("ValidateInput accepted the string keywords form, want a type-mismatch error")
			}
			if !strings.Contains(vErr.Error(), `must be of type array, got string`) {
				t.Fatalf("ValidateInput error must name the array type, got: %v", vErr)
			}

			res, err := reg.Execute(context.Background(), tt.tool.Name(), json.RawMessage(tt.in))
			if err != nil {
				t.Fatalf("unexpected Go error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("string keywords form must be rejected, got success: %q", res.Content)
			}
			if res.ErrorKind != tools.ToolErrorInvalidCall {
				t.Fatalf("ErrorKind = %q, want %q (the model must fix its arguments)", res.ErrorKind, tools.ToolErrorInvalidCall)
			}
			if !strings.Contains(res.Content, "must be of type array, got string") {
				t.Fatalf("rejection must name the type mismatch, got: %q", res.Content)
			}
			// The tool body never runs: no fact store is attached in this
			// context, so its "not available" path would prove validation
			// let the call through.
			if strings.Contains(res.Content, "Fact store not available") {
				t.Fatalf("rejected call must not reach the tool body, got: %q", res.Content)
			}
		})
	}
}
