package commandcode

import (
	"context"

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
	// DefaultModelID is the default model: Beam 1.0 Contributor
	// free, the first entry of the embedded catalog — the best
	// free model on the Go plan (1M context, reasoning for
	// code/agentic work), so a fresh install with no saved
	// selection starts on it. It replaces Laguna S 2.1 free,
	// whose free tier ended 2026-11-04 ("No longer served /
	// free tier has ended").
	DefaultModelID = "reflection/beam-contributor:free"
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

// Provider implements the module interfaces it offers.
var (
	_ module.ProviderModule      = Provider{}
	_ module.CatalogRefresher    = Provider{}
	_ module.UsageFetcher        = Provider{}
	_ module.BrowserLoginStarter = Provider{}
	_ module.KeyVerifier         = Provider{}
)

func (Provider) ID() string        { return ModuleID }
func (Provider) Name() string      { return ModuleName }
func (Provider) Version() string   { return WireVersion }
func (Provider) Transport() string { return TransportName }

// Models returns the embedded catalog in catalog order (Beam
// 1.0 Contributor free first: it is the default model). A broken
// embedded catalog returns nothing — the provider registers with
// no models instead of the app crashing (see catalog.go).
func (Provider) Models() []module.ModelInfo {
	entries := catalogModels()
	out := make([]module.ModelInfo, 0, len(entries))
	for _, m := range entries {
		out = append(out, toModelInfo(m))
	}
	return out
}

// AuthMethods lists how the user provides the key: the env var,
// a key pasted in /auth (phase 2), or the Studio browser login
// (phase 4).
func (Provider) AuthMethods() []module.AuthMethod {
	return []module.AuthMethod{
		{ID: "env", Label: "Environment variable COMMANDCODE_API_KEY", EnvVar: APIKeyEnv},
		{ID: "paste-key", Label: "Paste an API key in /auth"},
		{ID: "browser", Label: "Login with browser"},
	}
}

// NewTransport builds the /alpha/generate transport for a key
// and turn. An empty key is allowed: the transport reports the
// missing key when a turn starts, like the OpenAI client does
// with no key.
func (Provider) NewTransport(apiKey string, opts module.TransportOpts) (module.ChatTransport, error) {
	return newAlphaClient(apiKey, opts), nil
}

// RefreshCatalog implements module.CatalogRefresher: it fetches
// GET /provider/v1/models with the key and applies the list to
// the catalog (refresh.go). A failure leaves the embedded
// catalog untouched; the caller reports it instead of emptying
// the list.
func (Provider) RefreshCatalog(ctx context.Context, apiKey string) error {
	client := newAlphaClient(apiKey, module.TransportOpts{})
	models, err := client.FetchModels(ctx)
	if err != nil {
		return err
	}
	RefreshCatalog(models)
	return nil
}

// FetchUsage implements module.UsageFetcher: it reads the usage
// overlay (billing.go) with the key.
func (Provider) FetchUsage(ctx context.Context, apiKey string) (*module.Usage, error) {
	client := newAlphaClient(apiKey, module.TransportOpts{})
	return client.FetchUsage(ctx)
}

// StartBrowserLogin implements module.BrowserLoginStarter: it
// binds the one-shot Studio callback server (login.go).
func (Provider) StartBrowserLogin() (module.BrowserLoginAttempt, error) {
	return StartBrowserLogin()
}

// VerifyKey implements module.KeyVerifier: it checks the key
// with GET /alpha/whoami.
func (Provider) VerifyKey(ctx context.Context, apiKey string) error {
	client := newAlphaClient(apiKey, module.TransportOpts{})
	_, err := client.Whoami(ctx)
	return err
}
