package tui

// Tests for compaction (phase 2 part 2, wave 4): automatic
// threshold compaction, manual /compact, finish_reason "length"
// continuation, and overflow compact + retry — all against local
// fake OpenAI-compatible servers. No real provider, no API key,
// no network.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// setCompactionConfig sets the threshold/keep for one test and
// restores the defaults afterwards (they are package globals).
func setCompactionConfig(t *testing.T, threshold, keep int) {
	t.Helper()
	oldThreshold, oldKeep := compactionThresholdTokens, compactionKeepTokens
	SetCompactionThreshold(threshold)
	SetCompactionKeepTokens(keep)
	t.Cleanup(func() {
		compactionThresholdTokens = oldThreshold
		compactionKeepTokens = oldKeep
	})
}

// --- scripted fake server -----------------------------------------------

// scriptedTurn is one turn POST's scripted reply: an SSE script
// (status 0, lines sent then [DONE]) or an HTTP error (status !=
// 0, errBody sent as the body).
type scriptedTurn struct {
	status  int
	errBody string
	lines   []string
}

// sseText is an SSE script for one text reply ending with stop.
func sseText(text string) []string {
	return []string{
		fmt.Sprintf(`data: {"choices":[{"delta":{"content":%q}}]}`, text),
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	}
}

// sseLength is an SSE script for a reply cut by the output token
// limit: partial text, then finish_reason "length".
func sseLength(text string) []string {
	return []string{
		fmt.Sprintf(`data: {"choices":[{"delta":{"content":%q}}]}`, text),
		`data: {"choices":[{"delta":{},"finish_reason":"length"}]}`,
	}
}

// overflowErrBody is a provider context-overflow error body
// (classified as openai.ClassOverflow by errors.go).
const overflowErrBody = `{"error":{"message":"This model's maximum context length is 8192 tokens. Please reduce the length of the messages.","code":"context_length_exceeded","type":"invalid_request_error"}}`

// scriptedChatServer serves POST /v1/chat/completions. Summary
// requests (the last message is the summary prompt) always get
// the summaryText reply; turn POSTs follow turns in order (the
// last turn repeats). It records every request body.
type scriptedChatServer struct {
	*httptest.Server
	mu           sync.Mutex
	bodies       []openai.ChatRequest
	turns        []scriptedTurn
	summaryText  string
	turnCount    int
	summaryCount int
}

func newScriptedChatServer(t *testing.T, summaryText string, turns ...scriptedTurn) *scriptedChatServer {
	t.Helper()
	s := &scriptedChatServer{turns: turns, summaryText: summaryText}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req openai.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			s.mu.Lock()
			s.bodies = append(s.bodies, req)
			s.mu.Unlock()
		}
		flusher, _ := w.(http.Flusher)
		send := func(lines []string) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			for _, line := range lines {
				fmt.Fprintln(w, line)
				fmt.Fprintln(w)
				if flusher != nil {
					flusher.Flush()
				}
			}
			fmt.Fprintln(w, "data: [DONE]")
			fmt.Fprintln(w)
			if flusher != nil {
				flusher.Flush()
			}
		}
		if isSummaryRequest(req) {
			s.mu.Lock()
			s.summaryCount++
			s.mu.Unlock()
			send(sseText(s.summaryText))
			return
		}
		s.mu.Lock()
		s.turnCount++
		n := s.turnCount - 1
		if n >= len(s.turns) {
			n = len(s.turns) - 1
		}
		turn := s.turns[n]
		s.mu.Unlock()
		if turn.status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(turn.status)
			fmt.Fprint(w, turn.errBody)
			return
		}
		send(turn.lines)
	}))
	t.Cleanup(s.Close)
	return s
}

// isSummaryRequest reports whether req is a compaction summary
// request: its last message is the summary prompt (initial or
// update — a re-compaction of an existing checkpoint asks for
// an update instead).
func isSummaryRequest(req openai.ChatRequest) bool {
	if len(req.Messages) == 0 {
		return false
	}
	last := req.Messages[len(req.Messages)-1].Content
	return strings.Contains(last, "You MUST summarize") ||
		strings.Contains(last, "Update the existing checkpoint")
}

func (s *scriptedChatServer) requests() []openai.ChatRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]openai.ChatRequest, len(s.bodies))
	copy(out, s.bodies)
	return out
}

func (s *scriptedChatServer) turnRequests() []openai.ChatRequest {
	var out []openai.ChatRequest
	for _, req := range s.requests() {
		if !isSummaryRequest(req) {
			out = append(out, req)
		}
	}
	return out
}

func (s *scriptedChatServer) counts() (turns, summaries int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnCount, s.summaryCount
}

// longHistory is a session history with two old exchanges (long
// bodies, ~100 estimated tokens each) and the current user
// message: with a small keep budget only the current exchange
// survives compaction, so 4 messages get summarized.
func longHistory() []openai.Message {
	long := strings.Repeat("x", 400)
	return []openai.Message{
		{Role: "user", Content: "old question one " + long},
		{Role: "assistant", Content: "old answer one " + long},
		{Role: "user", Content: "old question two " + long},
		{Role: "assistant", Content: "old answer two " + long},
		{Role: "user", Content: "hi"},
	}
}

// longTranscript is longHistory as TUI messages (plus a footer,
// which is not part of the agent history).
func longTranscript() []Message {
	long := strings.Repeat("x", 400)
	return []Message{
		{Role: "user", Body: "old question one " + long},
		{Role: "assistant", Body: "old answer one " + long},
		{Role: "user", Body: "old question two " + long},
		{Role: "assistant", Body: "old answer two " + long},
		{Role: "user", Body: "hi"},
		{Role: "assistant", Body: "hello there"},
		{Role: "footer", Body: "fake/test-model"},
	}
}

func compactionEventKinds(events []agentEvent) []string {
	var kinds []string
	for _, ev := range events {
		kinds = append(kinds, ev.kind)
	}
	return kinds
}

func findCompactionEvent(events []agentEvent, kind string) *agentEvent {
	for i := range events {
		if events[i].kind == kind {
			return &events[i]
		}
	}
	return nil
}

// --- estimation / splitting ----------------------------------------------

func TestEstimateTokens(t *testing.T) {
	if got := estimateTokens(""); got != 1 {
		t.Errorf("estimateTokens(\"\") = %d, want 1", got)
	}
	if got := estimateTokens("abcdefgh"); got != 3 {
		t.Errorf("estimateTokens(8 chars) = %d, want 3", got)
	}
	short := estimateTokensForMessages([]openai.Message{{Role: "user", Content: "hi"}})
	long := estimateTokensForMessages([]openai.Message{{Role: "user", Content: strings.Repeat("x", 4000)}})
	if long <= short*10 {
		t.Errorf("long history estimate %d not much larger than short %d", long, short)
	}
	withTools := estimateTokensForMessages([]openai.Message{{
		Role: "assistant", Content: "",
		ToolCalls: []openai.ToolCall{{Function: openai.FunctionCall{Name: "read", Arguments: strings.Repeat("y", 400)}}},
	}})
	if withTools <= short {
		t.Errorf("tool-call estimate %d not larger than plain %d", withTools, short)
	}
}

func TestSplitCompactionHistoryKeepsCurrentExchange(t *testing.T) {
	history := longHistory()
	if got := splitCompactionHistory(history, 20); got != 4 {
		t.Errorf("split with keep=20 = %d, want 4 (only the current user message survives)", got)
	}
	if got := splitCompactionHistory(history, 100000); got != 0 {
		t.Errorf("split with generous keep = %d, want 0 (everything fits)", got)
	}
	single := []openai.Message{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "hello"}}
	if got := splitCompactionHistory(single, 20); got != 0 {
		t.Errorf("split of a single exchange = %d, want 0 (nothing older to compact)", got)
	}
	if got := splitCompactionHistory(nil, 20); got != 0 {
		t.Errorf("split of empty history = %d, want 0", got)
	}
}

func TestBuildSummaryPrompt(t *testing.T) {
	for _, update := range []bool{false, true} {
		p := buildSummaryPrompt(update)
		for _, want := range []string{"## Objective", "## Requirements", "## Decisions", "## Work State", "## Next Move", "## Relevant Files", "## Important Context", "Do not continue the task or call tools."} {
			if !strings.Contains(p, want) {
				t.Errorf("summary prompt (update=%v) missing %q", update, want)
			}
		}
	}
	if !strings.Contains(buildSummaryPrompt(false), "You MUST summarize the conversation above") {
		t.Error("fresh summary prompt missing the summarize instruction")
	}
	if !strings.Contains(buildSummaryPrompt(true), "Update the existing checkpoint") {
		t.Error("update summary prompt missing the update instruction")
	}
}

func TestCheckpointWrapRoundTrip(t *testing.T) {
	content := checkpointMessageContent("my summary")
	msg := openai.Message{Role: "user", Content: content}
	if !isCheckpointMessage(msg) {
		t.Error("checkpoint message not recognized as one")
	}
	if got := checkpointSummary(content); got != "my summary" {
		t.Errorf("checkpointSummary = %q, want %q", got, "my summary")
	}
	if isCheckpointMessage(openai.Message{Role: "user", Content: "hello"}) {
		t.Error("plain user message recognized as a checkpoint")
	}
	if got := checkpointSummary("hello"); got != "" {
		t.Errorf("checkpointSummary of plain text = %q, want empty", got)
	}
}

func TestClipSummaryTranscript(t *testing.T) {
	big := strings.Repeat("z", 5000)
	msgs := []openai.Message{
		{Role: "user", Content: "hello"},
		{Role: "tool", Content: big, ToolCallID: "c1"},
	}
	clipped := clipSummaryTranscript(msgs)
	if clipped[0].Content != "hello" {
		t.Error("clipping changed a non-tool message")
	}
	if !strings.Contains(clipped[1].Content, "[clipped") || len(clipped[1].Content) >= len(big) {
		t.Errorf("tool message not clipped: len %d", len(clipped[1].Content))
	}
	if msgs[1].Content != big {
		t.Error("clipping mutated the original messages")
	}
}

// --- compactHistory ---------------------------------------------------------

func TestCompactHistorySummarizes(t *testing.T) {
	setCompactionConfig(t, defaultCompactionThresholdTokens, 20)
	srv := newScriptedChatServer(t, "Summary of the old conversation.")
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	history := longHistory()
	newHistory, summary, dropped, err := compactHistory(t.Context(), client, "test-model", history)
	if err != nil {
		t.Fatalf("compactHistory: %v", err)
	}
	if dropped != 4 {
		t.Fatalf("dropped = %d, want 4", dropped)
	}
	if summary != "Summary of the old conversation." {
		t.Errorf("summary = %q", summary)
	}
	if len(newHistory) != 2 {
		t.Fatalf("new history has %d messages, want 2 (checkpoint + current user)", len(newHistory))
	}
	if !isCheckpointMessage(newHistory[0]) {
		t.Errorf("new history[0] = %+v, want a checkpoint user message", newHistory[0])
	}
	if got := checkpointSummary(newHistory[0].Content); got != summary {
		t.Errorf("checkpoint carries summary %q, want %q", got, summary)
	}
	if newHistory[1].Content != "hi" {
		t.Errorf("new history[1] = %q, want the current user message", newHistory[1].Content)
	}
	// The summary request asked to summarize the old exchanges.
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1 (the summary)", len(reqs))
	}
	if !strings.Contains(reqs[0].Messages[len(reqs[0].Messages)-1].Content, "You MUST summarize") {
		t.Error("summary request does not end with the summary prompt")
	}
	if len(reqs[0].Tools) != 0 {
		t.Errorf("summary request declares %d tools, want none", len(reqs[0].Tools))
	}
}

func TestCompactHistoryNothingToCompact(t *testing.T) {
	setCompactionConfig(t, defaultCompactionThresholdTokens, 20)
	srv := newScriptedChatServer(t, "unused")
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	history := []openai.Message{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "hello"}}
	newHistory, _, dropped, err := compactHistory(t.Context(), client, "test-model", history)
	if err != nil {
		t.Fatalf("compactHistory: %v", err)
	}
	if dropped != 0 {
		t.Errorf("dropped = %d, want 0", dropped)
	}
	if len(newHistory) != len(history) {
		t.Errorf("history changed: %d messages, want %d", len(newHistory), len(history))
	}
	if turns, summaries := srv.counts(); turns != 0 || summaries != 0 {
		t.Errorf("server saw %d turns + %d summaries, want none (no summary request)", turns, summaries)
	}
}

// --- automatic compaction in the loop --------------------------------------

func TestAutoCompactionInLoop(t *testing.T) {
	setCompactionConfig(t, 100, 20)
	srv := newScriptedChatServer(t, "Summary of the old conversation.",
		scriptedTurn{lines: sseText("Final answer.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build", longHistory(), exec)
	done := findCompactionEvent(events, "done")
	if done == nil {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	if done.text != "Final answer." {
		t.Errorf("done text = %q, want %q", done.text, "Final answer.")
	}
	compacted := findCompactionEvent(events, "compacted")
	if compacted == nil {
		t.Fatalf("events = %v, want a compacted event", compactionEventKinds(events))
	}
	if compacted.compacted != 4 {
		t.Errorf("compacted count = %d, want 4", compacted.compacted)
	}
	if compacted.summary != "Summary of the old conversation." {
		t.Errorf("compacted summary = %q", compacted.summary)
	}
	turns := srv.turnRequests()
	if len(turns) != 1 {
		t.Fatalf("server saw %d turn requests, want 1", len(turns))
	}
	msgs := turns[0].Messages
	if len(msgs) != 3 {
		t.Fatalf("turn request has %d messages, want 3 (system + checkpoint + current user)", len(msgs))
	}
	if !isCheckpointMessage(msgs[1]) {
		t.Errorf("turn request message[1] = %+v, want the checkpoint", msgs[1])
	}
	if msgs[2].Content != "hi" {
		t.Errorf("turn request message[2] = %q, want the current user message", msgs[2].Content)
	}
	if turns, summaries := srv.counts(); turns != 1 || summaries != 1 {
		t.Errorf("server saw %d turns + %d summaries, want 1 + 1", turns, summaries)
	}
}

// sseLengthReasoningOnly is an SSE script for a reasoning-only reply cut
// by the output token limit: reasoning deltas only, no content, then
// finish_reason "length".
func sseLengthReasoningOnly(reasoning string) []string {
	return []string{
		fmt.Sprintf(`data: {"choices":[{"delta":{"reasoning_content":%q}}]}`, reasoning),
		`data: {"choices":[{"delta":{},"finish_reason":"length"}]}`,
	}
}

// --- finish_reason "length" --------------------------------------------------

func TestLengthContinuesWithContinuePrompt(t *testing.T) {
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseLength("Partial answer, cut off mid-sentence...")},
		scriptedTurn{lines: sseText("Final answer, continued.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "ask something"}}, exec)
	if findCompactionEvent(events, "continued") == nil {
		t.Fatalf("events = %v, want a continued event", compactionEventKinds(events))
	}
	done := findCompactionEvent(events, "done")
	if done == nil {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	if done.text != "Final answer, continued." {
		t.Errorf("done text = %q, want the continued reply", done.text)
	}
	turns := srv.turnRequests()
	if len(turns) != 2 {
		t.Fatalf("server saw %d turn requests, want 2 (truncated + continued)", len(turns))
	}
	msgs := turns[1].Messages
	if len(msgs) != 4 {
		t.Fatalf("continued request has %d messages, want 4 (system + user + partial assistant + continue prompt)", len(msgs))
	}
	if msgs[2].Role != "assistant" || msgs[2].Content != "Partial answer, cut off mid-sentence..." {
		t.Errorf("continued request message[2] = %+v, want the partial assistant reply", msgs[2])
	}
	if msgs[3].Role != "user" || msgs[3].Content != continueAfterOutputLimit {
		t.Errorf("continued request message[3] = %+v, want CONTINUE_AFTER_OUTPUT_LIMIT", msgs[3])
	}
}

func TestLengthReasoningOnlyDoesNotSendEmptyAssistant(t *testing.T) {
	// A reasoning-only reply cut by the output token limit must
	// not send an assistant message without content or
	// tool_calls on the continuation request: llama.cpp rejects
	// {"role":"assistant","reasoning_content":"..."} with 400
	// "Assistant message must contain either 'content' or
	// 'tool_calls'!". Only the continuation prompt goes out.
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseLengthReasoningOnly("thinking hard...")},
		scriptedTurn{lines: sseText("Final answer.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "ask something"}}, exec)
	done := findCompactionEvent(events, "done")
	if done == nil {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	if done.text != "Final answer." {
		t.Errorf("done text = %q, want the continued reply", done.text)
	}
	turns := srv.turnRequests()
	if len(turns) != 2 {
		t.Fatalf("server saw %d turn requests, want 2 (truncated + continued)", len(turns))
	}
	msgs := turns[1].Messages
	if len(msgs) != 3 {
		t.Fatalf("continued request has %d messages, want 3 (system + user + continue prompt)", len(msgs))
	}
	for _, m := range msgs {
		if m.Role == "assistant" && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 {
			t.Errorf("continued request sends assistant message without content or tool_calls: %+v", m)
		}
	}
	if msgs[2].Role != "user" || msgs[2].Content != continueAfterOutputLimit {
		t.Errorf("continued request message[2] = %+v, want CONTINUE_AFTER_OUTPUT_LIMIT", msgs[2])
	}
}

func TestShrinkHistoryLevel3DropsEmptiedAssistant(t *testing.T) {
	// Level 3 drops the calls of an assistant message that
	// only made tool calls, with no text — and must drop the
	// message itself with them. Before the fix the message
	// survived with neither content nor tool_calls, and the
	// retried request after an overflow 400d on llama.cpp
	// ("Assistant message must contain either 'content' or
	// 'tool_calls'!").
	readCall := openai.ToolCall{ID: "c1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"pista.gd"}`}}
	msgs := []openai.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "old question"},
		{Role: "assistant", ToolCalls: []openai.ToolCall{readCall}},
		{Role: "tool", Content: "file content here", ToolCallID: "c1"},
		{Role: "assistant", Content: "here is the answer"},
		{Role: "user", Content: "new question"},
	}
	shrunk := shrinkHistoryLevel(msgs, 1, 3)
	for _, m := range shrunk {
		if m.Role == "assistant" && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 {
			t.Errorf("level 3 kept an empty assistant message: %+v", m)
		}
		if m.Role == "tool" && m.ToolCallID == "c1" {
			t.Errorf("level 3 kept the emptied tool row: %+v", m)
		}
	}
	// The text assistant survives the level (clipped, not
	// dropped) and the user messages are untouched.
	found := false
	for _, m := range shrunk {
		if m.Role == "assistant" && m.Content == "here is the answer" {
			found = true
		}
	}
	if !found {
		t.Errorf("level 3 dropped the text assistant: %+v", shrunk)
	}
	if len(shrunk) != 4 {
		t.Errorf("level 3 kept %d messages, want 4 (system + 2 users + text assistant)", len(shrunk))
	}
	// Levels 1 and 2 keep the call: the assistant is valid
	// there (it still has its tool_calls), so nothing is
	// dropped for it.
	for _, level := range []int{1, 2} {
		kept := shrinkHistoryLevel(msgs, 1, level)
		calls := false
		for _, m := range kept {
			if m.Role == "assistant" && len(m.ToolCalls) == 1 && m.ToolCalls[0].ID == "c1" {
				calls = true
			}
		}
		if !calls {
			t.Errorf("level %d dropped the tool-call assistant, want it kept", level)
		}
	}
}

func TestLengthThreeStrikesErrors(t *testing.T) {
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseLength("part one...")},
		scriptedTurn{lines: sseLength("part two...")},
		scriptedTurn{lines: sseLength("part three...")},
		scriptedTurn{lines: sseText("never reached")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "ask something"}}, exec)
	errEv := findCompactionEvent(events, "error")
	if errEv == nil {
		t.Fatalf("events = %v, want an error event after 3 truncations", compactionEventKinds(events))
	}
	if !strings.Contains(errEv.err.Error(), "output-limit") || !strings.Contains(errEv.err.Error(), "3 truncated") {
		t.Errorf("error = %q, want the output-limit message naming 3 truncations", errEv.err.Error())
	}
	if findCompactionEvent(events, "done") != nil {
		t.Error("turn ended with done after 3 truncations, want an error")
	}
	turns := srv.turnRequests()
	if len(turns) != 3 {
		t.Errorf("server saw %d turn requests, want 3 (no 4th attempt)", len(turns))
	}
}

// TestLlamaLengthReasoningOnlyThenCompletes: the screenshot
// failure — a llama.cpp reasoning model truncates reasoning-only
// (no visible text), the reasoning cannot go back into the
// history, and the generic continuation prompt made it
// re-reason from scratch and truncate again until the turn
// died. For a detected llama.cpp server the continuation
// prompt tells it to emit the result directly, and two
// no-progress truncations do not kill the turn.
func TestLlamaLengthReasoningOnlyThenCompletes(t *testing.T) {
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseLengthReasoningOnly("thinking hard...")},
		scriptedTurn{lines: sseLengthReasoningOnly("thinking again...")},
		scriptedTurn{lines: sseText("Final answer.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoopLlama(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "ask something"}}, exec, 32768)
	done := findCompactionEvent(events, "done")
	if done == nil {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	if done.text != "Final answer." {
		t.Errorf("done text = %q, want the final reply", done.text)
	}
	turns := srv.turnRequests()
	if len(turns) != 3 {
		t.Fatalf("server saw %d turn requests, want 3", len(turns))
	}
	msgs := turns[1].Messages
	last := msgs[len(msgs)-1]
	if last.Role != "user" || last.Content != continueAfterReasoningLimitLlama {
		t.Errorf("continuation prompt = %+v, want the no-re-reasoning llama prompt", last)
	}
}

// TestLlamaLengthTextProgressBeyondThreeStrikes: visible-text
// truncations are progress, so a llama.cpp turn continues past
// the three-strikes death that ends a normal provider's turn,
// until the reply completes.
func TestLlamaLengthTextProgressBeyondThreeStrikes(t *testing.T) {
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseLength("part one...")},
		scriptedTurn{lines: sseLength("part two...")},
		scriptedTurn{lines: sseLength("part three...")},
		scriptedTurn{lines: sseLength("part four...")},
		scriptedTurn{lines: sseText("part five, done.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoopLlama(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "ask something"}}, exec, 32768)
	done := findCompactionEvent(events, "done")
	if done == nil {
		t.Fatalf("events = %v, want a done event after 4 truncations", compactionEventKinds(events))
	}
	if done.text != "part five, done." {
		t.Errorf("done text = %q, want the completed reply", done.text)
	}
	if turns := srv.turnRequests(); len(turns) != 5 {
		t.Errorf("server saw %d turn requests, want 5", len(turns))
	}
}

// TestLlamaLengthNoProgressStops: a llama.cpp model stuck
// reasoning-only every round still stops — after three
// no-progress truncations — with an error naming the server's
// context size and --ctx-size, not a provider output limit.
func TestLlamaLengthNoProgressStops(t *testing.T) {
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseLengthReasoningOnly("thinking...")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoopLlama(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "ask something"}}, exec, 16384)
	errEv := findCompactionEvent(events, "error")
	if errEv == nil {
		t.Fatalf("events = %v, want an error event", compactionEventKinds(events))
	}
	for _, want := range []string{"output-limit", "16384", "--ctx-size"} {
		if !strings.Contains(errEv.err.Error(), want) {
			t.Errorf("error = %q, want it to mention %q", errEv.err.Error(), want)
		}
	}
	if turns := srv.turnRequests(); len(turns) != 3 {
		t.Errorf("server saw %d turn requests, want 3 (no-progress guard)", len(turns))
	}
}

// TestLlamaTruncatedToolCallArgsGrowingCompletes: incomplete
// tool-call arguments that grow each round are progress, so
// the turn survives past three truncations and the completed
// call finally runs.
func TestLlamaTruncatedToolCallArgsGrowingCompletes(t *testing.T) {
	truncated := func(args string) scriptedTurn {
		return scriptedTurn{lines: []string{
			fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":%q}}]}}]}`, args),
			`data: {"choices":[{"delta":{},"finish_reason":"length"}]}`,
		}}
	}
	srv := newScriptedChatServer(t, "unused",
		truncated(`{"command":"echo a`),
		truncated(`{"command":"echo ab`),
		truncated(`{"command":"echo abc`),
		truncated(`{"command":"echo abcd`),
		scriptedTurn{lines: []string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"name":"shell","arguments":"{\"command\":\"echo abcde\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		}},
		scriptedTurn{lines: sseText("done")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "abcde"}
	events := collectLoopLlama(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "run something"}}, exec, 32768)
	if findCompactionEvent(events, "error") != nil {
		t.Fatalf("events = %v, want no error event", compactionEventKinds(events))
	}
	if done := findCompactionEvent(events, "done"); done == nil || done.text != "done" {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	if calls := exec.recorded(); len(calls) != 1 || calls[0].ID != "call_2" {
		t.Errorf("executor calls = %+v, want only the completed call_2", calls)
	}
}

// TestLlamaMaxTokensWholeRoom: a detected llama.cpp server
// gets the whole context room as max_tokens — no 32k fallback
// cap — while a normal provider on the same window keeps the
// capped OutputLimit.
func TestLlamaMaxTokensWholeRoom(t *testing.T) {
	history := []openai.Message{{Role: "user", Content: "ask something"}}
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseText("ok")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	collectLoopLlama(t, client, "test-model", "build", history, &stubExecutor{result: "unused"}, 131072)
	turns := srv.turnRequests()
	if len(turns) != 1 {
		t.Fatalf("server saw %d turn requests, want 1", len(turns))
	}
	if turns[0].MaxTokens <= 32000 {
		t.Errorf("llama max_tokens = %d, want the whole room of a 128k window (> 32000)", turns[0].MaxTokens)
	}
	if turns[0].MaxTokens > 131072 {
		t.Errorf("llama max_tokens = %d, want it within the server context", turns[0].MaxTokens)
	}

	srv2 := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseText("ok")})
	client2 := openai.NewClient(srv2.URL+"/v1", "test-key")
	collectLoopWindow(t, client2, "test-model", "build", history, &stubExecutor{result: "unused"}, 131072)
	turns2 := srv2.turnRequests()
	if len(turns2) != 1 {
		t.Fatalf("server saw %d turn requests, want 1", len(turns2))
	}
	if turns2[0].MaxTokens != 32000 {
		t.Errorf("non-llama max_tokens = %d, want the unchanged 32000 cap", turns2[0].MaxTokens)
	}
}

// assertWireValid fails the test unless every assistant tool
// call in msgs has exactly one matching tool result after it
// and every tool result answers an earlier call.
func assertWireValid(t *testing.T, msgs []openai.Message) {
	t.Helper()
	calls := map[string]bool{}
	results := map[string]bool{}
	for _, m := range msgs {
		if m.Role == "assistant" {
			for _, c := range m.ToolCalls {
				if c.ID == "" {
					t.Errorf("wire carries a tool call with no id: %+v", msgs)
				}
				calls[c.ID] = true
			}
		}
		if m.Role == "tool" {
			if !calls[m.ToolCallID] {
				t.Errorf("wire carries a tool result for unknown call %q: %+v", m.ToolCallID, msgs)
			}
			if results[m.ToolCallID] {
				t.Errorf("wire carries two results for call %q", m.ToolCallID)
			}
			results[m.ToolCallID] = true
		}
	}
	for id := range calls {
		if !results[id] {
			t.Errorf("wire carries tool call %q with no result: %+v", id, msgs)
		}
	}
}

func poisonedHistory() []openai.Message {
	call := func(id, name string) openai.ToolCall {
		return openai.ToolCall{ID: id, Type: "function", Function: openai.FunctionCall{Name: name, Arguments: "{}"}}
	}
	return []openai.Message{
		{Role: "user", Content: "do the thing"},
		{Role: "assistant", ToolCalls: []openai.ToolCall{call("c1", "read"), call("c2", "shell"), call("c3", "grep")}},
		{Role: "tool", Content: "file contents", ToolCallID: "c1"},
		// c2/c3 results never landed (the turn died mid-round),
		// plus an orphan result and a duplicate.
		{Role: "tool", Content: "ghost", ToolCallID: "nope"},
		{Role: "tool", Content: "file contents again", ToolCallID: "c1"},
		{Role: "assistant", Content: "partial", ToolCalls: []openai.ToolCall{call("", "write")}},
		{Role: "user", Content: "continua"},
	}
}

// TestRepairToolCallHistory: orphan calls get a synthetic error
// result, orphan/duplicate results drop, empty ids are minted.
func TestRepairToolCallHistory(t *testing.T) {
	out := repairToolCallHistory(poisonedHistory())
	assertWireValid(t, out)
	var synthetic int
	for _, m := range out {
		if m.Role == "tool" && m.Content == interruptedToolResult {
			synthetic++
		}
		if m.Content == "ghost" || m.Content == "file contents again" {
			t.Errorf("repaired history kept %q, want orphan/duplicate results dropped", m.Content)
		}
	}
	if synthetic != 3 {
		t.Errorf("synthetic results = %d, want 3 (c2, c3, the id-less write)", synthetic)
	}
}

// TestLoopPoisonedHistoryHeals: a session persisted with orphan
// tool calls produces a wire-valid request on next use instead
// of bricking every provider.
func TestLoopPoisonedHistoryHeals(t *testing.T) {
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseText("recovered")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	events := collectLoop(t, client, "test-model", "build", poisonedHistory(), &stubExecutor{result: "unused"})
	if done := findCompactionEvent(events, "done"); done == nil || done.text != "recovered" {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	turns := srv.turnRequests()
	if len(turns) != 1 {
		t.Fatalf("server saw %d turn requests, want 1", len(turns))
	}
	assertWireValid(t, turns[0].Messages)
}

// TestSummarizePoisonedHistoryAnd413Shrink: the summary request
// over a poisoned, oversized transcript is repaired, and a 413
// rejection retries with a smaller transcript until it fits.
func TestSummarizePoisonedHistoryAnd413Shrink(t *testing.T) {
	var mu sync.Mutex
	var summaryReqs []openai.ChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openai.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		mu.Lock()
		summaryReqs = append(summaryReqs, req)
		n := len(summaryReqs)
		mu.Unlock()
		if n < 3 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			fmt.Fprint(w, `{"error":{"message":"request entity too large","type":"server_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"the summary"}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
	}))
	t.Cleanup(srv.Close)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	transcript := poisonedHistory()
	// Pad with old exchanges so shrinking has something to drop,
	// and an image part that must not ride along.
	for i := 0; i < 8; i++ {
		transcript = append([]openai.Message{
			{Role: "user", Content: strings.Repeat("old ", 200)},
			{Role: "assistant", Content: strings.Repeat("older ", 200)},
		}, transcript...)
	}
	transcript = append(transcript, openai.Message{Role: "user", Parts: []openai.ContentPart{
		openai.TextPart("look"), openai.ImagePart("data:image/png;base64," + strings.Repeat("A", 100000)),
	}})
	summary, err := summarizeHistory(context.Background(), client, "test-model", transcript, false, 32768, false)
	if err != nil {
		t.Fatalf("summarizeHistory: %v", err)
	}
	if summary != "the summary" {
		t.Errorf("summary = %q, want %q", summary, "the summary")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(summaryReqs) != 3 {
		t.Fatalf("summary requests = %d, want 3 (413, 413, fits)", len(summaryReqs))
	}
	for i, req := range summaryReqs {
		assertWireValid(t, req.Messages)
		for _, m := range req.Messages {
			for _, part := range m.Parts {
				if part.Type == "image_url" {
					t.Errorf("summary request %d carries an image part", i)
				}
			}
		}
	}
	if len(summaryReqs[2].Messages) >= len(summaryReqs[0].Messages) {
		t.Errorf("shrunk summary request has %d messages, want fewer than the first %d",
			len(summaryReqs[2].Messages), len(summaryReqs[0].Messages))
	}
}

func TestLengthStreakResetsOnToolRound(t *testing.T) {
	// length, then a tool round, then length again: the tool
	// round is progress, so the streak restarts and the turn
	// does not fail on the second truncation.
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{lines: sseLength("part one...")},
		scriptedTurn{lines: []string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_read_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"f.txt\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		}},
		scriptedTurn{lines: sseLength("part two...")},
		scriptedTurn{lines: sseText("done after tool round.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "file content"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "ask something"}}, exec)
	if findCompactionEvent(events, "error") != nil {
		t.Fatalf("events = %v, want no error: the tool round resets the streak", compactionEventKinds(events))
	}
	done := findCompactionEvent(events, "done")
	if done == nil || done.text != "done after tool round." {
		t.Fatalf("events = %v, want a done with the final text", compactionEventKinds(events))
	}
}

// TestIsBadToolCallJSONError: only the llama.cpp 500 rejecting
// the model's tool-call arguments as invalid JSON counts —
// other 500s, other statuses, and non-provider errors do not.
func TestIsBadToolCallJSONError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"llama.cpp 500", &openai.ProviderError{Status: 500, Message: "provider returned 500: Failed to parse tool call arguments as JSON: [json.exception.parse_error.101] parse error at line 2, column 0"}, true},
		{"other 500", &openai.ProviderError{Status: 500, Message: "provider returned 500: Internal server error"}, false},
		{"400 with same text", &openai.ProviderError{Status: 400, Message: "provider returned 400: Failed to parse tool call arguments as JSON"}, false},
		{"plain error", fmt.Errorf("provider returned 500: Failed to parse tool call arguments as JSON"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := isBadToolCallJSONError(tc.err); got != tc.want {
			t.Errorf("isBadToolCallJSONError(%v) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// --- overflow -----------------------------------------------------------------

func TestOverflowCompactsAndRetriesOnce(t *testing.T) {
	setCompactionConfig(t, defaultCompactionThresholdTokens, 20)
	srv := newScriptedChatServer(t, "Summary of the old conversation.",
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{lines: sseText("Recovered after overflow.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build", longHistory(), exec)
	if findCompactionEvent(events, "compacted") == nil {
		t.Fatalf("events = %v, want a compacted event", compactionEventKinds(events))
	}
	done := findCompactionEvent(events, "done")
	if done == nil {
		t.Fatalf("events = %v, want a done event after the retry", compactionEventKinds(events))
	}
	if done.text != "Recovered after overflow." {
		t.Errorf("done text = %q", done.text)
	}
	turns := srv.turnRequests()
	if len(turns) != 2 {
		t.Fatalf("server saw %d turn requests, want 2 (overflowed + retried)", len(turns))
	}
	msgs := turns[1].Messages
	if len(msgs) < 2 || !isCheckpointMessage(msgs[1]) {
		t.Errorf("retried request = %+v, want the checkpoint as message[1]", msgs)
	}
	if turns, summaries := srv.counts(); turns != 2 || summaries != 1 {
		t.Errorf("server saw %d turns + %d summaries, want 2 + 1", turns, summaries)
	}
}

func TestOverflowTwiceRecovers(t *testing.T) {
	// Progressive recovery (opencode's SHRINK_STEPS): two
	// overflows in a row no longer end the turn -- each retry
	// shrinks the request further (a second compaction, then
	// the progressive levels) until the third request fits.
	setCompactionConfig(t, defaultCompactionThresholdTokens, 20)
	srv := newScriptedChatServer(t, "Summary of the old conversation.",
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{lines: sseText("Recovered after two overflows.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build", longHistory(), exec)
	if errEv := findCompactionEvent(events, "error"); errEv != nil {
		t.Fatalf("events = %v, want no error after two overflows, got %v", compactionEventKinds(events), errEv.err)
	}
	done := findCompactionEvent(events, "done")
	if done == nil {
		t.Fatalf("events = %v, want a done event after the retries", compactionEventKinds(events))
	}
	if done.text != "Recovered after two overflows." {
		t.Errorf("done text = %q", done.text)
	}
	turns, summaries := srv.counts()
	if turns != 3 {
		t.Errorf("server saw %d turn requests, want 3 (two overflows + retried)", turns)
	}
	if summaries != 2 {
		t.Errorf("server saw %d summary requests, want 2 (one per recovery; the second re-summarizes the checkpoint)", summaries)
	}
}

func TestOverflowWithNothingToCompactErrors(t *testing.T) {
	// A single-exchange history cannot be compacted, so the
	// overflow ends the turn at once instead of retrying a
	// request that is still too long.
	srv := newScriptedChatServer(t, "unused",
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{lines: sseText("never reached")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "hi"}}, exec)
	errEv := findCompactionEvent(events, "error")
	if errEv == nil {
		t.Fatalf("events = %v, want an error event", compactionEventKinds(events))
	}
	if !strings.Contains(errEv.err.Error(), "nothing left to compact") {
		t.Errorf("error = %q, want the nothing-to-compact message", errEv.err.Error())
	}
	if turns, _ := srv.counts(); turns != 1 {
		t.Errorf("server saw %d turn requests, want 1 (no retry)", turns)
	}
}

func TestRecoverFromOverflowLevel3DropsEmptiedAssistant(t *testing.T) {
	// The overflow retry runs the progressive levels when
	// compaction alone does not fit the target: level 3 must
	// not leave an emptied assistant in the retried request.
	srv := newScriptedChatServer(t, "unused")
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	long := strings.Repeat("x", 1500)
	readCall := openai.ToolCall{ID: "c1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"pista.gd"}`}}
	msgs := []openai.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "old question"},
		{Role: "assistant", ToolCalls: []openai.ToolCall{readCall}},
		{Role: "tool", Content: long, ToolCallID: "c1"},
		{Role: "user", Content: "new question"},
	}
	// keepStep huge: nothing compacts (no summary request),
	// so the levels do the shrinking; target tiny: all three
	// levels run.
	newMessages, _, _, changed, err := recoverFromOverflow(context.Background(), client, "test-model", msgs, 1, 4096, 1000, 100000, 10, false)
	if err != nil {
		t.Fatalf("recoverFromOverflow error: %v", err)
	}
	if !changed {
		t.Fatal("recoverFromOverflow changed nothing, want a shrink")
	}
	for _, m := range newMessages {
		if m.Role == "assistant" && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 {
			t.Errorf("recovered messages keep an empty assistant: %+v", m)
		}
	}
	if _, summaries := srv.counts(); summaries != 0 {
		t.Errorf("server saw %d summary requests, want 0 (nothing compacted)", summaries)
	}
}

// --- transcript application ----------------------------------------------------

func TestApplyCompactionToTranscript(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	sessionReasoning["s1"] = []reasoningState{{content: "think1"}, {content: "think2"}}
	s := &Session{id: "s1", messages: []Message{
		{Role: "user", Body: "q1"},
		{Role: "assistant", Body: "a1", toolCalls: []openai.ToolCall{{ID: "c1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: "{}"}}}},
		{Role: "tool", Title: "read", Body: "f.txt", Detail: "content", toolCallID: "c1"},
		{Role: "assistant", Body: "done"},
		{Role: "footer", Body: "fake/auto"},
		{Role: "user", Body: "q2"},
	}}
	if !applyCompactionToTranscript(s, "summary text", 3) {
		t.Fatal("applyCompactionToTranscript returned false")
	}
	if len(s.messages) != 4 {
		t.Fatalf("transcript has %d messages, want 4 (checkpoint + done + footer + q2)", len(s.messages))
	}
	if s.messages[0].Role != "compaction" || s.messages[0].Detail != "summary text" {
		t.Errorf("messages[0] = %+v, want the checkpoint with the summary", s.messages[0])
	}
	if s.messages[1].Body != "done" || s.messages[2].Role != "footer" || s.messages[3].Body != "q2" {
		t.Errorf("kept tail = %+v, want done + footer + q2", s.messages[1:])
	}
	// The dropped assistant message shifts the reasoning table.
	if entries := sessionReasoning["s1"]; len(entries) != 1 || entries[0].content != "think2" {
		t.Errorf("reasoning entries = %+v, want only think2", entries)
	}
	// More dropped than mapped: nothing changes.
	before := len(s.messages)
	if applyCompactionToTranscript(s, "x", 99) {
		t.Error("applyCompactionToTranscript with dropped=99 returned true")
	}
	if len(s.messages) != before {
		t.Error("failed apply changed the transcript")
	}
}

// --- manual /compact -----------------------------------------------------------

func TestManualCompact(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	// No setCompactionConfig: the budget comes from the
	// resolved window now (the provider reports none, so the
	// 4,096-token default, keep 512). The history needs four
	// old exchanges (~880 tokens) to exceed that keep: /compact
	// drops the first two exchanges and keeps the last two
	// plus the current exchange.
	srv := newScriptedChatServer(t, "Summary of the old conversation.")
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	long := strings.Repeat("x", 400)
	transcript := longTranscript()
	more := []Message{
		{Role: "user", Body: "old question three " + long},
		{Role: "assistant", Body: "old answer three " + long},
		{Role: "user", Body: "old question four " + long},
		{Role: "assistant", Body: "old answer four " + long},
	}
	// Insert the extra exchanges before the current "hi".
	m.cur().messages = append(append(append([]Message{}, transcript[:4]...), more...), transcript[4:]...)
	ok, cmd := m.runSlashCommand("compact")
	if !ok {
		t.Fatal("runSlashCommand(\"compact\") returned false")
	}
	if cmd == nil {
		t.Fatal("runSlashCommand(\"compact\") returned no command")
	}
	if m.cur().busyPhase != "compacting" {
		t.Errorf("busy phase = %q, want compacting while the summary runs", m.cur().busyPhase)
	}
	msg := cmd()
	updated, _ := m.Update(msg)
	mm := updated.(Model)
	msgs := mm.cur().messages
	if len(msgs) == 0 || msgs[0].Role != "compaction" {
		t.Fatalf("transcript first message = %+v, want the checkpoint", firstOrNil(msgs))
	}
	if msgs[0].Detail != "Summary of the old conversation." {
		t.Errorf("checkpoint summary = %q", msgs[0].Detail)
	}
	if len(msgs) < 2 || msgs[1].Body != "old question three "+long {
		t.Errorf("transcript[1] = %+v, want the kept third exchange's question", firstOrNil(msgs[1:]))
	}
	found := false
	for _, msg := range msgs {
		if msg.Role == "system" && strings.Contains(msg.Body, "summarized 4 messages") {
			found = true
		}
	}
	if !found {
		t.Errorf("transcript has no notice with the summarized count: %+v", msgs)
	}
	if mm.cur().busyPhase != "" {
		t.Errorf("busy phase after compact = %q, want empty", mm.cur().busyPhase)
	}
	// The next turn still sees the checkpoint + the kept tail.
	hist := mm.agentHistory(mm.cur())
	if len(hist) != 7 {
		t.Fatalf("agent history has %d messages, want 7 (checkpoint + kept two exchanges + hi + hello)", len(hist))
	}
	if !isCheckpointMessage(hist[0]) {
		t.Errorf("history[0] = %+v, want the checkpoint user message", hist[0])
	}
}

func firstOrNil(msgs []Message) any {
	if len(msgs) == 0 {
		return nil
	}
	return msgs[0]
}

func TestManualCompactNeedsProvider(t *testing.T) {
	m := tempConfigModel(t)
	// No provider: disable the compiled-in module first.
	m.setModuleDisabled("commandcode", true)
	m.cur().messages = longTranscript()
	ok, cmd := m.runSlashCommand("compact")
	if !ok {
		t.Fatal("runSlashCommand(\"compact\") returned false")
	}
	if cmd != nil {
		t.Error("runSlashCommand(\"compact\") without a provider returned a command")
	}
	last := m.cur().messages[len(m.cur().messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "needs a provider model") {
		t.Errorf("last message = %+v, want the no-provider notice", last)
	}
}

func TestManualCompactWhileRunning(t *testing.T) {
	m := tempConfigModel(t)
	m.cur().running = true
	m.cur().messages = longTranscript()
	ok, cmd := m.runSlashCommand("compact")
	if !ok || cmd != nil {
		t.Errorf("runSlashCommand(\"compact\") while running = (%v, %v), want (true, nil)", ok, cmd)
	}
	last := m.cur().messages[len(m.cur().messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "while a turn is running") {
		t.Errorf("last message = %+v, want the running-turn notice", last)
	}
}

func TestManualCompactNothingToCompact(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv := newScriptedChatServer(t, "unused")
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	m.cur().messages = []Message{
		{Role: "user", Body: "hi"},
		{Role: "assistant", Body: "hello"},
	}
	ok, cmd := m.runSlashCommand("compact")
	if !ok || cmd == nil {
		t.Fatalf("runSlashCommand(\"compact\") = (%v, %v), want (true, cmd)", ok, cmd)
	}
	updated, _ := m.Update(cmd())
	mm := updated.(Model)
	last := mm.cur().messages[len(mm.cur().messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "Nothing to compact yet") {
		t.Errorf("last message = %+v, want the nothing-to-compact notice", last)
	}
	if turns, summaries := srv.counts(); turns != 0 || summaries != 0 {
		t.Errorf("server saw %d turns + %d summaries, want none", turns, summaries)
	}
}

// --- "continued" event in the TUI ----------------------------------------------

func TestContinuedEventStartsFreshAssistantMessage(t *testing.T) {
	m := tempConfigModel(t)
	m.agentGen = map[string]int{"s1": 1}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.cur().messages = []Message{
		{Role: "user", Body: "hi"},
		{Role: "assistant", Body: "Partial answer, cut off mid-sentence..."},
	}
	m.cur().running = true
	updated, _ := m.Update(agentEventMsg{ev: agentEvent{gen: 1, sessionID: "s1", kind: "continued"}})
	mm := updated.(Model)
	msgs := mm.cur().messages
	if len(msgs) != 3 {
		t.Fatalf("transcript has %d messages, want 3", len(msgs))
	}
	if msgs[1].Body != "Partial answer, cut off mid-sentence..." {
		t.Errorf("messages[1] = %q, want the partial reply kept", msgs[1].Body)
	}
	if msgs[2].Role != "assistant" || msgs[2].Body != "" {
		t.Errorf("messages[2] = %+v, want a fresh empty assistant message", msgs[2])
	}
}

// --- checkpoint persistence -----------------------------------------------------

func TestCheckpointPersistsAndReloads(t *testing.T) {
	st := openTestPersistStore(t)
	s := samplePersistSession()
	s.messages = append([]Message{{
		Role: "compaction", Title: "Compaction",
		Body:   "Context compacted — summarized 4 messages into a checkpoint.",
		Detail: "## Objective\n- Do the thing",
	}}, s.messages...)
	if err := PersistSession(st, s); err != nil {
		t.Fatalf("PersistSession: %v", err)
	}
	loaded, err := LoadPersistedSession(st, s.id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v", err)
	}
	if len(loaded.messages) == 0 || loaded.messages[0].Role != "compaction" {
		t.Fatalf("reloaded first message = %+v, want the checkpoint", firstOrNil(loaded.messages))
	}
	if loaded.messages[0].Detail != "## Objective\n- Do the thing" {
		t.Errorf("reloaded checkpoint summary = %q", loaded.messages[0].Detail)
	}
	// A reopened session still sends the checkpoint to the model.
	m := New(t.TempDir())
	hist := m.agentHistory(&loaded)
	if len(hist) == 0 || !isCheckpointMessage(hist[0]) {
		t.Fatalf("reloaded agent history[0] = %+v, want the checkpoint user message", firstOrNilMsg(hist))
	}
}

func firstOrNilMsg(msgs []openai.Message) any {
	if len(msgs) == 0 {
		return nil
	}
	return msgs[0]
}

// --- overflow end to end through the TUI -----------------------------------------

func TestOverflowEndToEndThroughTUI(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	// No setCompactionConfig: the budget comes from the
	// resolved window now (the provider reports none, so the
	// 4,096-token default, keep 512; the overflow learns a
	// smaller window and the recovery compacts with 85% of
	// that keep). Four old exchanges (~870 tokens) make the
	// recovery drop five of them.
	srv := newScriptedChatServer(t, "Summary of the old conversation.",
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{lines: sseText("Recovered after overflow.")})
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	long := strings.Repeat("x", 400)
	m.cur().messages = []Message{
		{Role: "user", Body: "old question one " + long},
		{Role: "assistant", Body: "old answer one " + long},
		{Role: "user", Body: "old question two " + long},
		{Role: "assistant", Body: "old answer two " + long},
		{Role: "user", Body: "old question three " + long},
		{Role: "assistant", Body: "old answer three " + long},
		{Role: "user", Body: "old question four " + long},
		{Role: "assistant", Body: "old answer four " + long},
	}
	m = typeText(t, m, "new question")
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil {
		t.Fatal("submit with a provider model returned no command")
	}
	sawCompacted := false
	mm, _ = drainWiringTurn(t, mm, func(ev agentEvent, m Model) {
		if ev.kind == "compacted" {
			sawCompacted = true
		}
	})
	if !sawCompacted {
		t.Error("turn never emitted a compacted event")
	}
	msgs := mm.cur().messages
	var checkpoint *Message
	var notice, answer string
	for i := range msgs {
		switch msgs[i].Role {
		case "compaction":
			checkpoint = &msgs[i]
		case "system":
			notice += msgs[i].Body
		case "assistant":
			answer += msgs[i].Body
		}
	}
	if checkpoint == nil {
		t.Fatalf("transcript has no checkpoint message: %+v", msgs)
	}
	if checkpoint.Detail != "Summary of the old conversation." {
		t.Errorf("checkpoint summary = %q", checkpoint.Detail)
	}
	if !strings.Contains(notice, "summarized 4 messages") || !strings.Contains(notice, "summarized 2 messages") {
		t.Errorf("transcript notice = %q, want both compactions (4 before the first request, 2 in the overflow recovery)", notice)
	}
	if !strings.Contains(answer, "Recovered after overflow.") {
		t.Errorf("transcript answer = %q, want the retried reply", answer)
	}
	// Two compactions: the resolved 4,096-token window
	// auto-compacts before the first request (the system prompt
	// alone is ~3k tokens), and the overflow recovery compacts
	// again before the retry.
	if turns, summaries := srv.counts(); turns != 2 || summaries != 2 {
		t.Errorf("server saw %d turns + %d summaries, want 2 + 2", turns, summaries)
	}
}

// --- slash list -------------------------------------------------------------------

func TestSlashListHasCompact(t *testing.T) {
	found := false
	for _, c := range slashCommands {
		if c.name == "compact" {
			found = true
			if c.desc == "" {
				t.Error("compact command has no description")
			}
		}
	}
	if !found {
		t.Error("slash command list has no compact entry")
	}
	if !isKnownSlash("compact") {
		t.Error("isKnownSlash(\"compact\") is false")
	}
}
