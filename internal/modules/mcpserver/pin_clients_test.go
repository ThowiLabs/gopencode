package mcpserver

// Tests for created clients and their per-client PINs
// (agents.go, store.go, server.go): a PIN authenticates as
// its registry entry directly (header or ?token=), the
// created name shows whatever the client reports, the global
// token keeps working as its own identity, wrong/deleted
// PINs answer 401, entries persist across restarts, a legacy
// registry without PINs survives, and duplicate names
// displace their holder without ever showing twice. Real
// HTTP, fake host, no real account.

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// createClientViaStore creates one client in the running
// module's registry, as the /login-mcp Add flow will.
func createClientViaStore(t *testing.T, mod *Module, name string, confirmed bool) createOutcome {
	t.Helper()
	mod.mu.Lock()
	srv := mod.server
	mod.mu.Unlock()
	if srv == nil {
		t.Fatal("module is not running")
	}
	out, err := srv.store.CreateClient(name, confirmed, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func initializeWithPIN(t *testing.T, base, pin, reported string) *rpcClient {
	t.Helper()
	c := &rpcClient{t: t, base: base, token: pin}
	c.call("initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": reported, "version": "9.9"},
	})
	return c
}

// postStatus posts one initialize with the given credential
// and returns the HTTP status, for 401 checks.
func postStatus(t *testing.T, base, credential string) int {
	t.Helper()
	c := &rpcClient{t: t, base: base, token: credential}
	resp, _ := c.post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"ChatGPT","version":"1.0"}}}`, true, nil)
	return resp.StatusCode
}

func clientsByName(t *testing.T, answer map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, raw := range answer["clients"].([]any) {
		entry := raw.(map[string]any)
		out[entry["name"].(string)] = entry
	}
	return out
}

func TestCreatedClientPINAuthAndIdentity(t *testing.T) {
	dir := t.TempDir()
	mod, host, info := startAgentsModule(t, dir)

	out := createClientViaStore(t, mod, "Trabajo", false)
	rec := out.agent
	if rec.PIN == "" || rec.PIN == agentsTestToken || !strings.HasPrefix(rec.ID, "created:") ||
		rec.CustomName != "Trabajo" || rec.ReportedName != "" || !rec.LastSeen.IsZero() {
		t.Fatalf("created entry = %+v, want Trabajo with its own PIN, no reported name yet", rec)
	}
	entries := registryEntries(t, dir)
	if len(entries) != 1 || entries[0]["pin"] != rec.PIN || entries[0]["custom_name"] != "Trabajo" {
		t.Fatalf("registry = %v, want the created entry with its PIN persisted", entries)
	}
	if fi, err := os.Stat(filepath.Join(dir, secretsFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("secrets mode = %v, %v; want 600", fi.Mode().Perm(), err)
	}

	// The row distinguishes the created client before it
	// ever connects.
	dialog, err := mod.agentsListDialog(settingsOpts(dir))
	if err != nil || len(dialog.Rows) != 1 {
		t.Fatalf("list = %+v, %v; want one row", dialog, err)
	}
	row := dialog.Rows[0]
	if row.Label != "Trabajo" || row.Detail != "created · not connected yet · edit name" ||
		!strings.Contains(row.Info, "Created client · own PIN") ||
		row.DeleteLabel != "delete" {
		t.Errorf("created row = %+v, want created/not-connected with delete", row)
	}

	// Wrong PIN: 401. The PIN as Bearer connects as Trabajo
	// whatever it reports.
	if got := postStatus(t, info.URL, "wrong-pin"); got != http.StatusUnauthorized {
		t.Errorf("wrong PIN status = %d, want 401", got)
	}
	trabajo := initializeWithPIN(t, info.URL, rec.PIN, "ChatGPT")
	task := toolJSON(t, trabajo.tool("start_task", map[string]any{"prompt": "hello"}))
	answer := toolJSON(t, trabajo.tool("get_status", map[string]any{}))
	clients := clientsByName(t, answer)
	entry, ok := clients["Trabajo"]
	if !ok || entry["reported_name"] != "ChatGPT" || entry["auth_method"] != "pin-header" {
		t.Fatalf("clients = %v, want Trabajo reporting ChatGPT via pin-header", answer["clients"])
	}
	sessions := toolJSON(t, trabajo.tool("list_sessions", map[string]any{}))
	for _, raw := range sessions["sessions"].([]any) {
		s := raw.(map[string]any)
		if s["yours"] == true && (s["client_name"] != "Trabajo" || s["title"] != "Trabajo") {
			t.Errorf("own session = %v, want the Trabajo tab", s)
		}
	}
	// The reported name was recorded alongside, PIN and
	// created name untouched.
	entries = registryEntries(t, dir)
	if entries[0]["reported_name"] != "ChatGPT" || entries[0]["custom_name"] != "Trabajo" ||
		entries[0]["pin"] != rec.PIN || entries[0]["last_seen"] == "" {
		t.Errorf("entry after connect = %v, want reported recorded, name/PIN kept", entries[0])
	}

	// The same PIN as ?token=, reporting another name, is
	// the same client: one identity, same default tab.
	query := &rpcClient{t: t, base: info.URL + "?token=" + rec.PIN}
	query.call("initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "Claude", "version": "1.0"},
	})
	answer = toolJSON(t, query.tool("get_status", map[string]any{}))
	clients = clientsByName(t, answer)
	if len(clients) != 1 || clients["Trabajo"]["reported_name"] != "Claude" ||
		clients["Trabajo"]["auth_method"] != "pin-query" {
		t.Fatalf("clients after query PIN = %v, want only Trabajo via pin-query", answer["clients"])
	}
	task2 := toolJSON(t, query.tool("start_task", map[string]any{"prompt": "again"}))
	if task2["session_id"] != task["session_id"] {
		t.Errorf("query-PIN task session = %v, want the same default tab %v", task2["session_id"], task["session_id"])
	}

	// The global token still works, as its own identity.
	global := initializeAs(t, info.URL, "ChatGPT", "1.0")
	answer = toolJSON(t, global.tool("get_status", map[string]any{}))
	clients = clientsByName(t, answer)
	if len(clients) != 2 || clients["ChatGPT"]["auth_method"] != "token-header" ||
		clients["Trabajo"]["reported_name"] != "Claude" {
		t.Fatalf("clients with global = %v, want Trabajo and ChatGPT separate", answer["clients"])
	}

	// A session answers only to its own credential.
	cross := &rpcClient{t: t, base: info.URL, token: agentsTestToken, sessionID: trabajo.sessionID}
	resp, _ := cross.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("created session with global token = %d, want 404", resp.StatusCode)
	}
	cross = &rpcClient{t: t, base: info.URL, token: rec.PIN, sessionID: global.sessionID}
	resp, _ = cross.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("global session with PIN = %d, want 404", resp.StatusCode)
	}

	// Deleting the created client revokes the PIN at once —
	// new connections and the live session alike — while
	// its tab and task stay, and the global token works on.
	result, err := mod.ListAction(context.Background(), newFakeHost(), settingsOpts(dir), "forget-agent", rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Message, "Deleted created client Trabajo") ||
		!strings.Contains(result.Message, "PIN no longer works") {
		t.Errorf("delete message = %q, want the revocation named", result.Message)
	}
	if got := postStatus(t, info.URL, rec.PIN); got != http.StatusUnauthorized {
		t.Errorf("deleted PIN status = %d, want 401", got)
	}
	resp, _ = trabajo.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("live session after delete = %d, want 401", resp.StatusCode)
	}
	if st, ok := host.TaskStatus(task["task_id"].(string)); !ok || st.SessionID != task["session_id"] {
		t.Errorf("task after delete = %+v, %v; want intact", st, ok)
	}
	foundTab := false
	for _, s := range host.ListSessions(module.ClientInfo{}) {
		if s.ID == task["session_id"] && s.ClientName == "Trabajo" {
			foundTab = true
		}
	}
	if !foundTab {
		t.Error("the created client's tab vanished with the delete")
	}
	toolJSON(t, global.tool("get_status", map[string]any{}))
}

func TestCreatedClientImplicitPIN(t *testing.T) {
	dir := t.TempDir()
	mod, _, info := startAgentsModule(t, dir)
	rec := createClientViaStore(t, mod, "Trabajo", false).agent

	// A session-less PIN caller is the created client
	// itself, named by its created name, not the User-Agent;
	// linking still happens on initialize only.
	answer := toolJSON(t, implicitTool(t, info.URL, rec.PIN, "curl/8.0", "get_status", map[string]any{}))
	clients := clientsByName(t, answer)
	if len(clients) != 1 || clients["Trabajo"]["auth_method"] != "pin-header" {
		t.Fatalf("implicit clients = %v, want Trabajo via pin-header", answer["clients"])
	}
	entries := registryEntries(t, dir)
	if len(entries) != 1 || entries[0]["reported_name"] != "" {
		t.Errorf("registry = %v, want no reported name recorded without initialize", entries)
	}
}

func TestCreatedClientPersistsAndLegacySurvives(t *testing.T) {
	dir := t.TempDir()
	// A legacy registry: a linked agent with a custom name,
	// no pin fields anywhere, an unknown key.
	legacy := `{"token":"` + agentsTestToken + `","futureOAuth":{"clients":[]},` +
		`"agents":[{"id":"client:chatgpt:34c63049ac8dc3e8","reported_name":"ChatGPT",` +
		`"custom_name":"Casa","version":"1.0","first_seen":"2026-12-17T18:00:00Z",` +
		`"last_seen":"2026-12-17T18:05:00Z","tasks_total":3}]}`
	if err := os.WriteFile(filepath.Join(dir, secretsFile), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create while stopped, through the on-disk store.
	store, err := loadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := store.CreateClient("Trabajo", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pin := out.agent.PIN

	mod := &Module{}
	info, err := mod.Start(newFakeHost(), settingsOpts(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mod.Stop(context.Background()) }()

	// The legacy agent kept its custom name; the created
	// client's PIN connects as Trabajo after the restart.
	global := initializeAs(t, info.URL, "ChatGPT", "1.0")
	trabajo := initializeWithPIN(t, info.URL, pin, "ChatGPT")
	answer := toolJSON(t, trabajo.tool("get_status", map[string]any{}))
	clients := clientsByName(t, answer)
	if clients["Trabajo"]["reported_name"] != "ChatGPT" || clients["Casa"]["reported_name"] != "ChatGPT" {
		t.Fatalf("clients = %v, want Trabajo and Casa, both reporting ChatGPT", answer["clients"])
	}
	_ = global
	entries := registryEntries(t, dir)
	if len(entries) != 2 || entries[0]["custom_name"] != "Casa" || entries[0]["tasks_total"] != float64(3) {
		t.Errorf("registry = %v, want the legacy entry intact plus the created one", entries)
	}
	if doc := readAgentsDoc(t, dir); doc["futureOAuth"] == nil || doc["token"] != agentsTestToken {
		t.Errorf("doc lost token/unknown key: %v", doc)
	}

	// Damaged created entries are visible and never
	// overwritten: a PIN equal to the global token, two
	// entries sharing a PIN, a PIN without a name.
	for _, body := range []string{
		`{"token":"` + agentsTestToken + `","agents":[{"id":"created:a","custom_name":"X","pin":"` + agentsTestToken + `"}]}`,
		`{"token":"` + agentsTestToken + `","agents":[{"id":"created:a","custom_name":"X","pin":"p1"},{"id":"created:b","custom_name":"Y","pin":"p1"}]}`,
		`{"token":"` + agentsTestToken + `","agents":[{"id":"created:a","pin":"p1"}]}`,
	} {
		bad := t.TempDir()
		if err := os.WriteFile(filepath.Join(bad, secretsFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadStore(bad); err == nil || !strings.Contains(err.Error(), "damaged") {
			t.Errorf("body %s: loadStore err = %v, want damaged", body, err)
		}
		data, _ := os.ReadFile(filepath.Join(bad, secretsFile))
		if string(data) != body {
			t.Errorf("body %s: file overwritten with %q", body, data)
		}
	}
}

func TestCreatedClientDuplicateDisplacement(t *testing.T) {
	dir := t.TempDir()
	mod, _, info := startAgentsModule(t, dir)
	opts := settingsOpts(dir)

	first := createClientViaStore(t, mod, "Trabajo", false).agent
	// Unconfirmed duplicate create makes nothing.
	out := createClientViaStore(t, mod, " trabajo ", false)
	if out.duplicate == nil || out.duplicate.ID != first.ID {
		t.Fatalf("duplicate create = %+v, want the holder reported", out)
	}
	if entries := registryEntries(t, dir); len(entries) != 1 {
		t.Fatalf("registry = %v, want still one entry", entries)
	}
	// Confirmed: the displaced created client is deleted
	// and its PIN stops working; no two Trabajo rows.
	out = createClientViaStore(t, mod, "trabajo", true)
	if !out.displacedDeleted || out.displaced == nil || out.displaced.ID != first.ID {
		t.Fatalf("confirmed create = %+v, want the first client deleted", out)
	}
	if got := postStatus(t, info.URL, first.PIN); got != http.StatusUnauthorized {
		t.Errorf("displaced PIN status = %d, want 401", got)
	}
	second := initializeWithPIN(t, info.URL, out.agent.PIN, "ChatGPT")
	answer := toolJSON(t, second.tool("get_status", map[string]any{}))
	if clients := clientsByName(t, answer); len(clients) != 1 || clients["trabajo"] == nil {
		t.Fatalf("clients = %v, want only the new trabajo", answer["clients"])
	}

	// A linked agent holding the name as its reported name:
	// creating that name confirmed forgets it, and its
	// reconnect links under a distinguishing name instead of
	// duplicating the created client's.
	initializeAs(t, info.URL, "Claude", "1.0")
	out = createClientViaStore(t, mod, "Claude", false)
	if out.duplicate == nil || out.duplicate.created() {
		t.Fatalf("duplicate over linked = %+v, want the linked holder", out)
	}
	out = createClientViaStore(t, mod, "Claude", true)
	if !out.displacedDeleted {
		t.Fatalf("confirmed over linked = %+v, want the linked agent forgotten", out)
	}
	initializeAs(t, info.URL, "Claude", "1.0")
	dialog, err := mod.agentsListDialog(opts)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]bool{}
	for _, r := range dialog.Rows {
		if labels[r.Label] {
			t.Errorf("duplicate display name %q in %v", r.Label, dialog.Rows)
		}
		labels[r.Label] = true
	}
	if !labels["Claude"] || !labels["Claude (linked)"] {
		t.Errorf("labels = %v, want Claude (created) and Claude (linked)", labels)
	}

	// Renaming a linked agent onto a created client's name,
	// confirmed, deletes the created client.
	ids := agentRowIDs(t, mod, opts)
	result := renameAgentViaPrompt(t, mod, opts, ids["Claude (linked)"], "Claude", false)
	if result.Prompt == nil || !result.Prompt.Confirm ||
		!strings.Contains(result.Prompt.Note, "created client") ||
		!strings.Contains(result.Prompt.Note, "PIN will stop working") {
		t.Fatalf("rename onto created = %+v, want the armed note naming the PIN revocation", result.Prompt)
	}
	createdPIN := out.agent.PIN
	result = renameAgentViaPrompt(t, mod, opts, ids["Claude (linked)"], "Claude", true)
	if !strings.Contains(result.Message, "was deleted and its PIN no longer works") {
		t.Errorf("message = %q, want the created deletion named", result.Message)
	}
	if got := postStatus(t, info.URL, createdPIN); got != http.StatusUnauthorized {
		t.Errorf("renamed-over PIN status = %d, want 401", got)
	}

	// A created client must keep a name; clearing is
	// refused in the prompt, and typing its reported name
	// renames instead of clearing.
	ids = agentRowIDs(t, mod, opts)
	result = renameAgentViaPrompt(t, mod, opts, ids["trabajo"], "", false)
	if result.Prompt == nil || !strings.Contains(result.Prompt.Error, "must keep a name") {
		t.Fatalf("clear created = %+v, want the refusal in the prompt", result.Prompt)
	}
	result = renameAgentViaPrompt(t, mod, opts, ids["trabajo"], "ChatGPT", false)
	if result.List == nil {
		t.Fatalf("rename created to reported = %+v, want the list back", result)
	}
	ids = agentRowIDs(t, mod, opts)
	if _, ok := ids["ChatGPT"]; !ok {
		t.Errorf("labels after rename = %v, want ChatGPT as the created name", ids)
	}

	// Clearing a linked agent back to a reported name a
	// created client now holds is refused, not duplicated.
	initializeAs(t, info.URL, "Gemini", "1.0")
	ids = agentRowIDs(t, mod, opts)
	renameAgentViaPrompt(t, mod, opts, ids["Gemini"], "Casa", false)
	createClientViaStore(t, mod, "Gemini", false)
	ids = agentRowIDs(t, mod, opts)
	result = renameAgentViaPrompt(t, mod, opts, ids["Casa"], "", false)
	if result.Prompt == nil || !strings.Contains(result.Prompt.Error, "already used by Gemini") {
		t.Fatalf("clear onto held reported = %+v, want the refusal", result.Prompt)
	}
}
