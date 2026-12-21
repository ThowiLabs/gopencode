package tui

import (
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// llamaWaitBudget is how long one request to a detected
// llama.cpp server may take, attempts and waits included:
// prompt processing of a giant context (huge files read into
// the prompt) can run far past the normal 5-minute first-token
// cap, and a server still loading its model refuses
// connections for minutes. Three hours is the user's cap —
// patient, not infinite. A var so tests can shrink it.
var llamaWaitBudget = 3 * time.Hour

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
// (NewTransport, with the turn's session id and the config dir,
// from which the module reads its own preferences); every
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
			if tr, err := mod.NewTransport(p.APIKey, module.TransportOpts{ConfigDir: configDir(), SessionID: sessionID, WorkingDir: m.cwd, NoRetryBackoff: m.retryBackoffOff()}); err == nil {
				return tr
			}
		}
	}
	client := openai.NewClient(p.BaseURL, p.APIKey)
	client.NoRetryBackoff = m.retryBackoffOff()
	// A detected llama.cpp server (the /props probe,
	// provider.go) gets the patient wait: up to llamaWaitBudget
	// per request, retrying any transient error. Every other
	// provider — module transports included — keeps the
	// normal timeouts and retry policy.
	if p.isLlamaCpp() {
		client.WaitBudget = llamaWaitBudget
	}
	// The provider's extraBody overlay rides on every request
	// this client sends (agent loop, subagents, compaction,
	// title generation, headless run): the merge lives in
	// openai streamOnce, so no call site sets it.
	client.ExtraBody = p.ExtraBody
	return client
}
