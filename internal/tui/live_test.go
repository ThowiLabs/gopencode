package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- live thinking ----------------------------------------------------------

// TestLiveThinkingMessageAccumulatesAndCollapses: reasoning deltas
// append to one thinking message of the round (the strip shows
// "Thinking…" while they arrive), text still lands in the
// assistant message, and at turn end the thinking block
// collapses to its header — without ever entering the history
// the next turn sends.
func TestLiveThinkingMessageAccumulatesAndCollapses(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Crea una landing"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	ev := func(kind, text string) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, text: text}
	}
	m.handleAgentEvent(ev("reasoning", "Voy a crear "))
	m.handleAgentEvent(ev("reasoning", "una landing page."))
	s = m.cur()
	var thinking *Message
	for i := range s.messages {
		if s.messages[i].Role == "thinking" {
			thinking = &s.messages[i]
		}
	}
	if thinking == nil {
		t.Fatal("no thinking message after the reasoning events")
	}
	if thinking.Body != "Voy a crear una landing page." {
		t.Errorf("thinking body = %q, want the accumulated reasoning", thinking.Body)
	}
	if !thinking.expanded {
		t.Error("thinking message is collapsed while the turn is still running")
	}
	if s.busyPhase != "thinking" {
		t.Errorf("busyPhase = %q, want thinking", s.busyPhase)
	}
	m.handleAgentEvent(ev("delta", "Listo."))
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "done", text: "Listo."})
	s = m.cur()
	for i := range s.messages {
		if s.messages[i].Role == "thinking" {
			if s.messages[i].expanded {
				t.Error("thinking message is still expanded after the turn ended")
			}
			if s.messages[i].Body != "Voy a crear una landing page." {
				t.Errorf("thinking body after done = %q, want the reasoning kept", s.messages[i].Body)
			}
		}
	}
	for _, msg := range m.agentHistory(s) {
		if strings.Contains(msg.Content, "landing page.") {
			t.Errorf("history carries the reasoning text in a %q message, want it only as replay state", msg.Role)
		}
	}
}

// --- thinking order (text before reasoning) ------------------------------

// indexOfRole returns the position of the first message with the
// given role at or after start, or -1.
func indexOfRole(s *Session, role string, start int) int {
	for i := start; i < len(s.messages); i++ {
		if s.messages[i].Role == role {
			return i
		}
	}
	return -1
}

// lastIndexOfRole returns the position of the last message with
// the given role, or -1.
func lastIndexOfRole(s *Session, role string) int {
	for i := len(s.messages) - 1; i >= 0; i-- {
		if s.messages[i].Role == role {
			return i
		}
	}
	return -1
}

// countRoleIn counts the messages with the given role.
func countRoleIn(s *Session, role string) int {
	n := 0
	for i := range s.messages {
		if s.messages[i].Role == role {
			n++
		}
	}
	return n
}

// TestThinkingInsertedBeforeAnswerWhenTextComesFirst: the
// thinking-order bug (screenshot 377) — a provider that streams
// text before reasoning (CommandCode alpha, deepseek-v4-flash):
// the answer must not render above the thinking. The thinking
// goes immediately BEFORE the streaming assistant message, the
// later reasoning deltas append to it, and the first text after
// the reasoning ends its duration.
func TestThinkingInsertedBeforeAnswerWhenTextComesFirst(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Hola"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	ev := func(kind, text string) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, text: text}
	}
	m.handleAgentEvent(ev("delta", "¡Hola! "))
	m.handleAgentEvent(ev("reasoning", "The user asks what I can do. "))
	m.handleAgentEvent(ev("reasoning", "Simple answer."))
	s = m.cur()
	th := indexOfRole(s, "thinking", 0)
	asst := indexOfRole(s, "assistant", 0)
	if th < 0 {
		t.Fatal("no thinking message after the reasoning events")
	}
	if th > asst {
		t.Errorf("thinking at %d, assistant at %d: the thinking renders BELOW the answer", th, asst)
	}
	if s.messages[th].Body != "The user asks what I can do. Simple answer." {
		t.Errorf("thinking body = %q, want the accumulated reasoning", s.messages[th].Body)
	}
	if s.messages[asst].Body != "¡Hola! " {
		t.Errorf("assistant body = %q, want the text that arrived first", s.messages[asst].Body)
	}
	if n := countRoleIn(s, "thinking"); n != 1 {
		t.Errorf("thinking messages = %d, want 1 (later deltas append to the same one)", n)
	}
	m.handleAgentEvent(ev("delta", "¿En qué puedo ayudarte?"))
	s = m.cur()
	if s.messages[th].thinkEnded.IsZero() {
		t.Error("thinking has no end time after text arrived following the reasoning")
	}
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "done", text: ""})
	s = m.cur()
	if indexOfRole(s, "thinking", 0) > indexOfRole(s, "assistant", 0) {
		t.Error("thinking is still below the answer after the turn ended")
	}
	if s.messages[indexOfRole(s, "thinking", 0)].expanded {
		t.Error("thinking message is still expanded after the turn ended")
	}
}

// TestThinkingInsertedBeforeEmptyAssistantWhenReasoningComesFirst:
// the normal case (reasoning before any text): the thinking
// still goes before the round's assistant message — before the
// empty placeholder, which renders nothing — so the transcript
// order is the same as before the fix.
func TestThinkingInsertedBeforeEmptyAssistantWhenReasoningComesFirst(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Crea una landing"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	ev := func(kind, text string) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, text: text}
	}
	m.handleAgentEvent(ev("reasoning", "Voy a crear una landing page."))
	m.handleAgentEvent(ev("delta", "Listo."))
	s = m.cur()
	th := indexOfRole(s, "thinking", 0)
	asst := indexOfRole(s, "assistant", 0)
	if th < 0 || th > asst {
		t.Errorf("thinking at %d, assistant at %d: want the thinking before the answer", th, asst)
	}
	if s.messages[asst].Body != "Listo." {
		t.Errorf("assistant body = %q, want the answer text", s.messages[asst].Body)
	}
}

// TestReasoningAfterToolRowStartsNewThinkingAfterIt: reasoning
// of the round after a tool call belongs after the tool rows,
// not before the assistant that carries the call — and the
// round's answer lands in a fresh assistant after it.
func TestReasoningAfterToolRowStartsNewThinkingAfterIt(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Crea una landing"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	ev := func(kind, text string) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, text: text}
	}
	callEv := func(kind string, call openai.ToolCall) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, toolCall: call}
	}
	write := func(args string) openai.ToolCall {
		return openai.ToolCall{ID: "call_w1", Type: "function", Function: openai.FunctionCall{Name: "write", Arguments: args}}
	}
	m.handleAgentEvent(ev("reasoning", "Voy a crear la landing."))
	m.handleAgentEvent(callEv("toolCallPending", write("")))
	m.handleAgentEvent(callEv("toolCall", write(`{"path":"landing.html","content":"<h1>Hola</h1>"}`)))
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "toolResult", toolCall: write(`{"path":"landing.html","content":"<h1>Hola</h1>"}`), result: "Created file successfully"})
	m.handleAgentEvent(ev("reasoning", "Ya está creada, respondo."))
	s = m.cur()
	th1 := indexOfRole(s, "thinking", 0)
	toolIdx := indexOfRole(s, "tool", 0)
	th2 := indexOfRole(s, "thinking", toolIdx+1)
	if th1 < 0 || th2 < 0 {
		t.Fatalf("thinking messages at %d and %d, want one per round", th1, th2)
	}
	if th2 < toolIdx {
		t.Errorf("second thinking at %d, tool row at %d: the round-2 reasoning went before the tool rows", th2, toolIdx)
	}
	if s.messages[th1].Body != "Voy a crear la landing." {
		t.Errorf("first thinking body = %q, want the round-1 reasoning", s.messages[th1].Body)
	}
	if s.messages[th2].Body != "Ya está creada, respondo." {
		t.Errorf("second thinking body = %q, want the round-2 reasoning", s.messages[th2].Body)
	}
	m.handleAgentEvent(ev("delta", "Listo."))
	s = m.cur()
	asst2 := lastIndexOfRole(s, "assistant")
	if asst2 < th2 {
		t.Errorf("last assistant at %d, second thinking at %d: the answer went above its reasoning", asst2, th2)
	}
	if s.messages[asst2].Body != "Listo." {
		t.Errorf("last assistant body = %q, want the final answer", s.messages[asst2].Body)
	}
}

// TestRetryDropsThinkingBeforeAssistant: a failed attempt's
// thinking goes with its partial text, even when the thinking
// sits before the streaming assistant.
func TestRetryDropsThinkingBeforeAssistant(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Hola"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	ev := func(kind, text string) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, text: text}
	}
	m.handleAgentEvent(ev("delta", "¡Hola! "))
	m.handleAgentEvent(ev("reasoning", "The user asks what I can do. "))
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "retry", retryAttempt: 1, retryAt: time.Now().Add(2 * time.Second).UnixMilli()})
	s = m.cur()
	if n := countRoleIn(s, "thinking"); n != 0 {
		t.Errorf("thinking messages = %d after retry, want 0 (the stale thinking goes with the partial text)", n)
	}
	if asst := s.messages[indexOfRole(s, "assistant", 0)]; asst.Body != "" {
		t.Errorf("assistant body = %q after retry, want it cleared", asst.Body)
	}
}

// --- pending tool calls -----------------------------------------------------

// TestPendingToolRowBecomesExecutingRow: a tool call the stream
// names first shows as one pending row with the arguments it has
// so far; progress updates the same row; the completed call turns
// that row into the executing one instead of appending a second
// row — and the strip shows "Writing landing.html…" while it
// runs.
func TestPendingToolRowBecomesExecutingRow(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Crea una landing"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	ev := func(kind string, call openai.ToolCall) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, toolCall: call}
	}
	write := func(args string) openai.ToolCall {
		return openai.ToolCall{ID: "call_w1", Type: "function", Function: openai.FunctionCall{Name: "write", Arguments: args}}
	}
	m.handleAgentEvent(ev("toolCallPending", write("")))
	m.handleAgentEvent(ev("toolCallProgress", write(`{"path":"landing.html",`)))
	m.handleAgentEvent(ev("toolCallProgress", write(`{"path":"landing.html","content":"<h1>Hola</h1>"}`)))
	s = m.cur()
	rows := toolRows(s)
	if len(rows) != 1 {
		t.Fatalf("tool rows = %d, want 1 pending row", len(rows))
	}
	if !rows[0].pending || rows[0].Body != "landing.html" {
		t.Errorf("pending row = %+v, want pending with body landing.html", *rows[0])
	}
	m.handleAgentEvent(ev("toolCall", write(`{"path":"landing.html","content":"<h1>Hola</h1>"}`)))
	s = m.cur()
	rows = toolRows(s)
	if len(rows) != 1 {
		t.Fatalf("tool rows = %d after the completed call, want the same 1 row", len(rows))
	}
	if rows[0].pending {
		t.Error("tool row is still pending after the completed call")
	}
	if rows[0].Body != "landing.html" {
		t.Errorf("tool row body = %q, want landing.html", rows[0].Body)
	}
	if s.busyPhase != "writing" || s.busyTitle != "landing.html" {
		t.Errorf("busy = %q/%q, want writing/landing.html", s.busyPhase, s.busyTitle)
	}
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "toolResult", toolCall: write(`{"path":"landing.html","content":"<h1>Hola</h1>"}`), result: "Created file successfully"})
	s = m.cur()
	if rows := toolRows(s); rows[0].Detail != "Created file successfully" {
		t.Errorf("tool row detail = %q, want the result", rows[0].Detail)
	}
}

func toolRows(s *Session) []*Message {
	var out []*Message
	for i := range s.messages {
		if s.messages[i].Role == "tool" {
			out = append(out, &s.messages[i])
		}
	}
	return out
}

// TestIncompleteToolCallFailsPendingRow: a pending row whose call
// never completes in the stream is marked failed when the turn
// errors — never executed, visible with the reason — and its
// call id is cleared so the next turn's history never carries a
// tool message with no matching assistant call.
func TestIncompleteToolCallFailsPendingRow(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Crea una landing"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	call := openai.ToolCall{ID: "call_w1", Type: "function", Function: openai.FunctionCall{Name: "write", Arguments: `{"path":"landing.html",`}}
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "toolCallPending", toolCall: call})
	m.handleAgentEvent(agentEvent{
		gen:       m.agentGen[s.id],
		sessionID: s.id,
		kind:      "error",
		err:       errors.New("tool.input-incomplete: tool call arguments were not completed"),
	})
	s = m.cur()
	rows := toolRows(s)
	if len(rows) != 1 {
		t.Fatalf("tool rows = %d, want 1 failed row", len(rows))
	}
	if !rows[0].failed || rows[0].pending {
		t.Errorf("failed row = %+v, want failed and not pending", *rows[0])
	}
	if rows[0].toolCallID != "" {
		t.Errorf("failed row keeps toolCallID %q, want it cleared", rows[0].toolCallID)
	}
	for _, msg := range m.agentHistory(s) {
		if msg.Role == "tool" {
			t.Errorf("history carries a tool message %v for a call that never executed", msg)
		}
	}
}

// TestPartialToolSummary reads the telling argument out of a
// still-streaming (truncated) JSON fragment, and falls back to
// the parsed display once the JSON closes.
func TestPartialToolSummary(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{"empty args", "", "write"},
		{"path fragment", `{"path":"landing.html",`, "landing.html"},
		{"path only, unclosed", `{"path":"land`, "land"},
		{"command fragment", `{"command":"mkdir -p Desk`, "mkdir -p Desk"},
		{"complete args", `{"path":"landing.html","content":"x"}`, "landing.html"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := openai.ToolCall{Function: openai.FunctionCall{Name: "write", Arguments: tc.args}}
			if got := partialToolSummary(call); got != tc.want {
				t.Errorf("partialToolSummary(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

// TestSetToolBusyPhase maps each tool to its strip phase: writing
// a file, running shell, or preparing anything else.
func TestSetToolBusyPhase(t *testing.T) {
	s := &Session{}
	setToolBusyPhase(s, openai.ToolCall{Function: openai.FunctionCall{Name: "write"}}, "landing.html")
	if s.busyPhase != "writing" || s.busyTitle != "landing.html" {
		t.Errorf("write phase = %q/%q, want writing/landing.html", s.busyPhase, s.busyTitle)
	}
	setToolBusyPhase(s, openai.ToolCall{Function: openai.FunctionCall{Name: "shell"}}, "ls -la")
	if s.busyPhase != "shell" || s.busyCmd != "ls -la" {
		t.Errorf("shell phase = %q/%q, want shell/ls -la", s.busyPhase, s.busyCmd)
	}
	setToolBusyPhase(s, openai.ToolCall{Function: openai.FunctionCall{Name: "read"}}, "notes.txt")
	if s.busyPhase != "preparing" || s.busyTitle != "read" {
		t.Errorf("read phase = %q/%q, want preparing/read", s.busyPhase, s.busyTitle)
	}
	if got := s.busyPhrase(0); got != "Preparing read…" {
		t.Errorf("busyPhrase = %q, want Preparing read…", got)
	}
	// With no argument yet the summary is just the tool name:
	// the strip shows the bare verb, not "Writing write…".
	setToolBusyPhase(s, openai.ToolCall{Function: openai.FunctionCall{Name: "write"}}, "write")
	if s.busyPhase != "writing" || s.busyTitle != "" {
		t.Errorf("write without args phase = %q/%q, want writing/\"\"", s.busyPhase, s.busyTitle)
	}
	if got := s.busyPhrase(0); got != "Writing…" {
		t.Errorf("busyPhrase = %q, want Writing…", got)
	}
	setToolBusyPhase(s, openai.ToolCall{Function: openai.FunctionCall{Name: "shell"}}, "shell")
	if s.busyPhase != "shell" || s.busyCmd != "" {
		t.Errorf("shell without args phase = %q/%q, want shell/\"\"", s.busyPhase, s.busyCmd)
	}
	s.busyPhase = "writing"
	s.busyTitle = "landing.html"
	if got := s.busyPhrase(0); got != "Writing landing.html…" {
		t.Errorf("busyPhrase = %q, want Writing landing.html…", got)
	}
}

// TestShellBusyDetailFirstLineOnly: a multi-line shell command
// puts only its first line on the strip's detail row (ocd
// busy.rs Phase::detail). The transcript block keeps the whole
// command; the strip must not repeat the whole script under
// "Running shell…".
func TestShellBusyDetailFirstLineOnly(t *testing.T) {
	s := &Session{}
	setToolBusyPhase(s, openai.ToolCall{Function: openai.FunctionCall{Name: "shell"}},
		"echo start\nsleep 5\necho done")
	if s.busyCmd != "echo start" {
		t.Errorf("multi-line shell busyCmd = %q, want %q", s.busyCmd, "echo start")
	}
	if got := s.busyDetail(); got != "echo start" {
		t.Errorf("multi-line shell busyDetail = %q, want %q", got, "echo start")
	}
	// Single-line commands are unchanged.
	setToolBusyPhase(s, openai.ToolCall{Function: openai.FunctionCall{Name: "bash"}}, "ls -la")
	if got := s.busyDetail(); got != "ls -la" {
		t.Errorf("single-line shell busyDetail = %q, want %q", got, "ls -la")
	}
	// The rendered strip carries exactly one detail row and no
	// row embeds a newline.
	m := sessionModel(t)
	m.cur().running = true
	setToolBusyPhase(m.cur(), openai.ToolCall{Function: openai.FunctionCall{Name: "shell"}},
		"echo start\nsleep 5\necho done")
	rows := m.statusStrip()
	detail := 0
	for _, row := range rows {
		if strings.Contains(row, "\n") {
			t.Errorf("statusStrip row embeds a newline: %q", row)
		}
		if strings.Contains(stripANSI(row), "$ echo start") {
			detail++
		}
		if strings.Contains(stripANSI(row), "sleep 5") {
			t.Errorf("statusStrip repeats the script body: %q", stripANSI(row))
		}
	}
	if detail != 1 {
		t.Errorf("statusStrip detail rows = %d, want 1 (rows %q)", detail, rows)
	}
}

// --- loop-level live events -------------------------------------------------

// --- live diff preview (phase 1) ------------------------------------------

// TestPartialStringArgDecodedDropsDanglingEscape: a JSON string
// value cut in the middle of an escape decodes to the real text
// with the dangling tail dropped — never half an escape, never a
// literal "\n" in the preview.
func TestPartialStringArgDecodedDropsDanglingEscape(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{"complete escape", `{"oldString":"a\nb"}`, "a\nb"},
		{"cut after a complete escape", `{"oldString":"a\nb`, "a\nb"},
		{"cut mid-newline escape", `{"oldString":"a\`, "a"},
		{"cut mid-unicode escape", `{"oldString":"a\u00`, "a"},
		{"complete unicode escape", `{"oldString":"a\u0041b"}`, "aAb"},
		{"escaped quote inside", `{"oldString":"say \"hi\"`, `say "hi"`},
		{"escaped backslash", `{"oldString":"a\\b"}`, `a\b`},
		{"surrogate pair", `{"oldString":"\uD83D\uDE00"}`, "😀"},
		{"invalid escape ends the value", `{"oldString":"ab\xcd`, "ab"},
		{"no value yet", `{"path":"page.html",`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := partialStringArgDecoded(tc.args, "oldString"); got != tc.want {
				t.Errorf("partialStringArgDecoded(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

// TestPartialDiffPreview builds the provisional diff of an
// edit/write whose arguments are still streaming in: removed
// lines from oldString, added lines from newString (or content),
// no context, no line numbers — and nothing for other tools or
// before any diff text has arrived.
func TestPartialDiffPreview(t *testing.T) {
	edit := func(args string) openai.ToolCall {
		return openai.ToolCall{Function: openai.FunctionCall{Name: "edit", Arguments: args}}
	}
	write := func(args string) openai.ToolCall {
		return openai.ToolCall{Function: openai.FunctionCall{Name: "write", Arguments: args}}
	}
	// Old arrived, new not yet: removed lines only.
	preview := partialDiffPreview(edit(`{"path":"page.html","oldString":".old-a { color: red; }\n.old-b { color: orange; }"`))
	if add, del := diffCounts(preview); add != 0 || del != 2 {
		t.Errorf("old-only preview counts = +%d -%d, want +0 -2 (%q)", add, del, preview)
	}
	if !strings.Contains(preview, "-.old-a { color: red; }") {
		t.Errorf("old-only preview = %q, want the removed lines", preview)
	}
	// Old and new both arrived: removed + added lines.
	preview = partialDiffPreview(edit(`{"path":"page.html","oldString":".old-a { color: red; }\n.old-b { color: orange; }","newString":".new-a { color: crimson; }\n.new-b { color: coral; }"}`))
	if add, del := diffCounts(preview); add != 2 || del != 2 {
		t.Errorf("edit preview counts = +%d -%d, want +2 -2 (%q)", add, del, preview)
	}
	// Write: added lines only, from the content arrived so far.
	preview = partialDiffPreview(write(`{"path":"hello.html","content":"<h1>Hello</h1>\n<p>New page</p>\n"}`))
	if add, del := diffCounts(preview); add != 2 || del != 0 {
		t.Errorf("write preview counts = +%d -%d, want +2 -0 (%q)", add, del, preview)
	}
	if !strings.Contains(preview, "+<h1>Hello</h1>") {
		t.Errorf("write preview = %q, want the added lines", preview)
	}
	// Nothing to show yet: no content arrived, or not an
	// edit/write at all.
	for _, tc := range []struct {
		name string
		call openai.ToolCall
	}{
		{"write, path only", write(`{"path":"hello.html",`)},
		{"edit, path only", edit(`{"path":"page.html",`)},
		{"shell has no preview", openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"ls`}}},
		{"edit, old equals new so far", edit(`{"path":"page.html","oldString":"same","newString":"same"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := partialDiffPreview(tc.call); got != "" {
				t.Errorf("partialDiffPreview = %q, want empty", got)
			}
		})
	}
}

// TestPendingDiffPreviewGrowsThenDiscards: the pending row's
// preview grows with the streamed fragments — removed lines
// first, added lines once newString arrives — and the completed
// call discards it (the row shows no diff until the result
// brings the real one), which then replaces it.
func TestPendingDiffPreviewGrowsThenDiscards(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Cambia los colores"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	ev := func(kind string, call openai.ToolCall) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, toolCall: call}
	}
	edit := func(args string) openai.ToolCall {
		return openai.ToolCall{ID: "call_e1", Type: "function", Function: openai.FunctionCall{Name: "edit", Arguments: args}}
	}
	m.handleAgentEvent(ev("toolCallPending", edit("")))
	m.handleAgentEvent(ev("toolCallProgress", edit(`{"path":"page.html","oldString":".old-a { color: red; }`)))
	s = m.cur()
	rows := toolRows(s)
	if len(rows) != 1 {
		t.Fatalf("tool rows = %d, want 1 pending row", len(rows))
	}
	if !strings.Contains(rows[0].PendingDiff, "-.old-a { color: red; }") {
		t.Errorf("pending preview = %q, want the removed line", rows[0].PendingDiff)
	}
	if rows[0].Body != "page.html" {
		t.Errorf("pending row body = %q, want the path once it has arrived", rows[0].Body)
	}
	m.handleAgentEvent(ev("toolCallProgress", edit(`{"path":"page.html","oldString":".old-a { color: red; }\n.old-b { color: orange; }","newString":".new-a { color: crimson; }`)))
	s = m.cur()
	preview := toolRows(s)[0].PendingDiff
	if !strings.Contains(preview, "-.old-b { color: orange; }") || !strings.Contains(preview, "+.new-a { color: crimson; }") {
		t.Errorf("grown preview = %q, want both removed and added lines", preview)
	}
	m.handleAgentEvent(ev("toolCall", edit(`{"path":"page.html","oldString":".old-a { color: red; }\n.old-b { color: orange; }","newString":".new-a { color: crimson; }\n.new-b { color: coral; }"}`)))
	s = m.cur()
	row := toolRows(s)[0]
	if row.pending {
		t.Error("tool row is still pending after the completed call")
	}
	if row.PendingDiff != "" {
		t.Errorf("executing row keeps preview %q, want it discarded", row.PendingDiff)
	}
	realPatch := buildUnifiedDiff(".old-a { color: red; }\n.old-b { color: orange; }", ".new-a { color: crimson; }\n.new-b { color: coral; }", 1, 1, 3)
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "toolResult", toolCall: edit(""), result: "Edited page.html (1 replacement)", patch: realPatch})
	s = m.cur()
	row = toolRows(s)[0]
	if row.Patch != realPatch {
		t.Errorf("tool row patch = %q, want the real diff", row.Patch)
	}
	if row.PendingDiff != "" {
		t.Errorf("finished row keeps preview %q, want the real diff instead", row.PendingDiff)
	}
}

// TestPendingDiffPreviewDiscardedOnCutStream: a stream cut
// mid-edit discards the preview with the error — the failed row
// shows the reason, not a diff of something that never ran.
func TestPendingDiffPreviewDiscardedOnCutStream(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Cambia los colores"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	call := openai.ToolCall{ID: "call_e1", Type: "function", Function: openai.FunctionCall{Name: "edit", Arguments: `{"path":"page.html","oldString":".old-a { color: red; }`}}
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "toolCallPending", toolCall: call})
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "toolCallProgress", toolCall: call})
	s = m.cur()
	if toolRows(s)[0].PendingDiff == "" {
		t.Fatal("pending row has no preview before the cut")
	}
	m.handleAgentEvent(agentEvent{
		gen:       m.agentGen[s.id],
		sessionID: s.id,
		kind:      "error",
		err:       errors.New("tool.input-incomplete: tool call arguments were not completed"),
	})
	s = m.cur()
	row := toolRows(s)[0]
	if !row.failed || row.pending {
		t.Errorf("failed row = %+v, want failed and not pending", *row)
	}
	if row.PendingDiff != "" {
		t.Errorf("failed row keeps preview %q, want it discarded", row.PendingDiff)
	}
	if plain := stripANSI(strings.Join(m.renderMessage(*row, 116, "build"), "\n")); strings.Contains(plain, ".old-a") {
		t.Errorf("failed row renders %q, want no preview lines", plain)
	}
}

// TestPendingDiffRenderShowsTail: the pending block shows the
// last diffCollapsedLines lines of the preview (what is arriving
// now), the edit header, and a muted "…" — no @@ header, no line
// numbers, and the early lines hidden.
func TestPendingDiffRenderShowsTail(t *testing.T) {
	m := tempConfigModel(t)
	var oldB, newB strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&oldB, ".old-%c { color: red; }\n", 'a'+i)
		fmt.Fprintf(&newB, ".new-%c { color: blue; }\n", 'a'+i)
	}
	args := fmt.Sprintf(`{"path":"page.html","oldString":%q,"newString":%q}`, oldB.String(), newB.String())
	call := openai.ToolCall{Function: openai.FunctionCall{Name: "edit", Arguments: args}}
	preview := partialDiffPreview(call)
	if add, del := diffCounts(preview); add != 12 || del != 12 {
		t.Fatalf("preview counts = +%d -%d, want +12 -12", add, del)
	}
	msg := Message{Role: "tool", Title: "edit", Body: "page.html", pending: true, PendingDiff: preview}
	rows := m.renderMessage(msg, 116, "build")
	var plain []string
	for _, r := range rows {
		plain = append(plain, stripANSI(r))
	}
	text := strings.Join(plain, "\n")
	for _, want := range []string{"← Edit page.html", ".new-l { color: blue; }", ".new-k { color: blue; }", "…"} {
		if !strings.Contains(text, want) {
			t.Errorf("pending preview block missing %q:\n%s", want, text)
		}
	}
	for _, hidden := range []string{".old-a { color: red; }", ".new-a { color: blue; }", "@@"} {
		if strings.Contains(text, hidden) {
			t.Errorf("pending preview block shows %q, want only the tail:\n%s", hidden, text)
		}
	}
	// The render key must change with the preview, or the cache
	// would keep showing the stale one while it streams in.
	if m.messageRenderKey(msg, 116, "build").equal(m.messageRenderKey(Message{Role: "tool", Title: "edit", Body: "page.html", pending: true}, 116, "build")) {
		t.Error("messageRenderKey ignores PendingDiff: the cached preview would never update")
	}
}

// --- live-diff phase 2: fixed-height box + Ctrl+O + click ------------------

// fortyLinePatch builds a 40-line edit diff (40 removed + 40 added
// lines, every line changed so there is no shared context): 80
// diff lines, so the collapsed box shows 10 and hides 70 behind
// the footer.
func fortyLinePatch(t *testing.T) string {
	t.Helper()
	var oldB, newB strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&oldB, "old line %02d\n", i)
		fmt.Fprintf(&newB, "new line %02d\n", i)
	}
	oldText := strings.TrimSuffix(oldB.String(), "\n")
	newText := strings.TrimSuffix(newB.String(), "\n")
	return buildUnifiedDiff(oldText, newText, 1, 1, 3)
}

// TestCtrlOTogglesLastExpandableToolRow: Ctrl+O expands the most
// recent expandable tool row and a second Ctrl+O collapses it
// again; the earlier row is untouched. Rows with no content (an
// edit without a patch) are skipped, as are pending and failed
// rows — and with no expandable row at all the key does nothing.
func TestCtrlOTogglesLastExpandableToolRow(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	patch := fortyLinePatch(t)
	m.appendToSession(s, Message{Role: "user", Body: "Cambia los colores"})
	m.appendToSession(s, Message{Role: "tool", Title: "edit", Body: "page.html", Detail: "Edited page.html (1 replacement)", Patch: patch})
	m.appendToSession(s, Message{Role: "tool", Title: "edit", Body: "style.css", Detail: "Edited style.css (1 replacement)", Patch: patch})
	last := func() *Message { return &m.cur().messages[2] }
	first := func() *Message { return &m.cur().messages[1] }
	if last().expanded || first().expanded {
		t.Fatal("tool rows are born expanded, want them collapsed")
	}
	m = press(t, m, tea.KeyCtrlO)
	if !last().expanded {
		t.Error("Ctrl+O did not expand the last tool row")
	}
	if first().expanded {
		t.Error("Ctrl+O expanded the earlier row too, want only the last one")
	}
	m = press(t, m, tea.KeyCtrlO)
	if last().expanded {
		t.Error("second Ctrl+O did not collapse the row again")
	}
	// A pending row after the finished ones is skipped: the
	// toggle still lands on the last finished row.
	m.appendToSession(m.cur(), Message{Role: "tool", Title: "write", Body: "draft.html", pending: true})
	m.appendToSession(m.cur(), Message{Role: "tool", Title: "edit", Body: "broken.html", failed: true, Detail: "oldString not found"})
	m = press(t, m, tea.KeyCtrlO)
	if !last().expanded {
		t.Error("Ctrl+O with a pending/failed row last did not toggle the last finished row")
	}
	if m.cur().messages[3].expanded || m.cur().messages[4].expanded {
		t.Error("Ctrl+O expanded a pending or failed row")
	}
	// No expandable row at all: the key is a no-op, not a crash.
	m2 := tempConfigModel(t)
	m2.appendToSession(m2.cur(), Message{Role: "user", Body: "hola"})
	m2.appendToSession(m2.cur(), Message{Role: "assistant", Body: "Hola."})
	m2 = press(t, m2, tea.KeyCtrlO)
	if len(m2.cur().messages) != 2 {
		t.Errorf("Ctrl+O with no tool rows changed the transcript to %d messages", len(m2.cur().messages))
	}
}

// TestCtrlODoesNothingWithDialogOrPopup: with a dialog open, or a
// "/" autocomplete popup showing, Ctrl+O stays with the dialog /
// composer instead of expanding a tool row.
func TestCtrlODoesNothingWithDialogOrPopup(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Cambia los colores"})
	m.appendToSession(s, Message{Role: "tool", Title: "edit", Body: "page.html", Detail: "Edited page.html (1 replacement)", Patch: fortyLinePatch(t)})
	row := func() *Message { return &m.cur().messages[1] }
	m.openDialog(dialogPalette)
	m = press(t, m, tea.KeyCtrlO)
	if row().expanded {
		t.Error("Ctrl+O expanded a tool row while a dialog was open")
	}
	m.closeDialog()
	m = typeText(t, m, "/")
	if !m.slashActive() {
		t.Fatal("slash popup is not active after typing /")
	}
	m = press(t, m, tea.KeyCtrlO)
	if row().expanded {
		t.Error("Ctrl+O expanded a tool row while the / popup was open")
	}
}

// TestPaletteOpenSessionLabel: the palette's "Open session or
// project" row shows its real binding (ctrl+x o) now that ctrl+o
// expands tool rows — no palette row may claim ctrl+o anymore.
func TestPaletteOpenSessionLabel(t *testing.T) {
	found := false
	for _, sec := range paletteDef() {
		for _, row := range sec.rows {
			if row.detail == "ctrl+o" {
				t.Errorf("palette row %q still claims ctrl+o", row.label)
			}
			if row.label == "Open session or project" {
				found = true
				if row.detail != "ctrl+x o" {
					t.Errorf("Open session or project detail = %q, want ctrl+x o", row.detail)
				}
			}
		}
	}
	if !found {
		t.Error("palette has no Open session or project row")
	}
}

// TestToolRowsCollapseAtTurnEnd: a tool row the user expanded
// while the turn ran collapses when the turn ends (done, error,
// or interrupted) — like the thinking block — while the diff
// itself stays on the row.
func TestToolRowsCollapseAtTurnEnd(t *testing.T) {
	for _, kind := range []string{"done", "error", "interrupted"} {
		t.Run(kind, func(t *testing.T) {
			m := tempConfigModel(t)
			s := m.cur()
			patch := fortyLinePatch(t)
			m.appendToSession(s, Message{Role: "user", Body: "Cambia los colores"})
			m.appendToSession(s, Message{Role: "assistant", Body: ""})
			m.appendToSession(s, Message{Role: "tool", Title: "edit", Body: "page.html", Detail: "Edited page.html (1 replacement)", Patch: patch, expanded: true})
			ev := agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, text: "Listo."}
			if kind == "error" {
				ev.err = errors.New("boom")
			}
			m.handleAgentEvent(ev)
			var row *Message
			for i := range m.cur().messages {
				if m.cur().messages[i].Role == "tool" {
					row = &m.cur().messages[i]
				}
			}
			if row == nil {
				t.Fatalf("no tool row after the %s event", kind)
			}
			if row.expanded {
				t.Errorf("tool row is still expanded after the %s event", kind)
			}
			if row.Patch != patch {
				t.Errorf("tool row lost its patch at turn end")
			}
		})
	}
}

// TestPatchHeaderShowsCounts: a patch file with a diff shows its
// +N -M counts in the header, collapsed or expanded — and the
// collapsed box still hides the rest behind the footer.
func TestPatchHeaderShowsCounts(t *testing.T) {
	m := tempConfigModel(t)
	patch := fortyLinePatch(t)
	msg := Message{Role: "tool", Title: "patch", Files: []diffFile{{path: "page.html", status: "modified", patch: patch, additions: 40, deletions: 40}}}
	plain := stripANSI(strings.Join(m.renderMessage(msg, 116, "build"), "\n"))
	for _, want := range []string{"← Patched page.html", "+40 -40", "(70 more lines, Ctrl+O to expand)"} {
		if !strings.Contains(plain, want) {
			t.Errorf("collapsed patch block missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "new line 40") {
		t.Errorf("collapsed patch block shows the tail, want only the first 10 lines:\n%s", plain)
	}
	msg.expanded = true
	plain = stripANSI(strings.Join(m.renderMessage(msg, 116, "build"), "\n"))
	for _, want := range []string{"← Patched page.html", "+40 -40", "new line 40"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expanded patch block missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "more lines") {
		t.Errorf("expanded patch block still shows a footer:\n%s", plain)
	}
}

// TestNarrowTerminalDiffBox: at 80 columns the diff is unified
// (split only above 120), the collapsed box still shows 10 diff
// lines + the footer, and no rendered line overflows the width.
func TestNarrowTerminalDiffBox(t *testing.T) {
	m := tempConfigModel(t)
	if m.diffSplitView(76) {
		t.Error("diffSplitView(76) is split, want unified below 120")
	}
	if !m.diffSplitView(121) {
		t.Error("diffSplitView(121) is unified, want split above 120")
	}
	msg := Message{Role: "tool", Title: "edit", Body: "page.html", Detail: "Edited page.html (1 replacement)", Patch: fortyLinePatch(t)}
	rows := m.renderMessage(msg, 76, "build")
	var shown int
	for _, r := range rows {
		plain := stripANSI(r)
		if len([]rune(plain)) > 76 {
			t.Errorf("rendered line overflows 80 cols (%d cells): %q", len([]rune(plain)), plain)
		}
		// A diff content line carries one changed line
		// ("old line NN" / "new line NN"); the header, the
		// gutter numbers and the footer carry none.
		if strings.Contains(plain, "old line") || strings.Contains(plain, "new line") {
			shown++
		}
	}
	if shown != 10 {
		t.Errorf("narrow collapsed box shows %d diff lines, want 10", shown)
	}
	if plain := stripANSI(strings.Join(rows, "\n")); !strings.Contains(plain, "(70 more lines, Ctrl+O to expand)") {
		t.Errorf("narrow collapsed box missing the footer:\n%s", plain)
	}
	msg.expanded = true
	plain := stripANSI(strings.Join(m.renderMessage(msg, 76, "build"), "\n"))
	if !strings.Contains(plain, "new line 40") || strings.Contains(plain, "more lines") {
		t.Errorf("narrow expanded box should show the whole diff without a footer:\n%s", plain)
	}
}

// TestClickTogglesToolRow: clicking an edit row expands it, and
// clicking it again collapses it — the same toggle Ctrl+O uses.
func TestClickTogglesToolRow(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Cambia los colores"})
	m.appendToSession(s, Message{Role: "tool", Title: "edit", Body: "page.html", Detail: "Edited page.html (1 replacement)", Patch: fortyLinePatch(t)})
	m.refresh()
	_, owners := m.transcriptLines()
	y := -1
	for line, owner := range owners {
		if owner == 1 {
			y = line + 1 // transcript starts at screen row 1
			break
		}
	}
	if y < 0 {
		t.Fatal("edit row has no rendered line to click")
	}
	m = click(t, m, 10, y)
	if !m.cur().messages[1].expanded {
		t.Error("click did not expand the edit row")
	}
	m = click(t, m, 10, y)
	if m.cur().messages[1].expanded {
		t.Error("second click did not collapse the edit row again")
	}
}

// TestLoopEmitsLiveReasoningAndPendingToolEvents: the loop reports
// reasoning deltas and the early tool-call updates in order —
// reasoning, reasoning, pending, progress, progress, completed
// call — while the completed call still executes exactly once.
func TestLoopEmitsLiveReasoningAndPendingToolEvents(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"reasoning_content":"Voy a crear "}}]}`,
		`data: {"choices":[{"delta":{"reasoning_content":"una landing."}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_w1","function":{"name":"write","arguments":""}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"landing.html\","}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"content\":\"<h1>Hola</h1>\"}"}}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	}, []string{
		`data: {"choices":[{"delta":{"content":"Listo."}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "created landing.html"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "crea una landing"}}, exec)
	var kinds []string
	var pendingArgs []string
	for _, ev := range events {
		kinds = append(kinds, ev.kind)
		if ev.kind == "toolCallPending" || ev.kind == "toolCallProgress" {
			pendingArgs = append(pendingArgs, ev.toolCall.Function.Arguments)
		}
	}
	want := []string{"reasoning", "reasoning", "toolCallPending", "toolCallProgress", "toolCallProgress", "toolCall", "toolResult", "delta", "done"}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Errorf("event kinds = %v, want %v", kinds, want)
	}
	if len(pendingArgs) != 3 || pendingArgs[0] != "" || pendingArgs[1] != `{"path":"landing.html",` || pendingArgs[2] != `{"path":"landing.html","content":"<h1>Hola</h1>"}` {
		t.Errorf("pending args = %q, want growing arguments", pendingArgs)
	}
	if got := len(exec.recorded()); got != 1 {
		t.Errorf("executor ran %d calls, want 1 (the completed write, once)", got)
	}
}

// --- visible activity while a long shell command runs (screenshot 382) ---

// TestExecutingShellRowAnimates: while a shell call runs, its
// transcript row carries the live spinner + elapsed time
// ("⠋ $ sleep 25 (7s)"), and a later frame shows a different
// glyph and a larger elapsed time — the row itself animates,
// not just the strip below it.
func TestExecutingShellRowAnimates(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.running = true
	s.busyPhase = "shell"
	s.busySecs = 7
	m.appendToSession(s, Message{Role: "user", Body: "verifica que compila"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	m.appendToSession(s, Message{Role: "tool", Title: "shell", Body: "sleep 25", executing: true})
	lines, _ := m.transcriptLines()
	plain := stripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "⠋ $ sleep 25 (7s)") {
		t.Errorf("executing shell row = %q, want it to carry the spinner and (7s)", plain)
	}
	m.spinnerFrame = 1
	s.busySecs = 8
	lines, _ = m.transcriptLines()
	plain = stripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "⠙ $ sleep 25 (8s)") {
		t.Errorf("executing shell row after one tick = %q, want the next glyph and (8s)", plain)
	}
	if strings.Contains(plain, "(7s)") {
		t.Errorf("executing shell row after one tick = %q, want the old elapsed time gone", plain)
	}
}

// TestSpinnerTickRefreshesExecutingRow: the 80 ms spinner tick
// refreshes the viewport while a tool row is live — the tick
// used to repaint only the strip, tab and footer (View
// recomputes them), while the cached transcript froze between
// agent events, so a quiet shell run looked frozen.
func TestSpinnerTickRefreshesExecutingRow(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.running = true
	s.busyPhase = "shell"
	s.busySecs = 7
	m.appendToSession(s, Message{Role: "user", Body: "verifica que compila"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	m.appendToSession(s, Message{Role: "tool", Title: "shell", Body: "sleep 25", executing: true})
	if plain := stripANSI(m.viewport.View()); !strings.Contains(plain, "⠋ $ sleep 25 (7s)") {
		t.Fatalf("viewport before the tick = %q, want the executing row with the first glyph", plain)
	}
	updated, _ := m.Update(spinnerTickMsg{})
	m = updated.(Model)
	if m.spinnerFrame != 1 {
		t.Fatalf("spinnerFrame = %d after one tick, want 1", m.spinnerFrame)
	}
	if plain := stripANSI(m.viewport.View()); !strings.Contains(plain, "⠙ $ sleep 25 (7s)") {
		t.Errorf("viewport after the tick = %q, want the executing row with the next glyph", plain)
	}
}

// TestToolCallResultToggleExecutingRow: the toolCall event marks
// the row executing (spinner + elapsed in the transcript, "esc
// to interrupt" in the strip) and the toolResult event clears
// it — including an empty result, which Detail alone cannot
// distinguish from "still running". A turn that ends without a
// result clears it too, so the row never spins forever.
func TestToolCallResultToggleExecutingRow(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "verifica que compila"}}
	m.agentGen = map[string]int{"s1": 3}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	apply := func(ev agentEvent) Model {
		ev.gen = 3
		ev.sessionID = "s1"
		updated, _ := m.Update(agentEventMsg{ev: ev})
		m = updated.(Model)
		return m
	}
	s.running = true
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	shellCall := func(id, cmd string) openai.ToolCall {
		return openai.ToolCall{ID: id, Type: "function", Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"` + cmd + `"}`}}
	}
	m = apply(agentEvent{kind: "toolCall", toolCall: shellCall("call_1", "sleep 25")})
	row := m.cur().messages[2]
	if row.Role != "tool" || !row.executing {
		t.Fatalf("tool row after toolCall = %+v, want an executing shell row", row)
	}
	if plain := stripANSI(m.View()); !strings.Contains(plain, "$ sleep 25 (0s)") || !strings.Contains(plain, "esc to interrupt") {
		t.Errorf("view while the shell runs = %q, want the live row and the interrupt hint", plain)
	}
	// Empty result, like sleep: the row must stop animating.
	m = apply(agentEvent{kind: "toolResult", toolCall: openai.ToolCall{ID: "call_1"}, result: ""})
	if m.cur().messages[2].executing {
		t.Error("tool row is still executing after its (empty) result")
	}
	if plain := stripANSI(strings.Join(mustTranscriptLines(t, m), "\n")); strings.Contains(plain, "$ sleep 25 (") {
		t.Errorf("finished shell row = %q, want no elapsed time on a completed row", plain)
	}
	// A second call whose turn ends without a result.
	m = apply(agentEvent{kind: "toolCall", toolCall: shellCall("call_2", "sleep 5")})
	if !m.cur().messages[3].executing {
		t.Fatalf("second tool row after toolCall = %+v, want it executing", m.cur().messages[3])
	}
	m = apply(agentEvent{kind: "done", text: "Listo."})
	if m.cur().messages[3].executing {
		t.Error("tool row is still executing after the turn ended without a result")
	}
}

func mustTranscriptLines(t *testing.T, m Model) []string {
	t.Helper()
	lines, _ := m.transcriptLines()
	return lines
}
