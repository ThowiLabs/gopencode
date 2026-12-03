package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// postStudioCallback posts to the login callback like Studio
// does. It uses a client without keep-alives: the default
// client's pooled connection to localhost:5959 survives from the
// previous test's (now closed) attempt server, and Go does not
// retry a POST on a stale pooled connection — it fails with EOF.
var postStudioCallbackClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

func postStudioCallback(t *testing.T, callback, body string) *http.Response {
	t.Helper()
	resp, err := postStudioCallbackClient.Post(callback, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST callback: %v", err)
	}
	return resp
}

// TestModuleBrowserLoginFlow: the Studio callback delivers a key,
// the wait command verifies it with /alpha/whoami, and Update
// saves it like a pasted key and closes the dialog.
func TestModuleBrowserLoginFlow(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/alpha/whoami" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"userId":"user_1","email":"a@example.com"}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	m := New("/tmp/gopencode-work")
	cmd := m.runAction("module-browser-login:commandcode")
	if cmd == nil {
		t.Fatal("module-browser-login returned no wait command")
	}
	if m.dialog.kind != dialogModuleBrowserLogin {
		t.Fatalf("dialog = %v, want dialogModuleBrowserLogin", m.dialog.kind)
	}
	if m.moduleLogin == nil || m.moduleLogin.attempt == nil {
		t.Fatal("no login attempt on the model")
	}
	// The dialog shows the Studio URL and the wait status.
	view := stripANSI(render120x32(t, m))
	for _, want := range []string{"browser login", "studio/auth/cli", "Waiting for the browser"} {
		if !strings.Contains(view, want) {
			t.Errorf("login dialog missing %q:\n%s", want, view)
		}
	}
	// The wait command blocks on the callback: run it aside,
	// then simulate Studio.
	msgCh := make(chan tea.Msg, 1)
	go func() { msgCh <- cmd() }()
	attempt := m.moduleLogin.attempt
	u, err := url.Parse(attempt.URL())
	if err != nil {
		t.Fatalf("attempt URL does not parse: %v", err)
	}
	callback := u.Query().Get("callback")
	state := u.Query().Get("state")
	body := fmt.Sprintf(`{"apiKey":"user_browser-key","state":%q,"userId":"user_1","userName":"ada","keyName":"gopencode"}`, state)
	resp := postStudioCallback(t, callback, body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST callback status = %d, want 200", resp.StatusCode)
	}
	var msg tea.Msg
	select {
	case msg = <-msgCh:
	case <-time.After(5 * time.Second):
		t.Fatal("wait command did not return after the callback")
	}
	done, ok := msg.(moduleBrowserLoginDoneMsg)
	if !ok {
		t.Fatalf("wait cmd returned %T, want moduleBrowserLoginDoneMsg", msg)
	}
	if done.err != nil {
		t.Fatalf("wait cmd: %v", done.err)
	}
	if done.key != "user_browser-key" {
		t.Fatalf("wait cmd key = %q, want user_browser-key", done.key)
	}
	m2, _ := m.Update(msg)
	m = m2.(Model)
	if got := loadModuleKey("commandcode"); got != "user_browser-key" {
		t.Errorf("saved key = %q, want user_browser-key", got)
	}
	if p := m.findCustomProvider("commandcode"); p == nil || p.APIKey != "user_browser-key" {
		t.Errorf("provider key = %v, want user_browser-key", p)
	}
	if m.dialog.kind != dialogNone {
		t.Errorf("dialog = %v after a completed login, want it closed", m.dialog.kind)
	}
	msgs := m.cur().messages
	if len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Body, "browser login") {
		t.Errorf("last transcript message = %v, want the browser-login confirmation", msgs)
	}
}

// TestModuleBrowserLoginEscCancels: Esc closes the callback
// server, so a late Studio POST cannot save a key after the
// user walked away.
func TestModuleBrowserLoginEscCancels(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New("/tmp/gopencode-work")
	cmd := m.runAction("module-browser-login:commandcode")
	if cmd == nil {
		t.Fatal("module-browser-login returned no wait command")
	}
	attempt := m.moduleLogin.attempt
	m = press(t, m, tea.KeyEsc)
	if m.moduleLogin != nil {
		t.Error("moduleLogin not cleared after Esc")
	}
	if m.dialog.kind != dialogNone {
		t.Errorf("dialog = %v after Esc, want it closed", m.dialog.kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := attempt.Wait(ctx); err == nil {
		t.Error("Wait after Esc = no error, want the cancelled error")
	}
}

// TestModuleBrowserLoginPasteFallback: pasting a key in the login
// dialog saves it through the /auth path and cancels the pending
// callback.
func TestModuleBrowserLoginPasteFallback(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New("/tmp/gopencode-work")
	cmd := m.runAction("module-browser-login:commandcode")
	if cmd == nil {
		t.Fatal("module-browser-login returned no wait command")
	}
	attempt := m.moduleLogin.attempt
	m = typeText(t, m, "user_pasted-key")
	m = press(t, m, tea.KeyEnter)
	if got := loadModuleKey("commandcode"); got != "user_pasted-key" {
		t.Errorf("saved key = %q, want user_pasted-key", got)
	}
	if m.dialog.kind != dialogNone {
		t.Errorf("dialog = %v after pasting, want it closed", m.dialog.kind)
	}
	if m.moduleLogin != nil {
		t.Error("moduleLogin not cleared after pasting")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := attempt.Wait(ctx); err == nil {
		t.Error("Wait after pasting = no error, want the cancelled error")
	}
}

// TestModuleBrowserLoginVerifyFailure: a key Studio posts that
// does not verify with /alpha/whoami keeps the dialog open with
// the error, and nothing is saved.
func TestModuleBrowserLoginVerifyFailure(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
	}))
	defer srv.Close()
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	m := New("/tmp/gopencode-work")
	cmd := m.runAction("module-browser-login:commandcode")
	if cmd == nil {
		t.Fatal("module-browser-login returned no wait command")
	}
	msgCh := make(chan tea.Msg, 1)
	go func() { msgCh <- cmd() }()
	attempt := m.moduleLogin.attempt
	u, err := url.Parse(attempt.URL())
	if err != nil {
		t.Fatalf("attempt URL does not parse: %v", err)
	}
	body := fmt.Sprintf(`{"apiKey":"user_bad-key","state":%q,"userId":"user_1","userName":"ada","keyName":"gopencode"}`, u.Query().Get("state"))
	resp := postStudioCallback(t, u.Query().Get("callback"), body)
	resp.Body.Close()
	var msg tea.Msg
	select {
	case msg = <-msgCh:
	case <-time.After(5 * time.Second):
		t.Fatal("wait command did not return after the callback")
	}
	done, ok := msg.(moduleBrowserLoginDoneMsg)
	if !ok {
		t.Fatalf("wait cmd returned %T, want moduleBrowserLoginDoneMsg", msg)
	}
	if done.err == nil {
		t.Fatal("wait cmd with an unverifiable key = no error, want one")
	}
	m2, _ := m.Update(msg)
	m = m2.(Model)
	if got := loadModuleKey("commandcode"); got != "" {
		t.Errorf("saved key = %q after a failed verification, want nothing saved", got)
	}
	if m.dialog.kind != dialogModuleBrowserLogin {
		t.Errorf("dialog = %v after a failed verification, want it still open", m.dialog.kind)
	}
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "Could not verify the key") {
		t.Errorf("login dialog missing the verification error:\n%s", view)
	}
}

// TestAuthDefBrowserRow: /auth lists the browser login next to
// the paste-key row for a module that offers it.
func TestAuthDefBrowserRow(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New("/tmp/gopencode-work")
	foundPaste, foundBrowser := false, false
	for _, s := range m.authDef() {
		for _, row := range s.rows {
			switch row.action {
			case "module-auth:commandcode":
				foundPaste = true
			case "module-browser-login:commandcode":
				foundBrowser = true
				if row.detail != "login with browser" {
					t.Errorf("browser row detail = %q, want login with browser", row.detail)
				}
			}
		}
	}
	if !foundPaste || !foundBrowser {
		t.Errorf("/auth rows: paste=%v browser=%v, want both", foundPaste, foundBrowser)
	}
}
