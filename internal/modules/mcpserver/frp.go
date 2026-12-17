package mcpserver

// The wire protocol of the huggingface/frp client (frp 0.44.0
// lineage), reimplemented from its public sources
// (github.com/huggingface/frp, Apache-2.0; golib msg/crypto).
// Verified end to end against the live Gradio share servers
// before this file was written: plain-TLS ClientHello, plaintext
// Login, AES-CFB control stream, plain (no --ue/--uc) proxy,
// HTTP and SSE through *.gradio.live.
//
// Two deviations from stock frpc, both deliberate and verified:
//   - No 0x17 TLS head byte: the share server accepts a
//     standard ClientHello (first byte 0x16) on the same port,
//     and the head byte fails when an egress proxy coalesces it
//     with the ClientHello into the server's shared-conn buffer.
//   - The Login goes plaintext (as stock frpc sends it); only
//     the messages after LoginResp are AES-CFB wrapped.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// frp message type bytes (pkg/msg/msg.go).
const (
	frpTypeLogin         = 'o'
	frpTypeLoginResp     = '1'
	frpTypeNewProxy      = 'p'
	frpTypeNewProxyResp  = '2'
	frpTypeNewWorkConn   = 'w'
	frpTypeReqWorkConn   = 'r'
	frpTypeStartWorkConn = 's'
	frpTypePing          = 'h'
	frpTypePong          = '4'
)

// frpMaxMsgLength is golib's default cap on one framed message.
const frpMaxMsgLength = 10240

// frpVersion is what the fork's frpc reports in Login
// (pkg/util/version/version.go).
const frpVersion = "0.44.0"

// frpLogin is the first message on the control stream, sent
// PLAINTEXT. PrivilegeKey signs the empty token (the Gradio
// share servers run with no token): md5(token + timestamp).
type frpLogin struct {
	Version      string `json:"version,omitempty"`
	Hostname     string `json:"hostname,omitempty"`
	Os           string `json:"os,omitempty"`
	Arch         string `json:"arch,omitempty"`
	User         string `json:"user,omitempty"`
	PrivilegeKey string `json:"privilege_key,omitempty"`
	Timestamp    int64  `json:"timestamp,omitempty"`
	RunID        string `json:"run_id,omitempty"`
	PoolCount    int    `json:"pool_count,omitempty"`
}

type frpLoginResp struct {
	Version string `json:"version,omitempty"`
	RunID   string `json:"run_id,omitempty"`
	Error   string `json:"error,omitempty"`
}

// frpNewProxy registers one http proxy. UseEncryption and
// UseCompression stay false: the transport is already TLS, and
// the share server accepts the proxy without them — the work
// connections are then plain byte pipes to the local port.
type frpNewProxy struct {
	ProxyName      string `json:"proxy_name,omitempty"`
	ProxyType      string `json:"proxy_type,omitempty"`
	UseEncryption  bool   `json:"use_encryption,omitempty"`
	UseCompression bool   `json:"use_compression,omitempty"`
	SubDomain      string `json:"subdomain,omitempty"`
}

type frpNewProxyResp struct {
	ProxyName  string `json:"proxy_name,omitempty"`
	RemoteAddr string `json:"remote_addr,omitempty"`
	Error      string `json:"error,omitempty"`
}

type frpNewWorkConn struct {
	RunID string `json:"run_id,omitempty"`
}

type frpStartWorkConn struct {
	ProxyName string `json:"proxy_name,omitempty"`
	Error     string `json:"error,omitempty"`
}

type frpPing struct{}
type frpPong struct {
	Error string `json:"error,omitempty"`
}

// frpAuthKey is util.GetAuthKey: hex(md5(token + timestamp)).
func frpAuthKey(token string, timestamp int64) string {
	sum := md5.Sum([]byte(token + fmt.Sprint(timestamp)))
	return hex.EncodeToString(sum[:])
}

// frpProxyName is the name frpc registers: the first 18 hex
// chars of sha256 of the random proxy token.
func frpProxyName(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])[:18]
}

// frpRandomToken is one proxy token: 16 random bytes, hex.
func frpRandomToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// frpWriteMsg frames one message: 1 type byte + int64 BE length
// + JSON body (golib msg/json Pack).
func frpWriteMsg(w io.Writer, typeByte byte, v any) error {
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

// frpKnownTypes is every type byte the fork defines (pkg/msg):
// an unknown byte means the stream is not a frp control
// stream at all (wrong token, wrong peer), so fail fast.
var frpKnownTypes = map[byte]bool{
	'o': true, '1': true, 'p': true, '2': true, 'c': true,
	'w': true, 'r': true, 's': true, 'v': true, '3': true,
	'h': true, '4': true, 'u': true, 'i': true, 'n': true,
	'm': true, 'd': true, '5': true, 'k': true,
}

// frpReadFrame reads one framed message: type byte + body.
func frpReadFrame(r io.Reader) (byte, []byte, error) {
	var one [1]byte
	if _, err := io.ReadFull(r, one[:]); err != nil {
		return 0, nil, err
	}
	if !frpKnownTypes[one[0]] {
		return 0, nil, fmt.Errorf("frp unknown message type %q", one[0])
	}
	var ln int64
	if err := binary.Read(r, binary.BigEndian, &ln); err != nil {
		return 0, nil, err
	}
	if ln < 0 || ln > frpMaxMsgLength {
		return 0, nil, fmt.Errorf("frp frame length %d out of range", ln)
	}
	buf := make([]byte, ln)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return one[0], buf, nil
}

func frpReadInto(r io.Reader, v any) (byte, error) {
	typ, body, err := frpReadFrame(r)
	if err != nil {
		return 0, err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return typ, err
	}
	return typ, nil
}

// pbkdf2SHA1 is PBKDF2-HMAC-SHA1 (RFC 2898), stdlib only; the
// golib crypto layer derives its AES key this way.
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

// frpCryptoKey derives the control-stream AES key from the
// token: PBKDF2(token, salt "frp", 64 iterations, 16 bytes,
// SHA1). The share servers run with an empty token.
func frpCryptoKey(token string) []byte {
	return pbkdf2SHA1([]byte(token), []byte("frp"), 64, aes.BlockSize)
}

// frpCryptoWriter is golib/crypto.Writer: a random 16-byte IV
// written first, then the AES-128-CFB stream.
type frpCryptoWriter struct {
	w      io.Writer
	enc    cipher.StreamWriter
	iv     []byte
	ivSent bool
}

func newFRPCryptoWriter(w io.Writer, token string) (*frpCryptoWriter, error) {
	iv := make([]byte, aes.BlockSize)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(frpCryptoKey(token))
	if err != nil {
		return nil, err
	}
	return &frpCryptoWriter{
		w:   w,
		enc: cipher.StreamWriter{S: cipher.NewCFBEncrypter(block, iv), W: w},
		iv:  iv,
	}, nil
}

func (c *frpCryptoWriter) Write(p []byte) (int, error) {
	if !c.ivSent {
		c.ivSent = true
		if _, err := c.w.Write(c.iv); err != nil {
			return 0, err
		}
	}
	return c.enc.Write(p)
}

// frpCryptoReader is golib/crypto.Reader: it reads the 16-byte
// IV first, then decrypts the AES-128-CFB stream.
type frpCryptoReader struct {
	r      io.Reader
	token  string
	dec    io.Reader
	ivRead bool
	err    error
}

func newFRPCryptoReader(r io.Reader, token string) *frpCryptoReader {
	return &frpCryptoReader{r: r, token: token}
}

func (c *frpCryptoReader) Read(p []byte) (int, error) {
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
		block, err := aes.NewCipher(frpCryptoKey(c.token))
		if err != nil {
			c.err = err
			return 0, err
		}
		c.dec = &cipher.StreamReader{S: cipher.NewCFBDecrypter(block, iv), R: c.r}
	}
	return c.dec.Read(p)
}

var errFRPClosed = errors.New("frp connection closed")
