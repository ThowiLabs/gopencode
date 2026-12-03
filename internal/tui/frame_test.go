package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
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
	m.sessions[0].inbox = append(m.sessions[0].inbox, "y el css?")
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

// termWidth is the width a line really occupies on a terminal:
// a tab advances to the next multiple of 8, while lipgloss
// counts it as one cell (or zero) — so a row the app measured
// as fitting can still wrap on screen and scroll the frame.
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
