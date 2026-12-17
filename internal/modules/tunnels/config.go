package tunnels

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Tunnel configs persist in ~/.gopencode/settings.json under
// "tunnels": [{"label": "my-site", "port": 5173}]. Only the
// config persists — never a live tunnel or its URL: the URL
// dies with the process and changes on every reconnect, and
// nothing is re-raised automatically on restart (explicit
// start only). A saved config shows muted in /tunnels and
// re-raising it is one Enter. Stopping a tunnel explicitly
// (/tunnel-stop, x in the dialog) removes its config;
// stop-all on module disable or quit keeps it, so the tunnel
// can be re-raised after a relaunch.
//
// Writes follow the prefs.go pattern: read the whole document,
// set the one key, marshal, write a temp file, rename —
// unknown keys survive. Unlike the read-only loaders, a
// damaged document is an error here, not an empty one: saving
// over it would silently destroy the user's other settings.
type tunnelConfig struct {
	Label string `json:"label"`
	Port  int    `json:"port"`
}

func settingsPath(configDir string) string {
	if configDir == "" {
		return ""
	}
	return filepath.Join(configDir, "settings.json")
}

// loadTunnelConfigs reads the saved configs (none when the
// file or the key is absent). A malformed document, a
// malformed tunnels block, an invalid port or a duplicate
// label/port is an error the user sees, not a silent default:
// starting from a guessed config could expose the wrong port.
func loadTunnelConfigs(configDir string) ([]tunnelConfig, error) {
	path := settingsPath(configDir)
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading settings.json: %w", err)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var doc struct {
		Tunnels []tunnelConfig `json:"tunnels"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("settings.json is damaged: %w", err)
	}
	labels := map[string]bool{}
	ports := map[int]bool{}
	for i := range doc.Tunnels {
		cfg := &doc.Tunnels[i]
		if err := validPort(cfg.Port); err != nil {
			return nil, fmt.Errorf("settings.json tunnels[%d]: %w", i, err)
		}
		cfg.Label = sanitizeLabel(cfg.Label, cfg.Port)
		if labels[cfg.Label] {
			return nil, fmt.Errorf("settings.json tunnels: duplicate label %q", cfg.Label)
		}
		if ports[cfg.Port] {
			return nil, fmt.Errorf("settings.json tunnels: duplicate port %d", cfg.Port)
		}
		labels[cfg.Label] = true
		ports[cfg.Port] = true
	}
	return doc.Tunnels, nil
}

// saveTunnelConfigs writes the configs atomically, preserving
// every other key in settings.json. An empty list removes the
// key instead of leaving an empty array behind.
func saveTunnelConfigs(configDir string, configs []tunnelConfig) error {
	path := settingsPath(configDir)
	if path == "" {
		return fmt.Errorf("no config directory to save tunnel configs in")
	}
	doc := map[string]any{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil && len(data) > 0:
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("settings.json is damaged: %w", err)
		}
		if doc == nil {
			doc = map[string]any{}
		}
	case err != nil && !os.IsNotExist(err):
		return fmt.Errorf("reading settings.json: %w", err)
	}
	if len(configs) == 0 {
		delete(doc, "tunnels")
	} else {
		doc["tunnels"] = configs
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func validPort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("port %d is not a valid port (1-65535)", port)
	}
	return nil
}

// maxLabelRunes bounds a tunnel label: it is a project name in
// a dialog row, not a description.
const maxLabelRunes = 64

// sanitizeLabel makes a label printable and bounded, falling
// back to localhost:<port> when nothing usable remains.
func sanitizeLabel(label string, port int) string {
	label = strings.Join(strings.FieldsFunc(label, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if runes := []rune(label); len(runes) > maxLabelRunes {
		label = strings.TrimSpace(string(runes[:maxLabelRunes]))
	}
	if label == "" {
		return fmt.Sprintf("localhost:%d", port)
	}
	return label
}
