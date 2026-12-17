// Package tunnels is the tunnels module: public Gradio
// tunnels for local projects — one loopback port, one
// temporary https://<random>.gradio.live URL — so a dev
// server on this machine can be reviewed from a browser
// anywhere. It is a compiled module like CommandCode and the
// MCP server: disable it in /modules, or delete this package
// plus its line in internal/modules/all.go and rebuild —
// /tunnels, /tunnel-start and /tunnel-stop disappear with it,
// and the MCP server module keeps working (the two modules
// never import each other; both ride the shared
// internal/gradio client).
//
// A tunnel is a public URL to a local port, so starting one
// is always explicit: /tunnel-start, or Enter on a saved
// config in /tunnels. Nothing auto-raises on startup, on
// /start-mcp or anywhere else, and /stop-mcp does not stop
// project tunnels (the MCP server's own tunnel is separate).
// The target is always 127.0.0.1:<port>. Anyone with the URL
// reaches the app — the URL is the only barrier — so the
// dialog says so and the strip never shows it.
//
// Only configs persist (label + port, settings.json
// "tunnels"); a live tunnel dies with the process, its URL
// changes on every reconnect and expires in 72 h–7 d.
// Stopping a tunnel explicitly removes its config; disabling
// the module or quitting stops every tunnel but keeps the
// configs, muted in /tunnels for a one-keypress re-raise.
package tunnels

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/gradio"
	"github.com/ThowiLabs/gopencode/internal/module"
)

const (
	ModuleID      = "tunnels"
	ModuleName    = "Tunnels"
	ModuleVersion = "0.1.0"
)

// Register adds the tunnels module to the registry.
func Register(reg *module.Registry) {
	_ = reg.Register(&Module{})
}

// entry is one tunnel: its saved config plus, while raised,
// its gradio client and live state. A saved-but-not-running
// entry has no client and shows muted in the dialog.
type entry struct {
	id    string
	label string
	port  int

	client    *gradio.Client // nil while not running
	publicURL string         // "" while starting or down
	lastErr   string         // why the tunnel is down ("" while up/starting)
	startedAt time.Time
}

// status is the entry's state for the dialog: not running
// (saved only), starting (client up, no URL yet), up (URL
// live), or unknown (the client reports a failure and is
// retrying with backoff — health checks that distinguish a
// dead app from a dead tunnel are a later phase, so nothing
// here pretends to know more).
func (e *entry) status() string {
	switch {
	case e.client == nil:
		return "not running"
	case e.publicURL != "":
		return "up"
	case e.lastErr != "":
		return "unknown"
	default:
		return "starting"
	}
}

// Module is the tunnels module. The zero value is ready; one
// instance lives in the registry for the process. It compiles
// and registers with zero tunnels: /tunnels with none shows
// an empty state, not an error.
type Module struct {
	mu        sync.Mutex
	entries   []*entry
	loaded    bool
	configDir string
	host      module.TaskHost

	// options are the gradio client's injectable edges; the
	// zero value is the production Gradio endpoint. Tests
	// point it at a fake share server.
	options gradio.Options
}

var (
	_ module.ListModule     = (*Module)(nil)
	_ module.ClosableModule = (*Module)(nil)
)

func (m *Module) ID() string      { return ModuleID }
func (m *Module) Name() string    { return ModuleName }
func (m *Module) Version() string { return ModuleVersion }

func (m *Module) Commands() []module.CommandInfo {
	return []module.CommandInfo{
		{Name: "tunnels", Description: "List tunnels (Enter copies the URL, x stops)"},
		{Name: "tunnel-start", Description: "Expose a local port: /tunnel-start <port> [label]", TakesArgs: true},
		{Name: "tunnel-stop", Description: "Stop a tunnel: /tunnel-stop <id-or-label>", TakesArgs: true},
	}
}

// RunCommand dispatches /tunnels, /tunnel-start and
// /tunnel-stop.
func (m *Module) RunCommand(ctx context.Context, host module.TaskHost, opts module.StartOptions, name string, args []string) (module.CommandResult, error) {
	switch name {
	case "tunnels":
		if len(args) > 0 {
			return module.CommandResult{}, fmt.Errorf("/tunnels takes no arguments")
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if err := m.prepareLocked(host, opts); err != nil {
			return module.CommandResult{}, err
		}
		return module.CommandResult{List: m.dialogLocked()}, nil
	case "tunnel-start":
		return m.runStart(host, opts, args)
	case "tunnel-stop":
		return m.runStop(host, opts, args)
	}
	return module.CommandResult{}, fmt.Errorf("unknown command %q", name)
}

// ListAction runs one /tunnels row action: "raise" re-raises
// a saved config, "stop" stops the tunnel and removes its
// config. Enter on a live row copies instead and never
// reaches here. The refreshed dialog replaces the open one.
func (m *Module) ListAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, action, rowID string) (module.CommandResult, error) {
	switch action {
	case "raise":
		m.mu.Lock()
		defer m.mu.Unlock()
		if err := m.prepareLocked(host, opts); err != nil {
			return module.CommandResult{}, err
		}
		e := m.byIDLocked(rowID)
		if e == nil {
			return module.CommandResult{}, fmt.Errorf("unknown tunnel")
		}
		m.raiseLocked(e)
		return module.CommandResult{
			Message: fmt.Sprintf("Tunnel %s starting for 127.0.0.1:%d.", e.label, e.port),
			List:    m.dialogLocked(),
		}, nil
	case "stop":
		m.mu.Lock()
		if err := m.prepareLocked(host, opts); err != nil {
			m.mu.Unlock()
			return module.CommandResult{}, err
		}
		e := m.byIDLocked(rowID)
		if e == nil {
			m.mu.Unlock()
			return module.CommandResult{}, fmt.Errorf("unknown tunnel")
		}
		label := e.label
		client, err := m.removeLocked(e)
		dialog := m.dialogLocked()
		m.mu.Unlock()
		stopClient(client)
		if err != nil {
			return module.CommandResult{}, err
		}
		return module.CommandResult{
			Message: fmt.Sprintf("Tunnel %s stopped; its saved config was removed.", label),
			List:    dialog,
		}, nil
	}
	return module.CommandResult{}, fmt.Errorf("unknown tunnel action %q", action)
}

// Close stops every tunnel (module disable, quit). Saved
// configs stay: re-enabling or relaunching shows them muted
// for a one-keypress re-raise. Idempotent.
func (m *Module) Close(ctx context.Context) error {
	m.mu.Lock()
	var clients []*gradio.Client
	for _, e := range m.entries {
		if e.client != nil {
			clients = append(clients, e.client)
			e.client = nil
			e.publicURL = ""
			e.lastErr = ""
		}
	}
	m.mu.Unlock()
	if len(clients) == 0 {
		return nil
	}
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, c := range clients {
			wg.Add(1)
			go func(c *gradio.Client) {
				defer wg.Done()
				c.Stop()
			}(c)
		}
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}

// prepareLocked records the host/config dir and loads the
// saved configs on first use. Nothing is raised: loaded
// configs are muted until explicitly started.
func (m *Module) prepareLocked(host module.TaskHost, opts module.StartOptions) error {
	m.host = host
	if m.loaded && m.configDir == opts.ConfigDir {
		return nil
	}
	if m.loaded && m.anyRunningLocked() {
		// A config-dir change mid-flight cannot happen in the
		// app (one config dir per process); keep the live
		// entries rather than orphaning their clients.
		return nil
	}
	configs, err := loadTunnelConfigs(opts.ConfigDir)
	if err != nil {
		return err
	}
	m.entries = nil
	for _, cfg := range configs {
		m.entries = append(m.entries, &entry{id: newTunnelID(), label: cfg.Label, port: cfg.Port})
	}
	m.configDir = opts.ConfigDir
	m.loaded = true
	return nil
}

func (m *Module) anyRunningLocked() bool {
	for _, e := range m.entries {
		if e.client != nil {
			return true
		}
	}
	return false
}

func (m *Module) byIDLocked(id string) *entry {
	for _, e := range m.entries {
		if e.id == id {
			return e
		}
	}
	return nil
}

// runStart is /tunnel-start <port> [label]: persist the
// config, raise the tunnel, open the dialog on it. Starting
// an already-running port reports the existing tunnel
// instead of minting a second URL to the same app; starting
// a saved port re-raises it under its saved label unless a
// new label is given.
func (m *Module) runStart(host module.TaskHost, opts module.StartOptions, args []string) (module.CommandResult, error) {
	if len(args) == 0 {
		return module.CommandResult{}, fmt.Errorf("usage: /tunnel-start <port> [label]")
	}
	port, err := strconv.Atoi(args[0])
	if err != nil {
		return module.CommandResult{}, fmt.Errorf("port %q is not a number", args[0])
	}
	if err := validPort(port); err != nil {
		return module.CommandResult{}, err
	}
	label := ""
	if len(args) > 1 {
		label = sanitizeLabel(strings.Join(args[1:], " "), port)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.prepareLocked(host, opts); err != nil {
		return module.CommandResult{}, err
	}
	for _, e := range m.entries {
		if e.port != port {
			continue
		}
		if e.client != nil {
			return module.CommandResult{
				Message: fmt.Sprintf("Tunnel %s already exposes 127.0.0.1:%d.", e.label, e.port),
				List:    m.dialogLocked(),
			}, nil
		}
		if label != "" && label != e.label {
			if err := m.checkLabelFreeLocked(label, e); err != nil {
				return module.CommandResult{}, err
			}
			e.label = label
			if err := m.saveLocked(); err != nil {
				return module.CommandResult{}, err
			}
		}
		m.raiseLocked(e)
		return module.CommandResult{
			Message: fmt.Sprintf("Tunnel %s starting for 127.0.0.1:%d.", e.label, e.port),
			List:    m.dialogLocked(),
		}, nil
	}
	if label == "" {
		label = sanitizeLabel("", port)
	}
	if err := m.checkLabelFreeLocked(label, nil); err != nil {
		return module.CommandResult{}, err
	}
	e := &entry{id: newTunnelID(), label: label, port: port}
	m.entries = append(m.entries, e)
	if err := m.saveLocked(); err != nil {
		m.entries = m.entries[:len(m.entries)-1]
		return module.CommandResult{}, err
	}
	m.raiseLocked(e)
	return module.CommandResult{
		Message: fmt.Sprintf("Tunnel %s starting for 127.0.0.1:%d.", e.label, e.port),
		List:    m.dialogLocked(),
	}, nil
}

// runStop is /tunnel-stop <id-or-label>: stop the tunnel and
// remove its saved config. An unknown id-or-label is an
// error naming what is saved, so a typo is fixable.
func (m *Module) runStop(host module.TaskHost, opts module.StartOptions, args []string) (module.CommandResult, error) {
	if len(args) == 0 {
		return module.CommandResult{}, fmt.Errorf("usage: /tunnel-stop <id-or-label>")
	}
	want := strings.Join(args, " ")
	m.mu.Lock()
	if err := m.prepareLocked(host, opts); err != nil {
		m.mu.Unlock()
		return module.CommandResult{}, err
	}
	var found *entry
	for _, e := range m.entries {
		if e.id == want || e.label == want {
			found = e
			break
		}
	}
	if found == nil {
		known := make([]string, 0, len(m.entries))
		for _, e := range m.entries {
			known = append(known, e.label)
		}
		m.mu.Unlock()
		if len(known) == 0 {
			return module.CommandResult{}, fmt.Errorf("no tunnels to stop")
		}
		return module.CommandResult{}, fmt.Errorf("unknown tunnel %q (saved: %s)", want, strings.Join(known, ", "))
	}
	label := found.label
	client, err := m.removeLocked(found)
	m.mu.Unlock()
	stopClient(client)
	if err != nil {
		return module.CommandResult{}, err
	}
	return module.CommandResult{
		Message: fmt.Sprintf("Tunnel %s stopped; its saved config was removed.", label),
	}, nil
}

func (m *Module) checkLabelFreeLocked(label string, except *entry) error {
	for _, e := range m.entries {
		if e != except && e.label == label {
			return fmt.Errorf("label %q is already used by the tunnel for port %d", label, e.port)
		}
	}
	return nil
}

// removeLocked drops the entry and persists the removal,
// returning its client for the caller to stop outside the
// lock (Stop can wait on the reconnect loop). The config
// removal is persisted even when the entry was only saved.
func (m *Module) removeLocked(e *entry) (*gradio.Client, error) {
	client := e.client
	e.client = nil
	e.publicURL = ""
	e.lastErr = ""
	for i, have := range m.entries {
		if have == e {
			m.entries = append(m.entries[:i], m.entries[i+1:]...)
			break
		}
	}
	return client, m.saveLocked()
}

func stopClient(c *gradio.Client) {
	if c != nil {
		c.Stop()
	}
}

func (m *Module) saveLocked() error {
	configs := make([]tunnelConfig, 0, len(m.entries))
	for _, e := range m.entries {
		configs = append(configs, tunnelConfig{Label: e.label, Port: e.port})
	}
	return saveTunnelConfigs(m.configDir, configs)
}

// raiseLocked starts the entry's gradio client (one client
// per tunnel, loopback target only — the client dials
// 127.0.0.1:<port> by construction). The URL arrives on the
// callback, which refreshes the open dialog through the
// host's Activity channel.
func (m *Module) raiseLocked(e *entry) {
	if e.client != nil {
		return
	}
	e.publicURL = ""
	e.lastErr = ""
	e.startedAt = time.Now()
	var client *gradio.Client
	client = gradio.NewClient(e.port, m.options, func(st gradio.State) {
		m.onTunnelState(e, client, st)
	})
	e.client = client
	client.Start()
}

// onTunnelState folds one client state change into the entry
// and refreshes the open /tunnels dialog. A callback from a
// client that is no longer the entry's (stopped, replaced)
// is dropped.
func (m *Module) onTunnelState(e *entry, client *gradio.Client, st gradio.State) {
	m.mu.Lock()
	if e.client != client || m.byIDLocked(e.id) != e {
		m.mu.Unlock()
		return
	}
	e.publicURL = st.URL
	e.lastErr = st.Err
	dialog := m.dialogLocked()
	host := m.host
	m.mu.Unlock()
	if host != nil {
		host.Activity(module.ActivityEvent{
			ModuleID: ModuleID,
			Kind:     module.ActivityTunnel,
			List:     dialog,
		})
	}
}

// dialogLocked snapshots the /tunnels list dialog: one row
// per tunnel — label, port, host, status, last check and
// latency (absent until health checks land; shown as —,
// never faked). Enter copies a live URL or raises a saved
// config; x stops and removes.
func (m *Module) dialogLocked() *module.ListDialog {
	d := &module.ListDialog{
		Title: "Tunnels",
		Note:  "Anyone with a tunnel URL can reach that local port.",
		EmptyLines: []string{
			"No tunnels yet.",
			"",
			"Start one with /tunnel-start <port> [label] — it",
			"exposes 127.0.0.1:<port> at a temporary public",
			"https://<random>.gradio.live URL.",
		},
	}
	for _, e := range m.entries {
		row := module.ListRow{
			ID:           e.id,
			Label:        e.label,
			DeleteAction: "stop",
			DeleteLabel:  "stop",
			Info:         "last check — · latency —",
		}
		switch e.status() {
		case "up":
			row.Detail = fmt.Sprintf(":%d · up · %s", e.port, hostOf(e.publicURL))
			row.Description = e.publicURL
			row.CopyText = e.publicURL
			row.EnterLabel = "copy"
			row.Tone = module.RowToneSuccess
		case "starting":
			row.Detail = fmt.Sprintf(":%d · starting", e.port)
			row.Description = "Starting… the URL appears here when the tunnel is up."
			row.Tone = module.RowToneMuted
		case "unknown":
			row.Detail = fmt.Sprintf(":%d · unknown", e.port)
			row.Description = "Tunnel down, retrying: " + e.lastErr
			row.Tone = module.RowToneWarning
		default: // not running
			row.Detail = fmt.Sprintf(":%d · not running", e.port)
			row.Description = "not running — press Enter to raise"
			row.EnterAction = "raise"
			row.EnterLabel = "raise"
			row.Muted = true
			row.Tone = module.RowToneMuted
		}
		d.Rows = append(d.Rows, row)
	}
	return d
}

func hostOf(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Host
	}
	return rawURL
}

// newTunnelID mints a tunnel id: tun_ + 32 random bytes hex,
// the same minting as the host's module task ids. It is the
// row's reference for dialog actions and /tunnel-stop; it is
// session-local (configs persist label + port only).
func newTunnelID() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms;
		// a time-based fallback keeps the id unique enough
		// for a dialog row rather than crashing the command.
		return fmt.Sprintf("tun_%d", time.Now().UnixNano())
	}
	return "tun_" + hex.EncodeToString(b[:])
}
