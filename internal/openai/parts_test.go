package openai

// Tests for multimodal messages: a user message carrying text +
// image parts sends content as an array (opencode's lowerMedia
// shape), and a plain message still sends content as a string.
// Every test runs against a local httptest server — no real
// provider, no API key, no network.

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

const testImageDataURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func TestMessagePartsMarshal(t *testing.T) {
	msg := Message{Role: "user", Parts: []ContentPart{
		TextPart("what is in this image? [Image 1]"),
		TextPart("Attached file: shot.png"),
		ImagePart(testImageDataURL),
	}}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	var content []ContentPart
	if err := json.Unmarshal(obj["content"], &content); err != nil {
		t.Fatalf("content is not a parts array: %s", raw)
	}
	if len(content) != 3 || content[0].Type != "text" || content[0].Text != "what is in this image? [Image 1]" {
		t.Errorf("text parts = %+v", content)
	}
	if content[2].Type != "image_url" || content[2].ImageURL == nil || content[2].ImageURL.URL != testImageDataURL {
		t.Errorf("image part = %+v, want image_url with the data URL", content[2])
	}
	if strings.Contains(string(raw), "detail") {
		t.Errorf("opencode sends no detail field; raw = %s", raw)
	}
	// Round-trip: the parts survive decode, and TextContent
	// reads the text back out.
	var back Message
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Parts) != 3 || back.Content != "" {
		t.Errorf("decoded = %+v", back)
	}
	if got := back.TextContent(); got != "what is in this image? [Image 1]Attached file: shot.png" {
		t.Errorf("TextContent = %q", got)
	}
}

func TestMessagePlainContentStillString(t *testing.T) {
	msg := Message{Role: "user", Content: "hello"}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	var content string
	if err := json.Unmarshal(obj["content"], &content); err != nil || content != "hello" {
		t.Fatalf("plain message content must stay a string: %s", raw)
	}
	var back Message
	if err := json.Unmarshal([]byte(`{"role":"user","content":"hi"}`), &back); err != nil {
		t.Fatal(err)
	}
	if back.Content != "hi" || len(back.Parts) != 0 {
		t.Errorf("decoded plain message = %+v", back)
	}
}

func TestMessagePartsWithReasoningField(t *testing.T) {
	msg := Message{Role: "assistant", Parts: nil, Content: "done", ReasoningContent: "thinking", ReasoningField: "reasoning"}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"reasoning":"thinking"`) || strings.Contains(string(raw), "reasoning_content") {
		t.Errorf("reasoning must travel under its own field: %s", raw)
	}
}

// TestStreamSendsImageParts is the fake-server payload proof: the
// request body the client actually sends carries the image as an
// image_url part with the exact data URL — not as text, and not
// dropped.
func TestStreamSendsImageParts(t *testing.T) {
	var rawBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a red square\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()
	client := NewClient(srv.URL+"/v1", "test-key")
	msg := Message{Role: "user", Parts: []ContentPart{
		TextPart("describe this [Image 1]"),
		ImagePart(testImageDataURL),
	}}
	resp, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "test-model", Messages: []Message{msg}},
		func(string) {})
	if err != nil {
		t.Fatalf("ChatCompletionStream: %v", err)
	}
	if resp.Text != "a red square" {
		t.Errorf("text = %q", resp.Text)
	}
	var wire struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(rawBody, &wire); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, rawBody)
	}
	if len(wire.Messages) != 1 || wire.Messages[0].Role != "user" {
		t.Fatalf("messages = %s", rawBody)
	}
	var parts []ContentPart
	if err := json.Unmarshal(wire.Messages[0].Content, &parts); err != nil {
		t.Fatalf("content is not a parts array: %s", rawBody)
	}
	if len(parts) != 2 || parts[0].Type != "text" || parts[0].Text != "describe this [Image 1]" {
		t.Errorf("text part = %+v", parts)
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil || parts[1].ImageURL.URL != testImageDataURL {
		t.Errorf("image part = %+v, want the exact data URL", parts[1])
	}
}
