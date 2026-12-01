package builtins

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/v0lka/sp4rk/agent"
)

// ---------------------------------------------------------------------------
// parseAndValidateTodoList
// ---------------------------------------------------------------------------

func TestParseAndValidateTodoList_Valid(t *testing.T) {
	input := "- [ ] Task one\n- [x] Task two\n- [ ] Task three"
	result := parseAndValidateTodoList(input)
	if !result.Valid {
		t.Fatalf("expected valid, got error: %s", result.Error)
	}
	if len(result.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(result.Items))
	}
	if result.Items[0].Text != "Task one" || result.Items[0].Checked {
		t.Errorf("item 0 mismatch: %+v", result.Items[0])
	}
	if result.Items[1].Text != "Task two" || !result.Items[1].Checked {
		t.Errorf("item 1 mismatch: %+v", result.Items[1])
	}
	if result.Items[2].Text != "Task three" || result.Items[2].Checked {
		t.Errorf("item 2 mismatch: %+v", result.Items[2])
	}
}

func TestParseAndValidateTodoList_Empty(t *testing.T) {
	result := parseAndValidateTodoList("")
	if result.Valid {
		t.Fatal("expected invalid for empty input")
	}
	if !strings.Contains(result.Error, "empty") {
		t.Errorf("expected empty error, got %q", result.Error)
	}
}

func TestParseAndValidateTodoList_Nested(t *testing.T) {
	input := "- [ ] Parent\n  - [ ] Child"
	result := parseAndValidateTodoList(input)
	if result.Valid {
		t.Fatal("expected invalid for nested list")
	}
	if !strings.Contains(result.Error, "nested") {
		t.Errorf("expected nested error, got %q", result.Error)
	}
}

func TestParseAndValidateTodoList_InvalidCheckbox(t *testing.T) {
	input := "- [ ] Valid\n- [*] Invalid\n- plain bullet"
	result := parseAndValidateTodoList(input)
	if result.Valid {
		t.Fatal("expected invalid for bad checkbox formats")
	}
	if !strings.Contains(result.Error, "invalid checkbox format") {
		t.Errorf("expected checkbox format error, got %q", result.Error)
	}
}

func TestParseAndValidateTodoList_UnicodeCheckbox(t *testing.T) {
	input := "- [ ] Valid\n- ☑ Unicode"
	result := parseAndValidateTodoList(input)
	if result.Valid {
		t.Fatal("expected invalid for unicode checkbox")
	}
}

func TestParseAndValidateTodoList_BlankLinesIgnored(t *testing.T) {
	input := "- [ ] Task one\n\n- [x] Task two\n"
	result := parseAndValidateTodoList(input)
	if !result.Valid {
		t.Fatalf("expected valid, got error: %s", result.Error)
	}
	if len(result.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(result.Items))
	}
}

// ---------------------------------------------------------------------------
// UpdateChecklistTool.Execute
// ---------------------------------------------------------------------------

func TestUpdateChecklistTool_ExecuteValid(t *testing.T) {
	var capturedStepID string
	var capturedItems []agent.TodoItem

	ctx := context.Background()
	ctx = agent.WithStepID(ctx, "step_42")
	ctx = agent.WithStepTodoUpdateFunc(ctx, func(stepID string, items []agent.TodoItem) {
		capturedStepID = stepID
		capturedItems = items
	})

	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A\n- [x] B"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if capturedStepID != "step_42" {
		t.Errorf("expected step_id step_42, got %q", capturedStepID)
	}
	if len(capturedItems) != 2 {
		t.Fatalf("expected 2 items, got %d", len(capturedItems))
	}
	if !strings.Contains(result.Content, "step_42") {
		t.Errorf("result should mention step_id, got %q", result.Content)
	}
}

func TestUpdateChecklistTool_ExecuteStandaloneNoStepID(t *testing.T) {
	var capturedStepID string
	var capturedItems []agent.TodoItem

	ctx := context.Background()
	ctx = agent.WithStepTodoUpdateFunc(ctx, func(stepID string, items []agent.TodoItem) {
		capturedStepID = stepID
		capturedItems = items
	})

	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A\n- [x] B"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	// Standalone: stepID is empty, but the callback is still invoked so the
	// UI can render a standalone checklist card.
	if capturedStepID != "" {
		t.Errorf("expected empty step_id for standalone, got %q", capturedStepID)
	}
	if len(capturedItems) != 2 {
		t.Fatalf("expected 2 items, got %d", len(capturedItems))
	}
	if strings.Contains(result.Content, "step") {
		t.Errorf("standalone result should not mention step, got %q", result.Content)
	}
}

func TestUpdateChecklistTool_ExecuteWithExplicitStepID(t *testing.T) {
	var capturedStepID string
	var capturedItems []agent.TodoItem

	// No step ID in context — the explicit step_id parameter should be used instead.
	ctx := context.Background()
	ctx = agent.WithStepTodoUpdateFunc(ctx, func(stepID string, items []agent.TodoItem) {
		capturedStepID = stepID
		capturedItems = items
	})

	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A\n- [x] B", StepID: "step_99"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if capturedStepID != "step_99" {
		t.Errorf("expected step_id 'step_99', got %q", capturedStepID)
	}
	if len(capturedItems) != 2 {
		t.Fatalf("expected 2 items, got %d", len(capturedItems))
	}
	if !strings.Contains(result.Content, "step_99") {
		t.Errorf("result should mention step_id, got %q", result.Content)
	}
}

func TestUpdateChecklistTool_ExecuteExplicitStepIDOverridesContext(t *testing.T) {
	var capturedStepID string

	// Context has step_42, but explicit step_id parameter should win.
	ctx := context.Background()
	ctx = agent.WithStepID(ctx, "step_42")
	ctx = agent.WithStepTodoUpdateFunc(ctx, func(stepID string, items []agent.TodoItem) {
		capturedStepID = stepID
	})

	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A", StepID: "step_override"})

	_, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if capturedStepID != "step_override" {
		t.Errorf("expected step_id 'step_override' to override context, got %q", capturedStepID)
	}
}

func TestUpdateChecklistTool_ExecuteNoUpdateFunc(t *testing.T) {
	ctx := context.Background()
	ctx = agent.WithStepID(ctx, "step_1")
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if !strings.Contains(result.Content, "step_1") {
		t.Errorf("result should mention step_id, got %q", result.Content)
	}
}

func TestUpdateChecklistTool_ExecuteStandaloneNoUpdateFunc(t *testing.T) {
	ctx := context.Background()
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A\n- [x] B"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	// No update func, no step ID — should still succeed (standalone, headless).
	if !strings.Contains(result.Content, "Checklist updated") {
		t.Errorf("result should mention checklist updated, got %q", result.Content)
	}
}

func TestUpdateChecklistTool_ExecuteInvalidFormat(t *testing.T) {
	ctx := context.Background()
	ctx = agent.WithStepID(ctx, "step_1")
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "bad format"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected error result for invalid format")
	}
	if !strings.Contains(result.Content, "Invalid checklist format") {
		t.Errorf("expected format error message, got %q", result.Content)
	}
}

func TestUpdateChecklistTool_ExecuteInvalidJSON(t *testing.T) {
	tool := NewUpdateChecklistTool()
	result, err := tool.Execute(context.Background(), []byte(`{invalid`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected error result for invalid JSON")
	}
}

func TestUpdateChecklistTool_GuardRejectsStandaloneWhenPlanDeclared(t *testing.T) {
	ctx := context.Background()
	// Guard simulates "plan declared, standalone checklist rejected".
	ctx = agent.WithChecklistGuard(ctx, func(stepID string) string {
		if stepID == "" {
			return "a plan has been declared; pass step_id"
		}
		return ""
	})
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A\n- [ ] B"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected error result — guard should reject standalone checklist")
	}
	if !strings.Contains(result.Content, "step_id") {
		t.Errorf("guard rejection message should mention step_id, got %q", result.Content)
	}
}

func TestUpdateChecklistTool_GuardAllowsStepScopedWhenPlanDeclared(t *testing.T) {
	ctx := context.Background()
	ctx = agent.WithChecklistGuard(ctx, func(stepID string) string {
		if stepID == "" {
			return "a plan has been declared; pass step_id"
		}
		return ""
	})
	ctx = agent.WithStepID(ctx, "step_1")
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A\n- [ ] B"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("guard should allow step-scoped checklist, got error: %s", result.Content)
	}
}

func TestUpdateChecklistTool_GuardNotSet_AcceptsStandalone(t *testing.T) {
	// No guard in context — standalone checklist should be accepted.
	ctx := context.Background()
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [ ] A"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("expected success without guard, got: %s", result.Content)
	}
}

func TestUpdateChecklistTool_ResultContainsReminderWhenUnchecked(t *testing.T) {
	ctx := context.Background()
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [x] A\n- [ ] B"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.Content)
	}
	if !strings.Contains(result.Content, "1/2 done") {
		t.Errorf("result should show 1/2 done, got %q", result.Content)
	}
	if !strings.Contains(result.Content, "Remember to call update_checklist again") {
		t.Errorf("result should contain incremental-update reminder, got %q", result.Content)
	}
}

func TestUpdateChecklistTool_ResultNoReminderWhenAllChecked(t *testing.T) {
	ctx := context.Background()
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: "- [x] A\n- [x] B"})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.Content)
	}
	if strings.Contains(result.Content, "Remember to call") {
		t.Errorf("all-checked checklist should not contain reminder, got %q", result.Content)
	}
}

// ---------------------------------------------------------------------------
// Double-encoded JSON-array normalization (todo_list sent as "[…]")
// ---------------------------------------------------------------------------

// TestNormalizeTodoListInput pins the repair for the double-encoding
// pathology: a JSON array of strings inside the string parameter is joined
// back into the intended multi-line checklist; anything else passes through
// unchanged (content validation still owns it).
func TestNormalizeTodoListInput(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"plain checklist untouched", "- [ ] A\n- [x] B", "- [ ] A\n- [x] B"},
		{"leading whitespace untouched", "  - [ ] A", "  - [ ] A"},
		{"double-encoded array of items", `["- [ ] A", "- [x] B"]`, "- [ ] A\n- [x] B"},
		{"array with surrounding spaces", `  ["- [ ] A"]  `, "- [ ] A"},
		{"single-element array", `["- [x] Only"]`, "- [x] Only"},
		{"multi-line element preserved", `["- [ ] A\n- [x] B"]`, "- [ ] A\n- [x] B"},
		{"empty array normalizes to empty", "[]", ""},
		{"empty-string element normalizes to blank line", `["- [ ] A", ""]`, "- [ ] A\n"},
		{"markdown-style bracket line untouched", "[x] not json", "[x] not json"},
		{"array with non-string element untouched", `["- [ ] A", 42]`, `["- [ ] A", 42]`},
		{"malformed json array untouched", "[unclosed", "[unclosed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeTodoListInput(tt.input); got != tt.want {
				t.Errorf("normalizeTodoListInput(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// TestUpdateChecklistTool_AcceptsDoubleEncodedArray reproduces the field
// pathology (a model serializing the checklist as a JSON array of strings
// inside the string parameter): the call must succeed and emit the parsed
// items, not reject with a line-format error.
func TestUpdateChecklistTool_AcceptsDoubleEncodedArray(t *testing.T) {
	var capturedItems []agent.TodoItem
	ctx := agent.WithStepTodoUpdateFunc(context.Background(), func(stepID string, items []agent.TodoItem) {
		capturedItems = items
	})
	tool := NewUpdateChecklistTool()
	input, _ := json.Marshal(UpdateChecklistInput{
		TodoList: `["- [ ] Analyze existing code", "- [ ] Implement core logic", "- [x] Add tests"]`,
	})

	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("double-encoded array must be normalized and accepted, got: %s", result.Content)
	}
	if len(capturedItems) != 3 {
		t.Fatalf("expected 3 items, got %d", len(capturedItems))
	}
	if capturedItems[0].Text != "Analyze existing code" || capturedItems[0].Checked {
		t.Errorf("item 0 mismatch: %+v", capturedItems[0])
	}
	if capturedItems[2].Text != "Add tests" || !capturedItems[2].Checked {
		t.Errorf("item 2 mismatch: %+v", capturedItems[2])
	}
	if !strings.Contains(result.Content, "1/3 done") {
		t.Errorf("result should show 1/3 done, got %q", result.Content)
	}
}

// TestUpdateChecklistTool_RejectionQuotesReceivedInput pins the other half of
// the fix: a rejection quotes the bytes as sent (bounded, Go-quoted), so the
// model can diff its own arguments against the required shape.
func TestUpdateChecklistTool_RejectionQuotesReceivedInput(t *testing.T) {
	tool := NewUpdateChecklistTool()
	raw := `["- [ ] A", 42]` // array with a non-string element cannot normalize
	input, _ := json.Marshal(UpdateChecklistInput{TodoList: raw})

	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected error result for a non-normalizable array")
	}
	if !strings.Contains(result.Content, "Received todo_list") {
		t.Errorf("rejection must quote the received input, got %q", result.Content)
	}
	if !strings.Contains(result.Content, strconv.Quote(raw)) {
		t.Errorf("rejection must quote the raw bytes as sent %q, got %q", raw, result.Content)
	}
}

// TestUpdateChecklistTool_RejectionQuotesEmptyAndLong pins the excerpt
// bounding: an empty todo_list is named as such; a long one is cut at the
// rune-safe cap with an ellipsis marker and never embedded whole.
func TestUpdateChecklistTool_RejectionQuotesEmptyAndLong(t *testing.T) {
	tool := NewUpdateChecklistTool()

	result, err := tool.Execute(context.Background(), mustJSON(t, UpdateChecklistInput{TodoList: ""}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "(empty)") {
		t.Errorf("empty todo_list must be named in the rejection, got %q", result.Content)
	}

	// A long NON-checklist text exceeds the 200-rune cap: the excerpt is cut
	// rune-safe with an ellipsis marker and never embedded whole.
	long := strings.Repeat("just plain text, not a checkbox item at all\n", 20)
	result, err = tool.Execute(context.Background(), mustJSON(t, UpdateChecklistInput{TodoList: long}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected error result")
	}
	if !strings.Contains(result.Content, "(truncated to ~200 chars)") {
		t.Errorf("rejection must bound the excerpt, got %q", result.Content)
	}
	if !strings.Contains(result.Content, "…") {
		t.Errorf("truncated excerpt must carry the ellipsis marker, got %q", result.Content)
	}
	if strings.Contains(result.Content, long) {
		t.Errorf("long input must not be embedded whole, got %q", result.Content)
	}
}

// mustJSON marshals v for a test, failing the test on error.
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}
