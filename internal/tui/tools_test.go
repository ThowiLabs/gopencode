package tui

// Tests for the stage-2 step-2 tools: read and bash, the real
// executor, the permission gate (ask mode vs full access vs
// "always allow"), and the loop driving the tools end to end
// against a local fake OpenAI-compatible server (httptest). The
// bash tests run against the system shell (bash on Linux); the
// Windows shell (PowerShell) is only selected by runtime.GOOS,
// so its command shape is covered by construction, not by tests.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- tool declarations -----------------------------------------------------

// The full tool lists, in declaration order: read + shell first,
// then the registered tools in registration order (tools_agent,
// tools_files, tools_lsp, tools_mcp, tools_web), then the dynamic
// MCP tools (none here: no server is configured). Plan is the
// read-only subset: read plus the registered tools flagged
// plan=true, no shell, no MCP tools.
var wantBuildTools = []string{
	"read", "shell",
	"task", "question", "todowrite", "skill",
	"edit", "write", "glob", "grep", "list", "apply_patch",
	"lsp_hover", "lsp_definition", "lsp_diagnostics",
	"list_mcp_resources", "read_mcp_resource",
	"webfetch", "websearch",
}

var wantPlanTools = []string{
	"read",
	"question", "todowrite", "skill",
	"glob", "grep", "list",
	"lsp_hover", "lsp_definition", "lsp_diagnostics",
	"list_mcp_resources", "read_mcp_resource",
	"webfetch", "websearch",
}

func TestAgentToolsForMode(t *testing.T) {
	// No MCP server is configured in this test (empty config
	// home, fresh registry), so the dynamic MCP tools add
	// nothing to either list.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	resetMCPRegistryForTests()
	build := agentToolsForMode("build")
	if fmt.Sprint(toolNames(build)) != fmt.Sprint(wantBuildTools) {
		t.Fatalf("build tools = %v, want %v", toolNames(build), wantBuildTools)
	}
	plan := agentToolsForMode("plan")
	if fmt.Sprint(toolNames(plan)) != fmt.Sprint(wantPlanTools) {
		t.Fatalf("plan tools = %v, want %v", toolNames(plan), wantPlanTools)
	}
	// The schemas carry the parameters the model needs: read has a
	// required path, bash a required command.
	params, _ := json.Marshal(build[0].Function.Parameters)
	if !strings.Contains(string(params), `"path"`) || !strings.Contains(string(params), `"required":["path"]`) {
		t.Errorf("read parameters = %s, want a required path", params)
	}
	params, _ = json.Marshal(build[1].Function.Parameters)
	if !strings.Contains(string(params), `"command"`) || !strings.Contains(string(params), `"required":["command"]`) {
		t.Errorf("bash parameters = %s, want a required command", params)
	}
	// No modifying tool in plan: the plan list must not contain
	// shell, write, edit, apply_patch or task.
	for _, name := range []string{"shell", "write", "edit", "apply_patch", "task"} {
		for _, tl := range plan {
			if tl.Function.Name == name {
				t.Errorf("plan tools declare modifying tool %q", name)
			}
		}
	}
	// Every declared tool has a description and a strict:false
	// function schema, like opencode's tools.
	for _, tl := range build {
		if strings.TrimSpace(tl.Function.Description) == "" {
			t.Errorf("tool %q has no description", tl.Function.Name)
		}
		if tl.Function.Strict == nil || *tl.Function.Strict {
			t.Errorf("tool %q strict = %v, want strict:false", tl.Function.Name, tl.Function.Strict)
		}
	}
}

func toolNames(tools []openai.Tool) []string {
	var out []string
	for _, tl := range tools {
		out = append(out, tl.Function.Name)
	}
	return out
}

func TestToolCallDisplay(t *testing.T) {
	bash := openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"go version"}`}}
	if got := toolCallDisplay(bash); got != "go version" {
		t.Errorf("bash display = %q, want the command", got)
	}
	read := openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"README.md"}`}}
	if got := toolCallDisplay(read); got != "README.md" {
		t.Errorf("read display = %q, want the path", got)
	}
	// question shows the question text, not the options JSON.
	question := openai.ToolCall{Function: openai.FunctionCall{Name: "question", Arguments: `{"questions":[{"question":"Which framework?","options":[{"label":"React","description":""},{"label":"Vue","description":""}]}]}`}}
	if got := toolCallDisplay(question); got != "Which framework?" {
		t.Errorf("question display = %q, want the question text", got)
	}
	// todowrite shows the first todo (and how many more follow).
	todos := openai.ToolCall{Function: openai.FunctionCall{Name: "todowrite", Arguments: `{"todos":[{"content":"Write the code","status":"pending"},{"content":"Run the tests","status":"pending"}]}`}}
	if got := toolCallDisplay(todos); got != "Write the code (+1 more)" {
		t.Errorf("todowrite display = %q, want the first todo", got)
	}
	singleTodo := openai.ToolCall{Function: openai.FunctionCall{Name: "todowrite", Arguments: `{"todos":[{"content":"Only one","status":"in_progress"}]}`}}
	if got := toolCallDisplay(singleTodo); got != "Only one" {
		t.Errorf("single todowrite display = %q, want the todo", got)
	}
	// skill shows its id.
	skill := openai.ToolCall{Function: openai.FunctionCall{Name: "skill", Arguments: `{"id":"code-review"}`}}
	if got := toolCallDisplay(skill); got != "code-review" {
		t.Errorf("skill display = %q, want the skill id", got)
	}
	// A dynamic MCP tool ("<server>_<tool>") shows its first
	// string argument instead of raw JSON. The fake server is
	// registered directly in the registry, so no process starts.
	globalMCPRegistry.mu.Lock()
	if globalMCPRegistry.byName == nil {
		globalMCPRegistry.byName = map[string]mcpTool{}
	}
	globalMCPRegistry.byName["demo_demo_echo"] = mcpTool{Server: "demo", Name: "demo_echo"}
	globalMCPRegistry.mu.Unlock()
	t.Cleanup(resetMCPRegistryForTests)
	mcp := openai.ToolCall{Function: openai.FunctionCall{Name: "demo_demo_echo", Arguments: `{"message":"hola","count":3}`}}
	if got := toolCallDisplay(mcp); got != "hola" {
		t.Errorf("MCP display = %q, want the first string argument", got)
	}
	// "grep" is a real registered tool now: it shows its pattern,
	// so the unknown-tool case needs a name that is really not
	// registered anywhere.
	grep := openai.ToolCall{Function: openai.FunctionCall{Name: "grep", Arguments: `{"pattern":"func main"}`}}
	if got := toolCallDisplay(grep); got != "func main" {
		t.Errorf("grep display = %q, want the pattern", got)
	}
	other := openai.ToolCall{Function: openai.FunctionCall{Name: "definitely_not_a_real_tool", Arguments: `{"pattern":"x"}`}}
	if got := toolCallDisplay(other); got != `{"pattern":"x"}` {
		t.Errorf("unknown tool display = %q, want the raw arguments", got)
	}
	bad := openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `not json`}}
	if got := toolCallDisplay(bad); got != "not json" {
		t.Errorf("malformed display = %q, want the raw arguments", got)
	}
}

func TestLoopDeclaresToolsPerMode(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	resetMCPRegistryForTests()
	for _, tc := range []struct {
		mode string
		want []string
	}{
		{"build", wantBuildTools},
		{"plan", wantPlanTools},
	} {
		srv := newFakeChatServer(t, []string{
			`data: {"choices":[{"delta":{"content":"ok"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		})
		client := openai.NewClient(srv.URL+"/v1", "test-key")
		collectLoop(t, client, "test-model", tc.mode,
			[]openai.Message{{Role: "user", Content: "hi"}}, &stubExecutor{result: "unused"})
		reqs := srv.requests()
		if len(reqs) != 1 {
			t.Fatalf("mode %s: server saw %d requests, want 1", tc.mode, len(reqs))
		}
		if got := toolNames(reqs[0].Tools); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("mode %s: request tools = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

// --- read ------------------------------------------------------------------

func TestReadToolFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hello.txt")
	content := "line one\nline two\nline three\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)

	out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"hello.txt"}`}})
	// Like opencode, every text line carries its 1-based line
	// number ("<n>: <content>") and a trailing newline is not a
	// line of its own, so there is no phantom "4: " at the end.
	if err != nil || out.Text != "1: line one\n2: line two\n3: line three" {
		t.Fatalf("read = %q, %v, want numbered lines", out.Text, err)
	}
	// Line offset/limit: the offset is the file's 1-based line
	// (opencode's read offset), not the position inside the page.
	// limit 1 leaves more to read, so the page ends with the
	// next cursor.
	out, err = ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"hello.txt","offset":1,"limit":1}`}})
	if err != nil || out.Text != "1: line one\n[Output truncated. Continue reading with offset: 2]" {
		t.Fatalf("read offset/limit = %q, %v, want %q", out.Text, err, "1: line one plus the next cursor")
	}
	out, err = ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"hello.txt","offset":2,"limit":1}`}})
	if err != nil || out.Text != "2: line two\n[Output truncated. Continue reading with offset: 3]" {
		t.Fatalf("read offset 2 = %q, %v, want %q", out.Text, err, "2: line two plus the next cursor")
	}
	// Absolute path.
	out, err = ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: fmt.Sprintf(`{"path":%q}`, path)}})
	if err != nil || out.Text != "1: line one\n2: line two\n3: line three" {
		t.Fatalf("read absolute = %q, %v, want numbered lines", out.Text, err)
	}
	// Missing file is an error the model is told about.
	if _, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"nope.txt"}`}}); err == nil {
		t.Error("read of a missing file returned no error")
	}
	// Missing path argument is an error.
	if _, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{}`}}); err == nil {
		t.Error("read without a path returned no error")
	}
}

func TestEditDeclaredBeforeWrite(t *testing.T) {
	// opencode loads its plugins alphabetically, so edit comes
	// before write; a small model takes the first tool that
	// fits, so gopencode must declare them in the same order
	// in the request (and, through agentSystemPrompt, in the
	// prompt's # Tools section). Only their relative order is
	// pinned here — the full list is TestAgentToolsForMode's.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	resetMCPRegistryForTests()
	names := toolNames(agentToolsForMode("build"))
	edit, write := -1, -1
	for i, name := range names {
		if name == "edit" {
			edit = i
		}
		if name == "write" {
			write = i
		}
	}
	if edit < 0 || write < 0 {
		t.Fatalf("build tools = %v, want edit and write declared", names)
	}
	if edit > write {
		t.Errorf("build tools = %v, want edit declared before write", names)
	}
	// The read declaration says what opencode's says: lines
	// carry a 1-based number prefix that is not file content.
	for _, tl := range agentToolsForMode("build") {
		if tl.Function.Name == "read" {
			if !strings.Contains(tl.Function.Description, "1-based line number") ||
				!strings.Contains(tl.Function.Description, "not part of the file content") {
				t.Errorf("read description = %q, want the line-number prefix documented", tl.Function.Description)
			}
		}
	}
}

// TestReadThenEditFlow is the read→edit loop opencode's tools
// are built for: read shows numbered lines, the model copies a
// line dropping the "N: " prefix (as the edit description
// instructs), and edit replaces exactly that text — the rest of
// the file is untouched, not rewritten whole.
func TestReadThenEditFlow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "page.html")
	if err := os.WriteFile(path, []byte("<h1>Hello</h1>\n<p>Old text</p>\n<p>Keep me</p>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)

	out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"page.html"}`}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != "1: <h1>Hello</h1>\n2: <p>Old text</p>\n3: <p>Keep me</p>" {
		t.Fatalf("read = %q, want numbered lines", out.Text)
	}
	// The model copies line 2 from the read output and drops
	// the "2: " prefix, exactly as the edit description says.
	lines := strings.Split(out.Text, "\n")
	oldLine := strings.TrimPrefix(lines[1], "2: ")
	if oldLine != "<p>Old text</p>" {
		t.Fatalf("stripped line = %q, want the line without its prefix", oldLine)
	}
	args, _ := json.Marshal(map[string]string{
		"path": "page.html", "oldString": oldLine, "newString": "<p>New text</p>",
	})
	if _, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "edit", Arguments: string(args)}}); err != nil {
		t.Fatalf("edit after read: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "<h1>Hello</h1>\n<p>New text</p>\n<p>Keep me</p>\n" {
		t.Fatalf("page.html = %q, want only the edited line changed", got)
	}
}

func TestReadToolDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"."}`}})
	if err != nil {
		t.Fatalf("read dir = %v", err)
	}
	if !strings.Contains(out.Text, "dir\tsub") || !strings.Contains(out.Text, "file\ta.txt") {
		t.Errorf("read dir = %q, want the sub dir and a.txt listed", out.Text)
	}
	// Directory listings carry no line numbers, like opencode:
	// only file contents are numbered.
	for _, line := range strings.Split(out.Text, "\n") {
		if len(line) > 1 && line[0] >= '0' && line[0] <= '9' && strings.Contains(line, ": ") {
			t.Errorf("read dir line = %q, want no line-number prefix on directory entries", line)
		}
	}
}

func TestReadToolTruncatesHugeFile(t *testing.T) {
	dir := t.TempDir()
	// One line far larger than a page: opencode never returns
	// it whole — only an excerpt of its first 2000 characters,
	// with the cursor past it.
	big := strings.Repeat("x", readMaxBytes+1000)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"big.txt"}`}})
	if err != nil {
		t.Fatalf("read big = %v", err)
	}
	if len(out.Text) > readMaxBytes || !strings.Contains(out.Text, "only its first 2,000 characters") {
		t.Errorf("read big returned %d bytes without the oversized-line excerpt", len(out.Text))
	}
	// Many lines: the first page ends with the next cursor,
	// and following it reads the rest.
	var b strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	if err := os.WriteFile(filepath.Join(dir, "many.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"many.txt"}`}})
	if err != nil {
		t.Fatalf("read many = %v", err)
	}
	if !strings.Contains(out.Text, "[Output truncated. Continue reading with offset: 2001]") {
		t.Errorf("read many = %q, want the first page with the next cursor at 2001", firstLine(out.Text)+"…")
	}
	out, err = ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `{"path":"many.txt","offset":2001}`}})
	if err != nil {
		t.Fatalf("read many page 2 = %v", err)
	}
	if !strings.HasPrefix(out.Text, "2001: line 2001") || strings.Contains(out.Text, "Continue reading") {
		t.Errorf("read many page 2 = %q, want lines 2001-3000 with no next cursor", firstLine(out.Text)+"…")
	}
}

// --- bash ------------------------------------------------------------------

func bashCall(command string) openai.ToolCall {
	args, _ := json.Marshal(map[string]string{"command": command})
	return openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: string(args)}}
}

func TestBashToolEchoPipeAndCd(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	ctx := context.Background()

	out, err := ex.Execute(ctx, bashCall("echo hello"))
	if err != nil || strings.TrimSpace(out.Text) != "hello" {
		t.Fatalf("echo = %q, %v, want hello", out.Text, err)
	}
	// The real shell interprets pipes and && (no shell in Go).
	out, err = ex.Execute(ctx, bashCall(`echo hello | tr a-z A-Z && echo done`))
	if err != nil || out.Text != "HELLO\ndone" {
		t.Fatalf("pipe/&& = %q, %v, want HELLO + done", out.Text, err)
	}
	// The shell is persistent for the turn: cd carries over.
	if _, err := ex.Execute(ctx, bashCall("mkdir -p sub && cd sub")); err != nil {
		t.Fatalf("cd = %v", err)
	}
	out, err = ex.Execute(ctx, bashCall("pwd"))
	if err != nil || !strings.HasSuffix(strings.TrimSpace(out.Text), "/sub") {
		t.Fatalf("pwd after cd = %q, %v, want the sub dir", out.Text, err)
	}
	// A failing command is a result with its exit code, not a Go
	// error: the model sees the failure and can react.
	out, err = ex.Execute(ctx, bashCall("false"))
	if err != nil {
		t.Fatalf("false returned a Go error %v, want a result with the exit code", err)
	}
	if !strings.Contains(out.Text, "exited with code 1") {
		t.Errorf("false result = %q, want the exit code in it", out.Text)
	}
	// Unknown commands fail the same way (exit 127).
	out, err = ex.Execute(ctx, bashCall("definitely-not-a-command-xyz"))
	if err != nil || !strings.Contains(out.Text, "exited with code 127") {
		t.Fatalf("unknown command = %q, %v, want the 127 exit code", out.Text, err)
	}
	// Missing command argument is an error.
	if _, err := ex.Execute(ctx, openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{}`}}); err == nil {
		t.Error("bash without a command returned no error")
	}
}

func TestBashToolCreatesFile(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	_, err := ex.Execute(context.Background(), bashCall(`cat > page.html <<'HTMLEOF'
<!DOCTYPE html><title>Hi</title>
HTMLEOF
ls page.html`))
	if err != nil {
		t.Fatalf("heredoc create = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "page.html"))
	if err != nil || !strings.Contains(string(data), "<title>Hi</title>") {
		t.Fatalf("page.html = %q, %v, want the heredoc contents on disk", data, err)
	}
}

func TestBashToolTimeout(t *testing.T) {
	// Wave 5, piece 3 (opencode's shell backgrounding): a
	// command that outlives its timeout is NOT killed and does
	// NOT error — it moves to the background, the call returns
	// the background notice, and the turn continues.
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	ex.timeout = 200 * time.Millisecond
	out, err := ex.Execute(context.Background(), bashCall("sleep 3; echo still-ran"))
	if err != nil {
		t.Fatalf("sleep with a 200ms timeout errored: %v (want the background notice, not an error)", err)
	}
	if !strings.Contains(out.Text, "moved to the background") {
		t.Fatalf("timed-out.Text shell = %q, want the background notice", out.Text)
	}
	// The next command starts a fresh shell and works (the
	// backgrounded shell belongs to the job now).
	alive, err := ex.Execute(context.Background(), bashCall("echo alive"))
	if err != nil || strings.TrimSpace(alive.Text) != "alive" {
		t.Fatalf("echo after timeout = %q, %v, want a working fresh shell", alive.Text, err)
	}
	// And the backgrounded command really kept running to
	// completion instead of being killed at the timeout.
	jobs := ex.backgroundRegistry().list("")
	if len(jobs) != 1 {
		t.Fatalf("registry has %d jobs, want 1", len(jobs))
	}
	deadline := time.Now().Add(10 * time.Second)
	for !jobs[0].isDone() {
		if time.Now().After(deadline) {
			t.Fatal("backgrounded sleep did not finish within 10s")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got, _, _ := jobs[0].result(); !strings.Contains(got, "still-ran") {
		t.Errorf("background job output = %q, want the command's echo", got)
	}
}

func TestBashToolOutputTruncated(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out, err := ex.Execute(context.Background(), bashCall("seq 1 5000"))
	if err != nil {
		t.Fatalf("seq = %v", err)
	}
	lines := strings.Split(strings.TrimRight(out.Text, "\n"), "\n")
	if len(lines) > bashMaxLines+1 || !strings.Contains(out.Text, "truncated") {
		t.Errorf("seq returned %d lines without a truncation note", len(lines))
	}
	if lines[0] != "1" || lines[bashMaxLines-1] != "2000" {
		t.Errorf("seq first/last kept lines = %q/%q, want 1/2000", lines[0], lines[bashMaxLines-1])
	}
}

func TestExecutorUnknownToolAndBadArgs(t *testing.T) {
	ex := newRealToolExecutor(t.TempDir(), autoAcceptPermission)
	// "grep" is a real registered tool now, so the unknown-tool
	// case needs a name that is really not registered anywhere.
	if _, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "definitely_not_a_real_tool", Arguments: `{}`}}); err == nil {
		t.Error("unknown tool returned no error")
	}
	if _, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: `not json`}}); err == nil {
		t.Error("malformed arguments returned no error")
	}
}

// --- permission gate -------------------------------------------------------

func TestPermissionGateAskAndReply(t *testing.T) {
	gate := newPermissionGate()
	defer gate.close()
	decided := make(chan string, 1)
	go func() {
		d, err := gate.ask(context.Background(), "shell", "go version", "s1")
		if err != nil {
			t.Errorf("gate.ask = %v", err)
			return
		}
		decided <- d
	}()
	var ask *permissionAsk
	select {
	case ask = <-gate.askCh:
	case <-time.After(2 * time.Second):
		t.Fatal("no ask arrived on the gate")
	}
	if ask.action != "shell" || ask.resource != "go version" || ask.sessionID != "s1" {
		t.Fatalf("ask = %+v, want the bash call", ask)
	}
	ask.reply <- "once"
	select {
	case d := <-decided:
		if d != "once" {
			t.Errorf("decision = %q, want once", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ask did not return after the reply")
	}
}

func TestPermissionGateClosesOnTurnEnd(t *testing.T) {
	gate := newPermissionGate()
	gate.close()
	if _, err := gate.ask(context.Background(), "shell", "go version", "s1"); err != errGateClosed {
		t.Errorf("ask on a closed gate = %v, want errGateClosed", err)
	}
	// waitPermAskCmd exits on a closed gate instead of blocking.
	cmd := waitPermAskCmd(gate)
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		if _, ok := msg.(permissionGateDoneMsg); !ok {
			t.Errorf("wait msg = %T, want permissionGateDoneMsg", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitPermAskCmd did not return on a closed gate")
	}
}

func TestPermissionAllowedPatterns(t *testing.T) {
	patterns := []string{"go *", "README.md"}
	if !permissionAllowed("shell", "go version", patterns) {
		t.Error("go version should match the go * pattern")
	}
	if !permissionAllowed("shell", "go test ./...", patterns) {
		t.Error("go test should match the go * pattern")
	}
	if permissionAllowed("shell", "rm -rf /", patterns) {
		t.Error("rm -rf / must not match any pattern")
	}
	if !permissionAllowed("read", "README.md", patterns) {
		t.Error("README.md should match its exact pattern")
	}
	if permissionAllowed("read", "other.md", patterns) {
		t.Error("other.md must not match the README.md pattern")
	}
}

func TestExecutorRejectsWhenPermissionDenied(t *testing.T) {
	dir := t.TempDir()
	reject := func(_ context.Context, _, _ string) (string, error) { return "reject", nil }
	ex := newRealToolExecutor(dir, reject)
	if _, err := ex.Execute(context.Background(), bashCall("echo hi")); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("rejected bash = %v, want a rejection error", err)
	}
	// A rejected call must not have run: no file was created.
	if _, err := ex.Execute(context.Background(), bashCall("touch should-not-exist.txt")); err == nil {
		t.Error("rejected touch returned no error")
	}
	if _, err := os.Stat(filepath.Join(dir, "should-not-exist.txt")); !os.IsNotExist(err) {
		t.Error("rejected touch created the file anyway")
	}
}

func TestExecutorAskCancelledWithTurn(t *testing.T) {
	gate := newPermissionGate()
	defer gate.close()
	ex := newRealToolExecutor(t.TempDir(), func(ctx context.Context, action, resource string) (string, error) {
		return gate.ask(ctx, action, resource, "s1")
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := ex.Execute(ctx, bashCall("echo hi"))
		done <- err
	}()
	// The executor is blocked waiting for permission; cancelling
	// the turn must unblock it.
	select {
	case <-gate.askCh:
		cancel()
	case <-time.After(2 * time.Second):
		t.Fatal("executor never asked for permission")
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "context canceled") {
			t.Errorf("cancelled execute = %v, want a context-canceled error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("executor did not unblock on cancel")
	}
}

// --- loop end to end with real tools ---------------------------------------

// TestLoopRealBashCreatesFile is the user's scenario: the model is
// asked to create an HTML file, calls bash, the file lands on disk,
// and the model confirms with text. The fake server scripts the
// two rounds (tool call, then text) and the executor is real,
// auto-accepting permission.
func TestLoopRealBashCreatesFile(t *testing.T) {
	dir := t.TempDir()
	// The tool-call chunk is built with json.Marshal, so the
	// heredoc's newlines are escaped properly inside the
	// arguments string (a raw newline would break the SSE JSON).
	argsJSON, _ := json.Marshal(map[string]string{"command": "cat > web.html <<'HTMLEOF'\n<!DOCTYPE html><title>Bonita</title>\nHTMLEOF\nls web.html"})
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1",
		"function": map[string]any{"name": "shell", "arguments": string(argsJSON)},
	}}}}}})
	srv := newFakeChatServer(t,
		[]string{
			"data: " + string(chunk),
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Listo, creé web.html."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Crea un html de una web bonita pero sin mucho codigo"}}, ex)
	var done *agentEvent
	var toolResult *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "toolResult" {
			toolResult = &events[i]
		}
	}
	if done == nil || done.text != "Listo, creé web.html." {
		t.Fatalf("done = %+v, want the confirmation text", done)
	}
	if toolResult == nil || !strings.Contains(toolResult.result, "web.html") {
		t.Fatalf("toolResult = %+v, want the ls output naming web.html", toolResult)
	}
	data, err := os.ReadFile(filepath.Join(dir, "web.html"))
	if err != nil || !strings.Contains(string(data), "<title>Bonita</title>") {
		t.Fatalf("web.html on disk = %q, %v, want the created file", data, err)
	}
	// The second request fed the bash result back as a tool message.
	reqs := srv.requests()
	if len(reqs) != 2 {
		t.Fatalf("server saw %d requests, want 2", len(reqs))
	}
	toolMsg := reqs[1].Messages[len(reqs[1].Messages)-1]
	if toolMsg.Role != "tool" || toolMsg.ToolCallID != "call_1" || !strings.Contains(toolMsg.Content, "web.html") {
		t.Errorf("second request last message = %+v, want the bash result as a tool message", toolMsg)
	}
	// The request used the "auto" model id, like the user's endpoint.
	if reqs[0].Model != "auto" {
		t.Errorf("request model = %q, want auto", reqs[0].Model)
	}
}

func TestLoopRealReadShowsFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("buy milk\ncall ana\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"name":"read","arguments":"{\"path\":\"notes.txt\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"The file says: buy milk, call ana."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Lee notes.txt"}}, ex)
	var done *agentEvent
	var toolResult *agentEvent
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "toolResult" {
			toolResult = &events[i]
		}
	}
	if done == nil || done.text != "The file says: buy milk, call ana." {
		t.Fatalf("done = %+v, want the confirmation text", done)
	}
	if toolResult == nil || !strings.Contains(toolResult.result, "buy milk") {
		t.Fatalf("toolResult = %+v, want the file contents", toolResult)
	}
}

// --- permission panel wired to a live turn ---------------------------------

// TestPermissionPanelAnswersLoopAsk drives Update by hand: a turn
// is running with a permission gate, the executor asks, the panel
// opens, Enter allows once, and the executor unblocks and runs the
// command. It proves the gate, the panel and resolvePermission are
// wired together — the piece the tmux captures show.
func TestPermissionPanelAnswersLoopAsk(t *testing.T) {
	m := tempConfigModel(t)
	m.permMode = permAsk
	m.agentGen = map[string]int{"s1": 1}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	gate := newPermissionGate()
	m.agentPermGate = map[string]*permissionGate{"s1": gate}
	m.cur().running = true

	// The executor asks through the turn's gate, like startAgentLoop wires it.
	ex := newRealToolExecutor(t.TempDir(), func(ctx context.Context, action, resource string) (string, error) {
		return gate.ask(ctx, action, resource, "s1")
	})
	var wg sync.WaitGroup
	wg.Add(1)
	var execErr error
	var execOut ToolResult
	go func() {
		defer wg.Done()
		execOut, execErr = ex.Execute(context.Background(), bashCall("echo allowed"))
	}()
	// The wait command receives the ask; Update opens the panel.
	var askMsg permissionAskMsg
	cmdDone := make(chan tea.Msg, 1)
	go func() { cmdDone <- waitPermAskCmd(gate)() }()
	select {
	case msg := <-cmdDone:
		var ok bool
		askMsg, ok = msg.(permissionAskMsg)
		if !ok {
			t.Fatalf("wait msg = %T, want permissionAskMsg", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no permission ask arrived")
	}
	updated, _ := m.Update(askMsg)
	m = updated.(Model)
	if m.permission == nil {
		t.Fatal("permission panel did not open for the ask")
	}
	if m.permission.action != "shell" || !strings.Contains(m.permission.command, "echo allowed") {
		t.Fatalf("panel = %+v, want the bash call", m.permission)
	}
	// Enter on "Allow once" (the first option) resolves it.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.permission != nil {
		t.Fatal("panel still open after Enter")
	}
	wg.Wait()
	if execErr != nil || strings.TrimSpace(execOut.Text) != "allowed" {
		t.Fatalf("execute after allow = %q, %v, want the echo output", execOut.Text, execErr)
	}
	if m.permOutcome != "once" {
		t.Errorf("permOutcome = %q, want once", m.permOutcome)
	}
}

// TestPermissionPanelRejectBlocksTool is the same flow with Reject:
// the executor must fail and nothing runs.
func TestPermissionPanelRejectBlocksTool(t *testing.T) {
	m := tempConfigModel(t)
	m.permMode = permAsk
	m.agentGen = map[string]int{"s1": 1}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	gate := newPermissionGate()
	m.agentPermGate = map[string]*permissionGate{"s1": gate}
	m.cur().running = true

	dir := t.TempDir()
	ex := newRealToolExecutor(dir, func(ctx context.Context, action, resource string) (string, error) {
		return gate.ask(ctx, action, resource, "s1")
	})
	done := make(chan error, 1)
	go func() {
		_, err := ex.Execute(context.Background(), bashCall("touch blocked.txt"))
		done <- err
	}()
	var askMsg permissionAskMsg
	cmdDone := make(chan tea.Msg, 1)
	go func() { cmdDone <- waitPermAskCmd(gate)() }()
	select {
	case msg := <-cmdDone:
		var ok bool
		askMsg, ok = msg.(permissionAskMsg)
		if !ok {
			t.Fatalf("wait msg = %T, want permissionAskMsg", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no permission ask arrived")
	}
	updated, _ := m.Update(askMsg)
	m = updated.(Model)
	// Move to Reject (last option) and confirm.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "rejected") {
			t.Errorf("rejected execute = %v, want a rejection error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("executor did not unblock on reject")
	}
	if _, err := os.Stat(filepath.Join(dir, "blocked.txt")); !os.IsNotExist(err) {
		t.Error("rejected touch created the file anyway")
	}
}

// TestTurnAskFullAccessAndAllowlist exercises the real ask
// function startAgentLoop builds (makeTurnAsk): full access never
// asks, an allowlisted call never asks, and anything else goes
// through the gate.
func TestTurnAskFullAccessAndAllowlist(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	gate := newPermissionGate()
	defer gate.close()

	full := makeTurnAsk(permFull, gate, "s1")
	if d, err := full(context.Background(), "shell", "rm -rf /"); err != nil || d != "always" {
		t.Fatalf("full access ask = %q, %v, want always with no prompt", d, err)
	}
	select {
	case <-gate.askCh:
		t.Fatal("full access sent an ask to the gate")
	default:
	}

	saveAllowedPermission("go *")
	ask := makeTurnAsk(permAsk, gate, "s1")
	if d, err := ask(context.Background(), "shell", "go version"); err != nil || d != "always" {
		t.Fatalf("allowlisted ask = %q, %v, want always with no prompt", d, err)
	}
	select {
	case <-gate.askCh:
		t.Fatal("allowlisted call sent an ask to the gate")
	default:
	}

	// A non-allowlisted call in ask mode goes through the gate.
	decided := make(chan string, 1)
	go func() {
		d, err := ask(context.Background(), "shell", "rm -rf /")
		if err != nil {
			t.Errorf("gated ask = %v", err)
			return
		}
		decided <- d
	}()
	var pending *permissionAsk
	select {
	case pending = <-gate.askCh:
	case <-time.After(2 * time.Second):
		t.Fatal("non-allowlisted call never reached the gate")
	}
	if pending.action != "shell" || pending.resource != "rm -rf /" {
		t.Fatalf("pending ask = %+v, want the bash call", pending)
	}
	pending.reply <- "reject"
	select {
	case d := <-decided:
		if d != "reject" {
			t.Errorf("decision = %q, want reject", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ask did not return after the reply")
	}
	// The persisted pattern survives a reload.
	if got := loadAllowedPermissions(); len(got) != 1 || got[0] != "go *" {
		t.Errorf("allowed patterns after reload = %v, want [go *]", got)
	}
}

// TestExecutorParallelShellCallsSerialize: two shell calls at once
// share one persistent shell, so they must serialize through the
// same pipe (shellMu) — no interleaved output or end markers —
// and each must return its own output. The shell must stay in
// sync afterwards (cd persists).
func TestExecutorParallelShellCallsSerialize(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	var wg sync.WaitGroup
	results := make([]ToolResult, 2)
	errs := make([]error, 2)
	cmds := []string{"sleep 0.2; echo slow", "echo fast"}
	for i, cmd := range cmds {
		wg.Add(1)
		go func(i int, cmd string) {
			defer wg.Done()
			results[i], errs[i] = ex.Execute(context.Background(), bashCall(cmd))
		}(i, cmd)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("shell call %d = %v", i, err)
		}
	}
	if strings.TrimSpace(results[0].Text) != "slow" || strings.TrimSpace(results[1].Text) != "fast" {
		t.Fatalf("parallel shell results = %q, %q, want slow/fast", results[0].Text, results[1].Text)
	}
	if _, err := ex.Execute(context.Background(), bashCall("mkdir -p sub && cd sub")); err != nil {
		t.Fatalf("cd after parallel calls = %v", err)
	}
	out, err := ex.Execute(context.Background(), bashCall("pwd"))
	if err != nil || !strings.HasSuffix(strings.TrimSpace(out.Text), "/sub") {
		t.Fatalf("pwd after parallel calls = %q, %v, want the sub dir", out.Text, err)
	}
}
