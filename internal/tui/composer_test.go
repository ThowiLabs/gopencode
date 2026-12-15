package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// typeText types text the way a real session does: in chunks with
// a render between them. That matters: the textarea scrolls its
// viewport as the cursor descends, and a single keystroke with no
// render in between never goes stale — the bug only shows when
// the screen repaints while typing.
func typeTextChunks(t *testing.T, m Model, text string) Model {
	t.Helper()
	runes := []rune(text)
	for i := 0; i < len(runes); i += 20 {
		end := i + 20
		if end > len(runes) {
			end = len(runes)
		}
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: runes[i:end]})
		m = updated.(Model)
		// The burst flushes between chunks, the way the timer
		// fires in the real program while the screen repaints.
		m = flushBurst(t, m)
		_ = m.View()
	}
	return m
}

// deleteChars deletes n chars with backspace, rendering between
// chunks, like a real session.
func deleteChars(t *testing.T, m Model, n int) Model {
	t.Helper()
	for n > 0 {
		chunk := 20
		if chunk > n {
			chunk = n
		}
		for i := 0; i < chunk; i++ {
			updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
			m = updated.(Model)
		}
		n -= chunk
		_ = m.View()
	}
	return m
}

// TestWrapRows checks the composer wrap against bubbles/textarea's
// own rendering (verified with a scratch program against
// bubbles v1.0.0): words fill the row, the space after a word
// counts against it, a long word hard-wraps, and a row that ends
// exactly full leaves an extra empty row for the cursor.
func TestWrapRows(t *testing.T) {
	cases := []struct {
		line  string
		width int
		want  []string
	}{
		{"hello world foo bar", 10, []string{"hello", "world foo", "bar"}},
		{"aa bb cc", 4, []string{"aa", "bb", "cc"}},
		{"one two three four five six seven", 10, []string{"one two", "three", "four five", "six seven"}},
		{"aaaaaaaaaa", 10, []string{"aaaaaaaaaa", ""}},
		{"aaaaaaaaaaaaaaaaaaaa", 10, []string{"aaaaaaaaaa", "aaaaaaaaaa", ""}},
		{"hello worl", 10, []string{"hello", "worl"}},
		{"a veryveryverylongword here", 10, []string{"a", "veryveryve", "rylongword", "here"}},
		{"hello world ", 10, []string{"hello", "world"}},
		{"hello ", 10, []string{"hello"}},
		{"aa bb", 10, []string{"aa bb"}},
		{"aa bb", 5, []string{"aa", "bb"}},
		{"xxxxx yyyyyyyyyy", 10, []string{"xxxxx", "yyyyyyyyyy", ""}},
		{"", 10, []string{""}},
	}
	for _, tc := range cases {
		rows := wrapRows(tc.line, tc.width)
		var got []string
		runes := []rune(tc.line)
		for _, r := range rows {
			got = append(got, strings.TrimSpace(string(runes[r[0]:r[1]])))
		}
		if len(got) != len(tc.want) {
			t.Errorf("wrapRows(%q, %d) = %d rows %q, want %d %q", tc.line, tc.width, len(got), got, len(tc.want), tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("wrapRows(%q, %d) row %d = %q, want %q", tc.line, tc.width, i, got[i], tc.want[i])
			}
		}
	}
}

// TestComposerExpandsWithLongText is the reported bug: a long
// typed text was clipped at the right edge of the single-line
// composer. The box must wrap the text and grow with it, so the
// whole text stays visible.
func TestComposerExpandsWithLongText(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	// Home composer: 75 cells wide, textarea 70.
	text := "por favor revisa el archivo de configuracion y dime si soporta extender el texto cuando escribo un mensaje muy largo en el compositor"
	m = typeTextChunks(t, m, text)
	want := wrappedLineCount(text, m.textarea.Width())
	if m.composerInputRows() != want {
		t.Fatalf("composer input rows = %d, want %d (wrapped rows)", m.composerInputRows(), want)
	}
	if want < 2 {
		t.Fatalf("test text wraps to %d rows, want at least 2", want)
	}
	if len(m.promptRows(m.promptWidth(), true)) != 5+want {
		t.Errorf("promptRows = %d rows, want %d", len(m.promptRows(m.promptWidth(), true)), 5+want)
	}
	// The whole text must be visible in the rendered view.
	view := stripANSI(m.View())
	for _, word := range []string{"configuracion", "extender", "compositor"} {
		if !strings.Contains(view, word) {
			t.Errorf("view is missing %q (text clipped)", word)
		}
	}
	if lines := strings.Split(view, "\n"); len(lines) != 32 {
		t.Errorf("home view has %d lines, want 32 (frame must fit the terminal)", len(lines))
	}
}

// TestComposerExpandsWithNewlines checks explicit newlines grow
// the box one row each, and submitting shrinks it back to one.
func TestComposerExpandsWithNewlines(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	text := "first line\nsecond line\nthird line"
	m.textarea.SetValue(text)
	m.syncComposerHeight()
	if m.composerInputRows() != 3 {
		t.Fatalf("composer input rows = %d, want 3", m.composerInputRows())
	}
	updated, _ := m.submit()
	m = updated.(Model)
	if m.composerInputRows() != 1 {
		t.Errorf("after submit composer input rows = %d, want 1", m.composerInputRows())
	}
	if m.textarea.Value() != "" {
		t.Errorf("after submit textarea value = %q, want empty", m.textarea.Value())
	}
}

// TestComposerMaxHeight checks the box stops growing at
// composerMaxHeight and scrolls internally past it.
func TestComposerMaxHeight(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	text := strings.Repeat("word ", 200)
	m = typeTextChunks(t, m, text)
	if m.composerInputRows() != composerMaxHeight {
		t.Fatalf("composer input rows = %d, want max %d", m.composerInputRows(), composerMaxHeight)
	}
	view := stripANSI(m.View())
	if lines := strings.Split(view, "\n"); len(lines) != 32 {
		t.Errorf("home view has %d lines, want 32 (frame must fit the terminal)", len(lines))
	}
	// The tail of the text (where the cursor is) stays visible.
	if !strings.Contains(view, "word") {
		t.Error("view lost the input text at max height")
	}
}

// TestComposerShrinkShowsFirstRows is the stale-scroll half of
// the bug: typing past the max height, then deleting most of the
// text, left only the last rows visible (bubbles keeps the scroll
// offset after rows disappear above the cursor). After the
// shrink the first rows must be visible again.
func TestComposerShrinkShowsFirstRows(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	text := strings.Repeat("palabra larga para el compositor ", 40)
	m = typeTextChunks(t, m, text)
	if m.composerInputRows() != composerMaxHeight {
		t.Fatalf("composer input rows = %d, want max %d", m.composerInputRows(), composerMaxHeight)
	}
	// Delete back to a short text, rendering between chunks.
	m = deleteChars(t, m, len([]rune(text))-len([]rune("palabra larga")))
	if got := m.textarea.Value(); got != "palabra larga" {
		t.Fatalf("after delete value = %q, want %q", got, "palabra larga")
	}
	if m.composerInputRows() != 1 {
		t.Fatalf("composer input rows = %d, want 1", m.composerInputRows())
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "palabra larga") {
		t.Error("view lost the remaining text after shrinking")
	}
}

// TestComposerClickWrappedRow checks a click on a wrapped input
// row places the cursor on that row, not the first.
func TestComposerClickWrappedRow(t *testing.T) {
	isolateConfigDir(t)
	m := sessionModel(t)
	// Narrow terminal so the text wraps: textarea 51 cells wide.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	m = updated.(Model)
	text := "one two three four five six seven eight nine ten eleven twelve"
	m.textarea.SetValue(text)
	m.syncComposerHeight()
	if m.composerInputRows() < 2 {
		t.Fatalf("composer input rows = %d, want at least 2", m.composerInputRows())
	}
	rows := wrapRows(text, m.textarea.Width())
	// Click on the second visual row, a few cells in.
	m = click(t, m, m.promptX()+3+2, m.composerTopY()+2)
	off := m.cursorOffset()
	start := rows[1][0]
	if off < start || off > rows[1][1] {
		t.Errorf("click on wrapped row 1: cursor offset = %d, want within [%d, %d]", off, start, rows[1][1])
	}
}
