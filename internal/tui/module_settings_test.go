package tui

// Tests for module preferences in settings (module_settings.go):
// the Modules section at the end of Advanced, a module's screen
// with host rows + declared rows, the six row kinds through a
// fake module (toggle/choice/text prompt with error and armed
// note/action/list sub-dialog with return, ctrl+d delete and
// the list-row rename prompt/info), the Esc chain keeping
// selection, client rename rebind/retitle, a disabled module
// muted but editable, and the real MCP server / Command Code
// screens persisting into settings.json. The base /settings
// screen staying 1:1 is covered in advanced_test.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// testSettingsModule is a fake settings+list+prompt module
// exercising every row kind and the list-row text prompt.
type testSettingsModule struct {
	on       bool
	choice   string
	name     string
	did      []string
	items    []string
	confirm  bool // list asks for a two-step delete
	disabled bool // last StartOptions.ModuleDisabled seen
}

func (s *testSettingsModule) ID() string      { return "testsettings" }
func (s *testSettingsModule) Name() string    { return "Test settings" }
func (s *testSettingsModule) Version() string { return "0.2.0" }

func (s *testSettingsModule) Commands() []module.CommandInfo {
	return []module.CommandInfo{{Name: "test-settings", Description: "Open the test settings list"}}
}

func (s *testSettingsModule) RunCommand(ctx context.Context, host module.TaskHost, opts module.StartOptions, name string, args []string) (module.CommandResult, error) {
	return module.CommandResult{List: s.list()}, nil
}

func (s *testSettingsModule) list() *module.ListDialog {
	d := &module.ListDialog{Title: "Items", EmptyLines: []string{"No items yet."}, ConfirmDelete: s.confirm}
	for _, item := range s.items {
		d.Rows = append(d.Rows, module.ListRow{
			ID: item, Label: item, Detail: "linked",
			EnterAction: "edit", EnterLabel: "edit",
			DeleteAction: "forget", DeleteLabel: "forget",
		})
	}
	return d
}

func (s *testSettingsModule) ListAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, action, rowID string) (module.CommandResult, error) {
	s.disabled = opts.ModuleDisabled
	s.did = append(s.did, action+":"+rowID)
	if action == "edit" {
		// The list-row prompt: prefilled with the row's value.
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Edit item", Initial: rowID, RowID: "edit:" + rowID,
		}}, nil
	}
	if action == "forget" {
		var kept []string
		for _, item := range s.items {
			if item != rowID {
				kept = append(kept, item)
			}
		}
		s.items = kept
	}
	return module.CommandResult{List: s.list()}, nil
}

// PromptAction renames one list item; "taken" arms the
// duplicate confirmation and only a confirmed submit (the
// second Enter on the same text) replaces.
func (s *testSettingsModule) PromptAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, promptID, value string, confirmed bool) (module.CommandResult, error) {
	s.disabled = opts.ModuleDisabled
	old := strings.TrimPrefix(promptID, "edit:")
	if value == "taken" && !confirmed {
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Edit item", Initial: value, RowID: promptID,
			Note:    "Name \"taken\" is already used. Press Enter again to confirm and replace it.",
			Confirm: true,
		}}, nil
	}
	for i, item := range s.items {
		if item == old {
			s.items[i] = value
		}
	}
	s.did = append(s.did, "renamed:"+old+"->"+value)
	return module.CommandResult{List: s.list(), Message: "Renamed " + old + " to " + value + "."}, nil
}

func (s *testSettingsModule) Settings(opts module.StartOptions) (module.SettingsSection, error) {
	s.disabled = opts.ModuleDisabled
	onOff := "off"
	if s.on {
		onOff = "on"
	}
	return module.SettingsSection{
		Title: "Test settings",
		Rows: []module.SettingRow{
			{ID: "state", Label: "State", Kind: module.SettingInfo, Detail: "ready", Description: "Read-only state."},
			{ID: "toggle", Section: "Prefs", Label: "Toggle", Kind: module.SettingToggle, Value: onOff, Description: "A toggle."},
			{ID: "choice", Section: "Prefs", Label: "Choice", Kind: module.SettingChoice, Value: s.choice, Values: []string{"a", "b", "c"}, Description: "A choice."},
			{ID: "name", Section: "Prefs", Label: "Name", Kind: module.SettingText, Value: s.name, Description: "A name."},
			{ID: "items", Section: "Prefs", Label: "Items", Kind: module.SettingList, Detail: fmt.Sprintf("%d linked", len(s.items)), Description: "The items."},
			{ID: "danger", Section: "Prefs", Label: "Regenerate thing", Kind: module.SettingAction, Description: "A destructive action.",
				Confirm: true, ConfirmLabel: "Press Enter again to regenerate",
				ConfirmDescription: "Everything on the old thing disconnects."},
		},
	}, nil
}

func (s *testSettingsModule) SettingAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, rowID, value string, confirmed bool) (module.SettingsResult, error) {
	s.disabled = opts.ModuleDisabled
	section := func() *module.SettingsSection {
		sec, _ := s.Settings(opts)
		return &sec
	}
	switch rowID {
	case "toggle":
		s.on = value == "on"
	case "choice":
		s.choice = value
	case "name":
		if value == "" {
			return module.SettingsResult{Section: section(), Prompt: &module.TextPrompt{
				Title: "Name", Initial: value, RowID: "name", Error: "Name must not be empty.",
			}}, nil
		}
		if value == "taken" && !confirmed {
			return module.SettingsResult{Section: section(), Prompt: &module.TextPrompt{
				Title: "Name", Initial: value, RowID: "name",
				Note:    "Name \"taken\" is already used. Press Enter again to replace it.",
				Confirm: true,
			}}, nil
		}
		s.name = value
	case "items":
		return module.SettingsResult{Section: section(), List: s.list()}, nil
	case "danger":
		if !confirmed {
			s.did = append(s.did, "danger-unconfirmed")
			return module.SettingsResult{Section: section()}, nil
		}
		s.did = append(s.did, "danger")
		return module.SettingsResult{Section: section(), Message: "Thing regenerated."}, nil
	default:
		return module.SettingsResult{}, fmt.Errorf("unknown row %q", rowID)
	}
	return module.SettingsResult{Section: section()}, nil
}

func testModelWithSettingsModule(t *testing.T) (Model, *testSettingsModule) {
	t.Helper()
	isolateConfigDir(t)
	m := New(t.TempDir())
	reg := module.NewRegistry()
	mod := &testSettingsModule{choice: "a", name: "first", items: []string{"one", "two"}}
	if err := reg.Register(mod); err != nil {
		t.Fatal(err)
	}
	// A plain module with no preferences: host rows only.
	if err := reg.Register(&testListModule{}); err != nil {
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

// openModuleScreen goes /settings -> Advanced -> filter ->
// Enter, landing on the named module's preferences screen.
func openModuleScreen(t *testing.T, m Model, filter string) Model {
	t.Helper()
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	m = typeText(t, m, "advanced")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogAdvancedSettings {
		t.Fatalf("dialog = %v, want Advanced", m.dialog.kind)
	}
	m = typeText(t, m, filter)
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("dialog = %v after Enter on %q, want the module screen", m.dialog.kind, filter)
	}
	return m
}

func down(t *testing.T, m Model, n int) Model {
	t.Helper()
	for i := 0; i < n; i++ {
		m = press(t, m, tea.KeyDown)
	}
	return m
}

func TestAdvancedModulesSectionAndHostRows(t *testing.T) {
	m, _ := testModelWithSettingsModule(t)
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	m = typeText(t, m, "advanced")
	m = press(t, m, tea.KeyEnter)
	rows := m.dialogRows()
	var labels []string
	for _, r := range rows {
		labels = append(labels, r.label+"|"+r.detail)
	}
	joined := strings.Join(labels, "\n")
	for _, want := range []string{"Permissions mode", "Max steps", "Subagents", "Test settings|v0.2.0 · enabled", "Test list|v0.1.0 · enabled"} {
		if !strings.Contains(joined, want) {
			t.Errorf("advanced rows missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "Command Code") {
		t.Errorf("advanced rows still hard-code Command Code:\n%s", joined)
	}
	// The plain module's screen is host rows only.
	m = press(t, m, tea.KeyEscape)
	m = press(t, m, tea.KeyEscape)
	m = openModuleScreen(t, m, "test list")
	composed := m.composedModuleSettingRows()
	if len(composed) != 2 || composed[0].row.Label != "Enabled" || composed[1].row.Label != "Version" {
		t.Fatalf("host-only screen rows = %+v, want Enabled+Version", composed)
	}
	if composed[1].row.Detail != "v0.1.0 · compiled" {
		t.Errorf("version detail = %q, want v0.1.0 · compiled", composed[1].row.Detail)
	}
}

func TestModuleSettingsKindsAndEscChain(t *testing.T) {
	m, mod := testModelWithSettingsModule(t)
	m = openModuleScreen(t, m, "test settings")
	view := render120x32(t, m)
	viewHas(t, view, "Test settings", "Enabled", "Version", "v0.2.0 · compiled", "State", "ready", "Prefs", "Toggle")

	// Info row Enter does nothing.
	m = down(t, m, 2) // Enabled, Version, State
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("info Enter left the screen: %v", m.dialog.kind)
	}
	// Toggle flips, choice cycles.
	m = down(t, m, 1)
	m = press(t, m, tea.KeyEnter)
	if !mod.on {
		t.Error("toggle did not flip on")
	}
	m = down(t, m, 1)
	m = press(t, m, tea.KeyEnter)
	if mod.choice != "b" {
		t.Errorf("choice = %q, want b after one cycle", mod.choice)
	}
	// Text prompt: empty is an error kept open; a taken name
	// arms the note and only the second Enter replaces.
	m = down(t, m, 1) // Name
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModulePrompt {
		t.Fatalf("dialog = %v, want the text prompt", m.dialog.kind)
	}
	for i := 0; i < len("first"); i++ {
		m = press(t, m, tea.KeyBackspace)
	}
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModulePrompt {
		t.Fatal("empty name closed the prompt, want the error kept open")
	}
	viewHas(t, render120x32(t, m), "Name must not be empty.")
	m = typeText(t, m, "taken")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModulePrompt || mod.name != "first" {
		t.Fatalf("taken name: dialog %v name %q, want prompt open with the note, name unchanged", m.dialog.kind, mod.name)
	}
	viewHas(t, render120x32(t, m), "already used", "Press Enter again")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleSettings || mod.name != "taken" {
		t.Fatalf("second Enter: dialog %v name %q, want back on the screen with the name replaced", m.dialog.kind, mod.name)
	}
	// Selection kept on the Name row after the prompt.
	if sel := m.selectedModuleSettingRow(); sel == nil || sel.row.ID != "name" {
		t.Fatalf("selection after prompt = %+v, want the Name row", sel)
	}
	// Sub-list with return: ctrl+d forgets, Esc returns
	// refreshed (the count follows).
	m = down(t, m, 1) // Items
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleList {
		t.Fatalf("dialog = %v, want the sub-list", m.dialog.kind)
	}
	viewHas(t, render120x32(t, m), "Items", "one", "forget ctrl+d")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlD})
	m = updated.(Model)
	if len(mod.items) != 1 || mod.items[0] != "two" {
		t.Fatalf("items after ctrl+d = %v, want [two]", mod.items)
	}
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("Esc from sub-list = %v, want back on the module screen", m.dialog.kind)
	}
	if sel := m.selectedModuleSettingRow(); sel == nil || sel.row.Detail != "1 linked" {
		t.Fatalf("items row after return = %+v, want refreshed 1 linked", sel)
	}
	// Confirm action arms on first Enter (nothing dispatched),
	// executes on second.
	m = down(t, m, 1)
	m = press(t, m, tea.KeyEnter)
	if len(mod.did) != 1 { // only forget:one so far
		t.Fatalf("danger dispatched on first Enter: %v", mod.did)
	}
	viewHas(t, render120x32(t, m), "Press Enter again to regenerate", "Everything on the old thing disconnects.")
	m = press(t, m, tea.KeyEnter)
	if len(mod.did) != 2 || mod.did[1] != "danger" {
		t.Fatalf("danger did = %v, want the second Enter to execute", mod.did)
	}
	// Esc chain: module screen -> Advanced (selection and
	// filter kept) -> base /settings (selection back on the
	// Advanced settings row, filter fresh so typing filters
	// from scratch) -> closed.
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogAdvancedSettings || m.dialog.filter != "test settings" {
		t.Fatalf("Esc to Advanced: kind %v filter %q", m.dialog.kind, m.dialog.filter)
	}
	if id := m.selectedAdvancedModuleID(); id != "testsettings" {
		t.Fatalf("advanced selection = %q, want the module row kept", id)
	}
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogSettings || m.dialog.filter != "" {
		t.Fatalf("Esc to base: kind %v filter %q, want base with a fresh filter", m.dialog.kind, m.dialog.filter)
	}
	if rows := m.dialogRows(); m.dialog.sel >= len(rows) || rows[m.dialog.sel].label != "Advanced settings" {
		t.Fatalf("Esc to base: selection = %d, want the Advanced settings row", m.dialog.sel)
	}
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogNone {
		t.Fatalf("third Esc = %v, want closed", m.dialog.kind)
	}
}

// TestModuleSettingsConfirmDisarms: an armed Confirm row is
// disarmed by moving the selection and by Esc (which chains
// back as usual) — only the second Enter on the same row
// dispatches, confirmed.
func TestModuleSettingsConfirmDisarms(t *testing.T) {
	m, mod := testModelWithSettingsModule(t)
	m = openModuleScreen(t, m, "test settings")
	m = down(t, m, 7) // Enabled..Danger
	if sel := m.selectedModuleSettingRow(); sel == nil || sel.row.ID != "danger" {
		t.Fatalf("selection = %+v, want the danger row", sel)
	}
	m = press(t, m, tea.KeyEnter) // arm
	viewHas(t, render120x32(t, m), "Press Enter again to regenerate")
	m = press(t, m, tea.KeyDown) // disarm + move (wraps)
	m = press(t, m, tea.KeyUp)   // back on danger, unarmed
	if view := stripANSI(render120x32(t, m)); strings.Contains(view, "Press Enter again to regenerate") {
		t.Fatal("arrow keys did not disarm the Confirm row")
	}
	m = press(t, m, tea.KeyEnter) // arms again, does not execute
	if len(mod.did) != 0 {
		t.Fatalf("Enter after disarm dispatched: %v", mod.did)
	}
	m = press(t, m, tea.KeyEscape) // disarm + chain back
	if m.dialog.kind != dialogAdvancedSettings {
		t.Fatalf("Esc = %v, want Advanced", m.dialog.kind)
	}
	m = press(t, m, tea.KeyEnter) // reopen the module screen
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("reopen = %v, want the module screen", m.dialog.kind)
	}
	m = down(t, m, 7)
	m = press(t, m, tea.KeyEnter) // arm
	m = press(t, m, tea.KeyEnter) // execute
	if len(mod.did) != 1 || mod.did[0] != "danger" {
		t.Fatalf("did = %v, want exactly one confirmed danger", mod.did)
	}
}

func TestModuleListWithoutReturnStillCloses(t *testing.T) {
	m, _ := testModelWithSettingsModule(t)
	// The plain module's list via its command: Esc closes, as
	// /tunnels does today, and x still deletes.
	ok, _ := m.runSlashCommandArgs("test-list", nil)
	if !ok || m.dialog.kind != dialogModuleList {
		t.Fatalf("list command: ok %v dialog %v", ok, m.dialog.kind)
	}
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogNone {
		t.Fatalf("Esc without returnTo = %v, want closed", m.dialog.kind)
	}
}

// TestModuleListConfirmDeleteTwoStep: a ConfirmDelete list
// (the Linked agents pattern) arms on the first ctrl+d/x —
// the row shows "Press ctrl+d again to confirm" and nothing
// is dispatched — moving the selection or Esc disarms, and
// only the second press on the armed row deletes.
func TestModuleListConfirmDeleteTwoStep(t *testing.T) {
	m, mod := testModelWithSettingsModule(t)
	mod.confirm = true
	m = openModuleScreen(t, m, "test settings")
	m = down(t, m, 6) // Enabled, Version, State, Toggle, Choice, Name, Items
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleList {
		t.Fatalf("dialog = %v, want the sub-list", m.dialog.kind)
	}
	// First ctrl+d arms only.
	m = press(t, m, tea.KeyCtrlD)
	if len(mod.items) != 2 || len(mod.did) != 0 {
		t.Fatalf("first ctrl+d dispatched: items %v did %v, want armed only", mod.items, mod.did)
	}
	viewHas(t, render120x32(t, m), "Press ctrl+d again to confirm")
	// Moving the selection disarms: ctrl+d on the next row
	// arms that row instead of deleting it.
	m = press(t, m, tea.KeyDown)
	if view := render120x32(t, m); strings.Contains(view, "Press ctrl+d again to confirm") {
		t.Error("moving the selection did not disarm")
	}
	m = press(t, m, tea.KeyCtrlD)
	if len(mod.items) != 2 {
		t.Fatalf("ctrl+d after moving deleted %v, want re-arm only", mod.items)
	}
	// x confirms the armed row.
	m = typeText(t, m, "x")
	if len(mod.items) != 1 || mod.items[0] != "one" {
		t.Fatalf("items after confirming x = %v, want [one]", mod.items)
	}
	// Esc disarms: arm, leave, reopen — the next ctrl+d arms
	// again instead of deleting.
	m = press(t, m, tea.KeyCtrlD)
	viewHas(t, render120x32(t, m), "Press ctrl+d again to confirm")
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("Esc = %v, want back on the module screen", m.dialog.kind)
	}
	m = press(t, m, tea.KeyEnter) // Items again
	if m.dialog.kind != dialogModuleList {
		t.Fatalf("dialog = %v, want the sub-list reopened", m.dialog.kind)
	}
	m = press(t, m, tea.KeyCtrlD)
	if len(mod.items) != 1 {
		t.Fatalf("ctrl+d after Esc+reopen deleted %v, want armed only", mod.items)
	}
	m = press(t, m, tea.KeyCtrlD)
	if len(mod.items) != 0 {
		t.Fatalf("items after second ctrl+d = %v, want empty", mod.items)
	}
	viewHas(t, render120x32(t, m), "No items yet.")
}

func TestDisabledModuleScreenMutedButEditable(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	m := New(t.TempDir())
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	m = openModuleScreen(t, m, "mcp")
	// Disable from the Enabled host row.
	m = press(t, m, tea.KeyEnter)
	if !m.isModuleDisabled("mcpserver") {
		t.Fatal("Enabled toggle did not disable the module")
	}
	composed := m.composedModuleSettingRows()
	if composed[0].row.Muted {
		t.Error("Enabled row muted while disabled; it is the way back")
	}
	for _, cr := range composed[1:] {
		if !cr.row.Muted {
			t.Errorf("row %q not muted while disabled", cr.row.Label)
		}
	}
	// Preferences still edit: toggle the public tunnel off.
	m = down(t, m, 4) // Enabled, Version, Status, Connection, Tunnel
	m = press(t, m, tea.KeyEnter)
	doc := readSettingsJSON(t, cfgDir)
	block, _ := doc["mcpServer"].(map[string]any)
	if block["tunnel"] != false {
		t.Errorf("mcpServer = %v, want tunnel false persisted while disabled", block)
	}
	// Connection URL refuses while disabled, visibly.
	m = press(t, m, tea.KeyUp)
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("connection while disabled opened %v, want to stay on the screen", m.dialog.kind)
	}
	last := m.cur().messages[len(m.cur().messages)-1]
	if !strings.Contains(last.Body, "disabled") {
		t.Errorf("last message = %q, want the disabled refusal", last.Body)
	}
	// Re-enable from the same screen.
	m = press(t, m, tea.KeyUp)
	m = press(t, m, tea.KeyUp)
	m = press(t, m, tea.KeyUp)
	m = press(t, m, tea.KeyEnter)
	if m.isModuleDisabled("mcpserver") {
		t.Error("Enabled toggle did not re-enable the module")
	}
}

func readSettingsJSON(t *testing.T, cfgDir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfgDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestMCPServerScreenPersistsAndPortPrompt(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	m := New(t.TempDir())
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	m = openModuleScreen(t, m, "mcp")
	view := render120x32(t, m)
	viewHas(t, view, "MCP server", "Enabled", "Status", "stopped", "Connection URL", "Connection", "Public tunnel (Gradio)", "Port", "8765", "Agents")
	// The Linked agents row sits below the visible window at
	// 120x32; assert it on the composed rows.
	foundAgents := false
	for _, cr := range m.composedModuleSettingRows() {
		if cr.row.ID == "agents" && cr.row.Label == "Linked agents" && cr.row.Detail == "0 linked · 0 connected" {
			foundAgents = true
		}
	}
	if !foundAgents {
		t.Errorf("composed rows = %+v, want the Linked agents row at 0 linked", m.composedModuleSettingRows())
	}
	// Toggle the tunnel off: persists, and /start-mcp would
	// then start without a tunnel (module-level test).
	m = down(t, m, 4)
	m = press(t, m, tea.KeyEnter)
	doc := readSettingsJSON(t, cfgDir)
	if block, _ := doc["mcpServer"].(map[string]any); block["tunnel"] != false {
		t.Fatalf("mcpServer = %v, want tunnel false", block)
	}
	// Invalid port: error in the prompt, nothing persisted.
	m = down(t, m, 1) // Port
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModulePrompt {
		t.Fatalf("dialog = %v, want the port prompt", m.dialog.kind)
	}
	m = typeText(t, m, "x")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModulePrompt {
		t.Fatal("invalid port closed the prompt")
	}
	viewHas(t, render120x32(t, m), "Port must be a number from 0 to 65535")
	doc = readSettingsJSON(t, cfgDir)
	if block, _ := doc["mcpServer"].(map[string]any); block["port"] != float64(8765) {
		t.Errorf("port = %v after invalid edit, want 8765 unchanged", block["port"])
	}
	// Esc returns to the screen, selection on Port; a valid
	// edit persists.
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("Esc from prompt = %v, want the module screen", m.dialog.kind)
	}
	if sel := m.selectedModuleSettingRow(); sel == nil || sel.row.ID != "port" {
		t.Fatalf("selection = %+v, want Port kept", sel)
	}
	m = press(t, m, tea.KeyEnter)
	for i := 0; i < 4; i++ {
		m = press(t, m, tea.KeyBackspace)
	}
	m = typeText(t, m, "0")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("valid port submit = %v, want back on the screen", m.dialog.kind)
	}
	doc = readSettingsJSON(t, cfgDir)
	if block, _ := doc["mcpServer"].(map[string]any); block["port"] != float64(0) {
		t.Errorf("port = %v, want 0 persisted", block["port"])
	}
}

func TestCommandCodeScreenPersists(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	t.Setenv("CMD_ZDR", "")
	m := New(t.TempDir())
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	m = openModuleScreen(t, m, "command")
	view := render120x32(t, m)
	viewHas(t, view, "Command Code", "Enabled", "Zero data retention", "Reasoning effort", "default", "Usage")
	m = down(t, m, 2) // Enabled, Version, ZDR
	m = press(t, m, tea.KeyEnter)
	m = down(t, m, 1) // Effort: default -> low
	m = press(t, m, tea.KeyEnter)
	doc := readSettingsJSON(t, cfgDir)
	block, _ := doc["commandcode"].(map[string]any)
	if block["zdr"] != true || block["effort"] != "low" {
		t.Errorf("commandcode = %v, want zdr true, effort low", block)
	}
	// The Advanced registry itself carries no Command Code rows
	// anymore: deleting the module deletes its preferences.
	for _, s := range defaultAdvancedSettings() {
		if strings.Contains(s.title, "Command Code") {
			t.Errorf("advanced registry still has %q", s.title)
		}
	}
}

func TestSaveDisabledModulesPreservesSiblings(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"),
		[]byte(`{"modules":{"disabled":["old"],"future":true},"other":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	saveDisabledModules([]string{"mcpserver"})
	doc := readSettingsJSON(t, cfgDir)
	mods, _ := doc["modules"].(map[string]any)
	if mods["future"] != true {
		t.Errorf("modules = %v, want the sibling key preserved", mods)
	}
	if got := loadDisabledModules(); len(got) != 1 || got[0] != "mcpserver" {
		t.Errorf("disabled = %v, want [mcpserver]", got)
	}
	saveDisabledModules(nil)
	doc = readSettingsJSON(t, cfgDir)
	mods, _ = doc["modules"].(map[string]any)
	if mods["future"] != true {
		t.Errorf("modules after clearing = %v, want sibling kept, disabled gone", mods)
	}
	if _, ok := mods["disabled"]; ok {
		t.Error("disabled key kept after clearing")
	}
	if doc["other"] != float64(1) {
		t.Error("unrelated key did not survive")
	}
}

// TestModuleListPromptRenameFlow: Enter on a sub-list row
// opens the generic text prompt prefilled; Esc returns to the
// list; a taken name arms the Note and only the second Enter
// on the same text confirms — editing the text cancels the
// arming, so the next Enter re-arms instead of replacing.
func TestModuleListPromptRenameFlow(t *testing.T) {
	m, mod := testModelWithSettingsModule(t)
	m = openModuleScreen(t, m, "test settings")
	m = down(t, m, 6) // Enabled, Version, State, Toggle, Choice, Name, Items
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleList {
		t.Fatalf("dialog = %v, want the sub-list", m.dialog.kind)
	}
	viewHas(t, render120x32(t, m), "Items", "one", "edit enter", "forget ctrl+d")

	// Enter opens the prompt prefilled; Esc returns to the
	// list with the selection kept.
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModulePrompt {
		t.Fatalf("dialog = %v, want the text prompt", m.dialog.kind)
	}
	viewHas(t, render120x32(t, m), "Edit item", "one")
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogModuleList || m.dialog.sel != 0 {
		t.Fatalf("Esc from prompt = kind %v sel %d, want the list, selection kept", m.dialog.kind, m.dialog.sel)
	}

	// Type a taken name: first Enter arms, nothing replaced.
	m = press(t, m, tea.KeyEnter)
	for i := 0; i < len("one"); i++ {
		m = press(t, m, tea.KeyBackspace)
	}
	m = typeText(t, m, "taken")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModulePrompt || mod.items[0] != "one" {
		t.Fatalf("taken name: dialog %v items %v, want prompt open armed, unchanged", m.dialog.kind, mod.items)
	}
	viewHas(t, render120x32(t, m), "already used", "Press Enter again to", "confirm and replace it.")

	// Editing cancels the arming: delete and retype the same
	// text, Enter re-arms instead of replacing.
	m = press(t, m, tea.KeyBackspace)
	if view := render120x32(t, m); strings.Contains(view, "already used") {
		t.Error("editing did not clear the armed note")
	}
	m = typeText(t, m, "n")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModulePrompt || mod.items[0] != "one" {
		t.Fatalf("Enter after edit: dialog %v items %v, want re-armed, still unchanged", m.dialog.kind, mod.items)
	}
	viewHas(t, render120x32(t, m), "already used")

	// Second Enter on the same text confirms: back on the
	// list, renamed, selection kept, message in transcript.
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleList || m.dialog.sel != 0 || mod.items[0] != "taken" {
		t.Fatalf("confirm: dialog %v sel %d items %v, want the list with taken", m.dialog.kind, m.dialog.sel, mod.items)
	}
	viewHas(t, render120x32(t, m), "taken")
	found := false
	for _, msg := range m.cur().messages {
		if strings.Contains(msg.Body, "Renamed one to taken.") {
			found = true
		}
	}
	if !found {
		t.Error("rename message not in the transcript")
	}
	// Esc from the list still returns to the module screen.
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogModuleSettings {
		t.Fatalf("Esc from list = %v, want the module screen", m.dialog.kind)
	}
}

// TestModuleClientRenameRebindAndRetitle: a live unowned tab
// stamped with a custom display name rebinds to the client
// reporting its reported name (name cleared or taken while
// the app was closed), and the auto-title follows the current
// display name when the client acts; a tab stamped before
// the rename (reported name only, legacy origin) rebinds to
// the renamed client the same way. A client-renamed tab
// keeps its title.
func TestModuleClientRenameRebindAndRetitle(t *testing.T) {
	m, _ := testModelWithSettingsModule(t)
	restored := func(id, title, display, reported string) Session {
		s := newSession(id, "", "build")
		s.title = title
		s.customTitle = true
		s.dir = m.cwd
		s.clientOwned = true
		s.OriginClient = display
		s.OriginReported = reported
		s.OriginKind = "mcp"
		return s
	}
	m.sessions = append(m.sessions,
		restored("ses_custom", "Trabajo", "Trabajo", "ChatGPT"),
		restored("ses_legacy", "Claude", "Claude", ""),
		restored("ses_titled", "Research", "Trabajo", "ChatGPT"),
	)

	// Cleared while unowned: display is the reported name
	// again; the tab rebinds by the persisted reported name
	// and its auto-title reverts.
	gpt := module.ClientInfo{ID: "stable-gpt", Name: "ChatGPT", ReportedName: "ChatGPT", Kind: "mcp"}
	s, err := m.ensureClientSession(gpt)
	if err != nil {
		t.Fatal(err)
	}
	if s.id != "ses_custom" || s.title != "ChatGPT" || s.OriginClient != "ChatGPT" {
		t.Fatalf("cleared rebind = %q title %q origin %q, want ses_custom/ChatGPT/ChatGPT", s.id, s.title, s.OriginClient)
	}
	if got := m.clientDisplayName(s.id); got != "ChatGPT" {
		t.Errorf("display name = %q, want ChatGPT", got)
	}

	// Renamed while unowned, legacy origin (reported only):
	// rebinds by reported name, auto-title takes the custom
	// name, origin restamps with both.
	claude := module.ClientInfo{ID: "stable-claude", Name: "Claude trabajo", ReportedName: "Claude", Kind: "mcp"}
	s, err = m.ensureClientSession(claude)
	if err != nil {
		t.Fatal(err)
	}
	if s.id != "ses_legacy" || s.title != "Claude trabajo" ||
		s.OriginClient != "Claude trabajo" || s.OriginReported != "Claude" {
		t.Fatalf("renamed rebind = %q title %q origin %q/%q, want ses_legacy with the custom name",
			s.id, s.title, s.OriginClient, s.OriginReported)
	}

	// A tab with its own title keeps it through a rename;
	// only the origin snapshot follows.
	renamed := module.ClientInfo{ID: "stable-gpt", Name: "Oficina", ReportedName: "ChatGPT", Kind: "mcp"}
	titled := m.sessionByID("ses_titled")
	if m.ownedClientSession(renamed, "ses_titled") == nil {
		// ses_titled was rebound to gpt above as an extra.
		t.Fatal("titled tab not owned by the client")
	}
	if titled.title != "Research" || titled.OriginClient != "Oficina" {
		t.Errorf("titled tab = %q origin %q, want Research kept, origin Oficina", titled.title, titled.OriginClient)
	}
	if got := m.clientDisplayName("ses_custom"); got != "ChatGPT" {
		t.Errorf("default tab display = %q, want the last acted name ChatGPT", got)
	}

	// A disambiguated auto-title of the current name (minted
	// while the displaced tab still held the plain name)
	// cleans up once the plain name is free.
	m.sessions = append(m.sessions,
		restored("ses_disambiguated", "Oficina · 1234", "Claude", "Claude"))
	oficina := module.ClientInfo{ID: "stable-claude-1234", Name: "Oficina", ReportedName: "Claude", Kind: "mcp"}
	if m.ownedClientSession(oficina, "ses_disambiguated") == nil {
		// Rebinds by reported name, then the title follows.
		t.Fatal("disambiguated tab did not rebind")
	}
	if got := m.sessionByID("ses_disambiguated").title; got != "Oficina" {
		t.Errorf("disambiguated title = %q, want plain Oficina once free", got)
	}
}

// TestModuleCreatedClientExactOriginRebind: a live unowned tab
// stamped with a created client's origin key rebinds only to
// that exact client — a global-token client reporting the
// same name connecting first gets its own tab and never
// steals the created one, and the created client (renamed
// while closed) still rebinds its tab by the key. The
// reverse order holds too: a created client never rebinds a
// name-bound tab.
func TestModuleCreatedClientExactOriginRebind(t *testing.T) {
	m, _ := testModelWithSettingsModule(t)
	restored := func(id, title, display, reported, originID string) Session {
		s := newSession(id, "", "build")
		s.title = title
		s.customTitle = true
		s.dir = m.cwd
		s.clientOwned = true
		s.OriginClient = display
		s.OriginReported = reported
		s.OriginKind = "mcp"
		s.OriginID = originID
		return s
	}
	m.sessions = append(m.sessions,
		restored("ses_created", "Trabajo", "Trabajo", "ChatGPT", "created:aaa"),
		restored("ses_global", "ChatGPT", "ChatGPT", "ChatGPT", ""),
	)

	// Global ChatGPT first: rebinds its own name-bound tab,
	// not the created client's.
	global := module.ClientInfo{ID: "client:chatgpt:fp", Name: "ChatGPT", ReportedName: "ChatGPT", Kind: "mcp"}
	s, err := m.ensureClientSession(global)
	if err != nil {
		t.Fatal(err)
	}
	if s.id != "ses_global" {
		t.Fatalf("global rebind = %q, want ses_global (never the created tab)", s.id)
	}
	if m.ownedClientSession(global, "ses_created") != nil {
		t.Fatal("global client owns the created client's tab")
	}

	// The created client, renamed while unowned: rebinds by
	// its origin key, title and origin follow the new name.
	created := module.ClientInfo{ID: "created:aaa", Name: "Oficina", ReportedName: "ChatGPT", Kind: "mcp", OriginID: "created:aaa"}
	s, err = m.ensureClientSession(created)
	if err != nil {
		t.Fatal(err)
	}
	if s.id != "ses_created" || s.title != "Oficina" || s.OriginClient != "Oficina" || s.OriginID != "created:aaa" {
		t.Fatalf("created rebind = %q title %q origin %q/%q, want ses_created/Oficina by key",
			s.id, s.title, s.OriginClient, s.OriginID)
	}
	if m.ownedClientSession(created, "ses_global") != nil {
		t.Fatal("created client owns the global client's tab")
	}

	// A different created client with the same reported name
	// gets a fresh tab, stamped with its own key.
	other := module.ClientInfo{ID: "created:bbb", Name: "Casa", ReportedName: "ChatGPT", Kind: "mcp", OriginID: "created:bbb"}
	s, err = m.ensureClientSession(other)
	if err != nil {
		t.Fatal(err)
	}
	if s.id == "ses_created" || s.id == "ses_global" || s.OriginID != "created:bbb" || s.title != "Casa" {
		t.Fatalf("other created tab = %q title %q origin %q, want a fresh Casa tab", s.id, s.title, s.OriginID)
	}
}
