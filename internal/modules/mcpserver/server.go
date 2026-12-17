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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/mcpproto"
	"github.com/ThowiLabs/gopencode/internal/module"
)

// The MCP endpoint: Streamable HTTP, POST /mcp only, the legacy
// initialize dialect (mcpproto). Stateless per request except for
// the client registry: initialize issues an Mcp-Session-Id, and
// each session is one connected client with its own identity,
// auth method and dedicated TUI tab. Several clients are
// connected at once; nothing here assumes a single one.
//
// Auth: the persistent static token, as an Authorization:
// Bearer header or a ?token= query parameter. No or invalid
// credential answers 401 with a WWW-Authenticate challenge
// pointing at the protected-resource metadata, so the OAuth
// phase can plug in without changing the endpoint. The token
// is never logged.
//
// The listener binds loopback only; the public tunnel
// (tunnel.go) forwards web-client traffic to it.

const (
	maxBodyBytes    = 2 << 20 // 2 MiB request cap
	maxClients      = 128
	maxPromptChars  = 100_000
	maxResultChars  = 30_000
	maxWaitSeconds  = 20
	defaultWaitSecs = 20
)

// client is one connected MCP client (one Mcp-Session-Id, or the
// implicit identity of a session-less caller).
type client struct {
	info      module.ClientInfo
	sessionID string // gopencode tab id, once ensured
	protocol  string
	connected time.Time
	lastSeen  time.Time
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
	clients      map[string]*client // by MCP session id / implicit id
	taskOwner    map[string]string  // task id -> client id
	lastActivity time.Time
	tunnel       *tunnelClient
	tunnelURL    string
	tunnelErr    string
}

func newServer(host module.TaskHost, opts module.StartOptions, cfg serverConfig, store *secretStore) *server {
	ctx, cancel := context.WithCancel(context.Background())
	return &server{
		host:         host,
		opts:         opts,
		cfg:          cfg,
		store:        store,
		ctx:          ctx,
		cancel:       cancel,
		clients:      map[string]*client{},
		taskOwner:    map[string]string{},
		lastActivity: time.Now(),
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
	tun := newTunnelClient(port, defaultTunnelOptions(), s.onTunnelState)
	s.mu.Lock()
	s.tunnel = tun
	s.mu.Unlock()
	tun.Start()
}

// onTunnelState records a tunnel change and wakes the TUI with
// a fresh status — and a fresh dialog when one is open, so the
// public URL lands in the /start-mcp dialog that is already
// showing "starting…".
func (s *server) onTunnelState(st tunnelState) {
	s.mu.Lock()
	s.tunnelURL = st.URL
	s.tunnelErr = st.Err
	s.mu.Unlock()
	s.host.Activity(module.ActivityEvent{
		ModuleID: ModuleID,
		Kind:     module.ActivityTunnel,
		Status:   s.status(),
		Dialog:   s.startDialog(),
	})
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

// startDialog builds the /start-mcp dialog: the public URL
// first when the tunnel is up (that is the one to paste into
// Claude web, ChatGPT web or Muse web), the loopback URL
// otherwise, with the tunnel state said honestly.
func (s *server) startDialog() *module.CommandDialog {
	st := s.status()
	lines := []string{
		"Listening on " + st.Address + " (loopback only).",
		"",
	}
	if st.PublicURL != "" {
		lines = append(lines,
			"Public URL (temporary, expires in 72 h–7 d; a new one is issued on reconnect):",
			st.PublicTokenURL,
			"",
			"Paste that URL into Claude web, ChatGPT web or Muse web as a custom MCP connector. "+
				"Anyone with the URL and token reaches an agent with shell access on this machine — "+
				"treat it like a password.",
		)
	} else {
		lines = append(lines,
			"URL with token (treat it like a password):",
			st.TokenURL,
			"",
			"This URL only works from this machine.",
		)
	}
	lines = append(lines,
		"",
		"Authenticate with that token as an Authorization: "+
			"Bearer header or the ?token= above. Each client "+
			"gets its own tabs; tasks run one at a time, in "+
			"order, under your /settings permission mode.",
		"",
		fmt.Sprintf("Idle after %s without a task or request; listening until /stop-mcp.", idleText(st.IdleAfter)),
	)
	if st.Message != "" {
		lines = append(lines, "", st.Message)
	}
	copyText := st.TokenURL
	if st.PublicTokenURL != "" {
		copyText = st.PublicTokenURL
	}
	return &module.CommandDialog{
		Title:    "MCP server",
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
	clients := len(s.clients)
	last := s.lastActivity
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
		s.cfg.IdleAfter > 0 && time.Since(last) >= s.cfg.IdleAfter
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
		IdleAfter:      s.cfg.IdleAfter,
		LastActivity:   last,
		Message:        message,
	}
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

// authenticate checks the static token: Authorization: Bearer
// first, then ?token=. It returns the auth method name.
func (s *server) authenticate(r *http.Request) (string, bool) {
	if auth := r.Header.Get("Authorization"); auth != "" {
		if token, ok := strings.CutPrefix(auth, "Bearer "); ok && s.store.Check(strings.TrimSpace(token)) {
			return "token-header", true
		}
		return "", false
	}
	if token := r.URL.Query().Get("token"); token != "" && s.store.Check(token) {
		return "token-query", true
	}
	return "", false
}

func (s *server) handleMCP(w http.ResponseWriter, r *http.Request) {
	// The Host must be loopback (direct access) or the current
	// tunnel host (web clients arrive with the gradio.live
	// Host). Anything else is a DNS-rebinding or vhost-confusion
	// attempt. Origin is deliberately not gated: connector
	// traffic legitimately carries a foreign Origin, and the
	// token is the credential — a rebound browser request does
	// not know it.
	if !isLoopbackHost(r.Host) && r.Host != s.tunnelHost() {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	authMethod, ok := s.authenticate(r)
	if !ok {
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
			"error_description": "a valid token is required (Authorization: Bearer or ?token=)",
		})
		return
	}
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
		s.handleInitialize(w, r, msg, authMethod)
	case "ping":
		if _, ok := s.resolveClient(w, r, authMethod); !ok {
			return
		}
		writeRPC(w, mcpproto.ResultMessage(msg.ID, map[string]any{}))
	case "tools/list":
		if _, ok := s.resolveClient(w, r, authMethod); !ok {
			return
		}
		writeRPC(w, mcpproto.ResultMessage(msg.ID, mcpproto.ToolsListResult{Tools: toolDefinitions()}))
	case "tools/call":
		cl, ok := s.resolveClient(w, r, authMethod)
		if !ok {
			return
		}
		s.handleCallTool(w, r, msg, cl)
	default:
		writeRPC(w, mcpproto.ErrorMessage(msg.ID, mcpproto.CodeMethodNotFound, "method not found: "+msg.Method))
	}
}

func writeRPC(w http.ResponseWriter, msg mcpproto.Message) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(msg)
}

// handleInitialize registers a new client, issues its
// Mcp-Session-Id and ensures its dedicated tab, so a connected
// client is visible in the TUI before its first task.
func (s *server) handleInitialize(w http.ResponseWriter, r *http.Request, msg mcpproto.Message, authMethod string) {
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
	cl := &client{
		info: module.ClientInfo{
			ID:         id,
			Name:       name,
			Version:    sanitizeClientName(params.ClientInfo.Version),
			AuthMethod: authMethod,
			Kind:       "mcp",
		},
		protocol:  mcpproto.NegotiateVersion(params.ProtocolVersion),
		connected: time.Now(),
		lastSeen:  time.Now(),
	}
	s.addClient(cl)
	if info, err := s.host.EnsureClient(r.Context(), cl.info); err == nil {
		s.mu.Lock()
		cl.sessionID = info.ID
		s.mu.Unlock()
	}
	w.Header().Set("Mcp-Session-Id", id)
	s.touch(module.ActivityClient)
	writeRPC(w, mcpproto.ResultMessage(msg.ID, mcpproto.InitializeResult{
		ProtocolVersion: cl.protocol,
		Capabilities:    map[string]any{"tools": map[string]any{"listChanged": false}},
		ServerInfo:      mcpproto.Implementation{Name: "gopencode", Version: s.opts.AppVersion, Title: "gopencode"},
		Instructions: "gopencode runs coding tasks in the user's project, visibly in their terminal. " +
			"Use start_task to queue a task (it returns a task_id at once), then poll get_task until it is done; " +
			"tasks from several clients run one at a time in FIFO order. " +
			"You have your own tabs in their terminal: start_task without session_id uses your default tab " +
			"(created on first use, recreated if closed); pass session_id to continue a specific tab of yours " +
			"(open_session opens another, list_sessions marks yours with yours:true). " +
			"list_models and set_model choose the model of your own sessions; close_session and rename_session " +
			"manage your tabs. You cannot touch the user's own tabs or another client's, and nothing you do " +
			"steals their focus — every action is visible live in their terminal. " +
			"Permissions follow the user's /settings mode exactly, like a local turn; " +
			"a permission or question prompt appears on their screen and the task waits for their answer.",
	}))
}

// resolveClient finds the calling client: by Mcp-Session-Id when
// sent (unknown id -> 404, so the client re-initializes), else
// an implicit identity from the auth method and User-Agent for
// session-less callers.
func (s *server) resolveClient(w http.ResponseWriter, r *http.Request, authMethod string) (*client, bool) {
	if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
		s.mu.Lock()
		cl, ok := s.clients[sid]
		if ok {
			cl.lastSeen = time.Now()
		}
		s.mu.Unlock()
		if !ok {
			http.Error(w, "unknown session; re-initialize", http.StatusNotFound)
			return nil, false
		}
		return cl, true
	}
	id := "implicit:" + authMethod + ":" + sanitizeClientName(r.UserAgent())
	s.mu.Lock()
	cl, ok := s.clients[id]
	if ok {
		cl.lastSeen = time.Now()
	}
	s.mu.Unlock()
	if ok {
		return cl, true
	}
	name := sanitizeClientName(r.UserAgent())
	if name == "" {
		name = "MCP client"
	}
	cl = &client{
		info:      module.ClientInfo{ID: id, Name: name, AuthMethod: authMethod, Kind: "mcp"},
		connected: time.Now(),
		lastSeen:  time.Now(),
	}
	s.addClient(cl)
	if info, err := s.host.EnsureClient(r.Context(), cl.info); err == nil {
		s.mu.Lock()
		cl.sessionID = info.ID
		s.mu.Unlock()
	}
	return cl, true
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
			delete(s.clients, oldest.info.ID)
		}
	}
	s.clients[cl.info.ID] = cl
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
func (s *server) clientList() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	clients := make([]*client, 0, len(s.clients))
	for _, cl := range s.clients {
		clients = append(clients, cl)
	}
	sort.Slice(clients, func(i, j int) bool { return clients[i].connected.Before(clients[j].connected) })
	out := make([]map[string]any, 0, len(clients))
	for _, cl := range clients {
		out = append(out, map[string]any{
			"name":         cl.info.Name,
			"version":      cl.info.Version,
			"auth_method":  cl.info.AuthMethod,
			"session_id":   cl.sessionID,
			"connected_at": cl.connected.Format(time.RFC3339),
			"last_seen_at": cl.lastSeen.Format(time.RFC3339),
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
