// Package websearch is the multi-engine web search module: it
// answers the agent's websearch tool through a failover chain
// of free-tier search engines, in the same order FreeLLMAPI
// and gollm-api use — a configured FreeLLMAPI/gollm relay
// first, then Tavily, Exa, Firecrawl, Linkup, Parallel,
// Keenable, Brave, SerpSearch and TinyFish. When an engine
// fails (rate limit, spent quota, bad key, 5xx, timeout) the
// next one answers inside the same call, and the failed
// engine cools down in memory so later searches skip it until
// it can plausibly answer again.
//
// Keys are configured from the TUI with /login-search, like
// provider keys in /login, and saved in
// ~/.gopencode/search.json (0600). The environment
// (TAVILY_API_KEY and friends) is the fallback when no key is
// saved; Parallel and Keenable also answer without a key.
//
// It is a module like any other (the golden rule): deleting
// this folder and its line in internal/modules/all.go leaves
// the CLI compiling and working — the core's built-in
// Tavily/Exa handler answers websearch again, and nothing in
// the core references this package beyond the generic search
// seam (internal/module/search.go).
package websearch

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// ModuleID is the module's stable id (settings.json
// modules.disabled).
const ModuleID = "websearch"

// Register adds the web search module to the registry.
func Register(reg *module.Registry) {
	_ = reg.Register(New())
}

// Module is the multi-engine search module
// (module.SearchModule, module.SettingsModule). It holds the
// per-engine cooldowns across calls.
type Module struct {
	mu        sync.Mutex
	cooldowns map[string]time.Time
	// Test seams: production values from New.
	getenv  func(string) string
	now     func() time.Time
	client  *http.Client
	baseURL map[string]string // engine id -> base override
}

// shared is the one module instance every registry uses, so
// cooldowns survive across turns and registries (the TUI, the
// MCP direct tools and headless runs build separate executors).
var shared = New()

// New builds the module with production settings.
func New() *Module {
	return &Module{
		cooldowns: map[string]time.Time{},
		getenv:    os.Getenv,
		now:       time.Now,
		client:    &http.Client{Timeout: 30 * time.Second},
		baseURL:   map[string]string{},
	}
}

var (
	_ module.SearchModule   = (*Module)(nil)
	_ module.SettingsModule = (*Module)(nil)
	_ module.ListModule     = (*Module)(nil)
	_ module.PromptModule   = (*Module)(nil)
)

func (m *Module) ID() string      { return ModuleID }
func (m *Module) Name() string    { return "Web search" }
func (m *Module) Version() string { return "1" }

// engine is one link in the failover chain.
type engine struct {
	id      string
	name    string
	envVars []string // key variables, first non-empty wins
	keyless bool     // answers without a key
	run     func(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError)
}

// engines is the failover order (relay first, added per call).
var engines = []engine{
	{"tavily", "Tavily", []string{"TAVILY_API_KEY"}, false, runTavily},
	{"exa", "Exa", []string{"EXA_API_KEY"}, false, runExa},
	{"firecrawl", "Firecrawl", []string{"FIRECRAWL_API_KEY"}, false, runFirecrawl},
	{"linkup", "Linkup", []string{"LINKUP_API_KEY"}, false, runLinkup},
	{"parallel", "Parallel", []string{"PARALLEL_API_KEY"}, true, runParallel},
	{"keenable", "Keenable", []string{"KEENABLE_API_KEY"}, true, runKeenable},
	{"brave", "Brave", []string{"BRAVE_API_KEY", "BRAVE_SEARCH_API_KEY"}, false, runBrave},
	{"serpsearch", "SerpSearch", []string{"SERPSEARCH_API_KEY"}, false, runSerpSearch},
	{"tinyfish", "TinyFish", []string{"TINYFISH_API_KEY"}, false, runTinyFish},
}

// key resolves the engine's key: the one saved from
// /login-search wins, the environment is the fallback.
func (e engine) key(store *searchStore, getenv func(string) string) string {
	if store != nil {
		if k := strings.TrimSpace(store.keys[e.id]); k != "" {
			return k
		}
	}
	return e.envKey(getenv)
}

func (e engine) envKey(getenv func(string) string) string {
	for _, v := range e.envVars {
		if k := strings.TrimSpace(getenv(v)); k != "" {
			return k
		}
	}
	return ""
}

// SearchWeb runs the failover chain: relay (when configured),
// then every engine with a key (plus the keyless ones), in
// order, skipping engines in cooldown. The first engine with
// results wins; when all fail the error names each failure.
func (m *Module) SearchWeb(ctx context.Context, req module.SearchRequest) (module.SearchResponse, error) {
	n := req.MaxResults
	if n <= 0 {
		n = 5
	}
	store, err := loadStore(req.ConfigDir)
	if err != nil {
		return module.SearchResponse{}, fmt.Errorf("websearch: %w", err)
	}
	var failures []string
	tried := 0
	for _, e := range m.chain(store, req) {
		key := e.key(store, m.getenv)
		if key == "" && !e.keyless {
			continue
		}
		if until, cooling := m.coolingDown(e.id); cooling {
			failures = append(failures, fmt.Sprintf("%s: cooling down until %s", e.name, until.Format("15:04")))
			continue
		}
		tried++
		resp, eerr := e.run(ctx, m, key, req.Query, n)
		if eerr == nil {
			if len(resp.Results) == 0 && resp.Answer == "" {
				failures = append(failures, e.name+": no results")
				continue
			}
			if resp.Engine == "" {
				resp.Engine = e.id
			}
			return resp, nil
		}
		if ctx.Err() != nil {
			return module.SearchResponse{}, ctx.Err()
		}
		m.coolDown(e.id, eerr)
		failures = append(failures, e.name+": "+eerr.message)
	}
	if tried == 0 && len(failures) == 0 {
		return module.SearchResponse{}, fmt.Errorf("websearch: no search engine is configured: add a key with /login-search, or configure a FreeLLMAPI/gollm provider")
	}
	return module.SearchResponse{}, fmt.Errorf("websearch: every engine failed (%s)", strings.Join(failures, "; "))
}

// chain is the relay engine (when one is configured) followed
// by the native engines.
func (m *Module) chain(store *searchStore, req module.SearchRequest) []engine {
	out := make([]engine, 0, len(engines)+1)
	if relay, ok := m.relayEngine(store, req.Providers); ok {
		out = append(out, relay)
	}
	return append(out, engines...)
}

func (m *Module) coolingDown(id string) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	until, ok := m.cooldowns[id]
	if !ok || !m.now().Before(until) {
		return time.Time{}, false
	}
	return until, true
}

// coolDown benches a failed engine: rate limits for their
// Retry-After (60s default), bad keys for an hour, spent
// quota for 12 hours, anything else briefly.
func (m *Module) coolDown(id string, eerr *engineError) {
	var d time.Duration
	switch {
	case eerr.status == 429:
		d = eerr.retryAfter
		if d <= 0 {
			d = time.Minute
		}
	case eerr.status == 401 || eerr.status == 403:
		d = time.Hour
	case eerr.status == 402 || eerr.status == 432 || eerr.status == 433:
		d = 12 * time.Hour
	default:
		d = 30 * time.Second
	}
	m.mu.Lock()
	m.cooldowns[id] = m.now().Add(d)
	m.mu.Unlock()
}

// Settings shows the chain and which engines are ready, from
// saved keys (/login-search) or the environment. Rows are
// read-only info; configuring happens in /login-search.
func (m *Module) Settings(opts module.StartOptions) (module.SettingsSection, error) {
	store, err := loadStore(opts.ConfigDir)
	if err != nil {
		return module.SettingsSection{}, err
	}
	rows := []module.SettingRow{{
		ID: "relay", Label: "FreeLLMAPI / gollm relay", Kind: module.SettingInfo,
		Detail:      m.relayDetail(store, nil),
		Description: "Searched first through its /v1/search: the relay saved in /login-search, else a configured FreeLLMAPI or gollm-api provider, else FREELLMAPI_BASE_URL / GOLLM_BASE_URL from the environment.",
	}}
	for _, e := range engines {
		detail := "no key — add one in /login-search"
		switch {
		case strings.TrimSpace(store.keys[e.id]) != "":
			detail = "ready · key " + maskKey(store.keys[e.id])
		case e.envKey(m.getenv) != "":
			detail = "ready · key from environment"
		case e.keyless:
			detail = "ready without a key"
		}
		if until, cooling := m.coolingDown(e.id); cooling {
			detail += " · cooling down until " + until.Format("15:04")
		}
		rows = append(rows, module.SettingRow{
			ID: e.id, Label: e.name, Kind: module.SettingInfo, Detail: detail,
			Description: "Failover engine. Add or replace its key in /login-search (saved in search.json); the environment (" + strings.Join(e.envVars, " or ") + ") is the fallback.",
		})
	}
	return module.SettingsSection{
		Title: "Web search",
		Note:  "Configure keys with /login-search. Engines fail over in this order when one hits its limit.",
		Rows:  rows,
	}, nil
}

// SettingAction: every row is info; nothing to edit.
func (m *Module) SettingAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, rowID, value string, confirmed bool) (module.SettingsResult, error) {
	section, err := m.Settings(opts)
	if err != nil {
		return module.SettingsResult{}, err
	}
	return module.SettingsResult{Section: &section}, nil
}
