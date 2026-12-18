//go:build !windows

package install

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// unixPathLine is the exact line to add to a POSIX shell
// profile so ~/.local/bin is on PATH.
const unixPathLine = `export PATH="$HOME/.local/bin:$PATH"`

// fishPathLine is the equivalent for fish.
const fishPathLine = "fish_add_path $HOME/.local/bin"

// unixProfileFiles are the user shell profiles the installer
// may have to touch (only to remove a line it printed; the
// installer never adds a line itself).
func unixProfileFiles(home string) []string {
	return []string{
		filepath.Join(home, ".bashrc"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".profile"),
		filepath.Join(home, ".config", "fish", "config.fish"),
	}
}

// unixProfileFor picks the profile file and the PATH line for
// the user's shell: ~/.zshrc for zsh, the fish config for fish,
// ~/.bashrc for bash, ~/.profile otherwise.
func unixProfileFor(home, shell string) (profile, line string) {
	switch filepath.Base(shell) {
	case "zsh":
		return filepath.Join(home, ".zshrc"), unixPathLine
	case "fish":
		return filepath.Join(home, ".config", "fish", "config.fish"), fishPathLine
	case "bash":
		return filepath.Join(home, ".bashrc"), unixPathLine
	default:
		return filepath.Join(home, ".profile"), unixPathLine
	}
}

// dirOnPath reports whether dir is on PATH.
func dirOnPath(dir string) bool {
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if entry == dir {
			return true
		}
	}
	return false
}

// ensureOnPath makes the install dir runnable from anywhere.
// On Unix the installer never edits a shell profile silently:
// when ~/.local/bin is already on PATH there is nothing to do,
// otherwise it prints the exact line to add and where.
func ensureOnPath(out io.Writer) error {
	dir := InstallDir()
	if dirOnPath(dir) {
		fmt.Fprintf(out, "%s is already on PATH.\n", dir)
		return nil
	}
	if prefix := os.Getenv("PREFIX"); prefix != "" && dir == filepath.Join(prefix, "bin") {
		// Termux: $PREFIX/bin is on PATH in a normal Termux
		// shell; this shell just lacks it. The ~/.local/bin
		// line below would be the wrong instruction here.
		fmt.Fprintf(out, "%s is not on PATH. Add this line to your shell profile:\n  export PATH=\"%s:$PATH\"\nThen restart your shell.\n", dir, dir)
		return nil
	}
	profile, line := unixProfileFor(homeDir(), os.Getenv("SHELL"))
	fmt.Fprintf(out, "%s is not on PATH. Add this line to %s:\n  %s\nThen restart your shell (or run: source %s).\n", dir, profile, line, profile)
	return nil
}

// removeFromPath removes the PATH line the installer prints
// from the user's shell profiles, when present. The installer
// never adds that line itself, so usually there is nothing to
// remove; the profiles are only edited when they hold the exact
// line, and the edit is reported.
func removeFromPath(out io.Writer) error {
	if prefix := os.Getenv("PREFIX"); prefix != "" && InstallDir() == filepath.Join(prefix, "bin") {
		return nil // Termux: no PATH line was ever printed or added.
	}
	home := homeDir()
	removed := []string{}
	for _, profile := range unixProfileFiles(home) {
		data, err := os.ReadFile(profile)
		if err != nil {
			continue // missing profile: nothing to do
		}
		lines := strings.Split(string(data), "\n")
		kept := lines[:0]
		changed := false
		for _, line := range lines {
			if strings.TrimSpace(line) == unixPathLine || strings.TrimSpace(line) == fishPathLine {
				changed = true
				continue
			}
			kept = append(kept, line)
		}
		if !changed {
			continue
		}
		if err := os.WriteFile(profile, []byte(strings.Join(kept, "\n")), 0o644); err != nil {
			return err
		}
		removed = append(removed, profile)
	}
	if len(removed) > 0 {
		fmt.Fprintf(out, "Removed the PATH line from %s.\n", strings.Join(removed, ", "))
	} else {
		fmt.Fprintf(out, "No PATH line added by the installer found in shell profiles (nothing to remove).\n")
	}
	return nil
}

// removeSelf deletes the installed binary. On Unix unlinking
// a running binary is allowed, so this just removes it.
func removeSelf(target string, out io.Writer) error {
	if err := os.Remove(target); err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed %s.\n", target)
	return nil
}
