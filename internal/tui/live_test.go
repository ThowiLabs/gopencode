package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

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
	if m.messageRenderKey(msg, 116, "build") == m.messageRenderKey(Message{Role: "tool", Title: "edit", Body: "page.html", pending: true}, 116, "build") {
		t.Error("messageRenderKey ignores PendingDiff: the cached preview would never update")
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
