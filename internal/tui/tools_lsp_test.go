package tui

// Tests for the Fase D LSP client: the Content-Length framed
// JSON-RPC client against a fake language server (the test binary
// re-executed as the server), the hover/definition/diagnostics
// tools through the real executor, the result rendering, and the
// clear errors when no server is installed or configured.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- fake language server (helper process) ---------------------------------

// TestFakeLSPServerMain is the fake language server: when the test
// binary is re-executed with GOPENCODDE_FAKE_LSP=1 it speaks LSP
// over stdio. It answers initialize, hovers "greet" with markdown,
// defines it at main.go:2:6, and publishes one error diagnostic
// for every file it opens.
func TestFakeLSPServerMain(t *testing.T) {
	if os.Getenv("GOPENCODDE_FAKE_LSP") != "1" {
		t.Skip("not the fake LSP server process")
	}
	reader := bufio.NewReader(os.Stdin)
	writer := bufio.NewWriter(os.Stdout)
	send := func(id *int64, result any) {
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		fmt.Fprintf(writer, "Content-Length: %d\r\n\r\n%s", len(data), data)
		_ = writer.Flush()
	}
	notify := func(method string, params any) {
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
		fmt.Fprintf(writer, "Content-Length: %d\r\n\r\n%s", len(data), data)
		_ = writer.Flush()
	}
	sendErr := func(id *int64, code int, message string) {
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
		fmt.Fprintf(writer, "Content-Length: %d\r\n\r\n%s", len(data), data)
		_ = writer.Flush()
	}
	for {
		// Headers.
		length := -1
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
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
			return
		}
		var msg lspRPCMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			continue
		}
		if msg.Method == "" {
			continue
		}
		if msg.ID == nil {
			// Notification: didOpen triggers a diagnostic publish.
			if msg.Method == "textDocument/didOpen" {
				var params struct {
					TextDocument struct {
						URI string `json:"uri"`
					} `json:"textDocument"`
				}
				_ = json.Unmarshal(msg.Params, &params)
				notify("textDocument/publishDiagnostics", map[string]any{
					"uri": params.TextDocument.URI,
					"diagnostics": []map[string]any{{
						"range":    map[string]any{"start": map[string]any{"line": 1, "character": 0}, "end": map[string]any{"line": 1, "character": 5}},
						"severity": 1,
						"code":     "fake001",
						"source":   "fake-lsp",
						"message":  "undefined: greet",
					}},
				})
			}
			continue
		}
		switch msg.Method {
		case "initialize":
			send(msg.ID, map[string]any{"capabilities": map[string]any{}})
		case "shutdown":
			send(msg.ID, nil)
		case "textDocument/hover":
			send(msg.ID, map[string]any{
				"contents": map[string]any{"kind": "markdown", "value": "```go\nfunc greet(name string) string\n```\n\nGreets a person by name."},
			})
		case "textDocument/definition":
			send(msg.ID, []map[string]any{{
				"uri":   "file:///tmp/fake/main.go",
				"range": map[string]any{"start": map[string]any{"line": 1, "character": 5}, "end": map[string]any{"line": 1, "character": 10}},
			}})
		default:
			sendErr(msg.ID, -32601, "Method not found")
		}
	}
}

// fakeLSPServerScript writes a wrapper script that re-execs the
// test binary as the fake language server, and returns its path.
func fakeLSPServerScript(t *testing.T) string {
	t.Helper()
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-lsp.sh")
	body := "#!/bin/sh\nGOPENCODDE_FAKE_LSP=1 exec " + self + " -test.run=^TestFakeLSPServerMain$\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

// writeLSPSettings writes settings.json with one LSP server for
// Go (the fake) into dir/.gopencode and points HOME there.
func writeLSPSettings(t *testing.T, dir, serverCmd string) {
	t.Helper()
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`{"lspServers": {"go": {"command": [%q]}}}`, serverCmd)
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

// writeGoFile writes a small Go file and returns its path.
func writeGoFile(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "main.go")
	content := "package main\n\nfunc main() {\n\tgreet(\"world\")\n}\n\nfunc greet(name string) string {\n\treturn \"hello \" + name\n}\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// --- client against the fake server -----------------------------------------

func TestLSPHoverDefinitionDiagnostics(t *testing.T) {
	script := fakeLSPServerScript(t)
	dir := t.TempDir()
	writeLSPSettings(t, dir, script)
	workdir := t.TempDir()
	writeGoFile(t, workdir)
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	hover, err := exec.Execute(ctx, openai.ToolCall{Function: openai.FunctionCall{Name: "lsp_hover", Arguments: `{"file":"main.go","line":3,"character":2}`}})
	if err != nil {
		t.Fatalf("lsp_hover: %v", err)
	}
	if !strings.Contains(hover.Text, "func greet(name string) string") || !strings.Contains(hover.Text, "Greets a person") {
		t.Errorf("lsp_hover = %q, want the greet signature + docs", hover.Text)
	}

	def, err := exec.Execute(ctx, openai.ToolCall{Function: openai.FunctionCall{Name: "lsp_definition", Arguments: `{"file":"main.go","line":3,"character":2}`}})
	if err != nil {
		t.Fatalf("lsp_definition: %v", err)
	}
	if def.Text != "/tmp/fake/main.go:2:6" {
		t.Errorf("lsp_definition = %q, want \"/tmp/fake/main.go:2:6\"", def.Text)
	}

	diag, err := exec.Execute(ctx, openai.ToolCall{Function: openai.FunctionCall{Name: "lsp_diagnostics", Arguments: `{"file":"main.go"}`}})
	if err != nil {
		t.Fatalf("lsp_diagnostics: %v", err)
	}
	if !strings.Contains(diag.Text, "error") || !strings.Contains(diag.Text, "undefined: greet") || !strings.Contains(diag.Text, "fake001") {
		t.Errorf("lsp_diagnostics = %q, want the fake error with its code", diag.Text)
	}
}

// --- errors -----------------------------------------------------------------

func TestLSPUnknownExtension(t *testing.T) {
	workdir := t.TempDir()
	path := filepath.Join(workdir, "notes.xyz")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	_, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "lsp_hover", Arguments: `{"file":"notes.xyz","line":0,"character":0}`}})
	if err == nil || !strings.Contains(err.Error(), "no language server known") {
		t.Errorf("lsp_hover .xyz err = %v, want \"no language server known\"", err)
	}
}

func TestLSPServerNotInstalled(t *testing.T) {
	// A language with a default server (gopls) but no config and
	// no binary on PATH: the error must name the install.
	// (If gopls IS installed on the machine running the test,
	// the tools work instead — the test only asserts the error
	// path when the binary is missing.)
	if _, err := exec.LookPath("gopls"); err == nil {
		t.Skip("gopls is installed; the not-installed path cannot be exercised here")
	}
	isolateConfigDir(t)
	workdir := t.TempDir()
	writeGoFile(t, workdir)
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	_, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "lsp_hover", Arguments: `{"file":"main.go","line":0,"character":0}`}})
	if err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("lsp_hover without gopls err = %v, want it to say the server is not installed", err)
	}
}

func TestLSPMissingFile(t *testing.T) {
	script := fakeLSPServerScript(t)
	dir := t.TempDir()
	writeLSPSettings(t, dir, script)
	workdir := t.TempDir()
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	_, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "lsp_hover", Arguments: `{"file":"nope.go","line":0,"character":0}`}})
	if err == nil || !strings.Contains(err.Error(), "could not read") {
		t.Errorf("lsp_hover missing file err = %v, want \"could not read\"", err)
	}
}

// --- result rendering -------------------------------------------------------

func TestLSPResultRendering(t *testing.T) {
	if got := lspHoverResult(json.RawMessage(`null`)); got != "No hover information at this position." {
		t.Errorf("hover null = %q", got)
	}
	if got := lspHoverResult(json.RawMessage(`{"contents":"plain text"}`)); got != "plain text" {
		t.Errorf("hover string = %q", got)
	}
	if got := lspHoverResult(json.RawMessage(`{"contents":[{"value":"a"},{"value":"b"}]}`)); got != "a\nb" {
		t.Errorf("hover array = %q", got)
	}
	if got := lspLocationResult(json.RawMessage(`null`)); got != "No definition found at this position." {
		t.Errorf("definition null = %q", got)
	}
	if got := lspLocationResult(json.RawMessage(`{"uri":"file:///x/y.go","range":{"start":{"line":4,"character":2}}}`)); got != "/x/y.go:5:3" {
		t.Errorf("definition single = %q, want 1-based /x/y.go:5:3", got)
	}
	if got := lspLocationResult(json.RawMessage(`[{"targetUri":"file:///x/a.go","range":{"start":{"line":0,"character":0}}}]`)); got != "/x/a.go:1:1" {
		t.Errorf("definition link = %q", got)
	}
	diag := `{"uri":"file:///x/y.go","diagnostics":[{"range":{"start":{"line":0,"character":1}},"severity":2,"message":"unused"}]}`
	if got := lspDiagnosticsResult(json.RawMessage(diag)); !strings.Contains(got, "warning") || !strings.Contains(got, "unused") || !strings.Contains(got, ":1:2:") {
		t.Errorf("diagnostics = %q", got)
	}
	if got := lspDiagnosticsResult(json.RawMessage(`{"uri":"file:///x/y.go","diagnostics":[]}`)); got != "No diagnostics for this file." {
		t.Errorf("diagnostics empty = %q", got)
	}
}

// --- config -----------------------------------------------------------------

func TestLSPConfigParsing(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Both shapes: array command, and string command + args.
	doc := `{"lspServers": {"go": {"command": ["gopls", "serve"]}, "rust": {"command": "rust-analyzer", "args": ["--stdio"]}}}`
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfgs := loadLSPServerConfigs()
	if len(cfgs["go"].Command) != 2 || cfgs["go"].Command[0] != "gopls" {
		t.Errorf("go config = %+v, want [gopls serve]", cfgs["go"])
	}
	bin, args := cfgs["rust"].binary()
	if bin != "rust-analyzer" || len(args) != 1 || args[0] != "--stdio" {
		t.Errorf("rust binary = %q %v, want rust-analyzer --stdio", bin, args)
	}
	// lspToolsForMode offers the tools when a server is configured.
	if got := lspToolsForMode(); len(got) != 3 {
		t.Errorf("lspToolsForMode = %d tools, want 3", len(got))
	}
}

func TestLSPToolsNotOfferedWithoutServer(t *testing.T) {
	isolateConfigDir(t)
	// No config and (usually) no default binary installed: the
	// tools are not offered. If a default binary happens to be
	// installed, offering them is correct too — skip then.
	anyInstalled := false
	for _, cmd := range lspDefaultCommands {
		if _, err := exec.LookPath(cmd[0]); err == nil {
			anyInstalled = true
		}
	}
	if anyInstalled {
		t.Skip("a default language server is installed; tools are correctly offered")
	}
	if got := lspToolsForMode(); len(got) != 0 {
		t.Errorf("lspToolsForMode = %v, want none without any server", got)
	}
}
