// Reasoning passthrough, mirroring opencode's
// packages/ai/src/protocols/openai-chat.ts.
//
// A reasoning model streams its thinking in the delta alongside
// the reply text, in one of two shapes:
//
//   - Scalar text: reasoning_content (DeepSeek, OpenRouter),
//     reasoning or reasoning_text (other OpenAI-compatible
//     servers). The text is concatenated across chunks and
//     replayed on the assistant message of the next request
//     under the same field the server used.
//   - Structured entries: reasoning_details. OpenRouter's
//     reasoning.* entries must be replayed unmodified (index
//     included); Kimi's bare summary / encrypted entries arrive
//     keyed by a stream-only index, merge by that index, and
//     replay without it. Anything else is dropped at the
//     boundary.
//
// The accumulator below keeps the replay state of one stream.
// Reasoning is only ever replayed when the server sent it: the
// client never invents thinking text.
package openai

import (
	"encoding/json"
	"fmt"
)

// reasoningAccumulator merges the reasoning deltas of one stream
// into the replay state the next request carries.
type reasoningAccumulator struct {
	// field is the wire field the scalar text arrived under
	// ("reasoning_content" by default).
	field string
	// text is the concatenated scalar reasoning text.
	text string
	// opaque is the latest reasoning_opaque value (GitHub
	// Copilot's replay state; interleaved reasoning sends a
	// new one before each tool call, and like the Copilot VS
	// Code client the latest one is replayed with the
	// concatenated text).
	opaque string
	// details are the structured entries, ready to replay.
	details []json.RawMessage
	// kimiByIndex maps "summary:0" / "encrypted:0" to the
	// position in details, so Kimi deltas for one index merge
	// instead of appending.
	kimiByIndex map[string]int
}

func newReasoningAccumulator() *reasoningAccumulator {
	return &reasoningAccumulator{kimiByIndex: map[string]int{}}
}

// addDelta merges one streamed delta into the accumulator and
// returns the number of reasoning text characters it carried
// (0 when the delta carried no reasoning) and the scalar text
// it added ("" when none): the live-reasoning callback in the
// client reports exactly that text as it arrives, so the TUI
// can show the thinking while it streams instead of only at
// the end of the round.
func (r *reasoningAccumulator) addDelta(d streamDelta) (int, string) {
	n := 0
	added := ""
	// Scalar text: the first non-empty field wins per chunk,
	// in opencode's priority order; the field it arrived under
	// is remembered for the replay.
	for _, f := range []struct {
		name string
		val  *string
	}{
		{"reasoning_content", d.ReasoningContent},
		{"reasoning", d.Reasoning},
		{"reasoning_text", d.ReasoningText},
	} {
		if f.val != nil && *f.val != "" {
			if r.field == "" {
				r.field = f.name
			}
			r.text += *f.val
			n += len(*f.val)
			added = *f.val
			break
		}
	}
	if d.ReasoningOpaque != nil && *d.ReasoningOpaque != "" {
		r.opaque = *d.ReasoningOpaque
	}
	if len(d.ReasoningDetails) > 0 {
		r.addDetails(d.ReasoningDetails)
	}
	return n, added
}

// addDetails merges one reasoning_details array from a delta.
func (r *reasoningAccumulator) addDetails(raw json.RawMessage) {
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) == 0 {
		return
	}
	for _, entry := range entries {
		var probe struct {
			Type      string `json:"type"`
			Index     *int   `json:"index"`
			Summary   string `json:"summary"`
			Encrypted string `json:"encrypted"`
		}
		if json.Unmarshal(entry, &probe) != nil {
			// An entry that does not even decode as an object
			// is kept verbatim: the provider sent it, and the
			// replay rule for unknown shapes is to pass them
			// through.
			r.details = append(r.details, entry)
			continue
		}
		if (probe.Type == "summary" || probe.Type == "encrypted") && probe.Index != nil {
			// Kimi: merge the deltas of one index, replay
			// without it.
			key := fmt.Sprintf("%s:%d", probe.Type, *probe.Index)
			textField := "summary"
			text := probe.Summary
			if probe.Type == "encrypted" {
				textField = "encrypted"
				text = probe.Encrypted
			}
			if pos, ok := r.kimiByIndex[key]; ok {
				r.details[pos] = appendReasoningText(r.details[pos], textField, text)
				continue
			}
			r.kimiByIndex[key] = len(r.details)
			r.details = append(r.details, stripReasoningIndex(entry))
			continue
		}
		// OpenRouter entries (reasoning.text, reasoning.summary,
		// reasoning.encrypted, …) replay unmodified.
		r.details = append(r.details, entry)
	}
}

// stripReasoningIndex removes the stream-only "index" from a
// Kimi summary/encrypted entry before it is stored for replay
// (Kimi rejects it on requests).
func stripReasoningIndex(entry json.RawMessage) json.RawMessage {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(entry, &obj); err != nil {
		return entry
	}
	delete(obj, "index")
	out, err := json.Marshal(obj)
	if err != nil {
		return entry
	}
	return out
}

// appendReasoningText concatenates text onto the named field of a
// stored reasoning entry (Kimi summary/encrypted merging).
func appendReasoningText(entry json.RawMessage, field, text string) json.RawMessage {
	var obj map[string]any
	if err := json.Unmarshal(entry, &obj); err != nil {
		return entry
	}
	cur, _ := obj[field].(string)
	obj[field] = cur + text
	out, err := json.Marshal(obj)
	if err != nil {
		return entry
	}
	return out
}
