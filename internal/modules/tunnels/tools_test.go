package tunnels

// Tests for the tunnel manager + MCP tools: fakefrp
// end-to-end through the tool surface (start → URL → stop),
// shared ownership, same-port idempotence, validation, the
// deny list, the 8-tunnel cap, unknown-id
// indistinguishability, and the green traces / strip summary
// naming the actor. No live endpoint, no real account.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/gradio/fakefrp"
	"github.com/ThowiLabs/gopencode/internal/module"
)

func callTool(t *testing.T, m *Module, host module.TaskHost, opts module.StartOptions, client, name, args string) module.ModuleToolResult {
	t.Helper()
	res, err := m.CallTool(context.Background(), host, opts, module.ModuleToolRequest{
		Client: module.ClientInfo{ID: "client:" + client, Name: client, Kind: "mcp"},
		Name:   name,
		Args:   json.RawMessage(args),
	})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	return res
}

func toolRecord(t *testing.T, res module.ModuleToolResult) record {
	t.Helper()
	if res.IsError {
		t.Fatalf("tool error: %s", res.Text)
	}
	var rec record
	if err := json.Unmarshal(res.Structured, &rec); err != nil {
		t.Fatalf("structured record %q: %v", res.Structured, err)
	}
	// No faked health data in the record.
	for _, key := range []string{"last_check", "latency_ms", "last_http_status", "check_failures"} {
		if strings.Contains(string(res.Structured), key) {
			t.Fatalf("record carries %s before health checks land: %s", key, res.Structured)
		}
	}
	return rec
}

// waitTrace polls captured Activity events for a trace
// containing want, returning its actor name.
func (h *fakeHost) waitTrace(t *testing.T, want string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for _, ev := range h.events {
			if strings.Contains(ev.Trace, want) {
				actor := ev.TraceActor.Name
				h.mu.Unlock()
				return actor
			}
		}
		h.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for trace %q", want)
	return ""
}

// lastStrip is the most recent strip summary the host saw.
func (h *fakeHost) lastStrip() (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.events) - 1; i >= 0; i-- {
		if h.events[i].Strip != nil {
			return *h.events[i].Strip, true
		}
	}
	return "", false
}

func TestTunnelToolsEndToEndSharedOwnership(t *testing.T) {
	dir := t.TempDir()
	port, closeApp := localApp(t)
	defer closeApp()
	fake := fakefrp.New(t)
	defer fake.Close()

	m := &Module{options: fakeOptions(fake)}
	host := &fakeHost{}
	opts := module.StartOptions{ConfigDir: dir}
	defer m.Close(context.Background())

	// ChatGPT starts it; the record names the starter.
	res := callTool(t, m, host, opts, "ChatGPT", "tunnel_start",
		fmt.Sprintf(`{"port":%d,"label":"my-site"}`, port))
	rec := toolRecord(t, res)
	if !strings.HasPrefix(rec.ID, "tun_") || rec.Label != "my-site" || rec.LocalPort != port ||
		rec.StartedBy != "ChatGPT" || rec.CreatedAt == "" {
		t.Fatalf("start record = %+v", rec)
	}
	if rec.Status != "starting" && rec.Status != "up" {
		t.Fatalf("start status = %q", rec.Status)
	}
	if actor := host.waitTrace(t, "ChatGPT started tunnel my-site"); actor != "ChatGPT" {
		t.Fatalf("start trace actor = %q", actor)
	}

	// Poll status until up, through the tool surface.
	deadline := time.Now().Add(15 * time.Second)
	for rec.Status != "up" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		rec = toolRecord(t, callTool(t, m, host, opts, "Claude", "tunnel_status",
			fmt.Sprintf(`{"id":%q}`, rec.ID)))
	}
	if rec.Status != "up" || rec.PublicURL != fake.URL {
		t.Fatalf("status record = %+v, want up at %s", rec, fake.URL)
	}
	host.waitTrace(t, "Tunnel my-site is up: "+fake.URL)

	// The strip shows the host, never the full URL.
	strip, ok := host.lastStrip()
	if !ok || !strings.Contains(strip, "1 tunnel · my-site ↑ ") ||
		!strings.Contains(strip, "fake-gradio.live") || strings.Contains(strip, "https://") {
		t.Fatalf("strip = %q (ok=%v), want host-only summary", strip, ok)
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

	// Same-port start from another client is idempotent: the
	// existing record, same id, original starter.
	again := toolRecord(t, callTool(t, m, host, opts, "Claude", "tunnel_start",
		fmt.Sprintf(`{"port":%d,"label":"other"}`, port)))
	if again.ID != rec.ID || again.Label != "my-site" || again.StartedBy != "ChatGPT" {
		t.Fatalf("idempotent start = %+v, want existing %+v", again, rec)
	}

	// Shared list: Claude sees ChatGPT's tunnel.
	list := callTool(t, m, host, opts, "Claude", "tunnel_list", `{}`)
	if list.IsError || !strings.Contains(list.Text, rec.ID) {
		t.Fatalf("tunnel_list = %+v", list)
	}
	var listed struct {
		Tunnels []record `json:"tunnels"`
	}
	if err := json.Unmarshal(list.Structured, &listed); err != nil || len(listed.Tunnels) != 1 {
		t.Fatalf("listed = %s err=%v", list.Structured, err)
	}

	// Shared stop: Claude stops ChatGPT's tunnel; the trace
	// names the stopper and the strip clears.
	stopped := callTool(t, m, host, opts, "Claude", "tunnel_stop",
		fmt.Sprintf(`{"id":%q}`, rec.ID))
	if stopped.IsError || !strings.Contains(stopped.Text, "my-site stopped") {
		t.Fatalf("tunnel_stop = %+v", stopped)
	}
	if actor := host.waitTrace(t, "Claude stopped tunnel my-site"); actor != "Claude" {
		t.Fatalf("stop trace actor = %q", actor)
	}
	if strip, _ := host.lastStrip(); strip != "" {
		t.Fatalf("strip after stop = %q, want cleared", strip)
	}
	if _, ok := readSettings(t, dir)["tunnels"]; ok {
		t.Fatal("config survived tunnel_stop")
	}

	// Stopped and never-existing ids are indistinguishable.
	for _, name := range []string{"tunnel_status", "tunnel_stop"} {
		gone := callTool(t, m, host, opts, "Claude", name, fmt.Sprintf(`{"id":%q}`, rec.ID))
		never := callTool(t, m, host, opts, "Claude", name, `{"id":"tun_neverexisted"}`)
		if !gone.IsError || gone.Text != "unknown tunnel" || never.Text != gone.Text {
			t.Fatalf("%s stopped=%+v never=%+v, want identical unknown tunnel", name, gone, never)
		}
	}
}

func TestTunnelToolValidationAndDenyList(t *testing.T) {
	dir := t.TempDir()
	m := &Module{}
	host := &fakeHost{}
	// 8765 stands in for the MCP server's listener.
	opts := module.StartOptions{ConfigDir: dir, ModuleListenPorts: []int{8765}}
	defer m.Close(context.Background())

	bad := []struct{ name, args string }{
		{"tunnel_start", `{}`},
		{"tunnel_start", `{"port":0}`},
		{"tunnel_start", `{"port":65536}`},
		{"tunnel_start", `{"port":-1}`},
		{"tunnel_start", `{"port":"5173"}`},
		{"tunnel_start", `{"port":5173.5}`},
		{"tunnel_start", `{"port":5173,"host":"192.168.1.2"}`},
		{"tunnel_start", `{"port":5173,"label":42}`},
		{"tunnel_list", `{"all":true}`},
		{"tunnel_stop", `{}`},
		{"tunnel_stop", `{"id":""}`},
		{"tunnel_stop", `{"id":"tun_x","force":true}`},
		{"tunnel_status", `{}`},
	}
	for _, tc := range bad {
		res := callTool(t, m, host, opts, "ChatGPT", tc.name, tc.args)
		if !res.IsError || !strings.Contains(res.Text, "invalid arguments") && !strings.Contains(res.Text, "not a valid port") {
			t.Fatalf("%s %s = %+v, want validation error", tc.name, tc.args, res)
		}
	}

	// The deny list: the MCP listener port is refused through
	// the tool and through the slash command alike.
	res := callTool(t, m, host, opts, "ChatGPT", "tunnel_start", `{"port":8765}`)
	if !res.IsError || !strings.Contains(res.Text, "another gopencode module") {
		t.Fatalf("denied tool start = %+v", res)
	}
	if _, err := m.RunCommand(context.Background(), host, opts, "tunnel-start", []string{"8765"}); err == nil ||
		!strings.Contains(err.Error(), "another gopencode module") {
		t.Fatalf("denied slash start err = %v", err)
	}
	// Nothing was persisted or traced by the failures.
	list := callTool(t, m, host, opts, "ChatGPT", "tunnel_list", `{}`)
	if !strings.Contains(list.Text, "No tunnels.") {
		t.Fatalf("list after failures = %+v", list)
	}
	host.mu.Lock()
	for _, ev := range host.events {
		if ev.Trace != "" {
			t.Fatalf("failed starts traced: %q", ev.Trace)
		}
	}
	host.mu.Unlock()
}

func TestTunnelCapEight(t *testing.T) {
	dir := t.TempDir()
	fake := fakefrp.New(t)
	defer fake.Close()
	m := &Module{options: fakeOptions(fake)}
	host := &fakeHost{}
	opts := module.StartOptions{ConfigDir: dir}
	defer m.Close(context.Background())

	ids := map[int]string{}
	for i := 0; i < maxTunnels; i++ {
		port := 20000 + i
		rec := toolRecord(t, callTool(t, m, host, opts, "ChatGPT", "tunnel_start",
			fmt.Sprintf(`{"port":%d}`, port)))
		ids[port] = rec.ID
	}
	// The ninth distinct port hits the cap, naming it.
	res := callTool(t, m, host, opts, "ChatGPT", "tunnel_start", `{"port":20099}`)
	if !res.IsError || !strings.Contains(res.Text, "8 concurrent tunnels") ||
		!strings.Contains(res.Text, "tunnel_stop") {
		t.Fatalf("ninth start = %+v, want cap error", res)
	}
	// A same-port start at the cap still returns the existing
	// tunnel (idempotent, no new client).
	again := toolRecord(t, callTool(t, m, host, opts, "ChatGPT", "tunnel_start", `{"port":20000}`))
	if again.ID != ids[20000] {
		t.Fatalf("same-port at cap = %+v", again)
	}
	// The slash command is capped too.
	if _, err := m.RunCommand(context.Background(), host, opts, "tunnel-start", []string{"20098"}); err == nil ||
		!strings.Contains(err.Error(), "tunnel limit") {
		t.Fatalf("slash start at cap err = %v", err)
	}
	// Stopping one frees a slot.
	callTool(t, m, host, opts, "ChatGPT", "tunnel_stop", fmt.Sprintf(`{"id":%q}`, ids[20000]))
	rec := toolRecord(t, callTool(t, m, host, opts, "ChatGPT", "tunnel_start", `{"port":20099}`))
	if rec.LocalPort != 20099 {
		t.Fatalf("start after freeing a slot = %+v", rec)
	}
	// Stop-all on Close traces once and clears the strip.
	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	host.waitTrace(t, "user stopped all tunnels (8).")
	if strip, _ := host.lastStrip(); strip != "" {
		t.Fatalf("strip after Close = %q, want cleared", strip)
	}
	// Configs survive Close, listed not running.
	list := callTool(t, m, host, opts, "ChatGPT", "tunnel_list", `{}`)
	var listed struct {
		Tunnels []record `json:"tunnels"`
	}
	if err := json.Unmarshal(list.Structured, &listed); err != nil || len(listed.Tunnels) != maxTunnels {
		t.Fatalf("list after Close = %s err=%v", list.Structured, err)
	}
	for _, rec := range listed.Tunnels {
		if rec.Status != "not running" || rec.PublicURL != "" || rec.UptimeS != 0 {
			t.Fatalf("saved record after Close = %+v", rec)
		}
	}
}

func TestTunnelSavedConfigToolStartReusesLabel(t *testing.T) {
	dir := t.TempDir()
	port, closeApp := localApp(t)
	defer closeApp()
	fake := fakefrp.New(t)
	defer fake.Close()
	if err := saveTunnelConfigs(dir, []tunnelConfig{{Label: "saved-app", Port: port}}); err != nil {
		t.Fatal(err)
	}
	m := &Module{options: fakeOptions(fake)}
	host := &fakeHost{}
	opts := module.StartOptions{ConfigDir: dir}
	defer m.Close(context.Background())

	// Listed before any start: not running, no starter yet.
	list := callTool(t, m, host, opts, "ChatGPT", "tunnel_list", `{}`)
	var listed struct {
		Tunnels []record `json:"tunnels"`
	}
	if err := json.Unmarshal(list.Structured, &listed); err != nil || len(listed.Tunnels) != 1 {
		t.Fatalf("list = %s err=%v", list.Structured, err)
	}
	saved := listed.Tunnels[0]
	if saved.Status != "not running" || saved.Label != "saved-app" || saved.StartedBy != "" {
		t.Fatalf("saved record = %+v", saved)
	}

	// tunnel_start for the saved port re-raises it under its
	// saved label and the same id.
	rec := toolRecord(t, callTool(t, m, host, opts, "ChatGPT", "tunnel_start",
		fmt.Sprintf(`{"port":%d}`, port)))
	if rec.ID != saved.ID || rec.Label != "saved-app" || rec.StartedBy != "ChatGPT" {
		t.Fatalf("re-raised record = %+v, want saved %+v raised by ChatGPT", rec, saved)
	}
}

func TestTunnelSlashTracesNameUser(t *testing.T) {
	dir := t.TempDir()
	port, closeApp := localApp(t)
	defer closeApp()
	fake := fakefrp.New(t)
	defer fake.Close()
	m := &Module{options: fakeOptions(fake)}
	host := &fakeHost{}
	opts := module.StartOptions{ConfigDir: dir}
	defer m.Close(context.Background())

	res, err := m.RunCommand(context.Background(), host, opts, "tunnel-start",
		[]string{strconv.Itoa(port), "my-site"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Strip == nil || !strings.Contains(*res.Strip, "my-site") {
		t.Fatalf("start strip = %v", res.Strip)
	}
	if actor := host.waitTrace(t, "user started tunnel my-site"); actor != "user" {
		t.Fatalf("slash start trace actor = %q", actor)
	}
	host.waitRow(t, "tunnel up row", func(r module.ListRow) bool {
		return r.CopyText == fake.URL
	})
	if strip, _ := host.lastStrip(); !strings.Contains(strip, "my-site ↑ ") ||
		strings.Contains(strip, "https://") {
		t.Fatalf("strip while up = %q, want host only", strip)
	}

	res, err = m.RunCommand(context.Background(), host, opts, "tunnel-stop", []string{"my-site"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Strip == nil || *res.Strip != "" {
		t.Fatalf("stop strip = %v, want cleared", res.Strip)
	}
	if actor := host.waitTrace(t, "user stopped tunnel my-site"); actor != "user" {
		t.Fatalf("slash stop trace actor = %q", actor)
	}
}
