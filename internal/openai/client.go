// Package openai is a minimal OpenAI-compatible chat completions
// client (streaming, SSE) with no dependencies beyond the standard
// library. It talks to any endpoint that speaks the OpenAI API —
// gopencode's custom providers (internal/tui/provider.go) are
// exactly that: a base URL, an API key and a model id.
//
// Retries, error classification, reasoning passthrough and the
// request parameters live here too, mirroring opencode
// (packages/ai/src/provider-error.ts, packages/core/src/
// model-retry.ts and session/model-request.ts, and
// packages/ai/src/protocols/openai-chat.ts): a failed stream is
// retried from scratch with exponential backoff honouring
// Retry-After, failures are classified (auth, rate limit, quota,
// overload, overflow, content filter, network, invalid request,
// unknown) with a user-facing message, the model's reasoning
// deltas are captured for replay on the next request, and the
// request carries opencode's optional sampling knobs plus a
// max_tokens fitted to the model's catalog limits.
//
// It knows nothing about the TUI: the agent loop in
// internal/tui/agent.go drives it, and its tests run against a
// local httptest server, never a real provider.
package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Message is one chat message (OpenAI chat completions shape).
type Message struct {
	Role string `json:"role"` // "system", "user", "assistant", "tool"
	// Content is the message text. An assistant message that only
	// makes tool calls carries its calls in ToolCalls and may have
	// an empty Content.
	Content string `json:"content,omitempty"`
	// ToolCalls are the calls an assistant message makes (the
	// model asks the agent to run them).
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolCallID pairs a "tool" message with the call it answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
	// ReasoningContent is the model's thinking text, replayed
	// verbatim on the next request to the same model — like
	// opencode's lowerAssistantMessage in
	// packages/ai/src/protocols/openai-chat.ts. The client fills
	// it from the stream's reasoning deltas (Response carries
	// them); the agent loop copies it onto the assistant message
	// it appends to the history. It is only sent when the server
	// actually returned reasoning: never invented.
	ReasoningContent string `json:"reasoning_content,omitempty"`
	// ReasoningField is the wire field the reasoning text arrived
	// under ("reasoning_content", "reasoning" or
	// "reasoning_text"); the replay uses the same field, as
	// opencode does. "" means reasoning_content. It is not part
	// of the JSON shape itself.
	ReasoningField string `json:"-"`
	// ReasoningDetails are the structured reasoning entries
	// (reasoning_details) the server sent, replayed verbatim —
	// OpenRouter's reasoning.* entries keep every field they
	// arrived with; Kimi's bare summary/encrypted entries are
	// stored without their stream-only "index" (the client
	// strips it when it captures them). Empty when the server
	// sent no structured reasoning.
	ReasoningDetails []json.RawMessage `json:"reasoning_details,omitempty"`
	// ReasoningOpaque is GitHub Copilot's opaque reasoning
	// state, replayed with the concatenated reasoning text
	// (the latest value wins). Empty when the server sent none.
	ReasoningOpaque string `json:"reasoning_opaque,omitempty"`
	// Parts carries a multimodal message (opencode's user
	// message with text + media parts, to-llm-message.ts):
	// when non-empty the wire "content" is the parts array
	// instead of the plain Content string. A message with
	// parts always has Content "" — TextContent reads the
	// text back out of the parts. Assistant and tool messages
	// never carry parts.
	Parts []ContentPart `json:"-"`
}

// ContentPart is one entry of a multimodal content array
// (OpenAI chat completions shape, opencode's lowerMedia in
// packages/ai/src/protocols/openai-chat.ts): a text part, or
// an image_url part whose url is a data URL
// ("data:<mime>;base64,..." — opencode sends no "detail"
// field, so neither does gopencode).
type ContentPart struct {
	Type     string    `json:"type"` // "text" | "image_url"
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL is the image_url object of an image_url part.
type ImageURL struct {
	URL string `json:"url"`
}

// TextPart builds a text content part.
func TextPart(text string) ContentPart { return ContentPart{Type: "text", Text: text} }

// ImagePart builds an image_url content part for a data URL.
func ImagePart(dataURL string) ContentPart {
	return ContentPart{Type: "image_url", ImageURL: &ImageURL{URL: dataURL}}
}

// TextContent is the message's text: the plain Content when
// set, otherwise the text parts joined in order. Image parts
// contribute nothing.
func (m Message) TextContent() string {
	if m.Content != "" {
		return m.Content
	}
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// MarshalJSON emits the message, writing the reasoning text under
// the field the provider used (ReasoningField) instead of
// reasoning_content when they differ, and writing a parts
// message's content as the parts array instead of a string.
func (m Message) MarshalJSON() ([]byte, error) {
	type messageAlias Message // no methods: default encoding
	raw, err := json.Marshal(messageAlias(m))
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	// A parts message sends content as the parts array, not
	// the (empty) string.
	if len(m.Parts) > 0 {
		parts, err := json.Marshal(m.Parts)
		if err != nil {
			return nil, err
		}
		obj["content"] = parts
	}
	// An assistant message with neither content nor tool_calls
	// (and no parts) is rejected by llama.cpp with 400
	// "Assistant message must contain either 'content' or
	// 'tool_calls'!". One can still reach the wire — a history
	// shrink that emptied it, a reasoning-only reply the loop
	// did not filter — so the wire never sends one: give it a
	// minimal placeholder instead of the turn dying on the
	// next request. The placeholder keeps the turn-taking (and
	// any replayed reasoning) intact; dropping the message is
	// not possible here — MarshalJSON sees one message, not
	// the request — and a stub that says the assistant
	// produced no output is the honest record, the same
	// "(no output)" the tool executor uses for empty results.
	// A user, system or tool message with empty content is
	// left alone: the loop fills those upstream
	// (nonEmptyMessageContent), and inventing text for them
	// here would hide a caller bug.
	if m.Role == "assistant" && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 && len(m.Parts) == 0 {
		obj["content"] = json.RawMessage(`"(no output)"`)
	}
	if m.ReasoningContent == "" || m.ReasoningField == "" || m.ReasoningField == "reasoning_content" {
		return json.Marshal(obj)
	}
	obj[m.ReasoningField] = obj["reasoning_content"]
	delete(obj, "reasoning_content")
	return json.Marshal(obj)
}

// UnmarshalJSON decodes a message, accepting the reasoning text
// under any of the fields providers use (reasoning_content,
// reasoning, reasoning_text) and remembering which one it was,
// and accepting content as either a plain string or a parts
// array.
func (m *Message) UnmarshalJSON(data []byte) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	var parts []ContentPart
	var content string
	if raw, ok := obj["content"]; ok {
		if err := json.Unmarshal(raw, &content); err != nil {
			// Not a string: try the parts array.
			if err := json.Unmarshal(raw, &parts); err != nil {
				return err
			}
			content = ""
		}
	}
	// Decode the rest through the alias (content removed, so
	// the string field never sees an array).
	delete(obj, "content")
	rest, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	type messageAlias Message // no methods: default decoding
	var alias messageAlias
	if err := json.Unmarshal(rest, &alias); err != nil {
		return err
	}
	*m = Message(alias)
	m.Content = content
	m.Parts = parts
	if m.ReasoningContent != "" {
		m.ReasoningField = "reasoning_content"
		return nil
	}
	for _, field := range []string{"reasoning", "reasoning_text"} {
		if raw, ok := obj[field]; ok {
			var text string
			if err := json.Unmarshal(raw, &text); err == nil && text != "" {
				m.ReasoningContent = text
				m.ReasoningField = field
				return nil
			}
		}
	}
	return nil
}

// ToolCall is one function call the model asked for.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"` // "function"
	Function FunctionCall `json:"function"`
}

// FunctionCall is the called function: its name and its arguments
// as a JSON string (not yet parsed — the executor parses them).
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Tool is a function the model may call, declared in the request
// (OpenAI function-calling shape). Step 1 declares no tools: the
// request carries none, so a real provider answers with text; the
// loop still handles tool calls when they arrive (the fake server
// in the tests returns them), and step 2 will declare read/bash
// here.
type Tool struct {
	Type     string       `json:"type"` // "function"
	Function ToolFunction `json:"function"`
}

// ToolFunction describes one callable function.
type ToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"` // JSON Schema object
	// Strict mirrors opencode's OpenAI lowering: when the provider
	// supports strict mode the tool carries strict:false (never
	// strict:true from gopencode). A nil pointer omits the field.
	Strict *bool `json:"strict,omitempty"`
}

// ChatRequest is a POST /chat/completions body. Stream is always
// true for the agent loop: the TUI renders the reply as it arrives.
type ChatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    []Tool    `json:"tools,omitempty"`
	Stream   bool      `json:"stream"`
	// MaxTokens mirrors opencode's output limit: the request always
	// carries a max_tokens. An explicit value wins; zero means
	// "compute it" — OutputLimit(ModelLimits, InputTokens),
	// which falls back to 32_000 when the model has no catalog
	// limit.
	MaxTokens int `json:"max_tokens,omitempty"`
	// StreamOptions mirrors opencode: usage is always requested on
	// streamed replies.
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`
	// Sampling knobs, mirroring opencode's GenerationOptions
	// (packages/ai/src/schema/options.ts). Opencode sends none of
	// these unless they are configured, so every one is optional
	// and omitted when unset — a request that leaves them unset
	// is byte-identical to the request before they existed.
	// Temperature is the sampling temperature; TopP is nucleus
	// sampling; FrequencyPenalty and PresencePenalty are the
	// repetition penalties; Seed pins deterministic sampling;
	// Stop lists the sequences that end the reply.
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"top_p,omitempty"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty"`
	Seed             *int64   `json:"seed,omitempty"`
	Stop             []string `json:"stop,omitempty"`
	// ReasoningEffort requests a reasoning depth from a
	// reasoning model ("low", "medium", "high", … — the field is
	// an open string in opencode). Empty omits it.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// ModelLimits carries the model's catalog limits (context
	// window, max output tokens) for the MaxTokens computation.
	// It is not sent on the wire. Nil means unknown.
	ModelLimits *ModelLimits `json:"-"`
	// InputTokens is the prompt size for the MaxTokens
	// computation. It is not sent on the wire. Nil means
	// unknown.
	InputTokens *InputTokens `json:"-"`
}

// StreamOptions is the stream_options object of a chat completions
// request.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// Response is the completed streamed turn: the full text, the tool
// calls the model made (merged from the streamed deltas), the
// finish reason ("stop", "tool_calls", "length", …) and the output
// token count when the server reported usage.
//
// Truncated reports that the stream ended early — the provider
// stopped sending data (or closed the connection) without [DONE] —
// so Text holds only the partial reply. Notice explains why, in
// words the TUI can show: it is "" when the stream ended cleanly.
// A truncated reply is still a successful return, not an error:
// the turn ends with the partial text instead of hanging forever
// on a stalled server (a local model server warming up, or one
// that never sends [DONE]).
type Response struct {
	Text             string
	ToolCalls        []ToolCall
	FinishReason     string
	CompletionTokens int
	// PromptTokens is the prompt token count of this response,
	// when the server reported usage (stream_options
	// include_usage). The loop accumulates CompletionTokens
	// across rounds for the turn total; prompt tokens are NOT
	// summed — each round re-counts the whole history, so adding
	// them would count the same prompt many times over.
	PromptTokens int
	Truncated    bool
	Notice       string
	// ReasoningContent is the model's thinking text, accumulated
	// from the stream's reasoning deltas (reasoning_content, or
	// reasoning / reasoning_text when the server used those).
	// The agent loop replays it on the assistant message it
	// appends to the history, so the next request to the same
	// model carries it — like opencode. Empty when the server
	// sent no reasoning.
	ReasoningContent string
	// ReasoningField is the wire field the reasoning text arrived
	// under ("reasoning_content" by default); the replay uses
	// the same field.
	ReasoningField string
	// ReasoningDetails are the structured reasoning entries
	// (reasoning_details) the server sent, ready to replay:
	// OpenRouter entries verbatim, Kimi summary/encrypted
	// entries without their stream-only "index".
	ReasoningDetails []json.RawMessage
	// ReasoningOpaque is the latest reasoning_opaque value the
	// server sent (GitHub Copilot's replay state).
	ReasoningOpaque string
	// IncompleteToolCalls are tool calls the stream left
	// unfinished: the stream ended ([DONE], a finish reason, a
	// cut connection or a stall) with their arguments not valid,
	// complete JSON. They were NOT executed — opencode reports
	// this as tool.input-incomplete
	// (packages/core/src/session/runner/publish-stream-event.ts:
	// INPUT_FAILURES "incomplete"/"length": "Tool call
	// arguments were not completed and were not executed.
	// Reissue the call with complete arguments."). The agent
	// loop ends the turn with an error naming them instead of
	// executing them, retrying them or inventing arguments.
	// Empty when every call the stream carried completed.
	IncompleteToolCalls []ToolCall
}

// ToolCallEvent is one tool call delivered as soon as it is
// complete in the stream (its name and arguments JSON have
// closed), before [DONE] — opencode's tool-call event
// (packages/core/src/session/runner/step.ts forks one fiber per
// tool-call event as it streams in). The reasoning fields are
// the reasoning the stream has carried so far, so the caller
// can replay it on the assistant message that carries the call,
// exactly as the completed Response replays it at the end of
// the round.
type ToolCallEvent struct {
	Call             ToolCall
	ReasoningContent string
	ReasoningField   string
	ReasoningDetails []json.RawMessage
	ReasoningOpaque  string
}

// ToolCallUpdateEvent is one tool call as the stream is still
// assembling it: the call the model is naming, with the
// arguments it has sent so far (a partial JSON string). Started
// is true on the first fragment that names the call — the moment
// the TUI can show it as pending ("Writing landing.html…") —
// and false on the later fragments, which only grow the
// arguments. The completed call still arrives through
// onToolCall, exactly once, when its arguments close; updates
// never execute anything and never replace that delivery.
type ToolCallUpdateEvent struct {
	Call    ToolCall
	Started bool
}

// Client is an OpenAI-compatible endpoint: BaseURL is the
// provider's base URL (with or without a trailing "/v1", the ocd
// convention: options.baseURL includes it), APIKey is the bearer
// token (may be empty).
//
// FirstTokenTimeout is how long the first chunk may take to arrive
// (a local model server loading the model on first use can take
// minutes — llama.cpp loading a large model from disk is the usual
// case — so this is generous); IdleTimeout
// is how long the stream may go without reply progress once it has
// started. Reply progress is a chunk carrying text, a tool-call
// fragment or a finish reason — not the connection staying alive:
// a server that sends only SSE heartbeat comments (": ping"),
// blank lines or "event:" lines is not replying, so those never
// restart the wait. A zero value means the default. When either
// fires, the stream ends with the partial reply and Truncated set,
// instead of hanging forever on a server that never sends [DONE].
type Client struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client // nil means http.DefaultClient
	// FirstTokenTimeout caps the wait for the first chunk.
	FirstTokenTimeout time.Duration
	// IdleTimeout caps the silence between chunks once started.
	IdleTimeout time.Duration
	// MaxRetries caps the retries of one stream call after the
	// first attempt (opencode: 10). Zero means the default;
	// negative disables retries.
	MaxRetries int
	// RetryBaseDelay is the first backoff gap (opencode: 2 s).
	// Zero means the default.
	RetryBaseDelay time.Duration
	// RetryMaxDelay caps one backoff gap (opencode: 10 s). Zero
	// means the default.
	RetryMaxDelay time.Duration
	// NoRetryBackoff disables the progressive backoff: a failed
	// attempt is still retried (up to MaxRetries), but at once,
	// with no wait between attempts — and a provider Retry-After
	// is ignored. Default false: the backoff above applies.
	NoRetryBackoff bool
	// OnRetry is called before each retry, so the agent loop can
	// show it (the TUI's "Retrying in Ns (attempt N)…" line).
	// Nil means retries happen silently.
	OnRetry func(RetryEvent)
	// OnReasoning is called with each reasoning delta's text as
	// it arrives in the stream — the live thinking the TUI
	// shows in the transcript while the model is still
	// reasoning, instead of only at the end of the round.
	// Nil means reasoning is only accumulated for the replay
	// (Response.ReasoningContent), as before.
	OnReasoning func(string)
	// OnToolCallUpdate is called for every tool-call fragment
	// once the call has a name: Started on the first fragment
	// that names it, then once per fragment that grows its
	// arguments. The TUI shows the call as pending from the
	// first update; the completed call still arrives through
	// onToolCall. Nil means no early updates.
	OnToolCallUpdate func(ToolCallUpdateEvent)
	// WaitBudget, when positive, puts the client in patient
	// mode for a local server that may take a very long time
	// to answer one request — a detected llama.cpp server
	// processing a giant context (the TUI sets 3 hours). The
	// budget covers the whole request, attempts and waits
	// included: the first-token and idle stall timers stretch
	// to whatever budget remains, and every retryable failure
	// (connection refused/reset, EOF, cut stream, 429, 5xx,
	// empty reply) is retried with backoff capped at
	// PatientRetryMaxDelay until the budget runs out — there
	// is no retry count. Failures the identical request can
	// never fix (auth, quota, content policy, invalid
	// request, context overflow) still fail at once.
	// Cancelling ctx aborts at any point, backoff included.
	// Zero means the normal timeouts and retry policy above.
	WaitBudget time.Duration
	// ExtraBody is the provider's free-form request-body overlay
	// (providers.json "extraBody"): merged into every
	// chat-completions request body in streamOnce (see
	// mergeExtraBody). Nil or empty means no overlay — the body
	// is byte-identical to the marshaled request. A module
	// transport never sees it: it is a custom-provider
	// (OpenAI-compatible) feature only, filled by the
	// provider's clientForProvider from the saved provider.
	ExtraBody map[string]json.RawMessage
}

// DefaultFirstTokenTimeout is the wait for the first chunk of a
// stream (a cold local server can take minutes loading the model
// the first time — llama.cpp with a large model). DefaultIdleTimeout
// is the silence allowed between chunks once the reply has started:
// a healthy server streams steadily, so two minutes of silence
// means it is stuck.
const (
	DefaultFirstTokenTimeout = 300 * time.Second
	DefaultIdleTimeout       = 120 * time.Second
)

// NewClient builds a client for a base URL and API key.
func NewClient(baseURL, apiKey string) *Client {
	return &Client{BaseURL: baseURL, APIKey: apiKey}
}

// SetOnRetry installs the retry hook (see OnRetry). It is the
// module.ChatTransport spelling of the field, so callers that
// only know the interface can install the hook.
func (c *Client) SetOnRetry(fn func(RetryEvent)) {
	c.OnRetry = fn
}

// SetOnReasoning installs the live-reasoning hook (see
// OnReasoning). It is the module.ChatTransport spelling of the
// field, so callers that only know the interface can install
// the hook.
func (c *Client) SetOnReasoning(fn func(string)) {
	c.OnReasoning = fn
}

// SetOnToolCallUpdate installs the early tool-call hook (see
// OnToolCallUpdate). It is the module.ChatTransport spelling
// of the field, so callers that only know the interface can
// install the hook.
func (c *Client) SetOnToolCallUpdate(fn func(ToolCallUpdateEvent)) {
	c.OnToolCallUpdate = fn
}

// ChatCompletionsURL is the chat completions endpoint for this
// base URL: {base}/v1/chat/completions, or {base}/chat/completions
// when the base already ends in /v1 (same rule as the /v1/models
// fetch in internal/tui/provider.go).
func (c *Client) ChatCompletionsURL() string {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

// Stream debug logging. When the environment variable
// GOPENCODE_DEBUG_STREAM is "1" (or "true"), every raw SSE line the
// client receives — plus the request it sent and the reason each
// turn ends — is appended to gopencode-debug.log in the working
// directory (or to the path in GOPENCODE_DEBUG_LOG). The log exists
// so a stalled stream can be diagnosed with data: what the server
// actually sent after the last reply chunk, and when the client
// decided the turn was over. When the variable is not set, nothing
// is logged and the client's behaviour is unchanged. The API key is
// never written to the log: it travels in the Authorization header,
// not in the request body, and the log records only whether one was
// configured.
const (
	debugStreamEnv    = "GOPENCODE_DEBUG_STREAM"
	debugStreamLogEnv = "GOPENCODE_DEBUG_LOG"
	debugStreamLog    = "gopencode-debug.log"
)

// streamDebug is the per-stream trace writer. A nil *streamDebug
// means debug logging is off: every method tolerates a nil
// receiver, so call sites need no guards. All writes happen on the
// goroutine running ChatCompletionStream's main loop, never on the
// reader goroutine.
type streamDebug struct {
	f *os.File
}

// newStreamDebug opens the trace file when debug logging is on, or
// returns nil when it is off — or when the file cannot be opened,
// so a bad working directory never breaks the stream.
func newStreamDebug() *streamDebug {
	v := os.Getenv(debugStreamEnv)
	if v != "1" && !strings.EqualFold(v, "true") {
		return nil
	}
	path := os.Getenv(debugStreamLogEnv)
	if path == "" {
		path = debugStreamLog
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return nil
	}
	return &streamDebug{f: f}
}

// logf appends one timestamped line to the trace. The timestamp is
// wall-clock time with microsecond precision, so gaps between lines
// show exactly how long the server stayed silent.
func (d *streamDebug) logf(format string, args ...any) {
	if d == nil {
		return
	}
	fmt.Fprintf(d.f, "%s %s\n", time.Now().Format("2006-01-02T15:04:05.000000"), fmt.Sprintf(format, args...))
}

func (d *streamDebug) close() {
	if d != nil {
		d.f.Close()
	}
}

// streamDelta is the delta of one streamed choice.
type streamDelta struct {
	Content string `json:"content"`
	// Reasoning deltas, in the dialects providers use:
	// reasoning_content (DeepSeek, OpenRouter), reasoning
	// and reasoning_text (other OpenAI-compatible
	// servers), reasoning_details (structured entries)
	// and reasoning_opaque (GitHub Copilot's replay
	// state). All are optional and only present when
	// the server sends them.
	ReasoningContent *string         `json:"reasoning_content"`
	Reasoning        *string         `json:"reasoning"`
	ReasoningText    *string         `json:"reasoning_text"`
	ReasoningDetails json.RawMessage `json:"reasoning_details"`
	ReasoningOpaque  *string         `json:"reasoning_opaque"`
	ToolCalls        []struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// streamChunk is one SSE data event of a chat completions stream.
type streamChunk struct {
	Choices []struct {
		Delta        streamDelta `json:"delta"`
		FinishReason *string     `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// ChatCompletionStream posts a streaming chat completion and calls
// onDelta with each text fragment as it arrives (empty fragments
// are skipped). It returns the full turn once the stream ends with
// "data: [DONE]" — or earlier, with what arrived, when the server
// ends the stream without it: an EOF after a chunk carrying a
// finish reason, or a stall (see below), ends the turn with the
// partial reply instead of an error. If the server stops making
// reply progress, the stall timers end the turn the same way
// (Truncated set, Notice explaining why): the first chunk may take
// up to FirstTokenTimeout (a cold local server loading its model),
// then IdleTimeout between chunks that carry text, tool calls,
// reasoning or a finish reason. Heartbeat comments, blank lines
// and "event:" lines do not count as progress — a server that
// only keeps the connection alive while the model is stuck must
// not hold the turn open forever.
// Cancelling ctx aborts the request and returns ctx.Err().
//
// Retries (opencode's model-retry.ts): a failed attempt is
// retried from scratch, up to MaxRetries times (default 10),
// with exponential backoff from 2 s capped at 10 s per gap and
// jitter, honouring a Retry-After the provider sent (capped at
// 15 minutes). NoRetryBackoff turns the wait off instead: every
// retry happens at once, with no wait, Retry-After ignored. Retried failures are rate limits (429), provider
// failures (5xx), network errors and streams cut without [DONE];
// auth failures (401/403), quota, content policy, invalid
// requests and context overflow are not retried. OnRetry is
// called before each retry. Once retries are exhausted the
// classified *ProviderError is returned. With WaitBudget set
// (patient mode, a detected llama.cpp server) the retry count
// is replaced by that budget: stall timers stretch to the
// remaining budget and every retryable failure — plus an empty
// reply — retries until the budget runs out; the deterministic
// rejections above still fail at once. A failed attempt's
// deltas were already delivered through onDelta as they arrived,
// so after a mid-reply retry the TUI holds the failed attempt's
// partial text plus the new attempt's: the agent loop drops the
// partial text when it handles the retry event (see OnRetry).
// ChatCompletionStream posts a streaming chat completion and calls
// onDelta with each text fragment as it arrives (empty fragments
// are skipped). Tool calls are only reported in the returned
// Response, once the stream ends — see
// ChatCompletionStreamWithToolCalls for the variant that delivers
// each tool call as soon as it completes in the stream.
func (c *Client) ChatCompletionStream(ctx context.Context, req ChatRequest, onDelta func(string)) (Response, error) {
	return c.ChatCompletionStreamWithToolCalls(ctx, req, onDelta, nil)
}

// ChatCompletionStreamWithToolCalls is ChatCompletionStream with
// one addition: onToolCall is invoked for every tool call the
// moment it is complete in the stream — its name and arguments
// JSON have closed — without waiting for [DONE], so the caller
// can dispatch its execution while the stream is still running
// (opencode's step.ts: a tool-call event forks its execution
// fiber as it streams in). A call is complete at the first
// boundary after its last fragment: a fragment for another
// tool-call index, a text delta, a finish reason, or [DONE]
// (the OpenAI stream has no per-call end marker of its own, so
// the boundary is what closes it). onToolCall is invoked at
// most once per call, in tool_calls order; across retries of
// the same request a call already delivered is not delivered
// again (its key is its id, or name+arguments when it has no
// id), so a retried stream cannot double-execute it. A call
// whose arguments are not valid, complete JSON when the stream
// ends is never delivered: it lands in
// Response.IncompleteToolCalls instead (see Response).
// onToolCall runs on the goroutine reading the stream, so it
// must not block on the stream itself; starting a goroutine
// per call is the intended use.
func (c *Client) ChatCompletionStreamWithToolCalls(ctx context.Context, req ChatRequest, onDelta func(string), onToolCall func(ToolCallEvent)) (Response, error) {
	req.Stream = true
	// max_tokens is always sent: an explicit value wins, else
	// the catalog limit (or the 32k fallback) via OutputLimit.
	if req.MaxTokens <= 0 {
		req.MaxTokens = OutputLimit(req.ModelLimits, req.InputTokens)
	}
	policy := c.resolveRetryPolicy()
	// Patient mode (WaitBudget, a detected llama.cpp server):
	// one deadline for the whole request replaces the retry
	// count, and the backoff gap may grow to
	// PatientRetryMaxDelay. deadline stays zero in normal mode.
	var deadline time.Time
	if c.WaitBudget > 0 {
		deadline = time.Now().Add(c.WaitBudget)
		if policy.maxDelay < PatientRetryMaxDelay {
			policy.maxDelay = PatientRetryMaxDelay
		}
	}
	// delivered tracks the tool calls onToolCall already got, so
	// a retried attempt cannot deliver (and execute) the same
	// call twice. It lives for the whole request, across
	// attempts; each attempt still accumulates its own fragments
	// from scratch.
	delivered := map[string]bool{}
	for attempt := 0; ; attempt++ {
		resp, err := c.streamOnce(ctx, req, onDelta, onToolCall, delivered, attempt, deadline)
		if err == nil && !deadline.IsZero() && emptyReply(resp) && time.Until(deadline) > 0 {
			// A patient-mode server that answers with an
			// empty reply (no text, no tool calls) has not
			// answered at all — a slot that was not ready,
			// a template hiccup. Retry it like any other
			// failure while budget remains. A "length"
			// finish is the agent loop's continuation case,
			// never an empty-reply retry.
			err = &ProviderError{
				Class:   ClassUnknown,
				Message: "the server returned an empty reply",
			}
		}
		if err == nil {
			return resp, nil
		}
		// Cancellation is never retried.
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		perr, ok := err.(*ProviderError)
		if !ok || !perr.Retryable() {
			return Response{}, err
		}
		var delay time.Duration
		if deadline.IsZero() {
			if attempt >= policy.maxRetries {
				return Response{}, err
			}
			delay = policy.delay(attempt, perr.RetryAfter)
		} else {
			// Patient mode: retry until the budget is spent.
			// The gap never undercuts patientMinGap (a
			// refused connection must not spin) and never
			// overruns the deadline.
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return Response{}, err
			}
			delay = policy.delay(attempt, perr.RetryAfter)
			if delay < patientMinGap {
				delay = patientMinGap
			}
			if delay > remaining {
				delay = remaining
			}
		}
		if c.OnRetry != nil {
			c.OnRetry(RetryEvent{Attempt: attempt + 1, Delay: delay, RetryAt: time.Now().Add(delay), Err: perr, Patient: !deadline.IsZero()})
		}
		select {
		case <-ctx.Done():
			return Response{}, ctx.Err()
		case <-time.After(delay):
		}
		if !deadline.IsZero() && time.Until(deadline) <= 0 {
			// The wait spent the last of the budget: report
			// the failure that caused it instead of starting
			// an attempt with no time to run.
			return Response{}, err
		}
	}
}

// emptyReply reports whether a finished stream carried no
// answer at all: no text, no tool calls (complete or
// incomplete). A "length" finish reason is excluded — the
// agent loop continues those itself.
func emptyReply(resp Response) bool {
	return strings.TrimSpace(resp.Text) == "" &&
		len(resp.ToolCalls) == 0 && len(resp.IncompleteToolCalls) == 0 &&
		resp.FinishReason != "length"
}

// mergeExtraBody merges a provider's extraBody overlay into a
// marshaled chat-completions request body. The merge rule:
//
//   - A top-level key the client already set (model, messages,
//     max_tokens, stream, tools, …) always keeps the client's
//     value: an overlay value for such a key is dropped, never
//     applied. (Load and save reject those keys outright, so
//     this is only the defense for a client built by hand.)
//   - A top-level key the client did not set is added wholesale.
//   - When both sides hold a JSON object at the same key, the
//     objects merge key by key with the same rule, so an overlay
//     chat_template_kwargs joins — not replaces — any
//     chat_template_kwargs the request already carries.
//
// An empty overlay leaves the body untouched.
func mergeExtraBody(body []byte, extra map[string]json.RawMessage) ([]byte, error) {
	if len(extra) == 0 {
		return body, nil
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	for k, raw := range extra {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("extraBody key %q is not valid JSON: %w", k, err)
		}
		if existing, ok := req[k]; ok {
			req[k] = mergeExtraValue(existing, v)
		} else {
			req[k] = v
		}
	}
	return json.Marshal(req)
}

// mergeExtraValue merges one overlay value into the client's
// value at the same key: two JSON objects merge recursively
// (the client's keys win at every level); anything else keeps
// the client's value and drops the overlay's.
func mergeExtraValue(client, extra any) any {
	cm, ok1 := client.(map[string]any)
	em, ok2 := extra.(map[string]any)
	if !ok1 || !ok2 {
		return client
	}
	for k, v := range em {
		if existing, ok := cm[k]; ok {
			cm[k] = mergeExtraValue(existing, v)
		} else {
			cm[k] = v
		}
	}
	return cm
}

// streamOnce is one POST plus one stream, with no retries: the
// retry loop in ChatCompletionStreamWithToolCalls calls it again
// from scratch after a retryable failure. attempt is 0-based, for
// the debug log only. delivered is the request-wide set of tool
// calls onToolCall already got (see
// ChatCompletionStreamWithToolCalls): a call delivered in an
// earlier attempt is not delivered again.
func (c *Client) streamOnce(ctx context.Context, req ChatRequest, onDelta func(string), onToolCall func(ToolCallEvent), delivered map[string]bool, attempt int, deadline time.Time) (Response, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return Response{}, fmt.Errorf("could not encode the chat request: %w", err)
	}
	// The provider's extraBody overlay (Client.ExtraBody)
	// merges into the body here, the single place a request
	// body is built: every caller (agent loop, subagents,
	// compaction, title generation, headless run) gets it for
	// free. With no overlay the body below is exactly the
	// marshaled request, byte-identical to before.
	if len(c.ExtraBody) > 0 {
		body, err = mergeExtraBody(body, c.ExtraBody)
		if err != nil {
			return Response{}, fmt.Errorf("could not merge the provider extraBody: %w", err)
		}
	}
	// Trace the request before sending it: the endpoint, the full
	// JSON body, and whether an API key was configured (never the
	// key itself — it is not part of the body).
	dbg := newStreamDebug()
	defer dbg.close()
	dbg.logf("=== stream start (attempt %d) POST %s (api key set: %v) ===", attempt+1, c.ChatCompletionsURL(), c.APIKey != "")
	dbg.logf(">> request: %s", string(body))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.ChatCompletionsURL(), bytes.NewReader(body))
	if err != nil {
		dbg.logf("!! request build failed: %v", err)
		return Response{}, fmt.Errorf("could not reach %s: %w", c.BaseURL, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if c.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		dbg.logf("!! request failed: %v", err)
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, networkError(err, c.BaseURL)
	}
	defer resp.Body.Close()
	dbg.logf("<< status %s, content-type %q", resp.Status, resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK {
		// Classify the failure (auth, rate limit, overload, …)
		// so the retry loop and the TUI know what it was; the
		// server's message is kept in the error, truncated.
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		detail = bytes.TrimSpace(detail)
		dbg.logf("!! error status %s, body: %q", resp.Status, string(detail))
		return Response{}, classifyHTTPError(resp.StatusCode, string(detail), resp.Header)
	}

	var out Response
	// Tool calls arrive as fragments keyed by their index in the
	// delta; order is the order each index first appears.
	byIndex := map[int]*ToolCall{}
	var order []int
	// The body is read in a goroutine of its own, one line at a
	// time, so the loop below can watch three things at once: the
	// next line, the stall timer and the caller's context. A plain
	// ReadString here would block the loop's goroutine forever on
	// a server that stops sending but never closes — and the
	// stall timer is what bounds that wait. Closing done (and the
	// body, via the defer above) unblocks the reader right away.
	type lineResult struct {
		line string
		err  error
	}
	lines := make(chan lineResult, 16)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer close(lines)
		reader := bufio.NewReader(resp.Body)
		for {
			line, err := reader.ReadString('\n')
			if line != "" {
				select {
				case lines <- lineResult{line: line}:
				case <-done:
					return
				}
			}
			if err != nil {
				select {
				case lines <- lineResult{err: err}:
				case <-done:
				}
				return
			}
		}
	}()
	firstTokenTimeout := c.FirstTokenTimeout
	if firstTokenTimeout <= 0 {
		firstTokenTimeout = DefaultFirstTokenTimeout
	}
	idleTimeout := c.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = DefaultIdleTimeout
	}
	if !deadline.IsZero() {
		// Patient mode: both stall waits stretch to whatever
		// budget remains — prompt processing of a giant
		// context before the first token, and a long pause
		// mid-generation, are both legitimate. The budget,
		// not a per-gap cap, is the limit.
		remaining := time.Until(deadline)
		if remaining < time.Second {
			remaining = time.Second
		}
		firstTokenTimeout = remaining
		idleTimeout = remaining
	}
	// reasoning accumulates the stream's reasoning deltas for
	// the replay on the next request (see reasoning.go). It is
	// declared before finish, which reads it.
	reasoning := newReasoningAccumulator()
	// Tool-call completion (streaming dispatch, opencode's
	// step.ts): a call is settled exactly once per index in
	// this attempt — delivered through onToolCall as soon as a
	// boundary closes it, or recorded in
	// out.IncompleteToolCalls when the stream ends with its
	// arguments not valid, complete JSON. settled tracks that;
	// delivered (request-wide) tracks what onToolCall already
	// got, so a retried attempt cannot deliver the same call
	// twice. A call is complete at the first boundary after
	// its last fragment: a fragment for another index, a text
	// delta, a finish reason, or [DONE] — the OpenAI stream
	// carries no per-call end marker of its own.
	settled := map[int]bool{}
	// named tracks the tool-call indices whose name the stream
	// has already sent: the first fragment that names a call
	// fires its Started update, later fragments fire progress
	// updates (see flush, below).
	named := map[int]bool{}
	toolCallKey := func(call ToolCall) string {
		if call.ID != "" {
			return "id:" + call.ID
		}
		return "args:" + call.Function.Name + "\x00" + call.Function.Arguments
	}
	settleOne := func(idx int) {
		if settled[idx] {
			return
		}
		settled[idx] = true
		call := *byIndex[idx]
		if !json.Valid([]byte(call.Function.Arguments)) {
			out.IncompleteToolCalls = append(out.IncompleteToolCalls, call)
			dbg.logf("   tool call %d (%s) incomplete: arguments %q are not valid complete JSON", idx, call.Function.Name, call.Function.Arguments)
			return
		}
		key := toolCallKey(call)
		if delivered[key] {
			// A retried attempt re-streamed this call: it
			// is already dispatched, do not execute it
			// twice.
			return
		}
		delivered[key] = true
		if onToolCall != nil {
			onToolCall(ToolCallEvent{
				Call:             call,
				ReasoningContent: reasoning.text,
				ReasoningField:   reasoning.field,
				ReasoningDetails: reasoning.details,
				ReasoningOpaque:  reasoning.opaque,
			})
		}
		dbg.logf("   tool call %d (%s) complete, dispatched", idx, call.Function.Name)
	}
	// settlePending settles every pending call except the ones
	// whose index appears in except: fragments for them arrived
	// in the chunk being processed, so they may still grow.
	settlePending := func(except map[int]bool) {
		for _, idx := range order {
			if except != nil && except[idx] {
				continue
			}
			settleOne(idx)
		}
	}
	// failPendingAsIncomplete settles every pending call as
	// incomplete, delivering none: the stream was cut or
	// stalled before a boundary closed them, so — like
	// opencode, whose parser never emits a tool-call event
	// for them — none may execute, even one whose arguments
	// happen to look like valid JSON already.
	failPendingAsIncomplete := func() {
		for _, idx := range order {
			if settled[idx] {
				continue
			}
			settled[idx] = true
			out.IncompleteToolCalls = append(out.IncompleteToolCalls, *byIndex[idx])
		}
	}
	hasPendingToolCalls := func() bool {
		for _, idx := range order {
			if !settled[idx] {
				return true
			}
		}
		return false
	}
	// finish assembles the tool calls and the streamed reasoning
	// and returns the turn as it stands (used by every exit that
	// delivers a reply).
	finish := func() (Response, error) {
		for _, idx := range order {
			out.ToolCalls = append(out.ToolCalls, *byIndex[idx])
		}
		out.ReasoningContent = reasoning.text
		out.ReasoningField = reasoning.field
		out.ReasoningDetails = reasoning.details
		out.ReasoningOpaque = reasoning.opaque
		return out, nil
	}
	// One SSE event is the "data:" lines up to a blank line; a
	// data payload may span several lines, so they are joined
	// with "\n" before parsing (the OpenAI stream sends one JSON
	// object per event). flush applies one pending event and
	// reports whether it carried reply progress: text, reasoning,
	// a tool-call fragment or a finish reason. An event with none
	// of those (an empty delta, a usage-only chunk) is real SSE
	// traffic but no reply progress, so it does not restart the
	// idle wait.
	var dataLines []string
	flush := func() (bool, error) {
		if len(dataLines) == 0 {
			return false, nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = nil
		if strings.TrimSpace(payload) == "[DONE]" {
			dbg.logf("   event: [DONE]")
			// [DONE] is the last boundary: every pending call
			// settles now — complete ones are delivered (this
			// is also what delivers a call when the server
			// never sent a finish reason), incomplete ones
			// are recorded and never executed.
			settlePending(nil)
			return false, io.EOF // end of stream, not an error
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			dbg.logf("!! event parse error: %v (payload %q)", err, payload)
			return false, unreadableEventError(err)
		}
		progress := false
		textLen := 0
		toolFrags := 0
		finishReason := ""
		reasoningLen := 0
		// chunkToolIdx is the set of tool-call indices this
		// chunk carried fragments for: a fragment for another
		// index in a later chunk is what closes the earlier
		// call, so the indices of this chunk stay unsettled
		// until the next boundary.
		chunkToolIdx := map[int]bool{}
		for _, choice := range chunk.Choices {
			if choice.Delta.Content != "" {
				progress = true
				textLen += len(choice.Delta.Content)
				out.Text += choice.Delta.Content
				if onDelta != nil {
					onDelta(choice.Delta.Content)
				}
			}
			if n, added := reasoning.addDelta(choice.Delta); n > 0 {
				// Reasoning is model output too: a reasoning
				// model can stream nothing else for minutes
				// while still working, so its deltas count as
				// reply progress and restart the idle wait.
				progress = true
				reasoningLen += n
				// Live thinking: report the delta's text as
				// it arrives, so the TUI shows the reasoning
				// while it streams instead of only at the
				// end of the round.
				if added != "" && c.OnReasoning != nil {
					c.OnReasoning(added)
				}
			}
			for _, tc := range choice.Delta.ToolCalls {
				progress = true
				toolFrags++
				chunkToolIdx[tc.Index] = true
				call, ok := byIndex[tc.Index]
				if !ok {
					call = &ToolCall{Type: "function"}
					byIndex[tc.Index] = call
					order = append(order, tc.Index)
				}
				call.ID += tc.ID
				call.Function.Name += tc.Function.Name
				call.Function.Arguments += tc.Function.Arguments
				// Early tool call: the moment the call has
				// a name the TUI can show it as pending
				// ("Writing landing.html…") with the
				// arguments it has so far; later fragments
				// only grow them. The completed call still
				// arrives through onToolCall, exactly once.
				if c.OnToolCallUpdate != nil && call.Function.Name != "" {
					if !named[tc.Index] {
						named[tc.Index] = true
						c.OnToolCallUpdate(ToolCallUpdateEvent{Call: *call, Started: true})
					} else {
						c.OnToolCallUpdate(ToolCallUpdateEvent{Call: *call, Started: false})
					}
				}
			}
			if choice.FinishReason != nil {
				progress = true
				finishReason = *choice.FinishReason
				out.FinishReason = *choice.FinishReason
			}
		}
		// Boundaries that close pending tool calls, in the
		// order the stream itself establishes them: a finish
		// reason or resumed text closes every pending call;
		// otherwise a fragment for a new index closes the
		// calls that came before it.
		if finishReason != "" || textLen > 0 {
			settlePending(nil)
		} else if toolFrags > 0 {
			settlePending(chunkToolIdx)
		}
		if chunk.Usage != nil {
			out.PromptTokens = chunk.Usage.PromptTokens
			out.CompletionTokens = chunk.Usage.CompletionTokens
		}
		dbg.logf("   event: progress=%v textLen=%d reasoningLen=%d toolCallFrags=%d finishReason=%q", progress, textLen, reasoningLen, toolFrags, finishReason)
		return progress, nil
	}
	// The stall timer starts generous (a cold local server may
	// take tens of seconds before its first chunk) and shortens
	// to the idle timeout once the reply has started making
	// progress. Only a chunk that carries reply progress — text,
	// reasoning, a tool-call fragment or a finish reason —
	// restarts the wait: a heartbeat comment, a blank line or an
	// "event:" line proves the connection is alive, not that the
	// model is replying, and must not hold the turn open forever.
	timer := time.NewTimer(firstTokenTimeout)
	defer timer.Stop()
	resetTimer := func(d time.Duration) {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
	}
	started := false
	for {
		select {
		case <-ctx.Done():
			// Cancelled (esc): abort, so the loop reports the
			// turn as cancelled instead of hanging on the read.
			dbg.logf("!! turn end: cancelled (context done: %v)", ctx.Err())
			return Response{}, ctx.Err()
		case <-timer.C:
			// No reply progress for the whole wait: end the turn
			// with what arrived instead of waiting forever. A
			// turn that never got a chunk reports that the
			// provider may still be loading its model. Flush a
			// pending event first, so a chunk the server sent
			// without its closing blank line is not lost; a
			// malformed one is ignored here — the partial reply
			// is still delivered.
			if started {
				dbg.logf("!! timeout fired: idle (%s with no reply progress); delivering partial reply", idleTimeout)
			} else {
				dbg.logf("!! timeout fired: first token (%s with no chunk); delivering partial reply", firstTokenTimeout)
			}
			if _, ferr := flush(); ferr != nil && ferr != io.EOF {
				// ignore: deliver the partial reply anyway
			}
			if !deadline.IsZero() && !started && strings.TrimSpace(out.Text) == "" && len(order) == 0 {
				// Patient mode spent its whole budget with
				// no reply at all: that is a failure, not an
				// empty truncated reply. The retry loop sees
				// the budget is gone and returns this error.
				dbg.logf("!! turn end: wait budget spent with no reply")
				return Response{}, &ProviderError{
					Class:   ClassNetwork,
					Message: fmt.Sprintf("no reply from the server within %s — it may still be loading the model or processing the context", c.WaitBudget.Round(time.Second)),
				}
			}
			out.Truncated = true
			// A tool call left pending when the stream stalls
			// never got its closing boundary: it is
			// incomplete, not executable, even if its
			// arguments look finished already.
			failPendingAsIncomplete()
			if started {
				out.Notice = fmt.Sprintf("Stream stalled: no data for %s — the provider may still be loading. Showing the partial reply.", idleTimeout.Round(time.Second))
			} else {
				out.Notice = fmt.Sprintf("No reply from the provider after %s — it may still be loading the model.", firstTokenTimeout.Round(time.Second))
			}
			return finish()
		case res, ok := <-lines:
			if !ok {
				// The reader is gone without an error result.
				// A [DONE] or a finish reason in the pending
				// event ends the stream cleanly; anything else
				// means it was cut mid-reply — unless a tool
				// call was left pending, which is an
				// incomplete call (reported, never executed)
				// instead of a retried cut stream.
				sawDone := false
				if _, ferr := flush(); ferr == io.EOF {
					sawDone = true
				} else if ferr != nil {
					return Response{}, ferr
				}
				if !sawDone && out.FinishReason == "" {
					if hasPendingToolCalls() {
						dbg.logf("<< turn end: reader closed with a tool call unfinished (text %q) — incomplete tool input", out.Text)
						failPendingAsIncomplete()
						out.Truncated = true
						out.Notice = "Stream ended before the tool call arguments were complete."
						return finish()
					}
					dbg.logf("<< turn end: reader closed without [DONE] or finish reason (text %q) — cut stream", out.Text)
					return Response{}, cutStreamError()
				}
				dbg.logf("<< turn end: reader closed, no error (text %q, finish %q)", out.Text, out.FinishReason)
				return finish()
			}
			if res.err != nil {
				if ctx.Err() != nil {
					dbg.logf("!! turn end: cancelled (context done: %v)", ctx.Err())
					return Response{}, ctx.Err()
				}
				if res.err == io.EOF {
					// The stream ended without [DONE]. A
					// finish reason seen in a chunk counts
					// even without [DONE] (the turn is
					// complete); without one the stream was
					// cut mid-reply and the request is
					// retried from scratch — unless a tool
					// call was left pending, which is an
					// incomplete call (reported, never
					// executed) instead.
					sawDone := false
					if _, ferr := flush(); ferr == io.EOF {
						sawDone = true
					} else if ferr != nil {
						return Response{}, ferr
					}
					if !sawDone && out.FinishReason == "" {
						if hasPendingToolCalls() {
							dbg.logf("<< turn end: EOF with a tool call unfinished (text %q) — incomplete tool input", out.Text)
							failPendingAsIncomplete()
							out.Truncated = true
							out.Notice = "Stream ended before the tool call arguments were complete."
							return finish()
						}
						dbg.logf("<< turn end: EOF without [DONE] or finish reason (text %q) — cut stream", out.Text)
						return Response{}, cutStreamError()
					}
					dbg.logf("<< turn end: EOF (text %q, finish %q)", out.Text, out.FinishReason)
					return finish()
				}
				dbg.logf("!! read error: %v", res.err)
				return Response{}, networkError(res.err, c.BaseURL)
			}
			// Raw trace: every line the server sent, verbatim
			// (a blank line is shown as <blank> so it is
			// visible in the log). The timestamps on these
			// lines are the diagnosis: they show exactly what
			// arrived after the last reply chunk, and when.
			line := strings.TrimRight(res.line, "\r\n")
			if line == "" {
				dbg.logf("<< <blank>")
			} else {
				dbg.logf("<< %s", line)
			}
			switch {
			case strings.HasPrefix(line, "data:"):
				// "data:" or "data: {...}": one space after
				// the colon is the convention, strip exactly
				// one.
				dataLines = append(dataLines, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			case strings.TrimSpace(line) == "":
				progress, err := flush()
				if err == io.EOF {
					dbg.logf("<< turn end: [DONE] (text %q, finish %q)", out.Text, out.FinishReason)
					return finish()
				} else if err != nil {
					return Response{}, err
				}
				if progress {
					if !started {
						started = true
					}
					resetTimer(idleTimeout)
				}
			case strings.HasPrefix(line, ":"):
				// SSE comment (heartbeat): ignore, and do not
				// restart the idle wait — the server is alive,
				// the model is not replying.
			default:
				// "event:" and anything else: the event type
				// does not matter here, the data lines carry
				// the chunk — and on their own they are not
				// reply progress either.
			}
		}
	}
}
