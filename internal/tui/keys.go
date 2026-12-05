package tui

// Named API keys and routing-mode storage (plan-routing-mode §3).
//
// A provider holds several keys of the same provider, each with a
// name (the worker it belongs to), in priority order. Custom
// providers keep them in providers.json ("apiKeys", "apiKey" kept
// for compat and rewritten with the first key on save); module
// providers keep them in modulekeys.json (a list per module id,
// migrated from the old single string). Key identity is
// (provider, name): the same key value under two names stays two
// entries, and an import updates the entry with the same name.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// NamedKey is one named API key of a provider.
type NamedKey struct {
	Name     string `json:"name"`
	Key      string `json:"key"`
	Disabled bool   `json:"disabled,omitempty"`
}

// maskKey shows only the last 4 characters of a key ("…" +
// last 4); a key never appears whole in the UI.
func maskKey(key string) string {
	r := []rune(key)
	if len(r) <= 4 {
		return strings.Repeat("•", len(r))
	}
	return "…" + string(r[len(r)-4:])
}

// Keys returns the provider's named keys in priority order. A
// provider saved with only the old single "apiKey" reads as one
// entry named "default" (migration, §3.1/§3.2); an empty provider
// has no keys.
func (p *customProvider) Keys() []NamedKey {
	if len(p.APIKeys) > 0 {
		out := make([]NamedKey, len(p.APIKeys))
		copy(out, p.APIKeys)
		return out
	}
	if p.APIKey != "" {
		return []NamedKey{{Name: "default", Key: p.APIKey}}
	}
	return nil
}

// ActiveKey is the key the provider currently uses: the
// persisted active name when it still exists, else the first
// healthy key, else the first key. "" when there is no key.
func (p *customProvider) ActiveKey() NamedKey {
	keys := p.Keys()
	if len(keys) == 0 {
		return NamedKey{}
	}
	if name := loadRoutingActive()[p.ID]; name != "" {
		for _, k := range keys {
			if k.Name == name {
				return k
			}
		}
	}
	for _, k := range keys {
		if !k.Disabled {
			return k
		}
	}
	return keys[0]
}

// setKeys replaces the provider's key list (in memory only; the
// caller saves) and keeps APIKey on the active key, so the
// single-key paths (the provider form, the module usage fetch)
// keep working.
func (p *customProvider) setKeys(keys []NamedKey) {
	p.APIKeys = keys
	if len(keys) == 0 {
		p.APIKey = ""
		return
	}
	p.APIKey = p.ActiveKey().Key
}

// upsertKey adds a key or updates the entry with the same name.
// It reports whether the entry is new.
func (p *customProvider) upsertKey(entry NamedKey) bool {
	keys := p.Keys()
	for i := range keys {
		if keys[i].Name == entry.Name {
			keys[i].Key = entry.Key
			keys[i].Disabled = entry.Disabled
			p.setKeys(keys)
			return false
		}
	}
	keys = append(keys, entry)
	p.setKeys(keys)
	return true
}

// removeKey deletes the entry with this name. False when absent.
func (p *customProvider) removeKey(name string) bool {
	keys := p.Keys()
	for i := range keys {
		if keys[i].Name == name {
			keys = append(keys[:i], keys[i+1:]...)
			p.setKeys(keys)
			return true
		}
	}
	return false
}

// parseMultiKey parses a pasted batch of keys (§3.3): entries
// separated by comma or newline, each "name:key" — the space
// after the colon is allowed ("Ana: sk-test-aaa"), and several
// entries may share one line separated by spaces ("Ana: a Luis:
// b"). A bare key with no name autonames "key-2", "key-3", ….
// A key value itself never contains those separators, so
// splitting is safe.
func parseMultiKey(text string) []NamedKey {
	chunks := strings.FieldsFunc(strings.TrimSpace(text), func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	var out []NamedKey
	n := 0
	add := func(name, key string) {
		if key == "" {
			return
		}
		n++
		if name == "" {
			name = fmt.Sprintf("key-%d", n)
		}
		out = append(out, NamedKey{Name: name, Key: key})
	}
	for _, chunk := range chunks {
		fields := strings.Fields(chunk)
		for i := 0; i < len(fields); i++ {
			f := fields[i]
			if strings.HasSuffix(f, ":") && i+1 < len(fields) {
				// "Ana: <key>": the name carries the colon.
				add(strings.TrimSuffix(f, ":"), fields[i+1])
				i++
				continue
			}
			if j := strings.Index(f, ":"); j >= 0 {
				add(strings.TrimSpace(f[:j]), strings.TrimSpace(f[j+1:]))
				continue
			}
			add("", f)
		}
	}
	return out
}

// --- routing persistence (settings.json) ------------------------------
//
// The active key name per provider ("routing": {"<id>": "Luis"})
// and the parked-key cooldowns ("routingCooldowns": {"<id>":
// {"Ana": "<RFC3339>"}}) live in settings.json next to the other
// advanced settings — not in providers.json, where a key list
// edit would wipe them. Cooldowns persist across restarts
// (applied default for open decision 2).

func loadRoutingActive() map[string]string {
	out := map[string]string{}
	doc := loadAdvancedSettingsDoc()
	section, ok := doc["routing"].(map[string]any)
	if !ok {
		return out
	}
	for id, v := range section {
		if s, ok := v.(string); ok && s != "" {
			out[id] = s
		}
	}
	return out
}

func saveRoutingActive(providerID, name string) {
	doc := loadAdvancedSettingsDoc()
	section, ok := doc["routing"].(map[string]any)
	if !ok {
		section = map[string]any{}
	}
	if name == "" {
		delete(section, providerID)
	} else {
		section[providerID] = name
	}
	if len(section) == 0 {
		delete(doc, "routing")
	} else {
		doc["routing"] = section
	}
	saveAdvancedSettingsDoc(doc)
}

func loadRoutingCooldowns() map[string]map[string]time.Time {
	out := map[string]map[string]time.Time{}
	doc := loadAdvancedSettingsDoc()
	section, ok := doc["routingCooldowns"].(map[string]any)
	if !ok {
		return out
	}
	for id, v := range section {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		for name, raw := range m {
			if s, ok := raw.(string); ok {
				if t, err := time.Parse(time.RFC3339, s); err == nil {
					if out[id] == nil {
						out[id] = map[string]time.Time{}
					}
					out[id][name] = t
				}
			}
		}
	}
	return out
}

func saveRoutingCooldown(providerID, name string, until time.Time) {
	doc := loadAdvancedSettingsDoc()
	section, ok := doc["routingCooldowns"].(map[string]any)
	if !ok {
		section = map[string]any{}
	}
	entry, ok := section[providerID].(map[string]any)
	if !ok {
		entry = map[string]any{}
	}
	if until.IsZero() {
		delete(entry, name)
	} else {
		entry[name] = until.Format(time.RFC3339)
	}
	if len(entry) == 0 {
		delete(section, providerID)
	} else {
		section[providerID] = entry
	}
	if len(section) == 0 {
		delete(doc, "routingCooldowns")
	} else {
		doc["routingCooldowns"] = section
	}
	saveAdvancedSettingsDoc(doc)
}

// persistProviderKeys saves a provider's key list to its store:
// providers.json for a custom provider, modulekeys.json for a
// module provider.
func (m *Model) persistProviderKeys(p *customProvider) {
	if p.ModuleID != "" {
		saveModuleKeysList(p.ModuleID, p.Keys())
		return
	}
	saveCustomProviders(m.providers)
}

// --- JSON import/export (§3.4) -----------------------------------------

// keysExportDoc is the shared import/export format:
// {"version":1,"exportedAt":"...","source":"...","keys":
// [{"platform","key","label"}]}. Platform is the provider id;
// label is the key name. The same value under different labels
// stays separate entries: identity is (platform, label).
type keysExportDoc struct {
	Version    int    `json:"version"`
	ExportedAt string `json:"exportedAt"`
	Source     string `json:"source"`
	Keys       []struct {
		Platform string `json:"platform"`
		Key      string `json:"key"`
		Label    string `json:"label"`
	} `json:"keys"`
}

// importKeysResult is what an import reports: how many entries
// were added or updated, and every skipped entry with its reason.
type importKeysResult struct {
	Imported int
	Updated  int
	Skipped  []string
}

// importKeys parses pasted text as JSON, or — when the text is
// the path of an existing .json file (what a terminal file drop
// produces) — reads and parses that file. Invalid JSON or a
// version other than 1 imports nothing. A platform with no
// provider is skipped and listed, never auto-created.
func (m *Model) importKeys(text string) (importKeysResult, error) {
	var res importKeysResult
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return res, fmt.Errorf("paste JSON or a .json file path")
	}
	data := []byte(trimmed)
	if !strings.HasPrefix(trimmed, "{") {
		// A file path: read it (a drop onto the terminal
		// pastes the path as text).
		raw, err := os.ReadFile(trimmed)
		if err != nil {
			return res, fmt.Errorf("could not read %s: %v", trimmed, err)
		}
		data = raw
	}
	var doc keysExportDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return res, fmt.Errorf("invalid JSON: %v", err)
	}
	if doc.Version != 1 {
		return res, fmt.Errorf("unsupported keys version %d (want 1)", doc.Version)
	}
	for _, entry := range doc.Keys {
		if strings.TrimSpace(entry.Platform) == "" || strings.TrimSpace(entry.Label) == "" || strings.TrimSpace(entry.Key) == "" {
			res.Skipped = append(res.Skipped, "entry without platform, label or key")
			continue
		}
		p := m.findCustomProvider(entry.Platform)
		if p == nil {
			res.Skipped = append(res.Skipped, entry.Platform+"/"+entry.Label+": unknown provider")
			continue
		}
		if p.upsertKey(NamedKey{Name: entry.Label, Key: entry.Key}) {
			res.Imported++
		} else {
			res.Updated++
		}
		m.persistProviderKeys(p)
		m.maybeEnableRouting(p)
	}
	return res, nil
}

// exportKeys writes ALL saved keys in the shared format
// (version 1, exportedAt now, source "gopencode") to a 0600 file
// in the config dir, and reports its path. The file holds keys
// in clear text: the caller shows the secrets warning.
func (m *Model) exportKeys() (string, error) {
	doc := keysExportDoc{Version: 1, ExportedAt: time.Now().UTC().Format(time.RFC3339), Source: "gopencode"}
	for _, p := range m.providers {
		if p.ModuleID != "" {
			// A module provider's in-memory "env" entry is
			// not a saved key: only the saved list exports.
			if saved := loadModuleKeysList()[p.ModuleID]; len(saved) > 0 {
				for _, k := range saved {
					doc.Keys = append(doc.Keys, struct {
						Platform string `json:"platform"`
						Key      string `json:"key"`
						Label    string `json:"label"`
					}{p.ID, k.Key, k.Name})
				}
				continue
			}
			continue
		}
		for _, k := range p.Keys() {
			doc.Keys = append(doc.Keys, struct {
				Platform string `json:"platform"`
				Key      string `json:"key"`
				Label    string `json:"label"`
			}{p.ID, k.Key, k.Name})
		}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	dir := configDir()
	if dir == "" {
		return "", fmt.Errorf("no config directory")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "keys-export-"+time.Now().Format("20060102-150405")+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// addModuleKeyEntry adds a key to a module provider as a named
// entry (browser login saves as "browser", a pasted key as
// "default" when it is the first, else the caller names it).
// It updates the entry when the name already exists.
func (m *Model) addModuleKeyEntry(moduleID, key, name string) {
	keys := loadModuleKeysList()[moduleID]
	for i := range keys {
		if keys[i].Name == name {
			keys[i].Key = key
			keys[i].Disabled = false
			saveModuleKeysList(moduleID, keys)
			m.ensureModuleProviders()
			return
		}
	}
	keys = append(keys, NamedKey{Name: name, Key: key})
	saveModuleKeysList(moduleID, keys)
	m.ensureModuleProviders()
	if p := m.findCustomProvider(moduleID); p != nil {
		m.maybeEnableRouting(p)
	}
}

// maybeEnableRouting turns Routing mode on when a provider gains
// its second key (the setting defaults off with one key, and
// with one key routing does nothing — plan §5).
func (m *Model) maybeEnableRouting(p *customProvider) {
	if len(p.Keys()) < 2 || m.routingEnabled() {
		return
	}
	for i := range m.settings {
		if m.settings[i].section == "Session" && m.settings[i].title == "Routing mode" {
			for j, v := range m.settings[i].values {
				if v == "on" {
					m.settings[i].idx = j
					saveBaseSetting("Session", "Routing mode", "on")
					return
				}
			}
		}
	}
}
