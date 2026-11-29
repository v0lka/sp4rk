package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	oai "github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"
)

// isTransientResponsesSSECode reports whether a Responses SSE event's error
// code names a TRANSIENT server-side failure — one the router may safely
// retry. The SSE transport carries no HTTP status, so a bare WrapProviderError
// with status 0 would classify every event failure as non-retryable and turn
// a plain server hiccup into a terminal task failure (the synchronous path's
// HTTP 429/500 equivalents are retryable). Request-shaped errors (invalid
// prompts, unsupported parameters, exhausted quota) stay non-retryable.
//
// The list is curated from the codes OpenAI-compatible gateways emit in
// pre-delta `error` events and terminal `response.failed` events, plus the
// OpenAI HTTP-era spellings whose status equivalents are already retryable
// through classifyHTTPStatus (engine_overloaded ↔ 503, service_unavailable ↔
// 503). Unknown codes fail CLOSED (non-retryable) — a deliberate choice: a
// mis-classified request error retried by the router would repeat a doomed
// request, while a missed transient costs one caller-visible failure the
// router's higher-level retries can still absorb.
func isTransientResponsesSSECode(code string) bool {
	switch code {
	case "server_error", "server_busy", "timeout", "rate_limit_exceeded", "overloaded_error",
		"engine_overloaded", "service_unavailable":
		return true
	default:
		return false
	}
}

// responsesSSEKindForCode maps a transient SSE error code to its
// transport-independent ErrKind (mirroring errKindForStatus for the codes
// that have an HTTP equivalent).
func responsesSSEKindForCode(code string) ErrKind {
	switch code {
	case "rate_limit_exceeded":
		return ErrKindRateLimit
	case "server_busy", "overloaded_error":
		return ErrKindOverloaded
	default:
		return ""
	}
}

// responsesSSEError builds the *Error for an SSE-level failure event (a flat
// `error` event or a terminal `response.failed`), classifying transient
// server-side codes as retryable. kind labels the event shape in the message.
func responsesSSEError(providerName, kind, code, message string) *Error {
	return &Error{
		Provider:  providerName,
		Retryable: isTransientResponsesSSECode(code),
		ErrKind:   responsesSSEKindForCode(code),
		Err:       fmt.Errorf("responses API (stream): %s: %s: %s", kind, code, message),
	}
}

// newResponsesClient creates an official OpenAI SDK client for the Responses API.
// tokenSource optionally injects per-request bearer credentials (nil = static
// apiKey only); see TokenSource and tokenSourceMiddleware.
func newResponsesClient(apiKey, baseURL string, httpClient *http.Client, tokenSource TokenSource, logger *slog.Logger) *oai.Client {
	opts := []option.RequestOption{
		option.WithAPIKey(apiKey),
		// Normalize streaming (SSE) response bodies so data-less and truncated
		// events cannot abort the call — see sse_sanitize.go. The Responses
		// streaming path is where a ChatGPT OAuth Codex backend's empty/split
		// events previously produced `responses API: unexpected end of JSON
		// input`.
		option.WithMiddleware(sseSanitizingMiddleware(logger)),
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	if httpClient != nil {
		opts = append(opts, option.WithHTTPClient(httpClient))
	}
	if tokenSource != nil {
		// Same rationale as the Chat Completions client: a TokenSource
		// failure must abort the call, not be retried inside the SDK before
		// the router's policy can classify it (see NewOpenAIProvider).
		opts = append(opts, option.WithMaxRetries(0), option.WithMiddleware(tokenSourceMiddleware(tokenSource)))
	}
	client := oai.NewClient(opts...)
	return &client
}

// responsesAPICompletion performs a non-streaming Responses API call.
// baseURL is the provider's configured base URL (empty = official OpenAI).
// logger is used for debug-level diagnostics and the connection-level
// transport WARN annotation (nil = slog.Default()).
func responsesAPICompletion(ctx context.Context, client *oai.Client, providerName, baseURL string, req ChatRequest, logger *slog.Logger) (*ChatResponse, error) {
	// Validate image blocks up front so a missing MediaType/ImageB64 yields a
	// clear local error instead of an opaque API 400.
	for _, msg := range req.Messages {
		if err := ValidateContentBlocks(msg.ContentBlocks); err != nil {
			return nil, fmt.Errorf("%s: %w", providerName, err)
		}
	}

	// Tool names are mapped per request (see toolname.go): the same
	// wire-spelling adaptation the Chat Completions path applies, since the
	// Responses API enforces the identical ^[a-zA-Z0-9_-]{1,64}$ name
	// pattern on tool definitions, history function_call items and the
	// model's output.
	mapping := newToolNameMapping(req.Tools, defaultToolNamePolicy, logger)
	params := buildResponsesParams(req, baseURL, logger, mapping)

	resp, err := client.Responses.New(ctx, params)
	if err != nil {
		return nil, annotateResponsesTransport(logger, providerName, wrapResponsesError(providerName, err), params)
	}

	converted, err := convertResponsesResponse(resp, mapping)
	if err != nil {
		return nil, err
	}
	finalizeToolCallArguments(logger, providerName, responsesWireFinish(resp), req.Model, converted.Message.ToolCalls)
	return converted, nil
}

// responsesAPICompletionStream performs a streaming Responses API call. It is
// selected when the endpoint requires streaming on the wire (requireStreaming,
// e.g. a ChatGPT OAuth Codex backend that answers non-streaming requests with
// an error) or when the caller opted into incremental delivery via
// req.DeltaSink. Text deltas (response.output_text.delta) and reasoning
// summary deltas (response.reasoning_summary_text.delta) are forwarded to
// req.DeltaSink as they arrive (when set); a sink error aborts the stream and
// is surfaced to the caller unchanged (host-side cancellation).
//
// The final ChatResponse is assembled from the terminal event's Response —
// response.completed / response.incomplete carry usage and status — via the
// same convertResponsesResponse the synchronous path uses, so the host still
// receives one fully assembled *ChatResponse, exactly as today. The deltas
// and completed output items (response.output_item.done) are additionally
// accumulated in-call and merged in as a strict fallback (see
// applyStreamedOutputFallback): some backends — observed on ChatGPT OAuth
// Codex endpoints — stream the full completion but deliver the terminal
// Response with an empty output list, which would otherwise surface as an
// empty Message (hosts then fail one-shot JSON extraction). Failure events
// are surfaced as errors instead of a degenerate empty response: an `error`
// event mid-stream and a terminal response.failed both abort with the event's
// code/message (the streaming analogue of the synchronous path's HTTP-level
// failures).
//
// When requireStreaming is set, the request additionally pins Store=false,
// includes reasoning.encrypted_content, drops the max_output_tokens cap and
// clamps the reasoning effort "minimal" down to "low": stateless Codex-style
// backends keep no stored response, so the encrypted reasoning payload is
// the only way to round-trip reasoning items across turns
// (ReasoningItem.EncryptedContent is sent back by convertToResponsesInput),
// and they reject both the output cap and the "minimal" effort outright with
// HTTP 400 "Unsupported parameter: max_output_tokens" / "'minimal' is not
// supported".
func responsesAPICompletionStream(ctx context.Context, client *oai.Client, providerName, baseURL string, req ChatRequest, requireStreaming bool, logger *slog.Logger) (*ChatResponse, error) {
	// Validate image blocks up front so a missing MediaType/ImageB64 yields a
	// clear local error instead of an opaque API 400.
	for _, msg := range req.Messages {
		if err := ValidateContentBlocks(msg.ContentBlocks); err != nil {
			return nil, fmt.Errorf("%s: %w", providerName, err)
		}
	}

	mapping := newToolNameMapping(req.Tools, defaultToolNamePolicy, logger)
	params := buildResponsesParams(req, baseURL, logger, mapping)
	if requireStreaming {
		params.Store = param.NewOpt(false)
		params.Include = append(params.Include, responses.ResponseIncludableReasoningEncryptedContent)
		// Codex-style backends reject the output cap outright (HTTP 400
		// "Unsupported parameter: max_output_tokens"), so the cap must not
		// travel on the wire for them. The zero Opt omits the field entirely;
		// req.MaxTokens keeps its meaning only for endpoints that accept it.
		params.MaxOutputTokens = param.Opt[int64]{}
		// They also accept only the low..max effort ladder and reject
		// "none"/"minimal" with a retryable=false HTTP 400. The public API's
		// disable option is not an endpoint-level disable option here.
		// Supported values are: 'low', 'medium', 'high', 'xhigh', 'max'".
		// Clamp to the nearest supported rung.
		if params.Reasoning.Effort == "minimal" || params.Reasoning.Effort == "none" {
			params.Reasoning.Effort = "low"
		}
	}

	// NewStreaming sets stream:true on the wire request itself.
	stream := client.Responses.NewStreaming(ctx, params)
	defer func() { _ = stream.Close() }()

	var terminal *responses.Response
	var (
		textBuf      strings.Builder                     // response.output_text.delta payload
		refusalBuf   strings.Builder                     // response.refusal.delta payload
		reasoningBuf strings.Builder                     // response.reasoning_summary_text.delta payload
		doneItems    []responses.ResponseOutputItemUnion // items from response.output_item.done
	)
	for stream.Next() {
		ev := stream.Current()
		switch ev.Type {
		case "response.output_text.delta":
			if d := ev.Delta.OfString; d != "" {
				textBuf.WriteString(d)
				if req.DeltaSink != nil {
					if err := req.DeltaSink(StreamDelta{Text: d}); err != nil {
						return nil, err
					}
				}
			}
		case "response.refusal.delta":
			// The refusal channel streams its text through its own event
			// type while output_text stays silent; forwarding it keeps the
			// sink fed with the model's actual message, and the accumulated
			// text feeds the same empty-content fallback the terminal
			// conversion applies (see applyStreamedOutputFallback).
			if d := ev.Delta.OfString; d != "" {
				refusalBuf.WriteString(d)
				if req.DeltaSink != nil {
					if err := req.DeltaSink(StreamDelta{Text: d}); err != nil {
						return nil, err
					}
				}
			}
		case "response.reasoning_summary_text.delta":
			if d := ev.Delta.OfString; d != "" {
				reasoningBuf.WriteString(d)
				if req.DeltaSink != nil {
					if err := req.DeltaSink(StreamDelta{Reasoning: d}); err != nil {
						return nil, err
					}
				}
			}
		case "response.output_item.done":
			doneItems = append(doneItems, ev.Item)
		case "error":
			// The flat union carries Code/Message/Param directly; the SDK's
			// stream layer only bails on a top-level `error` member, which the
			// error event itself does not carry (its fields are flat).
			return nil, responsesSSEError(providerName, "error event", ev.Code, ev.Message)
		case "response.completed", "response.incomplete":
			r := ev.Response
			terminal = &r
		case "response.failed":
			r := ev.Response
			return nil, responsesSSEError(providerName, "response failed", string(r.Error.Code), r.Error.Message)
		}
	}
	if err := stream.Err(); err != nil {
		return nil, annotateResponsesTransport(logger, providerName, wrapResponsesError(providerName, err), params)
	}
	if terminal == nil {
		return nil, WrapProviderError(providerName, 0,
			fmt.Errorf("responses API (stream): stream ended without a terminal response event: %w", io.ErrUnexpectedEOF))
	}

	converted, err := convertResponsesResponse(terminal, mapping)
	if err != nil {
		return nil, err
	}
	applyStreamedOutputFallback(converted, textBuf.String(), refusalBuf.String(), reasoningBuf.String(), doneItems, mapping)
	finalizeToolCallArguments(logger, providerName, responsesWireFinish(terminal), req.Model, converted.Message.ToolCalls)
	return converted, nil
}

// buildResponsesParams constructs ResponseNewParams from a ChatRequest.
// baseURL is the provider's configured base URL (empty = official OpenAI);
// it controls whether OpenAI-specific fields like `store` are included.
// logger is used for debug-level diagnostics (nil = slog.Default()).
// mapping adapts tool names to the wire (see toolname.go); nil keeps every
// legal name untouched.
func buildResponsesParams(req ChatRequest, baseURL string, logger *slog.Logger, mapping *toolNameMapping) responses.ResponseNewParams {
	systemPrompt, filteredMsgs := ExtractSystemPrompt(req.Messages)

	params := responses.ResponseNewParams{
		Model: req.Model,
		Input: responses.ResponseNewParamsInputUnion{
			OfInputItemList: convertToResponsesInput(filteredMsgs, logger, mapping, req.VisionDowngrade),
		},
	}

	// `store` is an OpenAI-specific Responses API parameter. Compatible
	// providers (custom baseURL) may not support it and return 400. Only
	// send it for the official OpenAI endpoint where it disables server-side
	// response storage for privacy.
	if baseURL == "" {
		params.Store = param.NewOpt(false)
	}

	if systemPrompt != "" {
		params.Instructions = param.NewOpt(systemPrompt)
	}

	if req.MaxTokens > 0 {
		params.MaxOutputTokens = param.NewOpt(int64(req.MaxTokens))
	}

	// The Responses API supports temperature and top_p; it has no
	// presence_penalty/top_k/repetition_penalty parameters.
	if req.Temperature != nil {
		params.Temperature = param.NewOpt(*req.Temperature)
	}
	if req.TopP != nil {
		params.TopP = param.NewOpt(*req.TopP)
	}

	// Only send reasoning if the effort value is valid for the OpenAI
	// Responses API. Invalid values (e.g. "On" from Anthropic/GLM families)
	// cause a 400 error. Valid values are protocol-wide; model options are
	// resolved separately by ModelReasoningOptions/ReasoningForCall.
	if isValidResponsesReasoningEffort(req.ReasoningEffort) {
		params.Reasoning = shared.ReasoningParam{
			Effort:  shared.ReasoningEffort(req.ReasoningEffort),
			Summary: shared.ReasoningSummaryAuto,
		}
	}

	if len(req.Tools) > 0 {
		params.Tools = convertToResponsesTools(req.Tools, mapping)
	}

	return params
}

// isValidResponsesReasoningEffort returns true if the effort string is a valid
// value for the OpenAI Responses API reasoning.effort parameter. The Responses
// API accepts: none, minimal, low, medium, high, xhigh and max. Each
// model supports only a subset, described by ModelReasoningOptions.
// Other family-specific values like "On"/"Off" (Anthropic, GLM, Qwen) or
// "Max"/"High" (DeepSeek) are not accepted by the Responses API.
func isValidResponsesReasoningEffort(effort string) bool {
	switch effort {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

// loggerOrDefault returns l if non-nil, otherwise slog.Default().
func loggerOrDefault(l *slog.Logger) *slog.Logger {
	if l != nil {
		return l
	}
	return slog.Default()
}

// convertToResponsesInput converts internal messages to Responses API input items.
// logger is used for debug-level diagnostics when unknown block types are
// encountered (nil = slog.Default()).
// mapping re-spells assistant-history function_call names with the same wire
// mapping the tool definitions use; nil sanitizes directly (see
// toolname.go — every history name stays endpoint-legal, so stale or
// hallucinated history entries cannot poison the request with an
// HTTP-400-rejected pattern).
//
// visionDowngrade is ChatRequest.VisionDowngrade: the resolved model cannot
// consume image input, so every image block renders as the "[image omitted:
// model lacks vision]" text placeholder and no image item reaches the wire.
//
// Tool-image degradation: a function_call_output item carries string output
// only, so each image a tool result brings is re-emitted in a synthetic USER
// message item ("[image from <tool> call N]" input_text + input_image) placed
// strictly AFTER the function_call_output. Synthetic items are buffered
// across each run of consecutive tool messages and flushed when the run ends,
// so every function_call of an assistant turn keeps its output adjacent
// (assistant → call → output → call → output → user images).
func convertToResponsesInput(messages []Message, logger *slog.Logger, mapping *toolNameMapping, visionDowngrade bool) responses.ResponseInputParam {
	logger = loggerOrDefault(logger)
	callIDToName := buildToolCallIDIndex(messages)
	items := make(responses.ResponseInputParam, 0, len(messages))
	// pendingImageItems buffers the synthetic user-message items of the
	// current run of consecutive tool messages.
	var pendingImageItems []responses.ResponseInputItemUnionParam
	flushPending := func() {
		items = append(items, pendingImageItems...)
		pendingImageItems = nil
	}
	for _, msg := range messages {
		if msg.Role != "tool" {
			flushPending()
		}
		switch msg.Role {
		case "user":
			// When ContentBlocks are present, render them as multipart content
			// (input_text and/or input_image parts) instead of the plain
			// Content string. NormalizeContentBlocks prepends Content as a
			// text block when the blocks carry no text, so the task text
			// always reaches the model. Text-only messages without
			// ContentBlocks keep the existing OfString path.
			blocks := NormalizeContentBlocks(msg)
			if blocks != nil {
				contentList := make(responses.ResponseInputMessageContentListParam, 0, len(blocks))
				for _, block := range blocks {
					switch block.Type {
					case "text":
						contentList = append(contentList, responses.ResponseInputContentParamOfInputText(block.Text))
					case "image":
						if visionDowngrade {
							contentList = append(contentList, responses.ResponseInputContentParamOfInputText(VisionOmittedPlaceholder))
							continue
						}
						contentList = append(contentList, responses.ResponseInputContentUnionParam{
							OfInputImage: &responses.ResponseInputImageParam{
								Detail:   responses.ResponseInputImageDetailAuto,
								ImageURL: param.NewOpt("data:" + block.MediaType + ";base64," + block.ImageB64),
							},
						})
					default:
						// Unknown block types are skipped (consistent with other
						// providers); log at debug so misconfigured callers can
						// diagnose silently dropped content.
						logger.Debug("openai responses: skipping unknown content block type",
							"block_type", block.Type)
					}
				}
				items = append(items, responses.ResponseInputItemUnionParam{
					OfMessage: &responses.EasyInputMessageParam{
						Role: responses.EasyInputMessageRoleUser,
						Content: responses.EasyInputMessageContentUnionParam{
							OfInputItemContentList: contentList,
						},
					},
				})
			} else {
				items = append(items, responses.ResponseInputItemUnionParam{
					OfMessage: &responses.EasyInputMessageParam{
						Role: responses.EasyInputMessageRoleUser,
						Content: responses.EasyInputMessageContentUnionParam{
							OfString: param.NewOpt(msg.Content),
						},
					},
				})
			}

		case "assistant":
			// Re-emit reasoning items first (with their original IDs) so the
			// Responses API can maintain the reasoning chain across turns.
			// This is critical for reasoning models (e.g. Codex): without
			// round-tripping reasoning items, the model loses its committed
			// plan between ReAct iterations and reverts to read-only exploration.
			// EncryptedContent (present when the response was generated with
			// include reasoning.encrypted_content) is sent back verbatim so a
			// stateless backend can decrypt the reasoning it did not store.
			for _, ri := range msg.ReasoningItems {
				summaryParams := make([]responses.ResponseReasoningItemSummaryParam, 0, 1)
				if ri.Summary != "" {
					summaryParams = append(summaryParams, responses.ResponseReasoningItemSummaryParam{
						Text: ri.Summary,
					})
				}
				reasoningParam := responses.ResponseReasoningItemParam{
					ID:      ri.ID,
					Summary: summaryParams,
				}
				if ri.EncryptedContent != "" {
					reasoningParam.EncryptedContent = param.NewOpt(ri.EncryptedContent)
				}
				items = append(items, responses.ResponseInputItemUnionParam{
					OfReasoning: &reasoningParam,
				})
			}

			// If assistant has tool calls, add the text message (if any) and then each function_call
			if msg.Content != "" {
				items = append(items, responses.ResponseInputItemUnionParam{
					OfMessage: &responses.EasyInputMessageParam{
						Role: responses.EasyInputMessageRoleAssistant,
						Content: responses.EasyInputMessageContentUnionParam{
							OfString: param.NewOpt(msg.Content),
						},
					},
				})
			}
			for _, tc := range msg.ToolCalls {
				items = append(items, responses.ResponseInputItemUnionParam{
					OfFunctionCall: &responses.ResponseFunctionToolCallParam{
						CallID:    tc.ID,
						Name:      mapping.wireFor(tc.Name),
						Arguments: string(tc.Input),
					},
				})
			}

		case "tool":
			output := msg.Content
			if output == "" {
				output = "(no output)"
			}
			images := imageBlocks(msg)
			if visionDowngrade {
				output = appendOmittedPlaceholders(output, len(images))
			}
			items = append(items, responses.ResponseInputItemUnionParam{
				OfFunctionCallOutput: &responses.ResponseInputItemFunctionCallOutputParam{
					CallID: msg.ToolCallID,
					Output: output,
				},
			})
			if visionDowngrade || len(images) == 0 {
				continue
			}
			// Degradation: the function_call_output carries the text only;
			// the images ride a synthetic user message buffered until the
			// tool-message run ends (see the function comment). The label
			// carries the WIRE spelling — what the model saw in its own
			// function_call — resolved through the same mapping as the tool
			// definitions and the assistant-history names (the Google path
			// resolves it the same way), and re-establishes the
			// untrusted-content boundary when the tool output was wrapped.
			name := msg.ToolCallID
			if n, ok := callIDToName[msg.ToolCallID]; ok {
				name = mapping.wireFor(n)
			}
			contentList := make(responses.ResponseInputMessageContentListParam, 0, len(images)*2)
			for i, img := range images {
				contentList = append(contentList,
					responses.ResponseInputContentParamOfInputText(ToolImageLabelText(name, i+1, msg.Untrusted)),
					responses.ResponseInputContentUnionParam{
						OfInputImage: &responses.ResponseInputImageParam{
							Detail:   responses.ResponseInputImageDetailAuto,
							ImageURL: param.NewOpt("data:" + img.MediaType + ";base64," + img.ImageB64),
						},
					})
			}
			pendingImageItems = append(pendingImageItems, responses.ResponseInputItemUnionParam{
				OfMessage: &responses.EasyInputMessageParam{
					Role: responses.EasyInputMessageRoleUser,
					Content: responses.EasyInputMessageContentUnionParam{
						OfInputItemContentList: contentList,
					},
				},
			})
		}
	}
	flushPending()
	return items
}

// convertToResponsesTools converts internal tool definitions to Responses API tools.
//
// mapping adapts each tool name to the endpoint-legal wire spelling (see
// toolname.go): the Responses API enforces ^[a-zA-Z0-9_-]{1,64}$ on
// tools[].name, and an MCP-provided dotted name would fail the whole request.
func convertToResponsesTools(tools []ToolDefinition, mapping *toolNameMapping) []responses.ToolUnionParam {
	result := make([]responses.ToolUnionParam, 0, len(tools))
	for _, tool := range tools {
		// Start from the default object schema (mirroring the Chat path's
		// convertSchemaToMap) so a tool registered with a nil/empty
		// InputSchema still carries a "parameters" object on the wire: the
		// FunctionToolParam.Parameters field is tagged
		// "parameters,omitzero,required", so a nil map is omitted entirely
		// and the endpoint rejects the tool with HTTP 400
		// missing_required_parameter — while the same toolset works on the
		// Chat protocol, which installs exactly this default.
		params := defaultObjectSchema()
		if len(tool.InputSchema) > 0 {
			sanitized := SanitizeSchemaForOpenAI(tool.InputSchema)
			if err := json.Unmarshal(sanitized, &params); err != nil {
				params = defaultObjectSchema()
			}
		}
		result = append(result, responses.ToolParamOfFunction(
			mapping.wireFor(tool.Name),
			params,
			true,
		))
		// Set description on the just-created tool
		if tool.Description != "" {
			result[len(result)-1].OfFunction.Description = param.NewOpt(tool.Description)
		}
	}
	return result
}

// responsesTruncatedByTokenLimit reports whether a Responses API response
// ended generation because the output-token limit was reached (status
// incomplete with incomplete_details.reason "max_output_tokens"). This is the
// raw wire signal BEFORE mapResponsesStopReason's function_call override
// applies, so it stays truthful when tool calls force the tool_use stop
// reason.
func responsesTruncatedByTokenLimit(resp *responses.Response) bool {
	return resp.Status == responses.ResponseStatusIncomplete &&
		resp.IncompleteDetails.Reason == "max_output_tokens"
}

// responsesWireFinish renders a Responses API response's terminal status for
// diagnostics logging: the raw status spelling ("completed", "incomplete",
// "failed", "cancelled"), with the incomplete reason in parentheses when
// present — e.g. "incomplete(max_output_tokens)". Empty for a nil response.
func responsesWireFinish(resp *responses.Response) string {
	if resp == nil {
		return ""
	}
	status := string(resp.Status)
	if resp.Status == responses.ResponseStatusIncomplete && resp.IncompleteDetails.Reason != "" {
		return status + "(" + resp.IncompleteDetails.Reason + ")"
	}
	return status
}

// mapResponsesStopReason maps a Responses API response to a standard stop reason.
func mapResponsesStopReason(resp *responses.Response) string {
	// Check if output contains function calls
	for _, item := range resp.Output {
		if item.Type == "function_call" {
			return "tool_use"
		}
	}

	switch resp.Status {
	case responses.ResponseStatusCompleted:
		return "end_turn"
	case responses.ResponseStatusIncomplete:
		if responsesTruncatedByTokenLimit(resp) {
			return "max_tokens"
		}
		return "end_turn"
	case responses.ResponseStatusFailed:
		return "error"
	case responses.ResponseStatusCancelled:
		return "end_turn"
	default:
		return "end_turn"
	}
}

// convertResponsesResponse converts a Responses API response to our ChatResponse.
//
// mapping reverses the wire function_call names back to the registered names
// the executor dispatches by (see toolname.go); names outside the request's
// catalog pass through unchanged.
func convertResponsesResponse(resp *responses.Response, mapping *toolNameMapping) (*ChatResponse, error) {
	if resp == nil {
		return nil, errors.New("responses API: nil response")
	}

	message := Message{
		Role:    "assistant",
		Content: resp.OutputText(),
	}

	// Extract reasoning items and function_call items from the response output.
	var reasoningParts []string
	// Refusal parts ride message items' content ({"type":"refusal",...}) which
	// resp.OutputText() ignores — it assembles output_text parts only. A
	// refusal (or content-filtered answer) arrives as HTTP 200 with no text
	// parts, so without collecting them the run would finish as a deliberate
	// but EMPTY final answer.
	var refusalParts []string
	for _, item := range resp.Output {
		switch item.Type {
		case "reasoning":
			// Collect summary text from the reasoning item.
			summary := responsesReasoningSummary(item)
			if summary != "" {
				reasoningParts = append(reasoningParts, summary)
			}
			if item.ID != "" {
				message.ReasoningItems = append(message.ReasoningItems, ReasoningItem{
					ID:               item.ID,
					Summary:          summary,
					EncryptedContent: item.EncryptedContent,
				})
			}
		case "function_call":
			message.ToolCalls = append(message.ToolCalls, ToolCall{
				ID:    item.CallID,
				Name:  mapping.realFor(item.Name),
				Input: json.RawMessage(item.Arguments),
			})
		case "message":
			for _, part := range item.Content {
				if part.Type == "refusal" && part.Refusal != "" {
					refusalParts = append(refusalParts, part.Refusal)
				}
			}
		}
	}

	// Populate ReasoningContent and Reasoning from the concatenated reasoning summaries.
	// This makes reasoning visible to the UI and to non-Responses transports.
	if len(reasoningParts) > 0 {
		message.ReasoningContent = strings.Join(reasoningParts, "\n")
	}

	// Surface a refusal as the assistant content when the response carries no
	// output_text: the refusal text is the model's actual message, and
	// dropping it ends the run as an empty success.
	if message.Content == "" && len(refusalParts) > 0 {
		message.Content = strings.Join(refusalParts, "\n")
	}

	stopReason := mapResponsesStopReason(resp)

	result := &ChatResponse{
		Message:    message,
		StopReason: stopReason,
		// The raw incomplete/max_output_tokens status is the output-token
		// truncation signal; when the output carries function calls the
		// mapped stop reason above is forced to tool_use, so this field is
		// the only place the truncation survives (set from the raw wire
		// signal, not from the overridden stop reason).
		TruncatedByTokenLimit: responsesTruncatedByTokenLimit(resp),
		Usage: TokenUsage{
			InputTokens:  int(resp.Usage.InputTokens),
			OutputTokens: int(resp.Usage.OutputTokens),
			// input_tokens_details.cached_tokens is the Responses-API
			// spelling of the prompt-cache hit count; like the Chat
			// Completions detail it is a subset of input_tokens, so
			// InputTokens semantics stay unchanged.
			CachedInputTokens: int(resp.Usage.InputTokensDetails.CachedTokens),
		},
	}
	result.Reasoning = message.ReasoningContent
	return result, nil
}

// responsesReasoningSummary concatenates an output item's reasoning summary
// texts, newline-separated — the single spelling shared by
// convertResponsesResponse and applyStreamedOutputFallback so reasoning
// surfaces identically whichever path produced it.
func responsesReasoningSummary(item responses.ResponseOutputItemUnion) string {
	var b strings.Builder
	for _, s := range item.Summary {
		if s.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(s.Text)
		}
	}
	return b.String()
}

// applyStreamedOutputFallback merges the in-call streamed output into
// converted when the terminal event's Response omitted it. Some Responses
// backends (observed on ChatGPT OAuth Codex endpoints) bill and stream the
// full completion via response.output_text.delta /
// response.reasoning_summary_text.delta and response.output_item.done, yet
// deliver response.completed with an empty output list — assembling from the
// terminal alone then yields an empty Message, and hosts fail downstream
// (empty one-shot results, ErrNoJSON on routing extraction). The merge is
// strictly fallback: terminal content, reasoning and tool calls are never
// overridden, and appended items are de-duplicated by ID so a backend that
// emits both shapes does not double them. refusal carries the accumulated
// response.refusal.delta payload: a refusal-only stream has no output_text
// deltas, so without it the refusal would still assemble an empty Message.
//
// mapping reverses the wire names of merged function_call items back to the
// registered names (see convertResponsesResponse / toolname.go).
func applyStreamedOutputFallback(converted *ChatResponse, text, refusal, reasoning string, doneItems []responses.ResponseOutputItemUnion, mapping *toolNameMapping) {
	if converted == nil {
		return
	}

	// Message text: accumulated deltas first, else the message items that
	// arrived via response.output_item.done (no-delta backends).
	if converted.Message.Content == "" {
		switch {
		case text != "":
			converted.Message.Content = text
		case refusal != "":
			// A refusal streams its text via response.refusal.delta with
			// output_text silent; surface it as the message content so the
			// run does not end as an empty success.
			converted.Message.Content = refusal
		default:
			var b strings.Builder
			for _, item := range doneItems {
				if item.Type != "message" {
					continue
				}
				for _, part := range item.Content {
					if part.Type == "output_text" {
						b.WriteString(part.Text)
					}
				}
			}
			converted.Message.Content = b.String()
		}
	}

	// Reasoning: same policy — deltas first, else reasoning-item summaries
	// from output_item.done.
	if converted.Message.ReasoningContent == "" {
		if reasoning != "" {
			converted.Message.ReasoningContent = reasoning
		} else {
			var parts []string
			for _, item := range doneItems {
				if item.Type != "reasoning" {
					continue
				}
				if summary := responsesReasoningSummary(item); summary != "" {
					parts = append(parts, summary)
				}
			}
			if len(parts) > 0 {
				converted.Message.ReasoningContent = strings.Join(parts, "\n")
			}
		}
		if converted.Message.ReasoningContent != "" {
			converted.Reasoning = converted.Message.ReasoningContent
		}
	}

	// Output items the terminal Response omitted: reasoning items (carrying
	// EncryptedContent for the stateless round-trip) and function calls,
	// appended only when their IDs are not already present.
	knownReasoning := make(map[string]bool, len(converted.Message.ReasoningItems))
	for _, ri := range converted.Message.ReasoningItems {
		if ri.ID != "" {
			knownReasoning[ri.ID] = true
		}
	}
	knownCalls := make(map[string]bool, len(converted.Message.ToolCalls))
	for _, tc := range converted.Message.ToolCalls {
		if tc.ID != "" {
			knownCalls[tc.ID] = true
		}
	}
	for _, item := range doneItems {
		switch item.Type {
		case "reasoning":
			if item.ID == "" || knownReasoning[item.ID] {
				continue
			}
			knownReasoning[item.ID] = true
			converted.Message.ReasoningItems = append(converted.Message.ReasoningItems, ReasoningItem{
				ID:               item.ID,
				Summary:          responsesReasoningSummary(item),
				EncryptedContent: item.EncryptedContent,
			})
		case "function_call":
			if item.CallID == "" || knownCalls[item.CallID] {
				continue
			}
			knownCalls[item.CallID] = true
			converted.Message.ToolCalls = append(converted.Message.ToolCalls, ToolCall{
				ID:    item.CallID,
				Name:  mapping.realFor(item.Name),
				Input: json.RawMessage(item.Arguments),
			})
		}
	}

	// A merged function call means the model asked for a tool; mirror
	// mapResponsesStopReason's precedence (any function_call ⇒ tool_use).
	// TruncatedByTokenLimit is intentionally left untouched: it was set from
	// the terminal response's raw incomplete/max_output_tokens status BEFORE
	// this override, so a response truncated mid-tool-call keeps the
	// truncation signal even though StopReason reads tool_use.
	if len(converted.Message.ToolCalls) > 0 {
		converted.StopReason = "tool_use"
	}
}

// wrapResponsesError wraps errors from the official OpenAI SDK into our error type.
func wrapResponsesError(providerName string, err error) error {
	var apiErr *oai.Error
	if errors.As(err, &apiErr) {
		if msg := enrichOpenAIError(apiErr); msg != "" {
			return WrapProviderError(providerName, apiErr.StatusCode, fmt.Errorf("responses API: %s: %w", msg, err))
		}
		return WrapProviderError(providerName, apiErr.StatusCode, fmt.Errorf("responses API: %w", err))
	}
	return WrapProviderError(providerName, 0, fmt.Errorf("responses API: %w", err))
}

// annotateResponsesTransport decorates connection-level Responses API
// failures (HTTP 0 — the SDK surfaced no HTTP response at all) with the
// classified transport kind and the serialized request size, and logs the
// same at WARN — the Responses-path parity of annotateChatTransport
// (provider_openai.go). An "HTTP 0" failure otherwise reaches callers as an
// opaque string, leaving upstream consumers unable to tell a timeout from a
// mid-body reset from a payload-size-dependent gateway rejection — the
// triage data they need when a failure reproduces on specific payloads
// across runs. The suffix is appended OUTSIDE the *Error wrapper so
// retryability classification (which inspects the error chain, not the
// message) is untouched; HTTP-carrying failures, pre-call validation
// failures and caller-initiated cancellation (errors.Is(err,
// context.Canceled) — a routine host decision such as shutdown, pause, or a
// step budget, not a connection-level provider failure) pass through
// unchanged. err must already carry the provider's *Error wrapping
// (wrapResponsesError) so the HTTP-0 probe sees the classified chain. The
// size estimate is the marshaled request body (one marshal on the failure
// path only), and -1 when marshaling fails, so the number is always
// interpreted as approximate. The WARN attributes — provider, model,
// transport, request_bytes, err — carry no tokens or credentials.
func annotateResponsesTransport(logger *slog.Logger, providerName string, err error, params responses.ResponseNewParams) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	var llmErr *Error
	if !errors.As(err, &llmErr) || llmErr.StatusCode != 0 {
		return err
	}
	kind := TransportKind(err)
	if kind == "" {
		kind = "other"
	}
	reqBytes := int64(-1)
	if b, mErr := json.Marshal(params); mErr == nil {
		reqBytes = int64(len(b))
	}
	loggerOrDefault(logger).Warn("openai: connection-level responses API failure",
		"provider", providerName, "model", params.Model, "transport", kind,
		"request_bytes", reqBytes, "err", err.Error())
	return fmt.Errorf("%w (transport=%s, request_bytes=%d)", err, kind, reqBytes)
}
