package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	sdktools "github.com/v0lka/sp4rk/tools"
)

func TestTool_DefaultPolicy(t *testing.T) {
	// Create a minimal Tool for testing
	server := &Server{} // We need a minimal server, but DefaultPolicy doesn't use it
	tool := NewTool(server, ToolInfo{
		Name:        "test_tool",
		Description: "A test MCP tool",
		InputSchema: []byte(`{"type": "object"}`),
	})

	if tool.DefaultPolicy() != sdktools.PolicyUserConfirm {
		t.Errorf("expected DefaultPolicy() to return PolicyUserConfirm, got %v", tool.DefaultPolicy())
	}
}

func TestTool_ImplementsToolInterface(t *testing.T) {
	// Compile-time check that Tool implements tools.Tool interface
	var _ sdktools.Tool = (*Tool)(nil)
}

func TestTool_Execute_InvalidJSON(t *testing.T) {
	server := newServer("test")
	tool := NewTool(server, ToolInfo{
		Name:        "test_tool",
		Description: "A test tool",
		InputSchema: []byte(`{"type": "object"}`),
	})

	// Invalid JSON should return an error result (not a Go error)
	result, err := tool.Execute(context.Background(), []byte(`{invalid json}`))
	if err != nil {
		t.Fatalf("Execute should not return Go error for invalid JSON, got: %v", err)
	}
	if !result.IsError {
		t.Error("expected IsError=true for invalid JSON input")
	}
	if !strings.Contains(result.Content, "failed to parse input") {
		t.Errorf("unexpected error content: %s", result.Content)
	}
}

func TestTool_Execute_NilClient(t *testing.T) {
	server := newServer("test")
	tool := NewTool(server, ToolInfo{
		Name:        "test_tool",
		Description: "A test tool",
		InputSchema: []byte(`{"type": "object"}`),
	})

	// Calling execute on a disconnected server should return error result
	result, err := tool.Execute(context.Background(), []byte(`{"key": "value"}`))
	if err != nil {
		t.Fatalf("Execute should not return Go error, got: %v", err)
	}
	if !result.IsError {
		t.Error("expected IsError=true for disconnected server")
	}
	if !strings.Contains(result.Content, "MCP tool call failed") {
		t.Errorf("unexpected error content: %s", result.Content)
	}
}

func TestTool_Execute_EmptyInput(t *testing.T) {
	server := newServer("test")
	tool := NewTool(server, ToolInfo{
		Name:        "test_tool",
		Description: "A test tool",
		InputSchema: []byte(`{"type": "object"}`),
	})

	// Empty input should still attempt to call (and fail due to nil client)
	result, err := tool.Execute(context.Background(), []byte{})
	if err != nil {
		t.Fatalf("Execute should not return Go error, got: %v", err)
	}
	if !result.IsError {
		t.Error("expected IsError=true for disconnected server")
	}
}

func TestTool_Execute_NilInput(t *testing.T) {
	server := newServer("test")
	tool := NewTool(server, ToolInfo{
		Name:        "test_tool",
		Description: "A test tool",
		InputSchema: []byte(`{"type": "object"}`),
	})

	// Nil input should still attempt to call (and fail due to nil client)
	result, err := tool.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("Execute should not return Go error, got: %v", err)
	}
	if !result.IsError {
		t.Error("expected IsError=true for disconnected server")
	}
}

func TestExtractTextFromContent_TextContent(t *testing.T) {
	content := mcp.NewTextContent("hello world")
	text, block := extractTextFromContent(content)
	if text != "hello world" {
		t.Errorf("expected 'hello world', got %q", text)
	}
	if block != nil {
		t.Errorf("text content must not produce an image block, got %+v", block)
	}
}

func TestExtractTextFromContent_EmptyText(t *testing.T) {
	content := mcp.NewTextContent("")
	// Empty text from GetTextFromContent, then AsTextContent also empty, then falls through to JSON marshal
	text, block := extractTextFromContent(content)
	// Result is empty for empty text content — function handles this gracefully without panicking.
	if text != "" {
		t.Errorf("expected empty result for empty text content, got %q", text)
	}
	if block != nil {
		t.Errorf("empty text content must not produce an image block, got %+v", block)
	}
}

func TestExtractTextFromContent_ImageContent(t *testing.T) {
	content := mcp.NewImageContent(mustTestImageB64(t, 8, 6), "image/png")
	text, block := extractTextFromContent(content)
	// Image content maps into the image channel, never into the text.
	if text != "" {
		t.Errorf("expected empty text for image content, got %q", text)
	}
	if block == nil {
		t.Fatal("expected an image block for image content")
	}
	if block.Type != "image" {
		t.Errorf("expected block type 'image', got %q", block.Type)
	}
	// The payload is normalized through the shared pipeline: a real
	// decodable JPEG carrying the source dimensions.
	if w, h := decodeNormalizedJPEG(t, block.ImageB64); w != 8 || h != 6 {
		t.Errorf("normalized block = %dx%d, want the source 8x6", w, h)
	}
	if block.MediaType != "image/jpeg" {
		t.Errorf("expected normalized block MediaType 'image/jpeg', got %q", block.MediaType)
	}
}

func TestExtractTextFromContent_ImageContent_Invalid(t *testing.T) {
	t.Run("empty-data", func(t *testing.T) {
		text, block := extractTextFromContent(mcp.NewImageContent("", "image/png"))
		if block != nil {
			t.Errorf("an image without data must not produce a block, got %+v", block)
		}
		if !strings.Contains(text, "empty image data") {
			t.Errorf("expected a drop notice, got %q", text)
		}
	})
	t.Run("empty-mime", func(t *testing.T) {
		text, block := extractTextFromContent(mcp.NewImageContent("base64data", ""))
		if block != nil {
			t.Errorf("an image without a MIME type must not produce a block, got %+v", block)
		}
		if !strings.Contains(text, "missing MIME type") {
			t.Errorf("expected a drop notice, got %q", text)
		}
	})
}

func TestExtractTextFromContent_AudioContent(t *testing.T) {
	content := mcp.NewAudioContent("audiodata", "audio/mp3")
	text, block := extractTextFromContent(content)
	// Audio content keeps the legacy behavior: JSON dump in the text channel.
	if text == "" {
		t.Error("expected non-empty result for audio content JSON fallback")
	}
	if !strings.Contains(text, "audiodata") {
		t.Errorf("expected result to contain audio data, got: %s", text)
	}
	if block != nil {
		t.Errorf("audio content must not produce an image block, got %+v", block)
	}
}

func TestConvertMCPResult_EmptyContent(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{},
		IsError: false,
	})
	if result.Content != "" {
		t.Errorf("expected empty content, got %q", result.Content)
	}
	if result.IsError {
		t.Error("expected IsError=false")
	}
}

func TestConvertMCPResult_StructuredContent(t *testing.T) {
	structured := map[string]any{
		"key":   "value",
		"count": float64(42),
	}
	result := convertMCPResult(&mcp.CallToolResult{
		Content:           []mcp.Content{},
		StructuredContent: structured,
		IsError:           false,
	})
	// When no text content but structured content exists, it should be JSON marshaled
	if result.Content == "" {
		t.Error("expected structured content to be serialized")
	}
	if !strings.Contains(result.Content, "value") {
		t.Errorf("expected content to contain 'value', got: %s", result.Content)
	}
	if !strings.Contains(result.Content, "42") {
		t.Errorf("expected content to contain '42', got: %s", result.Content)
	}
}

func TestConvertMCPResult_StructuredContent_IgnoredWhenTextPresent(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewTextContent("text result"),
		},
		StructuredContent: map[string]any{"key": "should-be-ignored"},
		IsError:           false,
	})
	// Text content should take precedence
	if result.Content != "text result" {
		t.Errorf("expected 'text result', got %q", result.Content)
	}
	if strings.Contains(result.Content, "should-be-ignored") {
		t.Error("structured content should be ignored when text content is present")
	}
}

func TestConvertMCPResult_ImageContent(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewImageContent(mustTestImageB64(t, 8, 6), "image/png"),
		},
		IsError: false,
	})
	// Image-only result: the payload rides the image channel as blocks, the
	// text channel stays empty (no JSON dump).
	if result.Content != "" {
		t.Errorf("expected empty text for an image-only result, got %q", result.Content)
	}
	if len(result.Images) != 1 {
		t.Fatalf("expected 1 image block, got %d", len(result.Images))
	}
	if w, h := decodeNormalizedJPEG(t, result.Images[0].ImageB64); w != 8 || h != 6 {
		t.Errorf("normalized block = %dx%d, want the source 8x6", w, h)
	}
	if result.Images[0].Type != "image" || result.Images[0].MediaType != "image/jpeg" {
		t.Errorf("unexpected image block: %+v", result.Images[0])
	}
}

func TestConvertMCPResult_MixedContent(t *testing.T) {
	img := mustTestImageB64(t, 8, 6)
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewTextContent("first line"),
			mcp.NewTextContent("second line"),
			mcp.NewImageContent(img, "image/png"),
		},
		IsError: false,
	})
	// Mixed result: text in Content, blocks in Images, no base64 leak into text.
	if !strings.Contains(result.Content, "first line") {
		t.Errorf("expected content to contain 'first line', got: %s", result.Content)
	}
	if !strings.Contains(result.Content, "second line") {
		t.Errorf("expected content to contain 'second line', got: %s", result.Content)
	}
	if strings.Contains(result.Content, img) {
		t.Errorf("base64 payload must not leak into the text channel, got: %s", result.Content)
	}
	if len(result.Images) != 1 {
		t.Fatalf("expected 1 image block, got %+v", result.Images)
	}
	if w, h := decodeNormalizedJPEG(t, result.Images[0].ImageB64); w != 8 || h != 6 {
		t.Errorf("normalized block = %dx%d, want the source 8x6", w, h)
	}
}

func TestNewTool_WithSanitizer(t *testing.T) {
	server := newServer("test-mcp")
	info := ToolInfo{
		Name:        "search_graph",
		Description: "Search the code graph",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"project":{"type":"string"},"name_pattern":{"type":"string"}},"required":["project"]}`),
	}

	sanitizer := func(source string, schema json.RawMessage) json.RawMessage {
		if source != "test-mcp" {
			return schema
		}
		result, err := sdktools.StripParamsFromSchema(schema, map[string]bool{"project": true})
		if err != nil {
			return schema
		}
		return result
	}

	tool := NewTool(server, info, sanitizer)

	// Verify the tool's InputSchema no longer has "project"
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(tool.InputSchema(), &schema); err != nil {
		t.Fatalf("tool schema is not valid JSON: %v", err)
	}

	var props map[string]json.RawMessage
	if err := json.Unmarshal(schema["properties"], &props); err != nil {
		t.Fatalf("properties is not valid JSON: %v", err)
	}
	if _, ok := props["project"]; ok {
		t.Error("'project' should be stripped from tool schema")
	}
	if _, ok := props["name_pattern"]; !ok {
		t.Error("'name_pattern' should still be present in tool schema")
	}

	// "required" should no longer contain "project"
	var required []string
	if err := json.Unmarshal(schema["required"], &required); err != nil {
		t.Fatalf("required is not valid JSON: %v", err)
	}
	for _, r := range required {
		if r == "project" {
			t.Error("'project' should be stripped from required in tool schema")
		}
	}
}

func TestNewTool_WithNilSanitizer(t *testing.T) {
	server := newServer("test-server")
	info := ToolInfo{
		Name:        "test_tool",
		Description: "A test tool",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}}}`),
	}

	tool := NewTool(server, info, nil)
	if string(tool.InputSchema()) != string(info.InputSchema) {
		t.Errorf("expected schema unchanged with nil sanitizer")
	}
}

func TestNewTool_SanitizerSkippedForOtherSource(t *testing.T) {
	server := newServer("other-server")
	info := ToolInfo{
		Name:        "some_tool",
		Description: "A tool",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"project":{"type":"string"}}}`),
	}

	// Sanitizer that only strips project for test-mcp source
	sanitizer := func(source string, schema json.RawMessage) json.RawMessage {
		if source != "test-mcp" {
			return schema
		}
		result, err := sdktools.StripParamsFromSchema(schema, map[string]bool{"project": true})
		if err != nil {
			return schema
		}
		return result
	}

	tool := NewTool(server, info, sanitizer)

	// Schema should be unchanged for non-test-mcp server
	if string(tool.InputSchema()) != string(info.InputSchema) {
		t.Errorf("expected schema unchanged for non-test-mcp server, got %s", tool.InputSchema())
	}
}
