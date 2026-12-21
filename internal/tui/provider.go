package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// Custom providers (OpenAI-compatible), cloned from how ocd does it:
//
//   - ocd has no TUI flow to add one: a custom provider is declared
//     in config (opencode.json `provider` section, `options.baseURL`,
//     verified live 2026-12-02: a provider declared that way appears
//     in ocd's "Connect an integration" list under Services and its
//     models in /models under a section with the provider's name).
//     ocd does NOT call the endpoint's /v1/models: it lists the
//     models declared in config.
//   - gopencode adds the TUI flow ocd lacks (the user ordered it):
//     /models -> connect provider (ctrl+a) -> "Add custom provider"
//     -> a form (name, base URL, API key) -> Enter fetches
//     GET {baseURL}/v1/models and lists the models to choose from.
//     The provider is saved in gopencode's config in ocd's shape
//     (`provider` map with `options.baseURL`), so it persists
//     across restarts and its models show up in /models.
//
// This is visual + the model-list client only (stage 1): no agent
// engine, no chat completions.

// customProvider is one saved OpenAI-compatible provider.
type customProvider struct {
	ID      string   // slug of the name ("acme")
	Name    string   // display name ("Acme")
	BaseURL string   // e.g. https://api.example.com/v1
	APIKey  string   // bearer key, may be empty
	Models  []string // model ids from GET {baseURL}/v1/models
	// ModuleID is the id of the provider module that owns this
	// entry ("commandcode"), "" for a saved custom provider. A
	// module provider is in-memory only: it is never written to
	// providers.json and never editable in /auth — the module
	// owns its catalog and its auth flow.
	ModuleID string
	// Transport names the wire the provider speaks ("chat" for
	// the OpenAI-compatible client, "alpha-generate" for
	// CommandCode): informational, shown in /modules.
	Transport string
	// ContextWindow is the context window in tokens, set by hand
	// in the provider form (0 = not set: the endpoint's
	// meta.n_ctx decides, else the window is unknown).
	ContextWindow int
	// ModelCtx is the context window per model id, learned from
	// the endpoint's /v1/models (llama.cpp reports it as
	// meta.n_ctx). A hand-set ContextWindow wins over it.
	// Persisted with the provider; a fetch replaces it with
	// what the endpoint reports for that URL.
	ModelCtx map[string]int
	// ServerCtx is the server's running context window in
	// tokens, from GET {base}/props (llama.cpp:
	// default_generation_settings.n_ctx — the --ctx-size the
	// server was started with, not the model's trained max).
	// 0 when the server has no /props (or the probe failed).
	// Persisted with the provider; a fetch replaces it only
	// when the probe answers, so a failed probe never wipes
	// the last known value.
	ServerCtx int
	// LlamaCpp is the /props detection result: true when the
	// endpoint answered GET {base}/props like a llama.cpp
	// server, false when it definitively did not (404, or a
	// JSON reply without llama.cpp's fields), nil when never
	// probed or the probe was inconclusive (server down or
	// still loading — that must never clear a known true).
	// Persisted in providers.json as "llamaCpp". A detected
	// llama.cpp provider gets the patient wait (transport.go:
	// up to 3 hours per request, retrying any transient
	// error); an unknown one keeps the normal timeouts until
	// a model-list refresh probes it.
	LlamaCpp *bool
	// LastRefresh is when the model list was last fetched
	// successfully (persisted in providers.json as
	// "lastRefresh"): the background refresh (below) trusts the
	// list for modelsRefreshTTL after that, then re-fetches it.
	LastRefresh time.Time
	// ExtraBody is the provider's free-form request-body overlay
	// (persisted in providers.json as "extraBody"): a JSON
	// object merged into every chat-completions request body
	// for this provider (openai.Client.ExtraBody, merged in
	// streamOnce). Nil means no overlay. The classic case is
	// llama.cpp + Qwen: {"chat_template_kwargs":
	// {"enable_thinking": false}} stops the model reasoning
	// and returning empty or cut replies. Keys naming a field
	// the client sets are rejected at load and at save (see
	// reservedRequestFields); module providers never carry
	// one — it is a custom-provider feature only.
	ExtraBody map[string]json.RawMessage
	// refreshErr is the last background refresh's failure, if
	// any (in memory only, never persisted): the /models dialog
	// shows it as a note while the saved list stays in use.
	refreshErr string
}

// customProviderID derives the provider id from a display name
// ("My Provider" -> "my-provider").
func customProviderID(name string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(name) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastDash = false
		default:
			// Any other character (space, _, -, /, …) is a
			// separator: one dash, collapsed.
			if !lastDash {
				b.WriteRune('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

// ContextWindowFor is the context window in tokens for one of
// the provider's models: the hand-set value wins, then the
// window the endpoint reported for that model, else 0
// (unknown). The turn start does not use it directly: it
// resolves through ResolveWindow, which adds the
// session-learned value and the conservative default.
func (p customProvider) ContextWindowFor(modelID string) int {
	if p.ContextWindow > 0 {
		return p.ContextWindow
	}
	if p.ModelCtx != nil {
		if n, ok := p.ModelCtx[modelID]; ok && n > 0 {
			return n
		}
	}
	return 0
}

// isLlamaCpp reports whether this provider is a detected
// llama.cpp server: the /props probe said so, or — providers
// saved before the detection field existed — it once reported
// a running context from /props (ServerCtx), which only
// llama.cpp serves. Module providers never are.
func (p customProvider) isLlamaCpp() bool {
	if p.ModuleID != "" {
		return false
	}
	return p.ServerCtx > 0 || (p.LlamaCpp != nil && *p.LlamaCpp)
}

// defaultUnknownWindow is the context window assumed when
// nothing is known about the model or the server: 4,096
// tokens, llama.cpp's default --ctx-size and what small local
// servers typically run. Never the 170,000-token opencode
// UNKNOWN_WINDOW fallback: on a small local window that
// threshold fires too late and the output budget collapses to
// its 1,024-token floor.
const defaultUnknownWindow = 4096

// ResolveWindow is the effective context window for one of the
// provider's models, in priority order — no fixed maximum
// anywhere, the real window wins:
//
//  1. The hand-set "Ctx window" (ContextWindow).
//  2. What the server reports: /props (ServerCtx, the running
//     context) over /v1/models (ModelCtx, meta.n_ctx).
//  3. What this session learned from a context-full rejection
//     (learned, 0 when nothing was learned for this model).
//  4. The declared catalog window (module providers: their
//     ModelCtx is the catalog, not a server report, so the
//     learned value wins over it).
//  5. defaultUnknownWindow (4,096) when nothing is known.
//
// Layers 2 and 4 share ModelCtx, so the provider kind decides
// which one it is: a custom provider's ModelCtx is a server
// report (layer 2, over learned), a module provider's is the
// catalog (layer 4, under learned).
func (p customProvider) ResolveWindow(modelID string, learned int) int {
	if p.ContextWindow > 0 {
		return p.ContextWindow
	}
	if p.ServerCtx > 0 {
		return p.ServerCtx
	}
	if p.ModuleID == "" {
		if n := p.ModelCtx[modelID]; n > 0 {
			return n
		}
		if learned > 0 {
			return learned
		}
		return defaultUnknownWindow
	}
	if learned > 0 {
		return learned
	}
	if n := p.ModelCtx[modelID]; n > 0 {
		return n
	}
	return defaultUnknownWindow
}
func providersFile() string {
	if d := configDir(); d != "" {
		return filepath.Join(d, "providers.json")
	}
	return ""
}

// reservedRequestFields are the top-level chat-completions fields
// the client sets on every request: an extraBody key naming one
// of them is rejected at load and at save (fail loud), because
// the client's value must win — a provider overlay must never
// change the model, the messages or the output budget.
// tool_choice is reserved too although the client never sends
// it today: the agent loop owns tool selection.
var reservedRequestFields = map[string]bool{
	"model": true, "messages": true, "tools": true,
	"tool_choice": true, "stream": true, "max_tokens": true,
	"stream_options": true, "temperature": true, "top_p": true,
	"frequency_penalty": true, "presence_penalty": true,
	"seed": true, "stop": true, "reasoning_effort": true,
}

// validateExtraBody parses a raw extraBody value (providers.json
// "extraBody", the provider form's "Extra body" field, or the
// `providers add --extra-body` flag) into the overlay map: it
// must be a JSON object, and no key may name a field the client
// sets (reservedRequestFields). An empty value means no overlay
// and returns nil, nil.
func validateExtraBody(data []byte) (map[string]json.RawMessage, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, fmt.Errorf("extraBody must be a JSON object: %v", err)
	}
	if obj == nil {
		return nil, nil
	}
	for k := range obj {
		if reservedRequestFields[k] {
			return nil, fmt.Errorf("extraBody key %q is reserved (the client sets it)", k)
		}
	}
	return obj, nil
}

// loadCustomProviders reads providers.json. A missing or damaged
// file behaves like an empty one (like prefs.go). A provider
// whose extraBody is invalid (not a JSON object, or a key the
// client sets) is skipped, and the returned error names it —
// the other providers still load. The caller surfaces the
// error: the TUI warns at startup and notes it in /models,
// `providers add` refuses to rewrite the file.
func loadCustomProviders() ([]customProvider, error) {
	path := providersFile()
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil, nil
	}
	var doc struct {
		Provider map[string]struct {
			Name    string `json:"name"`
			Options struct {
				BaseURL string `json:"baseURL"`
			} `json:"options"`
			APIKey        string          `json:"apiKey"`
			Models        []string        `json:"models"`
			LastRefresh   string          `json:"lastRefresh"`
			ContextWindow int             `json:"contextWindow"`
			ModelCtx      map[string]int  `json:"modelCtx"`
			ServerCtx     int             `json:"serverCtx"`
			LlamaCpp      *bool           `json:"llamaCpp"`
			ExtraBody     json.RawMessage `json:"extraBody"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.Provider == nil {
		return nil, nil
	}
	var out []customProvider
	var loadErr error
	for id, p := range doc.Provider {
		extra, err := validateExtraBody(p.ExtraBody)
		if err != nil {
			if loadErr == nil {
				loadErr = fmt.Errorf("provider %q: %v", id, err)
			}
			continue
		}
		lr, _ := time.Parse(time.RFC3339, p.LastRefresh)
		out = append(out, customProvider{
			ID: id, Name: p.Name, BaseURL: p.Options.BaseURL,
			APIKey: p.APIKey, Models: p.Models, LastRefresh: lr,
			ContextWindow: p.ContextWindow, ModelCtx: p.ModelCtx,
			ServerCtx: p.ServerCtx, LlamaCpp: p.LlamaCpp, ExtraBody: extra,
		})
	}
	// Deterministic order: by display name (ocd sorts the models
	// dialog's provider groups by provider name).
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if strings.ToLower(out[j].Name) < strings.ToLower(out[i].Name) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out, loadErr
}

// saveCustomProviders writes providers.json atomically (temp file +
// rename, like prefs.go), in ocd's `provider` map shape. The file
// holds API keys, so the temp file is 0600, not 0644.
func saveCustomProviders(providers []customProvider) {
	path := providersFile()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	doc := struct {
		Provider map[string]any `json:"provider"`
	}{Provider: map[string]any{}}
	for _, p := range providers {
		// Module providers are compiled in, not saved: they
		// are rebuilt from the registry on every startup, so
		// persisting them would duplicate them (and their
		// catalog) into providers.json.
		if p.ModuleID != "" {
			continue
		}
		entry := map[string]any{
			"name": p.Name,
			"options": map[string]any{
				"baseURL": p.BaseURL,
			},
			"apiKey": p.APIKey,
			"models": p.Models,
		}
		if !p.LastRefresh.IsZero() {
			entry["lastRefresh"] = p.LastRefresh.Format(time.RFC3339)
		}
		if p.ContextWindow > 0 {
			entry["contextWindow"] = p.ContextWindow
		}
		if len(p.ModelCtx) > 0 {
			entry["modelCtx"] = p.ModelCtx
		}
		if p.ServerCtx > 0 {
			entry["serverCtx"] = p.ServerCtx
		}
		if p.LlamaCpp != nil {
			entry["llamaCpp"] = *p.LlamaCpp
		}
		if len(p.ExtraBody) > 0 {
			entry["extraBody"] = p.ExtraBody
		}
		doc.Provider[p.ID] = entry
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// findCustomProvider returns the provider with this id, or nil.
func (m *Model) findCustomProvider(id string) *customProvider {
	for i := range m.providers {
		if m.providers[i].ID == id {
			return &m.providers[i]
		}
	}
	return nil
}

// ProvidersLoadError reports the providers.json load failure
// from startup (a provider skipped for a bad extraBody), if
// any: the TUI warns with it at startup and the headless run
// prints it to stderr.
func (m Model) ProvidersLoadError() error { return m.providersErr }

// providerConfigured reports whether a provider entry can
// actually be called: a saved custom provider always counts
// (the user added it in /login, key or not — a local endpoint
// needs none), a module provider only with a key (env var or
// pasted/browser key loaded into APIKey). An unconfigured
// module catalog (CommandCode with no key) is not a default:
// a clean install has no selected model and /models asks for
// /login instead of listing its models.
func providerConfigured(p customProvider) bool {
	return p.ModuleID == "" || p.APIKey != ""
}

// hasConfiguredProviders reports whether any provider is
// configured (see providerConfigured).
func (m *Model) hasConfiguredProviders() bool {
	for _, p := range m.providers {
		if providerConfigured(p) {
			return true
		}
	}
	return false
}

// hasDeletableProviders reports whether any saved provider can be
// deleted: a plain custom provider, not a module provider (the
// module owns its catalog and auth).
func (m *Model) hasDeletableProviders() bool {
	for _, p := range m.providers {
		if p.ModuleID == "" {
			return true
		}
	}
	return false
}

// upsertCustomProvider saves a provider (matched by id) and updates
// the in-memory list.
func (m *Model) upsertCustomProvider(p customProvider) {
	for i := range m.providers {
		if m.providers[i].ID == p.ID {
			m.providers[i] = p
			saveCustomProviders(m.providers)
			return
		}
	}
	m.providers = append(m.providers, p)
	saveCustomProviders(m.providers)
}

// deleteCustomProvider removes a saved custom provider, its models
// from the /models selector and providers.json — immediately, no
// restart. A provider whose model is currently selected falls back
// to the first model of another provider, or to no model when none
// is left (never a dangling selection); every session on one of its
// models falls back the same way, and its favorites/recents are
// pruned. Module providers (e.g. CommandCode) are not deletable:
// the module owns its catalog and auth, so they are refused here
// and never get a delete row in /login.
func (m *Model) deleteCustomProvider(id string) bool {
	idx := -1
	for i := range m.providers {
		if m.providers[i].ID == id {
			if m.providers[i].ModuleID != "" {
				return false
			}
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	m.providers = append(m.providers[:idx], m.providers[idx+1:]...)
	saveCustomProviders(m.providers)
	// Fallback: the first model of the remaining configured
	// providers, in list order ("provider/model"), or "" when
	// none is left — never an unconfigured module catalog.
	fallback := ""
	var fallbackKey *modelKey
	for _, p := range m.providers {
		if providerConfigured(p) && len(p.Models) > 0 {
			fallback = p.ID + "/" + p.Models[0]
			fallbackKey = &modelKey{Provider: p.ID, Model: p.Models[0]}
			break
		}
	}
	changed := false
	if m.prefs.Selected != nil && m.prefs.Selected.Provider == id {
		m.prefs.Selected = fallbackKey
		changed = true
	}
	for i := range m.sessions {
		if k := prefsKeyForSession(m.sessions[i].model); k.Provider == id {
			m.sessions[i].model = fallback
		}
	}
	if m.prefs.pruneUnknownProviders(m.providers) {
		changed = true
	}
	if changed {
		m.prefs.save()
	}
	return true
}

// --- the OpenAI-compatible model list client -------------------------------

// modelInfo is one entry of GET {baseURL}/v1/models: its id and
// its context window when the server reports one. llama.cpp puts
// it in meta.n_ctx; other servers use a top-level
// context_length. Context is 0 when the server says nothing.
type modelInfo struct {
	ID      string
	Context int
}

// openAIModelsResponse is GET {baseURL}/v1/models.
type openAIModelsResponse struct {
	Data []struct {
		ID            string `json:"id"`
		ContextLength int    `json:"context_length"`
		Meta          struct {
			NCtx int `json:"n_ctx"`
		} `json:"meta"`
	} `json:"data"`
}

// fetchOpenAIModels lists the model ids at {baseURL}/v1/models (the
// OpenAI list-models format {data:[{id}]}), with the API key as a
// Bearer token when one is set. 10 s timeout. A base URL that
// already ends in /v1 (ocd's convention: options.baseURL includes
// it) is used as-is instead of gaining a second /v1.
func fetchOpenAIModels(baseURL, apiKey string) ([]string, error) {
	infos, err := fetchOpenAIModelsDetailed(baseURL, apiKey)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(infos))
	for _, info := range infos {
		ids = append(ids, info.ID)
	}
	return ids, nil
}

// fetchOpenAIModelsDetailed is fetchOpenAIModels with each
// model's reported context window attached.
func fetchOpenAIModelsDetailed(baseURL, apiKey string) ([]modelInfo, error) {
	return fetchOpenAIModelsDetailedTimeout(baseURL, apiKey, 10*time.Second)
}

// fetchOpenAIModelsDetailedTimeout is fetchOpenAIModelsDetailed
// with a caller-chosen timeout: the form's submit waits the full
// 10 s (the user is watching), the background refresh uses a
// short one (below) so a dead tunnel never stalls the UI.
func fetchOpenAIModelsDetailedTimeout(baseURL, apiKey string, timeout time.Duration) ([]modelInfo, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("enter a base URL")
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return nil, fmt.Errorf("base URL must start with http:// or https://")
	}
	url := base + "/v1/models"
	if strings.HasSuffix(base, "/v1") {
		url = base + "/models"
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w", base, err)
	}
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w", base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("endpoint returned %s", resp.Status)
	}
	var doc openAIModelsResponse
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("endpoint did not return a model list")
	}
	var infos []modelInfo
	seen := map[string]bool{}
	for _, d := range doc.Data {
		if d.ID == "" || seen[d.ID] {
			continue
		}
		seen[d.ID] = true
		// meta.n_ctx (llama.cpp) wins over a top-level
		// context_length; either is 0 when unreported.
		nctx := d.Meta.NCtx
		if nctx <= 0 {
			nctx = d.ContextLength
		}
		infos = append(infos, modelInfo{ID: d.ID, Context: nctx})
	}
	if len(infos) == 0 {
		return nil, fmt.Errorf("endpoint returned no models")
	}
	return infos, nil
}

// probeServerProps probes GET {base}/props, llama.cpp's server
// properties endpoint. It returns the server's running context
// window (the --ctx-size it was started with, 0 when unusable)
// and the llama.cpp detection: true when /props answers with
// llama.cpp's fields, false when the server definitively is
// not llama.cpp (404, or a JSON reply without those fields),
// nil when the probe is inconclusive — unreachable, timeout,
// 401/503, non-JSON — so a server that is down or still
// loading never clears a known detection. The caller keeps
// the previous values for whatever came back 0/nil. Verified
// against the llama.cpp server API (2026-12-06): /props has NO
// total_context field; the running context is
// default_generation_settings.n_ctx, with a top-level n_ctx
// fallback. /v1/models is NOT a substitute: current llama.cpp
// builds report meta.n_ctx_train there (the model's trained
// max, e.g. 262144), not the context the server is running
// with — using it would repeat the 170k-window mistake.
func probeServerProps(baseURL, apiKey string, timeout time.Duration) (nctx int, llama *bool) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || (!strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://")) {
		return 0, nil
	}
	// /props lives at the server root, not under /v1 (the
	// base URL may already end in /v1, ocd's convention).
	base = strings.TrimSuffix(base, "/v1")
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/props", nil)
	if err != nil {
		return 0, nil
	}
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		no := false
		return 0, &no
	}
	if resp.StatusCode != http.StatusOK {
		return 0, nil
	}
	var doc map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return 0, nil
	}
	_, hasGen := doc["default_generation_settings"]
	rawNCtx, hasNCtx := doc["n_ctx"]
	if !hasGen && !hasNCtx {
		no := false
		return 0, &no
	}
	yes := true
	if hasGen {
		var gen struct {
			NCtx int `json:"n_ctx"`
		}
		if err := json.Unmarshal(doc["default_generation_settings"], &gen); err == nil && gen.NCtx > 0 {
			return gen.NCtx, &yes
		}
	}
	if hasNCtx {
		var n int
		if err := json.Unmarshal(rawNCtx, &n); err == nil && n > 0 {
			return n, &yes
		}
	}
	return 0, &yes
}

// fetchModelsMsg is the result of the /v1/models fetch. gen drops
// stale results (a fetch cancelled by Esc).
type fetchModelsMsg struct {
	gen      int
	provider customProvider // with Models filled on success
	err      error
}

// fetchCustomModelsCmd fetches the provider's model list (and
// each model's reported context window) for the form submit.
// It also probes /props (probeServerProps): a probe that
// answers replaces ServerCtx and the llama.cpp detection, an
// inconclusive one leaves the carried-over values (an edit
// keeps the old ones) untouched.
func fetchCustomModelsCmd(p customProvider, gen int) tea.Cmd {
	return func() tea.Msg {
		infos, err := fetchOpenAIModelsDetailed(p.BaseURL, p.APIKey)
		if err == nil {
			p.Models = nil
			p.ModelCtx = nil
			for _, info := range infos {
				p.Models = append(p.Models, info.ID)
				if info.Context > 0 {
					if p.ModelCtx == nil {
						p.ModelCtx = map[string]int{}
					}
					p.ModelCtx[info.ID] = info.Context
				}
			}
			nctx, llama := probeServerProps(p.BaseURL, p.APIKey, modelsRefreshTimeout)
			if nctx > 0 {
				p.ServerCtx = nctx
			}
			if llama != nil {
				p.LlamaCpp = llama
			}
		}
		return fetchModelsMsg{gen: gen, provider: p, err: err}
	}
}

// --- the background model-list refresh -------------------------------------
//
// A llama.cpp server behind a cloudflared tunnel changes its URL
// every time it is restarted, and its model list changes with it.
// So the saved list is re-fetched in the background whenever the
// /models picker opens or a model is picked for a turn — but only
// when the list is older than modelsRefreshTTL, and never while a
// fetch for that provider is already running. The list is shown
// from disk at once (the UI never blocks on the network); when the
// fetch lands, the persisted list and the visible picker update
// in place. A provider whose endpoint does not serve /v1/models
// (404, non-JSON, network error, short timeout) keeps its saved
// list and the picker shows a note: the list is never wiped and
// nothing crashes.

// modelsRefreshTTL is how long a fetched model list is trusted
// (5 minutes per provider, from the last successful fetch). A var,
// not a const, so tests can shorten it.
var modelsRefreshTTL = 5 * time.Minute

// modelsRefreshTimeout is the background refresh's HTTP timeout:
// short, so a dead tunnel never stalls the UI.
const modelsRefreshTimeout = 5 * time.Second

// modelsRefreshMsg is the result of a background /v1/models
// refresh. gen is per provider (m.refreshGen): a result from a
// fetch superseded by a newer one — or by an edit save, which
// bumps the generation — is dropped. modelCtx carries the
// endpoint's reported context window per model; serverCtx and
// llama carry the /props probe (0/nil when inconclusive — the
// old values are kept then).
type modelsRefreshMsg struct {
	gen        int
	providerID string
	models     []string
	modelCtx   map[string]int
	serverCtx  int
	llama      *bool
	err        error
}

// refreshProviderCmd fetches one provider's model list in the
// background, and probes /props for the server's running
// context and llama.cpp detection (best-effort: an
// inconclusive probe keeps the old values).
func refreshProviderCmd(p customProvider, gen int) tea.Cmd {
	return func() tea.Msg {
		infos, err := fetchOpenAIModelsDetailedTimeout(p.BaseURL, p.APIKey, modelsRefreshTimeout)
		if err != nil {
			return modelsRefreshMsg{gen: gen, providerID: p.ID, err: err}
		}
		var models []string
		var modelCtx map[string]int
		for _, info := range infos {
			models = append(models, info.ID)
			if info.Context > 0 {
				if modelCtx == nil {
					modelCtx = map[string]int{}
				}
				modelCtx[info.ID] = info.Context
			}
		}
		nctx, llama := probeServerProps(p.BaseURL, p.APIKey, modelsRefreshTimeout)
		return modelsRefreshMsg{gen: gen, providerID: p.ID, models: models, modelCtx: modelCtx,
			serverCtx: nctx, llama: llama}
	}
}

// providerNeedsRefresh reports whether the provider's saved model
// list is older than the refresh TTL (or was never fetched).
func providerNeedsRefresh(p customProvider) bool {
	if p.LastRefresh.IsZero() {
		return true
	}
	return time.Since(p.LastRefresh) > modelsRefreshTTL
}

// refreshProviderCmdIfStale returns a background refresh for the
// provider when its list is older than the TTL and no refresh is
// already running for it, else nil. Module providers are skipped:
// they have no OpenAI /v1/models endpoint — their catalog is
// embedded, and refreshing it is the module's own job (phase 4);
// refreshing them here would only ever record a failure and show
// a spurious "refresh failed" note in /models.
func (m *Model) refreshProviderCmdIfStale(p customProvider) tea.Cmd {
	if p.ModuleID != "" {
		return nil
	}
	if m.refreshing == nil {
		m.refreshing = map[string]bool{}
	}
	if m.refreshGen == nil {
		m.refreshGen = map[string]int{}
	}
	if m.refreshing[p.ID] || !providerNeedsRefresh(p) {
		return nil
	}
	m.refreshing[p.ID] = true
	m.refreshGen[p.ID]++
	return refreshProviderCmd(p, m.refreshGen[p.ID])
}

// refreshStaleProvidersCmd returns a batch of background refreshes
// for every stale custom provider, plus a catalog refresh for
// every stale module provider (refreshModuleCatalogCmdIfStale),
// or nil when none is stale (or all are already refreshing).
func (m *Model) refreshStaleProvidersCmd() tea.Cmd {
	var cmds []tea.Cmd
	for _, p := range m.providers {
		if cmd := m.refreshProviderCmdIfStale(p); cmd != nil {
			cmds = append(cmds, cmd)
		} else if cmd := m.refreshModuleCatalogCmdIfStale(p); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// openModelsDialog opens the /models picker and kicks off a
// background refresh of any stale custom provider (the list shows
// the saved models at once and updates in place when the fetch
// lands).
func (m *Model) openModelsDialog() tea.Cmd {
	m.openDialog(dialogModels)
	return m.refreshStaleProvidersCmd()
}

// applyRefreshedModels replaces a provider's model list with a
// freshly fetched one (and its per-model context windows, when
// the endpoint reported any), stamps the refresh time, clears
// the failure note and saves. serverCtx and llama replace the
// /props values only when the probe answered (> 0 / non-nil);
// an inconclusive probe keeps the previous values. A selected
// model that vanished falls back to the first available model
// (or to no model when the list is empty); a selected model
// that is still there is untouched.
func (m *Model) applyRefreshedModels(p *customProvider, models []string, modelCtx map[string]int, serverCtx int, llama *bool) {
	p.Models = models
	p.ModelCtx = modelCtx
	if serverCtx > 0 {
		p.ServerCtx = serverCtx
	}
	if llama != nil {
		p.LlamaCpp = llama
	}
	p.LastRefresh = time.Now()
	p.refreshErr = ""
	if m.fixSelectionAfterRefresh(p) {
		m.prefs.save()
	}
	saveCustomProviders(m.providers)
}

// fixSelectionAfterRefresh repairs the selected model and every
// session's model after a provider's list changed: a model that is
// gone falls back to the provider's first model, or to no model
// when the list is empty. It reports whether model.json changed
// (the selected key moved).
func (m *Model) fixSelectionAfterRefresh(p *customProvider) bool {
	stillThere := func(model string) bool {
		for _, id := range p.Models {
			if id == model {
				return true
			}
		}
		return false
	}
	fallback := ""
	if len(p.Models) > 0 {
		fallback = p.ID + "/" + p.Models[0]
	}
	changed := false
	if m.prefs.Selected != nil && m.prefs.Selected.Provider == p.ID && !stillThere(m.prefs.Selected.Model) {
		if fallback == "" {
			m.prefs.Selected = nil
		} else {
			m.prefs.Selected = &modelKey{Provider: p.ID, Model: p.Models[0]}
		}
		changed = true
	}
	for i := range m.sessions {
		k := prefsKeyForSession(m.sessions[i].model)
		if k.Provider == p.ID && k.Model != "" && !stillThere(k.Model) {
			m.sessions[i].model = fallback
		}
	}
	return changed
}

// modelsRefreshNote is the models dialog's refresh status line:
// "Refreshing model lists…" while a background fetch runs, or a
// note naming the provider whose list could not be refreshed (the
// saved list is still shown). "" when every list is fresh. The
// note carries no error detail — at 54 cells there is no room for
// it after the provider name — the full error shows on the edit
// form when the URL is fixed and the fetch is retried there.
func (m *Model) modelsRefreshNote() string {
	if len(m.refreshing) > 0 {
		return "Refreshing model lists…"
	}
	if m.providersErr != nil {
		return truncateWidth(m.providersErr.Error(), dialogWidth-4-2)
	}
	for _, p := range m.providers {
		if p.refreshErr != "" {
			return truncateWidth("Showing saved list for "+p.Name+" — refresh failed", dialogWidth-4-2)
		}
	}
	return ""
}

// --- the custom-provider form ----------------------------------------------

// customFormFields is how many fields the provider form has:
// name, base URL, API key, context window (tokens, empty =
// unknown: the endpoint's meta.n_ctx decides) and extra body
// (a JSON object merged into every request body, empty = none).
const customFormFields = 5

// ctxWindowField is the form index of the context-window field
// (digits only); extraBodyField is the extra-body field.
const (
	ctxWindowField = 3
	extraBodyField = 4
)

// customProviderForm is the "Add custom provider" form: name, base
// URL, API key (masked on screen), context window in tokens
// (empty = unknown) and extra body (a JSON object, empty = none),
// one field per row, like ocd's PromptDialog fields, in a 60-wide
// dialog (top row 8). Enter moves to the next field and submits
// on the last one; the " Fetch models " button submits too
// (mouse). While the fetch runs the form shows "Fetching models…"
// and only Esc (cancel) works.
type customProviderForm struct {
	values   [customFormFields]string // name, base URL, API key, ctx window, extra body
	cursors  [customFormFields]int
	focus    int // 0..customFormFields-1
	err      string
	fetching bool
	// editID is "" when adding a new provider, else the id of
	// the provider being edited: the provider keeps its id even
	// when renamed, so favorites, recents and the selected model
	// (model.json keys are "provider/model") keep working.
	editID string
}

// formFieldLabels are the form's field labels (label column 10 wide).
var formFieldLabels = [customFormFields]string{"Name", "Base URL", "API key", "Ctx window", "Extra body"}

// openCustomProviderForm opens a blank form.
func (m *Model) openCustomProviderForm() {
	m.customForm = customProviderForm{}
	m.fetchGen++
	m.dialog = Dialog{kind: dialogCustomProvider}
}

// openCustomProviderEditForm opens the form prefilled with a saved
// provider's values, to edit it (name, base URL, API key, context
// window, extra body). Saving fetches GET {baseURL}/v1/models at once and
// refreshes the provider's model list; a fetch failure leaves the
// saved provider (and its old model list) untouched and shows the
// error on the form.
func (m *Model) openCustomProviderEditForm(p customProvider) {
	window := ""
	if p.ContextWindow > 0 {
		window = strconv.Itoa(p.ContextWindow)
	}
	extra := ""
	if len(p.ExtraBody) > 0 {
		if raw, err := json.Marshal(p.ExtraBody); err == nil {
			extra = string(raw)
		}
	}
	m.customForm = customProviderForm{
		values:  [customFormFields]string{p.Name, p.BaseURL, p.APIKey, window, extra},
		cursors: [customFormFields]int{len([]rune(p.Name)), len([]rune(p.BaseURL)), len([]rune(p.APIKey)), len([]rune(window)), len([]rune(extra))},
		editID:  p.ID,
	}
	m.fetchGen++
	m.dialog = Dialog{kind: dialogCustomProvider}
}

// customFormSubmit validates the form and starts the fetch. It
// returns the fetch command, or nil when validation failed (the
// error shows on the form).
func (m *Model) customFormSubmit() tea.Cmd {
	f := &m.customForm
	name := strings.TrimSpace(f.values[0])
	if name == "" {
		f.err = "Enter a provider name"
		return nil
	}
	base := strings.TrimSpace(f.values[1])
	if base == "" {
		f.err = "Enter a base URL"
		return nil
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		f.err = "Base URL must start with http:// or https://"
		return nil
	}
	// The context window is optional: empty means unknown (the
	// endpoint's meta.n_ctx decides, else the opencode-sized
	// defaults). A value must be a positive token count.
	window := 0
	if w := strings.TrimSpace(f.values[ctxWindowField]); w != "" {
		n, err := strconv.Atoi(w)
		if err != nil || n <= 0 {
			f.err = "Context window must be a number of tokens"
			return nil
		}
		window = n
	}
	// The extra body is optional: empty means no overlay. A
	// value must be a JSON object with no key the client sets
	// (validateExtraBody); a bad value shows on the form and
	// nothing is saved.
	extraBody, err := validateExtraBody([]byte(f.values[extraBodyField]))
	if err != nil {
		f.err = err.Error()
		return nil
	}
	p := customProvider{
		ID:            customProviderID(name),
		Name:          name,
		BaseURL:       base,
		APIKey:        f.values[2],
		ContextWindow: window,
		ExtraBody:     extraBody,
	}
	if f.editID != "" {
		// Editing: keep the provider's id (see editID above),
		// so a rename does not orphan the saved models — and
		// keep the learned per-model windows (and the
		// server's running context from /props) until the
		// fetch replaces them with what the (new) URL reports.
		p.ID = f.editID
		if old := m.findCustomProvider(f.editID); old != nil {
			p.ModelCtx = old.ModelCtx
			p.ServerCtx = old.ServerCtx
			p.LlamaCpp = old.LlamaCpp
		}
	}
	f.err = ""
	f.fetching = true
	m.fetchGen++
	return fetchCustomModelsCmd(p, m.fetchGen)
}

// customFormEdit applies one key to the focused field (ocd's prompt
// keys: runes insert, backspace/delete remove, arrows/home/end move,
// ctrl+a goes to the start). Only printable runes count (a lone Ctrl
// on Windows arrives as NUL and must not land in a value). The
// context-window field takes digits only.
func (m *Model) customFormEdit(msg tea.KeyMsg) {
	f := &m.customForm
	if f.focus == ctxWindowField && msg.Type == tea.KeyRunes {
		digits := make([]rune, 0, len(msg.Runes))
		for _, r := range msg.Runes {
			if r >= '0' && r <= '9' {
				digits = append(digits, r)
			}
		}
		if len(digits) == 0 {
			return
		}
		msg.Runes = digits
	}
	f.values[f.focus], f.cursors[f.focus] = promptEdit(f.values[f.focus], f.cursors[f.focus], msg)
}

// customFormRows builds the form's rows (ocd PromptDialog metrics:
// 60 wide, top row 8, indent 3, title white + "esc", value rows,
// the submit button white on #23344B ending 3 cells from the right
// edge). The API key shows as • per rune (ocd shows the key in
// plain text; masking is the task's explicit requirement).
func (m *Model) customFormRows() []string {
	rows, _ := m.customFormRowsWithMap()
	return rows
}

// customFormRowsWithMap is customFormRows plus, for each rendered
// row, the form row it shows (0..4 fields, 5 submit, -1 other).
// Mouse hit-testing uses it to focus a field or submit.
func (m *Model) customFormRowsWithMap() ([]string, []int) {
	title := "Add custom provider"
	if m.customForm.editID != "" {
		title = "Edit custom provider"
	}
	d := &listDialog{title: title, titleWhite: true, headerRight: "esc", indent: 3, width: dialogWidth}
	f := &m.customForm
	var rows []string
	var rowMap []int
	add := func(row string, idx int) {
		rows = append(rows, row)
		rowMap = append(rowMap, idx)
	}
	add(d.blankRow(), -1)
	add(d.headerRow(), -1)
	add(d.blankRow(), -1)
	for i := 0; i < customFormFields; i++ {
		add(m.customFormFieldRow(i), i)
	}
	add(d.blankRow(), -1)
	if f.err != "" {
		// ocd's form error: the message in the error colour
		// under the fields (text_field_description).
		add(dialogSpaces(3)+lipgloss.NewStyle().Foreground(errorFG).Background(dialogBG).Render(truncateWidth(f.err, d.w()-6))+dialogSpaces(d.w()-3-len([]rune(truncateWidth(f.err, d.w()-6)))), -1)
		add(d.blankRow(), -1)
	}
	if f.fetching {
		add(dialogSpaces(3)+dlgStyle(fgMuted, false).Render("Fetching models…")+dialogSpaces(d.w()-3-len([]rune("Fetching models…"))), -1)
	} else {
		btn := lipgloss.NewStyle().Foreground(fgBase).Background(selectedBG).Render(" Fetch models ")
		add(dialogSpaces(d.w()-3-len([]rune(" Fetch models ")))+btn+dialogSpaces(3), customFormFields)
	}
	add(d.blankRow(), -1)
	return rows, rowMap
}

// customFormFieldRow renders one form field: the label (muted, 10
// cells) and the value (white, cursor block on the focused field;
// the API key masked with •). The value scrolls so the cursor stays
// visible (ocd's prompt rendering).
func (m *Model) customFormFieldRow(i int) string {
	d := &listDialog{indent: 3, width: dialogWidth}
	f := &m.customForm
	label := formFieldLabels[i]
	value := []rune(f.values[i])
	if i == 2 {
		for j := range value {
			value[j] = '•'
		}
	}
	// Value area: indent 3 + label 10, 3 cells of right margin.
	inner := d.w() - 3 - 10 - 3
	cur := f.cursors[i]
	if cur < 0 {
		cur = 0
	}
	if cur > len(value) {
		cur = len(value)
	}
	start := 0
	if cur-(inner-1) > start {
		start = cur - (inner - 1)
	}
	shown := value[start:]
	if len(shown) > inner {
		shown = shown[:inner]
	}
	curInShown := cur - start
	var b strings.Builder
	b.WriteString(dialogSpaces(3))
	b.WriteString(dlgStyle(fgMuted, false).Render(label))
	b.WriteString(dialogSpaces(10 - len([]rune(label))))
	cursorStyle := lipgloss.NewStyle().Foreground(dialogBG).Background(fgBase)
	focused := f.focus == i && !f.fetching
	for j, r := range shown {
		if focused && j == curInShown {
			b.WriteString(cursorStyle.Render(string(r)))
		} else {
			b.WriteString(dlgStyle(fgBase, false).Render(string(r)))
		}
	}
	if focused && curInShown >= len(shown) {
		// Cursor past the last character: a reversed space.
		b.WriteString(cursorStyle.Render(" "))
		used := 3 + 10 + len(shown) + 1
		b.WriteString(dialogSpaces(d.w() - used))
	} else {
		b.WriteString(dialogSpaces(d.w() - 3 - 10 - len(shown)))
	}
	return b.String()
}

// customFormRowAt maps a screen coordinate to a form row (0..4
// fields, 5 submit), or -1 when outside the form or on another row.
func (m *Model) customFormRowAt(x, y int) int {
	if m.dialog.kind != dialogCustomProvider {
		return -1
	}
	rows, rowMap := m.customFormRowsWithMap()
	dx := dialogXFor(m.width, m.dialog.kind)
	dw := dialogWidthFor(m.dialog.kind)
	if x < dx || x >= dx+dw || y < dialogTop || y >= dialogTop+len(rows) {
		return -1
	}
	return rowMap[y-dialogTop]
}
