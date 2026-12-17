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

func toolDefinitions() []mcpproto.Tool {
	schema := func(s string) json.RawMessage { return json.RawMessage(s) }
	return []mcpproto.Tool{
		{
			Name:  "start_task",
			Title: "Start a coding task",
			Description: "Queue a coding task for the gopencode agent in the user's project. " +
				"Returns a task_id immediately; poll get_task for progress and the result. " +
				"The task runs visibly in a dedicated tab in the user's terminal, under their " +
				"/settings permission mode exactly like a local turn. Tasks from several clients " +
				"run one at a time in FIFO order, so a queued state is normal.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"prompt":{"type":"string","description":"The task for the agent, in full."},` +
				`"session_id":{"type":"string","description":"Optional: continue your own earlier session (the session_id a previous task returned)."}},` +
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
				"connected clients, queued/running tasks and idle state.",
			InputSchema: schema(`{"type":"object","properties":{},"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "Get gopencode status", ReadOnlyHint: true, IdempotentHint: true,
			},
		},
		{
			Name:        "list_sessions",
			Title:       "List sessions",
			Description: "Every open session/tab in gopencode, local and per-client, with model, mode and running state.",
			InputSchema: schema(`{"type":"object","properties":{},"additionalProperties":false}`),
			Annotations: &mcpproto.ToolAnnotations{
				Title: "List sessions", ReadOnlyHint: true, IdempotentHint: true,
			},
		},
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
		return s.toolListSessions()
	default:
		return mcpproto.ErrorResult("unknown tool: " + params.Name)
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
		"active_tasks":    st.ActiveTasks,
		"queued_tasks":    st.QueuedTasks,
		"idle":            st.Idle,
		"idle_after_s":    int(st.IdleAfter / time.Second),
		"last_activity":   st.LastActivity.Format(time.RFC3339),
		"started_at":      s.started.Format(time.RFC3339),
	})
}

func (s *server) toolListSessions() mcpproto.ToolResult {
	sessions := s.host.ListSessions()
	out := make([]map[string]any, 0, len(sessions))
	for _, info := range sessions {
		out = append(out, map[string]any{
			"id":          info.ID,
			"title":       info.Title,
			"directory":   info.Directory,
			"model":       info.Model,
			"mode":        info.Mode,
			"running":     info.Running,
			"active":      info.Active,
			"client_name": info.ClientName,
		})
	}
	return mcpproto.TextResult(map[string]any{
		"sessions": out,
		"clients":  s.clientList(),
	})
}
