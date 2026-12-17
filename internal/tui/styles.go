package tui

import (
	"image/color"
	"strings"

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
	base := lipgloss.NewStyle().Foreground(fg)
	if bold {
		base = base.Bold(true)
	}
	withBg := lipgloss.NewStyle().Foreground(fg).Background(shadow)
	if bold {
		withBg = withBg.Bold(true)
	}
	shadowFg := lipgloss.NewStyle().Foreground(shadow)
	if bold {
		shadowFg = shadowFg.Bold(true)
	}
	bgOnly := lipgloss.NewStyle().Background(shadow)
	var b strings.Builder
	for _, ch := range row {
		switch ch {
		case '_':
			b.WriteString(bgOnly.Render(" "))
		case '^':
			b.WriteString(withBg.Render("▀"))
		case '~':
			b.WriteString(shadowFg.Render("▀"))
		default:
			b.WriteString(base.Render(string(ch)))
		}
	}
	return b.String()
}

// --- row helpers -----------------------------------------------------------

func baseSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Background(bgBase).Render(strings.Repeat(" ", n))
}

func raisedSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Background(bgRaised).Render(strings.Repeat(" ", n))
}

// blockSpaces paints n spaces on the message-block background
// (#141414, ocd theme background.raised.base).
func blockSpaces(n int) string {
	if n <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Background(bgBlock).Render(strings.Repeat(" ", n))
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
	return lipgloss.NewStyle().Foreground(c).Background(bgBlock).Render("┃")
}

// darkBarSeg is the left bar of a tool block (ocd transcript block):
// a dark bar (#080808) on the block background.
func darkBarSeg() string {
	return lipgloss.NewStyle().Foreground(bgBase).Background(bgBlock).Render("┃")
}

func barSeg(c color.Color) string {
	// ocd's bar has no background of its own (default terminal bg).
	return lipgloss.NewStyle().Foreground(c).Render("┃")
}

func capSeg(c color.Color) string {
	return lipgloss.NewStyle().Foreground(c).Render("╹")
}

func mutedText(s string) string {
	return lipgloss.NewStyle().Foreground(fgMuted).Render(s)
}

func baseText(s string) string {
	return lipgloss.NewStyle().Foreground(fgBase).Render(s)
}

func boldText(s string) string {
	return lipgloss.NewStyle().Foreground(fgBase).Bold(true).Render(s)
}

func accentText(s string) string {
	return lipgloss.NewStyle().Foreground(accent).Render(s)
}

func warningText(s string) string {
	return lipgloss.NewStyle().Foreground(warningFG).Render(s)
}

func successText(s string) string {
	return lipgloss.NewStyle().Foreground(successFG).Render(s)
}

// underlineMutedText renders muted underlined text: the exported
// file path in the export result dialog (ocd ui/dialog.rs
// export_result underlines the path, SGR 4).
func underlineMutedText(s string) string {
	return lipgloss.NewStyle().Foreground(fgMuted).Underline(true).Render(s)
}
