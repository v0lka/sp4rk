package llm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/liushuangls/go-anthropic/v2"

	"github.com/v0lka/sp4rk/security"
)

// The per-protocol tool-image matrix (ADR-015 follow-up): a tool result may
// carry images (ToolResult.Images → Message.ContentBlocks). Every protocol
// renders them differently:
//
//	Anthropic           → NATIVE image blocks inside tool_result content
//	OpenAI chat         → DEGRADED into a synthetic user turn strictly AFTER
//	                      the tool message ("[image from <tool> call N]")
//	OpenAI /responses   → same, as input items after function_call_output
//	Google              → NATIVE inlineData in functionResponse parts when
//	                      enabled; DEGRADED into an adjacent user turn otherwise
//
// Every protocol additionally downgrades when the resolved model cannot
// consume images (ChatRequest.VisionDowngrade): each image becomes the
// "[image omitted: model lacks vision]" text placeholder in place, and no
// image data reaches the wire.

const (
	toolImgContent = "screenshot pixels"
	toolImgB64     = "iVBORw0KGgoAAAANS"
	toolImgCallID  = "call-img-1"
	toolImgName    = "screenshot"
)

// toolImageMsg builds a tool-role message carrying n image blocks, the shape
// memory.ContextWindow renders for a ToolResult.Images-bearing step.
func toolImageMsg(content string, n int) Message {
	blocks := make([]ContentBlock, 0, n)
	for i := 0; i < n; i++ {
		blocks = append(blocks, ContentBlock{Type: "image", MediaType: "image/png", ImageB64: toolImgB64})
	}
	return Message{Role: "tool", Content: content, ToolCallID: toolImgCallID, ContentBlocks: blocks}
}

// assistantToolCallMsg builds the assistant turn whose tool call produced a
// tool result (the turn degradation labels resolve their tool name from).
func assistantToolCallMsg() Message {
	return Message{
		Role: "assistant",
		ToolCalls: []ToolCall{{
			ID:    toolImgCallID,
			Name:  toolImgName,
			Input: json.RawMessage(`{"path":"shot.png"}`),
		}},
	}
}

// ---------------------------------------------------------------------------
// Anthropic: native tool_result images
// ---------------------------------------------------------------------------

func TestAnthropicToolResultImagesNative(t *testing.T) {
	p, _ := NewAnthropicProvider(AnthropicProviderConfig{APIKey: "test-key"})

	got, err := p.convertMessage(toolImageMsg(toolImgContent, 2), nil, false)
	if err != nil {
		t.Fatalf("convertMessage unexpected error: %v", err)
	}
	if got.Role != anthropic.RoleUser {
		t.Fatalf("role = %q, want user", got.Role)
	}
	if len(got.Content) != 1 {
		t.Fatalf("got %d content blocks, want 1 (single tool_result)", len(got.Content))
	}
	tr := got.Content[0].MessageContentToolResult
	if tr == nil {
		t.Fatal("expected a tool_result content block")
	}
	if tr.ToolUseID == nil || *tr.ToolUseID != toolImgCallID {
		t.Errorf("tool_use_id = %v, want %q", tr.ToolUseID, toolImgCallID)
	}
	if len(tr.Content) != 3 {
		t.Fatalf("tool_result carries %d inner blocks, want 3 (text + 2 images)", len(tr.Content))
	}
	if tr.Content[0].Type != anthropic.MessagesContentTypeText || tr.Content[0].GetText() != toolImgContent {
		t.Errorf("inner block 0 = %v, want text %q", tr.Content[0].Type, toolImgContent)
	}
	for i := 1; i < 3; i++ {
		blk := tr.Content[i]
		if blk.Type != anthropic.MessagesContentTypeImage {
			t.Fatalf("inner block %d type = %q, want image", i, blk.Type)
		}
		if blk.Source == nil || blk.Source.MediaType != "image/png" || blk.Source.Data != toolImgB64 {
			t.Errorf("inner block %d source = %+v, want base64 image/png %q", i, blk.Source, toolImgB64)
		}
	}
}

// Byte-stability: a tool result WITHOUT images must render exactly the legacy
// shape (one tool_result with one text block) — the same bytes the pre-images
// wire carried — so Anthropic cache breakpoints keep prefix-matching.
func TestAnthropicToolResultNoImagesLegacyShape(t *testing.T) {
	p, _ := NewAnthropicProvider(AnthropicProviderConfig{APIKey: "test-key"})

	got, err := p.convertMessage(Message{Role: "tool", Content: toolImgContent, ToolCallID: toolImgCallID}, nil, false)
	if err != nil {
		t.Fatalf("convertMessage unexpected error: %v", err)
	}
	if len(got.Content) != 1 || got.Content[0].MessageContentToolResult == nil {
		t.Fatalf("want a single tool_result block, got %+v", got.Content)
	}
	tr := got.Content[0].MessageContentToolResult
	if len(tr.Content) != 1 || tr.Content[0].GetText() != toolImgContent {
		t.Fatalf("tool_result inner content = %+v, want one text block %q", tr.Content, toolImgContent)
	}
}

func TestAnthropicToolResultVisionDowngrade(t *testing.T) {
	p, _ := NewAnthropicProvider(AnthropicProviderConfig{APIKey: "test-key"})

	got, err := p.convertMessage(toolImageMsg(toolImgContent, 2), nil, true)
	if err != nil {
		t.Fatalf("convertMessage unexpected error: %v", err)
	}
	if len(got.Content) != 1 || got.Content[0].MessageContentToolResult == nil {
		t.Fatalf("want a single tool_result block, got %+v", got.Content)
	}
	tr := got.Content[0].MessageContentToolResult
	want := toolImgContent + "\n" + VisionOmittedPlaceholder + "\n" + VisionOmittedPlaceholder
	if len(tr.Content) != 1 || tr.Content[0].GetText() != want {
		t.Fatalf("tool_result inner content = %+v, want one text block %q", tr.Content, want)
	}
	for _, blk := range got.Content {
		if blk.Type == anthropic.MessagesContentTypeImage {
			t.Fatal("vision-downgraded tool result must not carry an image block")
		}
	}
}

func TestAnthropicUserMessageVisionDowngrade(t *testing.T) {
	p, _ := NewAnthropicProvider(AnthropicProviderConfig{APIKey: "test-key"})

	msg := Message{
		Role:    "user",
		Content: "look at this",
		ContentBlocks: []ContentBlock{
			{Type: "image", MediaType: "image/png", ImageB64: toolImgB64},
		},
	}
	got, err := p.convertMessage(msg, nil, true)
	if err != nil {
		t.Fatalf("convertMessage unexpected error: %v", err)
	}
	for _, blk := range got.Content {
		if blk.Type == anthropic.MessagesContentTypeImage {
			t.Fatal("vision-downgraded user message must not carry an image block")
		}
	}
	found := false
	for _, blk := range got.Content {
		if blk.Type == anthropic.MessagesContentTypeText && blk.GetText() == VisionOmittedPlaceholder {
			found = true
		}
	}
	if !found {
		t.Fatalf("want a %q text block among %+v", VisionOmittedPlaceholder, got.Content)
	}
}

// ---------------------------------------------------------------------------
// OpenAI Chat Completions: degradation into a synthetic user turn
// ---------------------------------------------------------------------------

func TestOpenAIToolImagesDegradationAfterToolMessage(t *testing.T) {
	p, _ := NewOpenAIProvider(OpenAIProviderConfig{APIKey: "test-key"})
	req := ChatRequest{
		Model: "gpt-4o",
		Messages: []Message{
			assistantToolCallMsg(),
			toolImageMsg(toolImgContent, 2),
			{Role: "user", Content: "continue"},
		},
	}
	mapping := newToolNameMapping(req.Tools, defaultToolNamePolicy, nil)
	params := p.buildChatParams(req, mapping)

	msgs := params.Messages
	if len(msgs) != 4 {
		t.Fatalf("got %d messages, want 4 (assistant, tool, synthetic user, real user)", len(msgs))
	}
	// Message order must stay valid: assistant → tool → user.
	if msgs[0].OfAssistant == nil {
		t.Fatalf("message 0 should be the assistant turn, got %+v", msgs[0])
	}
	if msgs[1].OfTool == nil {
		t.Fatalf("message 1 should be the tool turn, got %+v", msgs[1])
	}
	if got := msgs[1].OfTool.Content.OfString.Value; got != toolImgContent {
		t.Errorf("tool content = %q, want text-only %q", got, toolImgContent)
	}
	// The synthetic user turn carries label + image per result image.
	synth := msgs[2].OfUser
	if synth == nil {
		t.Fatalf("message 2 should be the synthetic user turn, got %+v", msgs[2])
	}
	parts := synth.Content.OfArrayOfContentParts
	if len(parts) != 4 {
		t.Fatalf("synthetic turn carries %d parts, want 4 (label+image)×2", len(parts))
	}
	wantLabels := []string{
		ToolImageLabel(toolImgName, 1),
		ToolImageLabel(toolImgName, 2),
	}
	for i, want := range wantLabels {
		lbl := parts[i*2]
		img := parts[i*2+1]
		if lbl.OfText == nil || lbl.OfText.Text != want {
			t.Errorf("part %d = %+v, want text %q", i*2, lbl.OfText, want)
		}
		if img.OfImageURL == nil || img.OfImageURL.ImageURL.URL != "data:image/png;base64,"+toolImgB64 {
			t.Errorf("part %d = %+v, want image_url data:image/png;base64,%q", i*2+1, img.OfImageURL, toolImgB64)
		}
	}
	// The real user turn stays last and untouched.
	if msgs[3].OfUser == nil || msgs[3].OfUser.Content.OfString.Value != "continue" {
		t.Fatalf("message 3 = %+v, want the plain user turn", msgs[3])
	}
}

// Parallel tool calls: each tool message keeps its own synthetic turn, but all
// of them flush strictly AFTER the whole run of consecutive tool messages —
// an assistant turn's tool results must stay consecutive on the wire.
func TestOpenAIToolImagesDegradationFlushesAfterToolRun(t *testing.T) {
	p, _ := NewOpenAIProvider(OpenAIProviderConfig{APIKey: "test-key"})
	req := ChatRequest{
		Model: "gpt-4o",
		Messages: []Message{
			{Role: "assistant", ToolCalls: []ToolCall{
				{ID: "call-a", Name: "screenshot", Input: json.RawMessage(`{}`)},
				{ID: "call-b", Name: "render", Input: json.RawMessage(`{}`)},
			}},
			{Role: "tool", Content: "a out", ToolCallID: "call-a", ContentBlocks: []ContentBlock{
				{Type: "image", MediaType: "image/png", ImageB64: toolImgB64},
			}},
			{Role: "tool", Content: "b out", ToolCallID: "call-b", ContentBlocks: []ContentBlock{
				{Type: "image", MediaType: "image/jpeg", ImageB64: toolImgB64},
			}},
			{Role: "user", Content: "continue"},
		},
	}
	mapping := newToolNameMapping(req.Tools, defaultToolNamePolicy, nil)
	params := p.buildChatParams(req, mapping)
	msgs := params.Messages
	if len(msgs) != 6 {
		t.Fatalf("got %d messages, want 6 (assistant, tool, tool, synthetic user ×2, real user)", len(msgs))
	}
	if msgs[1].OfTool == nil || msgs[2].OfTool == nil {
		t.Fatalf("messages 1-2 should both be tool turns, got %+v / %+v", msgs[1], msgs[2])
	}
	first := msgs[3].OfUser
	if first == nil {
		t.Fatalf("message 3 should be the first synthetic user turn, got %+v", msgs[3])
	}
	lbl := first.Content.OfArrayOfContentParts[0]
	if lbl.OfText == nil || lbl.OfText.Text != ToolImageLabel("screenshot", 1) {
		t.Errorf("first synthetic label = %+v, want %q", lbl.OfText, ToolImageLabel("screenshot", 1))
	}
	second := msgs[4]
	if second.OfUser == nil {
		t.Fatalf("message 4 should be the second synthetic user turn, got %+v", second)
	}
	lbl = second.OfUser.Content.OfArrayOfContentParts[0]
	if lbl.OfText == nil || lbl.OfText.Text != ToolImageLabel("render", 1) {
		t.Errorf("second synthetic label = %+v, want %q", lbl.OfText, ToolImageLabel("render", 1))
	}
	if msgs[5].OfUser == nil || msgs[5].OfUser.Content.OfString.Value != "continue" {
		t.Fatalf("message 5 = %+v, want the plain user turn", msgs[5])
	}
}

func TestOpenAIToolImagesVisionDowngrade(t *testing.T) {
	p, _ := NewOpenAIProvider(OpenAIProviderConfig{APIKey: "test-key"})
	req := ChatRequest{
		Model:           "text-only-model",
		VisionDowngrade: true,
		Messages: []Message{
			assistantToolCallMsg(),
			toolImageMsg(toolImgContent, 2),
			{Role: "user", Content: "continue"},
		},
	}
	mapping := newToolNameMapping(req.Tools, defaultToolNamePolicy, nil)
	params := p.buildChatParams(req, mapping)
	msgs := params.Messages
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3 (no synthetic turn under a vision downgrade)", len(msgs))
	}
	want := toolImgContent + "\n" + VisionOmittedPlaceholder + "\n" + VisionOmittedPlaceholder
	if got := msgs[1].OfTool.Content.OfString.Value; got != want {
		t.Errorf("tool content = %q, want %q", got, want)
	}
	for i, m := range msgs {
		if m.OfUser == nil {
			continue
		}
		for _, part := range m.OfUser.Content.OfArrayOfContentParts {
			if part.OfImageURL != nil {
				t.Errorf("message %d carries an image part under a vision downgrade: %+v", i, part.OfImageURL)
			}
		}
	}
}

func TestOpenAIUserMessageVisionDowngrade(t *testing.T) {
	p, _ := NewOpenAIProvider(OpenAIProviderConfig{APIKey: "test-key"})
	msg := Message{
		Role:    "user",
		Content: "look at this",
		ContentBlocks: []ContentBlock{
			{Type: "image", MediaType: "image/png", ImageB64: toolImgB64},
		},
	}
	got := p.convertRequestMessage(msg, nil, true)
	if got.OfUser == nil {
		t.Fatal("expected a user message")
	}
	parts := got.OfUser.Content.OfArrayOfContentParts
	if len(parts) != 2 {
		t.Fatalf("got %d parts, want 2 (text + placeholder)", len(parts))
	}
	if parts[0].OfText == nil || parts[0].OfText.Text != "look at this" {
		t.Errorf("part 0 = %+v, want the instruction text", parts[0].OfText)
	}
	if parts[1].OfText == nil || parts[1].OfText.Text != VisionOmittedPlaceholder {
		t.Errorf("part 1 = %+v, want %q", parts[1].OfText, VisionOmittedPlaceholder)
	}
	if parts[1].OfImageURL != nil {
		t.Error("vision-downgraded user message must not carry an image part")
	}
}

// ---------------------------------------------------------------------------
// OpenAI Responses API: degradation into input items
// ---------------------------------------------------------------------------

func TestResponsesToolImagesDegradationAfterCallOutput(t *testing.T) {
	msgs := []Message{
		assistantToolCallMsg(),
		toolImageMsg(toolImgContent, 1),
		{Role: "user", Content: "continue"},
	}
	items := convertToResponsesInput(msgs, nil, nil, false)
	// function_call, function_call_output, synthetic user message, real user message.
	if len(items) != 4 {
		t.Fatalf("got %d items, want 4", len(items))
	}
	if items[1].OfFunctionCallOutput == nil {
		t.Fatalf("item 1 should be the function_call_output, got %+v", items[1])
	}
	if got := items[1].OfFunctionCallOutput.Output; got != toolImgContent {
		t.Errorf("function_call_output = %q, want text-only %q", got, toolImgContent)
	}
	synth := items[2].OfMessage
	if synth == nil {
		t.Fatalf("item 2 should be the synthetic user message, got %+v", items[2])
	}
	content := synth.Content.OfInputItemContentList
	if len(content) != 2 {
		t.Fatalf("synthetic message carries %d parts, want 2 (label + image)", len(content))
	}
	if content[0].OfInputText == nil || content[0].OfInputText.Text != ToolImageLabel(toolImgName, 1) {
		t.Errorf("part 0 = %+v, want %q", content[0].OfInputText, ToolImageLabel(toolImgName, 1))
	}
	if content[1].OfInputImage == nil || content[1].OfInputImage.ImageURL.Value != "data:image/png;base64,"+toolImgB64 {
		t.Errorf("part 1 = %+v, want input_image data URL", content[1].OfInputImage)
	}
	if items[3].OfMessage == nil || items[3].OfMessage.Content.OfString.Value != "continue" {
		t.Fatalf("item 3 = %+v, want the plain user message", items[3])
	}
}

// Parallel tool outputs: synthetic image items flush only after the whole
// function_call_output run.
func TestResponsesToolImagesDegradationFlushesAfterToolRun(t *testing.T) {
	msgs := []Message{
		{Role: "assistant", ToolCalls: []ToolCall{
			{ID: "call-a", Name: "screenshot", Input: json.RawMessage(`{}`)},
			{ID: "call-b", Name: "render", Input: json.RawMessage(`{}`)},
		}},
		{Role: "tool", Content: "a out", ToolCallID: "call-a", ContentBlocks: []ContentBlock{
			{Type: "image", MediaType: "image/png", ImageB64: toolImgB64},
		}},
		{Role: "tool", Content: "b out", ToolCallID: "call-b", ContentBlocks: []ContentBlock{
			{Type: "image", MediaType: "image/png", ImageB64: toolImgB64},
		}},
		{Role: "user", Content: "continue"},
	}
	items := convertToResponsesInput(msgs, nil, nil, false)
	if len(items) != 7 {
		t.Fatalf("got %d items, want 7 (function_call ×2, function_call_output ×2, synthetic user ×2, real user)", len(items))
	}
	if items[2].OfFunctionCallOutput == nil || items[3].OfFunctionCallOutput == nil {
		t.Fatalf("items 2-3 should be function_call_outputs, got %+v / %+v", items[2], items[3])
	}
	synth := items[4].OfMessage
	if synth == nil {
		t.Fatalf("item 4 should be the first synthetic user message, got %+v", items[4])
	}
	if got := synth.Content.OfInputItemContentList[0].OfInputText.Text; got != ToolImageLabel("screenshot", 1) {
		t.Errorf("first synthetic label = %q, want %q", got, ToolImageLabel("screenshot", 1))
	}
	synth2 := items[5].OfMessage
	if synth2 == nil {
		t.Fatalf("item 5 should be the second synthetic user message, got %+v", items[5])
	}
	if got := synth2.Content.OfInputItemContentList[0].OfInputText.Text; got != ToolImageLabel("render", 1) {
		t.Errorf("second synthetic label = %q, want %q", got, ToolImageLabel("render", 1))
	}
	if items[6].OfMessage == nil || items[6].OfMessage.Content.OfString.Value != "continue" {
		t.Fatalf("item 6 = %+v, want the plain user message", items[6])
	}
}

func TestResponsesToolImagesVisionDowngrade(t *testing.T) {
	msgs := []Message{
		assistantToolCallMsg(),
		toolImageMsg(toolImgContent, 2),
		{Role: "user", Content: "continue"},
	}
	items := convertToResponsesInput(msgs, nil, nil, true)
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3 (no synthetic message under a vision downgrade)", len(items))
	}
	want := toolImgContent + "\n" + VisionOmittedPlaceholder + "\n" + VisionOmittedPlaceholder
	if got := items[1].OfFunctionCallOutput.Output; got != want {
		t.Errorf("function_call_output = %q, want %q", got, want)
	}
	for i, item := range items {
		if item.OfMessage == nil {
			continue
		}
		for _, c := range item.OfMessage.Content.OfInputItemContentList {
			if c.OfInputImage != nil {
				t.Errorf("item %d carries an input_image under a vision downgrade", i)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Google: functionResponse parts (native) / adjacent user turn (degradation)
// ---------------------------------------------------------------------------

func googleImageRequest() ChatRequest {
	return ChatRequest{
		Model: "gemini-2.5",
		Messages: []Message{
			assistantToolCallMsg(),
			toolImageMsg(toolImgContent, 2),
			{Role: "user", Content: "continue"},
		},
	}
}

func TestGoogleToolImagesDegradationAdjacentTurn(t *testing.T) {
	req := googleImageRequest()
	gReq := buildGoogleRequest(req, nil)

	// contents: model(functionCall), user(functionResponse), user(images), user(continue).
	if len(gReq.Contents) != 4 {
		t.Fatalf("got %d contents, want 4 (model, functionResponse bundle, adjacent image turn, user)", len(gReq.Contents))
	}
	bundle := gReq.Contents[1]
	if len(bundle.Parts) != 1 || bundle.Parts[0].FunctionResp == nil {
		t.Fatalf("content 1 should carry one functionResponse part, got %+v", bundle.Parts)
	}
	fr := bundle.Parts[0].FunctionResp
	if fr.Name != toolImgName {
		t.Errorf("functionResponse.name = %q, want %q", fr.Name, toolImgName)
	}
	if strings.Contains(string(fr.Response), "image omitted") {
		t.Errorf("vision-capable payload must not carry omission placeholders: %s", fr.Response)
	}
	// The images ride the ADJACENT user turn.
	adj := gReq.Contents[2]
	if len(adj.Parts) != 4 {
		t.Fatalf("adjacent turn carries %d parts, want 4 (label+inlineData)×2", len(adj.Parts))
	}
	wantLabels := []string{ToolImageLabel(toolImgName, 1), ToolImageLabel(toolImgName, 2)}
	for i, want := range wantLabels {
		lbl := adj.Parts[i*2]
		img := adj.Parts[i*2+1]
		if lbl.Text != want {
			t.Errorf("part %d text = %q, want %q", i*2, lbl.Text, want)
		}
		if img.InlineData == nil || img.InlineData.MimeType != "image/png" || img.InlineData.Data != toolImgB64 {
			t.Errorf("part %d inlineData = %+v, want image/png %q", i*2+1, img.InlineData, toolImgB64)
		}
	}
	if gReq.Contents[3].Parts[0].Text != "continue" {
		t.Fatalf("content 3 = %+v, want the plain user turn", gReq.Contents[3])
	}
}

func TestGoogleToolImagesNativeFunctionResponseParts(t *testing.T) {
	googleFunctionResponseImageParts = true
	t.Cleanup(func() { googleFunctionResponseImageParts = false })

	req := googleImageRequest()
	gReq := buildGoogleRequest(req, nil)

	// Native mode: no adjacent turn — contents stay (model, bundle, user).
	if len(gReq.Contents) != 3 {
		t.Fatalf("got %d contents, want 3 in native mode", len(gReq.Contents))
	}
	fr := gReq.Contents[1].Parts[0].FunctionResp
	if len(fr.Parts) != 2 {
		t.Fatalf("functionResponse carries %d parts, want 2 inlineData images", len(fr.Parts))
	}
	for i, p := range fr.Parts {
		if p.InlineData == nil || p.InlineData.MimeType != "image/png" || p.InlineData.Data != toolImgB64 {
			t.Errorf("functionResponse part %d = %+v, want inlineData image/png", i, p.InlineData)
		}
	}
}

func TestGoogleToolImagesVisionDowngrade(t *testing.T) {
	for _, native := range []bool{false, true} {
		googleFunctionResponseImageParts = native
		t.Cleanup(func() { googleFunctionResponseImageParts = false })

		req := googleImageRequest()
		req.VisionDowngrade = true
		gReq := buildGoogleRequest(req, nil)

		// No image data and no degraded image turn: contents stay
		// (model, functionResponse bundle with text placeholders, user).
		if len(gReq.Contents) != 3 {
			t.Fatalf("native=%v: got %d contents, want 3", native, len(gReq.Contents))
		}
		fr := gReq.Contents[1].Parts[0].FunctionResp
		if len(fr.Parts) != 0 {
			t.Errorf("native=%v: functionResponse must not carry image parts under a vision downgrade", native)
		}
		payload := string(fr.Response)
		wantN := strings.Count(payload, VisionOmittedPlaceholder)
		if wantN != 2 {
			t.Errorf("native=%v: payload carries %d placeholders, want 2: %s", native, wantN, payload)
		}
		if strings.Contains(payload, toolImgB64) {
			t.Errorf("native=%v: payload must not carry base64 image data", native)
		}
		// And no user turn carries inlineData.
		for ci, c := range gReq.Contents {
			for pi, p := range c.Parts {
				if p.InlineData != nil {
					t.Errorf("native=%v: content %d part %d carries inlineData under a vision downgrade", native, ci, pi)
				}
			}
		}
	}
}

// Byte-stability: a tool result without images renders the legacy shape — the
// functionResponse payload carries no "parts" key and no adjacent turn exists.
func TestGoogleToolNoImagesLegacyShape(t *testing.T) {
	req := ChatRequest{
		Model: "gemini-2.5",
		Messages: []Message{
			assistantToolCallMsg(),
			{Role: "tool", Content: toolImgContent, ToolCallID: toolImgCallID},
			{Role: "user", Content: "continue"},
		},
	}
	gReq := buildGoogleRequest(req, nil)
	if len(gReq.Contents) != 3 {
		t.Fatalf("got %d contents, want 3 (legacy: no adjacent image turn)", len(gReq.Contents))
	}
	raw, err := json.Marshal(gReq.Contents[1].Parts[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "parts") {
		t.Errorf("legacy functionResponse must not carry a parts key: %s", raw)
	}
}

func TestGoogleUserMessageVisionDowngrade(t *testing.T) {
	msg := Message{
		Role:    "user",
		Content: "look at this",
		ContentBlocks: []ContentBlock{
			{Type: "image", MediaType: "image/png", ImageB64: toolImgB64},
		},
	}
	got := convertGoogleMessage(msg, nil, nil, true)
	for _, p := range got.Parts {
		if p.InlineData != nil {
			t.Fatal("vision-downgraded user message must not carry inlineData")
		}
	}
	found := false
	for _, p := range got.Parts {
		if p.Text == VisionOmittedPlaceholder {
			found = true
		}
	}
	if !found {
		t.Fatalf("want a %q text part among %+v", VisionOmittedPlaceholder, got.Parts)
	}
}

// ---------------------------------------------------------------------------
// Router: VisionDowngrade stamping from the ModelRegistry
// ---------------------------------------------------------------------------

func TestRouterPrepareRequestStampsVisionDowngrade(t *testing.T) {
	newRouterWithCaps := func(caps *ModelCapabilities) *Router {
		var overrides map[string]ModelMetadata
		if caps != nil {
			overrides = map[string]ModelMetadata{
				"text-only-model": {Capabilities: caps},
			}
		}
		return &Router{
			providers:           map[string]Provider{},
			activeModel:         "text-only-model",
			activeBareModel:     "text-only-model",
			activeProviderName:  "p",
			maxRetries:          1,
			initialBackoff:      time.Millisecond,
			maxBackoff:          time.Millisecond,
			safetyMarginPercent: 5,
			registry:            NewModelRegistry(overrides),
		}
	}

	t.Run("attachment=false stamps the downgrade", func(t *testing.T) {
		r := newRouterWithCaps(&ModelCapabilities{})
		req := ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}
		if err := r.prepareRequest(context.Background(), &req, "text-only-model"); err != nil {
			t.Fatalf("prepareRequest: %v", err)
		}
		if !req.VisionDowngrade {
			t.Fatal("prepareRequest did not stamp VisionDowngrade for a text-only model")
		}
	})

	t.Run("attachment=true does not stamp", func(t *testing.T) {
		r := newRouterWithCaps(&ModelCapabilities{Attachment: true})
		req := ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}
		if err := r.prepareRequest(context.Background(), &req, "text-only-model"); err != nil {
			t.Fatalf("prepareRequest: %v", err)
		}
		if req.VisionDowngrade {
			t.Fatal("VisionDowngrade stamped for a vision-capable model")
		}
	})

	t.Run("unknown model falls back optimistic (no stamp)", func(t *testing.T) {
		r := newRouterWithCaps(nil)
		req := ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}
		if err := r.prepareRequest(context.Background(), &req, "unlisted-model"); err != nil {
			t.Fatalf("prepareRequest: %v", err)
		}
		if req.VisionDowngrade {
			t.Fatal("VisionDowngrade stamped for a model the registry cannot vouch for")
		}
	})
}

// ---------------------------------------------------------------------------
// Shared helpers
// ---------------------------------------------------------------------------

func TestAppendOmittedPlaceholders(t *testing.T) {
	if got := appendOmittedPlaceholders("", 1); got != VisionOmittedPlaceholder {
		t.Errorf("empty content = %q, want the bare placeholder", got)
	}
	if got := appendOmittedPlaceholders("out", 2); got != "out\n"+VisionOmittedPlaceholder+"\n"+VisionOmittedPlaceholder {
		t.Errorf("content = %q", got)
	}
	if got := appendOmittedPlaceholders("out", 0); got != "out" {
		t.Errorf("no images must not mutate content, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// Degradation-label contract: wire spelling + untrusted boundary
// ---------------------------------------------------------------------------

// The degradation label must carry the WIRE spelling of the tool — what the
// model saw in its own function_call — not the registered name. A registered
// name that the catalog maps ("web.fetch" → "web_fetch") must surface mapped
// in the label, exactly like the assistant-history tool calls (the Google
// path resolves it the same way via googleToolImageName).
func TestOpenAIToolImagesLabelWireMapped(t *testing.T) {
	p, _ := NewOpenAIProvider(OpenAIProviderConfig{APIKey: "test-key"})
	registered := "web.fetch" // sanitizes to web_fetch on the wire
	assistant := Message{
		Role: "assistant",
		ToolCalls: []ToolCall{{
			ID:    toolImgCallID,
			Name:  registered,
			Input: json.RawMessage(`{"url":"https://example.org"}`),
		}},
	}
	req := ChatRequest{
		Model: "gpt-4o",
		Messages: []Message{
			assistant,
			toolImageMsg(toolImgContent, 1),
		},
		Tools: []ToolDefinition{{Name: registered, Description: "fetch"}},
	}
	mapping := newToolNameMapping(req.Tools, defaultToolNamePolicy, nil)
	params := p.buildChatParams(req, mapping)

	msgs := params.Messages
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3 (assistant, tool, synthetic user)", len(msgs))
	}
	synth := msgs[2].OfUser
	if synth == nil {
		t.Fatalf("message 2 should be the synthetic user turn, got %+v", msgs[2])
	}
	parts := synth.Content.OfArrayOfContentParts
	if len(parts) != 2 {
		t.Fatalf("synthetic turn carries %d parts, want 2 (label+image)", len(parts))
	}
	want := ToolImageLabel("web_fetch", 1)
	if parts[0].OfText == nil || parts[0].OfText.Text != want {
		t.Errorf("label = %+v, want the WIRE spelling %q", parts[0].OfText, want)
	}
	if strings.Contains(parts[0].OfText.Text, "web.fetch") {
		t.Errorf("label %q leaks the registered name; the model only knows %q", parts[0].OfText.Text, "web_fetch")
	}
}

// An untrusted tool result (Message.Untrusted — injection defense wrapped the
// observation) must re-establish the untrusted-content boundary on the
// synthetic turn's labels: the images ride OUTSIDE the fenced tool message,
// so without the marking hostile image content would reach the model through
// the trusted user channel unfenced. A trusted result keeps the bare label.
func TestOpenAIToolImagesUntrustedBoundary(t *testing.T) {
	p, _ := NewOpenAIProvider(OpenAIProviderConfig{APIKey: "test-key"})

	untrusted := toolImageMsg(toolImgContent, 1)
	untrusted.Untrusted = true
	params := p.buildChatParams(ChatRequest{
		Model:    "gpt-4o",
		Messages: []Message{assistantToolCallMsg(), untrusted},
	}, nil)
	synth := params.Messages[2].OfUser
	if synth == nil {
		t.Fatalf("message 2 should be the synthetic user turn, got %+v", params.Messages[2])
	}
	parts := synth.Content.OfArrayOfContentParts
	if len(parts) != 2 {
		t.Fatalf("synthetic turn carries %d parts, want 2", len(parts))
	}
	want := security.WrapUntrustedContent(ToolImageLabel(toolImgName, 1), toolImgName, nil)
	if parts[0].OfText == nil || parts[0].OfText.Text != want {
		t.Errorf("untrusted label = %+v, want the wrapped %q", parts[0].OfText, want)
	}

	trustedParams := p.buildChatParams(ChatRequest{
		Model:    "gpt-4o",
		Messages: []Message{assistantToolCallMsg(), toolImageMsg(toolImgContent, 1)},
	}, nil)
	bare := trustedParams.Messages[2].OfUser.Content.OfArrayOfContentParts
	if len(bare) != 2 || bare[0].OfText == nil || bare[0].OfText.Text != ToolImageLabel(toolImgName, 1) {
		t.Errorf("trusted label = %+v, want the bare %q", bare[0].OfText, ToolImageLabel(toolImgName, 1))
	}
}

// Same boundary contract on the Responses API degradation path.
func TestResponsesToolImagesUntrustedBoundary(t *testing.T) {
	untrusted := toolImageMsg(toolImgContent, 1)
	untrusted.Untrusted = true
	items := convertToResponsesInput([]Message{
		assistantToolCallMsg(),
		untrusted,
	}, nil, nil, false)
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3 (function_call, function_call_output, synthetic message)", len(items))
	}
	synth := items[2].OfMessage
	if synth == nil {
		t.Fatalf("item 2 should be the synthetic user message, got %+v", items[2])
	}
	content := synth.Content.OfInputItemContentList
	if len(content) != 2 {
		t.Fatalf("synthetic message carries %d parts, want 2", len(content))
	}
	want := security.WrapUntrustedContent(ToolImageLabel(toolImgName, 1), toolImgName, nil)
	if content[0].OfInputText == nil || content[0].OfInputText.Text != want {
		t.Errorf("untrusted label = %+v, want the wrapped %q", content[0].OfInputText, want)
	}
}

// Google's adjacent-turn degradation carries the same marking.
func TestGoogleDegradedImagePartsUntrusted(t *testing.T) {
	images := []ContentBlock{{Type: "image", MediaType: "image/png", ImageB64: toolImgB64}}

	bare := googleDegradedImageParts(toolImgName, images, false)
	if len(bare) != 2 || bare[0].Text != ToolImageLabel(toolImgName, 1) {
		t.Errorf("trusted parts = %+v, want the bare label %q", bare, ToolImageLabel(toolImgName, 1))
	}

	wrapped := googleDegradedImageParts(toolImgName, images, true)
	want := security.WrapUntrustedContent(ToolImageLabel(toolImgName, 1), toolImgName, nil)
	if len(wrapped) != 2 || wrapped[0].Text != want {
		t.Errorf("untrusted parts = %+v, want the wrapped label %q", wrapped, want)
	}
}
