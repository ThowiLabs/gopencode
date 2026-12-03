package tui

// Tests for the Fase D MCP client: the JSON-RPC stdio client
// against a fake MCP server (the test binary re-executed as the
// server), the registry discovery + dynamic dispatch through the
// real executor, the minimal Streamable HTTP transport, and the
// clear errors when no server is configured or it cannot start.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- fake MCP server (helper process) --------------------------------------

// TestFakeMCPServerMain is the fake MCP server: when the test
// binary is re-executed with GOPENCODDE_FAKE_MCP=1 it speaks MCP
// over stdio instead of running tests. It answers initialize,
// tools/list (demo_echo, demo_fail), tools/call, resources/list,
// resources/templates/list, resources/read and ping, and errors
// -32601 for anything else.
func TestFakeMCPServerMain(t *testing.T) {
	if os.Getenv("GOPENCODDE_FAKE_MCP") != "1" {
		t.Skip("not the fake MCP server process")
	}
	reader := bufio.NewReader(os.Stdin)
	writer := bufio.NewWriter(os.Stdout)
	send := func(id json.RawMessage, result any) {
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": result})
		_, _ = writer.Write(append(data, '\n'))
		_ = writer.Flush()
	}
	sendErr := func(id json.RawMessage, code int, message string) {
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "error": map[string]any{"code": code, "message": message}})
		_, _ = writer.Write(append(data, '\n'))
		_ = writer.Flush()
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		var msg mcpRPCMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if msg.Method == "" {
			continue // response to our own message; ignore
		}
		if len(msg.ID) == 0 {
			continue // notification (initialized); nothing to answer
		}
		switch msg.Method {
		case "initialize":
			send(msg.ID, map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities":    map[string]any{},
				"serverInfo":      map[string]any{"name": "fake-mcp", "version": "0.1.0"},
			})
		case "ping":
			send(msg.ID, map[string]any{})
		case "tools/list":
			send(msg.ID, map[string]any{"tools": []map[string]any{
				{
					"name":        "demo_echo",
					"description": "Echoes the message back.",
					"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string", "description": "Message to echo."}}, "required": []string{"message"}},
				},
				{
					"name":        "demo_fail",
					"description": "Always fails, to test isError.",
					"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				},
			}})
		case "tools/call":
			var params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(msg.Params, &params)
			switch params.Name {
			case "demo_echo":
				send(msg.ID, map[string]any{"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("echo: %v", params.Arguments["message"])}}, "isError": false})
			case "demo_fail":
				send(msg.ID, map[string]any{"content": []map[string]any{{"type": "text", "text": "boom"}}, "isError": true})
			default:
				sendErr(msg.ID, -32602, "unknown tool "+params.Name)
			}
		case "resources/list":
			send(msg.ID, map[string]any{"resources": []map[string]any{
				{"uri": "demo://hello", "name": "hello", "description": "A demo resource", "mimeType": "text/plain"},
			}})
		case "resources/templates/list":
			send(msg.ID, map[string]any{"resourceTemplates": []map[string]any{}})
		case "resources/read":
			send(msg.ID, map[string]any{"contents": []map[string]any{
				{"uri": "demo://hello", "mimeType": "text/plain", "text": "hello from the demo resource"},
			}})
		default:
			sendErr(msg.ID, -32601, "Method not found")
		}
	}
}

// fakeMCPServerCmd returns a command that runs this test binary
// as the fake MCP server.
func fakeMCPServerCmd(t *testing.T) *exec.Cmd {
	t.Helper()
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestFakeMCPServerMain$")
	cmd.Env = append(os.Environ(), "GOPENCODDE_FAKE_MCP=1")
	return cmd
}

// writeMCPSettings writes settings.json with one local MCP server
// (the fake) into dir/.gopencode, and points HOME there.
func writeMCPSettings(t *testing.T, dir, serverCmd string) {
	t.Helper()
	// The registry caches on first load: forget any config a
	// previous test loaded, so this test discovers its own.
	resetMCPRegistryForTests()
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`{"mcpServers": {"demo": {"type": "local", "command": [%q]}}}`, serverCmd)
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(resetMCPRegistryForTests)
}

// --- naming ----------------------------------------------------------------

func TestMCPToolNameNormalization(t *testing.T) {
	cases := []struct{ server, tool, want string }{
		{"demo", "demo_echo", "demo_demo_echo"},
		{"my.server", "do-thing", "my_server_do-thing"},
		{"a b", "c/d", "a_b_c_d"},
		{"srv", "tool.name", "srv_tool_name"},
	}
	for _, tc := range cases {
		if got := mcpToolName(tc.server, tc.tool); got != tc.want {
			t.Errorf("mcpToolName(%q, %q) = %q, want %q", tc.server, tc.tool, got, tc.want)
		}
	}
}

// --- client against the fake server -----------------------------------------

func TestMCPClientAgainstFakeServer(t *testing.T) {
	cmd := fakeMCPServerCmd(t)
	// startMCPStdioClient takes a config; build the client by
	// hand from the helper command so the test does not depend on
	// the registry.
	c, err := startMCPStdioClientFromCmd("demo", cmd, t.TempDir())
	if err != nil {
		t.Fatalf("start client: %v", err)
	}
	defer c.close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.initialize(ctx); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if err := c.ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	tools, err := c.listTools(ctx)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	if len(tools) != 2 || tools[0].Name != "demo_echo" || tools[1].Name != "demo_fail" {
		t.Fatalf("tools = %v, want demo_echo + demo_fail", tools)
	}
	if tools[0].Description != "Echoes the message back." {
		t.Errorf("demo_echo description = %q", tools[0].Description)
	}
	res, err := c.callTool(ctx, "demo_echo", map[string]any{"message": "hola"})
	if err != nil {
		t.Fatalf("tools/call demo_echo: %v", err)
	}
	if res.IsError || mcpTextContent(res) != "echo: hola" {
		t.Errorf("demo_echo result = %q (isError=%v), want \"echo: hola\"", mcpTextContent(res), res.IsError)
	}
	res, err = c.callTool(ctx, "demo_fail", map[string]any{})
	if err != nil {
		t.Fatalf("tools/call demo_fail: %v", err)
	}
	if !res.IsError || mcpTextContent(res) != "boom" {
		t.Errorf("demo_fail result = %q (isError=%v), want isError with \"boom\"", mcpTextContent(res), res.IsError)
	}
	resources, templates, err := c.listResources(ctx)
	if err != nil {
		t.Fatalf("resources/list: %v", err)
	}
	if len(resources) != 1 || resources[0].URI != "demo://hello" || resources[0].Server != "demo" {
		t.Errorf("resources = %v, want one demo://hello", resources)
	}
	if len(templates) != 0 {
		t.Errorf("templates = %v, want none", templates)
	}
	raw, err := c.readResource(ctx, "demo://hello")
	if err != nil {
		t.Fatalf("resources/read: %v", err)
	}
	if !strings.Contains(string(raw), "hello from the demo resource") {
		t.Errorf("resources/read = %s, want the demo text", raw)
	}
}

// startMCPStdioClientFromCmd is startMCPStdioClient for a command
// the test built (the fake server helper): same framing and reader
// goroutines, but the process is already configured.
func startMCPStdioClientFromCmd(name string, cmd *exec.Cmd, workdir string) (*mcpStdioClient, error) {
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
	cmd.Dir = workdir
	if err := cmd.Start(); err != nil {
		return nil, err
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

// --- registry + executor ----------------------------------------------------

func TestMCPDiscoveryAndDispatch(t *testing.T) {
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	// The settings command cannot carry flags, so point the
	// config at a wrapper script that re-execs the test binary
	// as the fake server.
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-mcp.sh")
	scriptBody := "#!/bin/sh\nGOPENCODDE_FAKE_MCP=1 exec " + self + " -test.run=^TestFakeMCPServerMain$\n"
	if err := os.WriteFile(script, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMCPSettings(t, dir, script)

	workdir := t.TempDir()
	decls := globalMCPRegistry.toolDecls(workdir, "build")
	names := toolNames(decls)
	if len(names) != 2 || names[0] != "demo_demo_echo" || names[1] != "demo_demo_fail" {
		t.Fatalf("MCP decls = %v, want [demo_demo_echo demo_demo_fail]", names)
	}
	if got := globalMCPRegistry.toolDecls(workdir, "plan"); len(got) != 0 {
		t.Errorf("plan MCP decls = %v, want none (plan is read-only)", toolNames(got))
	}
	// The declarations reach the request through agentToolsForMode.
	all := agentToolsForMode("build")
	found := false
	for _, tl := range all {
		if tl.Function.Name == "demo_demo_echo" {
			found = true
		}
	}
	if !found {
		t.Errorf("agentToolsForMode(build) = %v, want demo_demo_echo declared", toolNames(all))
	}
	for _, tl := range agentToolsForMode("plan") {
		if strings.HasPrefix(tl.Function.Name, "demo_") {
			t.Errorf("agentToolsForMode(plan) declares MCP tool %q, want none", tl.Function.Name)
		}
	}

	// And the executor runs the call end to end, with permission.
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	call := openai.ToolCall{Function: openai.FunctionCall{Name: "demo_demo_echo", Arguments: `{"message":"hola"}`}}
	result, err := exec.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Execute demo_demo_echo: %v", err)
	}
	if result.Text != "echo: hola" {
		t.Errorf("Execute result = %q, want \"echo: hola\"", result.Text)
	}
	// isError from the server is an error the model is told about.
	call = openai.ToolCall{Function: openai.FunctionCall{Name: "demo_demo_fail", Arguments: `{}`}}
	if _, err := exec.Execute(context.Background(), call); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Execute demo_demo_fail err = %v, want an error mentioning \"boom\"", err)
	}
	// Permission rejection is an error, not a silent skip.
	execReject := newRealToolExecutor(workdir, func(context.Context, string, string) (string, error) { return "reject", nil })
	call = openai.ToolCall{Function: openai.FunctionCall{Name: "demo_demo_echo", Arguments: `{"message":"hola"}`}}
	if _, err := execReject.Execute(context.Background(), call); err == nil || !strings.Contains(err.Error(), "permission rejected") {
		t.Errorf("rejected call err = %v, want a permission rejection", err)
	}
}

func TestMCPResourceTools(t *testing.T) {
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-mcp.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nGOPENCODDE_FAKE_MCP=1 exec "+self+" -test.run=^TestFakeMCPServerMain$\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMCPSettings(t, dir, script)
	workdir := t.TempDir()
	exec := newRealToolExecutor(workdir, autoAcceptPermission)

	list, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "list_mcp_resources", Arguments: `{}`}})
	if err != nil {
		t.Fatalf("list_mcp_resources: %v", err)
	}
	if !strings.Contains(list.Text, "demo://hello") {
		t.Errorf("list_mcp_resources = %s, want demo://hello", list.Text)
	}
	read, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read_mcp_resource", Arguments: `{"server":"demo","uri":"demo://hello"}`}})
	if err != nil {
		t.Fatalf("read_mcp_resource: %v", err)
	}
	if read.Text != "hello from the demo resource" {
		t.Errorf("read_mcp_resource = %q, want the demo text", read.Text)
	}
	// Unknown server: a clear error, not a hang.
	if _, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read_mcp_resource", Arguments: `{"server":"nope","uri":"x://y"}`}}); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Errorf("read unknown server err = %v, want \"not connected\"", err)
	}
}

func TestMCPNoConfig(t *testing.T) {
	resetMCPRegistryForTests()
	isolateConfigDir(t)
	t.Cleanup(resetMCPRegistryForTests)
	workdir := t.TempDir()
	if got := globalMCPRegistry.toolDecls(workdir, "build"); len(got) != 0 {
		t.Errorf("toolDecls without config = %v, want none", toolNames(got))
	}
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	_, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "demo_demo_echo", Arguments: `{}`}})
	if err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("Execute without config err = %v, want \"unknown tool\"", err)
	}
	_, err = exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "list_mcp_resources", Arguments: `{}`}})
	if err == nil || !strings.Contains(err.Error(), "no MCP servers are configured") {
		t.Errorf("list_mcp_resources without config err = %v, want the no-servers message", err)
	}
}

func TestMCPServerCannotStart(t *testing.T) {
	resetMCPRegistryForTests()
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := `{"mcpServers": {"broken": {"type": "local", "command": ["/nonexistent/mcp-server-xyz"]}}}`
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(resetMCPRegistryForTests)
	workdir := t.TempDir()
	if got := globalMCPRegistry.toolDecls(workdir, "build"); len(got) != 0 {
		t.Errorf("toolDecls with a broken server = %v, want none (the server is skipped)", toolNames(got))
	}
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	_, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "broken_anything", Arguments: `{}`}})
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("Execute broken server err = %v, want \"not available\"", err)
	}
}

func TestMCPDisabledServerSkipped(t *testing.T) {
	resetMCPRegistryForTests()
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`{"mcpServers": {"demo": {"type": "local", "command": [%q], "disabled": true}}}`, self)
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(resetMCPRegistryForTests)
	if got := globalMCPRegistry.toolDecls(t.TempDir(), "build"); len(got) != 0 {
		t.Errorf("toolDecls with a disabled server = %v, want none", toolNames(got))
	}
}

// --- remote transport -------------------------------------------------------

func TestMCPRemoteHTTPTransport(t *testing.T) {
	resetMCPRegistryForTests()
	// A minimal Streamable-HTTP MCP server: single-JSON responses.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg mcpRPCMessage
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var result any
		switch msg.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{
				"name": "remote_echo", "description": "Remote echo.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string"}}},
			}}}
		case "tools/call":
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "remote echo"}}, "isError": false}
		default:
			result = map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`{"mcpServers": {"remote": {"type": "remote", "url": %q}}}`, srv.URL)
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(resetMCPRegistryForTests)
	workdir := t.TempDir()
	decls := globalMCPRegistry.toolDecls(workdir, "build")
	if len(decls) != 1 || decls[0].Function.Name != "remote_remote_echo" {
		t.Fatalf("remote decls = %v, want [remote_remote_echo]", toolNames(decls))
	}
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	result, err := exec.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "remote_remote_echo", Arguments: `{"message":"hi"}`}})
	if err != nil {
		t.Fatalf("Execute remote tool: %v", err)
	}
	if result.Text != "remote echo" {
		t.Errorf("remote result = %q, want \"remote echo\"", result.Text)
	}
}

func TestMCPRemoteHTTPUnauthorized(t *testing.T) {
	resetMCPRegistryForTests()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`{"mcpServers": {"remote": {"type": "remote", "url": %q}}}`, srv.URL)
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(resetMCPRegistryForTests)
	if got := globalMCPRegistry.toolDecls(t.TempDir(), "build"); len(got) != 0 {
		t.Errorf("toolDecls with a 401 server = %v, want none", toolNames(got))
	}
	// The discovery error names the missing OAuth support.
	if globalMCPRegistry.discovery == nil || !strings.Contains(globalMCPRegistry.discovery.Error(), "OAuth") {
		t.Errorf("discovery error = %v, want it to mention OAuth", globalMCPRegistry.discovery)
	}
}
