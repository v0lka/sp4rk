package mcp

// Regression tests for the MCP image channel: image content of an MCP tool
// result maps into ToolResult.Images (llm.ContentBlock, Type "image") after
// the payload is validated and normalized (bounded decode, 1568px long side,
// uniform RGB JPEG) instead of the legacy base64 JSON dump in the text
// channel; text keeps its channel, a mixed result delivers both, the
// per-call caps bound how much visual data one (untrusted) server can push
// into the model context, and a payload that is valid base64 of non-image
// bytes is shed with a notice instead of becoming a prompt-resident block
// that fails every provider request.

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	_ "image/jpeg" // register the JPEG decoder for normalized-output assertions

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

// testImagePNG encodes a WxH gradient RGBA image as a real, decodable PNG
// payload — the conversion boundary normalizes payloads, so fixtures must be
// genuine image bytes, not arbitrary base64 strings.
func testImagePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x*7 + y*13), G: 90, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

// mustTestImageB64 is testImagePNG in the base64 form the MCP wire carries.
func mustTestImageB64(t *testing.T, w, h int) string {
	t.Helper()
	return base64.StdEncoding.EncodeToString(testImagePNG(t, w, h))
}

// decodeNormalizedJPEG asserts a block's payload is a real, decodable JPEG
// (the normalization pipeline's uniform output format) and returns its
// dimensions.
func decodeNormalizedJPEG(t *testing.T, b64 string) (w, h int) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode block base64: %v", err)
	}
	if len(raw) < 3 || raw[0] != 0xFF || raw[1] != 0xD8 || raw[2] != 0xFF {
		t.Fatalf("normalized payload is not a JPEG (leading bytes % X)", raw[:min(3, len(raw))])
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("normalized payload is not decodable: %v", err)
	}
	if format != "jpeg" {
		t.Fatalf("payload format = %q, want jpeg", format)
	}
	return cfg.Width, cfg.Height
}

func TestConvertMCPResult_ImageOnly_NoTextDump(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewImageContent(mustTestImageB64(t, 8, 6), "image/jpeg"),
		},
	})
	if result.Content != "" {
		t.Errorf("image-only result must not emit text, got %q", result.Content)
	}
	if len(result.Images) != 1 {
		t.Fatalf("expected 1 image block, got %d", len(result.Images))
	}
	// The payload is normalized to the uniform JPEG wire form.
	if w, h := decodeNormalizedJPEG(t, result.Images[0].ImageB64); w != 8 || h != 6 {
		t.Errorf("normalized block = %dx%d, want the source 8x6", w, h)
	}
	if result.Images[0].Type != "image" || result.Images[0].MediaType != "image/jpeg" {
		t.Errorf("unexpected image block: %+v", result.Images[0])
	}
}

func TestConvertMCPResult_Mixed_TextAndBlocks(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewImageContent(mustTestImageB64(t, 8, 6), "image/png"),
			mcp.NewTextContent("analysis follows"),
			mcp.NewImageContent(mustTestImageB64(t, 10, 4), "image/png"),
		},
	})
	if result.Content != "analysis follows" {
		t.Errorf("expected only the text part in Content, got %q", result.Content)
	}
	if len(result.Images) != 2 {
		t.Fatalf("expected 2 image blocks, got %d", len(result.Images))
	}
	w0, h0 := decodeNormalizedJPEG(t, result.Images[0].ImageB64)
	w1, h1 := decodeNormalizedJPEG(t, result.Images[1].ImageB64)
	if w0 != 8 || h0 != 6 || w1 != 10 || h1 != 4 {
		t.Errorf("image blocks lost their order/dimensions: %dx%d, %dx%d", w0, h0, w1, h1)
	}
	if result.Images[0].MediaType != "image/jpeg" || result.Images[1].MediaType != "image/jpeg" {
		t.Errorf("blocks must carry the uniform normalized media type: %+v", result.Images)
	}
}

// TestConvertMCPResult_TextOnly_ImagesNil pins the legacy invariant: a
// text-only result leaves Images nil (the zero value), never an empty
// non-nil slice.
func TestConvertMCPResult_TextOnly_ImagesNil(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{mcp.NewTextContent("plain text")},
	})
	if result.Images != nil {
		t.Errorf("text-only result must keep Images nil, got %+v", result.Images)
	}
}

func TestConvertMCPResult_InvalidImage_NoticeOnly(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewImageContent("", "image/png"), // no data
		},
	})
	if len(result.Images) != 0 {
		t.Errorf("invalid image must not produce a block, got %+v", result.Images)
	}
	if !strings.Contains(result.Content, "empty image data") {
		t.Errorf("expected a drop notice in text, got %q", result.Content)
	}
}

// TestConvertMCPResult_UnrenderableMIME_ShedsWithNotice pins the MIME
// allowlist: a media type no provider can render (bmp, svg, heic — anything
// outside image/png|jpeg|gif|webp) is shed with a notice instead of becoming
// a block that would fail every provider request while prompt-resident.
// Matching is case-insensitive.
func TestConvertMCPResult_UnrenderableMIME_ShedsWithNotice(t *testing.T) {
	for _, tc := range []struct{ mime, label string }{
		{"image/bmp", "bmp"},
		{"image/svg+xml", "svg"},
		{"image/heic", "heic"},
		{"IMAGE/PNG", "case-insensitive-uppercase"}, // renderable despite case
	} {
		t.Run(tc.label, func(t *testing.T) {
			result := convertMCPResult(&mcp.CallToolResult{
				Content: []mcp.Content{mcp.NewImageContent(mustTestImageB64(t, 6, 6), tc.mime)},
			})
			if tc.mime == "IMAGE/PNG" {
				// Uppercase spelling of a renderable type must survive the
				// MIME gate; normalization then delivers the uniform JPEG
				// wire form (the MIME gate only decides renderability).
				if len(result.Images) != 1 || result.Images[0].MediaType != "image/jpeg" {
					t.Fatalf("case-insensitive renderable MIME must produce a normalized block, got %+v (content %q)", result.Images, result.Content)
				}
				return
			}
			if len(result.Images) != 0 {
				t.Errorf("unrenderable MIME %q must not produce a block, got %+v", tc.mime, result.Images)
			}
			if !strings.Contains(result.Content, "unsupported MIME type") {
				t.Errorf("expected an unsupported-MIME drop notice in text, got %q", result.Content)
			}
		})
	}
}

// TestConvertMCPResult_MalformedBase64_ShedsWithNotice pins the payload
// validation: base64 no provider would accept (a whole data URL — ':', ',',
// ';' are illegal base64 characters — a truncated encoding, data after
// padding, embedded whitespace) is shed with a notice instead of becoming a
// prompt-resident block that fails every provider request until eviction.
func TestConvertMCPResult_MalformedBase64_ShedsWithNotice(t *testing.T) {
	for _, tc := range []struct{ label, data string }{
		{"data-url", "data:image/png;base64,iVBORw0KGgo="},
		{"truncated", "c2hvdA"},
		{"data-after-padding", "c2hvdA==c2hv"},
		{"embedded-space", "c2hv dA=="},
	} {
		t.Run(tc.label, func(t *testing.T) {
			result := convertMCPResult(&mcp.CallToolResult{
				Content: []mcp.Content{mcp.NewImageContent(tc.data, "image/png")},
			})
			if len(result.Images) != 0 {
				t.Errorf("malformed payload %q must not produce a block, got %+v", tc.data, result.Images)
			}
			if !strings.Contains(result.Content, "not valid base64") {
				t.Errorf("expected a base64 drop notice in text, got %q", result.Content)
			}
		})
	}
}

// TestConvertMCPResult_NonImagePayload_ShedsWithNotice pins the decodability
// gate: valid base64 of bytes that are NOT an image (a buggy or hostile
// server labelling arbitrary bytes image/png) must not become a
// prompt-resident block that fails every provider request until eviction —
// it is shed with the same notice shape as the encoding/MIME refusals.
func TestConvertMCPResult_NonImagePayload_ShedsWithNotice(t *testing.T) {
	notAnImage := base64.StdEncoding.EncodeToString([]byte("plain diagnostic bytes, no image anywhere"))
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{mcp.NewImageContent(notAnImage, "image/png")},
	})
	if len(result.Images) != 0 {
		t.Errorf("non-image payload must not produce a block, got %+v", result.Images)
	}
	if !strings.Contains(result.Content, "image content dropped") {
		t.Errorf("expected a drop notice in text, got %q", result.Content)
	}
}

// TestConvertMCPResult_OversizedDecodeRefused pins the decode ceiling: a
// real image whose header dimensions exceed the 8000px decode bound is
// refused before any pixel is expanded (a hostile payload advertising huge
// dimensions must not decompress to gigabytes of RAM).
func TestConvertMCPResult_OversizedDecodeRefused(t *testing.T) {
	// 8001x1 is a real, valid PNG — one pixel past the ceiling.
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{mcp.NewImageContent(mustTestImageB64(t, 8001, 1), "image/png")},
	})
	if len(result.Images) != 0 {
		t.Errorf("oversized image must not produce a block, got %+v", result.Images)
	}
	if !strings.Contains(result.Content, "exceed the") {
		t.Errorf("expected the dimension-refusal notice in text, got %q", result.Content)
	}
}

// TestConvertMCPResult_DownscaledToLongSide pins the normalization side
// effect: an oversized-but-decodable source is downscaled to the 1568px
// provider-friendly long side instead of shipping provider-hostile
// dimensions on the wire.
func TestConvertMCPResult_DownscaledToLongSide(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{mcp.NewImageContent(mustTestImageB64(t, 2000, 100), "image/png")},
	})
	if len(result.Images) != 1 {
		t.Fatalf("expected the oversized source to be normalized, not shed, got %+v (content %q)", result.Images, result.Content)
	}
	w, h := decodeNormalizedJPEG(t, result.Images[0].ImageB64)
	if max(w, h) != 1568 {
		t.Errorf("normalized long side = %d, want 1568", max(w, h))
	}
	if w > 2000 || h > 100 {
		t.Errorf("normalized %dx%d exceeds the source bounds", w, h)
	}
}

// TestConvertMCPResult_InputSizeCapShedsBeforeDecode pins the input-side
// bound: base64 past the per-call cap is shed before any decode work, no
// matter what it contains.
func TestConvertMCPResult_InputSizeCapShedsBeforeDecode(t *testing.T) {
	// maxMCPResultImageBytes + 4 keeps the length a multiple of 4: valid
	// base64, so the shed happens at the input-size cap, not the encoding
	// gate.
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{mcp.NewImageContent(strings.Repeat("a", maxMCPResultImageBytes+4), "image/png")},
	})
	if len(result.Images) != 0 {
		t.Errorf("over-cap input must not produce a block, got %+v", result.Images)
	}
	if !strings.Contains(result.Content, "exceeds the per-call size cap") {
		t.Errorf("expected the input-cap drop notice in text, got %q", result.Content)
	}
}

// TestConvertMCPResult_WrappedBase64Normalized pins the lenient arm: \r\n
// line wrapping is tolerated (servers routinely emit wrapped base64) and the
// delivered block carries canonical std base64 of the normalized JPEG.
func TestConvertMCPResult_WrappedBase64Normalized(t *testing.T) {
	plain := base64.StdEncoding.EncodeToString(testImagePNG(t, 6, 6))
	wrapped := plain[:4] + "\r\n" + plain[4:]
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{mcp.NewImageContent(wrapped, "image/png")},
	})
	if len(result.Images) != 1 {
		t.Fatalf("wrapped payload must survive, got %+v (content %q)", result.Images, result.Content)
	}
	if w, h := decodeNormalizedJPEG(t, result.Images[0].ImageB64); w != 6 || h != 6 {
		t.Fatalf("wrapped payload must decode to the normalized 6x6 block, got %dx%d", w, h)
	}
}

// TestConvertMCPResult_ImageCountCap verifies the count cap: at most
// maxMCPResultImages blocks survive one call; the shed images are reported
// in the text channel.
func TestConvertMCPResult_ImageCountCap(t *testing.T) {
	img := mustTestImageB64(t, 3, 3)
	content := make([]mcp.Content, 0, maxMCPResultImages+2)
	for i := 0; i < maxMCPResultImages+2; i++ {
		content = append(content, mcp.NewImageContent(img, "image/png"))
	}
	result := convertMCPResult(&mcp.CallToolResult{Content: content})

	if len(result.Images) != maxMCPResultImages {
		t.Fatalf("expected %d image blocks, got %d", maxMCPResultImages, len(result.Images))
	}
	want := "(dropped 2 image(s): per-call MCP image cap)"
	if !strings.Contains(result.Content, want) {
		t.Errorf("expected drop notice %q in text, got %q", want, result.Content)
	}
}

// TestConvertMCPResult_ImageSizeCapBoundary pins the size cap through the
// capped seam: a combined normalized payload exactly equal to the cap is
// accepted (the check is strictly greater-than), one byte over sheds the
// second block with the cap notice. Small real payloads through
// convertMCPResultCapped pin the same arithmetic the 4 MiB default enforces,
// without megabyte-scale fixtures.
func TestConvertMCPResult_ImageSizeCapBoundary(t *testing.T) {
	newResult := func() *mcp.CallToolResult {
		img := mustTestImageB64(t, 8, 6)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				mcp.NewImageContent(img, "image/png"),
				mcp.NewImageContent(img, "image/png"),
			},
		}
	}
	// Probe the normalized payload size once.
	probe := convertMCPResultCapped(&mcp.CallToolResult{
		Content: []mcp.Content{mcp.NewImageContent(mustTestImageB64(t, 8, 6), "image/png")},
	}, maxMCPResultImages, maxMCPResultImageBytes)
	if len(probe.Images) != 1 {
		t.Fatalf("probe block missing: %+v", probe)
	}
	L := len(probe.Images[0].ImageB64)

	atCap := convertMCPResultCapped(newResult(), maxMCPResultImages, 2*L)
	if len(atCap.Images) != 2 || strings.Contains(atCap.Content, "dropped") {
		t.Fatalf("exactly-at-cap payloads must both survive, got %+v (content %q)", atCap.Images, atCap.Content)
	}

	overCap := convertMCPResultCapped(newResult(), maxMCPResultImages, 2*L-1)
	if len(overCap.Images) != 1 {
		t.Fatalf("one byte over the cap must shed the second block, got %+v", overCap.Images)
	}
	if !strings.Contains(overCap.Content, "(dropped 1 image(s): per-call MCP image cap)") {
		t.Errorf("expected the cap drop notice in text, got %q", overCap.Content)
	}
}

// TestConvertMCPResult_ErrorResultKeepsImages pins that IsError is a
// passthrough flag: an image delivered alongside an error result is still
// mapped (the mapping is orthogonal to the error classification).
func TestConvertMCPResult_ErrorResultKeepsImages(t *testing.T) {
	result := convertMCPResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			mcp.NewTextContent("partial failure"),
			mcp.NewImageContent(mustTestImageB64(t, 5, 5), "image/png"),
		},
		IsError: true,
	})
	if !result.IsError {
		t.Error("expected IsError passthrough")
	}
	if len(result.Images) != 1 {
		t.Fatalf("expected the image block, got %+v", result.Images)
	}
	if w, h := decodeNormalizedJPEG(t, result.Images[0].ImageB64); w != 5 || h != 5 {
		t.Errorf("normalized block = %dx%d, want the source 5x5", w, h)
	}
}

// TestTool_Execute_ImageResultThroughWire is the end-to-end leg: a real MCP
// server (SSE) returns a tool result carrying an image, the wire decodes it
// into typed ImageContent, and Tool.Execute maps it into the image channel —
// normalized to the uniform JPEG wire form.
func TestTool_Execute_ImageResultThroughWire(t *testing.T) {
	img := mustTestImageB64(t, 8, 6)
	mcpServer := mcpserver.NewMCPServer("img-srv", "1.0.0")
	mcpServer.AddTool(mcp.NewTool("screenshot", mcp.WithDescription("returns a screenshot")),
		func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultImage("screenshot captured", img, "image/png"), nil
		})
	srv := httptest.NewServer(mcpserver.NewSSEServer(mcpServer))
	t.Cleanup(srv.Close)

	s := newServer("img-wire")
	cfg := ServerConfig{
		Transport:   "http",
		URL:         srv.URL + "/sse",
		Timeout:     10 * time.Second,
		CallTimeout: 5 * time.Second,
	}
	if err := s.Connect(context.Background(), cfg); err != nil {
		t.Fatalf("Connect to SSE test server: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	tool := NewTool(s, ToolInfo{
		Name:        "screenshot",
		Description: "returns a screenshot",
		InputSchema: []byte(`{"type":"object"}`),
	})

	result, err := tool.Execute(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.IsError {
		t.Fatalf("expected a successful result, got error content: %s", result.Content)
	}
	if !strings.Contains(result.Content, "screenshot captured") {
		t.Errorf("expected the text part on the text channel, got %q", result.Content)
	}
	if strings.Contains(result.Content, img) {
		t.Errorf("base64 payload must not leak into the text channel, got %q", result.Content)
	}
	if len(result.Images) != 1 {
		t.Fatalf("expected 1 image block from the wire, got %d", len(result.Images))
	}
	if w, h := decodeNormalizedJPEG(t, result.Images[0].ImageB64); w != 8 || h != 6 {
		t.Errorf("normalized wire block = %dx%d, want the source 8x6", w, h)
	}
	if result.Images[0].MediaType != "image/jpeg" || result.Images[0].Type != "image" {
		t.Errorf("unexpected image block: %+v", result.Images[0])
	}
}

// TestConvertMCPResult_GuaranteedShedBlocksSkipDecode pins the bounded-work
// contract: an image element that cannot survive the per-call caps (past the
// count cap) is shed at the cheap type check WITHOUT its decode/normalize
// pipeline running — so a garbage payload that would otherwise surface a
// per-block "(image content dropped: not a decodable …)" notice leaves only
// the aggregate cap notice, and the shed counting is unchanged.
func TestConvertMCPResult_GuaranteedShedBlocksSkipDecode(t *testing.T) {
	img := mustTestImageB64(t, 4, 4)
	content := make([]mcp.Content, 0, maxMCPResultImages+1)
	for i := 0; i < maxMCPResultImages; i++ {
		content = append(content, mcp.NewImageContent(img, "image/png"))
	}
	// A (maxImages+1)-th element carrying undecodable bytes: if the decode
	// pipeline ran for it, a per-block decode notice would leak into the
	// text channel; shedding it early must not.
	content = append(content, mcp.NewImageContent(base64.StdEncoding.EncodeToString([]byte("garbage bytes, not an image")), "image/png"))
	result := convertMCPResult(&mcp.CallToolResult{Content: content})

	if len(result.Images) != maxMCPResultImages {
		t.Fatalf("expected %d blocks, got %d", maxMCPResultImages, len(result.Images))
	}
	want := "(dropped 1 image(s): per-call MCP image cap)"
	if !strings.Contains(result.Content, want) {
		t.Errorf("expected %q in text, got %q", want, result.Content)
	}
	if strings.Contains(result.Content, "not a decodable") {
		t.Errorf("a guaranteed-shed block must skip its decode pipeline (no per-block notice), got %q", result.Content)
	}
}
