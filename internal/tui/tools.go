package tui

// Stage 2, step 2: the first real tools — read and shell.
//
// read reads a file (or lists a directory) and shell runs a command
// in the system shell. They are declared in the chat completions
// request (agentToolsForMode) so the model can call them, and they
// run through the ToolExecutor hook the loop already has: the loop
// calls Execute for every tool call and feeds the result back as a
// tool message, repeating until the model answers with plain text.
// The shell tool is named "shell", like opencode's (not "bash").
//
// shell does NOT implement a shell in Go (the user was explicit
// about that): it launches the system's own shell as a child
// process — bash on Linux/macOS, PowerShell on Windows — and sends
// it commands through a pipe, so the real shell interprets |, &&,
// cd and everything else. One shell per turn, created lazily on
// the first shell call, so cd persists between the turn's commands.
//
// Permissions: every tool call goes through the executor's ask
// function first. In "full access" mode (the advanced setting)
// calls are auto-accepted; in "ask" mode a call the user has not
// "always allowed" opens the permission dock panel (the one piece 4
// built) and the executor blocks until the user picks Allow once /
// Always allow / Reject. The ask travels through a per-turn
// permissionGate: the loop goroutine sends the ask, a tea.Cmd waits
// for it, Update opens the panel, and the user's choice is sent
// back on the ask's reply channel. The loop goroutine never touches
// Model state directly — only channels.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- tool declarations -----------------------------------------------------

// agentToolsForMode is the function-calling schema the loop
// declares in the chat completions request. Build gets read and
// shell plus every registered tool (tools_files.go, tools_agent.go,
// tools_web.go, tools_lsp.go, tools_mcp.go) plus the dynamic MCP
// tools of the configured servers; Plan is read-only (ocd's plan
// agent cannot change anything — its system prompt already says
// so, and no modifying tool is offered at all: only the
// registered tools flagged plan=true, and no MCP tools at all).
//
// The names, descriptions and parameters follow opencode/ocd
// (tool/plugin/read.ts, tool/plugin/shell.ts): the shell tool is
// called "shell", not "bash". The descriptions are opencode's,
// trimmed to what gopencode's executor actually does — including
// backgrounding on timeout (background.go). Like opencode, read
// prefixes each text line with its 1-based line number ("<n>:
// <content>"); the prefix is for reference and is not part of the
// file content, and the edit tool's description tells the model
// to drop it.
//
// The prompt's # Tools section is generated from this same list
// (agentSystemPrompt, agent.go), so the request and the prompt can
// never disagree about a tool.
func agentToolsForMode(mode string) []openai.Tool {
	tools := staticAgentToolsForMode(mode)
	if mode == "plan" {
		return tools
	}
	// Fase D (MCP): the dynamic MCP tools of the configured
	// servers are appended last, because they have no static
	// registration — they only exist once the servers are
	// discovered (tools_mcp.go). Empty when no MCP server is
	// configured, so the declaration is unchanged for users
	// without MCP. MCP tools are build-only (a server tool can
	// change things); plan mode stays read-only.
	return append(tools, globalMCPRegistry.toolDecls("", mode)...)
}

// staticAgentToolsForMode is agentToolsForMode without the
// dynamic MCP tools: read, shell (build only) and every
// registered tool. The direct tools derive from
// this same list (module_host.go), so their names, descriptions
// and schemas can never diverge from the agent's, and listing
// them never triggers MCP discovery.
func staticAgentToolsForMode(mode string) []openai.Tool {
	read := openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name:        "read",
			Description: "Read the contents of a file or directory. Each text line is prefixed by its 1-based line number as <line>: <content>. The prefix is for reference and is not part of the file content. Directory entries are returned one per line. Use offset and limit to read large files or directories in sections. Prefer one larger read over many small slices, and use grep to find specific content in large files. A call returns one page, at most 2000 lines or 50 KB, and when more remains the result ends with the line to continue reading from.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Path to the file or directory, absolute or relative to the working directory.",
					},
					"offset": map[string]any{
						"type":        "integer",
						"description": "The line or directory entry to start reading from (1-based).",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "The maximum number of lines or directory entries to read (defaults to and capped at 2000).",
					},
				},
				"required": []string{"path"},
			},
			Strict: boolPtr(false),
		},
	}
	// The registered tools (registeredToolsForMode) are appended
	// here, in registration order, respecting each tool's plan
	// flag — this is the merge that wires every phase's tools
	// into the request and, through agentSystemPrompt, into the
	// prompt's # Tools section.
	if mode == "plan" {
		return append([]openai.Tool{read}, registeredToolsForMode(mode)...)
	}
	shell := openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name:        "shell",
			Description: "Execute a shell command and return its output. " + shellDescriptionOS() + " Quote file paths containing spaces or special characters. Prefer dedicated tools over shell commands when possible. When output is large, a truncated preview is returned. Commands still running after their timeout move to the background. Background commands return immediately, and you will be notified when they complete.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "The shell command to run.",
					},
					"timeout": map[string]any{
						"type":        "integer",
						"description": "Optional timeout in seconds (default 120). When it expires, a foreground command moves to the background and a background command is stopped.",
					},
					"background": map[string]any{
						"type":        "boolean",
						"description": "Run the command in the background and return immediately (useful for dev servers and long-running builds). You do not need to use '&' at the end of the command when using this parameter. You will be notified when it completes. DO NOT poll for completion.",
					},
				},
				"required": []string{"command"},
			},
			Strict: boolPtr(false),
		},
	}
	return append([]openai.Tool{read, shell}, registeredToolsForMode(mode)...)
}

// boolPtr returns a pointer to b (for the strict:false tool field).
func boolPtr(b bool) *bool { return &b }

// --- tool registry (phases register here) ----------------------------------

// ToolResult is the structured result of one tool call
// (live-diff phase 0). Text is the result the model sees —
// the only part that enters the next turn's history (see
// agentHistory). Patch and Files are display-only: the unified
// diff of an edit/write (Patch) or one entry per touched file
// of an apply_patch (Files), rendered inline under the tool
// row and never sent to the model.
type ToolResult struct {
	Text  string
	Patch string
	Files []diffFile
}

// toolHandler is one registered tool's implementation: it receives
// the raw arguments JSON of the call and returns the structured
// result. Handlers must be safe to run concurrently with other tool calls
// of the same turn (the loop runs independent calls in parallel,
// like opencode): use only local state plus the executor's
// workdir/ask/client, and never mutate shared executor fields
// except through the executor's own helpers.
type toolHandler func(e *realToolExecutor, ctx context.Context, args json.RawMessage) (ToolResult, error)

// textHandler adapts a plain text handler (one that only returns
// a result string, like glob or grep) to a toolHandler. The diff
// tools (edit, write, apply_patch) return ToolResult directly
// instead, because they also carry the diff.
func textHandler(fn func(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error)) toolHandler {
	return func(e *realToolExecutor, ctx context.Context, args json.RawMessage) (ToolResult, error) {
		out, err := fn(e, ctx, args)
		return ToolResult{Text: out}, err
	}
}

// registeredTool is one tool added by a later phase: its
// function-calling declaration, whether it is available in plan
// mode (read-only tools only, like opencode's plan agent), and its
// handler. Registration happens in init() in the phase's own file,
// so phases never edit this file or each other's code.
type registeredTool struct {
	decl    openai.Tool
	plan    bool
	handler toolHandler
}

var toolRegistry []registeredTool

// registerTool adds one tool to the loop's declarations (and to the
// prompt's # Tools section, which is generated from the same
// schema). It panics on a duplicate name, so a typo fails fast in
// tests instead of silently shadowing a tool.
func registerTool(decl openai.Tool, plan bool, handler toolHandler) {
	name := decl.Function.Name
	for _, t := range toolRegistry {
		if t.decl.Function.Name == name {
			panic("gopencode: duplicate tool registration: " + name)
		}
	}
	toolRegistry = append(toolRegistry, registeredTool{decl: decl, plan: plan, handler: handler})
}

// registeredToolsForMode returns the registered tools available in
// a mode (plan: only the read-only ones). With subagents disabled
// (settings.json "subagents": "off", phase 6) the task tool is not
// declared at all, so the model cannot call it.
func registeredToolsForMode(mode string) []openai.Tool {
	var out []openai.Tool
	for _, t := range toolRegistry {
		if mode == "plan" && !t.plan {
			continue
		}
		if t.decl.Function.Name == "task" && subagentsDisabled {
			continue
		}
		out = append(out, t.decl)
	}
	return out
}

// subagentsDisabled is the process-wide subagents switch
// (settings.json "subagents", prefs.go): true means the task tool
// is not declared to the model and handleTask refuses direct calls.
// New() sets it from settings at startup; setSubagentsDisabled is
// the test hook (tests must restore the previous value).
var subagentsDisabled bool

// setSubagentsDisabled sets the process-wide subagents switch.
func setSubagentsDisabled(disabled bool) {
	subagentsDisabled = disabled
}

// lookupRegisteredTool finds a registered tool's handler by name.
func lookupRegisteredTool(name string) (toolHandler, bool) {
	for _, t := range toolRegistry {
		if t.decl.Function.Name == name {
			return t.handler, true
		}
	}
	return nil, false
}

// shellDescriptionOS is opencode's "Commands run on {OS} using
// {shell}." line for this platform.
func shellDescriptionOS() string {
	if runtime.GOOS == "windows" {
		return "Commands run on Windows using PowerShell."
	}
	if runtime.GOOS == "darwin" {
		return "Commands run on macOS using bash."
	}
	return "Commands run on Linux using bash."
}

// --- permission gate -------------------------------------------------------

// permissionAsk is one tool call waiting for the user's decision.
// The loop goroutine sends it to the gate and blocks on reply; the
// TUI opens the permission panel for it and the user's choice
// (once/always/reject) is sent back.
type permissionAsk struct {
	action    string // "read" or "shell"
	resource  string // path for read, command for shell
	sessionID string
	reply     chan string // buffered (1): the decision, or nothing when abandoned
}

// permissionGate is the per-turn bridge between the agent loop
// goroutine and the TUI. The executor asks through it; a tea.Cmd
// (waitPermAskCmd) waits on it; Update opens the panel for each
// ask. done is closed when the turn ends so a waiting command
// exits instead of leaking a goroutine per turn.
type permissionGate struct {
	// askCh is UNBUFFERED on purpose: a send only completes when
	// the TUI's wait command receives it. With a buffered channel
	// the send could win the select over done when the gate just
	// closed, enqueueing a stale ask that a later wait would open
	// a panel for — a turn that is already over.
	askCh chan *permissionAsk
	done  chan struct{}
	once  sync.Once
}

func newPermissionGate() *permissionGate {
	return &permissionGate{
		askCh: make(chan *permissionAsk),
		done:  make(chan struct{}),
	}
}

// close ends the gate: pending waits exit, and further asks fail
// fast instead of hanging the loop.
func (g *permissionGate) close() {
	g.once.Do(func() { close(g.done) })
}

// errGateClosed is the ask error when the turn ended while a tool
// was waiting for permission.
var errGateClosed = fmt.Errorf("permission prompt closed (turn ended)")

// ask sends one permission request and blocks until the user
// decides, the turn's context is cancelled, or the gate closes.
// A closed gate fails fast (checked first, so no ask is ever
// enqueued for a turn that already ended).
func (g *permissionGate) ask(ctx context.Context, action, resource, sessionID string) (string, error) {
	select {
	case <-g.done:
		return "", errGateClosed
	default:
	}
	ask := &permissionAsk{
		action:    action,
		resource:  resource,
		sessionID: sessionID,
		reply:     make(chan string, 1),
	}
	select {
	case g.askCh <- ask:
	case <-ctx.Done():
		return "", ctx.Err()
	case <-g.done:
		return "", errGateClosed
	}
	select {
	case decision := <-ask.reply:
		return decision, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-g.done:
		return "", errGateClosed
	}
}

// permissionAskMsg carries one pending permission ask into Update.
type permissionAskMsg struct {
	ask  *permissionAsk
	gate *permissionGate
}

// permissionGateDoneMsg reports that a turn's gate closed (the
// waiting command exits; Update ignores it).
type permissionGateDoneMsg struct{}

// waitPermAskCmd waits for the next permission ask of a turn, or
// for the gate to close. Update re-arms it after handling an ask.
func waitPermAskCmd(gate *permissionGate) tea.Cmd {
	return func() tea.Msg {
		select {
		case ask := <-gate.askCh:
			return permissionAskMsg{ask: ask, gate: gate}
		case <-gate.done:
			return permissionGateDoneMsg{}
		}
	}
}

// toolCallDisplay is the transcript text for a tool call: the
// command for shell, the path for read, the question text for
// question, the first todo for todowrite, the most telling string
// argument for other registered tools, the first string argument
// for dynamic MCP tools — and the raw arguments otherwise. The
// renderers expect it: renderBashTool prefixes "$ " to the body,
// and the inline row shows "→ Read <path>".
// (Stage 1 put the raw arguments JSON in the body, which rendered
// as `{"command":"…"}` with escapes — unreadable for real calls.)
func toolCallDisplay(call openai.ToolCall) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return strings.TrimSpace(call.Function.Arguments)
	}
	switch call.Function.Name {
	case "bash", "shell":
		if cmd, ok := args["command"].(string); ok {
			return cmd
		}
	case "read":
		if p, ok := args["path"].(string); ok {
			return p
		}
	case "question":
		// The question is the text the user is asked, not the
		// options array: show it, like opencode's question row.
		if qs, ok := args["questions"].([]any); ok && len(qs) > 0 {
			if q, ok := qs[0].(map[string]any); ok {
				if text, ok := q["question"].(string); ok && strings.TrimSpace(text) != "" {
					return firstLine(text)
				}
			}
		}
	case "todowrite":
		// The list is the whole point of the call: show its
		// first todo (and how many more follow), not the JSON.
		if todos, ok := args["todos"].([]any); ok && len(todos) > 0 {
			if td, ok := todos[0].(map[string]any); ok {
				if content, ok := td["content"].(string); ok && strings.TrimSpace(content) != "" {
					if len(todos) > 1 {
						return fmt.Sprintf("%s (+%d more)", firstLine(content), len(todos)-1)
					}
					return firstLine(content)
				}
			}
		}
	}
	// Registered tools: show the most telling string argument
	// (path, pattern, query, url, ...) so the tool row reads like
	// the read/shell rows instead of raw JSON. Unregistered tools
	// keep the raw arguments (the old behaviour).
	if _, ok := lookupRegisteredTool(call.Function.Name); ok {
		for _, key := range []string{"path", "file", "pattern", "query", "url", "prompt", "command", "description", "id"} {
			if s, ok := args[key].(string); ok && strings.TrimSpace(s) != "" {
				return firstLine(s)
			}
		}
	}
	// Dynamic MCP tools ("<server>_<tool>"): show the first
	// string argument (sorted by key, so the display is stable)
	// instead of raw JSON.
	if globalMCPRegistry.isDynamicTool(call.Function.Name) {
		if s, ok := firstStringArg(args); ok {
			return firstLine(s)
		}
	}
	return strings.TrimSpace(call.Function.Arguments)
}

// partialToolSummary is toolCallDisplay for a call whose
// arguments are still streaming in: the JSON is not complete
// yet, so the telling string argument (path, command, …) is
// read out of the raw fragment with a best-effort match
// instead of parsed. An empty or unmatchable fragment falls
// back to the tool name, so the pending row always has
// something to show.
func partialToolSummary(call openai.ToolCall) string {
	args := strings.TrimSpace(call.Function.Arguments)
	if args == "" {
		return call.Function.Name
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(args), &parsed); err == nil {
		return toolCallDisplay(call)
	}
	for _, key := range []string{"path", "file"} {
		if s := partialJSONStringArg(args, key); s != "" {
			return s
		}
	}
	if s := partialJSONStringArg(args, "command"); s != "" {
		return firstLine(s)
	}
	return call.Function.Name
}

// partialJSONStringRaw extracts the raw (still JSON-escaped)
// string value of key from a possibly truncated JSON object: the
// value up to the closing quote, or up to the end of the fragment
// when the quote has not arrived yet. Backslash escapes are
// honoured while scanning, so an escaped quote inside the value
// does not end the match early — and a fragment cut in the middle
// of an escape drops the dangling tail from the last lone
// backslash, so the caller never sees half an escape.
func partialJSONStringRaw(args, key string) string {
	i := strings.Index(args, `"`+key+`"`)
	if i < 0 {
		return ""
	}
	rest := args[i+len(key)+2:]
	j := strings.Index(rest, ":")
	if j < 0 {
		return ""
	}
	rest = strings.TrimSpace(rest[j+1:])
	if !strings.HasPrefix(rest, `"`) {
		return ""
	}
	rest = rest[1:]
	var b strings.Builder
	for k := 0; k < len(rest); k++ {
		c := rest[k]
		if c == '\\' {
			if k+1 >= len(rest) {
				break // cut mid-escape: drop the lone backslash
			}
			b.WriteByte(c)
			k++
			b.WriteByte(rest[k])
			continue
		}
		if c == '"' {
			break
		}
		b.WriteByte(c)
	}
	return b.String()
}

// partialJSONStringArg extracts the string value of key from a
// possibly truncated JSON object: the value up to the closing
// quote, or up to the end of the fragment when the quote has
// not arrived yet. An escaped quote inside the value does not
// end the match early — a truncated prefix is all the pending
// row needs, the completed call re-renders from the parsed
// arguments.
func partialJSONStringArg(args, key string) string {
	return strings.TrimSpace(partialJSONStringRaw(args, key))
}

// unescapeJSONFragment decodes the JSON escapes of a possibly
// truncated string value (\n, \t, \", \\, \uXXXX): a fragment
// cut in the middle of an escape (\u00, a lone trailing \)
// drops the dangling tail instead of showing half an escape,
// and an invalid escape ends the value there. A surrogate pair
// (\uD83D\uDE00) decodes to the one rune, like encoding/json
// does; a lone surrogate becomes U+FFFD.
func unescapeJSONFragment(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw); {
		c := raw[i]
		if c != '\\' {
			b.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(raw) {
			break // dangling backslash: drop it
		}
		switch raw[i+1] {
		case 'n':
			b.WriteByte('\n')
			i += 2
		case 't':
			b.WriteByte('\t')
			i += 2
		case 'r':
			b.WriteByte('\r')
			i += 2
		case 'b':
			b.WriteByte('\b')
			i += 2
		case 'f':
			b.WriteByte('\f')
			i += 2
		case '"':
			b.WriteByte('"')
			i += 2
		case '\\':
			b.WriteByte('\\')
			i += 2
		case '/':
			b.WriteByte('/')
			i += 2
		case 'u':
			if i+6 > len(raw) {
				return b.String() // cut mid-\uXXXX: drop the tail
			}
			v, err := strconv.ParseUint(raw[i+2:i+6], 16, 32)
			if err != nil {
				return b.String() // invalid escape: drop the tail
			}
			r := rune(v)
			i += 6
			if utf16.IsSurrogate(r) && r >= 0xD800 && r < 0xDC00 &&
				i+6 <= len(raw) && raw[i] == '\\' && raw[i+1] == 'u' {
				// A high surrogate followed by \uXXXX: the
				// pair is one rune; anything else stays a
				// lone surrogate and decodes to U+FFFD.
				if v2, err := strconv.ParseUint(raw[i+2:i+6], 16, 32); err == nil {
					if r2 := utf16.DecodeRune(r, rune(v2)); r2 != unicode.ReplacementChar {
						r = r2
						i += 6
					}
				}
			}
			b.WriteRune(r)
		default:
			return b.String() // invalid escape: drop the tail
		}
	}
	return b.String()
}

// partialStringArgDecoded extracts the string value of key from
// a possibly truncated JSON object and JSON-unescapes it, so the
// caller gets the real text (\n as a newline, not two
// characters) with a dangling escape tail dropped. It is the
// extraction the live diff preview uses; partialJSONStringArg
// returns the raw fragment, which is all the pending row's
// one-line summary needs.
func partialStringArgDecoded(args, key string) string {
	return unescapeJSONFragment(partialJSONStringRaw(args, key))
}

// partialDiffPreview builds the provisional diff of an edit/write
// call whose arguments are still streaming in (live-diff phase 1):
// removed lines from the oldString arrived so far and added lines
// from the newString (edit), or added lines from the content
// (write) — the same buildUnifiedDiff constructor as the finished
// diff, with no context and no line numbers, because the file has
// not been read yet and the position is unknown. No git is
// involved: the diff comes from the streamed arguments only. An
// empty string means nothing to show yet; other tools have no
// preview.
func partialDiffPreview(call openai.ToolCall) string {
	args := call.Function.Arguments
	switch call.Function.Name {
	case "edit":
		old := partialStringArgDecoded(args, "oldString")
		newStr := partialStringArgDecoded(args, "newString")
		if old == "" && newStr == "" {
			return ""
		}
		return buildUnifiedDiff(old, newStr, 1, 1, 0)
	case "write":
		content := partialStringArgDecoded(args, "content")
		if content == "" {
			return ""
		}
		return buildUnifiedDiff("", content, 1, 1, 0)
	default:
		return ""
	}
}

// pendingToolVerb is the present-continuous verb for a tool
// call still streaming in ("Writing landing.html…",
// "Running shell…"), like Claude Code's live activity rows.
func pendingToolVerb(name string) string {
	switch name {
	case "write":
		return "Writing"
	case "edit":
		return "Editing"
	case "read":
		return "Reading"
	case "shell", "bash":
		return "Running"
	case "grep":
		return "Searching"
	case "glob":
		return "Finding"
	default:
		return strings.Title(name)
	}
}

// firstStringArg returns the first non-empty string argument,
// iterating the keys in sorted order so the result is stable
// regardless of the JSON's key order.
func firstStringArg(args map[string]any) (string, bool) {
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := args[k].(string); ok && strings.TrimSpace(s) != "" {
			return s, true
		}
	}
	return "", false
}

// It returns "once", "always" or "reject" (or an error when the
// turn ended or was cancelled while waiting).
type PermissionAskFunc func(ctx context.Context, action, resource string) (string, error)

// makeTurnAsk builds the permission ask function for one turn:
// "full access" auto-accepts, "ask" consults the persisted
// "always allow" patterns and otherwise opens the permission panel
// through the turn's gate. The mode is captured at turn start, so
// a mode change mid-turn cannot race the loop goroutine.
func makeTurnAsk(permMode string, gate *permissionGate, sessionID string) PermissionAskFunc {
	return func(ctx context.Context, action, resource string) (string, error) {
		if permMode == permFull {
			return "always", nil
		}
		if permissionAllowed(action, resource, loadAllowedPermissions()) {
			return "always", nil
		}
		return gate.ask(ctx, action, resource, sessionID)
	}
}

// autoAcceptPermission is the ask function for tests and for
// full-access turns: every call is allowed, no prompt.
func autoAcceptPermission(_ context.Context, _, _ string) (string, error) {
	return "always", nil
}

// --- "always allow" patterns ----------------------------------------------

// loadAllowedPermissions reads the persisted "always allow"
// patterns from settings.json (the advanced-settings doc in
// prefs.go). A bash pattern is "<first word> *" (from
// permissionSave); a read pattern is an exact path.
func loadAllowedPermissions() []string {
	doc := loadAdvancedSettingsDoc()
	raw, ok := doc["allowedPermissions"].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// saveAllowedPermission adds one pattern to the persisted list
// (no duplicates).
func saveAllowedPermission(pattern string) {
	if pattern == "" {
		return
	}
	patterns := loadAllowedPermissions()
	for _, p := range patterns {
		if p == pattern {
			return
		}
	}
	doc := loadAdvancedSettingsDoc()
	doc["allowedPermissions"] = append(patterns, pattern)
	saveAdvancedSettingsDoc(doc)
}

// permissionAllowed reports whether an action/resource pair matches
// a persisted "always allow" pattern: "<word> *" matches a shell
// command whose first word is <word>; anything else matches by
// exact equality (a read path).
func permissionAllowed(action, resource string, patterns []string) bool {
	for _, pat := range patterns {
		if strings.HasSuffix(pat, " *") {
			word := strings.TrimSuffix(pat, " *")
			if fields := strings.Fields(resource); len(fields) > 0 && fields[0] == word {
				return true
			}
			continue
		}
		if pat == resource {
			return true
		}
	}
	return false
}

// --- the real executor -----------------------------------------------------

// bashTimeout is the per-command timeout (ocd's bash default: 120 s).
// bashMaxLines and bashMaxBytes are opencode's output caps (2000 lines /
// 50 KiB, tool-output.ts): beyond them the output is truncated with a note,
// but the shell keeps draining so it stays in sync. They are defined
// from the global tool-output limits (retained.go) because Execute
// truncates every result to those same limits anyway.
const (
	defaultBashTimeout = 120 * time.Second
	bashMaxLines       = toolOutputMaxLines
	bashMaxBytes       = toolOutputMaxBytes
)

// readMaxBytes caps one read page and readDefaultLines is the default
// line limit (opencode's read-filesystem.ts: MAX_READ_BYTES = 50 KiB,
// MAX_READ_LINES = 2_000 per page). A page is one numbered slice of
// the file plus, when more remains, the "[Output truncated.
// Continue reading with offset: N]" trailer; runRead reserves room
// for that trailer inside the byte cap, so the global truncation in
// Execute never cuts it off.
const (
	readMaxBytes     = toolOutputMaxBytes
	readDefaultLines = 2000
)

// readNextReserve is the room runRead leaves inside the page byte
// cap for the continuation trailer ("[Output truncated. Continue
// reading with offset: 1234567890]" is at most ~60 bytes).
const readNextReserve = 80

// readExcerptChars is opencode's EXCERPT_CHARS (2_000): how much of
// a single line too large for one page is shown.
// readExcerptCharsLabel is the same number as opencode shows it
// (toLocaleString: "2,000").
const readExcerptChars = 2000
const readExcerptCharsLabel = "2,000"

// realToolExecutor runs read and bash for real. It is created per
// turn (startAgentLoop) so its shell and its permission gate belong
// to that turn; a nil ask function means auto-accept (tests that
// drive the executor directly without a TUI). client/model are set
// by startAgentLoop (the turn's provider and model id) so tools
// that need to call the model back (the task/subagent tool) can do
// so without touching the TUI.
type realToolExecutor struct {
	workdir string
	ask     PermissionAskFunc
	timeout time.Duration // per bash command; 0 means the default
	// shellMu serializes ONLY the shell calls: the turn's shell
	// is one process fed through one pipe, so two commands
	// through it would interleave. Every other tool runs in
	// parallel with the rest (the loop runs a message's
	// independent calls concurrently, like opencode's forked
	// tool fibers), and the handlers are written for that.
	shellMu sync.Mutex
	shell   *persistentShell
	client  module.ChatTransport // set by startAgentLoop; nil in tests
	model   string               // bare model id of the turn
	// contextWindow is the model's context window in tokens
	// (0 = unknown), set alongside the client when the turn
	// starts, so a task subagent's own loop scales its
	// compaction to the same window.
	contextWindow int
	// llamaCpp marks a detected llama.cpp provider, set
	// alongside the client, so a task subagent's loop gets
	// the same output-limit treatment as the main turn.
	llamaCpp bool
	// countTokens is the enhancer's exact server tokenizer,
	// set alongside the client, so a task subagent's loop
	// sizes its prompt exactly like the main turn. Nil when
	// the provider has no enhancer.
	countTokens func(ctx context.Context, text string) (int, error)
	session     string // session id of the turn (for per-session tools like todowrite)
	// headless marks a `gopencode run` turn: no terminal and
	// no user to answer, so a tool that waits on the TUI (the
	// question gate) fails at once with feedback the model can
	// act on instead of blocking on a gate nobody consumes
	// (tools_agent.go). Task subagents inherit it, so a
	// subagent's question fails the same way. The TUI never
	// sets it.
	headless bool
	// goalActive marks a mission turn (/goal, goal.go): only
	// then may goal_complete/goal_blocked be called. Task
	// subagents do NOT inherit it — a subagent cannot end the
	// parent session's mission.
	goalActive bool
	// clientForSession builds a chat transport for another
	// session identity on the same provider (set by
	// startAgentLoopFor / headless execute). A task subagent
	// uses it with its own session id, so provider shaping
	// that derives per-session affinity (the llamacpp
	// module's id_slot) gives the subagent a distinct slot
	// instead of evicting the parent session's KV cache.
	// Nil in tests: the subagent shares the parent's client.
	clientForSession func(sessionID string) module.ChatTransport
	// rewind is the running turn's checkpoint tracker (rewind.go);
	// nil when the turn does not snapshot (tests, stage-1 echo).
	// Task subagents inherit the parent's tracker (tools_agent.go).
	rewind *rewindTurn
	// bg is the shared background-jobs registry (background.go):
	// the Model's registry on a real turn, so jobs outlive the
	// turn and /background lists them; a per-executor registry
	// otherwise (tests, direct use). bgSession is the session
	// the completion notices belong to ("" means session).
	bg        *backgroundRegistry
	bgSession string
	// skillMu guards skillAllowance: handleSkill sets it when a
	// skill with allowed-tools activates, Execute reads it, and
	// the loop dispatches calls in parallel.
	// searchModule answers websearch when a search module is
	// compiled in and enabled (module.SearchModule seam);
	// nil = the core's built-in Tavily/Exa handler. Set by
	// Model.wireWebSearch; subagents inherit it.
	searchModule    module.SearchModule
	searchProviders []module.ProviderEndpoint
	searchConfigDir string
	skillMu         sync.Mutex
	// skillAllowance is the per-turn allowlist of the skill
	// activated in this turn (skills.go, phase 3); nil when no
	// skill with allowed-tools is active.
	skillAllowance *skillAllowance
}

// backgroundRegistry returns the executor's background registry,
// creating a private one when the turn did not share the Model's.
func (e *realToolExecutor) backgroundRegistry() *backgroundRegistry {
	if e.bg == nil {
		e.bg = newBackgroundRegistry()
	}
	return e.bg
}

// bgSessionID is the session a background job's completion
// notice belongs to: the explicit bgSession when set (a task
// subagent inherits its parent turn's), else the turn's session.
func (e *realToolExecutor) bgSessionID() string {
	if e.bgSession != "" {
		return e.bgSession
	}
	return e.session
}

// setClient gives the executor the turn's provider client and model
// (for tools that call the model back, like task). The client is
// the turn's ChatTransport (module.ChatTransport), not a concrete
// OpenAI client, so task subagents can run on module providers.
func (e *realToolExecutor) setClient(client module.ChatTransport, model string) {
	e.client = client
	e.model = model
}

// setContextWindow gives the executor the turn's model window in
// tokens (0 = unknown), for the task subagent's loop.
func (e *realToolExecutor) setContextWindow(window int) {
	e.contextWindow = window
}

// setLlamaCpp marks the turn's provider as a detected llama.cpp
// server, for the task subagent's loop.
func (e *realToolExecutor) setLlamaCpp(llama bool) {
	e.llamaCpp = llama
}

// setTokenCounter gives the executor the enhancer's exact
// server tokenizer, for the task subagent's loop.
func (e *realToolExecutor) setTokenCounter(f func(ctx context.Context, text string) (int, error)) {
	e.countTokens = f
}

// setSession gives the executor the turn's session id (for
// per-session tools like todowrite).
func (e *realToolExecutor) setSession(sessionID string) {
	e.session = sessionID
}

func newRealToolExecutor(workdir string, ask PermissionAskFunc) *realToolExecutor {
	return &realToolExecutor{workdir: workdir, ask: ask}
}

// Execute runs one tool call and returns its result text. An
// unknown tool and malformed arguments are errors: runAgentLoop
// feeds them back to the model as "error: …", so the model sees
// the failure and can react instead of the turn dying. A refused
// call is NOT fed back: a PermissionDeniedError (user reject or
// deny rule) stops the turn (STEP_INTERRUPTED), and a
// PermissionCorrectedError (reject with feedback) is fed back as
// "error: <feedback>" so the model corrects course. A command
// that fails (non-zero exit) is NOT an error: its output plus the
// exit code is the result.
//
// emptyToolResult is the placeholder an empty tool result is
// replaced with: llama.cpp rejects a request whose non-assistant
// messages lack "content" (400: All non-assistant messages must
// contain 'content'), and the client's Message marshals Content
// with `json:"content,omitempty"`, so an empty result is omitted
// from the JSON outright and kills the turn. A shell command
// that prints nothing, a read of an empty file or an empty
// directory, and any other empty result all land here instead
// of on the wire.
const emptyToolResult = "(no output)"

// The result is cut to the global tool-output limits (2000 lines
// / 50 KiB, retained.go) before it is returned, with the full
// output saved to a retained file: without this the history
// grows without control, because the loop re-sends every result
// in each round. Errors pass through untruncated — they are
// short by construction.
func (e *realToolExecutor) Execute(ctx context.Context, call openai.ToolCall) (ToolResult, error) {
	out, err := e.executeUntruncated(ctx, call)
	if err != nil {
		return ToolResult{}, err
	}
	// Only the model-facing text is cut: the diff (Patch/Files)
	// is display-only and renders in full when expanded.
	out.Text = truncateToolOutput(out.Text)
	if strings.TrimSpace(out.Text) == "" {
		out.Text = emptyToolResult
	}
	return out, nil
}

// executeUntruncated is the tool dispatch Execute wraps: it
// runs the call and returns the full, uncut result.
func (e *realToolExecutor) executeUntruncated(ctx context.Context, call openai.ToolCall) (ToolResult, error) {
	// A skill with allowed-tools restricts the rest of the turn
	// (skills.go, phase 3): a gated tool the skill does not allow
	// fails here with a clear error, before permission or dispatch.
	if err := e.checkSkillAllowance(call.Function.Name); err != nil {
		return ToolResult{}, err
	}
	// No lock here on purpose: the loop runs a message's tool
	// calls in parallel (like opencode), and only the shell
	// serializes (runBash takes shellMu). Handlers use only local
	// state plus the executor's read-only fields, the permission
	// gate (which serializes asks itself) and their own locks
	// (todoStore, the MCP/LSP clients).
	switch call.Function.Name {
	case "read":
		var args struct {
			Path   string  `json:"path"`
			Offset float64 `json:"offset"`
			Limit  float64 `json:"limit"`
		}
		if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
			return ToolResult{}, fmt.Errorf("read: could not parse arguments: %w", err)
		}
		if strings.TrimSpace(args.Path) == "" {
			return ToolResult{}, fmt.Errorf("read: missing \"path\"")
		}
		if err := e.checkPermission(ctx, "read", args.Path); err != nil {
			return ToolResult{}, err
		}
		out, err := e.runRead(args.Path, int(args.Offset), int(args.Limit))
		return ToolResult{Text: out}, err
	case "bash", "shell":
		var args struct {
			Command    string  `json:"command"`
			Timeout    float64 `json:"timeout"`
			Background bool    `json:"background"`
		}
		if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
			return ToolResult{}, fmt.Errorf("shell: could not parse arguments: %w", err)
		}
		if strings.TrimSpace(args.Command) == "" {
			return ToolResult{}, fmt.Errorf("shell: missing \"command\"")
		}
		if err := e.checkPermission(ctx, "shell", args.Command); err != nil {
			return ToolResult{}, err
		}
		// Rewind: a shell command can touch any file, so it is
		// never covered — the checkpoint only notes that shell
		// ran (rewind.go).
		e.rewindNoteShell()
		out, err := e.runBash(ctx, args.Command, shellRunOptions{
			timeout:    time.Duration(args.Timeout) * time.Second,
			background: args.Background,
		})
		return ToolResult{Text: out}, err
	default:
		// Registered tools (later phases): the handler parses its
		// own arguments. An unknown tool is an error the model is
		// told about, so the turn survives a bad call.
		if handler, ok := lookupRegisteredTool(call.Function.Name); ok {
			// Rewind: snapshot a file before the first tool call
			// that may change it (write/edit/apply_patch).
			e.rewindSnapshotFor(call.Function.Name, json.RawMessage(call.Function.Arguments))
			return handler(e, ctx, json.RawMessage(call.Function.Arguments))
		}
		// Fase D (MCP): dynamic tools, discovered at runtime from
		// the configured servers (tools_mcp.go). dispatchMCPTool
		// returns the unknown-tool error when the name is neither
		// registered nor a discovered MCP tool.
		out, err := dispatchMCPTool(e, ctx, call)
		return ToolResult{Text: out}, err
	}
}

// rewindSnapshotFor snapshots the file(s) a tool call is about
// to change, before the handler runs (rewind.go). Only the file
// tools snapshot: write/edit take a path, apply_patch takes a
// patch (snapshot every hunk path and move target). Anything else
// — read, grep, glob, task, question, todowrite, skill, the LSP
// and MCP tools — either does not touch files or, for task, runs
// through an executor that inherits the same tracker.
func (e *realToolExecutor) rewindSnapshotFor(name string, args json.RawMessage) {
	if e.rewind == nil {
		return
	}
	switch name {
	case "write", "edit":
		var in struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return
		}
		if strings.TrimSpace(in.Path) == "" {
			return
		}
		e.rewind.snapshot(resolveWorkPath(e, in.Path))
	case "apply_patch":
		var in struct {
			PatchText string `json:"patchText"`
			PatchAlt  string `json:"patch_text"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return
		}
		text := in.PatchText
		if text == "" {
			text = in.PatchAlt
		}
		if text == "" {
			return
		}
		hunks, err := parseOpencodePatch(text)
		if err != nil {
			return
		}
		for _, h := range hunks {
			if h.path != "" {
				e.rewind.snapshot(resolveWorkPath(e, h.path))
			}
			if h.movePath != "" {
				e.rewind.snapshot(resolveWorkPath(e, h.movePath))
			}
		}
	}
}

// rewindNoteShell records that the turn ran a shell command (the
// checkpoint notes it; shell-touched files are never covered).
func (e *realToolExecutor) rewindNoteShell() {
	if e.rewind != nil {
		e.rewind.noteShell()
	}
}

// checkPermission asks whether a call may run: auto-accept when
// there is no ask function. A denial comes back as a typed error
// (PermissionDeniedError, or PermissionCorrectedError for a
// rejection with feedback) — runAgentLoop stops the turn on the
// former and feeds the latter back as a tool error. Any other
// decision than "once"/"always" from a plain ask function is a
// refusal the caller reports.
func (e *realToolExecutor) checkPermission(ctx context.Context, action, resource string) error {
	if e.ask == nil {
		return nil
	}
	decision, err := e.ask(ctx, action, resource)
	if err != nil {
		return err
	}
	if decision == "once" || decision == "always" {
		return nil
	}
	return fmt.Errorf("permission rejected by user: %s %s", action, resource)
}

// runRead reads one page of a file (with 1-based line
// offset/limit) or lists one page of a directory. Paths are
// resolved against the working directory.
//
// It follows opencode's read-filesystem.ts + tool/plugin/read.ts:
//
//   - offset is 1-based (opencode's PageInput offset, "The line or
//     directory entry to start reading from (1-based)"); 0 or
//     absent means the first line/entry. Limit defaults to and is
//     capped at 2000 lines/entries per page.
//   - A page holds at most 2000 lines or 50 KiB of numbered
//     output. When more remains, the result ends with
//     "[Output truncated. Continue reading with offset: N]"
//     (opencode's toModelContent trailer), where N is the line or
//     entry the next page starts at — the `next` cursor. The
//     last page carries no trailer.
//   - A NUL byte means the file is binary (opencode's
//     BinaryFileError): a clear error instead of dumping bytes.
//   - A single line too large for one page is not shown whole:
//     only its first 2000 characters are shown (opencode's
//     EXCERPT_CHARS), with a note giving its size and the next
//     cursor pointing past it.
//
// Like opencode (tool/plugin/read.ts toModelContent), every text
// line is prefixed with its 1-based line number as
// "<n>: <content>". The prefix is for reference only — the edit
// tool's description tells the model to drop it when copying
// text from read output. Directory listings are not numbered,
// also like opencode.
func (e *realToolExecutor) runRead(path string, offset, limit int) (string, error) {
	if limit <= 0 {
		limit = readDefaultLines
	}
	if limit > readDefaultLines {
		limit = readDefaultLines
	}
	if offset <= 0 {
		offset = 1
	}
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(e.workdir, full)
	}
	info, err := os.Stat(full)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if info.IsDir() {
		entries, err := os.ReadDir(full)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", path, err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		if offset > len(entries) {
			return "", nil
		}
		end := offset - 1 + limit
		if end > len(entries) {
			end = len(entries)
		}
		var b strings.Builder
		for _, en := range entries[offset-1 : end] {
			kind := "file"
			if en.IsDir() {
				kind = "dir"
			}
			fmt.Fprintf(&b, "%s\t%s\n", kind, en.Name())
		}
		out := strings.TrimRight(b.String(), "\n")
		if end < len(entries) {
			out += fmt.Sprintf("\n[Output truncated. Continue reading with offset: %d]", end+1)
		}
		return out, nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	// A NUL byte anywhere in the file means binary (opencode
	// checks the bytes it reads for NUL and fails with
	// BinaryFileError): refuse with a clear error instead of
	// dumping bytes at the model.
	if bytes.IndexByte(data, 0) >= 0 {
		return "", fmt.Errorf("Cannot read binary file: %s", path)
	}
	lines := strings.Split(string(data), "\n")
	// A final newline ends the last physical line; it is not a
	// line of its own (opencode's read-filesystem counts it the
	// same way), so a file ending in "\n" has no phantom "N: "
	// line at the end.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if offset > len(lines) {
		return "", nil
	}
	// The page: lines[offset-1:], at most `limit` of them and at
	// most readMaxBytes of numbered output, keeping room for the
	// continuation trailer inside the cap (see readMaxBytes).
	// A line too large for a page on its own is shown as an
	// excerpt of its first readExcerptChars characters, and the
	// page ends there with the cursor past it.
	budget := readMaxBytes - readNextReserve
	var b strings.Builder
	kept := 0
	next := 0
	for i := offset - 1; i < len(lines) && kept < limit; i++ {
		line := lines[i]
		num := fmt.Sprintf("%d: ", i+1)
		cost := len(num) + len(line) + 1 // +1 for the newline
		if kept == 0 && cost > budget {
			// Oversized line: never returned whole (opencode's
			// OversizedLine). The excerpt counts in characters,
			// not bytes, so a multi-byte rune is never split.
			runes := []rune(line)
			excerpt := string(runes)
			if len(runes) > readExcerptChars {
				excerpt = string(runes[:readExcerptChars])
			}
			fmt.Fprintf(&b, "%d: [line %d is %s; only its first %s characters are shown below]\n%s", i+1, i+1, humanBytes(len(line)), readExcerptCharsLabel, excerpt)
			if i+1 < len(lines) {
				next = i + 2
			}
			kept++
			break
		}
		if kept > 0 && b.Len()+cost > budget {
			next = i + 1
			break
		}
		fmt.Fprintf(&b, "%s%s\n", num, line)
		kept++
	}
	if next == 0 && offset-1+kept < len(lines) {
		next = offset + kept
	}
	out := strings.TrimRight(b.String(), "\n")
	if next != 0 {
		out += fmt.Sprintf("\n[Output truncated. Continue reading with offset: %d]", next)
	}
	return out, nil
}

// humanBytes formats a byte count the way opencode's read.ts
// size() does: whole KB below 1 MB, one decimal MB above.
func humanBytes(n int) string {
	if n >= 1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(n)/1024/1024)
	}
	return fmt.Sprintf("%d KB", (n+1023)/1024)
}

// shellRunOptions are one shell call's options: the timeout
// (0 = the executor's, else the default) and whether to start
// in the background outright.
type shellRunOptions struct {
	timeout    time.Duration
	background bool
}

// runBash runs one command in the turn's persistent shell. The
// shellMu serializes shell calls of the turn: the shell is one
// process on one pipe, so two commands sent at once would
// interleave their output and markers. Other tools keep running
// in parallel while a shell command runs.
//
// A command that outlives its timeout is NOT killed (opencode's
// shell backgrounding, background.go): it keeps running in its
// own shell, the call returns the background notice, and the
// turn continues — the next command starts a fresh shell. A
// command started with background=true returns the notice at
// once, without waiting at all.
func (e *realToolExecutor) runBash(ctx context.Context, command string, opts shellRunOptions) (string, error) {
	e.shellMu.Lock()
	defer e.shellMu.Unlock()
	if e.shell == nil || e.shell.dead {
		sh, err := startPersistentShell(e.workdir)
		if err != nil {
			return "", fmt.Errorf("bash: could not start the shell: %w", err)
		}
		e.shell = sh
	}
	timeout := opts.timeout
	if timeout <= 0 {
		timeout = e.timeout
	}
	if timeout <= 0 {
		timeout = defaultBashTimeout
	}
	reg := e.backgroundRegistry()
	if opts.background {
		// Start in the background outright: send the command,
		// hand the shell to the job's collector, and return
		// the notice at once.
		job := reg.add(command, e.bgSessionID())
		if err := e.shell.startBackground(job); err != nil {
			e.shell = nil
			return "", fmt.Errorf("bash: could not start the shell command: %w", err)
		}
		e.shell = nil
		return backgroundNotice(job, 0, ""), nil
	}
	out, code, err := e.shell.run(ctx, command, timeout, reg, e.bgSessionID())
	if err != nil {
		var bgErr *shellBackgroundedError
		if errors.As(err, &bgErr) {
			// The shell belongs to the background job now;
			// the next command starts a fresh one. The turn
			// continues with the notice as the tool result.
			e.shell = nil
			return bgErr.notice, nil
		}
		return "", err
	}
	if code != 0 {
		out = strings.TrimRight(out, "\n") + fmt.Sprintf("\n(command exited with code %d)", code)
	}
	return out, nil
}

// --- persistent shell ------------------------------------------------------

// persistentShell is one system shell process (bash --noprofile
// --norc on Linux/macOS, PowerShell -NoProfile on Windows) whose
// stdin the executor writes to and whose merged stdout+stderr a
// reader goroutine drains into a line channel. Each command is
// followed by an echo of a unique end marker carrying the exit
// code, so run() knows exactly where the command's output ends —
// the marker is what makes cd, pipes and multi-line commands work
// through a single pipe.
type persistentShell struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines chan string
	done  chan struct{} // closed when the reader goroutine exits
	dead  bool
	seq   int
}

func startPersistentShell(workdir string) (*persistentShell, error) {
	var name string
	var args []string
	if runtime.GOOS == "windows" {
		name = "powershell"
		args = []string{"-NoLogo", "-NoProfile", "-Command", "-"}
	} else {
		name = "bash"
		args = []string{"--noprofile", "--norc"}
	}
	cmd := exec.Command(name, args...)
	cmd.Dir = workdir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// One pipe for stdout+stderr (merged, like a terminal): both
	// streams are drained by a single reader goroutine.
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return nil, err
	}
	pw.Close() // the child holds the write end now
	s := &persistentShell{
		cmd:   cmd,
		stdin: stdin,
		lines: make(chan string, 1024),
		done:  make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		defer close(s.lines)
		defer pr.Close()
		reader := bufio.NewReader(pr)
		for {
			line, err := reader.ReadString('\n')
			if line != "" {
				s.lines <- strings.TrimRight(line, "\r\n")
			}
			if err != nil {
				return
			}
		}
	}()
	return s, nil
}

// marker returns a fresh end marker for one command. The random
// suffix keeps a command's own output from ever matching it.
func (s *persistentShell) marker() string {
	s.seq++
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("__GOPENC0DE_END_%d_%x__", s.seq, rnd)
}

// splitMarkerLine finds the end marker in a shell output line.
// The marker echo lands on the same line as the command's last
// output when that output does not end with a newline (printf
// without \n, echo -n), so the marker is matched anywhere in
// the line, not only at its start — matching only the start
// hangs the command until its timeout. It returns the output
// before the marker, the exit code, and whether the marker was
// found. The marker carries a random suffix, so a command's own
// output cannot contain it.
func splitMarkerLine(line, marker string) (before string, code int, found bool) {
	i := strings.Index(line, marker+":")
	if i < 0 {
		return "", 0, false
	}
	code, _ = strconv.Atoi(line[i+len(marker)+1:])
	return line[:i], code, true
}

// shellBackgroundedError is the sentinel run() returns when a
// command moved to the background on timeout: the shell was NOT
// killed, the command keeps running in it, and notice is the
// tool result the turn continues with. runBash converts it into
// that result (a nil error).
type shellBackgroundedError struct {
	notice string
}

func (e *shellBackgroundedError) Error() string { return e.notice }

// markerCommand is the shell line that echoes the end marker with
// the command's exit code (bash: $?; PowerShell: $? /
// $LASTEXITCODE).
func markerCommand(marker string) string {
	if runtime.GOOS == "windows" {
		// $LASTEXITCODE is only set for native commands; $?
		// covers cmdlets too.
		return fmt.Sprintf("$code = if ($?) { 0 } else { $LASTEXITCODE }; Write-Output \"%s:$code\"", marker)
	}
	return fmt.Sprintf("echo \"%s:$?\"", marker)
}

// sendCommand writes one command plus its end marker to the
// shell.
func (s *persistentShell) sendCommand(command, marker string) error {
	if _, err := io.WriteString(s.stdin, command+"\n"+markerCommand(marker)+"\n"); err != nil {
		s.dead = true
		return fmt.Errorf("bash: could not write to the shell: %w", err)
	}
	return nil
}

// startBackground sends a command to the shell for a background
// job and detaches: the collector goroutine drains the output
// until the end marker and completes the job. It returns at once,
// without waiting for the command.
func (s *persistentShell) startBackground(job *backgroundJob) error {
	marker := s.marker()
	if err := s.sendCommand(job.command, marker); err != nil {
		return err
	}
	go s.collectUntilMarker(marker, job)
	return nil
}

// collectUntilMarker drains the shell's output for a backgrounded
// command until its end marker, then completes the job and closes
// the shell (the shell belongs to the job now — nobody else reads
// its lines). It runs in its own goroutine, detached from the
// turn's context: cancelling the turn does not kill a backgrounded
// command — opencode's background jobs outlive the call too.
// The job already holds the output collected before the timeout;
// collection continues from there, under the same caps.
func (s *persistentShell) collectUntilMarker(marker string, job *backgroundJob) {
	job.mu.Lock()
	out := append([]string{}, job.output...)
	truncated := job.truncated
	job.mu.Unlock()
	keptBytes := 0
	for _, l := range out {
		keptBytes += len(l) + 1
	}
	finish := func(code int, err error) {
		job.mu.Lock()
		job.output = out
		job.truncated = truncated
		job.done = true
		job.exitCode = code
		job.err = err
		job.mu.Unlock()
		if job.reg != nil {
			job.reg.complete(job)
		}
		s.close()
	}
	for {
		select {
		case <-s.done:
			finish(0, fmt.Errorf("bash: the shell exited while running: %s", firstLine(job.command)))
			return
		case line, ok := <-s.lines:
			if !ok {
				finish(0, fmt.Errorf("bash: the shell exited while running: %s", firstLine(job.command)))
				return
			}
			if before, code, found := splitMarkerLine(line, marker); found {
				// The marker echo lands on the same line as
				// the command's last output when that output
				// has no trailing newline: keep the part
				// before the marker as output.
				if before != "" {
					if len(out) >= bashMaxLines || keptBytes+len(before)+1 > bashMaxBytes {
						truncated = true
					} else {
						out = append(out, before)
						keptBytes += len(before) + 1
					}
				}
				finish(code, nil)
				return
			}
			if len(out) >= bashMaxLines || keptBytes+len(line)+1 > bashMaxBytes {
				truncated = true
				continue
			}
			out = append(out, line)
			keptBytes += len(line) + 1
		}
	}
}

// run sends one command and collects its output until the end
// marker, the timeout, or the context ends. Output is capped at
// bashMaxLines / bashMaxBytes (the shell keeps being drained past
// the cap so it stays in sync); the cap is reported in the result.
//
// On timeout the command is NOT killed (opencode's backgrounding):
// the shell is detached with the command still running in it — a
// collector goroutine finishes the job (background.go) — and run
// returns a *shellBackgroundedError carrying the notice the turn
// continues with. The caller must drop the shell (it belongs to
// the job now) and start a fresh one for the next command.
func (s *persistentShell) run(ctx context.Context, command string, timeout time.Duration, reg *backgroundRegistry, sessionID string) (string, int, error) {
	marker := s.marker()
	if err := s.sendCommand(command, marker); err != nil {
		return "", 0, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var out []string
	keptBytes := 0
	truncated := false
	for {
		select {
		case <-ctx.Done():
			s.kill()
			return "", 0, ctx.Err()
		case <-timer.C:
			if reg == nil {
				// No registry to hand the job to (a direct
				// shell use with no executor): the old
				// behaviour — kill it and report the timeout.
				s.kill()
				return "", 0, fmt.Errorf("bash: command timed out after %s: %s", timeout, firstLine(command))
			}
			// Background, don't kill: the command keeps
			// running in this shell, the collector drains it
			// to the job, and the turn continues with the
			// notice. The output so far rides in the job (and,
			// capped to 20 lines, in the notice).
			job := reg.add(command, sessionID)
			job.mu.Lock()
			job.output = append([]string{}, out...)
			job.truncated = truncated
			job.mu.Unlock()
			go s.collectUntilMarker(marker, job)
			soFar := out
			if len(soFar) > 20 {
				soFar = append(append([]string{}, soFar[:20]...), fmt.Sprintf("... (%d more lines)", len(out)-20))
			}
			return "", 0, &shellBackgroundedError{notice: backgroundNotice(job, timeout, strings.Join(soFar, "\n"))}
		case <-s.done:
			s.dead = true
			return "", 0, fmt.Errorf("bash: the shell exited while running: %s", firstLine(command))
		case line, ok := <-s.lines:
			if !ok {
				s.dead = true
				return "", 0, fmt.Errorf("bash: the shell exited while running: %s", firstLine(command))
			}
			if before, code, found := splitMarkerLine(line, marker); found {
				// The marker echo lands on the same line as
				// the command's last output when that output
				// has no trailing newline: keep the part
				// before the marker as output.
				if before != "" {
					if len(out) >= bashMaxLines || keptBytes+len(before)+1 > bashMaxBytes {
						truncated = true
					} else {
						out = append(out, before)
						keptBytes += len(before) + 1
					}
				}
				result := strings.Join(out, "\n")
				if truncated {
					result += fmt.Sprintf("\n... (output truncated: showing the first %d lines / %d bytes)", bashMaxLines, bashMaxBytes)
				}
				return result, code, nil
			}
			if len(out) >= bashMaxLines || keptBytes+len(line)+1 > bashMaxBytes {
				truncated = true
				continue
			}
			out = append(out, line)
			keptBytes += len(line) + 1
		}
	}
}

// kill stops the shell process; the reader goroutine then exits
// and run() reports the timeout/cancel instead of hanging.
func (s *persistentShell) kill() {
	s.dead = true
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_ = s.stdin.Close()
}

// close releases the shell (used when the executor is discarded).
func (s *persistentShell) close() {
	s.kill()
	if s.cmd != nil {
		_ = s.cmd.Wait()
	}
}

// firstLine is the command's first line, for error messages.
func firstLine(command string) string {
	if i := strings.Index(command, "\n"); i >= 0 {
		return strings.TrimSpace(command[:i])
	}
	return strings.TrimSpace(command)
}
