package store

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestNewSessionIDShape(t *testing.T) {
	// opencode's shape: "ses_" + 26 chars (12 hex + 14 base62).
	re := regexp.MustCompile(`^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := NewSessionID()
		if !re.MatchString(id) {
			t.Fatalf("NewSessionID %q does not match ses_ + 12 hex + 14 base62", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
	// Newer ids sort before older ones (descending identifiers).
	a := NewSessionID()
	time.Sleep(2 * time.Millisecond)
	b := NewSessionID()
	if !(b < a) {
		t.Fatalf("newer id %q should sort before older %q", b, a)
	}
}

func TestCreateSaveLoadRoundTrip(t *testing.T) {
	st := openTestStore(t)
	row, err := st.CreateSession(SessionRow{
		Title: "My session", Model: "fake/auto", Mode: "build",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if !strings.HasPrefix(row.ID, "ses_") {
		t.Fatalf("id %q has no ses_ prefix", row.ID)
	}
	msgs := []MessageRow{
		{Role: "user", Body: "Explain this repo in one paragraph"},
		{
			Role: "assistant", Body: "It is a pure-Go TUI.",
			ToolCalls: []ToolCall{{
				ID: "call_1", Type: "function",
				Function: FunctionCall{Name: "read", Arguments: `{"path":"README.md"}`},
			}},
		},
		{
			Role: "tool", Title: "read", Body: "README.md",
			Detail: "42 lines", ToolCallID: "call_1",
			Patch: "--- a/README.md\n+++ b/README.md\n",
			Files: []DiffFile{{Path: "README.md", Status: "modified", Patch: "@@ -1 +1 @@\n", Additions: 1}},
		},
		{Role: "assistant", Body: "Done."},
		{Role: "footer", Body: "fake/auto"},
	}
	if err := st.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	got, gotMsgs, err := st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got.ID != row.ID || got.Title != "My session" || got.Model != "fake/auto" || got.Mode != "build" {
		t.Fatalf("loaded session mismatch: %+v", got)
	}
	if got.Created.IsZero() || got.Updated.IsZero() {
		t.Fatalf("timestamps not set: %+v", got)
	}
	if len(gotMsgs) != len(msgs) {
		t.Fatalf("got %d messages, want %d", len(gotMsgs), len(msgs))
	}
	for i, want := range msgs {
		g := gotMsgs[i]
		if g.Role != want.Role || g.Title != want.Title || g.Body != want.Body ||
			g.Detail != want.Detail || g.ToolCallID != want.ToolCallID || g.Patch != want.Patch {
			t.Fatalf("message %d mismatch:\n got %+v\nwant %+v", i, g, want)
		}
		if len(g.ToolCalls) != len(want.ToolCalls) {
			t.Fatalf("message %d: got %d tool calls, want %d", i, len(g.ToolCalls), len(want.ToolCalls))
		}
		for j, tc := range want.ToolCalls {
			if g.ToolCalls[j] != tc {
				t.Fatalf("message %d tool call %d: got %+v, want %+v", i, j, g.ToolCalls[j], tc)
			}
		}
		if len(g.Files) != len(want.Files) {
			t.Fatalf("message %d: got %d files, want %d", i, len(g.Files), len(want.Files))
		}
		for j, f := range want.Files {
			if g.Files[j] != f {
				t.Fatalf("message %d file %d: got %+v, want %+v", i, j, g.Files[j], f)
			}
		}
	}
}

func TestIDsSurviveReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	row, err := st.CreateSession(SessionRow{Title: "Keep me"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := st.SaveSession(row, []MessageRow{{Role: "user", Body: "hi"}}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Reopen the same file: the id must still load.
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer st2.Close()
	got, msgs, err := st2.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession after reopen: %v", err)
	}
	if got.ID != row.ID || got.Title != "Keep me" {
		t.Fatalf("reloaded mismatch: %+v", got)
	}
	if len(msgs) != 1 || msgs[0].Body != "hi" {
		t.Fatalf("reloaded messages mismatch: %+v", msgs)
	}
}

func TestListOrderedByUpdated(t *testing.T) {
	st := openTestStore(t)
	a, _ := st.CreateSession(SessionRow{Title: "A"})
	b, _ := st.CreateSession(SessionRow{Title: "B"})
	c, _ := st.CreateSession(SessionRow{Title: "C"})
	// Save in an order that shuffles updated: B last, so B first.
	if err := st.SaveSession(a, []MessageRow{{Role: "user", Body: "first message of A"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := st.SaveSession(c, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := st.SaveSession(b, []MessageRow{
		{Role: "user", Body: "hello from B\nsecond line"},
		{Role: "assistant", Body: "reply"},
	}); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("got %d sessions, want 3", len(list))
	}
	if list[0].ID != b.ID || list[1].ID != c.ID || list[2].ID != a.ID {
		t.Fatalf("order wrong: %q %q %q", list[0].Title, list[1].Title, list[2].Title)
	}
	if list[0].MessageCount != 2 {
		t.Fatalf("B message count %d, want 2", list[0].MessageCount)
	}
	if list[0].Preview != "hello from B" {
		t.Fatalf("B preview %q, want first line of first user message", list[0].Preview)
	}
	if list[2].Preview != "first message of A" {
		t.Fatalf("A preview %q", list[2].Preview)
	}
	if list[1].Preview != "" {
		t.Fatalf("C preview %q, want empty (no messages)", list[1].Preview)
	}
}

func TestRenameAndDelete(t *testing.T) {
	st := openTestStore(t)
	row, _ := st.CreateSession(SessionRow{Title: "New session"})
	if err := st.RenameSession(row.ID, "Renamed"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	got, _, err := st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got.Title != "Renamed" || !got.CustomTitle {
		t.Fatalf("after rename: %+v", got)
	}
	if err := st.DeleteSession(row.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, _, err := st.LoadSession(row.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LoadSession after delete: err %v, want ErrNotFound", err)
	}
	if err := st.DeleteSession(row.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteSession: err %v, want ErrNotFound", err)
	}
	if err := st.RenameSession(row.ID, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RenameSession missing: err %v, want ErrNotFound", err)
	}
	list, err := st.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("list after delete: %d sessions", len(list))
	}
}

func TestSaveReplacesMessages(t *testing.T) {
	st := openTestStore(t)
	row, _ := st.CreateSession(SessionRow{Title: "T"})
	if err := st.SaveSession(row, []MessageRow{
		{Role: "user", Body: "one"},
		{Role: "user", Body: "two"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSession(row, []MessageRow{{Role: "user", Body: "only"}}); err != nil {
		t.Fatal(err)
	}
	_, msgs, err := st.LoadSession(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Body != "only" {
		t.Fatalf("after re-save: %+v", msgs)
	}
}

func TestImagesRoundTripAndOldSchemaMigration(t *testing.T) {
	st := openTestStore(t)
	row, err := st.CreateSession(SessionRow{
		Title: "vision", Model: "fake/auto", Mode: "build",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	msgs := []MessageRow{{
		Role: "user",
		Body: "look [Image 1]",
		Images: []StoredImage{{
			Name: "shot.png", Path: "/work/shot.png", MIME: "image/png",
			Data: "iVBORw0KGgo=", Width: 320, Height: 240, Bytes: 1234,
		}},
	}}
	if err := st.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	_, loaded, err := st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if len(loaded) != 1 || len(loaded[0].Images) != 1 || loaded[0].Images[0].Data != "iVBORw0KGgo=" ||
		loaded[0].Images[0].Width != 320 || loaded[0].Images[0].Name != "shot.png" {
		t.Fatalf("loaded = %+v, want the image row back", loaded)
	}
	// A database from before the images column existed (drop
	// it, reopen): Open must add the column back and old
	// messages must keep loading with no images.
	if _, err := st.db.Exec(`ALTER TABLE session_messages DROP COLUMN images`); err != nil {
		t.Fatalf("drop images column: %v", err)
	}
	st.Close()
	// Reopen the SAME file: the column must be re-added.
	st3, err := Open(st.path)
	if err != nil {
		t.Fatalf("Open migrated database: %v", err)
	}
	defer st3.Close()
	_, loaded, err = st3.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession after migration: %v", err)
	}
	if len(loaded) != 1 || len(loaded[0].Images) != 0 {
		t.Fatalf("loaded after migration = %+v, want the message back with no images", loaded)
	}
	if err := st3.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession after migration: %v", err)
	}
	_, loaded, err = st3.LoadSession(row.ID)
	if err != nil || len(loaded) != 1 || len(loaded[0].Images) != 1 {
		t.Fatalf("loaded = %+v, err = %v, want the image back after re-save", loaded, err)
	}
}

func TestDirectoryRoundTripAndOldSchemaMigration(t *testing.T) {
	st := openTestStore(t)
	row, err := st.CreateSession(SessionRow{
		Title: "in dir A", Model: "fake/auto", Mode: "build", Directory: "/work/projA",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	msgs := []MessageRow{{Role: "user", Body: "hi from A"}}
	if err := st.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	got, _, err := st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got.Directory != "/work/projA" {
		t.Fatalf("loaded directory = %q, want /work/projA", got.Directory)
	}
	list, err := st.ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 1 || list[0].Directory != "/work/projA" {
		t.Fatalf("listed = %+v, want one session in /work/projA", list)
	}
	// A re-save from another directory re-tags the session.
	row.Directory = "/work/projB"
	if err := st.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	got, _, err = st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got.Directory != "/work/projB" {
		t.Fatalf("loaded directory after re-save = %q, want /work/projB", got.Directory)
	}
	// A database from before the directory column existed
	// (drop it, reopen): Open must add the column back and
	// old sessions must keep loading with no directory.
	if _, err := st.db.Exec(`ALTER TABLE sessions DROP COLUMN directory`); err != nil {
		t.Fatalf("drop directory column: %v", err)
	}
	st.Close()
	st2, err := Open(st.path)
	if err != nil {
		t.Fatalf("Open migrated database: %v", err)
	}
	defer st2.Close()
	got, _, err = st2.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession after migration: %v", err)
	}
	if got.Directory != "" {
		t.Fatalf("loaded directory after migration = %q, want empty", got.Directory)
	}
}

func TestOpenEmptyPath(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatal("Open(\"\") should fail")
	}
}

func TestSaveEmptyID(t *testing.T) {
	st := openTestStore(t)
	if err := st.SaveSession(SessionRow{}, nil); err == nil {
		t.Fatal("SaveSession with empty id should fail")
	}
}

func TestTodosRoundTripAndOldSchemaMigration(t *testing.T) {
	st := openTestStore(t)
	row, err := st.CreateSession(SessionRow{
		Title: "planned", Model: "fake/auto", Mode: "build",
		Todos: []Todo{
			{Content: "done thing", Status: "completed"},
			{Content: "doing thing", Status: "in_progress"},
		},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	msgs := []MessageRow{{Role: "user", Body: "plan it"}}
	if err := st.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	got, _, err := st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if len(got.Todos) != 2 || got.Todos[1].Content != "doing thing" || got.Todos[1].Status != "in_progress" {
		t.Fatalf("loaded todos = %+v, want the 2-item list", got.Todos)
	}
	// A database from before the todos column existed (drop it,
	// reopen): Open must add the column back and old sessions
	// must keep loading with no list recorded.
	if _, err := st.db.Exec(`ALTER TABLE sessions DROP COLUMN todos`); err != nil {
		t.Fatalf("drop todos column: %v", err)
	}
	st.Close()
	st2, err := Open(st.path)
	if err != nil {
		t.Fatalf("Open migrated database: %v", err)
	}
	defer st2.Close()
	got, _, err = st2.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession after migration: %v", err)
	}
	if len(got.Todos) != 0 {
		t.Fatalf("loaded todos after migration = %+v, want none", got.Todos)
	}
	if err := st2.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession after migration: %v", err)
	}
	got, _, err = st2.LoadSession(row.ID)
	if err != nil || len(got.Todos) != 2 {
		t.Fatalf("loaded = %+v, err = %v, want the list back after re-save", got.Todos, err)
	}
}

func TestOriginRoundTripAndOldSchemaMigration(t *testing.T) {
	st := openTestStore(t)
	origin := Origin{Kind: "mcp", Client: "ChatGPT"}
	row, err := st.CreateSession(SessionRow{
		Title: "ChatGPT", Model: "fake/auto", Mode: "build", Origin: origin,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	msgs := []MessageRow{
		{Role: "user", Body: "from the client", Origin: origin},
		{Role: "user", Body: "from the local user"},
		{Role: "system", Body: "ChatGPT cancelled the task.", Origin: origin},
	}
	if err := st.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	got, loaded, err := st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got.Origin != origin {
		t.Fatalf("loaded session origin = %+v, want %+v", got.Origin, origin)
	}
	if len(loaded) != 3 || loaded[0].Origin != origin || loaded[1].Origin != (Origin{}) || loaded[2].Origin != origin {
		t.Fatalf("loaded message origins = %+v, want client/local/client", loaded)
	}
	list, err := st.ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 1 || list[0].Origin != origin {
		t.Fatalf("listed = %+v, want one session with the origin", list)
	}
	// A malformed origin value degrades to local, never to a
	// failed load: the marker is display-only.
	if _, err := st.db.Exec(`UPDATE sessions SET origin = 'not json' WHERE id = ?`, row.ID); err != nil {
		t.Fatalf("corrupt origin: %v", err)
	}
	got, _, err = st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession with malformed origin: %v", err)
	}
	if got.Origin != (Origin{}) {
		t.Fatalf("malformed origin loaded as %+v, want local", got.Origin)
	}
	// A database from before the origin columns existed (drop
	// both, reopen): Open must add them back and the legacy
	// session/messages must load intact, as local.
	if _, err := st.db.Exec(`ALTER TABLE sessions DROP COLUMN origin`); err != nil {
		t.Fatalf("drop sessions origin column: %v", err)
	}
	if _, err := st.db.Exec(`ALTER TABLE session_messages DROP COLUMN origin`); err != nil {
		t.Fatalf("drop messages origin column: %v", err)
	}
	st.Close()
	st2, err := Open(st.path)
	if err != nil {
		t.Fatalf("Open migrated database: %v", err)
	}
	defer st2.Close()
	got, loaded, err = st2.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession after migration: %v", err)
	}
	if got.Origin != (Origin{}) || len(loaded) != 3 || loaded[0].Body != "from the client" {
		t.Fatalf("legacy session after migration = %+v / %+v, want intact and local", got, loaded)
	}
	for _, m := range loaded {
		if m.Origin != (Origin{}) {
			t.Fatalf("legacy message origin = %+v, want local", m.Origin)
		}
	}
	// And a re-save records the origin again.
	if err := st2.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession after migration: %v", err)
	}
	got, loaded, err = st2.LoadSession(row.ID)
	if err != nil || got.Origin != origin || len(loaded) != 3 || loaded[0].Origin != origin {
		t.Fatalf("after re-save = %+v / %+v, err = %v, want the origin back", got.Origin, loaded, err)
	}
}

func TestGoalRoundTripAndOldSchemaMigration(t *testing.T) {
	st := openTestStore(t)
	goal := &Goal{
		Text: "adapt the template", Status: "paused", Budget: 200,
		RoundsUsed: 12, Continuations: 2, Summary: "", BlockReason: "waiting",
	}
	row, err := st.CreateSession(SessionRow{
		Title: "Mission", Model: "fake/test", Mode: "build", Goal: goal,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	msgs := []MessageRow{{Role: "user", Body: "go"}}
	if err := st.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	got, _, err := st.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got.Goal == nil || got.Goal.Text != goal.Text || got.Goal.RoundsUsed != 12 || got.Goal.BlockReason != "waiting" {
		t.Fatalf("loaded goal = %+v, want the mission back", got.Goal)
	}
	// A database from before the goal column existed (drop it,
	// reopen): Open must add the column back and old sessions
	// must keep loading with no mission recorded.
	if _, err := st.db.Exec(`ALTER TABLE sessions DROP COLUMN goal`); err != nil {
		t.Fatalf("drop goal column: %v", err)
	}
	st.Close()
	st2, err := Open(st.path)
	if err != nil {
		t.Fatalf("Open migrated database: %v", err)
	}
	defer st2.Close()
	got, _, err = st2.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("LoadSession after migration: %v", err)
	}
	if got.Goal != nil {
		t.Fatalf("loaded goal after migration = %+v, want none", got.Goal)
	}
	if err := st2.SaveSession(row, msgs); err != nil {
		t.Fatalf("SaveSession after migration: %v", err)
	}
	got, _, err = st2.LoadSession(row.ID)
	if err != nil || got.Goal == nil || got.Goal.Text != goal.Text {
		t.Fatalf("after re-save = %+v, err = %v, want the mission back", got.Goal, err)
	}
}
