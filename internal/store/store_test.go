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
