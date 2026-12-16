package tui

// Tests for custom providers (OpenAI-compatible): the form, the
// /v1/models fetch, the connected /models picker and persistence.
// The config dir is pointed at a fresh temp HOME so no test
// touches the real ~/.gopencode.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// tempConfigModel returns a sized model whose config dir is a fresh
// temp dir (providers.json + model.json live there).
func tempConfigModel(t *testing.T) Model {
	t.Helper()
	isolateConfigDir(t)
	return size120x32(t, New(t.TempDir()))
}

// openAuthDialog opens the /auth dialog and returns the model.
func openAuthDialog(t *testing.T, m Model) Model {
	t.Helper()
	m = typeText(t, m, "/auth")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogAuth {
		t.Fatalf("dialog = %v, want the auth dialog", m.dialog.kind)
	}
	return m
}

// fakeModelsServer serves GET /v1/models with the given ids and
// records the Authorization header it saw.
func fakeModelsServer(t *testing.T, ids ...string) (*httptest.Server, *string) {
	t.Helper()
	var auth string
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
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &auth
}

// submitForm presses Enter on the form's last field and runs the
// returned command, feeding its message back into the model.
func submitForm(t *testing.T, m Model) (Model, tea.Msg) {
	t.Helper()
	if m.customForm.focus != customFormFields-1 {
		t.Fatalf("form focus = %d, want %d (last field)", m.customForm.focus, customFormFields-1)
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("submit returned no command (expected the fetch)")
	}
	return m, cmd()
}

func TestCustomProviderID(t *testing.T) {
	for in, want := range map[string]string{
		"Acme": "acme", "My Provider": "my-provider",
		"  spaced  out  ": "spaced-out", "a/b_c": "a-b-c",
		"UPPER": "upper", "": "",
	} {
		if got := customProviderID(in); got != want {
			t.Errorf("customProviderID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFetchOpenAIModels(t *testing.T) {
	srv, auth := fakeModelsServer(t, "acme-1", "acme-2", "acme-1")
	// ocd-style base URL (ends in /v1): GET {baseURL}/models.
	ids, err := fetchOpenAIModels(srv.URL+"/v1/", "sk-test")
	if err != nil {
		t.Fatalf("fetchOpenAIModels: %v", err)
	}
	if len(ids) != 2 || ids[0] != "acme-1" || ids[1] != "acme-2" {
		t.Errorf("ids = %v, want [acme-1 acme-2] (deduped, order kept)", ids)
	}
	if *auth != "Bearer sk-test" {
		t.Errorf("Authorization = %q, want Bearer sk-test", *auth)
	}
	// Plain base URL (no /v1): GET {baseURL}/v1/models.
	if _, err := fetchOpenAIModels(srv.URL, ""); err != nil {
		t.Fatalf("fetchOpenAIModels without /v1: %v", err)
	}
	if *auth != "" {
		t.Errorf("Authorization = %q, want empty without a key", *auth)
	}
}

func TestFetchOpenAIModelsErrors(t *testing.T) {
	// Non-200.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	defer srv.Close()
	if _, err := fetchOpenAIModels(srv.URL, ""); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("non-200 err = %v, want a 401 error", err)
	}
	// Bad JSON.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer srv2.Close()
	if _, err := fetchOpenAIModels(srv2.URL, ""); err == nil || !strings.Contains(err.Error(), "model list") {
		t.Errorf("bad JSON err = %v, want a model-list error", err)
	}
	// Empty data.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv3.Close()
	if _, err := fetchOpenAIModels(srv3.URL, ""); err == nil || !strings.Contains(err.Error(), "no models") {
		t.Errorf("empty data err = %v, want a no-models error", err)
	}
	// Unreachable endpoint.
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := closed.URL
	closed.Close()
	if _, err := fetchOpenAIModels(url, ""); err == nil || !strings.Contains(err.Error(), "could not reach") {
		t.Errorf("unreachable err = %v, want a could-not-reach error", err)
	}
	// Bad scheme / empty.
	if _, err := fetchOpenAIModels("example.com/v1", ""); err == nil || !strings.Contains(err.Error(), "http://") {
		t.Errorf("bad scheme err = %v, want an http(s) error", err)
	}
	if _, err := fetchOpenAIModels("", ""); err == nil {
		t.Errorf("empty base URL: want an error")
	}
}

func TestProvidersSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	want := []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", APIKey: "sk-1", Models: []string{"acme-1", "acme-2"}},
		{ID: "zeta", Name: "Zeta", BaseURL: "https://zeta.example/v1", Models: []string{"z-1"}},
	}
	saveCustomProviders(want)
	got, _ := loadCustomProviders()
	if len(got) != 2 {
		t.Fatalf("loaded %d providers, want 2", len(got))
	}
	// Sorted by display name (Acme before Zeta).
	if got[0].ID != "acme" || got[0].APIKey != "sk-1" || len(got[0].Models) != 2 || got[0].Models[1] != "acme-2" {
		t.Errorf("loaded[0] = %+v, want the Acme provider", got[0])
	}
	if got[1].ID != "zeta" || got[1].BaseURL != "https://zeta.example/v1" {
		t.Errorf("loaded[1] = %+v, want the Zeta provider", got[1])
	}
	// The file is in ocd's `provider` map shape.
	raw, _ := os.ReadFile(filepath.Join(dir, ".gopencode", "providers.json"))
	var doc struct {
		Provider map[string]struct {
			Options struct {
				BaseURL string `json:"baseURL"`
			} `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("providers.json is not valid JSON: %v", err)
	}
	if doc.Provider["acme"].Options.BaseURL != "http://127.0.0.1:8765/v1" {
		t.Errorf("providers.json acme baseURL = %q", doc.Provider["acme"].Options.BaseURL)
	}
	// A damaged file loads as empty (like prefs.go).
	_ = os.WriteFile(providersFile(), []byte("{broken"), 0o644)
	if got, _ := loadCustomProviders(); len(got) != 0 {
		t.Errorf("damaged file loaded %d providers, want 0", len(got))
	}
	// A missing file loads as empty.
	_ = os.Remove(providersFile())
	if got, _ := loadCustomProviders(); len(got) != 0 {
		t.Errorf("missing file loaded %d providers, want 0", len(got))
	}
}

func TestAuthDialogListsAddCustomProvider(t *testing.T) {
	m := tempConfigModel(t)
	m = openAuthDialog(t, m)
	// The first screen is unchanged (the Custom section is below
	// the 10-line window): typing "custom" finds the row.
	m = typeText(t, m, "custom")
	rows := m.dialogRows()
	if len(rows) != 1 || rows[0].label != "Add custom provider" {
		t.Fatalf("filtered auth rows = %v, want [Add custom provider]", rows)
	}
	// Enter opens the form.
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogCustomProvider {
		t.Fatalf("dialog = %v, want the custom-provider form", m.dialog.kind)
	}
}

func TestCustomProviderFormFlow(t *testing.T) {
	srv, _ := fakeModelsServer(t, "acme-1", "acme-2")
	m := tempConfigModel(t)
	m = openAuthDialog(t, m)
	m = typeText(t, m, "custom")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogCustomProvider {
		t.Fatalf("dialog = %v, want the custom-provider form", m.dialog.kind)
	}
	// Name, then Enter to the Base URL field.
	m = typeText(t, m, "Acme")
	m = press(t, m, tea.KeyEnter)
	if m.customForm.focus != 1 {
		t.Fatalf("focus = %d after Enter, want 1", m.customForm.focus)
	}
	m = typeText(t, m, srv.URL+"/v1")
	m = press(t, m, tea.KeyEnter)
	if m.customForm.focus != 2 {
		t.Fatalf("focus = %d after Enter, want 2", m.customForm.focus)
	}
	// API key, then Enter through the context window field to
	// the extra body field, then submit (fetch runs).
	m = typeText(t, m, "sk-test")
	m = press(t, m, tea.KeyEnter)
	if m.customForm.focus != ctxWindowField {
		t.Fatalf("focus = %d after Enter, want %d (ctx window field)", m.customForm.focus, ctxWindowField)
	}
	m = press(t, m, tea.KeyEnter)
	if m.customForm.focus != customFormFields-1 {
		t.Fatalf("focus = %d after Enter, want %d (extra body field)", m.customForm.focus, customFormFields-1)
	}
	m, msg := submitForm(t, m)
	if !m.customForm.fetching {
		t.Error("form is not fetching after submit")
	}
	updated, _ := m.Update(msg)
	m = updated.(Model)
	if m.dialog.kind != dialogModels {
		t.Fatalf("dialog = %v after fetch, want the models dialog", m.dialog.kind)
	}
	// The provider is saved, with its models.
	if p := m.findCustomProvider("acme"); p == nil || len(p.Models) != 2 || p.Models[0] != "acme-1" {
		t.Fatalf("saved provider = %+v, want Acme with [acme-1 acme-2]", p)
	}
	if _, err := os.Stat(providersFile()); err != nil {
		t.Errorf("providers.json not written: %v", err)
	}
	// The models dialog shows the provider's section: filter to
	// it, since the compiled-in CommandCode catalog (26 rows)
	// pushes a second provider below the fold. The filter
	// replaces the title, so check for it instead of
	// "Search models".
	m = typeText(t, m, "acme")
	view := render120x32(t, m)
	viewHas(t, view, "acme", "Acme", "acme-1", "acme-2", "connect integration")
	// Select the first custom model: it becomes the active model
	// (with its provider) and is recorded as most recent.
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
	m = press(t, m, tea.KeyEnter)
	if m.cur().model != "acme/acme-1" {
		t.Errorf("session model = %q, want acme/acme-1", m.cur().model)
	}
	if m.modelName() != "acme-1" || m.modelProvider() != "Acme" {
		t.Errorf("modelName = %q, modelProvider = %q, want acme-1 / Acme", m.modelName(), m.modelProvider())
	}
	if len(m.prefs.Recent) == 0 || m.prefs.Recent[0] != (modelKey{Provider: "acme", Model: "acme-1"}) {
		t.Errorf("recent = %v, want acme/acme-1 first", m.prefs.Recent)
	}
	// The home metadata row shows the custom model.
	view = render120x32(t, m)
	viewHas(t, view, "acme-1", "Acme")
}

func TestCustomProviderFormMasksAPIKey(t *testing.T) {
	m := tempConfigModel(t)
	m.openCustomProviderForm()
	m = size120x32(t, m)
	m = typeText(t, m, "Acme")
	m = press(t, m, tea.KeyEnter)
	m = typeText(t, m, "http://127.0.0.1:9/v1")
	m = press(t, m, tea.KeyEnter)
	m = typeText(t, m, "sk-secret-123")
	view := stripANSI(render120x32(t, m))
	if strings.Contains(view, "sk-secret-123") {
		t.Error("view shows the API key in plain text (must be masked)")
	}
	if n := strings.Count(view, "•"); n != 13 {
		t.Errorf("view has %d bullets, want 13 (one per key rune)", n)
	}
}

func TestCustomProviderFormValidation(t *testing.T) {
	m := tempConfigModel(t)
	m.openCustomProviderForm()
	// Empty name.
	m = press(t, m, tea.KeyEnter) // focus 0 -> 1
	m = press(t, m, tea.KeyEnter) // focus 1 -> 2
	m = press(t, m, tea.KeyEnter) // focus 2 -> 3 (ctx window)
	m = press(t, m, tea.KeyEnter) // focus 3 -> 4 (extra body)
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // submit
	m = updated.(Model)
	if cmd != nil {
		t.Error("submit with an empty name returned a fetch command")
	}
	if m.customForm.err != "Enter a provider name" {
		t.Errorf("err = %q, want Enter a provider name", m.customForm.err)
	}
	if m.dialog.kind != dialogCustomProvider {
		t.Errorf("dialog = %v, want the form to stay open", m.dialog.kind)
	}
	// Bad base URL scheme.
	m.customForm.values[0] = "Acme"
	m.customForm.values[1] = "example.com/v1"
	m.customForm.values[2] = ""
	m.customForm.focus = customFormFields - 1
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if cmd != nil {
		t.Error("submit with a bad base URL returned a fetch command")
	}
	if m.customForm.err != "Base URL must start with http:// or https://" {
		t.Errorf("err = %q, want the base-URL error", m.customForm.err)
	}
}

func TestCustomProviderFetchErrorShowsOnForm(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := closed.URL
	closed.Close()
	m := tempConfigModel(t)
	m.openCustomProviderForm()
	m.customForm.values = [5]string{"Acme", url, "", "", ""}
	m.customForm.focus = customFormFields - 1
	m, msg := submitForm(t, m)
	updated, _ := m.Update(msg)
	m = updated.(Model)
	if m.dialog.kind != dialogCustomProvider {
		t.Fatalf("dialog = %v after a failed fetch, want the form", m.dialog.kind)
	}
	if !strings.Contains(m.customForm.err, "could not reach") {
		t.Errorf("err = %q, want a could-not-reach error", m.customForm.err)
	}
	view := stripANSI(render120x32(t, size120x32(t, m)))
	if !strings.Contains(view, "could not reach") {
		t.Error("the form does not show the fetch error")
	}
}

func TestCustomModelsDialogConnected(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", Models: []string{"acme-1", "acme-2"}},
	}
	m.prefs.Recent = []modelKey{{Provider: "acme", Model: "acme-1"}}
	m = openModelsDialog(t, m)
	view := stripANSI(render120x32(t, m))
	for _, want := range []string{"Search models", "Recent", "acme-1", "Acme", "acme-2", "connect integration"} {
		if !strings.Contains(view, want) {
			t.Errorf("connected models view missing %q", want)
		}
	}
	// No fake models: no "Free" section and no ocd free names.
	for _, fake := range []string{"Free", "Big Pickle", "Seaglass", "Tidepool", "OpenCode"} {
		if strings.Contains(view, fake) {
			t.Errorf("connected models view must not show %q", fake)
		}
	}
	if strings.Contains(view, "Connect a provider for access to more models") {
		t.Error("connected picker still shows the free subtitle")
	}
	// The current model is sectioned (Recent), so ocd keeps the
	// selection on the first row and shows no ▪ marker: the
	// plain Acme copy of acme-1 is excluded from the list.
	m.cur().model = "acme/acme-1"
	m.closeDialog()
	m = openModelsDialog(t, m)
	rows := m.dialogRows()
	if m.dialog.sel != 0 || len(rows) == 0 || rows[0].label != "acme-1" || !rows[0].section {
		t.Errorf("sel = %d (%v), want 0 on the Recent acme-1 row", m.dialog.sel, rows[m.dialog.sel])
	}
	def := m.modelsDef()
	markers := 0
	for _, s := range def {
		if s.header == "Free" {
			t.Errorf("modelsDef still has a Free section: %v", s.rows)
		}
		for _, r := range s.rows {
			if r.marker {
				markers++
			}
		}
	}
	if markers != 0 {
		t.Errorf("found %d marker rows, want 0 (current model is sectioned)", markers)
	}
	// Pick acme-2 from its provider section.
	for i, r := range rows {
		if r.label == "acme-2" && !r.section {
			m.dialog.sel = i
			break
		}
	}
	m = press(t, m, tea.KeyEnter)
	if m.cur().model != "acme/acme-2" {
		t.Errorf("session model = %q, want acme/acme-2", m.cur().model)
	}
	// The filtered picker is flat and matches the provider name;
	// the order follows the picker's option order, so the recently
	// used acme-2 (selected above) comes first.
	m = openModelsDialog(t, m)
	m = typeText(t, m, "acme")
	rows = m.dialogRows()
	if len(rows) != 2 || rows[0].label != "acme-2" || rows[1].label != "acme-1" {
		t.Errorf("filtered rows = %v, want [acme-2 acme-1] (recent first)", rows)
	}
	if rows[0].detail != "Acme" || !rows[0].detailInline {
		t.Errorf("filtered row detail = %q, want the Acme provider", rows[0].detail)
	}
}

func TestCustomProviderPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := size120x32(t, New(t.TempDir()))
	m.upsertCustomProvider(customProvider{ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1", APIKey: "sk-1", Models: []string{"acme-1"}})
	// A fresh model (a restart) loads the provider from the file.
	m2 := size120x32(t, New(t.TempDir()))
	if p := m2.findCustomProvider("acme"); p == nil || p.APIKey != "sk-1" || len(p.Models) != 1 {
		t.Fatalf("reloaded provider = %+v, want Acme with its key and models", p)
	}
	m2 = openModelsDialog(t, m2)
	view := stripANSI(render120x32(t, m2))
	if !strings.Contains(view, "Acme") || !strings.Contains(view, "acme-1") {
		t.Errorf("restarted models dialog missing the Acme provider:\n%s", view)
	}
}

func TestCustomProviderFormTabMovesFocus(t *testing.T) {
	m := tempConfigModel(t)
	m.openCustomProviderForm()
	m = press(t, m, tea.KeyTab)
	if m.customForm.focus != 1 {
		t.Errorf("focus = %d after Tab, want 1", m.customForm.focus)
	}
	m = press(t, m, tea.KeyShiftTab)
	if m.customForm.focus != 0 {
		t.Errorf("focus = %d after Shift+Tab, want 0", m.customForm.focus)
	}
	// Tab inside the form does NOT cycle the agent (the form is a
	// modal dialog; the agent toggle only applies at the prompt).
	if m.cur().mode != "build" {
		t.Errorf("mode = %q after Tab in the form, want build", m.cur().mode)
	}
	// And Tab at the prompt does nothing (ocd: only Shift+Tab
	// cycles the agent).
	m.closeDialog()
	m = press(t, m, tea.KeyTab)
	if m.cur().mode != "build" {
		t.Errorf("mode = %q after Tab at the prompt, want build", m.cur().mode)
	}
}
