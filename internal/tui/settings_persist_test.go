package tui

// Tests for the /settings persistence fix (CHANGE 2): before it,
// cycling a base /settings row only changed the in-memory index
// and New() rebuilt defaultSettings() from scratch, so every
// option reverted on restart (Thinking "hide" included) — only
// Permissions survived, through its own "permissionsMode" key.
// Every row with a cycle value must now survive a restart: the
// value is written to settings.json on Enter and re-applied at
// startup.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// baseSettingValue is one base /settings row's current value.
func baseSettingValue(m Model, section, title string) string {
	for _, s := range m.settings {
		if s.section == section && s.title == title {
			if s.idx < len(s.values) {
				return s.values[s.idx]
			}
			return ""
		}
	}
	return ""
}

// valueRows are the base /settings rows with a cycle value,
// except Permissions (its own "permissionsMode" key) and Tabs
// Scope (state.json is its source of truth) — those two are
// covered by their own tests below.
func valueRows() []setting {
	var out []setting
	for _, s := range defaultSettings() {
		if len(s.values) == 0 {
			continue
		}
		if s.section == "Session" && s.title == "Permissions" {
			continue
		}
		if s.section == "Tabs" && s.title == "Scope" {
			continue
		}
		out = append(out, s)
	}
	return out
}

func TestBaseSettingsRoundTripAllRows(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rows := valueRows()
	if len(rows) == 0 {
		t.Fatal("no value rows found in defaultSettings()")
	}
	// Save a non-default value for every row, then reload.
	for _, s := range rows {
		want := s.values[len(s.values)-1]
		if want == s.values[s.idx] {
			want = s.values[0]
		}
		saveBaseSetting(s.section, s.title, want)
	}
	loaded := loadBaseSettings()
	if len(loaded) != len(rows) {
		t.Fatalf("loadBaseSettings() = %d entries, want %d", len(loaded), len(rows))
	}
	restored := defaultSettingsLoaded()
	for _, s := range rows {
		want := loaded[baseSettingKey(s.section, s.title)]
		if got := baseSettingValue(Model{settings: restored}, s.section, s.title); got != want {
			t.Errorf("%s/%s = %q after reload, want %q", s.section, s.title, got, want)
		}
	}
}

func TestBaseSettingsInvalidValueKeepsDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// A hand-edited value that is not one of the row's cycle
	// values must not break the row: it keeps its default.
	saveBaseSetting("Session", "Thinking", "banana")
	if got := baseSettingValue(Model{settings: defaultSettingsLoaded()}, "Session", "Thinking"); got != "hide" {
		t.Errorf("Thinking = %q with invalid saved value, want default \"hide\"", got)
	}
	// Unknown keys in the settings.json "settings" section
	// survive a later save.
	saveBaseSetting("Session", "Thinking", "show")
	doc := loadAdvancedSettingsDoc()
	section, ok := doc["settings"].(map[string]any)
	if !ok {
		t.Fatal("settings.json has no \"settings\" section after save")
	}
	if section["Session/Thinking"] != "show" {
		t.Errorf("saved Thinking = %v, want \"show\"", section["Session/Thinking"])
	}
	// An unknown key written by hand survives the save.
	raw, err := os.ReadFile(filepath.Join(dir, ".gopencode", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fileDoc map[string]any
	if err := json.Unmarshal(raw, &fileDoc); err != nil {
		t.Fatal(err)
	}
	fileDoc["settings"].(map[string]any)["Session/Nope"] = "x"
	data, _ := json.Marshal(fileDoc)
	if err := os.WriteFile(filepath.Join(dir, ".gopencode", "settings.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	saveBaseSetting("Session", "Thinking", "hide")
	if got := loadBaseSettings()["Session/Nope"]; got != "x" {
		t.Errorf("unknown key lost after save, got %q", got)
	}
}

func TestBaseSettingsCyclePersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogSettings {
		t.Fatalf("dialog = %v after /settings, want dialogSettings", m.dialog.kind)
	}
	// Cycle every value-bearing row once with Enter, exactly
	// like the user does, and record the new value.
	want := map[string]string{}
	for i := range m.settings {
		s := m.settings[i]
		if len(s.values) == 0 {
			continue
		}
		before := s.values[s.idx]
		m.dialog.sel = i
		m = press(t, m, tea.KeyEnter)
		after := m.settings[i].values[m.settings[i].idx]
		if after == before {
			t.Errorf("%s/%s did not cycle: still %q", s.section, s.title, after)
		}
		want[baseSettingKey(s.section, s.title)] = after
	}
	// The values are on disk before any restart.
	loaded := loadBaseSettings()
	for key, v := range want {
		if key == "Session/Permissions" {
			continue // own key, checked below
		}
		if key == "Tabs/Scope" {
			continue // state.json, checked below
		}
		if loaded[key] != v {
			t.Errorf("settings.json %s = %q, want %q", key, loaded[key], v)
		}
	}
	if got := loadPermissionsMode(); got != permFull {
		t.Errorf("permissionsMode on disk = %q, want %q", got, permFull)
	}
	if got := loadSessionScope(); !got {
		t.Error("session scope on disk = current directory, want global after cycling Scope")
	}
	// A fresh model (restart) shows every cycled value.
	m2 := New("/tmp/gopencode-work")
	for key, v := range want {
		// Split "Section/Title" (titles hold no slash; the
		// section is everything before the first slash).
		sec, title := key, ""
		for j := 0; j < len(key); j++ {
			if key[j] == '/' {
				sec, title = key[:j], key[j+1:]
				break
			}
		}
		if got := baseSettingValue(m2, sec, title); got != v {
			t.Errorf("after restart %s = %q, want %q", key, got, v)
		}
	}
	// Thinking "show" survived: the renderer sees it.
	if !m2.thinkingShown() {
		t.Error("thinkingShown() = false after restart, want true (Thinking cycled to show)")
	}
	if !m2.sessAll {
		t.Error("sessAll = false after restart, want true (Scope cycled to global)")
	}
	if m2.permMode != permFull {
		t.Errorf("permMode = %q after restart, want %q", m2.permMode, permFull)
	}
}
