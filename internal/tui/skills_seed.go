package tui

// Claude Code skills, phase 5: first-run seed installation.
//
// The bundled skills are NOT built in as always-present skills.
// The binary carries them only as an install source (//go:embed
// of skills_seed/, see its README.md for the attribution), and on
// the first run copies them to ~/.config/gopencode/skills as
// normal files — plus the plugin's commands to
// ~/.config/gopencode/commands. The install is recorded in
// settings.json as skillsSeeded {version, installed: [ids...]}:
//
//   - A skill the user deletes stays deleted: its id is already
//     in `installed`, so a later run never recreates it.
//   - A newer seed version only installs ids that are new.
//   - A skill directory that already exists is never overwritten
//     (the user's edits survive); it is still recorded as
//     installed.
//   - Deleting settings.json entirely DOES reinstall the seed:
//     the record is gone, so every missing seed skill is copied
//     again (existing directories still untouched).
//
// The seeding runs in main() before the TUI starts — not in New(),
// so tests that build a Model never touch the real config and
// never seed. EnsureSkillsSeeded is the exported entry point for
// main; ensureSkillsSeeded is the testable core.

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed skills_seed
var skillsSeedFS embed.FS

// skillsSeedVersion is the seed set's version: bump it when the
// bundled skills change, so the next run installs only the ids
// that are new (see ensureSkillsSeeded).
const skillsSeedVersion = 1

// skillsSeedMark is the settings.json "skillsSeeded" record.
type skillsSeedMark struct {
	Version   int      `json:"version"`
	Installed []string `json:"installed"`
}

// loadSkillsSeedMark reads the install record (absent when the
// seed never ran).
func loadSkillsSeedMark() (skillsSeedMark, bool) {
	var mark skillsSeedMark
	raw, ok := loadAdvancedSettingsDoc()["skillsSeeded"].(map[string]any)
	if !ok {
		return mark, false
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return mark, false
	}
	if err := json.Unmarshal(data, &mark); err != nil {
		return mark, false
	}
	return mark, true
}

// saveSkillsSeedMark persists the install record.
func saveSkillsSeedMark(mark skillsSeedMark) {
	doc := loadAdvancedSettingsDoc()
	doc["skillsSeeded"] = map[string]any{
		"version":   mark.Version,
		"installed": mark.Installed,
	}
	saveAdvancedSettingsDoc(doc)
}

// seedSkillIDs lists the seed skill ids (the directories under
// skills_seed/skills), sorted.
func seedSkillIDs() []string {
	entries, err := fs.ReadDir(skillsSeedFS, "skills_seed/skills")
	if err != nil {
		return nil
	}
	var ids []string
	for _, en := range entries {
		if en.IsDir() {
			ids = append(ids, en.Name())
		}
	}
	sort.Strings(ids)
	return ids
}

// seedCommandNames lists the seed command names (the .toml files
// under skills_seed/commands), sorted.
func seedCommandNames() []string {
	entries, err := fs.ReadDir(skillsSeedFS, "skills_seed/commands")
	if err != nil {
		return nil
	}
	var names []string
	for _, en := range entries {
		if !en.IsDir() && strings.HasSuffix(en.Name(), ".toml") {
			names = append(names, strings.TrimSuffix(en.Name(), ".toml"))
		}
	}
	sort.Strings(names)
	return names
}

// copySeedDir copies one embedded directory tree to dst, creating
// it. Files that already exist at the destination are left alone
// (the user's edits survive a re-seed).
func copySeedDir(srcDir, dstDir string) error {
	return fs.WalkDir(skillsSeedFS, srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if _, err := os.Stat(target); err == nil {
			return nil // never overwrite an existing file
		}
		data, err := fs.ReadFile(skillsSeedFS, path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// ensureSkillsSeeded installs the seed skills (and commands) that
// are not yet recorded as installed, then records the install. It
// does nothing when the record already carries the current seed
// version. It never fails startup: an error is returned for the
// caller to ignore or log, and the record is still saved for the
// skills that did install.
func ensureSkillsSeeded() error {
	cfg := configDir()
	if cfg == "" {
		return fmt.Errorf("skills seed: no config directory available")
	}
	mark, _ := loadSkillsSeedMark()
	if mark.Version >= skillsSeedVersion {
		return nil
	}
	installed := map[string]bool{}
	for _, id := range mark.Installed {
		installed[id] = true
	}
	// configDir() already ends in "gopencode", so the skills and
	// commands live directly under it (unlike skillDirectories,
	// which builds from os.UserConfigDir()).
	skillsBase := filepath.Join(cfg, "skills")
	var firstErr error
	for _, id := range seedSkillIDs() {
		if installed[id] {
			continue // deleted by the user, or already installed: never recreate
		}
		if err := copySeedDir(filepath.Join("skills_seed", "skills", id), filepath.Join(skillsBase, id)); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("skills seed: could not install %q: %w", id, err)
			}
			continue // not recorded: a later run retries it
		}
		installed[id] = true
	}
	// The seed commands go to the global commands directory, one
	// file at a time, never overwriting the user's own.
	commandsBase := filepath.Join(cfg, "commands")
	for _, name := range seedCommandNames() {
		dst := filepath.Join(commandsBase, name+".toml")
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		data, err := fs.ReadFile(skillsSeedFS, filepath.Join("skills_seed", "commands", name+".toml"))
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("skills seed: could not read command %q: %w", name, err)
			}
			continue
		}
		if err := os.MkdirAll(commandsBase, 0o755); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("skills seed: could not create the commands directory: %w", err)
			}
			continue
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("skills seed: could not install command %q: %w", name, err)
		}
	}
	var ids []string
	for id := range installed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	saveSkillsSeedMark(skillsSeedMark{Version: skillsSeedVersion, Installed: ids})
	return firstErr
}

// EnsureSkillsSeeded is the exported first-run install, called
// from main() before the TUI starts.
func EnsureSkillsSeeded() error {
	return ensureSkillsSeeded()
}
