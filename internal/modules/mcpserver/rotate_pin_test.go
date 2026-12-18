package mcpserver

// Tests for PIN regeneration (phase 4 + short dialogs):
// /start-mcp takes no arguments, the settings Regenerate PIN
// row and the dialog Ctrl+R rotate the global token only —
// old token 401 at once, created PINs unaffected, tunnel host
// unchanged, auto-linked agents keep identity/custom
// name/tasks — stopped rotation mints for the next start, and
// the connection dialogs stay short. Real HTTP, fake host and
// fake tunnel, no real account.

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/gradio"
	"github.com/ThowiLabs/gopencode/internal/gradio/fakefrp"
	"github.com/ThowiLabs/gopencode/internal/module"
)

func tokenOf(t *testing.T, copyText string) string {
	t.Helper()
	parts := strings.Split(copyText, "?token=")
	if len(parts) != 2 || parts[1] == "" {
		t.Fatalf("copy text %q carries no token", copyText)
	}
	return parts[1]
}

func TestStartMCPTakesNoArguments(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	if err := os.WriteFile(filepath.Join(dir, secretsFile),
		[]byte(`{"token":"`+agentsTestToken+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mod := &Module{}
	host := newFakeHost()
	opts := settingsOpts(dir)
	for _, c := range mod.Commands() {
		if c.Name == "start-mcp" && c.TakesArgs {
			t.Fatal("/start-mcp still declares TakesArgs")
		}
	}
	for _, arg := range []string{"--rotate-token", "--bogus", "anything"} {
		_, err := mod.RunCommand(context.Background(), host, opts, "start-mcp", []string{arg})
		if err == nil || !strings.Contains(err.Error(), "/start-mcp takes no arguments") ||
			!strings.Contains(err.Error(), "/settings → Advanced → Modules → MCP server") {
			t.Fatalf("/start-mcp %s error = %v, want the no-arguments pointer to settings", arg, err)
		}
	}
	if mod.Status().Running {
		t.Fatal("a refused /start-mcp started the server")
	}
	store, err := loadStore(dir)
	if err != nil || store.Token() != agentsTestToken {
		t.Fatalf("token after refused arguments = %q, %v; want unchanged", store.Token(), err)
	}
}

func TestRegeneratePINSettingsRunningMigratesIdentity(t *testing.T) {
	dir := t.TempDir()
	mod, host, info := startAgentsModule(t, dir)
	opts := settingsOpts(dir)

	created := createClientViaStore(t, mod, "Trabajo", false).agent
	global := initializeAs(t, info.URL, "ChatGPT", "1.0")
	oldID := stableClientID("chatgpt", agentsTestToken)
	mod.mu.Lock()
	srv := mod.server
	mod.mu.Unlock()
	if _, err := srv.store.RenameAgent(oldID, "Mi ChatGPT", false); err != nil {
		t.Fatal(err)
	}
	task := toolJSON(t, global.tool("start_task", map[string]any{"prompt": "hello"}))
	taskID, sessionID := task["task_id"].(string), task["session_id"].(string)
	opts.Sessions = []module.SessionInfo{
		{ID: sessionID, Title: "Mi ChatGPT", ClientID: oldID, ClientName: "Mi ChatGPT"},
	}

	section, err := mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	row := rowByID(t, section, rowRegenerate)
	if row.Label != "Regenerate PIN" || !row.Confirm ||
		row.ConfirmLabel != "Press Enter again to regenerate PIN" ||
		!strings.Contains(row.ConfirmDescription, "disconnected") {
		t.Fatalf("regenerate row = %+v, want the two-step confirm row", row)
	}

	// Unconfirmed dispatch never rotates.
	result, err := mod.SettingAction(context.Background(), host, opts, rowRegenerate, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Dialog != nil || srv.store.Token() != agentsTestToken {
		t.Fatal("unconfirmed Regenerate PIN rotated")
	}

	result, err = mod.SettingAction(context.Background(), host, opts, rowRegenerate, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Dialog == nil || result.Status == nil || !result.Status.Running {
		t.Fatalf("rotate result = %+v, want the new-URL dialog and running status", result)
	}
	newToken := tokenOf(t, result.Dialog.CopyText)
	if newToken == agentsTestToken {
		t.Fatal("rotation kept the same token")
	}
	if result.Trace != rotationTrace || result.TraceActor.Name != "user" ||
		strings.Contains(result.Trace, newToken) || strings.Contains(result.Message, newToken) {
		t.Fatalf("trace/message = %q/%q actor %+v, want the green trace without the token", result.Trace, result.Message, result.TraceActor)
	}
	newID := stableClientID("chatgpt", newToken)
	foundMigration := false
	for _, mig := range result.ClientMigrations {
		if mig.FromID == oldID && mig.ToID == newID {
			foundMigration = true
		}
		if mig.FromID == created.ID {
			t.Fatalf("created client migrated: %+v", mig)
		}
	}
	if !foundMigration {
		t.Fatalf("migrations = %+v, want %s -> %s", result.ClientMigrations, oldID, newID)
	}
	// Short dialog with the Ctrl+R key action.
	joined := strings.Join(result.Dialog.Lines, "\n")
	if !strings.Contains(joined, "global token") || !strings.Contains(joined, fullAccessLine) ||
		strings.Contains(joined, "Bearer") || strings.Contains(joined, "Preferences:") ||
		len(result.Dialog.Lines) > 5 {
		t.Fatalf("dialog not short:\n%s", joined)
	}
	if len(result.Dialog.KeyActions) != 1 || result.Dialog.KeyActions[0].Key != "ctrl+r" ||
		!result.Dialog.KeyActions[0].Confirm {
		t.Fatalf("dialog key actions = %+v, want Ctrl+R confirm", result.Dialog.KeyActions)
	}

	// The TUI applies the migrations to host ownership; the
	// fake host does the same here.
	host.mu.Lock()
	for id, info := range host.byID {
		for _, mig := range result.ClientMigrations {
			if info.ClientID == mig.FromID {
				info.ClientID = mig.ToID
				host.byID[id] = info
			}
		}
	}
	for _, mig := range result.ClientMigrations {
		if def, ok := host.defaults[mig.FromID]; ok {
			host.defaults[mig.ToID] = def
			delete(host.defaults, mig.FromID)
		}
	}
	host.mu.Unlock()

	// Old token dead at once; created PIN untouched; new works.
	if code := postStatus(t, info.URL, agentsTestToken); code != http.StatusUnauthorized {
		t.Fatalf("old token after rotation: HTTP %d, want 401", code)
	}
	if code := postStatus(t, info.URL, created.PIN); code != http.StatusOK {
		t.Fatalf("created PIN after rotation: HTTP %d, want 200", code)
	}
	reconnected := &rpcClient{t: t, base: info.URL, token: newToken}
	reconnected.initialize("ChatGPT", "2025-03-26")
	got := toolJSON(t, reconnected.tool("get_task", map[string]any{"task_id": taskID, "wait_seconds": 0}))
	if got["task_id"] != taskID {
		t.Fatalf("get_task after rotation = %v, want the same task", got)
	}
	status := toolJSON(t, reconnected.tool("get_status", map[string]any{}))
	clients := clientsByName(t, status)
	if entry, ok := clients["Mi ChatGPT"]; !ok || entry["reported_name"] != "ChatGPT" {
		t.Fatalf("get_status clients = %v, want Mi ChatGPT (reported ChatGPT)", clients)
	}
	sessions := toolJSON(t, reconnected.tool("list_sessions", map[string]any{}))
	yours := false
	for _, raw := range sessions["sessions"].([]any) {
		entry := raw.(map[string]any)
		if entry["id"] == sessionID && entry["yours"] == true {
			yours = true
		}
	}
	if !yours {
		t.Fatalf("list_sessions after rotation = %v, want the old tab still yours", sessions)
	}

	// Registry: linked entry re-keyed with custom name and task
	// count; created entry byte-identical identity and PIN.
	var linked, createdAfter map[string]any
	for _, entry := range registryEntries(t, dir) {
		if entry["pin"] != nil && entry["pin"] != "" {
			createdAfter = entry
		} else {
			linked = entry
		}
	}
	if linked == nil || linked["id"] != newID || linked["custom_name"] != "Mi ChatGPT" ||
		linked["tasks_total"] != float64(1) {
		t.Fatalf("linked entry after rotation = %v, want %s Mi ChatGPT 1 task", linked, newID)
	}
	if createdAfter == nil || createdAfter["id"] != created.ID || createdAfter["pin"] != created.PIN {
		t.Fatalf("created entry after rotation = %v, want untouched", createdAfter)
	}
}

func TestRegeneratePINStoppedMintsForNextStart(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	if err := os.WriteFile(filepath.Join(dir, secretsFile),
		[]byte(`{"token":"`+agentsTestToken+`","agents":[{"id":"`+
			stableClientID("chatgpt", agentsTestToken)+
			`","reported_name":"ChatGPT","custom_name":"Mi ChatGPT","tasks_total":3}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mod := &Module{}
	host := newFakeHost()
	opts := settingsOpts(dir)
	section, err := mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if row := rowByID(t, section, rowRegenerate); !row.Confirm {
		t.Fatalf("stopped regenerate row = %+v, want present and confirm", row)
	}
	result, err := mod.SettingAction(context.Background(), host, opts, rowRegenerate, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Dialog != nil || mod.Status().Running {
		t.Fatal("stopped rotation opened a dialog or started the server")
	}
	if result.Section == nil || !strings.Contains(result.Section.Note, "start the server to copy the new URL") {
		t.Fatalf("stopped rotation note = %+v", result.Section)
	}
	if result.Trace != rotationTrace {
		t.Fatalf("stopped rotation trace = %q", result.Trace)
	}
	store, err := loadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	newToken := store.Token()
	if newToken == "" || newToken == agentsTestToken {
		t.Fatal("stopped rotation did not mint a new token")
	}
	entries := registryEntries(t, dir)
	if len(entries) != 1 || entries[0]["id"] != stableClientID("chatgpt", newToken) ||
		entries[0]["custom_name"] != "Mi ChatGPT" || entries[0]["tasks_total"] != float64(3) {
		t.Fatalf("registry after stopped rotation = %v, want migrated entry", entries)
	}
	// Next start serves the new token; the old one is dead.
	info, err := mod.Start(host, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mod.Stop(context.Background()) })
	if code := postStatus(t, info.URL, agentsTestToken); code != http.StatusUnauthorized {
		t.Fatalf("old token at next start: HTTP %d, want 401", code)
	}
	if code := postStatus(t, info.URL, newToken); code != http.StatusOK {
		t.Fatalf("new token at next start: HTTP %d, want 200", code)
	}
}

func TestDialogCtrlRRotatesAndKeepsTunnelHost(t *testing.T) {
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

	mod, host, _, oldToken := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60}}`)
	opts := module.StartOptions{WorkingDir: "/work", AppVersion: "dev-test"}
	deadline := time.Now().Add(15 * time.Second)
	for mod.Status().PublicURL == "" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if mod.Status().PublicURL == "" {
		t.Fatal("fake tunnel never came up")
	}
	res, err := mod.RunCommand(context.Background(), host, opts, "start-mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	publicBefore := res.Dialog.CopyText
	if !strings.HasPrefix(publicBefore, fake.URL+"/mcp?token=") {
		t.Fatalf("dialog copy = %q, want the fake public URL", publicBefore)
	}

	// Unconfirmed DialogAction never rotates.
	res, err = mod.DialogAction(context.Background(), host, opts, "mcp-server", rotatePINAction, false)
	if err != nil {
		t.Fatal(err)
	}
	if tokenOf(t, res.Dialog.CopyText) != oldToken {
		t.Fatal("unconfirmed Ctrl+R rotated")
	}

	res, err = mod.DialogAction(context.Background(), host, opts, "mcp-server", rotatePINAction, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Dialog == nil || res.Dialog.ID != "mcp-server" {
		t.Fatalf("rotated dialog = %+v, want same dialog refreshed in place", res.Dialog)
	}
	newToken := tokenOf(t, res.Dialog.CopyText)
	if newToken == oldToken {
		t.Fatal("Ctrl+R rotation kept the same token")
	}
	if want := fake.URL + "/mcp?token=" + newToken; res.Dialog.CopyText != want {
		t.Fatalf("rotated copy = %q, want same tunnel host %q", res.Dialog.CopyText, want)
	}
	if res.Trace != rotationTrace || strings.Contains(res.Trace, newToken) {
		t.Fatalf("trace = %q, want the rotation trace without the token", res.Trace)
	}
	base := mod.Status().URL
	if code := postStatus(t, base, oldToken); code != http.StatusUnauthorized {
		t.Fatalf("old token after Ctrl+R: HTTP %d, want 401", code)
	}
	if code := postStatus(t, base, newToken); code != http.StatusOK {
		t.Fatalf("new token after Ctrl+R: HTTP %d, want 200", code)
	}
	// The per-client dialog never declares Ctrl+R.
	mod.mu.Lock()
	srv := mod.server
	mod.mu.Unlock()
	client := srv.clientDialog(agentRecord{ID: "created:x", CustomName: "Trabajo", PIN: "pin-123"})
	if len(client.KeyActions) != 0 {
		t.Fatalf("client dialog key actions = %+v, want none", client.KeyActions)
	}
	joined := strings.Join(client.Lines, "\n")
	if !strings.Contains(joined, "own PIN") || !strings.Contains(joined, fullAccessLine) ||
		strings.Contains(joined, "Bearer") || strings.Contains(joined, "revokes") ||
		strings.Contains(joined, "reported") || len(client.Lines) > 5 {
		t.Fatalf("client dialog not short:\n%s", joined)
	}
}
