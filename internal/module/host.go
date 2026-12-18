package module

import (
	"context"
	"encoding/json"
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
// same time, each with its own identity and dedicated sessions.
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

// DialogKeyAction is one keyboard action a module dialog can
// declare. Key is the Bubble Tea key name ("ctrl+r"); Label is
// the short footer text ("rotate token"); Action is opaque to
// the TUI and is dispatched through DialogModule. Confirm makes
// it two-step: the first press arms it and shows ConfirmLabel,
// only the second press of the same key dispatches with
// confirmed=true, and any other key (Esc included, which then
// closes as usual) disarms it.
type DialogKeyAction struct {
	Key          string
	Label        string
	Action       string
	Confirm      bool
	ConfirmLabel string
}

// CommandDialog is the result dialog a module command can ask the
// TUI to show: text lines plus an optional copyable value (the
// Copy link pattern) and optional module key actions. Closing
// the dialog never implies stopping anything the command
// started; that is the module's own stop command or disabling
// the module.
type CommandDialog struct {
	// ID names which dialog this is, for Activity refreshes:
	// an ActivityEvent.Dialog replaces the open dialog only
	// when the IDs match, so a tunnel URL arriving for the
	// server dialog never replaces a different dialog of the
	// same module (a created client's connection dialog
	// keeps its own credential). Empty matches empty.
	ID         string
	Title      string
	Lines      []string
	CopyText   string
	CopyLabel  string // "Copy link" when empty and CopyText is set
	KeyActions []DialogKeyAction
}

// ClientMigration re-keys one external client's host state
// (tabs, default tab, task/direct ownership) from an old stable
// identity to a new one, synchronously when a command/settings
// result is applied. A module whose credential rotation changes
// its clients' stable ids returns these so reconnecting clients
// keep their tabs and tasks instead of becoming strangers.
type ClientMigration struct {
	FromID string
	ToID   string
}

// CommandResult is what running a module command produced: a
// transcript message, a dialog, a list, a text prompt, and/or
// the module's new server status for the status strip. Any
// field may be empty. Dialog and List together open the
// dialog over the list: closing the dialog returns to the
// list (rebuilt through its RefreshAction when set, so state
// that changed while the dialog was open shows). Prompt opens the generic one-line text
// prompt (settings.go) over the current view — typically from
// a list row's EnterAction, prefilled with the row's current
// value; submitting it routes the text back through
// PromptModule.PromptAction, and Esc returns to the list it
// came from. Strip, when set, replaces the module's strip summary row ("" clears
// it): a one-line summary for a module with live state that is
// not a server (the tunnels module's up tunnels, host only —
// never a full URL or token). ClientMigrations re-key host
// client state before anything else in the result is applied;
// Trace leaves the same green system row an ActivityEvent trace
// does, synchronously (TraceActor.Name "user" for the local
// user), for actions dispatched on the update loop.
type CommandResult struct {
	Message          string
	Dialog           *CommandDialog
	List             *ListDialog
	Prompt           *TextPrompt
	Status           *ServerStatus
	Strip            *string
	ClientMigrations []ClientMigration
	Trace            string
	TraceActor       ClientInfo
}

// ListDialog is an interactive list a module command can ask
// the TUI to show (the /modules list-dialog pattern, owned by
// the module): one selectable row per item, Enter copies the
// row's CopyText or runs its EnterAction through ListModule
// (which may answer with a TextPrompt — CommandResult.Prompt),
// x, Del or ctrl+d runs its DeleteAction, Esc closes — or,
// when the list was opened from the module's settings screen,
// Esc returns to that screen refreshed (settings.go). The TUI knows
// nothing about what the rows mean; the actions are opaque
// strings the module interprets. EmptyLines is the empty
// state (no rows): it explains how to create the first item,
// it is not an error. Note is a one-line warning under the
// title. Closing the dialog never stops anything the module
// started. ConfirmDelete makes the delete key two-step (the
// /login pattern): the first press arms the row — it shows
// "Press ctrl+d again to confirm" in the destructive style —
// and only the second press dispatches DeleteAction; moving
// the selection or Esc disarms. Without it the delete key
// dispatches at once (/tunnels stopping a tunnel).
type ListDialog struct {
	Title         string
	Note          string
	EmptyLines    []string
	Rows          []ListRow
	ConfirmDelete bool
	// RefreshAction, when set, is dispatched through
	// ListModule (rowID "") when a dialog opened over this
	// list closes, and its result replaces the list: the
	// module rebuilds the rows from live state instead of
	// the snapshot the dialog was opened from.
	RefreshAction string
	// SelectedID, when set, selects the row with that ID
	// when the list opens (a just-created item), instead of
	// keeping the previous selection.
	SelectedID string
}

// Row tones for ListRow.Tone: the TUI maps them to its palette
// (success green, warning amber, muted grey). "" is the
// default row colouring.
const (
	RowToneSuccess = "success"
	RowToneWarning = "warning"
	RowToneMuted   = "muted"
)

// ListRow is one selectable row of a ListDialog. ID is the
// module's stable reference for the row, handed back on an
// action. Label is the row's name; Detail is the right-aligned
// summary (port, status, host); Info and Description are the
// selected row's secondary lines under the list (the settings
// description pattern). CopyText, when set, is what Enter
// copies (the OSC52/clip.exe copy); EnterAction, when set and
// CopyText is empty, is dispatched to the module instead.
// DeleteAction is dispatched on x/Del/ctrl+d. AltAction is
// dispatched on c (a secondary action, e.g. showing a created
// client's connection URL while Enter edits its name).
// EnterLabel/AltLabel/DeleteLabel name the footer keys
// ("copy", "raise", "stop"); empty means the key does
// nothing on this row. Muted renders the label grey (a
// saved-but-not-running item); Tone colours Detail.
type ListRow struct {
	ID           string
	Label        string
	Detail       string
	Info         string
	Description  string
	CopyText     string
	EnterAction  string
	EnterLabel   string
	AltAction    string
	AltLabel     string
	DeleteAction string
	DeleteLabel  string
	Muted        bool
	Tone         string
}

// StartOptions are the host facts a server module starts with.
// ConfigDir is ~/.gopencode (settings and module secret files live
// there); WorkingDir is gopencode's working directory, where
// remote tasks run. AppVersion is gopencode's version string, for
// protocol handshakes that report a server version.
// ModuleListenPorts are the loopback ports other enabled modules
// are listening on right now (a running server module's listener):
// a module that forwards a local port to the public (the tunnels
// module) must refuse these, or it would publish another module's
// endpoint outside that module's management. It is a snapshot at
// dispatch time, empty when no other module is listening.
// ModuleDisabled reports whether the module being dispatched to
// is disabled: commands and tools are never dispatched to a
// disabled module, but its settings screen stays editable
// (settings.go), so a preference edit arrives with this set and
// an action that needs the module live must refuse instead of
// starting something the user disabled.
// Sessions is a snapshot of the open tabs at dispatch time,
// filled only when the dispatch originates on the TUI update
// loop (a command, a settings screen, a list action): those
// run on the loop, so they must not call host methods that
// marshal back onto it (ListSessions, Status) — the snapshot
// is how such a dispatch reads tab state (which tabs a client
// owns, their titles). It is nil for dispatches off the loop
// (a module tool called from a server goroutine), where the
// host methods are the way to read live state.
type StartOptions struct {
	ConfigDir         string
	WorkingDir        string
	AppVersion        string
	ModuleListenPorts []int
	ModuleDisabled    bool
	Sessions          []SessionInfo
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
// authenticated request or task event. Full access is not a
// field: anyone with the URL and token has it, always — the
// strip and the status dialog declare it permanently, also
// while idle, never silently.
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

// ListModule is a command module that owns an interactive list
// dialog: ListAction runs one row action (EnterAction or
// DeleteAction, with the row's ID) and returns the result —
// usually a refreshed ListDialog, which replaces the open one
// keeping the selection. It runs on the TUI update loop, like
// RunCommand, so it must not call host methods that wait for
// the loop.
type ListModule interface {
	CommandModule
	ListAction(ctx context.Context, host TaskHost, opts StartOptions, action, rowID string) (CommandResult, error)
}

// PromptModule is a module that answers the generic text
// prompt it asked for (CommandResult.Prompt from a command or
// a list action): PromptAction receives the prompt's RowID
// (the module's opaque routing reference), the submitted text,
// and confirmed — true only when the prompt was showing its
// armed-confirmation Note (TextPrompt.Confirm) and the text is
// exactly what armed it: editing the text or Esc cancels the
// arming in the TUI, so a confirmed submit is the user's
// second Enter on the same text. The result may open the
// prompt again (the armed Note, a validation Error), return
// to the list refreshed, or show a dialog/message. It runs on
// the TUI update loop, like ListAction.
type PromptModule interface {
	CommandModule
	PromptAction(ctx context.Context, host TaskHost, opts StartOptions, promptID, value string, confirmed bool) (CommandResult, error)
}

// DialogModule is a module that answers the key actions its
// command dialog declared (CommandDialog.KeyActions):
// DialogAction receives the dialog's ID, the opaque action, and
// confirmed — true only for the second press of a Confirm key
// action (the first press arms it in the TUI and dispatches
// nothing; any other key disarms). The result is applied like a
// command's, so it can refresh the same dialog in place. It
// runs on the TUI update loop, like ListAction.
type DialogModule interface {
	CommandModule
	DialogAction(ctx context.Context, host TaskHost, opts StartOptions, dialogID, action string, confirmed bool) (CommandResult, error)
}

// ClosableModule is a module holding live resources that are
// not a server (the tunnels module's tunnel clients): Close
// releases them all. The TUI calls it when the module is
// disabled in /modules and on quit (the CloseModules path),
// the same lifecycle a server module's Stop gets. Close is
// idempotent and must not delete the module's saved config:
// re-enabling the module finds it as it was, only stopped.
type ClosableModule interface {
	Module
	Close(ctx context.Context) error
}

// ClientInfo is one connected external client. ID is the module's
// stable identity for the client across reconnects (derived from
// its reported name and credential, an OAuth subject, ... —
// never a per-connection id, or every reconnect would pile up a
// new tab); Name is the display name (what the client reported,
// or a custom name the user assigned in the module's settings —
// display only, identity and tab/task ownership never change
// with it); ReportedName is what the client reported, kept
// alongside so restored tabs rebind by either name after a
// rename ("" when it is the same as Name); Version is what the
// client reported;
// AuthMethod names how it authenticated ("token-header",
// "token-query", "oauth", ...). Kind names the client channel
// (the MCP server module reports "mcp"): the host stamps it, with
// the name snapshot, as the origin of the client's tab and
// messages, so the TUI can mark them without knowing which module
// connected the client. The host keeps dedicated sessions per
// client ID: one default tab, plus any extra tabs the client
// opens for itself. Tabs restored from disk carry the persisted
// origin but no live owner; the host rebinds them to a client
// whose name and kind match that origin (never stealing a tab a
// different live client owns), so a relaunch + reconnect reuses
// the same tabs instead of spawning new ones.
type ClientInfo struct {
	ID           string
	Name         string
	ReportedName string
	Version      string
	AuthMethod   string
	Kind         string
	// OriginID, when set, is the client's authoritative stable
	// origin key: the host stamps it on the client's tabs and
	// persists it with the session, and a restored tab carrying
	// one rebinds only to the client presenting the same
	// OriginID — never by display or reported name, so two
	// clients reporting the same name (a created MCP client
	// named Trabajo reporting ChatGPT, and ChatGPT itself on
	// the global token) can never steal each other's tabs
	// after a relaunch. It is a local registry id, not a
	// credential, and is never reported to a client. Empty
	// keeps the name-based rebind.
	OriginID string
}

// TaskRequest is one unit of remote work: a prompt from a client.
// SessionID optionally names one of the client's own sessions to
// continue (the id an earlier task or OpenSession returned, or a
// session ListSessions reports as the client's); empty uses the
// client's default session, creating it on first use and
// recreating it after it was closed. A session belonging to
// another client or to the local user is refused as unknown,
// indistinguishable from a session that does not exist.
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
	ClientID   string // owning client, "" for a local tab
	ClientName string
}

// SelectableModel is one model a client may select for its own
// sessions: the "provider/model" id a session carries, and the
// provider it belongs to. No keys, no URLs: selecting a model
// never exposes how it is reached.
type SelectableModel struct {
	ID       string
	Provider string
}

// ModelCatalog is the answer to ListModels: every model the
// client may select, plus the client's own sessions with the
// model each one currently uses.
type ModelCatalog struct {
	Models   []SelectableModel
	Sessions []SessionInfo
}

// HostStatus is the application's side of a status report: where
// tasks run, which model/provider a new client session gets,
// the configured permission mode (remote work runs with full
// access regardless of it; the mode governs local turns only),
// and the task queue depth.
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
	ActivityDirect        = "direct"
	ActivityShare         = "share"
	ActivityUpload        = "upload"
	ActivityTunnel        = "tunnel"
)

// ActivityEvent notifies the TUI that a server module did
// something the status strip should reflect: the server started
// or stopped, an authenticated request arrived (wakes the idle
// row), a client connected, a task changed state, or the tunnel
// URL changed. Status is the module's snapshot after the event.
// Dialog, when set, replaces the module's open command dialog
// (the tunnel URL arriving after /start-mcp); List likewise
// replaces the module's open list dialog (a tunnel URL arriving
// while /tunnels is open), keeping the selection. Both are
// ignored when no dialog of that module is open. Trace, when
// set, leaves a green system row naming TraceActor in the
// active tab (a tunnel started/stopped by a client or by the
// user — TraceActor.Name "user" for the local user), persisted
// with that session. Strip, when set, replaces the module's
// strip summary row ("" clears it), like CommandResult.Strip.
// Activity never blocks the caller.
type ActivityEvent struct {
	ModuleID   string
	Kind       string
	Status     ServerStatus
	ClientID   string
	TaskID     string
	SessionID  string
	Message    string
	Dialog     *CommandDialog
	List       *ListDialog
	Trace      string
	TraceActor ClientInfo
	Strip      *string
}

// DirectToolDef is one harness tool a client may call directly:
// the same name, description and input schema the agent sees
// (derived from the agent's own tool declarations, so they
// never diverge), plus an optional session_id property naming
// one of the client's own tabs. ReadOnly/Destructive/OpenWorld
// are the MCP annotation hints. Any connected client may call
// them: the token is the only gate, and remote work runs with
// full access.
type DirectToolDef struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	ReadOnly    bool
	Destructive bool
	OpenWorld   bool
}

// DirectToolRequest is one direct harness call from a client.
// SessionID optionally names one of the client's own sessions
// (empty uses its default tab, created on first use and
// recreated after it was closed); a foreign, local or unknown
// session is refused as unknown, indistinguishable from a
// session that does not exist. Args is the tool's arguments
// object, without session_id (the module strips it). The call
// runs in gopencode's working directory, through the same
// executor as a turn's tool call but with full access (no
// permission prompts), serialized FIFO with remote tasks: one
// remote action at a time.
type DirectToolRequest struct {
	Client    ClientInfo
	SessionID string
	Name      string
	Args      json.RawMessage
}

// DirectToolResult is a finished direct call: the tool's text
// (already cut to the agent tools' output limits), the unified
// diff of an edit/write/apply_patch truncated the same way
// ("" when the tool made no diff), and whether the call failed
// (a tool error, a permission denial, ...). Text carries the
// error text when IsError. A call that never ran as asked
// (unknown session, unknown tool) is an error from DirectTool
// instead, with no result and no transcript row.
type DirectToolResult struct {
	SessionID string
	Text      string
	Diff      string
	IsError   bool
}

// ModuleToolDef is one tool a module offers to connected
// external clients, through the host: the module hands the host
// its definitions and a dispatch callback (ToolProviderModule),
// and whichever module serves clients (the MCP server) asks the
// host for them — modules never import each other, and deleting
// the provider or the server leaves the other compiling and
// working. Title is the human name; ReadOnly/Destructive/
// OpenWorld/Idempotent are the MCP annotation hints.
type ModuleToolDef struct {
	Name        string
	Title       string
	Description string
	InputSchema json.RawMessage
	ReadOnly    bool
	Destructive bool
	OpenWorld   bool
	Idempotent  bool
}

// ModuleToolRequest is one module-tool call from a client: who
// is calling, the tool name, and its arguments object. Tools
// are shared/global unless the provider says otherwise in its
// descriptions: the token is the gate, and visibility (a green
// trace naming the client) is the counterweight, not ownership.
type ModuleToolRequest struct {
	Client ClientInfo
	Name   string
	Args   json.RawMessage
}

// ModuleToolResult is a finished module-tool call: the text the
// client reads (a one-line summary plus the record as JSON, for
// the tunnel tools), the same record as structured content when
// the provider has one, and whether the call failed at the tool
// level (validation, unknown id — the text is the error). A
// call that never ran as asked (no enabled module offers the
// tool) is an error from CallModuleTool instead.
type ModuleToolResult struct {
	Text       string
	Structured json.RawMessage
	IsError    bool
}

// ToolProviderModule is a module that offers tools to connected
// external clients (the tunnels module's tunnel_start/list/
// stop/status). The host collects the definitions of enabled
// providers and dispatches calls to the owner; a disabled or
// deleted module's tools vanish from the client's tools/list
// with it. CallTool runs on the serving module's goroutine (an
// HTTP handler), never on the TUI update loop, so it must not
// call host methods that wait for the loop (StartTask,
// EnsureClient, ListSessions, Status); Activity is the visible
// trace channel and never blocks. Tool-level failures come back
// as a ModuleToolResult with IsError, not as an error.
type ToolProviderModule interface {
	Module
	Tools() []ModuleToolDef
	CallTool(ctx context.Context, host TaskHost, opts StartOptions, req ModuleToolRequest) (ModuleToolResult, error)
}

// ShareFileRequest is one request from a client to share a
// file out of the working directory. SessionID optionally
// names one of the client's own sessions (empty uses its
// default tab); a foreign, local or unknown session is refused
// as unknown, indistinguishable from a session that does not
// exist. Path is resolved against gopencode's working
// directory and must stay inside it after symlinks are
// resolved. ExpiresIn and MaxUses are the lifetime the module
// will give the temporary download link it mints from the
// snapshot; the host names them in the visible trace, so the
// module resolves its defaults and bounds before calling.
type ShareFileRequest struct {
	Client    ClientInfo
	SessionID string
	Path      string
	ExpiresIn time.Duration
	MaxUses   int
}

// ShareFileResult is the snapshot the host took of the shared
// file: its base name and exact bytes at share time. The
// module serves these bytes from its temporary link, so the
// link keeps serving the snapshot even if the file changes
// afterwards. A share that never ran as asked (unknown
// session, path outside the working directory, sensitive
// file, permission denied, oversize) is an error from
// ShareFile instead, with no result.
type ShareFileResult struct {
	SessionID string
	Name      string
	Data      []byte
}

// RequestUploadRequest is one request from a client to send a
// file into the working directory: the reverse of a share.
// SessionID optionally names one of the client's own sessions
// (empty uses its default tab); a foreign, local or unknown
// session is refused as unknown, indistinguishable from a
// session that does not exist. Path is resolved against
// gopencode's working directory and must stay inside it after
// symlinks are resolved; parent directories inside the
// working directory are created when the file lands. The file
// need not exist yet — a fresh request mints a fresh token,
// and only a request made now may overwrite what is there.
// ExpiresIn is the lifetime the module will give the
// temporary upload link it mints from the reservation; the
// host names it in the visible trace, so the module resolves
// its default and bound before calling.
type RequestUploadRequest struct {
	Client    ClientInfo
	SessionID string
	Path      string
	ExpiresIn time.Duration
}

// RequestUploadResult is the reservation the host made for an
// upload: the session it rides in, the file's base name, and
// the resolved absolute destination the bytes will land at.
// The module mints the per-upload token from this and serves
// the PUT; the bytes arrive later, outside this call.
type RequestUploadResult struct {
	SessionID    string
	Name         string
	ResolvedPath string
}

// TaskHost is implemented by the TUI and handed to server
// modules. StartTask accepts work from any number of clients at
// once; execution serializes FIFO behind the host, so StartTask
// returns a queued handle instead of a busy error. Each task is a
// normal turn in one of the client's tabs: visible live,
// persisted like any session, run with full access (no
// permission prompts, whatever /settings says for local turns)
// and governed by the same deny rules as a local turn.
type TaskHost interface {
	// EnsureClient creates (or reuses) the client's default
	// tab without stealing focus: an existing default is
	// reused, restored origin-matching tabs are rebound (the
	// first in tab order becomes the default), and only then
	// is a new tab created. It is for the first action that
	// needs a tab — merely connecting, listing tools or
	// reading status must not call it, or reconnecting clients
	// pile up tabs. Closing the default tab does not end the
	// client: the next EnsureClient or task without a session
	// recreates it, even while extra tabs stay open.
	EnsureClient(ctx context.Context, client ClientInfo) (SessionInfo, error)
	// OpenSession creates one more tab bound to the client,
	// titled title (the client's name when empty), without
	// stealing focus. The new tab is origin-stamped like the
	// default one and carries a visible trace of who opened
	// it. A client may hold several tabs at once; tasks name
	// the tab they continue.
	OpenSession(ctx context.Context, client ClientInfo, title string) (SessionInfo, error)
	// CloseSession closes one of the client's own tabs: its
	// queued/running remote tasks are cancelled, the tab joins
	// the recently-closed list and its stored row persists
	// (deleting a row is the local user's alone, never a
	// client's). A session belonging to another client or to
	// the local user is refused as unknown, indistinguishable
	// from a session that does not exist. The returned info
	// describes the tab as it was when closed.
	CloseSession(ctx context.Context, client ClientInfo, sessionID string) (SessionInfo, error)
	// RenameSession renames one of the client's own tabs,
	// leaving a visible trace in it. Foreign, local and
	// unknown sessions are refused as unknown, like
	// CloseSession.
	RenameSession(ctx context.Context, client ClientInfo, sessionID, title string) (SessionInfo, error)
	// SetModel changes the model of one of the client's own
	// sessions. The model id is validated against the known
	// models; an unknown id fails with a short list of valid
	// ones. Only that session changes: the local user's model
	// preferences (selected/recent) are never touched, a turn
	// already running keeps the model it captured, and a
	// queued task picks the new model up when it starts.
	// Foreign, local and unknown sessions are refused as
	// unknown, like CloseSession.
	SetModel(ctx context.Context, client ClientInfo, sessionID, modelID string) (SessionInfo, error)
	// ListModels reports the models the client may select and
	// which model each of its own sessions currently uses.
	// Read-only; no keys or URLs.
	ListModels(ctx context.Context, client ClientInfo) (ModelCatalog, error)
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
	// DirectTools lists the harness tools a client may call
	// directly, derived from the agent's own declarations.
	// Any connected client may call them: the token is the
	// only gate, and remote work runs with full access.
	DirectTools() []DirectToolDef
	// DirectTool runs one direct harness call for the client
	// and waits for it: queued FIFO behind remote tasks and
	// other direct calls, then executed exactly like a turn's
	// tool call — visible live as a green tool row in the
	// client's tab before it runs, with full access (no
	// permission prompts, whatever /settings says for local
	// turns) and deny rules winning, in gopencode's
	// working directory. Cancelling ctx abandons a queued
	// call and interrupts a running one. The agent does not
	// see direct calls in its history (the row carries no
	// tool call id), and direct edits are not covered by
	// /rewind.
	DirectTool(ctx context.Context, req DirectToolRequest) (DirectToolResult, error)
	// ModuleTools lists the tools enabled modules offer to
	// connected clients (ToolProviderModule), in registration
	// order. A disabled module contributes none.
	ModuleTools() []ModuleToolDef
	// CallModuleTool dispatches one module-tool call to the
	// enabled module that offers it, handing it this host and
	// the current StartOptions (config dir, the ports other
	// modules listen on). No enabled module offering the name
	// is an error ("unknown tool"), indistinguishable from a
	// tool that never existed.
	CallModuleTool(ctx context.Context, req ModuleToolRequest) (ModuleToolResult, error)
	// ShareFile snapshots one file from the working directory
	// for the client and waits for it: queued FIFO behind
	// remote tasks and direct calls, then checked exactly
	// like a direct call — visible live as a green tool row
	// in the client's tab before it runs, with full access
	// (no permission prompts) and the read deny rules winning
	// for sensitive files (.env, private keys) even in full
	// access. The path must resolve inside the working
	// directory after symlinks, be a regular file, and fit
	// the host's size cap. Cancelling ctx abandons a queued
	// share and interrupts a running one. The agent does not
	// see shares in its history (the row carries no tool call
	// id).
	ShareFile(ctx context.Context, req ShareFileRequest) (ShareFileResult, error)
	// RequestUpload reserves a destination for a file the
	// client will send, and waits for the reservation: queued
	// FIFO behind remote tasks, direct calls and shares, then
	// checked exactly like a share — visible live as a green
	// tool row in the client's tab before it runs, with full
	// access (no permission prompts) and the write deny rules
	// winning, plus the sensitive-file set refused as a
	// write target (.env, private keys) even in full access.
	// The path must resolve inside the working directory
	// after symlinks; parent directories inside it are
	// created when the file lands. There is no size limit:
	// the bytes stream to disk when the client PUTs them.
	// Cancelling ctx abandons a queued request. The agent
	// does not see upload requests in its history (the row
	// carries no tool call id).
	RequestUpload(ctx context.Context, req RequestUploadRequest) (RequestUploadResult, error)
	// ListSessions reports every open tab, local and dedicated.
	// The calling client (zero ClientInfo for none) first
	// rebinds its restored origin-matching tabs, so they report
	// as its own after a relaunch; listing never creates a tab.
	ListSessions(client ClientInfo) []SessionInfo
	// Status reports the host side of a status answer.
	Status() HostStatus
	// Consent asks the local user to approve a client.
	Consent(ctx context.Context, req ConsentRequest) (bool, error)
	// Activity reports server activity to the status strip.
	// It never blocks.
	Activity(ev ActivityEvent)
}
