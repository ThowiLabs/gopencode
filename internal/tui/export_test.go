package tui

// Tests for /export copying (export.go): the options dialog's c
// copies the export content, the result dialog's c copies the file
// path, and both say so honestly when the terminal has no OSC52.

import (
	"encoding/base64"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// decodedClipboard parses the OSC52 sequence in buf and returns
// its payload ("" when nothing was written).
func decodedClipboard(t *testing.T, buf string) string {
	t.Helper()
	if buf == "" {
		return ""
	}
	if !strings.HasPrefix(buf, "\x1b]52;c;") || !strings.HasSuffix(buf, "\x07") {
		t.Fatalf("clipboard bytes = %q, want an OSC52 set sequence", buf)
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(buf, "\x1b]52;c;"), "\x07")
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("payload %q is not base64: %v", payload, err)
	}
	return string(decoded)
}

// lastSystemMessage is the Body of the newest system message in
// the active session ("" when there is none).
func lastSystemMessage(m Model) string {
	msgs := m.cur().messages
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "system" {
			return msgs[i].Body
		}
	}
	return ""
}

// exportModel builds a model with a short transcript to export.
func exportModel(t *testing.T) Model {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New("/tmp/gopencode-work")
	m.append(Message{Role: "user", Body: "hello export"})
	m.append(Message{Role: "assistant", Body: "hi there"})
	return m
}

func TestExportCopyOptionsCopiesContent(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	m := exportModel(t)
	m.exportOpts = defaultExportOptions()
	m.dialog = Dialog{kind: dialogExport, sel: 0}
	m.exportCopyOptions()
	if m.dialog.kind != dialogNone {
		t.Errorf("dialog = %v after copy, want closed", m.dialog.kind)
	}
	copied := decodedClipboard(t, buf.String())
	if !strings.Contains(copied, "hello export") || !strings.Contains(copied, "hi there") {
		t.Errorf("copied export = %q, want the transcript", copied)
	}
	if got := lastSystemMessage(m); got != "Copied to clipboard" {
		t.Errorf("system message = %q, want Copied to clipboard", got)
	}
}

func TestExportCopyOptionsViaKey(t *testing.T) {
	// The real key path: /export, then c in the options dialog.
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	m := exportModel(t)
	m = typeText(t, m, "/export")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogExport {
		t.Fatalf("dialog = %v, want the export options dialog", m.dialog.kind)
	}
	m = typeText(t, m, "c")
	if m.dialog.kind != dialogNone {
		t.Errorf("dialog = %v after c, want closed", m.dialog.kind)
	}
	if copied := decodedClipboard(t, buf.String()); !strings.Contains(copied, "hello export") {
		t.Errorf("copied export = %q, want the transcript", copied)
	}
}

func TestExportCopyOptionsHonestWhenUnsupported(t *testing.T) {
	withTerminal(t, "dumb", "", "")
	buf := withClipboardBuffer(t)
	m := exportModel(t)
	m.exportOpts = defaultExportOptions()
	m.dialog = Dialog{kind: dialogExport, sel: 0}
	m.exportCopyOptions()
	if buf.Len() != 0 {
		t.Errorf("wrote %q on a dumb terminal, want nothing written", buf.String())
	}
	got := lastSystemMessage(m)
	if !strings.Contains(got, "not supported") {
		t.Errorf("system message = %q, want an honest not-supported message", got)
	}
	if strings.Contains(got, "Copied to clipboard") {
		t.Errorf("system message = %q, must not claim the copy happened", got)
	}
}

func TestExportCopyPathCopies(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	m := exportModel(t)
	m.exportPath = "/tmp/session-abc123.md"
	m.exportCopied = false
	m.exportCopyPath()
	if !m.exportCopied {
		t.Error("exportCopied = false, want true after a real copy")
	}
	if copied := decodedClipboard(t, buf.String()); copied != "/tmp/session-abc123.md" {
		t.Errorf("copied path = %q, want the export path", copied)
	}
}

func TestExportCopyPathViaKey(t *testing.T) {
	// The real key path: c in the result dialog (model.go).
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	m := exportModel(t)
	m.exportPath = "/tmp/session-abc123.md"
	m.dialog = Dialog{kind: dialogExportResult, sel: 0}
	m = typeText(t, m, "c")
	if !m.exportCopied {
		t.Error("exportCopied = false after c in the result dialog, want true")
	}
	if copied := decodedClipboard(t, buf.String()); copied != "/tmp/session-abc123.md" {
		t.Errorf("copied path = %q, want the export path", copied)
	}
}

func TestExportCopyPathHonestWhenUnsupported(t *testing.T) {
	withTerminal(t, "dumb", "", "")
	buf := withClipboardBuffer(t)
	m := exportModel(t)
	m.exportPath = "/tmp/session-abc123.md"
	m.exportCopied = false
	m.exportCopyPath()
	if m.exportCopied {
		t.Error("exportCopied = true on a dumb terminal, want false (nothing was copied)")
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %q on a dumb terminal, want nothing written", buf.String())
	}
	got := lastSystemMessage(m)
	if !strings.Contains(got, "not supported") || !strings.Contains(got, "/tmp/session-abc123.md") {
		t.Errorf("system message = %q, want an honest message with the path", got)
	}
}

func TestExportCopyJSONCopiesJSON(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	m := exportModel(t)
	m.exportOpts = defaultExportOptions()
	m.exportOpts.json = true
	m.dialog = Dialog{kind: dialogExport, sel: 0}
	m.exportCopyOptions()
	copied := decodedClipboard(t, buf.String())
	if !strings.Contains(copied, `"role": "user"`) || !strings.Contains(copied, "hello export") {
		t.Errorf("copied export = %q, want the JSON transcript", copied)
	}
}
