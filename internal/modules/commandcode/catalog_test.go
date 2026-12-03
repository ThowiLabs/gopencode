package commandcode

import (
	"strings"
	"testing"
)

func TestCatalogLoads(t *testing.T) {
	models, err := loadCatalog()
	if err != nil {
		t.Fatalf("loadCatalog: %v", err)
	}
	if len(models) != 26 {
		t.Fatalf("catalog has %d models, want 26 (25 pi + Laguna)", len(models))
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
	cases := map[string]struct{ context, output int; reasoning bool }{
		"deepseek/deepseek-v4-pro":        {1000000, 131072, true},
		"moonshotai/Kimi-K2.7-Code":       {256000, 65536, true},
		"moonshotai/Kimi-K2.7-Code-Highspeed": {262000, 65536, true},
		"moonshotai/Kimi-K2.6":            {256000, 65536, false},
		"zai-org/GLM-5.2-Fast":           {1000000, 65536, false},
		"zai-org/GLM-5.1":                {200000, 32768, true},
		"tencent/Hy3":                    {262144, 65536, true},
		"thinkingmachines/inkling":       {256000, 65536, true},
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
	if _, ok := lookupModel("poolside/laguna-s-2.1-free"); !ok {
		t.Fatal("default Laguna model missing from the catalog")
	}
	if _, ok := lookupModel("claude-sonnet-4-6"); ok {
		t.Fatal("proprietary model in the catalog: pi omits them on purpose")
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
	if len(models) != 26 {
		t.Fatalf("Models() = %d, want 26", len(models))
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
	// Reasoning efforts are the plan's set (pi carries no
	// per-model list).
	want := "low,medium,high,xhigh,max"
	if got := strings.Join(models[1].ReasoningEfforts, ","); got != want {
		t.Fatalf("reasoning efforts = %q, want %q", got, want)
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
