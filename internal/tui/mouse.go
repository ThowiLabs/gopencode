package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// Mouse support, ported from ocd's on_mouse (crates/oc-tui/src/app/
// input.rs) and tab_mouse (crates/oc-tui/src/app/tabs.rs):
//
//   - left Down on a dialog row starts the click; left Up on the
//     same row selects and activates it (Outcome::Select); a click
//     outside a dialog closes it
//   - hovering a dialog row or a tab-menu row moves the selection
//     to it
//   - left Down on the tab strip navigates to the clicked tab, or
//     opens a new session on " + "; middle-click closes a tab;
//     right-click opens the tab menu (or the recently-closed menu
//     on the empty strip)
//   - the wheel over a dialog moves its selection, otherwise it
//     scrolls the transcript
//   - plain (unmodified) clicks only: modified clicks are left to
//     the terminal, like ocd
//
// Bubble Tea delivers mouse input as tea.MouseMsg when the program
// is created with tea.WithMouseAllMotion (cell motion alone does
// not report hover, which ocd uses for dialog rows and menus).
// The Mouse setting in settings turns capture on and off at
// runtime (tea.EnableMouseAllMotion / tea.DisableMouse).

// mouseDown records a button press until its release, so a click
// (press + release on the same target) is distinguished from a
// drag or a press that started elsewhere (ocd only acts on the
// release for dialog rows and tabs).
type mouseDown struct {
	x, y   int
	target string // "tab", "tabClose", "plus", "dialog", "slash", "mention", "tool", "tabmenu", "composer", "moduleDialogButton", "moduleDialogURL"
	index  int    // tab index / dialog row / slash row / mention row / message index
}

// mouseEnabled reports whether mouse input is active: the Mouse
// setting must be "on" (default).
func (m Model) mouseEnabled() bool {
	return mouseSetting(m.settings) == "on"
}

// handleMouse is the tea.MouseMsg branch of Update.
func (m Model) handleMouse(msg tea.MouseMsg) (Model, tea.Cmd) {
	if !m.mouseEnabled() {
		return m, nil
	}
	// Modified clicks are left to the terminal (ocd: plain clicks
	// only).
	if msg.Shift || msg.Alt || msg.Ctrl {
		return m, nil
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		return m.mouseWheel(msg)
	}
	switch msg.Action {
	case tea.MouseActionMotion:
		return m.mouseHover(msg), nil
	case tea.MouseActionPress:
		// Closing a client tab (middle-click) may start the
		// next queued remote task; its wait command rides back.
		pressed := m.mousePress(msg)
		return pressed, pressed.takePendingModuleCmd()
	case tea.MouseActionRelease:
		return m.mouseRelease(msg)
	}
	return m, nil
}

// mouseWheel scrolls: over a dialog (or the "/" popup) it moves the
// selection; over the transcript it scrolls the viewport (bubbles'
// viewport handles the wheel itself, 3 lines per notch).
func (m Model) mouseWheel(msg tea.MouseMsg) (Model, tea.Cmd) {
	up := msg.Button == tea.MouseButtonWheelUp
	if m.tabMenu != nil {
		items := m.tabMenuItems()
		if len(items) > 0 {
			if m.tabMenu.sel < 0 {
				if up {
					m.tabMenu.sel = len(items) - 1
				} else {
					m.tabMenu.sel = 0
				}
			} else if up {
				m.tabMenu.sel = (m.tabMenu.sel - 1 + len(items)) % len(items)
			} else {
				m.tabMenu.sel = (m.tabMenu.sel + 1) % len(items)
			}
		}
		return m, nil
	}
	if m.dialog.kind != dialogNone {
		if _, row := m.dialogRowAt(msg.X, msg.Y); row >= 0 {
			n := len(m.dialogRows())
			if n > 0 {
				if up {
					m.dialog.sel = (m.dialog.sel - 1 + n) % n
				} else {
					m.dialog.sel = (m.dialog.sel + 1) % n
				}
				// Moving the selection disarms a two-step
				// module-list delete and an armed Confirm
				// settings row, like the arrow keys.
				if m.moduleList != nil {
					m.moduleList.deleteArmed = ""
				}
				if m.moduleSettings != nil {
					m.moduleSettings.armedSettingID = ""
				}
			}
		}
		return m, nil
	}
	// The diff viewer is open: the wheel scrolls it (3 lines
	// per notch, the transcript viewport's speed).
	if m.diff != nil {
		m.diffMouseWheel(up)
		return m, nil
	}
	if m.slashActive() {
		if row := m.slashRowAt(msg.X, msg.Y); row >= 0 {
			cmds := m.slashFiltered(m.slashQuery())
			if len(cmds) > 0 {
				if up {
					m.slashSel = (m.slashSel - 1 + len(cmds)) % len(cmds)
				} else {
					m.slashSel = (m.slashSel + 1) % len(cmds)
				}
			}
		}
		return m, nil
	}
	if m.mentionActive() {
		if row := m.mentionRowAt(msg.X, msg.Y); row >= 0 {
			items := m.mentionItems()
			if len(items) > 0 {
				if up {
					m.mentionSel = (m.mentionSel - 1 + len(items)) % len(items)
				} else {
					m.mentionSel = (m.mentionSel + 1) % len(items)
				}
			}
		}
		return m, nil
	}
	if len(m.cur().messages) > 0 {
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		// Piece 10: a wheel move that lands exactly at the
		// bottom resumes following it.
		m.syncFollow()
		return m, cmd
	}
	return m, nil
}

// mouseHover moves the selection to the hovered row in an open
// dialog or tab menu (ocd: hover selects).
func (m Model) mouseHover(msg tea.MouseMsg) Model {
	if m.tabMenu != nil {
		if row := m.tabMenuRowAt(msg.X, msg.Y); row >= 0 {
			m.tabMenu.sel = row
		}
		return m
	}
	if m.dialog.kind != dialogNone {
		// The custom-provider form has no list selection for
		// hover to move (its fields focus on click).
		if m.dialog.kind == dialogCustomProvider {
			return m
		}
		if _, row := m.dialogRowAt(msg.X, msg.Y); row >= 0 {
			if row != m.dialog.sel && m.moduleList != nil {
				// Hover moving the selection disarms a
				// two-step module-list delete.
				m.moduleList.deleteArmed = ""
			}
			if row != m.dialog.sel && m.moduleSettings != nil {
				m.moduleSettings.armedSettingID = ""
			}
			m.dialog.sel = row
		}
		return m
	}
	// A permission/question panel is open: hover selects the
	// option/row under the cursor (ocd: hover selects).
	if m.permission != nil {
		if i := m.permissionOptionAt(msg.X, msg.Y); i >= 0 {
			m.permission.sel = i
		}
		return m
	}
	if m.question != nil {
		if i := m.questionRowAt(msg.X, msg.Y); i >= 0 {
			m.question.row = i
		}
		return m
	}
	if m.slashActive() {
		if row := m.slashRowAt(msg.X, msg.Y); row >= 0 {
			m.slashSel = row
		}
		return m
	}
	if m.mentionActive() {
		if row := m.mentionRowAt(msg.X, msg.Y); row >= 0 {
			m.mentionSel = row
		}
	}
	return m
}

// mousePress records where a button went down. Dialog rows, tabs,
// tool calls and the "/" popup only act on the matching release;
// the tab menu, the composer cursor and middle/right clicks act
// on the press itself.
func (m Model) mousePress(msg tea.MouseMsg) Model {
	// A tab menu is open: a press inside it starts a click on that
	// row; a press outside closes it (ocd: click outside closes).
	if m.tabMenu != nil {
		if row := m.tabMenuRowAt(msg.X, msg.Y); row >= 0 && msg.Button == tea.MouseButtonLeft {
			m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "tabmenu", index: row}
		} else {
			m.tabMenu = nil
		}
		return m
	}
	// A dialog is open: a press inside starts a click on that row
	// (or the help "ok" footer); a press outside closes it.
	if m.dialog.kind != dialogNone {
		if msg.Button == tea.MouseButtonLeft {
			// The custom-provider form: a press on a field row
			// focuses it, on the submit row it submits; a press
			// outside closes the form (and drops a fetch).
			if m.dialog.kind == dialogCustomProvider {
				if row := m.customFormRowAt(msg.X, msg.Y); row >= 0 {
					m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "customForm", index: row}
				} else {
					m.fetchGen++
					m.customForm.fetching = false
					m.closeDialog()
				}
				return m
			}
			// The export footers are buttons: "copy"/"save to
			// file" in the options dialog, "copy path" in the
			// result dialog.
			if m.dialog.kind == dialogExport {
				if action, ok := m.exportFooterHitAt(msg.X, msg.Y); ok {
					idx := 0
					if action == "save" {
						idx = 1
					}
					m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "exportFooter", index: idx}
					return m
				}
			}
			if m.dialog.kind == dialogExportResult && m.exportResultFooterHitAt(msg.X, msg.Y) {
				m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "exportResultCopy", index: -1}
				return m
			}
			// The module-command dialog's Copy link / Close
			// buttons (module_host.go), and its URL rows:
			// a press on a URL row starts a copy click. Any
			// other press inside the dialog does nothing —
			// it must not close the dialog. Only a press
			// outside it, Esc or the Close button closes it.
			if m.dialog.kind == dialogModuleCommand {
				if btn := m.moduleCommandDialogButtonAt(msg.X, msg.Y); btn >= 0 {
					m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "moduleDialogButton", index: btn}
					return m
				}
				if rel, _ := m.dialogRowAt(msg.X, msg.Y); rel >= 0 {
					if m.moduleCommandDialogURLRow(rel) {
						m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "moduleDialogURL", index: rel}
					}
					return m
				}
			}
			if _, row := m.dialogRowAt(msg.X, msg.Y); row >= 0 {
				m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "dialog", index: row}
				return m
			}
			if m.dialog.kind == dialogHelp && m.dialogHelpOKAt(msg.X, msg.Y) {
				m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "dialog", index: -2}
				return m
			}
			m.closeDialog()
		}
		return m
	}
	// The diff viewer is open (and no dialog over it): a left
	// press inside it starts a click on it; anything else (a
	// click on empty space) does nothing. The viewer replaces
	// the home/session view, so the tab strip, composer and
	// transcript branches below do not apply.
	if m.diff != nil {
		if msg.Button == tea.MouseButtonLeft {
			m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "diff", index: -1}
		}
		return m
	}
	inSession := len(m.cur().messages) > 0
	// Tab strip (row 0): the session view, and the home view once
	// a second session exists (ocd draws the strip on home too).
	if (inSession || m.homeStripShown()) && msg.Y == 0 {
		kind, i := m.tabHit(msg.X)
		switch msg.Button {
		case tea.MouseButtonLeft:
			switch kind {
			case "tab":
				m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "tab", index: i}
			case "close":
				m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "tabClose", index: i}
			case "plus":
				m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "plus", index: -1}
			}
		case tea.MouseButtonMiddle:
			if kind == "tab" || kind == "close" {
				m.closeSession(i)
			}
		case tea.MouseButtonRight:
			if kind == "tab" || kind == "close" {
				m.tabMenu = &tabMenu{x: msg.X, y: msg.Y + 1, session: i, sel: -1}
			} else {
				m.tabMenu = &tabMenu{x: msg.X, y: msg.Y + 1, session: -1, sel: -1}
			}
		}
		return m
	}
	// A permission/question panel is open: left clicks on it act
	// on it (select/confirm an option, select a question row);
	// every other click is swallowed (the prompt is inactive).
	if m.permission != nil || m.question != nil {
		if msg.Button == tea.MouseButtonLeft {
			if m.permission != nil {
				if i := m.permissionOptionAt(msg.X, msg.Y); i >= 0 {
					m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "permOption", index: i}
				}
			} else if i := m.questionRowAt(msg.X, msg.Y); i >= 0 {
				m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "questRow", index: i}
			}
		}
		return m
	}
	// Right-click on a transcript tool call asks permission for
	// that tool (piece 4); right-click on an assistant message
	// asks the agent's demo question (piece 5). Stage-1 demo
	// triggers: the agent does not exist yet, so there is no
	// other way to surface these panels.
	if msg.Button == tea.MouseButtonRight && inSession {
		if i := m.transcriptToolAt(msg.X, msg.Y); i >= 0 {
			m.requestPermissionForTool(i)
			return m
		}
		if i := m.transcriptAssistantAt(msg.X, msg.Y); i >= 0 {
			m.askAgentQuestion()
			return m
		}
	}
	if msg.Button != tea.MouseButtonLeft {
		return m
	}
	// "/" popup row.
	if m.slashActive() {
		if row := m.slashRowAt(msg.X, msg.Y); row >= 0 {
			m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "slash", index: row}
			return m
		}
	}
	// "@" popup row.
	if m.mentionActive() {
		if row := m.mentionRowAt(msg.X, msg.Y); row >= 0 {
			m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "mention", index: row}
			return m
		}
	}
	// Composer input rows: focus and place the cursor. The rows
	// are the composer's, not a panel's: while a permission or
	// question panel replaces the composer the click is not one.
	if m.permission == nil && m.question == nil {
		if top := m.composerTopY(); msg.Y > top && msg.Y <= top+m.composerInputRows() {
			m.placeCursor(msg.X, msg.Y)
			m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "composer", index: -1}
			return m
		}
	}
	// "Jump to latest ↓" in the status strip (piece 10, ocd
	// Click::JumpBottom): press and release on the label jumps
	// to the bottom of the transcript.
	if inSession && msg.Button == tea.MouseButtonLeft && m.jumpHit(msg.X, msg.Y) {
		m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "jump", index: -1}
		return m
	}
	// Transcript tool call: expand/collapse on release. Shell,
	// read, edit, write and patch are expandable (their blocks
	// collapse to a preview); the rest are one-liners with no
	// toggle.
	if inSession {
		if i := m.transcriptToolAt(msg.X, msg.Y); i >= 0 && (m.cur().messages[i].Title == "bash" || m.cur().messages[i].Title == "shell" || m.cur().messages[i].Title == "read" || m.cur().messages[i].Title == "edit" || m.cur().messages[i].Title == "write" || m.cur().messages[i].Title == "patch") {
			m.mouseDn = &mouseDown{x: msg.X, y: msg.Y, target: "tool", index: i}
			return m
		}
	}
	return m
}

// mouseRelease completes a click started by mousePress when the
// release lands on the same target.
func (m Model) mouseRelease(msg tea.MouseMsg) (Model, tea.Cmd) {
	dn := m.mouseDn
	m.mouseDn = nil
	if dn == nil || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}
	switch dn.target {
	case "tab":
		if kind, i := m.tabHit(msg.X); kind == "tab" && i == dn.index {
			m.switchSessionIndex(i)
		}
	case "tabClose":
		// Press and release on the same tab's × closes it
		// (closeSession, the same path as middle-click and the
		// tab menu's Close); pressing the × and releasing
		// elsewhere does nothing. Closing a client tab may
		// start the next queued remote task.
		if kind, i := m.tabHit(msg.X); kind == "close" && i == dn.index {
			m.closeSession(i)
			return m, m.takePendingModuleCmd()
		}
	case "moduleDialogButton":
		if btn := m.moduleCommandDialogButtonAt(msg.X, msg.Y); btn == dn.index {
			if m.moduleDialog != nil {
				m.moduleDialog.armedKeyAction = ""
			}
			if btn == 0 {
				m.moduleCommandDialogCopy()
			} else {
				return m, m.closeModuleCommandDialog()
			}
		}
	case "moduleDialogURL":
		// Release on the same URL row copies it (the same
		// action as the Copy link button); the dialog stays
		// open and shows "Link copied".
		if rel, _ := m.dialogRowAt(msg.X, msg.Y); rel == dn.index && m.moduleCommandDialogURLRow(rel) {
			if m.moduleDialog != nil {
				m.moduleDialog.armedKeyAction = ""
			}
			m.moduleCommandDialogCopy()
		}
	case "plus":
		if kind, _ := m.tabHit(msg.X); kind == "plus" {
			m.newSessionTab()
		}
	case "dialog":
		if _, row := m.dialogRowAt(msg.X, msg.Y); row == dn.index && row >= 0 {
			if row != m.dialog.sel && m.moduleList != nil {
				m.moduleList.deleteArmed = ""
			}
			m.dialog.sel = row
			return m, m.runDialogAction()
		}
		if dn.index == -2 && m.dialog.kind == dialogHelp && m.dialogHelpOKAt(msg.X, msg.Y) {
			m.closeDialog()
		}
	case "customForm":
		// Clicking a form field focuses it; clicking the submit
		// row submits (fetches the model list).
		if row := m.customFormRowAt(msg.X, msg.Y); row == dn.index && row >= 0 {
			if row < customFormFields {
				m.customForm.focus = row
				return m, nil
			}
			if m.customForm.fetching {
				return m, nil
			}
			if cmd := m.customFormSubmit(); cmd != nil {
				return m, cmd
			}
		}
	case "exportFooter":
		// The export footer's "copy"/"save to file" buttons.
		if action, ok := m.exportFooterHitAt(msg.X, msg.Y); ok {
			if dn.index == 0 && action == "copy" {
				m.exportCopyOptions()
			}
			if dn.index == 1 && action == "save" {
				m.exportSaveToFile()
			}
		}
	case "exportResultCopy":
		if m.exportResultFooterHitAt(msg.X, msg.Y) {
			m.exportCopyPath()
		}
	case "permOption":
		// Clicking an option selects and confirms it at once
		// (ocd's permission buttons).
		if i := m.permissionOptionAt(msg.X, msg.Y); i == dn.index && i >= 0 {
			m.resolvePermission(m.permission.options[i])
		}
	case "questRow":
		// Clicking a question row only selects it (ocd's form:
		// Enter submits); hover also selects.
		if i := m.questionRowAt(msg.X, msg.Y); i == dn.index && i >= 0 {
			m.question.row = i
		}
	case "slash":
		if row := m.slashRowAt(msg.X, msg.Y); row == dn.index && row >= 0 {
			if cmds := m.slashFiltered(m.slashQuery()); dn.index < len(cmds) {
				m.textarea.SetValue("/" + cmds[dn.index].name)
				m.textarea.CursorEnd()
				m.slashSel = dn.index
			}
		}
	case "mention":
		if row := m.mentionRowAt(msg.X, msg.Y); row == dn.index && row >= 0 {
			if items := m.mentionItems(); dn.index < len(items) {
				m.mentionSel = dn.index
				m.mentionInsert(items[dn.index], true)
			}
		}
	case "tool":
		// Clicking an expandable tool call toggles its block
		// expanded/collapsed (ocd); the other tools have no
		// toggle (the rest are one-liners).
		if i := m.transcriptToolAt(msg.X, msg.Y); i == dn.index && i >= 0 && (m.cur().messages[i].Title == "bash" || m.cur().messages[i].Title == "shell" || m.cur().messages[i].Title == "read" || m.cur().messages[i].Title == "edit" || m.cur().messages[i].Title == "write" || m.cur().messages[i].Title == "patch") {
			m.cur().messages[i].expanded = !m.cur().messages[i].expanded
			m.refresh()
		}
	case "jump":
		// "Jump to latest ↓": release on the label jumps to the
		// bottom (ocd Click::JumpBottom sets scroll_from_bottom
		// to 0) and resumes following it.
		if m.jumpHit(msg.X, msg.Y) {
			m.followBottom = true
			m.viewport.GotoBottom()
		}
	case "diff":
		// A click on the diff viewer (press and release on the
		// same cell): tree row or card header selects the file,
		// the source label opens the source dialog, "?" opens
		// the shortcuts, the compact footer closes. The viewer
		// may have closed between press and release (a key),
		// so guard against a nil viewer.
		if m.diff != nil && msg.X == dn.x && msg.Y == dn.y {
			kind, fi := m.diffMouseAt(msg.X, msg.Y)
			switch kind {
			case "file":
				m.diffFileClick(fi)
			case "source":
				m.openDialog(dialogDiffSource)
			case "help":
				m.openDialog(dialogDiffHelp)
			case "close":
				m.closeDiff()
			}
		}
	case "tabmenu":
		if row := m.tabMenuRowAt(msg.X, msg.Y); row == dn.index && row >= 0 && m.tabMenu != nil {
			m.tabMenu.sel = row
			return m, m.runTabMenuAction()
		}
		m.tabMenu = nil
	}
	return m, nil
}

// placeCursor focuses the composer and moves the text cursor to the
// clicked cell (ocd: a click in the prompt places the cursor). The
// click may land on any wrapped row of the input; while the input
// is scrolled past the max height the row maps from the top of the
// text (bubbles/textarea does not expose its scroll offset).
func (m *Model) placeCursor(x, y int) {
	m.textarea.Focus()
	taX := m.promptX() + 3 // bar (1) + 2-space padding
	col := x - taX
	if col < 0 {
		col = 0
	}
	row := y - m.composerTopY() - 1 // 0-based row within the input
	if row < 0 {
		row = 0
	}
	m.textarea.SetCursor(m.composerOffset(row, col))
}

// composerOffset maps a click (visual row within the input, cell
// column) to a rune offset in the composer value, walking the
// wrapped rows (see wrapRows).
func (m Model) composerOffset(row, col int) int {
	width := m.textarea.Width()
	off := 0 // rune offset in the whole value
	for _, line := range strings.Split(m.textarea.Value(), "\n") {
		rows := wrapRows(line, width)
		if row >= len(rows) {
			row -= len(rows)
			off += len([]rune(line)) + 1 // +1 for the newline
			continue
		}
		start, end := rows[row][0], rows[row][1]
		// Walk the row's runes to the clicked cell column.
		c := 0
		for i, r := range []rune(line)[start:end] {
			if c >= col {
				return off + start + i
			}
			c += lipgloss.Width(string(r))
		}
		return off + end
	}
	return len([]rune(m.textarea.Value()))
}

// --- hit-testing ------------------------------------------------------------

// composerTopY is the screen row where the composer starts, derived
// from state (View has a value receiver, so the field it sets is
// lost after the call).
func (m Model) composerTopY() int {
	if len(m.cur().messages) == 0 {
		return m.homeComposerTop()
	}
	// Session: tab strip (1) + transcript (viewport height) +
	// status strip (1 idle, 3 running).
	return 1 + m.viewport.Height + len(m.statusStrip())
}

// homeComposerTop derives the home composer's top row from the
// layout math in viewHome (strip + centring blanks + logo +
// spacer + paddingTop). The old fixed estimate (6) ignored the
// centring offset, so the "/" popup and the composer click landed
// on the wrong rows on home; the tab strip shifts it by at most
// one row, which this accounts for.
func (m Model) homeComposerTop() int {
	stripH := 0
	if m.homeStripShown() {
		stripH = 1
	}
	hh := m.height - stripH
	logoH := 4
	if hh < 12 {
		logoH = 0
	}
	footerH := 0
	if hh >= 14 && m.width >= 44 {
		footerH = 3
		if hh < 16 {
			footerH = 1
		}
	}
	bodyH := hh - footerH
	fixed := logoH + 1 + 1 + m.composerHeight()
	spacer3 := 3
	if bodyH-fixed < spacer3 {
		spacer3 = bodyH - fixed
	}
	if spacer3 < 0 {
		spacer3 = 0
	}
	top := (bodyH - fixed - spacer3) / 2
	if top < 0 {
		top = 0
	}
	y := top + spacer3
	return stripH + y + logoH + 1 + 1
}

// dialogRowAt maps a screen coordinate to a dialog row: it returns
// the rendered row index and the selectable row index, or -1 when
// the point is outside the dialog or on a non-selectable row.
func (m Model) dialogRowAt(x, y int) (int, int) {
	rows, rowSel := m.dialogRenderRowsWithMap()
	dx := dialogXFor(m.width, m.dialog.kind)
	dw := dialogWidthFor(m.dialog.kind)
	if x < dx || x >= dx+dw || y < dialogTop || y >= dialogTop+len(rows) {
		return -1, -1
	}
	rel := y - dialogTop
	return rel, rowSel[rel]
}

// dialogHelpOKAt reports whether the point is on the "ok" footer of
// the help dialog (ocd's DialogHit::Ok).
func (m Model) dialogHelpOKAt(x, y int) bool {
	rows := m.dialogRenderRows()
	dx := dialogXFor(m.width, m.dialog.kind)
	dw := dialogWidthFor(m.dialog.kind)
	if x < dx || x >= dx+dw || y < dialogTop || y >= dialogTop+len(rows) {
		return false
	}
	// The footer content row is the second-to-last rendered row
	// (blank, "ok  enter", blank).
	rel := y - dialogTop
	return rel == len(rows)-2
}

// slashRowAt maps a screen coordinate to a "/" popup row index, or
// -1 when outside the popup.
func (m Model) slashRowAt(x, y int) int {
	popup := slashPopupRowsFor(m.promptWidth(), m.slashFiltered(m.slashQuery()), m.slashSel)
	if len(popup) == 0 {
		return -1
	}
	top := m.composerTopY() - len(popup)
	px := m.promptX()
	if x < px || x >= px+m.promptWidth() || y < top || y >= top+len(popup) {
		return -1
	}
	return y - top
}

// mentionRowAt maps a screen coordinate to an "@" popup item index,
// or -1 when outside the popup (or on the no-match message row).
// The popup scrolls like the "/" one (start = sel-9 past 10 rows),
// so the visible row is offset by the window start.
func (m Model) mentionRowAt(x, y int) int {
	items := m.mentionItems()
	popup := mentionPopupRows(m.promptWidth(), items, m.mentionSel)
	if len(popup) == 0 || len(items) == 0 {
		return -1
	}
	top := m.composerTopY() - len(popup)
	px := m.promptX()
	if x < px || x >= px+m.promptWidth() || y < top || y >= top+len(popup) {
		return -1
	}
	start := 0
	if len(items) > 10 {
		start = m.mentionSel - 9
		if start < 0 {
			start = 0
		}
	}
	return start + (y - top)
}

// transcriptToolAt maps a screen coordinate to the index of the
// tool-call message under it, or -1 when the point is not on a
// tool call (blank separators and other roles are ignored).
func (m Model) transcriptToolAt(x, y int) int {
	if len(m.cur().messages) == 0 {
		return -1
	}
	// The transcript viewport starts at row 1 (below the tab
	// strip); the visible line is YOffset + (y - 1).
	line := m.viewport.YOffset + (y - 1)
	_, owners := m.transcriptLines()
	if line < 0 || line >= len(owners) {
		return -1
	}
	i := owners[line]
	if i < 0 || m.cur().messages[i].Role != "tool" {
		return -1
	}
	return i
}

// transcriptAssistantAt maps a screen coordinate to the index of
// the assistant message under it, or -1 when the point is not on
// one (same owner map as transcriptToolAt).
func (m Model) transcriptAssistantAt(x, y int) int {
	if len(m.cur().messages) == 0 {
		return -1
	}
	line := m.viewport.YOffset + (y - 1)
	_, owners := m.transcriptLines()
	if line < 0 || line >= len(owners) {
		return -1
	}
	i := owners[line]
	if i < 0 || m.cur().messages[i].Role != "assistant" {
		return -1
	}
	return i
}

// permissionOptionAt maps a screen coordinate to the index of the
// permission option under it, or -1 when the point is not on an
// option (the options live on the band content row, second to last
// panel row, starting at rel 3 after the bar and the 2-cell pad).
func (m Model) permissionOptionAt(x, y int) int {
	if m.permission == nil {
		return -1
	}
	rows := m.permissionRows(m.width - 4)
	if y != m.composerTopY()+len(rows)-2 {
		return -1
	}
	relX := x - m.promptX()
	if relX < 3 || relX >= m.width-4 {
		return -1
	}
	pos := 3
	for i, opt := range m.permission.options {
		w := len(" " + permissionOptionLabel(opt) + " ")
		if relX >= pos && relX < pos+w {
			return i
		}
		pos += w + 1
	}
	return -1
}

// questionRowAt maps a screen coordinate to the index of the
// question row under it (options, then the custom row), or -1 when
// the point is not on a row. Option rows start after the bar, the
// title, the blank and the prompt lines.
func (m Model) questionRowAt(x, y int) int {
	if m.question == nil {
		return -1
	}
	inner := m.width - 4
	if x < m.promptX() || x >= m.promptX()+inner {
		return -1
	}
	optStart := 3 + len(wrapText(m.question.prompt, inner-5))
	idx := (y - m.composerTopY()) - optStart
	if idx < 0 || idx >= m.question.totalRows() {
		return -1
	}
	return idx
}

// tabMenuRowAt maps a screen coordinate to a tab-menu row index, or
// -1 when outside the menu.
func (m Model) tabMenuRowAt(x, y int) int {
	if m.tabMenu == nil {
		return -1
	}
	rows := m.tabMenuRows()
	if x < m.tabMenu.x || x >= m.tabMenu.x+m.tabMenuWidth() ||
		y < m.tabMenu.y || y >= m.tabMenu.y+len(rows) {
		return -1
	}
	return y - m.tabMenu.y
}

// mouseSetting returns the current value of a named setting.
func mouseSetting(settings []setting) string {
	for i := range settings {
		if settings[i].title == "Mouse" {
			return settings[i].values[settings[i].idx]
		}
	}
	return "on"
}
