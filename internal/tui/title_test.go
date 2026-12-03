// Tests for automatic session titles (title.go), driven against
// the fake OpenAI-compatible server from agent_test.go — no real
// provider, no API key, no network.
package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func TestTitlePromptFirstMessage(t *testing.T) {
	got := buildTitlePrompt("Create a pretty HTML page", "", nil)
	want := "Here is the first message of the conversation:\n\n<message>\nCreate a pretty HTML page\n</message>\n\nReply with only the title."
	if got != want {
		t.Errorf("prompt =\n%q\nwant\n%q", got, want)
	}
}

func TestTitlePromptRegen(t *testing.T) {
	history := []openai.Message{
		{Role: "user", Content: "Create a pretty HTML page"},
		{Role: "assistant", Content: "Done, created index.html."},
		{Role: "user", Content: "Now make the title bigger"},
	}
	got := buildTitlePrompt("Create a pretty HTML page", "Pretty page", history)
	if !strings.Contains(got, "Here is the conversation so far:") {
		t.Errorf("regen prompt lacks the conversation framing:\n%q", got)
	}
	if !strings.Contains(got, "Original request:\nCreate a pretty HTML page") {
		t.Errorf("regen prompt lacks the original request:\n%q", got)
	}
	if !strings.Contains(got, "Assistant: Done, created index.html.") {
		t.Errorf("regen prompt lacks the recent conversation:\n%q", got)
	}
	if !strings.Contains(got, "Current title: Pretty page\nReply with only a different title.") {
		t.Errorf("regen prompt lacks the current-title line:\n%q", got)
	}
	// No history at all: the regen prompt still works, with just
	// the original request.
	got = buildTitlePrompt("Create a pretty HTML page", "Pretty page", nil)
	if !strings.Contains(got, "Original request:\nCreate a pretty HTML page") || !strings.Contains(got, "Current title: Pretty page") {
		t.Errorf("regen prompt without history:\n%q", got)
	}
}

func TestCleanTitle(t *testing.T) {
	if got := cleanTitle("\n  Fix the login bug  \nsecond line ignored\n"); got != "Fix the login bug" {
		t.Errorf("cleanTitle = %q, want the first non-empty line", got)
	}
	if got := cleanTitle("   \n\n"); got != "" {
		t.Errorf("cleanTitle(blank) = %q, want empty", got)
	}
	long := strings.Repeat("a", 150)
	if got := cleanTitle(long); got != strings.Repeat("a", 97)+"..." || len([]rune(got)) != 100 {
		t.Errorf("cleanTitle(long) = %q (%d runes), want 100 runes ending in ...", got, len([]rune(got)))
	}
}

func TestGenerateSessionTitleFakeServer(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Pretty HTML page"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	title, err := generateSessionTitle(context.Background(), client, "test-model", "Create a pretty HTML page", "", nil)
	if err != nil {
		t.Fatalf("generateSessionTitle: %v", err)
	}
	if title != "Pretty HTML page" {
		t.Errorf("title = %q, want %q", title, "Pretty HTML page")
	}
	// The title request is one user message with the framing
	// prompt, no tools, no system message — opencode's title
	// attempt sends exactly one user message.
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	req := reqs[0]
	if len(req.Tools) != 0 {
		t.Errorf("title request declares %d tools, want none", len(req.Tools))
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" {
		t.Fatalf("title request messages = %+v, want one user message", req.Messages)
	}
	if !strings.Contains(req.Messages[0].Content, "Create a pretty HTML page") || !strings.Contains(req.Messages[0].Content, "Reply with only the title.") {
		t.Errorf("title request content = %q, want the framing prompt around the first message", req.Messages[0].Content)
	}
}

func TestGenerateSessionTitleEmptyReply(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	title, err := generateSessionTitle(context.Background(), client, "test-model", "hi", "", nil)
	if err != nil {
		t.Fatalf("generateSessionTitle: %v", err)
	}
	if title != "" {
		t.Errorf("title = %q, want empty for an empty reply", title)
	}
}

func TestGenerateSessionTitleError(t *testing.T) {
	// Unreachable server: the error surfaces to the caller,
	// which (per the wiring doc) swallows it and keeps
	// "New session".
	client := openai.NewClient("http://127.0.0.1:1/v1", "test-key")
	if _, err := generateSessionTitle(context.Background(), client, "test-model", "hi", "", nil); err == nil {
		t.Error("generateSessionTitle on an unreachable server returned no error")
	}
}

func TestShouldGenerateTitle(t *testing.T) {
	fresh := newSession("s1", "test-model", "build")
	if !shouldGenerateTitle(&fresh) {
		t.Error("fresh session should need a title")
	}
	renamed := newSession("s2", "test-model", "build")
	renamed.title = "My project"
	renamed.customTitle = true
	if shouldGenerateTitle(&renamed) {
		t.Error("renamed session should not get an automatic title")
	}
	if shouldGenerateTitle(nil) {
		t.Error("nil session should not get a title")
	}
}

func TestApplyGeneratedTitle(t *testing.T) {
	s := newSession("s1", "test-model", "build")
	if !applyGeneratedTitle(&s, "Pretty HTML page") {
		t.Fatal("applyGeneratedTitle refused a fresh session")
	}
	if s.title != "Pretty HTML page" {
		t.Errorf("title = %q, want the generated one", s.title)
	}
	// Same title again: no change.
	if applyGeneratedTitle(&s, "Pretty HTML page") {
		t.Error("applyGeneratedTitle reported a change for an identical title")
	}
	// Empty title: no change.
	if applyGeneratedTitle(&s, "  ") {
		t.Error("applyGeneratedTitle applied an empty title")
	}
}

func TestApplyGeneratedTitleCustomNotOverwritten(t *testing.T) {
	s := newSession("s1", "test-model", "build")
	s.title = "My project"
	s.customTitle = true
	if applyGeneratedTitle(&s, "Pretty HTML page") {
		t.Error("applyGeneratedTitle overwrote a user-renamed title")
	}
	if s.title != "My project" {
		t.Errorf("title = %q, want the custom title kept", s.title)
	}
}

func TestSessionFirstUserMessage(t *testing.T) {
	s := newSession("s1", "test-model", "build")
	if got := sessionFirstUserMessage(&s); got != "" {
		t.Errorf("empty session first user message = %q, want empty", got)
	}
	s.messages = []Message{
		{Role: "assistant", Body: "Hello!"},
		{Role: "user", Body: "Create a pretty HTML page"},
		{Role: "user", Body: "Second question"},
	}
	if got := sessionFirstUserMessage(&s); got != "Create a pretty HTML page" {
		t.Errorf("first user message = %q", got)
	}
	if got := sessionFirstUserMessage(nil); got != "" {
		t.Errorf("nil session first user message = %q, want empty", got)
	}
}
