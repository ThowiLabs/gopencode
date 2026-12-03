package tui

// Background shell jobs (wave 5, piece 3): opencode's shell
// timeout behaviour (tool/plugin/shell.ts).
//
// In opencode a command that outlives its timeout is NOT killed:
// it moves to the background — the shell session keeps running
// it, the tool returns "Command moved to the background (shell
// ID: …)" with the instruction not to poll, and the session is
// notified when the command finishes (session/background.ts,
// background-result.ts). A command can also be started in the
// background outright (the shell tool's `background` argument).
//
// Gopencode mirrors that with one persistent shell per job: when
// run() times out (tools.go) the shell is detached — it keeps
// running the command, a collector goroutine drains its output
// until the end marker, and the job lands here. The next shell
// command of the turn starts a fresh shell, so the backgrounded
// one never blocks the turn and the persistent shell is never
// destroyed mid-command. The registry outlives the turn that
// created the jobs (the Model owns it), so a job that finishes
// after its turn ended still reports, and /background lists it.

import (
	"fmt"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// backgroundJob is one shell command running (or run) in the
// background. Output is collected by the shell's collector
// goroutine (tools.go) under mu; done is set once, when the end
// marker arrives or the shell dies.
type backgroundJob struct {
	id        string // "shell-1", the id the model is told
	command   string
	sessionID string // session the completion notice belongs to
	started   time.Time
	reg       *backgroundRegistry // registry to wake on completion
	mu        sync.Mutex
	output    []string
	truncated bool
	done      bool
	exitCode  int
	err       error
}

// status is "running" or "done (exit N)".
func (j *backgroundJob) status() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.done {
		return "running"
	}
	if j.err != nil {
		return "done (shell exited)"
	}
	return fmt.Sprintf("done (exit %d)", j.exitCode)
}

// result snapshots the collected output, exit code and error.
func (j *backgroundJob) result() (out string, code int, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return strings.Join(j.output, "\n"), j.exitCode, j.err
}

// isDone reports whether the command finished.
func (j *backgroundJob) isDone() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.done
}

// backgroundRegistry holds the background jobs of all sessions.
// The Model owns one registry (Model.bgJobs); executors share it
// through realToolExecutor.bg, so jobs survive the turn that
// created them. notify carries each job once, when it completes,
// for the watcher command below.
type backgroundRegistry struct {
	mu     sync.Mutex
	jobs   map[string]*backgroundJob
	order  []string
	seq    int
	notify chan *backgroundJob
}

func newBackgroundRegistry() *backgroundRegistry {
	return &backgroundRegistry{
		jobs:   map[string]*backgroundJob{},
		notify: make(chan *backgroundJob, 16),
	}
}

// add registers a new job for command in sessionID and returns
// it (not started: the caller hands it to the shell collector).
func (r *backgroundRegistry) add(command, sessionID string) *backgroundJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	j := &backgroundJob{
		id:        fmt.Sprintf("shell-%d", r.seq),
		command:   command,
		sessionID: sessionID,
		started:   time.Now(),
		reg:       r,
	}
	r.jobs[j.id] = j
	r.order = append(r.order, j.id)
	return j
}

// list returns the jobs of one session, oldest first.
func (r *backgroundRegistry) list(sessionID string) []*backgroundJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*backgroundJob
	for _, id := range r.order {
		if j := r.jobs[id]; j.sessionID == sessionID {
			out = append(out, j)
		}
	}
	return out
}

// renameSession moves a session's jobs to its new id (the
// session id migration in persistSession, below, renames a
// legacy "s1" id to a durable "ses_…" id at the first save: jobs
// created during that turn still carry the old id).
func (r *backgroundRegistry) renameSession(oldID, newID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range r.jobs {
		j.mu.Lock()
		if j.sessionID == oldID {
			j.sessionID = newID
		}
		j.mu.Unlock()
	}
}
// complete marks the job done and wakes the watcher (once: the
// collector calls it exactly when the marker arrives or the
// shell dies).
func (r *backgroundRegistry) complete(j *backgroundJob) {
	select {
	case r.notify <- j:
	default:
		// The watcher is re-armed per completion, so the
		// channel drains; a full buffer only drops the wakeup
		// (the job is still listed by /background).
	}
}

// backgroundDoneMsg is what the watcher command returns when a
// job finishes: Update appends the completion notice to the
// job's session transcript and re-arms the watcher.
type backgroundDoneMsg struct {
	job *backgroundJob
}

// backgroundWatcherCmd waits for the next job completion. It is
// armed from Init and re-armed by Update on every completion, so
// at most one watcher is ever waiting.
func backgroundWatcherCmd(reg *backgroundRegistry) tea.Cmd {
	if reg == nil {
		return nil
	}
	return func() tea.Msg {
		if job, ok := <-reg.notify; ok {
			return backgroundDoneMsg{job: job}
		}
		return nil
	}
}

// backgroundInstruction is opencode's BACKGROUND_INSTRUCTION
// (tool/plugin/shell.ts): the model is told it will be notified
// and must not poll for the result.
const backgroundInstruction = "You will be notified automatically when the command finishes. The notification will include the command's output. Unless the user explicitly asks otherwise, DO NOT poll for completion, even if you need the final result to continue. Repeatedly sleeping and reading or searching the output file is polling, not useful work. You may read the current output if it lets you do useful work now, but do not repeatedly check it while waiting for the command to finish. Keep working on anything that does not depend on the result. If you have nothing else to do, end your response; you will be resumed automatically when the command finishes."

// backgroundNotice is the tool result of a call whose command
// moved to the background (opencode's backgroundText +
// BACKGROUND_INSTRUCTION): the shell id, what happened, and the
// no-poll instruction. timeout is 0 for a command started in the
// background outright. outSoFar is the output collected before
// the timeout, when there is any.
func backgroundNotice(j *backgroundJob, timeout time.Duration, outSoFar string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Command moved to the background (shell ID: %s).", j.id)
	b.WriteString("\n\n")
	if timeout > 0 {
		fmt.Fprintf(&b, "The command did not finish within its timeout of %s and was moved to the background. Do not start another copy while it is running.", timeout)
	} else {
		b.WriteString("The command is running in the background. Do not start another copy while it is running.")
	}
	if outSoFar != "" {
		b.WriteString("\n\nOutput so far:\n" + outSoFar)
	}
	b.WriteString("\n\n" + backgroundInstruction)
	return b.String()
}

// backgroundOutputText renders a job's collected output for a
// transcript notice, capped at maxLines (with a note when more
// was collected).
func backgroundOutputText(j *backgroundJob, maxLines int) string {
	out, _, _ := j.result()
	if out == "" {
		return "(no output)"
	}
	lines := strings.Split(out, "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], fmt.Sprintf("... (%d more lines, see /background)", len(lines)-maxLines))
	}
	return strings.Join(lines, "\n")
}

// backgroundListText renders the current session's background
// jobs for /background: one block per job with its id, status,
// command and collected output (capped).
func (m *Model) backgroundListText() string {
	if m.bgJobs == nil || m.cur() == nil {
		return "No background shell commands."
	}
	jobs := m.bgJobs.list(m.cur().id)
	if len(jobs) == 0 {
		return "No background shell commands."
	}
	var b strings.Builder
	for i, j := range jobs {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "%s · %s · %s", j.id, j.status(), firstLine(j.command))
		b.WriteString("\n" + backgroundOutputText(j, 60))
	}
	return b.String()
}
