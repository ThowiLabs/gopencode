package tui

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// testModuleProvider is the tui-side example module (the
// module-side stub lives in internal/module/module_test.go):
// two models with catalog windows, an env auth method, and a
// transport that records the key and session id it was built
// with, so clientForProvider can be checked without a network.
type testModuleProvider struct {
	lastKey       string
	lastSessionID string
}

func (p *testModuleProvider) ID() string      { return "stub" }
func (p *testModuleProvider) Name() string    { return "Stub" }
func (p *testModuleProvider) Version() string { return "0.1-test" }
func (p *testModuleProvider) Transport() string {
	return "stub-wire"
}
func (p *testModuleProvider) Models() []module.ModelInfo {
	return []module.ModelInfo{
		{ID: "stub/small", Name: "Stub Small", ContextWindow: 8192, MaxOutput: 1024, ToolCall: true},
		{ID: "stub/big", Name: "Stub Big", ContextWindow: 262144, MaxOutput: 65536, Free: true},
	}
}
func (p *testModuleProvider) AuthMethods() []module.AuthMethod {
	return []module.AuthMethod{{ID: "env", Label: "Environment variable STUB_API_KEY", EnvVar: "STUB_API_KEY"}}
}
func (p *testModuleProvider) NewTransport(apiKey string, opts module.TransportOpts) (module.ChatTransport, error) {
	p.lastKey = apiKey
	p.lastSessionID = opts.SessionID
	return testModuleTransport{apiKey: apiKey, sessionID: opts.SessionID}, nil
}

// testModuleTransport is a ChatTransport that records what it was
// built with and answers nothing: the loop never runs against it
// in these tests.
type testModuleTransport struct {
	apiKey    string
	sessionID string
}

func (testModuleTransport) ChatCompletionStream(ctx context.Context, req openai.ChatRequest, onDelta func(string)) (openai.Response, error) {
	return openai.Response{}, nil
}
func (testModuleTransport) ChatCompletionStreamWithToolCalls(ctx context.Context, req openai.ChatRequest, onDelta func(string), onToolCall func(openai.ToolCallEvent)) (openai.Response, error) {
	return openai.Response{}, nil
}
func (testModuleTransport) SetOnRetry(func(openai.RetryEvent)) {}

func testRegistryWithStub(t *testing.T) (*module.Registry, *testModuleProvider) {
	t.Helper()
	reg := module.NewRegistry()
	stub := &testModuleProvider{}
	if err := reg.Register(stub); err != nil {
		t.Fatalf("Register stub: %v", err)
	}
	return reg, stub
}

func TestEnsureModuleProviders(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("STUB_API_KEY", "test-key")
	reg, _ := testRegistryWithStub(t)
	m := Model{modules: reg}
	m.ensureModuleProviders()
	if len(m.providers) != 1 {
		t.Fatalf("providers = %d, want 1 module provider", len(m.providers))
	}
	p := m.providers[0]
	if p.ID != "stub" || p.Name != "Stub" || p.ModuleID != "stub" || p.Transport != "stub-wire" {
		t.Fatalf("provider = %+v, want stub/Stub with ModuleID stub", p)
	}
	if p.APIKey != "test-key" {
		t.Fatalf("APIKey = %q, want the env key", p.APIKey)
	}
	if len(p.Models) != 2 || p.Models[0] != "stub/small" || p.Models[1] != "stub/big" {
		t.Fatalf("Models = %v, want [stub/small stub/big]", p.Models)
	}
	if got := p.ContextWindowFor("stub/small"); got != 8192 {
		t.Fatalf("ContextWindowFor(stub/small) = %d, want 8192", got)
	}
	if got := p.ContextWindowFor("stub/big"); got != 262144 {
		t.Fatalf("ContextWindowFor(stub/big) = %d, want 262144", got)
	}
	// A second ensure does not duplicate the provider.
	m.ensureModuleProviders()
	if len(m.providers) != 1 {
		t.Fatalf("providers after second ensure = %d, want 1", len(m.providers))
	}
}

func TestClientForProviderModule(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	reg, stub := testRegistryWithStub(t)
	m := Model{modules: reg}
	m.ensureModuleProviders()
	tr := m.clientForProvider(&m.providers[0], "sess-1")
	mt, ok := tr.(testModuleTransport)
	if !ok {
		t.Fatalf("clientForProvider = %T, want testModuleTransport", tr)
	}
	if mt.sessionID != "sess-1" || mt.apiKey != "" {
		t.Fatalf("transport = %+v, want session sess-1 and empty key", mt)
	}
	if stub.lastSessionID != "sess-1" {
		t.Fatalf("module saw session %q, want sess-1", stub.lastSessionID)
	}
}

func TestSetModuleDisabled(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	reg, _ := testRegistryWithStub(t)
	m := Model{
		modules:  reg,
		sessions: []Session{{id: "s1", model: "stub/stub/small", mode: "build"}},
	}
	m.prefs.Selected = &modelKey{Provider: "stub", Model: "stub/small"}
	m.ensureModuleProviders()
	if len(m.providers) != 1 {
		t.Fatalf("providers = %d before disable, want 1", len(m.providers))
	}
	m.setModuleDisabled("stub", true)
	if len(m.providers) != 0 {
		t.Fatalf("providers = %d after disable, want 0", len(m.providers))
	}
	if m.prefs.Selected != nil {
		t.Fatalf("selected = %+v after disable, want nil", m.prefs.Selected)
	}
	if m.sessions[0].model != "" {
		t.Fatalf("session model = %q after disable, want empty (no fallback provider)", m.sessions[0].model)
	}
	// The choice survives a reload from settings.json.
	if got := loadDisabledModules(); len(got) != 1 || got[0] != "stub" {
		t.Fatalf("loadDisabledModules() = %v, want [stub]", got)
	}
	// Re-enabling brings the provider back.
	m.setModuleDisabled("stub", false)
	if len(m.providers) != 1 {
		t.Fatalf("providers = %d after re-enable, want 1", len(m.providers))
	}
	if got := loadDisabledModules(); len(got) != 0 {
		t.Fatalf("loadDisabledModules() = %v after re-enable, want empty", got)
	}
}

func TestModulesDef(t *testing.T) {
	reg, _ := testRegistryWithStub(t)
	m := Model{modules: reg}
	rows := flattenList(m.modulesDef())
	if len(rows) != 1 {
		t.Fatalf("modulesDef rows = %d, want 1", len(rows))
	}
	row := rows[0].row
	if row.label != "Stub" {
		t.Fatalf("label = %q, want Stub", row.label)
	}
	for _, want := range []string{"v0.1-test", "compiled", "enabled"} {
		if !strings.Contains(row.detail, want) {
			t.Fatalf("detail = %q, want it to contain %q", row.detail, want)
		}
	}
	if row.action != "toggle-module:stub" {
		t.Fatalf("action = %q, want toggle-module:stub", row.action)
	}
	m.setModuleDisabled("stub", true)
	if got := flattenList(m.modulesDef())[0].row.detail; !strings.Contains(got, "disabled") {
		t.Fatalf("detail after disable = %q, want it to contain disabled", got)
	}
}

func TestModulesDefEmpty(t *testing.T) {
	m := Model{modules: module.NewRegistry()}
	if rows := flattenList(m.modulesDef()); len(rows) != 0 {
		t.Fatalf("modulesDef rows = %d with no modules, want 0", len(rows))
	}
}

func TestDisabledModulesPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if got := loadDisabledModules(); len(got) != 0 {
		t.Fatalf("loadDisabledModules() = %v with no file, want empty", got)
	}
	saveDisabledModules([]string{"commandcode", "stub"})
	if got := loadDisabledModules(); len(got) != 2 || got[0] != "commandcode" || got[1] != "stub" {
		t.Fatalf("loadDisabledModules() = %v, want [commandcode stub]", got)
	}
	// Other settings.json keys survive the save.
	doc := loadAdvancedSettingsDoc()
	doc["permissionsMode"] = "full access"
	saveAdvancedSettingsDoc(doc)
	saveDisabledModules(nil)
	if got := loadDisabledModules(); len(got) != 0 {
		t.Fatalf("loadDisabledModules() = %v after clearing, want empty", got)
	}
	if got := loadAdvancedSettingsDoc()["permissionsMode"]; got != "full access" {
		t.Fatalf("permissionsMode = %v after clearing modules, want it kept", got)
	}
	if _, ok := loadAdvancedSettingsDoc()["modules"]; ok {
		t.Fatal("settings.json still has a modules section after clearing, want it removed")
	}
}

func TestModuleProviderNotPersisted(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	providers := []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "https://acme.example/v1", APIKey: "k", Models: []string{"m1"}},
		{ID: "stub", Name: "Stub", ModuleID: "stub", Transport: "stub-wire", Models: []string{"stub/small"}},
	}
	saveCustomProviders(providers)
	loaded := loadCustomProviders()
	if len(loaded) != 1 || loaded[0].ID != "acme" {
		t.Fatalf("loadCustomProviders() = %v, want only the saved custom provider", loaded)
	}
}

func TestModuleProviderNotInAuthDef(t *testing.T) {
	reg, _ := testRegistryWithStub(t)
	m := Model{modules: reg}
	m.ensureModuleProviders()
	for _, s := range m.authDef() {
		for _, r := range s.rows {
			if strings.HasPrefix(r.action, "edit-provider:stub") {
				t.Fatalf("authDef has an edit row for the module provider: %+v", r)
			}
		}
	}
	// A real custom provider still gets its edit row.
	m.providers = append(m.providers, customProvider{ID: "acme", Name: "Acme"})
	found := false
	for _, s := range m.authDef() {
		for _, r := range s.rows {
			if r.action == "edit-provider:acme" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("authDef lost the edit row for a saved custom provider")
	}
}

func TestModulesSlashCommand(t *testing.T) {
	reg, _ := testRegistryWithStub(t)
	m := Model{modules: reg}
	known, _ := m.runSlashCommand("modules")
	if !known {
		t.Fatal("/modules not known")
	}
	if m.dialog.kind != dialogModules {
		t.Fatalf("dialog kind = %v after /modules, want dialogModules", m.dialog.kind)
	}
	rows := m.dialogRows()
	if len(rows) != 1 || rows[0].label != "Stub" {
		t.Fatalf("dialogRows() = %v, want the Stub row", rows)
	}
	// Enter toggles the module off: the provider disappears and
	// the dialog stays open showing the disabled state.
	m.dialog.sel = 0
	if cmd := m.runDialogAction(); cmd != nil {
		t.Fatalf("runDialogAction returned a command, want nil")
	}
	if len(m.providers) != 0 {
		t.Fatalf("providers = %d after toggling off in /modules, want 0", len(m.providers))
	}
	if m.dialog.kind != dialogModules {
		t.Fatalf("dialog kind = %v after toggle, want the dialog to stay open", m.dialog.kind)
	}
	// The on-disk settings file records the disable.
	if _, err := os.Stat(advancedSettingsFile()); err != nil {
		t.Fatalf("settings.json not written: %v", err)
	}
}
