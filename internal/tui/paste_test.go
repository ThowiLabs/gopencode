package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// flushBurst delivers a pending burst's flush timer, so the
// buffered runes land in the composer synchronously in a test.
// In the real program the timer fires burstWindow after the
// last rune; tests ignore returned cmds, so they flush by hand.
func flushBurst(t *testing.T, m Model) Model {
	t.Helper()
	if m.burstBuf == "" {
		return m
	}
	// The quiet window has elapsed: the timer only flushes
	// once no key has arrived within burstWindow (a firing
	// with a fresh lastKeyAt re-arms instead).
	m.lastKeyAt = time.Now().Add(-time.Second)
	updated, _ := m.Update(burstFlushMsg{gen: m.burstGen})
	return updated.(Model)
}

// pasteBurst types text the way the Windows console delivers a
// paste: one KeyMsg per character, and every newline as its own
// Enter, all back to back with no pause in between (bubbletea's
// coninput reader has no bracketed-paste concept, so that is what
// a paste looks like on the user's PC). The burst is flushed at
// the end, the way the timer fires in the real program once the
// flood stops.
func pasteBurst(t *testing.T, m Model, text string) Model {
	t.Helper()
	for _, r := range text {
		var updated tea.Model
		if r == '\n' {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		} else if r == ' ' {
			// The real key parser sends a space as KeySpace,
			// not KeyRunes (bubbletea key.go) — feed it that
			// way, or the burst path never sees the real form.
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
		} else {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		m = updated.(Model)
	}
	return flushBurst(t, m)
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

// burstNoFlush is pasteBurst without the flush at the end: the
// runes are still buffered, the way they are while a flood is
// arriving in the real program.
func burstNoFlush(t *testing.T, m Model, text string) Model {
	t.Helper()
	for _, r := range text {
		var updated tea.Model
		if r == '\n' {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		} else if r == ' ' {
			// The real key parser sends a space as KeySpace,
			// not KeyRunes (bubbletea key.go).
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
		} else {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		m = updated.(Model)
	}
	return m
}

func burstText500() string {
	var b strings.Builder
	for i := 0; i < 10; i++ {
		b.WriteString("abcdefghij abcdefghij abcdefghij abcdefghij abcdefghij\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// TestBurstLandsAsOneInsertion is the fix for the paste that
// looked typed character by character: while the flood arrives,
// every render shows the pre-paste frame — no partial states —
// and one flush then lands the whole block at once. (The
// textarea value itself grows line by line internally: each
// pasted newline flushes so the deferred Enter can run its
// "/" check. The user never sees it: the frame is held.)
func TestBurstLandsAsOneInsertion(t *testing.T) {
	m := tempConfigModel(t)
	text := burstText500()
	before := m.View()
	for _, r := range text {
		var updated tea.Model
		if r == '\n' {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		} else {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		m = updated.(Model)
		if got := m.View(); got != before {
			t.Fatalf("view mid-burst changed: got a partial frame, want the pre-paste frame")
		}
	}
	m = flushBurst(t, m)
	if got := m.textarea.Value(); got != text {
		t.Errorf("textarea after one flush = %d chars, want the full %d-char paste", len(got), len(text))
	}
	if got := stripANSI(m.View()); !strings.Contains(got, "abcdefghij") {
		t.Errorf("view after flush is missing the pasted text")
	}
}

// TestBurstHeldFrameWithExistingText checks the held frame also
// holds when the composer already has text: the burst does not
// show until it flushes.
func TestBurstHeldFrameWithExistingText(t *testing.T) {
	m := tempConfigModel(t)
	m = typeText(t, m, "hi")
	before := m.View()
	m = burstNoFlush(t, m, " there")
	if got := m.View(); got != before {
		t.Fatalf("view mid-burst changed, want the pre-burst frame")
	}
	m = flushBurst(t, m)
	if got := m.textarea.Value(); got != "hi there" {
		t.Errorf("textarea after flush = %q, want %q", got, "hi there")
	}
	if got := stripANSI(m.View()); !strings.Contains(got, "hi there") {
		t.Errorf("view after flush is missing %q", "hi there")
	}
}

// TestTypingStillLandsKeyByKey checks ordinary typing is not
// broken by the burst buffer: each keystroke lands on its own
// flush, in order, none lost.
func TestTypingStillLandsKeyByKey(t *testing.T) {
	m := tempConfigModel(t)
	for i, want := range []string{"h", "hi", "hi!"} {
		m = typeText(t, m, string(want[len(want)-1]))
		if got := m.textarea.Value(); got != want {
			t.Fatalf("after key %d textarea = %q, want %q", i, got, want)
		}
	}
}

// TestBackspaceAfterBurstDeletesLastBufferedChar checks a
// non-rune key ends the burst first: Backspace deletes the last
// buffered char, it does not drop the burst.
func TestBackspaceAfterBurstDeletesLastBufferedChar(t *testing.T) {
	m := tempConfigModel(t)
	m = burstNoFlush(t, m, "hello")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m = updated.(Model)
	if got := m.textarea.Value(); got != "hell" {
		t.Errorf("textarea after Backspace = %q, want %q", got, "hell")
	}
}

// TestStaleBurstFlushDropped checks a flush timer superseded by
// a newer rune is dropped instead of flushing twice.
func TestStaleBurstFlushDropped(t *testing.T) {
	m := tempConfigModel(t)
	m = burstNoFlush(t, m, "abc")
	updated, _ := m.Update(burstFlushMsg{gen: m.burstGen + 99})
	m = updated.(Model)
	if got := m.textarea.Value(); got != "" {
		t.Errorf("textarea after stale flush = %q, want empty", got)
	}
	m = flushBurst(t, m)
	if got := m.textarea.Value(); got != "abc" {
		t.Errorf("textarea after real flush = %q, want %q", got, "abc")
	}
}

// TestBurstFlushRearmsWhileKeysArrive checks a flush timer that
// fires while the flood is still arriving does not flush a
// partial burst: it re-arms and waits for a quiet window.
func TestBurstFlushRearmsWhileKeysArrive(t *testing.T) {
	m := tempConfigModel(t)
	m = burstNoFlush(t, m, "abc")
	// The timer fires at once, keys still fresh: nothing lands.
	updated, _ := m.Update(burstFlushMsg{gen: m.burstGen})
	m = updated.(Model)
	if got := m.textarea.Value(); got != "" {
		t.Fatalf("textarea after hot flush = %q, want empty (timer must re-arm)", got)
	}
	if m.burstBuf == "" {
		t.Fatalf("burst buffer empty after hot flush, want the runes still buffered")
	}
	// The quiet window elapses: the next firing flushes.
	m = flushBurst(t, m)
	if got := m.textarea.Value(); got != "abc" {
		t.Errorf("textarea after quiet flush = %q, want %q", got, "abc")
	}
}

// TestBurstThenImmediateEnterIsTrailingNewline checks an Enter
// right on the heels of a burst is still a trailing paste
// newline (49ecacd behavior), and the Enter after a pause then
// submits the whole paste as one message.
func TestBurstThenImmediateEnterIsTrailingNewline(t *testing.T) {
	m := tempConfigModel(t)
	m.setModuleDisabled("commandcode", true)
	m = burstNoFlush(t, m, "line one\nline two")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	m = flushEnterTimer(t, m)
	if got := m.textarea.Value(); got != "line one\nline two\n" {
		t.Fatalf("textarea after immediate Enter = %q, want the paste plus a literal newline", got)
	}
	if len(m.cur().messages) != 0 {
		t.Fatalf("messages after immediate Enter = %d, want 0 (nothing sent yet)", len(m.cur().messages))
	}
	m = pressEnterAfterPause(t, m)
	var users []string
	for _, msg := range m.cur().messages {
		if msg.Role == "user" {
			users = append(users, msg.Body)
		}
	}
	if len(users) != 1 || users[0] != "line one\nline two" {
		t.Errorf("user messages = %q, want one message with the pasted text", users)
	}
}

// TestBurstSlashCommandSubmitsImmediately checks a "/" command
// typed as a burst still runs at once on Enter: the burst
// flushes first, then the "/" prefix submits.
func TestBurstSlashCommandSubmitsImmediately(t *testing.T) {
	m := tempConfigModel(t)
	m = burstNoFlush(t, m, "/demo")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if len(m.cur().messages) == 0 {
		t.Errorf("messages after /demo burst + Enter = 0, want the demo transcript (command ran)")
	}
	if got := m.textarea.Value(); got != "" {
		t.Errorf("textarea after /demo = %q, want empty (command consumed it)", got)
	}
}

// TestBurstSlashPasteSubmitsFirstLine checks the documented
// exception survives: a multi-line paste starting with "/"
// submits its first line as a command, and the rest stays in
// the composer.
func TestBurstSlashPasteSubmitsFirstLine(t *testing.T) {
	m := tempConfigModel(t)
	m = burstNoFlush(t, m, "/demo\nsecond line")
	m = flushBurst(t, m)
	if len(m.cur().messages) == 0 {
		t.Errorf("messages after /demo paste = 0, want the demo transcript (first line ran)")
	}
	if got := m.textarea.Value(); got != "second line" {
		t.Errorf("textarea after /demo paste = %q, want %q", got, "second line")
	}
}

// While a burst is in flight the frame is held, so no other
// message — a stale deferred-Enter timer, a spinner tick, the
// cursor blink restarting after a flush — may re-render the
// partial text. The hold only lifts when the burst flushes.
func TestBurstStaleEnterTimerKeepsFrame(t *testing.T) {
	m := tempConfigModel(t)
	before := m.View()
	m = burstNoFlush(t, m, "hello")
	updated, _ := m.Update(enterTimerMsg{gen: 999})
	m = updated.(Model)
	if got := m.View(); got != before {
		t.Errorf("View changed on a stale enterTimerMsg mid-burst: the frame was not held")
	}
	m = flushBurst(t, m)
	if got := m.textarea.Value(); got != "hello" {
		t.Errorf("textarea after flush = %q, want %q", got, "hello")
	}
}

func TestBurstTickKeepsFrame(t *testing.T) {
	m := tempConfigModel(t)
	before := m.View()
	m = burstNoFlush(t, m, "hello")
	updated, _ := m.Update(spinnerTickMsg{})
	m = updated.(Model)
	if got := m.View(); got != before {
		t.Errorf("View changed on a spinner tick mid-burst: the frame was not held")
	}
	m = flushBurst(t, m)
	if got := m.textarea.Value(); got != "hello" {
		t.Errorf("textarea after flush = %q, want %q", got, "hello")
	}
}

// A space is the one printable key the real parser does NOT send
// as KeyRunes: bubbletea maps a lone ' ' to KeySpace. A pasted
// sentence is mostly spaces, so if KeySpace is not a burst rune
// every space flushes the burst and re-renders the partial text
// (one line at a time). This test feeds the space in its real
// KeySpace form and requires the frame to stay held until the
// whole burst lands.
func TestBurstSpaceStaysBuffered(t *testing.T) {
	m := tempConfigModel(t)
	before := m.View()
	m = burstNoFlush(t, m, "alpha beta gamma delta")
	if got := m.View(); got != before {
		t.Errorf("View changed mid-burst at a space: the frame was not held")
	}
	m = flushBurst(t, m)
	if got := m.textarea.Value(); got != "alpha beta gamma delta" {
		t.Errorf("textarea after flush = %q, want %q", got, "alpha beta gamma delta")
	}
	if got := m.View(); !strings.Contains(got, "alpha beta gamma delta") {
		t.Errorf("View after flush does not contain the pasted text")
	}
}
