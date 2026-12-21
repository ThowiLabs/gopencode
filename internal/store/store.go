// Package store is gopencode's durable session storage: a pure-Go
// SQLite database (modernc.org/sqlite, no CGO) that ports opencode's
// session persistence (packages/core/src/session/sql.ts, store.ts):
//
//   - opencode keeps sessions in a `session_v2` table (id, title,
//     model JSON, timestamps, ...) and their messages in
//     `session_message` (session_id, seq, type, data JSON) with a
//     unique (session_id, seq) index, ordered by time_updated.
//   - session ids are `ses_` + a descending identifier (packages/
//     schema/src/session-id.ts + identifier.ts): 12 hex chars of the
//     bit-inverted millisecond timestamp (so newer ids sort first)
//     plus 14 random base62 chars.
//
// gopencode keeps the same shape, trimmed to what the TUI stores
// today: sessions (id, title, custom title, model, mode,
// directory, todos JSON, origin JSON, created, updated) and
// messages (session_id, seq order, role, title, body, detail,
// tool_call_id, tool_calls JSON, patch, files JSON, origin JSON).
// Tables the original has for other subsystems (inbox, compaction,
// blobs, instructions) are out of scope here; they get their own
// tables when those pieces land.
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// SessionRow is one row of the sessions table.
type SessionRow struct {
	ID          string
	Title       string
	CustomTitle bool
	Model       string
	Mode        string // "build" or "plan"
	Directory   string // working directory the session belongs to ("" = recorded before directories were stored)
	Todos       []Todo // the session's current todo list (the latest completed todowrite)
	Goal        *Goal  // the session's /goal mission, nil when none
	Origin      Origin // external client that owns the tab (zero = local user)
	Created     time.Time
	Updated     time.Time
}

// Todo is one entry of a session's todo list, in the same JSON
// shape as the TUI's todoItem (kept here so the store does not
// depend on the TUI package; the TUI adapter converts).
type Todo struct {
	Content string `json:"content"`
	Status  string `json:"status"` // "pending" | "in_progress" | "completed" | "cancelled"
}

// Goal is a session's /goal mission, in the same JSON shape as
// the TUI's goalState (kept here so the store does not depend on
// the TUI package; the TUI adapter converts). Stored as JSON in
// a goal column, so the shape can grow without another
// migration; rows written before the column existed hold empty
// and load as no mission.
type Goal struct {
	Text          string   `json:"text"`
	Status        string   `json:"status"` // "active" | "paused" | "blocked" | "done"
	Budget        int      `json:"budget"` // total tool rounds granted
	RoundsUsed    int      `json:"roundsUsed"`
	Continuations int      `json:"continuations"`
	Summary       string   `json:"summary,omitempty"`
	Evidence      []string `json:"evidence,omitempty"`
	BlockReason   string   `json:"blockReason,omitempty"`
}

// DiffFile is one file of an edit/patch tool message's file list
// (the TUI's unexported diffFile, in a storable shape).
type DiffFile struct {
	Path      string `json:"path"`
	Status    string `json:"status"` // "added" | "deleted" | "modified"
	Patch     string `json:"patch"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

// MessageRow is one row of the session_messages table. ToolCalls is
// the openai.ToolCall list of an assistant message, kept as JSON so
// the agent loop can rebuild the chat history for the next turn
// (the same reason the TUI keeps them on the message). Images is
// the attached-image list of a user message, also JSON: the
// normalized bytes (already resized to opencode's limits) travel
// inline, like opencode's blob rows hold the admitted bytes —
// reopening the session re-sends the same bytes.
type MessageRow struct {
	Role       string
	Title      string // tool name, for Role == "tool"
	Body       string
	Detail     string
	ToolCallID string
	ToolCalls  []ToolCall
	Patch      string // unified diff, for edit/patch tool messages
	Files      []DiffFile
	Images     []StoredImage
	Origin     Origin // external client that sent it (zero = local user)
}

// Origin marks a session or message as coming from an external
// client rather than the local user: Kind names the client
// channel (e.g. "mcp", supplied by whichever module connected
// the client — the store and the TUI stay generic), Client is
// the client's display-name snapshot ("ChatGPT", or a custom
// name the user assigned) and Reported is the name the client
// reported, kept on sessions so a restored tab rebinds by
// either name after a rename (empty on messages and on rows
// written before custom names). The zero value is the local
// user. Stored as JSON ({"kind":"mcp","client":"ChatGPT"}) in
// an origin column, so the shape can grow without another
// migration; rows written before the column existed hold
// empty and load as local. Display-only: it is never sent to a model.
type Origin struct {
	Kind     string `json:"kind"`
	Client   string `json:"client"`
	Reported string `json:"reported,omitempty"`
	// ID is the authoritative origin key of a created client
	// (module.ClientInfo.OriginID): a tab carrying one
	// rebinds only to that exact client after a relaunch,
	// never by name. Empty on rows written before created
	// clients and on name-bound clients.
	ID string `json:"id,omitempty"`
}

// StoredImage is one attached image in a MessageRow, in the same
// JSON shape as image.AttachedImage (kept here so the store does
// not depend on the image package; the TUI adapter converts).
type StoredImage struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	MIME   string `json:"mime"`
	Data   string `json:"data"` // base64 of the normalized bytes
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Bytes  int    `json:"bytes"`
}

// ToolCall is one function call the model asked for, in the same
// JSON shape as openai.ToolCall (kept here so the store does not
// depend on the openai package; the TUI adapter converts).
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall is the called function: name + arguments JSON.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// SessionSummary is one row of ListSessions: the session plus a
// short preview (first user message) and the message count, for
// the session list dialog.
type SessionSummary struct {
	SessionRow
	Preview      string
	MessageCount int
}

// Store is an open sessions database.
type Store struct {
	db   *sql.DB
	path string
}

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
  id           TEXT PRIMARY KEY,
  title        TEXT NOT NULL DEFAULT 'New session',
  custom_title INTEGER NOT NULL DEFAULT 0,
  model        TEXT NOT NULL DEFAULT '',
  mode         TEXT NOT NULL DEFAULT 'build',
  directory    TEXT NOT NULL DEFAULT '',
  todos        TEXT NOT NULL DEFAULT '[]',
  goal         TEXT NOT NULL DEFAULT '',
  origin       TEXT NOT NULL DEFAULT '',
  created      INTEGER NOT NULL,
  updated      INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS session_messages (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq          INTEGER NOT NULL,
  role         TEXT NOT NULL,
  title        TEXT NOT NULL DEFAULT '',
  body         TEXT NOT NULL DEFAULT '',
  detail       TEXT NOT NULL DEFAULT '',
  tool_call_id TEXT NOT NULL DEFAULT '',
  tool_calls   TEXT NOT NULL DEFAULT '[]',
  patch        TEXT NOT NULL DEFAULT '',
  files        TEXT NOT NULL DEFAULT '[]',
  images       TEXT NOT NULL DEFAULT '[]',
  origin       TEXT NOT NULL DEFAULT '',
  UNIQUE(session_id, seq)
);
CREATE INDEX IF NOT EXISTS session_messages_session_seq_idx
  ON session_messages(session_id, seq);
`

// Open opens (creating it and its parent directory when needed)
// the SQLite database at path and applies the schema. The file
// lives next to the other gopencode state (see
// tui.DefaultSessionsDBPath): ~/.gopencode/sessions.db
// (%USERPROFILE%\.gopencode\sessions.db on Windows).
//
// Databases created before the images column existed are
// migrated: the column is added when missing, so old sessions
// keep loading (their messages simply have no images).
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("store: empty database path")
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("store: create database directory: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;`); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: pragmas: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	if err := migrateAddImagesColumn(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateAddDirectoryColumn(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateAddTodosColumn(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateAddOriginColumns(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrateAddGoalColumn(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, path: path}, nil
}

// migrateAddImagesColumn adds the images column to databases
// created before it existed (CREATE TABLE IF NOT EXISTS never
// touches an existing table).
func migrateAddImagesColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(session_messages)`)
	if err != nil {
		return fmt.Errorf("store: migrate images column: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("store: migrate images column: %w", err)
		}
		if name == "images" {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: migrate images column: %w", err)
	}
	if _, err := db.Exec(`ALTER TABLE session_messages ADD COLUMN images TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return fmt.Errorf("store: migrate images column: %w", err)
	}
	return nil
}

// migrateAddDirectoryColumn adds the directory column to
// databases created before it existed (CREATE TABLE IF NOT
// EXISTS never touches an existing table). Old rows keep
// directory "" (unknown: they restore under any directory
// until re-saved).
func migrateAddDirectoryColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(sessions)`)
	if err != nil {
		return fmt.Errorf("store: migrate directory column: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("store: migrate directory column: %w", err)
		}
		if name == "directory" {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: migrate directory column: %w", err)
	}
	if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN directory TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("store: migrate directory column: %w", err)
	}
	return nil
}

// migrateAddTodosColumn adds the todos column to databases
// created before it existed (CREATE TABLE IF NOT EXISTS never
// touches an existing table). Old rows keep todos '[]' (no list
// recorded; the TUI rebuilds it from the transcript's latest
// completed todowrite call when there is one).
func migrateAddTodosColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(sessions)`)
	if err != nil {
		return fmt.Errorf("store: migrate todos column: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("store: migrate todos column: %w", err)
		}
		if name == "todos" {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: migrate todos column: %w", err)
	}
	if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN todos TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return fmt.Errorf("store: migrate todos column: %w", err)
	}
	return nil
}

// migrateAddOriginColumns adds the origin column to both tables
// of databases created before it existed (CREATE TABLE IF NOT
// EXISTS never touches an existing table). Old rows keep origin
// empty — the local user — so legacy sessions load intact.
func migrateAddOriginColumns(db *sql.DB) error {
	for _, table := range []string{"sessions", "session_messages"} {
		rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
		if err != nil {
			return fmt.Errorf("store: migrate origin column: %w", err)
		}
		found := false
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull int
			var dflt any
			var pk int
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				rows.Close()
				return fmt.Errorf("store: migrate origin column: %w", err)
			}
			if name == "origin" {
				found = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("store: migrate origin column: %w", err)
		}
		rows.Close()
		if found {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN origin TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("store: migrate origin column: %w", err)
		}
	}
	return nil
}

// migrateAddGoalColumn adds the goal column to databases
// created before it existed (CREATE TABLE IF NOT EXISTS never
// touches an existing table). Old rows keep goal empty — no
// mission — so legacy sessions load intact.
func migrateAddGoalColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(sessions)`)
	if err != nil {
		return fmt.Errorf("store: migrate goal column: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return fmt.Errorf("store: migrate goal column: %w", err)
		}
		if name == "goal" {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: migrate goal column: %w", err)
	}
	if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN goal TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("store: migrate goal column: %w", err)
	}
	return nil
}

// marshalGoal is a mission as the stored JSON ("" for no
// mission, never "null").
func marshalGoal(g *Goal) (string, error) {
	if g == nil {
		return "", nil
	}
	b, err := json.Marshal(g)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// unmarshalGoal reads a stored goal JSON back. An empty field
// (a row written before the column existed) is no mission. A
// malformed value also reads as no mission: losing the mission
// marker must never lose the session.
func unmarshalGoal(s string) *Goal {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var g Goal
	if err := json.Unmarshal([]byte(s), &g); err != nil || g.Text == "" {
		return nil
	}
	return &g
}

// marshalOrigin is an origin as the stored JSON ("" for the
// local user, never "{}").
func marshalOrigin(o Origin) (string, error) {
	if o == (Origin{}) {
		return "", nil
	}
	b, err := json.Marshal(o)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// unmarshalOrigin reads a stored origin JSON back. An empty
// field (a row written before the column existed) is the local
// user. A malformed value also reads as local: the origin is a
// display marker, and losing it must never lose the session.
func unmarshalOrigin(s string) Origin {
	if strings.TrimSpace(s) == "" {
		return Origin{}
	}
	var o Origin
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		return Origin{}
	}
	return o
}

// marshalTodos is a session row's todos as the stored JSON
// ("[]" for no list, never "null").
func marshalTodos(todos []Todo) (string, error) {
	b, err := json.Marshal(todos)
	if err != nil {
		return "", err
	}
	if b == nil {
		b = []byte("[]")
	}
	return string(b), nil
}

// unmarshalTodos reads a stored todos JSON back; an empty field
// (a row written before the column existed, or by hand) reads
// as no list rather than an error.
func unmarshalTodos(s string) ([]Todo, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var todos []Todo
	if err := json.Unmarshal([]byte(s), &todos); err != nil {
		return nil, err
	}
	return todos, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Path is the database file path.
func (s *Store) Path() string { return s.path }

// NewSessionID mints a durable session id in opencode's shape:
// "ses_" + 12 hex chars of the bit-inverted millisecond timestamp
// (newer ids sort before older ones, like opencode's descending
// identifiers) + 14 random base62 chars. Two ids minted in the
// same millisecond differ in the random suffix; a per-process
// counter keeps ids minted in the same millisecond in creation
// order, as in the original.
func NewSessionID() string {
	return "ses_" + descendingID()
}

var (
	idChars  = []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
	idLastMs int64
	idCtr    int64
)

func descendingID() string {
	now := time.Now().UnixMilli()
	if now != idLastMs {
		idLastMs = now
		idCtr = 0
	}
	idCtr++
	// opencode: current = timestamp * 0x1000 + counter, then
	// bitwise-inverted; the top 48 bits are written as 12 hex
	// chars, followed by 14 random base62 chars (26 total).
	cur := uint64(now)<<12 | uint64(idCtr)
	inv := ^cur
	var b strings.Builder
	b.Grow(26)
	for i := 5; i >= 0; i-- {
		fmt.Fprintf(&b, "%02x", byte(inv>>uint(8*i)))
	}
	var rnd [14]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		// crypto/rand failing is fatal for uniqueness; fall back
		// to time-based bytes rather than returning an error
		// from an id mint.
		for i := range rnd {
			rnd[i] = byte(time.Now().UnixNano() >> uint(8*(i%8)))
		}
	}
	for _, c := range rnd {
		b.WriteByte(idChars[int(c)%len(idChars)])
	}
	return b.String()
}

// CreateSession inserts a new session row. An empty ID is minted
// (NewSessionID); zero Created/Updated become now. Title defaults
// to "New session" when empty.
func (s *Store) CreateSession(row SessionRow) (SessionRow, error) {
	if row.ID == "" {
		row.ID = NewSessionID()
	}
	now := time.Now()
	if row.Created.IsZero() {
		row.Created = now
	}
	if row.Updated.IsZero() {
		row.Updated = row.Created
	}
	if row.Title == "" {
		row.Title = "New session"
	}
	if row.Mode == "" {
		row.Mode = "build"
	}
	todos, err := marshalTodos(row.Todos)
	if err != nil {
		return SessionRow{}, fmt.Errorf("store: create session: %w", err)
	}
	origin, err := marshalOrigin(row.Origin)
	if err != nil {
		return SessionRow{}, fmt.Errorf("store: create session: %w", err)
	}
	goal, err := marshalGoal(row.Goal)
	if err != nil {
		return SessionRow{}, fmt.Errorf("store: create session: %w", err)
	}
	_, err = s.db.Exec(
		`INSERT INTO sessions(id, title, custom_title, model, mode, directory, todos, goal, origin, created, updated)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ID, row.Title, boolInt(row.CustomTitle), row.Model, row.Mode,
		row.Directory, todos, goal, origin, row.Created.UnixMilli(), row.Updated.UnixMilli(),
	)
	if err != nil {
		return SessionRow{}, fmt.Errorf("store: create session: %w", err)
	}
	return row, nil
}

// SaveSession upserts the session row and replaces its messages
// with msgs, in order, in one transaction — the whole transcript
// is rewritten on every save, like opencode's message rows are
// written per turn (a full rewrite is simpler and the transcript
// is small). Updated becomes now.
func (s *Store) SaveSession(row SessionRow, msgs []MessageRow) error {
	if row.ID == "" {
		return errors.New("store: save session with empty id")
	}
	now := time.Now()
	if row.Created.IsZero() {
		row.Created = now
	}
	row.Updated = now
	if row.Title == "" {
		row.Title = "New session"
	}
	if row.Mode == "" {
		row.Mode = "build"
	}
	todos, err := marshalTodos(row.Todos)
	if err != nil {
		return fmt.Errorf("store: save session: %w", err)
	}
	origin, err := marshalOrigin(row.Origin)
	if err != nil {
		return fmt.Errorf("store: save session: %w", err)
	}
	goal, err := marshalGoal(row.Goal)
	if err != nil {
		return fmt.Errorf("store: save session: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: save session: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(
		`INSERT INTO sessions(id, title, custom_title, model, mode, directory, todos, goal, origin, created, updated)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   title=excluded.title, custom_title=excluded.custom_title,
		   model=excluded.model, mode=excluded.mode,
		   directory=excluded.directory, todos=excluded.todos,
		   goal=excluded.goal, origin=excluded.origin,
		   created=excluded.created, updated=excluded.updated`,
		row.ID, row.Title, boolInt(row.CustomTitle), row.Model, row.Mode,
		row.Directory, todos, goal, origin, row.Created.UnixMilli(), row.Updated.UnixMilli(),
	)
	if err != nil {
		return fmt.Errorf("store: save session: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM session_messages WHERE session_id = ?`, row.ID); err != nil {
		return fmt.Errorf("store: save session messages: %w", err)
	}
	for i, m := range msgs {
		tc, err := json.Marshal(m.ToolCalls)
		if err != nil {
			return fmt.Errorf("store: save session messages: %w", err)
		}
		if tc == nil {
			tc = []byte("[]")
		}
		fl, err := json.Marshal(m.Files)
		if err != nil {
			return fmt.Errorf("store: save session messages: %w", err)
		}
		if fl == nil {
			fl = []byte("[]")
		}
		im, err := json.Marshal(m.Images)
		if err != nil {
			return fmt.Errorf("store: save session messages: %w", err)
		}
		if im == nil {
			im = []byte("[]")
		}
		mo, err := marshalOrigin(m.Origin)
		if err != nil {
			return fmt.Errorf("store: save session messages: %w", err)
		}
		if _, err := tx.Exec(
			`INSERT INTO session_messages
			   (session_id, seq, role, title, body, detail, tool_call_id, tool_calls, patch, files, images, origin)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.ID, i, m.Role, m.Title, m.Body, m.Detail, m.ToolCallID,
			string(tc), m.Patch, string(fl), string(im), mo,
		); err != nil {
			return fmt.Errorf("store: save session messages: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: save session: %w", err)
	}
	return nil
}

// LoadSession returns the session row and its messages in order.
// ErrNotFound is returned when the id does not exist.
func (s *Store) LoadSession(id string) (SessionRow, []MessageRow, error) {
	row, err := s.getSession(id)
	if err != nil {
		return SessionRow{}, nil, err
	}
	rows, err := s.db.Query(
		`SELECT role, title, body, detail, tool_call_id, tool_calls, patch, files, images, origin
		   FROM session_messages WHERE session_id = ? ORDER BY seq ASC`, id)
	if err != nil {
		return SessionRow{}, nil, fmt.Errorf("store: load messages: %w", err)
	}
	defer rows.Close()
	var msgs []MessageRow
	for rows.Next() {
		var m MessageRow
		var tcJSON, flJSON, imJSON, originJSON string
		if err := rows.Scan(&m.Role, &m.Title, &m.Body, &m.Detail, &m.ToolCallID, &tcJSON, &m.Patch, &flJSON, &imJSON, &originJSON); err != nil {
			return SessionRow{}, nil, fmt.Errorf("store: load messages: %w", err)
		}
		if err := json.Unmarshal([]byte(tcJSON), &m.ToolCalls); err != nil {
			return SessionRow{}, nil, fmt.Errorf("store: load messages: bad tool_calls JSON: %w", err)
		}
		if err := json.Unmarshal([]byte(flJSON), &m.Files); err != nil {
			return SessionRow{}, nil, fmt.Errorf("store: load messages: bad files JSON: %w", err)
		}
		if err := json.Unmarshal([]byte(imJSON), &m.Images); err != nil {
			return SessionRow{}, nil, fmt.Errorf("store: load messages: bad images JSON: %w", err)
		}
		m.Origin = unmarshalOrigin(originJSON)
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return SessionRow{}, nil, fmt.Errorf("store: load messages: %w", err)
	}
	return row, msgs, nil
}

// ErrNotFound is returned by LoadSession/DeleteSession when the
// session id does not exist.
var ErrNotFound = errors.New("store: session not found")

func (s *Store) getSession(id string) (SessionRow, error) {
	var row SessionRow
	var custom int
	var created, updated int64
	var todosJSON, goalJSON, originJSON string
	err := s.db.QueryRow(
		`SELECT id, title, custom_title, model, mode, directory, todos, goal, origin, created, updated
		   FROM sessions WHERE id = ?`, id,
	).Scan(&row.ID, &row.Title, &custom, &row.Model, &row.Mode, &row.Directory, &todosJSON, &goalJSON, &originJSON, &created, &updated)
	if err == sql.ErrNoRows {
		return SessionRow{}, ErrNotFound
	}
	if err != nil {
		return SessionRow{}, fmt.Errorf("store: get session: %w", err)
	}
	todos, err := unmarshalTodos(todosJSON)
	if err != nil {
		return SessionRow{}, fmt.Errorf("store: get session: bad todos JSON: %w", err)
	}
	row.Todos = todos
	row.Goal = unmarshalGoal(goalJSON)
	row.Origin = unmarshalOrigin(originJSON)
	row.CustomTitle = custom != 0
	row.Created = time.UnixMilli(created)
	row.Updated = time.UnixMilli(updated)
	return row, nil
}

// ListSessions returns every session, newest updated first
// (opencode's list order), with a preview (the first user message,
// truncated) and the message count. The preview is "" when the
// session has no user message yet.
func (s *Store) ListSessions() ([]SessionSummary, error) {
	rows, err := s.db.Query(
		`SELECT id, title, custom_title, model, mode, directory, todos, goal, origin, created, updated,
		        (SELECT COUNT(*) FROM session_messages m WHERE m.session_id = sessions.id),
		        (SELECT body FROM session_messages m
		          WHERE m.session_id = sessions.id AND m.role = 'user'
		          ORDER BY m.seq ASC LIMIT 1)
		   FROM sessions ORDER BY updated DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	defer rows.Close()
	var out []SessionSummary
	for rows.Next() {
		var sum SessionSummary
		var custom int
		var created, updated int64
		var preview sql.NullString
		var todosJSON, goalJSON, originJSON string
		if err := rows.Scan(&sum.ID, &sum.Title, &custom, &sum.Model, &sum.Mode,
			&sum.Directory, &todosJSON, &goalJSON, &originJSON, &created, &updated, &sum.MessageCount, &preview); err != nil {
			return nil, fmt.Errorf("store: list sessions: %w", err)
		}
		todos, err := unmarshalTodos(todosJSON)
		if err != nil {
			return nil, fmt.Errorf("store: list sessions: bad todos JSON: %w", err)
		}
		sum.Todos = todos
		sum.Goal = unmarshalGoal(goalJSON)
		sum.Origin = unmarshalOrigin(originJSON)
		sum.CustomTitle = custom != 0
		sum.Created = time.UnixMilli(created)
		sum.Updated = time.UnixMilli(updated)
		if preview.Valid {
			sum.Preview = truncatePreview(preview.String)
		}
		out = append(out, sum)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	return out, nil
}

// DeleteSession removes the session and its messages (the
// messages go with it via ON DELETE CASCADE). ErrNotFound when
// the id does not exist.
func (s *Store) DeleteSession(id string) error {
	res, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete session: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RenameSession sets the session title and marks it custom (the
// list then shows just the title, like ocd's display_title), and
// bumps updated so the renamed session sorts to the top.
func (s *Store) RenameSession(id, title string) error {
	res, err := s.db.Exec(
		`UPDATE sessions SET title = ?, custom_title = 1, updated = ?
		  WHERE id = ?`, title, time.Now().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("store: rename session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: rename session: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Touch updates a session's updated timestamp without touching
// anything else (a save that only reorders the list).
func (s *Store) Touch(id string) error {
	res, err := s.db.Exec(`UPDATE sessions SET updated = ? WHERE id = ?`,
		time.Now().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("store: touch session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: touch session: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// truncatePreview keeps the first line of a message, at most 80
// runes, for the session list.
func truncatePreview(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}
