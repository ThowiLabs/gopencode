package image

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makePNG paints a w×h gradient PNG (opaque unless alpha is
// given): gradients defeat PNG's filters enough that a big image
// is really big, so the resize paths are exercised for real.
func makePNG(t *testing.T, w, h int, alpha uint8) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: uint8((x + y) % 256), A: alpha})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeSize(t *testing.T, data []byte, mime string) (int, int) {
	t.Helper()
	img, err := decode(data, mime)
	if err != nil {
		t.Fatalf("decode normalized %s: %v", mime, err)
	}
	b := img.Bounds()
	return b.Dx(), b.Dy()
}

func TestNormalizeSmallPNGUnchanged(t *testing.T) {
	raw := makePNG(t, 100, 80, 255)
	out, mime, w, h, err := Normalize(raw, "image/png", DefaultLimits(), "small.png")
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/png" || !bytes.Equal(out, raw) || w != 100 || h != 80 {
		t.Errorf("small PNG must go through unchanged, got mime=%s %dx%d equal=%v", mime, w, h, bytes.Equal(out, raw))
	}
}

func TestNormalizeSmallJPEGUnchanged(t *testing.T) {
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	out, mime, w, h, err := Normalize(buf.Bytes(), "image/jpeg", DefaultLimits(), "small.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/jpeg" || !bytes.Equal(out, buf.Bytes()) || w != 640 || h != 480 {
		t.Errorf("small JPEG must go through unchanged, got mime=%s %dx%d", mime, w, h)
	}
}

// A large opaque PNG that fits the pixel limit but is far over
// the 384 KiB passthrough: opencode re-encodes it as JPEG q80
// when that is smaller.
func TestNormalizeLargePNGBecomesJPEG(t *testing.T) {
	raw := makePNG(t, 1200, 900, 255)
	if base64Length(len(raw)) <= pngPassthroughMaxBase64Bytes {
		t.Skip("test PNG is already under the passthrough threshold")
	}
	out, mime, w, h, err := Normalize(raw, "image/png", DefaultLimits(), "big.png")
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("large opaque PNG must become JPEG, got %s", mime)
	}
	if w != 1200 || h != 900 {
		t.Errorf("no resize expected, got %dx%d", w, h)
	}
	if base64Length(len(out)) >= base64Length(len(raw)) {
		t.Errorf("JPEG must be smaller than the PNG (%d vs %d base64 bytes)", base64Length(len(out)), base64Length(len(raw)))
	}
}

// A large transparent PNG stays a PNG: JPEG has no alpha.
func TestNormalizeTransparentPNGStaysPNG(t *testing.T) {
	raw := makePNG(t, 1200, 900, 128)
	out, mime, _, _, err := Normalize(raw, "image/png", DefaultLimits(), "trans.png")
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/png" || !bytes.Equal(out, raw) {
		t.Errorf("transparent PNG must stay an unchanged PNG, got mime=%s equal=%v", mime, bytes.Equal(out, raw))
	}
}

// An oversized image (4000×3000) is resized to fit 2000×2000,
// keeping its aspect ratio — opencode's first shrink step.
func TestNormalizeOversizedResizedToFit(t *testing.T) {
	raw := makePNG(t, 4000, 3000, 255)
	out, mime, w, h, err := Normalize(raw, "image/png", DefaultLimits(), "huge.png")
	if err != nil {
		t.Fatal(err)
	}
	if w != 2000 || h != 1500 {
		t.Errorf("4000x3000 must scale to 2000x1500, got %dx%d", w, h)
	}
	if base64Length(len(out)) > DefaultLimits().MaxBase64Bytes {
		t.Errorf("resized image still over the base64 cap: %d bytes", base64Length(len(out)))
	}
	if mime != "image/jpeg" && mime != "image/png" {
		t.Errorf("unexpected mime %s", mime)
	}
	if gw, gh := decodeSize(t, out, mime); gw != w || gh != h {
		t.Errorf("decoded size %dx%d does not match reported %dx%d", gw, gh, w, h)
	}
}

// An image that cannot be made to fit even at the smallest sizes
// (a 1×1 encoding is ~100 base64 bytes, so force it with a 10
// byte budget) is a SizeError naming the image and the limits.
func TestNormalizeTooBigIsSizeError(t *testing.T) {
	raw := makePNG(t, 3000, 3000, 255)
	lim := DefaultLimits()
	lim.MaxBase64Bytes = 10 // not even a 1x1 encoding fits in 10 bytes
	_, _, _, _, err := Normalize(raw, "image/png", lim, "huge.png")
	se, ok := err.(*SizeError)
	if !ok {
		t.Fatalf("want *SizeError, got %T (%v)", err, err)
	}
	if se.Width != 3000 || se.Height != 3000 || se.MaxBytes != 10 {
		t.Errorf("SizeError = %+v, want 3000x3000 cap 10", se)
	}
	if !strings.Contains(se.Error(), "huge.png") || !strings.Contains(se.Error(), "2000x2000") {
		t.Errorf("SizeError message %q must name the image and the limits", se.Error())
	}
}

// Garbage bytes with a PNG mime are a DecodeError, not a panic.
func TestNormalizeCorruptIsDecodeError(t *testing.T) {
	_, _, _, _, err := Normalize([]byte("not an image at all"), "image/png", DefaultLimits(), "bad.png")
	if _, ok := err.(*DecodeError); !ok {
		t.Fatalf("want *DecodeError, got %T (%v)", err, err)
	}
}

// WebP has no stdlib decoder: it goes through unchanged when it
// fits (opencode's resizer-unavailable path), and is a SizeError
// when it does not.
func TestNormalizeWebPPassthrough(t *testing.T) {
	// Minimal valid-looking WebP header (RIFF....WEBP); the bytes
	// are never decoded, only measured.
	raw := append([]byte("RIFF\x00\x00\x00\x00WEBP"), bytes.Repeat([]byte{0xAB}, 1000)...)
	out, mime, w, h, err := Normalize(raw, "image/webp", DefaultLimits(), "a.webp")
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/webp" || !bytes.Equal(out, raw) || w != 0 || h != 0 {
		t.Errorf("fitting WebP must pass through unchanged, got mime=%s %dx%d", mime, w, h)
	}
	lim := DefaultLimits()
	lim.MaxBase64Bytes = 100
	if _, _, _, _, err := Normalize(raw, "image/webp", lim, "a.webp"); err == nil {
		t.Error("oversized WebP must be a SizeError")
	}
}

// Non-image mimes (HEIC/AVIF) go through unchanged when they fit.
func TestNormalizeHEICPassthrough(t *testing.T) {
	raw := bytes.Repeat([]byte{0x11}, 4096)
	out, mime, _, _, err := Normalize(raw, "image/heic", DefaultLimits(), "a.heic")
	if err != nil {
		t.Fatal(err)
	}
	if mime != "image/heic" || !bytes.Equal(out, raw) {
		t.Error("HEIC must pass through unchanged")
	}
}

func TestLoadFileCapsAt20MiB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.png")
	// A sparse file over the cap: the size check fires before
	// any decode, so the bytes need not be a valid image.
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0x89}, MaxAttachmentBytes); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := LoadFile(path); err == nil || !strings.Contains(err.Error(), "20") && !strings.Contains(err.Error(), "20971520") {
		t.Errorf("over-cap file must be rejected with the byte limit, got %v", err)
	}
}

func TestLoadFileRejectsNonImage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(path, []byte("hello, world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err == nil || !strings.Contains(err.Error(), "not an image") {
		t.Errorf("text file must be rejected as not an image, got %v", err)
	}
}

func TestLoadFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shot.png")
	raw := makePNG(t, 320, 240, 255)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	img, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if img.MIME != "image/png" || img.Width != 320 || img.Height != 240 || img.Name != "shot.png" || img.Path != path {
		t.Errorf("LoadFile = %+v", img)
	}
	decoded, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil || !bytes.Equal(decoded, raw) {
		t.Error("small PNG data must survive LoadFile byte-identical")
	}
	if !strings.HasPrefix(img.DataURL(), "data:image/png;base64,") {
		t.Errorf("DataURL = %.40q", img.DataURL())
	}
	if got := img.SizeLabel(1); !strings.Contains(got, "[Image 1] shot.png (320x240, image/png,") {
		t.Errorf("SizeLabel = %q", got)
	}
}

func TestDetectMIME(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"png", []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, "image/png"},
		{"jpeg", []byte{0xff, 0xd8, 0xff, 0xe0}, "image/jpeg"},
		{"gif", []byte("GIF89a"), "image/gif"},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBP"), "image/webp"},
		{"bmp", []byte("BMxxxx"), "image/bmp"},
		{"text", []byte("hello"), ""},
	}
	for _, c := range cases {
		if got := DetectMIME(c.data, "x"); got != c.want {
			t.Errorf("DetectMIME(%s) = %q, want %q", c.name, got, c.want)
		}
	}
	if got := DetectMIME([]byte("xxx"), "photo.JPG"); got != "image/jpeg" {
		t.Errorf("extension fallback: got %q", got)
	}
}
