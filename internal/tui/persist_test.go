package tui

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
	"github.com/ThowiLabs/gopencode/internal/store"
)

func openTestPersistStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := OpenSessionStore(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatalf("OpenSessionStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// samplePersistSession is a session with every message shape the
// adapter must round-trip: user, assistant with tool calls, tool
// with detail + patch + files, footer.
func samplePersistSession() Session {
	return Session{
		id:          NewDurableSessionID(),
		title:       "Persist me",
		customTitle: true,
		model:       "fake/auto",
		mode:        "build",
		created:     time.Now().Add(-time.Hour),
		messages: []Message{
			{Role: "user", Body: "Create index.html on the Desktop"},
			{
				Role: "assistant", Body: "I will write the file.",
				toolCalls: []openai.ToolCall{{
					ID: "call_write1", Type: "function",
					Function: openai.FunctionCall{
						Name:      "write",
						Arguments: `{"path":"index.html"}`,
					},
				}},
			},
			{
				Role: "tool", Title: "write", Body: "index.html",
				Detail: "created", toolCallID: "call_write1",
				Patch: "--- /dev/null\n+++ b/index.html\n",
				Files: []diffFile{{path: "index.html", status: "added", patch: "@@ -0,0 +1 @@\n", additions: 1}},
			},
			{Role: "assistant", Body: "Done — the file is on your Desktop."},
			{Role: "footer", Body: "fake/auto"},
		},
	}
}

func TestPersistRoundTrip(t *testing.T) {
	st := openTestPersistStore(t)
	want := samplePersistSession()
	if err := PersistSession(st, want); err != nil {
		t.Fatalf("PersistSession: %v", err)
	}
	got, err := LoadPersistedSession(st, want.id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v", err)
	}
	if got.id != want.id || got.title != want.title || !got.customTitle ||
		got.model != want.model || got.mode != want.mode {
		t.Fatalf("session mismatch:\n got %+v\nwant %+v", got, want)
	}
	// Timestamps persist at millisecond precision (opencode
	// stores Date.now() ms too), so compare at that precision.
	if got.created.UnixMilli() != want.created.UnixMilli() {
		t.Fatalf("created %v, want %v", got.created, want.created)
	}
	if len(got.messages) != len(want.messages) {
		t.Fatalf("got %d messages, want %d", len(got.messages), len(want.messages))
	}
	for i, wm := range want.messages {
		gm := got.messages[i]
		if gm.Role != wm.Role || gm.Title != wm.Title || gm.Body != wm.Body ||
			gm.Detail != wm.Detail || gm.toolCallID != wm.toolCallID || gm.Patch != wm.Patch {
			t.Fatalf("message %d mismatch:\n got %+v\nwant %+v", i, gm, wm)
		}
		if len(gm.toolCalls) != len(wm.toolCalls) {
			t.Fatalf("message %d: got %d tool calls, want %d", i, len(gm.toolCalls), len(wm.toolCalls))
		}
		for j, tc := range wm.toolCalls {
			if gm.toolCalls[j] != tc {
				t.Fatalf("message %d tool call %d: got %+v, want %+v", i, j, gm.toolCalls[j], tc)
			}
		}
		if len(gm.Files) != len(wm.Files) {
			t.Fatalf("message %d: got %d files, want %d", i, len(gm.Files), len(wm.Files))
		}
		for j, f := range wm.Files {
			if gm.Files[j] != f {
				t.Fatalf("message %d file %d: got %+v, want %+v", i, j, gm.Files[j], f)
			}
		}
	}
	// Runtime-only state does not round-trip.
	if got.draft != "" || got.running || got.scroll != 0 {
		t.Fatalf("runtime state leaked into loaded session: %+v", got)
	}
}

func TestPersistSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	want := samplePersistSession()
	if err := PersistSession(st, want); err != nil {
		t.Fatal(err)
	}
	if err := CloseSessionStore(st); err != nil {
		t.Fatal(err)
	}
	st2, err := OpenSessionStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	got, err := LoadPersistedSession(st2, want.id)
	if err != nil {
		t.Fatal(err)
	}
	if got.id != want.id || len(got.messages) != len(want.messages) {
		t.Fatalf("after reopen: id %q, %d messages", got.id, len(got.messages))
	}
	if got.messages[2].toolCallID != "call_write1" || len(got.messages[1].toolCalls) != 1 {
		t.Fatalf("tool calls lost after reopen: %+v", got.messages)
	}
}

func TestPersistListRenameDelete(t *testing.T) {
	st := openTestPersistStore(t)
	a := samplePersistSession()
	a.title = "Alpha"
	b := samplePersistSession()
	b.title = "Beta"
	if err := PersistSession(st, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := PersistSession(st, b); err != nil {
		t.Fatal(err)
	}
	list, err := ListPersistedSessions(st)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != b.id || list[1].ID != a.id {
		t.Fatalf("list order wrong: %+v", list)
	}
	if list[0].Preview != "Create index.html on the Desktop" {
		t.Fatalf("preview %q", list[0].Preview)
	}
	if err := RenamePersistedSession(st, a.id, "Alpha renamed"); err != nil {
		t.Fatal(err)
	}
	got, err := LoadPersistedSession(st, a.id)
	if err != nil {
		t.Fatal(err)
	}
	if got.title != "Alpha renamed" || !got.customTitle {
		t.Fatalf("after rename: %+v", got)
	}
	if err := DeletePersistedSession(st, b.id); err != nil {
		t.Fatal(err)
	}
	list, err = ListPersistedSessions(st)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != a.id {
		t.Fatalf("after delete: %+v", list)
	}
}

func TestPersistSkipsLegacyIDs(t *testing.T) {
	st := openTestPersistStore(t)
	// The old in-memory ids ("s1", "s2", …) have no durable
	// identity: persisting one must be a silent no-op, not an
	// error and not a row.
	s := Session{id: "s1", title: "New session", model: "x", mode: "build", created: time.Now()}
	if err := PersistSession(st, s); err != nil {
		t.Fatalf("PersistSession(s1): %v", err)
	}
	list, err := ListPersistedSessions(st)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("legacy session was stored: %+v", list)
	}
	// Nil store is a no-op everywhere.
	if err := PersistSession(nil, samplePersistSession()); err != nil {
		t.Fatalf("PersistSession(nil): %v", err)
	}
	if err := RenamePersistedSession(nil, "ses_x", "y"); err != nil {
		t.Fatalf("RenamePersistedSession(nil): %v", err)
	}
	if _, err := ListPersistedSessions(nil); err != nil {
		t.Fatalf("ListPersistedSessions(nil): %v", err)
	}
}

func TestDefaultSessionsDBPath(t *testing.T) {
	p := DefaultSessionsDBPath()
	if p == "" {
		t.Skip("no config dir in this environment")
	}
	if filepath.Base(p) != "sessions.db" {
		t.Fatalf("path %q should end in sessions.db", p)
	}
}
