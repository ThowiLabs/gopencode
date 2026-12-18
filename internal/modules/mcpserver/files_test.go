package mcpserver

// Tests for share_file and GET /files/{id}: the link serves the
// exact snapshot bytes with the declared headers, bad/expired/
// exhausted tokens are the same bare 404, uses decrement, an
// image returns block + URL + summary, a non-image URL +
// summary, and another client's session is unknown. The host is
// the fake (ownership + snapshot read); path confinement, deny
// rules and the full-access policy are tested against the real
// host in the TUI package.

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testPNG renders a w×h PNG in memory (never a file in the
// repo).
func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 251), G: uint8(y % 241), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func getFile(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func TestShareFileImageTripleAndDownload(t *testing.T) {
	_, host, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	dir := t.TempDir()
	host.shareDir = dir
	pngBytes := testPNG(t, 64, 48)
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")

	result := a.tool("share_file", map[string]any{"path": "shot.png"})
	structured := toolJSON(t, result)
	url, _ := structured["url"].(string)
	if !strings.Contains(url, "/files/") || !strings.Contains(url, "?token=") {
		t.Fatalf("url = %q, want /files/{id}?token=…", url)
	}
	if strings.Contains(url, token) {
		t.Fatal("file URL carries the server token")
	}
	if structured["name"] != "shot.png" || structured["mime"] != "image/png" ||
		structured["size"] != float64(len(pngBytes)) ||
		structured["width"] != float64(64) || structured["height"] != float64(48) ||
		structured["expires_in_seconds"] != float64(900) || structured["max_uses"] != float64(5) {
		t.Fatalf("structured = %v", structured)
	}
	// Triple return: image block that decodes + text summary
	// naming dimensions, mime, size and the URL.
	content := result["content"].([]any)
	var block, summary map[string]any
	for _, raw := range content {
		part := raw.(map[string]any)
		switch part["type"] {
		case "image":
			block = part
		case "text":
			summary = part
		}
	}
	if block == nil || summary == nil {
		t.Fatalf("content = %v, want image block + text summary", content)
	}
	if block["mimeType"] != "image/png" {
		t.Fatalf("block mimeType = %v", block["mimeType"])
	}
	decoded, err := base64.StdEncoding.DecodeString(block["data"].(string))
	if err != nil {
		t.Fatalf("block data is not base64: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(decoded))
	if err != nil || format != "png" || cfg.Width != 64 || cfg.Height != 48 {
		t.Fatalf("block decodes to %s %dx%d (%v), want png 64x48", format, cfg.Width, cfg.Height, err)
	}
	for _, want := range []string{"shot.png", "64x48", "image/png", url} {
		if !strings.Contains(summary["text"].(string), want) {
			t.Fatalf("summary %q lacks %q", summary["text"], want)
		}
	}

	// The file changes after sharing: the URL still serves
	// the exact snapshot bytes, inline, nosniff, no-store.
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, data := getFile(t, url)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(data, pngBytes) {
		t.Fatalf("GET = %d %d bytes, want 200 with the snapshot", resp.StatusCode, len(data))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline;") ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), "shot.png") {
		t.Fatalf("headers = %v", resp.Header)
	}
	// Uses decrement: 5 total, one spent above.
	for i := 0; i < 4; i++ {
		resp, _ = getFile(t, url)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %d = %d, want 200", i+2, resp.StatusCode)
		}
	}
	resp, data = getFile(t, url)
	if resp.StatusCode != http.StatusNotFound || len(data) != 0 {
		t.Fatalf("exhausted GET = %d %q, want bare 404", resp.StatusCode, data)
	}
}

func TestShareFileNonImageAndBadTokens(t *testing.T) {
	_, host, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	dir := t.TempDir()
	host.shareDir = dir
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello share\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")
	b := &rpcClient{t: t, base: info.URL, token: token}
	b.initialize("Claude", "2025-06-18")

	result := a.tool("share_file", map[string]any{"path": "notes.txt", "max_uses": 2, "expires_seconds": 60})
	structured := toolJSON(t, result)
	url := structured["url"].(string)
	if structured["mime"] != "text/plain" || structured["max_uses"] != float64(2) ||
		structured["expires_in_seconds"] != float64(60) {
		t.Fatalf("structured = %v", structured)
	}
	for _, raw := range result["content"].([]any) {
		if raw.(map[string]any)["type"] == "image" {
			t.Fatalf("non-image share returned an image block: %v", result["content"])
		}
	}
	resp, data := getFile(t, url)
	if resp.StatusCode != http.StatusOK || string(data) != "hello share\n" {
		t.Fatalf("GET = %d %q", resp.StatusCode, data)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("Content-Disposition = %q, want attachment", resp.Header.Get("Content-Disposition"))
	}

	// Bad token, unknown id, missing token, server token as
	// file token: all the same bare 404, and none spends a use.
	bad := []string{
		strings.Split(url, "?")[0] + "?token=deadbeef",
		strings.Split(url, "/files/")[0] + "/files/" + strings.Repeat("0", 64) + "?token=" + strings.Split(url, "?token=")[1],
		strings.Split(url, "?")[0],
		strings.Split(url, "?")[0] + "?token=" + token,
	}
	for _, badURL := range bad {
		resp, data := getFile(t, badURL)
		if resp.StatusCode != http.StatusNotFound || len(data) != 0 {
			t.Fatalf("GET %s = %d %q, want bare 404", badURL, resp.StatusCode, data)
		}
	}
	// The second (last) use still works after the bad attempts.
	resp, _ = getFile(t, url)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second GET = %d, want 200 (bad tokens spend nothing)", resp.StatusCode)
	}
	resp, _ = getFile(t, url)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("third GET = %d, want 404 exhausted", resp.StatusCode)
	}

	// Sensitive file refused; bounds enforced. No ownership
	// restriction: another client's session and the local
	// session accept the share; only an invented id is
	// unknown.
	if got := toolErrorText(t, a.tool("share_file", map[string]any{"path": ".env"})); !strings.Contains(got, "denied") {
		t.Fatalf(".env share = %q, want denial", got)
	}
	for _, args := range []map[string]any{
		{"path": "notes.txt", "expires_seconds": 3601},
		{"path": "notes.txt", "expires_seconds": 0},
		{"path": "notes.txt", "max_uses": 0},
		{"path": "notes.txt", "max_uses": 101},
		{"path": "notes.txt", "max_uses": 1.5},
		{"path": ""},
	} {
		if res := a.tool("share_file", args); res["isError"] != true {
			t.Fatalf("share %v = %v, want error", args, res)
		}
	}
	own := structured["session_id"].(string)
	for _, session := range []string{own, "ses_local"} {
		res := b.tool("share_file", map[string]any{"path": "notes.txt", "session_id": session})
		if res["isError"] == true {
			t.Fatalf("share on %q = %v, want it to land there", session, res)
		}
		if got := toolJSON(t, res)["session_id"]; got != session {
			t.Fatalf("share on %q session_id = %v", session, got)
		}
	}
	if got := toolErrorText(t, b.tool("share_file", map[string]any{"path": "notes.txt", "session_id": "ses_invented"})); got != "unknown session" {
		t.Fatalf("share on invented = %q, want unknown session", got)
	}
	// Own explicit session works.
	if res := a.tool("share_file", map[string]any{"path": "notes.txt", "session_id": own}); res["isError"] == true {
		t.Fatalf("share in own session = %v", res)
	}
}

func TestShareFileExpiryAndServerStopRevokes(t *testing.T) {
	mod, host, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	dir := t.TempDir()
	host.shareDir = dir
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")
	url := toolJSON(t, a.tool("share_file", map[string]any{"path": "a.txt"}))["url"].(string)

	// Expire it in the registry: bare 404, same as exhausted.
	mod.mu.Lock()
	srv := mod.server
	mod.mu.Unlock()
	srv.files.mu.Lock()
	for _, f := range srv.files.files {
		f.expires = time.Now().Add(-time.Minute)
	}
	srv.files.mu.Unlock()
	resp, data := getFile(t, url)
	if resp.StatusCode != http.StatusNotFound || len(data) != 0 {
		t.Fatalf("expired GET = %d %q, want bare 404", resp.StatusCode, data)
	}

	// A fresh link dies when the server stops, and stays dead
	// when it starts again on the same port (the registry
	// lives and dies with the run; a restart does not
	// resurrect links).
	url = toolJSON(t, a.tool("share_file", map[string]any{"path": "a.txt"}))["url"].(string)
	if resp, _ := getFile(t, url); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET before stop = %d", resp.StatusCode)
	}
	if err := mod.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	mod.mu.Lock()
	opts := mod.opts
	mod.mu.Unlock()
	// Restart on the same loopback port, so the old link can
	// be re-requested: it must 404 against the fresh registry.
	_, port, err := net.SplitHostPort(info.Address)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.ConfigDir, "settings.json"),
		[]byte(fmt.Sprintf(`{"mcpServer":{"port":%s,"idleSeconds":60,"tunnel":false}}`, port)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mod.RunCommand(t.Context(), host, opts, "start-mcp", nil); err != nil {
		t.Fatal(err)
	}
	if resp, _ := getFile(t, url); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET after restart = %d, want 404 (revoked, not suspended)", resp.StatusCode)
	}
}

func TestSharedFileMIMEVerifiedAgainstSniff(t *testing.T) {
	pngBytes := testPNG(t, 8, 8)
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"shot.png", pngBytes, "image/png"},
		{"shot.jpg", pngBytes, "image/png"},               // magic wins over extension
		{"fake.png", []byte("just text\n"), "text/plain"}, // claimed image, no magic
		{"notes.txt", []byte("hello\n"), "text/plain"},
		{"data.json", []byte(`{"a":1}`), "application/json"},
		{"page.html", []byte("<!DOCTYPE html><html></html>"), "text/html"},
		{"evil.txt", []byte("<!DOCTYPE html><html><script>1</script></html>"), "text/plain"},
		{"blob.bin", []byte{0, 1, 2, 3}, "application/octet-stream"},
		{"noext", []byte{0, 1, 2, 3}, "application/octet-stream"},
	}
	for _, tc := range cases {
		if got := sharedFileMIME(tc.name, tc.data); got != tc.want {
			t.Errorf("sharedFileMIME(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestImageDimensionsHeaders(t *testing.T) {
	if w, h := imageDimensions(testPNG(t, 17, 9), "image/png"); w != 17 || h != 9 {
		t.Fatalf("png dims = %dx%d, want 17x9", w, h)
	}
	// BMP header: width/height at 18/22, little-endian.
	bmp := make([]byte, 54)
	copy(bmp, "BM")
	bmp[18] = 40
	bmp[22] = 30
	if w, h := imageDimensions(bmp, "image/bmp"); w != 40 || h != 30 {
		t.Fatalf("bmp dims = %dx%d, want 40x30", w, h)
	}
	// WebP VP8X canvas 300x200 (stored minus one).
	webp := make([]byte, 30)
	copy(webp, "RIFF\x16\x00\x00\x00WEBPVP8X")
	webp[24] = 0x2b // 299 = 0x12b
	webp[25] = 0x01
	webp[27] = 0xc7 // 199
	if w, h := imageDimensions(webp, "image/webp"); w != 300 || h != 200 {
		t.Fatalf("webp dims = %dx%d, want 300x200", w, h)
	}
}
