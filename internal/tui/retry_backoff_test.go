package tui

// Tests for the /settings "Retry backoff" option (CHANGE 3):
// the row persists through the generic base-settings mechanism
// (settings.json "settings", prefs.go) like every other row,
// and clientForProvider carries it onto the transport — the
// OpenAI client and, via TransportOpts, the CommandCode module
// — so one option covers the main agent, subagents, compaction
// and rewind, which all build their transport there.

import (
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func TestRetryBackoffDefaultOn(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	if got := baseSettingValue(m, "Session", "Retry backoff"); got != "on" {
		t.Errorf("Retry backoff = %q, want default \"on\"", got)
	}
	if m.retryBackoffOff() {
		t.Error("retryBackoffOff() = true by default, want false (backoff on)")
	}
	tr := m.clientForProvider(&customProvider{ID: "acme", BaseURL: "http://localhost:9/v1"}, "sess-1")
	client, ok := tr.(*openai.Client)
	if !ok {
		t.Fatalf("clientForProvider = %T, want *openai.Client", tr)
	}
	if client.NoRetryBackoff {
		t.Error("client.NoRetryBackoff = true by default, want false")
	}
}

func TestRetryBackoffOffPersistsAndAppliesToClient(t *testing.T) {
	isolateConfigDir(t)
	saveBaseSetting("Session", "Retry backoff", "off")
	// A fresh model (restart) shows the saved value.
	m := New("/tmp/gopencode-work")
	if got := baseSettingValue(m, "Session", "Retry backoff"); got != "off" {
		t.Fatalf("Retry backoff after restart = %q, want \"off\"", got)
	}
	if !m.retryBackoffOff() {
		t.Fatal("retryBackoffOff() = false after restart, want true")
	}
	tr := m.clientForProvider(&customProvider{ID: "acme", BaseURL: "http://localhost:9/v1"}, "sess-1")
	client, ok := tr.(*openai.Client)
	if !ok {
		t.Fatalf("clientForProvider = %T, want *openai.Client", tr)
	}
	if !client.NoRetryBackoff {
		t.Error("client.NoRetryBackoff = false, want true (backoff off)")
	}
}

func TestClientForProviderPatientWaitOnlyForLlamaCpp(t *testing.T) {
	isolateConfigDir(t)
	m := New("/tmp/gopencode-work")
	yes, no := true, false
	cases := []struct {
		name string
		p    customProvider
		want bool // patient wait expected
	}{
		{"detected llama.cpp", customProvider{ID: "llama", BaseURL: "http://localhost:8080/v1", LlamaCpp: &yes}, true},
		{"legacy ServerCtx", customProvider{ID: "llama", BaseURL: "http://localhost:8080/v1", ServerCtx: 32768}, true},
		{"probed not llama", customProvider{ID: "acme", BaseURL: "http://localhost:9/v1", LlamaCpp: &no}, false},
		{"unknown", customProvider{ID: "acme", BaseURL: "http://localhost:9/v1"}, false},
	}
	for _, tc := range cases {
		tr := m.clientForProvider(&tc.p, "sess-1")
		client, ok := tr.(*openai.Client)
		if !ok {
			t.Fatalf("%s: clientForProvider = %T, want *openai.Client", tc.name, tr)
		}
		if tc.want && client.WaitBudget != llamaWaitBudget {
			t.Errorf("%s: WaitBudget = %s, want %s", tc.name, client.WaitBudget, llamaWaitBudget)
		}
		if !tc.want && client.WaitBudget != 0 {
			t.Errorf("%s: WaitBudget = %s, want 0 (normal timeouts)", tc.name, client.WaitBudget)
		}
	}
	if llamaWaitBudget.Hours() != 3 {
		t.Errorf("llamaWaitBudget = %s, want 3h", llamaWaitBudget)
	}
}
