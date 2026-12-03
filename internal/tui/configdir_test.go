package tui

// Tests for the config dir move: the canonical location is now
// ~/.gopencode (configdir.go), with a one-time migration from the
// old os.UserConfigDir()/gopencode location.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolateConfigDir points HOME at a fresh temp dir (so
// configDir() lands in <tmp>/.gopencode) and XDG_CONFIG_HOME at
// a separate fresh temp dir (so the legacy location is empty and
// distinct), clears any migration fallback left by another
// test, and returns the new config dir. Use it wherever a test
// used to point XDG_CONFIG_HOME at a temp dir to isolate the
// config: the config no longer lives under XDG_CONFIG_HOME.
func isolateConfigDir(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	configDirFallback = ""
	return filepath.Join(home, ".gopencode")
}

// migrationHome sets up a fake HOME and a fake XDG config home
// and returns both: home first, xdg second. The new config dir
// is home/.gopencode, the legacy one xdg/gopencode.
func migrationHome(t *testing.T) (home, xdg string) {
	t.Helper()
	home = t.TempDir()
	xdg = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	configDirFallback = ""
	t.Cleanup(func() { configDirFallback = "" })
	return home, xdg
}

func TestConfigDirIsHomeDotGopencode(t *testing.T) {
	home, _ := migrationHome(t)
	if got := configDir(); got != filepath.Join(home, ".gopencode") {
		t.Errorf("configDir() = %q, want %q", got, filepath.Join(home, ".gopencode"))
	}
}

func TestLegacyConfigDirIsXDG(t *testing.T) {
	_, xdg := migrationHome(t)
	if got := legacyConfigDir(); got != filepath.Join(xdg, "gopencode") {
		t.Errorf("legacyConfigDir() = %q, want %q", got, filepath.Join(xdg, "gopencode"))
	}
}

// TestConfigMigrationCopiesOldInstall: an old-only install
// (settings, model prefs, a skill and a command) is copied to
// the new location, the app then uses the new one, the old dir
// is left in place, and a marker records the migration.
func TestConfigMigrationCopiesOldInstall(t *testing.T) {
	home, xdg := migrationHome(t)
	oldDir := filepath.Join(xdg, "gopencode")
	writeFile(t, filepath.Join(oldDir, "settings.json"), "{\"permissionsMode\": \"full access\"}\n")
	writeFile(t, filepath.Join(oldDir, "model.json"), "{\"selected\": {\"providerID\": \"acme\", \"modelID\": \"acme-1\"}}\n")
	writeFile(t, filepath.Join(oldDir, "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: Demo skill.\n---\n\nDo demo things.\n")
	writeFile(t, filepath.Join(oldDir, "commands", "demo.toml"), "description = \"Demo\"\nprompt = \"Do it.\"\n")

	if err := EnsureConfigDirMigrated(); err != nil {
		t.Fatalf("EnsureConfigDirMigrated() = error: %v", err)
	}
	newDir := filepath.Join(home, ".gopencode")
	if got := configDir(); got != newDir {
		t.Errorf("configDir() after migration = %q, want %q", got, newDir)
	}
	for _, rel := range []string{
		"settings.json",
		"model.json",
		"skills/demo/SKILL.md",
		"commands/demo.toml",
		"migration.json",
	} {
		if _, err := os.Stat(filepath.Join(newDir, rel)); err != nil {
			t.Errorf("%s not in the new config dir: %v", rel, err)
		}
	}
	// The migrated settings are the ones the app reads.
	if got := loadPermissionsMode(); got != permFull {
		t.Errorf("loadPermissionsMode() after migration = %q, want full access", got)
	}
	if prefs := loadModelPrefs(); prefs.Selected == nil || *prefs.Selected != (modelKey{Provider: "acme", Model: "acme-1"}) {
		t.Errorf("loadModelPrefs() after migration = %+v, want the acme selection", prefs.Selected)
	}
	// The migrated skill is discoverable as a global skill.
	if got := findSkill(t.TempDir(), "demo"); got == "" {
		t.Error("migrated skill \"demo\" is not discoverable")
	}
	// The old dir is left in place, untouched.
	if _, err := os.Stat(filepath.Join(oldDir, "settings.json")); err != nil {
		t.Errorf("old settings.json is gone after migration: %v", err)
	}
	// A second call is a no-op (marker): deleting the migrated
	// settings and re-running must not re-copy them.
	if err := os.Remove(filepath.Join(newDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if err := EnsureConfigDirMigrated(); err != nil {
		t.Fatalf("second EnsureConfigDirMigrated() = error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(newDir, "settings.json")); err == nil {
		t.Error("second migration re-copied settings.json, want the marker to stop it")
	}
}

// TestConfigMigrationNewWins: when both locations have content,
// the new one is used and the old one is never copied over it.
func TestConfigMigrationNewWins(t *testing.T) {
	home, xdg := migrationHome(t)
	writeFile(t, filepath.Join(xdg, "gopencode", "settings.json"), "{\"permissionsMode\": \"full access\"}\n")
	writeFile(t, filepath.Join(home, ".gopencode", "settings.json"), "{\"permissionsMode\": \"ask\"}\n")
	if err := EnsureConfigDirMigrated(); err != nil {
		t.Fatalf("EnsureConfigDirMigrated() = error: %v", err)
	}
	if got := loadPermissionsMode(); got != permAsk {
		t.Errorf("loadPermissionsMode() = %q, want ask (the new dir wins)", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".gopencode", "migration.json")); err != nil {
		t.Errorf("migration marker missing when the new dir already had content: %v", err)
	}
}

// TestConfigMigrationFreshInstall: with neither location
// present, migration is a no-op and nothing is created.
func TestConfigMigrationFreshInstall(t *testing.T) {
	home, _ := migrationHome(t)
	if err := EnsureConfigDirMigrated(); err != nil {
		t.Fatalf("EnsureConfigDirMigrated() = error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gopencode")); !os.IsNotExist(err) {
		t.Errorf("fresh install created %s, want nothing created", filepath.Join(home, ".gopencode"))
	}
}

// TestConfigMigrationFailureFallsBack: when the new location
// cannot be created (a stray file sits where ~/.gopencode
// should be), the app keeps working from the old location and
// the failure is reported — the old config is not lost.
func TestConfigMigrationFailureFallsBack(t *testing.T) {
	home, xdg := migrationHome(t)
	oldDir := filepath.Join(xdg, "gopencode")
	writeFile(t, filepath.Join(oldDir, "settings.json"), "{\"permissionsMode\": \"full access\"}\n")
	// A regular file where the new config dir should be.
	if err := os.WriteFile(filepath.Join(home, ".gopencode"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := EnsureConfigDirMigrated()
	if err == nil {
		t.Fatal("EnsureConfigDirMigrated() = nil with an uncreatable new dir, want an error")
	}
	if !strings.Contains(err.Error(), oldDir) {
		t.Errorf("migration error = %q, want it to name the old location", err)
	}
	// The fallback is in effect: the app reads the old config.
	if got := configDir(); got != oldDir {
		t.Errorf("configDir() after failed migration = %q, want the old location %q", got, oldDir)
	}
	if got := loadPermissionsMode(); got != permFull {
		t.Errorf("loadPermissionsMode() after failed migration = %q, want full access from the old location", got)
	}
	// And the stray file was left alone.
	if info, err := os.Stat(filepath.Join(home, ".gopencode")); err != nil || info.IsDir() {
		t.Errorf("stray ~/.gopencode file was removed or replaced: %v", err)
	}
}

// TestCopyDirContentsTree: the copy used by the migration
// reproduces a nested tree, keeps file modes, and skips
// symlinks instead of following them out of the config dir.
func TestCopyDirContentsTree(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "settings.json"), "{}\n")
	writeFile(t, filepath.Join(src, "skills", "demo", "SKILL.md"), "demo\n")
	if err := os.WriteFile(filepath.Join(src, "skills", "demo", "extra.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src, "settings.json"), filepath.Join(src, "link.json")); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := copyDirContents(src, dst); err != nil {
		t.Fatalf("copyDirContents() = error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "link.json")); !os.IsNotExist(err) {
		t.Error("symlink was copied, want it skipped")
	}
	if info, err := os.Stat(filepath.Join(dst, "skills", "demo", "extra.txt")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("extra.txt mode = %v (%v), want 0600 kept", info.Mode().Perm(), err)
	}
	if _, err := os.Stat(filepath.Join(dst, "skills", "demo", "SKILL.md")); err != nil {
		t.Errorf("nested SKILL.md missing after copy: %v", err)
	}
	// A source that is not a directory fails instead of
	// silently copying nothing.
	if err := copyDirContents(filepath.Join(src, "settings.json"), filepath.Join(t.TempDir(), "copy2")); err == nil {
		t.Error("copyDirContents(file) = nil, want an error")
	}
}
