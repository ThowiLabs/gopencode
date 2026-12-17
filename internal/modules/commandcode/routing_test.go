package commandcode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// TestWireVersionPinned: the x-command-code-version header
// tracks the current CLI release (command-code@1.98.1 on the
// npm registry, 2026-12-16), not the 0.52.1 the protocol was
// ported against — a stale value risks rejection.
func TestWireVersionPinned(t *testing.T) {
	if WireVersion != "1.98.1" {
		t.Fatalf("WireVersion = %q, want 1.98.1 (npm command-code latest, 2026-12-16)", WireVersion)
	}
}

// fakeGateway serves both wires and records which one each
// request took: POST /provider/v1/chat/completions answers per
// providerStatus/providerBody (an SSE stream when the status
// is 200), POST /alpha/generate streams the NDJSON text turn.
type fakeGateway struct {
	mu             sync.Mutex
	providerHits   int
	alphaHits      int
	providerModels []string
	lastProvider   map[string]any
	providerHeader http.Header
	alphaHeader    http.Header
	// providerStatus/providerBody: the Provider API answer.
	// providerByModel overrides it per model id.
	providerStatus  int
	providerBody    string
	providerByModel map[string]struct {
		status int
		body   string
	}
}

func (f *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/provider/v1/chat/completions":
		f.providerHits++
		f.providerHeader = r.Header.Clone()
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err == nil {
			f.lastProvider = body
			if model, ok := body["model"].(string); ok {
				f.providerModels = append(f.providerModels, model)
			}
		}
		status, respBody := f.providerStatus, f.providerBody
		if model, ok := body["model"].(string); ok {
			if override, ok := f.providerByModel[model]; ok {
				status, respBody = override.status, override.body
			}
		}
		if status == http.StatusOK {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, providerSSE())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, respBody)
	case "/alpha/generate":
		f.alphaHits++
		f.alphaHeader = r.Header.Clone()
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, textTurnNDJSON())
	default:
		http.NotFound(w, r)
	}
}

func providerSSE() string {
	return strings.Join([]string{
		`data: {"id":"x","object":"chat.completion.chunk","model":"deepseek/deepseek-v4-pro","choices":[{"index":0,"delta":{"role":"assistant","content":"391"},"finish_reason":null}]}`,
		"",
		`data: {"id":"x","object":"chat.completion.chunk","model":"deepseek/deepseek-v4-pro","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
}

const upgradeRequiredBody = `{"error":{"code":"upgrade_required","message":"Your Go plan doesn't include API access. Upgrade to Pro or higher to use the Provider API."}}`

const modelNotInPlanBody = `{"error":{"code":"MODEL_NOT_IN_PLAN","message":"This model is not included in your plan."}}`

// newRoutingTestTransport builds a routing transport pointed
// at the fake gateway with retries disabled, from an unprobed
// plan memory.
func newRoutingTestTransport(t *testing.T, srv *httptest.Server, apiKey string, opts module.TransportOpts) *routingTransport {
	t.Helper()
	resetPlanMemory()
	t.Cleanup(resetPlanMemory)
	tr := newRoutingTransport(apiKey, opts)
	tr.alpha.baseURL = srv.URL
	tr.alpha.maxRetries = -1
	return tr
}

func routingRequest(model string) openai.ChatRequest {
	return openai.ChatRequest{
		Model:    model,
		Messages: []openai.Message{{Role: "user", Content: "What is 17*23?"}},
		Stream:   true,
	}
}

// TestRoutingGoFallbackSticky: a Go account's first request
// tries the Provider API, gets 403 upgrade_required, and
// completes on /alpha/generate; the refusal is remembered
// account-wide, so later requests (a new transport, another
// model) go straight to /alpha/generate with no doomed
// Provider API attempt.
func TestRoutingGoFallbackSticky(t *testing.T) {
	f := &fakeGateway{providerStatus: http.StatusForbidden, providerBody: upgradeRequiredBody}
	srv := httptest.NewServer(f)
	defer srv.Close()
	opts := module.TransportOpts{SessionID: "s", WorkingDir: "/tmp/work"}

	tr := newRoutingTestTransport(t, srv, "user_go-key", opts)
	var deltas strings.Builder
	resp, err := tr.ChatCompletionStream(context.Background(), routingRequest("deepseek/deepseek-v4-pro"),
		func(s string) { deltas.WriteString(s) })
	if err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if resp.Text != "391" || deltas.String() != "391" {
		t.Fatalf("first turn text = %q deltas %q, want 391 from /alpha/generate", resp.Text, deltas.String())
	}
	if f.providerHits != 1 || f.alphaHits != 1 {
		t.Fatalf("hits provider=%d alpha=%d, want 1/1 (probe, then fallback)", f.providerHits, f.alphaHits)
	}

	// A new transport (the next turn) with the same key: no
	// Provider API attempt, even for another model.
	tr2 := newRoutingTransport("user_go-key", opts)
	tr2.alpha.baseURL = srv.URL
	tr2.alpha.maxRetries = -1
	if _, err := tr2.ChatCompletionStream(context.Background(), routingRequest("moonshotai/Kimi-K2.6"), nil); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if f.providerHits != 1 || f.alphaHits != 2 {
		t.Fatalf("hits provider=%d alpha=%d, want 1/2 (sticky: straight to alpha)", f.providerHits, f.alphaHits)
	}

	// A different key re-probes: the memory is per account.
	tr3 := newRoutingTransport("user_other-key", opts)
	tr3.alpha.baseURL = srv.URL
	tr3.alpha.maxRetries = -1
	if _, err := tr3.ChatCompletionStream(context.Background(), routingRequest("deepseek/deepseek-v4-pro"), nil); err != nil {
		t.Fatalf("other account turn: %v", err)
	}
	if f.providerHits != 2 || f.alphaHits != 3 {
		t.Fatalf("hits provider=%d alpha=%d, want 2/3 (new account re-probes)", f.providerHits, f.alphaHits)
	}
}

// TestRoutingProviderEntitled: an entitled account completes
// on the Provider API wire and never touches /alpha/generate;
// the CLI-shaped headers ride along, and the reasoning effort
// is sent only for a declared tier.
func TestRoutingProviderEntitled(t *testing.T) {
	f := &fakeGateway{providerStatus: http.StatusOK}
	srv := httptest.NewServer(f)
	defer srv.Close()

	tr := newRoutingTestTransport(t, srv, "user_provider-key",
		module.TransportOpts{SessionID: "s", ReasoningEffort: "high"})
	resp, err := tr.ChatCompletionStream(context.Background(), routingRequest("deepseek/deepseek-v4-pro"), nil)
	if err != nil {
		t.Fatalf("provider turn: %v", err)
	}
	if resp.Text != "391" || resp.FinishReason != "stop" {
		t.Fatalf("provider turn = %q/%q, want 391/stop", resp.Text, resp.FinishReason)
	}
	if f.providerHits != 1 || f.alphaHits != 0 {
		t.Fatalf("hits provider=%d alpha=%d, want 1/0", f.providerHits, f.alphaHits)
	}
	if got := f.providerHeader.Get("User-Agent"); got != "cli" {
		t.Errorf("User-Agent = %q, want cli", got)
	}
	if got := f.providerHeader.Get("Authorization"); got != "Bearer user_provider-key" {
		t.Errorf("Authorization = %q, want the key", got)
	}
	if got := f.lastProvider["reasoning_effort"]; got != "high" {
		t.Errorf("reasoning_effort = %v, want high (declared tier)", got)
	}

	// An undeclared tier is never sent: the gateway rejects it.
	tr2 := newRoutingTransport("user_provider-key",
		module.TransportOpts{SessionID: "s", ReasoningEffort: "ultra"})
	tr2.alpha.baseURL = srv.URL
	tr2.alpha.maxRetries = -1
	if _, err := tr2.ChatCompletionStream(context.Background(), routingRequest("deepseek/deepseek-v4-pro"), nil); err != nil {
		t.Fatalf("ultra turn: %v", err)
	}
	if _, ok := f.lastProvider["reasoning_effort"]; ok {
		t.Errorf("reasoning_effort sent for undeclared tier ultra: %v", f.lastProvider["reasoning_effort"])
	}
}

// TestRoutingModelNotInPlanPerModel: MODEL_NOT_IN_PLAN falls
// back for that model and is remembered per model — another
// model still tries the Provider API first.
func TestRoutingModelNotInPlanPerModel(t *testing.T) {
	f := &fakeGateway{
		providerStatus: http.StatusOK,
		providerByModel: map[string]struct {
			status int
			body   string
		}{
			"moonshotai/Kimi-K3": {http.StatusForbidden, modelNotInPlanBody},
		},
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	opts := module.TransportOpts{SessionID: "s"}

	tr := newRoutingTestTransport(t, srv, "user_goat-key", opts)
	resp, err := tr.ChatCompletionStream(context.Background(), routingRequest("moonshotai/Kimi-K3"), nil)
	if err != nil {
		t.Fatalf("refused model turn: %v", err)
	}
	if resp.Text != "391" || f.providerHits != 1 || f.alphaHits != 1 {
		t.Fatalf("refused model: text %q hits %d/%d, want 391 via alpha", resp.Text, f.providerHits, f.alphaHits)
	}

	// Same model again: straight to alpha.
	tr2 := newRoutingTransport("user_goat-key", opts)
	tr2.alpha.baseURL = srv.URL
	tr2.alpha.maxRetries = -1
	if _, err := tr2.ChatCompletionStream(context.Background(), routingRequest("moonshotai/Kimi-K3"), nil); err != nil {
		t.Fatalf("refused model again: %v", err)
	}
	if f.providerHits != 1 || f.alphaHits != 2 {
		t.Fatalf("hits provider=%d alpha=%d, want 1/2 (per-model sticky)", f.providerHits, f.alphaHits)
	}

	// Another model still tries the Provider API and succeeds.
	if _, err := tr2.ChatCompletionStream(context.Background(), routingRequest("deepseek/deepseek-v4-pro"), nil); err != nil {
		t.Fatalf("other model turn: %v", err)
	}
	if f.providerHits != 2 || f.alphaHits != 2 {
		t.Fatalf("hits provider=%d alpha=%d, want 2/2 (other model on Provider API)", f.providerHits, f.alphaHits)
	}
}

// TestRoutingGoPathHeaders: the /alpha/generate fallback sends
// the current CLI-shaped headers — the pinned wire version,
// User-Agent cli, the project slug and taste learning off.
func TestRoutingGoPathHeaders(t *testing.T) {
	f := &fakeGateway{providerStatus: http.StatusForbidden, providerBody: upgradeRequiredBody}
	srv := httptest.NewServer(f)
	defer srv.Close()

	tr := newRoutingTestTransport(t, srv, "user_go-key",
		module.TransportOpts{SessionID: "sess-1", WorkingDir: "/home/user/my project"})
	if _, err := tr.ChatCompletionStream(context.Background(), routingRequest("deepseek/deepseek-v4-pro"), nil); err != nil {
		t.Fatalf("go turn: %v", err)
	}
	for header, want := range map[string]string{
		"x-command-code-version": WireVersion,
		"User-Agent":             "cli",
		"x-cli-environment":      "production",
		"x-project-slug":         "my-project",
		"x-taste-learning":       "false",
		"x-session-id":           "sess-1",
	} {
		if got := f.alphaHeader.Get(header); got != want {
			t.Errorf("alpha header %s = %q, want %q", header, got, want)
		}
	}
}

// TestPlanRefusalClassification: only the plan refusals fall
// back; auth, quota and rate-limit failures propagate.
func TestPlanRefusalClassification(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		kind   planRefusalKind
		refuse bool
	}{
		{"upgrade_required", &openai.ProviderError{Status: 403, Body: upgradeRequiredBody}, refusalNoAPIAccess, true},
		{"model_not_in_plan", &openai.ProviderError{Status: 403, Body: modelNotInPlanBody}, refusalModel, true},
		{"model_not_found", &openai.ProviderError{Status: 404, Body: `{"error":{"code":"model_not_found","message":"no such model"}}`}, refusalModel, true},
		{"bad key", &openai.ProviderError{Status: 401, Body: `{"error":{"code":"invalid_api_key","message":"bad key"}}`}, 0, false},
		{"forbidden other", &openai.ProviderError{Status: 403, Body: `{"error":{"code":"permission_denied","message":"no"}}`}, 0, false},
		{"rate limit", &openai.ProviderError{Status: 429, Body: `{"error":{"code":"rate_limit","message":"slow down"}}`}, 0, false},
		{"quota", &openai.ProviderError{Status: 402, Body: `{"error":{"code":"insufficient_quota","message":"no credits"}}`}, 0, false},
		{"not provider error", fmt.Errorf("boom"), 0, false},
	}
	for _, tc := range cases {
		kind, ok := planRefusal(tc.err)
		if ok != tc.refuse || (ok && kind != tc.kind) {
			t.Errorf("%s: planRefusal = %v/%v, want %v/%v", tc.name, kind, ok, tc.kind, tc.refuse)
		}
	}
}
