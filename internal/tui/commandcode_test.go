package tui

// Tests for the CommandCode turn through the real agent loop:
// the fake gateway answers with tool calls, the real executor
// runs them, and the loop feeds the results back until the model
// answers with text. No real gateway, no API key — the transport
// is pointed at the fake with COMMANDCODE_BASE_URL, the same
// hook the tmux verification uses.
import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/modules/commandcode"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// fakeAlphaTurnServer serves POST /alpha/generate with one
// scripted NDJSON reply per request (scripts[i] for the i-th
// request; the last script repeats) and records every decoded
// request envelope, in order.
type fakeAlphaTurnServer struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []map[string]any
	scripts [][]string
}

func newFakeAlphaTurnServer(t *testing.T, scripts ...[]string) *fakeAlphaTurnServer {
	t.Helper()
	f := &fakeAlphaTurnServer{scripts: scripts}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The fake is a Go-plan gateway: the Provider API
		// refuses with upgrade_required, so the plan-aware
		// routing falls back to /alpha/generate.
		if r.URL.Path == "/provider/v1/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":"upgrade_required","message":"Your Go plan doesn't include API access."}}`)
			return
		}
		if r.URL.Path != "/alpha/generate" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			f.mu.Lock()
			f.bodies = append(f.bodies, body)
			f.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		f.mu.Lock()
		n := len(f.bodies) - 1
		if n >= len(f.scripts) {
			n = len(f.scripts) - 1
		}
		script := f.scripts[n]
		f.mu.Unlock()
		for _, line := range script {
			fmt.Fprintln(w, line)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAlphaTurnServer) requests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, len(f.bodies))
	copy(out, f.bodies)
	return out
}

// commandCodeTransport builds the module transport pointed at
// the fake server, through the real Provider.NewTransport path.
func commandCodeTransport(t *testing.T, srv *fakeAlphaTurnServer) module.ChatTransport {
	t.Helper()
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	transport, err := (&commandcode.Provider{}).NewTransport("user_test-key", module.TransportOpts{SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	return transport
}

// runCommandCodeLoop runs the real agent loop with the real tool
// executor (auto-accept) in a temp workdir holding notes.txt,
// and returns the loop's events.
func runCommandCodeLoop(t *testing.T, transport module.ChatTransport, history []openai.Message) []agentEvent {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	workdir := filepath.Join(home, "work")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "notes.txt"), []byte("hello from notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var events []agentEvent
	sysPrompts := agentSystemPromptParts("build", agentPromptInfo{
		ModelName:  commandcode.DefaultModelID,
		ProviderID: "commandcode",
		ModelID:    commandcode.DefaultModelID,
		Workdir:    workdir,
	})
	exec := newRealToolExecutor(workdir, autoAcceptPermission)
	runAgentLoop(context.Background(), transport, commandcode.DefaultModelID, 0, false, "build", sysPrompts, 0, history, exec, func(ev agentEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	return events
}

func TestCommandCodeLoopToolRound(t *testing.T) {
	// Round 1: the model calls read and shell in parallel.
	// Round 2: it answers with text. The loop must run both
	// tools with the real executor, feed the results back as
	// tool messages, and finish with the final text.
	srv := newFakeAlphaTurnServer(t,
		[]string{
			`{"type":"tool-input-start","id":"call_1","toolName":"read"}`,
			`{"type":"tool-input-delta","id":"call_1","delta":"{\"path\":\"notes.txt\"}"}`,
			`{"type":"tool-input-end","id":"call_1","toolName":"read"}`,
			`{"type":"tool-input-start","id":"call_2","toolName":"shell"}`,
			`{"type":"tool-input-delta","id":"call_2","delta":"{\"command\":\"echo hello-shell\"}"}`,
			`{"type":"tool-input-end","id":"call_2","toolName":"shell"}`,
			`{"type":"finish-step","finishReason":"tool-calls"}`,
		},
		[]string{
			`{"type":"text-delta","id":"txt-0","text":"The notes say hello."}`,
			`{"type":"finish-step","finishReason":"stop"}`,
		},
	)
	events := runCommandCodeLoop(t, commandCodeTransport(t, srv),
		[]openai.Message{{Role: "user", Content: "read notes.txt and run echo hello-shell"}})
	var kinds []string
	var done *agentEvent
	var toolCalls, toolResults int
	for i := range events {
		kinds = append(kinds, events[i].kind)
		switch events[i].kind {
		case "done":
			done = &events[i]
		case "toolCall":
			toolCalls++
		case "toolResult":
			toolResults++
		}
	}
	if toolCalls != 2 || toolResults != 2 {
		t.Fatalf("event kinds = %v, want 2 toolCall + 2 toolResult", kinds)
	}
	if done == nil || done.text != "The notes say hello." {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2 (tool round + final)", len(reqs))
	}
	// The first request declares the tools with input_schema.
	params, _ := reqs[0]["params"].(map[string]any)
	tools, _ := params["tools"].([]any)
	names := map[string]bool{}
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		names[tool["name"].(string)] = true
		if _, ok := tool["input_schema"].(map[string]any); !ok {
			t.Fatalf("tool %v has no input_schema object", tool)
		}
	}
	for _, want := range []string{"read", "shell"} {
		if !names[want] {
			t.Fatalf("declared tools = %v, want %q", names, want)
		}
	}
	// The second request carries the tool results back: one
	// role:"tool" message with a tool-result per call, holding
	// the real executor output.
	params2, _ := reqs[1]["params"].(map[string]any)
	msgs, _ := params2["messages"].([]any)
	var results []string
	for _, raw := range msgs {
		msg, _ := raw.(map[string]any)
		if msg["role"] != "tool" {
			continue
		}
		for _, part := range msg["content"].([]any) {
			p, _ := part.(map[string]any)
			if p["type"] == "tool-result" {
				out, _ := p["output"].(map[string]any)
				results = append(results, out["value"].(string))
			}
		}
	}
	if len(results) != 2 {
		t.Fatalf("second request tool results = %v, want 2", results)
	}
	joined := strings.Join(results, "\n")
	if !strings.Contains(joined, "hello from notes") || !strings.Contains(joined, "hello-shell") {
		t.Fatalf("tool results = %q, want the real read + shell output", joined)
	}
}

func TestCommandCodeLoopIncompleteToolCall(t *testing.T) {
	// The model starts a read call and never finishes its
	// arguments: the call is never executed, and the turn does
	// NOT end — the incomplete call goes back as an error tool
	// result, and the model reissues the call with complete
	// arguments on the next round.
	srv := newFakeAlphaTurnServer(t,
		[]string{
			`{"type":"tool-input-start","id":"call_1","toolName":"read"}`,
			`{"type":"tool-input-delta","id":"call_1","delta":"{\"path\": \"notes"}`,
			`{"type":"tool-input-end","id":"call_1","toolName":"read"}`,
			`{"type":"finish-step","finishReason":"tool-calls"}`,
		},
		[]string{
			`{"type":"tool-input-start","id":"call_2","toolName":"read"}`,
			`{"type":"tool-input-delta","id":"call_2","delta":"{\"path\":\"notes.txt\"}"}`,
			`{"type":"tool-input-end","id":"call_2","toolName":"read"}`,
			`{"type":"finish-step","finishReason":"tool-calls"}`,
		},
		[]string{
			`{"type":"text-delta","id":"txt-0","text":"The notes say hello."}`,
			`{"type":"finish-step","finishReason":"stop"}`,
		},
	)
	events := runCommandCodeLoop(t, commandCodeTransport(t, srv),
		[]openai.Message{{Role: "user", Content: "read notes.txt"}})
	var done *agentEvent
	for i := range events {
		if events[i].kind == "error" {
			t.Fatalf("events = %+v, want no error event (the turn retries)", events)
		}
		if events[i].kind == "done" {
			done = &events[i]
		}
	}
	if done == nil || done.text != "The notes say hello." {
		t.Fatalf("done event = %+v, want the final text", done)
	}
	if len(srv.requests()) != 3 {
		t.Fatalf("server saw %d requests, want 3 (truncated round + reissue + final)", len(srv.requests()))
	}
	toolResults := func(req map[string]any) []string {
		params, _ := req["params"].(map[string]any)
		msgs, _ := params["messages"].([]any)
		var out []string
		for _, raw := range msgs {
			msg, _ := raw.(map[string]any)
			if msg["role"] != "tool" {
				continue
			}
			for _, part := range msg["content"].([]any) {
				p, _ := part.(map[string]any)
				if p["type"] == "tool-result" {
					res, _ := p["output"].(map[string]any)
					out = append(out, res["value"].(string))
				}
			}
		}
		return out
	}
	joined := strings.Join(toolResults(srv.requests()[1]), "\n")
	if !strings.Contains(joined, "tool.input-incomplete") || !strings.Contains(joined, "read (call_1)") {
		t.Fatalf("second request tool results = %q, want the tool.input-incomplete error for the read call (call_1)", joined)
	}
	joined = strings.Join(toolResults(srv.requests()[2]), "\n")
	if !strings.Contains(joined, "hello from notes") {
		t.Fatalf("third request tool results = %q, want the reissued read call's output", joined)
	}
}
