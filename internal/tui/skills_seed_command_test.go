package tui

// Tests for /skill seed: the on-demand install of the bundled
// default skills — missing seeds install, already-installed is a
// no-op, a deleted seed skill is recovered (unlike the startup
// seed, which never recreates one), and a mid-session install
// shows up in the next turn's system prompt with no restart.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillSeedInstallsMissing(t *testing.T) {
	_, cfg := testHome(t)
	rep, err := installSeedSkills(true)
	if err != nil {
		t.Fatalf("installSeedSkills(true) = error: %v", err)
	}
	if len(rep.SkillsInstalled) != len(wantSeedSkills) {
		t.Errorf("SkillsInstalled = %v, want the 7 seed ids", rep.SkillsInstalled)
	}
	if len(rep.SkillsPresent) != 0 {
		t.Errorf("SkillsPresent = %v, want none on a fresh home", rep.SkillsPresent)
	}
	if len(rep.CommandsInstalled) != len(wantSeedSkills) {
		t.Errorf("CommandsInstalled = %v, want the 7 seed commands", rep.CommandsInstalled)
	}
	for _, id := range wantSeedSkills {
		if _, err := os.Stat(filepath.Join(cfg, "gopencode", "skills", id, "SKILL.md")); err != nil {
			t.Errorf("seed skill %q not installed: %v", id, err)
		}
	}
	// The mark is updated, and the installed skills are
	// discoverable in the catalog.
	mark, ok := loadSkillsSeedMark()
	if !ok || mark.Version != skillsSeedVersion || len(mark.Installed) != len(wantSeedSkills) {
		t.Errorf("seed mark = %+v (ok=%v), want version %d with all 7 ids", mark, ok, skillsSeedVersion)
	}
	if catalog := skillCatalogText(t.TempDir()); !strings.Contains(catalog, "- ponytail:") {
		t.Errorf("skillCatalogText after seed = %q, want the ponytail line", catalog)
	}
}

func TestSkillSeedAlreadyInstalledIsNoop(t *testing.T) {
	home, cfg := testHome(t)
	_ = home
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatal(err)
	}
	// A user edit to a seed skill must survive the explicit
	// re-install: existing files are never overwritten.
	skillFile := filepath.Join(cfg, "gopencode", "skills", "ponytail", "SKILL.md")
	if err := os.WriteFile(skillFile, []byte("---\nname: ponytail\n---\n\n# Mine, not the seed.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := installSeedSkills(true)
	if err != nil {
		t.Fatalf("installSeedSkills(true) = error: %v", err)
	}
	if len(rep.SkillsInstalled) != 0 {
		t.Errorf("SkillsInstalled = %v, want none when everything is already there", rep.SkillsInstalled)
	}
	if len(rep.SkillsPresent) != len(wantSeedSkills) {
		t.Errorf("SkillsPresent = %v, want all 7 seed ids", rep.SkillsPresent)
	}
	if len(rep.CommandsInstalled) != 0 {
		t.Errorf("CommandsInstalled = %v, want none when everything is already there", rep.CommandsInstalled)
	}
	if len(rep.CommandsPresent) != len(wantSeedSkills) {
		t.Errorf("CommandsPresent = %v, want all 7 seed commands", rep.CommandsPresent)
	}
	if data, _ := os.ReadFile(skillFile); !strings.Contains(string(data), "# Mine, not the seed.") {
		t.Errorf("user SKILL.md was overwritten by /skill seed: %q", data)
	}
	if got := seedInstallText(rep, nil); !strings.Contains(got, "Already installed (7)") || strings.Contains(got, "Installed default skills") {
		t.Errorf("seedInstallText = %q, want the already-installed report only", got)
	}
}

func TestSkillSeedRecoversDeletedSkill(t *testing.T) {
	_, cfg := testHome(t)
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatal(err)
	}
	deleted := filepath.Join(cfg, "gopencode", "skills", "ponytail")
	if err := os.RemoveAll(deleted); err != nil {
		t.Fatal(err)
	}
	// The startup seed leaves it deleted (the rule in
	// skills_seed.go) ...
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(deleted); err == nil {
		t.Fatal("startup seed recreated the deleted skill (it must not)")
	}
	// ... but the explicit command brings it back.
	rep, err := installSeedSkills(true)
	if err != nil {
		t.Fatalf("installSeedSkills(true) = error: %v", err)
	}
	if len(rep.SkillsInstalled) != 1 || rep.SkillsInstalled[0] != "ponytail" {
		t.Errorf("SkillsInstalled = %v, want only [ponytail]", rep.SkillsInstalled)
	}
	if len(rep.SkillsPresent) != len(wantSeedSkills)-1 {
		t.Errorf("SkillsPresent = %v, want the other 6 seed ids", rep.SkillsPresent)
	}
	if _, err := os.Stat(filepath.Join(deleted, "SKILL.md")); err != nil {
		t.Errorf("deleted seed skill ponytail was not recovered: %v", err)
	}
	mark, _ := loadSkillsSeedMark()
	if len(mark.Installed) != len(wantSeedSkills) {
		t.Errorf("seed mark installed = %v, want all 7 ids after recovery", mark.Installed)
	}
}

func TestSkillSeedMidSessionPromptSeesPonytail(t *testing.T) {
	_, _ = testHome(t)
	workdir := t.TempDir()
	info := agentPromptInfo{ModelName: "auto", ProviderID: "fake", ModelID: "auto", Workdir: workdir}
	joined := strings.Join(agentSystemPromptParts("build", info), "\n\n")
	if strings.Contains(joined, "- ponytail:") {
		t.Fatalf("system prompt before seed already lists ponytail: %q", joined)
	}
	// Mid-session install: the next turn's prompt is built from
	// disk (skillCatalogText per turn), so no restart is needed.
	if _, err := installSeedSkills(true); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(agentSystemPromptParts("build", info), "\n\n")
	if !strings.Contains(joined, "- ponytail:") {
		t.Errorf("system prompt after seed = %q, want the ponytail catalog line", joined)
	}
	// And /skills lists them immediately too.
	if list := skillsListText(workdir); !strings.Contains(list, "- ponytail [global (") {
		t.Errorf("/skills after seed = %q, want ponytail listed as global", list)
	}
}

func TestRunSkillSlashSeed(t *testing.T) {
	_, cfg := testHome(t)
	m := New(t.TempDir())
	m.cwd = t.TempDir()
	if ok, _ := m.runSlashCommandArgs("skill", []string{"seed"}); !ok {
		t.Fatal("/skill seed not handled")
	}
	msgs := m.cur().messages
	if len(msgs) == 0 {
		t.Fatal("no session message after /skill seed")
	}
	body := msgs[len(msgs)-1].Body
	if !strings.Contains(body, "Installed default skills (7)") || !strings.Contains(body, "ponytail") {
		t.Errorf("/skill seed message = %q, want the installed report with ponytail", body)
	}
	if !strings.Contains(body, "no restart needed") {
		t.Errorf("/skill seed message = %q, want the no-restart note", body)
	}
	if _, err := os.Stat(filepath.Join(cfg, "gopencode", "skills", "ponytail", "SKILL.md")); err != nil {
		t.Errorf("ponytail not on disk after /skill seed: %v", err)
	}
	// A second /skill seed is a no-op report, not a reinstall.
	if ok, _ := m.runSlashCommandArgs("skill", []string{"seed"}); !ok {
		t.Fatal("second /skill seed not handled")
	}
	body = m.cur().messages[len(m.cur().messages)-1].Body
	if !strings.Contains(body, "Already installed (7)") || strings.Contains(body, "Installed default skills") {
		t.Errorf("second /skill seed message = %q, want the already-installed report only", body)
	}
	// The usage still documents install.
	if ok, _ := m.runSlashCommandArgs("skill", nil); !ok {
		t.Fatal("/skill not handled")
	}
	body = m.cur().messages[len(m.cur().messages)-1].Body
	if !strings.Contains(body, "/skill seed") || !strings.Contains(body, "/skill install") {
		t.Errorf("/skill usage = %q, want both install and seed", body)
	}
}
