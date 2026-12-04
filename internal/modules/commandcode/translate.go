package commandcode

import (
	"encoding/json"
	"strings"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// Message conversion: openai.Message (the loop's history) to the
// Vercel AI SDK ModelMessage shape /alpha/generate speaks
// (pi's convertMessages in index.ts). The gateway rejects any
// other shape ("messages do not match the ModelMessage[]
// schema").
//
//   - system messages do not exist in ModelMessage: they are
//     collected into params.system (joined with a blank line).
//   - user: { role: "user", content: [{ type: "text", text }] },
//     or, for a multimodal turn, text parts plus one
//     { type: "image", image: <data URL> } part per image
//     (the AI SDK v5 image part shape).
//   - assistant: text parts plus one tool-call part per call
//     (input is the parsed arguments object, not the JSON
//     string). Reasoning is dropped on send — pi skips
//     "thinking" the same way: the upstream reconstructs its own
//     reasoning, and replaying ours would be a second voice.
//   - tool: { role: "tool", content: [{ type: "tool-result",
//     toolCallId, toolName, output: { type: "text"|"error-text",
//     value } }] }; consecutive tool results merge into one
//     role:"tool" message.

// cmdMessage is one Vercel AI SDK ModelMessage.
type cmdMessage struct {
	Role    string       `json:"role"`
	Content []cmdContent `json:"content"`
}

// cmdContent is one content part of a ModelMessage.
type cmdContent struct {
	Type       string      `json:"type"`
	Text       string      `json:"text,omitempty"`
	Image      string      `json:"image,omitempty"`
	ToolCallID string      `json:"toolCallId,omitempty"`
	ToolName   string      `json:"toolName,omitempty"`
	Input      any         `json:"input,omitempty"`
	Output     *cmdOutput  `json:"output,omitempty"`
}

// cmdOutput is a tool-result output: text or error-text plus the
// value (never a raw string).
type cmdOutput struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// cmdTool is one declared tool: name, description and the JSON
// Schema under the snake_case input_schema key (the gateway
// rewrites it to Vercel's inputSchema itself).
type cmdTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputSchema any    `json:"input_schema,omitempty"`
}

// convertMessages converts the loop's history to ModelMessage
// form, returning the system prompt (for params.system) and the
// messages. A message that converts to nothing (an empty user
// message, an assistant message with neither text nor calls) is
// skipped: the gateway rejects empty entries.
func convertMessages(msgs []openai.Message) (string, []cmdMessage) {
	var system []string
	var out []cmdMessage
	toolNameByID := map[string]string{}
	for _, msg := range msgs {
		switch msg.Role {
		case "system":
			if msg.Content != "" {
				system = append(system, msg.Content)
			}
		case "user":
			// A multimodal user message (text + image parts)
			// lowers to the AI SDK ModelMessage parts pi
			// forwards: text parts as {type:"text"} and image
			// parts as {type:"image", image: <data URL>} — the
			// AI SDK v5 image part shape. Whether the
			// gateway actually accepts image parts and forwards
			// them to the model is server-side and cannot be
			// verified from here (no live call is made in this
			// repo): a model without vision fails the turn
			// with the gateway's error, exactly like opencode
			// lets a vision-less provider reject the request.
			if len(msg.Parts) > 0 {
				var content []cmdContent
				for _, p := range msg.Parts {
					switch p.Type {
					case "text":
						if p.Text != "" {
							content = append(content, cmdContent{Type: "text", Text: p.Text})
						}
					case "image_url":
						if p.ImageURL != nil && p.ImageURL.URL != "" {
							content = append(content, cmdContent{Type: "image", Image: p.ImageURL.URL})
						}
					}
				}
				if len(content) > 0 {
					out = append(out, cmdMessage{Role: "user", Content: content})
				}
				continue
			}
			if msg.Content == "" {
				continue
			}
			out = append(out, cmdMessage{
				Role:    "user",
				Content: []cmdContent{{Type: "text", Text: msg.Content}},
			})
		case "assistant":
			var content []cmdContent
			if msg.Content != "" {
				content = append(content, cmdContent{Type: "text", Text: msg.Content})
			}
			for _, call := range msg.ToolCalls {
				toolNameByID[call.ID] = call.Function.Name
				content = append(content, cmdContent{
					Type:       "tool-call",
					ToolCallID: call.ID,
					ToolName:   call.Function.Name,
					Input:      parseToolInput(call.Function.Arguments),
				})
			}
			// Reasoning is dropped on send (see above).
			if len(content) > 0 {
				out = append(out, cmdMessage{Role: "assistant", Content: content})
			}
		case "tool":
			name := toolNameByID[msg.ToolCallID]
			if name == "" {
				name = "unknown"
			}
			outputType := "text"
			if strings.HasPrefix(msg.Content, "error: ") {
				// The executor marks a failed tool result
				// with the "error: " prefix (tools.go): the
				// gateway's error-text output is the same
				// distinction pi's isError carries.
				outputType = "error-text"
			}
			block := cmdContent{
				Type:       "tool-result",
				ToolCallID: msg.ToolCallID,
				ToolName:   name,
				Output:     &cmdOutput{Type: outputType, Value: msg.Content},
			}
			// Consecutive tool results merge into one
			// role:"tool" message.
			if n := len(out); n > 0 && out[n-1].Role == "tool" {
				out[n-1].Content = append(out[n-1].Content, block)
			} else {
				out = append(out, cmdMessage{Role: "tool", Content: []cmdContent{block}})
			}
		}
	}
	return strings.Join(system, "\n\n"), out
}

// parseToolInput parses a tool call's arguments JSON into the
// object the tool-call part carries. Invalid JSON (a call the
// stream left unfinished) becomes an empty object: the gateway
// validates the shape, and a half-built call must never be
// re-sent as a string.
func parseToolInput(args string) any {
	if strings.TrimSpace(args) == "" {
		return map[string]any{}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(args), &obj); err != nil {
		return map[string]any{}
	}
	return obj
}

// convertTools converts the loop's declared tools to the wire
// shape: one {name, description, input_schema} per tool. The
// gateway rewrites input_schema to Vercel's inputSchema itself.
// A tool with no parameters still carries an object schema (the
// gateway rejects a null input_schema). The result is never nil:
// the envelope needs "tools": [], not null.
func convertTools(tools []openai.Tool) []cmdTool {
	out := make([]cmdTool, 0, len(tools))
	for _, t := range tools {
		schema := t.Function.Parameters
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		out = append(out, cmdTool{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			InputSchema: schema,
		})
	}
	return out
}
