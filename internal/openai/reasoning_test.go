package openai

// Reasoning passthrough tests: the stream's reasoning deltas are
// captured and replayed on the next request, like opencode's
// openai-chat.ts. Nothing is invented: a server that sends no
// reasoning yields an empty replay.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// reasoningServer streams the given SSE events, then [DONE].
func reasoningServer(t *testing.T, events ...string) *Client {
	t.Helper()
	body := ""
	for _, ev := range events {
		body += "data: " + ev + "\n\n"
	}
	body += "data: [DONE]\n\n"
	srv, _, _ := sseServer(t, 200, body)
	client := NewClient(srv.URL+"/v1", "")
	client.FirstTokenTimeout = 5 * time.Second
	client.IdleTimeout = 5 * time.Second
	return client
}

func TestReasoningContentCaptured(t *testing.T) {
	client := reasoningServer(t,
		`{"choices":[{"delta":{"reasoning_content":"Let me think…"}}]}`,
		`{"choices":[{"delta":{"reasoning_content":" step by step"}}]}`,
		`{"choices":[{"delta":{"content":"The answer"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	)
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "The answer" {
		t.Errorf("text = %q, want the reply text", resp.Text)
	}
	if resp.ReasoningContent != "Let me think… step by step" {
		t.Errorf("reasoning = %q, want the concatenated thinking text", resp.ReasoningContent)
	}
	if resp.ReasoningField != "reasoning_content" {
		t.Errorf("reasoning field = %q, want reasoning_content", resp.ReasoningField)
	}
	if len(resp.ReasoningDetails) != 0 {
		t.Errorf("reasoning details = %v, want none", resp.ReasoningDetails)
	}
}

func TestReasoningAlternateFieldRemembered(t *testing.T) {
	client := reasoningServer(t,
		`{"choices":[{"delta":{"reasoning_text":"Thinking out loud"}}]}`,
		`{"choices":[{"delta":{"content":"Done"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	)
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.ReasoningContent != "Thinking out loud" {
		t.Errorf("reasoning = %q, want the reasoning_text", resp.ReasoningContent)
	}
	if resp.ReasoningField != "reasoning_text" {
		t.Errorf("reasoning field = %q, want reasoning_text (the field the server used)", resp.ReasoningField)
	}
	// The replay uses the same field.
	msg := Message{Role: "assistant", Content: resp.Text, ReasoningContent: resp.ReasoningContent, ReasoningField: resp.ReasoningField}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	if !strings.Contains(string(raw), `"reasoning_text":"Thinking out loud"`) {
		t.Errorf("replayed message %s does not carry reasoning_text", raw)
	}
	if strings.Contains(string(raw), "reasoning_content") {
		t.Errorf("replayed message %s carries reasoning_content too, want only the observed field", raw)
	}
}

func TestReasoningDetailsOpenRouterVerbatim(t *testing.T) {
	client := reasoningServer(t,
		`{"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":"First","index":0,"signature":"sig"}]}}]}`,
		`{"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":" second","index":0,"signature":"sig"}]}}]}`,
		`{"choices":[{"delta":{"content":"Done"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	)
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	// OpenRouter entries replay unmodified, index included.
	if len(resp.ReasoningDetails) != 2 {
		t.Fatalf("reasoning details = %d entries, want 2", len(resp.ReasoningDetails))
	}
	if !strings.Contains(string(resp.ReasoningDetails[0]), `"index":0`) {
		t.Errorf("first detail %s lost its index, want it kept verbatim", resp.ReasoningDetails[0])
	}
	if !strings.Contains(string(resp.ReasoningDetails[1]), "second") {
		t.Errorf("second detail %s, want the second delta", resp.ReasoningDetails[1])
	}
}

func TestReasoningDetailsKimiMergedWithoutIndex(t *testing.T) {
	client := reasoningServer(t,
		`{"choices":[{"delta":{"reasoning_details":[{"type":"summary","summary":"Think","index":0}]}}]}`,
		`{"choices":[{"delta":{"reasoning_details":[{"type":"summary","summary":"ing more","index":0}]}}]}`,
		`{"choices":[{"delta":{"reasoning_details":[{"type":"summary","summary":"Other","index":1}]}}]}`,
		`{"choices":[{"delta":{"content":"Done"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	)
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	// Kimi deltas for one index merge; the stream-only index is
	// stripped on replay.
	if len(resp.ReasoningDetails) != 2 {
		t.Fatalf("reasoning details = %d entries, want 2 (index 0 merged, index 1 separate)", len(resp.ReasoningDetails))
	}
	var first map[string]any
	if err := json.Unmarshal(resp.ReasoningDetails[0], &first); err != nil {
		t.Fatalf("first detail does not parse: %v", err)
	}
	if first["summary"] != "Thinking more" {
		t.Errorf("first detail summary = %v, want the merged text", first["summary"])
	}
	if _, ok := first["index"]; ok {
		t.Errorf("first detail %s still carries index, want it stripped", resp.ReasoningDetails[0])
	}
}

func TestReasoningOpaqueLatestWins(t *testing.T) {
	client := reasoningServer(t,
		`{"choices":[{"delta":{"reasoning_content":"a","reasoning_opaque":"opaque-1"}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"b","reasoning_opaque":"opaque-2"}}]}`,
		`{"choices":[{"delta":{"content":"Done"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	)
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.ReasoningOpaque != "opaque-2" {
		t.Errorf("reasoning opaque = %q, want the latest value", resp.ReasoningOpaque)
	}
	if resp.ReasoningContent != "ab" {
		t.Errorf("reasoning = %q, want the concatenated text", resp.ReasoningContent)
	}
}

func TestNoReasoningWhenServerSendsNone(t *testing.T) {
	client := reasoningServer(t,
		`{"choices":[{"delta":{"content":"Plain reply"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	)
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.ReasoningContent != "" || resp.ReasoningField != "" || len(resp.ReasoningDetails) != 0 || resp.ReasoningOpaque != "" {
		t.Errorf("reasoning leaked without the server sending any: %+v", resp)
	}
	msg := Message{Role: "assistant", Content: resp.Text, ReasoningContent: resp.ReasoningContent}
	raw, _ := json.Marshal(msg)
	if strings.Contains(string(raw), "reasoning") {
		t.Errorf("replayed message %s carries reasoning, want none", raw)
	}
}

func TestMessageReasoningMarshalRoundTrip(t *testing.T) {
	// Default field: reasoning_content.
	msg := Message{Role: "assistant", Content: "done", ReasoningContent: "thinking"}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	if !strings.Contains(string(raw), `"reasoning_content":"thinking"`) {
		t.Errorf("message %s does not carry reasoning_content", raw)
	}
	var back Message
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if back.ReasoningContent != "thinking" || back.ReasoningField != "reasoning_content" {
		t.Errorf("round trip = %+v, want the reasoning back under reasoning_content", back)
	}
	// A server that used "reasoning" replays under "reasoning".
	raw2 := []byte(`{"role":"assistant","content":"done","reasoning":"deep thought"}`)
	var msg2 Message
	if err := json.Unmarshal(raw2, &msg2); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if msg2.ReasoningContent != "deep thought" || msg2.ReasoningField != "reasoning" {
		t.Errorf("unmarshal = %+v, want the reasoning under its field", msg2)
	}
	raw3, err := json.Marshal(msg2)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	if !strings.Contains(string(raw3), `"reasoning":"deep thought"`) || strings.Contains(string(raw3), "reasoning_content") {
		t.Errorf("re-marshal %s, want only the reasoning field", raw3)
	}
}

// The full loop: a turn whose reply carried reasoning sends it
// back on the assistant message of the next request, verbatim.
func TestReasoningReplayedOnNextRequest(t *testing.T) {
	var secondReq []byte
	// A server that answers the first request with reasoning and
	// records the second request's raw body.
	var firstDone bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if !firstDone {
			firstDone = true
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Because the sky\",\"reasoning_details\":[{\"type\":\"reasoning.text\",\"text\":\"sky?\",\"index\":0}]}}]}\n\n"))
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Blue\"}}]}\n\n"))
			w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
			w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		secondReq = raw
		w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Indeed\"}}]}\n\n"))
		w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	client := NewClient(srv.URL+"/v1", "")
	client.FirstTokenTimeout = 5 * time.Second
	client.IdleTimeout = 5 * time.Second
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("first ChatCompletionStream returned error: %v", err)
	}
	if resp.ReasoningContent == "" {
		t.Fatal("first reply carried no reasoning")
	}
	// The agent loop appends the assistant turn (with its
	// reasoning) and asks again.
	_, err = client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: resp.Text, ReasoningContent: resp.ReasoningContent, ReasoningField: resp.ReasoningField, ReasoningDetails: resp.ReasoningDetails},
			{Role: "user", Content: "and then?"},
		}}, nil)
	if err != nil {
		t.Fatalf("second ChatCompletionStream returned error: %v", err)
	}
	if !strings.Contains(string(secondReq), `"reasoning_content":"Because the sky"`) {
		t.Errorf("second request %s does not replay the reasoning", secondReq)
	}
	if !strings.Contains(string(secondReq), `"reasoning_details":[{"type":"reasoning.text","text":"sky?","index":0}]`) {
		t.Errorf("second request %s does not replay the reasoning_details", secondReq)
	}
}
