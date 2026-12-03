package main

import (
	"flag"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	lipgloss1 "github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/ThowiLabs/gopencode/internal/tui"
	"github.com/ThowiLabs/gopencode/internal/version"
)

const usage = `gopencode - a pure-Go terminal coding agent (stage 1 skeleton)

Usage:
  gopencode            open the TUI in the current directory
  gopencode --help     show this help
  gopencode --version  show the version

In the TUI:
  Type a message and press Enter. /help lists commands,
  /quit or Ctrl+C exits. Stage 1 is visual only: no model
  is called, no tools run, no background server starts.
`

func main() {
	// ocd emits truecolor (38;2) escapes; force the same profile on
	// lipgloss v1 (used by bubbles/textarea) so its colours are not
	// quantised to the 256-colour palette.
	lipgloss1.SetColorProfile(termenv.TrueColor)

	help := flag.Bool("help", false, "show help")
	ver := flag.Bool("version", false, "show version")
	flag.Parse()

	if *help {
		fmt.Print(usage)
		return
	}
	if *ver {
		fmt.Printf("gopencode %s (%s)\n", version.Version, version.OpencodeCompat)
		return
	}
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "gopencode: unexpected argument %q\n\n%s", flag.Arg(0), usage)
		os.Exit(2)
	}

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}

	// Mouse input: WithMouseAllMotion reports clicks, wheel and
	// hover (ocd uses hover to select dialog rows and tab-menu
	// rows; cell motion alone does not report hover). The Mouse
	// setting turns capture on/off at runtime.
	//
	// First-run seed install (claude-skills phase 5): the bundled
	// skills are copied once to ~/.config/gopencode/skills as
	// normal files (a deleted skill is never recreated; see
	// internal/tui/skills_seed.go). Best effort: a failure leaves
	// the TUI starting anyway, but it is no longer silent — the
	// warning below names the on-demand retry, /skill seed.
	if err := tui.EnsureSkillsSeeded(); err != nil {
		fmt.Fprintf(os.Stderr, "gopencode: warning: default skills could not be installed: %v (retry with /skill seed)\n", err)
	}
	//
	// NewWithPersistence opens the session store and rebuilds
	// the tab strip from the persisted sessions; SaveSessions on
	// the final model persists every open tab and closes the
	// store, so it covers every quit path (ctrl+c, /quit, /exit).
	p := tea.NewProgram(tui.NewWithPersistence(cwd, ""), tea.WithAltScreen(), tea.WithMouseAllMotion())
	finalModel, err := p.Run()
	if fm, ok := finalModel.(tui.Model); ok {
		fm.SaveSessions()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopencode: %v\n", err)
		os.Exit(1)
	}
}
