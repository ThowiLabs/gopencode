package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// Session is one chat tab: its own transcript, model, agent mode,
// draft input and scroll position. Switching tabs preserves all of
// it (ocd keeps one App per session; the strip just switches which
// one is shown).
type Session struct {
	id          string
	title       string
	customTitle bool // renamed by the user: the list shows just the title
	model       string
	mode        string // "build" or "plan"
	messages    []Message
	draft       string // unsent input, restored on switch
	scroll      int    // viewport YOffset to restore
	running     bool
	busySecs    int
	// Inbox / steer queue (inbox.go, opencode's session inbox):
	// messages sent while a turn runs in this session, delivered
	// as a new turn when it ends. In memory only, never persisted.
	inbox []inboxItem
	// dir is the working directory the session belongs to: the
	// model's cwd when the session was first saved (persist.go).
	// Startup restores only the tabs of the current directory;
	// "" means recorded before directories were stored, and
	// never matches on startup.
	dir string
	// todos is the session's current todo list (the latest
	// completed todowrite call): rendered in the transcript
	// after that call and persisted with the session
	// (persist.go), so it survives a reload. Nil means no
	// todowrite has completed in this session yet; an empty
	// non-nil list means the model cleared it.
	todos []todoItem
	// goal is the session's /goal mission (goal.go): pinned
	// text, status and round budget, persisted with the human
	// session so it survives a restart. Nil means no mission.
	// An active mission gates every turn in this session —
	// local or MCP start_task — until goal_complete or
	// goal_blocked ends it.
	goal *goalState
	// goalLiveRounds is the running mission turn's round
	// count so far (from usage events), so an Esc interrupt —
	// whose cancelled event is dropped as stale — still
	// charges the budget for the rounds already spent.
	goalLiveRounds int
	// clientOwned marks a tab created for an external client,
	// as opposed to a human session the client merely acts in.
	// It is identity, not the persistence policy: persist.go's
	// clientSessionsPersist switch decides whether such tabs
	// are currently temporary or durable.
	clientOwned bool
	// OriginClient/OriginKind: the external client this tab
	// belongs to (display-name snapshot + channel, as on
	// Message), stamped when the client's tab is ensured.
	// The marking stays on the session (and in the store row
	// shape) even while client sessions are temporary, so
	// enabling their persistence later is a policy switch,
	// not a data-model rewrite. OriginReported is the name
	// the client reported, kept alongside so a live tab can
	// rebind by either name when the user assigned a custom
	// one (module_host.go). Empty is a local tab.
	// unseenActivity is the in-memory "the client did
	// something here since you last looked" flag behind the
	// tab's green dot: set by remote activity while another
	// tab is active, cleared when the tab is visited. Never
	// persisted.
	OriginClient   string
	OriginReported string
	OriginKind     string
	// OriginID is the created client's authoritative origin
	// key (module.ClientInfo.OriginID): a tab carrying one
	// rebinds only to that exact client, never by name.
	// Empty is a local tab or a name-bound client tab.
	OriginID       string
	unseenActivity bool
	// Busy phase (piece 8, ocd app/busy.rs Phase): what the
	// session is doing while running. "" is the default Waiting
	// phase ("Waiting for <model>…"). Permission/Question are
	// derived from the open panels, not stored here.
	busyPhase        string // "sending","setup","mcp","thinking","writing","preparing","running","shell","retrying","compacting"
	busyTitle        string // thinking title / preparing tool / running label
	busyMore         int    // extra running tools ("+N more")
	busyCmd          string // shell command, first line (detail row)
	busyTokens       float64
	busyTokensEst    bool
	busyRetryAt      int64 // epoch ms the retry is due
	busyRetryAttempt int64
	// busyPatient is true while the turn runs against a
	// detected llama.cpp server with the patient wait
	// (transport.go): the strip names llama.cpp instead of a
	// bare "Waiting…"/"Retrying…", so a multi-minute wait
	// reads as what it is. Set at turn start, cleared with
	// the other busy fields.
	busyPatient bool
	// busyHealth is the enhancer's last server-health read
	// ("loading" while a llama.cpp server loads its model,
	// "ready" or "" otherwise): the strip names the loading
	// state instead of a bare wait.
	busyHealth     string
	interruptArmed bool // first esc pressed: hint is "esc again…"
	created        time.Time
	// rewindTurn is the running turn's checkpoint tracker
	// (rewind.go); nil when no turn runs, or when the turn
	// changed no files. It is cleared when the turn ends.
	rewindTurn *rewindTurn
	// skillMode is the session's persistent skill mode
	// (claude-skills phase 4, skill_commands.go): a skill like
	// ponytail that stays active until the user turns it off.
	// Zero value = no mode. In memory only, never persisted.
	skillMode skillModeState
	// learnedWindow is the context window this session learned
	// from a context-full rejection (agent.go): the estimated
	// size of the request the server refused, so the effective
	// maximum is below it. learnedWindowFor is the
	// "provider/model" it was learned for — a model switch in
	// the same session does not inherit another model's
	// window. In memory only, never persisted: a new session
	// starts without it, since the server context may have
	// grown since (and a restored session re-learns it if the
	// server still rejects).
	learnedWindow    int
	learnedWindowFor string
	// Render cache (phase 2 part 2 perf): renderMessage output
	// per message index, keyed by a snapshot of everything the
	// render reads (msgRenderKey in model.go). transcriptLines
	// re-renders only the messages whose snapshot changed —
	// during streaming, only the growing assistant message;
	// the width is part of the snapshot, so a resize
	// invalidates it all.
	renderCache []cachedMsgLines
	// Trailing todo block (no todowrite row left to carry it):
	// its rendered lines and the todos they came from, so a
	// warm refresh reuses the block instead of re-rendering
	// it — and refresh() can tell whether it changed.
	todoBlockLines []string
	todoBlockTodos []todoItem
	todoBlockWidth int
}

// displayTitle is the session-list label (ocd's display_title): the
// custom title when renamed, else "New session - <ISO created>".
func (s Session) displayTitle() string {
	if s.customTitle {
		return s.title
	}
	return s.title + " - " + s.created.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

// learnedWindowForModel is the window this session learned for
// modelKey ("provider/model"), or 0 when nothing was learned
// for it — a new session, or a model switch, starts without
// one.
func (s *Session) learnedWindowForModel(modelKey string) int {
	if s.learnedWindow > 0 && s.learnedWindowFor == modelKey {
		return s.learnedWindow
	}
	return 0
}

func newSession(id, model, mode string) Session {
	return Session{
		id:      id,
		title:   "New session",
		model:   model,
		mode:    mode,
		created: time.Now(),
	}
}

// cur returns the active session.
func (m *Model) cur() *Session {
	if m.active < 0 || m.active >= len(m.sessions) {
		m.active = 0
	}
	return &m.sessions[m.active]
}

// saveSession stores the shared widgets' state into the active
// session before switching away from it.
func (m *Model) saveSession() {
	s := m.cur()
	s.draft = m.textarea.Value()
	s.scroll = m.viewport.YOffset
}

// loadSession restores the active session's state into the shared
// widgets: draft text, transcript content, and scroll position.
func (m *Model) loadSession() {
	s := m.cur()
	// Visiting the tab clears its unseen-activity dot.
	s.unseenActivity = false
	m.textarea.SetValue(s.draft)
	m.textarea.CursorEnd()
	m.resize() // rebuilds the viewport content for this session
	// resize() calls refresh(), which jumps to the bottom; restore
	// the session's saved scroll position instead.
	maxOff := m.transcriptLen - m.viewport.Height
	if maxOff < 0 {
		maxOff = 0
	}
	off := s.scroll
	if off < 0 {
		off = 0
	}
	if off > maxOff {
		off = maxOff
	}
	m.viewport.YOffset = off
	// Piece 10: the restored position decides whether the
	// session was following the bottom.
	m.syncFollow()
}

// newSessionTab creates a new empty session and switches to it
// (ocd "session.new": ctrl+x n, the strip " + ", the tab menu).
func (m *Model) newSessionTab() {
	m.saveSession()
	m.nextID++
	id := fmt.Sprintf("s%d", m.nextID)
	cur := m.cur()
	s := newSession(id, cur.model, cur.mode)
	m.sessions = append(m.sessions, s)
	m.active = len(m.sessions) - 1
	m.textarea.Reset()
	m.loadSession()
	// ocd re-randomises the placeholder on every route change.
	m.rotatePlaceholder()
}

// switchSession activates the session with the given id, keeping
// each session's draft and scroll position.
func (m *Model) switchSession(id string) bool {
	for i := range m.sessions {
		if m.sessions[i].id == id {
			if i == m.active {
				return true
			}
			m.saveSession()
			m.active = i
			m.loadSession()
			// ocd re-randomises the placeholder on every route change.
			m.rotatePlaceholder()
			return true
		}
	}
	return false
}

// switchSessionIndex activates the session at the given index.
func (m *Model) switchSessionIndex(i int) bool {
	if i < 0 || i >= len(m.sessions) || i == m.active {
		return i >= 0 && i < len(m.sessions)
	}
	m.saveSession()
	m.active = i
	m.loadSession()
	// ocd re-randomises the placeholder on every route change.
	m.rotatePlaceholder()
	return true
}

// closeSession closes the tab at index i (ocd: middle-click on a
// tab, or the tab menu's Close). A human session is kept for the
// "Recently closed tabs" menu; a currently temporary client
// session is discarded with its history. At least one session
// always remains: closing the only tab opens a fresh empty one.
// The open-tab record is updated, so a closed human tab stays
// closed after a restart (its row stays in the store, so
// /sessions still lists it — close only drops the tab, delete
// drops the row).
func (m *Model) closeSession(i int) {
	if i < 0 || i >= len(m.sessions) {
		return
	}
	// A client tab's remote tasks end with the tab
	// (module_host.go); its queued local steers go with it too.
	m.discardInbox(&m.sessions[i])
	m.cancelModuleTasksForSession(m.sessions[i].id)
	if m.sessions[i].isTemporaryClientSession() {
		deleteRewindSession(m.sessions[i].id)
		setTodosForSession(m.sessions[i].id, nil)
	}
	if len(m.sessions) == 1 {
		m.saveSession()
		closed := m.sessions[0]
		if !closed.isTemporaryClientSession() {
			m.closed = appendClosed(m.closed, closed)
		}
		cur := m.sessions[0]
		m.nextID++
		m.sessions = []Session{newSession(fmt.Sprintf("s%d", m.nextID), cur.model, cur.mode)}
		m.active = 0
		m.textarea.Reset()
		m.loadSession()
		m.persistOpenTabs()
		return
	}
	closingActive := i == m.active
	if closingActive {
		m.saveSession()
	}
	if !m.sessions[i].isTemporaryClientSession() {
		m.closed = appendClosed(m.closed, m.sessions[i])
	}
	m.sessions = append(m.sessions[:i], m.sessions[i+1:]...)
	if i < m.active {
		m.active--
	} else if m.active >= len(m.sessions) {
		m.active = len(m.sessions) - 1
	}
	if closingActive {
		m.loadSession()
	}
	m.persistOpenTabs()
}

// closeOtherSessions closes every tab except the one at index
// keep, via closeSession — so each closed human tab joins the
// recently-closed list, temporary client tabs are discarded,
// and the open-tab record is updated the same way as a single
// close.
func (m *Model) closeOtherSessions(keep int) {
	if keep < 0 || keep >= len(m.sessions) {
		return
	}
	for i := len(m.sessions) - 1; i >= 0; i-- {
		if i != keep {
			m.closeSession(i)
		}
	}
}

// deleteSession removes the session entirely (ocd's session
// delete: the store drops it and the tab goes away; unlike closing,
// it is not kept for "Recently closed tabs"). Deleting the only
// session opens a fresh empty one. The session list dialog stays
// open; the caller clamps its selection.
func (m *Model) deleteSession(id string) {
	idx := -1
	for i := range m.sessions {
		if m.sessions[i].id == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		// Not a tab: a stored session listed in /sessions
		// (persist.go) but never opened as one. Deleting it
		// still drops the stored row, or the row would keep
		// showing in the list.
		DeletePersistedSession(m.sessionStore, id)
		deleteRewindSession(id)
		m.deleteArmed = ""
		return
	}
	// A client tab's remote tasks end with the tab
	// (module_host.go); its queued local steers go with it too.
	m.discardInbox(&m.sessions[idx])
	m.cancelModuleTasksForSession(id)
	// Deleting a durable session drops the stored row too, or
	// it would come back on the next startup (persist.go). A
	// currently temporary client session has no row to drop;
	// deleting its tab must not reach into any pre-policy row
	// that happens to share the id. Its rewind checkpoints go
	// with it (rewind.go).
	if !m.sessions[idx].isTemporaryClientSession() {
		DeletePersistedSession(m.sessionStore, id)
	}
	deleteRewindSession(id)
	setTodosForSession(id, nil)
	m.deleteArmed = ""
	if len(m.sessions) == 1 {
		m.saveSession()
		cur := m.sessions[0]
		m.nextID++
		m.sessions = []Session{newSession(fmt.Sprintf("s%d", m.nextID), cur.model, cur.mode)}
		m.active = 0
		m.textarea.Reset()
		m.loadSession()
		return
	}
	closingActive := idx == m.active
	if closingActive {
		m.saveSession()
	}
	m.sessions = append(m.sessions[:idx], m.sessions[idx+1:]...)
	if idx < m.active {
		m.active--
	} else if m.active >= len(m.sessions) {
		m.active = len(m.sessions) - 1
	}
	if closingActive {
		m.loadSession()
	}
}

// appendClosed keeps the last 10 closed sessions (ocd keeps 10 in
// the "Recently closed tabs" menu).
func appendClosed(closed []Session, s Session) []Session {
	closed = append(closed, s)
	if len(closed) > 10 {
		closed = closed[len(closed)-10:]
	}
	return closed
}

// --- tab layout ------------------------------------------------------------

// tabLayout ports ocd's adaptiveSessionTabLayout
// (crates/oc-tui/src/app/tabs.rs): TAB 22, MAX 32, MIN 8. It returns
// the first visible tab index and the width of each visible tab.
func tabLayout(n, active, avail int) (int, []int) {
	const tabW = 22
	const maxW = 32
	const minW = 8
	if n == 0 {
		return 0, nil
	}
	clamp := func(v, lo, hi int) int {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}
	visible := 1
	if avail >= tabW {
		visible = 1 + (avail-tabW)/minW
	}
	visible = clamp(visible, 1, n)
	start := 0
	content := avail
	for range 3 {
		if active+1 > visible {
			start = active + 1 - visible
		} else {
			start = 0
		}
		if start > n-visible {
			start = n - visible
		}
		before := start
		after := n - start - visible
		markers := 0
		if before > 0 {
			markers += len(fmt.Sprint(before)) + 2
		}
		if after > 0 {
			markers += len(fmt.Sprint(after)) + 2
		}
		content = avail - markers
		if content < 0 {
			content = 0
		}
		next := 1
		if content >= tabW {
			next = 1 + (content-tabW)/minW
		}
		next = clamp(next, 1, n)
		if next == visible {
			break
		}
		visible = next
	}
	widths := make([]int, visible)
	if content >= tabW*visible {
		total := content
		if total > maxW*visible {
			total = maxW * visible
		}
		each := total / visible
		rem := total % visible
		for i := range widths {
			widths[i] = each
			if i < rem {
				widths[i]++
			}
		}
	} else if visible == 1 {
		widths[0] = content
	} else {
		total := content
		inactive := (total - min(tabW, total)) / (visible - 1)
		if inactive < minW {
			inactive = minW
		}
		if inactive > tabW {
			inactive = tabW
		}
		for i := range widths {
			widths[i] = inactive
			if start+i == active {
				widths[i] = total - inactive*(visible-1)
				if widths[i] < 0 {
					widths[i] = 0
				}
			}
		}
	}
	return start, widths
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// tabGeometry is the strip layout used by both rendering and mouse
// hit-testing: the first visible tab, each visible tab's width, the
// x of the " + " button (-1 when there is none), and the marker
// widths on the left/right.
type tabGeometry struct {
	start  int
	widths []int
	plusX  int // x of the " + " button, -1 if absent
	leftW  int // width of the "‹n " marker, 0 if absent
}

// stripGeometry computes the tab strip layout for the current width.
// showPlus is whether the trailing " + " button is rendered (the
// session view); on home ocd reserves no room for it (show_plus is
// false when no session is current).
func (m Model) stripGeometry(showPlus bool) tabGeometry {
	w := m.width
	avail := w
	if showPlus {
		avail = w - 3 // room for the " + " button
	}
	start, widths := tabLayout(len(m.sessions), m.active, avail)
	g := tabGeometry{start: start, widths: widths, plusX: -1}
	if !showPlus {
		if start > 0 {
			g.leftW = len(fmt.Sprintf("‹%d ", start))
		}
		return g
	}
	plusX := 0
	if start > 0 {
		g.leftW = len(fmt.Sprintf("‹%d ", start))
		plusX += g.leftW
	}
	for _, wd := range widths {
		plusX += wd
	}
	if start+len(widths) < len(m.sessions) {
		plusX += len(fmt.Sprintf(" %d›", len(m.sessions)-start-len(widths)))
	}
	g.plusX = plusX
	return g
}

// tabHit maps a strip x coordinate to what was clicked: ("tab", i),
// ("close", i) for the tab's visible × (the last 2 cells, " ×",
// rendered by renderTab; clicking it closes the tab),
// ("plus", -1), or ("none", -1). The strip's shape depends on the
// view: the session view has the trailing " + ", the home strip
// does not (ocd: show_plus is false when no session is current).
func (m Model) tabHit(x int) (string, int) {
	showPlus := len(m.cur().messages) > 0
	g := m.stripGeometry(showPlus)
	if x < 0 {
		return "none", -1
	}
	if g.plusX >= 0 && x >= g.plusX && x < g.plusX+3 {
		return "plus", -1
	}
	cx := g.leftW
	for k, wd := range g.widths {
		if x >= cx && x < cx+wd {
			if wd >= 6 && x >= cx+wd-2 {
				return "close", g.start + k
			}
			return "tab", g.start + k
		}
		cx += wd
	}
	return "none", -1
}

// --- tab context menu ------------------------------------------------------

// tabMenu is ocd's right-click menu on a tab (tabs.rs
// tab_menu_items): New session / Rename / Copy session ID / Close /
// Close Others. Right-clicking the empty strip shows the
// recently-closed list.
// The menu opens at (x, y+1) and is at most the width of its
// longest item + 2. It opens with no selection (ocd highlights a
// row only on hover or keyboard); sel is -1 until then.
type tabMenu struct {
	x, y    int
	session int // session index, -1 for the empty-strip menu
	sel     int // selected row, -1 = none
}

type tabMenuItem struct {
	label     string
	enabled   bool
	action    string // "new", "rename", "copy-id", "close", "close-others", "reopen:<id>", ""
	sessionID string
}

// tabMenuItems builds the menu rows for the open tab menu.
func (m Model) tabMenuItems() []tabMenuItem {
	if m.tabMenu == nil {
		return nil
	}
	if m.tabMenu.session < 0 {
		items := []tabMenuItem{{label: "Recently closed tabs", enabled: false}}
		if len(m.closed) == 0 {
			items = append(items, tabMenuItem{label: "No recently closed tabs", enabled: false})
		} else {
			for i := len(m.closed) - 1; i >= 0; i-- {
				s := m.closed[i]
				items = append(items, tabMenuItem{label: s.title, enabled: true, action: "reopen", sessionID: s.id})
			}
		}
		return items
	}
	return []tabMenuItem{
		{label: "New session", enabled: true, action: "new"},
		{label: "Rename", enabled: true, action: "rename"},
		{label: "Copy session ID", enabled: true, action: "copy-id"},
		{label: "Close", enabled: true, action: "close"},
		{label: "Close Others", enabled: true, action: "close-others"},
	}
}

// tabMenuRows renders the menu overlay rows (dialog background,
// hovered row on the selected background, like ocd's draw_tab_menu).
func (m Model) tabMenuRows() []string {
	items := m.tabMenuItems()
	if len(items) == 0 {
		return nil
	}
	w := m.tabMenuWidth()
	var rows []string
	for i, it := range items {
		fg := fgBase
		if !it.enabled {
			fg = fgMuted
		}
		bg := dialogBG
		if i == m.tabMenu.sel && it.enabled {
			bg = selectedBG
		}
		style := lipgloss.NewStyle().Foreground(fg).Background(bg)
		label := " " + it.label
		rows = append(rows, style.Render(label+strings.Repeat(" ", maxInt(0, w-lipgloss.Width(label)))))
	}
	return rows
}

// tabMenuWidth is the menu width in cells.
func (m Model) tabMenuWidth() int {
	items := m.tabMenuItems()
	w := 20
	for _, it := range items {
		if len([]rune(it.label))+2 > w {
			w = len([]rune(it.label)) + 2
		}
	}
	return w
}

// runTabMenuAction runs the selected menu item. Copy session ID is
// visual-only in stage 1 (no clipboard yet): it just closes the
// menu. With no selection (sel -1), Enter does nothing.
func (m *Model) runTabMenuAction() tea.Cmd {
	items := m.tabMenuItems()
	if m.tabMenu == nil || m.tabMenu.sel < 0 || m.tabMenu.sel >= len(items) {
		return nil
	}
	it := items[m.tabMenu.sel]
	sess := -1
	if m.tabMenu != nil {
		sess = m.tabMenu.session
	}
	m.tabMenu = nil
	switch it.action {
	case "new":
		m.newSessionTab()
	case "rename":
		// The tab menu's Rename opens the same rename prompt as
		// the session list's ctrl+r (ocd: session.rename).
		if sess >= 0 {
			m.openRenameDialogFor(sess)
		}
	case "close":
		if sess >= 0 {
			m.closeSession(sess)
		}
	case "close-others":
		if sess >= 0 {
			m.closeOtherSessions(sess)
		}
	case "reopen":
		for i := range m.closed {
			if m.closed[i].id == it.sessionID {
				s := m.closed[i]
				m.saveSession()
				m.sessions = append(m.sessions, s)
				m.active = len(m.sessions) - 1
				m.closed = append(m.closed[:i], m.closed[i+1:]...)
				m.textarea.Reset()
				m.loadSession()
				break
			}
		}
	}
	// Closing a client tab may have started the next queued
	// remote task; its wait command rides back here.
	return m.takePendingModuleCmd()
}
