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

// clientForProvider builds the chat transport for a turn on this
// provider. A module provider's transport comes from its module
// (NewTransport, with the turn's session id and the Command Code
// options — ZDR and the reasoning effort — when it is one); every
// other provider speaks the OpenAI-compatible wire, so it gets
// openai.NewClient. A module provider whose module is missing
// (unregistered since the entry was built) falls back to the
// OpenAI client: the request then fails loudly at the endpoint
// instead of the turn crashing with a nil transport.
//
// Both transports carry the Retry backoff setting: with it off,
// a failed request is retried at once, with no wait — the same
// single option covers the main agent, subagents, compaction
// and rewind, which all build their transport here.
func (m *Model) clientForProvider(p *customProvider, sessionID string) module.ChatTransport {
	if p.ModuleID != "" && m.modules != nil {
		if mod, ok := m.modules.Provider(p.ModuleID); ok {
			if tr, err := mod.NewTransport(p.APIKey, module.TransportOpts{SessionID: sessionID, WorkingDir: m.cwd, ZDR: m.ccZDR, ReasoningEffort: m.ccEffort, NoRetryBackoff: m.retryBackoffOff()}); err == nil {
				return tr
			}
		}
	}
	client := openai.NewClient(p.BaseURL, p.APIKey)
	client.NoRetryBackoff = m.retryBackoffOff()
	// The provider's extraBody overlay rides on every request
	// this client sends (agent loop, subagents, compaction,
	// title generation, headless run): the merge lives in
	// openai streamOnce, so no call site sets it.
	client.ExtraBody = p.ExtraBody
	return client
}
