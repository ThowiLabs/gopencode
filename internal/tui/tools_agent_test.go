package tui

// Tests for the phase-B agent tools: task, question, todowrite,
// skill. Task runs a real subagent loop against a fake
// OpenAI-compatible server (httptest, no key, no network); question
// is tested at the gate level and through the TUI wiring in
// model.go; todowrite and skill are tested through the executor.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- registration ----------------------------------------------------------

func TestPhaseBToolsRegistered(t *testing.T) {
	// name -> available in plan mode. task is build-only (it
	// spawns a subagent that can change things); question,
	// todowrite and skill change nothing, so plan gets them.
	want := map[string]bool{
		"task":      false,
		"question":  true,
		"todowrite": true,
		"skill":     true,
	}
	for name, plan := range want {
		h, ok := lookupRegisteredTool(name)
		if !ok || h == nil {
			t.Errorf("tool %q is not registered", name)
			continue
		}
		decls := registeredToolsForMode("plan")
		found := false
		for _, d := range decls {
			if d.Function.Name == name {
				found = true
			}
		}
		if found != plan {
			t.Errorf("tool %q in plan mode = %v, want %v", name, found, plan)
		}
	}
	// The declarations carry the parameters the model needs.
	decls := registeredToolsForMode("build")
	byName := map[string]openai.Tool{}
	for _, d := range decls {
		byName[d.Function.Name] = d
	}
	checks := map[string]string{
		"task":      `"description"`,
		"question":  `"questions"`,
		"todowrite": `"todos"`,
		"skill":     `"id"`,
	}
	for name, param := range checks {
		d, ok := byName[name]
		if !ok {
			t.Errorf("tool %q missing from build declarations", name)
			continue
		}
		if d.Function.Strict == nil || *d.Function.Strict {
			t.Errorf("tool %q must declare strict:false", name)
		}
		params, _ := json.Marshal(d.Function.Parameters)
		if !strings.Contains(string(params), param) {
			t.Errorf("tool %q parameters = %s, want %s", name, params, param)
		}
	}
	// The prompt's # Tools section is generated from the same
	// schema (toolParametersText), so it must render each one.
	for name := range checks {
		if got := toolParametersText(byName[name]); got == "" {
			t.Errorf("tool %q renders no parameters text for the prompt", name)
		}
	}
}

// --- task ------------------------------------------------------------------

func TestTaskSubagentReadsAndAnswers(t *testing.T) {
	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, "note.txt"), []byte("the secret word is banana"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The subagent reads the note, then answers with its final text.
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":""}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"note.txt\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"The secret word is banana."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := newRealToolExecutor(workdir, nil)
	exec.setClient(client, "auto")
	exec.setSession("sess-task")
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{
			Name:      "task",
			Arguments: `{"description":"read the note","prompt":"Read note.txt and tell me the secret word."}`,
		},
	})
	if err != nil {
		t.Fatalf("task Execute = error: %v", err)
	}
	// The subagent's final answer comes back as opencode's
	// <background-result kind="subagent"> report, not raw text.
	if !strings.Contains(result.Text, `<background-result kind="subagent"`) ||
		!strings.Contains(result.Text, `state="completed"`) ||
		!strings.Contains(result.Text, "The secret word is banana.") ||
		!strings.HasSuffix(result.Text, "</background-result>") {
		t.Errorf("task result = %q, want a <background-result kind=\"subagent\" state=\"completed\"> report carrying the subagent's final answer", result.Text)
	}
	// The subagent's request declared read (and shell), asked for
	// the note, and got the file's contents back as a tool message.
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (subagent tool round + final)", len(reqs))
	}
	second := reqs[1].Messages
	if len(second) != 4 {
		t.Fatalf("second request messages = %+v, want system + user + assistant-with-call + tool result", second)
	}
	if toolMsg := second[3]; toolMsg.Role != "tool" || toolMsg.Content != "1: the secret word is banana" {
		t.Errorf("second request tool message = %+v, want the note's contents with its line number", toolMsg)
	}
}

func TestBackgroundResultFormat(t *testing.T) {
	// Opencode's BackgroundResult.render: the attributes on the
	// opening tag, the body between the tags.
	got := renderBackgroundResult("subagent", "subagent-abc123", "completed", `read the "note"`, "The secret word is banana.")
	want := "<background-result kind=\"subagent\" sessionID=\"subagent-abc123\" state=\"completed\" description=\"read the &quot;note&quot;\">\nThe secret word is banana.\n</background-result>"
	if got != want {
		t.Errorf("renderBackgroundResult =\n%s\nwant\n%s", got, want)
	}
	// The task report is a completed subagent report carrying the
	// description the parent gave the child.
	rep := subagentBackgroundResult("subagent-abc123", "read the note", "done.")
	if !strings.Contains(rep, `kind="subagent"`) || !strings.Contains(rep, `state="completed"`) ||
		!strings.Contains(rep, `sessionID="subagent-abc123"`) || !strings.Contains(rep, `description="read the note"`) ||
		!strings.Contains(rep, "\ndone.\n") {
		t.Errorf("subagentBackgroundResult = %q, want a completed report with the child id, description and body", rep)
	}
	// The async hook: the report as the user message the parent
	// loop will append to its history (opencode's synthetic
	// message), for the error and cancelled states too.
	msg := backgroundResultMessage("subagent-abc123", "read the note", "Subagent failed: boom", "error")
	if msg.Role != "user" || !strings.Contains(msg.Content, `state="error"`) || !strings.Contains(msg.Content, "Subagent failed: boom") {
		t.Errorf("backgroundResultMessage = %+v, want a user message with the error report", msg)
	}
	// Child session ids are unique per spawn.
	if a, b := newSubagentSessionID(), newSubagentSessionID(); a == b || !strings.HasPrefix(a, "subagent-") {
		t.Errorf("newSubagentSessionID = %q, %q, want distinct ids with the subagent- prefix", a, b)
	}
}

// TestTaskDepthLimit: a subagent that tries to spawn its own
// subagent is stopped at the depth limit (opencode's default
// subagent_depth = 1). The nested call fails with the depth
// error, the subagent sees it as a tool error and finishes, and
// the parent still gets its <background-result> report.
func TestTaskDepthLimit(t *testing.T) {
	workdir := t.TempDir()
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"task","arguments":""}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"description\":\"nested\",\"prompt\":\"Do it nested.\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"I could not spawn a nested subagent, so I stopped."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := newRealToolExecutor(workdir, nil)
	exec.setClient(client, "auto")
	exec.setSession("sess-task-depth")
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{
			Name:      "task",
			Arguments: `{"description":"outer task","prompt":"Spawn a subagent to do it nested."}`,
		},
	})
	if err != nil {
		t.Fatalf("task Execute = error: %v", err)
	}
	if !strings.Contains(result.Text, `state="completed"`) || !strings.Contains(result.Text, "I could not spawn a nested subagent") {
		t.Errorf("task result = %q, want the completed report with the subagent's final answer", result.Text)
	}
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (subagent nested-call round + final)", len(reqs))
	}
	// The nested task call came back to the subagent as a tool
	// error naming the depth limit — the subagent never spawned.
	second := reqs[1].Messages
	if len(second) != 4 {
		t.Fatalf("second request messages = %+v, want system + user + assistant-with-call + tool result", second)
	}
	toolMsg := second[3]
	if toolMsg.Role != "tool" || !strings.Contains(toolMsg.Content, "subagent depth limit reached (1)") {
		t.Errorf("second request tool message = %+v, want the depth-limit error", toolMsg)
	}
	// The depth registry is cleaned up when the task returns.
	if n := len(subagentDepthRegistry.depth); n != 0 {
		t.Errorf("subagent depth registry has %d entries after the task, want 0", n)
	}
}

func TestTaskNeedsClient(t *testing.T) {	exec := newRealToolExecutor(t.TempDir(), nil)
	_, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{
			Name:      "task",
			Arguments: `{"description":"do it","prompt":"Do it."}`,
		},
	})
	if err == nil || !strings.Contains(err.Error(), "no provider client") {
		t.Errorf("task without a client = %v, want a clear no-client error", err)
	}
}

func TestTaskUnknownAgentAndMissingArgs(t *testing.T) {
	exec := newRealToolExecutor(t.TempDir(), nil)
	for _, tc := range []struct {
		args string
		want string
	}{
		{`{"description":"do it","prompt":"Do it.","agent":"explore"}`, "unknown agent"},
		{`{"prompt":"Do it."}`, "missing \"description\""},
		{`{"description":"do it"}`, "missing \"prompt\""},
		{`not json`, "could not parse arguments"},
	} {
		_, err := exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{Name: "task", Arguments: tc.args},
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("task %s = %v, want an error containing %q", tc.args, err, tc.want)
		}
	}
}

// --- question --------------------------------------------------------------

func TestQuestionGateAnswer(t *testing.T) {
	exec := newRealToolExecutor(t.TempDir(), nil)
	exec.setSession("sess-q1")
	done := make(chan struct{})
	var result ToolResult
	var runErr error
	go func() {
		defer close(done)
		result, runErr = exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{
				Name:      "question",
				Arguments: `{"questions":[{"question":"Which approach?","header":"Pick one","options":[{"label":"Keep it"},{"label":"Rewrite"}]}]}`,
			},
		})
	}()
	// The handler asks through the session's gate: answer it the
	// way the TUI would (the wait command delivers the ask, the
	// user picks an option, the reply goes back).
	gate := questionGateFor("sess-q1")
	select {
	case ask := <-gate.askCh:
		if ask.question != "Which approach?" || len(ask.options) != 2 || ask.options[1].label != "Rewrite" {
			t.Errorf("ask = %+v, want the question with its two options", ask)
		}
		ask.reply <- questionAnswer{answer: "Rewrite"}
	case <-time.After(5 * time.Second):
		t.Fatal("question handler never asked through the gate")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("question handler did not return after the answer")
	}
	if runErr != nil {
		t.Fatalf("question Execute = error: %v", runErr)
	}
	if want := `User has answered your questions: "Which approach?"="Rewrite". You can now continue with the user's answers in mind.`; result.Text != want {
		t.Errorf("question result = %q, want %q", result.Text, want)
	}
}

func TestQuestionDismissedIsError(t *testing.T) {
	exec := newRealToolExecutor(t.TempDir(), nil)
	exec.setSession("sess-q2")
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		_, runErr = exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{
				Name:      "question",
				Arguments: `{"questions":[{"question":"Which?","options":[{"label":"A"}]}]}`,
			},
		})
	}()
	gate := questionGateFor("sess-q2")
	select {
	case ask := <-gate.askCh:
		ask.reply <- questionAnswer{dismissed: true}
	case <-time.After(5 * time.Second):
		t.Fatal("question handler never asked through the gate")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("question handler did not return after the dismissal")
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "dismissed") {
		t.Errorf("dismissed question = %v, want a dismissal error", runErr)
	}
}

func TestQuestionValidation(t *testing.T) {
	exec := newRealToolExecutor(t.TempDir(), nil)
	exec.setSession("sess-q3")
	for _, tc := range []struct {
		args string
		want string
	}{
		{`{"questions":[]}`, "missing \"questions\""},
		{`{"questions":[{"question":"Q?","options":[]}]}`, "no \"options\""},
		{`{"questions":[{"question":"Q?","options":[{"label":""}]}]}`, "missing its \"label\""},
	} {
		_, err := exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{Name: "question", Arguments: tc.args},
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("question %s = %v, want an error containing %q", tc.args, err, tc.want)
		}
	}
}

// TestQuestionHeadlessFailsFast: a headless executor (gopencode
// run) has no user to answer, so a question call fails at once
// with the proceed-without-asking feedback instead of blocking
// on the gate — and no gate is even created for the session.
func TestQuestionHeadlessFailsFast(t *testing.T) {
	exec := newRealToolExecutor(t.TempDir(), nil)
	exec.setSession("sess-q-headless")
	exec.headless = true
	done := make(chan error, 1)
	go func() {
		_, err := exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{
				Name:      "question",
				Arguments: `{"questions":[{"question":"Which?","options":[{"label":"A"},{"label":"B"}]}]}`,
			},
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != "question: no interactive user is available in headless mode; proceed without asking" {
			t.Errorf("headless question = %v, want the proceed-without-asking error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("headless question blocked instead of failing fast")
	}
	if gate := questionGateGet("sess-q-headless"); gate != nil {
		t.Errorf("headless question created a gate (%v), want none", gate)
	}
}

// TestTaskSubagentQuestionHeadlessFailsFast: a task subagent of
// a headless turn inherits the headless mark, so its question
// call gets the same immediate feedback (fed back as a tool
// error) and the subagent finishes instead of hanging the run.
func TestTaskSubagentQuestionHeadlessFailsFast(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_q","function":{"name":"question","arguments":"{\"questions\":[{\"question\":\"Which?\",\"options\":[{\"label\":\"A\"}]}]}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Proceeding without asking."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := newRealToolExecutor(t.TempDir(), nil)
	exec.setClient(client, "auto")
	exec.setSession("sess-task-headless")
	exec.headless = true
	type outcome struct {
		result ToolResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{
				Name:      "task",
				Arguments: `{"description":"ask then proceed","prompt":"Ask the user which option, then proceed."}`,
			},
		})
		done <- outcome{result, err}
	}()
	var out outcome
	select {
	case out = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("headless subagent question blocked instead of failing fast")
	}
	if out.err != nil {
		t.Fatalf("task Execute = error: %v", out.err)
	}
	if !strings.Contains(out.result.Text, `state="completed"`) ||
		!strings.Contains(out.result.Text, "Proceeding without asking.") {
		t.Errorf("task result = %q, want a completed report carrying the subagent's final answer", out.result.Text)
	}
	// The subagent saw the feedback as its question tool result.
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (subagent question round + final)", len(reqs))
	}
	var toolMsg string
	for _, msg := range reqs[1].Messages {
		if msg.Role == "tool" {
			toolMsg = msg.Content
		}
	}
	if want := "error: question: no interactive user is available in headless mode; proceed without asking"; toolMsg != want {
		t.Errorf("subagent question tool result = %q, want %q", toolMsg, want)
	}
}

// TestQuestionModelWiring drives the TUI side: Update opens the
// form for a questionAskMsg, the user picks option 2, and the
// answer comes back on the ask's reply channel (deliverQuestionOutcome).
func TestQuestionModelWiring(t *testing.T) {
	m := sessionModel(t)
	sessID := m.sessions[0].id
	ask := &questionAsk{
		header:   "Pick one",
		question: "Which approach?",
		options:  []questionOption{{label: "Keep it"}, {label: "Rewrite"}},
		reply:    make(chan questionAnswer, 1),
	}
	updated, _ := m.Update(questionAskMsg{ask: ask, sessionID: sessID})
	m = updated.(Model)
	if m.question == nil {
		t.Fatal("questionAskMsg did not open the question form")
	}
	if m.question.prompt != "Which approach?" || len(m.question.options) != 2 {
		t.Errorf("form = %+v, want the tool's question and options", m.question)
	}
	// In a real turn the session is running while the question is
	// pending (the strip then reads "Waiting for your answer…").
	m.sessions[0].running = true
	view := render120x32(t, m)
	viewHas(t, view, "Which approach?", "1. Keep it", "2. Rewrite", "Waiting for your answer…")
	// Pick option 2 with its digit key: the form closes and the
	// answer is delivered to the pending ask.
	m = typeText(t, m, "2")
	if m.question != nil {
		t.Fatal("choosing an option did not close the question form")
	}
	select {
	case ans := <-ask.reply:
		if ans.dismissed || ans.answer != "Rewrite" {
			t.Errorf("delivered answer = %+v, want \"Rewrite\"", ans)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no answer was delivered to the pending question ask")
	}
}

// TestQuestionModelWiringDismiss drives the esc path: dismissing
// the form delivers a dismissal to the pending ask.
func TestQuestionModelWiringDismiss(t *testing.T) {
	m := sessionModel(t)
	sessID := m.sessions[0].id
	ask := &questionAsk{
		question: "Which?",
		options:  []questionOption{{label: "A"}},
		reply:    make(chan questionAnswer, 1),
	}
	updated, _ := m.Update(questionAskMsg{ask: ask, sessionID: sessID})
	m = updated.(Model)
	if m.question == nil {
		t.Fatal("questionAskMsg did not open the question form")
	}
	m = press(t, m, tea.KeyEsc)
	if m.question != nil {
		t.Fatal("esc did not close the question form")
	}
	select {
	case ans := <-ask.reply:
		if !ans.dismissed {
			t.Errorf("delivered answer = %+v, want a dismissal", ans)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no dismissal was delivered to the pending question ask")
	}
}

// TestQuestionSecondAskWhileOpen: a question that arrives while
// the form is already open is dismissed at once (it must not hang
// the tool waiting for a form that will never show it).
func TestQuestionSecondAskWhileOpen(t *testing.T) {
	m := sessionModel(t)
	sessID := m.sessions[0].id
	first := &questionAsk{question: "First?", options: []questionOption{{label: "A"}}, reply: make(chan questionAnswer, 1)}
	updated, _ := m.Update(questionAskMsg{ask: first, sessionID: sessID})
	m = updated.(Model)
	second := &questionAsk{question: "Second?", options: []questionOption{{label: "B"}}, reply: make(chan questionAnswer, 1)}
	updated, _ = m.Update(questionAskMsg{ask: second, sessionID: sessID})
	m = updated.(Model)
	select {
	case ans := <-second.reply:
		if !ans.dismissed {
			t.Errorf("second ask answer = %+v, want a dismissal", ans)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second ask was not dismissed while the form was open")
	}
	if m.question == nil || m.question.prompt != "First?" {
		t.Error("the first question's form must stay open")
	}
}

// --- todowrite -------------------------------------------------------------

func TestTodoWritePerSession(t *testing.T) {
	exec := newRealToolExecutor(t.TempDir(), nil)
	exec.setSession("sess-todo-1")
	call := func(args string) (string, error) {
		res, err := exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{Name: "todowrite", Arguments: args},
		})
		return res.Text, err
	}
	result, err := call(`{"todos":[{"content":"Write the code","status":"in_progress"},{"content":"Run the tests","status":"pending"}]}`)
	if err != nil {
		t.Fatalf("todowrite Execute = error: %v", err)
	}
	if want := `Todos updated: 0/2 completed, 1 in progress, 1 pending. In progress: "Write the code"`; result != want {
		t.Errorf("todowrite result = %q, want %q", result, want)
	}
	stored := todosForSession("sess-todo-1")
	if len(stored) != 2 || stored[0].Status != "in_progress" {
		t.Errorf("stored todos = %+v, want the two sent", stored)
	}
	// The next call replaces the whole list (opencode's rule).
	result, err = call(`{"todos":[{"content":"Write the code","status":"completed"},{"content":"Run the tests","status":"completed"}]}`)
	if err != nil {
		t.Fatalf("todowrite replace = error: %v", err)
	}
	if result != "Todos updated: 2/2 completed" {
		t.Errorf("todowrite replace result = %q, want the 2/2 summary", result)
	}
	if got := todosForSession("sess-todo-1"); len(got) != 2 || got[0].Status != "completed" {
		t.Errorf("replaced todos = %+v, want both completed", got)
	}
	// An empty list clears it, and another session is unaffected.
	result, err = call(`{"todos":[]}`)
	if err != nil || result != "Todos cleared" {
		t.Errorf("todowrite clear = %q, %v, want \"Todos cleared\"", result, err)
	}
	if got := todosForSession("sess-todo-1"); len(got) != 0 {
		t.Errorf("cleared todos = %+v, want none", got)
	}
	exec.setSession("sess-todo-2")
	if _, err := call(`{"todos":[{"content":"Other session","status":"pending"}]}`); err != nil {
		t.Fatalf("todowrite second session = error: %v", err)
	}
	if got := todosForSession("sess-todo-2"); len(got) != 1 {
		t.Errorf("second session todos = %+v, want its own list", got)
	}
	if got := todosForSession("sess-todo-1"); len(got) != 0 {
		t.Errorf("first session todos after second session's call = %+v, want none (cleared)", got)
	}
}

func TestTodoWriteValidation(t *testing.T) {
	exec := newRealToolExecutor(t.TempDir(), nil)
	exec.setSession("sess-todo-3")
	for _, tc := range []struct {
		args string
		want string
	}{
		{`{}`, "missing \"todos\""},
		{`{"todos":[{"content":"x","status":"done"}]}`, "invalid status"},
		{`{"todos":[{"content":"","status":"pending"}]}`, "missing its \"content\""},
	} {
		_, err := exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{Name: "todowrite", Arguments: tc.args},
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("todowrite %s = %v, want an error containing %q", tc.args, err, tc.want)
		}
	}
}

func TestTodoWritePermissionRejected(t *testing.T) {
	reject := func(context.Context, string, string) (string, error) { return "reject", nil }
	exec := newRealToolExecutor(t.TempDir(), reject)
	exec.setSession("sess-todo-4")
	_, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "todowrite", Arguments: `{"todos":[{"content":"x","status":"pending"}]}`},
	})
	if err == nil || !strings.Contains(err.Error(), "permission rejected") {
		t.Errorf("rejected todowrite = %v, want a permission error", err)
	}
	if got := todosForSession("sess-todo-4"); len(got) != 0 {
		t.Errorf("rejected todowrite stored %+v, want nothing stored", got)
	}
}

// --- skill -----------------------------------------------------------------

func writeSkill(t *testing.T, dir, id, body string) {
	t.Helper()
	skillDir := filepath.Join(dir, id)
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSkillFound(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "review", "# Review\n\nCheck the diff carefully.\n")
	isolateConfigDir(t)
	exec := newRealToolExecutor(workdir, nil)
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"review"}`},
	})
	if err != nil {
		t.Fatalf("skill Execute = error: %v", err)
	}
	if !strings.Contains(result.Text, "Check the diff carefully.") {
		t.Errorf("skill result = %q, want the SKILL.md body", result.Text)
	}
	if !strings.Contains(result.Text, "review") {
		t.Errorf("skill result = %q, want the skill id in it", result.Text)
	}
}

func TestSkillGlobalDirectory(t *testing.T) {
	cfg := t.TempDir()
	writeSkill(t, filepath.Join(cfg, ".gopencode", "skills"), "deploy", "# Deploy\n\nShip it.\n")
	t.Setenv("HOME", cfg)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	exec := newRealToolExecutor(t.TempDir(), nil)
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"deploy"}`},
	})
	if err != nil {
		t.Fatalf("global skill Execute = error: %v", err)
	}
	if !strings.Contains(result.Text, "Ship it.") {
		t.Errorf("global skill result = %q, want the SKILL.md body", result.Text)
	}
}

func TestSkillNotFoundListsAvailable(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "review", "# Review\n")
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "deploy", "# Deploy\n")
	isolateConfigDir(t)
	exec := newRealToolExecutor(workdir, nil)
	_, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"missing"}`},
	})
	if err == nil || !strings.Contains(err.Error(), "no skill named \"missing\"") ||
		!strings.Contains(err.Error(), "deploy") || !strings.Contains(err.Error(), "review") {
		t.Errorf("missing skill = %v, want an error listing deploy and review", err)
	}
	// No skills installed at all: the error says so.
	exec2 := newRealToolExecutor(t.TempDir(), nil)
	_, err = exec2.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"missing"}`},
	})
	if err == nil || !strings.Contains(err.Error(), "no skills installed yet") {
		t.Errorf("missing skill with none installed = %v, want the no-skills error", err)
	}
	// A traversal id never escapes the skills directories.
	_, err = exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"../review"}`},
	})
	if err == nil || !strings.Contains(err.Error(), "no skill named") {
		t.Errorf("traversal skill id = %v, want a not-found error", err)
	}
}

// --- skill list ------------------------------------------------------------

// TestSkillListNoID: calling skill with no id (or an empty one)
// lists the installed skills — id, description and source —
// from every discovery directory, instead of erroring about a
// missing id. This is the list operation the model uses when
// asked what skills it has, instead of falling back to the
// shell.
func TestSkillListNoID(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "ponytail", testSkillFrontmatter)
	cfg := isolateConfigDir(t)
	writeSkill(t, filepath.Join(cfg, "skills"), "deploy", "---\nname: deploy\ndescription: Ship it to production.\n---\n\n# Deploy\n\nShip it.\n")
	writeSkill(t, filepath.Join(cfg, "skills"), "review", "---\nname: review\ndescription: Review the diff carefully.\n---\n\n# Review\n\nCheck the diff.\n")
	// The review skill lives in the global skills directory
	// (the isolated config home), alongside deploy.
	exec := newRealToolExecutor(workdir, nil)
	for _, args := range []string{`{}`, `{"id":""}`, `{"id":"  "}`} {
		result, err := exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{Name: "skill", Arguments: args},
		})
		if err != nil {
			t.Fatalf("skill list %s = error: %v", args, err)
		}
		for _, want := range []string{
			"ponytail", "desarrollador senior perezoso", "project",
			"deploy", "Ship it to production.", "global",
			"review", "Review the diff carefully.",
		} {
			if !strings.Contains(result.Text, want) {
				t.Errorf("skill list %s = %q, want it to contain %q", args, result.Text, want)
			}
		}
	}
	// Loading by id still works after the list change.
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"deploy"}`},
	})
	if err != nil {
		t.Fatalf("skill load after list = error: %v", err)
	}
	if !strings.Contains(result.Text, "Ship it.") {
		t.Errorf("skill load after list = %q, want the SKILL.md body", result.Text)
	}
}

// TestSkillListNoSkills: listing with nothing installed says so
// instead of erroring.
func TestSkillListNoSkills(t *testing.T) {
	isolateConfigDir(t)
	exec := newRealToolExecutor(t.TempDir(), nil)
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{}`},
	})
	if err != nil {
		t.Fatalf("skill list with none installed = error: %v", err)
	}
	if !strings.Contains(result.Text, "No skills installed yet") {
		t.Errorf("skill list with none installed = %q, want the no-skills message", result.Text)
	}
}

// TestSkillListPermissionDenied: the list goes through the same
// permission gate as a load — a denying ask function blocks
// both, and an allowing one lets both through.
func TestSkillListPermissionDenied(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "review", "# Review\n\nCheck the diff.\n")
	isolateConfigDir(t)
	deny := func(ctx context.Context, action, resource string) (string, error) {
		return "reject", nil
	}
	exec := newRealToolExecutor(workdir, deny)
	if _, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{}`},
	}); err == nil || !strings.Contains(err.Error(), "permission rejected") {
		t.Errorf("denied skill list = %v, want a permission-rejected error", err)
	}
	if _, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"review"}`},
	}); err == nil || !strings.Contains(err.Error(), "permission rejected") {
		t.Errorf("denied skill load = %v, want a permission-rejected error", err)
	}
	allow := func(ctx context.Context, action, resource string) (string, error) {
		return "once", nil
	}
	execAllow := newRealToolExecutor(workdir, allow)
	if _, err := execAllow.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{}`},
	}); err != nil {
		t.Errorf("allowed skill list = error: %v", err)
	}
	if _, err := execAllow.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"review"}`},
	}); err != nil {
		t.Errorf("allowed skill load = error: %v", err)
	}
}

// TestSkillToolDescriptionMentionsList: the declaration the model
// sees tells it to call skill with no id to list skills, and
// not to use the shell for that — and id is no longer required,
// so a no-id call is a valid call.
func TestSkillToolDescriptionMentionsList(t *testing.T) {
	decls := registeredToolsForMode("build")
	var skill openai.Tool
	for _, d := range decls {
		if d.Function.Name == "skill" {
			skill = d
		}
	}
	if skill.Function.Name == "" {
		t.Fatal("skill tool not declared in build mode")
	}
	for _, want := range []string{"no id", "shell"} {
		if !strings.Contains(skill.Function.Description, want) {
			t.Errorf("skill description = %q, want it to mention %q", skill.Function.Description, want)
		}
	}
	params, ok := skill.Function.Parameters.(map[string]any)
	if !ok {
		t.Fatalf("skill parameters = %#v, want a map", skill.Function.Parameters)
	}
	if req, _ := params["required"].([]string); len(req) != 0 {
		t.Errorf("skill required parameters = %v, want none (id is optional: no id lists)", req)
	}
}
