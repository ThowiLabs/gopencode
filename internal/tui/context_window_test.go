package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// Context-window scaling: the compaction budget, the model's
// window detection, and the progressive overflow recovery. The
// user hit this with a local llama.cpp model on a small window
// (4k–8k): the fixed 170k threshold never fired, the 15k keep
// alone exceeded the window, and one compaction + one retry was
// all the turn got before dying.

// --- budget -----------------------------------------------------------------

func TestCompactionBudgetScalesWithWindow(t *testing.T) {
	setCompactionConfig(t, defaultCompactionThresholdTokens, defaultCompactionKeepTokens)
	cases := []struct {
		window              int
		wantThreshold, want int
	}{
		// 8k: threshold 85% of the window, keep ~12%.
		{8192, 6964, 983},
		// 4k: the reserve floors at 1,024 and the keep at 512.
		{4096, 3072, 512},
		// 200k: the opencode-sized defaults, unchanged.
		{200000, 170000, 15000},
		// Unknown: the configured defaults (170k/15k).
		{0, 170000, 15000},
	}
	for _, tc := range cases {
		threshold, keep := compactionBudget(tc.window)
		if threshold != tc.wantThreshold || keep != tc.want {
			t.Errorf("compactionBudget(%d) = %d/%d, want %d/%d",
				tc.window, threshold, keep, tc.wantThreshold, tc.want)
		}
	}
}

// --- window detection ---------------------------------------------------------

func TestFetchModelsParsesNCtx(t *testing.T) {
	// llama.cpp's /v1/models: meta.n_ctx per model.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[
			{"id":"orca-13b","meta":{"n_ctx":8192}},
			{"id":"tiny","meta":{"n_ctx":4096}},
			{"id":"plain"}
		]}`)
	}))
	defer srv.Close()
	models, err := fetchOpenAIModelsDetailed(srv.URL+"/v1", "")
	if err != nil {
		t.Fatalf("fetchOpenAIModelsDetailed: %v", err)
	}
	want := map[string]int{"orca-13b": 8192, "tiny": 4096, "plain": 0}
	if len(models) != len(want) {
		t.Fatalf("models = %v, want %v", models, want)
	}
	for _, m := range models {
		if want[m.ID] != m.Context {
			t.Errorf("model %q context = %d, want %d", m.ID, m.Context, want[m.ID])
		}
	}

	// context_length variant (other OpenAI-compatible servers).
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"cl","context_length":32768}]}`)
	}))
	defer srv2.Close()
	models, err = fetchOpenAIModelsDetailed(srv2.URL+"/v1", "")
	if err != nil {
		t.Fatalf("fetchOpenAIModelsDetailed (context_length): %v", err)
	}
	if len(models) != 1 || models[0].Context != 32768 {
		t.Errorf("models = %v, want [{cl 32768}]", models)
	}
}

func TestProviderContextWindowPrecedence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// Manual field wins over the detected meta, which wins over
	// unknown.
	p := customProvider{ID: "llama", Name: "Llama", ContextWindow: 16384, ModelCtx: map[string]int{"orca": 8192}}
	if got := p.ContextWindowFor("orca"); got != 16384 {
		t.Errorf("ContextWindowFor = %d, want the manual 16384", got)
	}
	p.ContextWindow = 0
	if got := p.ContextWindowFor("orca"); got != 8192 {
		t.Errorf("ContextWindowFor = %d, want the detected 8192", got)
	}
	if got := p.ContextWindowFor("unknown-model"); got != 0 {
		t.Errorf("ContextWindowFor = %d, want 0 (unknown)", got)
	}
	// Persistence round-trip through providers.json.
	saveCustomProviders([]customProvider{p})
	got := loadCustomProviders()
	if len(got) != 1 {
		t.Fatalf("loaded %d providers, want 1", len(got))
	}
	if got[0].ModelCtx["orca"] != 8192 {
		t.Errorf("loaded ModelCtx = %v, want orca: 8192", got[0].ModelCtx)
	}
	p.ContextWindow = 4096
	saveCustomProviders([]customProvider{p})
	got = loadCustomProviders()
	if len(got) != 1 || got[0].ContextWindow != 4096 {
		t.Fatalf("loaded = %+v, want ContextWindow 4096", got)
	}
}

// --- provider form ------------------------------------------------------------

func TestProviderFormCtxWindow(t *testing.T) {
	srv, _ := fakeModelsServer(t, "orca-13b")
	m := tempConfigModel(t)
	m.openCustomProviderForm()
	m.customForm.values = [4]string{"Llama", srv.URL + "/v1", "", "8192"}
	m.customForm.focus = customFormFields - 1
	m, msg := submitForm(t, m)
	updated, _ := m.Update(msg)
	m = updated.(Model)
	p := m.findCustomProvider("llama")
	if p == nil || p.ContextWindow != 8192 {
		t.Fatalf("saved provider = %+v, want ContextWindow 8192", p)
	}
	if p.ContextWindowFor("orca-13b") != 8192 {
		t.Errorf("ContextWindowFor = %d, want 8192", p.ContextWindowFor("orca-13b"))
	}

	// An invalid window is rejected on the form, not saved.
	m2 := tempConfigModel(t)
	m2.openCustomProviderForm()
	m2.customForm.values = [4]string{"Llama", srv.URL + "/v1", "", "abc"}
	m2.customForm.focus = customFormFields - 1
	updated, cmd := m2.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m2 = updated.(Model)
	if cmd != nil {
		t.Error("submit with a non-numeric window returned a fetch command")
	}
	if m2.customForm.err != "Context window must be a number of tokens" {
		t.Errorf("err = %q, want the window error", m2.customForm.err)
	}

	// Empty means unknown: the provider saves without a window.
	m3 := tempConfigModel(t)
	m3.openCustomProviderForm()
	m3.customForm.values = [4]string{"Llama", srv.URL + "/v1", "", ""}
	m3.customForm.focus = customFormFields - 1
	m3, msg = submitForm(t, m3)
	updated, _ = m3.Update(msg)
	m3 = updated.(Model)
	p = m3.findCustomProvider("llama")
	if p == nil || p.ContextWindow != 0 {
		t.Fatalf("saved provider = %+v, want ContextWindow 0 (unknown)", p)
	}
}

// --- progressive overflow recovery --------------------------------------------

func TestOverflowProgressiveRecovery(t *testing.T) {
	// Three overflows in a row, then success: the turn shrinks
	// the request at each step (compaction, then the progressive
	// levels) and finishes instead of dying on the second
	// overflow, as it used to.
	setCompactionConfig(t, defaultCompactionThresholdTokens, 20)
	srv := newScriptedChatServer(t, "Summary of the old conversation.",
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{lines: sseText("Recovered after three overflows.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build", longHistory(), exec)
	if errEv := findCompactionEvent(events, "error"); errEv != nil {
		t.Fatalf("events = %v, want no error, got %v", compactionEventKinds(events), errEv.err)
	}
	done := findCompactionEvent(events, "done")
	if done == nil || done.text != "Recovered after three overflows." {
		t.Fatalf("events = %v, want a done with the recovered text", compactionEventKinds(events))
	}
	turns, _ := srv.counts()
	if turns != 4 {
		t.Errorf("server saw %d turn requests, want 4 (three overflows + retried)", turns)
	}
	// The retried request is smaller than the rejected one: the
	// shrink ladder actually shrank it.
	reqs := srv.turnRequests()
	if len(reqs) == 4 && estimateTokensForMessages(reqs[3].Messages) >= estimateTokensForMessages(reqs[0].Messages) {
		t.Errorf("last request estimate = %d, want it smaller than the first (%d)",
			estimateTokensForMessages(reqs[3].Messages), estimateTokensForMessages(reqs[0].Messages))
	}
}

func TestOverflowExhaustionErrors(t *testing.T) {
	// Five overflows in a row: the ladder is exhausted (4
	// shrink-and-retry rounds) and the turn ends with a clear
	// error — and no infinite loop: exactly 5 turn requests.
	setCompactionConfig(t, defaultCompactionThresholdTokens, 20)
	srv := newScriptedChatServer(t, "Summary of the old conversation.",
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build", longHistory(), exec)
	errEv := findCompactionEvent(events, "error")
	if errEv == nil {
		t.Fatalf("events = %v, want an error after the ladder is exhausted", compactionEventKinds(events))
	}
	if !strings.Contains(errEv.err.Error(), "still too long") || !strings.Contains(errEv.err.Error(), "4 times") {
		t.Errorf("error = %q, want the exhausted-ladder message", errEv.err.Error())
	}
	turns, _ := srv.counts()
	if turns != 5 {
		t.Errorf("server saw %d turn requests, want 5 (initial + 4 retries)", turns)
	}
}

// --- shrink levels ------------------------------------------------------------

func TestShrinkHistoryLevels(t *testing.T) {
	long := strings.Repeat("x", 5000)
	history := []openai.Message{
		{Role: "user", Content: "old question " + long},
		{Role: "assistant", Content: "old answer " + long, ToolCalls: []openai.ToolCall{
			{ID: "c1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"` + long + `"}`}},
		}},
		{Role: "tool", Content: "old tool output " + long, ToolCallID: "c1"},
		{Role: "user", Content: "current question"},
		{Role: "assistant", Content: "current answer"},
	}
	sys := []openai.Message{{Role: "system", Content: "sys"}}
	msgs := append(append([]openai.Message{}, sys...), history...)
	base := estimateTokensForMessages(msgs)

	// Level 1 clips the old tool output to 2,000 chars.
	l1 := shrinkHistoryLevel(msgs, 1, 1)
	if len(l1[3].Content) > summaryClipChars+100 {
		t.Errorf("level 1 tool output = %d chars, want it clipped to ~%d", len(l1[3].Content), summaryClipChars)
	}
	if l1[4].Content != "current question" || l1[5].Content != "current answer" {
		t.Error("level 1 touched the current exchange")
	}
	if estimateTokensForMessages(l1) >= base {
		t.Error("level 1 did not shrink the request")
	}

	// Level 2 removes the old tool output and clips the old
	// tool-call arguments.
	l2 := shrinkHistoryLevel(msgs, 1, 2)
	if l2[3].Content != "[tool output omitted to fit the context window]" {
		t.Errorf("level 2 tool output = %q, want the omission marker", l2[3].Content)
	}
	if len(l2[2].ToolCalls[0].Function.Arguments) > 300 {
		t.Errorf("level 2 tool args = %d chars, want them clipped", len(l2[2].ToolCalls[0].Function.Arguments))
	}
	if l2[2].ToolCalls[0].Function.Name != "read" {
		t.Error("level 2 dropped the tool call name")
	}
	// The original messages are untouched (level 2 deep-copies
	// the calls before clipping).
	if len(msgs[2].ToolCalls[0].Function.Arguments) < 4000 {
		t.Error("level 2 mutated the caller's messages")
	}

	// Level 3 drops old tool messages and clips old assistant
	// text — and the result is still a valid request (no
	// tool call without its result).
	l3 := shrinkHistoryLevel(msgs, 1, 3)
	for _, m := range l3 {
		if m.Role == "tool" {
			t.Errorf("level 3 kept a tool message: %+v", m)
		}
		if len(m.ToolCalls) > 0 {
			t.Errorf("level 3 kept tool calls on %+v", m)
		}
	}
	if len(l3) != 5 { // sys + old user + old assistant + current exchange, minus the tool row
		t.Errorf("level 3 = %d messages, want 5 (sys + old user + old assistant + current exchange)", len(l3))
	}
	if estimateTokensForMessages(l3) >= estimateTokensForMessages(l2) {
		t.Error("level 3 did not shrink further than level 2")
	}
}

// --- small window end to end ----------------------------------------------------

// windowEnforcingServer is a fake OpenAI-compatible server with a
// hard context window: it estimates prompt tokens like the loop
// does (content chars / 4 + per-message overhead) and rejects
// with a context_length_exceeded 400 when the estimate exceeds
// the window — like llama.cpp does. Summary requests get the
// summary text; turn requests get the reply text.
type windowEnforcingServer struct {
	*httptest.Server
	window  int
	summary string
	reply   string
}

func newWindowEnforcingServer(t *testing.T, window int, summary, reply string) *windowEnforcingServer {
	t.Helper()
	s := &windowEnforcingServer{window: window, summary: summary, reply: reply}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req openai.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		est := 0
		for _, m := range req.Messages {
			est += len(m.Content)/4 + 5
			for _, tc := range m.ToolCalls {
				est += len(tc.Function.Arguments) / 4
			}
		}
		if est > s.window {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, overflowErrBody)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		text := s.reply
		if isSummaryRequest(req) {
			text = s.summary
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", text)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(s.Close)
	return s
}

func TestSmallWindowSessionKeepsWorking(t *testing.T) {
	// A long session against an 8k window: the loop must
	// auto-compact early (threshold ~7k) and keep working —
	// the exact failure the user reported, where the session
	// died with a context overflow instead.
	window := 8192
	srv := newWindowEnforcingServer(t, window, "Summary of the long session.", "Done, working within the window.")
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	// 40 old exchanges of ~110 estimated tokens each, plus the
	// current question: ~7.8k tokens with the system prompt,
	// over the 6,964 auto-compaction threshold.
	var history []openai.Message
	long := strings.Repeat("x", 400)
	for i := 0; i < 20; i++ {
		history = append(history,
			openai.Message{Role: "user", Content: fmt.Sprintf("old question %d ", i) + long},
			openai.Message{Role: "assistant", Content: fmt.Sprintf("old answer %d ", i) + long},
		)
	}
	history = append(history, openai.Message{Role: "user", Content: "continue the work"})
	events := collectLoopWindow(t, client, "test-model", "build", history, exec, window)
	if errEv := findCompactionEvent(events, "error"); errEv != nil {
		t.Fatalf("events = %v, want no error, got %v", compactionEventKinds(events), errEv.err)
	}
	if findCompactionEvent(events, "compacted") == nil {
		t.Fatalf("events = %v, want a compacted event (auto-compaction before the first request)", compactionEventKinds(events))
	}
	done := findCompactionEvent(events, "done")
	if done == nil || done.text != "Done, working within the window." {
		t.Fatalf("events = %v, want a done with the reply", compactionEventKinds(events))
	}
}

func TestSummaryTranscriptClipsSingleGiantMessage(t *testing.T) {
	// A single history message can itself exceed the summary
	// threshold (a giant read, a long paste): dropping whole
	// messages cannot shrink it, so the transcript clips it
	// instead of sending a summary request the provider
	// rejects with an overflow.
	setCompactionConfig(t, 1000, 20)
	huge := strings.Repeat("y", 60000)
	srv := newScriptedChatServer(t, "Short summary.",
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{lines: sseText("Recovered.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	history := []openai.Message{
		{Role: "user", Content: "giant question " + huge},
		{Role: "assistant", Content: "giant answer " + huge},
		{Role: "user", Content: "hi"},
	}
	events := collectLoop(t, client, "test-model", "build", history, exec)
	if findCompactionEvent(events, "done") == nil {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	var summaryReq *openai.ChatRequest
	for _, req := range srv.requests() {
		if isSummaryRequest(req) {
			r := req
			summaryReq = &r
			break // the first summary carries the giant transcript; later ones re-summarize the checkpoint
		}
	}
	if summaryReq == nil {
		t.Fatal("server saw no summary request")
	}
	if len(summaryReq.Messages) < 3 {
		t.Fatalf("summary request = %d messages, want system + transcript + prompt", len(summaryReq.Messages))
	}
	transcript := summaryReq.Messages[1]
	if len(transcript.Content) > 4000 {
		t.Errorf("summary transcript = %d chars, want the giant message clipped to ~3600", len(transcript.Content))
	}
	if !strings.Contains(transcript.Content, "[clipped") {
		t.Error("summary transcript does not note the clip")
	}
}

func TestSummaryCapped(t *testing.T) {
	// A model that rambles out a 20,000-char summary must not
	// have its checkpoint eat the window it was compacted to
	// protect: the stored summary is capped at maxSummaryChars.
	setCompactionConfig(t, defaultCompactionThresholdTokens, 20)
	huge := strings.Repeat("s", 20000)
	srv := newScriptedChatServer(t, huge,
		scriptedTurn{status: http.StatusBadRequest, errBody: overflowErrBody},
		scriptedTurn{lines: sseText("Recovered.")})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoop(t, client, "test-model", "build", longHistory(), exec)
	if findCompactionEvent(events, "done") == nil {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	reqs := srv.turnRequests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d turn requests, want 2", len(reqs))
	}
	checkpoint := ""
	for _, m := range reqs[1].Messages {
		if isCheckpointMessage(m) {
			checkpoint = m.Content
		}
	}
	if checkpoint == "" {
		t.Fatal("retried request has no checkpoint message")
	}
	if !strings.Contains(checkpoint, "[summary clipped to fit the context window]") {
		t.Error("checkpoint does not note the clip")
	}
	if len(checkpoint) > maxSummaryChars+1000 {
		t.Errorf("checkpoint = %d chars, want it capped near %d", len(checkpoint), maxSummaryChars)
	}
}

func TestMaxTokensFittedToWindow(t *testing.T) {
	// With a known small window the turn's max_tokens fits the
	// room the prompt leaves in the window (opencode's
	// OutputLimit) instead of the hardcoded 32,000.
	srv := newFakeChatServer(t, []string{"ok"})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "unused"}
	events := collectLoopWindow(t, client, "test-model", "build",
		[]openai.Message{{Role: "user", Content: "hi"}}, exec, 8192)
	if findCompactionEvent(events, "done") == nil {
		t.Fatalf("events = %v, want a done event", compactionEventKinds(events))
	}
	reqs := srv.requests()
	if len(reqs) == 0 {
		t.Fatal("server saw no requests")
	}
	maxTokens := reqs[0].MaxTokens
	if maxTokens >= 32000 {
		t.Errorf("MaxTokens = %d, want it fitted below the 32k fallback", maxTokens)
	}
	if maxTokens < 1024 {
		t.Errorf("MaxTokens = %d, want at least the 1k floor", maxTokens)
	}
	// The request (prompt + max reply) fits the window.
	if maxTokens+estimateTokensForMessages(reqs[0].Messages) > 8192 {
		t.Errorf("MaxTokens %d + prompt %d exceeds the 8192 window",
			maxTokens, estimateTokensForMessages(reqs[0].Messages))
	}
}
