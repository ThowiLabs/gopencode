package commandcode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// Plan-aware routing, after yelixir-dev/commandcode-bridge's
// auto mode: inference tries the documented Provider API first
// (POST /provider/v1/chat/completions, the OpenAI-compatible
// wire, through gopencode's internal/openai client) and falls
// back to the CLI's /alpha/generate tunnel when the account's
// plan has no Provider API access. The Go ($1), GOAT ($10) and
// Pro ($20) plans answer the Provider API with 403
// upgrade_required; only the Provider plan ($15) and higher
// are entitled. The bridge probes at startup; a per-turn
// transport instead learns from the first refusal and
// remembers it for the process, so a Go account pays one
// doomed Provider API attempt per run, not one per turn — and
// a plan change mid-run still falls back on the next refusal,
// like the bridge.
//
// What is remembered (process-wide, keyed by a fingerprint of
// the API key, never persisted):
//
//   - upgrade_required: the account has no Provider API
//     access at all; every later request goes straight to
//     /alpha/generate.
//   - MODEL_NOT_IN_PLAN (and model_not_found, for a catalog
//     model the Provider API does not serve): that model only;
//     other models still try the Provider API first.
//
// Failover happens only before visible output (the bridge's
// rule): a plan refusal arrives as the HTTP status, before any
// stream chunk, so in practice nothing was emitted yet — the
// guard exists so a refusal-shaped failure after partial
// output surfaces as the error it is instead of replaying the
// turn on the other wire. Every other failure (auth, quota,
// rate limit, network) propagates unchanged: the openai client
// already retried the retryable ones.
//
// Out of scope, deliberately: the Anthropic
// /provider/v1/messages wire (Claude models are excluded from
// the catalog) and the /provider/v1/responses wire (every
// catalog model advertises /chat/completions).

// routingTransport is the module.ChatTransport Provider.
// NewTransport builds: the Provider API client and the
// /alpha/generate client behind one plan-aware surface.
type routingTransport struct {
	alpha  *AlphaClient
	apiKey string
	// effort is the requested reasoning depth ("" = the
	// gateway's default), sent on either wire only when the
	// model declares that tier.
	effort string
	// zdr sends the x-cmd-zdr header on the Provider API path
	// too (the alpha client carries its own copy).
	zdr bool
	// Hooks, installed on both wires.
	onRetry          func(openai.RetryEvent)
	onReasoning      func(string)
	onToolCallUpdate func(openai.ToolCallUpdateEvent)
}

var _ module.ChatTransport = (*routingTransport)(nil)

// newRoutingTransport builds the routing transport for a key
// and turn options.
func newRoutingTransport(apiKey string, opts module.TransportOpts) *routingTransport {
	return &routingTransport{
		alpha:  newAlphaClient(apiKey, opts),
		apiKey: apiKey,
		effort: opts.ReasoningEffort,
		zdr:    opts.ZDR,
	}
}

// SetOnRetry installs the retry hook on both wires
// (module.ChatTransport).
func (t *routingTransport) SetOnRetry(fn func(openai.RetryEvent)) {
	t.onRetry = fn
	t.alpha.SetOnRetry(fn)
}

// SetOnReasoning installs the live-reasoning hook on both
// wires (module.ChatTransport).
func (t *routingTransport) SetOnReasoning(fn func(string)) {
	t.onReasoning = fn
	t.alpha.SetOnReasoning(fn)
}

// SetOnToolCallUpdate installs the early tool-call hook on
// both wires (module.ChatTransport).
func (t *routingTransport) SetOnToolCallUpdate(fn func(openai.ToolCallUpdateEvent)) {
	t.onToolCallUpdate = fn
	t.alpha.SetOnToolCallUpdate(fn)
}

// ChatCompletionStream is ChatCompletionStreamWithToolCalls
// without the tool callback.
func (t *routingTransport) ChatCompletionStream(ctx context.Context, req openai.ChatRequest, onDelta func(string)) (openai.Response, error) {
	return t.ChatCompletionStreamWithToolCalls(ctx, req, onDelta, nil)
}

// ChatCompletionStreamWithToolCalls routes one request: the
// Provider API first, unless this process already learned the
// account (or this model) is refused there; on a plan refusal
// before any visible output, the same request runs on
// /alpha/generate instead.
func (t *routingTransport) ChatCompletionStreamWithToolCalls(ctx context.Context, req openai.ChatRequest, onDelta func(string), onToolCall func(openai.ToolCallEvent)) (openai.Response, error) {
	if strings.TrimSpace(t.apiKey) == "" {
		return openai.Response{}, fmt.Errorf("No Command Code API key. Set COMMANDCODE_API_KEY or paste a key in /auth")
	}
	if planRefused(t.apiKey, req.Model) {
		return t.alpha.ChatCompletionStreamWithToolCalls(ctx, req, onDelta, onToolCall)
	}
	// Visible-output tracking for the failover guard: text,
	// reasoning, tool calls and tool-call updates all count.
	emitted := false
	delta := onDelta
	if delta != nil {
		delta = func(s string) {
			if s != "" {
				emitted = true
			}
			onDelta(s)
		}
	}
	toolCall := onToolCall
	if toolCall != nil {
		toolCall = func(ev openai.ToolCallEvent) {
			emitted = true
			onToolCall(ev)
		}
	}
	resp, err := t.providerClient(&emitted).ChatCompletionStreamWithToolCalls(ctx, t.providerRequest(req), delta, toolCall)
	if err == nil {
		return resp, nil
	}
	refusal, ok := planRefusal(err)
	if !ok || emitted || ctx.Err() != nil {
		return openai.Response{}, err
	}
	rememberPlanRefusal(t.apiKey, req.Model, refusal)
	return t.alpha.ChatCompletionStreamWithToolCalls(ctx, req, onDelta, onToolCall)
}

// providerRequest is the request as the Provider API takes it:
// the reasoning effort rides in the body (reasoning_effort),
// sent only for a tier the model declares — the same guard
// the alpha envelope applies, because an undeclared tier fails
// the request.
func (t *routingTransport) providerRequest(req openai.ChatRequest) openai.ChatRequest {
	if req.ReasoningEffort == "" && t.effort != "" {
		if info, ok := lookupModel(req.Model); ok && info.declaresEffort(t.effort) {
			req.ReasoningEffort = t.effort
		}
	}
	return req
}

// providerClient builds the Provider API client for one
// request: the internal/openai client pointed at
// {base}/provider/v1, with the alpha client's retry knobs and
// base URL (so tests and the COMMANDCODE_BASE_URL hook steer
// both wires) and the CLI-shaped headers. emitted, when set,
// is marked by the reasoning and tool-call-update hooks so
// the failover guard sees that output.
func (t *routingTransport) providerClient(emitted *bool) *openai.Client {
	c := openai.NewClient(t.alpha.baseURL+"/provider/v1", t.apiKey)
	c.MaxRetries = t.alpha.maxRetries
	c.RetryBaseDelay = t.alpha.retryBaseDelay
	c.RetryMaxDelay = t.alpha.retryMaxDelay
	c.NoRetryBackoff = t.alpha.noRetryBackoff
	c.FirstTokenTimeout = t.alpha.firstTokenTimeout
	c.IdleTimeout = t.alpha.idleTimeout
	base := http.DefaultTransport
	if t.alpha.httpClient != nil && t.alpha.httpClient.Transport != nil {
		base = t.alpha.httpClient.Transport
	}
	c.HTTPClient = &http.Client{Transport: cliHeaderTransport{base: base, zdr: t.zdr}}
	c.OnRetry = t.onRetry
	if t.onReasoning != nil {
		onReasoning := t.onReasoning
		c.OnReasoning = func(s string) {
			if s != "" && emitted != nil {
				*emitted = true
			}
			onReasoning(s)
		}
	}
	if t.onToolCallUpdate != nil {
		onUpdate := t.onToolCallUpdate
		c.OnToolCallUpdate = func(ev openai.ToolCallUpdateEvent) {
			if emitted != nil {
				*emitted = true
			}
			onUpdate(ev)
		}
	}
	return c
}

// cliHeaderTransport adds the CLI-shaped headers the gateway
// expects on Provider API calls: User-Agent "cli" (Cloudflare
// answers key-only requests with no User-Agent with 403, error
// code 1010 — the same reason FetchModels sends it) and
// x-cmd-zdr when zero data retention is on (the bridge sends
// it on Provider API requests too).
type cliHeaderTransport struct {
	base http.RoundTripper
	zdr  bool
}

func (t cliHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("User-Agent", "cli")
	if t.zdr {
		clone.Header.Set("x-cmd-zdr", "1")
	}
	return t.base.RoundTrip(clone)
}

// planRefusalKind is which refusal the Provider API answered.
type planRefusalKind int

const (
	// refusalNoAPIAccess: 403 upgrade_required — the plan has
	// no Provider API access at all (Go/GOAT/Pro).
	refusalNoAPIAccess planRefusalKind = iota
	// refusalModel: 403 MODEL_NOT_IN_PLAN, or 404
	// model_not_found for a model the Provider API does not
	// serve — this model only.
	refusalModel
)

// planRefusal classifies a Provider API failure as a plan
// refusal the alpha tunnel can serve, or not. The codes are
// read from the error body the openai client kept; a substring
// check backs the structured read up, because the gateway's
// error shape is not a documented contract.
func planRefusal(err error) (planRefusalKind, bool) {
	perr, ok := err.(*openai.ProviderError)
	if !ok {
		return 0, false
	}
	codes := alphaErrorCodes(perr.Body, perr.Message)
	body := strings.ToLower(perr.Body)
	switch {
	case perr.Status == http.StatusForbidden &&
		(hasAlphaCode(codes, "upgrade_required") || strings.Contains(body, "upgrade_required")):
		return refusalNoAPIAccess, true
	case perr.Status == http.StatusForbidden &&
		(hasAlphaCode(codes, "model_not_in_plan") || strings.Contains(body, "model_not_in_plan")):
		return refusalModel, true
	case perr.Status == http.StatusNotFound && hasAlphaCode(codes, "model_not_found"):
		return refusalModel, true
	}
	return 0, false
}

// The remembered refusals, process-wide: transports are built
// per turn, so the memory cannot live on the transport. Keyed
// by a fingerprint of the API key — the key itself is never
// stored — so switching accounts re-probes.
var (
	planMu           sync.Mutex
	planNoAPIAccess  = map[string]bool{}
	planModelRefused = map[string]bool{}
)

// keyFingerprint identifies an account for the plan memory
// without keeping the key.
func keyFingerprint(apiKey string) string {
	sum := sha256.Sum256([]byte(apiKey))
	return hex.EncodeToString(sum[:])
}

// planRefused reports whether this process already learned
// the Provider API refuses this account, or this model on it.
func planRefused(apiKey, model string) bool {
	fp := keyFingerprint(apiKey)
	planMu.Lock()
	defer planMu.Unlock()
	return planNoAPIAccess[fp] || planModelRefused[fp+"\x00"+model]
}

// rememberPlanRefusal records a refusal: account-wide for
// upgrade_required, per model otherwise.
func rememberPlanRefusal(apiKey, model string, kind planRefusalKind) {
	fp := keyFingerprint(apiKey)
	planMu.Lock()
	defer planMu.Unlock()
	if kind == refusalNoAPIAccess {
		planNoAPIAccess[fp] = true
	} else {
		planModelRefused[fp+"\x00"+model] = true
	}
}

// resetPlanMemory clears the remembered refusals (tests only:
// each test starts from an unprobed account).
func resetPlanMemory() {
	planMu.Lock()
	defer planMu.Unlock()
	planNoAPIAccess = map[string]bool{}
	planModelRefused = map[string]bool{}
}
