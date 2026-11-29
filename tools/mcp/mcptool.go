package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/v0lka/sp4rk/llm"
	sdktools "github.com/v0lka/sp4rk/tools"
	"github.com/v0lka/sp4rk/tools/builtins"
)

// Caps bounding the image payload a single MCP tool call may deliver into
// ToolResult.Images. An MCP server is untrusted external infrastructure: a
// misbehaving or malicious server must not be able to flood the model context
// with arbitrary amounts of visual data through one call. The caps are
// per-call, enforced at the conversion boundary; images shed by a cap are
// reported to the model as a short notice instead of being lost silently.
const (
	// maxMCPResultImages bounds the number of image blocks one call may carry.
	maxMCPResultImages = 8
	// maxMCPResultImageBytes bounds the combined base64 payload of all image
	// blocks of one call — enforced on the normalized output the model
	// receives; the raw input base64 is bounded by the same constant before
	// any decode happens (see extractTextFromContent).
	maxMCPResultImageBytes = 4 << 20 // 4 MiB of base64 payload
)

// renderableImageMIMEs is the set of image media types the provider layer can
// actually put on the wire (Anthropic native tool_result images, OpenAI
// data URLs, Google inlineData): png, jpeg, gif, webp. An MCP server is
// untrusted external infrastructure; a MIME type outside this set would pass
// llm.ValidateContentBlocks (which checks field presence, not renderability)
// and then fail EVERY provider request while the block is prompt-resident —
// until history eviction removed it. The conversion boundary therefore sheds
// a non-renderable image with a notice, the same fail-closed shape as the
// empty-data/empty-MIME refusals in extractTextFromContent. Comparison is
// case-insensitive (MIME types are).
var renderableImageMIMEs = map[string]struct{}{
	"image/png":  {},
	"image/jpeg": {},
	"image/gif":  {},
	"image/webp": {},
}

// mcpImageLimits bounds the untrusted-payload decode pipeline: an 8000px
// decode ceiling (a hostile header claiming absurd dimensions must be
// refused before any pixel is expanded) and a 1568px normalized long side —
// the same bounded-decode shape as web_fetch's image path. MaxBytes is
// deliberately unset here: the input bound is enforced by the explicit
// per-call cap check in extractTextFromContent, and the delivered-payload
// bound by convertMCPResult's cap on the normalized base64.
var mcpImageLimits = builtins.ImageLimits{
	MaxDimension: 8000,
	LongSide:     1568,
}

// Compile-time check that Tool implements sdktools.ToolJudger.
var _ sdktools.ToolJudger = (*Tool)(nil)

// Tool wraps an MCP server tool as a sdktools.Tool interface implementation.
type Tool struct {
	server      *Server
	name        string
	description string
	inputSchema json.RawMessage
	untrusted   bool // cached: true for all MCP tools (external data source)
}

// SchemaSanitizer transforms an input schema (JSON Schema) before it is exposed to
// the LLM. It receives the server source name and the original schema, and returns
// the sanitized schema. Return the input unchanged to pass through.
type SchemaSanitizer func(source string, schema json.RawMessage) json.RawMessage

// NewTool creates a new Tool from the given server and tool info.
// Optional SchemaSanitizers are applied in order to transform the input schema
// before it is stored (e.g., to strip source-specific parameters the model
// should not be asked to fill).
func NewTool(server *Server, info ToolInfo, sanitizers ...SchemaSanitizer) *Tool {
	schema := info.InputSchema
	for _, s := range sanitizers {
		if s != nil {
			schema = s(server.Name(), schema)
		}
	}
	return &Tool{
		server:      server,
		name:        info.Name,
		description: info.Description,
		inputSchema: schema,
		untrusted:   true,
	}
}

// Name returns the tool's name.
func (t *Tool) Name() string {
	return t.name
}

// Description returns the tool's description.
func (t *Tool) Description() string {
	return t.description
}

// InputSchema returns the tool's JSON schema for input parameters.
func (t *Tool) InputSchema() json.RawMessage {
	return t.inputSchema
}

// DefaultPolicy returns PolicyUserConfirm as a conservative default for MCP tools.
func (t *Tool) DefaultPolicy() sdktools.ToolPolicy {
	return sdktools.PolicyUserConfirm
}

// IsUntrusted always returns true for MCP tools because their output
// comes from external servers and may contain adversarial content.
func (t *Tool) IsUntrusted() bool { return t.untrusted }

// Group returns the capability group of the owning server: the per-server
// override when configured, otherwise the transport-derived tag (stdio →
// local_mcp, http → remote_mcp). Evaluated against the server's current
// state so reconnected servers are re-tagged correctly.
func (t *Tool) Group() sdktools.ToolGroup {
	return t.server.ToolGroup()
}

// Execute calls the MCP server's tools/call endpoint with the provided input.
func (t *Tool) Execute(ctx context.Context, input json.RawMessage) (sdktools.ToolResult, error) {
	// Parse input JSON into a map for the MCP call
	var arguments map[string]any
	if len(input) > 0 {
		if err := json.Unmarshal(input, &arguments); err != nil {
			return sdktools.ParseInputError(err)
		}
	}

	// Call the tool on the MCP server
	result, err := t.server.CallTool(ctx, t.name, arguments)
	if err != nil {
		return sdktools.ToolResult{
			Content: fmt.Sprintf("MCP tool call failed: %v", err),
			IsError: true,
		}, nil
	}

	// Convert MCP result to ToolResult
	return convertMCPResult(result), nil
}

// convertMCPResult converts an MCP CallToolResult to our ToolResult format
// under the per-call caps.
func convertMCPResult(result *mcp.CallToolResult) sdktools.ToolResult {
	return convertMCPResultCapped(result, maxMCPResultImages, maxMCPResultImageBytes)
}

// convertMCPResultCapped is convertMCPResult with explicit caps — a test seam
// so the cap arithmetic can be pinned with small real payloads instead of
// 4 MiB fixtures.
//
// Text content lands in Content as before; image content maps into the image
// channel (ToolResult.Images) subject to the per-call caps, each payload
// validated and normalized into a bounded RGB JPEG before delivery (see
// extractTextFromContent); a mixed result delivers its text and its blocks
// side by side. Audio, resource links and embedded resources keep the legacy
// JSON-dump behavior.
func convertMCPResultCapped(result *mcp.CallToolResult, maxImages, maxBytes int) sdktools.ToolResult {
	if result == nil {
		return sdktools.ToolResult{
			Content: "",
			IsError: false,
		}
	}

	var contentParts []string
	var images []llm.ContentBlock
	var imageBytes int
	droppedImages := 0
	// normalizeBudget bounds the per-call decode/normalize work: at most
	// maxImages image elements ever pay the bounded-but-heavy pipeline, so
	// one hostile server call cannot amplify into unbounded aggregate decode
	// work even when every block is shed afterwards.
	normalizeBudget := maxImages

	for _, content := range result.Content {
		_, isImage := mcp.AsImageContent(content)
		// A GUARANTEED-shed image element is counted and skipped before its
		// decode/normalize pipeline runs: past the count cap, once the
		// remaining output budget is spent, or once the per-call decode
		// budget is used up, the block cannot survive — paying a full decode
		// for it only amplifies the call (a few-kilobyte flat-color PNG can
		// still decode to a ~250 MB buffer under the per-block ceiling).
		// AsImageContent is a cheap type check — no payload work — and text
		// elements still land below, unchanged.
		if isImage && (len(images) >= maxImages || normalizeBudget <= 0 || imageBytes >= maxBytes) {
			droppedImages++
			continue
		}
		if isImage {
			normalizeBudget--
		}
		text, block := extractTextFromContent(content)
		if block != nil {
			// Per-call output cap: shed the block and count it, so the
			// model can see that visual content was dropped rather than
			// misread a partial answer.
			if imageBytes+len(block.ImageB64) > maxBytes {
				droppedImages++
				continue
			}
			images = append(images, *block)
			imageBytes += len(block.ImageB64)
			continue
		}
		if text != "" {
			contentParts = append(contentParts, text)
		}
	}

	content := strings.Join(contentParts, "\n")

	// If there's structured content and no text content, try to marshal it
	if content == "" && result.StructuredContent != nil {
		jsonBytes, err := json.Marshal(result.StructuredContent)
		if err != nil {
			content = fmt.Sprintf("(failed to serialize structured content: %v)", err)
		} else {
			content = string(jsonBytes)
		}
	}

	if droppedImages > 0 {
		notice := fmt.Sprintf("(dropped %d image(s): per-call MCP image cap)", droppedImages)
		if content == "" {
			content = notice
		} else {
			content += "\n" + notice
		}
	}

	return sdktools.ToolResult{
		Content: content,
		IsError: result.IsError,
		Images:  images,
	}
}

// extractTextFromContent extracts the text channel of an MCP Content element
// and, when the element is image content, its image-channel block.
//
// Text content is returned verbatim. Image content is mapped to an
// llm.ContentBlock (Type "image") instead of the legacy JSON dump: the base64
// payload belongs in the image channel where providers can render it, not in
// the textual context. An image with an empty payload or MIME type cannot
// satisfy the ContentBlock image contract (both fields required, enforced by
// llm.ValidateContentBlocks at the provider boundary), so it is shed with a
// short notice rather than a possibly multi-megabyte JSON dump; a MIME type
// no provider can render (outside renderableImageMIMEs) is shed the same way
// — passing it through would poison every provider request while the block
// stays prompt-resident. A payload that is not well-formed base64 (a whole
// data URL, a truncated or broken-padded encoding) would fail every provider
// request the same way, so it is shed too (\r\n-wrapped input tolerated and
// normalized). A payload that IS well-formed base64 is then decoded and
// normalized through the shared builtins.NormalizeImage pipeline — bounded
// decode, downscale to the 1568px long side, uniform RGB JPEG out — so a
// non-decodable or oversized payload cannot ride the wire as a
// prompt-resident block, and the delivered base64 is always canonical. Every
// other content type (audio, resource link, embedded resource) keeps the
// legacy
// behavior: JSON-marshalled so the model receives the structured, parseable
// form of the content. mcp.GetTextFromContent is deliberately NOT used as the
// dispatch here: its default arm stringifies unrecognized content with
// fmt.Sprintf("%v", ...), so relying on it returning "" to reach a JSON
// fallback made that fallback unreachable — every non-text result was
// delivered as a Go value dump (finding 63).
func extractTextFromContent(content mcp.Content) (string, *llm.ContentBlock) {
	// Typed text content (the only shape the wire decoding produces: an
	// unrecognized content map fails ParseContent and surfaces as a call
	// error, so untyped maps never reach this function).
	if tc, ok := mcp.AsTextContent(content); ok {
		return tc.Text, nil
	}

	// Image content rides the image channel.
	if ic, ok := mcp.AsImageContent(content); ok {
		if ic.Data == "" {
			return "(image content dropped: empty image data)", nil
		}
		if ic.MIMEType == "" {
			return "(image content dropped: missing MIME type)", nil
		}
		// Normalized before both the allowlist check and the block: MIME
		// matching is case-insensitive, but the providers render exact
		// lowercase media types — a passthrough of the server's original
		// spelling could still fail the request.
		mediaType := strings.ToLower(strings.TrimSpace(ic.MIMEType))
		if _, renderable := renderableImageMIMEs[mediaType]; !renderable {
			return fmt.Sprintf("(image content dropped: unsupported MIME type %q — providers render image/png, image/jpeg, image/gif and image/webp only)", ic.MIMEType), nil
		}
		// The payload itself must be well-formed base64: the block becomes
		// prompt-resident, and a malformed payload (a whole data URL — ':'
		// ',' ';' are illegal base64 — a truncated or broken-padded encoding)
		// would be rejected by Anthropic, Google and OpenAI alike with
		// HTTP 400 on EVERY request until the block is evicted — the same
		// poison-the-request failure mode the MIME allowlist guards.
		// Decoding leniently (\r\n line wrapping tolerated) and re-encoding
		// in canonical std form sheds anything with illegal characters or
		// broken padding and normalizes wrapped payloads, so no provider
		// sees a non-canonical encoding.
		// Bound the decoding work before touching the bytes: the input is
		// untrusted, so a base64 payload past the per-call cap is shed up
		// front — before any decode allocates or processes it (the cap is
		// enforced on the input here and on the normalized output in
		// convertMCPResult — both bounded, neither implied).
		if len(ic.Data) > maxMCPResultImageBytes {
			return "(image content dropped: base64 payload exceeds the per-call size cap)", nil
		}
		decoded, err := base64.StdEncoding.DecodeString(ic.Data)
		if err != nil {
			return fmt.Sprintf("(image content dropped: payload is not valid base64: %v)", err), nil
		}
		// The base64 gate proves only ENCODING, not that the bytes are an
		// image: valid base64 of arbitrary bytes (or a real image far past
		// provider dimension limits) would ride the wire natively and fail
		// every provider request while prompt-resident — the same
		// poison-the-request failure mode the MIME/base64 gates close. So
		// the payload is normalized through the shared bounded pipeline
		// web_fetch uses: header + dimension-checked decode (a non-decodable
		// payload, or one past the decode ceiling, is shed here), downscale
		// to the provider-friendly long side, uniform RGB JPEG out. The
		// delivered block is always exactly what every provider renders.
		normalized, err := builtins.NormalizeImage(decoded, mcpImageLimits)
		if err != nil {
			return fmt.Sprintf("(image content dropped: %v)", err), nil
		}
		return "", &llm.ContentBlock{
			Type:      "image",
			ImageB64:  base64.StdEncoding.EncodeToString(normalized.JPEG),
			MediaType: "image/jpeg",
		}
	}

	// Try to marshal as JSON for other content types
	jsonBytes, err := json.Marshal(content)
	if err != nil {
		return fmt.Sprintf("(failed to serialize content: %v)", err), nil
	}
	return string(jsonBytes), nil
}

// ServerName returns the name of the MCP server this tool belongs to.
func (t *Tool) ServerName() string {
	return t.server.Name()
}

// Judge implements sdktools.ToolJudger for MCP tools.
// MCP tools have no tool-specific safety heuristic; a zero JudgeOutcome means
// "no tool-specific concern" — the registry executes directly under an
// AlwaysAllow override. MCP tools default to PolicyUserConfirm, so this is
// only reached via an explicit override.
func (t *Tool) Judge(_ context.Context, _ json.RawMessage) sdktools.JudgeOutcome {
	return sdktools.JudgeOutcome{} // no tool-specific concern
}
