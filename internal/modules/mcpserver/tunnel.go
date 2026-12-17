package mcpserver

// The public tunnel: a pure-Go client for the Gradio share
// servers (huggingface/frp protocol, §4 of the plan), so web
// clients — Claude web, ChatGPT web, Muse web — can reach the
// loopback MCP server through a temporary https://*.gradio.live
// URL. No downloaded binary, no CGO, works on Windows.
//
// Flow, verified live before this file was written:
//   GET https://api.gradio.app/v3/tunnel-request
//     -> {host, port, root_ca}
//   TCP dial (or HTTP CONNECT via $HTTPS_PROXY) + plain TLS
//     against that CA -> yamux session -> control stream
//   plaintext Login -> LoginResp (run_id)
//   AES-CFB control stream -> NewProxy (http, subdomain random,
//     no encryption/compression) -> NewProxyResp (public URL)
//   ReqWorkConn -> new yamux stream -> NewWorkConn ->
//     StartWorkConn -> byte pipe to 127.0.0.1:<local port>
//
// The URL changes on every reconnect and expires (72 h–7 d);
// it dies with the process. The tunnel runs in the background
// and retries with backoff; a dead tunnel never stops the
// local server — /start-mcp keeps working on loopback and says
// so. Disable it with mcpServer.tunnel=false in settings.json.

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/modules/mcpserver/yamux"
)

const (
	gradioTunnelRequestURL = "https://api.gradio.app/v3/tunnel-request"
	tunnelRequestTimeout   = 15 * time.Second
	tunnelDialTimeout      = 15 * time.Second
	tunnelLoginTimeout     = 10 * time.Second
	tunnelHeartbeatEvery   = 30 * time.Second
	tunnelMaxBackoff       = 20 * time.Second
)

// tunnelState is one tunnel status change, delivered to the
// module on its callback. URL is empty while down; Err explains
// a failure ("" while up or still starting).
type tunnelState struct {
	URL string
	Err string
}

// tunnelServer is one answer from the tunnel-request endpoint.
type tunnelServer struct {
	Host   string `json:"host"`
	Port   int    `json:"port"`
	RootCA string `json:"root_ca"`
}

// tunnelOptions are the tunnel client's injectable edges:
// request answers "which share server", dial connects to it
// (TLS included). Production defaults hit the live Gradio
// endpoint; tests inject fakes.
type tunnelOptions struct {
	request func(ctx context.Context) (tunnelServer, error)
	dial    func(ctx context.Context, srv tunnelServer) (net.Conn, error)
}

// tunnelRequestImpl / tunnelDialImpl are the production edges
// defaultTunnelOptions uses. Tests override them (restoring
// after) to point the tunnel at a fake share server.
var (
	tunnelRequestImpl = requestTunnelServer
	tunnelDialImpl    = dialTunnelServer
)

func defaultTunnelOptions() tunnelOptions {
	return tunnelOptions{request: tunnelRequestImpl, dial: tunnelDialImpl}
}

// tunnelClient owns one tunnel: it (re)connects until stopped,
// reporting each URL or failure on onChange.
type tunnelClient struct {
	localPort int
	opts      tunnelOptions
	onChange  func(tunnelState)

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu      sync.Mutex
	url     string
	lastErr string
}

func newTunnelClient(localPort int, opts tunnelOptions, onChange func(tunnelState)) *tunnelClient {
	return &tunnelClient{localPort: localPort, opts: opts, onChange: onChange, done: make(chan struct{})}
}

// Start launches the reconnect loop. It returns at once; the
// URL arrives on onChange.
func (t *tunnelClient) Start() {
	t.ctx, t.cancel = context.WithCancel(context.Background())
	go t.loop()
}

// Stop ends the loop and closes any live session. It waits
// briefly for the loop to exit.
func (t *tunnelClient) Stop() {
	if t.cancel != nil {
		t.cancel()
	}
	select {
	case <-t.done:
	case <-time.After(5 * time.Second):
	}
}

// URL is the current public URL, or "" while the tunnel is down.
func (t *tunnelClient) URL() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.url
}

func (t *tunnelClient) setState(url, errText string) {
	t.mu.Lock()
	changed := url != t.url || errText != t.lastErr
	t.url, t.lastErr = url, errText
	t.mu.Unlock()
	if changed && t.onChange != nil {
		t.onChange(tunnelState{URL: url, Err: errText})
	}
}

func (t *tunnelClient) loop() {
	defer close(t.done)
	backoff := time.Second
	for {
		if t.ctx.Err() != nil {
			return
		}
		err := t.runOnce(t.ctx)
		if t.ctx.Err() != nil {
			return
		}
		t.setState("", errText(err))
		select {
		case <-t.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > tunnelMaxBackoff {
			backoff = tunnelMaxBackoff
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// runOnce performs one full tunnel lifetime: request, dial,
// login, proxy registration, then serving work connections
// until the control stream dies. It returns when the tunnel
// drops (nil only on context cancel).
func (t *tunnelClient) runOnce(ctx context.Context) error {
	reqCtx, cancel := context.WithTimeout(ctx, tunnelRequestTimeout)
	srv, err := t.opts.request(reqCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("tunnel request: %w", err)
	}
	if srv.Host == "" || srv.Port == 0 {
		return fmt.Errorf("tunnel request: incomplete server answer")
	}

	dialCtx, cancel := context.WithTimeout(ctx, tunnelDialTimeout)
	conn, err := t.opts.dial(dialCtx, srv)
	cancel()
	if err != nil {
		return fmt.Errorf("tunnel dial: %w", err)
	}
	defer conn.Close()

	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.KeepAliveInterval = tunnelHeartbeatEvery
	session, err := yamux.Client(conn, cfg)
	if err != nil {
		return fmt.Errorf("tunnel yamux: %w", err)
	}
	defer session.Close()

	ctl, err := session.OpenStream()
	if err != nil {
		return fmt.Errorf("tunnel control stream: %w", err)
	}
	defer ctl.Close()

	// The Login goes plaintext; the server reads the first
	// message raw. It answers with the run_id.
	_ = ctl.SetDeadline(time.Now().Add(tunnelLoginTimeout))
	ts := time.Now().Unix()
	login := frpLogin{
		Version:      frpVersion,
		Os:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		PoolCount:    1,
		Timestamp:    ts,
		PrivilegeKey: frpAuthKey("", ts),
	}
	if err := frpWriteMsg(ctl, frpTypeLogin, login); err != nil {
		return fmt.Errorf("tunnel login write: %w", err)
	}
	var loginResp frpLoginResp
	if _, err := frpReadInto(ctl, &loginResp); err != nil {
		return fmt.Errorf("tunnel login read: %w", err)
	}
	if loginResp.Error != "" {
		return fmt.Errorf("tunnel login refused: %s", loginResp.Error)
	}
	if loginResp.RunID == "" {
		return fmt.Errorf("tunnel login: empty run id")
	}
	_ = ctl.SetDeadline(time.Time{})

	// From here the control stream is AES-CFB wrapped (empty
	// token, as the share servers run).
	cw, err := newFRPCryptoWriter(ctl, "")
	if err != nil {
		return fmt.Errorf("tunnel crypto: %w", err)
	}
	cr := newFRPCryptoReader(ctl, "")

	token, err := frpRandomToken()
	if err != nil {
		return fmt.Errorf("tunnel token: %w", err)
	}
	proxy := frpNewProxy{
		ProxyName: frpProxyName(token),
		ProxyType: "http",
		SubDomain: "random",
	}
	if err := frpWriteMsg(cw, frpTypeNewProxy, proxy); err != nil {
		return fmt.Errorf("tunnel proxy write: %w", err)
	}
	// The server sends ReqWorkConn x poolCount right after the
	// login, so one can beat the NewProxyResp here: read until
	// the proxy reply lands, dispatching work requests and
	// heartbeats on the way.
	_ = ctl.SetDeadline(time.Now().Add(tunnelLoginTimeout))
	for {
		typ, body, err := frpReadFrame(cr)
		if err != nil {
			return fmt.Errorf("tunnel proxy read: %w", err)
		}
		switch typ {
		case frpTypeNewProxyResp:
			var proxyResp frpNewProxyResp
			if err := json.Unmarshal(body, &proxyResp); err != nil {
				return fmt.Errorf("tunnel proxy reply: %w", err)
			}
			if proxyResp.Error != "" {
				return fmt.Errorf("tunnel proxy refused: %s", proxyResp.Error)
			}
			if proxyResp.RemoteAddr == "" {
				return fmt.Errorf("tunnel proxy: empty public URL")
			}
			_ = ctl.SetDeadline(time.Time{})
			t.setState(proxyResp.RemoteAddr, "")
			// Serve the control stream until it dies: work
			// requests, heartbeats, reconnect on any error.
			return t.serveControl(ctx, session, loginResp.RunID, cw, cr)
		case frpTypeReqWorkConn:
			go t.handleWorkConn(ctx, session, loginResp.RunID)
		case frpTypePing:
			_ = frpWriteMsg(cw, frpTypePong, frpPong{})
		case frpTypePong:
			// Heartbeat reply; nothing to do.
		}
	}
}

// serveControl reads control messages until the stream ends or
// the context is cancelled. It owns the heartbeat ticker.
func (t *tunnelClient) serveControl(ctx context.Context, session *yamux.Session, runID string, cw io.Writer, cr io.Reader) error {
	hb := time.NewTicker(tunnelHeartbeatEvery)
	defer hb.Stop()
	errCh := make(chan error, 1)
	go func() {
		for {
			typ, _, err := frpReadFrame(cr)
			if err != nil {
				errCh <- err
				return
			}
			switch typ {
			case frpTypeReqWorkConn:
				go t.handleWorkConn(ctx, session, runID)
			case frpTypePong:
				// Heartbeat reply; nothing to do.
			case frpTypePing:
				_ = frpWriteMsg(cw, frpTypePong, frpPong{})
			default:
				// Unknown control message: ignore, the
				// server speaks only the types above.
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errCh:
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("tunnel control: %w", err)
		case <-hb.C:
			if err := frpWriteMsg(cw, frpTypePing, frpPing{}); err != nil {
				return fmt.Errorf("tunnel heartbeat: %w", err)
			}
		}
	}
}

// handleWorkConn answers one ReqWorkConn: a fresh yamux stream
// carrying a plaintext NewWorkConn, then a plain byte pipe to
// the local MCP server until either side closes.
func (t *tunnelClient) handleWorkConn(ctx context.Context, session *yamux.Session, runID string) {
	stream, err := session.OpenStream()
	if err != nil {
		return
	}
	defer stream.Close()
	_ = stream.SetDeadline(time.Now().Add(tunnelLoginTimeout))
	if err := frpWriteMsg(stream, frpTypeNewWorkConn, frpNewWorkConn{RunID: runID}); err != nil {
		return
	}
	var start frpStartWorkConn
	typ, err := frpReadInto(stream, &start)
	if err != nil || typ != frpTypeStartWorkConn {
		return
	}
	if start.Error != "" {
		return
	}
	_ = stream.SetDeadline(time.Time{})
	local, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", t.localPort), 10*time.Second)
	if err != nil {
		return
	}
	defer local.Close()
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(local, stream)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(stream, local)
		done <- struct{}{}
	}()
	select {
	case <-ctx.Done():
	case <-done:
	}
}

// requestTunnelServer asks the Gradio endpoint for a share
// server. The default HTTP client honours $HTTPS_PROXY.
func requestTunnelServer(ctx context.Context) (tunnelServer, error) {
	var out tunnelServer
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gradioTunnelRequestURL, nil)
	if err != nil {
		return out, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var list []tunnelServer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list); err != nil {
		return out, err
	}
	if len(list) == 0 {
		return out, fmt.Errorf("empty tunnel server list")
	}
	return list[0], nil
}

// dialTunnelServer connects to a share server: TCP dial (via
// HTTP CONNECT through $HTTPS_PROXY when set) plus a plain TLS
// handshake against the tunnel's root CA. No 0x17 head byte:
// the share server accepts a standard ClientHello, and the
// head byte fails when a proxy coalesces it with the
// ClientHello.
func dialTunnelServer(ctx context.Context, srv tunnelServer) (net.Conn, error) {
	addr := net.JoinHostPort(srv.Host, fmt.Sprint(srv.Port))
	raw, err := dialViaProxy(ctx, addr)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(srv.RootCA)) {
		raw.Close()
		return nil, fmt.Errorf("tunnel root CA does not parse")
	}
	tlsConn := tls.Client(raw, &tls.Config{
		RootCAs:    pool,
		ServerName: srv.Host,
		MinVersion: tls.VersionTLS12,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return tlsConn, nil
}

// dialViaProxy dials addr directly, or via HTTP CONNECT through
// $HTTPS_PROXY/$HTTP_PROXY when one is configured (the VM
// egresses through an authenticating proxy; a normal PC dials
// directly). This mirrors frpc's http_proxy support.
func dialViaProxy(ctx context.Context, addr string) (net.Conn, error) {
	proxyURL := os.Getenv("HTTPS_PROXY")
	if proxyURL == "" {
		proxyURL = os.Getenv("HTTP_PROXY")
	}
	if proxyURL == "" {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("bad proxy URL: %w", err)
	}
	proxyAddr := u.Host
	if !strings.Contains(proxyAddr, ":") {
		proxyAddr += ":8080"
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	var req strings.Builder
	req.WriteString("CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n")
	if u.User != nil {
		pw, _ := u.User.Password()
		cred := u.User.Username() + ":" + pw
		req.WriteString("Proxy-Authorization: Basic " +
			base64.StdEncoding.EncodeToString([]byte(cred)) + "\r\n")
	}
	req.WriteString("\r\n")
	if _, err := io.WriteString(conn, req.String()); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil {
		conn.Close()
		return nil, err
	}
	if !strings.Contains(status, " 200") {
		conn.Close()
		return nil, fmt.Errorf("proxy CONNECT %s: %s", addr, strings.TrimSpace(status))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			conn.Close()
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	if br.Buffered() > 0 {
		conn.Close()
		return nil, fmt.Errorf("proxy left buffered bytes after CONNECT")
	}
	return conn, nil
}
