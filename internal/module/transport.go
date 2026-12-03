// Package module is the core side of gopencode's module system.
//
// A module is a self-contained Go package (internal/modules/<name>)
// that registers providers, tools or commands through the small
// interfaces here. The core never imports a module's details: it
// only knows these interfaces, and the explicit registry in
// internal/modules/all.go wires the modules in (one import per
// module). Everything is compiled into the single static binary:
// there is no dynamic loading, no .so, no WASM, no external
// process.
//
// The first interface is the chat transport: the streaming surface
// the agent loop needs from a provider. The OpenAI-compatible
// client (internal/openai) satisfies it, and a module's own
// transport (for example CommandCode's /alpha/generate client)
// satisfies it too, so the loop never learns which wire a model
// speaks.
package module

import (
	"context"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// The OpenAI-compatible client is a ChatTransport: the agent
// loop, title generation, compaction and the tool executor all
// take the interface, so a module transport can be dropped in
// without touching them.
var _ ChatTransport = (*openai.Client)(nil)

// ChatTransport is the streaming chat surface the agent loop
// drives: the two streaming calls of the OpenAI-compatible
// client, plus the retry hook the loop installs to show
// "Retrying in Ns (attempt N)…" while a retry backs off.
//
// A transport is built per turn (see tui.clientForProvider), so
// it may carry per-turn state such as a session id.
type ChatTransport interface {
	// ChatCompletionStream posts a streaming chat completion and
	// calls onDelta with each text fragment as it arrives.
	ChatCompletionStream(ctx context.Context, req openai.ChatRequest, onDelta func(string)) (openai.Response, error)
	// ChatCompletionStreamWithToolCalls is ChatCompletionStream
	// with one addition: onToolCall is invoked for every tool
	// call the moment it is complete in the stream, without
	// waiting for [DONE].
	ChatCompletionStreamWithToolCalls(ctx context.Context, req openai.ChatRequest, onDelta func(string), onToolCall func(openai.ToolCallEvent)) (openai.Response, error)
	// SetOnRetry installs the hook called before each retry of
	// a failed attempt.
	SetOnRetry(func(openai.RetryEvent))
	// SetOnReasoning installs the hook called with each
	// reasoning delta's text as it arrives in the stream, so
	// the TUI can show the model's thinking live instead of
	// only at the end of the round.
	SetOnReasoning(func(string))
	// SetOnToolCallUpdate installs the hook called for every
	// tool-call fragment once the call has a name: Started on
	// the first fragment that names it, then once per fragment
	// that grows its arguments. The completed call still
	// arrives through onToolCall, exactly once.
	SetOnToolCallUpdate(func(openai.ToolCallUpdateEvent))
}
