package tui

import (
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"
)

// colorHex renders a color as #RRGGBB for assertions.
func colorHex(c color.Color) string {
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02X%02X%02X", r>>8, g>>8, b>>8)
}

// --- thinking design (ocd transcript.rs) ------------------------------------

// TestThinkingWarn60IsTintedAmber: warn60 is tint(background.base,
// warning.base, 0.6) — the #F5A742 amber pulled 60% towards the
// #080808 background — computed by the tint port, not eyeballed.
func TestThinkingWarn60IsTintedAmber(t *testing.T) {
	got := colorHex(thinkingWarn60)
	if got != "#96672B" {
		t.Errorf("thinkingWarn60 = %q, want #96672B (tint #080808 → #F5A742 at 0.6)", got)
	}
	// tint() itself: the endpoints and the midpoint.
	if got := colorHex(tintColor(bgBase, warningFG, 0)); got != "#080808" {
		t.Errorf("tint(…, 0) = %q, want the base #080808", got)
	}
	if got := colorHex(tintColor(bgBase, warningFG, 1)); got != "#F5A742" {
		t.Errorf("tint(…, 1) = %q, want the overlay #F5A742", got)
	}
}

func TestFormatThinkDurationMatchesOcd(t *testing.T) {
	cases := map[time.Duration]string{
		0:                       "0ms",
		500 * time.Millisecond:  "500ms",
		2400 * time.Millisecond: "2.4s",
		140 * time.Second:       "2m 20s",
		61 * time.Second:        "1m 1s",
		3661 * time.Second:      "1h 1m",
		25 * time.Hour:          "1d 1h",
	}
	for d, want := range cases {
		if got := formatThinkDuration(d); got != want {
			t.Errorf("formatThinkDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestReasoningTitle(t *testing.T) {
	if got := reasoningTitle("**Plan de la landing**\n\nEl usuario quiere…"); got != "Plan de la landing" {
		t.Errorf("reasoningTitle = %q, want the bold lead paragraph", got)
	}
	if got := reasoningTitle("El usuario quiere una landing."); got != "" {
		t.Errorf("reasoningTitle without a bold lead = %q, want empty", got)
	}
	if got := reasoningTitle("**Solo el título**"); got != "Solo el título" {
		t.Errorf("reasoningTitle at end of text = %q, want the title", got)
	}
}

// thinkingModel returns a model with the Thinking setting on the
// given value ("hide" is the default, like ocd).
func thinkingModel(value string) *Model {
	m := &Model{settings: defaultSettings()}
	for i := range m.settings {
		if m.settings[i].section == "Session" && m.settings[i].title == "Thinking" {
			for j, v := range m.settings[i].values {
				if v == value {
					m.settings[i].idx = j
				}
			}
		}
	}
	return m
}

func thinkMsg(body string, start, end time.Time, expanded bool) Message {
	return Message{Role: "thinking", Body: body, expanded: expanded, thinkStarted: start, thinkEnded: end}
}

func stripThinking(t *testing.T, rows []string) string {
	t.Helper()
	return stripANSI(strings.Join(rows, "\n"))
}

// TestThinkingCollapsedRow: the default ("hide") collapses a
// finished thought to one warn60 row, with the bar-less "+ Thought
// · <duración>" label — not the old grey "Thinking".
func TestThinkingCollapsedRow(t *testing.T) {
	m := thinkingModel("hide")
	start := time.Now().Add(-140 * time.Second)
	msg := thinkMsg("El usuario quiere una landing.", start, start.Add(140*time.Second), false)
	rows := m.renderMessage(msg, 116, "build")
	if plain := stripThinking(t, rows); plain != "   + Thought · 2m 20s" {
		t.Errorf("collapsed thinking = %q, want %q", plain, "   + Thought · 2m 20s")
	}
	if !strings.Contains(rows[0], "\x1b[") {
		t.Error("collapsed row has no ANSI styling (want the warn60 colour)")
	}
	// Without timestamps the row shows no duration, like ocd's
	// unwrap_or_default (a restored session keeps no times).
	rows = m.renderMessage(thinkMsg("Algo.", time.Time{}, time.Time{}, false), 116, "build")
	if plain := stripThinking(t, rows); plain != "   + Thought" {
		t.Errorf("collapsed thinking without times = %q, want %q", plain, "   + Thought")
	}
}

// TestThinkingGroupedSteps: a run of consecutive thoughts groups
// into ONE row with the step count and the summed duration.
func TestThinkingGroupedSteps(t *testing.T) {
	m := thinkingModel("hide")
	start := time.Now()
	msgs := []Message{
		thinkMsg("Primero.", start, start.Add(2*time.Second), false),
		thinkMsg("Después.", start.Add(3*time.Second), start.Add(4*time.Second), false),
	}
	rows := m.renderThinkingGroup(msgs, 116)
	if plain := stripThinking(t, rows); plain != "   + Thought · 2 steps · 3.0s" {
		t.Errorf("grouped thinking = %q, want %q", plain, "   + Thought · 2 steps · 3.0s")
	}
}

// TestThinkingCollapsedWithoutTimes: a collapsed thought with no
// timestamps (a restored session keeps none) still draws its row,
// just without a duration — like ocd's unwrap_or_default.
func TestThinkingCollapsedWithoutTimes(t *testing.T) {
	m := thinkingModel("hide")
	rows := m.renderMessage(thinkMsg("Algo.", time.Time{}, time.Time{}, false), 116, "build")
	if plain := stripThinking(t, rows); plain != "   + Thought" {
		t.Errorf("collapsed thinking without times = %q, want %q", plain, "   + Thought")
	}
}

// TestThinkingLiveRow: while streaming, expanded, the row is the
// spinner + "Thinking" (or "Thinking: <título>") in the base text
// colour, with the muted markdown body below, every line
// bar-prefixed.
func TestThinkingLiveRow(t *testing.T) {
	m := thinkingModel("hide")
	rows := m.renderMessage(thinkMsg("**Plan de la landing**\n\nVoy a crear un archivo.", time.Now(), time.Time{}, true), 116, "build")
	plain := stripThinking(t, rows)
	if !strings.Contains(plain, "Thinking: Plan de la landing") {
		t.Errorf("live thinking rows:\n%s\nwant a 'Thinking: Plan de la landing' row", plain)
	}
	if !strings.Contains(plain, "┃") {
		t.Errorf("live thinking rows:\n%s\nwant the ┃ bar on the body lines", plain)
	}
	for _, row := range rows[1:] {
		if !strings.Contains(stripANSI(row), "┃") {
			t.Errorf("live thinking row %q has no bar", stripANSI(row))
		}
	}
}

// TestThinkingExpandedRow: a finished, expanded thought shows
// "- Thinking: <título>" plus the body with bars.
func TestThinkingExpandedRow(t *testing.T) {
	m := thinkingModel("hide")
	start := time.Now().Add(-3 * time.Second)
	rows := m.renderMessage(thinkMsg("**Plan de la landing**\n\nVoy a crear un archivo.", start, start.Add(3*time.Second), true), 116, "build")
	plain := stripThinking(t, rows)
	if !strings.Contains(plain, "- Thinking: Plan de la landing") {
		t.Errorf("expanded thinking rows:\n%s\nwant a '- Thinking: Plan de la landing' row", plain)
	}
	if !strings.Contains(plain, "┃") {
		t.Errorf("expanded thinking rows:\n%s\nwant the ┃ bar", plain)
	}
}

// TestThinkingShowMode: with Thinking on "show" each part renders
// on its own — warn60 header "Thought: <duración>" with the bar,
// blank bar line, muted body with bars.
func TestThinkingShowMode(t *testing.T) {
	m := thinkingModel("show")
	start := time.Now().Add(-2400 * time.Millisecond)
	rows := m.renderMessage(thinkMsg("Voy a crear **landing.html**.", start, start.Add(2400*time.Millisecond), true), 116, "build")
	plain := stripThinking(t, rows)
	if !strings.Contains(plain, "┃ Thought: 2.4s") {
		t.Errorf("show-mode thinking rows:\n%s\nwant a '┃ Thought: 2.4s' header", plain)
	}
	if !strings.Contains(plain, "landing.html") {
		t.Errorf("show-mode thinking rows:\n%s\nwant the body", plain)
	}
	// Collapsed in show mode: the header alone, no body.
	rows = m.renderMessage(thinkMsg("Voy a crear **landing.html**.", start, start.Add(2400*time.Millisecond), false), 116, "build")
	if plain := stripThinking(t, rows); plain != "   ┃ Thought: 2.4s" {
		t.Errorf("show-mode collapsed thinking = %q, want the header alone", plain)
	}
	// Live in show mode: spinner + " Thinking" header.
	rows = m.renderMessage(thinkMsg("Voy a crear…", time.Now(), time.Time{}, true), 116, "build")
	if plain := stripThinking(t, rows); !strings.Contains(plain, "┃ "+m.spinnerGlyph()+" Thinking") {
		t.Errorf("show-mode live thinking = %q, want a spinner 'Thinking' header", plain)
	}
}

// TestThinkingBodyIsMutedMarkdownWithoutLinks: the body renders
// markdown (bold stays bold) with every group in muted grey, and
// a link keeps only its label — no URL, no underline, no link
// colour.
func TestThinkingBodyIsMutedMarkdownWithoutLinks(t *testing.T) {
	m := thinkingModel("show")
	start := time.Now().Add(-time.Second)
	msg := thinkMsg("Ver [la doc](https://example.com) y **esto**.", start, start.Add(time.Second), true)
	rows := m.renderMessage(msg, 116, "build")
	joined := strings.Join(rows, "\n")
	if strings.Contains(joined, "example.com") {
		t.Errorf("thinking body keeps the link URL:\n%s", stripThinking(t, rows))
	}
	if strings.Contains(joined, "[4m") || strings.Contains(joined, "[4;") || strings.Contains(joined, ";4;") || strings.Contains(joined, ";4m") {
		t.Errorf("thinking body has underlined text (a link?):\n%s", stripThinking(t, rows))
	}
	if !strings.Contains(stripThinking(t, rows), "la doc") {
		t.Errorf("thinking body lost the link label:\n%s", stripThinking(t, rows))
	}
	// The body text is muted grey (#808080 = SGR 38;2;128;128;128).
	if !strings.Contains(joined, "38;2;128;128;128") {
		t.Errorf("thinking body is not muted grey:\n%s", stripThinking(t, rows))
	}
}

// TestThinkingTimestamps: the agent loop stamps the start when the
// thinking message opens and the end when its reasoning stops, so
// the collapsed row carries the real duration.
func TestThinkingTimestamps(t *testing.T) {
	m := tempConfigModel(t)
	s := m.cur()
	m.appendToSession(s, Message{Role: "user", Body: "Crea una landing"})
	m.appendToSession(s, Message{Role: "assistant", Body: ""})
	ev := func(kind, text string) agentEvent {
		return agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: kind, text: text}
	}
	m.handleAgentEvent(ev("reasoning", "Voy a crear "))
	if live := liveThinkingMessage(s); live == nil || live.thinkStarted.IsZero() {
		t.Fatal("thinking message has no start timestamp")
	}
	if live := liveThinkingMessage(s); !live.thinkEnded.IsZero() {
		t.Error("thinking message already has an end timestamp while streaming")
	}
	time.Sleep(5 * time.Millisecond) // so the measured duration is positive
	m.handleAgentEvent(ev("delta", "Listo."))
	if live := liveThinkingMessage(s); live == nil || live.thinkEnded.IsZero() {
		t.Error("first text did not end the reasoning (duration would run to the turn end)")
	}
	m.handleAgentEvent(agentEvent{gen: m.agentGen[s.id], sessionID: s.id, kind: "done", text: "Listo."})
	s = m.cur()
	for i := range s.messages {
		if s.messages[i].Role == "thinking" {
			if s.messages[i].expanded {
				t.Error("thinking message is still expanded after the turn ended")
			}
			if s.messages[i].thinkDuration() <= 0 {
				t.Error("thinking message has no positive duration after the turn ended")
			}
			plain := stripThinking(t, m.renderMessage(s.messages[i], 116, "build"))
			if !strings.HasPrefix(plain, "   + Thought · ") {
				t.Errorf("collapsed thinking after a turn = %q, want '+ Thought · <dur>'", plain)
			}
		}
	}
}
