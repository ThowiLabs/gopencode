package tui

import (
	"context"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// Module preferences in settings (/settings -> Advanced ->
// Modules -> <module>), through the generic SettingsModule seam
// (internal/module/settings.go). The base /settings screen is
// the 1:1 ocd copy and is not touched: the Modules section
// lives at the end of the Advanced screen, the gopencode-only
// space, one row per registered module. Enter opens the
// module's preferences screen (dialogModuleSettings): host rows
// first (Enabled, Version — the same for every module), then
// the rows the module declares, then the Usage/Status view
// actions /modules used to own. The TUI renders the six row
// kinds generically and dispatches edits back; rows, ids and
// values are opaque strings, so deleting a module deletes its
// section with it and this file never imports one. A disabled
// module's screen stays visible, muted and editable.
//
// Navigation is a chain, selection kept at every step: Esc
// from a sub-dialog opened from the module screen (text
// prompt, sub-list, connection dialog, usage/status) returns
// to the module screen refreshed; Esc there returns to
// Advanced where the module row was; Esc there returns to the
// base /settings where Advanced was opened from.

// dialogModuleSettings is a module's preferences screen (a
// gopencode-only kind above 100, like the module list).
const dialogModuleSettings dialogKind = 105

// dialogModulePrompt is the generic one-line text prompt a
// module opens (the rename prompt, generic): title, prefilled
// value, optional error/note lines. A settings text row opens
// it over the module screen; a list row's EnterAction opens
// it over the list (CommandResult.Prompt) — Esc returns to
// wherever it came from.
const dialogModulePrompt dialogKind = 106

// moduleSettingsState is the open module preferences screen:
// which module, its last declared section, and where Esc goes
// back to. subReturn marks that the dialog currently showing
// (prompt, sub-list, command dialog, usage/status) was opened
// from this screen, so closing it returns here instead of
// closing everything. armedSettingID is the Confirm action row
// armed by a first Enter: only a second Enter on that row
// dispatches (confirmed=true); any other key, Esc, moving the
// selection or leaving the screen disarms it.
type moduleSettingsState struct {
	moduleID string
	section  module.SettingsSection
	// sel/filter are the module screen's own selection, kept
	// while a sub-dialog is open over it.
	sel            int
	filter         string
	armedSettingID string
	// advancedSel/advancedFilter are the Advanced screen's
	// selection when the module row was entered.
	advancedSel    int
	advancedFilter string
	subReturn      bool
}

// modulePromptState is the open generic text prompt
// (module.TextPrompt): the module that asked for it, the
// prompt itself, the typed value, and where Esc/submit
// returns to. fromSettings: a settings text row opened it
// (submit goes through SettingAction, Esc returns to the
// module screen). returnList set: a list row opened it
// (submit goes through PromptModule.PromptAction, Esc returns
// to that list with its selection). Neither: a command opened
// it (PromptAction, Esc closes).
type modulePromptState struct {
	moduleID     string
	prompt       *module.TextPrompt
	value        string
	cursor       int
	fromSettings bool
	returnList   *moduleListDialogState
	returnSel    int
}

// composedSettingRow is one row of the module screen: a
// module-declared row (host == "") or a host-synthesized one
// (host names it: "enabled", "version", "usage", "status").
type composedSettingRow struct {
	row  module.SettingRow
	host string
}

// advancedDef is the Advanced screen's dialog definition: the
// advanced registry rows, then the Modules section — one row
// per registered module in registration order, name as label,
// "v<version> · enabled|disabled" as detail (+ the live
// running/idle/stopped state for a server module, like
// /modules). A disabled module's row is muted but still
// enters: configuring before enabling is legitimate.
func (m *Model) advancedDef() []dialogSection {
	def := settingsDef(m.advancedSettings, m.dialog.filter)
	if m.modules == nil {
		return def
	}
	q := strings.ToLower(m.dialog.filter)
	var rows []dialogRow
	for _, mod := range m.modules.All() {
		if q != "" && !strings.Contains(strings.ToLower(mod.Name()), q) {
			continue
		}
		state := "enabled"
		if m.isModuleDisabled(mod.ID()) {
			state = "disabled"
		}
		detail := "v" + mod.Version() + " · " + state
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
			muted:  m.isModuleDisabled(mod.ID()),
			action: "module-settings:" + mod.ID(),
		})
	}
	if len(rows) > 0 {
		def = append(def, dialogSection{header: "Modules", rows: rows})
	}
	return def
}

// advancedVisibleRows is the Advanced screen's selectable
// rows in order, built from advancedDef directly — never
// through dialogRows/currentDialog, whose description lookup
// calls back here.
func (m *Model) advancedVisibleRows() []dialogRow {
	var rows []dialogRow
	for _, section := range m.advancedDef() {
		rows = append(rows, section.rows...)
	}
	return rows
}

// selectedAdvancedModuleID is the module id of the selected
// Advanced row when it is a Modules row, else "".
func (m *Model) selectedAdvancedModuleID() string {
	if m.dialog.kind != dialogAdvancedSettings {
		return ""
	}
	rows := m.advancedVisibleRows()
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		return ""
	}
	if !strings.HasPrefix(rows[m.dialog.sel].action, "module-settings:") {
		return ""
	}
	return strings.TrimPrefix(rows[m.dialog.sel].action, "module-settings:")
}

// advancedRowDescription is the description line for the
// selected Advanced row: a registry row's own description, or
// a Modules row's.
func (m *Model) advancedRowDescription() string {
	if id := m.selectedAdvancedModuleID(); id != "" {
		if m.modules != nil {
			if mod, ok := m.modules.Module(id); ok {
				if m.isModuleDisabled(id) {
					return mod.Name() + " preferences (module disabled — still editable)"
				}
				return mod.Name() + " preferences"
			}
		}
		return ""
	}
	if s := m.selectedAdvancedSetting(); s != nil {
		return s.desc
	}
	return ""
}

// openModuleSettings opens a module's preferences screen from
// the Advanced Modules section, remembering the Advanced
// selection for the Esc chain back.
func (m *Model) openModuleSettings(id string) {
	if m.modules == nil {
		return
	}
	mod, ok := m.modules.Module(id)
	if !ok {
		return
	}
	state := &moduleSettingsState{
		moduleID:       id,
		section:        module.SettingsSection{Title: mod.Name()},
		advancedSel:    m.dialog.sel,
		advancedFilter: m.dialog.filter,
	}
	m.moduleSettings = state
	m.refreshModuleSettingsSection()
	m.dialog = Dialog{kind: dialogModuleSettings, sel: 0}
}

// refreshModuleSettingsSection re-asks the module for its rows
// (the module is the only source of truth for its values). A
// module without SettingsModule keeps the empty section — host
// rows only. A Settings error shows as the section note over
// the host rows instead of hiding the screen.
func (m *Model) refreshModuleSettingsSection() {
	state := m.moduleSettings
	if state == nil || m.modules == nil {
		return
	}
	mod, ok := m.modules.Module(state.moduleID)
	if !ok {
		return
	}
	sm, ok := mod.(module.SettingsModule)
	if !ok {
		state.section = module.SettingsSection{Title: mod.Name()}
		state.armedSettingID = ""
		return
	}
	host := m.taskHost().(moduleTaskHost)
	section, err := sm.Settings(m.startOptionsFor(host, mod.ID()))
	if err != nil {
		state.section = module.SettingsSection{
			Title: mod.Name(),
			Note:  "Could not read preferences: " + err.Error(),
		}
		state.armedSettingID = ""
		return
	}
	if section.Title == "" {
		section.Title = mod.Name()
	}
	state.section = section
	// A refresh that dropped (or un-confirmed) the armed row
	// disarms it: the second Enter must land on the row the
	// user armed, as declared now.
	if state.armedSettingID != "" {
		armed := false
		for _, r := range section.Rows {
			if r.ID == state.armedSettingID && r.Confirm {
				armed = true
				break
			}
		}
		if !armed {
			state.armedSettingID = ""
		}
	}
}

// composedModuleSettingRows is the module screen's full row
// list: host rows (Enabled, Version), the module's declared
// rows, then the Usage/Status view actions when they apply.
// While the module is disabled its declared rows (and Version)
// render muted; Enabled stays normal — it is the way back —
// and every row stays editable.
func (m *Model) composedModuleSettingRows() []composedSettingRow {
	state := m.moduleSettings
	if state == nil || m.modules == nil {
		return nil
	}
	mod, ok := m.modules.Module(state.moduleID)
	if !ok {
		return nil
	}
	disabled := m.isModuleDisabled(mod.ID())
	enabledValue := "on"
	if disabled {
		enabledValue = "off"
	}
	rows := []composedSettingRow{
		{host: "enabled", row: module.SettingRow{
			ID: "host:enabled", Label: "Enabled", Kind: module.SettingToggle,
			Value:       enabledValue,
			Description: "Off removes its commands, provider and tools at once and stops a running server, cancelling its tasks. Preferences stay editable while disabled.",
		}},
		{host: "version", row: module.SettingRow{
			ID: "host:version", Label: "Version", Kind: module.SettingInfo,
			Detail:      "v" + mod.Version() + " · compiled",
			Description: "The module is compiled into this binary. Removing it is deleting its package and its Register line, then rebuilding.",
			Muted:       disabled,
		}},
	}
	for _, r := range state.section.Rows {
		if disabled {
			r.Muted = true
		}
		rows = append(rows, composedSettingRow{row: r})
	}
	if _, ok := mod.(module.ProviderModule); ok {
		if _, ok := mod.(module.UsageFetcher); ok {
			rows = append(rows, composedSettingRow{host: "usage", row: module.SettingRow{
				ID: "host:usage", Label: "Usage", Kind: module.SettingAction,
				Description: "Plan, credit balances and usage windows for this provider.",
				Muted:       disabled,
			}})
		}
	}
	if sm, ok := mod.(module.ServerModule); ok {
		detail := "stopped"
		if st := m.effectiveServerStatus(sm.Status()); st.Running {
			detail = "running · " + st.Address
		}
		rows = append(rows, composedSettingRow{host: "status", row: module.SettingRow{
			ID: "host:status", Label: "Status", Kind: module.SettingAction,
			Detail:      detail,
			Description: "The server's state, address, clients and tasks, with the token URL copyable while running.",
			Muted:       disabled,
		}})
	}
	return rows
}

// visibleModuleSettingRows is the composed rows under the
// dialog filter (type-to-filter by label, like settings).
func (m *Model) visibleModuleSettingRows() []composedSettingRow {
	rows := m.composedModuleSettingRows()
	q := strings.ToLower(m.dialog.filter)
	if q == "" {
		return rows
	}
	var out []composedSettingRow
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r.row.Label), q) {
			out = append(out, r)
		}
	}
	return out
}

// selectedModuleSettingRow is the row under the selection.
func (m *Model) selectedModuleSettingRow() *composedSettingRow {
	rows := m.visibleModuleSettingRows()
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		return nil
	}
	return &rows[m.dialog.sel]
}

// moduleSettingsDialog builds the module preferences screen:
// the settings renderer (sections, detail right, description
// below, type-to-filter, mouse) over the composed rows, the
// section note as subtitle, and a footer naming the selected
// row's Enter verb.
func (m *Model) moduleSettingsDialog() *listDialog {
	state := m.moduleSettings
	if state == nil {
		return &listDialog{title: "Module", headerRight: "esc", indent: 4, empty: "Nothing to show"}
	}
	var sections []dialogSection
	for _, cr := range m.composedModuleSettingRows() {
		r := cr.row
		detail := r.Detail
		if detail == "" {
			detail = r.Value
		}
		detail = truncateWidth(detail, dialogWidth-14)
		labelText := r.Label
		danger := r.Danger
		if cr.host == "" && state.armedSettingID != "" && r.ID == state.armedSettingID {
			// Armed Confirm row: the /login destructive row.
			labelText = r.ConfirmLabel
			if labelText == "" {
				labelText = "Press Enter again to confirm"
			}
			danger = true
		}
		label := truncateWidth(labelText, dialogWidth-9-len([]rune(detail)))
		row := dialogRow{
			label:  label,
			detail: detail,
			danger: danger,
			muted:  r.Muted,
			action: "module-setting",
		}
		if len(sections) == 0 || sections[len(sections)-1].header != r.Section {
			sections = append(sections, dialogSection{header: r.Section})
		}
		sections[len(sections)-1].rows = append(sections[len(sections)-1].rows, row)
	}
	d := &listDialog{
		title:         state.section.Title,
		titleWhite:    true,
		headerRight:   "esc",
		indent:        4,
		subtitle:      truncateWidth(state.section.Note, dialogWidth-8),
		list:          flattenList(sections),
		maxVisible:    10,
		selValueWhite: true,
	}
	if sel := m.selectedModuleSettingRow(); sel != nil {
		desc := strings.TrimSpace(sel.row.Description)
		armed := sel.host == "" && state.armedSettingID != "" && sel.row.ID == state.armedSettingID
		if armed && strings.TrimSpace(sel.row.ConfirmDescription) != "" {
			desc = strings.TrimSpace(sel.row.ConfirmDescription)
		}
		if desc != "" {
			d.descLines = wrapText(desc, dialogWidth-8)
			if len(d.descLines) > 3 {
				d.descLines = d.descLines[:3]
			}
		}
		verb := ""
		switch sel.row.Kind {
		case module.SettingToggle, module.SettingChoice:
			verb = "change"
		case module.SettingText:
			verb = "edit"
		case module.SettingList:
			verb = "open"
		case module.SettingAction:
			verb = "run"
			if armed {
				verb = "confirm"
			}
		}
		if verb != "" {
			d.footer = &dialogFooter{
				left: []footerPart{{text: verb}, {text: " enter", muted: true}},
			}
			d.footerTrail = true
		}
	}
	return d
}

// rememberModuleSettingsSelection snapshots the module
// screen's selection before a sub-dialog opens over it.
func (m *Model) rememberModuleSettingsSelection() {
	if m.moduleSettings != nil && m.dialog.kind == dialogModuleSettings {
		m.moduleSettings.sel = m.dialog.sel
		m.moduleSettings.filter = m.dialog.filter
	}
}

// backToModuleSettings returns from a sub-dialog (or the
// prompt) to the module screen, section refreshed and
// selection kept.
func (m *Model) backToModuleSettings() {
	state := m.moduleSettings
	if state == nil {
		m.closeDialog()
		return
	}
	state.subReturn = false
	state.armedSettingID = ""
	m.modulePrompt = nil
	m.moduleList = nil
	m.moduleDialog = nil
	m.moduleUsage = nil
	m.refreshModuleSettingsSection()
	m.dialog = Dialog{kind: dialogModuleSettings, sel: state.sel, filter: state.filter}
	m.clampModuleSettingsSelection()
}

// clampModuleSettingsSelection keeps the selection inside the
// visible rows after a refresh shrank the list (Stop removes
// the Restart/Stop rows under the cursor).
func (m *Model) clampModuleSettingsSelection() {
	if m.dialog.kind != dialogModuleSettings {
		return
	}
	if n := len(m.visibleModuleSettingRows()); n == 0 {
		m.dialog.sel = 0
	} else if m.dialog.sel >= n {
		m.dialog.sel = n - 1
	}
	if m.dialog.sel < 0 {
		m.dialog.sel = 0
	}
}

// escFromModuleSettings is Esc on the module screen: back to
// Advanced with the selection where the module row was.
func (m *Model) escFromModuleSettings() {
	state := m.moduleSettings
	m.moduleSettings = nil
	if state == nil {
		m.openDialog(dialogAdvancedSettings)
		return
	}
	m.dialog = Dialog{kind: dialogAdvancedSettings, sel: state.advancedSel, filter: state.advancedFilter}
}

// moduleSettingEnter is Enter (or a click) on the module
// screen: host rows run host actions, declared rows dispatch
// by kind — toggle flips, choice cycles, text opens the
// generic prompt prefilled, action/list dispatch to the
// module, info does nothing. A Confirm action row is two-step:
// the first Enter arms it (nothing dispatched), the second
// Enter on the same row dispatches confirmed=true; Enter on
// any other row disarms and acts on that row normally.
func (m *Model) moduleSettingEnter() tea.Cmd {
	sel := m.selectedModuleSettingRow()
	if sel == nil || m.moduleSettings == nil {
		return nil
	}
	id := m.moduleSettings.moduleID
	if sel.host == "" && sel.row.Kind == module.SettingAction && sel.row.Confirm {
		if m.moduleSettings.armedSettingID != sel.row.ID {
			m.moduleSettings.armedSettingID = sel.row.ID
			return nil
		}
		m.moduleSettings.armedSettingID = ""
		return m.dispatchModuleSetting(sel.row.ID, "", true)
	}
	m.moduleSettings.armedSettingID = ""
	switch sel.host {
	case "enabled":
		// The same setModuleDisabled as /modules: disabling a
		// server stops it and cancels its tasks, and the
		// choice persists in modules.disabled.
		m.setModuleDisabled(id, sel.row.Value == "on")
		m.refreshModuleSettingsSection()
		m.clampModuleSettingsSelection()
		return m.takePendingModuleCmd()
	case "version":
		return nil
	case "usage":
		m.rememberModuleSettingsSelection()
		m.moduleSettings.subReturn = true
		return m.runAction("module-usage:" + id)
	case "status":
		m.rememberModuleSettingsSelection()
		m.moduleSettings.subReturn = true
		m.openModuleStatusDialog(id)
		return nil
	}
	switch sel.row.Kind {
	case module.SettingInfo:
		return nil
	case module.SettingToggle:
		next := "on"
		if sel.row.Value == "on" {
			next = "off"
		}
		return m.dispatchModuleSetting(sel.row.ID, next, false)
	case module.SettingChoice:
		if len(sel.row.Values) == 0 {
			return nil
		}
		next := sel.row.Values[0]
		for i, v := range sel.row.Values {
			if v == sel.row.Value {
				next = sel.row.Values[(i+1)%len(sel.row.Values)]
				break
			}
		}
		return m.dispatchModuleSetting(sel.row.ID, next, false)
	case module.SettingText:
		m.openModulePrompt(id, &module.TextPrompt{
			Title:   sel.row.Label,
			Initial: sel.row.Value,
			RowID:   sel.row.ID,
		}, true)
		return nil
	default: // action, list, and anything unknown: dispatch
		return m.dispatchModuleSetting(sel.row.ID, "", false)
	}
}

// dispatchModuleSetting sends one edit/action to the module
// and applies the result. It runs on the update loop, like a
// module command. A disabled module still receives preference
// edits (its screen stays editable); StartOptions carries
// ModuleDisabled so an action that needs the module live can
// refuse clearly.
func (m *Model) dispatchModuleSetting(rowID, value string, confirmed bool) tea.Cmd {
	state := m.moduleSettings
	if state == nil || m.modules == nil {
		return nil
	}
	mod, ok := m.modules.Module(state.moduleID)
	if !ok {
		return nil
	}
	sm, ok := mod.(module.SettingsModule)
	if !ok {
		return nil
	}
	state.armedSettingID = ""
	m.rememberModuleSettingsSelection()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	host := m.taskHost().(moduleTaskHost)
	result, err := sm.SettingAction(ctx, host, m.startOptionsFor(host, mod.ID()), rowID, value, confirmed)
	if err != nil {
		m.append(Message{Role: "system", Body: mod.Name() + ": " + err.Error()})
		m.resize()
		if m.dialog.kind == dialogModulePrompt && m.modulePrompt != nil {
			// A failed submit keeps the prompt open with the
			// error, like a validation failure.
			m.modulePrompt.prompt.Error = err.Error()
			m.modulePrompt.prompt.Confirm = false
			return nil
		}
		m.refreshModuleSettingsSection()
		if m.dialog.kind == dialogModuleSettings {
			m.clampModuleSettingsSelection()
		}
		return nil
	}
	return m.applyModuleSettingsResult(result)
}

// applyModuleSettingsResult folds one edit's result into the
// TUI: message to the transcript, status/strip to the strip
// (a stopped status cancels the module's remote tasks), the
// refreshed section redrawn keeping selection, and a
// sub-list/prompt/dialog opened over the module screen with
// Esc returning to it.
func (m *Model) applyModuleSettingsResult(result module.SettingsResult) tea.Cmd {
	state := m.moduleSettings
	if state == nil {
		return nil
	}
	state.armedSettingID = ""
	var cmds []tea.Cmd
	m.applyClientMigrations(result.ClientMigrations)
	if result.Trace != "" {
		m.appendModuleTrace(result.Trace, result.TraceActor, "")
	}
	if result.Message != "" {
		m.append(Message{Role: "system", Body: result.Message})
	}
	if result.Status != nil {
		st := *result.Status
		m.applyServerStatus(state.moduleID, st)
		if !st.Running {
			cmds = append(cmds, m.cancelAllModuleTasks(true))
		}
	}
	if result.Strip != nil {
		m.applyModuleStrip(state.moduleID, *result.Strip)
	}
	if result.Section != nil {
		state.section = *result.Section
		if state.section.Title == "" {
			if mod, ok := m.modules.Module(state.moduleID); ok {
				state.section.Title = mod.Name()
			}
		}
	} else if result.Dialog == nil && result.List == nil && result.Prompt == nil {
		m.refreshModuleSettingsSection()
	}
	switch {
	case result.Prompt != nil:
		m.openModulePrompt(state.moduleID, result.Prompt, true)
	case result.List != nil:
		state.subReturn = true
		m.modulePrompt = nil
		m.openModuleListDialog(state.moduleID, *result.List)
	case result.Dialog != nil:
		state.subReturn = true
		m.modulePrompt = nil
		m.openModuleCommandDialog(state.moduleID, *result.Dialog)
	default:
		// Stay on (or return to) the module screen.
		state.subReturn = false
		m.modulePrompt = nil
		m.dialog = Dialog{kind: dialogModuleSettings, sel: state.sel, filter: state.filter}
		m.clampModuleSettingsSelection()
	}
	m.resize()
	cmds = append(cmds, m.armModuleServerTick(), m.takePendingModuleCmd())
	return tea.Batch(cmds...)
}

// openModulePrompt opens the generic text prompt over the
// current view (the rename prompt's rows, plus the error/note
// lines). fromSettings marks a settings text row's prompt;
// a prompt opened while a list dialog is showing remembers
// that list for Esc; a prompt re-opened over itself (the
// armed Note, a validation Error) keeps the return target it
// already had.
func (m *Model) openModulePrompt(moduleID string, prompt *module.TextPrompt, fromSettings bool) {
	state := &modulePromptState{
		moduleID:     moduleID,
		prompt:       prompt,
		value:        prompt.Initial,
		cursor:       len([]rune(prompt.Initial)),
		fromSettings: fromSettings,
	}
	switch {
	case m.dialog.kind == dialogModulePrompt && m.modulePrompt != nil:
		state.fromSettings = m.modulePrompt.fromSettings
		state.returnList = m.modulePrompt.returnList
		state.returnSel = m.modulePrompt.returnSel
	case m.dialog.kind == dialogModuleList && m.moduleList != nil:
		state.returnList = m.moduleList
		state.returnSel = m.dialog.sel
	}
	if state.fromSettings && m.moduleSettings != nil {
		m.rememberModuleSettingsSelection()
		m.moduleSettings.subReturn = true
	}
	m.modulePrompt = state
	m.dialog = Dialog{kind: dialogModulePrompt}
}

// escFromModulePrompt is Esc on the prompt: back to the list
// it came from (selection kept), back to the module screen
// for a settings prompt, closed otherwise. The armed
// confirmation dies with the prompt.
func (m *Model) escFromModulePrompt() {
	state := m.modulePrompt
	m.modulePrompt = nil
	switch {
	case state != nil && state.returnList != nil:
		m.moduleList = state.returnList
		m.dialog = Dialog{kind: dialogModuleList, sel: state.returnSel}
	case state != nil && state.fromSettings && m.moduleSettings != nil:
		m.backToModuleSettings()
	default:
		m.closeDialog()
	}
}

// handleModulePromptKey runs the prompt's keys: typing edits
// (and disarms an armed Note / clears an Error — the
// confirmation is submitting the same text again), Enter
// submits the text to the module, Esc returns to where the
// prompt came from.
func (m *Model) handleModulePromptKey(msg tea.KeyMsg) tea.Cmd {
	state := m.modulePrompt
	if state == nil || state.prompt == nil {
		m.closeDialog()
		return nil
	}
	switch msg.String() {
	case "esc":
		m.escFromModulePrompt()
		return nil
	case "enter":
		if state.fromSettings && state.returnList == nil {
			return m.dispatchModuleSetting(state.prompt.RowID, state.value, state.prompt.Confirm)
		}
		return m.dispatchModulePrompt(state.value, state.prompt.Confirm)
	}
	before := state.value
	state.value, state.cursor = promptEdit(state.value, state.cursor, msg)
	if state.value != before {
		state.prompt.Note = ""
		state.prompt.Error = ""
		state.prompt.Confirm = false
	}
	return nil
}

// dispatchModulePrompt sends one submitted prompt text to its
// module (PromptModule.PromptAction) and applies the result
// like a list action's: the prompt again (armed Note/Error),
// the list refreshed, a dialog, or a message. A disabled
// module's prompt still submits when it came from its
// settings screen's sub-list (the registry on disk is edited
// while disabled), like runModuleListAction.
func (m *Model) dispatchModulePrompt(value string, confirmed bool) tea.Cmd {
	state := m.modulePrompt
	if state == nil || m.modules == nil {
		return nil
	}
	mod, ok := m.modules.Module(state.moduleID)
	if !ok {
		return nil
	}
	fromSettings := m.moduleSettings != nil && m.moduleSettings.subReturn &&
		m.moduleSettings.moduleID == mod.ID()
	if m.isModuleDisabled(mod.ID()) && !fromSettings {
		return nil
	}
	pm, ok := mod.(module.PromptModule)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	host := m.taskHost().(moduleTaskHost)
	result, err := pm.PromptAction(ctx, host, m.startOptionsFor(host, mod.ID()), state.prompt.RowID, value, confirmed)
	if err != nil {
		// A failed submit keeps the prompt open with the
		// error, like a validation failure.
		m.append(Message{Role: "system", Body: mod.Name() + ": " + err.Error()})
		state.prompt.Error = err.Error()
		state.prompt.Confirm = false
		m.resize()
		return nil
	}
	return m.applyModuleCommandResult(mod.ID(), result)
}

// modulePromptRows builds the prompt's rows: the rename
// prompt's layout, with the armed-confirmation Note (warning
// colour) and/or validation Error (error colour) wrapped
// between the input and the Submit button.
func (m *Model) modulePromptRows() []string {
	state := m.modulePrompt
	if state == nil || state.prompt == nil {
		return m.promptDialogRows("Module", "", "", 0)
	}
	var extra []promptExtraLine
	if state.prompt.Note != "" {
		for _, line := range wrapText(state.prompt.Note, dialogWidth-6) {
			extra = append(extra, promptExtraLine{text: line, note: true})
		}
	}
	if state.prompt.Error != "" {
		for _, line := range wrapText(state.prompt.Error, dialogWidth-6) {
			extra = append(extra, promptExtraLine{text: line})
		}
	}
	value := state.value
	if state.prompt.Secret {
		// Masked like /login's API-key paste: • per rune, same
		// length so the cursor math holds.
		value = strings.Repeat("•", len([]rune(value)))
	}
	return m.promptDialogRowsExtra(state.prompt.Title, state.prompt.Placeholder, value, state.cursor, extra)
}
