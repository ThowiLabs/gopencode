package tui

// Tests for routing mode (plan-routing-mode): the named-key data
// model and migration, the JSON import/export, the routing
// transport's failover rules, and the /keys direct args. Test
// keys are clearly fake ("sk-test-..."), never real credentials.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// stubTransport is a ChatTransport that fails or succeeds on
// demand, keyed by the key it was built with.
type stubTransport struct {
	key string
	err error
}

func (s *stubTransport) ChatCompletionStream(ctx context.Context, req openai.ChatRequest, onDelta func(string)) (openai.Response, error) {
	if s.err != nil {
		return openai.Response{}, s.err
	}
	if onDelta != nil {
		onDelta("ok")
	}
	return openai.Response{Text: "ok"}, nil
}

func (s *stubTransport) ChatCompletionStreamWithToolCalls(ctx context.Context, req openai.ChatRequest, onDelta func(string), onToolCall func(openai.ToolCallEvent)) (openai.Response, error) {
	return s.ChatCompletionStream(ctx, req, onDelta)
}

func (s *stubTransport) SetOnRetry(func(openai.RetryEvent))                   {}
func (s *stubTransport) SetOnReasoning(func(string))                          {}
func (s *stubTransport) SetOnToolCallUpdate(func(openai.ToolCallUpdateEvent)) {}

func quotaErr() error {
	return &openai.ProviderError{Class: openai.ClassQuota, Status: 402, Message: "provider returned 402: insufficient_quota"}
}

func authErr() error {
	return &openai.ProviderError{Class: openai.ClassAuth, Status: 401, Message: "provider returned 401: incorrect api key provided"}
}

func rateLimitErr() error {
	return &openai.ProviderError{Class: openai.ClassRateLimit, Status: 429, Message: "provider returned 429: rate_limit"}
}

func planErr() error {
	return &openai.ProviderError{Class: openai.ClassAuth, Status: 403, Message: "provider returned 403: model_not_in_plan"}
}

func newTestRouter(keys []NamedKey) *keyRouter {
	return &keyRouter{providerID: "test", keys: keys, active: keys[0].Name, worked: map[string]bool{}}
}

func routingWith(stubs map[string]error) *routingTransport {
	r := newTestRouter([]NamedKey{{Name: "Ana", Key: "sk-test-ana"}, {Name: "Luis", Key: "sk-test-luis"}})
	return &routingTransport{
		router: r,
		build: func(key string) (module.ChatTransport, error) {
			return &stubTransport{key: key, err: stubs[key]}, nil
		},
	}
}

func TestParseMultiKey(t *testing.T) {
	got := parseMultiKey("Ana: sk-test-aaa, Luis: sk-test-bbb\nMarta: sk-test-ccc")
	if len(got) != 3 || got[0].Name != "Ana" || got[1].Key != "sk-test-bbb" || got[2].Name != "Marta" {
		t.Fatalf("parseMultiKey = %+v", got)
	}
	got = parseMultiKey("sk-test-aaa sk-test-bbb")
	if len(got) != 2 || got[0].Name != "key-1" {
		t.Fatalf("bare keys = %+v", got)
	}
}

func TestProviderKeysMigration(t *testing.T) {
	m := tempConfigModel(t)
	path := providersFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	doc := `{"provider": {"acme": {"name": "Acme", "options": {"baseURL": "https://api.example.test/v1"}, "apiKey": "sk-test-old", "models": ["acme/m1"]}}}`
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	providers := loadCustomProviders()
	if len(providers) != 1 {
		t.Fatalf("providers = %d, want 1", len(providers))
	}
	keys := providers[0].Keys()
	if len(keys) != 1 || keys[0].Name != "default" || keys[0].Key != "sk-test-old" {
		t.Fatalf("migrated keys = %+v", keys)
	}
	// Add a second key and save: apiKeys appears, apiKey stays
	// the first key.
	providers[0].upsertKey(NamedKey{Name: "Luis", Key: "sk-test-luis"})
	saveCustomProviders(providers)
	raw, _ := os.ReadFile(path)
	var saved struct {
		Provider map[string]struct {
			APIKey  string     `json:"apiKey"`
			APIKeys []NamedKey `json:"apiKeys"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	entry := saved.Provider["acme"]
	if entry.APIKey != "sk-test-old" || len(entry.APIKeys) != 2 || entry.APIKeys[1].Name != "Luis" {
		t.Fatalf("saved = %+v", entry)
	}
	_ = m
}

func TestModuleKeysMigration(t *testing.T) {
	m := tempConfigModel(t)
	path := moduleKeysFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"commandcode": "user_test-old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	list := loadModuleKeysList()["commandcode"]
	if len(list) != 1 || list[0].Name != "default" || list[0].Key != "user_test-old" {
		t.Fatalf("migrated = %+v", list)
	}
	saveModuleKeysList("commandcode", []NamedKey{{Name: "Ana", Key: "user_test-ana"}, {Name: "Luis", Key: "user_test-luis"}})
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("modulekeys perms = %o, want 0600", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	var saved map[string][]NamedKey
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved["commandcode"]) != 2 {
		t.Fatalf("saved = %s", raw)
	}
	_ = m
}

func TestRoutingFailoverQuota(t *testing.T) {
	isolateConfigDir(t)
	tr := routingWith(map[string]error{"sk-test-ana": quotaErr(), "sk-test-luis": nil})
	switched := ""
	tr.onSwitch = func(from, to, reason string) { switched = from + "->" + to + ":" + reason }
	resp, err := tr.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatalf("stream = %v", err)
	}
	if resp.Text != "ok" {
		t.Fatalf("resp = %+v", resp)
	}
	if switched != "Ana->Luis:out of credits" {
		t.Fatalf("switch = %q", switched)
	}
	if tr.router.active != "Luis" {
		t.Fatalf("active = %q, want Luis", tr.router.active)
	}
	if tr.router.cooldownLeft("Ana") <= 0 {
		t.Fatal("Ana should be parked")
	}
}

func TestRoutingAllKeysFail(t *testing.T) {
	isolateConfigDir(t)
	tr := routingWith(map[string]error{"sk-test-ana": quotaErr(), "sk-test-luis": authErr()})
	// Luis fails auth without having worked: no rotation, the
	// error is Luis's auth error, not the all-failed message.
	_, err := tr.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want the auth error", err)
	}
	// Both quota: the all-failed message names both keys.
	tr2 := routingWith(map[string]error{"sk-test-ana": quotaErr(), "sk-test-luis": quotaErr()})
	_, err = tr2.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "All 2 keys failed: Ana (out of credits), Luis (out of credits)") {
		t.Fatalf("err = %v", err)
	}
}

func TestRoutingPlanCodeNeverFailovers(t *testing.T) {
	isolateConfigDir(t)
	seen := map[string]int{}
	r := newTestRouter([]NamedKey{{Name: "Ana", Key: "sk-test-ana"}, {Name: "Luis", Key: "sk-test-luis"}})
	tr := &routingTransport{router: r, build: func(key string) (module.ChatTransport, error) {
		seen[key]++
		return &stubTransport{key: key, err: planErr()}, nil
	}}
	_, err := tr.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "model_not_in_plan") {
		t.Fatalf("err = %v", err)
	}
	if len(seen) != 1 {
		t.Fatalf("attempted keys = %v, want only Ana", seen)
	}
}

func TestRoutingAuthPausedRotates(t *testing.T) {
	isolateConfigDir(t)
	// A key that never worked: auth does not rotate.
	tr := routingWith(map[string]error{"sk-test-ana": authErr(), "sk-test-luis": nil})
	_, err := tr.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want the auth error", err)
	}
	if tr.router.active != "Ana" {
		t.Fatalf("active = %q, want Ana (no rotation)", tr.router.active)
	}
	// A key that worked before: auth is treated as "paused" and
	// rotates, and the key is disabled.
	tr2 := routingWith(map[string]error{"sk-test-ana": authErr(), "sk-test-luis": nil})
	tr2.router.worked["Ana"] = true
	_, err = tr2.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatalf("stream = %v", err)
	}
	if tr2.router.active != "Luis" {
		t.Fatalf("active = %q, want Luis", tr2.router.active)
	}
}

func TestRoutingRateLimitSwitches(t *testing.T) {
	isolateConfigDir(t)
	tr := routingWith(map[string]error{"sk-test-ana": rateLimitErr(), "sk-test-luis": nil})
	_, err := tr.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatalf("stream = %v", err)
	}
	if tr.router.active != "Luis" {
		t.Fatalf("active = %q, want Luis", tr.router.active)
	}
}

func TestRoutingCooldownPersists(t *testing.T) {
	isolateConfigDir(t)
	tr := routingWith(map[string]error{"sk-test-ana": quotaErr(), "sk-test-luis": nil})
	if _, err := tr.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "m"}, nil); err != nil {
		t.Fatal(err)
	}
	// A fresh router in the same config dir still parks Ana.
	r2 := &keyRouter{providerID: "test", keys: []NamedKey{{Name: "Ana", Key: "sk-test-ana"}, {Name: "Luis", Key: "sk-test-luis"}}, worked: map[string]bool{}}
	r2.cooldowns = map[string]time.Time{}
	for name, until := range loadRoutingCooldowns()["test"] {
		if time.Now().Before(until) {
			r2.cooldowns[name] = until
		}
	}
	healthy := r2.healthy()
	if len(healthy) != 1 || healthy[0].Name != "Luis" {
		t.Fatalf("healthy = %+v, want only Luis", healthy)
	}
}

func TestImportExportRoundTrip(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "https://api.example.test/v1", Models: []string{"acme/m1"}},
		{ID: "commandcode", Name: "Command Code", ModuleID: "commandcode", Models: []string{"deepseek/deepseek-v4-flash"}},
	}
	m.ensureModuleProviders()
	doc := `{"version":1,"exportedAt":"2026-12-04T00:00:00Z","source":"ubisoft","keys":[` +
		`{"platform":"acme","key":"sk-test-aaa","label":"Ana"},` +
		`{"platform":"acme","key":"sk-test-aaa","label":"Luis"},` +
		`{"platform":"commandcode","key":"user_test-bbb","label":"Marta"},` +
		`{"platform":"nope","key":"sk-test-xxx","label":"Ghost"}]}`
	res, err := m.importKeys(doc)
	if err != nil {
		t.Fatal(err)
	}
	if res.Imported != 3 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0], "nope") {
		t.Fatalf("import = %+v", res)
	}
	// The same value under two labels stays two entries.
	if got := m.findCustomProvider("acme").Keys(); len(got) != 2 {
		t.Fatalf("acme keys = %+v", got)
	}
	// Re-import updates instead of duplicating.
	res, err = m.importKeys(`{"version":1,"exportedAt":"2026-12-04T00:00:00Z","source":"x","keys":[{"platform":"acme","key":"sk-test-new","label":"Ana"}]}`)
	if err != nil || res.Updated != 1 || res.Imported != 0 {
		t.Fatalf("re-import = %+v, err = %v", res, err)
	}
	if got := m.findCustomProvider("acme").Keys()[0].Key; got != "sk-test-new" {
		t.Fatalf("Ana key = %q", got)
	}
	// Bad version imports nothing.
	if _, err := m.importKeys(`{"version":2,"keys":[]}`); err == nil {
		t.Fatal("version 2 should fail")
	}
	// Export then import into a fresh model: same keys.
	path, err := m.exportKeys()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("export perms = %o, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m2 := tempConfigModel(t)
	// The export file lives in m's config dir; the fresh model
	// has its own, so import the bytes as pasted JSON.
	m2.providers = []customProvider{
		{ID: "acme", Name: "Acme", BaseURL: "https://api.example.test/v1", Models: []string{"acme/m1"}},
		{ID: "commandcode", Name: "Command Code", ModuleID: "commandcode", Models: []string{"deepseek/deepseek-v4-flash"}},
	}
	m2.ensureModuleProviders()
	res, err = m2.importKeys(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if res.Imported != 3 {
		t.Fatalf("round-trip import = %+v", res)
	}
	if got := m2.findCustomProvider("acme").Keys(); len(got) != 2 || got[0].Key != "sk-test-new" {
		t.Fatalf("round-trip acme = %+v", got)
	}
	if got := loadModuleKeysList()["commandcode"]; len(got) != 1 || got[0].Name != "Marta" {
		t.Fatalf("round-trip modulekeys = %+v", got)
	}
}

func TestImportFromFilePath(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{{ID: "acme", Name: "Acme", BaseURL: "https://api.example.test/v1", Models: []string{"acme/m1"}}}
	f := filepath.Join(t.TempDir(), "keys.json")
	doc := `{"version":1,"exportedAt":"2026-12-04T00:00:00Z","source":"x","keys":[{"platform":"acme","key":"sk-test-file","label":"File"}]}`
	if err := os.WriteFile(f, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := m.importKeys(f)
	if err != nil {
		t.Fatal(err)
	}
	if res.Imported != 1 {
		t.Fatalf("import = %+v", res)
	}
	if got := m.findCustomProvider("acme").Keys(); len(got) != 1 || got[0].Name != "File" {
		t.Fatalf("keys = %+v", got)
	}
}

func TestClientForProviderFailoverOpenAI(t *testing.T) {
	m := tempConfigModel(t)
	// The fake endpoint: 402 insufficient_quota for key A, a
	// streamed SSE reply for key B.
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		seen = append(seen, auth)
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"acme/m1"}]}`)
			return
		}
		if auth == "sk-test-ana" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(402)
			fmt.Fprint(w, `{"error":{"code":"insufficient_quota","message":"insufficient_quota"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n")
	}))
	defer srv.Close()
	p := customProvider{
		ID: "acme", Name: "Acme", BaseURL: srv.URL + "/v1",
		APIKeys: []NamedKey{{Name: "Ana", Key: "sk-test-ana"}, {Name: "Luis", Key: "sk-test-luis"}},
		Models:  []string{"acme/m1"},
	}
	m.providers = []customProvider{p}
	// Routing mode on.
	for i := range m.settings {
		if m.settings[i].section == "Session" && m.settings[i].title == "Routing mode" {
			for j, v := range m.settings[i].values {
				if v == "on" {
					m.settings[i].idx = j
				}
			}
		}
	}
	client := m.clientForProvider(&m.providers[0], "s1")
	if _, ok := client.(*routingTransport); !ok {
		t.Fatalf("client = %T, want *routingTransport", client)
	}
	resp, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{Model: "acme/m1"}, nil)
	if err != nil {
		t.Fatalf("stream = %v (seen keys %v)", err, seen)
	}
	if resp.Text != "hello" {
		t.Fatalf("resp = %+v", resp)
	}
	if len(seen) != 2 || seen[0] != "sk-test-ana" || seen[1] != "sk-test-luis" {
		t.Fatalf("seen keys = %v", seen)
	}
}

func TestClientForProviderSingleKeyDirect(t *testing.T) {
	m := tempConfigModel(t)
	p := customProvider{ID: "acme", Name: "Acme", BaseURL: "https://api.example.test/v1", APIKey: "sk-test-only", Models: []string{"acme/m1"}}
	m.providers = []customProvider{p}
	client := m.clientForProvider(&m.providers[0], "s1")
	if _, ok := client.(*routingTransport); ok {
		t.Fatal("single key must not build the routing wrapper")
	}
	if _, ok := client.(*openai.Client); !ok {
		t.Fatalf("client = %T, want *openai.Client", client)
	}
}

func TestKeysDirectArgs(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{{ID: "acme", Name: "Acme", BaseURL: "https://api.example.test/v1", Models: []string{"acme/m1"}}}
	m.sessions[0].model = "acme/acme/m1"
	if _, _ = m.keysDirectArgs([]string{"add", "Ana:sk-test-aaa"}); len(m.providers[0].Keys()) != 1 {
		t.Fatalf("keys = %+v", m.providers[0].Keys())
	}
	if _, _ = m.keysDirectArgs([]string{"add", "Luis:sk-test-bbb"}); len(m.providers[0].Keys()) != 2 {
		t.Fatalf("keys = %+v", m.providers[0].Keys())
	}
	// The second key turns Routing mode on.
	if !m.routingEnabled() {
		t.Fatal("routing should be on after the second key")
	}
	if _, _ = m.keysDirectArgs([]string{"del", "Ana"}); len(m.providers[0].Keys()) != 1 {
		t.Fatalf("keys after del = %+v", m.providers[0].Keys())
	}
	// The provider form's API key field survives as key #1
	// through save/load.
	saveCustomProviders(m.providers)
	reloaded := loadCustomProviders()
	if len(reloaded) != 1 || len(reloaded[0].Keys()) != 1 || reloaded[0].Keys()[0].Name != "Luis" {
		t.Fatalf("reloaded = %+v", reloaded)
	}
}

func TestKeysDialogListsKeys(t *testing.T) {
	m := tempConfigModel(t)
	m.providers = []customProvider{{
		ID: "acme", Name: "Acme", BaseURL: "https://api.example.test/v1",
		APIKeys: []NamedKey{{Name: "Ana", Key: "sk-test-ana"}, {Name: "Luis", Key: "sk-test-luis"}},
		Models:  []string{"acme/m1"},
	}}
	m.openKeys("acme")
	if m.dialog.kind != dialogKeys {
		t.Fatalf("dialog = %v", m.dialog.kind)
	}
	rows := m.dialogRows()
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if !strings.Contains(rows[0].detail, "…") || !strings.Contains(rows[0].detail, "ana") {
		t.Fatalf("row 0 detail = %q, want masked key", rows[0].detail)
	}
	if !strings.Contains(rows[0].detail, "active") {
		t.Fatalf("row 0 detail = %q, want active mark", rows[0].detail)
	}
	// Enter on row 1 sets Luis active.
	m.dialog.sel = 1
	m.keysHandleKey(tea.KeyMsg{Type: tea.KeyEnter})
	if got := m.findCustomProvider("acme").ActiveKey().Name; got != "Luis" {
		t.Fatalf("active = %q, want Luis", got)
	}
}
