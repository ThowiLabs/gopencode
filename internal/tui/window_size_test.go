package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// TestZeroSizeTerminalDoesNotPanic sends the degenerate sizes a
// PTY without a winsize reports (CI, scripts) to a fresh model
// and to a model with a session: View must render instead of
// panicking on strings.Repeat with a negative count.
func TestZeroSizeTerminalDoesNotPanic(t *testing.T) {
	isolateConfigDir(t)
	for _, size := range []tea.WindowSizeMsg{
		{Width: 0, Height: 0},
		{Width: 1, Height: 1},
		{Width: 0, Height: 10},
		{Width: 10, Height: 0},
	} {
		// Home screen (no messages).
		m := New("/tmp/gopencode-work")
		updated, _ := m.Update(size)
		mm, ok := updated.(Model)
		if !ok {
			t.Fatalf("size %+v: Update did not return a Model", size)
		}
		if mm.width < 20 || mm.height < 5 {
			t.Errorf("size %+v: model size %dx%d, want at least 20x5",
				size, mm.width, mm.height)
		}
		if view := mm.View(); view == "" || !strings.Contains(view, "Build") {
			t.Errorf("size %+v: home view did not render the composer", size)
		}
		// Session view (with a transcript).
		sm := sessionModel(t)
		updated, _ = sm.Update(size)
		smm, ok := updated.(Model)
		if !ok {
			t.Fatalf("size %+v: Update did not return a Model", size)
		}
		if view := smm.View(); view == "" {
			t.Errorf("size %+v: session view is empty", size)
		}
	}
}

// TestPromptRowsZeroWidthDoesNotPanic calls the composer render
// directly with a zero-width model, bypassing the WindowSizeMsg
// clamp: the render path itself must not panic.
func TestPromptRowsZeroWidthDoesNotPanic(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	m.width = 0
	if rows := m.promptRows(0, true); len(rows) == 0 {
		t.Error("promptRows(0, true) returned no rows")
	}
	// The permission/question panel path pads with the same
	// promptX: it must not panic either.
	if rows := m.dockRows(); len(rows) == 0 {
		t.Error("dockRows() at width 0 returned no rows")
	}
}
