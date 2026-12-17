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
