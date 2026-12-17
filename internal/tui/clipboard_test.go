package tui

// Tests for the OSC52 clipboard (clipboard.go): the exact sequence
// bytes, tmux wrapping, and the unsupported-terminal cases.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// withClipboardBuffer points clipboardOut at a buffer for the test
// and restores it afterwards.
func withClipboardBuffer(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := clipboardOut
	clipboardOut = &buf
	t.Cleanup(func() { clipboardOut = old })
	return &buf
}

// withTerminal sets the terminal env for the test: TERM,
// TERM_PROGRAM and TMUX (empty means "not in tmux").
func withTerminal(t *testing.T, term, termProgram, tmux string) {
	t.Helper()
	t.Setenv("TERM", term)
	t.Setenv("TERM_PROGRAM", termProgram)
	t.Setenv("TMUX", tmux)
}

func TestOSC52Sequence(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	if !copyToClipboard("hello") {
		t.Fatal("copyToClipboard = false, want true on a normal terminal")
	}
	// ESC ] 52 ; c ; <base64> BEL, exactly (go-osc52 DefaultMode).
	want := "\x1b]52;c;aGVsbG8=\x07"
	if buf.String() != want {
		t.Errorf("clipboard bytes = %q, want %q", buf.String(), want)
	}
}

func TestOSC52SequenceDecodes(t *testing.T) {
	withTerminal(t, "xterm-256color", "WezTerm", "")
	buf := withClipboardBuffer(t)
	text := "Saved to /tmp/session-abc.md\nsecond line ✓"
	if !copyToClipboard(text) {
		t.Fatal("copyToClipboard = false, want true")
	}
	// Parse the sequence back: the payload must be the text.
	s := buf.String()
	if !strings.HasPrefix(s, "\x1b]52;c;") || !strings.HasSuffix(s, "\x07") {
		t.Fatalf("clipboard bytes = %q, want an OSC52 set sequence", s)
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(s, "\x1b]52;c;"), "\x07")
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("payload %q is not base64: %v", payload, err)
	}
	if string(decoded) != text {
		t.Errorf("decoded payload = %q, want %q", decoded, text)
	}
}

func TestOSC52TmuxWrap(t *testing.T) {
	withTerminal(t, "screen-256color", "", "/tmp/tmux-1,123,0")
	buf := withClipboardBuffer(t)
	if !copyToClipboard("hello") {
		t.Fatal("copyToClipboard = false, want true inside tmux")
	}
	// DCS passthrough: ESC P tmux ; ESC ... ESC \.
	s := buf.String()
	if !strings.HasPrefix(s, "\x1bPtmux;\x1b\x1b]52;c;") {
		t.Errorf("tmux-wrapped bytes = %q, want the DCS passthrough prefix", s)
	}
	if !strings.HasSuffix(s, "\x07\x1b\\") {
		t.Errorf("tmux-wrapped bytes = %q, want the DCS terminator", s)
	}
	if !strings.Contains(s, "aGVsbG8=") {
		t.Errorf("tmux-wrapped bytes = %q, want the base64 payload", s)
	}
}

func TestClipboardUnsupportedDumb(t *testing.T) {
	withTerminal(t, "dumb", "", "")
	withNoClipboardFallback(t)
	buf := withClipboardBuffer(t)
	if copyToClipboard("hello") {
		t.Error("copyToClipboard = true on a dumb terminal, want false")
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %q on a dumb terminal, want nothing written", buf.String())
	}
}

func TestClipboardUnsupportedAppleTerminal(t *testing.T) {
	withTerminal(t, "xterm-256color", "Apple_Terminal", "")
	withNoClipboardFallback(t)
	buf := withClipboardBuffer(t)
	if copyToClipboard("hello") {
		t.Error("copyToClipboard = true on Apple_Terminal, want false (no OSC52)")
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %q on Apple_Terminal, want nothing written", buf.String())
	}
}

// withNoClipboardFallback stubs the OS clipboard tool away, so a
// test asserts the OSC52 behaviour alone on any platform.
func withNoClipboardFallback(t *testing.T) {
	t.Helper()
	old := clipboardFallbackCmd
	clipboardFallbackCmd = func() *exec.Cmd { return nil }
	t.Cleanup(func() { clipboardFallbackCmd = old })
}

// withClipboardFallback stubs the OS clipboard tool with a
// command that copies stdin to out (cat), and reports whether
// the fallback was invoked at all.
func withClipboardFallback(t *testing.T, out *bytes.Buffer) *bool {
	t.Helper()
	called := new(bool)
	old := clipboardFallbackCmd
	clipboardFallbackCmd = func() *exec.Cmd {
		*called = true
		cmd := exec.Command("cat")
		if out != nil {
			cmd.Stdout = out
		}
		return cmd
	}
	t.Cleanup(func() { clipboardFallbackCmd = old })
	return called
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestClipboardFallbackName(t *testing.T) {
	if got := clipboardFallbackName("windows"); got != "clip.exe" {
		t.Errorf("clipboardFallbackName(windows) = %q, want clip.exe", got)
	}
	for _, goos := range []string{"linux", "darwin", "freebsd"} {
		if got := clipboardFallbackName(goos); got != "" {
			t.Errorf("clipboardFallbackName(%q) = %q, want no fallback", goos, got)
		}
	}
}

func TestClipboardFallbackWhenOSC52Unsupported(t *testing.T) {
	withTerminal(t, "dumb", "", "")
	buf := withClipboardBuffer(t)
	var got bytes.Buffer
	called := withClipboardFallback(t, &got)
	if !copyToClipboard("hello") {
		t.Fatal("copyToClipboard = false on a dumb terminal with a fallback, want true")
	}
	if !*called {
		t.Error("fallback was not invoked on an unsupported terminal")
	}
	if got.String() != "hello" {
		t.Errorf("fallback received %q, want the copied text", got.String())
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %q via OSC52 on a dumb terminal, want nothing", buf.String())
	}
}

func TestClipboardFallbackOnWriteError(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	old := clipboardOut
	clipboardOut = failingWriter{}
	t.Cleanup(func() { clipboardOut = old })
	var got bytes.Buffer
	called := withClipboardFallback(t, &got)
	if !copyToClipboard("hello") {
		t.Fatal("copyToClipboard = false when the OSC52 write fails, want the fallback to save it")
	}
	if !*called {
		t.Error("fallback was not invoked after the OSC52 write failed")
	}
	if got.String() != "hello" {
		t.Errorf("fallback received %q, want the copied text", got.String())
	}
}

func TestClipboardBothFail(t *testing.T) {
	withTerminal(t, "dumb", "", "")
	withNoClipboardFallback(t)
	buf := withClipboardBuffer(t)
	if copyToClipboard("hello") {
		t.Error("copyToClipboard = true with no OSC52 and no fallback, want false")
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %q, want nothing written", buf.String())
	}
}

func TestOSC52PreferredOverFallback(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	called := withClipboardFallback(t, nil)
	if !copyToClipboard("hello") {
		t.Fatal("copyToClipboard = false on a normal terminal, want true")
	}
	if *called {
		t.Error("fallback was invoked although OSC52 worked")
	}
	if !strings.Contains(buf.String(), "aGVsbG8=") {
		t.Errorf("clipboard bytes = %q, want the OSC52 payload", buf.String())
	}
}

func TestClipboardSupported(t *testing.T) {
	// Windows Terminal (the user's terminal) and the usual
	// modern terminals must be treated as supported.
	for _, term := range []struct{ term, prog string }{
		{"xterm-256color", ""},
		{"xterm-kitty", "kitty"},
		{"wezterm", "WezTerm"},
		{"alacritty", "Alacritty"},
	} {
		withTerminal(t, term.term, term.prog, "")
		if !clipboardSupported() {
			t.Errorf("clipboardSupported = false for TERM=%q TERM_PROGRAM=%q, want true", term.term, term.prog)
		}
	}
}
