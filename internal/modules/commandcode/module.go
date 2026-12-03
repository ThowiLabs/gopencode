package commandcode

import (
	"github.com/ThowiLabs/gopencode/internal/module"
)

// Module constants.
//
// WireVersion is the CLI version the /alpha/generate protocol
// was pinned against: safzanpirani/pi-commandcode-provider,
// commit 8d59a6ea4a95a452aeae433ca77e7e1c0f8c69de (main, 7
// commits), verified against CLI 0.52.1. It is sent as the
// x-command-code-version header; a stale value risks rejection.
const (
	ModuleID      = "commandcode"
	ModuleName    = "Command Code"
	WireVersion   = "0.52.1"
	TransportName = "alpha-generate"
	// APIKeyEnv is the environment variable carrying the key
	// (a user_... token from Studio, commandcode.ai/settings).
	APIKeyEnv = "COMMANDCODE_API_KEY"
	// DefaultModelID is the default model: Laguna S 2.1 free,
	// the first entry of the embedded catalog, so a fresh
	// install with no saved selection starts on it.
	DefaultModelID = "poolside/laguna-s-2.1-free"
)

// Register adds the Command Code provider module to the
// registry. A duplicate id is a programming error, caught by
// tests; there is nothing sensible to do at runtime.
func Register(reg *module.Registry) {
	_ = reg.Register(&Provider{})
}

// Provider is the Command Code provider module
// (module.ProviderModule): the embedded catalog, the
// alpha-generate transport, and the auth methods.
type Provider struct{}

func (Provider) ID() string        { return ModuleID }
func (Provider) Name() string      { return ModuleName }
func (Provider) Version() string   { return WireVersion }
func (Provider) Transport() string { return TransportName }

// Models returns the embedded catalog in catalog order (Laguna
// S 2.1 free first: it is the default model). A broken embedded
// catalog returns nothing — the provider registers with no
// models instead of the app crashing (see catalog.go).
func (Provider) Models() []module.ModelInfo {
	entries := catalogModels()
	out := make([]module.ModelInfo, 0, len(entries))
	for _, m := range entries {
		out = append(out, toModelInfo(m))
	}
	return out
}

// AuthMethods lists how the user provides the key: the env var,
// or a key pasted in /auth (phase 2). Browser login is phase 4.
func (Provider) AuthMethods() []module.AuthMethod {
	return []module.AuthMethod{
		{ID: "env", Label: "Environment variable COMMANDCODE_API_KEY", EnvVar: APIKeyEnv},
		{ID: "paste-key", Label: "Paste an API key in /auth"},
	}
}

// NewTransport builds the /alpha/generate transport for a key
// and turn. An empty key is allowed: the transport reports the
// missing key when a turn starts, like the OpenAI client does
// with no key.
func (Provider) NewTransport(apiKey string, opts module.TransportOpts) (module.ChatTransport, error) {
	return newAlphaClient(apiKey, opts), nil
}
