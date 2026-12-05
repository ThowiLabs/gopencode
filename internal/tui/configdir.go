// Config directory location and the one-time migration to it.
//
// The canonical gopencode config dir is ~/.gopencode on every
// platform (os.UserHomeDir() + ".gopencode": C:\Users\<user>\
// .gopencode on Windows, ~/.gopencode on Linux/macOS) — like
// Claude Code's ~/.claude. It used to be os.UserConfigDir()/
// gopencode (%APPDATA%\gopencode on Windows, ~/.config/gopencode
// on Linux). Everything that reads or writes config — settings,
// model prefs, providers, module keys, sessions, skills,
// commands, instructions, rewind snapshots, retained tool output
// — goes through configDir() below, so the move is one place.
//
// Compatibility: on startup (main calls
// EnsureConfigDirMigrated before anything reads config), when
// the new dir has no config yet and the old one exists, the old
// contents are copied to the new location and the new one is
// used from then on. The old dir is left in place, never
// deleted. When both exist with content the new one wins. The
// copy is recorded in migration.json inside the new dir, so a
// completed migration is never attempted again. When the copy
// fails, configDir() falls back to the old location for the
// rest of the process and EnsureConfigDirMigrated returns the
// error, so main can warn visibly (same style as the /skill
// seed startup warning) instead of silently losing the user's
// config.
package tui

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// configMigrationMarkerName is the record of a completed (or
// unnecessary) migration, inside the new config dir.
const configMigrationMarkerName = "migration.json"

// configDirFallback is the old location, used by configDir()
// only after a migration attempt failed in this process (see
// migrateConfigDir). Tests reset it directly.
var configDirFallback string

// newConfigDir is the canonical location: $HOME/.gopencode.
func newConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".gopencode")
}

// legacyConfigDir is the old location: os.UserConfigDir()/
// gopencode (%APPDATA%\gopencode on Windows, ~/.config/
// gopencode on Linux). "" when it cannot be determined.
func legacyConfigDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "gopencode")
}

// configDir is the gopencode config dir: the new ~/.gopencode,
// or the legacy location when a migration failed in this
// process (configDirFallback). It is not created on load, only
// on save.
func configDir() string {
	if configDirFallback != "" {
		return configDirFallback
	}
	return newConfigDir()
}

// ConfigDir is the exported form of configDir, for the CLI
// install/remove flags in main, which need the app data dir
// without starting the TUI.
func ConfigDir() string {
	return configDir()
}

// dirHasContent reports whether dir exists and holds at least
// one entry (a missing or unreadable dir has no content).
func dirHasContent(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

// configMigrationMarker is the migration.json record.
type configMigrationMarker struct {
	MigratedFrom string `json:"migratedFrom"`
	MigratedAt   string `json:"migratedAt"`
}

// writeConfigMigrationMarker records a completed (or
// unnecessary — the new dir already had content) migration in
// the new dir. Best effort: a failure is ignored, the next
// run simply re-checks (a new dir with content skips the copy,
// so re-checking is harmless).
func writeConfigMigrationMarker(newDir, oldDir string) {
	if newDir == "" {
		return
	}
	_ = os.MkdirAll(newDir, 0o755)
	marker := configMigrationMarker{
		MigratedFrom: oldDir,
		MigratedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	data := []byte(fmt.Sprintf("{\n  \"migratedFrom\": %q,\n  \"migratedAt\": %q\n}\n",
		marker.MigratedFrom, marker.MigratedAt))
	_ = os.WriteFile(filepath.Join(newDir, configMigrationMarkerName), data, 0o644)
}

// copyFile copies one regular file, keeping its permission bits.
func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// copyDirContents copies every entry of src into dst, creating
// dst (and any subdirectories) as needed. Symlinks are skipped:
// a config dir holds plain files and directories, and following
// a link out of it could copy arbitrary trees. An existing file
// at the destination is overwritten — the caller only copies
// into a dir it has just checked is empty.
func copyDirContents(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, en := range entries {
		srcPath := filepath.Join(src, en.Name())
		dstPath := filepath.Join(dst, en.Name())
		info, err := en.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if en.IsDir() {
			if err := copyDirContents(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := copyFile(srcPath, dstPath, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

// migrateConfigDir performs the one-time move from the legacy
// config dir to the new one (see the package doc above). It
// returns nil when there is nothing to do, the migration
// succeeded, or the new dir already wins; a non-nil error means
// the copy was attempted and failed, in which case
// configDirFallback is set to the legacy dir so the rest of
// this process keeps using the old location.
func migrateConfigDir() error {
	newDir := newConfigDir()
	if newDir == "" {
		return nil
	}
	oldDir := legacyConfigDir()
	if oldDir == "" || oldDir == newDir {
		return nil
	}
	if _, err := os.Stat(filepath.Join(newDir, configMigrationMarkerName)); err == nil {
		return nil // already migrated (or already recorded)
	}
	if dirHasContent(newDir) {
		// The new location already has config: it wins, and
		// the marker records that no migration is ever needed.
		writeConfigMigrationMarker(newDir, oldDir)
		return nil
	}
	if !dirHasContent(oldDir) {
		return nil // fresh install: nothing to migrate
	}
	newInfo, newStatErr := os.Stat(newDir)
	newWasDir := newStatErr == nil && newInfo.IsDir()
	if err := copyDirContents(oldDir, newDir); err != nil {
		// A partial copy must not leave a half-migrated new
		// dir behind: the next run would see content there
		// and treat it as the winner. Remove what the copy
		// created — safe because the new dir was missing or
		// empty when the copy started. A pre-existing path
		// that is not a directory (e.g. a stray file named
		// .gopencode, the usual cause of the copy failing)
		// is left alone.
		if newStatErr != nil || newWasDir {
			_ = os.RemoveAll(newDir)
		}
		configDirFallback = oldDir
		return fmt.Errorf("config migration: could not copy %s to %s: %w", oldDir, newDir, err)
	}
	writeConfigMigrationMarker(newDir, oldDir)
	return nil
}

// EnsureConfigDirMigrated is the exported one-time migration,
// called from main() before the TUI starts (and before the
// first-run skill seed, so the seed lands in the new dir). An
// error means the migration failed and the app keeps using the
// old location for this run; the caller should warn visibly.
func EnsureConfigDirMigrated() error {
	return migrateConfigDir()
}
