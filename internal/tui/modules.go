package tui

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// dialogModuleUsage is the /modules usage view (like dialogCredits
// above 100: a gopencode-only addition that does not renumber the
// ocd-cloned kinds). It is a text dialog in the style of the help
// dialog: title, body lines, "ok enter" footer. Esc/Enter close
// it through the generic list-dialog keys (no selectable rows).
const dialogModuleUsage dialogKind = 101

// moduleUsageView is the state of the /modules usage dialog: the
// module it is showing, the fetch in flight, and the body lines
// (or the fetch error) once it lands.
type moduleUsageView struct {
	moduleID   string
	moduleName string
	loading    bool
	err        string
	lines      []string
}

// moduleUsageTimeout bounds one usage fetch: four reads (whoami,
// credits + subscriptions, summary), so longer than a single
// refresh.
const moduleUsageTimeout = 15 * time.Second

// Modules (internal/module + internal/modules): the compiled-in
// modules — one provider entry per enabled provider module — and
// the /modules dialog that lists them (Enter: usage for a provider
// module that reports it, ctrl+t: toggle) and the usage view.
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
// settings.json. Disabling a server module also stops its
// server and cancels its remote tasks; disabling a closable
// module closes its live resources (the tunnels module stops
// every tunnel, keeping the saved configs). Either way its
// slash commands leave the popup and dispatch (module_host.go),
// and its module tools leave the clients' tools/list (the host's
// synced disabled mirror).
func (m *Model) setModuleDisabled(id string, disabled bool) {
	if m.disabledModules == nil {
		m.disabledModules = map[string]bool{}
	}
	if disabled {
		m.disabledModules[id] = true
		m.dropModuleProvider(id)
		if m.modules != nil {
			if mod, ok := m.modules.Module(id); ok {
				if sm, ok := mod.(module.ServerModule); ok && sm.Status().Running {
					m.queueModuleCmd(m.cancelAllModuleTasks(true))
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					err := sm.Stop(ctx)
					cancel()
					delete(m.serverStatuses, id)
					if err != nil && len(m.sessions) > 0 {
						m.append(Message{Role: "system", Body: mod.Name() + " could not stop: " + err.Error()})
					}
				}
				if cm, ok := mod.(module.ClosableModule); ok {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					err := cm.Close(ctx)
					cancel()
					delete(m.moduleStrips, id)
					if err != nil && len(m.sessions) > 0 {
						m.append(Message{Role: "system", Body: mod.Name() + " could not stop: " + err.Error()})
					}
				}
			}
		}
		m.resize()
	} else {
		delete(m.disabledModules, id)
		m.ensureModuleProviders()
	}
	m.syncDisabledModules()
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
// order. A server module's row also carries its live state
// (running/idle/stopped). Enter opens the usage view for a
// provider module that reports one, the status view for a server
// module (moduleRowAction); ctrl+t toggles any module.
func (m *Model) modulesDef() []dialogSection {
	var rows []dialogRow
	if m.modules != nil {
		for _, mod := range m.modules.All() {
			state := "enabled"
			if m.isModuleDisabled(mod.ID()) {
				state = "disabled"
			}
			detail := "v" + mod.Version() + " · compiled · " + state
			if sm, ok := mod.(module.ServerModule); ok {
				st := m.effectiveServerStatus(sm.Status())
				switch {
				case !st.Running:
					detail += " · stopped"
				case st.Idle:
					detail += " · idle"
				default:
					detail += " · running"
				}
			}
			rows = append(rows, dialogRow{
				label:  mod.Name(),
				detail: detail,
				action: moduleRowAction(mod),
			})
		}
	}
	return []dialogSection{{rows: rows}}
}

// moduleRowAction is the /modules row's Enter action: a provider
// module with a usage fetcher opens its usage view; a server
// module opens its status view; any other module toggles (there
// is nothing else to show for it).
func moduleRowAction(mod module.Module) string {
	if _, ok := mod.(module.ProviderModule); ok {
		if _, ok := mod.(module.UsageFetcher); ok {
			return "module-usage:" + mod.ID()
		}
	}
	if _, ok := mod.(module.ServerModule); ok {
		return "module-status:" + mod.ID()
	}
	return "toggle-module:" + mod.ID()
}

// selectedModuleID returns the module id of the selected row in
// the /modules dialog, for the ctrl+t toggle.
func (m *Model) selectedModuleID() string {
	if m.dialog.kind != dialogModules {
		return ""
	}
	rows := m.dialogRows()
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		return ""
	}
	action := rows[m.dialog.sel].action
	for _, prefix := range []string{"module-usage:", "module-status:", "toggle-module:"} {
		if strings.HasPrefix(action, prefix) {
			return strings.TrimPrefix(action, prefix)
		}
	}
	return ""
}

// formatUsageReset renders a window reset time for the usage
// view, in local time ("unknown" when the server did not report
// one).
func formatUsageReset(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// moduleUsageLines renders a fetched Usage as the usage dialog's
// body lines: the plan and billing period, the credit balances
// (the monthly row is labelled estimated when its denominator
// comes from the plan-grant table), the 5-hour and weekly windows
// when limited, and the period spend and off-plan pool when the
// summary was read. A failed optional read is named, not hidden.
func moduleUsageLines(u *module.Usage) []string {
	var lines []string
	if u.Account != "" {
		lines = append(lines, "Account: "+u.Account)
	}
	switch {
	case u.PlanName != "":
		lines = append(lines, "Plan: "+u.PlanName)
	case u.PlanID != "":
		lines = append(lines, "Plan: "+u.PlanID)
	default:
		lines = append(lines, "Plan: unknown")
	}
	if u.Status != "" {
		lines = append(lines, "Status: "+u.Status)
	}
	if !u.PeriodStart.IsZero() && !u.PeriodEnd.IsZero() {
		lines = append(lines, "Billing period: "+u.PeriodStart.Format("2006-01-02")+" – "+u.PeriodEnd.Format("2006-01-02"))
	}
	if u.PlanGrant > 0 {
		lines = append(lines, fmt.Sprintf("Monthly credits: $%.2f remaining of $%.0f (estimated)", u.MonthlyRemaining, u.PlanGrant))
	} else {
		lines = append(lines, fmt.Sprintf("Monthly credits: $%.2f remaining", u.MonthlyRemaining))
	}
	lines = append(lines, fmt.Sprintf("Purchased credits: $%.2f remaining", u.PurchasedRemaining))
	lines = append(lines, fmt.Sprintf("Free credits: $%.2f remaining", u.FreeRemaining))
	if u.WindowsLimited {
		lines = append(lines, fmt.Sprintf("5-hour window: $%.2f used of $%.2f (resets %s)", u.FiveHourUsed, u.FiveHourCap, formatUsageReset(u.FiveHourReset)))
		lines = append(lines, fmt.Sprintf("Weekly window: $%.2f used of $%.2f (resets %s)", u.WeeklyUsed, u.WeeklyCap, formatUsageReset(u.WeeklyReset)))
	}
	if u.SpentKnown {
		lines = append(lines, fmt.Sprintf("Spent this period: $%.2f over %d requests", u.Spent, u.Requests))
	}
	if u.PoolKnown {
		lines = append(lines, fmt.Sprintf("Off-plan pool: %.0f%% used", u.PoolUsedPct))
	}
	if u.SubscriptionsErr != "" {
		lines = append(lines, "Plan could not be read: "+truncateWidth(u.SubscriptionsErr, 52))
	}
	if u.SummaryErr != "" {
		lines = append(lines, "Usage summary could not be read: "+truncateWidth(u.SummaryErr, 52))
	}
	return lines
}

// moduleUsageDialog builds the /modules usage dialog (same shape
// as the help dialog: title + body + "ok enter" footer).
func (m *Model) moduleUsageDialog() *listDialog {
	d := &listDialog{
		title: "Usage", titleWhite: true, headerRight: "esc/enter", indent: 3,
		footer: &dialogFooter{
			right: []footerPart{{text: "ok"}, {text: " enter", muted: true}},
		},
		footerTrail: true,
	}
	if m.moduleUsage == nil {
		d.helpBody = []string{"No usage to show."}
		return d
	}
	d.title = m.moduleUsage.moduleName + " usage"
	switch {
	case m.moduleUsage.loading:
		d.helpBody = []string{"Fetching usage…"}
	case m.moduleUsage.err != "":
		d.helpBody = []string{"Could not read usage:", "", truncateWidth(m.moduleUsage.err, 52)}
	default:
		d.helpBody = m.moduleUsage.lines
	}
	return d
}

// moduleUsageMsg is the result of a background usage fetch.
type moduleUsageMsg struct {
	moduleID string
	usage    *module.Usage
	err      error
}

// fetchModuleUsageCmd fetches one provider module's usage in the
// background. The key comes from the provider entry (pasted or
// env); without a module, a fetcher, or a key the fetch still
// runs — the gateway answers 401, which the dialog shows.
func (m *Model) fetchModuleUsageCmd(id string) tea.Cmd {
	if m.modules == nil {
		return nil
	}
	mod, ok := m.modules.Provider(id)
	if !ok {
		return nil
	}
	fetcher, ok := mod.(module.UsageFetcher)
	if !ok {
		return nil
	}
	apiKey := ""
	if p := m.findCustomProvider(id); p != nil {
		apiKey = p.APIKey
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), moduleUsageTimeout)
		defer cancel()
		usage, err := fetcher.FetchUsage(ctx, apiKey)
		return moduleUsageMsg{moduleID: id, usage: usage, err: err}
	}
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
