// Install, remove and purge gopencode from the CLI, before the
// TUI starts. The flags print their result and exit; they need
// no model, key or network.
//
// Locations, no admin:
//   - Windows: %LOCALAPPDATA%\Programs\gopencode\gopencode.exe,
//     with that dir added to the USER Path (HKCU\Environment).
//   - Linux/macOS: ~/.local/bin/gopencode. The installer never
//     edits a shell profile silently: when ~/.local/bin is not
//     on PATH it prints the exact line to add instead.
//   - Termux (Android): $PREFIX/bin/gopencode when PREFIX is set
//     and $PREFIX/bin exists — already on PATH there, unlike
//     ~/.local/bin. Without a usable PREFIX it falls back to
//     the Linux location above.
//
// The app data dir is the canonical config dir, ~/.gopencode
// (see internal/tui/configdir.go) — the same dir the TUI uses.
//
// Windows gotcha: a running .exe cannot overwrite or delete
// itself. --install copes by refusing to copy a binary onto
// itself (when the running binary already IS the installed
// one, it is already installed — there is nothing to copy).
// --remove copes by spawning a detached cmd.exe that deletes
// the binary one second after this process exits, and reports
// that instead of pretending the file is already gone.
package install

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ThowiLabs/gopencode/internal/tui"
)

// DataDir is the app data dir (settings, sessions, skills,
// keys): the canonical ~/.gopencode. "" when it cannot be
// determined (no home dir).
func DataDir() string {
	return tui.ConfigDir()
}

// binaryNameFor is the installed file name for a GOOS value.
func binaryNameFor(goos string) string {
	if goos == "windows" {
		return "gopencode.exe"
	}
	return "gopencode"
}

// installDirFor is the install directory for a GOOS value:
// %LOCALAPPDATA%\Programs\gopencode on Windows, $PREFIX/bin
// on Termux (prefix set), ~/.local/bin on anything else.
// Pure, so the per-OS resolution is unit-testable on any
// platform.
func installDirFor(goos, home, localAppData, prefix string) string {
	if goos == "windows" {
		return filepath.Join(localAppData, "Programs", "gopencode")
	}
	if prefix != "" {
		return filepath.Join(prefix, "bin")
	}
	return filepath.Join(home, ".local", "bin")
}

// termuxPrefix is $PREFIX when it names a usable Termux
// prefix (set, with an existing bin dir), "" otherwise — a
// stray PREFIX without a bin dir falls back to ~/.local/bin
// instead of installing somewhere unexpected.
func termuxPrefix() string {
	prefix := os.Getenv("PREFIX")
	if prefix == "" {
		return ""
	}
	if info, err := os.Stat(filepath.Join(prefix, "bin")); err != nil || !info.IsDir() {
		return ""
	}
	return prefix
}

// InstallDir is the directory the binary is installed into on
// this OS.
func InstallDir() string {
	return installDirFor(runtime.GOOS, homeDir(), localAppDataDir(), termuxPrefix())
}

// BinaryPath is the full path of the installed binary.
func BinaryPath() string {
	return filepath.Join(InstallDir(), binaryNameFor(runtime.GOOS))
}

// homeDir is os.UserHomeDir, "" when undetermined.
func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// localAppDataDir is %LOCALAPPDATA% on Windows, "" elsewhere.
func localAppDataDir() string {
	return os.Getenv("LOCALAPPDATA")
}

// samePath reports whether two paths name the same file:
// absolute, cleaned, symlinks resolved where possible.
func samePath(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return a == b
	}
	if ra, err := filepath.EvalSymlinks(absA); err == nil {
		absA = ra
	}
	if rb, err := filepath.EvalSymlinks(absB); err == nil {
		absB = rb
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(absA, absB)
	}
	return absA == absB
}

// copyBinary copies src to dst atomically enough for an
// install: via a temp file in the same dir, then renamed over
// dst (so a failed copy never leaves a half-written binary).
// The result is executable (0755 on Unix).
func copyBinary(src, dst string) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	in, err := os.Open(src)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := io.Copy(tmp, in); err != nil {
		_ = in.Close()
		_ = tmp.Close()
		return err
	}
	_ = in.Close()
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("cannot replace %s (is another gopencode running from the install location? close it and retry): %w", dst, err)
	}
	return nil
}

// confirm reads one line from in and reports whether the user
// said yes. Anything else — "n", empty input, EOF — is NO.
func confirm(in io.Reader, out io.Writer, prompt string) bool {
	fmt.Fprintf(out, "%s [y/N] ", prompt)
	line, _ := bufio.NewReader(in).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

// deleteDataDir removes the app data dir (settings, sessions,
// skills, keys) when it exists. A missing dir is not an error.
func deleteDataDir(out io.Writer) error {
	dir := DataDir()
	if dir == "" {
		return fmt.Errorf("cannot determine the app data dir (no home directory)")
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		fmt.Fprintf(out, "No app data dir found at %s (nothing to delete).\n", dir)
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	fmt.Fprintf(out, "Deleted app data dir %s.\n", dir)
	return nil
}

// Install copies the running binary to the install location
// and makes it runnable from anywhere (PATH). Installing over
// an existing install replaces the binary; installing when the
// running binary already IS the installed one is a no-op — a
// running .exe cannot overwrite itself on Windows.
func Install(in io.Reader, out io.Writer) error {
	_ = in // Install never asks anything.
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot find the running binary: %w", err)
	}
	target := BinaryPath()
	if target == "" {
		return fmt.Errorf("cannot determine the install location (no home directory)")
	}
	if samePath(self, target) {
		fmt.Fprintf(out, "gopencode is already installed at %s (this binary).\n", target)
		return nil
	}
	dir := InstallDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(target); err == nil {
		fmt.Fprintf(out, "Replacing existing install at %s.\n", target)
	}
	if err := copyBinary(self, target); err != nil {
		return err
	}
	fmt.Fprintf(out, "Installed gopencode to %s.\n", target)
	return ensureOnPath(out)
}

// Remove removes the installed binary and its PATH entry. When
// purge is false it then asks whether to delete the app data
// dir (default NO); when purge is true the data dir is deleted
// without asking. When no install is found it says so and
// exits cleanly.
func Remove(in io.Reader, out io.Writer, purge bool) error {
	target := BinaryPath()
	if target == "" {
		return fmt.Errorf("cannot determine the install location (no home directory)")
	}
	if _, err := os.Stat(target); os.IsNotExist(err) {
		fmt.Fprintf(out, "gopencode is not installed (%s not found).\n", target)
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot find the running binary: %w", err)
	}
	if err := removeFromPath(out); err != nil {
		return err
	}
	if samePath(self, target) {
		// The running binary cannot delete itself (Windows).
		// removeSelf schedules the delete after this process
		// exits; on Unix it just removes the file.
		if err := removeSelf(target, out); err != nil {
			return err
		}
	} else {
		if err := os.Remove(target); err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed %s.\n", target)
	}
	if purge {
		return deleteDataDir(out)
	}
	if confirm(in, out, fmt.Sprintf("Delete the app data dir %s (settings, sessions, skills, keys — keys will be lost)?", DataDir())) {
		return deleteDataDir(out)
	}
	fmt.Fprintf(out, "Kept app data dir %s.\n", DataDir())
	return nil
}

// PurgeData deletes only the app data dir, without
// uninstalling. It asks for confirmation first (default NO).
func PurgeData(in io.Reader, out io.Writer) error {
	dir := DataDir()
	if dir == "" {
		return fmt.Errorf("cannot determine the app data dir (no home directory)")
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		fmt.Fprintf(out, "No app data dir found at %s (nothing to delete).\n", dir)
		return nil
	}
	if !confirm(in, out, fmt.Sprintf("Delete the app data dir %s (settings, sessions, skills, keys — keys will be lost)?", dir)) {
		fmt.Fprintf(out, "Kept app data dir %s.\n", dir)
		return nil
	}
	return deleteDataDir(out)
}
