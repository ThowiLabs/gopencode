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

	"github.com/ThowiLabs/gopencode/internal/gradio"
	"github.com/ThowiLabs/gopencode/internal/gradio/fakefrp"
	"github.com/ThowiLabs/gopencode/internal/module"
)

// fakeHost simulates the TUI host: a default session per client
// plus extra tabs the client opens, no session-ownership
// restriction on controls or explicit-session work (any open
// tab, the local one included; only a missing id is "unknown
// session"), a model catalog, and a FIFO task queue with one
// running task.
type fakeHost struct {
	mu       sync.Mutex
	byID     map[string]module.SessionInfo // session id -> info (local included)
	order    []string                      // session ids, local first
	defaults map[string]string             // client id -> default session id
	tasks    map[string]*module.TaskStatus
	queue    []string
	active   string
	seq      int
	activity []module.ActivityEvent
	// directCalls records every direct call.
	directCalls []module.DirectToolRequest
	// shareDir is where ShareFile reads snapshots from (a
	// test temp dir); shareCalls records every share.
	shareDir   string
	shareCalls []module.ShareFileRequest
	// uploadDir is where RequestUpload resolves
	// destinations (a test temp dir); uploadCalls records
	// every request. The temp dir stands in for the real
	// host's cwd: the fake resolves the path under it with
	// the same basic confinement (no traversal out).
	uploadDir   string
	uploadCalls []module.RequestUploadRequest
	// moduleTools are the module tools the host offers (the
	// tunnels module's, in the real host); moduleCalls
	// records every dispatch through CallModuleTool.
	moduleTools []module.ModuleToolDef
	moduleCalls []module.ModuleToolRequest
}

var fakeModels = []module.SelectableModel{
	{ID: "acme/acme-1", Provider: "acme"},
	{ID: "acme/acme-2", Provider: "acme"},
	{ID: "beta/beta-1", Provider: "beta"},
}

func newFakeHost() *fakeHost {
	local := module.SessionInfo{ID: "ses_local", Title: "Local", Directory: "/work", Model: "acme/acme-1", Mode: "build", Active: true}
	return &fakeHost{
		byID:     map[string]module.SessionInfo{local.ID: local},
		order:    []string{local.ID},
		defaults: map[string]string{},
		tasks:    map[string]*module.TaskStatus{},
	}
}

// createLocked adds one tab for the client; the caller holds mu.
func (h *fakeHost) createLocked(client module.ClientInfo, title string) module.SessionInfo {
	h.seq++
	if title == "" {
		title = client.Name
	}
	info := module.SessionInfo{
		ID:         fmt.Sprintf("ses_client_%d", h.seq),
		Title:      title,
		Directory:  "/work",
		Model:      "acme/acme-1",
		Mode:       "build",
		ClientID:   client.ID,
		ClientName: client.Name,
	}
	h.byID[info.ID] = info
	h.order = append(h.order, info.ID)
	return info
}

// ownedLocked resolves the client's own session (its default
// tab bookkeeping); foreign, local and unknown ids are the
// same miss. The caller holds mu.
func (h *fakeHost) ownedLocked(client module.ClientInfo, sessionID string) (module.SessionInfo, bool) {
	info, ok := h.byID[sessionID]
	if !ok || info.ClientID == "" || info.ClientID != client.ID {
		return module.SessionInfo{}, false
	}
	return info, true
}

// targetLocked resolves any open session a client named to act
// in — its own, another client's, or the local one: full
// access has no ownership restriction, only a missing id
// misses. The caller holds mu.
func (h *fakeHost) targetLocked(sessionID string) (module.SessionInfo, bool) {
	info, ok := h.byID[sessionID]
	return info, ok
}

func (h *fakeHost) EnsureClient(ctx context.Context, client module.ClientInfo) (module.SessionInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id, ok := h.defaults[client.ID]; ok {
		if info, ok := h.ownedLocked(client, id); ok {
			return info, nil
		}
		delete(h.defaults, client.ID)
	}
	info := h.createLocked(client, "")
	h.defaults[client.ID] = info.ID
	return info, nil
}

func (h *fakeHost) OpenSession(ctx context.Context, client module.ClientInfo, title string) (module.SessionInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.createLocked(client, title), nil
}

func (h *fakeHost) CloseSession(ctx context.Context, client module.ClientInfo, sessionID string) (module.SessionInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	info, ok := h.targetLocked(sessionID)
	if !ok {
		return module.SessionInfo{}, fmt.Errorf("unknown session")
	}
	delete(h.byID, sessionID)
	for i, id := range h.order {
		if id == sessionID {
			h.order = append(h.order[:i], h.order[i+1:]...)
			break
		}
	}
	for owner, def := range h.defaults {
		if def == sessionID {
			delete(h.defaults, owner)
		}
	}
	// The tab's tasks end with it, like closeSession.
	for _, st := range h.tasks {
		if st.SessionID == sessionID && !st.Terminal() {
			st.State = module.TaskCancelled
			st.FinishedAt = time.Now()
			h.promoteLocked(st.ID)
		}
	}
	return info, nil
}

func (h *fakeHost) RenameSession(ctx context.Context, client module.ClientInfo, sessionID, title string) (module.SessionInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	info, ok := h.targetLocked(sessionID)
	if !ok {
		return module.SessionInfo{}, fmt.Errorf("unknown session")
	}
	if strings.TrimSpace(title) == "" {
		return module.SessionInfo{}, fmt.Errorf("title is required")
	}
	info.Title = title
	h.byID[sessionID] = info
	return info, nil
}

func (h *fakeHost) SetModel(ctx context.Context, client module.ClientInfo, sessionID, modelID string) (module.SessionInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	info, ok := h.targetLocked(sessionID)
	if !ok {
		return module.SessionInfo{}, fmt.Errorf("unknown session")
	}
	valid := make([]string, 0, len(fakeModels))
	found := false
	for _, model := range fakeModels {
		valid = append(valid, model.ID)
		if model.ID == modelID {
			found = true
		}
	}
	if !found {
		return module.SessionInfo{}, fmt.Errorf("unknown model %q; valid models: %s", modelID, strings.Join(valid, ", "))
	}
	info.Model = modelID
	h.byID[sessionID] = info
	return info, nil
}

func (h *fakeHost) ListModels(ctx context.Context, client module.ClientInfo) (module.ModelCatalog, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	catalog := module.ModelCatalog{Models: append([]module.SelectableModel(nil), fakeModels...)}
	for _, id := range h.order {
		catalog.Sessions = append(catalog.Sessions, h.byID[id])
	}
	return catalog, nil
}

func (h *fakeHost) StartTask(ctx context.Context, req module.TaskRequest) (module.TaskHandle, error) {
	var info module.SessionInfo
	if req.SessionID != "" {
		h.mu.Lock()
		owned, ok := h.targetLocked(req.SessionID)
		h.mu.Unlock()
		if !ok {
			return module.TaskHandle{}, fmt.Errorf("unknown session")
		}
		info = owned
	} else {
		var err error
		info, err = h.EnsureClient(ctx, req.Client)
		if err != nil {
			return module.TaskHandle{}, err
		}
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
	out := make([]module.SessionInfo, 0, len(h.order))
	for _, id := range h.order {
		out = append(out, h.byID[id])
	}
	return out
}

func (h *fakeHost) ListSessions(client module.ClientInfo) []module.SessionInfo {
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

// DirectTools mirrors the host's bounded direct surface (the
// real derivation from the agent declarations is tested in the
// TUI package).
func (h *fakeHost) DirectTools() []module.DirectToolDef {
	schema := func(s string) json.RawMessage { return json.RawMessage(s) }
	return []module.DirectToolDef{
		{Name: "read", Description: "Read a file.", InputSchema: schema(`{"type":"object","properties":{"path":{"type":"string"},"session_id":{"type":"string"}},"required":["path"]}`), ReadOnly: true},
		{Name: "shell", Description: "Run a command.", InputSchema: schema(`{"type":"object","properties":{"command":{"type":"string"},"background":{"type":"boolean"},"session_id":{"type":"string"}},"required":["command"]}`), Destructive: true, OpenWorld: true},
		{Name: "write", Description: "Write a file.", InputSchema: schema(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"session_id":{"type":"string"}},"required":["path","content"]}`), Destructive: true},
		{Name: "edit", Description: "Edit a file.", InputSchema: schema(`{"type":"object","properties":{"path":{"type":"string"},"session_id":{"type":"string"}},"required":["path"]}`), Destructive: true},
		{Name: "glob", Description: "Glob files.", InputSchema: schema(`{"type":"object","properties":{"pattern":{"type":"string"},"session_id":{"type":"string"}},"required":["pattern"]}`), ReadOnly: true},
		{Name: "grep", Description: "Grep files.", InputSchema: schema(`{"type":"object","properties":{"pattern":{"type":"string"},"session_id":{"type":"string"}},"required":["pattern"]}`), ReadOnly: true},
		{Name: "list", Description: "List a directory.", InputSchema: schema(`{"type":"object","properties":{"path":{"type":"string"},"session_id":{"type":"string"}}}`), ReadOnly: true},
		{Name: "apply_patch", Description: "Apply a patch.", InputSchema: schema(`{"type":"object","properties":{"patchText":{"type":"string"},"session_id":{"type":"string"}},"required":["patchText"]}`), Destructive: true},
		{Name: "webfetch", Description: "Fetch a URL.", InputSchema: schema(`{"type":"object","properties":{"url":{"type":"string"},"session_id":{"type":"string"}},"required":["url"]}`), ReadOnly: true, OpenWorld: true},
		{Name: "websearch", Description: "Search the web.", InputSchema: schema(`{"type":"object","properties":{"query":{"type":"string"},"session_id":{"type":"string"}},"required":["query"]}`), ReadOnly: true, OpenWorld: true},
	}
}

// DirectTool records the call and answers canned output, with
// the same no-restriction rule as the real host (any open
// session; only a missing id is "unknown session"). A path
// naming .env
// answers a denial, like the real deny rules.
func (h *fakeHost) DirectTool(ctx context.Context, req module.DirectToolRequest) (module.DirectToolResult, error) {
	var info module.SessionInfo
	if req.SessionID != "" {
		h.mu.Lock()
		owned, ok := h.targetLocked(req.SessionID)
		h.mu.Unlock()
		if !ok {
			return module.DirectToolResult{}, fmt.Errorf("unknown session")
		}
		info = owned
	} else {
		var err error
		info, err = h.EnsureClient(ctx, req.Client)
		if err != nil {
			return module.DirectToolResult{}, err
		}
	}
	h.mu.Lock()
	h.directCalls = append(h.directCalls, req)
	h.mu.Unlock()
	if strings.Contains(string(req.Args), ".env") {
		return module.DirectToolResult{
			SessionID: info.ID,
			Text:      "permission denied: read .env (sensitive file (.env / private key))",
			IsError:   true,
		}, nil
	}
	result := module.DirectToolResult{
		SessionID: info.ID,
		Text:      "direct " + req.Name + " " + string(req.Args),
	}
	if req.Name == "write" || req.Name == "edit" || req.Name == "apply_patch" {
		result.Diff = "--- a/file\n+++ b/file\n@@ -1 +1 @@\n-old\n+new\n"
	}
	return result, nil
}

// ShareFile mirrors the real host's contract at the level the
// module can observe: any open session accepted (only a
// missing id is "unknown session"), sensitive names refused,
// the snapshot
// read from shareDir. Path confinement, size cap and the
// permission panel are the real host's, tested in the TUI
// package.
func (h *fakeHost) ShareFile(ctx context.Context, req module.ShareFileRequest) (module.ShareFileResult, error) {
	var info module.SessionInfo
	if req.SessionID != "" {
		h.mu.Lock()
		owned, ok := h.targetLocked(req.SessionID)
		h.mu.Unlock()
		if !ok {
			return module.ShareFileResult{}, fmt.Errorf("unknown session")
		}
		info = owned
	} else {
		var err error
		info, err = h.EnsureClient(ctx, req.Client)
		if err != nil {
			return module.ShareFileResult{}, err
		}
	}
	h.mu.Lock()
	h.shareCalls = append(h.shareCalls, req)
	dir := h.shareDir
	h.mu.Unlock()
	base := filepath.Base(req.Path)
	if strings.HasPrefix(base, ".env") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
		return module.ShareFileResult{}, fmt.Errorf("permission denied by rule default:read:*.env: share_file %s", req.Path)
	}
	if dir == "" {
		return module.ShareFileResult{SessionID: info.ID, Name: base, Data: []byte("shared " + base + "\n")}, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, req.Path))
	if err != nil {
		return module.ShareFileResult{}, fmt.Errorf("file not found: %s", req.Path)
	}
	return module.ShareFileResult{SessionID: info.ID, Name: base, Data: data}, nil
}

// RequestUpload mirrors the real host's contract at the level
// the module can observe: any open session accepted (only a
// missing id is "unknown session"), sensitive names refused,
// the
// destination resolved under uploadDir. Path confinement,
// symlink resolution and the permission panel are the real
// host's, tested in the TUI package.
func (h *fakeHost) RequestUpload(ctx context.Context, req module.RequestUploadRequest) (module.RequestUploadResult, error) {
	var info module.SessionInfo
	if req.SessionID != "" {
		h.mu.Lock()
		owned, ok := h.targetLocked(req.SessionID)
		h.mu.Unlock()
		if !ok {
			return module.RequestUploadResult{}, fmt.Errorf("unknown session")
		}
		info = owned
	} else {
		var err error
		info, err = h.EnsureClient(ctx, req.Client)
		if err != nil {
			return module.RequestUploadResult{}, err
		}
	}
	h.mu.Lock()
	h.uploadCalls = append(h.uploadCalls, req)
	dir := h.uploadDir
	h.mu.Unlock()
	base := filepath.Base(req.Path)
	if strings.HasPrefix(base, ".env") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
		return module.RequestUploadResult{}, fmt.Errorf("permission denied by rule default:write:sensitive: request_upload %s", req.Path)
	}
	clean := filepath.Clean(req.Path)
	if filepath.IsAbs(clean) {
		clean = clean[1:]
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return module.RequestUploadResult{}, fmt.Errorf("path is outside the working directory: %s", req.Path)
	}
	if dir == "" {
		return module.RequestUploadResult{SessionID: info.ID, Name: base, ResolvedPath: filepath.Join("/work", clean)}, nil
	}
	resolved, err := filepath.Abs(filepath.Join(dir, clean))
	if err != nil {
		return module.RequestUploadResult{}, err
	}
	return module.RequestUploadResult{SessionID: info.ID, Name: base, ResolvedPath: resolved}, nil
}

// ModuleTools mirrors the host seam: whatever module tools
// the test installed (none by default — the provider module
// disabled or deleted).
func (h *fakeHost) ModuleTools() []module.ModuleToolDef {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]module.ModuleToolDef(nil), h.moduleTools...)
}

// CallModuleTool records the dispatch and answers canned
// output for an offered tool; anything else is the host's
// "unknown tool".
func (h *fakeHost) CallModuleTool(ctx context.Context, req module.ModuleToolRequest) (module.ModuleToolResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, def := range h.moduleTools {
		if def.Name == req.Name {
			h.moduleCalls = append(h.moduleCalls, req)
			return module.ModuleToolResult{
				Text:       "module tool " + req.Name + " " + string(req.Args),
				Structured: json.RawMessage(`{"ok":true}`),
			}, nil
		}
	}
	return module.ModuleToolResult{}, fmt.Errorf("unknown tool: %s", req.Name)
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
	// Foreign Host with the tunnel OFF: accepted — local-only
	// mode has no Host guard (the user's own Cloudflare
	// tunnel carries its hostname); the token is the gate.
	// With the tunnel ON the guard stays (tunnel test).
	hostReq, _ := http.NewRequest("POST", info.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	hostReq.Host = "evil.example"
	hostReq.Header.Set("Content-Type", "application/json")
	hostReq.Header.Set("Authorization", "Bearer "+token)
	hostResp, err := http.DefaultClient.Do(hostReq)
	if err != nil {
		t.Fatal(err)
	}
	hostResp.Body.Close()
	if hostResp.StatusCode != http.StatusOK {
		t.Fatalf("foreign host, tunnel off: HTTP %d, want 200", hostResp.StatusCode)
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
	// Unknown session id with a valid credential: re-linked,
	// not 404 (web clients do not reliably re-initialize; see
	// session_relink_test.go).
	cl.sessionID = "deadbeef"
	resp, _ = cl.post(`{"jsonrpc":"2.0","id":9,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unknown session: HTTP %d, want 200 re-linked", resp.StatusCode)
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

	// tools/list: the ten control tools plus share_file,
	// request_upload and the
	// ten direct tools — any connected client has full access,
	// no flag or setting gates them.
	out := a.call("tools/list", nil)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 22 {
		t.Fatalf("tools/list = %d tools, want 22", len(tools))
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
	for _, name := range []string{"start_task", "get_task", "cancel_task", "get_status", "list_sessions", "list_models", "set_model", "open_session", "close_session", "rename_session"} {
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

	// Rotation (settings row / Ctrl+R; /start-mcp itself takes
	// no arguments) invalidates the old token at once.
	res, err = mod.DialogAction(context.Background(), host, opts, "mcp-server", rotatePINAction, true)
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

	// Any argument is refused, pointing at settings;
	// /stop-mcp stops.
	if _, err := mod.RunCommand(context.Background(), host, opts, "start-mcp", []string{"--bogus"}); err == nil ||
		!strings.Contains(err.Error(), "takes no arguments") {
		t.Fatalf("/start-mcp argument error = %v, want takes-no-arguments", err)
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
	if _, isPIN, ok := store.Authenticate(token); !ok || isPIN {
		t.Fatal("Authenticate rejected the global token")
	}
	if _, _, ok := store.Authenticate("nope"); ok {
		t.Fatal("Authenticate accepted a wrong token")
	}
	if _, _, ok := store.Authenticate(""); ok {
		t.Fatal("Authenticate accepted an empty token")
	}
	if _, err := store.RotateAndMigrate(); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	rotated := store.Token()
	if rotated == "" || rotated == token {
		t.Fatalf("rotate did not mint a new token")
	}
	if _, _, ok := store.Authenticate(token); ok {
		t.Fatal("Authenticate accepted the rotated-out token")
	}
	if _, _, ok := store.Authenticate(rotated); !ok {
		t.Fatal("Authenticate rejected the rotated token")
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
	fake := fakefrp.New(t)
	defer fake.Close()
	prevReq, prevDial := tunnelRequestImpl, tunnelDialImpl
	tunnelRequestImpl = func(ctx context.Context) (gradio.Server, error) {
		return gradio.Server{Host: "127.0.0.1", Port: fake.Port()}, nil
	}
	tunnelDialImpl = func(ctx context.Context, srv gradio.Server) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", fake.Addr())
	}
	t.Cleanup(func() { tunnelRequestImpl, tunnelDialImpl = prevReq, prevDial })

	mod, host, _, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60}}`)
	wantURL := fake.URL + "/mcp"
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
	public := &rpcClient{t: t, base: "http://" + fake.VhostAddr() + "/mcp", token: token}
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
	publicHost := strings.TrimPrefix(fake.URL, "https://")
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
	// Tunnel ON keeps the Host guard: a foreign Host is 403
	// even with the token.
	req, _ = http.NewRequest("POST", st.URL, strings.NewReader(initBody))
	req.Host = "evil.example"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign host, tunnel on: HTTP %d, want 403", resp.StatusCode)
	}
}

// TestMCPServerTunnelFailureStaysLocal: a dead tunnel endpoint
// never stops the local server — it keeps listening and says
// the tunnel failed.
func TestMCPServerTunnelFailureStaysLocal(t *testing.T) {
	prevReq := tunnelRequestImpl
	tunnelRequestImpl = func(ctx context.Context) (gradio.Server, error) {
		return gradio.Server{}, fmt.Errorf("no network")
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

// toolErrorText extracts a tool error's message, failing when
// the result is not an error.
func toolErrorText(t *testing.T, result map[string]any) string {
	t.Helper()
	if result["isError"] != true {
		t.Fatalf("result = %v, want a tool error", result)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("tool error without content: %v", result)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

// TestMCPServerSessionControls covers session controls over
// real HTTP: multi-tab clients, yours marking (information,
// not a permission boundary), list_models/set_model,
// open/close/rename, and full access to every open session —
// a client acts in another client's tab and in the user's own
// window; only an invented id is "unknown session". Closing
// the default tab recreates it on the next task.
func TestMCPServerSessionControls(t *testing.T) {
	_, host, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	a := &rpcClient{t: t, base: info.URL, token: token}
	b := &rpcClient{t: t, base: info.URL, token: token}
	initA := a.initialize("ChatGPT", "2025-11-25")
	b.initialize("Claude Code", "2025-06-18")
	// The initialize instructions name the session controls and
	// state the full-access rule plainly, so a client does not
	// self-refuse the user's window.
	instructions, _ := initA["result"].(map[string]any)["instructions"].(string)
	for _, want := range []string{"open_session", "list_sessions", "yours:true", "set_model", "close_session",
		"full access to every session", "not a permission boundary", "do not need",
		"temporary", "not saved", "restart", "10 open", "user's own window persists"} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("instructions %q do not mention %q", instructions, want)
		}
	}
	if strings.Contains(instructions, "cannot touch") {
		t.Fatalf("instructions still claim a session restriction: %q", instructions)
	}

	sessionsOf := func(c *rpcClient) []map[string]any {
		out := toolJSON(t, c.tool("list_sessions", map[string]any{}))
		raw := out["sessions"].([]any)
		sessions := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			sessions = append(sessions, item.(map[string]any))
		}
		return sessions
	}
	yoursOf := func(c *rpcClient) []map[string]any {
		var yours []map[string]any
		for _, session := range sessionsOf(c) {
			if session["yours"] == true {
				yours = append(yours, session)
			}
		}
		return yours
	}

	// Connecting alone opened no tab for either client; the
	// first task creates each default tab.
	if got := len(yoursOf(a)) + len(yoursOf(b)); got != 0 {
		t.Fatalf("yours after connect-only = %d, want 0 (no tab until an action)", got)
	}
	startA := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "a first"}))
	startB := toolJSON(t, b.tool("start_task", map[string]any{"prompt": "b first"}))
	host.complete(startA["task_id"].(string), "done a")
	host.complete(startB["task_id"].(string), "done b")

	// yours marks only the caller's tab: local and B's are false.
	aYours := yoursOf(a)
	if len(aYours) != 1 {
		t.Fatalf("A yours = %v, want its default tab only", aYours)
	}
	aDefault := aYours[0]["id"].(string)
	bYours := yoursOf(b)
	if len(bYours) != 1 || bYours[0]["id"] == aDefault {
		t.Fatalf("B yours = %v, want its own default tab", bYours)
	}
	bDefault := bYours[0]["id"].(string)
	for _, session := range sessionsOf(a) {
		if session["id"] == "ses_local" && session["yours"] != false {
			t.Fatalf("local session marked yours for A: %v", session)
		}
		if session["id"] == bDefault && session["yours"] != false {
			t.Fatalf("B's session marked yours for A: %v", session)
		}
	}

	// open_session adds a second tab bound to A.
	opened := toolJSON(t, a.tool("open_session", map[string]any{"title": "Second"}))
	aSecond, _ := opened["session_id"].(string)
	if aSecond == "" || aSecond == aDefault || opened["title"] != "Second" {
		t.Fatalf("open_session = %v, want a new titled tab", opened)
	}
	if got := len(yoursOf(a)); got != 2 {
		t.Fatalf("A yours after open = %d, want 2 (multi-tab)", got)
	}
	if got := len(yoursOf(b)); got != 1 {
		t.Fatalf("B yours after A opened = %d, want still 1", got)
	}

	// list_models: catalog ids + provider, and every open
	// session with its model (local, A's, B's alike).
	catalog := toolJSON(t, a.tool("list_models", map[string]any{}))
	models := catalog["models"].([]any)
	if len(models) != 3 {
		t.Fatalf("list_models = %v, want 3 models", models)
	}
	byID := map[string]map[string]any{}
	for _, raw := range models {
		model := raw.(map[string]any)
		byID[model["id"].(string)] = model
	}
	if byID["acme/acme-2"]["provider"] != "acme" || byID["beta/beta-1"]["provider"] != "beta" {
		t.Fatalf("list_models providers = %v", byID)
	}
	catalogSessions := catalog["sessions"].([]any)
	if len(catalogSessions) != 4 {
		t.Fatalf("sessions = %v, want local + A default + A second + B default", catalogSessions)
	}
	usedBy := byID["acme/acme-1"]["used_by"].([]any)
	if len(usedBy) != 4 {
		t.Fatalf("acme/acme-1 used_by = %v, want all four sessions", usedBy)
	}

	// set_model on A's own second tab; the catalog reflects it.
	set := toolJSON(t, a.tool("set_model", map[string]any{"session_id": aSecond, "model": "acme/acme-2"}))
	if set["model"] != "acme/acme-2" || set["session_id"] != aSecond {
		t.Fatalf("set_model = %v", set)
	}
	catalog = toolJSON(t, a.tool("list_models", map[string]any{}))
	for _, raw := range catalog["sessions"].([]any) {
		session := raw.(map[string]any)
		if session["id"] == aSecond && session["model"] != "acme/acme-2" {
			t.Fatalf("second tab model after set_model = %v", session)
		}
		if session["id"] == aDefault && session["model"] != "acme/acme-1" {
			t.Fatalf("default tab model changed too: %v", session)
		}
	}
	// Invalid model: error naming the valid ids.
	errText := toolErrorText(t, a.tool("set_model", map[string]any{"session_id": aSecond, "model": "nope/nope-9"}))
	if !strings.Contains(errText, "unknown model") || !strings.Contains(errText, "acme/acme-1") || !strings.Contains(errText, "beta/beta-1") {
		t.Fatalf("invalid model error = %q, want the valid list", errText)
	}

	// No ownership restriction: B acts in A's tab and in the
	// user's own window (ses_local, yours:false for both), and
	// A runs a task explicitly in the user's window instead of
	// opening a new session. Only an invented id is unknown.
	if set := toolJSON(t, b.tool("set_model", map[string]any{"session_id": "ses_local", "model": "acme/acme-2"})); set["model"] != "acme/acme-2" {
		t.Fatalf("B set_model on the user's window = %v", set)
	}
	toolJSON(t, b.tool("set_model", map[string]any{"session_id": "ses_local", "model": "acme/acme-1"}))
	if renamed := toolJSON(t, b.tool("rename_session", map[string]any{"session_id": aSecond, "title": "By B"})); renamed["title"] != "By B" {
		t.Fatalf("B rename_session on A's tab = %v", renamed)
	}
	toolJSON(t, a.tool("rename_session", map[string]any{"session_id": aSecond, "title": "Second"}))
	inUser := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "in the user's window", "session_id": "ses_local"}))
	if inUser["session_id"] != "ses_local" {
		t.Fatalf("start_task in the user's window = %v, want ses_local, no new tab", inUser)
	}
	toolJSON(t, a.tool("cancel_task", map[string]any{"task_id": inUser["task_id"]}))
	inForeign := toolJSON(t, b.tool("start_task", map[string]any{"prompt": "in A's tab", "session_id": aSecond}))
	if inForeign["session_id"] != aSecond {
		t.Fatalf("B start_task in A's tab = %v", inForeign)
	}
	toolJSON(t, b.tool("cancel_task", map[string]any{"task_id": inForeign["task_id"]}))
	// Direct tools target the user's window too.
	direct := toolJSON(t, a.tool("read", map[string]any{"path": "README.md", "session_id": "ses_local"}))
	if direct["session_id"] != "ses_local" {
		t.Fatalf("direct read in the user's window = %v", direct)
	}
	for _, tool := range []struct {
		name string
		args map[string]any
	}{
		{"set_model", map[string]any{"session_id": "ses_invented", "model": "acme/acme-2"}},
		{"rename_session", map[string]any{"session_id": "ses_invented", "title": "Hijacked"}},
		{"close_session", map[string]any{"session_id": "ses_invented"}},
		{"start_task", map[string]any{"prompt": "hijack", "session_id": "ses_invented"}},
	} {
		if got := toolErrorText(t, a.tool(tool.name, tool.args)); got != "unknown session" {
			t.Fatalf("%s on invented session = %q, want unknown session", tool.name, got)
		}
	}
	// Closing the user's window works too (full access), and
	// A's own tabs are undisturbed by all of the above.
	if closedLocal := toolJSON(t, b.tool("close_session", map[string]any{"session_id": "ses_local"})); closedLocal["closed"] != true {
		t.Fatalf("B close_session on the user's window = %v", closedLocal)
	}
	if got := len(yoursOf(a)); got != 2 {
		t.Fatalf("A yours after cross-session actions = %d, want 2", got)
	}

	// A task runs in the explicitly named second tab.
	started := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "in second", "session_id": aSecond}))
	if started["session_id"] != aSecond {
		t.Fatalf("start_task session = %v, want the second tab %s", started["session_id"], aSecond)
	}
	cancelled := toolJSON(t, a.tool("cancel_task", map[string]any{"task_id": started["task_id"]}))
	if cancelled["state"] != "cancelled" {
		t.Fatalf("cancel in second tab = %v", cancelled)
	}

	// rename own tab; missing arguments are honest errors.
	renamed := toolJSON(t, a.tool("rename_session", map[string]any{"session_id": aSecond, "title": "Renamed"}))
	if renamed["title"] != "Renamed" {
		t.Fatalf("rename_session = %v", renamed)
	}
	if got := toolErrorText(t, a.tool("rename_session", map[string]any{"session_id": aSecond})); !strings.Contains(got, "title") {
		t.Fatalf("rename without title = %q", got)
	}
	if got := toolErrorText(t, a.tool("set_model", map[string]any{"session_id": aSecond})); !strings.Contains(got, "model") {
		t.Fatalf("set_model without model = %q", got)
	}
	if got := toolErrorText(t, a.tool("close_session", map[string]any{})); !strings.Contains(got, "session_id") {
		t.Fatalf("close without session_id = %q", got)
	}

	// close the second tab: gone from yours, and every later use
	// is unknown session.
	closed := toolJSON(t, a.tool("close_session", map[string]any{"session_id": aSecond}))
	if closed["closed"] != true || closed["title"] != "Renamed" {
		t.Fatalf("close_session = %v", closed)
	}
	if got := len(yoursOf(a)); got != 1 {
		t.Fatalf("A yours after close = %d, want the default only", got)
	}
	if got := toolErrorText(t, a.tool("set_model", map[string]any{"session_id": aSecond, "model": "acme/acme-1"})); got != "unknown session" {
		t.Fatalf("set_model on closed tab = %q, want unknown session", got)
	}
	if got := toolErrorText(t, a.tool("start_task", map[string]any{"prompt": "x", "session_id": aSecond})); got != "unknown session" {
		t.Fatalf("start_task on closed tab = %q, want unknown session", got)
	}

	// Close the default tab: the next task without session_id
	// recreates a fresh default.
	toolJSON(t, a.tool("close_session", map[string]any{"session_id": aDefault}))
	if got := len(yoursOf(a)); got != 0 {
		t.Fatalf("A yours after closing default = %d, want 0", got)
	}
	recreated := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "again"}))
	newDefault, _ := recreated["session_id"].(string)
	if newDefault == "" || newDefault == aDefault {
		t.Fatalf("recreated default = %v, want a fresh tab", recreated)
	}
	if got := yoursOf(a); len(got) != 1 || got[0]["id"] != newDefault {
		t.Fatalf("A yours after recreate = %v, want the new default", got)
	}
	toolJSON(t, a.tool("cancel_task", map[string]any{"task_id": recreated["task_id"]}))
}

// toolNames lists a tools/list answer's names.
func toolNames(t *testing.T, c *rpcClient) map[string]bool {
	t.Helper()
	out := c.call("tools/list", nil)
	result, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list result = %v", out)
	}
	names := map[string]bool{}
	for _, tool := range result["tools"].([]any) {
		names[tool.(map[string]any)["name"].(string)] = true
	}
	return names
}

var directNames = []string{"shell", "read", "write", "edit", "apply_patch", "glob", "grep", "list", "webfetch", "websearch"}

func TestMCPServerAlwaysFullAccess(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	host := newFakeHost()
	mod := &Module{}
	opts := module.StartOptions{ConfigDir: dir, WorkingDir: "/work", AppVersion: "dev-test"}
	t.Cleanup(func() { _ = mod.Stop(context.Background()) })

	// Full access is not a setting: the dialog declares it from
	// the first start, tools/list carries the direct tools and
	// share_file, calling them runs, status says true.
	res, err := mod.RunCommand(context.Background(), host, opts, "start-mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if dialog := strings.Join(res.Dialog.Lines, "\n"); !strings.Contains(dialog, fullAccessLine) ||
		strings.Contains(dialog, "no permission setting") || len(res.Dialog.Lines) > 5 {
		t.Fatalf("dialog does not declare full access shortly:\n%s", dialog)
	}
	store, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The URL is the dialog's copy text minus the token query.
	base := strings.Split(res.Dialog.CopyText, "?")[0]
	a := &rpcClient{t: t, base: base, token: store.Token()}
	init := a.initialize("ChatGPT", "2025-06-18")
	if instructions := init["result"].(map[string]any)["instructions"].(string); !strings.Contains(instructions, "FULL ACCESS") {
		t.Fatalf("instructions lack full access: %q", instructions)
	}
	names := toolNames(t, a)
	if len(names) != 22 {
		t.Fatalf("tools/list = %d tools, want 10 base + share_file + request_upload + 10 direct: %v", len(names), names)
	}
	if !names["share_file"] {
		t.Fatalf("share_file missing: %v", names)
	}
	if !names["request_upload"] {
		t.Fatalf("request_upload missing: %v", names)
	}
	for _, name := range directNames {
		if !names[name] {
			t.Fatalf("direct tool %q missing", name)
		}
	}
	if status := toolJSON(t, a.tool("get_status", map[string]any{})); status["full_control"] != true {
		t.Fatalf("get_status full_control = %v, want true", status["full_control"])
	}

	// Direct calls run, session_id is lifted out of the tool
	// arguments, the diff rides structuredContent.
	read := toolJSON(t, a.tool("read", map[string]any{"path": "hello.txt"}))
	if !strings.Contains(read["output"].(string), "hello.txt") || read["session_id"] == "" {
		t.Fatalf("direct read = %v", read)
	}
	wrote := toolJSON(t, a.tool("write", map[string]any{"path": "x.txt", "content": "x"}))
	if diff, _ := wrote["diff"].(string); !strings.Contains(diff, "+new") {
		t.Fatalf("direct write diff = %v", wrote)
	}
	shelled := a.tool("shell", map[string]any{"command": "echo hi", "session_id": read["session_id"]})
	if shelled["isError"] == true {
		t.Fatalf("direct shell with own session_id = %v", shelled)
	}
	last := host.directCalls[len(host.directCalls)-1]
	if strings.Contains(string(last.Args), "session_id") {
		t.Fatalf("session_id leaked into tool arguments: %s", last.Args)
	}
	// No ownership restriction: foreign and local sessions
	// accept direct calls; only an invented id is unknown.
	b := &rpcClient{t: t, base: base, token: store.Token()}
	b.initialize("Claude", "2025-06-18")
	for _, session := range []string{read["session_id"].(string), "ses_local"} {
		res := b.tool("read", map[string]any{"path": "hello.txt", "session_id": session})
		if res["isError"] == true {
			t.Fatalf("direct on %q = %v, want it to land there", session, res)
		}
		if got := toolJSON(t, res)["session_id"]; got != session {
			t.Fatalf("direct on %q session_id = %v", session, got)
		}
	}
	if got := toolErrorText(t, b.tool("read", map[string]any{"path": "hello.txt", "session_id": "ses_invented"})); got != "unknown session" {
		t.Fatalf("direct on invented = %q, want unknown session", got)
	}
	// A denial is an isError result with the row's text.
	denied := a.tool("read", map[string]any{"path": ".env"})
	if denied["isError"] != true || !strings.Contains(toolErrorText(t, denied), "sensitive") {
		t.Fatalf("direct .env = %v, want denial", denied)
	}

	// The old flags are gone: /start-mcp takes no arguments at
	// all now, and the dialog still declares full access.
	for _, flag := range []string{"--full-control", "--no-full-control"} {
		if _, err := mod.RunCommand(context.Background(), host, opts, "start-mcp", []string{flag}); err == nil ||
			!strings.Contains(err.Error(), "takes no arguments") {
			t.Fatalf("%s err = %v, want takes-no-arguments", flag, err)
		}
	}
}

func TestMCPServerLegacyFullControlKeyIgnored(t *testing.T) {
	// An old settings.json carrying fullControl (true or
	// false) loads fine and changes nothing: full access is
	// unconditional either way.
	for _, key := range []string{"true", "false"} {
		_, _, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false,"fullControl":`+key+`}}`)
		a := &rpcClient{t: t, base: info.URL, token: token}
		a.initialize("ChatGPT", "2025-06-18")
		if names := toolNames(t, a); len(names) != 22 || !names["shell"] || !names["share_file"] || !names["request_upload"] {
			t.Fatalf("tools/list with legacy fullControl:%s = %v, want direct tools + share_file + request_upload", key, names)
		}
	}
}

func TestMCPServerAuthRateLimit(t *testing.T) {
	// Unit: threshold, block, expiry, success clears, per-IP.
	limiter := newAuthLimiter()
	now := time.Now()
	for i := 0; i < maxAuthFailures-1; i++ {
		if _, tripped := limiter.fail("1.2.3.4", now); tripped {
			t.Fatalf("failure %d tripped the limit early", i+1)
		}
	}
	if _, blocked := limiter.blocked("1.2.3.4", now); blocked {
		t.Fatal("blocked before the threshold")
	}
	limiter.succeed("1.2.3.4")
	for i := 0; i < maxAuthFailures-1; i++ {
		limiter.fail("1.2.3.4", now)
	}
	if _, tripped := limiter.fail("1.2.3.4", now); !tripped {
		t.Fatal("threshold failure did not trip the limit")
	}
	if retry, blocked := limiter.blocked("1.2.3.4", now); !blocked || retry <= 0 || retry > authBlockDuration {
		t.Fatalf("blocked = %v %v, want a bounded retry", retry, blocked)
	}
	if _, blocked := limiter.blocked("5.6.7.8", now); blocked {
		t.Fatal("another IP is blocked by 1.2.3.4's failures")
	}
	if _, blocked := limiter.blocked("1.2.3.4", now.Add(authBlockDuration+time.Second)); blocked {
		t.Fatal("block did not expire")
	}

	// HTTP: 401s, then 429 + Retry-After, correct token too.
	_, _, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	bad := &rpcClient{t: t, base: info.URL, token: "wrong-token"}
	for i := 0; i < maxAuthFailures-1; i++ {
		resp, _ := bad.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("bad token %d: HTTP %d, want 401", i+1, resp.StatusCode)
		}
	}
	// A success clears the count.
	good := &rpcClient{t: t, base: info.URL, token: token}
	resp, _ := good.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("good token: HTTP %d, want 200", resp.StatusCode)
	}
	for i := 0; i < maxAuthFailures-1; i++ {
		resp, _ := bad.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("bad token after success %d: HTTP %d, want 401 (count cleared)", i+1, resp.StatusCode)
		}
	}
	resp, data := bad.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("threshold bad token: HTTP %d, want 429: %s", resp.StatusCode, data)
	}
	if retry := resp.Header.Get("Retry-After"); retry == "" || retry == "0" {
		t.Fatalf("429 Retry-After = %q, want seconds", retry)
	}
	resp, _ = good.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("good token while blocked: HTTP %d, want 429", resp.StatusCode)
	}
}

// sessionCount is the fake host's open-tab count (local included).
func (h *fakeHost) sessionCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.order)
}

// implicitTool calls one tool session-less (no initialize, no
// Mcp-Session-Id) with the given User-Agent, as a client that
// never handshakes would.
func implicitTool(t *testing.T, base, token, userAgent, name string, args map[string]any) map[string]any {
	t.Helper()
	cl := &rpcClient{t: t, base: base, token: token}
	cl.nextID++
	payload := map[string]any{"jsonrpc": "2.0", "id": cl.nextID, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args}}
	body, _ := json.Marshal(payload)
	resp, data := cl.post(string(body), true, map[string]string{"User-Agent": userAgent})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("implicit %s: HTTP %d: %s", name, resp.StatusCode, data)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("implicit %s: bad JSON %q: %v", name, data, err)
	}
	result, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("implicit %s: no result in %v", name, out)
	}
	return result
}

// TestMCPServerReconnectReusesTab is the tab pile-up regression:
// web clients reconnect constantly (a fresh initialize per
// message), so identity must be stable across connections —
// same client name + same credential reuses its default tab and
// its tasks, initialize/tools-list/status alone open no tab, and
// a different name stays a different client with its own tab.
func TestMCPServerReconnectReusesTab(t *testing.T) {
	_, host, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)

	// Connect + list + status, no task: no tab may appear.
	first := &rpcClient{t: t, base: info.URL, token: token}
	first.initialize("ChatGPT", "2025-11-25")
	first.call("tools/list", nil)
	toolJSON(t, first.tool("get_status", map[string]any{}))
	sessions := toolJSON(t, first.tool("list_sessions", map[string]any{}))
	if got := len(sessions["sessions"].([]any)); got != 1 {
		t.Fatalf("list_sessions after connect-only = %d, want local only", got)
	}
	if got := host.sessionCount(); got != 1 {
		t.Fatalf("tabs after initialize/tools-list/status = %d, want 1 (local only)", got)
	}

	// First task creates the default tab.
	start1 := toolJSON(t, first.tool("start_task", map[string]any{"prompt": "one"}))
	tab := start1["session_id"].(string)
	task1 := start1["task_id"].(string)
	if got := host.sessionCount(); got != 2 {
		t.Fatalf("tabs after first task = %d, want local + ChatGPT", got)
	}
	host.complete(task1, "done one")

	// Reconnect: new initialize, name variant in case/spacing,
	// credential via ?token= instead of the header. Same client:
	// same tab, and it still owns the earlier task.
	second := &rpcClient{t: t, base: info.URL + "?token=" + token}
	second.initialize("  chatgpt ", "2025-11-25")
	if second.sessionID == first.sessionID {
		t.Fatal("reconnect reused the Mcp-Session-Id, want a fresh transport session")
	}
	second.call("tools/list", nil)
	if got := host.sessionCount(); got != 2 {
		t.Fatalf("tabs after reconnect+list = %d, want still 2", got)
	}
	poll := toolJSON(t, second.tool("get_task", map[string]any{"task_id": task1, "wait_seconds": 0}))
	if poll["state"] != "done" {
		t.Fatalf("reconnected client polling its earlier task = %v, want done", poll)
	}
	start2 := toolJSON(t, second.tool("start_task", map[string]any{"prompt": "two"}))
	if start2["session_id"] != tab {
		t.Fatalf("reconnect task session = %v, want the same tab %q", start2["session_id"], tab)
	}
	if got := host.sessionCount(); got != 2 {
		t.Fatalf("tabs after reconnect task = %d, want still 2", got)
	}
	host.complete(start2["task_id"].(string), "done two")

	// A different name is a different client with its own tab,
	// and cannot see ChatGPT's task.
	other := &rpcClient{t: t, base: info.URL, token: token}
	other.initialize("Claude", "2025-11-25")
	start3 := toolJSON(t, other.tool("start_task", map[string]any{"prompt": "three"}))
	if start3["session_id"] == tab {
		t.Fatal("Claude landed in ChatGPT's tab, want its own")
	}
	if got := host.sessionCount(); got != 3 {
		t.Fatalf("tabs after Claude task = %d, want local + 2 clients", got)
	}
	if res := other.tool("get_task", map[string]any{"task_id": task1, "wait_seconds": 0}); res["isError"] != true {
		t.Fatalf("Claude polling ChatGPT's task = %v, want tool error", res)
	}
	host.complete(start3["task_id"].(string), "done three")

	// Several more reconnects, a message each: still one tab.
	for i := 0; i < 3; i++ {
		again := &rpcClient{t: t, base: info.URL, token: token}
		again.initialize("ChatGPT", "2025-11-25")
		start := toolJSON(t, again.tool("start_task", map[string]any{"prompt": fmt.Sprintf("again %d", i)}))
		if start["session_id"] != tab {
			t.Fatalf("reconnect %d session = %v, want %q", i, start["session_id"], tab)
		}
		host.complete(start["task_id"].(string), "done")
	}
	if got := host.sessionCount(); got != 3 {
		t.Fatalf("tabs after repeated reconnects = %d, want 3 (no pile-up)", got)
	}

	// open_session still adds an explicit extra tab, and the
	// default stays the reused one.
	extra := toolJSON(t, second.tool("open_session", map[string]any{"title": "Extra"}))
	if extra["session_id"] == tab {
		t.Fatal("open_session returned the default tab, want a new one")
	}
	if got := host.sessionCount(); got != 4 {
		t.Fatalf("tabs after open_session = %d, want 4", got)
	}
	start4 := toolJSON(t, second.tool("start_task", map[string]any{"prompt": "four"}))
	if start4["session_id"] != tab {
		t.Fatalf("default after open_session = %v, want %q", start4["session_id"], tab)
	}
	host.complete(start4["task_id"].(string), "done four")

	// get_status counts distinct clients, not connections: many
	// ChatGPT reconnects plus Claude = 2.
	status := toolJSON(t, second.tool("get_status", map[string]any{}))
	if got := len(status["clients"].([]any)); got != 2 {
		t.Fatalf("get_status clients = %d, want 2 distinct (ChatGPT + Claude)", got)
	}
}

// TestMCPServerImplicitIdentityStable: session-less callers get
// the same treatment — no tab for status/list, one stable tab
// per User-Agent identity across calls, distinct agents apart.
func TestMCPServerImplicitIdentityStable(t *testing.T) {
	_, host, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)

	toolJSON(t, implicitTool(t, info.URL, token, "AgentOne/1.0", "get_status", map[string]any{}))
	toolJSON(t, implicitTool(t, info.URL, token, "AgentOne/1.0", "list_sessions", map[string]any{}))
	if got := host.sessionCount(); got != 1 {
		t.Fatalf("tabs after implicit status/list = %d, want 1 (local only)", got)
	}
	start1 := toolJSON(t, implicitTool(t, info.URL, token, "AgentOne/1.0", "start_task", map[string]any{"prompt": "one"}))
	host.complete(start1["task_id"].(string), "done")
	start2 := toolJSON(t, implicitTool(t, info.URL, token, "AgentOne/1.0", "start_task", map[string]any{"prompt": "two"}))
	if start2["session_id"] != start1["session_id"] {
		t.Fatalf("implicit reconnect session = %v, want %v", start2["session_id"], start1["session_id"])
	}
	host.complete(start2["task_id"].(string), "done")
	start3 := toolJSON(t, implicitTool(t, info.URL, token, "AgentTwo/1.0", "start_task", map[string]any{"prompt": "three"}))
	if start3["session_id"] == start1["session_id"] {
		t.Fatal("different User-Agent landed in the same tab, want its own")
	}
	if got := host.sessionCount(); got != 3 {
		t.Fatalf("tabs = %d, want local + 2 implicit clients", got)
	}
}

// TestMCPServerModuleTools: module tools the host offers (the
// tunnels module's in the real host) ride tools/list and
// dispatch through the host seam, naming the caller; with
// none offered (provider disabled/deleted) they are absent
// and unknown, and get_status gains no tunnels block.
func TestMCPServerModuleTools(t *testing.T) {
	_, host, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	cl := &rpcClient{t: t, base: info.URL, token: token}
	cl.initialize("ChatGPT", "2025-11-25")

	// None offered: absent from tools/list, unknown on call.
	if toolNames(t, cl)["tunnel_start"] {
		t.Fatal("tunnel_start listed with no module tools offered")
	}
	res := cl.tool("tunnel_start", map[string]any{"port": 5173})
	if res["isError"] != true {
		t.Fatalf("tunnel_start with no provider = %v, want unknown-tool error", res)
	}

	host.mu.Lock()
	host.moduleTools = []module.ModuleToolDef{
		{Name: "tunnel_start", Title: "Start a public tunnel", Description: "Expose a port.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"port":{"type":"integer"}},"required":["port"],"additionalProperties":false}`),
			Destructive: true, OpenWorld: true},
		{Name: "tunnel_list", Title: "List public tunnels", Description: "List tunnels.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			ReadOnly:    true, Idempotent: true},
	}
	host.mu.Unlock()

	out := cl.call("tools/list", nil)
	tools := out["result"].(map[string]any)["tools"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		byName[tool["name"].(string)] = tool
	}
	start, ok := byName["tunnel_start"]
	if !ok {
		t.Fatal("tunnel_start missing from tools/list with provider offered")
	}
	if start["title"] != "Start a public tunnel" ||
		start["annotations"].(map[string]any)["destructiveHint"] != true ||
		start["annotations"].(map[string]any)["openWorldHint"] != true {
		t.Fatalf("tunnel_start definition = %v", start)
	}
	if byName["tunnel_list"]["annotations"].(map[string]any)["readOnlyHint"] != true {
		t.Fatalf("tunnel_list definition = %v", byName["tunnel_list"])
	}

	// Dispatch reaches the host with the caller's identity and
	// the raw arguments; no tab is created for it.
	before := host.sessionCount()
	res = cl.tool("tunnel_start", map[string]any{"port": 5173})
	if res["isError"] == true {
		t.Fatalf("tunnel_start dispatch = %v", res)
	}
	if got := host.sessionCount(); got != before {
		t.Fatalf("tabs after module tool = %d, want %d (no tab created)", got, before)
	}
	host.mu.Lock()
	calls := append([]module.ModuleToolRequest(nil), host.moduleCalls...)
	host.mu.Unlock()
	if len(calls) != 1 || calls[0].Name != "tunnel_start" || calls[0].Client.Name != "ChatGPT" ||
		!strings.Contains(string(calls[0].Args), "5173") {
		t.Fatalf("module calls = %+v", calls)
	}

	// get_status has no tunnels block in v1.
	status := toolJSON(t, cl.tool("get_status", map[string]any{}))
	if _, ok := status["tunnels"]; ok {
		t.Fatalf("get_status grew a tunnels block: %v", status)
	}

	// Instructions name the module tools while offered.
	cl2 := &rpcClient{t: t, base: info.URL, token: token}
	init := cl2.initialize("Claude", "2025-11-25")
	instructions := init["result"].(map[string]any)["instructions"].(string)
	if !strings.Contains(instructions, "tunnel_start") {
		t.Fatalf("instructions do not name module tools: %q", instructions)
	}
}
