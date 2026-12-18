package tui

// Tests for the host bridge (module_host.go): a fake server
// module contributes slash commands that appear in the popup and
// dispatch, disabling it stops it and removes its commands, and
// the TaskHost runs remote tasks from two clients in dedicated
// tabs, serialized FIFO, against a fake model server. No real
// model, key or account.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// testServerModule is a fake server module: start/stop commands,
// a status, and counters. It never opens a socket.
type testServerModule struct {
	mu            sync.Mutex
	running       bool
	starts        int
	stops         int
	authExtra     int
	token         string
	dialogActions []string
}

func (s *testServerModule) ID() string      { return "testserver" }
func (s *testServerModule) Name() string    { return "Test server" }
func (s *testServerModule) Version() string { return "0.1-test" }
func (s *testServerModule) Commands() []module.CommandInfo {
	return []module.CommandInfo{
		{Name: "start-test", Description: "Start test server", TakesArgs: true},
		{Name: "stop-test", Description: "Stop test server"},
		{Name: "auth-extra", Description: "Module clients, not providers"},
	}
}

func (s *testServerModule) statusLocked() module.ServerStatus {
	if !s.running {
		return module.ServerStatus{}
	}
	token := s.token
	if token == "" {
		token = "test-token"
	}
	return module.ServerStatus{
		Running:      true,
		Address:      "127.0.0.1:9999",
		URL:          "http://127.0.0.1:9999/mcp",
		TokenURL:     "http://127.0.0.1:9999/mcp?token=" + token,
		Clients:      2,
		IdleAfter:    time.Minute,
		LastActivity: time.Now(),
	}
}

func (s *testServerModule) Start(host module.TaskHost, opts module.StartOptions) (module.ServerInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = true
	s.starts++
	st := s.statusLocked()
	return module.ServerInfo{Address: st.Address, URL: st.URL, TokenURL: st.TokenURL}, nil
}

func (s *testServerModule) Stop(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		s.stops++
	}
	s.running = false
	return nil
}

func (s *testServerModule) Status() module.ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked()
}

func (s *testServerModule) RunCommand(ctx context.Context, host module.TaskHost, opts module.StartOptions, name string, args []string) (module.CommandResult, error) {
	switch name {
	case "start-test":
		info, err := s.Start(host, opts)
		if err != nil {
			return module.CommandResult{}, err
		}
		st := s.Status()
		return module.CommandResult{
			Message: "Test server running at " + info.URL,
			Dialog:  s.dialog(info.TokenURL),
			Status:  &st,
		}, nil
	case "auth-extra":
		s.mu.Lock()
		s.authExtra++
		s.mu.Unlock()
		return module.CommandResult{Message: "auth-extra ran"}, nil
	case "stop-test":
		if err := s.Stop(ctx); err != nil {
			return module.CommandResult{}, err
		}
		st := s.Status()
		return module.CommandResult{Message: "Test server stopped.", Status: &st}, nil
	}
	return module.CommandResult{}, fmt.Errorf("unknown command %q", name)
}

// dialog is the fake's short connection dialog with a Ctrl+R
// confirm key action, like the MCP server's.
func (s *testServerModule) dialog(tokenURL string) *module.CommandDialog {
	return &module.CommandDialog{
		ID:       "test-server",
		Title:    "Test server",
		Lines:    []string{"Local URL · global token:", tokenURL, "", "FULL ACCESS: anyone with this URL has shell access."},
		CopyText: tokenURL,
		KeyActions: []module.DialogKeyAction{{
			Key: "ctrl+r", Label: "rotate token", Action: "rotate",
			Confirm: true, ConfirmLabel: "Press Ctrl+R again — global clients disconnect",
		}},
	}
}

// DialogAction rotates the fake token when confirmed, returning
// the refreshed dialog, a client migration and a trace.
func (s *testServerModule) DialogAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, dialogID, action string, confirmed bool) (module.CommandResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialogActions = append(s.dialogActions, action)
	if !confirmed {
		return module.CommandResult{}, nil
	}
	s.token = "rotated-token"
	st := s.statusLocked()
	return module.CommandResult{
		Dialog:           s.dialog(st.TokenURL),
		Status:           &st,
		ClientMigrations: []module.ClientMigration{{FromID: "old-client", ToID: "new-client"}},
		Trace:            "PIN regenerated — global-token clients must reconnect with the new URL.",
		TraceActor:       module.ClientInfo{Name: "user"},
	}, nil
}

func testModelWithServerModule(t *testing.T) (Model, *testServerModule) {
	t.Helper()
	isolateConfigDir(t)
	prev := pluginCommandRegistry
	t.Cleanup(func() { pluginCommandRegistry = prev })
	m := New(t.TempDir())
	reg := module.NewRegistry()
	srv := &testServerModule{}
	if err := reg.Register(srv); err != nil {
		t.Fatal(err)
	}
	m.modules = reg
	m.disabledModules = nil
	m.providers = nil
	m.sessions[0].model = ""
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	return m, srv
}

func TestModuleCommandAppearsDispatchesAndDisappears(t *testing.T) {
	t.Setenv("TERM", "dumb") // copy reports failure honestly, no OSC52 in test output
	m, srv := testModelWithServerModule(t)

	// The commands are in the popup list and known to submit.
	found := map[string]bool{}
	for _, c := range m.slashFiltered("test") {
		found[c.name] = true
	}
	if !found["start-test"] || !found["stop-test"] {
		t.Fatalf("slashFiltered(test) = %v, want start-test and stop-test", found)
	}
	if !m.isKnownSlash("start-test") || !m.slashTakesArgs("start-test") {
		t.Fatal("start-test not known / not marked as taking args")
	}
	// The built-in list is untouched: still ocd's 50.
	if got := len(slashCommands); got != 50 {
		t.Fatalf("built-in slashCommands = %d, want 50", got)
	}

	// Dispatch opens the result dialog with the copyable URL and
	// records the server status for the strip.
	ok, _ := m.runSlashCommandArgs("start-test", nil)
	if !ok {
		t.Fatal("runSlashCommandArgs(start-test) not handled")
	}
	if srv.starts != 1 || !srv.Status().Running {
		t.Fatalf("server starts=%d running=%v, want 1/true", srv.starts, srv.Status().Running)
	}
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil {
		t.Fatalf("dialog = %v, want the module-command dialog", m.dialog.kind)
	}
	if !strings.Contains(m.moduleDialog.copyText, "token=test-token") {
		t.Fatalf("dialog copy text = %q, want the token URL", m.moduleDialog.copyText)
	}
	if rows := m.serverStatusRows(); len(rows) != 1 || !strings.Contains(rows[0], "Test server running") {
		t.Fatalf("server status rows = %v, want one running row", rows)
	}
	if strip := strings.Join(m.statusStrip(), "\n"); !strings.Contains(strip, "Test server running") {
		t.Fatalf("status strip does not show the server:\n%s", strip)
	}

	// Enter on the focused Copy link button copies (and reports
	// the dumb terminal honestly); the dialog stays open.
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil || !m.moduleDialog.copyFailed {
		t.Fatalf("after copy Enter: dialog=%v state=%+v, want open with copyFailed", m.dialog.kind, m.moduleDialog)
	}
	// Esc closes only the dialog; the server keeps running.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after Esc, want closed", m.dialog.kind)
	}
	if !srv.Status().Running || len(m.serverStatuses) != 1 {
		t.Fatal("Esc stopped the server, want it still running")
	}

	// /modules shows the live state; Enter opens the status view.
	m.openDialog(dialogModules)
	rows := m.dialogRows()
	if len(rows) != 1 || rows[0].action != "module-status:testserver" {
		t.Fatalf("modules rows = %+v, want the status action", rows)
	}
	if !strings.Contains(rows[0].detail, "running") {
		t.Fatalf("modules detail = %q, want it to show running", rows[0].detail)
	}
	m.runDialogAction()
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil || !strings.Contains(m.moduleDialog.title, "status") {
		t.Fatalf("dialog = %v, want the status view", m.dialog.kind)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	// Disabling the module stops the server and removes its
	// commands from the popup and dispatch.
	m.setModuleDisabled("testserver", true)
	if srv.Status().Running || srv.stops != 1 {
		t.Fatalf("after disable: running=%v stops=%d, want stopped once", srv.Status().Running, srv.stops)
	}
	if m.isKnownSlash("start-test") {
		t.Fatal("start-test still known while the module is disabled")
	}
	for _, c := range m.slashFiltered("test") {
		if c.name == "start-test" || c.name == "stop-test" {
			t.Fatalf("disabled module command %q still in the popup", c.name)
		}
	}
	if ok, _ := m.runSlashCommandArgs("start-test", nil); ok {
		t.Fatal("start-test dispatched while the module is disabled")
	}
	if len(m.serverStatuses) != 0 {
		t.Fatal("server status row survived disabling the module")
	}

	// Re-enabling brings the commands back (the server stays
	// stopped until its start command runs).
	m.setModuleDisabled("testserver", false)
	if !m.isKnownSlash("start-test") {
		t.Fatal("start-test not known after re-enabling the module")
	}
	if srv.Status().Running {
		t.Fatal("re-enabling restarted the server, want it stopped")
	}
}

// TestModuleDialogKeyActionConfirm: a dialog key action arms
// on the first press (hint names it, confirm line shows),
// any other key disarms, Esc disarms and closes, and only the
// second press dispatches — refreshing the dialog in place
// and applying the result's client migration and trace.
func TestModuleDialogKeyActionConfirm(t *testing.T) {
	t.Setenv("TERM", "dumb")
	m, srv := testModelWithServerModule(t)
	host := m.ensureModuleHost()
	host.sessionClients["sess-1"] = module.ClientInfo{ID: "old-client", Name: "ChatGPT"}
	host.clientSessions["old-client"] = map[string]bool{"sess-1": true}
	host.clientDefault["old-client"] = "sess-1"

	if ok, _ := m.runSlashCommandArgs("start-test", nil); !ok {
		t.Fatal("start-test not handled")
	}
	viewHas(t, render120x32(t, m), "Ctrl+R rotate token", "Copy link", "Close")
	m = press(t, m, tea.KeyCtrlR) // arm
	if len(srv.dialogActions) != 0 {
		t.Fatalf("first Ctrl+R dispatched: %v", srv.dialogActions)
	}
	viewHas(t, render120x32(t, m), "Press Ctrl+R again — global clients disconnect")
	m = typeText(t, m, "x") // any other key disarms
	if view := stripANSI(render120x32(t, m)); strings.Contains(view, "Press Ctrl+R again") {
		t.Fatal("another key did not disarm the dialog action")
	}
	m = press(t, m, tea.KeyCtrlR)  // arm again
	m = press(t, m, tea.KeyEscape) // disarm + close
	if m.dialog.kind != dialogNone || len(srv.dialogActions) != 0 {
		t.Fatalf("Esc armed: dialog %v actions %v, want closed and nothing dispatched", m.dialog.kind, srv.dialogActions)
	}
	if ok, _ := m.runSlashCommandArgs("start-test", nil); !ok {
		t.Fatal("start-test reopen not handled")
	}
	m = press(t, m, tea.KeyCtrlR)
	m = press(t, m, tea.KeyCtrlR) // execute
	if len(srv.dialogActions) != 1 {
		t.Fatalf("dialog actions = %v, want one confirmed dispatch", srv.dialogActions)
	}
	if m.dialog.kind != dialogModuleCommand || m.moduleDialog == nil ||
		!strings.Contains(m.moduleDialog.copyText, "token=rotated-token") {
		t.Fatalf("dialog after rotate = %+v, want refreshed in place with the new URL", m.moduleDialog)
	}
	if owner := host.sessionClients["sess-1"]; owner.ID != "new-client" ||
		!host.clientSessions["new-client"]["sess-1"] || host.clientDefault["new-client"] != "sess-1" {
		t.Fatalf("host ownership not migrated: owner %+v sessions %v default %v",
			owner, host.clientSessions, host.clientDefault)
	}
	traced := false
	for _, msg := range m.sessions[0].messages {
		if strings.Contains(msg.Body, "PIN regenerated") && msg.OriginClient == "user" {
			traced = true
		}
		if strings.Contains(msg.Body, "rotated-token") {
			t.Fatal("trace/message leaked the new token")
		}
	}
	if !traced {
		t.Fatal("rotation trace missing from the transcript")
	}
}

// blockingChatServer is a fake OpenAI-compatible model server:
// agent turns (requests with tools) answer from the prompt, the
// "first" prompt blocks until released, and title requests
// (no tools) answer at once.
type blockingChatServer struct {
	*httptest.Server
	release chan struct{}
	started chan string
	once    sync.Once
	mu      sync.Mutex
	models  []string // model of each agent-turn request, in order
}

func newBlockingChatServer(t *testing.T) *blockingChatServer {
	t.Helper()
	f := &blockingChatServer{release: make(chan struct{}), started: make(chan string, 16)}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openai.ChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := ""
		for _, msg := range req.Messages {
			if msg.Role == "user" {
				prompt = msg.Content
			}
		}
		answer := "answer: " + prompt
		if len(req.Tools) == 0 {
			answer = "Remote task"
		} else {
			f.mu.Lock()
			f.models = append(f.models, req.Model)
			f.mu.Unlock()
			f.started <- prompt
			if strings.Contains(prompt, "first") {
				select {
				case <-f.release:
				case <-r.Context().Done():
					return
				}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", answer)
		fmt.Fprintln(w, "data: [DONE]")
	}))
	t.Cleanup(f.Close)
	return f
}

// recordedModels is the model each agent-turn request carried.
func (f *blockingChatServer) recordedModels() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.models...)
}

func (f *blockingChatServer) releaseFirst() {
	f.once.Do(func() { close(f.release) })
}

// cmdPump simulates the Bubble Tea runtime for host tests:
// commands run on goroutines, their messages feed back into
// Update, and the commands Update returns run the same way.
type cmdPump struct {
	msgs chan tea.Msg
}

func newCmdPump() *cmdPump { return &cmdPump{msgs: make(chan tea.Msg, 256)} }

func (p *cmdPump) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	go func() {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				p.run(sub)
			}
			return
		}
		if msg != nil {
			p.msgs <- msg
		}
	}()
}

// pumpUntil drives Update until cond holds or the deadline
// passes. It returns the final model.
func (p *cmdPump) pumpUntil(t *testing.T, m Model, what string, cond func(Model) bool) Model {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond(m) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case msg := <-p.msgs:
			updated, cmd := m.Update(msg)
			m = updated.(Model)
			p.run(cmd)
		case <-time.After(50 * time.Millisecond):
		}
	}
	return m
}

func testModelWithFakeProvider(t *testing.T, srvURL string) Model {
	t.Helper()
	isolateConfigDir(t)
	prev := pluginCommandRegistry
	t.Cleanup(func() { pluginCommandRegistry = prev })
	m := New(t.TempDir())
	m.providers = []customProvider{{
		ID: "acme", Name: "Acme", BaseURL: srvURL + "/v1",
		Models: []string{"acme-1"}, ModelCtx: map[string]int{"acme-1": 32768},
	}}
	m.sessions[0].model = "acme/acme-1"
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	return m
}

func TestModuleHostMultiClientFIFO(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))

	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	clientB := module.ClientInfo{ID: "client-b", Name: "Claude Code", AuthMethod: "token-header", Kind: "mcp"}

	// Both clients connect: each gets a dedicated tab, focus
	// stays on the local session.
	type ensureResult struct {
		info module.SessionInfo
		err  error
	}
	ensureCh := make(chan ensureResult, 2)
	go func() {
		info, err := host.EnsureClient(context.Background(), clientA)
		ensureCh <- ensureResult{info, err}
	}()
	go func() {
		info, err := host.EnsureClient(context.Background(), clientB)
		ensureCh <- ensureResult{info, err}
	}()
	ensured := map[string]module.SessionInfo{}
	m = pump.pumpUntil(t, m, "both clients ensured", func(m Model) bool {
		for len(ensureCh) > 0 {
			res := <-ensureCh
			if res.err != nil {
				t.Fatalf("EnsureClient: %v", res.err)
			}
			ensured[res.info.ClientID] = res.info
		}
		return len(ensured) == 2
	})
	if ensured["client-a"].ID == ensured["client-b"].ID {
		t.Fatal("both clients share one session, want dedicated tabs")
	}
	if m.active != 0 {
		t.Fatalf("active tab = %d, want focus unmoved (0)", m.active)
	}
	if len(m.sessions) != 3 {
		t.Fatalf("sessions = %d, want local + 2 client tabs", len(m.sessions))
	}

	// A starts a blocking task; B's task queues behind it (no
	// busy error), in B's own tab.
	type startResult struct {
		handle module.TaskHandle
		err    error
	}
	startCh := make(chan startResult, 2)
	go func() {
		h, err := host.StartTask(context.Background(), module.TaskRequest{Client: clientA, Prompt: "first task"})
		startCh <- startResult{h, err}
	}()
	var handleA module.TaskHandle
	m = pump.pumpUntil(t, m, "task A accepted", func(m Model) bool {
		select {
		case res := <-startCh:
			if res.err != nil {
				t.Fatalf("StartTask A: %v", res.err)
			}
			handleA = res.handle
			return true
		default:
			return false
		}
	})
	if handleA.State != module.TaskRunning {
		t.Fatalf("task A state = %q, want running", handleA.State)
	}
	if handleA.SessionID != ensured["client-a"].ID {
		t.Fatalf("task A session = %q, want client A's tab %q", handleA.SessionID, ensured["client-a"].ID)
	}
	go func() {
		h, err := host.StartTask(context.Background(), module.TaskRequest{Client: clientB, Prompt: "second task"})
		startCh <- startResult{h, err}
	}()
	var handleB module.TaskHandle
	m = pump.pumpUntil(t, m, "task B accepted", func(m Model) bool {
		select {
		case res := <-startCh:
			if res.err != nil {
				t.Fatalf("StartTask B: %v", res.err)
			}
			handleB = res.handle
			return true
		default:
			return false
		}
	})
	if handleB.State != module.TaskQueued {
		t.Fatalf("task B state = %q, want queued behind A", handleB.State)
	}
	if st, ok := host.TaskStatus(handleB.ID); !ok || st.QueuePosition != 1 {
		t.Fatalf("task B status = %+v, want queue position 1", st)
	}
	if handleA.ID == handleB.ID || len(handleA.ID) < 32 {
		t.Fatalf("task ids %q / %q, want distinct high-entropy ids", handleA.ID, handleB.ID)
	}

	// No ownership restriction: B may run a task in A's tab; it
	// queues FIFO behind A and B like any remote action.
	// Cancel it so the FIFO expectations below stay two tasks.
	foreignCh := make(chan startResult, 1)
	go func() {
		h, err := host.StartTask(context.Background(), module.TaskRequest{
			Client: clientB, Prompt: "in A's tab", SessionID: ensured["client-a"].ID,
		})
		foreignCh <- startResult{h, err}
	}()
	var handleForeign module.TaskHandle
	m = pump.pumpUntil(t, m, "foreign session accepted", func(m Model) bool {
		select {
		case res := <-foreignCh:
			if res.err != nil {
				t.Fatalf("StartTask into another client's session: %v", res.err)
			}
			handleForeign = res.handle
			return true
		default:
			return false
		}
	})
	if handleForeign.SessionID != ensured["client-a"].ID || handleForeign.State != module.TaskQueued {
		t.Fatalf("foreign task = %+v, want queued in A's tab", handleForeign)
	}
	cancelCh := make(chan error, 1)
	go func() {
		_, _, err := host.CancelTask(context.Background(), handleForeign.ID)
		cancelCh <- err
	}()
	m = pump.pumpUntil(t, m, "foreign task cancelled", func(m Model) bool {
		select {
		case err := <-cancelCh:
			if err != nil {
				t.Fatalf("CancelTask foreign: %v", err)
			}
			return true
		default:
			return false
		}
	})

	// Release A: both complete, in FIFO order, each in its tab.
	fake.releaseFirst()
	m = pump.pumpUntil(t, m, "both tasks done", func(m Model) bool {
		a, _ := host.TaskStatus(handleA.ID)
		b, _ := host.TaskStatus(handleB.ID)
		return a.Terminal() && b.Terminal()
	})
	a, _ := host.TaskStatus(handleA.ID)
	b, _ := host.TaskStatus(handleB.ID)
	if a.State != module.TaskDone || !strings.Contains(a.Result, "answer: first task") {
		t.Fatalf("task A = %+v, want done with its answer", a)
	}
	if b.State != module.TaskDone || !strings.Contains(b.Result, "answer: second task") {
		t.Fatalf("task B = %+v, want done with its answer", b)
	}
	if b.FinishedAt.Before(a.FinishedAt) {
		t.Fatal("task B finished before A, want FIFO order")
	}
	// Each tab holds its own transcript; the local tab is clean
	// and still active.
	for _, tc := range []struct{ sessionID, prompt string }{
		{ensured["client-a"].ID, "first task"},
		{ensured["client-b"].ID, "second task"},
	} {
		s := m.sessionByID(tc.sessionID)
		if s == nil {
			t.Fatalf("session %q gone", tc.sessionID)
		}
		joined := ""
		for _, msg := range s.messages {
			joined += msg.Role + ":" + msg.Body + "\n"
		}
		if !strings.Contains(joined, "user:"+tc.prompt) || !strings.Contains(joined, "answer: "+tc.prompt) {
			t.Fatalf("tab %q transcript missing its turn:\n%s", tc.sessionID, joined)
		}
	}
	if m.active != 0 || len(m.sessions[0].messages) != 0 {
		t.Fatal("local tab was disturbed by remote tasks")
	}
	// list_sessions / status reflect both clients.
	sessions := m.listSessionInfos()
	clients := map[string]bool{}
	for _, info := range sessions {
		if info.ClientID != "" {
			clients[info.ClientID] = true
		}
	}
	if !clients["client-a"] || !clients["client-b"] {
		t.Fatalf("listSessionInfos clients = %v, want both", clients)
	}
}

func TestModuleHostCancelQueuedAndRunning(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))

	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", Kind: "mcp"}
	clientB := module.ClientInfo{ID: "client-b", Name: "Claude", Kind: "mcp"}

	start := func(client module.ClientInfo, prompt string) module.TaskHandle {
		ch := make(chan module.TaskHandle, 1)
		go func() {
			h, err := host.StartTask(context.Background(), module.TaskRequest{Client: client, Prompt: prompt})
			if err != nil {
				t.Errorf("StartTask %q: %v", prompt, err)
			}
			ch <- h
		}()
		var handle module.TaskHandle
		m = pump.pumpUntil(t, m, "task accepted", func(m Model) bool {
			select {
			case handle = <-ch:
				return true
			default:
				return false
			}
		})
		return handle
	}
	handleA := start(clientA, "first task")
	handleB := start(clientB, "second task")

	// Cancel the queued task: its prompt never reaches the
	// transcript, but the cancellation leaves its green trace.
	cancelCh := make(chan module.TaskStatus, 1)
	go func() {
		st, ok, err := host.CancelTask(context.Background(), handleB.ID)
		if err != nil || !ok {
			t.Errorf("CancelTask queued: ok=%v err=%v", ok, err)
		}
		cancelCh <- st
	}()
	m = pump.pumpUntil(t, m, "queued task cancelled", func(m Model) bool {
		select {
		case st := <-cancelCh:
			if st.State != module.TaskCancelled {
				t.Fatalf("cancelled queued task state = %q", st.State)
			}
			return true
		default:
			return false
		}
	})
	if s := m.sessionByID(handleB.SessionID); s == nil || len(s.messages) != 1 ||
		s.messages[0].Role != "system" || s.messages[0].OriginClient != "Claude" ||
		!strings.Contains(s.messages[0].Body, "Claude cancelled the queued task: second task") {
		t.Fatalf("cancelled queued task trace = %+v, want one green system row", s.messages)
	}

	// Cancel the running task: its turn stops, the tab settles.
	go func() {
		st, ok, err := host.CancelTask(context.Background(), handleA.ID)
		if err != nil || !ok {
			t.Errorf("CancelTask running: ok=%v err=%v", ok, err)
		}
		cancelCh <- st
	}()
	m = pump.pumpUntil(t, m, "running task cancelled", func(m Model) bool {
		select {
		case st := <-cancelCh:
			if st.State != module.TaskCancelled {
				t.Fatalf("cancelled running task state = %q", st.State)
			}
			return true
		default:
			return false
		}
	})
	if s := m.sessionByID(handleA.SessionID); s == nil || s.running {
		t.Fatal("client A tab still running after cancel")
	}
	// The running task's cancellation also traces, origin-stamped,
	// as the tab's last row; its prompt carries the origin too.
	sA := m.sessionByID(handleA.SessionID)
	if len(sA.messages) == 0 || sA.messages[0].OriginClient != "ChatGPT" {
		t.Fatalf("task A prompt not origin-stamped: %+v", sA.messages)
	}
	last := sA.messages[len(sA.messages)-1]
	if last.Role != "system" || last.OriginClient != "ChatGPT" || last.OriginKind != "mcp" ||
		!strings.Contains(last.Body, "ChatGPT cancelled the task.") {
		t.Fatalf("running cancel trace = %+v, want the green system row last", last)
	}
	fake.releaseFirst()
}

func TestModuleRemoteTurnAskModeNeverPrompts(t *testing.T) {
	// A remote turn runs with full access even when /settings
	// says ask: the model calls read, shell and write, and the
	// turn completes with no permission panel ever opening.
	// (The local-turn half is TestStartAgentLoopUsesPolicyAsk:
	// a local turn in ask mode still prompts for shell/write.)
	srv := newFakeChatServer(t, turnScript(t)...)
	m := testModelWithFakeProvider(t, srv.URL)
	m.sessionStore = openTestPersistStore(t)
	m.permMode = permAsk
	if err := os.WriteFile(filepath.Join(m.cwd, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	ctx := context.Background()
	clientA := module.ClientInfo{ID: "client-a", Name: "ChatGPT", AuthMethod: "token-query", Kind: "mcp"}
	handle, err := hostCall(t, pump, &m, "remote task", func() (module.TaskHandle, error) {
		return host.StartTask(ctx, module.TaskRequest{Client: clientA, Prompt: "Read a.txt, run echo hi, write out.txt"})
	})
	if err != nil {
		t.Fatal(err)
	}
	sawPanel := false
	m = pump.pumpUntil(t, m, "remote task done without a panel", func(m Model) bool {
		if m.permission != nil {
			sawPanel = true
			return true
		}
		st, _ := host.TaskStatus(handle.ID)
		return st.Terminal()
	})
	if sawPanel {
		t.Fatal("a permission panel opened for a remote turn in ask mode; remote work never prompts")
	}
	st, _ := host.TaskStatus(handle.ID)
	if st.State != module.TaskDone || !strings.Contains(st.Result, "Done — all three tools ran.") {
		t.Fatalf("remote task = %+v, want done with the final text", st)
	}
	if data, err := os.ReadFile(filepath.Join(m.cwd, "out.txt")); err != nil || string(data) != "made by the model\n" {
		t.Fatalf("out.txt = %q, %v, want the model's content", data, err)
	}
	// The turn's tool rows landed in the client's tab: three
	// completed rows (the agent's own rows carry no origin —
	// only the prompt and direct rows are origin-stamped),
	// and the prompt itself is stamped ChatGPT.
	tab := m.sessionByID(handle.SessionID)
	tools := 0
	promptOrigin := ""
	for _, msg := range tab.messages {
		if msg.Role == "user" {
			promptOrigin = msg.OriginClient
		}
		if msg.Role == "tool" {
			tools++
			if msg.executing {
				t.Fatalf("remote tool row = %+v, want completed row", msg)
			}
		}
	}
	if promptOrigin != "ChatGPT" {
		t.Fatalf("remote prompt origin = %q, want ChatGPT", promptOrigin)
	}
	if tools != 3 {
		t.Fatalf("remote tool rows = %d, want 3 (read/shell/write)", tools)
	}
}

// TestSlashPopupSelectionDispatchesExactCommand is the
// /login-mcp regression in generic form: a module command
// sharing a built-in's prefix (auth-extra beside /auth) must
// dispatch exactly — typed in full, and picked from the
// popup after typing the built-in's name — never the
// built-in provider list. The built-in still runs as typed,
// and an alias (/model) is not stolen by its popup leader.
func TestSlashPopupSelectionDispatchesExactCommand(t *testing.T) {
	typeText := func(m Model, text string) Model {
		for _, r := range text {
			updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
			m = updated.(Model)
		}
		return m
	}
	enter := func(m Model) Model {
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		return updated.(Model)
	}

	// Full typed command: exact match ranks first and runs.
	m, srv := testModelWithServerModule(t)
	if cmds := m.slashFiltered("auth-extra"); len(cmds) == 0 || cmds[0].name != "auth-extra" {
		t.Fatalf("slashFiltered(auth-extra) = %v, want auth-extra first", cmds)
	}
	if cmds := m.slashFiltered("auth"); len(cmds) < 2 || cmds[0].name != "auth" || cmds[1].name != "auth-extra" {
		t.Fatalf("slashFiltered(auth) = %v, want auth then auth-extra", cmds)
	}
	m = enter(typeText(m, "/auth-extra"))
	if srv.authExtra != 1 || m.dialog.kind == dialogAuth {
		t.Fatalf("typed /auth-extra: ran=%d dialog=%v, want the module command, never providers", srv.authExtra, m.dialog.kind)
	}

	// Popup selection: type the built-in, arrow to the
	// module row, Enter runs the highlighted row.
	m, srv = testModelWithServerModule(t)
	m = typeText(m, "/auth")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.slashSel != 1 {
		t.Fatalf("slashSel = %d, want 1 (auth-extra highlighted)", m.slashSel)
	}
	m = enter(m)
	if srv.authExtra != 1 || m.dialog.kind == dialogAuth {
		t.Fatalf("popup pick: ran=%d dialog=%v, want the module command, never providers", srv.authExtra, m.dialog.kind)
	}

	// The built-in as typed still opens providers.
	m, srv = testModelWithServerModule(t)
	m = enter(typeText(m, "/auth"))
	if srv.authExtra != 0 || m.dialog.kind != dialogAuth {
		t.Fatalf("typed /auth: ran=%d dialog=%v, want the provider list", srv.authExtra, m.dialog.kind)
	}

	// Tab on the highlighted module row runs it too.
	m, srv = testModelWithServerModule(t)
	m = typeText(m, "/auth")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if srv.authExtra != 1 || m.dialog.kind == dialogAuth {
		t.Fatalf("tab pick: ran=%d dialog=%v, want the module command", srv.authExtra, m.dialog.kind)
	}
}
