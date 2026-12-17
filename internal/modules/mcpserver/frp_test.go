package mcpserver

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"testing"
)

func TestFRPFrameRoundtrip(t *testing.T) {
	var buf bytes.Buffer
	login := frpLogin{Version: "0.44.0", Os: "linux", Arch: "amd64", PoolCount: 1, Timestamp: 123, PrivilegeKey: "abc"}
	if err := frpWriteMsg(&buf, frpTypeLogin, login); err != nil {
		t.Fatal(err)
	}
	if err := frpWriteMsg(&buf, frpTypeNewProxy, frpNewProxy{ProxyName: "aabbcc", ProxyType: "http", SubDomain: "random"}); err != nil {
		t.Fatal(err)
	}
	var got frpLogin
	typ, err := frpReadInto(&buf, &got)
	if err != nil || typ != frpTypeLogin {
		t.Fatalf("login frame: type %q err %v", typ, err)
	}
	if got != login {
		t.Fatalf("login = %+v, want %+v", got, login)
	}
	var proxy frpNewProxy
	typ, err = frpReadInto(&buf, &proxy)
	if err != nil || typ != frpTypeNewProxy {
		t.Fatalf("proxy frame: type %q err %v", typ, err)
	}
	if proxy.ProxyName != "aabbcc" || proxy.SubDomain != "random" {
		t.Fatalf("proxy = %+v", proxy)
	}
}

func TestFRPFrameTooLong(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(frpTypeLogin)
	// Length 20000 > frpMaxMsgLength, then enough body.
	buf.Write([]byte{0, 0, 0, 0, 0, 0, 0x4e, 0x20})
	if _, _, err := frpReadFrame(&buf); err == nil {
		t.Fatal("oversize frame accepted")
	}
}

func TestFRPFrameBadType(t *testing.T) {
	var buf bytes.Buffer
	if err := frpWriteMsg(&buf, 'z', frpPing{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := frpReadFrame(&buf); err == nil {
		t.Fatal("unknown type byte accepted")
	}
}

// RFC 6070 PBKDF2-HMAC-SHA1 vectors: password "password", salt
// "salt" (values cross-checked with Python hashlib).
func TestPBKDF2SHA1Vectors(t *testing.T) {
	cases := []struct {
		iter int
		want string
	}{
		{1, "0c60c80f961f0e71f3a9b524af6012062fe037a6"},
		{2, "ea6c014dc72d6f8ccd1ed92ace1d41f0d8de8957"},
		{4096, "4b007901b765489abead49d926f721d065a429c1"},
	}
	for _, c := range cases {
		got := hex.EncodeToString(pbkdf2SHA1([]byte("password"), []byte("salt"), c.iter, 20))
		if got != c.want {
			t.Errorf("iter %d: got %s, want %s", c.iter, got, c.want)
		}
	}
}

func TestFRPCryptoRoundtrip(t *testing.T) {
	var buf bytes.Buffer
	w, err := newFRPCryptoWriter(&buf, "")
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("hello control stream, twice as long to cross blocks")
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if buf.Len() < 16+len(plain) {
		t.Fatalf("encrypted size %d, want at least %d (IV + body)", buf.Len(), 16+len(plain))
	}
	// The first 16 bytes are the random IV, not plaintext.
	if bytes.Equal(buf.Bytes()[:16], plain[:16]) {
		t.Fatal("IV equals plaintext prefix: not encrypted")
	}
	r := newFRPCryptoReader(&buf, "")
	got := make([]byte, len(plain))
	n, err := r.Read(got)
	if err != nil {
		t.Fatal(err)
	}
	// CFB streams byte-for-byte; one Read may return short, so
	// read until full.
	for n < len(plain) {
		m, err := r.Read(got[n:])
		if err != nil {
			t.Fatal(err)
		}
		n += m
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("decrypted %q, want %q", got, plain)
	}
}

func TestFRPCryptoWrongTokenFails(t *testing.T) {
	var buf bytes.Buffer
	w, err := newFRPCryptoWriter(&buf, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	// Reading with the empty token must not yield the plaintext
	// framing: the type byte decrypts to garbage.
	r := newFRPCryptoReader(&buf, "")
	if typ, _, err := frpReadFrame(r); err == nil {
		t.Fatalf("wrong-token stream parsed as frame type %q", typ)
	}
}

func TestFRPAuthKey(t *testing.T) {
	// md5("") of timestamp 0: md5("0").
	sum := md5.Sum([]byte("0"))
	want := hex.EncodeToString(sum[:])
	if got := frpAuthKey("", 0); got != want {
		t.Fatalf("authKey(\"\", 0) = %s, want %s", got, want)
	}
	if got := frpAuthKey("tok", 42); got == frpAuthKey("", 42) {
		t.Fatal("token does not affect the auth key")
	}
}

func TestFRPProxyName(t *testing.T) {
	name := frpProxyName("abcdef0123456789")
	if len(name) != 18 {
		t.Fatalf("proxy name %q has length %d, want 18", name, len(name))
	}
	for _, c := range name {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			t.Fatalf("proxy name %q is not lowercase hex", name)
		}
	}
	if frpProxyName("abcdef0123456789") != name {
		t.Fatal("proxy name is not deterministic")
	}
	if frpProxyName("ffffffffffffffff") == name {
		t.Fatal("different tokens give the same proxy name")
	}
}
