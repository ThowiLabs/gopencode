// Package mcpserver is the MCP server module: gopencode as an
// MCP server other clients (ChatGPT, Muse, Claude Code, ...)
// connect to, so their tasks run as ordinary turns in visible
// tabs. It is a compiled module like CommandCode: disable it in
// /modules, or delete this package plus its line in
// internal/modules/all.go and rebuild — /start-mcp and
// /stop-mcp disappear with it.
//
// Auth is a persistent static token (header or ?token=); the
// public tunnel URL (phase 2) makes the loopback endpoint
// reachable from web clients. OAuth arrives in a later phase
// on this same endpoint; see README.md in this package.
//
// Full control is opt-in (mcpServer.fullControl in
// settings.json, or /start-mcp --full-control for one run):
// connected clients may then call a bounded set of harness
// tools directly, under the same /settings permission policy
// as a turn. It is declared permanently in the dialog and the
// strip while on; changing it requires clients to reconnect.
// share_file rides the same opt-in: a temporary download URL
// with a per-file token for one snapshot from the working
// directory, plus an MCP image block for an image (files.go).
package mcpserver

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

const (
	ModuleID      = "mcpserver"
	ModuleName    = "MCP server"
	ModuleVersion = "0.1.0"
)

// Register adds the MCP server module to the registry.
func Register(reg *module.Registry) {
	_ = reg.Register(&Module{})
}

// Module is the server module. The zero value is ready; one
// instance lives in the registry for the process.
type Module struct {
	mu     sync.Mutex
	server *server
	host   module.TaskHost
	opts   module.StartOptions
	// pendingFullControl is a --full-control/--no-full-control
	// flag for the next start, overriding the config for that
	// run; cleared when the server starts or stops.
	pendingFullControl *bool
}

var _ module.ServerModule = (*Module)(nil)

func (m *Module) ID() string      { return ModuleID }
func (m *Module) Name() string    { return ModuleName }
func (m *Module) Version() string { return ModuleVersion }

func (m *Module) Commands() []module.CommandInfo {
	return []module.CommandInfo{
		{Name: "start-mcp", Description: "Start the MCP server and show its URL", TakesArgs: true},
		{Name: "stop-mcp", Description: "Stop the MCP server"},
	}
}

// Start brings the server up (idempotent while running: it
// reports the live server instead of rebinding).
func (m *Module) Start(host module.TaskHost, opts module.StartOptions) (module.ServerInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.server != nil {
		return m.server.info(), nil
	}
	cfg, err := loadConfig(opts.ConfigDir)
	if err != nil {
		return module.ServerInfo{}, err
	}
	if m.pendingFullControl != nil {
		cfg.FullControl = *m.pendingFullControl
		m.pendingFullControl = nil
	}
	store, err := openStore(opts.ConfigDir)
	if err != nil {
		return module.ServerInfo{}, err
	}
	srv := newServer(host, opts, cfg, store)
	if err := srv.listen(); err != nil {
		return module.ServerInfo{}, err
	}
	m.server = srv
	m.host = host
	m.opts = opts
	srv.startTunnel()
	host.Activity(module.ActivityEvent{
		ModuleID: ModuleID,
		Kind:     module.ActivityServerStarted,
		Status:   srv.status(),
	})
	return srv.info(), nil
}

// Stop shuts the server down (idempotent). Cancelling detached
// tasks is the host's side of stopping, done by the TUI when the
// stop command runs, the module is disabled, or the app quits.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	srv := m.server
	host := m.host
	m.server = nil
	m.pendingFullControl = nil
	m.mu.Unlock()
	if srv == nil {
		return nil
	}
	err := srv.shutdown(ctx)
	if host != nil {
		host.Activity(module.ActivityEvent{
			ModuleID: ModuleID,
			Kind:     module.ActivityServerStopped,
			Status:   module.ServerStatus{},
		})
	}
	return err
}

// Status reports the live server, or a stopped zero status.
func (m *Module) Status() module.ServerStatus {
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	if srv == nil {
		return module.ServerStatus{}
	}
	return srv.status()
}

// RunCommand dispatches /start-mcp and /stop-mcp.
func (m *Module) RunCommand(ctx context.Context, host module.TaskHost, opts module.StartOptions, name string, args []string) (module.CommandResult, error) {
	switch name {
	case "start-mcp":
		return m.runStart(ctx, host, opts, args)
	case "stop-mcp":
		if len(args) > 0 {
			return module.CommandResult{}, fmt.Errorf("/stop-mcp takes no arguments")
		}
		if err := m.Stop(ctx); err != nil {
			return module.CommandResult{}, err
		}
		st := module.ServerStatus{}
		return module.CommandResult{
			Message: "MCP server stopped.",
			Status:  &st,
		}, nil
	}
	return module.CommandResult{}, fmt.Errorf("unknown command %q", name)
}

func (m *Module) runStart(ctx context.Context, host module.TaskHost, opts module.StartOptions, args []string) (module.CommandResult, error) {
	rotate := false
	var fullControl *bool
	for _, arg := range args {
		switch arg {
		case "--rotate-token":
			rotate = true
		case "--full-control":
			on := true
			fullControl = &on
		case "--no-full-control":
			off := false
			fullControl = &off
		default:
			return module.CommandResult{}, fmt.Errorf("unknown /start-mcp argument %q (only --rotate-token, --full-control, --no-full-control)", arg)
		}
	}
	if fullControl != nil {
		// The flag wins over the config for this run: applied
		// to the live server when one is running (clients must
		// reconnect to see the tool list change), else carried
		// into the start below.
		m.mu.Lock()
		if m.server != nil {
			m.server.setFullControl(*fullControl)
		} else {
			m.pendingFullControl = fullControl
		}
		m.mu.Unlock()
	}
	info, err := m.Start(host, opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	if rotate {
		m.mu.Lock()
		srv := m.server
		m.mu.Unlock()
		if srv == nil {
			return module.CommandResult{}, fmt.Errorf("MCP server is not running")
		}
		if _, err := srv.store.Rotate(); err != nil {
			return module.CommandResult{}, err
		}
		info = srv.info()
	}
	st := m.Status()
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	var dialog *module.CommandDialog
	if srv != nil {
		dialog = srv.startDialog()
	} else {
		// Stopped between Start and here: fall back to the
		// loopback URL from info.
		dialog = &module.CommandDialog{
			Title:    "MCP server",
			Lines:    []string{"Listening on " + info.Address + " (loopback only).", "", "URL with token (treat it like a password):", info.TokenURL},
			CopyText: info.TokenURL,
		}
	}
	if rotate {
		dialog.Lines = append([]string{"Token rotated: the previous token no longer works.", ""}, dialog.Lines...)
	}
	message := "MCP server running at " + info.URL
	if info.PublicURL != "" {
		message = "MCP server running at " + info.PublicURL
	} else if st.Message != "" {
		message += " (" + st.Message + ")"
	}
	if st.FullControl {
		message += " · FULL CONTROL"
	}
	return module.CommandResult{
		Message: message,
		Dialog:  dialog,
		Status:  &st,
	}, nil
}

func idleText(d time.Duration) string {
	if d <= 0 {
		return "never (idleSeconds 0)"
	}
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return d.String()
}
