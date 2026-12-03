package commandcode

import (
	"encoding/json"
	"strings"
	"testing"
)

func feedParser(t *testing.T, p *ndjsonParser, lines []string) {
	t.Helper()
	for i, line := range lines {
		ev, err := parseNDJSONLine(line, i+1)
		if err != nil {
			t.Fatalf("parse line %d: %v", i+1, err)
		}
		p.handleEvent(ev)
	}
}

func TestParserTextAndReasoning(t *testing.T) {
	p := &ndjsonParser{}
	feedParser(t, p, []string{
		`{"type":"start"}`,
		`{"type":"start-step"}`,
		`{"type":"reasoning-start","id":"reasoning-0"}`,
		`{"type":"reasoning-delta","id":"reasoning-0","text":"Let me "}`,
		`{"type":"reasoning-delta","id":"reasoning-0","text":"think…"}`,
		`{"type":"reasoning-end","id":"reasoning-0"}`,
		`{"type":"text-start","id":"txt-0"}`,
		`{"type":"text-delta","id":"txt-0","text":"Here"}`,
		`{"type":"text-delta","id":"txt-0","text":"'s the answer"}`,
		`{"type":"text-end","id":"txt-0"}`,
		`{"type":"finish-step","finishReason":"stop","usage":{"inputTokens":5418,"outputTokens":32,"totalTokens":5450,"cachedInputTokens":5376}}`,
	})
	resp, err := p.response()
	if err != nil {
		t.Fatalf("response: %v", err)
	}
	if resp.Text != "Here's the answer" {
		t.Fatalf("text = %q", resp.Text)
	}
	if resp.ReasoningContent != "Let me think…" {
		t.Fatalf("reasoning = %q", resp.ReasoningContent)
	}
	if resp.FinishReason != "stop" {
		t.Fatalf("finish = %q, want stop", resp.FinishReason)
	}
	if resp.PromptTokens != 5418 || resp.CompletionTokens != 32 {
		t.Fatalf("usage = %d/%d, want 5418/32", resp.PromptTokens, resp.CompletionTokens)
	}
}

func TestParserToolCallFromDeltas(t *testing.T) {
	p := &ndjsonParser{}
	feedParser(t, p, []string{
		`{"type":"tool-input-start","id":"call_00","toolName":"get_weather"}`,
		`{"type":"tool-input-delta","id":"call_00","delta":"{\""}`,
		`{"type":"tool-input-delta","id":"call_00","delta":"location\":\"Paris\"}"}`,
		`{"type":"tool-input-end","id":"call_00"}`,
		`{"type":"tool-call","toolCallId":"call_00","toolName":"get_weather","input":{"location":"Paris"}}`,
		`{"type":"finish-step","finishReason":"tool-calls","usage":{"inputTokens":10,"outputTokens":5}}`,
	})
	resp, err := p.response()
	if err != nil {
		t.Fatalf("response: %v", err)
	}
	if resp.FinishReason != "tool_calls" {
		t.Fatalf("finish = %q, want tool_calls", resp.FinishReason)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(resp.ToolCalls))
	}
	call := resp.ToolCalls[0]
	if call.ID != "call_00" || call.Function.Name != "get_weather" {
		t.Fatalf("call = %+v", call)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil || args["location"] != "Paris" {
		t.Fatalf("arguments = %q", call.Function.Arguments)
	}
	if len(resp.IncompleteToolCalls) != 0 {
		t.Fatalf("incomplete = %d, want 0", len(resp.IncompleteToolCalls))
	}
}

func TestParserToolCallFallbackEvent(t *testing.T) {
	// A tool-call event with no tool-input-start (the fallback
	// shape): the call is created from the event, with its full
	// input object.
	p := &ndjsonParser{}
	feedParser(t, p, []string{
		`{"type":"tool-call","toolCallId":"call_9","toolName":"read","input":{"path":"x.go"}}`,
		`{"type":"finish-step","finishReason":"stop","usage":{}}`,
	})
	resp, err := p.response()
	if err != nil {
		t.Fatalf("response: %v", err)
	}
	// "stop" with tool calls emitted is still tool use.
	if resp.FinishReason != "tool_calls" {
		t.Fatalf("finish = %q, want tool_calls (stop + calls)", resp.FinishReason)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "read" {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
}

func TestParserIncompleteToolCall(t *testing.T) {
	// The stream ends with the arguments half-built: the call
	// lands in IncompleteToolCalls and is never executed.
	p := &ndjsonParser{}
	feedParser(t, p, []string{
		`{"type":"tool-input-start","id":"call_1","toolName":"shell"}`,
		`{"type":"tool-input-delta","id":"call_1","delta":"{\"command\":\"ls"}`,
		`{"type":"finish-step","finishReason":"length","usage":{}}`,
	})
	resp, err := p.response()
	if err != nil {
		t.Fatalf("response: %v", err)
	}
	if resp.FinishReason != "length" {
		t.Fatalf("finish = %q, want length", resp.FinishReason)
	}
	if len(resp.ToolCalls) != 0 {
		t.Fatalf("tool calls = %d, want 0 (incomplete)", len(resp.ToolCalls))
	}
	if len(resp.IncompleteToolCalls) != 1 || resp.IncompleteToolCalls[0].ID != "call_1" {
		t.Fatalf("incomplete = %+v, want the cut call", resp.IncompleteToolCalls)
	}
}

func TestParserNoTerminalEvent(t *testing.T) {
	p := &ndjsonParser{}
	feedParser(t, p, []string{
		`{"type":"text-start","id":"txt-0"}`,
		`{"type":"text-delta","id":"txt-0","text":"half a reply"}`,
	})
	if _, err := p.response(); err == nil || !strings.Contains(err.Error(), "before a terminal event") {
		t.Fatalf("response err = %v, want the no-terminal-event error", err)
	}
}

func TestParserErrorEvent(t *testing.T) {
	p := &ndjsonParser{}
	feedParser(t, p, []string{
		`{"type":"error","message":"model overloaded"}`,
	})
	if _, err := p.response(); err == nil || err.Error() != "model overloaded" {
		t.Fatalf("response err = %v, want the gateway message", err)
	}
	// The error object shape ({"error": ...}) also works.
	p2 := &ndjsonParser{}
	feedParser(t, p2, []string{
		`{"type":"error","error":"boom"}`,
	})
	if _, err := p2.response(); err == nil || err.Error() != "boom" {
		t.Fatalf("response err = %v, want boom", err)
	}
}

func TestParserUsageFallbacks(t *testing.T) {
	// cachedInputTokens missing: inputTokenDetails.cacheReadTokens,
	// then raw.prompt_cache_hit_tokens. Output falls back to
	// output_tokens.
	p := &ndjsonParser{}
	feedParser(t, p, []string{
		`{"type":"finish-step","finishReason":"stop","usage":{"input_tokens":100,"output_tokens":7,"inputTokenDetails":{"cacheReadTokens":40}}}`,
	})
	resp, err := p.response()
	if err != nil {
		t.Fatalf("response: %v", err)
	}
	if resp.PromptTokens != 100 || resp.CompletionTokens != 7 {
		t.Fatalf("usage = %d/%d, want 100/7", resp.PromptTokens, resp.CompletionTokens)
	}
}

func TestParserFinishVariants(t *testing.T) {
	for _, reason := range []string{"tool_calls", "tool_use"} {
		p := &ndjsonParser{}
		feedParser(t, p, []string{
			`{"type":"finish","finishReason":"` + reason + `","totalUsage":{"inputTokens":1,"outputTokens":1}}`,
		})
		resp, err := p.response()
		if err != nil {
			t.Fatalf("response: %v", err)
		}
		if resp.FinishReason != "tool_calls" {
			t.Fatalf("finish %q mapped to %q, want tool_calls", reason, resp.FinishReason)
		}
	}
}

func TestParseNDJSONLineMalformed(t *testing.T) {
	if _, err := parseNDJSONLine(`{not json`, 3); err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("err = %v, want a malformed-line error naming line 3", err)
	}
}
