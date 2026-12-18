package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/mcpproto"
	"github.com/ThowiLabs/gopencode/internal/module"
)

// The tool surface: asynchronous by design. Hosted MCP clients
// cut a single call off after tens of seconds, while a coding
// task runs for minutes, so start_task returns a task_id at once
// and get_task long-polls (at most 20 s per call). Several
// clients may be connected at once; their tasks queue FIFO in
// the host and each client only ever sees its own tasks —
// ownership is checked on every poll and cancel.
//
// Session controls (list_models, set_model, open_session,
// close_session, rename_session) act on any open tab — the
// calling client's own, another client's, or the local user's
// window: full access has no session-ownership restriction,
// and only a session that is not open is refused as "unknown
// session". There is no focus tool (a client never steals the
// user's view) and no delete tool. Sessions created for a
// client are temporary and separate from the human's durable
// sessions: not saved, not restored, capped at 10 open per
// client identity, and discarded on close. Acting in the
// human's window is different — that session persists, green
// client rows included. Every control is visible live in the TUI:
// a green trace row in the affected tab naming the acting
// client, and the strip naming the client and the action.
//
// Full access is not a setting: anyone with the URL and token
// has it. tools/list always carries the direct harness tools —
// shell/read/write/edit/apply_patch/glob/grep/list/webfetch/
// websearch, the host's own declarations — share_file
// (files.go), and the module tools the host offers (another
// enabled module's tools, e.g. the tunnels module's
// tunnel_start/list/stop/status, dispatched through the host
// seam so the modules never import each other). A direct call
// is synchronous, queued FIFO with tasks in the host, visible
// live as a green tool row in the
// client's tab, and runs with full access: no permission panel
// ever appears for remote work, whatever /settings says for
// local turns; the deny rules still win. share_file rides the
// same access (files.go): a temporary per-file-token download
// URL for one snapshot from the working directory, plus the MCP
// image block and a summary for an image. request_upload
// (upload.go) is its reverse: a temporary per-upload-token
// upload URL for one file the client wants to send into the
// working directory, with the bytes arriving over plain HTTP
// PUT, no size limit.

func baseToolDefinitions() []mcpproto.Tool {
	schema := func(s string) json.RawMessage { return json.RawMessage(s) }
	return []mcpproto.Tool{
		{
			Name:  "start_task",
			Title: "Start a coding task",
			Description: "Queue a coding task for the gopencode agent in the user's project. " +
				"Returns a task_id immediately; poll get_task for progress and the result. " +
				"The task runs visibly in a tab in the user's terminal, with full " +
				"access (no permission prompts; deny rules still apply). Tasks from several clients " +
				"run one at a time in FIFO order, so a queued state is normal. " +
				"Pass session_id to run in a specific tab — any tab from list_sessions, including " +
				"the user's current window (yours:false) or another client's tab: you have full " +
				"access to every session and do not need to open a new session to act. Omit " +
				"session_id to use your default tab, which is created on first use and recreated " +
				"if you closed it. Your own sessions are temporary: they are not saved, do not " +
				"survive a gopencode restart, and are capped at 10 open per client identity. " +
				"Work in the user's window persists with that human session.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"prompt":{"type":"string","description":"The task for the agent, in full."},` +
				`"session_id":{"type":"string","description":"Optional: run in this tab (any session_id from list_sessions, including the user's window with yours:false — full access). Omit for your default tab."}},` +
				`"required":["prompt"],"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Start a coding task", DestructiveHint: true, OpenWorldHint: true,
			},
		},
		{
			Name:  "get_task",
			Title: "Get task status and result",
			Description: "Poll one of your tasks: state (queued/running/done/error/cancelled), " +
				"queue position, current activity, and the final result when done. " +
				"Long-polls up to wait_seconds (default 20, max 20) for completion.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"task_id":{"type":"string","description":"The task_id start_task returned."},` +
				`"wait_seconds":{"type":"number","description":"How long to wait for completion, 0-20 seconds (default 20)."}},` +
				`"required":["task_id"],"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Get task status and result", ReadOnlyHint: true, IdempotentHint: true,
			},
		},
		{
			Name:        "cancel_task",
			Title:       "Cancel a task",
			Description: "Cancel one of your queued or running tasks. Cancelling a finished task reports its state unchanged.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"task_id":{"type":"string","description":"The task_id start_task returned."}},` +
				`"required":["task_id"],"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Cancel a task", DestructiveHint: true, IdempotentHint: true,
			},
		},
		{
			Name:  "get_status",
			Title: "Get gopencode status",
			Description: "The server and application status: working directory, model, permission mode, " +
				"full access for anyone with the URL (direct harness tools), connected clients, queued/running " +
				"tasks and idle state. Client-created sessions are temporary, separate from the user's " +
				"durable sessions, and capped at 10 open per client identity.",
			InputSchema: schema(`{"type":"object","properties":{},"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Get gopencode status", ReadOnlyHint: true, IdempotentHint: true,
			},
		},
		{
			Name:  "list_sessions",
			Title: "List sessions",
			Description: "Every open session/tab in gopencode, local and per-client, with model, mode and " +
				"running state. yours:true marks temporary tabs bound to you (not saved, gone on " +
				"restart, max 10 open for your identity); yours:false tabs — the user's own durable " +
				"window, other clients' temporary tabs — are equally available to you: full access, no " +
				"restriction. start_task, set_model, close_session and rename_session accept any " +
				"session_id listed here.",
			InputSchema: schema(`{"type":"object","properties":{},"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "List sessions", ReadOnlyHint: true, IdempotentHint: true,
			},
		},
		{
			Name:  "list_models",
			Title: "List models",
			Description: "The models you may select for any session (id provider/model, with its " +
				"provider), and which model each open session currently uses. Read-only.",
			InputSchema: schema(`{"type":"object","properties":{},"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "List models", ReadOnlyHint: true, IdempotentHint: true,
			},
		},
		{
			Name:  "set_model",
			Title: "Set a session's model",
			Description: "Change the model of any open session (session_id from list_sessions — your " +
				"own tab, another client's, or the user's window; model from list_models). Only that " +
				"session changes — the user's saved model preferences are never touched. A task already " +
				"running keeps its model; a queued task uses the new one when it starts. The change is " +
				"visible in the user's terminal.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"session_id":{"type":"string","description":"The session to change (any session_id from list_sessions — full access)."},` +
				`"model":{"type":"string","description":"Model id provider/model, from list_models."}},` +
				`"required":["session_id","model"],"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Set a session's model", IdempotentHint: true,
			},
		},
		{
			Name:  "open_session",
			Title: "Open a session tab",
			Description: "Open a new temporary tab bound to you, next to your default tab, without taking " +
				"the user's focus. Returns its session_id; pass it to start_task to run tasks there. " +
				"Client sessions are not saved and do not survive a gopencode restart. You may hold " +
				"at most 10 open sessions for your identity (default included); at the cap, reuse an " +
				"existing session or close one first. The new tab is visible in the user's terminal.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"title":{"type":"string","description":"Optional tab title (your name when omitted)."}},` +
				`"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Open a session tab",
			},
		},
		{
			Name:  "close_session",
			Title: "Close a session tab",
			Description: "Close any open tab (session_id from list_sessions — your own, another " +
				"client's, or the user's window; full access): its queued/running tasks " +
				"are cancelled and the tab leaves the strip. Closing a client-created temporary " +
				"session discards its history; closing the user's human tab keeps its stored " +
				"session. Closing your default tab is fine; your next task without session_id " +
				"recreates it.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"session_id":{"type":"string","description":"The session to close (any session_id from list_sessions — full access)."}},` +
				`"required":["session_id"],"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Close a session tab", DestructiveHint: true,
			},
		},
		{
			Name:        "rename_session",
			Title:       "Rename a session tab",
			Description: "Rename any open tab (session_id from list_sessions — your own, another client's, or the user's window; full access). The rename is visible in the user's terminal.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"session_id":{"type":"string","description":"The session to rename (any session_id from list_sessions — full access)."},` +
				`"title":{"type":"string","description":"The new tab title."}},` +
				`"required":["session_id","title"],"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Rename a session tab", IdempotentHint: true,
			},
		},
	}
}

// toolDefinitions is the tools/list answer: the base tools,
// share_file and request_upload, the module tools the host
// offers (another
// module's tools, tunnel_start and friends — collected and
// dispatched through the host, never imported), and the
// direct harness tools — always, for any connected client.
// Full access is not a setting.
func (s *server) toolDefinitions() []mcpproto.Tool {
	tools := baseToolDefinitions()
	tools = append(tools, shareFileTool(), requestUploadTool())
	for _, def := range s.host.ModuleTools() {
		tools = append(tools, mcpproto.Tool{
			Name:        def.Name,
			Title:       def.Title,
			Description: def.Description,
			InputSchema: def.InputSchema,
			Annotations: &mcpproto.ToolAnnotations{
				Title:           def.Title,
				ReadOnlyHint:    def.ReadOnly,
				DestructiveHint: def.Destructive,
				IdempotentHint:  def.Idempotent,
				OpenWorldHint:   def.OpenWorld,
			},
		})
	}
	for _, def := range s.host.DirectTools() {
		tools = append(tools, mcpproto.Tool{
			Name:        def.Name,
			Title:       "Direct " + def.Name,
			Description: def.Description,
			InputSchema: def.InputSchema,
			Annotations: &mcpproto.ToolAnnotations{
				Title:           "Direct " + def.Name,
				ReadOnlyHint:    def.ReadOnly,
				DestructiveHint: def.Destructive,
				OpenWorldHint:   def.OpenWorld,
			},
		})
	}
	return tools
}

// directToolNames is the direct surface the host offers, by
// name, for dispatch. The host derives it from the agent's
// declarations; the module always accepts it.
func (s *server) directToolNames() map[string]bool {
	names := map[string]bool{}
	for _, def := range s.host.DirectTools() {
		names[def.Name] = true
	}
	return names
}

// moduleToolNames is the module-tool surface the host offers,
// by name, for dispatch: tools another enabled module
// provides (the tunnels module's tunnel_start/list/stop/
// status), collected through the host so this module never
// imports the provider. A disabled or deleted provider's
// tools are absent here and from tools/list alike.
func (s *server) moduleToolNames() map[string]bool {
	names := map[string]bool{}
	for _, def := range s.host.ModuleTools() {
		names[def.Name] = true
	}
	return names
}

// toolModule runs one module-tool call through the host: the
// owning module executes it on this goroutine and traces it
// visibly itself (a green row naming the client); the answer
// is its text with the structured record beside it. No tab is
// created for the caller — a module tool is machine-level,
// not work in a client's tab — and it does not queue FIFO
// with tasks: it neither runs the agent nor touches the
// working directory.
func (s *server) toolModule(ctx context.Context, cl *client, name string, raw json.RawMessage) mcpproto.ToolResult {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	s.touch(module.ActivityDirect)
	result, err := s.host.CallModuleTool(ctx, module.ModuleToolRequest{
		Client: cl.info,
		Name:   name,
		Args:   raw,
	})
	s.touch(module.ActivityDirect)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	return mcpproto.ToolResult{
		Content:           []mcpproto.ContentPart{{Type: "text", Text: result.Text}},
		StructuredContent: result.Structured,
		IsError:           result.IsError,
	}
}

// handleCallTool dispatches one tools/call. With a progressToken
// the answer streams as SSE on the same response: progress
// notifications while the call waits, then the final JSON-RPC
// response. Without one, plain JSON.
func (s *server) handleCallTool(w http.ResponseWriter, r *http.Request, msg mcpproto.Message, cl *client) {
	var params mcpproto.CallToolParams
	if err := json.Unmarshal(msg.Params, &params); err != nil || params.Name == "" {
		writeRPC(w, mcpproto.ErrorMessage(msg.ID, mcpproto.CodeInvalidParams, "tools/call needs a tool name"))
		return
	}
	var progressToken json.RawMessage
	if params.Meta != nil {
		progressToken = params.Meta.ProgressToken
	}
	if len(progressToken) == 0 {
		result := s.callTool(r.Context(), cl, params, nil)
		writeRPC(w, mcpproto.ResultMessage(msg.ID, result))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		result := s.callTool(r.Context(), cl, params, nil)
		writeRPC(w, mcpproto.ResultMessage(msg.ID, result))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	progress := func(done, total float64, message string) {
		note := mcpproto.Notification("notifications/progress", mcpproto.ProgressParams{
			ProgressToken: progressToken,
			Progress:      done,
			Total:         total,
			Message:       message,
		})
		data, err := json.Marshal(note)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
		flusher.Flush()
	}
	result := s.callTool(r.Context(), cl, params, progress)
	data, err := json.Marshal(mcpproto.ResultMessage(msg.ID, result))
	if err == nil {
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
		flusher.Flush()
	}
}

type progressFunc func(done, total float64, message string)

func (s *server) callTool(ctx context.Context, cl *client, params mcpproto.CallToolParams, progress progressFunc) mcpproto.ToolResult {
	switch params.Name {
	case "start_task":
		return s.toolStartTask(cl, params.Arguments)
	case "get_task":
		return s.toolGetTask(ctx, cl, params.Arguments, progress)
	case "cancel_task":
		return s.toolCancelTask(cl, params.Arguments)
	case "get_status":
		return s.toolGetStatus()
	case "list_sessions":
		return s.toolListSessions(cl)
	case "list_models":
		return s.toolListModels(cl, params.Arguments)
	case "set_model":
		return s.toolSetModel(cl, params.Arguments)
	case "open_session":
		return s.toolOpenSession(cl, params.Arguments)
	case "close_session":
		return s.toolCloseSession(cl, params.Arguments)
	case "rename_session":
		return s.toolRenameSession(cl, params.Arguments)
	case "share_file":
		return s.toolShareFile(ctx, cl, params.Arguments, progress)
	case "request_upload":
		return s.toolRequestUpload(ctx, cl, params.Arguments, progress)
	default:
		// Module tools (another module's, through the host)
		// and the direct harness tools are always available
		// to a connected client; anything else is unknown.
		if s.moduleToolNames()[params.Name] {
			return s.toolModule(ctx, cl, params.Name, params.Arguments)
		}
		if s.directToolNames()[params.Name] {
			return s.toolDirect(ctx, cl, params.Name, params.Arguments, progress)
		}
		return mcpproto.ErrorResult("unknown tool: " + params.Name)
	}
}

// toolDirect runs one direct call through the
// host: session_id is lifted out of the arguments (the tool's
// own arguments go to the executor untouched), the call queues
// FIFO with tasks in the client's own tab, and the answer is
// the tool's text with the structured form beside it (output,
// diff when the tool made one, session). A tool-level failure
// (permission denied, tool error) is an isError result carrying
// the same text the green row shows; a call that never ran
// (unknown/foreign session) is an error result too. Progress
// notifications stream while it queues/executes, when the
// client asked for them. The request context cancels the call:
// a disconnect drops a queued call and interrupts a running
// one, in the host.
func (s *server) toolDirect(ctx context.Context, cl *client, name string, raw json.RawMessage, progress progressFunc) mcpproto.ToolResult {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	var argMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &argMap); err != nil || argMap == nil {
		return mcpproto.ErrorResult("invalid arguments: " + name + " arguments must be a JSON object")
	}
	sessionID := ""
	if named, ok := argMap["session_id"]; ok {
		delete(argMap, "session_id")
		if err := json.Unmarshal(named, &sessionID); err != nil {
			return mcpproto.ErrorResult("invalid arguments: session_id must be a string")
		}
		restripped, err := json.Marshal(argMap)
		if err != nil {
			return mcpproto.ErrorResult(err.Error())
		}
		raw = restripped
	}
	s.touch(module.ActivityDirect)
	type outcome struct {
		result module.DirectToolResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := s.host.DirectTool(ctx, module.DirectToolRequest{
			Client:    cl.info,
			SessionID: sessionID,
			Name:      name,
			Args:      raw,
		})
		done <- outcome{result, err}
	}()
	var ticker *time.Ticker
	var tick <-chan time.Time
	if progress != nil {
		progress(0, 0, "queued: "+name)
		ticker = time.NewTicker(2 * time.Second)
		tick = ticker.C
		defer ticker.Stop()
	}
	started := time.Now()
	var out outcome
wait:
	for {
		select {
		case out = <-done:
			break wait
		case <-tick:
			progress(time.Since(started).Seconds(), 0, "running: "+name)
		}
	}
	s.touch(module.ActivityDirect)
	if out.err != nil {
		return mcpproto.ErrorResult(out.err.Error())
	}
	s.mu.Lock()
	cl.sessionID = out.result.SessionID
	s.mu.Unlock()
	structured := map[string]any{
		"tool":       name,
		"session_id": out.result.SessionID,
		"output":     out.result.Text,
		"is_error":   out.result.IsError,
	}
	if out.result.Diff != "" {
		structured["diff"] = out.result.Diff
	}
	rawStructured, err := json.Marshal(structured)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	return mcpproto.ToolResult{
		Content:           []mcpproto.ContentPart{{Type: "text", Text: out.result.Text}},
		StructuredContent: rawStructured,
		IsError:           out.result.IsError,
	}
}

// decodeArgs strictly decodes a tool's arguments object.
func decodeArgs(raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("invalid arguments: %v", err)
	}
	return nil
}

func (s *server) toolStartTask(cl *client, raw json.RawMessage) mcpproto.ToolResult {
	var args struct {
		Prompt    string `json:"prompt"`
		SessionID string `json:"session_id"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if strings.TrimSpace(args.Prompt) == "" {
		return mcpproto.ErrorResult("prompt is required")
	}
	if len([]rune(args.Prompt)) > maxPromptChars {
		return mcpproto.ErrorResult(fmt.Sprintf("prompt is too long (max %d characters)", maxPromptChars))
	}
	// The registry counts the task before it is queued, so a
	// registry write failure fails the call with no task
	// behind it; a host refusal rolls the count back. An
	// identity with no entry (never initialized, or forgotten
	// while connected) counts nothing.
	if err := s.store.CountAgentTask(cl.info.ID); err != nil {
		return mcpproto.ErrorResult("recording linked agent task: " + err.Error())
	}
	// The task is detached from this call: a client disconnect
	// cancels the call, never the task. The host call itself is
	// bounded so a wedged TUI cannot hang the handler forever.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	handle, err := s.host.StartTask(ctx, module.TaskRequest{
		Client:    cl.info,
		Prompt:    args.Prompt,
		SessionID: args.SessionID,
	})
	if err != nil {
		s.store.UncountAgentTask(cl.info.ID)
		return mcpproto.ErrorResult(err.Error())
	}
	s.mu.Lock()
	s.taskOwner[handle.ID] = cl.info.ID
	cl.sessionID = handle.SessionID
	s.mu.Unlock()
	s.touch(module.ActivityTask)
	st, _ := s.host.TaskStatus(handle.ID)
	return mcpproto.TextResult(map[string]any{
		"task_id":        handle.ID,
		"session_id":     handle.SessionID,
		"state":          handle.State,
		"queue_position": st.QueuePosition,
	})
}

// ownedTask resolves a task id for a client: unknown and foreign
// tasks are indistinguishable, so ids leak nothing across
// clients.
func (s *server) ownedTask(cl *client, taskID string) (module.TaskStatus, bool) {
	s.mu.Lock()
	owner, ok := s.taskOwner[taskID]
	s.mu.Unlock()
	if !ok || owner != cl.info.ID {
		return module.TaskStatus{}, false
	}
	return s.host.TaskStatus(taskID)
}

func (s *server) toolGetTask(ctx context.Context, cl *client, raw json.RawMessage, progress progressFunc) mcpproto.ToolResult {
	var args struct {
		TaskID      string   `json:"task_id"`
		WaitSeconds *float64 `json:"wait_seconds"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if args.TaskID == "" {
		return mcpproto.ErrorResult("task_id is required")
	}
	if _, ok := s.ownedTask(cl, args.TaskID); !ok {
		return mcpproto.ErrorResult("unknown task")
	}
	wait := defaultWaitSecs * time.Second
	if args.WaitSeconds != nil {
		wait = time.Duration(*args.WaitSeconds * float64(time.Second))
	}
	if wait < 0 {
		wait = 0
	}
	if wait > maxWaitSeconds*time.Second {
		wait = maxWaitSeconds * time.Second
	}
	// Long-poll in slices so progress can stream; the request
	// context cancels the wait, never the task.
	if progress != nil {
		if st, ok := s.host.TaskStatus(args.TaskID); ok {
			progress(0, wait.Seconds(), taskActivityText(st))
		}
	}
	deadline := time.Now().Add(wait)
	var st module.TaskStatus
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			st, _ = s.host.TaskStatus(args.TaskID)
			break
		}
		slice := remaining
		if progress != nil && slice > 2*time.Second {
			slice = 2 * time.Second
		}
		var ok bool
		st, ok = s.host.WaitTask(ctx, args.TaskID, slice)
		if !ok {
			return mcpproto.ErrorResult("unknown task")
		}
		if st.Terminal() || ctx.Err() != nil {
			break
		}
		if progress != nil {
			elapsed := wait - time.Until(deadline)
			progress(elapsed.Seconds(), wait.Seconds(), taskActivityText(st))
		}
	}
	return mcpproto.TextResult(taskAnswer(st))
}

func taskActivityText(st module.TaskStatus) string {
	if st.Activity != "" {
		return st.Activity
	}
	return st.State
}

// taskAnswer is the wire shape of a task snapshot. The result is
// bounded; truncation is announced, never silent.
func taskAnswer(st module.TaskStatus) map[string]any {
	result := st.Result
	truncated := false
	if runes := []rune(result); len(runes) > maxResultChars {
		result = string(runes[:maxResultChars]) + "\n\n[result truncated]"
		truncated = true
	}
	answer := map[string]any{
		"task_id":        st.ID,
		"session_id":     st.SessionID,
		"state":          st.State,
		"queue_position": st.QueuePosition,
		"activity":       st.Activity,
		"result":         result,
		"error":          st.Error,
		"truncated":      truncated,
		"created_at":     st.CreatedAt.Format(time.RFC3339),
	}
	if !st.StartedAt.IsZero() {
		answer["started_at"] = st.StartedAt.Format(time.RFC3339)
	}
	if !st.FinishedAt.IsZero() {
		answer["finished_at"] = st.FinishedAt.Format(time.RFC3339)
	}
	return answer
}

func (s *server) toolCancelTask(cl *client, raw json.RawMessage) mcpproto.ToolResult {
	var args struct {
		TaskID string `json:"task_id"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if args.TaskID == "" {
		return mcpproto.ErrorResult("task_id is required")
	}
	if _, ok := s.ownedTask(cl, args.TaskID); !ok {
		return mcpproto.ErrorResult("unknown task")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, ok, err := s.host.CancelTask(ctx, args.TaskID)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if !ok {
		return mcpproto.ErrorResult("unknown task")
	}
	s.touch(module.ActivityTask)
	return mcpproto.TextResult(taskAnswer(st))
}

func (s *server) toolGetStatus() mcpproto.ToolResult {
	st := s.status()
	host := s.host.Status()
	tunnel := "disabled"
	if s.cfg.Tunnel {
		switch {
		case st.PublicURL != "":
			tunnel = "up"
		case st.Message != "":
			tunnel = "failed"
		default:
			tunnel = "starting"
		}
	}
	return mcpproto.TextResult(map[string]any{
		"running":         st.Running,
		"full_control":    true,
		"address":         st.Address,
		"url":             st.URL,
		"public_url":      st.PublicURL,
		"tunnel":          tunnel,
		"tunnel_message":  st.Message,
		"working_dir":     host.WorkingDir,
		"model":           host.Model,
		"provider":        host.Provider,
		"permission_mode": host.PermissionMode,
		"clients":         s.clientList(),
		// The host's counts cover direct calls too (one
		// remote action at a time, queued FIFO together).
		"active_tasks":  host.ActiveTasks,
		"queued_tasks":  host.QueuedTasks,
		"idle":          st.Idle,
		"idle_after_s":  int(st.IdleAfter / time.Second),
		"last_activity": st.LastActivity.Format(time.RFC3339),
		"started_at":    s.started.Format(time.RFC3339),
	})
}

func (s *server) toolListSessions(cl *client) mcpproto.ToolResult {
	sessions := s.host.ListSessions(cl.info)
	// client_name is the owner's display name: the registry
	// is current even for a tab whose owner has not acted
	// since a rename (the host snapshot refreshes on action).
	displayByID := map[string]string{}
	for _, rec := range s.store.Agents() {
		displayByID[rec.ID] = rec.displayName()
	}
	out := make([]map[string]any, 0, len(sessions))
	for _, info := range sessions {
		clientName := info.ClientName
		if display, ok := displayByID[info.ClientID]; ok {
			clientName = display
		}
		out = append(out, map[string]any{
			"id":          info.ID,
			"title":       info.Title,
			"directory":   info.Directory,
			"model":       info.Model,
			"mode":        info.Mode,
			"running":     info.Running,
			"active":      info.Active,
			"client_name": clientName,
			// yours marks tabs bound to the caller — pure
			// information, not a permission boundary: every
			// listed session accepts the caller's tasks and
			// controls. The owner's client id itself is never
			// reported (it is a credential of a sort).
			"yours": info.ClientID != "" && info.ClientID == cl.info.ID,
		})
	}
	return mcpproto.TextResult(map[string]any{
		"sessions": out,
		"clients":  s.clientList(),
	})
}

// hostCallCtx bounds one host call, like start_task's: a wedged
// TUI cannot hang the handler forever.
func hostCallCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

func (s *server) toolListModels(cl *client, raw json.RawMessage) mcpproto.ToolResult {
	var args struct{}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	ctx, cancel := hostCallCtx()
	defer cancel()
	catalog, err := s.host.ListModels(ctx, cl.info)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	usedBy := map[string][]string{}
	yours := make([]map[string]any, 0, len(catalog.Sessions))
	for _, info := range catalog.Sessions {
		usedBy[info.Model] = append(usedBy[info.Model], info.ID)
		yours = append(yours, map[string]any{
			"id":      info.ID,
			"title":   info.Title,
			"model":   info.Model,
			"running": info.Running,
			"active":  info.Active,
		})
	}
	models := make([]map[string]any, 0, len(catalog.Models))
	for _, model := range catalog.Models {
		used := usedBy[model.ID]
		if used == nil {
			used = []string{}
		}
		models = append(models, map[string]any{
			"id":       model.ID,
			"provider": model.Provider,
			"used_by":  used,
		})
	}
	return mcpproto.TextResult(map[string]any{
		"models":   models,
		"sessions": yours,
	})
}

func (s *server) toolSetModel(cl *client, raw json.RawMessage) mcpproto.ToolResult {
	var args struct {
		SessionID string `json:"session_id"`
		Model     string `json:"model"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if args.SessionID == "" {
		return mcpproto.ErrorResult("session_id is required")
	}
	if strings.TrimSpace(args.Model) == "" {
		return mcpproto.ErrorResult("model is required")
	}
	ctx, cancel := hostCallCtx()
	defer cancel()
	info, err := s.host.SetModel(ctx, cl.info, args.SessionID, args.Model)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	s.touch(module.ActivityClient)
	return mcpproto.TextResult(map[string]any{
		"session_id": info.ID,
		"title":      info.Title,
		"model":      info.Model,
	})
}

func (s *server) toolOpenSession(cl *client, raw json.RawMessage) mcpproto.ToolResult {
	var args struct {
		Title string `json:"title"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	ctx, cancel := hostCallCtx()
	defer cancel()
	info, err := s.host.OpenSession(ctx, cl.info, args.Title)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	s.touch(module.ActivityClient)
	return mcpproto.TextResult(map[string]any{
		"session_id": info.ID,
		"title":      info.Title,
		"model":      info.Model,
	})
}

func (s *server) toolCloseSession(cl *client, raw json.RawMessage) mcpproto.ToolResult {
	var args struct {
		SessionID string `json:"session_id"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if args.SessionID == "" {
		return mcpproto.ErrorResult("session_id is required")
	}
	ctx, cancel := hostCallCtx()
	defer cancel()
	info, err := s.host.CloseSession(ctx, cl.info, args.SessionID)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	s.touch(module.ActivityClient)
	return mcpproto.TextResult(map[string]any{
		"session_id": info.ID,
		"title":      info.Title,
		"closed":     true,
	})
}

func (s *server) toolRenameSession(cl *client, raw json.RawMessage) mcpproto.ToolResult {
	var args struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if args.SessionID == "" {
		return mcpproto.ErrorResult("session_id is required")
	}
	if strings.TrimSpace(args.Title) == "" {
		return mcpproto.ErrorResult("title is required")
	}
	ctx, cancel := hostCallCtx()
	defer cancel()
	info, err := s.host.RenameSession(ctx, cl.info, args.SessionID, args.Title)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	s.touch(module.ActivityClient)
	return mcpproto.TextResult(map[string]any{
		"session_id": info.ID,
		"title":      info.Title,
	})
}
