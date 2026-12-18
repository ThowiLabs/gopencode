package tui

// Tests for external-client origin marking (phase 1 of the MCP
// client-control plan): green rendering with a client label, the
// render-cache key, export naming, persistence round-trip, the
// strip naming client + action (queued included), the tab
// indicator, and the cancel trace. Generic host machinery: the
// kind ("mcp") is data from the module, never a host type.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/store"
)

const (
	greenSGR  = "38;2;158;231;122" // successFG #9EE77A
	accentSGR = "38;2;118;153;254" // accent #7699FE
	whiteSGR  = "38;2;255;255;255" // fgBase
)

func originTestModel(t *testing.T) Model {
	t.Helper()
	isolateConfigDir(t)
	m := New(t.TempDir())
	m.width, m.height, m.ready = 120, 32, true
	m.resize()
	return m
}

func TestOriginRenderGreenLabelAndLocalNormal(t *testing.T) {
	m := originTestModel(t)

	remote := Message{Role: "user", Body: "do the thing", OriginClient: "ChatGPT", OriginKind: "mcp"}
	joined := strings.Join(m.renderMessage(remote, 100, "build"), "\n")
	if !strings.Contains(stripANSI(joined), "ChatGPT · MCP") {
		t.Errorf("remote user block missing its label:\n%s", stripANSI(joined))
	}
	if !strings.Contains(stripANSI(joined), "do the thing") {
		t.Errorf("remote user block missing its body:\n%s", stripANSI(joined))
	}
	if !strings.Contains(joined, greenSGR) {
		t.Errorf("remote user block has no green bar/label:\n%q", joined)
	}
	if !strings.Contains(joined, whiteSGR) {
		t.Errorf("remote user body is not white:\n%q", joined)
	}
	if strings.Contains(joined, accentSGR) {
		t.Errorf("remote user block still uses the agent colour:\n%q", joined)
	}

	// A local message — even in a client's tab — renders normal.
	local := Message{Role: "user", Body: "my own words"}
	joined = strings.Join(m.renderMessage(local, 100, "build"), "\n")
	if strings.Contains(stripANSI(joined), "MCP") || strings.Contains(joined, greenSGR) {
		t.Errorf("local user block marked as remote:\n%s", stripANSI(joined))
	}
	if !strings.Contains(joined, accentSGR) {
		t.Errorf("local user block lost the agent colour:\n%q", joined)
	}

	// A system row an external client left is green; a local
	// notice stays muted.
	trace := Message{Role: "system", Body: "ChatGPT cancelled the task.", OriginClient: "ChatGPT", OriginKind: "mcp"}
	joined = strings.Join(m.renderMessage(trace, 100, "build"), "\n")
	if !strings.Contains(joined, greenSGR) {
		t.Errorf("cancel trace is not green:\n%q", joined)
	}
	notice := Message{Role: "system", Body: "Context was compacted."}
	joined = strings.Join(m.renderMessage(notice, 100, "build"), "\n")
	if strings.Contains(joined, greenSGR) {
		t.Errorf("local system notice is green:\n%q", joined)
	}
}

func TestOriginInRenderKeyAndCache(t *testing.T) {
	m := originTestModel(t)
	local := Message{Role: "user", Body: "same body"}
	remote := local
	remote.OriginClient, remote.OriginKind = "ChatGPT", "mcp"
	if m.messageRenderKey(local, 100, "build").equal(m.messageRenderKey(remote, 100, "build")) {
		t.Fatal("render key ignores origin: the cache would serve the unmarked block")
	}
	if !m.messageRenderKey(remote, 100, "build").equal(m.messageRenderKey(remote, 100, "build")) {
		t.Fatal("render key not stable for the same origin message")
	}
	// The transcript cache itself: stamping the origin after a
	// first render must re-render that message with its label.
	m.sessions[0].messages = []Message{local}
	lines, _ := m.transcriptLines()
	if strings.Contains(stripANSI(strings.Join(lines, "\n")), "ChatGPT") {
		t.Fatal("local message rendered with a client label")
	}
	m.sessions[0].messages[0] = remote
	lines, _ = m.transcriptLines()
	if !strings.Contains(stripANSI(strings.Join(lines, "\n")), "ChatGPT · MCP") {
		t.Fatalf("cache served the stale unmarked block:\n%s", stripANSI(strings.Join(lines, "\n")))
	}
}

func TestOriginExportNamingAndHistory(t *testing.T) {
	m := originTestModel(t)
	m.sessions[0].messages = []Message{
		{Role: "user", Body: "remote prompt", OriginClient: "ChatGPT", OriginKind: "mcp"},
		{Role: "assistant", Body: "answer"},
		{Role: "user", Body: "local prompt"},
		{Role: "system", Body: "ChatGPT cancelled the task.", OriginClient: "ChatGPT", OriginKind: "mcp"},
	}
	md := string(m.exportMarkdown())
	if !strings.Contains(md, "## User (ChatGPT via MCP)\nremote prompt") {
		t.Errorf("markdown export does not name the client:\n%s", md)
	}
	if !strings.Contains(md, "## User\nlocal prompt") {
		t.Errorf("markdown export marks the local message:\n%s", md)
	}
	js := string(m.exportJSON())
	if !strings.Contains(js, `"origin_client": "ChatGPT"`) || !strings.Contains(js, `"origin_kind": "mcp"`) {
		t.Errorf("JSON export does not carry the origin:\n%s", js)
	}
	// The origin is visual-only: the model sees the bare prompt,
	// and the system trace never reaches it at all.
	history := m.agentHistory(&m.sessions[0])
	if len(history) != 3 {
		t.Fatalf("agentHistory = %+v, want user/assistant/user", history)
	}
	if history[0].Content != "remote prompt" {
		t.Errorf("model-facing prompt = %q, want the bare prompt", history[0].Content)
	}
	for _, h := range history {
		if strings.Contains(h.Content, "ChatGPT") || strings.Contains(h.Content, "MCP") {
			t.Errorf("origin leaked into the model history: %+v", h)
		}
	}
}

func TestOriginPersistRoundTrip(t *testing.T) {
	s := Session{
		id: "ses_test", title: "ChatGPT", customTitle: true,
		model: "acme/acme-1", mode: "build", created: time.Now(),
		OriginClient: "ChatGPT", OriginKind: "mcp",
		messages: []Message{
			{Role: "user", Body: "remote", OriginClient: "ChatGPT", OriginKind: "mcp"},
			{Role: "user", Body: "local"},
		},
	}
	row, msgs := sessionToRows(s)
	if row.Origin != (store.Origin{Kind: "mcp", Client: "ChatGPT"}) {
		t.Fatalf("session row origin = %+v", row.Origin)
	}
	if msgs[0].Origin.Client != "ChatGPT" || msgs[1].Origin != (store.Origin{}) {
		t.Fatalf("message row origins = %+v / %+v", msgs[0].Origin, msgs[1].Origin)
	}
	back := rowsToSession(row, msgs)
	if back.OriginClient != "ChatGPT" || back.OriginKind != "mcp" || !back.clientOwned {
		t.Fatalf("mapped session origin = %q/%q clientOwned=%v", back.OriginClient, back.OriginKind, back.clientOwned)
	}
	if back.messages[0].OriginClient != "ChatGPT" || back.messages[1].OriginClient != "" {
		t.Fatalf("restored message origins = %q / %q", back.messages[0].OriginClient, back.messages[1].OriginClient)
	}
	// The row mapping preserves origin/clientOwned for the
	// future persistence switch; a mapped client tab starts
	// unseen, a local tab does not. Current restore/list
	// policy keeps such rows hidden (persist.go).
	if !back.unseenActivity {
		t.Error("mapped client tab is not marked unseen")
	}
	local := rowsToSession(store.SessionRow{ID: "ses_local", Title: "New session", Mode: "build"}, nil)
	if local.unseenActivity || local.OriginClient != "" || local.clientOwned {
		t.Error("mapped local tab marked as client/unseen")
	}
}

func TestTabIndicatorStates(t *testing.T) {
	m := originTestModel(t)
	client := Session{id: "c1", title: "ChatGPT", OriginClient: "ChatGPT", OriginKind: "mcp", unseenActivity: true}
	if glyph, green, show := m.tabIndicator(client); glyph != "●" || !green || !show {
		t.Errorf("unseen client tab indicator = %q green=%v show=%v, want green dot", glyph, green, show)
	}
	client.unseenActivity = false
	if _, _, show := m.tabIndicator(client); show {
		t.Error("seen client tab at rest still shows a dot")
	}
	// A local turn running in the client's tab is the ordinary
	// spinner, not green: only the client's own task is green.
	client.running = true
	if glyph, green, show := m.tabIndicator(client); !show || green || glyph == "●" {
		t.Errorf("local turn in client tab indicator = %q green=%v show=%v, want plain spinner", glyph, green, show)
	}
	local := Session{id: "l1", title: "New session"}
	if _, _, show := m.tabIndicator(local); show {
		t.Error("idle local tab shows an indicator")
	}
	// The rendered tab carries the green dot.
	client.running = false
	client.unseenActivity = true
	tab := m.renderTab(client, 22, false, false)
	if !strings.Contains(stripANSI(tab), "●") || !strings.Contains(tab, greenSGR) {
		t.Errorf("rendered client tab has no green dot:\n%q", tab)
	}
}

// TestStripNamesClientActionAndQueued drives two clients against
// the fake model server: while A runs and B queues, the strip
// names both, B's prompt stays out of its transcript, the tabs
// show green spinner/dot, and cancelling B leaves its trace.
func TestStripNamesClientActionAndQueued(t *testing.T) {
	fake := newBlockingChatServer(t)
	m := testModelWithFakeProvider(t, fake.URL)
	host := m.taskHost()
	pump := newCmdPump()
	pump.run(waitModuleHostCmd(m.moduleHost))
	// A running server row for the strip (the module's own name
	// comes from the registry; the activity parts are the host's).
	m.serverStatuses = map[string]module.ServerStatus{
		"testserver": {
			Running: true, Address: "127.0.0.1:9999", Clients: 2,
			IdleAfter: time.Minute, LastActivity: time.Now(),
		},
	}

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
	handleB := start(clientB, "second task\nwith a second line")
	if handleB.State != module.TaskQueued {
		t.Fatalf("task B state = %q, want queued", handleB.State)
	}

	// Origin stamped on A's tab and message; B's queued prompt
	// is not in B's transcript yet.
	sA := m.sessionByID(handleA.SessionID)
	sB := m.sessionByID(handleB.SessionID)
	if sA == nil || sB == nil {
		t.Fatal("client tabs missing")
	}
	if sA.OriginClient != "ChatGPT" || sA.OriginKind != "mcp" {
		t.Errorf("tab A origin = %q/%q, want ChatGPT/mcp", sA.OriginClient, sA.OriginKind)
	}
	if len(sA.messages) == 0 || sA.messages[0].OriginClient != "ChatGPT" || sA.messages[0].OriginKind != "mcp" {
		t.Errorf("task A message not origin-stamped: %+v", sA.messages)
	}
	if len(sB.messages) != 0 {
		t.Errorf("queued prompt entered B's transcript early: %+v", sB.messages)
	}
	if m.active != 0 {
		t.Fatal("remote tasks stole focus")
	}

	// The strip names the running client + action and the
	// queued client + first line — no generic task count.
	rows := m.serverStatusRows()
	if len(rows) != 1 {
		t.Fatalf("server rows = %v, want one", rows)
	}
	row := stripANSI(rows[0])
	for _, want := range []string{"ChatGPT · Waiting for", "Claude · queued: second task", "127.0.0.1:9999"} {
		if !strings.Contains(row, want) {
			t.Errorf("strip row missing %q:\n%s", want, row)
		}
	}
	if strings.Contains(row, "task running") || strings.Contains(row, "with a second line") {
		t.Errorf("strip row is generic or leaks the queued prompt's tail:\n%s", row)
	}

	// Tabs: green spinner on A (its task runs), green dot on B
	// (queued/unseen), nothing on the local tab.
	if glyph, green, show := m.tabIndicator(*sA); !show || !green || glyph == "●" {
		t.Errorf("tab A indicator = %q green=%v show=%v, want green spinner", glyph, green, show)
	}
	if glyph, green, show := m.tabIndicator(*sB); glyph != "●" || !green || !show {
		t.Errorf("tab B indicator = %q green=%v show=%v, want green dot", glyph, green, show)
	}
	if _, _, show := m.tabIndicator(m.sessions[0]); show {
		t.Error("local tab shows an indicator")
	}

	// Cancelling the queued task leaves its green trace.
	cancelCh := make(chan module.TaskStatus, 1)
	go func() {
		st, _, _ := host.CancelTask(context.Background(), handleB.ID)
		cancelCh <- st
	}()
	m = pump.pumpUntil(t, m, "queued task cancelled", func(m Model) bool {
		select {
		case <-cancelCh:
			return true
		default:
			return false
		}
	})
	sB = m.sessionByID(handleB.SessionID)
	if len(sB.messages) != 1 || sB.messages[0].Role != "system" ||
		sB.messages[0].OriginClient != "Claude" ||
		!strings.Contains(sB.messages[0].Body, "Claude cancelled the queued task: second task") {
		t.Fatalf("cancel trace missing/wrong in B's tab: %+v", sB.messages)
	}
	if row := stripANSI(strings.Join(m.serverStatusRows(), "\n")); strings.Contains(row, "queued") {
		t.Errorf("strip still shows the cancelled queue:\n%s", row)
	}

	// A finishes while the user is elsewhere: unseen dot until
	// the tab is visited, then no dot at rest.
	fake.releaseFirst()
	m = pump.pumpUntil(t, m, "task A done", func(m Model) bool {
		st, _ := host.TaskStatus(handleA.ID)
		return st.Terminal()
	})
	sA = m.sessionByID(handleA.SessionID)
	if glyph, green, show := m.tabIndicator(*sA); glyph != "●" || !green || !show {
		t.Errorf("finished tab A indicator = %q green=%v show=%v, want green dot", glyph, green, show)
	}
	for i := range m.sessions {
		if m.sessions[i].id == handleA.SessionID {
			m.switchSessionIndex(i)
		}
	}
	sA = m.sessionByID(handleA.SessionID)
	if sA.unseenActivity {
		t.Error("visiting the tab did not clear unseen activity")
	}
	if _, _, show := m.tabIndicator(*sA); show {
		t.Error("visited client tab at rest still shows a dot")
	}
}

// TestStripIdleStatic: with no remote activity the server row is
// the static idle row and no tick is armed.
func TestStripIdleStatic(t *testing.T) {
	m := originTestModel(t)
	m.serverStatuses = map[string]module.ServerStatus{
		"testserver": {
			Running: true, Address: "127.0.0.1:9999", Clients: 1,
			IdleAfter: time.Second, LastActivity: time.Now().Add(-time.Minute),
		},
	}
	rows := m.serverStatusRows()
	if len(rows) != 1 || !strings.Contains(stripANSI(rows[0]), "idle") {
		t.Fatalf("idle rows = %v, want one static idle row", rows)
	}
	if m.serverNeedsTick() {
		t.Fatal("tick armed while idle")
	}
}
