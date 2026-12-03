package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestCreditsInSlashCommands(t *testing.T) {
	found := false
	for _, c := range slashCommands {
		if c.name == "credits" {
			found = true
			if c.desc != "Show credits" {
				t.Errorf("credits desc = %q, want %q", c.desc, "Show credits")
			}
		}
	}
	if !found {
		t.Fatal("slashCommands has no /credits entry")
	}
	if got := len(slashCommands); got != 50 {
		t.Errorf("slashCommands has %d entries, want 50", got)
	}
}

func TestCreditsDialog(t *testing.T) {
	m := New("/tmp/gopencode-work")
	// runAction opens the dialog, like the palette actions do.
	m.runAction("credits")
	if m.dialog.kind != dialogCredits {
		t.Fatalf("dialog kind = %v after runAction(\"credits\"), want dialogCredits", m.dialog.kind)
	}
	view := render120x32(t, m)
	for _, want := range []string{
		"Credits",
		"gopencode is a pure Go rewrite of opencode",
		"single static binary",
		"Original project: opencode",
		"github.com/anomalyco/opencode",
		"gopencode author: ThowiLabs",
		"github.com/ThowiLabs",
	} {
		if !strings.Contains(stripANSI(view), want) {
			t.Errorf("credits dialog must show %q", want)
		}
	}
	// Esc closes it.
	m = press(t, m, tea.KeyEsc)
	if m.dialog.kind != dialogNone {
		t.Error("credits dialog must close on esc")
	}
}

func TestCreditsSlashCommand(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/credits")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	viewHas(t, view, "Credits", "opencode", "ThowiLabs")
	// Enter closes it (no selectable rows).
	m = press(t, m, tea.KeyEnter)
	view = render120x32(t, m)
	if strings.Contains(view, "github.com/ThowiLabs") {
		t.Error("credits dialog must close on enter")
	}
}
