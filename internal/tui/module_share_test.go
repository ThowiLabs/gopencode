package tui

// Tests for ShareFile (module_share.go + the FIFO in
// module_host.go): snapshot bytes, green tool row + system
// trace, strip naming the share, sensitive/traversal/
// symlink-outside/oversize refusals, ask-mode panel approve
// and reject, FIFO behind a direct call, and ownership.
// Real executor paths in a temp working directory; fake model
// server only.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func shareTestModel(t *testing.T, permMode string) (Model, *cmdPump, module.TaskHost, module.ClientInfo, module.SessionInfo) {
	t.Helper()
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	m.sessionStore = openTestPersistStore(t)
	m.permMode = permMode
	m.serverStatuses = map[string]module.ServerStatus{
		"testserver": {
			Running: true, FullControl: true, Address: "127.0.0.1:9999", Clients: 1,
			IdleAfter: time.Minute, LastActivity: time.Now(),
		},
	}
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	client := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	def, err := hostCall(t, pump, &m, "ensure A", func() (module.SessionInfo, error) {
		return host.EnsureClient(context.Background(), client)
	})
	if err != nil {
		t.Fatal(err)
	}
	return m, pump, host, client, def
}

func shareReq(client module.ClientInfo, path string) module.ShareFileRequest {
	return module.ShareFileRequest{
		Client: client, Path: path,
		ExpiresIn: 15 * time.Minute, MaxUses: 5,
	}
}

func TestModuleShareFileSnapshotAndTrace(t *testing.T) {
	m, pump, host, clientA, aDefault := shareTestModel(t, permFull)
	ctx := context.Background()
	content := []byte("snapshot me\n")
	if err := os.WriteFile(filepath.Join(m.cwd, "notes.txt"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := hostCall(t, pump, &m, "share notes", func() (module.ShareFileResult, error) {
		return host.ShareFile(ctx, shareReq(clientA, "notes.txt"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != aDefault.ID || result.Name != "notes.txt" || !bytes.Equal(result.Data, content) {
		t.Fatalf("share = %+v %q", result, result.Data)
	}
	tab := m.sessionByID(aDefault.ID)
	var row, trace *Message
	for i := range tab.messages {
		msg := &tab.messages[i]
		if msg.Role == "tool" && msg.Title == "share_file" {
			row = msg
		}
		if msg.Role == "system" && strings.Contains(msg.Body, "shared notes.txt") {
			trace = msg
		}
	}
	if row == nil || row.executing || row.OriginClient != "ChatGPT" ||
		!strings.Contains(row.Detail, "link expires in 15m") {
		t.Fatalf("tool row = %+v, want completed green share_file row", row)
	}
	if trace == nil || trace.OriginClient != "ChatGPT" ||
		trace.Body != "ChatGPT shared notes.txt (link expires in 15m)." {
		t.Fatalf("trace = %+v, want green system trace", trace)
	}
	if m.anyRunning() {
		t.Fatal("ticks left armed after share")
	}
	// Focus never moved to the client's tab.
	if m.cur().id == aDefault.ID {
		t.Fatal("share stole focus")
	}
}

func TestModuleShareFileRefusals(t *testing.T) {
	m, pump, host, clientA, aDefault := shareTestModel(t, permFull)
	ctx := context.Background()
	clientB := module.ClientInfo{ID: "client-b", Name: "Claude", Kind: "mcp"}
	localID := m.sessions[0].id

	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(m.cwd, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".env", "SECRET=x\n")
	write("key.pem", "-----BEGIN-----\n")
	write("ok.txt", "ok\n")
	if err := os.Mkdir(filepath.Join(m.cwd, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A file outside the working directory, reached by
	// traversal and by a symlink from inside.
	outside := filepath.Join(filepath.Dir(m.cwd), "outside-share.txt")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(outside) })
	if err := os.Symlink(outside, filepath.Join(m.cwd, "link-out.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(m.cwd, ".env"), filepath.Join(m.cwd, "innocent.txt")); err != nil {
		t.Fatal(err)
	}
	// Oversize: sparse file one byte over the cap.
	big, err := os.Create(filepath.Join(m.cwd, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(maxShareFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	big.Close()

	cases := []struct {
		path string
		want string
	}{
		{".env", "sensitive"},
		{"key.pem", "sensitive"},
		{"innocent.txt", "sensitive"}, // symlink to .env
		{"../outside-share.txt", "outside the working directory"},
		{"link-out.txt", "outside the working directory"},
		{outside, "outside the working directory"},
		{"missing.txt", "file not found"},
		{"subdir", "not a regular file"},
		{"big.bin", "too large"},
	}
	for _, tc := range cases {
		_, err := hostCall(t, pump, &m, "share "+tc.path, func() (module.ShareFileResult, error) {
			return host.ShareFile(ctx, shareReq(clientA, tc.path))
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("share %q err = %v, want containing %q", tc.path, err, tc.want)
		}
	}
	// Ownership: another client's tab, the local tab and an
	// invented id are the same unknown session.
	for _, session := range []string{aDefault.ID, localID, "ses_invented"} {
		req := shareReq(clientB, "ok.txt")
		req.SessionID = session
		_, err := hostCall(t, pump, &m, "share foreign", func() (module.ShareFileResult, error) {
			return host.ShareFile(ctx, req)
		})
		if err == nil || err.Error() != "unknown session" {
			t.Fatalf("share on %q err = %v, want unknown session", session, err)
		}
	}
	// A symlink that stays inside shares its target's bytes
	// under the target's name.
	if err := os.Symlink(filepath.Join(m.cwd, "ok.txt"), filepath.Join(m.cwd, "link-in.txt")); err != nil {
		t.Fatal(err)
	}
	result, err := hostCall(t, pump, &m, "share link-in", func() (module.ShareFileResult, error) {
		return host.ShareFile(ctx, shareReq(clientA, "link-in.txt"))
	})
	if err != nil || result.Name != "ok.txt" || string(result.Data) != "ok\n" {
		t.Fatalf("share link-in = %+v, %v", result, err)
	}
}

func TestModuleShareFileAskApproveReject(t *testing.T) {
	m, pump, host, clientA, aDefault := shareTestModel(t, permAsk)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(m.cwd, "shot.png"), []byte("png-ish"), 0o644); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		result module.ShareFileResult
		err    error
	}
	start := func() chan outcome {
		ch := make(chan outcome, 1)
		go func() {
			result, err := host.ShareFile(ctx, shareReq(clientA, "shot.png"))
			ch <- outcome{result, err}
		}()
		return ch
	}

	// Approve: panel names the file, green row executing, strip
	// names client + share, tab spinner green.
	ch := start()
	m = pump.pumpUntil(t, m, "permission panel", func(m Model) bool { return m.permission != nil })
	if m.permission.action != "share_file" || !strings.Contains(m.permission.title, "shot.png") {
		t.Fatalf("panel = %q %q, want share_file naming the file", m.permission.action, m.permission.title)
	}
	tab := m.sessionByID(aDefault.ID)
	row := lastTrace(tab)
	if row.Role != "tool" || row.Title != "share_file" || !row.executing || row.OriginClient != "ChatGPT" {
		t.Fatalf("row while asking = %+v, want executing green share row", row)
	}
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "FULL CONTROL") ||
		!strings.Contains(strip, "ChatGPT") || !strings.Contains(strip, "Sharing shot.png") {
		t.Fatalf("strip while asking = %q, want FULL CONTROL + client + Sharing shot.png", strip)
	}
	if glyph, green, show := m.tabIndicator(*tab); !show || !green || glyph == "●" {
		t.Fatalf("tab indicator while asking = %q green=%v show=%v, want green spinner", glyph, green, show)
	}
	var out outcome
	m = pump.pumpUntil(t, press(t, m, tea.KeyEnter), "approved share done", func(Model) bool {
		select {
		case out = <-ch:
			return true
		default:
			return false
		}
	})
	if out.err != nil || string(out.result.Data) != "png-ish" {
		t.Fatalf("approved share = %+v, %v", out.result, out.err)
	}
	if m.permission != nil || m.anyRunning() {
		t.Fatal("panel or ticks left armed after approval")
	}

	// Reject: Esc declines, no snapshot, honest error.
	ch = start()
	m = pump.pumpUntil(t, m, "permission panel again", func(m Model) bool { return m.permission != nil })
	m = pump.pumpUntil(t, press(t, m, tea.KeyEscape), "rejected share done", func(Model) bool {
		select {
		case out = <-ch:
			return true
		default:
			return false
		}
	})
	if out.err == nil || !strings.Contains(out.err.Error(), "declined") {
		t.Fatalf("rejected share err = %v, want declined", out.err)
	}
}

func TestModuleShareFileFIFOBehindDirect(t *testing.T) {
	m, pump, host, clientA, aDefault := shareTestModel(t, permFull)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(m.cwd, "fifo.txt"), []byte("fifo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A slow direct shell holds the FIFO; the share queues
	// behind it, named on the strip, and runs after.
	directCh := make(chan error, 1)
	go func() {
		_, err := host.DirectTool(ctx, module.DirectToolRequest{
			Client: clientA, Name: "shell",
			Args: directArgs(t, map[string]any{"command": "sleep 1; echo slow-done"}),
		})
		directCh <- err
	}()
	m = pump.pumpUntil(t, m, "slow direct active", func(m Model) bool {
		return m.moduleHost != nil && m.moduleHost.activeDirect != nil
	})
	shareCh := make(chan module.ShareFileResult, 1)
	go func() {
		result, err := host.ShareFile(ctx, shareReq(clientA, "fifo.txt"))
		if err != nil {
			t.Errorf("share: %v", err)
		}
		shareCh <- result
	}()
	m = pump.pumpUntil(t, m, "share queued", func(m Model) bool {
		return m.moduleHost != nil && len(m.moduleHost.directQueue) == 1
	})
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "queued: share_file: fifo.txt") {
		t.Fatalf("strip does not name the queued share: %q", strip)
	}
	var result module.ShareFileResult
	m = pump.pumpUntil(t, m, "share done after direct", func(Model) bool {
		select {
		case result = <-shareCh:
			return true
		default:
			return false
		}
	})
	if string(result.Data) != "fifo\n" {
		t.Fatalf("share data = %q", result.Data)
	}
	if err := <-directCh; err != nil {
		t.Fatalf("direct: %v", err)
	}
	// Transcript order: shell row before share row.
	tab := m.sessionByID(aDefault.ID)
	shellIdx, shareIdx := -1, -1
	for i, msg := range tab.messages {
		if msg.Role == "tool" && msg.Title == "shell" {
			shellIdx = i
		}
		if msg.Role == "tool" && msg.Title == "share_file" {
			shareIdx = i
		}
	}
	if !(shellIdx >= 0 && shellIdx < shareIdx) {
		t.Fatalf("order shell=%d share=%d, want FIFO", shellIdx, shareIdx)
	}
}
