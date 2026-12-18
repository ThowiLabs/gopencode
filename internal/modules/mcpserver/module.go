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
// Full access is not a setting: anyone with the URL and token
// has it — direct harness tools, share_file, and turns that
// never prompt. The token is the only gate, and the dialog
// and strip declare it permanently. share_file rides the same
// access: a temporary download URL with a per-file token for
// one snapshot from the working directory, plus an MCP image
// block for an image (files.go).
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
}

var _ module.ServerModule = (*Module)(nil)
var _ module.DialogModule = (*Module)(nil)

func (m *Module) ID() string      { return ModuleID }
func (m *Module) Name() string    { return ModuleName }
func (m *Module) Version() string { return ModuleVersion }

func (m *Module) Commands() []module.CommandInfo {
	return []module.CommandInfo{
		{Name: "start-mcp", Description: "Start the MCP server and show its URL"},
		{Name: "stop-mcp", Description: "Stop the MCP server"},
		{Name: loginMCPCommand, Description: "MCP clients: add, edit, delete (own PIN each)"},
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

// RunCommand dispatches /start-mcp, /stop-mcp and
// /login-mcp.
func (m *Module) RunCommand(ctx context.Context, host module.TaskHost, opts module.StartOptions, name string, args []string) (module.CommandResult, error) {
	switch name {
	case loginMCPCommand:
		return m.runLoginMCP(opts, args)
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

// runStart is /start-mcp: no arguments, ever — preferences
// and PIN regeneration live in the UI (settings, Ctrl+R in
// the dialog), not in flags.
func (m *Module) runStart(ctx context.Context, host module.TaskHost, opts module.StartOptions, args []string) (module.CommandResult, error) {
	if len(args) > 0 {
		return module.CommandResult{}, fmt.Errorf("/start-mcp takes no arguments — regenerate the PIN in /settings → Advanced → Modules → MCP server")
	}
	info, err := m.Start(host, opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	st := m.Status()
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	var dialog *module.CommandDialog
	if srv != nil {
		srv.noteShownDialog("")
		dialog = srv.startDialog()
	} else {
		// Stopped between Start and here: fall back to the
		// loopback URL from info, same short shape.
		dialog = &module.CommandDialog{
			ID:       "mcp-server",
			Title:    "MCP server",
			Lines:    []string{"Local URL · global token:", info.TokenURL, "", fullAccessLine},
			CopyText: info.TokenURL,
		}
	}
	message := "MCP server running at " + info.URL
	if info.PublicURL != "" {
		message = "MCP server running at " + info.PublicURL
	} else if st.Message != "" {
		message += " (" + st.Message + ")"
	}
	return module.CommandResult{
		Message: message,
		Dialog:  dialog,
		Status:  &st,
	}, nil
}

// rotationTrace is the green row a PIN regeneration leaves.
// The new token never appears in it (or any message/log): only
// the connection dialog carries it.
const rotationTrace = "PIN regenerated — global-token clients must reconnect with the new URL."

// rotateGlobalPIN regenerates the global token: the settings
// row and the dialog's Ctrl+R both land here. The old token
// dies at once; the Gradio tunnel keeps its host (only the
// ?token= changes), project tunnels are untouched, created
// clients and their PINs are unaffected, and auto-linked
// agents keep their identity, custom name, tabs and tasks
// (registry + live state + host ownership re-keyed). Running,
// it returns the connection dialog with the new URL; stopped,
// it mints the token for the next start and says so. Works
// with the module disabled too: credential management is not
// starting the server.
func (m *Module) rotateGlobalPIN(opts module.StartOptions) (dialog *module.CommandDialog, status *module.ServerStatus, migrations []module.ClientMigration, note string, err error) {
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	var store *secretStore
	if srv != nil {
		store = srv.store
	} else {
		store, err = loadStore(opts.ConfigDir)
		if err != nil {
			return nil, nil, nil, "", err
		}
	}
	storeMigrations, err := store.RotateAndMigrate()
	if err != nil {
		return nil, nil, nil, "", err
	}
	seen := map[string]bool{}
	add := func(from, to string) {
		if from == "" || to == "" || from == to || seen[from] {
			return
		}
		seen[from] = true
		migrations = append(migrations, module.ClientMigration{FromID: from, ToID: to})
	}
	for _, mig := range storeMigrations {
		add(mig.from, mig.to)
	}
	// Tabs owned by an identity the registry never saw
	// (session-less callers) migrate from the host snapshot.
	for _, sess := range opts.Sessions {
		add(sess.ClientID, store.CanonicalClientID(sess.ClientID))
	}
	if srv == nil {
		return nil, nil, migrations, "PIN regenerated — start the server to copy the new URL.", nil
	}
	for _, mig := range srv.migrateClientIdentities() {
		add(mig.from, mig.to)
	}
	srv.noteShownDialog("")
	dialog = srv.startDialog()
	st := srv.status()
	return dialog, &st, migrations, "", nil
}

// DialogAction runs the connection dialog's key actions:
// Ctrl+R (confirmed — the TUI arms it first) regenerates the
// global PIN and refreshes the dialog in place with the new
// URL. An unconfirmed dispatch never rotates.
func (m *Module) DialogAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, dialogID, action string, confirmed bool) (module.CommandResult, error) {
	if dialogID != "mcp-server" || action != rotatePINAction {
		return module.CommandResult{}, fmt.Errorf("unknown dialog action %q", action)
	}
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	if !confirmed {
		if srv != nil {
			return module.CommandResult{Dialog: srv.startDialog()}, nil
		}
		return module.CommandResult{}, nil
	}
	dialog, status, migrations, note, err := m.rotateGlobalPIN(opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	if dialog == nil {
		// Stopped between opening the dialog and Ctrl+R:
		// the old URL is dead either way; say so instead
		// of leaving it looking valid.
		dialog = &module.CommandDialog{
			ID:    "mcp-server",
			Title: "MCP server",
			Lines: []string{
				"PIN regenerated. The server is stopped —",
				"/start-mcp shows the new URL.",
				"",
				fullAccessLine,
			},
		}
		_ = note
	}
	return module.CommandResult{
		Dialog:           dialog,
		Status:           status,
		ClientMigrations: migrations,
		Trace:            rotationTrace,
		TraceActor:       module.ClientInfo{Name: "user"},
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
