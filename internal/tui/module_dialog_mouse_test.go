package tui

// Tests for mouse clicks in the module-command dialog
// (/start-mcp URL dialog and /modules status view,
// module_host.go + mouse.go): clicking a URL row copies it,
// clicking anywhere else inside the dialog does not close it,
// and only a click outside, Esc or the Close button closes it.

import (
	"encoding/base64"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// startMCPDialogModel opens a /start-mcp-shaped dialog on a
// 120x32 model: the public token URL on its own wrapped line.
func startMCPDialogModel(t *testing.T) (Model, string) {
	t.Helper()
	m := New(t.TempDir())
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	copyText := "https://69cb8239a2462f1760.gradio.live/mcp?token=abc123"
	m.openModuleCommandDialog("mcpserver", module.CommandDialog{
		Title: "MCP server",
		Lines: []string{
			"Public URL · global token:",
			copyText,
			"",
			"FULL ACCESS: anyone with this URL has shell access.",
		},
		CopyText: copyText,
		KeyActions: []module.DialogKeyAction{{
			Key: "ctrl+r", Label: "rotate token", Action: "rotate-global-pin",
			Confirm: true, ConfirmLabel: "Press Ctrl+R again — global clients disconnect",
		}},
	})
	return m, copyText
}

// clickDialog sends a press + release on the same cell and
// returns the updated model.
func clickDialog(t *testing.T, m Model, x, y int) Model {
	t.Helper()
	var cmd tea.Cmd
	m, cmd = m.handleMouse(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	_ = cmd
	m, cmd = m.handleMouse(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	_ = cmd
	return m
}

// dialogCell maps a rendered dialog row (relative to the dialog
// top) to a screen cell inside the dialog.
func dialogCell(rel int) (int, int) {
	return dialogXFor(120, dialogModuleCommand) + 5, dialogTop + rel
}

func TestModuleDialogURLRows(t *testing.T) {
	m, copyText := startMCPDialogModel(t)
	rows := m.moduleCommandDialogRows()
	// The token URL (55 chars) wraps to two rows at the inner
	// width 54: blank, header, blank, the label row, so its
	// rows are 4 and 5. The whole short dialog fits 120x32.
	want := map[int]bool{4: true, 5: true}
	if len(rows) > 13 {
		t.Fatalf("short dialog rows = %d, want <= 13 (fits 120x32 with Copy/Close)", len(rows))
	}
	got := m.moduleCommandDialogURLRows()
	if len(got) != len(want) {
		t.Fatalf("URL rows = %v, want %v", got, want)
	}
	for rel := range want {
		if !got[rel] {
			t.Fatalf("URL rows = %v, want %v", got, want)
		}
	}
	// The rendered rows are the copy value's wrapped pieces
	// (only the first carries "gradio.live"; the second is
	// the one-char continuation).
	joined := ""
	for _, rel := range []int{4, 5} {
		joined += strings.TrimSpace(stripANSI(rows[rel]))
	}
	if joined != copyText {
		t.Fatalf("URL rows render %q, want the copy text %q", joined, copyText)
	}
}

func TestModuleDialogClickURLCopies(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	m, copyText := startMCPDialogModel(t)
	urlRows := m.moduleCommandDialogURLRows()
	if len(urlRows) == 0 {
		t.Fatal("no URL rows found")
	}
	for rel := range urlRows {
		x, y := dialogCell(rel)
		m = clickDialog(t, m, x, y)
		if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil {
			t.Fatalf("click on URL row %d closed the dialog", rel)
		}
		if !m.moduleDialog.copied {
			t.Fatalf("click on URL row %d did not copy", rel)
		}
		if got := osc52Payload(t, buf.String()); got != copyText {
			t.Fatalf("OSC52 payload = %q, want %q", got, copyText)
		}
		buf.Reset()
	}
}

func TestModuleDialogClickBodyDoesNotClose(t *testing.T) {
	m, _ := startMCPDialogModel(t)
	// Every non-URL body row: header, blanks, the label, the
	// full-access line and the hint.
	rows := m.moduleCommandDialogRows()
	urlRows := m.moduleCommandDialogURLRows()
	for rel := range rows {
		if urlRows[rel] {
			continue
		}
		// The button row is covered by the button tests.
		if rel == len(rows)-2 {
			continue
		}
		x, y := dialogCell(rel)
		after := clickDialog(t, m, x, y)
		if after.dialog.kind != dialogModuleCommand || after.moduleDialog == nil {
			t.Fatalf("click on dialog row %d closed the dialog", rel)
		}
		if after.moduleDialog.copied {
			t.Fatalf("click on dialog row %d copied, want no copy", rel)
		}
	}
}

func TestModuleDialogClickOutsideCloses(t *testing.T) {
	m, _ := startMCPDialogModel(t)
	// Outside the dialog, top-left and bottom-right.
	for _, cell := range [][2]int{{2, 2}, {118, 31}} {
		after := clickDialog(t, m, cell[0], cell[1])
		if after.dialog.kind != dialogNone || after.moduleDialog != nil {
			t.Fatalf("click outside at %v did not close the dialog", cell)
		}
		// Reopen for the next cell.
		m, _ = startMCPDialogModel(t)
	}
}

func TestModuleDialogClickButtons(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	m, copyText := startMCPDialogModel(t)
	rows := m.moduleCommandDialogRows()
	buttonRel := len(rows) - 2
	_, buttonY := dialogCell(buttonRel)
	dx := dialogXFor(120, dialogModuleCommand)
	closeX := dx + dialogWidth - 3 - 7
	copyW := len("Copy link") + 2
	copyX := closeX - 1 - copyW
	// Copy link button copies and keeps the dialog open.
	after := clickDialog(t, m, copyX+2, buttonY)
	if after.dialog.kind != dialogModuleCommand || after.moduleDialog == nil {
		t.Fatal("click on Copy link closed the dialog")
	}
	if !after.moduleDialog.copied {
		t.Fatal("click on Copy link did not copy")
	}
	if got := osc52Payload(t, buf.String()); got != copyText {
		t.Fatalf("OSC52 payload = %q, want %q", got, copyText)
	}
	// Close button closes it.
	m, _ = startMCPDialogModel(t)
	after = clickDialog(t, m, closeX+2, buttonY)
	if after.dialog.kind != dialogNone || after.moduleDialog != nil {
		t.Fatal("click on Close did not close the dialog")
	}
}

func TestModuleDialogStatusURLRows(t *testing.T) {
	// The /modules status view: a plain "URL: ..." line and
	// the token URL line are both URL rows; the "URL with
	// token ..." header line is not.
	m := New(t.TempDir())
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	copyText := "https://abc123.gradio.live/mcp?token=secret-token"
	m.openModuleCommandDialog("mcpserver", module.CommandDialog{
		Title: "MCP server status",
		Lines: []string{
			"State: running",
			"URL: https://abc123.gradio.live/mcp",
			"",
			"URL with token (treat it as a password):",
			copyText,
			"",
			"Clients: 1",
			"Tasks: 0 running · 0 queued",
		},
		CopyText: copyText,
	})
	got := m.moduleCommandDialogURLRows()
	// "URL: ..." is rel 4, the token URL is rel 7.
	want := map[int]bool{4: true, 7: true}
	if len(got) != len(want) {
		t.Fatalf("URL rows = %v, want %v", got, want)
	}
	for rel := range want {
		if !got[rel] {
			t.Fatalf("URL rows = %v, want %v", got, want)
		}
	}
	// Clicking the plain "URL: ..." row copies the token URL.
	withTerminal(t, "xterm-256color", "", "")
	buf := withClipboardBuffer(t)
	x, y := dialogCell(4)
	m = clickDialog(t, m, x, y)
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil {
		t.Fatal("click on the plain URL row closed the dialog")
	}
	if !m.moduleDialog.copied {
		t.Fatal("click on the plain URL row did not copy")
	}
	if payload := osc52Payload(t, buf.String()); payload != copyText {
		t.Fatalf("OSC52 payload = %q, want %q", payload, copyText)
	}
}

// osc52Payload decodes the single OSC52 sequence in s.
func osc52Payload(t *testing.T, s string) string {
	t.Helper()
	idx := strings.Index(s, "52;c;")
	if idx < 0 {
		t.Fatalf("no OSC52 sequence in clipboard output %q", s)
	}
	rest := s[idx+5:]
	end := strings.IndexAny(rest, "\x07\x1b")
	if end < 0 {
		t.Fatalf("unterminated OSC52 sequence %q", s)
	}
	payload, err := base64.StdEncoding.DecodeString(rest[:end])
	if err != nil {
		t.Fatalf("OSC52 payload is not base64: %v", err)
	}
	return string(payload)
}
