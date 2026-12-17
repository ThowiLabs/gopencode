// Package commandcode is the Command Code provider module: a
// static Go port of safzanpirani/pi-commandcode-provider (MIT),
// with plan-aware routing after commandcode-bridge's auto mode
// (routing.go): the Provider API first, the CLI's own POST
// /alpha/generate tunnel for plans without API access. No
// command-code CLI is installed, no ~/.commandcode/auth.json is
// read, no external binary runs — only a user_... key from
// Studio, via the COMMANDCODE_API_KEY env var or pasted in /auth.
package commandcode

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/ThowiLabs/gopencode/internal/module"
)

//go:embed models.json
var embeddedModelsJSON []byte

// catalogModel is one entry of models.json: the pi MODELS array
// (plus the three Go-plan free models, which pi does not list)
// in the same field meanings — id, display name, reasoning flag,
// input kinds, context window and max output in tokens. "free"
// mirrors pi's ZERO_COST: pi reports $0 for every model; the Go
// plan still debits credits with per-model multipliers, so this
// is not a promise of zero cost (see README.md). The three Go
// free models carry " (go)" in their display name and their own
// reasoning tiers in "efforts" (commandcode.ai model pages:
// Beam 1.05M context / 131072 max output, Flint 262K / 235929,
// Glyph 256K / 256000 — the refresh replaces them with
// server-declared values at runtime).
type catalogModel struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Reasoning bool     `json:"reasoning"`
	Input     []string `json:"input"`
	Context   int      `json:"context"`
	Output    int      `json:"output"`
	Free      bool     `json:"free"`
	// Efforts is the model's reasoning tiers: from the embedded
	// catalog (models.json "efforts") when the entry declares
	// them, else set by a catalog refresh (refresh.go); nil
	// means the shared reasoningEfforts list. A non-nil empty
	// list means the server declared no tiers for it.
	Efforts []string `json:"efforts,omitempty"`
}

// reasoningEfforts are the selectable reasoning variants for a
// reasoning model (plan §4). Pi's index.ts carries no per-model
// effort list — the CLI exposes these levels — so a reasoning
// model with no per-model list in the catalog offers this set
// until the catalog refresh (phase 4) replaces it with the
// server-declared reasoningEfforts from GET /provider/v1/models.
// The effort is sent as params.reasoning_effort (verified
// against the gateway by third-party providers); a tier the
// model does not declare is never sent, because the gateway
// rejects it with 400.
var reasoningEfforts = []string{"low", "medium", "high", "xhigh", "max"}

var (
	catalogOnce sync.Once
	catalog     []catalogModel
	catalogErr  error
)

// loadCatalog parses and validates the embedded catalog once:
// unique ids, context > 0, output > 0, and no duplicates after
// toConfigKey (lowercased, after the "/") — the same rule the
// plan's validation requires. A broken embedded catalog is a
// build-time bug: Models() then returns nothing and the provider
// never registers a model, instead of the app crashing.
func loadCatalog() ([]catalogModel, error) {
	catalogOnce.Do(func() {
		var models []catalogModel
		if err := json.Unmarshal(embeddedModelsJSON, &models); err != nil {
			catalogErr = fmt.Errorf("commandcode: embedded catalog is not valid JSON: %w", err)
			return
		}
		seenID := map[string]bool{}
		seenKey := map[string]bool{}
		for _, m := range models {
			if m.ID == "" {
				catalogErr = fmt.Errorf("commandcode: embedded catalog has a model with an empty id")
				return
			}
			if m.Name == "" {
				catalogErr = fmt.Errorf("commandcode: embedded catalog model %q has no name", m.ID)
				return
			}
			if m.Context <= 0 {
				catalogErr = fmt.Errorf("commandcode: embedded catalog model %q has no context window", m.ID)
				return
			}
			if m.Output <= 0 {
				catalogErr = fmt.Errorf("commandcode: embedded catalog model %q has no output limit", m.ID)
				return
			}
			if seenID[m.ID] {
				catalogErr = fmt.Errorf("commandcode: embedded catalog duplicates model id %q", m.ID)
				return
			}
			seenID[m.ID] = true
			key := toConfigKey(m.ID)
			if seenKey[key] {
				catalogErr = fmt.Errorf("commandcode: embedded catalog duplicates config key %q (model %q)", key, m.ID)
				return
			}
			seenKey[key] = true
		}
		catalog = models
	})
	return catalog, catalogErr
}

// toConfigKey is pi's config key for a model id: lowercased, the
// part after the "/".
func toConfigKey(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	return strings.ToLower(id)
}

// catalogModels returns the validated embedded catalog (empty on
// error; see loadCatalog) — or the refreshed catalog when a
// server refresh has applied (refresh.go).
func catalogModels() []catalogModel {
	refreshedMu.RLock()
	if refreshedCatalog != nil {
		defer refreshedMu.RUnlock()
		return refreshedCatalog
	}
	refreshedMu.RUnlock()
	models, _ := loadCatalog()
	return models
}

// toModelInfo converts a catalog entry to the core's ModelInfo:
// the catalog's context/output feed ContextWindowFor/OutputLimit,
// so the scaled compaction works without touching it. Every
// catalog model supports tool calls (the CLI sends tools for all
// of them). Image input is sent to the model when the turn
// carries attached images; a model without vision fails the turn
// with the provider's error (opencode behaves the same way — it
// sends the image parts and lets the provider reject them).
func toModelInfo(m catalogModel) module.ModelInfo {
	info := module.ModelInfo{
		ID:            m.ID,
		Name:          m.Name,
		ContextWindow: m.Context,
		MaxOutput:     m.Output,
		ToolCall:      true,
		Reasoning:     m.Reasoning,
		Free:          m.Free,
	}
	if m.Reasoning {
		if m.Efforts != nil {
			info.ReasoningEfforts = append([]string(nil), m.Efforts...)
		} else {
			info.ReasoningEfforts = append([]string(nil), reasoningEfforts...)
		}
	}
	return info
}

// lookupModel returns the catalog entry for a bare model id
// ("deepseek/deepseek-v4-pro"), or false when the catalog has no
// such model.
func lookupModel(id string) (catalogModel, bool) {
	for _, m := range catalogModels() {
		if m.ID == id {
			return m, true
		}
	}
	return catalogModel{}, false
}

// declaresEffort reports whether the model offers this reasoning
// tier: only reasoning models do, and only the tiers in their
// list (the server-declared list after a catalog refresh, else
// the shared list). The transport sends params.reasoning_effort
// only for a declared tier.
func (m catalogModel) declaresEffort(effort string) bool {
	if !m.Reasoning {
		return false
	}
	list := reasoningEfforts
	if m.Efforts != nil {
		list = m.Efforts
	}
	for _, e := range list {
		if e == effort {
			return true
		}
	}
	return false
}
