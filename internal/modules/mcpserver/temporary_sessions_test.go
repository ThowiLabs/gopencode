package mcpserver

import (
	"strings"
	"testing"
)

// The tool descriptions are the client's contract: they must
// state plainly that client-created sessions are temporary,
// capped, and separate from the user's durable sessions, so a
// client self-regulates instead of expecting history to survive
// a restart or opening tabs without bound.
func TestTemporaryClientSessionDescriptions(t *testing.T) {
	descriptions := map[string]string{}
	for _, tool := range baseToolDefinitions() {
		descriptions[tool.Name] = tool.Description
	}
	for _, tc := range []struct {
		tool string
		want []string
	}{
		{"start_task", []string{"temporary", "not saved", "restart", "10 open", "user's window persists"}},
		{"get_status", []string{"temporary", "separate", "durable", "10 open"}},
		{"list_sessions", []string{"temporary", "not saved", "restart", "max 10", "durable"}},
		{"open_session", []string{"temporary", "not saved", "restart", "at most 10", "reuse", "close one"}},
		{"close_session", []string{"temporary", "discards its history", "human tab keeps its stored"}},
	} {
		desc, ok := descriptions[tc.tool]
		if !ok {
			t.Fatalf("tool %q missing from base definitions", tc.tool)
		}
		for _, want := range tc.want {
			if !strings.Contains(desc, want) {
				t.Errorf("%s description %q does not mention %q", tc.tool, desc, want)
			}
		}
	}
}
