package module

import "context"

// SearchModule is a module that answers the agent's websearch
// tool: the core keeps the tool definition, the permission gate
// and the untrusted-content fence, and asks the registered
// search module (when one is compiled in and enabled) to run
// the search itself. Deleting the module deletes the seam's
// only implementation and the core's built-in search handler
// answers again — the tool never disappears.
type SearchModule interface {
	Module
	// SearchWeb runs one web search. It returns the results
	// and the engine that answered; an error means every
	// engine it tried failed (the message names them).
	SearchWeb(ctx context.Context, req SearchRequest) (SearchResponse, error)
}

// SearchRequest is one websearch call as the core hands it to
// a search module.
type SearchRequest struct {
	Query      string
	MaxResults int // 0 = the module's default
	// ConfigDir is ~/.gopencode, where a search module keeps
	// its own saved configuration (engine keys the user added
	// from the TUI, like providers). "" when unknown.
	ConfigDir string
	// Providers are the user's configured custom providers, so
	// a search module can recognize one that also serves a
	// search endpoint (a relay) and prefer it with no extra
	// configuration. Keys ride along because the relay call
	// needs the same credential; they are never logged.
	Providers []ProviderEndpoint
}

// ProviderEndpoint is one configured custom provider as the
// core knows it.
type ProviderEndpoint struct {
	ID      string
	Name    string
	BaseURL string
	APIKey  string
}

// SearchResponse is one answered search.
type SearchResponse struct {
	// Engine names what answered ("tavily", a relay's engine
	// id, ...), shown to the model with the results.
	Engine  string
	Answer  string // synthesized answer when the engine gave one
	Results []SearchResult
}

// SearchResult is one hit.
type SearchResult struct {
	Title     string
	URL       string
	Content   string
	Published string // ISO 8601 when known
}

// SearchModule returns the first registered search module that
// is not disabled, or nil when none is compiled in or all are
// disabled: the core then uses its built-in handler.
func (r *Registry) SearchModule(disabled func(id string) bool) SearchModule {
	if r == nil {
		return nil
	}
	for _, m := range r.modules {
		if sm, ok := m.(SearchModule); ok {
			if disabled != nil && disabled(sm.ID()) {
				continue
			}
			return sm
		}
	}
	return nil
}
