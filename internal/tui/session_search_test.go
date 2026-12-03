package tui

// Tests for /sessions full-text search (wave 5, piece 6): the
// typed filter matches a session by its title OR by anything said
// in its transcript, not just by title.

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func searchSessionsModel(t *testing.T) Model {
	t.Helper()
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = []Message{{Role: "user", Body: "how do I bake bread"}}
	m = size120x32(t, m)
	m.newSessionTab()
	m.sessions[1].messages = []Message{{Role: "user", Body: "fix the router config"}}
	m.resize()
	m = typeText(t, m, "/sessions")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogSessions {
		t.Fatalf("dialog = %v, want the session selector", m.dialog.kind)
	}
	return m
}

func TestSessionsDialogSearchesMessageText(t *testing.T) {
	m := searchSessionsModel(t)
	// Both sessions listed with no query.
	if rows := m.dialogRows(); len(rows) != 2 {
		t.Fatalf("unfiltered rows = %d, want 2", len(rows))
	}
	// "router" only appears in the second session's transcript:
	// one row, the router one.
	m = typeText(t, m, "router")
	rows := m.dialogRows()
	if len(rows) != 1 {
		t.Fatalf("rows for \"router\" = %d, want 1", len(rows))
	}
	if !strings.Contains(rows[0].label, "New session") {
		t.Errorf("matched row label = %q, want the session title", rows[0].label)
	}
	// The match is case-insensitive.
	m = searchSessionsModel(t)
	m = typeText(t, m, "ROUTER")
	if rows := m.dialogRows(); len(rows) != 1 {
		t.Errorf("rows for \"ROUTER\" = %d, want 1 (case-insensitive)", len(rows))
	}
	// A title match still works.
	m = searchSessionsModel(t)
	m = typeText(t, m, "new session")
	if rows := m.dialogRows(); len(rows) != 2 {
		t.Errorf("rows for \"new session\" = %d, want 2 (title match)", len(rows))
	}
}

func TestSessionsDialogSearchNoMatch(t *testing.T) {
	m := searchSessionsModel(t)
	m = typeText(t, m, "zzz-no-such-word")
	if rows := m.dialogRows(); len(rows) != 0 {
		t.Fatalf("rows for a non-matching query = %d, want 0", len(rows))
	}
	view := render120x32(t, m)
	if !strings.Contains(stripANSI(view), "No sessions match") {
		t.Errorf("view has no no-match message:\n%s", stripANSI(view))
	}
}
