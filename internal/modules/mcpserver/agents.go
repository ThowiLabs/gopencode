package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

// A created client is a registry entry the user made ahead
// of time (like a provider added in /login, but for an MCP
// client such as ChatGPT web): it carries its own PIN in the
// "pin" field, generated here and stored only in this 0600
// file. The PIN is a full credential of its own — presented
// as Bearer or ?token= it authenticates as that entry
// directly (store.go Authenticate), whatever name the client
// reports on initialize: the created name (custom_name) is
// the display name everywhere (list, tab title, green origin
// label, strip, traces, get_status/list_sessions name), the
// reported name is recorded alongside (reported_name) and
// never takes over. The entry id is a random "created:..."
// id, not a name/credential fingerprint, and it is also the
// tab origin key (module.ClientInfo.OriginID), so a created
// client's restored tabs rebind only to it — never to a
// same-reporting global-token client, or the reverse.
// Deleting a created entry revokes its PIN at once (auth
// reads the registry live); its tabs, tasks and history are
// untouched, exactly like forgetting a linked agent, except
// that reconnecting cannot recreate it: the PIN is gone.
// Entries without a pin are the auto-linked agents above:
// they link by connecting with the global token. A legacy
// registry (no pin fields anywhere) loads unchanged.
//
// Display names stay unique on their normalized form across
// both kinds. Taking a held name (rename or create) arms
// the two-Enter confirmation; confirmed, the holder is
// displaced: a linked agent loses its custom name and falls
// back to its reported name — or, when that fallback would
// still collide (the name is its reported name) or the
// holder is a created client (whose name is its identity,
// with no fallback), the holder entry is deleted instead
// (a created holder's PIN stops working; tabs, tasks and
// history stay). The prompt's armed note says which. A
// global-token client whose reported name is already held
// (typically by a created client) links under a
// distinguishing custom name ("ChatGPT (linked)") instead
// of duplicating the display name, and clearing a custom
// name back to a reported name that is now held is refused
// in the prompt rather than duplicating it.

var _ module.ListModule = (*Module)(nil)
var _ module.PromptModule = (*Module)(nil)

// agentRecord is one registry entry as persisted: a linked
// agent (no PIN, links by connecting with the global token)
// or a created client (PIN set, created ahead of time under
// its custom name; reported_name stays empty until it first
// connects, last_seen zero until then).
type agentRecord struct {
	ID           string    `json:"id"`
	ReportedName string    `json:"reported_name"`
	CustomName   string    `json:"custom_name"`
	PIN          string    `json:"pin,omitempty"`
	Version      string    `json:"version"`
	FirstSeen    time.Time `json:"first_seen"`
	LastSeen     time.Time `json:"last_seen"`
	TasksTotal   int       `json:"tasks_total"`
}

// created reports whether the entry is a created client: it
// carries its own PIN, which is its credential and identity.
func (r agentRecord) created() bool { return r.PIN != "" }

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
	pins := map[string]bool{}
	for _, a := range agents {
		if a.ID == "" {
			return nil, fmt.Errorf("agents: an entry has no id")
		}
		if seen[a.ID] {
			return nil, fmt.Errorf("agents: duplicated id %q", a.ID)
		}
		seen[a.ID] = true
		if a.created() {
			// A created client without its name, or two
			// entries sharing one PIN, cannot authenticate
			// as one identity: damage, never repaired by
			// overwriting.
			if a.CustomName == "" {
				return nil, fmt.Errorf("agents: created client %q has no name", a.ID)
			}
			if pins[a.PIN] {
				return nil, fmt.Errorf("agents: two created clients share one PIN")
			}
			pins[a.PIN] = true
		}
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
	id = s.canonicalClientIDLocked(id)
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

// displayHolderLocked returns the entry (other than exceptID)
// whose display name normalizes to name's, or nil. The caller
// holds s.mu.
func (s *secretStore) displayHolderLocked(name, exceptID string) *agentRecord {
	for i := range s.agents {
		if s.agents[i].ID == exceptID {
			continue
		}
		if normalizeClientName(s.agents[i].displayName()) == normalizeClientName(name) {
			holder := s.agents[i]
			return &holder
		}
	}
	return nil
}

// displaceLocked removes a name holder's claim on its display
// name after a confirmed take: a linked agent loses its
// custom name and falls back to its reported name; a created
// client (no fallback — the name is its identity) and a
// linked agent whose reported name is the taken name are
// deleted instead (a created holder's PIN is revoked; tabs,
// tasks and history are the host's and stay). It reports the
// holder as it stands after (or as it was, when deleted) and
// whether it was deleted. The caller holds s.mu and persists.
func (s *secretStore) displaceLocked(holderID, takenName string) (agentRecord, bool) {
	for i := range s.agents {
		if s.agents[i].ID != holderID {
			continue
		}
		holder := s.agents[i]
		if !holder.created() {
			holder.CustomName = ""
			if normalizeClientName(holder.displayName()) != normalizeClientName(takenName) {
				s.agents[i] = holder
				return holder, false
			}
		}
		s.agents = append(s.agents[:i], s.agents[i+1:]...)
		return holder, true
	}
	return agentRecord{}, false
}

// RegisterAgent records one initialize of a global-token
// client: a new identity is appended (first seen now), a
// known one updates its reported name, version (when
// reported) and last seen. The custom name and task count
// survive. When the display name would collide with another
// entry's (a created client holding the reported name, say),
// the agent links under a distinguishing custom name
// ("ChatGPT (linked)", numbered when taken) instead of
// duplicating the display name; an existing custom name is
// never rewritten by this. Saved atomically. It returns the
// entry, so the caller can show the display name from the
// first action on.
func (s *secretStore) RegisterAgent(id, reportedName, version string, now time.Time) (agentRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Authenticated just before a rotation: land on the
	// migrated identity, never resurrect the old one.
	id = s.canonicalClientIDLocked(id)
	prev := append([]agentRecord(nil), s.agents...)
	now = now.UTC().Truncate(time.Second)
	idx := -1
	for i := range s.agents {
		if s.agents[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.agents = append(s.agents, agentRecord{ID: id, FirstSeen: now})
		idx = len(s.agents) - 1
	}
	s.agents[idx].ReportedName = reportedName
	if version != "" {
		s.agents[idx].Version = version
	}
	s.agents[idx].LastSeen = now
	if s.agents[idx].CustomName == "" &&
		s.displayHolderLocked(s.agents[idx].displayName(), id) != nil {
		base := reportedName + " (linked)"
		name := base
		for n := 2; s.displayHolderLocked(name, id) != nil; n++ {
			name = fmt.Sprintf("%s (linked %d)", reportedName, n)
		}
		s.agents[idx].CustomName = name
	}
	if err := s.persistAgentsLocked(prev); err != nil {
		return agentRecord{}, err
	}
	return s.agents[idx], nil
}

// RegisterCreatedAgent records one initialize of a created
// client, identified by its PIN's entry id: the reported
// name and version are recorded alongside, last seen moves,
// and the created name and PIN never change. It reports
// found=false when the entry is gone (deleted while the
// request was in flight): a deleted created client is never
// recreated by connecting — its PIN is revoked.
func (s *secretStore) RegisterCreatedAgent(id, reportedName, version string, now time.Time) (agentRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.agents {
		if s.agents[i].ID != id || !s.agents[i].created() {
			continue
		}
		prev := append([]agentRecord(nil), s.agents...)
		s.agents[i].ReportedName = reportedName
		if version != "" {
			s.agents[i].Version = version
		}
		s.agents[i].LastSeen = now.UTC().Truncate(time.Second)
		if err := s.persistAgentsLocked(prev); err != nil {
			return agentRecord{}, false, err
		}
		return s.agents[i], true, nil
	}
	return agentRecord{}, false, nil
}

// createOutcome is what one CreateClient attempt did.
type createOutcome struct {
	agent            agentRecord  // the created client, when made
	duplicate        *agentRecord // holder blocking an unconfirmed take
	displaced        *agentRecord // holder that lost the name
	displacedDeleted bool         // the holder was deleted, not renamed back
}

// mintClientID returns a fresh created-client entry id:
// random, name- and credential-independent, so renaming the
// client or rotating the global token never moves its tabs.
func mintClientID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "created:" + hex.EncodeToString(buf), nil
}

// CreateClient makes a created client under name, with its
// own freshly generated PIN, saved atomically. A name
// another entry already displays is a duplicate: unconfirmed
// it creates nothing and reports the holder, confirmed it
// displaces the holder (displaceLocked: a linked agent falls
// back to its reported name, a created holder or a
// reported-name holder is deleted and its PIN, if any, stops
// working) so no two entries ever display the same name.
func (s *secretStore) CreateClient(name string, confirmed bool, now time.Time) (createOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out createOutcome
	if holder := s.displayHolderLocked(name, ""); holder != nil {
		if !confirmed {
			out.duplicate = holder
			return out, nil
		}
		prev := append([]agentRecord(nil), s.agents...)
		displaced, deleted := s.displaceLocked(holder.ID, name)
		out.displaced = &displaced
		out.displacedDeleted = deleted
		// Persist the displacement together with the new
		// entry below, rolling both back on a write failure.
		return s.createClientLocked(name, now, out, prev)
	}
	prev := append([]agentRecord(nil), s.agents...)
	return s.createClientLocked(name, now, out, prev)
}

// createClientLocked appends the created entry and persists,
// rolling back to prev on failure. The caller holds s.mu.
func (s *secretStore) createClientLocked(name string, now time.Time, out createOutcome, prev []agentRecord) (createOutcome, error) {
	id, err := mintClientID()
	if err != nil {
		s.agents = prev
		return createOutcome{}, err
	}
	pin, err := mintToken()
	if err != nil {
		s.agents = prev
		return createOutcome{}, err
	}
	for pin == s.token || s.pinTakenLocked(pin) {
		if pin, err = mintToken(); err != nil {
			s.agents = prev
			return createOutcome{}, err
		}
	}
	rec := agentRecord{
		ID:         id,
		CustomName: name,
		PIN:        pin,
		FirstSeen:  now.UTC().Truncate(time.Second),
	}
	s.agents = append(s.agents, rec)
	if err := s.persistAgentsLocked(prev); err != nil {
		return createOutcome{}, err
	}
	out.agent = rec
	return out, nil
}

// pinTakenLocked reports whether a created entry already
// carries pin. The caller holds s.mu.
func (s *secretStore) pinTakenLocked(pin string) bool {
	for _, a := range s.agents {
		if a.PIN == pin && pin != "" {
			return true
		}
	}
	return false
}

// renameOutcome is what one RenameAgent attempt did.
type renameOutcome struct {
	found            bool
	changed          bool
	prevName         string       // display name before the attempt
	agent            agentRecord  // the renamed agent, after
	duplicate        *agentRecord // holder blocking an unconfirmed take
	displaced        *agentRecord // holder that lost the name
	displacedDeleted bool         // the holder was deleted, not renamed back
	refusal          string       // why the rename was refused (prompt error)
}

// RenameAgent assigns (custom != "") or clears (custom == "")
// an agent's custom name, saved atomically. Rules: re-entering
// the agent's own current display name (normalized) is a
// no-op; for a linked agent, typing its reported name clears
// the custom name (revert) — or, when another entry displays
// that name now, arms the duplicate take below and reverts
// once the holder is displaced — and clearing (empty) back
// to a reported name another entry displays is refused
// rather than duplicating it; a created client must keep a name (empty
// is refused — delete it instead) and typing its reported
// name is an ordinary rename, never a clear, so the created
// name stays in charge. A name another entry already
// displays (normalized — case and spacing variants collide)
// is a duplicate: unconfirmed it changes nothing and reports
// the holder, confirmed it takes the name and displaces the
// holder (displaceLocked: a linked holder falls back to its
// reported name; a created holder, or one whose reported
// name is the taken name, is deleted and its PIN, if any,
// stops working). Ids, PINs, tabs, tasks and history of the
// renamed entry are untouched.
func (s *secretStore) RenameAgent(id, custom string, confirmed bool) (renameOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = s.canonicalClientIDLocked(id)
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
	if rec.created() && custom == "" {
		out.refusal = "A created client must keep a name. Delete it instead of clearing the name."
		return out, nil
	}
	if custom == "" && rec.CustomName == "" {
		return out, nil // clearing an unset name: no-op
	}
	if custom != "" && normalizeClientName(custom) == normalizeClientName(rec.displayName()) {
		return out, nil // its own current name: no-op, no warning
	}
	revert := false
	if !rec.created() && custom != "" &&
		normalizeClientName(custom) == normalizeClientName(rec.ReportedName) {
		if s.displayHolderLocked(custom, id) == nil {
			custom = "" // typing the reported name reverts to it
		} else {
			// Another entry displays the reported name
			// now: typing it is a take of that name (the
			// two-Enter duplicate path below), and a
			// confirmed take reverts to the reported
			// name once the holder is displaced.
			revert = true
		}
	}
	if custom == "" {
		// Clearing a linked agent back to its reported
		// name: refused when another entry displays that
		// name now, so the list never shows it twice.
		if holder := s.displayHolderLocked(rec.ReportedName, id); holder != nil {
			out.refusal = fmt.Sprintf("Name %q is already used by %s. Rename or delete that client first, or pick another name.",
				rec.ReportedName, holder.displayName())
			return out, nil
		}
	}
	prev := append([]agentRecord(nil), s.agents...)
	if custom != "" {
		if holder := s.displayHolderLocked(custom, id); holder != nil {
			if !confirmed {
				out.duplicate = holder
				return out, nil
			}
			displaced, deleted := s.displaceLocked(holder.ID, custom)
			out.displaced = &displaced
			out.displacedDeleted = deleted
			// Displacement may have shifted the renamed
			// entry: find it again by id.
			idx = -1
			for i := range s.agents {
				if s.agents[i].ID == id {
					idx = i
					break
				}
			}
		}
	}
	if revert {
		custom = ""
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
	id = s.canonicalClientIDLocked(id)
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
	id = s.canonicalClientIDLocked(id)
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
	id = s.canonicalClientIDLocked(id)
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
		// Same-second tie: created clients first (the ones
		// the user made, like /login's custom providers),
		// then id for determinism.
		if records[i].created() != records[j].created() {
			return records[i].created()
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
// "3 linked · 1 connected", with created clients counted
// apart ("1 created · 2 linked · 1 connected"; connected
// counts entries with a live connection, never session-less
// callers).
func linkedSummary(views []agentView) string {
	connected, created := 0, 0
	for _, v := range views {
		if v.connected {
			connected++
		}
		if v.record.created() {
			created++
		}
	}
	if created > 0 {
		return fmt.Sprintf("%d created · %d linked · %d connected",
			created, len(views)-created, connected)
	}
	return fmt.Sprintf("%d linked · %d connected", len(views), connected)
}

// The two faces of the one registry list: the settings
// sub-list (Linked agents) and /login-mcp (MCP clients, with
// the Add row). Row actions carry the variant so a result
// returns to the list it came from; the settings actions
// keep their bare names.
const (
	listSettings = "settings"
	listLoginMCP = "login-mcp"
)

// variantAction names a row action for a list variant.
func variantAction(action, variant string) string {
	if variant == listLoginMCP {
		return action + ":" + listLoginMCP
	}
	return action
}

// splitVariantAction is variantAction's inverse: the bare
// action and the variant it was dispatched from.
func splitVariantAction(action string) (string, string) {
	if base, ok := strings.CutSuffix(action, ":"+listLoginMCP); ok {
		return base, listLoginMCP
	}
	return action, listSettings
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
func agentRow(view agentView, now time.Time, variant string) module.ListRow {
	rec := view.record
	kind := "linked"
	if rec.created() {
		kind = "created"
	}
	detail := kind + " · last seen " + lastSeenAgo(rec.LastSeen, now)
	tone := module.RowToneMuted
	if view.connected {
		detail = kind + " · connected"
		tone = module.RowToneSuccess
	} else if rec.created() && rec.LastSeen.IsZero() {
		detail = kind + " · not connected yet"
	}
	if n := len(view.tabs); n == 1 {
		detail += " · 1 tab"
	} else if n > 1 {
		detail += fmt.Sprintf(" · %d tabs", n)
	}
	detail += " · edit name"

	var info string
	if rec.created() {
		info = "Created client · own PIN"
		if rec.ReportedName != "" {
			info += " · Reported: " + rec.ReportedName
		} else {
			info += " · not connected yet"
		}
	} else {
		info = "Linked agent · global token · Reported: " + rec.ReportedName
		if rec.CustomName != "" {
			info += " · custom name"
		}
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
	if rec.created() {
		desc = "Created " + seenText(rec.FirstSeen) + " · last seen " + seenText(rec.LastSeen)
	}
	if len(view.tabs) > 0 {
		desc += " · tabs: " + strings.Join(view.tabs, ", ")
	}
	deleteLabel := "forget"
	if rec.created() {
		deleteLabel = "delete"
	}
	row := module.ListRow{
		ID:           rec.ID,
		Label:        rec.displayName(),
		Detail:       detail,
		Info:         info,
		Description:  desc,
		EnterAction:  variantAction("rename-agent", variant),
		EnterLabel:   "edit name",
		DeleteAction: variantAction("forget-agent", variant),
		DeleteLabel:  deleteLabel,
		Muted:        !view.connected,
		Tone:         tone,
	}
	if rec.created() {
		// c shows (and copies) the connection URL with
		// this client's PIN again, starting the server
		// first when stopped; Enter keeps editing the
		// name, like /login's provider rows.
		row.AltAction = variantAction("client-url", variant)
		row.AltLabel = "connection URL"
	}
	return row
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
	return m.registryListDialog(opts, listSettings)
}

// clientsListDialog builds the /login-mcp list: the same
// registry rows plus the Add row, like /login lists
// providers with Add custom provider. Opening it never
// starts the server; Add and c (connection URL) do.
func (m *Module) clientsListDialog(opts module.StartOptions) (*module.ListDialog, error) {
	return m.registryListDialog(opts, listLoginMCP)
}

// registryListDialog is the one list implementation behind
// both faces, so rename/forget/delete behave identically
// wherever they are pressed.
func (m *Module) registryListDialog(opts module.StartOptions, variant string) (*module.ListDialog, error) {
	views, running, err := m.agentsView(opts)
	if err != nil {
		return nil, err
	}
	dialog := &module.ListDialog{
		ConfirmDelete: true,
		RefreshAction: "refresh-list:" + variant,
	}
	if variant == listLoginMCP {
		dialog.Title = "MCP clients"
		dialog.Note = "Enter edit · c connection URL · ctrl+d delete/forget"
		if !running {
			dialog.Note = "server stopped — Add or c starts it"
		}
	} else {
		dialog.Title = "Linked agents"
		dialog.EmptyLines = []string{"No linked agents yet — connect a client with the URL from /start-mcp, or add one with /login-mcp."}
		if !running {
			dialog.Note = "server stopped — start it with /start-mcp"
		}
	}
	now := time.Now()
	for _, view := range views {
		dialog.Rows = append(dialog.Rows, agentRow(view, now, variant))
	}
	if variant == listLoginMCP {
		dialog.Rows = append(dialog.Rows, module.ListRow{
			ID:          "add-client",
			Label:       "Add MCP client",
			Detail:      "create with its own PIN",
			Info:        "Creates a client under a name you choose (e.g. Trabajo for ChatGPT web), generates its PIN, starts the server and shows its connection URL.",
			Description: "The PIN identifies the client whatever name it reports; deleting the client revokes it.",
			EnterAction: "add-client",
			EnterLabel:  "add",
		})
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

// ListAction runs one registry-list row action, from either
// face (settings Linked agents or /login-mcp MCP clients):
// rename-agent opens the generic text prompt prefilled with
// the display name; forget-agent deletes the registry entry
// only (a created client's PIN is revoked with it);
// add-client opens the Add prompt; client-url (c) shows the
// created client's connection dialog again, starting the
// server first when stopped; refresh-list rebuilds the list
// (a dialog over it closed). It runs on the TUI update loop
// and reads tab state from the dispatch snapshot, never from
// host methods that marshal back onto the loop.
func (m *Module) ListAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, action, rowID string) (module.CommandResult, error) {
	if variant, ok := strings.CutPrefix(action, "refresh-list:"); ok {
		dialog, err := m.registryListDialog(opts, variant)
		if err != nil {
			return module.CommandResult{}, err
		}
		return module.CommandResult{List: dialog}, nil
	}
	base, variant := splitVariantAction(action)
	switch base {
	case "add-client":
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Add MCP client",
			RowID: "add-client",
		}}, nil
	case "client-url":
		return m.clientURLResult(host, opts, variant, rowID)
	case "rename-agent":
		store, err := m.agentsStore(opts)
		if err != nil {
			return module.CommandResult{}, err
		}
		rec, found := store.Agent(rowID)
		if !found {
			dialog, err := m.registryListDialog(opts, variant)
			if err != nil {
				return module.CommandResult{}, err
			}
			return module.CommandResult{
				List:    dialog,
				Message: "That client is no longer in the registry.",
			}, nil
		}
		promptID := "rename-agent:" + rowID
		if variant == listLoginMCP {
			promptID = "rename-agent:" + listLoginMCP + ":" + rowID
		}
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title:   editNameTitle(rec),
			Initial: rec.displayName(),
			RowID:   promptID,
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
		dialog, err := m.registryListDialog(opts, variant)
		if err != nil {
			return module.CommandResult{}, err
		}
		result := module.CommandResult{List: dialog}
		if found && gone.created() {
			result.Message = "Deleted created client " + gone.displayName() + " — its PIN no longer works; its tabs and tasks stay."
		} else if found {
			result.Message = "Forgot linked agent " + gone.displayName() + " — reconnecting links it again as a new agent."
		}
		return result, nil
	}
	return module.CommandResult{}, fmt.Errorf("unknown MCP server list action %q", action)
}

// PromptAction receives a prompt's submitted text: the Add
// prompt ("add-client") or a rename prompt
// ("rename-agent:<id>", or "rename-agent:login-mcp:<id>"
// from /login-mcp). confirmed is the armed duplicate
// confirmation: the second Enter on the same text after the
// Note showed; editing or Esc cancelled it in the TUI, so an
// unconfirmed duplicate only re-arms.
func (m *Module) PromptAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, promptID, value string, confirmed bool) (module.CommandResult, error) {
	if promptID == "add-client" {
		return m.addClient(host, opts, value, confirmed)
	}
	rest, ok := strings.CutPrefix(promptID, "rename-agent:")
	if !ok || rest == "" {
		return module.CommandResult{}, fmt.Errorf("unknown MCP server prompt %q", promptID)
	}
	variant := listSettings
	if id, ok := strings.CutPrefix(rest, listLoginMCP+":"); ok {
		variant = listLoginMCP
		rest = id
	}
	if rest == "" {
		return module.CommandResult{}, fmt.Errorf("unknown MCP server prompt %q", promptID)
	}
	return m.renameAgent(opts, promptID, rest, value, confirmed, variant)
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

// editNameTitle is the rename prompt's title: a created
// client is a client, a linked agent is an agent.
func editNameTitle(rec agentRecord) string {
	if rec.created() {
		return "Edit client name"
	}
	return "Edit agent name"
}

// duplicateNameNote is the armed two-Enter note for taking a
// held name: it says exactly what the second Enter does to
// the holder — a linked agent with a custom name falls back
// to its reported name; a created holder is deleted and its
// PIN stops working; a holder whose reported name is the
// taken name is forgotten (reconnecting links it again,
// under a distinguishing name while the name stays held).
func duplicateNameNote(name string, holder agentRecord) string {
	switch {
	case holder.created():
		return fmt.Sprintf("Name %q is already used by created client %s. Press Enter again to confirm and replace it — that client will be deleted and its PIN will stop working (its tabs and tasks stay).",
			name, holder.displayName())
	case holder.CustomName == "":
		return fmt.Sprintf("Name %q is already used by %s. Press Enter again to confirm and replace it — that linked agent will be forgotten (its tabs and tasks stay; reconnecting links it again).",
			name, holder.displayName())
	default:
		return fmt.Sprintf("Name %q is already used by %s. Press Enter again to confirm and replace it.",
			name, holder.displayName())
	}
}

// renameAgent applies one rename submit: validation errors
// and an unconfirmed duplicate keep the prompt open (Error /
// armed Note); success, a clear and a no-op return to the
// sub-list refreshed, with a transcript message when
// something changed.
func (m *Module) renameAgent(opts module.StartOptions, promptID, id, value string, confirmed bool, variant string) (module.CommandResult, error) {
	store, err := m.agentsStore(opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	title := "Edit agent name"
	if rec, found := store.Agent(id); found {
		title = editNameTitle(rec)
	}
	custom, err := parseCustomName(value)
	if err != nil {
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: title, Initial: value, RowID: promptID,
			Error: err.Error(),
		}}, nil
	}
	out, err := store.RenameAgent(id, custom, confirmed)
	if err != nil {
		return module.CommandResult{}, err
	}
	if out.refusal != "" {
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: title, Initial: value, RowID: promptID,
			Error: out.refusal,
		}}, nil
	}
	if out.duplicate != nil {
		// First Enter on a taken name: nothing replaced, the
		// prompt stays open armed. The same text again
		// (confirmed) replaces.
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: title, Initial: value, RowID: promptID,
			Note:    duplicateNameNote(custom, *out.duplicate),
			Confirm: true,
		}}, nil
	}
	dialog, err := m.registryListDialog(opts, variant)
	if err != nil {
		return module.CommandResult{}, err
	}
	dialog.SelectedID = id
	result := module.CommandResult{List: dialog}
	switch {
	case !out.found:
		result.Message = "That client is no longer in the registry."
	case !out.changed:
		// Its own current name (or clearing an unset one):
		// a no-op, no warning, no message.
	case out.displaced != nil && out.displacedDeleted && out.displaced.created():
		m.refreshLiveClientNames(out.agent)
		result.Message = fmt.Sprintf("Renamed %s to %s; created client %s was deleted and its PIN no longer works.",
			out.prevName, out.agent.displayName(), out.displaced.displayName())
	case out.displaced != nil && out.displacedDeleted:
		m.refreshLiveClientNames(out.agent)
		result.Message = fmt.Sprintf("Renamed %s to %s; linked agent %s was forgotten.",
			out.prevName, out.agent.displayName(), out.displaced.displayName())
	case out.displaced != nil:
		m.refreshLiveClientNames(out.agent, *out.displaced)
		result.Message = fmt.Sprintf("Renamed %s to %s; %s lost the name and shows as %s again.",
			out.prevName, out.agent.displayName(),
			out.displaced.ReportedName, out.displaced.displayName())
	case out.agent.CustomName == "":
		m.refreshLiveClientNames(out.agent)
		result.Message = "Cleared the custom name — " + out.agent.ReportedName + " shows under its reported name again."
	default:
		m.refreshLiveClientNames(out.agent)
		result.Message = fmt.Sprintf("Renamed %s to %s.", out.prevName, out.agent.displayName())
	}
	return result, nil
}
