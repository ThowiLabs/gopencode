// Browser login: the CLI's own sign-in, as Studio does it
// (phase 4). The protocol was verified against four independent
// implementations that all agree — oh-my-pi-plugin-command-code,
// 1router's design doc, dsh-plugin-commandcode-provider and
// command-code-proxy — plus the CLI's own docs (it "runs a
// temporary local server (e.g. localhost:PORT) to receive the
// OAuth callback after you authorize in the browser"):
//
//  1. Bind a one-shot local server on 127.0.0.1, first free port
//     in 5959–5968, then any free port, serving /callback. The
//     listener is bound BEFORE the URL is shown.
//  2. Open https://commandcode.ai/studio/auth/cli?callback=<urlencoded
//     http://localhost:<port>/callback>&state=<random> in the
//     browser.
//  3. Studio POSTs {apiKey, state, userId, userName, keyName}
//     (JSON, or a form post) to the callback; all five are
//     required non-empty, and a wrong state is rejected with 400
//     without cancelling the pending login. An OPTIONS preflight
//     is answered 204, reflecting an allowlisted Origin and
//     Access-Control-Allow-Private-Network (Chrome's PNA check).
//  4. The key is validated with GET /alpha/whoami before it is
//     saved (the caller does that, through KeyVerifier).
//
// The fallback is the paste prompt: if the automatic transfer
// fails or times out, Studio shows the key to copy ("Copy your
// API key"), and the user pastes it — the same dialog offers
// that field.

package commandcode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
)

// studioAuthURL is the Studio CLI-authorization page.
const studioAuthURL = "https://commandcode.ai/studio/auth/cli"

// callbackPorts is the port range the one-shot server binds, in
// order; then any free port.
const (
	callbackPortFirst = 5959
	callbackPortLast  = 5968
)

// callbackOrigins is the Origin allowlist for the preflight: the
// Studio origins and the local dev origin.
var callbackOrigins = []string{
	"https://commandcode.ai",
	"https://staging.commandcode.ai",
	"http://localhost:3000",
}

// errLoginCancelled is the Wait error when the attempt is closed
// before Studio posts back.
var errLoginCancelled = errors.New("browser login cancelled")

// BrowserLoginAttempt is one Studio browser-login attempt (see
// module.BrowserLoginAttempt): the local callback server is
// already bound, URL is the Studio authorize page, Wait blocks
// for the key Studio posts back, and Close cancels it.
type BrowserLoginAttempt struct {
	state    string
	port     int
	listener net.Listener
	server   *http.Server
	result   chan loginResult
	once     sync.Once
}

// loginResult is the callback outcome: the key, or the error.
type loginResult struct {
	key string
	err error
}

// StartBrowserLogin binds the one-shot callback server and
// returns the attempt. It binds before the URL is shown, so the
// callback cannot arrive before the server is listening.
func StartBrowserLogin() (*BrowserLoginAttempt, error) {
	stateBytes := make([]byte, 16)
	if _, err := rand.Read(stateBytes); err != nil {
		return nil, fmt.Errorf("could not make a login state: %w", err)
	}
	listener, port, err := bindCallbackListener()
	if err != nil {
		return nil, fmt.Errorf("could not bind a login callback server: %w", err)
	}
	a := &BrowserLoginAttempt{
		state:    hex.EncodeToString(stateBytes),
		port:     port,
		listener: listener,
		result:   make(chan loginResult, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", a.handleCallback)
	a.server = &http.Server{Handler: mux}
	go a.server.Serve(listener)
	return a, nil
}

// bindCallbackListener binds 127.0.0.1 on the first free port in
// the CLI's range, then on any free port.
func bindCallbackListener() (net.Listener, int, error) {
	for port := callbackPortFirst; port <= callbackPortLast; port++ {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, port, nil
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, 0, err
	}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

// URL is the Studio authorize page for this attempt.
func (a *BrowserLoginAttempt) URL() string {
	callback := fmt.Sprintf("http://localhost:%d/callback", a.port)
	return studioAuthURL + "?callback=" + url.QueryEscape(callback) + "&state=" + url.QueryEscape(a.state)
}

// Wait blocks until Studio posts the key back, or ctx ends, or
// the attempt is closed.
func (a *BrowserLoginAttempt) Wait(ctx context.Context) (string, error) {
	select {
	case r := <-a.result:
		return r.key, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Close shuts the callback server down and cancels a Wait in
// flight. It is idempotent.
func (a *BrowserLoginAttempt) Close() error {
	var err error
	a.once.Do(func() {
		err = a.server.Close()
		select {
		case a.result <- loginResult{err: errLoginCancelled}:
		default:
			// A callback already delivered: the key stands.
		}
	})
	return err
}

// callbackPayload is what Studio posts to /callback.
type callbackPayload struct {
	APIKey   string `json:"apiKey"`
	State    string `json:"state"`
	UserID   string `json:"userId"`
	UserName string `json:"userName"`
	KeyName  string `json:"keyName"`
}

// handleCallback serves /callback: the OPTIONS preflight, then
// the POST with the key. A payload with the wrong state or a
// missing field is rejected with 400 and the login stays
// pending; a second valid POST after the first is answered 200
// and ignored.
func (a *BrowserLoginAttempt) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		if origin := r.Header.Get("Origin"); origin != "" {
			for _, allowed := range callbackOrigins {
				if origin == allowed {
					w.Header().Set("Access-Control-Allow-Origin", origin)
					break
				}
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Allow-Private-Network", "true")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	var payload callbackPayload
	if len(body) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			// A form post carries the same fields.
			if vals, ferr := url.ParseQuery(string(body)); ferr == nil {
				payload = callbackPayload{
					APIKey:   vals.Get("apiKey"),
					State:    vals.Get("state"),
					UserID:   vals.Get("userId"),
					UserName: vals.Get("userName"),
					KeyName:  vals.Get("keyName"),
				}
			}
		}
	}
	if payload.State != a.state || payload.APIKey == "" || payload.UserID == "" || payload.UserName == "" || payload.KeyName == "" {
		http.Error(w, "invalid callback payload", http.StatusBadRequest)
		return
	}
	select {
	case a.result <- loginResult{key: payload.APIKey}:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!DOCTYPE html><html><body><h2>Authentication successful!</h2><p>You can close this tab and return to gopencode.</p><script>window.close()</script></body></html>")
	default:
		// A key was already delivered: acknowledge, ignore.
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "already received")
	}
}
