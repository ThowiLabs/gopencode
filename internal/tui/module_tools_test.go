package tui

// Tests for the module-tools host seam (module_host.go): the
// host collects an enabled provider module's tools and
// dispatches calls to it with the deny-list ports of other
// running modules, a disabled provider's tools vanish, and
// Activity trace/strip events land as a green row in the
// active tab plus a strip summary row. Fake modules only.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// testToolModule is a fake tool-provider module.
type testToolModule struct {
	calls []module.ModuleToolRequest
	opts  []module.StartOptions
}

func (s *testToolModule) ID() string      { return "testtools" }
func (s *testToolModule) Name() string    { return "Test tools" }
func (s *testToolModule) Version() string { return "0.1.0" }

func (s *testToolModule) Tools() []module.ModuleToolDef {
	return []module.ModuleToolDef{
		{Name: "tunnel_start", Title: "Start a public tunnel",
			InputSchema: json.RawMessage(`{"type":"object"}`), Destructive: true, OpenWorld: true},
		{Name: "tunnel_list", Title: "List public tunnels",
			InputSchema: json.RawMessage(`{"type":"object"}`), ReadOnly: true, Idempotent: true},
	}
}

func (s *testToolModule) CallTool(ctx context.Context, host module.TaskHost, opts module.StartOptions, req module.ModuleToolRequest) (module.ModuleToolResult, error) {
	s.calls = append(s.calls, req)
	s.opts = append(s.opts, opts)
	return module.ModuleToolResult{Text: "did " + req.Name}, nil
}

func TestModuleToolsHostSeamDispatchAndDisable(t *testing.T) {
	m, srv := testModelWithServerModule(t)
	tools := &testToolModule{}
	if err := m.modules.Register(tools); err != nil {
		t.Fatal(err)
	}
	// The server module is running on 127.0.0.1:9999: its
	// port is the deny list the provider is handed.
	if _, err := srv.Start(m.taskHost(), module.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	host := m.taskHost()

	defs := host.ModuleTools()
	if len(defs) != 2 || defs[0].Name != "tunnel_start" || defs[1].Name != "tunnel_list" {
		t.Fatalf("ModuleTools = %+v", defs)
	}
	res, err := host.CallModuleTool(context.Background(), module.ModuleToolRequest{
		Client: module.ClientInfo{ID: "client:chatgpt", Name: "ChatGPT", Kind: "mcp"},
		Name:   "tunnel_start",
		Args:   json.RawMessage(`{"port":5173}`),
	})
	if err != nil || res.Text != "did tunnel_start" {
		t.Fatalf("CallModuleTool = %+v err=%v", res, err)
	}
	if len(tools.calls) != 1 || tools.calls[0].Client.Name != "ChatGPT" {
		t.Fatalf("provider calls = %+v", tools.calls)
	}
	if len(tools.opts) != 1 || len(tools.opts[0].ModuleListenPorts) != 1 ||
		tools.opts[0].ModuleListenPorts[0] != 9999 {
		t.Fatalf("provider opts = %+v, want deny list [9999]", tools.opts)
	}
	if tools.opts[0].ConfigDir == "" {
		t.Fatal("provider opts carry no config dir")
	}

	// Unknown tool: an error, indistinguishable.
	if _, err := host.CallModuleTool(context.Background(), module.ModuleToolRequest{Name: "nope"}); err == nil ||
		!strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("unknown tool err = %v", err)
	}

	// Disabling the provider removes its tools from the seam
	// (the already-handed-out host sees it through the synced
	// mirror) and dispatch refuses them as unknown.
	m.setModuleDisabled("testtools", true)
	if defs := host.ModuleTools(); len(defs) != 0 {
		t.Fatalf("ModuleTools after disable = %+v, want none", defs)
	}
	if _, err := host.CallModuleTool(context.Background(), module.ModuleToolRequest{Name: "tunnel_start"}); err == nil {
		t.Fatal("disabled provider still dispatched")
	}
	m.setModuleDisabled("testtools", false)
	if defs := host.ModuleTools(); len(defs) != 2 {
		t.Fatalf("ModuleTools after re-enable = %+v", defs)
	}
}

func TestModuleActivityTraceAndStripRows(t *testing.T) {
	m, _ := testModelWithServerModule(t)
	strip := "1 tunnel · my-site ↑ abc.gradio.live"
	m.handleModuleActivity(module.ActivityEvent{
		ModuleID:   "tunnels",
		Kind:       module.ActivityTunnel,
		Trace:      "ChatGPT started tunnel my-site for 127.0.0.1:5173.",
		TraceActor: module.ClientInfo{Name: "ChatGPT", Kind: "mcp"},
		Strip:      &strip,
	})

	// Green trace row in the active tab, naming the actor.
	msgs := m.cur().messages
	if len(msgs) != 1 || msgs[0].Role != "system" ||
		!strings.Contains(msgs[0].Body, "ChatGPT started tunnel my-site") ||
		msgs[0].OriginClient != "ChatGPT" || msgs[0].OriginKind != "mcp" {
		t.Fatalf("trace message = %+v", msgs)
	}
	if rendered := m.renderTranscript(); !strings.Contains(stripANSI(rendered), "ChatGPT started tunnel") {
		t.Fatalf("transcript missing trace:\n%s", stripANSI(rendered))
	}

	// Strip summary row: host only, no full URL.
	rows := m.serverStatusRows()
	if len(rows) != 1 || !strings.Contains(stripANSI(rows[0]), "1 tunnel · my-site ↑ abc.gradio.live") ||
		strings.Contains(rows[0], "https://") {
		t.Fatalf("strip rows = %q", rows)
	}
	if stripText := stripANSI(strings.Join(m.statusStrip(), "\n")); !strings.Contains(stripText, "abc.gradio.live") {
		t.Fatalf("status strip missing tunnel summary:\n%s", stripText)
	}

	// A user trace and a cleared strip.
	empty := ""
	m.handleModuleActivity(module.ActivityEvent{
		ModuleID:   "tunnels",
		Kind:       module.ActivityTunnel,
		Trace:      "user stopped tunnel my-site.",
		TraceActor: module.ClientInfo{Name: "user"},
		Strip:      &empty,
	})
	if rows := m.serverStatusRows(); len(rows) != 0 {
		t.Fatalf("strip rows after clear = %q, want none", rows)
	}
	msgs = m.cur().messages
	if len(msgs) != 2 || msgs[1].OriginClient != "user" {
		t.Fatalf("user trace = %+v", msgs)
	}
}
