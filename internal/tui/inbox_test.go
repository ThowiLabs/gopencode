package tui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// drainTurn feeds one turn's events through Update until the turn
// ends (done/error/cancelled). It returns the model and whether
// the session is running again (a steered turn started).
func drainSessionTurn(t *testing.T, m Model, idx int) (Model, bool) {
	t.Helper()
	ch := m.agentChans[m.sessions[idx].id]
	if ch == nil {
		t.Fatalf("no agent event channel for session %d", idx)
	}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev := <-ch:
			updated, _ := m.Update(agentEventMsg{ev: ev})
			m = updated.(Model)
			if ev.kind == "done" || ev.kind == "error" || ev.kind == "cancelled" {
				return m, m.sessions[idx].running
			}
		case <-deadline:
			t.Fatal("agent loop did not finish within 10s")
			return m, false
		}
	}
}

func userMessages(m Model) []string {
	var out []string
	for _, msg := range m.cur().messages {
		if msg.Role == "user" {
			out = append(out, msg.Body)
		}
	}
	return out
}

func countRole(m Model, role string) int {
	n := 0
	for _, msg := range m.cur().messages {
		if msg.Role == role {
			n++
		}
	}
	return n
}

// TestInboxEnqueueWhileRunning is the end-to-end inbox test: a
// message sent while a turn runs is queued (not lost, not
// interrupting), shows "1 queued" in the status strip, and is
// delivered as a steer — a new turn in the same session — when
// the first turn ends with its footer.
func TestInboxEnqueueWhileRunning(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"content":"First reply."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Second reply."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	m := tempConfigModel(t)
	// Attach a store: the done handler must also persist both
	// turns (checked at the end).
	st := openTestPersistStore(t)
	m.sessionStore = st
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	m = typeText(t, m, "first question")
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil || !mm.cur().running {
		t.Fatal("first submit did not start a turn")
	}
	// A second message while the turn runs: queued, composer
	// cleared, indicator shown — and the turn keeps running.
	mm = typeText(t, mm, "second question")
	updated, _ = mm.submit()
	mm = updated.(Model)
	if len(mm.cur().inbox) != 1 || mm.cur().inbox[0].text != "second question" {
		t.Fatalf("inbox = %v, want [second question]", mm.cur().inbox)
	}
	if mm.textarea.Value() != "" {
		t.Errorf("composer = %q after queueing, want it cleared", mm.textarea.Value())
	}
	if !mm.cur().running {
		t.Error("queueing interrupted the running turn")
	}
	if view := stripANSI(render120x32(t, mm)); !strings.Contains(view, "1 queued") {
		t.Errorf("view missing the %q indicator:\n%s", "1 queued", view)
	}
	// The first turn ends: the queued message steers a new turn
	// in the same session, after the first turn's footer.
	mm, steered := drainSessionTurn(t, mm, 0)
	if !steered {
		t.Fatal("no steered turn started after the first turn ended")
	}
	if got := userMessages(mm); len(got) != 2 || got[1] != "second question" {
		t.Fatalf("user messages = %v, want [first question second question]", got)
	}
	if len(mm.cur().inbox) != 0 {
		t.Errorf("inbox = %v after delivery, want it empty", mm.cur().inbox)
	}
	if countRole(mm, "footer") != 1 {
		t.Errorf("got %d footers after the first turn, want 1 (the steered turn has none yet)", countRole(mm, "footer"))
	}
	// The steered turn ends too: two full exchanges, two footers.
	mm, steered = drainSessionTurn(t, mm, 0)
	if steered {
		t.Fatal("a third turn started: the queue should be empty")
	}
	if countRole(mm, "footer") != 2 {
		t.Errorf("got %d footers, want 2", countRole(mm, "footer"))
	}
	bodies := []string{}
	for _, msg := range mm.cur().messages {
		if msg.Role == "assistant" {
			bodies = append(bodies, msg.Body)
		}
	}
	if len(bodies) != 2 || bodies[0] != "First reply." || bodies[1] != "Second reply." {
		t.Errorf("assistant replies = %v, want [First reply. Second reply.]", bodies)
	}
	// Both turns were persisted (the done handler saves).
	got, err := LoadPersistedSession(st, mm.cur().id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v", err)
	}
	if len(got.messages) != 6 {
		t.Fatalf("stored transcript has %d messages, want 6 (user+assistant+footer x2)", len(got.messages))
	}
	if got.messages[3].Role != "user" || got.messages[3].Body != "second question" {
		t.Errorf("stored message 3 = %+v, want the steered user message", got.messages[3])
	}
}

// TestInboxSteerOnBackgroundTab: the user queues a message in a
// session, switches tabs while its turn runs, and the turn's end
// still steers the queued message in the ORIGINAL session — the
// new turn runs in the background tab, not in the tab now shown.
func TestInboxSteerOnBackgroundTab(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"content":"First reply."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Second reply."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	m = typeText(t, m, "first question")
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil || !mm.cur().running {
		t.Fatal("first submit did not start a turn")
	}
	mm = typeText(t, mm, "second question")
	updated, _ = mm.submit()
	mm = updated.(Model)
	if len(mm.cur().inbox) != 1 {
		t.Fatalf("inbox = %v, want one queued message", mm.cur().inbox)
	}
	// Switch to a fresh tab while the turn runs in the first one.
	mm.newSessionTab()
	if mm.active != 1 || mm.sessions[0].running != true {
		t.Fatalf("active = %d, sessions[0].running = %v, want the turn still running in tab 0", mm.active, mm.sessions[0].running)
	}
	mm, steered := drainSessionTurn(t, mm, 0)
	if !steered {
		t.Fatal("no steered turn started in the background tab")
	}
	if mm.active != 1 {
		t.Errorf("active tab changed to %d, want to stay on tab 1", mm.active)
	}
	if !mm.sessions[0].running {
		t.Error("background session is not running its steered turn")
	}
	if len(mm.sessions[0].inbox) != 0 {
		t.Errorf("background inbox = %v, want it empty after delivery", mm.sessions[0].inbox)
	}
	var users []string
	for _, msg := range mm.sessions[0].messages {
		if msg.Role == "user" {
			users = append(users, msg.Body)
		}
	}
	if len(users) != 2 || users[1] != "second question" {
		t.Fatalf("background user messages = %v, want the steered message second", users)
	}
	mm, _ = drainSessionTurn(t, mm, 0)
	if mm.sessions[0].running {
		t.Error("background session still running after the steered turn ended")
	}
}

// TestInboxCancelDiscardsQueue: esc twice while a turn runs
// stops the turn and drops the queued messages with it.
func TestInboxCancelDiscardsQueue(t *testing.T) {
	// A server that answers one chunk and then stalls forever,
	// so the turn is deterministically still running when the
	// second message is sent.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"working\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "stall", Name: "Stall", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "stall/test-model"
	m = typeText(t, m, "do the thing")
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil || !mm.cur().running {
		t.Fatal("submit did not start a turn")
	}
	// Let the first chunk arrive so the turn is visibly running.
	ch := mm.agentChans["s1"]
	select {
	case ev := <-ch:
		updated, _ := mm.Update(agentEventMsg{ev: ev})
		mm = updated.(Model)
	case <-time.After(5 * time.Second):
		t.Fatal("the first delta never arrived")
	}
	mm = typeText(t, mm, "and also this")
	updated, _ = mm.submit()
	mm = updated.(Model)
	if len(mm.cur().inbox) != 1 {
		t.Fatalf("inbox = %v, want one queued message", mm.cur().inbox)
	}
	// First esc arms, second esc cancels — and the queue goes
	// with the turn.
	mm = press(t, mm, tea.KeyEscape)
	if !mm.cur().interruptArmed {
		t.Error("first esc did not arm the interrupt")
	}
	mm = press(t, mm, tea.KeyEscape)
	if mm.cur().running {
		t.Error("second esc did not stop the turn")
	}
	if len(mm.cur().inbox) != 0 {
		t.Errorf("inbox = %v after cancel, want it discarded", mm.cur().inbox)
	}
	if view := stripANSI(render120x32(t, mm)); strings.Contains(view, "queued") {
		t.Errorf("view still shows a queued indicator after cancel:\n%s", view)
	}
}

// TestInboxEchoNoProvider: with no provider for the session's
// model, a queued message is answered by the stage-1 echo right
// away (the turn ends synchronously), so the whole queue drains
// in one deliverInbox call.
func TestInboxEchoNoProvider(t *testing.T) {
	m := tempConfigModel(t)
	// No provider: disable the compiled-in module, so the queued
	// messages are answered by the stage-1 echo right away.
	m.setModuleDisabled("commandcode", true)
	s := m.cur()
	s.inbox = []inboxItem{{text: "hello"}, {text: "again"}}
	if cmd := m.deliverInbox(s); cmd != nil {
		t.Errorf("deliverInbox returned a command with no provider, want nil (echo answers inline)")
	}
	if len(s.inbox) != 0 {
		t.Errorf("inbox = %v, want it drained", s.inbox)
	}
	if got := userMessages(m); len(got) != 2 || got[0] != "hello" || got[1] != "again" {
		t.Fatalf("user messages = %v, want [hello again]", got)
	}
	if countRole(m, "footer") != 2 {
		t.Errorf("got %d footers, want 2 (one echo turn per queued message)", countRole(m, "footer"))
	}
	for _, msg := range m.cur().messages {
		if msg.Role == "assistant" && msg.Body != noProviderReply {
			t.Errorf("assistant reply = %q, want the no-provider reply", msg.Body)
		}
	}
}

// TestInboxMultipleQueued: three messages queued during one turn
// are delivered one per turn, in order, each with its own footer.
func TestInboxMultipleQueued(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"content":"one"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	m = typeText(t, m, "first")
	updated, cmd := m.submit()
	mm := updated.(Model)
	if cmd == nil {
		t.Fatal("first submit did not start a turn")
	}
	for _, text := range []string{"second", "third", "fourth"} {
		mm = typeText(t, mm, text)
		updated, _ := mm.submit()
		mm = updated.(Model)
	}
	if len(mm.cur().inbox) != 3 {
		t.Fatalf("inbox = %v, want 3 queued", mm.cur().inbox)
	}
	if view := stripANSI(render120x32(t, mm)); !strings.Contains(view, "3 queued") {
		t.Errorf("view missing the %q indicator:\n%s", "3 queued", view)
	}
	for i := 0; i < 3; i++ {
		var steered bool
		mm, steered = drainSessionTurn(t, mm, 0)
		if !steered {
			t.Fatalf("turn %d did not steer the next queued message", i+1)
		}
	}
	mm, steered := drainSessionTurn(t, mm, 0)
	if steered {
		t.Fatal("a fifth turn started: the queue should be empty")
	}
	if got := userMessages(mm); len(got) != 4 ||
		got[0] != "first" || got[1] != "second" || got[2] != "third" || got[3] != "fourth" {
		t.Fatalf("user messages = %v, want the four in order", got)
	}
	if countRole(mm, "footer") != 4 {
		t.Errorf("got %d footers, want 4", countRole(mm, "footer"))
	}
}
