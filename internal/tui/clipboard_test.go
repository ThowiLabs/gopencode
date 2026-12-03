package tui

// Tests for the OSC52 clipboard (clipboard.go): the exact sequence
// bytes, tmux wrapping, and the unsupported-terminal cases.

import (
	"bytes"
	"encoding/base64"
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
	buf := withClipboardBuffer(t)
	if copyToClipboard("hello") {
		t.Error("copyToClipboard = true on Apple_Terminal, want false (no OSC52)")
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %q on Apple_Terminal, want nothing written", buf.String())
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
