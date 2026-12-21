package llamacpp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func fakeLlamaServer(t *testing.T, healthStatus *atomic.Int32, tokenizeHits *atomic.Int32) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/props", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"default_generation_settings":{"n_ctx":32768},"total_slots":4}`)
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if healthStatus.Load() == http.StatusServiceUnavailable {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":{"code":503,"message":"Loading model","type":"unavailable_error"}}`)
			return
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("/tokenize", func(w http.ResponseWriter, r *http.Request) {
		tokenizeHits.Add(1)
		var req struct {
			Content string `json:"content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		tokens := make([]int, len(req.Content)/2)
		for i := range tokens {
			tokens[i] = i
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tokens": tokens})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestProbeDetectsAndCachesSlots(t *testing.T) {
	var health, hits atomic.Int32
	srv := fakeLlamaServer(t, &health, &hits)
	m := &Module{state: newState()}
	nctx, detected, claimed := m.ProbeProvider(srv.URL+"/v1", "", 5*time.Second)
	if !claimed || nctx != 32768 || detected == nil || !*detected {
		t.Fatalf("probe = %d, %v, %v; want 32768, true, true", nctx, detected, claimed)
	}
	// The slot count learned by the probe feeds id_slot.
	yes := true
	enh, ok := m.EnhanceProvider(module.ProviderEnhanceInfo{
		BaseURL: srv.URL + "/v1", SessionID: "sess-1", Detected: &yes,
	})
	if !ok {
		t.Fatal("EnhanceProvider = not ok for detected llama.cpp")
	}
	if string(enh.DefaultBody["cache_prompt"]) != "true" {
		t.Errorf("cache_prompt = %s, want true", enh.DefaultBody["cache_prompt"])
	}
	var slot int
	if err := json.Unmarshal(enh.DefaultBody["id_slot"], &slot); err != nil || slot < 0 || slot >= 4 {
		t.Errorf("id_slot = %s (err %v), want 0..3", enh.DefaultBody["id_slot"], err)
	}
	if enh.WaitBudget != 3*time.Hour {
		t.Errorf("WaitBudget = %s, want 3h", enh.WaitBudget)
	}
	// Same session, same slot; sessions spread across slots.
	seen := map[string]bool{}
	for i := 0; i < 16; i++ {
		e, _ := m.EnhanceProvider(module.ProviderEnhanceInfo{
			BaseURL: srv.URL + "/v1", SessionID: fmt.Sprintf("sess-%d", i), Detected: &yes,
		})
		seen[string(e.DefaultBody["id_slot"])] = true
		e2, _ := m.EnhanceProvider(module.ProviderEnhanceInfo{
			BaseURL: srv.URL + "/v1", SessionID: fmt.Sprintf("sess-%d", i), Detected: &yes,
		})
		if string(e.DefaultBody["id_slot"]) != string(e2.DefaultBody["id_slot"]) {
			t.Errorf("sess-%d slot unstable: %s vs %s", i, e.DefaultBody["id_slot"], e2.DefaultBody["id_slot"])
		}
	}
	if len(seen) < 2 {
		t.Errorf("16 sessions landed on %d slot(s), want spread", len(seen))
	}
}

func TestProbeOutcomes(t *testing.T) {
	m := &Module{state: newState()}
	// 404: definitively not llama.cpp.
	srv404 := httptest.NewServer(http.NotFoundHandler())
	defer srv404.Close()
	if _, detected, _ := m.ProbeProvider(srv404.URL, "", time.Second); detected == nil || *detected {
		t.Errorf("404 probe detected = %v, want false", detected)
	}
	// Foreign JSON: not llama.cpp.
	srvForeign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"hello":"world"}`)
	}))
	defer srvForeign.Close()
	if _, detected, _ := m.ProbeProvider(srvForeign.URL, "", time.Second); detected == nil || *detected {
		t.Errorf("foreign probe detected = %v, want false", detected)
	}
	// 503 loading: inconclusive, never clears a known true.
	srvLoading := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srvLoading.Close()
	if _, detected, _ := m.ProbeProvider(srvLoading.URL, "", time.Second); detected != nil {
		t.Errorf("503 probe detected = %v, want nil", detected)
	}
	// Unreachable: inconclusive.
	if _, detected, _ := m.ProbeProvider("http://127.0.0.1:1", "", time.Second); detected != nil {
		t.Errorf("unreachable probe detected = %v, want nil", detected)
	}
}

func TestEnhanceGating(t *testing.T) {
	m := &Module{state: newState()}
	no := false
	if _, ok := m.EnhanceProvider(module.ProviderEnhanceInfo{BaseURL: "http://x/v1", Detected: &no}); ok {
		t.Error("detected=false enhanced, want no shaping")
	}
	if _, ok := m.EnhanceProvider(module.ProviderEnhanceInfo{BaseURL: "http://x/v1"}); ok {
		t.Error("never-probed enhanced, want no shaping")
	}
	// Legacy provider: ServerCtx alone counts as detection.
	if _, ok := m.EnhanceProvider(module.ProviderEnhanceInfo{BaseURL: "http://x/v1", ServerCtx: 8192}); !ok {
		t.Error("legacy ServerCtx not enhanced, want shaping")
	}
	// Unknown slot count: cache_prompt still sent, id_slot omitted.
	yes := true
	enh, ok := m.EnhanceProvider(module.ProviderEnhanceInfo{BaseURL: "http://x/v1", SessionID: "s", Detected: &yes})
	if !ok {
		t.Fatal("detected not enhanced")
	}
	if _, has := enh.DefaultBody["id_slot"]; has {
		t.Error("id_slot sent without known slot count")
	}
}

func TestCountTokensExactAndCached(t *testing.T) {
	var health, hits atomic.Int32
	srv := fakeLlamaServer(t, &health, &hits)
	m := &Module{state: newState()}
	yes := true
	enh, ok := m.EnhanceProvider(module.ProviderEnhanceInfo{BaseURL: srv.URL + "/v1", Detected: &yes})
	if !ok || enh.CountTokens == nil {
		t.Fatal("no token counter")
	}
	n, err := enh.CountTokens(context.Background(), "hello world!")
	if err != nil || n != 6 {
		t.Fatalf("count = %d, %v; want 6", n, err)
	}
	if _, err := enh.CountTokens(context.Background(), "hello world!"); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Errorf("tokenize hits = %d, want 1 (cached)", hits.Load())
	}
}

func TestHealthLoadingAndReady(t *testing.T) {
	var health, hits atomic.Int32
	health.Store(http.StatusServiceUnavailable)
	srv := fakeLlamaServer(t, &health, &hits)
	m := &Module{state: newState()}
	yes := true
	enh, _ := m.EnhanceProvider(module.ProviderEnhanceInfo{BaseURL: srv.URL + "/v1", Detected: &yes})
	if enh.Health == nil {
		t.Fatal("no health probe")
	}
	if got, err := enh.Health(context.Background()); err != nil || got != "loading" {
		t.Errorf("health = %q, %v; want loading", got, err)
	}
	health.Store(http.StatusOK)
	if got, err := enh.Health(context.Background()); err != nil || got != "ready" {
		t.Errorf("health = %q, %v; want ready", got, err)
	}
}
