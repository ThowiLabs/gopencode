package tui

import (
	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// clientForProvider builds the chat transport for a turn on this
// provider. Phase 0: every provider speaks the OpenAI-compatible
// wire, so this is always openai.NewClient. Phase 1 wires module
// providers here: when p carries a ModuleID, the transport comes
// from that module's registry entry instead.
//
// sessionID is the session the turn belongs to: transports that
// need a per-session id (CommandCode's x-session-id header) take
// it from here instead of minting one per request.
func (m *Model) clientForProvider(p *customProvider, sessionID string) module.ChatTransport {
	return openai.NewClient(p.BaseURL, p.APIKey)
}
