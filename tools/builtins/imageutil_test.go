package builtins

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

// testImageRGBA builds a w×h NRGBA test image: the left half opaque red, the
// right half fully transparent (exercises white compositing in the JPEG
// output), with the bottom-right pixel opaque blue as a distinct sample point.
func testImageRGBA(w, h int) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			if x >= w/2 {
				m.Set(x, y, color.NRGBA{A: 0}) // fully transparent
			} else {
				m.Set(x, y, color.NRGBA{R: 255, A: 255})
			}
		}
	}
	m.Set(w-1, h-1, color.NRGBA{B: 255, A: 255})
	return m
}

func encodeTestPNG(t *testing.T, m image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, m); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func encodeTestGIF(t *testing.T, m image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.Encode(&buf, m, nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}
	return buf.Bytes()
}

func encodeTestJPEG(t *testing.T, m image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, m, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

// testWebPB64 is a 58-byte 8×6 lossless (VP8L) WEBP image produced by a real
// encoder (cwebp -lossless) and pinned here as bytes, since the Go side only
// ever DECODES webp (x/image/webp has no encoder to build fixtures with).
const testWebPB64 = "UklGRjIAAABXRUJQVlA4TCUAAAAvB0ABAB8gEEjeHzoNAUGR/6MN4PwHPklAIJBA5bQ/xQwR/Y8cAA=="

func decodeTestWebP(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(testWebPB64)
	if err != nil {
		t.Fatalf("decoding testWebPB64 fixture: %v", err)
	}
	return data
}

func TestSniffImageFormat(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}, "jpeg"},
		{"png", append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, 0x00, 0x00), "png"},
		{"gif87a", []byte("GIF87a\x01\x00\x01\x00"), "gif"},
		{"gif89a", []byte("GIF89a\x01\x00\x01\x00"), "gif"},
		{"webp", []byte("RIFFxxxxWEBPVP8 "), "webp"},
		{"empty", nil, ""},
		{"short-jpeg", []byte{0xFF, 0xD8}, ""},
		{"html", []byte("<!DOCTYPE html>"), ""},
		{"riff-not-webp", []byte("RIFFxxxxWAVEfmt "), ""},
		{"webp-wrong-offset", []byte("WEBPRIFFxxxxVP8 "), ""},
		{"truncated-png", []byte("\x89PNG"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SniffImageFormat(tc.data); got != tc.want {
				t.Errorf("SniffImageFormat(%q) = %q, want %q", tc.data[:min(len(tc.data), 12)], got, tc.want)
			}
		})
	}
}

func TestNormalizeImage_PNGAlphaCompositedWhite(t *testing.T) {
	data := encodeTestPNG(t, testImageRGBA(8, 6))
	norm, err := NormalizeImage(data, DefaultImageLimits())
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if norm.SrcW != 8 || norm.SrcH != 6 {
		t.Errorf("source dims = %dx%d, want 8x6", norm.SrcW, norm.SrcH)
	}
	if norm.OutW != 8 || norm.OutH != 6 {
		t.Errorf("output dims = %dx%d, want 8x6 (no upscale below the long side)", norm.OutW, norm.OutH)
	}

	decoded, format, err := image.Decode(bytes.NewReader(norm.JPEG))
	if err != nil {
		t.Fatalf("normalized output does not decode: %v", err)
	}
	if format != "jpeg" {
		t.Errorf("normalized format = %s, want jpeg", format)
	}
	b := decoded.Bounds()

	// The right half was fully transparent in the source; in the alpha-less
	// JPEG it must have become (near-)white, not black.
	r, g, bl, _ := decoded.At(b.Min.X+6, b.Min.Y+2).RGBA()
	if r < 200<<8 || g < 200<<8 || bl < 200<<8 {
		t.Errorf("transparent region composited to (%d,%d,%d)/256, want near-white", r>>8, g>>8, bl>>8)
	}
	// The opaque red left half survives (chroma subsampling tolerated).
	lr, _, _, _ := decoded.At(b.Min.X+1, b.Min.Y+1).RGBA()
	if lr < 200<<8 {
		t.Errorf("opaque red region decoded to red=%d/256, want ≥200", lr>>8)
	}
}

func TestNormalizeImage_DownscaleToLongSide(t *testing.T) {
	data := encodeTestPNG(t, testImageRGBA(3200, 2400))
	norm, err := NormalizeImage(data, DefaultImageLimits())
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if norm.SrcW != 3200 || norm.SrcH != 2400 {
		t.Errorf("source dims = %dx%d, want 3200x2400", norm.SrcW, norm.SrcH)
	}
	if norm.OutW != 1568 || norm.OutH != 1176 {
		t.Errorf("output dims = %dx%d, want 1568x1176 (long side capped)", norm.OutW, norm.OutH)
	}
}

func TestNormalizeImage_DimensionCapRefusesDecode(t *testing.T) {
	// A 64×64 PNG against a 32px decode ceiling: refused from the header
	// dimensions alone, before any pixel is decoded.
	data := encodeTestPNG(t, testImageRGBA(64, 64))
	lim := ImageLimits{MaxBytes: 1 << 20, MaxDimension: 32, LongSide: 16}
	norm, err := NormalizeImage(data, lim)
	if err == nil {
		t.Fatal("expected a dimension-cap error, got nil")
	}
	if norm != nil {
		t.Errorf("expected no output on a refused decode, got %dx%d", norm.OutW, norm.OutH)
	}
	if !strings.Contains(err.Error(), "64x64") || !strings.Contains(err.Error(), "exceed") || !strings.Contains(err.Error(), "32px") {
		t.Errorf("error text lacks the actionable cap detail: %v", err)
	}
}

func TestNormalizeImage_UndecodablePayload(t *testing.T) {
	data := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, make([]byte, 32)...)
	_, err := NormalizeImage(data, DefaultImageLimits())
	if err == nil {
		t.Fatal("expected a decode error for garbage payload, got nil")
	}
	if !strings.Contains(err.Error(), "not a decodable") {
		t.Errorf("error text lacks the actionable decode detail: %v", err)
	}
}

// TestNormalizeImage_MaxBytesEnforcedInternally pins that NormalizeImage
// itself honors limits.MaxBytes: the field documents a bound of the decode
// path, so a caller that sets it must get a refusal even without a
// pre-check, and a caller that leaves it unset (0) must not have the check
// fire — the MCP path relies on that to bound the payload in its own units.
func TestNormalizeImage_MaxBytesEnforcedInternally(t *testing.T) {
	small := encodeTestPNG(t, testImageRGBA(4, 4))

	_, err := NormalizeImage(small, ImageLimits{MaxBytes: 8, MaxDimension: 8000, LongSide: 16})
	if err == nil {
		t.Fatal("payload over MaxBytes must be refused by NormalizeImage itself, got nil")
	}
	if !strings.Contains(err.Error(), "exceeds the 8 byte limit") {
		t.Errorf("error text lacks the size-cap detail: %v", err)
	}

	norm, err := NormalizeImage(small, ImageLimits{MaxDimension: 8000, LongSide: 16})
	if err != nil {
		t.Fatalf("unset MaxBytes (0) must disable the check, got %v", err)
	}
	if norm.OutW != 4 || norm.OutH != 4 {
		t.Errorf("decoded dimensions = %dx%d, want 4x4", norm.OutW, norm.OutH)
	}
}

func TestNormalizeImage_GIF(t *testing.T) {
	data := encodeTestGIF(t, testImageRGBA(60, 20))
	if got := SniffImageFormat(data); got != "gif" {
		t.Fatalf("SniffImageFormat(gif fixture) = %q, want gif", got)
	}
	norm, err := NormalizeImage(data, DefaultImageLimits())
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if norm.SrcW != 60 || norm.SrcH != 20 || norm.OutW != 60 || norm.OutH != 20 {
		t.Errorf("dims = src %dx%d out %dx%d, want 60x20 both", norm.SrcW, norm.SrcH, norm.OutW, norm.OutH)
	}
	if _, format, err := image.Decode(bytes.NewReader(norm.JPEG)); err != nil || format != "jpeg" {
		t.Errorf("normalized GIF output: format=%s err=%v, want jpeg/nil", format, err)
	}
}

func TestNormalizeImage_JPEGPassthrough(t *testing.T) {
	// JPEG sources re-encode rather than decode+noop; dims and format still normalize.
	data := encodeTestJPEG(t, testImageRGBA(50, 40))
	if got := SniffImageFormat(data); got != "jpeg" {
		t.Fatalf("SniffImageFormat(jpeg fixture) = %q, want jpeg", got)
	}
	norm, err := NormalizeImage(data, DefaultImageLimits())
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if norm.SrcW != 50 || norm.SrcH != 40 || norm.OutW != 50 || norm.OutH != 40 {
		t.Errorf("dims = src %dx%d out %dx%d, want 50x40 both", norm.SrcW, norm.SrcH, norm.OutW, norm.OutH)
	}
	if _, format, err := image.Decode(bytes.NewReader(norm.JPEG)); err != nil || format != "jpeg" {
		t.Errorf("normalized JPEG output: format=%s err=%v, want jpeg/nil", format, err)
	}
}

func TestNormalizeImage_WebP(t *testing.T) {
	data := decodeTestWebP(t)
	if got := SniffImageFormat(data); got != "webp" {
		t.Fatalf("SniffImageFormat(webp fixture) = %q, want webp", got)
	}
	norm, err := NormalizeImage(data, DefaultImageLimits())
	if err != nil {
		t.Fatalf("NormalizeImage: %v", err)
	}
	if norm.SrcW != 8 || norm.SrcH != 6 || norm.OutW != 8 || norm.OutH != 6 {
		t.Errorf("dims = src %dx%d out %dx%d, want 8x6 both", norm.SrcW, norm.SrcH, norm.OutW, norm.OutH)
	}
	if _, format, err := image.Decode(bytes.NewReader(norm.JPEG)); err != nil || format != "jpeg" {
		t.Errorf("normalized WEBP output: format=%s err=%v, want jpeg/nil", format, err)
	}
}

func TestDefaultImageLimits(t *testing.T) {
	lim := DefaultImageLimits()
	if lim.MaxBytes != maxWebFetchBodyBytes {
		t.Errorf("MaxBytes = %d, want the web_fetch body cap %d", lim.MaxBytes, maxWebFetchBodyBytes)
	}
	if lim.LongSide != 1568 {
		t.Errorf("LongSide = %d, want 1568", lim.LongSide)
	}
	if lim.MaxDimension <= lim.LongSide {
		t.Errorf("MaxDimension = %d, want a decode ceiling strictly above the long side %d", lim.MaxDimension, lim.LongSide)
	}
}
