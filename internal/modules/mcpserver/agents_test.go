package mcpserver

// Tests for the linked-agents registry (agents.go): register
// on initialize, persistence in mcpserver.json (legacy file,
// unknown keys, damaged file never overwritten), task counts,
// the Linked agents row and sub-list stopped and running,
// forget (registry only) and reconnect recreating the entry,
// and reported_name in get_status/list_sessions without the
// identity fingerprint ever reaching a client. Real HTTP,
// fake host, no real account.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

const agentsTestToken = "agents-test-token-0123456789abcdef"

// startAgentsModule starts a module over a config dir seeded
// with the known token (and an unknown key), tunnel off.
func startAgentsModule(t *testing.T, dir string) (*Module, *fakeHost, module.ServerInfo) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, secretsFile),
		[]byte(`{"token":"`+agentsTestToken+`","futureOAuth":{"clients":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	host := newFakeHost()
	mod := &Module{}
	info, err := mod.Start(host, settingsOpts(dir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mod.Stop(context.Background()) })
	return mod, host, info
}

func initializeAs(t *testing.T, base, name, version string) *rpcClient {
	t.Helper()
	c := &rpcClient{t: t, base: base, token: agentsTestToken}
	c.call("initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": name, "version": version},
	})
	return c
}

func readAgentsDoc(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, secretsFile))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func registryEntries(t *testing.T, dir string) []map[string]any {
	t.Helper()
	doc := readAgentsDoc(t, dir)
	if _, present := doc["agents"]; !present {
		return nil // legacy file: no registry written yet
	}
	raw, ok := doc["agents"].([]any)
	if !ok {
		t.Fatalf("agents key = %v, want an array", doc["agents"])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, e := range raw {
		entry, ok := e.(map[string]any)
		if !ok {
			t.Fatalf("agent entry = %v, want an object", e)
		}
		out = append(out, entry)
	}
	return out
}

func TestAgentsRegisterPersistAndListStopped(t *testing.T) {
	dir := t.TempDir()
	mod, _, info := startAgentsModule(t, dir)

	chatgpt := initializeAs(t, info.URL, "ChatGPT", "1.0")
	claude := initializeAs(t, info.URL, "Claude", "2.5")
	_ = claude

	// A task counts against its agent.
	task := toolJSON(t, chatgpt.tool("start_task", map[string]any{"prompt": "hello"}))
	if task["task_id"] == "" {
		t.Fatalf("start_task = %v, want a task_id", task)
	}

	// get_status/list_sessions serve reported_name alongside
	// name, and never the identity or its fingerprint.
	for _, tool := range []string{"get_status", "list_sessions"} {
		answer := toolJSON(t, chatgpt.tool(tool, map[string]any{}))
		clients, ok := answer["clients"].([]any)
		if !ok || len(clients) != 2 {
			t.Fatalf("%s clients = %v, want 2", tool, answer["clients"])
		}
		blob, _ := json.Marshal(answer)
		fingerprint := strings.Split(stableClientID("chatgpt", agentsTestToken), ":")[2]
		if strings.Contains(string(blob), fingerprint) || strings.Contains(string(blob), "client:") {
			t.Errorf("%s leaks the client identity: %s", tool, blob)
		}
		for _, raw := range clients {
			entry := raw.(map[string]any)
			if entry["name"] == "" || entry["name"] != entry["reported_name"] {
				t.Errorf("%s client = %v, want name == reported_name", tool, entry)
			}
		}
	}

	// The file: two entries, schema fields, unknown key and
	// token preserved, mode 0600.
	doc := readAgentsDoc(t, dir)
	if doc["token"] != agentsTestToken || doc["futureOAuth"] == nil {
		t.Errorf("secrets doc lost token/unknown key: %v", doc)
	}
	entries := registryEntries(t, dir)
	if len(entries) != 2 {
		t.Fatalf("registry = %v, want 2 entries", entries)
	}
	first := entries[0]
	if first["reported_name"] != "ChatGPT" || first["custom_name"] != "" ||
		first["version"] != "1.0" || first["tasks_total"] != float64(1) ||
		first["first_seen"] == "" || first["last_seen"] == "" {
		t.Errorf("first entry = %v, want ChatGPT, no custom name, v1.0, 1 task, seen times", first)
	}
	if entries[1]["reported_name"] != "Claude" || entries[1]["tasks_total"] != float64(0) {
		t.Errorf("second entry = %v, want Claude with 0 tasks", entries[1])
	}
	if fi, err := os.Stat(filepath.Join(dir, secretsFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("secrets mode = %v, %v; want 600", fi.Mode().Perm(), err)
	}

	// Running: the row counts both connected; the sub-list
	// shows green connected rows with auth in the info line.
	opts := settingsOpts(dir)
	section, err := mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowByID(t, section, rowAgents); got.Kind != module.SettingList ||
		got.Section != "Agents" || got.Detail != "2 linked · 2 connected" {
		t.Errorf("agents row = %+v, want list in Agents, 2 linked · 2 connected", got)
	}
	result, err := mod.SettingAction(context.Background(), newFakeHost(), opts, rowAgents, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.List == nil || !result.List.ConfirmDelete || result.List.Note != "" || len(result.List.Rows) != 2 {
		t.Fatalf("agents list = %+v, want 2 rows, confirm-delete, no note while running", result.List)
	}
	row := result.List.Rows[0]
	if row.Label != "ChatGPT" || row.Detail != "connected" ||
		row.Tone != module.RowToneSuccess || row.Muted ||
		row.DeleteAction != "forget-agent" || row.DeleteLabel != "forget" ||
		row.EnterAction != "" || row.CopyText != "" {
		t.Errorf("connected row = %+v, want green connected ChatGPT, forget only, Enter a no-op", row)
	}
	if !strings.Contains(row.Info, "Reported: ChatGPT") || !strings.Contains(row.Info, "v1.0") ||
		!strings.Contains(row.Info, "token-header") || !strings.Contains(row.Info, "1 task") {
		t.Errorf("row info = %q, want reported name, version, auth, tasks", row.Info)
	}
	if !strings.Contains(row.Description, "First seen") || !strings.Contains(row.Description, "last seen") {
		t.Errorf("row description = %q, want first/last seen", row.Description)
	}

	// Tabs come from the dispatch snapshot.
	opts.Sessions = []module.SessionInfo{
		{ID: "ses_a", Title: "Fix the bug", ClientID: row.ID, ClientName: "ChatGPT"},
		{ID: "ses_b", Title: "Second tab", ClientID: row.ID, ClientName: "ChatGPT"},
		{ID: "ses_local", Title: "Local"},
	}
	dialog, err := mod.agentsListDialog(opts)
	if err != nil {
		t.Fatal(err)
	}
	if dialog.Rows[0].Detail != "connected · 2 tabs" ||
		!strings.Contains(dialog.Rows[0].Description, "tabs: Fix the bug, Second tab") {
		t.Errorf("row with tabs = %+v, want connected · 2 tabs and the titles", dialog.Rows[0])
	}

	// Restart: a fresh module with the server stopped still
	// lists both, disconnected, and does not start anything.
	if err := mod.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	fresh := &Module{}
	section, err = fresh.Settings(settingsOpts(dir))
	if err != nil {
		t.Fatal(err)
	}
	if got := rowByID(t, section, rowAgents); got.Detail != "2 linked · 0 connected" {
		t.Errorf("agents row stopped = %+v, want 2 linked · 0 connected", got)
	}
	dialog, err = fresh.agentsListDialog(settingsOpts(dir))
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status().Running {
		t.Error("opening the list started the server")
	}
	if dialog.Note != "server stopped — start it with /start-mcp" || len(dialog.Rows) != 2 {
		t.Fatalf("stopped list = %+v, want the stopped note and 2 rows", dialog)
	}
	for _, r := range dialog.Rows {
		if !r.Muted || r.Tone != module.RowToneMuted || !strings.HasPrefix(r.Detail, "last seen ") {
			t.Errorf("stopped row = %+v, want muted last-seen", r)
		}
	}
	if dialog.Rows[0].Label != "ChatGPT" || dialog.Rows[1].Label != "Claude" {
		t.Errorf("row order = %q, %q; want first-seen order", dialog.Rows[0].Label, dialog.Rows[1].Label)
	}
}

func TestAgentsReinitializeUpdatesEntry(t *testing.T) {
	dir := t.TempDir()
	_, _, info := startAgentsModule(t, dir)
	initializeAs(t, info.URL, "ChatGPT", "1.0")
	before := registryEntries(t, dir)
	// Same identity (normalized name), new casing and version.
	initializeAs(t, info.URL, "CHATGPT", "1.1")
	entries := registryEntries(t, dir)
	if len(entries) != 1 {
		t.Fatalf("registry = %v, want one entry updated in place", entries)
	}
	if entries[0]["reported_name"] != "CHATGPT" || entries[0]["version"] != "1.1" {
		t.Errorf("entry = %v, want reported name/version updated", entries[0])
	}
	if entries[0]["first_seen"] != before[0]["first_seen"] {
		t.Errorf("first_seen changed: %v -> %v", before[0]["first_seen"], entries[0]["first_seen"])
	}
}

func TestAgentsForgetAndReconnectRecreates(t *testing.T) {
	dir := t.TempDir()
	mod, _, info := startAgentsModule(t, dir)
	chatgpt := initializeAs(t, info.URL, "ChatGPT", "1.0")
	task := toolJSON(t, chatgpt.tool("start_task", map[string]any{"prompt": "hello"}))
	opts := settingsOpts(dir)
	dialog, err := mod.agentsListDialog(opts)
	if err != nil || len(dialog.Rows) != 1 {
		t.Fatalf("list = %+v, %v; want one row", dialog, err)
	}

	result, err := mod.ListAction(context.Background(), newFakeHost(), opts, "forget-agent", dialog.Rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.List == nil || len(result.List.Rows) != 0 {
		t.Fatalf("list after forget = %+v, want empty", result.List)
	}
	if !strings.Contains(result.Message, "Forgot linked agent ChatGPT") {
		t.Errorf("message = %q, want the forget named", result.Message)
	}
	if entries := registryEntries(t, dir); len(entries) != 0 {
		t.Fatalf("registry after forget = %v, want empty", entries)
	}
	// Tabs and tasks are untouched: the task still polls and
	// the tab is still the client's.
	got := toolJSON(t, chatgpt.tool("get_task", map[string]any{"task_id": task["task_id"], "wait_seconds": 0}))
	if got["task_id"] != task["task_id"] {
		t.Errorf("get_task after forget = %v, want the task intact", got)
	}
	sessions := toolJSON(t, chatgpt.tool("list_sessions", map[string]any{}))
	yours := 0
	for _, raw := range sessions["sessions"].([]any) {
		if raw.(map[string]any)["yours"] == true {
			yours++
		}
	}
	if yours != 1 {
		t.Errorf("own tabs after forget = %d, want 1 untouched", yours)
	}
	// A task from the still-connected client does not undo
	// the forget; reconnecting (initialize) recreates it as a
	// new agent with a fresh count.
	toolJSON(t, chatgpt.tool("start_task", map[string]any{"prompt": "again"}))
	if entries := registryEntries(t, dir); len(entries) != 0 {
		t.Fatalf("registry after task while forgotten = %v, want still empty", entries)
	}
	initializeAs(t, info.URL, "ChatGPT", "1.0")
	entries := registryEntries(t, dir)
	if len(entries) != 1 || entries[0]["tasks_total"] != float64(0) {
		t.Fatalf("registry after reconnect = %v, want one fresh entry", entries)
	}

	// Forget while stopped persists to disk.
	if err := mod.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	fresh := &Module{}
	dialog, err = fresh.agentsListDialog(opts)
	if err != nil || len(dialog.Rows) != 1 {
		t.Fatalf("stopped list = %+v, %v; want one row", dialog, err)
	}
	if _, err := fresh.ListAction(context.Background(), newFakeHost(), opts, "forget-agent", dialog.Rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if entries := registryEntries(t, dir); len(entries) != 0 {
		t.Fatalf("registry after stopped forget = %v, want empty", entries)
	}
	if doc := readAgentsDoc(t, dir); doc["token"] != agentsTestToken || doc["futureOAuth"] == nil {
		t.Errorf("stopped forget lost token/unknown key: %v", doc)
	}
}

func TestAgentsEmptyStateCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	mod := &Module{}
	opts := settingsOpts(dir)
	section, err := mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowByID(t, section, rowAgents); got.Detail != "0 linked · 0 connected" {
		t.Errorf("agents row = %+v, want 0 linked · 0 connected", got)
	}
	result, err := mod.SettingAction(context.Background(), newFakeHost(), opts, rowAgents, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.List == nil || len(result.List.Rows) != 0 ||
		len(result.List.EmptyLines) != 1 ||
		result.List.EmptyLines[0] != "No linked agents yet — connect a client with the URL from /start-mcp." {
		t.Fatalf("empty list = %+v, want the empty state and no Add row", result.List)
	}
	if _, err := os.Stat(filepath.Join(dir, secretsFile)); !os.IsNotExist(err) {
		t.Errorf("opening settings/list created %s (err %v), want nothing on disk", secretsFile, err)
	}
}

func TestAgentsDamagedRegistryIsVisibleAndKept(t *testing.T) {
	for _, body := range []string{
		`{"token":"` + agentsTestToken + `","agents":"nope"}`,
		`{"token":"` + agentsTestToken + `","agents":[{"reported_name":"X"}]}`,
		`{"token":"` + agentsTestToken + `","agents":[{"id":"a"},{"id":"a"}]}`,
		`{broken`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, secretsFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		mod := &Module{}
		section, err := mod.Settings(settingsOpts(dir))
		if err != nil {
			t.Fatal(err)
		}
		if got := rowByID(t, section, rowAgents); got.Detail != "unavailable" ||
			!strings.Contains(got.Description, "damaged") {
			t.Errorf("body %s: agents row = %+v, want unavailable with the damage named", body, got)
		}
		if !strings.Contains(section.Note, "damaged") {
			t.Errorf("body %s: note = %q, want the damage visible", body, section.Note)
		}
		result, err := mod.SettingAction(context.Background(), newFakeHost(), settingsOpts(dir), rowAgents, "")
		if err != nil {
			t.Fatal(err)
		}
		if result.List != nil || !strings.Contains(result.Message, "damaged") {
			t.Errorf("body %s: action = %+v, want a visible error, no list", body, result)
		}
		if _, err := mod.Start(newFakeHost(), settingsOpts(dir)); err == nil {
			t.Errorf("body %s: Start succeeded over a damaged registry", body)
		}
		data, err := os.ReadFile(filepath.Join(dir, secretsFile))
		if err != nil || string(data) != body {
			t.Errorf("body %s: file overwritten with %q", body, data)
		}
	}
}

func TestAgentsImplicitCallerIsNotLinked(t *testing.T) {
	dir := t.TempDir()
	_, _, info := startAgentsModule(t, dir)
	// A session-less caller never initializes: it can work,
	// but linking happens on initialize.
	result := implicitTool(t, info.URL, agentsTestToken, "curl/8.0", "get_status", map[string]any{})
	toolJSON(t, result)
	result = implicitTool(t, info.URL, agentsTestToken, "curl/8.0", "start_task", map[string]any{"prompt": "hi"})
	toolJSON(t, result)
	if entries := registryEntries(t, dir); len(entries) != 0 {
		t.Fatalf("registry = %v, want empty for a session-less caller", entries)
	}
}

func TestLastSeenAgo(t *testing.T) {
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	cases := []struct {
		ago  time.Duration
		want string
	}{
		{10 * time.Second, "just now"},
		{5 * time.Minute, "5m ago"},
		{2 * time.Hour, "2h ago"},
		{3 * 24 * time.Hour, "3d ago"},
	}
	for _, c := range cases {
		if got := lastSeenAgo(now.Add(-c.ago), now); got != c.want {
			t.Errorf("lastSeenAgo(-%v) = %q, want %q", c.ago, got, c.want)
		}
	}
	if got := lastSeenAgo(time.Time{}, now); got != "never" {
		t.Errorf("lastSeenAgo(zero) = %q, want never", got)
	}
}
