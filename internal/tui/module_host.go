package tui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	lipgloss "charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
	"github.com/ThowiLabs/gopencode/internal/version"
)

// The host bridge for non-provider modules (internal/module's
// TaskHost): the TUI side of a server module. The module runs on
// its own goroutines (HTTP handlers) and never imports this
// package; every call that touches sessions is marshalled onto
// the Bubble Tea update loop through a request channel, exactly
// like the permission gate and the browser-login wait. Task
// snapshots are the exception: they live behind a mutex so a
// long-poll never queues behind the UI.
//
// Clients are first-class and plural: each connected client gets
// its own default tab (created without stealing focus), may open
// more tabs of its own, and owns its tasks. Full access means
// full access: a client may also act in any other open tab —
// the local user's window, another client's tab — by naming its
// session id (start a task, direct call, share, upload, change
// model, rename, close); only a session that is not open is
// refused as unknown. There is no focus or delete-row control.
// Acting in a foreign tab never rebinds or re-stamps it: the
// tab keeps its owner and origin, and the acting client is
// named on every row, trace and strip phrase it leaves there.
// Execution serializes FIFO across clients —
// the permission/question panels are singleton, so two remote
// turns at once could steal each other's prompt — but start_task
// never fails busy: it queues. A remote turn is an ordinary turn
// in that tab (startAgentLoopFor), so it is visible live and
// runs with full access — no
// permission panel ever appears for remote work, whatever
// /settings says for local turns; the token is the only gate.
// The deny rules still win, exactly like a local full-access
// turn. Nothing here invents a server permission mode.
//
// Visibility is total, never a generic "task running": the
// client's tab and messages carry its origin (name snapshot +
// channel kind, generic host machinery — no module types), so
// its messages render green with a "ChatGPT · MCP" label, its
// tab shows a green spinner/dot, the strip names the client and
// its current action (queued tasks included, without putting
// the queued prompt in the transcript early), and cancelling a
// task leaves a green system row in its tab. Session controls
// are just as visible: opening a tab, changing its model or
// renaming it leaves a green system row in that tab, closing
// one names itself on the strip (and in another of the client's
// tabs when it has one), and no control ever steals focus. The
// origin is display-only. Sessions created for a client are
// currently temporary and separate from human sessions (the
// clientSessionsPersist policy in persist.go); acting in the
// human's window still persists there, green rows included.
// Deleting a server module leaves the marking inert (no client
// ever stamps it again).
//
// Full access is not a setting: anyone with the URL and token
// may call a bounded set of harness tools directly. The host
// machinery stays generic: a direct call is queued FIFO with
// remote tasks (one remote action at a time), then run through
// exactly the executor construction a turn uses —
// newRealToolExecutor with makePolicyAsk over full access, the
// call's own permission gate armed with waitPermAskCmd (never
// consulted: deny rules win, nothing else prompts) — so deny
// rules win and no panel ever opens. Its green tool row is in
// the client's tab before it executes, the strip names client
// and action while it runs, and the session never fakes
// turn-running: a remote-activity state arms the spinner/second
// ticks only while the call lives. The row has no toolCallID, so
// the agent never sees direct calls in its history, and direct
// edits are not covered by /rewind (no turn, no checkpoint).
//
// Sharing a file out (ShareFile) rides the same FIFO and the
// same green-row machinery as a direct call — it is one more
// remote action, named on the strip while it runs — but its
// executor is the snapshot in module_share.go: path confined
// to the working directory after symlinks, the read deny
// rules for sensitive files, then full access through its own
// "share_file" action (deny wins, nothing prompts). The
// temporary link itself (registry, per-file token, expiry) is
// the module's; the host only hands it the snapshot bytes.

// dialogModuleCommand is the module-command result dialog (the
// /start-mcp URL dialog and the /modules status view): a
// gopencode-only kind above 100, like the module usage and
// browser-login dialogs. Esc closes only the dialog; it never
// stops a server the command started.
const dialogModuleCommand dialogKind = 103

// moduleCommandDialogState is the open module-command dialog:
// the lines to show and the copyable value (a URL with its token)
// with the Copy link button state, following the browser-login
// dialog's pattern. keyActions are the module's declared dialog
// keys; armedKeyAction is the Confirm key action armed by a
// first press — only the same key again dispatches it, any
// other key (Esc included, which then closes) disarms.
type moduleCommandDialogState struct {
	moduleID       string
	dialogID       string // CommandDialog.ID, for Activity refreshes
	title          string
	lines          []string
	copyText       string
	copyLabel      string
	copyFocus      bool // Tab focus: true = Copy link, false = Close
	copied         bool
	copyFailed     bool
	keyActions     []module.DialogKeyAction
	armedKeyAction string
	// returnList is the list this dialog opened over
	// (CommandResult.Dialog + List): closing returns to it,
	// refreshed through its RefreshAction.
	returnList *moduleListDialogState
	returnSel  int
}

// dialogModuleList is a module's interactive list dialog (the
// /tunnels list): the /modules list-dialog pattern with rows
// the module owns. Enter copies the row's value or runs its
// action, x stops/removes, Esc closes only the dialog.
const dialogModuleList dialogKind = 104

// moduleListDialogState is the open module list dialog: the
// module's last snapshot (replaced by Activity events and by
// action results, selection kept) and the copy outcome.
// deleteArmed is the row id armed for a two-step delete
// (ListDialog.ConfirmDelete, the /login pattern): the first
// delete press arms it, the second dispatches; moving the
// selection or Esc disarms, and a refreshed snapshot starts
// disarmed.
type moduleListDialogState struct {
	moduleID    string
	dialog      module.ListDialog
	copied      bool
	copyFailed  bool
	deleteArmed string
}

// moduleTaskRecord is one remote task. status is read from
// module goroutines (TaskStatus/WaitTask) and written only on the
// update loop; done closes exactly once at the terminal state.
type moduleTaskRecord struct {
	mu     sync.Mutex
	status module.TaskStatus
	// client is the acting client, named on the prompt's green
	// origin, the cancel trace and the strip — the task may run
	// in a tab the client does not own (the user's window,
	// another client's tab), so the tab's owner is not who acted.
	client     module.ClientInfo
	startIndex int // transcript index the turn's messages start at
	done       chan struct{}
	// seq is the remote-action arrival order, shared with
	// direct calls, so tasks and direct calls serialize in
	// one strict FIFO.
	seq int64
}

// moduleDirectRecord is one direct call. It is
// created on the update loop when the host accepts the call,
// queued FIFO with remote tasks, and executed on its own
// goroutine once it reaches the head; reply (buffered) carries
// the outcome back to the waiting module handler exactly once.
// ctx is the caller's context (a client disconnect cancels the
// call); cancel interrupts the executor once running.
type moduleDirectRecord struct {
	seq       int64
	client    module.ClientInfo
	sessionID string
	name      string
	args      json.RawMessage
	summary   string
	ctx       context.Context
	cancel    context.CancelFunc
	gate      *permissionGate
	reply     chan moduleDirectOutcome
	// share is non-nil for a ShareFile action riding this
	// queue (name is "share_file"); its outcome goes to
	// shareReply instead of reply.
	share      *module.ShareFileRequest
	shareReply chan moduleShareOutcome
	// upload is non-nil for a RequestUpload action riding
	// this queue (name is "request_upload"); its outcome
	// goes to uploadReply instead of reply.
	upload      *module.RequestUploadRequest
	uploadReply chan moduleUploadOutcome
	// finished is set on the update loop when the outcome is
	// delivered, so a late executor result or a second cancel
	// never replies twice.
	finished bool
}

type moduleDirectOutcome struct {
	result module.DirectToolResult
	err    error
}

type moduleShareOutcome struct {
	result module.ShareFileResult
	err    error
}

type moduleUploadOutcome struct {
	result module.RequestUploadResult
	err    error
}

// moduleDirectDoneMsg carries a finished direct call's executor
// result back onto the update loop, which completes its green
// tool row, persists the session and starts the next queued
// remote action.
type moduleDirectDoneMsg struct {
	rec    *moduleDirectRecord
	result ToolResult
	// share is the snapshot of a finished ShareFile action
	// (nil for a direct call, and on a share error).
	share *module.ShareFileResult
	// upload is the reservation of a finished RequestUpload
	// action (nil for a direct call, and on an upload error).
	upload *module.RequestUploadResult
	err    error
}

func (r *moduleTaskRecord) snapshot() module.TaskStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *moduleTaskRecord) update(fn func(*module.TaskStatus)) {
	r.mu.Lock()
	fn(&r.status)
	r.mu.Unlock()
}

// finish moves the task to a terminal state exactly once.
func (r *moduleTaskRecord) finish(state, result, errText string) module.TaskStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status.Terminal() {
		return r.status
	}
	r.status.State = state
	r.status.Result = result
	r.status.Error = errText
	r.status.Activity = ""
	r.status.QueuePosition = 0
	r.status.FinishedAt = time.Now()
	close(r.done)
	return r.status
}

// moduleHostState is shared across Model copies (Model is passed
// by value): the request/activity channels, the task records,
// and the client/session/queue bookkeeping. queue, activeID and
// the client maps are touched only on the update loop; tasks is
// guarded by mu because snapshots are read off-loop.
type moduleHostState struct {
	requests chan moduleHostRequest
	activity chan module.ActivityEvent

	mu    sync.Mutex
	tasks map[string]*moduleTaskRecord
	// disabled mirrors Model.disabledModules for off-loop
	// readers (a serving module asking the host for module
	// tools on its HTTP goroutine): the update loop syncs it
	// on every taskHost() hand-out and on every toggle, and
	// readers take mu. Model.disabledModules stays the
	// loop's own copy.
	disabled map[string]bool

	queue    []string // task ids, FIFO; head may wait on a local turn
	activeID string   // the running remote task, "" when none
	// Direct calls queue beside tasks in the same
	// FIFO (seq orders the two heads; one remote action runs
	// at a time, so activeID and activeDirect are never both
	// set). nextSeq mints the arrival order.
	directQueue  []*moduleDirectRecord
	activeDirect *moduleDirectRecord
	nextSeq      int64
	// directDone carries finished direct calls from the
	// executor goroutine to the waiting command. Per host
	// state, so a stale completion can never be consumed by
	// another Model; exactly one wait reads it at a time
	// (one direct call runs at a time, and handling a
	// completion that starts the next call arms the next wait).
	directDone chan moduleDirectDoneMsg
	// clientSessions is each client's set of open tabs;
	// clientDefault is the one tab EnsureClient and a task
	// without a session use (recreated after it closes, even
	// while extra tabs stay open). sessionClients
	// (session -> client) is the ownership source of truth:
	// every control checks it, never the client's word.
	clientSessions map[string]map[string]bool
	clientDefault  map[string]string
	sessionClients map[string]module.ClientInfo
	// lastControl is the latest session-control action, named
	// on the strip for a few seconds so opening/closing/
	// renaming a tab or changing its model is seen live even
	// from another tab. It expires on its own; the idle row
	// and its no-tick rest state are unchanged.
	lastControlClient string
	lastControlText   string
	lastControlAt     time.Time
}

func newModuleHostState() *moduleHostState {
	return &moduleHostState{
		requests:       make(chan moduleHostRequest, 64),
		activity:       make(chan module.ActivityEvent, 64),
		directDone:     make(chan moduleDirectDoneMsg, 4),
		tasks:          map[string]*moduleTaskRecord{},
		clientSessions: map[string]map[string]bool{},
		clientDefault:  map[string]string{},
		sessionClients: map[string]module.ClientInfo{},
	}
}

// ensureModuleHost returns the shared host state, creating it on
// first use (New creates it up front; a hand-built Model in tests
// gets it here).
func (m *Model) ensureModuleHost() *moduleHostState {
	if m.moduleHost == nil {
		m.moduleHost = newModuleHostState()
	}
	return m.moduleHost
}

// syncDisabledModules mirrors the loop's disabled set into
// the shared host state for off-loop readers. Called on the
// update loop only (taskHost hand-out, /modules toggle).
func (m *Model) syncDisabledModules() {
	state := m.ensureModuleHost()
	state.mu.Lock()
	state.disabled = make(map[string]bool, len(m.disabledModules))
	for id, off := range m.disabledModules {
		if off {
			state.disabled[id] = true
		}
	}
	state.mu.Unlock()
}

// moduleTaskHost is the module.TaskHost handed to server modules.
// modules is the registry (immutable after startup) and cwd the
// working directory at hand-out, both captured so the host can
// collect and dispatch module tools from a serving module's
// goroutine without touching Model state; everything session-
// shaped still marshals onto the update loop.
type moduleTaskHost struct {
	state   *moduleHostState
	modules *module.Registry
	cwd     string
}

func (m *Model) taskHost() module.TaskHost {
	m.syncDisabledModules()
	return moduleTaskHost{state: m.ensureModuleHost(), modules: m.modules, cwd: m.cwd}
}

func (h moduleTaskHost) moduleDisabled(id string) bool {
	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	return h.state.disabled[id]
}

// moduleListenPorts are the loopback ports enabled server
// modules other than excludeID are listening on right now,
// from their Status snapshots (mutex reads, safe off-loop).
// A module that forwards a local port publicly must refuse
// these (StartOptions.ModuleListenPorts).
func (h moduleTaskHost) moduleListenPorts(excludeID string) []int {
	if h.modules == nil {
		return nil
	}
	var ports []int
	for _, sm := range h.modules.ServerModules() {
		if sm.ID() == excludeID || h.moduleDisabled(sm.ID()) {
			continue
		}
		st := sm.Status()
		if !st.Running {
			continue
		}
		if port := listenPortOf(st.Address); port > 0 {
			ports = append(ports, port)
		}
	}
	return ports
}

// listenPortOf extracts the port from a "127.0.0.1:8765"
// listen address (0 when unparseable).
func listenPortOf(address string) int {
	i := strings.LastIndexByte(address, ':')
	if i < 0 {
		return 0
	}
	port := 0
	for _, r := range address[i+1:] {
		if r < '0' || r > '9' {
			return 0
		}
		port = port*10 + int(r-'0')
	}
	if port < 1 || port > 65535 {
		return 0
	}
	return port
}

// startOptions builds the host facts for one module dispatch:
// config dir, working directory, version, and the ports other
// modules listen on (the deny list for a forwarding module).
func (h moduleTaskHost) startOptions(excludeID string) module.StartOptions {
	return module.StartOptions{
		ConfigDir:         configDir(),
		WorkingDir:        h.cwd,
		AppVersion:        version.Version,
		ModuleListenPorts: h.moduleListenPorts(excludeID),
		ModuleDisabled:    h.moduleDisabled(excludeID),
	}
}

// startOptionsFor is startOptions for a dispatch originating
// on the update loop (a command, a settings screen, a list
// action): it adds the open-tabs snapshot, because those
// dispatches run on the loop and must not call host methods
// that marshal back onto it to read tab state.
func (m *Model) startOptionsFor(host moduleTaskHost, excludeID string) module.StartOptions {
	opts := host.startOptions(excludeID)
	opts.Sessions = m.listSessionInfos()
	return opts
}

// ModuleTools collects the tool definitions of enabled tool-
// provider modules, in registration order. Safe off-loop: the
// registry is immutable and the disabled set is the synced
// mirror.
func (h moduleTaskHost) ModuleTools() []module.ModuleToolDef {
	if h.modules == nil {
		return nil
	}
	var out []module.ModuleToolDef
	for _, tp := range h.modules.ToolProviders() {
		if h.moduleDisabled(tp.ID()) {
			continue
		}
		out = append(out, tp.Tools()...)
	}
	return out
}

// CallModuleTool dispatches one module-tool call to its enabled
// owner, on the caller's goroutine. The owner gets this host
// (Activity traces, never loop-waiting calls) and fresh
// StartOptions naming the ports other modules listen on.
func (h moduleTaskHost) CallModuleTool(ctx context.Context, req module.ModuleToolRequest) (module.ModuleToolResult, error) {
	if h.modules != nil {
		for _, tp := range h.modules.ToolProviders() {
			if h.moduleDisabled(tp.ID()) {
				continue
			}
			for _, def := range tp.Tools() {
				if def.Name == req.Name {
					return tp.CallTool(ctx, h, h.startOptions(tp.ID()), req)
				}
			}
		}
	}
	return module.ModuleToolResult{}, fmt.Errorf("unknown tool: %s", req.Name)
}

// moduleHostRequest is one host call marshalled onto the update
// loop. reply is buffered so the loop never blocks answering.
type moduleHostRequest struct {
	kind string // "ensure-client", "open-session", "close-session", "rename-session", "set-model", "list-models", "start-task", "cancel-task", "direct-tool", "share-file", "request-upload", "cancel-direct", "list-sessions", "status"
	// client is the acting client for ensure/control kinds;
	// sessionID/title/modelID carry the control's target.
	client    module.ClientInfo
	sessionID string
	title     string
	modelID   string
	task      module.TaskRequest
	taskID    string
	// direct/directCtx carry a direct call and its caller's
	// context; directRec names the call a cancel-direct drops.
	direct    module.DirectToolRequest
	directCtx context.Context
	directRec *moduleDirectRecord
	// share/shareCtx carry a ShareFile action and its
	// caller's context, like direct/directCtx.
	share    module.ShareFileRequest
	shareCtx context.Context
	// upload/uploadCtx carry a RequestUpload action and its
	// caller's context, like share/shareCtx.
	upload    module.RequestUploadRequest
	uploadCtx context.Context
	reply     chan moduleHostReply
}

type moduleHostReply struct {
	session  module.SessionInfo
	catalog  module.ModelCatalog
	handle   module.TaskHandle
	status   module.TaskStatus
	sessions []module.SessionInfo
	host     module.HostStatus
	// directRec is the accepted direct call to wait on.
	directRec *moduleDirectRecord
	ok        bool
	err       error
}

type moduleHostMsg struct{ req moduleHostRequest }

type moduleActivityMsg struct{ ev module.ActivityEvent }

// moduleServerTickMsg is the 1 s status-strip tick while a server
// is running but not yet idle (the idle countdown). gen drops a
// tick superseded by a stop/start; when the row goes idle no
// further tick is armed, so the TUI returns to zero cost at rest
// while the server keeps listening.
type moduleServerTickMsg struct{ gen int }

// waitModuleHostCmd waits for the next host request or activity
// event. Init arms it once; handling a message re-arms it, so
// exactly one watcher reads the channels.
func waitModuleHostCmd(state *moduleHostState) tea.Cmd {
	if state == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case req := <-state.requests:
			return moduleHostMsg{req: req}
		case ev := <-state.activity:
			return moduleActivityMsg{ev: ev}
		}
	}
}

// call marshals one request onto the update loop and waits for
// its reply. Cancelling ctx abandons the wait; the request may
// still be applied (a started task is detached by design).
func (h moduleTaskHost) call(ctx context.Context, req moduleHostRequest) (moduleHostReply, error) {
	req.reply = make(chan moduleHostReply, 1)
	select {
	case h.state.requests <- req:
	case <-ctx.Done():
		return moduleHostReply{}, ctx.Err()
	}
	select {
	case reply := <-req.reply:
		return reply, reply.err
	case <-ctx.Done():
		return moduleHostReply{}, ctx.Err()
	}
}

func (h moduleTaskHost) EnsureClient(ctx context.Context, client module.ClientInfo) (module.SessionInfo, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "ensure-client", client: client})
	return reply.session, err
}

func (h moduleTaskHost) OpenSession(ctx context.Context, client module.ClientInfo, title string) (module.SessionInfo, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "open-session", client: client, title: title})
	return reply.session, err
}

func (h moduleTaskHost) CloseSession(ctx context.Context, client module.ClientInfo, sessionID string) (module.SessionInfo, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "close-session", client: client, sessionID: sessionID})
	return reply.session, err
}

func (h moduleTaskHost) RenameSession(ctx context.Context, client module.ClientInfo, sessionID, title string) (module.SessionInfo, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "rename-session", client: client, sessionID: sessionID, title: title})
	return reply.session, err
}

func (h moduleTaskHost) SetModel(ctx context.Context, client module.ClientInfo, sessionID, modelID string) (module.SessionInfo, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "set-model", client: client, sessionID: sessionID, modelID: modelID})
	return reply.session, err
}

func (h moduleTaskHost) ListModels(ctx context.Context, client module.ClientInfo) (module.ModelCatalog, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "list-models", client: client})
	return reply.catalog, err
}

func (h moduleTaskHost) StartTask(ctx context.Context, req module.TaskRequest) (module.TaskHandle, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "start-task", task: req})
	return reply.handle, err
}

func (h moduleTaskHost) taskRecord(id string) *moduleTaskRecord {
	h.state.mu.Lock()
	defer h.state.mu.Unlock()
	return h.state.tasks[id]
}

func (h moduleTaskHost) TaskStatus(id string) (module.TaskStatus, bool) {
	rec := h.taskRecord(id)
	if rec == nil {
		return module.TaskStatus{}, false
	}
	return rec.snapshot(), true
}

func (h moduleTaskHost) WaitTask(ctx context.Context, id string, timeout time.Duration) (module.TaskStatus, bool) {
	rec := h.taskRecord(id)
	if rec == nil {
		return module.TaskStatus{}, false
	}
	if timeout <= 0 || rec.snapshot().Terminal() {
		return rec.snapshot(), true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-rec.done:
	case <-ctx.Done():
	case <-timer.C:
	}
	return rec.snapshot(), true
}

func (h moduleTaskHost) CancelTask(ctx context.Context, id string) (module.TaskStatus, bool, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "cancel-task", taskID: id})
	return reply.status, reply.ok, err
}

// DirectTools derives the direct-call surface from the agent's
// own static declarations (directToolDefinitions); it touches
// no Model state, so it is safe from a module goroutine.
func (h moduleTaskHost) DirectTools() []module.DirectToolDef {
	return directToolDefinitions()
}

// DirectTool accepts one direct call on the update loop (which
// validates the tool and the session ownership, queues it FIFO
// and may start it at once), then waits for its outcome off
// the loop. Cancelling ctx while queued drops the call before
// it runs; cancelling while it runs interrupts the executor
// (its green row completes as cancelled). Either way the
// caller gets ctx.Err(), never a hang.
func (h moduleTaskHost) DirectTool(ctx context.Context, req module.DirectToolRequest) (module.DirectToolResult, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "direct-tool", direct: req, directCtx: ctx})
	if err != nil {
		return module.DirectToolResult{}, err
	}
	rec := reply.directRec
	if rec == nil {
		return module.DirectToolResult{}, fmt.Errorf("direct call was not accepted")
	}
	select {
	case outcome := <-rec.reply:
		return outcome.result, outcome.err
	case <-ctx.Done():
		// Drop or interrupt the call on the loop, bounded so a
		// wedged UI cannot hang the handler; the outcome still
		// lands on rec.reply (buffered) for nobody.
		cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, _ = h.call(cancelCtx, moduleHostRequest{kind: "cancel-direct", directRec: rec})
		cancel()
		return module.DirectToolResult{}, ctx.Err()
	}
}

// ShareFile accepts one share on the update loop (which
// resolves the target session and queues it FIFO with tasks
// and direct calls) and waits for the snapshot off the
// loop, exactly like DirectTool: cancelling ctx drops a
// queued share and interrupts a running one.
func (h moduleTaskHost) ShareFile(ctx context.Context, req module.ShareFileRequest) (module.ShareFileResult, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "share-file", share: req, shareCtx: ctx})
	if err != nil {
		return module.ShareFileResult{}, err
	}
	rec := reply.directRec
	if rec == nil {
		return module.ShareFileResult{}, fmt.Errorf("share was not accepted")
	}
	select {
	case outcome := <-rec.shareReply:
		return outcome.result, outcome.err
	case <-ctx.Done():
		cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, _ = h.call(cancelCtx, moduleHostRequest{kind: "cancel-direct", directRec: rec})
		cancel()
		return module.ShareFileResult{}, ctx.Err()
	}
}

// RequestUpload accepts one upload reservation on the update
// loop (which resolves the target session and queues it FIFO
// with tasks and direct calls) and waits for the
// reservation off the loop, exactly like ShareFile:
// cancelling ctx drops a queued request.
func (h moduleTaskHost) RequestUpload(ctx context.Context, req module.RequestUploadRequest) (module.RequestUploadResult, error) {
	reply, err := h.call(ctx, moduleHostRequest{kind: "request-upload", upload: req, uploadCtx: ctx})
	if err != nil {
		return module.RequestUploadResult{}, err
	}
	rec := reply.directRec
	if rec == nil {
		return module.RequestUploadResult{}, fmt.Errorf("upload was not accepted")
	}
	select {
	case outcome := <-rec.uploadReply:
		return outcome.result, outcome.err
	case <-ctx.Done():
		cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, _ = h.call(cancelCtx, moduleHostRequest{kind: "cancel-direct", directRec: rec})
		cancel()
		return module.RequestUploadResult{}, ctx.Err()
	}
}

// ListSessions and Status carry no ctx in the contract; a bounded
// wait keeps a wedged UI from hanging a module handler forever.
func (h moduleTaskHost) ListSessions(client module.ClientInfo) []module.SessionInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reply, err := h.call(ctx, moduleHostRequest{kind: "list-sessions", client: client})
	if err != nil {
		return nil
	}
	return reply.sessions
}

func (h moduleTaskHost) Status() module.HostStatus {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reply, err := h.call(ctx, moduleHostRequest{kind: "status"})
	if err != nil {
		return module.HostStatus{}
	}
	return reply.host
}

// Consent is not implemented yet (the OAuth phase adds the TUI
// panel); a module must deny rather than assume approval.
func (h moduleTaskHost) Consent(ctx context.Context, req module.ConsentRequest) (bool, error) {
	return false, fmt.Errorf("client consent is not available yet")
}

// Activity never blocks: a dropped event only delays the strip
// until the next one (or the 1 s tick, which re-reads status).
func (h moduleTaskHost) Activity(ev module.ActivityEvent) {
	select {
	case h.state.activity <- ev:
	default:
	}
}

// handleModuleHostRequest applies one host call on the update
// loop and re-arms the watcher.
func (m *Model) handleModuleHostRequest(req moduleHostRequest) tea.Cmd {
	var reply moduleHostReply
	var cmd tea.Cmd
	switch req.kind {
	case "ensure-client":
		var s *Session
		s, reply.err = m.ensureClientSession(req.client)
		if s != nil {
			reply.session = m.sessionInfo(s)
			reply.ok = true
		}
	case "open-session":
		var s *Session
		s, reply.err = m.openClientSession(req.client, req.title)
		if s != nil {
			reply.session = m.sessionInfo(s)
			reply.ok = true
		}
	case "close-session":
		reply.session, cmd, reply.err = m.closeClientSession(req.client, req.sessionID)
		reply.ok = reply.err == nil
	case "rename-session":
		var s *Session
		s, reply.err = m.renameClientSession(req.client, req.sessionID, req.title)
		if s != nil {
			reply.session = m.sessionInfo(s)
			reply.ok = true
		}
	case "set-model":
		var s *Session
		s, reply.err = m.setClientSessionModel(req.client, req.sessionID, req.modelID)
		if s != nil {
			reply.session = m.sessionInfo(s)
			reply.ok = true
		}
	case "list-models":
		reply.catalog, reply.err = m.listClientModels(req.client)
		reply.ok = reply.err == nil
	case "start-task":
		reply.handle, cmd, reply.err = m.startModuleTask(req.task)
		reply.ok = reply.err == nil
	case "cancel-task":
		reply.status, reply.ok, cmd = m.cancelModuleTask(req.taskID)
	case "direct-tool":
		reply.directRec, cmd, reply.err = m.acceptDirectTool(req.directCtx, req.direct)
		reply.ok = reply.err == nil
	case "share-file":
		reply.directRec, cmd, reply.err = m.acceptShareFile(req.shareCtx, req.share)
		reply.ok = reply.err == nil
	case "request-upload":
		reply.directRec, cmd, reply.err = m.acceptRequestUpload(req.uploadCtx, req.upload)
		reply.ok = reply.err == nil
	case "cancel-direct":
		cmd = m.cancelDirectTool(req.directRec, "cancelled by the client")
		reply.ok = true
	case "list-sessions":
		// Rebind any live unowned client tabs so they report
		// as the caller's own; listing creates nothing. A
		// fresh local tab still carries its legacy in-memory
		// id ("s1"), which the first save would migrate —
		// migrate it now so the id reported here is the id
		// later calls can keep using.
		m.rebindClientSessions(req.client)
		for i := range m.sessions {
			m.migrateLegacySessionID(&m.sessions[i])
		}
		reply.sessions = m.listSessionInfos()
		reply.ok = true
	case "status":
		reply.host = m.hostStatus()
		reply.ok = true
	default:
		reply.err = fmt.Errorf("unknown host request %q", req.kind)
	}
	req.reply <- reply
	return tea.Batch(cmd, waitModuleHostCmd(m.ensureModuleHost()), m.armModuleServerTick())
}

// appendModuleTrace leaves the green system row a module action
// the user must see (a tunnel started/stopped, an upload
// landed, a credential rotated — by a client or by the user)
// lands in the named tab when sessionID names one — an upload
// lands in its client's tab even when the user is looking
// elsewhere — and in the active tab otherwise, naming its
// actor; persistSession applies the client-session policy.
func (m *Model) appendModuleTrace(trace string, actorInfo module.ClientInfo, sessionID string) {
	if trace == "" || len(m.sessions) == 0 {
		return
	}
	actor := sanitizeClientName(actorInfo.Name)
	if actor == "" {
		actor = "user"
	}
	target := m.cur()
	if sessionID != "" {
		if s := m.sessionByID(sessionID); s != nil {
			target = s
		}
	}
	m.appendToSession(target, Message{
		Role:         "system",
		Body:         trace,
		OriginClient: actor,
		OriginKind:   sanitizeClientName(actorInfo.Kind),
	})
	m.persistSession(target)
}

// applyClientMigrations re-keys host client state from old
// stable identities to new ones (a credential rotation): tab
// ownership, each client's tab set and default tab, task
// records, and queued/active direct/share/upload records. Tabs
// themselves, their titles and history never move; a client
// reconnecting under the new identity finds its own tabs and
// tasks, and a queued action keeps its owner. When both
// identities somehow hold state, the sets merge and the new
// identity's default wins.
func (m *Model) applyClientMigrations(migrations []module.ClientMigration) {
	if len(migrations) == 0 {
		return
	}
	state := m.ensureModuleHost()
	for _, mig := range migrations {
		from, to := mig.FromID, mig.ToID
		if from == "" || to == "" || from == to {
			continue
		}
		for sessionID, owner := range state.sessionClients {
			if owner.ID == from {
				owner.ID = to
				if owner.OriginID == from {
					owner.OriginID = to
				}
				state.sessionClients[sessionID] = owner
			}
		}
		if set := state.clientSessions[from]; set != nil {
			if state.clientSessions[to] == nil {
				state.clientSessions[to] = map[string]bool{}
			}
			for sessionID := range set {
				state.clientSessions[to][sessionID] = true
			}
			delete(state.clientSessions, from)
		}
		if def, ok := state.clientDefault[from]; ok {
			if _, exists := state.clientDefault[to]; !exists {
				state.clientDefault[to] = def
			}
			delete(state.clientDefault, from)
		}
		state.mu.Lock()
		for _, rec := range state.tasks {
			rec.update(func(st *module.TaskStatus) {
				if st.ClientID == from {
					st.ClientID = to
				}
			})
		}
		state.mu.Unlock()
		directs := append([]*moduleDirectRecord(nil), state.directQueue...)
		if state.activeDirect != nil {
			directs = append(directs, state.activeDirect)
		}
		for _, rec := range directs {
			if rec.client.ID == from {
				rec.client.ID = to
				if rec.client.OriginID == from {
					rec.client.OriginID = to
				}
			}
			if rec.share != nil && rec.share.Client.ID == from {
				rec.share.Client.ID = to
				if rec.share.Client.OriginID == from {
					rec.share.Client.OriginID = to
				}
			}
			if rec.upload != nil && rec.upload.Client.ID == from {
				rec.upload.Client.ID = to
				if rec.upload.Client.OriginID == from {
					rec.upload.Client.OriginID = to
				}
			}
		}
	}
}

// handleModuleActivity folds a server module's activity into the
// strip state and re-arms the watcher (and the idle tick when
// the row is live). An event carrying a dialog replaces the
// module's open command dialog — the tunnel URL arriving after
// /start-mcp — and is ignored when no dialog of that module is
// open.
func (m *Model) handleModuleActivity(ev module.ActivityEvent) tea.Cmd {
	m.applyServerStatus(ev.ModuleID, ev.Status)
	if ev.Strip != nil {
		m.applyModuleStrip(ev.ModuleID, *ev.Strip)
	}
	if ev.Trace != "" {
		m.appendModuleTrace(ev.Trace, ev.TraceActor, ev.SessionID)
	}
	if ev.Dialog != nil && m.moduleDialog != nil && m.moduleDialog.moduleID == ev.ModuleID &&
		(ev.Dialog.ID == "" || m.moduleDialog.dialogID == ev.Dialog.ID) {
		m.openModuleCommandDialog(ev.ModuleID, *ev.Dialog)
	}
	if ev.List != nil && m.moduleList != nil && m.moduleList.moduleID == ev.ModuleID && m.dialog.kind == dialogModuleList {
		m.openModuleListDialog(ev.ModuleID, *ev.List)
	}
	if m.moduleSettings != nil && m.moduleSettings.moduleID == ev.ModuleID && m.dialog.kind == dialogModuleSettings {
		// The module's preferences screen is showing: re-ask
		// for its rows so live state (the tunnel arriving,
		// clients connecting) lands without an edit. A prompt
		// or sub-dialog over it is never yanked.
		m.refreshModuleSettingsSection()
		m.clampModuleSettingsSelection()
	}
	m.resize()
	return tea.Batch(waitModuleHostCmd(m.ensureModuleHost()), m.armModuleServerTick())
}

// applyModuleStrip records (or clears, on "") one module's
// strip summary row.
func (m *Model) applyModuleStrip(id, strip string) {
	if id == "" {
		return
	}
	if strip == "" {
		delete(m.moduleStrips, id)
		return
	}
	if m.moduleStrips == nil {
		m.moduleStrips = map[string]string{}
	}
	m.moduleStrips[id] = strip
}

// applyServerStatus records a server module's status for the
// strip; a stopped server leaves no row.
func (m *Model) applyServerStatus(id string, st module.ServerStatus) {
	if id == "" {
		return
	}
	if !st.Running {
		delete(m.serverStatuses, id)
		return
	}
	if m.serverStatuses == nil {
		m.serverStatuses = map[string]module.ServerStatus{}
	}
	m.serverStatuses[id] = st
}

// effectiveServerStatus fills a module-reported status with the
// host's own queue counts and idle verdict, which the module
// cannot know exactly (a task may finish between its polls).
func (m Model) effectiveServerStatus(st module.ServerStatus) module.ServerStatus {
	if !st.Running {
		return st
	}
	active, queued := m.moduleTaskCounts()
	st.ActiveTasks = active
	st.QueuedTasks = queued
	// IdleAfter 0 means never idle: the row keeps its spinner
	// and no countdown tick is armed (serverNeedsTick).
	st.Idle = active == 0 && queued == 0 && st.IdleAfter > 0 &&
		!st.LastActivity.IsZero() && time.Since(st.LastActivity) >= st.IdleAfter
	return st
}

// moduleTaskCounts counts remote actions: the running task or
// direct call (never both) and everything queued behind it,
// tasks and direct calls together.
func (m Model) moduleTaskCounts() (active, queued int) {
	if m.moduleHost == nil {
		return 0, 0
	}
	if m.moduleHost.activeID != "" || m.moduleHost.activeDirect != nil {
		active = 1
	}
	return active, len(m.moduleHost.queue) + len(m.moduleHost.directQueue)
}

// serverNeedsTick reports whether any running server is in its
// idle countdown (listening, no task, not yet idle), or a
// session-control action is still named on the strip: the only
// states that need the 1 s tick. A running task animates through
// the ordinary spinner/second ticks; an idle server with no
// fresh control detail arms nothing, so the row rests static.
func (m Model) serverNeedsTick() bool {
	if m.moduleHost != nil && m.moduleHost.lastControlText != "" &&
		time.Since(m.moduleHost.lastControlAt) < controlStripWindow {
		for _, st := range m.serverStatuses {
			if st.Running {
				return true
			}
		}
	}
	for _, st := range m.serverStatuses {
		st = m.effectiveServerStatus(st)
		if st.Running && !st.Idle && st.IdleAfter > 0 && st.ActiveTasks == 0 && st.QueuedTasks == 0 {
			return true
		}
	}
	return false
}

// armModuleServerTick arms the single 1 s strip tick when a
// server is counting down to idle.
func (m *Model) armModuleServerTick() tea.Cmd {
	if m.serverTickArmed || !m.serverNeedsTick() {
		return nil
	}
	m.serverTickArmed = true
	m.serverTickGen++
	gen := m.serverTickGen
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		return moduleServerTickMsg{gen: gen}
	})
}

// handleModuleServerTick refreshes server statuses from the
// modules (Status is a snapshot read, safe here), advances the
// strip spinner once a second while a server row is live, and
// re-arms only while a countdown continues. The transcript is
// not refreshed: the tick repaints the strip/tab/footer through
// View alone, keeping the long-chat render fix intact.
func (m *Model) handleModuleServerTick(gen int) tea.Cmd {
	if gen != m.serverTickGen {
		return nil
	}
	m.serverTickArmed = false
	if m.modules != nil {
		for _, sm := range m.modules.ServerModules() {
			if _, known := m.serverStatuses[sm.ID()]; known {
				m.applyServerStatus(sm.ID(), sm.Status())
			}
		}
	}
	if m.serverNeedsTick() && !m.anyRunning() {
		m.spinnerFrame = (m.spinnerFrame + 1) % len(spinnerFrames)
	}
	return m.armModuleServerTick()
}

// touchServerActivity marks every running server active now (a
// task started or finished): the idle countdown restarts from
// the end of the last task, per the idle semantics.
func (m *Model) touchServerActivity() {
	now := time.Now()
	for id, st := range m.serverStatuses {
		st.LastActivity = now
		st.Idle = false
		m.serverStatuses[id] = st
	}
}

// clientDisplayName is the name to show for the client owning a
// session: the live connection's display name (custom when the
// user assigned one), else the origin snapshot on the tab,
// else a generic fallback.
func (m Model) clientDisplayName(sessionID string) string {
	if m.moduleHost != nil {
		if client, ok := m.moduleHost.sessionClients[sessionID]; ok && client.Name != "" {
			return client.Name
		}
	}
	if s := m.sessionByID(sessionID); s != nil && s.OriginClient != "" {
		return s.OriginClient
	}
	return "External client"
}

// firstPromptLine is a queued prompt's first non-empty line,
// bounded for the strip: the queue is visible there (and on the
// tab) while the prompt itself stays out of the transcript
// until its turn starts.
func firstPromptLine(prompt string) string {
	for _, line := range strings.Split(prompt, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return truncateRunes(line, 48)
		}
	}
	return "(empty)"
}

// controlStripWindow is how long a session-control action
// (open/close/rename tab, change model) stays named on the
// strip. The 1 s tick stays armed while the detail is fresh
// (serverNeedsTick), so it clears itself and the row returns
// to its static idle form with no tick armed.
const controlStripWindow = 10 * time.Second

// moduleActivityParts names what external clients are doing
// right now, for the strip: the latest session-control action
// while it is fresh ("ChatGPT", "changed the model to …"),
// the running action's client and its current busy phrase
// ("ChatGPT", "Running shell…" — a task's turn or a direct
// call alike), then the head of the queue ("Claude", "queued:
// <first line>" or "queued: shell: <command>") and a count of
// any further queued actions. Empty when nothing remote is
// running, queued or just controlled.
func (m Model) moduleActivityParts() []string {
	state := m.moduleHost
	if state == nil {
		return nil
	}
	var parts []string
	if state.lastControlText != "" && time.Since(state.lastControlAt) < controlStripWindow {
		parts = append(parts, state.lastControlClient, state.lastControlText)
	}
	if state.activeID != "" {
		if rec := m.moduleTaskRecord(state.activeID); rec != nil {
			st := rec.snapshot()
			action := ""
			if s := m.sessionByID(st.SessionID); s != nil {
				action = s.busyPhrase(time.Now().UnixMilli())
				if action == "" {
					action = "Waiting for " + m.modelNameFor(s) + "…"
				}
			}
			if action == "" {
				action = st.Activity
			}
			if action == "" {
				action = "Working…"
			}
			parts = append(parts, actingClientName(rec.client), action)
		}
	}
	if rec := state.activeDirect; rec != nil {
		action := ""
		if s := m.sessionByID(rec.sessionID); s != nil {
			action = s.busyPhrase(time.Now().UnixMilli())
		}
		if action == "" {
			action = directActionPhrase(rec)
		}
		parts = append(parts, actingClientName(rec.client), action)
	}
	// The queue head is whichever of the task/direct heads
	// arrived first; the count covers both queues.
	type queuedHead struct {
		seq  int64
		name string
		text string
	}
	var heads []queuedHead
	for _, id := range state.queue {
		if rec := m.moduleTaskRecord(id); rec != nil {
			st := rec.snapshot()
			heads = append(heads, queuedHead{rec.seq, actingClientName(rec.client), "queued: " + firstPromptLine(st.Prompt)})
			break
		}
	}
	if len(state.directQueue) > 0 {
		rec := state.directQueue[0]
		heads = append(heads, queuedHead{rec.seq, actingClientName(rec.client), "queued: " + rec.name + ": " + firstPromptLine(rec.summary)})
	}
	queued := len(state.queue) + len(state.directQueue)
	if len(heads) > 0 {
		head := heads[0]
		for _, h := range heads[1:] {
			if h.seq < head.seq {
				head = h
			}
		}
		parts = append(parts, head.name, head.text)
	}
	if queued > 1 {
		parts = append(parts, fmt.Sprintf("+%d more queued", queued-1))
	}
	return parts
}

// directActionPhrase is a direct call's strip phrase when the
// session's busy phase does not name it (the phase is set at
// start, so this is the fallback): the tool and its summary's
// first line.
func directActionPhrase(rec *moduleDirectRecord) string {
	if summary := firstPromptLine(rec.summary); summary != "" && summary != "(empty)" {
		return rec.name + ": " + summary
	}
	return "Running " + rec.name + "…"
}

// markClientActivity flags a client tab as having activity the
// user has not seen (its green dot), unless it is the tab being
// looked at right now.
func (m *Model) markClientActivity(s *Session) {
	if s == nil || len(m.sessions) == 0 {
		return
	}
	if m.cur() != s {
		s.unseenActivity = true
	}
}

// tabIndicator is a tab's indicator glyph: a green spinner
// while an external client's task or direct call runs in it,
// the ordinary spinner while a local turn runs, a green dot on
// a tab with unseen client activity (or a queued remote
// action) at rest — the user's own tab included, when a client
// acted there — and nothing otherwise. green marks the
// external-client colour.
func (m Model) tabIndicator(s Session) (glyph string, green, show bool) {
	if m.moduleHost != nil && m.moduleHost.activeID != "" {
		if rec := m.moduleTaskRecord(m.moduleHost.activeID); rec != nil && rec.snapshot().SessionID == s.id {
			return m.spinnerGlyph(), true, true
		}
	}
	if m.directActiveIn(s.id) {
		return m.spinnerGlyph(), true, true
	}
	if s.running {
		return m.spinnerGlyph(), false, true
	}
	if s.unseenActivity || m.moduleTaskQueuedIn(s.id) {
		return "●", true, true
	}
	return "", false, false
}

// directActiveIn reports whether a direct call is executing in
// this session right now (its remote-activity state: the tab
// spinner, the busy strip and the ticks read it; the session
// itself never fakes turn-running).
func (m Model) directActiveIn(sessionID string) bool {
	return m.moduleHost != nil && m.moduleHost.activeDirect != nil &&
		m.moduleHost.activeDirect.sessionID == sessionID
}

// remoteActionIn reports whether the running remote action
// (task turn or direct call) is executing in this session, so
// rows it leaves (a permission outcome, say) carry the
// client's origin while a local turn in the same tab does not.
func (m Model) remoteActionIn(sessionID string) bool {
	if m.directActiveIn(sessionID) {
		return true
	}
	if m.moduleHost != nil && m.moduleHost.activeID != "" {
		if rec := m.moduleTaskRecord(m.moduleHost.activeID); rec != nil {
			return rec.snapshot().SessionID == sessionID
		}
	}
	return false
}

// moduleTaskQueuedIn reports whether a remote task or direct
// call for this session is waiting in the FIFO queue.
func (m Model) moduleTaskQueuedIn(sessionID string) bool {
	if m.moduleHost == nil {
		return false
	}
	for _, id := range m.moduleHost.queue {
		if rec := m.moduleTaskRecord(id); rec != nil && rec.snapshot().SessionID == sessionID {
			return true
		}
	}
	for _, rec := range m.moduleHost.directQueue {
		if rec.sessionID == sessionID {
			return true
		}
	}
	return false
}

// stampSessionOrigin records the client's origin (display-name
// snapshot + reported name + channel kind) on its tab,
// reporting whether it changed. The reported name rides along
// so the tab rebinds by either name when the
// user assigned a custom display name (rebindClientSessions);
// a client that reports no separate name stamps its display
// name as both.
func stampSessionOrigin(s *Session, client module.ClientInfo) bool {
	name := sanitizeClientName(client.Name)
	if name == "" {
		return false
	}
	reported := sanitizeClientName(client.ReportedName)
	if reported == "" {
		reported = name
	}
	kind := sanitizeClientName(client.Kind)
	if s.OriginClient == name && s.OriginReported == reported && s.OriginKind == kind &&
		s.OriginID == client.OriginID {
		return false
	}
	s.OriginClient = name
	s.OriginReported = reported
	s.OriginKind = kind
	s.OriginID = client.OriginID
	return true
}

// refreshClientOrigin stamps the client's current display
// name on its tab and, when the tab still carries an
// auto-title of the previous display name (the name itself,
// or the disambiguated name + id tail), retitles it to the
// new one — so a rename assigned in settings shows on the
// tab the next time the client acts, and clearing it (or
// losing it to another client's rename) reverts the title
// the same way. A disambiguated title of the current name
// (minted while another tab still held the plain name)
// cleans up to the plain name once it is free. A tab the
// client or user renamed to anything else keeps its title.
// Reports whether anything changed; the caller calls
// persistSession, which applies the current policy.
func (m *Model) refreshClientOrigin(s *Session, client module.ClientInfo) bool {
	old := s.OriginClient
	changed := stampSessionOrigin(s, client)
	name := sanitizeClientName(client.Name)
	if name == "" {
		return changed
	}
	short := client.ID
	if len(short) > 4 {
		short = short[len(short)-4:]
	}
	auto := s.title == name+" · "+short ||
		(old != "" && old != name && (s.title == old || s.title == old+" · "+short))
	if auto {
		if title := m.clientDisplayTitle(client, ""); title != s.title {
			s.title = title
			changed = true
		}
	}
	return changed
}

// appendCancelTrace leaves the green system row a cancelled
// remote task leaves in its tab, so the history shows the
// client cancelled it (a queued task's prompt never entered the
// transcript, so the trace names its first line). The caller
// calls persistSession, which applies the current policy.
func (m *Model) appendCancelTrace(s *Session, rec *moduleTaskRecord, queued bool) {
	if s == nil || rec == nil {
		return
	}
	st := rec.snapshot()
	name := actingClientName(rec.client)
	kind := sanitizeClientName(rec.client.Kind)
	body := name + " cancelled the task."
	if queued {
		body = name + " cancelled the queued task: " + firstPromptLine(st.Prompt)
	}
	m.appendToSession(s, Message{Role: "system", Body: body, OriginClient: name, OriginKind: kind})
	m.markClientActivity(s)
}

// serverStatusRows is the status strip's module row(s): one per
// running server module, then one summary row per module with
// live non-server state (the tunnels module's up tunnels —
// label and public host only, never the full URL). While a task
// runs or the idle countdown runs the server row carries the
// spinner; once idle it is static text and no tick is armed.
// While clients act, the row names the client and its current
// action ("MCP server · ChatGPT · Running shell… · <host>",
// queued actions included) instead of a generic task count.
// Full access is declared permanently ("MCP server · FULL
// ACCESS · …"), in activity and in idle alike: anyone with the
// URL has it, and it is never a silent state. The token URL is
// never shown here.
func (m Model) serverStatusRows() []string {
	if len(m.serverStatuses) == 0 && len(m.moduleStrips) == 0 {
		return nil
	}
	ids := make([]string, 0, len(m.serverStatuses))
	for id := range m.serverStatuses {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var rows []string
	for _, id := range ids {
		st := m.effectiveServerStatus(m.serverStatuses[id])
		if !st.Running {
			continue
		}
		name := id
		if m.modules != nil {
			if mod, ok := m.modules.Module(id); ok {
				name = mod.Name()
			}
		}
		addr := st.Address
		if st.PublicURL != "" {
			if u, err := url.Parse(st.PublicURL); err == nil && u.Host != "" {
				addr = u.Host
			}
		} else if addr == "" {
			addr = st.URL
		}
		var parts []string
		if activity := m.moduleActivityParts(); len(activity) > 0 {
			parts = append(parts, name)
			parts = append(parts, "FULL ACCESS")
			parts = append(parts, activity...)
			if addr != "" {
				parts = append(parts, addr)
			}
			text := strings.Join(parts, " · ")
			rows = append(rows, "  "+accentText(m.spinnerGlyph())+" "+baseText(truncateWidth(text, maxInt(0, m.width-4))))
			continue
		}
		parts = append(parts, name+" running")
		parts = append(parts, "FULL ACCESS")
		switch {
		case st.Idle:
			parts = append(parts, "idle")
		default:
			left := st.IdleAfter - time.Since(st.LastActivity)
			secs := int((left + time.Second - 1) / time.Second)
			if secs < 0 {
				secs = 0
			}
			parts = append(parts, fmt.Sprintf("idle in %ds", secs))
		}
		if st.Clients > 0 {
			parts = append(parts, plural(st.Clients, "client", "clients"))
		}
		if addr != "" {
			parts = append(parts, addr)
		}
		text := strings.Join(parts, " · ")
		if st.Idle {
			rows = append(rows, "  "+mutedText(truncateWidth(text, maxInt(0, m.width-2))))
		} else {
			rows = append(rows, "  "+accentText(m.spinnerGlyph())+" "+baseText(truncateWidth(text, maxInt(0, m.width-4))))
		}
	}
	// Module strip summaries (tunnels up): static text, green
	// dot, no tick — the summary changes only on a transition
	// the module reports.
	stripIDs := make([]string, 0, len(m.moduleStrips))
	for id := range m.moduleStrips {
		stripIDs = append(stripIDs, id)
	}
	sort.Strings(stripIDs)
	for _, id := range stripIDs {
		text := m.moduleStrips[id]
		if text == "" {
			continue
		}
		rows = append(rows, "  "+successText("●")+" "+baseText(truncateWidth(text, maxInt(0, m.width-4))))
	}
	return rows
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// --- module slash commands -------------------------------------------------

// moduleCommandRef is one enabled module command and its owner.
type moduleCommandRef struct {
	owner module.CommandModule
	info  module.CommandInfo
}

// moduleCommands lists the slash commands of enabled command
// modules, in registration order. A disabled module contributes
// nothing: its commands leave the popup and dispatch at once.
func (m Model) moduleCommands() []moduleCommandRef {
	if m.modules == nil {
		return nil
	}
	var out []moduleCommandRef
	for _, cm := range m.modules.CommandModules() {
		if m.isModuleDisabled(cm.ID()) {
			continue
		}
		for _, info := range cm.Commands() {
			out = append(out, moduleCommandRef{owner: cm, info: info})
		}
	}
	return out
}

func (m Model) moduleCommand(name string) (moduleCommandRef, bool) {
	for _, ref := range m.moduleCommands() {
		if ref.info.Name == name {
			return ref, true
		}
	}
	return moduleCommandRef{}, false
}

// allSlashCommands is the model's popup list: built-ins, then
// module commands, then plugin commands, de-duplicated by name
// (a built-in never loses; a module command beats a plugin one).
func (m Model) allSlashCommands() []slashCommand {
	var moduleCmds []slashCommand
	for _, ref := range m.moduleCommands() {
		moduleCmds = append(moduleCmds, slashCommand{
			name: ref.info.Name, desc: ref.info.Description,
		})
	}
	return allSlashCommandsFor(moduleCmds)
}

func (m Model) slashFiltered(query string) []slashCommand {
	return slashFilteredFor(query, m.allSlashCommands())
}

func (m Model) isKnownSlash(name string) bool {
	if isKnownSlash(name) {
		return true
	}
	_, ok := m.moduleCommand(name)
	return ok
}

func (m Model) slashTakesArgs(name string) bool {
	if ref, ok := m.moduleCommand(name); ok {
		return ref.info.TakesArgs
	}
	return slashTakesArgs(name)
}

// runModuleCommand dispatches one module slash command. It runs
// on the update loop, so a command must not call host methods
// that wait for the loop (StartTask, EnsureClient, CancelTask,
// ListSessions, Status); binding a listener, stopping a server
// and reporting status are the command's job. The result's
// message lands in the transcript, its dialog opens over the
// view, and its status feeds the strip. A stopped status cancels
// the module's remote tasks: stopping the server stops its work.
func (m *Model) runModuleCommand(name string, args []string) (bool, tea.Cmd) {
	ref, ok := m.moduleCommand(name)
	if !ok {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	host := m.taskHost().(moduleTaskHost)
	result, err := ref.owner.RunCommand(ctx, host, m.startOptionsFor(host, ref.owner.ID()), name, args)
	if err != nil {
		m.append(Message{Role: "system", Body: ref.owner.Name() + ": " + err.Error()})
		m.resize()
		return true, nil
	}
	return true, m.applyModuleCommandResult(ref.owner.ID(), result)
}

// openModuleStatusDialog shows a server module's state (the
// /modules Enter action): running/idle/stopped, address, clients
// and tasks, with the token URL copyable while running.
func (m *Model) openModuleStatusDialog(id string) {
	if m.modules == nil {
		return
	}
	mod, ok := m.modules.Module(id)
	if !ok {
		return
	}
	sm, ok := mod.(module.ServerModule)
	if !ok {
		return
	}
	st := m.effectiveServerStatus(sm.Status())
	m.applyServerStatus(id, st)
	var lines []string
	switch {
	case !st.Running:
		lines = append(lines, "State: stopped")
		if cmds := sm.Commands(); len(cmds) > 0 {
			lines = append(lines, "", "Start it with /"+cmds[0].Name+".")
		}
	case st.Idle:
		lines = append(lines, "State: running · idle")
	default:
		lines = append(lines, "State: running")
	}
	if st.Running {
		lines = append(lines, "FULL ACCESS: anyone with the URL and token can call harness tools directly and queue tasks — no permission prompts; deny rules still apply.")
	}
	if st.Running {
		showURL, showTokenURL := st.URL, st.TokenURL
		if st.PublicURL != "" {
			showURL, showTokenURL = st.PublicURL, st.PublicTokenURL
		}
		if showURL != "" {
			lines = append(lines, "URL: "+showURL)
		}
		if showTokenURL != "" {
			lines = append(lines, "", "URL with token (treat it as a password):", showTokenURL)
		}
		lines = append(lines, "",
			fmt.Sprintf("Clients: %d", st.Clients),
			fmt.Sprintf("Tasks: %d running · %d queued", st.ActiveTasks, st.QueuedTasks),
		)
		if st.IdleAfter > 0 {
			lines = append(lines, fmt.Sprintf("Idle after: %ds without a task or request", int(st.IdleAfter/time.Second)))
		}
	}
	if st.Message != "" {
		lines = append(lines, "", st.Message)
	}
	copyText := st.TokenURL
	if st.PublicTokenURL != "" {
		copyText = st.PublicTokenURL
	}
	m.openModuleCommandDialog(id, module.CommandDialog{
		Title:    mod.Name() + " status",
		Lines:    lines,
		CopyText: copyText,
	})
	m.resize()
}

// CloseModules stops every running server module, closes
// every closable module (the tunnels module's tunnels) and
// cancels remote tasks. main calls it on the final model
// after the program exits, covering every quit path;
// disabling a module stops/closes it the same way
// (modules.go).
func (m *Model) CloseModules() {
	m.cancelAllModuleTasks(false)
	if m.modules == nil {
		return
	}
	for _, sm := range m.modules.ServerModules() {
		if sm.Status().Running {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = sm.Stop(ctx)
			cancel()
		}
		delete(m.serverStatuses, sm.ID())
	}
	for _, cm := range m.modules.ClosableModules() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = cm.Close(ctx)
		cancel()
		delete(m.moduleStrips, cm.ID())
	}
}

// --- the module-command dialog ---------------------------------------------

func (m *Model) openModuleCommandDialog(moduleID string, d module.CommandDialog) {
	label := d.CopyLabel
	if label == "" {
		label = "Copy link"
	}
	state := &moduleCommandDialogState{
		moduleID:   moduleID,
		dialogID:   d.ID,
		title:      d.Title,
		lines:      d.Lines,
		copyText:   d.CopyText,
		copyLabel:  label,
		copyFocus:  d.CopyText != "",
		keyActions: append([]module.DialogKeyAction(nil), d.KeyActions...),
	}
	// An Activity refresh of the same dialog keeps its
	// return-to-list target and an armed Confirm key action
	// (the tunnel landing must not silently disarm it), as
	// long as the refreshed dialog still declares that action.
	if m.moduleDialog != nil && m.moduleDialog.moduleID == moduleID &&
		(d.ID == "" || m.moduleDialog.dialogID == d.ID) {
		state.returnList = m.moduleDialog.returnList
		state.returnSel = m.moduleDialog.returnSel
		if armed := m.moduleDialog.armedKeyAction; armed != "" {
			for _, ka := range state.keyActions {
				if ka.Action == armed && ka.Confirm {
					state.armedKeyAction = armed
					break
				}
			}
		}
	}
	m.moduleDialog = state
	m.dialog = Dialog{kind: dialogModuleCommand}
}

// moduleCommandDialogCopy copies the dialog's value with the
// shared OSC52 helper, reporting honestly when the terminal
// cannot (the URL stays visible above to copy by hand).
func (m *Model) moduleCommandDialogCopy() {
	if m.moduleDialog == nil || m.moduleDialog.copyText == "" {
		return
	}
	if copyToClipboard(m.moduleDialog.copyText) {
		m.moduleDialog.copied = true
		m.moduleDialog.copyFailed = false
	} else {
		m.moduleDialog.copied = false
		m.moduleDialog.copyFailed = true
	}
}

// closeModuleCommandDialog closes the module-command dialog:
// back to the list it opened over (refreshed through the
// list's RefreshAction, so a client that connected while the
// dialog was open shows connected), else back to the
// module's preferences screen when it was opened from there
// (module_settings.go), closed outright otherwise. It never
// stops a server the dialog showed.
func (m *Model) closeModuleCommandDialog() tea.Cmd {
	if m.moduleDialog != nil && m.moduleDialog.returnList != nil {
		state := m.moduleDialog.returnList
		sel := m.moduleDialog.returnSel
		m.moduleDialog = nil
		m.moduleList = state
		if sel >= len(state.dialog.Rows) {
			sel = len(state.dialog.Rows) - 1
		}
		if sel < 0 {
			sel = 0
		}
		m.dialog = Dialog{kind: dialogModuleList, sel: sel}
		m.resize()
		if state.dialog.RefreshAction != "" {
			return m.runModuleListAction(state.dialog.RefreshAction, "")
		}
		return nil
	}
	m.moduleDialog = nil
	if m.moduleSettings != nil && m.moduleSettings.subReturn {
		m.backToModuleSettings()
		return nil
	}
	m.closeDialog()
	return nil
}

// handleModuleCommandDialogKey runs the dialog's keys: Tab moves
// between Copy link and Close, Enter activates the focused
// button, Esc closes only the dialog (never the server), and a
// module-declared key action dispatches through DialogModule.
// A Confirm key action is two-step: the first press arms it
// (the hint line shows its ConfirmLabel), only the same key
// again dispatches confirmed=true; any other key disarms and
// then does its usual thing — Esc disarms and closes, Tab
// disarms and moves focus, Enter disarms and activates.
func (m *Model) handleModuleCommandDialogKey(msg tea.KeyMsg) tea.Cmd {
	if m.moduleDialog == nil {
		m.closeDialog()
		return nil
	}
	key := msg.String()
	for _, ka := range m.moduleDialog.keyActions {
		if ka.Key != key || ka.Action == "" {
			continue
		}
		if ka.Confirm && m.moduleDialog.armedKeyAction != ka.Action {
			m.moduleDialog.armedKeyAction = ka.Action
			m.moduleDialog.copied = false
			m.moduleDialog.copyFailed = false
			return nil
		}
		confirmed := ka.Confirm
		m.moduleDialog.armedKeyAction = ""
		return m.runModuleDialogAction(ka.Action, confirmed)
	}
	m.moduleDialog.armedKeyAction = ""
	switch key {
	case "esc":
		return m.closeModuleCommandDialog()
	case "tab", "shift+tab":
		if m.moduleDialog.copyText != "" {
			m.moduleDialog.copyFocus = !m.moduleDialog.copyFocus
		}
	case "enter":
		if m.moduleDialog.copyFocus && m.moduleDialog.copyText != "" {
			m.moduleCommandDialogCopy()
			return nil
		}
		return m.closeModuleCommandDialog()
	}
	return nil
}

// runModuleDialogAction dispatches one dialog key action to its
// module and applies the result like a module command's (the
// refreshed dialog replaces this one in place). A disabled
// module's dialog does not dispatch, except a dialog opened
// from its settings screen, whose preferences stay editable.
func (m *Model) runModuleDialogAction(action string, confirmed bool) tea.Cmd {
	if m.moduleDialog == nil || m.modules == nil {
		return nil
	}
	mod, ok := m.modules.Module(m.moduleDialog.moduleID)
	if !ok {
		return nil
	}
	fromSettings := m.moduleSettings != nil && m.moduleSettings.subReturn &&
		m.moduleSettings.moduleID == mod.ID()
	if m.isModuleDisabled(mod.ID()) && !fromSettings {
		return nil
	}
	dm, ok := mod.(module.DialogModule)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	host := m.taskHost().(moduleTaskHost)
	result, err := dm.DialogAction(ctx, host, m.startOptionsFor(host, mod.ID()), m.moduleDialog.dialogID, action, confirmed)
	if err != nil {
		m.append(Message{Role: "system", Body: mod.Name() + ": " + err.Error()})
		m.resize()
		return nil
	}
	return m.applyModuleCommandResult(mod.ID(), result)
}

// --- the module list dialog ------------------------------------------------

// openModuleListDialog shows (or refreshes) a module's list
// dialog. A refresh of the same module keeps the selection
// (clamped to the new rows) so an Activity update — a tunnel
// URL arriving — never moves the user's place; a fresh open
// starts on the first row.
func (m *Model) openModuleListDialog(moduleID string, d module.ListDialog) {
	sel := 0
	if m.moduleList != nil && m.moduleList.moduleID == moduleID && m.dialog.kind == dialogModuleList {
		sel = m.dialog.sel
	}
	if d.SelectedID != "" {
		for i, r := range d.Rows {
			if r.ID == d.SelectedID {
				sel = i
				break
			}
		}
	}
	if sel >= len(d.Rows) {
		sel = len(d.Rows) - 1
	}
	if sel < 0 {
		sel = 0
	}
	m.moduleList = &moduleListDialogState{moduleID: moduleID, dialog: d}
	m.dialog = Dialog{kind: dialogModuleList, sel: sel}
}

// moduleListDialog builds the list dialog for the open module
// list state (the /modules pattern: title, note, rows, footer
// naming the selected row's Enter/x keys). With no rows the
// empty-state lines show instead of the list.
func (m *Model) moduleListDialog() *listDialog {
	state := m.moduleList
	if state == nil {
		return &listDialog{title: "Module", headerRight: "esc", indent: 4, empty: "Nothing to show"}
	}
	d := state.dialog
	out := &listDialog{
		title: d.Title, titleWhite: true, headerRight: "esc", indent: 4,
		subtitle:      truncateWidth(d.Note, dialogWidth-8),
		maxVisible:    10,
		trailingBlank: true,
	}
	if len(d.Rows) == 0 {
		out.helpBody = d.EmptyLines
		return out
	}
	var rows []dialogRow
	for _, r := range d.Rows {
		if state.deleteArmed != "" && r.ID == state.deleteArmed {
			// Armed for the two-step delete: the /login row,
			// full label in the destructive style, no detail
			// left over.
			rows = append(rows, dialogRow{
				label:  "Press ctrl+d again to confirm",
				danger: true,
				action: "module-list-enter",
			})
			continue
		}
		label := truncateWidth(r.Label, 24)
		// The detail gets whatever row width the label
		// leaves (indent 4, right margin 4, one space), so a
		// short label shows the full host.
		rows = append(rows, dialogRow{
			label:  label,
			detail: truncateWidth(r.Detail, dialogWidth-9-len([]rune(label))),
			muted:  r.Muted,
			tone:   r.Tone,
			action: "module-list-enter",
		})
	}
	out.list = flattenList([]dialogSection{{rows: rows}})
	if m.dialog.sel >= 0 && m.dialog.sel < len(d.Rows) {
		sel := d.Rows[m.dialog.sel]
		out.info = truncateWidth(sel.Info, dialogWidth-8)
		out.desc = truncateWidth(sel.Description, dialogWidth-8)
		switch {
		case state.copied:
			out.desc = "Link copied"
		case state.copyFailed:
			out.desc = "Clipboard is not supported by this terminal — nothing was copied."
		}
		var left, right []footerPart
		if sel.EnterLabel != "" {
			left = []footerPart{{text: sel.EnterLabel}, {text: " enter", muted: true}}
		}
		if sel.AltLabel != "" {
			if len(left) > 0 {
				left = append(left, footerPart{text: " · ", muted: true})
			}
			left = append(left, footerPart{text: sel.AltLabel}, footerPart{text: " c", muted: true})
		}
		if sel.DeleteLabel != "" {
			// A two-step delete names ctrl+d (the /login
			// delete key); /tunnels keeps naming x. Both
			// keys work in both places.
			key := " x"
			if d.ConfirmDelete || (m.moduleSettings != nil && m.moduleSettings.subReturn) {
				key = " ctrl+d"
			}
			right = []footerPart{{text: sel.DeleteLabel}, {text: key, muted: true}}
		}
		if left != nil || right != nil {
			out.footer = &dialogFooter{left: left, right: right}
			out.footerTrail = true
			out.trailingBlank = false
		}
	}
	return out
}

// selectedModuleListRow is the selected row of the open module
// list dialog, or nil.
func (m *Model) selectedModuleListRow() *module.ListRow {
	if m.moduleList == nil || m.dialog.kind != dialogModuleList {
		return nil
	}
	rows := m.moduleList.dialog.Rows
	if m.dialog.sel < 0 || m.dialog.sel >= len(rows) {
		return nil
	}
	return &rows[m.dialog.sel]
}

// handleModuleListDialogKey runs the list dialog's keys:
// arrows move, Enter copies the row's value (OSC52/clip.exe,
// the module-command dialog's copy) or runs its EnterAction,
// c runs its AltAction, x/Del/ctrl+d runs its DeleteAction —
// two-step when the
// dialog asks for confirmation (ConfirmDelete): the first
// press arms the row, the second dispatches, moving the
// selection or Esc disarms — Esc closes only the dialog, or
// returns to the module's preferences screen refreshed when
// the list was opened from there (module_settings.go);
// without that return (e.g. /tunnels) Esc closes as always.
// Typing never filters: x is an action here, not a search.
func (m *Model) handleModuleListDialogKey(msg tea.KeyMsg) tea.Cmd {
	if m.moduleList == nil {
		m.closeDialog()
		return nil
	}
	switch msg.String() {
	case "esc":
		m.moduleList.deleteArmed = ""
		if m.moduleSettings != nil && m.moduleSettings.subReturn {
			m.backToModuleSettings()
			return nil
		}
		m.closeDialog()
	case "up":
		if n := len(m.moduleList.dialog.Rows); n > 0 {
			m.dialog.sel = (m.dialog.sel - 1 + n) % n
			m.moduleList.copied, m.moduleList.copyFailed = false, false
			m.moduleList.deleteArmed = ""
		}
	case "down":
		if n := len(m.moduleList.dialog.Rows); n > 0 {
			m.dialog.sel = (m.dialog.sel + 1) % n
			m.moduleList.copied, m.moduleList.copyFailed = false, false
			m.moduleList.deleteArmed = ""
		}
	case "enter":
		return m.moduleListEnter()
	case "c":
		if row := m.selectedModuleListRow(); row != nil && row.AltAction != "" {
			m.moduleList.deleteArmed = ""
			return m.runModuleListAction(row.AltAction, row.ID)
		}
	case "x", "delete", "ctrl+d":
		if row := m.selectedModuleListRow(); row != nil && row.DeleteAction != "" {
			if m.moduleList.dialog.ConfirmDelete && m.moduleList.deleteArmed != row.ID {
				m.moduleList.deleteArmed = row.ID
				return nil
			}
			m.moduleList.deleteArmed = ""
			return m.runModuleListAction(row.DeleteAction, row.ID)
		}
	}
	return nil
}

// moduleListEnter is Enter (or a click) on the selected row:
// copy its value when it has one, else dispatch its action.
func (m *Model) moduleListEnter() tea.Cmd {
	row := m.selectedModuleListRow()
	if row == nil {
		return nil
	}
	if row.CopyText != "" {
		if copyToClipboard(row.CopyText) {
			m.moduleList.copied, m.moduleList.copyFailed = true, false
		} else {
			m.moduleList.copied, m.moduleList.copyFailed = false, true
		}
		return nil
	}
	if row.EnterAction != "" {
		return m.runModuleListAction(row.EnterAction, row.ID)
	}
	return nil
}

// runModuleListAction dispatches one row action to its module
// and applies the result like a module command's.
func (m *Model) runModuleListAction(action, rowID string) tea.Cmd {
	if m.moduleList == nil || m.modules == nil {
		return nil
	}
	mod, ok := m.modules.Module(m.moduleList.moduleID)
	if !ok {
		return nil
	}
	// A disabled module's commands do not dispatch, but a
	// sub-list opened from its settings screen stays editable
	// (the registry on disk is read/edited while disabled);
	// StartOptions.ModuleDisabled tells the module.
	fromSettings := m.moduleSettings != nil && m.moduleSettings.subReturn &&
		m.moduleSettings.moduleID == mod.ID()
	if m.isModuleDisabled(mod.ID()) && !fromSettings {
		return nil
	}
	lm, ok := mod.(module.ListModule)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	host := m.taskHost().(moduleTaskHost)
	result, err := lm.ListAction(ctx, host, m.startOptionsFor(host, mod.ID()), action, rowID)
	if err != nil {
		m.append(Message{Role: "system", Body: mod.Name() + ": " + err.Error()})
		m.resize()
		return nil
	}
	return m.applyModuleCommandResult(mod.ID(), result)
}

// applyModuleCommandResult folds one module command/action
// result into the TUI: message to the transcript, status to
// the strip (a stopped status cancels the module's remote
// tasks), dialog/list/prompt opened over the view. A prompt
// result over a list remembers the list for Esc; a result
// with nothing to show after a prompt submit returns to that
// list (or closes), never leaving a dead prompt open.
func (m *Model) applyModuleCommandResult(moduleID string, result module.CommandResult) tea.Cmd {
	var cmds []tea.Cmd
	m.applyClientMigrations(result.ClientMigrations)
	if result.Trace != "" {
		m.appendModuleTrace(result.Trace, result.TraceActor, "")
	}
	if result.Message != "" {
		m.append(Message{Role: "system", Body: result.Message})
	}
	if result.Status != nil {
		st := *result.Status
		m.applyServerStatus(moduleID, st)
		if !st.Running {
			cmds = append(cmds, m.cancelAllModuleTasks(true))
		}
	}
	if result.Strip != nil {
		m.applyModuleStrip(moduleID, *result.Strip)
	}
	switch {
	case result.Prompt != nil:
		m.openModulePrompt(moduleID, result.Prompt, false)
	case result.Dialog != nil && result.List != nil:
		// The dialog opens over the list: closing it
		// returns to the list, refreshed. The selection
		// lands on the list's SelectedID (a just-created
		// item), else where the prompt/list left it.
		sel := 0
		if m.dialog.kind == dialogModulePrompt && m.modulePrompt != nil && m.modulePrompt.returnList != nil {
			sel = m.modulePrompt.returnSel
		} else if m.dialog.kind == dialogModuleList {
			sel = m.dialog.sel
		}
		for i, r := range result.List.Rows {
			if result.List.SelectedID != "" && r.ID == result.List.SelectedID {
				sel = i
				break
			}
		}
		m.modulePrompt = nil
		m.moduleList = &moduleListDialogState{moduleID: moduleID, dialog: *result.List}
		m.openModuleCommandDialog(moduleID, *result.Dialog)
		m.moduleDialog.returnList = m.moduleList
		m.moduleDialog.returnSel = sel
	case result.List != nil:
		// Keep the selection when the list replaces the
		// prompt that was opened from it (a rename landing
		// back on the same row).
		sel := -1
		if m.dialog.kind == dialogModulePrompt && m.modulePrompt != nil && m.modulePrompt.returnList != nil {
			sel = m.modulePrompt.returnSel
		}
		m.modulePrompt = nil
		m.openModuleListDialog(moduleID, *result.List)
		if sel >= 0 && sel < len(result.List.Rows) {
			m.dialog.sel = sel
		}
	case result.Dialog != nil:
		m.modulePrompt = nil
		m.openModuleCommandDialog(moduleID, *result.Dialog)
	case m.dialog.kind == dialogModulePrompt:
		m.escFromModulePrompt()
	}
	m.resize()
	cmds = append(cmds, m.armModuleServerTick())
	return tea.Batch(cmds...)
}

// moduleCommandDialogButtonRow is the button row: Copy link and
// Close, the focused one white on the selected background (the
// browser-login dialog's two-button pattern).
func (m Model) moduleCommandDialogButtonRow() string {
	d := m.moduleDialog
	closeBtn := lipgloss.NewStyle().Foreground(fgBase).Background(selectedBG).Render(" Close ")
	if d == nil || d.copyText == "" {
		return dialogSpaces(dialogWidth-3-7) + closeBtn + dialogSpaces(3)
	}
	copyText := " " + d.copyLabel + " "
	var copyBtn string
	if d.copyFocus {
		copyBtn = lipgloss.NewStyle().Foreground(fgBase).Background(selectedBG).Render(copyText)
		closeBtn = dlgStyle(fgMuted, false).Render(" Close ")
	} else {
		copyBtn = dlgStyle(fgMuted, false).Render(copyText)
	}
	return dialogSpaces(dialogWidth-3-len(copyText)-1-7) + copyBtn + dialogSpaces(1) + closeBtn + dialogSpaces(3)
}

// moduleCommandDialogButtonAt maps a screen coordinate to a
// dialog button (0 = Copy link, 1 = Close, -1 = neither), for
// mouse clicks.
func (m Model) moduleCommandDialogButtonAt(x, y int) int {
	if m.moduleDialog == nil || m.dialog.kind != dialogModuleCommand {
		return -1
	}
	rows := m.moduleCommandDialogRows()
	if y != dialogTop+len(rows)-2 {
		return -1
	}
	dx := dialogXFor(m.width, m.dialog.kind)
	closeX := dx + dialogWidth - 3 - 7
	if x >= closeX && x < closeX+7 {
		return 1
	}
	if m.moduleDialog.copyText != "" {
		copyW := len(m.moduleDialog.copyLabel) + 2
		copyX := closeX - 1 - copyW
		if x >= copyX && x < copyX+copyW {
			return 0
		}
	}
	return -1
}

// hintLine is the dialog's footer hint: copy keys plus each
// declared key action ("Ctrl+R rotate token"). While a Confirm
// action is armed it is that action's confirm line instead,
// reported armed so it renders in the destructive style.
func (s *moduleCommandDialogState) hintLine() (string, bool) {
	if s.armedKeyAction != "" {
		for _, ka := range s.keyActions {
			if ka.Action == s.armedKeyAction {
				if ka.ConfirmLabel != "" {
					return ka.ConfirmLabel, true
				}
				return "Press " + formatDialogKey(ka.Key) + " again to confirm", true
			}
		}
	}
	var parts []string
	if s.copyText != "" {
		if len(s.keyActions) == 0 {
			return "Click the URL to copy it · Tab: Copy link / Close", false
		}
		parts = append(parts, "Tab: Copy/Close")
	}
	for _, ka := range s.keyActions {
		part := formatDialogKey(ka.Key)
		if ka.Label != "" {
			part += " " + ka.Label
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " · "), false
}

// formatDialogKey renders a Bubble Tea key name for display:
// "ctrl+r" -> "Ctrl+R".
func formatDialogKey(key string) string {
	parts := strings.Split(key, "+")
	for i, p := range parts {
		switch p {
		case "ctrl":
			parts[i] = "Ctrl"
		case "alt":
			parts[i] = "Alt"
		case "shift":
			parts[i] = "Shift"
		default:
			if len(p) == 1 {
				parts[i] = strings.ToUpper(p)
			}
		}
	}
	return strings.Join(parts, "+")
}

// moduleCommandDialogRows builds the dialog rows: header, the
// wrapped body lines, the copy outcome, and the button row.
func (m Model) moduleCommandDialogRows() []string {
	d := &listDialog{width: dialogWidth, indent: 3, titleWhite: true, headerRight: "esc"}
	state := m.moduleDialog
	if state == nil {
		d.title = "Module"
		return []string{d.blankRow(), d.headerRow(), d.blankRow(), d.blankRow()}
	}
	d.title = state.title
	inner := dialogWidth - 2*3
	rows := []string{d.blankRow(), d.headerRow(), d.blankRow()}
	for _, line := range state.lines {
		if line == "" {
			rows = append(rows, d.blankRow())
			continue
		}
		for _, wrapped := range wrapText(line, inner) {
			rows = append(rows, dialogSpaces(3)+dlgStyle(fgBase, false).Render(wrapped)+dialogSpaces(maxInt(0, dialogWidth-3-len([]rune(wrapped)))))
		}
	}
	rows = append(rows, d.blankRow())
	if state.copied {
		rows = append(rows, dialogSpaces(3)+lipgloss.NewStyle().Foreground(successFG).Background(dialogBG).Render("Link copied")+dialogSpaces(dialogWidth-3-len("Link copied")))
	}
	if state.copyFailed {
		for _, wrapped := range wrapText("Clipboard is not supported by this terminal — nothing was copied. Copy the URL above by hand.", inner) {
			rows = append(rows, dialogSpaces(3)+dlgStyle(fgMuted, false).Render(wrapped)+dialogSpaces(maxInt(0, dialogWidth-3-len([]rune(wrapped)))))
		}
	}
	if hint, armed := state.hintLine(); hint != "" {
		style := dlgStyle(fgMuted, false)
		if armed {
			style = lipgloss.NewStyle().Foreground(errorFG).Background(dialogBG)
		}
		for _, wrapped := range wrapText(hint, inner) {
			rows = append(rows, dialogSpaces(3)+style.Render(wrapped)+dialogSpaces(maxInt(0, dialogWidth-3-len([]rune(wrapped)))))
		}
		rows = append(rows, d.blankRow())
	}
	rows = append(rows, m.moduleCommandDialogButtonRow(), d.blankRow())
	return rows
}

// moduleCommandDialogURLLine reports whether a dialog body line
// shows the copyable URL: the line is the copy value itself, or
// the plain "URL: ..." display line (the /modules status view).
func (m Model) moduleCommandDialogURLLine(line string) bool {
	if m.moduleDialog == nil {
		return false
	}
	if m.moduleDialog.copyText != "" && line == m.moduleDialog.copyText {
		return true
	}
	return strings.HasPrefix(line, "URL: ")
}

// moduleCommandDialogURLRows returns the rendered row indexes
// (relative to the dialog top) that show the copyable URL. Found
// from the dialog state (copyText + lines), not from the
// rendered text: the walk mirrors moduleCommandDialogRows —
// blank, header, blank, then each body line wrapped at the
// inner width — so the indexes line up with the rows on screen,
// including wrapped continuation lines of a long URL.
func (m Model) moduleCommandDialogURLRows() map[int]bool {
	rows := map[int]bool{}
	if m.moduleDialog == nil {
		return rows
	}
	inner := dialogWidth - 2*3
	rel := 3 // blank, header, blank
	for _, line := range m.moduleDialog.lines {
		n := 1
		if line != "" {
			n = len(wrapText(line, inner))
		}
		if m.moduleCommandDialogURLLine(line) {
			for i := 0; i < n; i++ {
				rows[rel+i] = true
			}
		}
		rel += n
	}
	return rows
}

// moduleCommandDialogURLRow reports whether a rendered row index
// (relative to the dialog top) shows the copyable URL.
func (m Model) moduleCommandDialogURLRow(rel int) bool {
	return m.moduleCommandDialogURLRows()[rel]
}

// --- clients, sessions, tasks ------------------------------------------------

// sanitizeClientName keeps a client-reported name printable and
// short for tab titles and status reports.
func sanitizeClientName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsPrint(r) && r != '\n' {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// bindClientSession records sessionID as one of the client's
// tabs and the client as its owner. Ownership lives in
// sessionClients; clientSessions is the client's tab set.
func (m *Model) bindClientSession(client module.ClientInfo, sessionID string) {
	client.Name = sanitizeClientName(client.Name)
	client.ReportedName = sanitizeClientName(client.ReportedName)
	state := m.ensureModuleHost()
	if state.clientSessions[client.ID] == nil {
		state.clientSessions[client.ID] = map[string]bool{}
	}
	state.clientSessions[client.ID][sessionID] = true
	state.sessionClients[sessionID] = client
}

// unbindClientSession drops a closing tab from its owner's set
// (and from the default slot when it was the default, so the
// next ensure/task recreates a default). The client keeps its
// identity and its other tabs.
func (m *Model) unbindClientSession(sessionID string) {
	state := m.ensureModuleHost()
	owner, ok := state.sessionClients[sessionID]
	delete(state.sessionClients, sessionID)
	if !ok {
		return
	}
	if set := state.clientSessions[owner.ID]; set != nil {
		delete(set, sessionID)
		if len(set) == 0 {
			delete(state.clientSessions, owner.ID)
		}
	}
	if state.clientDefault[owner.ID] == sessionID {
		delete(state.clientDefault, owner.ID)
	}
}

// maxClientSessionsPerClient bounds how many tabs one client
// identity may hold open at once (default plus extras). It is
// a runaway-client guard, not a permission boundary: acting in
// the human's or another client's tab does not count.
const maxClientSessionsPerClient = 10

// clientOpenSessions returns the client's open owned tabs in
// tab order. Stale ids in the ownership set do not count.
func (m *Model) clientOpenSessions(clientID string) []*Session {
	state := m.ensureModuleHost()
	set := state.clientSessions[clientID]
	var out []*Session
	for i := range m.sessions {
		if set[m.sessions[i].id] {
			out = append(out, &m.sessions[i])
		}
	}
	return out
}

// normalizeOriginName is the comparison form of a client name
// or kind for origin matching: sanitized, lower-cased,
// whitespace collapsed — the same normalization the module
// applies to its stable identity, so "ChatGPT" on a live tab
// matches a reconnect reporting " chatgpt ".
func normalizeOriginName(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(sanitizeClientName(name))), " ")
}

// rebindClientSessions reattaches live client tabs whose
// ownership record is missing (for example after an identity
// change that did not migrate it) to a reconnecting client.
// While client sessions are temporary they are not restored
// after a relaunch, so this only sees tabs still open in this
// run; if persistence is enabled later, the same machinery
// rebinds restored tabs by origin. Every open tab whose origin
// matches the client's normalized display or reported name and
// kind, when the client reports one, and that no live client
// owns is bound to this client — a tab another live client
// owns is never stolen, and a local tab (empty origin) never
// matches. When the client has no default yet, the first
// rebound tab in tab order becomes it, deterministically;
// extra tabs stay owned extras the client can use or close.
// Rebinding creates nothing, so read paths (list_sessions,
// list_models) may call it freely.
func (m *Model) rebindClientSessions(client module.ClientInfo) {
	if client.ID == "" {
		return
	}
	name := normalizeOriginName(client.Name)
	if name == "" {
		return
	}
	reported := normalizeOriginName(client.ReportedName)
	kind := normalizeOriginName(client.Kind)
	state := m.ensureModuleHost()
	client.Name = sanitizeClientName(client.Name)
	client.ReportedName = sanitizeClientName(client.ReportedName)
	first := ""
	for i := range m.sessions {
		s := &m.sessions[i]
		// A tab stamped with an authoritative origin key
		// (a created client) rebinds only to that exact
		// client, and such a client rebinds only its own
		// stamped tabs: name matching never crosses the
		// boundary, so a created client reporting ChatGPT
		// and ChatGPT on the global token keep separate
		// tabs, in either connect order.
		if s.OriginID != "" || client.OriginID != "" {
			if s.OriginID == "" || s.OriginID != client.OriginID {
				continue
			}
			if kind != "" && normalizeOriginName(s.OriginKind) != kind {
				continue
			}
			if _, owned := state.sessionClients[s.id]; owned {
				continue
			}
			m.bindClientSession(client, s.id)
			if first == "" {
				first = s.id
			}
			continue
		}
		originDisplay := normalizeOriginName(s.OriginClient)
		originReported := normalizeOriginName(s.OriginReported)
		matches := originDisplay == name ||
			(reported != "" && originDisplay == reported) ||
			(originReported != "" && (originReported == name ||
				(reported != "" && originReported == reported)))
		if !matches {
			continue
		}
		if kind != "" && normalizeOriginName(s.OriginKind) != kind {
			continue
		}
		if _, owned := state.sessionClients[s.id]; owned {
			continue
		}
		m.bindClientSession(client, s.id)
		if first == "" {
			first = s.id
		}
	}
	if first != "" {
		if _, ok := state.clientDefault[client.ID]; !ok {
			state.clientDefault[client.ID] = first
		}
	}
}

// ownedClientSession resolves a session the client claims as
// its own: the tab must be open and sessionClients must name
// this client as its owner. Anything else is nil. A live
// unowned tab of this client rebinds first. On success the
// stored client
// identity is refreshed (name/auth may have been re-reported
// on reconnect). This is the default-tab resolver; acting in a
// named tab goes through targetClientSession, which has no
// ownership restriction.
func (m *Model) ownedClientSession(client module.ClientInfo, sessionID string) *Session {
	if client.ID == "" || sessionID == "" {
		return nil
	}
	state := m.ensureModuleHost()
	owner, ok := state.sessionClients[sessionID]
	if !ok || owner.ID != client.ID {
		m.rebindClientSessions(client)
		owner, ok = state.sessionClients[sessionID]
		if !ok || owner.ID != client.ID {
			return nil
		}
	}
	s := m.sessionByID(sessionID)
	if s == nil {
		return nil
	}
	client.Name = sanitizeClientName(client.Name)
	client.ReportedName = sanitizeClientName(client.ReportedName)
	state.sessionClients[s.id] = client
	if m.refreshClientOrigin(s, client) {
		m.persistSession(s)
		m.persistOpenTabs()
	}
	return s
}

// targetClientSession resolves a session a client named to act
// in: any open tab — its own, another client's, or the local
// user's window. Full access has no ownership restriction;
// only a session that is not open (closed or invented) is nil,
// refused as "unknown session". The client's own live tabs
// rebind first, and acting in its own tab refreshes its stored
// identity like ownedClientSession. A foreign tab is returned
// untouched: never rebound, never re-stamped with the acting
// client's origin — the acting client is named on the rows and
// traces it leaves there instead.
func (m *Model) targetClientSession(client module.ClientInfo, sessionID string) *Session {
	if client.ID == "" || sessionID == "" {
		return nil
	}
	s := m.ownedClientSession(client, sessionID)
	if s == nil {
		s = m.sessionByID(sessionID)
	}
	if s != nil {
		m.migrateLegacySessionID(s)
	}
	return s
}

// migrateLegacySessionID gives a session still carrying a
// legacy in-memory id ("s1", "s2", …) its durable id now, in
// memory only: the id a client was told (list_sessions, a
// control reply) must stay valid after the first save, which
// would otherwise migrate it under the client. The rename
// moves background jobs and rewind checkpoints exactly like
// persistSession's migration; the store row still appears at
// the first real save, under this same id.
func (m *Model) migrateLegacySessionID(s *Session) {
	if isDurableSessionID(s.id) {
		return
	}
	oldID := s.id
	s.id = NewDurableSessionID()
	if m.bgJobs != nil {
		m.bgJobs.renameSession(oldID, s.id)
	}
	renameRewindSession(oldID, s.id)
}

// actingClientName is the display name of the client acting,
// for origins, traces and the strip: the acting client, never
// the tab's owner — a client working in the user's window or
// another client's tab is still named as itself.
func actingClientName(client module.ClientInfo) string {
	if name := sanitizeClientName(client.Name); name != "" {
		return name
	}
	return "External client"
}

// clientDisplayTitle is the title a new client tab gets when
// the client asked for none (or the name collides): the
// client's name, disambiguated with the id's tail like the
// default tab always was.
func (m *Model) clientDisplayTitle(client module.ClientInfo, title string) string {
	title = sanitizeClientName(title)
	if title == "" {
		title = client.Name
	}
	if title == "" {
		title = "MCP client"
	}
	for i := range m.sessions {
		if m.sessions[i].title == title {
			short := client.ID
			if len(short) > 4 {
				short = short[len(short)-4:]
			}
			return title + " · " + short
		}
	}
	return title
}

// createClientSession appends one new tab bound to the client,
// without stealing focus: a client-owned session with a durable
// id, the current model, build mode and the client's origin
// stamped, titled as asked (a custom title, so title generation
// never renames it away). persistSession/persistOpenTabs apply
// the clientSessionsPersist policy: temporary and unregistered
// for now, durable if that switch is enabled later. The caller
// decides whether it becomes the default tab and what trace it
// carries.
func (m *Model) createClientSession(client module.ClientInfo, title string) *Session {
	model := ""
	if len(m.sessions) > 0 {
		model = m.cur().model
	}
	if model == "" {
		model = m.resolveStartupModel()
	}
	s := newSession(NewDurableSessionID(), model, "build")
	s.clientOwned = true
	s.title = m.clientDisplayTitle(client, title)
	s.customTitle = true
	s.dir = m.cwd
	stampSessionOrigin(&s, client)
	m.sessions = append(m.sessions, s)
	m.bindClientSession(client, s.id)
	created := &m.sessions[len(m.sessions)-1]
	m.markClientActivity(created)
	m.persistSession(created)
	m.persistOpenTabs()
	m.resize()
	return created
}

// ensureClientSession creates or reuses the client's default
// tab, without stealing focus: the live default first, then a
// live tab rebound by origin, and only then a new tab. Closing
// the default tab (by the client or the local user) does not
// end the client: the next ensure recreates a default while
// extra tabs stay open, unless the client already holds the
// per-client cap — then the first owned tab becomes the
// default instead of creating an eleventh.
func (m *Model) ensureClientSession(client module.ClientInfo) (*Session, error) {
	if client.ID == "" {
		return nil, fmt.Errorf("client id is required")
	}
	client.Name = sanitizeClientName(client.Name)
	state := m.ensureModuleHost()
	if id, ok := state.clientDefault[client.ID]; ok {
		if s := m.ownedClientSession(client, id); s != nil {
			m.markClientActivity(s)
			return s, nil
		}
		delete(state.clientDefault, client.ID)
	}
	m.rebindClientSessions(client)
	if id, ok := state.clientDefault[client.ID]; ok {
		if s := m.ownedClientSession(client, id); s != nil {
			m.markClientActivity(s)
			return s, nil
		}
		delete(state.clientDefault, client.ID)
	}
	if owned := m.clientOpenSessions(client.ID); len(owned) >= maxClientSessionsPerClient {
		s := owned[0]
		state.clientDefault[client.ID] = s.id
		m.markClientActivity(s)
		return s, nil
	}
	s := m.createClientSession(client, "")
	state.clientDefault[client.ID] = s.id
	return s, nil
}

// appendClientTrace leaves the green system row a client's
// session-control action leaves in a tab, so the history shows
// what the client did while the tab lives. The caller calls
// persistSession, which applies the current policy.
func (m *Model) appendClientTrace(s *Session, client module.ClientInfo, body string) {
	name := sanitizeClientName(client.Name)
	if name == "" {
		name = m.clientDisplayName(s.id)
	}
	kind := sanitizeClientName(client.Kind)
	if kind == "" {
		kind = s.OriginKind
	}
	m.appendToSession(s, Message{Role: "system", Body: body, OriginClient: name, OriginKind: kind})
	m.markClientActivity(s)
}

// noteClientControl names a session-control action on the
// strip for a few seconds and restarts the idle countdown, so
// the action is seen live from any tab and the row then
// settles back to static idle with no tick armed.
func (m *Model) noteClientControl(client module.ClientInfo, text string) {
	state := m.ensureModuleHost()
	name := sanitizeClientName(client.Name)
	if name == "" {
		name = "External client"
	}
	state.lastControlClient = name
	state.lastControlText = text
	state.lastControlAt = time.Now()
	m.touchServerActivity()
	m.resize()
}

// openClientSession opens one more temporary tab for the
// client, without stealing focus, up to the per-client cap.
// The new tab says who opened it.
func (m *Model) openClientSession(client module.ClientInfo, title string) (*Session, error) {
	if client.ID == "" {
		return nil, fmt.Errorf("client id is required")
	}
	client.Name = sanitizeClientName(client.Name)
	// Live tabs rebind first, so the cap counts every tab this
	// identity already holds.
	m.rebindClientSessions(client)
	if len(m.clientOpenSessions(client.ID)) >= maxClientSessionsPerClient {
		return nil, fmt.Errorf("session limit reached: you already have %d open temporary sessions; reuse an existing session or close one before opening another", maxClientSessionsPerClient)
	}
	s := m.createClientSession(client, title)
	name := client.Name
	if name == "" {
		name = m.clientDisplayName(s.id)
	}
	m.appendClientTrace(s, client, name+" opened this tab.")
	m.persistSession(s)
	m.noteClientControl(client, "opened tab “"+s.title+"”")
	return s, nil
}

// closeClientSession closes one open tab the client named
// (its own, another client's, or the user's — full access),
// reusing closeSession: its remote tasks are cancelled. A
// temporary client tab and its history are discarded; a human
// tab joins recently-closed and its stored row persists (no
// delete-row control exists). The closing tab's history and,
// when the client has another tab, that tab both trace the
// close; the strip names it either way. Focus never moves to
// the client: closeSession only adjusts the active index when
// the closed tab was the one being looked at.
func (m *Model) closeClientSession(client module.ClientInfo, sessionID string) (module.SessionInfo, tea.Cmd, error) {
	s := m.targetClientSession(client, sessionID)
	if s == nil {
		return module.SessionInfo{}, nil, fmt.Errorf("unknown session")
	}
	info := m.sessionInfo(s)
	name := sanitizeClientName(client.Name)
	if name == "" {
		name = m.clientDisplayName(s.id)
	}
	m.appendClientTrace(s, client, name+" closed this tab.")
	m.persistSession(s)
	// Another of the client's tabs traces the close too, so it
	// is visible in a tab that stays open.
	otherID := ""
	for i := range m.sessions {
		if m.sessions[i].id != sessionID && m.ownedClientSession(client, m.sessions[i].id) != nil {
			otherID = m.sessions[i].id
			break
		}
	}
	idx := -1
	for i := range m.sessions {
		if m.sessions[i].id == sessionID {
			idx = i
			break
		}
	}
	m.closeSession(idx)
	if otherID != "" {
		if still := m.sessionByID(otherID); still != nil {
			m.appendClientTrace(still, client, name+" closed the tab “"+info.Title+"”.")
			m.persistSession(still)
		}
	}
	m.noteClientControl(client, "closed tab “"+info.Title+"”")
	// Closing cancelled the tab's remote tasks; the next queued
	// task's start command rides back instead of waiting for a
	// later path to drain it.
	return info, m.takePendingModuleCmd(), nil
}

// renameClientSession renames one open tab the client named
// (its own, another client's, or the user's — full access),
// with a green trace in the tab and the strip naming it.
func (m *Model) renameClientSession(client module.ClientInfo, sessionID, title string) (*Session, error) {
	s := m.targetClientSession(client, sessionID)
	if s == nil {
		return nil, fmt.Errorf("unknown session")
	}
	title = sanitizeClientName(title)
	if title == "" {
		return nil, fmt.Errorf("title is required")
	}
	s.title = title
	s.customTitle = true
	name := sanitizeClientName(client.Name)
	if name == "" {
		name = m.clientDisplayName(s.id)
	}
	m.appendClientTrace(s, client, name+" renamed this tab to “"+title+"”.")
	m.persistSession(s)
	m.persistOpenTabs()
	m.noteClientControl(client, "renamed tab to “"+title+"”")
	return s, nil
}

// setClientSessionModel changes the model of one open session
// the client named (its own, another client's, or the user's),
// validated exactly like a turn's model
// (providerForModel). Only the session changes: the local
// user's selected/recent preferences are never touched, a
// running turn keeps the model it captured at start, and a
// queued task reads the new model when it starts. An unknown
// id fails with a short list of valid ones.
func (m *Model) setClientSessionModel(client module.ClientInfo, sessionID, modelID string) (*Session, error) {
	s := m.targetClientSession(client, sessionID)
	if s == nil {
		return nil, fmt.Errorf("unknown session")
	}
	modelID = strings.TrimSpace(modelID)
	if _, ok := m.providerForModel(modelID); !ok {
		valid := make([]string, 0, len(m.knownModels()))
		for _, k := range m.knownModels() {
			valid = append(valid, k.sessionID)
		}
		if len(valid) == 0 {
			return nil, fmt.Errorf("unknown model %q; no models are configured", modelID)
		}
		short := valid
		more := ""
		if len(short) > 20 {
			short = short[:20]
			more = fmt.Sprintf(", +%d more (list_models)", len(valid)-20)
		}
		return nil, fmt.Errorf("unknown model %q; valid models: %s%s", modelID, strings.Join(short, ", "), more)
	}
	s.model = modelID
	name := sanitizeClientName(client.Name)
	if name == "" {
		name = m.clientDisplayName(s.id)
	}
	m.appendClientTrace(s, client, name+" changed the model to "+modelID+".")
	m.persistSession(s)
	m.noteClientControl(client, "changed the model to "+modelID)
	return s, nil
}

// listClientModels reports the known models (id + provider,
// never keys or URLs) and every open session with the model
// it currently uses — the client may set any of them.
func (m *Model) listClientModels(client module.ClientInfo) (module.ModelCatalog, error) {
	if client.ID == "" {
		return module.ModelCatalog{}, fmt.Errorf("client id is required")
	}
	m.rebindClientSessions(client)
	catalog := module.ModelCatalog{}
	for _, k := range m.knownModels() {
		catalog.Models = append(catalog.Models, module.SelectableModel{ID: k.sessionID, Provider: k.key.Provider})
	}
	for i := range m.sessions {
		catalog.Sessions = append(catalog.Sessions, m.sessionInfo(&m.sessions[i]))
	}
	return catalog, nil
}

// sessionInfo reports one tab to a module.
func (m Model) sessionInfo(s *Session) module.SessionInfo {
	info := module.SessionInfo{
		ID:        s.id,
		Title:     s.title,
		Directory: s.dir,
		Model:     s.model,
		Mode:      s.mode,
		Running:   s.running,
		Active:    len(m.sessions) > 0 && m.cur() == s,
	}
	if info.Directory == "" {
		info.Directory = m.cwd
	}
	if m.moduleHost != nil {
		if client, ok := m.moduleHost.sessionClients[s.id]; ok {
			info.ClientID = client.ID
			info.ClientName = client.Name
		}
	}
	return info
}

func (m Model) listSessionInfos() []module.SessionInfo {
	out := make([]module.SessionInfo, 0, len(m.sessions))
	for i := range m.sessions {
		out = append(out, m.sessionInfo(&m.sessions[i]))
	}
	return out
}

func (m Model) hostStatus() module.HostStatus {
	active, queued := m.moduleTaskCounts()
	status := module.HostStatus{
		WorkingDir:     m.cwd,
		PermissionMode: m.permMode,
		ActiveTasks:    active,
		QueuedTasks:    queued,
		Sessions:       m.listSessionInfos(),
	}
	if len(m.sessions) > 0 {
		status.Model = m.cur().model
		if p, ok := m.providerForModel(status.Model); ok {
			status.Provider = p.ID
		}
	}
	return status
}

// newModuleTaskID mints a high-entropy task id.
func newModuleTaskID() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "task_" + hex.EncodeToString(raw[:]), nil
}

// startModuleTask accepts one remote prompt: with an explicit
// session it continues that open tab — the client's own,
// another client's, or the user's window (a closed or invented
// id is refused as unknown); with
// none it ensures the client's default tab, recreating it after
// a close. The task queues FIFO, and the head starts at once
// when nothing remote is running. The prompt enters the
// transcript only when its turn starts, so a queued prompt never
// leaks into an earlier turn's history.
func (m *Model) startModuleTask(req module.TaskRequest) (module.TaskHandle, tea.Cmd, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return module.TaskHandle{}, nil, fmt.Errorf("prompt is required")
	}
	if req.Client.ID == "" {
		return module.TaskHandle{}, nil, fmt.Errorf("client id is required")
	}
	state := m.ensureModuleHost()
	var s *Session
	if req.SessionID != "" {
		s = m.targetClientSession(req.Client, req.SessionID)
		if s == nil {
			return module.TaskHandle{}, nil, fmt.Errorf("unknown session")
		}
	} else {
		var err error
		s, err = m.ensureClientSession(req.Client)
		if err != nil {
			return module.TaskHandle{}, nil, err
		}
	}
	if _, ok := m.providerForModel(s.model); !ok {
		return module.TaskHandle{}, nil, fmt.Errorf("no provider is configured for the current model; connect a provider first with /login")
	}
	id, err := newModuleTaskID()
	if err != nil {
		return module.TaskHandle{}, nil, err
	}
	client := req.Client
	client.Name = sanitizeClientName(client.Name)
	client.ReportedName = sanitizeClientName(client.ReportedName)
	rec := &moduleTaskRecord{
		client: client,
		status: module.TaskStatus{
			ID:        id,
			ClientID:  req.Client.ID,
			SessionID: s.id,
			State:     module.TaskQueued,
			Prompt:    req.Prompt,
			CreatedAt: time.Now(),
		},
		done: make(chan struct{}),
	}
	state.nextSeq++
	rec.seq = state.nextSeq
	state.mu.Lock()
	state.tasks[id] = rec
	state.mu.Unlock()
	state.queue = append(state.queue, id)
	m.updateModuleQueuePositions()
	// The queued task is visible at once — strip and tab dot —
	// even though its prompt enters the transcript only when
	// the turn starts.
	m.markClientActivity(s)
	m.touchServerActivity()
	cmd := m.tryStartNextModuleAction()
	st := rec.snapshot()
	return module.TaskHandle{ID: id, SessionID: s.id, State: st.State}, tea.Batch(cmd, m.armModuleServerTick()), nil
}

// updateModuleQueuePositions renumbers the queued tasks 1-based
// in the unified FIFO: a direct call queued ahead of a task
// counts in its position, so the number a client polls is the
// number of remote actions ahead of it.
func (m *Model) updateModuleQueuePositions() {
	state := m.ensureModuleHost()
	type queuedAction struct {
		seq  int64
		task *moduleTaskRecord // nil for a direct call
	}
	var actions []queuedAction
	for _, id := range state.queue {
		if rec := m.moduleTaskRecord(id); rec != nil {
			actions = append(actions, queuedAction{rec.seq, rec})
		}
	}
	for _, rec := range state.directQueue {
		actions = append(actions, queuedAction{rec.seq, nil})
	}
	sort.Slice(actions, func(i, j int) bool { return actions[i].seq < actions[j].seq })
	for i, action := range actions {
		if action.task == nil {
			continue
		}
		pos := i + 1
		action.task.update(func(st *module.TaskStatus) {
			if st.State == module.TaskQueued {
				st.QueuePosition = pos
			}
		})
	}
}

func (m Model) moduleTaskRecord(id string) *moduleTaskRecord {
	if m.moduleHost == nil {
		return nil
	}
	m.moduleHost.mu.Lock()
	defer m.moduleHost.mu.Unlock()
	return m.moduleHost.tasks[id]
}

// tryStartNextModuleAction starts the head of the FIFO queue when
// no remote action is running. Tasks and direct calls share the
// one FIFO (seq decides the head): strict order, so a head
// waiting on a local turn in its own tab (or its inbox) blocks
// later remote actions and remote work completes in arrival
// order. A head whose tab closed or whose provider vanished
// fails and the next action is tried in the same call.
func (m *Model) tryStartNextModuleAction() tea.Cmd {
	state := m.ensureModuleHost()
	if state.activeID != "" || state.activeDirect != nil {
		return nil
	}
	for len(state.queue) > 0 || len(state.directQueue) > 0 {
		// The earlier head goes first; a direct head that
		// starts returns its command, a blocked one (local
		// turn in its tab) stops the queue, a failed one
		// (tab closed) lets the loop try the next action.
		if len(state.directQueue) > 0 {
			directSeq := state.directQueue[0].seq
			taskSeq := int64(-1)
			if len(state.queue) > 0 {
				if rec := m.moduleTaskRecord(state.queue[0]); rec != nil {
					taskSeq = rec.seq
				}
			}
			if taskSeq < 0 || directSeq < taskSeq {
				cmd, blocked := m.tryStartDirectHead()
				if cmd != nil || blocked {
					return cmd
				}
				continue
			}
		}
		if len(state.queue) == 0 {
			continue
		}
		id := state.queue[0]
		rec := m.moduleTaskRecord(id)
		if rec == nil {
			state.queue = state.queue[1:]
			continue
		}
		st := rec.snapshot()
		s := m.sessionByID(st.SessionID)
		if s == nil {
			state.queue = state.queue[1:]
			rec.finish(module.TaskError, "", "the client's session was closed before the task started")
			continue
		}
		if s.running || len(s.inbox) > 0 {
			// A local turn (or a queued local steer) owns the
			// tab; the terminal hook retries when it ends.
			return nil
		}
		if _, ok := m.providerForModel(s.model); !ok {
			state.queue = state.queue[1:]
			rec.finish(module.TaskError, "", "no provider is configured for the current model; connect a provider first with /login")
			continue
		}
		state.queue = state.queue[1:]
		state.activeID = id
		rec.startIndex = len(s.messages)
		rec.update(func(st *module.TaskStatus) {
			st.State = module.TaskRunning
			st.QueuePosition = 0
			st.StartedAt = time.Now()
			st.Activity = "Waiting for " + m.modelNameFor(s) + "…"
		})
		m.updateModuleQueuePositions()
		// The prompt enters the transcript stamped with the
		// acting client's origin (name snapshot from the live
		// connection): green bar, client label, white body —
		// also in the user's window or another client's tab,
		// where the tab's own origin is not who acted. The
		// tab's origin snapshot refreshes only when it is the
		// acting client's own tab. The origin never reaches
		// the model (agentHistory).
		originClient, originKind := actingClientName(rec.client), sanitizeClientName(rec.client.Kind)
		if owner, ok := state.sessionClients[s.id]; ok && owner.ID == rec.client.ID {
			m.refreshClientOrigin(s, rec.client)
			originClient, originKind = s.OriginClient, s.OriginKind
		}
		m.appendToSession(s, Message{Role: "user", Body: st.Prompt, OriginClient: originClient, OriginKind: originKind})
		m.markClientActivity(s)
		m.persistSession(s)
		m.persistOpenTabs()
		cmd := m.startAgentLoopFor(s, permFull)
		if cmd == nil {
			// The provider vanished between the check and the
			// start: fail the task, do not echo like submit.
			state.activeID = ""
			m.appendToSession(s, Message{Role: "system", Body: "No provider is configured for the current model. Connect a provider first with /login.", OriginClient: originClient, OriginKind: originKind})
			m.persistSession(s)
			rec.finish(module.TaskError, "", "no provider is configured for the current model; connect a provider first with /login")
			m.resize()
			continue
		}
		m.touchServerActivity()
		m.resize()
		return cmd
	}
	m.updateModuleQueuePositions()
	return nil
}

// --- direct calls ---------------------------------------------------------

// directToolHints is the bounded direct-call surface: exactly
// these harness tools, no task/question/todowrite/skill, no LSP
// and no dynamic MCP tools (a client delegating is start_task;
// a client asking the user a question would block on the wrong
// person; recursion through another MCP server is out). The
// value is the MCP annotation hints for the tool.
var directToolHints = map[string]module.DirectToolDef{
	"shell":       {Destructive: true, OpenWorld: true},
	"read":        {ReadOnly: true},
	"write":       {Destructive: true},
	"edit":        {Destructive: true},
	"apply_patch": {Destructive: true},
	"glob":        {ReadOnly: true},
	"grep":        {ReadOnly: true},
	"list":        {ReadOnly: true},
	"webfetch":    {ReadOnly: true, OpenWorld: true},
	"websearch":   {ReadOnly: true, OpenWorld: true},
}

// directToolDefinitions derives the direct surface from the
// agent's own static declarations (staticAgentToolsForMode, the
// list agentToolsForMode builds a turn from), filtered to the
// bounded set: same names, same schemas, never divergent. The
// only additions are the optional session_id property (which
// open tab the call lands in) and a description note
// saying the call is direct, visible and permission-gated —
// shell's note adds that web clients cut long calls, so
// background:true is the way for long commands.
func directToolDefinitions() []module.DirectToolDef {
	var out []module.DirectToolDef
	for _, tool := range staticAgentToolsForMode("build") {
		hints, ok := directToolHints[tool.Function.Name]
		if !ok {
			continue
		}
		schema, err := directToolSchema(tool)
		if err != nil {
			continue
		}
		desc := tool.Function.Description +
			"\n\nDirect call: runs at once in gopencode's working directory, " +
			"visibly in your tab in the user's terminal, with full access " +
			"(no permission prompts; deny rules always win). Direct calls queue FIFO with tasks, one remote action " +
			"at a time. Pass session_id to run it in a specific tab — any tab from list_sessions, " +
			"including the user's current window (yours:false): you have full access to every session " +
			"and do not need to open a new session to act. Omit session_id for your default tab. " +
			"The agent does not see direct calls in its " +
			"history, and direct edits are not covered by /rewind."
		if tool.Function.Name == "shell" {
			desc += " Web clients cut a single call off after tens of seconds, so for a long " +
				"command pass background:true and read its output later instead of waiting here."
		}
		def := hints
		def.Name = tool.Function.Name
		def.Description = desc
		def.InputSchema = schema
		out = append(out, def)
	}
	return out
}

// directToolSchema is the agent tool's parameters schema with
// the optional session_id property added; every other property
// and requirement is the agent's own, byte-derived from it.
func directToolSchema(tool openai.Tool) (json.RawMessage, error) {
	raw, err := json.Marshal(tool.Function.Parameters)
	if err != nil {
		return nil, err
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		schema["properties"] = props
	}
	props["session_id"] = map[string]any{
		"type":        "string",
		"description": "Optional: run in this tab (any session_id from list_sessions, including the user's window with yours:false — full access). Omit for your default tab.",
	}
	return json.Marshal(schema)
}

// acceptDirectTool validates and queues one direct call: the
// tool must be in the bounded set, the session must be open
// (any tab, or its default, ensured), and the arguments
// must be a JSON object. session_id is stripped from the
// arguments here too (the module already strips it), so the
// executor only ever sees the agent tool's own arguments. No
// provider is required: a direct call needs no model.
func (m *Model) acceptDirectTool(ctx context.Context, req module.DirectToolRequest) (*moduleDirectRecord, tea.Cmd, error) {
	if req.Client.ID == "" {
		return nil, nil, fmt.Errorf("client id is required")
	}
	if _, ok := directToolHints[req.Name]; !ok {
		return nil, nil, fmt.Errorf("unknown tool: %s", req.Name)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	args := req.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	var argMap map[string]json.RawMessage
	if err := json.Unmarshal(args, &argMap); err != nil || argMap == nil {
		return nil, nil, fmt.Errorf("invalid arguments: %s arguments must be a JSON object", req.Name)
	}
	sessionID := req.SessionID
	if raw, ok := argMap["session_id"]; ok {
		delete(argMap, "session_id")
		var named string
		if err := json.Unmarshal(raw, &named); err != nil {
			return nil, nil, fmt.Errorf("invalid arguments: session_id must be a string")
		}
		if sessionID == "" {
			sessionID = named
		}
		restripped, err := json.Marshal(argMap)
		if err != nil {
			return nil, nil, err
		}
		args = restripped
	}
	state := m.ensureModuleHost()
	var s *Session
	if sessionID != "" {
		s = m.targetClientSession(req.Client, sessionID)
		if s == nil {
			return nil, nil, fmt.Errorf("unknown session")
		}
	} else {
		var err error
		s, err = m.ensureClientSession(req.Client)
		if err != nil {
			return nil, nil, err
		}
	}
	client := req.Client
	client.Name = sanitizeClientName(client.Name)
	state.nextSeq++
	rec := &moduleDirectRecord{
		seq:       state.nextSeq,
		client:    client,
		sessionID: s.id,
		name:      req.Name,
		args:      args,
		summary: toolCallDisplay(openai.ToolCall{
			Type:     "function",
			Function: openai.FunctionCall{Name: req.Name, Arguments: string(args)},
		}),
		ctx:   ctx,
		reply: make(chan moduleDirectOutcome, 1),
	}
	state.directQueue = append(state.directQueue, rec)
	m.updateModuleQueuePositions()
	// Queued is visible at once — strip and tab dot — even
	// though the tool row lands only when the call starts.
	m.markClientActivity(s)
	m.touchServerActivity()
	m.resize()
	cmd := m.tryStartNextModuleAction()
	return rec, tea.Batch(cmd, m.armModuleServerTick()), nil
}

// acceptShareFile validates and queues one share: the session
// must be open (any tab, or its default, ensured), the path
// non-empty, and the link lifetime the module resolved inside
// the bounds the trace will claim (expiry at most 1 h, at
// least one use). The file itself is checked when the share
// reaches the head of the FIFO (module_share.go), under the
// permission policy, so a queued share approves the file as it
// is when it runs.
func (m *Model) acceptShareFile(ctx context.Context, req module.ShareFileRequest) (*moduleDirectRecord, tea.Cmd, error) {
	if req.Client.ID == "" {
		return nil, nil, fmt.Errorf("client id is required")
	}
	if strings.TrimSpace(req.Path) == "" {
		return nil, nil, fmt.Errorf("path is required")
	}
	if req.ExpiresIn <= 0 || req.ExpiresIn > time.Hour {
		return nil, nil, fmt.Errorf("expires_seconds must be between 1 and 3600")
	}
	if req.MaxUses < 1 {
		return nil, nil, fmt.Errorf("max_uses must be at least 1")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	state := m.ensureModuleHost()
	var sess *Session
	if req.SessionID != "" {
		sess = m.targetClientSession(req.Client, req.SessionID)
		if sess == nil {
			return nil, nil, fmt.Errorf("unknown session")
		}
	} else {
		var err error
		sess, err = m.ensureClientSession(req.Client)
		if err != nil {
			return nil, nil, err
		}
	}
	client := req.Client
	client.Name = sanitizeClientName(client.Name)
	share := req
	share.Client = client
	state.nextSeq++
	rec := &moduleDirectRecord{
		seq:        state.nextSeq,
		client:     client,
		sessionID:  sess.id,
		name:       "share_file",
		summary:    firstLine(strings.TrimSpace(req.Path)),
		ctx:        ctx,
		reply:      make(chan moduleDirectOutcome, 1),
		share:      &share,
		shareReply: make(chan moduleShareOutcome, 1),
	}
	state.directQueue = append(state.directQueue, rec)
	m.updateModuleQueuePositions()
	m.markClientActivity(sess)
	m.touchServerActivity()
	m.resize()
	cmd := m.tryStartNextModuleAction()
	return rec, tea.Batch(cmd, m.armModuleServerTick()), nil
}

// acceptRequestUpload validates and queues one upload
// reservation: the session must be open (any tab, or its
// default, ensured), the path non-empty, and the link
// lifetime the module resolved inside the bounds the trace
// will claim (expiry at most 1 h). The destination itself is
// checked when the reservation reaches the head of the FIFO
// (module_share.go), under the permission policy, so a queued
// request reserves the path as it is when it runs.
func (m *Model) acceptRequestUpload(ctx context.Context, req module.RequestUploadRequest) (*moduleDirectRecord, tea.Cmd, error) {
	if req.Client.ID == "" {
		return nil, nil, fmt.Errorf("client id is required")
	}
	if strings.TrimSpace(req.Path) == "" {
		return nil, nil, fmt.Errorf("path is required")
	}
	if req.ExpiresIn <= 0 || req.ExpiresIn > time.Hour {
		return nil, nil, fmt.Errorf("expires_seconds must be between 1 and 3600")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	state := m.ensureModuleHost()
	var sess *Session
	if req.SessionID != "" {
		sess = m.targetClientSession(req.Client, req.SessionID)
		if sess == nil {
			return nil, nil, fmt.Errorf("unknown session")
		}
	} else {
		var err error
		sess, err = m.ensureClientSession(req.Client)
		if err != nil {
			return nil, nil, err
		}
	}
	client := req.Client
	client.Name = sanitizeClientName(client.Name)
	upload := req
	upload.Client = client
	state.nextSeq++
	rec := &moduleDirectRecord{
		seq:         state.nextSeq,
		client:      client,
		sessionID:   sess.id,
		name:        "request_upload",
		summary:     firstLine(strings.TrimSpace(req.Path)),
		ctx:         ctx,
		reply:       make(chan moduleDirectOutcome, 1),
		upload:      &upload,
		uploadReply: make(chan moduleUploadOutcome, 1),
	}
	state.directQueue = append(state.directQueue, rec)
	m.updateModuleQueuePositions()
	m.markClientActivity(sess)
	m.touchServerActivity()
	m.resize()
	cmd := m.tryStartNextModuleAction()
	return rec, tea.Batch(cmd, m.armModuleServerTick()), nil
}

// tryStartDirectHead starts the queued direct head when it is
// the FIFO head. It reports blocked when a local turn (or its
// inbox) owns the tab — the terminal hook retries — and a nil
// command unblocked when the head failed outright (its tab
// closed while queued), so the caller tries the next action.
func (m *Model) tryStartDirectHead() (tea.Cmd, bool) {
	state := m.ensureModuleHost()
	if len(state.directQueue) == 0 {
		return nil, false
	}
	rec := state.directQueue[0]
	s := m.sessionByID(rec.sessionID)
	if s == nil {
		state.directQueue = state.directQueue[1:]
		m.updateModuleQueuePositions()
		m.finishDirectOutcome(rec, module.DirectToolResult{}, fmt.Errorf("unknown session"))
		return nil, false
	}
	if s.running || len(s.inbox) > 0 {
		return nil, true
	}
	state.directQueue = state.directQueue[1:]
	state.activeDirect = rec
	m.updateModuleQueuePositions()
	// The green tool row lands BEFORE executing, like the
	// agent's toolCall row: name, argument summary, executing
	// spinner, the client's origin label. No toolCallID: the
	// agent never sees this call in its history.
	// The row names the acting client, also in a tab it does
	// not own; the tab's origin snapshot refreshes only when
	// it is the acting client's own tab.
	originClient, originKind := actingClientName(rec.client), sanitizeClientName(rec.client.Kind)
	if owner, ok := state.sessionClients[s.id]; ok && owner.ID == rec.client.ID {
		m.refreshClientOrigin(s, rec.client)
		originClient, originKind = s.OriginClient, s.OriginKind
	}
	m.appendToSession(s, Message{
		Role: "tool", Title: rec.name, Body: rec.summary,
		executing: true, directID: directRowID(rec),
		OriginClient: originClient, OriginKind: originKind,
	})
	// Busy phase like a turn's tool call, so the strip names
	// the action ("Running shell…" + first command line); the
	// session itself does not run — no inbox, no esc turn.
	call := openai.ToolCall{
		Type:     "function",
		Function: openai.FunctionCall{Name: rec.name, Arguments: string(rec.args)},
	}
	if rec.share != nil {
		// The strip names the share itself ("ChatGPT ·
		// Sharing shot.png…"), not a generic preparing phase.
		s.busyPhase = "running"
		s.busyTitle = "Sharing " + firstPromptLine(rec.summary)
		s.busyCmd = ""
	} else if rec.upload != nil {
		// The strip names the upload request itself
		// ("ChatGPT · Requesting upload foo.png…").
		s.busyPhase = "running"
		s.busyTitle = "Requesting upload " + firstPromptLine(rec.summary)
		s.busyCmd = ""
	} else {
		setToolBusyPhase(s, call, rec.summary)
	}
	s.busySecs = 0
	m.markClientActivity(s)
	m.persistSession(s)
	m.persistOpenTabs()
	m.touchServerActivity()
	// The executor is built exactly as startAgentLoopFor builds
	// a turn's, but with full access: remote work never
	// prompts, whatever /settings says for local turns — the
	// call's own gate is armed below (never consulted; deny
	// rules win), the shared background registry so a background
	// shell job's notice lands in this tab. No rewind tracker:
	// direct edits are not covered by /rewind. No client/model:
	// the bounded set has no tool that calls the model back.
	gate := newPermissionGate()
	rec.gate = gate
	ctx, cancel := context.WithCancel(rec.ctx)
	rec.cancel = cancel
	if rec.share != nil {
		// The share executor: snapshot under full access
		// (module_share.go), with this call's gate armed
		// below like a direct call's.
		cwd, permMode, sessionID, shareReq := m.cwd, permFull, s.id, *rec.share
		rules := loadPermissionRuleset()
		go func() {
			result, err := shareSnapshot(ctx, cwd, permMode, gate, sessionID, rules, shareReq)
			msg := moduleDirectDoneMsg{rec: rec, err: err}
			if err == nil {
				snapshot := result
				msg.share = &snapshot
				msg.result = ToolResult{Text: fmt.Sprintf("shared %s (%d bytes, link expires in %s, max %d uses)",
					result.Name, len(result.Data), shareExpiryText(shareReq.ExpiresIn), shareReq.MaxUses)}
			}
			state.directDone <- msg
		}()
	} else if rec.upload != nil {
		// The upload executor: reserve the destination
		// under full access (module_share.go), with this
		// call's gate armed below like a direct call's.
		// The bytes arrive later, through the module's PUT
		// endpoint — this step only validates and reserves.
		cwd, permMode, sessionID, uploadReq := m.cwd, permFull, s.id, *rec.upload
		rules := loadPermissionRuleset()
		go func() {
			result, err := uploadReserve(ctx, cwd, permMode, gate, sessionID, rules, uploadReq)
			msg := moduleDirectDoneMsg{rec: rec, err: err}
			if err == nil {
				reservation := result
				msg.upload = &reservation
				msg.result = ToolResult{Text: fmt.Sprintf("upload URL ready for %s (expires in %s, single use)",
					result.Name, shareExpiryText(uploadReq.ExpiresIn))}
			}
			state.directDone <- msg
		}()
	} else {
		exec := newRealToolExecutor(m.cwd, makePolicyAsk(permFull, m.cwd, gate, s.id, loadPermissionRuleset()))
		exec.setSession(s.id)
		m.wireWebSearch(exec)
		if m.bgJobs == nil {
			m.bgJobs = newBackgroundRegistry()
		}
		exec.bg = m.bgJobs
		exec.bgSession = s.id
		go func() {
			result, err := exec.Execute(ctx, call)
			// The result rides a command back onto the loop; the
			// channel is the command itself, so nothing here
			// touches Model state.
			state.directDone <- moduleDirectDoneMsg{rec: rec, result: result, err: err}
		}()
	}
	m.resize()
	// waitPermAskCmd arms the gate watcher: without it a turn's
	// ask would hang, since only startAgentLoopFor arms one for
	// a turn. Remote calls never ask (full access), but the
	// gate still closes with the call, so the watcher exits
	// with it. The spinner/second ticks animate the row, tab and
	// strip while the call lives and stop re-arming after it
	// (anyRunning reads the remote-activity state).
	return tea.Batch(spinnerTickCmd(), secondTickCmd(), waitPermAskCmd(gate), waitDirectDoneCmd(state.directDone)), false
}

func waitDirectDoneCmd(done chan moduleDirectDoneMsg) tea.Cmd {
	return func() tea.Msg {
		return <-done
	}
}

// directRowID is the in-memory marker pairing a direct call
// with its transcript row.
func directRowID(rec *moduleDirectRecord) string {
	return fmt.Sprintf("direct-%d", rec.seq)
}

// directActionNoun names a queued remote action in error
// text: a share is a share, an upload request is an upload
// request, everything else a direct call.
func directActionNoun(rec *moduleDirectRecord) string {
	if rec.share != nil {
		return "share"
	}
	if rec.upload != nil {
		return "upload request"
	}
	return "direct call"
}

// finishDirectOutcome delivers a direct call's outcome exactly
// once (update loop only).
func (m *Model) finishDirectOutcome(rec *moduleDirectRecord, result module.DirectToolResult, err error) {
	if rec.finished {
		return
	}
	rec.finished = true
	if rec.share != nil {
		rec.shareReply <- moduleShareOutcome{err: err}
		return
	}
	if rec.upload != nil {
		rec.uploadReply <- moduleUploadOutcome{err: err}
		return
	}
	rec.reply <- moduleDirectOutcome{result: result, err: err}
}

// handleModuleDirectDone completes a finished direct call: its
// green row gets Detail/Patch/Files and stops executing, the
// session persists, the busy phase clears, the caller gets the
// result (diff truncated like the text), and the next queued
// remote action may start. The session never ran a turn, so
// nothing here touches inbox/esc state; a local steer queued
// in the tab meanwhile is delivered now that the tab is free.
func (m *Model) handleModuleDirectDone(msg moduleDirectDoneMsg) tea.Cmd {
	state := m.ensureModuleHost()
	rec := msg.rec
	if rec == nil || rec.finished {
		return nil
	}
	if state.activeDirect == rec {
		state.activeDirect = nil
	}
	if rec.gate != nil {
		rec.gate.close()
	}
	if rec.cancel != nil {
		rec.cancel()
	}
	text := msg.result.Text
	isError := msg.err != nil
	if isError {
		text = directErrorText(msg.err)
	}
	diff := directDiffText(msg.result)
	s := m.sessionByID(rec.sessionID)
	if s == nil {
		// The tab closed while the call ran: complete the row
		// in the recently-closed copy so a human tab's stored
		// history still shows the outcome. A temporary client
		// tab is gone; the caller still gets the result.
		for i := range m.closed {
			if m.closed[i].id == rec.sessionID {
				s = &m.closed[i]
				break
			}
		}
	}
	var cmds []tea.Cmd
	if s != nil {
		row := directRow(s, rec)
		if row == nil {
			// The row left the transcript meanwhile (a local
			// compaction dropped it): append the completed
			// row so the trace survives.
			m.appendToSession(s, Message{
				Role: "tool", Title: rec.name, Body: rec.summary,
				directID:     directRowID(rec),
				OriginClient: rec.client.Name, OriginKind: rec.client.Kind,
			})
			row = directRow(s, rec)
		}
		if row != nil {
			row.executing = false
			row.Detail = text
			row.Patch = msg.result.Patch
			row.Files = msg.result.Files
		}
		s.busyPhase = ""
		s.busyTitle = ""
		s.busyCmd = ""
		if rec.share != nil && msg.share != nil {
			// The green trace of the share, next to
			// its tool row: who shared what, and how long the
			// temporary link lives. The link itself (with its
			// per-file token) never lands in the transcript.
			name := rec.client.Name
			if name == "" {
				name = m.clientDisplayName(s.id)
			}
			m.appendClientTrace(s, rec.client, fmt.Sprintf("%s shared %s (link expires in %s).",
				name, msg.share.Name, shareExpiryText(rec.share.ExpiresIn)))
		}
		if rec.upload != nil && msg.upload != nil {
			// The green trace of the upload
			// request, next to its tool row: who asked for an
			// upload URL, to where, and how long the link
			// lives. The URL itself (with its per-upload
			// token) never lands in the transcript.
			name := rec.client.Name
			if name == "" {
				name = m.clientDisplayName(s.id)
			}
			m.appendClientTrace(s, rec.client, fmt.Sprintf("%s requested an upload to %s (link expires in %s).",
				name, msg.upload.Name, shareExpiryText(rec.upload.ExpiresIn)))
		}
		m.markClientActivity(s)
		m.persistSession(s)
		if m.sessionByID(rec.sessionID) != nil {
			cmds = append(cmds, m.deliverInbox(s))
		}
	}
	if rec.share != nil {
		// A share's outcome is the snapshot or the honest
		// error (unknown session, sensitive file, denied,
		// oversize), never a DirectToolResult.
		if !rec.finished {
			rec.finished = true
			outcome := moduleShareOutcome{err: msg.err}
			if msg.share != nil {
				outcome.result = *msg.share
			}
			rec.shareReply <- outcome
		}
	} else if rec.upload != nil {
		// An upload request's outcome is the reservation
		// or the honest error (unknown session, sensitive
		// file, denied, outside the working directory),
		// never a DirectToolResult.
		if !rec.finished {
			rec.finished = true
			outcome := moduleUploadOutcome{err: msg.err}
			if msg.upload != nil {
				outcome.result = *msg.upload
			}
			rec.uploadReply <- outcome
		}
	} else {
		m.finishDirectOutcome(rec, module.DirectToolResult{
			SessionID: rec.sessionID,
			Text:      text,
			Diff:      truncateToolOutput(diff),
			IsError:   isError,
		}, nil)
	}
	m.touchServerActivity()
	m.resize()
	cmds = append(cmds, m.tryStartNextModuleAction(), m.armModuleServerTick())
	return tea.Batch(cmds...)
}

// directRow finds a direct call's transcript row by its marker.
func directRow(s *Session, rec *moduleDirectRecord) *Message {
	id := directRowID(rec)
	for i := range s.messages {
		if s.messages[i].directID == id {
			return &s.messages[i]
		}
	}
	return nil
}

// directErrorText is a failed direct call's text, mirroring the
// agent loop's tool-result wording: a user rejection reads as
// declined, everything else (deny rule, tool error, corrected
// rejection) carries its reason.
func directErrorText(err error) string {
	var denied *PermissionDeniedError
	if errors.As(err, &denied) && denied.Rule == "" {
		return "The user declined this tool call"
	}
	if IsPermissionDenied(err) || IsPermissionCorrected(err) {
		return err.Error()
	}
	return "error: " + err.Error()
}

// directDiffText is the structured diff of a direct call: the
// edit/write patch, or one section per apply_patch file.
func directDiffText(result ToolResult) string {
	if result.Patch != "" {
		return result.Patch
	}
	if len(result.Files) == 0 {
		return ""
	}
	var parts []string
	for _, f := range result.Files {
		parts = append(parts, f.path+" ("+f.status+")\n"+f.patch)
	}
	return strings.Join(parts, "\n")
}

// cancelDirectTool drops one direct call: queued, it leaves the
// FIFO with a green trace in its tab and an honest error to the
// caller; running, its executor context and permission gate
// are cancelled and the completion handler finishes its row
// (the caller still gets the cancelled outcome there). The
// next queued action may start either way.
func (m *Model) cancelDirectTool(rec *moduleDirectRecord, reason string) tea.Cmd {
	state := m.ensureModuleHost()
	if rec == nil || rec.finished {
		return nil
	}
	for i, queued := range state.directQueue {
		if queued == rec {
			state.directQueue = append(state.directQueue[:i], state.directQueue[i+1:]...)
			m.updateModuleQueuePositions()
			if s := m.sessionByID(rec.sessionID); s != nil {
				m.appendDirectCancelTrace(s, rec, reason, true)
				m.persistSession(s)
			}
			m.finishDirectOutcome(rec, module.DirectToolResult{}, fmt.Errorf("%s %s before it started", directActionNoun(rec), reason))
			m.touchServerActivity()
			m.resize()
			return tea.Batch(m.tryStartNextModuleAction(), m.armModuleServerTick())
		}
	}
	if state.activeDirect == rec {
		if rec.cancel != nil {
			rec.cancel()
		}
		if rec.gate != nil {
			rec.gate.close()
		}
	}
	return nil
}

// appendDirectCancelTrace leaves the green system row a
// cancelled queued direct call leaves in its tab. The caller
// persists the session.
func (m *Model) appendDirectCancelTrace(s *Session, rec *moduleDirectRecord, reason string, queued bool) {
	name := rec.client.Name
	if name == "" {
		name = m.clientDisplayName(s.id)
	}
	kind := rec.client.Kind
	if kind == "" {
		kind = s.OriginKind
	}
	body := name + " direct call " + reason + ": " + rec.name + ": " + firstPromptLine(rec.summary)
	if queued {
		body = name + " cancelled the queued direct call: " + rec.name + ": " + firstPromptLine(rec.summary)
	}
	if rec.share != nil {
		body = name + " share " + reason + ": " + firstPromptLine(rec.summary)
		if queued {
			body = name + " cancelled the queued share: " + firstPromptLine(rec.summary)
		}
	}
	m.appendToSession(s, Message{Role: "system", Body: body, OriginClient: name, OriginKind: kind})
	m.markClientActivity(s)
}

// cancelModuleTask cancels one queued or running remote task.
// Either way a green system row traces the cancellation in the
// client's tab; a running one stops its turn (the same cleanup
// as the cancelled-event handler, since cancelAgent drops that
// event),
// then any local steer queued in the tab is delivered and the
// next remote task may start.
func (m *Model) cancelModuleTask(id string) (module.TaskStatus, bool, tea.Cmd) {
	state := m.ensureModuleHost()
	rec := m.moduleTaskRecord(id)
	if rec == nil {
		return module.TaskStatus{}, false, nil
	}
	st := rec.snapshot()
	if st.Terminal() {
		return st, true, nil
	}
	if st.State == module.TaskQueued {
		for i, queued := range state.queue {
			if queued == id {
				state.queue = append(state.queue[:i], state.queue[i+1:]...)
				break
			}
		}
		done := rec.finish(module.TaskCancelled, "", "")
		if s := m.sessionByID(st.SessionID); s != nil {
			m.appendCancelTrace(s, rec, true)
			m.persistSession(s)
		}
		m.updateModuleQueuePositions()
		m.touchServerActivity()
		return done, true, tea.Batch(m.tryStartNextModuleAction(), m.armModuleServerTick())
	}
	// Running: stop the turn first, so starting the next task in
	// the same tab cannot be cancelled by this call.
	var cmds []tea.Cmd
	if s := m.sessionByID(st.SessionID); s != nil {
		m.cancelAgent(s.id)
		s.running = false
		s.busyPhase = ""
		s.interruptArmed = false
		collapseThinking(s)
		collapseToolRows(s)
		failPendingToolRows(s, "cancelled")
		clearExecutingToolRows(s)
		m.dropEmptyStreamingAssistant(s)
		m.finalizeRewindTurn(s)
		m.appendCancelTrace(s, rec, false)
		m.persistSession(s)
		m.persistOpenTabs()
		cmds = append(cmds, m.deliverInbox(s))
	}
	if state.activeID == id {
		state.activeID = ""
	}
	done := rec.finish(module.TaskCancelled, "", "")
	m.touchServerActivity()
	m.resize()
	cmds = append(cmds, m.tryStartNextModuleAction(), m.armModuleServerTick())
	return done, true, tea.Batch(cmds...)
}

// cancelAllModuleTasks cancels every queued and running remote
// action — tasks and direct calls alike (server stop, module
// disable, quit). deliverSteers keeps a local message queued in
// a client tab running after its remote turn is cancelled; on
// quit it is dropped with the app. A running direct call is
// interrupted through its context; its completion handler
// finishes the row and answers the caller.
func (m *Model) cancelAllModuleTasks(deliverSteers bool) tea.Cmd {
	state := m.ensureModuleHost()
	var cmds []tea.Cmd
	for _, id := range append([]string(nil), state.queue...) {
		if rec := m.moduleTaskRecord(id); rec != nil {
			st := rec.snapshot()
			rec.finish(module.TaskCancelled, "", "")
			if s := m.sessionByID(st.SessionID); s != nil {
				m.appendCancelTrace(s, rec, true)
				m.persistSession(s)
			}
		}
	}
	state.queue = nil
	for _, rec := range append([]*moduleDirectRecord(nil), state.directQueue...) {
		if s := m.sessionByID(rec.sessionID); s != nil {
			m.appendDirectCancelTrace(s, rec, "cancelled (server stopped)", true)
			m.persistSession(s)
		}
		m.finishDirectOutcome(rec, module.DirectToolResult{}, fmt.Errorf("%s cancelled (server stopped) before it started", directActionNoun(rec)))
	}
	state.directQueue = nil
	if rec := state.activeDirect; rec != nil {
		if rec.cancel != nil {
			rec.cancel()
		}
		if rec.gate != nil {
			rec.gate.close()
		}
	}
	if state.activeID != "" {
		id := state.activeID
		state.activeID = ""
		if rec := m.moduleTaskRecord(id); rec != nil {
			st := rec.snapshot()
			if s := m.sessionByID(st.SessionID); s != nil {
				m.cancelAgent(s.id)
				s.running = false
				s.busyPhase = ""
				s.interruptArmed = false
				collapseThinking(s)
				collapseToolRows(s)
				failPendingToolRows(s, "cancelled")
				clearExecutingToolRows(s)
				m.dropEmptyStreamingAssistant(s)
				m.finalizeRewindTurn(s)
				m.appendCancelTrace(s, rec, false)
				m.persistSession(s)
				m.persistOpenTabs()
				if deliverSteers {
					cmds = append(cmds, m.deliverInbox(s))
				} else {
					m.discardInbox(s)
				}
			}
			rec.finish(module.TaskCancelled, "", "")
		}
	}
	m.touchServerActivity()
	m.resize()
	return tea.Batch(cmds...)
}

// cancelModuleTasksForSession cancels the remote actions bound
// to a tab that is closing or being deleted, so no task or
// direct call waits on a session that no longer exists. The
// next action's start command is queued for the caller path
// that can return it (mouse, dialog, tab menu).
func (m *Model) cancelModuleTasksForSession(sessionID string) {
	state := m.ensureModuleHost()
	var ids []string
	for _, id := range state.queue {
		if rec := m.moduleTaskRecord(id); rec != nil && rec.snapshot().SessionID == sessionID {
			ids = append(ids, id)
		}
	}
	if state.activeID != "" {
		if rec := m.moduleTaskRecord(state.activeID); rec != nil && rec.snapshot().SessionID == sessionID {
			ids = append(ids, state.activeID)
		}
	}
	for _, id := range ids {
		if _, _, cmd := m.cancelModuleTask(id); cmd != nil {
			m.queueModuleCmd(cmd)
		}
	}
	var directs []*moduleDirectRecord
	for _, rec := range state.directQueue {
		if rec.sessionID == sessionID {
			directs = append(directs, rec)
		}
	}
	if state.activeDirect != nil && state.activeDirect.sessionID == sessionID {
		directs = append(directs, state.activeDirect)
	}
	for _, rec := range directs {
		if cmd := m.cancelDirectTool(rec, "cancelled (tab closed)"); cmd != nil {
			m.queueModuleCmd(cmd)
		}
	}
	// The client keeps its identity and its other tabs; if
	// this was its default, the next task recreates one. The
	// ownership record dies with the tab.
	m.unbindClientSession(sessionID)
}

// queueModuleCmd parks a command produced on a path that cannot
// return one (closing a tab from the mouse, disabling a module
// from the dialog); the next command-returning path drains it.
func (m *Model) queueModuleCmd(cmd tea.Cmd) {
	if cmd != nil {
		m.pendingModuleCmds = append(m.pendingModuleCmds, cmd)
	}
}

func (m *Model) takePendingModuleCmd() tea.Cmd {
	if len(m.pendingModuleCmds) == 0 {
		return nil
	}
	cmds := m.pendingModuleCmds
	m.pendingModuleCmds = nil
	return tea.Batch(cmds...)
}

// moduleTaskActivity folds a non-terminal agent event into the
// running remote task's activity phrase for get_task.
func (m *Model) moduleTaskActivity(ev agentEvent) {
	state := m.moduleHost
	if state == nil || state.activeID == "" {
		return
	}
	rec := m.moduleTaskRecord(state.activeID)
	if rec == nil || rec.snapshot().SessionID != ev.sessionID {
		return
	}
	s := m.sessionByID(ev.sessionID)
	if s == nil {
		return
	}
	phrase := s.busyPhrase(time.Now().UnixMilli())
	if phrase == "" {
		phrase = "Waiting for " + m.modelNameFor(s) + "…"
	}
	rec.update(func(st *module.TaskStatus) {
		if st.State == module.TaskRunning {
			st.Activity = phrase
		}
	})
}

// finishModuleTaskForEvent closes the running remote task on its
// turn's terminal event (called after handleAgentEvent applied
// it, so the transcript holds the final text), then starts the
// next queued task. A terminal local turn also retries the
// queue head that was waiting on that tab.
func (m *Model) finishModuleTaskForEvent(ev agentEvent) tea.Cmd {
	state := m.moduleHost
	if state == nil {
		return nil
	}
	if state.activeID != "" {
		if rec := m.moduleTaskRecord(state.activeID); rec != nil && rec.snapshot().SessionID == ev.sessionID {
			id := state.activeID
			state.activeID = ""
			switch ev.kind {
			case "done":
				result := m.moduleTaskResult(rec)
				if result == "" {
					result = ev.text
				}
				rec.finish(module.TaskDone, result, "")
			case "error":
				errText := "the turn failed"
				if ev.err != nil {
					errText = ev.err.Error()
				}
				rec.finish(module.TaskError, m.moduleTaskResult(rec), errText)
			case "interrupted":
				errText := "Step interrupted"
				if ev.err != nil {
					errText = "Step interrupted: " + ev.err.Error()
				}
				rec.finish(module.TaskError, m.moduleTaskResult(rec), errText)
			default: // cancelled
				rec.finish(module.TaskCancelled, m.moduleTaskResult(rec), "")
			}
			_ = id
			// The finished turn is unseen activity on the
			// client's tab until the user visits it.
			m.markClientActivity(m.sessionByID(ev.sessionID))
			m.touchServerActivity()
			m.resize()
			return tea.Batch(m.tryStartNextModuleAction(), m.armModuleServerTick())
		}
	}
	// A local turn ended: the queue head may have been waiting
	// on that tab.
	return tea.Batch(m.tryStartNextModuleAction(), m.armModuleServerTick())
}

// finishModuleTaskCancelled closes the running remote task when
// the user interrupts its turn with Esc Esc: cancelAgent bumps
// the generation, so the loop's cancelled event is dropped as
// stale and never reaches finishModuleTaskForEvent.
func (m *Model) finishModuleTaskCancelled(sessionID string) tea.Cmd {
	state := m.moduleHost
	if state == nil || state.activeID == "" {
		return nil
	}
	rec := m.moduleTaskRecord(state.activeID)
	if rec == nil || rec.snapshot().SessionID != sessionID {
		return nil
	}
	state.activeID = ""
	rec.finish(module.TaskCancelled, m.moduleTaskResult(rec), "")
	m.touchServerActivity()
	m.resize()
	return tea.Batch(m.tryStartNextModuleAction(), m.armModuleServerTick())
}

// moduleTaskResult collects the turn's assistant text from the
// transcript (every round's answer, in order), excluding
// thinking, tool rows, system notices and footers.
func (m Model) moduleTaskResult(rec *moduleTaskRecord) string {
	st := rec.snapshot()
	s := m.sessionByID(st.SessionID)
	if s == nil {
		return ""
	}
	start := rec.startIndex
	if start < 0 {
		start = 0
	}
	if start > len(s.messages) {
		start = len(s.messages)
	}
	var parts []string
	for _, msg := range s.messages[start:] {
		if msg.Role == "assistant" && strings.TrimSpace(msg.Body) != "" {
			parts = append(parts, msg.Body)
		}
	}
	return strings.Join(parts, "\n\n")
}
