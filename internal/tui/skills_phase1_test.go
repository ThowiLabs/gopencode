package tui

// Tests for Claude Code skills, phase 1: discovery in
// ~/.claude/skills and ~/.claude/plugins/*/skills/* (read-only),
// /skills, /skill install, and the frontmatter-name mismatch rule.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testHome sets HOME and XDG_CONFIG_HOME to fresh temp dirs
// and returns the home dir first and the gopencode config dir
// (HOME/.gopencode) second.
func testHome(t *testing.T) (home, cfg string) {
	t.Helper()
	home = t.TempDir()
	cfg = filepath.Join(home, ".gopencode")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	configDirFallback = ""
	return home, cfg
}

func TestClaudeCodeDiscovery(t *testing.T) {
	home, _ := testHome(t)
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "plain", "# Plain\n\nDirect Claude skill.\n")
	writeSkill(t, filepath.Join(home, ".claude", "plugins", "myplugin", "skills"), "plug", "---\nname: plug\ndescription: From a plugin.\n---\n\nPlugin skill.\n")
	// A project skill of the same id wins over the Claude one.
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "plug", "# Plug\n\nProject wins.\n")

	infos := listSkillsInfo(workdir)
	byID := map[string]skillInfo{}
	for _, info := range infos {
		byID[info.ID] = info
	}
	if len(infos) != 2 {
		t.Fatalf("listSkillsInfo = %v, want plain + plug", infos)
	}
	if byID["plain"].Source != "claude-code" {
		t.Errorf("plain source = %q, want claude-code", byID["plain"].Source)
	}
	if byID["plug"].Source != "project" || !strings.Contains(byID["plug"].Description, "") {
		t.Errorf("plug source = %q, want project (precedence)", byID["plug"].Source)
	}
	if got := findSkill(workdir, "plain"); got == "" || !strings.HasSuffix(got, filepath.Join(".claude", "skills", "plain")) {
		t.Errorf("findSkill(plain) = %q, want the Claude Code directory", got)
	}
	// The catalog includes the Claude Code skill.
	if catalog := skillCatalogText(workdir); !strings.Contains(catalog, "- plain:") {
		t.Errorf("catalog = %q, want the Claude Code skill in it", catalog)
	}
}

func TestSkillNameMismatchIgnored(t *testing.T) {
	home, _ := testHome(t)
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "wrong", "---\nname: other\ndescription: Mismatched.\n---\n\nWrong name.\n")
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "good", "# Good\n\nFine.\n")

	infos, warnings := listSkillsInfoWithWarnings(workdir)
	if len(infos) != 1 || infos[0].ID != "good" {
		t.Fatalf("listSkillsInfo = %v, want only good", infos)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "wrong") || !strings.Contains(warnings[0], `"other"`) {
		t.Fatalf("warnings = %v, want one naming wrong/other", warnings)
	}
	if got := findSkill(workdir, "wrong"); got != "" {
		t.Errorf("findSkill(wrong) = %q, want empty (ignored)", got)
	}
	if text := skillsListText(workdir); !strings.Contains(text, "ignored") || !strings.Contains(text, "wrong") {
		t.Errorf("/skills text = %q, want the mismatch warning", text)
	}
}

func TestSkillInstall(t *testing.T) {
	home, cfg := testHome(t)
	workdir := t.TempDir()
	claudeDir := filepath.Join(home, ".claude", "plugins", "ponytail-pro", "skills", "ponytail")
	writeSkill(t, filepath.Join(home, ".claude", "plugins", "ponytail-pro", "skills"), "ponytail", testSkillFrontmatter)
	if err := os.MkdirAll(filepath.Join(claudeDir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "references", "go.md"), []byte("## Go\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	msg, err := installSkill(workdir, "ponytail", "global")
	if err != nil {
		t.Fatalf("installSkill(ponytail, global) = error: %v", err)
	}
	if !strings.Contains(msg, "Installed skill") || !strings.Contains(msg, "global") {
		t.Errorf("install message = %q", msg)
	}
	installed := filepath.Join(cfg, "skills", "ponytail")
	if _, err := os.Stat(filepath.Join(installed, "SKILL.md")); err != nil {
		t.Errorf("SKILL.md not copied to %s: %v", installed, err)
	}
	if _, err := os.Stat(filepath.Join(installed, "references", "go.md")); err != nil {
		t.Errorf("references/go.md not copied: %v", err)
	}
	// The Claude Code original is untouched (read-only source).
	if _, err := os.Stat(filepath.Join(claudeDir, "SKILL.md")); err != nil {
		t.Errorf("Claude Code original changed: %v", err)
	}
	// Installing the same id again from the global copy is a
	// no-op error (already installed there); installing to the
	// project from a path works.
	if _, err := installSkill(workdir, "ponytail", "global"); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Errorf("reinstall to global = %v, want an already-installed error", err)
	}
	msg, err = installSkill(workdir, filepath.Join(home, ".claude", "plugins", "ponytail-pro", "skills", "ponytail"), "project")
	if err != nil {
		t.Fatalf("installSkill(path, project) = error: %v", err)
	}
	if !strings.Contains(msg, "project") {
		t.Errorf("install message = %q, want project", msg)
	}
	if _, err := os.Stat(filepath.Join(workdir, ".gopencode", "skills", "ponytail", "SKILL.md")); err != nil {
		t.Errorf("project SKILL.md not copied: %v", err)
	}
	// Unknown id and bad destination fail clearly.
	if _, err := installSkill(workdir, "missing", "global"); err == nil || !strings.Contains(err.Error(), "no skill named") {
		t.Errorf("install missing = %v, want a not-found error", err)
	}
	if _, err := installSkill(workdir, "ponytail", "nowhere"); err == nil || !strings.Contains(err.Error(), "unknown destination") {
		t.Errorf("install bad dest = %v, want an unknown-destination error", err)
	}
	// A mismatched skill cannot be installed.
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "wrong", "---\nname: other\n---\n\nWrong.\n")
	if _, err := installSkill(workdir, filepath.Join(home, ".claude", "skills", "wrong"), "global"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("install mismatched = %v, want a mismatch error", err)
	}
}

func TestSkillsListText(t *testing.T) {
	_, _ = testHome(t)
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "ponytail", testSkillFrontmatter)
	text := skillsListText(workdir)
	if !strings.Contains(text, "- ponytail [project (.gopencode/skills)]") {
		t.Errorf("/skills text = %q, want the ponytail line with source", text)
	}
	if !strings.Contains(text, "perezoso") {
		t.Errorf("/skills text = %q, want the description", text)
	}
	empty := skillsListText(t.TempDir())
	if !strings.Contains(empty, "No skills installed yet") || !strings.Contains(empty, "/skill install") {
		t.Errorf("/skills empty text = %q, want the no-skills help", empty)
	}
}

func TestSkillSlashCommands(t *testing.T) {
	home, _ := testHome(t)
	m := New(t.TempDir())
	m.cwd = t.TempDir()
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "plain", "# Plain\n\nDirect Claude skill.\n")
	ok, _ := m.runSlashCommandArgs("skills", nil)
	if !ok {
		t.Fatal("/skills not handled")
	}
	last := m.cur().messages[len(m.cur().messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "- plain [Claude Code") {
		t.Errorf("/skills message = %+v, want the plain skill with its Claude Code source", last)
	}
	ok, _ = m.runSlashCommandArgs("skill", []string{"install", "plain"})
	if !ok {
		t.Fatal("/skill not handled")
	}
	last = m.cur().messages[len(m.cur().messages)-1]
	if !strings.Contains(last.Body, "Installed skill") {
		t.Errorf("/skill install message = %q, want the confirmation", last.Body)
	}
	ok, _ = m.runSlashCommandArgs("skill", nil)
	if !ok {
		t.Fatal("/skill (bare) not handled")
	}
	last = m.cur().messages[len(m.cur().messages)-1]
	if !strings.Contains(last.Body, "Usage: /skill install") {
		t.Errorf("/skill bare message = %q, want the usage", last.Body)
	}
}
