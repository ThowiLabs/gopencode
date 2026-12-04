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
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// fakeAlphaServer is an httptest stand-in for api.commandcode.ai:
// it records the last request (headers + decoded body) and
// answers /alpha/generate with a canned NDJSON stream, /alpha/whoami
// with a canned identity, or a canned HTTP error.
type fakeAlphaServer struct {
	t              *testing.T
	lastHeaders    http.Header
	lastBody       map[string]any
	lastModel      string
	ndjson         string
	status         int
	errBody        string
	whoamiBody     string
	whoamiLimitsBody string
	modelsBody     string
	modelsStatus   int
	lastModelsAuth string
	lastModelsUA   string
	creditsBody      string
	creditsStatus    int
	subscriptionsBody string
	subscriptionsStatus int
	summaryBody      string
	summaryStatus    int
	lastSummarySince string
}

func (f *fakeAlphaServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/alpha/whoami" {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("limits") == "1" {
			if f.whoamiLimitsBody != "" {
				fmt.Fprint(w, f.whoamiLimitsBody)
				return
			}
			fmt.Fprint(w, `{"org":{"id":"org_1","login":"acme"},"user":{"userName":"ada"}}`)
			return
		}
		fmt.Fprint(w, f.whoamiBody)
		return
	}
	if r.URL.Path == "/alpha/billing/credits" {
		if f.creditsStatus != 0 {
			w.WriteHeader(f.creditsStatus)
			fmt.Fprint(w, f.creditsBody)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, f.creditsBody)
		return
	}
	if r.URL.Path == "/alpha/billing/subscriptions" {
		if f.subscriptionsStatus != 0 {
			w.WriteHeader(f.subscriptionsStatus)
			fmt.Fprint(w, f.subscriptionsBody)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, f.subscriptionsBody)
		return
	}
	if r.URL.Path == "/alpha/usage/summary" {
		f.lastSummarySince = r.URL.Query().Get("since")
		if f.summaryStatus != 0 {
			w.WriteHeader(f.summaryStatus)
			fmt.Fprint(w, f.summaryBody)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, f.summaryBody)
		return
	}
	if r.URL.Path == "/provider/v1/models" {
		f.lastModelsAuth = r.Header.Get("Authorization")
		f.lastModelsUA = r.Header.Get("User-Agent")
		if f.modelsStatus != 0 {
			w.WriteHeader(f.modelsStatus)
			fmt.Fprint(w, f.modelsBody)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if f.modelsBody != "" {
			fmt.Fprint(w, f.modelsBody)
			return
		}
		fmt.Fprint(w, `{"data":[]}`)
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

// newAlphaTestClient builds a transport pointed at the fake
// server with retries disabled, so an error-path test fails fast
// instead of waiting out the backoff (retry behaviour itself is
// covered by TestAlphaRetries).
func newAlphaTestClient(srv *httptest.Server) *AlphaClient {
	client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "s"})
	client.baseURL = srv.URL
	client.maxRetries = -1
	return client
}

// newAlphaRetryClient builds a transport pointed at the fake
// server with tiny retry gaps, so a retry test runs in
// milliseconds instead of the production 2 s base delay.
func newAlphaRetryClient(srv *httptest.Server, maxRetries int) *AlphaClient {
	client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "s"})
	client.baseURL = srv.URL
	client.maxRetries = maxRetries
	client.retryBaseDelay = time.Millisecond
	client.retryMaxDelay = time.Millisecond
	return client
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
	cases := []struct {
		status int
		body   string
		class  openai.ErrorClass
	}{
		{401, `{"error":{"message":"invalid key","type":"authentication_error"}}`, openai.ClassAuth},
		{402, `{"error":{"message":"out of credits","type":"billing_error"}}`, openai.ClassQuota},
		{403, `{"error":{"message":"model not in plan","type":"permission_error","code":"MODEL_NOT_IN_PLAN"}}`, openai.ClassQuota},
		{403, `{"error":{"message":"Your Go plan doesn't include API access. Upgrade to Pro or higher.","type":"permission_error","code":"upgrade_required"}}`, openai.ClassQuota},
		{403, `{"error":{"message":"forbidden","type":"permission_error"}}`, openai.ClassAuth},
		{429, `{"error":{"message":"slow down"}}`, openai.ClassRateLimit},
		{429, `{"error":{"message":"insufficient quota, come back tomorrow"}}`, openai.ClassQuota},
		{500, `{"error":{"message":"upstream boom"}}`, openai.ClassOverloaded},
		{413, `{"error":{"message":"prompt is too long"}}`, openai.ClassOverflow},
		{400, `{"error":{"message":"bad schema","code":"invalid_request"}}`, openai.ClassInvalidRequest},
	}
	for _, tc := range cases {
		f, srv := newFakeAlpha(t, "")
		f.status = tc.status
		f.errBody = tc.body
		client := newAlphaTestClient(srv)
		_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
			Model:    DefaultModelID,
			Messages: []openai.Message{{Role: "user", Content: "hi"}},
		}, nil)
		if err == nil {
			t.Fatalf("status %d %q: no error", tc.status, tc.body)
		}
		perr, ok := err.(*openai.ProviderError)
		if !ok {
			t.Fatalf("status %d %q: err = %T, want *openai.ProviderError", tc.status, tc.body, err)
		}
		if perr.Class != tc.class {
			t.Fatalf("status %d %q: class = %q, want %q (err = %v)", tc.status, tc.body, perr.Class, tc.class, err)
		}
		// The status and the gateway's message must both be
		// in the error: the TUI shows err.Error().
		if !strings.Contains(err.Error(), fmt.Sprintf("provider returned %d", tc.status)) {
			t.Fatalf("status %d: err = %v, want the status in it", tc.status, err)
		}
		srv.Close()
	}
}

func TestAlphaStreamErrorEvent(t *testing.T) {
	_, srv := newFakeAlpha(t, "{\"type\":\"error\",\"message\":\"gateway exploded\"}\n")
	client := newAlphaTestClient(srv)
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err == nil || err.Error() != "gateway exploded" {
		t.Fatalf("err = %v, want the gateway message", err)
	}
	// A plan error sent as a stream event classifies as quota,
	// not auth: the message must say "switch models", not blame
	// the key.
	_, srv2 := newFakeAlpha(t, "{\"type\":\"error\",\"message\":\"Your Go plan doesn't include API access. Upgrade to Pro or higher.\"}\n")
	client2 := newAlphaTestClient(srv2)
	_, err = client2.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	perr, ok := err.(*openai.ProviderError)
	if !ok || perr.Class != openai.ClassQuota {
		t.Fatalf("err = %v (%T), want a ClassQuota *openai.ProviderError", err, err)
	}
	if !strings.Contains(perr.UserMessage(), "switch models") {
		t.Fatalf("UserMessage = %q, want the switch-models advice", perr.UserMessage())
	}
}

func TestAlphaNoTerminalEvent(t *testing.T) {
	_, srv := newFakeAlpha(t, "{\"type\":\"text-delta\",\"id\":\"txt-0\",\"text\":\"half\"}\n")
	client := newAlphaTestClient(srv)
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	// A stream cut without a terminal event is a retryable
	// network failure (the retry loop would try again; with
	// retries disabled the classified error comes back).
	perr, ok := err.(*openai.ProviderError)
	if !ok || perr.Class != openai.ClassNetwork || !perr.Retryable() {
		t.Fatalf("err = %v (%T), want a retryable ClassNetwork *openai.ProviderError", err, err)
	}
}

func TestAlphaToolCallDelivery(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"type":"tool-input-start","id":"call_1","toolName":"read"}`,
		`{"type":"tool-input-delta","id":"call_1","delta":"{\"path\":"}`,
		`{"type":"tool-input-delta","id":"call_1","delta":"\"notes.txt\"}"}`,
		`{"type":"tool-input-end","id":"call_1","toolName":"read"}`,
		`{"type":"finish-step","finishReason":"tool-calls","usage":{"inputTokens":50,"outputTokens":10}}`,
		"",
	}, "\n")
	_, srv := newFakeAlpha(t, ndjson)
	client := newAlphaTestClient(srv)
	var delivered []openai.ToolCall
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "read notes.txt"}},
		Tools: []openai.Tool{{
			Type:     "function",
			Function: openai.ToolFunction{Name: "read", Description: "Read a file", Parameters: map[string]any{"type": "object"}},
		}},
	}, nil, func(ev openai.ToolCallEvent) {
		delivered = append(delivered, ev.Call)
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(delivered) != 1 || delivered[0].ID != "call_1" || delivered[0].Function.Name != "read" {
		t.Fatalf("delivered = %+v, want the read call once", delivered)
	}
	if delivered[0].Function.Arguments != `{"path":"notes.txt"}` {
		t.Fatalf("delivered args = %q, want the assembled JSON", delivered[0].Function.Arguments)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_1" {
		t.Fatalf("resp.ToolCalls = %+v, want the call (fallback dispatch)", resp.ToolCalls)
	}
	if len(resp.IncompleteToolCalls) != 0 {
		t.Fatalf("resp.IncompleteToolCalls = %+v, want none", resp.IncompleteToolCalls)
	}
	if resp.FinishReason != "tool_calls" {
		t.Fatalf("FinishReason = %q, want tool_calls", resp.FinishReason)
	}
	// The declared tool reached the gateway as input_schema.
	f, srv2 := newFakeAlpha(t, ndjson)
	client2 := newAlphaTestClient(srv2)
	_, err = client2.ChatCompletionStreamWithToolCalls(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "read notes.txt"}},
		Tools: []openai.Tool{{
			Type:     "function",
			Function: openai.ToolFunction{Name: "read", Description: "Read a file", Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}}},
		}},
	}, nil, nil)
	if err != nil {
		t.Fatalf("second call err = %v", err)
	}
	params, _ := f.lastBody["params"].(map[string]any)
	tools, _ := params["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("envelope tools = %v, want the declared read tool", params["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if tool["name"] != "read" || tool["description"] != "Read a file" {
		t.Fatalf("envelope tool = %v, want name read + description", tool)
	}
	schema, _ := tool["input_schema"].(map[string]any)
	if schema["type"] != "object" {
		t.Fatalf("envelope tool input_schema = %v, want the JSON Schema object", tool["input_schema"])
	}
}

func TestAlphaToolCallFallbackEvent(t *testing.T) {
	// A lone tool-call event carrying the full input object
	// (pi's fallback shape, no deltas) still delivers.
	ndjson := strings.Join([]string{
		`{"type":"tool-call","toolCallId":"call_9","toolName":"shell","input":{"command":"echo hi"}}`,
		`{"type":"finish-step","finishReason":"tool-calls"}`,
		"",
	}, "\n")
	_, srv := newFakeAlpha(t, ndjson)
	client := newAlphaTestClient(srv)
	var delivered []openai.ToolCall
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "run echo"}},
	}, nil, func(ev openai.ToolCallEvent) {
		delivered = append(delivered, ev.Call)
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(delivered) != 1 || delivered[0].Function.Name != "shell" || delivered[0].Function.Arguments != `{"command":"echo hi"}` {
		t.Fatalf("delivered = %+v, want the shell call with its object input", delivered)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("resp.ToolCalls = %+v, want the call", resp.ToolCalls)
	}
}

func TestAlphaIncompleteToolCall(t *testing.T) {
	// The call ends with arguments that are not valid, complete
	// JSON: never delivered, never executed — it lands in
	// IncompleteToolCalls and the turn ends naming it.
	ndjson := strings.Join([]string{
		`{"type":"tool-input-start","id":"call_1","toolName":"read"}`,
		`{"type":"tool-input-delta","id":"call_1","delta":"{\"path\": \"notes"}`,
		`{"type":"tool-input-end","id":"call_1","toolName":"read"}`,
		`{"type":"finish-step","finishReason":"tool-calls"}`,
		"",
	}, "\n")
	_, srv := newFakeAlpha(t, ndjson)
	client := newAlphaTestClient(srv)
	delivered := 0
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "read notes.txt"}},
	}, nil, func(openai.ToolCallEvent) { delivered++ })
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if delivered != 0 {
		t.Fatalf("delivered %d calls, want 0 (incomplete calls never execute)", delivered)
	}
	if len(resp.ToolCalls) != 0 {
		t.Fatalf("resp.ToolCalls = %+v, want none", resp.ToolCalls)
	}
	if len(resp.IncompleteToolCalls) != 1 || resp.IncompleteToolCalls[0].ID != "call_1" {
		t.Fatalf("resp.IncompleteToolCalls = %+v, want the unfinished read call", resp.IncompleteToolCalls)
	}
}

func TestAlphaIncompleteToolCallUnended(t *testing.T) {
	// The call never gets its end event before the terminal
	// event: incomplete as well.
	ndjson := strings.Join([]string{
		`{"type":"tool-input-start","id":"call_1","toolName":"read"}`,
		`{"type":"tool-input-delta","id":"call_1","delta":"{\"path\":\"notes.txt\"}"}`,
		`{"type":"finish-step","finishReason":"stop"}`,
		"",
	}, "\n")
	_, srv := newFakeAlpha(t, ndjson)
	client := newAlphaTestClient(srv)
	delivered := 0
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "read notes.txt"}},
	}, nil, func(openai.ToolCallEvent) { delivered++ })
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if delivered != 0 || len(resp.IncompleteToolCalls) != 1 {
		t.Fatalf("delivered = %d, incomplete = %+v, want 0 delivered and 1 incomplete", delivered, resp.IncompleteToolCalls)
	}
}

func TestAlphaRetries(t *testing.T) {
	// 500, 500, then success: the transport retries twice and
	// returns the third attempt's reply.
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits <= 2 {
			w.WriteHeader(500)
			fmt.Fprint(w, `{"error":{"message":"upstream boom"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, textTurnNDJSON())
	}))
	t.Cleanup(srv.Close)
	client := newAlphaRetryClient(srv, 10)
	var retries []openai.RetryEvent
	client.SetOnRetry(func(re openai.RetryEvent) { retries = append(retries, re) })
	resp, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("err = %v, want the third attempt to succeed", err)
	}
	if resp.Text != "391" {
		t.Fatalf("resp.Text = %q, want 391", resp.Text)
	}
	if hits != 3 {
		t.Fatalf("server saw %d requests, want 3", hits)
	}
	if len(retries) != 2 || retries[0].Attempt != 1 || retries[1].Attempt != 2 {
		t.Fatalf("retries = %+v, want attempts 1 and 2", retries)
	}
	if retries[0].Err == nil {
		t.Fatal("retry event carries no error")
	}
}

func TestAlphaNoRetryOnAuth(t *testing.T) {
	// 401 is never retried: one request, no OnRetry call.
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(401)
		fmt.Fprint(w, `{"error":{"message":"invalid key"}}`)
	}))
	t.Cleanup(srv.Close)
	client := newAlphaRetryClient(srv, 10)
	retried := false
	client.SetOnRetry(func(openai.RetryEvent) { retried = true })
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err == nil {
		t.Fatal("no error for 401")
	}
	if hits != 1 || retried {
		t.Fatalf("hits = %d, retried = %v, want 1 request and no retry", hits, retried)
	}
}

func TestAlphaRetryAfterHonoured(t *testing.T) {
	// A 429 with Retry-After: 1 raises the gap to (at least) a
	// second, even with a 1 ms base delay.
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			fmt.Fprint(w, `{"error":{"message":"slow down"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, textTurnNDJSON())
	}))
	t.Cleanup(srv.Close)
	client := newAlphaRetryClient(srv, 10)
	var delays []time.Duration
	client.SetOnRetry(func(re openai.RetryEvent) { delays = append(delays, re.Delay) })
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(delays) != 1 || delays[0] < time.Second {
		t.Fatalf("delays = %v, want one delay >= 1s (the Retry-After)", delays)
	}
}

func TestAlphaDeliveredOnceAcrossRetries(t *testing.T) {
	// Attempt 1 delivers a read call, then the stream is cut
	// (EOF, no terminal event). Attempt 2 streams the same call
	// again: onToolCall must fire once in total, and the
	// response carries the call once.
	callStream := strings.Join([]string{
		`{"type":"tool-input-start","id":"call_1","toolName":"read"}`,
		`{"type":"tool-input-delta","id":"call_1","delta":"{\"path\":\"notes.txt\"}"}`,
		`{"type":"tool-input-end","id":"call_1","toolName":"read"}`,
		"",
	}, "\n")
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/x-ndjson")
		if hits == 1 {
			// Cut: no terminal event, but the call already
			// ended, so no pending call — a retryable cut.
			fmt.Fprint(w, callStream)
			return
		}
		fmt.Fprint(w, callStream)
		fmt.Fprint(w, "{\"type\":\"finish-step\",\"finishReason\":\"tool-calls\"}\n")
	}))
	t.Cleanup(srv.Close)
	client := newAlphaRetryClient(srv, 10)
	var delivered []openai.ToolCall
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "read notes.txt"}},
	}, nil, func(ev openai.ToolCallEvent) {
		delivered = append(delivered, ev.Call)
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if hits != 2 {
		t.Fatalf("server saw %d requests, want 2 (cut + retry)", hits)
	}
	if len(delivered) != 1 {
		t.Fatalf("delivered %d calls, want 1 (no double-execution across retries)", len(delivered))
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("resp.ToolCalls = %+v, want the call once", resp.ToolCalls)
	}
}

func TestAlphaFirstTokenTimeout(t *testing.T) {
	// The server accepts and never writes: the first-token wait
	// ends the turn with the partial reply, not an error. The
	// handler returns when the client goes away, so the test
	// server can close.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := newAlphaTestClient(srv)
	client.firstTokenTimeout = 50 * time.Millisecond
	client.idleTimeout = 50 * time.Millisecond
	resp, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("err = %v, want the partial reply instead of an error", err)
	}
	if !resp.Truncated || !strings.Contains(resp.Notice, "No reply from the provider") {
		t.Fatalf("resp = %+v, want Truncated with the no-reply notice", resp)
	}
}

func TestAlphaIdleTimeout(t *testing.T) {
	// One text delta, then silence: the idle wait ends the turn
	// with the text so far. The handler returns when the client
	// goes away, so the test server can close.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "{\"type\":\"text-delta\",\"id\":\"txt-0\",\"text\":\"half\"}\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := newAlphaTestClient(srv)
	client.firstTokenTimeout = 50 * time.Millisecond
	client.idleTimeout = 50 * time.Millisecond
	resp, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("err = %v, want the partial reply instead of an error", err)
	}
	if !resp.Truncated || resp.Text != "half" || !strings.Contains(resp.Notice, "Stream stalled") {
		t.Fatalf("resp = %+v, want Truncated with the text so far and the stalled notice", resp)
	}
}

func TestAlphaMalformedLine(t *testing.T) {
	_, srv := newFakeAlpha(t, "{\"type\":\"text-delta\",\"id\":\"txt-0\",\"text\":\"ok\"}\n{not json}\n")
	client := newAlphaTestClient(srv)
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    DefaultModelID,
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, nil)
	perr, ok := err.(*openai.ProviderError)
	if !ok || perr.Class != openai.ClassUnknown {
		t.Fatalf("err = %v (%T), want a ClassUnknown *openai.ProviderError", err, err)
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

// TestAlphaReasoningEffort: params.reasoning_effort is sent only
// when the model declares the tier (phase 4): a reasoning model
// with the tier set gets it, an unset effort sends nothing, a
// non-reasoning model (Kimi K2.6) takes no effort, and a tier no
// model declares ("ultra", rejected 400 by the gateway) is never
// sent.
func TestAlphaReasoningEffort(t *testing.T) {
	cases := []struct {
		name   string
		model  string
		effort string
		want   string
	}{
		{"declared tier is sent", "deepseek/deepseek-v4-pro", "high", "high"},
		{"unset effort sends nothing", "deepseek/deepseek-v4-pro", "", ""},
		{"non-reasoning model takes no effort", "moonshotai/Kimi-K2.6", "high", ""},
		{"undeclared tier is never sent", "deepseek/deepseek-v4-pro", "ultra", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, srv := newFakeAlpha(t, textTurnNDJSON())
			client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "s", ReasoningEffort: tc.effort})
			client.baseURL = srv.URL
			client.maxRetries = -1
			if _, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
				Model:    tc.model,
				Messages: []openai.Message{{Role: "user", Content: "hi"}},
			}, nil); err != nil {
				t.Fatalf("stream: %v", err)
			}
			params, _ := f.lastBody["params"].(map[string]any)
			got, _ := params["reasoning_effort"].(string)
			if got != tc.want {
				t.Errorf("params.reasoning_effort = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAlphaZDRHeader: the x-cmd-zdr header is sent only when the
// transport was built with ZDR (CMD_ZDR=1 or the Advanced
// setting, via TransportOpts).
func TestAlphaZDRHeader(t *testing.T) {
	for _, want := range []bool{false, true} {
		f, srv := newFakeAlpha(t, textTurnNDJSON())
		client := newAlphaClient("user_test-key", module.TransportOpts{SessionID: "s", ZDR: want})
		client.baseURL = srv.URL
		client.maxRetries = -1
		if _, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
			Model:    DefaultModelID,
			Messages: []openai.Message{{Role: "user", Content: "hi"}},
		}, nil); err != nil {
			t.Fatalf("stream: %v", err)
		}
		got := f.lastHeaders.Get("x-cmd-zdr")
		if want && got != "1" {
			t.Errorf("x-cmd-zdr = %q, want \"1\"", got)
		}
		if !want && got != "" {
			t.Errorf("x-cmd-zdr = %q, want it absent", got)
		}
	}
}
