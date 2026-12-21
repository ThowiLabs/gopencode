// Package llamacpp makes a llama.cpp server a first-class
// provider in gopencode, with nothing for the user to
// configure: a custom provider whose endpoint answers like
// llama.cpp is detected automatically (GET /props) and every
// turn on it gets the patient wait, prompt-cache affinity,
// exact token counting and a loading state in the strip.
//
// It is a module like any other (the golden rule): deleting
// this folder and its line in internal/modules/all.go leaves
// the CLI compiling and working — custom providers then speak
// plain OpenAI-compatible wire with the normal timeouts, and
// nothing in the core references llama.cpp beyond the generic
// provider-enhancer seam (internal/module/enhance.go) and the
// persisted detection flag on the provider entry.
package llamacpp

import "github.com/ThowiLabs/gopencode/internal/module"

// ModuleID is the module's stable id (settings.json
// modules.disabled).
const ModuleID = "llamacpp"

// Register adds the llama.cpp enhancer module to the registry.
func Register(reg *module.Registry) {
	_ = reg.Register(New())
}

// Module is the llama.cpp provider enhancer
// (module.ProviderEnhancerModule). It holds the small caches
// the shaping needs across turns: each server's slot count
// (learned by the /props probe) and exact token counts.
type Module struct {
	state *state
}

// sharedState is the one cache set every module instance
// uses: the probe runs through short-lived registries (the
// providers CLI, background refresh) while turns enhance
// through the TUI's registry, and the slot count the probe
// learned must still be there when a turn asks for its slot.
var sharedState = newState()

// New builds the module over the shared caches.
func New() *Module {
	return &Module{state: sharedState}
}

var _ module.ProviderEnhancerModule = (*Module)(nil)

func (m *Module) ID() string      { return ModuleID }
func (m *Module) Name() string    { return "llama.cpp" }
func (m *Module) Version() string { return "1" }
