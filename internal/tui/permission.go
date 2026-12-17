package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// --- permission prompt (piece 4) -------------------------------------------
//
// ocd's permission prompt (app/view.rs permission_lines, app/input.rs
// permission_key, app/busy.rs Phase::Permission, ui/form.rs
// permission_presentation + always_lines) is NOT a centred dialog:
// it is a dock panel that replaces the composer, with no dim of the
// background. The bar is background.action.primary.focused (#23344B)
// on the dialog background (#141414); the body is #141414 and the
// footer is a raised band (#202020). The busy phase reads
// "Waiting for permission…" in warning amber, with no "esc to
// interrupt" hint.
//
// Structure (bash demo, sel=once), 9 rows: bar, header ("△ Permission
// required"), title ("# Shell command"), blank, body line
// ("$ go version"), bar, band bar, band content, band bar. The band
// content has the options on the left (" Allow once ", " Always
// allow ", " Reject ", selected: white on #23344B) and the hints on
// the right ("ctrl+f fullscreen ⇆ select enter confirm", ending 3
// cells before the panel edge). With sel=always the body shows the
// always_lines instead of the tool line.

// permLine is one body line of the permission panel.
type permLine struct {
	text  string
	muted bool
}

// permissionRequest is a pending permission prompt.
type permissionRequest struct {
	action   string // canonical action ("bash", "read", "grep", …)
	icon     string // "#", "→", "✱", "⚙", …
	title    string // "Shell command", "Read README.md", …
	lines    []permLine
	save     []string // patterns the "always" choice would allow
	options  []string // "once"/"always"/"reject" (always only with save)
	sel      int
	expanded bool   // ctrl+f fullscreen: the panel shows the full diff/body
	command  string // the tool's command/body, for the outcome message
	// ask is the loop-driven ask this panel answers (stage 2 step
	// 2): nil for the stage-1 demo trigger (right-click on a tool
	// call), non-nil when the agent loop is waiting on the reply
	// channel for the user's choice.
	ask *permissionAsk
}

// newPermissionRequest builds the panel for one tool call: the
// presentation (icon, title, body lines) and the "always" save
// patterns for its action and resource.
func newPermissionRequest(action, resource string, ask *permissionAsk) *permissionRequest {
	icon, title, lines := permissionPresentation(action, resource)
	save := permissionSave(action, resource)
	return &permissionRequest{
		action:  action,
		icon:    icon,
		title:   title,
		lines:   lines,
		save:    save,
		options: permissionOptions(save),
		command: resource,
		ask:     ask,
	}
}

// permissionPresentation mirrors ocd's ui/form.rs
// permission_presentation: icon, title and body lines for an action
// and its first resource. Shell-like lines are base colour, the rest
// muted (ocd permission_lines).
func permissionPresentation(action, resource string) (icon, title string, lines []permLine) {
	switch action {
	case "bash", "shell":
		return "#", "Shell command", []permLine{{text: "$ " + resource}}
	case "read":
		return "→", "Read " + resource, []permLine{{text: "Path: " + resource, muted: true}}
	case "list":
		return "→", "List " + resource, []permLine{{text: "Path: " + resource, muted: true}}
	case "grep":
		return "✱", `Grep "` + resource + `"`, []permLine{{text: "Pattern: " + resource, muted: true}}
	case "glob":
		return "✱", `Glob "` + resource + `"`, []permLine{{text: "Pattern: " + resource, muted: true}}
	case "share_file":
		// An external client asking to hand this file out
		// through a temporary download link (full control).
		// No "always" save pattern: each share is approved
		// once, unless the user wrote a share_file rule.
		return "→", "Share " + resource, []permLine{
			{text: "Path: " + resource, muted: true},
			{text: "An external client will get a temporary download link for this file.", muted: true},
		}
	default:
		return "⚙", "Call tool " + action, []permLine{{text: "Tool: " + action, muted: true}}
	}
}

// permissionSave is the "always" pattern list for an action: one
// "<prefix> *" pattern per shell subcommand ("git status *", not
// the old "<first word> *" which approved the whole program —
// see shellSavePatterns), the resource itself for
// read/list/grep/glob, nothing otherwise (then the prompt only
// offers once/reject, as in ocd).
func permissionSave(action, resource string) []string {
	switch action {
	case "bash", "shell":
		return shellSavePatterns(resource)
	case "read", "list", "grep", "glob":
		if resource != "" {
			return []string{resource}
		}
	}
	return nil
}

// permissionOptions is the option list: once/always/reject when
// there are save patterns, once/reject otherwise.
func permissionOptions(save []string) []string {
	if len(save) > 0 {
		return []string{"once", "always", "reject"}
	}
	return []string{"once", "reject"}
}

// permissionOptionLabel is the button text of an option.
func permissionOptionLabel(opt string) string {
	switch opt {
	case "once":
		return "Allow once"
	case "always":
		return "Always allow"
	case "reject":
		return "Reject"
	}
	return opt
}

// requestPermissionForTool opens the permission panel for the tool
// call at messages[idx] (right-click on a tool call in the
// transcript, stage-1 demo trigger). The session becomes running
// while the prompt is pending (ocd Phase::Permission).
func (m *Model) requestPermissionForTool(idx int) {
	msgs := m.cur().messages
	if idx < 0 || idx >= len(msgs) {
		return
	}
	msg := msgs[idx]
	action := msg.Title
	if action == "" {
		action = "shell"
	}
	req := newPermissionRequest(action, msg.Body, nil)
	// Full access (gopencode advanced setting "Permissions
	// mode"): no prompt — the tool is auto-accepted and the
	// outcome is recorded as a system line, like a resolved
	// permission. The session never enters the waiting phase.
	if m.permMode == permFull {
		m.permOutcome = "auto"
		m.append(Message{Role: "system", Body: "Auto-accepted (full access): " + req.toolRef()})
		return
	}
	m.permission = req
	m.cur().running = true
	m.cur().busySecs = 0
	m.resize()
}

// toolRef is the tool reference used in the outcome message:
// "$ <command>" for shell, the title otherwise. A multi-line
// command (a heredoc, a script) is shortened to its first line:
// the outcome line must stay one line, not repeat the whole
// command the tool row already shows.
func (p *permissionRequest) toolRef() string {
	if p.action == "bash" || p.action == "shell" {
		return "$ " + firstLine(p.command)
	}
	return p.title
}
func (p *permissionRequest) alwaysLines() []permLine {
	lines := []permLine{{text: "This will always allow the following patterns for this project.", muted: true}}
	for _, pat := range p.save {
		lines = append(lines, permLine{text: "- " + pat})
	}
	return lines
}

// permissionBodyLines is the body under the title: the always_lines
// when "Always allow" is selected, the tool lines otherwise.
func (p *permissionRequest) bodyLines() []permLine {
	if p.sel < len(p.options) && p.options[p.sel] == "always" {
		return p.alwaysLines()
	}
	return p.lines
}

// permissionRows renders the panel, each row exactly inner cells
// wide (inner is the dock width, m.width-4). The bar is #23344B on
// #141414 in every row, including the band rows (the band line bg is
// #202020, the bar cell keeps #141414, as in ocd permission_lines).
func (m *Model) permissionRows(inner int) []string {
	p := m.permission
	bar := lipgloss.NewStyle().Foreground(selectedBG).Background(dialogBG).Render("┃")
	// A body row: bar + one pad cell + content, filled to inner.
	body := func(content string, used int) string {
		return bar + dialogSpaces(1) + content + dialogSpaces(inner-2-used)
	}
	var rows []string
	rows = append(rows, bar+dialogSpaces(inner-1))
	header := dialogSpaces(1) + dlgStyle(warningFG, false).Render("△") + dlgStyle(fgBase, false).Render(" Permission required")
	rows = append(rows, body(header, 1+1+len(" Permission required")))
	// The title row is only shown when the action is not "shell"
	// (ocd permission_lines: `if req.action != "shell"`).
	if p.action != "shell" {
		title := dialogSpaces(3) + dlgStyle(fgMuted, false).Render(p.icon+" ") + dlgStyle(fgBase, false).Render(p.title)
		rows = append(rows, body(title, 3+len(p.icon)+1+len(p.title)))
	}
	rows = append(rows, bar+dialogSpaces(inner-1))
	// Body lines wrap at inner-5 (ocd permission_lines wraps at
	// width-5, Word wrap).
	for _, l := range p.bodyLines() {
		st := dlgStyle(fgBase, false)
		if l.muted {
			st = dlgStyle(fgMuted, false)
		}
		for _, wline := range wrapText(l.text, inner-5) {
			rows = append(rows, body(dialogSpaces(1)+st.Render(wline), 1+len([]rune(wline))))
		}
	}
	rows = append(rows, bar+dialogSpaces(inner-1))
	// Footer band: bar, bar, content, bar (ocd: the band is three
	// rows: two bar-only rows around the content row).
	rows = append(rows, bar+footerSpaces(inner-1))
	// Band content: options left, hints right (ending 3 cells
	// before the panel edge).
	var left strings.Builder
	leftW := 0
	for i, opt := range p.options {
		if i > 0 {
			left.WriteString(footerSpaces(1))
			leftW++
		}
		label := " " + permissionOptionLabel(opt) + " "
		if i == p.sel {
			left.WriteString(selStyle(fgBase, false).Render(label))
		} else {
			left.WriteString(footStyle(fgBase).Render(label))
		}
		leftW += len(label)
	}
	var right strings.Builder
	rightW := 0
	right.WriteString(footStyle(fgBase).Render("ctrl+f"))
	right.WriteString(footStyle(fgMuted).Render(" fullscreen"))
	rightW += len("ctrl+f fullscreen")
	if len(p.options) > 1 {
		right.WriteString(footStyle(bgRaised).Render("  "))
		right.WriteString(footStyle(fgBase).Render("⇆"))
		right.WriteString(footStyle(fgMuted).Render(" select"))
		rightW += 2 + 1 + len(" select")
	}
	right.WriteString(footStyle(bgRaised).Render("  "))
	right.WriteString(footStyle(fgBase).Render("enter"))
	right.WriteString(footStyle(fgMuted).Render(" confirm"))
	rightW += 2 + len("enter confirm")
	// band_line: [bar, pad(2)] + left + pad(inner-3-3-lw-rw) + right.
	fill := inner - 3 - 3 - leftW - rightW
	if fill < 0 {
		fill = 0
	}
	rows = append(rows, bar+footerSpaces(2)+left.String()+footerSpaces(fill)+right.String()+footerSpaces(3))
	rows = append(rows, bar+footerSpaces(inner-1))
	return rows
}

// handlePermissionKey handles one key while the permission panel is
// open (ocd app/input.rs permission_key): ←/h and →/l move the
// selection (wrap), Enter confirms, ctrl+f toggles fullscreen,
// Esc or ctrl+c reject (collapsing the fullscreen first, when
// expanded). Returns true when the key was consumed.
func (m *Model) handlePermissionKey(msg tea.KeyMsg) bool {
	p := m.permission
	if p == nil {
		return false
	}
	switch msg.String() {
	case "left", "h":
		p.sel = (p.sel - 1 + len(p.options)) % len(p.options)
		// The panel's body lines depend on the selection
		// ("Always allow" shows its own lines): resize the
		// viewport for the new dock height, or the frame
		// outgrows the terminal (screenshot 374).
		m.resize()
		return true
	case "right", "l":
		p.sel = (p.sel + 1) % len(p.options)
		m.resize()
		return true
	case "enter":
		m.resolvePermission(p.options[p.sel])
		return true
	case "ctrl+f":
		p.expanded = !p.expanded
		// Fullscreen shows the full body: same resize, the
		// panel height changes with it.
		m.resize()
		return true
	case "esc", "ctrl+c":
		if p.expanded {
			p.expanded = false
			return true
		}
		m.resolvePermission("reject")
		return true
	}
	return true // the panel swallows every other key (prompt inactive)
}

// resolvePermission closes the panel, stops the busy phase and
// records the outcome. Stage 1 does not execute the tool: the
// outcome is shown as a system line in the transcript. (ocd's
// rejecting flow — a child-session "Tell OpenCode what to do
// differently" prompt — is not implemented: gopencode has no child
// sessions, so a root reject is immediate, as in ocd.)
//
// Stage 2 step 2: when the panel answers a loop-driven ask
// (req.ask != nil), the choice is sent back on the ask's reply
// channel so the waiting executor can run or refuse the tool.
// "Always allow" persists the save patterns, so the next matching
// call is auto-accepted without a prompt. A plain "reject" comes
// back through the ask wrapper as a PermissionDeniedError, which
// the loop must use to STOP the turn (STEP_INTERRUPTED) instead of
// feeding the refusal back for the model to retry; a rejection
// with feedback ("reject:<feedback>") comes back as a
// PermissionCorrectedError, which the loop feeds back as a tool
// error so the model can correct course. See permission_policy.go
// for the exact agent.go hookup.
// resolvePermissionFeedback answers a loop-driven ask with a
// rejection WITH feedback ("do it differently"): the panel has no
// feedback input yet, so this is the mechanism the future input
// calls — it sends the "reject:<feedback>" decision the ask
// wrapper (wrapPermissionAsk) turns into a
// PermissionCorrectedError, and the model gets the feedback as a
// tool error instead of the turn stopping. A plain "reject" (no
// feedback) stops the turn via PermissionDeniedError.
func (m *Model) resolvePermissionFeedback(feedback string) {
	if m.permission == nil {
		return
	}
	m.resolvePermission(rejectDecision(feedback))
}

func (m *Model) resolvePermission(choice string) {
	p := m.permission
	if p == nil {
		return
	}
	m.permOutcome = choice
	m.permission = nil
	var body string
	switch choice {
	case "once":
		body = "Allowed once: " + p.toolRef()
	case "always":
		body = "Always allowed: " + strings.Join(p.save, ", ")
	case "reject":
		body = "Rejected: " + p.toolRef()
	default:
		// "reject:<feedback>": a rejection with feedback (see
		// resolvePermissionFeedback). The ask wrapper turns it
		// into a PermissionCorrectedError, so the model receives
		// the feedback as a tool error and can correct course
		// instead of retrying the same call.
		if strings.HasPrefix(choice, "reject:") {
			body = "Rejected with feedback: " + p.toolRef()
		}
	}
	if p.ask != nil {
		if choice == "always" {
			for _, pat := range p.save {
				saveAllowedPermission(pat)
			}
		}
		select {
		case p.ask.reply <- choice:
		default:
			// Nobody is waiting any more (turn cancelled):
			// the decision is dropped, the outcome line still shows.
		}
		// The outcome belongs to the session the tool call came
		// from, which may be a background tab. In a client's tab
		// (a remote task's or a direct call's ask) it carries
		// the client's green origin, like the call itself.
		if s := m.sessionByID(p.ask.sessionID); s != nil {
			msg := Message{Role: "system", Body: body}
			if m.remoteActionIn(s.id) {
				msg.OriginClient, msg.OriginKind = s.OriginClient, s.OriginKind
			}
			m.appendToSession(s, msg)
		} else {
			m.append(Message{Role: "system", Body: body})
		}
		m.resize()
		return
	}
	m.cur().running = false
	m.resize()
	m.append(Message{Role: "system", Body: body})
}
