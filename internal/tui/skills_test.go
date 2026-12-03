package tui

// Tests for Claude Code skills, phase 0: frontmatter parsing,
// the catalog in the system prompt, and handleSkill returning the
// body without frontmatter plus the references list.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

const testSkillFrontmatter = `---
name: ponytail
description: >
  Modo desarrollador senior perezoso: el cambio más pequeño que resuelve el
  problema completo, con seguridad y tests proporcionales. Usar en cualquier
  tarea de código y cuando el usuario diga "ponytail" o "sé perezoso".
argument-hint: "[lite|full|ultra|off]"
license: MIT
---

# Ponytail

Eres un desarrollador senior perezoso.
`

func TestParseSkillFrontmatterFolded(t *testing.T) {
	fm, body := parseSkillFrontmatter(testSkillFrontmatter)
	if !fm.HasFrontmatter {
		t.Fatal("frontmatter not detected")
	}
	if fm.Name != "ponytail" {
		t.Errorf("name = %q, want ponytail", fm.Name)
	}
	if !strings.Contains(fm.Description, "Modo desarrollador senior perezoso") ||
		!strings.Contains(fm.Description, "sé perezoso") {
		t.Errorf("description = %q, want the folded lines joined", fm.Description)
	}
	if strings.Contains(fm.Description, "\n") {
		t.Errorf("folded description = %q, want no newlines", fm.Description)
	}
	if fm.ArgumentHint != "[lite|full|ultra|off]" {
		t.Errorf("argument-hint = %q", fm.ArgumentHint)
	}
	if fm.License != "MIT" {
		t.Errorf("license = %q, want MIT", fm.License)
	}
	if strings.Contains(body, "---") || strings.Contains(body, "description:") {
		t.Errorf("body = %q, want no frontmatter left", body)
	}
	if !strings.Contains(body, "# Ponytail") {
		t.Errorf("body = %q, want the instructions", body)
	}
}

func TestParseSkillFrontmatterAllowedTools(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"---\nname: x\nallowed-tools: Read, Grep\n---\n\nBody\n", []string{"Read", "Grep"}},
		{"---\nname: x\nallowed-tools: [Read, Grep]\n---\n\nBody\n", []string{"Read", "Grep"}},
		{"---\nname: x\nallowed-tools:\n  - Read\n  - Grep\n---\n\nBody\n", []string{"Read", "Grep"}},
		{"---\nname: x\n---\n\nBody\n", nil},
	} {
		fm, _ := parseSkillFrontmatter(tc.in)
		if len(fm.AllowedTools) != len(tc.want) {
			t.Errorf("allowed-tools %q = %v, want %v", tc.in, fm.AllowedTools, tc.want)
			continue
		}
		for i, w := range tc.want {
			if fm.AllowedTools[i] != w {
				t.Errorf("allowed-tools %q = %v, want %v", tc.in, fm.AllowedTools, tc.want)
			}
		}
	}
}

func TestParseSkillFrontmatterNone(t *testing.T) {
	fm, body := parseSkillFrontmatter("# Plain\n\nNo frontmatter here.\n")
	if fm.HasFrontmatter {
		t.Error("plain body reported frontmatter")
	}
	if body != "# Plain\n\nNo frontmatter here.\n" {
		t.Errorf("body = %q, want it unchanged", body)
	}
	// An unclosed frontmatter is not a frontmatter either.
	fm, body = parseSkillFrontmatter("---\nname: x\n\nBody\n")
	if fm.HasFrontmatter || !strings.HasPrefix(body, "---") {
		t.Errorf("unclosed frontmatter: has=%v body=%q", fm.HasFrontmatter, body)
	}
}

func TestListSkillsInfoAndCatalog(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "ponytail", testSkillFrontmatter)
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "plain", "# Plain\n\nJust instructions.\n")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	infos := listSkillsInfo(workdir)
	if len(infos) != 2 {
		t.Fatalf("listSkillsInfo = %d skills, want 2", len(infos))
	}
	byID := map[string]skillInfo{}
	for _, info := range infos {
		byID[info.ID] = info
	}
	if byID["ponytail"].Source != "project" {
		t.Errorf("ponytail source = %q, want project", byID["ponytail"].Source)
	}
	if !strings.Contains(byID["ponytail"].Description, "perezoso") {
		t.Errorf("ponytail description = %q", byID["ponytail"].Description)
	}
	if byID["ponytail"].ArgumentHint != "[lite|full|ultra|off]" {
		t.Errorf("ponytail argument-hint = %q", byID["ponytail"].ArgumentHint)
	}
	if byID["plain"].Description != "" {
		t.Errorf("plain description = %q, want empty", byID["plain"].Description)
	}
	if ids := listSkills(workdir); len(ids) != 2 || ids[0] != "plain" || ids[1] != "ponytail" {
		t.Errorf("listSkills = %v, want [plain ponytail]", ids)
	}
	catalog := skillCatalogText(workdir)
	if !strings.Contains(catalog, "- ponytail: Modo desarrollador") {
		t.Errorf("catalog = %q, want the ponytail line", catalog)
	}
	if !strings.Contains(catalog, "- plain: plain") {
		t.Errorf("catalog = %q, want the plain line falling back to the name", catalog)
	}
	if got := skillCatalogText(t.TempDir()); got != "" {
		t.Errorf("catalog with no skills = %q, want empty", got)
	}
}

func TestHandleSkillStripsFrontmatterAndListsReferences(t *testing.T) {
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
	// A leading HTML comment is provenance, not a summary: the
	// first line reported must be the heading after it.
	if err := os.WriteFile(filepath.Join(dir, "references", "nota.md"), []byte("<!-- Extraído de otro doc. Cargar bajo demanda. -->\n\n## Nota real\n\nTexto.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	exec := newRealToolExecutor(workdir, nil)
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"ponytail"}`},
	})
	if err != nil {
		t.Fatalf("skill Execute = error: %v", err)
	}
	if strings.Contains(result.Text, "---") || strings.Contains(result.Text, "description:") ||
		strings.Contains(result.Text, "argument-hint") {
		t.Errorf("skill result = %q, want no frontmatter in it", result.Text)
	}
	if !strings.Contains(result.Text, "Eres un desarrollador senior perezoso") {
		t.Errorf("skill result = %q, want the body", result.Text)
	}
	if !strings.Contains(result.Text, "references/stacks/go.md — Go") {
		t.Errorf("skill result = %q, want the Go reference with its first line", result.Text)
	}
	if !strings.Contains(result.Text, "references/seguridad.md — Seguridad") {
		t.Errorf("skill result = %q, want the seguridad reference with its first line", result.Text)
	}
	if !strings.Contains(result.Text, "references/nota.md — Nota real") {
		t.Errorf("skill result = %q, want the nota reference skipping its leading HTML comment", result.Text)
	}
}

func TestSkillCatalogInSystemPrompt(t *testing.T) {
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "ponytail", testSkillFrontmatter)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	parts := agentSystemPromptParts("build", agentPromptInfo{ModelName: "auto", ProviderID: "fake", ModelID: "auto", Workdir: workdir})
	joined := strings.Join(parts, "\n\n")
	if !strings.Contains(joined, "- ponytail: Modo desarrollador") {
		t.Errorf("system prompt = %q, want the skills catalog", joined)
	}
	if got := agentSystemPrompt("build", agentPromptInfo{ModelName: "auto", ProviderID: "fake", ModelID: "auto", Workdir: workdir}); got != joined {
		t.Error("agentSystemPrompt != join(agentSystemPromptParts)")
	}
	// No skills: the prompt has no catalog part (the skill tool
	// description still mentions the catalog in general, so check
	// for the catalog line itself, not the words).
	emptyWorkdir := t.TempDir()
	if got := skillCatalogText(emptyWorkdir); got != "" {
		t.Errorf("catalog with no skills = %q, want empty", got)
	}
	parts = agentSystemPromptParts("build", agentPromptInfo{ModelName: "auto", ProviderID: "fake", ModelID: "auto", Workdir: emptyWorkdir})
	if strings.Contains(strings.Join(parts, "\n\n"), "- ponytail:") {
		t.Error("system prompt lists skills when none are installed")
	}
}
