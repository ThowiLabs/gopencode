package tui

// Tests for session persistence hardening: a turn end registers
// the tab, submit and failed turns reach the store, and
// /sessions lists stored sessions that are not open tabs —
// including legacy sessions with no recorded directory, which
// are tagged with the directory when opened from there.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// wireFakeTurn emulates a running turn on the current session,
// so agent events can be applied to it (agent_test.go).
func wireFakeTurn(m *Model) {
	m.agentGen = map[string]int{m.cur().id: 3}
	m.agentChans = map[string]chan agentEvent{m.cur().id: make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{m.cur().id: func() {}}
	m.cur().running = true
}

// applyAgentEvent feeds one agent event to the model and returns
// the updated model.
func applyAgentEvent(t *testing.T, m Model, ev agentEvent) Model {
	t.Helper()
	ev.gen = 3
	ev.sessionID = m.cur().id
	updated, _ := m.Update(agentEventMsg{ev: ev})
	mm, ok := updated.(Model)
	if !ok {
		t.Fatal("Update did not return a Model")
	}
	return mm
}

// TestTurnEndRegistersOpenTabs: a clean turn end writes the
// open-tab record, so the session is restored after an abrupt
// close — the record used to be written only on a clean quit.
func TestTurnEndRegistersOpenTabs(t *testing.T) {
	isolateConfig(t)
	m := tempConfigModel(t)
	m.sessionStore = openTestPersistStore(t)
	m.append(Message{Role: "user", Body: "hello"})
	wireFakeTurn(&m)
	m = applyAgentEvent(t, m, agentEvent{kind: "done", text: "hi"})
	if m.cur().running {
		t.Error("session still running after done")
	}
	tabs, active, present := loadOpenTabsFor(m.cwd)
	if !present {
		t.Fatal("no open-tab record after a turn end, want the tab registered")
	}
	if len(tabs) != 1 || tabs[0] != m.cur().id {
		t.Errorf("open tabs = %v, want [%s]", tabs, m.cur().id)
	}
	if active != m.cur().id {
		t.Errorf("open-tab active = %q, want %q", active, m.cur().id)
	}
}

// TestSubmitPersistsUserMessage: sending a message saves it to
// the store before the turn runs, so it survives a kill
// mid-turn.
func TestSubmitPersistsUserMessage(t *testing.T) {
	isolateConfig(t)
	m := tempConfigModel(t)
	st := openTestPersistStore(t)
	m.sessionStore = st
	m = typeText(t, m, "save this even if I am killed")
	updated, _ := m.submit()
	mm, ok := updated.(Model)
	if !ok {
		t.Fatal("submit did not return a Model")
	}
	got, err := LoadPersistedSession(st, mm.cur().id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v — submit did not save the session", err)
	}
	if len(got.messages) == 0 || got.messages[0].Body != "save this even if I am killed" {
		t.Fatalf("stored messages = %+v, want the user message first", got.messages)
	}
}

// TestErrorTurnPersistsTranscript: a failed turn is saved with
// its error notice, instead of waiting for the next clean turn
// end or quit.
func TestErrorTurnPersistsTranscript(t *testing.T) {
	isolateConfig(t)
	m := tempConfigModel(t)
	st := openTestPersistStore(t)
	m.sessionStore = st
	m.append(Message{Role: "user", Body: "doomed turn"})
	wireFakeTurn(&m)
	m = applyAgentEvent(t, m, agentEvent{kind: "error", err: fmt.Errorf("boom")})
	got, err := LoadPersistedSession(st, m.cur().id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v — the failed turn was not saved", err)
	}
	last := got.messages[len(got.messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "boom") {
		t.Errorf("last stored message = %+v, want the agent error", last)
	}
}

// TestInterruptedTurnPersistsTranscript: a refused tool call
// ends the turn, but the transcript up to the refusal is saved.
func TestInterruptedTurnPersistsTranscript(t *testing.T) {
	isolateConfig(t)
	m := tempConfigModel(t)
	st := openTestPersistStore(t)
	m.sessionStore = st
	m.append(Message{Role: "user", Body: "interrupted turn"})
	wireFakeTurn(&m)
	m = applyAgentEvent(t, m, agentEvent{kind: "interrupted", err: fmt.Errorf("denied")})
	got, err := LoadPersistedSession(st, m.cur().id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v — the interrupted turn was not saved", err)
	}
	last := got.messages[len(got.messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "Step interrupted") {
		t.Errorf("last stored message = %+v, want the interruption notice", last)
	}
}

// TestCancelledTurnPersistsTranscript: a cancelled turn is saved
// like an interrupted one.
func TestCancelledTurnPersistsTranscript(t *testing.T) {
	isolateConfig(t)
	m := tempConfigModel(t)
	st := openTestPersistStore(t)
	m.sessionStore = st
	m.append(Message{Role: "user", Body: "cancelled turn"})
	wireFakeTurn(&m)
	m = applyAgentEvent(t, m, agentEvent{kind: "cancelled"})
	got, err := LoadPersistedSession(st, m.cur().id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v — the cancelled turn was not saved", err)
	}
	if len(got.messages) < 1 || got.messages[0].Body != "cancelled turn" {
		t.Fatalf("stored messages = %+v, want the user message", got.messages)
	}
}

// storedSessionsModel builds a store with three sessions for
// launch dir: tab (open as a tab via the open-tab record),
// closed (same directory, not a tab), and legacy (no recorded
// directory), and opens the model on launch dir.
func storedSessionsModel(t *testing.T) (Model, string, string, string) {
	t.Helper()
	isolateConfig(t)
	launch := t.TempDir()
	path := launch + "/sessions.db"
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	tab := samplePersistSession()
	tab.title = "Tab session"
	tab.dir = launch
	closed := samplePersistSession()
	closed.title = "Closed session"
	closed.dir = launch
	legacy := samplePersistSession()
	legacy.title = "Legacy session"
	legacy.dir = "" // stored before directories were recorded
	for _, s := range []Session{tab, closed, legacy} {
		if err := PersistSession(st, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := CloseSessionStore(st); err != nil {
		t.Fatal(err)
	}
	// Only the tab session was open at quit.
	saveOpenTabsForDir(launch, []string{tab.id}, tab.id)
	m := NewWithPersistence(launch, path)
	if len(m.sessions) != 1 || m.sessions[0].id != tab.id {
		t.Fatalf("tabs = %d, want only the recorded tab", len(m.sessions))
	}
	return m, tab.id, closed.id, legacy.id
}

// TestSessionsDialogListsStoredSessions: /sessions lists a
// stored session of the current directory that is not an open
// tab, and picking it opens it as a tab.
func TestSessionsDialogListsStoredSessions(t *testing.T) {
	m, _, closedID, legacyID := storedSessionsModel(t)
	m = openSessionsDialog(t, m)
	rows := m.dialogRows()
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 (tab + closed + legacy)", len(rows))
	}
	ids := map[string]bool{}
	for _, r := range rows {
		ids[strings.TrimPrefix(r.action, "session:")] = true
	}
	if !ids[closedID] || !ids[legacyID] {
		t.Errorf("row ids = %v, want the closed and legacy sessions listed", ids)
	}
	// Pick the closed session: it becomes a tab and the active one.
	for i, r := range rows {
		if strings.TrimPrefix(r.action, "session:") == closedID {
			m.dialog.sel = i
			break
		}
	}
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogNone {
		t.Error("session selector must close after Enter")
	}
	if len(m.sessions) != 2 || m.cur().id != closedID {
		t.Fatalf("tabs = %d active = %q, want 2 with the closed session active", len(m.sessions), m.cur().id)
	}
	if len(m.cur().messages) == 0 || m.cur().messages[0].Body != "Create index.html on the Desktop" {
		t.Errorf("opened session has %d messages, want the stored transcript", len(m.cur().messages))
	}
	tabs, _, present := loadOpenTabsFor(m.cwd)
	if !present || len(tabs) != 2 {
		t.Errorf("open tabs after opening = %v (present %v), want both tabs registered", tabs, present)
	}
}

// TestSessionsDialogLegacySessionTaggedOnOpen: a legacy session
// with no recorded directory is listed in /sessions, and
// opening it from a directory tags it with that directory —
// without opening it, the row stays untagged.
func TestSessionsDialogLegacySessionTaggedOnOpen(t *testing.T) {
	m, _, _, legacyID := storedSessionsModel(t)
	// Before opening: the stored row still has no directory.
	row, _, err := m.sessionStore.LoadSession(legacyID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Directory != "" {
		t.Fatalf("legacy row directory = %q, want empty before it is opened", row.Directory)
	}
	m = openSessionsDialog(t, m)
	rows := m.dialogRows()
	for i, r := range rows {
		if strings.TrimPrefix(r.action, "session:") == legacyID {
			m.dialog.sel = i
			break
		}
	}
	m = press(t, m, tea.KeyEnter)
	if m.cur().id != legacyID {
		t.Fatalf("active = %q, want the legacy session", m.cur().id)
	}
	row, _, err = m.sessionStore.LoadSession(legacyID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Directory != m.cwd {
		t.Errorf("legacy row directory = %q, want %q after opening it", row.Directory, m.cwd)
	}
	// And the open-tab record now holds it, so the next startup
	// restores it.
	tabs, _, _ := loadOpenTabsFor(m.cwd)
	found := false
	for _, id := range tabs {
		if id == legacyID {
			found = true
		}
	}
	if !found {
		t.Errorf("open tabs = %v, want the legacy session registered", tabs)
	}
}

// TestSessionsDialogHidesOtherDirectory: a stored session of
// another directory is not listed in /sessions.
func TestSessionsDialogHidesOtherDirectory(t *testing.T) {
	isolateConfig(t)
	launch := t.TempDir()
	other := t.TempDir()
	path := launch + "/sessions.db"
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	mine := samplePersistSession()
	mine.title = "Mine"
	mine.dir = launch
	theirs := samplePersistSession()
	theirs.title = "Theirs"
	theirs.dir = other
	for _, s := range []Session{mine, theirs} {
		if err := PersistSession(st, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := CloseSessionStore(st); err != nil {
		t.Fatal(err)
	}
	saveOpenTabsForDir(launch, []string{mine.id}, mine.id)
	m := NewWithPersistence(launch, path)
	m = openSessionsDialog(t, m)
	rows := m.dialogRows()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (the other directory's session stays out)", len(rows))
	}
	if !strings.Contains(rows[0].label, "Mine") {
		t.Errorf("row label = %q, want the current directory's session", rows[0].label)
	}
}
