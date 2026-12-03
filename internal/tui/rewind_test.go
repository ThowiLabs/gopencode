package tui

// Tests for /rewind (rewind.go): copy-on-write snapshots per
// turn, checkpoint finalize/prune, restore plans (including
// conflicts), and the TUI glue (dialog → action menu → confirm
// → restore/truncate/summarize), plus Esc Esc.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// rewindTestWork returns a workdir with the config dir pointed
// at a temp dir, so rewind snapshots land in a temp dir, never
// in the real config.
func rewindTestWork(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return t.TempDir()
}

func rewindWriteFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func rewindReadFile(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func TestRewindSnapshotRestoreRoundTrip(t *testing.T) {
	work := rewindTestWork(t)
	edited := rewindWriteFile(t, work, "notes.txt", "Line 1\nLine 2: original\nLine 3\n")
	doomed := rewindWriteFile(t, work, "doomed.txt", "doomed\n")
	created := filepath.Join(work, "newfile.txt")

	tr := newRewindTurn("ses_test", work, "edit the files", 1)
	tr.snapshot(edited)
	tr.snapshot(doomed)
	tr.snapshot(created) // does not exist yet: the turn will create it
	// The turn changes all three.
	if err := os.WriteFile(edited, []byte("Line 1\nLine 2: CHANGED\nLine 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(created, []byte("created by the agent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(doomed); err != nil {
		t.Fatal(err)
	}
	ckpt := tr.finalize()
	if ckpt == nil {
		t.Fatal("finalize = nil, want a checkpoint for a turn that changed 3 files")
	}
	if len(ckpt.Files) != 3 {
		t.Fatalf("checkpoint files = %d, want 3", len(ckpt.Files))
	}
	if ckpt.UserText != "edit the files" || ckpt.Keep != 1 {
		t.Fatalf("checkpoint = %+v, want userText %q keep 1", ckpt, "edit the files")
	}
	done, skipped, err := applyRewind(ckpt, work)
	if err != nil {
		t.Fatalf("applyRewind error: %v", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped = %v, want none", skipped)
	}
	if len(done) != 3 {
		t.Fatalf("done = %v, want 3 files", done)
	}
	if got := rewindReadFile(t, work, "notes.txt"); got != "Line 1\nLine 2: original\nLine 3\n" {
		t.Fatalf("notes.txt after rewind = %q", got)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("newfile.txt still exists after rewind (err=%v)", err)
	}
	if got := rewindReadFile(t, work, "doomed.txt"); got != "doomed\n" {
		t.Fatalf("doomed.txt after rewind = %q", got)
	}
	// The checkpoint survives the rewind itself (it is only
	// hidden by the dialog once its index is past the transcript).
	if _, err := loadRewindCheckpoint("ses_test", ckpt.ID); err != nil {
		t.Fatalf("checkpoint gone after rewind: %v", err)
	}
}

func TestRewindFinalizeDropsUnchanged(t *testing.T) {
	work := rewindTestWork(t)
	p := rewindWriteFile(t, work, "notes.txt", "unchanged\n")
	tr := newRewindTurn("ses_test", work, "read only", 1)
	tr.snapshot(p)
	// The turn never changed it (denied, failed or no-op call).
	if ckpt := tr.finalize(); ckpt != nil {
		t.Fatalf("finalize = %+v, want nil for a turn that changed nothing", ckpt)
	}
	if list := listRewindCheckpoints("ses_test"); len(list) != 0 {
		t.Fatalf("list = %d checkpoints, want 0", len(list))
	}
}

func TestRewindUncoveredFiles(t *testing.T) {
	work := rewindTestWork(t)
	outside := rewindWriteFile(t, t.TempDir(), "outside.txt", "outside\n")
	bin := rewindWriteFile(t, work, "bin.dat", "a\x00b\x00c")
	big := rewindWriteFile(t, work, "big.txt", strings.Repeat("x", rewindMaxFileBytes+1))

	tr := newRewindTurn("ses_test", work, "touch everything", 1)
	tr.snapshot(outside)
	tr.snapshot(bin)
	tr.snapshot(big)
	// The turn "changes" them (only the covered ones could be
	// restored; here none are).
	if err := os.WriteFile(bin, []byte("changed\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	ckpt := tr.finalize()
	if ckpt == nil {
		t.Fatal("finalize = nil, want a checkpoint listing the uncovered files")
	}
	plan := planRewind(ckpt, work)
	if len(plan.Actions) != 0 {
		t.Fatalf("actions = %v, want none (nothing covered)", plan.Actions)
	}
	if len(plan.Uncovered) != 3 {
		t.Fatalf("uncovered = %d, want 3", len(plan.Uncovered))
	}
	want := map[string]string{
		filepath.ToSlash(outside): "outside workdir",
		"bin.dat":                 "binary",
		"big.txt":                 "too large",
	}
	for _, f := range plan.Uncovered {
		if want[f.Rel] != f.SkipReason {
			t.Errorf("uncovered %q reason = %q, want %q", f.Rel, f.SkipReason, want[f.Rel])
		}
	}
}

func TestRewindPruneToCap(t *testing.T) {
	work := rewindTestWork(t)
	p := rewindWriteFile(t, work, "notes.txt", "v0\n")
	for i := 0; i < rewindMaxCheckpoints+1; i++ {
		tr := newRewindTurn("ses_test", work, "turn", 1)
		tr.snapshot(p)
		if err := os.WriteFile(p, []byte("v"+string(rune('a'+i))+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if ckpt := tr.finalize(); ckpt == nil {
			t.Fatalf("turn %d: finalize = nil", i)
		}
	}
	if list := listRewindCheckpoints("ses_test"); len(list) != rewindMaxCheckpoints {
		t.Fatalf("list = %d checkpoints, want %d (cap)", len(list), rewindMaxCheckpoints)
	}
}

func TestRewindPlanConflict(t *testing.T) {
	work := rewindTestWork(t)
	p := rewindWriteFile(t, work, "notes.txt", "original\n")
	tr := newRewindTurn("ses_test", work, "edit", 1)
	tr.snapshot(p)
	if err := os.WriteFile(p, []byte("agent version\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ckpt := tr.finalize()
	if ckpt == nil {
		t.Fatal("finalize = nil")
	}
	// Something outside the agent changes the file after the turn.
	if err := os.WriteFile(p, []byte("human version\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := planRewind(ckpt, work)
	if len(plan.Actions) != 1 || !plan.Actions[0].Conflict {
		t.Fatalf("plan = %+v, want one conflicting restore", plan.Actions)
	}
	// The restore still proceeds (the user confirms knowing the
	// warning) and brings back the pre-turn content.
	if _, _, err := applyRewind(ckpt, work); err != nil {
		t.Fatalf("applyRewind error: %v", err)
	}
	if got := rewindReadFile(t, work, "notes.txt"); got != "original\n" {
		t.Fatalf("notes.txt after rewind = %q, want original", got)
	}
}

func TestRewindListNewestFirstAndLoad(t *testing.T) {
	work := rewindTestWork(t)
	p := rewindWriteFile(t, work, "notes.txt", "v0\n")
	var ids []string
	for i := 0; i < 3; i++ {
		tr := newRewindTurn("ses_test", work, "turn", 1)
		tr.snapshot(p)
		if err := os.WriteFile(p, []byte("v"+string(rune('a'+i))+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ckpt := tr.finalize()
		if ckpt == nil {
			t.Fatalf("turn %d: finalize = nil", i)
		}
		ids = append(ids, ckpt.ID)
	}
	list := listRewindCheckpoints("ses_test")
	if len(list) != 3 {
		t.Fatalf("list = %d, want 3", len(list))
	}
	// Newest first: the last created id is first.
	if list[0].ID != ids[2] || list[2].ID != ids[0] {
		t.Fatalf("list order = %v, want newest first %v", []string{list[0].ID, list[1].ID, list[2].ID}, []string{ids[2], ids[1], ids[0]})
	}
	ckpt, err := loadRewindCheckpoint("ses_test", ids[1])
	if err != nil {
		t.Fatalf("load %s: %v", ids[1], err)
	}
	if ckpt.ID != ids[1] {
		t.Fatalf("loaded id = %q, want %q", ckpt.ID, ids[1])
	}
	if _, err := loadRewindCheckpoint("ses_test", "nope"); err == nil {
		t.Fatal("load of an unknown id succeeded, want an error")
	}
}

func TestRewindRenameSession(t *testing.T) {
	work := rewindTestWork(t)
	p := rewindWriteFile(t, work, "notes.txt", "v0\n")
	tr := newRewindTurn("s1", work, "edit", 1)
	tr.snapshot(p)
	if err := os.WriteFile(p, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ckpt := tr.finalize()
	if ckpt == nil {
		t.Fatal("finalize = nil")
	}
	// The id migration (persist.go): the directory moves and the
	// checkpoint is loadable under the new id.
	renameRewindSession("s1", "ses_new")
	if list := listRewindCheckpoints("s1"); len(list) != 0 {
		t.Fatalf("old id still lists %d checkpoints", len(list))
	}
	if _, err := loadRewindCheckpoint("ses_new", ckpt.ID); err != nil {
		t.Fatalf("checkpoint not loadable under the new id: %v", err)
	}
}

func TestRewindKeepIndex(t *testing.T) {
	s := &Session{messages: []Message{
		{Role: "user", Body: "a"},
		{Role: "assistant", Body: "b"},
		{Role: "user", Body: "c"},
		{Role: "assistant", Body: "d"},
	}}
	// The transcript still lines up with the stored index.
	if got := rewindKeepIndex(s, &rewindCheckpoint{Keep: 1, UserText: "a"}); got != 1 {
		t.Fatalf("keep = %d, want 1 (index match)", got)
	}
	// The transcript shifted (compaction dropped the first two
	// messages): the user message is found by text.
	shifted := &Session{messages: []Message{
		{Role: "user", Body: "c"},
		{Role: "assistant", Body: "d"},
	}}
	if got := rewindKeepIndex(shifted, &rewindCheckpoint{Keep: 3, UserText: "c"}); got != 1 {
		t.Fatalf("keep = %d, want 1 (text fallback)", got)
	}
	// Nothing matches: the stored index clamps to the transcript.
	if got := rewindKeepIndex(s, &rewindCheckpoint{Keep: 99, UserText: "zzz"}); got != 4 {
		t.Fatalf("keep = %d, want 4 (clamped)", got)
	}
}

func TestRewindExecutorHooks(t *testing.T) {
	work := rewindTestWork(t)
	rewindWriteFile(t, work, "notes.txt", "Line 1\nLine 2: original\n")
	// The sample patch updates src/app.py and deletes
	// obsolete.txt: they must exist for the handler to succeed.
	writeToolTestFile(t, work, "src/app.py", "def greet():\n    print(\"Hi\")\n")
	writeToolTestFile(t, work, "obsolete.txt", "old\n")
	ex := newRealToolExecutor(work, autoAcceptPermission)
	tr := newRewindTurn("ses_test", work, "edit the file", 1)
	ex.rewind = tr
	ctx := context.Background()

	// write snapshots the file before overwriting it.
	args, _ := json.Marshal(map[string]string{"path": "notes.txt", "content": "replaced\n"})
	if _, err := ex.Execute(ctx, fileToolCall("write", string(args))); err != nil {
		t.Fatalf("write: %v", err)
	}
	// edit snapshots too (the file it edits is the one just written).
	args, _ = json.Marshal(map[string]string{"path": "notes.txt", "oldString": "replaced", "newString": "edited"})
	if _, err := ex.Execute(ctx, fileToolCall("edit", string(args))); err != nil {
		t.Fatalf("edit: %v", err)
	}
	// apply_patch snapshots every hunk path and move target.
	patchArgs, _ := json.Marshal(map[string]string{"patchText": samplePatch})
	if _, err := ex.Execute(ctx, fileToolCall("apply_patch", string(patchArgs))); err != nil {
		t.Fatalf("apply_patch: %v", err)
	}
	// read never snapshots.
	args, _ = json.Marshal(map[string]string{"path": "notes.txt"})
	if _, err := ex.Execute(ctx, fileToolCall("read", string(args))); err != nil {
		t.Fatalf("read: %v", err)
	}
	// shell never snapshots — it only notes that it ran.
	args, _ = json.Marshal(map[string]string{"command": "echo hi"})
	if _, err := ex.Execute(ctx, fileToolCall("shell", string(args))); err != nil {
		t.Fatalf("shell: %v", err)
	}
	if !tr.shellUsed {
		t.Fatal("shellUsed = false after a shell call")
	}
	ckpt := tr.finalize()
	if ckpt == nil {
		t.Fatal("finalize = nil, want a checkpoint")
	}
	if !ckpt.ShellUsed {
		t.Fatal("checkpoint ShellUsed = false after a shell call")
	}
	covered := map[string]bool{}
	for _, f := range ckpt.Files {
		if f.Covered {
			covered[f.Rel] = true
		}
	}
	for _, want := range []string{"notes.txt", "hello.txt", "src/app.py", "src/main.py", "obsolete.txt"} {
		if !covered[want] {
			t.Errorf("checkpoint does not cover %q (covered=%v)", want, covered)
		}
	}
}

func TestRewindExecutorShellOnlyNote(t *testing.T) {
	work := rewindTestWork(t)
	ex := newRealToolExecutor(work, autoAcceptPermission)
	tr := newRewindTurn("ses_test", work, "run a command", 1)
	ex.rewind = tr
	args, _ := json.Marshal(map[string]string{"command": "echo hi"})
	if _, err := ex.Execute(context.Background(), fileToolCall("shell", string(args))); err != nil {
		t.Fatalf("shell: %v", err)
	}
	// A shell-only turn leaves no checkpoint (nothing was
	// snapshotted); the shell note dies with the tracker.
	if ckpt := tr.finalize(); ckpt != nil {
		t.Fatalf("finalize = %+v, want nil for a shell-only turn", ckpt)
	}
}

// rewindDialogModel builds a model with a finished turn whose
// files changed, and the checkpoint it left behind.
func rewindDialogModel(t *testing.T) (Model, *rewindCheckpoint, string) {
	t.Helper()
	withTerminal(t, "xterm-256color", "", "")
	work := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New(work)
	m.append(Message{Role: "user", Body: "edit notes.txt"})
	m.append(Message{Role: "assistant", Body: "done"})
	m.append(Message{Role: "user", Body: "second question"})
	m.append(Message{Role: "assistant", Body: "sure"})
	s := m.cur()
	edited := rewindWriteFile(t, work, "notes.txt", "Line 1\nLine 2: original\nLine 3\n")
	doomed := rewindWriteFile(t, work, "doomed.txt", "doomed\n")
	created := filepath.Join(work, "newfile.txt")
	tr := newRewindTurn(s.id, work, "edit notes.txt", 1)
	tr.snapshot(edited)
	tr.snapshot(doomed)
	tr.snapshot(created)
	if err := os.WriteFile(edited, []byte("Line 1\nLine 2: CHANGED\nLine 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(created, []byte("created by the agent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(doomed); err != nil {
		t.Fatal(err)
	}
	ckpt := tr.finalize()
	if ckpt == nil {
		t.Fatal("finalize = nil")
	}
	return m, ckpt, work
}

func TestRewindDialogConfirmFlow(t *testing.T) {
	m, ckpt, work := rewindDialogModel(t)
	m.openRewindDialog()
	if m.dialog.kind != dialogRewind {
		t.Fatalf("dialog = %v, want dialogRewind", m.dialog.kind)
	}
	if len(m.rewindList) != 1 {
		t.Fatalf("rewindList = %d, want 1", len(m.rewindList))
	}
	// Enter on the checkpoint opens the action menu, not the
	// confirmation directly.
	m.runAction("rewind:" + ckpt.ID)
	if m.dialog.kind != dialogRewindActions {
		t.Fatalf("dialog = %v, want dialogRewindActions", m.dialog.kind)
	}
	m.runAction("rewind-act:both:" + ckpt.ID)
	if m.dialog.kind != dialogRewindConfirm {
		t.Fatalf("dialog = %v, want dialogRewindConfirm", m.dialog.kind)
	}
	if m.rewindPlan == nil || len(m.rewindPlan.Actions) != 3 {
		t.Fatalf("plan = %+v, want 3 actions", m.rewindPlan)
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after confirm, want closed", m.dialog.kind)
	}
	// Files restored on disk.
	if got := rewindReadFile(t, work, "notes.txt"); got != "Line 1\nLine 2: original\nLine 3\n" {
		t.Fatalf("notes.txt after rewind = %q", got)
	}
	if _, err := os.Stat(filepath.Join(work, "newfile.txt")); !os.IsNotExist(err) {
		t.Fatal("newfile.txt still exists after rewind")
	}
	if got := rewindReadFile(t, work, "doomed.txt"); got != "doomed\n" {
		t.Fatalf("doomed.txt after rewind = %q", got)
	}
	// Transcript truncated to just after the checkpoint's user
	// message, plus the system trace of the rewind itself.
	msgs := m.cur().messages
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2 (user + rewind trace)", len(msgs))
	}
	if msgs[0].Role != "user" || msgs[0].Body != "edit notes.txt" {
		t.Fatalf("messages[0] = %+v, want the checkpoint's user message", msgs[0])
	}
	if msgs[1].Role != "system" || !strings.Contains(msgs[1].Body, "Rewound to") {
		t.Fatalf("messages[1] = %+v, want a system rewind trace", msgs[1])
	}
}

func TestRewindConfirmEscCancels(t *testing.T) {
	m, ckpt, work := rewindDialogModel(t)
	m.openRewindDialog()
	m.runAction("rewind:" + ckpt.ID)
	m.runAction("rewind-act:both:" + ckpt.ID)
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after esc, want closed", m.dialog.kind)
	}
	// Nothing touched: the files keep the agent's version and
	// the transcript is intact.
	if got := rewindReadFile(t, work, "notes.txt"); got != "Line 1\nLine 2: CHANGED\nLine 3\n" {
		t.Fatalf("notes.txt after esc = %q, want the agent version", got)
	}
	if _, err := os.Stat(filepath.Join(work, "newfile.txt")); err != nil {
		t.Fatalf("newfile.txt missing after esc: %v", err)
	}
	if len(m.cur().messages) != 4 {
		t.Fatalf("messages = %d after esc, want 4 (untouched)", len(m.cur().messages))
	}
}

func TestRewindDialogRefusedWhileRunning(t *testing.T) {
	m, _, _ := rewindDialogModel(t)
	m.cur().running = true
	m.openRewindDialog()
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v while running, want none", m.dialog.kind)
	}
	if got := lastSystemMessage(m); !strings.Contains(got, "Can't rewind") {
		t.Fatalf("system message = %q, want the running-turn refusal", got)
	}
}

func TestRewindDialogEmpty(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := New(t.TempDir())
	m.append(Message{Role: "user", Body: "hello"})
	m.openRewindDialog()
	if m.dialog.kind != dialogRewind {
		t.Fatalf("dialog = %v, want dialogRewind", m.dialog.kind)
	}
	if len(m.rewindList) != 0 {
		t.Fatalf("rewindList = %d, want 0", len(m.rewindList))
	}
}

// --- compaction ------------------------------------------------------------

// rewindCompactedModel builds on rewindDialogModel: a second
// checkpoint (Keep 7, "fourth question") on a longer transcript,
// then a compacted transcript — the compaction checkpoint plus
// the last two messages — as if compaction had summarized the
// first six messages away.
func rewindCompactedModel(t *testing.T) (Model, *rewindCheckpoint, *rewindCheckpoint, string) {
	t.Helper()
	m, ckpt1, work := rewindDialogModel(t)
	s := m.cur()
	m.append(Message{Role: "user", Body: "third question"})
	m.append(Message{Role: "assistant", Body: "done 3"})
	m.append(Message{Role: "user", Body: "fourth question"})
	m.append(Message{Role: "assistant", Body: "done 4"})
	p := rewindWriteFile(t, work, "other.txt", "other v0\n")
	tr := newRewindTurn(s.id, work, "fourth question", 7)
	tr.snapshot(p)
	if err := os.WriteFile(p, []byte("other v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ckpt2 := tr.finalize()
	if ckpt2 == nil {
		t.Fatal("finalize = nil for the second checkpoint")
	}
	// Simulate compaction: the first six messages are summarized
	// into a checkpoint; only the last two survive verbatim.
	s.messages = []Message{
		{Role: "compaction", Title: "Compaction", Body: "Context compacted — summarized 6 messages into a checkpoint."},
		{Role: "user", Body: "fourth question"},
		{Role: "assistant", Body: "done 4"},
	}
	return m, ckpt1, ckpt2, work
}

// TestRewindDialogListsCheckpointsAfterCompaction: after
// compaction the stored message indices no longer line up with
// the transcript, but the checkpoints are still on disk and
// their files are still restorable — the dialog must list them
// instead of saying there are none.
func TestRewindDialogListsCheckpointsAfterCompaction(t *testing.T) {
	m, ckpt1, ckpt2, _ := rewindCompactedModel(t)
	m.openRewindDialog()
	if m.dialog.kind != dialogRewind {
		t.Fatalf("dialog = %v, want dialogRewind", m.dialog.kind)
	}
	if len(m.rewindList) != 2 {
		t.Fatalf("rewindList = %d, want 2 (both checkpoints survive compaction in the dialog)", len(m.rewindList))
	}
	if m.rewindList[0].ID != ckpt2.ID || m.rewindList[1].ID != ckpt1.ID {
		t.Fatalf("rewindList order = %v, want newest first", m.rewindList)
	}
}

// TestRewindAfterCompactionRestoresFiles: rewinding to a
// pre-compaction checkpoint restores the files; the transcript
// keeps the compaction checkpoint (the summary stands in for
// the dropped prefix) plus the rewind trace.
func TestRewindAfterCompactionRestoresFiles(t *testing.T) {
	m, ckpt1, _, work := rewindCompactedModel(t)
	m.openRewindDialog()
	m.runAction("rewind:" + ckpt1.ID)
	m.runAction("rewind-act:both:" + ckpt1.ID)
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if got := rewindReadFile(t, work, "notes.txt"); got != "Line 1\nLine 2: original\nLine 3\n" {
		t.Fatalf("notes.txt after rewind = %q, want the pre-turn content", got)
	}
	if _, err := os.Stat(filepath.Join(work, "newfile.txt")); !os.IsNotExist(err) {
		t.Fatal("newfile.txt still exists after rewind")
	}
	if got := rewindReadFile(t, work, "doomed.txt"); got != "doomed\n" {
		t.Fatalf("doomed.txt after rewind = %q", got)
	}
	msgs := m.cur().messages
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2 (compaction checkpoint + rewind trace)", len(msgs))
	}
	if msgs[0].Role != "compaction" {
		t.Fatalf("messages[0] = %+v, want the compaction checkpoint", msgs[0])
	}
	if msgs[1].Role != "system" || !strings.Contains(msgs[1].Body, "Rewound to") {
		t.Fatalf("messages[1] = %+v, want a system rewind trace", msgs[1])
	}
}

// TestRewindDialogEmptyHonestWhenCheckpointsHidden: with no
// compaction, a checkpoint whose index no longer exists in the
// transcript stays hidden (it belongs to a turn already rewound
// past) — but it still exists on disk, so the dialog must say
// that instead of "No checkpoints yet". Here /clear emptied
// the transcript while the checkpoint survived on disk.
func TestRewindDialogEmptyHonestWhenCheckpointsHidden(t *testing.T) {
	m, _, _ := rewindDialogModel(t)
	m.cur().messages = nil
	m.openRewindDialog()
	if len(m.rewindList) != 0 {
		t.Fatalf("rewindList = %d, want 0 (all hidden)", len(m.rewindList))
	}
	d := m.currentDialog()
	if d == nil {
		t.Fatal("currentDialog = nil, want the rewind dialog")
	}
	if !strings.Contains(d.empty, "already rewound") {
		t.Fatalf("dialog empty = %q, want it to say the saved checkpoints are from turns already rewound", d.empty)
	}
}

// --- action menu (Claude Code parity) --------------------------------------

// rewindSecondCheckpoint adds a second checkpoint to the
// rewindDialogModel fixture: the turn that started at the second
// user message ("second question", Keep 3) changed other.txt.
func rewindSecondCheckpoint(t *testing.T, m Model, work string) *rewindCheckpoint {
	t.Helper()
	s := m.cur()
	p := rewindWriteFile(t, work, "other.txt", "other v0\n")
	tr := newRewindTurn(s.id, work, "second question", 3)
	tr.snapshot(p)
	if err := os.WriteFile(p, []byte("other v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ckpt := tr.finalize()
	if ckpt == nil {
		t.Fatal("finalize = nil for the second checkpoint")
	}
	return ckpt
}

func TestRewindActionMenuRows(t *testing.T) {
	m, ckpt, _ := rewindDialogModel(t)
	// A checkpoint with covered files shows all six actions,
	// in Claude Code's order.
	rows := rewindActionRows(*ckpt)
	want := []string{
		"Restore code and conversation",
		"Restore conversation only",
		"Restore code only",
		"Summarize from here",
		"Summarize up to here",
		"Never mind",
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d: %v", len(rows), len(want), rows)
	}
	for i, w := range want {
		if rows[i].label != w {
			t.Errorf("rows[%d] = %q, want %q", i, rows[i].label, w)
		}
	}
	// The dialog renders the same rows (the menu opens from the
	// checkpoint list).
	m.openRewindDialog()
	m.runAction("rewind:" + ckpt.ID)
	if m.dialog.kind != dialogRewindActions {
		t.Fatalf("dialog = %v, want dialogRewindActions", m.dialog.kind)
	}
	if got := m.dialogRows(); len(got) != len(want) {
		t.Fatalf("dialog rows = %d, want %d", len(got), len(want))
	}

	// A checkpoint with no covered files (only uncovered ones)
	// hides both code restores: only the conversation and
	// summary actions show.
	work := rewindTestWork(t)
	big := rewindWriteFile(t, work, "big.txt", strings.Repeat("x", rewindMaxFileBytes+1))
	tr := newRewindTurn("ses_test", work, "touch a big file", 1)
	tr.snapshot(big)
	if err := os.WriteFile(big, []byte(strings.Repeat("y", rewindMaxFileBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := tr.finalize()
	if empty == nil {
		t.Fatal("finalize = nil, want a checkpoint listing the uncovered file")
	}
	rows = rewindActionRows(*empty)
	for _, r := range rows {
		if strings.Contains(r.label, "code") {
			t.Errorf("row %q shown for a checkpoint with no covered files", r.label)
		}
	}
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4 (conversation + 2 summaries + never mind)", len(rows))
	}
}

func TestRewindActionsEscGoesBackToList(t *testing.T) {
	m, ckpt, _ := rewindDialogModel(t)
	m.openRewindDialog()
	m.runAction("rewind:" + ckpt.ID)
	if m.dialog.kind != dialogRewindActions {
		t.Fatalf("dialog = %v, want dialogRewindActions", m.dialog.kind)
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.dialog.kind != dialogRewind {
		t.Fatalf("dialog = %v after esc in the action menu, want dialogRewind", m.dialog.kind)
	}
	if len(m.rewindList) != 1 {
		t.Fatalf("rewindList = %d after esc, want 1", len(m.rewindList))
	}
}

func TestRewindRestoreCodeOnly(t *testing.T) {
	m, ckpt, work := rewindDialogModel(t)
	m.openRewindDialog()
	m.runAction("rewind:" + ckpt.ID)
	m.runAction("rewind-act:code:" + ckpt.ID)
	if m.dialog.kind != dialogRewindConfirm {
		t.Fatalf("dialog = %v, want dialogRewindConfirm", m.dialog.kind)
	}
	if m.rewindPlan == nil || m.rewindPlan.Mode != "code" {
		t.Fatalf("plan mode = %v, want code", m.rewindPlan)
	}
	// The confirmation says the conversation stays.
	found := false
	for _, line := range rewindConfirmLines(m.rewindPlan) {
		if strings.Contains(line, "will not be truncated") {
			found = true
		}
	}
	if !found {
		t.Fatalf("confirm lines = %v, want the no-truncation note", rewindConfirmLines(m.rewindPlan))
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after confirm, want closed", m.dialog.kind)
	}
	// Files restored on disk.
	if got := rewindReadFile(t, work, "notes.txt"); got != "Line 1\nLine 2: original\nLine 3\n" {
		t.Fatalf("notes.txt after code-only restore = %q", got)
	}
	if _, err := os.Stat(filepath.Join(work, "newfile.txt")); !os.IsNotExist(err) {
		t.Fatal("newfile.txt still exists after code-only restore")
	}
	// The conversation is untouched: all 4 messages plus the
	// system trace of the restore.
	msgs := m.cur().messages
	if len(msgs) != 5 {
		t.Fatalf("messages = %d, want 5 (untouched transcript + trace)", len(msgs))
	}
	if msgs[4].Role != "system" || !strings.Contains(msgs[4].Body, "Restored code to") {
		t.Fatalf("messages[4] = %+v, want a system restore trace", msgs[4])
	}
	if msgs[0].Body != "edit notes.txt" || msgs[3].Body != "sure" {
		t.Fatalf("transcript changed by a code-only restore: %+v", msgs)
	}
}

func TestRewindRestoreConversationOnly(t *testing.T) {
	m, ckpt, work := rewindDialogModel(t)
	m.openRewindDialog()
	m.runAction("rewind:" + ckpt.ID)
	m.runAction("rewind-act:conv:" + ckpt.ID)
	if m.dialog.kind != dialogRewindConfirm {
		t.Fatalf("dialog = %v, want dialogRewindConfirm", m.dialog.kind)
	}
	if m.rewindPlan == nil || m.rewindPlan.Mode != "conv" {
		t.Fatalf("plan mode = %v, want conv", m.rewindPlan)
	}
	// The confirmation says no file is touched and how many
	// messages drop.
	lines := rewindConfirmLines(m.rewindPlan)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "No files will be touched") {
		t.Fatalf("confirm lines = %v, want the no-files note", lines)
	}
	if !strings.Contains(joined, "3 message(s) will be dropped") {
		t.Fatalf("confirm lines = %v, want the drop count", lines)
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after confirm, want closed", m.dialog.kind)
	}
	// No file on disk changed: the agent's versions stay.
	if got := rewindReadFile(t, work, "notes.txt"); got != "Line 1\nLine 2: CHANGED\nLine 3\n" {
		t.Fatalf("notes.txt after conversation-only restore = %q, want the agent version", got)
	}
	if _, err := os.Stat(filepath.Join(work, "newfile.txt")); err != nil {
		t.Fatalf("newfile.txt missing after conversation-only restore: %v", err)
	}
	// Transcript truncated to just after the checkpoint's user
	// message, plus the system trace.
	msgs := m.cur().messages
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2 (user + trace)", len(msgs))
	}
	if msgs[0].Role != "user" || msgs[0].Body != "edit notes.txt" {
		t.Fatalf("messages[0] = %+v, want the checkpoint's user message", msgs[0])
	}
	if msgs[1].Role != "system" || !strings.Contains(msgs[1].Body, "Truncated conversation to") {
		t.Fatalf("messages[1] = %+v, want a system truncation trace", msgs[1])
	}
}

func TestRewindConfirmLinesModes(t *testing.T) {
	_, ckpt, _ := rewindDialogModel(t)
	plan := planRewind(ckpt, t.TempDir())
	// "both" is the original text.
	joined := strings.Join(rewindConfirmLines(&plan), "\n")
	if !strings.Contains(joined, "Rewind to") || !strings.Contains(joined, "will be truncated") {
		t.Fatalf("both lines = %q", joined)
	}
	// "code" never mentions truncation as something that happens.
	plan.Mode = "code"
	joined = strings.Join(rewindConfirmLines(&plan), "\n")
	if !strings.Contains(joined, "Restore code to") || !strings.Contains(joined, "will not be truncated") {
		t.Fatalf("code lines = %q", joined)
	}
	// "conv" never lists a file action.
	plan.Mode = "conv"
	plan.Drops = 2
	joined = strings.Join(rewindConfirmLines(&plan), "\n")
	if !strings.Contains(joined, "Truncate the conversation to") || !strings.Contains(joined, "No files will be touched") {
		t.Fatalf("conv lines = %q", joined)
	}
	if strings.Contains(joined, "Restore notes.txt") || strings.Contains(joined, "Delete newfile.txt") {
		t.Fatalf("conv lines list file actions: %q", joined)
	}
}

// --- Esc Esc ---------------------------------------------------------------

func TestRewindEscEscOpensDialog(t *testing.T) {
	m, _, _ := rewindDialogModel(t)
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v at start, want none", m.dialog.kind)
	}
	// The first Esc only arms: nothing opens, the footer hint
	// is armed.
	m = press(t, m, tea.KeyEsc)
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after one esc, want none", m.dialog.kind)
	}
	if !m.rewindEscArmed() {
		t.Fatal("rewindEscArmed = false after the first esc")
	}
	// The second Esc within the window opens the list.
	m = press(t, m, tea.KeyEsc)
	if m.dialog.kind != dialogRewind {
		t.Fatalf("dialog = %v after esc esc, want dialogRewind", m.dialog.kind)
	}
	if m.rewindEscArmed() {
		t.Fatal("rewindEscArmed still true after opening the list")
	}
}

func TestRewindEscEscNeedsEmptyInput(t *testing.T) {
	m, _, _ := rewindDialogModel(t)
	m = typeText(t, m, "hello")
	m = press(t, m, tea.KeyEsc)
	m = press(t, m, tea.KeyEsc)
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after esc esc with text, want none", m.dialog.kind)
	}
}

func TestRewindEscEscIgnoredWhileRunning(t *testing.T) {
	m, _, _ := rewindDialogModel(t)
	m.cur().running = true
	m = press(t, m, tea.KeyEsc)
	// The first esc arms the interrupt, not the rewind.
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after esc while running, want none", m.dialog.kind)
	}
	if !m.cur().interruptArmed {
		t.Fatal("interruptArmed = false after esc while running")
	}
	if m.rewindEscArmed() {
		t.Fatal("rewindEscArmed true after esc while running")
	}
}

// --- summarize actions -----------------------------------------------------

func TestApplySummaryRangeToTranscript(t *testing.T) {
	s := &Session{id: "ses_sum", messages: []Message{
		{Role: "user", Body: "first"},
		{Role: "assistant", Body: "reply one"},
		{Role: "user", Body: "second"},
		{Role: "assistant", Body: "reply two"},
		{Role: "user", Body: "third"},
	}}
	// Summarize the middle: the first exchange stays, the
	// second becomes a checkpoint, the third stays.
	if !applySummaryRangeToTranscript(s, "summary of the second exchange", 2, 4) {
		t.Fatal("applySummaryRangeToTranscript returned false")
	}
	if len(s.messages) != 4 {
		t.Fatalf("messages = %d, want 4", len(s.messages))
	}
	if s.messages[0].Body != "first" || s.messages[1].Body != "reply one" {
		t.Fatalf("head changed: %+v", s.messages[:2])
	}
	if s.messages[2].Role != "compaction" || s.messages[2].Detail != "summary of the second exchange" {
		t.Fatalf("messages[2] = %+v, want the checkpoint", s.messages[2])
	}
	if s.messages[3].Body != "third" {
		t.Fatalf("tail changed: %+v", s.messages[3])
	}
	// Out of range: nothing changes.
	if applySummaryRangeToTranscript(s, "x", 3, 9) {
		t.Fatal("applySummaryRangeToTranscript accepted an out-of-range slice")
	}
	if applySummaryRangeToTranscript(s, "x", 2, 2) {
		t.Fatal("applySummaryRangeToTranscript accepted an empty slice")
	}
	if len(s.messages) != 4 {
		t.Fatalf("messages = %d after rejected ranges, want 4", len(s.messages))
	}
}

func TestApplySummaryRangeKeepsReasoningAligned(t *testing.T) {
	s := &Session{id: "ses_sum_reason", messages: []Message{
		{Role: "user", Body: "first"},
		{Role: "assistant", Body: "reply one"},
		{Role: "user", Body: "second"},
		{Role: "assistant", Body: "reply two"},
		{Role: "user", Body: "third"},
		{Role: "assistant", Body: "reply three"},
	}}
	sessionReasoning[s.id] = []reasoningState{
		{content: "thinking one"},
		{content: "thinking two"},
		{content: "thinking three"},
	}
	t.Cleanup(func() { delete(sessionReasoning, s.id) })
	// Summarize the first exchange (mapped [0,2)): the second
	// exchange's reasoning shifts to index 0, the third to 1.
	if !applySummaryRangeToTranscript(s, "summary", 0, 2) {
		t.Fatal("applySummaryRangeToTranscript returned false")
	}
	entries := sessionReasoning[s.id]
	if len(entries) != 2 || entries[0].content != "thinking two" || entries[1].content != "thinking three" {
		t.Fatalf("reasoning = %+v, want [thinking two thinking three]", entries)
	}
}

// rewindSummaryModel builds a model with a fake provider serving
// canned summaries, and the rewindDialogModel fixture plus a
// second checkpoint (Keep 3, "second question"). It returns both
// checkpoints: the first (Keep 1) and the second (Keep 3).
func rewindSummaryModel(t *testing.T, summaryText string) (Model, *rewindCheckpoint, *rewindCheckpoint, string) {
	t.Helper()
	srv := newScriptedChatServer(t, summaryText)
	m, ckpt, work := rewindDialogModel(t)
	ckpt2 := rewindSecondCheckpoint(t, m, work)
	m.providers = []customProvider{
		{ID: "fake", Name: "Fake", BaseURL: srv.URL + "/v1", APIKey: "test-key", Models: []string{"auto"}},
	}
	m.cur().model = "fake/auto"
	return m, ckpt, ckpt2, work
}

func TestRewindSummarizeUpToHere(t *testing.T) {
	m, _, ckpt2, work := rewindSummaryModel(t, "## Objective\n- Summarized the first exchange")
	cmd := m.rewindSummarizeCmd("to", ckpt2.ID)
	if cmd == nil {
		t.Fatal("rewindSummarizeCmd(to) = nil")
	}
	m = runCmdMsgs(t, m, cmd)
	// The first exchange (2 mapped messages) became a
	// checkpoint; the second exchange stays verbatim.
	msgs := m.cur().messages
	if len(msgs) != 4 {
		t.Fatalf("messages = %d, want 4 (checkpoint + second exchange + trace)", len(msgs))
	}
	if msgs[0].Role != "compaction" || !strings.Contains(msgs[0].Detail, "Summarized the first exchange") {
		t.Fatalf("messages[0] = %+v, want the summary checkpoint", msgs[0])
	}
	if msgs[1].Body != "second question" || msgs[2].Body != "sure" {
		t.Fatalf("second exchange changed: %+v", msgs[1:3])
	}
	if msgs[3].Role != "system" || !strings.Contains(msgs[3].Body, "Summarized 2 messages up to here") {
		t.Fatalf("messages[3] = %+v, want the summarize trace", msgs[3])
	}
	// Files on disk were never touched.
	if got := rewindReadFile(t, work, "notes.txt"); got != "Line 1\nLine 2: CHANGED\nLine 3\n" {
		t.Fatalf("notes.txt after summarize = %q, want the agent version", got)
	}
	if got := rewindReadFile(t, work, "other.txt"); got != "other v1\n" {
		t.Fatalf("other.txt after summarize = %q, want the agent version", got)
	}
}

func TestRewindSummarizeFromHere(t *testing.T) {
	m, _, ckpt2, work := rewindSummaryModel(t, "## Objective\n- Summarized the second exchange")
	cmd := m.rewindSummarizeCmd("from", ckpt2.ID)
	if cmd == nil {
		t.Fatal("rewindSummarizeCmd(from) = nil")
	}
	m = runCmdMsgs(t, m, cmd)
	// The second exchange (2 mapped messages) became a
	// checkpoint at the end; the first exchange stays verbatim.
	msgs := m.cur().messages
	if len(msgs) != 4 {
		t.Fatalf("messages = %d, want 4 (first exchange + checkpoint + trace)", len(msgs))
	}
	if msgs[0].Body != "edit notes.txt" || msgs[1].Body != "done" {
		t.Fatalf("first exchange changed: %+v", msgs[:2])
	}
	if msgs[2].Role != "compaction" || !strings.Contains(msgs[2].Detail, "Summarized the second exchange") {
		t.Fatalf("messages[2] = %+v, want the summary checkpoint", msgs[2])
	}
	if msgs[3].Role != "system" || !strings.Contains(msgs[3].Body, "Summarized 2 messages from here") {
		t.Fatalf("messages[3] = %+v, want the summarize trace", msgs[3])
	}
	if got := rewindReadFile(t, work, "other.txt"); got != "other v1\n" {
		t.Fatalf("other.txt after summarize = %q, want the agent version", got)
	}
}

func TestRewindSummarizeUpToHereEmptyRange(t *testing.T) {
	// The first checkpoint's user message is the first mapped
	// message: there is nothing before it to summarize.
	m, ckpt, _, _ := rewindSummaryModel(t, "## Objective\n- unused")
	cmd := m.rewindSummarizeCmd("to", ckpt.ID)
	if cmd != nil {
		t.Fatal("rewindSummarizeCmd(to) on an empty range returned a command")
	}
	if got := lastSystemMessage(m); !strings.Contains(got, "Nothing to summarize before this checkpoint") {
		t.Fatalf("system message = %q, want the empty-range notice", got)
	}
}

func TestRewindSummarizeNeedsProvider(t *testing.T) {
	m, ckpt, _ := rewindDialogModel(t)
	// No provider for the session's model: disable the
	// compiled-in module, then no command, just the notice (like
	// /compact without a provider).
	m.setModuleDisabled("commandcode", true)
	cmd := m.rewindSummarizeCmd("from", ckpt.ID)
	if cmd != nil {
		t.Fatal("rewindSummarizeCmd without a provider returned a command")
	}
	if got := lastSystemMessage(m); !strings.Contains(got, "needs a provider model") {
		t.Fatalf("system message = %q, want the no-provider notice", got)
	}
}

func TestRewindSummarizeClosesMenu(t *testing.T) {
	// Picking a summarize action in the menu closes the menu
	// at once: the summary runs in the background and the user
	// watches the transcript, not the menu, while it runs.
	m, _, ckpt2, _ := rewindSummaryModel(t, "## Objective\n- Summarized the second exchange")
	m.openRewindDialog()
	m.runAction("rewind:" + ckpt2.ID)
	if m.dialog.kind != dialogRewindActions {
		t.Fatalf("dialog = %v, want dialogRewindActions", m.dialog.kind)
	}
	cmd := m.runAction("rewind-act:sumfrom:" + ckpt2.ID)
	if cmd == nil {
		t.Fatal("runAction(sumfrom) = nil, want the summary command")
	}
	if m.dialog.kind != dialogNone {
		t.Fatalf("dialog = %v after picking summarize, want closed", m.dialog.kind)
	}
	m = runCmdMsgs(t, m, cmd)
	if got := lastSystemMessage(m); !strings.Contains(got, "Summarized 2 messages from here") {
		t.Fatalf("system message = %q, want the summarize trace", got)
	}
}
