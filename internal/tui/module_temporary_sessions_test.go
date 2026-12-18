package tui

// Tests for the current client-session policy (persist.go):
// sessions created for an MCP client are temporary and separate
// from human sessions. They never reach sessions.db or
// openTabs, /sessions and restore show human sessions only,
// pre-policy client rows are hidden rather than deleted, and
// one client identity may hold at most 10 open tabs. Fake model
// server only; no real model, key or account.

import (
	"context"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func TestTemporaryClientSessionsNotPersistedOrListed(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	m.sessionStore = openTestPersistStore(t)

	// The human session is durable and registered as open.
	m.sessions[0].id = NewDurableSessionID()
	m.sessions[0].title = "Human work"
	m.sessions[0].customTitle = true
	m.sessions[0].messages = []Message{{Role: "user", Body: "human prompt"}}
	humanID := m.sessions[0].id
	m.persistSession(&m.sessions[0])
	m.persistOpenTabs()

	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	client := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}

	def, err := hostCall(t, pump, &m, "ensure temporary default", func() (module.SessionInfo, error) {
		return host.EnsureClient(ctx, client)
	})
	if err != nil {
		t.Fatal(err)
	}
	extra, err := hostCall(t, pump, &m, "open temporary extra", func() (module.SessionInfo, error) {
		return host.OpenSession(ctx, client, "Scratch")
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.sessionByID(def.ID); got == nil || !got.clientOwned || !got.isTemporaryClientSession() || got.title != "ChatGPT" {
		t.Fatalf("default client session = %+v, want temporary client-owned ChatGPT tab", got)
	}
	if got := m.sessionByID(extra.ID); got == nil || got.title != "Scratch" {
		t.Fatalf("extra client session = %+v, want given title kept", got)
	}
	if shouldGenerateTitle(m.sessionByID(def.ID)) {
		t.Fatal("temporary client session is eligible for model title generation")
	}

	handle, err := hostCall(t, pump, &m, "task in temporary default", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: client, Prompt: "temporary work"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if handle.SessionID != def.ID {
		t.Fatalf("task session = %q, want default %q", handle.SessionID, def.ID)
	}
	m = pump.pumpUntil(t, m, "temporary task done", func(Model) bool {
		st, ok := host.TaskStatus(handle.ID)
		return ok && st.Terminal()
	})
	if st, _ := host.TaskStatus(handle.ID); st.State != module.TaskDone {
		t.Fatalf("temporary task = %+v, want done", st)
	}
	if got := m.sessionByID(def.ID); got.title != "ChatGPT" {
		t.Fatalf("temporary title = %q, want client name (no generated title)", got.title)
	}

	// Quit-time persistence paths must still write only the
	// human session and only its open-tab record.
	m.persistAllSessions()
	m.persistOpenTabs()
	stored, err := ListPersistedSessions(m.sessionStore)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].ID != humanID {
		t.Fatalf("stored sessions = %+v, want only human %q", stored, humanID)
	}
	tabs, active, present := loadOpenTabsFor(m.cwd)
	if !present || len(tabs) != 1 || tabs[0] != humanID || active != humanID {
		t.Fatalf("openTabs = %v active %q present %v, want only human", tabs, active, present)
	}
	entries := m.sessionListEntries("")
	if len(entries) != 1 || entries[0].id != humanID {
		t.Fatalf("/sessions entries = %+v, want only human", entries)
	}

	// Closing temporary tabs discards them: no recently-closed
	// copy, no store row, and the cap slot is freed by unbind.
	for _, id := range []string{extra.ID, def.ID} {
		if _, err := hostCall(t, pump, &m, "close temporary", func() (module.SessionInfo, error) {
			return host.CloseSession(ctx, client, id)
		}); err != nil {
			t.Fatal(err)
		}
		if m.sessionByID(id) != nil {
			t.Fatalf("temporary session %q still open after close", id)
		}
		for _, closed := range m.closed {
			if closed.id == id {
				t.Fatalf("temporary session %q joined recently-closed", id)
			}
		}
		if _, err := LoadPersistedSession(m.sessionStore, id); err == nil {
			t.Fatalf("temporary session %q reached the store", id)
		}
	}
	if got := len(m.clientOpenSessions(client.ID)); got != 0 {
		t.Fatalf("client open sessions after closes = %d, want 0", got)
	}
}

func TestClientSessionCapPerIdentity(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	client := module.ClientInfo{ID: "client-a", Name: "ChatGPT", Kind: "mcp"}
	other := module.ClientInfo{ID: "client-b", Name: "Claude", Kind: "mcp"}

	def, err := m.ensureClientSession(client)
	if err != nil {
		t.Fatal(err)
	}
	var extras []*Session
	for i := 1; i < maxClientSessionsPerClient; i++ {
		s, err := m.openClientSession(client, "")
		if err != nil {
			t.Fatalf("open %d: %v", i+1, err)
		}
		extras = append(extras, s)
	}
	if got := len(m.clientOpenSessions(client.ID)); got != maxClientSessionsPerClient {
		t.Fatalf("open client sessions = %d, want cap %d", got, maxClientSessionsPerClient)
	}
	if _, err := m.openClientSession(client, "one too many"); err == nil ||
		!strings.Contains(err.Error(), "session limit reached") ||
		!strings.Contains(err.Error(), "reuse an existing session or close one") {
		t.Fatalf("11th open error = %v, want clear cap error", err)
	}

	// The cap is per identity: another client can still open.
	if _, err := m.ensureClientSession(other); err != nil {
		t.Fatalf("other client ensure at first client's cap: %v", err)
	}

	// Ensure at the cap reuses an owned tab as default instead
	// of creating an eleventh.
	delete(m.moduleHost.clientDefault, client.ID)
	ensured, err := m.ensureClientSession(client)
	if err != nil {
		t.Fatal(err)
	}
	if ensured.id != def.id {
		t.Fatalf("ensure at cap = %q, want existing first owned tab %q", ensured.id, def.id)
	}
	if got := len(m.clientOpenSessions(client.ID)); got != maxClientSessionsPerClient {
		t.Fatalf("open client sessions after ensure at cap = %d, want %d", got, maxClientSessionsPerClient)
	}

	// Closing one frees a slot.
	if _, _, err := m.closeClientSession(client, extras[0].id); err != nil {
		t.Fatal(err)
	}
	if got := len(m.clientOpenSessions(client.ID)); got != maxClientSessionsPerClient-1 {
		t.Fatalf("open client sessions after close = %d, want %d", got, maxClientSessionsPerClient-1)
	}
	if _, err := m.openClientSession(client, "replacement"); err != nil {
		t.Fatalf("open after closing one: %v", err)
	}
}

func TestLegacyClientRowsHiddenNotDeletedOnRestoreAndList(t *testing.T) {
	isolateConfig(t)
	launch := t.TempDir()
	path := launch + "/sessions.db"
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}

	human := samplePersistSession()
	human.title = "Human session"
	human.dir = launch
	legacy := samplePersistSession()
	legacy.title = "Legacy human session"
	legacy.dir = ""
	clientRow := samplePersistSession()
	clientRow.title = "ChatGPT"
	clientRow.dir = launch
	clientRow.clientOwned = true
	clientRow.OriginClient = "ChatGPT"
	clientRow.OriginReported = "ChatGPT"
	clientRow.OriginKind = "mcp"

	for _, s := range []Session{human, legacy} {
		if err := PersistSession(st, s); err != nil {
			t.Fatal(err)
		}
	}
	// Seed the pre-policy client row directly: PersistSession
	// rightly refuses it under the current policy, but the
	// store shape still holds such rows from before.
	row, msgs := sessionToRows(clientRow)
	if err := st.SaveSession(row, msgs); err != nil {
		t.Fatal(err)
	}
	if err := CloseSessionStore(st); err != nil {
		t.Fatal(err)
	}

	// Even an old openTabs record naming the client tab (and
	// making it active) must not restore it.
	saveOpenTabsForDir(launch, []string{human.id, clientRow.id}, clientRow.id)
	m := NewWithPersistence(launch, path)
	if len(m.sessions) != 1 || m.sessions[0].id != human.id {
		t.Fatalf("restored tabs = %+v, want only human", m.sessions)
	}
	entries := m.sessionListEntries("")
	entryIDs := map[string]bool{}
	for _, e := range entries {
		entryIDs[e.id] = true
	}
	if !entryIDs[human.id] || !entryIDs[legacy.id] || entryIDs[clientRow.id] || len(entries) != 2 {
		t.Fatalf("/sessions entries = %+v, want human + origin-less legacy only", entries)
	}
	if m.openStoredSession(clientRow.id) {
		t.Fatal("pre-policy client row opened from /sessions path")
	}
	if len(m.sessions) != 1 || m.sessions[0].id != human.id {
		t.Fatalf("tabs after refused client open = %+v, want only human", m.sessions)
	}

	// Hidden is not deleted: the raw store still holds the row.
	raw, err := ListPersistedSessions(m.sessionStore)
	if err != nil {
		t.Fatal(err)
	}
	foundClient := false
	for _, sum := range raw {
		if sum.ID == clientRow.id {
			foundClient = true
		}
	}
	if !foundClient {
		t.Fatal("pre-policy client row was deleted instead of hidden")
	}
	if err := CloseSessionStore(m.sessionStore); err != nil {
		t.Fatal(err)
	}
	m.sessionStore = nil

	// Without an openTabs record, the restore-all branch applies
	// the same filter.
	isolateConfig(t)
	m2 := NewWithPersistence(launch, path)
	if len(m2.sessions) != 1 || m2.sessions[0].id != human.id {
		t.Fatalf("restore-all tabs = %+v, want only human", m2.sessions)
	}
	if err := CloseSessionStore(m2.sessionStore); err != nil {
		t.Fatal(err)
	}
}
