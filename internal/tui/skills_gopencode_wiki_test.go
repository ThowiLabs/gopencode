package tui

// Tests for the bundled gopencode-wiki skill: it is part of the
// seed set (seedSkillIDs picks it up from the directory, no
// hard-coded list), its frontmatter is valid with name ==
// directory and a description within limits, and it shows up in
// the catalog and in /skills after seeding. Its body states the
// verified procedures: install a skill from a URL (no restart)
// and configure an MCP server in settings.json (restart
// required, no hot reload, no OAuth, no timeout field).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedIncludesGopencodeWikiSkill(t *testing.T) {
	found := false
	for _, id := range seedSkillIDs() {
		if id == "gopencode-wiki" {
			found = true
		}
	}
	if !found {
		t.Fatalf("seedSkillIDs() = %v, want gopencode-wiki among them", seedSkillIDs())
	}
	_, cfg := testHome(t)
	if err := ensureSkillsSeeded(); err != nil {
		t.Fatal(err)
	}
	skillFile := filepath.Join(cfg, "skills", "gopencode-wiki", "SKILL.md")
	raw, err := os.ReadFile(skillFile)
	if err != nil {
		t.Fatalf("seed skill gopencode-wiki not installed: %v", err)
	}
	fm, _ := parseSkillFrontmatter(string(raw))
	if fm.Name != "gopencode-wiki" {
		t.Errorf("gopencode-wiki frontmatter name = %q, want %q (must match the directory)", fm.Name, "gopencode-wiki")
	}
	if len(fm.Description) < 1 || len(fm.Description) > 1024 {
		t.Errorf("gopencode-wiki description length = %d, want 1-1024 chars", len(fm.Description))
	}
	desc := strings.ToLower(fm.Description)
	if !strings.Contains(desc, "url") || !strings.Contains(desc, "mcp") {
		t.Errorf("gopencode-wiki description = %q, want it to say when to load it (skill from a URL, MCP server)", fm.Description)
	}
	// The body states the procedures as the code implements
	// them: /skill install validates the name, skills need no
	// restart, MCP config lives under mcpServers and needs a
	// restart (cached at first use, no hot reload), MCP tools
	// are <server>_<tool>, and there is no OAuth and no timeout
	// field to invent.
	body := string(raw)
	for _, want := range []string{
		"/skill install",
		"mcpServers",
		"Reinicia gopencode",
		"hace falta reiniciar",
		"<servidor>_<herramienta>",
		"no hay campo `timeout`",
		"no hay OAuth",
		"TIENE que coincidir",
		"settings.json",
		"/start-mcp",
		"/stop-mcp",
		"mcpServer",
		"mcpserver.json",
		"Regenerate PIN",
		"Ctrl+R",
		"No toma argumentos",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("gopencode-wiki SKILL.md does not state %q", want)
		}
	}
	if strings.Contains(body, "--rotate-token") {
		t.Error("gopencode-wiki SKILL.md still teaches the retired --rotate-token flag")
	}
	// And it is in the catalog and in /skills, as a global skill.
	if catalog := skillCatalogText(t.TempDir()); !strings.Contains(catalog, "- gopencode-wiki:") {
		t.Errorf("skillCatalogText after seed = %q, want the gopencode-wiki line", catalog)
	}
	if list := skillsListText(t.TempDir()); !strings.Contains(list, "- gopencode-wiki [global (") {
		t.Errorf("skillsListText after seed = %q, want the gopencode-wiki line as a global skill", list)
	}
}
