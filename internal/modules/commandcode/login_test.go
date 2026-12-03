package commandcode

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// loginCallbackURL parses an attempt URL into its callback URL
// and state (the two values Studio gets).
func loginCallbackURL(t *testing.T, attempt *BrowserLoginAttempt) (string, string) {
	t.Helper()
	u, err := url.Parse(attempt.URL())
	if err != nil {
		t.Fatalf("attempt URL does not parse: %v", err)
	}
	if u.Host != "commandcode.ai" || u.Path != "/studio/auth/cli" {
		t.Fatalf("attempt URL = %q, want the Studio CLI auth page", attempt.URL())
	}
	callback := u.Query().Get("callback")
	state := u.Query().Get("state")
	if callback == "" || state == "" {
		t.Fatalf("attempt URL = %q, want callback + state params", attempt.URL())
	}
	return callback, state
}

// postCallback posts to the login callback and returns the status
// and body. It uses a client without keep-alives: the default
// client's pooled connection to localhost:5959 survives from the
// previous test's (now closed) attempt server, and Go does not
// retry a POST on a stale pooled connection — it fails with EOF.
var postCallbackClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

func postCallback(t *testing.T, callback, body, contentType string) (int, string) {
	t.Helper()
	resp, err := postCallbackClient.Post(callback, contentType, strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST callback: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

// TestBrowserLoginFlow: the full Studio callback — a JSON POST
// with the right state and all five fields delivers the key to
// Wait, and the browser gets a success page.
func TestBrowserLoginFlow(t *testing.T) {
	attempt, err := StartBrowserLogin()
	if err != nil {
		t.Fatalf("StartBrowserLogin: %v", err)
	}
	defer attempt.Close()
	callback, state := loginCallbackURL(t, attempt)
	keyCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		key, err := attempt.Wait(context.Background())
		if err != nil {
			errCh <- err
			return
		}
		keyCh <- key
	}()
	body := fmt.Sprintf(`{"apiKey":"user_test-key","state":%q,"userId":"user_1","userName":"ada","keyName":"gopencode"}`, state)
	status, page := postCallback(t, callback, body, "application/json")
	if status != http.StatusOK {
		t.Fatalf("POST callback status = %d, want 200", status)
	}
	if !strings.Contains(page, "Authentication successful") {
		t.Errorf("callback page = %q, want a success page", page)
	}
	select {
	case key := <-keyCh:
		if key != "user_test-key" {
			t.Errorf("Wait key = %q, want user_test-key", key)
		}
	case err := <-errCh:
		t.Fatalf("Wait: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after the callback")
	}
}

// TestBrowserLoginRejectsBadPayloads: a wrong state or a missing
// field is a 400 and the login stays pending — a later correct
// POST still delivers the key.
func TestBrowserLoginRejectsBadPayloads(t *testing.T) {
	attempt, err := StartBrowserLogin()
	if err != nil {
		t.Fatalf("StartBrowserLogin: %v", err)
	}
	defer attempt.Close()
	callback, state := loginCallbackURL(t, attempt)
	// Wrong state.
	status, _ := postCallback(t, callback, `{"apiKey":"user_x","state":"nope","userId":"u","userName":"n","keyName":"k"}`, "application/json")
	if status != http.StatusBadRequest {
		t.Errorf("wrong-state POST status = %d, want 400", status)
	}
	// Missing keyName.
	body := fmt.Sprintf(`{"apiKey":"user_x","state":%q,"userId":"u","userName":"n"}`, state)
	status, _ = postCallback(t, callback, body, "application/json")
	if status != http.StatusBadRequest {
		t.Errorf("incomplete POST status = %d, want 400", status)
	}
	// A form post with the right state works (Hermes: callbacks
	// accept JSON and form posts).
	form := url.Values{
		"apiKey":   {"user_form-key"},
		"state":    {state},
		"userId":   {"user_1"},
		"userName": {"ada"},
		"keyName":  {"gopencode"},
	}
	status, _ = postCallback(t, callback, form.Encode(), "application/x-www-form-urlencoded")
	if status != http.StatusOK {
		t.Fatalf("form POST status = %d, want 200", status)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	key, err := attempt.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if key != "user_form-key" {
		t.Errorf("Wait key = %q, want user_form-key", key)
	}
	// A second valid POST after the first is acknowledged, not
	// delivered twice.
	status, _ = postCallback(t, callback, form.Encode(), "application/x-www-form-urlencoded")
	if status != http.StatusOK {
		t.Errorf("second POST status = %d, want 200", status)
	}
}

// TestBrowserLoginPreflight: the OPTIONS preflight is a 204 that
// reflects an allowlisted Origin with the PNA header, and does
// not reflect other origins.
func TestBrowserLoginPreflight(t *testing.T) {
	attempt, err := StartBrowserLogin()
	if err != nil {
		t.Fatalf("StartBrowserLogin: %v", err)
	}
	defer attempt.Close()
	callback, _ := loginCallbackURL(t, attempt)
	req, _ := http.NewRequest(http.MethodOptions, callback, nil)
	req.Header.Set("Origin", "https://commandcode.ai")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("OPTIONS status = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://commandcode.ai" {
		t.Errorf("Allow-Origin = %q, want the Studio origin reflected", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Private-Network"); got != "true" {
		t.Errorf("Allow-Private-Network = %q, want true", got)
	}
	req, _ = http.NewRequest(http.MethodOptions, callback, nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS: %v", err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Allow-Origin = %q for a foreign origin, want it absent", got)
	}
	// Other methods are not the callback.
	resp, err = http.Get(callback)
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET callback status = %d, want 405", resp.StatusCode)
	}
}

// TestBrowserLoginCloseCancels: closing the attempt cancels a
// Wait in flight, and Close is idempotent.
func TestBrowserLoginCloseCancels(t *testing.T) {
	attempt, err := StartBrowserLogin()
	if err != nil {
		t.Fatalf("StartBrowserLogin: %v", err)
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := attempt.Wait(context.Background())
		errCh <- err
	}()
	if err := attempt.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := attempt.Close(); err != nil {
		t.Errorf("second Close: %v, want nil (idempotent)", err)
	}
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Errorf("Wait error = %v, want the cancelled error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after Close")
	}
}

// TestProviderVerifyKey: VerifyKey checks the key with /alpha/whoami.
func TestProviderVerifyKey(t *testing.T) {
	_, srv := newFakeAlpha(t, "")
	t.Setenv("COMMANDCODE_BASE_URL", srv.URL)
	var p Provider
	if err := p.VerifyKey(context.Background(), "user_test-key"); err != nil {
		t.Fatalf("VerifyKey with a good key: %v", err)
	}
}
