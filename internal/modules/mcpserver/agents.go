package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// The linked-agents registry: every client that has connected
// (initialize) is remembered in the "agents" key of
// mcpserver.json (0600, atomic, unknown keys preserved —
// store.go), so /settings -> Advanced -> Modules -> MCP
// server -> Linked agents can list them connected or not, with
// the server running or stopped, like /login lists providers.
// An agent links by connecting with the URL and token; there
// is no "add" — and no auto-pruning: forgetting is manual
// (ctrl+d in the sub-list, two-step), deletes only the
// registry entry (tabs, tasks and history are untouched), and
// reconnecting after a forget recreates the entry as a new
// agent.
//
// The entry id is the stableClientID (normalized reported name
// + truncated SHA-256 of the credential): it lives in the
// 0600 file and in the local settings list's row ids, and is
// never reported to an MCP client. custom_name is stored from
// the start but stays "" until the rename phase; the reported
// name is what shows. connected and tabs are computed live,
// never persisted.

var _ module.ListModule = (*Module)(nil)

// agentRecord is one linked agent as persisted.
type agentRecord struct {
	ID           string    `json:"id"`
	ReportedName string    `json:"reported_name"`
	CustomName   string    `json:"custom_name"`
	Version      string    `json:"version"`
	FirstSeen    time.Time `json:"first_seen"`
	LastSeen     time.Time `json:"last_seen"`
	TasksTotal   int       `json:"tasks_total"`
}

// parseAgents decodes the "agents" value. Absent or null is a
// legacy file: an empty registry. Anything malformed — not an
// array, an entry without an id, a duplicated id — is damage:
// the caller reports it and never overwrites the file.
func parseAgents(raw json.RawMessage) ([]agentRecord, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var agents []agentRecord
	if err := json.Unmarshal(raw, &agents); err != nil {
		return nil, fmt.Errorf("agents: %v", err)
	}
	seen := map[string]bool{}
	for _, a := range agents {
		if a.ID == "" {
			return nil, fmt.Errorf("agents: an entry has no id")
		}
		if seen[a.ID] {
			return nil, fmt.Errorf("agents: duplicated id %q", a.ID)
		}
		seen[a.ID] = true
	}
	return agents, nil
}

// Agents returns a copy of the registry, first-seen order.
func (s *secretStore) Agents() []agentRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agentRecord(nil), s.agents...)
}

// marshalAgentsLocked folds the in-memory registry into the
// document; the caller holds s.mu.
func (s *secretStore) marshalAgentsLocked() error {
	agents := s.agents
	if agents == nil {
		agents = []agentRecord{}
	}
	raw, err := json.Marshal(agents)
	if err != nil {
		return err
	}
	s.doc["agents"] = raw
	return nil
}

// persistAgentsLocked saves the registry atomically, rolling
// the in-memory copy (and the document) back to prev when the
// write fails, so memory never claims a change disk refused.
// The caller holds s.mu and has already mutated s.agents.
func (s *secretStore) persistAgentsLocked(prev []agentRecord) error {
	err := s.marshalAgentsLocked()
	if err == nil {
		err = s.saveLocked()
	}
	if err != nil {
		s.agents = prev
		_ = s.marshalAgentsLocked()
	}
	return err
}

// RegisterAgent records one initialize: a new identity is
// appended (first seen now), a known one updates its reported
// name, version (when reported) and last seen. The custom
// name and task count survive. Saved atomically.
func (s *secretStore) RegisterAgent(id, reportedName, version string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := append([]agentRecord(nil), s.agents...)
	now = now.UTC().Truncate(time.Second)
	for i := range s.agents {
		if s.agents[i].ID == id {
			s.agents[i].ReportedName = reportedName
			if version != "" {
				s.agents[i].Version = version
			}
			s.agents[i].LastSeen = now
			return s.persistAgentsLocked(prev)
		}
	}
	s.agents = append(s.agents, agentRecord{
		ID:           id,
		ReportedName: reportedName,
		Version:      version,
		FirstSeen:    now,
		LastSeen:     now,
	})
	return s.persistAgentsLocked(prev)
}

// CountAgentTask increments an agent's task total, saved
// atomically. An identity with no entry — a session-less
// caller that never initialized, or an agent forgotten while
// still connected — is a no-op: linking happens on
// initialize, and a task must not undo a forget.
func (s *secretStore) CountAgentTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].ID == id {
			prev := append([]agentRecord(nil), s.agents...)
			s.agents[i].TasksTotal++
			return s.persistAgentsLocked(prev)
		}
	}
	return nil
}

// UncountAgentTask rolls one CountAgentTask back (the host
// refused the task after all). Best effort: the count is
// history, not a gate.
func (s *secretStore) UncountAgentTask(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].ID == id && s.agents[i].TasksTotal > 0 {
			prev := append([]agentRecord(nil), s.agents...)
			s.agents[i].TasksTotal--
			_ = s.persistAgentsLocked(prev)
			return
		}
	}
}

// ForgetAgent deletes one registry entry, saved atomically.
// It reports the forgotten record; tabs, tasks and history
// are not touched (they are the host's, keyed by the same
// identity, and a reconnect recreates the entry).
func (s *secretStore) ForgetAgent(id string) (agentRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].ID == id {
			prev := append([]agentRecord(nil), s.agents...)
			gone := s.agents[i]
			s.agents = append(s.agents[:i], s.agents[i+1:]...)
			if err := s.persistAgentsLocked(prev); err != nil {
				return agentRecord{}, false, err
			}
			return gone, true, nil
		}
	}
	return agentRecord{}, false, nil
}

// agentView is one registry entry joined with live state:
// connected now (a live connection of that identity), its
// auth method while connected, and the titles of its open
// tabs (from the dispatch snapshot, StartOptions.Sessions).
type agentView struct {
	record    agentRecord
	connected bool
	auth      string
	tabs      []string
}

// agentsView loads the registry — from the running server's
// store, so a forget and an initialize can never resurrect
// each other, or from disk while stopped, so the list works
// without starting the server — and joins it with live state.
// Ordered by first seen.
func (m *Module) agentsView(opts module.StartOptions) (views []agentView, running bool, err error) {
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()

	var records []agentRecord
	live := map[string]*client{}
	if srv != nil {
		running = true
		records = srv.store.Agents()
		srv.mu.Lock()
		for _, cl := range srv.clients {
			// Several connections of one identity: the most
			// recently seen names the auth method.
			if prev, ok := live[cl.info.ID]; !ok || cl.lastSeen.After(prev.lastSeen) {
				copy := *cl
				live[cl.info.ID] = &copy
			}
		}
		srv.mu.Unlock()
	} else {
		store, err := loadStore(opts.ConfigDir)
		if err != nil {
			return nil, false, err
		}
		records = store.Agents()
	}

	tabsByClient := map[string][]string{}
	for _, info := range opts.Sessions {
		if info.ClientID != "" {
			tabsByClient[info.ClientID] = append(tabsByClient[info.ClientID], info.Title)
		}
	}
	sort.SliceStable(records, func(i, j int) bool {
		if !records[i].FirstSeen.Equal(records[j].FirstSeen) {
			return records[i].FirstSeen.Before(records[j].FirstSeen)
		}
		return records[i].ID < records[j].ID
	})
	for _, rec := range records {
		view := agentView{record: rec, tabs: tabsByClient[rec.ID]}
		if cl, ok := live[rec.ID]; ok {
			view.connected = true
			view.auth = cl.info.AuthMethod
		}
		views = append(views, view)
	}
	return views, running, nil
}

// linkedSummary is the Linked agents row's detail:
// "3 linked · 1 connected" (connected counts linked agents
// with a live connection, never session-less callers).
func linkedSummary(views []agentView) string {
	connected := 0
	for _, v := range views {
		if v.connected {
			connected++
		}
	}
	return fmt.Sprintf("%d linked · %d connected", len(views), connected)
}

// lastSeenAgo renders a last-seen time for a row detail:
// "just now", "5m ago", "2h ago", "3d ago", then the date.
func lastSeenAgo(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
	default:
		return t.Local().Format("2006-01-02")
	}
}

// agentRow builds one sub-list row: reported name as label
// (the custom name arrives with the rename phase), connected
// in green or last-seen muted as detail (+ tab count), and
// the selected-row info lines. Enter does nothing yet —
// renaming is a later phase, not faked here; forget is
// ctrl+d (or x), two-step through ConfirmDelete.
func agentRow(view agentView, now time.Time) module.ListRow {
	rec := view.record
	detail := "last seen " + lastSeenAgo(rec.LastSeen, now)
	tone := module.RowToneMuted
	if view.connected {
		detail = "connected"
		tone = module.RowToneSuccess
	}
	if n := len(view.tabs); n == 1 {
		detail += " · 1 tab"
	} else if n > 1 {
		detail += fmt.Sprintf(" · %d tabs", n)
	}

	info := "Reported: " + rec.ReportedName
	if rec.Version != "" {
		info += " · v" + rec.Version
	}
	if view.auth != "" {
		info += " · " + view.auth
	}
	if rec.TasksTotal == 1 {
		info += " · 1 task"
	} else {
		info += fmt.Sprintf(" · %d tasks", rec.TasksTotal)
	}

	desc := "First seen " + seenText(rec.FirstSeen) + " · last seen " + seenText(rec.LastSeen)
	if len(view.tabs) > 0 {
		desc += " · tabs: " + strings.Join(view.tabs, ", ")
	}
	return module.ListRow{
		ID:           rec.ID,
		Label:        rec.ReportedName,
		Detail:       detail,
		Info:         info,
		Description:  desc,
		DeleteAction: "forget-agent",
		DeleteLabel:  "forget",
		Muted:        !view.connected,
		Tone:         tone,
	}
}

// seenText is a first/last-seen timestamp for the info line,
// local time ("Dec 17 18:05"; the year when it is not this
// one is left to the date in the detail).
func seenText(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("Jan 2 15:04")
}

// agentsListDialog builds the Linked agents sub-list. With
// the server stopped it shows the persisted registry (all
// disconnected) and says so; opening it never starts the
// server.
func (m *Module) agentsListDialog(opts module.StartOptions) (*module.ListDialog, error) {
	views, running, err := m.agentsView(opts)
	if err != nil {
		return nil, err
	}
	dialog := &module.ListDialog{
		Title:         "Linked agents",
		EmptyLines:    []string{"No linked agents yet — connect a client with the URL from /start-mcp."},
		ConfirmDelete: true,
	}
	if !running {
		dialog.Note = "server stopped — start it with /start-mcp"
	}
	now := time.Now()
	for _, view := range views {
		dialog.Rows = append(dialog.Rows, agentRow(view, now))
	}
	return dialog, nil
}

// ListAction runs one Linked agents row action: forget-agent
// deletes the registry entry only. It runs on the TUI update
// loop and reads tab state from the dispatch snapshot, never
// from host methods that marshal back onto the loop.
func (m *Module) ListAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, action, rowID string) (module.CommandResult, error) {
	if action != "forget-agent" {
		return module.CommandResult{}, fmt.Errorf("unknown MCP server list action %q", action)
	}
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	var store *secretStore
	if srv != nil {
		store = srv.store
	} else {
		loaded, err := loadStore(opts.ConfigDir)
		if err != nil {
			return module.CommandResult{}, err
		}
		store = loaded
	}
	gone, found, err := store.ForgetAgent(rowID)
	if err != nil {
		return module.CommandResult{}, err
	}
	dialog, err := m.agentsListDialog(opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	result := module.CommandResult{List: dialog}
	if found {
		result.Message = "Forgot linked agent " + gone.ReportedName + " — reconnecting links it again as a new agent."
	}
	return result, nil
}
