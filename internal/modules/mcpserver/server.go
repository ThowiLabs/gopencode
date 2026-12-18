package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/gradio"
	"github.com/ThowiLabs/gopencode/internal/mcpproto"
	"github.com/ThowiLabs/gopencode/internal/module"
)

// The MCP endpoint: Streamable HTTP, POST /mcp only, the legacy
// initialize dialect (mcpproto). Stateless per request except for
// the client registry: initialize issues an Mcp-Session-Id per
// connection, but the client identity behind it is stable across
// reconnects (stableClientID: normalized client name + a
// fingerprint of the credential presented), because web clients
// reconnect constantly — a fresh initialize per message must land
// in the same dedicated TUI tab, not pile up a new one each time.
// Several clients are connected at once; nothing here assumes a
// single one. Connecting alone opens no tab: the default tab is
// created by the first action that needs one (start_task,
// open_session, a direct call), never by initialize, tools/list,
// get_status or list_sessions.
//
// Auth: the persistent static token or a created client's
// own PIN (agents.go), as an Authorization: Bearer header or
// a ?token= query parameter. A PIN identifies its registry
// entry directly — the created name is the display name
// whatever the client reports — while the global token's
// clients keep the name+fingerprint identity below. No or invalid
// credential answers 401 with a WWW-Authenticate challenge
// pointing at the protected-resource metadata, so the OAuth
// phase can plug in without changing the endpoint. The token
// is never logged. Failed attempts are counted per source IP
// and rate-limited (authLimiter): there is a shell behind the
// token, so guessing must not be free.
//
// The listener binds loopback only; the public tunnel
// (internal/gradio) forwards web-client traffic to it.

const (
	maxBodyBytes    = 2 << 20 // 2 MiB request cap
	maxClients      = 128
	maxPromptChars  = 100_000
	maxResultChars  = 30_000
	maxWaitSeconds  = 20
	defaultWaitSecs = 20
)

// client is one connection of an MCP client (one
// Mcp-Session-Id, or the implicit identity of a session-less
// caller). info.ID is the stable identity across reconnects
// (stableClientID); transportID is this connection's registry
// key (the Mcp-Session-Id, or the stable id itself for implicit
// callers). Several connections of one identity may coexist —
// they share the identity's tabs and tasks, which is exactly
// what a reconnecting web client needs. Distinct names stay
// distinct clients; two simultaneous connections reporting the
// same name with the same credential are one client until OAuth
// gives each its own subject.
type client struct {
	info        module.ClientInfo
	transportID string
	sessionID   string // gopencode tab id, once an action ensured one
	protocol    string
	connected   time.Time
	lastSeen    time.Time
}

type server struct {
	host    module.TaskHost
	opts    module.StartOptions
	cfg     serverConfig
	store   *secretStore
	http    *http.Server
	ln      net.Listener
	address string
	url     string
	started time.Time

	ctx    context.Context
	cancel context.CancelFunc

	mu           sync.Mutex
	clients      map[string]*client // by transport id (Mcp-Session-Id / implicit stable id)
	taskOwner    map[string]string  // task id -> client id
	lastActivity time.Time
	tunnel       *gradio.Client
	tunnelURL    string
	tunnelErr    string
	// shownClientID is the created client whose connection
	// dialog was last shown ("" when the server dialog was):
	// a tunnel-state refresh rebuilds THAT dialog, so the
	// public URL lands in the dialog the user is looking at
	// instead of a global-token dialog whose ID never
	// matches it.
	shownClientID string
	auth          *authLimiter
	// files is the share_file link registry (files.go): it
	// lives and dies with this server run.
	files *fileRegistry
	// uploads is the request_upload registry (upload.go):
	// id -> reserved destination + per-upload token. It
	// lives and dies with this server run.
	uploads *uploadRegistry
	// inFlight tracks PUTs streaming right now, for the
	// strip ("ChatGPT · Uploading foo.png…"); uploadStripMu
	// guards the map, not the strip itself.
	uploadStripMu  sync.Mutex
	uploadInFlight map[string]string // upload id -> strip text
	// resolvedCwd is the working directory with symlinks
	// resolved, for the PUT-time containment re-check.
	resolvedCwd string
}

// authLimiter counts failed-auth attempts per source IP and
// temporarily blocks an IP that keeps guessing: maxAuthFailures
// failures inside authFailureWindow block it for
// authBlockDuration (429 + Retry-After, correct token included
// — a limit that still checks the token limits nothing). A
// success clears the count. Through the tunnel every web
// client arrives from loopback, so a block there is shared:
// short (5 minutes) and only after 10 failures, and the token
// can be rotated from the TUI meanwhile.
type authLimiter struct {
	mu       sync.Mutex
	failures map[string]*authFailure
}

type authFailure struct {
	count        int
	windowStart  time.Time
	blockedUntil time.Time
}

const (
	maxAuthFailures   = 10
	authFailureWindow = 5 * time.Minute
	authBlockDuration = 5 * time.Minute
)

func newAuthLimiter() *authLimiter {
	return &authLimiter{failures: map[string]*authFailure{}}
}

// blocked reports whether ip is currently blocked, and for how
// much longer.
func (l *authLimiter) blocked(ip string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.failures[ip]
	if f == nil || !now.Before(f.blockedUntil) {
		return 0, false
	}
	return f.blockedUntil.Sub(now), true
}

// fail records one failed attempt; it reports the block when
// this failure trips the limit.
func (l *authLimiter) fail(ip string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.failures) > 1024 {
		for key, f := range l.failures {
			if now.After(f.blockedUntil) && now.Sub(f.windowStart) > authFailureWindow {
				delete(l.failures, key)
			}
		}
	}
	f := l.failures[ip]
	if f == nil {
		f = &authFailure{windowStart: now}
		l.failures[ip] = f
	}
	if now.Sub(f.windowStart) > authFailureWindow {
		f.count = 0
		f.windowStart = now
	}
	f.count++
	if f.count >= maxAuthFailures {
		f.blockedUntil = now.Add(authBlockDuration)
		f.count = 0
		f.windowStart = now
		return authBlockDuration, true
	}
	return 0, false
}

// succeed clears an IP's failure count after a good credential.
func (l *authLimiter) succeed(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
}

// sourceIP is the rate-limit key of a request: the remote
// address's IP (loopback for direct and tunnel traffic alike).
func sourceIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func newServer(host module.TaskHost, opts module.StartOptions, cfg serverConfig, store *secretStore) *server {
	ctx, cancel := context.WithCancel(context.Background())
	resolvedCwd, err := filepath.Abs(opts.WorkingDir)
	if err != nil {
		resolvedCwd = opts.WorkingDir
	} else if resolved, err := filepath.EvalSymlinks(resolvedCwd); err == nil {
		resolvedCwd = resolved
	}
	return &server{
		host:           host,
		opts:           opts,
		cfg:            cfg,
		store:          store,
		ctx:            ctx,
		cancel:         cancel,
		clients:        map[string]*client{},
		taskOwner:      map[string]string{},
		lastActivity:   time.Now(),
		auth:           newAuthLimiter(),
		files:          newFileRegistry(),
		uploads:        newUploadRegistry(),
		uploadInFlight: map[string]string{},
		resolvedCwd:    resolvedCwd,
	}
}

// listen binds the loopback listener: the configured port, or an
// ephemeral one when it is taken (reported in the status). The
// listener exists before any URL is shown to the user.
func (s *server) listen() error {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.cfg.Port))
	if err != nil && s.cfg.Port != 0 {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return fmt.Errorf("listening on loopback: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("listening on loopback: %w", err)
	}
	s.ln = ln
	s.address = ln.Addr().String()
	s.url = "http://" + s.address + "/mcp"
	s.started = time.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", s.handleMCP)
	mux.HandleFunc("/files/", s.handleFile)
	mux.HandleFunc("/files/upload/", s.handleUpload)
	s.http = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		// No WriteTimeout: get_task long-polls and progress
		// streams legitimately hold the response open.
	}
	go func() { _ = s.http.Serve(ln) }()
	return nil
}

// shutdown stops accepting and waits for in-flight calls,
// bounded by ctx. The tunnel goes first, so no new public
// traffic arrives while the local server drains. Detached
// tasks are the host's business: the module command that stops
// the server cancels them there.
func (s *server) shutdown(ctx context.Context) error {
	s.mu.Lock()
	tun := s.tunnel
	s.tunnel = nil
	s.mu.Unlock()
	if tun != nil {
		tun.Stop()
	}
	s.cancel()
	if s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

// tunnelRequestImpl / tunnelDialImpl are the production
// edges the tunnel client uses. Tests override them
// (restoring after) to point the tunnel at a fake share
// server.
var (
	tunnelRequestImpl = gradio.DefaultRequest
	tunnelDialImpl    = gradio.DefaultDial
)

// startTunnel launches the public tunnel in the background
// when enabled. A dead tunnel never stops the local server:
// the dialog and strip say so and the tunnel keeps retrying.
func (s *server) startTunnel() {
	if !s.cfg.Tunnel {
		return
	}
	port := 0
	if addr, ok := s.ln.Addr().(*net.TCPAddr); ok {
		port = addr.Port
	}
	tun := gradio.NewClient(port, gradio.Options{Request: tunnelRequestImpl, Dial: tunnelDialImpl}, s.onTunnelState)
	s.mu.Lock()
	s.tunnel = tun
	s.mu.Unlock()
	tun.Start()
}

// onTunnelState records a tunnel change and wakes the TUI with
// a fresh status — and a fresh copy of whichever connection
// dialog was last shown, so the public URL lands in the dialog
// already open: the /start-mcp dialog, or a created client's
// dialog with that client's PIN (the Add flow shows it while
// the tunnel is still starting). The TUI replaces the open
// dialog only when the IDs match, so a refresh never pops a
// dialog open when none is showing.
func (s *server) onTunnelState(st gradio.State) {
	s.mu.Lock()
	s.tunnelURL = st.URL
	s.tunnelErr = st.Err
	s.mu.Unlock()
	s.host.Activity(module.ActivityEvent{
		ModuleID: ModuleID,
		Kind:     module.ActivityTunnel,
		Status:   s.status(),
		Dialog:   s.refreshDialog(),
	})
}

// noteShownDialog records which connection dialog was just
// shown: a created client's (its registry ID), or "" for the
// server dialog. Display call sites only — refreshes read it,
// never write it.
func (s *server) noteShownDialog(clientID string) {
	s.mu.Lock()
	s.shownClientID = clientID
	s.mu.Unlock()
}

// refreshDialog rebuilds the last shown connection dialog from
// current state: the client's, from its current registry entry
// (renamed since, or gone — then the server dialog), or the
// server dialog.
func (s *server) refreshDialog() *module.CommandDialog {
	s.mu.Lock()
	clientID := s.shownClientID
	s.mu.Unlock()
	if clientID != "" {
		if rec, found := s.store.Agent(clientID); found && rec.created() {
			return s.clientDialog(rec)
		}
	}
	return s.startDialog()
}

func (s *server) info() module.ServerInfo {
	s.mu.Lock()
	publicURL, publicTokenURL := s.publicURLsLocked()
	s.mu.Unlock()
	return module.ServerInfo{
		Address:        s.address,
		URL:            s.url,
		TokenURL:       s.url + "?token=" + url.QueryEscape(s.store.Token()),
		PublicURL:      publicURL,
		PublicTokenURL: publicTokenURL,
	}
}

// publicURLsLocked derives the public URLs from the tunnel
// state; the caller holds s.mu.
func (s *server) publicURLsLocked() (string, string) {
	if s.tunnelURL == "" {
		return "", ""
	}
	public := s.tunnelURL + "/mcp"
	return public, public + "?token=" + url.QueryEscape(s.store.Token())
}

// credentialURLs derives the loopback and public URLs
// carrying one credential (the global token or a created
// client's PIN); the public one is "" while the tunnel is
// down.
func (s *server) credentialURLs(credential string) (local, public string) {
	local = s.url + "?token=" + url.QueryEscape(credential)
	s.mu.Lock()
	tunnel := s.tunnelURL
	s.mu.Unlock()
	if tunnel != "" {
		public = tunnel + "/mcp?token=" + url.QueryEscape(credential)
	}
	return local, public
}

// allowedHost is the Host guard shared by /mcp, /files/ and
// /files/upload/. With the public tunnel ON, the Host must be
// loopback (direct access) or the current tunnel host (web
// clients arrive with the gradio.live Host); anything else is
// a DNS-rebinding or vhost-confusion attempt. With the tunnel
// OFF (local-only mode, the user's own Cloudflare tunnel in
// front) there is no Host guard at all: requests arrive with
// whatever hostname his tunnel carries, and the credential —
// global token or client PIN, rate-limited as always — is
// the only gate. No allowlist to maintain.
func (s *server) allowedHost(r *http.Request) bool {
	s.mu.Lock()
	tunnelOn := s.cfg.Tunnel
	s.mu.Unlock()
	if !tunnelOn {
		return true
	}
	return isLoopbackHost(r.Host) || r.Host == s.tunnelHost()
}

// tunnelHost is the current public tunnel host
// ("<random>.gradio.live"), or "" while the tunnel is down.
func (s *server) tunnelHost() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	host := s.tunnelURL
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	return host
}

// tunnelMessageLocked is the one-line tunnel state for the
// status dialog; the caller holds s.mu.
func (s *server) tunnelMessageLocked() string {
	if !s.cfg.Tunnel {
		return "Public tunnel off (mcpServer.tunnel=false): reachable from this machine only."
	}
	if s.tunnelURL != "" {
		return ""
	}
	if s.tunnelErr != "" {
		return "Public tunnel failed: " + s.tunnelErr + " — localhost only for now; retrying in the background."
	}
	return "Public tunnel starting…"
}

// fullAccessLine is the one warning line every connection
// dialog carries. The dialogs stay short on purpose: what it
// is, the URL, this line, Copy/Close — the mechanics live in
// the README and the wiki skill, not in front of the user.
const fullAccessLine = "FULL ACCESS: anyone with this URL has shell access."

// rotatePINAction is the dialog key action (Ctrl+R) that
// regenerates the global token from the /start-mcp dialog.
const rotatePINAction = "rotate-global-pin"

// migrateClientIdentities re-keys the live server state after
// a global-token rotation: connected clients, task ownership
// and share/upload link owners follow their agent to the new
// identity. The tunnel is not re-raised, project tunnels are
// untouched, created clients never move, and no link is
// revoked. It returns every identity migration it applied.
func (s *server) migrateClientIdentities() []identityMigration {
	canonical := s.store.CanonicalClientID
	seen := map[string]bool{}
	var migrations []identityMigration
	add := func(from string) string {
		to := canonical(from)
		if from != "" && to != from && !seen[from] {
			seen[from] = true
			migrations = append(migrations, identityMigration{from: from, to: to})
		}
		return to
	}
	s.mu.Lock()
	clients := make([]*client, 0, len(s.clients))
	for _, cl := range s.clients {
		clients = append(clients, cl)
	}
	for _, cl := range clients {
		oldID := cl.info.ID
		newID := add(oldID)
		if newID == oldID {
			continue
		}
		cl.info.ID = newID
		if cl.info.OriginID == oldID {
			cl.info.OriginID = newID
		}
		if cl.transportID != oldID {
			continue // MCP session id: not an identity
		}
		delete(s.clients, cl.transportID)
		cl.transportID = newID
		if existing, ok := s.clients[newID]; ok && existing != cl {
			if existing.sessionID == "" {
				existing.sessionID = cl.sessionID
			}
			if !cl.connected.IsZero() && (existing.connected.IsZero() || cl.connected.Before(existing.connected)) {
				existing.connected = cl.connected
			}
			if cl.lastSeen.After(existing.lastSeen) {
				existing.lastSeen = cl.lastSeen
			}
			continue
		}
		s.clients[newID] = cl
	}
	for taskID, owner := range s.taskOwner {
		s.taskOwner[taskID] = add(owner)
	}
	s.mu.Unlock()
	for _, mig := range s.files.migrateOwners(canonical) {
		add(mig.from)
	}
	for _, mig := range s.uploads.migrateOwners(canonical) {
		add(mig.from)
	}
	return migrations
}

// connectionDialogLines builds the short connection dialog
// body shared by the global-token and per-client dialogs: the
// public URL when the tunnel is up — the same public host the
// server already has, never a re-raised tunnel — else the
// loopback URL labeled local, with the tunnel state in one
// line while it starts or after it failed. The tunnel-state
// refresh (refreshDialog) swaps the public URL into the open
// dialog when it lands. credential names what the URL carries
// ("global token", "own PIN").
func (s *server) connectionDialogLines(credential, local, public string) ([]string, string) {
	if public != "" {
		return []string{
			"Public URL · " + credential + ":",
			public,
			"",
			fullAccessLine,
		}, public
	}
	s.mu.Lock()
	tunnelOn, tunnelErr := s.cfg.Tunnel, s.tunnelErr
	s.mu.Unlock()
	var lines []string
	switch {
	case tunnelOn && tunnelErr == "":
		lines = []string{"Public tunnel starting…"}
	case tunnelOn:
		lines = []string{"Public tunnel failed — local URL only; retrying."}
	}
	lines = append(lines,
		"Local URL · "+credential+":",
		local,
		"",
		fullAccessLine,
	)
	return lines, local
}

// startDialog builds the /start-mcp dialog: short — the URL
// with the global token, one full-access line, Copy/Close, and
// Ctrl+R to regenerate the PIN in place (press again to
// confirm; see Module.DialogAction).
func (s *server) startDialog() *module.CommandDialog {
	st := s.status()
	lines, copyText := s.connectionDialogLines("global token", st.TokenURL, st.PublicTokenURL)
	return &module.CommandDialog{
		ID:       "mcp-server",
		Title:    "MCP server",
		Lines:    lines,
		CopyText: copyText,
		KeyActions: []module.DialogKeyAction{{
			Key:          "ctrl+r",
			Label:        "rotate token",
			Action:       rotatePINAction,
			Confirm:      true,
			ConfirmLabel: "Press Ctrl+R again — global clients disconnect",
		}},
	}
}

// clientDialog builds a created client's connection dialog
// (/login-mcp Add, and c on its row to see/copy it again):
// short, like startDialog, with the client's own PIN in the
// URL. Its dialog ID is the client's, so a refresh of the
// server dialog never replaces it with the global-token URL,
// and vice versa. No Ctrl+R here: rotating a client's PIN is
// not offered unasked.
func (s *server) clientDialog(rec agentRecord) *module.CommandDialog {
	local, public := s.credentialURLs(rec.PIN)
	lines, copyText := s.connectionDialogLines("own PIN", local, public)
	return &module.CommandDialog{
		ID:       "mcp-client:" + rec.ID,
		Title:    "MCP client · " + rec.displayName(),
		Lines:    lines,
		CopyText: copyText,
	}
}

// status is a snapshot read: it must never call a host method
// that marshals onto the TUI update loop, because the TUI reads
// it from Update itself (the strip tick, /modules). Task counts
// come from TaskStatus snapshots of the tasks this server
// started, which are plain mutex reads.
func (s *server) status() module.ServerStatus {
	s.mu.Lock()
	// Distinct client identities, not connections: a web client
	// reconnecting per message is still one client.
	identities := map[string]bool{}
	for _, cl := range s.clients {
		identities[cl.info.ID] = true
	}
	clients := len(identities)
	last := s.lastActivity
	// IdleAfter is the one config value that can change live
	// (the settings screen's Idle timeout row); read it under
	// mu like setIdleAfter writes it.
	idleAfter := s.cfg.IdleAfter
	taskIDs := make([]string, 0, len(s.taskOwner))
	for id := range s.taskOwner {
		taskIDs = append(taskIDs, id)
	}
	s.mu.Unlock()
	active, queued := 0, 0
	for _, id := range taskIDs {
		if st, ok := s.host.TaskStatus(id); ok {
			switch st.State {
			case module.TaskRunning:
				active++
			case module.TaskQueued:
				queued++
			}
		}
	}
	idle := active == 0 && queued == 0 &&
		idleAfter > 0 && time.Since(last) >= idleAfter
	s.mu.Lock()
	publicURL, publicTokenURL := s.publicURLsLocked()
	message := s.tunnelMessageLocked()
	s.mu.Unlock()
	return module.ServerStatus{
		Running:        true,
		Address:        s.address,
		URL:            s.url,
		TokenURL:       s.info().TokenURL,
		PublicURL:      publicURL,
		PublicTokenURL: publicTokenURL,
		Clients:        clients,
		ActiveTasks:    active,
		QueuedTasks:    queued,
		Idle:           idle,
		IdleAfter:      idleAfter,
		LastActivity:   last,
		Message:        message,
	}
}

// setIdleAfter applies a new idle timeout to the running
// server: status reads it on every snapshot, so the strip's
// idle countdown follows at once. Port and tunnel are not
// live — they apply on restart (settings.go declares it).
func (s *server) setIdleAfter(d time.Duration) {
	s.mu.Lock()
	s.cfg.IdleAfter = d
	s.mu.Unlock()
}

// configSnapshot is the config this server run started with
// (IdleAfter as last set live): the settings screen compares
// the saved config against it to declare "applies on restart".
func (s *server) configSnapshot() serverConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// touch records an authenticated request and wakes the strip.
func (s *server) touch(kind string) {
	s.mu.Lock()
	s.lastActivity = time.Now()
	s.mu.Unlock()
	s.host.Activity(module.ActivityEvent{
		ModuleID: ModuleID,
		Kind:     kind,
		Status:   s.status(),
	})
}

// authResult is one authenticated request: how the credential
// arrived ("token-header"/"token-query" for the global token,
// "pin-header"/"pin-query" for a created client's PIN), the
// credential itself (for the global identity fingerprint in
// stableClientID; hashed there, never stored or logged), and
// the created entry the PIN identified (nil for the global
// token).
type authResult struct {
	method     string
	credential string
	created    *agentRecord
}

// authenticate checks the credential: Authorization: Bearer
// first, then ?token=. Either the global token or a created
// client's PIN authenticates (store.go Authenticate,
// constant-time); a header that is present but wrong never
// falls through to the query.
func (s *server) authenticate(r *http.Request) (authResult, bool) {
	if auth := r.Header.Get("Authorization"); auth != "" {
		if token, ok := strings.CutPrefix(auth, "Bearer "); ok {
			token = strings.TrimSpace(token)
			if created, isPIN, ok := s.store.Authenticate(token); ok {
				return authResultFor("header", token, created, isPIN), true
			}
		}
		return authResult{}, false
	}
	if token := r.URL.Query().Get("token"); token != "" {
		if created, isPIN, ok := s.store.Authenticate(token); ok {
			return authResultFor("query", token, created, isPIN), true
		}
	}
	return authResult{}, false
}

func authResultFor(via, credential string, created agentRecord, isPIN bool) authResult {
	if isPIN {
		rec := created
		return authResult{method: "pin-" + via, credential: credential, created: &rec}
	}
	return authResult{method: "token-" + via, credential: credential}
}

// normalizeClientName is the identity form of a client-reported
// name: sanitized like the display name, lower-cased, whitespace
// collapsed — "ChatGPT", " chatgpt " and "CHATGPT" are one
// client across reconnects.
func normalizeClientName(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(sanitizeClientName(name))), " ")
}

// stableClientID is the client's identity across reconnects:
// the normalized name plus a fingerprint (truncated SHA-256) of
// the credential presented — never the raw credential, and
// independent of how it was presented (header or ?token=), so
// the same client reconnecting either way keeps its tabs and
// tasks. A different name is a different client. Rotating the
// global token re-keys these identities to the new fingerprint
// (store.go RotateAndMigrate), so the same client reconnecting
// with the new URL keeps its agent, tabs and tasks.
func stableClientID(normalizedName, credential string) string {
	return "client:" + normalizedName + ":" + credentialFingerprint(credential)
}

func (s *server) handleMCP(w http.ResponseWriter, r *http.Request) {
	// Host guard: allowedHost. Origin is deliberately not
	// gated: connector traffic legitimately carries a foreign
	// Origin, and the credential is the gate — a rebound
	// browser request does not know it.
	if !s.allowedHost(r) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Failed-auth rate limit, before the token is even checked:
	// a blocked IP gets 429 + Retry-After whatever it sends.
	ip := sourceIP(r)
	if retry, blocked := s.auth.blocked(ip, time.Now()); blocked {
		writeAuthRateLimited(w, retry)
		return
	}
	auth, ok := s.authenticate(r)
	if !ok {
		if retry, tripped := s.auth.fail(ip, time.Now()); tripped {
			writeAuthRateLimited(w, retry)
			return
		}
		// The challenge names the protected-resource metadata
		// (RFC 9728) so OAuth-capable clients can discover the
		// authorization server once that phase lands. Through
		// the tunnel the public scheme is https.
		scheme := "http"
		if r.Host == s.tunnelHost() {
			scheme = "https"
		}
		metadata := scheme + "://" + r.Host + "/.well-known/oauth-protected-resource/mcp"
		w.Header().Set("WWW-Authenticate",
			fmt.Sprintf("Bearer resource_metadata=%q, scope=%q", metadata, "root offline_access"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":             "unauthorized",
			"error_description": "a valid token or client PIN is required (Authorization: Bearer or ?token=)",
		})
		return
	}
	s.auth.succeed(ip)
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		http.Error(w, "reading body", http.StatusBadRequest)
		return
	}
	if len(body) > maxBodyBytes {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	var msg mcpproto.Message
	if err := json.Unmarshal(body, &msg); err != nil {
		writeRPC(w, mcpproto.ErrorMessage(nil, mcpproto.CodeParseError, "parse error"))
		return
	}
	if msg.JSONRPC != "2.0" || msg.Method == "" {
		writeRPC(w, mcpproto.ErrorMessage(msg.ID, mcpproto.CodeInvalidRequest, "invalid request"))
		return
	}
	s.touch(module.ActivityRequest)

	// Notifications (no id) are acknowledged with 202 and no
	// body, per Streamable HTTP.
	if len(msg.ID) == 0 {
		if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
			s.noteSeen(sid)
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch msg.Method {
	case "initialize":
		s.handleInitialize(w, r, msg, auth)
	case "ping":
		if _, ok := s.resolveClient(w, r, auth); !ok {
			return
		}
		writeRPC(w, mcpproto.ResultMessage(msg.ID, map[string]any{}))
	case "tools/list":
		if _, ok := s.resolveClient(w, r, auth); !ok {
			return
		}
		writeRPC(w, mcpproto.ResultMessage(msg.ID, mcpproto.ToolsListResult{Tools: s.toolDefinitions()}))
	case "tools/call":
		cl, ok := s.resolveClient(w, r, auth)
		if !ok {
			return
		}
		s.handleCallTool(w, r, msg, cl)
	default:
		writeRPC(w, mcpproto.ErrorMessage(msg.ID, mcpproto.CodeMethodNotFound, "method not found: "+msg.Method))
	}
}

// writeAuthRateLimited answers a blocked failed-auth IP: 429
// with Retry-After in whole seconds (rounded up).
func writeAuthRateLimited(w http.ResponseWriter, retry time.Duration) {
	secs := int((retry + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", fmt.Sprintf("%d", secs))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":             "rate_limited",
		"error_description": "too many failed authentication attempts; retry later",
	})
}

func writeRPC(w http.ResponseWriter, msg mcpproto.Message) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(msg)
}

// handleInitialize registers one connection of a client and
// issues its Mcp-Session-Id. The identity behind it is stable
// (stableClientID), so a reconnecting client keeps its tabs and
// tasks; no tab is created here — connecting, listing tools or
// reading status opens nothing, the first action that needs a
// tab creates or reuses it in the host.
func (s *server) handleInitialize(w http.ResponseWriter, r *http.Request, msg mcpproto.Message, auth authResult) {
	var params mcpproto.InitializeParams
	_ = json.Unmarshal(msg.Params, &params)
	name := sanitizeClientName(params.ClientInfo.Name)
	if name == "" {
		name = "MCP client"
	}
	id, err := randomID()
	if err != nil {
		writeRPC(w, mcpproto.ErrorMessage(msg.ID, mcpproto.CodeInternalError, err.Error()))
		return
	}
	identity := stableClientID(normalizeClientName(name), auth.credential)
	originID := ""
	if auth.created != nil {
		// A PIN identifies its registry entry directly:
		// the entry id is the identity (and the tab origin
		// key), whatever name was reported.
		identity = auth.created.ID
		originID = auth.created.ID
	}
	cl := &client{
		info: module.ClientInfo{
			ID:           identity,
			Name:         name,
			ReportedName: name,
			Version:      sanitizeClientName(params.ClientInfo.Version),
			AuthMethod:   auth.method,
			Kind:         "mcp",
			OriginID:     originID,
		},
		transportID: id,
		protocol:    mcpproto.NegotiateVersion(params.ProtocolVersion),
		connected:   time.Now(),
		lastSeen:    time.Now(),
	}
	// Linking happens here: the registry entry is created or
	// refreshed (reported name/version, last seen) and saved
	// before the session is issued, so a client the user can
	// see connected is a client the Linked agents list knows.
	// A registry write failure fails the initialize visibly
	// instead of connecting an agent that silently is not
	// remembered.
	var rec agentRecord
	if auth.created != nil {
		var found bool
		rec, found, err = s.store.RegisterCreatedAgent(cl.info.ID, name, cl.info.Version, cl.connected)
		if err != nil {
			writeRPC(w, mcpproto.ErrorMessage(msg.ID, mcpproto.CodeInternalError, "recording created client: "+err.Error()))
			return
		}
		if !found {
			// Deleted between auth and initialize: the PIN
			// is revoked, and connecting never recreates a
			// created client.
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	} else {
		rec, err = s.store.RegisterAgent(cl.info.ID, name, cl.info.Version, cl.connected)
		if err != nil {
			writeRPC(w, mcpproto.ErrorMessage(msg.ID, mcpproto.CodeInternalError, "recording linked agent: "+err.Error()))
			return
		}
	}
	// The display name — a created client's own name, or a
	// linked agent's custom name when assigned — is what
	// shows from the first action on; the reported name
	// rides alongside for reported_name (and, for linked
	// agents, tab rebinds). The registry id is authoritative:
	// a request authenticated just before a PIN rotation
	// registers onto the migrated identity.
	cl.info.ID = rec.ID
	cl.info.Name = rec.displayName()
	s.addClient(cl)
	w.Header().Set("Mcp-Session-Id", id)
	s.touch(module.ActivityClient)
	instructions := "gopencode runs coding tasks in the user's project, visibly in their terminal. " +
		"Use start_task to queue a task (it returns a task_id at once), then poll get_task until it is done; " +
		"tasks from several clients run one at a time in FIFO order. " +
		"You have your own temporary tabs in their terminal: start_task without session_id uses your default tab " +
		"(created on first use, recreated if closed; reconnecting with the same client name reuses your live tabs). " +
		"Client-created sessions are separate from the user's durable sessions: they are not saved, do not survive " +
		"a gopencode restart, are discarded when closed, and are capped at 10 open per client identity — reuse or " +
		"close one at the cap. Work you do in the user's own window persists with that human session. " +
		"pass session_id to run in a specific tab — any tab from list_sessions, including the user's " +
		"current window (yours:false) or another client's tab. You have full access to every session: " +
		"yours:true only marks tabs bound to you, it is not a permission boundary, and you do not need " +
		"to open a new session to act in the user's window. list_models and set_model choose the model " +
		"of any session; close_session and rename_session manage any tab (open_session opens another temporary " +
		"one of your own, subject to the cap). Nothing you do steals their focus — every action is visible live in their " +
		"terminal, named as you, in whichever tab it lands. " +
		"FULL ACCESS: anyone with the URL and credential (the global token or a created client PIN) has it — tasks run with full access (no permission " +
		"prompts, whatever the user's /settings mode says for their own turns; deny rules still win), " +
		"and you may also call shell/read/write/edit/apply_patch/glob/grep/list/" +
		"webfetch/websearch directly. A direct call runs at once in gopencode's working directory, visibly as a " +
		"tool row in your tab, with full access (deny rules always win), queued FIFO with tasks. " +
		"Pass session_id to run it in a specific tab (any session from list_sessions, the user's " +
		"window included); omit it for your default tab. The agent does not " +
		"see direct calls in its history, and direct edits are not covered by /rewind. For long shell commands " +
		"use background:true — web clients cut a single call off after tens of seconds. " +
		"share_file shares one file from the working directory through a temporary download URL with its own " +
		"token (default 15 minutes, 5 downloads, at most 25 MiB; sensitive files always refused); for an image " +
		"it also returns an MCP image block and a text summary."
	if defs := s.host.ModuleTools(); len(defs) > 0 {
		names := make([]string, 0, len(defs))
		for _, def := range defs {
			names = append(names, def.Name)
		}
		instructions += " Additional module tools are available (" + strings.Join(names, ", ") +
			"): see their descriptions in tools/list; they act on this machine, are shared between " +
			"clients, and every action is visible in the user's terminal, naming you."
	}
	writeRPC(w, mcpproto.ResultMessage(msg.ID, mcpproto.InitializeResult{
		ProtocolVersion: cl.protocol,
		Capabilities:    map[string]any{"tools": map[string]any{"listChanged": false}},
		ServerInfo:      mcpproto.Implementation{Name: "gopencode", Version: s.opts.AppVersion, Title: "gopencode"},
		Instructions:    instructions,
	}))
}

// resolveClient finds the calling client: by Mcp-Session-Id when
// sent, else an implicit identity for session-less callers: a
// created client's PIN resolves to its registry entry
// directly, and a global-token caller gets the User-Agent
// identity (the full User-Agent, bounded, not the truncated
// display name, so agents sharing a long prefix stay
// distinct) — stable across calls like an initialized
// client's, and just as tab-less until an action needs one.
//
// An Mcp-Session-Id this server does not know — issued before
// a restart, a tunnel reconnect or an idle cleanup — is
// re-linked instead of rejected: Streamable HTTP prescribes
// 404 so the client re-initializes, but web clients do not
// reliably do that and the conversation dies. Auth has
// already passed when this runs, so the identity comes from
// the credential on this very request (relinkClient), never
// from the presented id, and the id is bound to that identity
// so later calls keep working with tab, name and tasks
// intact. The one 404 left: a session this server knows but
// issued to a different credential — a created client's
// session presented with the global token or another PIN, or
// the reverse — is never re-bound under the caller.
func (s *server) resolveClient(w http.ResponseWriter, r *http.Request, auth authResult) (*client, bool) {
	if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
		s.mu.Lock()
		cl, known := s.clients[sid]
		owned := known && authOwnsClient(auth, cl)
		if owned {
			cl.lastSeen = time.Now()
		}
		s.mu.Unlock()
		if owned {
			return cl, true
		}
		if known {
			http.Error(w, "unknown session; re-initialize", http.StatusNotFound)
			return nil, false
		}
		return s.relinkClient(r, auth, sid), true
	}
	name := sanitizeClientName(r.UserAgent())
	if name == "" {
		name = "MCP client"
	}
	var id, originID string
	if auth.created != nil {
		id = auth.created.ID
		originID = auth.created.ID
	} else {
		identityName := strings.Join(strings.Fields(strings.ToLower(r.UserAgent())), " ")
		if runes := []rune(identityName); len(runes) > 256 {
			identityName = string(runes[:256])
		}
		if identityName == "" {
			identityName = "mcp client"
		}
		id = stableClientID(identityName, auth.credential)
		// Authenticated just before a rotation: resolve to
		// the migrated identity, not the rotated-out one.
		id = s.store.CanonicalClientID(id)
	}
	s.mu.Lock()
	cl, ok := s.clients[id]
	if ok {
		cl.lastSeen = time.Now()
		cl.info.AuthMethod = auth.method
	}
	s.mu.Unlock()
	if ok {
		// A created client renamed since its implicit
		// connection cached shows its current name.
		if auth.created != nil {
			cl.info.Name = auth.created.displayName()
			if auth.created.ReportedName != "" {
				cl.info.ReportedName = auth.created.ReportedName
			}
		}
		return cl, true
	}
	cl = &client{
		info:        module.ClientInfo{ID: id, Name: name, ReportedName: name, AuthMethod: auth.method, Kind: "mcp", OriginID: originID},
		transportID: id,
		connected:   time.Now(),
		lastSeen:    time.Now(),
	}
	if auth.created != nil {
		// A session-less PIN caller is the created client
		// itself: its created name shows whatever the
		// User-Agent says; linking (reported name, last
		// seen) still happens on initialize only.
		cl.info.Name = auth.created.displayName()
		if auth.created.ReportedName != "" {
			cl.info.ReportedName = auth.created.ReportedName
		}
	} else if rec, found := s.store.Agent(id); found {
		// A session-less global-token caller is not linked
		// (no initialize), but if its identity is a linked
		// agent with a custom name, it still shows under
		// that name.
		cl.info.Name = rec.displayName()
		cl.info.ReportedName = rec.ReportedName
	}
	s.addClient(cl)
	return cl, true
}

// relinkClient binds an unknown Mcp-Session-Id to the identity
// the request's credential resolves to and returns that
// client. A created client's PIN is its registry entry. The
// global token resolves to the linked agent whose identity
// this credential keys — the registry entry a previous
// initialize created, matched by recomputing its stable id
// from the reported name and this credential — so the client
// keeps its name, tab and tasks across a restart; with
// several linked agents on the one token, a User-Agent naming
// one wins, else the most recently seen. No registry match
// (never initialized) falls back to the session-less
// User-Agent identity. The presented session id contributes
// nothing to the identity: it is only the transport key the
// client will keep presenting.
func (s *server) relinkClient(r *http.Request, auth authResult, sid string) *client {
	uaName := sanitizeClientName(r.UserAgent())
	if uaName == "" {
		uaName = "MCP client"
	}
	info := module.ClientInfo{Name: uaName, ReportedName: uaName, AuthMethod: auth.method, Kind: "mcp"}
	if auth.created != nil {
		info.ID = auth.created.ID
		info.OriginID = auth.created.ID
		info.Name = auth.created.displayName()
		if auth.created.ReportedName != "" {
			info.ReportedName = auth.created.ReportedName
		}
		info.Version = auth.created.Version
	} else if rec, found := s.linkedAgentForCredential(auth.credential, r.UserAgent()); found {
		info.ID = rec.ID
		info.Name = rec.displayName()
		info.ReportedName = rec.ReportedName
		info.Version = rec.Version
	} else {
		identityName := strings.Join(strings.Fields(strings.ToLower(r.UserAgent())), " ")
		if runes := []rune(identityName); len(runes) > 256 {
			identityName = string(runes[:256])
		}
		if identityName == "" {
			identityName = "mcp client"
		}
		info.ID = s.store.CanonicalClientID(stableClientID(identityName, auth.credential))
		if rec, found := s.store.Agent(info.ID); found {
			info.Name = rec.displayName()
			info.ReportedName = rec.ReportedName
		}
	}
	// A live connection of the same identity (another transport
	// id, or the implicit one) carries the freshest display
	// info; the re-linked entry shares it.
	s.mu.Lock()
	for _, other := range s.clients {
		if other.info.ID == info.ID {
			info = other.info
			info.AuthMethod = auth.method
			break
		}
	}
	s.mu.Unlock()
	cl := &client{
		info:        info,
		transportID: sid,
		protocol:    mcpproto.NegotiateVersion(""),
		connected:   time.Now(),
		lastSeen:    time.Now(),
	}
	s.addClient(cl)
	s.touch(module.ActivityClient)
	return cl
}

// linkedAgentForCredential finds the linked (non-created)
// registry entry whose stable identity this credential keys:
// the entry a previous initialize with the global token
// created. Several agents can share the one token under
// different reported names; a User-Agent naming one of them
// wins, else the most recently seen is the best guess — the
// credential already grants full access either way, so this
// only decides which of the user's own agents the re-linked
// session continues as.
func (s *server) linkedAgentForCredential(credential, userAgent string) (agentRecord, bool) {
	ua := normalizeClientName(userAgent)
	var best *agentRecord
	for _, rec := range s.store.Agents() {
		if rec.created() {
			continue
		}
		candidate := s.store.CanonicalClientID(stableClientID(normalizeClientName(rec.ReportedName), credential))
		if candidate != rec.ID {
			continue
		}
		if ua != "" && normalizeClientName(rec.ReportedName) != "" &&
			strings.Contains(ua, normalizeClientName(rec.ReportedName)) {
			return rec, true
		}
		if best == nil || rec.LastSeen.After(best.LastSeen) {
			found := rec
			best = &found
		}
	}
	if best == nil {
		return agentRecord{}, false
	}
	return *best, true
}

// authOwnsClient reports whether the credential behind auth
// is the one the session's client connected with: a created
// client's sessions answer only to its own PIN, and a PIN
// never answers for a global-token session.
func authOwnsClient(auth authResult, cl *client) bool {
	if auth.created != nil {
		return cl.info.ID == auth.created.ID
	}
	return cl.info.OriginID == ""
}

// displayNameFor is the current display name of a client
// snapshot (an upload's owner, taken at request time): the
// registry's custom name when one is assigned now, else the
// snapshot's name.
func (s *server) displayNameFor(info module.ClientInfo) string {
	if rec, found := s.store.Agent(info.ID); found {
		return rec.displayName()
	}
	return info.Name
}

func (s *server) addClient(cl *client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.clients) >= maxClients {
		// Evict the least recently seen client with no tasks
		// in flight; a full registry of busy clients keeps
		// growing rather than dropping work.
		var oldest *client
		for _, c := range s.clients {
			if s.clientHasTasksLocked(c.info.ID) {
				continue
			}
			if oldest == nil || c.lastSeen.Before(oldest.lastSeen) {
				oldest = c
			}
		}
		if oldest != nil {
			delete(s.clients, oldest.transportID)
		}
	}
	s.clients[cl.transportID] = cl
}

func (s *server) clientHasTasksLocked(clientID string) bool {
	for _, owner := range s.taskOwner {
		if owner == clientID {
			return true
		}
	}
	return false
}

func (s *server) noteSeen(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cl, ok := s.clients[sessionID]; ok {
		cl.lastSeen = time.Now()
	}
}

// clientList snapshots the connected clients, oldest first,
// without MCP session ids (those are credentials of a sort).
// Connections of one stable identity collapse into one entry —
// a client reconnecting per message is one client, with its
// earliest connect time, latest sighting and known tab.
func (s *server) clientList() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	byIdentity := map[string]*client{}
	for _, cl := range s.clients {
		merged, ok := byIdentity[cl.info.ID]
		if !ok {
			copy := *cl
			byIdentity[cl.info.ID] = &copy
			continue
		}
		if cl.connected.Before(merged.connected) {
			merged.connected = cl.connected
		}
		if cl.lastSeen.After(merged.lastSeen) {
			merged.lastSeen = cl.lastSeen
			merged.info = cl.info
		}
		if merged.sessionID == "" {
			merged.sessionID = cl.sessionID
		}
	}
	clients := make([]*client, 0, len(byIdentity))
	for _, cl := range byIdentity {
		clients = append(clients, cl)
	}
	sort.Slice(clients, func(i, j int) bool { return clients[i].connected.Before(clients[j].connected) })
	out := make([]map[string]any, 0, len(clients))
	for _, cl := range clients {
		out = append(out, map[string]any{
			// name is the display name (the custom name
			// when the user assigned one); reported_name
			// is what the client called itself. The stable
			// id (a credential fingerprint) is never
			// reported.
			"name":          cl.info.Name,
			"reported_name": reportedNameOf(cl.info),
			"version":       cl.info.Version,
			"auth_method":   cl.info.AuthMethod,
			"session_id":    cl.sessionID,
			"connected_at":  cl.connected.Format(time.RFC3339),
			"last_seen_at":  cl.lastSeen.Format(time.RFC3339),
		})
	}
	return out
}

func randomID() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// reportedNameOf is what a client reported, falling back to
// its display name when no separate reported name was kept.
func reportedNameOf(info module.ClientInfo) string {
	if info.ReportedName != "" {
		return info.ReportedName
	}
	return info.Name
}

// sanitizeClientName keeps printable ASCII, bounded: client
// names land in tab titles and status answers.
func sanitizeClientName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		if r >= 0x20 && r < 0x7f {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func isLoopbackHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
