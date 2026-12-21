package openai

// Patient-mode (WaitBudget) tests: a detected llama.cpp server
// may take far longer than the normal caps to answer one
// request — giant-context prompt processing before the first
// token, a model still loading (connection refused, 503), a
// long pause mid-generation. The budget is shrunk to
// milliseconds/seconds here; production sets 3 hours. Local
// httptest servers only, no real provider.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// patientClient is a WaitBudget client with test-sized gaps:
// the production budget (3 h) and gaps (2 s → 60 s, 1 s floor)
// would make the suite wait.
func patientClient(t *testing.T, url string, budget time.Duration) *Client {
	t.Helper()
	old := patientMinGap
	patientMinGap = 5 * time.Millisecond
	t.Cleanup(func() { patientMinGap = old })
	c := NewClient(url+"/v1", "")
	c.WaitBudget = budget
	c.RetryBaseDelay = 10 * time.Millisecond
	// Deliberately tiny stall caps: patient mode must stretch
	// them to the remaining budget, so a slow first token or a
	// mid-stream pause past these values still succeeds.
	c.FirstTokenTimeout = 50 * time.Millisecond
	c.IdleTimeout = 50 * time.Millisecond
	return c
}

func TestPatientFirstTokenBeyondOldCap(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		// Prompt processing of a giant context: nothing for
		// 400 ms, eight times the client's first-token cap.
		time.Sleep(400 * time.Millisecond)
		writeSSESuccess(w, "Slow first token")
	})
	client := patientClient(t, srv.URL, 5*time.Second)
	start := time.Now()
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "Slow first token" || resp.Truncated {
		t.Errorf("resp = %+v, want the full reply, not truncated", resp)
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1 (waited, not retried)", attempts.Load())
	}
	if time.Since(start) < 400*time.Millisecond {
		t.Errorf("call returned in %s, want it to have waited for the first token", time.Since(start))
	}
}

func TestPatientMidStreamStallBeyondIdleCap(t *testing.T) {
	srv, _ := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"First \"}}]}\n\n")
		if fl != nil {
			fl.Flush()
		}
		// A long generation pause, eight times the idle cap.
		time.Sleep(400 * time.Millisecond)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"second\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	client := patientClient(t, srv.URL, 5*time.Second)
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "First second" || resp.Truncated {
		t.Errorf("resp = %+v, want the full reply across the pause", resp)
	}
}

func TestPatientConnectionRefusedUntilServerLoads(t *testing.T) {
	// Reserve a port, release it, and only start serving
	// 400 ms later: the first attempts are refused, like a
	// llama.cpp server still loading its model.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()
	go func() {
		time.Sleep(400 * time.Millisecond)
		srv := &http.Server{
			Addr: addr,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeSSESuccess(w, "Loaded at last")
			}),
		}
		ln2, err := net.Listen("tcp", addr)
		if err != nil {
			return
		}
		defer srv.Close()
		go srv.Serve(ln2)
		time.Sleep(3 * time.Second)
	}()
	client := patientClient(t, "http://"+addr, 5*time.Second)
	var retries []RetryEvent
	client.OnRetry = func(ev RetryEvent) { retries = append(retries, ev) }
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "Loaded at last" {
		t.Errorf("text = %q, want the reply once the server loaded", resp.Text)
	}
	if len(retries) == 0 {
		t.Fatal("no retries recorded, want the refused attempts retried")
	}
	for _, ev := range retries {
		if !ev.Patient {
			t.Errorf("retry event Patient = false, want true in WaitBudget mode")
		}
	}
}

func TestPatientRetriesPastNormalCountUntilBudget(t *testing.T) {
	// Always 503 ("loading"): normal mode would stop after
	// MaxRetries; patient mode retries until the budget is
	// spent, then returns the classified error.
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		writeErrorStatus(w, http.StatusServiceUnavailable,
			`{"error":{"message":"Loading model","code":"server_error"}}`)
	})
	client := patientClient(t, srv.URL, 600*time.Millisecond)
	client.MaxRetries = 1 // must be ignored in patient mode
	start := time.Now()
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected an error once the budget is spent, got nil")
	}
	if perr, ok := err.(*ProviderError); !ok || perr.Class != ClassOverloaded {
		t.Errorf("error = %v, want class %q", err, ClassOverloaded)
	}
	if attempts.Load() < 4 {
		t.Errorf("attempts = %d, want many retries within the budget", attempts.Load())
	}
	if elapsed < 600*time.Millisecond {
		t.Errorf("gave up after %s, want the full 600ms budget spent", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Errorf("took %s, want it bounded by the budget", elapsed)
	}
}

func TestPatientBudgetSpentWithNoReplyIsError(t *testing.T) {
	// The server accepts and then says nothing: the stall
	// timer is the remaining budget, and spending it with no
	// reply at all is an error, not an empty truncated reply.
	srv, _ := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	client := patientClient(t, srv.URL, 400*time.Millisecond)
	start := time.Now()
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil {
		t.Fatal("expected an error when the budget is spent silent, got nil")
	}
	if !strings.Contains(err.Error(), "no reply from the server within") {
		t.Errorf("error = %v, want the wait-budget message", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("took %s, want it bounded by the budget", time.Since(start))
	}
}

func TestPatientEmptyReplyRetries(t *testing.T) {
	srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		if attempt == 1 {
			// A finished stream with no answer at all.
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		writeSSESuccess(w, "Real answer")
	})
	client := patientClient(t, srv.URL, 5*time.Second)
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "Real answer" {
		t.Errorf("text = %q, want the retry's answer", resp.Text)
	}
	if attempts.Load() != 2 {
		t.Errorf("attempts = %d, want 2", attempts.Load())
	}
}

func TestPatientFailFastOnAuthAndOverflow(t *testing.T) {
	// The identical request can never fix these, so patient
	// mode must not trap the turn retrying them for hours.
	cases := []struct {
		name   string
		status int
		body   string
		class  ErrorClass
	}{
		{"auth", http.StatusUnauthorized,
			`{"error":{"message":"Incorrect API key","code":"invalid_request_error"}}`, ClassAuth},
		{"overflow", http.StatusBadRequest,
			`{"error":{"message":"prompt is too long","code":"context_length_exceeded"}}`, ClassOverflow},
		{"invalid", http.StatusBadRequest,
			`{"error":{"message":"model not found","code":"model_not_found"}}`, ClassInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, attempts := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
				writeErrorStatus(w, tc.status, tc.body)
			})
			client := patientClient(t, srv.URL, 30*time.Second)
			start := time.Now()
			_, err := client.ChatCompletionStream(context.Background(),
				ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if perr, ok := err.(*ProviderError); !ok || perr.Class != tc.class {
				t.Errorf("error = %v, want class %q", err, tc.class)
			}
			if attempts.Load() != 1 {
				t.Errorf("attempts = %d, want 1 (fail fast)", attempts.Load())
			}
			if time.Since(start) > 2*time.Second {
				t.Errorf("took %s, want an immediate failure", time.Since(start))
			}
		})
	}
}

func TestPatientCancelDuringBackoff(t *testing.T) {
	srv, _ := scriptedServer(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		writeErrorStatus(w, http.StatusServiceUnavailable,
			`{"error":{"message":"Loading model","code":"server_error"}}`)
	})
	client := patientClient(t, srv.URL, 30*time.Second)
	client.RetryBaseDelay = 10 * time.Second // long backoff sleep
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := client.ChatCompletionStream(ctx,
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != context.Canceled {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("cancel took %s, want it to interrupt the backoff at once", time.Since(start))
	}
}

func TestPatientBackoffCap(t *testing.T) {
	// The patient gap doubles from the base delay and caps at
	// PatientRetryMaxDelay (60 s), never at the normal 10 s.
	p := retryPolicy{baseDelay: DefaultRetryBaseDelay, maxDelay: PatientRetryMaxDelay}
	for attempt := 0; attempt < 12; attempt++ {
		d := p.delay(attempt, 0)
		if d > PatientRetryMaxDelay*6/5 { // cap + 20% jitter
			t.Errorf("delay(%d) = %s, want <= cap+jitter", attempt, d)
		}
	}
	if d := p.delay(10, 0); d < PatientRetryMaxDelay {
		t.Errorf("delay(10) = %s, want the 60s patient cap reached", d)
	}
}
