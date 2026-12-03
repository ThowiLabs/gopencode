// Package commandcode is the Command Code provider module: a
// static Go port of safzanpirani/pi-commandcode-provider (MIT),
// talking to the CLI's own POST /alpha/generate endpoint. No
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
// (plus the Laguna default, which pi does not list) in the same
// field meanings — id, display name, reasoning flag, input kinds,
// context window and max output in tokens. "free" mirrors pi's
// ZERO_COST: pi reports $0 for every model; the Go plan still
// debits credits with per-model multipliers, so this is not a
// promise of zero cost (see README.md).
type catalogModel struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Reasoning bool    `json:"reasoning"`
	Input    []string `json:"input"`
	Context  int      `json:"context"`
	Output   int      `json:"output"`
	Free     bool     `json:"free"`
}

// reasoningEfforts are the selectable reasoning variants for a
// reasoning model (plan §4). Pi's index.ts carries no per-model
// effort list — the CLI exposes these levels — so every reasoning
// model offers the same set; the wire carries no effort field in
// phase 2 (the gateway's own default applies) and phase 4 makes
// the choice selectable.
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
// error; see loadCatalog).
func catalogModels() []catalogModel {
	models, _ := loadCatalog()
	return models
}

// toModelInfo converts a catalog entry to the core's ModelInfo:
// the catalog's context/output feed ContextWindowFor/OutputLimit,
// so the scaled compaction works without touching it. Every
// catalog model supports tool calls (the CLI sends tools for all
// of them); image input is recorded in the catalog but gopencode
// sends text only.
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
		info.ReasoningEfforts = append([]string(nil), reasoningEfforts...)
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
