package tui

// Tests for the per-employee custom prompt builds
// (custom_prompt.go): a prompt file embedded at build time is
// appended to the agent's system prompt as a trailing
// "# Custom instructions" section, after opencode's prompt; with
// no prompt embedded (the default build) the system prompt is
// exactly the opencode one.
//
// The embed is fixed at compile time, so these tests exercise
// both variants through agentSystemPromptWithCustom (which takes
// the custom text as a parameter) and check the default path
// through agentSystemPrompt itself.

import (
	"context"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

const testCustomPrompt = "You are a read-only assistant.\n" +
	"Only read files under /home/user/docs. Never run shell commands,\n" +
	"never write or edit files. If asked to do anything else, refuse politely."

func testPromptInfo() agentPromptInfo {
	return agentPromptInfo{ModelName: "auto", ProviderID: "test", ModelID: "auto", Workdir: "/tmp"}
}

// TestCustomPromptEmptyIsDefault: with no custom prompt the
// system prompt is exactly the opencode prompt — no extra
// section, no stray blank lines — and the embedded default is
// empty, so a plain build ships that prompt.
func TestCustomPromptEmptyIsDefault(t *testing.T) {
	if got := customPromptText(); got != "" {
		t.Errorf("embedded custom prompt = %q, want empty (default build)", got)
	}
	for _, mode := range []string{"build", "plan"} {
		def := agentSystemPrompt(mode, testPromptInfo())
		if strings.Contains(def, "# Custom instructions") {
			t.Errorf("mode %s: default prompt contains a custom section", mode)
		}
		if got := agentSystemPromptWithCustom(mode, testPromptInfo(), ""); got != def {
			t.Errorf("mode %s: empty custom prompt changed the system prompt", mode)
		}
		if strings.HasSuffix(def, "\n\n") {
			t.Errorf("mode %s: default prompt ends with a blank line", mode)
		}
	}
}

// TestCustomPromptAppendedAfterOpencodePrompt: a custom prompt
// lands as "# Custom instructions" after the whole opencode
// prompt (after the Tools section and the last opencode block),
// with the custom text inside and the opencode prompt untouched
// before it.
func TestCustomPromptAppendedAfterOpencodePrompt(t *testing.T) {
	for _, mode := range []string{"build", "plan"} {
		def := agentSystemPrompt(mode, testPromptInfo())
		got := agentSystemPromptWithCustom(mode, testPromptInfo(), testCustomPrompt)
		section := "\n# Custom instructions\n" + testCustomPrompt + "\n"
		if !strings.HasSuffix(got, section) {
			t.Errorf("mode %s: prompt does not end with the custom section\ngot tail:\n%q", mode, got[len(def):])
		}
		if prefix := strings.TrimSuffix(got, section); prefix != def {
			t.Errorf("mode %s: custom prompt changed the opencode prompt before the section", mode)
		}
		for _, anchor := range []string{"# Tools", "# Working in codebases", "# Communication"} {
			if i, j := strings.Index(got, anchor), strings.Index(got, "# Custom instructions"); i < 0 || i > j {
				t.Errorf("mode %s: %q must come before the custom section", mode, anchor)
			}
		}
		if !strings.Contains(got, "Only read files under /home/user/docs") {
			t.Errorf("mode %s: custom text missing from the prompt", mode)
		}
	}
}

// TestCustomPromptWhitespaceOnly: a prompt that is only
// whitespace (or blank lines) counts as no prompt — no section,
// no stray blank lines.
func TestCustomPromptWhitespaceOnly(t *testing.T) {
	for _, custom := range []string{"   ", "\n\n", " \n\t\n "} {
		got := agentSystemPromptWithCustom("build", testPromptInfo(), custom)
		if got != agentSystemPrompt("build", testPromptInfo()) {
			t.Errorf("whitespace-only custom prompt %q changed the system prompt", custom)
		}
	}
}

// TestCustomPromptTrimmed: leading/trailing blank lines around
// the custom text are trimmed, so the section ends cleanly.
func TestCustomPromptTrimmed(t *testing.T) {
	got := agentSystemPromptWithCustom("build", testPromptInfo(), "\n\n  "+testCustomPrompt+"\n\n")
	if strings.Contains(got, "\n\n\n") {
		t.Errorf("trimmed custom prompt left blank lines in the prompt:\n%s", got)
	}
	if !strings.HasSuffix(got, testCustomPrompt+"\n") {
		t.Errorf("trimmed custom prompt does not end with the custom text")
	}
}

// TestCustomPromptReachesRequest: the custom section travels
// with the turn — a loop run with the custom system prompt sends
// it as the request's system message, so the model really sees
// the variant's limits.
func TestCustomPromptReachesRequest(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"ok"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	sysPrompt := agentSystemPromptWithCustom("build", testPromptInfo(), testCustomPrompt)
	var events []agentEvent
	runAgentLoop(context.Background(), client, "auto", 0, false, "build", []string{sysPrompt}, 0,
		[]openai.Message{{Role: "user", Content: "hi"}}, &stubExecutor{result: "unused"},
		func(ev agentEvent) { events = append(events, ev) })
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(reqs))
	}
	sys := reqs[0].Messages[0]
	if sys.Role != "system" {
		t.Fatalf("first message role = %q, want system", sys.Role)
	}
	if !strings.Contains(sys.Content, "# Custom instructions\n"+testCustomPrompt) {
		t.Errorf("request system message has no custom section:\n%s", sys.Content)
	}
	if !strings.Contains(sys.Content, "# Tools") {
		t.Errorf("request system message lost the opencode prompt")
	}
}
