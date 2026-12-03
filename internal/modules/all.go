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
)

// RegisterAll registers every compiled-in module, in order.
// Phase 1: the registry machinery exists but no module is
// compiled in yet — CommandCode registers here in phase 2, and
// the /modules dialog lists nothing until then, exactly like a
// build with no modules.
func RegisterAll(reg *module.Registry) {
	// No modules yet.
}
