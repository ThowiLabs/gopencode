package tui

// Tests for the module list dialog (module_host.go): a
// ListModule's rows render in the /modules pattern, Enter
// copies a row's value via OSC52 or dispatches its action, x
// dispatches the delete action, Activity refreshes the open
// dialog keeping the selection, and disabling a closable
// module closes it and removes its commands. Fake module
// only; no real tunnel, model, key or account.

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// testListModule is a fake list+closable module: one live row
// (Enter copies), one saved row (Enter raises), x stops.
type testListModule struct {
	actions []string
	closes  int
	stopped bool
}

func (s *testListModule) ID() string      { return "testlist" }
func (s *testListModule) Name() string    { return "Test list" }
func (s *testListModule) Version() string { return "0.1.0" }

func (s *testListModule) Commands() []module.CommandInfo {
	return []module.CommandInfo{{Name: "test-list", Description: "Open the test list"}}
}

func (s *testListModule) list() *module.ListDialog {
	d := &module.ListDialog{
		Title:      "Test list",
		Note:       "Anyone with a tunnel URL can reach that local port.",
		EmptyLines: []string{"No tunnels yet.", "", "Start one with /tunnel-start <port> [label]."},
	}
	if !s.stopped {
		d.Rows = []module.ListRow{
			{
				ID: "tun_live", Label: "my-site",
				Detail: ":5173 · up · abc.gradio.live", Info: "last check — · latency —",
				Description: "https://abc.gradio.live", CopyText: "https://abc.gradio.live",
				EnterLabel: "copy", DeleteAction: "stop", DeleteLabel: "stop",
				Tone: module.RowToneSuccess,
			},
			{
				ID: "tun_saved", Label: "saved-app",
				Detail: ":3000 · not running", Info: "last check — · latency —",
				Description: "not running — press Enter to raise",
				EnterAction: "raise", EnterLabel: "raise",
				DeleteAction: "stop", DeleteLabel: "stop",
				Muted: true, Tone: module.RowToneMuted,
			},
		}
	}
	return d
}

func (s *testListModule) RunCommand(ctx context.Context, host module.TaskHost, opts module.StartOptions, name string, args []string) (module.CommandResult, error) {
	if name != "test-list" {
		return module.CommandResult{}, fmt.Errorf("unknown command %q", name)
	}
	return module.CommandResult{List: s.list()}, nil
}

func (s *testListModule) ListAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, action, rowID string) (module.CommandResult, error) {
	s.actions = append(s.actions, action+":"+rowID)
	if action == "stop" {
		s.stopped = true
	}
	return module.CommandResult{Message: "did " + action, List: s.list()}, nil
}

func (s *testListModule) Close(ctx context.Context) error {
	s.closes++
	return nil
}

func testModelWithListModule(t *testing.T) (Model, *testListModule) {
	t.Helper()
	isolateConfigDir(t)
	prev := pluginCommandRegistry
	t.Cleanup(func() { pluginCommandRegistry = prev })
	m := New(t.TempDir())
	reg := module.NewRegistry()
	mod := &testListModule{}
	if err := reg.Register(mod); err != nil {
		t.Fatal(err)
	}
	m.modules = reg
	m.disabledModules = nil
	m.providers = nil
	m.sessions[0].model = ""
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	return m, mod
}

func TestModuleListDialogKeysCopyRaiseStop(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	m, mod := testModelWithListModule(t)

	ok, _ := m.runSlashCommandArgs("test-list", nil)
	if !ok {
		t.Fatal("runSlashCommandArgs(test-list) not handled")
	}
	if m.dialog.kind != dialogModuleList || m.moduleList == nil {
		t.Fatalf("dialog = %v, want the module list dialog", m.dialog.kind)
	}
	rendered := stripANSI(strings.Join(m.dialogRenderRows(), "\n"))
	for _, want := range []string{"Test list", "my-site", ":5173 · up · abc.gradio.live", "saved-app", "not running", "copy enter", "stop x", "last check — · latency —", "https://abc.gradio.live"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("list dialog missing %q:\n%s", want, rendered)
		}
	}

	// Enter on the live row copies the URL (OSC52 payload).
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.dialog.kind != dialogModuleList || !m.moduleList.copied {
		t.Fatalf("after copy Enter: dialog=%v copied=%v, want open+copied", m.dialog.kind, m.moduleList.copied)
	}
	wantSeq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("https://abc.gradio.live"))
	if !strings.Contains(buf.String(), wantSeq) {
		t.Fatalf("OSC52 payload = %q, want it to carry the URL", buf.String())
	}
	if len(mod.actions) != 0 {
		t.Fatalf("copy dispatched a module action: %v", mod.actions)
	}

	// Down to the saved row, Enter raises it through the module.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.dialog.sel != 1 {
		t.Fatalf("sel = %d, want 1", m.dialog.sel)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if len(mod.actions) != 1 || mod.actions[0] != "raise:tun_saved" {
		t.Fatalf("actions = %v, want [raise:tun_saved]", mod.actions)
	}
	if m.dialog.kind != dialogModuleList || m.dialog.sel != 1 {
		t.Fatalf("after raise: dialog=%v sel=%d, want open keeping selection", m.dialog.kind, m.dialog.sel)
	}

	// x stops the selected row; the refreshed list is the
	// empty state.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = updated.(Model)
	if len(mod.actions) != 2 || mod.actions[1] != "stop:tun_saved" {
		t.Fatalf("actions = %v, want stop dispatched", mod.actions)
	}
	rendered = stripANSI(strings.Join(m.dialogRenderRows(), "\n"))
	if !strings.Contains(rendered, "No tunnels yet.") || !strings.Contains(rendered, "/tunnel-start") {
		t.Fatalf("empty state missing:\n%s", rendered)
	}

	// Esc closes only the dialog.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.dialog.kind != dialogNone || m.moduleList != nil {
		t.Fatalf("after Esc: dialog=%v state=%v, want closed", m.dialog.kind, m.moduleList)
	}
}

func TestModuleListActivityRefreshAndDisableCloses(t *testing.T) {
	m, mod := testModelWithListModule(t)
	if ok, _ := m.runSlashCommandArgs("test-list", nil); !ok {
		t.Fatal("test-list not handled")
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)

	// An Activity list refresh replaces the snapshot and keeps
	// the selection (a tunnel URL arriving while open).
	fresh := mod.list()
	fresh.Rows[0].Detail = ":5173 · up · xyz.gradio.live"
	fresh.Rows[0].CopyText = "https://xyz.gradio.live"
	m.handleModuleActivity(module.ActivityEvent{
		ModuleID: "testlist", Kind: module.ActivityTunnel, List: fresh,
	})
	if m.dialog.sel != 1 {
		t.Fatalf("sel = %d after refresh, want 1 kept", m.dialog.sel)
	}
	if got := m.moduleList.dialog.Rows[0].CopyText; got != "https://xyz.gradio.live" {
		t.Fatalf("refreshed copy text = %q", got)
	}
	// Another module's list event is ignored.
	m.handleModuleActivity(module.ActivityEvent{
		ModuleID: "other", Kind: module.ActivityTunnel, List: &module.ListDialog{Title: "Other"},
	})
	if m.moduleList.dialog.Title != "Test list" {
		t.Fatal("foreign Activity list replaced the dialog")
	}

	// Disabling closes the module and its commands vanish.
	m.closeDialog()
	m.setModuleDisabled("testlist", true)
	if mod.closes != 1 {
		t.Fatalf("closes = %d, want 1 on disable", mod.closes)
	}
	if m.isKnownSlash("test-list") {
		t.Fatal("test-list still known after disable")
	}
	for _, c := range m.slashFiltered("test") {
		if c.name == "test-list" {
			t.Fatal("test-list still in the popup after disable")
		}
	}
	// Re-enabling brings the command back; CloseModules (quit)
	// closes again.
	m.setModuleDisabled("testlist", false)
	if !m.isKnownSlash("test-list") {
		t.Fatal("test-list not back after re-enable")
	}
	m.CloseModules()
	if mod.closes != 2 {
		t.Fatalf("closes = %d, want 2 after CloseModules", mod.closes)
	}
}
