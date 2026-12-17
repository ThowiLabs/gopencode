package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/modules/mcpserver/yamux"
)

// fakeFRPServer is a minimal share server for tunnel tests: it
// speaks the frp protocol over yamux on a plain TCP listener
// (no TLS; the test dial bypasses TLS), registers one proxy,
// and forwards its fake public endpoint (the vhost listener) to
// the local HTTP server through pooled work connections —
// mirroring the real Gradio share server closely enough to
// exercise login, proxy registration, work conns and reconnect.
type fakeFRPServer struct {
	t       *testing.T
	ln      net.Listener
	vhostLn net.Listener
	local   string // local HTTP server to forward to
	url     string // fake public URL

	mu       sync.Mutex
	ctlW     io.Writer // crypto-wrapped control writer
	workPool chan net.Conn
	closed   chan struct{}
	wg       sync.WaitGroup
	connsMu  sync.Mutex
	conns    map[net.Conn]struct{}
}

func newFakeFRPServer(t *testing.T, local string) *fakeFRPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	vhostLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFRPServer{
		t:        t,
		ln:       ln,
		vhostLn:  vhostLn,
		local:    local,
		url:      "https://" + vhostLn.Addr().String() + ".fake-gradio.live",
		workPool: make(chan net.Conn, 16),
		closed:   make(chan struct{}),
		conns:    map[net.Conn]struct{}{},
	}
	f.wg.Add(2)
	go f.acceptLoop()
	go f.vhostLoop()
	return f
}

func (f *fakeFRPServer) addr() string { return f.ln.Addr().String() }

func (f *fakeFRPServer) Close() {
	close(f.closed)
	f.ln.Close()
	f.vhostLn.Close()
	// Kill live connections too, or a connected client never
	// notices the server died (the reconnect case).
	f.connsMu.Lock()
	for c := range f.conns {
		c.Close()
	}
	f.connsMu.Unlock()
	f.wg.Wait()
}

func (f *fakeFRPServer) acceptLoop() {
	defer f.wg.Done()
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.wg.Add(1)
		go f.handleConn(conn)
	}
}

func (f *fakeFRPServer) handleConn(conn net.Conn) {
	defer f.wg.Done()
	defer conn.Close()
	f.connsMu.Lock()
	f.conns[conn] = struct{}{}
	f.connsMu.Unlock()
	defer func() {
		f.connsMu.Lock()
		delete(f.conns, conn)
		f.connsMu.Unlock()
	}()
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	session, err := yamux.Server(conn, cfg)
	if err != nil {
		return
	}
	defer session.Close()
	for {
		stream, err := session.AcceptStream()
		if err != nil {
			return
		}
		f.wg.Add(1)
		go f.handleStream(session, stream)
	}
}

// handleStream reads the first frame plaintext: a Login opens
// the control stream, a NewWorkConn joins the work pool.
func (f *fakeFRPServer) handleStream(session *yamux.Session, stream net.Conn) {
	defer f.wg.Done()
	defer stream.Close()
	typ, body, err := frpReadFrame(stream)
	if err != nil {
		return
	}
	switch typ {
	case frpTypeLogin:
		f.serveControl(stream, body)
	case frpTypeNewWorkConn:
		var nwc frpNewWorkConn
		_ = json.Unmarshal(body, &nwc)
		_ = frpWriteMsg(stream, frpTypeStartWorkConn, frpStartWorkConn{ProxyName: "fake"})
		select {
		case f.workPool <- stream:
			// The stream now belongs to the pool; block
			// here until the server closes (the deferred
			// Close then runs; the vhost side closes its
			// own reference first).
			<-f.closed
		case <-f.closed:
		}
	}
}

func (f *fakeFRPServer) serveControl(stream net.Conn, loginBody []byte) {
	var login frpLogin
	if err := json.Unmarshal(loginBody, &login); err != nil {
		return
	}
	// The login is plaintext; the reply is plaintext too.
	if err := frpWriteMsg(stream, frpTypeLoginResp, frpLoginResp{Version: frpVersion, RunID: "fake-run-id"}); err != nil {
		return
	}
	// From here the control stream is AES-CFB wrapped.
	cw, err := newFRPCryptoWriter(stream, "")
	if err != nil {
		return
	}
	cr := newFRPCryptoReader(stream, "")
	f.mu.Lock()
	f.ctlW = cw
	f.mu.Unlock()
	// Like frps Control.Start: the work-connection pool is
	// requested right after login, BEFORE the proxy reply, so
	// a ReqWorkConn can beat the NewProxyResp to the client.
	for i := 0; i < maxInt(login.PoolCount, 1); i++ {
		_ = frpWriteMsg(cw, frpTypeReqWorkConn, struct{}{})
	}
	for {
		typ, body, err := frpReadFrame(cr)
		if err != nil {
			return
		}
		switch typ {
		case frpTypeNewProxy:
			var proxy frpNewProxy
			if err := json.Unmarshal(body, &proxy); err != nil {
				return
			}
			if proxy.UseEncryption || proxy.UseCompression {
				_ = frpWriteMsg(cw, frpTypeNewProxyResp, frpNewProxyResp{Error: "fake server wants plain proxies"})
				return
			}
			if err := frpWriteMsg(cw, frpTypeNewProxyResp, frpNewProxyResp{ProxyName: proxy.ProxyName, RemoteAddr: f.url}); err != nil {
				return
			}
		case frpTypePing:
			_ = frpWriteMsg(cw, frpTypePong, frpPong{})
		}
	}
}

func (f *fakeFRPServer) vhostLoop() {
	defer f.wg.Done()
	for {
		conn, err := f.vhostLn.Accept()
		if err != nil {
			return
		}
		f.wg.Add(1)
		go f.handleVhost(conn)
	}
}

func (f *fakeFRPServer) handleVhost(conn net.Conn) {
	defer f.wg.Done()
	defer conn.Close()
	// Take a pooled work connection, asking for a fresh one
	// when the pool is empty (like frps GetWorkConn).
	var work net.Conn
	select {
	case work = <-f.workPool:
	case <-time.After(100 * time.Millisecond):
		f.mu.Lock()
		w := f.ctlW
		f.mu.Unlock()
		if w != nil {
			_ = frpWriteMsg(w, frpTypeReqWorkConn, struct{}{})
		}
		select {
		case work = <-f.workPool:
		case <-time.After(5 * time.Second):
			return
		case <-f.closed:
			return
		}
	case <-f.closed:
		return
	}
	defer work.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(work, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, work); done <- struct{}{} }()
	// The client's far end of the work connection already pipes
	// to the local server; wait for either side to close.
	<-done
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// localTestServer is the HTTP server the tunnel forwards to.
func localTestServer() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello-through-tunnel")
	})
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flush", 500)
			return
		}
		for i := 0; i < 5; i++ {
			fmt.Fprintf(w, "data: {\"event\":%d}\n\n", i)
			fl.Flush()
			time.Sleep(50 * time.Millisecond)
		}
	})
	return httptest.NewServer(mux)
}

func waitTunnelURL(t *testing.T, ch <-chan tunnelState, want string) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		select {
		case st := <-ch:
			if st.URL == want {
				return
			}
			if st.URL != "" {
				t.Fatalf("tunnel URL = %q, want %q", st.URL, want)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for tunnel URL %q", want)
		}
	}
}

func TestTunnelEndToEnd(t *testing.T) {
	local := localTestServer()
	defer local.Close()
	fake := newFakeFRPServer(t, local.URL)
	defer fake.Close()

	states := make(chan tunnelState, 16)
	opts := tunnelOptions{
		request: func(ctx context.Context) (tunnelServer, error) {
			return tunnelServer{Host: "127.0.0.1", Port: fake.ln.Addr().(*net.TCPAddr).Port}, nil
		},
		dial: func(ctx context.Context, srv tunnelServer) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", fake.addr())
		},
	}
	// The tunnel forwards to the local test server's port.
	localPort := local.Listener.Addr().(*net.TCPAddr).Port
	cl := newTunnelClient(localPort, opts, func(st tunnelState) { states <- st })
	cl.Start()
	defer cl.Stop()

	waitTunnelURL(t, states, fake.url)
	if got := cl.URL(); got != fake.url {
		t.Fatalf("client URL = %q, want %q", got, fake.url)
	}

	// Plain HTTP through the fake public endpoint.
	resp, err := http.Get("http://" + fake.vhostLn.Addr().String() + "/")
	if err != nil {
		t.Fatalf("GET through tunnel: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "hello-through-tunnel" {
		t.Fatalf("GET body = %q", body)
	}

	// SSE through the tunnel: all 5 events, in order.
	resp, err = http.Get("http://" + fake.vhostLn.Addr().String() + "/sse")
	if err != nil {
		t.Fatalf("SSE GET through tunnel: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if n := strings.Count(string(body), "data:"); n != 5 {
		t.Fatalf("SSE events = %d, want 5: %q", n, body)
	}
}

func TestTunnelReconnectNewURL(t *testing.T) {
	local := localTestServer()
	defer local.Close()
	fake1 := newFakeFRPServer(t, local.URL)
	states := make(chan tunnelState, 16)
	var mu sync.Mutex
	current := fake1
	opts := tunnelOptions{
		request: func(ctx context.Context) (tunnelServer, error) {
			mu.Lock()
			defer mu.Unlock()
			return tunnelServer{Host: "127.0.0.1", Port: current.ln.Addr().(*net.TCPAddr).Port}, nil
		},
		dial: func(ctx context.Context, srv tunnelServer) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", net.JoinHostPort(srv.Host, fmt.Sprint(srv.Port)))
		},
	}
	localPort := local.Listener.Addr().(*net.TCPAddr).Port
	cl := newTunnelClient(localPort, opts, func(st tunnelState) { states <- st })
	cl.Start()
	defer cl.Stop()

	waitTunnelURL(t, states, fake1.url)

	// Kill the share server; the client must reconnect to the
	// replacement and report its new URL.
	fake1.Close()
	fake2 := newFakeFRPServer(t, local.URL)
	defer fake2.Close()
	mu.Lock()
	current = fake2
	mu.Unlock()
	waitTunnelURL(t, states, fake2.url)
}

func TestTunnelRequestFailureRetries(t *testing.T) {
	states := make(chan tunnelState, 16)
	var attempts atomic.Int32
	opts := tunnelOptions{
		request: func(ctx context.Context) (tunnelServer, error) {
			attempts.Add(1)
			return tunnelServer{}, fmt.Errorf("no network")
		},
		dial: func(ctx context.Context, srv tunnelServer) (net.Conn, error) {
			t.Fatal("dial must not run when the request fails")
			return nil, nil
		},
	}
	cl := newTunnelClient(0, opts, func(st tunnelState) { states <- st })
	cl.Start()
	defer cl.Stop()
	// The failure is reported once, with no URL; identical
	// repeat failures do not re-fire the callback.
	select {
	case st := <-states:
		if st.URL != "" {
			t.Fatalf("URL %q despite failing requests", st.URL)
		}
		if st.Err == "" {
			t.Fatal("failure state without an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no failure state reported")
	}
	// ...and the client keeps retrying in the background.
	deadline := time.After(10 * time.Second)
	for attempts.Load() < 2 {
		select {
		case <-time.After(100 * time.Millisecond):
		case <-deadline:
			t.Fatalf("no retry (attempts=%d)", attempts.Load())
		}
	}
}
