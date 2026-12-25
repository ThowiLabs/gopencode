package tui

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// Headless run: `gopencode run "task"` executes one agent turn
// without the TUI, so gopencode works as a test/CI harness — no
// PTY driving, no guessing from output silence when the turn
// finished. It reuses the TUI's agent loop, transport, provider
// resolution, tool executor and session persistence (runAgentLoop,
// clientForProvider, newRealToolExecutor, persistSession): the
// only difference from the TUI is the event sink — JSONL events
// or streamed text on stderr instead of the Bubble Tea model —
// and the gates that wait on the user: the permission gate is
// closed from the start because no one can answer a prompt
// without a terminal, and the executor is marked headless so a
// question tool call fails at once with feedback (proceed
// without asking) instead of blocking on its gate.
//
// Exit codes: 0 the turn ended with a final answer, 1 the turn
// failed, was interrupted or timed out, 2 a usage error or an
// unknown provider/model. With --format json stdout is JSONL and
// its last line is always the result event, so a harness reads
// the last line to decide pass/fail. Usage errors (exit 2 from
// bad flags or a missing task) are plain text on stderr instead:
// the CLI itself was misused, no run started.

const (
	headlessExitOK    = 0
	headlessExitError = 1
	headlessExitUsage = 2
)

// defaultHeadlessTimeout bounds a run when no --timeout is given:
// a weak model that keeps looping still stops instead of spinning
// forever (the loop's own maxSteps cap bounds the rounds; the
// timeout bounds the wall clock, including long tool runs).
const defaultHeadlessTimeout = 10 * time.Minute

// headlessMaxToolResultChars caps one tool result inside a JSONL
// event: a tool can return megabytes (a big file read), and an
// unbounded line breaks line-based harness readers. The full
// result still reaches the model and the saved transcript — only
// the streamed event is cut.
const headlessMaxToolResultChars = 16000

const runUsage = `Usage:
  gopencode run [flags] "task"

Run one agent turn without the TUI and exit: the task runs in the
given directory against the selected model (or --model), tools run
with the session's permissions, and the session is saved like a
TUI session, so /sessions can reopen it.

Flags (before or after the task):
  --model provider/model   model for this run only (default: selected model)
  --provider id            provider for this run only (its first model)
  --base-url url           base URL of a configured provider for this run only (its first model)
  --dir path               working directory (default: current directory)
  --format text|json       output format (default: text)
  --timeout duration       cancel the turn after this long, e.g. 5m, 90s (default: 10m, 0 = no timeout)
  --help                   show this help

The flags have environment fallbacks, in the same precedence
(flag > env > saved selection): GOPCODE_MODEL, GOPCODE_PROVIDER,
GOPCODE_BASE_URL. A base URL must match a configured provider;
it never creates one. The override is never saved.

Output:
  text: the final answer goes to stdout; progress (streamed text,
  tool calls) goes to stderr.
  json: one JSON object per line on stdout (JSONL): text deltas,
  reasoning deltas, tool calls and results, token usage, and a
  final result event with success, exit_code and the answer.
  Diagnostics go to stderr.

A task starting with "/goal " runs as a mission (no new flags):
the agent works until it verifies every part and calls
goal_complete with evidence, or reports goal_blocked; a plain
answer is sent back instead of ending the run. The round cap
becomes the mission budget (200 tool rounds). Exit 0 only on
goal_complete; blocked, paused (no progress) or a spent budget
exit 1 with the reason. The mission is saved with the session,
so the TUI can /goal resume it.

Exit codes:
  0  the turn ended with a final answer (a mission: goal_complete)
  1  the turn failed, was interrupted, or timed out
  2  usage error, or an unknown provider/model

Headless runs need permissionsMode "full access": a permission
prompt cannot be answered without a terminal, so any other mode
fails fast instead of hanging. Set it in /settings or in
settings.json ("permissionsMode": "full access"). A question
tool call cannot be answered either: it fails at once with
feedback telling the model to proceed without asking, and the
turn continues.
`

// errRunHelp is the parseRunArgs signal for --help (and -h): the
// caller prints runUsage on stdout and exits 0.
var errRunHelp = errors.New("help requested")

// runHeadlessArgs are the parsed `gopencode run` arguments.
type runHeadlessArgs struct {
	task     string
	model    string
	provider string
	baseURL  string
	dir      string
	format   string
	timeout  time.Duration
}

// runValueFlags are the `run` flags that take a value: their value
// token follows the flag, so the argument splitter must consume it
// with the flag instead of treating it as the task.
var runValueFlags = map[string]bool{
	"model": true, "provider": true, "base-url": true, "dir": true, "format": true, "timeout": true,
}

// splitRunArgs separates the `run` arguments into flag tokens and
// positional arguments, so flags may come before or after the
// task: `run --format json "task"` and `run "task" --format json`
// both work. A flag's value token is consumed with it; "--" ends
// flag parsing (everything after it is positional, so a task
// starting with "-" is spelled `run -- "- task"`). A lone "-" is
// a positional, not a flag.
func splitRunArgs(args []string) (flags []string, positional []string) {
	noMoreFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if noMoreFlags || !strings.HasPrefix(a, "-") || a == "-" {
			positional = append(positional, a)
			continue
		}
		if a == "--" {
			noMoreFlags = true
			continue
		}
		flags = append(flags, a)
		// --flag=value carries its value; a bare --flag takes
		// the next token when the flag takes a value.
		name := strings.TrimLeft(a, "-")
		if eq := strings.Index(name, "="); eq >= 0 {
			name = name[:eq]
		}
		if runValueFlags[name] && !strings.Contains(a, "=") {
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		}
	}
	return flags, positional
}

// parseRunArgs parses the `run` subcommand's arguments: exactly
// one task, plus the flags. A parse failure is a usage error.
func parseRunArgs(args []string) (runHeadlessArgs, error) {
	var out runHeadlessArgs
	flagArgs, positional := splitRunArgs(args)
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	model := fs.String("model", "", "model for this run only")
	provider := fs.String("provider", "", "provider for this run only")
	baseURL := fs.String("base-url", "", "base URL of a configured provider for this run only")
	dir := fs.String("dir", "", "working directory")
	format := fs.String("format", "text", "output format: text or json")
	timeout := fs.String("timeout", "10m", "cancel the turn after this long (0 = no timeout)")
	help := fs.Bool("help", false, "show help")
	if err := fs.Parse(flagArgs); err != nil {
		if err == flag.ErrHelp {
			return out, errRunHelp
		}
		return out, err
	}
	if *help {
		return out, errRunHelp
	}
	if len(fs.Args()) > 0 {
		// Unreachable with splitRunArgs (only flag tokens reach
		// the FlagSet), but a flag value that looks like a flag
		// must not silently become a second task.
		return out, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if len(positional) == 0 {
		return out, errors.New("a task is required")
	}
	if len(positional) > 1 {
		return out, fmt.Errorf("one task expected, got %d", len(positional))
	}
	out.task = positional[0]
	out.model = *model
	out.provider = *provider
	out.baseURL = *baseURL
	out.dir = *dir
	out.format = *format
	if out.format != "text" && out.format != "json" {
		return out, fmt.Errorf("unknown --format %q (want text or json)", out.format)
	}
	d, err := time.ParseDuration(*timeout)
	if err != nil {
		return out, fmt.Errorf("invalid --timeout %q: %v", *timeout, err)
	}
	if d < 0 {
		return out, fmt.Errorf("invalid --timeout %q: must not be negative", *timeout)
	}
	out.timeout = d
	return out, nil
}

// RunHeadless runs the `run` subcommand: parses args, executes one
// agent turn without a TUI, and returns the process exit code.
// stdout carries the result (JSONL events with --format json, the
// final answer otherwise); diagnostics go to stderr.
func RunHeadless(args []string, stdout, stderr io.Writer) int {
	opts, err := parseRunArgs(args)
	if err == errRunHelp {
		fmt.Fprint(stdout, runUsage)
		return headlessExitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "gopencode: %v\n\n%s", err, runUsage)
		return headlessExitUsage
	}
	r := &headlessRun{opts: opts, stdout: stdout, stderr: stderr}
	return r.run()
}

// headlessRun is one headless run: the options, the output
// writers, and the outcome the loop's terminal event records.
// mu guards the session transcript and the output: the loop
// emits toolResult events from the tool execution goroutines
// while the stream goroutine emits the rest, so emit must be
// safe to call concurrently (the TUI's emit sends on a channel
// instead, which is already safe).
type headlessRun struct {
	opts   runHeadlessArgs
	stdout io.Writer
	stderr io.Writer
	mu     sync.Mutex
	enc    *json.Encoder // JSONL encoder, created lazily under mu

	done      bool // the loop emitted a terminal event
	success   bool // the terminal event was "done"
	answer    string
	errText   string
	notice    string
	tokens    float64 // accumulated output tokens of the turn
	timedOut  bool
	signalled atomic.Bool
}

// fail reports a failure that ends the run: the full message on
// stderr and, in json format, a final result event on stdout so
// a harness can decide pass/fail from the last line alone. The
// short error goes in the event; detail (when given) only goes
// to stderr. It returns code.
func (r *headlessRun) fail(code int, err error) int {
	return r.failDetail(code, err, "")
}

func (r *headlessRun) failDetail(code int, err error, detail string) int {
	if detail != "" {
		fmt.Fprintf(r.stderr, "gopencode: %v\n\n%s", err, detail)
	} else {
		fmt.Fprintf(r.stderr, "gopencode: %v\n", err)
	}
	r.writeResult(code, false, "", 0, err.Error(), "")
	return code
}

// run validates the run, builds the model and session, and runs
// the turn. It returns the process exit code.
func (r *headlessRun) run() int {
	dir := r.opts.dir
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return r.fail(headlessExitUsage, fmt.Errorf("cannot resolve --dir %q: %w", r.opts.dir, err))
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return r.fail(headlessExitUsage, fmt.Errorf("--dir %q is not a directory", r.opts.dir))
	}
	r.opts.dir = abs
	// Config migration and skill seed, like the TUI startup in
	// main.go: the run reads the same config dir and the same
	// skills, so a first run seeds them instead of running with
	// an empty catalog.
	if err := EnsureConfigDirMigrated(); err != nil {
		fmt.Fprintf(r.stderr, "gopencode: warning: config could not be migrated to ~/.gopencode: %v (using the old location)\n", err)
	}
	if err := EnsureSkillsSeeded(); err != nil {
		fmt.Fprintf(r.stderr, "gopencode: warning: default skills could not be installed: %v (retry with /skill seed)\n", err)
	}
	m := NewWithPersistence(abs, "")
	if err := m.ProvidersLoadError(); err != nil {
		fmt.Fprintf(r.stderr, "gopencode: warning: %v (provider skipped)\n", err)
	}
	// Headless has no one to answer a permission prompt, so any
	// mode but full access fails fast instead of hanging on the
	// first tool that asks.
	if m.permMode != permFull {
		return r.fail(headlessExitError, fmt.Errorf("gopencode run needs permissionsMode \"full access\" (current: %q): set it in /settings or in settings.json, or run the task in the TUI", m.permMode))
	}
	// The model for this run: flags beat the environment
	// (GOPCODE_MODEL, GOPCODE_PROVIDER, GOPCODE_BASE_URL),
	// which beats the saved selection; the override is never
	// persisted (overrides.go).
	ov := MergeModelOverride(ModelOverride{Model: r.opts.model, Provider: r.opts.provider, BaseURL: r.opts.baseURL}, OverrideFromEnv())
	modelID, err := m.resolveModelOverride(ov)
	if err != nil {
		return r.failDetail(headlessExitUsage, err, listHeadlessModels(&m))
	}
	if modelID == "" {
		if model := m.resolveStartupModel(); model != "" {
			modelID = model
		} else {
			return r.fail(headlessExitUsage, errors.New("no provider is configured (add one in /login or providers.json)"))
		}
	}
	m.sessions = append(m.sessions, newSession(NewDurableSessionID(), modelID, "build"))
	m.active = len(m.sessions) - 1
	s := &m.sessions[m.active]
	s.dir = abs
	// The user message is saved before the turn starts (submit
	// semantics, 86e5862): an abrupt stop mid-turn still keeps
	// it, and /sessions lists the run afterwards. A task
	// starting with "/goal " is a mission (goal.go): the
	// mission pins on the session and the contract is the
	// user message, exactly like the TUI's /goal.
	if mission, ok := strings.CutPrefix(r.opts.task, "/goal "); ok && strings.TrimSpace(mission) != "" {
		mission = strings.TrimSpace(mission)
		s.goal = &goalState{Text: mission, Status: "active", Budget: goalRoundBudget}
		s.messages = append(s.messages,
			Message{Role: "system", Body: fmt.Sprintf("Mission started (budget: %d tool rounds, renewable with /goal resume). It ends only through goal_complete with evidence, or goal_blocked.", goalRoundBudget)},
			Message{Role: "user", Body: goalContract(mission)})
	} else {
		s.messages = append(s.messages, Message{Role: "user", Body: r.opts.task})
	}
	m.persistSession(s)
	code := r.execute(&m, s)
	// The turn ended (any outcome): save the session and close
	// the store, like the TUI quit path.
	m.SaveSessions()
	return code
}

// listHeadlessModels renders the configured providers and their
// models for an unknown-model/provider/base-URL error, so the
// user sees what --model/--provider/--base-url (or the env vars)
// may name. A base URL is shown per custom provider, so an
// unknown base URL can be compared against the list at a glance;
// module providers (no base URL) are marked as modules.
func listHeadlessModels(m *Model) string {
	if len(m.providers) == 0 {
		return "No providers are configured."
	}
	var b strings.Builder
	b.WriteString("Available providers and models:\n")
	for _, p := range m.providers {
		if p.ModuleID != "" {
			fmt.Fprintf(&b, "  %s (%s) — module\n", p.ID, p.Name)
		} else {
			fmt.Fprintf(&b, "  %s (%s) — %s\n", p.ID, p.Name, p.BaseURL)
		}
		for _, mid := range p.Models {
			fmt.Fprintf(&b, "    %s/%s\n", p.ID, mid)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// execute builds the turn (client, executor, rewind tracker —
// the startAgentLoopFor setup, minus the Bubble Tea wiring) and
// runs the loop synchronously. It returns the exit code.
func (r *headlessRun) execute(m *Model, s *Session) int {
	p, ok := m.providerForModel(s.model)
	if !ok {
		// Unreachable after the model resolution in run(), but a model
		// whose provider vanished between the two must not
		// run against nothing.
		return r.failDetail(headlessExitUsage, fmt.Errorf("model %q has no provider", s.model), listHeadlessModels(m))
	}
	reqModel := s.model
	if i := strings.Index(reqModel, "/"); i >= 0 {
		reqModel = reqModel[i+1:]
	}
	client := m.clientForProvider(p, s.id)
	window := p.ResolveWindow(reqModel, s.learnedWindowForModel(s.model))
	// The permission gate is closed from the start: with full
	// access the policy never asks (makePolicyAsk returns
	// "always" before the gate), and a deny rule refuses
	// outright — so an ask that somehow reaches the gate fails
	// fast instead of hanging the run waiting for a user who
	// is not there.
	gate := newPermissionGate()
	gate.close()
	ask := makePolicyAsk(permFull, m.cwd, gate, s.id, loadPermissionRuleset())
	exec := newRealToolExecutor(m.cwd, ask)
	// No interactive user either: a question tool call fails
	// at once with feedback the model can act on (proceed
	// without asking) instead of blocking on the question
	// gate, which has no consumer without the TUI. Task
	// subagents inherit the mark.
	exec.headless = true
	mission := s.goal.active()
	exec.goalActive = mission
	enh, _ := m.enhancementFor(p, s.id)
	exec.setClient(client, reqModel)
	exec.setContextWindow(window)
	exec.setLlamaCpp(p.isLlamaCpp())
	exec.setTokenCounter(enh.CountTokens)
	exec.setSession(s.id)
	m.wireWebSearch(exec)
	exec.clientForSession = func(sessionID string) module.ChatTransport {
		return m.clientForProvider(p, sessionID)
	}
	m.finalizeRewindTurn(s)
	s.rewindTurn = newRewindTurn(s.id, m.cwd, rewindUserText(s), len(s.messages))
	exec.rewind = s.rewindTurn
	if m.bgJobs == nil {
		m.bgJobs = newBackgroundRegistry()
	}
	exec.bg = m.bgJobs
	exec.bgSession = s.id
	sysPrompts := agentSystemPromptParts("build", agentPromptInfo{
		ModelName: reqModel, ProviderID: p.ID, ModelID: reqModel, Workdir: m.cwd, SkillMode: s.skillMode,
	})
	maxSteps := loadMaxSteps()
	if mission {
		// The contract rides in the system prompt, above the
		// history compaction swaps (goal.go).
		sysPrompts = append(sysPrompts, goalContract(s.goal.Text))
		maxSteps = goalRoundBudget
	}
	history := m.agentHistory(s)
	client.SetOnRetry(func(re openai.RetryEvent) {
		r.emit(m, s, agentEvent{kind: "retry", retryAttempt: re.Attempt, retryAt: re.RetryAt.UnixMilli(), retryPatient: re.Patient})
	})
	// The streaming reply message (startAgentLoopFor appends the
	// same one): appended directly, with no viewport refresh —
	// there is no terminal to render to, and refresh would
	// render the transcript at width 0.
	s.messages = append(s.messages, Message{Role: "assistant", Body: ""})
	s.running = true
	ctx := context.Background()
	var cancel context.CancelFunc
	if r.opts.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, r.opts.timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	// SIGINT/SIGTERM cancel the turn: the loop reports
	// "cancelled", the transcript is saved, exit 1 — so a
	// harness that kills the run still keeps the work so far.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			r.signalled.Store(true)
			cancel()
		case <-ctx.Done():
		}
	}()
	var loopOpts []agentLoopOption
	if enh.CountTokens != nil {
		loopOpts = append(loopOpts, withTokenCounter(enh.CountTokens))
	}
	if mission {
		loopOpts = append(loopOpts, withGoal(s.goal.Text))
	}
	runAgentLoop(ctx, client, reqModel, window, p.isLlamaCpp(), "build", sysPrompts, maxSteps, history, exec, func(ev agentEvent) {
		r.emit(m, s, ev)
	}, loopOpts...)
	s.running = false
	m.finalizeRewindTurn(s)
	m.persistSession(s)
	m.persistOpenTabs()
	// Title for the session, like the TUI after its first turn
	// (titleGenCmd): one cheap request, silent on failure, so
	// /sessions shows a title instead of "New session".
	if r.success && shouldGenerateTitle(s) && s.title == "New session" {
		tctx, tcancel := context.WithTimeout(context.Background(), 30*time.Second)
		title, terr := generateSessionTitle(tctx, client, reqModel, sessionFirstUserMessage(s), s.title, m.agentHistory(s))
		tcancel()
		if terr == nil && applyGeneratedTitle(s, title) {
			m.persistSession(s)
		}
	}
	if !r.done {
		// The loop always ends with a terminal event; if none
		// arrived, the outcome is unknown — say so plainly.
		return r.fail(headlessExitError, errors.New("the agent loop ended without a result"))
	}
	if r.success {
		if r.opts.format == "json" {
			r.writeResult(headlessExitOK, true, r.answer, r.tokens, "", r.notice)
		} else if r.answer != "" {
			fmt.Fprintln(r.stdout, r.answer)
		}
		return headlessExitOK
	}
	if ctx.Err() == context.DeadlineExceeded {
		r.errText = fmt.Sprintf("run timed out after %s", r.opts.timeout)
		r.timedOut = true
	} else if r.signalled.Load() {
		r.errText = "interrupted"
	}
	return r.fail(headlessExitError, errors.New(r.errText))
}

// --- event sink ------------------------------------------------------------
//
// emit applies one loop event to the session transcript (the
// handleAgentEvent bookkeeping, minus anything that renders or
// drives the TUI: no resize/refresh, no strip phase, no inbox
// steer, no title command) and reports it on the output. It is
// called from the loop goroutine and the tool execution
// goroutines, so it holds r.mu throughout.

func (r *headlessRun) emit(m *Model, s *Session, ev agentEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch ev.kind {
	case "delta":
		if ev.text != "" {
			if asst := r.deltaAssistant(s); asst != nil {
				asst.Body += ev.text
			}
			endLiveThinking(s)
		}
		r.reportText(ev.text)
	case "reasoning":
		if ev.text != "" {
			if live := liveThinkingMessage(s); live != nil {
				live.Body += ev.text
			} else {
				msg := Message{Role: "thinking", Body: ev.text, expanded: true, thinkStarted: time.Now()}
				if !r.insertThinking(s, msg) {
					s.messages = append(s.messages, msg)
				}
			}
		}
		r.reportReasoning(ev.text)
	case "toolCallPending", "toolCallProgress":
		endLiveThinking(s)
		summary := partialToolSummary(ev.toolCall)
		preview := partialDiffPreview(ev.toolCall)
		if row := pendingToolRow(s, ev.toolCall); row != nil {
			row.Body = summary
			row.PendingDiff = preview
			if ev.toolCall.ID != "" {
				row.toolCallID = ev.toolCall.ID
			}
		} else {
			s.messages = append(s.messages, Message{
				Role: "tool", Title: ev.toolCall.Function.Name,
				Body: summary, toolCallID: ev.toolCall.ID,
				pending: true, PendingDiff: preview,
			})
		}
	case "toolCall":
		endLiveThinking(s)
		reasonIdx := -1
		if asst := streamingAssistant(s); asst != nil {
			reasonIdx = assistantMessageIndex(s, asst)
		}
		recordSessionReasoning(s, reasonIdx, ev.reasoning)
		if asst := streamingAssistant(s); asst != nil {
			asst.toolCalls = append(asst.toolCalls, ev.toolCall)
		}
		if row := pendingToolRow(s, ev.toolCall); row != nil {
			row.pending = false
			row.executing = true
			row.Body = toolCallDisplay(ev.toolCall)
			row.PendingDiff = ""
			if ev.toolCall.ID != "" {
				row.toolCallID = ev.toolCall.ID
			}
		} else {
			s.messages = append(s.messages, Message{
				Role: "tool", Title: ev.toolCall.Function.Name,
				Body:       toolCallDisplay(ev.toolCall),
				toolCallID: ev.toolCall.ID, executing: true,
			})
		}
		r.reportToolCall(ev.toolCall)
	case "toolResult":
		for i := len(s.messages) - 1; i >= 0; i-- {
			if s.messages[i].Role == "tool" && s.messages[i].toolCallID == ev.toolCall.ID {
				s.messages[i].Detail = ev.result
				s.messages[i].Patch = ev.patch
				s.messages[i].Files = ev.files
				s.messages[i].executing = false
				s.messages[i].pending = false
				s.messages[i].PendingDiff = ""
				break
			}
		}
		r.reportToolResult(ev.toolCall, ev.result)
	case "retry":
		if asst := streamingAssistant(s); asst != nil && len(asst.toolCalls) == 0 {
			asst.Body = ""
		}
		if idx := liveThinkingIndex(s); idx >= 0 {
			s.messages = append(s.messages[:idx], s.messages[idx+1:]...)
		}
		r.reportRetry(ev)
	case "learnedWindow":
		if ev.learnedWindow > 0 && (s.learnedWindow == 0 || ev.learnedWindow < s.learnedWindow) {
			s.learnedWindow = ev.learnedWindow
			s.learnedWindowFor = s.model
		}
	case "compacted":
		if ev.compacted == 0 {
			s.messages = append(s.messages, Message{Role: "system", Body: "Nothing to compact yet."})
		} else if applyCompactionToTranscript(s, ev.summary, ev.compacted) {
			s.messages = append(s.messages, Message{Role: "system", Body: compactNotice(ev.compacted)})
			if isDurableSessionID(s.id) {
				m.persistSession(s)
			}
		} else {
			s.messages = append(s.messages, Message{Role: "system", Body: "Context was compacted, but the transcript changed meanwhile so the checkpoint was not applied."})
		}
		r.reportCompacted(ev)
	case "goalContinuation":
		// A mission send-back: visible in the transcript and
		// on stderr, so a harness watching progress sees the
		// mission refusing a plain answer.
		s.messages = append(s.messages, Message{Role: "system", Body: ev.text})
		fmt.Fprintf(r.stderr, "%s\n", ev.text)
	case "continued":
		s.messages = append(s.messages, Message{Role: "assistant", Body: ""})
	case "usage":
		if ev.tokens > 0 {
			r.tokens = ev.tokens
		}
		r.reportUsage(ev.tokens)
	case "done":
		if ev.text != "" {
			if asst := r.deltaAssistant(s); asst != nil && asst.Body == "" {
				asst.Body = ev.text
			}
		}
		if asst := streamingAssistant(s); asst != nil && asst.Body != "" && len(asst.toolCalls) == 0 {
			recordSessionReasoning(s, assistantMessageIndex(s, asst), ev.reasoning)
		}
		if ev.tokens > 0 {
			r.tokens = ev.tokens
		}
		collapseThinking(s)
		collapseToolRows(s)
		failPendingToolRows(s, "the turn ended before the tool call completed")
		clearExecutingToolRows(s)
		m.dropEmptyStreamingAssistant(s)
		if ev.notice != "" {
			s.messages = append(s.messages, Message{Role: "system", Body: ev.notice})
		}
		m.applyGoalOutcomeAppend(s, ev, func(msg Message) { s.messages = append(s.messages, msg) })
		s.messages = append(s.messages, Message{Role: "footer", Body: m.modelNameFor(s)})
		r.done = true
		r.answer = ev.text
		r.notice = ev.notice
		// A mission run succeeds only on goal_complete:
		// blocked/paused/budget are failures with the reason,
		// so a harness cannot mistake them for done.
		switch ev.goalOutcome {
		case "", "complete":
			r.success = true
			if ev.goalOutcome == "complete" {
				r.answer = "Mission complete: " + ev.goalSummary
				for _, e := range ev.goalEvidence {
					r.answer += "\nEvidence: " + e
				}
			}
		case "blocked":
			r.success = false
			r.errText = "mission blocked: " + ev.goalSummary
		case "paused":
			r.success = false
			r.errText = "mission paused: " + ev.goalSummary
		case "budget":
			r.success = false
			r.errText = fmt.Sprintf("mission paused: the %d-round budget is spent (/goal resume in the TUI renews it)", goalRoundBudget)
		}
	case "error":
		collapseThinking(s)
		collapseToolRows(s)
		errText := "the turn failed"
		if ev.err != nil {
			errText = ev.err.Error()
			failPendingToolRows(s, ev.err.Error())
		} else {
			failPendingToolRows(s, "the turn failed")
		}
		clearExecutingToolRows(s)
		m.dropEmptyStreamingAssistant(s)
		s.messages = append(s.messages, Message{Role: "system", Body: "Agent error: " + errText})
		m.accountGoalInterruptAppend(s, ev, "the turn failed", func(msg Message) { s.messages = append(s.messages, msg) })
		r.done = true
		r.success = false
		r.errText = errText
	case "interrupted":
		m.dropEmptyStreamingAssistant(s)
		reason := "Step interrupted"
		if ev.err != nil {
			reason = "Step interrupted: " + ev.err.Error()
		}
		collapseThinking(s)
		collapseToolRows(s)
		failPendingToolRows(s, reason)
		clearExecutingToolRows(s)
		s.messages = append(s.messages, Message{Role: "system", Body: reason})
		m.accountGoalInterruptAppend(s, ev, "the turn was interrupted", func(msg Message) { s.messages = append(s.messages, msg) })
		r.done = true
		r.success = false
		r.errText = reason
	default: // "cancelled" and anything unknown: stop quietly.
		m.accountGoalInterruptAppend(s, ev, "interrupted", func(msg Message) { s.messages = append(s.messages, msg) })
		collapseThinking(s)
		collapseToolRows(s)
		failPendingToolRows(s, "interrupted")
		clearExecutingToolRows(s)
		m.dropEmptyStreamingAssistant(s)
		r.done = true
		r.success = false
		r.errText = "interrupted"
	}
}

// deltaAssistant is the headless deltaAssistant (agent.go): the
// assistant message streamed text fills — the streaming one
// before any tool call, a fresh one after the tool rows. It
// appends directly to the transcript instead of appendToSession,
// which would refresh the (nonexistent) viewport.
func (r *headlessRun) deltaAssistant(s *Session) *Message {
	asst := streamingAssistant(s)
	if asst == nil {
		return nil
	}
	if len(asst.toolCalls) == 0 {
		return asst
	}
	s.messages = append(s.messages, Message{Role: "assistant", Body: ""})
	return streamingAssistant(s)
}

// insertThinking is the headless insertThinkingBeforeStreamingAssistant
// (agent.go): a thinking message goes immediately before the
// streaming assistant message of the current round. It appends
// directly instead of refreshing the view.
func (r *headlessRun) insertThinking(s *Session, msg Message) bool {
	asst := streamingAssistant(s)
	if asst == nil || len(asst.toolCalls) != 0 {
		return false
	}
	idx := -1
	for i := len(s.messages) - 1; i >= 0; i-- {
		if &s.messages[i] == asst {
			idx = i
			break
		}
	}
	if idx < 0 || idx != len(s.messages)-1 {
		return false
	}
	s.messages = append(s.messages, Message{})
	copy(s.messages[idx+1:], s.messages[idx:])
	s.messages[idx] = msg
	return true
}

// --- JSONL event schema ----------------------------------------------------
//
// With --format json stdout is one JSON object per line:
//   {"type":"text","text":"..."} — a streamed text fragment
//   {"type":"reasoning","text":"..."} — a streamed thinking fragment
//   {"type":"tool_call","id":"...","name":"shell","arguments":"{...}"} —
//     a tool call the model made (arguments are the raw JSON string)
//   {"type":"tool_result","id":"...","name":"shell","result":"...","truncated":false} —
//     the call's result (cut at headlessMaxToolResultChars)
//   {"type":"usage","output_tokens":123} — accumulated output tokens
//     so far (prompt tokens are not reported: the loop only
//     accumulates completion tokens)
//   {"type":"compacted","dropped":3} — older history was summarized
//     into a checkpoint
//   {"type":"retry","attempt":2,"retry_at":1797000000000} — a failed
//     request is retried (retry_at is the epoch ms of the next attempt)
//   {"type":"result","success":true,"exit_code":0,"answer":"...","output_tokens":123} —
//     the final line; on failure {"type":"result","success":false,
//     "exit_code":1,"error":"..."}.
// Subagent turns are not streamed as events: the task tool runs
// its turn inside the executor, and only its result arrives here
// as the task call's tool_result.

type headlessTextEvent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type headlessToolCallEvent struct {
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type headlessToolResultEvent struct {
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Result    string `json:"result"`
	Truncated bool   `json:"truncated"`
}

type headlessUsageEvent struct {
	Type         string `json:"type"`
	OutputTokens int64  `json:"output_tokens"`
}

type headlessCompactedEvent struct {
	Type    string `json:"type"`
	Dropped int    `json:"dropped"`
}

type headlessRetryEvent struct {
	Type    string `json:"type"`
	Attempt int    `json:"attempt"`
	RetryAt int64  `json:"retry_at"`
}

type headlessResultEvent struct {
	Type         string `json:"type"`
	Success      bool   `json:"success"`
	ExitCode     int    `json:"exit_code"`
	Answer       string `json:"answer,omitempty"`
	Error        string `json:"error,omitempty"`
	Notice       string `json:"notice,omitempty"`
	OutputTokens int64  `json:"output_tokens,omitempty"`
}

// writeJSONLocked writes one JSONL event to stdout. The caller
// holds r.mu (emit holds it throughout; writeResult takes it).
func (r *headlessRun) writeJSONLocked(v any) {
	if r.opts.format != "json" {
		return
	}
	if r.enc == nil {
		r.enc = json.NewEncoder(r.stdout)
		r.enc.SetEscapeHTML(false)
	}
	_ = r.enc.Encode(v)
}

// writeResult writes the final result event (json format) — the
// last line on stdout, so a harness reads it to decide pass/fail.
func (r *headlessRun) writeResult(code int, success bool, answer string, tokens float64, errText, notice string) {
	if r.opts.format != "json" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writeJSONLocked(headlessResultEvent{
		Type: "result", Success: success, ExitCode: code,
		Answer: answer, Error: errText, Notice: notice,
		OutputTokens: int64(tokens),
	})
}

// reportText reports one streamed text fragment: a JSONL event,
// or the fragment verbatim on stderr in text mode (progress;
// the final answer goes to stdout at the end).
func (r *headlessRun) reportText(text string) {
	if text == "" {
		return
	}
	if r.opts.format == "json" {
		r.writeJSONLocked(headlessTextEvent{Type: "text", Text: text})
		return
	}
	fmt.Fprint(r.stderr, text)
}

// reportReasoning reports one streamed thinking fragment: a JSONL
// event only — in text mode thinking stays out of the progress
// stream (the final answer is what matters there).
func (r *headlessRun) reportReasoning(text string) {
	if text == "" {
		return
	}
	if r.opts.format == "json" {
		r.writeJSONLocked(headlessTextEvent{Type: "reasoning", Text: text})
	}
}

// reportToolCall reports a tool call the model made.
func (r *headlessRun) reportToolCall(call openai.ToolCall) {
	if r.opts.format == "json" {
		r.writeJSONLocked(headlessToolCallEvent{
			Type: "tool_call", ID: call.ID,
			Name: call.Function.Name, Arguments: call.Function.Arguments,
		})
		return
	}
	fmt.Fprintf(r.stderr, "→ %s: %s\n", call.Function.Name, toolCallDisplay(call))
}

// reportToolResult reports a finished tool call. The JSONL result
// is capped (see headlessMaxToolResultChars); text mode prints a
// one-line completion marker.
func (r *headlessRun) reportToolResult(call openai.ToolCall, result string) {
	if r.opts.format == "json" {
		truncated := false
		if n := len([]rune(result)); n > headlessMaxToolResultChars {
			result = string([]rune(result)[:headlessMaxToolResultChars]) + "…[truncated]"
			truncated = true
		}
		r.writeJSONLocked(headlessToolResultEvent{
			Type: "tool_result", ID: call.ID,
			Name: call.Function.Name, Result: result, Truncated: truncated,
		})
		return
	}
	if strings.HasPrefix(result, "error: ") {
		fmt.Fprintf(r.stderr, "✗ %s: %s\n", call.Function.Name, truncateRunes(firstLine(strings.TrimPrefix(result, "error: ")), 120))
		return
	}
	fmt.Fprintf(r.stderr, "✓ %s\n", call.Function.Name)
}

// reportUsage reports the turn's accumulated output tokens.
func (r *headlessRun) reportUsage(tokens float64) {
	if tokens <= 0 || r.opts.format != "json" {
		return
	}
	r.writeJSONLocked(headlessUsageEvent{Type: "usage", OutputTokens: int64(tokens)})
}

// reportCompacted reports a compaction checkpoint.
func (r *headlessRun) reportCompacted(ev agentEvent) {
	if ev.compacted <= 0 {
		return
	}
	if r.opts.format == "json" {
		r.writeJSONLocked(headlessCompactedEvent{Type: "compacted", Dropped: ev.compacted})
		return
	}
	fmt.Fprintln(r.stderr, compactNotice(ev.compacted))
}

// reportRetry reports a retried request.
func (r *headlessRun) reportRetry(ev agentEvent) {
	if r.opts.format == "json" {
		r.writeJSONLocked(headlessRetryEvent{Type: "retry", Attempt: ev.retryAttempt, RetryAt: ev.retryAt})
		return
	}
	secs := (ev.retryAt - time.Now().UnixMilli() + 999) / 1000
	if secs < 0 {
		secs = 0
	}
	if ev.retryPatient {
		fmt.Fprintf(r.stderr, "Waiting for llama.cpp — retrying in %ds (attempt %d)…\n", secs, ev.retryAttempt)
		return
	}
	fmt.Fprintf(r.stderr, "Retrying in %ds (attempt %d)…\n", secs, ev.retryAttempt)
}

// truncateRunes cuts s to at most n runes, appending "…" when cut.
func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
