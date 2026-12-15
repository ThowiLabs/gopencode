package tui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// pasteBurst types text the way the Windows console delivers a
// paste: one KeyMsg per character, and every newline as its own
// Enter, all back to back with no pause in between (bubbletea's
// coninput reader has no bracketed-paste concept, so that is what
// a paste looks like on the user's PC).
func pasteBurst(t *testing.T, m Model, text string) Model {
	t.Helper()
	for _, r := range text {
		var updated tea.Model
		if r == '\n' {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		} else {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		m = updated.(Model)
	}
	return m
}

// pressEnterAfterPause sends an Enter the way a user does: after a
// pause since the previous key, so it is a submit and not a paste
// newline. Tests that type text and then submit must use this;
// back-to-back keys count as a paste burst. The Enter is deferred
// (see pasteEnterDelay), so the pending timer is flushed right
// away to complete the submit.
func pressEnterAfterPause(t *testing.T, m Model) Model {
	t.Helper()
	m.lastKeyAt = time.Now().Add(-time.Second)
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	return flushEnterTimer(t, m)
}

// flushEnterTimer delivers a deferred composer's Enter timer, if
// one is pending, so the submit (or trailing paste newline)
// completes synchronously in a test.
func flushEnterTimer(t *testing.T, m Model) Model {
	t.Helper()
	if !m.pendingEnter {
		return m
	}
	updated, _ := m.Update(enterTimerMsg{gen: m.pendingEnterGen})
	return updated.(Model)
}

const pasteText = "line one\nline two\nline three\nline four\nline five"

func TestBracketedPasteInsertsLiterally(t *testing.T) {
	m := tempConfigModel(t)
	updated, _ := m.Update(tea.KeyMsg{
		Type:  tea.KeyRunes,
		Paste: true,
		Runes: []rune(pasteText),
	})
	m = updated.(Model)
	if got := m.textarea.Value(); got != pasteText {
		t.Errorf("textarea after bracketed paste = %q, want %q", got, pasteText)
	}
	if len(m.cur().messages) != 0 {
		t.Errorf("messages after bracketed paste = %d, want 0 (nothing sent)", len(m.cur().messages))
	}
}

func TestRawPasteBurstInsertsNewlines(t *testing.T) {
	m := tempConfigModel(t)
	m = pasteBurst(t, m, pasteText)
	if got := m.textarea.Value(); got != pasteText {
		t.Errorf("textarea after raw paste burst = %q, want %q", got, pasteText)
	}
	if len(m.cur().messages) != 0 {
		t.Errorf("messages after raw paste burst = %d, want 0 (nothing sent)", len(m.cur().messages))
	}
}

func TestRawPasteBurstTrailingNewline(t *testing.T) {
	m := tempConfigModel(t)
	m = pasteBurst(t, m, "line one\nline two\n")
	// The trailing Enter is deferred; flushing its timer lands
	// it as a literal newline (it arrived on the heels of
	// pasted text), it does not submit.
	m = flushEnterTimer(t, m)
	if got := m.textarea.Value(); got != "line one\nline two\n" {
		t.Errorf("textarea after trailing-newline burst = %q, want %q", got, "line one\nline two\n")
	}
	if len(m.cur().messages) != 0 {
		t.Errorf("messages after trailing-newline burst = %d, want 0 (nothing sent)", len(m.cur().messages))
	}
}

func TestRawPasteBurstBlankLines(t *testing.T) {
	m := tempConfigModel(t)
	m = pasteBurst(t, m, "line one\n\nline three")
	if got := m.textarea.Value(); got != "line one\n\nline three" {
		t.Errorf("textarea after blank-line burst = %q, want %q", got, "line one\n\nline three")
	}
	if len(m.cur().messages) != 0 {
		t.Errorf("messages after blank-line burst = %d, want 0 (nothing sent)", len(m.cur().messages))
	}
}

func TestPasteBurstThenEnterSubmitsOnce(t *testing.T) {
	m := tempConfigModel(t)
	m.setModuleDisabled("commandcode", true)
	m = pasteBurst(t, m, pasteText)
	m = pressEnterAfterPause(t, m)
	if got := m.textarea.Value(); got != "" {
		t.Errorf("textarea after submit = %q, want empty", got)
	}
	var users []string
	for _, msg := range m.cur().messages {
		if msg.Role == "user" {
			users = append(users, msg.Body)
		}
	}
	if len(users) != 1 || users[0] != pasteText {
		t.Errorf("user messages = %q, want one message with the pasted text", users)
	}
}

func TestTypedEnterAfterPauseSubmits(t *testing.T) {
	m := tempConfigModel(t)
	m.setModuleDisabled("commandcode", true)
	m = typeText(t, m, "hello")
	m = pressEnterAfterPause(t, m)
	if got := m.textarea.Value(); got != "" {
		t.Errorf("textarea after submit = %q, want empty", got)
	}
	found := false
	for _, msg := range m.cur().messages {
		if msg.Role == "user" && msg.Body == "hello" {
			found = true
		}
	}
	if !found {
		t.Errorf("messages = %+v, want a user message %q", m.cur().messages, "hello")
	}
}

func TestSingleLinePasteIsUnchanged(t *testing.T) {
	m := tempConfigModel(t)
	updated, _ := m.Update(tea.KeyMsg{
		Type:  tea.KeyRunes,
		Paste: true,
		Runes: []rune("hello world"),
	})
	m = updated.(Model)
	if got := m.textarea.Value(); got != "hello world" {
		t.Errorf("textarea after single-line paste = %q, want %q", got, "hello world")
	}
	if len(m.cur().messages) != 0 {
		t.Errorf("messages after single-line paste = %d, want 0", len(m.cur().messages))
	}
}
