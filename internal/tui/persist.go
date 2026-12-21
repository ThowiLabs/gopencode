package tui

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/image"
	"github.com/ThowiLabs/gopencode/internal/openai"
	"github.com/ThowiLabs/gopencode/internal/store"
)

// Session persistence adapter: maps the TUI's in-memory Session /
// Message (session.go, model.go) to the durable rows of
// internal/store (SQLite, opencode's session_v2 / session_message
// shape). The wiring lives here too (phase 2 part 2):
//
//   - Startup: NewWithPersistence (main.go) opens the store and
//     rebuilds the tab strip from it (loadPersistedSessions).
//     New stays in-memory only, so tests never touch the disk.
//   - Turn end: the "done" handler in agent.go calls
//     persistSession, then persistOpenTabs (so the tab is
//     registered at turn end, not only on a clean quit —
//     an abrupt close afterwards still restores it), then
//     deliverInbox (inbox.go) for the steer. submit()
//     (model.go) saves the user's message before the turn
//     runs, and the error / interrupted / cancelled handlers
//     save the failed turn, so nothing waits for the next
//     clean turn end or quit to reach the store.
//   - New session (newSessionTab in session.go): the tab keeps its
//     in-memory id ("s1", "s2", …) until its first save, when
//     persistSession gives it a durable one.
//   - Rename (renameSubmit): RenamePersistedSession.
//   - Delete (deleteSession): DeletePersistedSession.
//   - Quit (ctrl+c / /quit, and every tea.Quit path): main.go
//     calls SaveSessions on the final model, which persists every
//     open tab and closes the store (WAL checkpoint) before the
//     process exits. It also records the open tabs in
//     settings.json ("openTabs", prefs.go), so startup restores
//     only the tabs that were still open — a tab closed before
//     quitting stays closed. closeSession records the list too,
//     so a crash after closing does not resurrect the tab either.
//     The restore is always scoped to the launch directory:
//     each stored session records the directory it was saved
//     from, and startup reopens only that directory's tabs, or
//     a fresh tab when the directory has none. A session with no
//     recorded directory (stored before directories were
//     recorded) is never auto-restored.
//   - Recently closed tabs (m.closed): they are NOT persisted;
//     reopening one re-saves it under its durable id, which is
//     still in the database (close only drops the tab, delete
//     drops the row).
//
// A store failure at any of these points must never break the TUI:
// it is recorded as a discreet warning (m.persistWarn, shown in
// the status strip) and the in-memory session keeps working (the
// same rule ocd's ModelPrefs follows for a damaged model.json).

// DefaultSessionsDBPath is the sessions database path:
// ~/.gopencode/sessions.db (%USERPROFILE%\.gopencode\
// sessions.db on Windows), next to model.json / providers.json
// (configDir in configdir.go). "" when no config dir exists.
func DefaultSessionsDBPath() string {
	if d := configDir(); d != "" {
		return filepath.Join(d, "sessions.db")
	}
	return ""
}

// OpenSessionStore opens the sessions database at path, or at the
// default path when path is "".
func OpenSessionStore(path string) (*store.Store, error) {
	if path == "" {
		path = DefaultSessionsDBPath()
	}
	return store.Open(path)
}

// CloseSessionStore closes the database; nil-safe.
func CloseSessionStore(st *store.Store) error {
	if st == nil {
		return nil
	}
	return st.Close()
}

// NewDurableSessionID mints an opencode-shaped durable id
// ("ses_" + descending identifier) for a new session tab.
func NewDurableSessionID() string { return store.NewSessionID() }

// clientSessionsPersist is the single policy switch for
// sessions created for external clients. It is false for now:
// those sessions are temporary and separate from the human's
// durable sessions — never written to sessions.db, never put
// in openTabs, never restored or listed in /sessions, and gone
// when closed or when gopencode exits. Persistence is planned
// later; the origin marking, store columns and restore/list
// machinery deliberately stay intact so enabling it is this
// switch (plus tests/docs), not a rewrite. A client acting in
// the human's own window is unaffected either way: that human
// session persists, green client rows included.
const clientSessionsPersist = false

// isClientSession reports whether s was created for an
// external client. Origin fields count as well as clientOwned
// so a pre-policy stored client row, if it ever reaches memory,
// is classified the same way. A human session containing
// green client messages has neither mark and stays human.
func (s Session) isClientSession() bool {
	return s.clientOwned || s.OriginClient != "" || s.OriginReported != "" ||
		s.OriginKind != "" || s.OriginID != ""
}

// isTemporaryClientSession applies the current policy above.
func (s Session) isTemporaryClientSession() bool {
	return !clientSessionsPersist && s.isClientSession()
}

// storedClientOrigin is isClientSession for a store row: any
// origin mark means the row was a client's session. Rows with
// no origin (including legacy rows written before origin
// existed) are the human's.
func storedClientOrigin(origin store.Origin) bool {
	return origin.Client != "" || origin.Reported != "" || origin.Kind != "" || origin.ID != ""
}

// storedSessionVisible applies the policy to restore/list:
// while client sessions are temporary, pre-policy client rows
// are hidden — never deleted — and human/origin-less rows
// behave exactly as before.
func storedSessionVisible(origin store.Origin) bool {
	return clientSessionsPersist || !storedClientOrigin(origin)
}

// PersistSession saves one TUI session (row + full transcript) to
// the store. Sessions with the old in-memory ids ("s1", "s2", …)
// are skipped: they have no durable identity yet — the
// integration step gives them one before the first save.
func PersistSession(st *store.Store, s Session) error {
	if st == nil || !isDurableSessionID(s.id) || s.isTemporaryClientSession() {
		return nil
	}
	row, msgs := sessionToRows(s)
	return st.SaveSession(row, msgs)
}

// LoadPersistedSession loads one stored session back into a TUI
// Session (transcript, model, mode, title, created). Draft, scroll
// and busy state are runtime-only and come back empty/idle, like a
// freshly opened tab in ocd.
func LoadPersistedSession(st *store.Store, id string) (Session, error) {
	row, msgs, err := st.LoadSession(id)
	if err != nil {
		return Session{}, err
	}
	s := rowsToSession(row, msgs)
	// Seed the handler's live copy, so the next todowrite in
	// this session starts from the restored list.
	setTodosForSession(s.id, s.todos)
	return s, nil
}

// ListPersistedSessions returns every stored session, newest
// updated first, with preview + message count. Callers that
// restore or list for the human apply storedSessionVisible;
// the raw list stays complete so pre-policy client rows are
// hidden, not destroyed.
func ListPersistedSessions(st *store.Store) ([]store.SessionSummary, error) {
	if st == nil {
		return nil, nil
	}
	return st.ListSessions()
}

// RenamePersistedSession renames a stored session (and marks it
// custom, so the list shows just the title).
func RenamePersistedSession(st *store.Store, id, title string) error {
	if st == nil {
		return nil
	}
	return st.RenameSession(id, title)
}

// DeletePersistedSession deletes a stored session and its messages.
func DeletePersistedSession(st *store.Store, id string) error {
	if st == nil || !isDurableSessionID(id) {
		return nil
	}
	return st.DeleteSession(id)
}

// isDurableSessionID reports whether id is a stored id ("ses_…")
// rather than one of the old in-memory ids ("s1", "s2", …).
func isDurableSessionID(id string) bool {
	return len(id) > 4 && id[:4] == "ses_"
}

// --- lifecycle wiring (phase 2 part 2) -----------------------------------

// NewWithPersistence builds the model and opens the session store
// at path (the default sessions.db when path is ""), rebuilding
// the tab strip from the persisted sessions. When the store cannot
// be opened — disk or permission failure — the model still works
// in memory and records a discreet warning (m.persistWarn); the
// app never crashes over storage. New (the plain constructor)
// stays in-memory only, so tests and the stage-1 skeleton never
// touch the disk.
func NewWithPersistence(cwd, path string) Model {
	m := New(cwd)
	m.openSessionStore(path)
	return m
}

// openSessionStore opens the store at path (default when "") and
// loads the persisted sessions into the tab strip. On failure the
// store stays nil (in-memory only) and a warning is recorded.
func (m *Model) openSessionStore(path string) {
	st, err := OpenSessionStore(path)
	if err != nil {
		m.sessionStore = nil
		m.persistWarn = "sessions not saved (storage unavailable)"
		return
	}
	m.sessionStore = st
	m.persistWarn = ""
	m.loadPersistedSessions()
	// Rewind data for sessions that no longer exist is dropped
	// (rewind.go): the keep set is the loaded sessions plus the
	// recently closed tabs, which may be reopened.
	keep := map[string]bool{}
	for i := range m.sessions {
		keep[m.sessions[i].id] = true
	}
	for i := range m.closed {
		keep[m.closed[i].id] = true
	}
	pruneRewindSessions(keep)
}

// loadPersistedSessions rebuilds the human tab strip from the
// store. While clientSessionsPersist is false, stored client
// rows are skipped in both branches (hidden, not deleted), so
// a relaunch never brings client tabs back.
//
// When the open-tab record exists (settings.json "openTabs",
// prefs.go), only the tabs that were open at quit come back, in
// strip order, with the recorded active tab active. A tab closed
// before quitting is not in the record, so it stays closed —
// its row is still in the store (close only drops the tab), so
// /sessions still lists it. Without a record (a pre-fix install)
// every stored session with a transcript becomes a tab, oldest
// first, the most recently updated one active, as before.
// Sessions without messages stay out (ocd only persists a session
// once it has a message; an empty row is a fresh home tab). A
// session that fails to load is skipped, never fatal. With
// nothing stored, the fresh "New session" tab from New stays.
//
// Tabs are always per directory: only sessions that belong to
// the launch directory come back, so launching from another
// project does not reopen the last conversation globally — it
// reopens that project's own tabs, or a fresh tab when the
// project has none. There is no setting that changes this.
// A session with no recorded directory (stored before directories
// were recorded) is never auto-restored: it belongs to no
// directory, so a directory with no tagged session starts a
// clean chat even when legacy rows exist. The row stays in the
// store, untouched.
func (m *Model) loadPersistedSessions() {
	list, err := ListPersistedSessions(m.sessionStore)
	if err != nil || len(list) == 0 {
		return
	}
	if openIDs, activeID, ok := loadOpenTabsFor(m.cwd); ok {
		byID := map[string]store.SessionSummary{}
		for _, s := range list {
			byID[s.ID] = s
		}
		var loaded []Session
		for _, id := range openIDs {
			sum, exists := byID[id]
			if !exists || sum.MessageCount == 0 || !storedSessionVisible(sum.Origin) {
				continue
			}
			if sessionDirMatches(sum.Directory, m.cwd) {
				s, err := LoadPersistedSession(m.sessionStore, id)
				if err != nil {
					continue
				}
				loaded = append(loaded, s)
			}
		}
		if len(loaded) == 0 {
			return
		}
		m.sessions = loaded
		// The recorded active tab stays active when it belongs
		// to this directory; otherwise the most recently
		// updated restored tab is active.
		m.active = len(loaded) - 1
		newest := -1
		for i := range loaded {
			if loaded[i].id == activeID {
				m.active = i
				newest = -2
				break
			}
			if newest < 0 || byID[loaded[i].id].Updated.After(byID[loaded[newest].id].Updated) {
				newest = i
			}
		}
		if newest >= 0 {
			m.active = newest
		}
		m.textarea.Reset()
		m.sessions[m.active].unseenActivity = false
		if m.ready {
			m.loadSession()
		}
		return
	}
	var loaded []Session
	for i := len(list) - 1; i >= 0; i-- { // oldest first
		if list[i].MessageCount == 0 || !storedSessionVisible(list[i].Origin) {
			continue
		}
		if !sessionDirMatches(list[i].Directory, m.cwd) {
			continue
		}
		s, err := LoadPersistedSession(m.sessionStore, list[i].ID)
		if err != nil {
			continue
		}
		loaded = append(loaded, s)
	}
	if len(loaded) == 0 {
		return
	}
	m.sessions = loaded
	m.active = len(loaded) - 1
	m.textarea.Reset()
	m.sessions[m.active].unseenActivity = false
	if m.ready {
		m.loadSession()
	}
}

// sessionListEntry is one /sessions row: a restored tab, or a
// stored session that is not a tab.
type sessionListEntry struct {
	id      string
	label   string
	marker  bool   // the active tab
	preview string // first user message, for the search filter
}

// sessionListEntries builds the /sessions rows (dialog_model.go):
// human sessions only while client sessions are temporary —
// open human tabs first, most recent first, then stored human
// sessions of this directory that are not open as tabs. A human
// tab closed on purpose stays closed on startup, but it is
// still listed here and can be reopened. A stored session with
// no recorded directory (stored before directories were
// recorded) is listed too: it predates directory tagging and
// could belong to any directory. Stored sessions of other
// directories are not listed, and pre-policy client-origin
// rows are hidden without being deleted. Sessions with no
// messages are skipped (ocd only persists a session once it has
// a message). q is the typed filter, already lower-cased: a row
// matches when its title or message text contains it.
func (m *Model) sessionListEntries(q string) []sessionListEntry {
	var out []sessionListEntry
	seen := map[string]bool{}
	for i := len(m.sessions) - 1; i >= 0; i-- {
		s := m.sessions[i]
		if len(s.messages) == 0 || s.isTemporaryClientSession() {
			continue
		}
		if q != "" && !sessionMatchesQuery(s, q) {
			continue
		}
		seen[s.id] = true
		out = append(out, sessionListEntry{
			id:     s.id,
			label:  s.displayTitle(),
			marker: i == m.active,
		})
	}
	list, err := ListPersistedSessions(m.sessionStore)
	if err != nil {
		return out
	}
	for _, sum := range list { // newest updated first
		if seen[sum.ID] || sum.MessageCount == 0 || !storedSessionVisible(sum.Origin) {
			continue
		}
		// Another directory's session stays out; an
		// untagged legacy session is listed everywhere
		// until it is opened from one (openStoredSession).
		if sum.Directory != "" && !sessionDirMatches(sum.Directory, m.cwd) {
			continue
		}
		label := storedSessionDisplayTitle(sum)
		if q != "" && !strings.Contains(strings.ToLower(label), q) &&
			!strings.Contains(strings.ToLower(sum.Preview), q) {
			continue
		}
		out = append(out, sessionListEntry{
			id:      sum.ID,
			label:   label,
			preview: sum.Preview,
		})
	}
	return out
}

// storedSessionDisplayTitle is displayTitle for a stored row
// (session.go): the custom title when renamed, else "New
// session - <ISO created>".
func storedSessionDisplayTitle(sum store.SessionSummary) string {
	if sum.CustomTitle {
		return sum.Title
	}
	return sum.Title + " - " + sum.Created.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

// openStoredSession opens a stored session that is not a tab
// (/sessions): it becomes a tab, the active one, and is
// registered in the open-tab record for this directory. A
// legacy session with no recorded directory is tagged with
// this directory on open, so it is registered and restored
// like any session of this directory afterwards. A session
// the user never opens is never re-tagged.
func (m *Model) openStoredSession(id string) bool {
	if m.sessionStore == nil {
		return false
	}
	s, err := LoadPersistedSession(m.sessionStore, id)
	if err != nil || s.isTemporaryClientSession() {
		// A pre-policy client row stays hidden while client
		// sessions are temporary; it is not deleted.
		return false
	}
	if s.dir == "" {
		s.dir = m.cwd
		m.persistSession(&s)
	}
	m.saveSession()
	m.sessions = append(m.sessions, s)
	m.active = len(m.sessions) - 1
	m.textarea.Reset()
	m.loadSession()
	// ocd re-randomises the placeholder on every route change.
	m.rotatePlaceholder()
	m.persistOpenTabs()
	return true
}

// sessionDirMatches reports whether a stored session belongs to
// the launch directory: an exact match after cleaning. A session
// with no recorded directory (stored before directories were
// recorded) belongs to no directory, so it is never auto-restored
// on startup — otherwise one legacy chat would reopen in every
// directory. The row stays in the store, untouched.
func sessionDirMatches(dir, cwd string) bool {
	if dir == "" {
		return false
	}
	return filepath.Clean(dir) == filepath.Clean(cwd)
}

// persistSession saves one session to the store, giving a legacy
// in-memory id ("s1", "s2", …) a durable one first, so the first
// save is also the migration. It never fails the TUI: a store
// error is recorded as a discreet warning (m.persistWarn) and
// cleared on the next successful save. A nil store is a no-op.
func (m *Model) persistSession(s *Session) {
	if m.sessionStore == nil || s == nil || s.isTemporaryClientSession() {
		return
	}
	// The session belongs to the directory it is saved from
	// (usually the launch directory): the first save records
	// it, so startup can restore only this directory's tabs.
	if s.dir == "" {
		s.dir = m.cwd
	}
	if !isDurableSessionID(s.id) {
		oldID := s.id
		s.id = NewDurableSessionID()
		// The id migration renames the session: its background
		// jobs (background.go) still carry the old id, so move
		// them, or /background would list nothing and the
		// completion notice would miss its session. The same
		// move applies to its rewind checkpoints (rewind.go):
		// the directory is renamed first, then the running
		// turn's tracker is repointed at the new id.
		if m.bgJobs != nil {
			m.bgJobs.renameSession(oldID, s.id)
		}
		renameRewindSession(oldID, s.id)
		// The todo handler's live copy is keyed by session id
		// too: move it, or the next turn's todowrite would
		// start from an empty list under the new id.
		setTodosForSession(s.id, todosForSession(oldID))
		if s.rewindTurn != nil {
			s.rewindTurn.setSessionID(s.id)
		}
	}
	if err := PersistSession(m.sessionStore, *s); err != nil {
		m.persistWarn = "sessions not saved (storage error)"
		return
	}
	m.persistWarn = ""
}

// persistAllSessions saves every durable open tab with a
// transcript (ocd only persists a session once it has a
// message); temporary client tabs are skipped by persistSession.
// Used on quit.
func (m *Model) persistAllSessions() {
	for i := range m.sessions {
		if len(m.sessions[i].messages) == 0 {
			continue
		}
		m.persistSession(&m.sessions[i])
	}
}

// persistOpenTabs records the open tabs (durable ids, tab-strip
// order) and the active tab in settings.json, so startup restores
// exactly these tabs and a closed tab stays closed. Only durable
// ids are recorded: a tab with no messages yet has no stored row
// and nothing to restore. No-op without a session store (the
// in-memory model in tests, or a store that failed to open —
// then no tab was restored either, so there is nothing to
// record). The entry is per launch directory (saveOpenTabsForDir):
// quitting from one directory must not wipe another's tabs.
func (m *Model) persistOpenTabs() {
	if m.sessionStore == nil {
		return
	}
	ids := []string{}
	for i := range m.sessions {
		if isDurableSessionID(m.sessions[i].id) && !m.sessions[i].isTemporaryClientSession() {
			ids = append(ids, m.sessions[i].id)
		}
	}
	active := ""
	if isDurableSessionID(m.cur().id) && !m.cur().isTemporaryClientSession() {
		active = m.cur().id
	}
	saveOpenTabsForDir(m.cwd, ids, active)
}

// SaveSessions persists every open tab and closes the session
// store — the quit path (main.go calls it on the final model
// after the program exits, so it covers every tea.Quit path:
// ctrl+c, /quit, /exit). Safe with no store open.
func (m *Model) SaveSessions() {
	m.persistAllSessions()
	// The ids migrated above, so the open-tab record now holds
	// the durable ids of exactly the tabs still open.
	m.persistOpenTabs()
	if m.sessionStore != nil {
		_ = CloseSessionStore(m.sessionStore)
		m.sessionStore = nil
	}
}

// sessionToRows maps a TUI Session to a store row + message rows.
func sessionToRows(s Session) (store.SessionRow, []store.MessageRow) {
	// The current todo list rides on the session row. A session
	// that never had the field set (built by hand, or restored
	// from a pre-todos row) derives it from the transcript's
	// latest completed todowrite, so the first save records it.
	todos := s.todos
	if todos == nil {
		todos, _ = sessionTodosFromMessages(s.messages)
	}
	row := store.SessionRow{
		ID:          s.id,
		Title:       s.title,
		CustomTitle: s.customTitle,
		Model:       s.model,
		Mode:        s.mode,
		Directory:   s.dir,
		Origin:      store.Origin{Kind: s.OriginKind, Client: s.OriginClient, Reported: s.OriginReported, ID: s.OriginID},
		Created:     s.created,
		Updated:     time.Now(),
	}
	for _, t := range todos {
		row.Todos = append(row.Todos, store.Todo{Content: t.Content, Status: t.Status})
	}
	if s.goal != nil {
		row.Goal = &store.Goal{
			Text: s.goal.Text, Status: s.goal.Status, Budget: s.goal.Budget,
			RoundsUsed: s.goal.RoundsUsed, Continuations: s.goal.Continuations,
			Summary: s.goal.Summary, Evidence: s.goal.Evidence,
			BlockReason: s.goal.BlockReason,
		}
	}
	msgs := make([]store.MessageRow, 0, len(s.messages))
	for _, m := range s.messages {
		msgs = append(msgs, messageToRow(m))
	}
	return row, msgs
}

// messageToRow maps one TUI Message to a store row, including the
// tool calls (needed to rebuild the agent history) and the
// edit/patch diff (Patch + Files).
func messageToRow(m Message) store.MessageRow {
	row := store.MessageRow{
		Role:       m.Role,
		Title:      m.Title,
		Body:       m.Body,
		Detail:     m.Detail,
		ToolCallID: m.toolCallID,
		Patch:      m.Patch,
		Origin:     store.Origin{Kind: m.OriginKind, Client: m.OriginClient},
	}
	for _, tc := range m.toolCalls {
		row.ToolCalls = append(row.ToolCalls, store.ToolCall{
			ID:   tc.ID,
			Type: tc.Type,
			Function: store.FunctionCall{
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			},
		})
	}
	for _, f := range m.Files {
		row.Files = append(row.Files, store.DiffFile{
			Path:      f.path,
			Status:    f.status,
			Patch:     f.patch,
			Additions: f.additions,
			Deletions: f.deletions,
		})
	}
	for _, img := range m.Images {
		row.Images = append(row.Images, store.StoredImage{
			Name:   img.Name,
			Path:   img.Path,
			MIME:   img.MIME,
			Data:   img.Data,
			Width:  img.Width,
			Height: img.Height,
			Bytes:  img.Bytes,
		})
	}
	return row
}

// rowsToSession maps a store row + message rows back to a TUI
// Session. The footer messages ("Build · <model>") are part of the
// transcript and round-trip like any other message.
func rowsToSession(row store.SessionRow, msgs []store.MessageRow) Session {
	s := Session{
		id:          row.ID,
		title:       row.Title,
		customTitle: row.CustomTitle,
		model:       row.Model,
		mode:        row.Mode,
		dir:         row.Directory,
		created:     row.Created,
		clientOwned: storedClientOrigin(row.Origin),
		// Origin is preserved in the mapping even while the
		// policy keeps such rows out of restore/list, so the
		// future persistence switch needs no remapping. If a
		// client row is loaded then, it starts unseen; the
		// restored active tab is cleared by loadSession /
		// loadPersistedSessions.
		OriginClient:   row.Origin.Client,
		OriginReported: row.Origin.Reported,
		OriginKind:     row.Origin.Kind,
		OriginID:       row.Origin.ID,
		unseenActivity: storedClientOrigin(row.Origin),
	}
	for _, mr := range msgs {
		s.messages = append(s.messages, rowToMessage(mr))
	}
	// Each completed todowrite row gets its list snapshot back
	// from the call's persisted arguments, so its "# Todos"
	// block renders after a reload exactly as it did live.
	restoreTodoSnapshots(s.messages)
	for _, t := range row.Todos {
		s.todos = append(s.todos, todoItem{Content: t.Content, Status: t.Status})
	}
	if row.Goal != nil {
		s.goal = &goalState{
			Text: row.Goal.Text, Status: row.Goal.Status, Budget: row.Goal.Budget,
			RoundsUsed: row.Goal.RoundsUsed, Continuations: row.Goal.Continuations,
			Summary: row.Goal.Summary, Evidence: row.Goal.Evidence,
			BlockReason: row.Goal.BlockReason,
		}
		// A mission stored as active was interrupted by the
		// restart (no turn is running now): it restores paused,
		// so /goal resume is the explicit way back in and a
		// normal message is not silently gated.
		if s.goal.Status == "active" {
			s.goal.Status = "paused"
		}
	}
	if len(s.todos) == 0 {
		// No list on the row: a session stored before todos
		// persisted (the field missing or empty) rebuilds its
		// current list from the transcript's latest completed
		// todowrite (ocd's sessionTodos). A cleared list
		// derives empty the same way.
		if todos, found := sessionTodosFromMessages(s.messages); found {
			s.todos = todos
		}
	}
	return s
}

// restoreTodoSnapshots stamps each completed todowrite row with
// the list its call wrote, parsed from the matching assistant
// tool call's arguments.
func restoreTodoSnapshots(messages []Message) {
	argsByID := map[string]string{}
	for _, msg := range messages {
		for _, tc := range msg.toolCalls {
			if tc.Function.Name == "todowrite" {
				argsByID[tc.ID] = tc.Function.Arguments
			}
		}
	}
	for i := range messages {
		msg := &messages[i]
		if msg.Role != "tool" || msg.Title != "todowrite" || !todoWriteSucceeded(msg.Detail) {
			continue
		}
		if todos, ok := parseTodoArgs(argsByID[msg.toolCallID]); ok {
			msg.Todos = todos
		}
	}
}

// sessionTodosFromMessages is the session's current todo list
// derived from the transcript: the list of the latest completed
// todowrite call (ocd's sessionTodos). found is false when no
// todowrite ever completed.
func sessionTodosFromMessages(messages []Message) (todos []todoItem, found bool) {
	for _, msg := range messages {
		if msg.Role == "tool" && msg.Title == "todowrite" && todoWriteSucceeded(msg.Detail) && msg.Todos != nil {
			todos, found = msg.Todos, true
		}
	}
	if found {
		return todos, true
	}
	// Rows that never went through restoreTodoSnapshots (a live
	// session built by hand): parse the calls directly.
	argsByID := map[string]string{}
	for _, msg := range messages {
		for _, tc := range msg.toolCalls {
			if tc.Function.Name == "todowrite" {
				argsByID[tc.ID] = tc.Function.Arguments
			}
		}
	}
	for _, msg := range messages {
		if msg.Role != "tool" || msg.Title != "todowrite" || !todoWriteSucceeded(msg.Detail) {
			continue
		}
		if parsed, ok := parseTodoArgs(argsByID[msg.toolCallID]); ok {
			todos, found = parsed, true
		}
	}
	return todos, found
}

// rowToMessage maps one store row back to a TUI Message.
func rowToMessage(mr store.MessageRow) Message {
	m := Message{
		Role:         mr.Role,
		Title:        mr.Title,
		Body:         mr.Body,
		Detail:       mr.Detail,
		toolCallID:   mr.ToolCallID,
		Patch:        mr.Patch,
		OriginClient: mr.Origin.Client,
		OriginKind:   mr.Origin.Kind,
	}
	for _, tc := range mr.ToolCalls {
		m.toolCalls = append(m.toolCalls, openai.ToolCall{
			ID:   tc.ID,
			Type: tc.Type,
			Function: openai.FunctionCall{
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			},
		})
	}
	for _, f := range mr.Files {
		m.Files = append(m.Files, diffFile{
			path:      f.Path,
			status:    f.Status,
			patch:     f.Patch,
			additions: f.Additions,
			deletions: f.Deletions,
		})
	}
	for _, img := range mr.Images {
		m.Images = append(m.Images, image.AttachedImage{
			Name:   img.Name,
			Path:   img.Path,
			MIME:   img.MIME,
			Data:   img.Data,
			Width:  img.Width,
			Height: img.Height,
			Bytes:  img.Bytes,
		})
	}
	return m
}
