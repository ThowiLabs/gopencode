package tui

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// Dialog state wiring: which dialog is open, what it shows, and what
// Enter does. All content is cloned from the real ocd captures; the
// actions are visual-only (stage 1: no LLM, no providers, no browser).

func (m *Model) openDialog(kind dialogKind) {
	m.dialog = Dialog{kind: kind, sel: 0, filter: ""}
	// A delete armed in the session list dies with the dialog
	// (ocd keeps the armed id in the dialog's data).
	m.deleteArmed = ""
	if kind == dialogSettings {
		// The Permissions row shows the saved mode, not always
		// "prompt": the mode may have changed in the Advanced
		// screen since the model started, and the base dialog is
		// rebuilt from m.settings on every open.
		m.syncSettingsPermissionsRow()
	}
	if kind == dialogModels {
		// Snapshot the favorites as of opening: ocd's
		// free_models_dialog sorts by this snapshot, so toggling
		// a favorite inside the dialog does not reorder the list.
		m.modelsPriority = favoriteKeys(m.prefs.Favorite)
	}
	// The selection starts on the current value (the row with the
	// ▪ marker: current agent/model/theme), else on the first row
	// (ocd: the theme dialog opens on "opencode", the agents dialog
	// on the current agent, the models dialog on the current model).
	// In the connected models picker ocd's Select focuses the
	// first PLAIN option whose value is the current model key:
	// Favorites/Recent copies have value "section:<key>" and
	// never match, so when the current model is sectioned the
	// selection stays on the first row and no ▪ is shown.
	if rows := m.dialogRows(); len(rows) > 0 {
		if kind == dialogModels && m.hasConfiguredProviders() {
			cur := m.currentModelKey()
			for i, r := range rows {
				if !strings.HasPrefix(r.action, "model:") {
					continue
				}
				if k, ok := modelActionKey(r.action); ok && k == cur {
					m.dialog.sel = i
					break
				}
			}
		} else {
			for i, r := range rows {
				if r.marker {
					m.dialog.sel = i
					break
				}
			}
		}
	}
}

func (m *Model) closeDialog() {
	m.dialog = Dialog{kind: dialogNone}
	m.deleteArmed = ""
	m.renameTarget = ""
	// A module-command dialog's state dies with it; closing it
	// never stops a server the command started.
	m.moduleDialog = nil
	m.moduleList = nil
	m.modulePrompt = nil
	// The module preferences screen dies with a full close too
	// (Esc back through the chain clears it step by step
	// instead — module_settings.go).
	m.moduleSettings = nil
	// A pending rewind confirmation is dropped with the dialog:
	// a stale plan must never be confirmed later.
	m.rewindSelected = ""
	m.rewindPlan = nil
	m.rewindCkpt = nil
}

// currentDialog builds the list dialog for the open dialog kind.
func (m *Model) currentDialog() *listDialog {
	switch m.dialog.kind {
	case dialogDiffSource:
		if m.diff == nil {
			return nil
		}
		return m.diffSourceDialog()
	case dialogPalette:
		return &listDialog{
			title: "Search commands", headerRight: "esc", indent: 4,
			list:          flattenList(paletteDef()),
			trailingBlank: true,
		}
	case dialogHelp:
		// Body wraps at the dialog width minus indent 3 and the
		// 2-cell right margin (ocd: line 1 ends "...commands").
		body := wrapText("Press ctrl+p to see all available actions and commands in any context.", dialogWidth-5)
		d := &listDialog{
			title: "Help", titleWhite: true, headerRight: "esc/enter", indent: 3,
			footer: &dialogFooter{
				right: []footerPart{{text: "ok"}, {text: " enter", muted: true}},
			},
			// The footer band is [blank, content, blank]: its
			// trailing blank is dialog row 16 (bg #202020).
			footerTrail: true,
		}
		// The help body is rendered as text rows, not list items.
		d.list = nil
		d.helpBody = body
		return d
	case dialogCredits:
		return creditsDialog()
	case dialogAgents:
		def := agentsDef()
		for i := range def[0].rows {
			def[0].rows[i].marker = def[0].rows[i].label == m.cur().mode
		}
		return &listDialog{
			title: "Search agents", headerRight: "esc", indent: 4,
			list:          flattenList(def),
			trailingBlank: true,
		}
	case dialogModels:
		if m.hasConfiguredProviders() {
			// ocd's connected picker (commands.rs
			// model_dialog_nd): title "Search models" (the
			// search input: muted placeholder, the typed filter
			// in white), no subtitle, no search row, no info
			// line, a blank row between the list and the footer
			// band, footer "connect integration ctrl+a".
			def := m.modelsDef()
			d := &listDialog{
				title: "Search models", headerRight: "esc", indent: 4,
				searchInTitle: true,
				preFiltered:   strings.TrimSpace(m.dialog.filter) != "",
				footer: &dialogFooter{
					left:  []footerPart{{text: "connect integration"}, {text: " ctrl+a", muted: true}},
					right: []footerPart{{text: "favorite"}, {text: " ctrl+f", muted: true}},
				},
				footerTrail:    true,
				preFooterBlank: true,
				list:           flattenList(def),
				maxVisible:     10,
			}
			// A background refresh in flight, or one that
			// failed, is shown as a note under the list
			// (provider.go): the saved list stays visible
			// either way.
			if note := m.modelsRefreshNote(); note != "" {
				d.desc = note
			}
			if rows := visibleListRows(d, m.dialog.filter); m.dialog.sel >= 0 && m.dialog.sel < len(rows) && rows[m.dialog.sel].fav {
				d.footer.right[0].text = "unfavorite"
			}
			return d
		}
		def := m.modelsDef()
		d := &listDialog{
			title: "Search models", headerRight: "esc", indent: 4,
			searchInTitle: true,
			footer: &dialogFooter{
				left: []footerPart{{text: "connect integration"}, {text: " ctrl+a", muted: true}},
			},
			footerTrail:    true,
			preFooterBlank: true,
			list:           flattenList(def),
			maxVisible:     10,
		}
		d.empty = "No models available — connect a provider with /login"
		return d
	case dialogModules:
		// /modules (modules.go): the compiled-in modules, one
		// row each — name, version, origin and state. Enter
		// opens the usage view for a provider module that
		// reports one, the status view for a server module;
		// ctrl+t toggles any module (disable/enable without a
		// rebuild; disabling a server stops it). With no
		// modules registered the dialog says so: the app is
		// unchanged when no module is compiled in. The footer's
		// Enter label follows the selected row.
		list := flattenList(m.modulesDef())
		enterLabel := "usage"
		if rows := visibleListRows(&listDialog{list: list}, m.dialog.filter); m.dialog.sel >= 0 && m.dialog.sel < len(rows) {
			switch {
			case strings.HasPrefix(rows[m.dialog.sel].action, "module-status:"):
				enterLabel = "status"
			case strings.HasPrefix(rows[m.dialog.sel].action, "toggle-module:"):
				enterLabel = "toggle"
			}
		}
		d := &listDialog{
			title: "Search modules", headerRight: "esc", indent: 4,
			list: list,
			footer: &dialogFooter{
				left:  []footerPart{{text: enterLabel}, {text: " enter", muted: true}},
				right: []footerPart{{text: "toggle"}, {text: " ctrl+t", muted: true}},
			},
			maxVisible:    10,
			trailingBlank: true,
		}
		d.empty = "No modules installed"
		return d
	case dialogModuleUsage:
		return m.moduleUsageDialog()
	case dialogModuleList:
		// A module's interactive list (the /tunnels list,
		// module_host.go): rows the module owns, Enter
		// copies/raises, x stops, Esc closes.
		return m.moduleListDialog()
	case dialogTheme:
		def := themesDef()
		for i := range def[0].rows {
			def[0].rows[i].marker = def[0].rows[i].label == m.theme
		}
		return &listDialog{
			title: "Search themes", headerRight: "esc", indent: 4,
			list:          flattenList(def),
			maxVisible:    10,
			trailingBlank: true,
		}
	case dialogAuth:
		return &listDialog{
			title: "Connect an integration", titleWhite: true, headerRight: "esc", indent: 4,
			searchRow: true,
			list:      flattenList(m.authDef()),
			// A saved custom provider deletes with ctrl+d
			// (two-step confirm, like the session list):
			// the hint is muted when there is nothing to
			// delete. Module providers are never deletable.
			footer: &dialogFooter{
				right: []footerPart{{text: "delete", muted: !m.hasDeletableProviders()}, {text: " ctrl+d", muted: true}},
			},
			footerTrail: true,
			// The list is short now — only the "Custom" and
			// "Modules" sections remain (the dead Popular /
			// Services rows were removed by user order, a
			// deliberate deviation from ocd 1:1) — so it
			// usually fits in ocd's 10-line window whole.
			maxVisible:    10,
			trailingBlank: true,
		}
	case dialogSettings:
		def := settingsDef(m.settings, m.dialog.filter)
		d := &listDialog{
			title: "Search settings", headerRight: "esc", indent: 4,
			// No "Search" row in ocd's settings dialog (the header
			// already says "Search settings"); the list starts
			// directly with the first section.
			list:          flattenList(def),
			maxVisible:    10,
			selValueWhite: true,
		}
		if s := m.selectedSetting(); s != nil {
			d.desc = s.desc
		}
		return d
	case dialogAdvancedSettings:
		// The gopencode-only extended settings screen
		// (advanced.go): same style as the base settings dialog
		// — sections, cycling values, description of the
		// selected row — over the advanced registry, with the
		// Modules section appended at the end
		// (module_settings.go). The base /settings screen is
		// not touched.
		def := m.advancedDef()
		d := &listDialog{
			title: "Search advanced settings", headerRight: "esc", indent: 4,
			list:          flattenList(def),
			maxVisible:    10,
			selValueWhite: true,
		}
		d.desc = m.advancedRowDescription()
		return d
	case dialogModuleSettings:
		// A module's preferences screen (module_settings.go).
		return m.moduleSettingsDialog()
	case dialogSessions:
		// ocd's session list (ctrl+x l): ocd's Large dialog (88
		// wide), title "Search sessions in <project>", no search
		// row, section "Today", one row per session (ocd's
		// display_title: the custom title when renamed, else
		// "New session - <ISO created>") with ▪ on the active
		// one, footer "delete ctrl+d rename ctrl+r". Sessions
		// are listed most recent first.
		// Only sessions with content are listed (ocd only
		// persists a session once it has a message); with none,
		// the dialog says "No sessions available". The list
		// also covers stored sessions that are not open as
		// tabs (persist.go: sessionListEntries) — a closed
		// tab stays closed on startup, but it is still listed
		// here and can be reopened.
		// The typed filter searches titles AND message text:
		// a session matches when its title or any message
		// body/detail contains the query. The dialog is
		// preFiltered then, so the label-only filter in
		// visibleListRows does not drop body-only matches.
		var rows []dialogRow
		q := strings.ToLower(strings.TrimSpace(m.dialog.filter))
		for _, e := range m.sessionListEntries(q) {
			row := dialogRow{
				label:  e.label,
				action: "session:" + e.id,
				marker: e.marker,
			}
			if m.deleteArmed == e.id {
				// First ctrl+d arms the delete (ocd's
				// session_options): the row shows "Press ctrl+d
				// again to confirm" in the destructive style.
				row.label = "Press ctrl+d again to confirm"
				row.danger = true
			}
			rows = append(rows, row)
		}
		// The list is always this directory's sessions: the
		// title names the project, and there is no scope to
		// toggle (startup restores only this directory).
		title := "Search sessions in " + filepath.Base(m.cwd)
		d := &listDialog{
			title: title, headerRight: "esc", indent: 4,
			width: 88, preFiltered: q != "",
			footer: &dialogFooter{
				// ocd joins footer hint groups with pad(2): the
				// gap between "ctrl+d" and "rename" is 3 spaces
				// (2 pad + the group's leading space). With no
				// sessions listed, delete/rename are muted
				// (disabled in ocd).
				right: []footerPart{{text: "delete", muted: len(rows) == 0}, {text: " ctrl+d", muted: true}, {text: "   rename", muted: len(rows) == 0}, {text: " ctrl+r", muted: true}},
			},
			footerTrail:    true,
			preFooterBlank: true,
		}
		if len(rows) == 0 {
			d.empty = "No sessions available"
			if q != "" {
				d.empty = "No sessions match \"" + m.dialog.filter + "\""
			}
		} else {
			d.list = flattenList([]dialogSection{
				{header: "Today", rows: rows},
			})
		}
		return d
	case dialogRewind:
		// /rewind checkpoint list (rewind.go): ocd's Large dialog
		// (88 wide), one row per checkpoint — time + the user
		// message that started the turn, detail "N files" (and
		// "· shell" when the turn also ran shell commands, which
		// are not covered). Without compaction, only checkpoints
		// whose message index still exists in the current
		// transcript are listed (openRewindDialog filters them);
		// after compaction every checkpoint is listed, since
		// their stored indices no longer line up with the
		// transcript. With none, the dialog says so.
		var rows []dialogRow
		for _, ck := range m.rewindList {
			detail := fmt.Sprintf("%d file(s)", rewindCoveredCount(ck))
			if ck.ShellUsed {
				detail += " · shell"
			}
			rows = append(rows, dialogRow{
				label:  rewindCheckpointLabel(ck),
				detail: detail,
				action: "rewind:" + ck.ID,
			})
		}
		d := &listDialog{
			title: "Rewind to a checkpoint", headerRight: "esc", indent: 4,
			width: 88,
			footer: &dialogFooter{
				left:  []footerPart{{text: "restore"}, {text: " enter", muted: true}},
				right: []footerPart{{text: "cancel"}, {text: " esc", muted: true}},
			},
			footerTrail:    true,
			preFooterBlank: true,
		}
		if len(rows) == 0 {
			if m.dialog.emptyNote != "" {
				d.empty = m.dialog.emptyNote
			} else {
				d.empty = "No checkpoints yet — file changes are snapshotted per turn"
			}
		} else {
			d.list = flattenList([]dialogSection{
				{header: "Checkpoints", rows: rows},
			})
		}
		return d
	case dialogRewindActions:
		// /rewind action menu for one checkpoint (rewind.go,
		// Claude Code's menu): what to do with this
		// checkpoint. The code restores only appear when the
		// checkpoint has covered files (rewindActionRows);
		// with none, only the conversation and summary actions
		// show. Enter runs the action, Esc goes back to the
		// checkpoint list.
		if m.rewindCkpt == nil {
			return nil
		}
		return &listDialog{
			title: "Rewind to " + rewindCheckpointLabel(*m.rewindCkpt), headerRight: "esc", indent: 4,
			width: 88,
			footer: &dialogFooter{
				left:  []footerPart{{text: "select"}, {text: " enter", muted: true}},
				right: []footerPart{{text: "back"}, {text: " esc", muted: true}},
			},
			footerTrail:    true,
			preFooterBlank: true,
			list:           flattenList([]dialogSection{{rows: rewindActionRows(*m.rewindCkpt)}}),
		}
	case dialogRewindConfirm:
		// /rewind confirmation (rewind.go): a TextDialog with
		// the restore plan — each file action with its conflict
		// warning, the uncovered files, the shell note — and the
		// truncation the rewind will do. Enter rewinds, Esc
		// cancels; the rows are not selectable.
		if m.rewindPlan == nil {
			return nil
		}
		var body []string
		for _, line := range rewindConfirmLines(m.rewindPlan) {
			body = append(body, wrapText(line, 88-5)...)
		}
		verb := "rewind"
		switch m.rewindPlan.Mode {
		case "code":
			verb = "restore code"
		case "conv":
			verb = "truncate"
		}
		return &listDialog{
			title: "Rewind", titleWhite: true,
			headerRight: "esc", indent: 4, width: 88,
			footer: &dialogFooter{
				left:  []footerPart{{text: verb}, {text: " enter", muted: true}},
				right: []footerPart{{text: "cancel"}, {text: " esc", muted: true}},
			},
			footerTrail: true,
			helpBody:    body,
		}
	case dialogGoalConfirm:
		// /goal activation (goal.go): the permission panel for
		// the long-task budget, shown when permissions are not
		// full access. Enter starts the mission, Esc cancels.
		var body []string
		for _, line := range []string{
			"Start this mission?",
			"",
			m.pendingGoal,
			"",
			"The agent works until it verifies every part and calls goal_complete with evidence, or reports goal_blocked. A plain answer does not end it.",
			fmt.Sprintf("Budget: %d tool rounds (renewable with /goal resume). Esc interrupts and pauses the mission.", goalRoundBudget),
		} {
			body = append(body, wrapText(line, 88-5)...)
		}
		return &listDialog{
			title: "Mission", titleWhite: true,
			headerRight: "esc", indent: 4, width: 88,
			footer: &dialogFooter{
				left:  []footerPart{{text: "start mission"}, {text: " enter", muted: true}},
				right: []footerPart{{text: "cancel"}, {text: " esc", muted: true}},
			},
			footerTrail: true,
			helpBody:    body,
		}
	}
	return nil
}

// sessionMatchesQuery reports whether a session matches a
// /sessions search query (already lower-cased): its title or any
// message body/detail contains it. The match is over the full
// transcript, so a session is found by what was said in it, not
// just by its title.
func sessionMatchesQuery(s Session, q string) bool {
	if strings.Contains(strings.ToLower(s.displayTitle()), q) {
		return true
	}
	for _, msg := range s.messages {
		if strings.Contains(strings.ToLower(msg.Body), q) || strings.Contains(strings.ToLower(msg.Detail), q) {
			return true
		}
	}
	return false
}

// selectedSetting returns the setting under the dialog selection.
// It works directly on the settings list (not through dialogRows) to
// avoid recursing into currentDialog.
func (m *Model) selectedSetting() *setting {
	if m.dialog.kind != dialogSettings {
		return nil
	}
	q := strings.ToLower(m.dialog.filter)
	var visible []*setting
	for i := range m.settings {
		if q != "" && !strings.Contains(strings.ToLower(m.settings[i].title), q) {
			continue
		}
		visible = append(visible, &m.settings[i])
	}
	if m.dialog.sel < 0 || m.dialog.sel >= len(visible) {
		return nil
	}
	return visible[m.dialog.sel]
}

// visibleListRows returns the filtered selectable rows of a built
// list dialog (section headers are not selectable). A preFiltered
// dialog (the connected models picker with a filter) already did
// its own matching (name or provider name), so the label filter
// does not run again.
func visibleListRows(d *listDialog, filter string) []dialogRow {
	if d == nil {
		return nil
	}
	var out []dialogRow
	q := strings.ToLower(filter)
	if d.preFiltered {
		q = ""
	}
	for _, l := range d.list {
		if l.kind != lineItem {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(l.row.label), q) {
			continue
		}
		out = append(out, l.row)
	}
	return out
}

// dialogRows returns the filtered selectable rows of the open dialog.
func (m *Model) dialogRows() []dialogRow {
	if m.dialog.kind == dialogExport {
		return m.exportRows()
	}
	return visibleListRows(m.currentDialog(), m.dialog.filter)
}

// dialogRenderRows builds the open dialog's rows for overlay.
func (m *Model) dialogRenderRows() []string {
	rows, _ := m.dialogRenderRowsWithMap()
	return rows
}

// dialogRenderRowsWithMap is dialogRenderRows plus, for each
// rendered row, the index of the selectable row it shows (-1 for
// headers, blanks and other non-selectable rows). Mouse hit-testing
// uses it to map a click to a dialog row.
func (m *Model) dialogRenderRowsWithMap() ([]string, []int) {
	if m.dialog.kind == dialogDiffHelp {
		// The diff shortcuts dialog has no selectable rows.
		rows := m.diffHelpRows()
		sel := make([]int, len(rows))
		for i := range sel {
			sel[i] = -1
		}
		return rows, sel
	}
	if m.dialog.kind == dialogBtw {
		// The /btw prompt has no selectable rows (a click inside
		// does nothing; a click outside closes it, like rename).
		rows := m.promptDialogRows("/btw", "Ask anything", m.btwValue, m.btwCursor)
		sel := make([]int, len(rows))
		for i := range sel {
			sel[i] = -1
		}
		return rows, sel
	}
	if m.dialog.kind == dialogModuleAuth {
		// The paste-key prompt has no selectable rows. The key
		// shows masked (• per rune, same length so the cursor
		// math holds): a pasted key must never be readable on
		// screen, like the provider form's API key field.
		rows := m.moduleAuthRenderRows()
		sel := make([]int, len(rows))
		for i := range sel {
			sel[i] = -1
		}
		return rows, sel
	}
	if m.dialog.kind == dialogModuleBrowserLogin {
		// The browser-login dialog has no selectable rows
		// either: the URL, the wait status and the masked paste
		// field (module_login.go).
		rows := m.moduleBrowserLoginRenderRows()
		sel := make([]int, len(rows))
		for i := range sel {
			sel[i] = -1
		}
		return rows, sel
	}
	if m.dialog.kind == dialogModuleCommand {
		// The module-command dialog (module_host.go): text
		// lines and a Copy link / Close button row, no
		// selectable list rows.
		rows := m.moduleCommandDialogRows()
		sel := make([]int, len(rows))
		for i := range sel {
			sel[i] = -1
		}
		return rows, sel
	}
	if m.dialog.kind == dialogExport {
		return m.exportRenderRowsWithMap()
	}
	if m.dialog.kind == dialogExportResult {
		rows := m.exportResultRenderRows()
		sel := make([]int, len(rows))
		for i := range sel {
			sel[i] = -1
		}
		return rows, sel
	}
	if m.dialog.kind == dialogCustomProvider {
		// The custom-provider form has no selectable list rows:
		// the map carries the field/submit row indexes for mouse
		// hit-testing instead.
		rows, rowMap := m.customFormRowsWithMap()
		sel := make([]int, len(rows))
		for i, idx := range rowMap {
			sel[i] = idx
		}
		return rows, sel
	}
	if m.dialog.kind == dialogRename {
		// The rename prompt has no selectable rows (a click
		// inside does nothing; a click outside closes it).
		rows := m.renameRenderRows()
		sel := make([]int, len(rows))
		for i := range sel {
			sel[i] = -1
		}
		return rows, sel
	}
	if m.dialog.kind == dialogModulePrompt {
		// The generic module text prompt, like rename.
		rows := m.modulePromptRows()
		sel := make([]int, len(rows))
		for i := range sel {
			sel[i] = -1
		}
		return rows, sel
	}
	d := m.currentDialog()
	if d == nil {
		return nil, nil
	}
	// The renderer needs the filtered list for selection/windowing.
	if m.dialog.kind == dialogSettings {
		// settingsDef already filtered; rebuild the flat list.
		d.list = flattenList(settingsDef(m.settings, m.dialog.filter))
	} else if m.dialog.kind == dialogAdvancedSettings {
		// Same rebuild over the advanced registry plus the
		// Modules section (advancedDef already filtered).
		d.list = flattenList(m.advancedDef())
	} else if !d.preFiltered {
		// Filter the flat list by the dialog filter.
		q := strings.ToLower(m.dialog.filter)
		if q != "" {
			var filtered []listLine
			for _, l := range d.list {
				if l.kind == lineItem && !strings.Contains(strings.ToLower(l.row.label), q) {
					continue
				}
				filtered = append(filtered, l)
			}
			// Drop section headers left empty by the filter.
			var pruned []listLine
			for i, l := range filtered {
				if l.kind == lineSection {
					// Keep the header only if a following item exists
					// before the next header/blank.
					keep := false
					for j := i + 1; j < len(filtered); j++ {
						if filtered[j].kind == lineItem {
							keep = true
							break
						}
						if filtered[j].kind == lineSection {
							break
						}
					}
					if !keep {
						continue
					}
				}
				pruned = append(pruned, l)
			}
			d.list = pruned
		}
	}
	return renderListDialogWithMap(d, m.dialog.sel, m.dialog.filter)
}

// runDialogAction runs the selected row's action. It returns a
// command when the action needs one (toggling the Mouse setting
// enables/disables mouse capture). Clicking an export option row
// only selects it (ocd's Select: the value changes with ←/→/space,
// not with a click).
func (m *Model) runDialogAction() tea.Cmd {
	if m.dialog.kind == dialogExport {
		return nil
	}
	if m.dialog.kind == dialogModuleList {
		// A click on a module list row is its Enter
		// (copy/raise); the dialog stays open.
		return m.moduleListEnter()
	}
	if m.dialog.kind == dialogModuleSettings {
		// A click on a module preferences row is its Enter.
		return m.moduleSettingEnter()
	}
	rows := m.dialogRows()
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		m.closeDialog()
		return nil
	}
	action := rows[m.dialog.sel].action
	return m.runAction(action)
}

// runAction executes a dialog/palette action by name. It returns a
// command when the action needs one (the Mouse setting toggle).
func (m *Model) runAction(action string) tea.Cmd {
	switch {
	case action == "close":
		m.closeDialog()
	case strings.HasPrefix(action, "diff-source:"):
		// The diff source select: switch the viewer's mode
		// (ocd diff_source_selected). setDiffSource also swaps
		// the file set: the git sources show the branch diff,
		// "Last turn" shows the previous turn's files rebuilt
		// from the messages.
		if m.diff != nil {
			m.setDiffSource(strings.TrimPrefix(action, "diff-source:"))
		}
		m.closeDialog()
	case strings.HasPrefix(action, "toggle-module:"):
		// The /modules list (modules.go): ctrl+t (or Enter on a
		// module with nothing else to show) toggles any module,
		// provider or server. The dialog stays open so the
		// state flip is visible; the next render rebuilds the
		// rows. Disabling a server stops it and cancels its
		// tasks (the pending command carries any steer delivery).
		id := strings.TrimPrefix(action, "toggle-module:")
		if m.modules != nil {
			if _, ok := m.modules.Module(id); ok {
				m.setModuleDisabled(id, !m.isModuleDisabled(id))
				return m.takePendingModuleCmd()
			}
		}
	case strings.HasPrefix(action, "module-status:"):
		// The /modules list: Enter on a server module opens its
		// status view (module_host.go).
		m.openModuleStatusDialog(strings.TrimPrefix(action, "module-status:"))
	case strings.HasPrefix(action, "module-usage:"):
		// The /modules list (modules.go): Enter on a provider
		// module opens its usage view. The fetch runs in the
		// background (the returned command) and the dialog
		// fills in when it lands; until then it says it is
		// fetching.
		id := strings.TrimPrefix(action, "module-usage:")
		if m.modules != nil {
			if mod, ok := m.modules.Provider(id); ok {
				if _, ok := mod.(module.UsageFetcher); ok {
					m.moduleUsage = &moduleUsageView{moduleID: id, moduleName: mod.Name(), loading: true}
					m.openDialog(dialogModuleUsage)
					return m.fetchModuleUsageCmd(id)
				}
			}
		}
	case action == "models":
		return m.openModelsDialog()
	case action == "auth":
		m.openDialog(dialogAuth)
	case action == "custom-provider":
		// The auth dialog's "Add custom provider" row opens the
		// custom-provider form (gopencode-only flow; ocd adds
		// providers in config).
		m.openCustomProviderForm()
	case strings.HasPrefix(action, "edit-provider:"):
		// The auth dialog's row for a saved custom provider
		// opens the edit form prefilled with its values
		// (provider.go): a tunnel URL that changed can be fixed
		// in place, and saving re-fetches its model list.
		if p := m.findCustomProvider(strings.TrimPrefix(action, "edit-provider:")); p != nil {
			m.openCustomProviderEditForm(*p)
		}
	case strings.HasPrefix(action, "module-auth:"):
		// The auth dialog's row for a provider module opens
		// the paste-key prompt (modules.go): the key is saved
		// to modulekeys.json, never shown back.
		if m.modules != nil {
			if mod, ok := m.modules.Provider(strings.TrimPrefix(action, "module-auth:")); ok {
				m.openModuleAuthDialog(mod.ID())
			}
		}
	case strings.HasPrefix(action, "module-browser-login:"):
		// The auth dialog's browser-login row for a provider
		// module starts the Studio login (module_login.go):
		// the callback server binds first, then the browser
		// opens, then the dialog waits for the key (or a
		// pasted one). A start failure is reported in the
		// transcript instead of opening a dead dialog.
		id := strings.TrimPrefix(action, "module-browser-login:")
		if m.modules != nil {
			if mod, ok := m.modules.Provider(id); ok {
				if starter, ok := mod.(module.BrowserLoginStarter); ok {
					attempt, err := starter.StartBrowserLogin()
					if err != nil {
						m.append(Message{Role: "system", Body: mod.Name() + " browser login could not start: " + err.Error()})
						break
					}
					opened := openBrowser(attempt.URL()) == nil
					m.openModuleBrowserLoginDialog(id, attempt, opened)
					return m.waitModuleBrowserLoginCmd(id, attempt, mod)
				}
			}
		}
	case action == "settings":
		m.openDialog(dialogSettings)
	case action == "credits":
		m.openDialog(dialogCredits)
	case action == "sessions":
		m.openDialog(dialogSessions)
	case action == "new":
		// A new session (palette "New session", tab menu, " + ").
		m.closeDialog()
		m.newSessionTab()
	case action == "clear":
		m.cur().messages = nil
		m.closeDialog()
		m.resize()
	case strings.HasPrefix(action, "session:"):
		// The session list dialog: switch to that session,
		// or open it from the store when it is not a tab
		// (a closed tab, or a legacy untagged session).
		id := strings.TrimPrefix(action, "session:")
		m.closeDialog()
		if !m.switchSession(id) {
			m.openStoredSession(id)
		}
	case strings.HasPrefix(action, "rewind-act:"):
		// The rewind action menu (rewind.go): the checkpoint's
		// id follows the action name. The restore actions open
		// their confirmation; the summarize actions launch the
		// summary request (the returned command); never mind
		// just closes the menu.
		rest := strings.TrimPrefix(action, "rewind-act:")
		parts := strings.SplitN(rest, ":", 2)
		if len(parts) != 2 {
			m.closeDialog()
			return nil
		}
		switch parts[0] {
		case "both", "code", "conv":
			m.openRewindConfirmFor(parts[0], parts[1])
		case "sumfrom", "sumto":
			// The summary runs in the background (the
			// returned command); the menu closes now, so the
			// user watches the transcript, not the menu, while
			// it runs. The command already captured everything
			// it needs (history, range, client), so closing
			// the dialog — which drops the checkpoint — is
			// safe. When the command cannot run it returns
			// nil after appending a notice, which is visible
			// with the menu closed too.
			mode := "from"
			if parts[0] == "sumto" {
				mode = "to"
			}
			m.closeDialog()
			return m.rewindSummarizeCmd(mode, parts[1])
		default:
			m.closeDialog()
		}
	case strings.HasPrefix(action, "rewind:"):
		// The rewind list dialog: open the action menu for the
		// checkpoint (rewind.go).
		m.openRewindActions(strings.TrimPrefix(action, "rewind:"))
	case action == "build" || action == "plan":
		m.cur().mode = action
		m.closeDialog()
	case strings.HasPrefix(action, "model:") || strings.HasPrefix(action, "section:"):
		// Selecting a model sets the session's model id, records
		// it as most recently used (ocd's add_recent, kept in
		// model.json) and persists it as the selected model, so
		// closing and reopening restores it as the active model.
		k, ok := modelActionKey(action)
		if !ok {
			m.closeDialog()
			return nil
		}
		m.cur().model = sessionIDForKey(k)
		m.prefs.Selected = &k
		m.prefs.addRecent(k)
		m.prefs.save()
		m.closeDialog()
		// The model was just picked for a turn: refresh its
		// provider's list in the background when stale, so a
		// tunnel URL that changed is picked up without
		// reopening /models. A module provider's catalog
		// refreshes the same way, through the module.
		if p := m.findCustomProvider(k.Provider); p != nil {
			if cmd := m.refreshProviderCmdIfStale(*p); cmd != nil {
				return cmd
			}
			return m.refreshModuleCatalogCmdIfStale(*p)
		}
	case strings.HasPrefix(action, "theme:"):
		m.theme = strings.TrimPrefix(action, "theme:")
		m.closeDialog()
	case strings.HasPrefix(action, "module-settings:"):
		// The Advanced screen's Modules section
		// (module_settings.go): Enter opens the module's
		// preferences screen.
		m.openModuleSettings(strings.TrimPrefix(action, "module-settings:"))
	case action == "setting":
		// The advanced screen cycles its own registry: the
		// Permissions mode row applies and persists the mode
		// (advanced.go); other rows just cycle like the base
		// settings.
		if m.dialog.kind == dialogAdvancedSettings {
			if s := m.selectedAdvancedSetting(); s != nil {
				if len(s.values) > 0 {
					s.idx = (s.idx + 1) % len(s.values)
				}
				if s.title == "Permissions mode" {
					m.setPermissionsMode(s.values[s.idx])
				}
				if s.title == "Max steps" {
					if n, err := strconv.Atoi(s.values[s.idx]); err == nil {
						m.setMaxSteps(n)
					}
				}
				if s.title == "Subagents" {
					m.setSubagentsEnabled(s.values[s.idx] == "on")
				}
			}
			return nil
		}
		if s := m.selectedSetting(); s != nil {
			if s.title == "Advanced settings" {
				// The base dialog's entry point to the extended
				// screen (advanced.go). Esc back lands on
				// this row again (model.go).
				m.openDialog(dialogAdvancedSettings)
				return nil
			}
			if s.title == "Theme" {
				m.openDialog(dialogTheme)
				return nil
			}
			if len(s.values) > 0 {
				s.idx = (s.idx + 1) % len(s.values)
			}
			// The Permissions row applies its value: "prompt"
			// is the ask mode, "auto accept" is full access
			// (advanced.go). Without this the row was visual
			// only — it cycled and never changed anything.
			if s.title == "Permissions" {
				m.setPermissionsMode(permissionsModeForSettingsValue(s.values[s.idx]))
			} else if len(s.values) > 0 {
				// Every other row persists its value in
				// settings.json (prefs.go): before this the
				// cycle only changed the in-memory index and
				// the next restart restored the default.
				saveBaseSetting(s.section, s.title, s.values[s.idx])
			}
			// The Mouse setting takes effect immediately: capture
			// or release the mouse (ocd re-reads the setting when
			// it changes). EnableMouseAllMotion/DisableMouse are
			// function-valued commands: pass the function itself.
			if s.title == "Mouse" {
				if s.values[s.idx] == "on" {
					return tea.EnableMouseAllMotion
				}
				return tea.DisableMouse
			}
		}
	}
	return nil
}

// runSlashCommand executes a slash command by name (without the
// leading "/"). It returns whether the command is known, and the
// command to run for it, if any (only /compact launches async
// work; the rest act synchronously and return nil). It is the
// no-arguments form of runSlashCommandArgs, for commands that take
// none.
func (m *Model) runSlashCommand(name string) (bool, tea.Cmd) {
	return m.runSlashCommandArgs(name, nil)
}

// initPrompt is the task /init sends to the agent (opencode's
// /init): explore the project and write its conventions to
// AGENTS.md in the project root, so future turns pick them up
// through the instruction-file discovery (instructions.go).
const initPrompt = `Analyze this codebase and create an AGENTS.md file in the project root (or update it if it already exists), so future agent sessions in this project follow its conventions.

First explore the repository: read the README and the key config files, list the directory structure, and identify the language, framework, build system, test runner and lint/format commands.

Then write AGENTS.md covering:
- what the project is and does, in one short paragraph;
- the exact build, test, lint/format and run commands;
- the directory layout and where each kind of code lives;
- the code conventions (naming, style, patterns) an agent should follow;
- anything an agent must NOT do in this project.

Keep it concise and factual: only what you verified by reading the code, no guesses. If AGENTS.md already exists, read it first and update it in place, preserving any instructions the user wrote themselves. Write the file with the write tool (the edit tool for an update). When done, summarize what was written in one short paragraph.`

// runInitCommand runs /init: the init task goes to the agent loop
// as a user message, like a plugin command's prompt
// (skill_commands.go). It needs a provider and build mode: plan
// mode offers no write tools, so an init turn in plan mode could
// never write the file.
func (m *Model) runInitCommand(args []string) tea.Cmd {
	if _, ok := m.providerForModel(m.cur().model); !ok {
		m.append(Message{Role: "system", Body: "No provider is configured for the current model. Connect a provider first with /login, then run /init again."})
		m.resize()
		return nil
	}
	s := m.cur()
	if s.mode != "build" {
		s.mode = "build"
		m.append(Message{Role: "system", Body: "Switched to build mode for /init: writing AGENTS.md needs the write tools, which plan mode does not offer."})
	}
	prompt := initPrompt
	if extra := strings.TrimSpace(strings.Join(args, " ")); extra != "" {
		prompt += "\n\nAdditional instructions from the user:\n" + extra
	}
	m.append(Message{Role: "user", Body: prompt})
	// The request is saved now, before the turn runs, so it is
	// already in the store if the process is killed mid-turn —
	// the same as submit().
	m.persistSession(s)
	return m.startAgentLoop()
}

// runSlashCommandArgs is runSlashCommand with the command's
// arguments (the words after the command name): /skill install
// and the plugin commands of phase 4 take them.
func (m *Model) runSlashCommandArgs(name string, args []string) (bool, tea.Cmd) {
	switch name {
	case "skills":
		// The installed skills, with source and description
		// (skills.go): the list the model also sees as its
		// catalog in the system prompt, plus any mismatch
		// warnings.
		m.appendToSession(m.cur(), Message{Role: "system", Body: skillsListText(m.cwd)})
		m.resize()
		return true, nil
	case "skill":
		return true, m.runSkillSlash(args)
	case "agents":
		m.openDialog(dialogAgents)
	case "auth", "login", "connect":
		m.openDialog(dialogAuth)
	case "models", "model":
		return true, m.openModelsDialog()
	case "modules":
		m.openDialog(dialogModules)
	case "themes", "theme":
		m.openDialog(dialogTheme)
	case "settings":
		m.openDialog(dialogSettings)
	case "help":
		m.openDialog(dialogHelp)
	case "credits":
		m.openDialog(dialogCredits)
	case "rewind":
		// The checkpoint list (rewind.go): pick a turn to undo.
		m.openRewindDialog()
	case "compact":
		return true, m.manualCompact()
	case "background":
		// List the session's background shell commands
		// (background.go) in the transcript, with their status
		// and collected output — the consultable side of the
		// timeout backgrounding.
		m.appendToSession(m.cur(), Message{Role: "system", Body: m.backgroundListText()})
		m.resize()
	case "export":
		// The export options dialog (piece 3): defaults are
		// markdown, project location, thinking + tools included.
		m.exportOpts = defaultExportOptions()
		m.dialog = Dialog{kind: dialogExport, sel: 0}
	case "btw":
		// The /btw prompt (piece 5): title "/btw", placeholder
		// "Ask anything", empty value (commands.rs:872).
		m.btwValue = ""
		m.btwCursor = 0
		m.dialog = Dialog{kind: dialogBtw}
	case "diff":
		// The diff viewer (piece 6): full-screen route, like
		// ocd's /diff on the home screen.
		m.openDiff()
	case "sessions", "resume", "continue", "open":
		// The session selector (ocd ctrl+x l): pick a session to
		// switch to.
		m.openDialog(dialogSessions)
	case "new":
		m.newSessionTab()
	case "init":
		return true, m.runInitCommand(args)
	case "goal":
		// Mission mode (goal.go): /goal <mission> pins the
		// mission and starts it; pause/resume/clear/show
		// manage it. No flags, the text is the mission.
		return true, m.runGoalCommand(args)
	case "clear":
		m.cur().messages = nil
		m.resize()
	case "exit", "quit", "q":
		// Handled by the caller (submit) — tea.Quit.
		return true, nil
	case "build":
		m.cur().mode = "build"
	case "plan":
		m.cur().mode = "plan"
	default:
		// Module slash commands (module_host.go): contributed
		// by enabled command modules, after the built-ins — a
		// module never shadows a built-in name, and disabling
		// or deleting the module removes the command.
		if ok, cmd := m.runModuleCommand(name, args); ok {
			return true, cmd
		}
		// Plugin slash commands (skill_commands.go): a .toml
		// command runs here, after the built-ins — a plugin
		// never shadows a built-in name.
		if cmd, ok := findPluginCommand(name); ok {
			return true, m.runPluginCommand(cmd, args)
		}
		return false, nil
	}
	return true, nil
}

// --- footer shortcuts (ocd keymap defs) ------------------------------------

// toggleModelFavorite toggles the favorite on the selected model
// (ocd's model.dialog.favorite, ctrl+f): the "*" marker appears or
// disappears and the footer flips to "unfavorite", the list stays
// open and in place (the order follows the snapshot taken when the
// dialog opened), and the choice persists in model.json.
func (m *Model) toggleModelFavorite() {
	rows := m.dialogRows()
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		return
	}
	k, ok := modelActionKey(rows[m.dialog.sel].action)
	if !ok {
		return
	}
	m.prefs.setFavorite(k, !m.prefs.isFavorite(k))
	m.prefs.save()
}

// providerDeleteKey handles ctrl+d in the /login list (the
// session list's two-step confirm): the first press arms the
// selected custom provider (its row shows "Press ctrl+d again to
// confirm" in the destructive style), the second press on the
// same row deletes it. The list stays open. "Add custom provider"
// and module rows are not deletable: ctrl+d on them does nothing.
func (m *Model) providerDeleteKey() {
	rows := m.dialogRows()
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		return
	}
	action := rows[m.dialog.sel].action
	if !strings.HasPrefix(action, "edit-provider:") {
		return
	}
	id := strings.TrimPrefix(action, "edit-provider:")
	if m.deleteArmed == id {
		m.deleteArmed = ""
		if m.deleteCustomProvider(id) {
			// Keep the selection inside the list.
			if rows := m.dialogRows(); m.dialog.sel >= len(rows) {
				m.dialog.sel = maxInt(0, len(rows)-1)
			}
		}
		return
	}
	m.deleteArmed = id
}

// sessionDeleteKey handles ctrl+d in the session list (ocd's
// session.delete): the first press arms the selected session (its
// row shows "Press ctrl+d again to confirm" in the destructive
// style), the second press on the same row deletes it. The list
// stays open.
func (m *Model) sessionDeleteKey() {
	rows := m.dialogRows()
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		return
	}
	id := strings.TrimPrefix(rows[m.dialog.sel].action, "session:")
	if m.deleteArmed == id {
		m.deleteSession(id)
		// Keep the selection inside the list.
		if rows := m.dialogRows(); m.dialog.sel >= len(rows) {
			m.dialog.sel = maxInt(0, len(rows)-1)
		}
		return
	}
	m.deleteArmed = id
}

// --- rename prompt (ocd's DialogPrompt "Rename session") -------------------

// openRenameDialog opens the rename prompt for the session selected
// in the session list.
func (m *Model) openRenameDialog() {
	rows := m.dialogRows()
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		return
	}
	id := strings.TrimPrefix(rows[m.dialog.sel].action, "session:")
	for i := range m.sessions {
		if m.sessions[i].id == id {
			m.openRenameDialogFor(i)
			return
		}
	}
}

// openRenameDialogFor opens the rename prompt for the session at
// index i (session list ctrl+r, or the tab menu's Rename).
// returnToSessions is whether the prompt was opened from the
// session list (Esc/Enter go back to it) rather than from a tab.
func (m *Model) openRenameDialogFor(i int) {
	if i < 0 || i >= len(m.sessions) {
		return
	}
	m.renameBackToSessions = m.dialog.kind == dialogSessions
	m.renameTarget = m.sessions[i].id
	m.renameValue = m.sessions[i].displayTitle()
	m.renameCursor = len([]rune(m.renameValue))
	m.dialog = Dialog{kind: dialogRename}
}

// closeRenameDialog cancels the rename and goes back where the
// prompt came from (the session list, or nowhere).
func (m *Model) closeRenameDialog() {
	id := m.renameTarget
	back := m.renameBackToSessions
	m.renameTarget = ""
	m.renameValue = ""
	m.renameCursor = 0
	m.renameBackToSessions = false
	if back {
		m.openDialog(dialogSessions)
		rows := m.dialogRows()
		for i, r := range rows {
			if r.action == "session:"+id {
				m.dialog.sel = i
				break
			}
		}
		return
	}
	m.closeDialog()
}

// renameSubmit applies the new title (ocd's session.rename: an
// empty value renames nothing) and goes back to the session list.
func (m *Model) renameSubmit() {
	title := strings.TrimSpace(m.renameValue)
	if title != "" {
		for i := range m.sessions {
			if m.sessions[i].id == m.renameTarget {
				m.sessions[i].title = title
				m.sessions[i].customTitle = true
				// Keep a durable stored row in sync
				// (persist.go); temporary client sessions and
				// sessions never saved yet have no row.
				if !m.sessions[i].isTemporaryClientSession() {
					RenamePersistedSession(m.sessionStore, m.sessions[i].id, title)
				}
				break
			}
		}
	}
	m.closeRenameDialog()
}

// promptEdit applies one prompt key to a value/cursor pair:
// runes insert at the cursor, backspace/delete remove, arrows/
// home/end move it, ctrl+a goes to the start (ocd's prompt keys).
// Shared by the rename and /btw prompts.
func promptEdit(value string, cursor int, msg tea.KeyMsg) (string, int) {
	runes := []rune(value)
	switch msg.String() {
	case "backspace":
		if cursor > 0 {
			runes = append(runes[:cursor-1], runes[cursor:]...)
			cursor--
		}
	case "delete":
		if cursor < len(runes) {
			runes = append(runes[:cursor], runes[cursor+1:]...)
		}
	case "left":
		if cursor > 0 {
			cursor--
		}
	case "right":
		if cursor < len(runes) {
			cursor++
		}
	case "home", "ctrl+a":
		cursor = 0
	case "end":
		cursor = len(runes)
	default:
		// Insert only printable runes: a lone Ctrl key on
		// Windows arrives as KeyRunes ['\x00'] and must not
		// land in the value.
		if rs := printableRunes(msg.Runes); len(rs) > 0 {
			next := make([]rune, 0, len(runes)+len(rs))
			next = append(next, runes[:cursor]...)
			next = append(next, rs...)
			next = append(next, runes[cursor:]...)
			runes = next
			cursor += len(rs)
		}
	}
	return string(runes), cursor
}

// renameEdit applies one rename-prompt key: runes insert at the
// cursor, backspace/delete remove, arrows/home/end move it,
// ctrl+a goes to the start (ocd's prompt keys).
func (m *Model) renameEdit(msg tea.KeyMsg) {
	m.renameValue, m.renameCursor = promptEdit(m.renameValue, m.renameCursor, msg)
}

// btwEdit applies one /btw-prompt key (same keys as rename).
func (m *Model) btwEdit(msg tea.KeyMsg) {
	m.btwValue, m.btwCursor = promptEdit(m.btwValue, m.btwCursor, msg)
}

// btwSubmit sends the /btw question. ocd asks the model a one-shot
// question from the session context (side_question, no tools).
// Stage 1 has no model, so it closes the dialog and reports the
// same "not available" message as other unimplemented commands.
func (m *Model) btwSubmit() {
	m.btwValue = ""
	m.btwCursor = 0
	m.closeDialog()
	m.append(Message{Role: "system", Body: "/btw is not available in this stage-1 skeleton (visual only)."})
}

// --- module-auth prompt (/auth paste-key flow, modules.go) ---------------

// openModuleAuthDialog opens the paste-key prompt for a provider
// module. The prompt always opens empty: the saved key (when
// there is one) is never shown back, and pasting over it replaces
// it.
func (m *Model) openModuleAuthDialog(id string) {
	m.moduleAuthID = id
	m.moduleAuthValue = ""
	m.moduleAuthCursor = 0
	m.dialog = Dialog{kind: dialogModuleAuth}
}

// moduleAuthEdit applies one prompt key to the pasted key (same
// keys as rename).
func (m *Model) moduleAuthEdit(msg tea.KeyMsg) {
	m.moduleAuthValue, m.moduleAuthCursor = promptEdit(m.moduleAuthValue, m.moduleAuthCursor, msg)
}

// moduleAuthSubmit saves the pasted key (an empty value clears
// it, falling back to the module's env var), refreshes the
// provider entry from env/paste, and closes the dialog. The key
// itself never appears in the transcript: only that it was saved
// or cleared.
func (m *Model) moduleAuthSubmit() {
	id := m.moduleAuthID
	key := strings.TrimSpace(m.moduleAuthValue)
	saveModuleKey(id, key)
	name := id
	if p := m.findCustomProvider(id); p != nil {
		name = p.Name
		// Recompute the entry's key from env/paste (a cleared
		// key falls back to the env var, a pasted one wins).
		p.APIKey = ""
	}
	m.ensureModuleProviders()
	m.moduleAuthValue = ""
	m.moduleAuthCursor = 0
	m.closeDialog()
	if key == "" {
		m.append(Message{Role: "system", Body: name + " API key cleared — using the environment key when set."})
	} else {
		m.append(Message{Role: "system", Body: name + " API key saved."})
	}
	m.resize()
}

// moduleAuthRenderRows builds the paste-key prompt rows: the
// PromptDialog with the key masked (• per rune, same length so
// the cursor math holds).
func (m *Model) moduleAuthRenderRows() []string {
	masked := strings.Repeat("•", len([]rune(m.moduleAuthValue)))
	name := m.moduleAuthID
	if p := m.findCustomProvider(m.moduleAuthID); p != nil {
		name = p.Name
	}
	return m.promptDialogRows(name+" API key", "Paste API key (user_...)", masked, m.moduleAuthCursor)
}

// promptDialogRows builds a PromptDialog's rows (ocd's DialogPrompt,
// measured live at 120x32): a 60-wide dialog, top row 8 — blank,
// header (title, "esc", indent 3), blank, the value at indent 3
// with a cursor block after it, blank, the " Submit " button (white
// on #23344B, ending 3 cells from the right edge), blank. With an
// empty value and a placeholder (the /btw dialog), the placeholder
// shows in muted grey with no cursor block (ocd's /btw capture
// shows no reversed cell there).
func (m *Model) promptDialogRows(title, placeholder, value string, cursor int) []string {
	return m.promptDialogRowsExtra(title, placeholder, value, cursor, nil)
}

// promptExtraLine is one line under a prompt's input (the
// module-settings prompt's armed-confirmation note or
// validation error): note lines render in the warning colour,
// error lines in the error colour (the custom-provider form's
// error pattern).
type promptExtraLine struct {
	text string
	note bool
}

// promptDialogRowsExtra is promptDialogRows with extra lines
// between the input and the Submit button. With no extra lines
// the rows are exactly promptDialogRows'.
func (m *Model) promptDialogRowsExtra(title, placeholder, value string, cursor int, extra []promptExtraLine) []string {
	d := &listDialog{title: title, titleWhite: true, headerRight: "esc", indent: 3, width: dialogWidth}
	var rows []string
	rows = append(rows, d.blankRow())
	// Header with indent 3 (ocd's DIALOG_INSET), not the list
	// dialogs' 4.
	rows = append(rows, d.headerRow())
	rows = append(rows, d.blankRow())
	// Input row: the value, scrolled so the cursor stays visible
	// (ocd's prompt rendering), with the cursor block on the
	// character at the cursor (a reversed space at the end, like
	// the composer's cursor).
	inner := d.w() - 2*3
	shown := []rune(value)
	cur := cursor
	if cur < 0 {
		cur = 0
	}
	if cur > len(shown) {
		cur = len(shown)
	}
	start := 0
	if cur-(inner-1) > start {
		start = cur - (inner - 1)
	}
	shown = shown[start:]
	if len(shown) > inner {
		shown = shown[:inner]
	}
	curInShown := cur - start
	var b strings.Builder
	b.WriteString(dialogSpaces(3))
	if len(shown) == 0 && placeholder != "" {
		ph := truncateWidth(placeholder, inner)
		b.WriteString(dlgStyle(fgMuted, false).Render(ph))
		b.WriteString(dialogSpaces(d.w() - 3 - len([]rune(ph))))
	} else {
		cursorStyle := lipgloss.NewStyle().Foreground(dialogBG).Background(fgBase)
		for i, r := range shown {
			if i == curInShown {
				b.WriteString(cursorStyle.Render(string(r)))
			} else {
				b.WriteString(dlgStyle(fgBase, false).Render(string(r)))
			}
		}
		if curInShown >= len(shown) {
			// Cursor past the last character: a reversed space.
			b.WriteString(cursorStyle.Render(" "))
			used := 3 + len(shown) + 1
			b.WriteString(dialogSpaces(d.w() - used))
		} else {
			b.WriteString(dialogSpaces(d.w() - 3 - len(shown)))
		}
	}
	rows = append(rows, b.String())
	rows = append(rows, d.blankRow())
	for _, line := range extra {
		fg := errorFG
		if line.note {
			fg = warningFG
		}
		text := truncateWidth(line.text, d.w()-6)
		rows = append(rows, dialogSpaces(3)+lipgloss.NewStyle().Foreground(fg).Background(dialogBG).Render(text)+dialogSpaces(d.w()-3-len([]rune(text))))
	}
	if len(extra) > 0 {
		rows = append(rows, d.blankRow())
	}
	// Submit button: " Submit " (8 cells), white on #23344B,
	// ending 3 cells from the right edge.
	btn := lipgloss.NewStyle().Foreground(fgBase).Background(selectedBG).Render(" Submit ")
	rows = append(rows, dialogSpaces(d.w()-3-8)+btn+dialogSpaces(3))
	rows = append(rows, d.blankRow())
	return rows
}

// renameRenderRows builds the rename prompt rows (ocd's
// DialogPrompt "Rename session").
func (m *Model) renameRenderRows() []string {
	return m.promptDialogRows("Rename session", "", m.renameValue, m.renameCursor)
}
