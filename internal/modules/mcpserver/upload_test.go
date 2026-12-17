package mcpserver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// startUploadTestModule starts the module with a real temp
// working directory, and points the fake host's uploadDir
// at the same directory: the fake resolves destinations
// under it, and the PUT handler re-validates the landing
// against the server's resolved cwd — both must agree, as
// they do in the real host.
func startUploadTestModule(t *testing.T, workDir string) (*Module, *fakeHost, module.ServerInfo, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	host := newFakeHost()
	host.uploadDir = workDir
	mod := &Module{}
	info, err := mod.Start(host, module.StartOptions{ConfigDir: dir, WorkingDir: workDir, AppVersion: "dev-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mod.Stop(context.Background()) })
	store, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return mod, host, info, store.Token()
}

// putUpload PUTs body to url and returns the status and
// body: the client's half of an upload.
func putUpload(t *testing.T, url string, body io.Reader) (int, []byte) {
	t.Helper()
	status, data, err := putUploadErr(t, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, data
}

// putUploadErr is putUpload without the fatal: a body that
// fails mid-stream makes Do itself return the read error.
func putUploadErr(t *testing.T, url string, body io.Reader) (int, []byte, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, url, body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

// requestUpload is the tool call: it returns the structured
// answer (url, local_url, path, expires_at, single_use…).
func requestUpload(t *testing.T, c *rpcClient, args map[string]any) map[string]any {
	t.Helper()
	return toolJSON(t, c.tool("request_upload", args))
}

func TestRequestUploadReturnsURLAndExpiry(t *testing.T) {
	workDir := t.TempDir()
	_, host, info, token := startUploadTestModule(t, workDir)
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")

	structured := requestUpload(t, a, map[string]any{"path": "uploads/foo.png"})
	url, _ := structured["url"].(string)
	base := strings.TrimSuffix(info.URL, "/mcp")
	if !strings.HasPrefix(url, base+"/files/upload/") || !strings.Contains(url, "?token=") {
		t.Fatalf("url = %q, want %s/files/upload/<id>?token=…", url, base)
	}
	if structured["local_url"] == "" || structured["method"] != "PUT" {
		t.Fatalf("structured = %v, want local_url and method PUT", structured)
	}
	if structured["single_use"] != true {
		t.Fatalf("single_use = %v, want true", structured["single_use"])
	}
	if structured["path"] != "uploads/foo.png" {
		t.Fatalf("path = %v, want uploads/foo.png", structured["path"])
	}
	if _, err := time.Parse(time.RFC3339, structured["expires_at"].(string)); err != nil {
		t.Fatalf("expires_at = %v: %v", structured["expires_at"], err)
	}
	if structured["expires_in_seconds"] != float64(900) {
		t.Fatalf("expires_in_seconds = %v, want 900", structured["expires_in_seconds"])
	}
	if len(host.uploadCalls) != 1 || host.uploadCalls[0].Path != "uploads/foo.png" {
		t.Fatalf("host upload calls = %v, want one request_upload for uploads/foo.png", host.uploadCalls)
	}

	// Bad arguments are honest errors, not URLs.
	if res := a.tool("request_upload", map[string]any{"path": ""}); res["isError"] != true {
		t.Fatalf("empty path = %v, want error", res)
	}
	if res := a.tool("request_upload", map[string]any{"path": "a.txt", "expires_seconds": 0}); res["isError"] != true {
		t.Fatalf("expires_seconds 0 = %v, want error", res)
	}
	if res := a.tool("request_upload", map[string]any{"path": "a.txt", "expires_seconds": 3601}); res["isError"] != true {
		t.Fatalf("expires_seconds 3601 = %v, want error", res)
	}
	if res := a.tool("request_upload", map[string]any{"path": "../escape.txt"}); res["isError"] != true {
		t.Fatalf("traversal = %v, want error", res)
	}
	if res := a.tool("request_upload", map[string]any{"path": ".env"}); res["isError"] != true {
		t.Fatalf(".env = %v, want error", res)
	}
	if res := a.tool("request_upload", map[string]any{"path": "key.pem"}); res["isError"] != true {
		t.Fatalf("key.pem = %v, want error", res)
	}
}

func TestRequestUploadStreamsMultiMBFile(t *testing.T) {
	workDir := t.TempDir()
	_, host, info, token := startUploadTestModule(t, workDir)
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")

	// 8 MiB of patterned bytes: big enough that buffering
	// the whole file in memory would be the wrong shape,
	// deterministic enough to compare byte for byte.
	const size = 8 << 20
	want := make([]byte, size)
	for i := range want {
		want[i] = byte((i / 997) % 251)
	}
	structured := requestUpload(t, a, map[string]any{"path": "deep/nested/shot.bin"})
	url := structured["url"].(string)

	status, data := putUpload(t, url, bytes.NewReader(want))
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %q, want 200", status, data)
	}
	got, err := os.ReadFile(filepath.Join(workDir, "deep", "nested", "shot.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("landed file = %d bytes, differs from the %d uploaded", len(got), size)
	}
	if !strings.Contains(string(data), `"size":8388608`) {
		t.Fatalf("PUT body = %q, want size 8388608", data)
	}
	// The landing left a green trace in the client's tab
	// (the fake host records every Activity event).
	found := false
	for _, ev := range host.activities() {
		if ev.Trace != "" && strings.Contains(ev.Trace, "uploaded shot.bin") && strings.Contains(ev.Trace, "8.0 MB") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no upload trace in host activities: %v", host.activities())
	}
	// No temp file lingers after a successful rename.
	entries, err := os.ReadDir(filepath.Join(workDir, "deep", "nested"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".gopencode-upload-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestRequestUploadSingleUseAnd404s(t *testing.T) {
	workDir := t.TempDir()
	_, _, info, token := startUploadTestModule(t, workDir)
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")

	url := requestUpload(t, a, map[string]any{"path": "once.txt"})["url"].(string)
	if status, _ := putUpload(t, url, strings.NewReader("first")); status != http.StatusOK {
		t.Fatalf("first PUT = %d, want 200", status)
	}
	// Second PUT on the same URL: consumed — the same bare
	// 404 as an unknown id or a bad token.
	if status, data := putUpload(t, url, strings.NewReader("second")); status != http.StatusNotFound || len(data) != 0 {
		t.Fatalf("second PUT = %d %q, want bare 404", status, data)
	}
	// GET on an upload URL: not a download.
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || len(body) != 0 {
		t.Fatalf("GET upload URL = %d %q, want bare 404", resp.StatusCode, body)
	}
	// Unknown id and bad token are indistinguishable.
	unknown := strings.TrimSuffix(info.URL, "/mcp") + "/files/upload/" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + "?token=deadbeef"
	if status, data := putUpload(t, unknown, strings.NewReader("x")); status != http.StatusNotFound || len(data) != 0 {
		t.Fatalf("unknown id PUT = %d %q, want bare 404", status, data)
	}
	badToken := strings.Replace(url, "token=", "token=0000", 1)
	if status, data := putUpload(t, badToken, strings.NewReader("x")); status != http.StatusNotFound || len(data) != 0 {
		t.Fatalf("bad token PUT = %d %q, want bare 404", status, data)
	}
	// Overwriting needs a fresh request: a new token for the
	// same path lands the new bytes.
	url2 := requestUpload(t, a, map[string]any{"path": "once.txt"})["url"].(string)
	if status, _ := putUpload(t, url2, strings.NewReader("second")); status != http.StatusOK {
		t.Fatalf("fresh-token PUT = %d, want 200", status)
	}
	got, err := os.ReadFile(filepath.Join(workDir, "once.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second" {
		t.Fatalf("once.txt = %q, want second", got)
	}
}

func TestRequestUploadExpiryAndRetryAfterFailure(t *testing.T) {
	workDir := t.TempDir()
	mod, _, info, token := startUploadTestModule(t, workDir)
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")

	// Expire it in the registry: bare 404.
	url := requestUpload(t, a, map[string]any{"path": "late.txt"})["url"].(string)
	mod.mu.Lock()
	srv := mod.server
	mod.mu.Unlock()
	srv.uploads.mu.Lock()
	for _, up := range srv.uploads.uploads {
		up.expires = time.Now().Add(-time.Minute)
	}
	srv.uploads.mu.Unlock()
	if status, data := putUpload(t, url, strings.NewReader("x")); status != http.StatusNotFound || len(data) != 0 {
		t.Fatalf("expired PUT = %d %q, want bare 404", status, data)
	}

	// A failed PUT does not consume the token: the client
	// may retry the same URL until it expires. The body
	// reader fails mid-stream, so the transport aborts the
	// request and Do itself returns the read error — the
	// retry below (same URL, 200) is the proof the token
	// survived.
	url = requestUpload(t, a, map[string]any{"path": "retry.txt"})["url"].(string)
	if _, _, err := putUploadErr(t, url, &errReader{errAfter: 5}); err == nil {
		t.Fatalf("failing PUT succeeded, want the transport to surface the read error")
	}
	if _, err := os.Stat(filepath.Join(workDir, "retry.txt")); !os.IsNotExist(err) {
		t.Fatalf("retry.txt exists after failed PUT: %v", err)
	}
	if status, _ := putUpload(t, url, strings.NewReader("retried")); status != http.StatusOK {
		t.Fatalf("retry PUT = %d, want 200", status)
	}
	got, err := os.ReadFile(filepath.Join(workDir, "retry.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "retried" {
		t.Fatalf("retry.txt = %q, want retried", got)
	}
}

// errReader streams errAfter bytes, then fails mid-body:
// the interrupted upload a client aborts or a network cut
// leaves behind.
type errReader struct {
	errAfter int
	n        int
}

func (r *errReader) Read(p []byte) (int, error) {
	if r.n >= r.errAfter {
		return 0, fmt.Errorf("connection reset")
	}
	n := min(len(p), r.errAfter-r.n)
	for i := range n {
		p[i] = 'x'
	}
	r.n += n
	return n, nil
}

func TestRequestUploadSymlinkOutsideRejected(t *testing.T) {
	workDir := t.TempDir()
	outside := t.TempDir()
	_, _, info, token := startUploadTestModule(t, workDir)
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")

	// A parent directory swapped to a symlink pointing
	// outside after the reservation must not redirect the
	// bytes out there.
	url := requestUpload(t, a, map[string]any{"path": "link/target.txt"})["url"].(string)
	if err := os.Mkdir(filepath.Join(workDir, "link"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(workDir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workDir, "link")); err != nil {
		t.Fatal(err)
	}
	if status, _ := putUpload(t, url, strings.NewReader("escape")); status != http.StatusInternalServerError {
		t.Fatalf("symlink-out PUT = %d, want 500", status)
	}
	if _, err := os.Stat(filepath.Join(outside, "target.txt")); !os.IsNotExist(err) {
		t.Fatalf("target.txt landed outside the working directory: %v", err)
	}
	// And nothing was created outside either.
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("files created outside the working directory: %v", entries)
	}
	// The token is not consumed by the refused PUT: with
	// the link removed, the same URL lands the bytes
	// (MkdirAll recreates the parent as a real directory).
	if err := os.Remove(filepath.Join(workDir, "link")); err != nil {
		t.Fatal(err)
	}
	if status, _ := putUpload(t, url, strings.NewReader("nowhere")); status != http.StatusOK {
		t.Fatalf("PUT after link removed = %d, want 200", status)
	}
	got, err := os.ReadFile(filepath.Join(workDir, "link", "target.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "nowhere" {
		t.Fatalf("link/target.txt = %q, want nowhere", got)
	}
}
