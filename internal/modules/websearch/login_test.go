package websearch

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func TestStoreSaveLoadDelete0600(t *testing.T) {
	dir := t.TempDir()
	store, err := loadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.keys["tavily"] = "tvly-secret-1234"
	store.relay = &relayConfig{BaseURL: "http://localhost:3001/v1", APIKey: "unified-9876"}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, searchFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	again, err := loadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.keys["tavily"] != "tvly-secret-1234" || again.relay == nil || again.relay.APIKey != "unified-9876" {
		t.Fatalf("reloaded = %+v relay=%+v", again.keys, again.relay)
	}
	delete(again.keys, "tavily")
	again.relay = nil
	if err := again.save(); err != nil {
		t.Fatal(err)
	}
	third, err := loadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(third.keys) != 0 || third.relay != nil {
		t.Fatalf("after delete = %+v relay=%+v", third.keys, third.relay)
	}
}

func TestStoreDamagedIsVisibleError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, searchFile), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadStore(dir); err == nil || !strings.Contains(err.Error(), "search.json is damaged") {
		t.Fatalf("err = %v", err)
	}
	m := New()
	if _, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q", ConfigDir: dir}); err == nil ||
		!strings.Contains(err.Error(), "damaged") {
		t.Fatalf("search err = %v", err)
	}
	if _, err := m.RunCommand(context.Background(), nil, module.StartOptions{ConfigDir: dir}, "login-search", nil); err == nil {
		t.Fatal("login-search should surface the damaged file")
	}
}

func TestSavedKeyWinsOverEnvironment(t *testing.T) {
	dir := t.TempDir()
	store, _ := loadStore(dir)
	store.keys["tavily"] = "saved-key"
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	var auth string
	m, srv := testModule(map[string]string{"TAVILY_API_KEY": "env-key"},
		func(w http.ResponseWriter, r *http.Request) {
			auth = r.Header.Get("Authorization")
			fmt.Fprint(w, `{"results":[{"title":"T","url":"https://example.com","content":"c"}]}`)
		})
	defer srv.Close()
	resp, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q", ConfigDir: dir})
	if err != nil || resp.Engine != "tavily" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	if auth != "Bearer saved-key" {
		t.Fatalf("auth = %q, want saved key", auth)
	}
}

func TestSavedRelaySearchedFirst(t *testing.T) {
	dir := t.TempDir()
	store, _ := loadStore(dir)
	store.relay = &relayConfig{BaseURL: "http://relay.example/v1", APIKey: "unified"}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	var paths []string
	m, srv := testModule(map[string]string{"TAVILY_API_KEY": "tv"},
		func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path+" "+r.Header.Get("Authorization"))
			fmt.Fprint(w, `{"results":[{"title":"R","url":"https://example.com","content":"c"}],"engine":"exa-search"}`)
		})
	defer srv.Close()
	resp, err := m.SearchWeb(context.Background(), module.SearchRequest{Query: "q", ConfigDir: dir})
	if err != nil || resp.Engine != "exa-search" || len(paths) != 1 || paths[0] != "/v1/search Bearer unified" {
		t.Fatalf("resp=%+v paths=%v err=%v", resp, paths, err)
	}
}

func TestLoginSearchFlow(t *testing.T) {
	dir := t.TempDir()
	m := New()
	m.getenv = func(k string) string {
		if k == "EXA_API_KEY" {
			return "env-exa"
		}
		return ""
	}
	opts := module.StartOptions{ConfigDir: dir}
	res, err := m.RunCommand(context.Background(), nil, opts, "login-search", nil)
	if err != nil || res.List == nil {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	rows := map[string]module.ListRow{}
	for _, r := range res.List.Rows {
		rows[r.ID] = r
	}
	if rows["relay"].Detail != "not configured" || rows["tavily"].Detail != "no key" ||
		rows["exa"].Detail != "key from environment" || rows["parallel"].Detail != "no key needed" {
		t.Fatalf("rows = %+v", rows)
	}
	// Enter on Tavily: masked prompt.
	res, err = m.ListAction(context.Background(), nil, opts, "edit-key", "tavily")
	if err != nil || res.Prompt == nil || !res.Prompt.Secret || res.Prompt.RowID != "key:tavily" {
		t.Fatalf("prompt = %+v err=%v", res.Prompt, err)
	}
	// Empty key: prompt stays with an error, nothing saved.
	res, err = m.PromptAction(context.Background(), nil, opts, "key:tavily", "  ", false)
	if err != nil || res.Prompt == nil || res.Prompt.Error == "" {
		t.Fatalf("empty key res=%+v err=%v", res, err)
	}
	// Save: back to the list, masked, selected.
	res, err = m.PromptAction(context.Background(), nil, opts, "key:tavily", "tvly-abcdef1234", false)
	if err != nil || res.List == nil || res.List.SelectedID != "tavily" {
		t.Fatalf("save res=%+v err=%v", res, err)
	}
	for _, r := range res.List.Rows {
		if r.ID == "tavily" && r.Detail != "key ••••1234" {
			t.Fatalf("tavily detail = %q", r.Detail)
		}
		if strings.Contains(r.Detail, "tvly-abcdef") {
			t.Fatalf("key leaked in row %+v", r)
		}
	}
	// Relay: URL prompt chains to the masked key prompt.
	res, err = m.ListAction(context.Background(), nil, opts, "edit-relay", "relay")
	if err != nil || res.Prompt == nil || res.Prompt.RowID != "relay-url" {
		t.Fatalf("relay prompt = %+v err=%v", res.Prompt, err)
	}
	res, err = m.PromptAction(context.Background(), nil, opts, "relay-url", "not a url", false)
	if err != nil || res.Prompt == nil || res.Prompt.Error == "" {
		t.Fatalf("bad url res=%+v err=%v", res, err)
	}
	res, err = m.PromptAction(context.Background(), nil, opts, "relay-url", "http://localhost:3001/v1", false)
	if err != nil || res.Prompt == nil || !res.Prompt.Secret || !strings.HasPrefix(res.Prompt.RowID, "relay-key:") {
		t.Fatalf("relay key prompt = %+v err=%v", res.Prompt, err)
	}
	res, err = m.PromptAction(context.Background(), nil, opts, res.Prompt.RowID, "unified-5555", false)
	if err != nil || res.List == nil {
		t.Fatalf("relay save res=%+v err=%v", res, err)
	}
	for _, r := range res.List.Rows {
		if r.ID == "relay" && !strings.Contains(r.Detail, "http://localhost:3001/v1") {
			t.Fatalf("relay detail = %q", r.Detail)
		}
	}
	// Delete both.
	if _, err := m.ListAction(context.Background(), nil, opts, "delete-key", "tavily"); err != nil {
		t.Fatal(err)
	}
	res, err = m.ListAction(context.Background(), nil, opts, "delete-relay", "relay")
	if err != nil || res.List == nil {
		t.Fatalf("delete res=%+v err=%v", res, err)
	}
	store, err := loadStore(dir)
	if err != nil || len(store.keys) != 0 || store.relay != nil {
		t.Fatalf("store after deletes = %+v relay=%+v err=%v", store.keys, store.relay, err)
	}
	// Arguments are refused.
	if _, err := m.RunCommand(context.Background(), nil, opts, "login-search", []string{"x"}); err == nil {
		t.Fatal("args should be refused")
	}
}
