package tui

import (
	"fmt"
	"hash/fnv"
	"image/color"
	"regexp"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
)

// The thinking block, copied from the real ocd TUI
// (crates/oc-tui/src/ui/transcript.rs, Content::Reasoning in
// render_part + GroupKind::Reasoning in group_lines, theme
// color.rs tint, util locale::duration):
//
//   - every line of the block carries a left bar "┃" at pad 3,
//     in dec(background.base) — one hue-scale step above the
//     near-black background, i.e. the panel tone;
//   - the header is warn60, the warning amber pulled 60% towards
//     the background: tint(background.base,
//     text.feedback.warning.base, 0.6);
//   - while streaming the header is "<spinner> Thinking", done it
//     is "Thought" or "Thought: <duración>" with the real
//     duration;
//   - the default (thinking "hide") groups a turn's reasoning
//     into ONE collapsible row: "+ Thought · <duración>"
//     (warn60, " · N steps" when the turn thought more than
//     once), "- Thinking: <título>" when expanded (warning base
//     when completed, text base while streaming), and nothing at
//     all while streaming unexpanded — the status strip already
//     says "Thinking…";
//   - the body is markdown with the foreground forced to muted
//     in every group and no links ("thinking stays plain").
//
// The title is ocd's reasoning_title: a leading "**…**" paragraph.
// Durations use ocd's locale::duration ("500ms", "2.4s", "2m 20s").

// tintColor ports ocd theme/color.rs tint(): a linear mix of base
// towards overlay by t, per channel, rounded and clamped.
// Channels come from color.Color's 16-bit RGBA, as 0..1 floats,
// exactly like ocd's Rgba::floats().
func tintColor(base, overlay color.Color, t float64) color.Color {
	br, bg, bb, _ := base.RGBA()
	or, og, ob, _ := overlay.RGBA()
	mix := func(b, o uint32) int {
		bf := float64(b>>8) / 255
		of := float64(o>>8) / 255
		v := (bf + (of-bf)*t) * 255
		if v < 0 {
			v = 0
		}
		if v > 255 {
			v = 255
		}
		return int(v + 0.5)
	}
	return lipgloss.Color(fmt.Sprintf("#%02X%02X%02X", mix(br, or), mix(bg, og), mix(bb, ob)))
}

// thinkingWarn60 is ocd's warn60: tint(background.base,
// text.feedback.warning.base, 0.6). background.base is the
// near-black #080808 (bgBase) and the warning base is the amber
// #F5A742 (warningFG); computed, not eyeballed — #96672B.
var thinkingWarn60 = tintColor(bgBase, warningFG, 0.6)

// thinkingBarColor is the bar of the thinking block: ocd renders
// it in dec(background.base) — Theme::dec steps one hue-scale
// position down (800 → 700, the panel tone). gopencode's
// measured panel tone is #202020 (bgRaised); the grouped
// children's bar is dec(background.raised.base), one step above
// the #141414 block tone, which lands on the same #202020.
var thinkingBarColor = bgRaised

func thinkingBarSeg() string {
	return lipgloss.NewStyle().Foreground(thinkingBarColor).Render("┃")
}

func thinkingWarn60Text(s string) string {
	return lipgloss.NewStyle().Foreground(thinkingWarn60).Render(s)
}

// formatThinkDuration ports ocd util locale::duration.
func formatThinkDuration(d time.Duration) string {
	ms := d.Milliseconds()
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	if ms < 3_600_000 {
		return fmt.Sprintf("%dm %ds", ms/60_000, (ms%60_000)/1000)
	}
	if ms < 86_400_000 {
		return fmt.Sprintf("%dh %dm", ms/3_600_000, (ms%3_600_000)/60_000)
	}
	return fmt.Sprintf("%dd %dh", ms/86_400_000, (ms%86_400_000)/3_600_000)
}

// reasoningTitle ports ocd transcript.rs reasoning_title: the
// leading "**…**" paragraph of the reasoning, "" when there is
// none (the row then just says "Thinking" / "Thought").
var reasoningTitleRe = regexp.MustCompile(`^\*\*([^\*\n]+)\*\*(?:\r?\n\r?\n|$)`)

func reasoningTitle(text string) string {
	m := reasoningTitleRe.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

// reasoningContent ports ocd transcript.rs reasoning_content: one
// "[REDACTED]" stripped, trimmed.
func reasoningContent(text string) string {
	return strings.TrimSpace(strings.Replace(text, "[REDACTED]", "", 1))
}

// thinkDuration is the reasoning's wall time, 0 when unknown
// (a restored session keeps no timestamps — the store has none —
// so its rows show no duration, like ocd's unwrap_or_default).
func (msg Message) thinkDuration() time.Duration {
	if msg.thinkStarted.IsZero() || msg.thinkEnded.IsZero() {
		return 0
	}
	d := msg.thinkEnded.Sub(msg.thinkStarted)
	if d < 0 {
		return 0
	}
	return d
}

// thinkDone reports whether the reasoning finished: a collapsed
// thinking message belongs to a finished turn (collapseThinking
// runs at every turn end), a live one is still expanded. The
// collapsed state is the done signal, the end timestamp is only
// the duration source.
func (msg Message) thinkDone() bool {
	return !msg.expanded || !msg.thinkEnded.IsZero()
}

// thinkingGroupKey fingerprints a run of thinking messages for
// the transcript render cache: every member's render key (body,
// times, expanded, spinner frame) plus the width and mode.
func (m *Model) thinkingGroupKey(msgs []Message, width int, mode string) uint64 {
	h := fnv.New64a()
	sep := []byte{0}
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write(sep)
	}
	write(strconv.Itoa(width))
	write(mode)
	for _, msg := range msgs {
		write(strconv.FormatUint(m.messageRenderKey(msg, width, mode), 10))
	}
	return h.Sum64()
}

// thinkingShown reports the base /settings Session → Thinking row
// (dialog.go): "show" renders each reasoning part on its own with
// the bar + header (ocd render_part), anything else — the
// default "hide" — groups the turn's reasoning into one
// collapsible row (ocd GroupKind::Reasoning).
func (m *Model) thinkingShown() bool {
	for _, s := range m.settings {
		if s.section == "Session" && s.title == "Thinking" {
			return s.idx < len(s.values) && s.values[s.idx] == "show"
		}
	}
	return false
}

// renderThinkingShow renders one reasoning part on its own (ocd
// render_part, thinking = "show"): bar-prefixed header — spinner
// + " Thinking" while streaming, "Thought: <duración>" when done,
// both in warn60 — a bar-only blank line, then the muted markdown
// body with bars while expanded. Collapsed, only the header stays.
func (m *Model) renderThinkingShow(msg Message, width int) []string {
	bar := thinkingBarSeg()
	done := msg.thinkDone()
	var header string
	if !done {
		header = thinkingWarn60Text(m.spinnerGlyph() + " Thinking")
	} else if d := msg.thinkDuration(); d > 0 {
		header = thinkingWarn60Text("Thought: " + formatThinkDuration(d))
	} else {
		header = thinkingWarn60Text("Thought")
	}
	out := []string{"   " + bar + " " + header}
	if !msg.expanded {
		return out
	}
	out = append(out, "   "+bar)
	out = append(out, m.thinkingBodyLines(msg, width)...)
	return out
}

// renderThinkingGroup renders a run of consecutive thinking
// messages as ocd's GroupKind::Reasoning does: one collapsible
// row for the whole run. While streaming and unexpanded nothing
// is drawn (the status strip already says "Thinking…"); while
// streaming and expanded the row is the spinner + "Thinking:
// <título>" in the base text colour; completed and expanded it
// is "- Thinking: <título>" in the warning base colour, followed
// by the bodies with bars; completed and collapsed it is a single
// "+ Thought · <duración>" row in warn60 (" · N steps" when the
// run holds more than one thought).
func (m *Model) renderThinkingGroup(msgs []Message, width int) []string {
	done := false
	expanded := false
	var total time.Duration
	for _, msg := range msgs {
		if msg.thinkDone() {
			done = true
		}
		if msg.expanded {
			expanded = true
		}
		total += msg.thinkDuration()
	}
	// Note: "streaming and unexpanded draws nothing" (ocd) has no
	// gopencode state — a live thought is always expanded (the
	// engine births it so), and a collapsed one is done — so a
	// group always draws at least its row.
	title := ""
	for i := len(msgs) - 1; i >= 0; i-- {
		if t := reasoningTitle(msgs[i].Body); t != "" {
			title = t
			break
		}
	}
	label := "Thinking"
	if title != "" {
		label = "Thinking: " + title
	}
	if !done {
		out := []string{"   " + m.spinnerGlyph() + " " + baseText(label)}
		out = append(out, m.thinkingGroupBodies(msgs, width)...)
		return out
	}
	if expanded {
		out := []string{"   " + warningText("- "+label)}
		out = append(out, m.thinkingGroupBodies(msgs, width)...)
		return out
	}
	row := "+ Thought"
	if len(msgs) > 1 {
		row += fmt.Sprintf(" · %d steps", len(msgs))
	}
	if total > 0 {
		row += " · " + formatThinkDuration(total)
	}
	return []string{"   " + thinkingWarn60Text(row)}
}

// thinkingGroupBodies renders the bodies of a group's thoughts:
// a bar-only blank line before each thought, then its muted
// markdown body with bars (ocd render_children "thought").
func (m *Model) thinkingGroupBodies(msgs []Message, width int) []string {
	var out []string
	for _, msg := range msgs {
		if reasoningContent(msg.Body) == "" {
			continue
		}
		out = append(out, "   "+thinkingBarSeg())
		out = append(out, m.thinkingBodyLines(msg, width)...)
	}
	return out
}

// thinkingBodyLines renders one thought's body: muted markdown at
// width-5 (pad 3 + bar + space), each line bar-prefixed; a blank
// markdown line carries the bar alone.
func (m *Model) thinkingBodyLines(msg Message, width int) []string {
	var out []string
	for _, line := range renderMarkdownMuted(reasoningContent(msg.Body), width-5) {
		if line == "" {
			out = append(out, "   "+thinkingBarSeg())
		} else {
			out = append(out, "   "+thinkingBarSeg()+" "+line)
		}
	}
	return out
}
