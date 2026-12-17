package tunnels

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// The MCP tools: tunnel_start/list/stop/status, offered to
// connected clients through the host seam
// (module.ToolProviderModule) — the MCP server module asks
// the host for them and dispatches through it, so neither
// module imports the other and deleting either leaves the
// other working. The tunnels module serves no MCP endpoint
// of its own.
//
// Ownership is shared/global: any connected client may list,
// stop or check any tunnel, and sees every URL. A tunnel is
// machine-level infrastructure for the user's projects, not a
// client's private work, and the token is already the gate
// (a client that can call shell can do worse than stop a
// tunnel). The counterweight is visibility: started_by is on
// the record, and every start/stop leaves a green trace row
// naming the client. An unknown or already-stopped id is
// "unknown tunnel", indistinguishable from one that never
// existed.
//
// Status comes from the tunnel client's state only
// (starting/up/unknown/not running): health checks are a
// later phase, so last_check/latency_ms are absent from the
// record, never faked.

func (m *Module) Tools() []module.ModuleToolDef {
	schema := func(s string) json.RawMessage { return json.RawMessage(s) }
	return []module.ModuleToolDef{
		{
			Name:  "tunnel_start",
			Title: "Start a public tunnel",
			Description: "Expose a local dev server at a temporary public https://<random>.gradio.live URL, " +
				"so the user can review the project from a browser anywhere. The target is always " +
				"127.0.0.1:<port> on this machine — start the app first (or later; the tunnel forwards " +
				"whenever it listens). Returns the tunnel record; status is \"starting\" until the URL " +
				"arrives, so poll tunnel_status or tunnel_list for public_url. The URL changes on every " +
				"reconnect and expires in 72 h–7 d. Anyone with the URL can reach that local port — the " +
				"URL is the only barrier — and the start is visible in the user's terminal, naming you. " +
				"Starting a port that is already tunnelled returns the existing tunnel. At most 8 tunnels " +
				"run at once; a port another gopencode module listens on (the MCP server's own) is refused. " +
				"Tunnels are shared: any connected client may list or stop them.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"port":{"type":"integer","description":"The loopback port to expose, 1-65535 (the dev server's port)."},` +
				`"label":{"type":"string","description":"Optional project name for the tunnel (default localhost:<port>)."}},` +
				`"required":["port"],"additionalProperties":false}`),
			Destructive: true, OpenWorld: true,
		},
		{
			Name:  "tunnel_list",
			Title: "List public tunnels",
			Description: "Every tunnel (running and saved-but-not-running): id, label, local_port, public_url, " +
				"status (starting/up/unknown/not running), created_at, uptime_s and started_by. Shared: " +
				"you see every tunnel, whoever started it. Read-only.",
			InputSchema: schema(`{"type":"object","properties":{},"additionalProperties":false}`),
			ReadOnly:    true, Idempotent: true,
		},
		{
			Name:  "tunnel_stop",
			Title: "Stop a public tunnel",
			Description: "Stop one tunnel by id (from tunnel_start or tunnel_list) and remove its saved config. " +
				"The public URL dies at once. Shared: you may stop a tunnel another client or the user " +
				"started; the stop is visible in the user's terminal, naming you. An unknown or " +
				"already-stopped id reports \"unknown tunnel\".",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"id":{"type":"string","description":"The tunnel id from tunnel_start or tunnel_list."}},` +
				`"required":["id"],"additionalProperties":false}`),
			Destructive: true, Idempotent: true,
		},
		{
			Name:  "tunnel_status",
			Title: "Get tunnel status",
			Description: "One tunnel record by id, same shape as tunnel_list entries: status " +
				"(starting/up/unknown/not running), public_url while up, uptime and started_by. " +
				"Poll this after tunnel_start until status is \"up\". An unknown or stopped id " +
				"reports \"unknown tunnel\". Read-only.",
			InputSchema: schema(`{"type":"object","properties":{` +
				`"id":{"type":"string","description":"The tunnel id from tunnel_start or tunnel_list."}},` +
				`"required":["id"],"additionalProperties":false}`),
			ReadOnly: true, Idempotent: true,
		},
	}
}

// CallTool dispatches one tunnel tool. It runs on the serving
// module's goroutine; the manager's mutex is the only lock,
// and the visible trace goes through host.Activity, which
// never blocks.
func (m *Module) CallTool(ctx context.Context, host module.TaskHost, opts module.StartOptions, req module.ModuleToolRequest) (module.ModuleToolResult, error) {
	switch req.Name {
	case "tunnel_start":
		return m.toolStart(host, opts, req), nil
	case "tunnel_list":
		return m.toolList(host, opts, req), nil
	case "tunnel_stop":
		return m.toolStop(host, opts, req), nil
	case "tunnel_status":
		return m.toolStatus(host, opts, req), nil
	}
	return module.ModuleToolResult{}, fmt.Errorf("unknown tool: %s", req.Name)
}

// record is the wire shape of one tunnel.
type record struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	LocalPort int    `json:"local_port"`
	PublicURL string `json:"public_url"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	UptimeS   int64  `json:"uptime_s"`
	StartedBy string `json:"started_by"`
}

func (e *entry) record() record {
	uptime := int64(0)
	if e.client != nil && !e.startedAt.IsZero() {
		uptime = int64(time.Since(e.startedAt) / time.Second)
	}
	return record{
		ID:        e.id,
		Label:     e.label,
		LocalPort: e.port,
		PublicURL: e.publicURL,
		Status:    e.status(),
		CreatedAt: e.createdAt.Format(time.RFC3339),
		UptimeS:   uptime,
		StartedBy: e.startedBy,
	}
}

// toolResult is a successful tool answer: a one-line summary
// plus the record(s) as JSON text, with the same JSON as
// structured content.
func toolResult(summary string, value any) module.ModuleToolResult {
	raw, err := json.Marshal(value)
	if err != nil {
		return toolError(err.Error())
	}
	return module.ModuleToolResult{
		Text:       summary + "\n" + string(raw),
		Structured: raw,
	}
}

func toolError(message string) module.ModuleToolResult {
	return module.ModuleToolResult{Text: message, IsError: true}
}

// decodeToolArgs strictly decodes a tool's arguments object,
// like the MCP server's own tools (unknown fields refused).
func decodeToolArgs(raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("invalid arguments: %v", err)
	}
	return nil
}

func (m *Module) toolStart(host module.TaskHost, opts module.StartOptions, req module.ModuleToolRequest) module.ModuleToolResult {
	var args struct {
		Port  int    `json:"port"`
		Label string `json:"label"`
	}
	if err := decodeToolArgs(req.Args, &args); err != nil {
		return toolError(err.Error())
	}
	m.mu.Lock()
	if err := m.prepareLocked(host, opts); err != nil {
		m.mu.Unlock()
		return toolError(err.Error())
	}
	e, already, err := m.startLocked(args.Port, args.Label, req.Client)
	if err != nil {
		m.mu.Unlock()
		return toolError(err.Error())
	}
	rec := e.record()
	var ev *module.ActivityEvent
	if !already {
		event := m.traceEventLocked(startTrace(req.Client, e), req.Client)
		ev = &event
	}
	m.mu.Unlock()
	if ev != nil {
		m.post(*ev)
	}
	switch {
	case already && rec.PublicURL != "":
		return toolResult(fmt.Sprintf("Tunnel %s already exposes 127.0.0.1:%d at %s.", rec.Label, rec.LocalPort, rec.PublicURL), rec)
	case already:
		return toolResult(fmt.Sprintf("Tunnel %s already exposes 127.0.0.1:%d (status %s).", rec.Label, rec.LocalPort, rec.Status), rec)
	case rec.PublicURL != "":
		return toolResult(fmt.Sprintf("Tunnel %s is up: %s", rec.Label, rec.PublicURL), rec)
	default:
		return toolResult(fmt.Sprintf("Tunnel %s starting for 127.0.0.1:%d; poll tunnel_status for the public URL.", rec.Label, rec.LocalPort), rec)
	}
}

func (m *Module) toolList(host module.TaskHost, opts module.StartOptions, req module.ModuleToolRequest) module.ModuleToolResult {
	var args struct{}
	if err := decodeToolArgs(req.Args, &args); err != nil {
		return toolError(err.Error())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.prepareLocked(host, opts); err != nil {
		return toolError(err.Error())
	}
	records := make([]record, 0, len(m.entries))
	up := 0
	for _, e := range m.entries {
		rec := e.record()
		if rec.Status == "up" {
			up++
		}
		records = append(records, rec)
	}
	summary := fmt.Sprintf("%d tunnels (%d up).", len(records), up)
	if len(records) == 1 {
		summary = fmt.Sprintf("1 tunnel (%d up).", up)
	} else if len(records) == 0 {
		summary = "No tunnels."
	}
	return toolResult(summary, map[string]any{"tunnels": records})
}

func (m *Module) toolStop(host module.TaskHost, opts module.StartOptions, req module.ModuleToolRequest) module.ModuleToolResult {
	var args struct {
		ID string `json:"id"`
	}
	if err := decodeToolArgs(req.Args, &args); err != nil {
		return toolError(err.Error())
	}
	if strings.TrimSpace(args.ID) == "" {
		return toolError("invalid arguments: id is required")
	}
	m.mu.Lock()
	if err := m.prepareLocked(host, opts); err != nil {
		m.mu.Unlock()
		return toolError(err.Error())
	}
	e := m.byIDLocked(args.ID)
	if e == nil {
		m.mu.Unlock()
		return toolError("unknown tunnel")
	}
	id, label := e.id, e.label
	client, err := m.removeLocked(e)
	ev := m.traceEventLocked(stopTrace(req.Client, label), req.Client)
	m.mu.Unlock()
	stopClient(client)
	if err != nil {
		return toolError(err.Error())
	}
	m.post(ev)
	return toolResult(fmt.Sprintf("Tunnel %s stopped.", label), map[string]any{
		"id": id, "label": label, "stopped": true,
	})
}

func (m *Module) toolStatus(host module.TaskHost, opts module.StartOptions, req module.ModuleToolRequest) module.ModuleToolResult {
	var args struct {
		ID string `json:"id"`
	}
	if err := decodeToolArgs(req.Args, &args); err != nil {
		return toolError(err.Error())
	}
	if strings.TrimSpace(args.ID) == "" {
		return toolError("invalid arguments: id is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.prepareLocked(host, opts); err != nil {
		return toolError(err.Error())
	}
	e := m.byIDLocked(args.ID)
	if e == nil {
		return toolError("unknown tunnel")
	}
	rec := e.record()
	summary := fmt.Sprintf("Tunnel %s is %s.", rec.Label, rec.Status)
	if rec.PublicURL != "" {
		summary = fmt.Sprintf("Tunnel %s is up: %s", rec.Label, rec.PublicURL)
	}
	return toolResult(summary, rec)
}
