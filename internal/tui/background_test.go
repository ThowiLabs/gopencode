package tui

// Tests for shell backgrounding on timeout (wave 5, piece 3):
// opencode's shell moves a command that outlives its timeout to
// the background instead of killing it — the shell survives, the
// turn continues with the background notice, and the output
// arrives when the command finishes.

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func shellCall(command string) openai.ToolCall {
	return openai.ToolCall{
		ID:   "call_shell_1",
		Function: openai.FunctionCall{
			Name:      "shell",
			Arguments: `{"command":` + strconv.Quote(command) + `}`,
		},
	}
}

// TestShellTimeoutBackgroundsInsteadOfKilling: a command that
// outlives its timeout returns the background notice (not an
// error), the next command still runs (the shell was not
// destroyed — a fresh one serves it), and the backgrounded
// command's output arrives when it finishes.
func TestShellTimeoutBackgroundsInsteadOfKilling(t *testing.T) {
	workdir := t.TempDir()
	exec := newRealToolExecutor(workdir, nil)
	exec.timeout = 100 * time.Millisecond
	ctx := context.Background()

	result, err := exec.Execute(ctx, shellCall("sleep 2; echo finished-after-timeout"))
	if err != nil {
		t.Fatalf("timed-out shell errored: %v (want the background notice, not an error)", err)
	}
	if !strings.Contains(result.Text, "moved to the background") || !strings.Contains(result.Text, "shell-1") {
		t.Fatalf("tool result = %q, want the background notice with the shell id", result.Text)
	}
	if !strings.Contains(result.Text, "DO NOT poll") {
		t.Errorf("tool result has no no-poll instruction:\n%s", result.Text)
	}

	// The turn continues: the next command runs at once, while
	// the first is still sleeping in its own shell.
	second, err := exec.Execute(ctx, shellCall("echo second-command"))
	if err != nil {
		t.Fatalf("second shell command errored: %v", err)
	}
	if strings.TrimSpace(second.Text) != "second-command" {
		t.Fatalf("second shell result = %q, want \"second-command\"", second.Text)
	}

	// The backgrounded command finishes on its own (~2 s) with
	// its output and exit code.
	jobs := exec.backgroundRegistry().list("")
	if len(jobs) != 1 {
		t.Fatalf("registry has %d jobs, want 1", len(jobs))
	}
	job := jobs[0]
	deadline := time.Now().Add(10 * time.Second)
	for !job.isDone() {
		if time.Now().After(deadline) {
			t.Fatal("background job did not finish within 10s")
		}
		time.Sleep(50 * time.Millisecond)
	}
	out, code, jerr := job.result()
	if jerr != nil {
		t.Fatalf("background job error = %v", jerr)
	}
	if code != 0 {
		t.Errorf("background job exit code = %d, want 0", code)
	}
	if !strings.Contains(out, "finished-after-timeout") {
		t.Errorf("background job output = %q, want the command's echo", out)
	}
}

// TestShellExplicitBackground: background=true returns the notice
// at once without waiting, and the job completes with its output.
func TestShellExplicitBackground(t *testing.T) {
	workdir := t.TempDir()
	exec := newRealToolExecutor(workdir, nil)
	start := time.Now()
	result, err := exec.Execute(context.Background(), openai.ToolCall{
		ID: "call_shell_1",
		Function: openai.FunctionCall{
			Name:      "shell",
			Arguments: `{"command":"sleep 1; echo bg-done","background":true}`,
		},
	})
	if err != nil {
		t.Fatalf("background shell errored: %v", err)
	}
	if took := time.Since(start); took > 900*time.Millisecond {
		t.Errorf("background call took %v, want it to return at once", took)
	}
	if !strings.Contains(result.Text, "moved to the background") || !strings.Contains(result.Text, "shell-1") {
		t.Fatalf("tool result = %q, want the background notice", result.Text)
	}
	jobs := exec.backgroundRegistry().list("")
	if len(jobs) != 1 {
		t.Fatalf("registry has %d jobs, want 1", len(jobs))
	}
	deadline := time.Now().Add(10 * time.Second)
	for !jobs[0].isDone() {
		if time.Now().After(deadline) {
			t.Fatal("background job did not finish within 10s")
		}
		time.Sleep(50 * time.Millisecond)
	}
	out, _, _ := jobs[0].result()
	if !strings.Contains(out, "bg-done") {
		t.Errorf("background job output = %q, want \"bg-done\"", out)
	}
}

// TestBackgroundWatcherDeliversCompletion: the watcher command
// returns the finished job, and Update appends the completion
// notice (with the output) to the session transcript and re-arms.
func TestBackgroundWatcherDeliversCompletion(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New(t.TempDir())
	reg := m.bgJobs
	if reg == nil {
		t.Fatal("Model has no background registry")
	}
	job := reg.add("sleep 1; echo hi", m.cur().id)
	job.mu.Lock()
	job.output = []string{"hi"}
	job.done = true
	job.exitCode = 0
	job.mu.Unlock()
	cmd := backgroundWatcherCmd(reg)
	reg.complete(job)
	msg := cmd()
	done, ok := msg.(backgroundDoneMsg)
	if !ok || done.job != job {
		t.Fatalf("watcher returned %T, want backgroundDoneMsg for the job", msg)
	}
	updated, next := m.Update(msg)
	mm := updated.(Model)
	_ = next
	view := stripANSI(render120x32(t, mm))
	if !strings.Contains(view, "Background shell shell-1 finished (exit 0)") {
		t.Errorf("transcript has no completion notice:\n%s", view)
	}
	if !strings.Contains(view, "hi") {
		t.Errorf("transcript has no background output:\n%s", view)
	}
}

// TestBackgroundRenameSession: the session id migration at the
// first save (persistSession) moves the jobs to the new id, so
// /background keeps listing them.
func TestBackgroundRenameSession(t *testing.T) {
	reg := newBackgroundRegistry()
	reg.add("sleep 1", "s1")
	reg.renameSession("s1", "ses_abc")
	if got := reg.list("ses_abc"); len(got) != 1 {
		t.Fatalf("list(new id) = %d jobs, want 1", len(got))
	}
	if got := reg.list("s1"); len(got) != 0 {
		t.Fatalf("list(old id) = %d jobs, want 0", len(got))
	}
}

// TestBackgroundListText: /background's listing shows the job,
// its status and its output, and says so when there is nothing.
func TestBackgroundListText(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New(t.TempDir())
	if got := m.backgroundListText(); got != "No background shell commands." {
		t.Errorf("empty list = %q", got)
	}
	job := m.bgJobs.add("echo hello", m.cur().id)
	job.mu.Lock()
	job.output = []string{"hello"}
	job.done = true
	job.exitCode = 0
	job.mu.Unlock()
	got := m.backgroundListText()
	for _, want := range []string{"shell-1", "done (exit 0)", "echo hello", "hello"} {
		if !strings.Contains(got, want) {
			t.Errorf("list = %q, want it to contain %q", got, want)
		}
	}
}
