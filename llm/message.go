package llm

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/v0lka/sp4rk/security"
	"github.com/v0lka/sp4rk/strutil"
)

// Message — unit of communication with LLM (system/user/assistant/tool).
type Message struct {
	Role             string         `json:"role"`                        // "system" | "user" | "assistant" | "tool"
	Content          string         `json:"content"`                     // text content (fallback when ContentBlocks has no text block)
	ContentBlocks    []ContentBlock `json:"content_blocks,omitempty"`    // structured content; when non-empty, providers render the blocks
	ReasoningContent string         `json:"reasoning_content,omitempty"` // chain-of-thought / reasoning content (DeepSeek)
	ToolCalls        []ToolCall     `json:"tool_calls,omitempty"`        // tool calls (for assistant)
	ToolCallID       string         `json:"tool_call_id,omitempty"`      // call ID (for tool responses)
	// ReasoningItems carries reasoning output items from the OpenAI Responses API.
	// Each item has an ID (required for round-tripping to the API) and a Summary text.
	// Populated only by the Responses API provider; other providers use ReasoningContent.
	ReasoningItems []ReasoningItem `json:"reasoning_items,omitempty"`
	// ThinkingBlocks carries Anthropic extended-thinking blocks (thinking and
	// redacted_thinking) exactly as the Messages API returned them: the
	// reasoning text plus its verification Signature (which the API re-verifies
	// and rejects when altered), or the encrypted Data payload of a
	// redacted_thinking block. Populated only by the Anthropic provider's
	// parseResponse; the provider re-emits them at the START of the
	// corresponding assistant turn on the next request, which the API requires
	// whenever thinking is enabled (otherwise the request is rejected with
	// HTTP 400 "Expected `thinking` or `redacted_thinking`"). They ride the
	// same carriage as ReasoningItems — through agent.Step into the history —
	// and must be passed back byte-for-byte: the thinking text is covered by
	// the signature, so trimming or re-wrapping invalidates it.
	ThinkingBlocks []ThinkingBlock `json:"thinking_blocks,omitempty"`
	// Untrusted marks a tool-role message whose output text was wrapped in
	// the untrusted-content boundary (injection defense enabled and an
	// untrusted source — set by memory's ContextWindow when it renders the
	// step). Providers use it to carry the same boundary onto the degraded
	// tool-image turns: on the text-only protocols (OpenAI Chat Completions
	// tool messages, Responses function_call_output, Google's default
	// adjacent-turn degradation) the images ride a synthetic USER turn
	// OUTSIDE the fenced tool message, so without the marking that turn
	// would hand adversarial image content to the model through the trusted
	// user channel with no fence at all. Rebuilt from the step on every
	// prompt build; never set on non-tool roles.
	Untrusted bool `json:"untrusted,omitempty"`
}

// ThinkingBlock is one Anthropic extended-thinking block carried on an
// assistant Message. Type is "thinking" (Thinking + Signature carry the
// reasoning and its verification signature) or "redacted_thinking" (Data
// carries the opaque encrypted payload the API substitutes when it declines
// to expose the reasoning; redacted blocks carry no signature and are also
// mandatory to round-trip).
type ThinkingBlock struct {
	Type      string `json:"type"`                // "thinking" | "redacted_thinking"
	Thinking  string `json:"thinking,omitempty"`  // reasoning text (Type == "thinking")
	Signature string `json:"signature,omitempty"` // verification signature (Type == "thinking")
	Data      string `json:"data,omitempty"`      // encrypted payload (Type == "redacted_thinking")
}

// ContentBlock represents a single structured content element within a Message.
// A message may carry an ordered list of blocks (text and/or images) instead of
// a plain Content string. When ContentBlocks is non-empty, providers render the
// blocks; if the blocks contain no "text" block, Content is prepended as a text
// block (see NormalizeContentBlocks) so the task text always reaches the model.
// When ContentBlocks is empty, Content is used as before (backward compatible
// for text-only messages). For "image" blocks both MediaType and ImageB64 are
// required; ValidateContentBlocks enforces this at the provider boundary.
type ContentBlock struct {
	Type      string `json:"type"`                 // "text" | "image"
	Text      string `json:"text,omitempty"`       // text content (for Type == "text")
	ImageB64  string `json:"image_b64,omitempty"`  // base64-encoded image data, WITHOUT the "data:" prefix (for Type == "image")
	MediaType string `json:"media_type,omitempty"` // MIME type of the image, e.g. "image/png" (for Type == "image")
}

// ReasoningItem represents a reasoning output item from the Responses API.
// The ID is required when sending the item back to the API in subsequent requests
// to maintain the reasoning chain across turns.
type ReasoningItem struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	// EncryptedContent carries the opaque encrypted reasoning payload the
	// Responses API attaches to a reasoning item when the response was
	// generated with `include: ["reasoning.encrypted_content"]` (and
	// `store: false`). Round-tripping it on the next request
	// (convertToResponsesInput) lets a stateless backend — the Codex backend
	// keeps no stored responses — reconstruct the reasoning chain across turns.
	// Empty when the backend returns plain (stored) reasoning items.
	EncryptedContent string `json:"encrypted_content,omitempty"`
}

// NormalizeContentBlocks returns the effective content blocks for a message,
// making the Content fallback real. When ContentBlocks is empty (nil or
// zero-length), it returns nil so callers take the legacy Content path. When
// the blocks contain no "text" block and Content is non-empty, a text block
// carrying Content is prepended — so a caller using SetTaskWithBlocks with an
// image-only block list still gets its instruction text to the model. The
// returned slice shares storage with msg.ContentBlocks when no prepend is
// needed; callers must not mutate it.
func NormalizeContentBlocks(msg Message) []ContentBlock {
	if len(msg.ContentBlocks) == 0 {
		return nil
	}
	hasText := false
	for _, blk := range msg.ContentBlocks {
		if blk.Type == "text" {
			hasText = true
			break
		}
	}
	if !hasText && msg.Content != "" {
		out := make([]ContentBlock, 0, len(msg.ContentBlocks)+1)
		out = append(out, ContentBlock{Type: "text", Text: msg.Content})
		out = append(out, msg.ContentBlocks...)
		return out
	}
	return msg.ContentBlocks
}

// ValidateContentBlocks checks that every block is well-formed: "text" blocks
// must carry non-empty Text, and "image" blocks must carry both a MediaType
// and base64 image data. It returns an error describing the first invalid
// block, or nil if all blocks are valid (or there are no blocks). Providers
// call this before rendering so a caller that omits a required field gets a
// clear local error instead of an opaque API 400.
func ValidateContentBlocks(blocks []ContentBlock) error {
	for i, blk := range blocks {
		switch blk.Type {
		case "text":
			if blk.Text == "" {
				return fmt.Errorf("content block %d: text block missing text", i)
			}
		case "image":
			if blk.MediaType == "" {
				return fmt.Errorf("content block %d: image block missing media_type", i)
			}
			if blk.ImageB64 == "" {
				return fmt.Errorf("content block %d: image block missing image_b64", i)
			}
		}
	}
	return nil
}

// VisionOmittedPlaceholder is the text rendered in place of an image block
// when the resolved model cannot consume image input (ChatRequest.
// VisionDowngrade): the placeholder replaces the image at the position it
// would have occupied, in the same message, so the model knows visual content
// existed and was withheld rather than never produced.
const VisionOmittedPlaceholder = "[image omitted: model lacks vision]"

// ToolImageLabel renders the degradation label for the n-th (1-based) image
// returned by a tool call. Protocols whose tool-result channel is text-only
// (OpenAI Chat Completions tool messages, Responses API function_call_output,
// Google functionResponse parts unless explicitly enabled) cannot carry an
// image inside the tool result, so each image is re-emitted in a synthetic
// user turn placed strictly AFTER the tool message, prefixed by this label —
// the model can correlate the picture with the call that produced it.
// toolName is the wire spelling of the tool (what the model saw in its own
// function_call), falling back to the raw call ID when no assistant turn
// declares the call.
func ToolImageLabel(toolName string, n int) string {
	return fmt.Sprintf("[image from %s call %d]", toolName, n)
}

// ToolImageLabelText renders ToolImageLabel wrapped in the untrusted-content
// boundary when the producing tool output was untrusted (Message.Untrusted:
// injection defense enabled, untrusted source). The degraded images ride a
// synthetic user turn OUTSIDE the fenced tool message, so the label must
// re-establish the boundary right next to the image bytes — otherwise a
// hostile image reaches the model through the trusted user channel while its
// own text sits behind the fence one message earlier. The source attribute
// carries the same wire spelling as the label; WrapUntrustedContent escapes
// both against boundary forgery.
func ToolImageLabelText(toolName string, n int, untrusted bool) string {
	label := ToolImageLabel(toolName, n)
	if !untrusted {
		return label
	}
	return security.WrapUntrustedContent(label, toolName, nil)
}

// imageBlocks returns the image blocks among the effective content blocks of
// msg (NormalizeContentBlocks semantics: empty → nil → no images).
func imageBlocks(msg Message) []ContentBlock {
	blocks := NormalizeContentBlocks(msg)
	if len(blocks) == 0 {
		return nil
	}
	var images []ContentBlock
	for _, blk := range blocks {
		if blk.Type == "image" {
			images = append(images, blk)
		}
	}
	return images
}

// appendOmittedPlaceholders appends one vision placeholder line per image to
// content — the text encoding used when a text-only channel (OpenAI tool
// message content, Responses function_call_output, Google functionResponse
// payload) must acknowledge images it cannot carry. Empty content yields the
// placeholders alone; otherwise each line is separated by "\n".
func appendOmittedPlaceholders(content string, n int) string {
	for i := 0; i < n; i++ {
		if content == "" {
			content = VisionOmittedPlaceholder
			continue
		}
		content += "\n" + VisionOmittedPlaceholder
	}
	return content
}

// ToolCall — request to call a tool, generated by LLM.
type ToolCall struct {
	ID    string          `json:"id"`    // unique call ID
	Name  string          `json:"name"`  // tool name
	Input json.RawMessage `json:"input"` // arguments (JSON)
}

// CallPurpose classifies the intent of a ChatRequest. The router uses it to
// pick the sampling policy: executor calls (and, for backward compatibility,
// requests with no declared purpose) receive the full vendor preset from the
// sampling func, while routing/compaction/summarization calls get a
// deterministic profile (temperature 0 or the family-safe floor, no
// top_p/top_k/penalty injection) because their output is parsed as structured
// data and must not drift with creative sampling settings.
type CallPurpose string

const (
	// CallPurposeDefault is the zero value: the caller did not declare a
	// purpose. Treated as executor (vendor preset applies), preserving the
	// pre-purpose behavior for hosts that never set the field.
	CallPurposeDefault CallPurpose = ""
	// CallPurposeExecutor marks the main agent loop: the request that
	// produces tool calls and free-form answers. Vendor preset applies.
	CallPurposeExecutor CallPurpose = "executor"
	// CallPurposeRouting marks structured-decision calls whose output is
	// parsed as JSON (request classification, plan generation, reflection,
	// judge verdicts). Deterministic profile applies.
	CallPurposeRouting CallPurpose = "routing"
	// CallPurposeCompaction marks context-compaction summarization calls.
	// Deterministic profile applies.
	CallPurposeCompaction CallPurpose = "compaction"
	// CallPurposeSummarization marks auxiliary text-composition calls
	// (titles, commit messages, prompt-optimizer steps). Deterministic
	// profile applies.
	CallPurposeSummarization CallPurpose = "summarization"
)

// Deterministic reports whether the purpose requires the deterministic
// sampling profile (routing, compaction, summarization). The zero value and
// executor return false — they get the vendor preset.
func (p CallPurpose) Deterministic() bool {
	switch p {
	case CallPurposeRouting, CallPurposeCompaction, CallPurposeSummarization:
		return true
	default:
		return false
	}
}

// ChatRequest — request to LLM.
type ChatRequest struct {
	Model string `json:"model"`
	// Provider optionally overrides provider routing for THIS request only:
	// when non-empty the Router resolves the named provider (its configured
	// logical name, e.g. "openai_compatible") instead of the active one. The
	// name must match a configured provider entry; an unknown name fails the
	// call immediately with a non-retryable error — no attempt is made against
	// any provider and the retry loop never runs. When empty (the default) the
	// request routes to the active provider exactly as before, so existing
	// callers and request dumps are byte-identical. The caller is responsible
	// for pairing the override with a Model the named provider actually serves
	// (req.Model is still only filled when empty — with the active bare model).
	// See ADR-012 for why this is a request field rather than part of
	// req.Model or a separate caller type.
	Provider    string `json:"provider,omitempty"`
	ModelFamily string `json:"model_family,omitempty"` // model family hint (e.g. "anthropic", "deepseek"); auto-detected if empty
	// Protocol is the wire protocol / endpoint postfix the model speaks (the
	// protocol-level analogue of ModelFamily). When empty it is auto-detected
	// — the router resolves it from the model registry (which honors an explicit
	// override), and the provider falls back to DetectProtocol. Set it
	// explicitly to force routing regardless of the model name, e.g. to serve a
	// "gemma"-named local model over /chat/completions instead of
	// :generateContent. See protocol.go.
	Protocol APIProtocol `json:"protocol,omitempty"`
	// VisionDowngrade is the registry-resolved verdict that the target model
	// cannot consume image input (ModelCapabilities.Attachment == false,
	// resolved from the ModelRegistry by Router.prepareRequest). When true,
	// every provider renders each image block as the text placeholder
	// "[image omitted: model lacks vision]" instead of encoding it for the
	// wire — in the same message where the image would have gone natively
	// (user message or tool result), and without creating the synthetic
	// image-carrying turns the degradation paths below produce. Only the
	// router stamps it; a provider invoked directly (no router/registry)
	// keeps the zero value and renders images as before, so this field can
	// never silently strip images on a path that has no capability data.
	// Models absent from every registry tier resolve to the optimistic
	// default (Attachment: true) and are never downgraded.
	VisionDowngrade bool             `json:"vision_downgrade,omitempty"`
	Messages        []Message        `json:"messages"`
	Tools           []ToolDefinition `json:"tools,omitempty"`
	MaxTokens       int              `json:"max_tokens"`
	// CallPurpose declares what the call is for; it selects the sampling
	// policy (see the CallPurpose type). Empty = executor (vendor preset).
	CallPurpose CallPurpose `json:"call_purpose,omitempty"`
	// Sampling parameters. nil = do not send (use the provider's default).
	// Per-field priority: an explicit value here beats the family preset the
	// router injects from its sampling func (see Router.applyDefaultSampling).
	Temperature       *float64 `json:"temperature,omitempty"`        // nil = use provider default
	TopP              *float64 `json:"top_p,omitempty"`              // nil = use provider default
	TopK              *int     `json:"top_k,omitempty"`              // nil = use provider default; not part of the official OpenAI schema
	RepetitionPenalty *float64 `json:"repetition_penalty,omitempty"` // nil = use provider default; OpenAI-compatible servers only
	PresencePenalty   *float64 `json:"presence_penalty,omitempty"`   // nil = use provider default
	ReasoningEffort   string   `json:"reasoning_effort,omitempty"`   // native reasoning value (e.g. "On", "high", "HIGH")

	// DeltaSink, when non-nil, asks the provider to STREAM the completion: the
	// provider invokes it synchronously for each incremental text/reasoning
	// delta as it arrives off the wire, then returns the same fully-assembled
	// *ChatResponse the non-streaming path would. A nil DeltaSink (the default)
	// selects the ordinary synchronous path, so existing callers and providers
	// are unaffected — streaming is purely additive and opt-in.
	//
	// Returning an error from DeltaSink ABORTS the stream: the provider stops
	// reading and returns the error to the caller (host-side cancellation).
	//
	// DeltaSink is a runtime-only hook and is never serialized (json:"-"): a
	// function cannot be represented in JSON, and request dumps must not attempt
	// to. It is not part of the wire contract and carries no request semantics
	// of its own — it only changes delivery timing.
	DeltaSink func(StreamDelta) error `json:"-"`
}

// ChatResponse — LLM response.
type ChatResponse struct {
	Model      string     `json:"model"`  // Model ID used for this response
	Family     string     `json:"family"` // Model family for prompt/parameter adaptation
	Message    Message    `json:"message"`
	Reasoning  string     `json:"reasoning"` // Extended thinking/reasoning (if model supports)
	Usage      TokenUsage `json:"usage"`
	StopReason string     `json:"stop_reason"` // "end_turn" | "tool_use" | "max_tokens"
	// TruncatedByTokenLimit reports that the provider ended generation
	// because the response hit its output-token limit (OpenAI Chat
	// Completions finish reason "length", Responses status
	// incomplete/max_output_tokens, Google finishReason MAX_TOKENS,
	// Anthropic stop_reason max_tokens). StopReason cannot carry this
	// signal reliably: every converter maps a response carrying tool calls
	// to "tool_use" before the truncation reason would surface, so a
	// response truncated mid-tool-call is otherwise indistinguishable from
	// a deliberate stop. This field preserves the provider's truncation
	// signal as advisory metadata only — dispatch semantics keep keying off
	// StopReason and ToolCalls presence, and consumers must never branch
	// control flow on it. Every converter sets it from the raw wire signal
	// BEFORE any tool_use stop-reason override applies.
	TruncatedByTokenLimit bool `json:"truncated_by_token_limit,omitempty"`
}

// TokenUsage — token consumption tracking.
type TokenUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	// CachedInputTokens reports the prompt tokens the provider served from
	// its prompt cache (cache hits). Wire spellings per provider: OpenAI Chat
	// Completions prompt_tokens_details.cached_tokens, DeepSeek
	// prompt_cache_hit_tokens, OpenAI Responses
	// input_tokens_details.cached_tokens, Anthropic cache_read_input_tokens.
	// It is a detail of InputTokens, never an addition to it: OpenAI-family
	// prompt_tokens/input_tokens already include the cached tokens, and
	// Anthropic InputTokens is the full sum including cache counters. Zero
	// when the provider (or endpoint) reports no cache detail.
	CachedInputTokens int `json:"cached_input_tokens,omitempty"`
	// CacheWriteTokens reports the prompt tokens the provider wrote into its
	// prompt cache on this request (Anthropic cache_creation_input_tokens;
	// the OpenAI-family wire formats carry no cache-write counter and
	// populate nothing here). Like CachedInputTokens it is a detail already
	// included in InputTokens, not an addition. Zero when unreported.
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

// normalizeResponse trims trailing whitespace from content and reasoning fields.
func normalizeResponse(resp *ChatResponse) {
	resp.Message.Content = strings.TrimRight(resp.Message.Content, strutil.InvisibleTrimSet)
	resp.Message.ReasoningContent = strings.TrimRight(resp.Message.ReasoningContent, strutil.InvisibleTrimSet)
	resp.Reasoning = strings.TrimRight(resp.Reasoning, strutil.InvisibleTrimSet)
}

// ToolDefinition — tool description for LLM (JSON Schema).
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}
