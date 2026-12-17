// Package fakefrp is a fake Gradio share server for tests: it
// speaks the huggingface/frp wire protocol over yamux on a
// plain TCP listener (no TLS; test dials bypass TLS), registers
// one proxy, and forwards its fake public endpoint (the vhost
// listener) to the client through pooled work connections —
// mirroring the real share server closely enough to exercise
// login, proxy registration, work conns and reconnect.
//
// The framing and crypto here are implemented independently of
// the gradio client (stdlib only), so a wire bug on either side
// cannot cancel out in tests. Only tests import this package.
package fakefrp

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/gradio/yamux"
)

// frp message type bytes (pkg/msg/msg.go of the fork).
const (
	typeLogin         = 'o'
	typeLoginResp     = '1'
	typeNewProxy      = 'p'
	typeNewProxyResp  = '2'
	typeNewWorkConn   = 'w'
	typeReqWorkConn   = 'r'
	typeStartWorkConn = 's'
	typePing          = 'h'
	typePong          = '4'
)

// Server is one fake share server.
type Server struct {
	// URL is the fake public URL handed back in NewProxyResp.
	URL string

	ln      net.Listener
	vhostLn net.Listener

	mu       sync.Mutex
	ctlW     io.Writer // crypto-wrapped control writer
	workPool chan net.Conn
	closed   chan struct{}
	wg       sync.WaitGroup
	connsMu  sync.Mutex
	conns    map[net.Conn]struct{}
}

// New starts a fake share server on loopback ephemeral ports.
func New(t testing.TB) *Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	vhostLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		URL:      "https://" + vhostLn.Addr().String() + ".fake-gradio.live",
		ln:       ln,
		vhostLn:  vhostLn,
		workPool: make(chan net.Conn, 16),
		closed:   make(chan struct{}),
		conns:    map[net.Conn]struct{}{},
	}
	s.wg.Add(2)
	go s.acceptLoop()
	go s.vhostLoop()
	return s
}

// Addr is the share-server listener address (what a test dial
// connects to).
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Port is the share-server listener port.
func (s *Server) Port() int { return s.ln.Addr().(*net.TCPAddr).Port }

// VhostAddr is the fake public endpoint: plain HTTP here
// arrives at the client's local port through the tunnel.
func (s *Server) VhostAddr() string { return s.vhostLn.Addr().String() }

// Close stops the server and kills live connections, so a
// connected client notices the server died (the reconnect
// case).
func (s *Server) Close() {
	close(s.closed)
	s.ln.Close()
	s.vhostLn.Close()
	s.connsMu.Lock()
	for c := range s.conns {
		c.Close()
	}
	s.connsMu.Unlock()
	s.wg.Wait()
}

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go s.handleConn(conn)
	}
}

func (s *Server) handleConn(conn net.Conn) {
	defer s.wg.Done()
	defer conn.Close()
	s.connsMu.Lock()
	s.conns[conn] = struct{}{}
	s.connsMu.Unlock()
	defer func() {
		s.connsMu.Lock()
		delete(s.conns, conn)
		s.connsMu.Unlock()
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
		s.wg.Add(1)
		go s.handleStream(stream)
	}
}

// handleStream reads the first frame plaintext: a Login opens
// the control stream, a NewWorkConn joins the work pool.
func (s *Server) handleStream(stream net.Conn) {
	defer s.wg.Done()
	defer stream.Close()
	typ, body, err := readFrame(stream)
	if err != nil {
		return
	}
	switch typ {
	case typeLogin:
		s.serveControl(stream, body)
	case typeNewWorkConn:
		_ = writeMsg(stream, typeStartWorkConn, map[string]string{"proxy_name": "fake"})
		select {
		case s.workPool <- stream:
			// The stream now belongs to the pool; block
			// here until the server closes (the deferred
			// Close then runs; the vhost side closes its
			// own reference first).
			<-s.closed
		case <-s.closed:
		}
	}
}

func (s *Server) serveControl(stream net.Conn, loginBody []byte) {
	var login struct {
		PoolCount int `json:"pool_count"`
	}
	if err := json.Unmarshal(loginBody, &login); err != nil {
		return
	}
	// The login is plaintext; the reply is plaintext too.
	if err := writeMsg(stream, typeLoginResp, map[string]string{
		"version": "0.44.0", "run_id": "fake-run-id",
	}); err != nil {
		return
	}
	// From here the control stream is AES-CFB wrapped.
	cw, err := newCryptoWriter(stream)
	if err != nil {
		return
	}
	cr := newCryptoReader(stream)
	s.mu.Lock()
	s.ctlW = cw
	s.mu.Unlock()
	// Like frps Control.Start: the work-connection pool is
	// requested right after login, BEFORE the proxy reply, so
	// a ReqWorkConn can beat the NewProxyResp to the client.
	for i := 0; i < max(login.PoolCount, 1); i++ {
		_ = writeMsg(cw, typeReqWorkConn, struct{}{})
	}
	for {
		typ, body, err := readFrame(cr)
		if err != nil {
			return
		}
		switch typ {
		case typeNewProxy:
			var proxy struct {
				ProxyName      string `json:"proxy_name"`
				UseEncryption  bool   `json:"use_encryption"`
				UseCompression bool   `json:"use_compression"`
			}
			if err := json.Unmarshal(body, &proxy); err != nil {
				return
			}
			if proxy.UseEncryption || proxy.UseCompression {
				_ = writeMsg(cw, typeNewProxyResp, map[string]string{
					"error": "fake server wants plain proxies",
				})
				return
			}
			if err := writeMsg(cw, typeNewProxyResp, map[string]string{
				"proxy_name": proxy.ProxyName, "remote_addr": s.URL,
			}); err != nil {
				return
			}
		case typePing:
			_ = writeMsg(cw, typePong, struct{}{})
		}
	}
}

func (s *Server) vhostLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.vhostLn.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go s.handleVhost(conn)
	}
}

func (s *Server) handleVhost(conn net.Conn) {
	defer s.wg.Done()
	defer conn.Close()
	// Take a pooled work connection, asking for a fresh one
	// when the pool is empty (like frps GetWorkConn).
	var work net.Conn
	select {
	case work = <-s.workPool:
	case <-time.After(100 * time.Millisecond):
		s.mu.Lock()
		w := s.ctlW
		s.mu.Unlock()
		if w != nil {
			_ = writeMsg(w, typeReqWorkConn, struct{}{})
		}
		select {
		case work = <-s.workPool:
		case <-time.After(5 * time.Second):
			return
		case <-s.closed:
			return
		}
	case <-s.closed:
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

// writeMsg frames one message: 1 type byte + int64 BE length
// + JSON body.
func writeMsg(w io.Writer, typeByte byte, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteByte(typeByte)
	_ = binary.Write(&buf, binary.BigEndian, int64(len(body)))
	buf.Write(body)
	_, err = w.Write(buf.Bytes())
	return err
}

// readFrame reads one framed message: type byte + body.
func readFrame(r io.Reader) (byte, []byte, error) {
	var one [1]byte
	if _, err := io.ReadFull(r, one[:]); err != nil {
		return 0, nil, err
	}
	var ln int64
	if err := binary.Read(r, binary.BigEndian, &ln); err != nil {
		return 0, nil, err
	}
	if ln < 0 || ln > 10240 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	buf := make([]byte, ln)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return one[0], buf, nil
}

// The control-stream crypto: AES-128-CFB, key derived from the
// empty token by PBKDF2-HMAC-SHA1 (salt "frp", 64 iterations),
// a random 16-byte IV written first.

func cryptoKey() []byte {
	return pbkdf2SHA1(nil, []byte("frp"), 64, aes.BlockSize)
}

type cryptoWriter struct {
	w      io.Writer
	enc    cipher.StreamWriter
	iv     []byte
	ivSent bool
}

func newCryptoWriter(w io.Writer) (*cryptoWriter, error) {
	iv := make([]byte, aes.BlockSize)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cryptoKey())
	if err != nil {
		return nil, err
	}
	return &cryptoWriter{
		w:   w,
		enc: cipher.StreamWriter{S: cipher.NewCFBEncrypter(block, iv), W: w},
		iv:  iv,
	}, nil
}

func (c *cryptoWriter) Write(p []byte) (int, error) {
	if !c.ivSent {
		c.ivSent = true
		if _, err := c.w.Write(c.iv); err != nil {
			return 0, err
		}
	}
	return c.enc.Write(p)
}

type cryptoReader struct {
	r      io.Reader
	dec    io.Reader
	ivRead bool
	err    error
}

func newCryptoReader(r io.Reader) *cryptoReader {
	return &cryptoReader{r: r}
}

func (c *cryptoReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if !c.ivRead {
		c.ivRead = true
		iv := make([]byte, aes.BlockSize)
		if _, err := io.ReadFull(c.r, iv); err != nil {
			c.err = err
			return 0, err
		}
		block, err := aes.NewCipher(cryptoKey())
		if err != nil {
			c.err = err
			return 0, err
		}
		c.dec = &cipher.StreamReader{S: cipher.NewCFBDecrypter(block, iv), R: c.r}
	}
	return c.dec.Read(p)
}

// pbkdf2SHA1 is PBKDF2-HMAC-SHA1 (RFC 2898), stdlib only.
func pbkdf2SHA1(password, salt []byte, iter, dkLen int) []byte {
	hLen := sha1.Size
	blocks := (dkLen + hLen - 1) / hLen
	var dk []byte
	for block := 1; block <= blocks; block++ {
		mac := hmac.New(sha1.New, password)
		mac.Write(salt)
		var nb [4]byte
		binary.BigEndian.PutUint32(nb[:], uint32(block))
		mac.Write(nb[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac = hmac.New(sha1.New, password)
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:dkLen]
}
