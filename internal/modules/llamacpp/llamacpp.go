package llamacpp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// waitBudget is how long one request to a detected llama.cpp
// server may take, attempts and waits included: prompt
// processing of a giant context (huge files read into the
// prompt) can run far past the normal 5-minute first-token
// cap, and a server still loading its model refuses
// connections for minutes. Three hours is the user's cap —
// patient, not infinite.
const waitBudget = 3 * time.Hour

// state is the module's cross-turn memory: slot counts per
// server root (from the /props probe) and exact token counts
// per rendered prompt text. Both are best-effort caches; losing
// them only loses the optimization, never correctness.
type state struct {
	mu     sync.Mutex
	slots  map[string]int
	counts map[string]int
}

func newState() *state {
	return &state{slots: map[string]int{}, counts: map[string]int{}}
}

// serverRoot normalizes a provider base URL to the server root
// llama.cpp serves /props, /health and /tokenize from: the
// base URL may already end in /v1 (the OpenAI convention), and
// those endpoints live above it.
func serverRoot(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || (!strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://")) {
		return ""
	}
	return strings.TrimSuffix(base, "/v1")
}

func newRequest(ctx context.Context, method, url, apiKey string, body []byte) (*http.Request, error) {
	var rdr *bytes.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	return req, nil
}

// ProbeProvider probes GET {base}/props, llama.cpp's server
// properties endpoint. It returns the server's running context
// window (the --ctx-size it was started with, 0 when unusable)
// and the detection: true when /props answers with llama.cpp's
// fields, false when the server definitively is not llama.cpp
// (404, or a JSON reply without those fields), nil when the
// probe is inconclusive — unreachable, timeout, 401/503,
// non-JSON — so a server that is down or still loading never
// clears a known detection. The slot count (total_slots) is
// cached for the per-session id_slot affinity. Verified
// against the llama.cpp server API: /props has no
// total_context field; the running context is
// default_generation_settings.n_ctx, with a top-level n_ctx
// fallback. /v1/models is not a substitute: current llama.cpp
// builds report meta.n_ctx_train there (the model's trained
// max), not the context the server is running with.
func (m *Module) ProbeProvider(baseURL, apiKey string, timeout time.Duration) (int, *bool, bool) {
	base := serverRoot(baseURL)
	if base == "" {
		return 0, nil, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := newRequest(ctx, http.MethodGet, base+"/props", apiKey, nil)
	if err != nil {
		return 0, nil, true
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, true
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		no := false
		return 0, &no, true
	}
	if resp.StatusCode != http.StatusOK {
		return 0, nil, true
	}
	var doc map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return 0, nil, true
	}
	_, hasGen := doc["default_generation_settings"]
	rawNCtx, hasNCtx := doc["n_ctx"]
	if !hasGen && !hasNCtx {
		no := false
		return 0, &no, true
	}
	yes := true
	if raw, ok := doc["total_slots"]; ok {
		var slots int
		if err := json.Unmarshal(raw, &slots); err == nil && slots > 0 {
			m.state.mu.Lock()
			m.state.slots[base] = slots
			m.state.mu.Unlock()
		}
	}
	if hasGen {
		var gen struct {
			NCtx int `json:"n_ctx"`
		}
		if err := json.Unmarshal(doc["default_generation_settings"], &gen); err == nil && gen.NCtx > 0 {
			return gen.NCtx, &yes, true
		}
	}
	if hasNCtx {
		var n int
		if err := json.Unmarshal(rawNCtx, &n); err == nil && n > 0 {
			return n, &yes, true
		}
	}
	return 0, &yes, true
}

// detected reports whether the provider info says llama.cpp:
// the persisted probe result, or a running context only a
// llama.cpp /props probe reports (providers saved before the
// detection field existed).
func detected(info module.ProviderEnhanceInfo) bool {
	return info.ServerCtx > 0 || (info.Detected != nil && *info.Detected)
}

// EnhanceProvider shapes one turn on a detected llama.cpp
// server: the 3-hour patient wait, cache_prompt with a stable
// per-session id_slot (when the server's slot count is known
// from the probe), exact /tokenize counting and /health state.
// Everything is automatic; the user's extraBody overlay wins
// over the default body keys. An undetected provider gets no
// shaping at all.
func (m *Module) EnhanceProvider(info module.ProviderEnhanceInfo) (module.ProviderEnhancement, bool) {
	if !detected(info) {
		return module.ProviderEnhancement{}, false
	}
	base := serverRoot(info.BaseURL)
	body := map[string]json.RawMessage{
		// cache_prompt is llama.cpp's default already; sending
		// it explicitly pins the behavior against a server
		// started with it off, so the stable prefix (one system
		// message, deterministic tool list) reuses the slot's
		// KV cache instead of reprocessing the whole context.
		"cache_prompt": json.RawMessage("true"),
	}
	if info.SessionID != "" && base != "" {
		m.state.mu.Lock()
		slots := m.state.slots[base]
		m.state.mu.Unlock()
		if slots > 0 {
			body["id_slot"] = json.RawMessage(fmt.Sprintf("%d", slotFor(info.SessionID, slots)))
		}
	}
	enh := module.ProviderEnhancement{
		WaitBudget:  waitBudget,
		DefaultBody: body,
	}
	if base != "" {
		enh.CountTokens = func(ctx context.Context, text string) (int, error) {
			return m.countTokens(ctx, base, info.APIKey, text)
		}
		enh.Health = func(ctx context.Context) (string, error) {
			return health(ctx, base, info.APIKey)
		}
	}
	return enh, true
}

// slotFor maps a session to a stable slot: the same tab always
// lands on the same slot (its KV cache stays warm), different
// tabs spread across the server's slots.
func slotFor(sessionID string, slots int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(sessionID))
	return int(h.Sum32() % uint32(slots))
}

// countTokens counts text exactly with the server's own
// tokenizer (POST /tokenize), cached by content hash: the same
// prompt prefix is re-counted every round, and the cache makes
// that free after the first count. Any failure is an error the
// caller falls back from — counting must never break a turn.
func (m *Module) countTokens(ctx context.Context, base, apiKey, text string) (int, error) {
	sum := sha256.Sum256([]byte(text))
	key := base + "\x00" + hex.EncodeToString(sum[:])
	m.state.mu.Lock()
	if n, ok := m.state.counts[key]; ok {
		m.state.mu.Unlock()
		return n, nil
	}
	m.state.mu.Unlock()
	payload, err := json.Marshal(map[string]any{
		"content":     text,
		"add_special": false,
	})
	if err != nil {
		return 0, err
	}
	req, err := newRequest(ctx, http.MethodPost, base+"/tokenize", apiKey, payload)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("tokenize: server returned %d", resp.StatusCode)
	}
	var doc struct {
		Tokens []json.RawMessage `json:"tokens"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return 0, err
	}
	n := len(doc.Tokens)
	m.state.mu.Lock()
	if len(m.state.counts) >= 256 {
		m.state.counts = map[string]int{}
	}
	m.state.counts[key] = n
	m.state.mu.Unlock()
	return n, nil
}

// health reads GET /health: 200 means the model is loaded and
// the server can answer; 503 with a "Loading model" error
// means it is still loading. Anything else is unknown ("").
func health(ctx context.Context, base, apiKey string) (string, error) {
	req, err := newRequest(ctx, http.MethodGet, base+"/health", apiKey, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return "ready", nil
	case http.StatusServiceUnavailable:
		return "loading", nil
	default:
		return "", nil
	}
}
