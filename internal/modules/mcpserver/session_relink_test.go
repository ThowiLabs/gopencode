package mcpserver

// Tests for unknown Mcp-Session-Id re-linking (server.go
// resolveClient): a web client whose transport session the
// server no longer knows (restart, tunnel reconnect, idle
// cleanup) must not die on a 404 it may never recover from.
// With a valid credential the id is re-linked to the identity
// the credential resolves to — the created client for a PIN,
// the linked agent for the global token — and the call runs
// normally, keeping tab, name and tasks. The session id is
// never a credential: a bad credential is 401 exactly as
// before. Real HTTP, fake host, no real account.

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func statusClientNames(t *testing.T, c *rpcClient) []string {
	t.Helper()
	status := toolJSON(t, c.tool("get_status", map[string]any{}))
	var names []string
	for _, raw := range status["clients"].([]any) {
		names = append(names, raw.(map[string]any)["name"].(string))
	}
	return names
}

func TestUnknownSessionIDRelinksGlobalToken(t *testing.T) {
	_, _, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	a := &rpcClient{t: t, base: info.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")
	task := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "before drop"}))
	tabBefore := task["session_id"].(string)

	// The transport session is lost (restart/tunnel drop): the
	// client keeps presenting its old Mcp-Session-Id with the
	// same valid credential. It must re-link, not 404.
	a.sessionID = "deadbeefdeadbeefdeadbeefdeadbeef"
	resp, data := a.post(`{"jsonrpc":"2.0","id":9,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unknown session id + valid token: HTTP %d %s, want 200", resp.StatusCode, data)
	}
	// Identity preserved: still ChatGPT, same default tab.
	if names := statusClientNames(t, a); len(names) != 1 || names[0] != "ChatGPT" {
		t.Fatalf("clients after re-link = %v, want [ChatGPT]", names)
	}
	task2 := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "after drop"}))
	if task2["session_id"] != tabBefore {
		t.Fatalf("task after re-link in %v, want same tab %v", task2["session_id"], tabBefore)
	}
	// The re-linked id keeps working on later calls.
	if names := statusClientNames(t, a); len(names) != 1 {
		t.Fatalf("clients on later call = %v, want one", names)
	}
}

func TestUnknownSessionIDRelinksCreatedPIN(t *testing.T) {
	mod, _, info, token := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	out := createClientViaStore(t, mod, "Trabajo", false)
	c := initializeWithPIN(t, info.URL, out.agent.PIN, "ChatGPT")
	// A session the server knows but issued to the PIN is
	// never re-bound under the global token: that stays 404,
	// and the PIN session keeps working afterwards.
	thief := &rpcClient{t: t, base: info.URL, token: token, sessionID: c.sessionID}
	resp, _ := thief.post(`{"jsonrpc":"2.0","id":9,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("known PIN session + global token: HTTP %d, want 404", resp.StatusCode)
	}
	resp, _ = c.post(`{"jsonrpc":"2.0","id":9,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PIN session after foreign attempt: HTTP %d, want 200", resp.StatusCode)
	}
	task := toolJSON(t, c.tool("start_task", map[string]any{"prompt": "before drop"}))
	tabBefore := task["session_id"].(string)

	c.sessionID = "cafebabecafebabecafebabecafebabe"
	resp, data := c.post(`{"jsonrpc":"2.0","id":9,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unknown session id + valid PIN: HTTP %d %s, want 200", resp.StatusCode, data)
	}
	// Re-linked as the created client, not as the reported
	// name and not as a global-token identity.
	if names := statusClientNames(t, c); len(names) != 1 || names[0] != "Trabajo" {
		t.Fatalf("clients after PIN re-link = %v, want [Trabajo]", names)
	}
	task2 := toolJSON(t, c.tool("start_task", map[string]any{"prompt": "after drop"}))
	if task2["session_id"] != tabBefore {
		t.Fatalf("task after PIN re-link in %v, want same tab %v", task2["session_id"], tabBefore)
	}
}

func TestUnknownSessionIDBadCredentialStill401(t *testing.T) {
	_, _, info, _ := startTestModule(t, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	// The session id is not a credential: unknown id plus a
	// bad token (or none) is 401 exactly as before.
	for _, cred := range []string{"wrong-token", ""} {
		c := &rpcClient{t: t, base: info.URL, token: cred, sessionID: "deadbeefdeadbeef"}
		resp, _ := c.post(`{"jsonrpc":"2.0","id":9,"method":"ping"}`, cred != "", nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unknown session id + credential %q: HTTP %d, want 401", cred, resp.StatusCode)
		}
	}
}

func TestUnknownSessionIDAfterRestart(t *testing.T) {
	// Simulated restart: a new server instance over the same
	// config dir (same token, same registry) knows nothing of
	// the old transport session; the client's old
	// Mcp-Session-Id re-links to its linked identity.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	host := newFakeHost()
	start := func() (*Module, module.ServerInfo, string) {
		mod := &Module{}
		info, err := mod.Start(host, module.StartOptions{ConfigDir: dir, WorkingDir: "/work", AppVersion: "dev-test"})
		if err != nil {
			t.Fatal(err)
		}
		store, err := openStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return mod, info, store.Token()
	}
	mod1, info1, token := start()
	a := &rpcClient{t: t, base: info1.URL, token: token}
	a.initialize("ChatGPT", "2025-06-18")
	task := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "before restart"}))
	tabBefore := task["session_id"].(string)
	oldSID := a.sessionID
	if err := mod1.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}

	mod2, info2, _ := start()
	defer func() { _ = mod2.Stop(context.Background()) }()
	a.base = info2.URL
	a.sessionID = oldSID
	resp, data := a.post(`{"jsonrpc":"2.0","id":9,"method":"ping"}`, true, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("old session id after restart: HTTP %d %s, want 200", resp.StatusCode, data)
	}
	if names := statusClientNames(t, a); len(names) != 1 || names[0] != "ChatGPT" {
		t.Fatalf("clients after restart re-link = %v, want [ChatGPT]", names)
	}
	task2 := toolJSON(t, a.tool("start_task", map[string]any{"prompt": "after restart"}))
	if task2["session_id"] != tabBefore {
		t.Fatalf("task after restart in %v, want same tab %v", task2["session_id"], tabBefore)
	}
}
