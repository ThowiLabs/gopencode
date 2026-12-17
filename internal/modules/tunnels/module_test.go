package tunnels

// Tests for the tunnels module skeleton: explicit start
// against a fake Gradio share server (internal/gradio/fakefrp,
// no live endpoint, no real account), the dialog snapshot,
// config persistence in settings.json, muted saved configs
// with one-action re-raise, explicit stop removing the
// config, and stop-all on Close keeping it.

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/gradio"
	"github.com/ThowiLabs/gopencode/internal/gradio/fakefrp"
	"github.com/ThowiLabs/gopencode/internal/module"
)

// fakeHost captures Activity events; every other TaskHost
// method is the embedded nil interface (the module must not
// call them in this phase).
type fakeHost struct {
	module.TaskHost
	mu     sync.Mutex
	events []module.ActivityEvent
}

func (h *fakeHost) Activity(ev module.ActivityEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, ev)
}

// waitRow polls captured Activity lists until a row matches.
func (h *fakeHost) waitRow(t *testing.T, what string, match func(module.ListRow) bool) module.ListRow {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for _, ev := range h.events {
			if ev.List == nil {
				continue
			}
			for _, row := range ev.List.Rows {
				if match(row) {
					h.mu.Unlock()
					return row
				}
			}
		}
		h.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
	return module.ListRow{}
}

func fakeOptions(fake *fakefrp.Server) gradio.Options {
	return gradio.Options{
		Request: func(ctx context.Context) (gradio.Server, error) {
			return gradio.Server{Host: "127.0.0.1", Port: fake.Port()}, nil
		},
		Dial: func(ctx context.Context, srv gradio.Server) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", fake.Addr())
		},
	}
}

func localApp(t *testing.T) (port int, closeFn func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello-project")
	}))
	return srv.Listener.Addr().(*net.TCPAddr).Port, srv.Close
}

func readSettings(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestTunnelsEmptyStateAndValidation(t *testing.T) {
	dir := t.TempDir()
	m := &Module{}
	host := &fakeHost{}
	opts := module.StartOptions{ConfigDir: dir}

	res, err := m.RunCommand(context.Background(), host, opts, "tunnels", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.List == nil || len(res.List.Rows) != 0 || len(res.List.EmptyLines) == 0 {
		t.Fatalf("empty /tunnels = %+v, want empty state, not an error", res.List)
	}
	if !strings.Contains(strings.Join(res.List.EmptyLines, "\n"), "/tunnel-start") {
		t.Fatalf("empty state does not explain how to start: %v", res.List.EmptyLines)
	}

	for _, args := range [][]string{nil, {"abc"}, {"0"}, {"65536"}, {"-1"}} {
		if _, err := m.RunCommand(context.Background(), host, opts, "tunnel-start", args); err == nil {
			t.Fatalf("/tunnel-start %v = no error, want validation failure", args)
		}
	}
	if _, err := m.RunCommand(context.Background(), host, opts, "tunnel-stop", []string{"nope"}); err == nil {
		t.Fatal("/tunnel-stop unknown = no error")
	}
	// Nothing was persisted by the failures.
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("settings.json exists after failed commands (err=%v)", err)
	}
}

func TestTunnelStartDialogPersistStop(t *testing.T) {
	dir := t.TempDir()
	// An unrelated key must survive every tunnels write.
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{\"permissionsMode\":\"ask\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	port, closeApp := localApp(t)
	defer closeApp()
	fake := fakefrp.New(t)
	defer fake.Close()

	m := &Module{options: fakeOptions(fake)}
	host := &fakeHost{}
	opts := module.StartOptions{ConfigDir: dir}
	defer m.Close(context.Background())

	res, err := m.RunCommand(context.Background(), host, opts, "tunnel-start", []string{strconv.Itoa(port), "my-site"})
	if err != nil {
		t.Fatal(err)
	}
	if res.List == nil || len(res.List.Rows) != 1 {
		t.Fatalf("start result list = %+v, want one row", res.List)
	}
	row := res.List.Rows[0]
	if row.Label != "my-site" || !strings.Contains(row.Detail, "starting") && !strings.Contains(row.Detail, "up") {
		t.Fatalf("start row = %+v", row)
	}
	if !strings.Contains(row.Info, "last check —") || !strings.Contains(row.Info, "latency —") {
		t.Fatalf("row info = %q, want absent check/latency, not faked data", row.Info)
	}

	// The URL arrives via Activity and refreshes the dialog.
	up := host.waitRow(t, "tunnel up row", func(r module.ListRow) bool {
		return r.CopyText == fake.URL && strings.Contains(r.Detail, "up")
	})
	if up.EnterLabel != "copy" || up.DeleteAction != "stop" {
		t.Fatalf("up row actions = %+v, want Enter copy / x stop", up)
	}
	if !strings.Contains(up.Detail, "fake-gradio.live") {
		t.Fatalf("up row detail = %q, want the public host", up.Detail)
	}

	// The tunnel really forwards to the local app.
	resp, err := http.Get("http://" + fake.VhostAddr() + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "hello-project" {
		t.Fatalf("GET through tunnel = %q", body)
	}

	// Config persisted, unrelated key preserved.
	doc := readSettings(t, dir)
	if doc["permissionsMode"] != "ask" {
		t.Fatalf("unrelated settings key lost: %v", doc)
	}
	saved, _ := doc["tunnels"].([]any)
	if len(saved) != 1 {
		t.Fatalf("saved tunnels = %v, want one config", doc["tunnels"])
	}
	cfg, _ := saved[0].(map[string]any)
	if cfg["label"] != "my-site" || cfg["port"] != float64(port) {
		t.Fatalf("saved config = %v", cfg)
	}

	// Starting the same port again reports the existing tunnel.
	res, err = m.RunCommand(context.Background(), host, opts, "tunnel-start", []string{strconv.Itoa(port), "other"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Message, "already exposes") || len(res.List.Rows) != 1 {
		t.Fatalf("duplicate start = %+v / %q", res.List, res.Message)
	}
	// A second port with the same label is refused.
	if _, err := m.RunCommand(context.Background(), host, opts, "tunnel-start", []string{strconv.Itoa(port + 1), "my-site"}); err == nil {
		t.Fatal("duplicate label start = no error")
	}

	// Explicit stop removes the config.
	res, err = m.RunCommand(context.Background(), host, opts, "tunnel-stop", []string{"my-site"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Message, "stopped") {
		t.Fatalf("stop message = %q", res.Message)
	}
	doc = readSettings(t, dir)
	if _, ok := doc["tunnels"]; ok {
		t.Fatalf("tunnels key survived explicit stop: %v", doc)
	}
	if doc["permissionsMode"] != "ask" {
		t.Fatalf("unrelated settings key lost on stop: %v", doc)
	}
}

func TestSavedConfigMutedRaiseAndCloseKeepsConfig(t *testing.T) {
	dir := t.TempDir()
	port, closeApp := localApp(t)
	defer closeApp()
	fake := fakefrp.New(t)
	defer fake.Close()
	opts := module.StartOptions{ConfigDir: dir}

	// Seed a saved config as a previous run left it.
	if err := saveTunnelConfigs(dir, []tunnelConfig{{Label: "saved-app", Port: port}}); err != nil {
		t.Fatal(err)
	}

	// A fresh module (relaunch) shows it muted, not raised.
	m := &Module{options: fakeOptions(fake)}
	host := &fakeHost{}
	res, err := m.RunCommand(context.Background(), host, opts, "tunnels", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.List.Rows) != 1 {
		t.Fatalf("rows = %+v, want the saved config", res.List.Rows)
	}
	row := res.List.Rows[0]
	if !row.Muted || row.EnterAction != "raise" || row.CopyText != "" {
		t.Fatalf("saved row = %+v, want muted with Enter raise", row)
	}
	if row.Description != "not running — press Enter to raise" {
		t.Fatalf("saved row description = %q", row.Description)
	}
	if len(host.events) != 0 {
		t.Fatal("saved config auto-raised on /tunnels; explicit start only")
	}

	// One action re-raises it.
	res, err = m.ListAction(context.Background(), host, opts, "raise", row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.List.Rows) != 1 {
		t.Fatalf("raise rows = %+v", res.List.Rows)
	}
	host.waitRow(t, "re-raised tunnel up", func(r module.ListRow) bool {
		return r.CopyText == fake.URL
	})

	// Close (disable/quit) stops it but keeps the config.
	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err = m.RunCommand(context.Background(), host, opts, "tunnels", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.List.Rows) != 1 || !res.List.Rows[0].Muted {
		t.Fatalf("after Close rows = %+v, want the config muted again", res.List.Rows)
	}
	doc := readSettings(t, dir)
	if saved, _ := doc["tunnels"].([]any); len(saved) != 1 {
		t.Fatalf("config lost on Close: %v", doc)
	}

	// x (ListAction stop) on the saved row removes it for good.
	res, err = m.ListAction(context.Background(), host, opts, "stop", res.List.Rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.List.Rows) != 0 || len(res.List.EmptyLines) == 0 {
		t.Fatalf("after x stop list = %+v, want empty state", res.List)
	}
	if _, ok := readSettings(t, dir)["tunnels"]; ok {
		t.Fatal("config survived x stop")
	}
}

func TestTunnelConfigLoadErrors(t *testing.T) {
	dir := t.TempDir()
	opts := module.StartOptions{ConfigDir: dir}
	host := &fakeHost{}

	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &Module{}
	if _, err := m.RunCommand(context.Background(), host, opts, "tunnels", nil); err == nil {
		t.Fatal("damaged settings.json = no error")
	}
	// The damaged file is untouched (never overwritten blind).
	data, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if string(data) != "{damaged" {
		t.Fatalf("damaged settings.json was overwritten: %q", data)
	}

	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"tunnels":[{"label":"a","port":70000}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m = &Module{}
	if _, err := m.RunCommand(context.Background(), host, opts, "tunnels", nil); err == nil {
		t.Fatal("invalid saved port = no error")
	}
}
