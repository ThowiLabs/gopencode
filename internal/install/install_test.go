package install

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// withTempHome runs f with HOME (and USERPROFILE, for the
// Windows path helpers) pointed at a fresh temp dir.
func withTempHome(t *testing.T, f func(home string)) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PREFIX", "")
	f(home)
}

func TestBinaryNameFor(t *testing.T) {
	if got := binaryNameFor("windows"); got != "gopencode.exe" {
		t.Errorf("windows binary name = %q", got)
	}
	if got := binaryNameFor("linux"); got != "gopencode" {
		t.Errorf("linux binary name = %q", got)
	}
	if got := binaryNameFor("darwin"); got != "gopencode" {
		t.Errorf("darwin binary name = %q", got)
	}
}

func TestInstallDirFor(t *testing.T) {
	if got := installDirFor("linux", "/home/cuatro", "", ""); got != "/home/cuatro/.local/bin" {
		t.Errorf("linux install dir = %q", got)
	}
	if got := installDirFor("darwin", "/Users/cuatro", "", ""); got != "/Users/cuatro/.local/bin" {
		t.Errorf("darwin install dir = %q", got)
	}
	if got := installDirFor("android", "/data/data/com.termux/files/home", "", "/data/data/com.termux/files/usr"); got != "/data/data/com.termux/files/usr/bin" {
		t.Errorf("termux install dir = %q", got)
	}
	wantWin := filepath.Join(`C:\Users\cuatro\AppData\Local`, "Programs", "gopencode")
	if got := installDirFor("windows", "", `C:\Users\cuatro\AppData\Local`, `C:\msys64\usr`); got != wantWin {
		t.Errorf("windows install dir = %q, want %q (PREFIX must be ignored)", got, wantWin)
	}
}

func TestDataDirIsDotGopencode(t *testing.T) {
	withTempHome(t, func(home string) {
		if got := DataDir(); got != filepath.Join(home, ".gopencode") {
			t.Errorf("DataDir = %q, want %s/.gopencode", got, home)
		}
	})
}

func TestPurgeDataAsksAndDefaultsNo(t *testing.T) {
	withTempHome(t, func(home string) {
		data := filepath.Join(home, ".gopencode")
		mustWrite := func(name, content string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(filepath.Join(data, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		mustWrite("settings.json", "{}")
		mustWrite("modulekeys.json", "{}")
		mustWrite("skills/x/SKILL.md", "# x")

		var out strings.Builder
		// EOF (no answer): default NO, data kept.
		if err := PurgeData(strings.NewReader(""), &out); err != nil {
			t.Fatalf("PurgeData EOF: %v", err)
		}
		if _, err := os.Stat(data); err != nil {
			t.Fatalf("EOF answer deleted the data dir: %v", err)
		}
		// Explicit "n": kept.
		out.Reset()
		if err := PurgeData(strings.NewReader("n\n"), &out); err != nil {
			t.Fatalf("PurgeData n: %v", err)
		}
		if _, err := os.Stat(data); err != nil {
			t.Fatalf(`"n" answer deleted the data dir: %v`, err)
		}
		// "y": deleted.
		out.Reset()
		if err := PurgeData(strings.NewReader("y\n"), &out); err != nil {
			t.Fatalf("PurgeData y: %v", err)
		}
		if _, err := os.Stat(data); !os.IsNotExist(err) {
			t.Fatalf(`"y" answer did not delete the data dir`)
		}
		// Missing dir: clean, no error.
		out.Reset()
		if err := PurgeData(strings.NewReader("y\n"), &out); err != nil {
			t.Fatalf("PurgeData on missing dir: %v", err)
		}
		if !strings.Contains(out.String(), "nothing to delete") {
			t.Errorf("missing-dir output = %q", out.String())
		}
	})
}

// TestInstallRemoveRoundTrip installs the running test binary
// into a temp HOME, runs the installed copy, then removes it.
func TestInstallRemoveRoundTrip(t *testing.T) {
	withTempHome(t, func(home string) {
		// ~/.local/bin must not be on PATH: Install must print
		// the line to add instead of editing a profile.
		t.Setenv("PATH", "/usr/bin:/bin")
		t.Setenv("SHELL", "/bin/bash")

		var out strings.Builder
		if err := Install(strings.NewReader(""), &out); err != nil {
			t.Fatalf("Install: %v", err)
		}
		if !strings.Contains(out.String(), `export PATH="$HOME/.local/bin:$PATH"`) {
			t.Errorf("Install did not print the PATH line:\n%s", out.String())
		}
		target := BinaryPath()
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("installed binary missing at %s: %v", target, err)
		}
		// The installed copy is byte-identical to the running
		// binary and executable (the test binary takes no
		// --version flag, so compare bytes instead of running it).
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		selfBytes, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		gotBytes, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		if string(selfBytes) != string(gotBytes) {
			t.Errorf("installed binary differs from the running binary")
		}
		if info, err := os.Stat(target); err != nil || info.Mode().Perm()&0o111 == 0 {
			t.Errorf("installed binary is not executable: %v", info.Mode())
		}
		// Installing again replaces the binary, no error.
		out.Reset()
		if err := Install(strings.NewReader(""), &out); err != nil {
			t.Fatalf("re-Install: %v", err)
		}
		if !strings.Contains(out.String(), "Replacing existing install") {
			t.Errorf("re-Install output = %q", out.String())
		}
		// Remove, answer "n" to the data question: binary gone,
		// data kept.
		data := DataDir()
		if err := os.MkdirAll(data, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "settings.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := Remove(strings.NewReader("n\n"), &out, false); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("Remove left the binary behind")
		}
		if _, err := os.Stat(filepath.Join(data, "settings.json")); err != nil {
			t.Errorf(`Remove with "n" deleted the data dir: %v`, err)
		}
		// Remove again: nothing installed, clean exit.
		out.Reset()
		if err := Remove(strings.NewReader(""), &out, false); err != nil {
			t.Fatalf("second Remove: %v", err)
		}
		if !strings.Contains(out.String(), "not installed") {
			t.Errorf("second Remove output = %q", out.String())
		}
	})
}

// TestRemovePurgeDeletesDataWithoutAsking: --remove --purge
// deletes binary and data dir with no prompt (stdin empty).
func TestRemovePurgeDeletesDataWithoutAsking(t *testing.T) {
	withTempHome(t, func(home string) {
		t.Setenv("PATH", "/usr/bin:/bin")
		var out strings.Builder
		if err := Install(strings.NewReader(""), &out); err != nil {
			t.Fatalf("Install: %v", err)
		}
		data := DataDir()
		if err := os.MkdirAll(data, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "modulekeys.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := Remove(strings.NewReader(""), &out, true); err != nil {
			t.Fatalf("Remove purge: %v", err)
		}
		if _, err := os.Stat(BinaryPath()); !os.IsNotExist(err) {
			t.Errorf("Remove --purge left the binary behind")
		}
		if _, err := os.Stat(data); !os.IsNotExist(err) {
			t.Errorf("Remove --purge left the data dir behind")
		}
	})
}

// TestRemoveRemovesPrintedPathLine: when a shell profile holds
// the exact PATH line the installer prints, Remove takes it
// out and leaves the rest of the file alone.
func TestRemoveRemovesPrintedPathLine(t *testing.T) {
	withTempHome(t, func(home string) {
		t.Setenv("PATH", "/usr/bin:/bin")
		profile := filepath.Join(home, ".bashrc")
		original := "# my stuff\nexport PATH=\"$HOME/.local/bin:$PATH\"\nexport EDITOR=vim\n"
		if err := os.WriteFile(profile, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := Install(strings.NewReader(""), &out); err != nil {
			t.Fatalf("Install: %v", err)
		}
		out.Reset()
		if err := Remove(strings.NewReader("n\n"), &out, false); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		data, err := os.ReadFile(profile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), ".local/bin") {
			t.Errorf(".bashrc still holds the PATH line:\n%s", data)
		}
		if !strings.Contains(string(data), "export EDITOR=vim") {
			t.Errorf(".bashrc lost other lines:\n%s", data)
		}
	})
}

// TestInstallRemoveTermuxPrefix: with PREFIX set and $PREFIX/bin
// present (Termux), Install lands in $PREFIX/bin — already on
// PATH there, so no PATH line is printed — and Remove takes it
// back out of the same place. A PREFIX without a bin dir falls
// back to ~/.local/bin.
func TestInstallRemoveTermuxPrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PREFIX install rule is unix-only")
	}
	withTempHome(t, func(home string) {
		prefix := t.TempDir()
		binDir := filepath.Join(prefix, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PREFIX", prefix)
		t.Setenv("PATH", binDir+":/usr/bin:/bin")

		if got, want := BinaryPath(), filepath.Join(binDir, "gopencode"); got != want {
			t.Fatalf("BinaryPath = %q, want %q", got, want)
		}
		var out strings.Builder
		if err := Install(strings.NewReader(""), &out); err != nil {
			t.Fatalf("Install: %v", err)
		}
		if !strings.Contains(out.String(), "already on PATH") {
			t.Errorf("Install did not report $PREFIX/bin on PATH:\n%s", out.String())
		}
		if strings.Contains(out.String(), ".local/bin") {
			t.Errorf("Install printed the ~/.local/bin PATH line on Termux:\n%s", out.String())
		}
		if _, err := os.Stat(filepath.Join(binDir, "gopencode")); err != nil {
			t.Fatalf("installed binary missing in $PREFIX/bin: %v", err)
		}
		out.Reset()
		if err := Remove(strings.NewReader("n\n"), &out, false); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		if _, err := os.Stat(filepath.Join(binDir, "gopencode")); !os.IsNotExist(err) {
			t.Errorf("Remove left the binary in $PREFIX/bin")
		}
		if strings.Contains(out.String(), "PATH line") {
			t.Errorf("Remove printed PATH-line noise on Termux:\n%s", out.String())
		}

		// PREFIX without a bin dir: fall back to ~/.local/bin.
		t.Setenv("PREFIX", t.TempDir())
		if got, want := BinaryPath(), filepath.Join(home, ".local", "bin", "gopencode"); got != want {
			t.Errorf("fallback BinaryPath = %q, want %q", got, want)
		}
	})
}
