package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// transcriptViewport is the transcript's scroll window, a
// replacement for bubbles/viewport tuned to what the session
// view actually does with it. bubbles' SetContent re-splits the
// whole transcript (strings.Split + an ANSI width scan of every
// line) on every refresh, so a long chat paid ~30 ms per streamed
// frame just to store lines it already had — and View() re-padded
// them through lipgloss. This one stores the rendered lines
// directly (no join, no split, no width scan) and only renders
// the visible window.
//
// Behaviour matches bubbles for the calls gopencode makes:
// YOffset clamped to [0, len(lines)-Height]; GotoBottom/Top,
// HalfPageUp/Down (half the height), ScrollUp/Down; the mouse
// wheel scrolls 3 lines (bubbles' MouseWheelDelta, keymap
// disabled, so keys never scroll it — scroll keys are handled
// explicitly in Update). View returns exactly Height rows:
// visible lines padded to Width with plain spaces, overlong
// lines cut to Width the way bubbles' MaxWidth does, short
// content padded with blank rows — the session view then adds
// its 2-cell inset and pads each row to the full width, as
// before. High-performance rendering is off (it was off in
// bubbles too: HighPerformanceRendering was never set).
type transcriptViewport struct {
	Width, Height int
	YOffset       int
	lines         []string
}

func newTranscriptViewport(width, height int) transcriptViewport {
	return transcriptViewport{Width: width, Height: height}
}

func (v *transcriptViewport) maxYOffset() int {
	if n := len(v.lines) - v.Height; n > 0 {
		return n
	}
	return 0
}

// setLines replaces the content with the rendered transcript
// lines. The slice is stored as-is (the render cache owns it;
// callers never mutate it after), so this is O(1).
func (v *transcriptViewport) setLines(lines []string) {
	v.lines = lines
	if v.YOffset > v.maxYOffset() {
		v.YOffset = v.maxYOffset()
	}
}

func clamp(v, low, high int) int {
	if high < low {
		low, high = high, low
	}
	return min(max(v, low), high)
}

func (v *transcriptViewport) setYOffset(n int) {
	v.YOffset = clamp(n, 0, v.maxYOffset())
}

func (v *transcriptViewport) GotoTop() { v.YOffset = 0 }

func (v *transcriptViewport) GotoBottom() { v.YOffset = v.maxYOffset() }

func (v *transcriptViewport) HalfPageUp() { v.setYOffset(v.YOffset - v.Height/2) }

func (v *transcriptViewport) HalfPageDown() { v.setYOffset(v.YOffset + v.Height/2) }

func (v *transcriptViewport) ScrollUp(n int) { v.setYOffset(v.YOffset - n) }

func (v *transcriptViewport) ScrollDown(n int) { v.setYOffset(v.YOffset + n) }

// View renders the visible window as one string, exactly Height
// rows joined by newlines.
func (v transcriptViewport) View() string {
	if v.Height < 1 {
		return ""
	}
	rows := make([]string, 0, v.Height)
	for i := 0; i < v.Height; i++ {
		idx := v.YOffset + i
		line := ""
		if idx < len(v.lines) {
			line = v.lines[idx]
		}
		if w := lipgloss.Width(line); w > v.Width {
			line = lipgloss.NewStyle().MaxWidth(v.Width).Render(line)
		} else if w < v.Width {
			line += strings.Repeat(" ", v.Width-w)
		}
		rows = append(rows, line)
	}
	return strings.Join(rows, "\n")
}

// Update handles mouse-wheel scrolling only (bubbles' keymap
// was emptied at construction, so keys never reach it).
func (v transcriptViewport) Update(msg tea.Msg) (transcriptViewport, tea.Cmd) {
	mm, ok := msg.(tea.MouseMsg)
	if !ok || mm.Action != tea.MouseActionPress {
		return v, nil
	}
	switch mm.Button {
	case tea.MouseButtonWheelUp:
		v.ScrollUp(3)
	case tea.MouseButtonWheelDown:
		v.ScrollDown(3)
	}
	return v, nil
}
