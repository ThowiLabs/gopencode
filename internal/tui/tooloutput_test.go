package tui

// Tests for the pending tool renderers (piece 1, wave 5): a tool
// row with no result yet (Detail == "") must not render a stray
// numbered line — renderWriteTool used to number the empty Detail
// as one empty line ("1"), and renderReadTool had the same stray
// blank row.

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestPendingWriteRendersNoNumberedLine(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New(t.TempDir())
	rows := m.renderWriteTool(Message{Role: "tool", Title: "write", Body: "hello.txt", Detail: ""}, 80)
	plain := stripANSI(strings.Join(rows, "\n"))
	if strings.Contains(plain, "1") {
		t.Errorf("pending write rendered a stray number:\n%s", plain)
	}
	// Top border + header + border + bottom border, nothing else.
	if len(rows) != 4 {
		t.Errorf("pending write rendered %d rows, want 4:\n%s", len(rows), plain)
	}
	// With content the numbers are back: line 1 and line 2.
	rows = m.renderWriteTool(Message{Role: "tool", Title: "write", Body: "hello.txt", Detail: "line one\nline two"}, 80)
	plain = stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "1") || !strings.Contains(plain, "2") {
		t.Errorf("write with content lost its line numbers:\n%s", plain)
	}
}

func TestPendingReadRendersNoBlankRow(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New(t.TempDir())
	rows := m.renderReadTool(Message{Role: "tool", Title: "read", Body: "hello.txt", Detail: ""}, 80)
	plain := stripANSI(strings.Join(rows, "\n"))
	// Top border + header + border + bottom border, nothing else.
	if len(rows) != 4 {
		t.Errorf("pending read rendered %d rows, want 4:\n%s", len(rows), plain)
	}
	// With content the numbers are back.
	rows = m.renderReadTool(Message{Role: "tool", Title: "read", Body: "hello.txt", Detail: "1: line one\n2: line two"}, 80)
	plain = stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "line one") || !strings.Contains(plain, "line two") {
		t.Errorf("read with content lost its lines:\n%s", plain)
	}
}

// TestReadRendersCRLFFile: a Go file with CRLF line endings (a
// Windows checkout) must render whole lines, not only their tails.
// runRead splits on "\n", so every line keeps a trailing "\r"; that
// raw carriage return used to reach the terminal, where it moved
// the cursor to column 0 mid-row and the fill spaces painted after
// the text overwrote the start of the line (black bars on the
// right, only line tails visible).
func TestReadRendersCRLFFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New(t.TempDir())
	detail := "1: package modal\r\n2: \r\n3: import (\r\n4: \t\"bytes\"\r\n5: )\r\n6: // comment (rollover).\r\n7: func Foo(ctx context.Context, idONombre string) (App, string, error) {\r\n"
	rows := m.renderReadTool(Message{Role: "tool", Title: "read", Body: "modalapi.go", Detail: detail}, 80)
	joined := strings.Join(rows, "\n")
	if strings.Contains(joined, "\r") {
		t.Errorf("renderReadTool output contains raw \\r bytes (CRLF leak)")
	}
	plain := stripANSI(joined)
	for _, want := range []string{
		"package modal",
		"import (",
		"\"bytes\"",
		"comment (rollover)",
		"func Foo(ctx context.Context, idONombre string) (App, string, error) {",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("CRLF read lost %q:\n%s", want, plain)
		}
	}
	// Every content row must be filled to the full width with the
	// block background: a row shorter than the width would leave
	// the right side unpainted (the black bars).
	for i, row := range rows {
		if lipgloss.Width(row) != 80 {
			t.Errorf("row %d is %d cells wide, want 80", i, lipgloss.Width(row))
		}
	}
}
