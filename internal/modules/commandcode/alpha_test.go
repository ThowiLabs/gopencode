package commandcode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// fakeAlphaServer is an httptest stand-in for api.commandcode.ai:
// it records the last request (headers + decoded body) and
// answers /alpha/generate with a canned NDJSON stream, /alpha/whoami
// with a canned identity, or a canned HTTP error.
type fakeAlphaServer struct {
	t           *testing.T
	lastHeaders http.Header
	lastBody    map[string]any
	lastModel   string
	ndjson      string
	status      int
	errBody     string
	whoamiBody  string
}

func (f *fakeAlphaServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/alpha/whoami" {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, f.whoamiBody)
		return
	}
	if r.URL.Path != "/alpha/generate" {
		http.NotFound(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	f.lastHeaders = r.Header.Clone()
	if err := json.Unmarshal(raw, &f.lastBody); err != nil {
		f.t.Fatalf("fake server got an unreadable body: %v", err)
	}
	if params, ok := f.lastBody["params"].(map[string]any); ok {
		f.lastModel, _ = params["model"].(string)
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		fmt.Fprint(w, f.errBody)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	fmt.Fprint(w, f.ndjson)
}

func newFakeAlpha(t *testing.T, ndjson string) (*fakeAlphaServer, *httptest.Server) {
	t.Helper()
	f := &fakeAlphaServer{t: t, ndjson: ndjson, whoamiBody: `{"userId":"user_1","email":"a@example.com"}`}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func textTurnNDJSON() string {
	return strings.Join([]string{
		`{"type":"start"}`,
		`{"type":"reasoning-start","id":"reasoning-0"}`,
		`{"type":"reasoning-delta","id":"reasoning-0","text":"17 times 23 is "}`,
		`{"type":"reasoning-end","id":"reasoning-0"}`,
		`{"type":"text-start","id":"txt-0"}`,
		`{"type":"text-delta","id":"txt-0","text":"391"}`,
		`{"type":"text-end","id":"txt-0"}`,
		`{"type":"finish-step","finishReason":"stop","usage":{"inputTokens":120,"outputTokens":3,"cachedInputTokens":100}}`,
		"",
	}, "\n")
}

func TestAlphaTextTurn(t *testing.T) {
	f, srv := newFakeAlpha(t, textTurnNDJSON())
	client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "sess-1", WorkingDir: "/tmp/work"})
	client.baseURL = srv.URL
	var deltas []string
	resp, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "What is 17 * 23?"}},
	}, func(text string) { deltas = append(deltas, text) })
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if resp.Text != "391" {
		t.Fatalf("text = %q, want 391", resp.Text)
	}
	if len(deltas) != 1 || deltas[0] != "391" {
		t.Fatalf("deltas = %v, want [391]", deltas)
	}
	if resp.ReasoningContent != "17 times 23 is " {
		t.Fatalf("reasoning = %q", resp.ReasoningContent)
	}
	if resp.FinishReason != "stop" {
		t.Fatalf("finish = %q, want stop", resp.FinishReason)
	}
	if resp.PromptTokens != 120 || resp.CompletionTokens != 3 {
		t.Fatalf("usage = %d/%d, want 120/3", resp.PromptTokens, resp.CompletionTokens)
	}
	// The request: headers and envelope shape (wire-protocol.md).
	if got := f.lastHeaders.Get("Authorization"); got != "Bearer user_test-key" {
		t.Fatalf("Authorization = %q", got)
	}
	if got := f.lastHeaders.Get("x-cli-environment"); got != "production" {
		t.Fatalf("x-cli-environment = %q", got)
	}
	if got := f.lastHeaders.Get("x-command-code-version"); got != WireVersion {
		t.Fatalf("x-command-code-version = %q, want %s", got, WireVersion)
	}
	if got := f.lastHeaders.Get("x-session-id"); got != "sess-1" {
		t.Fatalf("x-session-id = %q, want sess-1", got)
	}
	if got := f.lastHeaders.Get("Accept"); got != "application/x-ndjson" {
		t.Fatalf("Accept = %q, want application/x-ndjson", got)
	}
	if _, ok := f.lastHeaders["X-Cmd-Zdr"]; ok {
		t.Fatal("x-cmd-zdr sent without ZDR enabled")
	}
	params, ok := f.lastBody["params"].(map[string]any)
	if !ok {
		t.Fatalf("body has no params: %v", f.lastBody)
	}
	if params["model"] != DefaultModelID {
		t.Fatalf("params.model = %v, want %s", params["model"], DefaultModelID)
	}
	if params["stream"] != true {
		t.Fatalf("params.stream = %v, want true", params["stream"])
	}
	if tools, ok := params["tools"].([]any); !ok || len(tools) != 0 {
		t.Fatalf("params.tools = %v, want an empty array in phase 2", params["tools"])
	}
	if params["max_tokens"] == nil {
		t.Fatal("params.max_tokens missing")
	}
	// The strict config envelope: every field present.
	config, ok := f.lastBody["config"].(map[string]any)
	if !ok {
		t.Fatalf("body has no config: %v", f.lastBody)
	}
	for _, field := range []string{"workingDir", "date", "environment", "structure", "isGitRepo", "currentBranch", "mainBranch", "gitStatus", "recentCommits"} {
		if _, ok := config[field]; !ok {
			t.Fatalf("config missing %q", field)
		}
	}
	if config["workingDir"] != "/tmp/work" {
		t.Fatalf("config.workingDir = %v, want /tmp/work", config["workingDir"])
	}
	if config["environment"] != "production" || config["isGitRepo"] != false {
		t.Fatalf("config = %v", config)
	}
	if f.lastBody["memory"] != "" || f.lastBody["taste"] != nil || f.lastBody["skills"] != nil {
		t.Fatalf("sidecars = %v, want memory \"\" and null taste/skills", f.lastBody)
	}
	if f.lastBody["permissionMode"] != "standard" {
		t.Fatalf("permissionMode = %v, want standard", f.lastBody["permissionMode"])
	}
	// System messages go to params.system, not into messages.
	if params["system"] != "" {
		t.Fatalf("params.system = %v, want empty (no system message sent)", params["system"])
	}
	msgs, ok := params["messages"].([]any)
	if !ok || len(msgs) != 1 {
		t.Fatalf("params.messages = %v, want the single user message", params["messages"])
	}
}

func TestAlphaSystemPrompt(t *testing.T) {
	f, srv := newFakeAlpha(t, textTurnNDJSON())
	client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "s"})
	client.baseURL = srv.URL
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model: DefaultModelID,
		Messages: []openai.Message{
			{Role: "system", Content: "You are a coding agent."},
			{Role: "system", Content: "Use tabs."},
			{Role: "user", Content: "hi"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	params := f.lastBody["params"].(map[string]any)
	if params["system"] != "You are a coding agent.\n\nUse tabs." {
		t.Fatalf("params.system = %q", params["system"])
	}
	msgs := params["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("params.messages = %d, want only the user message", len(msgs))
	}
}

func TestAlphaMissingKey(t *testing.T) {
	_, srv := newFakeAlpha(t, textTurnNDJSON())
	client := newAlphaClient("", module.TransportOpts{SessionID: "s"})
	client.baseURL = srv.URL
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "No Command Code API key") {
		t.Fatalf("err = %v, want the missing-key error", err)
	}
}

func TestAlphaHTTPError(t *testing.T) {
	cases := []struct{ status int; body string }{
		{401, `{"error":{"message":"invalid key","type":"authentication_error"}}`},
		{402, `{"error":{"message":"out of credits","type":"billing_error"}}`},
		{403, `{"error":{"message":"model not in plan","type":"permission_error","code":"MODEL_NOT_IN_PLAN"}}`},
		{429, `{"error":{"message":"slow down"}}`},
		{500, `{"error":{"message":"upstream boom"}}`},
	}
	for _, tc := range cases {
		f, srv := newFakeAlpha(t, "")
		f.status = tc.status
		f.errBody = tc.body
		client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "s"})
		client.baseURL = srv.URL
		_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
			Model:    DefaultModelID,
			Messages: []openai.Message{{Role: "user", Content: "hi"}},
		}, nil)
		if err == nil {
			t.Fatalf("status %d: no error", tc.status)
		}
		// Phase 2: pi's plain error shape (classification is
		// phase 3). The status and the gateway's message must
		// both be in it.
		if !strings.Contains(err.Error(), fmt.Sprintf("Command Code %d", tc.status)) {
			t.Fatalf("status %d: err = %v, want the Command Code status", tc.status, err)
		}
		srv.Close()
	}
}

func TestAlphaStreamErrorEvent(t *testing.T) {
	_, srv := newFakeAlpha(t, "{\"type\":\"error\",\"message\":\"gateway exploded\"}\n")
	client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "s"})
	client.baseURL = srv.URL
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err == nil || err.Error() != "gateway exploded" {
		t.Fatalf("err = %v, want the gateway message", err)
	}
}

func TestAlphaNoTerminalEvent(t *testing.T) {
	_, srv := newFakeAlpha(t, "{\"type\":\"text-delta\",\"id\":\"txt-0\",\"text\":\"half\"}\n")
	client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "s"})
	client.baseURL = srv.URL
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "before a terminal event") {
		t.Fatalf("err = %v, want the no-terminal-event error", err)
	}
}

func TestAlphaSessionIDRandom(t *testing.T) {
	f, srv := newFakeAlpha(t, textTurnNDJSON())
	client := newAlphaClient("user_test-key", module.TransportOpts{})
	client.baseURL = srv.URL
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if got := f.lastHeaders.Get("x-session-id"); got == "" {
		t.Fatal("x-session-id empty with no session id given, want a random UUID")
	}
}

func TestWhoami(t *testing.T) {
	_, srv := newFakeAlpha(t, "")
	client := newAlphaClient("user_test-key", module.TransportOpts{})
	client.baseURL = srv.URL
	doc, err := client.Whoami(context.Background())
	if err != nil {
		t.Fatalf("whoami: %v", err)
	}
	if doc["userId"] != "user_1" {
		t.Fatalf("whoami = %v, want user_1", doc)
	}
}
