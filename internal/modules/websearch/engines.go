package websearch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// Engine wire shapes follow each provider's public REST API,
// as the FreeLLMAPI/gollm-api adapters speak them.

const (
	tavilyBase     = "https://api.tavily.com"
	exaBase        = "https://api.exa.ai"
	firecrawlBase  = "https://api.firecrawl.dev/v2"
	linkupBase     = "https://api.linkup.so/v1"
	parallelBase   = "https://api.parallel.ai/v1"
	parallelMCPURL = "https://search.parallel.ai/mcp"
	keenableBase   = "https://api.keenable.ai/v1"
	braveBase      = "https://api.search.brave.com/res/v1"
	serpSearchBase = "https://api.serpsearch.com/api/v1"
	tinyFishURL    = "https://api.search.tinyfish.ai/"
)

// engineError is one engine's failure: the HTTP status drives
// the cooldown, the message is shown without any key material.
type engineError struct {
	status     int
	message    string
	retryAfter time.Duration
}

func (m *Module) base(id, def string) string {
	if b := m.baseURL[id]; b != "" {
		return strings.TrimSuffix(b, "/")
	}
	return def
}

// doJSON performs one request and decodes a JSON body. A
// non-2xx answer is an engineError carrying the status and
// Retry-After; the body snippet never includes the key.
func (m *Module) doJSON(ctx context.Context, method, rawURL string, headers map[string]string, payload any) (map[string]any, *engineError) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, &engineError{message: err.Error()}
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, &engineError{message: err.Error()}
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, &engineError{message: err.Error()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &engineError{
			status:     resp.StatusCode,
			message:    fmt.Sprintf("HTTP %d%s", resp.StatusCode, errorSnippet(data)),
			retryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, &engineError{status: 502, message: "invalid JSON response"}
	}
	return out, nil
}

func parseRetryAfter(v string) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return 0
}

// errorSnippet pulls a short provider message out of an error
// body, capped so a huge body cannot flood the tool result.
func errorSnippet(data []byte) string {
	var m map[string]any
	if json.Unmarshal(data, &m) == nil {
		for _, k := range []string{"message", "error", "detail"} {
			if s, ok := m[k].(string); ok && s != "" {
				if len(s) > 160 {
					s = s[:160]
				}
				return ": " + s
			}
		}
	}
	return ""
}

func asList(v any) []any {
	list, _ := v.([]any)
	return list
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

// hitsFrom maps result rows with the given title/content keys.
func hitsFrom(rows []any, titleKey, contentKey string, n int) []module.SearchResult {
	var out []module.SearchResult
	for _, r := range rows {
		row := asMap(r)
		if row == nil {
			continue
		}
		u := strOf(row["url"])
		if u == "" {
			continue
		}
		title := strOf(row[titleKey])
		if title == "" {
			title = u
		}
		out = append(out, module.SearchResult{Title: title, URL: u, Content: strOf(row[contentKey])})
		if len(out) >= n {
			break
		}
	}
	return out
}

// --- relay (FreeLLMAPI / gollm-api) ---------------------------

// relayEngine builds the relay link when one is configured,
// in precedence order: the relay saved from /login-search,
// then a configured provider that is recognizably a relay
// (its id, name or host says freellm/gollm, or its key
// carries the freellmapi- prefix — zero extra configuration:
// the provider the user already added answers search first),
// then FREELLMAPI_BASE_URL/FREELLMAPI_API_KEY or
// GOLLM_BASE_URL/GOLLM_API_KEY from the environment.
func (m *Module) relayEngine(store *searchStore, providers []module.ProviderEndpoint) (engine, bool) {
	if store != nil && store.relay != nil {
		return m.relayLink(store.relay.BaseURL, store.relay.APIKey), true
	}
	for _, p := range providers {
		if p.BaseURL == "" || p.APIKey == "" {
			continue
		}
		hay := strings.ToLower(p.ID + " " + p.Name + " " + p.BaseURL)
		if strings.Contains(hay, "freellm") || strings.Contains(hay, "gollm") ||
			strings.HasPrefix(p.APIKey, "freellmapi-") {
			return m.relayLink(p.BaseURL, p.APIKey), true
		}
	}
	if env := m.envRelay(); env != nil {
		return m.relayLink(env.BaseURL, env.APIKey), true
	}
	return engine{}, false
}

// envRelay is the relay from the environment, or nil.
func (m *Module) envRelay() *relayConfig {
	for _, pair := range [][2]string{
		{"FREELLMAPI_BASE_URL", "FREELLMAPI_API_KEY"},
		{"GOLLM_BASE_URL", "GOLLM_API_KEY"},
	} {
		base := strings.TrimSpace(m.getenv(pair[0]))
		key := strings.TrimSpace(m.getenv(pair[1]))
		if base != "" && key != "" {
			return &relayConfig{BaseURL: base, APIKey: key}
		}
	}
	return nil
}

func (m *Module) relayDetail(store *searchStore, providers []module.ProviderEndpoint) string {
	if _, ok := m.relayEngine(store, providers); ok {
		return "configured — searched first"
	}
	return "not configured — add one in /login-search"
}

// relayLink is POST {base}/v1/search with the unified key: the
// FreeLLMAPI/gollm contract {query,max_results,topic,
// include_answer,engine} -> {results,provider,engine}.
func (m *Module) relayLink(base, key string) engine {
	searchURL := relaySearchURL(base)
	if override := m.baseURL["relay"]; override != "" {
		searchURL = strings.TrimSuffix(override, "/") + "/v1/search"
	}
	return engine{
		id: "relay", name: "FreeLLMAPI/gollm relay", keyless: true,
		run: func(ctx context.Context, m *Module, _ string, query string, n int) (module.SearchResponse, *engineError) {
			parsed, eerr := m.doJSON(ctx, http.MethodPost, searchURL,
				map[string]string{"Authorization": "Bearer " + key},
				map[string]any{"query": query, "max_results": n, "include_answer": true})
			if eerr != nil {
				return module.SearchResponse{}, eerr
			}
			resp := module.SearchResponse{
				Engine:  strOf(parsed["engine"]),
				Answer:  strOf(parsed["answer"]),
				Results: hitsFrom(asList(parsed["results"]), "title", "content", n),
			}
			if resp.Engine == "" {
				resp.Engine = "relay"
			}
			return resp, nil
		},
	}
}

// relaySearchURL normalizes a provider base URL (with or
// without the trailing /v1) to its /v1/search endpoint.
func relaySearchURL(base string) string {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/search"
	}
	return base + "/v1/search"
}

// --- native engines -------------------------------------------

func runTavily(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	parsed, eerr := m.doJSON(ctx, http.MethodPost, m.base("tavily", tavilyBase)+"/search",
		map[string]string{"Authorization": "Bearer " + key},
		map[string]any{"query": query, "max_results": n, "search_depth": "basic", "include_answer": true})
	if eerr != nil {
		return module.SearchResponse{}, eerr
	}
	resp := module.SearchResponse{Answer: strOf(parsed["answer"])}
	for _, r := range asList(parsed["results"]) {
		row := asMap(r)
		if row == nil || strOf(row["url"]) == "" {
			continue
		}
		resp.Results = append(resp.Results, module.SearchResult{
			Title: strOf(row["title"]), URL: strOf(row["url"]),
			Content: strOf(row["content"]), Published: strOf(row["published_date"]),
		})
		if len(resp.Results) >= n {
			break
		}
	}
	return resp, nil
}

func runExa(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	parsed, eerr := m.doJSON(ctx, http.MethodPost, m.base("exa", exaBase)+"/search",
		map[string]string{"x-api-key": key},
		map[string]any{"query": query, "numResults": n, "type": "auto",
			"contents": map[string]any{"text": map[string]any{"maxCharacters": 1500}}})
	if eerr != nil {
		return module.SearchResponse{}, eerr
	}
	var resp module.SearchResponse
	for _, r := range asList(parsed["results"]) {
		row := asMap(r)
		if row == nil || strOf(row["url"]) == "" {
			continue
		}
		content := strOf(row["text"])
		if content == "" {
			content = strOf(row["summary"])
		}
		resp.Results = append(resp.Results, module.SearchResult{
			Title: strOf(row["title"]), URL: strOf(row["url"]),
			Content: content, Published: strOf(row["publishedDate"]),
		})
		if len(resp.Results) >= n {
			break
		}
	}
	return resp, nil
}

func runFirecrawl(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	parsed, eerr := m.doJSON(ctx, http.MethodPost, m.base("firecrawl", firecrawlBase)+"/search",
		map[string]string{"Authorization": "Bearer " + key},
		map[string]any{"query": query, "limit": n, "sources": []string{"web"}})
	if eerr != nil {
		return module.SearchResponse{}, eerr
	}
	var rows []any
	if list, ok := parsed["data"].([]any); ok {
		rows = list
	} else {
		rows = asList(asMap(parsed["data"])["web"])
	}
	var resp module.SearchResponse
	for _, r := range rows {
		row := asMap(r)
		if row == nil || strOf(row["url"]) == "" {
			continue
		}
		content := strOf(row["description"])
		if content == "" {
			content = strOf(row["snippet"])
		}
		if content == "" {
			content = strOf(row["markdown"])
		}
		resp.Results = append(resp.Results, module.SearchResult{
			Title: strOf(row["title"]), URL: strOf(row["url"]), Content: content,
		})
		if len(resp.Results) >= n {
			break
		}
	}
	return resp, nil
}

func runLinkup(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	parsed, eerr := m.doJSON(ctx, http.MethodPost, m.base("linkup", linkupBase)+"/search",
		map[string]string{"Authorization": "Bearer " + key},
		map[string]any{"q": query, "depth": "standard", "outputType": "searchResults", "maxResults": n})
	if eerr != nil {
		return module.SearchResponse{}, eerr
	}
	var resp module.SearchResponse
	for _, r := range asList(parsed["results"]) {
		row := asMap(r)
		if row == nil || strOf(row["url"]) == "" {
			continue
		}
		if typ, present := row["type"]; present && typ != "text" {
			continue
		}
		resp.Results = append(resp.Results, module.SearchResult{
			Title: strOf(row["name"]), URL: strOf(row["url"]), Content: strOf(row["content"]),
		})
		if len(resp.Results) >= n {
			break
		}
	}
	return resp, nil
}

// runParallel: with a key, the REST search API; without one,
// the anonymous MCP endpoint (JSON-RPC tools/call web_search).
func runParallel(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	var parsed map[string]any
	if key != "" {
		p, eerr := m.doJSON(ctx, http.MethodPost, m.base("parallel", parallelBase)+"/search",
			map[string]string{"x-api-key": key},
			map[string]any{"objective": query, "search_queries": []string{query}, "mode": "fast",
				"advanced_settings": map[string]any{"max_results": n}})
		if eerr != nil {
			return module.SearchResponse{}, eerr
		}
		parsed = p
	} else {
		mcpURL := parallelMCPURL
		if override := m.baseURL["parallel"]; override != "" {
			mcpURL = strings.TrimSuffix(override, "/") + "/mcp"
		}
		rpc, eerr := m.doJSON(ctx, http.MethodPost, mcpURL,
			map[string]string{"Accept": "application/json, text/event-stream"},
			map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
				"params": map[string]any{"name": "web_search",
					"arguments": map[string]any{"objective": query, "search_queries": []string{query}}}})
		if eerr != nil {
			return module.SearchResponse{}, eerr
		}
		p, eerr := parallelMCPPayload(rpc)
		if eerr != nil {
			return module.SearchResponse{}, eerr
		}
		parsed = p
	}
	var resp module.SearchResponse
	for _, r := range asList(parsed["results"]) {
		row := asMap(r)
		if row == nil || strOf(row["url"]) == "" {
			continue
		}
		var parts []string
		for _, e := range asList(row["excerpts"]) {
			if text, ok := e.(string); ok {
				parts = append(parts, text)
			}
		}
		title := strOf(row["title"])
		if title == "" {
			title = strOf(row["url"])
		}
		resp.Results = append(resp.Results, module.SearchResult{
			Title: title, URL: strOf(row["url"]), Content: strings.Join(parts, " … "),
		})
		if len(resp.Results) >= n {
			break
		}
	}
	return resp, nil
}

func parallelMCPPayload(rpc map[string]any) (map[string]any, *engineError) {
	result := asMap(rpc["result"])
	var text string
	for _, c := range asList(result["content"]) {
		part := asMap(c)
		if part["type"] == "text" {
			text = strOf(part["text"])
			break
		}
	}
	failure := strOf(asMap(rpc["error"])["message"])
	if failure == "" && result["isError"] == true {
		failure = text
	}
	if failure != "" {
		status := 502
		if strings.Contains(strings.ToLower(failure), "rate") || strings.Contains(strings.ToLower(failure), "quota") {
			status = 429
		}
		return nil, &engineError{status: status, message: "parallel MCP: " + failure}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, &engineError{status: 502, message: "parallel MCP returned non-JSON content"}
	}
	return parsed, nil
}

// runKeenable: /search/public without a key, /search with one.
func runKeenable(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	path := "/search/public"
	headers := map[string]string{"X-Keenable-Title": "gopencode"}
	if key != "" {
		path = "/search"
		headers["X-API-Key"] = key
	}
	parsed, eerr := m.doJSON(ctx, http.MethodPost, m.base("keenable", keenableBase)+path,
		headers, map[string]any{"query": query, "max_results": n})
	if eerr != nil {
		return module.SearchResponse{}, eerr
	}
	var resp module.SearchResponse
	for _, r := range asList(parsed["results"]) {
		row := asMap(r)
		if row == nil || strOf(row["url"]) == "" {
			continue
		}
		content := strOf(row["snippet"])
		if content == "" {
			content = strOf(row["description"])
		}
		title := strOf(row["title"])
		if title == "" {
			title = strOf(row["url"])
		}
		resp.Results = append(resp.Results, module.SearchResult{
			Title: title, URL: strOf(row["url"]), Content: content,
		})
		if len(resp.Results) >= n {
			break
		}
	}
	return resp, nil
}

func runBrave(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	u := fmt.Sprintf("%s/web/search?q=%s&count=%d&text_decorations=false",
		m.base("brave", braveBase), url.QueryEscape(query), n)
	parsed, eerr := m.doJSON(ctx, http.MethodGet, u,
		map[string]string{"X-Subscription-Token": key}, nil)
	if eerr != nil {
		// Brave quota exhaustion is a 429 whose message says
		// quota: bench it like spent credit, not a burst limit.
		if eerr.status == 429 && strings.Contains(strings.ToLower(eerr.message), "quota") {
			eerr.status = 402
		}
		return module.SearchResponse{}, eerr
	}
	rows := asList(asMap(parsed["web"])["results"])
	return module.SearchResponse{Results: hitsFrom(rows, "title", "description", n)}, nil
}

func runSerpSearch(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	u := m.base("serpsearch", serpSearchBase) + "/search?query=" + url.QueryEscape(query)
	parsed, eerr := m.doJSON(ctx, http.MethodGet, u,
		map[string]string{"Authorization": "Bearer " + key}, nil)
	if eerr != nil {
		return module.SearchResponse{}, eerr
	}
	rows := asList(parsed["organic_results"])
	return module.SearchResponse{Results: hitsFrom(rows, "title", "description", n)}, nil
}

func runTinyFish(ctx context.Context, m *Module, key, query string, n int) (module.SearchResponse, *engineError) {
	base := tinyFishURL
	if override := m.baseURL["tinyfish"]; override != "" {
		base = strings.TrimSuffix(override, "/") + "/"
	}
	u := base + "?query=" + url.QueryEscape(query) + "&domain_type=web"
	parsed, eerr := m.doJSON(ctx, http.MethodGet, u,
		map[string]string{"X-API-Key": key}, nil)
	if eerr != nil {
		return module.SearchResponse{}, eerr
	}
	return module.SearchResponse{Results: hitsFrom(asList(parsed["results"]), "title", "snippet", n)}, nil
}
