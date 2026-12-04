package commandcode

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func TestConvertMessagesGolden(t *testing.T) {
	// The wire-protocol.md examples, converted from the loop's
	// history shape: system goes to params.system, user and
	// assistant map to ModelMessage parts, consecutive tool
	// results merge into one role:"tool" message.
	history := []openai.Message{
		{Role: "system", Content: "You are a coding agent."},
		{Role: "system", Content: "Use tabs."},
		{Role: "user", Content: "What is 17 * 23?"},
		{Role: "assistant", Content: "Let me read it.", ReasoningContent: "thinking out loud", ToolCalls: []openai.ToolCall{
			{ID: "call_1", Type: "function", Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"x.go"}`}},
		}},
		{Role: "tool", Content: "package main", ToolCallID: "call_1"},
		{Role: "tool", Content: "error: file not found", ToolCallID: "call_2"},
		{Role: "user", Content: "Thanks"},
	}
	system, msgs := convertMessages(history)
	if system != "You are a coding agent.\n\nUse tabs." {
		t.Fatalf("system = %q, want the two system messages joined", system)
	}
	if len(msgs) != 4 {
		t.Fatalf("messages = %d, want 4 (user, assistant, tool, user)", len(msgs))
	}
	if msgs[0].Role != "user" || len(msgs[0].Content) != 1 || msgs[0].Content[0].Text != "What is 17 * 23?" {
		t.Fatalf("user message = %+v", msgs[0])
	}
	assistant := msgs[1]
	if assistant.Role != "assistant" || len(assistant.Content) != 2 {
		t.Fatalf("assistant message = %+v, want text + tool-call", assistant)
	}
	if assistant.Content[0].Type != "text" || assistant.Content[0].Text != "Let me read it." {
		t.Fatalf("assistant text part = %+v", assistant.Content[0])
	}
	call := assistant.Content[1]
	if call.Type != "tool-call" || call.ToolCallID != "call_1" || call.ToolName != "read" {
		t.Fatalf("tool-call part = %+v", call)
	}
	input, ok := call.Input.(map[string]any)
	if !ok || input["path"] != "x.go" {
		t.Fatalf("tool-call input = %#v, want {path:x.go} as an object", call.Input)
	}
	tool := msgs[2]
	if tool.Role != "tool" || len(tool.Content) != 2 {
		t.Fatalf("tool message = %+v, want the two results merged", tool)
	}
	if tool.Content[0].Type != "tool-result" || tool.Content[0].Output.Type != "text" || tool.Content[0].Output.Value != "package main" {
		t.Fatalf("first tool result = %+v", tool.Content[0])
	}
	// The "error: " prefix marks a failed tool result.
	if tool.Content[1].Output.Type != "error-text" {
		t.Fatalf("second tool result output type = %q, want error-text", tool.Content[1].Output.Type)
	}
	// Reasoning is dropped on send: the upstream reconstructs
	// its own.
	raw, _ := json.Marshal(msgs)
	if strings.Contains(string(raw), "thinking out loud") {
		t.Fatal("reasoning leaked into the converted messages")
	}
}

func TestConvertMessagesImageParts(t *testing.T) {
	// A multimodal user message lowers its text parts and its
	// image parts (AI SDK v5 image parts, data URL intact);
	// an image-only message still sends, and a parts message
	// with nothing in it is skipped like an empty string one.
	const dataURL = "data:image/png;base64,AAAA"
	_, msgs := convertMessages([]openai.Message{{
		Role: "user",
		Parts: []openai.ContentPart{
			openai.TextPart("look at this [Image 1]"),
			openai.ImagePart(dataURL),
		},
	}})
	if len(msgs) != 1 || msgs[0].Role != "user" || len(msgs[0].Content) != 2 {
		t.Fatalf("messages = %+v, want one user message with 2 parts", msgs)
	}
	if msgs[0].Content[0].Type != "text" || msgs[0].Content[0].Text != "look at this [Image 1]" {
		t.Errorf("text part = %+v", msgs[0].Content[0])
	}
	if msgs[0].Content[1].Type != "image" || msgs[0].Content[1].Image != dataURL {
		t.Errorf("image part = %+v, want {type:image image:%s}", msgs[0].Content[1], dataURL)
	}
	raw, _ := json.Marshal(msgs)
	if !strings.Contains(string(raw), `"type":"image"`) {
		t.Errorf("wire JSON must carry the image part: %s", raw)
	}
	_, msgs = convertMessages([]openai.Message{{Role: "user", Parts: []openai.ContentPart{}}})
	if len(msgs) != 0 {
		t.Errorf("empty parts message must be skipped, got %+v", msgs)
	}
}

func TestConvertMessagesSkipsEmpty(t *testing.T) {
	// An empty user message and an assistant message with
	// neither text nor calls convert to nothing: the gateway
	// rejects empty entries.
	_, msgs := convertMessages([]openai.Message{
		{Role: "user", Content: ""},
		{Role: "assistant", Content: ""},
		{Role: "user", Content: "hi"},
	})
	if len(msgs) != 1 || msgs[0].Content[0].Text != "hi" {
		t.Fatalf("messages = %+v, want only the non-empty user message", msgs)
	}
}

func TestConvertTools(t *testing.T) {
	tools := convertTools([]openai.Tool{
		{Type: "function", Function: openai.ToolFunction{
			Name:        "read",
			Description: "Read a file",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
		}},
		{Type: "function", Function: openai.ToolFunction{Name: "shell", Description: "Run a command"}},
	})
	if tools == nil {
		t.Fatal("convertTools returned nil: the envelope needs tools: [], not null")
	}
	if len(tools) != 2 {
		t.Fatalf("convertTools = %d tools, want 2", len(tools))
	}
	if tools[0].Name != "read" || tools[0].Description != "Read a file" {
		t.Fatalf("tools[0] = %+v, want name + description", tools[0])
	}
	schema, ok := tools[0].InputSchema.(map[string]any)
	if !ok || schema["type"] != "object" {
		t.Fatalf("tools[0].InputSchema = %#v, want the JSON Schema object", tools[0].InputSchema)
	}
	// A tool with no parameters still carries an object schema
	// (the gateway rejects a null input_schema).
	schema, ok = tools[1].InputSchema.(map[string]any)
	if !ok || schema["type"] != "object" {
		t.Fatalf("tools[1].InputSchema = %#v, want the default object schema", tools[1].InputSchema)
	}
	// The wire shape is snake_case: marshal one tool and check
	// the keys.
	raw, err := json.Marshal(tools[0])
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire["input_schema"]; !ok {
		t.Fatalf("wire tool = %s, want input_schema (snake_case)", raw)
	}
	if _, ok := wire["inputSchema"]; ok {
		t.Fatalf("wire tool = %s, must not carry camelCase inputSchema", raw)
	}
	if len(convertTools(nil)) != 0 || convertTools(nil) == nil {
		t.Fatal("convertTools(nil) must be an empty non-nil slice")
	}
}

func TestParseToolInput(t *testing.T) {
	obj := parseToolInput(`{"path":"x.go","n":3}`)
	m, ok := obj.(map[string]any)
	if !ok || m["path"] != "x.go" {
		t.Fatalf("parseToolInput = %#v", obj)
	}
	if obj := parseToolInput(`{"path":`); len(obj.(map[string]any)) != 0 {
		t.Fatalf("parseToolInput of broken JSON = %#v, want an empty object", obj)
	}
	if obj := parseToolInput(""); len(obj.(map[string]any)) != 0 {
		t.Fatalf("parseToolInput of empty args = %#v, want an empty object", obj)
	}
}
