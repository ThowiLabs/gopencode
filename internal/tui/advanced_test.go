package tui

// Advanced settings screen tests (gopencode-only, advanced.go):
// access from /settings, the Permissions mode registry, persistence
// in settings.json, full-access auto-accept, and the 1:1 base
// settings screen staying unchanged.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	lipgloss "charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// openAdvancedSettings opens /settings, filters "advanced" and
// presses Enter on the Advanced row.
func openAdvancedSettings(t *testing.T) Model {
	t.Helper()
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	m = typeText(t, m, "advanced")
	m = press(t, m, tea.KeyEnter)
	return m
}

func TestAdvancedRegistryDefaults(t *testing.T) {
	s := defaultAdvancedSettings()
	if len(s) == 0 {
		t.Fatal("advanced registry must not be empty")
	}
	if s[0].section != "Permissions" || s[0].title != "Permissions mode" {
		t.Errorf("first advanced row = %q / %q, want Permissions / Permissions mode", s[0].section, s[0].title)
	}
	if len(s[0].values) != 2 || s[0].values[0] != permAsk || s[0].values[1] != permFull {
		t.Errorf("Permissions mode values = %v, want [ask full access]", s[0].values)
	}
	if s[0].idx != 0 {
		t.Errorf("Permissions mode idx = %d, want 0 (ask)", s[0].idx)
	}
}

func TestAdvancedSettingsAccess(t *testing.T) {
	m := openAdvancedSettings(t)
	if m.dialog.kind != dialogAdvancedSettings {
		t.Fatalf("dialog = %v, want the advanced settings dialog", m.dialog.kind)
	}
	view := render120x32(t, m)
	viewHas(t, view, "Search advanced settings", "Permissions", "Permissions mode",
		"Ask first, or full access: read, write, cd, run commands")
	// The current value ("ask") is right-aligned on the row.
	if !strings.Contains(stripANSI(view), "ask") {
		t.Error("advanced screen must show the current value \"ask\"")
	}
	// No rendered line may run past the terminal width (the
	// description is exactly 56 cells: 4 indent + 56 = the
	// 60-wide dialog).
	for i, line := range strings.Split(view, "\n") {
		if lipgloss.Width(line) > 120 {
			t.Errorf("view line %d is %d cells wide, want <= 120", i, lipgloss.Width(line))
		}
	}
}

// TestAdvancedSelectedValueIsWhite guards the settings-dialog
// style: like the base /settings dialog, the selected row's value
// is white on the #23344B selection background (not muted).
func TestAdvancedSelectedValueIsWhite(t *testing.T) {
	m := openAdvancedSettings(t)
	view := render120x32(t, m)
	for _, line := range strings.Split(view, "\n") {
		plain := stripANSI(line)
		if !strings.Contains(plain, "Permissions mode") {
			continue
		}
		cells := parseLine(line)
		// Rune index of the "ask" value (strings.Index is a byte
		// index; the ┃ bar before it is multibyte, so search by
		// runes to stay aligned with the cells).
		runes := []rune(plain)
		at := -1
		for i := 0; i+2 < len(runes); i++ {
			if runes[i] == 'a' && runes[i+1] == 's' && runes[i+2] == 'k' {
				at = i
				break
			}
		}
		if at < 0 || at >= len(cells) {
			t.Fatal("selected row has no \"ask\" value cell")
		}
		c := cells[at]
		if c.ch != 'a' {
			t.Fatalf("value cell = %q, want 'a'", c.ch)
		}
		if c.fg != rgbOf(255, 255, 255) {
			t.Errorf("selected value fg = %+v, want white (255,255,255)", c.fg)
		}
		if c.bg != rgbOf(35, 52, 75) {
			t.Errorf("selected value bg = %+v, want #23344B (35,52,75)", c.bg)
		}
		return
	}
	t.Fatal("advanced screen has no Permissions mode row")
}

func TestAdvancedSettingsEscBack(t *testing.T) {
	m := openAdvancedSettings(t)
	// Esc goes back to the base /settings dialog it came from.
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogSettings {
		t.Fatalf("dialog = %v after Esc, want the base settings dialog", m.dialog.kind)
	}
	// A second Esc closes the settings dialog.
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogNone {
		t.Errorf("dialog = %v after second Esc, want no dialog", m.dialog.kind)
	}
}

func TestPermissionsModePersists(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// An unrelated key already in settings.json must survive.
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte("{\"futureOpt\": true}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := openAdvancedSettings(t)
	if m.permMode != permAsk {
		t.Fatalf("permMode = %q, want ask by default", m.permMode)
	}
	// Enter cycles ask -> full access.
	m = press(t, m, tea.KeyEnter)
	if m.permMode != permFull {
		t.Fatalf("permMode = %q after Enter, want full access", m.permMode)
	}
	if got := loadPermissionsMode(); got != permFull {
		t.Errorf("loadPermissionsMode() = %q, want full access", got)
	}
	// A fresh model loads it, with the registry row following.
	m2 := New("/tmp/gopencode-work")
	if m2.permMode != permFull {
		t.Errorf("fresh model permMode = %q, want full access", m2.permMode)
	}
	if m2.advancedSettings[0].idx != 1 {
		t.Errorf("fresh model Permissions mode idx = %d, want 1", m2.advancedSettings[0].idx)
	}
	// settings.json holds the mode and kept the unknown key.
	data, err := os.ReadFile(filepath.Join(cfgDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["permissionsMode"] != permFull {
		t.Errorf("settings.json permissionsMode = %v, want full access", doc["permissionsMode"])
	}
	if doc["futureOpt"] != true {
		t.Error("settings.json must keep unknown keys")
	}
	// Enter again cycles back to ask and persists that too.
	m = press(t, m, tea.KeyEnter)
	if m.permMode != permAsk {
		t.Fatalf("permMode = %q after second Enter, want ask", m.permMode)
	}
	if got := loadPermissionsMode(); got != permAsk {
		t.Errorf("loadPermissionsMode() = %q after second Enter, want ask", got)
	}
}

func TestFullAccessSkipsPermissionPanel(t *testing.T) {
	isolateConfigDir(t)
	m := sessionModel(t)
	m.setPermissionsMode(permFull)
	m = rightClickTool(t, m, "bash", "$ go version")
	if m.permission != nil {
		t.Error("full access must not open the permission panel")
	}
	if m.permOutcome != "auto" {
		t.Errorf("permOutcome = %q, want \"auto\"", m.permOutcome)
	}
	if m.cur().running {
		t.Error("full access must not leave the session running")
	}
	m.viewport.GotoBottom()
	m.syncFollow()
	view := render120x32(t, m)
	viewHas(t, view, "Auto-accepted (full access): $ go version")
	if strings.Contains(stripANSI(view), "Permission required") {
		t.Error("full access must not show the permission panel")
	}
}

func TestAskShowsPermissionPanel(t *testing.T) {
	isolateConfigDir(t)
	m := sessionModel(t)
	if m.permMode != permAsk {
		t.Fatalf("permMode = %q, want ask by default", m.permMode)
	}
	m = rightClickTool(t, m, "bash", "$ go version")
	if m.permission == nil {
		t.Fatal("ask mode must open the permission panel")
	}
	if !m.cur().running {
		t.Error("session must be running while the permission is pending")
	}
	view := render120x32(t, m)
	viewHas(t, view, "Permission required", "Shell command", "$ go version")
}

func TestBaseSettingsFirstScreenUnchanged(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	viewHas(t, view, "Search settings", "Appearance", "Theme", "opencode", "Color mode", "system", "Session", "Sidebar")
	// The Advanced entry lives at the end of the list, below the
	// fold: the first screen is exactly ocd's (10 visible rows).
	if strings.Contains(stripANSI(view), "Advanced settings") {
		t.Error("base settings first screen must not show the Advanced entry")
	}
}

func TestFooterShowsFullAccess(t *testing.T) {
	isolateConfigDir(t)
	m := sessionModel(t)
	m.setPermissionsMode(permFull)
	view := render120x32(t, m)
	if !strings.Contains(stripANSI(view), "full access") {
		t.Error("footer must show the full access mode")
	}
	// Ask mode shows no such marker: the footer stays 1:1.
	m.setPermissionsMode(permAsk)
	view = render120x32(t, m)
	if strings.Contains(stripANSI(view), "full access") {
		t.Error("footer must not show full access in ask mode")
	}
}

// TestMaxStepsRow: the Advanced screen has a Max steps row
// (wave 5): it shows the configured cap (30 by default), Enter
// cycles it (30 -> 50), and the choice persists in settings.json
// next to the permissions mode.
func TestMaxStepsRow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if got := loadMaxSteps(); got != defaultMaxSteps {
		t.Fatalf("loadMaxSteps() = %d, want the default %d", got, defaultMaxSteps)
	}
	m := openAdvancedSettings(t)
	view := render120x32(t, m)
	viewHas(t, view, "Max steps")
	if !strings.Contains(stripANSI(view), "30") {
		t.Error("advanced screen must show the default max steps (30)")
	}
	// Down to the Max steps row: its description shows, and
	// Enter cycles 30 -> 50.
	m = press(t, m, tea.KeyDown)
	view = render120x32(t, m)
	viewHas(t, view, "Maximum tool rounds per turn before the model summarizes in text")
	m = press(t, m, tea.KeyEnter)
	if got := loadMaxSteps(); got != 50 {
		t.Errorf("loadMaxSteps() = %d after Enter, want 50", got)
	}
	m2 := New("/tmp/gopencode-work")
	if m2.advancedSettings[1].idx != 3 || m2.advancedSettings[1].values[3] != "50" {
		t.Errorf("fresh model Max steps row = idx %d values %v, want idx 3 (\"50\")", m2.advancedSettings[1].idx, m2.advancedSettings[1].values)
	}
	// settings.json holds the cap.
	data, err := os.ReadFile(filepath.Join(dir, ".gopencode", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["maxSteps"] != float64(50) {
		t.Errorf("settings.json maxSteps = %v, want 50", doc["maxSteps"])
	}
}

// TestMaxStepsPersistence: the stored cap survives a reload,
// clamps to 1..200, and an invalid value falls back to the
// default instead of breaking the loop.
func TestMaxStepsPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	saveMaxSteps(100)
	if got := loadMaxSteps(); got != 100 {
		t.Errorf("loadMaxSteps() = %d, want 100", got)
	}
	saveMaxSteps(999)
	if got := loadMaxSteps(); got != maxStepsMax {
		t.Errorf("loadMaxSteps() = %d after 999, want the clamp %d", got, maxStepsMax)
	}
	saveMaxSteps(0)
	if got := loadMaxSteps(); got != defaultMaxSteps {
		t.Errorf("loadMaxSteps() = %d after 0, want the default %d", got, defaultMaxSteps)
	}
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte("{\"maxSteps\": \"many\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadMaxSteps(); got != defaultMaxSteps {
		t.Errorf("loadMaxSteps() = %d with a non-numeric value, want the default %d", got, defaultMaxSteps)
	}
	// A hand-edited value outside the cycle list still shows
	// honestly on the row (inserted, sorted) instead of showing
	// a different cycle value.
	saveMaxSteps(40)
	s := advancedSettingsFor(permAsk, loadMaxSteps(), true, false, "")
	if s[1].idx != 3 || s[1].values[3] != "40" {
		t.Errorf("Max steps row = idx %d values %v, want idx 3 (\"40\")", s[1].idx, s[1].values)
	}
}

// TestCommandCodeSettingsPersistence: the Command Code options
// survive a reload in settings.json ("commandcode"), an invalid
// effort is dropped instead of persisted, and the default pair
// removes the section instead of leaving an empty object.
func TestCommandCodeSettingsPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if zdr, effort := loadCommandCodeSettings(); zdr || effort != "" {
		t.Errorf("loadCommandCodeSettings() = %v %q, want false \"\"", zdr, effort)
	}
	saveCommandCodeSettings(true, "high")
	if zdr, effort := loadCommandCodeSettings(); !zdr || effort != "high" {
		t.Errorf("loadCommandCodeSettings() = %v %q, want true \"high\"", zdr, effort)
	}
	saveCommandCodeSettings(false, "ultra")
	if _, effort := loadCommandCodeSettings(); effort != "" {
		t.Errorf("loadCommandCodeSettings() effort = %q after \"ultra\", want \"\"", effort)
	}
	saveCommandCodeSettings(false, "")
	data, err := os.ReadFile(filepath.Join(dir, ".gopencode", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["commandcode"]; ok {
		t.Errorf("settings.json still has a commandcode section with defaults: %v", doc["commandcode"])
	}
}

// TestCommandCodeAdvancedRows: the Advanced screen carries the
// Command Code rows, the setters move the rows and persist, and a
// fresh model picks the stored values up.
func TestCommandCodeAdvancedRows(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s := advancedSettingsFor(permAsk, defaultMaxSteps, true, true, "high")
	var zdrRow, effortRow *setting
	for i := range s {
		switch s[i].title {
		case "Command Code zero data retention":
			zdrRow = &s[i]
		case "Command Code reasoning effort":
			effortRow = &s[i]
		}
	}
	if zdrRow == nil || effortRow == nil {
		t.Fatal("Advanced registry has no Command Code rows")
	}
	if zdrRow.idx != 1 || zdrRow.values[zdrRow.idx] != "on" {
		t.Errorf("ZDR row = idx %d values %v, want idx 1 (\"on\")", zdrRow.idx, zdrRow.values)
	}
	if effortRow.idx != 3 || effortRow.values[effortRow.idx] != "high" {
		t.Errorf("effort row = idx %d values %v, want idx 3 (\"high\")", effortRow.idx, effortRow.values)
	}
	m := New("/tmp/gopencode-work")
	m.setCommandCodeZDR(true)
	m.setCommandCodeEffort("low")
	if !m.ccZDR || m.ccEffort != "low" {
		t.Errorf("model ccZDR/ccEffort = %v %q, want true \"low\"", m.ccZDR, m.ccEffort)
	}
	if zdr, effort := loadCommandCodeSettings(); !zdr || effort != "low" {
		t.Errorf("persisted settings = %v %q, want true \"low\"", zdr, effort)
	}
	m2 := New("/tmp/gopencode-work")
	if !m2.ccZDR || m2.ccEffort != "low" {
		t.Errorf("fresh model ccZDR/ccEffort = %v %q, want true \"low\"", m2.ccZDR, m2.ccEffort)
	}
}

// TestCommandCodeZDRFromEnv: CMD_ZDR=1 at startup turns ZDR on
// even with no setting saved, like the CLI; any other value
// leaves it off.
func TestCommandCodeZDRFromEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("CMD_ZDR", "1")
	m := New("/tmp/gopencode-work")
	if !m.ccZDR {
		t.Error("ccZDR = false with CMD_ZDR=1, want true")
	}
	t.Setenv("CMD_ZDR", "yes")
	m2 := New("/tmp/gopencode-work")
	if m2.ccZDR {
		t.Error("ccZDR = true with CMD_ZDR=yes, want false (only \"1\" turns it on)")
	}
}

// TestCommandCodeRowsCycleInDialog: cycling the ZDR row in the
// Advanced screen applies and persists the choice.
func TestCommandCodeRowsCycleInDialog(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := openAdvancedSettings(t)
	m = typeText(t, m, "zero data")
	m = press(t, m, tea.KeyEnter)
	if !m.ccZDR {
		t.Error("ccZDR = false after cycling the ZDR row to on, want true")
	}
	if zdr, _ := loadCommandCodeSettings(); !zdr {
		t.Error("persisted ZDR = false after cycling the row, want true")
	}
}
