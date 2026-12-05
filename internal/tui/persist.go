package tui

import (
	"path/filepath"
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
//     persistSession, then deliverInbox (inbox.go) for the steer.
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
//     The restore is scoped to the launch directory (Tabs Scope
//     "current directory", the default): each stored session
//     records the directory it was saved from, and startup
//     reopens only that directory's tabs, or a fresh tab when
//     the directory has none. A session with no recorded
//     directory (stored before directories were recorded) is
//     never auto-restored.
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
// sessions.db on Windows), next to model.json / providers.json /
// state.json (configDir in configdir.go). "" when no config dir exists.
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

// PersistSession saves one TUI session (row + full transcript) to
// the store. Sessions with the old in-memory ids ("s1", "s2", …)
// are skipped: they have no durable identity yet — the
// integration step gives them one before the first save.
func PersistSession(st *store.Store, s Session) error {
	if st == nil || !isDurableSessionID(s.id) {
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
	return rowsToSession(row, msgs), nil
}

// ListPersistedSessions returns every stored session, newest
// updated first, with preview + message count (for the session
// list dialog).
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

// loadPersistedSessions rebuilds the tab strip from the store.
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
// Tabs are per directory (the Tabs Scope "current directory",
// the default): only sessions that belong to the launch
// directory come back, so launching from another project does
// not reopen the last conversation globally — it reopens that
// project's own tabs, or a fresh tab when the project has none.
// With Tabs Scope "global" the restore is unscoped, as before.
// A session with no recorded directory (stored before directories
// were recorded) is never auto-restored: it belongs to no
// directory, so a directory with no tagged session starts a
// clean chat even when legacy rows exist. The row stays in the
// store and comes back with Tabs Scope "global".
func (m *Model) loadPersistedSessions() {
	list, err := ListPersistedSessions(m.sessionStore)
	if err != nil || len(list) == 0 {
		return
	}
	if openIDs, activeID, ok := loadOpenTabsFor(m.cwd, m.sessAll); ok {
		byID := map[string]store.SessionSummary{}
		for _, s := range list {
			byID[s.ID] = s
		}
		var loaded []Session
		for _, id := range openIDs {
			sum, exists := byID[id]
			if !exists || sum.MessageCount == 0 {
				continue
			}
			if m.sessAll || sessionDirMatches(sum.Directory, m.cwd) {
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
		if m.ready {
			m.loadSession()
		}
		return
	}
	var loaded []Session
	for i := len(list) - 1; i >= 0; i-- { // oldest first
		if list[i].MessageCount == 0 {
			continue
		}
		if !m.sessAll && !sessionDirMatches(list[i].Directory, m.cwd) {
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
	if m.ready {
		m.loadSession()
	}
}

// sessionDirMatches reports whether a stored session belongs to
// the launch directory: an exact match after cleaning. A session
// with no recorded directory (stored before directories were
// recorded) belongs to no directory, so it is never auto-restored
// on startup — otherwise one legacy chat would reopen in every
// directory. The row stays in the store: Tabs Scope "global"
// restores it, and the first save after that records the
// directory.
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
	if m.sessionStore == nil {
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

// persistAllSessions saves every open tab with a transcript (ocd
// only persists a session once it has a message). Used on quit.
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
		if isDurableSessionID(m.sessions[i].id) {
			ids = append(ids, m.sessions[i].id)
		}
	}
	active := ""
	if isDurableSessionID(m.cur().id) {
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
	row := store.SessionRow{
		ID:          s.id,
		Title:       s.title,
		CustomTitle: s.customTitle,
		Model:       s.model,
		Mode:        s.mode,
		Directory:   s.dir,
		Created:     s.created,
		Updated:     time.Now(),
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
	}
	for _, mr := range msgs {
		s.messages = append(s.messages, rowToMessage(mr))
	}
	return s
}

// rowToMessage maps one store row back to a TUI Message.
func rowToMessage(mr store.MessageRow) Message {
	m := Message{
		Role:       mr.Role,
		Title:      mr.Title,
		Body:       mr.Body,
		Detail:     mr.Detail,
		toolCallID: mr.ToolCallID,
		Patch:      mr.Patch,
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
