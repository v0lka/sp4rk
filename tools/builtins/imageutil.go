package builtins

// imageutil.go — the image path shared by web_fetch (and reusable by future
// tools and host-side read wrappers, which consume the exported
// SniffImageFormat/NormalizeImage API): content-based format detection,
// bounded decoding, and normalization of fetched images into a compact RGB
// JPEG suitable for vision-capable LLM providers. Detection sniffs the
// payload's magic bytes; a Content-Type header is only ever a trigger hint,
// never the decode decision.

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers WEBP with image.Decode/DecodeConfig
	_ "image/gif"               // register gif decoder
	_ "image/png"               // register png decoder
)

// imageJPEGQuality is the re-encode quality of normalized images. 90 keeps
// photographic detail indistinguishable at vision-model input sizes while
// shrinking the payload far below the lossless original.
const imageJPEGQuality = 90

// ImageLimits bounds the image path: the payload size accepted for decoding,
// the source dimensions accepted for decoding (a decompression guard — header
// dimensions are checked via image.DecodeConfig before any pixel is decoded),
// and the normalized output long side. The zero value is never used: the
// constructor installs [DefaultImageLimits].
type ImageLimits struct {
	MaxBytes     int // cap on the payload NormalizeImage accepts for decoding, enforced by NormalizeImage itself (0 disables the check); web_fetch analog of maxWebFetchBodyBytes
	MaxDimension int // decode refused when the header's width or height exceeds this
	LongSide     int // normalized output long side; larger images are downscaled
}

// DefaultImageLimits mirrors the web_fetch body cap for the payload and uses
// a 1568px long side with an 8000px decode ceiling. The 8000px ceiling exists
// to bound decode memory (a hostile header can claim dimensions that would
// decompress to gigabytes), not to match any provider's limits.
func DefaultImageLimits() ImageLimits {
	return ImageLimits{
		MaxBytes:     maxWebFetchBodyBytes,
		MaxDimension: 8000,
		LongSide:     1568,
	}
}

// SniffImageFormat reports the image format implied by the payload's leading
// bytes: "jpeg", "png", "gif", or "webp"; "" when they match no supported
// format. This is the authoritative detection signal — headers can lie (and
// often omit image types entirely), while the payload's first bytes cannot
// (a JPEG always starts FF D8 FF, a PNG with its 8-byte signature, a GIF with
// GIF87a/GIF89a, a WEBP with the RIFF/WEBP container markers).
func SniffImageFormat(data []byte) string {
	switch {
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "jpeg"
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "png"
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		return "gif"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "webp"
	default:
		return ""
	}
}

// NormalizedImage carries the outcome of [NormalizeImage]: the normalized
// JPEG payload, the decoded source dimensions, and the normalized output
// dimensions.
type NormalizedImage struct {
	JPEG []byte
	SrcW int
	SrcH int
	OutW int
	OutH int
}

// NormalizeImage decodes a fetched image payload (PNG, JPEG, GIF first frame,
// or WEBP), composites it over an opaque white background (JPEG has no alpha
// channel — without this, transparent regions would come out black), downscales
// it when its long side exceeds limits.LongSide, and re-encodes it as a
// quality-[imageJPEGQuality] RGB JPEG. It returns the JPEG bytes together with
// the decoded source dimensions and the normalized output dimensions.
//
// The decode is bounded: header dimensions are validated via image.DecodeConfig
// (which reads only the leading bytes) before the full pixel decode, so a
// hostile payload advertising absurd dimensions is refused without ever being
// expanded. Every failure is a runtime (execution-class) condition: the bytes
// came from the network, not from the model's call.
func NormalizeImage(data []byte, limits ImageLimits) (*NormalizedImage, error) {
	// MaxBytes is enforced HERE, not only at the call sites: the field
	// documents a bound of the decode path, and an exported API that
	// silently ignored a limit its caller set would leave an untrusted-input
	// decode unbounded for the next consumer. Zero disables the check —
	// callers that bound the payload elsewhere (the MCP path caps the base64
	// input before decode) leave it unset; callers that pass a limit they
	// already enforced (web_fetch's body cap) get a redundant-but-consistent
	// second check.
	if limits.MaxBytes > 0 && len(data) > limits.MaxBytes {
		return nil, fmt.Errorf("image payload of %d bytes exceeds the %d byte limit", len(data), limits.MaxBytes)
	}
	cfg, _, cfgErr := image.DecodeConfig(bytes.NewReader(data))
	if cfgErr != nil {
		return nil, fmt.Errorf("not a decodable png/jpeg/gif/webp payload: %w", cfgErr)
	}
	if cfg.Width > limits.MaxDimension || cfg.Height > limits.MaxDimension {
		return nil, fmt.Errorf("image dimensions %dx%d exceed the %dpx decode limit", cfg.Width, cfg.Height, limits.MaxDimension)
	}

	src, _, decodeErr := image.Decode(bytes.NewReader(data))
	if decodeErr != nil {
		return nil, fmt.Errorf("image decode failed: %w", decodeErr)
	}
	bounds := src.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()

	scale := 1.0
	if long := max(srcW, srcH); long > limits.LongSide {
		scale = float64(limits.LongSide) / float64(long)
	}
	outW := max(1, int(float64(srcW)*scale+0.5))
	outH := max(1, int(float64(srcH)*scale+0.5))

	// White underlay first, then the (possibly scaled) source over it, so
	// every transparent pixel resolves to white in the alpha-less JPEG.
	canvas := image.NewRGBA(image.Rect(0, 0, outW, outH))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	if scale < 1 {
		xdraw.CatmullRom.Scale(canvas, canvas.Bounds(), src, bounds, xdraw.Over, nil)
	} else {
		draw.Draw(canvas, canvas.Bounds(), src, bounds.Min, draw.Over)
	}

	var buf bytes.Buffer
	if encodeErr := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: imageJPEGQuality}); encodeErr != nil {
		return nil, fmt.Errorf("JPEG encode failed: %w", encodeErr)
	}
	return &NormalizedImage{JPEG: buf.Bytes(), SrcW: srcW, SrcH: srcH, OutW: outW, OutH: outH}, nil
}
