package mcpserver

// Tests for /login-mcp (login.go): the module-contributed
// command opens the MCP clients list (created + linked,
// distinguishable, Add row last), Add prompts for a name,
// creates the PIN, starts a stopped server and shows the
// connection dialog with the PIN URL, c shows it again,
// duplicate names arm the two-Enter replace, delete revokes
// the PIN, and the settings list shares the implementation.
// Real HTTP, fake host, no real account.

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func loginMCPOpts(dir string) module.StartOptions {
	return module.StartOptions{ConfigDir: dir, WorkingDir: "/work", AppVersion: "dev-test"}
}

func writeTunnelOffSettings(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

// addClientViaPrompt drives Add row -> prompt -> submit.
func addClientViaPrompt(t *testing.T, mod *Module, host module.TaskHost, opts module.StartOptions, name string, confirmed bool) module.CommandResult {
	t.Helper()
	enter, err := mod.ListAction(context.Background(), host, opts, "add-client", "add-client")
	if err != nil {
		t.Fatal(err)
	}
	if enter.Prompt == nil || enter.Prompt.Title != "Add MCP client" || enter.Prompt.RowID != "add-client" {
		t.Fatalf("Add Enter = %+v, want the Add prompt", enter.Prompt)
	}
	result, err := mod.PromptAction(context.Background(), host, opts, "add-client", name, confirmed)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestLoginMCPAddStartsServerAndShowsPINURL(t *testing.T) {
	dir := t.TempDir()
	writeTunnelOffSettings(t, dir)
	if err := os.WriteFile(filepath.Join(dir, secretsFile),
		[]byte(`{"token":"`+agentsTestToken+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mod := &Module{}
	host := newFakeHost()
	opts := loginMCPOpts(dir)
	defer func() { _ = mod.Stop(context.Background()) }()

	// The command is module-contributed and opens the list
	// without starting the server: Add row only, stopped
	// note naming Add/c as the start.
	found := false
	for _, c := range mod.Commands() {
		if c.Name == "login-mcp" {
			found = true
		}
	}
	if !found {
		t.Fatal("login-mcp not in the module commands")
	}
	result, err := mod.RunCommand(context.Background(), host, opts, "login-mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if mod.Status().Running {
		t.Fatal("opening /login-mcp started the server")
	}
	if result.List == nil || result.List.Title != "MCP clients" ||
		len(result.List.Rows) != 1 || result.List.Rows[0].Label != "Add MCP client" ||
		result.List.Rows[0].EnterAction != "add-client" ||
		!strings.Contains(result.List.Note, "server stopped") {
		t.Fatalf("empty /login-mcp list = %+v, want Add row and the stopped note", result.List)
	}
	if _, err := mod.RunCommand(context.Background(), host, opts, "login-mcp", []string{"x"}); err == nil {
		t.Fatal("/login-mcp with arguments accepted")
	}

	// Empty and invalid names keep the prompt open.
	for _, bad := range []string{"", "  ", "José"} {
		result = addClientViaPrompt(t, mod, host, opts, bad, false)
		if result.Prompt == nil || result.Prompt.Error == "" {
			t.Fatalf("add %q = %+v, want the prompt open with an error", bad, result.Prompt)
		}
	}
	if mod.Status().Running {
		t.Fatal("a refused Add started the server")
	}

	// Add Trabajo: PIN created, server started, connection
	// dialog over the refreshed list with the PIN URL.
	result = addClientViaPrompt(t, mod, host, opts, "Trabajo", false)
	if !mod.Status().Running {
		t.Fatal("Add did not start the stopped server")
	}
	if result.Dialog == nil || result.List == nil || result.Status == nil || !result.Status.Running {
		t.Fatalf("add result = %+v, want dialog over list with running status", result)
	}
	if !strings.Contains(result.Message, "Created MCP client Trabajo") {
		t.Errorf("message = %q, want the creation named", result.Message)
	}
	entries := registryEntries(t, dir)
	if len(entries) != 1 || entries[0]["custom_name"] != "Trabajo" || entries[0]["pin"] == "" {
		t.Fatalf("registry = %v, want Trabajo with a PIN", entries)
	}
	pin := entries[0]["pin"].(string)
	if !strings.Contains(result.Dialog.CopyText, "?token="+pin) ||
		result.Dialog.Title != "MCP client · Trabajo" ||
		!strings.HasPrefix(result.Dialog.ID, "mcp-client:") {
		t.Errorf("dialog = %+v, want the Trabajo PIN URL", result.Dialog)
	}
	joined := strings.Join(result.Dialog.Lines, "\n")
	if !strings.Contains(joined, "its own PIN") || !strings.Contains(joined, "FULL ACCESS") ||
		!strings.Contains(joined, "revokes this PIN") {
		t.Errorf("dialog lines missing PIN/full-access/revoke guidance:\n%s", joined)
	}
	if len(result.List.Rows) != 2 || result.List.Rows[0].Label != "Trabajo" ||
		result.List.Rows[1].Label != "Add MCP client" ||
		result.List.SelectedID != result.List.Rows[0].ID {
		t.Fatalf("list after add = %+v, want Trabajo selected, Add last", result.List.Rows)
	}
	row := result.List.Rows[0]
	if row.AltAction != "client-url:login-mcp" || row.AltLabel != "connection URL" ||
		row.EnterAction != "rename-agent:login-mcp" || row.DeleteAction != "forget-agent:login-mcp" {
		t.Errorf("created row actions = %+v, want edit/c/delete in the login-mcp variant", row)
	}

	// The PIN connects as Trabajo; the list then shows it
	// connected and distinguishable from a linked agent.
	info := mod.Status()
	trabajo := initializeWithPIN(t, info.URL, pin, "ChatGPT")
	task := toolJSON(t, trabajo.tool("start_task", map[string]any{"prompt": "hello"}))
	global := initializeAs(t, info.URL, "Claude", "1.0")
	_ = global
	opts.Sessions = []module.SessionInfo{
		{ID: task["session_id"].(string), Title: "Trabajo", ClientID: row.ID, ClientName: "Trabajo"},
	}
	dialog, err := mod.clientsListDialog(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(dialog.Rows) != 3 {
		t.Fatalf("rows = %+v, want Trabajo, Claude, Add", dialog.Rows)
	}
	if dialog.Rows[0].Detail != "created · connected · 1 tab · edit name" ||
		dialog.Rows[1].Label != "Claude" ||
		dialog.Rows[1].Detail != "linked · connected · edit name" ||
		dialog.Rows[1].AltAction != "" {
		t.Errorf("rows = %+v / %+v, want created vs linked distinguishable", dialog.Rows[0], dialog.Rows[1])
	}

	// c shows the URL again (same PIN), from either list.
	for _, action := range []string{"client-url:login-mcp", "client-url"} {
		result, err = mod.ListAction(context.Background(), host, opts, action, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if result.Dialog == nil || !strings.Contains(result.Dialog.CopyText, "?token="+pin) {
			t.Fatalf("c via %q = %+v, want the PIN URL dialog again", action, result.Dialog)
		}
	}

	// Edit the name from /login-mcp: returns to the same
	// list, PIN and identity unchanged.
	enter, err := mod.ListAction(context.Background(), host, opts, "rename-agent:login-mcp", row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if enter.Prompt == nil || enter.Prompt.Title != "Edit client name" || enter.Prompt.Initial != "Trabajo" {
		t.Fatalf("edit prompt = %+v, want prefilled Trabajo", enter.Prompt)
	}
	result, err = mod.PromptAction(context.Background(), host, opts, enter.Prompt.RowID, "Oficina", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.List == nil || result.List.Title != "MCP clients" || result.List.Rows[0].Label != "Oficina" {
		t.Fatalf("list after edit = %+v, want Oficina in MCP clients", result.List)
	}
	answer := toolJSON(t, trabajo.tool("get_status", map[string]any{}))
	if clients := clientsByName(t, answer); clients["Oficina"] == nil {
		t.Errorf("clients after edit = %v, want Oficina live", answer["clients"])
	}

	// Duplicate create arms, then replaces: the displaced
	// created client's PIN dies, no two same names.
	result = addClientViaPrompt(t, mod, host, opts, "oficina", false)
	if result.Prompt == nil || !result.Prompt.Confirm ||
		!strings.Contains(result.Prompt.Note, "PIN will stop working") {
		t.Fatalf("duplicate add = %+v, want the armed note", result.Prompt)
	}
	result = addClientViaPrompt(t, mod, host, opts, "oficina", true)
	if result.Dialog == nil || !strings.Contains(result.Message, "was deleted and its PIN no longer works") {
		t.Fatalf("confirmed duplicate add = %+v / %q, want replacement named", result.Dialog, result.Message)
	}
	if got := postStatus(t, info.URL, pin); got != http.StatusUnauthorized {
		t.Errorf("displaced PIN status = %d, want 401", got)
	}
	entries = registryEntries(t, dir)
	names := map[string]int{}
	for _, e := range entries {
		names[strings.ToLower(e["custom_name"].(string))]++
	}
	if names["oficina"] != 1 {
		t.Errorf("registry = %v, want exactly one oficina", entries)
	}

	// Delete (the two-step is the host's ConfirmDelete):
	// PIN revoked at once, global client untouched.
	dialog, err = mod.clientsListDialog(opts)
	if err != nil {
		t.Fatal(err)
	}
	var createdID, newPIN string
	for _, e := range entries {
		if e["pin"] != nil && e["pin"] != "" {
			createdID = e["id"].(string)
			newPIN = e["pin"].(string)
		}
	}
	result, err = mod.ListAction(context.Background(), host, opts, "forget-agent:login-mcp", createdID)
	if err != nil {
		t.Fatal(err)
	}
	if result.List == nil || result.List.Title != "MCP clients" ||
		!strings.Contains(result.Message, "PIN no longer works") {
		t.Fatalf("delete = %+v / %q, want back in MCP clients, revocation named", result.List, result.Message)
	}
	if got := postStatus(t, info.URL, newPIN); got != http.StatusUnauthorized {
		t.Errorf("deleted PIN status = %d, want 401", got)
	}
	toolJSON(t, global.tool("get_status", map[string]any{}))
}

func TestLoginMCPStoppedAndDisabled(t *testing.T) {
	dir := t.TempDir()
	writeTunnelOffSettings(t, dir)
	if err := os.WriteFile(filepath.Join(dir, secretsFile),
		[]byte(`{"token":"`+agentsTestToken+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mod := &Module{}
	host := newFakeHost()
	opts := loginMCPOpts(dir)
	defer func() { _ = mod.Stop(context.Background()) }()

	// Create while running, stop, then c restarts the
	// server and shows the URL.
	result := addClientViaPrompt(t, mod, host, opts, "Trabajo", false)
	rowID := result.List.SelectedID
	if err := mod.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	dialog, err := mod.clientsListDialog(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dialog.Note, "server stopped") || mod.Status().Running {
		t.Fatalf("stopped list note = %q running=%v, want stopped and not started", dialog.Note, mod.Status().Running)
	}
	result, err = mod.ListAction(context.Background(), host, opts, "client-url:login-mcp", rowID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Dialog == nil || !mod.Status().Running {
		t.Fatalf("c while stopped = %+v running=%v, want dialog and server started", result.Dialog, mod.Status().Running)
	}

	// Disabled: c from the settings list refuses to start,
	// the list returns with the reason.
	if err := mod.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	disabled := opts
	disabled.ModuleDisabled = true
	result, err = mod.ListAction(context.Background(), host, disabled, "client-url", rowID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Dialog != nil || mod.Status().Running ||
		!strings.Contains(result.Message, "disabled") {
		t.Fatalf("c while disabled = %+v running=%v, want refusal, still stopped", result, mod.Status().Running)
	}

	// The settings summary counts created apart.
	section, err := mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowByID(t, section, rowAgents); got.Detail != "1 created · 0 linked · 0 connected" {
		t.Errorf("agents row = %+v, want created counted apart", got)
	}
	// Refresh rebuilds either face.
	for _, action := range []string{"refresh-list:settings", "refresh-list:login-mcp"} {
		result, err = mod.ListAction(context.Background(), host, opts, action, "")
		if err != nil || result.List == nil {
			t.Fatalf("%s = %+v, %v; want the rebuilt list", action, result, err)
		}
	}
}
