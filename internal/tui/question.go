package tui

import (
	"strconv"
	"strings"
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
//
// Multi-select (multiple: true) keeps the same movement and adds
// checkboxes: space toggles the highlighted option (ocd form_key:
// "space" if multi), a digit moves to that option and toggles it
// instead of submitting, and Enter submits the checked set. Ocd
// submits a multiselect from its review tab; this dock form has no
// tabs (questions are asked one at a time), so Enter is the
// explicit submit. Enter with nothing checked does nothing. The
// custom row works as in ocd: Enter (or space, or its digit)
// starts editing, Enter while editing commits the text into the
// checked set and returns to the list, and the final Enter sends
// the checked labels plus the custom text, joined with ", ".

// questionOption is one selectable answer.
type questionOption struct {
	label string
	desc  string // shown below the label when set (demo options have none)
}

// questionForm is a pending agent question.
type questionForm struct {
	title    string
	prompt   string
	options  []questionOption
	custom   bool
	multiple bool   // multi-select: checkboxes + explicit Enter submit
	checked  []bool // per-option checks (multiple only)
	// customText is the committed custom answer (multiple only):
	// Enter while editing commits it into the checked set, shown
	// checked on the custom row; text is the edit buffer.
	customText string
	customIn   bool
	row        int  // selected row: 0..len(options)-1, then the custom row
	editing    bool // editing a custom answer
	text       string
	cursor     int
}

// newQuestionForm builds the form for one tool question.
func newQuestionForm(title, prompt string, options []questionOption, multiple bool) *questionForm {
	q := &questionForm{
		title:    title,
		prompt:   prompt,
		options:  options,
		custom:   true,
		multiple: multiple,
	}
	if multiple {
		q.checked = make([]bool, len(options))
	}
	return q
}

// toggle flips one option's check (multiple only).
func (q *questionForm) toggle(i int) {
	if i >= 0 && i < len(q.checked) {
		q.checked[i] = !q.checked[i]
	}
}

// multiAnswer is the checked set as one answer string: the checked
// labels in option order, then the committed custom text (unless it
// duplicates a checked label, as in ocd's set_answer), joined with
// ", " — opencode's answer format for a multi-select question.
func (q *questionForm) multiAnswer() string {
	var picks []string
	for i, opt := range q.options {
		if i < len(q.checked) && q.checked[i] {
			picks = append(picks, opt.label)
		}
	}
	if q.customIn && q.customText != "" {
		dup := false
		for _, p := range picks {
			if p == q.customText {
				dup = true
			}
		}
		if !dup {
			picks = append(picks, q.customText)
		}
	}
	return strings.Join(picks, ", ")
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
		content := num.Render(strconv.Itoa(i+1) + ". ")
		used := len(strconv.Itoa(i+1)) + 2
		if q.multiple {
			box, boxStyle := "[ ] ", dlgStyle(fgMuted, false)
			if i < len(q.checked) && q.checked[i] {
				box, boxStyle = "[✓] ", dlgStyle(accent, false)
			}
			content += boxStyle.Render(box)
			used += 4
		}
		content += lbl.Render(opt.label)
		rows = append(rows, body(content, used+len([]rune(opt.label))))
		if opt.desc != "" {
			indent := 3
			if q.multiple {
				indent = 7
			}
			desc := dialogSpaces(indent) + dlgStyle(fgMuted, false).Render(opt.desc)
			rows = append(rows, body(desc, indent+len([]rune(opt.desc))))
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
		if q.multiple && !q.editing {
			text = q.customText
		}
		if text == "" {
			text = "Type your own answer"
		}
		tst := dlgStyle(fgMuted, false)
		if q.editing {
			tst = dlgStyle(accent, false)
		}
		content := num.Render(strconv.Itoa(i+1) + ". ")
		used := len(strconv.Itoa(i+1)) + 2
		if q.multiple {
			box, boxStyle := "[ ] ", dlgStyle(fgMuted, false)
			if q.customIn {
				box, boxStyle = "[✓] ", dlgStyle(accent, false)
			}
			content += boxStyle.Render(box)
			used += 4
		}
		content += tst.Render(text)
		rows = append(rows, body(content, used+len([]rune(text))))
	}
	rows = append(rows, bar+dialogSpaces(inner-1))
	escWord := " dismiss"
	if q.editing {
		escWord = " close"
	}
	hints := dlgStyle(fgBase, false).Render("↑↓") + dlgStyle(fgMuted, false).Render(" select") +
		dialogSpaces(2)
	hintLen := len("↑↓ select  ")
	if q.multiple && !q.editing {
		hints += dlgStyle(fgBase, false).Render("space") + dlgStyle(fgMuted, false).Render(" toggle") +
			dialogSpaces(2)
		hintLen += len("space toggle  ")
	}
	hints += dlgStyle(fgBase, false).Render("enter") + dlgStyle(fgMuted, false).Render(" submit") +
		dialogSpaces(2) + dlgStyle(fgBase, false).Render("esc") + dlgStyle(fgMuted, false).Render(escWord)
	rows = append(rows, body(hints, hintLen+len("enter submit  esc")+len(escWord)))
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
// (ocd app/input.rs form_key). Returns true when the key was
// consumed (the form swallows every key while open).
func (m *Model) handleQuestionKey(msg tea.KeyMsg) bool {
	q := m.question
	if q == nil {
		return false
	}
	if q.editing {
		switch msg.String() {
		case "enter":
			if q.multiple {
				// Commit the custom text into the checked
				// set and return to the list (ocd's
				// set_answer appends it); the final Enter
				// on an option row submits the set. An
				// empty text commits nothing and clears
				// any earlier custom answer.
				q.customText = q.text
				q.customIn = q.text != ""
				q.editing = false
				return true
			}
			m.resolveQuestion(q.text, false)
			return true
		case "esc":
			if q.multiple {
				q.text = q.customText // drop the uncommitted edit
				q.cursor = len(q.text)
			}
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
	case " ":
		// Space toggles in multi-select (ocd form_key); on the
		// custom row it starts editing, like Enter. In
		// single-select space does nothing.
		if q.multiple {
			if q.row < len(q.options) {
				q.toggle(q.row)
			} else {
				q.startCustomEdit()
			}
		}
	case "enter":
		if q.row < len(q.options) {
			if q.multiple {
				// Explicit submit of the checked set; with
				// nothing checked Enter does nothing (the
				// form stays open, Esc still dismisses).
				if ans := q.multiAnswer(); ans != "" {
					m.resolveQuestion(ans, false)
				}
			} else {
				m.resolveQuestion(q.options[q.row].label, false)
			}
		} else {
			q.startCustomEdit()
		}
	case "esc", "ctrl+c":
		m.resolveQuestion("", true)
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		idx := int(msg.String()[0] - '1')
		if idx < len(q.options) {
			if q.multiple {
				q.row = idx
				q.toggle(idx)
			} else {
				m.resolveQuestion(q.options[idx].label, false)
			}
		} else if idx == len(q.options) && q.custom {
			q.row = idx
			q.startCustomEdit()
		}
	}
	return true // the form swallows every other key (prompt inactive)
}

// startCustomEdit opens the custom row for editing. In
// multi-select the buffer starts from the committed custom text,
// so it can be revised; in single-select it keeps whatever was
// typed before (today's behaviour).
func (q *questionForm) startCustomEdit() {
	if q.multiple {
		q.text = q.customText
		q.cursor = len(q.text)
	}
	q.editing = true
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
