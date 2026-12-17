package commandcode

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// The /alpha/generate transport (pi's streamCommandCode in
// index.ts, docs/wire-protocol.md): POST the envelope, read the
// NDJSON stream, map it onto what the agent loop understands
// (onDelta per text fragment, onToolCall the moment a call
// completes, Response at the end).
//
// Retries, error classification and stream timeouts mirror
// internal/openai/client.go: a failed attempt is retried from
// scratch, up to 10 retries, with exponential backoff from 2 s
// capped at 10 s per gap and jitter, honouring a Retry-After the
// gateway sent (capped at 15 minutes). Retried failures are rate
// limits (429), provider failures (5xx), network errors and
// streams cut without a terminal event; auth failures (401/403),
// quota and plan failures (402, 403 MODEL_NOT_IN_PLAN), content
// policy, invalid requests and context overflow are not retried.
// OnRetry is called before each retry. A failed attempt's deltas
// were already delivered through onDelta as they arrived, so
// after a mid-reply retry the TUI holds the failed attempt's
// partial text plus the new attempt's: the agent loop drops the
// partial text when it handles the retry event (see OnRetry).
// A stream that stalls (no reply progress for the first-token or
// idle wait) ends with the partial reply and Truncated set,
// instead of hanging forever.

// alphaBaseURL is the gateway base URL (the CLI's --local and
// --staging variants are not relevant here).
const alphaBaseURL = "https://api.commandcode.ai"

// alphaEndpoint is the generate path.
const alphaEndpoint = "/alpha/generate"

// AlphaClient is a module.ChatTransport for /alpha/generate: one
// per turn, built by Provider.NewTransport from the turn's key
// and session id.
type AlphaClient struct {
	apiKey     string
	sessionID  string
	workingDir string
	// zdr sends the strict zero-data-retention header (phase 4:
	// CMD_ZDR=1 or the Advanced setting; the gateway answers
	// 422 cmd_zdr_no_providers when the model has no ZDR
	// upstream).
	zdr bool
	// effort is the requested reasoning depth ("" = the
	// gateway's default): sent as params.reasoning_effort
	// only when the model declares that tier (phase 4).
	effort string
	// baseURL overrides alphaBaseURL (tests only: a fake server).
	baseURL string
	// httpClient overrides http.DefaultClient (tests only).
	httpClient *http.Client
	// onRetry is the retry hook (module.ChatTransport), called
	// before each retry.
	onRetry func(openai.RetryEvent)
	// onReasoning is the live-reasoning hook
	// (module.ChatTransport), called with each
	// reasoning-delta's text as it arrives.
	onReasoning func(string)
	// onToolCallUpdate is the early tool-call hook
	// (module.ChatTransport): Started on tool-input-start,
	// then once per tool-input-delta.
	onToolCallUpdate func(openai.ToolCallUpdateEvent)
	// maxRetries caps the retries of one stream call after the
	// first attempt (opencode: 10). Zero means the default;
	// negative disables retries.
	maxRetries int
	// retryBaseDelay is the first backoff gap (opencode: 2 s).
	// retryMaxDelay caps one backoff gap (opencode: 10 s). Zero
	// means the default. Tests set them small.
	retryBaseDelay time.Duration
	retryMaxDelay  time.Duration
	// noRetryBackoff disables the progressive backoff
	// (TransportOpts.NoRetryBackoff): every retry gap is 0,
	// Retry-After ignored.
	noRetryBackoff bool
	// firstTokenTimeout caps the wait for the first chunk
	// (opencode: 300 s); idleTimeout caps the silence between
	// chunks once started (opencode: 120 s). Zero means the
	// default. Tests set them small.
	firstTokenTimeout time.Duration
	idleTimeout       time.Duration
}

// newAlphaClient builds the transport for a key and turn options.
func newAlphaClient(apiKey string, opts module.TransportOpts) *AlphaClient {
	baseURL := alphaBaseURL
	// Testing hook (mirrors the CLI's --local): point the
	// transport at a fake server instead of the gateway. Only
	// an explicit env var enables it; it is never set by the
	// app itself.
	if override := os.Getenv("COMMANDCODE_BASE_URL"); override != "" {
		baseURL = strings.TrimRight(override, "/")
	}
	return &AlphaClient{
		apiKey:         apiKey,
		sessionID:      opts.SessionID,
		workingDir:     opts.WorkingDir,
		zdr:            opts.ZDR,
		effort:         opts.ReasoningEffort,
		noRetryBackoff: opts.NoRetryBackoff,
		baseURL:        baseURL,
	}
}

// SetOnRetry installs the retry hook (module.ChatTransport).
func (c *AlphaClient) SetOnRetry(fn func(openai.RetryEvent)) {
	c.onRetry = fn
}

// SetOnReasoning installs the live-reasoning hook
// (module.ChatTransport): called with each reasoning-delta's
// text as it arrives.
func (c *AlphaClient) SetOnReasoning(fn func(string)) {
	c.onReasoning = fn
}

// SetOnToolCallUpdate installs the early tool-call hook
// (module.ChatTransport): Started on tool-input-start, then
// once per tool-input-delta that grows the input.
func (c *AlphaClient) SetOnToolCallUpdate(fn func(openai.ToolCallUpdateEvent)) {
	c.onToolCallUpdate = fn
}

// ChatCompletionStream is ChatCompletionStreamWithToolCalls
// without the tool callback.
func (c *AlphaClient) ChatCompletionStream(ctx context.Context, req openai.ChatRequest, onDelta func(string)) (openai.Response, error) {
	return c.ChatCompletionStreamWithToolCalls(ctx, req, onDelta, nil)
}

// ChatCompletionStreamWithToolCalls posts one /alpha/generate
// request and streams the reply, retrying retryable failures
// from scratch like the OpenAI client. Text deltas go to onDelta
// as they arrive; a tool call is delivered through onToolCall
// the moment its input closes in the stream — before the
// terminal event — so the caller can dispatch its execution
// while the stream is still running (opencode's step.ts). A call
// is delivered at most once per request: across retries of the
// same request a call already delivered is not delivered again
// (its key is its id, or name+arguments when it has none), so a
// retried stream cannot double-execute it. A call whose
// arguments are not valid, complete JSON when the stream ends is
// never delivered: it lands in Response.IncompleteToolCalls
// instead (see Response). onToolCall runs on the goroutine
// reading the stream, so it must not block on the stream itself;
// starting a goroutine per call is the intended use. Cancelling
// ctx aborts the request and returns ctx.Err().
func (c *AlphaClient) ChatCompletionStreamWithToolCalls(ctx context.Context, req openai.ChatRequest, onDelta func(string), onToolCall func(openai.ToolCallEvent)) (openai.Response, error) {
	if strings.TrimSpace(c.apiKey) == "" {
		return openai.Response{}, fmt.Errorf("No Command Code API key. Set COMMANDCODE_API_KEY or paste a key in /auth")
	}
	body, err := c.buildRequestBody(req)
	if err != nil {
		return openai.Response{}, err
	}
	maxRetries := c.maxRetries
	if maxRetries == 0 {
		maxRetries = openai.DefaultMaxRetries
	}
	// delivered tracks the tool calls onToolCall already got, so
	// a retried attempt cannot deliver (and execute) the same
	// call twice. It lives for the whole request, across
	// attempts; each attempt still accumulates its own stream
	// from scratch.
	delivered := map[string]bool{}
	for attempt := 0; ; attempt++ {
		resp, err := c.streamOnce(ctx, body, onDelta, onToolCall, delivered)
		if err == nil {
			return resp, nil
		}
		// Cancellation is never retried.
		if ctx.Err() != nil {
			return openai.Response{}, ctx.Err()
		}
		perr, ok := err.(*openai.ProviderError)
		if !ok || !perr.Retryable() || attempt >= maxRetries {
			return openai.Response{}, err
		}
		delay := c.alphaRetryDelay(attempt, perr.RetryAfter)
		if c.onRetry != nil {
			c.onRetry(openai.RetryEvent{Attempt: attempt + 1, Delay: delay, RetryAt: time.Now().Add(delay), Err: perr})
		}
		select {
		case <-ctx.Done():
			return openai.Response{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}

// streamOnce is one POST plus one stream, with no retries: the
// retry loop in ChatCompletionStreamWithToolCalls calls it again
// from scratch after a retryable failure. delivered is the
// request-wide set of tool calls onToolCall already got (see
// ChatCompletionStreamWithToolCalls): a call delivered in an
// earlier attempt is not delivered again.
func (c *AlphaClient) streamOnce(ctx context.Context, body []byte, onDelta func(string), onToolCall func(openai.ToolCallEvent), delivered map[string]bool) (openai.Response, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+alphaEndpoint, bytes.NewReader(body))
	if err != nil {
		return openai.Response{}, alphaNetworkError(err, c.baseURL)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	// The CLI-shaped headers the current gateway expects
	// (commandcode-bridge's fetchGenerate): User-Agent "cli"
	// (Cloudflare answers key-only requests with no User-Agent
	// with 403, error code 1010), the project slug from the
	// working directory, and taste learning off.
	httpReq.Header.Set("User-Agent", "cli")
	httpReq.Header.Set("x-cli-environment", "production")
	httpReq.Header.Set("x-command-code-version", WireVersion)
	httpReq.Header.Set("x-project-slug", projectSlug(c.workingDirOrCwd()))
	httpReq.Header.Set("x-taste-learning", "false")
	httpReq.Header.Set("x-session-id", c.sessionIDOrRandom())
	if c.zdr {
		httpReq.Header.Set("x-cmd-zdr", "1")
	}
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return openai.Response{}, ctx.Err()
		}
		return openai.Response{}, alphaNetworkError(err, c.baseURL)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Classify the failure (auth, rate limit, overload,
		// quota, plan…) so the retry loop and the TUI know
		// what it was; the server's message is kept in the
		// error, truncated.
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		detail = bytes.TrimSpace(detail)
		return openai.Response{}, classifyAlphaError(resp.StatusCode, string(detail), resp.Header)
	}

	// The body is read in a goroutine of its own, one line at a
	// time, so the loop below can watch three things at once: the
	// next line, the stall timer and the caller's context. A
	// plain ReadString here would block the loop's goroutine
	// forever on a server that stops sending but never closes —
	// and the stall timer is what bounds that wait. Closing done
	// (and the body, via the defer above) unblocks the reader
	// right away.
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
	firstTokenTimeout := c.firstTokenTimeout
	if firstTokenTimeout <= 0 {
		firstTokenTimeout = openai.DefaultFirstTokenTimeout
	}
	idleTimeout := c.idleTimeout
	if idleTimeout <= 0 {
		idleTimeout = openai.DefaultIdleTimeout
	}
	parser := &ndjsonParser{}
	lineNumber := 0
	// The stall timer starts generous (a cold gateway may take
	// a while before its first chunk) and shortens to the idle
	// timeout once the reply has started making progress. Only
	// a line that carries reply progress — text, reasoning, a
	// tool-input event, a finish reason — restarts the wait: a
	// heartbeat line or an unknown event proves the connection
	// is alive, not that the model is replying, and must not
	// hold the turn open forever.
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
	toolCallKey := func(call openai.ToolCall) string {
		if call.ID != "" {
			return "id:" + call.ID
		}
		return "args:" + call.Function.Name + "\x00" + call.Function.Arguments
	}
	deliver := func(call *pendingCall) {
		tc := call.toolCall()
		key := toolCallKey(tc)
		if delivered[key] {
			// A retried attempt re-streamed this call: it
			// is already dispatched, do not execute it
			// twice.
			return
		}
		delivered[key] = true
		if onToolCall != nil {
			onToolCall(openai.ToolCallEvent{
				Call:             tc,
				ReasoningContent: parser.reasoning.String(),
			})
		}
	}
	// endOfStream decides the outcome when the body ends: a
	// gateway error event is classified; a terminal event means
	// the completed turn; a tool call left pending is an
	// incomplete call (reported, never executed) instead of a
	// retried cut stream; anything else is a cut stream, retried
	// from scratch.
	endOfStream := func() (openai.Response, error) {
		if parser.err != nil {
			return openai.Response{}, classifyAlphaStreamError(parser.err.Error())
		}
		if parser.sawTerminal {
			return parser.response()
		}
		if parser.hasPendingCalls() {
			parser.failPendingAsIncomplete()
			return parser.responsePartial("Stream ended before the tool call arguments were complete."), nil
		}
		return openai.Response{}, alphaCutStreamError()
	}
	for {
		select {
		case <-ctx.Done():
			// Cancelled (esc): abort, so the loop reports the
			// turn as cancelled instead of hanging on the read.
			return openai.Response{}, ctx.Err()
		case <-timer.C:
			// No reply progress for the whole wait: end the
			// turn with what arrived instead of waiting
			// forever. A tool call left pending when the
			// stream stalls never got its closing boundary:
			// it is incomplete, not executable, even if its
			// arguments look finished already.
			parser.failPendingAsIncomplete()
			var notice string
			if started {
				notice = fmt.Sprintf("Stream stalled: no data for %s — the provider may still be loading. Showing the partial reply.", idleTimeout)
			} else {
				notice = fmt.Sprintf("No reply from the provider after %s — it may still be loading the model.", firstTokenTimeout)
			}
			return parser.responsePartial(notice), nil
		case res, ok := <-lines:
			if !ok {
				// The reader is gone without an error
				// result: the stream ended.
				return endOfStream()
			}
			if res.err != nil {
				if ctx.Err() != nil {
					return openai.Response{}, ctx.Err()
				}
				if res.err == io.EOF {
					// The stream ended. A line without
					// its trailing newline still arrived
					// above (line != ""), so this is a
					// clean end.
					return endOfStream()
				}
				return openai.Response{}, alphaNetworkError(res.err, c.baseURL)
			}
			line := strings.TrimRight(res.line, "\r\n")
			if strings.TrimSpace(line) == "" {
				continue
			}
			lineNumber++
			ev, perr := parseNDJSONLine(strings.TrimSpace(line), lineNumber)
			if perr != nil {
				return openai.Response{}, alphaUnreadableEventError(perr)
			}
			// Reply progress is a chunk carrying text,
			// reasoning, a tool-input event or a finish
			// reason. An event with none of those (start,
			// start-step, an unknown event) is real NDJSON
			// traffic but no reply progress, so it does not
			// restart the idle wait.
			typ, _ := ev["type"].(string)
			progress := false
			switch typ {
			case "text-delta":
				if text, ok := ev["text"].(string); ok && text != "" {
					progress = true
					if onDelta != nil {
						onDelta(text)
					}
				}
			case "reasoning-delta":
				if text, ok := ev["text"].(string); ok && text != "" {
					progress = true
					// Live thinking: report the delta's
					// text as it arrives, like the OpenAI
					// client's OnReasoning.
					if c.onReasoning != nil {
						c.onReasoning(text)
					}
				}
			case "tool-input-start", "tool-input-delta", "tool-input-end", "tool-call":
				progress = true
			case "finish-step", "finish", "error":
				progress = true
			}
			if completed := parser.handleEvent(ev); completed != nil {
				deliver(completed)
			}
			// Early tool call: tool-input-start names the
			// call, tool-input-delta grows its input — the
			// TUI shows it as pending from the first of
			// these, with the partial input so far. The
			// completed call still arrives through
			// onToolCall, exactly once.
			if c.onToolCallUpdate != nil && (typ == "tool-input-start" || typ == "tool-input-delta") {
				if id := toolEventID(ev); id != "" {
					if call, ok := parser.byID[id]; ok && call.name != "" {
						c.onToolCallUpdate(openai.ToolCallUpdateEvent{
							Call: openai.ToolCall{
								ID:   call.id,
								Type: "function",
								Function: openai.FunctionCall{
									Name:      call.name,
									Arguments: call.jsonBuf.String(),
								},
							},
							Started: typ == "tool-input-start",
						})
					}
				}
			}
			if parser.err != nil {
				return openai.Response{}, classifyAlphaStreamError(parser.err.Error())
			}
			if progress {
				started = true
				resetTimer(idleTimeout)
			}
			if parser.sawTerminal {
				return parser.response()
			}
		}
	}
}

// workingDirOrCwd is the session's working directory, or the
// process directory when none was given (a test, or a caller
// without a session) — like pi's process.cwd().
func (c *AlphaClient) workingDirOrCwd() string {
	if c.workingDir != "" {
		return c.workingDir
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		return wd
	}
	return "."
}

// projectSlug is the x-project-slug header: the working
// directory's last path segment, sanitized to the CLI's slug
// charset (commandcode-bridge's slugFromWorkingDir).
func projectSlug(workingDir string) string {
	parts := strings.FieldsFunc(workingDir, func(r rune) bool { return r == '/' || r == '\\' })
	last := "workspace"
	if len(parts) > 0 {
		last = parts[len(parts)-1]
	}
	var b strings.Builder
	for _, r := range last {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	slug := b.String()
	if len(slug) > 80 {
		slug = slug[:80]
	}
	if slug == "" {
		return "workspace"
	}
	return slug
}

// sessionIDOrRandom is the x-session-id header: the turn's
// session id when one was given, else a fresh UUID (pi falls
// back to crypto.randomUUID() the same way).
func (c *AlphaClient) sessionIDOrRandom() string {
	if c.sessionID != "" {
		return c.sessionID
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "gopencode"
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// alphaConfig is the strict config envelope: every field is
// required, so none may be omitted (a missing field 400s with
// the exact missing paths). The values are neutral defaults
// (pi's staticConfig): the gateway splices them into the system
// prompt preamble; they do not affect routing.
type alphaConfig struct {
	WorkingDir    string   `json:"workingDir"`
	Date          string   `json:"date"`
	Environment   string   `json:"environment"`
	Structure     []string `json:"structure"`
	IsGitRepo     bool     `json:"isGitRepo"`
	CurrentBranch string   `json:"currentBranch"`
	MainBranch    string   `json:"mainBranch"`
	GitStatus     string   `json:"gitStatus"`
	RecentCommits []string `json:"recentCommits"`
}

// alphaParams carries the actual request: model, system, the
// ModelMessage history, the declared tools, the output cap and
// stream:true (always — stream:false is rejected with 400).
// ReasoningEffort is params.reasoning_effort (verified against
// the gateway by third-party providers: opencodex PR #1585,
// dsh-commandcode-provider — low/medium/high/xhigh/max, omitted
// when unset so the gateway default applies; "ultra" is rejected
// with 400). It is sent only for a tier the model declares.
type alphaParams struct {
	Model           string       `json:"model"`
	System          string       `json:"system"`
	Messages        []cmdMessage `json:"messages"`
	Tools           []cmdTool    `json:"tools"`
	MaxTokens       int          `json:"max_tokens"`
	Temperature     *float64     `json:"temperature,omitempty"`
	ReasoningEffort *string      `json:"reasoning_effort,omitempty"`
	Stream          bool         `json:"stream"`
}

// alphaRequest is the POST body: { config, memory, taste, skills,
// permissionMode, params }.
type alphaRequest struct {
	Config         alphaConfig `json:"config"`
	Memory         string      `json:"memory"`
	Taste          any         `json:"taste"`
	Skills         any         `json:"skills"`
	PermissionMode string      `json:"permissionMode"`
	Params         alphaParams `json:"params"`
}

// buildRequestBody builds the envelope for a loop request: the
// bare model id, the system prompt (from the leading system
// messages), the ModelMessage history, no tools in phase 2, and
// the output cap — the request's MaxTokens when set, else the
// catalog's max output for the model, else pi's 8192 default.
// The loop always sets MaxTokens (OutputLimit), so the catalog
// fallback rarely applies. Temperature passes through when the
// request sets it. ReasoningEffort is sent as
// params.reasoning_effort only when the model declares that tier:
// an undeclared tier fails the request (400), and a
// non-reasoning model takes no effort at all, so both are left
// to the gateway default instead.
func (c *AlphaClient) buildRequestBody(req openai.ChatRequest) ([]byte, error) {
	system, messages := convertMessages(req.Messages)
	if len(messages) == 0 {
		return nil, fmt.Errorf("no messages to send to Command Code")
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		if info, ok := lookupModel(req.Model); ok && info.Output > 0 {
			maxTokens = info.Output
		} else {
			maxTokens = 8192
		}
	}
	var effort *string
	if c.effort != "" {
		if info, ok := lookupModel(req.Model); ok && info.declaresEffort(c.effort) {
			effort = &c.effort
		}
	}
	workingDir := c.workingDirOrCwd()
	body := alphaRequest{
		Config: alphaConfig{
			WorkingDir:    workingDir,
			Date:          time.Now().Format("2006-01-02"),
			Environment:   "production",
			Structure:     []string{},
			IsGitRepo:     false,
			CurrentBranch: "",
			MainBranch:    "",
			GitStatus:     "",
			RecentCommits: []string{},
		},
		Memory:         "",
		Taste:          nil,
		Skills:         nil,
		PermissionMode: "standard",
		Params: alphaParams{
			Model:           req.Model,
			System:          system,
			Messages:        messages,
			Tools:           convertTools(req.Tools),
			MaxTokens:       maxTokens,
			Temperature:     req.Temperature,
			ReasoningEffort: effort,
			Stream:          true,
		},
	}
	return json.Marshal(body)
}
