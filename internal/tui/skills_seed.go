package tui

// gopencode skills, phase 5: first-run seed installation.
//
// The bundled skills are NOT built in as always-present skills.
// The binary carries them only as an install source (//go:embed
// of skills_seed/, see its README.md for the attribution), and on
// the first run copies them to ~/.gopencode/skills as
// normal files — plus the plugin's commands to
// ~/.gopencode/commands. The install is recorded in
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
//
// The same install is available on demand as /skill seed
// (runSkillSlash, skills.go): it installs whatever seed skill is
// missing from disk — including one the mark already lists, which
// is the recovery for a seed that failed or was deleted after
// startup — reports installed vs already present in the session,
// and updates the mark. The catalog is rebuilt from disk on every
// turn (skillCatalogText), so the next turn sees the skills with
// no restart.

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
// that are new (see ensureSkillsSeeded). Version 2 adds the
// gopencode self-knowledge skill to the ponytail set. Version 3
// corrects that skill's text (it used to list Claude Code as a
// skill source; gopencode no longer discovers those) — note the
// seed never overwrites a skill already on disk, so an existing
// install keeps its old copy until the user deletes it and runs
// /skill seed; new installs get the corrected text. Version 4
// adds the gopencode-wiki skill (install a skill from a URL,
// configure an MCP server). Version 5 teaches that skill the
// MCP server module (/start-mcp) — same caveat: an existing
// install keeps its old copy until deleted and reseeded.
// Version 7 teaches it the green client-origin visibility
// (label, tab dot, strip naming, cancel trace) — same caveat.
// Version 8 teaches it the client session controls (own tabs
// only: list_models/set_model/open/close/rename) — same caveat.
// Version 9 teaches it full control (opt-in direct harness
// tools, FULL CONTROL declaration, auth rate limit) — same
// caveat. Version 10 corrects the client-tab lifecycle (stable
// identity across reconnects, no tab on connect, restored tabs
// rebound after a relaunch) — same caveat. Version 11
// teaches it share_file (temporary per-file-token download
// links and image blocks under full control) — same caveat.
// Version 12 teaches it that full access is unconditional:
// no fullControl setting, no --full-control flag, remote work
// never prompts whatever /settings says — same caveat.
// Version 13 teaches it the tunnels module (/tunnels,
// /tunnel-start, /tunnel-stop: explicit start, URL as the
// only barrier, configs persist muted, no MCP tunnel tools
// yet) — same caveat. Version 14 teaches it the MCP tunnel
// tools (tunnel_start/list/stop/status through the host seam:
// shared ownership, cap 8, deny list, green traces, no health
// checks yet) — same caveat. Version 15 teaches it
// request_upload. Version 16 teaches both skills the module
// preferences screens (/settings -> Advanced -> Modules: the
// MCP server and Command Code sections, applies-on-restart,
// disabled-but-editable) — same caveat. Version 17 teaches
// both skills the linked-agents registry (Linked agents list,
// forget in two steps, reported_name) — same caveat. Version
// 18 teaches both skills custom agent names (Enter renames,
// a taken name needs Enter again to replace, clearing
// reverts) — same caveat. Version 19 teaches the wiki skill
// created MCP clients and their per-client PINs (PIN auth,
// created name in charge, exact tab origin, delete revokes)
// — same caveat. Version 20 teaches it /login-mcp (Add with
// its own PIN, c shows the URL again, exact dispatch) —
// same caveat. Version 21 teaches it the short connection
// dialogs and the client-dialog tunnel refresh — same caveat.
// Version 22 teaches it Regenerate PIN (settings row and
// Ctrl+R in the dialog, /start-mcp without arguments) — same
// caveat. Version 23 teaches it that full access covers every
// session (no own-tab restriction: a client may act in the
// user's own window; yours is information, not a boundary) —
// same caveat. Version 24 teaches it unknown-session-id
// re-linking (no 404 death after a restart or tunnel drop;
// the credential is still the gate) — same caveat. Version 25
// teaches it temporary client sessions (separate from human
// sessions, cap 10) — same caveat. Version 26 teaches it
// web-content hardening (hidden-content filter, untrusted
// fence) — same caveat. Version 31 teaches the wiki skill
// mission mode (/goal: explicit goal_complete/goal_blocked,
// 200-round budget, cache-preserving in-session audit,
// subagents on their own llama.cpp slot) — same caveat.
// Version 32 teaches it the multi-engine web search module
// (relay first, failover chain, env keys, cooldowns) — same
// caveat. Version 33 teaches it /login-search (engine keys
// configured in the TUI, saved in search.json 0600, saved key
// over environment) — same caveat.
const skillsSeedVersion = 33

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

// seedSkillEmbedDir returns the embed-FS path of a seed skill
// directory. embed.FS paths always use forward slashes, so this
// builds the path with string concatenation — filepath.Join
// yields backslashes on Windows and WalkDir then fails with
// "file does not exist" (the /skill seed bug on Windows).
func seedSkillEmbedDir(id string) string {
	return "skills_seed/skills/" + id
}

// seedCommandEmbedPath returns the embed-FS path of a seed
// command file. Same forward-slash rule as seedSkillEmbedDir.
func seedCommandEmbedPath(name string) string {
	return "skills_seed/commands/" + name + ".toml"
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
		// WalkDir yields forward-slash paths and so does srcDir, so
		// filepath.Rel is safe here on every OS: on Windows Clean
		// converts "/" to the OS separator before comparing (see
		// filepath.Clean), and rel feeds only disk paths below.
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

// seedInstallReport is what an on-demand seed install did, for
// the /skill seed transcript message: which seed skills and
// commands arrived now, and which were already on disk.
type seedInstallReport struct {
	SkillsInstalled   []string
	SkillsPresent     []string
	CommandsInstalled []string
	CommandsPresent   []string
}

// seedInstallText renders a seedInstallReport the way /skill
// install reports its result: one line per group, installed
// first, then already present, plus a warning when part of the
// install failed. An install that changed nothing says so
// plainly.
func seedInstallText(rep seedInstallReport, err error) string {
	var lines []string
	if len(rep.SkillsInstalled) > 0 {
		lines = append(lines, fmt.Sprintf("Installed default skills (%d): %s.", len(rep.SkillsInstalled), strings.Join(rep.SkillsInstalled, ", ")))
	}
	if len(rep.SkillsPresent) > 0 {
		lines = append(lines, fmt.Sprintf("Already installed (%d): %s.", len(rep.SkillsPresent), strings.Join(rep.SkillsPresent, ", ")))
	}
	if len(rep.CommandsInstalled) > 0 {
		lines = append(lines, fmt.Sprintf("Installed default commands (%d): %s.", len(rep.CommandsInstalled), strings.Join(rep.CommandsInstalled, ", ")))
	}
	if len(rep.CommandsPresent) > 0 {
		lines = append(lines, fmt.Sprintf("Commands already installed (%d): %s.", len(rep.CommandsPresent), strings.Join(rep.CommandsPresent, ", ")))
	}
	if err != nil {
		lines = append(lines, "Warning: "+err.Error())
	}
	if len(lines) == 0 {
		return "Default skills installed: nothing to do."
	}
	if len(rep.SkillsInstalled) > 0 || len(rep.CommandsInstalled) > 0 {
		lines = append(lines, "They are available immediately — no restart needed; /skills lists them.")
	}
	return strings.Join(lines, "\n")
}

// installSeedSkills installs the seed skills and commands, then
// records the install. recoverMissing is the difference between
// startup and the explicit command:
//
//   - false (startup, via ensureSkillsSeeded): an id already
//     recorded in the mark is skipped — a skill the user deleted
//     stays deleted.
//   - true (/skill seed): an id recorded in the mark but missing
//     from disk (no SKILL.md) is installed again — the user asked
//     for the defaults back.
//
// Either way a skill already on disk is never overwritten:
// copySeedDir only fills in missing files, so the user's edits
// survive. The mark is updated to the current version with all
// seed ids (a stale mark is repaired), and the first error is
// returned — the record is still saved for the skills that did
// install, so a later run retries the rest.
func installSeedSkills(recoverMissing bool) (seedInstallReport, error) {
	var rep seedInstallReport
	cfg := configDir()
	if cfg == "" {
		return rep, fmt.Errorf("skills seed: no config directory available")
	}
	mark, _ := loadSkillsSeedMark()
	installed := map[string]bool{}
	for _, id := range mark.Installed {
		installed[id] = true
	}
	// configDir() already ends in "gopencode", so the skills and
	// commands live directly under it (unlike skillDirectories,
	// which builds from configDir()).
	skillsBase := filepath.Join(cfg, "skills")
	var firstErr error
	for _, id := range seedSkillIDs() {
		dst := filepath.Join(skillsBase, id)
		_, onDiskErr := os.Stat(filepath.Join(dst, "SKILL.md"))
		onDisk := onDiskErr == nil
		if !recoverMissing && installed[id] {
			continue // deleted by the user, or already installed: never recreate
		}
		if recoverMissing && onDisk {
			// Already there: fill in any missing files (never
			// overwriting), report as present.
			if err := copySeedDir(seedSkillEmbedDir(id), dst); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("skills seed: could not install %q: %w", id, err)
			}
			installed[id] = true
			rep.SkillsPresent = append(rep.SkillsPresent, id)
			continue
		}
		if err := copySeedDir(seedSkillEmbedDir(id), dst); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("skills seed: could not install %q: %w", id, err)
			}
			continue // not recorded: a later run retries it
		}
		installed[id] = true
		rep.SkillsInstalled = append(rep.SkillsInstalled, id)
	}
	// The seed commands go to the global commands directory, one
	// file at a time, never overwriting the user's own.
	commandsBase := filepath.Join(cfg, "commands")
	for _, name := range seedCommandNames() {
		dst := filepath.Join(commandsBase, name+".toml")
		if _, err := os.Stat(dst); err == nil {
			rep.CommandsPresent = append(rep.CommandsPresent, name)
			continue
		}
		data, err := fs.ReadFile(skillsSeedFS, seedCommandEmbedPath(name))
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
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("skills seed: could not install command %q: %w", name, err)
			}
			continue
		}
		rep.CommandsInstalled = append(rep.CommandsInstalled, name)
	}
	var ids []string
	for id := range installed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	saveSkillsSeedMark(skillsSeedMark{Version: skillsSeedVersion, Installed: ids})
	return rep, firstErr
}

// ensureSkillsSeeded installs the seed skills (and commands) that
// are not yet recorded as installed, then records the install. It
// does nothing when the record already carries the current seed
// version. It never fails startup: an error is returned for the
// caller to log, and the record is still saved for the skills that
// did install.
func ensureSkillsSeeded() error {
	mark, _ := loadSkillsSeedMark()
	if mark.Version >= skillsSeedVersion {
		return nil
	}
	_, err := installSeedSkills(false)
	return err
}

// EnsureSkillsSeeded is the exported first-run install, called
// from main() before the TUI starts.
func EnsureSkillsSeeded() error {
	return ensureSkillsSeeded()
}
