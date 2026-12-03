// Demo test for the instructions + title piece: it prints the
// discovered instruction block and a generated title, so the
// wiring can be eyeballed end to end. Run it with -v:
//
//	go test ./internal/tui/ -run TestDemoInstructionsAndTitle -v
//
// It uses only temp dirs and the fake chat server from
// agent_test.go — no real provider, no API key, no network.
package tui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func TestDemoInstructionsAndTitle(t *testing.T) {
	home, cfg := isolateInstructionsHome(t)
	// Global file (first in the block) + two project files:
	// the workdir's AGENTS.md and its parent's CLAUDE.md.
	writeFile(t, filepath.Join(cfg, "gopencode", "AGENTS.md"), "Always answer in Spanish.\n")
	work := mkWork(t, home, "proj", "sub")
	writeFile(t, filepath.Join(work, "AGENTS.md"), "# Demo project\nUse tabs, never spaces.\n")
	writeFile(t, filepath.Join(home, "proj", "CLAUDE.md"), "Prefer short functions.\n")

	files := discoverInstructionFiles(work)
	t.Logf("discovered %d instruction files:", len(files))
	for _, f := range files {
		t.Logf("  - %s", f.Path)
	}
	block := renderInstructions(files)
	t.Logf("instruction block to inject into the system prompt:\n%s", block)
	if len(files) != 3 {
		t.Fatalf("discovered %d files, want 3 (global + workdir + parent)", len(files))
	}
	if !strings.HasPrefix(block, "Instructions from: ") {
		t.Fatalf("block does not start with opencode's render prefix:\n%s", block)
	}

	// Title: the fake server answers the title request.
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Pretty HTML page"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	title, err := generateSessionTitle(context.Background(), client, "test-model", "Create a pretty HTML page", "", nil)
	if err != nil {
		t.Fatalf("generateSessionTitle: %v", err)
	}
	t.Logf("generated title for \"Create a pretty HTML page\": %q", title)
	if title != "Pretty HTML page" {
		t.Fatalf("title = %q, want %q", title, "Pretty HTML page")
	}

	// And a renamed session keeps its own title.
	s := newSession("s1", "test-model", "build")
	s.title = "My project"
	s.customTitle = true
	if applyGeneratedTitle(&s, title) || s.title != "My project" {
		t.Fatalf("custom title overwritten: %q", s.title)
	}
	t.Logf("renamed session keeps its custom title: %q", s.title)
}
