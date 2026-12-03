package tui

import (
	"strconv"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// --- agent question form (piece 5) -----------------------------------------
//
// ocd's question form (app/view.rs form_lines, app/input.rs form_key,
// app/busy.rs Phase::Question) is, like the permission prompt, a dock
// panel that replaces the composer, not a centred dialog: the bar is
// background.action.primary.focused (#23344B) on #141414, the body is
// #141414, and — unlike permissions — the hints sit on #141414 too
// (no raised band). The busy phase reads "Waiting for your answer…"
// in warning amber, with no "esc to interrupt" hint.
//
// Structure (single-select with a custom row), 11 rows for the demo
// question: bar, title (muted), blank, prompt, one row per option
// ("N. " + label: accent when active, muted number + white label
// otherwise), the custom row ("N. Type your own answer", muted),
// bar, hints ("↑↓ select enter submit esc dismiss"), bar.
//
// Keys (ocd form_key, single-select): ↑/k and ↓/j move the row
// (wrap over options + custom), Enter on an option submits it at
// once, a digit 1-9 selects and submits an option at once, Enter on
// the custom row starts editing (text, Enter submits, Esc leaves
// edit mode), Esc dismisses, ctrl+c cancels.

// questionOption is one selectable answer.
type questionOption struct {
	label string
	desc  string // shown below the label when set (demo options have none)
}

// questionForm is a pending agent question.
type questionForm struct {
	title   string
	prompt  string
	options []questionOption
	custom  bool
	row     int  // selected row: 0..len(options)-1, then the custom row
	editing bool // editing a custom answer
	text    string
	cursor  int
}

// totalRows is the number of selectable rows (options + custom).
func (q *questionForm) totalRows() int {
	n := len(q.options)
	if q.custom {
		n++
	}
	return n
}

// askAgentQuestion opens the demo question (right-click on an
// assistant message in the transcript, stage-1 demo trigger). The
// session becomes running while the question is pending (ocd
// Phase::Question).
func (m *Model) askAgentQuestion() {
	m.question = &questionForm{
		title:  "Question",
		prompt: "Which approach should I take for this change?",
		options: []questionOption{
			{label: "Keep the current structure"},
			{label: "Split into smaller modules"},
			{label: "Rewrite from scratch"},
		},
		custom: true,
	}
	m.cur().running = true
	m.cur().busySecs = 0
	m.resize()
}

// questionRows renders the panel, each row exactly inner cells wide
// (inner is the dock width, m.width-4).
func (m *Model) questionRows(inner int) []string {
	q := m.question
	bar := lipgloss.NewStyle().Foreground(selectedBG).Background(dialogBG).Render("┃")
	body := func(content string, used int) string {
		return bar + dialogSpaces(1) + content + dialogSpaces(inner-2-used)
	}
	var rows []string
	rows = append(rows, bar+dialogSpaces(inner-1))
	rows = append(rows, body(dlgStyle(fgMuted, false).Render(q.title), len(q.title)))
	rows = append(rows, bar+dialogSpaces(inner-1))
	for _, line := range wrapText(q.prompt, inner-5) {
		rows = append(rows, body(dlgStyle(fgBase, false).Render(line), len([]rune(line))))
	}
	for i, opt := range q.options {
		active := i == q.row
		num := dlgStyle(fgMuted, false)
		lbl := dlgStyle(fgBase, false)
		if active {
			num = dlgStyle(accent, false)
			lbl = dlgStyle(accent, false)
		}
		content := num.Render(strconv.Itoa(i+1)+". ") + lbl.Render(opt.label)
		rows = append(rows, body(content, len(strconv.Itoa(i+1))+2+len([]rune(opt.label))))
		if opt.desc != "" {
			desc := dialogSpaces(3) + dlgStyle(fgMuted, false).Render(opt.desc)
			rows = append(rows, body(desc, 3+len([]rune(opt.desc))))
		}
	}
	if q.custom {
		i := len(q.options)
		active := i == q.row
		num := dlgStyle(fgMuted, false)
		if active {
			num = dlgStyle(accent, false)
		}
		text := q.text
		if text == "" {
			text = "Type your own answer"
		}
		tst := dlgStyle(fgMuted, false)
		if q.editing {
			tst = dlgStyle(accent, false)
		}
		content := num.Render(strconv.Itoa(i+1)+". ") + tst.Render(text)
		rows = append(rows, body(content, len(strconv.Itoa(i+1))+2+len([]rune(text))))
	}
	rows = append(rows, bar+dialogSpaces(inner-1))
	escWord := " dismiss"
	if q.editing {
		escWord = " close"
	}
	hints := dlgStyle(fgBase, false).Render("↑↓") + dlgStyle(fgMuted, false).Render(" select") +
		dialogSpaces(2) + dlgStyle(fgBase, false).Render("enter") + dlgStyle(fgMuted, false).Render(" submit") +
		dialogSpaces(2) + dlgStyle(fgBase, false).Render("esc") + dlgStyle(fgMuted, false).Render(escWord)
	rows = append(rows, body(hints, len("↑↓ select  enter submit  esc")+len(escWord)))
	rows = append(rows, bar+dialogSpaces(inner-1))
	return rows
}

// questionEdit edits the custom answer text (runes, backspace,
// delete, cursor movement).
func (q *questionForm) questionEdit(msg tea.KeyMsg) {
	switch msg.String() {
	case "backspace":
		if q.cursor > 0 {
			r, _ := utf8.DecodeLastRuneInString(q.text[:q.cursor])
			q.text = q.text[:q.cursor-len(string(r))] + q.text[q.cursor:]
			q.cursor -= len(string(r))
		}
	case "delete":
		if q.cursor < len(q.text) {
			_, sz := utf8.DecodeRuneInString(q.text[q.cursor:])
			q.text = q.text[:q.cursor] + q.text[q.cursor+sz:]
		}
	case "left":
		if q.cursor > 0 {
			_, sz := utf8.DecodeLastRuneInString(q.text[:q.cursor])
			q.cursor -= sz
		}
	case "right":
		if q.cursor < len(q.text) {
			_, sz := utf8.DecodeRuneInString(q.text[q.cursor:])
			q.cursor += sz
		}
	case "home":
		q.cursor = 0
	case "end":
		q.cursor = len(q.text)
	default:
		if len(msg.Runes) > 0 {
			r := msg.Runes[0]
			if r >= ' ' {
				q.text = q.text[:q.cursor] + string(r) + q.text[q.cursor:]
				q.cursor += len(string(r))
			}
		}
	}
}

// handleQuestionKey handles one key while the question form is open
// (ocd app/input.rs form_key, single-select). Returns true when the
// key was consumed (the form swallows every key while open).
func (m *Model) handleQuestionKey(msg tea.KeyMsg) bool {
	q := m.question
	if q == nil {
		return false
	}
	if q.editing {
		switch msg.String() {
		case "enter":
			m.resolveQuestion(q.text, false)
			return true
		case "esc":
			q.editing = false
			return true
		case "ctrl+c":
			m.resolveQuestion("", true)
			return true
		}
		q.questionEdit(msg)
		return true
	}
	switch msg.String() {
	case "up", "k":
		q.row = (q.row - 1 + q.totalRows()) % q.totalRows()
	case "down", "j":
		q.row = (q.row + 1) % q.totalRows()
	case "enter":
		if q.row < len(q.options) {
			m.resolveQuestion(q.options[q.row].label, false)
		} else {
			q.editing = true
		}
	case "esc", "ctrl+c":
		m.resolveQuestion("", true)
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		idx := int(msg.String()[0] - '1')
		if idx < len(q.options) {
			m.resolveQuestion(q.options[idx].label, false)
		} else if idx == len(q.options) && q.custom {
			q.row = idx
			q.editing = true
		}
	}
	return true // the form swallows every other key (prompt inactive)
}

// resolveQuestion closes the form, stops the busy phase and records
// the outcome. A dismissed question leaves no trace; an answer is
// shown as a system line in the transcript (stage 1: the agent does
// not exist yet, so there is no follow-up to run).
func (m *Model) resolveQuestion(answer string, dismissed bool) {
	if m.question == nil {
		return
	}
	m.question = nil
	m.cur().running = false
	m.resize()
	if dismissed {
		m.questOutcome = "dismissed"
		return
	}
	m.questOutcome = answer
	m.append(Message{Role: "system", Body: "Answer: " + answer})
}
