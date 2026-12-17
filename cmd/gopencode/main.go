package main

import (
	"flag"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	lipgloss1 "github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/ThowiLabs/gopencode/internal/install"
	"github.com/ThowiLabs/gopencode/internal/tui"
	"github.com/ThowiLabs/gopencode/internal/version"
)

const usage = `gopencode - a pure-Go terminal coding agent (stage 1 skeleton)

Usage:
  gopencode            open the TUI in the current directory
  gopencode --help     show this help
  gopencode --version  show the version
  gopencode run [flags] "task"
                       run one agent turn without the TUI, then exit
  gopencode providers add [flags]
                       add a custom provider to providers.json, then exit
  gopencode providers list
                       print the configured providers and their models, then exit
  gopencode --install  install gopencode so it runs from anywhere, then exit
  gopencode --remove   uninstall gopencode, then exit (asks about app data)
  gopencode --remove --purge
                       uninstall and delete the app data dir, without asking
  gopencode --purge-data
                       delete only the app data dir (~/.gopencode), then exit

Flags for the TUI launch (this process only, never saved):
  --model provider/model   model to start with (default: selected model)
  --provider id            provider to start with (its first model)
  --base-url url           base URL of a configured provider to start with
  The same selection reads from the environment when no flag is
  given: GOPCODE_MODEL, GOPCODE_PROVIDER, GOPCODE_BASE_URL.
  Flag beats env var beats the saved selection. A base URL must
  match a configured provider; an unknown model, provider or
  base URL exits 2 with the list of what is configured.

Install locations (no admin): Windows
%LOCALAPPDATA%\Programs\gopencode\gopencode.exe (added to the
user Path); Linux/macOS ~/.local/bin/gopencode (the installer
prints the PATH line to add when that dir is not on PATH).

The app data dir holds settings, sessions, skills and keys:
deleting it loses the keys. --remove asks first (default no);
--purge and --purge-data delete it as ordered.

In the TUI:
  Type a message and press Enter. /help lists commands,
  /quit or Ctrl+C exits. Stage 1 is visual only: no model
  is called, no tools run, no background server starts.

Headless (gopencode run --help for the full help):
  gopencode run "task" runs one agent turn without the TUI
  and exits 0 on a final answer, 1 on failure/timeout, 2 on
  a usage error. --format json prints one JSON object per
  line, ending with a result event. It needs permissionsMode
  "full access" (no one can answer a prompt without a
  terminal).
`

// runInstallFlags dispatches the --install / --remove /
// --purge-data flags. --purge only makes sense with --remove
// (use --purge-data to delete app data on its own), and
// --install cannot be combined with --remove.
func runInstallFlags(doInstall, doRemove, doPurge, doPurgeData bool) error {
	switch {
	case doInstall && (doRemove || doPurgeData):
		return fmt.Errorf("--install cannot be combined with --remove or --purge-data")
	case doRemove && doPurgeData:
		return fmt.Errorf("--remove cannot be combined with --purge-data")
	case doPurge && !doRemove:
		return fmt.Errorf("--purge only works with --remove (use --purge-data to delete app data on its own)")
	case doInstall:
		return install.Install(os.Stdin, os.Stdout)
	case doRemove:
		return install.Remove(os.Stdin, os.Stdout, doPurge)
	case doPurgeData:
		return install.PurgeData(os.Stdin, os.Stdout)
	default:
		return nil
	}
}

func main() {
	// ocd emits truecolor (38;2) escapes; force the same profile on
	// lipgloss v1 (used by bubbles/textarea) so its colours are not
	// quantised to the 256-colour palette.
	lipgloss1.SetColorProfile(termenv.TrueColor)

	// The `run` subcommand takes its own flags (before or after
	// the task), so it dispatches before the global flag set:
	// the global parser stops at the first non-flag argument
	// and would misread the task as an unexpected argument.
	// `providers` dispatches the same way.
	if len(os.Args) > 1 && os.Args[1] == "run" {
		os.Exit(tui.RunHeadless(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "providers" {
		os.Exit(tui.RunProviders(os.Args[2:], os.Stdout, os.Stderr))
	}

	help := flag.Bool("help", false, "show help")
	ver := flag.Bool("version", false, "show version")
	modelFlag := flag.String("model", "", "model for this launch only (provider/model or bare model id)")
	providerFlag := flag.String("provider", "", "provider for this launch only")
	baseURLFlag := flag.String("base-url", "", "base URL of a configured provider for this launch only")
	doInstall := flag.Bool("install", false, "install gopencode so it runs from anywhere, then exit")
	doRemove := flag.Bool("remove", false, "uninstall gopencode, then exit")
	doPurge := flag.Bool("purge", false, "with --remove: delete the app data dir too, without asking")
	doPurgeData := flag.Bool("purge-data", false, "delete only the app data dir, then exit")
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
	// Install/remove flags print their result and exit before
	// the TUI starts; they need no model, key or network.
	if *doInstall || *doRemove || *doPurge || *doPurgeData {
		if err := runInstallFlags(*doInstall, *doRemove, *doPurge, *doPurgeData); err != nil {
			fmt.Fprintf(os.Stderr, "gopencode: %v\n", err)
			os.Exit(1)
		}
		return
	}

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}

	// Config dir migration: the canonical location is now
	// ~/.gopencode (like Claude Code's ~/.claude); an install
	// that still lives in the old %APPDATA%\gopencode /
	// ~/.config/gopencode is copied over once, and the old dir
	// is left in place. This runs before the skill seed and
	// before the TUI starts, so everything below reads the new
	// location. A failed migration is not silent: the app keeps
	// using the old location for this run and warns here, in
	// the same style as the skill-seed warning below.
	if err := tui.EnsureConfigDirMigrated(); err != nil {
		fmt.Fprintf(os.Stderr, "gopencode: warning: config could not be migrated to ~/.gopencode: %v (using the old location)\\n", err)
	}
	// Mouse input: WithMouseAllMotion reports clicks, wheel and
	// hover (ocd uses hover to select dialog rows and tab-menu
	// rows; cell motion alone does not report hover). The Mouse
	// setting turns capture on/off at runtime.
	//
	// First-run seed install (claude-skills phase 5): the bundled
	// skills are copied once to ~/.gopencode/skills as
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
	//
	// A flag/env model override (this process only, never
	// saved) applies to the active session before the TUI
	// starts: an unknown model, provider or base URL exits 2
	// with the list of what is configured, before any window
	// opens.
	m := tui.NewWithPersistence(cwd, "")
	if err := m.ProvidersLoadError(); err != nil {
		fmt.Fprintf(os.Stderr, "gopencode: warning: %v (provider skipped)\n", err)
	}
	if err := m.ApplyStartupModelOverride(tui.MergeModelOverride(
		tui.ModelOverride{Model: *modelFlag, Provider: *providerFlag, BaseURL: *baseURLFlag},
		tui.OverrideFromEnv())); err != nil {
		fmt.Fprintf(os.Stderr, "gopencode: %v\n\n%s\n", err, m.ProvidersList())
		os.Exit(2)
	}
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseAllMotion())
	finalModel, err := p.Run()
	if fm, ok := finalModel.(tui.Model); ok {
		// Stop server modules (and their remote tasks) on every
		// quit path, then persist the open tabs.
		fm.CloseModules()
		fm.SaveSessions()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopencode: %v\n", err)
		os.Exit(1)
	}
}
