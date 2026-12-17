package module

import (
	"context"
	"time"
)

// Host contract for non-provider modules.
//
// A provider module only has to answer model requests. A server
// module has to drive the application: accept work from outside,
// run it as ordinary agent turns in visible sessions, report the
// sessions and status, and surface activity in the TUI. It still
// may not import internal/tui, so the TUI implements TaskHost and
// hands it to the module. Every method is safe to call from a
// module's own goroutines (an HTTP handler, for example); the
// implementation marshals session work onto the TUI update loop.
//
// The contract is deliberately client-shaped rather than
// server-shaped: several external clients may be connected at the
// same time, each with its own identity and dedicated session.
// Task execution may serialize behind the host, but clients,
// sessions and task ownership never collapse into one implicit
// client.

// CommandInfo is one slash command a module contributes. Name has
// no leading slash. A disabled module contributes no commands, and
// deleting the module deletes its commands with it: the TUI never
// hard-codes a module command name.
type CommandInfo struct {
	Name        string
	Description string
	// TakesArgs marks a command whose Tab completion fills
	// "/name " instead of running it at once, like the built-in
	// argument-taking commands.
	TakesArgs bool
}

// CommandDialog is the result dialog a module command can ask the
// TUI to show: text lines plus an optional copyable value (the
// Copy link pattern). Closing the dialog never implies stopping
// anything the command started; that is the module's own stop
// command or disabling the module.
type CommandDialog struct {
	Title     string
	Lines     []string
	CopyText  string
	CopyLabel string // "Copy link" when empty and CopyText is set
}

// CommandResult is what running a module command produced: a
// transcript message, a dialog, and/or the module's new server
// status for the status strip. Any field may be empty.
type CommandResult struct {
	Message string
	Dialog  *CommandDialog
	Status  *ServerStatus
}

// StartOptions are the host facts a server module starts with.
// ConfigDir is ~/.gopencode (settings and module secret files live
// there); WorkingDir is gopencode's working directory, where
// remote tasks run. AppVersion is gopencode's version string, for
// protocol handshakes that report a server version.
type StartOptions struct {
	ConfigDir  string
	WorkingDir string
	AppVersion string
}

// ServerInfo describes a started server: where it listens and the
// URLs a client connects to. TokenURL carries the static-token
// credential and is shown only in the local dialog; URL is the
// bare endpoint. PublicURL/PublicTokenURL are the tunnel's public
// endpoint when it is up ("" while the tunnel is down or off);
// the local URL stays the fallback.
type ServerInfo struct {
	Address        string
	URL            string
	TokenURL       string
	PublicURL      string
	PublicTokenURL string
}

// ServerStatus is a server module's live state for the TUI strip
// and the /modules dialog. Idle means the server is still
// listening but no task is queued or running and no authenticated
// request has arrived for IdleAfter; the strip row goes static
// then and no tick stays armed. LastActivity is the last
// authenticated request or task event.
type ServerStatus struct {
	Running        bool
	Address        string
	URL            string
	TokenURL       string
	PublicURL      string
	PublicTokenURL string
	Clients        int
	ActiveTasks    int
	QueuedTasks    int
	Idle           bool
	IdleAfter      time.Duration
	LastActivity   time.Time
	Message        string
}

// CommandModule is a module that contributes slash commands. The
// TUI dispatches a command only while the module is enabled.
type CommandModule interface {
	Module
	Commands() []CommandInfo
	RunCommand(ctx context.Context, host TaskHost, opts StartOptions, name string, args []string) (CommandResult, error)
}

// ServerModule is a module that runs a server (the MCP server
// module): it contributes its start/stop commands, starts against
// the host, stops on request, on disable and on quit, and reports
// its status. Start is idempotent while already running; Stop is
// idempotent while already stopped.
type ServerModule interface {
	CommandModule
	Start(host TaskHost, opts StartOptions) (ServerInfo, error)
	Stop(ctx context.Context) error
	Status() ServerStatus
}

// ClientInfo is one connected external client. ID is the module's
// stable identity for the connection (an MCP session id, an OAuth
// subject, ...); Name/Version are what the client reported;
// AuthMethod names how it authenticated ("token-header",
// "token-query", "oauth", ...). Kind names the client channel
// (the MCP server module reports "mcp"): the host stamps it, with
// the name snapshot, as the origin of the client's tab and
// messages, so the TUI can mark them without knowing which module
// connected the client. The host keeps one dedicated session per
// client ID.
type ClientInfo struct {
	ID         string
	Name       string
	Version    string
	AuthMethod string
	Kind       string
}

// TaskRequest is one unit of remote work: a prompt from a client.
// SessionID optionally names the client's own dedicated session to
// continue (the id an earlier task returned); empty uses the
// client's dedicated session, creating it on first use. A session
// belonging to another client or to the local user is refused.
type TaskRequest struct {
	Client    ClientInfo
	Prompt    string
	SessionID string
}

// Task states. A task is queued until the host starts its turn,
// then running, then exactly one terminal state.
const (
	TaskQueued    = "queued"
	TaskRunning   = "running"
	TaskDone      = "done"
	TaskError     = "error"
	TaskCancelled = "cancelled"
)

// TaskHandle identifies an accepted task and the session it will
// run in. ID is high-entropy: it is the client's only reference
// to the task, and ownership is checked against it on every poll
// and cancel.
type TaskHandle struct {
	ID        string
	SessionID string
	State     string
}

// TaskStatus is a snapshot of one task. Result is the turn's
// final assistant text (done only); Error explains a failed or
// interrupted turn; Activity is the latest human-readable phase
// while running ("Thinking…", a tool name, ...). QueuePosition is
// 1-based while queued, 0 otherwise.
type TaskStatus struct {
	ID            string
	ClientID      string
	SessionID     string
	State         string
	Prompt        string
	Result        string
	Error         string
	Activity      string
	QueuePosition int
	CreatedAt     time.Time
	StartedAt     time.Time
	FinishedAt    time.Time
}

// Terminal reports whether the task reached a final state.
func (s TaskStatus) Terminal() bool {
	return s.State == TaskDone || s.State == TaskError || s.State == TaskCancelled
}

// SessionInfo is one TUI session/tab as a module may report it.
type SessionInfo struct {
	ID         string
	Title      string
	Directory  string
	Model      string
	Mode       string
	Running    bool
	Active     bool
	ClientID   string // dedicated client session, "" for a local tab
	ClientName string
}

// HostStatus is the application's side of a status report: where
// tasks run, which model/provider a new dedicated session gets,
// the configured permission mode (remote tasks use exactly the
// /settings mode, like local turns), and the task queue depth.
type HostStatus struct {
	WorkingDir     string
	Model          string
	Provider       string
	PermissionMode string
	ActiveTasks    int
	QueuedTasks    int
	Sessions       []SessionInfo
}

// ConsentRequest asks the local user to approve a new external
// client (the OAuth consent panel). The host may not support it
// yet; then Consent returns an error and the module denies.
type ConsentRequest struct {
	ClientName  string
	RedirectURI string
	Scopes      []string
}

// ActivityKind values for ActivityEvent.
const (
	ActivityServerStarted = "server-started"
	ActivityServerStopped = "server-stopped"
	ActivityRequest       = "request"
	ActivityClient        = "client"
	ActivityTask          = "task"
	ActivityTunnel        = "tunnel"
)

// ActivityEvent notifies the TUI that a server module did
// something the status strip should reflect: the server started
// or stopped, an authenticated request arrived (wakes the idle
// row), a client connected, a task changed state, or the tunnel
// URL changed. Status is the module's snapshot after the event.
// Dialog, when set, replaces the module's open command dialog
// (the tunnel URL arriving after /start-mcp); it is ignored when
// no dialog of that module is open. Activity never blocks the
// caller.
type ActivityEvent struct {
	ModuleID  string
	Kind      string
	Status    ServerStatus
	ClientID  string
	TaskID    string
	SessionID string
	Message   string
	Dialog    *CommandDialog
}

// TaskHost is implemented by the TUI and handed to server
// modules. StartTask accepts work from any number of clients at
// once; execution serializes FIFO behind the host, so StartTask
// returns a queued handle instead of a busy error. Each task is a
// normal turn in the client's dedicated tab: visible live,
// persisted like any session, and governed by the same
// /settings permission mode and deny rules as a local turn.
type TaskHost interface {
	// EnsureClient creates (or reuses) the client's dedicated
	// tab without stealing focus, so a connected client is
	// visible before its first task.
	EnsureClient(ctx context.Context, client ClientInfo) (SessionInfo, error)
	// StartTask queues a prompt for the client and returns its
	// handle at once. It fails only when the task cannot ever
	// run as asked (no provider configured, unknown or foreign
	// session, empty prompt).
	StartTask(ctx context.Context, req TaskRequest) (TaskHandle, error)
	// TaskStatus snapshots one task; false when unknown.
	TaskStatus(id string) (TaskStatus, bool)
	// WaitTask long-polls one task for up to timeout, returning
	// early when it reaches a terminal state. Cancelling ctx
	// cancels the wait, never the task.
	WaitTask(ctx context.Context, id string, timeout time.Duration) (TaskStatus, bool)
	// CancelTask cancels a queued or running task. Cancelling a
	// terminal task reports its state unchanged.
	CancelTask(ctx context.Context, id string) (TaskStatus, bool, error)
	// ListSessions reports every open tab, local and dedicated.
	ListSessions() []SessionInfo
	// Status reports the host side of a status answer.
	Status() HostStatus
	// Consent asks the local user to approve a client.
	Consent(ctx context.Context, req ConsentRequest) (bool, error)
	// Activity reports server activity to the status strip.
	// It never blocks.
	Activity(ev ActivityEvent)
}
