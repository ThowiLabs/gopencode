package tui

// Tests for the per-provider extraBody overlay (provider.go):
// persistence round-trip, load-time validation (non-object and
// reserved keys fail the provider load), the provider form
// field, clientForProvider wiring, and the `providers add`
// --extra-body flag.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
	tea "github.com/charmbracelet/bubbletea"
)

func writeProvidersFile(t *testing.T, doc string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(providersFile()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(providersFile(), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExtraBodySaveLoadRoundTrip(t *testing.T) {
	isolateConfigDir(t)
	want := []customProvider{{
		ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:8765/v1",
		APIKey: "sk-1", Models: []string{"acme-1"},
		ExtraBody: map[string]json.RawMessage{
			"chat_template_kwargs": json.RawMessage(`{"enable_thinking":false}`),
			"top_k":                json.RawMessage(`40`),
		},
	}}
	saveCustomProviders(want)
	got, err := loadCustomProviders()
	if err != nil {
		t.Fatalf("loadCustomProviders returned error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("loaded %d providers, want 1", len(got))
	}
	if len(got[0].ExtraBody) != 2 {
		t.Fatalf("loaded ExtraBody = %v, want 2 keys", got[0].ExtraBody)
	}
	var ctk map[string]any
	if err := json.Unmarshal(got[0].ExtraBody["chat_template_kwargs"], &ctk); err != nil || ctk["enable_thinking"] != false {
		t.Errorf("loaded chat_template_kwargs = %v, want enable_thinking=false", ctk)
	}
	if string(got[0].ExtraBody["top_k"]) != "40" {
		t.Errorf("loaded top_k = %s, want 40", got[0].ExtraBody["top_k"])
	}
	// The file carries the overlay at the provider entry level.
	raw, _ := os.ReadFile(providersFile())
	if !strings.Contains(string(raw), `"extraBody"`) {
		t.Errorf("providers.json has no extraBody key:\n%s", raw)
	}
	// A provider without an overlay saves and loads cleanly,
	// with a nil ExtraBody and no error.
	saveCustomProviders([]customProvider{{ID: "plain", Name: "Plain", BaseURL: "http://127.0.0.1:9/v1", Models: []string{"p-1"}}})
	got, err = loadCustomProviders()
	if err != nil {
		t.Fatalf("loadCustomProviders returned error: %v", err)
	}
	if len(got) != 1 || got[0].ExtraBody != nil {
		t.Errorf("loaded = %+v, want one provider with nil ExtraBody", got)
	}
}

func TestExtraBodyLoadRejectsNonObject(t *testing.T) {
	isolateConfigDir(t)
	writeProvidersFile(t, `{"provider":{
		"acme":{"name":"Acme","options":{"baseURL":"http://127.0.0.1:8765/v1"},"models":["acme-1"],"extraBody":"oops"},
		"zeta":{"name":"Zeta","options":{"baseURL":"https://zeta.example/v1"},"models":["z-1"]}
	}}`)
	got, err := loadCustomProviders()
	if err == nil {
		t.Fatal("loadCustomProviders with a string extraBody: want an error")
	}
	if !strings.Contains(err.Error(), "acme") {
		t.Errorf("error = %q, want it to name the acme provider", err)
	}
	if len(got) != 1 || got[0].ID != "zeta" {
		t.Errorf("loaded = %v, want only the zeta provider (acme skipped)", got)
	}
}

func TestExtraBodyLoadRejectsArray(t *testing.T) {
	isolateConfigDir(t)
	writeProvidersFile(t, `{"provider":{
		"acme":{"name":"Acme","options":{"baseURL":"http://127.0.0.1:8765/v1"},"models":["acme-1"],"extraBody":[1,2]}
	}}`)
	got, err := loadCustomProviders()
	if err == nil {
		t.Fatal("loadCustomProviders with an array extraBody: want an error")
	}
	if len(got) != 0 {
		t.Errorf("loaded = %v, want no providers", got)
	}
}

func TestExtraBodyLoadRejectsReservedKey(t *testing.T) {
	isolateConfigDir(t)
	for _, key := range []string{"model", "messages", "max_tokens", "stream", "tools", "tool_choice", "temperature"} {
		writeProvidersFile(t, `{"provider":{
			"acme":{"name":"Acme","options":{"baseURL":"http://127.0.0.1:8765/v1"},"models":["acme-1"],"extraBody":{"`+key+`":"x"}}
		}}`)
		got, err := loadCustomProviders()
		if err == nil {
			t.Errorf("loadCustomProviders with extraBody key %q: want an error", key)
			continue
		}
		if !strings.Contains(err.Error(), "acme") || !strings.Contains(err.Error(), key) {
			t.Errorf("error = %q, want it to name the acme provider and the %q key", err, key)
		}
		if len(got) != 0 {
			t.Errorf("loaded = %v with reserved key %q, want no providers", got, key)
		}
	}
}

func TestValidateExtraBody(t *testing.T) {
	if got, err := validateExtraBody(nil); got != nil || err != nil {
		t.Errorf("validateExtraBody(nil) = %v, %v, want nil, nil", got, err)
	}
	if got, err := validateExtraBody([]byte("  ")); got != nil || err != nil {
		t.Errorf("validateExtraBody(blank) = %v, %v, want nil, nil", got, err)
	}
	if _, err := validateExtraBody([]byte(`{"top_k":40}`)); err != nil {
		t.Errorf("validateExtraBody(valid) = %v, want nil", err)
	}
	if _, err := validateExtraBody([]byte(`{broken`)); err == nil {
		t.Error("validateExtraBody(invalid JSON): want an error")
	}
	if _, err := validateExtraBody([]byte(`"text"`)); err == nil {
		t.Error("validateExtraBody(string): want an error")
	}
	if _, err := validateExtraBody([]byte(`{"seed":1}`)); err == nil {
		t.Error("validateExtraBody(reserved seed): want an error")
	}
}

func TestExtraBodyFormSubmit(t *testing.T) {
	srv, _ := fakeModelsServer(t, "llama-1")
	m := tempConfigModel(t)
	m.openCustomProviderForm()
	m.customForm.values = [5]string{"Llama", srv.URL + "/v1", "", "", `{"chat_template_kwargs":{"enable_thinking":false}}`}
	m.customForm.focus = customFormFields - 1
	m, msg := submitForm(t, m)
	updated, _ := m.Update(msg)
	m = updated.(Model)
	p := m.findCustomProvider("llama")
	if p == nil {
		t.Fatal("provider not saved after the form fetch")
	}
	var ctk map[string]any
	if err := json.Unmarshal(p.ExtraBody["chat_template_kwargs"], &ctk); err != nil || ctk["enable_thinking"] != false {
		t.Errorf("saved ExtraBody = %v, want chat_template_kwargs.enable_thinking=false", p.ExtraBody)
	}

	// Invalid JSON is rejected on the form, not saved.
	m2 := tempConfigModel(t)
	m2.openCustomProviderForm()
	m2.customForm.values = [5]string{"Llama", srv.URL + "/v1", "", "", "{broken"}
	m2.customForm.focus = customFormFields - 1
	updated, cmd := m2.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m2 = updated.(Model)
	if cmd != nil {
		t.Error("submit with invalid extraBody JSON returned a fetch command")
	}
	if !strings.Contains(m2.customForm.err, "extraBody") {
		t.Errorf("err = %q, want an extraBody error", m2.customForm.err)
	}

	// A reserved key is rejected on the form too.
	m3 := tempConfigModel(t)
	m3.openCustomProviderForm()
	m3.customForm.values = [5]string{"Llama", srv.URL + "/v1", "", "", `{"model":"other"}`}
	m3.customForm.focus = customFormFields - 1
	updated, cmd = m3.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m3 = updated.(Model)
	if cmd != nil {
		t.Error("submit with a reserved extraBody key returned a fetch command")
	}
	if !strings.Contains(m3.customForm.err, `"model"`) {
		t.Errorf("err = %q, want it to name the reserved key", m3.customForm.err)
	}
}

func TestExtraBodyFormEditPrefills(t *testing.T) {
	m := tempConfigModel(t)
	m.upsertCustomProvider(customProvider{
		ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:9/v1", Models: []string{"acme-1"},
		ExtraBody: map[string]json.RawMessage{
			"chat_template_kwargs": json.RawMessage(`{"enable_thinking":false}`),
		},
	})
	m = openEditForm(t, m, "Acme")
	if !strings.Contains(m.customForm.values[extraBodyField], "enable_thinking") {
		t.Errorf("edit form extra body = %q, want the saved overlay", m.customForm.values[extraBodyField])
	}
}

func TestClientForProviderAppliesExtraBody(t *testing.T) {
	extra := map[string]json.RawMessage{
		"chat_template_kwargs": json.RawMessage(`{"enable_thinking":false}`),
	}
	m := Model{providers: []customProvider{{
		ID: "acme", Name: "Acme", BaseURL: "http://127.0.0.1:9/v1", ExtraBody: extra,
	}}}
	tr := m.clientForProvider(&m.providers[0], "s1")
	client, ok := tr.(*openai.Client)
	if !ok {
		t.Fatalf("clientForProvider returned %T, want *openai.Client", tr)
	}
	if len(client.ExtraBody) != 1 {
		t.Fatalf("client ExtraBody = %v, want the provider overlay", client.ExtraBody)
	}
	if string(client.ExtraBody["chat_template_kwargs"]) != `{"enable_thinking":false}` {
		t.Errorf("client chat_template_kwargs = %s, want the overlay value", client.ExtraBody["chat_template_kwargs"])
	}
	// No overlay: the client carries none.
	m2 := Model{providers: []customProvider{{
		ID: "plain", Name: "Plain", BaseURL: "http://127.0.0.1:9/v1",
	}}}
	tr = m2.clientForProvider(&m2.providers[0], "s1")
	client, ok = tr.(*openai.Client)
	if !ok {
		t.Fatalf("clientForProvider returned %T, want *openai.Client", tr)
	}
	if len(client.ExtraBody) != 0 {
		t.Errorf("client ExtraBody = %v, want none", client.ExtraBody)
	}
}

func TestProvidersAddExtraBody(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	srv, _ := fakeModelsServer(t, "m1")
	var stdout, stderr bytes.Buffer
	code := RunProviders([]string{"add", "--name", "Acme", "--base-url", srv.URL,
		"--extra-body", `{"chat_template_kwargs":{"enable_thinking":false},"top_k":40}`}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("providers add --extra-body = %d, stderr = %q, want 0", code, stderr.String())
	}
	entry := providerEntry(t, cfgDir, "acme")
	eb, ok := entry["extraBody"].(map[string]any)
	if !ok {
		t.Fatalf("extraBody = %v, want an object", entry["extraBody"])
	}
	ctk, _ := eb["chat_template_kwargs"].(map[string]any)
	if ctk["enable_thinking"] != false {
		t.Errorf("chat_template_kwargs = %v, want enable_thinking=false", ctk)
	}
	if eb["top_k"] != float64(40) {
		t.Errorf("top_k = %v, want 40", eb["top_k"])
	}
}

func TestProvidersAddExtraBodyInvalid(t *testing.T) {
	isolateConfigDir(t)
	srv, _ := fakeModelsServer(t, "m1")
	var stdout, stderr bytes.Buffer
	for _, bad := range []string{`{broken`, `"text"`, `{"model":"x"}`} {
		stdout.Reset()
		stderr.Reset()
		code := RunProviders([]string{"add", "--name", "Acme", "--base-url", srv.URL, "--extra-body", bad}, &stdout, &stderr)
		if code != 2 {
			t.Errorf("providers add --extra-body %q = %d, want 2 (usage error)", bad, code)
		}
		if !strings.Contains(stderr.String(), "extra-body") {
			t.Errorf("stderr = %q, want the --extra-body error", stderr.String())
		}
	}
}

func TestProvidersAddForcePreservesExtraBody(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	srv, _ := fakeModelsServer(t, "m1")
	var stdout, stderr bytes.Buffer
	add := func(args ...string) int {
		stdout.Reset()
		stderr.Reset()
		return RunProviders(append([]string{"add"}, args...), &stdout, &stderr)
	}
	if code := add("--name", "Acme", "--base-url", srv.URL,
		"--extra-body", `{"chat_template_kwargs":{"enable_thinking":false}}`); code != 0 {
		t.Fatalf("first add = %d, stderr = %q, want 0", code, stderr.String())
	}
	// --force without --extra-body keeps the saved overlay.
	if code := add("--name", "Acme", "--base-url", srv.URL, "--force"); code != 0 {
		t.Fatalf("force add = %d, stderr = %q, want 0", code, stderr.String())
	}
	entry := providerEntry(t, cfgDir, "acme")
	eb, _ := entry["extraBody"].(map[string]any)
	ctk, _ := eb["chat_template_kwargs"].(map[string]any)
	if ctk["enable_thinking"] != false {
		t.Errorf("extraBody after --force = %v, want the saved overlay kept", eb)
	}
	// --force with --extra-body replaces it.
	if code := add("--name", "Acme", "--base-url", srv.URL, "--force",
		"--extra-body", `{"top_k":40}`); code != 0 {
		t.Fatalf("force add with --extra-body = %d, stderr = %q, want 0", code, stderr.String())
	}
	entry = providerEntry(t, cfgDir, "acme")
	eb, _ = entry["extraBody"].(map[string]any)
	if eb["top_k"] != float64(40) || eb["chat_template_kwargs"] != nil {
		t.Errorf("extraBody after --force with --extra-body = %v, want only top_k", eb)
	}
}

func TestProvidersAddRefusesBadExistingFile(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	writeProvidersFile(t, `{"provider":{
		"acme":{"name":"Acme","options":{"baseURL":"http://127.0.0.1:8765/v1"},"models":["acme-1"],"extraBody":"oops"}
	}}`)
	srv, _ := fakeModelsServer(t, "m1")
	var stdout, stderr bytes.Buffer
	code := RunProviders([]string{"add", "--name", "Other", "--base-url", srv.URL}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("providers add with a bad existing file = %d, stderr = %q, want 1", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "acme") {
		t.Errorf("stderr = %q, want it to name the acme provider", stderr.String())
	}
	// The file is untouched: the bad provider was not dropped.
	raw, _ := os.ReadFile(filepath.Join(cfgDir, "providers.json"))
	if !strings.Contains(string(raw), `"extraBody":"oops"`) {
		t.Errorf("providers.json was rewritten:\n%s", raw)
	}
}

func TestProvidersListWarnsOnBadExtraBody(t *testing.T) {
	isolateConfigDir(t)
	writeProvidersFile(t, `{"provider":{
		"acme":{"name":"Acme","options":{"baseURL":"http://127.0.0.1:8765/v1"},"models":["acme-1"],"extraBody":{"model":"x"}}
	}}`)
	var stdout, stderr bytes.Buffer
	code := RunProviders([]string{"list"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("providers list = %d, stderr = %q, want 0", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "acme") {
		t.Errorf("stderr = %q, want the load warning naming acme", stderr.String())
	}
	if strings.Contains(stdout.String(), "acme (Acme)") {
		t.Errorf("list stdout = %q, want the skipped provider absent", stdout.String())
	}
}
