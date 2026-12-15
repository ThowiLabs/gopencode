package tui

// Tests for the automatic session title's durability and cost:
// the generated title is saved to the store when it lands (so
// an abrupt close right after it does not lose it), the title
// request is one small call (short max_tokens), and a failure
// or a user-set title leaves the current title alone.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// TestGeneratedTitlePersistsToStore: after the first turn the
// model-generated title is not only shown in the tab — it is
// saved in sessions.db, so it survives a restart.
func TestGeneratedTitlePersistsToStore(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	isolateConfig(t)
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"content":"The repo is a Go TUI."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Repo summary title"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	mm := startFlakyTurn(t, srv.URL, "Explain this repo")
	st := openTestPersistStore(t)
	mm.sessionStore = st
	mm, cmd := drainWiringTurn(t, mm, nil)
	if cmd == nil {
		t.Fatal("done returned no title command: the title was not launched")
	}
	msg := cmd()
	if msg == nil {
		t.Fatal("title command returned nil: the title request failed or was empty")
	}
	updated, _ := mm.Update(msg)
	mm = updated.(Model)
	if got := mm.cur().title; got != "Repo summary title" {
		t.Fatalf("session title = %q, want the generated title", got)
	}
	got, err := LoadPersistedSession(st, mm.cur().id)
	if err != nil {
		t.Fatalf("LoadPersistedSession: %v — the generated title was not saved", err)
	}
	if got.title != "Repo summary title" {
		t.Errorf("stored title = %q, want the generated title", got.title)
	}
}

// TestTitleRequestUsesSmallMaxTokens: the title request asks
// for a few words only, so its max_tokens is small — not the
// full reply budget of a normal request.
func TestTitleRequestUsesSmallMaxTokens(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Fix the login bug"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	title, err := generateSessionTitle(context.Background(), client, "test-model", "Fix the login bug", "", nil)
	if err != nil {
		t.Fatalf("generateSessionTitle: %v", err)
	}
	if title != "Fix the login bug" {
		t.Errorf("title = %q, want the model's reply", title)
	}
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	if reqs[0].MaxTokens != maxTitleTokens || reqs[0].MaxTokens > 128 {
		t.Errorf("title request max_tokens = %d, want %d (small, cheap)", reqs[0].MaxTokens, maxTitleTokens)
	}
}

// TestTitleFailureKeepsTitle: when the title request fails (the
// provider rejects it), the command reports nothing and the
// session keeps its default title — silently, like opencode.
// The server answers 400, a non-retryable failure, so the
// attempt ends at once instead of retrying until the timeout.
func TestTitleFailureKeepsTitle(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request","type":"invalid_request_error"}}`))
	}))
	defer srv.Close()
	m := tempConfigModel(t)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"test-model"}},
	}
	s := m.cur()
	s.model = "fake/test-model"
	s.messages = []Message{{Role: "user", Body: "Fix the login bug"}}
	cmd := m.titleGenCmd(s)
	if cmd == nil {
		t.Fatal("no title command for an untitled first exchange with a provider")
	}
	if msg := cmd(); msg != nil {
		t.Errorf("failed title command returned %+v, want nil (silent failure)", msg)
	}
	if s.title != "New session" {
		t.Errorf("session title = %q, want the default after a failed title request", s.title)
	}
	// An empty title event also leaves the title alone.
	updated, _ := m.Update(agentEventMsg{ev: agentEvent{sessionID: "s1", kind: "title", text: ""}})
	mm := updated.(Model)
	if mm.cur().title != "New session" {
		t.Errorf("session title = %q after an empty title event, want the default", mm.cur().title)
	}
}

// TestTitleEventDoesNotOverwriteCustomTitle: a title event that
// lands after the user renamed the session does not overwrite
// the user's title (the race guard in applyGeneratedTitle).
func TestTitleEventDoesNotOverwriteCustomTitle(t *testing.T) {
	resetWiringState()
	t.Cleanup(resetWiringState)
	m := tempConfigModel(t)
	s := m.cur()
	s.title = "My own name"
	s.customTitle = true
	updated, _ := m.Update(agentEventMsg{ev: agentEvent{sessionID: "s1", kind: "title", text: "Generated title"}})
	mm := updated.(Model)
	if mm.cur().title != "My own name" {
		t.Errorf("session title = %q, want the user-set title kept", mm.cur().title)
	}
}
