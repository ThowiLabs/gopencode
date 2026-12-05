package tui

import (
	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// retryBackoffOff reports the base /settings Session → Retry
// backoff row (dialog.go): "off" retries a failed request at
// once, with no wait — the progressive backoff is disabled.
// Anything else, including the default "on", keeps the backoff.
func (m *Model) retryBackoffOff() bool {
	for _, s := range m.settings {
		if s.section == "Session" && s.title == "Retry backoff" {
			return s.idx < len(s.values) && s.values[s.idx] == "off"
		}
	}
	return false
}

// buildTransportForKey builds the chat transport for one key of
// a provider: a module provider's transport comes from its module
// (NewTransport, with the turn's session id and the Command Code
// options); every other provider speaks the OpenAI-compatible
// wire, so it gets openai.NewClient. A module provider whose
// module is missing falls back to the OpenAI client: the request
// then fails loudly at the endpoint instead of the turn crashing
// with a nil transport.
//
// Both transports carry the Retry backoff setting: with it off,
// a failed request is retried at once, with no wait — the same
// single option covers the main agent, subagents, compaction
// and rewind, which all build their transport here.
func (m *Model) buildTransportForKey(p *customProvider, key, sessionID string) module.ChatTransport {
	if p.ModuleID != "" && m.modules != nil {
		if mod, ok := m.modules.Provider(p.ModuleID); ok {
			if tr, err := mod.NewTransport(key, module.TransportOpts{SessionID: sessionID, WorkingDir: m.cwd, ZDR: m.ccZDR, ReasoningEffort: m.ccEffort, NoRetryBackoff: m.retryBackoffOff()}); err == nil {
				return tr
			}
		}
	}
	client := openai.NewClient(p.BaseURL, key)
	client.NoRetryBackoff = m.retryBackoffOff()
	return client
}

// clientForProvider builds the chat transport for a turn on this
// provider. With more than one key and Routing mode on, the
// routing wrapper is returned: one sticky active key serves
// until it fails for a per-key reason, then the same request
// retries with the next healthy key (routing.go). With one key
// — or Routing mode off — the direct transport for the active
// key is returned, exactly as before.
func (m *Model) clientForProvider(p *customProvider, sessionID string) module.ChatTransport {
	if len(p.Keys()) > 1 && m.routingEnabled() {
		router := m.routerFor(p)
		prov := p
		return &routingTransport{
			router: router,
			build: func(key string) (module.ChatTransport, error) {
				return m.buildTransportForKey(prov, key, sessionID), nil
			},
		}
	}
	return m.buildTransportForKey(p, p.ActiveKey().Key, sessionID)
}
