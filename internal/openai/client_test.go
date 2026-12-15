package openai

// Tests for the OpenAI-compatible streaming client. Every test runs
// against a local httptest server that speaks the chat completions
// SSE format — no real provider, no API key, no network.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// sseServer serves one scripted SSE body for POST /chat/completions
// and records the request it saw (path, headers, decoded body).
// The request is returned as a pointer to the variable the handler
// fills in, so tests read it after the call.
func sseServer(t *testing.T, status int, body string) (*httptest.Server, **ChatRequest, *http.Header) {
	t.Helper()
	var gotReq *ChatRequest
	var gotHeader http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Clone()
		if r.URL.Path == "/v1/chat/completions" && r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			var req ChatRequest
			if err := json.Unmarshal(raw, &req); err == nil {
				gotReq = &req
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &gotReq, &gotHeader
}

func TestStreamText(t *testing.T) {
	srv, gotReq, gotHeader := sseServer(t, http.StatusOK,
		"data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\"**world**\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"completion_tokens\":7}}\n\n"+
			"data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "test-key")
	var deltas []string
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "test-model", Messages: []Message{{Role: "user", Content: "hi"}}},
		func(text string) { deltas = append(deltas, text) })
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "Hello **world**" {
		t.Errorf("text = %q, want %q", resp.Text, "Hello **world**")
	}
	if len(deltas) != 2 || deltas[0] != "Hello " || deltas[1] != "**world**" {
		t.Errorf("deltas = %q, want [\"Hello \" \"**world**\"]", deltas)
	}
	if resp.FinishReason != "stop" {
		t.Errorf("finish reason = %q, want stop", resp.FinishReason)
	}
	if resp.CompletionTokens != 7 {
		t.Errorf("completion tokens = %d, want 7", resp.CompletionTokens)
	}
	if len(resp.ToolCalls) != 0 {
		t.Errorf("tool calls = %v, want none", resp.ToolCalls)
	}
	if gotReq == nil || *gotReq == nil {
		t.Fatal("server saw no chat completions request")
	}
	if (*gotReq).Model != "test-model" || !(*gotReq).Stream {
		t.Errorf("request = %+v, want model test-model with stream true", *gotReq)
	}
	if (*gotReq).Messages[0].Content != "hi" {
		t.Errorf("request messages = %+v, want the user message", (*gotReq).Messages)
	}
	if gotHeader.Get("Authorization") != "Bearer test-key" {
		t.Errorf("Authorization = %q, want Bearer test-key", gotHeader.Get("Authorization"))
	}
}

func TestStreamToolCallsMergedAcrossChunks(t *testing.T) {
	// A real server splits a tool call across chunks: the id and
	// name arrive first, the arguments in fragments after. The
	// client must merge them into one call, in order.
	srv, _, _ := sseServer(t, http.StatusOK,
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read\",\"arguments\":\"\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{\\\"path\\\"\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\":\\\"README.md\\\"}\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"call_2\",\"function\":{\"name\":\"bash\",\"arguments\":\"{\\\"command\\\":\\\"go version\\\"}\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n"+
			"data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "")
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "test-model", Messages: []Message{{Role: "user", Content: "read it"}}},
		nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.FinishReason != "tool_calls" {
		t.Errorf("finish reason = %q, want tool_calls", resp.FinishReason)
	}
	if len(resp.ToolCalls) != 2 {
		t.Fatalf("tool calls = %v, want 2", resp.ToolCalls)
	}
	first, second := resp.ToolCalls[0], resp.ToolCalls[1]
	if first.ID != "call_1" || first.Function.Name != "read" {
		t.Errorf("first call = %+v, want id call_1 name read", first)
	}
	if first.Function.Arguments != `{"path":"README.md"}` {
		t.Errorf("first call args = %q, want %q", first.Function.Arguments, `{"path":"README.md"}`)
	}
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(first.Function.Arguments), &args); err != nil || args.Path != "README.md" {
		t.Errorf("first call args do not parse as JSON with path README.md: %q (%v)", first.Function.Arguments, err)
	}
	if second.ID != "call_2" || second.Function.Name != "bash" || second.Function.Arguments != `{"command":"go version"}` {
		t.Errorf("second call = %+v, want id call_2 name bash with the go version args", second)
	}
}

func TestStreamErrorStatus(t *testing.T) {
	srv, _, _ := sseServer(t, http.StatusUnauthorized,
		`{"error":{"message":"Incorrect API key","type":"invalid_request_error"}}`)
	client := NewClient(srv.URL+"/v1", "bad-key")
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "test-model", Messages: []Message{{Role: "user", Content: "hi"}}},
		nil)
	if err == nil {
		t.Fatal("expected an error for a 401, got nil")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "Incorrect API key") {
		t.Errorf("error = %q, want the 401 status and the server message", err.Error())
	}
}

func TestStreamBaseURLWithoutV1(t *testing.T) {
	// A base URL without /v1 gains it (same rule as the /v1/models
	// fetch): the request must still land on /v1/chat/completions.
	srv, gotReq, _ := sseServer(t, http.StatusOK, "data: [DONE]\n\n")
	client := NewClient(srv.URL, "")
	if _, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
		nil); err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if gotReq == nil || *gotReq == nil {
		t.Fatal("server saw no chat completions request at /v1/chat/completions")
	}
	if got := client.ChatCompletionsURL(); got != srv.URL+"/v1/chat/completions" {
		t.Errorf("completions URL = %q, want %q", got, srv.URL+"/v1/chat/completions")
	}
}

func TestStreamCancelledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// Never send anything: the cancelled context must abort
		// the request instead of hanging.
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := NewClient(srv.URL+"/v1", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.ChatCompletionStream(ctx,
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
		nil)
	if err == nil {
		t.Fatal("expected a context error, got nil")
	}
}

// --- stalled / cut streams (the frozen-UI bug) --------------------------

// stallServer serves POST /v1/chat/completions with one scripted
// behaviour: it sends the given chunks (each flushed), then either
// holds the connection open until the request context ends ("hold"),
// closes it abruptly ("cut"), stays silent ("silent"), or waits
// coldMs before the first chunk and then replies normally
// ("cold"). done is closed when the handler sees the request
// context end (i.e. the client gave up or cancelled).
func stallServer(t *testing.T, mode string, chunks []string, coldMs int) (*httptest.Server, chan struct{}) {
	t.Helper()
	done := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		flusher, _ := w.(http.Flusher)
		flush := func() {
			if flusher != nil {
				flusher.Flush()
			}
		}
		if mode == "cut" {
			// Close the connection after the reply: no [DONE],
			// no finish reason, just EOF.
			w.Header().Set("Connection", "close")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flush()
		switch mode {
		case "silent":
			<-r.Context().Done()
		case "cold":
			time.Sleep(time.Duration(coldMs) * time.Millisecond)
			for _, c := range chunks {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", c)
				flush()
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			flush()
		default: // "hold" and "cut"
			for _, c := range chunks {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", c)
				flush()
			}
			if mode == "hold" {
				<-r.Context().Done()
			}
		}
		select {
		case done <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(srv.Close)
	return srv, done
}

// mustReturnSoon fails the test if f does not return within d.
func mustReturnSoon(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %s (frozen)", what, d)
	}
}

func TestStreamStalledAfterFirstChunk(t *testing.T) {
	// Case (a): the server sends "¡Sí", then never sends [DONE]
	// and never closes. The client must end the turn with the
	// partial reply after the idle timeout, not hang forever.
	srv, _ := stallServer(t, "hold", []string{"¡Sí"}, 0)
	client := NewClient(srv.URL+"/v1", "")
	client.IdleTimeout = 300 * time.Millisecond
	client.FirstTokenTimeout = 5 * time.Second
	start := time.Now()
	var resp Response
	var err error
	mustReturnSoon(t, 5*time.Second, "ChatCompletionStream on a stalled stream", func() {
		resp, err = client.ChatCompletionStream(context.Background(),
			ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "Hola"}}},
			nil)
	})
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("stream took %s, want it cut by the idle timeout", time.Since(start))
	}
	if resp.Text != "¡Sí" {
		t.Errorf("text = %q, want the partial reply %q", resp.Text, "¡Sí")
	}
	if !resp.Truncated {
		t.Error("Truncated = false, want true for a stalled stream")
	}
	if resp.Notice == "" {
		t.Error("Notice is empty, want the stall explained")
	}
}

func TestStreamCutMidReply(t *testing.T) {
	// Case (b): the server sends "¡Hola" and closes the
	// connection abruptly (EOF, no [DONE], no finish reason).
	// The stream was cut mid-reply, so the request is retried
	// from scratch (opencode retries incomplete streams); the
	// server here cuts every attempt, so after the retries are
	// exhausted the turn fails with a classified network error
	// instead of delivering the partial reply.
	srv, _ := stallServer(t, "cut", []string{"¡Hola"}, 0)
	client := NewClient(srv.URL+"/v1", "")
	client.IdleTimeout = 5 * time.Second
	client.FirstTokenTimeout = 5 * time.Second
	// Tiny gaps so the test does not wait out the real backoff.
	client.MaxRetries = 2
	client.RetryBaseDelay = time.Millisecond
	client.RetryMaxDelay = time.Millisecond
	var retries []RetryEvent
	client.OnRetry = func(ev RetryEvent) { retries = append(retries, ev) }
	var err error
	mustReturnSoon(t, 5*time.Second, "ChatCompletionStream on a cut stream", func() {
		_, err = client.ChatCompletionStream(context.Background(),
			ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "Hola"}}},
			nil)
	})
	if err == nil {
		t.Fatal("expected a classified error for a stream cut on every attempt, got nil")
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
	if len(retries) != 2 {
		t.Errorf("retries = %d, want 2 (MaxRetries)", len(retries))
	}
}

func TestStreamFinishReasonWithoutDone(t *testing.T) {
	// A chunk carrying finish_reason ends the turn even when
	// [DONE] never arrives (then EOF).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	}))
	t.Cleanup(srv.Close)
	client := NewClient(srv.URL+"/v1", "")
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
		nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "done" || resp.FinishReason != "stop" {
		t.Errorf("resp = %+v, want text %q with finish reason stop", resp, "done")
	}
	if resp.Truncated {
		t.Error("Truncated = true, want false: the finish reason ended the turn")
	}
}

func TestStreamSilentTimeout(t *testing.T) {
	// Case (c): the server never sends anything. The first-token
	// timeout ends the turn with an empty reply and a notice.
	srv, _ := stallServer(t, "silent", nil, 0)
	client := NewClient(srv.URL+"/v1", "")
	client.FirstTokenTimeout = 300 * time.Millisecond
	client.IdleTimeout = 5 * time.Second
	var resp Response
	var err error
	mustReturnSoon(t, 5*time.Second, "ChatCompletionStream on a silent stream", func() {
		resp, err = client.ChatCompletionStream(context.Background(),
			ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
			nil)
	})
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "" {
		t.Errorf("text = %q, want empty: nothing arrived", resp.Text)
	}
	if !resp.Truncated || resp.Notice == "" {
		t.Errorf("truncated/notice = %v/%q, want the stall reported", resp.Truncated, resp.Notice)
	}
}

func TestStreamColdStartNotCut(t *testing.T) {
	// A local server warming up: nothing for 400 ms (scaled-down
	// stand-in for a 20-30 s cold start), then a normal reply.
	// A generous first-token timeout must not cut it.
	srv, _ := stallServer(t, "cold", []string{"¡Hola", " desde el servidor ya caliente."}, 400)
	client := NewClient(srv.URL+"/v1", "")
	client.FirstTokenTimeout = 5 * time.Second
	client.IdleTimeout = 5 * time.Second
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
		nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "¡Hola desde el servidor ya caliente." {
		t.Errorf("text = %q, want the full reply after the cold start", resp.Text)
	}
	if resp.Truncated {
		t.Error("Truncated = true, want false: the cold start must not cut the reply")
	}
}

func TestStreamCancelWhileStalled(t *testing.T) {
	// Cancelling the context while the read is blocked in a stalled
	// stream must unblock it right away (this is what esc does).
	srv, done := stallServer(t, "hold", []string{"¡Sí"}, 0)
	client := NewClient(srv.URL+"/v1", "")
	client.FirstTokenTimeout = 30 * time.Second
	client.IdleTimeout = 30 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := client.ChatCompletionStream(ctx,
			ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
			nil)
		errCh <- err
	}()
	// Let the first chunk arrive, then cancel mid-stall.
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ChatCompletionStream did not return after cancel (blocked read)")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("server did not see the request end after cancel")
	}
}

// --- heartbeats and blank lines (the second freeze) ----------------------

// heartbeatServer serves POST /v1/chat/completions: it sends the
// given content chunks, then repeats the given non-data lines
// (SSE comments, blank lines, "event:" lines) every interval,
// forever, until the request context ends. It mimics a local
// server that keeps the connection alive with keep-alives while
// the model is stuck after its first chunk.
func heartbeatServer(t *testing.T, chunks []string, lines []string, interval time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		flush := func() {
			if flusher != nil {
				flusher.Flush()
			}
		}
		for _, c := range chunks {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", c)
			flush()
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		i := 0
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				fmt.Fprint(w, lines[i%len(lines)])
				i++
				flush()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestStreamHeartbeatsDoNotResetIdleTimeout(t *testing.T) {
	// The user's local server sends "¡Hola", then only ": ping"
	// heartbeat comments (and "event:" lines) while the model is
	// stuck. A heartbeat proves the connection is alive, not that
	// the model is replying: the idle timeout must still fire and
	// end the turn with the partial reply.
	srv := heartbeatServer(t, []string{"¡Hola"}, []string{": ping\n", "event: message\n"}, 50*time.Millisecond)
	client := NewClient(srv.URL+"/v1", "")
	client.IdleTimeout = 300 * time.Millisecond
	client.FirstTokenTimeout = 5 * time.Second
	var resp Response
	var err error
	mustReturnSoon(t, 5*time.Second, "ChatCompletionStream on a heartbeat-only stream", func() {
		resp, err = client.ChatCompletionStream(context.Background(),
			ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "Hola"}}},
			nil)
	})
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "¡Hola" {
		t.Errorf("text = %q, want the partial reply %q", resp.Text, "¡Hola")
	}
	if !resp.Truncated {
		t.Error("Truncated = false, want true: heartbeats are not reply progress")
	}
	if resp.Notice == "" {
		t.Error("Notice is empty, want the stall explained")
	}
}

func TestStreamBlankLinesDoNotResetIdleTimeout(t *testing.T) {
	// Same stall, but the server keeps the stream alive with
	// blank lines instead of comments. A blank line only ends an
	// SSE event; with no data in it, it is not reply progress
	// either, so the idle timeout must still fire.
	srv := heartbeatServer(t, []string{"¡Hola"}, []string{"\n"}, 50*time.Millisecond)
	client := NewClient(srv.URL+"/v1", "")
	client.IdleTimeout = 300 * time.Millisecond
	client.FirstTokenTimeout = 5 * time.Second
	var resp Response
	var err error
	mustReturnSoon(t, 5*time.Second, "ChatCompletionStream on a blank-line-only stream", func() {
		resp, err = client.ChatCompletionStream(context.Background(),
			ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "Hola"}}},
			nil)
	})
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "¡Hola" {
		t.Errorf("text = %q, want the partial reply %q", resp.Text, "¡Hola")
	}
	if !resp.Truncated {
		t.Error("Truncated = false, want true: blank lines are not reply progress")
	}
	if resp.Notice == "" {
		t.Error("Notice is empty, want the stall explained")
	}
}

// --- Stream debug logging (GOPENCODE_DEBUG_STREAM) ---

func TestStreamDebugLogsRawLines(t *testing.T) {
	// With debug on, the trace must hold the request JSON, every
	// raw SSE line (content chunk, heartbeat comment, [DONE]) and
	// the turn-end reason — and the stream must still deliver the
	// reply untouched. The API key must never appear in the log.
	logPath := filepath.Join(t.TempDir(), "debug.log")
	t.Setenv("GOPENCODE_DEBUG_STREAM", "1")
	t.Setenv("GOPENCODE_DEBUG_LOG", logPath)
	srv, _, _ := sseServer(t, http.StatusOK,
		"data: {\"choices\":[{\"delta\":{\"content\":\"¡Hola\"}}]}\n\n"+
			": ping\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
			"data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "secret-key")
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "test-model", Messages: []Message{{Role: "user", Content: "Hola"}}},
		nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "¡Hola" {
		t.Errorf("text = %q, want %q", resp.Text, "¡Hola")
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("could not read the debug log: %v", err)
	}
	for _, want := range []string{
		"stream start",
		"test-model",        // the request JSON
		"¡Hola",             // the raw content line
		": ping",            // the raw heartbeat line
		"[DONE]",            // the raw terminator
		"turn end: [DONE]",  // the turn-end reason
		"api key set: true", // key presence, not the key
	} {
		if !strings.Contains(string(log), want) {
			t.Errorf("debug log does not contain %q:\n%s", want, log)
		}
	}
	if strings.Contains(string(log), "secret-key") {
		t.Errorf("debug log leaks the API key:\n%s", log)
	}
}

func TestStreamDebugLogsTimeout(t *testing.T) {
	// A stalled stream must log the timeout firing, not just end
	// the turn silently.
	logPath := filepath.Join(t.TempDir(), "debug.log")
	t.Setenv("GOPENCODE_DEBUG_STREAM", "1")
	t.Setenv("GOPENCODE_DEBUG_LOG", logPath)
	srv, _ := stallServer(t, "hold", []string{"¡Hola"}, 0)
	client := NewClient(srv.URL+"/v1", "")
	client.IdleTimeout = 300 * time.Millisecond
	client.FirstTokenTimeout = 5 * time.Second
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "Hola"}}},
		nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "¡Hola" || !resp.Truncated {
		t.Errorf("resp = %+v, want partial reply ¡Hola with Truncated", resp)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("could not read the debug log: %v", err)
	}
	for _, want := range []string{"timeout fired: idle", "¡Hola"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("debug log does not contain %q:\n%s", want, log)
		}
	}
}

func TestStreamDebugOffCreatesNoLog(t *testing.T) {
	// With the variable unset, no log file is created and the
	// stream behaves exactly as before.
	logPath := filepath.Join(t.TempDir(), "debug.log")
	t.Setenv("GOPENCODE_DEBUG_STREAM", "")
	t.Setenv("GOPENCODE_DEBUG_LOG", logPath)
	srv, _, _ := sseServer(t, http.StatusOK,
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"+
			"data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "")
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
		nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "hi" {
		t.Errorf("text = %q, want %q", resp.Text, "hi")
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Errorf("debug log exists with debug off (err = %v)", err)
	}
}

// --- streaming tool-call dispatch (opencode step.ts) ----------------------

// TestStreamToolCallDeliveredBeforeDone: a tool call whose arguments
// closed is delivered through onToolCall before [DONE] arrives —
// the server holds [DONE] back until the test lets it go, so the
// delivery can only have happened while the stream was still open.
func TestStreamToolCallDeliveredBeforeDone(t *testing.T) {
	delivered := make(chan ToolCall, 1)
	doneGate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"README.md\\\"}\"}}]}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		flusher.Flush()
		// Hold [DONE] until the test says the call was delivered.
		<-doneGate
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(srv.Close)
	client := NewClient(srv.URL+"/v1", "")
	returned := make(chan Response, 1)
	errCh := make(chan error, 1)
	go func() {
		resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(),
			ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "read it"}}},
			nil, func(ev ToolCallEvent) { delivered <- ev.Call })
		if err != nil {
			errCh <- err
			return
		}
		returned <- resp
	}()
	select {
	case call := <-delivered:
		if call.ID != "call_1" || call.Function.Name != "read" || call.Function.Arguments != `{"path":"README.md"}` {
			t.Errorf("delivered call = %+v, want call_1 read with the README args", call)
		}
	case err := <-errCh:
		t.Fatalf("stream errored before delivering the call: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("tool call was not delivered before [DONE] (still waiting)")
	}
	// The stream has not returned yet: [DONE] is still gated.
	select {
	case resp := <-returned:
		t.Fatalf("stream returned before [DONE] was sent: %+v", resp)
	default:
	}
	close(doneGate)
	select {
	case resp := <-returned:
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_1" {
			t.Errorf("response tool calls = %v, want call_1", resp.ToolCalls)
		}
		if len(resp.IncompleteToolCalls) != 0 {
			t.Errorf("incomplete calls = %v, want none", resp.IncompleteToolCalls)
		}
	case err := <-errCh:
		t.Fatalf("stream errored after [DONE]: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not return after [DONE]")
	}
}

// TestStreamSecondToolCallClosesFirst: fragments for a second call
// close the first one — the first call is delivered when the
// second call's first fragment arrives, before any finish reason.
func TestStreamSecondToolCallClosesFirst(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv, _, _ := sseServer(t, http.StatusOK,
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"a.txt\\\"}\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"call_2\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"b.txt\\\"}\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n"+
			"data: [DONE]\n\n")
	// sseServer writes the whole body at once, so the delivery
	// order is what this checks: call_1 first, then call_2.
	client := NewClient(srv.URL+"/v1", "")
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "read a and b"}}},
		nil, func(ev ToolCallEvent) {
			mu.Lock()
			got = append(got, ev.Call.ID)
			mu.Unlock()
		})
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(got) != fmt.Sprint([]string{"call_1", "call_2"}) {
		t.Errorf("delivered calls = %v, want [call_1 call_2] in tool_calls order", got)
	}
	if len(resp.ToolCalls) != 2 {
		t.Errorf("response tool calls = %v, want 2", resp.ToolCalls)
	}
}

// TestStreamLiveReasoningAndEarlyToolCall: a reasoning model
// streams reasoning_content before its first tool call, and the
// call's name arrives before its arguments close. OnReasoning
// reports each reasoning delta as it arrives (in order), and
// OnToolCallUpdate reports the call the moment it is named
// (Started, arguments still open) and then once per fragment
// that grows the arguments — while the completed call still
// arrives through onToolCall exactly once, and the response
// still carries the full reasoning for the replay.
func TestStreamLiveReasoningAndEarlyToolCall(t *testing.T) {
	var mu sync.Mutex
	var reasoning []string
	var updates []ToolCallUpdateEvent
	delivered := 0
	srv, _, _ := sseServer(t, http.StatusOK,
		"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Voy a crear \"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"una landing page.\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_w1\",\"function\":{\"name\":\"write\",\"arguments\":\"\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{\\\"path\\\":\\\"landing.html\\\",\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"content\\\":\\\"<h1>Hola</h1>\\\"}\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n"+
			"data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "")
	client.SetOnReasoning(func(text string) {
		mu.Lock()
		reasoning = append(reasoning, text)
		mu.Unlock()
	})
	client.SetOnToolCallUpdate(func(ev ToolCallUpdateEvent) {
		mu.Lock()
		updates = append(updates, ev)
		mu.Unlock()
	})
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "crea una landing"}}},
		nil, func(ev ToolCallEvent) {
			mu.Lock()
			delivered++
			mu.Unlock()
		})
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(reasoning, ""); got != "Voy a crear una landing page." {
		t.Errorf("reasoning deltas = %q, want the full thinking in order", got)
	}
	if len(updates) != 3 {
		t.Fatalf("tool updates = %d, want 3 (started + 2 argument fragments): %+v", len(updates), updates)
	}
	if !updates[0].Started || updates[0].Call.Function.Name != "write" || updates[0].Call.Function.Arguments != "" {
		t.Errorf("first update = %+v, want Started write with no arguments yet", updates[0])
	}
	if updates[1].Started || updates[1].Call.Function.Arguments != `{"path":"landing.html",` {
		t.Errorf("second update = %+v, want progress with the path fragment", updates[1])
	}
	if updates[2].Started || updates[2].Call.Function.Arguments != `{"path":"landing.html","content":"<h1>Hola</h1>"}` {
		t.Errorf("third update = %+v, want progress with the complete arguments", updates[2])
	}
	if delivered != 1 {
		t.Errorf("onToolCall fired %d times, want 1 (the completed call)", delivered)
	}
	if resp.ReasoningContent != "Voy a crear una landing page." {
		t.Errorf("response reasoning = %q, want the full thinking for the replay", resp.ReasoningContent)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Arguments != `{"path":"landing.html","content":"<h1>Hola</h1>"}` {
		t.Errorf("response tool calls = %v, want the one completed write call", resp.ToolCalls)
	}
}

// TestStreamTruncatedToolCallIsIncomplete: the stream ends with a
// finish reason and [DONE] but the tool call's arguments are
// truncated JSON. The call is never delivered and is reported in
// IncompleteToolCalls (opencode's tool.input-incomplete).
func TestStreamTruncatedToolCallIsIncomplete(t *testing.T) {
	delivered := 0
	srv, _, _ := sseServer(t, http.StatusOK,
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"READ\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n"+
			"data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "")
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "read it"}}},
		nil, func(ev ToolCallEvent) { delivered++ })
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if delivered != 0 {
		t.Errorf("onToolCall fired %d times for truncated arguments, want 0", delivered)
	}
	if len(resp.IncompleteToolCalls) != 1 {
		t.Fatalf("incomplete calls = %v, want the one truncated read call", resp.IncompleteToolCalls)
	}
	inc := resp.IncompleteToolCalls[0]
	if inc.ID != "call_1" || inc.Function.Name != "read" || inc.Function.Arguments != `{"path":"READ` {
		t.Errorf("incomplete call = %+v, want call_1 read with the truncated args", inc)
	}
}

// TestStreamToolCallCutMidArguments: the connection closes after a
// tool-call fragment, with no finish reason and no [DONE]. The
// call is incomplete — reported, never delivered, and the request
// is NOT retried (a truncated call is a finished turn, not a cut
// stream to retry).
func TestStreamToolCallCutMidArguments(t *testing.T) {
	var requests int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"READ\"}}]}}]}\n\n")
		flusher.Flush()
		// Return without [DONE]: the connection closes here.
	}))
	t.Cleanup(srv.Close)
	delivered := 0
	client := NewClient(srv.URL+"/v1", "")
	client.MaxRetries = 2
	client.RetryBaseDelay = time.Millisecond
	client.RetryMaxDelay = time.Millisecond
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "read it"}}},
		nil, func(ev ToolCallEvent) { delivered++ })
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v (a truncated call must end the turn, not error)", err)
	}
	if delivered != 0 {
		t.Errorf("onToolCall fired %d times for a cut call, want 0", delivered)
	}
	if len(resp.IncompleteToolCalls) != 1 || resp.IncompleteToolCalls[0].ID != "call_1" {
		t.Errorf("incomplete calls = %v, want call_1", resp.IncompleteToolCalls)
	}
	if !resp.Truncated {
		t.Error("Truncated = false, want true for a stream cut mid-call")
	}
	mu.Lock()
	defer mu.Unlock()
	if requests != 1 {
		t.Errorf("server saw %d requests, want 1 (no retry of a truncated call)", requests)
	}
}

// TestStreamToolCallDeliveredOnceAcrossRetry: the first attempt
// delivers call_1 (a text delta after it closes it) and is then
// cut with no call pending, so it is retried. The retry
// re-streams the same call, but it is not delivered again.
func TestStreamToolCallDeliveredOnceAcrossRetry(t *testing.T) {
	var attempts int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"path\\\":\\\"a.txt\\\"}\"}}]}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"reading…\"}}]}\n\n")
		flusher.Flush()
		if n == 1 {
			// Cut after call_1 was delivered and with no
			// call pending: a retryable cut stream.
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(srv.Close)
	var got []string
	client := NewClient(srv.URL+"/v1", "")
	client.MaxRetries = 2
	client.RetryBaseDelay = time.Millisecond
	client.RetryMaxDelay = time.Millisecond
	resp, err := client.ChatCompletionStreamWithToolCalls(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "read it"}}},
		nil, func(ev ToolCallEvent) {
			mu.Lock()
			got = append(got, ev.Call.ID)
			mu.Unlock()
		})
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if fmt.Sprint(got) != fmt.Sprint([]string{"call_1"}) {
		t.Errorf("delivered calls = %v, want [call_1] exactly once across the retry", got)
	}
	if len(resp.ToolCalls) != 1 {
		t.Errorf("response tool calls = %v, want 1", resp.ToolCalls)
	}
	mu.Lock()
	defer mu.Unlock()
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2 (first cut, second clean)", attempts)
	}
}

func TestMessageMarshalJSONEmptyAssistant(t *testing.T) {
	// An assistant message with neither content nor tool_calls
	// is rejected by llama.cpp with 400 "Assistant message
	// must contain either 'content' or 'tool_calls'!". The
	// wire never sends one: it gets the "(no output)"
	// placeholder instead, keeping the turn-taking (and any
	// replayed reasoning) intact.
	marshal := func(m Message) map[string]json.RawMessage {
		t.Helper()
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("json.Marshal(%+v) error: %v", m, err)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(data, &obj); err != nil {
			t.Fatalf("json.Unmarshal(%s) error: %v", data, err)
		}
		return obj
	}
	content := func(obj map[string]json.RawMessage) string {
		raw, ok := obj["content"]
		if !ok {
			return "<absent>"
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "<not a string>"
		}
		return s
	}
	// Empty assistant -> placeholder.
	if got := content(marshal(Message{Role: "assistant"})); got != "(no output)" {
		t.Errorf("empty assistant content = %q, want %q", got, "(no output)")
	}
	// Whitespace-only assistant -> placeholder.
	if got := content(marshal(Message{Role: "assistant", Content: "   "})); got != "(no output)" {
		t.Errorf("whitespace assistant content = %q, want %q", got, "(no output)")
	}
	// Reasoning-only assistant keeps its reasoning and gets
	// the placeholder.
	obj := marshal(Message{Role: "assistant", ReasoningContent: "thinking..."})
	if got := content(obj); got != "(no output)" {
		t.Errorf("reasoning-only assistant content = %q, want %q", got, "(no output)")
	}
	if _, ok := obj["reasoning_content"]; !ok {
		t.Errorf("reasoning-only assistant lost its reasoning_content: %v", obj)
	}
	// The placeholder round-trips back to content.
	var back Message
	data, _ := json.Marshal(Message{Role: "assistant"})
	if err := json.Unmarshal(data, &back); err != nil || back.Content != "(no output)" {
		t.Errorf("round-trip = %+v, err = %v, want Content %q", back, err, "(no output)")
	}
	// Text assistant unchanged.
	if got := content(marshal(Message{Role: "assistant", Content: "hello"})); got != "hello" {
		t.Errorf("text assistant content = %q, want %q", got, "hello")
	}
	// Tool-call assistant without text unchanged: a valid
	// shape, no placeholder.
	obj = marshal(Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Type: "function", Function: FunctionCall{Name: "read", Arguments: "{}"}}}})
	if _, ok := obj["content"]; ok {
		t.Errorf("tool-call assistant gained content: %v", obj)
	}
	if _, ok := obj["tool_calls"]; !ok {
		t.Errorf("tool-call assistant lost its tool_calls: %v", obj)
	}
	// Parts assistant unchanged.
	obj = marshal(Message{Role: "assistant", Parts: []ContentPart{TextPart("hi")}})
	if _, ok := obj["content"]; !ok {
		t.Errorf("parts assistant lost its content array: %v", obj)
	}
	// Non-assistant empty messages are left alone: the loop
	// fills those upstream, and inventing text for them here
	// would hide a caller bug.
	if _, ok := marshal(Message{Role: "user"})["content"]; ok {
		t.Error("empty user message gained content")
	}
}
