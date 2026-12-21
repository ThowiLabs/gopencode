package tui

import (
	"context"
	"fmt"
	"image/color"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	lipgloss1 "github.com/charmbracelet/lipgloss"

	"github.com/ThowiLabs/gopencode/internal/image"
	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/modules"
	"github.com/ThowiLabs/gopencode/internal/openai"
	"github.com/ThowiLabs/gopencode/internal/store"
	"github.com/ThowiLabs/gopencode/internal/version"
)

// Message is one entry in the transcript.
type Message struct {
	Role     string // "user", "assistant", "tool", "footer", "system"
	Title    string // tool name, for Role == "tool" ("grep", "read", "bash")
	Body     string
	Detail   string // inline result: grep "(3 matches)", shell output
	expanded bool   // tool calls: expanded block (bash) vs preview
	// Edit/write/patch tool calls (piece 6): the file path is Body,
	// the unified diff is Patch, and patch calls list Files.
	Patch string
	Files []diffFile
	// Agent loop (stage 2 step 1): a tool row's call id pairs its
	// result with the call, and an assistant message keeps the
	// calls of its turn — both are needed to rebuild the chat
	// history for the next turn (see agentHistory in agent.go).
	toolCallID string
	toolCalls  []openai.ToolCall
	// Live activity (the "Thinking…" fix): pending marks a tool
	// row the stream has named but not closed yet — it shows
	// the call as running, with the arguments it has so far,
	// and the completed toolCall event turns this same row
	// into the executing one instead of appending a second
	// row. failed marks a row whose call never completed in
	// the stream (cut stream, stall, turn cancelled): it was
	// never executed, Detail carries the reason, and its call
	// id is cleared so the next turn's history never carries
	// a tool message with no matching assistant call.
	// Live diff preview (phase 1): while an edit/write call
	// streams in, the provisional diff of the arguments arrived
	// so far — removed lines from oldString, added lines from
	// newString (or content). Display-only and transient: the
	// completed call clears it (the executing row shows no
	// preview) and the result replaces it with the real diff
	// (Patch); a cut stream discards it with the error. Never
	// persisted, never sent to the model.
	PendingDiff string
	pending     bool
	failed      bool
	// executing marks a tool row whose call closed and is now
	// running (toolCall event) until its result lands
	// (toolResult event) or the turn ends: the row shows the
	// live spinner + elapsed time, and the spinner tick
	// refreshes the viewport while it is set, so a long quiet
	// shell command visibly animates instead of freezing the
	// transcript (screenshot 382). It is display-only: a
	// completed row with an empty result is not executing, and
	// a failed row never was.
	executing bool
	// Images are the attached images of a user message (vision):
	// normalized at attach time (internal/image, opencode's
	// rules), shown in the transcript as "[Image N] name
	// (WxH, mime, size)" lines, persisted with the session, and
	// sent to the model as image_url parts by agentHistory.
	// Body keeps the "[Image N]" chip text, like opencode's
	// composer keeps the chip in the prompt text.
	Images []image.AttachedImage
	// Thinking block (ocd transcript.rs Content::Reasoning):
	// the reasoning's start/end wall times, for the
	// "Thought: <duración>" header and the grouped
	// "+ Thought · <duración>" row. Set when the stream opens
	// the thinking message and when its reasoning ends (a tool
	// call, the first text, or the turn collapsing it); never
	// persisted (the store keeps no timestamps), so a restored
	// session shows the row without a duration.
	thinkStarted time.Time
	thinkEnded   time.Time
	// Todos is a completed todowrite row's list snapshot: the
	// "# Todos" block renders from it (tooloutput.go). Set when
	// the result lands (agent.go) and rebuilt on load from the
	// call's persisted arguments (persist.go), so each call
	// keeps showing the list it wrote.
	Todos []todoItem
	// OriginClient/OriginKind mark a message that came from an
	// external client instead of the local user (module_host.go
	// stamps them when a remote task's turn starts, and on the
	// system rows its actions leave): OriginClient is the
	// client's display-name snapshot ("ChatGPT" — never its
	// ephemeral connection id), OriginKind the channel the
	// module reported ("mcp"). Empty OriginClient is the local
	// user, even inside a client's tab. Display-only: the block
	// renders with a green bar and a "ChatGPT · MCP" label, the
	// export names it, and agentHistory never sends it to the
	// model — the prompt arrives as a plain user message.
	OriginClient string
	OriginKind   string
	// directID marks a tool row a client's direct
	// call created (module_host.go): it finds the row again
	// when the call finishes, wherever the transcript moved
	// meanwhile. The row deliberately has no toolCallID, so
	// agentHistory skips it and the model never sees direct
	// calls. In memory only, never persisted.
	directID string
}

// originLabel is the transcript label of an external client's
// message ("ChatGPT · MCP"), or "" for a local message. The kind
// is data from the module, upper-cased for display; the host
// itself knows no channel names.
func (msg Message) originLabel() string {
	if msg.OriginClient == "" {
		return ""
	}
	if msg.OriginKind == "" {
		return msg.OriginClient
	}
	return msg.OriginClient + " · " + strings.ToUpper(msg.OriginKind)
}

// Model is the Bubble Tea model for the gopencode TUI.
// Stage 1 is visual only: sample messages, no LLM, no plugins,
// no background server, no child processes.
//
// Layout clones ocd/opencode (see ocd-reference.png and
// crates/oc-tui/src/app/view.rs draw_home/draw_session,
// crates/oc-tui/src/app/tabs.rs draw_strip,
// crates/oc-tui/src/ui/transcript.rs render_message/render_tool/
// render_footer, crates/oc-tui/src/app/busy.rs busy_lines):
//   - empty session: block-letter wordmark, centred composer box
//     (blue left bar, no rounded border), footer with the folder
//     and key hints, version bottom-right. No top bar, no status bar.
//   - session: tab strip ("New session" + " + "), user blocks with
//     a blue left bar on a #141414 background, plain assistant text,
//     one-line muted tool calls ("✱ Grep … (3 matches)",
//     "→ Read …"), shell calls as a block ("$ <cmd>", blank,
//     output), a "Build · <model>" footer after each assistant
//     message, one blank line before every entry, a blank status
//     strip (or "⠹ Waiting for <model>… (Ns · esc to interrupt)"
//     while running) above the composer, no placeholder in the
//     session composer.
type Model struct {
	viewport transcriptViewport
	textarea textarea.Model
	sessions []Session // chat tabs; sessions[active] is shown
	active   int
	nextID   int
	closed   []Session // recently closed tabs (tab menu)
	cwd      string
	theme    string // current theme name, default "opencode"
	settings []setting
	// advancedSettings is the gopencode-only extended screen's
	// registry (advanced.go); permMode is the agent permissions
	// mode ("ask" default, "full access" = no permission prompts).
	advancedSettings []setting
	permMode         string
	// subagentsEnabled is the settings.json "subagents" switch
	// (advanced.go, prefs.go): with it off the task tool is not
	// declared to the model and handleTask refuses direct calls.
	// Default on; New() loads it and sets the process-wide switch
	// registeredToolsForMode reads.
	subagentsEnabled bool
	dialog           Dialog
	prefs            modelPrefs       // model.json: favorites + recent models
	providers        []customProvider // providers.json: saved custom providers
	// providersErr is the first providers.json load failure
	// (a provider skipped for a bad extraBody): the TUI warns
	// at startup and notes it in /models; the provider's
	// models are not listed until the file is fixed.
	providersErr error
	// modules is the compiled-in module registry (modules.go):
	// provider modules add their in-memory provider here, and
	// disabledModules (settings.json modules.disabled) keeps
	// them out without a rebuild.
	modules         *module.Registry
	disabledModules map[string]bool
	// moduleUsage is the /modules usage dialog's state
	// (modules.go): the fetch in flight, or the body lines once
	// it lands.
	moduleUsage *moduleUsageView
	// moduleLogin is a Studio browser login in flight
	// (module_login.go): the callback server, or nil.
	moduleLogin *moduleBrowserLoginState
	// moduleHost is the shared host-bridge state for
	// non-provider modules (module_host.go): client tabs, the
	// FIFO remote-task queue and the request channels. It is a
	// pointer because Model is copied by value and module
	// goroutines hold it through the TaskHost.
	moduleHost *moduleHostState
	// moduleDialog is the open module-command dialog's state
	// (the /start-mcp URL dialog, /modules status), or nil.
	moduleDialog *moduleCommandDialogState
	// moduleList is the open module list dialog's state (the
	// /tunnels list), or nil.
	moduleList *moduleListDialogState
	// moduleSettings is the open module preferences screen's
	// state (module_settings.go: /settings -> Advanced ->
	// Modules -> <module>), or nil. It survives while a
	// sub-dialog opened from that screen (text prompt, sub-list,
	// connection dialog, usage/status) is showing, so Esc
	// returns to the screen instead of closing everything.
	moduleSettings *moduleSettingsState
	// modulePrompt is the open generic module text prompt's
	// state (module_settings.go), or nil.
	modulePrompt *modulePromptState
	// serverStatuses is each running server module's last
	// reported status, for the status strip row. A stopped
	// server has no entry. serverTickArmed/Gen keep exactly
	// one 1 s idle-countdown tick in flight. moduleStrips is
	// each non-server module's strip summary row (the tunnels
	// module's up tunnels, host only), keyed by module id;
	// no entry, no row.
	serverStatuses  map[string]module.ServerStatus
	moduleStrips    map[string]string
	serverTickArmed bool
	serverTickGen   int
	// pendingModuleCmds are commands produced on paths that
	// cannot return one (closing a client tab from the mouse,
	// disabling a server from the dialog); the next
	// command-returning path drains them.
	pendingModuleCmds []tea.Cmd
	// modelsPriority is the favorite snapshot taken when the
	// models dialog opened (ocd sorts by it; toggling a favorite
	// inside the dialog does not reorder the list).
	modelsPriority []string
	// deleteArmed is the session id armed for delete (first
	// ctrl+d in the session list); "" when none is armed.
	deleteArmed string
	// Rename prompt state (ocd's DialogPrompt).
	renameTarget         string   // session id being renamed
	renameValue          string   // prompt input text
	renameCursor         int      // cursor position in runes
	renameBackToSessions bool     // return to the session list on Esc/Enter
	tabMenu              *tabMenu // right-click tab context menu (ocd)
	slashSel             int      // selection in the "/" autocomplete popup
	slashQ               string   // last "/" query, to reset slashSel on change
	mentionSel           int      // selection in the "@" file-mention popup
	mentionQ             string   // last "@" query, to reset mentionSel on change
	// mentionDismissed is the composer text at the last Esc
	// dismissal of the "@" popup (ocd dismissed_text): the popup
	// stays closed while the text still equals it.
	mentionDismissed string
	mentionFiles     []mentionItem // working-directory listing for "@"
	// pendingImages are the images attached to the composer text
	// (vision): each was picked from the "@" popup and normalized
	// at pick time; submit() takes the ones whose "@<path>"
	// token is still in the text, rewrites the token to
	// "[Image N]" and sends them with the turn. Dropping the
	// token (or sending a slash command) drops the attachment,
	// like opencode drops a file whose mention text is gone.
	pendingImages []pendingImage
	placeholderIdx   int           // rotating home placeholder (ocd: random 0..2)
	leader           bool          // ctrl+x pressed: next key is a leader command
	leaderAt         time.Time
	// lastKeyAt is the arrival time of the previous KeyMsg, and
	// pendingEnter / pendingEnterGen / pendingEnterPrevGap are
	// the deferred-Enter state. A paste is a flood of KeyMsgs:
	// on Windows the console delivers every pasted newline as
	// its own Enter (bubbletea's coninput reader has no
	// bracketed-paste concept), so a paste of N lines would
	// otherwise submit N times. The plain composer Enter is
	// therefore deferred by pasteEnterDelay: if another key
	// arrives before the timer fires, the Enter was a pasted
	// newline and lands literally in the composer; if the
	// timer fires first, it submits — unless it arrived on the
	// heels of pasted text (a trailing newline of the paste),
	// in which case it lands literally too. A typed Enter
	// follows a pause and has no key after it, so it submits.
	lastKeyAt           time.Time
	pendingEnter        bool
	pendingEnterGen     int
	pendingEnterPrevGap time.Duration
	// burstBuf / burstGen are the key-burst coalescing state
	// (see burstWindow): runes of a rapid flood are buffered
	// here instead of reaching the textarea one by one, and
	// the flush timer inserts them in one update. frameCache
	// is the last frame View rendered, shared across the
	// Model copies Update returns (Model is passed by value):
	// while a burst is held, View returns it instead of
	// re-rendering, so a paste costs one render, not one
	// per key.
	burstBuf   string
	burstGen   int
	frameCache *frameCache
	mouseDn          *mouseDown // pending click (press seen, awaiting release)
	ready            bool
	width            int
	height           int
	// Export dialog state (piece 3, /export).
	exportOpts        exportOptions
	exportPath        string // path of the last exported file
	exportCopied      bool   // result dialog footer shows "copied ✓"
	exportDirOverride string // tests only: export directory override
	// Rewind dialog state (/rewind, rewind.go): the checkpoints
	// loaded for the open list dialog, the checkpoint awaiting
	// confirmation, its restore plan, the checkpoint whose
	// action menu is open, and when the first Esc of an Esc Esc
	// was pressed (the second within 2 s opens /rewind).
	rewindList     []rewindCheckpoint
	rewindSelected string
	rewindPlan     *rewindPlan
	rewindCkpt     *rewindCheckpoint
	rewindEscAt    time.Time
	// pendingGoal is the mission text awaiting the activation
	// dialog's approval (/goal in ask permission mode,
	// goal.go); "" when none is pending.
	pendingGoal string
	// Permission prompt state (piece 4): a pending dock panel.
	permission  *permissionRequest
	permOutcome string // last resolved choice ("once"/"always"/"reject"/"auto")
	// Agent question form state (piece 5): a pending dock panel.
	question     *questionForm
	questOutcome string // last answer, or "dismissed"
	// /btw prompt state (piece 5): a PromptDialog like rename.
	btwValue  string
	btwCursor int
	// Module-auth prompt state (/auth paste-key flow, modules.go):
	// the module id, the pasted key and the cursor. The saved key
	// is never shown: the prompt always opens empty.
	moduleAuthID     string
	moduleAuthValue  string
	moduleAuthCursor int
	// Custom-provider form state (dialogCustomProvider): the
	// form's field values/cursors/focus/error, and the fetch
	// generation (stale fetch results are dropped).
	customForm customProviderForm
	fetchGen   int
	// Background model-list refresh state (provider.go): the
	// per-provider generation that drops stale refresh results,
	// and the provider ids with a refresh in flight (no second
	// fetch while one runs).
	refreshGen map[string]int
	refreshing map[string]bool
	// Agent loop state (stage 2 step 1): one event stream per
	// session with a turn running, its cancel function, and a
	// generation that drops stale events from interrupted turns
	// (same pattern as fetchGen). agentTools is the step-2 hook:
	// the ToolExecutor the loop calls for tool calls; nil means
	// the default "no tools yet" executor (see agent.go).
	agentChans  map[string]chan agentEvent
	agentCancel map[string]context.CancelFunc
	agentGen    map[string]int
	agentTools  ToolExecutor
	// agentPermGate is the permission gate of each running turn
	// (tools.go): the loop asks through it, a tea.Cmd waits on it,
	// Update opens the panel for each ask. Closed when the turn ends.
	agentPermGate map[string]*permissionGate
	// bgJobs is the background shell jobs registry (background.go):
	// the Model owns it, turns share it through their executor,
	// so jobs outlive the turn that created them and /background
	// lists them.
	bgJobs *backgroundRegistry
	// Diff viewer state (piece 6): the full-screen /diff route.
	// nil when the viewer is closed.
	diff *diffViewer

	// Session persistence (phase 2 part 2, persist.go): the open
	// SQLite store, nil when the app runs in memory only (plain
	// New, or the store failed to open). persistWarn is the last
	// store failure, shown discreetly in the status strip; it
	// clears on the next successful save.
	sessionStore *store.Store
	persistWarn  string

	// Spinner frame index (piece 8): advanced by an 80 ms tick
	// while a session runs (ocd spinner_frame, one frame per
	// 80 ms over SPINNER_FRAMES).
	spinnerFrame int
	// transcriptLen is the number of lines currently in the
	// viewport's content (piece 10): the scroll math
	// (scrolledUp, syncFollow) reads it instead of recounting
	// the transcript, which would re-walk every message on
	// every frame.
	transcriptLen int
	// viewportSession is the session whose transcript is
	// currently in the viewport: refresh() skips SetContent
	// when nothing re-rendered (transcriptLinesChanged says
	// so), since SetContent re-splits and re-measures every
	// line — but a session switch must always reload it, even
	// when the other session's cache is fully warm.
	viewportSession string
	// Delta coalescing (phase 2 part 2 perf): streamed deltas
	// arrive in bursts, and lastDeltaRender is the last render
	// a delta triggered; deltaFlushPending marks a render
	// deferred to the end of the coalescing window, for the
	// session in deltaFlushSession (agent.go).
	lastDeltaRender   time.Time
	deltaFlushPending bool
	deltaFlushSession string
	// followBottom is ocd's scroll_from_bottom == 0 (piece 10):
	// whether the view follows the bottom when content arrives
	// or the viewport height changes. It is NOT derived from
	// YOffset, because a resize (e.g. the permission panel
	// opening and closing) clamps YOffset and would lose the
	// information: a session that was following the bottom must
	// come back to the bottom when the panel closes.
	followBottom bool

	composerTop int // row where the composer starts (set by View)
	composerRows int // visible composer input rows (cached for syncComposerHeight)
}

// sampleMarkdownAnswer is the first assistant message of the demo
// conversation: a markdown showcase (piece 9) with a heading, bold
// text, a list, inline code and a Go code block — the same text a
// live ocd session renders in /tmp/ocd-md-verytop.txt, so the two
// can be compared cell by cell.
const sampleMarkdownAnswer = "## Summary\n\nThis repo is a **pure-Go** rewrite of the opencode TUI. It has:\n\n- A Bubble Tea model with no plugins\n- Fast static builds with `go build`\n- A 1:1 copy of the ocd design\n\n```go\npackage main\n\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n```\n\nUse `gopencode` to run it."

// sampleMessages is the demo conversation, shown with /demo or after
// the first message is sent. It mirrors the real ocd session in
// /tmp/ocd-ansi-session.txt (same first user message) plus the
// tool/footer shapes from the upstream opencode screenshot and
// ocd's transcript.rs.
func sampleMessages() []Message {
	return []Message{
		{
			Role: "user",
			Body: "Explain this repo in one paragraph",
		},
		{
			// Piece 9: the first assistant message is markdown
			// (heading, bold, list, inline code, Go block) and
			// renders formatted, like ocd.
			Role: "assistant",
			Body: sampleMarkdownAnswer,
		},
		{
			Role:   "tool",
			Title:  "grep",
			Body:   `"repo"`,
			Detail: "(3 matches)",
		},
		{
			Role:  "tool",
			Title: "read",
			Body:  "README.md",
		},
		{
			// Piece 6: an edit tool call with its diff,
			// collapsed to a preview (live-diff phase 0) and
			// expanded on click, like bash/read.
			Role:  "tool",
			Title: "edit",
			Body:  "src/main.go",
			Patch: patchMainGo,
		},
		{
			// Piece 7: a short bash call. Collapsed and expanded
			// look the same (the output fits), like ocd.
			Role:   "tool",
			Title:  "bash",
			Body:   "go version",
			Detail: "go1.23.0 windows/amd64",
		},
		{
			// Piece 7: a long bash call. Collapsed it shows the
			// ocd preview ("(8 earlier lines)" + the last 7
			// lines); a click expands it to the full output.
			Role:  "tool",
			Title: "bash",
			Body:  "go test ./...",
			Detail: "ok  \tgopencode/cmd/gopencode\t0.042s\n" +
				"ok  \tgopencode/internal/tui\t0.118s\n" +
				"ok  \tgopencode/internal/tui/dialog\t0.031s\n" +
				"ok  \tgopencode/internal/tui/session\t0.022s\n" +
				"ok  \tgopencode/internal/tui/mouse\t0.015s\n" +
				"ok  \tgopencode/internal/tui/diff\t0.027s\n" +
				"ok  \tgopencode/internal/tui/tooloutput\t0.011s\n" +
				"ok  \tgopencode/internal/tui/highlight\t0.019s\n" +
				"ok  \tgopencode/internal/tui/tree\t0.008s\n" +
				"ok  \tgopencode/internal/tui/render\t0.013s\n" +
				"ok  \tgopencode/internal/tui/keys\t0.021s\n" +
				"ok  \tgopencode/internal/tui/capture\t0.017s\n" +
				"ok  \tgopencode/internal/tui/view\t0.009s\n" +
				"ok  \tgopencode/internal/tui/help\t0.012s\n" +
				"ok  \tgopencode/internal/tui/source\t0.005s",
		},
		{
			Role: "assistant",
			Body: "Sample follow-up: the project is a pure-Go terminal coding agent.",
		},
		{
			Role: "footer",
			Body: "claude-sonnet-4-5",
		},
	}
}

func New(cwd string) Model {
	ta := textarea.New()
	ta.Prompt = ""
	ta.CharLimit = 4000
	ta.SetWidth(70)
	// The textarea itself stays at the max height: bubbles
	// scrolls its viewport to follow the cursor, and changing
	// the height after it scrolled leaves a stale offset that
	// hides the first wrapped rows. The visible composer height
	// is computed from the wrapped input instead (see
	// composerInputRows), and promptRows renders only those rows.
	ta.SetHeight(composerMaxHeight)
	ta.MaxHeight = composerMaxHeight
	ta.ShowLineNumbers = false
	ta.Focus()
	// bubbles/textarea styles use lipgloss v1, not v2.
	ta.FocusedStyle.Base = lipgloss1.NewStyle().Background(lipgloss1.Color("#202020"))
	ta.FocusedStyle.Text = lipgloss1.NewStyle().Foreground(lipgloss1.Color("#FFFFFF")).Background(lipgloss1.Color("#202020"))
	ta.FocusedStyle.Placeholder = lipgloss1.NewStyle().Foreground(lipgloss1.Color("#808080")).Background(lipgloss1.Color("#202020"))
	ta.FocusedStyle.Prompt = lipgloss1.NewStyle().Foreground(lipgloss1.Color("#FFFFFF")).Background(lipgloss1.Color("#202020"))
	// The cursor line paints the whole input row, including its
	// padding: give it the raised composer background, not the
	// default black. It also carries the text colour: bubbles/
	// textarea renders the text on the cursor line with the
	// CursorLine style, so the foreground must be white here or
	// the typed text comes out in the terminal default colour.
	ta.FocusedStyle.CursorLine = lipgloss1.NewStyle().Foreground(lipgloss1.Color("#FFFFFF")).Background(lipgloss1.Color("#202020"))
	ta.Cursor.Style = lipgloss1.NewStyle().Background(lipgloss1.Color("#FFFFFF"))
	ta.BlurredStyle = ta.FocusedStyle

	// The transcript viewport is gopencode's own (viewport.go):
	// bubbles' viewport re-split the whole transcript on every
	// SetContent. The keymap point stands: keys never scroll
	// it — scroll keys are handled explicitly in Update
	// (pgup/pgdn/home/end and the ctrl+alt variants); the wheel
	// scrolls it through its mouse handling.
	vp := newTranscriptViewport(80, 20)

	// A provider whose extraBody is invalid is skipped by the
	// load (loadCustomProviders): the error is kept on the
	// model so the startup warning and the /models note can
	// name it, instead of the provider vanishing silently.
	providers, providersErr := loadCustomProviders()
	m := Model{
		viewport:     vp,
		textarea:     ta,
		composerRows: 1,
		followBottom: true,
		frameCache:   &frameCache{},
		sessions:     []Session{newSession("s1", "anthropic/claude-sonnet-4-5", "build")},
		active:       0,
		nextID:       1,
		cwd:          cwd,
		theme:        "opencode",
		settings:     defaultSettingsLoaded(),
		permMode:     loadPermissionsMode(),
		prefs:        loadModelPrefs(),
		providers:    providers,
		providersErr: providersErr,
		bgJobs:       newBackgroundRegistry(),
		moduleHost:   newModuleHostState(),
	}
	// The plugin slash commands (skill_commands.go) for this
	// working directory: commands/*.toml from the project, the
	// global config and the Claude Code plugins.
	refreshPluginCommands(cwd)
	// The advanced registry mirrors the loaded permissions mode
	// and the configured max steps and the subagents switch.
	// Module preferences are not loaded here: each module reads
	// its own settings.json key when its screen opens and when
	// it builds a transport (module_settings.go).
	m.subagentsEnabled = loadSubagentsEnabled()
	setSubagentsDisabled(!m.subagentsEnabled)
	m.advancedSettings = advancedSettingsFor(m.permMode, loadMaxSteps(), m.subagentsEnabled)
	// The compiled-in modules (modules.go): registered first,
	// so their providers are in place before the saved
	// favorites/selection are pruned and the startup model is
	// resolved. A module provider is in-memory only — it never
	// reaches providers.json.
	m.modules = module.NewRegistry()
	modules.RegisterAll(m.modules)
	for _, id := range loadDisabledModules() {
		if m.disabledModules == nil {
			m.disabledModules = map[string]bool{}
		}
		m.disabledModules[id] = true
	}
	m.ensureModuleProviders()
	// Drop saved favorites, recents and selection for providers
	// that no longer exist (the fake "Free" models used provider
	// "OpenCode") and restore the last selected model, falling
	// back to the first configured provider's first model, or
	// none when no provider is configured (clean install: no
	// model, /login first).
	if m.prefs.pruneUnknownProviders(m.providers) {
		m.prefs.save()
	}
	m.sessions[0].model = m.resolveStartupModel()
	// ocd: the home placeholder is one of three texts, picked at
	// random on startup (view.rs placeholder_text, mod.rs).
	m.rotatePlaceholder()
	m.refreshMentionFiles()
	return m
}

// resolveStartupModel is the initial session's model: the last
// selected model (model.json "selected") when it still exists,
// else the first model of the first
// configured provider (providers are sorted by name), else "" —
// no model — when no provider is configured. An unconfigured
// module catalog (CommandCode with no key) is never the silent
// default on a clean install.
func (m *Model) resolveStartupModel() string {
	if m.prefs.Selected != nil {
		if _, ok := m.lookupKnownModel(*m.prefs.Selected); ok {
			return sessionIDForKey(*m.prefs.Selected)
		}
	}
	for _, p := range m.providers {
		if providerConfigured(p) && len(p.Models) > 0 {
			return p.ID + "/" + p.Models[0]
		}
	}
	return ""
}

// printableRunes keeps only the printable runes, dropping control
// characters (including NUL). Some consoles emit those for lone
// modifier keys (see allControlRunes), and they must never reach a
// filter, a text input, or the composer.
func printableRunes(rs []rune) []rune {
	var out []rune
	for _, r := range rs {
		if unicode.IsPrint(r) {
			out = append(out, r)
		}
	}
	return out
}

// allControlRunes reports whether every rune is a control character
// (below 0x20, or DEL). Such a KeyRunes message is never typed text:
// on Windows, Bubble Tea's coninput reader (key_windows.go) maps a
// lone Ctrl keydown (VK_CONTROL, Char 0) to KeyRunes ['\x00'] because
// VK_CONTROL is not in keyType()'s cases and Char 0 matches no
// control code. The reader only skips Shift alone, not Ctrl or Alt.
func allControlRunes(rs []rune) bool {
	for _, r := range rs {
		if r >= 0x20 && r != 0x7f {
			return false
		}
	}
	return true
}

func (m Model) Init() tea.Cmd {
	// The module host watcher (module_host.go) runs for the
	// app's lifetime: server modules marshal client/task work
	// onto the update loop through it, and report activity for
	// the status strip. With no server module it simply waits.
	return tea.Batch(textarea.Blink, backgroundWatcherCmd(m.bgJobs), waitModuleHostCmd(m.moduleHost))
}

// pasteEnterDelay is how long the plain composer Enter waits
// before submitting: long enough for the next key of a paste
// burst to arrive (a render between keys is a few ms, with
// occasional spikes to ~70 ms on a loaded machine), short
// enough that the submit still feels instant. pasteBurstWindow
// is how close an Enter must follow the previous key to count
// as a trailing newline of a paste once the timer fires.
const pasteEnterDelay = 150 * time.Millisecond

const pasteBurstWindow = 25 * time.Millisecond

// burstWindow is how long a burst waits for more runes before
// flushing: long enough for the next key of a paste flood to
// arrive (a flood delivers keys back to back, well under a
// millisecond apart), short enough that an isolated keystroke
// still lands within one 60 fps frame (16.7 ms) — typing stays
// key by key, with no perceptible delay.
const burstWindow = 10 * time.Millisecond

// minTermWidth and minTermHeight are the smallest terminal size
// the TUI renders at. A PTY that reports 0x0 (CI, scripts, a pty
// without a winsize) would otherwise panic on the first render:
// promptX() goes negative and strings.Repeat takes a negative
// count. The clamp only kicks in at degenerate sizes; any real
// terminal renders exactly as before.
const minTermWidth = 20

const minTermHeight = 5

// burstFlushMsg fires when a burst's wait expires. gen must
// match burstGen: a newer rune re-arms the timer, and the old
// one is stale.
type burstFlushMsg struct{ gen int }

// frameCache is the last frame View rendered. frame is only
// ever written by View itself; held is set by the burst path
// in Update (the buffered runes change nothing on screen) and
// clears when no burst or deferred Enter is in flight (top of
// Update) or when a flush ends the burst, so View returns frame
// only while nothing visible has changed since it was rendered.
type frameCache struct {
	frame string
	held  bool
}

// isBurstRune reports whether msg is a plain printable rune key
// with no modifiers: the kind of key a paste flood is made of,
// and ordinary typing. Bracketed pastes (msg.Paste) arrive as
// one message already and are not buffered; Alt+runes are
// shortcuts; control runes never reach here (dropped earlier).
func isBurstRune(msg tea.KeyMsg) bool {
	// A space arrives as KeySpace, not KeyRunes — bubbletea's
	// key parser maps a lone ' ' to KeySpace — so it must
	// count as a burst rune too. Without this, every space in
	// a paste flushes the burst and re-renders the partial
	// text, one line at a time.
	if msg.Type != tea.KeyRunes && msg.Type != tea.KeySpace {
		return false
	}
	if msg.Paste || msg.Alt {
		return false
	}
	if len(msg.Runes) == 0 {
		return false
	}
	for _, r := range msg.Runes {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// burstFlush inserts any buffered burst runes into the composer
// in one textarea update — one insert, one height sync, one
// "/" and "@" query recompute — and clears the burst. It also
// bumps burstGen so a flush timer still in flight goes stale.
// end says the burst is over: the held frame clears with it,
// so the next render is fresh. A mid-burst flush (a pasted
// newline's Enter) passes end=false and keeps the hold: the
// paste is not done, and the frame must stay the pre-paste one.
// No-op when the buffer is empty.
func (m *Model) burstFlush(end bool) tea.Cmd {
	if end && m.frameCache != nil {
		m.frameCache.held = false
	}
	if m.burstBuf == "" {
		return nil
	}
	buf := m.burstBuf
	m.burstBuf = ""
	m.burstGen++
	var cmd tea.Cmd
	m.textarea, cmd = m.textarea.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(buf)})
	m.syncComposerHeight()
	if q := m.slashQuery(); q != m.slashQ {
		m.slashQ = q
		m.slashSel = 0
	}
	if _, q, ok := m.mentionTrigger(); ok && q != m.mentionQ {
		m.mentionQ = q
		m.mentionSel = 0
	}
	return cmd
}

// enterTimerMsg fires when a deferred composer Enter's delay
// expires. gen must match pendingEnterGen: a newer Enter
// supersedes an older one, and the old timer is stale.
type enterTimerMsg struct{ gen int }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	// A burst holds the last rendered frame: while a burst (or
	// a deferred Enter) is in flight, no message re-renders —
	// not the burst timer, a stale Enter timer, the cursor
	// blink restarting after a flush, or the background ticks —
	// so View keeps returning the pre-paste frame until the
	// flush lands the whole paste at once. The flush clears
	// the hold itself, so the next View renders the complete
	// text. Outside a burst the hold is already clear; a
	// non-rune key flushes first (see the KeyMsg case), so a
	// panel, resize or interrupt still renders promptly.
	if m.frameCache != nil && m.burstBuf == "" && !m.pendingEnter {
		m.frameCache.held = false
	}

	switch msg := msg.(type) {
	case enterTimerMsg:
		// A deferred composer Enter's delay expired. A stale
		// timer (a newer Enter superseded it, or another key
		// already resolved it as a paste newline) is dropped.
		// Otherwise the Enter submits — unless it arrived on
		// the heels of pasted text, a trailing newline of the
		// paste, in which case it lands literally instead.
		if !m.pendingEnter || msg.gen != m.pendingEnterGen {
			return m, nil
		}
		// A burst still pending here cannot happen (a rune
		// after the Enter resolves it first), but flush
		// defensively so the submit below sends the full text.
		_ = m.burstFlush(true)
		m.pendingEnter = false
		if m.pendingEnterPrevGap <= pasteBurstWindow {
			var cmd tea.Cmd
			m.textarea, cmd = m.textarea.Update(tea.KeyMsg{Type: tea.KeyEnter})
			m.syncComposerHeight()
			return m, cmd
		}
		return m.submit()
	case burstFlushMsg:
		// A burst's wait expired. A stale timer (a newer rune
		// re-armed it) is dropped. If keys are still arriving —
		// the last one landed within the window, so the flood
		// may still be in flight queued behind this timer —
		// wait for a full quiet window instead of flushing a
		// partial burst. Otherwise the buffered runes land in
		// the composer in one insert, with one render.
		if msg.gen != m.burstGen || m.burstBuf == "" {
			return m, nil
		}
		if time.Since(m.lastKeyAt) < burstWindow {
			gen := m.burstGen
			return m, tea.Tick(burstWindow, func(time.Time) tea.Msg {
				return burstFlushMsg{gen: gen}
			})
		}
		return m, m.burstFlush(true)
	case fetchModelsMsg:
		// The custom provider's /v1/models fetch finished. A
		// stale result (cancelled by Esc, or superseded by a
		// newer submit) is dropped. On success the provider is
		// saved and the models dialog opens on its section
		// (ocd opens the models dialog after connecting); on
		// failure the form shows the error, ocd-style.
		if msg.gen != m.fetchGen || !m.customForm.fetching {
			return m, nil
		}
		m.customForm.fetching = false
		if msg.err != nil {
			m.customForm.err = msg.err.Error()
			return m, nil
		}
		// The list was just fetched: stamp it fresh (so the
		// background refresh leaves it alone for the TTL) and
		// invalidate any background refresh still in flight for
		// this provider (it fetched the old URL).
		msg.provider.LastRefresh = time.Now()
		m.upsertCustomProvider(msg.provider)
		if m.refreshGen == nil {
			m.refreshGen = map[string]int{}
		}
		m.refreshGen[msg.provider.ID]++
		m.openDialog(dialogModels)
		return m, nil
	case modelsRefreshMsg:
		// A background /v1/models refresh finished. The
		// in-flight mark clears either way; a stale result
		// (superseded by a newer refresh or an edit save) is
		// dropped. On success the list is replaced, the refresh
		// time is saved, and a selected model that vanished
		// falls back to the first available model; on failure
		// the saved list stays and the models dialog shows a
		// note — the list is never wiped and nothing crashes.
		if m.refreshing != nil {
			delete(m.refreshing, msg.providerID)
		}
		if m.refreshGen == nil || msg.gen != m.refreshGen[msg.providerID] {
			return m, nil
		}
		p := m.findCustomProvider(msg.providerID)
		if p == nil {
			return m, nil
		}
		if msg.err != nil {
			p.refreshErr = msg.err.Error()
			return m, nil
		}
		m.applyRefreshedModels(p, msg.models, msg.modelCtx, msg.serverCtx, msg.llama)
		return m, nil
	case moduleCatalogRefreshMsg:
		// A background catalog refresh for a module provider
		// finished. The in-flight mark clears either way; a
		// stale result (superseded by a newer refresh) is
		// dropped. On success the provider entry is rebuilt
		// from the refreshed catalog (its Models and ModelCtx)
		// and the refresh time is stamped, so the TTL leaves
		// it alone; a selected model that vanished falls back
		// like a custom provider's. On failure the embedded
		// list stays and the models dialog shows a note.
		if m.refreshing != nil {
			delete(m.refreshing, msg.providerID)
		}
		if m.refreshGen == nil || msg.gen != m.refreshGen[msg.providerID] {
			return m, nil
		}
		p := m.findCustomProvider(msg.providerID)
		if p == nil {
			return m, nil
		}
		if msg.err != nil {
			p.refreshErr = msg.err.Error()
			return m, nil
		}
		p.LastRefresh = time.Now()
		p.refreshErr = ""
		m.ensureModuleProviders()
		if p := m.findCustomProvider(msg.providerID); p != nil {
			if m.fixSelectionAfterRefresh(p) {
				m.prefs.save()
			}
		}
		return m, nil
	case moduleUsageMsg:
		// A background usage fetch finished. A result for a
		// dialog that is gone (or for another module) is
		// dropped. Otherwise the dialog fills in: the body
		// lines, or the error when the credits read itself
		// failed.
		if m.moduleUsage == nil || msg.moduleID != m.moduleUsage.moduleID {
			return m, nil
		}
		m.moduleUsage.loading = false
		if msg.err != nil {
			m.moduleUsage.err = msg.err.Error()
			return m, nil
		}
		m.moduleUsage.err = ""
		m.moduleUsage.lines = moduleUsageLines(msg.usage)
		return m, nil
	case moduleBrowserLoginDoneMsg:
		// The browser login finished: the callback delivered a
		// key (already verified by the wait command), or the
		// attempt failed. A result for a login that is gone
		// (cancelled with Esc, or a pasted key) is dropped.
		// A failure keeps the dialog open with the error: the
		// paste fallback is still there, and the callback
		// server is done either way.
		if m.moduleLogin == nil || msg.moduleID != m.moduleLogin.moduleID {
			return m, nil
		}
		if msg.err != nil {
			m.moduleLogin.err = msg.err.Error()
			if m.moduleLogin.attempt != nil {
				_ = m.moduleLogin.attempt.Close()
			}
			return m, nil
		}
		attempt := m.moduleLogin.attempt
		name := m.moduleLogin.moduleName
		m.moduleLogin = nil
		if attempt != nil {
			_ = attempt.Close()
		}
		saveModuleKey(msg.moduleID, msg.key)
		if p := m.findCustomProvider(msg.moduleID); p != nil {
			p.APIKey = ""
		}
		m.ensureModuleProviders()
		m.moduleAuthValue = ""
		m.moduleAuthCursor = 0
		m.closeDialog()
		m.append(Message{Role: "system", Body: name + " API key saved (browser login)."})
		m.resize()
		return m, nil
	case moduleHostMsg:
		// A server module's host call (module_host.go): ensure
		// a client tab, queue/cancel a remote task, list
		// sessions, report status. Applied here, on the update
		// loop, so sessions are only ever touched by Update.
		return m, m.handleModuleHostRequest(msg.req)
	case moduleActivityMsg:
		// A server module reported activity (request, client,
		// task, start/stop): the strip row wakes or goes idle.
		return m, m.handleModuleActivity(msg.ev)
	case moduleServerTickMsg:
		// The 1 s idle-countdown tick for the server strip row;
		// it stops re-arming once the row is idle.
		return m, m.handleModuleServerTick(msg.gen)
	case moduleDirectDoneMsg:
		// A direct call finished (module_host.go):
		// complete its green tool row, persist, answer the
		// client and start the next queued remote action.
		return m, m.handleModuleDirectDone(msg)
	case agentEventMsg:
		return m.handleAgentEvents([]agentEvent{msg.ev})
	case agentEventsMsg:
		return m.handleAgentEvents(msg.evs)
	case backgroundDoneMsg:
		// A background shell command finished (background.go):
		// report it in its session's transcript — the notice
		// opencode delivers as a <background-result> — with the
		// collected output, so the user sees it even when the
		// turn that started it is long over. The model sees it
		// on the next turn, as history. The watcher re-arms for
		// the next completion.
		job := msg.job
		s := m.sessionByID(job.sessionID)
		if s == nil {
			s = m.cur()
		}
		if s != nil {
			var head string
			if _, code, err := job.result(); err != nil {
				head = fmt.Sprintf("Background shell %s failed: %s", job.id, err)
			} else {
				head = fmt.Sprintf("Background shell %s finished (exit %d): %s", job.id, code, firstLine(job.command))
			}
			m.appendToSession(s, Message{Role: "system", Body: head + "\n" + backgroundOutputText(job, 60)})
			if isDurableSessionID(s.id) {
				m.persistSession(s)
			}
			m.resize()
		}
		return m, backgroundWatcherCmd(m.bgJobs)
	case deltaFlushMsg:
		// A coalesced streamed render came due (agent.go):
		// paint the text the deferred deltas already appended.
		// A refresh in between (a tool call, a switch back to
		// this tab) already satisfied the flush: refresh()
		// clears the flag, so this is a no-op then.
		if m.deltaFlushPending {
			m.deltaFlushPending = false
			if s := m.sessionByID(m.deltaFlushSession); s != nil && m.cur() == s {
				m.lastDeltaRender = time.Now()
				m.refresh()
			}
		}
		return m, nil
	case questionAskMsg:
		// One tool call of a running turn is asking the user a
		// question (phase B): open the question dock panel for
		// it. A panel is already open (two asks racing): dismiss
		// this one so the tool does not hang, and keep the open
		// panel. The form's own keys (question.go) resolve it;
		// the answer is handed back in the KeyMsg branch above.
		if m.question != nil {
			select {
			case msg.ask.reply <- questionAnswer{dismissed: true}:
			default:
			}
			return m, nil
		}
		openToolQuestion(msg.sessionID, msg.ask)
		title := msg.ask.header
		if title == "" {
			title = "Question"
		}
		m.question = newQuestionForm(title, msg.ask.question, msg.ask.options, msg.ask.multiple)
		m.resize()
		return m, nil
	case questionGateDoneMsg:
		// A turn ended while its question wait was armed, or the
		// wait timed out: the command exits, nothing to do.
		return m, nil
	case permissionAskMsg:
		// One tool call of a running turn is waiting for the
		// user's permission (stage 2 step 2): open the
		// permission dock panel for it and keep listening for
		// the next ask. (Remote calls never ask: they run full
		// access.) A panel is already open (two local asks
		// colliding): reject this one with the honest reason so
		// the tool does not hang and the caller can retry, and
		// keep listening.
		if m.permission != nil {
			select {
			case msg.ask.reply <- "reject:another permission prompt is already open; retry the call":
			default:
			}
			return m, waitPermAskCmd(msg.gate)
		}
		m.permission = newPermissionRequest(msg.ask.action, msg.ask.resource, msg.ask)
		m.resize()
		return m, waitPermAskCmd(msg.gate)
	case permissionGateDoneMsg:
		// A turn ended while its permission wait was armed: the
		// command exits, nothing to do.
		return m, nil
	case spinnerTickMsg:
		// Piece 8: one spinner frame per 80 ms while a session
		// runs (ocd spinner_frame); the tick re-arms itself
		// while anything is running.
		m.spinnerFrame = (m.spinnerFrame + 1) % len(spinnerFrames)
		if m.anyRunning() {
			// The strip, tab and footer repaint every tick
			// because View() recomputes them — but the
			// transcript viewport is cached (refresh skips
			// SetContent unless the transcript changed), and
			// the tick never refreshed it. So while a shell
			// command ran quietly — no agent events, no
			// output until it finishes — the transcript
			// froze between events even though the spinner
			// kept turning below it (screenshot 382). Refresh
			// while a row is live, so the executing tool row
			// (spinner + elapsed, messageRenderKey busts its
			// cache entry every frame) repaints too.
			if m.liveActivityRow() {
				m.refresh()
			}
			return m, spinnerTickCmd()
		}
		return m, nil
	case secondTickMsg:
		// Piece 8: the elapsed-time counter, once a second
		// per running session (ocd's busy timer) — and for the
		// session a direct call is executing in, so its row
		// and strip elapsed agree.
		if m.anyRunning() {
			for i := range m.sessions {
				if m.sessions[i].running || m.directActiveIn(m.sessions[i].id) {
					m.sessions[i].busySecs++
				}
			}
			return m, secondTickCmd()
		}
		return m, nil
	case tea.WindowSizeMsg:
		// A zero-size terminal panics on the first render
		// (promptX() goes negative, strings.Repeat takes a
		// negative count), so clamp to the smallest
		// renderable size instead.
		m.width = maxInt(msg.Width, minTermWidth)
		m.height = maxInt(msg.Height, minTermHeight)
		m.ready = true
		m.resize()
	case tea.MouseMsg:
		return m.handleMouse(msg)
	case tea.KeyMsg:
		// Track the gap since the previous key: the deferred
		// Enter below uses it to tell a trailing newline of a
		// paste (on the heels of pasted text) from a typed
		// Enter (after a pause). If an Enter is already
		// deferred and another key arrives before its timer
		// fires, that Enter was a pasted newline: insert it
		// literally first, then handle this key normally.
		keyGap := time.Duration(0)
		if !m.lastKeyAt.IsZero() {
			keyGap = time.Since(m.lastKeyAt)
		}
		m.lastKeyAt = time.Now()
		// A key that is not a plain rune ends any burst first:
		// the buffered text lands in the composer before the
		// key is handled, so ordering is preserved (Backspace
		// deletes the last buffered char, Enter submits the
		// whole burst, a dialog key sees the full text). Enter
		// does not end the burst — it is deferred, and the next
		// rune resolves it into the buffer — so the hold stays.
		burstRune := isBurstRune(msg)
		if !burstRune {
			_ = m.burstFlush(msg.Type != tea.KeyEnter)
		}
		if m.pendingEnter {
			if burstRune {
				// A pasted newline, resolved into the burst:
				// it lands with the rest of the burst in one
				// insert instead of its own update + render.
				m.burstBuf += "\n"
				m.pendingEnter = false
			} else {
				var cmd tea.Cmd
				m.textarea, cmd = m.textarea.Update(tea.KeyMsg{Type: tea.KeyEnter})
				m.pendingEnter = false
				m.syncComposerHeight()
				_ = cmd
			}
		}
		// Drop control-only rune messages before anything sees
		// them: on Windows a lone Ctrl (or Alt) keydown arrives
		// as KeyRunes ['\x00'] (see allControlRunes), and that
		// NUL would otherwise poison the dialog filter, the
		// rename prompt, the textarea and the viewport. A real
		// Ctrl+F chord is two events there (Ctrl down, then F),
		// so this also keeps the filter clean for the chord.
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 && allControlRunes(msg.Runes) {
			return m, nil
		}
		// The permission/question dock panels (pieces 4 and 5)
		// replace the composer: while one is open the prompt is
		// inactive, so every key goes to the panel (ocd: the
		// leader, the palette and the composer keys are all gated
		// on prompt_active). ctrl+c rejects a permission and
		// dismisses a question, as in ocd — it does not quit.
		// A dialog open when the permission arrives keeps its
		// keys: the ask stays pending (the turn stays paused
		// until it is answered) but the dialog stays usable,
		// and closing it hands the keys back to the panel.
		// Without a dialog the panel still captures every key.
		if m.permission != nil && m.dialog.kind == dialogNone {
			m.handlePermissionKey(msg)
			return m, nil
		}
		if m.question != nil {
			m.handleQuestionKey(msg)
			// A tool question that just closed hands its answer
			// back to the waiting handler (tools_agent.go); the
			// wait is re-armed so a follow-up question of the
			// same tool call is picked up too. A demo question
			// has no pending ask and re-arms nothing.
			if m.question == nil && m.deliverQuestionOutcome() {
				return m, waitQuestionCmd(m.cur().id)
			}
			return m, nil
		}
		// The ctrl+x leader (ocd: "Leader timeout" 2000 ms):
		// ctrl+x n = new session, ctrl+x l = switch session,
		// ctrl+x m = switch model, ctrl+x o = open session.
		if m.leader && time.Since(m.leaderAt) > 2*time.Second {
			m.leader = false
		}
		if msg.String() == "ctrl+x" {
			m.leader = true
			m.leaderAt = time.Now()
			return m, nil
		}
		if m.leader {
			m.leader = false
			switch msg.String() {
			case "n":
				m.newSessionTab()
				return m, nil
			case "l", "o":
				m.openDialog(dialogSessions)
				return m, nil
			case "m":
				return m, m.openModelsDialog()
			case "esc":
				return m, nil
			}
			// Any other key cancels the leader and is handled
			// normally below.
		}
		switch msg.String() {
		case "ctrl+c":
			// With a permission pending behind an open dialog
			// ctrl+c still rejects it (ocd permission_key),
			// it does not quit: the gate above only diverts
			// keys to the panel when no dialog is open.
			if m.permission != nil {
				m.handlePermissionKey(msg)
				return m, nil
			}
			return m, tea.Quit
		case "ctrl+p":
			// Command palette (ocd): toggle.
			if m.dialog.kind == dialogNone {
				m.openDialog(dialogPalette)
			} else {
				m.closeDialog()
			}
			return m, nil
		}
		if m.tabMenu != nil {
			// The tab context menu consumes keys: arrows move the
			// selection, Enter runs the item, Esc closes.
			switch msg.String() {
			case "esc":
				m.tabMenu = nil
				return m, nil
			case "enter":
				if cmd := m.runTabMenuAction(); cmd != nil {
					return m, cmd
				}
				return m, nil
			case "up":
				items := m.tabMenuItems()
				if len(items) > 0 {
					if m.tabMenu.sel < 0 {
						m.tabMenu.sel = len(items) - 1
					} else {
						m.tabMenu.sel = (m.tabMenu.sel - 1 + len(items)) % len(items)
					}
				}
				return m, nil
			case "down":
				items := m.tabMenuItems()
				if len(items) > 0 {
					if m.tabMenu.sel < 0 {
						m.tabMenu.sel = 0
					} else {
						m.tabMenu.sel = (m.tabMenu.sel + 1) % len(items)
					}
				}
				return m, nil
			}
			return m, nil
		}
		if m.dialog.kind != dialogNone {
			// The diff shortcuts dialog has no selection and no
			// filter: Esc/Enter/q close it, anything else is ignored.
			if m.dialog.kind == dialogDiffHelp {
				switch msg.String() {
				case "esc", "enter", "q":
					m.closeDialog()
				}
				return m, nil
			}
			// The /btw prompt is a text input like rename: typing
			// edits the value, Enter submits, Esc cancels.
			if m.dialog.kind == dialogBtw {
				switch msg.String() {
				case "esc":
					m.closeDialog()
					return m, nil
				case "enter":
					m.btwSubmit()
					return m, nil
				}
				m.btwEdit(msg)
				return m, nil
			}
			// The module-auth prompt is a text input like rename:
			// typing edits the pasted key, Enter saves it, Esc
			// cancels. The key is masked on screen.
			if m.dialog.kind == dialogModuleAuth {
				switch msg.String() {
				case "esc":
					m.closeDialog()
					return m, nil
				case "enter":
					m.moduleAuthSubmit()
					return m, nil
				}
				m.moduleAuthEdit(msg)
				return m, nil
			}
			// The browser-login dialog is a text input like the
			// module-auth prompt, plus a callback in flight:
			// typing edits the pasted key, Enter saves it (and
			// cancels the callback), Esc cancels the login.
			// Tab moves focus to the Copy link button (Enter
			// copies the URL); typing while it is focused is
			// ignored so no keystroke lands in the paste field.
			if m.dialog.kind == dialogModuleBrowserLogin {
				switch msg.String() {
				case "esc":
					m.cancelModuleBrowserLogin()
					return m, nil
				case "tab", "shift+tab":
					if m.moduleLogin != nil {
						m.moduleLogin.copyFocus = !m.moduleLogin.copyFocus
					}
					return m, nil
				case "enter":
					if m.moduleLogin != nil && m.moduleLogin.copyFocus {
						m.moduleBrowserLoginCopyLink()
						return m, nil
					}
					m.moduleBrowserLoginSubmit()
					return m, nil
				}
				if m.moduleLogin != nil && m.moduleLogin.copyFocus {
					return m, nil
				}
				m.moduleAuthEdit(msg)
				return m, nil
			}
			// The module-command dialog (module_host.go): Tab
			// moves between Copy link and Close, Enter activates
			// the focused button, Esc closes only the dialog —
			// a server the command started keeps running.
			if m.dialog.kind == dialogModuleCommand {
				return m, m.handleModuleCommandDialogKey(msg)
			}
			// The module list dialog (module_host.go): arrows
			// move, Enter copies/raises, x stops, Esc closes
			// only the dialog. No typing filter — x is an
			// action, not a search.
			if m.dialog.kind == dialogModuleList {
				return m, m.handleModuleListDialogKey(msg)
			}
			// The generic module text prompt
			// (module_settings.go): typing edits, Enter
			// submits to the module, Esc returns to the
			// screen or list it came from.
			if m.dialog.kind == dialogModulePrompt {
				return m, m.handleModulePromptKey(msg)
			}
			// The export options dialog: arrows move the focus,
			// ←/→/space toggle the focused option, c copies the
			// export, Enter saves it to a file, Esc closes.
			// (No typing filter: ocd's Select has render_filter
			// false here.)
			if m.dialog.kind == dialogExport {
				switch msg.String() {
				case "esc":
					m.closeDialog()
					return m, nil
				case "enter":
					m.exportSaveToFile()
					return m, nil
				case "up":
					n := len(m.dialogRows())
					if n > 0 {
						m.dialog.sel = (m.dialog.sel - 1 + n) % n
					}
					return m, nil
				case "down":
					n := len(m.dialogRows())
					if n > 0 {
						m.dialog.sel = (m.dialog.sel + 1) % n
					}
					return m, nil
				case "left", "right", " ":
					m.exportToggle(m.dialog.sel)
					return m, nil
				case "c":
					m.exportCopyOptions()
					return m, nil
				}
				return m, nil
			}
			// The export result dialog: c copies the path (the
			// footer becomes "copied ✓"), Esc/Enter close.
			if m.dialog.kind == dialogExportResult {
				switch msg.String() {
				case "c":
					m.exportCopyPath()
					return m, nil
				case "esc", "enter":
					m.closeDialog()
					return m, nil
				}
				return m, nil
			}
			// The rewind confirmation dialog (rewind.go): Enter
			// rewinds (restores the files, truncates the
			// transcript), Esc cancels. Any other key is
			// ignored — the rows are not selectable.
			if m.dialog.kind == dialogRewindConfirm {
				switch msg.String() {
				case "esc":
					m.closeDialog()
					return m, nil
				case "enter":
					m.confirmRewind()
					return m, nil
				}
				return m, nil
			}
			// The /goal activation dialog (goal.go): Enter
			// starts the approved mission, Esc cancels it.
			if m.dialog.kind == dialogGoalConfirm {
				switch msg.String() {
				case "esc":
					m.pendingGoal = ""
					m.closeDialog()
					return m, nil
				case "enter":
					return m, m.confirmGoal()
				}
				return m, nil
			}
			// The rename prompt is a text input, not a list:
			// typing edits the value, Enter submits, Esc cancels.
			if m.dialog.kind == dialogRename {
				switch msg.String() {
				case "esc":
					m.closeRenameDialog()
					return m, nil
				case "enter":
					m.renameSubmit()
					return m, nil
				}
				m.renameEdit(msg)
				return m, nil
			}
			// The custom-provider form: arrows/Tab move between
			// the fields, typing edits the focused one, Enter
			// moves to the next field and submits on the last
			// one (fetching the model list), Esc cancels (and
			// drops a fetch in flight). While fetching, only
			// Esc works.
			if m.dialog.kind == dialogCustomProvider {
				switch msg.String() {
				case "esc":
					m.fetchGen++
					m.customForm.fetching = false
					m.closeDialog()
					return m, nil
				}
				if m.customForm.fetching {
					return m, nil
				}
				switch msg.String() {
				case "up", "shift+tab":
					m.customForm.focus = (m.customForm.focus - 1 + customFormFields) % customFormFields
					return m, nil
				case "down", "tab":
					m.customForm.focus = (m.customForm.focus + 1) % customFormFields
					return m, nil
				case "enter":
					if m.customForm.focus < customFormFields-1 {
						m.customForm.focus++
						return m, nil
					}
					if cmd := m.customFormSubmit(); cmd != nil {
						return m, cmd
					}
					return m, nil
				}
				m.customFormEdit(msg)
				return m, nil
			}
			// The open dialog consumes keys: arrows move the
			// selection (wrapping, like ocd), typing filters the
			// list, Enter activates, Esc closes. The footer
			// shortcuts work too (ocd keymap defs): ctrl+f
			// favorites a model, ctrl+a opens the provider
			// list, ctrl+d arms a session delete (or a
			// provider delete in /login), ctrl+r renames a
			// session. On a module preferences screen, any
			// key but Enter disarms an armed Confirm action
			// row (Esc then chains back as usual).
			if m.dialog.kind == dialogModuleSettings && msg.String() != "enter" && m.moduleSettings != nil {
				m.moduleSettings.armedSettingID = ""
			}
			switch msg.String() {
			case "esc":
				// Esc chains back through settings: a module
				// preferences screen to Advanced, Advanced to
				// the base /settings dialog it came from
				// (selection kept at each step,
				// module_settings.go); a usage view opened
				// from a module screen back to that screen;
				// the rewind action menu back to the
				// checkpoint list; anywhere else Esc closes
				// the dialog.
				if m.dialog.kind == dialogModuleSettings {
					m.escFromModuleSettings()
					return m, nil
				}
				if m.dialog.kind == dialogModuleUsage && m.moduleSettings != nil && m.moduleSettings.subReturn {
					m.backToModuleSettings()
					return m, nil
				}
				if m.dialog.kind == dialogAdvancedSettings {
					m.syncSettingsPermissionsRow()
					// Back to the base with the selection on
					// the row that opened Advanced and a
					// fresh filter, so typing filters from
					// scratch instead of appending to the
					// filter that found the row.
					m.dialog = Dialog{kind: dialogSettings}
					for i, row := range m.dialogRows() {
						if row.label == "Advanced settings" {
							m.dialog.sel = i
							break
						}
					}
					return m, nil
				}
				if m.dialog.kind == dialogRewindActions {
					m.openRewindDialog()
					return m, nil
				}
				m.closeDialog()
				return m, nil
			case "enter":
				if m.dialog.kind == dialogHelp {
					m.closeDialog()
					return m, nil
				}
				if m.dialog.kind == dialogModuleUsage && m.moduleSettings != nil && m.moduleSettings.subReturn {
					m.backToModuleSettings()
					return m, nil
				}
				if cmd := m.runDialogAction(); cmd != nil {
					return m, cmd
				}
				return m, nil
			case "up":
				n := len(m.dialogRows())
				if n > 0 {
					m.dialog.sel = (m.dialog.sel - 1 + n) % n
				}
				return m, nil
			case "down":
				n := len(m.dialogRows())
				if n > 0 {
					m.dialog.sel = (m.dialog.sel + 1) % n
				}
				return m, nil
			case "backspace":
				if len(m.dialog.filter) > 0 {
					m.dialog.filter = m.dialog.filter[:len(m.dialog.filter)-1]
					m.dialog.sel = 0
				}
				return m, nil
			case "ctrl+f":
				if m.dialog.kind == dialogModels {
					m.toggleModelFavorite()
				}
				return m, nil
			case "ctrl+t":
				// The /modules list (modules.go) and the
				// Advanced Modules section: toggle the
				// selected module, provider or server. The
				// dialog stays open so the state flip is
				// visible; disabling a server stops it.
				if m.modules != nil {
					id := ""
					if m.dialog.kind == dialogModules {
						id = m.selectedModuleID()
					} else if m.dialog.kind == dialogAdvancedSettings {
						id = m.selectedAdvancedModuleID()
					}
					if id != "" {
						if _, ok := m.modules.Module(id); ok {
							m.setModuleDisabled(id, !m.isModuleDisabled(id))
							return m, m.takePendingModuleCmd()
						}
					}
				}
				return m, nil
			case "ctrl+a":
				switch m.dialog.kind {
				case dialogModels:
					// ocd's model.dialog.provider: open the
					// provider list (the "Connect an
					// integration" dialog).
					m.openDialog(dialogAuth)
				}
				return m, nil
			case "ctrl+d":
				if m.dialog.kind == dialogSessions {
					m.sessionDeleteKey()
				}
				if m.dialog.kind == dialogAuth {
					m.providerDeleteKey()
				}
				// Deleting a client tab cancels its remote
				// tasks; the next task's start command rides
				// back here.
				return m, m.takePendingModuleCmd()
			case "ctrl+r":
				if m.dialog.kind == dialogSessions {
					m.openRenameDialog()
				}
				return m, nil
			}
			// Typing filters the list: only printable runes
			// count. Control runes (NUL from a lone Ctrl key
			// on Windows, etc.) never enter the filter, or no
			// row would match and the list would go blank.
			// The diff source select has no filter (ocd's
			// Select with skip_filter).
			if m.dialog.kind != dialogDiffSource {
				if printable := printableRunes(msg.Runes); len(printable) > 0 {
					m.dialog.filter += string(printable)
					m.dialog.sel = 0
					return m, nil
				}
			}
			return m, nil
		}
		if m.diff != nil {
			// The diff viewer is open: every key goes to it
			// (ocd: the viewer has focus; the composer is inert).
			m.diffHandleKey(msg)
			return m, nil
		}
		if m.slashActive() {
			// The "/" autocomplete popup is showing: arrows move
			// the selection (wrapping), Tab completes like ocd
			// (a no-arg command runs at once, a command with
			// args fills "/name " and closes the popup), Esc
			// dismisses the popup, Enter runs the highlighted
			// command.
			switch msg.String() {
			case "up":
				cmds := m.slashFiltered(m.slashQuery())
				if len(cmds) > 0 {
					m.slashSel = (m.slashSel - 1 + len(cmds)) % len(cmds)
				}
				return m, nil
			case "down":
				cmds := m.slashFiltered(m.slashQuery())
				if len(cmds) > 0 {
					m.slashSel = (m.slashSel + 1) % len(cmds)
				}
				return m, nil
			case "tab":
				if cmds := m.slashFiltered(m.slashQuery()); m.slashSel < len(cmds) {
					name := cmds[m.slashSel].name
					if m.slashTakesArgs(name) {
						// The space ends the "/" popup
						// (slashActive needs no space yet),
						// so the user types the arguments.
						m.textarea.SetValue("/" + name + " ")
						m.textarea.CursorEnd()
						m.syncComposerHeight()
						return m, nil
					}
					m.textarea.SetValue("/" + name)
					return m.submit()
				}
				return m, nil
			case "esc":
				m.textarea.Reset()
				m.syncComposerHeight()
				m.slashSel = 0
				return m, nil
			case "enter":
				return m.submit()
			}
		}
		if m.mentionActive() {
			// The "@" file-mention popup is showing: arrows move
			// the selection (wrapping), Tab completes the item
			// (into a directory it descends and keeps the popup
			// open, like ocd), Esc dismisses the popup for the
			// current text, Enter inserts "@<path>".
			switch msg.String() {
			case "up":
				items := m.mentionItems()
				if len(items) > 0 {
					m.mentionSel = (m.mentionSel - 1 + len(items)) % len(items)
				}
				return m, nil
			case "down":
				items := m.mentionItems()
				if len(items) > 0 {
					m.mentionSel = (m.mentionSel + 1) % len(items)
				}
				return m, nil
			case "tab":
				items := m.mentionItems()
				if len(items) > 0 && m.mentionSel < len(items) {
					// Tab on a directory descends (popup stays
					// open); on a file it inserts like Enter.
					m.mentionInsert(items[m.mentionSel], !items[m.mentionSel].dir)
				}
				return m, nil
			case "esc":
				// Dismiss for this text only (ocd
				// dismissed_text); typing more reopens it.
				m.mentionDismissed = m.textarea.Value()
				m.mentionSel = 0
				return m, nil
			case "enter":
				items := m.mentionItems()
				if len(items) > 0 && m.mentionSel < len(items) {
					m.mentionInsert(items[m.mentionSel], true)
				} else {
					// No match: Enter only closes the popup
					// (ocd autocomplete_select with no item).
					m.mentionDismissed = m.textarea.Value()
					m.mentionSel = 0
				}
				return m, nil
			}
		}
		// Ctrl+O expands/collapses the last expandable tool row
		// of the visible session (live-diff phase 2, pi's
		// app.tools.expand): the most recent edit/write/patch/
		// read/bash with content. Dialogs, the diff viewer and
		// the permission/question panels consume keys before
		// this, so Ctrl+O only runs with a bare transcript —
		// and a "/" or "@" popup open means the key stays
		// with the composer instead.
		if msg.String() == "ctrl+o" && !m.slashActive() && !m.mentionActive() {
			m.toggleLastExpandableToolRow()
			return m, nil
		}
		// A bracketed paste arrives as one KeyMsg carrying the
		// whole text (bubbletea sets Paste on the key). Insert
		// it literally into the composer — newlines included —
		// and never submit from it. The textarea inserts
		// multi-line runes as one value, and the "[...]" string
		// form keeps the paste from matching any shortcut in
		// the switch below.
		if msg.Paste {
			var cmd tea.Cmd
			m.textarea, cmd = m.textarea.Update(msg)
			m.syncComposerHeight()
			return m, cmd
		}
		switch msg.String() {
		case "esc":
			// Piece 8: while a turn runs, esc arms the interrupt
			// ("esc again to interrupt"); a second esc stops
			// the turn (ocd session.interrupt, two presses).
			// The permission/question panels consume keys before
			// this, so esc there never interrupts.
			if m.cur().running {
				if m.cur().interruptArmed {
					m.cur().running = false
					m.cur().interruptArmed = false
					// Cancelling the turn discards its inbox
					// queue with it (inbox.go): the queued
					// steers never run.
					m.discardInbox(m.cur())
					// Stop the agent loop too (stage 2 step 1):
					// its request aborts and it reports back
					// "cancelled", which the event handler
					// applies quietly.
					m.cancelAgent(m.cur().id)
					// Esc pauses an active mission (goal.go)
					// instead of deleting it: the cancelled
					// event is dropped as stale, so the pause
					// and the rounds already spent land here.
					if m.cur().goal.active() {
						m.cur().goal.RoundsUsed += m.cur().goalLiveRounds
						m.pauseGoalOnInterrupt(m.cur(), "interrupted with Esc")
						m.persistSession(m.cur())
					}
					// A remote task running in this tab ends
					// cancelled here: cancelAgent bumped the
					// generation, so its cancelled event is
					// dropped as stale (module_host.go). The
					// next queued remote task may start.
					cmd := m.finishModuleTaskCancelled(m.cur().id)
					m.resize()
					return m, cmd
				} else {
					m.cur().interruptArmed = true
				}
			} else if strings.TrimSpace(m.textarea.Value()) == "" {
				// Esc Esc with an empty input opens /rewind
				// (rewind.go, like Claude Code): the first
				// press arms it — the footer says "esc again
				// to rewind" — and the second within 2 s opens
				// the checkpoint list. With text in the input
				// esc does nothing, as before. Dialogs, popups
				// and the diff viewer consume esc before this,
				// so they never open the list by accident.
				if m.rewindEscArmed() {
					m.rewindEscAt = time.Time{}
					m.openRewindDialog()
				} else {
					m.rewindEscAt = time.Now()
				}
			}
			return m, nil
		case "pgup", "pgdown", "home", "end":
			// Piece 10: scroll keys (ocd session.page.up/down
			// move half the transcript height, session.first/
			// last jump to the top/bottom). Bubbletea calls
			// KeyPgDown "pgdown", not "pgdn". They only apply
			// in a session; on home they do nothing.
			if len(m.cur().messages) > 0 {
				m.scrollKey(msg.String())
			}
			return m, nil
		case "alt+ctrl+u", "alt+ctrl+d", "alt+ctrl+y", "alt+ctrl+e":
			// Piece 10: ocd session.half.page.up/down (a quarter
			// of the height) and session.line.up/down (one line).
			// Bubbletea spells the chord "alt+ctrl+…" (ocd's
			// config writes "ctrl+alt+…").
			if len(m.cur().messages) > 0 {
				m.scrollKey(msg.String())
			}
			return m, nil
		case "right":
			// Accept the ghost-text suggestion (ocd has no ghost
			// text and no key for it; Right is free at the end of
			// the input and is the standard inline-accept key).
			// Tab accepts it too (see the "tab" case below).
			if g := m.ghostSuggestion(); g != "" {
				m.textarea.SetValue(m.textarea.Value() + g)
				m.textarea.CursorEnd()
				m.syncComposerHeight()
				return m, nil
			}
			// No ghost: fall through so the textarea moves the
			// cursor right as usual.
		case "tab":
			// ocd: plain Tab with no popup open only completes
			// a suggestion. With a ghost-text suggestion
			// showing, Tab accepts it (the standard
			// inline-accept key, like Right); with no
			// suggestion it does nothing. It is swallowed
			// here so it never reaches the textarea as a
			// literal tab character.
			if g := m.ghostSuggestion(); g != "" {
				m.textarea.SetValue(m.textarea.Value() + g)
				m.textarea.CursorEnd()
				m.syncComposerHeight()
			}
			return m, nil
		case "shift+tab":
			// Only Shift+Tab cycles the agent between build
			// and plan (ocd keymap: the agent cycle is
			// shift+tab only).
			if m.cur().mode == "build" {
				m.cur().mode = "plan"
			} else {
				m.cur().mode = "build"
			}
			return m, nil
		case "enter":
			// A "/" command always runs at once: it is
			// single-line by nature, so a fast-typed command
			// must not turn into a newline. (A multi-line
			// paste starting with "/" is the exception: its
			// first newline submits the first line. Bracketed
			// pastes never reach here — the Paste branch above
			// takes them.) Any other Enter is deferred by
			// pasteEnterDelay: on Windows the console delivers
			// every pasted newline as its own Enter
			// (bubbletea's coninput reader has no
			// bracketed-paste concept), so a paste of N lines
			// would otherwise submit N times. If another key
			// arrives before the timer fires, the Enter was a
			// pasted newline and lands literally (handled at
			// the top of the KeyMsg case); if the timer fires
			// first, it submits — unless it arrived on the
			// heels of pasted text, a trailing newline of the
			// paste (handled in the enterTimerMsg case). A
			// typed Enter follows a pause and has no key after
			// it, so it submits after the short delay.
			text := strings.TrimSpace(m.textarea.Value())
			if strings.HasPrefix(text, "/") {
				return m.submit()
			}
			m.pendingEnter = true
			m.pendingEnterGen++
			m.pendingEnterPrevGap = keyGap
			gen := m.pendingEnterGen
			// The Enter is deferred, so nothing visible changed
			// (a burst flush above already landed the text):
			// hold the last frame so a pasted newline does not
			// show its line before the rest of the paste lands.
			if m.frameCache != nil {
				m.frameCache.held = true
			}
			return m, tea.Tick(pasteEnterDelay, func(time.Time) tea.Msg {
				return enterTimerMsg{gen: gen}
			})
		}
		// A plain rune in the bare composer joins the burst
		// buffer instead of reaching the textarea at once: a
		// paste flood lands in one insert, with one render,
		// instead of one key + one render at a time. The
		// flush timer fires burstWindow after the last rune;
		// an isolated keystroke flushes alone, so typing
		// still lands key by key.
		if isBurstRune(msg) {
			m.burstBuf += string(msg.Runes)
			m.burstGen++
			gen := m.burstGen
			if m.frameCache != nil {
				m.frameCache.held = true
			}
			return m, tea.Tick(burstWindow, func(time.Time) tea.Msg {
				return burstFlushMsg{gen: gen}
			})
		}
	}

	var cmd tea.Cmd
	m.textarea, cmd = m.textarea.Update(msg)
	m.syncComposerHeight()
	cmds = append(cmds, cmd)
	m.viewport, cmd = m.viewport.Update(msg)
	cmds = append(cmds, cmd)
	// The "/" query changed: reset the popup selection.
	if q := m.slashQuery(); q != m.slashQ {
		m.slashQ = q
		m.slashSel = 0
	}
	// The "@" query changed: reset the popup selection.
	if _, q, ok := m.mentionTrigger(); ok && q != m.mentionQ {
		m.mentionQ = q
		m.mentionSel = 0
	}
	return m, tea.Batch(cmds...)
}

// expandableToolRow reports whether a tool message has a block
// worth expanding: a finished (not pending, not failed)
// bash/shell/read/edit/write/patch row with content behind its
// collapsed preview. A pending row is never expandable (its
// preview is provisional), a failed row has no block, and a row
// with no diff or output toggles nothing visible.
func expandableToolRow(msg Message) bool {
	if msg.Role != "tool" || msg.pending || msg.failed {
		return false
	}
	switch msg.Title {
	case "bash", "shell":
		return strings.TrimSpace(msg.Detail) != ""
	case "read":
		return msg.Detail != "" && !isReadDirListing(msg.Detail)
	case "edit", "write":
		return msg.Patch != ""
	case "patch":
		for _, f := range msg.Files {
			if strings.Contains(f.patch, "@@") {
				return true
			}
		}
		return false
	}
	return false
}

// toggleLastExpandableToolRow flips expanded on the most recent
// expandable tool row of the visible session (live-diff phase 2):
// the last edit/write/patch/read/bash with content. With no
// expandable row nothing happens; the viewport refreshes so the
// block appears or collapses at once.
func (m *Model) toggleLastExpandableToolRow() {
	s := m.cur()
	if s == nil {
		return
	}
	for i := len(s.messages) - 1; i >= 0; i-- {
		if expandableToolRow(s.messages[i]) {
			s.messages[i].expanded = !s.messages[i].expanded
			m.refresh()
			return
		}
	}
}

// slashActive reports whether the "/" autocomplete popup should be
// shown: the input starts with "/" and has no space yet (ocd shows
// the popup while completing the command name).
func (m Model) slashActive() bool {
	v := m.textarea.Value()
	if !strings.HasPrefix(v, "/") {
		return false
	}
	return !strings.Contains(v, " ")
}

// slashQuery is the text after "/" used to filter the popup.
func (m Model) slashQuery() string {
	v := m.textarea.Value()
	if !strings.HasPrefix(v, "/") {
		return ""
	}
	q := strings.TrimPrefix(v, "/")
	if i := strings.Index(q, " "); i >= 0 {
		q = q[:i]
	}
	return q
}

// modelName is the display name of the current model: the model id
// for a custom provider's model (fetched /v1/models lists carry ids
// only), else the part after the "/" in the id, else "" when no
// model is selected.
func (m Model) modelName() string {
	return m.modelNameFor(m.cur())
}

// modelProvider is the provider of the current model: the custom
// provider's display name for its models, else the part before the
// "/" in the id, else "" when no model is selected.
func (m Model) modelProvider() string {
	if k, ok := m.lookupKnownModel(m.currentModelKey()); ok {
		return k.providerName
	}
	if i := strings.Index(m.cur().model, "/"); i >= 0 {
		return m.cur().model[:i]
	}
	return ""
}

// promptWidth is the composer width: min(screen-4, 75) on the home
// screen (ocd draw_home), full inner width in a session
// (ocd draw_session, padx 2).
func (m Model) promptWidth() int {
	if len(m.cur().messages) == 0 {
		w := m.width - 4
		if w > 75 {
			w = 75
		}
		if w < 10 {
			w = 10
		}
		return w
	}
	w := m.width - 4
	if w < 10 {
		w = 10
	}
	return w
}

func (m Model) promptX() int {
	if len(m.cur().messages) == 0 {
		// Yoga rounds the centred offset half up (ocd draw_home).
		return (m.width - m.promptWidth() + 1) / 2
	}
	return 2
}

// dockHeight is the height of the composer dock: 6 rows normally,
// the permission panel (9 rows, 10 with "Always allow" selected) or
// the question panel (11 rows) while one is open.
func (m Model) dockHeight() int {
	if m.permission != nil {
		return len(m.permissionRows(m.width - 4))
	}
	if m.question != nil {
		return len(m.questionRows(m.width - 4))
	}
	return m.composerHeight()
}

// dockRows is the dock at the bottom of the session view: the
// composer (promptRows) normally, the permission/question panel
// while one is open. Panel rows are inner-wide and wrapped with the
// session's 2-cell left inset, like the composer.
func (m Model) dockRows() []string {
	inner := m.width - 4
	if inner < 10 {
		inner = 10
	}
	if m.permission != nil || m.question != nil {
		var rows []string
		if m.permission != nil {
			rows = m.permissionRows(inner)
		} else {
			rows = m.questionRows(inner)
		}
		px := maxInt(0, m.promptX())
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = strings.Repeat(" ", px) + r + strings.Repeat(" ", maxInt(0, m.width-px-inner))
		}
		return out
	}
	return m.promptRows(inner, false)
}

// scrollKey handles ocd's transcript scroll keys (piece 10):
// pgup/pgdn move half the viewport height (ocd session.page.up/
// down: h/2), home/end jump to the top/bottom (session.first/
// last), alt+ctrl+u/d a quarter page (session.half.page.up/down:
// h/4, ocd's ctrl+alt+u/d) and alt+ctrl+y/e one line
// (session.line.up/down, ocd's ctrl+alt+y/e). The viewport
// clamps at both edges, like ocd's scroll().
func (m *Model) scrollKey(key string) {
	h := m.viewport.Height
	switch key {
	case "pgup":
		m.viewport.HalfPageUp()
	case "pgdown":
		m.viewport.HalfPageDown()
	case "home":
		m.viewport.GotoTop()
	case "end":
		m.viewport.GotoBottom()
	case "alt+ctrl+u":
		m.viewport.ScrollUp(maxInt(1, h/4))
	case "alt+ctrl+d":
		m.viewport.ScrollDown(maxInt(1, h/4))
	case "alt+ctrl+y":
		m.viewport.ScrollUp(1)
	case "alt+ctrl+e":
		m.viewport.ScrollDown(1)
	}
	// Piece 10: a scroll move that lands exactly at the bottom
	// resumes following it (ocd: scroll_from_bottom back to 0).
	m.syncFollow()
}

func (m *Model) resize() {
	if !m.ready {
		return
	}
	m.textarea.SetWidth(m.promptWidth() - 5)
	m.syncComposerHeight()
	if len(m.cur().messages) == 0 {
		m.viewport.Width = m.width
		m.viewport.Height = 1
	} else {
		m.viewport.Width = m.width - 4
		// Tab strip (1) + status strip (1 idle, 3 running) +
		// composer dock (6, or the permission/question panel
		// height) + bottom blank row (1).
		m.viewport.Height = m.height - 1 - len(m.statusStrip()) - m.dockHeight() - 1
		if m.viewport.Height < 1 {
			m.viewport.Height = 1
		}
	}
	m.refresh()
}

func (m *Model) refresh() {
	if len(m.cur().messages) == 0 {
		m.viewport.setLines(nil)
		m.transcriptLen = 0
		m.viewportSession = ""
		return
	}
	// A refresh renders whatever a pending coalesced delta
	// render would have rendered, so the pending flush is
	// satisfied (agent.go).
	if m.deltaFlushPending && m.cur().id == m.deltaFlushSession {
		m.deltaFlushPending = false
	}
	// Piece 10: new content only follows the bottom when the
	// view was already following it (ocd keeps
	// scroll_from_bottom: the window stays on the same lines
	// while content grows below it). submit() sets followBottom
	// first, so a sent message still lands at the bottom.
	lines, _, changed := m.transcriptLinesChanged()
	// Incremental refresh (phase 2 part 2 perf): the transcript
	// above is rebuilt from the per-message cache, and the
	// viewport only gets new content when it actually changed
	// — SetContent re-splits and re-measures every line, so a
	// no-op refresh (a resize with the same transcript, a
	// refresh landing between deltas) skips it entirely. A
	// session switch always reloads: the other session's
	// cache may be fully warm yet the viewport still holds
	// this session's lines.
	if changed || m.viewportSession != m.cur().id {
		m.viewport.setLines(lines)
		m.viewportSession = m.cur().id
	}
	m.transcriptLen = len(lines)
	if m.followBottom {
		m.viewport.GotoBottom()
	}
}

// syncFollow recomputes followBottom from the current viewport
// position after a scroll move (wheel, scroll keys, session
// switch): following the bottom exactly when YOffset is at the
// maximum offset.
func (m *Model) syncFollow() {
	maxOff := m.transcriptLen - m.viewport.Height
	if maxOff < 0 {
		maxOff = 0
	}
	m.followBottom = m.viewport.YOffset >= maxOff
}

func (m Model) submit() (tea.Model, tea.Cmd) {
	text := strings.TrimSpace(m.textarea.Value())
	if text == "" {
		// Nothing to send: attachments picked for a message
		// that no longer exists are dropped with it.
		m.pendingImages = nil
		return m, nil
	}
	// Attached images ride with a plain message: their "@<path>"
	// tokens become "[Image N]" chips and the images join the
	// turn. A slash command is not a message, so its images
	// are dropped instead.
	var imgs []image.AttachedImage
	if strings.HasPrefix(text, "/") {
		m.pendingImages = nil
	} else {
		text, imgs = m.takePendingImages(text)
	}
	// While a turn runs in this session, a plain message is not
	// sent: it goes to the session's inbox (opencode's steer
	// queue, inbox.go) and is delivered as a new turn when the
	// running one ends — the text leaves the composer instead of
	// sitting in it. A direct call executing in
	// this tab queues the same way (the session does not fake
	// turn-running, but a local turn must not run concurrently
	// with the call in the same tab). Slash commands still
	// work — /quit, /demo and friends must stay available.
	if !strings.HasPrefix(text, "/") && (m.cur().running || m.directActiveIn(m.cur().id)) {
		m.enqueueInbox(m.cur(), text, imgs)
		m.textarea.Reset()
		m.slashSel = 0
		m.resize()
		return m, nil
	}
	// Piece 10: submitting jumps to the bottom (ocd resets
	// scroll_from_bottom on submit, unless submit_scroll is
	// "keep"); refresh() then keeps the view at the bottom
	// while the reply's lines arrive.
	// The popup selection is captured before the composer
	// resets: Enter runs the highlighted item (below), and
	// resetting first would silently run the first match
	// instead — typing /login, arrowing to a module's
	// /login-mcp and pressing Enter must not open /login.
	popupActive := m.slashActive()
	popupSel := m.slashSel
	m.followBottom = true
	m.viewport.GotoBottom()
	m.textarea.Reset()
	m.syncComposerHeight()
	m.slashSel = 0

	if strings.HasPrefix(text, "/") {
		// The command name is the first word after "/".
		fields := strings.Fields(text)
		name := strings.TrimPrefix(fields[0], "/")
		// Enter accepts the highlighted autocomplete item:
		// when the typed name is not a complete command
		// (ocd behavior), when the highlight is the typed
		// command itself (the exact match ranks first), and
		// when the user arrowed/clicked to another row —
		// the selection resets on every query change, so a
		// non-first highlight is a deliberate pick and wins
		// over the complete typed name. A complete typed
		// name with the highlight still first and pointing
		// elsewhere (an alias like /model, whose popup
		// leads with /models) runs as typed. Arguments end
		// the popup, so they always run as typed.
		if popupActive && len(fields) == 1 {
			if cmds := m.slashFiltered(name); popupSel >= 0 && popupSel < len(cmds) {
				picked := cmds[popupSel].name
				if popupSel != 0 || !m.isKnownSlash(name) || picked == name {
					name = picked
				}
			}
		}
		switch name {
		case "quit", "exit", "q":
			return m, tea.Quit
		case "demo":
			// Plain /demo resets the demo transcript and stops
			// any busy state; "/demo busy [phase]" shows the
			// session busy in that phase (piece 8 demo trigger:
			// sending, setup, mcp, waiting, thinking [title],
			// writing, preparing <tool>, running <label>,
			// shell <cmd>, retrying <attempt>, compacting).
			m.cur().messages = sampleMessages()
			m.cur().running = false
			m.cur().interruptArmed = false
			m.cur().busyPhase = ""
			m.cur().busyTitle = ""
			m.cur().busyMore = 0
			m.cur().busyCmd = ""
			m.cur().busyTokens = 0
			m.cur().busyTokensEst = false
			m.cur().busyRetryAt = 0
			m.cur().busyRetryAttempt = 0
			m.cur().busySecs = 0
			m.resize()
			if len(fields) > 1 && fields[1] == "busy" {
				m.setDemoBusy(fields[2:])
				return m, tea.Batch(spinnerTickCmd(), secondTickCmd())
			}
			return m, nil
		case "model":
			// /model <name> sets the model id; bare /model opens
			// the model dialog.
			if len(fields) > 1 {
				m.cur().model = strings.Join(fields[1:], " ")
			} else {
				return m, m.openModelsDialog()
			}
			return m, nil
		}
		if ok, cmd := m.runSlashCommandArgs(name, fields[1:]); ok {
			return m, cmd
		}
		if m.isKnownSlash(name) {
			// Known command, not implemented in this visual stage.
			m.append(Message{Role: "system", Body: fmt.Sprintf("/%s is not available in this stage-1 skeleton (visual only).", name)})
		} else {
			m.append(Message{Role: "system", Body: fmt.Sprintf("Unknown command %q. Type /help.", text)})
		}
		return m, nil
	}
	// A persistent skill mode turns off on "stop <id>", "stop" or
	// "modo normal" (skill_commands.go): the text is not sent to
	// the model, the mode just ends.
	if m.handleSkillModeStop(text) {
		return m, nil
	}
	m.append(Message{Role: "user", Body: text, Images: imgs})
	// The user's message is saved now, before the turn runs,
	// so it is already in the store if the process is killed
	// mid-turn — the turn end is not the first save.
	m.persistSession(m.cur())
	// Stage 2 step 1: when the session's model belongs to a saved
	// custom provider, the message starts a real agent turn
	// against it (streaming reply, tool loop, busy spinner). With
	// no provider — no model selected, or a model with no endpoint
	// to call — the no-provider reply asks for /login.
	if cmd := m.startAgentLoop(); cmd != nil {
		return m, cmd
	}
	m.append(Message{Role: "assistant", Body: noProviderReply})
	m.append(Message{Role: "footer", Body: m.modelName()})
	// The reply path has no turn end to save it, so the reply
	// is saved here (SaveSessions used to be its only save).
	m.persistSession(m.cur())
	return m, nil
}

func (m *Model) append(msg Message) {
	wasEmpty := len(m.cur().messages) == 0
	m.cur().messages = append(m.cur().messages, msg)
	if wasEmpty {
		m.resize()
	}
	m.refresh()
}

// --- transcript ------------------------------------------------------------

// cachedMsgLines is one message's rendered transcript lines
// plus a snapshot of everything that produced them (see
// msgRenderKey). valid is false until the first render.
type cachedMsgLines struct {
	key   msgRenderKey
	valid bool
	lines []string
	// groupKeys, for a thinking-group entry cached under its
	// first index: one snapshot per member of the run.
	groupKeys []msgRenderKey
}

// renderEnv is the model state renderMessage reads besides the
// message itself, read once per transcriptLines call instead of
// once per message (the settings lookups scan the settings list).
type renderEnv struct {
	permMode     string
	diffView     string
	diffWrapping string
	thinkingShow bool
	spinner      int
}

func (m *Model) renderEnv() renderEnv {
	return renderEnv{
		permMode:     m.permMode,
		diffView:     m.diffView(),
		diffWrapping: m.diffSetting("Wrapping"),
		thinkingShow: m.thinkingShown(),
		spinner:      m.spinnerFrame,
	}
}

// msgRenderKey is a snapshot of everything renderMessage reads
// for one message: the message's own fields, the session mode
// (user block colour, footer agent name), the permissions mode
// (footer "full access") and the diff view settings (edit/write/
// patch blocks), all at the given inner width. A key that differs
// from the cached one means the cached lines are stale and the
// message re-renders. It is a snapshot, not a hash: comparing it
// costs a pointer-and-length check per string (unchanged
// strings share their backing array, so the compare short-
// circuits), where the old FNV fingerprint copied and hashed
// every body, detail, patch and attached image's base64 on
// every frame — the dominant cost of a long transcript.
// Slice fields are compared element-wise (slices.Equal).
type msgRenderKey struct {
	width                                        int
	mode, permMode, diffView, diffWrapping       string
	role, title, body, detail, patch, pendingDiff string
	originClient, originKind                      string
	images                                        []image.AttachedImage
	files                                         []diffFile
	todos                                         []todoItem
	expanded, pending, failed, executing          bool
	thinkStarted, thinkEnded                      time.Time
	thinkingShow                                  bool
	spinner                                       int
}

func (k msgRenderKey) equal(o msgRenderKey) bool {
	if k.width != o.width || k.mode != o.mode || k.permMode != o.permMode ||
		k.diffView != o.diffView || k.diffWrapping != o.diffWrapping ||
		k.role != o.role || k.title != o.title || k.body != o.body ||
		k.detail != o.detail || k.patch != o.patch || k.pendingDiff != o.pendingDiff ||
		k.originClient != o.originClient || k.originKind != o.originKind ||
		k.expanded != o.expanded || k.pending != o.pending || k.failed != o.failed ||
		k.executing != o.executing || !k.thinkStarted.Equal(o.thinkStarted) ||
		!k.thinkEnded.Equal(o.thinkEnded) || k.thinkingShow != o.thinkingShow ||
		k.spinner != o.spinner {
		return false
	}
	return slices.Equal(k.images, o.images) && slices.Equal(k.files, o.files) && slices.Equal(k.todos, o.todos)
}

func (m *Model) messageRenderKey(msg Message, width int, mode string) msgRenderKey {
	return m.messageRenderKeyEnv(msg, width, mode, m.renderEnv())
}

// messageRenderKeyEnv is messageRenderKey with a pre-read env
// (transcriptLines reads it once for all messages).
func (m *Model) messageRenderKeyEnv(msg Message, width int, mode string, env renderEnv) msgRenderKey {
	k := msgRenderKey{
		width: width, mode: mode,
		permMode: env.permMode, diffView: env.diffView, diffWrapping: env.diffWrapping,
		role: msg.Role, title: msg.Title, body: msg.Body, detail: msg.Detail,
		originClient: msg.OriginClient, originKind: msg.OriginKind,
		images: msg.Images, files: msg.Files, todos: msg.Todos,
		expanded: msg.expanded, pending: msg.pending, failed: msg.failed, executing: msg.executing,
		patch: msg.Patch, pendingDiff: msg.PendingDiff,
		thinkStarted: msg.thinkStarted, thinkEnded: msg.thinkEnded,
		thinkingShow: env.thinkingShow,
		spinner:      -1,
	}
	if msg.Role == "thinking" {
		// The header, the collapsed row and the live spinner
		// all read these: the times (duration), the Thinking
		// setting (show vs grouped) and — while expanded —
		// the spinner frame, or the cached row would freeze
		// the spinner mid-turn.
		if msg.expanded && !msg.thinkDone() {
			// Only while the spinner actually shows (live,
			// unfinished): a finished-but-expanded thought
			// has no spinner, so the frame must not bust
			// its cache entry every tick.
			k.spinner = env.spinner
		}
	}
	if msg.Role == "tool" && (msg.executing || msg.pending) {
		// A tool row still running: its spinner glyph changes
		// every 80 ms tick (and the elapsed time every second),
		// so the cached row must re-render — otherwise the
		// tick refresh below would repaint the same frozen
		// row, and a long quiet shell command would look
		// frozen in the transcript (screenshot 382). The
		// frame alone busts the key; the elapsed rides along,
		// since the frame changes every tick.
		k.spinner = env.spinner
	}
	return k
}

// transcriptLines renders the session transcript and returns the
// rendered lines plus, for each line, the index of the message it
// belongs to (-1 for blank separators). Mouse hit-testing uses the
// owners map to find the tool call under a click.
//
// Per-message render cache (phase 2 part 2 perf): only the
// messages whose snapshot changed re-render. A width change
// invalidates everything (the width is part of the snapshot);
// a message list change (append, remove, replace) grows/shrinks
// the cache and the snapshots sort out which entries are still
// valid.
func (m Model) transcriptLines() ([]string, []int) {
	lines, owners, _ := m.transcriptLinesChanged()
	return lines, owners
}

// transcriptLinesChanged is transcriptLines plus whether the
// rendered transcript differs from the previous call: refresh()
// uses it instead of hashing all rendered lines (the old
// transcriptHash walked the whole transcript — megabytes of
// styled lines — on every frame). The transcript is unchanged
// exactly when no message re-rendered, the message count is
// the same and the trailing todo block is the same.
func (m Model) transcriptLinesChanged() ([]string, []int, bool) {
	inner := m.width - 4
	if inner < 10 {
		inner = 10
	}
	s := m.cur()
	env := m.renderEnv()
	changed := false
	if len(s.renderCache) != len(s.messages) {
		changed = true
	}
	if len(s.renderCache) < len(s.messages) {
		s.renderCache = append(s.renderCache, make([]cachedMsgLines, len(s.messages)-len(s.renderCache))...)
	} else if len(s.renderCache) > len(s.messages) {
		s.renderCache = s.renderCache[:len(s.messages)]
	}
	capacity := m.transcriptLen
	if capacity < 64 {
		capacity = 64
	}
	lines := make([]string, 0, capacity)
	owners := make([]int, 0, capacity)
	appendEntry := func(idx int, entryLines []string) {
		lines = append(lines, "")
		owners = append(owners, -1)
		lines = append(lines, entryLines...)
		for range entryLines {
			owners = append(owners, idx)
		}
	}
	for i := 0; i < len(s.messages); i++ {
		msg := s.messages[i]
		// Thinking groups (ocd GroupKind::Reasoning, thinking
		// "hide"): a run of consecutive thinking messages
		// renders as ONE entry — one blank separator, one
		// collapsible row — cached under the first index with
		// a snapshot per member. A lone thinking message
		// takes the normal path (renderMessage renders its
		// own group of one).
		if msg.Role == "thinking" && !env.thinkingShow {
			j := i
			for j+1 < len(s.messages) && s.messages[j+1].Role == "thinking" {
				j++
			}
			if j > i {
				keys := make([]msgRenderKey, 0, j-i+1)
				for k := i; k <= j; k++ {
					keys = append(keys, m.messageRenderKeyEnv(s.messages[k], inner, s.mode, env))
				}
				entry := &s.renderCache[i]
				if !entry.valid || !msgRenderKeysEqual(entry.groupKeys, keys) {
					*entry = cachedMsgLines{key: keys[0], valid: true, lines: m.renderThinkingGroup(s.messages[i:j+1], inner), groupKeys: keys}
					changed = true
				}
				for k := i + 1; k <= j; k++ {
					s.renderCache[k] = cachedMsgLines{}
				}
				appendEntry(i, entry.lines)
				i = j
				continue
			}
		}
		key := m.messageRenderKeyEnv(msg, inner, s.mode, env)
		entry := &s.renderCache[i]
		if !entry.valid || !entry.key.equal(key) {
			*entry = cachedMsgLines{key: key, valid: true, lines: m.renderMessage(msg, inner, s.mode)}
			changed = true
		}
		appendEntry(i, entry.lines)
	}
	// The session's live todo list with no todowrite row left to
	// carry it (compaction dropped the call, or the list was
	// restored without its row): the block closes the
	// transcript, so the working plan stays visible.
	if len(s.todos) > 0 {
		hasTodoRow := false
		for _, msg := range s.messages {
			if msg.Role == "tool" && msg.Title == "todowrite" {
				hasTodoRow = true
				break
			}
		}
		if !hasTodoRow {
			if !slices.Equal(s.todoBlockTodos, s.todos) || s.todoBlockWidth != inner {
				s.todoBlockTodos = append([]todoItem(nil), s.todos...)
				s.todoBlockWidth = inner
				s.todoBlockLines = renderTodoBlock(s.todos, inner)
				changed = true
			}
			appendEntry(-1, s.todoBlockLines)
		} else if s.todoBlockLines != nil {
			s.todoBlockLines = nil
			s.todoBlockTodos = nil
			s.todoBlockWidth = 0
			changed = true
		}
	} else if s.todoBlockLines != nil {
		s.todoBlockLines = nil
		s.todoBlockTodos = nil
		s.todoBlockWidth = 0
		changed = true
	}
	return lines, owners, changed
}

func msgRenderKeysEqual(a, b []msgRenderKey) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].equal(b[i]) {
			return false
		}
	}
	return true
}

// renderTranscript renders the session transcript: one blank line
// before every entry (ocd view.rs transcript assembly), user blocks,
// plain assistant text, muted tool lines, shell blocks and the
// "Build · <model>" footer after each assistant message.
func (m Model) renderTranscript() string {
	lines, _ := m.transcriptLines()
	return strings.Join(lines, "\n")
}

// renderMessage renders one transcript entry in the ocd style:
// user = raised block with blue left bar on #141414, assistant =
// plain text, tool = one muted line ("✱ Grep … (3 matches)",
// "→ Read …"), bash = a block ("$ <cmd>", blank, output),
// footer = "Build · <model>" at pad 3 (ocd render_footer).
// Tool calls are expandable: clicking one toggles expanded/collapsed.
func (m *Model) renderMessage(msg Message, width int, mode string) []string {
	switch msg.Role {
	case "user":
		// An external client's message (OriginClient set) keeps
		// the user block's shape and white body, but its bar is
		// the success green and a green label line names the
		// client ("ChatGPT · MCP") — interaction like the local
		// user's, visibly not the local user. A local message in
		// the same tab renders in the agent colour as always.
		bar := agentColor(mode)
		if msg.OriginClient != "" {
			bar = successFG
		}
		var out []string
		out = append(out, blockBarRow(width, bar))
		if label := msg.originLabel(); label != "" {
			label = truncateWidth(label, width-5)
			out = append(out, blockBarSeg(bar)+blockSpaces(2)+fgBgText(successFG, bgBlock, label)+blockSpaces(width-3-lipgloss.Width(label)))
		}
		for _, line := range wrapText(msg.Body, width-5) {
			out = append(out, blockBarSeg(bar)+blockSpaces(2)+fgBgText(fgBase, bgBlock, line)+blockSpaces(width-3-lipgloss.Width(line)))
		}
		// Attached images render as muted lines inside the
		// user block, one per image: opencode shows the
		// attached images as thumbnails in the transcript
		// (SessionImages); a terminal TUI cannot show pixels,
		// so the name, dimensions, mime and size stand in.
		for i, img := range msg.Images {
			line := truncateWidth(img.SizeLabel(i+1), width-5)
			out = append(out, blockBarSeg(bar)+blockSpaces(2)+fgBgText(fgMuted, bgBlock, line)+blockSpaces(width-3-lipgloss.Width(line)))
		}
		out = append(out, blockBarRow(width, bar))
		return out
	case "assistant":
		// Piece 9: assistant text is markdown (ocd
		// transcript.rs md_lines): rendered at width-3 with a
		// 3-cell pad, so it lands at x=5 on screen (the session
		// view adds the 2-cell inset). Plain text renders the
		// same way: a one-paragraph message wraps identically.
		var out []string
		for _, line := range renderMarkdown(msg.Body, width-3) {
			out = append(out, "   "+line)
		}
		return out
	case "thinking":
		// The model's thinking (ocd transcript.rs
		// Content::Reasoning + GroupKind::Reasoning): with the
		// Session → Thinking setting on "show" each reasoning
		// part renders on its own — bar-prefixed warn60 header
		// ("<spinner> Thinking" live, "Thought: <duración>"
		// done) plus the muted markdown body with bars while
		// expanded. By default ("hide") a turn's reasoning
		// groups into one collapsible row: "+ Thought ·
		// <duración>" collapsed, "- Thinking: <título>" +
		// bodies expanded, nothing while streaming
		// unexpanded (the strip says "Thinking…"). The
		// reasoning text is still replayed to the model from
		// sessionReasoning, never from this row.
		if m.thinkingShown() {
			return m.renderThinkingShow(msg, width)
		}
		return m.renderThinkingGroup([]Message{msg}, width)
	case "tool":
		// A direct call's row carries the client's
		// green origin label above the tool row itself, like its
		// messages: the same row the agent's call would show,
		// visibly not the agent's.
		lines := m.renderToolMessage(msg, width)
		if label := msg.originLabel(); label != "" {
			lines = append([]string{"   " + successText(label)}, lines...)
		}
		return lines
	case "footer":
		agent := strings.Title(mode)
		line := "   " + fgText(agentColor(mode), agent) + mutedText(" · "+msg.Body)
		// Full access shows in the footer, like ocd shows the
		// agent mode there; the default ask mode stays 1:1.
		if m.permMode == permFull {
			line += mutedText(" · full access")
		}
		return []string{line}
	default:
		// System notices (ocd's muted notices are pad(3) too).
		// A notice an external client's action left (its cancel
		// trace, say) is green instead of muted, so the history
		// shows what the client did.
		var out []string
		for _, line := range wrapText(msg.Body, width-3) {
			if msg.OriginClient != "" {
				out = append(out, "   "+successText(line))
			} else {
				out = append(out, "   "+mutedText(line))
			}
		}
		return out
	}
}


// renderToolMessage renders one tool row (the agent's call or a
// client's direct call; renderMessage adds the origin label).
func (m *Model) renderToolMessage(msg Message, width int) []string {
	// A tool call the stream named but never completed:
	// never executed — one muted line with the reason,
	// not the tool's block (there is no result to show,
	// and a "# Wrote <path>" header would lie about a
	// file that was never written).
	if msg.failed {
		line := "→ " + strings.Title(msg.Title) + " " + msg.Body + " — not executed (" + msg.Detail + ")"
		return wrapToolLine(line, width)
	}
	// A tool call still streaming in: one muted line with
	// the verb and the arguments so far — the row becomes
	// the tool's block only once the call completes and
	// executes. While no argument has arrived yet the
	// summary is just the tool name, so the verb stands
	// alone ("Writing…", not "Writing write…"). The
	// spinner replaces the "→" and the elapsed time rides
	// behind, so the row animates while the arguments
	// stream in instead of sitting static.
	if msg.pending {
		// An edit/write whose arguments are streaming
		// in with a diff to show: the block header plus
		// the provisional diff (live-diff phase 1). Any
		// other pending call — or an edit/write with
		// nothing to preview yet — stays the one muted
		// line with the verb and the arguments so far.
		if (msg.Title == "edit" || msg.Title == "write") && msg.PendingDiff != "" {
			return m.renderPendingDiffTool(msg, width)
		}
		// A todowrite still streaming in is ocd's
		// "Updating todos…" row; the "# Todos" block
		// replaces it once the call completes.
		if msg.Title == "todowrite" {
			return wrapToolLine(m.spinnerGlyph()+" Updating todos…"+m.liveToolElapsed(), width)
		}
		line := m.spinnerGlyph() + " " + pendingToolVerb(msg.Title) + " "
		if msg.Body != "" && msg.Body != msg.Title {
			line += msg.Body + " "
		}
		line += "…" + m.liveToolElapsed()
		return wrapToolLine(line, width)
	}
	// Tool calls are expandable (ocd: clicking a tool call
	// toggles it). Bash, read, edit, write and patch start
	// collapsed as preview blocks; the other tools start
	// collapsed as a one-liner.
	// There is no chevron or other marker on the line in ocd:
	// the toggle is visible in the block appearing/disappearing.
	switch msg.Title {
	case "grep", "glob":
		verb := "Grep"
		if msg.Title == "glob" {
			verb = "Glob"
		}
		line := "✱ " + verb + " " + msg.Body
		if msg.Detail != "" {
			line += " " + msg.Detail
		}
		if msg.executing {
			line = m.liveToolLine(line)
		}
		return wrapToolLine(line, width)
	case "bash", "shell":
		return m.renderBashTool(msg, width)
	case "read":
		// A read of a file shows its content in a block with
		// line numbers (ocd render_tool "read"); a directory
		// listing stays the old one-liner, one entry per line.
		if isReadDirListing(msg.Detail) {
			line := "→ Read " + msg.Body
			if msg.Detail != "" {
				line += " " + msg.Detail
			}
			if msg.executing {
				line = m.liveToolLine(line)
			}
			return wrapToolLine(line, width)
		}
		return m.renderReadTool(msg, width)
	case "edit":
		return m.renderEditTool(msg, width)
	case "write":
		return m.renderWriteTool(msg, width)
	case "patch":
		return m.renderPatchTool(msg, width)
	case "todowrite":
		return m.renderTodoTool(msg, width)
	default: // other inline tools
		verb := strings.Title(msg.Title)
		line := "→ " + verb + " " + msg.Body
		if msg.Detail != "" {
			line += " " + msg.Detail
		}
		if msg.executing {
			line = m.liveToolLine(line)
		}
		return wrapToolLine(line, width)
	}
}

func wrapText(s string, width int) []string {
	if width < 1 {
		width = 1
	}
	// Tabs count as zero cells for lipgloss but up to 8 on a
	// real terminal (see segsToCells): expand them first, as
	// ocd does, or a row measured as fitting wraps and scrolls
	// the frame on every repaint.
	s = strings.ReplaceAll(s, "\t", "  ")
	// A soft hyphen measures zero cells for lipgloss but
	// renders as one hyphen on a real terminal (see
	// normalizeSoftHyphen): replace it too, or the Width()
	// padding below leaves the row one cell too wide.
	s = normalizeSoftHyphen(s)
	rendered := lipgloss.NewStyle().Width(width).Render(s)
	return strings.Split(rendered, "\n")
}

// wrapToolLine wraps an inline tool row (ocd transcript.rs
// inline_row): the first line at pad 3, continuations at pad 5,
// the row wrapped at width-3, all muted.
func wrapToolLine(line string, width int) []string {
	rows := wrapSpans([]mdSpan{{line, mdAttr{fg: fgMuted}}}, width-3)
	out := make([]string, len(rows))
	for i, r := range rows {
		if i == 0 {
			out[i] = "   " + r
		} else {
			out[i] = "     " + r
		}
	}
	return out
}

// --- views -----------------------------------------------------------------

func (m Model) View() string {
	// While a burst is held, nothing on screen has changed
	// since the last render (the buffered runes are not in
	// the textarea yet), so return that frame instead of
	// re-rendering: a paste costs one render, not one per key.
	// bubbletea calls View after every Update, so without this
	// the flood would still pay one full render per key even
	// though the text only lands once.
	if m.frameCache != nil && m.frameCache.held && m.frameCache.frame != "" {
		return m.frameCache.frame
	}
	if !m.ready {
		return "Loading gopencode..."
	}
	var rows []string
	if m.diff != nil {
		rows = m.renderDiffView()
		m.composerTop = m.height
	} else if len(m.cur().messages) == 0 {
		rows, m.composerTop = m.viewHome()
	} else {
		rows, m.composerTop = m.viewSession()
	}
	// A dialog dims the base view behind it (ocd's dialog backdrop,
	// ui/text.rs dim with alpha 150); the "/" popup does not dim.
	if m.dialog.kind != dialogNone {
		rows = dimRows(rows)
	}
	// The "/" autocomplete popup sits directly above the composer.
	// It is hidden while a permission/question panel replaces the
	// composer (the prompt is inactive then).
	if m.permission == nil && m.question == nil && m.slashActive() {
		if popup := slashPopupRowsFor(m.promptWidth(), m.slashFiltered(m.slashQuery()), m.slashSel); len(popup) > 0 {
			rows = overlayRows(rows, popup, m.promptX(), m.composerTop-len(popup))
		}
	} else if m.permission == nil && m.question == nil && m.mentionActive() {
		// The "@" file-mention popup sits in the same place
		// (ocd's autocomplete popup; "/" wins when both trigger).
		if popup := mentionPopupRows(m.promptWidth(), m.mentionItems(), m.mentionSel); len(popup) > 0 {
			rows = overlayRows(rows, popup, m.promptX(), m.composerTop-len(popup))
		}
	}
	// A dialog overlays the base view, centred, top row 8
	// (the diff shortcuts dialog is centred vertically too).
	if m.dialog.kind != dialogNone {
		if drows := m.dialogRenderRows(); len(drows) > 0 {
			top := dialogTop
			if m.dialog.kind == dialogDiffHelp {
				top = m.diffHelpTop()
			}
			rows = overlayRows(rows, drows, dialogXFor(m.width, m.dialog.kind), top)
		}
	}
	// The tab context menu overlays the base view at its open
	// position (ocd: the menu opens below the clicked tab).
	if m.tabMenu != nil {
		if mrows := m.tabMenuRows(); len(mrows) > 0 {
			x := m.tabMenu.x
			if x+m.tabMenuWidth() > m.width {
				x = maxInt(0, m.width-m.tabMenuWidth())
			}
			rows = overlayRows(rows, mrows, x, m.tabMenu.y)
		}
	}
	// Remember the frame for the burst hold above: the next
	// View during a burst returns this instead of re-rendering.
	frame := strings.Join(rows, "\n")
	if m.frameCache != nil {
		m.frameCache.frame = frame
	}
	return frame
}

// homeStripShown reports whether the tab strip is drawn on the home
// view. ocd's draw_tabs_frame runs before the route dispatch and
// shows the strip whenever tabs exist (tabs_available: tabs
// enabled and at least one tab). ocd starts with zero tabs — no
// session exists yet — so its home shows no strip; gopencode's
// single initial session is that same pre-session state, and the
// strip appears once a second session exists.
func (m Model) homeStripShown() bool {
	return len(m.sessions) >= 2
}

// viewHome is ocd's draw_home: wordmark, prompt, footer, version.
// Returns the rows and the composer's top row (for the slash popup).
func (m Model) viewHome() ([]string, int) {
	w, h := m.width, m.height
	// ocd's draw_tabs_frame takes the strip row out of the area
	// before draw_home runs, so with a strip the home content is
	// laid out in h-1 rows below it (the centred logo and prompt
	// land on the same absolute rows; only the top blank run
	// shrinks by one).
	stripH := 0
	if m.homeStripShown() {
		stripH = 1
	}
	hh := h - stripH
	promptW := m.promptWidth()
	prompt := m.promptRows(promptW, true)
	promptH := len(prompt)
	logoH := 4
	if hh < 12 {
		logoH = 0
	}
	footerH := 0
	if hh >= 14 && w >= 44 {
		footerH = 3
		if hh < 16 {
			footerH = 1
		}
	}
	bodyH := hh - footerH
	fixed := logoH + 1 + 1 + promptH
	spacer3 := 3
	if bodyH-fixed < spacer3 {
		spacer3 = bodyH - fixed
	}
	if spacer3 < 0 {
		spacer3 = 0
	}
	top := (bodyH - fixed - spacer3) / 2
	if top < 0 {
		top = 0
	}
	y := top + spacer3

	var rows []string
	for i := 0; i < y; i++ {
		rows = append(rows, baseSpaces(w))
	}
	if logoH > 0 {
		lx := (w - logoWidth) / 2
		if lx < 0 {
			lx = 0
		}
		for _, line := range logoLines() {
			rows = append(rows, baseSpaces(lx)+line+baseSpaces(w-lx-logoWidth))
		}
		rows = append(rows, baseSpaces(w)) // spacer
		rows = append(rows, baseSpaces(w)) // prompt paddingTop
	}
	// A running server module shows its state row on home too,
	// in the blank row above the composer (the session view's
	// status strip carries it there): the layout does not move.
	if serverRows := m.serverStatusRows(); len(serverRows) > 0 {
		idx := y - 1
		if logoH > 0 {
			idx = y + logoH + 1
		}
		if idx >= 0 && idx < len(rows) {
			row := serverRows[0]
			rows[idx] = row + baseSpaces(maxInt(0, w-lipgloss.Width(row)))
		}
	}
	rows = append(rows, prompt...)
	composerTop := stripH + len(rows) - len(prompt)
	// Blank rows up to the version row (bottom - 2).
	for len(rows) < hh-2 {
		rows = append(rows, baseSpaces(w))
	}
	if footerH > 0 && w >= 64 {
		ver := versionString()
		rows = append(rows, strings.Repeat(" ", 2)+strings.Repeat(" ", w-2-len(ver)-2)+mutedText(ver))
	} else {
		rows = append(rows, baseSpaces(w))
	}
	for len(rows) < hh {
		rows = append(rows, baseSpaces(w))
	}
	if stripH == 1 {
		rows = append([]string{m.tabStripHome()}, rows...)
	}
	return rows, composerTop
}

// viewSession is ocd's draw_session: tab strip, transcript, status
// strip (blank when idle, busy lines when running), composer dock,
// one blank row at the bottom.
func (m Model) viewSession() ([]string, int) {
	w, h := m.width, m.height
	inner := w - 4
	if inner < 10 {
		inner = 10
	}
	var rows []string
	rows = append(rows, m.tabStrip())
	vp := m.viewport.View()
	vpLines := strings.Split(vp, "\n")
	// The frame must never outgrow the terminal: a taller frame
	// scrolls the alternate screen on every repaint, and the
	// renderer's line-skipping then leaves stale copies of the
	// status strip and the footer behind (screenshot 374). The
	// strip and the dock never shrink for it — the transcript
	// viewport gives up its oldest rows instead (its bottom
	// stays visible, like the renderer's own top-drop).
	// The strip and dock are computed once and shared with the
	// trim: viewTrim used to recompute both (and the strip
	// re-walked the transcript for the jump row) on every
	// frame.
	strip := m.statusStrip()
	dock := m.dockRows()
	if trim := m.viewTrimWith(strip, dock); trim > 0 {
		if trim > len(vpLines) {
			trim = len(vpLines)
		}
		vpLines = vpLines[trim:]
	}
	for _, line := range vpLines {
		rows = append(rows, "  "+line+baseSpaces(maxInt(0, w-2-lipgloss.Width(line))))
	}
	rows = append(rows, strip...)
	rows = append(rows, dock...)
	composerTop := len(rows) - len(dock)
	for len(rows) < h {
		rows = append(rows, baseSpaces(w))
	}
	return rows, composerTop
}

// viewTrim is how many transcript rows the session view drops
// from the top so the frame fits the terminal exactly: the tab
// strip (1) plus the viewport plus the status strip plus the
// dock must be at most the terminal height. Zero in every state
// the layout already accounts for (resize keeps the viewport
// sized for the current strip and dock); positive only when a
// strip or dock row appeared without a resize.
func (m Model) viewTrim() int {
	return m.viewTrimWith(m.statusStrip(), m.dockRows())
}

// viewTrimWith is viewTrim over an already-computed strip and
// dock (viewSession renders both anyway).
func (m Model) viewTrimWith(strip, dock []string) int {
	trim := 1 + m.viewport.Height + len(strip) + len(dock) - m.height
	if trim < 0 {
		return 0
	}
	return trim
}

// tabStrip is ocd's draw_strip in the session view: the tabs plus
// the trailing " + " new-tab button (ocd reserves 3 cells for it).
func (m Model) tabStrip() string {
	return m.tabStripWithPlus(true)
}

// tabStripHome is ocd's draw_strip on the home route: when no
// session is current (new_tab), the strip holds the tabs only —
// the new-tab affordance is the last tab itself (ocd appends a
// "+" item that renders as a "New session" tab, selected), so
// there is no trailing " + " and no 3-cell reserve for it.
func (m Model) tabStripHome() string {
	return m.tabStripWithPlus(false)
}

func (m Model) tabStripWithPlus(showPlus bool) string {
	w := m.width
	g := m.stripGeometry(showPlus)
	var b strings.Builder
	if g.start > 0 {
		b.WriteString(mutedText(fmt.Sprintf("‹%d ", g.start)))
	}
	for k, wd := range g.widths {
		i := g.start + k
		b.WriteString(m.renderTab(m.sessions[i], wd, i == m.active, !showPlus))
	}
	if g.start+len(g.widths) < len(m.sessions) {
		b.WriteString(mutedText(fmt.Sprintf(" %d›", len(m.sessions)-g.start-len(g.widths))))
	}
	if showPlus {
		b.WriteString(mutedText(" + "))
	}
	row := b.String()
	if pad := w - lipgloss.Width(row); pad > 0 {
		row += strings.Repeat(" ", pad)
	}
	return row
}

// renderTab renders one tab of the given width: the indicator (2
// cells + 1 space, empty when idle, a spinner while the session
// runs — green while an external client's task runs, with a
// green dot for its unseen activity), the title, padded to
// width, and a visible close mark
// (" ×", the last 2 cells) that closes the tab on click. ocd has
// NO visible close mark on its tabs (only middle-click / the tab
// menu close them); the × is a deliberate addition beyond ocd 1:1,
// ordered by the user. Tabs narrower than 6 cells have no room for
// the mark and render without it (tabHit agrees). The selected tab
// is bold on the raised background; an inactive tab is muted on the
// base background. On the home strip (home=true) the selected tab is
// ocd's "+" new-session tab (tabs.rs: the None item renders as a
// "New session" tab whose indicator is " + "), so it shows that
// indicator instead of the blank one.
func (m Model) renderTab(s Session, width int, active, home bool) string {
	// The indicator: a spinner while the session runs (green
	// while an external client's task is the one running), else
	// a green dot on a client tab with activity the user has
	// not seen yet (module_host.go tabIndicator). Local tabs at
	// rest keep ocd's blank indicator, byte for byte.
	glyph, green, show := m.tabIndicator(s)
	indColor := accent
	if green {
		indColor = successFG
	}
	if width < 6 {
		// Too narrow for the close mark: the old layout.
		title := truncateWidth(s.title, maxInt(0, width-3))
		pad := raisedSpaces(maxInt(0, width-3-lipgloss.Width(title)))
		if active {
			ind := raisedSpaces(3)
			if home {
				ind = lipgloss.NewStyle().Foreground(tabPlus).Background(bgRaised).Render(" + ")
			} else if show {
				ind = lipgloss.NewStyle().Foreground(indColor).Background(bgRaised).Render(glyph) + raisedSpaces(2)
			}
			return ind + lipgloss.NewStyle().Foreground(fgBase).Bold(true).Background(bgRaised).Render(title) + pad
		}
		rest := title + strings.Repeat(" ", maxInt(0, width-3-lipgloss.Width(title)))
		if show && green {
			return lipgloss.NewStyle().Foreground(successFG).Background(bgBase).Render(glyph) +
				lipgloss.NewStyle().Foreground(fgMuted).Background(bgBase).Render("  "+rest)
		}
		ind := "   "
		if show {
			ind = glyph + "  "
		}
		return lipgloss.NewStyle().Foreground(fgMuted).Background(bgBase).Render(ind + rest)
	}
	title := truncateWidth(s.title, maxInt(0, width-5))
	pad := raisedSpaces(maxInt(0, width-5-lipgloss.Width(title)))
	if active {
		ind := raisedSpaces(3)
		if home {
			ind = lipgloss.NewStyle().Foreground(tabPlus).Background(bgRaised).Render(" + ")
		} else if show {
			// Piece 8: the tab spinner animates with the status
			// strip (ocd's tab pulse, same 80 ms frames).
			ind = lipgloss.NewStyle().Foreground(indColor).Background(bgRaised).Render(glyph) + raisedSpaces(2)
		}
		return ind + lipgloss.NewStyle().Foreground(fgBase).Bold(true).Background(bgRaised).Render(title) + pad +
			lipgloss.NewStyle().Foreground(fgBase).Bold(true).Background(bgRaised).Render(" ×")
	}
	rest := title + strings.Repeat(" ", maxInt(0, width-5-lipgloss.Width(title))) + " ×"
	if show && green {
		return lipgloss.NewStyle().Foreground(successFG).Background(bgBase).Render(glyph) +
			lipgloss.NewStyle().Foreground(fgMuted).Background(bgBase).Render("  "+rest)
	}
	ind := "   "
	if show {
		ind = glyph + "  "
	}
	return lipgloss.NewStyle().Foreground(fgMuted).Background(bgBase).Render(ind + rest)
}

// statusStrip is ocd's busy strip: idle = one row, the "Jump to
// latest ↓" row when scrolled up from the bottom (piece 10, ocd
// view.rs: the jump sits at the strip's first row, at the right
// edge); running = blank/jump row, the busy line, the shell detail
// row when the phase is Shell, blank row (ocd busy_lines). While a
// permission prompt or a question form is pending the phrase is
// "Waiting for permission…" / "Waiting for your answer…" in warning
// amber and there is no interrupt hint (ocd Phase::Permission /
// Phase::Question hide the key). The other phases come from the
// session's busy state (piece 8, ocd app/busy.rs).
func (m Model) statusStrip() []string {
	// A running server module adds its state row (module_host.go):
	// animated while a task runs or the idle countdown runs,
	// static once idle. With no server running the strip is
	// byte-identical to ocd's.
	serverRows := m.serverStatusRows()
	// The pinned mission row (/goal, goal.go) rides with the
	// server rows: visible in every frame while a mission
	// exists, absent (byte-identical strip) without one.
	if gr := m.goalStripRow(); gr != "" {
		serverRows = append([]string{gr}, serverRows...)
	}
	// A direct call executing in the shown tab
	// gets the busy strip too (phase phrase, shell detail,
	// elapsed), without an interrupt hint — there is no turn
	// for esc to interrupt; the server row below names the
	// client. The session does not fake running.
	if !m.cur().running && m.directActiveIn(m.cur().id) {
		jump := m.jumpRow()
		if m.permission != nil {
			busy := "  " + accentText(m.spinnerGlyph()) + warningText(" Waiting for permission…") +
				mutedText(fmt.Sprintf(" (%ds)", m.cur().busySecs))
			return append(append([]string{jump, busy}, serverRows...), "")
		}
		width := m.width - 4
		if jump != "" {
			width -= len("Jump to latest ↓") + 1
		}
		rows := []string{jump, "  " + m.busyLine(width, "")}
		if cmd := m.cur().busyDetail(); cmd != "" {
			room := maxInt(0, width-4)
			rows = append(rows, "  "+mutedText("$ ")+mutedText(truncateWidth(cmd, room)))
		}
		rows = append(rows, serverRows...)
		rows = append(rows, "")
		return rows
	}
	if !m.cur().running {
		// Queued inbox messages show discreetly in the strip's
		// single row ("1 queued"); the jump label (when scrolled
		// up) keeps its own row. A store failure shows the same
		// way until the next successful save.
		if q := m.queuedLabel(); q != "" {
			rows := []string{"  " + mutedText(q)}
			if j := m.jumpRow(); j != "" {
				rows = append(rows, j)
			}
			return append(rows, serverRows...)
		}
		if m.persistWarn != "" {
			return append([]string{"  " + mutedText(m.persistWarn)}, serverRows...)
		}
		return append([]string{m.jumpRow()}, serverRows...)
	}
	jump := m.jumpRow()
	if m.permission != nil {
		busy := "  " + accentText(m.spinnerGlyph()) + warningText(" Waiting for permission…") +
			mutedText(fmt.Sprintf(" (%ds)", m.cur().busySecs))
		return append(append([]string{jump, busy}, serverRows...), "")
	}
	if m.question != nil {
		busy := "  " + accentText(m.spinnerGlyph()) + warningText(" Waiting for your answer…") +
			mutedText(fmt.Sprintf(" (%ds)", m.cur().busySecs))
		return append(append([]string{jump, busy}, serverRows...), "")
	}
	// The busy line is fitted to the inner width; while scrolled
	// up it is narrower by the jump label plus one cell, like ocd
	// (view.rs busy_w), so it never runs into the jump.
	width := m.width - 4
	if jump != "" {
		width -= len("Jump to latest ↓") + 1
	}
	rows := []string{jump, "  " + m.busyLine(width, "esc")}
	if q := m.queuedLabel(); q != "" {
		rows = append(rows, "  "+mutedText(q))
	}
	if cmd := m.cur().busyDetail(); cmd != "" {
		room := maxInt(0, width-4)
		rows = append(rows, "  "+mutedText("$ ")+mutedText(truncateWidth(cmd, room)))
	}
	rows = append(rows, serverRows...)
	rows = append(rows, "")
	return rows
}

// jumpRow is the strip's first row: "Jump to latest ↓" at the right
// edge (ocd view.rs: inner.right() minus the label, in the
// action.secondary colour, here the muted grey measured live) while
// the transcript is scrolled up from the bottom, else a blank row.
// The label ends two cells before the right edge, like ocd.
func (m Model) jumpRow() string {
	if !m.scrolledUp() {
		return ""
	}
	jump := "Jump to latest ↓"
	x := m.width - 2 - len([]rune(jump))
	if x < 0 {
		return ""
	}
	return strings.Repeat(" ", x) + mutedText(jump) + strings.Repeat(" ", 2)
}

// scrolledUp reports whether the transcript is scrolled up from
// the bottom (ocd: scroll_from_bottom > 0).
func (m Model) scrolledUp() bool {
	if len(m.cur().messages) == 0 {
		return false
	}
	// transcriptLen is the length of the viewport's content
	// (set by refresh): the scroll math reads it instead of
	// re-rendering the whole transcript on every frame.
	maxOff := m.transcriptLen - m.viewport.Height
	if maxOff < 0 {
		maxOff = 0
	}
	return m.viewport.YOffset < maxOff
}

// jumpRowY is the screen row of the "Jump to latest ↓" row, or -1
// when it is not shown (piece 10): the tab strip (1) plus the
// transcript viewport height, minus the rows the view trim drops
// from the top of the viewport when the frame would outgrow the
// terminal (viewTrim).
func (m Model) jumpRowY() int {
	if !m.scrolledUp() {
		return -1
	}
	return 1 + m.viewport.Height - m.viewTrim()
}

// jumpHit reports whether (x, y) is on the "Jump to latest ↓"
// label (piece 10, ocd Click::JumpBottom).
func (m Model) jumpHit(x, y int) bool {
	if y != m.jumpRowY() {
		return false
	}
	jump := "Jump to latest ↓"
	x0 := m.width - 2 - len([]rune(jump))
	return x >= x0 && x < x0+len([]rune(jump))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// truncateWidth cuts s to at most width cells (single line).
// (lipgloss's Width() does not truncate a line longer than the
// width, so this cuts runes explicitly; all our text is single-cell
// runes, so rune count == cell count here.)
func truncateWidth(s string, width int) string {
	if width < 1 {
		return ""
	}
	// Tabs count as zero cells for lipgloss but up to 8 on a
	// real terminal (see segsToCells): expand them first, or a
	// title or path measured as fitting overflows its row and
	// wraps.
	s = strings.ReplaceAll(s, "\t", "  ")
	// A soft hyphen measures zero cells for lipgloss but
	// renders as one hyphen on a real terminal (see
	// normalizeSoftHyphen): without this the length check
	// below keeps a string that renders one cell too wide.
	s = normalizeSoftHyphen(s)
	if lipgloss.Width(s) <= width {
		return s
	}
	runes := []rune(s)
	if len(runes) <= width {
		return s
	}
	return string(runes[:width])
}

// composerMaxHeight is the tallest the composer input grows: past
// this many rows the textarea scrolls internally instead of growing
// (ocd's editor expands with the text up to its max height).
const composerMaxHeight = 10

// composerHeight is the composer's rendered height: bar, input,
// bar, metadata, cap, footer.
func (m Model) composerHeight() int {
	return 5 + m.composerInputRows()
}

// composerInputRows is how many rows of the composer input are
// visible: the wrapped input, up to composerMaxHeight — past that
// the textarea scrolls internally.
func (m Model) composerInputRows() int {
	n := wrappedLineCount(m.textarea.Value(), m.textarea.Width())
	if n > composerMaxHeight {
		return composerMaxHeight
	}
	if n < 1 {
		return 1
	}
	return n
}

// syncComposerHeight resizes the transcript viewport when the
// composer's visible height changed (the input wrapped to more
// rows, or shrank back), and re-anchors the textarea viewport
// when the input fits again (see resetComposerScroll).
func (m *Model) syncComposerHeight() {
	rows := m.composerInputRows()
	if rows == m.composerRows {
		return
	}
	m.composerRows = rows
	if wrappedLineCount(m.textarea.Value(), m.textarea.Width()) <= composerMaxHeight {
		m.resetComposerScroll()
	}
	m.resize()
}

// resetComposerScroll returns the textarea viewport to the top
// after the composer shrank: bubbles keeps a stale scroll offset
// when rows disappear above the cursor, hiding the first wrapped
// rows (typing a long message, then deleting most of it, left
// only the last rows visible). Moving the cursor to the first row
// and back re-anchors the viewport — Update repositions it after
// every key — and the cursor ends where it was. Only the row and
// column the textarea itself reports are used, so the trip is
// exact even where the wrap count differs by a row.
func (m *Model) resetComposerScroll() {
	row, rowOff := m.textarea.Line(), m.textarea.LineInfo().RowOffset
	if row == 0 && rowOff == 0 {
		return
	}
	// Column within the cursor's logical line, restored at the end.
	// cursorOffset is already that column (LineInfo is relative
	// to the current line), so no line-start offset is subtracted:
	// subtracting it underflows to 0 for row > 0 and strands the
	// cursor at the line start (a multi-line insert in one update
	// lands the cursor mid-line, unlike the old one-key flow).
	col := m.cursorOffset()
	for i := 0; i < 64 && (m.textarea.Line() > 0 || m.textarea.LineInfo().RowOffset > 0); i++ {
		m.textarea, _ = m.textarea.Update(tea.KeyMsg{Type: tea.KeyUp})
	}
	for i := 0; i < 64 && (m.textarea.Line() < row || (m.textarea.Line() == row && m.textarea.LineInfo().RowOffset < rowOff)); i++ {
		m.textarea, _ = m.textarea.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	m.textarea.SetCursor(col)
}

// wrappedLineCount is how many visual rows value occupies in a
// textarea width cells wide: explicit newlines plus word wrap.
func wrappedLineCount(v string, width int) int {
	total := 0
	for _, line := range strings.Split(v, "\n") {
		total += len(wrapRows(line, width))
	}
	if total < 1 {
		return 1
	}
	return total
}

// wrapRows splits one logical line into visual rows with the same
// greedy word wrap bubbles/textarea renders: words fill the row
// (the space after a word counts against the row), a word that
// does not fit moves to the next row, a word longer than the row
// hard-wraps across rows, and a row that ends exactly full leaves
// an extra empty row for the cursor. Each row is a rune range
// [start, end) within the line.
func wrapRows(line string, width int) [][2]int {
	if width < 1 {
		width = 1
	}
	runes := []rune(line)
	rows := [][2]int{}
	rowStart := 0 // rune offset where the current visual row starts
	col := 0      // cells used on the current visual row, trailing space included
	i := 0
	// cut ends the current row at rune j and starts a new one there.
	cut := func(j int) {
		rows = append(rows, [2]int{rowStart, j})
		rowStart = j
		col = 0
	}
	for i < len(runes) {
		// One word plus its trailing spaces.
		j := i
		ww := 0
		for j < len(runes) && runes[j] != ' ' {
			ww += lipgloss.Width(string(runes[j]))
			j++
		}
		spaces := 0
		for j < len(runes) && runes[j] == ' ' {
			spaces++
			j++
		}
		last := j == len(runes)
		if col > 0 {
			if last {
				// Final word: bubbles' flush wraps when the
				// row would fill exactly (>=).
				if col+ww >= width {
					cut(i)
				}
			} else if col+ww+1 > width {
				cut(i)
			}
		}
		if ww > width {
			// The word hard-wraps: it starts on the current
			// row and fills whole rows from there.
			k := i
			for ww > width {
				// Consume one full row of the word.
				rowBegin := k
				w := 0
				for k < j && w+lipgloss.Width(string(runes[k])) <= width {
					w += lipgloss.Width(string(runes[k]))
					k++
				}
				if k == rowBegin {
					// A single rune wider than the row
					// still advances one rune, like bubbles.
					w = lipgloss.Width(string(runes[k]))
					k++
				}
				cut(k)
				ww -= w
				if ww < 0 {
					ww = 0
				}
			}
			col = ww
			i = k
		} else {
			col += ww
		}
		col += spaces
		i = j
	}
	rows = append(rows, [2]int{rowStart, len(runes)})
	// A row ending exactly full leaves an extra empty row for
	// the cursor (bubbles' flush).
	if col == width {
		rows = append(rows, [2]int{len(runes), len(runes)})
	}
	return rows
}

// promptRows renders the composer box (ocd prompt_lines): bar row,
// input row, bar row, metadata row, cap row, footer row. Each row is
// exactly width cells wide and starts at the prompt x offset.
// showPlaceholder is true on the home screen; in a session ocd's
// placeholder_text returns "" (no placeholder, just the cursor).
func (m Model) promptRows(width int, showPlaceholder bool) []string {
	// promptX() goes negative when the terminal is narrower
	// than the composer; clamp it so the padding never takes
	// a negative repeat count (a zero-size terminal panics
	// here on the first render without it).
	px := maxInt(0, m.promptX())
	// ocd leaves the cells outside the composer unpainted; use plain
	// spaces (no background) for the side padding, like it does.
	pad := strings.Repeat(" ", px)
	trail := strings.Repeat(" ", maxInt(0, m.width-px-width))
	wrap := func(row string) string { return pad + row + trail }

	inner := width - 5 // bar + 2-space padx on each side
	if inner < 1 {
		inner = 1
	}

	// Bar-only row on the raised background.
	barRow := barSeg(agentColor(m.cur().mode)) + raisedSpaces(width-1)
	// Input rows: bar + 2 spaces + textarea + right pad, raised bg.
	// When the input is empty, render the placeholder ourselves:
	// bubbles/textarea's placeholder view leaves its padding
	// unpainted, which would show a black gap inside the box.
	// (ocd shows the placeholder on the raised background.)
	// A long input wraps and the box grows with it: the textarea
	// view is one row per wrapped line.
	var inputRows []string
	if m.textarea.Value() == "" {
		var input string
		if showPlaceholder {
			ph := truncateWidth(m.textarea.Placeholder, inner)
			input = fgBgText(fgMuted, bgRaised, ph) +
				raisedSpaces(inner-lipgloss.Width(ph))
		} else {
			// Session composer: no placeholder, empty raised row.
			input = raisedSpaces(inner)
		}
		inputRows = []string{barSeg(agentColor(m.cur().mode)) + raisedSpaces(2) + input + raisedSpaces(2)}
	} else {
		lines := strings.Split(strings.TrimSuffix(m.textarea.View(), "\n"), "\n")
		// The textarea is always at the max height: keep only
		// the visible input rows (the rest is its padding, or
		// the scrolled-off rows past the max height).
		if n := m.composerInputRows(); len(lines) > n {
			lines = lines[:n]
		}
		// Ghost text: the grey completion of the input (see
		// ghost.go). It only ever shows on a single unwrapped
		// row: splice it into that row, keeping the text and
		// the cursor cell and replacing the padding after them
		// with the ghost plus fresh padding.
		if g := m.ghostSuggestion(); g != "" && len(lines) == 1 {
			if spliced := spliceGhost(lines[0], m.textarea.Value(), g, inner); spliced != "" {
				lines[0] = spliced
			}
		}
		for _, line := range lines {
			// The textarea view pads each row to its width;
			// pad to the inner width when narrower.
			if w := lipgloss.Width(line); w < inner {
				line += raisedSpaces(inner - w)
			}
			inputRows = append(inputRows, barSeg(agentColor(m.cur().mode))+raisedSpaces(2)+line+raisedSpaces(2))
		}
	}
	// Metadata row: "Build · <model> <provider>".
	metaSegs := m.metadataSegs()
	meta := barSeg(agentColor(m.cur().mode)) + raisedSpaces(2) + metaSegs + raisedSpaces(maxInt(0, width-3-lipgloss.Width(metaSegs)))
	// Cap row: ╹ + ▀ (ocd: no background on the cap).
	cap := capSeg(agentColor(m.cur().mode)) + fgText(bgRaised, strings.Repeat("▀", maxInt(0, width-1)))
	// Footer row: folder left, key hints right, on the base background.
	foot := m.footerRow(width)

	rows := []string{wrap(barRow)}
	for _, r := range inputRows {
		rows = append(rows, wrap(r))
	}
	rows = append(rows, wrap(barRow), wrap(meta), wrap(cap), wrap(foot))
	return rows
}

// metadataSegs is "Build · <model name> <provider>": agent in the
// agent colour, model in base white, provider muted (ocd metadata_segs).
// All segments sit on the raised composer background. With no model
// selected (no provider configured) the name reads "No model".
func (m Model) metadataSegs() string {
	raised := func(s string, fg color.Color) string { return fgBgText(fg, bgRaised, s) }
	name := m.modelName()
	if name == "" {
		name = "No model"
	}
	meta := raised(strings.Title(m.cur().mode), agentColor(m.cur().mode)) + raised(" · ", fgMuted) + raised(name, fgBase)
	if prov := m.modelProvider(); prov != "" {
		meta += raised(" "+prov, fgMuted)
	}
	// A persistent skill mode shows here (claude-skills phase 4):
	// "Build · modelo · ponytail full".
	if mode := m.cur().skillMode; mode.active() {
		meta += raised(" · "+mode.label(), fgMuted)
	}
	return meta
}

// footerRow is the prompt footer: folder (muted) left, key hints right.
// While a turn runs, the left side is the knight-rider animation +
// "esc interrupt" (ocd prompt_footer, running branch).
func (m Model) footerRow(width int) string {
	var left string
	if m.cur().running {
		left = knightRider(m.spinnerFrame) + " " + baseText("esc") + mutedText(" interrupt")
	} else if m.rewindEscArmed() && strings.TrimSpace(m.textarea.Value()) == "" {
		// The first Esc of an Esc Esc is armed (rewind.go):
		// the footer says what the second one will do.
		left = baseText("esc") + mutedText(" again to rewind")
	} else {
		left = mutedText(shortCwd(m.cwd))
	}
	right := baseText("shift+tab") + mutedText(" agents") + "  " + baseText("ctrl+p") + mutedText(" commands")
	used := lipgloss.Width(left) + lipgloss.Width(right)
	fill := 0
	if width > used {
		fill = width - used
	}
	return left + strings.Repeat(" ", fill) + right
}

// knightRider is ocd's running footer animation (prompt_footer
// knight_rider): a bright square sweeps back and forth across 8
// cells — 4 squares then 4 dots — like the scanner in Knight
// Rider. frame is the spinner frame (one per 80 ms while a turn
// runs); the highlight ping-pongs over the cells and fades with
// distance. With the highlight on cell 1 this renders exactly the
// single static frame the footer used to show.
func knightRider(frame int) string {
	const cells = 8
	// Triangle wave 0..7..0, period 14 frames (~1.1 s per sweep).
	p := frame % (2 * (cells - 1))
	if p >= cells {
		p = 2*(cells-1) - p
	}
	if p < 0 {
		p = 0
	}
	var b strings.Builder
	b.WriteString(" ")
	for i := 0; i < cells; i++ {
		d := i - p
		if d < 0 {
			d = -d
		}
		var color string
		switch d {
		case 0:
			color = "#7699FE"
		case 1:
			color = "#4A5F9C"
		case 2:
			color = "#303C61"
		default:
			color = "#293352"
		}
		glyph := "■"
		if i >= 4 {
			glyph = "⬝"
		}
		b.WriteString(fgText(lipgloss.Color(color), glyph))
	}
	return b.String()
}

// shortCwd abbreviates $HOME to ~, like ocd's abbreviate_home.
func shortCwd(cwd string) string {
	if home := homeDir(); home != "" && cwd == home {
		return "~"
	} else if home != "" && strings.HasPrefix(cwd, home+"/") {
		return "~" + cwd[len(home):]
	}
	return cwd
}

func versionString() string {
	return version.Version
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}
