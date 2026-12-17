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
// internal/gradio client, and the tunnel tools reach MCP
// clients through the host seam, tools.go).
//
// A tunnel is a public URL to a local port, so starting one
// is always explicit: /tunnel-start, Enter on a saved config
// in /tunnels, or a connected MCP client's tunnel_start.
// Nothing auto-raises on startup, on /start-mcp or anywhere
// else, and /stop-mcp does not stop project tunnels (the MCP
// server's own tunnel is separate; rotating its token does
// not stop them either). The target is always
// 127.0.0.1:<port>, never a LAN address or hostname, and a
// port another gopencode module is listening on (the MCP
// server's listener) is refused: forwarding it would publish
// that module's endpoint outside its management. At most 8
// tunnels run at once. Anyone with the URL reaches the app —
// the URL is the only barrier — so the dialog says so, the
// strip shows only the host, and every start/stop leaves a
// green trace row naming the actor (the client, or "user").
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

// maxTunnels caps concurrent running tunnels: each costs one
// tunnel-request and one TLS+yamux session against Gradio's
// share infrastructure, and a handful of projects is the use.
const maxTunnels = 8

// userActor is the trace/record actor for slash commands and
// dialog actions: the local user, named as such.
var userActor = module.ClientInfo{Name: "user"}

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
	createdAt time.Time      // when the entry first appeared this session
	startedAt time.Time      // when the current raise started
	startedBy string         // actor name of the current/last raise ("" never raised)
	actor     module.ClientInfo
	// announcedURL is the public URL last traced as up, so a
	// reconnect landing on a new URL traces once and a drop
	// traces once; "" while down or never up.
	announcedURL string
}

// status is the entry's state, from the client's state only:
// not running (saved only), starting (client up, no URL yet),
// up (URL live), or unknown (the client reports a failure and
// is retrying with backoff — health checks that distinguish a
// dead app from a dead tunnel are a later phase, so nothing
// here pretends to know more, and no last-check or latency is
// ever faked).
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
	// deniedPorts is the last dispatch's snapshot of ports
	// other modules listen on (StartOptions.ModuleListenPorts):
	// the deny list a start is checked against.
	deniedPorts []int

	// options are the gradio client's injectable edges; the
	// zero value is the production Gradio endpoint. Tests
	// point it at a fake share server.
	options gradio.Options
}

var (
	_ module.ListModule         = (*Module)(nil)
	_ module.ClosableModule     = (*Module)(nil)
	_ module.ToolProviderModule = (*Module)(nil)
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
		return module.CommandResult{List: m.dialogLocked(), Strip: m.stripLocked()}, nil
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
		if err := m.prepareLocked(host, opts); err != nil {
			m.mu.Unlock()
			return module.CommandResult{}, err
		}
		e := m.byIDLocked(rowID)
		if e == nil {
			m.mu.Unlock()
			return module.CommandResult{}, fmt.Errorf("unknown tunnel")
		}
		if e.client != nil {
			result := module.CommandResult{
				Message: fmt.Sprintf("Tunnel %s already exposes 127.0.0.1:%d.", e.label, e.port),
				List:    m.dialogLocked(),
				Strip:   m.stripLocked(),
			}
			m.mu.Unlock()
			return result, nil
		}
		if err := m.checkStartableLocked(e.port); err != nil {
			m.mu.Unlock()
			return module.CommandResult{}, err
		}
		m.raiseLocked(e, userActor)
		result := module.CommandResult{
			Message: fmt.Sprintf("Tunnel %s starting for 127.0.0.1:%d.", e.label, e.port),
			List:    m.dialogLocked(),
			Strip:   m.stripLocked(),
		}
		ev := m.traceEventLocked(startTrace(userActor, e), userActor)
		m.mu.Unlock()
		m.post(ev)
		return result, nil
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
		result := module.CommandResult{
			Message: fmt.Sprintf("Tunnel %s stopped; its saved config was removed.", label),
			List:    m.dialogLocked(),
			Strip:   m.stripLocked(),
		}
		ev := m.traceEventLocked(stopTrace(userActor, label), userActor)
		m.mu.Unlock()
		stopClient(client)
		if err != nil {
			return module.CommandResult{}, err
		}
		m.post(ev)
		return result, nil
	}
	return module.CommandResult{}, fmt.Errorf("unknown tunnel action %q", action)
}

// Close stops every tunnel (module disable, quit). Saved
// configs stay: re-enabling or relaunching shows them muted
// for a one-keypress re-raise. Idempotent. /stop-mcp never
// reaches here: the MCP server's lifecycle is its own.
func (m *Module) Close(ctx context.Context) error {
	m.mu.Lock()
	var clients []*gradio.Client
	for _, e := range m.entries {
		if e.client != nil {
			clients = append(clients, e.client)
			e.client = nil
			e.publicURL = ""
			e.lastErr = ""
			e.announcedURL = ""
		}
	}
	strip := m.stripLocked()
	host := m.host
	m.mu.Unlock()
	if len(clients) > 0 {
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
	}
	if host != nil {
		ev := module.ActivityEvent{ModuleID: ModuleID, Kind: module.ActivityTunnel, Strip: strip}
		if len(clients) > 0 {
			ev.Trace = fmt.Sprintf("user stopped all tunnels (%d).", len(clients))
			ev.TraceActor = userActor
		}
		host.Activity(ev)
	}
	return nil
}

// prepareLocked records the host/config dir, refreshes the
// deny-list snapshot, and loads the saved configs on first
// use. Nothing is raised: loaded configs are muted until
// explicitly started.
func (m *Module) prepareLocked(host module.TaskHost, opts module.StartOptions) error {
	m.host = host
	m.deniedPorts = append([]int(nil), opts.ModuleListenPorts...)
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
	now := time.Now()
	for _, cfg := range configs {
		m.entries = append(m.entries, &entry{id: newTunnelID(), label: cfg.Label, port: cfg.Port, createdAt: now})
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

func (m *Module) runningLocked() int {
	n := 0
	for _, e := range m.entries {
		if e.client != nil {
			n++
		}
	}
	return n
}

func (m *Module) byIDLocked(id string) *entry {
	for _, e := range m.entries {
		if e.id == id {
			return e
		}
	}
	return nil
}

// checkDeniedLocked refuses a port another module is
// listening on (the MCP server's listener above all):
// forwarding it would publish that module's endpoint under a
// second public URL, outside its management.
func (m *Module) checkDeniedLocked(port int) error {
	for _, denied := range m.deniedPorts {
		if port == denied {
			return fmt.Errorf("port %d is used by another gopencode module and cannot be exposed through a tunnel", port)
		}
	}
	return nil
}

// checkStartableLocked is the validation a fresh raise must
// pass: not a denied port, and under the concurrent cap.
func (m *Module) checkStartableLocked(port int) error {
	if err := m.checkDeniedLocked(port); err != nil {
		return err
	}
	if m.runningLocked() >= maxTunnels {
		return fmt.Errorf("tunnel limit reached (%d concurrent tunnels); stop one first (/tunnel-stop or tunnel_stop)", maxTunnels)
	}
	return nil
}

// startLocked is the one start path (slash command and MCP
// tool alike): validate, then raise. Starting an
// already-running port returns the existing entry
// (alreadyRunning) instead of minting a second URL to the
// same app; starting a saved port re-raises it under its
// saved label unless a new label is given; a new port
// persists its config before raising, and a failed persist
// rolls the entry back. The caller traces a fresh raise.
func (m *Module) startLocked(port int, label string, actor module.ClientInfo) (e *entry, alreadyRunning bool, err error) {
	if err := validPort(port); err != nil {
		return nil, false, err
	}
	if err := m.checkDeniedLocked(port); err != nil {
		return nil, false, err
	}
	for _, have := range m.entries {
		if have.port != port {
			continue
		}
		if have.client != nil {
			return have, true, nil
		}
		if err := m.checkStartableLocked(port); err != nil {
			return nil, false, err
		}
		if label != "" {
			label = sanitizeLabel(label, port)
			if label != have.label {
				if err := m.checkLabelFreeLocked(label, have); err != nil {
					return nil, false, err
				}
				have.label = label
				if err := m.saveLocked(); err != nil {
					return nil, false, err
				}
			}
		}
		m.raiseLocked(have, actor)
		return have, false, nil
	}
	if err := m.checkStartableLocked(port); err != nil {
		return nil, false, err
	}
	label = sanitizeLabel(label, port)
	if err := m.checkLabelFreeLocked(label, nil); err != nil {
		return nil, false, err
	}
	e = &entry{id: newTunnelID(), label: label, port: port, createdAt: time.Now()}
	m.entries = append(m.entries, e)
	if err := m.saveLocked(); err != nil {
		m.entries = m.entries[:len(m.entries)-1]
		return nil, false, err
	}
	m.raiseLocked(e, actor)
	return e, false, nil
}

// runStart is /tunnel-start <port> [label]: raise the tunnel
// and open the dialog on it.
func (m *Module) runStart(host module.TaskHost, opts module.StartOptions, args []string) (module.CommandResult, error) {
	if len(args) == 0 {
		return module.CommandResult{}, fmt.Errorf("usage: /tunnel-start <port> [label]")
	}
	port, err := strconv.Atoi(args[0])
	if err != nil {
		return module.CommandResult{}, fmt.Errorf("port %q is not a number", args[0])
	}
	label := ""
	if len(args) > 1 {
		label = strings.Join(args[1:], " ")
	}

	m.mu.Lock()
	if err := m.prepareLocked(host, opts); err != nil {
		m.mu.Unlock()
		return module.CommandResult{}, err
	}
	e, already, err := m.startLocked(port, label, userActor)
	if err != nil {
		m.mu.Unlock()
		return module.CommandResult{}, err
	}
	message := fmt.Sprintf("Tunnel %s starting for 127.0.0.1:%d.", e.label, e.port)
	if already {
		message = fmt.Sprintf("Tunnel %s already exposes 127.0.0.1:%d.", e.label, e.port)
	}
	result := module.CommandResult{Message: message, List: m.dialogLocked(), Strip: m.stripLocked()}
	var ev *module.ActivityEvent
	if !already {
		event := m.traceEventLocked(startTrace(userActor, e), userActor)
		ev = &event
	}
	m.mu.Unlock()
	if ev != nil {
		m.post(*ev)
	}
	return result, nil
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
	result := module.CommandResult{
		Message: fmt.Sprintf("Tunnel %s stopped; its saved config was removed.", label),
		Strip:   m.stripLocked(),
	}
	ev := m.traceEventLocked(stopTrace(userActor, label), userActor)
	m.mu.Unlock()
	stopClient(client)
	if err != nil {
		return module.CommandResult{}, err
	}
	m.post(ev)
	return result, nil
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
	e.announcedURL = ""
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
// per tunnel, own tunnel-request and random subdomain,
// loopback target only — the client dials 127.0.0.1:<port>
// by construction) and records who raised it. The URL
// arrives on the callback, which refreshes the open dialog
// through the host's Activity channel. Callers validate
// first (checkStartableLocked).
func (m *Module) raiseLocked(e *entry, actor module.ClientInfo) {
	if e.client != nil {
		return
	}
	e.publicURL = ""
	e.lastErr = ""
	e.announcedURL = ""
	e.startedAt = time.Now()
	e.actor = actor
	e.startedBy = actorName(actor)
	var client *gradio.Client
	client = gradio.NewClient(e.port, m.options, func(st gradio.State) {
		m.onTunnelState(e, client, st)
	})
	e.client = client
	client.Start()
}

// onTunnelState folds one client state change into the entry
// and refreshes the open /tunnels dialog and the strip. A URL
// landing (first raise or a reconnect's new URL) traces once,
// naming who started the tunnel; a URL dropping traces once.
// A callback from a client that is no longer the entry's
// (stopped, replaced) is dropped.
func (m *Module) onTunnelState(e *entry, client *gradio.Client, st gradio.State) {
	m.mu.Lock()
	if e.client != client || m.byIDLocked(e.id) != e {
		m.mu.Unlock()
		return
	}
	e.publicURL = st.URL
	e.lastErr = st.Err
	ev := module.ActivityEvent{
		ModuleID: ModuleID,
		Kind:     module.ActivityTunnel,
		List:     m.dialogLocked(),
		Strip:    m.stripLocked(),
	}
	switch {
	case st.URL != "" && st.URL != e.announcedURL:
		e.announcedURL = st.URL
		ev.Trace = fmt.Sprintf("Tunnel %s is up: %s", e.label, st.URL)
		ev.TraceActor = e.actor
	case st.URL == "" && e.announcedURL != "":
		e.announcedURL = ""
		ev.Trace = fmt.Sprintf("Tunnel %s is down: %s (retrying).", e.label, st.Err)
		ev.TraceActor = e.actor
	}
	m.mu.Unlock()
	m.post(ev)
}

// post sends one activity event to the host, if one is known.
// Activity never blocks.
func (m *Module) post(ev module.ActivityEvent) {
	m.mu.Lock()
	host := m.host
	m.mu.Unlock()
	if host != nil {
		host.Activity(ev)
	}
}

// traceEventLocked builds the green-trace event for a
// start/stop, carrying the fresh strip summary with it.
func (m *Module) traceEventLocked(trace string, actor module.ClientInfo) module.ActivityEvent {
	return module.ActivityEvent{
		ModuleID:   ModuleID,
		Kind:       module.ActivityTunnel,
		Trace:      trace,
		TraceActor: actor,
		Strip:      m.stripLocked(),
	}
}

func startTrace(actor module.ClientInfo, e *entry) string {
	return fmt.Sprintf("%s started tunnel %s for 127.0.0.1:%d.", actorName(actor), e.label, e.port)
}

func stopTrace(actor module.ClientInfo, label string) string {
	return fmt.Sprintf("%s stopped tunnel %s.", actorName(actor), label)
}

// actorName is the display/record name of an actor: the
// client's reported name, or "user" for the local user.
func actorName(actor module.ClientInfo) string {
	if strings.TrimSpace(actor.Name) == "" {
		return "user"
	}
	return sanitizeLabel(actor.Name, 0)
}

// stripLocked is the strip summary while any tunnel is
// running: count, then label + state glyph + public host
// per tunnel — host only, never the full URL (the URL is
// the secret). "" (no row) when nothing runs.
func (m *Module) stripLocked() *string {
	var parts []string
	for _, e := range m.entries {
		if e.client == nil {
			continue
		}
		switch e.status() {
		case "up":
			parts = append(parts, fmt.Sprintf("%s ↑ %s", e.label, hostOf(e.publicURL)))
		case "unknown":
			parts = append(parts, e.label+" ↓")
		default:
			parts = append(parts, e.label+" …")
		}
	}
	strip := ""
	if len(parts) > 0 {
		noun := "tunnels"
		if len(parts) == 1 {
			noun = "tunnel"
		}
		strip = fmt.Sprintf("%d %s · %s", len(parts), noun, strings.Join(parts, " · "))
	}
	return &strip
}

// dialogLocked snapshots the /tunnels list dialog: one row
// per tunnel — label, port, host, status, who started it,
// last check and latency (absent until health checks land;
// shown as —, never faked). Enter copies a live URL or
// raises a saved config; x stops and removes.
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
		if e.startedBy != "" {
			row.Info = "started by " + e.startedBy + " · " + row.Info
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
	// Never fall back to the full URL: the strip and dialog
	// detail show the host only.
	host := strings.TrimPrefix(strings.TrimPrefix(rawURL, "https://"), "http://")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	return host
}

// newTunnelID mints a tunnel id: tun_ + 32 random bytes hex,
// the same minting as the host's module task ids. It is the
// client's only reference for tunnel_stop/tunnel_status and
// the row's reference for dialog actions; it is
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
