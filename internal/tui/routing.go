package tui

// Routing mode (plan-routing-mode §4): several named keys of the
// same provider, one active (sticky), with failover inside the
// same request when the active key fails for a per-key reason.
//
// The wrapper implements module.ChatTransport, so clientForProvider
// returning it covers the main agent, subagents, compaction and
// rewind without touching the agent loop. With one key (or Routing
// mode off) the wrapper is never built: behaviour is exactly
// today's.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// defaultKeyCooldown is how long a failed key is parked when the
// gateway sent no Retry-After (30 min, the ecosystem consensus).
// A key returns to the pool on its own when the cooldown expires.
const defaultKeyCooldown = 30 * time.Minute

// keyRouter is the per-provider routing state, shared across
// turns (it lives on the Model): the key list, which key is
// active, which keys worked in this run, and the cooldowns.
// Cooldowns and the active name persist in settings.json, so a
// restart keeps using the healthy key and keeps a failed key
// parked.
type keyRouter struct {
	providerID string
	keys       []NamedKey
	active     string
	worked     map[string]bool
	cooldowns  map[string]time.Time
}

// routerFor returns the Model's router for a provider, refreshing
// its key list and cooldowns from disk (keys may have changed in
// /keys since the last turn).
func (m *Model) routerFor(p *customProvider) *keyRouter {
	if m.routing == nil {
		m.routing = map[string]*keyRouter{}
	}
	r, ok := m.routing[p.ID]
	if !ok {
		r = &keyRouter{providerID: p.ID, worked: map[string]bool{}}
		m.routing[p.ID] = r
	}
	r.keys = p.Keys()
	// A key disabled by a failover in this run is persisted in
	// its store file, but the in-memory provider entry is not
	// rebuilt until ensureModuleProviders runs: overlay the
	// stored disabled flags so the router never re-picks it.
	for name, disabled := range loadKeysDisabled(p.ID) {
		for i := range r.keys {
			if r.keys[i].Name == name {
				r.keys[i].Disabled = disabled
			}
		}
	}
	if r.active == "" {
		r.active = p.ActiveKey().Name
	}
	r.cooldowns = map[string]time.Time{}
	for name, until := range loadRoutingCooldowns()[p.ID] {
		if time.Now().Before(until) {
			r.cooldowns[name] = until
		}
	}
	return r
}

// healthy returns the keys usable now, active first, then in
// list order: disabled keys and parked keys are skipped.
func (r *keyRouter) healthy() []NamedKey {
	var out []NamedKey
	push := func(k NamedKey) {
		if k.Disabled {
			return
		}
		if until, ok := r.cooldowns[k.Name]; ok && time.Now().Before(until) {
			return
		}
		out = append(out, k)
	}
	for _, k := range r.keys {
		if k.Name == r.active {
			push(k)
		}
	}
	for _, k := range r.keys {
		if k.Name != r.active {
			push(k)
		}
	}
	return out
}

// cooldownLeft reports how long a parked key stays parked.
func (r *keyRouter) cooldownLeft(name string) time.Duration {
	if until, ok := r.cooldowns[name]; ok {
		if d := time.Until(until); d > 0 {
			return d
		}
	}
	return 0
}

// park parks a failed key: Retry-After when the gateway sent one
// (already capped at 15 min by the classifier), else 30 min.
// The cooldown persists across restarts.
func (r *keyRouter) park(name string, retryAfter time.Duration) {
	d := retryAfter
	if d <= 0 {
		d = defaultKeyCooldown
	}
	until := time.Now().Add(d)
	if r.cooldowns == nil {
		r.cooldowns = map[string]time.Time{}
	}
	r.cooldowns[name] = until
	saveRoutingCooldown(r.providerID, name, until)
}

// setActive makes a key the sticky active one (persisted).
func (r *keyRouter) setActive(name string) {
	if r.active == name {
		return
	}
	r.active = name
	saveRoutingActive(r.providerID, name)
}

// markWorked records that a key served a request in this run: a
// later auth failure on it is treated as "paused", not "wrong
// key" (applied default for open decision 1).
func (r *keyRouter) markWorked(name string) {
	if r.worked == nil {
		r.worked = map[string]bool{}
	}
	r.worked[name] = true
}

// routingEnabled reports the /settings Session → Routing mode
// row (default off).
func (m *Model) routingEnabled() bool {
	for _, s := range m.settings {
		if s.section == "Session" && s.title == "Routing mode" {
			return s.idx < len(s.values) && s.values[s.idx] == "on"
		}
	}
	return false
}

// triedKey is one key a failed request attempted, for the
// all-keys-failed message (§4.4).
type triedKey struct {
	name  string
	class openai.ErrorClass
}

// routingTransport wraps a per-key transport builder: each
// attempt builds the inner transport with one key, and a
// per-key failure retries the whole request with the next
// healthy key before returning an error.
type routingTransport struct {
	router *keyRouter
	build  func(key string) (module.ChatTransport, error)
	// onSwitch is called on a failover (agent.go installs it to
	// show the transient notice line in the chat).
	onSwitch func(from, to, reason string)
	// Hooks the agent loop installs, re-applied to every inner
	// transport built (a switch rebuilds it).
	onRetry          func(openai.RetryEvent)
	onReasoning      func(string)
	onToolCallUpdate func(openai.ToolCallUpdateEvent)
}

func (t *routingTransport) SetOnRetry(fn func(openai.RetryEvent)) { t.onRetry = fn }
func (t *routingTransport) SetOnReasoning(fn func(string))        { t.onReasoning = fn }
func (t *routingTransport) SetOnToolCallUpdate(fn func(openai.ToolCallUpdateEvent)) {
	t.onToolCallUpdate = fn
}

// inner builds the transport for one key with the stored hooks.
func (t *routingTransport) inner(key string) (module.ChatTransport, error) {
	tr, err := t.build(key)
	if err != nil {
		return nil, err
	}
	if t.onRetry != nil {
		tr.SetOnRetry(t.onRetry)
	}
	if t.onReasoning != nil {
		tr.SetOnReasoning(t.onReasoning)
	}
	if t.onToolCallUpdate != nil {
		tr.SetOnToolCallUpdate(t.onToolCallUpdate)
	}
	return tr, nil
}

// isPlanCode reports whether the failure is a plan problem
// (the model is not in the Go plan, or the plan needs an
// upgrade): never a key problem, never a failover (§4.1).
func isPlanCode(err error) bool {
	var pe *openai.ProviderError
	if !errors.As(err, &pe) {
		return false
	}
	text := strings.ToLower(pe.Message + "\n" + pe.Body)
	return strings.Contains(text, "model_not_in_plan") ||
		strings.Contains(text, "upgrade_required")
}

// failoverReason is the human reason a key was abandoned, for the
// switch notice and the all-failed message.
func failoverReason(class openai.ErrorClass) string {
	switch class {
	case openai.ClassQuota:
		return "out of credits"
	case openai.ClassRateLimit:
		return "rate-limited"
	case openai.ClassAuth:
		return "paused"
	default:
		return string(class)
	}
}

// attempt runs one streaming call with failover across the
// healthy keys. Each key is tried at most once per request.
func (t *routingTransport) attempt(ctx context.Context, req openai.ChatRequest, onDelta func(string), onToolCall func(openai.ToolCallEvent), withTools bool) (openai.Response, error) {
	var tried []triedKey
	var lastErr error
	for {
		healthy := t.router.healthy()
		var next *NamedKey
		for i := range healthy {
			seen := false
			for _, tr := range tried {
				if tr.name == healthy[i].Name {
					seen = true
					break
				}
			}
			if !seen {
				next = &healthy[i]
				break
			}
		}
		if next == nil {
			return openai.Response{}, allKeysFailedError(tried, lastErr)
		}
		key := *next
		inner, err := t.inner(key.Key)
		if err != nil {
			return openai.Response{}, err
		}
		var resp openai.Response
		if withTools {
			resp, err = inner.ChatCompletionStreamWithToolCalls(ctx, req, onDelta, onToolCall)
		} else {
			resp, err = inner.ChatCompletionStream(ctx, req, onDelta)
		}
		if err == nil {
			// The key served: it is the sticky active one
			// from now on, and a later auth failure on it
			// means "paused", not "wrong key".
			t.router.markWorked(key.Name)
			t.router.setActive(key.Name)
			return resp, nil
		}
		lastErr = err
		var pe *openai.ProviderError
		if !errors.As(err, &pe) || isPlanCode(err) {
			// Not a classified provider failure, or a plan
			// problem: the key is not at fault.
			return openai.Response{}, err
		}
		switch pe.Class {
		case openai.ClassQuota, openai.ClassRateLimit:
			// Quota switches at once; a rate limit reaches
			// here only after the inner transport exhausted
			// its own retries on this key (§4.1).
			tried = append(tried, triedKey{key.Name, pe.Class})
			t.router.park(key.Name, pe.RetryAfter)
			t.notifySwitch(key.Name, pe.Class)
		case openai.ClassAuth:
			// No rotation by default: a wrong key must not
			// burn the others. Except a key that worked
			// before in this run: it is assumed paused, so
			// it is disabled and the next key takes over.
			if !t.router.worked[key.Name] {
				return openai.Response{}, err
			}
			tried = append(tried, triedKey{key.Name, pe.Class})
			t.disableKey(key.Name)
			t.notifySwitch(key.Name, pe.Class)
		default:
			// Overloaded, network, unknown, overflow,
			// content filter, invalid request: the request
			// (or the provider), not the key.
			return openai.Response{}, err
		}
	}
}

// notifySwitch tells the UI a key was abandoned for another one.
// The notice names the next healthy key when there is one; when
// none is left the all-failed error carries the news instead.
func (t *routingTransport) notifySwitch(from string, class openai.ErrorClass) {
	if t.onSwitch == nil {
		return
	}
	next := ""
	for _, k := range t.router.healthy() {
		if k.Name != from {
			next = k.Name
			break
		}
	}
	if next == "" {
		return
	}
	t.onSwitch(from, next, failoverReason(class))
}

// disableKey marks a key disabled (persisted in the key list, so
// it stays disabled across restarts until re-enabled in /keys).
// The router's snapshot is updated too.
func (t *routingTransport) disableKey(name string) {
	for i := range t.router.keys {
		if t.router.keys[i].Name == name {
			t.router.keys[i].Disabled = true
		}
	}
	// Persist through the provider entry when the caller can
	// reach it: the router only knows the id, so the disable is
	// written to the module/custom store by key name below.
	disableKeyInStore(t.router.providerID, name)
}

// allKeysFailedError is the turn-ending error when every key
// failed (§4.4): it lists the tried keys by name and reason.
func allKeysFailedError(tried []triedKey, lastErr error) error {
	if len(tried) == 0 {
		if lastErr != nil {
			return lastErr
		}
		return fmt.Errorf("no healthy keys available")
	}
	parts := make([]string, 0, len(tried))
	for _, tr := range tried {
		parts = append(parts, tr.name+" ("+failoverReason(tr.class)+")")
	}
	msg := fmt.Sprintf("All %d keys failed: %s", len(tried), strings.Join(parts, ", "))
	if lastErr != nil {
		return fmt.Errorf("%s: %w", msg, lastErr)
	}
	return fmt.Errorf("%s", msg)
}

func (t *routingTransport) ChatCompletionStream(ctx context.Context, req openai.ChatRequest, onDelta func(string)) (openai.Response, error) {
	return t.attempt(ctx, req, onDelta, nil, false)
}

func (t *routingTransport) ChatCompletionStreamWithToolCalls(ctx context.Context, req openai.ChatRequest, onDelta func(string), onToolCall func(openai.ToolCallEvent)) (openai.Response, error) {
	return t.attempt(ctx, req, onDelta, onToolCall, true)
}

// loadKeysDisabled reads the stored disabled flags for one
// provider, from either key store.
func loadKeysDisabled(providerID string) map[string]bool {
	out := map[string]bool{}
	for _, k := range loadModuleKeysList()[providerID] {
		out[k.Name] = k.Disabled
	}
	for _, p := range loadCustomProviders() {
		if p.ID != providerID {
			continue
		}
		for _, k := range p.APIKeys {
			out[k.Name] = k.Disabled
		}
	}
	return out
}

// disableKeyInStore marks one key disabled in its store file
// (modulekeys.json or providers.json), by provider id and key
// name. A missing entry is a no-op.
func disableKeyInStore(providerID, name string) {
	keys := loadModuleKeysList()
	if list, ok := keys[providerID]; ok {
		for i := range list {
			if list[i].Name == name && !list[i].Disabled {
				list[i].Disabled = true
				keys[providerID] = list
				saveModuleKeysList(providerID, list)
				return
			}
		}
	}
	// A custom provider: load, disable, save.
	providers := loadCustomProviders()
	for i := range providers {
		if providers[i].ID != providerID {
			continue
		}
		changed := false
		for j := range providers[i].APIKeys {
			if providers[i].APIKeys[j].Name == name && !providers[i].APIKeys[j].Disabled {
				providers[i].APIKeys[j].Disabled = true
				changed = true
			}
		}
		if changed {
			saveCustomProviders(providers)
		}
		return
	}
}
