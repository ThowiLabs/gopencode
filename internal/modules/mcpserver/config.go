package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Non-secret configuration lives in ~/.gopencode/settings.json
// under "mcpServer" (the file users paste when debugging; no
// token ever goes there — secrets live in mcpserver.json,
// store.go). An absent file, an absent key or a legacy settings
// document all load as the defaults; a malformed mcpServer block
// is an error the user sees at /start-mcp, not a silent default.
type serverConfig struct {
	// Port is the loopback port to listen on. 0 asks the OS for
	// an ephemeral port. When the configured port is taken, the
	// server falls back to an ephemeral one and says so.
	Port int
	// IdleAfter is how long with no task and no authenticated
	// request before the status strip row goes static. The
	// server keeps listening either way.
	IdleAfter time.Duration
	// Tunnel starts the public Gradio tunnel (a temporary
	// https://*.gradio.live URL) alongside the loopback
	// server. False leaves the server reachable from this
	// machine only.
	Tunnel bool
	// There is no full-access setting: anyone with the URL and
	// token has full access, always. An old "fullControl" key
	// in settings.json is ignored (unknown keys never error).
}

const (
	defaultPort        = 8765
	defaultIdleSeconds = 60
)

func defaultConfig() serverConfig {
	return serverConfig{Port: defaultPort, IdleAfter: defaultIdleSeconds * time.Second, Tunnel: true}
}

// loadConfig reads the mcpServer block from settings.json in
// configDir.
func loadConfig(configDir string) (serverConfig, error) {
	cfg := defaultConfig()
	if configDir == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(filepath.Join(configDir, "settings.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("reading settings.json: %w", err)
	}
	var doc struct {
		MCPServer *struct {
			Port        *int  `json:"port"`
			IdleSeconds *int  `json:"idleSeconds"`
			Tunnel      *bool `json:"tunnel"`
		} `json:"mcpServer"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		// A damaged settings.json behaves like an empty one
		// everywhere else in gopencode; keep that contract.
		return cfg, nil
	}
	if doc.MCPServer == nil {
		return cfg, nil
	}
	if doc.MCPServer.Port != nil {
		cfg.Port = *doc.MCPServer.Port
	}
	if doc.MCPServer.IdleSeconds != nil {
		cfg.IdleAfter = time.Duration(*doc.MCPServer.IdleSeconds) * time.Second
	}
	if doc.MCPServer.Tunnel != nil {
		cfg.Tunnel = *doc.MCPServer.Tunnel
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		return cfg, fmt.Errorf("mcpServer.port %d is not a valid port (0-65535)", cfg.Port)
	}
	if cfg.IdleAfter < 0 || cfg.IdleAfter > 24*time.Hour {
		return cfg, fmt.Errorf("mcpServer.idleSeconds %d is out of range (0-86400)", int(cfg.IdleAfter/time.Second))
	}
	return cfg, nil
}

// saveConfig writes cfg into the mcpServer block of
// settings.json, preserving every other key in the document
// and inside the block itself (an old "fullControl", a future
// key): read the whole document, touch only port/idleSeconds/
// tunnel, write a temp file, rename. A damaged document is an
// error, never overwritten — saving over it would silently
// destroy the user's other settings (the tunnels pattern).
func saveConfig(configDir string, cfg serverConfig) error {
	if configDir == "" {
		return fmt.Errorf("no config directory to save MCP server preferences in")
	}
	path := filepath.Join(configDir, "settings.json")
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
	block := map[string]any{}
	if raw, ok := doc["mcpServer"]; ok {
		existing, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("settings.json mcpServer is not an object; fix it by hand")
		}
		block = existing
	}
	block["port"] = cfg.Port
	block["idleSeconds"] = int(cfg.IdleAfter / time.Second)
	block["tunnel"] = cfg.Tunnel
	doc["mcpServer"] = block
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
