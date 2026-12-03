package tui

// Tests for the bundled gopencode self-knowledge skill: it is part
// of the seed set (seedSkillIDs picks it up from the directory, no
// hard-coded list), its frontmatter is valid with name == directory,
// and it shows up in the catalog and in /skills after seeding.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedIncludesGopencodeSkill(t *testing.T) {
	found := false
	for _, id := range seedSkillIDs() {
		if id == "gopencode" {
			found = true
		}
	}
	if !found {
		t.Fatalf("seedSkillIDs() = %v, want gopencode among them", seedSkillIDs())
	}
	_, cfg := testHome(t)
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatal(err)
	}
	skillFile := filepath.Join(cfg, "skills", "gopencode", "SKILL.md")
	raw, err := os.ReadFile(skillFile)
	if err != nil {
		t.Fatalf("seed skill gopencode not installed: %v", err)
	}
	fm, _ := parseSkillFrontmatter(string(raw))
	if fm.Name != "gopencode" {
		t.Errorf("gopencode frontmatter name = %q, want %q (must match the directory)", fm.Name, "gopencode")
	}
	if fm.Description == "" {
		t.Error("gopencode frontmatter has no description (the catalog line and the load trigger)")
	}
	if !strings.Contains(strings.ToLower(fm.Description), "instalar") && !strings.Contains(strings.ToLower(fm.Description), "configurar") {
		t.Errorf("gopencode description = %q, want it to say when to load it (install/configure)", fm.Description)
	}
	// The skill must state the name==directory rule it exists to
	// teach, and the never-invent-a-path rule.
	body := string(raw)
	if !strings.Contains(body, "TIENE que coincidir") || !strings.Contains(body, "videos-explicativos") {
		t.Errorf("gopencode SKILL.md does not state the name==directory rule with the videos-explicativos case")
	}
	if !strings.Contains(body, "nunca inventes una ruta") {
		t.Errorf("gopencode SKILL.md does not state the never-invent-a-path rule")
	}
	if !strings.Contains(body, ".gopencode") || !strings.Contains(body, "sessions.db") || !strings.Contains(body, "settings.json") {
		t.Errorf("gopencode SKILL.md is missing real paths (config dir, sessions.db, settings.json)")
	}
	// And it is in the catalog and in /skills, as a global skill.
	if catalog := skillCatalogText(t.TempDir()); !strings.Contains(catalog, "- gopencode:") {
		t.Errorf("skillCatalogText after seed = %q, want the gopencode line", catalog)
	}
	if list := skillsListText(t.TempDir()); !strings.Contains(list, "- gopencode [global (") {
		t.Errorf("/skills after seed = %q, want gopencode listed as global", list)
	}
}
