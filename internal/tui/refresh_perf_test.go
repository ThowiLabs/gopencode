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
