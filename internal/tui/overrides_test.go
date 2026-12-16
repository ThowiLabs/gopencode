package tui

// Tests for the flag/env model override (overrides.go): the
// precedence flag > env > saved selection, base-URL matching,
// unknown model/provider/base-URL errors, and the guarantee
// that an override never persists. The config dir is pointed
// at a fresh temp HOME so no test touches the real ~/.gopencode.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedOverrideHome writes a temp HOME with two providers
// (acme with acme-1, acme-2 and "shared"; beta with beta-1 and
// "shared") and a saved selection, and returns the config dir.
func seedOverrideHome(t *testing.T, acmeURL, betaURL string) string {
	t.Helper()
	cfgDir := isolateConfigDir(t)
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	providers := fmt.Sprintf(`{"provider":{
		"acme":{"name":"Acme","options":{"baseURL":%q},"apiKey":"k1","models":["acme-1","acme-2","shared"]},
		"beta":{"name":"Beta","options":{"baseURL":%q},"apiKey":"k2","models":["beta-1","shared"]}
	}}`+"\n", acmeURL, betaURL)
	if err := os.WriteFile(filepath.Join(cfgDir, "providers.json"), []byte(providers), 0o644); err != nil {
		t.Fatal(err)
	}
	modelJSON := `{"selected": {"providerID": "beta", "modelID": "beta-1"}}` + "\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "model.json"), []byte(modelJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return cfgDir
}

func TestMergeModelOverride(t *testing.T) {
	// Each field takes the flag when set, else the env value.
	got := MergeModelOverride(
		ModelOverride{Model: "acme/acme-1"},
		ModelOverride{Model: "beta/beta-1", Provider: "beta", BaseURL: "http://beta/v1"},
	)
	if got.Model != "acme/acme-1" || got.Provider != "beta" || got.BaseURL != "http://beta/v1" {
		t.Errorf("MergeModelOverride = %+v, want flag model + env provider/base URL", got)
	}
	if got := MergeModelOverride(ModelOverride{}, ModelOverride{Model: "x"}); got.Model != "x" {
		t.Errorf("MergeModelOverride(empty flag) = %+v, want the env value", got)
	}
	if !(ModelOverride{}.Empty()) || !(MergeModelOverride(ModelOverride{}, ModelOverride{}).Empty()) {
		t.Error("empty override does not report Empty")
	}
}

func TestResolveModelOverridePrecedence(t *testing.T) {
	seedOverrideHome(t, "http://127.0.0.1:9931/v1", "http://127.0.0.1:9932/v1")
	m := New(t.TempDir())
	// The saved selection is beta/beta-1 (see seedOverrideHome).
	if got := m.resolveStartupModel(); got != "beta/beta-1" {
		t.Fatalf("resolveStartupModel = %q, want the saved beta/beta-1", got)
	}
	// No override: "" (the caller falls back to the saved one).
	if id, err := m.resolveModelOverride(ModelOverride{}); id != "" || err != nil {
		t.Errorf("resolveModelOverride(empty) = %q, %v, want empty + nil", id, err)
	}
	// Env only: the env model wins over the saved selection.
	if id, err := m.resolveModelOverride(ModelOverride{Model: "acme-1"}); id != "acme/acme-1" || err != nil {
		t.Errorf("resolveModelOverride(env acme-1) = %q, %v, want acme/acme-1", id, err)
	}
	// Flag beats env: the merged override carries the flag model.
	merged := MergeModelOverride(ModelOverride{Model: "beta-1"}, ModelOverride{Model: "acme-1"})
	if id, err := m.resolveModelOverride(merged); id != "beta/beta-1" || err != nil {
		t.Errorf("resolveModelOverride(flag beta-1 over env acme-1) = %q, %v, want beta/beta-1", id, err)
	}
	// A bare model id resolves to the only provider carrying it.
	if id, err := m.resolveModelOverride(ModelOverride{Model: "acme-2"}); id != "acme/acme-2" || err != nil {
		t.Errorf("resolveModelOverride(bare acme-2) = %q, %v, want acme/acme-2", id, err)
	}
	// --provider alone takes its first model.
	if id, err := m.resolveModelOverride(ModelOverride{Provider: "acme"}); id != "acme/acme-1" || err != nil {
		t.Errorf("resolveModelOverride(provider acme) = %q, %v, want acme/acme-1", id, err)
	}
}

func TestResolveModelOverrideBaseURL(t *testing.T) {
	seedOverrideHome(t, "http://127.0.0.1:9931/v1", "http://127.0.0.1:9932/v1")
	m := New(t.TempDir())
	// A base URL names its provider (its first model).
	if id, err := m.resolveModelOverride(ModelOverride{BaseURL: "http://127.0.0.1:9932/v1"}); id != "beta/beta-1" || err != nil {
		t.Errorf("resolveModelOverride(baseURL beta) = %q, %v, want beta/beta-1", id, err)
	}
	// A trailing slash on the value still matches the stored URL.
	if id, err := m.resolveModelOverride(ModelOverride{BaseURL: "http://127.0.0.1:9931/v1/"}); id != "acme/acme-1" || err != nil {
		t.Errorf("resolveModelOverride(baseURL with trailing slash) = %q, %v, want acme/acme-1", id, err)
	}
	// A model that belongs to the base-URL provider resolves.
	if id, err := m.resolveModelOverride(ModelOverride{BaseURL: "http://127.0.0.1:9931/v1", Model: "acme-2"}); id != "acme/acme-2" || err != nil {
		t.Errorf("resolveModelOverride(baseURL + model) = %q, %v, want acme/acme-2", id, err)
	}
	// A model of another provider conflicts with the base URL.
	if _, err := m.resolveModelOverride(ModelOverride{BaseURL: "http://127.0.0.1:9931/v1", Model: "beta/beta-1"}); err == nil || !strings.Contains(err.Error(), "belongs to provider") {
		t.Errorf("resolveModelOverride(baseURL acme + beta model) = %v, want a belongs-to-provider error", err)
	}
	// A base URL and a provider id that disagree conflict.
	if _, err := m.resolveModelOverride(ModelOverride{BaseURL: "http://127.0.0.1:9931/v1", Provider: "beta"}); err == nil || !strings.Contains(err.Error(), "not provider") {
		t.Errorf("resolveModelOverride(baseURL acme + provider beta) = %v, want a conflict error", err)
	}
	// An unknown base URL fails instead of creating a provider:
	// the error names it, and the list shows the configured ones.
	if _, err := m.resolveModelOverride(ModelOverride{BaseURL: "http://unknown.invalid/v1"}); err == nil || !strings.Contains(err.Error(), `unknown base URL "http://unknown.invalid/v1"`) {
		t.Errorf("resolveModelOverride(unknown base URL) = %v, want an unknown-base-URL error", err)
	}
	if list := m.ProvidersList(); !strings.Contains(list, "http://127.0.0.1:9931/v1") || !strings.Contains(list, "acme/acme-1") {
		t.Errorf("ProvidersList = %q, want the base URLs and models listed", list)
	}
}

func TestResolveModelOverrideUnknown(t *testing.T) {
	seedOverrideHome(t, "http://127.0.0.1:9931/v1", "http://127.0.0.1:9932/v1")
	m := New(t.TempDir())
	for _, o := range []ModelOverride{
		{Model: "nope/nope"},
		{Model: "nope"},
		{Provider: "nope"},
		{Model: "acme/nope"},
	} {
		if _, err := m.resolveModelOverride(o); err == nil {
			t.Errorf("resolveModelOverride(%+v) = no error, want an unknown-model/provider error", o)
		}
	}
	// A bare model id carried by two providers is ambiguous.
	if _, err := m.resolveModelOverride(ModelOverride{Model: "shared"}); err == nil || !strings.Contains(err.Error(), "matches several providers") || !strings.Contains(err.Error(), "acme/shared") || !strings.Contains(err.Error(), "beta/shared") {
		t.Errorf("resolveModelOverride(ambiguous shared) = %v, want the ambiguity error listing both", err)
	}
	// Pinned to one provider, the same bare id is unambiguous.
	if id, err := m.resolveModelOverride(ModelOverride{Provider: "beta", Model: "shared"}); id != "beta/shared" || err != nil {
		t.Errorf("resolveModelOverride(provider beta + shared) = %q, %v, want beta/shared", id, err)
	}
}

func TestApplyStartupModelOverrideNotPersisted(t *testing.T) {
	cfgDir := seedOverrideHome(t, "http://127.0.0.1:9931/v1", "http://127.0.0.1:9932/v1")
	beforeModel, err := os.ReadFile(filepath.Join(cfgDir, "model.json"))
	if err != nil {
		t.Fatal(err)
	}
	beforeProviders, err := os.ReadFile(filepath.Join(cfgDir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir())
	if m.sessions[m.active].model != "beta/beta-1" {
		t.Fatalf("startup model = %q, want the saved beta/beta-1", m.sessions[m.active].model)
	}
	if err := m.ApplyStartupModelOverride(ModelOverride{Model: "acme/acme-1"}); err != nil {
		t.Fatalf("ApplyStartupModelOverride = %v", err)
	}
	// The active session uses the override — the footer shows it
	// ("Build · acme-1") — but nothing persisted.
	if m.sessions[m.active].model != "acme/acme-1" {
		t.Errorf("active session model = %q, want acme/acme-1", m.sessions[m.active].model)
	}
	if got := m.modelNameFor(&m.sessions[m.active]); got != "acme-1" {
		t.Errorf("modelNameFor(active) = %q, want acme-1 (the footer shows the override)", got)
	}
	if m.prefs.Selected == nil || m.prefs.Selected.Provider != "beta" || m.prefs.Selected.Model != "beta-1" {
		t.Errorf("prefs.Selected = %+v, want the saved beta/beta-1", m.prefs.Selected)
	}
	afterModel, _ := os.ReadFile(filepath.Join(cfgDir, "model.json"))
	afterProviders, _ := os.ReadFile(filepath.Join(cfgDir, "providers.json"))
	if !bytes.Equal(beforeModel, afterModel) {
		t.Errorf("model.json changed:\nbefore %s\nafter %s", beforeModel, afterModel)
	}
	if !bytes.Equal(beforeProviders, afterProviders) {
		t.Errorf("providers.json changed:\nbefore %s\nafter %s", beforeProviders, afterProviders)
	}
	// An empty override is a no-op.
	m2 := New(t.TempDir())
	if err := m2.ApplyStartupModelOverride(ModelOverride{}); err != nil {
		t.Fatalf("ApplyStartupModelOverride(empty) = %v", err)
	}
	if m2.sessions[m2.active].model != "beta/beta-1" {
		t.Errorf("empty override changed the model to %q", m2.sessions[m2.active].model)
	}
	// An unknown override fails and leaves the model alone.
	m3 := New(t.TempDir())
	if err := m3.ApplyStartupModelOverride(ModelOverride{Model: "nope/nope"}); err == nil {
		t.Error("ApplyStartupModelOverride(unknown) = no error, want one")
	}
	if m3.sessions[m3.active].model != "beta/beta-1" {
		t.Errorf("failed override changed the model to %q", m3.sessions[m3.active].model)
	}
}

func TestOverrideFromEnv(t *testing.T) {
	t.Setenv("GOPCODE_MODEL", " acme/acme-1 ")
	t.Setenv("GOPCODE_PROVIDER", "acme")
	t.Setenv("GOPCODE_BASE_URL", "http://127.0.0.1:9931/v1")
	got := OverrideFromEnv()
	if got.Model != "acme/acme-1" || got.Provider != "acme" || got.BaseURL != "http://127.0.0.1:9931/v1" {
		t.Errorf("OverrideFromEnv = %+v, want the trimmed env values", got)
	}
	t.Setenv("GOPCODE_MODEL", "")
	t.Setenv("GOPCODE_PROVIDER", "")
	t.Setenv("GOPCODE_BASE_URL", "")
	if got := OverrideFromEnv(); !got.Empty() {
		t.Errorf("OverrideFromEnv(unset) = %+v, want empty", got)
	}
}

// --- env vars through `gopencode run` --------------------------------------

// seedEnvRunHome writes a temp HOME with two providers (acme on
// srvURL, beta on betaURL) and full-access permissions, and
// returns the work directory. The beta URL is a parameter: the
// model tests point it at the same fake server, the base-URL
// tests at an unreachable URL that is never called.
func seedEnvRunHome(t *testing.T, srvURL, betaURL string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfgDir := filepath.Join(home, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	providers := fmt.Sprintf(`{"provider":{
		"acme":{"name":"Acme","options":{"baseURL":%q},"apiKey":"test-key","models":["acme-1"]},
		"beta":{"name":"Beta","options":{"baseURL":%q},"apiKey":"test-key","models":["beta-1"]}
	}}`+"\n", srvURL+"/v1", betaURL)
	if err := os.WriteFile(filepath.Join(cfgDir, "providers.json"), []byte(providers), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte("{\"permissionsMode\":\"full access\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	workdir := filepath.Join(home, "work")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	return workdir
}

func TestRunHeadlessEnvModel(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	workdir := seedEnvRunHome(t, srv.URL, srv.URL+"/v1")
	t.Setenv("GOPCODE_MODEL", "beta-1")
	var stdout, stderr bytes.Buffer
	if code := RunHeadless([]string{"--dir", workdir, "hi"}, &stdout, &stderr); code != 0 {
		t.Fatalf("RunHeadless env model = %d, stderr = %q, want 0", code, stderr.String())
	}
	if got := srv.requests(); len(got) == 0 || got[0].Model != "beta-1" {
		t.Errorf("server saw model %v, want beta-1 (the env override)", srv.requests())
	}
	// A flag beats the env var.
	stdout.Reset()
	stderr.Reset()
	t.Setenv("GOPCODE_MODEL", "acme-1")
	if code := RunHeadless([]string{"--dir", workdir, "--model", "beta-1", "hi"}, &stdout, &stderr); code != 0 {
		t.Fatalf("RunHeadless flag over env = %d, stderr = %q, want 0", code, stderr.String())
	}
	if got := srv.requests(); len(got) == 0 || got[len(got)-1].Model != "beta-1" {
		t.Errorf("server saw model %v, want beta-1 (the flag wins over the env)", srv.requests())
	}
}

func TestRunHeadlessEnvBaseURL(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	workdir := seedEnvRunHome(t, srv.URL, "http://127.0.0.1:9/v1")
	t.Setenv("GOPCODE_BASE_URL", srv.URL+"/v1")
	var stdout, stderr bytes.Buffer
	if code := RunHeadless([]string{"--dir", workdir, "hi"}, &stdout, &stderr); code != 0 {
		t.Fatalf("RunHeadless env base URL = %d, stderr = %q, want 0", code, stderr.String())
	}
	if got := srv.requests(); len(got) == 0 || got[0].Model != "acme-1" {
		t.Errorf("server saw model %v, want acme-1 (the base-URL provider's first model)", srv.requests())
	}
	// The --base-url flag works too.
	stdout.Reset()
	stderr.Reset()
	if code := RunHeadless([]string{"--dir", workdir, "--base-url", srv.URL + "/v1", "hi"}, &stdout, &stderr); code != 0 {
		t.Fatalf("RunHeadless --base-url = %d, stderr = %q, want 0", code, stderr.String())
	}
	if got := srv.requests(); len(got) == 0 || got[len(got)-1].Model != "acme-1" {
		t.Errorf("server saw model %v, want acme-1 (the --base-url provider)", srv.requests())
	}
}

func TestRunHeadlessEnvUnknownBaseURL(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	workdir := seedEnvRunHome(t, srv.URL, "http://127.0.0.1:9/v1")
	t.Setenv("GOPCODE_BASE_URL", "http://unknown.invalid/v1")
	var stdout, stderr bytes.Buffer
	if code := RunHeadless([]string{"--dir", workdir, "hi"}, &stdout, &stderr); code != 2 {
		t.Errorf("RunHeadless unknown env base URL = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), `unknown base URL "http://unknown.invalid/v1"`) {
		t.Errorf("stderr = %q, want the unknown-base-URL error", stderr.String())
	}
	if !strings.Contains(stderr.String(), "Available providers and models") {
		t.Errorf("stderr = %q, want the provider list", stderr.String())
	}
	if len(srv.requests()) != 0 {
		t.Errorf("server saw %d requests, want 0 (fail before the turn)", len(srv.requests()))
	}
}
