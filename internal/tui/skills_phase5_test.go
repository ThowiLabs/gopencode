package tui

// Tests for gopencode skills, phase 5: first-run seed install —
// the 7 ponytail skills plus the gopencode self-knowledge skill
// and the gopencode-wiki skill land in ~/.gopencode/skills once,
// a deleted skill is never recreated, a version bump installs
// only new ids, and existing files are never overwritten.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wantSeedSkills is the seed set, sorted (seedSkillIDs sorts):
// the gopencode self-knowledge skill first, then the
// gopencode-wiki skill, then the 7 ponytail skills.
var wantSeedSkills = []string{
	"gopencode", "gopencode-wiki",
	"ponytail", "ponytail-audit", "ponytail-debt", "ponytail-gain",
	"ponytail-help", "ponytail-review", "ponytail-workflow",
}

// wantSeedCommands is the seed command set: only the 7 ponytail
// skills ship a slash command — the gopencode skill has none.
var wantSeedCommands = []string{
	"ponytail", "ponytail-audit", "ponytail-debt", "ponytail-gain",
	"ponytail-help", "ponytail-review", "ponytail-workflow",
}

func TestEnsureSkillsSeededInstallsNine(t *testing.T) {
	home, cfg := testHome(t)
	_ = home
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatalf("ensureSkillsSeeded() = error: %v", err)
	}
	for _, id := range wantSeedSkills {
		if _, err := os.Stat(filepath.Join(cfg, "skills", id, "SKILL.md")); err != nil {
			t.Errorf("seed skill %q not installed: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg, "skills", "ponytail", "references", "stacks", "go.md")); err != nil {
		t.Errorf("seed references not installed: %v", err)
	}
	for _, name := range []string{"ponytail", "ponytail-audit", "ponytail-review"} {
		if _, err := os.Stat(filepath.Join(cfg, "commands", name+".toml")); err != nil {
			t.Errorf("seed command %q not installed: %v", name, err)
		}
	}
	// The settings record carries the version and all 9 ids.
	mark, ok := loadSkillsSeedMark()
	if !ok {
		t.Fatal("no skillsSeeded record in settings.json")
	}
	if mark.Version != skillsSeedVersion {
		t.Errorf("seed mark version = %d, want %d", mark.Version, skillsSeedVersion)
	}
	if len(mark.Installed) != len(wantSeedSkills) {
		t.Errorf("seed mark installed = %v, want the 9 seed ids", mark.Installed)
	}
	// The installed skills are discoverable with the global
	// source, and the seed commands are too.
	infos := listSkillsInfo(t.TempDir())
	if len(infos) != len(wantSeedSkills) {
		t.Fatalf("listSkillsInfo after seed = %d skills, want 9", len(infos))
	}
	for _, info := range infos {
		if info.Source != "global" {
			t.Errorf("seed skill %q source = %q, want global", info.ID, info.Source)
		}
	}
	if cmds := loadPluginCommands(t.TempDir()); len(cmds) != len(wantSeedCommands) {
		t.Errorf("loadPluginCommands after seed = %d, want 7", len(cmds))
	}
	// The license travels with the seed (attribution).
	if _, err := skillsSeedFS.ReadFile("skills_seed/LICENSE"); err != nil {
		t.Errorf("seed LICENSE missing from the embed: %v", err)
	}
}

func TestEnsureSkillsSeededDoesNotRecreateDeleted(t *testing.T) {
	_, cfg := testHome(t)
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatal(err)
	}
	deleted := filepath.Join(cfg, "skills", "ponytail")
	if err := os.RemoveAll(deleted); err != nil {
		t.Fatal(err)
	}
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatalf("second ensureSkillsSeeded() = error: %v", err)
	}
	if _, err := os.Stat(deleted); err == nil {
		t.Error("deleted seed skill ponytail was recreated on the second run")
	}
	// The other eight are still there, and the mark still lists
	// all nine.
	for _, id := range wantSeedSkills {
		if id == "ponytail" {
			continue
		}
		if _, err := os.Stat(filepath.Join(cfg, "skills", id, "SKILL.md")); err != nil {
			t.Errorf("seed skill %q disappeared: %v", id, err)
		}
	}
	mark, _ := loadSkillsSeedMark()
	found := false
	for _, id := range mark.Installed {
		if id == "ponytail" {
			found = true
		}
	}
	if !found {
		t.Errorf("seed mark installed = %v, want ponytail still listed", mark.Installed)
	}
}

func TestEnsureSkillsSeededVersionBumpInstallsOnlyNew(t *testing.T) {
	_, cfg := testHome(t)
	// Simulate an older seed (version 0) that installed only
	// ponytail, and a user who then deleted it.
	doc := loadAdvancedSettingsDoc()
	doc["skillsSeeded"] = map[string]any{"version": 0, "installed": []any{"ponytail"}}
	saveAdvancedSettingsDoc(doc)
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatalf("ensureSkillsSeeded() = error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg, "skills", "ponytail", "SKILL.md")); err == nil {
		t.Error("ponytail was reinstalled even though the old mark listed it (a deleted skill must stay deleted across a version bump)")
	}
	for _, id := range wantSeedSkills {
		if id == "ponytail" {
			continue
		}
		if _, err := os.Stat(filepath.Join(cfg, "skills", id, "SKILL.md")); err != nil {
			t.Errorf("new seed skill %q not installed on bump: %v", id, err)
		}
	}
	mark, _ := loadSkillsSeedMark()
	if mark.Version != skillsSeedVersion || len(mark.Installed) != len(wantSeedSkills) {
		t.Errorf("seed mark after bump = %+v, want version %d with all 9 ids", mark, skillsSeedVersion)
	}
}

func TestEnsureSkillsSeededDoesNotOverwrite(t *testing.T) {
	_, cfg := testHome(t)
	skillFile := filepath.Join(cfg, "skills", "ponytail", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillFile, []byte("---\nname: ponytail\n---\n\n# Mine, not the seed.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmdFile := filepath.Join(cfg, "commands", "ponytail.toml")
	if err := os.MkdirAll(filepath.Dir(cmdFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmdFile, []byte("description = \"Mine\"\nprompt = \"Mine {{args}}\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatalf("ensureSkillsSeeded() = error: %v", err)
	}
	if data, _ := os.ReadFile(skillFile); !strings.Contains(string(data), "# Mine, not the seed.") {
		t.Errorf("user SKILL.md was overwritten by the seed: %q", data)
	}
	if data, _ := os.ReadFile(cmdFile); !strings.Contains(string(data), "Mine") {
		t.Errorf("user command toml was overwritten by the seed: %q", data)
	}
	// ... but the missing seed files of that skill still arrive
	// (only existing files are kept).
	if _, err := os.Stat(filepath.Join(cfg, "skills", "ponytail", "references", "stacks", "go.md")); err != nil {
		t.Errorf("missing seed files were not filled in: %v", err)
	}
}

func TestSeedMarkSurvivesSettingsRoundTrip(t *testing.T) {
	_, _ = testHome(t)
	saveSkillsSeedMark(skillsSeedMark{Version: 1, Installed: []string{"ponytail", "ponytail-audit"}})
	data, err := os.ReadFile(advancedSettingsFile())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["skillsSeeded"]; !ok {
		t.Errorf("settings.json = %s, want a skillsSeeded key", data)
	}
}
