package openai

// Retry tests: every test runs against a local httptest server
// that fails a scripted number of times before succeeding (or
// never succeeds), with tiny backoff gaps so the suite does not
// wait out the real 2 s / 10 s schedule. No real provider, no
// API key, no network.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// scriptedServer serves POST /v1/chat/completions with handle,
// counting the attempts (1-based). The counter is atomic: the
// handler runs on the server's goroutines, the test reads it
// after the call returns.
func scriptedServer(t *testing.T, handle func(attempt int, w http.ResponseWriter, r *http.Request)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		handle(int(attempts.Add(1)), w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &attempts
}

// writeSSESuccess writes a minimal successful SSE reply.
func writeSSESuccess(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", text)
	fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// writeSSECut writes one text chunk and closes the connection
// without [DONE] or a finish reason: a cut stream.
func writeSSECut(w http.ResponseWriter, text string) {
	w.Header().Set("Connection", "close")
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", text)
}

// writeErrorStatus writes a JSON error body with a status.
func writeErrorStatus(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

// fastRetryClient is a client with tiny backoff gaps, so retry
// tests do not wait out the real schedule.
func fastRetryClient(url string) *Client {
	c := NewClient(url+"/v1", "")
	c.MaxRetries = 3
	c.RetryBaseDelay = time.Millisecond
	c.RetryMaxDelay = time.Millisecond
	c.FirstTokenTimeout = 5 * time.Second
	c.IdleTimeout = 5 * time.Second
	return c
}

func TestRetry429WithRetryAfterThenSuccess(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		if attempt == 1 {
			w.Header().Set("Retry-After", "1")
			writeErrorStatus(w, http.StatusTooManyRequests,
				`{"error":{"message":"Rate limit exceeded","code":"rate_limit_exceeded","type":"rate_limit_error"}}`)
			return
		}
		writeSSESuccess(w, "Hello after the limit")
	})
	client := fastRetryClient(srv.URL)
	var retries []RetryEvent
	client.OnRetry = func(ev RetryEvent) { retries = append(retries, ev) }
	start := time.Now()
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "Hello after the limit" {
		t.Errorf("text = %q, want the reply from the second attempt", resp.Text)
	}
	if attempts.Load() != 2 {
		t.Errorf("attempts = %d, want 2", attempts.Load())
	}
	if len(retries) != 1 {
		t.Fatalf("retries = %d, want 1", len(retries))
	}
	if retries[0].Attempt != 1 {
		t.Errorf("retry attempt = %d, want 1 (the failed first attempt)", retries[0].Attempt)
	}
	perr, ok := retries[0].Err.(*ProviderError)
	if !ok {
		t.Fatalf("retry error = %T, want *ProviderError", retries[0].Err)
	}
	if perr.Class != ClassRateLimit {
		t.Errorf("retry error class = %q, want %q", perr.Class, ClassRateLimit)
	}
	// The provider asked for 1 s; the backoff gap (1 ms) must not
	// undercut it.
	if retries[0].Delay < time.Second {
		t.Errorf("retry delay = %s, want >= 1s (the Retry-After)", retries[0].Delay)
	}
	if time.Since(start) < time.Second {
		t.Errorf("call took %s, want it to have waited out the Retry-After", time.Since(start))
	}
}

func TestRetry500RecoversSecondAttempt(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		if attempt == 1 {
			writeErrorStatus(w, http.StatusInternalServerError,
				`{"error":{"message":"Internal server error","code":"internal_error"}}`)
			return
		}
		writeSSESuccess(w, "Recovered")
	})
	client := fastRetryClient(srv.URL)
	var retries []RetryEvent
	client.OnRetry = func(ev RetryEvent) { retries = append(retries, ev) }
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "Recovered" {
		t.Errorf("text = %q, want the reply from the second attempt", resp.Text)
	}
	if attempts.Load() != 2 {
		t.Errorf("attempts = %d, want 2", attempts.Load())
	}
	if len(retries) != 1 {
		t.Fatalf("retries = %d, want 1", len(retries))
	}
	if perr, ok := retries[0].Err.(*ProviderError); !ok || perr.Class != ClassOverloaded {
		t.Errorf("retry error = %v, want class %q", retries[0].Err, ClassOverloaded)
	}
}

func TestNoRetryOn401(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		writeErrorStatus(w, http.StatusUnauthorized,
			`{"error":{"message":"Incorrect API key","code":"invalid_request_error","type":"invalid_request_error"}}`)
	})
	client := fastRetryClient(srv.URL)
	var retries []RetryEvent
	client.OnRetry = func(ev RetryEvent) { retries = append(retries, ev) }
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil {
		t.Fatal("expected an error for a 401, got nil")
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1: a 401 must not retry", attempts.Load())
	}
	if len(retries) != 0 {
		t.Errorf("retries = %d, want 0", len(retries))
	}
	perr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("error = %T %v, want *ProviderError", err, err)
	}
	if perr.Class != ClassAuth {
		t.Errorf("error class = %q, want %q", perr.Class, ClassAuth)
	}
	if perr.Retryable() {
		t.Error("error is retryable, want false for auth")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "Incorrect API key") {
		t.Errorf("error = %q, want the 401 status and the server message", err.Error())
	}
	if !strings.Contains(perr.UserMessage(), "API key") {
		t.Errorf("user message = %q, want it to name the API key", perr.UserMessage())
	}
}

func TestNoRetryOn400InvalidRequest(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		writeErrorStatus(w, http.StatusBadRequest,
			`{"error":{"message":"The model `+"`no-such-model`"+` does not exist","code":"model_not_found","type":"invalid_request_error"}}`)
	})
	client := fastRetryClient(srv.URL)
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil {
		t.Fatal("expected an error for a 400, got nil")
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1: a 400 must not retry", attempts.Load())
	}
	perr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("error = %T %v, want *ProviderError", err, err)
	}
	if perr.Class != ClassInvalidRequest {
		t.Errorf("error class = %q, want %q", perr.Class, ClassInvalidRequest)
	}
}

func TestNoRetryOn402Quota(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		writeErrorStatus(w, http.StatusPaymentRequired,
			`{"error":{"message":"Insufficient quota","code":"insufficient_quota","type":"insufficient_quota"}}`)
	})
	client := fastRetryClient(srv.URL)
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil {
		t.Fatal("expected an error for a 402, got nil")
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1: a quota error must not retry", attempts.Load())
	}
	perr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("error = %T %v, want *ProviderError", err, err)
	}
	if perr.Class != ClassQuota {
		t.Errorf("error class = %q, want %q", perr.Class, ClassQuota)
	}
}

func TestRetryCutStreamRecovers(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		if attempt == 1 {
			writeSSECut(w, "Primera parte…")
			return
		}
		writeSSESuccess(w, "Segunda")
	})
	client := fastRetryClient(srv.URL)
	var deltas []string
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
		func(text string) { deltas = append(deltas, text) })
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if attempts.Load() != 2 {
		t.Errorf("attempts = %d, want 2", attempts.Load())
	}
	// The failed attempt never contributes to the returned
	// output: the reply is the second attempt's alone.
	if resp.Text != "Segunda" {
		t.Errorf("text = %q, want %q", resp.Text, "Segunda")
	}
	// …but its delta was already delivered live while it
	// streamed, which is why the agent loop must drop the
	// partial text when it handles the retry event.
	if len(deltas) != 2 || deltas[0] != "Primera parte…" || deltas[1] != "Segunda" {
		t.Errorf("deltas = %q, want the failed attempt's text then the retry's", deltas)
	}
}

func TestRetryExhaustedReturnsClassifiedError(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "0")
		writeErrorStatus(w, http.StatusServiceUnavailable,
			`{"error":{"message":"Service unavailable","code":"server_error"}}`)
	})
	client := fastRetryClient(srv.URL)
	client.MaxRetries = 2
	var retries []RetryEvent
	client.OnRetry = func(ev RetryEvent) { retries = append(retries, ev) }
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil {
		t.Fatal("expected an error after exhausted retries, got nil")
	}
	// 1 first attempt + 2 retries.
	if attempts.Load() != 3 {
		t.Errorf("attempts = %d, want 3", attempts.Load())
	}
	if len(retries) != 2 {
		t.Errorf("retries = %d, want 2", len(retries))
	}
	perr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("error = %T %v, want *ProviderError", err, err)
	}
	if perr.Class != ClassOverloaded {
		t.Errorf("error class = %q, want %q", perr.Class, ClassOverloaded)
	}
	if perr.Status != 503 {
		t.Errorf("error status = %d, want 503", perr.Status)
	}
}

// countingTransport counts the requests that reach the transport,
// including the ones that fail before a response exists (a
// refused connection never reaches a handler).
type countingTransport struct {
	base     http.RoundTripper
	attempts atomic.Int32
}

func (t *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.attempts.Add(1)
	return t.base.RoundTrip(r)
}

func TestRetryNetworkError(t *testing.T) {
	// A server that is already closed: every attempt fails to
	// connect (refused), which is retryable.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Close()
	ct := &countingTransport{base: http.DefaultTransport}
	client := NewClient(srv.URL+"/v1", "")
	client.HTTPClient = &http.Client{Transport: ct}
	client.MaxRetries = 2
	client.RetryBaseDelay = time.Millisecond
	client.RetryMaxDelay = time.Millisecond
	client.FirstTokenTimeout = 5 * time.Second
	client.IdleTimeout = 5 * time.Second
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil {
		t.Fatal("expected an error for an unreachable server, got nil")
	}
	if ct.attempts.Load() != 3 {
		t.Errorf("attempts = %d, want 3 (1 + 2 retries)", ct.attempts.Load())
	}
	perr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("error = %T %v, want *ProviderError", err, err)
	}
	if perr.Class != ClassNetwork {
		t.Errorf("error class = %q, want %q", perr.Class, ClassNetwork)
	}
	if !perr.Retryable() {
		t.Error("error is not retryable, want a retryable network error")
	}
	if !strings.Contains(perr.UserMessage(), "127.0.0.1") {
		t.Errorf("user message = %q, want it to name the host", perr.UserMessage())
	}
}

func TestRetryCancelledDuringBackoff(t *testing.T) {
	srv, _ := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		writeErrorStatus(w, http.StatusTooManyRequests,
			`{"error":{"message":"Rate limit exceeded","code":"rate_limit_exceeded"}}`)
	})
	client := NewClient(srv.URL+"/v1", "")
	client.MaxRetries = 10
	client.RetryBaseDelay = 5 * time.Second
	client.RetryMaxDelay = 5 * time.Second
	client.FirstTokenTimeout = 5 * time.Second
	client.IdleTimeout = 5 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := client.ChatCompletionStream(ctx,
			ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
		errCh <- err
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ChatCompletionStream did not return after cancel during the retry backoff")
	}
}

func TestRetryAfterParsing(t *testing.T) {
	cases := []struct {
		name   string
		header http.Header
		want   time.Duration
	}{
		{"seconds", http.Header{"Retry-After": {"2"}}, 2 * time.Second},
		{"zero", http.Header{"Retry-After": {"0"}}, 0},
		{"millis header", http.Header{"Retry-After-Ms": {"250"}}, 250 * time.Millisecond},
		{"millis wins over seconds", http.Header{"Retry-After-Ms": {"250"}, "Retry-After": {"30"}}, 250 * time.Millisecond},
		{"invalid", http.Header{"Retry-After": {"soon"}}, 0},
		{"absent", http.Header{}, 0},
		// A provider asking for an hour is capped at 15 minutes.
		{"capped at 15m", http.Header{"Retry-After": {"3600"}}, 15 * time.Minute},
		{"millis capped at 15m", http.Header{"Retry-After-Ms": {"3600000"}}, 15 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseRetryAfter(tc.header); got != tc.want {
				t.Errorf("ParseRetryAfter(%v) = %s, want %s", tc.header, got, tc.want)
			}
		})
	}
	t.Run("http date", func(t *testing.T) {
		future := time.Now().Add(90 * time.Second).UTC()
		got := ParseRetryAfter(http.Header{"Retry-After": {future.Format(http.TimeFormat)}})
		if got < 85*time.Second || got > 95*time.Second {
			t.Errorf("ParseRetryAfter(http date +90s) = %s, want ~90s", got)
		}
	})
}

func TestRetryNoBackoffDisablesDelayGrowth(t *testing.T) {
	// With NoRetryBackoff the gap is 0 for every attempt —
	// no growth, no jitter — even when the provider asked
	// for a wait with Retry-After.
	c := &Client{NoRetryBackoff: true}
	p := c.resolveRetryPolicy()
	for attempt := 0; attempt <= 9; attempt++ {
		if got := p.delay(attempt, 0); got != 0 {
			t.Errorf("delay(attempt %d) = %s, want 0 (backoff off)", attempt, got)
		}
		if got := p.delay(attempt, 30*time.Second); got != 0 {
			t.Errorf("delay(attempt %d, Retry-After 30s) = %s, want 0 (backoff off ignores Retry-After)", attempt, got)
		}
	}
	// The default (off the flag) still grows: 2 s, 4 s, 8 s,
	// then capped at 10 s — the behaviour the option turns off.
	on := (&Client{}).resolveRetryPolicy()
	if got := on.delay(0, 0); got < 2*time.Second || got > 2400*time.Millisecond {
		t.Errorf("delay(0) with backoff on = %s, want ~2s", got)
	}
	if got := on.delay(1, 0); got < 4*time.Second || got > 4800*time.Millisecond {
		t.Errorf("delay(1) with backoff on = %s, want ~4s", got)
	}
}

func TestRetryNoBackoffRetriesAtOnce(t *testing.T) {
	// End to end: every attempt fails with a 503 carrying
	// Retry-After: 5, which would normally wait 5 s per retry.
	// With NoRetryBackoff the call still retries (3 attempts)
	// but every gap is 0 and the whole call returns at once.
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		writeErrorStatus(w, http.StatusServiceUnavailable,
			`{"error":{"message":"Service unavailable","code":"server_error"}}`)
	})
	client := NewClient(srv.URL+"/v1", "")
	client.MaxRetries = 2
	client.NoRetryBackoff = true
	client.FirstTokenTimeout = 5 * time.Second
	client.IdleTimeout = 5 * time.Second
	var retries []RetryEvent
	client.OnRetry = func(ev RetryEvent) { retries = append(retries, ev) }
	start := time.Now()
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil {
		t.Fatal("expected an error after exhausted retries, got nil")
	}
	if attempts.Load() != 3 {
		t.Errorf("attempts = %d, want 3 (1 + 2 retries)", attempts.Load())
	}
	if len(retries) != 2 {
		t.Fatalf("retries = %d, want 2", len(retries))
	}
	for i, ev := range retries {
		if ev.Delay != 0 {
			t.Errorf("retry %d delay = %s, want 0 (backoff off)", i+1, ev.Delay)
		}
	}
	if took := time.Since(start); took >= 2*time.Second {
		t.Errorf("call took %s, want it to return at once (no 5 s Retry-After waits)", took)
	}
}

func TestRetryDelayBackoff(t *testing.T) {
	p := retryPolicy{maxRetries: 10, baseDelay: 2 * time.Second, maxDelay: 10 * time.Second}
	// Exponential from 2 s capped at 10 s, with up to +20% jitter.
	bounds := []struct {
		attempt int
		low     time.Duration
		high    time.Duration
	}{
		{0, 2 * time.Second, 2400 * time.Millisecond},
		{1, 4 * time.Second, 4800 * time.Millisecond},
		{2, 8 * time.Second, 9600 * time.Millisecond},
		{3, 10 * time.Second, 12 * time.Second},
		{9, 10 * time.Second, 12 * time.Second},
	}
	for _, b := range bounds {
		got := p.delay(b.attempt, 0)
		if got < b.low || got > b.high {
			t.Errorf("delay(attempt %d) = %s, want in [%s, %s]", b.attempt, got, b.low, b.high)
		}
	}
	// A provider-requested delay raises the gap …
	if got := p.delay(0, 30*time.Second); got != 30*time.Second {
		t.Errorf("delay with Retry-After 30s = %s, want 30s", got)
	}
	// … but never past the 15-minute cap.
	if got := p.delay(0, time.Hour); got != 15*time.Minute {
		t.Errorf("delay with Retry-After 1h = %s, want 15m", got)
	}
	// A negative MaxRetries disables retries: the policy still
	// resolves, the loop just never takes a retry.
	c := &Client{MaxRetries: -1}
	if got := c.resolveRetryPolicy().maxRetries; got != -1 {
		t.Errorf("resolveRetryPolicy with MaxRetries -1 = %d, want -1", got)
	}
}

func TestRetryDoesNotRetryOverflow(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		writeErrorStatus(w, http.StatusBadRequest,
			`{"error":{"message":"This model's maximum context length is 8192 tokens","code":"context_length_exceeded","type":"invalid_request_error"}}`)
	})
	client := fastRetryClient(srv.URL)
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil {
		t.Fatal("expected an error for a context overflow, got nil")
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1: an overflow must not retry", attempts.Load())
	}
	perr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("error = %T %v, want *ProviderError", err, err)
	}
	if perr.Class != ClassOverflow {
		t.Errorf("error class = %q, want %q", perr.Class, ClassOverflow)
	}
	if !strings.Contains(perr.UserMessage(), "context window") {
		t.Errorf("user message = %q, want it to name the context window", perr.UserMessage())
	}
}

// The request body is re-sent identically on a retry: the model,
// messages and tools of the second attempt match the first.
func TestRetryResendsSameRequest(t *testing.T) {
	var bodies []string
	srv, _ := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if attempt == 1 {
			writeErrorStatus(w, http.StatusServiceUnavailable,
				`{"error":{"message":"Service unavailable","code":"server_error"}}`)
			return
		}
		writeSSESuccess(w, "ok")
	})
	client := fastRetryClient(srv.URL)
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "same"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("bodies = %d, want 2", len(bodies))
	}
	if bodies[0] != bodies[1] {
		t.Errorf("retry body differs from the first:\nfirst:  %s\nsecond: %s", bodies[0], bodies[1])
	}
}
