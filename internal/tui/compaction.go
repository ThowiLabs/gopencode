// Compaction: shrinking a session's context into a summary
// checkpoint, ported from opencode's packages/core/src/session/
// compaction.ts (+ runner/llm.ts for the output-limit
// continuation) and adapted to gopencode's loop.
//
// Opencode compacts in three situations, and gopencode does the
// same three:
//
//   - Automatic, by threshold: before a round whose request is
//     near the context window, the older history is summarized
//     into a checkpoint and the request goes out with the
//     checkpoint + the recent tail instead.
//   - Manual, with /compact: the same mechanism on demand.
//   - On overflow: when the provider rejects a request as too
//     long for the window, the conversation is compacted once
//     and the request retried; a second overflow ends the turn.
//
// The checkpoint is a transcript message (Role "compaction"):
// its Body is the one-line notice the transcript shows, its
// Detail carries the full summary. agentHistory maps it back to
// a user message carrying opencode's <conversation-checkpoint>
// wrapper, so the model resumes with the condensed context — and
// because it is an ordinary transcript message, the SQLite store
// (persist.go) saves and reloads it like any other message.
//
// Token sizes are estimates: the stream usage gopencode gets
// carries no prompt-token count, so history is sized at roughly
// 4 characters per token (estimateTokensForMessages). The
// thresholds are therefore approximate by design — opencode
// keeps a 15% reserve for exactly this kind of estimation error.
package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- thresholds ------------------------------------------------------------

// defaultCompactionThresholdTokens is the estimated input size at
// which automatic compaction runs: opencode's UNKNOWN_WINDOW
// (200_000 tokens, the window assumed when the model's is
// unknown) minus its RESERVE_SHARE (15% kept free for the reply
// and the summary itself) — 170_000 tokens.
const defaultCompactionThresholdTokens = 170_000

// defaultCompactionKeepTokens is the recent context kept beside
// the checkpoint: opencode's `keep` default, 15_000 tokens. The
// current exchange is always kept on top of this (see
// splitCompactionHistory).
const defaultCompactionKeepTokens = 15_000

// compactionBudget scales the threshold/keep to a model's real
// context window (opencode's compaction.ts: the trigger reserves
// RESERVE_SHARE, 15% of the window, at least RESERVE_MIN, 16,000
// tokens, for the reply and the summary itself). A 16,000-token
// reserve cannot apply to a window smaller than that — below the
// window where the 15% share reaches 16,000 the reserve is just
// the share, floored at 1,024 tokens so a reply still fits. The
// keep is 12% of the window, floored at 512 tokens. With no
// known window (0) the configured defaults above apply — that
// path is only for direct callers and tests now: the TUI always
// resolves a real window first (provider.go ResolveWindow, 4,096
// default), so the loop never compacts against the 170k
// fallback.
//
// A detected llama.cpp server reserves 40% instead of 15%:
// reasoning tokens count against max_tokens there, and a local
// reasoning model can think for tens of thousands of tokens
// before any visible text — with only 15% of the window left
// for the reply, the thought alone eats the whole budget and
// the reply truncates at finish_reason "length" with nothing
// shown. Compacting earlier is the price of the model not
// being interrupted mid-task.
func compactionBudget(window int, llama bool) (threshold, keep int) {
	if window <= 0 {
		// No known window: the configured defaults (the
		// opencode-sized 170k/15k unless a test or the
		// Advanced settings changed them).
		return compactionThresholdTokens, compactionKeepTokens
	}
	reserve := window * 15 / 100
	if llama {
		reserve = window * 40 / 100
	}
	if reserve < 1024 {
		reserve = 1024
	}
	threshold = window - reserve
	keep = window * 12 / 100
	if keep > defaultCompactionKeepTokens {
		keep = defaultCompactionKeepTokens
	}
	if keep < 512 {
		keep = 512
	}
	if threshold < keep+256 {
		threshold = keep + 256
	}
	return threshold, keep
}

// compactionThresholdTokens / compactionKeepTokens are the live
// values: the defaults above, until SetCompactionThreshold /
// SetCompactionKeepTokens changes them (a settings screen can
// wire those setters later).
var compactionThresholdTokens = defaultCompactionThresholdTokens
var compactionKeepTokens = defaultCompactionKeepTokens

// SetCompactionThreshold changes the estimated input size at
// which automatic compaction runs. Values <= 0 are ignored.
func SetCompactionThreshold(tokens int) {
	if tokens > 0 {
		compactionThresholdTokens = tokens
	}
}

// SetCompactionKeepTokens changes how much recent context (in
// estimated tokens) is kept beside a checkpoint. Values <= 0 are
// ignored.
func SetCompactionKeepTokens(tokens int) {
	if tokens > 0 {
		compactionKeepTokens = tokens
	}
}

// --- token estimation ------------------------------------------------------

// charsPerToken is the rough token estimate: opencode's
// compaction works off real usage counts, which gopencode's
// stream usage does not carry, so history is sized at ~4
// characters per token. The reserve in the threshold absorbs
// the error.
const charsPerToken = 4

// imageTokensEstimate is the token budget allowed per attached
// image in estimateTokensForMessages (see there for why).
const imageTokensEstimate = 3000

// estimateTokens sizes s at roughly one token per 4 characters.
func estimateTokens(s string) int {
	return len(s)/charsPerToken + 1
}

// estimateTokensForMessages sizes a request's messages: content,
// tool calls (name + arguments) and replayed reasoning, plus a
// small per-message overhead for the role and framing.
func estimateTokensForMessages(msgs []openai.Message) int {
	total := 0
	for _, m := range msgs {
		total += estimateTokens(m.Content) + 4
		for _, p := range m.Parts {
			if p.Type == "text" {
				total += estimateTokens(p.Text)
			}
			if p.Type == "image_url" {
				// Opencode does no local image-token estimate
				// (usage comes from the provider); the loop
				// still needs a number for its compaction and
				// overflow budgets, so an attached image counts
				// a conservative 3000 tokens — roughly OpenAI's
				// detail:high cost (85 + 170 per 512px tile)
				// for an image up to 2000px on a side. Other
				// providers count differently; the provider's
				// own usage, when reported, is what the strip
				// shows.
				total += imageTokensEstimate
			}
		}
		for _, tc := range m.ToolCalls {
			total += estimateTokens(tc.Function.Name + tc.Function.Arguments)
		}
		total += estimateTokens(m.ReasoningContent)
		if m.ToolCallID != "" {
			total += 4
		}
	}
	return total
}

// renderMessagesForCount flattens messages to the text an
// exact server tokenizer should count: content, text parts,
// tool-call names and arguments, replayed reasoning. Images
// cannot be tokenized as text; they are counted separately by
// the caller at imageTokensEstimate each.
func renderMessagesForCount(msgs []openai.Message) (string, int) {
	var b strings.Builder
	images := 0
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteByte('\n')
		for _, p := range m.Parts {
			if p.Type == "text" {
				b.WriteString(p.Text)
				b.WriteByte('\n')
			}
			if p.Type == "image_url" {
				images++
			}
		}
		for _, tc := range m.ToolCalls {
			b.WriteString(tc.Function.Name)
			b.WriteString(tc.Function.Arguments)
			b.WriteByte('\n')
		}
		b.WriteString(m.ReasoningContent)
		b.WriteByte('\n')
	}
	return b.String(), images
}

// --- checkpoint ------------------------------------------------------------

// checkpointPrefix opens opencode's <conversation-checkpoint>
// wrapper: the checkpoint travels as a user message, so the
// model sees the summary as conversation, not as instructions.
const checkpointPrefix = "<conversation-checkpoint>"

// checkpointMessageContent wraps a summary in opencode's
// checkpoint shape (compaction.ts: the checkpoint message
// carries <summary> and the recent context follows as real
// messages, so no <recent-context> block is needed here).
func checkpointMessageContent(summary string) string {
	return checkpointPrefix + "\n<summary>\n" + summary + "\n</summary>\n</conversation-checkpoint>"
}

// isCheckpointMessage reports whether m is a checkpoint user
// message (a previous compaction's summary).
func isCheckpointMessage(m openai.Message) bool {
	return m.Role == "user" && strings.HasPrefix(m.Content, checkpointPrefix)
}

// checkpointSummary extracts the summary from a checkpoint user
// message's content, or "" when it is not one.
func checkpointSummary(content string) string {
	if !strings.HasPrefix(content, checkpointPrefix) {
		return ""
	}
	start := strings.Index(content, "<summary>")
	end := strings.Index(content, "</summary>")
	if start < 0 || end < 0 || end <= start {
		return ""
	}
	return strings.TrimSpace(content[start+len("<summary>") : end])
}

// --- summary prompt --------------------------------------------------------

// compactionSummarySystemPrompt is the system prompt of the
// summary request: it asks for a summary only, no tools, no
// continuation of the task.
const compactionSummarySystemPrompt = "You are a summarization assistant. Summarize the conversation so another agent can resume the work exactly where it left off."

// compactionSummaryTemplate is opencode's SUMMARY_TEMPLATE
// (compaction.ts), verbatim: the sections the summary must use.
const compactionSummaryTemplate = `You MUST use this format for your response (you may omit sections that aren't applicable). Do not include the <template> tags in your response.
<template>
## Objective
- [one or two brief sentences describing what the user is trying to accomplish]

## Requirements
- [constraints, preferences, requirements, and scope boundaries stated by the user, or "(none)"]

## Decisions
- [decisions already made and why, or "(none)"]

## Work State
Break the objective into smaller goals and report which are completed, which are being worked on, and which are blocked.
### Completed
- [goals that have been completed; otherwise "(none)"]

### Active
- [goals currently being worked on; otherwise "(none)"]

### Blocked
- [anything blocking progress, and why; otherwise "(none)"]

## Next Move
1. [ordered list of next actions, or "(none)"]

## Relevant Files
List the files and directories, other than the current working directory, that another agent would need to open to continue this work. Include at most 15, most important first. Do not list every file that was read or changed. Include paths outside the current working directory when relevant. If none, write "(none)".
- ` + "`[file or directory path]`" + `: [brief reason it matters]

## Important Context
- [facts the next agent cannot continue without and cannot easily find on its own; or "(none)"]
</template>`

// compactionSummaryRules is opencode's SUMMARY_RULES
// (compaction.ts), verbatim.
const compactionSummaryRules = `Rules:
- Keep each section concise. Use terse, single-line bullets, not prose paragraphs or nested lists.
- Prefer short references over detailed restatement. It is fine to leave out information the next agent can recover from the code or the files listed above.
- Preserve exact file paths, symbols, commands, error strings, URLs, and identifiers.
- Carry forward only user questions or requests that remain unanswered or require further action. Do not repeat ones that newer history has answered or resolved. Preserve exact wording when carrying one forward.
- Preserve consequential workflow state, including whether changes are uncommitted, committed, pushed, under review, or merged.
- Do not mention the summary process or that context was compacted.`

// buildSummaryPrompt is opencode's buildPrompt (compaction.ts),
// adapted: no subagent/background-job wrappers (gopencode has
// neither yet), no legacy-template rewrite. update=true rewrites
// an existing checkpoint from the newer history instead of
// summarizing from scratch.
func buildSummaryPrompt(update bool) string {
	shared := []string{
		"Summarize only what the user and the assistant said and did. Leave out instructions and setup the assistant was given rather than told by the user: repository conventions, instruction files such as AGENTS.md, and environment details like the session ID. The next agent receives current versions of all of these separately.",
		compactionSummaryTemplate,
		compactionSummaryRules,
		"Do not continue the task or call tools.",
		"Return only the structured summary in the requested format. Do not include a preamble, explanation, or other commentary.",
	}
	if !update {
		return strings.Join(append([]string{
			"You MUST summarize the conversation above into a structured summary that will be given to another agent to resume the work.",
		}, shared...), "\n\n")
	}
	return strings.Join(append([]string{
		"Update the existing checkpoint in the conversation above into one consolidated summary.",
		"Newer history always takes precedence over the existing checkpoint. Preserve previous information unless newer history clearly contradicts, supersedes, resolves, or makes it stale. If something is no longer relevant to continuing the work, you may remove it.",
		"Incorporate newer requirements, decisions, progress, and context. Reconcile Work State and Next Move: move completed work out of Active, remove resolved blockers and answered questions, and preserve unresolved or pending work.",
		"Return only the updated Markdown sections. Do not reproduce the `<conversation-checkpoint>`, `<summary>`, or `<recent-context>` wrapper tags from the previous checkpoint.",
	}, shared...), "\n\n")
}

// --- splitting -------------------------------------------------------------

// splitCompactionHistory returns the index where the kept suffix
// of history starts: everything before it is summarized, everything
// from it on stays. The suffix always starts at the last real user
// message — the current exchange (that message and everything
// after it: the partial reply, the tool calls of this round) is
// never compacted away — and walks further back while the older
// messages fit in keepTokens. It returns 0 when there is nothing
// to compact: no real user message yet, or nothing older than the
// current exchange.
func splitCompactionHistory(history []openai.Message, keepTokens int) int {
	lastUser := -1
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" && !isCheckpointMessage(history[i]) {
			lastUser = i
			break
		}
	}
	if lastUser < 0 {
		return 0
	}
	keepFrom := lastUser
	tokens := estimateTokensForMessages(history[keepFrom:])
	for i := keepFrom - 1; i >= 0; i-- {
		t := estimateTokensForMessages(history[i : i+1])
		if tokens+t > keepTokens {
			break
		}
		tokens += t
		keepFrom = i
	}
	return keepFrom
}

// summaryClipChars bounds one tool message in the summary
// transcript: opencode's TRANSCRIPT_CLIP (2_000 characters, from
// the start and end). Tool outputs are the bulk of a long
// history, so clipping them is what makes the summary request
// fit; the real history is never clipped, only the copy the
// summarizer reads.
const summaryClipChars = 2000

// clipTextMiddle clips s to at most max characters, keeping the
// head and tail (what the call was and how it ended) with a note
// of how much was cut.
func clipTextMiddle(s string, max int) string {
	if len(s) <= max {
		return s
	}
	half := max / 2
	return s[:half] + "\n…[clipped " + fmt.Sprint(len(s)-max) + " characters]…\n" + s[len(s)-half:]
}

// --- progressive transcript levels -----------------------------------------
//
// shrinkLevels are opencode's progressive transcript levels
// (compaction.ts): when a request is still too long after
// compacting, each level drops more of the old tool traffic so
// the request fits. "Old" is everything before the last real
// user message — the current exchange is never touched by the
// levels (the last-resort single-message clip in agent.go is
// what handles a giant tool result inside it).
//
//   - Level 1: old tool outputs clipped to TRANSCRIPT_CLIP
//     (2,000 chars, head + tail).
//   - Level 2: old tool outputs removed (a marker stays) and
//     old tool-call arguments clipped.
//   - Level 3: only user text survives (clipped); old assistant
//     text is clipped and its tool calls dropped, old tool
//     messages dropped.
//
// Levels are replacements, not cumulative: level 2 supersedes
// level 1 for the same messages, level 3 supersedes both.
const maxShrinkLevel = 3

// shrinkHistoryLevel returns a copy of msgs with one progressive
// level applied to the history after sysLen. Level 0 returns the
// messages unchanged.
func shrinkHistoryLevel(msgs []openai.Message, sysLen, level int) []openai.Message {
	if level <= 0 || len(msgs) <= sysLen {
		return msgs
	}
	lastUser := -1
	for i := len(msgs) - 1; i >= sysLen; i-- {
		if msgs[i].Role == "user" && !isCheckpointMessage(msgs[i]) {
			lastUser = i
			break
		}
	}
	if lastUser < 0 {
		return msgs
	}
	out := make([]openai.Message, len(msgs))
	copy(out, msgs)
	for i := sysLen; i < lastUser; i++ {
		switch level {
		case 1:
			if out[i].Role == "tool" {
				out[i].Content = clipTextMiddle(out[i].Content, summaryClipChars)
			}
		case 2:
			if out[i].Role == "tool" {
				out[i].Content = "[tool output omitted to fit the context window]"
			}
			if out[i].Role == "assistant" && len(out[i].ToolCalls) > 0 {
				// Deep-copy the calls: out shares the slice
				// backing array with the caller's messages.
				calls := make([]openai.ToolCall, len(out[i].ToolCalls))
				copy(calls, out[i].ToolCalls)
				out[i].ToolCalls = calls
				for j := range calls {
					calls[j].Function.Arguments = clipTextMiddle(calls[j].Function.Arguments, 200)
				}
			}
		default: // level 3
			if out[i].Role == "tool" {
				// Dropped below: a tool message without its
				// call is invalid, so the whole row goes.
				out[i].Content = ""
				out[i].ToolCallID = ""
			}
			if out[i].Role == "assistant" {
				out[i].Content = clipTextMiddle(out[i].Content, 200)
				out[i].ToolCalls = nil
			}
			if out[i].Role == "user" {
				out[i].Content = clipTextMiddle(out[i].Content, summaryClipChars)
			}
		}
	}
	if level < 3 {
		return out
	}
	// Level 3 drops the emptied tool rows (their calls were
	// dropped with the assistant messages above) — and the
	// assistant messages the level emptied with them. An
	// assistant that only made tool calls, with no text, comes
	// out of the level with neither content nor tool_calls,
	// and llama.cpp rejects the retried request with 400
	// "Assistant message must contain either 'content' or
	// 'tool_calls'!". The whole row goes, like its tool rows:
	// it carried no text, and its calls are gone.
	kept := out[:0]
	for _, m := range out {
		if m.Role == "tool" && m.ToolCallID == "" {
			continue
		}
		if m.Role == "assistant" && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 {
			continue
		}
		kept = append(kept, m)
	}
	return kept
}

// fitSummaryTranscript shrinks transcript (already tool-clipped)
// to the threshold: drop its oldest messages until it fits, and
// when a single message alone still exceeds the threshold, clip
// that message to fit instead of sending a summary request the
// provider will reject — a giant read or a long paste can be
// that one message.
func fitSummaryTranscript(transcript []openai.Message, threshold int) []openai.Message {
	for estimateTokensForMessages(transcript) > threshold && len(transcript) > 1 {
		transcript = transcript[1:]
	}
	if estimateTokensForMessages(transcript) > threshold && len(transcript) == 1 {
		budget := (threshold - 100) * charsPerToken
		if budget < 200 {
			budget = 200
		}
		transcript[0].Content = clipTextMiddle(transcript[0].Content, budget)
	}
	return transcript
}
func clipSummaryTranscript(msgs []openai.Message) []openai.Message {
	out := make([]openai.Message, len(msgs))
	for i, m := range msgs {
		out[i] = m
		if m.Role != "tool" || len(m.Content) <= summaryClipChars {
			continue
		}
		out[i].Content = clipTextMiddle(m.Content, summaryClipChars)
	}
	return out
}

// --- summarizing -----------------------------------------------------------

// compactHistory summarizes the droppable prefix of history into
// a checkpoint and returns the new history (checkpoint + kept
// tail), the summary text, and how many history messages were
// summarized. dropped == 0 (with a nil error) means there was
// nothing to compact: the whole history is the current exchange.
// It uses the package-global threshold/keep (unknown window).
func compactHistory(ctx context.Context, client module.ChatTransport, model string, history []openai.Message) (newHistory []openai.Message, summary string, dropped int, err error) {
	return compactHistoryWithBudget(ctx, client, model, history, compactionThresholdTokens, compactionKeepTokens, 0, false)
}

// maxSummaryChars caps a checkpoint summary: a summary the model
// rambles out (a small local model can write hundreds of lines)
// must not itself eat the window it was compacted to protect.
// The cap is applied after the summary arrives, so the checkpoint
// the next request carries stays small.
const maxSummaryChars = 6000

// capSummary truncates a summary to maxSummaryChars, keeping the
// head (the objective and decisions come first) and noting the cut.
func capSummary(summary string) string {
	if len(summary) <= maxSummaryChars {
		return summary
	}
	return strings.TrimSpace(summary[:maxSummaryChars]) + "\n…[summary clipped to fit the context window]"
}

// compactHistoryWithBudget is compactHistory with an explicit
// budget: threshold/keep from compactionBudget(window), and window
// (0 = unknown) for sizing the summary request itself.
func compactHistoryWithBudget(ctx context.Context, client module.ChatTransport, model string, history []openai.Message, threshold, keep, window int, llama bool) (newHistory []openai.Message, summary string, dropped int, err error) {
	dropped = splitCompactionHistory(history, keep)
	if dropped <= 0 {
		return history, "", 0, nil
	}
	transcript := fitSummaryTranscript(clipSummaryTranscript(history[:dropped]), threshold)
	update := len(transcript) > 0 && isCheckpointMessage(transcript[0])
	summary, err = summarizeHistory(ctx, client, model, transcript, update, window, llama)
	if err != nil {
		return nil, "", 0, err
	}
	if strings.TrimSpace(summary) == "" {
		return nil, "", 0, errors.New("compaction: the summary came back empty")
	}
	summary = capSummary(summary)
	newHistory = make([]openai.Message, 0, len(history)-dropped+1)
	newHistory = append(newHistory, openai.Message{Role: "user", Content: checkpointMessageContent(summary)})
	newHistory = append(newHistory, history[dropped:]...)
	return newHistory, summary, dropped, nil
}

// compactHistoryRange summarizes one slice of history —
// history[start:end] — into a checkpoint and returns the new
// history (the range replaced by the checkpoint), the summary
// text, and how many history messages were summarized. It is
// the range version of compactHistory, used by /rewind's
// "Summarize from here" / "Summarize up to here": those replace
// a middle slice of the conversation, not the prefix. dropped
// == 0 (with a nil error) means the range was empty. Like
// compactHistory, a transcript still over the threshold after
// clipping drops its oldest messages from the summary request —
// the range is still replaced wholesale, so the checkpoint may
// cover messages the summarizer never read.
func compactHistoryRange(ctx context.Context, client module.ChatTransport, model string, history []openai.Message, start, end int) (newHistory []openai.Message, summary string, dropped int, err error) {
	if start < 0 || end > len(history) || start >= end {
		return history, "", 0, nil
	}
	transcript := fitSummaryTranscript(clipSummaryTranscript(history[start:end]), compactionThresholdTokens)
	update := len(transcript) > 0 && isCheckpointMessage(transcript[0])
	summary, err = summarizeHistory(ctx, client, model, transcript, update, 0, false)
	if err != nil {
		return nil, "", 0, err
	}
	if strings.TrimSpace(summary) == "" {
		return nil, "", 0, errors.New("compaction: the summary came back empty")
	}
	summary = capSummary(summary)
	dropped = end - start
	newHistory = make([]openai.Message, 0, len(history)-dropped+1)
	newHistory = append(newHistory, history[:start]...)
	newHistory = append(newHistory, openai.Message{Role: "user", Content: checkpointMessageContent(summary)})
	newHistory = append(newHistory, history[end:]...)
	return newHistory, summary, dropped, nil
}

// summarizeHistory asks the model for the summary of transcript
// (the history to compact, already clipped): the transcript, then
// the summary prompt as the last user message. No tools are
// declared — a summary never calls any. The reply's max_tokens is
// fitted to the window when known (a terse structured summary
// needs at most ~1/8 of the window, at least 512 tokens, at most
// 4096); with no known window it keeps the turn's 32,000. A
// detected llama.cpp server gets half the window, at most
// 16,384: its reasoning tokens count against the same budget,
// and a summary request that truncates mid-thought returns
// empty and the compaction it was freeing room for fails.
func summarizeHistory(ctx context.Context, client module.ChatTransport, model string, transcript []openai.Message, update bool, window int, llama bool) (string, error) {
	// The summary request replays history, so it gets the same
	// repair as a turn request: orphan tool calls (a turn that
	// died mid-round) must not make the summary itself invalid
	// — that is how a poisoned session also bricked its own
	// compaction. Image parts never ride along: a summary does
	// not need them and their data URLs blow the payload past
	// what providers accept (413).
	transcript = repairToolCallHistory(stripSummaryImages(transcript))
	maxTokens := 32000
	if window > 0 {
		maxTokens = window / 8
		if maxTokens < 512 {
			maxTokens = 512
		}
		if maxTokens > 4096 {
			maxTokens = 4096
		}
		if llama {
			maxTokens = window / 2
			if maxTokens < 4096 {
				maxTokens = 4096
			}
			if maxTokens > 16384 {
				maxTokens = 16384
			}
		}
	}
	// A provider that rejects the summary payload as too large
	// (413 / context overflow) gets a smaller one: drop the
	// oldest half of the transcript and retry, down to a single
	// clipped message. A summary request must never fail for
	// size when a smaller one would do — the estimate that
	// sized it can run low, and the provider's payload limit is
	// not the context window the threshold was fitted to.
	for attempt := 0; ; attempt++ {
		msgs := make([]openai.Message, 0, len(transcript)+2)
		msgs = append(msgs, openai.Message{Role: "system", Content: compactionSummarySystemPrompt})
		msgs = append(msgs, transcript...)
		msgs = append(msgs, openai.Message{Role: "user", Content: buildSummaryPrompt(update)})
		var b strings.Builder
		resp, err := client.ChatCompletionStream(ctx, openai.ChatRequest{
			Model:         model,
			Messages:      msgs,
			MaxTokens:     maxTokens,
			StreamOptions: &openai.StreamOptions{IncludeUsage: true},
		}, func(text string) { b.WriteString(text) })
		if err != nil {
			if isOverflowError(err) && attempt < maxSummaryShrinkRetries {
				transcript = shrinkSummaryTranscript(transcript)
				continue
			}
			return "", fmt.Errorf("compaction: summary request failed: %w", err)
		}
		if text := strings.TrimSpace(resp.Text); text != "" {
			return text, nil
		}
		return strings.TrimSpace(b.String()), nil
	}
}

// maxSummaryShrinkRetries bounds the summary request's
// shrink-and-retry rounds after a 413/overflow rejection.
const maxSummaryShrinkRetries = 4

// shrinkSummaryTranscript halves a summary transcript after a
// too-large rejection: the oldest half goes (the recent tail is
// what the checkpoint most needs), a single remaining message
// is clipped hard, and the result is repaired again — dropping
// messages can orphan the tool calls/results that remain.
func shrinkSummaryTranscript(transcript []openai.Message) []openai.Message {
	if len(transcript) > 1 {
		transcript = transcript[len(transcript)/2:]
	} else if len(transcript) == 1 {
		transcript = []openai.Message{transcript[0]}
		transcript[0].Content = clipTextMiddle(transcript[0].Content, 2000)
		transcript[0].Parts = nil
	}
	return repairToolCallHistory(transcript)
}

// stripSummaryImages removes image parts from a summary
// transcript, leaving a text note where an image was: the
// summary model does not need the pixels, and a data URL can
// be megabytes of payload.
func stripSummaryImages(msgs []openai.Message) []openai.Message {
	out := make([]openai.Message, len(msgs))
	for i, m := range msgs {
		out[i] = m
		if len(m.Parts) == 0 {
			continue
		}
		var parts []openai.ContentPart
		for _, p := range m.Parts {
			if p.Type == "image_url" {
				parts = append(parts, openai.TextPart("[image attached]"))
				continue
			}
			parts = append(parts, p)
		}
		out[i].Parts = parts
	}
	return out
}

// --- overflow --------------------------------------------------------------

// isOverflowError reports whether err is a provider context
// overflow (openai.ClassOverflow: the request exceeds the model's
// context window).
func isOverflowError(err error) bool {
	var perr *openai.ProviderError
	return errors.As(err, &perr) && perr.Class == openai.ClassOverflow
}

// isBadToolCallJSONError reports whether err is a provider 500
// rejecting the model's freshly generated tool-call arguments as
// invalid JSON (llama.cpp: "Failed to parse tool call arguments
// as JSON: [json.exception.parse_error.101] ... control character
// U+000A (LF) must be escaped ..."). The request gopencode sent
// cannot be the cause: Go's json.Marshal always escapes control
// characters in strings, and the reasoning replay is built from
// parsed JSON, so a raw newline inside a string can only come
// from the model's own output, parsed server-side.
func isBadToolCallJSONError(err error) bool {
	var perr *openai.ProviderError
	if !errors.As(err, &perr) {
		return false
	}
	return perr.Status == 500 && strings.Contains(perr.Message, "Failed to parse tool call arguments as JSON")
}

// --- overflow recovery -----------------------------------------------------

// overflowShrinkSteps are opencode's SHRINK_STEPS
// (compaction.ts): each retry after a "too long" rejection
// targets a smaller share of the first rejected request's size.
var overflowShrinkSteps = []float64{0.85, 0.7, 0.5, 0.35}

// maxOverflowRecoveries is how many shrink-and-retry rounds a
// turn tolerates before giving up with a clear error.
const maxOverflowRecoveries = 4

// recoverFromOverflow shrinks messages (the history after sysLen)
// until the estimated request fits target tokens, or nothing more
// can be shrunk. It first compacts with keepStep (the keep scaled
// to the shrink step), then applies the progressive levels, then
// clips a single giant tool message if one alone still busts the
// target. It returns the new messages, the compaction summary
// ("" when nothing was compacted), how many messages compaction
// dropped, and whether anything changed at all. A compaction
// failure does not stop the levels: they can still shrink the
// request. When nothing changed, err carries the compaction
// failure when there was one.
func recoverFromOverflow(ctx context.Context, client module.ChatTransport, model string, messages []openai.Message, sysLen, window, threshold, keepStep, target int, llama bool) (newMessages []openai.Message, summary string, dropped int, changed bool, err error) {
	newMessages = messages
	if newHistory, s, d, cerr := compactHistoryWithBudget(ctx, client, model, messages[sysLen:], threshold, keepStep, window, llama); cerr == nil && d > 0 {
		summary, dropped = s, d
		newMessages = append(append([]openai.Message{}, messages[:sysLen]...), newHistory...)
		changed = true
	} else if cerr != nil {
		err = cerr
	}
	for level := 1; level <= maxShrinkLevel; level++ {
		if estimateTokensForMessages(newMessages) <= target {
			break
		}
		before := estimateTokensForMessages(newMessages)
		shrunk := shrinkHistoryLevel(newMessages, sysLen, level)
		if estimateTokensForMessages(shrunk) >= before {
			continue
		}
		newMessages = shrunk
		changed = true
	}
	if estimateTokensForMessages(newMessages) > target {
		if clipped := clipLargestToolMessage(newMessages, sysLen, target); clipped != nil {
			newMessages = clipped
			changed = true
		}
	}
	if !changed {
		return messages, "", 0, false, err
	}
	return newMessages, summary, dropped, true, nil
}

// clipLargestToolMessage clips the single largest tool message in
// msgs (anywhere, including the current exchange) so the estimated
// request fits target tokens, returning the clipped copy (or nil
// when nothing can be clipped). A request busted by one giant
// tool result — a 50 KiB read against an 8k window — can only be
// saved by cutting that result. A request busted by a user or
// system message instead is left alone: user text is never cut
// silently, and the caller reports it instead.
func clipLargestToolMessage(msgs []openai.Message, sysLen, target int) []openai.Message {
	biggest, biggestTokens := -1, 0
	for i := sysLen; i < len(msgs); i++ {
		if msgs[i].Role != "tool" {
			continue
		}
		if t := estimateTokensForMessages(msgs[i : i+1]); t > biggestTokens {
			biggest, biggestTokens = i, t
		}
	}
	if biggest < 0 {
		return nil
	}
	rest := estimateTokensForMessages(msgs) - biggestTokens
	room := target - rest
	if room <= 0 {
		// Even the rest alone busts the target: leave a stub
		// so the turn can still say what the call was.
		room = 200
	}
	// Tokens back to characters at the estimate's 4 chars/token,
	// keeping the head and tail of the output.
	chars := room * charsPerToken
	if chars < 200 {
		chars = 200
	}
	if len(msgs[biggest].Content) <= chars {
		return nil
	}
	out := make([]openai.Message, len(msgs))
	copy(out, msgs)
	out[biggest].Content = clipTextMiddle(msgs[biggest].Content, chars)
	return out
}

// --- transcript ------------------------------------------------------------

// historyMappedMessage reports whether a transcript message maps
// into the agent history: the same rules agentHistory applies
// (user and compaction always; assistant when it has text or
// tool calls; tool when it carries a call id). System, footer and
// empty assistant messages do not.
func historyMappedMessage(m Message) bool {
	switch m.Role {
	case "user", "compaction":
		return true
	case "assistant":
		return m.Body != "" || len(m.toolCalls) > 0
	case "tool":
		return m.toolCallID != ""
	default:
		return false
	}
}

// compactNotice is the transcript notice for a compaction: how
// many messages were summarized into the checkpoint.
func compactNotice(dropped int) string {
	if dropped == 1 {
		return "Context compacted: summarized 1 message into a checkpoint."
	}
	return fmt.Sprintf("Context compacted: summarized %d messages into a checkpoint.", dropped)
}

// applyCompactionToTranscript mirrors a history compaction in the
// session transcript: the first `dropped` mapped messages go and
// a checkpoint message (the summary in Detail, a one-line Body
// for display) takes their place at the front; the kept tail
// stays exactly as it was, rendering included. It returns false
// when the transcript no longer holds that many mapped messages
// (it changed since the compaction was computed), in which case
// nothing is changed. The reasoning replay table shifts past the
// dropped assistant messages, so the kept ones stay aligned.
func applyCompactionToTranscript(s *Session, summary string, dropped int) bool {
	if s == nil || dropped <= 0 || summary == "" {
		return false
	}
	// agentHistory walks the transcript in order, so the first
	// `dropped` mapped messages are exactly the history the loop
	// summarized.
	mapped := 0
	cut := -1
	for i := range s.messages {
		if !historyMappedMessage(s.messages[i]) {
			continue
		}
		mapped++
		if mapped == dropped {
			cut = i + 1
			break
		}
	}
	if cut < 0 {
		return false
	}
	droppedAssistant := 0
	for _, m := range s.messages[:cut] {
		if m.Role == "assistant" {
			droppedAssistant++
		}
	}
	checkpoint := Message{
		Role:   "compaction",
		Title:  "Compaction",
		Body:   fmt.Sprintf("Context compacted — summarized %d messages into a checkpoint.", dropped),
		Detail: summary,
	}
	kept := make([]Message, 0, len(s.messages)-cut+1)
	kept = append(kept, checkpoint)
	kept = append(kept, s.messages[cut:]...)
	s.messages = kept
	if droppedAssistant > 0 {
		if entries := sessionReasoning[s.id]; len(entries) > droppedAssistant {
			sessionReasoning[s.id] = append([]reasoningState{}, entries[droppedAssistant:]...)
		} else {
			delete(sessionReasoning, s.id)
		}
	}
	return true
}

// applySummaryRangeToTranscript mirrors a range compaction
// in the session transcript: the mapped messages in [start,
// end) go and a checkpoint message (the summary in Detail)
// takes their place; the messages before and after stay exactly
// as they were, rendering included. It returns false when the
// transcript no longer holds that many mapped messages, in
// which case nothing is changed. The reasoning replay table is
// spliced past the dropped assistant messages, so the kept ones
// stay aligned (reasoning entries are indexed by
// assistant-message position, like agentHistory's).
func applySummaryRangeToTranscript(s *Session, summary string, start, end int) bool {
	if s == nil || start < 0 || end <= start || summary == "" {
		return false
	}
	// Find the transcript slice holding the mapped range.
	cutStart, cutEnd := -1, -1
	mapped := 0
	for i := range s.messages {
		if !historyMappedMessage(s.messages[i]) {
			continue
		}
		if mapped == start && cutStart < 0 {
			cutStart = i
		}
		mapped++
		if mapped == end {
			cutEnd = i + 1
			break
		}
	}
	if cutStart < 0 || cutEnd < 0 {
		return false
	}
	before, droppedAssistant := 0, 0
	for _, m := range s.messages[:cutStart] {
		if m.Role == "assistant" {
			before++
		}
	}
	for _, m := range s.messages[cutStart:cutEnd] {
		if m.Role == "assistant" {
			droppedAssistant++
		}
	}
	checkpoint := Message{
		Role:   "compaction",
		Title:  "Compaction",
		Body:   fmt.Sprintf("Summarized %d messages into a checkpoint.", end-start),
		Detail: summary,
	}
	kept := make([]Message, 0, len(s.messages)-(cutEnd-cutStart)+1)
	kept = append(kept, s.messages[:cutStart]...)
	kept = append(kept, checkpoint)
	kept = append(kept, s.messages[cutEnd:]...)
	s.messages = kept
	s.renderCache = nil
	if entries := sessionReasoning[s.id]; len(entries) > before {
		next := append([]reasoningState{}, entries[:before]...)
		if before+droppedAssistant < len(entries) {
			next = append(next, entries[before+droppedAssistant:]...)
		}
		sessionReasoning[s.id] = next
	}
	return true
}

// --- manual /compact -------------------------------------------------------

// manualCompact runs /compact for the active session: the same
// compaction as the automatic one, on demand. It returns the
// command that asks the session's model for the summary (or nil
// when it cannot run, with a system notice explaining why — a
// turn already running, no provider model to summarize with, or
// nothing to compact yet). The command reports back as a
// "compacted" agent event, which handleAgentEvent applies to the
// transcript like the automatic one; a failure reports as
// "compactError".
func (m *Model) manualCompact() tea.Cmd {
	s := m.cur()
	if s.running {
		m.append(Message{Role: "system", Body: "Can't compact while a turn is running."})
		return nil
	}
	p, ok := m.providerForModel(s.model)
	if !ok {
		m.append(Message{Role: "system", Body: "Compact needs a provider model to write the summary: select a custom provider model first."})
		return nil
	}
	history := m.agentHistory(s)
	if len(history) < 2 {
		m.append(Message{Role: "system", Body: "Nothing to compact yet."})
		return nil
	}
	reqModel := s.model
	if i := strings.Index(reqModel, "/"); i >= 0 {
		reqModel = reqModel[i+1:]
	}
	client := m.clientForProvider(p, s.id)
	// No turn is running, so minting the durable id now is
	// safe — and it lets the "compacted" handler persist the
	// checkpoint right away instead of waiting for the next
	// turn's end (persistSession migrates a legacy id on first
	// save; doing it here just moves that migration earlier).
	if m.sessionStore != nil && !isDurableSessionID(s.id) {
		s.id = NewDurableSessionID()
	}
	s.busyPhase = "compacting"
	sessionID := s.id
	gen := m.agentGen[sessionID]
	// /compact uses the same budget as the loop: the resolved
	// window (ResolveWindow: hand-set field, server report,
	// session-learned, catalog, 4,096 default) so a small
	// window compacts early with a small keep instead of the
	// 170k/15k defaults.
	window := p.ResolveWindow(reqModel, s.learnedWindowForModel(s.model))
	threshold, keep := compactionBudget(window, p.isLlamaCpp())
	return func() tea.Msg {
		_, summary, dropped, err := compactHistoryWithBudget(context.Background(), client, reqModel, history, threshold, keep, window, p.isLlamaCpp())
		if err != nil {
			return agentEventMsg{ev: agentEvent{gen: gen, sessionID: sessionID, kind: "compactError", err: err}}
		}
		// dropped == 0 means the whole history is the current
		// exchange: nothing to summarize. The "compacted"
		// handler says so (it does not write a checkpoint).
		return agentEventMsg{ev: agentEvent{gen: gen, sessionID: sessionID, kind: "compacted", summary: summary, compacted: dropped}}
	}
}

// --- output limit ----------------------------------------------------------

// continueAfterOutputLimit is opencode's CONTINUE_AFTER_OUTPUT_LIMIT
// (session/runner/llm.ts): the synthetic user message that
// continues a turn whose reply was cut by the output token limit.
// It is turn-scoped — it goes into the loop's request history,
// never into the transcript — so the next turn never replays it.
const continueAfterOutputLimit = "Your last response hit the output token limit (stop reason: length). Do not apologize, recap, or repeat yourself. Break the remaining work into smaller pieces."

// maxLengthContinuations is how many consecutive length-truncated
// replies a turn tolerates: the first plus two continuations,
// like opencode (runner/llm.ts fails when the last three
// assistant messages all ended with finish "length"). The third
// truncation ends the turn with an error instead of looping.
const maxLengthContinuations = 3

// A detected llama.cpp server does not die on the third
// truncation: the model is local, there is no per-token bill,
// and the user's rule is that it must not be interrupted — it
// has a task to finish. Continuations keep going while each one
// makes progress (new visible text, or tool-call arguments
// growing), up to maxLlamaLengthContinuations in a row; a model
// truly stuck — maxLlamaNoProgressContinuations truncations in
// a row with no visible text and no argument growth, e.g.
// reasoning that eats the whole budget every round — still
// stops, with an error naming the real constraint (the
// server's context size).
const (
	maxLlamaLengthContinuations     = 25
	maxLlamaNoProgressContinuations = 3
)

// continueAfterOutputLimitLlama is the continuation prompt for a
// detected llama.cpp server whose reply was cut mid-text: pick
// up exactly where it stopped, and keep the reasoning short —
// reasoning tokens count against the same budget that just ran
// out.
const continueAfterOutputLimitLlama = "Your last response hit the output token limit (stop reason: length). Do not apologize, recap, or repeat yourself. Continue exactly where you stopped, keep any further reasoning very short, and break the remaining work into smaller pieces."

// continueAfterReasoningLimitLlama is the continuation prompt
// when a llama.cpp reply was cut while reasoning, before any
// visible text or tool call: the reasoning cannot go back into
// the history (llama.cpp rejects a reasoning-only assistant
// message), so without this the model re-reasons from scratch
// and truncates the same way every round. It already worked
// the problem out — now it must emit the result directly.
const continueAfterReasoningLimitLlama = "Your last response hit the output token limit while reasoning, before producing any visible answer or tool call. Do not start reasoning again from scratch: you already worked it out. Output the answer, or emit the tool call, directly now. Keep any further reasoning very short."

// llamaOutputLimitError is the give-up error for a detected
// llama.cpp server: the limit that ran out is the server's own
// context (prompt + reasoning + reply must fit --ctx-size),
// not a provider output cap, so the error says that and names
// the lever that actually helps.
func llamaOutputLimitError(window, continuations int, toolCall bool) error {
	what := "response"
	if toolCall {
		what = "tool call arguments"
	}
	if window > 0 {
		return fmt.Errorf("output-limit: %s still truncated after %d continuations (stop reason: length). The server's context is %d tokens and reasoning counts against it: restart llama.cpp with a larger --ctx-size, or start a new session / run /compact to free room.", what, continuations, window)
	}
	return fmt.Errorf("output-limit: %s still truncated after %d continuations (stop reason: length). Reasoning counts against the server's context: restart llama.cpp with a larger --ctx-size, or start a new session / run /compact to free room.", what, continuations)
}

// badToolCallJSONPrompt is the corrective user message the loop
// sends after the provider rejects the model's tool-call
// arguments as invalid JSON (see isBadToolCallJSONError): the
// model re-emits the call with valid JSON instead of the turn
// dying mid-task. It is turn-scoped — it goes into the loop's
// request history, never into the transcript — like
// continueAfterOutputLimit.
const badToolCallJSONPrompt = "Your last tool call was rejected because its arguments were not valid JSON: a raw newline appeared inside a string. Re-emit the tool call with complete, valid JSON arguments — escape newlines inside strings as \\n and never put a raw line break inside a string value."

// maxBadToolCallJSONRecoveries is how many consecutive
// bad-tool-call-JSON recoveries a turn tolerates before giving
// up with the provider's error instead of looping forever on a
// model that keeps emitting invalid JSON.
const maxBadToolCallJSONRecoveries = 3
