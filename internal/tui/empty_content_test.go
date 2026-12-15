package tui

// Tests for the llama.cpp 400 guard: a tool result that is empty
// (a shell command that prints nothing, a read of an empty file
// or an empty directory) must never reach the request as a tool
// message without content — llama.cpp rejects the whole request
// (400: All non-assistant messages must contain 'content') and
// the turn dies, because the client's Message marshals Content
// with `json:"content,omitempty"` and the field is omitted
// outright. The executor normalizes empty results to
// "(no output)" and the loop guards every non-assistant message
// it builds, including history rebuilt from an old persisted
// session and the task subagent's prompt.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func TestEmptyToolResultShellNoOutput(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out := mustExecFileTool(t, ex, fileToolCall("shell", `{"command":"true"}`))
	if out != emptyToolResult {
		t.Fatalf("shell no-output = %q, want %q", out, emptyToolResult)
	}
}

func TestEmptyToolResultShellWhitespaceOnly(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out := mustExecFileTool(t, ex, fileToolCall("shell", `{"command":"printf '   '"}`))
	if out != emptyToolResult {
		t.Fatalf("shell whitespace-only = %q, want %q", out, emptyToolResult)
	}
}

// TestBashToolNoTrailingNewline covers the marker fix the
// whitespace test exposed: a command whose output has no
// trailing newline (printf without \n, echo -n) used to hang
// the turn until the 120 s timeout, because the end-marker echo
// landed on the same line as the output and the collector only
// matched it at the start of a line. The output before the
// marker must be kept.
func TestBashToolNoTrailingNewline(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	done := make(chan string, 1)
	go func() {
		done <- mustExecFileTool(t, ex, fileToolCall("shell", `{"command":"printf 'hello'"}`))
	}()
	select {
	case out := <-done:
		if out != "hello" {
			t.Fatalf("shell printf no-newline = %q, want %q", out, "hello")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shell printf no-newline hung: the end marker was not recognized")
	}
}

func TestEmptyToolResultReadEmptyFile(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "empty.txt", "")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out := mustExecFileTool(t, ex, fileToolCall("read", `{"path":"empty.txt"}`))
	if out != emptyToolResult {
		t.Fatalf("read empty file = %q, want %q", out, emptyToolResult)
	}
}

func TestEmptyToolResultReadEmptyDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out := mustExecFileTool(t, ex, fileToolCall("read", `{"path":"empty"}`))
	if out != emptyToolResult {
		t.Fatalf("read empty dir = %q, want %q", out, emptyToolResult)
	}
}

func TestAgentHistoryEmptyContents(t *testing.T) {
	m := New("/tmp/gopencode-work")
	s := &Session{messages: []Message{
		{Role: "user", Body: "read it"},
		{Role: "assistant", Body: "", toolCalls: []openai.ToolCall{{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "shell", Arguments: "{}"}}}},
		// A tool row saved before the executor fix can still
		// carry an empty Detail in a persisted session.
		{Role: "tool", Title: "shell", Detail: "", toolCallID: "call_1"},
		// Cannot happen via submit() (it blocks empty input),
		// but the guard covers it anyway.
		{Role: "user", Body: ""},
		{Role: "assistant", Body: "done."},
	}}
	hist := m.agentHistory(s)
	if len(hist) != 5 {
		t.Fatalf("history = %+v, want 5 messages", hist)
	}
	if hist[2].Role != "tool" || hist[2].ToolCallID != "call_1" || hist[2].Content != emptyToolResult {
		t.Errorf("history[2] = %+v, want the tool message with %q", hist[2], emptyToolResult)
	}
	if hist[3].Role != "user" || hist[3].Content != emptyToolResult {
		t.Errorf("history[3] = %+v, want the user message with %q", hist[3], emptyToolResult)
	}
}

func TestAgentLoopEmptyToolResult(t *testing.T) {
	// The user's llama.cpp 400, replayed: the model calls shell
	// with a command that prints nothing and the executor
	// answers with an empty string, as the real shell did. The
	// second request must still carry a tool message with
	// content, and the turn must end with the final text instead
	// of dying.
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":""}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"command\":\"true\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Nothing to report."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: ""} // the raw empty result
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "run true"}}, exec)
	var done *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "error" {
			t.Fatalf("turn errored: %v", events[i].err)
		}
	}
	if done == nil || done.text != "Nothing to report." {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (tool round + final)", len(reqs))
	}
	second := reqs[1].Messages
	// system, user, assistant-with-tool-calls, tool result.
	if len(second) != 4 {
		t.Fatalf("second request messages = %+v, want 4", second)
	}
	toolMsg := second[3]
	if toolMsg.Role != "tool" || toolMsg.ToolCallID != "call_1" || toolMsg.Content != emptyToolResult {
		t.Errorf("second request tool message = %+v, want %q with call_1", toolMsg, emptyToolResult)
	}
}

func TestAgentLoopEmptyHistoryUserMessage(t *testing.T) {
	// The task subagent's path: runAgentLoop starts from a user
	// message the model supplied (the task prompt), and an empty
	// one would 400 the subagent's first request.
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"ok"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: ""}}, exec)
	var done *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "error" {
			t.Fatalf("turn errored: %v", events[i].err)
		}
	}
	if done == nil || done.text != "ok" {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	if len(reqs[0].Messages) != 2 || reqs[0].Messages[1].Role != "user" || reqs[0].Messages[1].Content != emptyToolResult {
		t.Errorf("first request messages = %+v, want system + user %q", reqs[0].Messages, emptyToolResult)
	}
}

// TestEmptyToolResultKeepsRealOutput is the guard against the
// normalization overreaching: a result with real content, even
// with leading/trailing whitespace, passes through untouched.
func TestEmptyToolResultKeepsRealOutput(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out := mustExecFileTool(t, ex, fileToolCall("shell", `{"command":"echo hello"}`))
	if out != "hello" {
		t.Fatalf("shell echo = %q, want %q", out, "hello")
	}
}

func TestReasoningOnlyStopLeavesNoEmptyAssistant(t *testing.T) {
	// The screenshot flow: a long Thought (reasoning only),
	// then an empty reply with finish "stop". The turn ends
	// cleanly — no second request, no 400 — and the empty
	// assistant row the turn leaves behind never reaches the
	// next turn's request: the loop drops the empty streaming
	// message at done, and agentHistory skips an assistant
	// row with neither text nor calls. This locks in the
	// guards the length fix (14d1cea) already relies on; the
	// level-3 and MarshalJSON fixes cover the paths that
	// were not guarded.
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: []string{
			`data: {"choices":[{"delta":{"reasoning_content":"thinking hard..."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		}})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "ask something"}}, exec)
	for _, ev := range events {
		if ev.kind == "error" {
			t.Fatalf("turn errored: %v", ev.err)
		}
	}
	done := findCompactionEvent(events, "done")
	if done == nil {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	if turns, _ := srv.counts(); turns != 1 {
		t.Errorf("server saw %d turn requests, want 1 (no continuation)", turns)
	}
	// The next turn's history skips the empty assistant row.
	m := New("/tmp/gopencode-work")
	s := &Session{messages: []Message{
		{Role: "user", Body: "ask something"},
		{Role: "assistant", Body: ""},
		{Role: "user", Body: "continua"},
	}}
	hist := m.agentHistory(s)
	for _, msg := range hist {
		if msg.Role == "assistant" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
			t.Errorf("next turn history carries an empty assistant: %+v", msg)
		}
	}
	if len(hist) != 2 {
		t.Errorf("history = %+v, want 2 (the two user messages)", hist)
	}
}
