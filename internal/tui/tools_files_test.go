package tui

// Tests for the phase-A file tools: write, edit, glob, grep, list
// and apply_patch. They drive the real executor (auto-accepting
// permission) against a temp dir, plus one end-to-end loop test
// per tool family against the scripted fake chat server.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func fileToolCall(name, args string) openai.ToolCall {
	return openai.ToolCall{Function: openai.FunctionCall{Name: name, Arguments: args}}
}

func mustExecFileTool(t *testing.T, ex *realToolExecutor, call openai.ToolCall) string {
	t.Helper()
	out, err := ex.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("%s %s: unexpected error: %v", call.Function.Name, call.Function.Arguments, err)
	}
	return out.Text
}

func writeToolTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readToolTestFile(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// --- registration ----------------------------------------------------------

func TestFileToolsRegistered(t *testing.T) {
	want := map[string]bool{
		"write": false, "edit": false, "apply_patch": false,
		"glob": true, "grep": true, "list": true,
	}
	for name, plan := range want {
		var found *registeredTool
		for i := range toolRegistry {
			if toolRegistry[i].decl.Function.Name == name {
				found = &toolRegistry[i]
			}
		}
		if found == nil {
			t.Errorf("tool %q is not registered", name)
			continue
		}
		if found.plan != plan {
			t.Errorf("tool %q plan = %v, want %v", name, found.plan, plan)
		}
		if found.decl.Function.Strict == nil || *found.decl.Function.Strict {
			t.Errorf("tool %q strict is not false", name)
		}
	}
	// Plan mode offers only the read-only file tools; build offers all six.
	planNames := toolNames(registeredToolsForMode("plan"))
	hasName := func(names []string, want string) bool {
		for _, n := range names {
			if n == want {
				return true
			}
		}
		return false
	}
	for _, name := range []string{"glob", "grep", "list"} {
		if !hasName(planNames, name) {
			t.Errorf("plan tools = %v, want %q", planNames, name)
		}
	}
	for _, name := range []string{"write", "edit", "apply_patch"} {
		if hasName(planNames, name) {
			t.Errorf("plan tools = %v, must not contain %q", planNames, name)
		}
	}
	if got := len(registeredToolsForMode("build")); got < 6 {
		t.Errorf("build registered tools = %d, want at least 6 (the file tools; other phases add more)", got)
	}
}

// --- write -----------------------------------------------------------------

func TestWriteToolCreatesOverwritesAndMakesDirs(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)

	out := mustExecFileTool(t, ex, fileToolCall("write", `{"path":"a/b/c.txt","content":"hello"}`))
	if !strings.Contains(out, "Created file successfully: a/b/c.txt") || !strings.Contains(out, "5 bytes") {
		t.Fatalf("write create = %q, want Created + path + size", out)
	}
	if got := readToolTestFile(t, dir, "a/b/c.txt"); got != "hello" {
		t.Fatalf("a/b/c.txt = %q, want hello", got)
	}

	out = mustExecFileTool(t, ex, fileToolCall("write", `{"path":"a/b/c.txt","content":"hello again"}`))
	if !strings.Contains(out, "Wrote file successfully: a/b/c.txt") {
		t.Fatalf("write overwrite = %q, want Wrote", out)
	}
	if got := readToolTestFile(t, dir, "a/b/c.txt"); got != "hello again" {
		t.Fatalf("a/b/c.txt after overwrite = %q, want hello again", got)
	}
}

func TestWriteToolMissingPath(t *testing.T) {
	ex := newRealToolExecutor(t.TempDir(), autoAcceptPermission)
	_, err := ex.Execute(context.Background(), fileToolCall("write", `{"content":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("write without path: err = %v, want a missing-path error", err)
	}
}

// --- edit ------------------------------------------------------------------

func TestEditToolExactReplaceAllAndErrors(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "a.txt", "foo bar\nfoo baz\nlast foo\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)

	// One match, with context to disambiguate.
	out := mustExecFileTool(t, ex, fileToolCall("edit", `{"path":"a.txt","oldString":"foo bar","newString":"foo qux"}`))
	if !strings.Contains(out, "Edited a.txt (1 replacement)") {
		t.Fatalf("edit = %q", out)
	}
	if got := readToolTestFile(t, dir, "a.txt"); got != "foo qux\nfoo baz\nlast foo\n" {
		t.Fatalf("a.txt = %q", got)
	}

	// Ambiguous without replaceAll: "foo" now matches three times.
	_, err := ex.Execute(context.Background(), fileToolCall("edit", `{"path":"a.txt","oldString":"foo","newString":"FOO"}`))
	if err == nil || !strings.Contains(err.Error(), "3 matches") {
		t.Fatalf("ambiguous edit: err = %v, want a 3-matches error", err)
	}

	// replaceAll replaces all three.
	out = mustExecFileTool(t, ex, fileToolCall("edit", `{"path":"a.txt","oldString":"foo","newString":"FOO","replaceAll":true}`))
	if !strings.Contains(out, "(3 replacements)") {
		t.Fatalf("edit replaceAll = %q", out)
	}
	if got := readToolTestFile(t, dir, "a.txt"); got != "FOO qux\nFOO baz\nlast FOO\n" {
		t.Fatalf("a.txt after replaceAll = %q", got)
	}

	// No match: a clear error, and the file is untouched.
	_, err = ex.Execute(context.Background(), fileToolCall("edit", `{"path":"a.txt","oldString":"nope","newString":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "Could not find oldString") {
		t.Fatalf("missing edit: err = %v, want a not-found error", err)
	}

	// Identical strings and empty oldString are rejected.
	_, err = ex.Execute(context.Background(), fileToolCall("edit", `{"path":"a.txt","oldString":"FOO","newString":"FOO"}`))
	if err == nil || !strings.Contains(err.Error(), "identical") {
		t.Fatalf("identical edit: err = %v", err)
	}
	_, err = ex.Execute(context.Background(), fileToolCall("edit", `{"path":"a.txt","oldString":"","newString":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "must not be empty") {
		t.Fatalf("empty edit: err = %v", err)
	}

	// Missing file.
	_, err = ex.Execute(context.Background(), fileToolCall("edit", `{"path":"ghost.txt","oldString":"a","newString":"b"}`))
	if err == nil || !strings.Contains(err.Error(), "File not found") {
		t.Fatalf("edit missing file: err = %v", err)
	}
}

func TestEditToolCRLFPreserved(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "crlf.txt", "one\r\ntwo\r\nthree\r\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	mustExecFileTool(t, ex, fileToolCall("edit", `{"path":"crlf.txt","oldString":"two","newString":"TWO"}`))
	if got := readToolTestFile(t, dir, "crlf.txt"); got != "one\r\nTWO\r\nthree\r\n" {
		t.Fatalf("crlf.txt = %q, want CRLF preserved", got)
	}
}

// --- glob ------------------------------------------------------------------

func TestGlobMatcher(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"**/*.ts", "src/a.ts", true},
		{"**/*.ts", "a.ts", true},
		{"**/*.ts", "src/a.js", false},
		{"src/**/*.tsx", "src/deep/b.tsx", true},
		{"src/**/*.tsx", "src/b.tsx", true},
		{"*.go", "internal/tui/x.go", true}, // no slash: base name, any depth
		{"*.go", "x.md", false},
		{"*.{ts,tsx}", "a.tsx", true},
		{"*.{ts,tsx}", "a.ts", true},
		{"*.{ts,tsx}", "a.js", false},
		{"src/*.go", "src/a.go", true},
		{"src/*.go", "src/deep/a.go", false},
		{"file?.txt", "file1.txt", true},
		{"file?.txt", "file12.txt", false},
		{"[a-c].txt", "b.txt", true},
		{"[a-c].txt", "d.txt", false},
	}
	for _, c := range cases {
		if got := globMatch(c.pattern, c.path); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

func TestGlobToolStarStarGitignoreHiddenAndLimit(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "src/a.ts", "x")
	writeToolTestFile(t, dir, "src/deep/b.ts", "x")
	writeToolTestFile(t, dir, "src/c.js", "x")
	writeToolTestFile(t, dir, "ignored/d.ts", "x")
	writeToolTestFile(t, dir, ".hidden/e.ts", "x")
	writeToolTestFile(t, dir, ".gitignore", "ignored/\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)

	out := mustExecFileTool(t, ex, fileToolCall("glob", `{"pattern":"**/*.ts"}`))
	if out != "src/a.ts\nsrc/deep/b.ts" {
		t.Fatalf("glob **/*.ts = %q, want the two src files (no ignored/, no hidden)", out)
	}

	// Hidden files appear with hidden:true.
	out = mustExecFileTool(t, ex, fileToolCall("glob", `{"pattern":"**/*.ts","hidden":true}`))
	if !strings.Contains(out, ".hidden/e.ts") {
		t.Fatalf("glob hidden = %q, want .hidden/e.ts", out)
	}

	// Limit truncates with a note.
	out = mustExecFileTool(t, ex, fileToolCall("glob", `{"pattern":"**/*.ts","limit":1}`))
	if !strings.Contains(out, "src/a.ts") || !strings.Contains(out, "truncated") {
		t.Fatalf("glob limit = %q, want first match + truncation note", out)
	}

	// No matches.
	out = mustExecFileTool(t, ex, fileToolCall("glob", `{"pattern":"**/*.py"}`))
	if out != "No files found" {
		t.Fatalf("glob no match = %q", out)
	}

	// A file as search path is an error.
	_, err := ex.Execute(context.Background(), fileToolCall("glob", `{"pattern":"*.ts","path":"src/a.ts"}`))
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("glob file path: err = %v", err)
	}
}

func TestGitignoreNegation(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "logs/a.log", "x")
	writeToolTestFile(t, dir, "logs/keep.log", "x")
	writeToolTestFile(t, dir, ".gitignore", "*.log\n!keep.log\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out := mustExecFileTool(t, ex, fileToolCall("glob", `{"pattern":"**/*.log"}`))
	if out != "logs/keep.log" {
		t.Fatalf("glob with negation = %q, want only logs/keep.log", out)
	}
}

// --- grep ------------------------------------------------------------------

func TestGrepToolRegexLiteralCaseIncludeLimit(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "a.go", "package main\n\nfunc main() {\n\tfmt.Println(\"hi\")\n}\n")
	writeToolTestFile(t, dir, "b.md", "func main is here too\n")
	writeToolTestFile(t, dir, "sub/c.go", "func helper() {}\nfunc main() {}\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)

	out := mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"func main"}`))
	if out != "a.go:3:func main() {\nb.md:1:func main is here too\nsub/c.go:2:func main() {}" {
		t.Fatalf("grep = %q", out)
	}

	// Regex: anchored word.
	out = mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"^func \\w+\\(\\) \\{\\}$"}`))
	if !strings.Contains(out, "sub/c.go:1:func helper() {}") {
		t.Fatalf("grep regex = %q", out)
	}

	// Case-insensitive.
	out = mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"FUNC MAIN","caseSensitive":false}`))
	if !strings.Contains(out, "a.go:3:") {
		t.Fatalf("grep insensitive = %q", out)
	}

	// Literal: the regex metacharacters are matched as text.
	// "func main() {" is a substring of both "func main() {"
	// and "func main() {}".
	out = mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"func main() {","literal":true}`))
	if out != "a.go:3:func main() {\nsub/c.go:2:func main() {}" {
		t.Fatalf("grep literal = %q", out)
	}

	// Include filters by glob.
	out = mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"func main","include":"*.go"}`))
	if strings.Contains(out, "b.md") {
		t.Fatalf("grep include = %q, must not contain b.md", out)
	}

	// Limit truncates.
	out = mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"func","limit":2}`))
	if !strings.Contains(out, "truncated") || strings.Count(out, "\n") != 3 {
		t.Fatalf("grep limit = %q, want 2 matches + note", out)
	}

	// No matches.
	out = mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"zzz-nope"}`))
	if out != "No matches found" {
		t.Fatalf("grep no match = %q", out)
	}

	// Bad regex is a clear error.
	_, err := ex.Execute(context.Background(), fileToolCall("grep", `{"pattern":"("}`))
	if err == nil || !strings.Contains(err.Error(), "Invalid regex") {
		t.Fatalf("grep bad regex: err = %v", err)
	}

	// A single file as path searches just that file.
	out = mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"func main","path":"b.md"}`))
	if out != "b.md:1:func main is here too" {
		t.Fatalf("grep single file = %q", out)
	}
}

func TestGrepToolSkipsBinary(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "bin.dat", "hello\x00world hello\n")
	writeToolTestFile(t, dir, "txt.txt", "hello\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out := mustExecFileTool(t, ex, fileToolCall("grep", `{"pattern":"hello"}`))
	if out != "txt.txt:1:hello" {
		t.Fatalf("grep binary = %q, want only txt.txt", out)
	}
}

// --- cancellation ----------------------------------------------------------

// bigSearchTree builds a tree big enough that a full walk takes
// well over a few milliseconds (100 dirs x 50 files), so a
// context cancelled a few ms in catches the walk mid-flight.
func bigSearchTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for d := 0; d < 100; d++ {
		sub := filepath.Join(dir, "dir"+string(rune('a'+d%26))+string(rune('a'+(d/26)%26))+string(rune('a'+(d/676)%26)))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := 0; f < 50; f++ {
			name := filepath.Join(sub, "file"+string(rune('a'+f%26))+string(rune('a'+(f/26)%26))+".txt")
			if err := os.WriteFile(name, []byte("needle line one\nplain line two\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func TestGlobCancelledMidWalk(t *testing.T) {
	dir := bigSearchTree(t)
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(5 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := ex.Execute(ctx, fileToolCall("glob", `{"pattern":"**/*.txt"}`))
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("glob cancelled = %v, want a cancellation error", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("glob took %v after cancel, want it to stop fast", elapsed)
	}
}

func TestGrepCancelledMidWalk(t *testing.T) {
	dir := bigSearchTree(t)
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(5 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := ex.Execute(ctx, fileToolCall("grep", `{"pattern":"needle"}`))
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("grep cancelled = %v, want a cancellation error", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("grep took %v after cancel, want it to stop fast", elapsed)
	}
}

func TestSearchCancelledImmediately(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "a.txt", "needle\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, call := range []openai.ToolCall{
		fileToolCall("glob", `{"pattern":"**/*.txt"}`),
		fileToolCall("grep", `{"pattern":"needle"}`),
	} {
		_, err := ex.Execute(ctx, call)
		if err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Errorf("%s with cancelled ctx = %v, want a cancellation error", call.Function.Name, err)
		}
	}
}

func TestGrepCancelledInSingleBigFile(t *testing.T) {
	dir := t.TempDir()
	// One file with 200k lines: the walk has nothing to stop on,
	// so the per-line check inside the file must catch the cancel.
	var b strings.Builder
	for i := 0; i < 200000; i++ {
		b.WriteString("plain line\n")
	}
	writeToolTestFile(t, dir, "big.txt", b.String())
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(5 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := ex.Execute(ctx, fileToolCall("grep", `{"pattern":"needle","path":"big.txt"}`))
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("grep single file cancelled = %v, want a cancellation error", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("grep single file took %v after cancel, want it to stop fast", elapsed)
	}
}

// --- list ------------------------------------------------------------------

func TestListTool(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "b.txt", "x")
	writeToolTestFile(t, dir, "a.go", "x")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)

	out := mustExecFileTool(t, ex, fileToolCall("list", `{"path":"."}`))
	if out != "file\ta.go\nfile\tb.txt\ndir\tsub" {
		t.Fatalf("list = %q", out)
	}

	out = mustExecFileTool(t, ex, fileToolCall("list", `{"pattern":"*.go"}`))
	if out != "file\ta.go" {
		t.Fatalf("list pattern = %q", out)
	}

	out = mustExecFileTool(t, ex, fileToolCall("list", `{"path":"sub"}`))
	if out != "No entries found" {
		t.Fatalf("list empty = %q", out)
	}

	_, err := ex.Execute(context.Background(), fileToolCall("list", `{"path":"a.go"}`))
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("list file: err = %v", err)
	}
}

// --- apply_patch -----------------------------------------------------------

const samplePatch = "*** Begin Patch\n" +
	"*** Add File: hello.txt\n" +
	"+Hello world\n" +
	"*** Update File: src/app.py\n" +
	"*** Move to: src/main.py\n" +
	"@@ def greet():\n" +
	"-    print(\"Hi\")\n" +
	"+    print(\"Hello, world!\")\n" +
	"*** Delete File: obsolete.txt\n" +
	"*** End Patch\n"

func TestApplyPatchToolAddUpdateMoveDelete(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "src/app.py", "def greet():\n    print(\"Hi\")\n")
	writeToolTestFile(t, dir, "obsolete.txt", "old\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)

	args, _ := json.Marshal(map[string]string{"patchText": samplePatch})
	out := mustExecFileTool(t, ex, fileToolCall("apply_patch", string(args)))
	if !strings.Contains(out, "Success. Updated the following files:") ||
		!strings.Contains(out, "A hello.txt") ||
		!strings.Contains(out, "M src/main.py") ||
		!strings.Contains(out, "D obsolete.txt") {
		t.Fatalf("apply_patch = %q", out)
	}
	if got := readToolTestFile(t, dir, "hello.txt"); got != "Hello world\n" {
		t.Fatalf("hello.txt = %q", got)
	}
	if got := readToolTestFile(t, dir, "src/main.py"); got != "def greet():\n    print(\"Hello, world!\")\n" {
		t.Fatalf("src/main.py = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "src/app.py")); !os.IsNotExist(err) {
		t.Fatalf("src/app.py still exists after move")
	}
	if _, err := os.Stat(filepath.Join(dir, "obsolete.txt")); !os.IsNotExist(err) {
		t.Fatalf("obsolete.txt still exists after delete")
	}
}

func TestApplyPatchToolErrors(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "a.py", "def f():\n    return 1\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	patch := func(text string) error {
		args, _ := json.Marshal(map[string]string{"patchText": text})
		_, err := ex.Execute(context.Background(), fileToolCall("apply_patch", string(args)))
		return err
	}

	// No envelope.
	if err := patch("*** Add File: x.txt\n+hi\n"); err == nil || !strings.Contains(err.Error(), "Begin Patch") {
		t.Errorf("patch without envelope: err = %v", err)
	}
	// Empty patch.
	if err := patch("*** Begin Patch\n*** End Patch\n"); err == nil || !strings.Contains(err.Error(), "empty patch") {
		t.Errorf("empty patch: err = %v", err)
	}
	// Context that does not match the file.
	if err := patch("*** Begin Patch\n*** Update File: a.py\n@@ def g():\n-return 1\n+return 2\n*** End Patch\n"); err == nil || !strings.Contains(err.Error(), "could not find context") {
		t.Errorf("patch bad context: err = %v", err)
	}
	// Update of a missing file.
	if err := patch("*** Begin Patch\n*** Update File: ghost.py\n@@ x\n-y\n+z\n*** End Patch\n"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("patch missing file: err = %v", err)
	}
	// Delete of a missing file.
	if err := patch("*** Begin Patch\n*** Delete File: ghost.py\n*** End Patch\n"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("patch delete missing: err = %v", err)
	}
	// An add line without its '+' prefix.
	if err := patch("*** Begin Patch\n*** Add File: x.txt\nno plus\n*** End Patch\n"); err == nil || !strings.Contains(err.Error(), "does not start with '+'") {
		t.Errorf("patch add without plus: err = %v", err)
	}
	// A failed patch leaves the file untouched (prepare before write).
	if err := patch("*** Begin Patch\n*** Update File: a.py\n@@ def f():\n-    return 1\n+    return 2\n*** Update File: a.py\n@@ nope\n-x\n+y\n*** End Patch\n"); err == nil {
		t.Errorf("patch with a bad second hunk: expected an error")
	}
	if got := readToolTestFile(t, dir, "a.py"); got != "def f():\n    return 1\n" {
		t.Fatalf("a.py after failed patch = %q, want it untouched", got)
	}
}

func TestApplyPatchEndOfFile(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "a.txt", "one\ntwo\nthree\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	patch := "*** Begin Patch\n*** Update File: a.txt\n@@ one\n-two\n+TWO\n*** End of File\n*** End Patch\n"
	args, _ := json.Marshal(map[string]string{"patchText": patch})
	_, err := ex.Execute(context.Background(), fileToolCall("apply_patch", string(args)))
	if err == nil || !strings.Contains(err.Error(), "End of File") {
		t.Fatalf("patch End of File mid-file: err = %v, want an End of File error", err)
	}
	patch = "*** Begin Patch\n*** Update File: a.txt\n@@ two\n-three\n+THREE\n*** End of File\n*** End Patch\n"
	args, _ = json.Marshal(map[string]string{"patchText": patch})
	mustExecFileTool(t, ex, fileToolCall("apply_patch", string(args)))
	if got := readToolTestFile(t, dir, "a.txt"); got != "one\ntwo\nTHREE\n" {
		t.Fatalf("a.txt = %q", got)
	}
}

// --- permission ------------------------------------------------------------

func TestFileToolsAskPermission(t *testing.T) {
	dir := t.TempDir()
	deny := func(context.Context, string, string) (string, error) { return "reject", nil }
	ex := newRealToolExecutor(dir, deny)
	_, err := ex.Execute(context.Background(), fileToolCall("write", `{"path":"x.txt","content":"hi"}`))
	if err == nil || !strings.Contains(err.Error(), "permission rejected") {
		t.Fatalf("write denied: err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "x.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("x.txt was written despite the rejection")
	}
}

// --- loop end to end -------------------------------------------------------

func TestLoopRealWriteCreatesFile(t *testing.T) {
	dir := t.TempDir()
	argsJSON, _ := json.Marshal(map[string]string{
		"path":    "index.html",
		"content": "<!DOCTYPE html>\n<title>Bonita</title>\n<h1>Hola</h1>\n",
	})
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_w1",
		"function": map[string]any{"name": "write", "arguments": string(argsJSON)},
	}}}}}})
	srv := newFakeChatServer(t,
		[]string{
			"data: " + string(chunk),
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Listo, creé index.html."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Crea un index.html bonito"}}, ex)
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
	if done == nil || done.text != "Listo, creé index.html." {
		t.Fatalf("done = %+v", done)
	}
	if toolResult == nil || !strings.Contains(toolResult.result, "Created file successfully: index.html") {
		t.Fatalf("toolResult = %+v, want the write confirmation", toolResult)
	}
	if got := readToolTestFile(t, dir, "index.html"); !strings.Contains(got, "<title>Bonita</title>") {
		t.Fatalf("index.html = %q", got)
	}
}

func TestLoopRealGlobAndGrep(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "main.go", "package main\n\nfunc main() {}\n")
	writeToolTestFile(t, dir, "util.go", "package main\n\nfunc helper() {}\n")
	srv := newFakeChatServer(t,
		[]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_g1","function":{"name":"glob","arguments":"{\"pattern\":\"**/*.go\"}"}},{"index":1,"id":"call_g2","function":{"name":"grep","arguments":"{\"pattern\":\"func main\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		[]string{
			`data: {"choices":[{"delta":{"content":"Encontré main.go y util.go; func main está en main.go."}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		},
	)
	client := openai.NewClient(srv.URL+"/v1", "test-key")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	events := collectLoop(t, client, "auto", "build",
		[]openai.Message{{Role: "user", Content: "Busca los archivos Go y dónde está func main"}}, ex)
	var done *agentEvent
	var results []string
	for i := range events {
		if events[i].kind == "done" {
			done = &events[i]
		}
		if events[i].kind == "toolResult" {
			results = append(results, events[i].result)
		}
	}
	if done == nil || !strings.Contains(done.text, "main.go") {
		t.Fatalf("done = %+v", done)
	}
	if len(results) != 2 {
		t.Fatalf("toolResults = %d, want 2 (glob + grep)", len(results))
	}
	joined := strings.Join(results, "\n")
	if !strings.Contains(joined, "main.go") || !strings.Contains(joined, "util.go") || !strings.Contains(joined, "main.go:3:func main() {}") {
		t.Fatalf("toolResults = %q", joined)
	}
}

// --- live-diff phase 0: the executor returns the diff ----------------------

// TestEditReturnsPatch: a finished edit carries its unified diff
// (real line numbers, 3 context lines) next to the model-facing
// result text — the text stays what the model sees.
func TestEditReturnsPatch(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "notes.txt", "one\ntwo\nthree\nfour\nfive\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	args, _ := json.Marshal(map[string]string{"path": "notes.txt", "oldString": "two\nthree", "newString": "TWO\nTHREE"})
	res, err := ex.Execute(context.Background(), fileToolCall("edit", string(args)))
	if err != nil {
		t.Fatalf("edit = %v", err)
	}
	if res.Text != "Edited notes.txt (1 replacement)" {
		t.Errorf("edit text = %q, want the result text", res.Text)
	}
	if add, del := diffCounts(res.Patch); add != 2 || del != 2 {
		t.Fatalf("edit patch counts = +%d -%d, want +2 -2:\n%s", add, del, res.Patch)
	}
	hunks := parsePatch(res.Patch)
	if len(hunks) != 1 {
		t.Fatalf("edit patch = %d hunks, want 1:\n%s", len(hunks), res.Patch)
	}
	if hunks[0].header != "@@ -1,5 +1,5 @@" {
		t.Errorf("edit hunk header = %q, want @@ -1,5 +1,5 @@", hunks[0].header)
	}
	if len(res.Files) != 0 {
		t.Errorf("edit Files = %d entries, want none (patch tools use Files)", len(res.Files))
	}
}

// TestEditReplaceAllReturnsOneHunkPerOccurrence: replaceAll
// replaces every occurrence and the diff has one hunk per zone.
func TestEditReplaceAllReturnsOneHunkPerOccurrence(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "a.txt", "keep\nfoo\nmid one\nmid two\nmid three\nmid four\nmid five\nmid six\nmid seven\nfoo\ntail\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	args, _ := json.Marshal(map[string]any{"path": "a.txt", "oldString": "foo", "newString": "bar", "replaceAll": true})
	res, err := ex.Execute(context.Background(), fileToolCall("edit", string(args)))
	if err != nil {
		t.Fatalf("edit replaceAll = %v", err)
	}
	if res.Text != "Edited a.txt (2 replacements)" {
		t.Errorf("edit text = %q, want 2 replacements", res.Text)
	}
	hunks := parsePatch(res.Patch)
	if len(hunks) != 2 {
		t.Fatalf("replaceAll patch = %d hunks, want 2 (one per occurrence):\n%s", len(hunks), res.Patch)
	}
	if hunks[0].header != "@@ -1,5 +1,5 @@" || hunks[1].header != "@@ -7,5 +7,5 @@" {
		t.Errorf("replaceAll hunk headers = %q, %q, want @@ -1,5 +1,5 @@ and @@ -7,5 +7,5 @@", hunks[0].header, hunks[1].header)
	}
	if add, del := diffCounts(res.Patch); add != 2 || del != 2 {
		t.Errorf("replaceAll patch counts = +%d -%d, want +2 -2", add, del)
	}
}

// TestWriteNewFileReturnsAllAddedPatch: writing a file that did
// not exist diffs as all additions.
func TestWriteNewFileReturnsAllAddedPatch(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	args, _ := json.Marshal(map[string]string{"path": "new.txt", "content": "hello\nworld\n"})
	res, err := ex.Execute(context.Background(), fileToolCall("write", string(args)))
	if err != nil {
		t.Fatalf("write = %v", err)
	}
	if res.Text != "Created file successfully: new.txt (12 bytes)" {
		t.Errorf("write text = %q", res.Text)
	}
	if add, del := diffCounts(res.Patch); add != 2 || del != 0 {
		t.Fatalf("new file patch counts = +%d -%d, want +2 -0:\n%s", add, del, res.Patch)
	}
	if !strings.HasPrefix(res.Patch, "@@ -0,0 +1,2 @@\n+hello\n+world") {
		t.Errorf("new file patch =\n%s\nwant it to start @@ -0,0 +1,2 @@ with all + lines", res.Patch)
	}
}

// TestWriteExistingFileReturnsDiff: overwriting a file diffs
// against its previous content, not as all additions.
func TestWriteExistingFileReturnsDiff(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "old.txt", "alpha\nbeta\ngamma\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	args, _ := json.Marshal(map[string]string{"path": "old.txt", "content": "alpha\nBETA\ngamma\ndelta\n"})
	res, err := ex.Execute(context.Background(), fileToolCall("write", string(args)))
	if err != nil {
		t.Fatalf("write = %v", err)
	}
	if add, del := diffCounts(res.Patch); add != 2 || del != 1 {
		t.Fatalf("overwrite patch counts = +%d -%d, want +2 -1:\n%s", add, del, res.Patch)
	}
	if !strings.Contains(res.Patch, "-beta\n+BETA") {
		t.Errorf("overwrite patch =\n%s\nwant the beta->BETA change", res.Patch)
	}
}

// TestEditCRLFReturnsPatchWithoutCR: a CRLF file edits on the LF
// view — the patch never leaks \r, and the file keeps its CRLF
// endings (applyEdit restores the dominant ending).
func TestEditCRLFReturnsPatchWithoutCR(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "crlf.txt", "one\r\ntwo\r\nthree\r\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	res, err := ex.Execute(context.Background(), fileToolCall("edit", `{"path":"crlf.txt","oldString":"two","newString":"TWO"}`))
	if err != nil {
		t.Fatalf("edit CRLF = %v", err)
	}
	if strings.Contains(res.Patch, "\r") {
		t.Errorf("CRLF patch leaks \\r:\n%q", res.Patch)
	}
	if add, del := diffCounts(res.Patch); add != 1 || del != 1 {
		t.Errorf("CRLF patch counts = +%d -%d, want +1 -1:\n%s", add, del, res.Patch)
	}
	if got := readToolTestFile(t, dir, "crlf.txt"); got != "one\r\nTWO\r\nthree\r\n" {
		t.Fatalf("crlf.txt = %q, want CRLF preserved", got)
	}
}

// TestApplyPatchReturnsFiles: an apply_patch carries one diffFile
// per touched file (add, moved update, delete), with its patch
// and counts — the renderPatchTool block reads these.
func TestApplyPatchReturnsFiles(t *testing.T) {
	dir := t.TempDir()
	writeToolTestFile(t, dir, "src/app.py", "def greet():\n    print(\"Hi\")\n")
	writeToolTestFile(t, dir, "obsolete.txt", "old\n")
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	args, _ := json.Marshal(map[string]string{"patchText": samplePatch})
	res, err := ex.Execute(context.Background(), fileToolCall("apply_patch", string(args)))
	if err != nil {
		t.Fatalf("apply_patch = %v", err)
	}
	if !strings.Contains(res.Text, "Success. Updated the following files:") {
		t.Errorf("apply_patch text = %q", res.Text)
	}
	if res.Patch != "" {
		t.Errorf("apply_patch Patch = %q, want empty (patch tools use Files)", res.Patch)
	}
	if len(res.Files) != 3 {
		t.Fatalf("apply_patch Files = %d entries, want 3: %+v", len(res.Files), res.Files)
	}
	want := []struct {
		path, status string
		add, del     int
	}{
		{"hello.txt", "added", 1, 0},
		{"src/main.py", "modified", 1, 1},
		{"obsolete.txt", "deleted", 0, 1},
	}
	for i, w := range want {
		f := res.Files[i]
		if f.path != w.path || f.status != w.status || f.additions != w.add || f.deletions != w.del {
			t.Errorf("Files[%d] = %+v, want path %q status %q +%d -%d", i, f, w.path, w.status, w.add, w.del)
		}
		if f.patch == "" || !strings.Contains(f.patch, "@@") {
			t.Errorf("Files[%d].patch = %q, want a unified diff", i, f.patch)
		}
	}
}
