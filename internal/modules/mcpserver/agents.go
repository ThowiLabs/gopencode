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
// never reported to an MCP client. custom_name is the name
// the user assigned in the sub-list (Enter on a row): display
// only — identity, tab and task ownership never change with
// it — and it shows everywhere the reported name did (the
// sub-list, the client's tab title, the green origin label,
// the strip, the traces, name in get_status/list_sessions,
// with reported_name keeping the client's own). Clearing it
// reverts to the reported name. Names are unique on their
// normalized form (the identity normalization): taking a name
// another linked agent holds arms a confirmation in the
// prompt and only the second Enter replaces it, the displaced
// agent falling back to its reported name with tabs, tasks
// and history untouched. connected and tabs are computed
// live, never persisted.

var _ module.ListModule = (*Module)(nil)
var _ module.PromptModule = (*Module)(nil)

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

// displayName is the name that shows for an agent: the
// custom name when the user assigned one, else the reported
// name.
func (r agentRecord) displayName() string {
	if r.CustomName != "" {
		return r.CustomName
	}
	return r.ReportedName
}

// Agent returns one registry entry by id.
func (s *secretStore) Agent(id string) (agentRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.agents {
		if a.ID == id {
			return a, true
		}
	}
	return agentRecord{}, false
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
// name and task count survive. Saved atomically. It returns
// the entry, so the caller can show the custom name (if any)
// from the first action on.
func (s *secretStore) RegisterAgent(id, reportedName, version string, now time.Time) (agentRecord, error) {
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
			if err := s.persistAgentsLocked(prev); err != nil {
				return agentRecord{}, err
			}
			return s.agents[i], nil
		}
	}
	rec := agentRecord{
		ID:           id,
		ReportedName: reportedName,
		Version:      version,
		FirstSeen:    now,
		LastSeen:     now,
	}
	s.agents = append(s.agents, rec)
	if err := s.persistAgentsLocked(prev); err != nil {
		return agentRecord{}, err
	}
	return rec, nil
}

// renameOutcome is what one RenameAgent attempt did.
type renameOutcome struct {
	found     bool
	changed   bool
	prevName  string       // display name before the attempt
	agent     agentRecord  // the renamed agent, after
	duplicate *agentRecord // holder blocking an unconfirmed take
	displaced *agentRecord // holder that lost its custom name
}

// RenameAgent assigns (custom != "") or clears (custom == "")
// an agent's custom name, saved atomically. Rules: re-entering
// the agent's own current display name (normalized) is a
// no-op; typing its reported name clears the custom name
// (revert); a name another linked agent already displays
// (normalized — case and spacing variants collide) is a
// duplicate: unconfirmed it changes nothing and reports the
// holder, confirmed it takes the name and the holder loses
// its custom name, falling back to its reported name. Only
// custom_name fields move: ids, tabs, tasks and history are
// untouched.
func (s *secretStore) RenameAgent(id, custom string, confirmed bool) (renameOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i := range s.agents {
		if s.agents[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return renameOutcome{}, nil
	}
	rec := s.agents[idx]
	out := renameOutcome{found: true, prevName: rec.displayName(), agent: rec}
	if custom == "" && rec.CustomName == "" {
		return out, nil // clearing an unset name: no-op
	}
	if custom != "" && normalizeClientName(custom) == normalizeClientName(rec.displayName()) {
		return out, nil // its own current name: no-op, no warning
	}
	if custom != "" && normalizeClientName(custom) == normalizeClientName(rec.ReportedName) {
		custom = "" // typing the reported name reverts to it
	}
	prev := append([]agentRecord(nil), s.agents...)
	if custom != "" {
		for i := range s.agents {
			if i == idx {
				continue
			}
			if normalizeClientName(s.agents[i].displayName()) != normalizeClientName(custom) {
				continue
			}
			holder := s.agents[i]
			if !confirmed {
				out.duplicate = &holder
				return out, nil
			}
			s.agents[i].CustomName = ""
			displaced := s.agents[i]
			out.displaced = &displaced
			break
		}
	}
	s.agents[idx].CustomName = custom
	if err := s.persistAgentsLocked(prev); err != nil {
		return renameOutcome{}, err
	}
	out.changed = true
	out.agent = s.agents[idx]
	return out, nil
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

// agentRow builds one sub-list row: the display name as
// label (custom when assigned, else reported), connected in
// green or last-seen muted as detail (+ tab count), and the
// selected-row info lines. Enter opens the rename prompt
// prefilled with the display name; forget is ctrl+d (or x),
// two-step through ConfirmDelete.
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
	detail += " · edit name"

	info := "Reported: " + rec.ReportedName
	if rec.CustomName != "" {
		info += " · custom name"
	}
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
		Label:        rec.displayName(),
		Detail:       detail,
		Info:         info,
		Description:  desc,
		EnterAction:  "rename-agent",
		EnterLabel:   "edit name",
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

// agentsStore is the registry to read/write for a settings
// dispatch: the running server's store, so a rename/forget
// and an initialize can never resurrect each other, or the
// file on disk while stopped, so the list works (and renames
// persist) without starting the server.
func (m *Module) agentsStore(opts module.StartOptions) (*secretStore, error) {
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	if srv != nil {
		return srv.store, nil
	}
	return loadStore(opts.ConfigDir)
}

// refreshLiveClientNames points every live connection of the
// renamed/displaced agents at their new display name, so the
// next action, trace and status answer already show it
// without a reconnect. Identity is untouched.
func (m *Module) refreshLiveClientNames(records ...agentRecord) {
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	if srv == nil {
		return
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, rec := range records {
		for _, cl := range srv.clients {
			if cl.info.ID == rec.ID {
				cl.info.Name = rec.displayName()
				cl.info.ReportedName = rec.ReportedName
			}
		}
	}
}

// ListAction runs one Linked agents row action: rename-agent
// opens the generic text prompt prefilled with the agent's
// display name; forget-agent deletes the registry entry
// only. It runs on the TUI update loop and reads tab state
// from the dispatch snapshot, never from host methods that
// marshal back onto the loop.
func (m *Module) ListAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, action, rowID string) (module.CommandResult, error) {
	switch action {
	case "rename-agent":
		store, err := m.agentsStore(opts)
		if err != nil {
			return module.CommandResult{}, err
		}
		rec, found := store.Agent(rowID)
		if !found {
			dialog, err := m.agentsListDialog(opts)
			if err != nil {
				return module.CommandResult{}, err
			}
			return module.CommandResult{
				List:    dialog,
				Message: "That linked agent is no longer in the registry.",
			}, nil
		}
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title:   "Edit agent name",
			Initial: rec.displayName(),
			RowID:   "rename-agent:" + rowID,
		}}, nil
	case "forget-agent":
		store, err := m.agentsStore(opts)
		if err != nil {
			return module.CommandResult{}, err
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
			result.Message = "Forgot linked agent " + gone.displayName() + " — reconnecting links it again as a new agent."
		}
		return result, nil
	}
	return module.CommandResult{}, fmt.Errorf("unknown MCP server list action %q", action)
}

// PromptAction receives the rename prompt's submitted text
// (promptID "rename-agent:<id>"). confirmed is the armed
// duplicate confirmation: the second Enter on the same text
// after the Note showed; editing or Esc cancelled it in the
// TUI, so an unconfirmed duplicate only re-arms.
func (m *Module) PromptAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, promptID, value string, confirmed bool) (module.CommandResult, error) {
	id, ok := strings.CutPrefix(promptID, "rename-agent:")
	if !ok || id == "" {
		return module.CommandResult{}, fmt.Errorf("unknown MCP server prompt %q", promptID)
	}
	return m.renameAgent(opts, promptID, id, value, confirmed)
}

// parseCustomName validates one typed agent name: trimmed,
// printable ASCII, at most 64 characters, typed casing kept.
// Empty is valid — it clears the custom name.
func parseCustomName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if len([]rune(name)) > 64 {
		return "", fmt.Errorf("Name must be at most 64 characters.")
	}
	for _, r := range name {
		if r < 0x20 || r >= 0x7f {
			return "", fmt.Errorf("Name must be printable ASCII.")
		}
	}
	return name, nil
}

// renameAgent applies one rename submit: validation errors
// and an unconfirmed duplicate keep the prompt open (Error /
// armed Note); success, a clear and a no-op return to the
// sub-list refreshed, with a transcript message when
// something changed.
func (m *Module) renameAgent(opts module.StartOptions, promptID, id, value string, confirmed bool) (module.CommandResult, error) {
	custom, err := parseCustomName(value)
	if err != nil {
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Edit agent name", Initial: value, RowID: promptID,
			Error: err.Error(),
		}}, nil
	}
	store, err := m.agentsStore(opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	out, err := store.RenameAgent(id, custom, confirmed)
	if err != nil {
		return module.CommandResult{}, err
	}
	if out.duplicate != nil {
		// First Enter on a taken name: nothing replaced, the
		// prompt stays open armed. The same text again
		// (confirmed) replaces.
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Edit agent name", Initial: value, RowID: promptID,
			Note: fmt.Sprintf("Name %q is already used by %s. Press Enter again to confirm and replace it.",
				custom, out.duplicate.displayName()),
			Confirm: true,
		}}, nil
	}
	dialog, err := m.agentsListDialog(opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	result := module.CommandResult{List: dialog}
	switch {
	case !out.found:
		result.Message = "That linked agent is no longer in the registry."
	case !out.changed:
		// Its own current name (or clearing an unset one):
		// a no-op, no warning, no message.
	case out.agent.CustomName == "":
		m.refreshLiveClientNames(out.agent)
		result.Message = "Cleared the custom name — " + out.agent.ReportedName + " shows under its reported name again."
	case out.displaced != nil:
		m.refreshLiveClientNames(out.agent, *out.displaced)
		result.Message = fmt.Sprintf("Renamed %s to %s; %s lost the name and shows as %s again.",
			out.prevName, out.agent.displayName(),
			out.displaced.ReportedName, out.displaced.displayName())
	default:
		m.refreshLiveClientNames(out.agent)
		result.Message = fmt.Sprintf("Renamed %s to %s.", out.prevName, out.agent.displayName())
	}
	return result, nil
}
