package openai

// Output-limit and request-parameter tests.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestOutputLimit(t *testing.T) {
	cases := []struct {
		name   string
		limits *ModelLimits
		input  *InputTokens
		want   int
	}{
		{"no catalog, no prompt", nil, nil, 32_000},
		{"catalog output only", &ModelLimits{Output: 8_000}, nil, 8_000},
		{"catalog output above the cap", &ModelLimits{Output: 1_000_000}, nil, 256_000},
		{"catalog output at the cap", &ModelLimits{Output: 256_000}, nil, 256_000},
		{"context known, plenty of room", &ModelLimits{Context: 200_000, Output: 32_000}, &InputTokens{Measured: 1_000, Estimated: 1_000}, 32_000},
		// Room = floor(40000*0.99) - 30000 - ceil(5000*1.15)
		//      = 39600 - 30000 - 5750 = 3850.
		{"context known, tight room", &ModelLimits{Context: 40_000, Output: 32_000}, &InputTokens{Measured: 30_000, Estimated: 5_000}, 3_850},
		// Room = floor(2000*0.99) - 1500 - ceil(100*1.15)
		//      = 1980 - 1500 - 115 = 365 -> the 1024 minimum.
		{"room below the minimum", &ModelLimits{Context: 2_000, Output: 32_000}, &InputTokens{Measured: 1_500, Estimated: 100}, 1_024},
		// No context limit: the input size cannot shrink the limit.
		{"no context, prompt known", &ModelLimits{Output: 16_000}, &InputTokens{Measured: 100_000, Estimated: 0}, 16_000},
		// Zero output in the catalog means unknown, not zero.
		{"zero catalog output", &ModelLimits{Context: 100_000, Output: 0}, nil, 32_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OutputLimit(tc.limits, tc.input); got != tc.want {
				t.Errorf("OutputLimit(%+v, %+v) = %d, want %d", tc.limits, tc.input, got, tc.want)
			}
		})
	}
}

// float64Ptr / int64Ptr build the optional sampling knobs.
func float64Ptr(v float64) *float64 { return &v }
func int64Ptr(v int64) *int64       { return &v }

// TestOutputRoom: the whole-room budget a detected llama.cpp
// server gets — no 32k fallback cap, never past the window,
// never below the minimum.
func TestOutputRoom(t *testing.T) {
	// Room = floor(131072*0.99) - ceil(1000*1.15) = 129761 - 1150.
	if got := OutputRoom(131072, &InputTokens{Estimated: 1000}); got != 128611 {
		t.Errorf("OutputRoom(131072, est 1000) = %d, want 128611 (whole room, no 32k cap)", got)
	}
	if got := OutputRoom(8192, &InputTokens{Estimated: 7000}); got != OutputTokenMin {
		t.Errorf("OutputRoom tight = %d, want the %d minimum", got, OutputTokenMin)
	}
	if got := OutputRoom(32768, nil); got != 32440 {
		t.Errorf("OutputRoom(32768, nil) = %d, want 32440", got)
	}
}

func TestChatRequestOptionalParams(t *testing.T) {
	// Unset knobs are omitted: the request is the same as before
	// they existed (model, messages, stream, max_tokens,
	// stream_options).
	srv, gotReq, _ := sseServer(t, 200,
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"+
			"data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "")
	if _, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}},
		nil); err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if gotReq == nil || *gotReq == nil {
		t.Fatal("server saw no chat completions request")
	}
	// max_tokens is computed when unset: the 32k fallback.
	if (*gotReq).MaxTokens != 32_000 {
		t.Errorf("max_tokens = %d, want 32000 (the fallback)", (*gotReq).MaxTokens)
	}
	if (*gotReq).Temperature != nil || (*gotReq).TopP != nil || (*gotReq).Seed != nil ||
		(*gotReq).ReasoningEffort != "" || len((*gotReq).Stop) != 0 {
		t.Errorf("unset knobs leaked into the request: %+v", *gotReq)
	}
}

func TestChatRequestParamsSentWhenSet(t *testing.T) {
	srv, gotReq, _ := sseServer(t, 200,
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"+
			"data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "")
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{
			Model:            "m",
			Messages:         []Message{{Role: "user", Content: "hi"}},
			MaxTokens:        4_000,
			Temperature:      float64Ptr(0.7),
			TopP:             float64Ptr(0.9),
			FrequencyPenalty: float64Ptr(0.2),
			PresencePenalty:  float64Ptr(-0.1),
			Seed:             int64Ptr(42),
			Stop:             []string{"END", "\n\n"},
			ReasoningEffort:  "high",
			ModelLimits:      &ModelLimits{Context: 200_000, Output: 64_000},
			InputTokens:      &InputTokens{Measured: 100, Estimated: 100},
		}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if gotReq == nil || *gotReq == nil {
		t.Fatal("server saw no chat completions request")
	}
	req := *gotReq
	// An explicit max_tokens wins over the catalog limit.
	if req.MaxTokens != 4_000 {
		t.Errorf("max_tokens = %d, want 4000 (explicit wins)", req.MaxTokens)
	}
	if req.Temperature == nil || *req.Temperature != 0.7 {
		t.Errorf("temperature = %v, want 0.7", req.Temperature)
	}
	if req.TopP == nil || *req.TopP != 0.9 {
		t.Errorf("top_p = %v, want 0.9", req.TopP)
	}
	if req.FrequencyPenalty == nil || *req.FrequencyPenalty != 0.2 {
		t.Errorf("frequency_penalty = %v, want 0.2", req.FrequencyPenalty)
	}
	if req.PresencePenalty == nil || *req.PresencePenalty != -0.1 {
		t.Errorf("presence_penalty = %v, want -0.1", req.PresencePenalty)
	}
	if req.Seed == nil || *req.Seed != 42 {
		t.Errorf("seed = %v, want 42", req.Seed)
	}
	if len(req.Stop) != 2 || req.Stop[0] != "END" || req.Stop[1] != "\n\n" {
		t.Errorf("stop = %q, want [END \\n\\n]", req.Stop)
	}
	if req.ReasoningEffort != "high" {
		t.Errorf("reasoning_effort = %q, want high", req.ReasoningEffort)
	}
}

func TestChatRequestMaxTokensFromCatalog(t *testing.T) {
	srv, gotReq, _ := sseServer(t, 200, "data: [DONE]\n\n")
	client := NewClient(srv.URL+"/v1", "")
	_, err := client.ChatCompletionStream(context.Background(),
		ChatRequest{
			Model:       "m",
			Messages:    []Message{{Role: "user", Content: "hi"}},
			ModelLimits: &ModelLimits{Context: 200_000, Output: 8_000},
		}, nil)
	if err != nil {
		t.Fatalf("ChatCompletionStream returned error: %v", err)
	}
	if gotReq == nil || *gotReq == nil {
		t.Fatal("server saw no chat completions request")
	}
	if (*gotReq).MaxTokens != 8_000 {
		t.Errorf("max_tokens = %d, want 8000 (the catalog limit)", (*gotReq).MaxTokens)
	}
}

func TestChatRequestParamsRawJSON(t *testing.T) {
	// The wire names are snake_case, like opencode's body.
	req := ChatRequest{
		Model:            "m",
		Messages:         []Message{{Role: "user", Content: "hi"}},
		Temperature:      float64Ptr(0.5),
		ReasoningEffort:  "low",
		Stop:             []string{"END"},
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	for _, want := range []string{
		`"temperature":0.5`, `"reasoning_effort":"low"`, `"stop":["END"]`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("request JSON %s does not contain %s", raw, want)
		}
	}
	for _, notWant := range []string{"top_p", "seed", "frequency_penalty", "presence_penalty", "max_tokens"} {
		if strings.Contains(string(raw), notWant) {
			t.Errorf("request JSON %s contains %s, want it omitted when unset", raw, notWant)
		}
	}
}
