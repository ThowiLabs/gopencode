package tui

// Tests for the `gopencode providers` subcommands (providers_cli.go):
// add validates, probes the endpoint and saves providers.json
// 0600; list prints what is configured. The config dir is
// pointed at a fresh temp HOME so no test touches the real
// ~/.gopencode.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readProvidersJSON reads providers.json from the temp config
// dir into a generic document.
func readProvidersJSON(t *testing.T, cfgDir string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(cfgDir, "providers.json"))
	if err != nil {
		t.Fatalf("providers.json not written: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("providers.json is not valid JSON: %v", err)
	}
	return doc
}

func providerEntry(t *testing.T, cfgDir, id string) map[string]any {
	t.Helper()
	doc := readProvidersJSON(t, cfgDir)
	provs, _ := doc["provider"].(map[string]any)
	entry, _ := provs[id].(map[string]any)
	if entry == nil {
		t.Fatalf("providers.json has no %q entry: %s", id, doc)
	}
	return entry
}

func TestProvidersAddAndList(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	srv, _ := fakeModelsServer(t, "m1", "m2")
	var stdout, stderr bytes.Buffer
	code := RunProviders([]string{"add", "--name", "Acme", "--base-url", srv.URL, "--api-key", "k"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("providers add = %d, stderr = %q, want 0", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Added provider acme (Acme)") || !strings.Contains(stdout.String(), "acme/m1") || !strings.Contains(stdout.String(), "acme/m2") {
		t.Errorf("stdout = %q, want the added provider and its models", stdout.String())
	}
	entry := providerEntry(t, cfgDir, "acme")
	if entry["apiKey"] != "k" {
		t.Errorf("apiKey = %v, want k", entry["apiKey"])
	}
	models, _ := entry["models"].([]any)
	if len(models) != 2 || models[0] != "m1" || models[1] != "m2" {
		t.Errorf("models = %v, want [m1 m2]", models)
	}
	// providers.json holds API keys: it is written 0600.
	st, err := os.Stat(filepath.Join(cfgDir, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("providers.json mode = %o, want 0600", st.Mode().Perm())
	}
	// list shows the new provider (and the module provider).
	stdout.Reset()
	stderr.Reset()
	if code := RunProviders([]string{"list"}, &stdout, &stderr); code != 0 {
		t.Fatalf("providers list = %d, stderr = %q, want 0", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "acme (Acme) — "+srv.URL) || !strings.Contains(stdout.String(), "acme/m1") {
		t.Errorf("list stdout = %q, want the acme provider and its models", stdout.String())
	}
	if !strings.Contains(stdout.String(), "commandcode (Command Code) — module") {
		t.Errorf("list stdout = %q, want the module provider marked as a module", stdout.String())
	}
}

func TestProvidersAddDuplicate(t *testing.T) {
	isolateConfigDir(t)
	srv, _ := fakeModelsServer(t, "m1")
	var stdout, stderr bytes.Buffer
	add := func(args ...string) int {
		stdout.Reset()
		stderr.Reset()
		return RunProviders(append([]string{"add"}, args...), &stdout, &stderr)
	}
	if code := add("--name", "Acme", "--base-url", srv.URL); code != 0 {
		t.Fatalf("first add = %d, stderr = %q, want 0", code, stderr.String())
	}
	// Same name again: an error, unless --force replaces it.
	if code := add("--name", "Acme", "--base-url", srv.URL); code != 2 {
		t.Errorf("duplicate add = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "already exists") {
		t.Errorf("stderr = %q, want the duplicate error", stderr.String())
	}
	// Same base URL under another name: also a duplicate.
	if code := add("--name", "Other", "--base-url", srv.URL); code != 2 {
		t.Errorf("duplicate base URL add = %d, want 2", code)
	}
	// --force replaces the entry (same id, new key).
	if code := add("--name", "Acme", "--base-url", srv.URL, "--api-key", "new-key", "--force"); code != 0 {
		t.Errorf("forced add = %d, stderr = %q, want 0", code, stderr.String())
	}
}

func TestProvidersAddValidation(t *testing.T) {
	isolateConfigDir(t)
	srv, _ := fakeModelsServer(t, "m1")
	var stdout, stderr bytes.Buffer
	for _, args := range [][]string{
		{"add", "--base-url", srv.URL},                     // no name
		{"add", "--name", "Acme"},                          // no base URL
		{"add", "--name", "Acme", "--base-url", "ftp://x"}, // not http(s)
		{"add", "--name", "Acme", "--base-url", srv.URL, "--ctx-window", "abc"},
		{"add", "--name", "Acme", "--base-url", srv.URL, "--ctx-window", "0"},
		{"add", "--name", "Acme", "--base-url", srv.URL, "--ctx-window", "-5"},
		{"add", "--name", "Acme", "--base-url", srv.URL, "extra"},
		{"add", "--name", "CommandCode", "--base-url", srv.URL}, // module id
		{"bogus"},
		{},
		{"list", "extra"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := RunProviders(args, &stdout, &stderr); code != 2 {
			t.Errorf("RunProviders(%q) = %d, want 2", args, code)
		}
	}
	// --help exits 0 with the usage.
	stdout.Reset()
	stderr.Reset()
	if code := RunProviders([]string{"add", "--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "gopencode providers add") {
		t.Errorf("providers add --help = %d, stdout = %q, want 0 + usage", code, stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunProviders([]string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "gopencode providers") {
		t.Errorf("providers --help = %d, stdout = %q, want 0 + usage", code, stdout.String())
	}
}

func TestProvidersAddUnreachable(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	// A closed port: the probe fails, nothing is saved.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	var stdout, stderr bytes.Buffer
	if code := RunProviders([]string{"add", "--name", "Acme", "--base-url", url}, &stdout, &stderr); code != 1 {
		t.Errorf("providers add unreachable = %d, stderr = %q, want 1", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "providers.json")); err == nil {
		t.Error("providers.json was written for an unreachable endpoint, want nothing saved")
	}
}

func TestProvidersAddCtxWindow(t *testing.T) {
	cfgDir := isolateConfigDir(t)
	srv, _ := fakeModelsServer(t, "m1")
	var stdout, stderr bytes.Buffer
	if code := RunProviders([]string{"add", "--name", "Acme", "--base-url", srv.URL, "--ctx-window", "8192"}, &stdout, &stderr); code != 0 {
		t.Fatalf("providers add --ctx-window = %d, stderr = %q, want 0", code, stderr.String())
	}
	if got := providerEntry(t, cfgDir, "acme")["contextWindow"]; got != float64(8192) {
		t.Errorf("contextWindow = %v, want 8192", got)
	}
}

func TestProvidersListEmpty(t *testing.T) {
	isolateConfigDir(t)
	// Disable the only module provider and save no custom
	// provider: list reports that nothing is configured.
	home := os.Getenv("HOME")
	if err := os.MkdirAll(filepath.Join(home, ".gopencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gopencode", "settings.json"), []byte("{\"modules\":{\"disabled\":[\"commandcode\"]}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := RunProviders([]string{"list"}, &stdout, &stderr); code != 0 {
		t.Fatalf("providers list = %d, stderr = %q, want 0", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "No providers are configured.") {
		t.Errorf("list stdout = %q, want the empty message", stdout.String())
	}
}
