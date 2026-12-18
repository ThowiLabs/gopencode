package tui

// End-to-end phase-1 test: /start-mcp (the real registered
// module) opens the URL dialog, Esc closes only the dialog, a
// fake MCP client over real HTTP runs a task visibly in its
// dedicated tab against the fake model server, and the strip
// row goes idle afterwards. No real model, key or account.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// requireMCPServerModule skips when the mcpserver module is not
// compiled in: deleting the module (its package plus the import
// and Register line in internal/modules/all.go) must leave the
// CLI building and the suite green — the golden rule. When the
// module is present these tests run in full.
func requireMCPServerModule(t *testing.T, m Model) {
	t.Helper()
	if m.modules == nil {
		t.Skip("mcpserver module not compiled in")
	}
	if _, ok := m.modules.Module("mcpserver"); !ok {
		t.Skip("mcpserver module not compiled in")
	}
}

func TestStartMCPDialogAndRemoteTask(t *testing.T) {
	fake := newBlockingChatServer(t)
	cfg := isolateConfigDir(t)
	prev := pluginCommandRegistry
	t.Cleanup(func() { pluginCommandRegistry = prev })
	// Ephemeral port, 1 s idle, in the real config dir.
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir())
	requireMCPServerModule(t, m)
	m.providers = []customProvider{{
		ID: "acme", Name: "Acme", BaseURL: fake.URL + "/v1",
		Models: []string{"acme-1"}, ModelCtx: map[string]int{"acme-1": 32768},
	}}
	m.sessions[0].model = "acme/acme-1"
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	defer m.CloseModules()

	// The module commands are in the popup (52 = 50 built-ins +
	// start/stop), and /modules lists the server module.
	if !m.isKnownSlash("start-mcp") || !m.isKnownSlash("stop-mcp") {
		t.Fatal("start-mcp/stop-mcp not known")
	}
	found := false
	for _, c := range m.slashFiltered("start-mcp") {
		if c.name == "start-mcp" {
			found = true
		}
	}
	if !found {
		t.Fatal("start-mcp not in the slash popup")
	}

	ok, cmd := m.runSlashCommandArgs("start-mcp", nil)
	if !ok {
		t.Fatal("/start-mcp not handled")
	}
	pump.run(cmd)
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil {
		t.Fatalf("dialog = %v, want the MCP server dialog", m.dialog.kind)
	}
	tokenURL := m.moduleDialog.copyText
	if !strings.Contains(tokenURL, "http://127.0.0.1:") || !strings.Contains(tokenURL, "/mcp?token=") {
		t.Fatalf("dialog copy text = %q, want the loopback token URL", tokenURL)
	}
	base := strings.Split(tokenURL, "?token=")[0]
	token := strings.Split(tokenURL, "?token=")[1]
	if strip := strings.Join(m.statusStrip(), "\n"); !strings.Contains(strip, "MCP server running") {
		t.Fatalf("strip does not show the server:\n%s", strip)
	}

	// Esc closes only the dialog; the server keeps listening.
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.dialog.kind != dialogNone {
		t.Fatal("Esc did not close the dialog")
	}

	// A fake MCP client connects and starts a task.
	sessionID := ""
	rpc := func(method string, params map[string]any) map[string]any {
		t.Helper()
		payload := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
		body, _ := json.Marshal(payload)
		req, err := http.NewRequest("POST", base, strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: HTTP %d: %s", method, resp.StatusCode, data)
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			sessionID = sid
		}
		var out map[string]any
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatalf("%s: bad JSON: %v", method, err)
		}
		return out
	}
	tool := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out := rpc("tools/call", map[string]any{"name": name, "arguments": args})
		result := out["result"].(map[string]any)
		if result["isError"] == true {
			t.Fatalf("tool %s error: %v", name, result["content"])
		}
		return result["structuredContent"].(map[string]any)
	}

	// initialize + start_task run on goroutines: the host calls
	// marshal onto the update loop, which the pump drives.
	type rpcResult struct {
		out map[string]any
	}
	initCh := make(chan rpcResult, 1)
	go func() {
		initCh <- rpcResult{rpc("initialize", map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "ChatGPT", "version": "1.0"},
		})}
	}()
	<-initCh
	// Connecting alone opens no tab: the default tab appears
	// with the first action that needs one (start_task below),
	// so a client reconnecting per message piles up nothing.
	m = pump.pumpUntil(t, m, "initialize settled", func(m Model) bool {
		return len(m.sessions) == 1
	})
	if m.active != 0 {
		t.Fatal("initialize stole focus")
	}

	startCh := make(chan map[string]any, 1)
	go func() { startCh <- tool("start_task", map[string]any{"prompt": "first task"}) }()
	var started map[string]any
	m = pump.pumpUntil(t, m, "task accepted", func(m Model) bool {
		select {
		case started = <-startCh:
			return true
		default:
			return false
		}
	})
	taskID := started["task_id"].(string)
	if len(m.sessions) != 2 || m.sessions[1].title != "ChatGPT" {
		t.Fatalf("sessions after first task = %d, want local + ChatGPT tab", len(m.sessions))
	}
	if m.active != 0 {
		t.Fatal("client tab stole focus")
	}
	// The turn is visible in the client's tab while it runs.
	m = pump.pumpUntil(t, m, "task running in tab", func(m Model) bool {
		s := m.sessionByID(started["session_id"].(string))
		return s != nil && s.running && len(s.messages) >= 2
	})
	// The real module stamps the origin (kind "mcp" from the
	// module, name snapshot from initialize), and the strip
	// names the client and its action instead of a task count.
	if s := m.sessionByID(started["session_id"].(string)); s.OriginClient != "ChatGPT" || s.OriginKind != "mcp" ||
		len(s.messages) == 0 || s.messages[0].OriginClient != "ChatGPT" || s.messages[0].OriginKind != "mcp" {
		t.Fatalf("client tab/message origin not stamped: tab %q/%q messages %+v", s.OriginClient, s.OriginKind, s.messages)
	}
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "MCP server · FULL ACCESS · ChatGPT ·") || strings.Contains(strip, "task running") {
		t.Fatalf("strip does not name the client action:\n%s", strip)
	}
	fake.releaseFirst()
	m = pump.pumpUntil(t, m, "task done in tab", func(m Model) bool {
		s := m.sessionByID(started["session_id"].(string))
		return s != nil && !s.running
	})
	joined := ""
	for _, msg := range m.sessionByID(started["session_id"].(string)).messages {
		joined += msg.Role + ":" + msg.Body + "\n"
	}
	if !strings.Contains(joined, "user:first task") || !strings.Contains(joined, "answer: first task") {
		t.Fatalf("client tab transcript missing the turn:\n%s", joined)
	}
	done := tool("get_task", map[string]any{"task_id": taskID, "wait_seconds": 5})
	if done["state"] != "done" || !strings.Contains(done["result"].(string), "answer: first task") {
		t.Fatalf("get_task = %v", done)
	}

	// The web-client pattern that piled up tabs: reconnect
	// (fresh initialize, new Mcp-Session-Id) and send another
	// message. Same client identity, so the same tab — exactly
	// one client tab, green messages accumulating in it.
	for i, prompt := range []string{"second message", "third message"} {
		sessionID = ""
		reinitCh := make(chan rpcResult, 1)
		go func() {
			reinitCh <- rpcResult{rpc("initialize", map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities":    map[string]any{},
				"clientInfo":      map[string]any{"name": "ChatGPT", "version": "1.0"},
			})}
		}()
		<-reinitCh
		againCh := make(chan map[string]any, 1)
		go func() { againCh <- tool("start_task", map[string]any{"prompt": prompt}) }()
		var again map[string]any
		m = pump.pumpUntil(t, m, "reconnect task accepted", func(m Model) bool {
			select {
			case again = <-againCh:
				return true
			default:
				return false
			}
		})
		if again["session_id"] != started["session_id"] {
			t.Fatalf("reconnect %d session = %v, want the same tab %v", i, again["session_id"], started["session_id"])
		}
		if len(m.sessions) != 2 {
			t.Fatalf("sessions after reconnect %d = %d, want exactly local + one client tab", i, len(m.sessions))
		}
		m = pump.pumpUntil(t, m, "reconnect task done", func(m Model) bool {
			s := m.sessionByID(started["session_id"].(string))
			return s != nil && !s.running
		})
	}
	green := 0
	for _, msg := range m.sessionByID(started["session_id"].(string)).messages {
		if msg.Role == "user" && msg.OriginClient == "ChatGPT" {
			green++
		}
	}
	if green != 3 {
		t.Fatalf("green user messages in the one tab = %d, want 3 accumulated", green)
	}
	if m.active != 0 {
		t.Fatal("reconnects stole focus")
	}

	// After idleSeconds with no task/request the strip row is
	// static idle and no tick stays armed.
	m = pump.pumpUntil(t, m, "strip idle", func(m Model) bool {
		return strings.Contains(strings.Join(m.serverStatusRows(), "\n"), "· idle ·")
	})
	if m.serverNeedsTick() {
		t.Fatal("tick still armed while idle")
	}
	// A request wakes it again (on a goroutine: get_status
	// marshals onto the update loop the pump drives; no
	// t.Fatalf off the test goroutine, hence the raw call).
	go func() {
		req, err := http.NewRequest("POST", base, strings.NewReader(
			`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"get_status","arguments":{}}}`))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Mcp-Session-Id", sessionID)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	m = pump.pumpUntil(t, m, "strip awake", func(m Model) bool {
		return !strings.Contains(strings.Join(m.serverStatusRows(), "\n"), "· idle ·")
	})

	// /stop-mcp stops it; the strip row goes away.
	ok, _ = m.runSlashCommandArgs("stop-mcp", nil)
	if !ok {
		t.Fatal("/stop-mcp not handled")
	}
	if rows := m.serverStatusRows(); len(rows) != 0 {
		t.Fatalf("server rows after stop = %v", rows)
	}
}

// TestStartMCPDialogRefreshAndCopy: /start-mcp with the tunnel
// off opens the loopback dialog; a tunnel activity then replaces
// it with the public URL, and Copy writes that URL via OSC52 —
// the path that works on headless servers, with no desktop
// clipboard tool involved.
func TestStartMCPDialogRefreshAndCopy(t *testing.T) {
	fake := newBlockingChatServer(t)
	cfg := isolateConfigDir(t)
	prev := pluginCommandRegistry
	t.Cleanup(func() { pluginCommandRegistry = prev })
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir())
	requireMCPServerModule(t, m)
	m.providers = []customProvider{{
		ID: "acme", Name: "Acme", BaseURL: fake.URL + "/v1",
		Models: []string{"acme-1"}, ModelCtx: map[string]int{"acme-1": 32768},
	}}
	m.sessions[0].model = "acme/acme-1"
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	defer m.CloseModules()

	ok, cmd := m.runSlashCommandArgs("start-mcp", nil)
	if !ok {
		t.Fatal("/start-mcp not handled")
	}
	pump.run(cmd)
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil {
		t.Fatalf("dialog = %v, want the MCP server dialog", m.dialog.kind)
	}
	localCopy := m.moduleDialog.copyText
	if !strings.Contains(localCopy, "http://127.0.0.1:") {
		t.Fatalf("dialog copy text = %q, want the loopback token URL", localCopy)
	}

	// The tunnel arrives: the open dialog is replaced in place
	// with the public URL.
	publicTokenURL := "https://abc123.gradio.live/mcp?token=secret-token"
	_ = m.handleModuleActivity(module.ActivityEvent{
		ModuleID: "mcpserver",
		Kind:     module.ActivityTunnel,
		Status: module.ServerStatus{
			Running: true, URL: "http://127.0.0.1:8765/mcp", TokenURL: localCopy,
			PublicURL: "https://abc123.gradio.live/mcp", PublicTokenURL: publicTokenURL,
		},
		Dialog: &module.CommandDialog{
			Title:    "MCP server",
			Lines:    []string{"Public URL:", publicTokenURL},
			CopyText: publicTokenURL,
		},
	})
	if m.moduleDialog == nil || m.moduleDialog.copyText != publicTokenURL {
		t.Fatalf("dialog copy text = %v, want the public token URL", m.moduleDialog)
	}
	if !m.moduleDialog.copyFocus {
		t.Fatal("Copy lost focus after the dialog refresh")
	}

	// Copy: the OSC52 sequence carries the public URL.
	var buf bytes.Buffer
	prevOut := clipboardOut
	clipboardOut = &buf
	t.Cleanup(func() { clipboardOut = prevOut })
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TERM_PROGRAM", "")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.moduleDialog == nil || !m.moduleDialog.copied {
		t.Fatal("Copy did not report success")
	}
	seq := buf.String()
	idx := strings.Index(seq, "52;c;")
	if idx < 0 {
		t.Fatalf("no OSC52 sequence in clipboard output %q", seq)
	}
	rest := seq[idx+5:]
	end := strings.IndexAny(rest, "\x07\x1b")
	if end < 0 {
		t.Fatalf("unterminated OSC52 sequence %q", seq)
	}
	payload, err := base64.StdEncoding.DecodeString(rest[:end])
	if err != nil {
		t.Fatalf("OSC52 payload is not base64: %v", err)
	}
	if string(payload) != publicTokenURL {
		t.Fatalf("OSC52 payload = %q, want %q", payload, publicTokenURL)
	}
}

// TestRequestUploadEndToEnd: /start-mcp, a fake MCP client
// requests an upload URL, PUTs a file to it over plain HTTP,
// and the upload lands in the working directory with green
// rows in the client's tab and the strip naming the upload
// while it streams. No real model, key or account.
func TestRequestUploadEndToEnd(t *testing.T) {
	fake := newBlockingChatServer(t)
	cfg := isolateConfigDir(t)
	prev := pluginCommandRegistry
	t.Cleanup(func() { pluginCommandRegistry = prev })
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	workDir := t.TempDir()
	m := New(workDir)
	requireMCPServerModule(t, m)
	m.providers = []customProvider{{
		ID: "acme", Name: "Acme", BaseURL: fake.URL + "/v1",
		Models: []string{"acme-1"}, ModelCtx: map[string]int{"acme-1": 32768},
	}}
	m.sessions[0].model = "acme/acme-1"
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	defer m.CloseModules()

	ok, cmd := m.runSlashCommandArgs("start-mcp", nil)
	if !ok {
		t.Fatal("/start-mcp not handled")
	}
	pump.run(cmd)
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil {
		t.Fatalf("dialog = %v, want the MCP server dialog", m.dialog.kind)
	}
	tokenURL := m.moduleDialog.copyText
	parts := strings.Split(tokenURL, "?token=")
	if len(parts) != 2 || !strings.Contains(parts[0], "http://127.0.0.1:") {
		t.Fatalf("dialog copy text = %q, want the loopback token URL", tokenURL)
	}
	base, token := parts[0], parts[1]

	// Esc closes only the dialog; the server keeps listening.
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.dialog.kind != dialogNone {
		t.Fatal("Esc did not close the dialog")
	}

	sessionID := ""
	rpc := func(method string, params map[string]any) map[string]any {
		t.Helper()
		payload := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
		body, _ := json.Marshal(payload)
		req, err := http.NewRequest("POST", base, strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: HTTP %d: %s", method, resp.StatusCode, data)
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			sessionID = sid
		}
		var out map[string]any
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatalf("%s: bad JSON: %v", method, err)
		}
		return out
	}
	tool := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out := rpc("tools/call", map[string]any{"name": name, "arguments": args})
		result := out["result"].(map[string]any)
		if result["isError"] == true {
			t.Fatalf("tool %s error: %v", name, result["content"])
		}
		return result["structuredContent"].(map[string]any)
	}

	initCh := make(chan struct{}, 1)
	go func() {
		rpc("initialize", map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "ChatGPT", "version": "1.0"},
		})
		initCh <- struct{}{}
	}()
	<-initCh

	// The upload request runs on a goroutine (the host call
	// marshals onto the update loop the pump drives) and
	// opens the client's default tab.
	type uploadResult struct {
		out map[string]any
	}
	upCh := make(chan uploadResult, 1)
	go func() {
		upCh <- uploadResult{tool("request_upload", map[string]any{"path": "uploads/shot.txt"})}
	}()
	var uploaded map[string]any
	m = pump.pumpUntil(t, m, "upload URL issued", func(m Model) bool {
		select {
		case res := <-upCh:
			uploaded = res.out
			return true
		default:
			return false
		}
	})
	uploadURL, _ := uploaded["url"].(string)
	if !strings.HasPrefix(uploadURL, "http://127.0.0.1:") || !strings.Contains(uploadURL, "/files/upload/") {
		t.Fatalf("upload url = %q, want the loopback upload URL", uploadURL)
	}
	if uploaded["single_use"] != true || uploaded["method"] != "PUT" {
		t.Fatalf("upload structured = %v, want single_use + PUT", uploaded)
	}
	clientSession := uploaded["session_id"].(string)
	tab := m.sessionByID(clientSession)
	if tab == nil || tab.title != "ChatGPT" {
		t.Fatalf("client tab = %+v, want the ChatGPT tab", tab)
	}
	var row, trace *Message
	for i := range tab.messages {
		msg := &tab.messages[i]
		if msg.Role == "tool" && msg.Title == "request_upload" {
			row = msg
		}
		if msg.Role == "system" && strings.Contains(msg.Body, "requested an upload to shot.txt") {
			trace = msg
		}
	}
	if row == nil || row.executing || row.OriginClient != "ChatGPT" {
		t.Fatalf("upload row = %+v, want completed green request_upload row", row)
	}
	if trace == nil || trace.OriginClient != "ChatGPT" {
		t.Fatalf("upload trace = %+v, want green system trace", trace)
	}
	if m.active != 0 {
		t.Fatal("upload request stole focus")
	}

	// The PUT streams slowly (1 KiB per 150 ms) so the strip
	// can be caught naming the upload while it is in flight.
	payload := bytes.Repeat([]byte("0123456789abcdef"), 512) // 8 KiB
	putCh := make(chan int, 1)
	go func() {
		req, err := http.NewRequest("PUT", uploadURL, &slowReader{data: payload, chunk: 1024, delay: 150 * time.Millisecond})
		if err != nil {
			putCh <- -1
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			putCh <- -1
			return
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		putCh <- resp.StatusCode
	}()
	m = pump.pumpUntil(t, m, "strip names the upload", func(m Model) bool {
		return strings.Contains(stripANSI(strings.Join(m.serverStatusRows(), "\n")), "Uploading shot.txt")
	})
	var status int
	m = pump.pumpUntil(t, m, "PUT done", func(Model) bool {
		select {
		case status = <-putCh:
			return true
		default:
			return false
		}
	})
	if status != http.StatusOK {
		t.Fatalf("PUT = %d, want 200", status)
	}
	got, err := os.ReadFile(filepath.Join(workDir, "uploads", "shot.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("landed file = %d bytes, differs from the %d uploaded", len(got), len(payload))
	}
	// The landing left a green trace in the client's tab,
	// naming file, size and destination — and the strip no
	// longer names the upload.
	m = pump.pumpUntil(t, m, "landed trace", func(m Model) bool {
		tab := m.sessionByID(clientSession)
		if tab == nil {
			return false
		}
		for _, msg := range tab.messages {
			if msg.Role == "system" && strings.Contains(msg.Body, "uploaded shot.txt (8.0 KB) to uploads/shot.txt") {
				return true
			}
		}
		return false
	})
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); strings.Contains(strip, "Uploading") {
		t.Fatalf("strip still names the upload after it landed:\n%s", strip)
	}
	if m.active != 0 {
		t.Fatal("landing stole focus")
	}
}

// slowReader streams data in chunk-sized pieces with a delay
// between them: a PUT slow enough to catch in flight.
type slowReader struct {
	data  []byte
	chunk int
	delay time.Duration
	off   int
}

func (r *slowReader) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	n := min(len(p), r.chunk)
	if n > len(r.data)-r.off {
		n = len(r.data) - r.off
	}
	copy(p, r.data[r.off:r.off+n])
	r.off += n
	if r.off < len(r.data) {
		time.Sleep(r.delay)
	}
	return n, nil
}

// TestStartMCPShortDialogCtrlRRotates: the real /start-mcp
// dialog at 120x32 is short (Copy/Close visible, Ctrl+R named
// in the hint), Ctrl+R arms, another key disarms, Esc armed
// disarms and closes, and Ctrl+R twice rotates in place —
// old token 401, new token connects, green trace left.
func TestStartMCPShortDialogCtrlRRotates(t *testing.T) {
	cfg := isolateConfigDir(t)
	prev := pluginCommandRegistry
	t.Cleanup(func() { pluginCommandRegistry = prev })
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir())
	requireMCPServerModule(t, m)
	m.providers = nil
	m.sessions[0].model = ""
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	defer m.CloseModules()

	if ok, _ := m.runSlashCommandArgs("start-mcp", nil); !ok {
		t.Fatal("/start-mcp not handled")
	}
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil {
		t.Fatalf("dialog = %v, want the MCP server dialog", m.dialog.kind)
	}
	if rows := m.moduleCommandDialogRows(); len(rows) > 13 {
		t.Fatalf("dialog rows = %d, want short (<= 13, Copy/Close visible at 120x32)", len(rows))
	}
	view := stripANSI(render120x32(t, m))
	for _, want := range []string{"Local URL · global token:", "FULL ACCESS", "Ctrl+R rotate token", "Copy link", "Close"} {
		if !strings.Contains(view, want) {
			t.Fatalf("120x32 view missing %q:\n%s", want, view)
		}
	}
	for _, banned := range []string{"Bearer", "Preferences:", "Paste that URL", "Listening on"} {
		if strings.Contains(view, banned) {
			t.Fatalf("120x32 view still carries %q:\n%s", banned, view)
		}
	}
	oldURL := m.moduleDialog.copyText
	base := strings.Split(oldURL, "?token=")[0]
	oldToken := strings.Split(oldURL, "?token=")[1]

	m = press(t, m, tea.KeyCtrlR) // arm
	viewHas(t, render120x32(t, m), "Press Ctrl+R again — global clients disconnect")
	if m.moduleDialog.copyText != oldURL {
		t.Fatal("first Ctrl+R rotated")
	}
	m = typeText(t, m, "x") // disarm
	if view := stripANSI(render120x32(t, m)); strings.Contains(view, "Press Ctrl+R again") {
		t.Fatal("another key did not disarm Ctrl+R")
	}
	m = press(t, m, tea.KeyCtrlR)  // arm
	m = press(t, m, tea.KeyEscape) // disarm + close
	if m.dialog.kind != dialogNone {
		t.Fatal("Esc armed did not close the dialog")
	}
	if ok, _ := m.runSlashCommandArgs("start-mcp", nil); !ok {
		t.Fatal("/start-mcp reopen not handled")
	}
	if m.moduleDialog.copyText != oldURL {
		t.Fatal("Esc-armed rotated the token")
	}
	m = press(t, m, tea.KeyCtrlR)
	m = press(t, m, tea.KeyCtrlR) // rotate
	newURL := m.moduleDialog.copyText
	if newURL == oldURL || !strings.HasPrefix(newURL, base+"?token=") {
		t.Fatalf("dialog URL after Ctrl+R = %q, want same base, new token (was %q)", newURL, oldURL)
	}
	newToken := strings.Split(newURL, "?token=")[1]
	ping := func(token string) int {
		req, err := http.NewRequest("POST", base, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if code := ping(oldToken); code != http.StatusUnauthorized {
		t.Fatalf("old token after Ctrl+R: HTTP %d, want 401", code)
	}
	if code := ping(newToken); code != http.StatusOK {
		t.Fatalf("new token after Ctrl+R: HTTP %d, want 200", code)
	}
	traced := false
	for _, msg := range m.sessions[0].messages {
		if strings.Contains(msg.Body, "PIN regenerated") && msg.OriginClient == "user" {
			traced = true
		}
		if strings.Contains(msg.Body, newToken) {
			t.Fatal("transcript leaked the new token")
		}
	}
	if !traced {
		t.Fatal("rotation trace missing")
	}
}
