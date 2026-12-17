package tui

// Tests for the headless `gopencode run` subcommand: one agent turn
// without the TUI, driven against a local fake OpenAI-compatible
// server (httptest). No real provider, no API key, no network, no
// terminal — RunHeadless runs in-process, so a passing test already
// proves no TTY is needed.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seedHeadlessHome writes a temp HOME with a provider pointing at
// the fake server and the given permissions mode, and returns the
// home and work directories. It mirrors how the TUI reads its
// config (providers.json, settings.json under ~/.gopencode).
func seedHeadlessHome(t *testing.T, srvURL, permMode string) (home, workdir string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfgDir := filepath.Join(home, ".gopencode")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	providers := fmt.Sprintf(`{"provider":{"acme":{"name":"Acme","options":{"baseURL":%q},"apiKey":"test-key","models":["acme-1"]}}}`+"\n", srvURL+"/v1")
	if err := os.WriteFile(filepath.Join(cfgDir, "providers.json"), []byte(providers), 0o644); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{"permissionsMode":%q}`+"\n", permMode)
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	workdir = filepath.Join(home, "work")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	return home, workdir
}

// parseJSONL decodes stdout as one JSON object per line.
func parseJSONL(t *testing.T, out []byte) []map[string]any {
	t.Helper()
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("stdout line is not JSON: %q (%v)\nfull stdout:\n%s", line, err, out)
		}
		events = append(events, ev)
	}
	return events
}

func TestSplitRunArgs(t *testing.T) {
	cases := []struct {
		args      []string
		wantFlags []string
		wantPos   []string
	}{
		{[]string{"task"}, nil, []string{"task"}},
		{[]string{"--format", "json", "task"}, []string{"--format", "json"}, []string{"task"}},
		{[]string{"task", "--format", "json"}, []string{"--format", "json"}, []string{"task"}},
		{[]string{"--format=json", "task"}, []string{"--format=json"}, []string{"task"}},
		{[]string{"task", "--model", "acme/acme-1"}, []string{"--model", "acme/acme-1"}, []string{"task"}},
		{[]string{"--", "- task"}, nil, []string{"- task"}},
		{[]string{"--", "--format", "json"}, nil, []string{"--format", "json"}},
		{[]string{"-"}, nil, []string{"-"}},
	}
	for _, c := range cases {
		flags, pos := splitRunArgs(c.args)
		if fmt.Sprint(flags) != fmt.Sprint(c.wantFlags) || fmt.Sprint(pos) != fmt.Sprint(c.wantPos) {
			t.Errorf("splitRunArgs(%q) = flags %v pos %v, want flags %v pos %v", c.args, flags, pos, c.wantFlags, c.wantPos)
		}
	}
}

func TestParseRunArgs(t *testing.T) {
	opts, err := parseRunArgs([]string{"--format", "json", "--timeout", "5m", "do it"})
	if err != nil {
		t.Fatalf("parseRunArgs = %v", err)
	}
	if opts.task != "do it" || opts.format != "json" || opts.timeout != 5*time.Minute {
		t.Errorf("parseRunArgs = %+v, want task %q format json timeout 5m", opts, "do it")
	}
	// Defaults: text format, 10m timeout.
	opts, err = parseRunArgs([]string{"do it"})
	if err != nil {
		t.Fatalf("parseRunArgs = %v", err)
	}
	if opts.format != "text" || opts.timeout != 10*time.Minute {
		t.Errorf("parseRunArgs defaults = %+v, want format text timeout 10m", opts)
	}
	// --timeout 0 means no timeout.
	opts, err = parseRunArgs([]string{"--timeout", "0", "do it"})
	if err != nil || opts.timeout != 0 {
		t.Errorf("parseRunArgs --timeout 0 = %+v, %v", opts, err)
	}
	for _, args := range [][]string{
		{},
		{"one", "two"},
		{"--format", "xml", "do it"},
		{"--timeout", "banana", "do it"},
		{"--timeout", "-5s", "do it"},
		{"--nope", "do it"},
	} {
		if _, err := parseRunArgs(args); err == nil {
			t.Errorf("parseRunArgs(%q) = no error, want a usage error", args)
		}
	}
	if _, err := parseRunArgs([]string{"--help"}); err != errRunHelp {
		t.Errorf("parseRunArgs(--help) = %v, want errRunHelp", err)
	}
}

func TestRunHeadlessNoTask(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := RunHeadless(nil, &stdout, &stderr); code != 2 {
		t.Errorf("RunHeadless() = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "a task is required") {
		t.Errorf("stderr = %q, want a task-is-required error", stderr.String())
	}
	if code := RunHeadless([]string{"one", "two"}, &stdout, &stderr); code != 2 {
		t.Errorf("RunHeadless(one two) = %d, want 2", code)
	}
}

func TestRunHeadlessHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := RunHeadless([]string{"--help"}, &stdout, &stderr); code != 0 {
		t.Errorf("RunHeadless(--help) = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "gopencode run") {
		t.Errorf("stdout = %q, want the run usage", stdout.String())
	}
}

func TestRunHeadlessUnknownModel(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	_, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	code := RunHeadless([]string{"--dir", workdir, "--model", "nope/nope", "do it"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("RunHeadless unknown model = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), `unknown model "nope/nope"`) {
		t.Errorf("stderr = %q, want the unknown-model error", stderr.String())
	}
	if !strings.Contains(stderr.String(), "acme/acme-1") {
		t.Errorf("stderr = %q, want the available models listed", stderr.String())
	}
	if len(srv.requests()) != 0 {
		t.Errorf("server saw %d requests, want 0 (fail before the turn)", len(srv.requests()))
	}
	// With --format json the failure is still the last stdout line:
	// a result event with the exit code, so a harness can decide
	// pass/fail from stdout alone.
	stdout.Reset()
	stderr.Reset()
	code = RunHeadless([]string{"--dir", workdir, "--model", "nope/nope", "--format", "json", "do it"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("RunHeadless unknown model (json) = %d, want 2", code)
	}
	events := parseJSONL(t, stdout.Bytes())
	if len(events) == 0 {
		t.Fatalf("stdout has no JSONL events: %q", stdout.String())
	}
	last := events[len(events)-1]
	if last["type"] != "result" || last["success"] != false || last["exit_code"] != float64(2) {
		t.Errorf("last event = %v, want a failing result event with exit_code 2", last)
	}
}

func TestRunHeadlessUnknownProvider(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	_, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	if code := RunHeadless([]string{"--dir", workdir, "--provider", "nope", "do it"}, &stdout, &stderr); code != 2 {
		t.Errorf("RunHeadless unknown provider = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), `unknown provider "nope"`) {
		t.Errorf("stderr = %q, want the unknown-provider error", stderr.String())
	}
	if code := RunHeadless([]string{"--dir", workdir, "--model", "acme/acme-1", "--provider", "other", "do it"}, &stdout, &stderr); code != 2 {
		t.Errorf("RunHeadless model/provider mismatch = %d, want 2", code)
	}
}

func TestRunHeadlessPermissionsAskFailsFast(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	_, workdir := seedHeadlessHome(t, srv.URL, "ask")
	var stdout, stderr bytes.Buffer
	code := RunHeadless([]string{"--dir", workdir, "do it"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("RunHeadless ask mode = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "full access") {
		t.Errorf("stderr = %q, want the full-access requirement", stderr.String())
	}
	if len(srv.requests()) != 0 {
		t.Errorf("server saw %d requests, want 0 (must fail before the turn, never hang on a prompt)", len(srv.requests()))
	}
}

func TestRunHeadlessJSON(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"Hello "}}]}`,
		`data: {"choices":[{"delta":{"content":"**world**"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"completion_tokens":7}}`,
	})
	home, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	code := RunHeadless([]string{"--dir", workdir, "--format", "json", "say hello"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("RunHeadless = %d, stderr = %q, want 0", code, stderr.String())
	}
	events := parseJSONL(t, stdout.Bytes())
	var kinds []string
	for _, ev := range events {
		kinds = append(kinds, ev["type"].(string))
	}
	if len(events) == 0 || events[len(events)-1]["type"] != "result" {
		t.Fatalf("events = %v, want the last line to be the result event", kinds)
	}
	last := events[len(events)-1]
	if last["success"] != true || last["exit_code"] != float64(0) || last["answer"] != "Hello **world**" || last["output_tokens"] != float64(7) {
		t.Errorf("result event = %v, want success, exit 0, answer %q, 7 tokens", last, "Hello **world**")
	}
	foundText := false
	for _, ev := range events {
		if ev["type"] == "text" && strings.Contains(ev["text"].(string), "Hello") {
			foundText = true
		}
	}
	if !foundText {
		t.Errorf("events = %v, want a text event carrying the reply", kinds)
	}
	// The session is persisted like a TUI session: the turn's
	// transcript and the generated title survive the run.
	st, err := OpenSessionStore("")
	if err != nil {
		t.Fatalf("OpenSessionStore = %v", err)
	}
	defer CloseSessionStore(st)
	list, err := ListPersistedSessions(st)
	if err != nil || len(list) != 1 {
		t.Fatalf("persisted sessions = %v, %v, want exactly 1", len(list), err)
	}
	if list[0].Directory != workdir {
		t.Errorf("persisted session directory = %q, want %q", list[0].Directory, workdir)
	}
	sess, err := LoadPersistedSession(st, list[0].ID)
	if err != nil {
		t.Fatalf("LoadPersistedSession = %v", err)
	}
	if sess.title != "Hello **world**" {
		t.Errorf("persisted session title = %q, want the generated title", sess.title)
	}
	foundUser, foundAnswer := false, false
	for _, msg := range sess.messages {
		if msg.Role == "user" && msg.Body == "say hello" {
			foundUser = true
		}
		if msg.Role == "assistant" && strings.Contains(msg.Body, "Hello **world**") {
			foundAnswer = true
		}
	}
	if !foundUser || !foundAnswer {
		t.Errorf("persisted transcript lacks the task (%v) or the answer (%v)", foundUser, foundAnswer)
	}
	_ = home
}

func TestRunHeadlessTextWithTool(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"write","arguments":"{\"path\":\"hello.txt\",\"content\":\"hello headless\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Wrote hello.txt."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	_, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	code := RunHeadless([]string{"--dir", workdir, "write hello.txt"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("RunHeadless = %d, stderr = %q, want 0", code, stderr.String())
	}
	// Text mode: the final answer alone on stdout, progress on stderr.
	if strings.TrimSpace(stdout.String()) != "Wrote hello.txt." {
		t.Errorf("stdout = %q, want the final answer only", stdout.String())
	}
	if !strings.Contains(stderr.String(), "→ write: hello.txt") {
		t.Errorf("stderr = %q, want the tool-call progress line", stderr.String())
	}
	if !strings.Contains(stderr.String(), "✓ write") {
		t.Errorf("stderr = %q, want the tool-completion line", stderr.String())
	}
	// The real executor ran: the file is on disk in the workdir.
	data, err := os.ReadFile(filepath.Join(workdir, "hello.txt"))
	if err != nil || string(data) != "hello headless" {
		t.Errorf("hello.txt = %q, %v, want %q", data, err, "hello headless")
	}
}

func TestRunHeadlessJSONToolCall(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"shell","arguments":"{\"command\":\"echo hi\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Done."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	_, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	code := RunHeadless([]string{"--dir", workdir, "--format", "json", "run echo hi"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("RunHeadless = %d, stderr = %q, want 0", code, stderr.String())
	}
	events := parseJSONL(t, stdout.Bytes())
	var call, result map[string]any
	for _, ev := range events {
		switch ev["type"] {
		case "tool_call":
			call = ev
		case "tool_result":
			result = ev
		}
	}
	if call == nil || call["name"] != "shell" || !strings.Contains(call["arguments"].(string), "echo hi") {
		t.Errorf("tool_call event = %v, want the shell call with echo hi", call)
	}
	if result == nil || result["name"] != "shell" || !strings.Contains(result["result"].(string), "hi") {
		t.Errorf("tool_result event = %v, want the shell output", result)
	}
	if result["truncated"] != false {
		t.Errorf("tool_result truncated = %v, want false", result["truncated"])
	}
	last := events[len(events)-1]
	if last["type"] != "result" || last["success"] != true || last["answer"] != "Done." {
		t.Errorf("last event = %v, want the successful result with the answer", last)
	}
}

// TestRunHeadlessQuestionFailsFast: the model calls question in
// a headless run. There is no user to answer, so the call fails
// at once with proceed-without-asking feedback, the model
// continues, and the run exits 0 — it must not hang on the
// question gate until the run timeout.
func TestRunHeadlessQuestionFailsFast(t *testing.T) {
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_q","function":{"name":"question","arguments":"{\"questions\":[{\"question\":\"Which features?\",\"header\":\"Features\",\"multiple\":true,\"options\":[{\"label\":\"Dark mode\"},{\"label\":\"Export to PDF\"}]}]}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Proceeding without asking."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	_, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := RunHeadless([]string{"--dir", workdir, "--format", "json", "--timeout", "30s", "ask me which features"}, &stdout, &stderr)
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("RunHeadless = %d, stderr = %q, want 0", code, stderr.String())
	}
	if elapsed > 10*time.Second {
		t.Errorf("headless question run took %v, want it to fail fast, not hang", elapsed)
	}
	events := parseJSONL(t, stdout.Bytes())
	var result map[string]any
	for _, ev := range events {
		if ev["type"] == "tool_result" && ev["name"] == "question" {
			result = ev
		}
	}
	if result == nil || !strings.Contains(result["result"].(string),
		"question: no interactive user is available in headless mode; proceed without asking") {
		t.Errorf("question tool_result event = %v, want the proceed-without-asking feedback", result)
	}
	last := events[len(events)-1]
	if last["type"] != "result" || last["success"] != true || last["answer"] != "Proceeding without asking." {
		t.Errorf("last event = %v, want the successful result with the answer", last)
	}
}

func TestRunHeadlessBareModelAndProvider(t *testing.T) {
	srv := newFakeChatServer(t, []string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	})
	_, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	// Bare model id resolves to the only provider carrying it.
	if code := RunHeadless([]string{"--dir", workdir, "--model", "acme-1", "hi"}, &stdout, &stderr); code != 0 {
		t.Errorf("RunHeadless bare model = %d, stderr = %q, want 0", code, stderr.String())
	}
	// --provider alone takes its first model.
	stdout.Reset()
	stderr.Reset()
	if code := RunHeadless([]string{"--dir", workdir, "--provider", "acme", "hi"}, &stdout, &stderr); code != 0 {
		t.Errorf("RunHeadless provider only = %d, stderr = %q, want 0", code, stderr.String())
	}
	// Flags after the task work too.
	stdout.Reset()
	stderr.Reset()
	if code := RunHeadless([]string{"hi", "--dir", workdir, "--model", "acme/acme-1"}, &stdout, &stderr); code != 0 {
		t.Errorf("RunHeadless flags after task = %d, stderr = %q, want 0", code, stderr.String())
	}
	if got := srv.requests(); len(got) < 3 {
		t.Errorf("server saw %d requests, want at least 3 (one turn each)", len(got))
	}
}

func TestRunHeadlessServerError(t *testing.T) {
	// A 400 is not retryable, so the turn fails at once (a 500
	// would be retried by the shared client with backoff, like
	// the TUI — up to ~84s — before the same exit 1).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintln(w, `{"error":{"message":"boom"}}`)
	}))
	t.Cleanup(srv.Close)
	_, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	code := RunHeadless([]string{"--dir", workdir, "--format", "json", "do it"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("RunHeadless server error = %d, want 1", code)
	}
	events := parseJSONL(t, stdout.Bytes())
	if len(events) == 0 {
		t.Fatalf("stdout has no JSONL events: %q", stdout.String())
	}
	last := events[len(events)-1]
	if last["type"] != "result" || last["success"] != false || last["exit_code"] != float64(1) {
		t.Errorf("last event = %v, want a failing result event with exit_code 1", last)
	}
	if last["error"] == nil || last["error"] == "" {
		t.Errorf("last event = %v, want the error carried", last)
	}
}

func TestRunHeadlessTimeout(t *testing.T) {
	// A server that never answers: the run must cancel the turn
	// at --timeout and exit 1, not hang.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read the body first: the server only notices the
		// client going away once the body is consumed — a
		// handler that blocks without reading it never sees
		// r.Context().Done() fire, and srv.Close would wait
		// on the open connection forever.
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	_, workdir := seedHeadlessHome(t, srv.URL, "full access")
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := RunHeadless([]string{"--dir", workdir, "--timeout", "100ms", "do it"}, &stdout, &stderr)
	elapsed := time.Since(start)
	if code != 1 {
		t.Errorf("RunHeadless timeout = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "timed out after 100ms") {
		t.Errorf("stderr = %q, want the timeout message", stderr.String())
	}
	if elapsed > 30*time.Second {
		t.Errorf("RunHeadless took %v, want it to stop near the timeout", elapsed)
	}
	// The timed-out turn is still saved: the task is in the store.
	st, err := OpenSessionStore("")
	if err != nil {
		t.Fatalf("OpenSessionStore = %v", err)
	}
	defer CloseSessionStore(st)
	list, err := ListPersistedSessions(st)
	if err != nil || len(list) != 1 {
		t.Fatalf("persisted sessions = %v, %v, want exactly 1", len(list), err)
	}
	sess, err := LoadPersistedSession(st, list[0].ID)
	if err != nil {
		t.Fatalf("LoadPersistedSession = %v", err)
	}
	found := false
	for _, msg := range sess.messages {
		if msg.Role == "user" && msg.Body == "do it" {
			found = true
		}
	}
	if !found {
		t.Errorf("persisted transcript lacks the task")
	}
}
