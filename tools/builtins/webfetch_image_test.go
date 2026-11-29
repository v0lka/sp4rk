package builtins

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/sp4rk/tools"
)

// servePayload builds a test server that always responds 200 with the given
// body and Content-Type — the payload and header the image-mode routing
// decision is exercised against.
func servePayload(contentType string, body []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
}

// newTestWebFetchToolWithImageLimits is newTestWebFetchTool with the image
// limits overridden for cap testing (white-box: same package).
func newTestWebFetchToolWithImageLimits(limits WebFetchLimits, img ImageLimits) *WebFetchTool {
	tool := newTestWebFetchTool(limits)
	tool.imgLimits = img
	return tool
}

// decodeBlockJPEG decodes a result's single image block (base64 string) into
// a Go image and asserts the uniform normalized media type.
func decodeBlockJPEG(t *testing.T, b64 string) image.Image {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("block ImageB64 is not valid base64: %v", err)
	}
	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("image block does not decode: %v", err)
	}
	if format != "jpeg" {
		t.Fatalf("image block format = %s, want jpeg", format)
	}
	return img
}

func TestWebFetchTool_ImageURLReturnsImageBlock(t *testing.T) {
	data := encodeTestPNG(t, testImageRGBA(64, 48))
	server := servePayload("image/png", data)
	defer server.Close()

	tool := newTestWebFetchTool(WebFetchLimits{Timeout: 30 * time.Second})
	input, _ := json.Marshal(map[string]string{"url": server.URL})
	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}

	// Exactly one image per call: web_fetch fetches one URL.
	if len(result.Images) != 1 {
		t.Fatalf("len(Images) = %d, want 1", len(result.Images))
	}
	blk := result.Images[0]
	if blk.Type != "image" {
		t.Errorf("block Type = %q, want image", blk.Type)
	}
	if blk.MediaType != "image/jpeg" {
		t.Errorf("block MediaType = %q, want image/jpeg (uniform normalized type)", blk.MediaType)
	}
	img := decodeBlockJPEG(t, blk.ImageB64)
	if b := img.Bounds(); b.Dx() != 64 || b.Dy() != 48 {
		t.Errorf("normalized dims = %dx%d, want 64x48", b.Dx(), b.Dy())
	}

	// Short caption carries the source format, dims and the output media type.
	for _, want := range []string{"png", "64x48", "image/jpeg"} {
		if !strings.Contains(result.Content, want) {
			t.Errorf("caption %q lacks %q", result.Content, want)
		}
	}
}

func TestWebFetchTool_ImageMagicBytesWithoutImageContentType(t *testing.T) {
	// Detection must not trust the header: a lying (or clueless) server that
	// labels a PNG as application/octet-stream still routes to the image path.
	data := encodeTestPNG(t, testImageRGBA(32, 16))
	server := servePayload("application/octet-stream", data)
	defer server.Close()

	tool := newTestWebFetchTool(WebFetchLimits{Timeout: 30 * time.Second})
	input, _ := json.Marshal(map[string]string{"url": server.URL})
	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if len(result.Images) != 1 {
		t.Fatalf("len(Images) = %d, want 1 (magic bytes alone must trigger image mode)", len(result.Images))
	}
}

func TestWebFetchTool_ImageContentTypeWithNonImagePayload(t *testing.T) {
	// A declared image/* Content-Type with a non-image body: the payload is
	// not decodable, so a clean execution-class error results — never a
	// garbage markdown conversion of binary bytes.
	server := servePayload("image/png", []byte("<html><body>definitely not an image</body></html>"))
	defer server.Close()

	tool := newTestWebFetchTool(WebFetchLimits{Timeout: 30 * time.Second})
	input, _ := json.Marshal(map[string]string{"url": server.URL})
	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("expected IsError=true for a declared image that is not decodable, got: %s", result.Content)
	}
	if !strings.Contains(result.Content, "decodable") {
		t.Errorf("expected error to mention decodability, got: %s", result.Content)
	}
	if result.ErrorKind != tools.ToolErrorExecution {
		t.Errorf("ErrorKind = %q, want %q (execution-class: the remedy is a different URL, not reshaped args)", result.ErrorKind, tools.ToolErrorExecution)
	}
}

func TestWebFetchTool_HTMLWithImagesStaysMarkdown(t *testing.T) {
	// An HTML page that embeds images (an <img> tag, a data: URI) is NOT an
	// image URL: the body starts with markup, no image magic bytes, and the
	// Content-Type is text/html — the legacy markdown path must run untouched.
	html := `<html><head><title>Pic Page</title></head><body>
<p>Before</p>
<img src="/pic.png" alt="an embedded image">
<img src="data:image/png;base64,iVBORw0KGgo=">
<p>After</p>
</body></html>`
	server := servePayload("text/html; charset=utf-8", []byte(html))
	defer server.Close()

	tool := newTestWebFetchTool(WebFetchLimits{Timeout: 30 * time.Second})
	input, _ := json.Marshal(map[string]string{"url": server.URL})
	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if len(result.Images) != 0 {
		t.Errorf("len(Images) = %d, want 0 — embedded images in HTML must not trigger image mode", len(result.Images))
	}
	for _, want := range []string{"Before", "After"} {
		if !strings.Contains(result.Content, want) {
			t.Errorf("markdown output lacks %q: %s", want, result.Content)
		}
	}
}

func TestWebFetchTool_ImageByteCap(t *testing.T) {
	// A payload above the (injected, small) image byte cap is refused with an
	// actionable error — the analog of the webfetch body cap for the image path.
	data := encodeTestPNG(t, testImageRGBA(128, 128))
	if len(data) <= 64 {
		t.Fatalf("test fixture unexpectedly small: %d bytes", len(data))
	}
	server := servePayload("image/png", data)
	defer server.Close()

	tool := newTestWebFetchToolWithImageLimits(
		WebFetchLimits{Timeout: 30 * time.Second},
		ImageLimits{MaxBytes: 64, MaxDimension: 8000, LongSide: 1568},
	)
	input, _ := json.Marshal(map[string]string{"url": server.URL})
	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("expected IsError=true for over-cap image payload, got: %s", result.Content)
	}
	if !strings.Contains(result.Content, "exceeds the 64 byte limit") {
		t.Errorf("expected error to name the byte cap, got: %s", result.Content)
	}
	if result.ErrorKind != tools.ToolErrorExecution {
		t.Errorf("ErrorKind = %q, want %q (execution-class: the remedy is a different URL, not reshaped args)", result.ErrorKind, tools.ToolErrorExecution)
	}
}

func TestWebFetchTool_ImageDimensionCap(t *testing.T) {
	// Header dimensions above the decode ceiling are refused from
	// image.DecodeConfig before any pixel is decoded (decompression guard).
	data := encodeTestPNG(t, testImageRGBA(64, 64))
	server := servePayload("image/png", data)
	defer server.Close()

	tool := newTestWebFetchToolWithImageLimits(
		WebFetchLimits{Timeout: 30 * time.Second},
		ImageLimits{MaxBytes: 1 << 20, MaxDimension: 16, LongSide: 8},
	)
	input, _ := json.Marshal(map[string]string{"url": server.URL})
	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("expected IsError=true for over-cap dimensions, got: %s", result.Content)
	}
	if !strings.Contains(result.Content, "16px decode limit") || !strings.Contains(result.Content, "64x64") {
		t.Errorf("expected error to name dimensions and the cap, got: %s", result.Content)
	}
	if result.ErrorKind != tools.ToolErrorExecution {
		t.Errorf("ErrorKind = %q, want %q (execution-class: the remedy is a different URL, not reshaped args)", result.ErrorKind, tools.ToolErrorExecution)
	}
}

func TestWebFetchTool_CorruptImageDecodeError(t *testing.T) {
	// Valid image magic bytes, undecodable payload: clean execution-class
	// error with an actionable text, not a Go panic or a markdown fallback.
	body := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 32)...)
	server := servePayload("image/png", body)
	defer server.Close()

	tool := newTestWebFetchTool(WebFetchLimits{Timeout: 30 * time.Second})
	input, _ := json.Marshal(map[string]string{"url": server.URL})
	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("expected IsError=true for corrupt image payload, got: %s", result.Content)
	}
	if !strings.Contains(result.Content, "failed to process fetched image") {
		t.Errorf("expected actionable processing error, got: %s", result.Content)
	}
	if result.ErrorKind != tools.ToolErrorExecution {
		t.Errorf("ErrorKind = %q, want %q (execution-class: the remedy is a different URL, not reshaped args)", result.ErrorKind, tools.ToolErrorExecution)
	}
}

func TestWebFetchTool_ImageSourceFormatsNormalizeToJPEG(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        []byte
		wantDims    [2]int
	}{
		{"jpeg-with-params", "image/jpeg;charset=binary", encodeTestJPEG(t, testImageRGBA(50, 40)), [2]int{50, 40}},
		{"gif", "image/gif", encodeTestGIF(t, testImageRGBA(60, 20)), [2]int{60, 20}},
		{"webp", "image/webp", decodeTestWebP(t), [2]int{8, 6}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := servePayload(tc.contentType, tc.body)
			defer server.Close()

			tool := newTestWebFetchTool(WebFetchLimits{Timeout: 30 * time.Second})
			input, _ := json.Marshal(map[string]string{"url": server.URL})
			result, err := tool.Execute(context.Background(), input)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.IsError {
				t.Fatalf("unexpected error result: %s", result.Content)
			}
			if len(result.Images) != 1 {
				t.Fatalf("len(Images) = %d, want 1", len(result.Images))
			}
			img := decodeBlockJPEG(t, result.Images[0].ImageB64)
			if b := img.Bounds(); b.Dx() != tc.wantDims[0] || b.Dy() != tc.wantDims[1] {
				t.Errorf("normalized dims = %dx%d, want %dx%d", b.Dx(), b.Dy(), tc.wantDims[0], tc.wantDims[1])
			}
		})
	}
}

func TestWebFetchTool_ImageDownscaleThroughExecute(t *testing.T) {
	// An oversized (but below the decode ceiling) source is downscaled to the
	// long side through the full Execute path.
	data := encodeTestPNG(t, testImageRGBA(3200, 2400))
	server := servePayload("image/png", data)
	defer server.Close()

	tool := newTestWebFetchTool(WebFetchLimits{Timeout: 30 * time.Second})
	input, _ := json.Marshal(map[string]string{"url": server.URL})
	result, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if len(result.Images) != 1 {
		t.Fatalf("len(Images) = %d, want 1", len(result.Images))
	}
	img := decodeBlockJPEG(t, result.Images[0].ImageB64)
	if b := img.Bounds(); b.Dx() != 1568 || b.Dy() != 1176 {
		t.Errorf("normalized dims = %dx%d, want 1568x1176", b.Dx(), b.Dy())
	}
	if !strings.Contains(result.Content, "1568x1176") {
		t.Errorf("caption lacks normalized dims: %s", result.Content)
	}
}
