package tui

import (
	"image/color"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
)

// Palette copied from the real ocd/opencode TUI, measured from the
// tmux captures of ocd's empty screen and of a session (see
// ocd-reference.png and /tmp/ocd-ansi-session.txt):
// background #080808, composer/tab raised panels #202020, message
// blocks #141414 (theme background.raised.base; the composer is
// dec(raised.base) = #202020), muted grey #808080, base text white,
// one blue accent #7699FE for the prompt bar and the agent name.
// No purple, no green, no grey top/status bars.
var (
	bgBase   = lipgloss.Color("#080808")
	bgRaised = lipgloss.Color("#202020")
	bgBlock  = lipgloss.Color("#141414")
	fgBase   = lipgloss.Color("#FFFFFF")
	fgMuted  = lipgloss.Color("#808080")
	// Faint grey (ocd theme text.faint): a cancelled todo item,
	// struck through. Same tone as the diff tree markers
	// (diffTreeFaint).
	fgFaint = lipgloss.Color("#4F4F4F")
	tabPlus = lipgloss.Color("#848484") // "+" indicator of the selected tab on the home strip: ocd tints the formfield colour over the raised background (tabs.rs tab_indicator returns "+" for the None item; observed #848484 on #202020)
	accent  = lipgloss.Color("#7699FE")
	// Warning amber (ocd theme text.warning / background.warning):
	// the permission triangle and the "Waiting for permission… /
	// Waiting for your answer…" busy phrases.
	warningFG = lipgloss.Color("#F5A742")
	// Success green (ocd theme text.success): the "copied ✓"
	// footer of the export result dialog.
	successFG = lipgloss.Color("#9EE77A")
	// Destructive row (armed session delete, ocd theme
	// background.action.destructive.focused / text.action.
	// destructive.focused, dark theme: red.400 on neutral.900).
	dangerBG = lipgloss.Color("#EF6C6C")
	dangerFG = lipgloss.Color("#080808")
	// Error text (ocd theme text.feedback.error.base): the form
	// error line under a field. Same red as the destructive
	// background (#EF6C6C, measured from ocd).
	errorFG = lipgloss.Color("#EF6C6C")
	// Shadow tints inside the wordmark counters: tint(bg, fg, 0.25).
	shadowMut = lipgloss.Color("#262626") // grey half
	shadowBas = lipgloss.Color("#464646") // white half
)

// Wordmark "gopencode", in the exact block-letter font of ocd's
// "opencode-d" logo (crates/oc-tui/src/ui/view_helpers.rs, LOGO_LEFT
// + LOGO_RIGHT, verbatim from upstream src/logo.ts). LEFT is "gopen"
// in muted grey, RIGHT is "code" in bold white. The only new glyph
// is 'g': bowl like 'o' with a right-side descender hook, mirroring
// how 'p' descends on the left (bottom row "█▀▀▀").
//
// Per-cell encoding: '_' = space on shadow bg, '^' = ▀ in fg on
// shadow bg, '~' = ▀ in shadow fg, anything else literal.
var logoLeft = []string{
	"                        ",
	"█▀▀█ █▀▀█ █▀▀█ █▀▀█ █▀▀▄",
	"█__█ █__█ █__█ █^^^ █__█",
	"▀▀▀█ ▀▀▀▀ █▀▀▀ ▀▀▀▀ ▀~~▀",
}

var logoRight = []string{
	"             ▄     ",
	"█▀▀▀ █▀▀█ █▀▀█ █▀▀█",
	"█___ █__█ █__█ █^^^",
	"▀▀▀▀ ▀▀▀▀ ▀▀▀▀ ▀▀▀▀",
}

// logoWidth is the wordmark width in cells: 24 + 1 + 19 = 44.
const logoWidth = 44

// logoLines renders the 4 wordmark rows with the ocd colours and
// shadow effect.
func logoLines() []string {
	out := make([]string, 4)
	for i := 0; i < 4; i++ {
		out[i] = logoChars(logoLeft[i], fgMuted, shadowMut, false) +
			" " +
			logoChars(logoRight[i], fgBase, shadowBas, true)
	}
	return out
}

func logoChars(row string, fg, shadow color.Color, bold bool) string {
	base := plainStyle{fg: fg, bold: bold}
	withBg := plainStyle{fg: fg, bg: shadow, bold: bold}
	shadowFg := plainStyle{fg: shadow, bold: bold}
	bgOnly := plainStyle{bg: shadow}
	var b strings.Builder
	for _, ch := range row {
		switch ch {
		case '_':
			b.WriteString(bgOnly.render(" "))
		case '^':
			b.WriteString(withBg.render("▀"))
		case '~':
			b.WriteString(shadowFg.render("▀"))
		default:
			b.WriteString(base.render(string(ch)))
		}
	}
	return b.String()
}

// --- row helpers -----------------------------------------------------------

// plainStyle is a foreground/background/bold/italic style with no
// layout (no width, padding, border or margin): rendering it is
// just an SGR prefix, the text and a reset, re-applied per line.
// lipgloss v2's Style.Render costs ~4-5 µs even for that (border
// and margin bookkeeping on every call), and a streamed markdown
// reply renders tens of thousands of spans per frame, so the
// affixes are computed once per style — by rendering a sentinel
// through lipgloss itself, which keeps the bytes identical under
// whatever colour profile lipgloss detected — and reused.
// Underline and strikethrough are excluded: lipgloss renders
// those per rune, so they keep the slow path (they are rare:
// links, headings, struck text).
type plainStyle struct {
	fg, bg       color.Color
	bold, italic bool
}

// plainStyleAffixes caches, per style, {prefix, suffix, padPrefix}:
// prefix/suffix wrap a line, padPrefix wraps the padding spaces
// lipgloss adds to short lines of a multi-line render (for a
// background style the padding carries the background colour).
var plainStyleAffixes sync.Map // plainStyle -> [3]string{prefix, suffix, padPrefix}

func (s plainStyle) render(text string) string {
	v, ok := plainStyleAffixes.Load(s)
	var affix [3]string
	if ok {
		affix = v.([3]string)
	} else {
		style := lipgloss.NewStyle()
		if s.fg != nil {
			style = style.Foreground(s.fg)
		}
		if s.bg != nil {
			style = style.Background(s.bg)
		}
		if s.bold {
			style = style.Bold(true)
		}
		if s.italic {
			style = style.Italic(true)
		}
		affix[0], affix[1], _ = strings.Cut(style.Render("\x00"), "\x00")
		if s.bg != nil {
			// The padding of a background style is rendered in
			// the background alone (no foreground, no bold).
			affix[2], _, _ = strings.Cut(lipgloss.NewStyle().Background(s.bg).Render("\x00"), "\x00")
		}
		plainStyleAffixes.Store(s, affix)
	}
	if !strings.Contains(text, "\n") {
		return affix[0] + text + affix[1]
	}
	// Multi-line: lipgloss pads every line to the widest line's
	// width (plain spaces without a background, background
	// spaces with one), so the fast path must do the same.
	lines := strings.Split(text, "\n")
	maxW := 0
	widths := make([]int, len(lines))
	for i, line := range lines {
		widths[i] = lipgloss.Width(line)
		if widths[i] > maxW {
			maxW = widths[i]
		}
	}
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(affix[0])
		b.WriteString(line)
		b.WriteString(affix[1])
		if pad := maxW - widths[i]; pad > 0 {
			if s.bg != nil {
				b.WriteString(affix[2])
				b.WriteString(strings.Repeat(" ", pad))
				b.WriteString(affix[1])
			} else {
				b.WriteString(strings.Repeat(" ", pad))
			}
		}
	}
	return b.String()
}

// fgText renders s in a foreground colour (the common one-liner
// the helpers below and the hot render paths share).
func fgText(c color.Color, s string) string {
	return plainStyle{fg: c}.render(s)
}

// fgBgText renders s in a foreground on a background.
func fgBgText(fg, bg color.Color, s string) string {
	return plainStyle{fg: fg, bg: bg}.render(s)
}

func baseSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return plainStyle{bg: bgBase}.render(strings.Repeat(" ", n))
}

func raisedSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return plainStyle{bg: bgRaised}.render(strings.Repeat(" ", n))
}

// blockSpaces paints n spaces on the message-block background
// (#141414, ocd theme background.raised.base).
func blockSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return plainStyle{bg: bgBlock}.render(strings.Repeat(" ", n))
}

// blockBarRow is a full-width message-block row starting with the
// agent-coloured bar (ocd render_message: bar in the agent colour on
// the block background).
func blockBarRow(width int, c color.Color) string {
	if width < 1 {
		return ""
	}
	return blockBarSeg(c) + blockSpaces(width-1)
}

func blockBarSeg(c color.Color) string {
	return fgBgText(c, bgBlock, "┃")
}

// darkBarSeg is the left bar of a tool block (ocd transcript block):
// a dark bar (#080808) on the block background.
func darkBarSeg() string {
	return fgBgText(bgBase, bgBlock, "┃")
}

func barSeg(c color.Color) string {
	// ocd's bar has no background of its own (default terminal bg).
	return fgText(c, "┃")
}

func capSeg(c color.Color) string {
	return fgText(c, "╹")
}

func mutedText(s string) string {
	return fgText(fgMuted, s)
}

func baseText(s string) string {
	return fgText(fgBase, s)
}

func boldText(s string) string {
	return plainStyle{fg: fgBase, bold: true}.render(s)
}

func accentText(s string) string {
	return fgText(accent, s)
}

func warningText(s string) string {
	return fgText(warningFG, s)
}

func successText(s string) string {
	return fgText(successFG, s)
}

// underlineMutedText renders muted underlined text: the exported
// file path in the export result dialog (ocd ui/dialog.rs
// export_result underlines the path, SGR 4).
func underlineMutedText(s string) string {
	return lipgloss.NewStyle().Foreground(fgMuted).Underline(true).Render(s)
}
