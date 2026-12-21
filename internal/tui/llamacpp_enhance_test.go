package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/modules"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// requireEnhancer skips a test whose behavior belongs to a
// provider-enhancer module (llama.cpp) when that module is not
// compiled in — the deletion proof deletes the module and the
// suite must stay green without it.
func requireEnhancer(t *testing.T) {
	t.Helper()
	reg := module.NewRegistry()
	modules.RegisterAll(reg)
	if len(reg.Enhancers()) == 0 {
		t.Skip("no provider-enhancer module compiled in")
	}
}

// fakeLlamaEndpoint serves /props (detection + slots) and
// captures raw chat-completions bodies.
type fakeLlamaEndpoint struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
}

func newFakeLlamaEndpoint(t *testing.T) *fakeLlamaEndpoint {
	t.Helper()
	f := &fakeLlamaEndpoint{}
	mux := http.NewServeMux()
	mux.HandleFunc("/props", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"default_generation_settings":{"n_ctx":32768},"total_slots":4}`)
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "data: [DONE]")
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeLlamaEndpoint) lastBody(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) == 0 {
		t.Fatal("no chat request captured")
	}
	return f.bodies[len(f.bodies)-1]
}

func sendOne(t *testing.T, m Model, p *customProvider, sessionID string) {
	t.Helper()
	client := m.clientForProvider(p, sessionID)
	_, err := client.ChatCompletionStream(context.Background(), openai.ChatRequest{
		Model:    "m",
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}, func(string) {})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
}

// A detected llama.cpp provider gets cache_prompt and a stable
// per-session id_slot automatically; the user's extraBody wins
// over both defaults.
func TestLlamaEnhancementDefaultBody(t *testing.T) {
	requireEnhancer(t)
	isolateConfigDir(t)
	srv := newFakeLlamaEndpoint(t)
	// The probe learns the slot count, as on provider add/refresh.
	if nctx, llama := probeServerProps(srv.URL+"/v1", "", 5*time.Second); nctx != 32768 || llama == nil || !*llama {
		t.Fatalf("probe = %d, %v", nctx, llama)
	}
	m := New("/tmp/gopencode-work")
	yes := true
	p := &customProvider{ID: "llama", BaseURL: srv.URL + "/v1", LlamaCpp: &yes}

	sendOne(t, m, p, "sess-1")
	body := srv.lastBody(t)
	if body["cache_prompt"] != true {
		t.Errorf("cache_prompt = %v, want true", body["cache_prompt"])
	}
	slot, ok := body["id_slot"].(float64)
	if !ok || slot < 0 || slot >= 4 {
		t.Fatalf("id_slot = %v, want 0..3", body["id_slot"])
	}
	// Same tab, same slot.
	sendOne(t, m, p, "sess-1")
	if got := srv.lastBody(t)["id_slot"]; got != slot {
		t.Errorf("id_slot unstable for sess-1: %v then %v", slot, got)
	}
	// Tabs spread across slots.
	seen := map[any]bool{slot: true}
	for i := 0; i < 16; i++ {
		sendOne(t, m, p, fmt.Sprintf("sess-%d", i))
		seen[srv.lastBody(t)["id_slot"]] = true
	}
	if len(seen) < 2 {
		t.Errorf("sessions landed on %d slot(s), want spread", len(seen))
	}
	// User overlay wins over the defaults.
	p.ExtraBody = map[string]json.RawMessage{
		"cache_prompt": json.RawMessage("false"),
		"id_slot":      json.RawMessage("2"),
	}
	sendOne(t, m, p, "sess-1")
	body = srv.lastBody(t)
	if body["cache_prompt"] != false || body["id_slot"] != float64(2) {
		t.Errorf("user overlay lost: cache_prompt=%v id_slot=%v", body["cache_prompt"], body["id_slot"])
	}
}

// A non-llama provider's request is unchanged: no cache_prompt,
// no id_slot, no patient budget.
func TestNonLlamaRequestUnchanged(t *testing.T) {
	requireEnhancer(t)
	isolateConfigDir(t)
	srv := newFakeLlamaEndpoint(t)
	m := New("/tmp/gopencode-work")
	no := false
	p := &customProvider{ID: "acme", BaseURL: srv.URL + "/v1", LlamaCpp: &no}
	sendOne(t, m, p, "sess-1")
	body := srv.lastBody(t)
	if _, has := body["cache_prompt"]; has {
		t.Errorf("cache_prompt sent to non-llama provider: %v", body["cache_prompt"])
	}
	if _, has := body["id_slot"]; has {
		t.Errorf("id_slot sent to non-llama provider: %v", body["id_slot"])
	}
	// Never probed: also unchanged.
	p2 := &customProvider{ID: "acme2", BaseURL: srv.URL + "/v1"}
	sendOne(t, m, p2, "sess-1")
	body = srv.lastBody(t)
	if _, has := body["cache_prompt"]; has {
		t.Errorf("cache_prompt sent to unprobed provider")
	}
}

// The exact server count sizes max_tokens as measured (no
// estimate inflation); a failing counter falls back.
func TestExactTokenCountSizesMaxTokens(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
	})
	client := openai.NewClient(srv.URL+"/v1", "")
	history := []openai.Message{{Role: "user", Content: strings.Repeat("word ", 4000)}}
	var events []agentEvent
	runAgentLoop(context.Background(), client, "m", 100000, true, "build",
		[]string{"sys"}, 0, history, &stubExecutor{result: "unused"},
		func(ev agentEvent) { events = append(events, ev) },
		withTokenCounter(func(ctx context.Context, text string) (int, error) { return 10, nil }))
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.bodies) == 0 {
		t.Fatal("no request captured")
	}
	want := openai.OutputRoom(100000, &openai.InputTokens{Measured: 10})
	if got := srv.bodies[0].MaxTokens; got != want {
		t.Errorf("max_tokens = %d, want %d (exact count as measured)", got, want)
	}
}

// The strip names the loading state while the server loads.
func TestBusyStripLoadingModel(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	s := m.cur()
	s.busyPatient = true
	s.busyHealth = "loading"
	if got := stripANSI(m.busyLine(116, "esc")); !strings.Contains(got, "Loading model on llama.cpp…") {
		t.Errorf("busyLine = %q, want loading phrase", got)
	}
	s.busyPhase = "retrying"
	s.busyRetryAttempt = 3
	if got := s.busyPhrase(time.Now().UnixMilli()); !strings.Contains(got, "Loading model on llama.cpp (attempt 3)…") {
		t.Errorf("busyPhrase = %q, want loading phrase", got)
	}
	s.busyHealth = "ready"
	if got := s.busyPhrase(time.Now().UnixMilli()); strings.Contains(got, "Loading") {
		t.Errorf("busyPhrase = %q, want no loading once ready", got)
	}
}
