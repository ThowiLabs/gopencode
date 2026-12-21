package tui

import (
	"image/color"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// Overlay dialogs and the slash-command popup, cloned 1:1 from ocd.
//
// Sources (all measured from tmux captures of the real ocd TUI at
// 120x32, in /tmp/ocd-ansi-{palette,slash,help,agents,models,theme,
// auth,settings}.txt, plus crates/oc-tui/src/app/commands.rs for the
// command list and the settings registry):
//   - every dialog is 60 cells wide, centred, top row 8, background
//     #141414; the selected row is #23344B with an accent bar ┃ at
//     the dialog's left edge; footer strips are #202020.
//   - content indent 4 (help: 3); right-aligned text ends 4 cells
//     from the right edge (help: 3); section headers are muted+bold.
//   - the slash popup is as wide as the composer, sits directly
//     above it, background #202020, up to 10 rows, command column
//     14 wide, description column from +16, truncated, scrollbar ┃
//     (#484848 on #080808) at the right edge.

// --- colours ---------------------------------------------------------------

var (
	dialogBG   = lipgloss.Color("#141414")
	selectedBG = lipgloss.Color("#23344B")
	scrollFG   = lipgloss.Color("#484848")
	detailFG   = lipgloss.Color("#93A2B7") // palette shortcuts, selected agent descriptions
	planFG     = lipgloss.Color("#ECB081") // the plan agent colour (measured)
	descFG     = lipgloss.Color("#B0B0B0") // settings description text (measured)
	dotFG      = lipgloss.Color("#444444") // the · separator in the models info line (measured)
)

func dialogSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Background(dialogBG).Render(strings.Repeat(" ", n))
}

func selectedSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Background(selectedBG).Render(strings.Repeat(" ", n))
}

func footerSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Background(bgRaised).Render(strings.Repeat(" ", n))
}

func dialogText(s string, st lipgloss.Style) string {
	return st.Background(dialogBG).Render(s)
}

func selectedText(s string, st lipgloss.Style) string {
	return st.Background(selectedBG).Render(s)
}

func footerText(s string, st lipgloss.Style) string {
	return st.Background(bgRaised).Render(s)
}

// agentColor is the agent's colour: build is the blue accent, plan
// is peach (measured from ocd's metadata row).
func agentColor(mode string) color.Color {
	if mode == "plan" {
		return planFG
	}
	return accent
}

// --- slash commands --------------------------------------------------------

// slashCommand is one row of the "/" autocomplete popup. The list is
// ocd's home-screen list, alphabetical, aliases as separate rows
// (verified by scrolling the real ocd popup).
type slashCommand struct {
	name string
	desc string
}

var slashCommands = []slashCommand{
	{"agents", "Switch agent"},
	{"auth", "Connect an integration"},
	{"automation", "create an automation, or list, pause, resume and delete them"},
	{"background", "List background shell commands"},
	{"btw", "One-shot answer from the session's context without adding to the conversation"},
	{"cd", "Change working directory"},
	{"clear", "Clear session"},
	{"compact", "Compact context into a summary"},
	{"connect", "Connect an integration"},
	{"continue", "Switch session"},
	{"credits", "Show credits"},
	{"debug", "View debug info"},
	{"diff", "Open diff viewer"},
	{"editor", "Open editor"},
	{"effort", "Switch model variant"},
	{"export", "Export session transcript"},
	{"exit", "Exit the app"},
	{"goal", "keep working until an objective is met [pause|resume|clear|show]"},
	{"help", "Help"},
	{"init", "guided AGENTS.md setup"},
	{"login", "Connect an integration"},
	{"mcps", "MCP servers"},
	{"models", "Switch model"},
	{"modules", "List modules"},
	{"new", "New session"},
	{"open", "Open session or project"},
	{"pair", "Pair device"},
	{"plugins", "Plugins"},
	{"project", "Open session or project"},
	{"projects", "Open session or project"},
	{"q", "Exit the app"},
	{"quit", "Exit the app"},
	{"reload", "Reload configuration"},
	{"restart", "Restart service"},
	{"resume", "Switch session"},
	{"review", "review changes [commit|branch|pr], defaults to uncommitted"},
	{"rewind", "Undo file changes back to a checkpoint"},
	{"sessions", "Switch session"},
	{"settings", "Open settings"},
	{"skill", "Install a skill or the default skills (/skill seed)"},
	{"skills", "Skills"},
	{"stats", "Usage statistics"},
	{"status", "View status"},
	{"themes", "Switch theme"},
	{"thinking", "Switch model variant"},
	{"update", "Update ocd"},
	{"usage", "View usage"},
	{"variants", "Switch model variant"},
	{"web", "Pair device"},
	{"worktrees", "Manage workspaces"},
}

// isKnownSlash reports whether name is a known slash command,
// including the aliases gopencode handles directly and the plugin
// commands of the registry (skill_commands.go).
func isKnownSlash(name string) bool {
	switch name {
	case "demo", "model", "theme", "agent", "login", "q":
		return true
	}
	for _, c := range slashCommands {
		if c.name == name {
			return true
		}
	}
	_, ok := findPluginCommand(name)
	return ok
}

// allSlashCommands is the popup's command list without module
// commands: the built-ins plus the plugin commands,
// de-duplicated by name (a built-in never loses to a plugin of
// the same name). The model-aware list (module_host.go) merges
// the enabled modules' commands in through allSlashCommandsFor.
func allSlashCommands() []slashCommand {
	return allSlashCommandsFor(nil)
}

// allSlashCommandsFor is allSlashCommands with module commands
// merged between the built-ins and the plugin commands,
// de-duplicated by name: a built-in wins over a module command,
// a module command wins over a plugin one. Deleting or disabling
// a module removes its commands from this list with it.
func allSlashCommandsFor(moduleCmds []slashCommand) []slashCommand {
	out := append([]slashCommand(nil), slashCommands...)
	seen := map[string]bool{}
	for _, c := range out {
		seen[c.name] = true
	}
	for _, c := range moduleCmds {
		if seen[c.name] {
			continue
		}
		seen[c.name] = true
		out = append(out, c)
	}
	for _, p := range pluginCommandRegistry {
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		out = append(out, slashCommand{name: p.Name, desc: p.Description})
	}
	return out
}

// slashFiltered returns the popup rows matching the typed query.
// ocd's autocomplete is a fuzzy match over the command name and
// its description, ranked: exact name first, then name prefix,
// then name substring,
// then description substring, then a fuzzy subsequence match over
// "name description" (e.g. "/mod" gives models, effort, thinking,
// variants, automation, btw, review). Within a rank the registry
// order is kept. Empty query returns the full list in registry order.
func slashFiltered(query string) []slashCommand {
	return slashFilteredFor(query, allSlashCommands())
}

// slashFilteredFor is slashFiltered over an explicit command
// list (the model's list, with module commands merged in).
func slashFilteredFor(query string, commands []slashCommand) []slashCommand {
	if query == "" {
		return commands
	}
	q := strings.ToLower(query)
	isSubseq := func(s string) bool {
		// Is q a subsequence of s?
		j := 0
		for i := 0; i < len(s) && j < len(q); i++ {
			if s[i] == q[j] {
				j++
			}
		}
		return j == len(q)
	}
	type scored struct {
		cmd   slashCommand
		score int
		idx   int
	}
	var out []scored
	for i, c := range commands {
		name := strings.ToLower(c.name)
		desc := strings.ToLower(c.desc)
		score := -1
		switch {
		case name == q:
			score = 4
		case strings.HasPrefix(name, q):
			score = 3
		case strings.Contains(name, q):
			score = 2
		case strings.Contains(desc, q):
			score = 1
		case isSubseq(name + " " + desc):
			score = 0
		}
		if score >= 0 {
			out = append(out, scored{c, score, i})
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].score != out[b].score {
			return out[a].score > out[b].score
		}
		return out[a].idx < out[b].idx
	})
	res := make([]slashCommand, len(out))
	for i, s := range out {
		res[i] = s.cmd
	}
	return res
}

// slashTakesArgs reports whether a slash command takes arguments
// (ocd's Cmd.args): Tab on one fills "/name " and closes the
// popup instead of running it. ocd marks cd and btw; skill, model,
// goal and review take arguments in gopencode too (their popup
// text or dispatch consumes them), and plugin commands take
// {{args}} in their prompt template.
func slashTakesArgs(name string) bool {
	switch name {
	case "cd", "btw", "skill", "model", "goal", "review":
		return true
	}
	_, ok := findPluginCommand(name)
	return ok
}

// --- dialog kinds ----------------------------------------------------------

type dialogKind int

const (
	dialogNone dialogKind = iota
	dialogPalette
	dialogHelp
	dialogAgents
	dialogModels
	dialogTheme
	dialogAuth
	dialogSettings
	dialogSessions
	dialogRename           // single-line text prompt (session rename)
	dialogExport           // /export options (Select: format/location/options)
	dialogExportResult     // "Session exported" result (TextDialog)
	dialogBtw              // /btw prompt (PromptDialog, like rename)
	dialogDiffHelp         // diff viewer shortcuts (TextDialog, centred)
	dialogDiffSource       // diff source select (Select, no filter)
	dialogCustomProvider   // "Add custom provider" form (name, base URL, API key)
	dialogAdvancedSettings // gopencode-only extended settings screen
	dialogRewind           // /rewind checkpoint list (Select, no filter)
	dialogRewindActions    // /rewind action menu for one checkpoint (Select, Claude Code's menu)
	dialogRewindConfirm    // /rewind confirmation (TextDialog, plan + warnings)
	dialogModules          // /modules list (Select, no filter; Enter: usage, ctrl+t: toggle)
	dialogModuleAuth       // /auth paste-key prompt (PromptDialog, like rename)
	dialogGoalConfirm      // /goal activation confirmation (TextDialog, mission + budget)
)

// dialogRow is one selectable row in a dialog.
type dialogRow struct {
	label        string
	detail       string // right side: shortcut (palette), value (settings), description (agents)
	detailAt     int    // 0 = right-aligned, >0 = fixed column
	detailInline bool   // agents: the description follows the label with one space
	marker       bool   // ▪ before the label (current model/theme/agent)
	fav          bool   // "*" marker at the right (favorited model, ocd's footer marker)
	danger       bool   // destructive row (session armed for delete): red bg, dark text
	section      bool   // a Favorites/Recent copy of a model (ocd's "section:<key>" value): no ▪ marker
	muted        bool   // module list row: label grey (saved but not running)
	tone         string // module list row: detail colour (module.RowTone*)
	action       string // what Enter does: a command name or "cycle"/"theme"/"close"
}

type dialogSection struct {
	header string
	rows   []dialogRow
}

// Dialog is the open overlay dialog: its kind, the selected
// selectable row, and the typed filter text.
type Dialog struct {
	kind   dialogKind
	sel    int
	filter string
	// emptyNote overrides the empty-state text of a list dialog
	// when set (used by /rewind when checkpoints exist on disk
	// but none are rewindable from the current transcript).
	emptyNote string
}

// selectableRows flattens a dialog's sections into the visible,
// filtered rows (section headers are not selectable).
func (d Dialog) rows(def []dialogSection) []dialogRow {
	var out []dialogRow
	q := strings.ToLower(d.filter)
	for _, s := range def {
		for _, r := range s.rows {
			if q != "" && !strings.Contains(strings.ToLower(r.label), q) {
				continue
			}
			out = append(out, r)
		}
	}
	return out
}

// --- dialog definitions ----------------------------------------------------

// paletteDef is the ctrl+p command palette (ocd capture:
// Suggested: Switch model / Connect an integration / Open settings;
// Session: Switch session / New session / Clear session /
// Open session or project).
func paletteDef() []dialogSection {
	return []dialogSection{
		{header: "Suggested", rows: []dialogRow{
			{label: "Switch model", detail: "ctrl+x m", action: "models"},
			{label: "Connect an integration", action: "auth"},
			{label: "Open settings", action: "settings"},
		}},
		{header: "Session", rows: []dialogRow{
			{label: "Switch session", detail: "ctrl+x l", action: "sessions"},
			{label: "New session", detail: "ctrl+x n", action: "new"},
			{label: "Clear session", action: "clear"},
			{label: "Open session or project", detail: "ctrl+x o", action: "sessions"},
		}},
	}
}

// agentsDef is the /agents selector: build (default) and plan.
func agentsDef() []dialogSection {
	return []dialogSection{{rows: []dialogRow{
		{label: "build", detail: "The default agent. Executes tools based on context and instructions.", detailInline: true, marker: true, action: "build"},
		{label: "plan", detail: "Read-only agent for exploring the codebase and planning changes.", detailInline: true, action: "plan"},
	}}}
}

// modelsDef is the /models selector: only models from a
// configured provider (providerConfigured) — the Favorites
// section (favorites as of opening), Recent, and one section
// per provider (by provider name). A filtered picker is flat
// (no sections) and matches the model name or the provider
// name, with the provider as the row's detail. Without a
// configured provider the list is empty (the dialog shows its
// empty state asking for /login); an unconfigured module
// catalog (CommandCode with no key) is not listed, and ocd's
// "Free" models are not shown at all — they do not exist in
// gopencode, there is no provider behind them.
func (m *Model) modelsDef() []dialogSection {
	if !m.hasConfiguredProviders() {
		return nil
	}
	if q := strings.TrimSpace(m.dialog.filter); q != "" {
		return m.modelsDefFiltered(q)
	}
	var sections []dialogSection
	known := m.knownModels()
	byKey := map[string]knownModel{}
	for _, k := range known {
		byKey[k.key.String()] = k
	}
	// Favorites: the opening snapshot, in order (ocd's priority).
	priority := m.modelsPriority
	if priority == nil {
		priority = favoriteKeys(m.prefs.Favorite)
	}
	var favs []dialogRow
	for _, ks := range priority {
		if k, ok := byKey[ks]; ok {
			favs = append(favs, k.sectionRow(m))
		}
	}
	if len(favs) > 0 {
		sections = append(sections, dialogSection{header: "Favorites", rows: favs})
	}
	// Recent: most recently used, skipping the favorites (ocd
	// skips priority keys here).
	inPriority := map[string]bool{}
	for _, ks := range priority {
		inPriority[ks] = true
	}
	var recent []dialogRow
	for _, r := range m.prefs.Recent {
		if inPriority[r.String()] {
			continue
		}
		if k, ok := byKey[r.String()]; ok {
			recent = append(recent, k.sectionRow(m))
		}
	}
	if len(recent) > 0 {
		sections = append(sections, dialogSection{header: "Recent", rows: recent})
	}
	// A model in Favorites/Recent has no second copy: ocd marks
	// the plain copy disabled, and disabled options are excluded
	// from the list entirely (dialog.rs filtered()).
	sectioned := map[string]bool{}
	for _, ks := range priority {
		sectioned[ks] = true
	}
	for _, r := range m.prefs.Recent {
		sectioned[r.String()] = true
	}
	// One section per configured provider (by provider name).
	for _, p := range m.providers {
		if !providerConfigured(p) {
			continue
		}
		var rows []dialogRow
		for _, id := range p.Models {
			k := knownModel{
				key:       modelKey{Provider: p.ID, Model: id},
				sessionID: p.ID + "/" + id,
				name:      m.modelLabel(p.ModuleID, id), providerName: p.Name,
			}
			if sectioned[k.key.String()] {
				continue
			}
			rows = append(rows, k.modelRow(m))
		}
		sections = append(sections, dialogSection{header: p.Name, rows: rows})
	}
	return sections
}

// modelsDefFiltered is the connected picker with a filter: a flat
// list (no section headers) of the models whose name or provider
// name matches, first occurrence wins (ocd dedupes the section
// copies), each with the provider as its detail.
func (m *Model) modelsDefFiltered(q string) []dialogSection {
	q = strings.ToLower(q)
	var rows []dialogRow
	seen := map[string]bool{}
	for _, k := range m.knownModelsInOrder() {
		if seen[k.key.String()] {
			continue
		}
		if !strings.Contains(strings.ToLower(k.name), q) &&
			!strings.Contains(strings.ToLower(k.providerName), q) {
			continue
		}
		seen[k.key.String()] = true
		rows = append(rows, k.filteredRow(m))
	}
	return []dialogSection{{rows: rows}}
}

// knownModel is one model the /models picker can show: a custom
// provider's model. key is the model.json key (the provider id and
// the model id).
type knownModel struct {
	key          modelKey
	sessionID    string // "provider/model" for the session's model field
	name         string // display name (the model id, plus " (go)" for a Go-plan model)
	providerName string // display name of the provider
}

// modelLabel is the /models row label for a model id: the id
// itself — the dialog and the footer show ids, not display
// names — plus " (go)" when the model is a Go-plan model: its
// display name in the module catalog carries the " (go)"
// suffix (commandcode catalog.go), and the tag has to ride on
// the label to be visible at all. The id itself is untouched:
// the key, the session model and the row action still carry the
// bare id.
func (m *Model) modelLabel(moduleID, id string) string {
	if moduleID == "" || m.modules == nil {
		return id
	}
	mod, ok := m.modules.Provider(moduleID)
	if !ok {
		return id
	}
	for _, info := range mod.Models() {
		if info.ID == id && strings.HasSuffix(info.Name, " (go)") {
			return id + " (go)"
		}
	}
	return id
}

// knownModels returns every known model: the models of the
// configured providers only (providerConfigured), so an
// unconfigured module catalog never reaches the picker or a
// client's model list.
func (m *Model) knownModels() []knownModel {
	var out []knownModel
	for _, p := range m.providers {
		if !providerConfigured(p) {
			continue
		}
		for _, id := range p.Models {
			out = append(out, knownModel{
				key:       modelKey{Provider: p.ID, Model: id},
				sessionID: p.ID + "/" + id,
				name:      m.modelLabel(p.ModuleID, id), providerName: p.Name,
			})
		}
	}
	return out
}

// knownModelsInOrder returns the known models in picker order:
// Favorites, Recent, then the custom providers (the section order
// of modelsDef, flattened).
func (m *Model) knownModelsInOrder() []knownModel {
	var out []knownModel
	byKey := map[string]knownModel{}
	for _, k := range m.knownModels() {
		byKey[k.key.String()] = k
	}
	priority := m.modelsPriority
	if priority == nil {
		priority = favoriteKeys(m.prefs.Favorite)
	}
	seen := map[string]bool{}
	for _, ks := range priority {
		if k, ok := byKey[ks]; ok && !seen[ks] {
			seen[ks] = true
			out = append(out, k)
		}
	}
	for _, r := range m.prefs.Recent {
		if k, ok := byKey[r.String()]; ok && !seen[r.String()] {
			seen[r.String()] = true
			out = append(out, k)
		}
	}
	for _, p := range m.providers {
		for _, id := range p.Models {
			k, ok := byKey[modelKey{Provider: p.ID, Model: id}.String()]
			if !ok {
				continue // unconfigured provider: not a known model
			}
			if !seen[k.key.String()] {
				seen[k.key.String()] = true
				out = append(out, k)
			}
		}
	}
	return out
}

// lookupKnownModel finds a model by its model.json key. It
// scans the providers directly instead of building the whole
// knownModels list: the composer metadata calls it (via
// modelName/modelProvider) on every frame, and building the
// list re-labelled every catalog model each time.
func (m *Model) lookupKnownModel(k modelKey) (knownModel, bool) {
	for _, p := range m.providers {
		if p.ID != k.Provider {
			continue
		}
		for _, id := range p.Models {
			if id == k.Model {
				return knownModel{
					key:          k,
					sessionID:    p.ID + "/" + id,
					name:         m.modelLabel(p.ModuleID, id),
					providerName: p.Name,
				}, true
			}
		}
	}
	return knownModel{}, false
}

// currentModelKey is the model.json key of the session's model
// ("provider/model" maps to {provider, model}).
func (m *Model) currentModelKey() modelKey {
	return prefsKeyForSession(m.cur().model)
}

// prefsKeyForSession maps a session model id ("provider/model") to
// its model.json key.
func prefsKeyForSession(model string) modelKey {
	if i := strings.Index(model, "/"); i >= 0 {
		return modelKey{Provider: model[:i], Model: model[i+1:]}
	}
	return modelKey{Provider: "", Model: model}
}

// sessionIDForKey maps a model.json key back to a session model id
// ("provider/model").
func sessionIDForKey(k modelKey) string {
	return k.String()
}

// sectionRow is a Favorites/Recent copy of a model (ocd's
// "section:<key>" value): the provider as its detail, the "*"
// marker when favorited, never the ▪ marker (ocd marks only the
// plain copy).
func (k knownModel) sectionRow(m *Model) dialogRow {
	return dialogRow{
		label: k.name, detail: k.providerName, detailInline: true,
		fav: m.prefs.isFavorite(k.key), section: true,
		action: "section:" + k.sessionID,
	}
}

// modelRow is a model in its provider's section: the ▪ marker
// when it is the current model.
func (k knownModel) modelRow(m *Model) dialogRow {
	return dialogRow{
		label: k.name, action: "model:" + k.sessionID,
		marker: k.key == m.currentModelKey(),
		fav:    m.prefs.isFavorite(k.key),
	}
}

// filteredRow is a model in the flat filtered picker: the provider
// as its detail and the ▪ marker when it is the current model.
func (k knownModel) filteredRow(m *Model) dialogRow {
	return dialogRow{
		label: k.name, detail: k.providerName, detailInline: true,
		action: "model:" + k.sessionID,
		marker: k.key == m.currentModelKey(),
		fav:    m.prefs.isFavorite(k.key),
	}
}

// modelActionKey parses a "model:…" or "section:…" action into its
// model.json key: "model:acme/acme-1" and "section:acme/acme-1" are
// "provider/model" ids. A bare label (no "/") has no provider and
// is not a valid action anymore — the fake free models that used
// bare labels are gone.
func modelActionKey(action string) (modelKey, bool) {
	rest := strings.TrimPrefix(action, "model:")
	rest = strings.TrimPrefix(rest, "section:")
	if rest == action {
		return modelKey{}, false
	}
	if i := strings.Index(rest, "/"); i >= 0 {
		return prefsKeyForSession(rest), true
	}
	return modelKey{}, false
}

// favoriteKeys returns the "provider/model" keys of the favorites,
// in order (ocd's priority snapshot).
func favoriteKeys(favs []modelKey) []string {
	out := make([]string, 0, len(favs))
	for _, f := range favs {
		out = append(out, f.String())
	}
	return out
}

// themesDef is the /theme selector (ocd's theme list).
func themesDef() []dialogSection {
	names := []string{
		"mercury", "monokai", "nightowl", "nord", "one-dark",
		"opencode", "opencode-classic", "orng", "osaka-jade", "palenight",
	}
	var rows []dialogRow
	for _, n := range names {
		rows = append(rows, dialogRow{label: n, marker: n == "opencode", action: "theme:" + n})
	}
	return []dialogSection{{rows: rows}}
}

// authDef is the /auth "Connect an integration" list. Deliberate
// deviation from ocd 1:1, ordered by the user: ocd's "Popular"
// section (OpenCode, OpenAI, Anthropic, Claude Agent, GitHub
// Copilot, Google) and "Services" section (302.AI) are gone —
// every one of those rows had action "close", i.e. selecting one
// only closed the dialog, with no real auth flow behind it.
// Only the sections with a real flow remain: "Custom" (saved
// custom providers get one row each, "edit provider" as the
// detail — Enter opens the edit form, so a tunnel URL that
// changed can be fixed in place — plus "Add custom provider")
// and "Modules" (paste an API key, or log in with the browser).
func (m *Model) authDef() []dialogSection {
	var def []dialogSection
	var custom []dialogRow
	for _, p := range m.providers {
		// Module providers are not custom providers: they are
		// not editable in this form (the module owns its auth
		// flow, phase 2) and must not gain an "edit provider"
		// row that would save them as one.
		if p.ModuleID != "" {
			continue
		}
		row := dialogRow{label: p.Name, detail: "edit provider", action: "edit-provider:" + p.ID}
		if m.deleteArmed == p.ID {
			// First ctrl+d arms the delete (the session
			// list's two-step confirm): the row shows
			// "Press ctrl+d again to confirm" in the
			// destructive style, with no detail left over
			// from the edit row.
			row.label = "Press ctrl+d again to confirm"
			row.detail = ""
			row.danger = true
		}
		custom = append(custom, row)
	}
	custom = append(custom, dialogRow{label: "Add custom provider", action: "custom-provider"})
	def = append(def, dialogSection{header: "Custom", rows: custom})
	// Module providers: one row each, to paste the API key
	// (never shown back — the detail only says whether a key is
	// set). The row's action opens the paste prompt. A module
	// with a browser login gets a second row for it.
	if m.modules != nil {
		var mods []dialogRow
		for _, mod := range m.modules.Providers() {
			if m.isModuleDisabled(mod.ID()) {
				continue
			}
			detail := "paste API key"
			if p := m.findCustomProvider(mod.ID()); p != nil && p.APIKey != "" {
				detail = "key set"
			}
			mods = append(mods, dialogRow{label: mod.Name(), detail: detail, action: "module-auth:" + mod.ID()})
			if _, ok := mod.(module.BrowserLoginStarter); ok {
				mods = append(mods, dialogRow{label: mod.Name(), detail: "login with browser", action: "module-browser-login:" + mod.ID()})
			}
		}
		if len(mods) > 0 {
			def = append(def, dialogSection{header: "Modules", rows: mods})
		}
	}
	return def
}

// setting is one row of the /settings dialog: its section, title,
// value labels in cycle order, current index, and description
// (ocd commands.rs settings() + setting_description()).
type setting struct {
	section string
	title   string
	values  []string
	idx     int
	desc    string
}

func defaultSettings() []setting {
	return []setting{
		{"Appearance", "Theme", nil, 0, "Color theme used across the interface"},
		{"Appearance", "Color mode", []string{"system", "dark", "light"}, 0, "Dark or light variant, or follow the system"},
		{"Appearance", "Animations", []string{"off", "on"}, 0, "Whether spinners and transitions animate"},
		{"Session", "Sidebar", []string{"hide", "auto"}, 1, "Whether the sidebar shows when there is room"},
		{"Session", "Scrollbar", []string{"off", "on"}, 0, "Whether a scrollbar is shown next to the chat"},
		{"Session", "Scroll on send", []string{"jump to latest", "keep position"}, 0, "Whether sending a prompt jumps to the latest message"},
		{"Session", "Thinking", []string{"hide", "show"}, 0, "Whether model thinking is shown in the chat"},
		{"Session", "Markdown", []string{"source", "rendered"}, 1, "Whether chat markdown is rendered or shown as source"},
		{"Session", "Tool grouping", []string{"none", "auto"}, 1, "Whether consecutive reads and searches are grouped"},
		{"Session", "Verbosity", []string{"low", "medium", "high"}, 0, "How much tool activity is shown in the chat"},
		{"Session", "Transcript images", []string{"off", "on"}, 0, "Whether images are shown in the chat"},
		{"Session", "TPS", []string{"off", "on"}, 1, "Whether tokens per second are shown for responses"},
		{"Session", "New session location", []string{"launch directory", "active session"}, 0, "Directory new sessions start in"},
		{"Session", "Permissions", []string{"prompt", "auto accept"}, 0, "Whether permission requests ask you or auto accept"},
		{"Session", "Retry backoff", []string{"on", "off"}, 0, "Whether failed requests wait with increasing delays before retrying; off retries at once with no wait, ignoring Retry-After"},
		{"Tabs", "Mode", []string{"off", "on", "auto"}, 2, "Whether sessions open in tabs"},
		{"Tabs", "Layout", []string{"horizontal", "vertical"}, 0, "Whether tabs run along the top or down the side"},
		{"Tabs", "Indicators", []string{"status icons", "always show numbers"}, 0, "Whether tabs show status icons or always numbers"},
		{"Diffs", "Layout", []string{"auto", "split", "unified"}, 0, "Whether diffs are side by side or in one column"},
		{"Diffs", "Wrapping", []string{"none", "word"}, 1, "Whether diffs wrap words or not"},
		{"Diffs", "File tree", []string{"off", "on"}, 1, "Whether diffs show a file tree"},
		{"Diffs", "Single patch", []string{"off", "on"}, 0, "Whether diffs show a single patch"},
		{"Input", "Scroll speed", nil, 0, "How fast the chat scrolls"},
		{"Input", "Acceleration", []string{"off", "on"}, 0, "Whether scrolling accelerates"},
		{"Input", "Mouse", []string{"off", "on"}, 1, "Whether the mouse is captured"},
		{"Input", "Editor context", []string{"off", "on"}, 1, "Whether the editor context is shown"},
		{"Input", "Large pastes", []string{"compact", "full"}, 0, "How large pastes are shown"},
		{"Input", "Image previews", []string{"off", "on"}, 0, "Whether image previews are shown"},
		{"Input", "Leader timeout", nil, 0, "How long to wait for a leader key"},
		{"Alerts", "Notifications", []string{"off", "on"}, 0, "Whether notifications are shown"},
		{"Alerts", "Sounds", []string{"off", "on"}, 0, "Whether sounds play"},
		{"Alerts", "Volume", nil, 0, "Notification volume"},
		{"Alerts", "Release highlights", []string{"off", "on"}, 1, "Whether release highlights are shown"},
		{"Terminal", "Window title", []string{"off", "on"}, 1, "Whether the window title is set"},
		{"Terminal", "Copy behavior", []string{"manual", "select"}, 0, "Whether copying needs a key or just a selection"},
		{"Debug", "Developer tools", []string{"off", "on"}, 0, "Whether developer tools are enabled"},
		// gopencode-only entry point to the extended settings
		// screen (advanced.go): appended at the end, in its own
		// section, so the first screen of /settings stays 1:1
		// with ocd (like the auth dialog's "Custom" section).
		{"Advanced", "Advanced settings", nil, 0, "gopencode-only advanced settings"},
	}
}

// settingsPermissionsValue is the base /settings "Permissions"
// row value for a mode: "prompt" for ask, "auto accept" for full
// access (ocd's Session / Permissions labels, prefs.go).
func settingsPermissionsValue(mode string) string {
	if mode == permFull {
		return "auto accept"
	}
	return "prompt"
}

// permissionsModeForSettingsValue is the reverse mapping: the
// agent mode a base /settings "Permissions" row value stands for.
func permissionsModeForSettingsValue(value string) string {
	if value == "auto accept" {
		return permFull
	}
	return permAsk
}

// syncSettingsPermissionsRow sets the base /settings Permissions
// row to m.permMode (used when the dialog opens and when the mode
// changes in the Advanced screen, so the two screens never
// disagree).
func (m *Model) syncSettingsPermissionsRow() {
	for i := range m.settings {
		if m.settings[i].section == "Session" && m.settings[i].title == "Permissions" {
			for j, v := range m.settings[i].values {
				if v == settingsPermissionsValue(m.permMode) {
					m.settings[i].idx = j
					break
				}
			}
		}
	}
}

// defaultSettingsLoaded is defaultSettings with the persisted
// base rows applied (prefs.go): a saved value wins when it is one
// of the row's cycle values, anything else keeps the default. The
// Permissions row comes from permissionsMode, not the generic
// map — that file is the row's source of truth, so a hand-edited
// generic entry cannot disagree with it.
func defaultSettingsLoaded() []setting {
	settings := defaultSettings()
	saved := loadBaseSettings()
	for i := range settings {
		if v, ok := saved[baseSettingKey(settings[i].section, settings[i].title)]; ok {
			for j, val := range settings[i].values {
				if val == v {
					settings[i].idx = j
					break
				}
			}
		}
	}
	for i := range settings {
		if settings[i].section == "Session" && settings[i].title == "Permissions" {
			for j, v := range settings[i].values {
				if v == settingsPermissionsValue(loadPermissionsMode()) {
					settings[i].idx = j
					break
				}
			}
		}
	}
	return settings
}

// settingsDef converts the settings list into dialog sections.
func settingsDef(settings []setting, filter string) []dialogSection {
	var sections []dialogSection
	q := strings.ToLower(filter)
	for _, s := range settings {
		if q != "" && !strings.Contains(strings.ToLower(s.title), q) {
			continue
		}
		value := ""
		if s.title == "Theme" {
			value = "opencode"
		} else if len(s.values) > 0 {
			value = s.values[s.idx]
		}
		row := dialogRow{label: s.title, detail: value, action: "setting"}
		if len(sections) == 0 || sections[len(sections)-1].header != s.section {
			sections = append(sections, dialogSection{header: s.section})
		}
		sections[len(sections)-1].rows = append(sections[len(sections)-1].rows, row)
	}
	return sections
}

// --- slash popup -----------------------------------------------------------

// slashPopupRows builds the "/" autocomplete popup rows for the
// current input (ocd's autocomplete popup: as wide as the composer,
// directly above it, background #202020, up to 10 rows, command
// column 14 wide, description from +16 truncated, scrollbar ┃
// #484848 on the base background at the right edge, left bar accent
// when selected, #484848 otherwise, both without background).
func slashPopupRows(width int, query string, sel int) []string {
	return slashPopupRowsFor(width, slashFiltered(query), sel)
}

// slashPopupRowsFor is slashPopupRows over an explicit filtered
// list (the model's list, with module commands merged in).
func slashPopupRowsFor(width int, cmds []slashCommand, sel int) []string {
	if len(cmds) == 0 {
		return nil
	}
	if sel < 0 {
		sel = 0
	}
	if sel >= len(cmds) {
		sel = len(cmds) - 1
	}
	start := 0
	const maxVisible = 10
	if len(cmds) > maxVisible {
		if sel >= start+maxVisible {
			start = sel - maxVisible + 1
		}
		if sel < start {
			start = sel
		}
	}
	end := start + maxVisible
	if end > len(cmds) {
		end = len(cmds)
	}
	barSel := lipgloss.NewStyle().Foreground(accent).Render("┃")
	barPlain := lipgloss.NewStyle().Foreground(scrollFG).Render("┃")
	scroll := lipgloss.NewStyle().Foreground(scrollFG).Render("┃")
	var rows []string
	for i := start; i < end; i++ {
		c := cmds[i]
		selected := i == sel
		bg := bgRaised
		if selected {
			bg = selectedBG
		}
		paint := func(s string, st lipgloss.Style) string { return st.Background(bg).Render(s) }
		bar := barPlain
		if selected {
			bar = barSel
		}
		name := "/" + c.name
		// Content: space + name padded to 14 + description.
		content := paint(" ", lipgloss.NewStyle().Foreground(fgBase)) +
			paint(name, lipgloss.NewStyle().Foreground(fgBase)) +
			paint(strings.Repeat(" ", maxInt(0, 14-len(name))), lipgloss.NewStyle().Foreground(fgBase))
		// The description is truncated to 57 cells (ocd: the last
		// column before the scrollbar stays a space), but the
		// description field is 58 cells wide so the row is exactly
		// the popup width and the scrollbar lands on the last cell.
		descW := width - 18
		if descW < 0 {
			descW = 0
		}
		fieldW := width - 17
		if fieldW < 0 {
			fieldW = 0
		}
		desc := truncateWidth(c.desc, descW)
		dc := fgMuted
		if selected {
			dc = fgBase
		}
		content += paint(desc, lipgloss.NewStyle().Foreground(dc)) +
			paint(strings.Repeat(" ", maxInt(0, fieldW-len([]rune(desc)))), lipgloss.NewStyle().Foreground(fgBase))
		rows = append(rows, bar+content+scroll)
	}
	return rows
}
