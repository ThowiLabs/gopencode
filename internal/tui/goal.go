package tui

// Mission mode (/goal): the user gives the session a mission and
// the agent does not stop until it has really finished it. The
// failure this exists for: a model declaring a big adaptation
// task done on belief, without auditing what is still missing.
//
// Shape:
//   - /goal <mission> pins the mission on the session (visible
//     in the status strip, persisted with the human session) and
//     starts a turn under a mission contract: work until every
//     part is done AND verified with evidence, audit the result
//     against the mission before finishing, report what was
//     verified and what could not be.
//   - Completion is explicit, never implied: the model ends the
//     mission only by calling goal_complete (summary + evidence
//     per criterion) or goal_blocked (the reason). A plain final
//     answer without either call does not end the turn: the loop
//     sends it back with a continuation prompt and keeps going
//     (runAgentLoop, agent.go).
//   - The tool-round cap is lifted while a mission is active:
//     a bounded budget of goalRoundBudget rounds for the whole
//     mission (not per turn), renewable by the user with
//     /goal resume. Activation is a permission: in ask mode a
//     confirmation dialog approves the mission first; in full
//     access it starts directly. Esc interrupts the turn and
//     pauses the mission instead of deleting it.
//   - Anti-loop guards: repeated identical tool rounds, or
//     repeated plain answers without acting or completing,
//     pause the mission and ask the user instead of burning
//     the budget. Every continuation is a visible transcript
//     row. Compaction keeps the mission: it rides in the system
//     prompt of every mission turn, above the history the
//     summary swaps.
//   - The mission is session state, so local turns and MCP
//     start_task turns in that session run under the same
//     contract. Headless `gopencode run "/goal <mission>"` runs
//     the same loop with no new flags (headless.go): exit 0
//     only on goal_complete.
//   - Cache: the audit is the SAME agent in the SAME session.
//     There is no separate verifier agent: the contract rides
//     in the system prompt from the mission's first turn and
//     continuations append as new messages, so the cached
//     prefix (system + tools + history) stays byte-stable and
//     the session keeps its llama.cpp KV cache and id_slot.
//     goal_complete/goal_blocked are declared in every build
//     turn, mission or not, so starting a mission never
//     changes the tool list mid-session. A task subagent runs
//     under its own session id, so the llamacpp module derives
//     a distinct id_slot for it and it does not evict the
//     parent's slot on a multi-slot server; on a single-slot
//     server any subagent can still evict the parent's cache,
//     which is why the mission audit itself stays in-session.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// goalRoundBudget is the mission's tool-round budget: the
// bounded higher cap that replaces the per-turn maxSteps while
// a mission is active. It is spent across every turn of the
// mission and renewed (+goalRoundBudget) by /goal resume.
const goalRoundBudget = 200

// Anti-loop bounds. A plain answer that neither acts nor calls
// goal_complete/goal_blocked is sent back; after
// maxGoalPlainContinuations in a row the mission pauses and
// asks instead of looping. The same bound applies to identical
// tool rounds (same calls, same results) and to the total
// continuations of one turn.
const (
	maxGoalPlainContinuations = 3
	maxGoalRepeatedRounds     = 3
	maxGoalContinuations      = 50
)

// goalState is a session's mission. Status is "active",
// "paused", "blocked" or "done". Only an active mission gates
// a turn: a paused/blocked/done mission is shown in /goal
// status but normal chat runs normally.
type goalState struct {
	Text          string
	Status        string
	Budget        int // total tool rounds granted
	RoundsUsed    int
	Continuations int
	Summary       string
	Evidence      []string
	BlockReason   string
}

// roundsLeft is the mission's remaining tool-round budget.
func (g *goalState) roundsLeft() int {
	if g == nil {
		return 0
	}
	if left := g.Budget - g.RoundsUsed; left > 0 {
		return left
	}
	return 0
}

// active reports whether the mission gates turns right now.
func (g *goalState) active() bool { return g != nil && g.Status == "active" }

// goalContract is the mission contract: the system-prompt part
// pinned on every mission turn and the body of the user message
// that starts the mission. One text, so the model hears the
// same rules at the start and after every compaction.
func goalContract(mission string) string {
	return "# Mission\n\n" +
		"You are working under a mission. The mission is:\n\n" +
		mission + "\n\n" +
		"Mission rules:\n" +
		"- Work until every part of the mission is done AND verified with evidence. Believing it is done is not done.\n" +
		"- Before finishing, audit your own result against the mission, criterion by criterion: re-read, re-run, re-check whatever the mission touches, and fix what the audit finds. Repeat the audit until it finds nothing left.\n" +
		"- Do not declare completion in plain text. The mission ends only when you call the goal_complete tool with a summary and the evidence for each criterion (commands run and their results, files checked, counts), or the goal_blocked tool with the exact reason you cannot proceed.\n" +
		"- A final answer without goal_complete or goal_blocked does not end the mission: it will be sent back and you will keep working.\n" +
		"- If part of the mission cannot be verified, say so in the evidence instead of claiming it. Never invent verification you did not run.\n" +
		"- Keep a todo list (todowrite) of the mission's criteria and mark items completed only when verified."
}

// goalContinuationPrompt is sent back when the model answers in
// plain text without completing or blocking: the mission is
// not over and the answer was not a completion.
const goalContinuationPrompt = "Mission not complete: a plain answer does not end the mission. " +
	"Audit your result against the mission criterion by criterion, verify each one with evidence " +
	"(re-read, re-run, re-check), and fix what the audit finds. " +
	"When every criterion is verified, call goal_complete with the summary and the evidence per criterion. " +
	"If you truly cannot proceed, call goal_blocked with the exact reason. Do not just repeat the summary."

// goalResumePrompt restarts a paused or budget-exhausted
// mission (/goal resume, or a later turn the user steers).
const goalResumePrompt = "Continue the mission. Audit what is already done against the mission, " +
	"verify it with evidence, fix what is missing or wrong, and finish only through goal_complete " +
	"(summary + evidence per criterion) or goal_blocked (exact reason)."

// --- goal_complete / goal_blocked tools ------------------------------------

// goalCompleteArgs is the goal_complete tool's argument shape.
type goalCompleteArgs struct {
	Summary  string   `json:"summary"`
	Evidence []string `json:"evidence"`
}

// goalBlockedArgs is the goal_blocked tool's argument shape.
type goalBlockedArgs struct {
	Reason string `json:"reason"`
}

// parseGoalComplete validates a goal_complete call's arguments:
// a summary and at least one non-empty evidence entry. The
// loop and the handler share it, so what the handler accepts
// is exactly what ends the mission.
func parseGoalComplete(raw string) (goalCompleteArgs, error) {
	var args goalCompleteArgs
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return args, fmt.Errorf("goal_complete: could not parse arguments: %w", err)
	}
	args.Summary = strings.TrimSpace(args.Summary)
	var evidence []string
	for _, e := range args.Evidence {
		if e = strings.TrimSpace(e); e != "" {
			evidence = append(evidence, e)
		}
	}
	args.Evidence = evidence
	if args.Summary == "" {
		return args, fmt.Errorf("goal_complete: \"summary\" is required — what was done, in your own words")
	}
	if len(args.Evidence) == 0 {
		return args, fmt.Errorf("goal_complete: \"evidence\" is required — at least one entry per mission criterion, naming what you ran or checked and what it showed. Believing it is done is not evidence")
	}
	return args, nil
}

// parseGoalBlocked validates a goal_blocked call's arguments.
func parseGoalBlocked(raw string) (goalBlockedArgs, error) {
	var args goalBlockedArgs
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return args, fmt.Errorf("goal_blocked: could not parse arguments: %w", err)
	}
	args.Reason = strings.TrimSpace(args.Reason)
	if args.Reason == "" {
		return args, fmt.Errorf("goal_blocked: \"reason\" is required — the exact blocker, what you tried, and what the user would need to change")
	}
	return args, nil
}

func init() {
	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "goal_complete",
			Description: "End the session's /goal mission as complete. Only call this during a mission, after auditing the result against the mission criterion by criterion and verifying each one with evidence. " +
				"A plain-text claim that the work is done does not end the mission; this call does. " +
				"Pass a summary of what was done and evidence: one entry per criterion naming what you ran or checked and what it showed. " +
				"If part of the mission could not be verified, say so in the evidence instead of claiming it.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"summary": map[string]any{
						"type":        "string",
						"description": "What was done to complete the mission.",
					},
					"evidence": map[string]any{
						"type":        "array",
						"description": "Verification evidence, one entry per mission criterion: the command, check or file you verified and what it showed.",
						"items":       map[string]any{"type": "string"},
					},
				},
				"required": []string{"summary", "evidence"},
			},
			Strict: boolPtr(false),
		},
	}, false, textHandler(handleGoalComplete))

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "goal_blocked",
			Description: "End the session's /goal mission as blocked. Only call this during a mission, when you truly cannot proceed: a missing credential, a decision only the user can make, an external failure you cannot work around. " +
				"Pass the exact reason, what you tried, and what the user would need to change. Do not call this because the work is long or hard; keep working instead.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"reason": map[string]any{
						"type":        "string",
						"description": "The exact blocker, what you tried, and what the user would need to change.",
					},
				},
				"required": []string{"reason"},
			},
			Strict: boolPtr(false),
		},
	}, false, textHandler(handleGoalBlocked))
}

// handleGoalComplete validates the call. The loop ends the
// mission on a valid call (agent.go); the handler only refuses
// calls outside a mission turn or without summary/evidence, so
// the model sees the refusal and can fix it. A subagent's
// executor never carries goalActive, so a subagent cannot end
// the parent session's mission.
func handleGoalComplete(e *realToolExecutor, _ context.Context, args json.RawMessage) (string, error) {
	if !e.goalActive {
		return "", fmt.Errorf("goal_complete: no mission is active in this turn. Missions start with the /goal command; finish this turn with a normal answer instead")
	}
	parsed, err := parseGoalComplete(string(args))
	if err != nil {
		return "", err
	}
	return "Mission complete accepted: " + parsed.Summary, nil
}

// handleGoalBlocked is handleGoalComplete for the blocked path.
func handleGoalBlocked(e *realToolExecutor, _ context.Context, args json.RawMessage) (string, error) {
	if !e.goalActive {
		return "", fmt.Errorf("goal_blocked: no mission is active in this turn. Missions start with the /goal command; finish this turn with a normal answer instead")
	}
	parsed, err := parseGoalBlocked(string(args))
	if err != nil {
		return "", err
	}
	return "Mission blocked accepted: " + parsed.Reason, nil
}

// --- /goal command ----------------------------------------------------------

// goalStatusText is the /goal status report (bare /goal and
// /goal show).
func goalStatusText(g *goalState) string {
	if g == nil {
		return "No mission in this session. Start one with /goal <mission>: the agent works until it verifies every part and calls goal_complete, or reports goal_blocked."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Mission (%s): %s\n", g.Status, g.Text)
	fmt.Fprintf(&b, "Tool rounds: %d used of %d (%d left). Continuations: %d.", g.RoundsUsed, g.Budget, g.roundsLeft(), g.Continuations)
	if g.Summary != "" {
		fmt.Fprintf(&b, "\nSummary: %s", g.Summary)
	}
	for _, e := range g.Evidence {
		fmt.Fprintf(&b, "\nEvidence: %s", e)
	}
	if g.BlockReason != "" {
		fmt.Fprintf(&b, "\nBlocked: %s", g.BlockReason)
	}
	switch g.Status {
	case "active":
		b.WriteString("\n/goal pause pauses it, /goal clear removes it. Esc interrupts the turn and pauses the mission.")
	case "paused", "blocked":
		b.WriteString("\n/goal resume continues it (renewing the round budget when spent), /goal clear removes it.")
	case "done":
		b.WriteString("\n/goal <mission> starts a new one, /goal clear removes this record.")
	}
	return b.String()
}

// runGoalCommand is /goal: bare or "show" reports status,
// "pause"/"resume"/"clear" manage the mission, anything else
// is a new mission text. Starting needs a provider and build
// mode (like /init); in ask permission mode a confirmation
// dialog approves the long-task budget first, in full access
// it starts directly.
func (m *Model) runGoalCommand(args []string) tea.Cmd {
	s := m.cur()
	text := strings.TrimSpace(strings.Join(args, " "))
	switch text {
	case "", "show":
		m.appendToSession(s, Message{Role: "system", Body: goalStatusText(s.goal)})
		m.resize()
		return nil
	case "pause":
		if s.goal == nil {
			m.appendToSession(s, Message{Role: "system", Body: "No mission to pause. Start one with /goal <mission>."})
		} else if s.goal.Status == "active" {
			s.goal.Status = "paused"
			m.appendToSession(s, Message{Role: "system", Body: "Mission paused. /goal resume continues it, /goal clear removes it."})
			m.persistSession(s)
		} else {
			m.appendToSession(s, Message{Role: "system", Body: "Mission is already " + s.goal.Status + "."})
		}
		m.resize()
		return nil
	case "clear":
		if s.goal == nil {
			m.appendToSession(s, Message{Role: "system", Body: "No mission to clear."})
		} else {
			s.goal = nil
			m.appendToSession(s, Message{Role: "system", Body: "Mission cleared."})
			m.persistSession(s)
		}
		m.resize()
		return nil
	case "resume":
		return m.resumeGoal(s)
	}
	// A new mission. An unfinished one is never silently
	// replaced: the user clears or resumes it first.
	if s.goal != nil && s.goal.Status != "done" {
		m.appendToSession(s, Message{Role: "system", Body: "A mission is already " + s.goal.Status + " in this session:\n" + goalStatusText(s.goal) + "\nUse /goal resume to continue it or /goal clear before starting a new one."})
		m.resize()
		return nil
	}
	if _, ok := m.providerForModel(s.model); !ok {
		m.appendToSession(s, Message{Role: "system", Body: "No provider is configured for the current model. Connect a provider first with /login, then run /goal again."})
		m.resize()
		return nil
	}
	if s.running {
		m.appendToSession(s, Message{Role: "system", Body: "A turn is already running in this session. Wait for it to finish (or interrupt with Esc), then start the mission with /goal."})
		m.resize()
		return nil
	}
	if m.permMode != permFull {
		// The activation permission: the long-task budget is
		// approved in a dialog before the mission starts.
		m.pendingGoal = text
		m.openDialog(dialogGoalConfirm)
		return nil
	}
	return m.startGoal(s, text)
}

// startGoal pins the mission on the session and starts its
// first turn under the contract. The mission message is saved
// before the turn runs, like submit().
func (m *Model) startGoal(s *Session, mission string) tea.Cmd {
	if s.mode != "build" {
		s.mode = "build"
		m.appendToSession(s, Message{Role: "system", Body: "Switched to build mode for the mission: plan mode has no write tools, so the mission could never be completed."})
	}
	s.goal = &goalState{Text: mission, Status: "active", Budget: goalRoundBudget}
	m.appendToSession(s, Message{Role: "system", Body: fmt.Sprintf("Mission started (budget: %d tool rounds, renewable with /goal resume). It ends only through goal_complete with evidence, or goal_blocked. Esc interrupts and pauses it.", goalRoundBudget)})
	m.appendToSession(s, Message{Role: "user", Body: goalContract(mission)})
	m.persistSession(s)
	m.persistOpenTabs()
	return m.startAgentLoopFor(s, m.permMode)
}

// resumeGoal reactivates a paused/blocked mission (renewing a
// spent budget) and starts a continuation turn.
func (m *Model) resumeGoal(s *Session) tea.Cmd {
	if s.goal == nil {
		m.appendToSession(s, Message{Role: "system", Body: "No mission to resume. Start one with /goal <mission>."})
		m.resize()
		return nil
	}
	if s.goal.Status == "done" {
		m.appendToSession(s, Message{Role: "system", Body: "The mission is already complete. Start a new one with /goal <mission>."})
		m.resize()
		return nil
	}
	if _, ok := m.providerForModel(s.model); !ok {
		m.appendToSession(s, Message{Role: "system", Body: "No provider is configured for the current model. Connect a provider first with /login, then run /goal resume again."})
		m.resize()
		return nil
	}
	if s.running {
		m.appendToSession(s, Message{Role: "system", Body: "A turn is already running in this session. The mission resumes with the next turn."})
		s.goal.Status = "active"
		m.persistSession(s)
		m.resize()
		return nil
	}
	if s.mode != "build" {
		s.mode = "build"
		m.appendToSession(s, Message{Role: "system", Body: "Switched to build mode for the mission: plan mode has no write tools, so the mission could never be completed."})
	}
	s.goal.Status = "active"
	s.goal.BlockReason = ""
	if s.goal.roundsLeft() <= 0 {
		s.goal.Budget += goalRoundBudget
		m.appendToSession(s, Message{Role: "system", Body: fmt.Sprintf("Mission budget renewed: %d tool rounds total, %d left.", s.goal.Budget, s.goal.roundsLeft())})
	}
	m.appendToSession(s, Message{Role: "system", Body: "Mission resumed."})
	m.appendToSession(s, Message{Role: "user", Body: goalResumePrompt})
	m.persistSession(s)
	m.persistOpenTabs()
	return m.startAgentLoopFor(s, m.permMode)
}

// confirmGoal is the activation dialog's Enter: the approved
// mission starts. Esc cancels it in the key handler.
func (m *Model) confirmGoal() tea.Cmd {
	mission := m.pendingGoal
	m.pendingGoal = ""
	m.closeDialog()
	if mission == "" {
		return nil
	}
	return m.startGoal(m.cur(), mission)
}

// pauseGoalOnInterrupt pauses an active mission when its turn
// is interrupted (Esc, refusal, error): the mission survives,
// visibly, instead of being silently dropped or left claiming
// to run. Reports whether it paused anything.
func (m *Model) pauseGoalOnInterrupt(s *Session, why string) bool {
	return m.pauseGoalOnInterruptAppend(s, why, func(msg Message) { m.appendToSession(s, msg) })
}

// pauseGoalOnInterruptAppend is pauseGoalOnInterrupt with the
// transcript append supplied: headless appends directly, with
// no viewport to refresh.
func (m *Model) pauseGoalOnInterruptAppend(s *Session, why string, appendMsg func(Message)) bool {
	if s == nil || !s.goal.active() {
		return false
	}
	s.goal.Status = "paused"
	appendMsg(Message{Role: "system", Body: "Mission paused (" + why + "). /goal resume continues it, /goal clear removes it."})
	return true
}

// accountGoalInterrupt records what an interrupted mission
// turn spent and pauses the mission: an error, a refusal or a
// cancel never leaves the mission claiming to run, and never
// deletes it either.
func (m *Model) accountGoalInterrupt(s *Session, ev agentEvent, why string) {
	m.accountGoalInterruptAppend(s, ev, why, func(msg Message) { m.appendToSession(s, msg) })
}

// accountGoalInterruptAppend is accountGoalInterrupt with the
// transcript append supplied (headless).
func (m *Model) accountGoalInterruptAppend(s *Session, ev agentEvent, why string, appendMsg func(Message)) {
	if s == nil || s.goal == nil {
		return
	}
	s.goal.RoundsUsed += ev.goalRounds
	s.goal.Continuations += ev.goalContinuations
	m.pauseGoalOnInterruptAppend(s, why, appendMsg)
}

// applyGoalOutcome records a mission turn's outcome on the
// session (the loop's done event): rounds spent, and the
// status the outcome implies. A done event with no outcome is
// a normal turn end; the mission stays active for the next
// turn (the user steered, or an inbox message queued).
func (m *Model) applyGoalOutcome(s *Session, ev agentEvent) {
	m.applyGoalOutcomeAppend(s, ev, func(msg Message) { m.appendToSession(s, msg) })
}

// applyGoalOutcomeAppend is applyGoalOutcome with the
// transcript append supplied (headless).
func (m *Model) applyGoalOutcomeAppend(s *Session, ev agentEvent, appendMsg func(Message)) {
	if s == nil || s.goal == nil {
		return
	}
	s.goal.RoundsUsed += ev.goalRounds
	s.goal.Continuations += ev.goalContinuations
	switch ev.goalOutcome {
	case "complete":
		s.goal.Status = "done"
		s.goal.Summary = ev.goalSummary
		s.goal.Evidence = ev.goalEvidence
		s.goal.BlockReason = ""
		var b strings.Builder
		b.WriteString("Mission complete: " + ev.goalSummary)
		for _, e := range ev.goalEvidence {
			b.WriteString("\nEvidence: " + e)
		}
		appendMsg(Message{Role: "system", Body: b.String()})
	case "blocked":
		s.goal.Status = "blocked"
		s.goal.BlockReason = ev.goalSummary
		appendMsg(Message{Role: "system", Body: "Mission blocked: " + ev.goalSummary + "\n/goal resume retries it, /goal clear removes it."})
	case "paused":
		s.goal.Status = "paused"
		appendMsg(Message{Role: "system", Body: "Mission paused: " + ev.goalSummary + "\n/goal resume continues it, /goal clear removes it."})
	case "budget":
		s.goal.Status = "paused"
		appendMsg(Message{Role: "system", Body: fmt.Sprintf("Mission paused: the %d-round budget is spent. /goal resume renews it (+%d rounds) and continues.", s.goal.Budget, goalRoundBudget)})
	}
}

// goalStripRow is the mission's status-strip row: the pinned
// mission while it exists, so it is visible in every frame,
// running or idle. "" when the session has no mission.
func (m Model) goalStripRow() string {
	g := m.cur().goal
	if g == nil {
		return ""
	}
	label := "◎ Mission"
	switch g.Status {
	case "paused":
		label = "◎ Mission paused"
	case "blocked":
		label = "◎ Mission blocked"
	case "done":
		label = "◎ Mission complete"
	}
	text := label + ": " + strings.Join(strings.Fields(g.Text), " ")
	if g.Status == "active" || g.Status == "paused" {
		text += fmt.Sprintf(" · %d rounds left", g.roundsLeft())
	}
	if m.width > 4 {
		text = truncateWidth(text, m.width-4)
	}
	return "  " + mutedText(text)
}

// --- loop wiring -------------------------------------------------------------

// goalLoop is the mission state one turn runs under, passed to
// runAgentLoop as an option: the mission text (for the
// continuation prompt) and nothing else — the loop reports the
// outcome back on its done event and the TUI owns the state.
type goalLoop struct {
	text string
}

// withGoal marks the turn as a mission turn: plain answers are
// sent back, goal_complete/goal_blocked end the mission, and
// the anti-loop guards apply (agent.go).
func withGoal(text string) agentLoopOption {
	return func(o *agentLoopOptions) { o.goal = &goalLoop{text: text} }
}

// goalRoundSignature fingerprints one tool round (calls +
// results) for the no-progress guard: the same signature three
// rounds in a row means the model is repeating itself.
func goalRoundSignature(calls []openai.ToolCall, results map[int]ToolResult) string {
	var b strings.Builder
	for i, call := range calls {
		b.WriteString(call.Function.Name)
		b.WriteByte(0)
		b.WriteString(call.Function.Arguments)
		b.WriteByte(0)
		b.WriteString(results[i].Text)
		b.WriteByte(0)
	}
	return b.String()
}

// goalOutcomeOfRound inspects a settled tool round for a valid
// goal_complete/goal_blocked call. It returns the outcome
// ("complete"/"blocked"), the summary/reason and the evidence.
// An invalid call (missing summary/evidence/reason) is not an
// outcome: its handler result already told the model why.
func goalOutcomeOfRound(calls []openai.ToolCall) (outcome, summary string, evidence []string) {
	for _, call := range calls {
		switch call.Function.Name {
		case "goal_complete":
			if args, err := parseGoalComplete(call.Function.Arguments); err == nil {
				return "complete", args.Summary, args.Evidence
			}
		case "goal_blocked":
			if args, err := parseGoalBlocked(call.Function.Arguments); err == nil {
				return "blocked", args.Reason, nil
			}
		}
	}
	return "", "", nil
}
