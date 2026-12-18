package module

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ModelInfo describes one model a provider module offers: its id
// as the user picks it (the part after "provider/"), its display
// name, and its token limits. The limits feed the same machinery
// the custom providers use: ContextWindowFor for the compaction
// thresholds and OutputLimit for the per-turn output cap.
type ModelInfo struct {
	ID   string // e.g. "deepseek/deepseek-v4-pro"
	Name string // display name; ID when empty
	// ContextWindow is the model's context window in tokens
	// (0 = unknown: the caller falls back to the opencode-sized
	// defaults).
	ContextWindow int
	// MaxOutput is the model's output limit in tokens
	// (0 = unknown).
	MaxOutput int
	// ToolCall reports whether the model supports tool calls.
	ToolCall bool
	// Reasoning reports whether the model exposes reasoning.
	Reasoning bool
	// ReasoningEfforts are the selectable reasoning variants
	// ("low", "medium", "high", "xhigh", "max"); empty when the
	// model has no selectable effort.
	ReasoningEfforts []string
	// Free reports whether the model costs nothing on the
	// provider's free tier.
	Free bool
}

// AuthMethod is one way to authenticate a provider module: an
// environment variable, a pasted key, or (phase 4) a browser login.
type AuthMethod struct {
	ID    string // "env", "paste-key", "browser"
	Label string // shown in /auth
	// EnvVar is the environment variable carrying the key, for
	// the "env" method ("" otherwise). The core reads it at
	// startup so a module provider works with no saved key.
	EnvVar string
}

// TransportOpts are the per-turn options a module transport is
// built with.
type TransportOpts struct {
	// ConfigDir is ~/.gopencode: a provider module that owns
	// preferences (SettingsModule) reads its own settings.json
	// key from there when building a transport, instead of the
	// TUI passing module-specific values through. "" means the
	// caller did not provide one (tests): the ZDR and
	// ReasoningEffort fields below then stand as given.
	ConfigDir string
	// SessionID is the session the turn belongs to: transports
	// that need a per-session id (CommandCode's x-session-id
	// header) take it from here instead of minting one per
	// request.
	SessionID string
	// WorkingDir is the session's working directory: transports
	// whose envelope carries one (CommandCode's config) take it
	// from here. "" means the process working directory.
	WorkingDir string
	// ZDR asks for zero data retention where the transport
	// supports it (CommandCode's x-cmd-zdr header).
	ZDR bool
	// ReasoningEffort is the requested reasoning depth
	// ("low", "medium", "high", "xhigh", "max"); "" means the
	// provider's default. A transport sends it only when the
	// model declares that tier.
	ReasoningEffort string
	// NoRetryBackoff disables the progressive retry backoff
	// where the transport supports it (CommandCode's
	// alphaRetryDelay): retries happen at once, with no wait,
	// Retry-After ignored. False keeps the backoff.
	NoRetryBackoff bool
}

// Module is the smallest unit the registry knows: every
// compiled-in module implements it. A module is one
// self-contained Go package (internal/modules/<name>) that
// registers itself through Register — never through init() —
// and never imports internal/tui.
type Module interface {
	// ID is the module's stable id ("commandcode"): the
	// provider id in model keys and the settings.json
	// modules.disabled entry.
	ID() string
	// Name is the display name ("Command Code").
	Name() string
	// Version is the module's version (the wire version it
	// speaks, e.g. the CLI version the protocol was pinned
	// against).
	Version() string
}

// ProviderModule is a module that offers chat models: it lists
// them, builds a transport for a key, and names its auth methods.
type ProviderModule interface {
	Module
	// Models lists the module's models (the embedded catalog).
	Models() []ModelInfo
	// Transport names the wire the module's transport speaks
	// ("alpha-generate" for CommandCode): stored on the provider
	// entry and shown in /modules.
	Transport() string
	// NewTransport builds the module's ChatTransport for this
	// key and turn. An empty key is allowed: the transport
	// reports the missing key when a turn starts, like the
	// OpenAI client does with no key.
	NewTransport(apiKey string, opts TransportOpts) (ChatTransport, error)
	// AuthMethods lists how the user can provide the key.
	AuthMethods() []AuthMethod
}

// UsageFetcher is implemented by provider modules that can
// report plan and credit usage (CommandCode's
// /alpha/billing/credits + /alpha/billing/subscriptions +
// /alpha/usage/summary): FetchUsage returns the aggregated view
// for /modules, or an error when the credits read itself fails
// (losing the credits read loses the answer; a failed
// subscriptions or summary read is recorded on the Usage
// instead of failing it).
type UsageFetcher interface {
	FetchUsage(ctx context.Context, apiKey string) (*Usage, error)
}

// Usage is the aggregated plan/credit view one FetchUsage
// returns: the plan and billing period when a subscription was
// read, the credit balances, the 5-hour and weekly windows when
// limited, and the period spend when the usage summary was read.
// A zero value means "not reported" (absent is not zero: a
// monthly row the grant table cannot size is shown without a
// denominator, and a pool the summary did not report is not
// drawn at all).
type Usage struct {
	// Account is the org login or user name, when whoami knew it.
	Account string
	// PlanID is the subscription's plan id ("individual-go").
	PlanID string
	// PlanName is the display name ("Go"); "" when unknown.
	PlanName string
	// PlanGrant is the plan's monthly credit grant in USD
	// (0 when the plan cannot be sized: the monthly row is
	// then an estimate-free remainder).
	PlanGrant float64
	// Status is the subscription status ("active").
	Status string
	// PeriodStart/PeriodEnd bound the billing period.
	PeriodStart time.Time
	PeriodEnd   time.Time
	// MonthlyRemaining / PurchasedRemaining / FreeRemaining are
	// the credit balances in USD.
	MonthlyRemaining   float64
	PurchasedRemaining float64
	FreeRemaining      float64
	// WindowsLimited reports whether the 5-hour/weekly caps apply.
	WindowsLimited bool
	FiveHourUsed   float64
	FiveHourCap    float64
	FiveHourReset  time.Time
	WeeklyUsed     float64
	WeeklyCap      float64
	WeeklyReset    time.Time
	// Spent is the period spend in USD (SpentKnown when the
	// summary was read); Requests is the period request count.
	Spent      float64
	SpentKnown bool
	Requests   int64
	// PoolUsedPct is the off-plan pool usage percent
	// (0-100, PoolKnown when both halves were reported).
	PoolUsedPct float64
	PoolKnown   bool
	// SubscriptionsErr / SummaryErr record a failed optional
	// read ("" when the read succeeded or was skipped for want
	// of a period start).
	SubscriptionsErr string
	SummaryErr       string
}

// KeyVerifier is implemented by provider modules that can verify
// a key (CommandCode's GET /alpha/whoami): the browser login
// validates the key Studio issued before saving it.
type KeyVerifier interface {
	VerifyKey(ctx context.Context, apiKey string) error
}

// BrowserLoginAttempt is one Studio browser-login attempt: the
// local callback server is already bound (bind before showing
// the URL), URL is the Studio authorize page, Wait blocks for
// the key Studio posts back, and Close cancels it.
type BrowserLoginAttempt interface {
	URL() string
	Wait(ctx context.Context) (string, error)
	Close() error
}

// BrowserLoginStarter is implemented by provider modules that
// support Studio browser login (CommandCode).
type BrowserLoginStarter interface {
	StartBrowserLogin() (BrowserLoginAttempt, error)
}

// CatalogRefresher is implemented by provider modules whose
// catalog can be refreshed from the server (CommandCode's GET
// /provider/v1/models): RefreshCatalog filters the embedded
// catalog to the ids the server returns and applies the
// server's limits, and never empties the list on a failure —
// the embedded catalog stands until a refresh succeeds.
type CatalogRefresher interface {
	RefreshCatalog(ctx context.Context, apiKey string) error
}

// Registry is the explicit list of compiled-in modules: one
// Register call per module, in internal/modules/all.go. There is
// no dynamic loading — deleting a module is deleting its package
// and its Register line, and the binary no longer contains it.
type Registry struct {
	modules []Module
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{} }

// Register adds a module. A nil module, an empty id or a
// duplicate id is a programming error (the module list is
// compile-time) and is rejected: a broken module must never
// silently replace a working one, and the app must never start
// with two providers answering for the same id. A command module
// is held to the same standard: command names must be usable
// slash names (no slash, no spaces) and unique across modules,
// so dispatch can never be ambiguous; a tool provider's tool
// names likewise.
func (r *Registry) Register(m Module) error {
	if m == nil {
		return fmt.Errorf("module: cannot register a nil module")
	}
	if m.ID() == "" {
		return fmt.Errorf("module: cannot register a module with an empty id")
	}
	for _, have := range r.modules {
		if have.ID() == m.ID() {
			return fmt.Errorf("module: duplicate module id %q", m.ID())
		}
	}
	if cm, ok := m.(CommandModule); ok {
		seen := map[string]bool{}
		for _, have := range r.modules {
			if other, ok := have.(CommandModule); ok {
				for _, cmd := range other.Commands() {
					seen[cmd.Name] = true
				}
			}
		}
		for _, cmd := range cm.Commands() {
			if cmd.Name == "" || strings.ContainsAny(cmd.Name, "/ \t") {
				return fmt.Errorf("module: %q contributes an invalid command name %q", m.ID(), cmd.Name)
			}
			if seen[cmd.Name] {
				return fmt.Errorf("module: duplicate command name %q", cmd.Name)
			}
			seen[cmd.Name] = true
		}
	}
	if tp, ok := m.(ToolProviderModule); ok {
		seen := map[string]bool{}
		for _, have := range r.modules {
			if other, ok := have.(ToolProviderModule); ok {
				for _, tool := range other.Tools() {
					seen[tool.Name] = true
				}
			}
		}
		for _, tool := range tp.Tools() {
			if tool.Name == "" || strings.ContainsAny(tool.Name, "/ \t") {
				return fmt.Errorf("module: %q contributes an invalid tool name %q", m.ID(), tool.Name)
			}
			if seen[tool.Name] {
				return fmt.Errorf("module: duplicate tool name %q", tool.Name)
			}
			seen[tool.Name] = true
		}
	}
	r.modules = append(r.modules, m)
	return nil
}

// All returns the registered modules in registration order.
func (r *Registry) All() []Module {
	out := make([]Module, len(r.modules))
	copy(out, r.modules)
	return out
}

// Providers returns the registered modules that offer chat
// models, in registration order.
func (r *Registry) Providers() []ProviderModule {
	var out []ProviderModule
	for _, m := range r.modules {
		if p, ok := m.(ProviderModule); ok {
			out = append(out, p)
		}
	}
	return out
}

// Provider returns the provider module with this id, or false
// when no registered module provides it.
func (r *Registry) Provider(id string) (ProviderModule, bool) {
	for _, p := range r.Providers() {
		if p.ID() == id {
			return p, true
		}
	}
	return nil, false
}

// Module returns the registered module with this id, whatever
// kind it is, or false when no module has it. Toggling and
// status work for every module, not only providers.
func (r *Registry) Module(id string) (Module, bool) {
	for _, m := range r.modules {
		if m.ID() == id {
			return m, true
		}
	}
	return nil, false
}

// CommandModules returns the registered modules that contribute
// slash commands, in registration order.
func (r *Registry) CommandModules() []CommandModule {
	var out []CommandModule
	for _, m := range r.modules {
		if cm, ok := m.(CommandModule); ok {
			out = append(out, cm)
		}
	}
	return out
}

// ServerModules returns the registered modules that run a
// server, in registration order.
func (r *Registry) ServerModules() []ServerModule {
	var out []ServerModule
	for _, m := range r.modules {
		if sm, ok := m.(ServerModule); ok {
			out = append(out, sm)
		}
	}
	return out
}

// ToolProviders returns the registered modules that offer
// tools to connected clients, in registration order. The host
// collects their definitions and dispatches calls to the owner,
// so a serving module never imports a providing one.
func (r *Registry) ToolProviders() []ToolProviderModule {
	var out []ToolProviderModule
	for _, m := range r.modules {
		if tp, ok := m.(ToolProviderModule); ok {
			out = append(out, tp)
		}
	}
	return out
}

// ClosableModules returns the registered modules holding live
// non-server resources, in registration order. The TUI closes
// them on disable and on quit.
func (r *Registry) ClosableModules() []ClosableModule {
	var out []ClosableModule
	for _, m := range r.modules {
		if cm, ok := m.(ClosableModule); ok {
			out = append(out, cm)
		}
	}
	return out
}
