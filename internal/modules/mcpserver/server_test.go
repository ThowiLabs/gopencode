package mcpserver

// Tests over real HTTP with a fake host: auth (header + query,
// 401 challenge), initialize/session handling, the async tool
// surface, two clients at once with FIFO queueing and task
// isolation, progress streaming, idle, and the secret store.
// No real model, key or account.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// fakeHost simulates the TUI host: a dedicated session per
// client and a FIFO task queue with one running task.
type fakeHost struct {
	mu       sync.Mutex
	sessions map[string]module.SessionInfo // client id -> session
	tasks    map[string]*module.TaskStatus
	queue    []string
	active   string
	seq      int
	activity []module.ActivityEvent
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		sessions: map[string]module.SessionInfo{},
		tasks:    map[string]*module.TaskStatus{},
	}
}

func (h *fakeHost) EnsureClient(ctx context.Context, client module.ClientInfo) (module.SessionInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if info, ok := h.sessions[client.ID]; ok {
		return info, nil
	}
	h.seq++
	info := module.SessionInfo{
		ID:         fmt.Sprintf("ses_client_%d", h.seq),
		Title:      client.Name,
		Directory:  "/work",
		Model:      "acme/acme-1",
		Mode:       "build",
		ClientID:   client.ID,
		ClientName: client.Name,
	}
	h.sessions[client.ID] = info
	return info, nil
}

func (h *fakeHost) StartTask(ctx context.Context, req module.TaskRequest) (module.TaskHandle, error) {
	info, err := h.EnsureClient(ctx, req.Client)
	if err != nil {
		return module.TaskHandle{}, err
	}
	if req.SessionID != "" && req.SessionID != info.ID {
		return module.TaskHandle{}, fmt.Errorf("session %q does not belong to this client", req.SessionID)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	id := fmt.Sprintf("task_%032d", h.seq)
	st := &module.TaskStatus{
		ID:        id,
		ClientID:  req.Client.ID,
		SessionID: info.ID,
		Prompt:    req.Prompt,
		CreatedAt: time.Now(),
	}
	if h.active == "" {
		st.State = module.TaskRunning
		st.StartedAt = time.Now()
		h.active = id
	} else {
		st.State = module.TaskQueued
		h.queue = append(h.queue, id)
		st.QueuePosition = len(h.queue)
	}
	h.tasks[id] = st
	return module.TaskHandle{ID: id, SessionID: info.ID, State: st.State}, nil
}

func (h *fakeHost) snapshotLocked(id string) (module.TaskStatus, bool) {
	st, ok := h.tasks[id]
	if !ok {
		return module.TaskStatus{}, false
	}
	out := *st
	out.QueuePosition = 0
	for i, qid := range h.queue {
		if qid == id {
			out.QueuePosition = i + 1
		}
	}
	return out, true
}

func (h *fakeHost) TaskStatus(id string) (module.TaskStatus, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.snapshotLocked(id)
}

func (h *fakeHost) WaitTask(ctx context.Context, id string, timeout time.Duration) (module.TaskStatus, bool) {
	deadline := time.Now().Add(timeout)
	for {
		st, ok := h.TaskStatus(id)
		if !ok || st.Terminal() || time.Now().After(deadline) || ctx.Err() != nil {
			return st, ok
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *fakeHost) CancelTask(ctx context.Context, id string) (module.TaskStatus, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.tasks[id]
	if !ok {
		return module.TaskStatus{}, false, nil
	}
	if !st.Terminal() {
		st.State = module.TaskCancelled
		st.FinishedAt = time.Now()
		h.promoteLocked(id)
	}
	out, _ := h.snapshotLocked(id)
	return out, true, nil
}

// complete finishes the running task and promotes the queue head.
func (h *fakeHost) complete(id, result string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.tasks[id]
	st.State = module.TaskDone
	st.Result = result
	st.FinishedAt = time.Now()
	h.promoteLocked(id)
}

func (h *fakeHost) promoteLocked(finished string) {
	if h.active == finished {
		h.active = ""
	}
	for i, qid := range h.queue {
		if qid == finished {
			h.queue = append(h.queue[:i], h.queue[i+1:]...)
			break
		}
	}
	if h.active == "" && len(h.queue) > 0 {
		next := h.queue[0]
		h.queue = h.queue[1:]
		h.tasks[next].State = module.TaskRunning
		h.tasks[next].StartedAt = time.Now()
		h.active = next
	}
}

func (h *fakeHost) listSessionsLocked() []module.SessionInfo {
	out := []module.SessionInfo{{ID: "ses_local", Title: "Local", Directory: "/work", Model: "acme/acme-1", Mode: "build", Active: true}}
	for _, info := range h.sessions {
		out = append(out, info)
	}
	return out
}

func (h *fakeHost) ListSessions() []module.SessionInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.listSessionsLocked()
}

func (h *fakeHost) Status() module.HostStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	active := 0
	if h.active != "" {
		active = 1
	}
	return module.HostStatus{
		WorkingDir:     "/work",
		Model:          "acme/acme-1",
		Provider:       "acme",
		PermissionMode: "prompt",
		ActiveTasks:    active,
		QueuedTasks:    len(h.queue),
		Sessions:       h.listSessionsLocked(),
	}
}

func (h *fakeHost) Consent(ctx context.Context, req module.ConsentRequest) (bool, error) {
	return false, fmt.Errorf("not available")
}

func (h *fakeHost) Activity(ev module.ActivityEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.activity = append(h.activity, ev)
}

func (h *fakeHost) activities() []module.ActivityEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]module.ActivityEvent(nil), h.activity...)
}

// --- test client -------------------------------------------------------------

type rpcClient struct {
	t         *testing.T
	base      string
	token     string
	sessionID string
	nextID    int
}

func (c *rpcClient) post(body string, headerToken bool, extraHeaders map[string]string) (*http.Response, []byte) {
	c.t.Helper()
	url := c.base
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if headerToken && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, data
}

func (c *rpcClient) call(method string, params any) map[string]any {
	c.t.Helper()
	c.nextID++
	payload := map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method}
	if params != nil {
		payload["params"] = params
	}
	body, _ := json.Marshal(payload)
	resp, data := c.post(string(body), true, nil)
	if resp.StatusCode != http.StatusOK {
		c.t.Fatalf("%s: HTTP %d: %s", method, resp.StatusCode, data)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		c.t.Fatalf("%s: bad JSON %q: %v", method, data, err)
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.sessionID = sid
	}
	return out
}

func (c *rpcClient) initialize(name, version string) map[string]any {
	c.t.Helper()
	out := c.call("initialize", map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": name, "version": "1.0"},
	})
	// notifications/initialized: 202, no body.
	resp, _ := c.post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, true, nil)
	if resp.StatusCode != http.StatusAccepted {
		c.t.Fatalf("notifications/initialized: HTTP %d, want 202", resp.StatusCode)
	}
	return out
}

func (c *rpcClient) tool(name string, args map[string]any) map[string]any {
	c.t.Helper()
	out := c.call("tools/call", map[string]any{"name": name, "arguments": args})
	result, ok := out["result"].(map[string]any)
	if !ok {
		c.t.Fatalf("tools/call %s: no result in %v", name, out)
	}
	return result
}

func toolJSON(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	if result["isError"] == true {
		t.Fatalf("tool error: %v", result["content"])
	}
	structured, ok := result["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("no structuredContent in %v", result)
	}
	return structured
}

func startTestModule(t *testing.T, settings string) (*Module, *fakeHost, module.ServerInfo, string) {
	t.Helper()
	dir := t.TempDir()
	if settings != "" {
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	host := newFakeHost()
	mod := &Module{}
	info, err := mod.Start(host, module.StartOptions{ConfigDir: dir, WorkingDir: "/work", AppVersion: "dev-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mod.Stop(context.Background()) })
	// The token from the secrets file, as the dialog would show.
	store, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return mod, host, info, store.Token()
}

func TestMCPServerAuthAndHandshake(t *testing.T) {
	_, _, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	anon := &rpcClient{t: t, base: info.URL}

	// No credential: 401 + WWW-Authenticate challenge.
	resp, _ := anon.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, false, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: HTTP %d, want 401", resp.StatusCode)
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	if !strings.Contains(challenge, "Bearer") || !strings.Contains(challenge, "resource_metadata=") {
		t.Fatalf("WWW-Authenticate = %q, want Bearer challenge with resource_metadata", challenge)
	}
	// Wrong token: also 401.
	wrong := &rpcClient{t: t, base: info.URL, token: "wrong-token"}
	resp, _ = wrong.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token: HTTP %d, want 401", resp.StatusCode)
	}
	// GET: 405 with Allow: POST.
	req, _ := http.NewRequest("GET", info.URL+"?token="+token, nil)
	getResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed || getResp.Header.Get("Allow") != "POST" {
		t.Fatalf("GET: HTTP %d Allow=%q, want 405/POST", getResp.StatusCode, getResp.Header.Get("Allow"))
	}
	// Foreign Origin with a valid token reaches the handler:
	// connector traffic carries a foreign Origin and the token
	// is the credential.
	foreign := &rpcClient{t: t, base: info.URL, token: token}
	resp, _ = foreign.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, map[string]string{"Origin": "https://claude.ai"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("foreign origin: HTTP %d, want 200", resp.StatusCode)
	}
	// Foreign Host: 403 (DNS-rebinding guard), even with the
	// token.
	hostReq, _ := http.NewRequest("POST", info.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	hostReq.Host = "evil.example"
	hostReq.Header.Set("Content-Type", "application/json")
	hostReq.Header.Set("Authorization", "Bearer "+token)
	hostResp, err := http.DefaultClient.Do(hostReq)
	if err != nil {
		t.Fatal(err)
	}
	hostResp.Body.Close()
	if hostResp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign host: HTTP %d, want 403", hostResp.StatusCode)
	}

	// Header token + initialize negotiates the requested legacy
	// revision and issues a session id.
	cl := &rpcClient{t: t, base: info.URL, token: token}
	out := cl.initialize("ChatGPT", "2025-03-26")
	result := out["result"].(map[string]any)
	if result["protocolVersion"] != "2025-03-26" {
		t.Fatalf("protocolVersion = %v, want negotiated 2025-03-26", result["protocolVersion"])
	}
	if cl.sessionID == "" {
		t.Fatal("initialize issued no Mcp-Session-Id")
	}
	if info := result["serverInfo"].(map[string]any); info["name"] != "gopencode" {
		t.Fatalf("serverInfo = %v", info)
	}
	// Unknown session id: 404 so the client re-initializes.
	cl.sessionID = "deadbeef"
	resp, _ = cl.post(`{"jsonrpc":"2.0","id":9,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session: HTTP %d, want 404", resp.StatusCode)
	}

	// Query token works too (the ?token= URL form).
	q := &rpcClient{t: t, base: info.URL + "?token=" + token}
	out = q.call("ping", nil)
	if _, ok := out["result"]; !ok {
		t.Fatalf("ping via ?token= = %v", out)
	}
}

func TestMCPServerMultiClientTools(t *testing.T) {
	mod, host, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	_ = mod
	a := &rpcClient{t: t, base: info.URL, token: token}
	b := &rpcClient{t: t, base: info.URL + "?token=" + token}
	a.initialize("ChatGPT", "2025-11-25")
	b.initialize("Claude Code", "2025-06-18")
	if a.sessionID == "" || b.sessionID == "" || a.sessionID == b.sessionID {
		t.Fatalf("session ids %q / %q, want two distinct", a.sessionID, b.sessionID)
	}

	// tools/list: the five tools with annotations.
	out := a.call("tools/list", nil)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 5 {
		t.Fatalf("tools/list = %d tools, want 5", len(tools))
	}
	byName := map[string]map[string]any{}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		byName[tool["name"].(string)] = tool
	}
	if byName["start_task"]["annotations"].(map[string]any)["destructiveHint"] != true {
		t.Fatal("start_task lacks destructiveHint")
	}
	if byName["get_task"]["annotations"].(map[string]any)["readOnlyHint"] != true {
		t.Fatal("get_task lacks readOnlyHint")
	}
	for _, name := range []string{"start_task", "get_task", "cancel_task", "get_status", "list_sessions"} {
		if byName[name]["title"] == nil || byName[name]["inputSchema"] == nil {
			t.Fatalf("tool %s lacks title/schema", name)
		}
	}

	// A starts (running), B queues behind it: FIFO, no busy error.
	startA := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "first task"}))
	startB := toolJSON(t, b.tool("start_task", map[string]any{"prompt": "second task"}))
	if startA["state"] != "running" || startB["state"] != "queued" {
		t.Fatalf("states A=%v B=%v, want running/queued", startA["state"], startB["state"])
	}
	if startA["session_id"] == startB["session_id"] {
		t.Fatal("both clients share a session, want dedicated tabs")
	}
	taskA := startA["task_id"].(string)
	taskB := startB["task_id"].(string)

	// Isolation: B cannot see or cancel A's task, and vice versa.
	if res := b.tool("get_task", map[string]any{"task_id": taskA, "wait_seconds": 0}); res["isError"] != true {
		t.Fatalf("B polling A's task = %v, want tool error", res)
	}
	if res := b.tool("cancel_task", map[string]any{"task_id": taskA}); res["isError"] != true {
		t.Fatalf("B cancelling A's task = %v, want tool error", res)
	}
	// B's own poll reports the queue position.
	pollB := toolJSON(t, b.tool("get_task", map[string]any{"task_id": taskB, "wait_seconds": 0}))
	if pollB["state"] != "queued" || pollB["queue_position"] != float64(1) {
		t.Fatalf("B poll = %v, want queued at position 1", pollB)
	}

	// get_status and list_sessions reflect both clients.
	status := toolJSON(t, a.tool("get_status", map[string]any{}))
	clients := status["clients"].([]any)
	if len(clients) != 2 {
		t.Fatalf("get_status clients = %v, want both", clients)
	}
	if status["permission_mode"] != "prompt" || status["working_dir"] != "/work" {
		t.Fatalf("get_status = %v", status)
	}
	sessions := toolJSON(t, b.tool("list_sessions", map[string]any{}))
	if got := len(sessions["sessions"].([]any)); got != 3 {
		t.Fatalf("list_sessions = %d sessions, want local + 2 clients", got)
	}
	if got := len(sessions["clients"].([]any)); got != 2 {
		t.Fatalf("list_sessions clients = %d, want 2", got)
	}

	// Complete A: B promotes and completes after, in order.
	host.complete(taskA, "answer one")
	doneA := toolJSON(t, a.tool("get_task", map[string]any{"task_id": taskA, "wait_seconds": 5}))
	if doneA["state"] != "done" || doneA["result"] != "answer one" {
		t.Fatalf("A done = %v", doneA)
	}
	pollB = toolJSON(t, b.tool("get_task", map[string]any{"task_id": taskB, "wait_seconds": 0}))
	if pollB["state"] != "running" {
		t.Fatalf("B after A done = %v, want running", pollB)
	}
	// Long-poll with a progress token streams SSE progress and
	// the final response on the same stream.
	go func() {
		time.Sleep(300 * time.Millisecond)
		host.complete(taskB, "answer two")
	}()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"get_task","arguments":{"task_id":%q,"wait_seconds":10},"_meta":{"progressToken":"tok-1"}}}`, taskB)
	resp, data := b.post(body, false, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("progress call: HTTP %d CT %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(data), "notifications/progress") || !strings.Contains(string(data), "answer two") {
		t.Fatalf("progress stream missing progress/result:\n%s", data)
	}

	// Cancel: a fresh task cancelled by its owner.
	startC := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "third task"}))
	cancelled := toolJSON(t, a.tool("cancel_task", map[string]any{"task_id": startC["task_id"]}))
	if cancelled["state"] != "cancelled" {
		t.Fatalf("cancelled = %v", cancelled)
	}
	// Unknown tool and bad arguments are tool errors, not 500s.
	if res := a.tool("nope", map[string]any{}); res["isError"] != true {
		t.Fatalf("unknown tool = %v", res)
	}
	if res := a.tool("start_task", map[string]any{"prompt": "  "}); res["isError"] != true {
		t.Fatalf("empty prompt = %v", res)
	}
	if res := a.tool("start_task", map[string]any{"prompt": "x", "bogus": 1}); res["isError"] != true {
		t.Fatalf("unknown argument = %v", res)
	}
}

func TestMCPServerIdleAndCommands(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":1,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	host := newFakeHost()
	mod := &Module{}
	opts := module.StartOptions{ConfigDir: dir, WorkingDir: "/work", AppVersion: "dev-test"}

	// /start-mcp: dialog with the copyable token URL.
	res, err := mod.RunCommand(context.Background(), host, opts, "start-mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Dialog == nil || !strings.Contains(res.Dialog.CopyText, "?token=") {
		t.Fatalf("start dialog = %+v, want token URL to copy", res.Dialog)
	}
	if res.Status == nil || !res.Status.Running || res.Status.Idle {
		t.Fatalf("start status = %+v, want running, not idle", res.Status)
	}
	// The transcript message never carries the token.
	if strings.Contains(res.Message, "token=") {
		t.Fatalf("start message leaks the token: %q", res.Message)
	}
	tokenURL := res.Dialog.CopyText
	token := strings.Split(tokenURL, "?token=")[1]

	// Idle after idleSeconds with no requests; a request wakes it.
	deadline := time.Now().Add(5 * time.Second)
	for !mod.Status().Idle {
		if time.Now().After(deadline) {
			t.Fatal("server never went idle")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cl := &rpcClient{t: t, base: res.Status.URL, token: token}
	cl.call("ping", nil)
	if mod.Status().Idle {
		t.Fatal("authenticated request did not wake the server from idle")
	}

	// Rotation invalidates the old token at once.
	res, err = mod.RunCommand(context.Background(), host, opts, "start-mcp", []string{"--rotate-token"})
	if err != nil {
		t.Fatal(err)
	}
	newToken := strings.Split(res.Dialog.CopyText, "?token=")[1]
	if newToken == token {
		t.Fatal("rotation kept the same token")
	}
	resp, _ := cl.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old token after rotation: HTTP %d, want 401", resp.StatusCode)
	}
	cl.token = newToken
	cl.call("ping", nil)

	// Unknown arguments are refused; /stop-mcp stops.
	if _, err := mod.RunCommand(context.Background(), host, opts, "start-mcp", []string{"--bogus"}); err == nil {
		t.Fatal("unknown /start-mcp argument accepted")
	}
	res, err = mod.RunCommand(context.Background(), host, opts, "stop-mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status == nil || res.Status.Running || mod.Status().Running {
		t.Fatalf("after stop: status=%+v module=%+v", res.Status, mod.Status())
	}
	// Stop is idempotent.
	if _, err := mod.RunCommand(context.Background(), host, opts, "stop-mcp", nil); err != nil {
		t.Fatalf("second stop: %v", err)
	}
}

func TestMCPServerConfigAndStore(t *testing.T) {
	// Absent settings: defaults (tunnel on).
	cfg, err := loadConfig(t.TempDir())
	if err != nil || cfg.Port != defaultPort || cfg.IdleAfter != defaultIdleSeconds*time.Second || !cfg.Tunnel {
		t.Fatalf("default config = %+v, %v", cfg, err)
	}
	// Tunnel can be switched off.
	dir0 := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir0, "settings.json"), []byte(`{"mcpServer":{"tunnel":false}}`), 0o644)
	cfg, err = loadConfig(dir0)
	if err != nil || cfg.Tunnel {
		t.Fatalf("tunnel:false config = %+v, %v", cfg, err)
	}
	// Legacy settings without mcpServer: defaults.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"permissionsMode":"prompt"}`), 0o644)
	cfg, err = loadConfig(dir)
	if err != nil || cfg.Port != defaultPort {
		t.Fatalf("legacy config = %+v, %v", cfg, err)
	}
	// Invalid values fail loud.
	_ = os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"mcpServer":{"port":70000}}`), 0o644)
	if _, err := loadConfig(dir); err == nil {
		t.Fatal("port 70000 accepted")
	}
	_ = os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"mcpServer":{"idleSeconds":-5}}`), 0o644)
	if _, err := loadConfig(dir); err == nil {
		t.Fatal("idleSeconds -5 accepted")
	}

	// Store: minted token persists, file is 0600, unknown keys
	// survive, rotation changes the token.
	storeDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(storeDir, secretsFile),
		[]byte(`{"futureOAuth":{"clients":[]}}`), 0o644)
	store, err := openStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	token := store.Token()
	if len(token) < 32 {
		t.Fatalf("token %q too short", token)
	}
	fi, err := os.Stat(filepath.Join(storeDir, secretsFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("secrets mode = %o, want 600", fi.Mode().Perm())
	}
	again, err := openStore(storeDir)
	if err != nil || again.Token() != token {
		t.Fatalf("reopened token differs: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(storeDir, secretsFile))
	if !strings.Contains(string(data), "futureOAuth") {
		t.Fatal("unknown secrets keys were dropped")
	}
	if !store.Check(token) || store.Check("nope") || store.Check("") {
		t.Fatal("Check misbehaves")
	}
	rotated, err := store.Rotate()
	if err != nil || rotated == token || store.Check(token) || !store.Check(rotated) {
		t.Fatalf("rotate: %v", err)
	}
	// Damaged secrets fail loud instead of minting over them.
	_ = os.WriteFile(filepath.Join(storeDir, secretsFile), []byte(`{broken`), 0o600)
	if _, err := openStore(storeDir); err == nil {
		t.Fatal("damaged secrets file accepted")
	}
}

// TestMCPServerTunnelPublicURL runs the module against the fake
// share server: the public URL lands in Status and in the
// /start-mcp dialog's Copy text, and a real MCP client reaches
// the server through the fake public endpoint.
func TestMCPServerTunnelPublicURL(t *testing.T) {
	fake := newFakeFRPServer(t, "")
	defer fake.Close()
	prevReq, prevDial := tunnelRequestImpl, tunnelDialImpl
	tunnelRequestImpl = func(ctx context.Context) (tunnelServer, error) {
		return tunnelServer{Host: "127.0.0.1", Port: fake.ln.Addr().(*net.TCPAddr).Port}, nil
	}
	tunnelDialImpl = func(ctx context.Context, srv tunnelServer) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", fake.addr())
	}
	t.Cleanup(func() { tunnelRequestImpl, tunnelDialImpl = prevReq, prevDial })

	mod, host, _, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60}}`)
	wantURL := fake.url + "/mcp"
	wantTokenURL := wantURL + "?token=" + token
	var st module.ServerStatus
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st = mod.Status()
		if st.PublicURL == wantURL {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st.PublicURL != wantURL {
		t.Fatalf("public URL = %q, want %q (message %q)", st.PublicURL, wantURL, st.Message)
	}
	if st.PublicTokenURL != wantTokenURL {
		t.Fatalf("public token URL = %q, want %q", st.PublicTokenURL, wantTokenURL)
	}
	if st.Message != "" {
		t.Fatalf("status message = %q, want empty with the tunnel up", st.Message)
	}

	// The tunnel-up activity carries a replacement dialog for
	// the /start-mcp dialog that is already open.
	foundDialog := false
	for _, ev := range host.activities() {
		if ev.Kind == module.ActivityTunnel && ev.Dialog != nil && ev.Dialog.CopyText == wantTokenURL {
			foundDialog = true
		}
	}
	if !foundDialog {
		t.Fatalf("no tunnel activity with the public-URL dialog; events: %+v", host.activities())
	}

	// The /start-mcp dialog copies the PUBLIC token URL.
	res, err := mod.RunCommand(context.Background(), host,
		module.StartOptions{ConfigDir: t.TempDir(), WorkingDir: "/work", AppVersion: "dev-test"},
		"start-mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Dialog == nil || res.Dialog.CopyText != wantTokenURL {
		t.Fatalf("dialog copy text = %v, want %q", res.Dialog, wantTokenURL)
	}
	joined := strings.Join(res.Dialog.Lines, "\n")
	if !strings.Contains(joined, wantTokenURL) {
		t.Fatalf("dialog lines do not show the public URL:\n%s", joined)
	}

	// A client through the fake public endpoint: initialize
	// and get_status report the public URL.
	public := &rpcClient{t: t, base: "http://" + fake.vhostLn.Addr().String() + "/mcp", token: token}
	out := public.initialize("ClaudeWeb", "2025-03-26")
	if _, ok := out["result"]; !ok {
		t.Fatalf("initialize through tunnel = %v", out)
	}
	status := toolJSON(t, public.tool("get_status", nil))
	if status["public_url"] != wantURL {
		t.Fatalf("get_status public_url = %v, want %q", status["public_url"], wantURL)
	}
	if status["tunnel"] != "up" {
		t.Fatalf("get_status tunnel = %v, want up", status["tunnel"])
	}

	// Through the real tunnel the Host is the public host, not
	// loopback: the guard accepts exactly that host, and the
	// 401 challenge names the https metadata URL.
	publicHost := strings.TrimPrefix(fake.url, "https://")
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"ClaudeWeb","version":"1.0"}}}`
	req, _ := http.NewRequest("POST", st.URL, strings.NewReader(initBody))
	req.Host = publicHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize with tunnel Host: HTTP %d, want 200", resp.StatusCode)
	}
	req, _ = http.NewRequest("POST", st.URL, strings.NewReader(initBody))
	req.Host = publicHost
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token with tunnel Host: HTTP %d, want 401", resp.StatusCode)
	}
	if challenge := resp.Header.Get("WWW-Authenticate"); !strings.Contains(challenge, "https://"+publicHost+"/.well-known/oauth-protected-resource/mcp") {
		t.Fatalf("challenge = %q, want https metadata on the tunnel host", challenge)
	}
}

// TestMCPServerTunnelFailureStaysLocal: a dead tunnel endpoint
// never stops the local server — it keeps listening and says
// the tunnel failed.
func TestMCPServerTunnelFailureStaysLocal(t *testing.T) {
	prevReq := tunnelRequestImpl
	tunnelRequestImpl = func(ctx context.Context) (tunnelServer, error) {
		return tunnelServer{}, fmt.Errorf("no network")
	}
	t.Cleanup(func() { tunnelRequestImpl = prevReq })

	mod, _, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60}}`)
	cl := &rpcClient{t: t, base: info.URL, token: token}
	if out := cl.call("ping", nil); out["result"] == nil {
		t.Fatalf("local ping with a dead tunnel = %v", out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := mod.Status()
		if st.PublicURL == "" && strings.Contains(st.Message, "tunnel") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v, want no public URL and a tunnel failure message", st)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
