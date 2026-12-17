package tui

// End-to-end phase-1 test: /start-mcp (the real registered
// module) opens the URL dialog, Esc closes only the dialog, a
// fake MCP client over real HTTP runs a task visibly in its
// dedicated tab against the fake model server, and the strip
// row goes idle afterwards. No real model, key or account.

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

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
	m = pump.pumpUntil(t, m, "client tab created", func(m Model) bool {
		return len(m.sessions) == 2
	})
	<-initCh
	if m.sessions[1].title != "ChatGPT" {
		t.Fatalf("client tab title = %q, want ChatGPT", m.sessions[1].title)
	}
	if m.active != 0 {
		t.Fatal("client tab stole focus")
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
	// The turn is visible in the client's tab while it runs.
	m = pump.pumpUntil(t, m, "task running in tab", func(m Model) bool {
		s := m.sessionByID(started["session_id"].(string))
		return s != nil && s.running && len(s.messages) >= 2
	})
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
