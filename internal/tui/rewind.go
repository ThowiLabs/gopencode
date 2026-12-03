package tui

// /rewind — undo a turn's file changes, Claude Code style.
//
// A turn that changes files leaves a checkpoint behind: the first
// time the turn is about to modify a file (write, edit,
// apply_patch), the file's previous content is snapshotted
// copy-on-write to disk, under the config dir next to
// sessions.db, so the checkpoint survives closing and reopening
// the app. /rewind lists the session's checkpoints (time + the
// user message that started the turn + the files it changed);
// picking one opens Claude Code's action menu for that
// checkpoint — restore code and conversation, restore only the
// code, restore only the conversation, summarize from here,
// summarize up to here, or never mind — and the code actions
// confirm with exactly what will be restored, created or
// deleted before touching anything. Restoring code only leaves
// the conversation alone; restoring the conversation only
// truncates it without touching a file; the two summarize
// actions replace one side of the checkpoint with a compaction
// checkpoint (compaction.go) and never touch files on disk.
// Esc Esc with an empty input and no turn running opens the
// checkpoint list directly, like Claude Code.
//
// What it does NOT cover (deliberate, documented limits):
//
//   - Shell commands: a shell call can touch any file, and there
//     is no cheap way to know which ones in advance — snapshotting
//     the whole workdir before every turn would be slow and
//     fragile (node_modules, .git, huge trees). A checkpoint
//     records that its turn ran shell commands, and the
//     confirmation says so; files the shell touched are not
//     restored. The file tools (write/edit/apply_patch) are
//     covered, including files a task subagent changes (the
//     subagent executor inherits the parent turn's tracker).
//   - Files outside the working directory: never touched, never
//     restored. A turn that changed one is recorded as uncovered
//     and the confirmation warns about it.
//   - Binaries and files over 1 MiB: not snapshotted (recorded as
//     uncovered with the reason), so a checkpoint cannot restore
//     them either.
//
// Safety: nothing is restored without the confirmation dialog.
// When a file changed on disk after the turn (by anything other
// than the agent), the confirmation flags it as a conflict
// instead of overwriting it blindly — the user confirms knowing
// it will be overwritten. Files the turn created are deleted on
// rewind; files it deleted are recreated from the snapshot.
//
// Storage layout (configDir/rewind, beside sessions.db):
//
//	rewind/<sessionID>/<checkpointID>/meta.json   checkpoint record
//	rewind/<sessionID>/<checkpointID>/files/<rel> pre-turn content
//	                                              (only for files
//	                                              that existed)
//
// A checkpoint with no snapshotted files is never written (a
// read-only turn leaves no checkpoint). At most
// rewindMaxCheckpoints checkpoints are kept per session; older
// ones are pruned when a new one finalizes. Checkpoints of turns
// already rewound past are kept on disk (they are cheap and the
// user may want them), but the dialog only lists checkpoints
// whose message index still exists in the current transcript.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// rewindMaxFileBytes is the largest file snapshotted (1 MiB).
// Bigger files are recorded as uncovered ("too large").
const rewindMaxFileBytes = 1 << 20

// rewindMaxCheckpoints is the number of checkpoints kept per
// session; older ones are pruned when a new one finalizes.
const rewindMaxCheckpoints = 20

// rewindFile is one file a turn touched, as recorded in a
// checkpoint. Covered files have a snapshot on disk (when they
// existed) and can be restored; uncovered ones only carry the
// reason they could not be snapshotted.
type rewindFile struct {
	// Rel is the slash path relative to the workdir, or the
	// absolute slash path when the file is outside it.
	Rel string `json:"rel"`
	// Existed reports whether the file existed before the turn.
	// A file the turn created has Existed false and no snapshot.
	Existed bool `json:"existed"`
	// Covered reports whether a snapshot exists (or the file did
	// not exist, so deleting it restores the pre-turn state).
	// Uncovered files cannot be restored.
	Covered bool `json:"covered"`
	// SkipReason is why an uncovered file was not snapshotted:
	// "outside workdir", "binary", "too large", "unreadable".
	SkipReason string `json:"skip,omitempty"`
	// Perm is the file's permission bits before the turn,
	// restored with the content.
	Perm uint32 `json:"perm,omitempty"`
	// PreHash is the sha256 of the pre-turn content ("" when the
	// file did not exist).
	PreHash string `json:"preHash,omitempty"`
	// PostHash is the sha256 of the content when the turn ended
	// ("" when the file did not exist then). PostMissing says
	// whether the file was gone at turn end.
	PostHash   string `json:"postHash,omitempty"`
	PostMissing bool  `json:"postMissing,omitempty"`
	// Size is the pre-turn size in bytes.
	Size int64 `json:"size,omitempty"`
}

// rewindCheckpoint is one turn's checkpoint: the user message
// that started it, the transcript length to keep on rewind, and
// the files the turn changed.
type rewindCheckpoint struct {
	ID        string       `json:"id"`
	SessionID string       `json:"sessionId"`
	Created   time.Time    `json:"created"`
	UserText  string       `json:"userText"`
	// Keep is the number of transcript messages to keep on
	// rewind: the messages up to and including the user message
	// that started the turn.
	Keep      int          `json:"keep"`
	ShellUsed bool         `json:"shellUsed"`
	Files     []rewindFile `json:"files"`
}

// rewindRoot is the rewind data directory (configDir/rewind),
// or "" when there is no config dir — then snapshots are
// disabled entirely (like sessions persistence without a store).
func rewindRoot() string {
	if d := configDir(); d != "" {
		return filepath.Join(d, "rewind")
	}
	return ""
}

// rewindSessionDir is the directory holding one session's
// checkpoints, or "" when snapshots are disabled.
func rewindSessionDir(sessionID string) string {
	if root := rewindRoot(); root != "" {
		return filepath.Join(root, sessionID)
	}
	return ""
}

// rewindCheckpointDir is one checkpoint's directory.
func rewindCheckpointDir(sessionID, id string) string {
	if dir := rewindSessionDir(sessionID); dir != "" {
		return filepath.Join(dir, id)
	}
	return ""
}

// rewindSnapshotPath is where one file's pre-turn content lives.
func rewindSnapshotPath(sessionID, id, rel string) string {
	return filepath.Join(rewindCheckpointDir(sessionID, id), "files", filepath.FromSlash(rel))
}

// sha256Hex is the hex digest of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// --- per-turn tracker ------------------------------------------------------

// rewindTurn tracks one running turn's file changes. It is created
// in startAgentLoopFor (agent.go), handed to the turn's executor
// (and, through it, to task subagents), and finalized when the
// turn ends. Tool calls run on the loop goroutine — several in
// parallel — so every method takes the lock; finalize flips the
// flag so a snapshot racing the turn end is dropped instead of
// landing in a closed checkpoint.
type rewindTurn struct {
	mu        sync.Mutex
	sessionID string
	workdir   string
	id        string
	userText  string
	keep      int
	created   time.Time
	files     map[string]*rewindFile
	order     []string
	shellUsed bool
	finalized bool
	done      *rewindCheckpoint // the checkpoint finalize wrote
	dirMade   bool
}

// newRewindTurn starts tracking a turn. keep is the transcript
// length to keep on rewind (messages up to and including the user
// message that started the turn).
func newRewindTurn(sessionID, workdir, userText string, keep int) *rewindTurn {
	return &rewindTurn{
		sessionID: sessionID,
		workdir:   workdir,
		id:        fmt.Sprintf("ckpt-%d-%04x", time.Now().UnixNano(), rand.Intn(0xffff)),
		userText:  userText,
		keep:      keep,
		created:   time.Now(),
		files:     map[string]*rewindFile{},
	}
}

// dir is this checkpoint's directory ("" when snapshots are
// disabled: no config dir).
func (t *rewindTurn) dir() string {
	if t == nil {
		return ""
	}
	return rewindCheckpointDir(t.sessionID, t.id)
}

// setSessionID moves the tracker to a new session id (the id
// migration in persistSession: a legacy "s1" id becomes durable
// after the first save, and renameRewindSession moves the
// directory on disk first).
func (t *rewindTurn) setSessionID(id string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sessionID = id
}

// snapshot records a file's pre-turn content, the first time the
// turn is about to modify it. abs is the resolved absolute path.
// Files outside the workdir, binaries, files over the size cap
// and unreadable files are recorded as uncovered, never written.
func (t *rewindTurn) snapshot(abs string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finalized || rewindRoot() == "" {
		return
	}
	rel, err := filepath.Rel(t.workdir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		// Outside the project: never touch it, but record it so
		// the confirmation can warn about it.
		key := "abs:" + filepath.ToSlash(abs)
		if _, ok := t.files[key]; ok {
			return
		}
		f := &rewindFile{Rel: filepath.ToSlash(abs), Covered: false, SkipReason: "outside workdir"}
		t.files[key] = f
		t.order = append(t.order, key)
		return
	}
	key := filepath.ToSlash(rel)
	if _, ok := t.files[key]; ok {
		return // first snapshot wins: it holds the pre-turn content
	}
	f := &rewindFile{Rel: key}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			// Created by the turn: nothing to snapshot, and
			// deleting it on rewind restores the pre-turn state.
			f.Existed = false
			f.Covered = true
		} else {
			f.Covered = false
			f.SkipReason = "unreadable"
		}
		t.files[key] = f
		t.order = append(t.order, key)
		return
	}
	if info.IsDir() {
		return // not a file: nothing to snapshot
	}
	f.Existed = true
	f.Perm = uint32(info.Mode().Perm())
	f.Size = info.Size()
	if info.Size() > rewindMaxFileBytes {
		f.Covered = false
		f.SkipReason = "too large"
		t.files[key] = f
		t.order = append(t.order, key)
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		f.Covered = false
		f.SkipReason = "unreadable"
		t.files[key] = f
		t.order = append(t.order, key)
		return
	}
	if isBinary(data) {
		f.Covered = false
		f.SkipReason = "binary"
		t.files[key] = f
		t.order = append(t.order, key)
		return
	}
	dir := t.dir()
	if dir == "" {
		return
	}
	snapPath := filepath.Join(dir, "files", filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(snapPath), 0o755); err != nil {
		f.Covered = false
		f.SkipReason = "unreadable"
		t.files[key] = f
		t.order = append(t.order, key)
		return
	}
	if err := os.WriteFile(snapPath, data, 0o644); err != nil {
		f.Covered = false
		f.SkipReason = "unreadable"
		t.files[key] = f
		t.order = append(t.order, key)
		return
	}
	t.dirMade = true
	f.Covered = true
	f.PreHash = sha256Hex(data)
	t.files[key] = f
	t.order = append(t.order, key)
}

// noteShell records that the turn ran a shell command. Shell
// commands can touch any file, so they are never covered; the
// checkpoint only notes that they ran.
func (t *rewindTurn) noteShell() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.finalized {
		t.shellUsed = true
	}
}

// finalize closes the turn's checkpoint: it records each file's
// post-turn state, drops files the turn did not actually change,
// and writes meta.json. A turn that changed nothing (or only
// uncovered files) leaves no checkpoint at all. It returns the
// checkpoint, or nil when there is none to keep. Safe to call
// twice: the second call returns the same checkpoint.
func (t *rewindTurn) finalize() *rewindCheckpoint {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finalized {
		return t.done
	}
	t.finalized = true
	if rewindRoot() == "" || len(t.files) == 0 {
		if t.dirMade {
			_ = os.RemoveAll(t.dir())
		}
		return nil
	}
	ckpt := &rewindCheckpoint{
		ID:        t.id,
		SessionID: t.sessionID,
		Created:   t.created,
		UserText:  t.userText,
		Keep:      t.keep,
		ShellUsed: t.shellUsed,
	}
	for _, key := range t.order {
		f := t.files[key]
		if !f.Covered {
			// Uncovered files stay listed (with their reason)
			// so the confirmation can warn about them.
			ckpt.Files = append(ckpt.Files, *f)
			continue
		}
		abs := filepath.Join(t.workdir, filepath.FromSlash(f.Rel))
		if f.Existed {
			data, err := os.ReadFile(abs)
			if err != nil {
				if os.IsNotExist(err) {
					// Deleted during the turn: restore
					// recreates it from the snapshot.
					f.PostMissing = true
				}
				// Any other read error: keep the entry; the
				// restore attempt reports its own error.
			} else if sha256Hex(data) == f.PreHash {
				// Untouched after all (denied, failed or
				// no-op tool call): no checkpoint entry.
				continue
			} else {
				f.PostHash = sha256Hex(data)
			}
			ckpt.Files = append(ckpt.Files, *f)
			continue
		}
		// Created during the turn.
		data, err := os.ReadFile(abs)
		if err != nil {
			if os.IsNotExist(err) {
				// Created and deleted again in the same turn:
				// nothing to restore.
				continue
			}
			// Unreadable now: keep the entry (deleting it on
			// rewind does not need to read it).
		} else {
			f.PostHash = sha256Hex(data)
		}
		ckpt.Files = append(ckpt.Files, *f)
	}
	if len(ckpt.Files) == 0 {
		if t.dirMade {
			_ = os.RemoveAll(t.dir())
		}
		return nil
	}
	if err := os.MkdirAll(t.dir(), 0o755); err != nil {
		return nil
	}
	data, err := json.MarshalIndent(ckpt, "", "  ")
	if err != nil {
		return nil
	}
	if err := os.WriteFile(filepath.Join(t.dir(), "meta.json"), append(data, '\n'), 0o644); err != nil {
		return nil
	}
	t.done = ckpt
	t.pruneLocked()
	cleanupRewindOrphans(t.sessionID)
	return ckpt
}

// pruneLocked deletes the session's oldest checkpoints beyond
// rewindMaxCheckpoints. The caller holds the lock; the just
// written checkpoint is always among the newest.
func (t *rewindTurn) pruneLocked() {
	if rewindRoot() == "" {
		return
	}
	all := listRewindCheckpoints(t.sessionID)
	if len(all) <= rewindMaxCheckpoints {
		return
	}
	for _, ck := range all[rewindMaxCheckpoints:] {
		_ = os.RemoveAll(rewindCheckpointDir(t.sessionID, ck.ID))
	}
}

// --- disk store ------------------------------------------------------------

// listRewindCheckpoints returns the session's checkpoints, newest
// first. Directories without a readable meta.json are skipped
// (a turn killed before finalize leaves one behind).
func listRewindCheckpoints(sessionID string) []rewindCheckpoint {
	dir := rewindSessionDir(sessionID)
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []rewindCheckpoint
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		ckpt, err := loadRewindCheckpoint(sessionID, e.Name())
		if err != nil {
			continue
		}
		out = append(out, *ckpt)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Created.After(out[j].Created)
	})
	return out
}

// loadRewindCheckpoint reads one checkpoint's meta.json.
func loadRewindCheckpoint(sessionID, id string) (*rewindCheckpoint, error) {
	if sessionID == "" || id == "" || strings.Contains(id, "/") || strings.Contains(id, "\\") {
		return nil, fmt.Errorf("rewind: invalid checkpoint id")
	}
	data, err := os.ReadFile(filepath.Join(rewindCheckpointDir(sessionID, id), "meta.json"))
	if err != nil {
		return nil, err
	}
	var ckpt rewindCheckpoint
	if err := json.Unmarshal(data, &ckpt); err != nil {
		return nil, err
	}
	if ckpt.ID == "" {
		return nil, fmt.Errorf("rewind: checkpoint %q has no id", id)
	}
	return &ckpt, nil
}

// deleteRewindSession drops every checkpoint of a session
// (deleteSession in session.go).
func deleteRewindSession(sessionID string) {
	if dir := rewindSessionDir(sessionID); dir != "" {
		_ = os.RemoveAll(dir)
	}
}

// renameRewindSession moves a session's checkpoints to a new id
// (the id migration in persistSession: a legacy "s1" id becomes
// durable after the first save). A missing directory is a no-op.
func renameRewindSession(oldID, newID string) {
	if oldID == "" || newID == "" || oldID == newID {
		return
	}
	oldDir := rewindSessionDir(oldID)
	newDir := rewindSessionDir(newID)
	if oldDir == "" || newDir == "" {
		return
	}
	if _, err := os.Stat(oldDir); err != nil {
		return
	}
	_ = os.Rename(oldDir, newDir)
}

// cleanupRewindOrphans removes checkpoint directories without a
// readable meta.json (a turn killed before finalize, or a failed
// write). It never touches a directory that has one.
func cleanupRewindOrphans(sessionID string) {
	dir := rewindSessionDir(sessionID)
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := loadRewindCheckpoint(sessionID, e.Name()); err != nil {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// pruneRewindSessions drops rewind data for sessions that no
// longer exist (startup, openSessionStore): the keep set is the
// ids of the loaded sessions and the recently closed tabs.
func pruneRewindSessions(keep map[string]bool) {
	root := rewindRoot()
	if root == "" {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if !keep[e.Name()] {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

// --- restore plan ----------------------------------------------------------

// rewindAction is one file operation a rewind will perform.
type rewindAction struct {
	Rel      string // slash path relative to the workdir
	Kind     string // "restore" (existed, write back), "remove" (created, delete), "recreate" (deleted, write back)
	Conflict bool   // the file changed on disk since the turn ended
	Note     string // human-readable detail for the confirmation
}

// rewindPlan is what confirming a rewind will do.
type rewindPlan struct {
	Checkpoint rewindCheckpoint
	Actions    []rewindAction
	Uncovered  []rewindFile // files the turn touched but could not snapshot
	ShellNote  bool         // the turn also ran shell commands
	// Mode is what the confirmation does: "both" (restore the
	// files and truncate the conversation), "code" (restore the
	// files only) or "conv" (truncate the conversation only).
	// "" means "both" (planRewind builds a both-plan).
	Mode string
	// Drops is how many transcript messages the truncation
	// drops (conv mode only, for the confirmation text).
	Drops int
}

// rewindCoveredCount is the number of restorable files in a
// checkpoint (for the list dialog's detail).
func rewindCoveredCount(ckpt rewindCheckpoint) int {
	n := 0
	for _, f := range ckpt.Files {
		if f.Covered {
			n++
		}
	}
	return n
}

// planRewind computes what rewinding to ckpt would do, against
// the files' current state on disk. It never touches anything.
func planRewind(ckpt *rewindCheckpoint, workdir string) rewindPlan {
	plan := rewindPlan{Checkpoint: *ckpt, ShellNote: ckpt.ShellUsed}
	for _, f := range ckpt.Files {
		if !f.Covered {
			plan.Uncovered = append(plan.Uncovered, f)
			continue
		}
		abs := filepath.Join(workdir, filepath.FromSlash(f.Rel))
		cur, curErr := os.ReadFile(abs)
		curMissing := os.IsNotExist(curErr)
		curHash := ""
		if curErr == nil {
			curHash = sha256Hex(cur)
		}
		switch {
		case f.Existed && !f.PostMissing:
			// Existed before and after the turn: restore the
			// pre-turn content. A conflict is a change on disk
			// since the turn ended.
			conflict := !curMissing && curHash != f.PostHash
			note := "restore to pre-turn content"
			if curMissing {
				note = "deleted on disk since — recreate from snapshot"
			} else if conflict {
				note = "changed on disk since the turn — will be overwritten"
			}
			plan.Actions = append(plan.Actions, rewindAction{Rel: f.Rel, Kind: "restore", Conflict: conflict, Note: note})
		case f.Existed && f.PostMissing:
			// Deleted by the turn: recreate it, unless it came
			// back on disk meanwhile with different content.
			conflict := !curMissing && curHash != f.PreHash
			note := "recreate (deleted by the turn)"
			if conflict {
				note = "recreated on disk since — will be overwritten with the snapshot"
			}
			plan.Actions = append(plan.Actions, rewindAction{Rel: f.Rel, Kind: "recreate", Conflict: conflict, Note: note})
		default:
			// Created by the turn: delete it. Nothing to do
			// when it is already gone.
			if curMissing {
				continue
			}
			conflict := curHash != f.PostHash
			note := "delete (created by the turn)"
			if conflict {
				note = "changed on disk since the turn — will be deleted"
			}
			plan.Actions = append(plan.Actions, rewindAction{Rel: f.Rel, Kind: "remove", Conflict: conflict, Note: note})
		}
	}
	return plan
}

// applyRewind performs a planned rewind: it restores, recreates
// and deletes the checkpoint's files, re-validating every path
// against the workdir first. Per-file failures are collected and
// reported, not fatal: the remaining files are still restored.
// It returns the restored paths and the skipped ones (with the
// reason appended after " — ").
func applyRewind(ckpt *rewindCheckpoint, workdir string) (done []string, skipped []string, err error) {
	plan := planRewind(ckpt, workdir)
	for _, a := range plan.Actions {
		rel := a.Rel
		// Defense in depth: never touch a path outside the
		// workdir, whatever the checkpoint record says.
		abs := filepath.Join(workdir, filepath.FromSlash(rel))
		if r, rerr := filepath.Rel(workdir, abs); rerr != nil || r == ".." || strings.HasPrefix(r, ".."+string(os.PathSeparator)) {
			skipped = append(skipped, rel+" — outside workdir")
			continue
		}
		switch a.Kind {
		case "remove":
			if rerr := os.Remove(abs); rerr != nil && !os.IsNotExist(rerr) {
				skipped = append(skipped, rel+" — "+rerr.Error())
				continue
			}
			done = append(done, rel)
		case "restore", "recreate":
			snap, rerr := os.ReadFile(rewindSnapshotPath(ckpt.SessionID, ckpt.ID, rel))
			if rerr != nil {
				skipped = append(skipped, rel+" — snapshot missing ("+rerr.Error()+")")
				continue
			}
			perm := os.FileMode(0o644)
			for _, f := range ckpt.Files {
				if f.Rel == rel && f.Perm != 0 {
					perm = os.FileMode(f.Perm)
					break
				}
			}
			if rerr := os.MkdirAll(filepath.Dir(abs), 0o755); rerr != nil {
				skipped = append(skipped, rel+" — "+rerr.Error())
				continue
			}
			if rerr := os.WriteFile(abs, snap, perm); rerr != nil {
				skipped = append(skipped, rel+" — "+rerr.Error())
				continue
			}
			done = append(done, rel)
		}
	}
	if len(skipped) > 0 {
		err = fmt.Errorf("rewind: %d of %d file(s) could not be restored", len(skipped), len(plan.Actions))
	}
	return done, skipped, err
}

// rewindKeepIndex is the transcript length to keep when rewinding
// to ckpt: the stored index when the transcript still lines up
// with it (the message at that index is the turn's user message),
// the user message found by text when the transcript shifted
// (compaction rewrites the transcript), else the stored index
// clamped to the current length.
func rewindKeepIndex(s *Session, ckpt *rewindCheckpoint) int {
	if ckpt.Keep > 0 && ckpt.Keep <= len(s.messages) {
		m := s.messages[ckpt.Keep-1]
		if m.Role == "user" && m.Body == ckpt.UserText {
			return ckpt.Keep
		}
	}
	if ckpt.UserText != "" {
		for i := len(s.messages) - 1; i >= 0; i-- {
			if s.messages[i].Role == "user" && s.messages[i].Body == ckpt.UserText {
				return i + 1
			}
		}
	}
	if ckpt.Keep < 0 {
		return 0
	}
	if ckpt.Keep > len(s.messages) {
		return len(s.messages)
	}
	return ckpt.Keep
}

// rewindUserText is the body of the session's last user message
// (the prompt that started the current turn), or "" when there
// is none.
func rewindUserText(s *Session) string {
	for i := len(s.messages) - 1; i >= 0; i-- {
		if s.messages[i].Role == "user" {
			return s.messages[i].Body
		}
	}
	return ""
}

// --- TUI glue --------------------------------------------------------------

// finalizeRewindTurn closes the session's running turn
// checkpoint (if any) and clears it. Called from handleAgentEvent
// for every terminal turn outcome (done, error, interrupted,
// cancelled): files may have changed even when the turn did not
// end cleanly.
func (m *Model) finalizeRewindTurn(s *Session) {
	if s.rewindTurn == nil {
		return
	}
	s.rewindTurn.finalize()
	s.rewindTurn = nil
}

// transcriptHasCompaction reports whether the session's
// transcript holds a compaction checkpoint: after compaction the
// transcript is the summary plus the surviving tail, so a
// checkpoint's stored message index no longer lines up with it.
func transcriptHasCompaction(s *Session) bool {
	for _, msg := range s.messages {
		if msg.Role == "compaction" {
			return true
		}
	}
	return false
}

// openRewindDialog opens the checkpoint list for the active
// session. A running turn blocks it: rewinding mid-turn would
// pull the transcript out from under the loop.
func (m *Model) openRewindDialog() {
	s := m.cur()
	if s.running {
		m.append(Message{Role: "system", Body: "Can't rewind while a turn is running — wait for it to finish, or press esc twice to cancel it."})
		return
	}
	cleanupRewindOrphans(s.id)
	all := listRewindCheckpoints(s.id)
	// Only checkpoints whose message index still exists in the
	// current transcript are rewindable; later ones belong to
	// turns already rewound past and stay on disk, out of sight.
	// Except after compaction: the transcript is the summary
	// plus the surviving tail, so a pre-compaction Keep is
	// larger than the new length although the checkpoint's
	// files are still restorable (rewindKeepIndex resolves the
	// truncation by text, else clamps to the end) — filtering
	// on Keep there would hide every checkpoint.
	compacted := transcriptHasCompaction(s)
	m.rewindList = nil
	for _, ck := range all {
		if compacted || ck.Keep <= len(s.messages) {
			m.rewindList = append(m.rewindList, ck)
		}
	}
	m.rewindSelected = ""
	m.rewindPlan = nil
	m.rewindCkpt = nil
	m.openDialog(dialogRewind)
	// With no compaction, an empty list while checkpoints exist
	// on disk means they all belong to turns already rewound
	// past: say so, instead of claiming there are none yet.
	// (openDialog resets the dialog, so this goes after it.)
	if len(m.rewindList) == 0 && len(all) > 0 {
		m.dialog.emptyNote = "No checkpoints to rewind to — the saved checkpoints are from turns already rewound past"
	}
}

// rewindActionRows is the action menu for one checkpoint
// (Claude Code's rewind menu, in its order). The two code
// options only appear when the checkpoint has covered files to
// restore; with none, only the conversation and summary actions
// show (restoring code would be a no-op there).
func rewindActionRows(ckpt rewindCheckpoint) []dialogRow {
	var rows []dialogRow
	if rewindCoveredCount(ckpt) > 0 {
		rows = append(rows, dialogRow{label: "Restore code and conversation", action: "rewind-act:both:" + ckpt.ID})
	}
	rows = append(rows, dialogRow{label: "Restore conversation only", action: "rewind-act:conv:" + ckpt.ID})
	if rewindCoveredCount(ckpt) > 0 {
		rows = append(rows, dialogRow{label: "Restore code only", action: "rewind-act:code:" + ckpt.ID})
	}
	rows = append(rows,
		dialogRow{label: "Summarize from here", action: "rewind-act:sumfrom:" + ckpt.ID},
		dialogRow{label: "Summarize up to here", action: "rewind-act:sumto:" + ckpt.ID},
		dialogRow{label: "Never mind", action: "rewind-act:nevermind:" + ckpt.ID},
	)
	return rows
}

// openRewindActions loads a checkpoint and opens the action menu
// for it (Claude Code's rewind menu): restore code and
// conversation, restore only one of them, summarize one side of
// the checkpoint, or back out.
func (m *Model) openRewindActions(id string) {
	s := m.cur()
	if s.running {
		m.closeDialog()
		m.append(Message{Role: "system", Body: "Can't rewind while a turn is running — wait for it to finish, or press esc twice to cancel it."})
		return
	}
	ckpt, err := loadRewindCheckpoint(s.id, id)
	if err != nil {
		m.closeDialog()
		m.append(Message{Role: "system", Body: "Rewind checkpoint not found — it may have been pruned."})
		return
	}
	m.rewindSelected = id
	m.rewindCkpt = ckpt
	m.openDialog(dialogRewindActions)
}

// openRewindConfirmFor loads a checkpoint, computes its restore
// plan against the files' current state, and opens the
// confirmation dialog for one action: "both" (restore the files
// and truncate the conversation), "code" (restore the files
// only) or "conv" (truncate the conversation only, touching no
// file). The plan the dialog shows depends on the action.
func (m *Model) openRewindConfirmFor(mode, id string) {
	s := m.cur()
	if s.running {
		m.closeDialog()
		m.append(Message{Role: "system", Body: "Can't rewind while a turn is running — wait for it to finish, or press esc twice to cancel it."})
		return
	}
	ckpt, err := loadRewindCheckpoint(s.id, id)
	if err != nil {
		m.closeDialog()
		m.append(Message{Role: "system", Body: "Rewind checkpoint not found — it may have been pruned."})
		return
	}
	m.rewindSelected = id
	if mode == "conv" {
		keep := rewindKeepIndex(s, ckpt)
		m.rewindPlan = &rewindPlan{Checkpoint: *ckpt, Mode: "conv", Drops: len(s.messages) - keep}
		m.openDialog(dialogRewindConfirm)
		return
	}
	plan := planRewind(ckpt, m.cwd)
	plan.Mode = mode
	m.rewindPlan = &plan
	m.openDialog(dialogRewindConfirm)
}

// openRewindConfirm loads a checkpoint, computes its restore plan
// against the files' current state, and opens the confirmation
// dialog for it (both: restore the files and truncate the
// conversation).
func (m *Model) openRewindConfirm(id string) {
	m.openRewindConfirmFor("both", id)
}

// rewindFileResultLine is the system trace for a file restore:
// how many files were restored, how many skipped, and why.
func rewindFileResultLine(prefix string, done, skipped []string, err error, uncovered int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s — restored %d file(s)", prefix, len(done))
	if len(skipped) > 0 {
		fmt.Fprintf(&b, ", skipped %d", len(skipped))
	}
	if uncovered > 0 {
		fmt.Fprintf(&b, " (%d file(s) not covered)", uncovered)
	}
	if err != nil {
		fmt.Fprintf(&b, ": %v", err)
	}
	if len(skipped) > 0 {
		b.WriteString(" — skipped: " + strings.Join(skipped, "; "))
	}
	return b.String()
}

// confirmRewind performs the confirmed rewind action: it
// restores the files and/or truncates the transcript, depending
// on the plan's mode, and saves the session. A system message
// records what happened, so the rewind itself leaves a trace in
// the transcript.
func (m *Model) confirmRewind() {
	s := m.cur()
	if m.rewindPlan == nil {
		m.closeDialog()
		return
	}
	if s.running {
		m.closeDialog()
		m.append(Message{Role: "system", Body: "Can't rewind while a turn is running."})
		return
	}
	plan := m.rewindPlan
	ckpt := plan.Checkpoint
	when := ckpt.Created.Format("15:04")
	switch plan.Mode {
	case "code":
		// Restore the files only: the conversation stays
		// exactly as it is (Claude Code's "Restore code
		// only"), with a system trace of the restore.
		done, skipped, err := applyRewind(&ckpt, m.cwd)
		m.appendToSession(s, Message{Role: "system", Body: rewindFileResultLine("Restored code to "+when, done, skipped, err, len(plan.Uncovered))})
	case "conv":
		// Truncate the conversation only: no file on disk is
		// touched (Claude Code's "Restore conversation
		// only"). The reasoning store is indexed by message
		// position, so it is dropped with the truncated tail
		// (like compaction does).
		keep := rewindKeepIndex(s, &ckpt)
		dropped := len(s.messages) - keep
		s.messages = append([]Message{}, s.messages[:keep]...)
		s.renderCache = nil
		delete(sessionReasoning, s.id)
		m.appendToSession(s, Message{Role: "system", Body: fmt.Sprintf("Truncated conversation to %s — dropped %d message(s).", when, dropped)})
	default:
		// Both: restore the files, truncate the transcript to
		// the checkpoint, then record the rewind itself.
		done, skipped, err := applyRewind(&ckpt, m.cwd)
		keep := rewindKeepIndex(s, &ckpt)
		s.messages = append([]Message{}, s.messages[:keep]...)
		s.renderCache = nil
		delete(sessionReasoning, s.id)
		m.appendToSession(s, Message{Role: "system", Body: rewindFileResultLine("Rewound to "+when, done, skipped, err, len(plan.Uncovered))})
	}
	m.persistSession(s)
	m.closeDialog()
	m.resize()
}

// rewindMappedBefore is the number of history-mapped messages
// before the checkpoint's user message: the split point for the
// summarize actions. "Summarize up to here" covers [0, n),
// "Summarize from here" covers [n, total).
func rewindMappedBefore(s *Session, ckpt *rewindCheckpoint) int {
	keep := rewindKeepIndex(s, ckpt)
	if keep <= 0 {
		return 0
	}
	idx := keep - 1
	if idx > len(s.messages) {
		idx = len(s.messages)
	}
	n := 0
	for i := 0; i < idx; i++ {
		if historyMappedMessage(s.messages[i]) {
			n++
		}
	}
	return n
}

// rewindSummarizeCmd runs one of /rewind's summarize actions
// for a checkpoint: "from" summarizes the checkpoint's turn and
// everything after it, "to" summarizes everything before it.
// Like /compact it asks the session's model for the summary and
// reports back as a "rewindSummarized" agent event, which
// handleAgentEvent applies to the transcript; a failure reports
// as "rewindSummaryError". Files on disk are never touched. It
// returns nil (with a system notice explaining why) when it
// cannot run: a turn already running, no provider model to
// summarize with, or an empty range.
func (m *Model) rewindSummarizeCmd(mode, id string) tea.Cmd {
	s := m.cur()
	if s.running {
		m.append(Message{Role: "system", Body: "Can't summarize while a turn is running."})
		return nil
	}
	ckpt, err := loadRewindCheckpoint(s.id, id)
	if err != nil {
		m.append(Message{Role: "system", Body: "Rewind checkpoint not found — it may have been pruned."})
		return nil
	}
	p, ok := m.providerForModel(s.model)
	if !ok {
		m.append(Message{Role: "system", Body: "Summarize needs a provider model to write the summary: select a custom provider model first."})
		return nil
	}
	history := m.agentHistory(s)
	before := rewindMappedBefore(s, ckpt)
	total := 0
	for _, msg := range s.messages {
		if historyMappedMessage(msg) {
			total++
		}
	}
	var start, end int
	switch mode {
	case "from":
		start, end = before, total
	case "to":
		start, end = 0, before
	default:
		return nil
	}
	if end <= start {
		if mode == "to" {
			m.append(Message{Role: "system", Body: "Nothing to summarize before this checkpoint."})
		} else {
			m.append(Message{Role: "system", Body: "Nothing to summarize from this checkpoint."})
		}
		return nil
	}
	reqModel := s.model
	if i := strings.Index(reqModel, "/"); i >= 0 {
		reqModel = reqModel[i+1:]
	}
	client := openai.NewClient(p.BaseURL, p.APIKey)
	// No turn is running, so minting the durable id now is
	// safe — and it lets the "rewindSummarized" handler persist
	// the checkpoint right away instead of waiting for the next
	// turn's end (see manualCompact in compaction.go).
	if m.sessionStore != nil && !isDurableSessionID(s.id) {
		s.id = NewDurableSessionID()
	}
	s.busyPhase = "compacting"
	sessionID := s.id
	gen := m.agentGen[sessionID]
	return func() tea.Msg {
		_, summary, _, err := compactHistoryRange(context.Background(), client, reqModel, history, start, end)
		if err != nil {
			return agentEventMsg{ev: agentEvent{gen: gen, sessionID: sessionID, kind: "rewindSummaryError", err: err}}
		}
		// dropped == 0 cannot happen here (the range was
		// checked non-empty above), but the handler says so
		// instead of writing a checkpoint when it does.
		return agentEventMsg{ev: agentEvent{gen: gen, sessionID: sessionID, kind: "rewindSummarized", summary: summary, sumStart: start, sumEnd: end, sumKind: mode}}
	}
}

// rewindEscArmed reports whether the first Esc of an Esc Esc
// (model.go: the first press arms it, the second within 2 s
// opens /rewind) is still armed.
func (m Model) rewindEscArmed() bool {
	return !m.rewindEscAt.IsZero() && time.Since(m.rewindEscAt) < 2*time.Second
}

// rewindCheckpointLabel is a list row label: the checkpoint time
// and the first line of the user message that started the turn.
func rewindCheckpointLabel(ck rewindCheckpoint) string {
	text := strings.TrimSpace(ck.UserText)
	if text == "" {
		text = "Turn"
	}
	// First line only, truncated to fit the row.
	if i := strings.Index(text, "\n"); i >= 0 {
		text = text[:i]
	}
	if len([]rune(text)) > 48 {
		text = string([]rune(text)[:48]) + "…"
	}
	when := ck.Created.Format("15:04")
	if ck.Created.Format("2006-01-02") != time.Now().Format("2006-01-02") {
		when = ck.Created.Format("02 Jan 15:04")
	}
	return when + " · " + text
}

// rewindConfirmLines renders the confirmation dialog's body:
// the checkpoint, each file action (with its conflict warning),
// the uncovered files, the shell note, and what happens to the
// conversation. "code" restores the files without truncating;
// "conv" truncates without touching a file; "both" (and "") does
// both.
func rewindConfirmLines(plan *rewindPlan) []string {
	ck := plan.Checkpoint
	var lines []string
	switch plan.Mode {
	case "code":
		lines = append(lines, "Restore code to "+rewindCheckpointLabel(ck)+"?")
	case "conv":
		lines = append(lines, "Truncate the conversation to "+rewindCheckpointLabel(ck)+"?")
	default:
		lines = append(lines, "Rewind to "+rewindCheckpointLabel(ck)+"?")
	}
	lines = append(lines, "")
	if plan.Mode != "conv" {
		if len(plan.Actions) == 0 && len(plan.Uncovered) == 0 {
			lines = append(lines, "Nothing to restore — the turn changed no covered files.")
		}
		for _, a := range plan.Actions {
			verb := map[string]string{
				"restore":  "Restore",
				"remove":   "Delete",
				"recreate": "Recreate",
			}[a.Kind]
			line := verb + " " + a.Rel
			if a.Conflict {
				line += "  ⚠ " + a.Note
			}
			lines = append(lines, line)
		}
		for _, f := range plan.Uncovered {
			lines = append(lines, "Not restored: "+f.Rel+" ("+f.SkipReason+")")
		}
		if plan.ShellNote {
			lines = append(lines, "")
			lines = append(lines, "Note: this turn also ran shell commands — files they touched are not covered.")
		}
	}
	switch plan.Mode {
	case "code":
		lines = append(lines, "")
		lines = append(lines, "The conversation will not be truncated.")
	case "conv":
		lines = append(lines, "No files will be touched.")
		lines = append(lines, "")
		if plan.Drops > 0 {
			lines = append(lines, fmt.Sprintf("The conversation will be truncated to just after this turn's message (%d message(s) will be dropped).", plan.Drops))
		} else {
			lines = append(lines, "The conversation will be truncated to just after this turn's message.")
		}
	default:
		lines = append(lines, "")
		lines = append(lines, "The conversation will be truncated to just after this turn's message.")
	}
	return lines
}
