// Package image is gopencode's image-attachment handling: reading an
// image file, detecting its type, and normalizing it before it is
// sent to the model — a pure-Go port of opencode's pipeline, with
// the Go standard library only (image/jpeg, image/png, image/gif,
// hand-rolled bilinear resize), so the binary stays a single
// static .exe.
//
// Opencode's pipeline, read from source (github.com/sst/opencode,
// packages/core/src/session/prompt.ts materializeAttachment /
// normalizeImageAttachment, packages/core/src/image.ts and
// packages/core/src/image/photon-normalize.ts, cloned 2026-12-03):
//
//   - An attachment over 20 MiB is rejected outright
//     (MAX_ATTACHMENT_BYTES).
//   - The mime is sniffed from the bytes; PNG, JPEG, GIF, WebP and
//     BMP go through the normalizer, other image types (HEIC, AVIF,
//     …) go to the provider unchanged.
//   - Default limits (configurable in opencode via media.image):
//     autoResize on, max 2000×2000 px, max 5 MiB of base64.
//   - An image that already fits is sent unchanged, except a PNG
//     bigger than 384 KiB of base64 (or 256×256 px) is re-encoded
//     as JPEG quality 80 when that comes out smaller — unless it
//     has transparency, in which case it stays a PNG.
//   - An image that does not fit is scaled to 2000×2000, then
//     shrunk in ×0.75 steps (up to 32 sizes); at each size the
//     encoders are tried — PNG first when transparent or tiny
//     (≤256×256 px), otherwise JPEG at qualities 80, 70, 55, 40
//     then PNG — and the first candidate whose base64 fits in
//     5 MiB wins. Nothing fitting is an error: the prompt is
//     rejected with the image's size and the limits.
//   - When the resizer is unavailable (opencode on workerd),
//     the original bytes go through unchanged unless they exceed
//     the base64 limit.
//
// The two deliberate deviations, both forced by the standard
// library:
//
//   - Resampling is bilinear, not opencode's Lanczos3 (Photon
//     WASM): the stdlib has no Lanczos filter, and a hand-rolled
//     Lanczos3 kernel would be a large amount of code for no
//     visible difference at these sizes. Dimensions, mime
//     selection, quality ladder and size budget are identical.
//   - WebP and BMP cannot be decoded by the stdlib (no decoder),
//     so they take opencode's resizer-unavailable path: sent
//     unchanged when they fit, rejected when they exceed the
//     5 MiB base64 limit, instead of being resized. PNG, JPEG
//     and GIF (first frame only — animated GIFs lose the
//     animation, as they do through Photon) resize exactly like
//     opencode's.
package image

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// Limits mirrors opencode's media.image limits
// (packages/core/src/image.ts): autoResize on, max 2000×2000,
// max 5 MiB of base64. All three are configurable in opencode;
// gopencode keeps the defaults.
type Limits struct {
	AutoResize    bool
	MaxWidth      int
	MaxHeight     int
	MaxBase64Bytes int
}

// DefaultLimits is opencode's default image limits.
func DefaultLimits() Limits {
	return Limits{AutoResize: true, MaxWidth: 2000, MaxHeight: 2000, MaxBase64Bytes: 5 * 1024 * 1024}
}

// MaxAttachmentBytes is opencode's attachment cap
// (MAX_ATTACHMENT_BYTES in session/prompt.ts): any attachment
// over 20 MiB is rejected before normalization.
const MaxAttachmentBytes = 20 * 1024 * 1024

// pngPassthroughMaxBase64Bytes / smallPNGMaxPixels are opencode's
// small-PNG thresholds (photon-normalize.ts): a PNG under either
// is sent unchanged even when auto-resize is on.
const pngPassthroughMaxBase64Bytes = 384 * 1024
const smallPNGMaxPixels = 256 * 256

// jpegQualities is opencode's JPEG quality ladder
// (photon-normalize.ts JPEG_QUALITIES).
var jpegQualities = []int{80, 70, 55, 40}

// ResizableMIMEs are the image types opencode sends through the
// normalizer (RESIZABLE_IMAGE_MIMES in session/prompt.ts).
// WebP and BMP are in the set, but the stdlib cannot decode them,
// so Normalize sends them through unchanged when they fit (see
// the package doc).
func ResizableMIME(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp":
		return true
	}
	return false
}

// IsImageMIME reports whether mime is any image type opencode
// would attach as an image (image/*), resizable or not.
func IsImageMIME(mime string) bool {
	return strings.HasPrefix(mime, "image/")
}

// DetectMIME sniffs the image type from the bytes (magic numbers
// first), falling back to the file extension. "" when the bytes
// are not a recognizable image.
func DetectMIME(data []byte, name string) string {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return "image/jpeg"
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))) {
		return "image/gif"
	}
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return "image/webp"
	}
	if len(data) >= 2 && data[0] == 'B' && data[1] == 'M' {
		return "image/bmp"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	case ".heic", ".heif":
		return "image/heic"
	case ".avif":
		return "image/avif"
	}
	return ""
}

// SizeError is opencode's Image.SizeError: the image could not be
// made to fit the limits. Its message mirrors opencode's
// (packages/core/src/image.ts).
type SizeError struct {
	Resource string
	Width    int
	Height   int
	Bytes    int // base64 size
	MaxWidth int
	MaxHeight int
	MaxBytes int
}

func (e *SizeError) Error() string {
	if e.Width <= 0 || e.Height <= 0 {
		return fmt.Sprintf("Image %s has base64 size %d, exceeding configured limit %d bytes", e.Resource, e.Bytes, e.MaxBytes)
	}
	return fmt.Sprintf("Image %s is %dx%d with base64 size %d, exceeding configured limits %dx%d/%d bytes", e.Resource, e.Width, e.Height, e.Bytes, e.MaxWidth, e.MaxHeight, e.MaxBytes)
}

// DecodeError is opencode's Image.DecodeError: the bytes could
// not be decoded as an image.
type DecodeError struct{ Resource string }

func (e *DecodeError) Error() string {
	return fmt.Sprintf("Image could not be decoded: %s", e.Resource)
}

// base64Length is opencode's base64Length: four bytes per three
// input bytes, including padding.
func base64Length(n int) int {
	return (n + 2) / 3 * 4
}

// AttachedImage is one normalized image attachment, ready to send:
// the (possibly resized/re-encoded) bytes as base64, the mime
// they are in, and the dimensions. Path is the source path as
// given ("" for an inline image); Name is the display name.
type AttachedImage struct {
	Name   string
	Path   string
	MIME   string
	Data   string // base64 of the normalized bytes
	Width  int
	Height int
	Bytes  int // decoded byte length of the normalized data
}

// DataURL is the data URL the image travels as on the wire
// (opencode's Media.base64 → data:<mime>;base64,...,
// lowerMedia in packages/ai/src/protocols/openai-chat.ts).
func (a AttachedImage) DataURL() string {
	return "data:" + a.MIME + ";base64," + a.Data
}

// SizeLabel is the transcript line for the image:
// "[Image 1] shot.png (1200x800, image/png, 84 KB)".
func (a AttachedImage) SizeLabel(n int) string {
	return fmt.Sprintf("[Image %d] %s (%dx%d, %s, %s)", n, a.Name, a.Width, a.Height, a.MIME, humanBytes(a.Bytes))
}

func humanBytes(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%d KB", (n+512)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// LoadFile reads the image at path (relative paths are resolved
// by the caller), rejects anything over the 20 MiB attachment
// cap or not an image, and normalizes it with opencode's rules.
// The returned bytes are the normalized ones.
func LoadFile(path string) (AttachedImage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return AttachedImage{}, err
	}
	return LoadBytes(filepath.Base(path), path, data)
}

// LoadBytes normalizes in-memory bytes under the given name/path:
// the shared core of LoadFile (tests and the task tool feed it
// bytes they already hold).
func LoadBytes(name, path string, data []byte) (AttachedImage, error) {
	if len(data) > MaxAttachmentBytes {
		return AttachedImage{}, fmt.Errorf("Attachment exceeds the %d byte limit: %s", MaxAttachmentBytes, name)
	}
	mime := DetectMIME(data, name)
	if mime == "" || !IsImageMIME(mime) {
		return AttachedImage{}, fmt.Errorf("%s is not an image", name)
	}
	out, outMIME, w, h, err := Normalize(data, mime, DefaultLimits(), name)
	if err != nil {
		return AttachedImage{}, err
	}
	return AttachedImage{
		Name:   name,
		Path:   path,
		MIME:   outMIME,
		Data:   base64.StdEncoding.EncodeToString(out),
		Width:  w,
		Height: h,
		Bytes:  len(out),
	}, nil
}

// Normalize applies opencode's image rules (photon-normalize.ts
// normalize, with the stdlib in place of Photon) to data of the
// given mime, returning the bytes to send, their mime, and the
// dimensions. resource names the image in errors. The returned
// dimensions are 0 when the image was not decoded (a type the
// stdlib cannot decode, sent through unchanged).
func Normalize(data []byte, mime string, lim Limits, resource string) ([]byte, string, int, int, error) {
	if !ResizableMIME(mime) {
		// HEIC, AVIF and friends go to the provider unchanged
		// (session/prompt.ts), subject only to the base64 cap.
		if base64Length(len(data)) > lim.MaxBase64Bytes {
			return nil, "", 0, 0, &SizeError{Resource: resource, Bytes: base64Length(len(data)), MaxWidth: lim.MaxWidth, MaxHeight: lim.MaxHeight, MaxBytes: lim.MaxBase64Bytes}
		}
		return data, mime, 0, 0, nil
	}
	img, err := decode(data, mime)
	if err != nil {
		// WebP/BMP: no stdlib decoder. Take opencode's
		// resizer-unavailable path (image.ts fallbackError):
		// unchanged when it fits, a size error when it does not.
		if mime == "image/webp" || mime == "image/bmp" {
			if base64Length(len(data)) > lim.MaxBase64Bytes {
				return nil, "", 0, 0, &SizeError{Resource: resource, Bytes: base64Length(len(data)), MaxWidth: lim.MaxWidth, MaxHeight: lim.MaxHeight, MaxBytes: lim.MaxBase64Bytes}
			}
			return data, mime, 0, 0, nil
		}
		return nil, "", 0, 0, &DecodeError{Resource: resource}
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	encodedBytes := base64Length(len(data))
	sizeErr := func() error {
		return &SizeError{Resource: resource, Width: width, Height: height, Bytes: encodedBytes, MaxWidth: lim.MaxWidth, MaxHeight: lim.MaxHeight, MaxBytes: lim.MaxBase64Bytes}
	}
	fits := width <= lim.MaxWidth && height <= lim.MaxHeight && encodedBytes <= lim.MaxBase64Bytes
	smallPNG := encodedBytes <= pngPassthroughMaxBase64Bytes || width*height <= smallPNGMaxPixels
	if fits && (!lim.AutoResize || mime != "image/png" || smallPNG) {
		return data, mime, width, height, nil
	}
	if !lim.AutoResize {
		return nil, "", width, height, sizeErr()
	}
	transparent := mime != "image/jpeg" && hasTransparency(img, width, height)
	if fits {
		// Already fits: only change when JPEG makes it smaller.
		if transparent {
			return data, mime, width, height, nil
		}
		jpegBytes := encodeJPEG(img, jpegQualities[0])
		if base64Length(len(jpegBytes)) < encodedBytes {
			return jpegBytes, "image/jpeg", width, height, nil
		}
		return data, mime, width, height, nil
	}
	// Too big: scale to fit, then shrink in ×0.75 steps (up to
	// 32 sizes), trying PNG first when transparent or tiny,
	// otherwise JPEG 80/70/55/40 then PNG — the first candidate
	// whose base64 fits wins.
	scale := math.Min(1, math.Min(float64(lim.MaxWidth)/float64(width), float64(lim.MaxHeight)/float64(height)))
	type size struct{ w, h int }
	var sizes []size
	prev := size{w: maxInt(1, int(math.Round(float64(width)*scale))), h: maxInt(1, int(math.Round(float64(height)*scale)))}
	for len(sizes) < 32 {
		next := prev
		if len(sizes) > 0 {
			next = size{
				w: maxInt(1, int(float64(prev.w)*0.75)),
				h: maxInt(1, int(float64(prev.h)*0.75)),
			}
			if prev.w == 1 {
				next.w = 1
			}
			if prev.h == 1 {
				next.h = 1
			}
		}
		dup := false
		for _, s := range sizes {
			if s == next {
				dup = true
				break
			}
		}
		if dup {
			break
		}
		sizes = append(sizes, next)
		prev = next
	}
	for _, s := range sizes {
		var resized image.Image
		if s.w == width && s.h == height {
			resized = img
		} else {
			resized = resizeBilinear(img, s.w, s.h)
		}
		pngFirst := transparent || s.w*s.h <= smallPNGMaxPixels
		type encoder struct {
			mime string
			encode func() []byte
		}
		pngEnc := encoder{"image/png", func() []byte { return encodePNG(resized) }}
		var jpegEncs []encoder
		for _, q := range jpegQualities {
			q := q
			jpegEncs = append(jpegEncs, encoder{"image/jpeg", func() []byte { return encodeJPEG(resized, q) }})
		}
		var encoders []encoder
		if pngFirst {
			encoders = append([]encoder{pngEnc}, jpegEncs...)
		} else {
			encoders = append(jpegEncs, encoder{"image/png", func() []byte { return encodePNG(resized) }})
		}
		for _, enc := range encoders {
			candidate := enc.encode()
			if base64Length(len(candidate)) <= lim.MaxBase64Bytes {
				return candidate, enc.mime, s.w, s.h, nil
			}
		}
	}
	return nil, "", width, height, sizeErr()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// decode decodes PNG, JPEG and GIF (first frame) with the
// standard library. WebP and BMP have no stdlib decoder.
func decode(data []byte, mime string) (image.Image, error) {
	switch mime {
	case "image/png":
		return png.Decode(bytes.NewReader(data))
	case "image/jpeg":
		return jpeg.Decode(bytes.NewReader(data))
	case "image/gif":
		return gif.Decode(bytes.NewReader(data))
	default:
		return nil, fmt.Errorf("no stdlib decoder for %s", mime)
	}
}

// hasTransparency samples an evenly spaced grid of up to 64×64
// pixels (opencode's hasTransparency): transparent when more
// than 5% of the samples have alpha below 250.
func hasTransparency(img image.Image, width, height int) bool {
	columns := minInt(64, width)
	rows := minInt(64, height)
	if columns <= 0 || rows <= 0 {
		return false
	}
	transparent := 0
	for row := 0; row < rows; row++ {
		y := int((float64(row)+0.5) * float64(height) / float64(rows))
		for col := 0; col < columns; col++ {
			x := int((float64(col)+0.5) * float64(width) / float64(columns))
			_, _, _, a := img.At(img.Bounds().Min.X+x, img.Bounds().Min.Y+y).RGBA()
			if a>>8 < 250 {
				transparent++
			}
		}
	}
	return float64(transparent)/float64(columns*rows) > 0.05
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// resizeBilinear downscales (or upscales, though normalize only
// ever shrinks) with a hand-rolled bilinear filter: the stdlib
// has no resize, and opencode's Lanczos3 lives in Photon WASM.
// Sampling is done on premultiplied RGBA values, so transparent
// edges blend correctly.
func resizeBilinear(src image.Image, w, h int) *image.RGBA {
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	// Convert once to RGBA so sampling is premultiplied.
	srcRGBA := image.NewRGBA(image.Rect(0, 0, sw, sh))
	draw.Draw(srcRGBA, srcRGBA.Bounds(), src, sb.Min, draw.Src)
	for y := 0; y < h; y++ {
		// Pixel-center mapping, clamped to the source edge.
		sy := (float64(y)+0.5)*float64(sh)/float64(h) - 0.5
		y0 := int(math.Floor(sy))
		fy := sy - float64(y0)
		if y0 < 0 {
			y0, fy = 0, 0
		}
		if y0 >= sh-1 {
			y0, fy = sh-1, 0
		}
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		for x := 0; x < w; x++ {
			sx := (float64(x)+0.5)*float64(sw)/float64(w) - 0.5
			x0 := int(math.Floor(sx))
			fx := sx - float64(x0)
			if x0 < 0 {
				x0, fx = 0, 0
			}
			if x0 >= sw-1 {
				x0, fx = sw-1, 0
			}
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			c00 := srcRGBA.RGBAAt(x0, y0)
			c10 := srcRGBA.RGBAAt(x1, y0)
			c01 := srcRGBA.RGBAAt(x0, y1)
			c11 := srcRGBA.RGBAAt(x1, y1)
			bilerp := func(v00, v10, v01, v11 uint8) uint8 {
				top := float64(v00)*(1-fx) + float64(v10)*fx
				bottom := float64(v01)*(1-fx) + float64(v11)*fx
				return uint8(math.Round(top*(1-fy) + bottom*fy))
			}
			rgba.SetRGBA(x, y, color.RGBA{
				R: bilerp(c00.R, c10.R, c01.R, c11.R),
				G: bilerp(c00.G, c10.G, c01.G, c11.G),
				B: bilerp(c00.B, c10.B, c01.B, c11.B),
				A: bilerp(c00.A, c10.A, c01.A, c11.A),
			})
		}
	}
	return rgba
}

// encodeJPEG encodes img as JPEG at the given quality. A
// transparent source is composited over white first — JPEG has
// no alpha channel (opencode's Photon does the same flattening
// when it emits JPEG bytes).
func encodeJPEG(img image.Image, quality int) []byte {
	flat := img
	if hasTransparency(img, img.Bounds().Dx(), img.Bounds().Dy()) {
		b := img.Bounds()
		opaque := image.NewRGBA(b)
		draw.Draw(opaque, b, image.White, image.Point{}, draw.Src)
		draw.Draw(opaque, b, img, b.Min, draw.Over)
		flat = opaque
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, flat, &jpeg.Options{Quality: quality})
	return buf.Bytes()
}

// encodePNG encodes img as PNG at the default compression.
func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
