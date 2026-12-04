package commandcode

import (
	"net/http"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// The classifier's edges: bodies that are not JSON, statuses
// with no specific rule, and the delay math (the retry loop
// itself is covered by TestAlphaRetries).
func TestClassifyAlphaEdges(t *testing.T) {
	cases := []struct {
		status int
		body   string
		class  openai.ErrorClass
	}{
		{400, `{"error":{"message":"incorrect api key provided"}}`, openai.ClassAuth},
		{400, `<html><body>gateway down</body></html>`, openai.ClassInvalidRequest},
		{418, `{"error":{"message":"teapot"}}`, openai.ClassInvalidRequest},
		{500, ``, openai.ClassOverloaded},
		{429, `{"error":{"message":"token_quota_exceeded, slow down"}}`, openai.ClassRateLimit},
		{503, `{"error":{"message":"service unavailable","code":"server_error"}}`, openai.ClassOverloaded},
	}
	for _, tc := range cases {
		err := classifyAlphaError(tc.status, tc.body, http.Header{})
		if err.Class != tc.class {
			t.Fatalf("status %d %q: class = %q, want %q", tc.status, tc.body, err.Class, tc.class)
		}
		if tc.status == 400 && tc.body[0] == '<' && err.Message != "provider returned 400" {
			t.Fatalf("HTML body: message = %q, want no markup in it", err.Message)
		}
	}
	// Retryable follows the class: rate limit / overload /
	// network / unknown retry; auth / quota / plan / overflow /
	// invalid do not.
	if got := classifyAlphaError(401, `{}`, nil).Retryable(); got {
		t.Error("401 must not be retryable")
	}
	if got := classifyAlphaError(403, `{"error":{"code":"MODEL_NOT_IN_PLAN"}}`, nil).Retryable(); got {
		t.Error("403 MODEL_NOT_IN_PLAN must not be retryable")
	}
	if got := classifyAlphaError(429, `{}`, nil).Retryable(); !got {
		t.Error("429 must be retryable")
	}
	if got := classifyAlphaError(413, `{}`, nil).Retryable(); got {
		t.Error("413 overflow must not be retryable")
	}
	// Retry-After is parsed and honoured: a 429 with a 2 s
	// Retry-After waits at least 2 s even with a 1 ms base.
	h := http.Header{}
	h.Set("Retry-After", "2")
	err := classifyAlphaError(429, `{}`, h)
	if err.RetryAfter != 2*time.Second {
		t.Fatalf("RetryAfter = %v, want 2s", err.RetryAfter)
	}
	client := &AlphaClient{retryBaseDelay: time.Millisecond, retryMaxDelay: time.Millisecond}
	if d := client.alphaRetryDelay(0, err.RetryAfter); d < 2*time.Second {
		t.Fatalf("delay = %v, want >= 2s (the Retry-After)", d)
	}
	// Without a Retry-After the delay doubles from the base up
	// to the cap, with jitter.
	if d := client.alphaRetryDelay(0, 0); d < time.Millisecond || d > 2*time.Millisecond {
		t.Fatalf("delay(0) = %v, want ~1ms", d)
	}
}

// TestAlphaRetryDelayNoBackoff: with the backoff off (the
// /settings "Retry backoff" row, via TransportOpts), every gap
// is 0 — no growth across attempts, and a provider Retry-After
// is ignored.
func TestAlphaRetryDelayNoBackoff(t *testing.T) {
	// The transport option is what sets the flag.
	client := newAlphaClient("key", module.TransportOpts{NoRetryBackoff: true})
	for attempt := 0; attempt <= 9; attempt++ {
		if got := client.alphaRetryDelay(attempt, 0); got != 0 {
			t.Errorf("alphaRetryDelay(attempt %d) = %s, want 0 (backoff off)", attempt, got)
		}
		if got := client.alphaRetryDelay(attempt, 30*time.Second); got != 0 {
			t.Errorf("alphaRetryDelay(attempt %d, Retry-After 30s) = %s, want 0 (backoff off ignores Retry-After)", attempt, got)
		}
	}
}
