package tui

// Phase B: the agent tools — task, question, todowrite, skill.
//
// These four tools are ported from opencode (packages/core/src/
// tool/plugin/subagent.ts, question.ts, todo.ts + tool/todowrite.txt,
// skill.ts) and registered here in init(), so no other file changes
// when a tool is added: the loop dispatches them through
// lookupRegisteredTool (tools.go) and agentToolsForMode lists them
// per mode (see the integration note at the end of this file).
//
// task (opencode "subagent"): spawns a subagent that works with
// read/shell and returns its final answer as text. Opencode's runs
// in the background and reports back later; gopencode's runs
// synchronously inside the call and returns the final text wrapped
// in opencode's <background-result kind="subagent"> report, so the
// parent model sees the completion the same way — there is no
// background-session machinery yet, so no sessionID follow-ups and
// no model override either. Depth is capped at 1 (opencode's
// default experimental.subagent_depth): a subagent cannot spawn
// its own subagent.
//
// question (opencode "question"): asks the user with options and
// waits. Opencode's form supports multiple questions and
// multi-select; gopencode's dock form (question.go) asks the
// questions one at a time and supports multi-select
// (multiple: true — checkboxes, space/digits toggle, Enter
// submits the checked set). The bridge to the TUI is a
// questionGate, modelled on the permissionGate: the handler
// blocks on it, a tea.Cmd waits for the ask, Update opens the
// form, and the user's choice comes back on the ask's reply
// channel. A headless turn (gopencode run) has no form to open,
// so its executor is marked headless and the handler fails the
// call at once with feedback instead of blocking.
//
// todowrite (opencode "todo" + todowrite.txt): keeps the session's
// todo list. It renders in the transcript as a "# Todos" block
// after each completed call (tooloutput.go, ocd's TodoWrite) and
// persists with the session (persist.go); the package-level map
// keyed by session id (e.session) is the handler's live copy.
//
// skill (opencode "skill"): loads a skill's SKILL.md by id, or
// lists the installed skills (id, description, source) when
// called without an id — the model lists skills through this
// tool, never through the shell.
// Opencode discovers skills from .opencode/skills (project) and
// ~/.config/opencode/skills (global); gopencode looks in
// .gopencode/skills and ~/.gopencode/skills. Opencode also
// serves a skill's extra files and checks a per-skill approval
// policy; gopencode returns the SKILL.md body and asks permission
// through the normal gate instead.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/image"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

func init() {
	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "task",
			Description: "Spawns a subagent to work on the specified task. " +
				"The subagent runs with the read and shell tools and returns its final answer as text when it is done. " +
				"When it finishes, its answer comes back as a <background-result kind=\"subagent\"> report, so the parent can continue with it in mind. " +
				"Subagents cannot spawn their own subagents (depth limit 1). " +
				"New subagents start with fresh context, so include all relevant context and instructions in the prompt. " +
				"Only the \"general\" agent exists in gopencode. " +
				"Pass image file paths in \"images\" (relative to the working directory) when the subagent needs to look at an image: " +
				"they are normalized like attached images and sent with the subagent's first message as image parts.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"description": map[string]any{
						"type":        "string",
						"description": "A short 3-5 word label for the task, displayed to the user.",
					},
					"prompt": map[string]any{
						"type":        "string",
						"description": "The task for the subagent to perform.",
					},
					"agent": map[string]any{
						"type":        "string",
						"description": "The type of specialized agent to use for this task. Only \"general\" exists in gopencode; omit it or pass \"general\".",
					},
					"images": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Optional image file paths (relative to the working directory, e.g. [\"docs/shot.png\"]) for the subagent to look at. Each is sent with the subagent's first message as an image part.",
					},
				},
				"required": []string{"description", "prompt"},
			},
			Strict: boolPtr(false),
		},
	}, false, textHandler(handleTask))

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "question",
			Description: "Use this tool when you need to ask the user questions during execution. This allows you to:\n" +
				"1. Gather user preferences or requirements\n" +
				"2. Clarify ambiguous instructions\n" +
				"3. Get decisions on implementation choices as you work\n" +
				"4. Offer choices to the user about what direction to take.\n\n" +
				"Usage notes:\n" +
				"- A \"Type your own answer\" option is added automatically; don't include a separate option for free form answers\n" +
				"- Set `multiple: true` to allow selecting more than one option\n" +
				"- If you recommend a specific option, make that the first option in the list and add \"(Recommended)\" at the end of the label",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"questions": map[string]any{
						"type":        "array",
						"description": "Questions to ask (asked one at a time, in order).",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"question": map[string]any{
									"type":        "string",
									"description": "The question to ask the user.",
								},
								"header": map[string]any{
									"type":        "string",
									"description": "Short title shown above the question.",
								},
								"options": map[string]any{
									"type":        "array",
									"description": "Options the user can choose from.",
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"label": map[string]any{
												"type":        "string",
												"description": "The option label.",
											},
											"description": map[string]any{
												"type":        "string",
												"description": "Longer explanation of the option, shown below the label.",
											},
										},
										"required": []string{"label"},
									},
								},
								"multiple": map[string]any{
									"type":        "boolean",
									"description": "Allow selecting more than one option.",
								},
							},
							"required": []string{"question", "options"},
						},
					},
				},
				"required": []string{"questions"},
			},
			Strict: boolPtr(false),
		},
	}, true, textHandler(handleQuestion))

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "todowrite",
			Description: "Create and update a todo list for the current session. The user sees it as your working plan.\n\n" +
				"Use it proactively when a task has 3 or more distinct steps, or when the user gives several tasks or asks for a todo list. Skip it for a single simple task or a purely conversational request. When in doubt, use it.\n\n" +
				"- Send the full list on every call; it replaces the previous one.\n" +
				"- Mark items `in_progress` when you start them and `completed` as soon as they're actually done.\n" +
				"- Only call it when the list changes.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"todos": map[string]any{
						"type":        "array",
						"description": "The updated todo list.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"content": map[string]any{
									"type":        "string",
									"description": "Brief description of the task.",
								},
								"status": map[string]any{
									"type":        "string",
									"description": "Current status of the task: pending, in_progress, completed, cancelled.",
									"enum":        []string{"pending", "in_progress", "completed", "cancelled"},
								},
							},
							"required": []string{"content", "status"},
						},
					},
				},
				"required": []string{"todos"},
			},
			Strict: boolPtr(false),
		},
	}, true, textHandler(handleTodoWrite))

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "skill",
			Description: "List the installed skills, or load one skill's instructions and resources into the current conversation when the task at hand matches its description.\n\n" +
				"Call this tool with no id (or an empty id) to list the installed skills, with each skill's id, description and source — use this whenever the user asks what skills are available, instead of the shell: never list skills by running shell commands or reading the skills directories yourself.\n\n" +
				"Available skills are also listed in the system prompt with their descriptions; call this tool with an id when the task matches one of them. A skill's catalog line may show an argument hint (e.g. [lite|full|ultra|off]): use the skill's slash command with that argument to set a level; this tool itself takes only the id.\n\n" +
				"The skill ID must match an available skill or a skill explicitly referenced by the user.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "The ID of an available skill or a skill explicitly referenced by the user. Omit it (or pass an empty string) to list the installed skills instead of loading one.",
					},
				},
			},
			Strict: boolPtr(false),
		},
	}, true, textHandler(handleSkill))
}

// --- task (subagent) -------------------------------------------------------
//
// Depth (opencode session/subagent-depth.ts): opencode's default is
// experimental.subagent_depth = 1 — a top-level session may spawn
// one generation of subagents, but a subagent may not spawn its
// own. gopencode keeps the same limit (maxSubagentDepth) and
// counts it per executor: the turn's executor is depth 0, the
// subagent's executor is depth 1, and a task call at depth 1
// fails with the same message opencode gives ("Subagent depth
// limit reached (1)..."). The depth lives in a registry keyed by
// executor pointer (the executor struct itself lives in tools.go,
// which this phase does not touch); entries are removed when the
// subagent's loop returns, so a finished turn leaves nothing
// behind.
//
// Background result (opencode session/background-result.ts +
// subagent-completion.ts): when a subagent finishes, opencode
// delivers its final text to the parent as a synthetic user
// message, <background-result kind="subagent"
// sessionID="<child>" state="<completed|error|cancelled>"
// description="<label>">\n<body>\n</background-result>. gopencode's
// task is still synchronous, so the report IS the tool result:
// runAgentLoop already feeds every tool result back to the model
// as a tool message, which is the delivery path for now. When
// subagents go async, agent.go must instead append
// backgroundResultMessage(...) as a user message to the parent
// loop's history and let the loop continue — see the wiring note
// at the end of this file.

// maxSubagentDepth is opencode's default experimental.subagent_depth.
const maxSubagentDepth = 1

// subagentDepthRegistry tracks the nesting depth of each executor
// (0 = the turn's own executor, 1 = a subagent's). The turn's
// executor is never registered, which reads as depth 0.
var subagentDepthRegistry = struct {
	sync.Mutex
	depth map[*realToolExecutor]int
}{depth: map[*realToolExecutor]int{}}

func executorSubagentDepth(e *realToolExecutor) int {
	subagentDepthRegistry.Lock()
	defer subagentDepthRegistry.Unlock()
	return subagentDepthRegistry.depth[e]
}

func setExecutorSubagentDepth(e *realToolExecutor, depth int) {
	subagentDepthRegistry.Lock()
	defer subagentDepthRegistry.Unlock()
	subagentDepthRegistry.depth[e] = depth
}

func clearExecutorSubagentDepth(e *realToolExecutor) {
	subagentDepthRegistry.Lock()
	defer subagentDepthRegistry.Unlock()
	delete(subagentDepthRegistry.depth, e)
}

// newSubagentSessionID mints the child session id carried in the
// <background-result> report (opencode's child session id).
func newSubagentSessionID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "subagent-" + hex.EncodeToString(b[:])
}

// renderBackgroundResult renders opencode's <background-result>
// report (session/background-result.ts): the attributes on the
// opening tag, the body between the tags. Attribute values are
// quoted; a quote or & inside one is escaped so the tag stays
// well-formed.
func renderBackgroundResult(kind, sessionID, state, description, body string) string {
	esc := strings.NewReplacer("&", "&amp;", `"`, "&quot;")
	attrs := fmt.Sprintf(`kind="%s" sessionID="%s" state="%s" description="%s"`,
		esc.Replace(kind), esc.Replace(sessionID), esc.Replace(state), esc.Replace(description))
	return "<background-result " + attrs + ">\n" + body + "\n</background-result>"
}

// subagentBackgroundResult is the completion report of one
// finished task subagent: kind "subagent", state "completed",
// the child's session id and the description the parent gave it.
func subagentBackgroundResult(childSessionID, description, body string) string {
	return renderBackgroundResult("subagent", childSessionID, "completed", description, body)
}

// backgroundResultMessage wraps a finished subagent's report as
// the user message opencode delivers to the parent loop
// (sessions.synthetic in subagent-completion.ts). This is the
// hook the async subagent work will use: agent.go appends the
// returned message to the parent loop's history and the loop
// continues, instead of the report travelling as a tool result
// (which is what the synchronous task does today).
func backgroundResultMessage(childSessionID, description, body, state string) openai.Message {
	return openai.Message{
		Role:    "user",
		Content: renderBackgroundResult("subagent", childSessionID, state, description, body),
	}
}

// subagentSystemPrompt is the system prompt of a task subagent:
// opencode's child preamble ("You are a subagent spawned by another
// session.") plus the normal agent prompt (harness, tools, model,
// environment), so the subagent knows its tools and its working
// directory. The subagent runs in the parent's mode — task is
// build-only, so that is always "build" — and inherits the parent
// turn's provider (e.client/e.model).
func subagentSystemPrompt(e *realToolExecutor) string {
	return "You are a subagent spawned by another session. " +
		"You work on one focused task and return your final answer as text when you are done. " +
		"There is no user in this session: do not ask questions and do not ask for clarification — work with what you were given.\n\n" +
		agentSystemPrompt("build", agentPromptInfo{
			ModelName:  e.model,
			ProviderID: "parent turn's provider",
			ModelID:    e.model,
			Workdir:    e.workdir,
		})
}

// handleTask runs a subagent synchronously and returns its final
// answer as a <background-result> report (see the section note
// above). The subagent gets its own executor (its own shell, its
// own permission asks through the same gate, depth 1) and the
// parent turn's client and model; without a client (tests that
// drive the executor directly, or a turn with no provider) it
// fails with a clear error instead of hanging. A nested task call
// from inside the subagent fails at the depth limit, before
// permission or the client check — like opencode, which checks
// the depth first.
func handleTask(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Description string   `json:"description"`
		Prompt      string   `json:"prompt"`
		Agent       string   `json:"agent"`
		Images      []string `json:"images"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("task: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.Description) == "" {
		return "", fmt.Errorf("task: missing \"description\"")
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return "", fmt.Errorf("task: missing \"prompt\"")
	}
	agent := in.Agent
	if agent == "" {
		agent = "general"
	}
	if agent != "general" {
		return "", fmt.Errorf("task: unknown agent %q (available agents: general)", agent)
	}
	// Subagents disabled (settings.json "subagents": "off"): the
	// task tool is not declared to the model, and a direct call
	// fails here with a clear error instead of running.
	if subagentsDisabled {
		return "", fmt.Errorf("task: subagents disabled (the \"Subagents\" setting is off — the main model does all the work; turn it back on in /settings to allow subagents)")
	}
	if depth := executorSubagentDepth(e); depth >= maxSubagentDepth {
		return "", fmt.Errorf("task: subagent depth limit reached (%d). A subagent cannot spawn its own subagent; increase the subagent depth limit to allow nested subagents.", maxSubagentDepth)
	}
	if err := e.checkPermission(ctx, "task", in.Description); err != nil {
		return "", err
	}
	if e.client == nil {
		return "", fmt.Errorf("task: no provider client is configured for this turn, so the subagent has no model to run on")
	}
	sub := newRealToolExecutor(e.workdir, e.ask)
	// A subagent of a headless turn is headless too: its
	// question call gets the same immediate feedback instead
	// of hanging the run (handleQuestion).
	sub.headless = e.headless
	setExecutorSubagentDepth(sub, executorSubagentDepth(e)+1)
	defer clearExecutorSubagentDepth(sub)
	// A subagent changes files in the same project, so its
	// writes land in the parent turn's checkpoint (rewind.go):
	// the same tracker, protected by its own mutex.
	sub.rewind = e.rewind
	childSessionID := newSubagentSessionID()
	sub.setSession(childSessionID)
	// The subagent gets its own transport for its own session
	// id when the turn provided the hook: per-session shaping
	// (llama.cpp id_slot) then derives a distinct slot, so the
	// subagent does not evict the parent session's KV cache on
	// a multi-slot server. Without the hook (tests) it shares
	// the parent's client, as before.
	subClient := e.client
	if e.clientForSession != nil {
		subClient = e.clientForSession(childSessionID)
	}
	sub.setClient(subClient, e.model)
	sub.setContextWindow(e.contextWindow)
	sub.setLlamaCpp(e.llamaCpp)
	sub.setTokenCounter(e.countTokens)
	sub.searchModule = e.searchModule
	sub.searchProviders = e.searchProviders
	sub.searchConfigDir = e.searchConfigDir
	sub.clientForSession = e.clientForSession
	// A subagent's background jobs belong to the parent turn:
	// same registry, same session for the completion notice.
	sub.bg = e.backgroundRegistry()
	sub.bgSession = e.bgSessionID()
	var final string
	var loopErr error
	// Images for the subagent (a gopencode extension: opencode's
	// task sends text only — packages/core/src/tool/plugin/
	// subagent.ts sessions.prompt({text}) — so the parent model
	// cannot hand an image to a subagent there). Each path is
	// resolved against the working directory and normalized
	// like an attached image; a path that cannot be read or
	// normalized fails the call before the subagent starts.
	first := openai.Message{Role: "user", Content: in.Prompt}
	if len(in.Images) > 0 {
		parts := []openai.ContentPart{openai.TextPart(in.Prompt)}
		for _, p := range in.Images {
			full := p
			if !filepath.IsAbs(full) {
				full = filepath.Join(e.workdir, p)
			}
			img, err := image.LoadFile(full)
			if err != nil {
				return "", fmt.Errorf("task: could not attach image %q: %w", p, err)
			}
			parts = append(parts, openai.TextPart("Attached file: "+full))
			parts = append(parts, openai.ImagePart(img.DataURL()))
		}
		first = openai.Message{Role: "user", Parts: parts}
	}
	var loopOpts []agentLoopOption
	if e.countTokens != nil {
		loopOpts = append(loopOpts, withTokenCounter(e.countTokens))
	}
	runAgentLoop(ctx, subClient, e.model, e.contextWindow, e.llamaCpp, "build", []string{subagentSystemPrompt(e)}, loadMaxSteps(),
		[]openai.Message{first},
		sub, func(ev agentEvent) {
			switch ev.kind {
			case "done":
				final = ev.text
			case "error":
				loopErr = ev.err
			case "cancelled":
				loopErr = fmt.Errorf("task: subagent was cancelled")
			}
		}, loopOpts...)
	if loopErr != nil {
		return "", loopErr
	}
	return subagentBackgroundResult(childSessionID, in.Description, final), nil
}

// --- question --------------------------------------------------------------

// questionAnswer is one answered (or dismissed) tool question. A
// multi-select answer carries the selected labels joined with
// ", " (opencode's format for the picks).
type questionAnswer struct {
	answer    string
	dismissed bool
}

// questionAsk is one question waiting for the user. The handler
// sends it to the gate and blocks on reply; the TUI opens the
// question dock panel for it and the user's choice comes back.
type questionAsk struct {
	header   string
	question string
	options  []questionOption
	multiple bool
	reply    chan questionAnswer // buffered (1): the answer, or nothing when abandoned
}

// questionGate is the per-session bridge between the agent loop
// goroutine and the TUI, modelled on the permissionGate: the
// handler asks through it, a tea.Cmd (waitQuestionCmd) waits on
// it, Update opens the panel for each ask. done is closed when the
// turn ends so a waiting command exits instead of leaking a
// goroutine per turn. askCh is buffered (4) so a second question
// of the same tool call (asked right after the first is answered)
// never blocks the handler while the TUI re-arms its wait.
type questionGate struct {
	askCh chan *questionAsk
	done  chan struct{}
	once  sync.Once
}

func newQuestionGate() *questionGate {
	return &questionGate{
		askCh: make(chan *questionAsk, 4),
		done:  make(chan struct{}),
	}
}

// close ends the gate: pending waits exit, and further asks fail
// fast instead of hanging the loop.
func (g *questionGate) close() {
	g.once.Do(func() { close(g.done) })
}

// errQuestionGateClosed is the ask error when the turn ended while
// a question was waiting for the user.
var errQuestionGateClosed = fmt.Errorf("question closed (turn ended)")

// errQuestionHeadless is the question error in a headless
// `gopencode run` turn: there is no interactive user to answer,
// so the call fails at once — opencode's cancel-with-message for
// a non-interactive client — and the loop feeds it back to the
// model as a tool error, so the turn continues without asking
// instead of hanging on a gate nobody consumes until the run
// timeout.
var errQuestionHeadless = fmt.Errorf("question: no interactive user is available in headless mode; proceed without asking")

// ask sends one question and blocks until the user answers, the
// turn's context is cancelled, or the gate closes. A closed gate
// fails fast (checked first, so no ask is ever enqueued for a
// turn that already ended).
func (g *questionGate) ask(ctx context.Context, header, question string, options []questionOption, multiple bool) (questionAnswer, error) {
	select {
	case <-g.done:
		return questionAnswer{}, errQuestionGateClosed
	default:
	}
	ask := &questionAsk{
		header:   header,
		question: question,
		options:  options,
		multiple: multiple,
		reply:    make(chan questionAnswer, 1),
	}
	select {
	case g.askCh <- ask:
	case <-ctx.Done():
		return questionAnswer{}, ctx.Err()
	case <-g.done:
		return questionAnswer{}, errQuestionGateClosed
	}
	select {
	case ans := <-ask.reply:
		return ans, nil
	case <-ctx.Done():
		return questionAnswer{}, ctx.Err()
	case <-g.done:
		return questionAnswer{}, errQuestionGateClosed
	}
}

// questionAskMsg carries one pending tool question into Update.
type questionAskMsg struct {
	ask       *questionAsk
	sessionID string
}

// questionGateDoneMsg reports that a turn's question gate closed
// or its wait timed out (the waiting command exits; Update ignores
// it).
type questionGateDoneMsg struct{}

// waitQuestionBudget is how long a question wait lives: the ask
// follows the toolCall event within milliseconds (the handler only
// parses JSON first), and a follow-up question of the same call
// follows the previous answer just as fast, so a wait that hears
// nothing in this long has nothing to wait for.
const waitQuestionBudget = 30 * time.Second

// waitQuestionCmd waits for the next tool question of a session,
// or for the gate to close. The handler creates the gate just
// after the loop emits the toolCall event, so the wait polls the
// registry briefly for it first. Update re-arms it after handling
// an ask (and after a form closes, for the next question of the
// same call).
func waitQuestionCmd(sessionID string) tea.Cmd {
	return func() tea.Msg {
		deadline := time.Now().Add(waitQuestionBudget)
		for {
			if g := questionGateGet(sessionID); g != nil {
				select {
				case ask := <-g.askCh:
					return questionAskMsg{ask: ask, sessionID: sessionID}
				case <-g.done:
					return questionGateDoneMsg{}
				case <-time.After(time.Until(deadline)):
					return questionGateDoneMsg{}
				}
			}
			if time.Now().After(deadline) {
				return questionGateDoneMsg{}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// questionGateRegistry holds one gate per session, created lazily
// by the first question handler of a turn and closed when the turn
// ends (model.go, on the terminal agent event).
var questionGateRegistry = struct {
	sync.Mutex
	gates map[string]*questionGate
}{gates: map[string]*questionGate{}}

// questionGateFor returns the session's gate, creating it when
// this is the first question of the turn.
func questionGateFor(sessionID string) *questionGate {
	questionGateRegistry.Lock()
	defer questionGateRegistry.Unlock()
	g, ok := questionGateRegistry.gates[sessionID]
	if !ok {
		g = newQuestionGate()
		questionGateRegistry.gates[sessionID] = g
	}
	return g
}

// questionGateGet returns the session's gate, or nil when no
// question has been asked in this session's turn yet.
func questionGateGet(sessionID string) *questionGate {
	questionGateRegistry.Lock()
	defer questionGateRegistry.Unlock()
	return questionGateRegistry.gates[sessionID]
}

// closeQuestionGate closes a turn's question gate (once) and
// forgets it, so the wait command exits and later asks fail fast.
func closeQuestionGate(sessionID string) {
	questionGateRegistry.Lock()
	g, ok := questionGateRegistry.gates[sessionID]
	delete(questionGateRegistry.gates, sessionID)
	questionGateRegistry.Unlock()
	if ok && g != nil {
		g.close()
	}
}

// pendingQuestionAsks is the tool ask behind the form currently
// open on screen, per session: Update records it when it opens
// the form for a questionAskMsg, and deliverQuestionOutcome sends
// the form's outcome back to it when the form closes.
var pendingQuestionAsks = struct {
	sync.Mutex
	bySession map[string]*questionAsk
}{bySession: map[string]*questionAsk{}}

// openToolQuestion records the ask behind the form Update is about
// to open for this session.
func openToolQuestion(sessionID string, ask *questionAsk) {
	pendingQuestionAsks.Lock()
	defer pendingQuestionAsks.Unlock()
	pendingQuestionAsks.bySession[sessionID] = ask
}

// deliverQuestionOutcome sends the just-closed form's outcome to
// the pending tool ask, if the form was opened for one (a demo
// question has no pending ask and is a no-op). It reports whether
// it delivered, so Update knows to re-arm the question wait for a
// follow-up question of the same tool call. The form must already
// be closed (m.question == nil) and m.questOutcome set when this
// is called.
func (m *Model) deliverQuestionOutcome() bool {
	if m.question != nil {
		return false
	}
	pendingQuestionAsks.Lock()
	ask := pendingQuestionAsks.bySession[m.cur().id]
	delete(pendingQuestionAsks.bySession, m.cur().id)
	pendingQuestionAsks.Unlock()
	if ask == nil {
		return false
	}
	ans := questionAnswer{answer: m.questOutcome, dismissed: m.questOutcome == "dismissed"}
	select {
	case ask.reply <- ans:
	default:
		// Nobody is waiting any more (turn cancelled): the
		// answer is dropped, the transcript line still shows.
	}
	return true
}

// questionInput is one question of the tool's questions array.
type questionInput struct {
	Question string `json:"question"`
	Header   string `json:"header"`
	Options  []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"options"`
	Multiple bool `json:"multiple"`
}

// formatQuestionAnswers renders the answers the way opencode's
// toModelContent does, so the model sees what the user picked and
// can continue with it in mind.
func formatQuestionAnswers(questions []questionInput, answers []string) string {
	var parts []string
	for i, q := range questions {
		ans := "Unanswered"
		if i < len(answers) && answers[i] != "" {
			ans = answers[i]
		}
		parts = append(parts, fmt.Sprintf("%q=%q", q.Question, ans))
	}
	return "User has answered your questions: " + strings.Join(parts, ", ") + ". You can now continue with the user's answers in mind."
}

// handleQuestion asks the questions one at a time through the
// session's question gate and returns opencode's formatted answers.
// Asking the user needs no permission (the question IS the
// interaction with the user — opencode asserts permission for it,
// but its interactive sessions auto-allow it; gating the question
// behind a permission panel would ask permission to ask). A
// dismissed question ends the tool with an error, like opencode's
// CancelledError, so the model sees the refusal and can react. A
// headless turn (gopencode run) has no user at all: the call
// fails at once with errQuestionHeadless, before any gate exists,
// so it can never block the run.
func handleQuestion(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	if e.headless {
		return "", errQuestionHeadless
	}
	var in struct {
		Questions []questionInput `json:"questions"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("question: could not parse arguments: %w", err)
	}
	if len(in.Questions) == 0 {
		return "", fmt.Errorf("question: missing \"questions\" (at least one question is required)")
	}
	gate := questionGateFor(e.session)
	var answers []string
	for _, q := range in.Questions {
		if strings.TrimSpace(q.Question) == "" {
			return "", fmt.Errorf("question: a question is missing its \"question\" text")
		}
		if len(q.Options) == 0 {
			return "", fmt.Errorf("question: %q has no \"options\"", firstLine(q.Question))
		}
		var options []questionOption
		for _, o := range q.Options {
			if strings.TrimSpace(o.Label) == "" {
				return "", fmt.Errorf("question: an option of %q is missing its \"label\"", firstLine(q.Question))
			}
			options = append(options, questionOption{label: o.Label, desc: o.Description})
		}
		header := q.Header
		if header == "" {
			header = "Question"
		}
		ans, err := gate.ask(ctx, header, q.Question, options, q.Multiple)
		if err != nil {
			return "", err
		}
		if ans.dismissed {
			return "", fmt.Errorf("question: the user dismissed this question")
		}
		answers = append(answers, ans.answer)
	}
	return formatQuestionAnswers(in.Questions, answers), nil
}

// --- todowrite -------------------------------------------------------------

// todoItem is one entry of a session's todo list (opencode's
// TodoTool.Info: content + status).
type todoItem struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

var validTodoStatus = map[string]bool{
	"pending":     true,
	"in_progress": true,
	"completed":   true,
	"cancelled":   true,
}

// todoStore is the per-session todo lists, the handler's live
// copy. The durable copy rides on the session row (persist.go);
// loading a session seeds this map from it, and each completed
// todowrite updates both.
var todoStore = struct {
	sync.Mutex
	bySession map[string][]todoItem
}{bySession: map[string][]todoItem{}}

// summarizeTodos is opencode's TodoTool.summarize: counts per
// status plus the in-progress items.
func summarizeTodos(todos []todoItem) string {
	if len(todos) == 0 {
		return "Todos cleared"
	}
	count := func(status string) int {
		n := 0
		for _, t := range todos {
			if t.Status == status {
				n++
			}
		}
		return n
	}
	counts := []string{fmt.Sprintf("%d/%d completed", count("completed"), len(todos))}
	for _, status := range []string{"in_progress", "pending", "cancelled"} {
		if n := count(status); n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", n, strings.ReplaceAll(status, "_", " ")))
		}
	}
	out := "Todos updated: " + strings.Join(counts, ", ")
	var active []string
	for _, t := range todos {
		if t.Status == "in_progress" {
			active = append(active, fmt.Sprintf("%q", t.Content))
		}
	}
	if len(active) > 0 {
		out += ". In progress: " + strings.Join(active, ", ")
	}
	return out
}

// handleTodoWrite replaces the session's todo list with the one
// the model sends (opencode: "Send the full list on every call;
// it replaces the previous one") and returns the summary. Opencode
// asserts permission for todowrite (action "todowrite", resources
// ["*"]), so this does too — in ask mode the panel offers once /
// reject (there is no "always" pattern for it, as for every other
// non-read/shell action).
func handleTodoWrite(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Todos []todoItem `json:"todos"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("todowrite: could not parse arguments: %w", err)
	}
	if in.Todos == nil {
		return "", fmt.Errorf("todowrite: missing \"todos\"")
	}
	for _, t := range in.Todos {
		if strings.TrimSpace(t.Content) == "" {
			return "", fmt.Errorf("todowrite: a todo is missing its \"content\"")
		}
		if !validTodoStatus[t.Status] {
			return "", fmt.Errorf("todowrite: invalid status %q for %q (want pending, in_progress, completed or cancelled)", t.Status, firstLine(t.Content))
		}
	}
	if err := e.checkPermission(ctx, "todowrite", "*"); err != nil {
		return "", err
	}
	todoStore.Lock()
	todoStore.bySession[e.session] = append([]todoItem(nil), in.Todos...)
	todoStore.Unlock()
	return summarizeTodos(in.Todos), nil
}

// todosForSession returns a copy of a session's todo list.
func todosForSession(sessionID string) []todoItem {
	todoStore.Lock()
	defer todoStore.Unlock()
	return append([]todoItem(nil), todoStore.bySession[sessionID]...)
}

// setTodosForSession replaces a session's live todo list (a
// session loaded from the store seeds the handler's copy).
func setTodosForSession(sessionID string, todos []todoItem) {
	todoStore.Lock()
	defer todoStore.Unlock()
	if todos == nil {
		delete(todoStore.bySession, sessionID)
		return
	}
	todoStore.bySession[sessionID] = append([]todoItem(nil), todos...)
}

// todoMarker is opencode's todoMarker (util/todo.ts, ocd
// util/todo.rs): the status checkbox of one item.
func todoMarker(status string) string {
	switch status {
	case "completed":
		return "[✓]"
	case "in_progress":
		return "[•]"
	case "cancelled":
		return "[-]"
	default:
		return "[ ]"
	}
}

// parseTodoArgs reads the todo list out of a todowrite call's
// arguments (opencode's parseTodos): items with empty content are
// dropped and an unknown status reads as pending. ok is false
// when the arguments carry no todos array at all (a call cut
// mid-stream), so the caller can leave the list untouched.
func parseTodoArgs(args string) (todos []todoItem, ok bool) {
	var in struct {
		Todos []todoItem `json:"todos"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil || in.Todos == nil {
		return nil, false
	}
	todos = []todoItem{}
	for _, t := range in.Todos {
		if t.Content == "" {
			continue
		}
		if !validTodoStatus[t.Status] {
			t.Status = "pending"
		}
		todos = append(todos, t)
	}
	return todos, true
}

// todoWriteSucceeded reports whether a todowrite result is the
// handler's success summary (summarizeTodos) rather than an
// error, a decline or an interruption.
func todoWriteSucceeded(result string) bool {
	return result == "Todos cleared" || strings.HasPrefix(result, "Todos updated:")
}

// --- skill -----------------------------------------------------------------

// skillDirectories are where skills are discovered: the
// project's .gopencode/skills and the global ~/.gopencode/skills
// (opencode uses .opencode/skills and ~/.config/opencode/skills).
// Only gopencode's own skills count — skills from other CLIs
// (Claude Code's ~/.claude/skills, ~/.claude/plugins/*/skills/*)
// are deliberately NOT discovered: the user found listing them,
// plus their mismatch warnings, annoying. Precedence is the order
// returned: project > global.
func skillDirectories(workdir string) []string {
	dirs := []string{filepath.Join(workdir, ".gopencode", "skills")}
	if d := configDir(); d != "" {
		dirs = append(dirs, filepath.Join(d, "skills"))
	}
	return dirs
}

// listSkills returns the ids of the skills installed in either
// directory (a skill is a directory containing SKILL.md), sorted,
// de-duplicated (the project one wins on a name clash). It is the
// id-only view of listSkillsInfo (skills.go), which also carries
// the name, description and source.
func listSkills(workdir string) []string {
	infos := listSkillsInfo(workdir)
	out := make([]string, 0, len(infos))
	for _, info := range infos {
		out = append(out, info.ID)
	}
	return out
}

// findSkill returns the directory of a skill by id, or "" when it
// does not exist. The id must be a plain directory name: anything
// with a separator or ".." is rejected, so a model cannot walk out
// of the skills directories. A directory whose frontmatter name
// does not match its name is ignored (skills.go, the spec's rule).
func findSkill(workdir, id string) string {
	if id == "" || id != filepath.Base(id) || strings.Contains(id, "..") {
		return ""
	}
	for _, dir := range skillDirectories(workdir) {
		cand := filepath.Join(dir, id)
		if _, ok, _ := skillDirInfo(cand, skillSourceForDir(workdir, cand)); ok {
			return cand
		}
	}
	return ""
}

// handleSkill loads a skill's SKILL.md by id and returns its
// content to the model (opencode's Skill.prepare returns the
// directory and the prepared content). Called without an id (or
// with an empty one) it instead lists the installed skills —
// id, description and source per skill, via skillsListText
// (skills.go), the same rendering /skills shows — so the model
// can answer "what skills do you have" without reaching for
// the shell. The list goes through the same permission gate as
// a load (resource "list"), and a load keeps its gate on the
// skill id. The frontmatter is stripped
// (skills.go): the model gets the instructions only, plus the list
// of references/ files with one line each, so it can read the one
// that matters with the read tool. A missing skill is an error
// that lists the available ones, so the model can pick a real id.
// Opencode asserts permission for skill (through the skill's
// approval policy), so this asks through the normal gate too.
func handleSkill(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("skill: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.ID) == "" {
		if err := e.checkPermission(ctx, "skill", "list"); err != nil {
			return "", err
		}
		return skillsListText(e.workdir), nil
	}
	dir := findSkill(e.workdir, in.ID)
	if dir == "" {
		available := listSkills(e.workdir)
		if len(available) == 0 {
			return "", fmt.Errorf("skill: no skill named %q found (no skills installed yet; looked in %s)", in.ID, strings.Join(skillDirectories(e.workdir), " and "))
		}
		return "", fmt.Errorf("skill: no skill named %q found (available skills: %s)", in.ID, strings.Join(available, ", "))
	}
	if err := e.checkPermission(ctx, "skill", in.ID); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return "", fmt.Errorf("skill: could not read %q: %w", in.ID, err)
	}
	fm, body := parseSkillFrontmatter(string(raw))
	info := skillInfo{
		ID:           in.ID,
		Name:         fm.Name,
		Description:  fm.Description,
		Source:       skillSourceForDir(e.workdir, dir),
		Dir:          dir,
		ArgumentHint: fm.ArgumentHint,
		AllowedTools: fm.AllowedTools,
	}
	if info.Name == "" {
		info.Name = in.ID
	}
	// allowed-tools (phase 3): from this call on, the turn may
	// only use the mapped tools. Unknown names are reported in
	// the result, not failed. Without allowed-tools there is no
	// restriction (the ponytail case).
	if len(fm.AllowedTools) > 0 {
		allowed, display, unknown := mapAllowedTools(fm.AllowedTools)
		info.UnknownAllowed = unknown
		e.setSkillAllowance(in.ID, allowed, display)
	}
	return renderSkillResult(info, body), nil
}

// --- integration note ------------------------------------------------------
//
// registerTool only adds the declaration + handler to the registry
// (tools.go). The loop's request and the prompt's # Tools section
// read agentToolsForMode (tools.go / agent.go), which appends
// registeredToolsForMode(mode) — so the model is told these four
// tools exist, in build mode and (question, todowrite, skill) in
// plan mode too. The dispatch side already works: Execute falls
// through to lookupRegisteredTool, and the tests below drive these
// tools through it.
//
// WIRING NOTE — <background-result> when subagents go async
// (agent.go, NOT this file): today task is synchronous, so the
// report travels as the tool result and runAgentLoop feeds it back
// to the model as a tool message — no agent.go change is needed
// for that. When the async step lands, the subagent must instead
// return immediately (opencode's subagent tool returns
// {sessionID, status:"running"} at once) and, on completion,
// agent.go must deliver the report by appending
// backgroundResultMessage(childSessionID, description, body,
// state) as a USER message to the parent loop's history — in
// runAgentLoop, next to where tool results are appended as tool
// messages (the `messages = append(messages,
// openai.Message{Role: "tool", ...})` block) — and let the loop
// continue to the next request, so the model sees the report and
// keeps working. The state is "completed" on success, "error"
// with the error as body on failure, "cancelled" when the child
// was cancelled (opencode subagent-completion.ts deliver). Until
// then, do NOT inject the report anywhere else: the synchronous
// path already delivers it exactly once.
