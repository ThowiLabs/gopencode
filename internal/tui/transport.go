package tui

import (
	"encoding/json"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// enhancementFor asks the registered provider-enhancer modules
// (the llama.cpp module today) how to shape a turn on this
// provider: patient wait, default body keys, exact token
// counting, server health. A module provider, a disabled
// enhancer or an undetected endpoint gets no shaping — the
// turn runs exactly as a plain OpenAI-compatible provider.
func (m *Model) enhancementFor(p *customProvider, sessionID string) (module.ProviderEnhancement, bool) {
	if p.ModuleID != "" || m.modules == nil {
		return module.ProviderEnhancement{}, false
	}
	return m.modules.EnhanceProvider(module.ProviderEnhanceInfo{
		BaseURL:   p.BaseURL,
		APIKey:    p.APIKey,
		SessionID: sessionID,
		Detected:  p.LlamaCpp,
		ServerCtx: p.ServerCtx,
	}, m.isModuleDisabled)
}

// wireWebSearch gives the executor the registered search
// module (the multi-engine websearch module when compiled in
// and enabled) plus the configured custom providers, so it can
// prefer a FreeLLMAPI/gollm relay with no extra configuration.
// No module or a disabled one leaves the executor's fields
// nil: the core's built-in Tavily/Exa handler answers.
func (m *Model) wireWebSearch(exec *realToolExecutor) {
	if m.modules == nil {
		return
	}
	exec.searchModule = m.modules.SearchModule(m.isModuleDisabled)
	if exec.searchModule == nil {
		return
	}
	exec.searchConfigDir = configDir()
	for _, p := range m.providers {
		if p.ModuleID != "" {
			continue
		}
		exec.searchProviders = append(exec.searchProviders, module.ProviderEndpoint{
			ID: p.ID, Name: p.Name, BaseURL: p.BaseURL, APIKey: p.APIKey,
		})
	}
}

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
	// A detected endpoint an enhancer module recognizes (a
	// llama.cpp server) gets its shaping: the patient wait
	// budget and default body keys. Every other provider —
	// module transports included — keeps the normal timeouts
	// and retry policy.
	extra := p.ExtraBody
	if enh, ok := m.enhancementFor(p, sessionID); ok {
		client.WaitBudget = enh.WaitBudget
		if len(enh.DefaultBody) > 0 {
			// Default keys ride UNDER the user's extraBody
			// overlay: a key the user set always wins.
			merged := make(map[string]json.RawMessage, len(enh.DefaultBody)+len(extra))
			for k, v := range enh.DefaultBody {
				merged[k] = v
			}
			for k, v := range extra {
				merged[k] = v
			}
			extra = merged
		}
	}
	// The provider's extraBody overlay rides on every request
	// this client sends (agent loop, subagents, compaction,
	// title generation, headless run): the merge lives in
	// openai streamOnce, so no call site sets it.
	client.ExtraBody = extra
	return client
}
