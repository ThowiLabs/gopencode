package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// applyTodoCall drives one todowrite call through the agent-event
// path (toolCall then toolResult), like the loop reports it.
func applyTodoCall(t *testing.T, m Model, id, args, result string) Model {
	t.Helper()
	call := openai.ToolCall{ID: id, Type: "function",
		Function: openai.FunctionCall{Name: "todowrite", Arguments: args}}
	for _, ev := range []agentEvent{
		{kind: "toolCall", toolCall: call},
		{kind: "toolResult", toolCall: call, result: result},
	} {
		ev.gen = 3
		ev.sessionID = m.cur().id
		updated, _ := m.Update(agentEventMsg{ev: ev})
		m = updated.(Model)
	}
	return m
}

func todoTestModel(t *testing.T) Model {
	t.Helper()
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "plan it"}, {Role: "assistant", Body: ""}}
	s.running = true
	m.agentGen = map[string]int{s.id: 3}
	m.agentChans = map[string]chan agentEvent{s.id: make(chan agentEvent, 64)}
	return m
}

const todoArgsAllStatuses = `{"todos":[` +
	`{"content":"done thing","status":"completed"},` +
	`{"content":"doing thing","status":"in_progress"},` +
	`{"content":"later thing","status":"pending"},` +
	`{"content":"dropped thing","status":"cancelled"}]}`

// A completed todowrite renders the list as a "# Todos" block in
// the transcript (ocd transcript.rs "todowrite" + util/todo.rs):
// [✓]/[•]/[ ]/[-] markers, in_progress in warning amber, cancelled
// faint with strikethrough, the rest muted.
func TestTodoBlockRendersStatuses(t *testing.T) {
	m := todoTestModel(t)
	m = applyTodoCall(t, m, "call_todo1", todoArgsAllStatuses,
		"Todos updated: 1/4 completed, 1 in progress, 1 pending, 1 cancelled. In progress: \"doing thing\"")
	rows := m.renderMessage(m.cur().messages[len(m.cur().messages)-1], 80, "build")
	plain := stripANSI(strings.Join(rows, "\n"))
	for _, want := range []string{
		"# Todos", "[✓] done thing", "[•] doing thing",
		"[ ] later thing", "[-] dropped thing",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("todo block missing %q:\n%s", want, plain)
		}
	}
	raw := strings.Join(rows, "\n")
	if !strings.Contains(raw, "38;2;245;167;66") { // #F5A742 warning amber
		t.Errorf("in_progress item is not warning amber:\n%q", raw)
	}
	if !strings.Contains(raw, "38;2;79;79;79") { // faint grey
		t.Errorf("cancelled item is not faint:\n%q", raw)
	}
	for _, row := range rows {
		if strings.Contains(stripANSI(row), "dropped thing") && !strings.Contains(row, "[9m") && !strings.Contains(row, ";9m") && !strings.Contains(row, ";9;") {
			t.Errorf("cancelled item is not struck through: %q", row)
		}
		if w := len([]rune(stripANSI(row))); w > 80 {
			t.Errorf("todo row is %d cells wide, want <= 80: %q", w, stripANSI(row))
		}
	}
}

// Each todowrite refreshes the visible list: the newest call's
// block shows the newest list, and clearing or failing shows the
// ocd inline labels instead of a block.
func TestTodoBlockRefreshesAndClears(t *testing.T) {
	m := todoTestModel(t)
	m = applyTodoCall(t, m, "call_todo1",
		`{"todos":[{"content":"first step","status":"in_progress"}]}`,
		"Todos updated: 0/1 completed, 1 in progress. In progress: \"first step\"")
	m = applyTodoCall(t, m, "call_todo2",
		`{"todos":[{"content":"first step","status":"completed"},{"content":"second step","status":"in_progress"}]}`,
		"Todos updated: 1/2 completed, 1 in progress. In progress: \"second step\"")
	lines, _ := m.transcriptLines()
	plain := stripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "[✓] first step") || !strings.Contains(plain, "[•] second step") {
		t.Errorf("refreshed todo block missing:\n%s", plain)
	}
	if strings.Count(plain, "# Todos") != 2 {
		t.Errorf("want one # Todos block per todowrite call:\n%s", plain)
	}
	m = applyTodoCall(t, m, "call_todo3", `{"todos":[]}`, "Todos cleared")
	last := m.cur().messages[len(m.cur().messages)-1]
	if plain := stripANSI(strings.Join(m.renderMessage(last, 80, "build"), "\n")); !strings.Contains(plain, "⚙ Cleared todos") {
		t.Errorf("cleared todowrite = %q, want the Cleared todos row", plain)
	}
	m = applyTodoCall(t, m, "call_todo4", `{"todos":[{"content":"x","status":"bogus"}]}`,
		`error: todowrite: invalid status "bogus" for "x"`)
	last = m.cur().messages[len(m.cur().messages)-1]
	if plain := stripANSI(strings.Join(m.renderMessage(last, 80, "build"), "\n")); !strings.Contains(plain, "⚙ Todo update failed") {
		t.Errorf("failed todowrite = %q, want the Todo update failed row", plain)
	}
}

// The todo list persists with the session: after a save/load round
// trip the block still renders and the session's list is back.
func TestTodoListPersistsWithSession(t *testing.T) {
	st := openTestPersistStore(t)
	s := Session{
		id: NewDurableSessionID(), title: "Todos", model: "fake/auto",
		mode: "build", created: time.Now(),
		messages: []Message{
			{Role: "user", Body: "plan it"},
			{Role: "assistant", toolCalls: []openai.ToolCall{{
				ID: "call_todo1", Type: "function",
				Function: openai.FunctionCall{Name: "todowrite", Arguments: todoArgsAllStatuses},
			}}},
			{Role: "tool", Title: "todowrite", Body: "done thing (+3 more)",
				Detail: "Todos updated: 1/4 completed", toolCallID: "call_todo1"},
		},
	}
	if err := PersistSession(st, s); err != nil {
		t.Fatalf("PersistSession: %v", err)
	}
	got, err := LoadPersistedSession(st, s.id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v", err)
	}
	stored := todosForSession(s.id)
	if len(stored) != 4 || stored[1].Content != "doing thing" || stored[1].Status != "in_progress" {
		t.Errorf("todosForSession after reload = %+v, want the 4-item list", stored)
	}
	m := tempConfigModel(t)
	row := got.messages[len(got.messages)-1]
	plain := stripANSI(strings.Join(m.renderMessage(row, 80, "build"), "\n"))
	if !strings.Contains(plain, "# Todos") || !strings.Contains(plain, "[•] doing thing") {
		t.Errorf("reloaded todowrite row does not render the block:\n%s", plain)
	}
}

// A legacy session — stored before the todo list was persisted,
// with no todo field at all — loads fine, and a session with an
// empty list renders no block.
func TestTodoLegacySessionWithoutFieldLoads(t *testing.T) {
	st := openTestPersistStore(t)
	legacy := Session{
		id: NewDurableSessionID(), title: "Legacy", model: "fake/auto",
		mode: "build", created: time.Now(),
		messages: []Message{
			{Role: "user", Body: "old chat"},
			{Role: "assistant", Body: "old answer"},
			{Role: "footer", Body: "fake/auto"},
		},
	}
	if err := PersistSession(st, legacy); err != nil {
		t.Fatalf("PersistSession: %v", err)
	}
	got, err := LoadPersistedSession(st, legacy.id)
	if err != nil {
		t.Fatalf("LoadPersistedSession legacy: %v", err)
	}
	if len(got.messages) != 3 {
		t.Fatalf("legacy messages = %d, want 3", len(got.messages))
	}
	if stored := todosForSession(legacy.id); len(stored) != 0 {
		t.Errorf("legacy session todos = %+v, want none", stored)
	}
	m := tempConfigModel(t)
	m.sessions = []Session{got}
	m.active = 0
	lines, _ := m.transcriptLines()
	if plain := stripANSI(strings.Join(lines, "\n")); strings.Contains(plain, "# Todos") {
		t.Errorf("legacy session renders a todo block:\n%s", plain)
	}
}
