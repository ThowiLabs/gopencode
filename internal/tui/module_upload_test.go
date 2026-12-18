package tui

// Tests for RequestUpload (module_share.go + the FIFO in
// module_host.go): reservation (no file created yet), green
// tool row + system trace, sensitive/traversal/symlink/
// directory refusals, ask mode never prompting, and the
// Activity trace landing in the named session's tab. Real
// executor paths in a temp working directory; fake model
// server only. The PUT half lives in the module package.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func uploadReq(client module.ClientInfo, path string) module.RequestUploadRequest {
	return module.RequestUploadRequest{
		Client: client, Path: path,
		ExpiresIn: 15 * time.Minute,
	}
}

func TestModuleRequestUploadReservationAndTrace(t *testing.T) {
	m, pump, host, clientA, aDefault := shareTestModel(t, permFull)
	ctx := context.Background()
	result, err := hostCall(t, pump, &m, "request upload", func() (module.RequestUploadResult, error) {
		return host.RequestUpload(ctx, uploadReq(clientA, "uploads/foo.png"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != aDefault.ID || result.Name != "foo.png" {
		t.Fatalf("upload = %+v", result)
	}
	resolvedCwd, err := filepath.EvalSymlinks(m.cwd)
	if err != nil {
		t.Fatal(err)
	}
	if result.ResolvedPath != filepath.Join(resolvedCwd, "uploads", "foo.png") {
		t.Fatalf("resolved = %q, want %q", result.ResolvedPath, filepath.Join(resolvedCwd, "uploads", "foo.png"))
	}
	// A reservation creates nothing: the parent directories
	// appear only when the bytes land.
	if _, err := os.Stat(filepath.Join(m.cwd, "uploads")); !os.IsNotExist(err) {
		t.Fatalf("uploads/ exists after a reservation: %v", err)
	}
	tab := m.sessionByID(aDefault.ID)
	var row, trace *Message
	for i := range tab.messages {
		msg := &tab.messages[i]
		if msg.Role == "tool" && msg.Title == "request_upload" {
			row = msg
		}
		if msg.Role == "system" && strings.Contains(msg.Body, "requested an upload to foo.png") {
			trace = msg
		}
	}
	if row == nil || row.executing || row.OriginClient != "ChatGPT" ||
		!strings.Contains(row.Detail, "expires in 15m") {
		t.Fatalf("tool row = %+v, want completed green request_upload row", row)
	}
	if trace == nil || trace.OriginClient != "ChatGPT" ||
		trace.Body != "ChatGPT requested an upload to foo.png (link expires in 15m)." {
		t.Fatalf("trace = %+v, want green system trace", trace)
	}
	if m.anyRunning() {
		t.Fatal("ticks left armed after request_upload")
	}
	// Focus never moved to the client's tab.
	if m.cur().id == aDefault.ID {
		t.Fatal("request_upload stole focus")
	}
}

func TestModuleRequestUploadRefusals(t *testing.T) {
	m, pump, host, clientA, aDefault := shareTestModel(t, permFull)
	ctx := context.Background()
	clientB := module.ClientInfo{ID: "client-b", Name: "Claude", Kind: "mcp"}
	// Pin a durable id: the legacy "s1" migrates at first save.
	m.sessions[0].id = NewDurableSessionID()
	localID := m.sessions[0].id

	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(m.cwd, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".env", "SECRET=x\n")
	write("key.pem", "-----BEGIN-----\n")
	write("id_rsa", "private\n")
	write("ok.txt", "ok\n")
	if err := os.Mkdir(filepath.Join(m.cwd, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A directory outside the working directory, reached by
	// traversal and by a symlink from inside.
	outside := filepath.Join(filepath.Dir(m.cwd), "outside-upload")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	if err := os.Symlink(outside, filepath.Join(m.cwd, "link-out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(m.cwd, ".env"), filepath.Join(m.cwd, "innocent.txt")); err != nil {
		t.Fatal(err)
	}
	// A symlink to an inside directory is fine (its target
	// stays in the working directory); one to a file outside
	// is not.
	if err := os.Symlink(filepath.Join(m.cwd, "subdir"), filepath.Join(m.cwd, "link-in")); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path string
		want string
	}{
		{".env", "sensitive"},
		{"key.pem", "sensitive"},
		{"id_rsa", "sensitive"},
		{"innocent.txt", "sensitive"}, // symlink to .env
		{"../outside-upload/x.txt", "outside the working directory"},
		{"link-out/x.txt", "outside the working directory"},
		{filepath.Join(outside, "x.txt"), "outside the working directory"},
		{"subdir", "not a file"},
		{"", "path is required"},
	}
	for _, tc := range cases {
		_, err := hostCall(t, pump, &m, "upload "+tc.path, func() (module.RequestUploadResult, error) {
			return host.RequestUpload(ctx, uploadReq(clientA, tc.path))
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("upload %q err = %v, want containing %q", tc.path, err, tc.want)
		}
	}
	// No ownership restriction: another client's tab and the
	// local tab accept the upload request; only an invented id
	// is unknown session.
	for _, session := range []string{aDefault.ID, localID} {
		req := uploadReq(clientB, "ok.txt")
		req.SessionID = session
		result, err := hostCall(t, pump, &m, "upload cross-session", func() (module.RequestUploadResult, error) {
			return host.RequestUpload(ctx, req)
		})
		if err != nil || result.SessionID != session {
			t.Fatalf("upload on %q = %+v, %v, want it to land there", session, result, err)
		}
	}
	req := uploadReq(clientB, "ok.txt")
	req.SessionID = "ses_invented"
	if _, err := hostCall(t, pump, &m, "upload invented", func() (module.RequestUploadResult, error) {
		return host.RequestUpload(ctx, req)
	}); err == nil || err.Error() != "unknown session" {
		t.Fatalf("upload on invented err = %v, want unknown session", err)
	}
	// A symlink to an inside directory resolves to a
	// destination inside the working directory.
	result, err := hostCall(t, pump, &m, "upload link-in", func() (module.RequestUploadResult, error) {
		return host.RequestUpload(ctx, uploadReq(clientA, "link-in/ok.txt"))
	})
	if err != nil || result.Name != "ok.txt" {
		t.Fatalf("upload link-in = %+v, %v", result, err)
	}
}

func TestUploadDenyReason(t *testing.T) {
	// The sensitive-read basename set is a write guard for
	// uploads, on both the requested and the resolved path.
	if got := uploadDenyReason(".env", "/work/.env", permissionRuleset{}); got != "default:write:sensitive" {
		t.Fatalf(".env deny = %q, want default:write:sensitive", got)
	}
	if got := uploadDenyReason("ok.txt", "/work/.env.local", permissionRuleset{}); got != "default:write:sensitive" {
		t.Fatalf("resolved .env.local deny = %q, want default:write:sensitive", got)
	}
	// A user deny rule with action write (or *) applies.
	rules := permissionRuleset{Deny: []permissionRule{{Action: "write", Resource: "secret.txt"}}}
	if got := uploadDenyReason("secret.txt", "/work/secret.txt", rules); got == "" {
		t.Fatal("user write deny did not block the upload")
	}
	// A user deny rule for another action does not.
	rules = permissionRuleset{Deny: []permissionRule{{Action: "read", Resource: "secret.txt"}}}
	if got := uploadDenyReason("secret.txt", "/work/secret.txt", rules); got != "" {
		t.Fatalf("read deny blocked an upload: %q", got)
	}
	// An ordinary file passes, as does AGENTS.md: only
	// sensitive basenames and user write rules are blocked.
	if got := uploadDenyReason("AGENTS.md", "/work/AGENTS.md", permissionRuleset{}); got != "" {
		t.Fatalf("AGENTS.md deny = %q, want none", got)
	}
	if got := uploadDenyReason("notes.txt", "/work/notes.txt", permissionRuleset{}); got != "" {
		t.Fatalf("notes.txt deny = %q, want none", got)
	}
}

func TestModuleRequestUploadAskModeRunsWithoutPanel(t *testing.T) {
	m, pump, host, clientA, aDefault := shareTestModel(t, permAsk)
	ctx := context.Background()
	type outcome struct {
		result module.RequestUploadResult
		err    error
	}
	// An upload request in ask mode runs straight through:
	// no panel ever appears, the row is executing and green
	// while it runs.
	ch := make(chan outcome, 1)
	go func() {
		result, err := host.RequestUpload(ctx, uploadReq(clientA, "shot.png"))
		ch <- outcome{result, err}
	}()
	sawPanel := false
	var out outcome
	m = pump.pumpUntil(t, m, "upload done without a panel", func(m Model) bool {
		if m.permission != nil {
			sawPanel = true
			return true
		}
		select {
		case out = <-ch:
			return true
		default:
			return false
		}
	})
	if sawPanel {
		t.Fatal("a permission panel opened for a request_upload in ask mode; remote work never prompts")
	}
	if out.err != nil || out.result.Name != "shot.png" {
		t.Fatalf("upload in ask mode = %+v, %v", out.result, out.err)
	}
	tab := m.sessionByID(aDefault.ID)
	var row *Message
	for i := range tab.messages {
		if msg := &tab.messages[i]; msg.Role == "tool" && msg.Title == "request_upload" {
			row = msg
		}
	}
	if row == nil || row.executing || row.OriginClient != "ChatGPT" {
		t.Fatalf("upload row = %+v, want completed green upload row", row)
	}
	if m.permission != nil || m.anyRunning() {
		t.Fatal("panel or ticks left armed after the upload request")
	}
}

func TestModuleActivityTraceRoutesToNamedSession(t *testing.T) {
	m, _, _, clientA, aDefault := shareTestModel(t, permFull)
	// The active tab is the local one; the trace names the
	// client's tab.
	if m.cur().id == aDefault.ID {
		t.Fatal("test setup: local tab is not active")
	}
	_ = m.handleModuleActivity(module.ActivityEvent{
		ModuleID: "mcpserver", Kind: module.ActivityUpload,
		SessionID:  aDefault.ID,
		Trace:      "ChatGPT uploaded foo.png (1.2 KB) to uploads/foo.png.",
		TraceActor: clientA,
	})
	tab := m.sessionByID(aDefault.ID)
	found := false
	for _, msg := range tab.messages {
		if msg.Role == "system" && strings.Contains(msg.Body, "uploaded foo.png") {
			found = true
			if msg.OriginClient != "ChatGPT" {
				t.Fatalf("trace origin = %q, want ChatGPT", msg.OriginClient)
			}
		}
	}
	if !found {
		t.Fatalf("trace did not land in the client's tab: %+v", tab.messages)
	}
	for _, msg := range m.cur().messages {
		if msg.Role == "system" && strings.Contains(msg.Body, "uploaded foo.png") {
			t.Fatal("trace leaked into the active tab")
		}
	}
	// No session named: the active tab, as before.
	_ = m.handleModuleActivity(module.ActivityEvent{
		ModuleID: "tunnels", Kind: module.ActivityTunnel,
		Trace:      "user raised a tunnel for port 8000.",
		TraceActor: module.ClientInfo{Name: "user"},
	})
	found = false
	for _, msg := range m.cur().messages {
		if msg.Role == "system" && strings.Contains(msg.Body, "raised a tunnel") {
			found = true
		}
	}
	if !found {
		t.Fatal("unnamed trace did not land in the active tab")
	}
}
