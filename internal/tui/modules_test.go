package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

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
func (testModuleTransport) SetOnReasoning(func(string))         {}
func (testModuleTransport) SetOnToolCallUpdate(func(openai.ToolCallUpdateEvent)) {}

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
	isolateConfigDir(t)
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
	isolateConfigDir(t)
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
	isolateConfigDir(t)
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
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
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
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	providers := []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "https://acme.example/v1", APIKey: "k", Models: []string{"m1"}},
		{ID: "stub", Name: "Stub", ModuleID: "stub", Transport: "stub-wire", Models: []string{"stub/small"}},
	}
	saveCustomProviders(providers)
	loaded, _ := loadCustomProviders()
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

func TestModuleKeyPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if got := loadModuleKey("commandcode"); got != "" {
		t.Fatalf("loadModuleKey = %q with no file, want empty", got)
	}
	saveModuleKey("commandcode", "user_test-key")
	if got := loadModuleKey("commandcode"); got != "user_test-key" {
		t.Fatalf("loadModuleKey = %q, want user_test-key", got)
	}
	// Another module's key survives the save.
	saveModuleKey("other", "user_other-key")
	if got := loadModuleKey("commandcode"); got != "user_test-key" {
		t.Fatalf("loadModuleKey = %q after saving another key", got)
	}
	// Clearing removes the entry.
	saveModuleKey("commandcode", "")
	if got := loadModuleKey("commandcode"); got != "" {
		t.Fatalf("loadModuleKey = %q after clearing, want empty", got)
	}
	if got := loadModuleKey("other"); got != "user_other-key" {
		t.Fatalf("loadModuleKey(other) = %q, want it kept", got)
	}
	// The keys file is 0600: a credential, not a setting.
	info, err := os.Stat(moduleKeysFile())
	if err != nil {
		t.Fatalf("modulekeys.json not written: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("modulekeys.json perms = %o, want 0600", info.Mode().Perm())
	}
}

func TestPastedKeyWinsOverEnv(t *testing.T) {
	isolateConfigDir(t)
	t.Setenv("STUB_API_KEY", "env-key")
	saveModuleKey("stub", "pasted-key")
	reg, _ := testRegistryWithStub(t)
	m := Model{modules: reg}
	m.ensureModuleProviders()
	if got := m.providers[0].APIKey; got != "pasted-key" {
		t.Fatalf("APIKey = %q, want the pasted key over the env key", got)
	}
	// Clearing the pasted key falls back to the env var.
	saveModuleKey("stub", "")
	m.providers[0].APIKey = ""
	m.ensureModuleProviders()
	if got := m.providers[0].APIKey; got != "env-key" {
		t.Fatalf("APIKey = %q after clearing, want the env key", got)
	}
}

func TestAuthDefModulesSection(t *testing.T) {
	isolateConfigDir(t)
	reg, _ := testRegistryWithStub(t)
	m := Model{modules: reg}
	m.ensureModuleProviders()
	found := false
	for _, s := range m.authDef() {
		if s.header != "Modules" {
			continue
		}
		for _, r := range s.rows {
			if r.action == "module-auth:stub" {
				found = true
				if r.detail != "paste API key" {
					t.Fatalf("detail = %q with no key, want paste API key", r.detail)
				}
			}
		}
	}
	if !found {
		t.Fatal("authDef has no Modules row for the stub provider")
	}
	// With a key set the row says so (never the key itself).
	m.providers[0].APIKey = "user_x"
	for _, s := range m.authDef() {
		for _, r := range s.rows {
			if r.action == "module-auth:stub" && r.detail != "key set" {
				t.Fatalf("detail = %q with a key, want key set", r.detail)
			}
		}
	}
	// A disabled module has no auth row.
	m.setModuleDisabled("stub", true)
	for _, s := range m.authDef() {
		for _, r := range s.rows {
			if r.action == "module-auth:stub" {
				t.Fatal("authDef lists a disabled module")
			}
		}
	}
}

func TestModuleAuthSubmit(t *testing.T) {
	isolateConfigDir(t)
	reg, _ := testRegistryWithStub(t)
	m := Model{
		modules:  reg,
		sessions: []Session{{id: "s1", model: "stub/stub/small", mode: "build"}},
	}
	m.ensureModuleProviders()
	m.openModuleAuthDialog("stub")
	if m.dialog.kind != dialogModuleAuth {
		t.Fatalf("dialog kind = %v, want dialogModuleAuth", m.dialog.kind)
	}
	// The prompt opens empty even when a key is already set.
	if m.moduleAuthValue != "" {
		t.Fatalf("prompt value = %q, want empty (the saved key is never shown)", m.moduleAuthValue)
	}
	m.moduleAuthValue = "user_pasted-key"
	m.moduleAuthCursor = len([]rune(m.moduleAuthValue))
	m.moduleAuthSubmit()
	if got := loadModuleKey("stub"); got != "user_pasted-key" {
		t.Fatalf("saved key = %q, want user_pasted-key", got)
	}
	if got := m.providers[0].APIKey; got != "user_pasted-key" {
		t.Fatalf("provider APIKey = %q, want the pasted key", got)
	}
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog kind = %v after submit, want it closed", m.dialog.kind)
	}
	// The confirmation names the module, never the key.
	found := false
	for _, msg := range m.sessions[0].messages {
		if msg.Role == "system" && strings.Contains(msg.Body, "Stub API key saved") {
			found = true
		}
		if strings.Contains(msg.Body, "user_pasted-key") {
			t.Fatalf("transcript leaks the key: %q", msg.Body)
		}
	}
	if !found {
		t.Fatal("no key-saved confirmation in the transcript")
	}
	// Submitting empty clears the key.
	m.openModuleAuthDialog("stub")
	m.moduleAuthSubmit()
	if got := loadModuleKey("stub"); got != "" {
		t.Fatalf("saved key = %q after empty submit, want it cleared", got)
	}
}

func TestCommandCodeRegisteredByDefault(t *testing.T) {
	// New() registers the compiled-in CommandCode module and
	// its catalog, but a fresh install with no key selects no
	// model; Beam is the default only once a key is configured.
	isolateConfigDir(t)
	t.Setenv("COMMANDCODE_API_KEY", "")
	m := New(t.TempDir())
	p := m.findCustomProvider("commandcode")
	if p == nil {
		t.Fatal("no commandcode provider after New()")
	}
	if len(p.Models) != 70 || p.Models[0] != "reflection/beam-contributor:free" {
		t.Fatalf("commandcode models = %d, first = %q", len(p.Models), p.Models[0])
	}
	if got := p.ContextWindowFor("reflection/beam-contributor:free"); got != 1048576 {
		t.Fatalf("Beam context = %d, want 1048576", got)
	}
	if m.cur().model != "" {
		t.Fatalf("clean-install startup model = %q, want none", m.cur().model)
	}
	t.Setenv("COMMANDCODE_API_KEY", "user_test-key")
	configured := New(t.TempDir())
	if got := configured.cur().model; got != "commandcode/reflection/beam-contributor:free" {
		t.Fatalf("configured startup model = %q, want the Beam default", got)
	}
	// /modules lists it with its wire version.
	m.openDialog(dialogModules)
	found := false
	for _, row := range m.dialogRows() {
		if row.label == "Command Code" && strings.Contains(row.detail, "v1.98.1") {
			found = true
			// Enter opens the usage view (it reports one);
			// ctrl+t toggles instead.
			if row.action != "module-usage:commandcode" {
				t.Fatalf("/modules Command Code action = %q, want module-usage:commandcode", row.action)
			}
		}
	}
	if !found {
		t.Fatalf("/modules rows = %v, want the Command Code row with v1.98.1", m.dialogRows())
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

// --- module catalog background refresh (refresh.go, phase 4) --------

// fakeModelsBody builds a /provider/v1/models body with the same
// ids and context windows as the provider entry: a refresh
// against it is a semantic no-op, so the shared module catalog
// is not polluted for the other tests in this package (the
// actual filtering is covered in-package in refresh_test.go).
func fakeModelsBody(p *customProvider) string {
	out := `{"object":"list","data":[`
	for i, id := range p.Models {
		if i > 0 {
			out += ","
		}
		out += `{"id":"` + id + `","context_length":` + itoa(p.ModelCtx[id]) + `}`
	}
	return out + `]}`
}

func TestModuleCatalogRefreshApplies(t *testing.T) {
	isolateConfigDir(t)
	t.Setenv("COMMANDCODE_API_KEY", "user_test-key")
	m := New("/tmp/gopencode-work")
	p := m.findCustomProvider("commandcode")
	if p == nil {
		t.Fatal("no commandcode provider")
	}
	if len(p.Models) != 70 {
		t.Fatalf("commandcode models = %d, want 70", len(p.Models))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/provider/v1/models" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer user_test-key" {
			t.Errorf("Authorization = %q, want Bearer user_test-key", got)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fakeModelsBody(p))
	}))
	defer srv.Close()
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	cmd := m.refreshModuleCatalogCmdIfStale(*p)
	if cmd == nil {
		t.Fatal("no refresh cmd for a stale module provider")
	}
	msg, ok := cmd().(moduleCatalogRefreshMsg)
	if !ok {
		t.Fatalf("refresh cmd returned %T, want moduleCatalogRefreshMsg", cmd())
	}
	if msg.err != nil {
		t.Fatalf("refresh: %v", msg.err)
	}
	m2, _ := m.Update(msg)
	m = m2.(Model)
	p = m.findCustomProvider("commandcode")
	if p == nil {
		t.Fatal("commandcode provider gone after refresh")
	}
	if p.refreshErr != "" {
		t.Errorf("refreshErr = %q, want empty", p.refreshErr)
	}
	if p.LastRefresh.IsZero() {
		t.Error("LastRefresh is zero after a successful refresh")
	}
	if len(p.Models) != 70 {
		t.Errorf("models after refresh = %d, want 70", len(p.Models))
	}
	// Fresh now: no second refresh until the TTL passes.
	if cmd := m.refreshModuleCatalogCmdIfStale(*p); cmd != nil {
		t.Error("refresh cmd for a fresh module provider, want nil")
	}
	// The /models entry point kicks the refresh off too.
	m3 := New("/tmp/gopencode-work")
	if cmd := m3.openModelsDialog(); cmd == nil {
		t.Error("openModelsDialog returned no refresh for a stale module provider")
	}
}

func TestModuleCatalogRefreshFailureKeepsList(t *testing.T) {
	isolateConfigDir(t)
	t.Setenv("COMMANDCODE_API_KEY", "user_test-key")
	m := New("/tmp/gopencode-work")
	p := m.findCustomProvider("commandcode")
	if p == nil {
		t.Fatal("no commandcode provider")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, "boom")
	}))
	defer srv.Close()
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	cmd := m.refreshModuleCatalogCmdIfStale(*p)
	if cmd == nil {
		t.Fatal("no refresh cmd for a stale module provider")
	}
	msg, ok := cmd().(moduleCatalogRefreshMsg)
	if !ok {
		t.Fatalf("refresh cmd returned %T, want moduleCatalogRefreshMsg", cmd())
	}
	if msg.err == nil {
		t.Fatal("refresh with a 500 = no error, want one")
	}
	m2, _ := m.Update(msg)
	m = m2.(Model)
	p = m.findCustomProvider("commandcode")
	if p.refreshErr == "" {
		t.Error("refreshErr empty after a failed refresh, want it set")
	}
	if !p.LastRefresh.IsZero() {
		t.Error("LastRefresh set after a failed refresh, want zero")
	}
	if len(p.Models) != 70 {
		t.Errorf("models after failed refresh = %d, want the embedded 70", len(p.Models))
	}
	if note := m.modelsRefreshNote(); !strings.Contains(note, "Command Code") {
		t.Errorf("modelsRefreshNote = %q, want it to name Command Code", note)
	}
}

func TestModuleCatalogRefreshSkipped(t *testing.T) {
	// A module without a catalog refresher (the stub) never
	// refreshes here, and neither does a plain custom provider.
	reg, _ := testRegistryWithStub(t)
	m := Model{modules: reg}
	m.ensureModuleProviders()
	p := m.findCustomProvider("stub")
	if p == nil {
		t.Fatal("no stub provider")
	}
	if cmd := m.refreshModuleCatalogCmdIfStale(*p); cmd != nil {
		t.Error("refresh cmd for a module without a refresher, want nil")
	}
	plain := customProvider{ID: "plain", Name: "Plain", BaseURL: "http://127.0.0.1:9", APIKey: "k"}
	if cmd := m.refreshModuleCatalogCmdIfStale(plain); cmd != nil {
		t.Error("refresh cmd for a non-module provider, want nil")
	}
}

// --- /modules usage view (billing.go, phase 4) ----------------------

// fakeBillingServer serves the usage overlay with the researched
// shapes (see billing_test.go): whoami with org, credits with
// balances and limited windows, an active Go subscription, and a
// summary for the period. creditsStatus overrides the credits
// answer (a failure loses the whole view).
func fakeBillingServer(t *testing.T, creditsStatus int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/alpha/whoami":
			fmt.Fprint(w, `{"org":{"id":"org_1","login":"acme"},"user":{"userName":"ada"}}`)
		case "/alpha/billing/credits":
			if creditsStatus != 0 {
				w.WriteHeader(creditsStatus)
				fmt.Fprint(w, "boom")
				return
			}
			fmt.Fprint(w, `{"credits":{"planId":"individual-go","monthlyCredits":4,"purchasedCredits":1,"freeCredits":0.5},
				"windowLimits":{"limited":true,
				"fiveHour":{"used":1.2,"cap":5,"resetAt":1796000000000},
				"weekly":{"used":3,"cap":20,"resetAt":1796600000000}}}`)
		case "/alpha/billing/subscriptions":
			fmt.Fprint(w, `{"data":{"planId":"individual-go","status":"active",
				"currentPeriodStart":"2026-12-01T00:00:00Z","currentPeriodEnd":"2027-01-01T00:00:00Z"}}`)
		case "/alpha/usage/summary":
			fmt.Fprint(w, `{"totalCost":6.5,"totalCount":42}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestModuleUsageLines(t *testing.T) {
	u := &module.Usage{
		Account: "acme", PlanID: "individual-go", PlanName: "Go", PlanGrant: 10,
		Status:           "active",
		MonthlyRemaining: 4, PurchasedRemaining: 1, FreeRemaining: 0.5,
		WindowsLimited: true, FiveHourUsed: 1.2, FiveHourCap: 5, WeeklyUsed: 3, WeeklyCap: 20,
		Spent: 6.5, SpentKnown: true, Requests: 42, PoolUsedPct: 54.17, PoolKnown: true,
	}
	lines := strings.Join(moduleUsageLines(u), "\n")
	for _, want := range []string{
		"Account: acme", "Plan: Go", "Status: active",
		"Monthly credits: $4.00 remaining of $10 (estimated)",
		"Purchased credits: $1.00 remaining",
		"Free credits: $0.50 remaining",
		"5-hour window: $1.20 used of $5.00",
		"Weekly window: $3.00 used of $20.00",
		"Spent this period: $6.50 over 42 requests",
		"Off-plan pool: 54% used",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("usage lines missing %q:\n%s", want, lines)
		}
	}
	// No grant to size the plan: the monthly row draws no
	// denominator and no estimate label.
	u2 := &module.Usage{PlanID: "individual-future", MonthlyRemaining: 4}
	lines2 := strings.Join(moduleUsageLines(u2), "\n")
	if !strings.Contains(lines2, "Plan: individual-future") || !strings.Contains(lines2, "Monthly credits: $4.00 remaining") {
		t.Errorf("usage lines for an unsized plan:\n%s", lines2)
	}
	if strings.Contains(lines2, "estimated") {
		t.Errorf("usage lines label an unsized plan estimated:\n%s", lines2)
	}
	// No windows, no summary: those rows are not drawn.
	if strings.Contains(lines2, "window") || strings.Contains(lines2, "Spent") || strings.Contains(lines2, "pool") {
		t.Errorf("usage lines draw rows for unreported data:\n%s", lines2)
	}
}

func TestModuleUsageView(t *testing.T) {
	isolateConfigDir(t)
	t.Setenv("COMMANDCODE_API_KEY", "user_test-key")
	srv := fakeBillingServer(t, 0)
	defer srv.Close()
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	m := New("/tmp/gopencode-work")
	cmd := m.runAction("module-usage:commandcode")
	if cmd == nil {
		t.Fatal("module-usage returned no fetch command")
	}
	if m.dialog.kind != dialogModuleUsage {
		t.Fatalf("dialog = %v, want dialogModuleUsage", m.dialog.kind)
	}
	if m.moduleUsage == nil || !m.moduleUsage.loading {
		t.Fatal("usage dialog is not in the loading state")
	}
	msg, ok := cmd().(moduleUsageMsg)
	if !ok {
		t.Fatalf("fetch cmd returned %T, want moduleUsageMsg", cmd())
	}
	if msg.err != nil {
		t.Fatalf("fetch: %v", msg.err)
	}
	m2, _ := m.Update(msg)
	m = m2.(Model)
	if m.moduleUsage.loading || m.moduleUsage.err != "" {
		t.Fatalf("usage view loading=%v err=%q, want loaded", m.moduleUsage.loading, m.moduleUsage.err)
	}
	lines := strings.Join(m.moduleUsage.lines, "\n")
	for _, want := range []string{
		"Account: acme", "Plan: Go",
		"Monthly credits: $4.00 remaining of $10 (estimated)",
		"5-hour window: $1.20 used of $5.00",
		"Spent this period: $6.50 over 42 requests",
		"Off-plan pool: 54% used",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("usage view missing %q:\n%s", want, lines)
		}
	}
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "Command Code usage") {
		t.Errorf("rendered usage dialog missing the title:\n%s", view)
	}
}

func TestModuleUsageFetchFailure(t *testing.T) {
	isolateConfigDir(t)
	t.Setenv("COMMANDCODE_API_KEY", "user_test-key")
	srv := fakeBillingServer(t, http.StatusInternalServerError)
	defer srv.Close()
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	m := New("/tmp/gopencode-work")
	cmd := m.runAction("module-usage:commandcode")
	if cmd == nil {
		t.Fatal("module-usage returned no fetch command")
	}
	msg, ok := cmd().(moduleUsageMsg)
	if !ok {
		t.Fatalf("fetch cmd returned %T, want moduleUsageMsg", cmd())
	}
	if msg.err == nil {
		t.Fatal("fetch with credits failing = no error, want one")
	}
	m2, _ := m.Update(msg)
	m = m2.(Model)
	if m.moduleUsage.err == "" {
		t.Error("usage dialog shows no error after a failed fetch")
	}
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "Could not read usage") {
		t.Errorf("rendered usage dialog missing the error:\n%s", view)
	}
}

func TestModuleToggleKey(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	m.openDialog(dialogModules)
	if m.isModuleDisabled("commandcode") {
		t.Fatal("commandcode starts disabled")
	}
	// Enter opens the usage view, it does not toggle.
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModuleUsage {
		t.Fatalf("Enter in /modules opened %v, want the usage dialog", m.dialog.kind)
	}
	m.openDialog(dialogModules)
	m = press(t, m, tea.KeyCtrlT)
	if !m.isModuleDisabled("commandcode") {
		t.Error("ctrl+t in /modules did not disable the module")
	}
	if p := m.findCustomProvider("commandcode"); p != nil {
		t.Error("disabled module still has a provider entry")
	}
	m = press(t, m, tea.KeyCtrlT)
	if m.isModuleDisabled("commandcode") {
		t.Error("second ctrl+t in /modules did not re-enable the module")
	}
	if p := m.findCustomProvider("commandcode"); p == nil {
		t.Error("re-enabled module has no provider entry")
	}
}
