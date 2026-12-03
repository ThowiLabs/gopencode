package tui

// Tests for the global tool-result truncation (retained.go,
// opencode's tool-output.ts) and the read improvements in
// tools.go (next cursor, binary detection, 1-based offset).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// TestMain points the retained-output directory at a temp dir
// for the whole package run, so no test — including the older
// shell tests that go through Execute and trigger a truncation
// — writes retained files into the real ~/.gopencode.
func TestMain(m *testing.M) {
	retainedDirOverride = filepath.Join(os.TempDir(), "gopencode-test-tool-output")
	_ = os.RemoveAll(retainedDirOverride)
	code := m.Run()
	_ = os.RemoveAll(retainedDirOverride)
	os.Exit(code)
}

func retainedDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// --- global truncation -----------------------------------------------------

func TestCountToolOutputLines(t *testing.T) {
	for _, tc := range []struct {
		text string
		want int
	}{
		{"", 0},
		{"a", 1},
		{"a\n", 1},
		{"a\nb\nc", 3},
		{"a\nb\nc\n", 3},
		{"\n", 1},
		{"\n\n", 2},
	} {
		if got := countToolOutputLines(tc.text); got != tc.want {
			t.Errorf("countToolOutputLines(%q) = %d, want %d", tc.text, got, tc.want)
		}
	}
}

func TestTruncateToolOutputWithinLimits(t *testing.T) {
	dir := retainedDir(t)
	short := "hello\nworld"
	if got := truncateToolOutputInDir(short, dir); got != short {
		t.Errorf("short output changed: %q", got)
	}
	// Exactly at the limits is not truncated: 2000 lines, and
	// a single line of exactly 50 KiB.
	lines := make([]string, toolOutputMaxLines)
	for i := range lines {
		lines[i] = "x"
	}
	exact := strings.Join(lines, "\n")
	if got := truncateToolOutputInDir(exact, dir); got != exact {
		t.Errorf("2000-line output changed (%d bytes)", len(got))
	}
	oneLine := strings.Repeat("y", toolOutputMaxBytes)
	if got := truncateToolOutputInDir(oneLine, dir); got != oneLine {
		t.Errorf("50 KiB one-line output changed (%d bytes)", len(got))
	}
	// Nothing was retained for outputs within the limits.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("retained dir has %d files, want none for in-limit output", len(entries))
	}
}

func TestTruncateToolOutputLines(t *testing.T) {
	dir := retainedDir(t)
	var b strings.Builder
	for i := 1; i <= 2500; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	full := strings.TrimRight(b.String(), "\n")
	got := truncateToolOutputInDir(full, dir)
	lines := strings.Split(got, "\n")
	// The preview is the first 2000 lines plus the marker.
	if len(lines) != toolOutputMaxLines+1 {
		t.Fatalf("truncated output has %d lines, want %d + marker", len(lines), toolOutputMaxLines)
	}
	if lines[0] != "line 1" || lines[toolOutputMaxLines-1] != "line 2000" {
		t.Errorf("preview first/last = %q/%q, want line 1/line 2000", lines[0], lines[toolOutputMaxLines-1])
	}
	marker := lines[toolOutputMaxLines]
	if !strings.Contains(marker, "showing lines 1-2000 of 2500") || !strings.Contains(marker, "full output saved to ") {
		t.Errorf("marker = %q, want the lines shown and the retained path", marker)
	}
	// The retained file holds the COMPLETE output.
	path := retainedPathOf(t, got)
	if !strings.HasPrefix(path, dir+string(filepath.Separator)+"tool_") {
		t.Errorf("retained path = %q, want it under %s", path, dir)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("retained file unreadable: %v", err)
	}
	if string(saved) != full {
		t.Errorf("retained file is %d bytes, want the full %d", len(saved), len(full))
	}
	if matched, _ := regexp.MatchString(`^tool_[0-9a-f]{12}$`, filepath.Base(path)); !matched {
		t.Errorf("retained filename = %q, want tool_<12 hex chars>", filepath.Base(path))
	}
}

func TestTruncateToolOutputBytes(t *testing.T) {
	dir := retainedDir(t)
	// One line of 60_000 'a's: the byte limit cuts first, mid-line.
	full := strings.Repeat("a", 60000)
	got := truncateToolOutputInDir(full, dir)
	if !strings.Contains(got, "[Output truncated: showing lines 1-1 of 1 (last line cut); full output saved to ") {
		t.Errorf("marker = %q, want lines 1-1 of 1 with (last line cut)", lastLineOf(got))
	}
	shown := strings.SplitN(got, "\n", 2)[0]
	if len(shown) != toolOutputMaxBytes {
		t.Errorf("shown line is %d bytes, want %d", len(shown), toolOutputMaxBytes)
	}
	saved, err := os.ReadFile(retainedPathOf(t, got))
	if err != nil {
		t.Fatal(err)
	}
	if string(saved) != full {
		t.Errorf("retained file is %d bytes, want the full 60000", len(saved))
	}
	// A cut never splits a UTF-8 rune: 51_199 'a's then 'é'
	// (2 bytes) then more text must back off before the 'é'.
	multi := strings.Repeat("a", toolOutputMaxBytes-1) + "é" + strings.Repeat("b", 1000)
	got = truncateToolOutputInDir(multi, dir)
	if !utf8.ValidString(got) {
		t.Error("truncated output is not valid UTF-8")
	}
	if strings.Contains(strings.SplitN(got, "\n", 2)[0], "é") {
		t.Error("truncated output kept the half-cut multi-byte rune")
	}
}

func TestTruncateToolOutputPreservesTrailers(t *testing.T) {
	dir := retainedDir(t)
	// A failing shell command with huge output: the exit-code
	// line is metadata, not content — it survives the cut,
	// after the marker.
	var b strings.Builder
	for i := 1; i <= 2500; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	full := b.String() + "(command exited with code 3)"
	got := truncateToolOutputInDir(full, dir)
	lines := strings.Split(got, "\n")
	if lines[len(lines)-1] != "(command exited with code 3)" {
		t.Errorf("last line = %q, want the exit-code line preserved", lines[len(lines)-1])
	}
	if !strings.Contains(lines[len(lines)-2], "[Output truncated:") {
		t.Errorf("second-to-last line = %q, want the marker before the trailer", lines[len(lines)-2])
	}
	// A read page's next-cursor trailer survives the same way.
	read := strings.Repeat("x\n", 2500) + "[Output truncated. Continue reading with offset: 2001]"
	got = truncateToolOutputInDir(read, dir)
	if !strings.HasSuffix(got, "[Output truncated. Continue reading with offset: 2001]") {
		t.Errorf("read output lost its next-cursor trailer: %q", lastLineOf(got))
	}
}

func TestTruncateToolOutputSaveFailure(t *testing.T) {
	// The retained dir is a file, not a directory: the save
	// fails, the marker says so, and the preview is still
	// returned — a retention failure never fails the tool call.
	bad := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(bad, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	full := strings.Repeat("line\n", 2500)
	got := truncateToolOutputInDir(full, bad)
	if !strings.Contains(got, "full output could not be saved:") {
		t.Errorf("marker = %q, want the save failure reported", lastLineOf(got))
	}
	if !strings.HasPrefix(got, "line\nline\n") {
		t.Error("truncated preview missing despite the save failure")
	}
}

func lastLineOf(s string) string {
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}

func retainedPathOf(t *testing.T, truncated string) string {
	t.Helper()
	marker := lastLineOf(truncated)
	const prefix = "[Output truncated: showing "
	i := strings.Index(marker, "; full output saved to ")
	if i < 0 || !strings.HasPrefix(marker, prefix) {
		t.Fatalf("no retained path in marker %q", marker)
	}
	return strings.TrimSuffix(marker[i+len("; full output saved to "):], "]")
}

// --- retention / cleanup ---------------------------------------------------

func TestRetainedCleanup7Days(t *testing.T) {
	dir := retainedDir(t)
	old := filepath.Join(dir, "tool_0123456789ab")
	recent := filepath.Join(dir, "tool_abcdef012345")
	other := filepath.Join(dir, "keep-me.txt")
	for _, p := range []string{old, recent, other} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	eightDaysAgo := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(old, eightDaysAgo, eightDaysAgo); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(other, eightDaysAgo, eightDaysAgo); err != nil {
		t.Fatal(err)
	}
	// Saving a new output triggers the cleanup sweep.
	if _, err := saveRetainedToolOutput("new", dir); err != nil {
		t.Fatalf("save = %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("8-day-old retained file was not cleaned up")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("recent retained file was removed: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("non-retained file was removed by cleanup: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 3 { // recent + the newly saved file + the unrelated file
		t.Errorf("retained dir has %d files, want 3", len(entries))
	}
}

// --- read: next cursor, binary, 1-based offset -----------------------------

func TestReadNextCursor(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	if err := os.WriteFile(filepath.Join(dir, "ten.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	read := func(args string) string {
		t.Helper()
		out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: args}})
		if err != nil {
			t.Fatalf("read %s = %v", args, err)
		}
		return out.Text
	}
	got := read(`{"path":"ten.txt","offset":1,"limit":3}`)
	if got != "1: line 1\n2: line 2\n3: line 3\n[Output truncated. Continue reading with offset: 4]" {
		t.Errorf("page 1 = %q, want lines 1-3 with the next cursor at 4", got)
	}
	got = read(`{"path":"ten.txt","offset":4,"limit":3}`)
	if got != "4: line 4\n5: line 5\n6: line 6\n[Output truncated. Continue reading with offset: 7]" {
		t.Errorf("page 2 = %q, want lines 4-6 with the next cursor at 7", got)
	}
	// The last page carries no trailer.
	got = read(`{"path":"ten.txt","offset":7,"limit":3}`)
	if got != "7: line 7\n8: line 8\n9: line 9\n[Output truncated. Continue reading with offset: 10]" {
		t.Errorf("page 3 = %q, want lines 7-9 with the next cursor at 10", got)
	}
	got = read(`{"path":"ten.txt","offset":10}`)
	if got != "10: line 10" {
		t.Errorf("last line = %q, want line 10 with no trailer", got)
	}
	// A whole-file read that fits on one page has no trailer.
	got = read(`{"path":"ten.txt"}`)
	if strings.Contains(got, "Continue reading") || !strings.HasPrefix(got, "1: line 1") || !strings.HasSuffix(got, "10: line 10") {
		t.Errorf("whole read = %q, want all 10 lines with no trailer", got)
	}
}

func TestReadOffsetOneBased(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	read := func(args string) string {
		t.Helper()
		out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: args}})
		if err != nil {
			t.Fatalf("read %s = %v", args, err)
		}
		return out.Text
	}
	// offset 1 is the first line (opencode); 0 means the same.
	// limit 1 leaves more to read, so the page ends with the
	// next cursor.
	if got := read(`{"path":"a.txt","offset":1,"limit":1}`); got != "1: one\n[Output truncated. Continue reading with offset: 2]" {
		t.Errorf("offset 1 = %q, want 1: one plus the next cursor", got)
	}
	if got := read(`{"path":"a.txt","offset":0,"limit":1}`); got != "1: one\n[Output truncated. Continue reading with offset: 2]" {
		t.Errorf("offset 0 = %q, want 1: one plus the next cursor", got)
	}
	if got := read(`{"path":"a.txt","offset":3,"limit":1}`); got != "3: three" {
		t.Errorf("offset 3 = %q, want 3: three", got)
	}
	// Limit is capped at 2000 lines per page, like opencode.
	if got := read(`{"path":"a.txt","offset":1,"limit":99999}`); got != "1: one\n2: two\n3: three" {
		t.Errorf("huge limit = %q, want the whole file", got)
	}
}

func TestReadBinaryFile(t *testing.T) {
	dir := t.TempDir()
	// A PNG header plus a NUL byte: binary, not text.
	data := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01, 0x02}
	if err := os.WriteFile(filepath.Join(dir, "pic.png"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	// A text file with one NUL buried in it is binary too.
	if err := os.WriteFile(filepath.Join(dir, "mixed.txt"), []byte("hello\x00world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	for _, name := range []string{"pic.png", "mixed.txt"} {
		_, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: fmt.Sprintf(`{"path":%q}`, name)}})
		if err == nil || !strings.Contains(err.Error(), "Cannot read binary file: "+name) {
			t.Errorf("read %s = %v, want the binary-file error", name, err)
		}
	}
}

func TestReadDirectoryNext(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	read := func(args string) string {
		t.Helper()
		out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "read", Arguments: args}})
		if err != nil {
			t.Fatalf("read %s = %v", args, err)
		}
		return out.Text
	}
	got := read(`{"path":".","offset":1,"limit":2}`)
	if got != "file\ta.txt\nfile\tb.txt\n[Output truncated. Continue reading with offset: 3]" {
		t.Errorf("dir page 1 = %q, want 2 entries with the next cursor at 3", got)
	}
	got = read(`{"path":".","offset":3,"limit":2}`)
	if got != "file\tc.txt\nfile\td.txt\n[Output truncated. Continue reading with offset: 5]" {
		t.Errorf("dir page 2 = %q, want 2 entries with the next cursor at 5", got)
	}
	got = read(`{"path":".","offset":5}`)
	if got != "file\te.txt" {
		t.Errorf("dir last page = %q, want the last entry with no trailer", got)
	}
}

// --- Execute truncates every tool ------------------------------------------

func TestExecuteTruncatesShellOutput(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"seq 1 5000"}`}})
	if err != nil {
		t.Fatalf("seq = %v", err)
	}
	lines := strings.Split(out.Text, "\n")
	if len(lines) != toolOutputMaxLines+1 {
		t.Fatalf("seq result has %d lines, want 2000 + marker", len(lines))
	}
	if lines[toolOutputMaxLines-1] != "2000" {
		t.Errorf("last kept line = %q, want 2000", lines[toolOutputMaxLines-1])
	}
	if !strings.Contains(lines[toolOutputMaxLines], "full output saved to "+retainedDirOverride) {
		t.Errorf("marker = %q, want the retained path under the test dir", lines[toolOutputMaxLines])
	}
	saved, err := os.ReadFile(retainedPathOf(t, out.Text))
	if err != nil {
		t.Fatal(err)
	}
	// The retained file holds everything the shell returned:
	// opencode's shell caps its own output at the same limits
	// (shell.ts: max_lines/max_bytes from ToolOutput), so the
	// retained text is the shell-capped output, note included.
	if !strings.HasPrefix(string(saved), "1\n2\n") || !strings.Contains(string(saved), "2000") ||
		!strings.Contains(string(saved), "... (output truncated: showing the first 2000 lines / 51200 bytes)") {
		t.Errorf("retained shell output is %d bytes, want the shell-capped seq 1-2000 plus its note", len(saved))
	}
}

func TestExecuteTruncatesFailingShellKeepsExitCode(t *testing.T) {
	dir := t.TempDir()
	ex := newRealToolExecutor(dir, autoAcceptPermission)
	out, err := ex.Execute(context.Background(), openai.ToolCall{Function: openai.FunctionCall{Name: "shell", Arguments: `{"command":"seq 1 5000; false"}`}})
	if err != nil {
		t.Fatalf("seq+false = %v", err)
	}
	if !strings.HasSuffix(out.Text, "(command exited with code 1)") {
		t.Errorf("result ends with %q, want the exit-code line preserved", lastLineOf(out.Text))
	}
	if !strings.Contains(out.Text, "[Output truncated:") {
		t.Error("result has no truncation marker for the 5000-line output")
	}
}
