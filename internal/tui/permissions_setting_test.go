package tui

// Tests for the base /settings "Permissions" row (the Fallo 1 fix):
// the row used to be visual-only — Enter cycled the value and never
// applied it, and it always showed "prompt" on open. The row now
// applies and persists the mode, shows the saved mode on open, and
// stays in sync with the Advanced screen. Plus the end-to-end turn
// proof: full access runs read/shell/write without any permission
// ask, ask mode opens the panel (an ask reaches the turn's gate).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// openBaseSettings opens /settings and filters to the Permissions
// row (like openAdvancedSettings in advanced_test.go).
func openBaseSettings(t *testing.T) Model {
	t.Helper()
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	m = typeText(t, m, "permissions")
	return m
}

// basePermissionsValue is the base /settings Permissions row's
// current value ("prompt" / "auto accept").
func basePermissionsValue(m Model) string {
	for _, s := range m.settings {
		if s.section == "Session" && s.title == "Permissions" {
			return s.values[s.idx]
		}
	}
	return ""
}

func TestBaseSettingsPermissionsAppliesMode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := openBaseSettings(t)
	if got := basePermissionsValue(m); got != "prompt" {
		t.Fatalf("Permissions row = %q, want prompt by default", got)
	}
	// Enter cycles prompt -> auto accept and applies it.
	m = press(t, m, tea.KeyEnter)
	if m.permMode != permFull {
		t.Fatalf("permMode = %q after Enter, want full access", m.permMode)
	}
	if got := basePermissionsValue(m); got != "auto accept" {
		t.Errorf("Permissions row = %q after Enter, want auto accept", got)
	}
	if got := loadPermissionsMode(); got != permFull {
		t.Errorf("loadPermissionsMode() = %q, want full access", got)
	}
	// The Advanced screen follows: it must not still say "ask".
	if m.advancedSettings[0].idx != 1 {
		t.Errorf("advanced Permissions mode idx = %d, want 1 (full access)", m.advancedSettings[0].idx)
	}
	// The row stays visible as "auto accept" in the dialog.
	view := render120x32(t, m)
	if !strings.Contains(stripANSI(view), "auto accept") {
		t.Error("settings dialog must show auto accept after Enter")
	}
	// Enter again cycles back to ask and persists that too.
	m = press(t, m, tea.KeyEnter)
	if m.permMode != permAsk {
		t.Fatalf("permMode = %q after second Enter, want ask", m.permMode)
	}
	if got := basePermissionsValue(m); got != "prompt" {
		t.Errorf("Permissions row = %q after second Enter, want prompt", got)
	}
	if got := loadPermissionsMode(); got != permAsk {
		t.Errorf("loadPermissionsMode() = %q after second Enter, want ask", got)
	}
	if m.advancedSettings[0].idx != 0 {
		t.Errorf("advanced Permissions mode idx = %d, want 0 (ask)", m.advancedSettings[0].idx)
	}
}

func TestBaseSettingsPermissionsShowsSavedMode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// The user saved "auto accept" in a previous run.
	savePermissionsMode(permFull)
	m := openBaseSettings(t)
	if m.permMode != permFull {
		t.Fatalf("permMode = %q, want the saved full access", m.permMode)
	}
	if got := basePermissionsValue(m); got != "auto accept" {
		t.Errorf("Permissions row = %q on open, want the saved auto accept", got)
	}
	view := render120x32(t, m)
	if !strings.Contains(stripANSI(view), "auto accept") {
		t.Error("settings dialog must show the saved auto accept on open")
	}
}

func TestPermissionsModeSyncsBothWays(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// Advanced -> base: Enter on the Advanced row, then open the
	// base dialog: its Permissions row must show auto accept.
	m := openAdvancedSettings(t)
	m = press(t, m, tea.KeyEnter)
	if m.permMode != permFull {
		t.Fatalf("permMode = %q, want full access", m.permMode)
	}
	m = press(t, m, tea.KeyEscape) // back to base /settings
	if m.dialog.kind != dialogSettings {
		t.Fatalf("dialog = %v after Esc, want base settings", m.dialog.kind)
	}
	if got := basePermissionsValue(m); got != "auto accept" {
		t.Errorf("base Permissions row = %q after Advanced change, want auto accept", got)
	}
	// Base -> advanced: Enter on the base row (back to ask), then
	// reopen /settings -> Advanced: its row must show ask.
	m = typeText(t, m, "permissions")
	m = press(t, m, tea.KeyEnter)
	if m.permMode != permAsk {
		t.Fatalf("permMode = %q, want ask", m.permMode)
	}
	m = press(t, m, tea.KeyEscape) // close the settings dialog
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	m = typeText(t, m, "advanced")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogAdvancedSettings {
		t.Fatalf("dialog = %v, want the advanced settings dialog", m.dialog.kind)
	}
	if m.advancedSettings[0].idx != 0 {
		t.Errorf("advanced Permissions mode idx = %d, want 0 (ask)", m.advancedSettings[0].idx)
	}
}

// turnScript is the fake-server script for the permission e2e
// tests: one message with three tool calls (read, shell, write),
// then the model's text answer.
func turnScript(t *testing.T) [][]string {
	t.Helper()
	chunk, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
		map[string]any{"index": 0, "id": "call_1", "function": map[string]any{"name": "read", "arguments": `{"path":"a.txt"}`}},
		map[string]any{"index": 1, "id": "call_2", "function": map[string]any{"name": "shell", "arguments": `{"command":"echo hi"}`}},
		map[string]any{"index": 2, "id": "call_3", "function": map[string]any{"name": "write", "arguments": `{"path":"out.txt","content":"made by the model\n"}`}},
	}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return [][]string{
		{
			"data: " + string(chunk),
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		{
			`data: {"choices":[{"delta":{"content":"Done — all three tools ran."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	}
}

// runTurn runs the loop in a goroutine and fails the test if it
// does not finish in time (a turn hung waiting on a permission
// ask nobody answers). The gate is closed on timeout so the loop
// unblocks instead of leaking.
func runTurn(t *testing.T, client *openai.Client, exec ToolExecutor, gate *permissionGate) []agentEvent {
	t.Helper()
	done := make(chan []agentEvent, 1)
	go func() {
		done <- collectLoop(t, client, "auto", "build",
			[]openai.Message{{Role: "user", Content: "Read a.txt, run echo hi, write out.txt"}}, exec)
	}()
	select {
	case evs := <-done:
		return evs
	case <-time.After(20 * time.Second):
		gate.close()
		t.Fatal("agent loop did not finish in 20s (probably hung on a permission ask)")
		return nil
	}
}

func TestFullAccessTurnAsksNothing(t *testing.T) {
	dir := t.TempDir()
	isolateConfigDir(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := newFakeChatServer(t, turnScript(t)...)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	gate := newPermissionGate()
	defer gate.close()
	exec := newRealToolExecutor(dir, makeTurnAsk(permFull, gate, "s1"))
	events := runTurn(t, client, exec, gate)
	var done *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if done == nil || done.text != "Done — all three tools ran." {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	// The write really ran.
	data, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatalf("out.txt was not written: %v", err)
	}
	if string(data) != "made by the model\n" {
		t.Errorf("out.txt = %q, want the model's content", data)
	}
	// And no permission ask ever reached the gate: with full
	// access no panel may open for read, shell or write.
	select {
	case ask := <-gate.askCh:
		t.Errorf("permission ask reached the gate in full-access mode: %+v", ask)
	default:
	}
}

func TestAskModeTurnOpensPermissionPanel(t *testing.T) {
	dir := t.TempDir()
	isolateConfigDir(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := newFakeChatServer(t, turnScript(t)...)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	gate := newPermissionGate()
	defer gate.close()
	exec := newRealToolExecutor(dir, makeTurnAsk(permAsk, gate, "s1"))
	done := make(chan []agentEvent, 1)
	go func() {
		done <- collectLoop(t, client, "auto", "build",
			[]openai.Message{{Role: "user", Content: "Read a.txt, run echo hi, write out.txt"}}, exec)
	}()
	// In ask mode a tool call must reach the gate — that is the
	// permission panel opening.
	select {
	case ask := <-gate.askCh:
		if ask == nil {
			t.Fatal("nil permission ask")
		}
		switch ask.action {
		case "read", "shell", "write":
		default:
			t.Errorf("ask action = %q, want read, shell or write", ask.action)
		}
	case <-time.After(20 * time.Second):
		gate.close()
		t.Fatal("no permission ask reached the gate in 20s in ask mode")
	}
	// Unblock the turn (the user never answers in this test) and
	// let the loop finish.
	gate.close()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("agent loop did not finish after the gate closed")
	}
}
