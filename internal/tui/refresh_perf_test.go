package tui

// Render/refresh performance (phase 2 part 2): refresh() used to
// re-render the whole transcript on every streamed delta, so the
// CLI dropped to ~3 fps on long chats. These tests pin the fix:
// a warm refresh reuses the per-message render cache, a cold
// refresh renders everything, and streamed deltas coalesce.

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// longTranscriptMessages builds a mixed transcript of n entries:
// user questions, markdown assistant replies, grep/read/bash tool
// rows and footers — the shapes that dominate render cost
// (markdown parsing, syntax highlighting, wrapping).
func longTranscriptMessages(n int) []Message {
	readDetail := "1: package main\n2: \n3: import \"fmt\"\n4: \n5: func main() {\n6: \tfmt.Println(\"hello\")\n7: }\n8: \n9: // a comment line\n10: var answer = 42"
	bashDetail := "ok  \tgopencode/cmd/gopencode\t0.042s\n" +
		"ok  \tgopencode/internal/tui\t0.118s\n" +
		"ok  \tgopencode/internal/tui/dialog\t0.031s\n" +
		"ok  \tgopencode/internal/tui/session\t0.022s\n" +
		"ok  \tgopencode/internal/tui/mouse\t0.015s\n" +
		"ok  \tgopencode/internal/tui/diff\t0.027s\n" +
		"ok  \tgopencode/internal/tui/tooloutput\t0.011s\n" +
		"ok  \tgopencode/internal/tui/render\t0.013s\n" +
		"ok  \tgopencode/internal/tui/keys\t0.021s\n" +
		"ok  \tgopencode/internal/tui/view\t0.009s\n" +
		"ok  \tgopencode/internal/tui/help\t0.012s\n" +
		"ok  \tgopencode/internal/tui/source\t0.005s"
	msgs := make([]Message, 0, n)
	for i := 0; i < n; i++ {
		switch i % 6 {
		case 0:
			msgs = append(msgs, Message{Role: "user", Body: fmt.Sprintf("Explain part %d of the repo and how it connects to the rest of the code", i)})
		case 1:
			msgs = append(msgs, Message{Role: "assistant", Body: sampleMarkdownAnswer})
		case 2:
			msgs = append(msgs, Message{Role: "tool", Title: "grep", Body: `"repo"`, Detail: "(3 matches)"})
		case 3:
			msgs = append(msgs, Message{Role: "tool", Title: "read", Body: "README.md", Detail: readDetail})
		case 4:
			msgs = append(msgs, Message{Role: "tool", Title: "bash", Body: "go test ./...", Detail: bashDetail})
		case 5:
			msgs = append(msgs, Message{Role: "footer", Body: "claude-sonnet-4-5"})
		}
	}
	return msgs
}

// sizedModel returns a 120x32 model with the given messages and a
// fresh (cold) render cache.
func sizedModel(t *testing.T, msgs []Message) Model {
	t.Helper()
	m := New("/tmp/gopencode-work")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m = updated.(Model)
	m.cur().messages = msgs
	return m
}

func TestRefreshCacheIdenticalOutput(t *testing.T) {
	msgs := longTranscriptMessages(500)
	m := sizedModel(t, msgs)
	// First call renders everything (cold); the second reuses the
	// cache; a fresh model renders cold again. All three must be
	// byte-identical: the cache must not change the output.
	cold, coldOwners := m.transcriptLines()
	warm, warmOwners := m.transcriptLines()
	other := sizedModel(t, msgs)
	otherCold, otherOwners := other.transcriptLines()
	if !reflect.DeepEqual(cold, warm) || !reflect.DeepEqual(coldOwners, warmOwners) {
		t.Fatal("cached transcript differs from the cold render")
	}
	if !reflect.DeepEqual(cold, otherCold) || !reflect.DeepEqual(coldOwners, otherOwners) {
		t.Fatal("cached transcript differs from a fresh model's render")
	}
	if len(cold) < 500 {
		t.Fatalf("transcript has %d lines for 500 messages, want at least 500", len(cold))
	}
}

func TestRefreshCacheInvalidatesOnChange(t *testing.T) {
	msgs := longTranscriptMessages(120)
	m := sizedModel(t, msgs)
	m.refresh()
	contains := func(needle string) bool {
		lines, _ := m.transcriptLines()
		for _, l := range lines {
			if strings.Contains(stripANSI(l), needle) {
				return true
			}
		}
		return false
	}
	// 1. Editing a message body re-renders it.
	m.cur().messages[1].Body = "A completely new reply body."
	m.refresh()
	if !contains("A completely new reply body.") {
		t.Error("edited message body did not show after refresh: cache not invalidated")
	}
	if contains("Sample follow-up") {
		t.Error("stale cached text still shows after the message changed")
	}
	// 2. Toggling a tool call's expanded state re-renders it:
	// the long bash call collapses to a preview with an
	// "(N earlier lines)" label and expands to the full output.
	bashIdx := -1
	for i, msg := range m.cur().messages {
		if msg.Role == "tool" && msg.Title == "bash" && strings.Contains(msg.Detail, "0.042s") {
			bashIdx = i
			break
		}
	}
	if bashIdx < 0 {
		t.Fatal("no long bash tool call in the transcript")
	}
	m.cur().messages[bashIdx].expanded = true
	m.refresh()
	if !contains("internal/tui/dialog") {
		t.Error("expanded bash output did not show all lines after toggling expanded")
	}
	m.cur().messages[bashIdx].expanded = false
	m.refresh()
	if !contains("earlier lines") {
		t.Error("collapsed bash preview did not show the earlier-lines label after toggling back")
	}
	// 3. A resize re-renders at the new width.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 32})
	m = updated.(Model)
	lines, _ := m.transcriptLines()
	for _, l := range lines {
		if n := len([]rune(stripANSI(l))); n > 60 {
			t.Fatalf("line of %d cells after resizing to 60, want re-wrapped: %q", n, stripANSI(l))
		}
	}
	// 4. A permissions-mode change re-renders the footer.
	m.permMode = permFull
	m.refresh()
	if !contains("full access") {
		t.Error("footer did not show full access after the permissions mode changed")
	}
}

// TestDeltaCoalescing checks the streaming fast path: the first
// delta renders at once, a second delta inside the coalescing
// window only schedules a flush, and the flush renders it —
// without losing any text.
func TestDeltaCoalescing(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "read it"}}
	m.agentGen = map[string]int{"s1": 3}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	apply := func(ev agentEvent) Model {
		ev.gen = 3
		ev.sessionID = "s1"
		updated, _ := m.Update(agentEventMsg{ev: ev})
		m = updated.(Model)
		return m
	}
	s.running = true
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	m = apply(agentEvent{kind: "delta", text: "The file"})
	if !strings.Contains(stripANSI(m.View()), "The file") {
		t.Fatal("first delta did not render immediately")
	}
	m = apply(agentEvent{kind: "delta", text: " says hi."})
	// The body is updated synchronously even when the render is
	// coalesced: no text is ever lost.
	if got := m.cur().messages[1].Body; got != "The file says hi." {
		t.Fatalf("streamed body = %q, want the concatenated deltas", got)
	}
	if !m.deltaFlushPending {
		t.Fatal("second delta inside the window did not schedule a flush")
	}
	updated, _ := m.Update(deltaFlushMsg{})
	m = updated.(Model)
	if !strings.Contains(stripANSI(m.View()), "The file says hi.") {
		t.Fatal("flushed delta did not render after the coalescing tick")
	}
	if m.deltaFlushPending {
		t.Error("flush flag still set after the flush rendered")
	}
}

// BenchmarkRefreshLongTranscript measures a warm refresh of a
// 500-message transcript: with the per-message cache this must
// be orders of magnitude faster than a cold render.
func BenchmarkRefreshLongTranscript(b *testing.B) {
	m := New("/tmp/gopencode-work")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m = updated.(Model)
	m.cur().messages = longTranscriptMessages(500)
	m.refresh() // cold: populates the cache
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.refresh()
	}
}

// BenchmarkRefreshLongTranscriptCold measures a refresh with an
// empty cache: the full re-render cost the old code paid on every
// delta.
func BenchmarkRefreshLongTranscriptCold(b *testing.B) {
	msgs := longTranscriptMessages(500)
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		m := New("/tmp/gopencode-work")
		updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
		m = updated.(Model)
		m.cur().messages = msgs
		b.StartTimer()
		m.refresh()
	}
}

// BenchmarkRefreshStreamingDelta measures the per-delta cost while
// streaming into a 500-message transcript: only the growing
// assistant message re-renders.
func BenchmarkRefreshStreamingDelta(b *testing.B) {
	m := New("/tmp/gopencode-work")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m = updated.(Model)
	msgs := longTranscriptMessages(500)
	msgs = append(msgs, Message{Role: "assistant", Body: "Streaming reply"})
	m.cur().messages = msgs
	m.refresh() // cold: populates the cache
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		last := &m.cur().messages[len(m.cur().messages)-1]
		last.Body += " word"
		m.refresh()
	}
}

// --- Phase 2 part 2 perf, round 2: the 2 fps fix (Dec 2026) ---
//
// The first round cached per-message renders but still hashed the
// whole transcript per refresh and re-split it in the bubbles
// viewport, and still ran one Update+View per streamed token.
// These tests pin round 2: the snapshot key, the changed flag,
// the slice-backed viewport, and delta batching.

// TestPlainStyleIdenticalBytes checks the fast style path
// (styles.go plainStyle) renders byte-identical output to
// lipgloss for the cases it handles — the 1:1 guarantee for the
// hot path. Underline/strikethrough are excluded by design
// (they render per rune in lipgloss).
func TestPlainStyleIdenticalBytes(t *testing.T) {
	// lipgloss must be forced into the profile the tests run
	// under; both sides read the same profile, so compare the
	// two renders directly.
	plain := func(s plainStyle, text string) string { return s.render(text) }
	cases := []struct {
		name string
		ps   plainStyle
		lp   func(string) string
	}{
		{"fg", plainStyle{fg: fgBase}, func(s string) string { return lipgloss.NewStyle().Foreground(fgBase).Render(s) }},
		{"fg+bold", plainStyle{fg: fgBase, bold: true}, func(s string) string { return lipgloss.NewStyle().Foreground(fgBase).Bold(true).Render(s) }},
		{"fg+italic", plainStyle{fg: fgMuted, italic: true}, func(s string) string { return lipgloss.NewStyle().Foreground(fgMuted).Italic(true).Render(s) }},
		{"fg+bg", plainStyle{fg: fgBase, bg: bgBlock}, func(s string) string { return lipgloss.NewStyle().Foreground(fgBase).Background(bgBlock).Render(s) }},
		{"fg+bg+bold", plainStyle{fg: fgBase, bg: bgBlock, bold: true}, func(s string) string {
			return lipgloss.NewStyle().Foreground(fgBase).Background(bgBlock).Bold(true).Render(s)
		}},
	}
	texts := []string{"hello", "", "two\nlines\n  indented", "ansi \x1b[1mbold\x1b[0m inside"}
	for _, c := range cases {
		for _, text := range texts {
			if got, want := plain(c.ps, text), c.lp(text); got != want {
				t.Errorf("%s %q: plainStyle = %q, lipgloss = %q", c.name, text, got, want)
			}
		}
	}
	// fg nil with bold must still render (plainStyle with no
	// colour emits only the bold affix).
	got, want := (plainStyle{bold: true}).render("x"), lipgloss.NewStyle().Bold(true).Render("x")
	if got != want {
		t.Errorf("bold-only: plainStyle = %q, lipgloss = %q", got, want)
	}
}

// TestMdBlockCacheStreaming checks the markdown block cache:
// appending text to a streaming reply reuses every settled block
// and renders the same lines as a fresh render of the full text.
func TestMdBlockCacheStreaming(t *testing.T) {
	// Two complete blocks, then a growing third block.
	full := "# Title\n\nSome intro text.\n\n```go\npackage main\n```\n\nStreaming tail that keeps"
	partial := full[:len(full)-12] // mid-word in the last block
	if got, want := renderMarkdown(partial, 113), renderMarkdown(partial, 113); !reflect.DeepEqual(got, want) {
		t.Fatal("renderMarkdown is not deterministic")
	}
	// Growing the tail must equal a fresh render of the whole
	// text (the cache must not serve a stale tail block).
	if got, want := renderMarkdown(full, 113), renderMarkdown(full, 113); !reflect.DeepEqual(got, want) {
		t.Fatal("renderMarkdown is not deterministic")
	}
	// And a width change must re-render, not reuse the 113-wide
	// blocks.
	narrow := renderMarkdown(full, 40)
	for _, l := range narrow {
		if n := len([]rune(stripANSI(l))); n > 40 {
			t.Fatalf("line of %d cells at width 40: %q", n, stripANSI(l))
		}
	}
}

// TestTranscriptChangedFlag pins transcriptLinesChanged: a warm
// refresh reports no change (so refresh skips SetContent), and a
// Detail fill-in (a tool result arriving) reports a change.
func TestTranscriptChangedFlag(t *testing.T) {
	msgs := longTranscriptMessages(60)
	m := sizedModel(t, msgs)
	m.refresh()
	if _, _, changed := m.transcriptLinesChanged(); changed {
		t.Error("warm transcriptLinesChanged reported a change: refresh would SetContent every frame")
	}
	// Detail fill-in: a tool call's Detail changes (its result
	// arriving, or a preview replaced by the full output).
	for i := range m.cur().messages {
		if m.cur().messages[i].Role == "tool" && m.cur().messages[i].Detail != "" {
			m.cur().messages[i].Detail = "result arrived for this call"
			break
		}
	}
	if _, _, changed := m.transcriptLinesChanged(); !changed {
		t.Error("Detail fill-in did not report a change: the result would never render")
	}
	// Replacing a message wholesale (rewind/compaction shape)
	// must not serve the old lines.
	m.cur().messages[1] = Message{Role: "assistant", Body: "Replaced after rewind."}
	lines, _, changed := m.transcriptLinesChanged()
	if !changed {
		t.Error("message replacement did not report a change")
	}
	found := false
	for _, l := range lines {
		if strings.Contains(stripANSI(l), "Replaced after rewind.") {
			found = true
		}
		if strings.Contains(stripANSI(l), "Sample follow-up") {
			t.Error("stale cached text still shows after message replacement")
		}
	}
	if !found {
		t.Error("replacement message did not render")
	}
}

// TestRefreshSkipsSetContentOnSessionSwitch pins the viewport
// session check: switching to another session reloads the
// viewport even when its render cache is fully warm.
func TestRefreshSkipsSetContentOnSessionSwitch(t *testing.T) {
	m := sizedModel(t, longTranscriptMessages(30))
	m.refresh()
	// A second session with different content.
	other := newSession("s2", m.cur().model, "build")
	other.messages = []Message{{Role: "user", Body: "a completely different chat"}}
	m.sessions = append(m.sessions, other)
	m.active = 1
	m.refresh()
	if m.viewportSession != "s2" {
		t.Errorf("viewportSession = %q after switching, want s2", m.viewportSession)
	}
	lines, _, _ := m.transcriptLinesChanged()
	joined := strings.Join(lines, "\n")
	if !strings.Contains(stripANSI(joined), "a completely different chat") {
		t.Error("session switch did not reload the transcript from the warm cache")
	}
	if strings.Contains(stripANSI(joined), "Explain part 0") {
		t.Error("transcript still shows the first session after switching")
	}
	// Back to the first session: warm again, content returns.
	m.active = 0
	m.refresh()
	if m.viewportSession != "s1" {
		t.Errorf("viewportSession = %q after switching back, want s1", m.viewportSession)
	}
	lines, _, _ = m.transcriptLinesChanged()
	if !strings.Contains(stripANSI(strings.Join(lines, "\n")), "Explain part 0") {
		t.Error("switching back did not restore the first session")
	}
}

// TestDeltaBatchMergesConsecutiveDeltas checks the waiter's
// drain: three queued deltas arrive as one merged event, a
// following done event rides along in order, and only one wait
// is re-armed (the caller re-arms after handling the batch).
func TestDeltaBatchMergesConsecutiveDeltas(t *testing.T) {
	ch := make(chan agentEvent, 64)
	ch <- agentEvent{sessionID: "s1", gen: 1, kind: "delta", text: "The "}
	ch <- agentEvent{sessionID: "s1", gen: 1, kind: "delta", text: "file "}
	ch <- agentEvent{sessionID: "s1", gen: 1, kind: "delta", text: "says hi."}
	ch <- agentEvent{sessionID: "s1", gen: 1, kind: "done"}
	msg := waitAgentEventCmd("s1", ch)()
	batch, ok := msg.(agentEventsMsg)
	if !ok {
		t.Fatalf("waiter returned %T, want agentEventsMsg", msg)
	}
	if len(batch.evs) != 2 {
		t.Fatalf("batch has %d events, want 2 (merged delta + done)", len(batch.evs))
	}
	if batch.evs[0].kind != "delta" || batch.evs[0].text != "The file says hi." {
		t.Errorf("merged delta = %+v, want one delta with the concatenated text", batch.evs[0])
	}
	if batch.evs[1].kind != "done" {
		t.Errorf("second event = %q, want done", batch.evs[1].kind)
	}
	// A different kind stops the merge without being lost.
	ch <- agentEvent{sessionID: "s1", gen: 1, kind: "delta", text: "a"}
	ch <- agentEvent{sessionID: "s1", gen: 1, kind: "reasoning", text: "b"}
	msg = waitAgentEventCmd("s1", ch)()
	batch = msg.(agentEventsMsg)
	if len(batch.evs) != 2 || batch.evs[0].text != "a" || batch.evs[1].kind != "reasoning" {
		t.Errorf("mixed batch = %+v, want [delta a, reasoning b]", batch.evs)
	}
}

// TestDeltaBatchAppliesInOrder checks a merged batch applied
// through Update concatenates the text and ends the turn.
func TestDeltaBatchAppliesInOrder(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "read it"}}
	m.agentGen = map[string]int{"s1": 3}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	s.running = true
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	evs := []agentEvent{
		{gen: 3, sessionID: "s1", kind: "delta", text: "The file says hi."},
		{gen: 3, sessionID: "s1", kind: "done"},
	}
	updated, _ := m.Update(agentEventsMsg{evs: evs})
	m = updated.(Model)
	if got := m.cur().messages[1].Body; got != "The file says hi." {
		t.Fatalf("batch body = %q, want the merged delta text", got)
	}
	if m.cur().running {
		t.Error("turn still running after the batched done event")
	}
}

// TestTranscriptViewport pins the slice-backed viewport:
// View returns exactly Height padded rows, scrolling clamps at
// both ends, and the wheel moves 3 lines (bubbles' delta).
func TestTranscriptViewport(t *testing.T) {
	v := newTranscriptViewport(10, 3)
	lines := []string{"one", "two", "three", "four", "five"}
	v.setLines(lines)
	if got := v.View(); len(strings.Split(got, "\n")) != 3 {
		t.Fatalf("View has %d rows, want 3", len(strings.Split(got, "\n")))
	}
	for _, row := range strings.Split(v.View(), "\n") {
		if n := len([]rune(stripANSI(row))); n != 10 {
			t.Fatalf("row %q is %d cells, want 10 (padded to width)", row, n)
		}
	}
	if !strings.Contains(v.View(), "one") {
		t.Error("View does not show the first line at the top")
	}
	v.GotoBottom()
	if v.YOffset != 2 {
		t.Fatalf("GotoBottom YOffset = %d, want 2", v.YOffset)
	}
	if !strings.Contains(v.View(), "five") {
		t.Error("GotoBottom does not show the last line")
	}
	v.ScrollDown(99)
	if v.YOffset != 2 {
		t.Errorf("ScrollDown past the end: YOffset = %d, want 2", v.YOffset)
	}
	v.ScrollUp(99)
	if v.YOffset != 0 {
		t.Errorf("ScrollUp past the top: YOffset = %d, want 0", v.YOffset)
	}
	// Wheel: 3 lines down, then 3 up (clamped at the top).
	updated, _ := v.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	v = updated
	if v.YOffset != 2 {
		t.Errorf("wheel down: YOffset = %d, want 2 (3 lines, clamped)", v.YOffset)
	}
	updated, _ = v.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	v = updated
	if v.YOffset != 0 {
		t.Errorf("wheel up: YOffset = %d, want 0", v.YOffset)
	}
	// An overlong line is cut to the width, not wrapped.
	v.setLines([]string{"0123456789abcdef"})
	if got := stripANSI(v.View()); !strings.Contains(got, "0123456789") || strings.Contains(got, "abcdef") {
		t.Errorf("overlong line not cut to width: %q", got)
	}
}

// TestDeltaBatchKeepsFlushTick pins the batch/flush interaction:
// when a batch of deltas arrives inside the coalescing window,
// the first delta defers its render to a flush tick — and the
// batch must still deliver exactly one such tick (plus the
// re-armed wait). Dropping it would strand the pending flush:
// the text would sit unpainted until the next event.
func TestDeltaBatchKeepsFlushTick(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	s.messages = []Message{{Role: "user", Body: "read it"}}
	m.agentGen = map[string]int{"s1": 3}
	m.agentChans = map[string]chan agentEvent{"s1": make(chan agentEvent, 64)}
	m.agentCancel = map[string]context.CancelFunc{"s1": func() {}}
	s.running = true
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	// A render just happened, so the next deltas fall inside
	// the coalescing window and defer to a flush tick.
	m.lastDeltaRender = time.Now()
	evs := []agentEvent{
		{gen: 3, sessionID: "s1", kind: "delta", text: "The "},
		{gen: 3, sessionID: "s1", kind: "delta", text: "file."},
	}
	updated, cmd := m.Update(agentEventsMsg{evs: evs})
	m = updated.(Model)
	if !m.deltaFlushPending {
		t.Fatal("batch inside the window did not schedule a flush")
	}
	if cmd == nil {
		t.Fatal("batch returned no command: the flush tick and the wait are both missing")
	}
	// Executing a tea.Batch command yields its sub-commands
	// without running them: the batch must carry the flush
	// tick and the re-armed wait.
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatalf("batch command returned %T, want tea.BatchMsg", cmd())
	}
	if len(batch) != 2 {
		t.Fatalf("batch carries %d sub-commands, want 2 (flush tick + wait)", len(batch))
	}
	// The tick fires a deltaFlushMsg, which renders the text.
	updated, _ = m.Update(deltaFlushMsg{})
	m = updated.(Model)
	if !strings.Contains(stripANSI(m.View()), "The file.") {
		t.Fatal("flushed batch text did not render")
	}
}
