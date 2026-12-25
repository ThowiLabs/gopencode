// Package modules is the explicit registry of compiled-in
// modules: one import per module, one Register line per module.
// The core (internal/module, internal/tui) never imports a
// module's package — it only knows the module interfaces, and
// this file is the single place that wires them in.
//
// Removing a module is deleting its package and its import +
// Register line here, then rebuilding: the binary no longer
// contains it (phase 5 verifies this). No build tags per module:
// they would multiply the .exe variants, and the user already
// had several .exe files sharing one version string.
package modules

import (
	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/modules/commandcode"
	"github.com/ThowiLabs/gopencode/internal/modules/llamacpp"
	"github.com/ThowiLabs/gopencode/internal/modules/mcpserver"
	"github.com/ThowiLabs/gopencode/internal/modules/tunnels"
	"github.com/ThowiLabs/gopencode/internal/modules/websearch"
)

// RegisterAll registers every compiled-in module, in order:
// the CommandCode provider, the MCP server, the tunnels
// module, the llama.cpp provider enhancer and the multi-engine
// web search module.
func RegisterAll(reg *module.Registry) {
	commandcode.Register(reg)
	mcpserver.Register(reg)
	tunnels.Register(reg)
	llamacpp.Register(reg)
	websearch.Register(reg)
}
