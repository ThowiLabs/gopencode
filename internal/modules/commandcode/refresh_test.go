package commandcode

import (
	"context"
	"strconv"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// resetCatalog restores the embedded catalog after a refresh
// test: the refreshed catalog is package state, and a filtered
// list must not leak into the next test.
func resetCatalog(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		refreshedMu.Lock()
		refreshedCatalog = nil
		refreshedMu.Unlock()
	})
}

func modelsJSON(ids ...string) string {
	return `{"object":"list","data":[` + joinModels(ids) + `]}`
}

// joinModels builds the data entries for the given ids with the
// embedded values (tests that override a limit use a literal
// body instead).
func joinModels(ids []string) string {
	out := ""
	for i, id := range ids {
		if i > 0 {
			out += ","
		}
		m, _ := lookupModel(id)
		out += `{"id":"` + id + `","context_length":` + strconv.Itoa(m.Context) + `,"max_tokens":` + strconv.Itoa(m.Output) + `}`
	}
	return out
}

// TestFetchModels: the /provider/v1/models read returns the
// server list with limits and tiers, sends the key and a
// User-Agent, and treats an empty list as an error (the caller
// keeps the embedded catalog).
func TestFetchModels(t *testing.T) {
	f, srv := newFakeAlpha(t, "")
	f.modelsBody = `{"object":"list","data":[
		{"id":"deepseek/deepseek-v4-pro","context_length":1000000,"max_tokens":131072,"reasoningEfforts":["low","medium"]},
		{"id":"moonshotai/Kimi-K3","context":500000,"max_output":32000},
		{"id":"unknown/unknown-model","context_length":1000,"max_tokens":100}
	]}`
	client := newAlphaClient("user_test-key", module.TransportOpts{})
	client.baseURL = srv.URL
	models, err := client.FetchModels(context.Background())
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("FetchModels returned %d models, want 3", len(models))
	}
	if models[0].Context != 1000000 || models[0].Output != 131072 {
		t.Errorf("deepseek limits = %d/%d, want 1000000/131072", models[0].Context, models[0].Output)
	}
	if !models[0].HasEfforts || len(models[0].Efforts) != 2 || models[0].Efforts[1] != "medium" {
		t.Errorf("deepseek efforts = %v (has=%v), want [low medium]", models[0].Efforts, models[0].HasEfforts)
	}
	// The snake_case limit spellings are accepted too.
	if models[1].Context != 500000 || models[1].Output != 32000 {
		t.Errorf("kimi limits = %d/%d, want 500000/32000", models[1].Context, models[1].Output)
	}
	if models[1].HasEfforts {
		t.Errorf("kimi HasEfforts = true with no tiers field, want false")
	}
	if f.lastModelsAuth != "Bearer user_test-key" {
		t.Errorf("Authorization = %q, want Bearer user_test-key", f.lastModelsAuth)
	}
	if f.lastModelsUA == "" {
		t.Error("User-Agent empty, want one set (Cloudflare rejects key-only requests)")
	}
	// An empty list is an error, not an empty catalog.
	f.modelsBody = `{"data":[]}`
	if _, err := client.FetchModels(context.Background()); err == nil {
		t.Error("FetchModels with an empty list = no error, want one")
	}
}

// TestFetchModelsHTTPError: a 401 on the models read is an auth
// error (classified, not a network blip).
func TestFetchModelsHTTPError(t *testing.T) {
	f, srv := newFakeAlpha(t, "")
	f.modelsStatus = 401
	f.modelsBody = `{"error":{"message":"bad key","type":"auth_error"}}`
	client := newAlphaClient("user_bad-key", module.TransportOpts{})
	client.baseURL = srv.URL
	_, err := client.FetchModels(context.Background())
	if err == nil {
		t.Fatal("FetchModels with 401 = no error, want one")
	}
	perr, ok := err.(*openai.ProviderError)
	if !ok {
		t.Fatalf("FetchModels error = %T, want *openai.ProviderError", err)
	}
	if perr.Class != openai.ClassAuth {
		t.Errorf("FetchModels error class = %v, want ClassAuth", perr.Class)
	}
}

// TestRefreshCatalogFilters: the refresh keeps only the embedded
// models the server lists, applies the server's limits and
// tiers, keeps Beam even when the server does not list it,
// and ignores unknown server ids.
func TestRefreshCatalogFilters(t *testing.T) {
	resetCatalog(t)
	RefreshCatalog([]serverModel{
		{ID: "deepseek/deepseek-v4-pro", Context: 999, Output: 111, Efforts: []string{"low", "medium"}, HasEfforts: true},
		{ID: "unknown/unknown-model", Context: 1000, Output: 100},
	})
	models := catalogModels()
	if len(models) != 2 {
		t.Fatalf("catalog after refresh = %d models, want 2 (Beam + deepseek)", len(models))
	}
	if models[0].ID != DefaultModelID {
		t.Errorf("catalog[0] = %q, want Beam first (kept)", models[0].ID)
	}
	deepseek := models[1]
	if deepseek.ID != "deepseek/deepseek-v4-pro" || deepseek.Context != 999 || deepseek.Output != 111 {
		t.Errorf("deepseek after refresh = %+v, want context 999 output 111", deepseek)
	}
	if !deepseek.declaresEffort("low") || deepseek.declaresEffort("high") {
		t.Errorf("deepseek declares low=%v high=%v after refresh, want true/false", deepseek.declaresEffort("low"), deepseek.declaresEffort("high"))
	}
	// toModelInfo carries the server tiers too.
	info := toModelInfo(deepseek)
	if len(info.ReasoningEfforts) != 2 || info.ReasoningEfforts[1] != "medium" {
		t.Errorf("ModelInfo.ReasoningEfforts = %v, want [low medium]", info.ReasoningEfforts)
	}
}

// TestRefreshCatalogKeepsV41Flash: a refresh against a server
// list that includes the new DeepSeek V4.1 Flash keeps it (with
// the server's limits), and a list without it drops it — the
// refresh filter, not the embedded catalog, decides what shows.
func TestRefreshCatalogKeepsV41Flash(t *testing.T) {
	resetCatalog(t)
	RefreshCatalog([]serverModel{
		{ID: "deepseek/deepseek-v4.1-flash", Context: 1000000, Output: 131072},
		{ID: "deepseek/deepseek-v4-flash", Context: 1000000, Output: 131072},
	})
	m, ok := lookupModel("deepseek/deepseek-v4.1-flash")
	if !ok {
		t.Fatal("V4.1 Flash dropped by the refresh, want it kept")
	}
	if m.Context != 1000000 || m.Output != 131072 {
		t.Errorf("V4.1 Flash after refresh = ctx %d out %d, want 1000000 131072", m.Context, m.Output)
	}
	if hasImage := func() bool {
		for _, in := range m.Input {
			if in == "image" {
				return true
			}
		}
		return false
	}(); !hasImage {
		t.Errorf("V4.1 Flash input = %v after refresh, want vision kept", m.Input)
	}
	resetCatalog(t)
	RefreshCatalog([]serverModel{
		{ID: "deepseek/deepseek-v4-flash", Context: 1000000, Output: 131072},
	})
	if _, ok := lookupModel("deepseek/deepseek-v4.1-flash"); ok {
		t.Error("V4.1 Flash kept after a refresh that does not list it, want it dropped")
	}
}

// TestRefreshCatalogNeverEmpties: an empty server list is a
// no-op, and a list with no embedded model in it still leaves
// Beam standing.
func TestRefreshCatalogNeverEmpties(t *testing.T) {
	resetCatalog(t)
	before := len(catalogModels())
	RefreshCatalog(nil)
	if got := len(catalogModels()); got != before {
		t.Errorf("catalog = %d models after empty refresh, want %d", got, before)
	}
	RefreshCatalog([]serverModel{{ID: "unknown/unknown-model"}})
	models := catalogModels()
	if len(models) != 1 || models[0].ID != DefaultModelID {
		t.Errorf("catalog = %v after unknown-only refresh, want only Beam", models)
	}
}

// TestProviderRefreshCatalog: the Provider's RefreshCatalog
// fetches from the server (through the COMMANDCODE_BASE_URL test
// hook) and applies the list; a failed fetch leaves the embedded
// catalog untouched.
func TestProviderRefreshCatalog(t *testing.T) {
	resetCatalog(t)
	f, srv := newFakeAlpha(t, "")
	f.modelsBody = modelsJSON("deepseek/deepseek-v4-pro", "moonshotai/Kimi-K3")
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	var p Provider
	if err := p.RefreshCatalog(context.Background(), "user_test-key"); err != nil {
		t.Fatalf("RefreshCatalog: %v", err)
	}
	if got := len(catalogModels()); got != 3 {
		t.Errorf("catalog after refresh = %d models, want 3 (Beam + 2)", got)
	}
	// A failed fetch keeps the embedded catalog: reset first,
	// then fail.
	resetCatalog(t)
	f.modelsStatus = 500
	f.modelsBody = "boom"
	if err := p.RefreshCatalog(context.Background(), "user_test-key"); err == nil {
		t.Error("RefreshCatalog with 500 = no error, want one")
	}
	if got := len(catalogModels()); got != len(Provider{}.Models()) {
		t.Errorf("catalog = %d models after failed refresh, want the embedded %d", got, len(Provider{}.Models()))
	}
}
