package tui

import (
	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// clientForProvider builds the chat transport for a turn on this
// provider. A module provider's transport comes from its module
// (NewTransport, with the turn's session id and the Command Code
// options — ZDR and the reasoning effort — when it is one); every
// other provider speaks the OpenAI-compatible wire, so it gets
// openai.NewClient. A module provider whose module is missing
// (unregistered since the entry was built) falls back to the
// OpenAI client: the request then fails loudly at the endpoint
// instead of the turn crashing with a nil transport.
func (m *Model) clientForProvider(p *customProvider, sessionID string) module.ChatTransport {
	if p.ModuleID != "" && m.modules != nil {
		if mod, ok := m.modules.Provider(p.ModuleID); ok {
			if tr, err := mod.NewTransport(p.APIKey, module.TransportOpts{SessionID: sessionID, WorkingDir: m.cwd, ZDR: m.ccZDR, ReasoningEffort: m.ccEffort}); err == nil {
				return tr
			}
		}
	}
	return openai.NewClient(p.BaseURL, p.APIKey)
}
