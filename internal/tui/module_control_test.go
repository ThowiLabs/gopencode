package tui

// Tests for external-client session controls (module_host.go):
// multi-tab clients, open/close/rename/set-model/list-models
// through the TaskHost, green traces, the strip naming the
// acting client, model preferences untouched, and full access
// to every open session — a client acts in another client's
// tab and in the user's own window; only an invented id is
// unknown. Fake model server only; no real model, key or
// account.

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// hostCall runs one TaskHost call from a goroutine (as a module
// handler would) and pumps Update until it answers.
func hostCall[T any](t *testing.T, pump *cmdPump, m *Model, what string, fn func() (T, error)) (T, error) {
	t.Helper()
	type result struct {
		value T
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		value, err := fn()
		ch <- result{value, err}
	}()
	var out result
	done := false
	*m = pump.pumpUntil(t, *m, what, func(Model) bool {
		select {
		case out = <-ch:
			done = true
		default:
		}
		return done
	})
	return out.value, out.err
}

// hostCallErr is hostCall for calls that only answer an error.
func hostCallErr(t *testing.T, pump *cmdPump, m *Model, what string, fn func() error) error {
	t.Helper()
	_, err := hostCall(t, pump, m, what, func() (struct{}, error) {
		return struct{}{}, fn()
	})
	return err
}

func testModelWithTwoModels(t *testing.T, srvURL string) Model {
	t.Helper()
	m := testModelWithFakeProvider(t, srvURL)
	m.providers[0].Models = []string{"acme-1", "acme-2"}
	m.providers[0].ModelCtx = map[string]int{"acme-1": 32768, "acme-2": 32768}
	return m
}

func lastTrace(s *Session) Message {
	if s == nil || len(s.messages) == 0 {
		return Message{}
	}
	return s.messages[len(s.messages)-1]
}

func TestModuleClientSessionControls(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithTwoModels(t, fake.URL)
	m.sessionStore = openTestPersistStore(t)
	// The local user's model preferences: set_model must never
	// touch them, in memory or on disk.
	selected := modelKey{Provider: "acme", Model: "acme-1"}
	m.prefs.Selected = &selected
	m.prefs.Recent = []modelKey{{Provider: "acme", Model: "acme-1"}}
	m.prefs.save()
	prefsBefore, err := os.ReadFile(modelPrefsFile())
	if err != nil {
		t.Fatal(err)
	}
	// A running server row, so the strip can name control actions.
	m.serverStatuses = map[string]module.ServerStatus{
		"testserver": {
			Running: true, Address: "127.0.0.1:9999", Clients: 2,
			IdleAfter: time.Minute, LastActivity: time.Now(),
		},
	}
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	clientB := module.ClientInfo{ID: "client-b", Name: "Claude Code", AuthMethod: "token-header", Kind: "mcp"}
	// The initial tab's legacy "s1" id migrates to a durable id
	// at its first save; pin a durable one so localID stays the
	// id list_sessions would report.
	m.sessions[0].id = NewDurableSessionID()
	localID := m.sessions[0].id

	aDefault, err := hostCall(t, pump, &m, "ensure A", func() (module.SessionInfo, error) {
		return host.EnsureClient(ctx, clientA)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hostCall(t, pump, &m, "ensure B", func() (module.SessionInfo, error) {
		return host.EnsureClient(ctx, clientB)
	}); err != nil {
		t.Fatal(err)
	}
	if m.active != 0 {
		t.Fatalf("active = %d after ensures, want focus unmoved", m.active)
	}

	// open_session: a second tab for A, origin-stamped, traced,
	// unseen, focus unmoved.
	opened, err := hostCall(t, pump, &m, "open second", func() (module.SessionInfo, error) {
		return host.OpenSession(ctx, clientA, "Second")
	})
	if err != nil {
		t.Fatal(err)
	}
	if opened.ID == aDefault.ID || opened.Title != "Second" || opened.ClientID != "client-a" {
		t.Fatalf("opened = %+v, want a new tab owned by A", opened)
	}
	second := m.sessionByID(opened.ID)
	if second == nil || second.OriginClient != "ChatGPT" || second.OriginKind != "mcp" {
		t.Fatalf("second tab origin = %+v, want ChatGPT/mcp", second)
	}
	if trace := lastTrace(second); trace.Role != "system" || trace.OriginClient != "ChatGPT" ||
		!strings.Contains(trace.Body, "opened this tab") {
		t.Fatalf("open trace = %+v, want a green system row", trace)
	}
	if !second.unseenActivity {
		t.Fatal("second tab has no unseen-activity dot after open")
	}
	if m.active != 0 || len(m.sessions) != 4 {
		t.Fatalf("active=%d sessions=%d, want focus unmoved with local+A+B+second", m.active, len(m.sessions))
	}
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "ChatGPT") ||
		!strings.Contains(strip, "opened tab") {
		t.Fatalf("strip does not name the open action: %q", strip)
	}

	// list_models: catalog + every open session with its model.
	catalog, err := hostCall(t, pump, &m, "list models", func() (module.ModelCatalog, error) {
		return host.ListModels(ctx, clientA)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Models) != 2 || catalog.Models[0].ID != "acme/acme-1" ||
		catalog.Models[1].ID != "acme/acme-2" || catalog.Models[1].Provider != "acme" {
		t.Fatalf("catalog models = %+v", catalog.Models)
	}
	if len(catalog.Sessions) != 4 {
		t.Fatalf("catalog sessions = %+v, want local + A default + A second + B default", catalog.Sessions)
	}
	for _, info := range catalog.Sessions {
		if info.Model != "acme/acme-1" {
			t.Fatalf("catalog session = %+v, want acme-1 everywhere yet", info)
		}
	}

	// set_model on A's second tab: session only, prefs intact.
	set, err := hostCall(t, pump, &m, "set model", func() (module.SessionInfo, error) {
		return host.SetModel(ctx, clientA, opened.ID, "acme/acme-2")
	})
	if err != nil {
		t.Fatal(err)
	}
	if set.Model != "acme/acme-2" || m.sessionByID(opened.ID).model != "acme/acme-2" {
		t.Fatalf("set_model = %+v, session model %q", set, m.sessionByID(opened.ID).model)
	}
	if m.sessionByID(aDefault.ID).model != "acme/acme-1" {
		t.Fatal("set_model changed the default tab too")
	}
	if m.prefs.Selected == nil || *m.prefs.Selected != selected ||
		len(m.prefs.Recent) != 1 || m.prefs.Recent[0] != selected {
		t.Fatalf("prefs after set_model = %+v, want untouched", m.prefs)
	}
	prefsAfter, err := os.ReadFile(modelPrefsFile())
	if err != nil {
		t.Fatal(err)
	}
	if string(prefsAfter) != string(prefsBefore) {
		t.Fatalf("model.json changed by set_model:\n%s\nwant:\n%s", prefsAfter, prefsBefore)
	}
	if trace := lastTrace(m.sessionByID(opened.ID)); trace.OriginClient != "ChatGPT" ||
		!strings.Contains(trace.Body, "changed the model to acme/acme-2") {
		t.Fatalf("set_model trace = %+v", trace)
	}
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "changed the model to acme/acme-2") {
		t.Fatalf("strip does not name the model change: %q", strip)
	}

	// Invalid model: error with the valid list; session unchanged.
	_, err = hostCall(t, pump, &m, "set invalid model", func() (module.SessionInfo, error) {
		return host.SetModel(ctx, clientA, opened.ID, "nope/nope-9")
	})
	if err == nil || !strings.Contains(err.Error(), "unknown model") ||
		!strings.Contains(err.Error(), "acme/acme-1") || !strings.Contains(err.Error(), "acme/acme-2") {
		t.Fatalf("invalid model error = %v, want the valid list", err)
	}
	if m.sessionByID(opened.ID).model != "acme/acme-2" {
		t.Fatal("invalid set_model changed the session model")
	}

	// No ownership restriction: B changes the model and renames
	// in A's tab and in the user's own window, traces naming B
	// as the actor; the foreign tabs keep their owner and
	// origin. Only an invented id is "unknown session", on
	// every control and on an explicit-session task.
	if _, err := hostCall(t, pump, &m, "B set model in local", func() (module.SessionInfo, error) {
		return host.SetModel(ctx, clientB, localID, "acme/acme-2")
	}); err != nil {
		t.Fatalf("B set_model in the user's window: %v", err)
	}
	if m.sessionByID(localID).model != "acme/acme-2" {
		t.Fatal("B set_model did not land in the user's window")
	}
	if trace := lastTrace(m.sessionByID(localID)); trace.OriginClient != "Claude Code" ||
		!strings.Contains(trace.Body, "changed the model to acme/acme-2") {
		t.Fatalf("cross-session set_model trace = %+v, want it naming Claude Code", trace)
	}
	if _, err := hostCall(t, pump, &m, "B set model back in local", func() (module.SessionInfo, error) {
		return host.SetModel(ctx, clientB, localID, "acme/acme-1")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := hostCall(t, pump, &m, "B rename A's second", func() (module.SessionInfo, error) {
		return host.RenameSession(ctx, clientB, opened.ID, "By B")
	}); err != nil {
		t.Fatalf("B rename in A's tab: %v", err)
	}
	if trace := lastTrace(m.sessionByID(opened.ID)); trace.OriginClient != "Claude Code" ||
		!strings.Contains(trace.Body, "renamed this tab to “By B”") {
		t.Fatalf("cross-session rename trace = %+v, want it naming Claude Code", trace)
	}
	if m.sessionByID(opened.ID).OriginClient != "ChatGPT" {
		t.Fatal("acting in A's tab re-stamped its origin to the actor")
	}
	if _, err := hostCall(t, pump, &m, "A rename second back", func() (module.SessionInfo, error) {
		return host.RenameSession(ctx, clientA, opened.ID, "Second")
	}); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []struct {
		what string
		fn   func() error
	}{
		{"set", func() error {
			_, err := host.SetModel(ctx, clientA, "ses_invented", "acme/acme-2")
			return err
		}},
		{"rename", func() error {
			_, err := host.RenameSession(ctx, clientA, "ses_invented", "Hijacked")
			return err
		}},
		{"close", func() error {
			_, err := host.CloseSession(ctx, clientA, "ses_invented")
			return err
		}},
		{"task", func() error {
			_, err := host.StartTask(ctx, module.TaskRequest{Client: clientA, Prompt: "hijack", SessionID: "ses_invented"})
			return err
		}},
	} {
		if err := hostCallErr(t, pump, &m, "invented "+attempt.what, attempt.fn); err == nil || err.Error() != "unknown session" {
			t.Fatalf("invented %s err = %v, want unknown session", attempt.what, err)
		}
	}
	if m.active != 0 {
		t.Fatal("cross-session actions stole focus")
	}

	// rename own tab, traced.
	renamed, err := hostCall(t, pump, &m, "rename second", func() (module.SessionInfo, error) {
		return host.RenameSession(ctx, clientA, opened.ID, "Renamed")
	})
	if err != nil || renamed.Title != "Renamed" {
		t.Fatalf("rename = %+v, %v", renamed, err)
	}
	if trace := lastTrace(m.sessionByID(opened.ID)); trace.OriginClient != "ChatGPT" ||
		!strings.Contains(trace.Body, "renamed this tab to “Renamed”") {
		t.Fatalf("rename trace = %+v", trace)
	}

	// Close the second tab: it is temporary, so the tab and its
	// history are discarded — no recently-closed copy and no
	// stored row. A's default tab traces the close, the strip
	// names it, focus unmoved.
	closed, err := hostCall(t, pump, &m, "close second", func() (module.SessionInfo, error) {
		return host.CloseSession(ctx, clientA, opened.ID)
	})
	if err != nil || closed.Title != "Renamed" {
		t.Fatalf("close = %+v, %v", closed, err)
	}
	if m.sessionByID(opened.ID) != nil {
		t.Fatal("closed tab is still open")
	}
	inClosed := false
	for _, s := range m.closed {
		if s.id == opened.ID {
			inClosed = true
		}
	}
	if inClosed {
		t.Fatal("temporary closed tab is in recently-closed")
	}
	if _, err := LoadPersistedSession(m.sessionStore, opened.ID); err == nil {
		t.Fatal("temporary closed session reached the store")
	}
	if trace := lastTrace(m.sessionByID(aDefault.ID)); trace.OriginClient != "ChatGPT" ||
		!strings.Contains(trace.Body, "closed the tab “Renamed”") {
		t.Fatalf("close trace in default tab = %+v", trace)
	}
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "ChatGPT") ||
		!strings.Contains(strip, "closed tab") {
		t.Fatalf("strip does not name the close: %q", strip)
	}
	if m.active != 0 {
		t.Fatal("close stole focus")
	}

	// Close the default tab too: the next task without a session
	// recreates a fresh default and runs there.
	if _, err := hostCall(t, pump, &m, "close default", func() (module.SessionInfo, error) {
		return host.CloseSession(ctx, clientA, aDefault.ID)
	}); err != nil {
		t.Fatal(err)
	}
	handle, err := hostCall(t, pump, &m, "task after close", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: clientA, Prompt: "hello again"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if handle.SessionID == aDefault.ID || handle.SessionID == opened.ID {
		t.Fatalf("task session = %q, want a recreated default tab", handle.SessionID)
	}
	m = pump.pumpUntil(t, m, "recreated-default task done", func(Model) bool {
		st, ok := host.TaskStatus(handle.ID)
		return ok && st.Terminal()
	})
	st, _ := host.TaskStatus(handle.ID)
	if st.State != module.TaskDone || !strings.Contains(st.Result, "answer: hello again") {
		t.Fatalf("recreated-default task = %+v", st)
	}
	if m.active != 0 {
		t.Fatal("recreated default stole focus")
	}

	// Idle preserved: while the control detail is fresh the
	// tick stays armed so it can clear itself; once it expires
	// and the idle window passes, the row is static idle text
	// and no countdown tick is needed.
	status0 := m.serverStatuses["testserver"]
	status0.LastActivity = time.Now().Add(-2 * time.Minute)
	m.serverStatuses["testserver"] = status0
	m.moduleHost.lastControlAt = time.Now()
	if !m.serverNeedsTick() {
		t.Fatal("fresh control detail does not arm the tick that clears it")
	}
	m.moduleHost.lastControlAt = time.Now().Add(-time.Minute)
	status := m.serverStatuses["testserver"]
	status.LastActivity = time.Now().Add(-2 * time.Minute)
	m.serverStatuses["testserver"] = status
	rows := m.serverStatusRows()
	if len(rows) != 1 || !strings.Contains(stripANSI(rows[0]), "idle") ||
		strings.Contains(stripANSI(rows[0]), "closed tab") {
		t.Fatalf("idle row = %v, want static idle without the control detail", rows)
	}
	if m.serverNeedsTick() {
		t.Fatal("idle server still needs a tick")
	}
}

// TestModuleSetModelRunningAndQueued: a running turn keeps the
// model it captured, a queued task picks up the model set while
// it waited.
func TestModuleSetModelRunningAndQueued(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithTwoModels(t, fake.URL)
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}

	aDefault, err := hostCall(t, pump, &m, "ensure A", func() (module.SessionInfo, error) {
		return host.EnsureClient(ctx, clientA)
	})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := hostCall(t, pump, &m, "open second", func() (module.SessionInfo, error) {
		return host.OpenSession(ctx, clientA, "Second")
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := hostCall(t, pump, &m, "first task", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: clientA, Prompt: "first task", SessionID: aDefault.ID})
	})
	if err != nil {
		t.Fatal(err)
	}
	// Wait until the first turn's request reached the fake
	// server (its model is captured by then), pumping Update so
	// the host watcher stays armed.
	m = pump.pumpUntil(t, m, "first request in flight", func(Model) bool {
		return len(fake.recordedModels()) == 1
	})
	second, err := hostCall(t, pump, &m, "second task queued", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: clientA, Prompt: "second task", SessionID: opened.ID})
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.State != module.TaskQueued {
		t.Fatalf("second task state = %q, want queued behind the first", second.State)
	}
	// Change both models mid-flight: the running turn keeps
	// acme-1, the queued task starts on acme-2.
	if _, err := hostCall(t, pump, &m, "set running model", func() (module.SessionInfo, error) {
		return host.SetModel(ctx, clientA, aDefault.ID, "acme/acme-2")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := hostCall(t, pump, &m, "set queued model", func() (module.SessionInfo, error) {
		return host.SetModel(ctx, clientA, opened.ID, "acme/acme-2")
	}); err != nil {
		t.Fatal(err)
	}
	fake.releaseFirst()
	m = pump.pumpUntil(t, m, "both tasks done", func(Model) bool {
		a, _ := host.TaskStatus(first.ID)
		b, _ := host.TaskStatus(second.ID)
		return a.Terminal() && b.Terminal()
	})
	if got := fake.recordedModels(); len(got) != 2 || got[0] != "acme-1" || got[1] != "acme-2" {
		t.Fatalf("request models = %v, want [acme-1 acme-2] (running kept, queued applied)", got)
	}
}

// TestModuleLiveUnownedClientTabsRebind: client tabs are
// temporary and do not come back after a relaunch, but the
// origin/rebind machinery stays for live tabs whose ownership
// record is missing (and for a future persistence switch).
// The reconnecting client rebinds them instead of spawning a
// fresh tab per message: the first in tab order becomes the
// default, the rest stay owned extras, a different client
// cannot claim them as its own (acting in them is full access,
// claiming is not), and listing alone creates nothing.
func TestModuleLiveUnownedClientTabsRebind(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithTwoModels(t, fake.URL)
	m.sessionStore = openTestPersistStore(t)
	// Live unowned tabs: origin stamped, no sessionClients
	// entry. Two ChatGPT tabs and one Claude tab.
	restored := func(id, title, origin string) Session {
		s := newSession(id, "acme/acme-1", "build")
		s.title = title
		s.customTitle = true
		s.dir = m.cwd
		s.clientOwned = true
		s.OriginClient = origin
		s.OriginKind = "mcp"
		return s
	}
	m.sessions = append(m.sessions,
		restored("ses_restored_gpt_1", "ChatGPT", "ChatGPT"),
		restored("ses_restored_gpt_2", "ChatGPT extra", "ChatGPT"),
		restored("ses_restored_claude", "Claude", "Claude"),
	)
	localID := m.sessions[0].id
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	// A fresh connection id after reconnect; the
	// name variant differs in case on purpose.
	gpt := module.ClientInfo{ID: "stable-gpt", Name: "chatgpt", AuthMethod: "token-query", Kind: "mcp"}
	claude := module.ClientInfo{ID: "stable-claude", Name: "Claude", AuthMethod: "token-query", Kind: "mcp"}

	// Listing models first (a read): every open session is
	// reported with its model, and nothing is created.
	catalog, err := hostCall(t, pump, &m, "list models after reconnect", func() (module.ModelCatalog, error) {
		return host.ListModels(ctx, gpt)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Sessions) != 4 {
		t.Fatalf("catalog sessions = %+v, want local + 3 live client tabs", catalog.Sessions)
	}
	if len(m.sessions) != 4 {
		t.Fatalf("sessions = %d after list, want 4 (nothing created)", len(m.sessions))
	}

	// A task without session_id lands in the first live client tab.
	handle, err := hostCall(t, pump, &m, "task after reconnect", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: gpt, Prompt: "hello again"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if handle.SessionID != "ses_restored_gpt_1" {
		t.Fatalf("task session = %q, want first live tab ses_restored_gpt_1", handle.SessionID)
	}
	if len(m.sessions) != 4 {
		t.Fatalf("sessions = %d after task, want 4 (no new tab)", len(m.sessions))
	}
	m = pump.pumpUntil(t, m, "live-tab task done", func(Model) bool {
		st, ok := host.TaskStatus(handle.ID)
		return ok && st.Terminal()
	})
	// The green origin survived and the message accumulated in
	// the live tab.
	tab := m.sessionByID("ses_restored_gpt_1")
	found := false
	for _, msg := range tab.messages {
		if msg.Role == "user" && msg.Body == "hello again" && msg.OriginClient != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("live tab messages = %+v, want the green user message", tab.messages)
	}

	// The extra live tab is owned: an explicit-session task
	// and controls accept it. Claude's live tab and the
	// local tab are equally open to ChatGPT (full access), and
	// Claude acting in ChatGPT's tabs does not claim them.
	extra, err := hostCall(t, pump, &m, "task in live extra", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: gpt, Prompt: "in extra", SessionID: "ses_restored_gpt_2"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if extra.SessionID != "ses_restored_gpt_2" {
		t.Fatalf("extra task session = %q, want ses_restored_gpt_2", extra.SessionID)
	}
	m = pump.pumpUntil(t, m, "extra task done", func(Model) bool {
		st, ok := host.TaskStatus(extra.ID)
		return ok && st.Terminal()
	})
	for _, attempt := range []struct {
		what   string
		client module.ClientInfo
		target string
		title  string
	}{
		{"gpt on claude live", gpt, "ses_restored_claude", "Claude"},
		{"gpt on local", gpt, localID, m.sessionByID(localID).title},
		{"claude on gpt live", claude, "ses_restored_gpt_1", "ChatGPT"},
		{"claude on gpt extra", claude, "ses_restored_gpt_2", "ChatGPT extra"},
	} {
		if _, err := hostCall(t, pump, &m, attempt.what, func() (module.SessionInfo, error) {
			return host.RenameSession(ctx, attempt.client, attempt.target, attempt.title)
		}); err != nil {
			t.Fatalf("%s rename err = %v, want full access to any open tab", attempt.what, err)
		}
	}
	if len(m.sessions) != 4 {
		t.Fatalf("sessions = %d after cross-session renames, want 4", len(m.sessions))
	}
	// Acting never claims: ChatGPT's live tabs still belong
	// to ChatGPT after Claude renamed in them.
	if owner, ok := m.moduleHost.sessionClients["ses_restored_gpt_1"]; !ok || owner.ID != gpt.ID {
		t.Fatalf("gpt tab owner after claude acted = %+v, want still gpt", owner)
	}

	// Claude reconnecting rebinds its own live tab as its
	// default, still without creating anything.
	claudeHandle, err := hostCall(t, pump, &m, "claude task after reconnect", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: claude, Prompt: "bonjour"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if claudeHandle.SessionID != "ses_restored_claude" {
		t.Fatalf("claude task session = %q, want ses_restored_claude", claudeHandle.SessionID)
	}
	if len(m.sessions) != 4 || m.active != 0 {
		t.Fatalf("sessions=%d active=%d, want 4 tabs, focus unmoved", len(m.sessions), m.active)
	}
	m = pump.pumpUntil(t, m, "claude task done", func(Model) bool {
		st, ok := host.TaskStatus(claudeHandle.ID)
		return ok && st.Terminal()
	})

	// Closing the (rebound) default recreates a fresh default on
	// the next task, even though the extra tab stays open —
	// phase 2 semantics, unchanged by rebind.
	if _, err := hostCall(t, pump, &m, "close rebound default", func() (module.SessionInfo, error) {
		return host.CloseSession(ctx, gpt, "ses_restored_gpt_1")
	}); err != nil {
		t.Fatal(err)
	}
	recreated, err := hostCall(t, pump, &m, "task after closing default", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: gpt, Prompt: "fresh default"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if recreated.SessionID == "ses_restored_gpt_1" || recreated.SessionID == "ses_restored_gpt_2" {
		t.Fatalf("recreated default = %q, want a brand-new tab", recreated.SessionID)
	}
	m = pump.pumpUntil(t, m, "recreated task done", func(Model) bool {
		st, ok := host.TaskStatus(recreated.ID)
		return ok && st.Terminal()
	})
}

// TestModuleClientActsInUserWindow is the reported failure: the
// user's own "New session" window showed yours:false and the
// client self-refused to work there. Full access means the
// client runs its task explicitly in that window — no new tab
// opened, the prompt green and named as the client, the strip
// naming it while it runs — and direct calls, set_model,
// rename and close accept the window too.
func TestModuleClientActsInUserWindow(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithTwoModels(t, fake.URL)
	m.sessionStore = openTestPersistStore(t)
	m.serverStatuses = map[string]module.ServerStatus{
		"testserver": {
			Running: true, Address: "127.0.0.1:9999", Clients: 1,
			IdleAfter: time.Minute, LastActivity: time.Now(),
		},
	}
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	m.sessions[0].id = NewDurableSessionID()
	localID := m.sessions[0].id
	m.sessions[0].title = "New session"
	tabsBefore := len(m.sessions)

	handle, err := hostCall(t, pump, &m, "task in user window", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: clientA, Prompt: "first list downloads", SessionID: localID})
	})
	if err != nil {
		t.Fatalf("start_task in the user's window: %v", err)
	}
	if handle.SessionID != localID {
		t.Fatalf("task session = %q, want the user's window %q", handle.SessionID, localID)
	}
	if len(m.sessions) != tabsBefore {
		t.Fatalf("sessions = %d, want %d (no new tab opened)", len(m.sessions), tabsBefore)
	}
	// While it runs, the strip names the acting client, and the
	// prompt in the user's window is green, named ChatGPT.
	m = pump.pumpUntil(t, m, "user-window task in flight", func(Model) bool {
		return len(fake.recordedModels()) == 1
	})
	if strip := stripANSI(strings.Join(m.serverStatusRows(), "\n")); !strings.Contains(strip, "ChatGPT") {
		t.Fatalf("strip does not name the acting client: %q", strip)
	}
	local := m.sessionByID(localID)
	found := false
	for _, msg := range local.messages {
		if msg.Role == "user" && msg.Body == "first list downloads" && msg.OriginClient == "ChatGPT" && msg.OriginKind == "mcp" {
			found = true
		}
	}
	if !found {
		t.Fatalf("user window messages = %+v, want the green ChatGPT prompt", local.messages)
	}
	if local.OriginClient != "" {
		t.Fatalf("user window origin re-stamped to %q, want untouched", local.OriginClient)
	}
	fake.releaseFirst()
	m = pump.pumpUntil(t, m, "user-window task done", func(Model) bool {
		st, ok := host.TaskStatus(handle.ID)
		return ok && st.Terminal()
	})
	if st, _ := host.TaskStatus(handle.ID); st.State != module.TaskDone {
		t.Fatalf("user-window task = %+v, want done", st)
	}

	// Direct shell in the user's window: green row naming the
	// client, no new tab.
	shelled, err := hostCall(t, pump, &m, "direct shell in user window", func() (module.DirectToolResult, error) {
		return host.DirectTool(ctx, module.DirectToolRequest{
			Client: clientA, SessionID: localID, Name: "shell",
			Args: directArgs(t, map[string]any{"command": "echo in-user-window"}),
		})
	})
	if err != nil || shelled.IsError || shelled.SessionID != localID ||
		!strings.Contains(shelled.Text, "in-user-window") {
		t.Fatalf("direct shell in user window = %+v, %v", shelled, err)
	}
	if row := lastTrace(m.sessionByID(localID)); row.Title != "shell" || row.OriginClient != "ChatGPT" {
		t.Fatalf("direct row in user window = %+v, want green shell row naming ChatGPT", row)
	}
	if len(m.sessions) != tabsBefore {
		t.Fatalf("sessions = %d after direct call, want %d", len(m.sessions), tabsBefore)
	}

	// set_model, rename and close accept the user's window too.
	if _, err := hostCall(t, pump, &m, "set model in user window", func() (module.SessionInfo, error) {
		return host.SetModel(ctx, clientA, localID, "acme/acme-2")
	}); err != nil {
		t.Fatalf("set_model in the user's window: %v", err)
	}
	if _, err := hostCall(t, pump, &m, "rename user window", func() (module.SessionInfo, error) {
		return host.RenameSession(ctx, clientA, localID, "Downloads")
	}); err != nil {
		t.Fatalf("rename the user's window: %v", err)
	}
	if trace := lastTrace(m.sessionByID(localID)); trace.OriginClient != "ChatGPT" ||
		!strings.Contains(trace.Body, "renamed this tab to “Downloads”") {
		t.Fatalf("rename trace in user window = %+v", trace)
	}
	// The human session persists with the client's green work.
	stored, err := LoadPersistedSession(m.sessionStore, localID)
	if err != nil {
		t.Fatalf("user window did not persist: %v", err)
	}
	storedGreen := map[string]bool{}
	for _, msg := range stored.messages {
		if msg.OriginClient == "ChatGPT" {
			storedGreen[msg.Body] = true
		}
	}
	if !storedGreen["first list downloads"] {
		t.Fatalf("stored user window lacks green client prompt: %+v", stored.messages)
	}
	if _, err := hostCall(t, pump, &m, "close user window", func() (module.SessionInfo, error) {
		return host.CloseSession(ctx, clientA, localID)
	}); err != nil {
		t.Fatalf("close the user's window: %v", err)
	}
	if m.sessionByID(localID) != nil {
		t.Fatal("user window still open after client closed it")
	}
	inClosed := false
	for _, s := range m.closed {
		if s.id == localID {
			inClosed = true
		}
	}
	if !inClosed {
		t.Fatal("closed human window is not in recently-closed")
	}
	if _, err := LoadPersistedSession(m.sessionStore, localID); err != nil {
		t.Fatalf("closed human window row lost: %v", err)
	}
}

// TestModuleListSessionsReportsDurableID: a fresh local tab
// carries the legacy in-memory id "s1", which the first save
// migrates. list_sessions must report the durable id, so the
// session_id a client was told stays valid for later calls.
func TestModuleListSessionsReportsDurableID(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	m.sessionStore = openTestPersistStore(t)
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	if m.sessions[0].id != "s1" {
		t.Fatalf("initial tab id = %q, want legacy s1", m.sessions[0].id)
	}
	listed, err := hostCall(t, pump, &m, "list sessions", func() ([]module.SessionInfo, error) {
		return host.ListSessions(clientA), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || !isDurableSessionID(listed[0].ID) {
		t.Fatalf("listed = %+v, want one session with a durable id", listed)
	}
	if listed[0].ID != m.sessions[0].id {
		t.Fatalf("listed id %q != tab id %q", listed[0].ID, m.sessions[0].id)
	}
	// The reported id targets the window and stays the same
	// after the task's first save.
	handle, err := hostCall(t, pump, &m, "task in listed window", func() (module.TaskHandle, error) {
		return host.StartTask(context.Background(), module.TaskRequest{
			Client: clientA, Prompt: "hello", SessionID: listed[0].ID,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if handle.SessionID != listed[0].ID {
		t.Fatalf("task session = %q, want listed %q", handle.SessionID, listed[0].ID)
	}
	m = pump.pumpUntil(t, m, "listed-window task done", func(Model) bool {
		st, ok := host.TaskStatus(handle.ID)
		return ok && st.Terminal()
	})
	if m.sessions[0].id != listed[0].ID {
		t.Fatalf("tab id migrated to %q after save, want stable %q", m.sessions[0].id, listed[0].ID)
	}
}
