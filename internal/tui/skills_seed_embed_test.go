package tui

// Regression test for the Windows /skill seed failure: the seed
// embed paths were built with filepath.Join, which yields
// backslashes on Windows, and embed.FS only accepts forward
// slashes — WalkDir/ReadFile then failed with "file does not
// exist". On Linux filepath.Join yields forward slashes, so the
// bug is invisible here; this test pins the path construction
// itself: the helpers must return exactly the forward-slash form
// (a form filepath.Join cannot produce on Windows), and that
// form must resolve in the embedded FS.

import (
	"io/fs"
	"strings"
	"testing"
)

func TestSeedEmbedPathsUseForwardSlashes(t *testing.T) {
	for _, id := range seedSkillIDs() {
		p := seedSkillEmbedDir(id)
		if want := "skills_seed/skills/" + id; p != want {
			t.Errorf("seedSkillEmbedDir(%q) = %q, want %q", id, p, want)
		}
		if strings.Contains(p, "\\") {
			t.Errorf("seedSkillEmbedDir(%q) = %q, contains a backslash", id, p)
		}
		if _, err := fs.ReadFile(skillsSeedFS, p+"/SKILL.md"); err != nil {
			t.Errorf("seed skill %q not readable at %q: %v", id, p, err)
		}
	}
	for _, name := range seedCommandNames() {
		p := seedCommandEmbedPath(name)
		if want := "skills_seed/commands/" + name + ".toml"; p != want {
			t.Errorf("seedCommandEmbedPath(%q) = %q, want %q", name, p, want)
		}
		if strings.Contains(p, "\\") {
			t.Errorf("seedCommandEmbedPath(%q) = %q, contains a backslash", name, p)
		}
		if _, err := fs.ReadFile(skillsSeedFS, p); err != nil {
			t.Errorf("seed command %q not readable at %q: %v", name, p, err)
		}
	}
}
