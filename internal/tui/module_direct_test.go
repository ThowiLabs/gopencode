package tui

// Tests for direct full-control calls (module_host.go): the
// bounded tool surface derived from the agent declarations,
// visible green rows, /settings permissions (deny wins, ask
// opens the panel, collision rejects honestly), FIFO
// serialization with tasks, ownership, and idle rest. Real
// executor in a temp working directory; fake model server only.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func directArgs(t *testing.T, args map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDirectToolDefinitions(t *testing.T) {
	defs := directToolDefinitions()
	want := map[string]bool{
		"shell": true, "read": true, "write": true, "edit": true,
		"apply_patch": true, "glob": true, "grep": true, "list": true,
		"webfetch": true, "websearch": true,
	}
	if len(defs) != len(want) {
		t.Fatalf("direct tools = %d, want %d: %+v", len(defs), len(want), defs)
	}
	agent := map[string]struct {
		desc   string
		params map[string]any
	}{}
	for _, tool := range staticAgentToolsForMode("build") {
		params, _ := tool.Function.Parameters.(map[string]any)
		agent[tool.Function.Name] = struct {
			desc   string
			params map[string]any
		}{tool.Function.Description, params}
	}
	for _, def := range defs {
		if !want[def.Name] {
			t.Fatalf("unexpected direct tool %q", def.Name)
		}
		delete(want, def.Name)
		// Same description as the agent's, plus the direct note.
		if !strings.HasPrefix(def.Description, agent[def.Name].desc) {
			t.Fatalf("%s description diverged from the agent's", def.Name)
		}
		if !strings.Contains(def.Description, "Direct call (full control)") {
			t.Fatalf("%s description lacks the direct note", def.Name)
		}
		var schema map[string]any
		if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
			t.Fatalf("%s schema: %v", def.Name, err)
		}
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props["session_id"]; !ok {
			t.Fatalf("%s schema lacks session_id: %s", def.Name, def.InputSchema)
		}
		// Every agent property survives unchanged.
		agentProps, _ := agent[def.Name].params["properties"].(map[string]any)
		for key := range agentProps {
			if _, ok := props[key]; !ok {
				t.Fatalf("%s schema lost agent property %q", def.Name, key)
			}
		}
		if got, wantReq := schema["required"], agent[def.Name].params["required"]; (got == nil) != (wantReq == nil) {
			t.Fatalf("%s required = %v, want the agent's %v", def.Name, got, wantReq)
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing direct tools: %v", want)
	}
	for _, def := range defs {
		if def.Name == "shell" && !strings.Contains(def.Description, "background:true") {
			t.Fatal("shell description does not tell web clients to use background:true")
		}
	}
	for _, forbidden := range []string{"task", "question", "todowrite", "skill", "lsp_hover", "list_mcp_resources"} {
		for _, def := range defs {
			if def.Name == forbidden {
				t.Fatalf("forbidden direct tool %q is exposed", forbidden)
			}
		}
	}
}

func TestModuleDirectToolsRunVisible(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	m.sessionStore = openTestPersistStore(t)
	m.permMode = permFull
	m.serverStatuses = map[string]module.ServerStatus{
		"testserver": {
			Running: true, FullControl: true, Address: "127.0.0.1:9999", Clients: 1,
			IdleAfter: time.Minute, LastActivity: time.Now(),
		},
	}
	if err := os.WriteFile(filepath.Join(m.cwd, ".env"), []byte("SECRET=hunter2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	clientB := module.ClientInfo{ID: "client-b", Name: "Claude", AuthMethod: "token-header", Kind: "mcp"}
	localID := m.sessions[0].id

	aDefault, err := hostCall(t, pump, &m, "ensure A", func() (module.SessionInfo, error) {
		return host.EnsureClient(ctx, clientA)
	})
	if err != nil {
		t.Fatal(err)
	}

	call := func(what, name string, args map[string]any) module.DirectToolResult {
		t.Helper()
		result, err := hostCall(t, pump, &m, what, func() (module.DirectToolResult, error) {
			return host.DirectTool(ctx, module.DirectToolRequest{Client: clientA, Name: name, Args: directArgs(t, args)})
		})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return result
	}

	// write + read + list + shell run for real in the cwd.
	wrote := call("direct write", "write", map[string]any{"path": "hello.txt", "content": "hello direct\n"})
	if wrote.IsError || wrote.SessionID != aDefault.ID || !strings.Contains(wrote.Diff, "hello direct") {
		t.Fatalf("write result = %+v, want diff with the new line", wrote)
	}
	if data, err := os.ReadFile(filepath.Join(m.cwd, "hello.txt")); err != nil || string(data) != "hello direct\n" {
		t.Fatalf("hello.txt = %q, %v", data, err)
	}
	read := call("direct read", "read", map[string]any{"path": "hello.txt"})
	if read.IsError || !strings.Contains(read.Text, "hello direct") {
		t.Fatalf("read result = %+v", read)
	}
	listed := call("direct list", "list", map[string]any{"path": "."})
	if listed.IsError || !strings.Contains(listed.Text, "hello.txt") {
		t.Fatalf("list result = %+v", listed)
	}
	shelled := call("direct shell", "shell", map[string]any{"command": "echo direct-shell-ok"})
	if shelled.IsError || !strings.Contains(shelled.Text, "direct-shell-ok") {
		t.Fatalf("shell result = %+v", shelled)
	}

	// Deny wins even in full access: .env never leaks.
	denied := call("direct read .env", "read", map[string]any{"path": ".env"})
	if !denied.IsError || strings.Contains(denied.Text, "hunter2") ||
		!strings.Contains(denied.Text, "permission denied") {
		t.Fatalf(".env result = %+v, want a denial without the secret", denied)
	}

	// Rows: green origin, completed, no toolCallID (the agent
	// history skips them), persisted with Detail/Patch.
	tab := m.sessionByID(aDefault.ID)
	if tab == nil || tab.running {
		t.Fatalf("client tab = %+v, want present and not faking a turn", tab)
	}
	toolRows := 0
	for _, msg := range tab.messages {
		if msg.Role != "tool" {
			continue
		}
		toolRows++
		if msg.OriginClient != "ChatGPT" || msg.OriginKind != "mcp" {
			t.Fatalf("direct row origin = %q/%q, want ChatGPT/mcp", msg.OriginClient, msg.OriginKind)
		}
		if msg.toolCallID != "" {
			t.Fatalf("direct row %s has toolCallID %q; the agent must not see it", msg.Title, msg.toolCallID)
		}
		if msg.executing || msg.Detail == "" {
			t.Fatalf("direct row %s executing=%v detail=%q, want completed", msg.Title, msg.executing, msg.Detail)
		}
	}
	if toolRows != 5 {
		t.Fatalf("tool rows = %d, want 5 (write/read/list/shell/denied read)", toolRows)
	}
	for _, msg := range m.agentHistory(tab) {
		if msg.Role == "tool" {
			t.Fatalf("agent history carries a direct call: %+v", msg)
		}
	}
	stored, err := LoadPersistedSession(m.sessionStore, aDefault.ID)
	if err != nil {
		t.Fatal(err)
	}
	storedTools := 0
	for _, msg := range stored.messages {
		if msg.Role == "tool" && msg.OriginClient == "ChatGPT" && msg.Detail != "" {
			storedTools++
		}
	}
	if storedTools != 5 {
		t.Fatalf("stored direct rows = %d, want 5 persisted", storedTools)
	}
	// The rendered tab shows the green label over the rows.
	m.active = indexOfSession(m, aDefault.ID)
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "ChatGPT · MCP") {
		t.Fatalf("view lacks the green origin label:\n%s", view)
	}
	m.active = 0

	// Explicit own session lands there; foreign/local/invented
	// are the same "unknown session"; non-direct tools refuse.
	opened, err := hostCall(t, pump, &m, "open second", func() (module.SessionInfo, error) {
		return host.OpenSession(ctx, clientA, "Second")
	})
	if err != nil {
		t.Fatal(err)
	}
	explicit, err := hostCall(t, pump, &m, "direct explicit", func() (module.DirectToolResult, error) {
		return host.DirectTool(ctx, module.DirectToolRequest{
			Client: clientA, SessionID: opened.ID, Name: "read",
			Args: directArgs(t, map[string]any{"path": "hello.txt"}),
		})
	})
	if err != nil || explicit.SessionID != opened.ID {
		t.Fatalf("explicit-session direct = %+v, %v", explicit, err)
	}
	if lastTrace(m.sessionByID(opened.ID)).Title != "read" {
		t.Fatal("explicit direct row did not land in the named tab")
	}
	for _, attempt := range []struct {
		client  module.ClientInfo
		session string
	}{
		{clientB, aDefault.ID},
		{clientA, localID},
		{clientA, "ses_invented"},
	} {
		_, err := hostCall(t, pump, &m, "direct foreign", func() (module.DirectToolResult, error) {
			return host.DirectTool(ctx, module.DirectToolRequest{
				Client: attempt.client, SessionID: attempt.session, Name: "read",
				Args: directArgs(t, map[string]any{"path": "hello.txt"}),
			})
		})
		if err == nil || err.Error() != "unknown session" {
			t.Fatalf("direct on %q err = %v, want unknown session", attempt.session, err)
		}
	}
	for _, name := range []string{"task", "question", "todowrite", "skill"} {
		_, err := hostCall(t, pump, &m, "direct forbidden", func() (module.DirectToolResult, error) {
			return host.DirectTool(ctx, module.DirectToolRequest{Client: clientA, Name: name, Args: directArgs(t, map[string]any{})})
		})
		if err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Fatalf("direct %s err = %v, want unknown tool", name, err)
		}
	}

	// Idle rest: FULL CONTROL stays declared, no tick armed.
	status := m.serverStatuses["testserver"]
	status.LastActivity = time.Now().Add(-2 * time.Minute)
	m.serverStatuses["testserver"] = status
	m.moduleHost.lastControlAt = time.Now().Add(-time.Minute)
	rows := m.serverStatusRows()
	if len(rows) != 1 || !strings.Contains(stripANSI(rows[0]), "FULL CONTROL") ||
		!strings.Contains(stripANSI(rows[0]), "idle") {
		t.Fatalf("idle row = %v, want FULL CONTROL declared while idle", rows)
	}
	if m.anyRunning() || m.serverNeedsTick() {
		t.Fatal("idle after direct calls still arms a tick")
	}
}

func indexOfSession(m Model, id string) int {
	for i := range m.sessions {
		if m.sessions[i].id == id {
			return i
		}
	}
	return 0
}

func TestModuleDirectAskApproveDenyCollide(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	m.permMode = permAsk
	m.serverStatuses = map[string]module.ServerStatus{
		"testserver": {
			Running: true, FullControl: true, Address: "127.0.0.1:9999", Clients: 1,
			IdleAfter: time.Minute, LastActivity: time.Now(),
		},
	}
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	aDefault, err := hostCall(t, pump, &m, "ensure A", func() (module.SessionInfo, error) {
		return host.EnsureClient(ctx, clientA)
	})
	if err != nil {
		t.Fatal(err)
	}

	type outcome struct {
		result module.DirectToolResult
		err    error
	}
	start := func(command string) chan outcome {
		ch := make(chan outcome, 1)
		go func() {
			result, err := host.DirectTool(ctx, module.DirectToolRequest{
				Client: clientA, Name: "shell",
				Args: directArgs(t, map[string]any{"command": command}),
			})
			ch <- outcome{result, err}
		}()
		return ch
	}

	// Approve: the panel opens, the row is executing and green
	// before approval, the strip names client + action.
	ch := start("echo approved-direct")
	m = pump.pumpUntil(t, m, "permission panel", func(m Model) bool { return m.permission != nil })
	tab := m.sessionByID(aDefault.ID)
	row := lastTrace(tab)
	if row.Role != "tool" || !row.executing || row.OriginClient != "ChatGPT" {
		t.Fatalf("row while asking = %+v, want executing green tool row", row)
	}
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "FULL CONTROL") ||
		!strings.Contains(strip, "ChatGPT") || !strings.Contains(strip, "Running shell") {
		t.Fatalf("strip while asking = %q, want FULL CONTROL + client + action", strip)
	}
	if glyph, green, show := m.tabIndicator(*tab); !show || !green || glyph == "●" {
		t.Fatalf("tab indicator while asking = %q green=%v show=%v, want green spinner", glyph, green, show)
	}
	var out outcome
	m = pump.pumpUntil(t, press(t, m, tea.KeyEnter), "approved direct done", func(Model) bool {
		select {
		case out = <-ch:
			return true
		default:
			return false
		}
	})
	if out.err != nil || out.result.IsError || !strings.Contains(out.result.Text, "approved-direct") {
		t.Fatalf("approved direct = %+v, %v", out.result, out.err)
	}
	if m.permission != nil || m.anyRunning() {
		t.Fatal("panel or ticks left armed after approval")
	}

	// Deny: Esc rejects, the command never runs.
	ch = start("echo denied-direct > denied.txt")
	m = pump.pumpUntil(t, m, "permission panel again", func(m Model) bool { return m.permission != nil })
	m = pump.pumpUntil(t, press(t, m, tea.KeyEscape), "denied direct done", func(Model) bool {
		select {
		case out = <-ch:
			return true
		default:
			return false
		}
	})
	if out.err != nil || !out.result.IsError || !strings.Contains(out.result.Text, "declined") {
		t.Fatalf("denied direct = %+v, %v, want declined error result", out.result, out.err)
	}
	if _, err := os.Stat(filepath.Join(m.cwd, "denied.txt")); !os.IsNotExist(err) {
		t.Fatal("denied direct command ran anyway")
	}

	// Collision: a panel already open rejects the direct ask
	// honestly instead of hanging.
	m.permission = newPermissionRequest("shell", "local command", nil)
	result, err := hostCall(t, pump, &m, "colliding direct", func() (module.DirectToolResult, error) {
		return host.DirectTool(ctx, module.DirectToolRequest{
			Client: clientA, Name: "shell",
			Args: directArgs(t, map[string]any{"command": "echo collide"}),
		})
	})
	m.permission = nil
	if err != nil || !result.IsError || !strings.Contains(result.Text, "another permission prompt is already open") {
		t.Fatalf("colliding direct = %+v, %v, want honest rejection", result, err)
	}
}

func TestModuleDirectFIFOWithTasks(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	m.permMode = permFull
	m.serverStatuses = map[string]module.ServerStatus{
		"testserver": {
			Running: true, FullControl: true, Address: "127.0.0.1:9999", Clients: 1,
			IdleAfter: time.Minute, LastActivity: time.Now(),
		},
	}
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	aDefault, err := hostCall(t, pump, &m, "ensure A", func() (module.SessionInfo, error) {
		return host.EnsureClient(ctx, clientA)
	})
	if err != nil {
		t.Fatal(err)
	}

	// A blocking task, then a direct call, then a second task:
	// strict arrival order across both kinds.
	first, err := hostCall(t, pump, &m, "first task", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: clientA, Prompt: "first task"})
	})
	if err != nil {
		t.Fatal(err)
	}
	m = pump.pumpUntil(t, m, "first request in flight", func(Model) bool {
		return len(fake.recordedModels()) == 1
	})
	type outcome struct {
		result module.DirectToolResult
		err    error
	}
	directCh := make(chan outcome, 1)
	go func() {
		result, err := host.DirectTool(ctx, module.DirectToolRequest{
			Client: clientA, Name: "write",
			Args: directArgs(t, map[string]any{"path": "fifo.txt", "content": "fifo\n"}),
		})
		directCh <- outcome{result, err}
	}()
	// Let the direct call queue (pump until it is in the FIFO).
	m = pump.pumpUntil(t, m, "direct queued", func(m Model) bool {
		return m.moduleHost != nil && len(m.moduleHost.directQueue) == 1
	})
	second, err := hostCall(t, pump, &m, "second task", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: clientA, Prompt: "second task"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := host.TaskStatus(second.ID); st.State != module.TaskQueued || st.QueuePosition != 2 {
		t.Fatalf("second task = %+v, want queued at position 2 behind the direct call", st)
	}
	if _, err := os.Stat(filepath.Join(m.cwd, "fifo.txt")); !os.IsNotExist(err) {
		t.Fatal("queued direct call ran before the blocking task finished")
	}
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "FULL CONTROL") ||
		!strings.Contains(strip, "queued: write: fifo.txt") {
		t.Fatalf("strip does not name the queued direct call: %q", strip)
	}
	fake.releaseFirst()
	var out outcome
	m = pump.pumpUntil(t, m, "direct and second done", func(Model) bool {
		select {
		case out = <-directCh:
		default:
		}
		st, _ := host.TaskStatus(second.ID)
		return out.result.Text != "" && st.Terminal()
	})
	if out.err != nil || out.result.IsError {
		t.Fatalf("direct after task = %+v, %v", out.result, out.err)
	}
	if st, _ := host.TaskStatus(first.ID); st.State != module.TaskDone {
		t.Fatalf("first task = %+v", st)
	}
	// Transcript order: first prompt, direct row, second prompt.
	tab := m.sessionByID(aDefault.ID)
	firstIdx, directIdx, secondIdx := -1, -1, -1
	for i, msg := range tab.messages {
		switch {
		case msg.Role == "user" && msg.Body == "first task":
			firstIdx = i
		case msg.Role == "tool" && msg.Title == "write":
			directIdx = i
		case msg.Role == "user" && msg.Body == "second task":
			secondIdx = i
		}
	}
	if !(firstIdx >= 0 && firstIdx < directIdx && directIdx < secondIdx) {
		t.Fatalf("order first=%d direct=%d second=%d, want FIFO arrival order", firstIdx, directIdx, secondIdx)
	}

	// A queued direct call cancelled by its client leaves a
	// green trace and never runs: a slow direct shell holds the
	// FIFO while the write queues behind it.
	slowCh := make(chan outcome, 1)
	go func() {
		result, err := host.DirectTool(ctx, module.DirectToolRequest{
			Client: clientA, Name: "shell",
			Args: directArgs(t, map[string]any{"command": "sleep 2; echo slow-done"}),
		})
		slowCh <- outcome{result, err}
	}()
	m = pump.pumpUntil(t, m, "slow direct active", func(m Model) bool {
		return m.moduleHost != nil && m.moduleHost.activeDirect != nil
	})
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelCh := make(chan outcome, 1)
	go func() {
		result, err := host.DirectTool(cancelCtx, module.DirectToolRequest{
			Client: clientA, Name: "write",
			Args: directArgs(t, map[string]any{"path": "never.txt", "content": "never\n"}),
		})
		cancelCh <- outcome{result, err}
	}()
	m = pump.pumpUntil(t, m, "direct queued for cancel", func(m Model) bool {
		return m.moduleHost != nil && len(m.moduleHost.directQueue) == 1
	})
	cancel()
	m = pump.pumpUntil(t, m, "cancelled direct answered", func(Model) bool {
		select {
		case out = <-cancelCh:
			return true
		default:
			return false
		}
	})
	if out.err == nil {
		t.Fatalf("cancelled queued direct err = nil, want context error (result %+v)", out.result)
	}
	if _, err := os.Stat(filepath.Join(m.cwd, "never.txt")); !os.IsNotExist(err) {
		t.Fatal("cancelled queued direct call ran anyway")
	}
	trace := lastTrace(m.sessionByID(aDefault.ID))
	if trace.Role != "system" || trace.OriginClient != "ChatGPT" ||
		!strings.Contains(trace.Body, "cancelled the queued direct call") {
		t.Fatalf("cancel trace = %+v, want green system row", trace)
	}
	m = pump.pumpUntil(t, m, "slow direct done", func(Model) bool {
		select {
		case out = <-slowCh:
			return true
		default:
			return false
		}
	})
	if out.err != nil || out.result.IsError || !strings.Contains(out.result.Text, "slow-done") {
		t.Fatalf("slow direct = %+v, %v", out.result, out.err)
	}
}

func TestModuleDirectDiffTruncated(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	m.permMode = permFull
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", Kind: "mcp"}
	var content strings.Builder
	for i := 0; i < 3000; i++ {
		content.WriteString("line of the big file\n")
	}
	result, err := hostCall(t, pump, &m, "big write", func() (module.DirectToolResult, error) {
		return host.DirectTool(context.Background(), module.DirectToolRequest{
			Client: clientA, Name: "write",
			Args: directArgs(t, map[string]any{"path": "big.txt", "content": content.String()}),
		})
	})
	if err != nil || result.IsError {
		t.Fatalf("big write = %+v, %v", result, err)
	}
	if lines := strings.Count(result.Diff, "\n"); lines > 2100 {
		t.Fatalf("diff lines = %d, want truncated to the tool-output limits", lines)
	}
	if !strings.Contains(result.Diff, "truncated") {
		t.Fatal("truncated diff does not announce the truncation")
	}
}
