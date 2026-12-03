package tui

// Tests for the permission wiring (Fase 2 parte 2, oleada 3):
// startAgentLoop builds the executor with makePolicyAsk, and a
// permission refusal stops the turn (STEP_INTERRUPTED) instead of
// being fed back as a tool error for the model to retry.
//
// The policy itself (defaults, deny lattice, subcommand patterns)
// is covered by permission_policy_test.go; these tests prove the
// hookup: the ask function the loop runs, and what the loop does
// with its typed errors. No real provider, no API key: the loop
// tests drive runAgentLoop against the fake chat server, and the
// executor tests run the real tools in a temp dir.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- the policy ask, through the real executor ----------------------------

// policyExec runs one tool call through the real executor with
// the policy ask function, failing the test when the call blocks
// on the permission gate (a prompt nobody answers) instead of
// settling. A gate ask is proof the policy asked when it should
// not have — or the test's way to catch it, for calls that must
// ask.
func policyExec(t *testing.T, exec *realToolExecutor, gate *permissionGate, call openai.ToolCall) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type outcome struct {
		result string
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := exec.Execute(ctx, call)
		done <- outcome{result.Text, err}
	}()
	select {
	case out := <-done:
		// A context error here means the call blocked on the
		// gate until the timeout: the policy asked when it
		// should not have.
		if out.err != nil && (errors.Is(out.err, context.DeadlineExceeded) || errors.Is(out.err, context.Canceled)) {
			t.Fatalf("tool call %s did not settle in 5s (blocked on a permission prompt?)", call.Function.Name)
		}
		return out.result, out.err
	case <-ctx.Done():
		t.Fatalf("tool call %s did not settle in 5s (blocked on a permission prompt?)", call.Function.Name)
		return "", nil
	}
}

// noGateAsk fails the test when a permission ask reached the gate:
// the call must have been auto-allowed or denied outright, never
// prompted.
func noGateAsk(t *testing.T, gate *permissionGate) {
	t.Helper()
	select {
	case ask := <-gate.askCh:
		t.Errorf("permission ask reached the gate: %s %s (want none)", ask.action, ask.resource)
	default:
	}
}

func TestPolicyAskReadOnlyToolsDoNotPrompt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello world\nsecond line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gate := newPermissionGate()
	defer gate.close()
	exec := newRealToolExecutor(dir, makePolicyAsk(permAsk, dir, gate, "s1", permissionRuleset{}))
	calls := []struct {
		name string
		args string
		want string
	}{
		{"read", `{"path":"a.txt"}`, "hello world"},
		{"grep", `{"pattern":"hello","path":"."}`, "hello world"},
		{"glob", `{"pattern":"*.txt","path":"."}`, "a.txt"},
		{"list", `{"path":"."}`, "a.txt"},
	}
	for _, c := range calls {
		result, err := policyExec(t, exec, gate, openai.ToolCall{Function: openai.FunctionCall{Name: c.name, Arguments: c.args}})
		if err != nil {
			t.Errorf("%s: error = %v, want the tool to run without asking", c.name, err)
			continue
		}
		if !strings.Contains(result, c.want) {
			t.Errorf("%s: result = %q, want it to contain %q", c.name, result, c.want)
		}
		noGateAsk(t, gate)
	}
}

func TestPolicyAskSensitiveReadDeniedInAskAndFullAccess(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=topsecret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{permAsk, permFull} {
		gate := newPermissionGate()
		exec := newRealToolExecutor(dir, makePolicyAsk(mode, dir, gate, "s1", permissionRuleset{}))
		_, err := policyExec(t, exec, gate, openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":".env"}`}})
		gate.close()
		if err == nil {
			t.Errorf("mode %s: read .env succeeded, want a denial", mode)
			continue
		}
		if !IsPermissionDenied(err) {
			t.Errorf("mode %s: read .env error = %v, want a typed PermissionDeniedError", mode, err)
			continue
		}
		var denied *PermissionDeniedError
		if !errors.As(err, &denied) || denied.Rule != "default:read:*.env" {
			t.Errorf("mode %s: denial = %+v, want rule default:read:*.env", mode, denied)
		}
		noGateAsk(t, gate)
	}
}

func TestPolicyAskDenyBeatsFullAccess(t *testing.T) {
	dir := t.TempDir()
	// A built-in destructive shell deny, and a user deny rule:
	// neither may run even in full-access mode.
	rules := permissionRuleset{
		Deny: []permissionRule{{Action: "shell", Resource: "echo secret *"}},
	}
	gate := newPermissionGate()
	defer gate.close()
	exec := newRealToolExecutor(dir, makePolicyAsk(permFull, dir, gate, "s1", rules))
	for _, cmd := range []string{"rm -rf /", "echo secret password"} {
		_, err := policyExec(t, exec, gate, openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"` + cmd + `"}`}})
		if err == nil {
			t.Errorf("full access: shell %q ran, want a denial", cmd)
			continue
		}
		if !IsPermissionDenied(err) {
			t.Errorf("full access: shell %q error = %v, want a typed PermissionDeniedError", cmd, err)
		}
		noGateAsk(t, gate)
	}
	// Full access still runs everything else without asking.
	if _, err := policyExec(t, exec, gate, openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"echo hi"}`}}); err != nil {
		t.Errorf("full access: shell \"echo hi\" error = %v, want it to run", err)
	}
	noGateAsk(t, gate)
}

func TestPolicyAskMutationsPromptInAskMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gate := newPermissionGate()
	defer gate.close()
	exec := newRealToolExecutor(dir, makePolicyAsk(permAsk, dir, gate, "s1", permissionRuleset{}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A mutation with no rule must reach the gate (the permission
	// panel), not run silently. The call blocks until the user
	// answers; the test answers "once" on the gate's reply
	// channel, like the panel does.
	for _, call := range []openai.ToolCall{
		{Function: openai.FunctionCall{Name: "write", Arguments: `{"path":"out.txt","content":"made by the model\n"}`}},
		{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"echo hi"}`}},
	} {
		done := make(chan error, 1)
		go func(call openai.ToolCall) {
			_, err := exec.Execute(ctx, call)
			done <- err
		}(call)
		var ask *permissionAsk
		select {
		case ask = <-gate.askCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("tool %s never asked the gate (want a prompt in ask mode)", call.Function.Name)
		}
		if ask.action != call.Function.Name {
			t.Errorf("ask action = %q, want %q", ask.action, call.Function.Name)
		}
		ask.reply <- "once"
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("tool %s after \"once\": error = %v, want it to run", call.Function.Name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("tool %s did not finish after \"once\"", call.Function.Name)
		}
	}
	// …but a saved allow rule settles the same shell call without
	// a prompt (one "<prefix> *" pattern per subcommand).
	allowed := newRealToolExecutor(dir, makePolicyAsk(permAsk, dir, gate, "s1", permissionRuleset{
		Allow: []permissionRule{{Action: "shell", Resource: "echo *"}},
	}))
	if _, err := policyExec(t, allowed, gate, openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"echo hi"}`}}); err != nil {
		t.Errorf("shell with an allow rule: error = %v, want it to run without asking", err)
	}
	noGateAsk(t, gate)
}

// TestPolicyAskAlwaysAllowPersists: the panel's "Always allow"
// saves the pattern to settings.json, and the next turn's
// policy (built from loadPermissionRuleset) honours it without
// a prompt — the save/load round-trip, not just the matcher.
func TestPolicyAskAlwaysAllowPersists(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	saveAllowedPermission("echo *")
	saveAllowedPermission("out.txt")
	rules := loadPermissionRuleset()
	gate := newPermissionGate()
	defer gate.close()
	exec := newRealToolExecutor(dir, makePolicyAsk(permAsk, dir, gate, "s1", rules))
	if _, err := policyExec(t, exec, gate, openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"echo hi"}`}}); err != nil {
		t.Errorf("shell with a saved allow pattern: error = %v, want it to run without asking", err)
	}
	if _, err := policyExec(t, exec, gate, openai.ToolCall{Function: openai.FunctionCall{Name: "write", Arguments: `{"path":"out.txt","content":"x\n"}`}}); err != nil {
		t.Errorf("write with a saved allow pattern: error = %v, want it to run without asking", err)
	}
	noGateAsk(t, gate)
	// …while a mutation with no saved pattern still prompts: the
	// call blocks on the gate until the context times out instead
	// of running.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := exec.Execute(ctx, openai.ToolCall{Function: openai.FunctionCall{Name: "write", Arguments: `{"path":"other.txt","content":"x\n"}`}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("write with no saved pattern: error = %v, want it to block on the gate (context deadline)", err)
	}
}

// --- the loop on a denial --------------------------------------------------

// denyExecutor answers every tool call with the same typed error.
type denyExecutor struct {
	err error
}

func (d *denyExecutor) Execute(_ context.Context, _ openai.ToolCall) (ToolResult, error) {
	return ToolResult{}, d.err
}

// toolCallChunk builds one fake-server SSE chunk carrying a single
// tool call.
func toolCallChunk(t *testing.T, id, name, args string) string {
	t.Helper()
	chunk, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
		map[string]any{"index": 0, "id": id, "function": map[string]any{"name": name, "arguments": args}},
	}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return "data: " + string(chunk)
}

func TestLoopDenialInterruptsTurn(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			toolCallChunk(t, "call_1", "shell", `{"command":"echo hi"}`),
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		// A second script the model must NEVER reach: if the
		// loop fed the refusal back, it would ask for it.
		[]string{
			`data: {"choices":[{"delta":{"content":"I retried after the refusal."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &denyExecutor{err: &PermissionDeniedError{Action: "shell", Resource: "echo hi", Reason: "rejected by user"}}
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Run echo hi"}}, exec)
	var interrupted, done, errEv *agentEvent
	var toolResult *agentEvent
	for i := range events {
		switch events[i].kind {
		case "interrupted":
			interrupted = &events[i]
		case "done":
			done = &events[i]
		case "error":
			errEv = &events[i]
		case "toolResult":
			toolResult = &events[i]
		}
	}
	if interrupted == nil {
		t.Fatalf("no interrupted event (kinds: %v), want the turn to stop on the refusal", eventKinds(events))
	}
	if !IsPermissionDenied(interrupted.err) {
		t.Errorf("interrupted err = %v, want the typed PermissionDeniedError", interrupted.err)
	}
	if done != nil {
		t.Errorf("turn ended with done %q, want it interrupted, not answered", done.text)
	}
	if errEv != nil {
		t.Errorf("turn errored: %v, want an interruption, not an error", errEv.err)
	}
	if toolResult == nil || toolResult.result != "The user declined this tool call" {
		t.Errorf("toolResult = %+v, want the declined call shown as declined", toolResult)
	}
	// The refusal was never fed back: the server saw exactly one
	// request, so the model had no chance to retry the call.
	if reqs := srv.requests(); len(reqs) != 1 {
		t.Errorf("server saw %d requests, want 1 (no second round after the refusal)", len(reqs))
	}
}

// TestLoopRuleDenialInterruptsTurn: a deny-rule refusal (read
// .env) also stops the turn — the rule's message is the tool
// row's result, so the transcript says why it stopped.
func TestLoopRuleDenialInterruptsTurn(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		toolCallChunk(t, "call_1", "read", `{"path":".env"}`),
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &denyExecutor{err: &PermissionDeniedError{Action: "read", Resource: ".env", Reason: "sensitive file (.env / private key)", Rule: "default:read:*.env"}}
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Read .env"}}, exec)
	var interrupted, toolResult *agentEvent
	for i := range events {
		switch events[i].kind {
		case "interrupted":
			interrupted = &events[i]
		case "toolResult":
			toolResult = &events[i]
		}
	}
	if interrupted == nil {
		t.Fatalf("no interrupted event (kinds: %v), want the turn to stop on the rule denial", eventKinds(events))
	}
	if toolResult == nil || !strings.Contains(toolResult.result, "default:read:*.env") {
		t.Errorf("toolResult = %+v, want the rule denial as the row's result", toolResult)
	}
	if reqs := srv.requests(); len(reqs) != 1 {
		t.Errorf("server saw %d requests, want 1", len(reqs))
	}
}

func TestLoopCorrectedDenialContinuesTurn(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			toolCallChunk(t, "call_1", "shell", `{"command":"echo hi"}`),
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Understood — I will use the write tool instead."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &denyExecutor{err: &PermissionCorrectedError{Action: "shell", Resource: "echo hi", Feedback: "do not use the shell, use the write tool instead"}}
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Run echo hi"}}, exec)
	var done, interrupted *agentEvent
	var toolResult *agentEvent
	for i := range events {
		switch events[i].kind {
		case "done":
			done = &events[i]
		case "interrupted":
			interrupted = &events[i]
		case "toolResult":
			toolResult = &events[i]
		}
	}
	if interrupted != nil {
		t.Errorf("turn was interrupted (%v): a rejection WITH feedback must not stop it", interrupted.err)
	}
	if toolResult == nil || toolResult.result != "error: do not use the shell, use the write tool instead" {
		t.Errorf("toolResult = %+v, want the feedback fed back as a tool error", toolResult)
	}
	if done == nil || done.text != "Understood — I will use the write tool instead." {
		t.Fatalf("done = %+v, want the model to continue with the correction", done)
	}
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (the feedback round and the answer)", len(reqs))
	}
	toolMsg := reqs[1].Messages[len(reqs[1].Messages)-1]
	if toolMsg.Role != "tool" || toolMsg.Content != "error: do not use the shell, use the write tool instead" {
		t.Errorf("second request last message = %+v, want the feedback as a tool message", toolMsg)
	}
}

// parallelDenyExecutor denies one call at once and blocks the
// other on its context: the pending call must be cancelled by the
// denial, not left running (or waited on) by the loop.
type parallelDenyExecutor struct {
	mu     sync.Mutex
	calls  []openai.ToolCall
	denied string // the call id that is denied
}

func (p *parallelDenyExecutor) Execute(ctx context.Context, call openai.ToolCall) (ToolResult, error) {
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
	if call.ID == p.denied {
		time.Sleep(50 * time.Millisecond)
		return ToolResult{}, &PermissionDeniedError{Action: "shell", Resource: "echo hi", Reason: "rejected by user"}
	}
	<-ctx.Done()
	return ToolResult{}, ctx.Err()
}

func TestLoopParallelDenialCancelsPending(t *testing.T) {
	chunk, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
		map[string]any{"index": 0, "id": "call_1", "function": map[string]any{"name": "shell", "arguments": `{"command":"echo hi"}`}},
		map[string]any{"index": 1, "id": "call_2", "function": map[string]any{"name": "read", "arguments": `{"path":"a.txt"}`}},
	}}}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := newFakeChatServer(t, []string{
		"data: " + string(chunk),
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &parallelDenyExecutor{denied: "call_1"}
	start := time.Now()
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Run echo hi and read a.txt"}}, exec)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("loop took %v, want it to settle promptly once the denial cancels the pending call", took)
	}
	var interrupted *agentEvent
	results := map[string]string{}
	for i := range events {
		if events[i].kind == "interrupted" {
			interrupted = &events[i]
		}
		if events[i].kind == "toolResult" {
			results[events[i].toolCall.ID] = events[i].result
		}
		if events[i].kind == "done" {
			t.Errorf("turn ended with done %q, want it interrupted", events[i].text)
		}
	}
	if interrupted == nil {
		t.Fatalf("no interrupted event (kinds: %v)", eventKinds(events))
	}
	// The denied call shows as declined; the pending one was
	// cancelled and keeps its interrupted result — not a retry,
	// not a hang, and no second round.
	if results["call_1"] != "The user declined this tool call" {
		t.Errorf("call_1 result = %q, want the declined text", results["call_1"])
	}
	if results["call_2"] != "Tool execution interrupted" {
		t.Errorf("call_2 result = %q, want the pending call cancelled, not run or retried", results["call_2"])
	}
	if reqs := srv.requests(); len(reqs) != 1 {
		t.Errorf("server saw %d requests, want 1", len(reqs))
	}
}

// TestLoopInterruptedEventRendersInTranscript: the TUI turns the
// "interrupted" event into a clear system line and stops the
// turn, ready for the next user message (no footer, no running
// flag left on).
func TestLoopInterruptedEventRendersInTranscript(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Run echo hi"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	// handleAgentEvent mutates the model in place (pointer
	// receiver) and returns the next command; the turn ends, so
	// it returns nil.
	if cmd := m.handleAgentEvent(agentEvent{
		gen:       m.agentGen[s.id],
		sessionID: s.id,
		kind:      "interrupted",
		err:       &PermissionDeniedError{Action: "shell", Resource: "echo hi", Reason: "rejected by user"},
	}); cmd != nil {
		t.Errorf("handleAgentEvent returned a command, want nil (the turn is over)")
	}
	s = m.cur()
	if s.running {
		t.Error("session still running after the interrupted event")
	}
	var system *Message
	for i := range s.messages {
		if s.messages[i].Role == "system" {
			system = &s.messages[i]
		}
	}
	if system == nil {
		t.Fatalf("messages = %+v, want a system line saying the turn was interrupted", s.messages)
	}
	if !strings.Contains(system.Body, "Step interrupted") || !strings.Contains(system.Body, "rejected by user") {
		t.Errorf("system line = %q, want it to say the turn was interrupted by the rejection", system.Body)
	}
	for _, msg := range s.messages {
		if msg.Role == "footer" {
			t.Errorf("messages = %+v, want no footer: an interrupted turn is not a completed one", s.messages)
		}
	}
}

func eventKinds(events []agentEvent) []string {
	var kinds []string
	for _, ev := range events {
		kinds = append(kinds, ev.kind)
	}
	return kinds
}

// --- startAgentLoop builds the executor with the policy -----------

// TestStartAgentLoopUsesPolicyAsk: the real turn (through submit,
// like the user drives it) asks the gate only for the mutations —
// read runs without a prompt, shell and write open the panel —
// and answering "once" lets the turn finish.
func TestStartAgentLoopUsesPolicyAsk(t *testing.T) {
	m := tempConfigModel(t)
	if err := os.WriteFile(filepath.Join(m.cwd, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := newFakeChatServer(t, turnScript(t)...)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	if m.permMode != permAsk {
		t.Fatalf("permMode = %q, want ask (the default)", m.permMode)
	}
	m = typeText(t, m, "Read a.txt, run echo hi, write out.txt")
	updated, cmd := m.submit()
	mm, ok := updated.(Model)
	if !ok {
		t.Fatal("submit did not return a Model")
	}
	if cmd == nil {
		t.Fatal("submit returned no command: the loop did not start")
	}
	gate := mm.agentPermGate["s1"]
	if gate == nil {
		t.Fatal("no permission gate for the turn")
	}
	ch := mm.agentChans["s1"]
	if ch == nil {
		t.Fatal("no agent event channel for the session")
	}
	// Answer every panel ask with "once", like the user picking
	// "Allow once", while draining the loop's events.
	deadline := time.After(15 * time.Second)
	var done, interrupted *agentEvent
	asked := map[string]bool{}
	for done == nil && interrupted == nil {
		select {
		case ask := <-gate.askCh:
			asked[ask.action] = true
			ask.reply <- "once"
		case ev := <-ch:
			updated, _ := mm.Update(agentEventMsg{ev: ev})
			mm = updated.(Model)
			switch ev.kind {
			case "done":
				done = &ev
			case "interrupted":
				interrupted = &ev
			case "error":
				t.Fatalf("turn errored: %v", ev.err)
			case "cancelled":
				t.Fatalf("turn was cancelled")
			}
		case <-deadline:
			t.Fatal("turn did not finish within 15s")
		}
	}
	if interrupted != nil {
		t.Fatalf("turn was interrupted: %v (all asks were answered \"once\")", interrupted.err)
	}
	if done == nil || done.text != "Done — all three tools ran." {
		t.Fatalf("done = %+v, want the final text", done)
	}
	// Read never asked; shell and write did.
	if asked["read"] {
		t.Error("read reached the gate: the policy must let read-only tools through without a prompt")
	}
	if !asked["shell"] || !asked["write"] {
		t.Errorf("asked = %v, want asks for shell and write", asked)
	}
	if data, err := os.ReadFile(filepath.Join(m.cwd, "out.txt")); err != nil || string(data) != "made by the model\n" {
		t.Errorf("out.txt = %q (err %v), want the model's content", data, err)
	}
}
