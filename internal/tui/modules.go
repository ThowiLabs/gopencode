package tui

import (
	"context"
	"os"
	"sort"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// Modules (internal/module + internal/modules): the compiled-in
// modules — one provider entry per enabled provider module — and
// the /modules dialog that lists and toggles them.
//
// A module provider lives in m.providers like a custom provider,
// but it is never persisted to providers.json (it is compiled in:
// saveCustomProviders skips ModuleID != "") and it is never
// editable in /auth (the module owns its auth flow). Disabling a
// module in /modules (or in settings.json modules.disabled)
// removes its provider from /models and /auth without a rebuild;
// the code stays in the binary. Removing it from the binary is
// deleting its package + its Register line in
// internal/modules/all.go (phase 5).

// ensureModuleProviders adds (or refreshes) one in-memory
// provider per enabled registered provider module: the module's
// id and name, its catalog as the model list, each model's
// context window as ModelCtx (so ContextWindowFor and the scaled
// compaction work without touching them), and the API key from
// the module's env auth method when one is set. A pasted key
// (phase 2) overrides the env key: it is kept on the entry and
// only replaced when empty.
func (m *Model) ensureModuleProviders() {
	if m.modules == nil {
		return
	}
	if m.disabledModules == nil {
		m.disabledModules = map[string]bool{}
	}
	for _, p := range m.modules.Providers() {
		if m.disabledModules[p.ID()] {
			continue
		}
		var prov *customProvider
		for i := range m.providers {
			if m.providers[i].ModuleID == p.ID() {
				prov = &m.providers[i]
				break
			}
		}
		models := p.Models()
		ids := make([]string, 0, len(models))
		ctx := map[string]int{}
		for _, info := range models {
			ids = append(ids, info.ID)
			if info.ContextWindow > 0 {
				ctx[info.ID] = info.ContextWindow
			}
		}
		apiKey := ""
		for _, auth := range p.AuthMethods() {
			if auth.EnvVar != "" {
				if k := os.Getenv(auth.EnvVar); k != "" {
					apiKey = k
					break
				}
			}
		}
		// A key pasted in /auth (modulekeys.json) wins over the
		// env var.
		if k := loadModuleKey(p.ID()); k != "" {
			apiKey = k
		}
		if prov == nil {
			m.providers = append(m.providers, customProvider{
				ID: p.ID(), Name: p.Name(), ModuleID: p.ID(),
				Transport: p.Transport(), APIKey: apiKey,
				Models: ids, ModelCtx: ctx,
			})
			continue
		}
		// Refresh the catalog on the existing entry; keep a
		// pasted key (phase 2) when one is set.
		prov.Name = p.Name()
		prov.Transport = p.Transport()
		prov.Models = ids
		prov.ModelCtx = ctx
		if prov.APIKey == "" {
			prov.APIKey = apiKey
		}
	}
	// Prune module providers whose module is gone or disabled
	// (a module removed from all.go, or disabled since the last
	// ensure): they must not linger in /models. Collect first —
	// dropping mutates m.providers, so it cannot run inside the
	// range over it.
	var stale []string
	for _, p := range m.providers {
		if p.ModuleID == "" {
			continue
		}
		if _, ok := m.modules.Provider(p.ModuleID); !ok || m.disabledModules[p.ModuleID] {
			stale = append(stale, p.ModuleID)
		}
	}
	for _, id := range stale {
		m.dropModuleProvider(id)
	}
}

// dropModuleProvider removes the in-memory provider for a
// disabled or unregistered module and repairs the selection: the
// selected model falls back to the startup model (first model of
// the first remaining provider, or none), and every session using
// the removed provider takes the same fallback.
func (m *Model) dropModuleProvider(id string) {
	for i := range m.providers {
		if m.providers[i].ModuleID == id {
			m.providers = append(m.providers[:i], m.providers[i+1:]...)
			break
		}
	}
	if m.prefs.Selected != nil && m.prefs.Selected.Provider == id {
		m.prefs.Selected = nil
		m.prefs.save()
	}
	fallback := m.resolveStartupModel()
	for i := range m.sessions {
		if k := prefsKeyForSession(m.sessions[i].model); k.Provider == id {
			m.sessions[i].model = fallback
		}
	}
}

// isModuleDisabled reports whether the module is disabled in
// settings.json (modules.disabled) or in this session.
func (m *Model) isModuleDisabled(id string) bool {
	return m.disabledModules != nil && m.disabledModules[id]
}

// setModuleDisabled disables or re-enables a module: the
// provider disappears from (or returns to) /models and /auth at
// once, without a rebuild, and the choice persists in
// settings.json.
func (m *Model) setModuleDisabled(id string, disabled bool) {
	if m.disabledModules == nil {
		m.disabledModules = map[string]bool{}
	}
	if disabled {
		m.disabledModules[id] = true
		m.dropModuleProvider(id)
	} else {
		delete(m.disabledModules, id)
		m.ensureModuleProviders()
	}
	saveDisabledModules(m.disabledModuleIDs())
}

// disabledModuleIDs is the sorted disabled-module list, for
// persistence.
func (m *Model) disabledModuleIDs() []string {
	var ids []string
	for id := range m.disabledModules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// modulesDef is the /modules list: one row per registered module
// — name, version, origin (compiled) and state — in registration
// order. Enter toggles the module (toggle-module:<id>).
func (m *Model) modulesDef() []dialogSection {
	var rows []dialogRow
	if m.modules != nil {
		for _, mod := range m.modules.All() {
			state := "enabled"
			if m.isModuleDisabled(mod.ID()) {
				state = "disabled"
			}
			rows = append(rows, dialogRow{
				label:  mod.Name(),
				detail: "v" + mod.Version() + " · compiled · " + state,
				action: "toggle-module:" + mod.ID(),
			})
		}
	}
	return []dialogSection{{rows: rows}}
}

// --- the module catalog background refresh -------------------------------
//
// Like the custom providers' /v1/models refresh (provider.go),
// but for a module provider: the module's own RefreshCatalog
// (module.CatalogRefresher) fetches the server list and filters
// the embedded catalog. The list shows at once from the embedded
// catalog; when the fetch lands, the provider entry is rebuilt
// from the refreshed catalog (ensureModuleProviders) and a model
// that vanished falls back like a custom provider's. A failure
// keeps the embedded list and the models dialog shows a note —
// the list is never wiped and nothing crashes.

// moduleCatalogRefreshMsg is the result of a background catalog
// refresh for a module provider. gen is per provider
// (m.refreshGen): a result superseded by a newer refresh is
// dropped.
type moduleCatalogRefreshMsg struct {
	gen        int
	providerID string
	err        error
}

// refreshModuleCatalogCmd fetches one module provider's catalog
// in the background (5 s timeout, like the custom refresh).
func (m *Model) refreshModuleCatalogCmd(p customProvider, gen int) tea.Cmd {
	if m.modules == nil {
		return nil
	}
	mod, ok := m.modules.Provider(p.ModuleID)
	if !ok {
		return nil
	}
	refresher, ok := mod.(module.CatalogRefresher)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), modelsRefreshTimeout)
		defer cancel()
		err := refresher.RefreshCatalog(ctx, p.APIKey)
		return moduleCatalogRefreshMsg{gen: gen, providerID: p.ID, err: err}
	}
}

// refreshModuleCatalogCmdIfStale returns a background catalog
// refresh for the module provider when its list is older than
// the TTL and no refresh is already running for it, else nil.
// Non-module providers and modules without a refresher never
// refresh here.
func (m *Model) refreshModuleCatalogCmdIfStale(p customProvider) tea.Cmd {
	if p.ModuleID == "" || m.modules == nil {
		return nil
	}
	mod, ok := m.modules.Provider(p.ModuleID)
	if !ok {
		return nil
	}
	if _, ok := mod.(module.CatalogRefresher); !ok {
		return nil
	}
	if m.refreshing == nil {
		m.refreshing = map[string]bool{}
	}
	if m.refreshGen == nil {
		m.refreshGen = map[string]int{}
	}
	if m.refreshing[p.ID] || !providerNeedsRefresh(p) {
		return nil
	}
	m.refreshing[p.ID] = true
	m.refreshGen[p.ID]++
	return m.refreshModuleCatalogCmd(p, m.refreshGen[p.ID])
}
