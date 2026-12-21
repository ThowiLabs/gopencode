package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// Busy phases (piece 8, ocd crates/oc-tui/src/app/busy.rs Phase):
// what the session is doing while it runs. The status strip shows
// the spinner, the phase phrase, the elapsed time, the output token
// count and the interrupt hint:
//
//	⠹ Waiting for Claude Sonnet 4.5… (12s · esc to interrupt)
//	⠼ Running shell… (1m 05s · ↓ 1.2k tokens · esc to interrupt)
//	  $ npm test
//
// The phase lives on the Session (busyPhase etc. in session.go).
// Permission and Question are not stored there: the strip derives
// them from the open dock panels, as ocd does (they win over every
// other phase). An empty busyPhase is the default Waiting phase.

// Spinner frames (ocd ui/text.rs SPINNER_FRAMES), one frame per
// 80 ms while a session runs.
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// spinnerTickMsg advances the spinner frame; secondTickMsg advances
// the elapsed-time counter. Both re-arm themselves while a session
// runs (Update handles them).
type spinnerTickMsg struct{}
type secondTickMsg struct{}

func spinnerTickCmd() tea.Cmd {
	return tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return spinnerTickMsg{} })
}

func secondTickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return secondTickMsg{} })
}

// spinnerGlyph is the current spinner glyph for the model.
func (m Model) spinnerGlyph() string {
	return spinnerFrames[m.spinnerFrame%len(spinnerFrames)]
}

// liveToolElapsed is the running tool row's elapsed time,
// "(7s)", from the session's busy-seconds counter — the same
// counter the status strip shows, so the row and the strip
// agree while a tool runs.
func (m Model) liveToolElapsed() string {
	return " (" + formatElapsed(int64(m.cur().busySecs)*1000) + ")"
}

// liveToolLine decorates a one-line tool row that is still
// executing: the spinner glyph in front, the elapsed time
// behind — the row itself becomes visible activity, not just
// the strip below it. The glyph and the elapsed are plain
// text inside the line (before wrapping), so the wrapped row
// still measures exactly what the terminal shows.
func (m Model) liveToolLine(line string) string {
	return m.spinnerGlyph() + " " + line + m.liveToolElapsed()
}

// liveActivityRow reports whether the shown session has a row
// that animates on the spinner tick: a tool row still running
// (its call closed and executing, or its arguments still
// streaming in) or a live thinking block. Only then does the
// tick refresh the viewport; otherwise the 80 ms tick
// repaints just the strip, tab and footer as before.
func (m Model) liveActivityRow() bool {
	s := m.cur()
	for i := range s.messages {
		msg := &s.messages[i]
		if msg.Role == "tool" && (msg.executing || msg.pending) {
			return true
		}
		if msg.Role == "thinking" && !msg.thinkDone() {
			return true
		}
	}
	return false
}

// anyRunning reports whether any session is running (a tab spinner
// or a status strip is showing somewhere), or a direct
// call is executing (its remote-activity state arms
// the same spinner/second ticks, only while the call lives; the
// session itself never fakes turn-running).
func (m Model) anyRunning() bool {
	for i := range m.sessions {
		if m.sessions[i].running {
			return true
		}
	}
	return m.moduleHost != nil && m.moduleHost.activeDirect != nil
}

// formatElapsed renders milliseconds as ocd busy.rs format_elapsed
// does: "12s", "1m 05s", "2h 03m".
func formatElapsed(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	s := ms / 1000
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	if s < 3600 {
		return fmt.Sprintf("%dm %02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %02dm", s/3600, (s%3600)/60)
}

// formatTokens renders a token count as ocd busy.rs format_tokens
// does: "950", "1.2k", "12k", "3.4M".
func formatTokens(n float64) string {
	if n < 0 {
		n = 0
	}
	// Round first: ocd rounds, then formats.
	rounded := float64(int64(n + 0.5))
	short := func(v float64, unit string) string {
		var s string
		if v >= 100 {
			s = fmt.Sprintf("%.0f", v)
		} else {
			s = fmt.Sprintf("%.1f", v)
		}
		s = strings.TrimSuffix(s, ".0")
		return s + unit
	}
	if rounded < 1000 {
		return fmt.Sprintf("%d", int64(rounded))
	}
	if rounded < 1000000 {
		return short(rounded/1000, "k")
	}
	return short(rounded/1000000, "M")
}

// busyPhrase is the status phrase for the session's phase (ocd
// Phase::phrase), ending with an ellipsis. nowMs is epoch
// milliseconds, used by the retry countdown.
func (s Session) busyPhrase(nowMs int64) string {
	switch s.busyPhase {
	case "sending":
		return "Sending…"
	case "setup":
		return "Setting up…"
	case "mcp":
		return "Connecting to MCP servers…"
	case "thinking":
		if s.busyTitle != "" {
			return fmt.Sprintf("Thinking: %s…", s.busyTitle)
		}
		return "Thinking…"
	case "writing":
		if s.busyTitle != "" {
			return fmt.Sprintf("Writing %s…", s.busyTitle)
		}
		return "Writing…"
	case "preparing":
		if s.busyTitle != "" {
			return fmt.Sprintf("Preparing %s…", s.busyTitle)
		}
		return "Preparing…"
	case "running":
		label := s.busyTitle
		if label == "" {
			label = "Running"
		}
		if s.busyMore > 0 {
			return fmt.Sprintf("%s… (+%d more)", label, s.busyMore)
		}
		return label + "…"
	case "shell":
		if s.busyMore > 0 {
			return fmt.Sprintf("Running shell… (+%d more)", s.busyMore)
		}
		return "Running shell…"
	case "retrying":
		// Whole seconds left, rounded up: a retry due in 5 s
		// reads "5s" right after it is scheduled, then counts
		// down to 0 (ocd's countdown). A llama.cpp patient
		// wait names the server: the wait can run for hours,
		// and the elapsed time in the details says how long
		// it has run so far.
		secs := (s.busyRetryAt - nowMs + 999) / 1000
		if secs < 0 {
			secs = 0
		}
		if s.busyPatient {
			if s.busyHealth == "loading" {
				return fmt.Sprintf("Loading model on llama.cpp (attempt %d)…", s.busyRetryAttempt)
			}
			if secs > 0 {
				return fmt.Sprintf("Waiting for llama.cpp — retrying in %ds (attempt %d)…", secs, s.busyRetryAttempt)
			}
			return fmt.Sprintf("Waiting for llama.cpp (attempt %d)…", s.busyRetryAttempt)
		}
		if secs > 0 {
			return fmt.Sprintf("Retrying in %ds (attempt %d)…", secs, s.busyRetryAttempt)
		}
		return fmt.Sprintf("Retrying (attempt %d)…", s.busyRetryAttempt)
	case "compacting":
		return "Compacting…"
	default: // "" and "waiting": the model name, as today.
		return ""
	}
}

// busyWarning reports whether the phase uses the warning colour
// (ocd Phase::warning): retrying, permission and question. The last
// two are derived from the open panels, not the stored phase.
func (s Session) busyWarning() bool {
	return s.busyPhase == "retrying"
}

// busyDetail is the row under the status line (ocd Phase::detail):
// the shell command's first line, or "".
func (s Session) busyDetail() string {
	if s.busyPhase == "shell" {
		return firstLine(s.busyCmd)
	}
	return ""
}

// busyLine builds the status line's content (without its 2-cell
// left inset): spinner, phrase and the "(elapsed · ↓ tokens · esc
// to interrupt)" details, fitted to width cells the way ocd
// busy.rs line() does — details are dropped (tokens, then the
// interrupt hint) before the phrase is truncated, and the elapsed
// time stays. interruptKey is "" when the hint is hidden (a
// permission/question panel is open).
func (m Model) busyLine(width int, interruptKey string) string {
	s := m.cur()
	phrase := s.busyPhrase(time.Now().UnixMilli())
	if phrase == "" {
		if s.busyPatient && s.busyHealth == "loading" {
			phrase = "Loading model on llama.cpp…"
		} else if s.busyPatient {
			// The first token of a giant context can take
			// very long: name the server being waited on
			// (the elapsed time rides in the details).
			phrase = "Waiting for llama.cpp…"
		} else {
			phrase = "Waiting for " + strings.Title(m.modelName()) + "…"
		}
	}
	warning := s.busyWarning()
	elapsed := formatElapsed(int64(s.busySecs) * 1000)
	var tokens string
	if s.busyTokens > 0 {
		mark := ""
		if s.busyTokensEst {
			mark = "~"
		}
		tokens = "↓ " + mark + formatTokens(s.busyTokens) + " tokens"
	}
	phraseSeg := func(p string) string {
		if warning {
			return warningText(p)
		}
		return baseText(p)
	}
	head := accentText(m.spinnerGlyph()) + " " + phraseSeg(phrase)
	details := func(withTokens, withHint bool) string {
		var parts []string
		parts = append(parts, mutedText(elapsed))
		if withTokens && tokens != "" {
			parts = append(parts, mutedText(tokens))
		}
		if withHint && interruptKey != "" {
			if s.interruptArmed {
				parts = append(parts, warningText(interruptKey+" again to interrupt"))
			} else {
				parts = append(parts, baseText(interruptKey)+mutedText(" to interrupt"))
			}
		}
		if len(parts) == 0 {
			return ""
		}
		return mutedText(" (") + strings.Join(parts, mutedText(" · ")) + mutedText(")")
	}
	for _, combo := range [][2]bool{{true, true}, {false, true}, {true, false}, {false, false}} {
		line := head + details(combo[0], combo[1])
		if lipgloss.Width(line) <= width {
			return line
		}
	}
	// Truncate the phrase, keeping the elapsed time when there is
	// room for a few phrase cells (ocd's fallback).
	tail := details(false, false)
	tailW := lipgloss.Width(tail)
	room := width - 2 - tailW // spinner + space
	var p, t string
	if room >= 8 {
		p, t = truncateWidth(phrase, room), tail
	} else {
		p, t = truncateWidth(phrase, maxInt(0, width-2)), ""
	}
	return accentText(m.spinnerGlyph()) + " " + phraseSeg(p) + t
}

// setDemoBusy puts the current session in a busy state for the
// "/demo busy [phase]" demo trigger (piece 8, visual stage only:
// there is no agent engine yet, so the phase is chosen by hand).
// args are the words after "busy": the phase name and, for the
// titled phases, the title / label / command / attempt.
func (m *Model) setDemoBusy(args []string) {
	s := m.cur()
	s.running = true
	s.busySecs = 0
	s.interruptArmed = false
	s.busyPhase = "waiting"
	s.busyTitle = ""
	s.busyMore = 0
	s.busyCmd = ""
	s.busyTokens = 0
	s.busyTokensEst = false
	s.busyRetryAt = 0
	s.busyRetryAttempt = 1
	if len(args) == 0 {
		return
	}
	rest := strings.Join(args[1:], " ")
	switch args[0] {
	case "sending":
		s.busyPhase = "sending"
	case "setup":
		s.busyPhase = "setup"
	case "mcp":
		s.busyPhase = "mcp"
	case "waiting":
		s.busyPhase = "waiting"
	case "thinking":
		s.busyPhase = "thinking"
		s.busyTitle = rest
	case "writing":
		s.busyPhase = "writing"
	case "preparing":
		s.busyPhase = "preparing"
		s.busyTitle = rest
	case "running":
		s.busyPhase = "running"
		s.busyTitle = rest
	case "shell":
		s.busyPhase = "shell"
		s.busyCmd = rest
	case "retrying":
		s.busyPhase = "retrying"
		if len(args) > 1 {
			if n, err := strconv.ParseInt(args[1], 10, 64); err == nil {
				s.busyRetryAttempt = n
			}
		}
		// The retry is due in 5 s, so the countdown reads 5 s.
		s.busyRetryAt = time.Now().UnixMilli() + 5000
	case "compacting":
		s.busyPhase = "compacting"
	}
	m.resize()
}
