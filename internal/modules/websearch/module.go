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
// Keys come from the environment only (TAVILY_API_KEY and
// friends); Parallel and Keenable also answer without a key.
// Nothing is configured in settings and no key is ever stored.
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

func (e engine) key(getenv func(string) string) string {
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
	var failures []string
	tried := 0
	for _, e := range m.chain(req) {
		key := e.key(m.getenv)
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
		return module.SearchResponse{}, fmt.Errorf("websearch: no search engine is configured: set TAVILY_API_KEY, EXA_API_KEY or another engine key (see the websearch module README), or configure a FreeLLMAPI/gollm provider")
	}
	return module.SearchResponse{}, fmt.Errorf("websearch: every engine failed (%s)", strings.Join(failures, "; "))
}

// chain is the relay engine (when one is configured) followed
// by the native engines.
func (m *Module) chain(req module.SearchRequest) []engine {
	out := make([]engine, 0, len(engines)+1)
	if relay, ok := m.relayEngine(req.Providers); ok {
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

// Settings shows the chain and which engines are ready: keys
// live in the environment, so every row is read-only info.
func (m *Module) Settings(opts module.StartOptions) (module.SettingsSection, error) {
	rows := []module.SettingRow{{
		ID: "relay", Label: "FreeLLMAPI / gollm relay", Kind: module.SettingInfo,
		Detail:      m.relayDetail(nil),
		Description: "When a configured provider is a FreeLLMAPI or gollm-api relay (or FREELLMAPI_BASE_URL / GOLLM_BASE_URL is set), search uses its /v1/search first and fails over to the engines below.",
	}}
	for _, e := range engines {
		detail := "no key (" + strings.Join(e.envVars, " / ") + ")"
		if e.key(m.getenv) != "" {
			detail = "ready"
		} else if e.keyless {
			detail = "ready without a key"
		}
		if until, cooling := m.coolingDown(e.id); cooling {
			detail += " · cooling down until " + until.Format("15:04")
		}
		rows = append(rows, module.SettingRow{
			ID: e.id, Label: e.name, Kind: module.SettingInfo, Detail: detail,
			Description: "Failover engine. Its key comes from the environment (" + strings.Join(e.envVars, " or ") + ") and is never stored.",
		})
	}
	return module.SettingsSection{
		Title: "Web search",
		Note:  "Engines fail over in this order when one hits its limit.",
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
