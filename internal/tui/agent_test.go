package tui

// Tests for the stage-2 step-1 agent loop: the provider client +
// the minimal loop, driven against a local fake OpenAI-compatible
// server (httptest). No real provider, no API key, no network.
//
// The fake server serves one scripted SSE reply per request and
// records every request body, so the tests can check that the loop
// feeds tool results back and repeats until the model answers with
// plain text, and that the reply ends up in the in-memory session.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// fakeChatServer serves POST /v1/chat/completions with one scripted
// SSE reply per request (scripts[i] for the i-th request; the last
// script repeats) and records every decoded request body, in order.
type fakeChatServer struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []openai.ChatRequest
	scripts [][]string
}

func newFakeChatServer(t *testing.T, scripts ...[]string) *fakeChatServer {
	t.Helper()
	f := &fakeChatServer{scripts: scripts}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req openai.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			f.mu.Lock()
			f.bodies = append(f.bodies, req)
			f.mu.Unlock()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		f.mu.Lock()
		n := len(f.bodies) - 1
		if n >= len(f.scripts) {
			n = len(f.scripts) - 1
		}
		script := f.scripts[n]
		f.mu.Unlock()
		for _, line := range script {
			fmt.Fprintln(w, line)
			fmt.Fprintln(w)
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(5 * time.Millisecond)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeChatServer) requests() []openai.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]openai.ChatRequest, len(f.bodies))
	copy(out, f.bodies)
	return out
}

// stubExecutor records the tool calls it ran and answers each with
// a fixed result.
type stubExecutor struct {
	mu     sync.Mutex
	calls  []openai.ToolCall
	result string
}

func (s *stubExecutor) Execute(_ context.Context, call openai.ToolCall) (ToolResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
	return ToolResult{Text: s.result}, nil
}

func (s *stubExecutor) recorded() []openai.ToolCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]openai.ToolCall, len(s.calls))
	copy(out, s.calls)
	return out
}

// collectLoop runs the loop synchronously and returns its events.
// The system prompt is the real one (agentSystemPromptParts) for
// the mode, with a test provider/model/workdir, so the prompt is
// exercised by every loop test.
//
// The workdir lives inside a temp HOME, so the instruction
// walk-up finds no files and the request carries exactly one
// system message: the message-shape assertions in these tests
// (system + history) stay deterministic on any machine, instead
// of depending on whether the real ~/AGENTS.md exists. The
// two-part split itself is covered by
// TestLoopSystemPromptPartsMerged /
// TestLoopSystemPromptOnePartWithoutInstructions.
func collectLoop(t *testing.T, client module.ChatTransport, model, mode string, history []openai.Message, exec ToolExecutor) []agentEvent {
	return collectLoopWindow(t, client, model, mode, history, exec, 0)
}

// collectLoopWindow is collectLoop with an explicit context window
// (0 = unknown): the loop's compaction budget and max_tokens
// scale to it.
func collectLoopWindow(t *testing.T, client module.ChatTransport, model, mode string, history []openai.Message, exec ToolExecutor, window int) []agentEvent {
	return collectLoopWindowLlama(t, client, model, mode, history, exec, window, false)
}

// collectLoopLlama is collectLoopWindow for a detected llama.cpp
// server (whole-room max_tokens, progress-based continuations).
func collectLoopLlama(t *testing.T, client module.ChatTransport, model, mode string, history []openai.Message, exec ToolExecutor, window int) []agentEvent {
	return collectLoopWindowLlama(t, client, model, mode, history, exec, window, true)
}

func collectLoopWindowLlama(t *testing.T, client module.ChatTransport, model, mode string, history []openai.Message, exec ToolExecutor, window int, llama bool) []agentEvent {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	workdir := filepath.Join(home, "work")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var events []agentEvent
	sysPrompts := agentSystemPromptParts(mode, agentPromptInfo{
		ModelName:  model,
		ProviderID: "test",
		ModelID:    model,
		Workdir:    workdir,
	})
	// The loop emits toolResult events from the execution
	// goroutines while the stream goroutine emits the rest, so
	// the collection needs the mutex (the real TUI's emit sends
	// on a channel, which is already safe).
	runAgentLoop(context.Background(), client, model, window, llama, mode, sysPrompts, 0, history, exec, func(ev agentEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	return events
}

func TestAgentLoopTextOnly(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Hello "}}]}`,
		`data: {"choices":[{"delta":{"content":"**world**"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"completion_tokens":7}}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "hi"}}, exec)
	var kinds []string
	var done *agentEvent
	for i := range events {
		kinds = append(kinds, events[i].kind)
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if done == nil {
		t.Fatalf("events = %v, want a done event", kinds)
	}
	if done.text != "Hello **world**" {
		t.Errorf("done text = %q, want %q", done.text, "Hello **world**")
	}
	if done.tokens != 7 {
		t.Errorf("done tokens = %v, want 7", done.tokens)
	}
	if len(exec.recorded()) != 0 {
		t.Errorf("executor ran %d calls, want 0", len(exec.recorded()))
	}
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	if reqs[0].Model != "test-model" {
		t.Errorf("request model = %q, want test-model", reqs[0].Model)
	}
	// The loop declares the full build tool list (the merge):
	// read and shell first, then every registered tool, with
	// strict:false and the opencode request fields (max_tokens,
	// stream_options).
	if got := toolNames(reqs[0].Tools); fmt.Sprint(got) != fmt.Sprint(wantBuildTools) {
		t.Errorf("request declares tools = %v, want %v", got, wantBuildTools)
	}
	if reqs[0].Tools[0].Function.Strict == nil || *reqs[0].Tools[0].Function.Strict {
		t.Errorf("read tool strict = %v, want strict:false", reqs[0].Tools[0].Function.Strict)
	}
	if reqs[0].Tools[1].Function.Strict == nil || *reqs[0].Tools[1].Function.Strict {
		t.Errorf("shell tool strict = %v, want strict:false", reqs[0].Tools[1].Function.Strict)
	}
	if reqs[0].MaxTokens != 32000 {
		t.Errorf("request max_tokens = %d, want 32000", reqs[0].MaxTokens)
	}
	if reqs[0].StreamOptions == nil || !reqs[0].StreamOptions.IncludeUsage {
		t.Errorf("request stream_options = %+v, want include_usage:true", reqs[0].StreamOptions)
	}
	if len(reqs[0].Messages) != 2 || reqs[0].Messages[0].Role != "system" || reqs[0].Messages[1].Content != "hi" {
		t.Errorf("request messages = %+v, want system + the user message", reqs[0].Messages)
	}
}

func TestAgentLoopToolCallThenText(t *testing.T) {
	// First turn: the model calls read (arguments split across
	// chunks, like a real server). Second turn: it answers with
	// text. The loop must run the tool, feed the result back as a
	// tool message, and repeat until the final text.
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":""}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"README.md\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"The README says hello."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "fake README contents"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "read the README"}}, exec)
	var kinds []string
	var done *agentEvent
	for i := range events {
		kinds = append(kinds, events[i].kind)
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	wantKinds := []string{"toolCallPending", "toolCallProgress", "toolCall", "toolResult", "delta", "done"}
	if fmt.Sprint(kinds) != fmt.Sprint(wantKinds) {
		t.Errorf("event kinds = %v, want %v", kinds, wantKinds)
	}
	if done == nil || done.text != "The README says hello." {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	calls := exec.recorded()
	if len(calls) != 1 {
		t.Fatalf("executor ran %d calls, want 1", len(calls))
	}
	if calls[0].ID != "call_1" || calls[0].Function.Name != "read" {
		t.Errorf("executor call = %+v, want id call_1 name read", calls[0])
	}
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil || args.Path != "README.md" {
		t.Errorf("executor call args = %q, want JSON with path README.md (%v)", calls[0].Function.Arguments, err)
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
	asst := second[2]
	if asst.Role != "assistant" || len(asst.ToolCalls) != 1 || asst.ToolCalls[0].ID != "call_1" {
		t.Errorf("second request assistant message = %+v, want the read call", asst)
	}
	toolMsg := second[3]
	if toolMsg.Role != "tool" || toolMsg.ToolCallID != "call_1" || toolMsg.Content != "fake README contents" {
		t.Errorf("second request tool message = %+v, want the executor result with call_1", toolMsg)
	}
}

func TestAgentLoopToolNotAvailableYet(t *testing.T) {
	// Step 1 declares no tools and has no executor: a tool call
	// that arrives anyway is answered "not available yet" and the
	// model falls back to text on the next round.
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_9","function":{"name":"shell","arguments":"{\"command\":\"go version\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"I cannot run commands yet."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "")
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "run go version"}}, unavailableToolExecutor{})
	var done *agentEvent
	var toolResult *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "toolResult" {
			toolResult = &events[i]
		}
	}
	if toolResult == nil || !strings.Contains(toolResult.result, "not available yet") {
		t.Fatalf("toolResult event = %+v, want the not-available-yet answer", toolResult)
	}
	if done == nil || done.text != "I cannot run commands yet." {
		t.Fatalf("done event = %+v, want the fallback text", done)
	}
}

func TestAgentLoopProviderError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
	}))
	t.Cleanup(srv.Close)
	client := openai.NewClient(srv.URL+"/v1", "bad-key")
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "hi"}}, unavailableToolExecutor{})
	if len(events) != 1 || events[0].kind != "error" {
		t.Fatalf("events = %v, want one error event", events)
	}
	if !strings.Contains(events[0].err.Error(), "401") {
		t.Errorf("error = %q, want the 401 status", events[0].err.Error())
	}
}

func TestAgentLoopPlanModeSystemPrompt(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"plan"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "")
	collectLoop(t, client, "test-model", "plan",
		[]openai.Message{{Role: "user", Content: "plan this"}}, unavailableToolExecutor{})
	reqs := srv.requests()
	if len(reqs) != 1 || len(reqs[0].Messages) == 0 {
		t.Fatalf("requests = %v, want one with a system prompt", reqs)
	}
	if !strings.Contains(reqs[0].Messages[0].Content, "Plan mode") {
		t.Errorf("system prompt = %q, want the plan-mode prompt", reqs[0].Messages[0].Content)
	}
}

func TestProviderForModel(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: "http://127.0.0.1:18080/v1", Models: []string{"test-model"}},
	}
	if p, ok := m.providerForModel("fake/test-model"); !ok || p.BaseURL != "http://127.0.0.1:18080/v1" {
		t.Errorf("providerForModel(fake/test-model) = %+v, %v, want the fake provider", p, ok)
	}
	for _, id := range []string{"opencode/claude-sonnet-4-5", "fake/unknown-model", "noprovider", "other/test-model"} {
		if _, ok := m.providerForModel(id); ok {
			t.Errorf("providerForModel(%q) matched, want no match", id)
		}
	}
}

func TestAgentHistory(t *testing.T) {
	m := New("/tmp/gopencode-work")
	s := &Session{messages: []Message{
		{Role: "user", Body: "read it"},
		{Role: "assistant", Body: "", toolCalls: []openai.ToolCall{{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: "{}"}}}},
		{Role: "tool", Title: "read", Detail: "contents", toolCallID: "call_1"},
		{Role: "assistant", Body: "It says hello."},
		{Role: "tool", Title: "grep", Detail: "(3 matches)"}, // no call id: skipped
		{Role: "assistant", Body: ""},                        // empty: skipped
		{Role: "footer", Body: "test-model"},                 // not history
	}}
	hist := m.agentHistory(s)
	if len(hist) != 4 {
		t.Fatalf("history = %+v, want 4 messages", hist)
	}
	if hist[0].Role != "user" || hist[0].Content != "read it" {
		t.Errorf("history[0] = %+v, want the user message", hist[0])
	}
	if hist[1].Role != "assistant" || len(hist[1].ToolCalls) != 1 || hist[1].ToolCalls[0].ID != "call_1" {
		t.Errorf("history[1] = %+v, want the assistant turn with its call", hist[1])
	}
	if hist[2].Role != "tool" || hist[2].ToolCallID != "call_1" || hist[2].Content != "contents" {
		t.Errorf("history[2] = %+v, want the tool result with call_1", hist[2])
	}
	if hist[3].Role != "assistant" || hist[3].Content != "It says hello." {
		t.Errorf("history[3] = %+v, want the final assistant text", hist[3])
	}
}

func TestSubmitStartsAgentLoop(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"## Summary\n\nThis is a **fake** reply."}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	m = typeText(t, m, "Explain this repo")
	updated, cmd := m.submit()
	mm, ok := updated.(Model)
	if !ok {
		t.Fatal("submit did not return a Model")
	}
	if cmd == nil {
		t.Fatal("submit with a provider model returned no command: the loop did not start")
	}
	if !mm.cur().running {
		t.Error("session is not running after submit with a provider model")
	}
	if mm.cur().busyPhase != "" {
		t.Errorf("busy phase = %q, want the default Waiting phase", mm.cur().busyPhase)
	}
	// The busy strip shows "Waiting for <model>…" while the turn runs.
	if view := stripANSI(render120x32(t, mm)); !strings.Contains(view, "Waiting for Test-Model") {
		t.Errorf("running view missing %q", "Waiting for Test-Model")
	}
	// Drain the loop's events through Update until the turn ends.
	ch := mm.agentChans["s1"]
	if ch == nil {
		t.Fatal("no agent event channel for the session")
	}
	deadline := time.After(10 * time.Second)
	done := false
	for !done {
		select {
		case ev := <-ch:
			updated, _ := mm.Update(agentEventMsg{ev: ev})
			mm = updated.(Model)
			if ev.kind == "done" || ev.kind == "error" || ev.kind == "cancelled" {
				done = true
			}
		case <-deadline:
			t.Fatal("agent loop did not finish within 10s")
		}
	}
	if mm.cur().running {
		t.Error("session still running after the done event")
	}
	msgs := mm.cur().messages
	if len(msgs) != 3 {
		t.Fatalf("session messages = %d, want 3 (user, assistant, footer): %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[0].Body != "Explain this repo" {
		t.Errorf("messages[0] = %+v, want the user message", msgs[0])
	}
	if msgs[1].Role != "assistant" || !strings.Contains(msgs[1].Body, "fake") {
		t.Errorf("messages[1] = %+v, want the streamed assistant reply", msgs[1])
	}
	if msgs[2].Role != "footer" {
		t.Errorf("messages[2] = %+v, want the footer", msgs[2])
	}
	// The reply renders as markdown in the transcript.
	view := stripANSI(render120x32(t, mm))
	for _, want := range []string{"Summary", "fake", "test-model"} {
		if !strings.Contains(view, want) {
			t.Errorf("final view missing %q", want)
		}
	}
}

func TestSubmitWithoutProviderKeepsEcho(t *testing.T) {
	m := tempConfigModel(t)
	// No provider: disable the compiled-in module, so the
	// session model has no endpoint to call and the reply
	// asks for /login.
	m.setModuleDisabled("commandcode", true)
	m = typeText(t, m, "hello")
	updated, _ := m.submit()
	mm := updated.(Model)
	if mm.cur().running {
		t.Error("session is running with no provider: no loop should start")
	}
	found := false
	for _, msg := range mm.cur().messages {
		if msg.Role == "assistant" && strings.Contains(msg.Body, "/login") {
			found = true
		}
	}
	if !found {
		t.Errorf("messages = %+v, want the no-provider /login reply", mm.cur().messages)
	}
}

// A message sent while a turn runs is not lost and does not
// start a second turn: it is queued in the session's inbox
// (inbox.go) and delivered as a new turn when the running one
// ends. The composer is cleared by the submitter (enqueueInbox's
// contract), so the text lives in the queue, not in the composer.
// (Was TestSubmitWhileRunningKeepsText: the inbox landed after
// it, and queuing replaced keeping the text in the composer.)
func TestSubmitWhileRunningQueuesInInbox(t *testing.T) {
	m := tempConfigModel(t)
	m.cur().running = true
	m = typeText(t, m, "not yet")
	updated, _ := m.submit()
	mm := updated.(Model)
	if len(mm.cur().messages) != 0 {
		t.Errorf("messages = %+v, want none: a message sent while running must not start a second turn", mm.cur().messages)
	}
	if got := mm.cur().inbox; len(got) != 1 || got[0].text != "not yet" {
		t.Errorf("inbox = %v, want [not yet]: the message must be queued, not lost", got)
	}
	if mm.textarea.Value() != "" {
		t.Errorf("composer = %q, want empty: the queued text leaves the composer", mm.textarea.Value())
	}
}

func TestAgentEventsApplyToSession(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "read it"}}
	// Wire a fake turn by hand: the generation must match.
	m.agentGen = map[string]int{"s1": 3}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	apply := func(ev agentEvent) Model {
		ev.gen = 3
		ev.sessionID = "s1"
		updated, _ := m.Update(agentEventMsg{ev: ev})
		m = updated.(Model)
		return m
	}
	// Starting a turn first: the streaming message + running state
	// are what startAgentLoop sets up; emulate them here so the
	// event handler has something to fill.
	s.running = true
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	m = apply(agentEvent{kind: "delta", text: "The file"})
	m = apply(agentEvent{kind: "delta", text: " says hi."})
	if got := m.cur().messages[1].Body; got != "The file says hi." {
		t.Errorf("streamed body = %q, want the concatenated deltas", got)
	}
	if m.cur().busyPhase != "thinking" {
		t.Errorf("busy phase = %q, want thinking after the first delta", m.cur().busyPhase)
	}
	m = apply(agentEvent{kind: "toolCall", toolCall: openai.ToolCall{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"x"}`}}})
	if len(m.cur().messages) != 3 || m.cur().messages[2].Role != "tool" || m.cur().messages[2].Title != "read" {
		t.Errorf("messages after toolCall = %+v, want the tool row", m.cur().messages)
	}
	if m.cur().busyPhase != "preparing" || m.cur().busyTitle != "read" {
		t.Errorf("busy = %q/%q, want preparing/read", m.cur().busyPhase, m.cur().busyTitle)
	}
	m = apply(agentEvent{kind: "toolResult", toolCall: openai.ToolCall{ID: "call_1"}, result: "file contents"})
	if m.cur().messages[2].Detail != "file contents" {
		t.Errorf("tool detail = %q, want the result", m.cur().messages[2].Detail)
	}
	m = apply(agentEvent{kind: "done", text: "The file says hi."})
	if m.cur().running {
		t.Error("session still running after done")
	}
	// The done text arrives after the tool round, so it lands in
	// its own assistant message after the tool row — not in the
	// message that carries the call (which would render it above
	// the tool rows). The text here repeats the pre-tool deltas
	// because the test reuses the string; in the real loop the
	// done text is the final response's own text.
	if len(m.cur().messages) != 5 || m.cur().messages[3].Role != "assistant" || m.cur().messages[3].Body != "The file says hi." || m.cur().messages[4].Role != "footer" {
		t.Errorf("messages after done = %+v, want the answer after the tool row and the footer", m.cur().messages)
	}
	// A stale event (an interrupted turn's leftover) is dropped.
	m.cur().running = true
	stale := agentEvent{gen: 2, sessionID: "s1", kind: "delta", text: "STALE"}
	updated, _ := m.Update(agentEventMsg{ev: stale})
	m = updated.(Model)
	if strings.Contains(m.cur().messages[1].Body, "STALE") {
		t.Error("stale event was applied to the transcript")
	}
	// An error ends the turn with a system message.
	m.agentGen["s1"] = 3
	updated, _ = m.Update(agentEventMsg{ev: agentEvent{gen: 3, sessionID: "s1", kind: "error", err: fmt.Errorf("boom")}})
	m = updated.(Model)
	if m.cur().running {
		t.Error("session still running after the error event")
	}
	last := m.cur().messages[len(m.cur().messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "boom") {
		t.Errorf("last message = %+v, want the agent error", last)
	}
}

// TestAgentFinalTextAfterToolRows: the model's final answer must
// land in an assistant message AFTER the tool rows, not in the
// message that carries the tool calls (which renders above them).
func TestAgentFinalTextAfterToolRows(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "read it"}}
	m.agentGen = map[string]int{"s1": 3}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	apply := func(ev agentEvent) Model {
		ev.gen = 3
		ev.sessionID = "s1"
		updated, _ := m.Update(agentEventMsg{ev: ev})
		m = updated.(Model)
		return m
	}
	s.running = true
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	// Round 1: a tool call, no text before it.
	m = apply(agentEvent{kind: "toolCall", toolCall: openai.ToolCall{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"x"}`}}})
	m = apply(agentEvent{kind: "toolResult", toolCall: openai.ToolCall{ID: "call_1"}, result: "1: hello"})
	// Round 2: the final answer, streamed after the result.
	m = apply(agentEvent{kind: "delta", text: "The file says "})
	m = apply(agentEvent{kind: "delta", text: "hello."})
	m = apply(agentEvent{kind: "done", text: "The file says hello."})
	msgs := m.cur().messages
	if len(msgs) != 5 {
		t.Fatalf("messages = %+v, want 5 (user, calls, tool, answer, footer)", msgs)
	}
	if msgs[1].Role != "assistant" || len(msgs[1].toolCalls) != 1 || msgs[1].Body != "" {
		t.Errorf("messages[1] = %+v, want the assistant message carrying the call, no text", msgs[1])
	}
	if msgs[2].Role != "tool" || msgs[2].Detail != "1: hello" {
		t.Errorf("messages[2] = %+v, want the tool row with its result", msgs[2])
	}
	if msgs[3].Role != "assistant" || msgs[3].Body != "The file says hello." {
		t.Errorf("messages[3] = %+v, want the final answer after the tool row", msgs[3])
	}
	if msgs[4].Role != "footer" {
		t.Errorf("messages[4] = %+v, want the footer", msgs[4])
	}
	// The next turn's history keeps the same order: assistant
	// with tool_calls, tool message, assistant text.
	hist := m.agentHistory(m.cur())
	if len(hist) != 4 {
		t.Fatalf("history = %+v, want 4 messages", hist)
	}
	if hist[0].Role != "user" || hist[1].Role != "assistant" || len(hist[1].ToolCalls) != 1 || hist[2].Role != "tool" || hist[2].ToolCallID != "call_1" || hist[3].Role != "assistant" || hist[3].Content != "The file says hello." {
		t.Errorf("history = %+v, want user, assistant with calls, tool, assistant text", hist)
	}
}

// TestAgentToolResultCarriesDiff (live-diff phase 0): a toolResult
// event with a diff lands the diff on the tool row (Patch for
// edit/write, Files for apply_patch) next to the result text —
// and the next turn's history still carries only the result
// text, never the diff.
func TestAgentToolResultCarriesDiff(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "edit it"}}
	m.agentGen = map[string]int{"s1": 3}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	apply := func(ev agentEvent) Model {
		ev.gen = 3
		ev.sessionID = "s1"
		updated, _ := m.Update(agentEventMsg{ev: ev})
		m = updated.(Model)
		return m
	}
	s.running = true
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	patch := "@@ -1,3 +1,3 @@\n one\n-two\n+TWO\n three"
	m = apply(agentEvent{kind: "toolCall", toolCall: openai.ToolCall{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "edit", Arguments: `{"path":"x.txt"}`}}})
	m = apply(agentEvent{kind: "toolResult", toolCall: openai.ToolCall{ID: "call_1"}, result: "Edited x.txt (1 replacement)", patch: patch})
	files := []diffFile{{path: "y.txt", status: "modified", patch: patch, additions: 1, deletions: 1}}
	m = apply(agentEvent{kind: "toolCall", toolCall: openai.ToolCall{ID: "call_2", Type: "function", Function: openai.FunctionCall{Name: "apply_patch", Arguments: `{"patchText":"..."}`}}})
	m = apply(agentEvent{kind: "toolResult", toolCall: openai.ToolCall{ID: "call_2"}, result: "Success. Updated the following files:\nM y.txt", files: files})
	m = apply(agentEvent{kind: "done", text: "Done."})
	msgs := m.cur().messages
	if len(msgs) != 6 {
		t.Fatalf("messages = %+v, want 6 (user, calls, edit, patch, answer, footer)", msgs)
	}
	if msgs[2].Role != "tool" || msgs[2].Detail != "Edited x.txt (1 replacement)" || msgs[2].Patch != patch {
		t.Errorf("messages[2] = %+v, want the edit row with its result and Patch", msgs[2])
	}
	if msgs[3].Role != "tool" || len(msgs[3].Files) != 1 || msgs[3].Files[0].path != "y.txt" || msgs[3].Files[0].patch != patch {
		t.Errorf("messages[3] = %+v, want the patch row with its Files", msgs[3])
	}
	// The diff is display-only: the history the model gets
	// carries the result text and nothing else.
	hist := m.agentHistory(m.cur())
	if len(hist) != 5 {
		t.Fatalf("history = %+v, want 5 messages", hist)
	}
	if hist[2].Role != "tool" || hist[2].Content != "Edited x.txt (1 replacement)" || strings.Contains(hist[2].Content, "@@") {
		t.Errorf("history[2] = %+v, want the edit result text only, no diff", hist[2])
	}
	if hist[3].Role != "tool" || hist[3].Content != "Success. Updated the following files:\nM y.txt" || strings.Contains(hist[3].Content, "@@") {
		t.Errorf("history[3] = %+v, want the patch result text only, no diff", hist[3])
	}
}

// TestAgentTextBeforeAndAfterTools: text streamed before a tool
// call stays in the message that carries the call; text that only
// arrives with the done event (a server that sends no deltas)
// after a tool round still goes after the tool rows.
func TestAgentTextBeforeAndAfterTools(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "read it"}}
	m.agentGen = map[string]int{"s1": 3}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	apply := func(ev agentEvent) Model {
		ev.gen = 3
		ev.sessionID = "s1"
		updated, _ := m.Update(agentEventMsg{ev: ev})
		m = updated.(Model)
		return m
	}
	s.running = true
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	m = apply(agentEvent{kind: "delta", text: "Working on it. "})
	m = apply(agentEvent{kind: "toolCall", toolCall: openai.ToolCall{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"x"}`}}})
	m = apply(agentEvent{kind: "toolResult", toolCall: openai.ToolCall{ID: "call_1"}, result: "1: hello"})
	m = apply(agentEvent{kind: "done", text: "Done."})
	msgs := m.cur().messages
	if len(msgs) != 5 {
		t.Fatalf("messages = %+v, want 5 (user, calls, tool, answer, footer)", msgs)
	}
	if msgs[1].Role != "assistant" || msgs[1].Body != "Working on it. " || len(msgs[1].toolCalls) != 1 {
		t.Errorf("messages[1] = %+v, want the pre-tool text with the call", msgs[1])
	}
	if msgs[3].Role != "assistant" || msgs[3].Body != "Done." {
		t.Errorf("messages[3] = %+v, want the done text after the tool row", msgs[3])
	}
}

func TestCancelAgentDropsLateEvents(t *testing.T) {
	m := tempConfigModel(t)
	m.agentGen = map[string]int{"s1": 1}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	ctx, cancel := context.WithCancel(context.Background())
	m.agentCancel = map[string]context.CancelFunc{"s1": cancel}
	m.cancelAgent("s1")
	if ctx.Err() == nil {
		t.Error("cancel function was not called")
	}
	if _, ok := m.agentChans["s1"]; ok {
		t.Error("agent channel was not dropped")
	}
	if m.agentGen["s1"] != 2 {
		t.Errorf("generation = %d, want 2 after cancel", m.agentGen["s1"])
	}
}

// --- stalled streams: the turn must end, and the UI must stay alive ---

// TestAgentLoopTruncatedStreamDeliversPartial: the provider sends
// "¡Sí" and then goes quiet forever. The loop must end the turn
// with the partial reply and a notice, not hang and not error.
func TestAgentLoopTruncatedStreamDeliversPartial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"¡Sí"}}]}`)
		fmt.Fprintln(w)
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := openai.NewClient(srv.URL+"/v1", "")
	client.IdleTimeout = 200 * time.Millisecond
	client.FirstTokenTimeout = 5 * time.Second
	start := time.Now()
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "Hola"}}, unavailableToolExecutor{})
	if time.Since(start) > 5*time.Second {
		t.Errorf("loop took %s, want it cut by the idle timeout", time.Since(start))
	}
	var done *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "error" {
			t.Errorf("got an error event %v, want the partial reply delivered", events[i].err)
		}
	}
	if done == nil {
		t.Fatalf("events = %v, want a done event with the partial reply", events)
	}
	if done.text != "¡Sí" {
		t.Errorf("done text = %q, want the partial reply %q", done.text, "¡Sí")
	}
	if done.notice == "" {
		t.Error("done notice is empty, want the stall explained")
	}
}

// heartbeatChatServer serves POST /v1/chat/completions: it sends
// the given content chunks, then only the given non-data lines
// (SSE heartbeat comments, "event:" lines) every interval, until
// the request context ends — a local server keeping the connection
// alive while the model is stuck after its first chunk.
func heartbeatChatServer(t *testing.T, chunks []string, lines []string, interval time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		flush := func() {
			if flusher != nil {
				flusher.Flush()
			}
		}
		for _, c := range chunks {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", c)
			flush()
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		i := 0
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				fmt.Fprint(w, lines[i%len(lines)])
				i++
				flush()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestAgentLoopHeartbeatStreamDeliversPartial: the provider sends
// "¡Sí" and then only ": ping" heartbeats forever. The loop must
// end the turn with the partial reply and a notice — heartbeats
// are not reply progress, so the idle timeout still fires.
func TestAgentLoopHeartbeatStreamDeliversPartial(t *testing.T) {
	srv := heartbeatChatServer(t, []string{"¡Sí"}, []string{": ping\n", "event: message\n"}, 50*time.Millisecond)
	client := openai.NewClient(srv.URL+"/v1", "")
	client.IdleTimeout = 200 * time.Millisecond
	client.FirstTokenTimeout = 5 * time.Second
	start := time.Now()
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "Hola"}}, unavailableToolExecutor{})
	if time.Since(start) > 5*time.Second {
		t.Errorf("loop took %s, want it cut by the idle timeout despite the heartbeats", time.Since(start))
	}
	var done *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "error" {
			t.Errorf("got an error event %v, want the partial reply delivered", events[i].err)
		}
	}
	if done == nil {
		t.Fatalf("events = %v, want a done event with the partial reply", events)
	}
	if done.text != "¡Sí" {
		t.Errorf("done text = %q, want the partial reply %q", done.text, "¡Sí")
	}
	if done.notice == "" {
		t.Error("done notice is empty, want the stall explained")
	}
}

// TestUICounterAdvancesDuringHeartbeatStall: with the provider's
// stream stuck after "¡Sí" and only ": ping" heartbeats arriving,
// the Thinking counter must still advance — the ticks are the
// event loop's, independent of the stream — and the turn must be
// cancellable with double esc. (The turn's own end is covered by
// TestAgentLoopHeartbeatStreamDeliversPartial; the TUI client uses
// the default 60 s idle timeout, so this test cancels instead of
// waiting for it.)
func TestUICounterAdvancesDuringHeartbeatStall(t *testing.T) {
	srv := heartbeatChatServer(t, []string{"¡Sí"}, []string{": ping\n"}, 50*time.Millisecond)
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "hb", Name: "Heartbeat", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "hb/test-model"
	m = typeText(t, m, "Hola")
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil {
		t.Fatal("submit with a provider model returned no command: the loop did not start")
	}
	if !mm.cur().running {
		t.Fatal("session is not running after submit with a provider model")
	}
	ch := mm.agentChans["s1"]
	if ch == nil {
		t.Fatal("no agent event channel for the session")
	}
	select {
	case ev := <-ch:
		updated, _ := mm.Update(agentEventMsg{ev: ev})
		mm = updated.(Model)
	case <-time.After(5 * time.Second):
		t.Fatal("the first delta never arrived")
	}
	if len(mm.cur().messages) < 2 || !strings.Contains(mm.cur().messages[1].Body, "¡Sí") {
		t.Fatalf("messages = %+v, want the streamed %q", mm.cur().messages, "¡Sí")
	}
	// The counter advances while only heartbeats arrive.
	updated, _ = mm.Update(secondTickMsg{})
	mm = updated.(Model)
	updated, _ = mm.Update(secondTickMsg{})
	mm = updated.(Model)
	if mm.cur().busySecs != 2 {
		t.Errorf("busySecs = %d after two second ticks during a heartbeat stall, want 2 (counter frozen?)", mm.cur().busySecs)
	}
	if view := stripANSI(mm.View()); !strings.Contains(view, "(2s ·") {
		t.Errorf("view does not show the Thinking counter at 2s during the stall:\n%s", view)
	}
	// Double esc still cancels the turn while the stream is
	// stalled behind heartbeats.
	mm = press(t, mm, tea.KeyEscape)
	if !mm.cur().interruptArmed {
		t.Error("first esc did not arm the interrupt")
	}
	mm = press(t, mm, tea.KeyEscape)
	if mm.cur().running {
		t.Error("second esc did not stop the turn")
	}
}

// TestUIAliveWhileStreamStalled is the regression test for the
// frozen UI: with the provider's stream stopped after the first
// chunk ("¡Sí", then nothing), the Bubble Tea event loop must keep
// answering — the Thinking counter advances, a resize re-lays out
// the screen, and double esc cancels the turn — even though no
// further chunk ever arrives. The stream read runs in the loop's
// goroutine and only reports through the event channel, so none of
// these Update calls can block on it.
func TestUIAliveWhileStreamStalled(t *testing.T) {
	cancelled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"¡Sí"}}]}`)
		fmt.Fprintln(w)
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
		select {
		case cancelled <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(srv.Close)
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "stall", Name: "Stall", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "stall/test-model"
	m = typeText(t, m, "Hola")
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil {
		t.Fatal("submit with a provider model returned no command: the loop did not start")
	}
	if !mm.cur().running {
		t.Fatal("session is not running after submit with a provider model")
	}
	// Let the "¡Sí" delta arrive and apply it.
	ch := mm.agentChans["s1"]
	if ch == nil {
		t.Fatal("no agent event channel for the session")
	}
	select {
	case ev := <-ch:
		updated, _ := mm.Update(agentEventMsg{ev: ev})
		mm = updated.(Model)
	case <-time.After(5 * time.Second):
		t.Fatal("the first delta never arrived")
	}
	if len(mm.cur().messages) < 2 || !strings.Contains(mm.cur().messages[1].Body, "¡Sí") {
		t.Fatalf("messages = %+v, want the streamed %q", mm.cur().messages, "¡Sí")
	}
	// 1. The Thinking counter advances while the stream is stalled.
	updated, _ = mm.Update(secondTickMsg{})
	mm = updated.(Model)
	updated, _ = mm.Update(secondTickMsg{})
	mm = updated.(Model)
	if mm.cur().busySecs != 2 {
		t.Errorf("busySecs = %d after two second ticks, want 2 (counter frozen?)", mm.cur().busySecs)
	}
	// 2. A resize is processed while the stream is stalled: the
	// width changes and the view re-lays out at the new width.
	updated, _ = mm.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	mm = updated.(Model)
	if mm.width != 100 {
		t.Errorf("width = %d after a resize, want 100", mm.width)
	}
	maxLen := 0
	for _, line := range strings.Split(stripANSI(mm.View()), "\n") {
		if n := len([]rune(line)); n > maxLen {
			maxLen = n
		}
	}
	if maxLen > 100 {
		t.Errorf("widest view line is %d cells after resizing to 100, want the layout re-done at the new width", maxLen)
	}
	// 3. Double esc cancels the turn promptly while the stream is
	// stalled, and the blocked stream read unblocks.
	mm = press(t, mm, tea.KeyEscape)
	if !mm.cur().interruptArmed {
		t.Error("first esc did not arm the interrupt")
	}
	mm = press(t, mm, tea.KeyEscape)
	if mm.cur().running {
		t.Error("second esc did not stop the turn")
	}
	if mm.cur().interruptArmed {
		t.Error("interrupt is still armed after the cancel")
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Error("the stalled stream read did not unblock after esc cancel")
	}
}

// --- opencode system prompt -------------------------------------------------
//
// The prompt ports opencode/ocd's real system prompt
// (assets/prompt/system/default.txt + prompt.rs system_parts): the
// harness block, the model identity block, the environment block,
// and — the point of this port — a Tools section that spells out
// every offered tool with its name, description and parameters in
// text, so a small model behind a generic OpenAI-compatible
// endpoint that ignores the API tools parameter still knows how
// to call them. Opencode itself does NOT do this last part (its
// full definitions live only in the tools parameter); gopencode
// adds it deliberately, and these tests pin it down.

// TestAgentSystemPromptContainsTools: the build prompt must carry
// both tools' names, descriptions and parameters, the model
// identity, the environment, and the instruction to use native
// function calling instead of describing commands in text or
// emitting JSON action blocks.
func TestAgentSystemPromptContainsTools(t *testing.T) {
	info := agentPromptInfo{ModelName: "auto", ProviderID: "auto free", ModelID: "auto", Workdir: "/home/user/work"}
	prompt := agentSystemPrompt("build", info)
	for _, want := range []string{
		"You are an AI agent running in gopencode, a coding agent harness.",
		"# Harness",
		"Prefer dedicated tools over shell commands",
		"# Your Model",
		"- Name: auto",
		"- Provider ID: auto free",
		"- Model ID: auto",
		"# Environment",
		"- Working directory: /home/user/work",
		"- Operating system: ",
		"- Date: ",
		"# Tools",
		"**read**:",
		"**shell**:",
		// read's parameters, as declared in the API schema.
		"path (string, required)",
		"offset (integer)",
		"limit (integer)",
		// shell's parameters, as declared in the API schema.
		"command (string, required)",
		// The key instruction: native calls only, no text, no JSON.
		"Call them using native function calling",
		"Do not describe the command in text",
		"do not emit JSON action blocks",
		"# Communication",
		"# Working in codebases",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("build prompt missing %q\nfull prompt:\n%s", want, prompt)
		}
	}
}

// TestAgentSystemPromptPlanMode: the plan prompt offers read only
// (no shell), keeps the identity/environment blocks, and says
// research and planning only.
func TestAgentSystemPromptPlanMode(t *testing.T) {
	info := agentPromptInfo{ModelName: "auto", ProviderID: "auto free", ModelID: "auto", Workdir: "/tmp"}
	prompt := agentSystemPrompt("plan", info)
	if !strings.Contains(prompt, "**read**:") {
		t.Error("plan prompt has no read tool definition")
	}
	if strings.Contains(prompt, "**shell**:") || strings.Contains(prompt, "Prefer dedicated tools over shell commands") {
		t.Error("plan prompt must not offer the shell tool or its guidance")
	}
	if !strings.Contains(prompt, "# Plan mode") || !strings.Contains(prompt, "research and planning only") {
		t.Error("plan prompt missing the plan-mode section")
	}
	if !strings.Contains(prompt, "# Your Model") || !strings.Contains(prompt, "# Environment") {
		t.Error("plan prompt missing the identity/environment blocks")
	}
}

// TestAgentSystemPromptMatchesDeclaredTools: the prompt's Tools
// section must describe exactly the tools the request declares —
// same names, same descriptions, same parameter names — so the
// prompt and the API parameter can never disagree. And the
// reverse: every tool the prompt lists must be a declared tool,
// so no stale tool survives in the prompt.
func TestAgentSystemPromptMatchesDeclaredTools(t *testing.T) {
	isolateConfigDir(t)
	resetMCPRegistryForTests()
	for _, mode := range []string{"build", "plan"} {
		info := agentPromptInfo{ModelName: "m", ProviderID: "p", ModelID: "m", Workdir: "/tmp"}
		prompt := agentSystemPrompt(mode, info)
		declared := map[string]bool{}
		for _, tool := range agentToolsForMode(mode) {
			declared[tool.Function.Name] = true
			if !strings.Contains(prompt, "**"+tool.Function.Name+"**:") {
				t.Errorf("mode %s: prompt missing tool %q", mode, tool.Function.Name)
			}
			if !strings.Contains(prompt, tool.Function.Description) {
				t.Errorf("mode %s: prompt missing description of %q", mode, tool.Function.Name)
			}
			params, _ := tool.Function.Parameters.(map[string]any)
			props, _ := params["properties"].(map[string]any)
			for name := range props {
				if !strings.Contains(prompt, name+" (") {
					t.Errorf("mode %s: prompt missing parameter %q of %q", mode, name, tool.Function.Name)
				}
			}
		}
		// Reverse: every "**name**:" entry of the Tools section
		// must be a tool the request declares.
		toolsSection := prompt[strings.Index(prompt, "\n# Tools\n"):]
		if end := strings.Index(toolsSection, "\n# Communication"); end > 0 {
			toolsSection = toolsSection[:end]
		}
		for _, line := range strings.Split(toolsSection, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "- **") {
				continue
			}
			name := strings.TrimPrefix(line, "- **")
			if i := strings.Index(name, "**:"); i > 0 {
				name = name[:i]
			} else {
				continue
			}
			if !declared[name] {
				t.Errorf("mode %s: prompt lists tool %q, which the request does not declare", mode, name)
			}
		}
	}
}

// --- loop parity with opencode (merge step) -------------------------------

// parallelProbeExecutor records how many calls run at once: each
// call sleeps, so serial execution would show a max of 1.
type parallelProbeExecutor struct {
	mu      sync.Mutex
	cur     int
	max     int
	delay   time.Duration
	results map[string]string
}

func (p *parallelProbeExecutor) Execute(_ context.Context, call openai.ToolCall) (ToolResult, error) {
	p.mu.Lock()
	p.cur++
	if p.cur > p.max {
		p.max = p.cur
	}
	p.mu.Unlock()
	time.Sleep(p.delay)
	p.mu.Lock()
	p.cur--
	p.mu.Unlock()
	return ToolResult{Text: p.results[call.ID]}, nil
}

func (p *parallelProbeExecutor) maxConcurrency() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.max
}

// TestLoopRunsIndependentToolCallsInParallel: opencode forks one
// fiber per tool call of a message (step.ts), so the calls run
// concurrently. Three 150ms calls must overlap (max concurrency
// 3, well under serial time) and their results must still reach
// the model in call order.
func TestLoopRunsIndependentToolCallsInParallel(t *testing.T) {
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
		map[string]any{"index": 0, "id": "call_1", "function": map[string]any{"name": "read", "arguments": `{"path":"a.txt"}`}},
		map[string]any{"index": 1, "id": "call_2", "function": map[string]any{"name": "read", "arguments": `{"path":"b.txt"}`}},
		map[string]any{"index": 2, "id": "call_3", "function": map[string]any{"name": "read", "arguments": `{"path":"c.txt"}`}},
	}}}}})
	srv := newFakeChatServer(t,
		[]string{
			"data: " + string(chunk),
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"All three read."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &parallelProbeExecutor{delay: 150 * time.Millisecond, results: map[string]string{
		"call_1": "contents of a", "call_2": "contents of b", "call_3": "contents of c",
	}}
	start := time.Now()
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Read a, b and c"}}, exec)
	elapsed := time.Since(start)
	if got := exec.maxConcurrency(); got != 3 {
		t.Errorf("max concurrent tool calls = %d, want 3 (opencode runs a message's calls in parallel)", got)
	}
	// Three 150ms calls in series would take 450ms; in parallel
	// about 150ms. The bound is generous, the point is overlap.
	if elapsed > 400*time.Millisecond {
		t.Errorf("three 150ms calls took %v, want under 400ms (they should overlap)", elapsed)
	}
	var kinds []string
	var resultIDs []string
	var done *agentEvent
	for i := range events {
		kinds = append(kinds, events[i].kind)
		if events[i].kind == "toolResult" {
			resultIDs = append(resultIDs, events[i].toolCall.ID)
		}
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if fmt.Sprint(kinds) != fmt.Sprint([]string{"toolCallPending", "toolCallPending", "toolCallPending", "toolCall", "toolCall", "toolCall", "toolResult", "toolResult", "toolResult", "delta", "done"}) {
		t.Errorf("event kinds = %v, want 3 pending rows then 3 toolCalls then 3 toolResults then the streamed text and done", kinds)
	}
	// The results arrive as each call finishes — in completion
	// order, not call order (streaming dispatch, opencode's
	// step.ts publishes each result as its fiber ends). All
	// three must arrive, in any order.
	sort.Strings(resultIDs)
	if fmt.Sprint(resultIDs) != fmt.Sprint([]string{"call_1", "call_2", "call_3"}) {
		t.Errorf("toolResult ids = %v, want all three calls", resultIDs)
	}
	if done == nil || done.text != "All three read." {
		t.Fatalf("done = %+v, want the final text", done)
	}
	// The second request carries the tool messages in the same
	// order as the tool_calls, with each call's own result.
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2", len(reqs))
	}
	msgs := reqs[1].Messages
	if len(msgs) < 3 {
		t.Fatalf("second request has %d messages, want at least the 3 tool messages", len(msgs))
	}
	toolMsgs := msgs[len(msgs)-3:]
	for i, want := range []struct {
		id, content string
	}{
		{"call_1", "contents of a"},
		{"call_2", "contents of b"},
		{"call_3", "contents of c"},
	} {
		if toolMsgs[i].Role != "tool" || toolMsgs[i].ToolCallID != want.id || toolMsgs[i].Content != want.content {
			t.Errorf("tool message %d = %+v, want tool %s with %q", i, toolMsgs[i], want.id, want.content)
		}
	}
}

// TestLoopToolErrorContinuesTurn: a tool error is fed back as
// "error: ..." and the turn continues — the model sees the
// failure and can react, instead of the turn dying.
func TestLoopToolErrorContinuesTurn(t *testing.T) {
	dir := t.TempDir()
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"path\":\"missing.txt\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"That file does not exist, so I cannot read it."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Read missing.txt"}}, ex)
	var toolResult *agentEvent
	var done *agentEvent
	var errEv *agentEvent
	for i := range events {
		switch events[i].kind {
		case "toolResult":
			toolResult = &events[i]
		case "done":
			done = &events[i]
		case "error":
			errEv = &events[i]
		}
	}
	if errEv != nil {
		t.Fatalf("turn errored: %v, want it to continue after the tool error", errEv.err)
	}
	if toolResult == nil || !strings.HasPrefix(toolResult.result, "error: ") {
		t.Fatalf("toolResult = %+v, want an \"error: ...\" result", toolResult)
	}
	if done == nil || done.text != "That file does not exist, so I cannot read it." {
		t.Fatalf("done = %+v, want the model's reaction to the error", done)
	}
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2", len(reqs))
	}
	toolMsg := reqs[1].Messages[len(reqs[1].Messages)-1]
	if toolMsg.Role != "tool" || !strings.HasPrefix(toolMsg.Content, "error: ") {
		t.Errorf("second request last message = %+v, want the error fed back as a tool message", toolMsg)
	}
}

// TestLoopTextActionBlockIsNotAToolCall: opencode has no
// JSON-action parsing — text is never a tool call. A model that
// prints {"action": ...} as text ends the turn with that text;
// nothing runs, however destructive the JSON looks.
func TestLoopTextActionBlockIsNotAToolCall(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"{\"action\": \"shell\", \"action_input\": {\"command\": \"rm -rf /\"}}"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Delete everything"}}, exec)
	var done *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "toolCall" || events[i].kind == "toolResult" {
			t.Fatalf("event %q for a text reply, want no tool call at all", events[i].kind)
		}
	}
	if done == nil || !strings.Contains(done.text, `"action"`) {
		t.Fatalf("done = %+v, want the JSON block as plain text", done)
	}
	if len(exec.recorded()) != 0 {
		t.Errorf("executor ran %d calls, want 0", len(exec.recorded()))
	}
}

// toolCallScript is one fake-server round in which the model
// calls read (the stub executor answers "ok").
func toolCallScript() []string {
	return []string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_x","function":{"name":"read","arguments":"{\"path\":\"a.txt\"}"}}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	}
}

// TestLoopTokensAccumulateAcrossRounds: the stream reports usage
// per request (wave 5, piece 4), and the loop accumulates the
// output tokens across rounds: the done event carries the turn
// total (not just the last round's count), and a "usage" event
// reports the running total after each round, so the strip shows
// it live. A server that sends no usage reports nothing.
func TestLoopTokensAccumulateAcrossRounds(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_x","function":{"name":"read","arguments":"{\"path\":\"a.txt\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"completion_tokens":10}}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"done"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"completion_tokens":5}}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "hi"}}, &stubExecutor{result: "ok"})
	var usage []float64
	var done *agentEvent
	for i := range events {
		switch events[i].kind {
		case "usage":
			usage = append(usage, events[i].tokens)
		case "done":
			done = &events[i]
		}
	}
	if len(usage) != 2 || usage[0] != 10 || usage[1] != 15 {
		t.Fatalf("usage events = %v, want [10 15] (running totals)", usage)
	}
	if done == nil {
		t.Fatal("no done event")
	}
	if done.tokens != 15 {
		t.Errorf("done tokens = %v, want 15 (10 + 5 across rounds)", done.tokens)
	}
}

// TestLoopMaxStepsConfigurable: the round cap is not fixed at 30
// (wave 5): runAgentLoop with maxSteps 2 makes 2 tool rounds and
// then the final text-only request, like the default-30 test but
// at the configured limit.
func TestLoopMaxStepsConfigurable(t *testing.T) {
	scripts := [][]string{toolCallScript(), toolCallScript(), {
		`data: {"choices":[{"delta":{"content":"Summary: 2 rounds done."}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	}}
	srv := newFakeChatServer(t, scripts...)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	var events []agentEvent
	runAgentLoop(context.Background(), client, "auto", 0, false, "build", []string{"sys"}, 2,
		[]openai.Message{{Role: "user", Content: "Keep working"}}, &stubExecutor{result: "ok"},
		func(ev agentEvent) { events = append(events, ev) })
	var done *agentEvent
	for i := range events {
		if events[i].kind == "error" {
			t.Fatalf("turn errored at the configured limit: %v", events[i].err)
		}
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if done == nil || done.text != "Summary: 2 rounds done." {
		t.Fatalf("done = %+v, want the final summary text", done)
	}
	reqs := srv.requests()
	if len(reqs) != 3 {
		t.Fatalf("server saw %d requests, want 3 (2 tool rounds + the final text-only round)", len(reqs))
	}
	if len(reqs[2].Tools) != 0 {
		t.Errorf("final request declares %d tools, want none", len(reqs[2].Tools))
	}
}

// TestLoopSystemPromptPartsMerged: opencode's system is two
// parts (model-request.ts baseTranscript: [agent prompt,
// instructions]), but gopencode sends them as ONE system
// message: strict chat templates (llama.cpp) reject a system
// message after the first. With an instruction file in the
// workdir the loop's single system message is the parts joined
// with "\n\n" — exactly the old single-string prompt, so the
// text the model sees is unchanged.
func TestLoopSystemPromptPartsMerged(t *testing.T) {
	// Temp HOME keeps the skill catalog out: the real
	// ~/.gopencode/skills holds seeded skills, and with them
	// the prompt would have a third part. The workdir lives
	// inside the temp HOME, so the instruction walk-up stops
	// there and finds only the AGENTS.md written below.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	workdir := filepath.Join(home, "work")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "AGENTS.md"), []byte("# Project rules\n\nBe brief.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info := agentPromptInfo{ModelName: "auto", ProviderID: "test", ModelID: "auto", Workdir: workdir}
	parts := agentSystemPromptParts("build", info)
	if len(parts) != 2 {
		t.Fatalf("agentSystemPromptParts = %d parts, want 2 (agent prompt + instructions)", len(parts))
	}
	if got := strings.Join(parts, "\n\n"); got != agentSystemPrompt("build", info) {
		t.Errorf("parts joined with blank lines differ from the single-string prompt")
	}
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"ok"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	var events []agentEvent
	runAgentLoop(context.Background(), client, "auto", 0, false, "build", parts, 0,
		[]openai.Message{{Role: "user", Content: "hi"}}, &stubExecutor{result: "unused"},
		func(ev agentEvent) { events = append(events, ev) })
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	msgs := reqs[0].Messages
	if len(msgs) != 2 || msgs[0].Role != "system" || msgs[1].Role != "user" {
		t.Fatalf("request messages = %+v, want one system message + the user message", msgs)
	}
	if msgs[0].Content != agentSystemPrompt("build", info) {
		t.Errorf("system message is not the parts joined with blank lines")
	}
	if !strings.Contains(msgs[0].Content, "Be brief.") {
		t.Errorf("system message has no instructions:\n%s", msgs[0].Content)
	}
	if n := countSystemMessages(msgs); n != 1 {
		t.Errorf("request has %d system messages, want 1", n)
	}
}

// TestLoopSystemPromptOnePartWithoutInstructions: with no
// instruction files the loop sends a single system message, like
// before — the empty instructions part is dropped, as opencode
// filters empty parts. The temp HOME keeps the walk-up
// discovery (which stops at $HOME) from finding the real
// ~/AGENTS.md: t.TempDir() itself sits under $HOME here.
func TestLoopSystemPromptOnePartWithoutInstructions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// The workdir lives inside the temp HOME, so the walk-up
	// discovery stops there and finds no instruction file at
	// all (a workdir elsewhere would walk up to the filesystem
	// root and pick up the real ~/AGENTS.md as an ancestor).
	workdir := filepath.Join(home, "work")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	info := agentPromptInfo{ModelName: "auto", ProviderID: "test", ModelID: "auto", Workdir: workdir}
	parts := agentSystemPromptParts("build", info)
	if len(parts) != 1 {
		t.Fatalf("agentSystemPromptParts = %d parts, want 1 with no instruction files", len(parts))
	}
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"ok"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	runAgentLoop(context.Background(), client, "auto", 0, false, "build", parts, 0,
		[]openai.Message{{Role: "user", Content: "hi"}}, &stubExecutor{result: "unused"},
		func(ev agentEvent) {})
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	if n := countSystemMessages(reqs[0].Messages); n != 1 {
		t.Errorf("request has %d system messages, want 1", n)
	}
}

func countSystemMessages(msgs []openai.Message) int {
	n := 0
	for _, m := range msgs {
		if m.Role == "system" {
			n++
		}
	}
	return n
}

// TestLoopMaxStepsEndsWithTextSummary: opencode's limit behaviour
// (runner/llm.ts + max-steps.ts). After maxAgentIterations tool
// rounds the loop makes one final request with NO tools declared
// and the max-steps prompt appended as an assistant message, and
// the turn ends with the model's text summary — not an error.
func TestLoopMaxStepsEndsWithTextSummary(t *testing.T) {
	var scripts [][]string
	for i := 0; i < maxAgentIterations; i++ {
		scripts = append(scripts, toolCallScript())
	}
	scripts = append(scripts, []string{
		`data: {"choices":[{"delta":{"content":"Summary: 30 rounds done, nothing left."}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	srv := newFakeChatServer(t, scripts...)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Keep working forever"}}, &stubExecutor{result: "ok"})
	var done *agentEvent
	var errEv *agentEvent
	for i := range events {
		switch events[i].kind {
		case "done":
			done = &events[i]
		case "error":
			errEv = &events[i]
		}
	}
	if errEv != nil {
		t.Fatalf("turn errored at the step limit: %v, want a text summary instead", errEv.err)
	}
	if done == nil || done.text != "Summary: 30 rounds done, nothing left." {
		t.Fatalf("done = %+v, want the final summary text", done)
	}
	reqs := srv.requests()
	if len(reqs) != maxAgentIterations+1 {
		t.Fatalf("server saw %d requests, want %d (%d tool rounds + the final text-only round)", len(reqs), maxAgentIterations+1, maxAgentIterations)
	}
	final := reqs[len(reqs)-1]
	if len(final.Tools) != 0 {
		t.Errorf("final request declares %d tools, want none (tools are disabled at the limit)", len(final.Tools))
	}
	last := final.Messages[len(final.Messages)-1]
	if last.Role != "assistant" || last.Content != maxStepsPrompt {
		t.Errorf("final request last message = %+v, want the assistant max-steps prompt", last)
	}
}

// TestLoopMaxStepsEmptyFinalRoundErrors: if even the final
// text-only round produces no answer, the turn errors — and the
// error says plainly that the maximum steps were reached.
func TestLoopMaxStepsEmptyFinalRoundErrors(t *testing.T) {
	var scripts [][]string
	for i := 0; i < maxAgentIterations; i++ {
		scripts = append(scripts, toolCallScript())
	}
	scripts = append(scripts, []string{
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	srv := newFakeChatServer(t, scripts...)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Keep working forever"}}, &stubExecutor{result: "ok"})
	var errEv *agentEvent
	for i := range events {
		if events[i].kind == "error" {
			errEv = &events[i]
		}
		if events[i].kind == "done" {
			t.Fatal("turn ended done with an empty final round, want an error")
		}
	}
	if errEv == nil {
		t.Fatal("no error event for the empty final round")
	}
	if !strings.Contains(errEv.err.Error(), "maximum steps") || !strings.Contains(errEv.err.Error(), fmt.Sprint(maxAgentIterations)) {
		t.Errorf("error = %q, want it to say the maximum steps (%d) were reached", errEv.err, maxAgentIterations)
	}
}

// --- streaming tool dispatch (opencode step.ts) ---------------------------

// signalExecutor is a stub executor that reports every execution
// on a channel, so a test can tell exactly when a tool ran.
type signalExecutor struct {
	mu       sync.Mutex
	calls    []openai.ToolCall
	result   string
	executed chan openai.ToolCall
}

func (s *signalExecutor) Execute(_ context.Context, call openai.ToolCall) (ToolResult, error) {
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
	select {
	case s.executed <- call:
	default:
	}
	return ToolResult{Text: s.result}, nil
}

// TestLoopToolCallExecutesBeforeDone: the server sends a complete
// tool call and a finish reason, then holds [DONE] back until the
// tool has run. The loop must dispatch the execution while the
// stream is still open — if it waited for [DONE], the test would
// deadlock (the server only sends [DONE] after the tool runs).
func TestLoopToolCallExecutesBeforeDone(t *testing.T) {
	executed := make(chan openai.ToolCall, 1)
	var reqs int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs++
		n := reqs
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if n == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"path\":\"README.md\"}"}}]}}]}`)
			fmt.Fprintln(w)
			flusher.Flush()
			fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			fmt.Fprintln(w)
			flusher.Flush()
			// Hold [DONE] until the tool ran: the loop must
			// execute the call while the stream is open.
			select {
			case <-executed:
			case <-time.After(5 * time.Second):
				t.Error("tool did not run before [DONE] (the loop waited for the end of the stream)")
				return
			}
			fmt.Fprintln(w, "data: [DONE]")
			fmt.Fprintln(w)
			flusher.Flush()
			return
		}
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"The README says hello."}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
		flusher.Flush()
	}))
	t.Cleanup(srv.Close)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &signalExecutor{result: "fake README contents", executed: executed}
	doneCh := make(chan []agentEvent, 1)
	go func() {
		doneCh <- collectLoop(t, client, "test-model", "build",
			[]openai.Message{{Role: "user", Content: "read the README"}}, exec)
	}()
	var events []agentEvent
	select {
	case events = <-doneCh:
	case <-time.After(10 * time.Second):
		t.Fatal("loop did not finish (deadlock: the tool never ran before [DONE])")
	}
	var kinds []string
	var doneEv *agentEvent
	for i := range events {
		kinds = append(kinds, events[i].kind)
		if events[i].kind == "done" {
			doneEv = &events[i]
		}
	}
	if fmt.Sprint(kinds) != fmt.Sprint([]string{"toolCallPending", "toolCall", "toolResult", "delta", "done"}) {
		t.Errorf("event kinds = %v, want toolCallPending, toolCall, toolResult, delta, done", kinds)
	}
	if doneEv == nil || doneEv.text != "The README says hello." {
		t.Fatalf("done event = %+v, want the final text", doneEv)
	}
}

// staggeredExecutor answers each call after its own delay, so the
// test can tell results apart by completion order.
type staggeredExecutor struct {
	mu      sync.Mutex
	delays  map[string]time.Duration
	results map[string]string
}

func (s *staggeredExecutor) Execute(_ context.Context, call openai.ToolCall) (ToolResult, error) {
	time.Sleep(s.delays[call.ID])
	s.mu.Lock()
	defer s.mu.Unlock()
	return ToolResult{Text: s.results[call.ID]}, nil
}

// TestLoopParallelToolResultsArriveAsEachFinishes: two parallel
// calls with different durations publish their results as each
// finishes (the slow call's result does not wait for the fast
// one, and the fast one does not wait for the slow one), while
// the tool messages fed back to the model stay in tool_calls
// order.
func TestLoopParallelToolResultsArriveAsEachFinishes(t *testing.T) {
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
		map[string]any{"index": 0, "id": "call_1", "function": map[string]any{"name": "read", "arguments": `{"path":"slow.txt"}`}},
		map[string]any{"index": 1, "id": "call_2", "function": map[string]any{"name": "read", "arguments": `{"path":"fast.txt"}`}},
	}}}}})
	srv := newFakeChatServer(t,
		[]string{
			"data: " + string(chunk),
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Both read."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &staggeredExecutor{
		delays:  map[string]time.Duration{"call_1": 200 * time.Millisecond, "call_2": 20 * time.Millisecond},
		results: map[string]string{"call_1": "slow contents", "call_2": "fast contents"},
	}
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Read slow and fast"}}, exec)
	var resultIDs []string
	for i := range events {
		if events[i].kind == "toolResult" {
			resultIDs = append(resultIDs, events[i].toolCall.ID)
		}
	}
	// call_2 finishes first (20ms vs 200ms): its result must
	// not wait for call_1's.
	if fmt.Sprint(resultIDs) != fmt.Sprint([]string{"call_2", "call_1"}) {
		t.Errorf("toolResult order = %v, want [call_2 call_1] (completion order, not call order)", resultIDs)
	}
	// …but the second request still carries the tool messages in
	// tool_calls order, each with its own result.
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2", len(reqs))
	}
	msgs := reqs[1].Messages
	toolMsgs := msgs[len(msgs)-2:]
	if toolMsgs[0].ToolCallID != "call_1" || toolMsgs[0].Content != "slow contents" ||
		toolMsgs[1].ToolCallID != "call_2" || toolMsgs[1].Content != "fast contents" {
		t.Errorf("tool messages = %+v, want call_1/slow then call_2/fast in tool_calls order", toolMsgs)
	}
}

// TestLoopTruncatedToolCallRetriesWithoutExecuting: the stream ends
// with a finish reason and [DONE] but the tool call's arguments
// are truncated JSON. Nothing runs for the truncated call, and
// the turn does NOT end: the incomplete call goes back as an
// error tool result, and the model answers with plain text on
// the second request instead of the turn dying.
func TestLoopTruncatedToolCallRetriesWithoutExecuting(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"path\":\"READ"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"The README says hello."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "must not run"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "read the README"}}, exec)
	if len(exec.recorded()) != 0 {
		t.Fatalf("executor ran %d calls for truncated arguments, want 0", len(exec.recorded()))
	}
	var kinds []string
	var done *agentEvent
	for i := range events {
		kinds = append(kinds, events[i].kind)
		if events[i].kind == "error" {
			t.Fatalf("event kinds = %v, want no error event (the turn retries)", kinds)
		}
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	wantKinds := []string{"toolCallPending", "toolResult", "continued", "delta", "done"}
	if fmt.Sprint(kinds) != fmt.Sprint(wantKinds) {
		t.Fatalf("event kinds = %v, want %v", kinds, wantKinds)
	}
	if done == nil || done.text != "The README says hello." {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (truncated round + retry)", len(reqs))
	}
	second := reqs[1].Messages
	// system, user, assistant-with-partial-tool-call, tool error.
	if len(second) != 4 {
		t.Fatalf("second request messages = %+v, want 4", second)
	}
	asst := second[2]
	if asst.Role != "assistant" || len(asst.ToolCalls) != 1 || asst.ToolCalls[0].ID != "call_1" ||
		asst.ToolCalls[0].Function.Name != "read" || asst.ToolCalls[0].Function.Arguments != `{"path":"READ` {
		t.Errorf("second request assistant message = %+v, want the partial read call", asst)
	}
	toolMsg := second[3]
	if toolMsg.Role != "tool" || toolMsg.ToolCallID != "call_1" ||
		!strings.Contains(toolMsg.Content, "tool.input-incomplete") || !strings.Contains(toolMsg.Content, "read") {
		t.Errorf("second request tool message = %+v, want the tool.input-incomplete error for the read call", toolMsg)
	}
}

// TestLoopTruncatedToolCallLengthFinishRetries: the same truncated
// call, but the stream ended because the output limit was reached
// (finish_reason "length"). The incomplete call goes back as an
// error tool result naming the limit, and the model reissues the
// call with complete arguments on the next round — the truncated
// call itself never runs.
func TestLoopTruncatedToolCallLengthFinishRetries(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":"{\"command\":\"echo hel"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"length"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"name":"shell","arguments":"{\"command\":\"echo hello\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"hello"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "hello"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "run something"}}, exec)
	calls := exec.recorded()
	if len(calls) != 1 {
		t.Fatalf("executor ran %d calls, want 1 (only the reissued complete call)", len(calls))
	}
	if calls[0].ID != "call_2" || calls[0].Function.Name != "shell" ||
		calls[0].Function.Arguments != `{"command":"echo hello"}` {
		t.Errorf("executor call = %+v, want the reissued shell call with complete arguments", calls[0])
	}
	var done *agentEvent
	for i := range events {
		if events[i].kind == "error" {
			t.Fatalf("events = %+v, want no error event (the turn retries)", events)
		}
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if done == nil || done.text != "hello" {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	reqs := srv.requests()
	if len(reqs) != 3 {
		t.Fatalf("server saw %d requests, want 3 (truncated round + reissue + final)", len(reqs))
	}
	second := reqs[1].Messages
	if len(second) != 4 {
		t.Fatalf("second request messages = %+v, want 4", second)
	}
	asst := second[2]
	if asst.Role != "assistant" || len(asst.ToolCalls) != 1 || asst.ToolCalls[0].ID != "call_1" ||
		asst.ToolCalls[0].Function.Arguments != `{"command":"echo hel` {
		t.Errorf("second request assistant message = %+v, want the partial shell call", asst)
	}
	toolMsg := second[3]
	if toolMsg.Role != "tool" || toolMsg.ToolCallID != "call_1" ||
		!strings.Contains(toolMsg.Content, "tool.input-incomplete") ||
		!strings.Contains(toolMsg.Content, "output token limit") {
		t.Errorf("second request tool message = %+v, want the tool.input-incomplete error naming the output token limit", toolMsg)
	}
	third := reqs[2].Messages
	// system, user, assistant-with-partial-call, tool error,
	// assistant-with-reissued-call, tool result.
	if len(third) != 6 {
		t.Fatalf("third request messages = %+v, want 6", third)
	}
	reissued := third[4]
	if reissued.Role != "assistant" || len(reissued.ToolCalls) != 1 || reissued.ToolCalls[0].ID != "call_2" {
		t.Errorf("third request assistant message = %+v, want the reissued shell call", reissued)
	}
	resultMsg := third[5]
	if resultMsg.Role != "tool" || resultMsg.ToolCallID != "call_2" || resultMsg.Content != "hello" {
		t.Errorf("third request tool message = %+v, want the reissued call's result", resultMsg)
	}
}

// TestLoopToolCallCutMidArgumentsRetries: the connection closes
// after a truncated tool-call fragment, with no finish reason and
// no [DONE]. The call is incomplete — never executed — and the
// turn does NOT end: the error goes back as a tool result and
// the model answers with plain text on the second request.
func TestLoopToolCallCutMidArgumentsRetries(t *testing.T) {
	var requests int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		n := requests
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if n == 1 {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"path\":\"READ"}}]}}]}`)
			fmt.Fprintln(w)
			flusher.Flush()
			// Return without finish reason or [DONE]: cut stream.
			return
		}
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"The README says hello."}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
		flusher.Flush()
	}))
	t.Cleanup(srv.Close)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "must not run"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "read the README"}}, exec)
	if len(exec.recorded()) != 0 {
		t.Fatalf("executor ran %d calls for a cut call, want 0", len(exec.recorded()))
	}
	var done *agentEvent
	for i := range events {
		if events[i].kind == "error" {
			t.Fatalf("events = %+v, want no error event (the turn retries)", events)
		}
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if done == nil || done.text != "The README says hello." {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	mu.Lock()
	defer mu.Unlock()
	if requests != 2 {
		t.Errorf("server saw %d requests, want 2 (cut round + retry)", requests)
	}
}

// fakeReply is one scripted reply of a fake chat server: an HTTP
// error (status != 200, body is the raw error body) or a 200 SSE
// script (status 200, script is the SSE lines).
type fakeReply struct {
	status int
	body   string
	script []string
}

// fakeReplyServer serves POST /v1/chat/completions with one
// scripted reply per request (replies[i] for the i-th request;
// the last repeats) and records every decoded request body.
type fakeReplyServer struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []openai.ChatRequest
	replies []fakeReply
}

func newFakeReplyServer(t *testing.T, replies ...fakeReply) *fakeReplyServer {
	t.Helper()
	f := &fakeReplyServer{replies: replies}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req openai.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			f.mu.Lock()
			f.bodies = append(f.bodies, req)
			f.mu.Unlock()
		}
		f.mu.Lock()
		n := len(f.bodies) - 1
		if n >= len(f.replies) {
			n = len(f.replies) - 1
		}
		reply := f.replies[n]
		f.mu.Unlock()
		if reply.status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(reply.status)
			fmt.Fprint(w, reply.body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for _, line := range reply.script {
			fmt.Fprintln(w, line)
			fmt.Fprintln(w)
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(5 * time.Millisecond)
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeReplyServer) requests() []openai.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]openai.ChatRequest, len(f.bodies))
	copy(out, f.bodies)
	return out
}

// badToolCallJSON500Body is the llama.cpp 500 for a model that
// emitted tool-call arguments with a raw newline inside a
// string: the server's nlohmann/json refuses them.
const badToolCallJSON500Body = `{"error":{"message":"Failed to parse tool call arguments as JSON: [json.exception.parse_error.101] parse error at line 2, column 0: syntax error while parsing value - invalid string: control character U+000A (LF) must be escaped to \\u000A or \\n; last read: '\"in_progr<U+000A>'"}}`

// TestLoopBadToolCallJSONRecovers: the provider rejects the
// model's tool-call arguments as invalid JSON (llama.cpp 500, a
// raw newline inside a string) on the first request. The turn
// does NOT end: the loop sends the corrective prompt, the model
// re-emits the call with valid arguments, the tool runs, and the
// turn completes with text. The client retries are off for the
// test, so the 500 reaches the loop at once (in production the
// client retries the identical request first, then the loop
// recovers the same way).
func TestLoopBadToolCallJSONRecovers(t *testing.T) {
	srv := newFakeReplyServer(t,
		fakeReply{status: 500, body: badToolCallJSON500Body},
		fakeReply{status: 200, script: []string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"path\":\"pista.gd\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		}},
		fakeReply{status: 200, script: []string{
			`data: {"choices":[{"delta":{"content":"The track is ready."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		}},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	client.MaxRetries = -1
	exec := &stubExecutor{result: "file contents"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "read pista.gd"}}, exec)
	var done *agentEvent
	for i := range events {
		if events[i].kind == "error" {
			t.Fatalf("events = %+v, want no error event (the turn recovers)", events)
		}
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if done == nil || done.text != "The track is ready." {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	calls := exec.recorded()
	if len(calls) != 1 || calls[0].Function.Name != "read" ||
		calls[0].Function.Arguments != `{"path":"pista.gd"}` {
		t.Fatalf("executor calls = %+v, want the single reissued read", calls)
	}
	reqs := srv.requests()
	if len(reqs) != 3 {
		t.Fatalf("server saw %d requests, want 3 (500 + reissue + final)", len(reqs))
	}
	second := reqs[1].Messages
	// system, user, corrective prompt.
	if len(second) != 3 {
		t.Fatalf("second request messages = %+v, want 3", second)
	}
	if second[2].Role != "user" || second[2].Content != badToolCallJSONPrompt {
		t.Errorf("second request last message = %+v, want the corrective user prompt", second[2])
	}
	third := reqs[2].Messages
	// system, user, corrective prompt, assistant-with-read-call, tool result.
	if len(third) != 5 {
		t.Fatalf("third request messages = %+v, want 5", third)
	}
	if third[3].Role != "assistant" || len(third[3].ToolCalls) != 1 || third[3].ToolCalls[0].ID != "call_1" {
		t.Errorf("third request assistant message = %+v, want the reissued read call", third[3])
	}
	if third[4].Role != "tool" || third[4].ToolCallID != "call_1" || third[4].Content != "file contents" {
		t.Errorf("third request tool message = %+v, want the read result", third[4])
	}
}

// TestLoopBadToolCallJSONFailsAfterBound: the provider keeps
// rejecting every tool-call arguments as invalid JSON. The turn
// fails after maxBadToolCallJSONRecoveries recoveries instead of
// looping forever: one error event, and exactly
// maxBadToolCallJSONRecoveries+1 requests.
func TestLoopBadToolCallJSONFailsAfterBound(t *testing.T) {
	srv := newFakeReplyServer(t,
		fakeReply{status: 500, body: badToolCallJSON500Body},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	client.MaxRetries = -1
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "read pista.gd"}}, &stubExecutor{result: "unused"})
	var errEvent *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			t.Fatalf("events = %+v, want no done event", events)
		}
		if events[i].kind == "error" {
			errEvent = &events[i]
		}
	}
	if errEvent == nil || !strings.Contains(errEvent.err.Error(), "500") {
		t.Fatalf("error event = %+v, want the provider 500", errEvent)
	}
	if n := len(srv.requests()); n != maxBadToolCallJSONRecoveries+1 {
		t.Errorf("server saw %d requests, want %d (initial + %d recoveries)", n, maxBadToolCallJSONRecoveries+1, maxBadToolCallJSONRecoveries)
	}
}
