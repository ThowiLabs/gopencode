package commandcode

import (
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func TestCatalogLoads(t *testing.T) {
	models, err := loadCatalog()
	if err != nil {
		t.Fatalf("loadCatalog: %v", err)
	}
	if len(models) != 62 {
		t.Fatalf("catalog has %d models, want 62 (59 pi + 3 Go free)", len(models))
	}
	// The default model is first: a fresh install with no saved
	// selection starts on it.
	if models[0].ID != DefaultModelID {
		t.Fatalf("first catalog model = %q, want the default %q", models[0].ID, DefaultModelID)
	}
	seenID := map[string]bool{}
	seenKey := map[string]bool{}
	for _, m := range models {
		if m.ID == "" || m.Name == "" {
			t.Fatalf("catalog model missing id/name: %+v", m)
		}
		if m.Context <= 0 {
			t.Fatalf("model %q has context %d, want > 0", m.ID, m.Context)
		}
		if m.Output <= 0 {
			t.Fatalf("model %q has output %d, want > 0", m.ID, m.Output)
		}
		if seenID[m.ID] {
			t.Fatalf("duplicate id %q", m.ID)
		}
		seenID[m.ID] = true
		key := toConfigKey(m.ID)
		if seenKey[key] {
			t.Fatalf("duplicate config key %q (model %q)", key, m.ID)
		}
		seenKey[key] = true
	}
}

func TestCatalogMatchesPi(t *testing.T) {
	// Spot-check the values against pi's MODELS (index.ts,
	// commit 8d59a6ea): the code wins over the README table
	// where they differ (DeepSeek max out is 131072, not 128K).
	cases := map[string]struct {
		context, output int
		reasoning       bool
	}{
		"deepseek/deepseek-v4.1-flash":        {1000000, 131072, true},
		"deepseek/deepseek-v4-flash-fast":     {1000000, 131072, true},
		"Qwen/Qwen3.8-Max":                    {1000000, 131072, true},
		"Qwen/Qwen3.8-27B":                    {262144, 131072, true},
		"z-ai/glm-5.3-flash":                  {1000000, 131072, true},
		"moonshotai/Kimi-K3.1-Pro":            {1000000, 65536, true},
		"minimax/minimax-m3.1-flash":          {1000000, 131072, true},
		"xiaomi/mimo-v2.6-pro":                {1000000, 131072, true},
		"inclusionai/ling-3.1-flash":          {262144, 65536, true},
		"mistral/mistral-large-4":             {524288, 131072, true},
		"reflection/beam-contributor:free":    {1048576, 131072, true},
		"recursive/flint-v1.1:free":           {262144, 235929, true},
		"stealth/glyph-cluster:free":          {256000, 256000, true},
		"moonshotai/Kimi-K2.7-Code":           {256000, 65536, true},
		"moonshotai/Kimi-K2.7-Code-Highspeed": {262000, 65536, true},
		"moonshotai/Kimi-K2.6":                {256000, 65536, false},
		"zai-org/GLM-5.2-Fast":                {1000000, 65536, false},
		"zai-org/GLM-5.1":                     {200000, 32768, true},
		"tencent/Hy3":                         {262144, 65536, true},
		"thinkingmachines/inkling":            {256000, 65536, true},
	}
	for id, want := range cases {
		m, ok := lookupModel(id)
		if !ok {
			t.Fatalf("lookupModel(%q) not found", id)
		}
		if m.Context != want.context || m.Output != want.output || m.Reasoning != want.reasoning {
			t.Fatalf("model %q = ctx %d out %d reasoning %v, want %d %d %v",
				id, m.Context, m.Output, m.Reasoning, want.context, want.output, want.reasoning)
		}
	}
	// The dead Laguna S 2.1 free model (free tier ended
	// 2026-11-04) is gone; the three Go-plan free models are in.
	if _, ok := lookupModel("poolside/laguna-s-2.1-free"); ok {
		t.Fatal("dead Laguna model still in the catalog")
	}
	if _, ok := lookupModel("claude-sonnet-4-6"); ok {
		t.Fatal("proprietary model in the catalog: pi omits them on purpose")
	}
}

// TestGoFreeModels: the three Go-plan free models (Beam, Flint,
// Glyph) are in the catalog, marked Free, labelled " (go)" in
// the display name, with the published limits and the reasoning
// tiers from the CommandCode model pages.
func TestGoFreeModels(t *testing.T) {
	cases := map[string]struct {
		name    string
		context int
		output  int
		efforts string
	}{
		"reflection/beam-contributor:free": {"Beam 1.0 Contributor (go)", 1048576, 131072, "low,medium,high,xhigh,max"},
		"recursive/flint-v1.1:free":        {"Flint 1.1 (go)", 262144, 235929, "low,medium,high"},
		"stealth/glyph-cluster:free":       {"Glyph Cluster (go)", 256000, 256000, "low,medium,high,xhigh"},
	}
	for id, want := range cases {
		m, ok := lookupModel(id)
		if !ok {
			t.Fatalf("lookupModel(%q) not found", id)
		}
		if m.Name != want.name || !m.Free {
			t.Fatalf("model %q = name %q free %v, want %q free true", id, m.Name, m.Free, want.name)
		}
		if m.Context != want.context || m.Output != want.output || !m.Reasoning {
			t.Fatalf("model %q = ctx %d out %d reasoning %v, want %d %d true",
				id, m.Context, m.Output, m.Reasoning, want.context, want.output)
		}
		info := toModelInfo(m)
		if got := strings.Join(info.ReasoningEfforts, ","); got != want.efforts {
			t.Fatalf("model %q efforts = %q, want %q", id, got, want.efforts)
		}
		if !m.declaresEffort("low") || m.declaresEffort("ultra") {
			t.Fatalf("model %q declares low=%v ultra=%v, want true/false",
				id, m.declaresEffort("low"), m.declaresEffort("ultra"))
		}
	}
	// Flint offers no xhigh/max and Glyph no max, even though
	// the shared list has them: the embedded tiers win.
	if m, _ := lookupModel("recursive/flint-v1.1:free"); m.declaresEffort("xhigh") {
		t.Error("Flint declares xhigh, want only low/medium/high")
	}
	if m, _ := lookupModel("stealth/glyph-cluster:free"); m.declaresEffort("max") {
		t.Error("Glyph declares max, want only low/medium/high/xhigh")
	}
}

func TestProviderModels(t *testing.T) {
	p := Provider{}
	if p.ID() != "commandcode" || p.Name() != "Command Code" || p.Version() != WireVersion {
		t.Fatalf("provider = %s/%s/%s, want commandcode/Command Code/%s", p.ID(), p.Name(), p.Version(), WireVersion)
	}
	if p.Transport() != "alpha-generate" {
		t.Fatalf("transport = %q, want alpha-generate", p.Transport())
	}
	models := p.Models()
	if len(models) != 62 {
		t.Fatalf("Models() = %d, want 62", len(models))
	}
	if models[0].ID != DefaultModelID {
		t.Fatalf("Models()[0] = %q, want the default %q", models[0].ID, DefaultModelID)
	}
	for _, m := range models {
		if m.ContextWindow <= 0 || m.MaxOutput <= 0 {
			t.Fatalf("model %q has no limits: %+v", m.ID, m)
		}
		if !m.ToolCall {
			t.Fatalf("model %q has ToolCall false, want true", m.ID)
		}
		if m.Reasoning && len(m.ReasoningEfforts) == 0 {
			t.Fatalf("reasoning model %q has no reasoning efforts", m.ID)
		}
		if !m.Reasoning && len(m.ReasoningEfforts) != 0 {
			t.Fatalf("non-reasoning model %q has reasoning efforts", m.ID)
		}
	}
	// Reasoning efforts: the shared set for a model with no
	// per-model list (DeepSeek), the embedded tiers for the Go
	// free models (Beam the full set, Flint low/medium/high,
	// Glyph low/medium/high/xhigh).
	byID := map[string]module.ModelInfo{}
	for _, m := range models {
		byID[m.ID] = m
	}
	for id, want := range map[string]string{
		"deepseek/deepseek-v4-pro":         "low,medium,high,xhigh,max",
		"reflection/beam-contributor:free": "low,medium,high,xhigh,max",
		"recursive/flint-v1.1:free":        "low,medium,high",
		"stealth/glyph-cluster:free":       "low,medium,high,xhigh",
	} {
		if got := strings.Join(byID[id].ReasoningEfforts, ","); got != want {
			t.Fatalf("reasoning efforts for %q = %q, want %q", id, got, want)
		}
	}
}

// TestDeepSeekV41FlashInCatalog: the new DeepSeek V4.1 Flash
// (Command Code's current default, live Dec 15, 2026, on Go and
// above) is in the catalog with a 1M context window and vision
// input, and Beam stays the default model.
func TestDeepSeekV41FlashInCatalog(t *testing.T) {
	m, ok := lookupModel("deepseek/deepseek-v4.1-flash")
	if !ok {
		t.Fatal("lookupModel(deepseek/deepseek-v4.1-flash) not found")
	}
	if m.Context != 1000000 || m.Output != 131072 || !m.Reasoning {
		t.Fatalf("V4.1 Flash = ctx %d out %d reasoning %v, want 1000000 131072 true",
			m.Context, m.Output, m.Reasoning)
	}
	hasText, hasImage := false, false
	for _, in := range m.Input {
		if in == "text" {
			hasText = true
		}
		if in == "image" {
			hasImage = true
		}
	}
	if !hasText || !hasImage {
		t.Fatalf("V4.1 Flash input = %v, want [text image]", m.Input)
	}
	if models, _ := loadCatalog(); models[0].ID != DefaultModelID {
		t.Fatalf("first catalog model = %q, want the Beam default %q", models[0].ID, DefaultModelID)
	}
	// The premium closed models stay out of the catalog.
	for _, id := range []string{"claude-sonnet-5-5", "gpt-6-sol", "google/gemini-3.8-flash", "xai/grok-4.7", "typesafe/jev"} {
		if _, ok := lookupModel(id); ok {
			t.Fatalf("model %q in the catalog, want it excluded", id)
		}
	}
}

func TestToConfigKey(t *testing.T) {
	if got := toConfigKey("deepseek/deepseek-v4-pro"); got != "deepseek-v4-pro" {
		t.Fatalf("toConfigKey = %q, want deepseek-v4-pro", got)
	}
	if got := toConfigKey("Qwen/Qwen3.7-Max"); got != "qwen3.7-max" {
		t.Fatalf("toConfigKey = %q, want qwen3.7-max", got)
	}
}
