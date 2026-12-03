package tui

import (
	"io"
	"os"
	"strings"

	osc52 "github.com/aymanbagabas/go-osc52/v2"
)

// --- clipboard via OSC52 ---------------------------------------------------
//
// Bubble Tea v1.3.10 has no clipboard command, so /export's "copy"
// wrote nothing at all (export.go: the "Copied to clipboard" toast
// lied). The copy is a real OSC52 sequence now: that is what
// Windows Terminal — where the user runs gopencode — honours, and
// most modern terminals too.
//
// The sequence is written to stdout in a single Write call from
// inside Update. That cannot interleave mid-frame with the
// renderer: Bubble Tea's standardRenderer also writes each frame
// in one Write, and two concurrent single Writes to the same fd
// are serialised by the kernel. The sequence is self-delimiting
// (ESC ] ... BEL), so even a frame written right after it stays
// intact.
//
// Support is best-effort: there is no way to ask a terminal
// whether it honours OSC52 without waiting on a reply. A dumb
// terminal and macOS Terminal (which has no OSC52) are the known
// "no" cases; everything else gets the sequence. copyToClipboard
// reports whether it wrote, so callers can say honestly that
// nothing was copied instead of claiming success.

// clipboardOut is where OSC52 sequences go (os.Stdout in the app;
// tests point it at a buffer).
var clipboardOut io.Writer = os.Stdout

// clipboardSupported reports whether the terminal is expected to
// honour OSC52.
func clipboardSupported() bool {
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	// macOS Terminal has no OSC52 support.
	if os.Getenv("TERM_PROGRAM") == "Apple_Terminal" {
		return false
	}
	return true
}

// clipboardSequence builds the OSC52 copy sequence for text,
// wrapped for tmux/screen when running inside one so the outer
// terminal receives it (go-osc52's Tmux/Screen modes).
func clipboardSequence(text string) string {
	seq := osc52.New(text)
	switch {
	case os.Getenv("TMUX") != "":
		seq = seq.Tmux()
	case os.Getenv("TERM") == "screen" || strings.HasPrefix(os.Getenv("TERM"), "screen."):
		seq = seq.Screen()
	}
	return seq.String()
}

// copyToClipboard writes the OSC52 copy sequence for text in one
// write. It returns false — writing nothing — when the terminal is
// not expected to support OSC52, so callers can say so honestly.
func copyToClipboard(text string) bool {
	if !clipboardSupported() {
		return false
	}
	_, err := io.WriteString(clipboardOut, clipboardSequence(text))
	return err == nil
}
