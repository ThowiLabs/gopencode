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
// (onDelta per text fragment, Response at the end).
//
// Phase 2: text + reasoning only — no tools are declared (see
// convertTools), no retries, no error classification, no stream
// timeouts beyond ctx: those arrive in phase 3, which also wires
// onToolCall delivery. A failed HTTP status returns pi's plain
// "Command Code <status>: <detail>" error; a stream that ends
// without a terminal event is an error, not a partial success.

// alphaBaseURL is the gateway base URL (the CLI's --local and
// --staging variants are not relevant here).
const alphaBaseURL = "https://api.commandcode.ai"

// alphaEndpoint is the generate path.
const alphaEndpoint = "/alpha/generate"

// AlphaClient is a module.ChatTransport for /alpha/generate: one
// per turn, built by Provider.NewTransport from the turn's key
// and session id.
type AlphaClient struct {
	apiKey    string
	sessionID string
	workingDir string
	// zdr sends the strict zero-data-retention header (phase 4:
	// CMD_ZDR=1 / setting; always false in phase 2).
	zdr bool
	// baseURL overrides alphaBaseURL (tests only: a fake server).
	baseURL string
	// httpClient overrides http.DefaultClient (tests only).
	httpClient *http.Client
	// onRetry is the retry hook (module.ChatTransport). Phase 2
	// never retries, so it is stored but never called; phase 3
	// calls it before each retry.
	onRetry func(openai.RetryEvent)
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
		apiKey:     apiKey,
		sessionID:  opts.SessionID,
		workingDir: opts.WorkingDir,
		baseURL:    baseURL,
	}
}

// SetOnRetry installs the retry hook (module.ChatTransport).
func (c *AlphaClient) SetOnRetry(fn func(openai.RetryEvent)) {
	c.onRetry = fn
}

// ChatCompletionStream is ChatCompletionStreamWithToolCalls
// without the tool callback.
func (c *AlphaClient) ChatCompletionStream(ctx context.Context, req openai.ChatRequest, onDelta func(string)) (openai.Response, error) {
	return c.ChatCompletionStreamWithToolCalls(ctx, req, onDelta, nil)
}

// ChatCompletionStreamWithToolCalls posts one /alpha/generate
// request and streams the reply. Text deltas go to onDelta as
// they arrive; tool calls (none are declared in phase 2, so none
// arrive) are collected into the returned Response — onToolCall
// is not invoked in this phase (phase 3 delivers each call the
// moment it completes). Cancelling ctx aborts the request and
// returns ctx.Err().
func (c *AlphaClient) ChatCompletionStreamWithToolCalls(ctx context.Context, req openai.ChatRequest, onDelta func(string), onToolCall func(openai.ToolCallEvent)) (openai.Response, error) {
	if strings.TrimSpace(c.apiKey) == "" {
		return openai.Response{}, fmt.Errorf("No Command Code API key. Set COMMANDCODE_API_KEY or paste a key in /auth")
	}
	body, err := c.buildRequestBody(req)
	if err != nil {
		return openai.Response{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+alphaEndpoint, bytes.NewReader(body))
	if err != nil {
		return openai.Response{}, fmt.Errorf("could not reach %s: %w", c.baseURL, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpReq.Header.Set("x-cli-environment", "production")
	httpReq.Header.Set("x-command-code-version", WireVersion)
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
		return openai.Response{}, fmt.Errorf("could not reach %s: %w", c.baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Phase 2: pi's plain error shape. Phase 3 classifies
		// it (auth/quota/plan/rate-limit/overload) like
		// internal/openai/errors.go.
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		detail = bytes.TrimSpace(detail)
		if len(detail) > 0 {
			return openai.Response{}, fmt.Errorf("Command Code %d: %s", resp.StatusCode, string(detail))
		}
		return openai.Response{}, fmt.Errorf("Command Code %d: %s", resp.StatusCode, resp.Status)
	}
	parser := &ndjsonParser{}
	reader := bufio.NewReader(resp.Body)
	lineNumber := 0
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			lineNumber++
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				ev, perr := parseNDJSONLine(trimmed, lineNumber)
				if perr != nil {
					return openai.Response{}, perr
				}
				// Text deltas stream to the TUI as they
				// arrive (empty fragments skipped, like the
				// OpenAI client); the parser accumulates the
				// full reply for the Response.
				if typ, _ := ev["type"].(string); typ == "text-delta" {
					if text, ok := ev["text"].(string); ok && text != "" && onDelta != nil {
						onDelta(text)
					}
				}
				parser.handleEvent(ev)
				if parser.err != nil {
					return openai.Response{}, parser.err
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			if ctx.Err() != nil {
				return openai.Response{}, ctx.Err()
			}
			return openai.Response{}, fmt.Errorf("could not read Command Code stream: %w", err)
		}
	}
	return parser.response()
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
type alphaParams struct {
	Model       string       `json:"model"`
	System      string       `json:"system"`
	Messages    []cmdMessage `json:"messages"`
	Tools       []cmdTool    `json:"tools"`
	MaxTokens   int          `json:"max_tokens"`
	Temperature *float64     `json:"temperature,omitempty"`
	Stream      bool         `json:"stream"`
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
// request sets it. ReasoningEffort has no wire field in pi's
// envelope (phase 2: the gateway's own default applies); it is
// deliberately not sent anywhere.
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
	workingDir := c.workingDir
	if workingDir == "" {
		// No working directory was given (a test, or a caller
		// without a session): the process directory, like pi's
		// process.cwd().
		if wd, err := os.Getwd(); err == nil && wd != "" {
			workingDir = wd
		} else {
			workingDir = "."
		}
	}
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
			Model:       req.Model,
			System:      system,
			Messages:    messages,
			Tools:       convertTools(req.Tools),
			MaxTokens:   maxTokens,
			Temperature: req.Temperature,
			Stream:      true,
		},
	}
	return json.Marshal(body)
}
