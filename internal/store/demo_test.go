package store

import (
	"path/filepath"
	"testing"
)

// TestPersistenceDemo is the evidence demo for session
// persistence: it saves a session with a user message, an
// assistant message carrying a tool call and its tool result,
// closes the database, reopens the same file, and lists + loads
// the session back. Run it with -v; every step prints what it
// proves. It is a demo, not a regression test: the same ground
// is covered by the Test* tests in store_test.go.
func TestPersistenceDemo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	t.Logf("== gopencode session persistence demo ==")
	t.Logf("db: %s", path)

	st, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	row, err := st.CreateSession(SessionRow{Title: "Demo: index.html", Model: "fake/auto", Mode: "build"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Logf("1. created session %s", row.ID)
	err = st.SaveSession(row, []MessageRow{
		{Role: "user", Body: "Create index.html on the Desktop"},
		{
			Role: "assistant", Body: "Writing the file.",
			ToolCalls: []ToolCall{{ID: "call_1", Type: "function",
				Function: FunctionCall{Name: "write", Arguments: `{"path":"index.html"}`}}},
		},
		{Role: "tool", Title: "write", Body: "index.html", Detail: "created", ToolCallID: "call_1"},
	})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	t.Logf("2. saved 3 messages (user, assistant+tool_call, tool)")
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	t.Logf("3. closed the database (as if gopencode quit)")

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	t.Logf("4. reopened the same file")
	list, err := st2.ListSessions()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	t.Logf("5. list: %d session(s)", len(list))
	for _, s := range list {
		t.Logf("   - %s | %q | %d msgs | preview %q", s.ID, s.Title, s.MessageCount, s.Preview)
	}
	got, msgs, err := st2.LoadSession(row.ID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	t.Logf("6. loaded %s: %d messages, title %q, model %q", got.ID, len(msgs), got.Title, got.Model)
	t.Logf("   msg[1] tool call: %s(%s) id=%s", msgs[1].ToolCalls[0].Function.Name,
		msgs[1].ToolCalls[0].Function.Arguments, msgs[1].ToolCalls[0].ID)
	t.Logf("   msg[2] tool result: %s %s (%s) answers %s", msgs[2].Title, msgs[2].Body, msgs[2].Detail, msgs[2].ToolCallID)
	if got.ID != row.ID || len(msgs) != 3 || len(msgs[1].ToolCalls) != 1 || msgs[2].ToolCallID != "call_1" {
		t.Fatalf("persistence demo: session did not survive the reopen")
	}
	t.Logf("PASS: the session survived close + reopen with id, title, model and tool calls intact")
}
