package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Persistence for the model favorites / recent list, the selected
// model and the session-list scope, cloned from ocd:
//
//   - favorites live in `<state>/model.json` (ocd state/mod.rs
//     ModelPrefs, loaded from state.join("model.json")):
//     {"recent": [{"providerID", "modelID"}], "favorite": [...],
//     "variant": {...}}. Unknown keys are kept when saving.
//   - gopencode adds "selected" (the last model the user picked
//     in /models), restored on startup so the active model
//     survives closing and reopening.
//   - the session-list scope ("all projects") lives in ocd's keyed
//     store "session-list" ({"allProjects": bool}); gopencode keeps
//     it in state.json next to model.json.
//
// A damaged or missing file behaves like an empty one (ocd's
// ModelPrefs::load falls back to json!({})); the UI never breaks.

type modelKey struct {
	Provider string `json:"providerID"`
	Model    string `json:"modelID"`
}

func (k modelKey) String() string { return k.Provider + "/" + k.Model }

// configDir lives in configdir.go: ~/.gopencode on every
// platform (with a one-time migration from the old
// os.UserConfigDir()/gopencode location).

func modelPrefsFile() string {
	if d := configDir(); d != "" {
		return filepath.Join(d, "model.json")
	}
	return ""
}

func sessionStateFile() string {
	if d := configDir(); d != "" {
		return filepath.Join(d, "state.json")
	}
	return ""
}

// modelPrefs is the parsed model.json plus the raw document, so
// unknown keys survive a save (ocd's update() merges a patch into
// the current document).
type modelPrefs struct {
	Favorite []modelKey     `json:"favorite"`
	Recent   []modelKey     `json:"recent"`
	Selected *modelKey      `json:"selected,omitempty"`
	raw      map[string]any `json:"-"`
}

func loadModelPrefs() modelPrefs {
	p := modelPrefs{raw: map[string]any{}}
	data, err := os.ReadFile(modelPrefsFile())
	if err != nil || len(data) == 0 {
		return p
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return p
	}
	p.raw = raw
	var doc struct {
		Favorite []modelKey `json:"favorite"`
		Recent   []modelKey `json:"recent"`
		Selected *modelKey  `json:"selected"`
	}
	if err := json.Unmarshal(data, &doc); err == nil {
		p.Favorite = doc.Favorite
		p.Recent = doc.Recent
		p.Selected = doc.Selected
	}
	return p
}

// save writes model.json atomically (temp file + rename), keeping
// unknown keys from the loaded document.
func (p *modelPrefs) save() {
	path := modelPrefsFile()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	if p.raw == nil {
		p.raw = map[string]any{}
	}
	p.raw["favorite"] = p.Favorite
	p.raw["recent"] = p.Recent
	if p.Selected != nil {
		p.raw["selected"] = *p.Selected
	} else {
		delete(p.raw, "selected")
	}
	data, err := json.MarshalIndent(p.raw, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func (p *modelPrefs) isFavorite(k modelKey) bool {
	for _, f := range p.Favorite {
		if f == k {
			return true
		}
	}
	return false
}

// setFavorite adds the key at the front of the favorites (ocd's
// set_favorite inserts at 0) or removes it.
func (p *modelPrefs) setFavorite(k modelKey, fav bool) {
	var next []modelKey
	for _, f := range p.Favorite {
		if f != k {
			next = append(next, f)
		}
	}
	if fav {
		next = append([]modelKey{k}, next...)
	}
	p.Favorite = next
}

// addRecent puts the key at the front of the MRU list (max 10,
// ocd's add_recent).
func (p *modelPrefs) addRecent(k modelKey) {
	next := []modelKey{k}
	for _, r := range p.Recent {
		if len(next) >= 10 {
			break
		}
		if r != k {
			next = append(next, r)
		}
	}
	p.Recent = next
}

// pruneUnknownProviders drops favorites, recents and the selected
// model whose provider is not a configured custom provider. The
// fake "Free" models ocd lists used provider "OpenCode" (and ocd's
// own id "opencode") with no provider behind them in gopencode, and
// a deleted provider leaves its keys behind — both are garbage in
// model.json. It reports whether anything was dropped, so the
// caller can save the cleaned file.
func (p *modelPrefs) pruneUnknownProviders(providers []customProvider) bool {
	known := map[string]bool{}
	for _, pr := range providers {
		known[pr.ID] = true
	}
	changed := false
	keep := func(keys []modelKey) []modelKey {
		var out []modelKey
		for _, k := range keys {
			if known[k.Provider] {
				out = append(out, k)
			} else {
				changed = true
			}
		}
		return out
	}
	p.Favorite = keep(p.Favorite)
	p.Recent = keep(p.Recent)
	if p.Selected != nil && !known[p.Selected.Provider] {
		p.Selected = nil
		changed = true
	}
	return changed
}

// loadSessionScope reads the "all projects" scope flag (default:
// current directory, matching gopencode's Tabs Scope setting).
func loadSessionScope() bool {
	data, err := os.ReadFile(sessionStateFile())
	if err != nil {
		return false
	}
	var doc struct {
		AllProjects bool `json:"allProjects"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return false
	}
	return doc.AllProjects
}

// --- advanced settings (gopencode-only) ------------------------------------

// permAsk and permFull are the agent permissions modes: "ask" is
// ocd's behaviour (prompt before each tool call, the default);
// "full access" is gopencode's yolo-style mode: the agent can read,
// write, change directory and run commands without asking, so the
// permission prompt never appears (ocd's Session / Permissions
// setting is "prompt" / "auto accept"; opencode also has a "yolo"
// bypass mode — this covers the same ground).
const (
	permAsk  = "ask"
	permFull = "full access"
)

// advancedSettingsFile is ~/.gopencode/settings.json (next
// to model.json): the gopencode-only advanced settings. Unknown
// keys survive a save (like model.json), so new options can be
// added without dropping anything.
func advancedSettingsFile() string {
	if d := configDir(); d != "" {
		return filepath.Join(d, "settings.json")
	}
	return ""
}

func loadAdvancedSettingsDoc() map[string]any {
	doc := map[string]any{}
	path := advancedSettingsFile()
	if path == "" {
		return doc
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return doc
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return doc
	}
	return raw
}

func saveAdvancedSettingsDoc(doc map[string]any) {
	path := advancedSettingsFile()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	if doc == nil {
		doc = map[string]any{}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// --- subagents on/off (settings.json "subagents") ------------------------
//
// Whether the model may spawn subagents with the task tool.
// Default on (parity with opencode). With off, the task tool is not
// declared to the model at all (registeredToolsForMode, tools.go)
// and a direct task call fails with a clear error (handleTask,
// tools_agent.go). The block is per gopencode session, not per
// provider: off stays off when the user switches models until it
// is turned back on — the /settings row says so. It exists for
// local llama.cpp models, which have no shared KV cache across
// parallel requests, so a subagent (a separate request with fresh
// context) queues behind or splits the cache; the main model doing
// everything is one request, one cache.

// loadSubagentsEnabled reads the subagents setting ("on" when
// unset or invalid).
func loadSubagentsEnabled() bool {
	if v, ok := loadAdvancedSettingsDoc()["subagents"].(string); ok {
		return v != "off"
	}
	return true
}

// saveSubagentsEnabled persists the subagents setting.
func saveSubagentsEnabled(on bool) {
	doc := loadAdvancedSettingsDoc()
	if on {
		doc["subagents"] = "on"
	} else {
		doc["subagents"] = "off"
	}
	saveAdvancedSettingsDoc(doc)
}

// --- module API keys (modulekeys.json) ----------------------------------
//
// Keys pasted in /auth for a provider module (CommandCode): one
// entry per module id, {"commandcode": "user_..."}. A separate
// file from providers.json (module providers are never written
// there) and from settings.json (a key is a credential, not a
// setting — and settings.json is the file users paste for
// debugging). Written 0600, atomically like the other config
// files. A pasted key wins over the module's env var; an empty
// key deletes the entry, falling back to the env var.

func moduleKeysFile() string {
	if d := configDir(); d != "" {
		return filepath.Join(d, "modulekeys.json")
	}
	return ""
}

// loadModuleKeys reads the pasted module keys (empty when the
// file is missing or damaged, like the other loaders).
func loadModuleKeys() map[string]string {
	keys := map[string]string{}
	path := moduleKeysFile()
	if path == "" {
		return keys
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return keys
	}
	var raw map[string]string
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return keys
	}
	for id, key := range raw {
		if id != "" && key != "" {
			keys[id] = key
		}
	}
	return keys
}

// loadModuleKey returns the pasted key for a module, or "".
func loadModuleKey(id string) string {
	return loadModuleKeys()[id]
}

// saveModuleKey stores (or, when key is "", clears) the pasted
// key for a module. Other modules' keys survive the save.
func saveModuleKey(id, key string) {
	if id == "" {
		return
	}
	keys := loadModuleKeys()
	if key == "" {
		delete(keys, id)
	} else {
		keys[id] = key
	}
	path := moduleKeysFile()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// loadPermissionsMode reads the agent permissions mode ("ask" when
// unset or invalid).
func loadPermissionsMode() string {
	if v, ok := loadAdvancedSettingsDoc()["permissionsMode"].(string); ok && (v == permAsk || v == permFull) {
		return v
	}
	return permAsk
}

// savePermissionsMode persists the agent permissions mode.
func savePermissionsMode(mode string) {
	doc := loadAdvancedSettingsDoc()
	doc["permissionsMode"] = mode
	saveAdvancedSettingsDoc(doc)
}

// --- disabled modules (settings.json "modules.disabled") ---------------
//
// A module id listed here is not registered at startup: its
// provider never appears in /models or /auth, without a rebuild.
// The list is a nested object, {"modules": {"disabled": [...]}},
// so future module settings share the same section. Unknown ids
// survive a save (a module removed from the binary keeps its
// entry until the user re-enables it).

// loadDisabledModules reads the disabled-module ids.
func loadDisabledModules() []string {
	doc := loadAdvancedSettingsDoc()
	mods, ok := doc["modules"].(map[string]any)
	if !ok {
		return nil
	}
	raw, ok := mods["disabled"].([]any)
	if !ok {
		return nil
	}
	var ids []string
	for _, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			ids = append(ids, s)
		}
	}
	return ids
}

// saveDisabledModules persists the disabled-module ids. An empty
// list removes the "modules" section instead of leaving an empty
// object behind.
func saveDisabledModules(ids []string) {
	doc := loadAdvancedSettingsDoc()
	if len(ids) == 0 {
		delete(doc, "modules")
	} else {
		raw := make([]any, 0, len(ids))
		for _, id := range ids {
			raw = append(raw, id)
		}
		doc["modules"] = map[string]any{"disabled": raw}
	}
	saveAdvancedSettingsDoc(doc)
}

// --- max steps (gopencode-only, wave 5) -----------------------------------
//
// The agent loop's round cap (opencode's per-agent `steps`, which
// is optional there and unset runs until the model stops).
// Gopencode keeps a safety default of 30 — the value the loop used
// as a fixed constant before — persisted as "maxSteps" in
// settings.json next to "permissionsMode". 0/unset/invalid means
// the default; the value is clamped to 1..200 so a stray edit
// cannot loop forever or stop after a single round.

// defaultMaxSteps is the round cap when nothing is configured.
const defaultMaxSteps = 30

// maxStepsMin and maxStepsMax bound the configured value.
const (
	maxStepsMin = 1
	maxStepsMax = 200
)

// maxStepsValues are the Advanced screen's cycle values.
var maxStepsValues = []string{"10", "20", "30", "50", "100"}

// clampMaxSteps bounds n to the valid range, defaulting to
// defaultMaxSteps when n is 0.
func clampMaxSteps(n int) int {
	if n == 0 {
		return defaultMaxSteps
	}
	if n < maxStepsMin {
		return maxStepsMin
	}
	if n > maxStepsMax {
		return maxStepsMax
	}
	return n
}

// loadMaxSteps reads the configured round cap (defaultMaxSteps
// when unset or invalid).
func loadMaxSteps() int {
	doc := loadAdvancedSettingsDoc()
	if v, ok := doc["maxSteps"].(float64); ok {
		return clampMaxSteps(int(v))
	}
	return defaultMaxSteps
}

// saveMaxSteps persists the round cap (clamped).
func saveMaxSteps(n int) {
	doc := loadAdvancedSettingsDoc()
	doc["maxSteps"] = clampMaxSteps(n)
	saveAdvancedSettingsDoc(doc)
}

// --- Command Code settings (settings.json "commandcode") ------------
//
// Module-specific options for the Command Code provider module
// (phase 4): zero data retention and the reasoning effort. They
// live in a nested object, {"commandcode": {"zdr": true,
// "effort": "high"}}, like "modules.disabled" — so future module
// settings share the same shape. Only non-default values are
// saved; when both are default the section is removed.

// commandCodeEfforts are the valid reasoning-effort values
// ("" = default: the gateway's own choice).
var commandCodeEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// validCommandCodeEffort reports whether the value is a tier the
// gateway accepts (or "" for the default).
func validCommandCodeEffort(effort string) bool {
	if effort == "" {
		return true
	}
	for _, e := range commandCodeEfforts {
		if e == effort {
			return true
		}
	}
	return false
}

// loadCommandCodeSettings reads the Command Code options
// (false/"" when unset or invalid).
func loadCommandCodeSettings() (zdr bool, effort string) {
	doc := loadAdvancedSettingsDoc()
	mods, ok := doc["commandcode"].(map[string]any)
	if !ok {
		return false, ""
	}
	if v, ok := mods["zdr"].(bool); ok {
		zdr = v
	}
	if v, ok := mods["effort"].(string); ok && validCommandCodeEffort(v) {
		effort = v
	}
	return zdr, effort
}

// saveCommandCodeSettings persists the Command Code options. A
// default pair removes the section instead of leaving an empty
// object behind.
func saveCommandCodeSettings(zdr bool, effort string) {
	if !validCommandCodeEffort(effort) {
		effort = ""
	}
	doc := loadAdvancedSettingsDoc()
	if !zdr && effort == "" {
		delete(doc, "commandcode")
	} else {
		section := map[string]any{}
		if zdr {
			section["zdr"] = true
		}
		if effort != "" {
			section["effort"] = effort
		}
		doc["commandcode"] = section
	}
	saveAdvancedSettingsDoc(doc)
}

// --- permission rules in settings.json ------------------------------------
//
// Two keys live next to "permissionsMode" in settings.json:
//
//   - "allowedPermissions": the existing list of plain strings,
//     kept verbatim for back-compat: a shell prefix pattern ends
//     in " *" ("git status *"), anything else is a resource
//     pattern ("README.md") that applies to any action. Old
//     entries saved as "<first word> *" ("go *") are still valid
//     prefix patterns in the new matcher — they are broader than
//     the per-subcommand patterns saved now, but they keep working
//     and are NOT silently dropped.
//   - "deniedPermissions": the new deny rules, stored as objects
//     (opencode's {action, resource} shape):
//     [{"action":"shell","resource":"rm -rf / *"}]. A deny rule
//     always wins over any allow, including full-access mode.
//
// loadPermissionRuleset reads both keys (migrating the allow list
// in place when it needs normalising — see
// migrateAllowedPermissions).

// parseAllowedPattern turns one persisted "allowedPermissions"
// string into a rule: a trailing " *" marks a shell prefix
// pattern, anything else is a resource pattern for any action.
func parseAllowedPattern(s string) (permissionRule, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return permissionRule{}, false
	}
	if strings.HasSuffix(s, " *") {
		return permissionRule{Action: "shell", Resource: s}, true
	}
	return permissionRule{Action: "*", Resource: s}, true
}

// loadPermissionRuleset reads the user's allow and deny rules
// from settings.json. A missing or damaged file yields an empty
// ruleset (the defaults still apply).
func loadPermissionRuleset() permissionRuleset {
	doc := loadAdvancedSettingsDoc()
	if migrateAllowedPermissions(doc) {
		saveAdvancedSettingsDoc(doc)
	}
	var rules permissionRuleset
	if raw, ok := doc["allowedPermissions"].([]any); ok {
		for _, v := range raw {
			if s, ok := v.(string); ok {
				if r, ok := parseAllowedPattern(s); ok {
					rules.Allow = append(rules.Allow, r)
				}
			}
		}
	}
	if raw, ok := doc["deniedPermissions"].([]any); ok {
		for _, v := range raw {
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			action, _ := m["action"].(string)
			resource, _ := m["resource"].(string)
			if strings.TrimSpace(action) == "" || strings.TrimSpace(resource) == "" {
				continue
			}
			rules.Deny = append(rules.Deny, permissionRule{Action: action, Resource: resource})
		}
	}
	return rules
}

// saveDeniedPermission adds one deny rule to settings.json (no
// duplicates). Deny rules are the user's hard lines: they win
// over any allow, including full-access mode.
func saveDeniedPermission(rule permissionRule) {
	if strings.TrimSpace(rule.Action) == "" || strings.TrimSpace(rule.Resource) == "" {
		return
	}
	rules := loadPermissionRuleset()
	for _, r := range rules.Deny {
		if r == rule {
			return
		}
	}
	doc := loadAdvancedSettingsDoc()
	raw, _ := doc["deniedPermissions"].([]any)
	raw = append(raw, map[string]any{"action": rule.Action, "resource": rule.Resource})
	doc["deniedPermissions"] = raw
	saveAdvancedSettingsDoc(doc)
}

// migrateAllowedPermissions normalises a persisted
// "allowedPermissions" list in place: trims entries, collapses
// inner whitespace ("git   status *" → "git status *"), drops
// empties and duplicates. Old "<first word> *" entries are KEPT
// verbatim — the old and new formats are the same string format,
// only new saves add the subcommand, so there is nothing to
// rewrite and no granted access is lost. It reports whether it
// changed anything (the caller saves only then); the doc is
// mutated in place either way.
func migrateAllowedPermissions(doc map[string]any) bool {
	raw, ok := doc["allowedPermissions"].([]any)
	if !ok {
		return false
	}
	seen := map[string]bool{}
	var next []any
	changed := false
	for _, v := range raw {
		s, ok := v.(string)
		if !ok {
			changed = true
			continue
		}
		s = strings.Join(strings.Fields(s), " ")
		if s == "" || seen[s] {
			changed = true
			continue
		}
		seen[s] = true
		next = append(next, s)
	}
	if len(next) != len(raw) {
		changed = true
	}
	if changed {
		doc["allowedPermissions"] = next
	}
	return changed
}

// --- base /settings persistence (settings.json "settings") --------------
//
// Every base /settings row with a cycle value persists here, one
// entry per row: {"Session/Thinking": "show", "Diffs/Layout":
// "split"}. Before this, cycling a row only changed the in-memory
// index and New() rebuilt defaultSettings() from scratch, so every
// option reverted on restart (Thinking "hide" included) — only
// Permissions survived, through its own "permissionsMode" key.
// The Permissions row is excluded from this map: permissionsMode
// stays its single source of truth (dialog.go). Rows with no
// values (Theme, Scroll speed, Leader timeout, Volume) have
// nothing to persist. An unknown or invalid saved value is
// ignored (the row keeps its default); unknown keys in the file
// survive a save, like the other settings.json sections.

// baseSettingKey is the settings.json key for one base row.
func baseSettingKey(section, title string) string {
	return section + "/" + title
}

// loadBaseSettings reads the persisted base /settings values
// (empty when the file is missing or damaged, like the other
// loaders).
func loadBaseSettings() map[string]string {
	out := map[string]string{}
	doc := loadAdvancedSettingsDoc()
	section, ok := doc["settings"].(map[string]any)
	if !ok {
		return out
	}
	for k, v := range section {
		if s, ok := v.(string); ok && s != "" {
			out[k] = s
		}
	}
	return out
}

// saveBaseSetting persists one base /settings row's value.
// Other rows and unknown keys survive the save.
func saveBaseSetting(section, title, value string) {
	if value == "" {
		return
	}
	doc := loadAdvancedSettingsDoc()
	rows, ok := doc["settings"].(map[string]any)
	if !ok {
		rows = map[string]any{}
	}
	rows[baseSettingKey(section, title)] = value
	doc["settings"] = rows
	saveAdvancedSettingsDoc(doc)
}

// --- open tabs (settings.json "openTabs") -------------------------------
//
// The tabs that were open when the app last quit (or last closed a
// tab), per launch directory: {"dirs": {"<dir>": {"tabs":
// ["ses_...", ...], "active": "ses_..."}}, ...} in tab-strip
// order, written by persistOpenTabs (persist.go). Startup restores
// only the launch directory's entry: a tab closed before quitting
// stays closed — closing only drops the tab, the session row
// stays in sessions.db, so the session is still listed in
// /sessions; it just does not reopen as a tab. No entry for the
// directory (and no flat record, below) means the old behaviour:
// restore every stored session with messages. The record is per
// directory because one flat list cannot hold every project's
// strip: quitting from one directory would wipe another's.
//
// The flat shape {"tabs": [...], "active": "..."} is the record
// written before directories were recorded: it is still read
// (its tabs match any directory until re-saved) and left in
// place when a per-directory entry is written.

// parseOpenTabsEntry reads one {"tabs": [...], "active": "..."}
// entry; ok is false when the entry is missing or damaged.
func parseOpenTabsEntry(entry map[string]any) (tabs []string, active string, ok bool) {
	raw, ok := entry["tabs"].([]any)
	if !ok {
		return nil, "", false
	}
	tabs = []string{}
	for _, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			tabs = append(tabs, s)
		}
	}
	if s, ok := entry["active"].(string); ok {
		active = s
	}
	return tabs, active, true
}

// loadOpenTabsFor reads the open-tab record for a launch
// directory (tabs, active, present). With all=true (Tabs Scope
// "global") every directory's tabs come back merged, in
// directory-key order, with no active tab (the caller then
// activates the most recently updated one). present is false
// when no record exists for the directory.
func loadOpenTabsFor(cwd string, all bool) (tabs []string, active string, present bool) {
	doc := loadAdvancedSettingsDoc()
	section, ok := doc["openTabs"].(map[string]any)
	if !ok {
		return nil, "", false
	}
	if all {
		seen := map[string]bool{}
		add := func(entry map[string]any) {
			ts, _, ok := parseOpenTabsEntry(entry)
			if !ok {
				return
			}
			for _, id := range ts {
				if !seen[id] {
					seen[id] = true
					tabs = append(tabs, id)
				}
			}
		}
		add(section) // the flat record, when present
		if dirs, ok := section["dirs"].(map[string]any); ok {
			keys := make([]string, 0, len(dirs))
			for k := range dirs {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if entry, ok := dirs[k].(map[string]any); ok {
					add(entry)
				}
			}
		}
		if tabs == nil {
			return nil, "", false
		}
		return tabs, "", true
	}
	if dirs, ok := section["dirs"].(map[string]any); ok {
		if entry, ok := dirs[filepath.Clean(cwd)].(map[string]any); ok {
			return parseOpenTabsEntry(entry)
		}
	}
	return parseOpenTabsEntry(section) // the flat record, when present
}

// saveOpenTabs writes the flat open-tab record. An empty list is
// a real record (every tab closed), not an absent one, so it is
// written as {"tabs": [], "active": ""}. Only the legacy shape:
// persistOpenTabs writes the per-directory entry instead.
func saveOpenTabs(tabs []string, active string) {
	if tabs == nil {
		tabs = []string{}
	}
	raw := make([]any, 0, len(tabs))
	for _, id := range tabs {
		raw = append(raw, id)
	}
	doc := loadAdvancedSettingsDoc()
	doc["openTabs"] = map[string]any{"tabs": raw, "active": active}
	saveAdvancedSettingsDoc(doc)
}

// saveOpenTabsForDir writes the open-tab entry for one launch
// directory, leaving the other directories' entries (and the
// flat record) untouched. An empty list is a real record (every
// tab of that directory closed).
func saveOpenTabsForDir(dir string, tabs []string, active string) {
	if tabs == nil {
		tabs = []string{}
	}
	raw := make([]any, 0, len(tabs))
	for _, id := range tabs {
		raw = append(raw, id)
	}
	doc := loadAdvancedSettingsDoc()
	section, ok := doc["openTabs"].(map[string]any)
	if !ok {
		section = map[string]any{}
	}
	dirs, ok := section["dirs"].(map[string]any)
	if !ok {
		dirs = map[string]any{}
	}
	dirs[filepath.Clean(dir)] = map[string]any{"tabs": raw, "active": active}
	section["dirs"] = dirs
	doc["openTabs"] = section
	saveAdvancedSettingsDoc(doc)
}

func saveSessionScope(all bool) {
	path := sessionStateFile()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(map[string]any{"allProjects": all}, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}
