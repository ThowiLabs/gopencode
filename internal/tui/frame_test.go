package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// TestFrameHeightNeverExceedsTerminal: the Bubble Tea standard
// renderer repaints by homing the cursor and writing the frame
// top to bottom; a frame taller than the terminal (or a line
// wider than it, which the terminal wraps onto a second physical
// row) scrolls the alternate screen, and every 80 ms spinner
// repaint leaves another stale copy of the status strip and the
// footer behind — the stacked "Preparing edit… (42s…)" / footer
// copies of screenshot 374. The frame must therefore be exactly
// the terminal height in every state a running turn can reach:
// the shell phase adds its "$ <command>" detail row, a queued
// inbox message adds a row, and multi-line composer input grows
// the dock — none of them may push the frame past the height.
func TestFrameHeightNeverExceedsTerminal(t *testing.T) {
	check := func(t *testing.T, name string, m Model) {
		t.Helper()
		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) != 32 {
			t.Errorf("%s: view has %d lines, want 32 (terminal height)", name, len(lines))
		}
		for i, line := range lines {
			if w := lipgloss.Width(line); w > 120 {
				t.Errorf("%s: line %d is %d cells wide, want <= 120 (a wider line wraps and scrolls the frame): %q", name, i, w, stripANSI(line))
			}
		}
	}

	// Idle session view: the baseline.
	m := sessionModel(t)
	check(t, "idle", m)

	// A turn starts: running, waiting phase. resize() runs at
	// turn start, so the viewport shrinks for the running strip.
	m.sessions[0].running = true
	m.sessions[0].busyPhase = ""
	m.resize()
	check(t, "running waiting", m)

	// The model calls a shell tool: the strip gains the "$ cmd"
	// detail row, and the handler does NOT resize (the phase
	// change rides the normal event path).
	setToolBusyPhase(&m.sessions[0], openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"sleep 25"}`}}, "sleep 25")
	check(t, "running shell", m)

	// The user types a follow-up while the turn runs: it queues
	// in the inbox and the strip gains a "1 queued" row.
	m.sessions[0].inbox = append(m.sessions[0].inbox, inboxItem{text: "y el css?"})
	check(t, "running shell + queued", m)

	// The follow-up is multi-line in the composer (pasted text):
	// the dock grows past its 6 rows.
	m.textarea.SetValue("primera linea\nsegunda linea\ntercera linea")
	m.resize()
	check(t, "running shell + queued + multiline input", m)

	// Back to a single-line composer, shell done, another tool:
	// the edit phase has no detail row.
	m.textarea.SetValue("")
	m.sessions[0].inbox = nil
	setToolBusyPhase(&m.sessions[0], openai.ToolCall{Function: openai.FunctionCall{Name: "edit", Arguments: `{"path":"landing.html"}`}}, "landing.html")
	m.resize()
	check(t, "running edit", m)

	// Scrolled up from the bottom: the "Jump to latest ↓" row
	// replaces the blank row, same count — but check anyway.
	m.viewport.GotoTop()
	check(t, "running edit scrolled up", m)
}

// TestFrameLinesNeverWrapOnSoftHyphen: a soft hyphen (U+00AD) in
// transcript content must not make a rendered row wider than the
// terminal. Lipgloss measures it as zero cells, but real terminals
// (Windows Terminal, tmux) render it as a hyphen, one cell — the
// same class as the tab bug (screenshot 374): a row the app
// measured as fitting is one cell too wide on screen, wraps, and
// scrolls the frame on every repaint, leaving stale rows behind
// and the dock missing (screenshot 384).
//
// Screenshot 384 had two stacked causes for that one visible
// symptom. First, the highlighters shredded multi-byte runes:
// highlightLine's generic fallback (and highlightGoLine's
// default branch) pushed string(byte) for each byte, so the
// file's proper "subtitulos" (with an accented i) displayed
// double-encoded — the accented i shredding into a tilde-A plus
// a soft hyphen. Second, that shredded soft hyphen measures zero
// cells for lipgloss while the terminal renders it as one hyphen,
// so the diff row overflowed and scrolled the frame. The test
// below covers both: the proper accented diff must render with
// the accent intact (not mojibake) with every frame row fitting,
// and a genuinely double-encoded file must still fit (its soft
// hyphen renders as the hyphen terminals show) in every other
// width-measured path.
func TestFrameLinesNeverWrapOnSoftHyphen(t *testing.T) {
	// The screenshot-384 shape: a split diff whose removed side
	// has two long lines and whose added side merges them into
	// one longer line, with the proper accented "subtitulos"
	// comment as a context line. At 160x43 the diff renders
	// split (the screenshot-384 layout) and the whole frame
	// must stay 43 rows of at most 160 terminal cells.
	patch384 := "@@ -29,7 +29,6 @@\n" +
		" /* ---------- subt\u00edtulos ---------- */\n" +
		" const cb = card && vis(card) ? R(card) : null;\n" +
		"-if (sub && sub.scrollWidth > sub.clientWidth+2) out.over.push({tag:'SUB-OVERFLOW-W', sw:sub.scrollWidth, cw:sub.clientWidth});\n" +
		"-if (sub && sub.scrollHeight > sub.clientHeight+2) out.over.push({tag:'SUB-OVERFLOW-H', sh:sub.scrollHeight, ch:sub.clientHeight});\n" +
		"+if (sub && sub.scrollWidth > sub.clientWidth+2) out.over.push({tag:'SUB-OVERFLOW-W', sw:sub.scrollWidth, cw:sub.clientWidth}); if (sub && sub.scrollHeight > sub.clientHeight+2) out.over.push({tag:'SUB-OVERFLOW-H', sh:sub.scrollHeight, ch:sub.clientHeight});\n" +
		" if (card && card.scrollWidth > card.clientWidth+2) out.over.push({tag:'CARD-OVERFLOW-W'});\n" +
		" if (card && card.scrollHeight > card.clientHeight+2) out.over.push({tag:'CARD-OVERFLOW-H'});\n" +
		" if (sb && cb && cb.b > sb.t - 8) out.ovlp.push({card_bottom:cb.b, sub_top:sb.t, gap: sb.t-cb.b});"
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = []Message{
		{Role: "user", Body: "Arregla los subt\u00edtulos"},
		{Role: "tool", Title: "edit", Body: "app.js", Patch: patch384},
	}
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 160, Height: 43})
	m = updated.(Model)
	m.viewport.GotoBottom()
	view := m.View()
	lines := strings.Split(view, "\n")
	if len(lines) != 43 {
		t.Errorf("view has %d lines, want 43 (terminal height)", len(lines))
	}
	seen := false
	for i, line := range lines {
		if w := termWidth(line); w > 160 {
			t.Errorf("line %d is %d cells wide on a terminal, want <= 160: %q", i, w, stripANSI(line))
		}
		if strings.Contains(stripANSI(line), "subt") {
			seen = true
		}
	}
	if !seen {
		t.Error("the accented diff line is not visible in the viewport; the width check above is vacuous")
	}
	// The accent must survive the highlighters intact: the
	// stripped view keeps "subtitulos" with its accented i,
	// and never the double-encoded tilde-A + soft hyphen.
	if !strings.Contains(stripANSI(view), "subt\u00edtulos") {
		t.Errorf("accented i did not survive rendering: %q", stripANSI(view))
	}
	if strings.Contains(stripANSI(view), "subt\u00c3\u00adtulos") {
		t.Errorf("rendered view still shows the double-encoded word: %q", stripANSI(view))
	}
	// A genuinely double-encoded file (its bytes already hold
	// the tilde-A + soft hyphen) still renders in the diff
	// without overflowing: the soft hyphen becomes the hyphen
	// terminals show, and every diff row fits its width.
	doublePatch := strings.Replace(patch384, "subt\u00edtulos", "subt\u00c3\u00adtulos", 1)
	doubleRows, _ := renderDiffRows(parsePatch(doublePatch), 149, true, 0, wrapWord, "")
	doubleJoined := strings.Join(doubleRows, "\n")
	for i, row := range doubleRows {
		if w := termWidth(row); w > 149 {
			t.Errorf("double-encoded diff row %d is %d cells wide on a terminal, want <= 149: %q", i, w, stripANSI(row))
		}
	}
	if !strings.Contains(stripANSI(doubleJoined), "subt\u00c3-tulos") {
		t.Errorf("double-encoded soft hyphen did not render as '-': %q", stripANSI(doubleJoined))
	}
	// A soft hyphen in shell output (segsToCells path): 108
	// chars, a soft hyphen, "TAIL". The app counts 108+0+4 =
	// 112 (fits in 116 with the block's fill), the terminal
	// renders 108+1+4 = 113 before padding.
	shyShell := strings.Repeat("a", 108) + "\u00adTAIL"
	msg := Message{Role: "tool", Title: "shell", Body: "cat main.go", Detail: shyShell, expanded: true}
	for _, row := range m.renderBashTool(msg, 116) {
		if w := termWidth(row); w > 116 {
			t.Errorf("shell block row is %d cells wide on a terminal, want <= 116: %q", w, stripANSI(row))
		}
	}
	// The same soft hyphen inside assistant markdown (wrapSpans
	// path): 100 chars + soft hyphen + space + 12 chars packs
	// into one row at width 113 by lipgloss count (100+0+1+12
	// = 113) but renders 114 cells on a terminal.
	for _, line := range renderMarkdown(strings.Repeat("a", 100)+"\u00ad "+strings.Repeat("b", 12), 113) {
		if w := termWidth(line); w > 113 {
			t.Errorf("markdown row is %d cells wide on a terminal, want <= 113: %q", w, stripANSI(line))
		}
	}
	// And in a thinking/user row (wrapText path): 100 chars, a
	// soft hyphen, 10 more. Lipgloss counts 100+0+10 = 110
	// (fits in 113), the terminal renders 100+1+10 = 111
	// before the Width() padding.
	for _, line := range wrapText(strings.Repeat("a", 100)+"\u00ad"+strings.Repeat("b", 10), 113) {
		if w := termWidth(line); w > 113 {
			t.Errorf("wrapText row is %d cells wide on a terminal, want <= 113: %q", w, stripANSI(line))
		}
	}
	// And in truncateWidth (titles, busy tails, paths): 112
	// chars, a soft hyphen, "TAIL" at width 116. Lipgloss
	// counts 112+0+4 = 116 (fits, returned unchanged), the
	// terminal renders 112+1+4 = 117.
	if got := truncateWidth(strings.Repeat("a", 112)+"\u00adTAIL", 116); termWidth(got) > 116 {
		t.Errorf("truncateWidth row is %d cells wide on a terminal, want <= 116: %q", termWidth(got), stripANSI(got))
	}
}

func termWidth(s string) int {
	w := 0
	for _, r := range stripANSI(s) {
		if r == '\t' {
			w += 8 - (w % 8)
		} else {
			w++
		}
	}
	return w
}

// TestFrameLinesNeverWrapOnTabs: a literal tab in transcript
// content (shell output of `cat` on a tab-indented Go file, a
// code block the model pasted) must not make a rendered row
// wider than the terminal: the app wraps counting the tab as
// one cell, but the terminal renders it as up to 8, so the row
// wraps onto a second physical line and every spinner repaint
// scrolls another stale copy of the strip and footer into view
// (screenshot 374). Rows are measured at the viewport width
// (116 at 120x32): anything wider wraps.
func TestFrameLinesNeverWrapOnTabs(t *testing.T) {
	m := sessionModel(t)
	// A tabbed shell-output line: 108 chars, a tab, "TAIL".
	// The app counts 108+1+4 = 113 cells (fits in 116), the
	// terminal renders 108 + tab-to-112 + 4 = 116 before padding.
	tabbed := strings.Repeat("a", 108) + "\tTAIL"
	msg := Message{Role: "tool", Title: "shell", Body: "cat main.go", Detail: tabbed, expanded: true}
	for _, row := range m.renderBashTool(msg, 116) {
		if w := termWidth(row); w > 116 {
			t.Errorf("shell block row is %d cells wide on a terminal, want <= 116: %q", w, stripANSI(row))
		}
	}
	// The same tab inside assistant markdown: a code block line
	// with a leading tab and 110 chars. The app counts 1+110 =
	// 111 cells (fits in 113), the terminal renders 8+110 = 118.
	for _, line := range renderMarkdown("```go\n\t"+strings.Repeat("a", 110)+"\n```", 113) {
		if w := termWidth(line); w > 113 {
			t.Errorf("markdown row is %d cells wide on a terminal, want <= 113: %q", w, stripANSI(line))
		}
	}
	// And in a thinking/user row (wrapText path): 100 chars, a
	// tab, 10 more. Lipgloss counts 100+0+10 = 110 (fits in
	// 113), the terminal renders 100 + tab-to-104 + 10 = 114.
	for _, line := range wrapText(strings.Repeat("a", 100)+"\t"+strings.Repeat("b", 10), 113) {
		if w := termWidth(line); w > 113 {
			t.Errorf("wrapText row is %d cells wide on a terminal, want <= 113: %q", w, stripANSI(line))
		}
	}
	// And in truncateWidth (titles, busy tails, paths): 112
	// chars, a tab, "TAIL" at width 116. Lipgloss counts
	// 112+0+4 = 116 (fits, returned unchanged), the terminal
	// renders 112 + tab-to-120 + 4 = 124.
	if got := truncateWidth(strings.Repeat("a", 112)+"\tTAIL", 116); termWidth(got) > 116 {
		t.Errorf("truncateWidth row is %d cells wide on a terminal, want <= 116: %q", termWidth(got), stripANSI(got))
	}
}
