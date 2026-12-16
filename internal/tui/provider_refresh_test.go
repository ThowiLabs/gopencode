package tui

// Tests for editing a custom provider and the background model-list
// refresh (provider.go): the edit form, the 5-minute TTL, the
// failure note that keeps the saved list, and the selected-model
// fallback when a refreshed list drops the current model.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// runCmdMsgs executes a tea.Cmd and feeds every message it
// produces back into the model (unwrapping tea.BatchMsg, which
// refreshStaleProvidersCmd returns for several providers). A
// batch member is itself a command, so it is executed — not fed
// to Update as a message — and its result is fed back in turn.
func runCmdMsgs(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	switch b := msg.(type) {
	case tea.BatchMsg:
		for _, inner := range b {
			if inner == nil {
				continue
			}
			m = runCmdMsgs(t, m, inner)
		}
	case nil:
		// A batch with no commands yields no message.
	default:
		updated, _ := m.Update(msg)
		m = updated.(Model)
	}
	return m
}

// countingModelsServer serves GET /v1/models with the given ids and
// counts the hits (so tests can prove the TTL skipped a fetch).
func countingModelsServer(t *testing.T, ids ...string) (*httptest.Server, *int) {
	t.Helper()
	hits := 0
	body, _ := json.Marshal(map[string]any{
		"object": "list",
		"data": func() []map[string]string {
			var out []map[string]string
			for _, id := range ids {
				out = append(out, map[string]string{"id": id, "object": "model"})
			}
			return out
		}(),
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		// Only /v1/models fetches count: the refresh also
		// probes /props for the server's running context, and
		// that probe must not look like a second models fetch.
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// openEditForm opens the edit form for the provider through the
// auth dialog (the user flow: /auth -> the provider row -> Enter)
// and returns the model with the form open.
func openEditForm(t *testing.T, m Model, name string) Model {
	t.Helper()
	m = openAuthDialog(t, m)
	m = typeText(t, m, name)
	rows := m.dialogRows()
	if len(rows) != 1 || rows[0].label != name {
		t.Fatalf("filtered auth rows = %v, want [%s]", rows, name)
	}
	if rows[0].action != "edit-provider:"+customProviderID(name) {
		t.Fatalf("auth row action = %q, want edit-provider:%s", rows[0].action, customProviderID(name))
	}
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogCustomProvider {
		t.Fatalf("dialog = %v, want the custom-provider form", m.dialog.kind)
	}
	return m
}

func TestAuthDialogListsCustomProvidersForEdit(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", Models: []string{"acme-1"}},
		{ID: "zeta", Name: "Zeta", BaseURL: "https://zeta.example/v1", Models: []string{"z-1"}},
	}
	m = openAuthDialog(t, m)
	// The Custom section lists both providers before "Add custom
	// provider" (the first screen is unchanged: the section is
	// below the 10-line window, so filter for one).
	m = typeText(t, m, "zeta")
	rows := m.dialogRows()
	if len(rows) != 1 || rows[0].label != "Zeta" || rows[0].action != "edit-provider:zeta" {
		t.Fatalf("filtered auth rows = %v, want [Zeta -> edit-provider:zeta]", rows)
	}
	if rows[0].detail != "edit provider" {
		t.Errorf("auth row detail = %q, want edit provider", rows[0].detail)
	}
	// Enter opens the edit form, prefilled with the saved values.
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogCustomProvider {
		t.Fatalf("dialog = %v, want the custom-provider form", m.dialog.kind)
	}
	if m.customForm.values[0] != "Zeta" || m.customForm.values[1] != "https://zeta.example/v1" {
		t.Errorf("form values = %v, want the saved Zeta name and URL", m.customForm.values)
	}
	if m.customForm.editID != "zeta" {
		t.Errorf("form editID = %q, want zeta", m.customForm.editID)
	}
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "Edit custom provider") {
		t.Error("edit form title is not 'Edit custom provider'")
	}
	// The API key stays masked in the edit form too.
	m.customForm.values[2] = "sk-secret-123"
	view = stripANSI(render120x32(t, m))
	if strings.Contains(view, "sk-secret-123") {
		t.Error("edit form shows the API key in plain text")
	}
}

func TestEditProviderFormSavesNewURLAndRefreshesModels(t *testing.T) {
	srvA, _ := fakeModelsServer(t, "acme-1", "acme-2")
	srvB, _ := fakeModelsServer(t, "acme-1", "acme-3", "acme-new")
	m := tempConfigModel(t)
	m.upsertCustomProvider(customProvider{ID: "acme", Name: "Acme", BaseURL: srvA.URL + "/v1", APIKey: "sk-test", Models: []string{"acme-1", "acme-2"}})
	m = openEditForm(t, m, "Acme")
	// Point the provider at the new tunnel URL (the user flow:
	// llama.cpp restarted behind a new cloudflared URL).
	m.customForm.values[1] = srvB.URL + "/v1"
	m.customForm.focus = customFormFields - 1
	m, msg := submitForm(t, m)
	updated, _ := m.Update(msg)
	m = updated.(Model)
	if m.dialog.kind != dialogModels {
		t.Fatalf("dialog = %v after edit fetch, want the models dialog", m.dialog.kind)
	}
	p := m.findCustomProvider("acme")
	if p == nil {
		t.Fatal("Acme provider is gone after the edit")
	}
	if p.BaseURL != srvB.URL+"/v1" {
		t.Errorf("BaseURL = %q, want the new URL %q", p.BaseURL, srvB.URL+"/v1")
	}
	if len(p.Models) != 3 || p.Models[1] != "acme-3" || p.Models[2] != "acme-new" {
		t.Errorf("Models = %v, want [acme-1 acme-3 acme-new]", p.Models)
	}
	if p.LastRefresh.IsZero() {
		t.Error("LastRefresh was not stamped on the edit save")
	}
	// The new list is persisted (providers.json) and shown:
	// filter to it, since the compiled-in CommandCode catalog
	// (26 rows) pushes a second provider below the fold. The
	// filter replaces the title, so check for it instead of
	// "Search models".
	saved, _ := loadCustomProviders()
	if len(saved) != 1 || len(saved[0].Models) != 3 || saved[0].BaseURL != srvB.URL+"/v1" {
		t.Errorf("saved providers = %+v, want the new URL and models", saved)
	}
	if saved[0].LastRefresh.IsZero() {
		t.Error("LastRefresh was not persisted in providers.json")
	}
	m = typeText(t, m, "acme")
	view := stripANSI(render120x32(t, m))
	for _, want := range []string{"acme", "Acme", "acme-3", "acme-new"} {
		if !strings.Contains(view, want) {
			t.Errorf("models view missing %q after the edit refresh", want)
		}
	}
}

func TestEditProviderKeepsIDOnRename(t *testing.T) {
	srv, _ := fakeModelsServer(t, "acme-1", "acme-2")
	m := tempConfigModel(t)
	m.upsertCustomProvider(customProvider{ID: "acme", Name: "Acme", BaseURL: srv.URL + "/v1", Models: []string{"acme-1", "acme-2"}})
	// The selected model keys the provider by id.
	m.prefs.Selected = &modelKey{Provider: "acme", Model: "acme-1"}
	m.prefs.save()
	m.cur().model = "acme/acme-1"
	m = openEditForm(t, m, "Acme")
	m.customForm.values[0] = "Acme Corp"
	m.customForm.focus = customFormFields - 1
	m, msg := submitForm(t, m)
	updated, _ := m.Update(msg)
	m = updated.(Model)
	if m.findCustomProvider("acme") == nil {
		t.Fatal("provider id changed on rename (want the same id)")
	}
	if m.findCustomProvider("acme-corp") != nil {
		t.Error("rename created a second provider id acme-corp")
	}
	if m.findCustomProvider("acme").Name != "Acme Corp" {
		t.Errorf("provider name = %q, want Acme Corp", m.findCustomProvider("acme").Name)
	}
	// The selected model still resolves: the rename did not
	// orphan the model.json keys.
	if _, ok := m.lookupKnownModel(*m.prefs.Selected); !ok {
		t.Errorf("selected model %v no longer resolves after the rename", *m.prefs.Selected)
	}
	if m.cur().model != "acme/acme-1" {
		t.Errorf("session model = %q, want acme/acme-1", m.cur().model)
	}
}

func TestEditProviderFetchFailureKeepsOldList(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := closed.URL
	closed.Close()
	m := tempConfigModel(t)
	m.upsertCustomProvider(customProvider{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:9/v1", Models: []string{"acme-1", "acme-2"}})
	m = openEditForm(t, m, "Acme")
	m.customForm.values[1] = url
	m.customForm.focus = customFormFields - 1
	m, msg := submitForm(t, m)
	updated, _ := m.Update(msg)
	m = updated.(Model)
	if m.dialog.kind != dialogCustomProvider {
		t.Fatalf("dialog = %v after a failed edit fetch, want the form", m.dialog.kind)
	}
	if !strings.Contains(m.customForm.err, "could not reach") {
		t.Errorf("err = %q, want a could-not-reach error", m.customForm.err)
	}
	// The saved provider is untouched: old URL, old models.
	p := m.findCustomProvider("acme")
	if p == nil || p.BaseURL != "http://127.0.0.1:9/v1" || len(p.Models) != 2 || p.Models[0] != "acme-1" {
		t.Errorf("provider after failed edit = %+v, want the old URL and models", p)
	}
	saved, _ := loadCustomProviders()
	if len(saved) != 1 || saved[0].BaseURL != "http://127.0.0.1:9/v1" {
		t.Errorf("saved providers = %+v, want the old URL", saved)
	}
}

func TestBackgroundRefreshUpdatesPersistedList(t *testing.T) {
	srv, hits := countingModelsServer(t, "acme-1", "acme-9")
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: srv.URL + "/v1", Models: []string{"acme-1"}},
	}
	// Opening /models starts the refresh (the list is stale: never
	// fetched) and the dialog shows the saved list at once.
	ok, cmd := m.runSlashCommand("models")
	if !ok || cmd == nil {
		t.Fatal("runSlashCommand(models) returned no refresh command for a stale provider")
	}
	if m.dialog.kind != dialogModels {
		t.Fatalf("dialog = %v, want the models dialog", m.dialog.kind)
	}
	m = runCmdMsgs(t, m, cmd)
	if *hits != 1 {
		t.Errorf("models endpoint hit %d times, want 1", *hits)
	}
	p := m.findCustomProvider("acme")
	if p == nil || len(p.Models) != 2 || p.Models[1] != "acme-9" {
		t.Errorf("provider Models = %v, want [acme-1 acme-9]", p)
	}
	if p.LastRefresh.IsZero() {
		t.Error("LastRefresh was not stamped by the background refresh")
	}
	// The refreshed list is persisted and shown.
	saved, _ := loadCustomProviders()
	if len(saved) != 1 || len(saved[0].Models) != 2 || saved[0].Models[1] != "acme-9" {
		t.Errorf("saved providers = %+v, want the refreshed models", saved)
	}
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "acme-9") {
		t.Error("models dialog does not show the refreshed model acme-9")
	}
}

func TestBackgroundRefreshKeepsListWhenEndpointHasNoModels(t *testing.T) {
	// 404: the endpoint does not serve /v1/models at all.
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv404.Close()
	// 200 with garbage: not a model list either.
	srvBad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>not json</html>"))
	}))
	defer srvBad.Close()
	// The compiled-in CommandCode provider is stale too, so
	// /models also refreshes its catalog: point it at a fast
	// failure so the test never touches the real gateway.
	ccSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer ccSrv.Close()
	t.Setenv("COMMANDCODE_BASE_URL", ccSrv.URL)
	for name, url := range map[string]string{"404": srv404.URL, "bad json": srvBad.URL} {
		m := tempConfigModel(t)
		m.upsertCustomProvider(customProvider{ID: "acme", Name: "Acme", BaseURL: url, Models: []string{"acme-1", "acme-2"}})
		cmd := m.openModelsDialog()
		if cmd == nil {
			t.Fatalf("%s: no refresh command for a stale provider", name)
		}
		m = runCmdMsgs(t, m, cmd)
		p := m.findCustomProvider("acme")
		if p == nil || len(p.Models) != 2 || p.Models[0] != "acme-1" || p.Models[1] != "acme-2" {
			t.Errorf("%s: Models = %v, want the saved [acme-1 acme-2]", name, p)
		}
		if p.refreshErr == "" {
			t.Errorf("%s: no refresh error recorded", name)
		}
		// The list is still shown, with a clear note: filter to
		// it, since the compiled-in CommandCode catalog (26
		// rows) pushes a second provider below the fold. The
		// filter replaces the title, so check for it instead of
		// "Search models".
		m = typeText(t, m, "acme")
		view := stripANSI(render120x32(t, m))
		for _, want := range []string{"acme", "acme-1", "acme-2", "Acme", "Showing saved list", "refresh failed"} {
			if !strings.Contains(view, want) {
				t.Errorf("%s: models view missing %q:\n%s", name, want, view)
			}
		}
		// Nothing was persisted over the saved list.
		saved, _ := loadCustomProviders()
		if len(saved) != 1 || len(saved[0].Models) != 2 {
			t.Errorf("%s: saved providers = %+v, want the saved list", name, saved)
		}
	}
}

func TestRefreshTTLAvoidsRepeatedFetches(t *testing.T) {
	oldTTL := modelsRefreshTTL
	modelsRefreshTTL = time.Second
	t.Cleanup(func() { modelsRefreshTTL = oldTTL })
	srv, hits := countingModelsServer(t, "acme-1")
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: srv.URL + "/v1", Models: []string{"acme-1"}, LastRefresh: time.Now()},
	}
	// Fresh list: no fetch on /models.
	if cmd := m.openModelsDialog(); cmd != nil {
		t.Error("openModelsDialog returned a refresh for a fresh list")
	}
	if *hits != 0 {
		t.Errorf("endpoint hit %d times for a fresh list, want 0", *hits)
	}
	// A list older than the TTL: one fetch, then none.
	m.providers[0].LastRefresh = time.Now().Add(-2 * time.Second)
	cmd := m.openModelsDialog()
	if cmd == nil {
		t.Fatal("openModelsDialog returned no refresh for a stale list")
	}
	m = runCmdMsgs(t, m, cmd)
	if *hits != 1 {
		t.Errorf("endpoint hit %d times, want 1", *hits)
	}
	if cmd := m.openModelsDialog(); cmd != nil {
		t.Error("second openModelsDialog refreshed again right after a good refresh")
	}
	if *hits != 1 {
		t.Errorf("endpoint hit %d times, want 1 (TTL)", *hits)
	}
	// No second fetch while one is in flight.
	m.providers[0].LastRefresh = time.Now().Add(-2 * time.Second)
	first := m.refreshProviderCmdIfStale(m.providers[0])
	if first == nil {
		t.Fatal("no refresh for a stale provider")
	}
	if second := m.refreshProviderCmdIfStale(m.providers[0]); second != nil {
		t.Error("second refresh started while one is in flight")
	}
	m = runCmdMsgs(t, m, first)
	if *hits != 2 {
		t.Errorf("endpoint hit %d times, want 2 (one in-flight fetch)", *hits)
	}
}

func TestRefreshFallsBackWhenSelectedModelVanishes(t *testing.T) {
	srv, _ := countingModelsServer(t, "new-1", "new-2")
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: srv.URL + "/v1", Models: []string{"old-1", "old-2"}},
	}
	m.prefs.Selected = &modelKey{Provider: "acme", Model: "old-2"}
	m.prefs.addRecent(modelKey{Provider: "acme", Model: "old-2"})
	m.prefs.save()
	m.cur().model = "acme/old-2"
	m = runCmdMsgs(t, m, m.openModelsDialog())
	if m.cur().model != "acme/new-1" {
		t.Errorf("session model = %q, want acme/new-1 (first available)", m.cur().model)
	}
	if m.prefs.Selected == nil || *m.prefs.Selected != (modelKey{Provider: "acme", Model: "new-1"}) {
		t.Errorf("selected = %v, want acme/new-1", m.prefs.Selected)
	}
	// The fallback is persisted (model.json).
	prefs := loadModelPrefs()
	if prefs.Selected == nil || *prefs.Selected != (modelKey{Provider: "acme", Model: "new-1"}) {
		t.Errorf("saved selected = %v, want acme/new-1", prefs.Selected)
	}
	// The vanished model is gone from the picker.
	view := stripANSI(render120x32(t, m))
	if strings.Contains(view, "old-2") {
		t.Error("models dialog still shows the vanished old-2")
	}
	if !strings.Contains(view, "new-1") || !strings.Contains(view, "new-2") {
		t.Error("models dialog missing the refreshed models")
	}
}

func TestRefreshKeepsSelectedModelWhenStillListed(t *testing.T) {
	srv, _ := countingModelsServer(t, "old-2", "new-1")
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: srv.URL + "/v1", Models: []string{"old-1", "old-2"}},
	}
	m.prefs.Selected = &modelKey{Provider: "acme", Model: "old-2"}
	m.cur().model = "acme/old-2"
	m = runCmdMsgs(t, m, m.openModelsDialog())
	if m.cur().model != "acme/old-2" {
		t.Errorf("session model = %q, want acme/old-2 (still listed)", m.cur().model)
	}
	if m.prefs.Selected == nil || *m.prefs.Selected != (modelKey{Provider: "acme", Model: "old-2"}) {
		t.Errorf("selected = %v, want acme/old-2", m.prefs.Selected)
	}
}

func TestModelSelectTriggersStaleRefresh(t *testing.T) {
	srv, hits := countingModelsServer(t, "acme-1", "acme-9")
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: srv.URL + "/v1", Models: []string{"acme-1"}},
	}
	m.openDialog(dialogModels)
	rows := m.dialogRows()
	sel := -1
	for i, r := range rows {
		if r.label == "acme-1" {
			sel = i
			break
		}
	}
	if sel < 0 {
		t.Fatalf("acme-1 not in the models dialog rows: %v", rows)
	}
	m.dialog.sel = sel
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.cur().model != "acme/acme-1" {
		t.Errorf("session model = %q, want acme/acme-1", m.cur().model)
	}
	if cmd == nil {
		t.Fatal("selecting a model from a stale provider returned no refresh command")
	}
	m = runCmdMsgs(t, m, cmd)
	if *hits != 1 {
		t.Errorf("endpoint hit %d times, want 1", *hits)
	}
	if p := m.findCustomProvider("acme"); p == nil || len(p.Models) != 2 || p.Models[1] != "acme-9" {
		t.Errorf("provider Models = %v, want [acme-1 acme-9]", p)
	}
}

func TestLastRefreshRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	when := time.Now().Add(-3 * time.Minute).Truncate(time.Second)
	saveCustomProviders([]customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", Models: []string{"acme-1"}, LastRefresh: when},
	})
	got, _ := loadCustomProviders()
	if len(got) != 1 || !got[0].LastRefresh.Equal(when) {
		t.Errorf("loaded LastRefresh = %v, want %v", got[0].LastRefresh, when)
	}
	// The file keeps ocd's shape: lastRefresh is a plain key
	// next to the provider fields.
	raw, _ := os.ReadFile(filepath.Join(dir, ".gopencode", "providers.json"))
	var doc struct {
		Provider map[string]map[string]any `json:"provider"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("providers.json is not valid JSON: %v", err)
	}
	if doc.Provider["acme"]["lastRefresh"] != when.Format(time.RFC3339) {
		t.Errorf("providers.json lastRefresh = %v, want %v", doc.Provider["acme"]["lastRefresh"], when.Format(time.RFC3339))
	}
	// A fresh list (within the TTL) does not need a refresh.
	if providerNeedsRefresh(got[0]) {
		t.Error("providerNeedsRefresh = true for a 3-minute-old list (TTL is 5 minutes)")
	}
	got[0].LastRefresh = time.Now().Add(-6 * time.Minute)
	if !providerNeedsRefresh(got[0]) {
		t.Error("providerNeedsRefresh = false for a 6-minute-old list")
	}
	if providerNeedsRefresh(customProvider{}) {
		// A provider never fetched (zero time) needs one.
	} else {
		t.Error("providerNeedsRefresh = false for a never-fetched provider")
	}
}
