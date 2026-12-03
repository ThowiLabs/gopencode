package commandcode

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// NDJSON event parsing: the /alpha/generate response is a stream
// of \n-separated JSON objects (no SSE, no "data:" prefix), one
// per line (pi's ndjsonLines + the event switch in
// streamCommandCode, index.ts). A single logical block
// (reasoning / text / tool call) is keyed by an id, so blocks
// interleave.
//
// Event types: start, start-step, reasoning-start/delta/end,
// text-start/delta/end, tool-input-start/delta/end, tool-call
// (fallback, carries the full input object), finish-step/finish,
// error. The tool events use field "id", but the final redundant
// tool-call event uses "toolCallId" — both are resolved
// (id ?? toolCallId) and doubled end events are deduped, like pi.

// ndjsonParser accumulates one stream into the pieces the alpha
// client returns: text, reasoning, completed and incomplete tool
// calls, usage and the finish reason.
type ndjsonParser struct {
	text      strings.Builder
	reasoning strings.Builder
	// calls are the tool calls in first-seen order.
	calls []*pendingCall
	byID  map[string]*pendingCall
	// sawTerminal is set by finish-step or finish: without
	// either, the stream ended early and the turn is an error,
	// not a partial success.
	sawTerminal  bool
	finishReason string
	promptTokens int
	completionTokens int
	// err is set by an "error" event: the stream failed with
	// the gateway's own message.
	err error
}

// pendingCall is one tool call being assembled from its
// tool-input events.
type pendingCall struct {
	id   string
	name string
	// jsonBuf accumulates the tool-input-delta chunks (a JSON
	// string); input is the parsed object once it closes.
	jsonBuf strings.Builder
	input   map[string]any
	// ended reports that tool-input-end or tool-call arrived.
	ended bool
	// complete reports that the input is a valid, closed JSON
	// object (or came whole on a tool-call event).
	complete bool
}

// handleEvent folds one decoded NDJSON event into the parser.
func (p *ndjsonParser) handleEvent(ev map[string]any) {
	if p.byID == nil {
		p.byID = map[string]*pendingCall{}
	}
	typ, _ := ev["type"].(string)
	switch typ {
	case "reasoning-delta":
		if text, ok := ev["text"].(string); ok {
			p.reasoning.WriteString(text)
		}
	case "text-delta":
		if text, ok := ev["text"].(string); ok {
			p.text.WriteString(text)
		}
	case "tool-input-start":
		id := toolEventID(ev)
		if id == "" {
			return
		}
		if _, ok := p.byID[id]; !ok {
			call := &pendingCall{id: id, name: toolEventName(ev)}
			p.byID[id] = call
			p.calls = append(p.calls, call)
		}
	case "tool-input-delta":
		id := toolEventID(ev)
		call, ok := p.byID[id]
		if !ok || id == "" {
			return
		}
		if delta, ok := ev["delta"].(string); ok {
			call.jsonBuf.WriteString(delta)
		}
	case "tool-input-end", "tool-call":
		id := toolEventID(ev)
		if id == "" {
			return
		}
		call, ok := p.byID[id]
		if !ok {
			// A tool-call event for a call with no
			// tool-input-start (the fallback shape): create
			// it now, like pi does.
			call = &pendingCall{id: id, name: toolEventName(ev)}
			p.byID[id] = call
			p.calls = append(p.calls, call)
		}
		// A full input object on the event wins over the
		// accumulated deltas (pi prefers event.input ?? args).
		if input, ok := eventObject(ev, "input", "args"); ok {
			call.input = input
			call.complete = true
		} else if acc := call.jsonBuf.String(); acc != "" {
			var obj map[string]any
			if err := json.Unmarshal([]byte(acc), &obj); err == nil {
				call.input = obj
				call.complete = true
			}
		}
		call.ended = true
		// A doubled end event (tool-input-end followed by the
		// redundant tool-call event) re-parses the same input
		// onto the same call: idempotent, so no dedupe set is
		// needed here — phase 3's onToolCall delivery tracks
		// delivered ids itself.
	case "finish-step", "finish":
		p.sawTerminal = true
		if usage, ok := ev["usage"].(map[string]any); ok {
			p.promptTokens, p.completionTokens = parseUsage(usage)
		} else if usage, ok := ev["totalUsage"].(map[string]any); ok {
			p.promptTokens, p.completionTokens = parseUsage(usage)
		}
		p.finishReason = mapFinishReason(ev)
		// A finish reason of "stop" with tool calls emitted is
		// still tool use: some OSS models report "stop" even
		// when they made calls (pi mirrors cliproxy here).
		if p.finishReason == "stop" && p.hasCalls() {
			p.finishReason = "tool_calls"
		}
	case "error":
		if msg, ok := ev["message"].(string); ok && msg != "" {
			p.err = fmt.Errorf("%s", msg)
		} else if errVal, ok := ev["error"]; ok && errVal != nil {
			p.err = fmt.Errorf("%v", errVal)
		} else {
			p.err = fmt.Errorf("Command Code stream error")
		}
	default:
		// start, start-step, reasoning-start/end,
		// text-start/end and unknown events carry no reply
		// content: ignored.
	}
}

// toolEventID resolves a tool event's call id: "id" on the
// per-delta events, "toolCallId" on the final tool-call event.
func toolEventID(ev map[string]any) string {
	if id, ok := ev["id"].(string); ok && id != "" {
		return id
	}
	if id, ok := ev["toolCallId"].(string); ok {
		return id
	}
	return ""
}

// toolEventName resolves a tool event's tool name ("toolName" or
// "name"), "" when the event carries none.
func toolEventName(ev map[string]any) string {
	if name, ok := ev["toolName"].(string); ok && name != "" {
		return name
	}
	if name, ok := ev["name"].(string); ok {
		return name
	}
	return ""
}

// eventObject returns the first of the named fields that holds a
// JSON object.
func eventObject(ev map[string]any, keys ...string) (map[string]any, bool) {
	for _, k := range keys {
		if obj, ok := ev[k].(map[string]any); ok {
			return obj, true
		}
	}
	return nil, false
}

// parseUsage reads a finish-step usage object: inputTokens is the
// TOTAL input (cached + uncached, Vercel AI SDK convention).
// Response.PromptTokens takes that total, like the OpenAI client's
// prompt_tokens; pi's disjoint Usage.input (total - cacheRead) is
// not needed here. Cache-read fallbacks: cachedInputTokens,
// inputTokenDetails.cacheReadTokens, raw.prompt_cache_hit_tokens.
// Output is outputTokens ?? output_tokens.
func parseUsage(usage map[string]any) (prompt, completion int) {
	total := intField(usage, "inputTokens", "input_tokens")
	prompt = total
	if prompt < 0 {
		prompt = 0
	}
	completion = intField(usage, "outputTokens", "output_tokens")
	return prompt, completion
}

// intField returns the first of the named fields that holds a
// JSON number, else 0.
func intField(obj map[string]any, keys ...string) int {
	if v, ok := intFieldOK(obj, keys...); ok {
		return v
	}
	return 0
}

// intFieldOK is intField reporting whether a field was present.
func intFieldOK(obj map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		if v, ok := obj[k].(float64); ok {
			return int(v), true
		}
	}
	return 0, false
}

// mapFinishReason maps the gateway's finishReason to the
// vocabulary the agent loop uses ("stop", "length",
// "tool_calls"): "tool-calls", "tool_calls" and "tool_use" all
// mean tool calls. "" stays "" (the caller treats it as stop).
func mapFinishReason(ev map[string]any) string {
	reason, _ := ev["finishReason"].(string)
	if reason == "" {
		reason, _ = ev["rawFinishReason"].(string)
	}
	switch reason {
	case "tool-calls", "tool_calls", "tool_use":
		return "tool_calls"
	case "length":
		return "length"
	case "stop":
		return "stop"
	default:
		return reason
	}
}

// hasCalls reports whether any tool call was seen (ended or not).
func (p *ndjsonParser) hasCalls() bool {
	return len(p.calls) > 0
}

// response builds the completed turn from the parsed stream: the
// text, the reasoning, the finished tool calls (valid, closed
// JSON) and the unfinished ones — which were NOT executed and
// must be reissued, never invented. A stream that ended without
// a terminal event is an error, not a partial success (pi throws
// "Command Code stream ended before a terminal event").
func (p *ndjsonParser) response() (openai.Response, error) {
	if p.err != nil {
		return openai.Response{}, p.err
	}
	if !p.sawTerminal {
		return openai.Response{}, fmt.Errorf("Command Code stream ended before a terminal event")
	}
	resp := openai.Response{
		Text:             p.text.String(),
		FinishReason:     p.finishReason,
		PromptTokens:     p.promptTokens,
		CompletionTokens: p.completionTokens,
		ReasoningContent: p.reasoning.String(),
	}
	if resp.FinishReason == "" {
		resp.FinishReason = "stop"
	}
	for _, call := range p.calls {
		args, _ := json.Marshal(call.input)
		if call.input == nil {
			args = []byte("{}")
		}
		toolCall := openai.ToolCall{
			ID:   call.id,
			Type: "function",
			Function: openai.FunctionCall{
				Name:      call.name,
				Arguments: string(args),
			},
		}
		if call.ended && call.complete {
			resp.ToolCalls = append(resp.ToolCalls, toolCall)
		} else {
			// The stream ended with this call's arguments
			// not valid, complete JSON: never executed, and
			// the loop ends the turn naming it instead of
			// retrying or inventing arguments.
			resp.IncompleteToolCalls = append(resp.IncompleteToolCalls, toolCall)
		}
	}
	return resp, nil
}

// parseNDJSONLine decodes one NDJSON line into an event object.
// A malformed line is an error naming its line number, like pi's
// parseJsonLine.
func parseNDJSONLine(line string, lineNumber int) (map[string]any, error) {
	var ev map[string]any
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		preview := line
		if len(preview) > 240 {
			preview = preview[:240] + "..."
		}
		return nil, fmt.Errorf("Malformed Command Code NDJSON at line %d: %s (%v)", lineNumber, preview, err)
	}
	return ev, nil
}
