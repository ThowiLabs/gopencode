// Request parameters and output limits, mirroring opencode's
// packages/ai/src/schema/options.ts (GenerationOptions) and
// packages/core/src/session/model-request.ts (outputLimit).
//
// Opencode sends none of the sampling knobs unless they are
// configured: temperature, top_p, the penalties, seed, stop and
// reasoning_effort are all optional, and a request that leaves
// them unset omits them. gopencode does the same — every knob
// below is optional and omitted when unset, so the request the
// agent loop sends today is unchanged.
//
// max_tokens is different: opencode always sends it. The value
// comes from the model's catalog limit, fitted to the room the
// prompt leaves in the context window.
package openai

import "math"

// Output token limits, from model-request.ts.
const (
	// OutputTokenFallback is used when the catalog has no output
	// limit for the model.
	OutputTokenFallback = 32_000
	// OutputTokenMax: no reply needs more, however much the
	// model allows.
	OutputTokenMax = 256_000
	// OutputTokenMin: never ask for less; only reachable with
	// automatic compaction off, since compaction keeps the
	// window from filling this far.
	OutputTokenMin = 1_024
)

// windowHeadroom is the share of the context window a turn
// leaves unused when its output limit is fitted to the room
// left: providers count a few tokens more than we do (chat
// template, tool schemas), and strict ones reject input plus
// output past the window.
const windowHeadroom = 0.01

// estimateError is the margin on the estimated prompt size:
// prompt text is estimated at about 4 characters per token,
// which can run low on dense text such as code.
const estimateError = 0.15

// ModelLimits carries a model's catalog limits (context window
// and max output tokens). gopencode's model catalog (the /v1/models
// lists in internal/tui/provider.go) carries no limits today, so
// a nil *ModelLimits — or a zero field — means "unknown" and the
// fallback applies. When the catalog grows limits (for example a
// models endpoint that reports context_length), the agent loop
// passes them in ChatRequest.ModelLimits.
type ModelLimits struct {
	// Context is the model's context window in tokens, 0 when
	// unknown.
	Context int
	// Output is the model's max output tokens, 0 when unknown.
	Output int
}

// InputTokens is the prompt size, measured by the provider or
// estimated. The output limit leaves room for it.
type InputTokens struct {
	// Measured prompt tokens (from usage, when the provider
	// reported them).
	Measured int
	// Estimated prompt tokens (from a character estimate).
	Estimated int
}

// OutputLimit is the default output limit for a model: the
// catalog limit (or the 32k fallback), capped at 256k, fitted to
// the room the prompt leaves in the context window when the
// window is known — the room keeps 1% headroom and never drops
// below 1k. It mirrors opencode's outputLimit.
func OutputLimit(limits *ModelLimits, input *InputTokens) int {
	requested := OutputTokenFallback
	if limits != nil && limits.Output > 0 {
		requested = limits.Output
	}
	if requested > OutputTokenMax {
		requested = OutputTokenMax
	}
	if limits == nil || input == nil || limits.Context <= 0 {
		return requested
	}
	return min(requested, OutputRoom(limits.Context, input))
}

// OutputRoom is the output budget the prompt leaves in a known
// context window: the window minus 1% headroom minus the prompt
// (measured, plus the estimate with its error margin), never
// below OutputTokenMin and never capped above. A detected
// llama.cpp server gets this whole room as max_tokens: there is
// no per-token bill to protect, reasoning tokens count against
// the budget, and the 32k fallback cap only truncates a local
// reasoning model mid-thought when the server's context allows
// far more. The room never exceeds the window, so the request
// still fits the server's real context.
func OutputRoom(window int, input *InputTokens) int {
	room := int(float64(window)*(1-windowHeadroom))
	if input != nil {
		room -= input.Measured +
			int(math.Ceil(float64(input.Estimated)*(1+estimateError)))
	}
	return max(OutputTokenMin, room)
}
