package tui

// Tests for the real-models-only /models list and the persisted
// selected model: the fake ocd "Free" models are gone, the list
// shows only models from a configured provider, and the last
// picked model survives closing and reopening.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// tenModelProvider is a provider with ten models, for dialog tests
// that need a full list (the old tests used ocd's ten fake free
// models).
func tenModelProvider() customProvider {
	return customProvider{ID: "acme", Name: "Acme", Models: []string{
		"alpha", "bravo", "charlie", "delta", "echo",
		"foxtrot", "golf", "hotel", "india", "juliet",
	}}
}

func TestModelsListHasNoFakeModels(t *testing.T) {
	m := tempConfigModel(t)
	m = openModelsDialog(t, m)
	view := stripANSI(render120x32(t, m))
	// With no custom provider the list shows only the compiled-in
	// CommandCode models — no fake models, no "Free" section.
	// The Go-plan free models carry the " (go)" tag on the row.
	for _, want := range []string{"Search models", "Command Code", "reflection/beam-contributor:free (go)", "recursive/flint-v1.1:free (go)", "stealth/glyph-cluster:free (go)", "connect integration"} {
		if !strings.Contains(view, want) {
			t.Errorf("models view missing %q", want)
		}
	}
	for _, fake := range []string{"Big Pickle", "Free", "Seaglass", "Tidepool", "OpenCode", "Text · 200K"} {
		if strings.Contains(view, fake) {
			t.Errorf("models view must not show %q", fake)
		}
	}
	if rows := m.dialogRows(); len(rows) != 28 {
		t.Errorf("dialogRows = %d, want 28 (the CommandCode catalog)", len(rows))
	}
	// With a real provider, the list shows only its models.
	m.closeDialog()
	m.providers = []customProvider{{ID: "acme", Name: "Acme", Models: []string{"acme-1", "acme-2"}}}
	m = openModelsDialog(t, m)
	rows := m.dialogRows()
	if len(rows) != 2 || rows[0].label != "acme-1" || rows[1].label != "acme-2" {
		t.Errorf("dialogRows = %v, want [acme-1 acme-2]", rows)
	}
	for _, s := range m.modelsDef() {
		if s.header == "Free" {
			t.Errorf("modelsDef has a Free section: %v", s.rows)
		}
	}
	view = stripANSI(render120x32(t, m))
	for _, fake := range []string{"Big Pickle", "Free", "Seaglass", "OpenCode"} {
		if strings.Contains(view, fake) {
			t.Errorf("connected models view must not show %q", fake)
		}
	}
}

func TestModelPrefsPrunesFakeKeys(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(dir, ".gopencode", "model.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// model.json as saved by the old version: fake "Free" keys
	// (provider "OpenCode" / "opencode") mixed with a real one.
	doc := `{
  "favorite": [{"providerID": "OpenCode", "modelID": "big-pickle"}, {"providerID": "acme", "modelID": "acme-1"}],
  "recent": [{"providerID": "opencode", "modelID": "seaglass-alpha-free"}, {"providerID": "acme", "modelID": "acme-2"}],
  "selected": {"providerID": "OpenCode", "modelID": "big-pickle"}
}`
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	providers := []customProvider{{ID: "acme", Name: "Acme", Models: []string{"acme-1", "acme-2"}}}
	p := loadModelPrefs()
	if !p.pruneUnknownProviders(providers) {
		t.Error("pruneUnknownProviders must report the fake keys as dropped")
	}
	if len(p.Favorite) != 1 || p.Favorite[0] != (modelKey{Provider: "acme", Model: "acme-1"}) {
		t.Errorf("favorites after prune = %v, want [acme/acme-1]", p.Favorite)
	}
	if len(p.Recent) != 1 || p.Recent[0] != (modelKey{Provider: "acme", Model: "acme-2"}) {
		t.Errorf("recents after prune = %v, want [acme/acme-2]", p.Recent)
	}
	if p.Selected != nil {
		t.Errorf("selected after prune = %+v, want nil (fake provider)", p.Selected)
	}
	// Saving writes the cleaned file: no fake provider left.
	p.save()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, fake := range []string{"OpenCode", "opencode", "big-pickle", "seaglass-alpha-free"} {
		if strings.Contains(string(raw), fake) {
			t.Errorf("saved model.json still contains %q:\n%s", fake, raw)
		}
	}
	// A missing or empty model.json prunes to nothing, no crash.
	p2 := modelPrefs{raw: map[string]any{}}
	if p2.pruneUnknownProviders(nil) {
		t.Error("pruning empty prefs must report no change")
	}
}

func TestSelectedModelPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := size120x32(t, New(t.TempDir()))
	m.upsertCustomProvider(customProvider{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", Models: []string{"acme-1", "acme-2"}})
	// Pick acme-2 in /models.
	m = openModelsDialog(t, m)
	rows := m.dialogRows()
	for i, r := range rows {
		if r.label == "acme-2" {
			m.dialog.sel = i
			break
		}
	}
	m = press(t, m, tea.KeyEnter)
	if m.cur().model != "acme/acme-2" {
		t.Fatalf("session model = %q, want acme/acme-2", m.cur().model)
	}
	// model.json records the selection.
	saved := loadModelPrefs()
	if saved.Selected == nil || *saved.Selected != (modelKey{Provider: "acme", Model: "acme-2"}) {
		t.Fatalf("saved selected = %+v, want {acme acme-2}", saved.Selected)
	}
	// A fresh model (a restart) restores acme-2 as the active
	// model: the footer shows it.
	m2 := size120x32(t, New(t.TempDir()))
	if m2.cur().model != "acme/acme-2" {
		t.Errorf("restarted model = %q, want acme/acme-2", m2.cur().model)
	}
	view := stripANSI(render120x32(t, m2))
	if !strings.Contains(view, "acme-2") || !strings.Contains(view, "Acme") {
		t.Errorf("restarted footer must show acme-2 / Acme:\n%s", view)
	}
	// And /models opens on acme-2.
	m2 = openModelsDialog(t, m2)
	rows = m2.dialogRows()
	if m2.dialog.sel < 0 || m2.dialog.sel >= len(rows) || rows[m2.dialog.sel].label != "acme-2" {
		t.Errorf("reopened dialog sel = %d (%v), want the acme-2 row", m2.dialog.sel, rows)
	}
}

func TestSelectedModelFallbackWhenGone(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := size120x32(t, New(t.TempDir()))
	m.upsertCustomProvider(customProvider{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", Models: []string{"acme-1"}})
	// The saved selection points at a provider that no longer
	// exists: startup falls back to the first available model.
	writeModelJSON(t, dir, `{"selected": {"providerID": "gone", "modelID": "model-x"}}`)
	m2 := size120x32(t, New(t.TempDir()))
	if m2.cur().model != "acme/acme-1" {
		t.Errorf("restarted model = %q, want acme/acme-1 (fallback)", m2.cur().model)
	}
	// With no custom provider at all, the startup model is the
	// compiled-in module's default — and no crash.
	writeModelJSON(t, dir, `{"selected": {"providerID": "gone", "modelID": "model-x"}}`)
	if err := os.Remove(filepath.Join(dir, ".gopencode", "providers.json")); err != nil {
		t.Fatal(err)
	}
	m3 := size120x32(t, New(t.TempDir()))
	if m3.cur().model != "commandcode/reflection/beam-contributor:free" {
		t.Errorf("restarted model = %q, want the CommandCode default", m3.cur().model)
	}
	// With the module disabled too there is no model at all —
	// and no crash: the footer reads "No model".
	saveDisabledModules([]string{"commandcode"})
	m4 := size120x32(t, New(t.TempDir()))
	if m4.cur().model != "" {
		t.Errorf("restarted model = %q, want empty (module disabled)", m4.cur().model)
	}
	view := stripANSI(render120x32(t, m4))
	if !strings.Contains(view, "No model") {
		t.Errorf("footer with no model must read \"No model\":\n%s", view)
	}
}

// writeModelJSON replaces model.json in the test config dir.
func writeModelJSON(t *testing.T, dir, doc string) {
	t.Helper()
	path := filepath.Join(dir, ".gopencode", "model.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSelectedModelFromSectionPersists checks the Favorites/Recent
// copy (a "section:" action) also persists the selection.
func TestSelectedModelFromSectionPersists(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{{ID: "acme", Name: "Acme", Models: []string{"acme-1", "acme-2"}}}
	m.prefs.Recent = []modelKey{{Provider: "acme", Model: "acme-2"}}
	m = openModelsDialog(t, m)
	rows := m.dialogRows()
	for i, r := range rows {
		if r.label == "acme-2" && r.section {
			m.dialog.sel = i
			break
		}
	}
	m = press(t, m, tea.KeyEnter)
	if m.cur().model != "acme/acme-2" {
		t.Fatalf("session model = %q, want acme/acme-2", m.cur().model)
	}
	saved := loadModelPrefs()
	if saved.Selected == nil || *saved.Selected != (modelKey{Provider: "acme", Model: "acme-2"}) {
		t.Fatalf("saved selected = %+v, want {acme acme-2}", saved.Selected)
	}
}
