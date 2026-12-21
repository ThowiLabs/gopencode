package module

import (
	"context"
	"encoding/json"
	"time"
)

// ProviderEnhancerModule is a module that recognizes a kind of
// custom provider endpoint (a local inference server, say) and
// shapes how the core talks to it — automatically, with nothing
// for the user to configure. The core knows only this seam: it
// asks every registered enhancer to probe an endpoint and to
// enhance a turn's provider, and applies whatever comes back
// (a patient wait budget, default request-body keys under the
// user's own overlay, exact token counting, server health).
// Deleting the module deletes the recognition and the shaping;
// custom providers keep working as plain OpenAI-compatible
// endpoints.
type ProviderEnhancerModule interface {
	Module
	// ProbeProvider inspects an endpoint the user just added or
	// refreshed. It returns the server's running context window
	// (0 when unusable) and the recognition result: true when
	// the endpoint is this module's kind of server, false when
	// it definitively is not, nil when the probe was
	// inconclusive (unreachable, still loading) so a known
	// recognition is never cleared by a transient failure.
	// claimed=false means this enhancer has no opinion about
	// probing at all and the next one may answer.
	ProbeProvider(baseURL, apiKey string, timeout time.Duration) (serverCtx int, detected *bool, claimed bool)
	// EnhanceProvider returns the shaping for one turn on this
	// provider, or ok=false when the provider is not this
	// module's kind of server (not detected yet, or detected as
	// something else): the turn then runs exactly as today.
	EnhanceProvider(info ProviderEnhanceInfo) (ProviderEnhancement, bool)
}

// ProviderEnhanceInfo is what the core knows about the provider
// a turn is about to run on.
type ProviderEnhanceInfo struct {
	// BaseURL and APIKey are the provider's endpoint and key.
	BaseURL string
	APIKey  string
	// SessionID is the session (tab) the turn belongs to:
	// shaping that wants per-session affinity (a server slot)
	// derives a stable value from it. "" when unknown.
	SessionID string
	// Detected is the persisted probe result for this provider
	// (nil = never probed or inconclusive).
	Detected *bool
	// ServerCtx is the running context window the probe last
	// reported (0 = unknown). A positive value from a probe
	// only this kind of server answers also counts as
	// detection, for providers saved before Detected existed.
	ServerCtx int
}

// ProviderEnhancement is the shaping one enhancer applies to a
// turn. Every field is optional; the zero value changes
// nothing.
type ProviderEnhancement struct {
	// WaitBudget, when positive, is how long one request may
	// take, attempts and waits included, retrying transient
	// errors (openai.Client.WaitBudget).
	WaitBudget time.Duration
	// DefaultBody holds request-body keys merged into every
	// chat-completions request UNDER the user's own extraBody
	// overlay: a key the user set always wins, and keys the
	// client itself sets still win over both.
	DefaultBody map[string]json.RawMessage
	// CountTokens counts the exact tokens of rendered prompt
	// text on the server itself. It must be quick and cache;
	// any error (or a slow server) falls back to the core's
	// character estimate, never blocking the turn for long.
	// Nil means no exact counting.
	CountTokens func(ctx context.Context, text string) (int, error)
	// Health reports the server's state while a turn waits:
	// "loading" while it is still loading its model, "ready"
	// when it can answer, "" when unknown. Probed sparingly by
	// the core; any error reads as unknown. Nil means the
	// strip never shows a loading state.
	Health func(ctx context.Context) (string, error)
}

// Enhancers returns the registered provider-enhancer modules,
// in registration order.
func (r *Registry) Enhancers() []ProviderEnhancerModule {
	var out []ProviderEnhancerModule
	for _, m := range r.modules {
		if e, ok := m.(ProviderEnhancerModule); ok {
			out = append(out, e)
		}
	}
	return out
}

// ProbeProvider asks the registered enhancers about an endpoint
// and returns the first claimed answer. With no enhancer
// claiming the probe (module deleted), it returns 0/nil: the
// provider simply never gets detected.
func (r *Registry) ProbeProvider(baseURL, apiKey string, timeout time.Duration) (int, *bool) {
	if r == nil {
		return 0, nil
	}
	for _, e := range r.Enhancers() {
		if nctx, detected, claimed := e.ProbeProvider(baseURL, apiKey, timeout); claimed {
			return nctx, detected
		}
	}
	return 0, nil
}

// EnhanceProvider returns the first enhancer's shaping for this
// provider, skipping modules the caller reports disabled.
func (r *Registry) EnhanceProvider(info ProviderEnhanceInfo, disabled func(id string) bool) (ProviderEnhancement, bool) {
	if r == nil {
		return ProviderEnhancement{}, false
	}
	for _, e := range r.Enhancers() {
		if disabled != nil && disabled(e.ID()) {
			continue
		}
		if enh, ok := e.EnhanceProvider(info); ok {
			return enh, true
		}
	}
	return ProviderEnhancement{}, false
}
