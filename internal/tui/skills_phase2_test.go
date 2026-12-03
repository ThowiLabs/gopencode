package tui

// Tests for Claude Code skills, phase 2: references/ and scripts/
// under demand — the model reads one reference with the read tool
// (the path comes from the skill result) and scripts are listed
// for the shell tool.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func TestSkillReferenceReadOnDemand(t *testing.T) {
	workdir := t.TempDir()
	dir := filepath.Join(workdir, ".gopencode", "skills", "ponytail")
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "ponytail", testSkillFrontmatter)
	if err := os.MkdirAll(filepath.Join(dir, "references", "stacks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "references", "stacks", "go.md"), []byte("## Go\n\nFundamentos del stack de Go.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "references", "seguridad.md"), []byte("## Seguridad\n\nReglas.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	exec := newRealToolExecutor(workdir, nil)

	// The skill result lists the reference with its first line.
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"ponytail"}`},
	})
	if err != nil {
		t.Fatalf("skill Execute = error: %v", err)
	}
	if !strings.Contains(result.Text, "references/stacks/go.md — Go") {
		t.Fatalf("skill result = %q, want the Go reference listed", result.Text)
	}
	// The model reads exactly that reference with the read tool,
	// using the skill directory from the result plus the relative
	// path — and gets its content, not the other reference's.
	read, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "read", Arguments: `{"path":".gopencode/skills/ponytail/references/stacks/go.md"}`},
	})
	if err != nil {
		t.Fatalf("read reference = error: %v", err)
	}
	if !strings.Contains(read.Text, "Fundamentos del stack de Go") {
		t.Errorf("read result = %q, want the Go reference content", read.Text)
	}
	if strings.Contains(read.Text, "Seguridad") {
		t.Errorf("read result = %q, want only the Go reference", read.Text)
	}
}

func TestSkillScriptsListed(t *testing.T) {
	workdir := t.TempDir()
	dir := filepath.Join(workdir, ".gopencode", "skills", "helper")
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "helper", "# Helper\n\nDo it.\n")
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	exec := newRealToolExecutor(workdir, nil)
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"helper"}`},
	})
	if err != nil {
		t.Fatalf("skill Execute = error: %v", err)
	}
	if !strings.Contains(result.Text, "Scripts — run one with the shell tool") ||
		!strings.Contains(result.Text, "- scripts/check.sh") {
		t.Errorf("skill result = %q, want the scripts list", result.Text)
	}
	// And the script runs through the normal shell tool.
	out, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"sh .gopencode/skills/helper/scripts/check.sh"}`},
	})
	if err != nil {
		t.Fatalf("shell script = error: %v", err)
	}
	if !strings.Contains(out.Text, "ok") {
		t.Errorf("shell result = %q, want the script output", out.Text)
	}
}
