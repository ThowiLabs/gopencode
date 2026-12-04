// Catalog refresh: GET /provider/v1/models (phase 4). The
// endpoint is readable with a user_... key (pi's header comment),
// unlike the /provider/v1/* generation endpoints, which answer
// the Go plan with upgrade_required. The refresh filters the
// embedded catalog to the ids the server returns and applies the
// server's limits — context window, output cap, declared
// reasoning tiers — so the catalog cannot drift stale. It never
// empties the list: a failed fetch or an empty answer leaves the
// embedded catalog in place, and the default model (Beam 1.0
// Contributor free) is kept even when the server does not list
// it (pi does not list it either).

package commandcode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
)

// serverModel is one entry of GET /provider/v1/models: the
// OpenAI-compatible list shape ({data: [...]}), with Command
// Code's extensions. Only the id is required; limits and tiers
// are applied when present (0 / absent means "keep the embedded
// value"). The reasoning tiers come from the entry's
// reasoningEfforts field (the Copilot provider doc); the
// snake_case spelling is accepted as a fallback.
type serverModel struct {
	ID         string
	Context    int
	Output     int
	Efforts    []string
	HasEfforts bool
}

// serverModelEntry is the wire shape of one list entry, decoded
// leniently: context_length or context, max_tokens or max_output,
// reasoningEfforts or reasoning_efforts (a raw value, so a
// present-but-empty list is distinct from an absent field).
type serverModelEntry struct {
	ID                  string          `json:"id"`
	ContextLength       int             `json:"context_length"`
	Context             int             `json:"context"`
	MaxTokens           int             `json:"max_tokens"`
	MaxOutput           int             `json:"max_output"`
	ReasoningEfforts    json.RawMessage `json:"reasoningEfforts"`
	ReasoningEffortsAlt json.RawMessage `json:"reasoning_efforts"`
}

// toServerModel normalizes one entry: the first present limit
// wins, and the tiers are kept only when the server declared
// them.
func (e serverModelEntry) toServerModel() serverModel {
	m := serverModel{ID: e.ID}
	if e.ContextLength > 0 {
		m.Context = e.ContextLength
	} else {
		m.Context = e.Context
	}
	if e.MaxTokens > 0 {
		m.Output = e.MaxTokens
	} else {
		m.Output = e.MaxOutput
	}
	raw := e.ReasoningEfforts
	if raw == nil {
		raw = e.ReasoningEffortsAlt
	}
	if raw != nil {
		var efforts []string
		if err := json.Unmarshal(raw, &efforts); err == nil {
			m.Efforts = efforts
			m.HasEfforts = true
		}
	}
	return m
}

// serverModelsResponse is the list envelope.
type serverModelsResponse struct {
	Data []serverModelEntry `json:"data"`
}

// FetchModels reads GET /provider/v1/models with the key: the
// server's model list, or an error (classified like the
// /alpha/generate failures, so a 401/403 reads as auth, not as a
// network blip). An empty list is an error too — the caller
// keeps the embedded catalog instead of applying nothing.
func (c *AlphaClient) FetchModels(ctx context.Context) ([]serverModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/provider/v1/models", nil)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w", c.baseURL, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	// The Go client xhd2015/agent-pro sends User-Agent: cli on
	// these reads: Cloudflare answers key-only requests with no
	// User-Agent with 403 (error code 1010).
	req.Header.Set("User-Agent", "cli")
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, alphaNetworkError(err, c.baseURL)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, classifyAlphaError(resp.StatusCode, string(body), resp.Header)
	}
	var doc serverModelsResponse
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("Command Code /provider/v1/models returned an unreadable reply: %w", err)
	}
	if len(doc.Data) == 0 {
		return nil, fmt.Errorf("Command Code /provider/v1/models returned no models")
	}
	out := make([]serverModel, 0, len(doc.Data))
	for _, e := range doc.Data {
		if e.ID == "" {
			continue
		}
		out = append(out, e.toServerModel())
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("Command Code /provider/v1/models returned no models")
	}
	return out, nil
}

var (
	refreshedMu      sync.RWMutex
	refreshedCatalog []catalogModel // nil = the embedded catalog
)

// RefreshCatalog applies a fetched server list to the catalog:
// the embedded models the server lists, with the server's
// limits; the default model (Beam 1.0 Contributor free) is kept
// even when the server does not list it, and a server list with
// no embedded model in it still leaves at least the default —
// the list is never emptied. An empty server list is a no-op.
// Models the server returns that the embedded catalog does not
// know are ignored (the module only ships models it was built
// with).
func RefreshCatalog(server []serverModel) {
	if len(server) == 0 {
		return
	}
	embedded, err := loadCatalog()
	if err != nil {
		return
	}
	byID := make(map[string]serverModel, len(server))
	for _, s := range server {
		if s.ID != "" {
			byID[s.ID] = s
		}
	}
	out := make([]catalogModel, 0, len(embedded))
	for _, m := range embedded {
		s, ok := byID[m.ID]
		if !ok {
			// Beam 1.0 Contributor free is the default model
			// and is not in pi's catalog (nor necessarily in
			// the server's): it survives every refresh.
			if m.ID == DefaultModelID {
				out = append(out, m)
			}
			continue
		}
		if s.Context > 0 {
			m.Context = s.Context
		}
		if s.Output > 0 {
			m.Output = s.Output
		}
		if s.HasEfforts {
			m.Efforts = s.Efforts
		}
		out = append(out, m)
	}
	if len(out) == 0 {
		return
	}
	refreshedMu.Lock()
	refreshedCatalog = out
	refreshedMu.Unlock()
}
