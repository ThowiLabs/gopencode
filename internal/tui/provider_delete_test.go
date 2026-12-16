package tui

// Tests for deleting a custom provider (change 1): the provider
// and its models leave the /models selector immediately, the
// current model falls back, and module providers are not deletable.

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func twoProviderModel(t *testing.T) Model {
	t.Helper()
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", Models: []string{"acme-1", "acme-2"}},
		{ID: "zeta", Name: "Zeta", BaseURL: "https://zeta.example/v1", Models: []string{"z-1"}},
	}
	return m
}

func TestDeleteCustomProviderFallsBackToAnotherModel(t *testing.T) {
	m := twoProviderModel(t)
	m.upsertCustomProvider(m.providers[0])
	m.upsertCustomProvider(m.providers[1])
	m.prefs.Selected = &modelKey{Provider: "acme", Model: "acme-1"}
	m.prefs.Favorite = []modelKey{{Provider: "acme", Model: "acme-2"}}
	m.prefs.Recent = []modelKey{{Provider: "acme", Model: "acme-1"}}
	m.prefs.save()
	m.cur().model = "acme/acme-1"

	if !m.deleteCustomProvider("acme") {
		t.Fatal("deleteCustomProvider(acme) = false, want true")
	}
	if p := m.findCustomProvider("acme"); p != nil {
		t.Errorf("acme still present after delete: %+v", p)
	}
	// providers.json no longer has it (a reload proves it).
	if got, _ := loadCustomProviders(); len(got) != 1 || got[0].ID != "zeta" {
		t.Errorf("reloaded providers = %v, want [zeta]", got)
	}
	// The selector lost its models immediately (no restart).
	m = openModelsDialog(t, m)
	for _, r := range m.dialogRows() {
		if strings.HasPrefix(r.action, "model:acme/") || strings.HasPrefix(r.action, "section:acme/") {
			t.Errorf("models dialog still lists an acme model: %v", r)
		}
	}
	// The current model fell back to the other provider's first
	// model, and favorites/recents were pruned.
	if m.prefs.Selected == nil || *m.prefs.Selected != (modelKey{Provider: "zeta", Model: "z-1"}) {
		t.Errorf("selected = %v, want zeta/z-1", m.prefs.Selected)
	}
	if m.cur().model != "zeta/z-1" {
		t.Errorf("session model = %q, want zeta/z-1", m.cur().model)
	}
	if len(m.prefs.Favorite) != 0 || len(m.prefs.Recent) != 0 {
		t.Errorf("favorite = %v, recent = %v, want both empty", m.prefs.Favorite, m.prefs.Recent)
	}
}

func TestDeleteCustomProviderFallsBackToNoModel(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", Models: []string{"acme-1"}},
	}
	m.upsertCustomProvider(m.providers[0])
	m.prefs.Selected = &modelKey{Provider: "acme", Model: "acme-1"}
	m.prefs.save()
	m.cur().model = "acme/acme-1"

	if !m.deleteCustomProvider("acme") {
		t.Fatal("deleteCustomProvider(acme) = false, want true")
	}
	if got, _ := loadCustomProviders(); len(got) != 0 {
		t.Error("providers.json still lists a provider after the last delete")
	}
	if m.prefs.Selected != nil {
		t.Errorf("selected = %v, want nil (no model left)", m.prefs.Selected)
	}
	if m.cur().model != "" {
		t.Errorf("session model = %q, want empty (no model left)", m.cur().model)
	}
	// The selector is empty now.
	m = openModelsDialog(t, m)
	if rows := m.dialogRows(); len(rows) != 0 {
		t.Errorf("models dialog rows = %v, want none", rows)
	}
}

func TestDeleteCustomProviderRefusesModuleProvider(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "commandcode", Name: "CommandCode", ModuleID: "commandcode", Models: []string{"beam-1"}},
	}
	if m.deleteCustomProvider("commandcode") {
		t.Error("deleteCustomProvider(commandcode) = true, want false (module providers are not deletable)")
	}
	if p := m.findCustomProvider("commandcode"); p == nil {
		t.Error("module provider is gone after a refused delete")
	}
	if m.deleteCustomProvider("missing") {
		t.Error("deleteCustomProvider(missing) = true, want false")
	}
}

func TestProviderDeleteKeyTwoStepConfirm(t *testing.T) {
	m := twoProviderModel(t)
	m.upsertCustomProvider(m.providers[0])
	m.upsertCustomProvider(m.providers[1])
	m.prefs.Selected = &modelKey{Provider: "acme", Model: "acme-1"}
	m.cur().model = "acme/acme-1"
	m = openAuthDialog(t, m)
	rows := m.dialogRows()
	sel := -1
	for i, r := range rows {
		if r.action == "edit-provider:acme" {
			sel = i
			break
		}
	}
	if sel < 0 {
		t.Fatalf("acme row not in the auth dialog: %v", rows)
	}
	m.dialog.sel = sel
	// First ctrl+d only arms: the row shows the confirm text and
	// the provider is still there.
	m = press(t, m, tea.KeyCtrlD)
	if m.deleteArmed != "acme" {
		t.Fatalf("deleteArmed = %q, want acme after the first ctrl+d", m.deleteArmed)
	}
	if rows := m.dialogRows(); rows[sel].label != "Press ctrl+d again to confirm" || !rows[sel].danger {
		t.Errorf("armed row = %+v, want the confirm label in the destructive style", rows[sel])
	}
	if p := m.findCustomProvider("acme"); p == nil {
		t.Error("provider deleted by the first ctrl+d (must only arm)")
	}
	// The confirm step is visible on screen.
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "Press ctrl+d again to confirm") || !strings.Contains(view, "delete") {
		t.Errorf("armed auth view missing the confirm label or the delete hint:\n%s", view)
	}
	// Second ctrl+d on the same row deletes: the dialog stays
	// open on /login, the provider is gone and the selection fell
	// back to zeta.
	m = press(t, m, tea.KeyCtrlD)
	if m.deleteArmed != "" {
		t.Errorf("deleteArmed = %q, want empty after the delete", m.deleteArmed)
	}
	if m.dialog.kind != dialogAuth {
		t.Errorf("dialog = %v after delete, want the auth dialog still open", m.dialog.kind)
	}
	if p := m.findCustomProvider("acme"); p != nil {
		t.Errorf("acme still present after the confirmed delete: %+v", p)
	}
	if got, _ := loadCustomProviders(); len(got) != 1 {
		t.Error("providers.json still lists acme after the confirmed delete")
	}
	if m.cur().model != "zeta/z-1" {
		t.Errorf("session model = %q, want zeta/z-1", m.cur().model)
	}
	// ctrl+d on "Add custom provider" does nothing.
	rows = m.dialogRows()
	for i, r := range rows {
		if r.action == "custom-provider" {
			m.dialog.sel = i
			break
		}
	}
	m = press(t, m, tea.KeyCtrlD)
	if m.deleteArmed != "" {
		t.Errorf("deleteArmed = %q after ctrl+d on Add custom provider, want empty", m.deleteArmed)
	}
	if len(m.providers) != 1 {
		t.Errorf("providers = %d after ctrl+d on Add, want 1 (zeta)", len(m.providers))
	}
}
