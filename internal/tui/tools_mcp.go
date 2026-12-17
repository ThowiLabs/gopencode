// Package tui — Fase D, parte 1: cliente MCP.
//
// Qué es opencode aquí (anomalyco/opencode, rama dev, clonado en
// /tmp/opencode-original):
//
//   - Config: `mcp.servers` en opencode.json — cada servidor es
//     `local` ({type:"local", command:[bin, args...], cwd?,
//     environment?, disabled?, timeout?}) o `remote`
//     ({type:"remote", url, headers?, oauth?})
//     (packages/schema/src/config/mcp.ts, packages/schema/src/mcp.ts;
//     packages/core/src/config/plugin/mcp.ts fusiona los documentos
//     de config en ese mapa). gopencode no tiene opencode.json: los
//     servidores se guardan en settings.json bajo "mcpServers" con
//     exactamente ese mismo shape (loadAdvancedSettingsDoc, prefs.go).
//   - Transporte stdio: JSON-RPC 2.0 con mensajes delimitados por
//     newline (packages/core/src/mcp/stdio.ts — su propio transporte
//     en vez del StdioClientTransport del SDK, con cap de 16 MiB por
//     frame y stderr drenado a log). El cliente es el SDK oficial
//     @modelcontextprotocol/client 2.4.0 (packages/core/src/mcp/
//     client.ts): initialize con negociación de versión de protocolo
//     ("legacy" hasta 2025-11-25, "auto" prueba 2026-07-28 y cae a
//     legacy), notifications/initialized, tools/list, tools/call,
//     resources/list, resources/read, ping. Timeouts por defecto:
//     startup 30 s, catálogo 30 s, ejecución 12 h.
//   - Exposición: cada herramienta del servidor se registra como
//     herramienta propia del agente con nombre
//     `<servidor>_<herramienta>` (namespace normalizado, puntos a
//     "_": tool/runtime.ts effectiveName/normalizedName), descripción
//     e inputSchema tal cual los declara el servidor, y permiso con
//     action = ese nombre y resource "*"
//     (packages/core/src/tool/mcp.ts). Además hay herramientas
//     estáticas list_mcp_resources / read_mcp_resource
//     (tool/plugin/mcp-resource.ts) y list_mcp_events
//     (tool/plugin/mcp-events.ts).
//
// Qué implementa gopencode (Go puro, solo stdlib):
//
//   - Cliente JSON-RPC 2.0 por stdio con el mismo framing NDJSON,
//     initialize (protocolo "2025-11-25", el legacy que todo
//     servidor MCP habla), notifications/initialized, tools/list,
//     tools/call, resources/list, resources/read, ping. Sin SDK:
//     el handshake y el framing están implementados a mano.
//   - Transporte remoto (Streamable HTTP) mínimo: POST JSON-RPC y
//     respuesta SSE o JSON único. Sin OAuth (opencode lo resuelve
//     con flujo de navegador; gopencode no tiene ese flujo).
//   - Registro dinámico: las herramientas MCP solo se conocen en
//     tiempo de ejecución, así que no van por registerTool. El
//     executor las resuelve en el default de Execute (tools.go)
//     contra un registro perezoso con caché por proceso: la primera
//     vez que se necesitan se leen de la config, se arrancan los
//     servidores en paralelo (timeout acotado) y se hace tools/list.
//     agentToolsForMode añade sus declaraciones cuando hay
//     servidores configurados, así el modelo puede llamarlas.
//   - list_mcp_resources y read_mcp_resource sí son estáticas
//     (registerTool, init()).
//
// Qué queda fuera, con honestidad:
//   - list_mcp_events (opencode): los eventos MCP son una extensión
//     en borrador que exige protocolo 2026-07-28 y suscripciones
//     push; el cliente de gopencode negocia legacy y no hay
//     automatizaciones que los consuman. No se finge.
//   - Recarga de config en caliente (opencode recarga al cambiar
//     opencode.json): gopencode lee la config al primer uso y la
//     cachea; cambiar settings.json exige reiniciar.
//   - OAuth para servidores remotos (ver arriba).
//   - Ciclo de vida al salir: los servidores MCP viven lo que dura
//     el proceso gopencode — no hay hook de salida en esta fase
//     (model.go está fuera del alcance del contrato) — igual que el
//     shell persistente, cuyo close() tampoco se llama al terminar
//     el turno. Los tests cierran explícitamente.

package tui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/mcpproto"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- config ---------------------------------------------------------------

// mcpServerConfig is one MCP server as stored in settings.json
// under "mcpServers" — opencode's shape (schema/config/mcp.ts):
// local servers carry command as [binary, args...]; remote ones
// carry a URL. "disabled" servers are skipped, like opencode.
type mcpServerConfig struct {
	Type        string            `json:"type"` // "local" (default) or "remote"
	Command     []string          `json:"command,omitempty"`
	Cwd         string            `json:"cwd,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Disabled    bool              `json:"disabled,omitempty"`
}

// loadMCPServerConfigs reads the "mcpServers" map from
// settings.json (same doc as the advanced settings). A missing or
// damaged file behaves like an empty map, like prefs.go.
func loadMCPServerConfigs() map[string]mcpServerConfig {
	doc := loadAdvancedSettingsDoc()
	raw, ok := doc["mcpServers"].(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]mcpServerConfig{}
	for name, v := range raw {
		data, err := json.Marshal(v)
		if err != nil {
			continue
		}
		var cfg mcpServerConfig
		if err := json.Unmarshal(data, &cfg); err != nil {
			continue
		}
		if cfg.Type == "" {
			cfg.Type = "local"
		}
		out[name] = cfg
	}
	return out
}

// --- JSON-RPC 2.0 over stdio (NDJSON) --------------------------------------

// The wire types live in internal/mcpproto, shared with the MCP
// server module so client and server speak one dialect.
type mcpRPCMessage = mcpproto.Message
type mcpRPCError = mcpproto.Error

// mcpStdioClient is one MCP server process spoken to over stdio.
// It mirrors opencode's McpStdio transport: newline-delimited
// JSON-RPC, a reader goroutine matching responses to pending
// requests by id, stderr drained so a chatty server cannot stall
// on a full pipe, and a 16 MiB cap per frame.
type mcpStdioClient struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr strings.Builder // tail, for the "process exited" error

	mu      sync.Mutex
	nextID  int64
	pending map[string]chan mcpRPCMessage
	closed  bool
	done    chan struct{} // closed when the reader goroutine exits
	// notify receives server->client notifications (tools/list_changed
	// and the like). Nobody consumes them yet; the channel is
	// drained so the reader never blocks.
	notifyCh chan mcpRPCMessage
}

// mcpMaxFrameBytes is opencode's 16 MiB frame cap (stdio.ts).
const mcpMaxFrameBytes = 16 * 1024 * 1024

// startMCPStdioClient launches a local MCP server process and
// returns a client speaking to it. The child's environment is the
// host's plus the configured variables (opencode merges the host
// env in, extendEnv: true).
func startMCPStdioClient(name string, cfg mcpServerConfig, workdir string) (*mcpStdioClient, error) {
	if len(cfg.Command) == 0 {
		return nil, fmt.Errorf("MCP server %q: empty command", name)
	}
	cmd := exec.Command(cfg.Command[0], cfg.Command[1:]...)
	if cfg.Cwd != "" {
		dir := cfg.Cwd
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(workdir, dir)
		}
		cmd.Dir = dir
	} else {
		cmd.Dir = workdir
	}
	cmd.Env = os.Environ()
	for k, v := range cfg.Environment {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("MCP server %q: could not start %q: %w", name, cfg.Command[0], err)
	}
	c := &mcpStdioClient{
		name:    name,
		cmd:     cmd,
		stdin:   stdin,
		pending: map[string]chan mcpRPCMessage{},
		done:    make(chan struct{}),
		notifyCh: make(chan mcpRPCMessage, 16),
	}
	go c.drainStderr(stderr)
	go c.readLoop(stdout)
	return c, nil
}

// drainStderr copies the server's stderr into a tail buffer (the
// last 1000 bytes, like opencode's STDERR_TAIL) so the exit error
// can name the cause, and so the pipe never fills up.
func (c *mcpStdioClient) drainStderr(r io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.mu.Lock()
			c.stderr.Write(buf[:n])
			if c.stderr.Len() > 1000 {
				s := c.stderr.String()
				c.stderr.Reset()
				c.stderr.WriteString(s[len(s)-1000:])
			}
			c.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// readLoop reads newline-delimited JSON-RPC messages and routes
// them: responses to the pending request's channel, notifications
// to c.notifyCh, server->client requests answered with "method not
// found" (except ping, answered with an empty result — the MCP
// spec's liveness check).
func (c *mcpStdioClient) readLoop(r io.Reader) {
	defer close(c.done)
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			if len(line) > mcpMaxFrameBytes {
				c.failAll(fmt.Errorf("MCP server %q wrote more than 16 MiB without a message boundary", c.name))
				return
			}
			c.handleLine(strings.TrimRight(line, "\r\n"))
		}
		if err != nil {
			c.failAll(fmt.Errorf("MCP server %q closed its stdout", c.name))
			return
		}
	}
}

func (c *mcpStdioClient) handleLine(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	var msg mcpRPCMessage
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		return // a garbage line is ignored, like opencode's deserialize failure path
	}
	if msg.Method != "" && len(msg.ID) > 0 {
		// Server -> client request.
		if msg.Method == "ping" {
			_ = c.sendRaw(mcpRPCMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage("{}")})
			return
		}
		_ = c.sendRaw(mcpRPCMessage{JSONRPC: "2.0", ID: msg.ID, Error: &mcpRPCError{Code: -32601, Message: "Method not found"}})
		return
	}
	if msg.Method != "" {
		select {
		case c.notifyCh <- msg:
		default:
		}
		return
	}
	if len(msg.ID) == 0 {
		return
	}
	c.mu.Lock()
	ch, ok := c.pending[string(msg.ID)]
	delete(c.pending, string(msg.ID))
	c.mu.Unlock()
	if ok {
		ch <- msg
	}
}

func (c *mcpStdioClient) failAll(err error) {
	c.mu.Lock()
	pending := c.pending
	c.pending = map[string]chan mcpRPCMessage{}
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- mcpRPCMessage{Error: &mcpRPCError{Code: -32000, Message: err.Error()}}
	}
}

// sendRaw writes one JSON-RPC message (newline-terminated).
func (c *mcpStdioClient) sendRaw(msg mcpRPCMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("MCP server %q: connection closed", c.name)
	}
	_, err = c.stdin.Write(data)
	return err
}

// call sends one request and waits for its response (or the
// context / a closed connection). The result is the raw result
// JSON, for the caller to decode.
func (c *mcpStdioClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := fmt.Sprintf("%d", c.nextID)
	ch := make(chan mcpRPCMessage, 1)
	// The pending key is the id as it appears on the wire (a
	// JSON string, quotes included): the server echoes it
	// verbatim, so the response must match the same bytes.
	idJSON, _ := json.Marshal(id)
	c.pending[string(idJSON)] = ch
	c.mu.Unlock()

	var rawParams json.RawMessage
	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		rawParams = data
	}
	if err := c.sendRaw(mcpRPCMessage{JSONRPC: "2.0", ID: idJSON, Method: method, Params: rawParams}); err != nil {
		c.mu.Lock()
		delete(c.pending, string(idJSON))
		c.mu.Unlock()
		return nil, err
	}
	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, string(idJSON))
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("MCP server %q exited: %s", c.name, strings.TrimSpace(c.stderr.String()))
	case msg := <-ch:
		if msg.Error != nil {
			return nil, msg.Error
		}
		return msg.Result, nil
	}
}

// notify sends a JSON-RPC notification (no id, no reply).
func (c *mcpStdioClient) notify(ctx context.Context, method string, params any) error {
	var rawParams json.RawMessage
	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = data
	}
	return c.sendRaw(mcpRPCMessage{JSONRPC: "2.0", Method: method, Params: rawParams})
}

// close terminates the server process: close stdin, wait up to
// 2 s for a graceful exit (opencode's CLOSE_GRACE), then SIGKILL.
// No orphan is left behind.
func (c *mcpStdioClient) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	_ = c.stdin.Close()
	done := make(chan struct{})
	go func() {
		_ = c.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		<-done
	}
}

// --- MCP protocol over the client ------------------------------------------

// mcpProtocolVersion is the legacy revision every MCP server
// speaks (opencode's "legacy" mode negotiates up to 2025-11-25).
const mcpProtocolVersion = mcpproto.LatestVersion

// mcpClientVersion is reported in initialize's clientInfo, like
// opencode's {name: "opencode", version: "unknown"}.
const mcpClientVersion = "0.1.0"

// initialize runs the MCP handshake: initialize with our protocol
// version and client info, then notifications/initialized. The
// server answers with its own protocolVersion and capabilities.
func (c *mcpStdioClient) initialize(ctx context.Context) error {
	result, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "gopencode", "version": mcpClientVersion},
	})
	if err != nil {
		return fmt.Errorf("MCP server %q: initialize failed: %w", c.name, err)
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(result, &init)
	// A server that answers initialize at all is usable; the
	// negotiated version is informational (we only speak the
	// legacy methods, which every revision supports).
	if err := c.notify(ctx, "notifications/initialized", nil); err != nil {
		return fmt.Errorf("MCP server %q: initialized notification failed: %w", c.name, err)
	}
	return nil
}

// ping is the MCP liveness check (an empty request).
func (c *mcpStdioClient) ping(ctx context.Context) error {
	_, err := c.call(ctx, "ping", nil)
	return err
}

// --- MCP tool / resource shapes --------------------------------------------

// mcpTool is one tool a server lists, tagged with its server
// (opencode's Mcp.Tool); mcpToolResult is the result of
// tools/call (opencode's tool/mcp.ts joins the text parts and
// fails the call when isError is set). Both are the shared
// mcpproto shapes.
type mcpTool = mcpproto.Tool
type mcpToolResult = mcpproto.ToolResult
type mcpContentPart = mcpproto.ContentPart

// listTools asks the server for its tools (tools/list).
func (c *mcpStdioClient) listTools(ctx context.Context) ([]mcpTool, error) {
	result, err := c.call(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}
	var list struct {
		Tools []mcpTool `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		return nil, fmt.Errorf("MCP server %q: bad tools/list result: %w", c.name, err)
	}
	for i := range list.Tools {
		list.Tools[i].Server = c.name
	}
	return list.Tools, nil
}

// callTool runs one tool (tools/call) and returns its result.
func (c *mcpStdioClient) callTool(ctx context.Context, name string, args map[string]any) (*mcpToolResult, error) {
	result, err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if err != nil {
		return nil, err
	}
	var res mcpToolResult
	if err := json.Unmarshal(result, &res); err != nil {
		return nil, fmt.Errorf("MCP server %q: bad tools/call result: %w", c.name, err)
	}
	return &res, nil
}

// mcpResource is one resource a server lists (schema/mcp.ts).
type mcpResource struct {
	Server      string `json:"server"`
	Name        string `json:"name"`
	URI         string `json:"uri"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

type mcpResourceTemplate struct {
	Server      string `json:"server"`
	Name        string `json:"name"`
	URITemplate string `json:"uriTemplate"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// listResources asks for resources/list and
// resources/templates/list, tagged with this server.
func (c *mcpStdioClient) listResources(ctx context.Context) ([]mcpResource, []mcpResourceTemplate, error) {
	result, err := c.call(ctx, "resources/list", nil)
	if err != nil {
		return nil, nil, err
	}
	var list struct {
		Resources []mcpResource `json:"resources"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		return nil, nil, fmt.Errorf("MCP server %q: bad resources/list result: %w", c.name, err)
	}
	for i := range list.Resources {
		list.Resources[i].Server = c.name
	}
	result, err = c.call(ctx, "resources/templates/list", nil)
	if err != nil {
		// Templates are optional; a server that does not know
		// the method still has resources.
		return list.Resources, nil, nil
	}
	var templates struct {
		ResourceTemplates []mcpResourceTemplate `json:"resourceTemplates"`
	}
	if err := json.Unmarshal(result, &templates); err != nil {
		return list.Resources, nil, nil
	}
	for i := range templates.ResourceTemplates {
		templates.ResourceTemplates[i].Server = c.name
	}
	return list.Resources, templates.ResourceTemplates, nil
}

// readResource asks for resources/read of one URI.
func (c *mcpStdioClient) readResource(ctx context.Context, uri string) (json.RawMessage, error) {
	return c.call(ctx, "resources/read", map[string]any{"uri": uri})
}

// --- remote transport (Streamable HTTP, minimal) ----------------------------

// mcpHTTPClient speaks MCP over Streamable HTTP: POST the JSON-RPC
// message and read the response, which is either a single JSON
// object or an SSE stream of `data:` JSON lines (the 2025-03-26
// Streamable HTTP transport). No OAuth: a remote server that
// needs it fails with a clear error telling the user to sign in
// from opencode (gopencode has no browser auth flow for MCP).
type mcpHTTPClient struct {
	name    string
	url     string
	headers map[string]string
	client  *http.Client
	mu      sync.Mutex
	nextID  int64
	// sessionID is the Mcp-Session-Id the server issued at
	// initialize (Streamable HTTP session management); it rides
	// on every later request. protocolVersion is the negotiated
	// revision, sent as MCP-Protocol-Version once known.
	sessionID       string
	protocolVersion string
}

func (c *mcpHTTPClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()
	var rawParams json.RawMessage
	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		rawParams = data
	}
	body, err := json.Marshal(mcpRPCMessage{JSONRPC: "2.0", ID: json.RawMessage(fmt.Sprintf("%d", id)), Method: method, Params: rawParams})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	c.mu.Lock()
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	if c.protocolVersion != "" {
		req.Header.Set("MCP-Protocol-Version", c.protocolVersion)
	}
	c.mu.Unlock()
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("MCP server %q: HTTP request failed: %w", c.name, err)
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.mu.Unlock()
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("MCP server %q: needs authentication (HTTP 401) — remote MCP OAuth is not supported by gopencode; sign in from opencode", c.name)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("MCP server %q: HTTP %d", c.name, resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	// SSE stream: take the last `data:` line that carries a
	// result (the response message); a single JSON body is used
	// as-is.
	var last json.RawMessage
	ctype := resp.Header.Get("Content-Type")
	if strings.Contains(ctype, "text/event-stream") {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "data:") {
				last = json.RawMessage(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
	} else {
		last = data
	}
	if len(last) == 0 {
		return nil, fmt.Errorf("MCP server %q: empty response", c.name)
	}
	var msg mcpRPCMessage
	if err := json.Unmarshal(last, &msg); err != nil {
		return nil, fmt.Errorf("MCP server %q: bad response: %w", c.name, err)
	}
	if msg.Error != nil {
		return nil, msg.Error
	}
	return msg.Result, nil
}

// mcpRemoteAdapter adapts the HTTP client to the stdio client's
// protocol methods (initialize/listTools/callTool/...), so the
// registry above it does not care which transport a server uses.
type mcpRemoteAdapter struct {
	http *mcpHTTPClient
	name string
}

// notify posts a JSON-RPC notification (no id, no response
// expected): notifications/initialized after the handshake.
func (c *mcpHTTPClient) notify(ctx context.Context, method string) error {
	body, err := json.Marshal(mcpRPCMessage{JSONRPC: "2.0", Method: method})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	c.mu.Lock()
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	if c.protocolVersion != "" {
		req.Header.Set("MCP-Protocol-Version", c.protocolVersion)
	}
	c.mu.Unlock()
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("MCP server %q: HTTP request failed: %w", c.name, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("MCP server %q: HTTP %d", c.name, resp.StatusCode)
	}
	return nil
}

func (a *mcpRemoteAdapter) initialize(ctx context.Context) error {
	result, err := a.http.call(ctx, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "gopencode", "version": mcpClientVersion},
	})
	if err != nil {
		return err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(result, &init)
	if init.ProtocolVersion != "" {
		a.http.mu.Lock()
		a.http.protocolVersion = init.ProtocolVersion
		a.http.mu.Unlock()
	}
	return a.http.notify(ctx, "notifications/initialized")
}

func (a *mcpRemoteAdapter) ping(ctx context.Context) error {
	_, err := a.http.call(ctx, "ping", nil)
	return err
}

func (a *mcpRemoteAdapter) listTools(ctx context.Context) ([]mcpTool, error) {
	result, err := a.http.call(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}
	var list struct {
		Tools []mcpTool `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		return nil, err
	}
	for i := range list.Tools {
		list.Tools[i].Server = a.name
	}
	return list.Tools, nil
}

func (a *mcpRemoteAdapter) callTool(ctx context.Context, name string, args map[string]any) (*mcpToolResult, error) {
	result, err := a.http.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return nil, err
	}
	var res mcpToolResult
	if err := json.Unmarshal(result, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (a *mcpRemoteAdapter) listResources(ctx context.Context) ([]mcpResource, []mcpResourceTemplate, error) {
	result, err := a.http.call(ctx, "resources/list", nil)
	if err != nil {
		return nil, nil, err
	}
	var list struct {
		Resources []mcpResource `json:"resources"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		return nil, nil, err
	}
	for i := range list.Resources {
		list.Resources[i].Server = a.name
	}
	result, err = a.http.call(ctx, "resources/templates/list", nil)
	if err != nil {
		return list.Resources, nil, nil
	}
	var templates struct {
		ResourceTemplates []mcpResourceTemplate `json:"resourceTemplates"`
	}
	if err := json.Unmarshal(result, &templates); err != nil {
		return list.Resources, nil, nil
	}
	for i := range templates.ResourceTemplates {
		templates.ResourceTemplates[i].Server = a.name
	}
	return list.Resources, templates.ResourceTemplates, nil
}

func (a *mcpRemoteAdapter) readResource(ctx context.Context, uri string) (json.RawMessage, error) {
	return a.http.call(ctx, "resources/read", map[string]any{"uri": uri})
}

func (a *mcpRemoteAdapter) close() {}

// mcpServerConn is the transport-agnostic face the registry uses:
// either a stdio client or the HTTP adapter.
type mcpServerConn interface {
	initialize(ctx context.Context) error
	ping(ctx context.Context) error
	listTools(ctx context.Context) ([]mcpTool, error)
	callTool(ctx context.Context, name string, args map[string]any) (*mcpToolResult, error)
	listResources(ctx context.Context) ([]mcpResource, []mcpResourceTemplate, error)
	readResource(ctx context.Context, uri string) (json.RawMessage, error)
	close()
}

// --- registry (lazy, cached, process-wide) ----------------------------------

// mcpDiscoveryTimeout bounds the whole first discovery (all
// servers in parallel). opencode allows 30 s per server; gopencode
// uses a shorter shared budget so a dead server cannot stall the
// first turn for long. Tests shorten it.
var mcpDiscoveryTimeout = 10 * time.Second

// mcpRegistry holds the configured servers, their live
// connections and the discovered tools. It is loaded lazily on
// first use (the model only pays for MCP when a server is
// configured) and cached for the process lifetime — config changes
// need a restart, unlike opencode's hot reload.
type mcpRegistry struct {
	mu        sync.Mutex
	loaded    bool
	servers   map[string]mcpServerConfig
	conns     map[string]mcpServerConn
	tools     []mcpTool          // discovered, in server order
	byName    map[string]mcpTool // "<server>_<tool>" -> tool
	discovery error              // last discovery failure, if any
	workdir   string
}

var globalMCPRegistry = &mcpRegistry{}

// mcpToolName is opencode's effectiveName: the server namespace
// (dots become "_") plus the normalized tool name, joined with
// "_". Normalization replaces every character outside
// [a-zA-Z0-9_-] with "_".
func mcpToolName(server, tool string) string {
	ns := strings.ReplaceAll(normalizeMCPName(server), ".", "_")
	return ns + "_" + normalizeMCPName(tool)
}

// normalizeMCPName is opencode's normalizedName.
func normalizeMCPName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// ensureLoaded reads the config and starts + discovers every
// enabled server, in parallel, within mcpDiscoveryTimeout. It is
// a no-op after the first call (success or failure). workdir is
// where relative server cwds resolve from (the session's working
// directory).
func (r *mcpRegistry) ensureLoaded(workdir string) {
	r.mu.Lock()
	if r.loaded {
		r.mu.Unlock()
		return
	}
	r.loaded = true
	// No workdir (agentToolsForMode has none to give): the
	// process cwd, which is where the TUI was launched — the
	// session's directory in normal use.
	if workdir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workdir = cwd
		} else {
			workdir = "."
		}
	}
	r.workdir = workdir
	r.servers = loadMCPServerConfigs()
	r.conns = map[string]mcpServerConn{}
	r.byName = map[string]mcpTool{}
	r.mu.Unlock()

	if len(r.servers) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpDiscoveryTimeout)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var tools []mcpTool
	var firstErr error
	for name, cfg := range r.servers {
		if cfg.Disabled {
			continue
		}
		wg.Add(1)
		go func(name string, cfg mcpServerConfig) {
			defer wg.Done()
			conn, err := r.connect(ctx, name, cfg, workdir)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			list, err := conn.listTools(ctx)
			if err != nil {
				conn.close()
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("MCP server %q: tools/list failed: %w", name, err)
				}
				mu.Unlock()
				return
			}
			mu.Lock()
			r.mu.Lock()
			r.conns[name] = conn
			r.mu.Unlock()
			tools = append(tools, list...)
			mu.Unlock()
		}(name, cfg)
	}
	wg.Wait()
	r.mu.Lock()
	r.tools = tools
	for _, t := range tools {
		r.byName[mcpToolName(t.Server, t.Name)] = t
	}
	if firstErr != nil {
		r.discovery = firstErr
	}
	r.mu.Unlock()
}

// connect starts one server (stdio process or HTTP client) and
// runs the initialize handshake.
func (r *mcpRegistry) connect(ctx context.Context, name string, cfg mcpServerConfig, workdir string) (mcpServerConn, error) {
	switch cfg.Type {
	case "remote":
		if cfg.URL == "" {
			return nil, fmt.Errorf("MCP server %q: remote server without a URL", name)
		}
		a := &mcpRemoteAdapter{
			name: name,
			http: &mcpHTTPClient{name: name, url: cfg.URL, headers: cfg.Headers, client: &http.Client{Timeout: 30 * time.Second}},
		}
		if err := a.initialize(ctx); err != nil {
			return nil, fmt.Errorf("MCP server %q: initialize failed: %w", name, err)
		}
		return a, nil
	default: // "local"
		c, err := startMCPStdioClient(name, cfg, workdir)
		if err != nil {
			return nil, err
		}
		if err := c.initialize(ctx); err != nil {
			c.close()
			return nil, err
		}
		return c, nil
	}
}

// toolDecls returns the OpenAI declarations for the discovered
// MCP tools (build mode only: a server tool can change things,
// and plan mode is read-only). Empty when nothing is configured
// or nothing was discovered.
func (r *mcpRegistry) toolDecls(workdir, mode string) []openai.Tool {
	if mode == "plan" {
		return nil
	}
	r.ensureLoaded(workdir)
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []openai.Tool
	for _, t := range r.tools {
		params := any(map[string]any{"type": "object", "properties": map[string]any{}})
		if len(t.InputSchema) > 0 {
			var schema any
			if err := json.Unmarshal(t.InputSchema, &schema); err == nil {
				params = schema
			}
		}
		desc := t.Description
		if desc == "" {
			desc = "MCP tool " + t.Name + " from server " + t.Server + "."
		}
		out = append(out, openai.Tool{
			Type: "function",
			Function: openai.ToolFunction{
				Name:        mcpToolName(t.Server, t.Name),
				Description: desc,
				Parameters:  params,
				Strict:      boolPtr(false),
			},
		})
	}
	return out
}

// unavailableReason reports why a tool name that looks like
// "<server>_<tool>" of a configured server is not available
// (server failed to start, or never listed that tool). It keeps
// a bad server from surfacing as a bare "unknown tool".
func (r *mcpRegistry) unavailableReason(name string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for server := range r.servers {
		if strings.HasPrefix(name, normalizeMCPName(server)+"_") {
			if _, ok := r.conns[server]; ok {
				return fmt.Sprintf("MCP server %q is connected but has no tool %q", server, strings.TrimPrefix(name, normalizeMCPName(server)+"_")), true
			}
			if r.discovery != nil {
				return fmt.Sprintf("MCP server %q is not available: %v", server, r.discovery), true
			}
			return fmt.Sprintf("MCP server %q is not connected", server), true
		}
	}
	return "", false
}

// lookup finds a discovered tool by its exposed name.
func (r *mcpRegistry) lookup(workdir, name string) (mcpTool, bool) {
	r.ensureLoaded(workdir)
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.byName[name]
	return t, ok
}

// isDynamicTool reports whether name is an already-discovered
// dynamic MCP tool ("<server>_<tool>"). Unlike lookup it does NOT
// trigger discovery: toolCallDisplay calls it from the render
// path, where starting servers would be wrong — a tool the model
// called was declared, so it is already discovered when it
// matters.
func (r *mcpRegistry) isDynamicTool(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.byName[name]
	return ok
}

// connFor returns the live connection of a server (nil when the
// server is not connected).
func (r *mcpRegistry) connFor(workdir, server string) mcpServerConn {
	r.ensureLoaded(workdir)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conns[server]
}

// serversFor returns the configured (non-disabled) server names.
func (r *mcpRegistry) serversFor() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for name, cfg := range r.servers {
		if !cfg.Disabled {
			out = append(out, name)
		}
	}
	return out
}

// configured reports whether any MCP server is configured (used
// to decide whether the static resource tools are offered).
func (r *mcpRegistry) configured() bool {
	return len(loadMCPServerConfigs()) > 0
}

// close stops every connected server. Tests call this; the TUI
// has no exit hook in this phase (see the file header).
func (r *mcpRegistry) close() {
	r.mu.Lock()
	conns := r.conns
	r.conns = map[string]mcpServerConn{}
	r.tools = nil
	r.byName = map[string]mcpTool{}
	r.loaded = false
	r.servers = nil
	r.discovery = nil
	r.mu.Unlock()
	for _, c := range conns {
		c.close()
	}
}

// resetMCPRegistryForTests closes the global registry and forgets
// it, so the next use reloads the config fresh.
func resetMCPRegistryForTests() { globalMCPRegistry.close() }

// --- dynamic dispatch (called from Execute's default) ----------------------

// dispatchMCPTool runs one dynamic MCP tool call: the exposed
// name is "<server>_<tool>". The permission check uses the
// exposed name as the action (opencode's permission action) and
// the server as the resource. A server tool that returns isError
// is an error the model is told about; text content is joined
// like opencode's tool/mcp.ts.
func dispatchMCPTool(e *realToolExecutor, ctx context.Context, call openai.ToolCall) (string, error) {
	tool, ok := globalMCPRegistry.lookup(e.workdir, call.Function.Name)
	if !ok {
		if reason, ok := globalMCPRegistry.unavailableReason(call.Function.Name); ok {
			return "", fmt.Errorf("%s", reason)
		}
		return "", fmt.Errorf("unknown tool %q", call.Function.Name)
	}
	var args map[string]any
	if strings.TrimSpace(call.Function.Arguments) != "" {
		if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
			return "", fmt.Errorf("%s: could not parse arguments: %w", call.Function.Name, err)
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := e.checkPermission(ctx, call.Function.Name, tool.Server); err != nil {
		return "", err
	}
	conn := globalMCPRegistry.connFor(e.workdir, tool.Server)
	if conn == nil {
		return "", fmt.Errorf("MCP server %q is not connected", tool.Server)
	}
	// The turn's context bounds the call (a cancelled turn
	// aborts it); there is no separate execution timeout.
	res, err := conn.callTool(ctx, tool.Name, args)
	if err != nil {
		return "", fmt.Errorf("MCP server %q: tool %q failed: %w", tool.Server, tool.Name, err)
	}
	if res.IsError {
		return "", fmt.Errorf("MCP tool %s returned an error: %s", call.Function.Name, mcpTextContent(res))
	}
	return mcpTextContent(res), nil
}

// mcpTextContent joins the text parts of a tool result (opencode
// joins them with "\n"; image/resource parts become a short
// placeholder instead of raw base64).
func mcpTextContent(res *mcpToolResult) string {
	var parts []string
	for _, p := range res.Content {
		switch p.Type {
		case "text":
			parts = append(parts, p.Text)
		case "image":
			parts = append(parts, fmt.Sprintf("[image (%s)]", p.MimeType))
		case "resource":
			parts = append(parts, "[resource]")
		default:
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// --- static tools: MCP resources (opencode tool/plugin/mcp-resource.ts) ---

// The two resource tools are static (their shape does not depend
// on any server), so they go through registerTool. Their
// descriptions are opencode's, trimmed to what gopencode does
// (no inline media: images are returned as a placeholder note).
var listMCPResourcesTool = openai.Tool{
	Type: "function",
	Function: openai.ToolFunction{
		Name:        "list_mcp_resources",
		Description: "List documents, records, and other data exposed by MCP servers. Use this when the user refers to something that is not a local file, such as a URI with a custom scheme, then load a match with read_mcp_resource. Each entry names the server to read it from. Templates are resources addressed by a parameter such as a record ID; fill in the uriTemplate placeholders before reading.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"server": map[string]any{
					"type":        "string",
					"description": "MCP server name as configured. Omit to list every server.",
				},
			},
		},
		Strict: boolPtr(false),
	},
}

var readMCPResourceTool = openai.Tool{
	Type: "function",
	Function: openai.ToolFunction{
		Name:        "read_mcp_resource",
		Description: "Read one MCP resource by server and URI. Not for local files. Always return the full contents rather than slicing or filtering them; oversized output is truncated automatically.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"server": map[string]any{
					"type":        "string",
					"description": "The server field of the discovered resource.",
				},
				"uri": map[string]any{
					"type":        "string",
					"description": "Exact resource URI from discovery, an expanded uriTemplate, or the user.",
				},
			},
			"required": []string{"server", "uri"},
		},
		Strict: boolPtr(false),
	},
}

func init() {
	registerTool(listMCPResourcesTool, true, textHandler(handleListMCPResources))
	registerTool(readMCPResourceTool, true, textHandler(handleReadMCPResource))
}

// mcpResourceToolsForMode returns the static resource tools when
// at least one MCP server is configured (otherwise they could
// never succeed, so they are not offered). They are read-only, so
// plan mode gets them too.
func mcpResourceToolsForMode() []openai.Tool {
	if !globalMCPRegistry.configured() {
		return nil
	}
	return []openai.Tool{listMCPResourcesTool, readMCPResourceTool}
}

// handleListMCPResources lists every server's resources (or one
// server's). Permission is checked per server, like opencode.
func handleListMCPResources(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Server string `json:"server"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return "", fmt.Errorf("list_mcp_resources: could not parse arguments: %w", err)
		}
	}
	// Load the registry first: serversFor reads the loaded
	// config, and nothing has necessarily triggered discovery yet.
	globalMCPRegistry.ensureLoaded(e.workdir)
	servers := globalMCPRegistry.serversFor()
	if in.Server != "" {
		servers = []string{in.Server}
	}
	if len(servers) == 0 {
		return "", fmt.Errorf("list_mcp_resources: no MCP servers are configured (add them under \"mcpServers\" in settings.json)")
	}
	type catalog struct {
		Resources []mcpResource         `json:"resources"`
		Templates []mcpResourceTemplate `json:"templates"`
	}
	out := catalog{}
	for _, name := range servers {
		if err := e.checkPermission(ctx, "list_mcp_resources", name); err != nil {
			return "", err
		}
		conn := globalMCPRegistry.connFor(e.workdir, name)
		if conn == nil {
			return "", fmt.Errorf("MCP server %q is not connected", name)
		}
		res, templates, err := conn.listResources(ctx)
		if err != nil {
			return "", fmt.Errorf("MCP server %q: resources/list failed: %w", name, err)
		}
		out.Resources = append(out.Resources, res...)
		out.Templates = append(out.Templates, templates...)
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// handleReadMCPResource reads one resource by server + URI.
func handleReadMCPResource(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Server string `json:"server"`
		URI    string `json:"uri"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("read_mcp_resource: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.Server) == "" || strings.TrimSpace(in.URI) == "" {
		return "", fmt.Errorf("read_mcp_resource: missing \"server\" or \"uri\"")
	}
	if err := e.checkPermission(ctx, "read_mcp_resource", in.Server+":"+in.URI); err != nil {
		return "", err
	}
	conn := globalMCPRegistry.connFor(e.workdir, in.Server)
	if conn == nil {
		return "", fmt.Errorf("MCP server %q is not connected or does not expose resources", in.Server)
	}
	raw, err := conn.readResource(ctx, in.URI)
	if err != nil {
		return "", fmt.Errorf("MCP server %q: resources/read failed: %w", in.Server, err)
	}
	// resources/read returns {contents: [{uri, mimeType, text|blob}]}.
	// Text parts are returned joined; blobs become a short note
	// (gopencode has no binary tool-output store in this phase).
	var result struct {
		Contents []struct {
			URI      string `json:"uri"`
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return string(raw), nil
	}
	var parts []string
	for _, c := range result.Contents {
		if c.Text != "" {
			parts = append(parts, c.Text)
		} else if c.Blob != "" {
			parts = append(parts, fmt.Sprintf("[binary resource %s (%s), %d bytes base64]", c.URI, c.MimeType, len(c.Blob)))
		}
	}
	return strings.Join(parts, "\n"), nil
}
