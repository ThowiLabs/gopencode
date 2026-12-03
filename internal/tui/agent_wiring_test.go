// Tests for the phase-2 part-2 wave-1 wiring (agent.go): the retry
// phase in the TUI, reasoning replay between rounds and turns,
// AGENTS.md injection in the system prompt, and automatic session
// titles after the first exchange. Driven against the fake
// OpenAI-compatible servers from agent_test.go — no real provider,
// no API key, no network.
//
// The wiring keeps two pieces of package-level state keyed by
// session id (the title launch guard, the recorded reasoning);
// every test model reuses the "s1" id, so each test resets that
// state at the start and on cleanup, and no test may depend on
// another test's state.
package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// resetWiringState clears the package-level wiring state (the
// title launch guard, the recorded reasoning) so each test starts
// clean.
func resetWiringState() {
	titleGenLaunched = map[string]bool{}
	sessionReasoning = map[string][]reasoningState{}
}

// --- retry: the TUI shows the backoff, then goes back to normal ---

func TestRetryEventShowsRetryingPhase(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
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
	// The failed attempt streamed partial text first.
	m = apply(agentEvent{kind: "delta", text: "Partial..."})
	if m.cur().busyPhase != "thinking" {
		t.Fatalf("busy phase after delta = %q, want thinking", m.cur().busyPhase)
	}
	// The retry is due in 5 s: the strip must count down from 5.
	m = apply(agentEvent{kind: "retry", retryAttempt: 1, retryAt: time.Now().Add(5 * time.Second).UnixMilli()})
	if m.cur().busyPhase != "retrying" {
		t.Errorf("busy phase after retry = %q, want retrying", m.cur().busyPhase)
	}
	if m.cur().busyRetryAttempt != 1 {
		t.Errorf("busy retry attempt = %d, want 1", m.cur().busyRetryAttempt)
	}
	if got := m.cur().messages[1].Body; got != "" {
		t.Errorf("streamed body after retry = %q, want empty: the failed attempt's partial text must not survive", got)
	}
	if view := stripANSI(render120x32(t, m)); !strings.Contains(view, "Retrying in") || !strings.Contains(view, "(attempt 1)") {
		t.Errorf("view after retry missing the retrying line:\n%s", view)
	}
	// The next chunk flips the phase back to Thinking, with only
	// the new attempt's text.
	m = apply(agentEvent{kind: "delta", text: "Fresh reply"})
	if m.cur().busyPhase != "thinking" {
		t.Errorf("busy phase after the next delta = %q, want thinking", m.cur().busyPhase)
	}
	if got := m.cur().messages[1].Body; got != "Fresh reply" {
		t.Errorf("streamed body = %q, want the new attempt's text only", got)
	}
	// And the turn ending clears the phase for good.
	m = apply(agentEvent{kind: "done", text: "Fresh reply"})
	if m.cur().busyPhase != "" {
		t.Errorf("busy phase after done = %q, want empty", m.cur().busyPhase)
	}
}

func TestRetryThenErrorClearsPhase(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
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
	m = apply(agentEvent{kind: "retry", retryAttempt: 3, retryAt: time.Now().Add(2 * time.Second).UnixMilli()})
	if m.cur().busyPhase != "retrying" || m.cur().busyRetryAttempt != 3 {
		t.Fatalf("busy = %q/%d, want retrying/3", m.cur().busyPhase, m.cur().busyRetryAttempt)
	}
	// Retries exhausted: the turn errors, and the phase must not
	// stick on "retrying".
	m = apply(agentEvent{kind: "error", err: fmt.Errorf("boom")})
	if m.cur().busyPhase != "" {
		t.Errorf("busy phase after error = %q, want empty", m.cur().busyPhase)
	}
}

// TestRetryAfterToolRoundWithoutDeltaAppendsNothing: a tool round
// completed, and the next round's request fails before any delta
// arrives. The retry must not append a fresh empty assistant
// message for a round that produced no text, and the completed
// round's text (streamed before its calls) must survive.
func TestRetryAfterToolRoundWithoutDeltaAppendsNothing(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{
		{Role: "user", Body: "read it"},
		{Role: "assistant", Body: "Working on it. ", toolCalls: []openai.ToolCall{{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"x"}`}}}},
		{Role: "tool", Title: "read", Detail: "1: hello", toolCallID: "call_1"},
	}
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
	m = apply(agentEvent{kind: "retry", retryAttempt: 1, retryAt: time.Now().Add(2 * time.Second).UnixMilli()})
	if m.cur().busyPhase != "retrying" {
		t.Errorf("busy phase after retry = %q, want retrying", m.cur().busyPhase)
	}
	if got := len(m.cur().messages); got != 3 {
		t.Errorf("messages = %d, want 3: the retry must not append an empty assistant message for a round with no text yet", got)
	}
	if got := m.cur().messages[1].Body; got != "Working on it. " {
		t.Errorf("completed round's text = %q, want it kept: only the current round's partial text is dropped", got)
	}
}

// flakyChatServer fails the first POST the given way ("429" with
// Retry-After: 1, or "cut": one chunk, then the connection closes
// without [DONE] or a finish reason), then answers every later
// POST with the given text reply. It returns the server and its
// request counter.
func flakyChatServer(t *testing.T, mode, reply string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if n.Add(1) == 1 {
			switch mode {
			case "429":
				w.Header().Set("Retry-After", "1")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"message":"Rate limit exceeded, slow down"}}`)
				return
			case "cut":
				w.Header().Set("Connection", "close")
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				flusher, _ := w.(http.Flusher)
				fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"Primera parte…"}}]}`)
				fmt.Fprintln(w)
				if flusher != nil {
					flusher.Flush()
				}
				return // closes without [DONE] or a finish reason
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", reply)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// drainWiringTurn reads the loop's events through Update until the turn
// ends, returning the model and the command the done event
// returned (the title command, when one launched). onEvent, when
// given, sees every event after it was applied.
func drainWiringTurn(t *testing.T, mm Model, onEvent func(ev agentEvent, m Model)) (Model, tea.Cmd) {
	t.Helper()
	ch := mm.agentChans["s1"]
	if ch == nil {
		t.Fatal("no agent event channel for the session")
	}
	deadline := time.After(15 * time.Second)
	for {
		select {
		case ev := <-ch:
			updated, cmd := mm.Update(agentEventMsg{ev: ev})
			mm = updated.(Model)
			if onEvent != nil {
				onEvent(ev, mm)
			}
			switch ev.kind {
			case "done":
				return mm, cmd
			case "error", "cancelled":
				t.Fatalf("turn ended with %s: %v", ev.kind, ev.err)
			}
		case <-deadline:
			t.Fatal("agent loop did not finish within 15s")
		}
	}
}

// startFlakyTurn submits one message against the server at
// serverURL and returns the running model.
func startFlakyTurn(t *testing.T, serverURL, text string) Model {
	t.Helper()
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: serverURL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	m = typeText(t, m, text)
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil {
		t.Fatal("submit with a provider model returned no command: the loop did not start")
	}
	if !mm.cur().running {
		t.Fatal("session is not running after submit with a provider model")
	}
	return mm
}

func TestAgentLoopRetry429SurfacesRetryEvent(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv, count := flakyChatServer(t, "429", "Second attempt text.")
	mm := startFlakyTurn(t, srv.URL, "Explain this repo")
	sawRetry := false
	sawThinkingAfterRetry := false
	mm, _ = drainWiringTurn(t, mm, func(ev agentEvent, m Model) {
		switch ev.kind {
		case "retry":
			sawRetry = true
			if ev.retryAttempt != 1 {
				t.Errorf("retry attempt = %d, want 1", ev.retryAttempt)
			}
			if m.cur().busyPhase != "retrying" {
				t.Errorf("busy phase after retry = %q, want retrying", m.cur().busyPhase)
			}
			if view := stripANSI(render120x32(t, m)); !strings.Contains(view, "Retrying in") || !strings.Contains(view, "(attempt 1)") {
				t.Errorf("view after retry missing the retrying line:\n%s", view)
			}
		case "delta":
			if sawRetry && m.cur().busyPhase == "thinking" {
				sawThinkingAfterRetry = true
			}
		}
	})
	if !sawRetry {
		t.Error("no retry event: the 429 did not surface in the TUI")
	}
	if !sawThinkingAfterRetry {
		t.Error("busy phase never returned to thinking after the retry")
	}
	if mm.cur().busyPhase != "" {
		t.Errorf("busy phase after done = %q, want empty", mm.cur().busyPhase)
	}
	if count.Load() != 2 {
		t.Errorf("server saw %d requests, want 2 (failed attempt + retry)", count.Load())
	}
	if len(mm.cur().messages) < 2 || mm.cur().messages[1].Body != "Second attempt text." {
		t.Errorf("assistant message = %+v, want the second attempt's text", mm.cur().messages)
	}
}

func TestAgentLoopRetryCutDropsPartialText(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv, count := flakyChatServer(t, "cut", "Second attempt text.")
	mm := startFlakyTurn(t, srv.URL, "Explain this repo")
	mm, _ = drainWiringTurn(t, mm, nil)
	if count.Load() != 2 {
		t.Errorf("server saw %d requests, want 2 (cut stream + retry)", count.Load())
	}
	if len(mm.cur().messages) < 2 {
		t.Fatalf("messages = %+v, want the assistant reply", mm.cur().messages)
	}
	if got := mm.cur().messages[1].Body; got != "Second attempt text." {
		t.Errorf("assistant message = %q, want the second attempt's text only (the cut attempt's partial text must be dropped)", got)
	}
}

// --- reasoning: replayed to the next round and the next turn ---

func TestLoopReplaysReasoningNextRound(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"reasoning_content":"let me think about the file"}}]}`,
			`data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":"step one"}]}}]}`,
			`data: {"choices":[{"delta":{"reasoning_opaque":"opaque-123"}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"path\":\"README.md\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"The README says hello."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "read the README"}}, &stubExecutor{result: "fake README contents"})
	var done *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if done == nil || done.text != "The README says hello." {
		t.Fatalf("done = %+v, want the final text", done)
	}
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (tool round + final)", len(reqs))
	}
	msgs := reqs[1].Messages
	if len(msgs) != 4 {
		t.Fatalf("second request messages = %+v, want 4", msgs)
	}
	asst := msgs[2]
	if asst.Role != "assistant" || len(asst.ToolCalls) != 1 || asst.ToolCalls[0].ID != "call_1" {
		t.Errorf("second request assistant message = %+v, want the read call", asst)
	}
	if asst.ReasoningContent != "let me think about the file" {
		t.Errorf("replayed reasoning = %q, want the round's thinking", asst.ReasoningContent)
	}
	if asst.ReasoningField != "reasoning_content" {
		t.Errorf("replayed reasoning field = %q, want reasoning_content", asst.ReasoningField)
	}
	if len(asst.ReasoningDetails) != 1 || !strings.Contains(string(asst.ReasoningDetails[0]), "step one") {
		t.Errorf("replayed reasoning details = %v, want the structured entry", asst.ReasoningDetails)
	}
	if asst.ReasoningOpaque != "opaque-123" {
		t.Errorf("replayed reasoning opaque = %q, want opaque-123", asst.ReasoningOpaque)
	}
}

func TestLoopNoReasoningChangesNothing(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"path\":\"README.md\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"The README says hello."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "read the README"}}, &stubExecutor{result: "fake README contents"})
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2", len(reqs))
	}
	asst := reqs[1].Messages[2]
	if asst.ReasoningContent != "" || asst.ReasoningField != "" || len(asst.ReasoningDetails) != 0 || asst.ReasoningOpaque != "" {
		t.Errorf("second request assistant message carries reasoning %+v, want none: a server that sends no reasoning must not change the request", asst)
	}
}

func TestAgentHistoryReplaysReasoningBetweenTurns(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "read it"}}
	// No reasoning recorded yet: the history carries none.
	if hist := m.agentHistory(s); len(hist) != 1 || hist[0].Role != "user" {
		t.Fatalf("history before the turn = %+v, want just the user message", hist)
	}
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
	// Round 1: the model thinks, then calls read.
	m = apply(agentEvent{kind: "toolCall",
		toolCall:  openai.ToolCall{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"x"}`}},
		reasoning: reasoningState{content: "thinking about the read", field: "reasoning_content"},
	})
	m = apply(agentEvent{kind: "toolResult", toolCall: openai.ToolCall{ID: "call_1"}, result: "1: hello"})
	// Round 2: the final answer, with its own reasoning.
	m = apply(agentEvent{kind: "delta", text: "The file says hello."})
	m = apply(agentEvent{kind: "done", text: "The file says hello.",
		reasoning: reasoningState{content: "final thoughts", field: "reasoning"}})
	// The next turn's history replays both rounds' reasoning on
	// the assistant messages that produced it.
	hist := m.agentHistory(m.cur())
	if len(hist) != 4 {
		t.Fatalf("history = %+v, want 4 messages", hist)
	}
	if hist[1].ReasoningContent != "thinking about the read" || hist[1].ReasoningField != "reasoning_content" {
		t.Errorf("history[1] reasoning = %q/%q, want the tool round's thinking under reasoning_content", hist[1].ReasoningContent, hist[1].ReasoningField)
	}
	if hist[3].ReasoningContent != "final thoughts" || hist[3].ReasoningField != "reasoning" {
		t.Errorf("history[3] reasoning = %q/%q, want the final round's thinking under reasoning", hist[3].ReasoningContent, hist[3].ReasoningField)
	}
	// The tool message between them carries no reasoning.
	if hist[2].ReasoningContent != "" {
		t.Errorf("history[2] reasoning = %q, want none on a tool message", hist[2].ReasoningContent)
	}
}

// --- instructions: AGENTS.md reaches the model, or nothing changes ---

func TestAgentSystemPromptWithAgentsMD(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	writeFile(t, filepath.Join(work, "AGENTS.md"), "# Project rules\nAlways use tabs.\n")
	info := agentPromptInfo{ModelName: "auto", ProviderID: "p", ModelID: "auto", Workdir: work}
	prompt := agentSystemPrompt("build", info)
	if !strings.Contains(prompt, "Instructions from: "+filepath.Join(work, "AGENTS.md")) {
		t.Errorf("prompt lacks the AGENTS.md block:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Always use tabs.") {
		t.Errorf("prompt lacks the AGENTS.md content:\n%s", prompt)
	}
	// The instructions are a second system part, after the agent
	// prompt itself.
	if strings.Index(prompt, "Instructions from:") < strings.Index(prompt, "# Your Model") {
		t.Error("instructions block comes before the agent prompt, want it after")
	}
}

func TestAgentSystemPromptClaudeFallback(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	writeFile(t, filepath.Join(work, "CLAUDE.md"), "Use spaces, not tabs.\n")
	info := agentPromptInfo{ModelName: "auto", ProviderID: "p", ModelID: "auto", Workdir: work}
	prompt := agentSystemPrompt("build", info)
	if !strings.Contains(prompt, "Instructions from: "+filepath.Join(work, "CLAUDE.md")) || !strings.Contains(prompt, "Use spaces, not tabs.") {
		t.Errorf("prompt lacks the CLAUDE.md fallback block:\n%s", prompt)
	}
}

func TestAgentSystemPromptAgentsWinsOverClaude(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	writeFile(t, filepath.Join(work, "AGENTS.md"), "Always use tabs.\n")
	writeFile(t, filepath.Join(work, "CLAUDE.md"), "Use spaces, not tabs.\n")
	info := agentPromptInfo{ModelName: "auto", ProviderID: "p", ModelID: "auto", Workdir: work}
	prompt := agentSystemPrompt("build", info)
	if !strings.Contains(prompt, "AGENTS.md") || strings.Contains(prompt, "CLAUDE.md") {
		t.Errorf("prompt must carry AGENTS.md only when both exist:\n%s", prompt)
	}
}

func TestAgentSystemPromptWithoutInstructionsIsUnchanged(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	for _, mode := range []string{"build", "plan"} {
		info := agentPromptInfo{ModelName: "auto", ProviderID: "p", ModelID: "auto", Workdir: work}
		want := agentSystemPromptWithCustom(mode, info, customPromptText())
		if got := agentSystemPrompt(mode, info); got != want {
			t.Errorf("mode %s: prompt with no instruction files differs from the prompt without them", mode)
		}
	}
}

// --- titles: generated after the first exchange, never twice ---

func TestTitleGeneratedAfterFirstExchange(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"content":"The repo is a Go TUI."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Repo summary title"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	mm := startFlakyTurn(t, srv.URL, "Explain this repo")
	var titleCmd tea.Cmd
	mm, titleCmd = drainWiringTurn(t, mm, nil)
	if titleCmd == nil {
		t.Fatal("done returned no title command: the title was not launched")
	}
	msg := titleCmd()
	if msg == nil {
		t.Fatal("title command returned nil: the title request failed or was empty")
	}
	updated, _ := mm.Update(msg)
	mm = updated.(Model)
	if got := mm.cur().title; got != "Repo summary title" {
		t.Errorf("session title = %q, want %q", got, "Repo summary title")
	}
	// The title request carried the first user message alone, no
	// tools, no system prompt.
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (turn + title)", len(reqs))
	}
	titleReq := reqs[1]
	if len(titleReq.Messages) != 1 || titleReq.Messages[0].Role != "user" {
		t.Errorf("title request messages = %+v, want one user message", titleReq.Messages)
	}
	if !strings.Contains(titleReq.Messages[0].Content, "Explain this repo") {
		t.Errorf("title request lacks the first user message: %q", titleReq.Messages[0].Content)
	}
	if len(titleReq.Tools) != 0 {
		t.Errorf("title request declares %d tools, want none", len(titleReq.Tools))
	}
	// The tab shows the generated title.
	if view := stripANSI(render120x32(t, mm)); !strings.Contains(view, "Repo summary title") {
		t.Errorf("view does not show the generated title:\n%s", view)
	}
}

func TestTitleNotRegeneratedWhenTitleExists(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"content":"The repo is a Go TUI."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Repo summary title"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Second answer."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	mm := startFlakyTurn(t, srv.URL, "Explain this repo")
	var titleCmd tea.Cmd
	mm, titleCmd = drainWiringTurn(t, mm, nil)
	if titleCmd == nil {
		t.Fatal("done returned no title command for the first exchange")
	}
	if msg := titleCmd(); msg == nil {
		t.Fatal("title command returned nil")
	} else {
		updated, _ := mm.Update(msg)
		mm = updated.(Model)
	}
	if mm.cur().title != "Repo summary title" {
		t.Fatalf("session title = %q, want the generated title before the second turn", mm.cur().title)
	}
	// A second turn: its done must not launch another title
	// request, and the title must stay.
	mm = typeText(t, mm, "And the tests?")
	updated, cmd := mm.submit()
	mm = updated.(Model)
	if cmd == nil {
		t.Fatal("second submit returned no command")
	}
	var secondTitleCmd tea.Cmd
	mm, secondTitleCmd = drainWiringTurn(t, mm, nil)
	if secondTitleCmd != nil {
		t.Error("second turn launched a title command: a session that already has a title must not regenerate")
	}
	if mm.cur().title != "Repo summary title" {
		t.Errorf("session title = %q, want the first generated title kept", mm.cur().title)
	}
	if reqs := srv.requests(); len(reqs) != 3 {
		t.Errorf("server saw %d requests, want 3 (turn, title, second turn) — no second title request", len(reqs))
	}
}

func TestTitleGenCmdGuards(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"My title"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "Fix the login bug"}}
	// No provider: disable the compiled-in module, so there is
	// no client to ask, nothing launches and the turn is
	// unaffected.
	m.setModuleDisabled("commandcode", true)
	if cmd := m.titleGenCmd(s); cmd != nil {
		t.Error("title command without a provider, want nil")
	}
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	s.model = "fake/test-model"
	// The happy path launches, and the command reports the title
	// back as a "title" event.
	cmd := m.titleGenCmd(s)
	if cmd == nil {
		t.Fatal("no title command for an untitled first exchange with a provider")
	}
	msg := cmd()
	ev, ok := msg.(agentEventMsg)
	if !ok || ev.ev.kind != "title" || ev.ev.text != "My title" || ev.ev.sessionID != "s1" {
		t.Fatalf("title command returned %+v, want a title event with %q", msg, "My title")
	}
	// A second launch for the same session: nil (one attempt).
	if cmd := m.titleGenCmd(s); cmd != nil {
		t.Error("second title launch for the same session, want nil")
	}
	// A renamed session never gets an automatic title.
	renamed := newSession("s-renamed", "fake/test-model", "build")
	renamed.messages = []Message{{Role: "user", Body: "Fix the login bug"}}
	renamed.title = "My own name"
	renamed.customTitle = true
	if cmd := m.titleGenCmd(&renamed); cmd != nil {
		t.Error("title command for a renamed session, want nil")
	}
	// A session that already has a generated title: nil.
	titled := newSession("s-titled", "fake/test-model", "build")
	titled.messages = []Message{{Role: "user", Body: "Fix the login bug"}}
	titled.title = "Earlier title"
	if cmd := m.titleGenCmd(&titled); cmd != nil {
		t.Error("title command for a session that already has a title, want nil")
	}
	// No first user message yet: nil.
	empty := newSession("s-empty", "fake/test-model", "build")
	if cmd := m.titleGenCmd(&empty); cmd != nil {
		t.Error("title command with no first user message, want nil")
	}
}

func TestTitleNotFiredWithoutProvider(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	m := tempConfigModel(t)
	// No provider: disable the compiled-in module, so the
	// stage-1 echo answers, no turn runs, no title is attempted.
	m.setModuleDisabled("commandcode", true)
	m = typeText(t, m, "hello")
	updated, _ := m.submit()
	mm := updated.(Model)
	if mm.cur().title != "New session" {
		t.Errorf("session title = %q, want the default: no title without a provider", mm.cur().title)
	}
	if _, ok := mm.agentChans["s1"]; ok {
		t.Error("an agent channel exists with no provider: no loop should have started")
	}
}
