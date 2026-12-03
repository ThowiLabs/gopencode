// Tests for AGENTS.md / CLAUDE.md discovery and injection
// (instructions.go). Discovery walks real temp directories; the
// global files are isolated per test with t.Setenv(HOME) (the
// global file lives in HOME/.gopencode) and a throwaway
// t.Setenv(XDG_CONFIG_HOME), which os.UserHomeDir honours on
// Linux.
package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolateInstructionsHome points HOME at an empty temp dir
// (and XDG_CONFIG_HOME at a separate throwaway one), so no
// real ~/.gopencode/AGENTS.md or ~/.claude/CLAUDE.md on this
// machine leaks into a test. It returns the home dir and the
// gopencode config dir (HOME/.gopencode).
// Workdirs in these tests MUST live under the isolated HOME:
// the ancestor walk stops inclusively at $HOME, and the real
// $HOME on this machine has its own AGENTS.md. (t.TempDir()
// alone is not enough: it lands wherever the test binary's
// TMPDIR points, which may be under the real $HOME.)
// mkWork creates dir(s) under home and returns the path.
func isolateInstructionsHome(t *testing.T) (home, cfg string) {
	t.Helper()
	home = t.TempDir()
	cfg = filepath.Join(home, ".gopencode")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	configDirFallback = ""
	return home, cfg
}

func mkWork(t *testing.T, home string, elems ...string) string {
	t.Helper()
	dir := filepath.Join(append([]string{home}, elems...)...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverWorkdirFile(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	writeFile(t, filepath.Join(work, "AGENTS.md"), "# Project rules\nAlways use tabs.\n")
	files := discoverInstructionFiles(work)
	if len(files) != 1 {
		t.Fatalf("discovered %d files, want 1", len(files))
	}
	if files[0].Path != filepath.Join(work, "AGENTS.md") {
		t.Errorf("path = %q", files[0].Path)
	}
	if files[0].Content != "# Project rules\nAlways use tabs.\n" {
		t.Errorf("content = %q", files[0].Content)
	}
}

func TestDiscoverParentFile(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	root := mkWork(t, home, "root")
	work := mkWork(t, home, "root", "a", "b")
	writeFile(t, filepath.Join(root, "AGENTS.md"), "root rules\n")
	files := discoverInstructionFiles(work)
	if len(files) != 1 || files[0].Path != filepath.Join(root, "AGENTS.md") {
		t.Fatalf("discovered = %v, want only the root AGENTS.md", files)
	}
}

func TestDiscoverNone(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "empty")
	if files := discoverInstructionFiles(work); len(files) != 0 {
		t.Errorf("discovered = %v, want none", files)
	}
	if block := instructionsBlock(work); block != "" {
		t.Errorf("instructionsBlock = %q, want empty", block)
	}
}

func TestDiscoverAgentsBeatsClaudeSameDir(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	writeFile(t, filepath.Join(work, "AGENTS.md"), "agents\n")
	writeFile(t, filepath.Join(work, "CLAUDE.md"), "claude\n")
	files := discoverInstructionFiles(work)
	if len(files) != 1 || !strings.HasSuffix(files[0].Path, "AGENTS.md") {
		t.Fatalf("discovered = %v, want only AGENTS.md", files)
	}
}

func TestDiscoverClaudeFallback(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	writeFile(t, filepath.Join(work, "CLAUDE.md"), "claude rules\n")
	files := discoverInstructionFiles(work)
	if len(files) != 1 || !strings.HasSuffix(files[0].Path, "CLAUDE.md") {
		t.Fatalf("discovered = %v, want only CLAUDE.md", files)
	}
}

func TestDiscoverNearestFirstAcrossDirs(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	root := mkWork(t, home, "root")
	work := mkWork(t, home, "root", "sub")
	// Near dir has only CLAUDE.md, far dir has AGENTS.md: both
	// apply (one file per directory), nearest first.
	writeFile(t, filepath.Join(work, "CLAUDE.md"), "near\n")
	writeFile(t, filepath.Join(root, "AGENTS.md"), "far\n")
	files := discoverInstructionFiles(work)
	if len(files) != 2 {
		t.Fatalf("discovered %d files, want 2: %v", len(files), files)
	}
	if files[0].Path != filepath.Join(work, "CLAUDE.md") || files[1].Path != filepath.Join(root, "AGENTS.md") {
		t.Errorf("order = %v, want nearest first", files)
	}
}

func TestDiscoverGlobalFirst(t *testing.T) {
	home, cfg := isolateInstructionsHome(t)
	writeFile(t, filepath.Join(cfg, "AGENTS.md"), "global rules\n")
	work := filepath.Join(home, "proj")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(work, "AGENTS.md"), "project rules\n")
	files := discoverInstructionFiles(work)
	if len(files) != 2 {
		t.Fatalf("discovered %d files, want 2: %v", len(files), files)
	}
	if files[0].Path != filepath.Join(cfg, "AGENTS.md") {
		t.Errorf("first = %q, want the global file first", files[0].Path)
	}
	if files[1].Path != filepath.Join(work, "AGENTS.md") {
		t.Errorf("second = %q, want the project file", files[1].Path)
	}
}

func TestDiscoverGlobalClaudeFallback(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	writeFile(t, filepath.Join(home, ".claude", "CLAUDE.md"), "global claude\n")
	files := discoverInstructionFiles(mkWork(t, home, "proj"))
	if len(files) != 1 || !strings.HasSuffix(files[0].Path, filepath.Join(".claude", "CLAUDE.md")) {
		t.Fatalf("discovered = %v, want only ~/.claude/CLAUDE.md", files)
	}
}

func TestDiscoverGlobalAgentsBeatsGlobalClaude(t *testing.T) {
	home, cfg := isolateInstructionsHome(t)
	writeFile(t, filepath.Join(cfg, "AGENTS.md"), "global agents\n")
	writeFile(t, filepath.Join(home, ".claude", "CLAUDE.md"), "global claude\n")
	files := discoverInstructionFiles(mkWork(t, home, "proj"))
	if len(files) != 1 || !strings.HasSuffix(files[0].Path, filepath.Join("gopencode", "AGENTS.md")) {
		t.Fatalf("discovered = %v, want only the global AGENTS.md", files)
	}
}

func TestDiscoverOversizedSkipped(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	// One byte over opencode's 512 KiB cap: skipped, never
	// truncated into the prompt.
	writeFile(t, filepath.Join(work, "AGENTS.md"), strings.Repeat("x", maxInstructionBytes+1))
	if files := discoverInstructionFiles(work); len(files) != 0 {
		t.Errorf("discovered = %v, want none (oversized)", files)
	}
}

func TestRenderInstructionsFormat(t *testing.T) {
	got := renderInstructions([]instructionFile{
		{Path: "/proj/AGENTS.md", Content: "Use tabs."},
		{Path: "/home/u/.gopencode/AGENTS.md", Content: "Be brief."},
	})
	// Opencode's render(), verbatim: "Instructions from: <path>"
	// per file, blocks joined with a blank line.
	want := "Instructions from: /proj/AGENTS.md\nUse tabs.\n\nInstructions from: /home/u/.gopencode/AGENTS.md\nBe brief."
	if got != want {
		t.Errorf("render =\n%q\nwant\n%q", got, want)
	}
	if got := renderInstructions(nil); got != "" {
		t.Errorf("render(nil) = %q, want empty", got)
	}
}

func TestInjectInstructions(t *testing.T) {
	prompt := "You are an agent."
	files := []instructionFile{{Path: "/proj/AGENTS.md", Content: "Use tabs."}}
	got := injectInstructions(prompt, files)
	want := prompt + "\n\nInstructions from: /proj/AGENTS.md\nUse tabs."
	if got != want {
		t.Errorf("inject =\n%q\nwant\n%q", got, want)
	}
	// Nothing discovered: the prompt is returned unchanged.
	if got := injectInstructions(prompt, nil); got != prompt {
		t.Errorf("inject with no files changed the prompt: %q", got)
	}
}

func TestSystemPromptWithInstructions(t *testing.T) {
	home, _ := isolateInstructionsHome(t)
	work := mkWork(t, home, "proj")
	writeFile(t, filepath.Join(work, "AGENTS.md"), "Use tabs.\n")
	got := systemPromptWithInstructions("base prompt", work)
	want := "base prompt\n\nInstructions from: " + filepath.Join(work, "AGENTS.md") + "\nUse tabs.\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := systemPromptWithInstructions("base prompt", mkWork(t, home, "empty")); got != "base prompt" {
		t.Errorf("empty workdir changed the prompt: %q", got)
	}
}
