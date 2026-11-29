package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/liushuangls/go-anthropic/v2"
	"github.com/openai/openai-go/responses"
)

// This file pins the ChatResponse.TruncatedByTokenLimit advisory flag across
// all four protocol families: it must be set exactly when the provider ended
// generation at its output-token limit — INCLUDING when tool calls are
// present, where every converter's tool_use stop-reason override hides the
// truncation from StopReason — and stay false on normal stops. The StopReason
// mappings themselves are pinned by the existing converter tests and must not
// change.

// --- OpenAI Chat Completions (sync) ---

// TestOpenAIProvider_TruncationFlag_Sync verifies the sync Chat Completions
// path sets TruncatedByTokenLimit from the raw "length" finish reason even
// when the message carries tool calls, and leaves it false on a normal stop.
func TestOpenAIProvider_TruncationFlag_Sync(t *testing.T) {
	tests := []struct {
		name          string
		toolCalls     string
		finishReason  string
		wantTruncated bool
		wantStop      string
	}{
		{
			name:          "length with tool calls truncates",
			toolCalls:     `,"tool_calls":[{"id":"call-1","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}}]`,
			finishReason:  "length",
			wantTruncated: true,
			wantStop:      "max_tokens",
		},
		{
			name:          "stop without tool calls does not truncate",
			toolCalls:     "",
			finishReason:  "stop",
			wantTruncated: false,
			wantStop:      "end_turn",
		},
		{
			name:          "tool_calls finish does not truncate",
			toolCalls:     `,"tool_calls":[{"id":"call-1","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}}]`,
			finishReason:  "tool_calls",
			wantTruncated: false,
			wantStop:      "tool_use",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body := `{"id":"1","object":"chat.completion","created":1,"model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"partial"` + tt.toolCalls + `},"finish_reason":"` + tt.finishReason + `"}],"usage":{"prompt_tokens":3,"completion_tokens":9,"total_tokens":12}}`
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(srv.Close)

			p, err := NewOpenAIProvider(OpenAIProviderConfig{Name: "p", APIKey: "k", BaseURL: srv.URL})
			if err != nil {
				t.Fatalf("NewOpenAIProvider: %v", err)
			}
			resp, err := p.ChatCompletion(context.Background(), ChatRequest{
				Model:    "gpt-4o",
				Messages: []Message{{Role: "user", Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("ChatCompletion: %v", err)
			}
			if resp.TruncatedByTokenLimit != tt.wantTruncated {
				t.Errorf("TruncatedByTokenLimit = %v, want %v", resp.TruncatedByTokenLimit, tt.wantTruncated)
			}
			if resp.StopReason != tt.wantStop {
				t.Errorf("StopReason = %q, want %q", resp.StopReason, tt.wantStop)
			}
		})
	}
}

// TestOpenAIProvider_TruncationFlag_Stream verifies the streaming Chat
// Completions path sets TruncatedByTokenLimit from the terminal "length"
// finish reason even when tool-call fragments were assembled.
func TestOpenAIProvider_TruncationFlag_Stream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sse(t, w, `{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"par"},"finish_reason":""}]}`)
		sse(t, w, `{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"search","arguments":"{\"q\":"}}]},"finish_reason":""}]}`)
		sse(t, w, `{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]},"finish_reason":""}]}`)
		sse(t, w, `{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`)
		sse(t, w, `{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":9,"total_tokens":12}}`)
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)

	p, err := NewOpenAIProvider(OpenAIProviderConfig{Name: "p", APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewOpenAIProvider: %v", err)
	}
	resp, err := p.ChatCompletion(context.Background(), ChatRequest{
		Model:     "gpt-4o",
		Messages:  []Message{{Role: "user", Content: "hi"}},
		DeltaSink: func(StreamDelta) error { return nil },
	})
	if err != nil {
		t.Fatalf("ChatCompletion(stream): %v", err)
	}
	if !resp.TruncatedByTokenLimit {
		t.Errorf("TruncatedByTokenLimit = false, want true (finish_reason length)")
	}
	if resp.StopReason != "max_tokens" {
		t.Errorf("StopReason = %q, want max_tokens", resp.StopReason)
	}
	if len(resp.Message.ToolCalls) != 1 {
		t.Errorf("tool calls = %d, want 1", len(resp.Message.ToolCalls))
	}
}

// --- OpenAI Responses API ---

// TestConvertResponsesResponse_TruncationFlag verifies the sync Responses
// converter sets TruncatedByTokenLimit from the raw incomplete/max_output_tokens
// status BEFORE the function_call tool_use override applies — the exact case
// where StopReason loses the truncation signal.
func TestConvertResponsesResponse_TruncationFlag(t *testing.T) {
	t.Run("incomplete max_output_tokens with function_call truncates and stays tool_use", func(t *testing.T) {
		resp := &responses.Response{
			Status: responses.ResponseStatusIncomplete,
			IncompleteDetails: responses.ResponseIncompleteDetails{
				Reason: "max_output_tokens",
			},
			Output: []responses.ResponseOutputItemUnion{
				{Type: "function_call", CallID: "call-1", Name: "search", Arguments: `{"q":"x"}`},
			},
		}
		got, err := convertResponsesResponse(resp, nil)
		if err != nil {
			t.Fatalf("convertResponsesResponse: %v", err)
		}
		if !got.TruncatedByTokenLimit {
			t.Errorf("TruncatedByTokenLimit = false, want true")
		}
		if got.StopReason != "tool_use" {
			t.Errorf("StopReason = %q, want tool_use (existing mapping unchanged)", got.StopReason)
		}
	})

	t.Run("completed response does not truncate", func(t *testing.T) {
		resp := &responses.Response{
			Status: responses.ResponseStatusCompleted,
			Output: []responses.ResponseOutputItemUnion{
				{Type: "message"},
			},
		}
		got, err := convertResponsesResponse(resp, nil)
		if err != nil {
			t.Fatalf("convertResponsesResponse: %v", err)
		}
		if got.TruncatedByTokenLimit {
			t.Errorf("TruncatedByTokenLimit = true, want false")
		}
		if got.StopReason != "end_turn" {
			t.Errorf("StopReason = %q, want end_turn", got.StopReason)
		}
	})

	t.Run("incomplete with other reason does not truncate", func(t *testing.T) {
		resp := &responses.Response{
			Status: responses.ResponseStatusIncomplete,
			IncompleteDetails: responses.ResponseIncompleteDetails{
				Reason: "content_filter",
			},
		}
		got, err := convertResponsesResponse(resp, nil)
		if err != nil {
			t.Fatalf("convertResponsesResponse: %v", err)
		}
		if got.TruncatedByTokenLimit {
			t.Errorf("TruncatedByTokenLimit = true, want false")
		}
		if got.StopReason != "end_turn" {
			t.Errorf("StopReason = %q, want end_turn", got.StopReason)
		}
	})
}

// TestOpenAIProvider_ResponsesStream_TruncationFlagWithToolCalls verifies the
// streaming Responses finalizer keeps TruncatedByTokenLimit across the forced
// tool_use override: a response.incomplete terminal carrying a function_call
// must surface StopReason tool_use AND the truncation flag.
func TestOpenAIProvider_ResponsesStream_TruncationFlagWithToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		respSSE(w, `{"type":"response.created","response":{"id":"resp_t"}}`)
		respSSE(w, `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call-1","name":"search"}}`)
		respSSE(w, `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"q\":"}`)
		respSSE(w, `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"\"x\"}"}`)
		respSSE(w, `{"type":"response.incomplete","response":{"id":"resp_t","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","id":"fc_1","call_id":"call-1","name":"search","arguments":"{\"q\":\"x\"}"}],"usage":{"input_tokens":3,"output_tokens":4}}}`)
	}))
	t.Cleanup(srv.Close)

	p, err := NewOpenAIProvider(OpenAIProviderConfig{Name: "p", APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewOpenAIProvider: %v", err)
	}
	resp, err := p.ChatCompletion(context.Background(), ChatRequest{
		Model:     "gpt-5.6",
		Protocol:  ProtocolResponses,
		Messages:  []Message{{Role: "user", Content: "hi"}},
		DeltaSink: func(StreamDelta) error { return nil },
	})
	if err != nil {
		t.Fatalf("ChatCompletion(responses stream): %v", err)
	}
	if !resp.TruncatedByTokenLimit {
		t.Errorf("TruncatedByTokenLimit = false, want true (incomplete/max_output_tokens)")
	}
	if resp.StopReason != "tool_use" {
		t.Errorf("StopReason = %q, want tool_use (existing mapping unchanged)", resp.StopReason)
	}
	if len(resp.Message.ToolCalls) != 1 {
		t.Errorf("tool calls = %d, want 1", len(resp.Message.ToolCalls))
	}
}

// --- Google generateContent ---

// TestGoogleCompletion_TruncationFlag verifies the Google path sets
// TruncatedByTokenLimit from the raw MAX_TOKENS finishReason even when the
// candidate carries function calls (where mapGoogleFinishReason forces
// tool_use), and stays false on STOP.
func TestGoogleCompletion_TruncationFlag(t *testing.T) {
	tests := []struct {
		name          string
		finishReason  string
		part          string
		wantTruncated bool
		wantStop      string
	}{
		{
			name:          "MAX_TOKENS with function call truncates and stays tool_use",
			finishReason:  "MAX_TOKENS",
			part:          `{"functionCall":{"name":"search","args":{"q":"x"}}}`,
			wantTruncated: true,
			wantStop:      "tool_use",
		},
		{
			name:          "STOP with text does not truncate",
			finishReason:  "STOP",
			part:          `{"text":"done"}`,
			wantTruncated: false,
			wantStop:      "end_turn",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body := `{"candidates":[{"content":{"role":"model","parts":[` + tt.part + `]},"finishReason":"` + tt.finishReason + `"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":6,"totalTokenCount":11}}`
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(srv.Close)

			resp, err := googleCompletion(context.Background(), googleCompletionConfig{
				HTTPClient: srv.Client(), BaseURL: srv.URL, APIKey: "k", ProviderName: "Zen",
			}, ChatRequest{
				Model:     "gemini-1.5-pro",
				MaxTokens: 100,
				Messages:  []Message{{Role: "user", Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("googleCompletion: %v", err)
			}
			if resp.TruncatedByTokenLimit != tt.wantTruncated {
				t.Errorf("TruncatedByTokenLimit = %v, want %v", resp.TruncatedByTokenLimit, tt.wantTruncated)
			}
			if resp.StopReason != tt.wantStop {
				t.Errorf("StopReason = %q, want %q", resp.StopReason, tt.wantStop)
			}
		})
	}
}

// --- Anthropic Messages ---

// TestAnthropicProvider_TruncationFlag verifies parseResponse sets
// TruncatedByTokenLimit from the raw max_tokens stop reason (including with
// tool_use content blocks) and leaves it false on end_turn.
func TestAnthropicProvider_TruncationFlag(t *testing.T) {
	tests := []struct {
		name          string
		stopReason    anthropic.MessagesStopReason
		content       anthropic.MessageContent
		wantTruncated bool
	}{
		{
			name:       "max_tokens with tool_use block truncates",
			stopReason: anthropic.MessagesStopReasonMaxTokens,
			content: anthropic.MessageContent{
				Type: anthropic.MessagesContentTypeToolUse,
				MessageContentToolUse: &anthropic.MessageContentToolUse{
					ID:    "toolu_1",
					Name:  "search",
					Input: json.RawMessage(`{"q":"x"}`),
				},
			},
			wantTruncated: true,
		},
		{
			name:       "end_turn with text does not truncate",
			stopReason: anthropic.MessagesStopReasonEndTurn,
			content: anthropic.MessageContent{
				Type: anthropic.MessagesContentTypeText,
				Text: stringPtr("done"),
			},
			wantTruncated: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := NewAnthropicProvider(AnthropicProviderConfig{APIKey: "k"})
			if err != nil {
				t.Fatalf("NewAnthropicProvider: %v", err)
			}
			resp := anthropic.MessagesResponse{
				Content:    []anthropic.MessageContent{tt.content},
				StopReason: tt.stopReason,
				Usage:      anthropic.MessagesUsage{InputTokens: 3, OutputTokens: 4},
			}
			got, err := p.parseResponse(resp, nil, nil)
			if err != nil {
				t.Fatalf("parseResponse: %v", err)
			}
			if got.TruncatedByTokenLimit != tt.wantTruncated {
				t.Errorf("TruncatedByTokenLimit = %v, want %v", got.TruncatedByTokenLimit, tt.wantTruncated)
			}
			if want := string(tt.stopReason); got.StopReason != want {
				t.Errorf("StopReason = %q, want %q (existing mapping unchanged)", got.StopReason, want)
			}
		})
	}
}
