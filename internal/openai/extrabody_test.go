package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// rawBodyServer serves one scripted SSE body for POST
// /chat/completions and records the raw request body it saw,
// so tests can assert on keys the ChatRequest struct does not
// carry (the extraBody overlay).
func rawBodyServer(t *testing.T, body string) (*httptest.Server, *[]byte) {
	t.Helper()
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" && r.Method == http.MethodPost {
			got, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

const sseTextReply = "data: {\"choices\":[{\"delta\":{\"content\":\"¡Hola\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: [DONE]\n\n"

func TestMergeExtraBodyAddsNestedObject(t *testing.T) {
	body := []byte(`{"model":"qwen4","messages":[{"role":"user","content":"hi"}],"stream":true,"max_tokens":32000}`)
	extra := map[string]json.RawMessage{
		"chat_template_kwargs": json.RawMessage(`{"enable_thinking":false}`),
	}
	merged, err := mergeExtraBody(body, extra)
	if err != nil {
		t.Fatalf("mergeExtraBody returned error: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatalf("merged body is not valid JSON: %v", err)
	}
	ctk, ok := got["chat_template_kwargs"].(map[string]any)
	if !ok {
		t.Fatalf("merged body has no chat_template_kwargs object: %s", merged)
	}
	if ctk["enable_thinking"] != false {
		t.Errorf("enable_thinking = %v, want false", ctk["enable_thinking"])
	}
	// The client's own fields are untouched.
	if got["model"] != "qwen4" || got["max_tokens"] != float64(32000) || got["stream"] != true {
		t.Errorf("client fields changed: %s", merged)
	}
}

func TestMergeExtraBodyClientFieldsWin(t *testing.T) {
	body := []byte(`{"model":"qwen4","messages":[],"stream":true,"max_tokens":32000,"temperature":0.7}`)
	extra := map[string]json.RawMessage{
		"model":       json.RawMessage(`"other-model"`),
		"max_tokens":  json.RawMessage(`1`),
		"temperature": json.RawMessage(`9`),
		"messages":    json.RawMessage(`[{"role":"user","content":"forged"}]`),
		"stream":      json.RawMessage(`false`),
		"top_k":       json.RawMessage(`40`),
	}
	merged, err := mergeExtraBody(body, extra)
	if err != nil {
		t.Fatalf("mergeExtraBody returned error: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatalf("merged body is not valid JSON: %v", err)
	}
	if got["model"] != "qwen4" {
		t.Errorf("model = %v, want qwen4 (client wins)", got["model"])
	}
	if got["max_tokens"] != float64(32000) {
		t.Errorf("max_tokens = %v, want 32000 (client wins)", got["max_tokens"])
	}
	if got["temperature"] != 0.7 {
		t.Errorf("temperature = %v, want 0.7 (client wins)", got["temperature"])
	}
	if got["stream"] != true {
		t.Errorf("stream = %v, want true (client wins)", got["stream"])
	}
	if got["messages"] == nil {
		t.Errorf("messages missing: %s", merged)
	}
	// A key the client did not set is added wholesale.
	if got["top_k"] != float64(40) {
		t.Errorf("top_k = %v, want 40", got["top_k"])
	}
}

func TestMergeExtraBodyDeepMergesObjects(t *testing.T) {
	// The request already carries a chat_template_kwargs
	// object: the overlay joins it key by key instead of
	// replacing it, and the client's key wins on conflict.
	body := []byte(`{"model":"qwen4","messages":[],"stream":true,"chat_template_kwargs":{"thinking":true,"budget":100}}`)
	extra := map[string]json.RawMessage{
		"chat_template_kwargs": json.RawMessage(`{"enable_thinking":false,"budget":50}`),
	}
	merged, err := mergeExtraBody(body, extra)
	if err != nil {
		t.Fatalf("mergeExtraBody returned error: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatalf("merged body is not valid JSON: %v", err)
	}
	ctk, ok := got["chat_template_kwargs"].(map[string]any)
	if !ok {
		t.Fatalf("merged body has no chat_template_kwargs object: %s", merged)
	}
	if ctk["enable_thinking"] != false {
		t.Errorf("enable_thinking = %v, want false (overlay added)", ctk["enable_thinking"])
	}
	if ctk["thinking"] != true {
		t.Errorf("thinking = %v, want true (client key kept)", ctk["thinking"])
	}
	if ctk["budget"] != float64(100) {
		t.Errorf("budget = %v, want 100 (client wins on conflict)", ctk["budget"])
	}
}

func TestMergeExtraBodyInvalidJSON(t *testing.T) {
	body := []byte(`{"model":"qwen4","messages":[],"stream":true}`)
	extra := map[string]json.RawMessage{
		"chat_template_kwargs": json.RawMessage(`{broken`),
	}
	if _, err := mergeExtraBody(body, extra); err == nil {
		t.Errorf("mergeExtraBody with invalid overlay JSON: want an error")
	}
}

func TestStreamExtraBodySent(t *testing.T) {
	srv, gotBody := rawBodyServer(t, sseTextReply)
	client := NewClient(srv.URL+"/v1", "")
	client.ExtraBody = map[string]json.RawMessage{
		"chat_template_kwargs": json.RawMessage(`{"enable_thinking":false}`),
		"top_k":                json.RawMessage(`40`),
	}
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "qwen4", Messages: []Message{{Role: "user", Content: "Hola"}}}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if resp.Text != "¡Hola" {
		t.Errorf("text = %q, want %q", resp.Text, "¡Hola")
	}
	var body map[string]any
	if err := json.Unmarshal(*gotBody, &body); err != nil {
		t.Fatalf("request body is not valid JSON: %v", err)
	}
	ctk, ok := body["chat_template_kwargs"].(map[string]any)
	if !ok || ctk["enable_thinking"] != false {
		t.Errorf("request body has no chat_template_kwargs.enable_thinking=false: %s", *gotBody)
	}
	if body["top_k"] != float64(40) {
		t.Errorf("request body top_k = %v, want 40", body["top_k"])
	}
	if body["model"] != "qwen4" {
		t.Errorf("request body model = %v, want qwen4", body["model"])
	}
}

func TestStreamWithoutExtraBodyIsByteIdentical(t *testing.T) {
	// No overlay (nil and empty alike): the request body is
	// exactly the marshaled ChatRequest — the merge is skipped
	// entirely, so the bytes are identical to the request
	// without the feature. Compare the two no-overlay spellings
	// against each other, byte for byte.
	srv, gotBody := rawBodyServer(t, sseTextReply)
	req := ChatRequest{Model: "qwen4", Messages: []Message{{Role: "user", Content: "Hola"}}}
	var bodies [][]byte
	for _, extra := range []map[string]json.RawMessage{nil, {}} {
		*gotBody = nil
		client := NewClient(srv.URL+"/v1", "")
		client.ExtraBody = extra
		if _, err := client.ChatCompletionStream(context.Background(), req, nil); err != nil {
			t.Fatalf("ChatCompletionStream returned error: %v", err)
		}
		bodies = append(bodies, append([]byte(nil), *gotBody...))
	}
	if string(bodies[0]) != string(bodies[1]) {
		t.Errorf("nil vs empty overlay bodies differ:\nnil:   %s\nempty: %s", bodies[0], bodies[1])
	}
	if !strings.Contains(string(bodies[0]), `"model":"qwen4"`) {
		t.Errorf("request body = %s, want the plain request", bodies[0])
	}
	// Direct check: merging an empty overlay is a no-op.
	plain, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal(ChatRequest): %v", err)
	}
	merged, err := mergeExtraBody(plain, map[string]json.RawMessage{})
	if err != nil {
		t.Fatalf("mergeExtraBody(empty) returned error: %v", err)
	}
	if string(plain) != string(merged) {
		t.Errorf("empty overlay changed the body:\nplain:  %s\nmerged: %s", plain, merged)
	}
}
