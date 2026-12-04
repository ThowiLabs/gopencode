package tui

import (
	"math/rand/v2"
	"strings"
)

// Ghost text (inline grey completion) and the rotating placeholder.
//
// What ocd actually does (verified against the v0.5.4 source in
// /tmp/ocd-inspect and live captures — there is NO ghost text in
// ocd: nothing is rendered after the cursor while typing, and the
// source has no "ghost"/"suggestion" in the prompt rendering):
//   - placeholder: app/view.rs placeholder_text picks one of three
//     texts at random (app/mod.rs: placeholder =
//     rand::random_range(0..3) at startup and on every route change,
//     input.rs: also when "!" starts shell mode):
//     "Fix a TODO in the codebase", "What is the tech stack of this
//     project?", "Fix broken tests", rendered as
//     `Ask anything… "<text>"` on the home screen only (in a
//     session the placeholder is "").
//   - completion keys: prompt.autocomplete.complete is Tab and
//     prompt.autocomplete.select is Return, both for the autocomplete
//     popup — there is no separate ghost-text accept key in ocd.
//
// This stage implements the placeholder rotation exactly like ocd,
// and adds the ghost text as a new visual feature on top:
//   - ghost source: the most recent earlier user message that starts
//     with the current input (case-insensitive prefix) — the text
//     already written. The "/" commands keep their own completion
//     mechanism (the popup + Tab, 1:1 with ocd), so no ghost is
//     shown while any popup is open, which also keeps the verified
//     "/" screen at 0 diffs.
//   - rendering: the remainder in muted grey (#808080, the
//     placeholder colour) on the raised composer background, right
//     after the cursor; the cursor stays at the end of the real text.
//   - acceptance: Tab or Right arrow (→). Tab is the standard
//     inline-accept key: in ocd Tab completes the autocomplete
//     suggestion, and the ghost is gopencode's inline suggestion,
//     so Tab accepts it; Right is kept as a second accept key.
//     At the end of the input Right otherwise does nothing, so it is
//     free for this.

// placeholderTexts is ocd's rotation (view.rs placeholder_text,
// normal mode; the shell variants "ls -la" / "git status" / "pwd"
// belong to the "!" shell mode, which this stage does not have).
var placeholderTexts = []string{
	"Fix a TODO in the codebase",
	"What is the tech stack of this project?",
	"Fix broken tests",
}

// placeholderText renders the home placeholder for index i:
// `Ask anything… "<text>"`.
func placeholderText(i int) string {
	if len(placeholderTexts) == 0 {
		return ""
	}
	return "Ask anything… \"" + placeholderTexts[i%len(placeholderTexts)] + "\""
}

// setPlaceholder picks placeholder index i and applies it to the
// composer (ocd re-randomises on startup and on route change).
func (m *Model) setPlaceholder(i int) {
	m.placeholderIdx = i % len(placeholderTexts)
	m.textarea.Placeholder = placeholderText(m.placeholderIdx)
}

// rotatePlaceholder picks a new random placeholder (ocd:
// rand::random_range(0..3)).
func (m *Model) rotatePlaceholder() {
	m.setPlaceholder(rand.IntN(len(placeholderTexts)))
}

// ghostSuggestion returns the grey inline completion for the current
// composer input: the remainder of the most recent earlier user
// message that starts with the input. "" when there is none, when
// the cursor is not at the end of the (single-line) input, or when
// a popup/dialog is open.
func (m Model) ghostSuggestion() string {
	if m.dialog.kind != dialogNone || m.tabMenu != nil {
		return ""
	}
	if m.slashActive() || m.mentionActive() {
		return ""
	}
	v := m.textarea.Value()
	if v == "" || strings.Contains(v, "\n") {
		return ""
	}
	// The cursor must be at the end: otherwise the suggestion would
	// not continue the text under the cursor.
	if li := m.textarea.LineInfo(); li.Height > 1 || li.ColumnOffset+li.StartColumn != len([]rune(v)) {
		return ""
	}
	// Most recent user message first: sessions newest-last, messages
	// newest-last, so iterate both backwards.
	for si := len(m.sessions) - 1; si >= 0; si-- {
		msgs := m.sessions[si].messages
		for mi := len(msgs) - 1; mi >= 0; mi-- {
			msg := msgs[mi]
			if msg.Role != "user" {
				continue
			}
			body := strings.SplitN(msg.Body, "\n", 2)[0]
			br := []rune(body)
			vr := []rune(v)
			if len(br) > len(vr) && strings.EqualFold(string(br[:len(vr)]), v) {
				return string(br[len(vr):])
			}
		}
	}
	return ""
}

// spliceGhost inserts the ghost suggestion into a textarea view:
// the view is "text + cursor cell + padding" (padded to the full
// inner width); the ghost replaces the padding after the cursor
// cell, truncated to the room left. The ghost cells are muted grey
// (#808080) on the raised composer background. "" when the value
// does not fit on one row (wrapped input cannot show a suffix).
func spliceGhost(view, value, ghost string, inner int) string {
	cells := parseLine(view)
	textW := len([]rune(value))
	// The cursor cell sits right after the text; the ghost goes
	// after it. If the text plus cursor already fills the row,
	// there is no room for a ghost.
	if textW+1 >= inner || textW+1 > len(cells) {
		return ""
	}
	keep := make([]cell, textW+1)
	copy(keep, cells[:textW+1])
	room := inner - (textW + 1)
	gr := []rune(ghost)
	if len(gr) > room {
		gr = gr[:room]
	}
	for _, r := range gr {
		keep = append(keep, cell{ch: r, fg: rgbOf(128, 128, 128), bg: rgbOf(32, 32, 32)})
	}
	for len(keep) < inner {
		keep = append(keep, cell{ch: ' ', fg: defaultFG, bg: rgbOf(32, 32, 32)})
	}
	return renderCells(keep)
}
