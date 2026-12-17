package gradio

import (
	"context"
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

	"github.com/ThowiLabs/gopencode/internal/gradio/fakefrp"
)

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

func waitTunnelURL(t *testing.T, ch <-chan State, want string) {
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
	fake := fakefrp.New(t)
	defer fake.Close()

	states := make(chan State, 16)
	opts := Options{
		Request: func(ctx context.Context) (Server, error) {
			return Server{Host: "127.0.0.1", Port: fake.Port()}, nil
		},
		Dial: func(ctx context.Context, srv Server) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", fake.Addr())
		},
	}
	// The tunnel forwards to the local test server's port.
	localPort := local.Listener.Addr().(*net.TCPAddr).Port
	cl := NewClient(localPort, opts, func(st State) { states <- st })
	cl.Start()
	defer cl.Stop()

	waitTunnelURL(t, states, fake.URL)
	if got := cl.URL(); got != fake.URL {
		t.Fatalf("client URL = %q, want %q", got, fake.URL)
	}

	// Plain HTTP through the fake public endpoint.
	resp, err := http.Get("http://" + fake.VhostAddr() + "/")
	if err != nil {
		t.Fatalf("GET through tunnel: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "hello-through-tunnel" {
		t.Fatalf("GET body = %q", body)
	}

	// SSE through the tunnel: all 5 events, in order.
	resp, err = http.Get("http://" + fake.VhostAddr() + "/sse")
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
	fake1 := fakefrp.New(t)
	states := make(chan State, 16)
	var mu sync.Mutex
	current := fake1
	opts := Options{
		Request: func(ctx context.Context) (Server, error) {
			mu.Lock()
			defer mu.Unlock()
			return Server{Host: "127.0.0.1", Port: current.Port()}, nil
		},
		Dial: func(ctx context.Context, srv Server) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", net.JoinHostPort(srv.Host, fmt.Sprint(srv.Port)))
		},
	}
	localPort := local.Listener.Addr().(*net.TCPAddr).Port
	cl := NewClient(localPort, opts, func(st State) { states <- st })
	cl.Start()
	defer cl.Stop()

	waitTunnelURL(t, states, fake1.URL)

	// Kill the share server; the client must reconnect to the
	// replacement and report its new URL.
	fake1.Close()
	fake2 := fakefrp.New(t)
	defer fake2.Close()
	mu.Lock()
	current = fake2
	mu.Unlock()
	waitTunnelURL(t, states, fake2.URL)
}

func TestTunnelRequestFailureRetries(t *testing.T) {
	states := make(chan State, 16)
	var attempts atomic.Int32
	opts := Options{
		Request: func(ctx context.Context) (Server, error) {
			attempts.Add(1)
			return Server{}, fmt.Errorf("no network")
		},
		Dial: func(ctx context.Context, srv Server) (net.Conn, error) {
			t.Fatal("dial must not run when the request fails")
			return nil, nil
		},
	}
	cl := NewClient(0, opts, func(st State) { states <- st })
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
