package tui

// Tests for Claude Code skills, phase 3: allowed-tools enforcement
// per turn after activation, unknown names warned (not failed),
// and argument-hint visibility in /skills and the catalog.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

const testRestrictedSkill = `---
name: restricted
description: Read-only research skill.
allowed-tools: Read, Grep
---

# Restricted

Research only: read and search, never change anything.
`

const testUnknownToolsSkill = `---
name: weird
description: A skill with tools gopencode does not have.
allowed-tools: Read, WebFetch, Task
---

# Weird

Read, and something else.
`

func TestMapAllowedTools(t *testing.T) {
	allowed, display, unknown := mapAllowedTools([]string{"Read", "Grep"})
	if !allowed["read"] || !allowed["grep"] || len(allowed) != 2 {
		t.Errorf("mapAllowedTools(Read, Grep) = %v, want read+grep", allowed)
	}
	if len(display) != 2 || display[0] != "Read" || display[1] != "Grep" {
		t.Errorf("display = %v", display)
	}
	if len(unknown) != 0 {
		t.Errorf("unknown = %v, want none", unknown)
	}
	allowed, _, unknown = mapAllowedTools([]string{"Read", "WebFetch", "Task", "bash"})
	if !allowed["read"] || !allowed["shell"] {
		t.Errorf("mapAllowedTools mixed = %v, want read+shell", allowed)
	}
	if len(unknown) != 2 || unknown[0] != "WebFetch" || unknown[1] != "Task" {
		t.Errorf("unknown = %v, want [WebFetch Task]", unknown)
	}
}

func TestSkillAllowedToolsEnforced(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "restricted", testRestrictedSkill)
	if err := os.WriteFile(filepath.Join(workdir, "notes.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	exec := newRealToolExecutor(workdir, nil)
	call := func(name, args string) (string, error) {
		res, err := exec.Execute(context.Background(), openai.ToolCall{
			Function: openai.FunctionCall{Name: name, Arguments: args},
		})
		if err != nil {
			return "", err
		}
		return res.Text, nil
	}
	// Before activation, nothing is restricted.
	if _, err := call("write", `{"path":"before.txt","content":"x"}`); err != nil {
		t.Fatalf("write before activation = error: %v", err)
	}
	// Activate the skill: the result names the allowlist.
	result, err := call("skill", `{"id":"restricted"}`)
	if err != nil {
		t.Fatalf("skill restricted = error: %v", err)
	}
	if !strings.Contains(result, "Allowed tools for this turn (allowed-tools): Read, Grep") {
		t.Errorf("skill result = %q, want the allowlist line", result)
	}
	// Allowed tools keep working.
	if out, err := call("read", `{"path":"notes.txt"}`); err != nil || !strings.Contains(out, "hello world") {
		t.Errorf("read after activation = %q, %v, want the file", out, err)
	}
	if _, err := call("grep", `{"pattern":"hello","path":"."}`); err != nil {
		t.Errorf("grep after activation = error: %v", err)
	}
	// A write is rejected with a clear error, not silence.
	_, err = call("write", `{"path":"after.txt","content":"x"}`)
	if err == nil || !strings.Contains(err.Error(), "skill restricted allows only Read, Grep") ||
		!strings.Contains(err.Error(), "write is not allowed") {
		t.Errorf("write after activation = %v, want a clear allowed-tools error", err)
	}
	if _, err := os.Stat(filepath.Join(workdir, "after.txt")); err == nil {
		t.Error("after.txt was written despite the rejection")
	}
	// Shell is gated too (Bash maps to shell).
	_, err = call("shell", `{"command":"echo hi"}`)
	if err == nil || !strings.Contains(err.Error(), "shell is not allowed") {
		t.Errorf("shell after activation = %v, want a clear allowed-tools error", err)
	}
	// Ungated tools are untouched by the allowlist.
	if _, err := call("todowrite", `{"todos":[{"content":"check","status":"pending"}]}`); err != nil {
		t.Errorf("todowrite after activation = error: %v", err)
	}
}

func TestSkillAllowedToolsUnknownWarned(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "weird", testUnknownToolsSkill)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	exec := newRealToolExecutor(workdir, nil)
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"weird"}`},
	})
	if err != nil {
		t.Fatalf("skill weird = error: %v", err)
	}
	if !strings.Contains(result.Text, "allowed-tools WebFetch, Task have no gopencode equivalent and were ignored") {
		t.Errorf("skill result = %q, want the unknown-tools warning", result.Text)
	}
	// Read still works (it mapped); the unknown names changed
	// nothing: a read of a missing file fails in read itself,
	// never with an allowlist rejection.
	_, err = exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"README.md"}`},
	})
	if err != nil && strings.Contains(err.Error(), "allows only") {
		t.Errorf("read after weird skill = allowlist error: %v", err)
	}
}

func TestArgumentHintVisible(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "ponytail", testSkillFrontmatter)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if text := skillsListText(workdir); !strings.Contains(text, "ponytail") || !strings.Contains(text, "[lite|full|ultra|off]") {
		t.Errorf("/skills text = %q, want the ponytail line with its argument hint", text)
	}
	if catalog := skillCatalogText(workdir); !strings.Contains(catalog, "- ponytail:") || !strings.Contains(catalog, "[lite|full|ultra|off]") {
		t.Errorf("catalog = %q, want the ponytail line with its argument hint", catalog)
	}
}
