package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// isolateConfig points the config dir at a temp dir, so New /
// NewWithPersistence never touch the real ~/.gopencode.
func isolateConfig(t *testing.T) {
	t.Helper()
	isolateConfigDir(t)
}

// writeAllProjectsFlag writes a stale state.json as an older
// build would have (its Tabs Scope "global"): startup must
// ignore it — the restore is always per directory.
func writeAllProjectsFlag(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(configDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir(), "state.json"), []byte("{\"allProjects\": true}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestNewDoesNotOpenStore: the plain constructor stays in-memory
// only — no store, no warning — so the existing tests never touch
// the disk and the stage-1 skeleton stays visual-only.
func TestNewDoesNotOpenStore(t *testing.T) {
	isolateConfig(t)
	m := New(t.TempDir())
	if m.sessionStore != nil {
		t.Error("New opened a session store, want in-memory only")
	}
	if m.persistWarn != "" {
		t.Errorf("persistWarn = %q, want empty", m.persistWarn)
	}
}

// TestNewWithPersistenceLoadsSessions: a store with two sessions
// with transcripts (and one empty row) rebuilds the tab strip on
// startup — oldest first, the most recently updated active —
// with the full transcript, and the empty row is skipped.
func TestNewWithPersistenceLoadsSessions(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st2, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st2.Close() })
	a := samplePersistSession()
	a.title = "Alpha"
	b := samplePersistSession()
	b.title = "Beta"
	empty := samplePersistSession()
	empty.title = "Empty"
	empty.messages = nil
	launch := t.TempDir()
	a.dir = launch
	b.dir = launch
	empty.dir = launch
	if err := PersistSession(st2, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st2, b); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st2, empty); err != nil {
		t.Fatal(err)
	}
	if err := CloseSessionStore(st2); err != nil {
		t.Fatal(err)
	}

	m := NewWithPersistence(launch, path)
	if m.sessionStore == nil {
		t.Fatal("NewWithPersistence did not open the store")
	}
	defer m.SaveSessions()
	if len(m.sessions) != 2 {
		t.Fatalf("got %d tabs, want 2 (the empty row is skipped)", len(m.sessions))
	}
	if m.sessions[0].title != "Alpha" || m.sessions[1].title != "Beta" {
		t.Fatalf("tabs = %q, %q, want Alpha then Beta", m.sessions[0].title, m.sessions[1].title)
	}
	if m.active != 1 {
		t.Errorf("active = %d, want 1 (the most recently updated session)", m.active)
	}
	if len(m.cur().messages) != len(b.messages) {
		t.Fatalf("active tab has %d messages, want %d", len(m.cur().messages), len(b.messages))
	}
	if m.cur().messages[0].Body != "Create index.html on the Desktop" {
		t.Errorf("first message = %q, want the persisted user message", m.cur().messages[0].Body)
	}
	if m.cur().messages[2].toolCallID != "call_write1" {
		t.Errorf("tool call id = %q, want call_write1 (tool calls round-trip)", m.cur().messages[2].toolCallID)
	}
}

// TestNewWithPersistenceEmptyStore: with nothing stored, the
// fresh "New session" tab from New stays.
func TestNewWithPersistenceEmptyStore(t *testing.T) {
	isolateConfig(t)
	path := filepath.Join(t.TempDir(), "sessions.db")
	m := NewWithPersistence(t.TempDir(), path)
	defer m.SaveSessions()
	if len(m.sessions) != 1 || m.sessions[0].title != "New session" {
		t.Fatalf("sessions = %+v, want the single fresh tab", m.sessions)
	}
	if len(m.sessions[0].messages) != 0 {
		t.Fatalf("fresh tab has %d messages, want 0", len(m.sessions[0].messages))
	}
}

// TestNewWithPersistenceBadPath: the store cannot be opened
// (a file blocks its directory) — the model still works in
// memory and records a discreet warning instead of crashing.
func TestNewWithPersistenceBadPath(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "afile"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "afile", "sessions.db")
	m := NewWithPersistence(t.TempDir(), path)
	if m.sessionStore != nil {
		t.Error("store opened under an impossible path, want nil")
		defer m.SaveSessions()
	}
	if m.persistWarn == "" {
		t.Error("persistWarn is empty, want a discreet storage warning")
	}
	if len(m.sessions) != 1 {
		t.Fatalf("sessions = %d, want the fresh tab still there", len(m.sessions))
	}
	// The warning shows in the status strip (the session view):
	// the home view has no strip, so send one message first.
	m.append(Message{Role: "user", Body: "hello"})
	if view := stripANSI(render120x32(t, m)); !strings.Contains(view, "sessions not saved") {
		t.Errorf("view missing the storage warning:\n%s", view)
	}
}

// TestPersistSessionMigratesLegacyID: the first save gives a
// legacy in-memory id ("s1") a durable one and stores the row.
func TestPersistSessionMigratesLegacyID(t *testing.T) {
	isolateConfig(t)
	m := New(t.TempDir())
	st := openTestPersistStore(t)
	m.sessionStore = st
	if m.cur().id != "s1" {
		t.Fatalf("initial session id = %q, want s1", m.cur().id)
	}
	m.append(Message{Role: "user", Body: "hello"})
	m.persistSession(m.cur())
	if !isDurableSessionID(m.cur().id) {
		t.Fatalf("id after persist = %q, want a durable ses_ id", m.cur().id)
	}
	got, err := LoadPersistedSession(st, m.cur().id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v", err)
	}
	if len(got.messages) != 1 || got.messages[0].Body != "hello" {
		t.Fatalf("stored messages = %+v, want the user message", got.messages)
	}
}

// TestSaveSessionsPersistsEchoTranscript: quitting saves the
// transcript of a session that never ran an agent turn (the
// stage-1 echo path has no done handler), and closes the store.
func TestSaveSessionsPersistsEchoTranscript(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	m := New(dir)
	m.sessionStore = st
	m.append(Message{Role: "user", Body: "echo me"})
	m.append(Message{Role: "assistant", Body: noProviderReply})
	m.append(Message{Role: "footer", Body: "test-model"})
	m.SaveSessions()
	// The id migrated to a durable one on save: read it after.
	id := m.cur().id
	if m.sessionStore != nil {
		t.Error("SaveSessions did not close the store")
	}
	// Reopen and check the transcript survived the quit.
	st2, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	got, err := LoadPersistedSession(st2, id)
	if err != nil {
		t.Fatalf("LoadPersistedSession(%q): %v — the id should have migrated on save", id, err)
	}
	if len(got.messages) != 3 {
		t.Fatalf("stored transcript has %d messages, want 3", len(got.messages))
	}
	// Saving again with no store is a safe no-op.
	m.SaveSessions()
}

// TestSaveSessionsSkipsEmptyTabs: a tab with no messages is not
// stored (ocd only persists a session once it has a message).
func TestSaveSessionsSkipsEmptyTabs(t *testing.T) {
	isolateConfig(t)
	m := New(t.TempDir())
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	m.sessionStore = st
	m.SaveSessions()
	// SaveSessions closed the store: reopen it to list.
	st2, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	list, err := ListPersistedSessions(st2)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("empty tab was stored: %+v", list)
	}
}

// TestDeleteSessionRemovesStoredRow: deleting a tab drops its
// stored row, so it does not come back on the next startup.
func TestDeleteSessionRemovesStoredRow(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "Keep me"
	a.dir = dir
	b := samplePersistSession()
	b.title = "Delete me"
	b.dir = dir
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	st.Close()

	m := NewWithPersistence(dir, path)
	defer m.SaveSessions()
	if len(m.sessions) != 2 {
		t.Fatalf("got %d tabs, want 2", len(m.sessions))
	}
	m.deleteSession(b.id)
	list, err := ListPersistedSessions(m.sessionStore)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != a.id {
		t.Fatalf("stored sessions after delete = %+v, want only Alpha", list)
	}
	if len(m.sessions) != 1 || m.sessions[0].id != a.id {
		t.Fatalf("tabs after delete = %+v, want only Alpha", m.sessions)
	}
}

// TestClosedTabsStayClosedAfterRestart: closing every tab, then
// quitting and reopening, restores no tabs — the fresh "New
// session" tab stays — while the closed sessions remain in the
// store (the session list still shows them).
func TestClosedTabsStayClosedAfterRestart(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "Alpha"
	a.dir = dir
	b := samplePersistSession()
	b.title = "Beta"
	b.dir = dir
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	st.Close()

	m := NewWithPersistence(dir, path)
	if len(m.sessions) != 2 {
		t.Fatalf("got %d tabs, want 2", len(m.sessions))
	}
	m.closeSession(1)
	m.closeSession(0)
	if len(m.sessions) != 1 || len(m.sessions[0].messages) != 0 {
		t.Fatalf("after closing all tabs: %+v, want the single fresh tab", m.sessions)
	}
	m.SaveSessions()

	m2 := NewWithPersistence(dir, path)
	defer m2.SaveSessions()
	if len(m2.sessions) != 1 || len(m2.sessions[0].messages) != 0 {
		t.Fatalf("reopened tabs = %+v, want the single fresh tab", m2.sessions)
	}
	if m2.sessions[0].title != "New session" {
		t.Errorf("reopened tab title = %q, want New session", m2.sessions[0].title)
	}
	list, err := ListPersistedSessions(m2.sessionStore)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("stored sessions after restart = %d, want 2 (close keeps history)", len(list))
	}
}

// TestOpenTabRestoredClosedTabNot: closing one of two tabs, then
// quitting and reopening, restores only the tab that was still
// open, with its transcript.
func TestOpenTabRestoredClosedTabNot(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "Alpha"
	a.dir = dir
	b := samplePersistSession()
	b.title = "Beta"
	b.dir = dir
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	st.Close()

	m := NewWithPersistence(dir, path)
	if len(m.sessions) != 2 {
		t.Fatalf("got %d tabs, want 2", len(m.sessions))
	}
	m.closeSession(1)
	m.SaveSessions()

	m2 := NewWithPersistence(dir, path)
	defer m2.SaveSessions()
	if len(m2.sessions) != 1 {
		t.Fatalf("reopened tabs = %d, want 1", len(m2.sessions))
	}
	if m2.sessions[0].title != "Alpha" {
		t.Errorf("reopened tab = %q, want Alpha (the tab left open)", m2.sessions[0].title)
	}
	if len(m2.sessions[0].messages) != len(a.messages) {
		t.Errorf("reopened tab has %d messages, want %d", len(m2.sessions[0].messages), len(a.messages))
	}
	list, err := ListPersistedSessions(m2.sessionStore)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("stored sessions after restart = %d, want 2 (close keeps history)", len(list))
	}
}

// TestStartupRestoresOnlyCurrentDirectoryTabs: with sessions
// in two directories and both tabs open at quit, launching
// from A restores only A's tab, and launching from B only B's
// — the last conversation is no longer reopened globally.
func TestStartupRestoresOnlyCurrentDirectoryTabs(t *testing.T) {
	isolateConfig(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "In A"
	a.dir = dirA
	b := samplePersistSession()
	b.title = "In B"
	b.dir = dirB
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	st.Close()
	saveOpenTabs([]string{a.id, b.id}, b.id)

	mA := NewWithPersistence(dirA, path)
	defer mA.SaveSessions()
	if len(mA.sessions) != 1 || mA.sessions[0].title != "In A" {
		t.Fatalf("tabs from A = %+v, want only In A", mA.sessions)
	}
	if len(mA.cur().messages) == 0 {
		t.Error("A's tab has no transcript, want the persisted messages")
	}

	mB := NewWithPersistence(dirB, path)
	defer mB.SaveSessions()
	if len(mB.sessions) != 1 || mB.sessions[0].title != "In B" {
		t.Fatalf("tabs from B = %+v, want only In B", mB.sessions)
	}
	if len(mB.cur().messages) == 0 {
		t.Error("B's tab has no transcript, want the persisted messages")
	}
}

// TestStartupOpenTabsArePerDirectory: quitting from B must
// not wipe A's open-tab record — the record is per directory,
// so relaunching from A after a quit from B still restores
// A's tab (a flat record would lose it).
func TestStartupOpenTabsArePerDirectory(t *testing.T) {
	isolateConfig(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "In A"
	a.dir = dirA
	b := samplePersistSession()
	b.title = "In B"
	b.dir = dirB
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	st.Close()
	saveOpenTabs([]string{a.id, b.id}, b.id)

	mA := NewWithPersistence(dirA, path)
	if len(mA.sessions) != 1 || mA.sessions[0].title != "In A" {
		t.Fatalf("tabs from A = %+v, want only In A", mA.sessions)
	}
	mA.SaveSessions()

	mB := NewWithPersistence(dirB, path)
	if len(mB.sessions) != 1 || mB.sessions[0].title != "In B" {
		t.Fatalf("tabs from B = %+v, want only In B", mB.sessions)
	}
	mB.SaveSessions()

	mA2 := NewWithPersistence(dirA, path)
	defer mA2.SaveSessions()
	if len(mA2.sessions) != 1 || mA2.sessions[0].title != "In A" {
		t.Fatalf("tabs from A after B quit = %+v, want only In A", mA2.sessions)
	}
	mB2 := NewWithPersistence(dirB, path)
	defer mB2.SaveSessions()
	if len(mB2.sessions) != 1 || mB2.sessions[0].title != "In B" {
		t.Fatalf("tabs from B after A relaunch = %+v, want only In B", mB2.sessions)
	}
}

// TestStartupLegacyRestoreScopedToDirectory: without an
// open-tab record (a pre-fix install), startup still restores
// only the launch directory's sessions, oldest first with the
// most recently updated active.
func TestStartupLegacyRestoreScopedToDirectory(t *testing.T) {
	isolateConfig(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "In A"
	a.dir = dirA
	b := samplePersistSession()
	b.title = "In B"
	b.dir = dirB
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	st.Close()

	m := NewWithPersistence(dirA, path)
	defer m.SaveSessions()
	if len(m.sessions) != 1 || m.sessions[0].title != "In A" {
		t.Fatalf("tabs from A = %+v, want only In A", m.sessions)
	}
}

// TestStartupLegacyUntaggedSessionsNotRestored: the user's case
// (build dev-bee1b29): a session stored before directories were
// recorded has no directory, and the old flat open-tab record
// lists it — launching from two directories must NOT show the
// same legacy chat in both, but a clean chat in each. The legacy
// row stays in the store; no setting restores it.
func TestStartupLegacyUntaggedSessionsNotRestored(t *testing.T) {
	isolateConfig(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := samplePersistSession()
	legacy.title = "Legacy chat"
	// dir left "" on purpose: stored before directories were recorded.
	if err := PersistSession(st, legacy); err != nil {
		t.Fatal(err)
	}
	st.Close()
	// The old flat open-tab record, as written before bee1b29.
	saveOpenTabs([]string{legacy.id}, legacy.id)

	for _, dir := range []string{dirA, dirB} {
		m := NewWithPersistence(dir, path)
		if len(m.sessions) != 1 || m.sessions[0].title != "New session" {
			t.Fatalf("tabs from %s = %+v, want the single fresh tab", dir, m.sessions)
		}
		if len(m.sessions[0].messages) != 0 {
			t.Fatalf("fresh tab from %s has %d messages, want 0", dir, len(m.sessions[0].messages))
		}
		m.SaveSessions()
	}

	// A stale state.json saying allProjects (an older build's
	// Tabs Scope "global") changes nothing: the legacy session
	// is still never auto-restored.
	writeAllProjectsFlag(t)
	m := NewWithPersistence(dirA, path)
	defer m.SaveSessions()
	if len(m.sessions) != 1 || m.sessions[0].title != "New session" {
		t.Fatalf("tabs with allProjects = %+v, want the single fresh tab", m.sessions)
	}
	if len(m.sessions[0].messages) != 0 {
		t.Fatalf("fresh tab with allProjects has %d messages, want 0", len(m.sessions[0].messages))
	}

	// The legacy row is still in the store, not deleted.
	st2, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	list, err := ListPersistedSessions(st2)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != legacy.id {
		t.Fatalf("stored sessions = %+v, want the legacy row still there", list)
	}
}

// TestStartupLegacyUntaggedIgnoredBesideTagged: a tagged session
// in A plus an untagged legacy session, both in the old flat
// open-tab record — launching from A restores only A's tagged
// tab, launching from B starts a clean chat.
func TestStartupLegacyUntaggedIgnoredBesideTagged(t *testing.T) {
	isolateConfig(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	tagged := samplePersistSession()
	tagged.title = "In A"
	tagged.dir = dirA
	legacy := samplePersistSession()
	legacy.title = "Legacy chat"
	if err := PersistSession(st, tagged); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, legacy); err != nil {
		t.Fatal(err)
	}
	st.Close()
	saveOpenTabs([]string{tagged.id, legacy.id}, legacy.id)

	mA := NewWithPersistence(dirA, path)
	defer mA.SaveSessions()
	if len(mA.sessions) != 1 || mA.sessions[0].title != "In A" {
		t.Fatalf("tabs from A = %+v, want only In A", mA.sessions)
	}

	mB := NewWithPersistence(dirB, path)
	defer mB.SaveSessions()
	if len(mB.sessions) != 1 || mB.sessions[0].title != "New session" {
		t.Fatalf("tabs from B = %+v, want the single fresh tab", mB.sessions)
	}
	if len(mB.sessions[0].messages) != 0 {
		t.Fatalf("fresh tab from B has %d messages, want 0", len(mB.sessions[0].messages))
	}
}

// TestStartupFreshTabWhenDirectoryHasNoSession: launching from
// a directory with no session starts a clean chat — no
// messages, no resumed session — even though another
// directory's session is stored.
func TestStartupFreshTabWhenDirectoryHasNoSession(t *testing.T) {
	isolateConfig(t)
	dirA := t.TempDir()
	dirC := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "In A"
	a.dir = dirA
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	st.Close()
	saveOpenTabs([]string{a.id}, a.id)

	m := NewWithPersistence(dirC, path)
	defer m.SaveSessions()
	if len(m.sessions) != 1 || m.sessions[0].title != "New session" {
		t.Fatalf("tabs from C = %+v, want the single fresh tab", m.sessions)
	}
	if len(m.sessions[0].messages) != 0 {
		t.Fatalf("fresh tab has %d messages, want 0", len(m.sessions[0].messages))
	}
}

// TestStartupAllProjectsFlagRestoresOnlyCurrentDirectory: a
// stale state.json saying allProjects (an older build's Tabs
// Scope "global") must NOT widen the restore — launching from
// A restores only A's tab, even though the open-tab record
// lists B's too.
func TestStartupAllProjectsFlagRestoresOnlyCurrentDirectory(t *testing.T) {
	isolateConfig(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "In A"
	a.dir = dirA
	b := samplePersistSession()
	b.title = "In B"
	b.dir = dirB
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	st.Close()
	saveOpenTabs([]string{a.id, b.id}, b.id)
	writeAllProjectsFlag(t)

	m := NewWithPersistence(dirA, path)
	defer m.SaveSessions()
	if len(m.sessions) != 1 || m.sessions[0].title != "In A" {
		t.Fatalf("tabs with allProjects = %+v, want only In A", m.sessions)
	}
	if m.active != 0 {
		t.Errorf("active = %d, want 0 (only A's tab restored)", m.active)
	}
}

// TestStartupActiveFallsBackToNewestInDirectory: when the
// recorded active tab belongs to another directory, the
// restored directory's most recently updated tab is active.
func TestStartupActiveFallsBackToNewestInDirectory(t *testing.T) {
	isolateConfig(t)
	dirA := t.TempDir()
	dirB := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	old := samplePersistSession()
	old.title = "Old in A"
	old.dir = dirA
	recent := samplePersistSession()
	recent.title = "Recent in A"
	recent.dir = dirA
	other := samplePersistSession()
	other.title = "In B"
	other.dir = dirB
	if err := PersistSession(st, old); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, recent); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, other); err != nil {
		t.Fatal(err)
	}
	st.Close()
	saveOpenTabs([]string{old.id, recent.id, other.id}, other.id)

	m := NewWithPersistence(dirA, path)
	defer m.SaveSessions()
	if len(m.sessions) != 2 {
		t.Fatalf("tabs from A = %d, want 2", len(m.sessions))
	}
	if m.cur().title != "Recent in A" {
		t.Errorf("active tab = %q, want Recent in A (most recently updated in A)", m.cur().title)
	}
}

// TestCloseOthersStayClosedAfterRestart: right-clicking a tab
// and picking Close Others, then quitting and reopening,
// restores only the tab that was kept.
func TestCloseOthersStayClosedAfterRestart(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.title = "Alpha"
	a.dir = dir
	b := samplePersistSession()
	b.title = "Beta"
	b.dir = dir
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	st.Close()

	m := NewWithPersistence(dir, path)
	if len(m.sessions) != 2 {
		t.Fatalf("got %d tabs, want 2", len(m.sessions))
	}
	m = size120x32(t, m)
	keep := m.sessions[0].id
	// Right-click tab 0 (Alpha); Close Others is menu row 4.
	m = mouse(t, m, tea.MouseMsg{X: 10, Y: 0, Button: tea.MouseButtonRight, Action: tea.MouseActionPress})
	if m.tabMenu == nil {
		t.Fatal("right-click on a tab must open the tab menu")
	}
	m = click(t, m, 12, 5)
	if len(m.sessions) != 1 || m.sessions[0].id != keep {
		t.Fatalf("tabs after Close Others = %+v, want only Alpha", m.sessions)
	}
	m.SaveSessions()

	m2 := NewWithPersistence(dir, path)
	defer m2.SaveSessions()
	if len(m2.sessions) != 1 {
		t.Fatalf("reopened tabs = %d, want 1", len(m2.sessions))
	}
	if m2.sessions[0].title != "Alpha" {
		t.Errorf("reopened tab = %q, want Alpha (the kept tab)", m2.sessions[0].title)
	}
}

// TestRenameSubmitPersistsTitle: renaming a stored session
// updates its row, so the new title survives a restart.
func TestRenameSubmitPersistsTitle(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	a := samplePersistSession()
	a.dir = dir
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	st.Close()

	m := NewWithPersistence(dir, path)
	defer m.SaveSessions()
	if len(m.sessions) != 1 {
		t.Fatalf("got %d tabs, want 1", len(m.sessions))
	}
	m.openRenameDialogFor(0)
	m.renameValue = "Renamed title"
	m.renameSubmit()
	got, err := LoadPersistedSession(m.sessionStore, a.id)
	if err != nil {
		t.Fatal(err)
	}
	if got.title != "Renamed title" || !got.customTitle {
		t.Fatalf("stored title = %q (custom %v), want Renamed title", got.title, got.customTitle)
	}
}

// TestPersistWarnClearsOnSuccess: a failed save warns, and the
// next successful save clears the warning.
func TestPersistWarnClearsOnSuccess(t *testing.T) {
	isolateConfig(t)
	m := New(t.TempDir())
	st := openTestPersistStore(t)
	m.sessionStore = st
	m.append(Message{Role: "user", Body: "hello"})
	// Break the store underneath the model (close it), then save.
	st.Close()
	m.persistSession(m.cur())
	if m.persistWarn == "" {
		t.Fatal("persistWarn is empty after a failed save")
	}
	// A fresh store at the same path saves fine and clears it.
	st2, err := OpenSessionStore(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st2.Close() })
	m.sessionStore = st2
	m.persistSession(m.cur())
	if m.persistWarn != "" {
		t.Errorf("persistWarn = %q after a successful save, want it cleared", m.persistWarn)
	}
}
