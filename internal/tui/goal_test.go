package tui

// Tests for mission mode (/goal, goal.go): the loop sends a
// plain answer back instead of ending, only goal_complete /
// goal_blocked end the mission, the anti-loop guards pause it,
// and the command/dialog/persistence wiring holds.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// goalTextScript is one plain-text reply.
func goalTextScript(text string) []string {
	return []string{
		`data: {"choices":[{"delta":{"content":` + jsonString(text) + `}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	}
}

// goalToolScript is one tool-call reply.
func goalToolScript(id, name, args string) []string {
	return []string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"` + id + `","function":{"name":"` + name + `","arguments":` + jsonString(args) + `}}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// collectGoalLoop runs one mission turn against the fake
// server and returns its events.
func collectGoalLoop(t *testing.T, srv *fakeChatServer, maxSteps int) []agentEvent {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	workdir := filepath.Join(home, "work")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	exec := &stubExecutor{result: "ok"}
	var mu sync.Mutex
	var events []agentEvent
	sysPrompts := agentSystemPromptParts("build", agentPromptInfo{
		ModelName: "test-model", ProviderID: "test", ModelID: "test-model", Workdir: workdir,
	})
	sysPrompts = append(sysPrompts, goalContract("adapt the template"))
	runAgentLoop(context.Background(), client, "test-model", 0, false, "build", sysPrompts, maxSteps,
		[]openai.Message{{Role: "user", Content: goalContract("adapt the template")}}, exec,
		func(ev agentEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}, withGoal("adapt the template"))
	mu.Lock()
	defer mu.Unlock()
	return events
}

func goalDoneEvent(t *testing.T, events []agentEvent) agentEvent {
	t.Helper()
	for _, ev := range events {
		if ev.kind == "done" {
			return ev
		}
	}
	t.Fatalf("no done event in %v", events)
	return agentEvent{}
}

func TestGoalPlainAnswerSentBackThenComplete(t *testing.T) {
	srv := newFakeChatServer(t,
		goalTextScript("All done! The template is adapted."),
		goalToolScript("call_1", "goal_complete", `{"summary":"Adapted and audited","evidence":["grep found 0 old classes","build passed"]}`),
	)
	events := collectGoalLoop(t, srv, goalRoundBudget)
	done := goalDoneEvent(t, events)
	if done.goalOutcome != "complete" {
		t.Fatalf("outcome = %q, want complete (events %v)", done.goalOutcome, events)
	}
	if done.goalSummary != "Adapted and audited" || len(done.goalEvidence) != 2 {
		t.Errorf("summary/evidence = %q %v", done.goalSummary, done.goalEvidence)
	}
	if done.goalContinuations != 1 {
		t.Errorf("continuations = %d, want 1 (the plain answer was sent back)", done.goalContinuations)
	}
	sawContinuation := false
	for _, ev := range events {
		if ev.kind == "goalContinuation" {
			sawContinuation = true
		}
	}
	if !sawContinuation {
		t.Error("no goalContinuation event: the send-back must be visible")
	}
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	last := reqs[1].Messages[len(reqs[1].Messages)-1]
	if last.Role != "user" || !strings.Contains(last.Content, "Mission not complete") {
		t.Errorf("second request ends with %+v, want the continuation prompt", last)
	}
	if !strings.Contains(reqs[0].Messages[0].Content, "adapt the template") {
		t.Error("system prompt does not pin the mission contract")
	}
}

func TestGoalBlockedEndsMission(t *testing.T) {
	srv := newFakeChatServer(t,
		goalToolScript("call_1", "goal_blocked", `{"reason":"the API key is missing"}`),
	)
	done := goalDoneEvent(t, collectGoalLoop(t, srv, goalRoundBudget))
	if done.goalOutcome != "blocked" || done.goalSummary != "the API key is missing" {
		t.Fatalf("done = %+v, want blocked with the reason", done)
	}
}

func TestGoalInvalidCompleteIsNotAnOutcome(t *testing.T) {
	srv := newFakeChatServer(t,
		goalToolScript("call_1", "goal_complete", `{"summary":"done","evidence":[]}`),
		goalTextScript("Really done."),
		goalToolScript("call_2", "goal_complete", `{"summary":"done","evidence":["checked"]}`),
	)
	done := goalDoneEvent(t, collectGoalLoop(t, srv, goalRoundBudget))
	if done.goalOutcome != "complete" {
		t.Fatalf("outcome = %q, want complete only after valid evidence", done.goalOutcome)
	}
	if done.goalContinuations != 1 {
		t.Errorf("continuations = %d, want 1", done.goalContinuations)
	}
}

func TestGoalPlainStreakPauses(t *testing.T) {
	srv := newFakeChatServer(t, goalTextScript("Done."))
	done := goalDoneEvent(t, collectGoalLoop(t, srv, goalRoundBudget))
	if done.goalOutcome != "paused" {
		t.Fatalf("outcome = %q, want paused after repeated plain answers", done.goalOutcome)
	}
	if got := len(srv.requests()); got != maxGoalPlainContinuations {
		t.Errorf("requests = %d, want %d", got, maxGoalPlainContinuations)
	}
}

func TestGoalRepeatedRoundsPause(t *testing.T) {
	srv := newFakeChatServer(t,
		goalToolScript("call_1", "shell", `{"command":"ls"}`),
	)
	done := goalDoneEvent(t, collectGoalLoop(t, srv, goalRoundBudget))
	if done.goalOutcome != "paused" || !strings.Contains(done.goalSummary, "no progress") {
		t.Fatalf("done = %+v, want paused for no progress", done)
	}
	if done.goalRounds != maxGoalRepeatedRounds {
		t.Errorf("rounds = %d, want %d", done.goalRounds, maxGoalRepeatedRounds)
	}
}

func TestGoalBudgetSpentPauses(t *testing.T) {
	srv := newFakeChatServer(t,
		goalToolScript("call_1", "shell", `{"command":"ls a"}`),
		goalToolScript("call_2", "shell", `{"command":"ls b"}`),
		goalTextScript("Summary of progress."),
	)
	done := goalDoneEvent(t, collectGoalLoop(t, srv, 2))
	if done.goalOutcome != "budget" {
		t.Fatalf("outcome = %q, want budget", done.goalOutcome)
	}
	if done.goalRounds != 2 {
		t.Errorf("rounds = %d, want 2", done.goalRounds)
	}
}

func TestGoalCapLiftedPastThirtyRounds(t *testing.T) {
	var scripts [][]string
	for i := 0; i < 35; i++ {
		scripts = append(scripts, goalToolScript(fmt.Sprintf("call_%d", i), "shell",
			fmt.Sprintf(`{"command":"step %d"}`, i)))
	}
	scripts = append(scripts, goalToolScript("call_done", "goal_complete",
		`{"summary":"all steps done","evidence":["35 steps ran"]}`))
	srv := newFakeChatServer(t, scripts...)
	done := goalDoneEvent(t, collectGoalLoop(t, srv, goalRoundBudget))
	if done.goalOutcome != "complete" {
		t.Fatalf("outcome = %q after 35 rounds, want complete (cap lifted past 30)", done.goalOutcome)
	}
	if done.goalRounds != 36 {
		t.Errorf("rounds = %d, want 36", done.goalRounds)
	}
}

func TestGoalToolsRefuseOutsideMission(t *testing.T) {
	exec := &realToolExecutor{}
	if _, err := handleGoalComplete(exec, context.Background(),
		json.RawMessage(`{"summary":"x","evidence":["y"]}`)); err == nil ||
		!strings.Contains(err.Error(), "no mission is active") {
		t.Errorf("goal_complete outside a mission = %v, want refusal", err)
	}
	exec.goalActive = true
	if _, err := handleGoalComplete(exec, context.Background(),
		json.RawMessage(`{"summary":"x","evidence":[]}`)); err == nil ||
		!strings.Contains(err.Error(), "evidence") {
		t.Errorf("goal_complete without evidence = %v, want refusal naming evidence", err)
	}
	if _, err := handleGoalBlocked(exec, context.Background(),
		json.RawMessage(`{"reason":""}`)); err == nil {
		t.Error("goal_blocked without a reason accepted, want refusal")
	}
	if out, err := handleGoalComplete(exec, context.Background(),
		json.RawMessage(`{"summary":"x","evidence":["y"]}`)); err != nil || !strings.Contains(out, "accepted") {
		t.Errorf("valid goal_complete = %q, %v", out, err)
	}
}

func TestGoalCommandAskModeConfirmsFirst(t *testing.T) {
	srv := newFakeChatServer(t, goalTextScript("working"))
	m := initTestModel(t, srv.URL, "build")
	m.permMode = permAsk
	ok, cmd := m.runSlashCommandArgs("goal", []string{"adapt", "the", "template"})
	if !ok || cmd != nil {
		t.Fatalf("goal in ask mode = (%v, %v), want the confirmation dialog, no turn yet", ok, cmd)
	}
	if m.dialog.kind != dialogGoalConfirm || m.pendingGoal != "adapt the template" {
		t.Fatalf("dialog = %v pending = %q, want goal confirm", m.dialog.kind, m.pendingGoal)
	}
	if m.cur().goal != nil {
		t.Fatal("mission pinned before approval")
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("Enter on the confirmation started no turn")
	}
	if !m.cur().goal.active() || m.cur().goal.Budget != goalRoundBudget {
		t.Fatalf("goal = %+v, want active with the mission budget", m.cur().goal)
	}
	if row := m.goalStripRow(); !strings.Contains(row, "adapt the template") || !strings.Contains(row, "rounds left") {
		t.Errorf("strip row = %q, want the pinned mission", row)
	}
	// A second mission never silently replaces the active one.
	m.cur().running = false
	if _, cmd := m.runSlashCommandArgs("goal", []string{"another"}); cmd != nil {
		t.Error("second /goal started a turn over the active mission")
	}
	if m.cur().goal.Text != "adapt the template" {
		t.Errorf("mission replaced: %+v", m.cur().goal)
	}
	// pause / show / clear.
	m.runSlashCommandArgs("goal", []string{"pause"})
	if m.cur().goal.Status != "paused" {
		t.Errorf("status = %q, want paused", m.cur().goal.Status)
	}
	if text := goalStatusText(m.cur().goal); !strings.Contains(text, "paused") {
		t.Errorf("status text = %q", text)
	}
	m.runSlashCommandArgs("goal", []string{"clear"})
	if m.cur().goal != nil {
		t.Error("clear left the mission behind")
	}
}

func TestGoalCommandFullAccessStartsDirectly(t *testing.T) {
	srv := newFakeChatServer(t, goalTextScript("working"))
	m := initTestModel(t, srv.URL, "plan")
	m.permMode = permFull
	ok, cmd := m.runSlashCommandArgs("goal", []string{"ship", "it"})
	if !ok || cmd == nil {
		t.Fatalf("goal in full access = (%v, %v), want a direct turn", ok, cmd)
	}
	if m.dialog.kind == dialogGoalConfirm {
		t.Error("full access still asked for confirmation")
	}
	if m.cur().mode != "build" {
		t.Errorf("mode = %q, want build for the mission", m.cur().mode)
	}
	if !m.cur().goal.active() {
		t.Fatalf("goal = %+v, want active", m.cur().goal)
	}
}

func TestGoalPersistenceRoundTrip(t *testing.T) {
	s := Session{
		id: "ses_test", title: "t", model: "fake/test-model", mode: "build",
		goal: &goalState{
			Text: "adapt the template", Status: "active", Budget: goalRoundBudget,
			RoundsUsed: 12, Continuations: 2,
		},
	}
	row, msgs := sessionToRows(s)
	if row.Goal == nil || row.Goal.Text != "adapt the template" || row.Goal.RoundsUsed != 12 {
		t.Fatalf("row goal = %+v", row.Goal)
	}
	back := rowsToSession(row, msgs)
	if back.goal == nil || back.goal.Text != "adapt the template" || back.goal.RoundsUsed != 12 {
		t.Fatalf("restored goal = %+v", back.goal)
	}
	// Active at save = interrupted by the restart: restores
	// paused, so resuming is explicit.
	if back.goal.Status != "paused" {
		t.Errorf("restored status = %q, want paused", back.goal.Status)
	}
}

// A task subagent must not run on the parent session's
// transport identity: per-session shaping (llama.cpp id_slot)
// would give it the parent's slot and evict the parent's KV
// cache. The executor's clientForSession hook builds the
// subagent's client under its own session id.
func TestSubagentGetsOwnSessionClient(t *testing.T) {
	parentSrv := newFakeChatServer(t, goalTextScript("parent"))
	subSrv := newFakeChatServer(t, goalTextScript("subagent done"))
	exec := newRealToolExecutor(t.TempDir(), func(context.Context, string, string) (string, error) {
		return "always", nil
	})
	exec.setClient(openai.NewClient(parentSrv.URL+"/v1", "k"), "test-model")
	exec.setSession("ses_parent")
	var hookID string
	exec.clientForSession = func(sessionID string) module.ChatTransport {
		hookID = sessionID
		return openai.NewClient(subSrv.URL+"/v1", "k")
	}
	out, err := handleTask(exec, context.Background(),
		json.RawMessage(`{"description":"check","prompt":"do the check"}`))
	if err != nil {
		t.Fatalf("handleTask: %v", err)
	}
	if !strings.Contains(out, "subagent done") {
		t.Errorf("result = %q, want the subagent's answer", out)
	}
	if hookID == "" || hookID == "ses_parent" || !strings.HasPrefix(hookID, "subagent-") {
		t.Errorf("clientForSession id = %q, want a distinct subagent id", hookID)
	}
	if len(parentSrv.requests()) != 0 {
		t.Error("subagent ran on the parent session's client (would evict its KV cache slot)")
	}
	if len(subSrv.requests()) != 1 {
		t.Errorf("subagent server requests = %d, want 1", len(subSrv.requests()))
	}
}
