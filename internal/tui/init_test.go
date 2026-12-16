package tui

// Tests for /init (guided AGENTS.md setup): the command submits
// the init task to the agent loop as a user message, like a plugin
// command's prompt — it needs a provider and build mode.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// initTestModel returns a model whose current session uses the
// fake provider (backed by srv) at fake/test-model, in the given
// mode.
func initTestModel(t *testing.T, srvURL, mode string) Model {
	t.Helper()
	m := New(t.TempDir())
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srvURL + "/v1", Models: []string{"test-model"}},
	}
	m.cur().model = "fake/test-model"
	m.cur().mode = mode
	return m
}

// initUserMessage returns the last user message of the current
// session, or "" when there is none.
func initUserMessage(m Model) string {
	for i := len(m.cur().messages) - 1; i >= 0; i-- {
		if m.cur().messages[i].Role == "user" {
			return m.cur().messages[i].Body
		}
	}
	return ""
}

func TestInitStartsTurnWithInitPrompt(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Done."}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	m := initTestModel(t, srv.URL, "build")
	// A message already in the session: /init works from inside
	// a session too, not only from the home screen.
	m.append(Message{Role: "user", Body: "hello"})
	m.append(Message{Role: "assistant", Body: "hi"})
	ok, cmd := m.runSlashCommandArgs("init", nil)
	if !ok {
		t.Fatal("runSlashCommandArgs(\"init\") = false, want handled")
	}
	if cmd == nil {
		t.Fatal("runSlashCommandArgs(\"init\") returned no command, want a turn")
	}
	body := initUserMessage(m)
	if !strings.Contains(body, "AGENTS.md") || !strings.Contains(body, "project root") {
		t.Errorf("init prompt = %q, want AGENTS.md in the project root", body)
	}
	if !strings.Contains(body, "build, test, lint") {
		t.Errorf("init prompt = %q, want the build/test/lint commands", body)
	}
	if m.cur().mode != "build" {
		t.Errorf("mode = %q, want build", m.cur().mode)
	}
}

func TestInitNoProviderShowsLoginGuidance(t *testing.T) {
	m := New(t.TempDir())
	// No saved provider at all: New() loads the real
	// ~/.gopencode/providers.json, which may match the default
	// model, so clear it for a hermetic no-provider case.
	m.providers = nil
	// Default model (anthropic/claude-sonnet-4-5) has no saved
	// provider, so startAgentLoop would return nil.
	ok, cmd := m.runSlashCommandArgs("init", nil)
	if !ok {
		t.Fatal("runSlashCommandArgs(\"init\") = false, want handled")
	}
	if cmd != nil {
		t.Error("runSlashCommandArgs(\"init\") started a turn with no provider, want none")
	}
	if got := initUserMessage(m); got != "" {
		t.Errorf("user message = %q, want no message sent", got)
	}
	last := m.cur().messages[len(m.cur().messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "/login") {
		t.Errorf("last message = %+v, want the /login guidance", last)
	}
}

func TestInitPlanModeSwitchesToBuild(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Done."}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	m := initTestModel(t, srv.URL, "plan")
	ok, cmd := m.runSlashCommandArgs("init", nil)
	if !ok || cmd == nil {
		t.Fatalf("runSlashCommandArgs(\"init\") = (%v, %v), want a turn", ok, cmd)
	}
	if m.cur().mode != "build" {
		t.Errorf("mode = %q, want build (plan mode has no write tools)", m.cur().mode)
	}
	switched := false
	for _, msg := range m.cur().messages {
		if msg.Role == "system" && strings.Contains(msg.Body, "build mode") {
			switched = true
		}
	}
	if !switched {
		t.Error("no system message explains the switch to build mode")
	}
}

func TestInitExtraArgsAppended(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Done."}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	m := initTestModel(t, srv.URL, "build")
	ok, cmd := m.runSlashCommandArgs("init", []string{"focus", "on", "the", "build", "system"})
	if !ok || cmd == nil {
		t.Fatalf("runSlashCommandArgs(\"init\", args) = (%v, %v), want a turn", ok, cmd)
	}
	if body := initUserMessage(m); !strings.Contains(body, "focus on the build system") {
		t.Errorf("init prompt = %q, want the extra args appended", body)
	}
}

func TestInitExistingAgentsMdIncludesUpdateInstruction(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Done."}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, "AGENTS.md"), []byte("# My rules\n\nNever deploy on Fridays.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := initTestModel(t, srv.URL, "build")
	m.cwd = workdir
	ok, cmd := m.runSlashCommandArgs("init", nil)
	if !ok || cmd == nil {
		t.Fatalf("runSlashCommandArgs(\"init\") = (%v, %v), want a turn", ok, cmd)
	}
	body := initUserMessage(m)
	if !strings.Contains(body, "update it in place") || !strings.Contains(body, "preserving any instructions the user wrote") {
		t.Errorf("init prompt = %q, want the update-in-place instruction", body)
	}
}
