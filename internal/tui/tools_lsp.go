// Package tui — Fase D, parte 2: cliente LSP.
//
// Honestidad primero: opencode NO tiene cliente LSP. Se buscó
// "lsp" en todo packages/core/src del original clonado y el único
// resultado es un falso positivo ("colspan" en
// tool/html-markdown.ts). No hay language server, ni herramientas
// de hover/definition/diagnostics en opencode. Esta pieza es, por
// tanto, un diseño nuevo para gopencode que sigue el Language
// Server Protocol (la especificación pública de Microsoft, JSON-RPC
// 2.0 con framing por cabeceras Content-Length) y el mismo patrón
// que las demás herramientas de gopencode.
//
// El servidor de lenguaje es un binario externo que instala el
// usuario (gopls, rust-analyzer, pyright, typescript-language-server,
// clangd, ...): NO va empaquetado en gopencode. Si no está instalado
// o no está configurado, la herramienta devuelve un error claro
// ("error: ...") para que el modelo reaccione, nunca un fallo
// silencioso.
//
// Diseño:
//   - Config en settings.json bajo "lspServers", por id de lenguaje:
//     {"go": {"command": ["gopls"]}, "rust": {"command":
//     ["rust-analyzer"]}}. "command" es [binario, args...] como en
//     MCP; también se acepta {"command": "gopls", "args": [...]}.
//     Sin config, hay valores por defecto para los servidores más
//     comunes (solo si el binario existe en PATH).
//   - Cliente por llamada: se lanza el servidor, initialize con
//     rootUri, notificación initialized, didOpen del archivo,
//     la petición (hover / definition / didOpen + esperar
//     publishDiagnostics), shutdown + exit, y se mata el proceso
//     al terminar. Sin estado entre llamadas: cada handler es
//     seguro para correr en paralelo con otros, y ningún proceso
//     queda huérfano. Es más lento que mantener el servidor vivo
//     (arrancar gopls cuesta ~1 s), pero es el diseño correcto
//     hasta que haya un ciclo de vida por turno al que enganchar
//     un servidor persistente (esta fase no puede tocar agent.go).
//   - Herramientas estáticas (registerTool, plan=true: solo leen):
//     lsp_hover, lsp_definition, lsp_diagnostics.
//
// Qué queda fuera:
//   - Servidor persistente por turno/sesión y didChange
//     incremental (cada llamada reabre el archivo desde disco; si
//     el buffer tiene cambios sin guardar, el LSP ve la versión de
//     disco, no la del editor).
//   - Completado, referencias, rename, code actions, formatting:
//     el protocolo implementado cubre initialize, hover,
//     definition y diagnostics; añadir otro método es mecánico
//     (un request más con su parseo), pero no se finge que exista.
//   - Servidores por stdio únicamente: el protocolo también admite
//     otros transportes, pero los language servers reales se
//     lanzan por stdio.

package tui

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- config ---------------------------------------------------------------

// lspServerConfig is one language server as stored in settings.json
// under "lspServers", keyed by language id ("go", "rust", ...).
// Command is [binary, args...] (the MCP shape); a plain string
// command plus a separate "args" array is also accepted.
type lspServerConfig struct {
	Command     []string          `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	CommandStr  string            `json:"commandStr,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	Cwd         string            `json:"cwd,omitempty"`
}

// UnmarshalJSON accepts both {"command": ["bin", ...]} and
// {"command": "bin", "args": [...]}.
func (c *lspServerConfig) UnmarshalJSON(data []byte) error {
	type plain lspServerConfig
	var p struct {
		plain
		CommandRaw json.RawMessage `json:"command"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*c = lspServerConfig(p.plain)
	if len(p.CommandRaw) == 0 {
		return nil
	}
	var arr []string
	if err := json.Unmarshal(p.CommandRaw, &arr); err == nil {
		c.Command = arr
		return nil
	}
	var s string
	if err := json.Unmarshal(p.CommandRaw, &s); err == nil {
		c.CommandStr = s
	}
	return nil
}

// loadLSPServerConfigs reads the "lspServers" map from
// settings.json. Missing or damaged behaves like empty, as usual.
func loadLSPServerConfigs() map[string]lspServerConfig {
	doc := loadAdvancedSettingsDoc()
	raw, ok := doc["lspServers"].(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]lspServerConfig{}
	for lang, v := range raw {
		data, err := json.Marshal(v)
		if err != nil {
			continue
		}
		var cfg lspServerConfig
		if err := json.Unmarshal(data, &cfg); err != nil {
			continue
		}
		out[lang] = cfg
	}
	return out
}

// lspDefaultCommands is the well-known server per language, used
// only when the user configured nothing for that language and the
// binary is actually installed (exec.LookPath). The user can
// override any of them in "lspServers".
var lspDefaultCommands = map[string][]string{
	"go":         {"gopls"},
	"rust":       {"rust-analyzer"},
	"python":     {"pyright-langserver", "--stdio"},
	"typescript": {"typescript-language-server", "--stdio"},
	"javascript": {"typescript-language-server", "--stdio"},
	"c":          {"clangd"},
	"cpp":        {"clangd"},
	"lua":        {"lua-language-server"},
	"zig":        {"zls"},
}

// lspLanguageByExtension maps a file extension to a language id.
var lspLanguageByExtension = map[string]string{
	".go": "go", ".rs": "rust", ".py": "python",
	".ts": "typescript", ".tsx": "typescript",
	".js": "javascript", ".jsx": "javascript",
	".c": "c", ".h": "c", ".cpp": "cpp", ".cc": "cpp", ".hpp": "cpp",
	".lua": "lua", ".zig": "zig",
}

// lspConfigFor resolves the server for a language: the user's
// config wins; otherwise the default, when its binary exists.
// The second return is false when no server is available, with a
// clear error naming the language and how to fix it.
func lspConfigFor(lang string) (lspServerConfig, error) {
	if cfg, ok := loadLSPServerConfigs()[lang]; ok {
		if len(cfg.Command) == 0 && cfg.CommandStr == "" {
			return cfg, fmt.Errorf("LSP server for %q is configured without a command (set \"command\" under \"lspServers\" in settings.json)", lang)
		}
		return cfg, nil
	}
	if cmd, ok := lspDefaultCommands[lang]; ok {
		if _, err := exec.LookPath(cmd[0]); err == nil {
			return lspServerConfig{Command: cmd}, nil
		}
		return lspServerConfig{}, fmt.Errorf("no language server configured for %q and %q is not installed (install it, or set \"lspServers\" in settings.json)", lang, cmd[0])
	}
	return lspServerConfig{}, fmt.Errorf("no language server known for %q (set it under \"lspServers\" in settings.json)", lang)
}

// lspBinary returns the binary + args of a resolved config.
func (c lspServerConfig) binary() (string, []string) {
	if len(c.Command) > 0 {
		return c.Command[0], c.Command[1:]
	}
	return c.CommandStr, c.Args
}

// --- LSP client (JSON-RPC 2.0 with Content-Length framing) -----------------

// lspClient is one language server process. The LSP wire format
// is headers + body: "Content-Length: N\r\n\r\n{json}". One reader
// goroutine matches responses by id; server->client notifications
// (notably textDocument/publishDiagnostics) go to a callback the
// caller sets before opening a document.
type lspClient struct {
	name string
	cmd  *exec.Cmd
	stdin io.WriteCloser
	// onNotification is called for every server notification.
	onNotification func(method string, params json.RawMessage)

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan lspRPCMessage
	closed  bool
	done    chan struct{}
}

type lspRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *lspRPCError    `json:"error,omitempty"`
}

type lspRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *lspRPCError) Error() string { return fmt.Sprintf("LSP error %d: %s", e.Code, e.Message) }

// startLSPClient launches a language server process.
func startLSPClient(name string, cfg lspServerConfig, workdir string) (*lspClient, error) {
	bin, args := cfg.binary()
	if bin == "" {
		return nil, fmt.Errorf("LSP server %q: empty command", name)
	}
	cmd := exec.Command(bin, args...)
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
	// stderr goes to /dev/null's discard via a pipe the parent
	// drains: a chatty server must not block on a full pipe, and
	// its chatter is not the agent's business.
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
		return nil, fmt.Errorf("LSP server %q: could not start %q: %w", name, bin, err)
	}
	c := &lspClient{
		name:    name,
		cmd:     cmd,
		stdin:   stdin,
		pending: map[int64]chan lspRPCMessage{},
		done:    make(chan struct{}),
	}
	go func() {
		_, _ = io.Copy(io.Discard, stderr)
	}()
	go c.readLoop(stdout)
	return c, nil
}

// readLoop reads Content-Length framed messages.
func (c *lspClient) readLoop(r io.Reader) {
	defer close(c.done)
	reader := bufio.NewReader(r)
	for {
		// Headers, one "Name: value" line each, ended by an
		// empty line.
		length := -1
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				c.failAll(fmt.Errorf("LSP server %q closed its stdout", c.name))
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), "content-length:") {
				n, err := strconv.Atoi(strings.TrimSpace(line[len("content-length:"):]))
				if err == nil {
					length = n
				}
			}
		}
		if length < 0 {
			continue
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(reader, body); err != nil {
			c.failAll(fmt.Errorf("LSP server %q closed its stdout", c.name))
			return
		}
		c.handleMessage(body)
	}
}

func (c *lspClient) handleMessage(body []byte) {
	var msg lspRPCMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return
	}
	if msg.Method != "" && msg.ID == nil {
		if c.onNotification != nil {
			c.onNotification(msg.Method, msg.Params)
		}
		return
	}
	if msg.Method != "" && msg.ID != nil {
		// Server -> client request (e.g. window/workDoneProgress).
		// We support none of them; answer "method not found".
		_ = c.sendRaw(lspRPCMessage{JSONRPC: "2.0", ID: msg.ID, Error: &lspRPCError{Code: -32601, Message: "Method not found"}})
		return
	}
	if msg.ID == nil {
		return
	}
	c.mu.Lock()
	ch, ok := c.pending[*msg.ID]
	delete(c.pending, *msg.ID)
	c.mu.Unlock()
	if ok {
		ch <- msg
	}
}

func (c *lspClient) failAll(err error) {
	c.mu.Lock()
	pending := c.pending
	c.pending = map[int64]chan lspRPCMessage{}
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- lspRPCMessage{Error: &lspRPCError{Code: -32000, Message: err.Error()}}
	}
}

func (c *lspClient) sendRaw(msg lspRPCMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(data))
	b.Write(data)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("LSP server %q: connection closed", c.name)
	}
	_, err = io.WriteString(c.stdin, b.String())
	return err
}

func (c *lspClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan lspRPCMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	var rawParams json.RawMessage
	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		rawParams = data
	}
	if err := c.sendRaw(lspRPCMessage{JSONRPC: "2.0", ID: &id, Method: method, Params: rawParams}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}
	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("LSP server %q exited", c.name)
	case msg := <-ch:
		if msg.Error != nil {
			return nil, msg.Error
		}
		return msg.Result, nil
	}
}

func (c *lspClient) notify(method string, params any) error {
	var rawParams json.RawMessage
	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = data
	}
	return c.sendRaw(lspRPCMessage{JSONRPC: "2.0", Method: method, Params: rawParams})
}

// close shuts the server down (shutdown request + exit
// notification when possible) and kills the process if it does
// not exit within 2 s. Never leaves an orphan.
func (c *lspClient) close(ctx context.Context) {
	// Best effort: a polite shutdown first.
	shutdownCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, _ = c.call(shutdownCtx, "shutdown", nil)
	cancel()
	_ = c.notify("exit", nil)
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

// initialize runs the LSP handshake: initialize with the workspace
// root, then the initialized notification.
func (c *lspClient) initialize(ctx context.Context, rootURI string) error {
	_, err := c.call(ctx, "initialize", map[string]any{
		"processId": os.Getpid(),
		"clientInfo": map[string]any{
			"name":    "gopencode",
			"version": mcpClientVersion,
		},
		"rootUri": rootURI,
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"hover":      map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
				"definition": map[string]any{"linkSupport": true},
				"publishDiagnostics": map[string]any{},
				"synchronization":    map[string]any{"didSave": true},
			},
		},
		"workspaceFolders": []map[string]any{{"uri": rootURI, "name": filepath.Base(rootURI)}},
	})
	if err != nil {
		return fmt.Errorf("LSP server %q: initialize failed: %w", c.name, err)
	}
	return c.notify("initialized", map[string]any{})
}

// openDocument sends textDocument/didOpen with the file's current
// contents from disk.
func (c *lspClient) openDocument(ctx context.Context, uri, lang, text string) error {
	return c.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri":        uri,
			"languageId": lang,
			"version":    1,
			"text":       text,
		},
	})
}

func (c *lspClient) closeDocument(ctx context.Context, uri string) error {
	return c.notify("textDocument/didClose", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	})
}

// --- one-shot session ------------------------------------------------------

// lspDiagnosticsTimeout bounds waiting for the server's first
// publishDiagnostics after didOpen.
var lspDiagnosticsTimeout = 10 * time.Second

// lspSession is one throwaway LSP session for a single file: start
// the server, initialize, open the file, run the caller's work,
// close. onNotification (may be nil) is installed before didOpen,
// so the caller cannot miss the publishDiagnostics the open
// triggers. The caller passes workdir (the session's working
// directory) for rootUri and relative-path resolution.
func lspSession(ctx context.Context, workdir, file string, onNotification func(method string, params json.RawMessage), work func(c *lspClient, uri string) (string, error)) (string, error) {
	abs := file
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(workdir, file)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", fmt.Errorf("lsp: could not read %s: %w", file, err)
	}
	lang, ok := lspLanguageByExtension[strings.ToLower(filepath.Ext(abs))]
	if !ok {
		return "", fmt.Errorf("lsp: no language server known for %q files (set it under \"lspServers\" in settings.json)", filepath.Ext(abs))
	}
	cfg, err := lspConfigFor(lang)
	if err != nil {
		return "", err
	}
	bin, _ := cfg.binary()
	client, err := startLSPClient(lang, cfg, workdir)
	if err != nil {
		return "", err
	}
	defer client.close(ctx)
	initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rootURI := (&url.URL{Scheme: "file", Path: workdir}).String()
	if err := client.initialize(initCtx, rootURI); err != nil {
		return "", err
	}
	// Install the notification handler before didOpen, so a
	// publishDiagnostics triggered by the open cannot be missed.
	client.onNotification = onNotification
	uri := (&url.URL{Scheme: "file", Path: abs}).String()
	if err := client.openDocument(ctx, uri, lang, string(data)); err != nil {
		return "", fmt.Errorf("LSP server %q: didOpen failed: %w", bin, err)
	}
	defer client.closeDocument(ctx, uri)
	return work(client, uri)
}

// lspPosition is a 0-based line/character (LSP counts both from 0,
// like opencode's editor positions).
type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// lspHoverResult renders a hover response as markdown text.
func lspHoverResult(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "No hover information at this position."
	}
	var hover struct {
		Contents json.RawMessage `json:"contents"`
		Range    json.RawMessage `json:"range"`
	}
	if err := json.Unmarshal(raw, &hover); err != nil {
		return string(raw)
	}
	// contents: string | {kind, value} | [{...}, ...]
	var s string
	if err := json.Unmarshal(hover.Contents, &s); err == nil {
		return s
	}
	var marked struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(hover.Contents, &marked); err == nil && marked.Value != "" {
		return marked.Value
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(hover.Contents, &arr); err == nil {
		var parts []string
		for _, item := range arr {
			var str string
			if err := json.Unmarshal(item, &str); err == nil {
				parts = append(parts, str)
				continue
			}
			var m struct {
				Value string `json:"value"`
			}
			if err := json.Unmarshal(item, &m); err == nil {
				parts = append(parts, m.Value)
			}
		}
		return strings.Join(parts, "\n")
	}
	return string(hover.Contents)
}

// lspLocationResult renders definition locations (Location,
// Location[] or LocationLink[]) as "file:line:character" lines.
func lspLocationResult(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "No definition found at this position."
	}
	var single struct {
		URI   string `json:"uri"`
		Range struct {
			Start lspPosition `json:"start"`
		} `json:"range"`
		TargetURI string `json:"targetUri"`
	}
	if err := json.Unmarshal(raw, &single); err == nil && (single.URI != "" || single.TargetURI != "") {
		uri := single.URI
		if single.TargetURI != "" {
			uri = single.TargetURI
		}
		return lspLocationLine(uri, single.Range.Start)
	}
	var arr []struct {
		URI   string `json:"uri"`
		Range struct {
			Start lspPosition `json:"start"`
		} `json:"range"`
		TargetURI string `json:"targetUri"`
	}
	if err := json.Unmarshal(raw, &arr); err == nil {
		var lines []string
		for _, loc := range arr {
			uri := loc.URI
			if loc.TargetURI != "" {
				uri = loc.TargetURI
			}
			lines = append(lines, lspLocationLine(uri, loc.Range.Start))
		}
		if len(lines) == 0 {
			return "No definition found at this position."
		}
		return strings.Join(lines, "\n")
	}
	return string(raw)
}

func lspLocationLine(uri string, pos lspPosition) string {
	path := uri
	if u, err := url.Parse(uri); err == nil && u.Scheme == "file" {
		path = u.Path
	}
	// LSP lines are 0-based; humans count from 1.
	return fmt.Sprintf("%s:%d:%d", path, pos.Line+1, pos.Character+1)
}

// lspDiagnosticsResult renders publishDiagnostics params.
func lspDiagnosticsResult(params json.RawMessage) string {
	var pub struct {
		URI         string `json:"uri"`
		Diagnostics []struct {
			Range struct {
				Start lspPosition `json:"start"`
				End   lspPosition `json:"end"`
			} `json:"range"`
			Severity int    `json:"severity"`
			Code     any    `json:"code"`
			Source   string `json:"source"`
			Message  string `json:"message"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal(params, &pub); err != nil {
		return string(params)
	}
	if len(pub.Diagnostics) == 0 {
		return "No diagnostics for this file."
	}
	sev := func(n int) string {
		switch n {
		case 1:
			return "error"
		case 2:
			return "warning"
		case 3:
			return "information"
		case 4:
			return "hint"
		default:
			return "diagnostic"
		}
	}
	var lines []string
	for _, d := range pub.Diagnostics {
		code := ""
		if d.Code != nil {
			code = fmt.Sprintf(" [%v]", d.Code)
		}
		src := ""
		if d.Source != "" {
			src = " (" + d.Source + ")"
		}
		lines = append(lines, fmt.Sprintf("%s:%d:%d: %s%s%s: %s", pub.URI, d.Range.Start.Line+1, d.Range.Start.Character+1, sev(d.Severity), code, src, d.Message))
	}
	return strings.Join(lines, "\n")
}

// --- static tools -----------------------------------------------------------

var lspHoverTool = openai.Tool{
	Type: "function",
	Function: openai.ToolFunction{
		Name:        "lsp_hover",
		Description: "Show hover information (type, signature, documentation) for the symbol at a position in a file, using the language server for that file's language. Lines and characters are 0-based.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file":      map[string]any{"type": "string", "description": "Path to the file, absolute or relative to the working directory."},
				"line":      map[string]any{"type": "integer", "description": "0-based line number."},
				"character": map[string]any{"type": "integer", "description": "0-based character (column) number."},
			},
			"required": []string{"file", "line", "character"},
		},
		Strict: boolPtr(false),
	},
}

var lspDefinitionTool = openai.Tool{
	Type: "function",
	Function: openai.ToolFunction{
		Name:        "lsp_definition",
		Description: "Jump to the definition of the symbol at a position in a file, using the language server for that file's language. Lines and characters are 0-based. Returns file:line:character locations.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file":      map[string]any{"type": "string", "description": "Path to the file, absolute or relative to the working directory."},
				"line":      map[string]any{"type": "integer", "description": "0-based line number."},
				"character": map[string]any{"type": "integer", "description": "0-based character (column) number."},
			},
			"required": []string{"file", "line", "character"},
		},
		Strict: boolPtr(false),
	},
}

var lspDiagnosticsTool = openai.Tool{
	Type: "function",
	Function: openai.ToolFunction{
		Name:        "lsp_diagnostics",
		Description: "List the language server's diagnostics (errors, warnings) for a file: open the file in the language server and report what it publishes. Use it to check a file compiles and what is wrong with it.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file": map[string]any{"type": "string", "description": "Path to the file, absolute or relative to the working directory."},
			},
			"required": []string{"file"},
		},
		Strict: boolPtr(false),
	},
}

func init() {
	registerTool(lspHoverTool, true, textHandler(handleLSPHover))
	registerTool(lspDefinitionTool, true, textHandler(handleLSPDefinition))
	registerTool(lspDiagnosticsTool, true, textHandler(handleLSPDiagnostics))
}

// lspToolsForMode returns the LSP tools when at least one language
// server is available for some language (configured, or a default
// binary installed). They are read-only, so plan mode gets them
// too. With no server anywhere they are not offered — offering
// them would only produce "not installed" errors.
func lspToolsForMode() []openai.Tool {
	for lang := range lspLanguageByExtension {
		if _, err := lspConfigFor(lang); err == nil {
			return []openai.Tool{lspHoverTool, lspDefinitionTool, lspDiagnosticsTool}
		}
	}
	// A user config for a language we have no extension mapping
	// for still counts: the server is configured, the tools can
	// work for files of that language once the mapping exists.
	if len(loadLSPServerConfigs()) > 0 {
		return []openai.Tool{lspHoverTool, lspDefinitionTool, lspDiagnosticsTool}
	}
	return nil
}

type lspPositionArgs struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Character int    `json:"character"`
}

func handleLSPHover(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in lspPositionArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("lsp_hover: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.File) == "" {
		return "", fmt.Errorf("lsp_hover: missing \"file\"")
	}
	if err := e.checkPermission(ctx, "lsp_hover", in.File); err != nil {
		return "", err
	}
	result, err := lspSession(ctx, e.workdir, in.File, nil, func(c *lspClient, uri string) (string, error) {
		raw, err := c.call(ctx, "textDocument/hover", map[string]any{
			"textDocument": map[string]any{"uri": uri},
			"position":     map[string]any{"line": in.Line, "character": in.Character},
		})
		if err != nil {
			return "", err
		}
		return lspHoverResult(raw), nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

func handleLSPDefinition(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in lspPositionArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("lsp_definition: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.File) == "" {
		return "", fmt.Errorf("lsp_definition: missing \"file\"")
	}
	if err := e.checkPermission(ctx, "lsp_definition", in.File); err != nil {
		return "", err
	}
	result, err := lspSession(ctx, e.workdir, in.File, nil, func(c *lspClient, uri string) (string, error) {
		raw, err := c.call(ctx, "textDocument/definition", map[string]any{
			"textDocument": map[string]any{"uri": uri},
			"position":     map[string]any{"line": in.Line, "character": in.Character},
		})
		if err != nil {
			return "", err
		}
		return lspLocationResult(raw), nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

func handleLSPDiagnostics(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		File string `json:"file"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("lsp_diagnostics: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.File) == "" {
		return "", fmt.Errorf("lsp_diagnostics: missing \"file\"")
	}
	if err := e.checkPermission(ctx, "lsp_diagnostics", in.File); err != nil {
		return "", err
	}
	// Collect the first publishDiagnostics for this file; the
	// server sends it after didOpen (and again on every change).
	diagCh := make(chan json.RawMessage, 4)
	notify := func(method string, params json.RawMessage) {
		if method == "textDocument/publishDiagnostics" {
			select {
			case diagCh <- params:
			default:
			}
		}
	}
	result, err := lspSession(ctx, e.workdir, in.File, notify, func(c *lspClient, uri string) (string, error) {
		// Wait for the server's publish after didOpen. Some
		// servers publish only after a short delay.
		select {
		case params := <-diagCh:
			return lspDiagnosticsResult(params), nil
		case <-time.After(lspDiagnosticsTimeout):
			return "No diagnostics reported for this file (the language server published nothing within " + lspDiagnosticsTimeout.String() + ").", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	if err != nil {
		return "", err
	}
	return result, nil
}
