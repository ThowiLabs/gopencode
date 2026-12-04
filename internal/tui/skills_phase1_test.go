package tui

// Tests for gopencode skills, phase 1: discovery in the project's
// .gopencode/skills and the global ~/.gopencode/skills only —
// skills from other CLIs (~/.claude/skills,
// ~/.claude/plugins/*/skills/*) are deliberately NOT discovered
// (the phase-1 decision to list them read-only was reversed: the
// user found listing other CLIs' skills, plus their mismatch
// warnings, annoying) — plus /skills, /skill install, and the
// frontmatter-name mismatch rule.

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

func TestNoClaudeCodeDiscovery(t *testing.T) {
	home, _ := testHome(t)
	workdir := t.TempDir()
	// Skills in the Claude Code locations must be invisible:
	// a plain one, one under a plugin, and a whole tree of
	// mismatched ones (which used to produce /skills warnings).
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "plain", "# Plain\n\nDirect Claude skill.\n")
	writeSkill(t, filepath.Join(home, ".claude", "plugins", "myplugin", "skills"), "plug", "---\nname: plug\ndescription: From a plugin.\n---\n\nPlugin skill.\n")
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "wrong", "---\nname: other\ndescription: Mismatched.\n---\n\nWrong name.\n")
	writeSkill(t, filepath.Join(home, ".claude", "plugins", "other", "skills"), "alsowrong", "---\nname: different\n---\n\nWrong name too.\n")
	// Only a gopencode skill counts.
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "own", "# Own\n\nProject skill.\n")

	infos, warnings := listSkillsInfoWithWarnings(workdir)
	if len(infos) != 1 || infos[0].ID != "own" {
		t.Fatalf("listSkillsInfo = %v, want only own", infos)
	}
	if infos[0].Source != "project" {
		t.Errorf("own source = %q, want project", infos[0].Source)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none (the ~/.claude tree is not scanned at all)", warnings)
	}
	if got := findSkill(workdir, "plain"); got != "" {
		t.Errorf("findSkill(plain) = %q, want empty (Claude Code skills are not discovered)", got)
	}
	if got := findSkill(workdir, "plug"); got != "" {
		t.Errorf("findSkill(plug) = %q, want empty (Claude Code plugin skills are not discovered)", got)
	}
	// Neither the catalog nor /skills mentions them.
	if catalog := skillCatalogText(workdir); strings.Contains(catalog, "plain") || strings.Contains(catalog, "plug") {
		t.Errorf("catalog = %q, want no Claude Code skill in it", catalog)
	}
	if text := skillsListText(workdir); strings.Contains(text, "plain") || strings.Contains(text, "plug") || strings.Contains(text, "ignored") {
		t.Errorf("/skills text = %q, want no Claude Code skill and no warning", text)
	}
}

func TestSkillNameMismatchIgnored(t *testing.T) {
	_, cfg := testHome(t)
	workdir := t.TempDir()
	writeSkill(t, filepath.Join(cfg, "skills"), "wrong", "---\nname: other\ndescription: Mismatched.\n---\n\nWrong name.\n")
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
	_, cfg := testHome(t)
	workdir := t.TempDir()
	// An explicit path outside the discovery directories still
	// installs — installing from a path the user gives is the
	// user's choice, not automatic discovery.
	external := t.TempDir()
	writeSkill(t, external, "ponytail", testSkillFrontmatter)
	ponytailDir := filepath.Join(external, "ponytail")
	if err := os.MkdirAll(filepath.Join(ponytailDir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ponytailDir, "references", "go.md"), []byte("## Go\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Install by id from the project directory.
	writeSkill(t, filepath.Join(workdir, ".gopencode", "skills"), "deploy", "---\nname: deploy\ndescription: Ship it to production.\n---\n\n# Deploy\n\nShip it.\n")
	msg, err := installSkill(workdir, "deploy", "global")
	if err != nil {
		t.Fatalf("installSkill(deploy, global) = error: %v", err)
	}
	if !strings.Contains(msg, "Installed skill") || !strings.Contains(msg, "global") {
		t.Errorf("install message = %q", msg)
	}
	if _, err := os.Stat(filepath.Join(cfg, "skills", "deploy", "SKILL.md")); err != nil {
		t.Errorf("SKILL.md not copied to the global dir: %v", err)
	}

	// Install from an explicit path, with references, to the
	// global directory; the source directory is untouched.
	msg, err = installSkill(workdir, ponytailDir, "global")
	if err != nil {
		t.Fatalf("installSkill(path, global) = error: %v", err)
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
	if _, err := os.Stat(filepath.Join(ponytailDir, "SKILL.md")); err != nil {
		t.Errorf("explicit-path source changed: %v", err)
	}
	// Installing the same id again from the global copy is a
	// no-op error (already installed there); installing to the
	// project from a path works.
	if _, err := installSkill(workdir, "ponytail", "global"); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Errorf("reinstall to global = %v, want an already-installed error", err)
	}
	msg, err = installSkill(workdir, ponytailDir, "project")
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
	mismatchBase := t.TempDir()
	writeSkill(t, mismatchBase, "wrong", "---\nname: other\n---\n\nWrong.\n")
	if _, err := installSkill(workdir, filepath.Join(mismatchBase, "wrong"), "global"); err == nil || !strings.Contains(err.Error(), "does not match") {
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
	_, _ = testHome(t)
	m := New(t.TempDir())
	m.cwd = t.TempDir()
	writeSkill(t, filepath.Join(m.cwd, ".gopencode", "skills"), "plain", "# Plain\n\nProject skill.\n")
	ok, _ := m.runSlashCommandArgs("skills", nil)
	if !ok {
		t.Fatal("/skills not handled")
	}
	last := m.cur().messages[len(m.cur().messages)-1]
	if last.Role != "system" || !strings.Contains(last.Body, "- plain [project") {
		t.Errorf("/skills message = %+v, want the plain skill with its project source", last)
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
