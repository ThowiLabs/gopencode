package tui

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
)

// Markdown rendering for assistant messages (piece 9, ocd
// crates/oc-tui/src/ui/markdown.rs over mdoc.rs, theme
// crates/oc-tui/src/theme/mod.rs): headings, bold, italic,
// strikethrough, lists (ordered, unordered, tasks), block quotes,
// rules, tables and fenced code blocks with syntax highlighting
// (highlight.go's Go tokenizer, measured from live ocd captures).
// Top-level blocks are separated by one blank row; a paragraph keeps
// its line breaks and wraps by word; code blocks wrap by word and
// never show their fences; markers are concealed (session.markdown
// = "rendered").
//
// Colours measured from a live ocd session rendering the same text
// (120x32 tmux capture, opencode v2 dark theme):
// text #EEEEEE, heading #9D7CD8 bold (H1 also underlined),
// strong #F5A742 bold, emphasis #E5C07B italic, strikethrough
// #808080, list marker #FAB283, quote #E5C07B italic with a white
// "│" bar, inline code #7FD88F, link label #56B6C2 underlined,
// link URL #FAB283 underlined, rule #EEEEEE, table border #484848
// with the header in the heading style.

var (
	mdTextColor     = lipgloss.Color("#EEEEEE")
	mdHeadingColor  = lipgloss.Color("#9D7CD8")
	mdStrongColor   = lipgloss.Color("#F5A742")
	mdEmphColor     = lipgloss.Color("#E5C07B")
	mdStrikeColor   = lipgloss.Color("#808080")
	mdListColor     = lipgloss.Color("#FAB283")
	mdCodeColor     = lipgloss.Color("#7FD88F")
	mdLinkColor     = lipgloss.Color("#FAB283")
	mdLinkTextColor = lipgloss.Color("#56B6C2")
	mdBorderColor   = lipgloss.Color("#484848")
	mdQuoteBarColor = lipgloss.Color("#FFFFFF")
	mdEscapeColor   = lipgloss.Color("#9D7CD8")
)

// mdAttr is one span's style: a foreground plus modifiers. Spans
// are composed (bold inside a quote stays italic) and only turned
// into a lipgloss style at render time.
type mdAttr struct {
	fg                       color.Color
	bold, italic             bool
	underline, strike        bool
}

func (a mdAttr) style() lipgloss.Style {
	s := lipgloss.NewStyle().Foreground(a.fg)
	if a.bold {
		s = s.Bold(true)
	}
	if a.italic {
		s = s.Italic(true)
	}
	if a.underline {
		s = s.Underline(true)
	}
	if a.strike {
		s = s.Strikethrough(true)
	}
	return s
}

var (
	mdTextAttr    = mdAttr{fg: mdTextColor}
	mdHeadingAttr = mdAttr{fg: mdHeadingColor, bold: true}
	mdHeading1Attr = mdAttr{fg: mdHeadingColor, bold: true, underline: true}
	mdStrongAttr  = mdAttr{fg: mdStrongColor, bold: true}
	mdEmphAttr    = mdAttr{fg: mdEmphColor, italic: true}
	mdStrikeAttr  = mdAttr{fg: mdStrikeColor, strike: true}
	mdListAttr    = mdAttr{fg: mdListColor}
	mdCodeAttr    = mdAttr{fg: mdCodeColor}
	mdLinkAttr    = mdAttr{fg: mdLinkColor, underline: true}
	mdLinkTextAttr = mdAttr{fg: mdLinkTextColor, underline: true}
	mdBorderAttr  = mdAttr{fg: mdBorderColor}
	mdQuoteAttr   = mdAttr{fg: mdEmphColor, italic: true}
	mdEscapeAttr  = mdAttr{fg: mdEscapeColor}
)

// mdMutedAttr is the base attribute for thinking bodies (ocd:
// "thinking stays plain" — every group forced to text.muted,
// no links). mdPick forces any attribute's foreground to muted
// while keeping its modifiers; the underline is dropped too, so
// a link renders as plain text.
var mdMutedAttr = mdAttr{fg: fgMuted}

func mdPick(muted bool, attr mdAttr) mdAttr {
	if !muted {
		return attr
	}
	return mdAttr{fg: fgMuted, bold: attr.bold, italic: attr.italic, strike: attr.strike}
}

// mdSpan is one styled run of text.
type mdSpan struct {
	text string
	attr mdAttr
}

// renderSpans renders spans to one ANSI string. Plain spans
// (foreground + bold/italic) go through the cached-affix fast
// path (styles.go plainStyle): a code block is one span per
// token, and lipgloss Render per span was the dominant cost of
// re-rendering a streamed reply every frame. Underline and
// strikethrough keep lipgloss, which renders them per rune.
func renderSpans(spans []mdSpan) string {
	var b strings.Builder
	for _, sp := range spans {
		if sp.text == "" {
			continue
		}
		if sp.attr.underline || sp.attr.strike {
			b.WriteString(sp.attr.style().Render(sp.text))
		} else {
			b.WriteString(plainStyle{fg: sp.attr.fg, bold: sp.attr.bold, italic: sp.attr.italic}.render(sp.text))
		}
	}
	return b.String()
}

// --- inline parsing --------------------------------------------------------

// parseInline parses one line's inline markdown with the given base
// attributes (the block's own style, e.g. the quote style).
func parseInline(s string, base mdAttr, muted bool) []mdSpan {
	spans, _ := parseInlineRange(s, base, muted)
	return spans
}

// parseInlineRange parses s, returning its spans and the number of
// runes consumed (always len(s) at the top level; the count exists
// so emphasis parsing can reuse the scanner).
func parseInlineRange(s string, base mdAttr, muted bool) ([]mdSpan, int) {
	var spans []mdSpan
	push := func(text string, attr mdAttr) {
		if text == "" {
			return
		}
		if n := len(spans); n > 0 && spans[n-1].attr == attr {
			spans[n-1].text += text
			return
		}
		spans = append(spans, mdSpan{text, attr})
	}
	plain := func(text string) { push(text, base) }

	rs := []rune(s)
	i := 0
	for i < len(rs) {
		c := rs[i]
		// Escape: backslash + punctuation is literal, in the
		// escape colour (ocd: string.escape).
		if c == '\\' && i+1 < len(rs) && strings.ContainsRune("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", rs[i+1]) {
			push(string(rs[i+1]), mdPick(muted, mdEscapeAttr))
			i += 2
			continue
		}
		// Code span: no emphasis inside.
		if c == '`' {
			if j := indexRunes(rs, '`', i+1); j > 0 {
				push(string(rs[i+1:j]), mdPick(muted, mdCodeAttr))
				i = j + 1
				continue
			}
			plain("`")
			i++
			continue
		}
		// Strikethrough.
		if c == '~' && i+1 < len(rs) && rs[i+1] == '~' {
			if j := indexRunesPair(rs, '~', '~', i+2); j > 0 {
				inner, _ := parseInlineRange(string(rs[i+2:j]), withAttr(base, mdPick(muted, mdStrikeAttr)), muted)
				spans = append(spans, inner...)
				i = j + 2
				continue
			}
			plain("~~")
			i += 2
			continue
		}
		// Bold (** or __) and italic (* or _) with a matching
		// closer; without one the marker is literal text.
		if c == '*' || c == '_' {
			doubled := i+1 < len(rs) && rs[i+1] == c
			if doubled {
				if j := indexRunesPair(rs, c, c, i+2); j > 0 && j > i+2 {
					inner, _ := parseInlineRange(string(rs[i+2:j]), withAttr(base, mdPick(muted, mdStrongAttr)), muted)
					spans = append(spans, inner...)
					i = j + 2
					continue
				}
				plain(string([]rune{c, c}))
				i += 2
				continue
			}
			// Single marker: intra-word underscores are literal
			// (CommonMark), asterisks are not.
			if c == '_' && i > 0 && isWordRune(rs[i-1]) {
				plain("_")
				i++
				continue
			}
			if j := indexRuneSingle(rs, c, i+1); j > 0 && j > i+1 {
				inner, _ := parseInlineRange(string(rs[i+1:j]), withAttr(base, mdPick(muted, mdEmphAttr)), muted)
				spans = append(spans, inner...)
				i = j + 1
				continue
			}
			plain(string(c))
			i++
			continue
		}
		// Image: like a link, showing the alt text.
		if c == '!' && i+1 < len(rs) && rs[i+1] == '[' {
			if sp, n := parseLink(rs, i+1, base, muted); n > 0 {
				spans = append(spans, sp...)
				i += 1 + n
				continue
			}
			plain("!")
			i++
			continue
		}
		// Link [label](url): label in the link-text style,
		// "(url)" in the link style (ocd shows both when
		// concealed).
		if c == '[' {
			if sp, n := parseLink(rs, i, base, muted); n > 0 {
				spans = append(spans, sp...)
				i += n
				continue
			}
			plain("[")
			i++
			continue
		}
		// Autolink <https://…>.
		if c == '<' {
			if j := indexRunes(rs, '>', i+1); j > 0 {
				inner := string(rs[i+1 : j])
				if strings.HasPrefix(inner, "http://") || strings.HasPrefix(inner, "https://") {
					push(inner, mdPick(muted, mdLinkTextAttr))
					i = j + 1
					continue
				}
			}
			plain("<")
			i++
			continue
		}
		// Bare URL.
		if (c == 'h' && (strings.HasPrefix(string(rs[i:]), "http://") || strings.HasPrefix(string(rs[i:]), "https://"))) {
			j := i
			for j < len(rs) && !strings.ContainsRune(" \t)]}>", rs[j]) {
				j++
			}
			push(string(rs[i:j]), mdPick(muted, mdLinkTextAttr))
			i = j
			continue
		}
		// Plain text up to the next special rune.
		j := i
		for j < len(rs) && !strings.ContainsRune("\\`~*_![<", rs[j]) && !(rs[j] == 'h' && (strings.HasPrefix(string(rs[j:]), "http://") || strings.HasPrefix(string(rs[j:]), "https://"))) {
			j++
		}
		if j == i {
			// The rune at i is a stop rune no branch above
			// consumed: a lone '!' (not followed by '['), a
			// lone '~' (not followed by '~') or a backslash
			// not followed by punctuation. Emit it as literal
			// text so the scan always makes progress — without
			// this the parser spins forever on any reply
			// containing '!', which froze the whole TUI on the
			// first "¡Hola!".
			j++
		}
		plain(string(rs[i:j]))
		i = j
	}
	return spans, len(rs)
}

// withAttr overlays an emphasis style on a base style: the
// foreground changes, the modifiers compose (bold inside a quote
// stays italic, like ocd's scope composition).
func withAttr(base, over mdAttr) mdAttr {
	return mdAttr{fg: over.fg, bold: base.bold || over.bold, italic: base.italic || over.italic, underline: base.underline || over.underline, strike: base.strike || over.strike}
}

func isWordRune(r rune) bool {
	return r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func indexRunes(rs []rune, want rune, from int) int {
	for i := from; i < len(rs); i++ {
		if rs[i] == want {
			return i
		}
	}
	return -1
}

// indexRunesPair finds a doubled marker (two equal runes in a row).
func indexRunesPair(rs []rune, a, b rune, from int) int {
	for i := from; i+1 < len(rs); i++ {
		if rs[i] == a && rs[i+1] == b {
			return i
		}
	}
	return -1
}

// indexRuneSingle finds a lone marker: a rune not adjacent to the
// same rune (so the second star of "**" does not close "*").
func indexRuneSingle(rs []rune, want rune, from int) int {
	for i := from; i < len(rs); i++ {
		if rs[i] != want {
			continue
		}
		if i > 0 && rs[i-1] == want {
			continue
		}
		if i+1 < len(rs) && rs[i+1] == want {
			continue
		}
		return i
	}
	return -1
}

// parseLink parses "[label](url)" at rs[i] (rs[i] == '['). It returns
// the spans and the runes consumed, or 0 when there is no link here.
func parseLink(rs []rune, i int, base mdAttr, muted bool) ([]mdSpan, int) {
	j := indexRunes(rs, ']', i+1)
	if j < 0 || j+1 >= len(rs) || rs[j+1] != '(' {
		return nil, 0
	}
	k := indexRunes(rs, ')', j+2)
	if k < 0 {
		return nil, 0
	}
	label := string(rs[i+1 : j])
	url := string(rs[j+2 : k])
	if muted {
		// Thinking stays plain: the label renders as plain
		// text and the URL is dropped entirely.
		inner, _ := parseInlineRange(label, base, muted)
		return append([]mdSpan{}, inner...), k - i + 1
	}
	inner, _ := parseInlineRange(label, withAttr(base, mdLinkTextAttr), muted)
	spans := append([]mdSpan{}, inner...)
	// ocd renders the link as "label (url)" with a space between
	// the label and the URL, even though the source has none.
	spans = append(spans, mdSpan{" (" + url + ")", mdLinkAttr})
	return spans, k - i + 1
}

// --- word wrap -------------------------------------------------------------

// wrapSpans word-wraps spans to at most width cells per row (ocd
// ui/markdown.rs word(): a row breaks after whitespace and after
// "-", "/", "\\", ".", ",", ";", ":", "!", "?" and brackets; a word
// wider than the row breaks by character). Tabs are already expanded
// by the caller.
func wrapSpans(spans []mdSpan, width int) []string {
	if width < 1 {
		width = 1
	}
	// A tab counts as zero cells for lipgloss but up to 8 on a
	// real terminal (see segsToCells): expand it to two spaces
	// first, as ocd does, or a row measured as fitting wraps
	// and scrolls the frame on every repaint.
	for i := range spans {
		if strings.ContainsRune(spans[i].text, '\t') {
			spans[i].text = strings.ReplaceAll(spans[i].text, "\t", "  ")
		}
		// A soft hyphen measures zero cells for lipgloss but
		// renders as one hyphen on a real terminal (see
		// normalizeSoftHyphen): without this a row the wrap
		// measured as fitting is one cell too wide on screen.
		spans[i].text = normalizeSoftHyphen(spans[i].text)
	}
	type piece struct {
		text string
		attr mdAttr
	}
	var pieces []piece
	for _, sp := range spans {
		// Split the span into words: each word ends at a break
		// opportunity (a space, or one of the punctuation chars
		// ocd breaks after), which stays with the word.
		rs := []rune(sp.text)
		start := 0
		for k := 0; k < len(rs); k++ {
			if breakAfter(rs[k]) {
				pieces = append(pieces, piece{string(rs[start : k+1]), sp.attr})
				start = k + 1
			}
		}
		if start < len(rs) {
			pieces = append(pieces, piece{string(rs[start:]), sp.attr})
		}
	}
	// A whitespace-only piece is the space between two words (a
	// span that starts with a space splits into a lone " " piece
	// before its first word). It belongs in the flow: dropping it
	// would glue the words together ("pure-Gorewrite"). It is
	// only skipped when it would start a row — the space that
	// broke the previous row never starts the next one.
	words := pieces
	if len(words) == 0 {
		return []string{""}
	}
	var rows []string
	var cur []piece
	curW := 0
	// started reports whether a row has been flushed already:
	// only continuation rows drop a leading space (the space
	// that broke the previous row). The first row keeps its
	// leading spaces — they are indentation, e.g. a code block's
	// tab (ocd renders the tab as two spaces before the code).
	started := false
	flush := func() {
		if len(cur) == 0 {
			return
		}
		// Trailing spaces of a row are not rendered.
		last := cur[len(cur)-1]
		last.text = strings.TrimRight(last.text, " ")
		cur[len(cur)-1] = last
		var spans []mdSpan
		for _, p := range cur {
			spans = append(spans, mdSpan{p.text, p.attr})
		}
		rows = append(rows, renderSpans(spans))
		cur = nil
		curW = 0
		started = true
	}
	for _, w := range words {
		if strings.TrimSpace(w.text) == "" && len(cur) == 0 && started {
			continue
		}
		ww := lipgloss.Width(w.text)
		if ww > width {
			// A word wider than the row breaks by character.
			flush()
			rs := []rune(w.text)
			for len(rs) > 0 {
				n := width
				if n > len(rs) {
					n = len(rs)
				}
				rows = append(rows, renderSpans([]mdSpan{{string(rs[:n]), w.attr}}))
				rs = rs[n:]
			}
			continue
		}
		if curW > 0 && curW+ww > width {
			flush()
			if strings.TrimSpace(w.text) == "" {
				continue
			}
		}
		cur = append(cur, w)
		curW += ww
	}
	flush()
	return rows
}

// breakAfter reports whether a row may break after this rune (ocd
// mini::text layout: whitespace and after "-", "/", "\\", ".", ",",
// ";", ":", "!", "?" and brackets).
func breakAfter(r rune) bool {
	switch r {
	case ' ', '\t',
		'-', '/', '\\', '.', ',', ';', ':', '!', '?',
		'(', ')', '[', ']', '{', '}':
		return true
	}
	return false
}

// --- blocks ----------------------------------------------------------------

type mdBlock struct {
	kind string // "para", "heading", "code", "rule", "quote", "list", "table"
	level int
	text string   // heading text
	underline string // setext underline run ("" for ATX)
	lang string
	lines []string // para lines / code lines
	items []mdListItem
	loose bool // list is loose: blank rows between items/blocks
	// Table: aligns per column (0 left, 1 center, 2 right) and
	// rows of raw cell text (first row is the header).
	aligns []int
	rows   [][]string
	inner  []mdBlock // quote children
}

type mdListItem struct {
	task    int // -1 none, 0 unchecked, 1 checked
	ordered bool
	num     int
	indent  int // marker indent, to end the list on a dedent
	blocks  []mdBlock
}

// renderMarkdown renders markdown text to styled lines of at most
// width cells (ocd ui/markdown.rs render, conceal=true).
func renderMarkdown(text string, width int) []string {
	return renderMarkdownMode(text, width, false)
}

// renderMarkdownMuted renders markdown the way ocd renders a
// thinking body: every group forced to the muted foreground, no
// links (the label stays, the URL goes).
func renderMarkdownMuted(text string, width int) []string {
	return renderMarkdownMode(text, width, true)
}

func renderMarkdownMode(text string, width int, muted bool) []string {
	if width < 1 {
		width = 1
	}
	text = strings.ReplaceAll(text, "\t", "  ")
	lines := strings.Split(text, "\n")
	blocks := parseMdBlocks(lines)
	var out []string
	base := mdTextAttr
	if muted {
		base = mdMutedAttr
	}
	for i, b := range blocks {
		if i > 0 {
			out = append(out, "")
		}
		out = append(out, renderMdBlockCached(b, width, base, muted)...)
	}
	return out
}

// Rendered-block cache: while a reply streams in, its markdown
// re-renders every frame, but only the last block is still
// growing — every settled block renders identically frame after
// frame. The cache keys a block by its full content plus the
// width, base style and muted flag its render reads, so a hit
// is byte-identical to rendering it again. Bounded: the map is
// dropped whole past the cap (a long session re-warms it in one
// frame) rather than evicting entry by entry. Cached line
// slices are shared and must not be mutated by callers; every
// caller appends them into its own slice or builds new strings
// from them.
var mdBlockCache = struct {
	sync.Mutex
	entries map[string][]string
}{entries: map[string][]string{}}

const mdBlockCacheMax = 4096

func renderMdBlockCached(b mdBlock, width int, base mdAttr, muted bool) []string {
	var kb strings.Builder
	kb.WriteString(strconv.Itoa(width))
	kb.WriteByte(0)
	if muted {
		kb.WriteByte('m')
	}
	fmt.Fprintf(&kb, "%#v/%t/%t/%t/%t", base.fg, base.bold, base.italic, base.underline, base.strike)
	kb.WriteByte(0)
	b.writeCacheKey(&kb)
	key := kb.String()
	mdBlockCache.Lock()
	if lines, ok := mdBlockCache.entries[key]; ok {
		mdBlockCache.Unlock()
		return lines
	}
	mdBlockCache.Unlock()
	lines := b.render(width, base, muted)
	mdBlockCache.Lock()
	if len(mdBlockCache.entries) >= mdBlockCacheMax {
		mdBlockCache.entries = map[string][]string{}
	}
	mdBlockCache.entries[key] = lines
	mdBlockCache.Unlock()
	return lines
}

// writeCacheKey serializes every field render reads, length-
// prefixed so field boundaries can never alias.
func (b mdBlock) writeCacheKey(kb *strings.Builder) {
	field := func(s string) {
		kb.WriteString(strconv.Itoa(len(s)))
		kb.WriteByte(':')
		kb.WriteString(s)
		kb.WriteByte(0)
	}
	field(b.kind)
	kb.WriteString(strconv.Itoa(b.level))
	kb.WriteByte(0)
	field(b.text)
	field(b.underline)
	field(b.lang)
	for _, l := range b.lines {
		field(l)
	}
	kb.WriteByte(1)
	for _, it := range b.items {
		kb.WriteString(strconv.Itoa(it.task))
		kb.WriteByte(',')
		kb.WriteString(strconv.Itoa(it.num))
		kb.WriteByte(',')
		kb.WriteString(strconv.Itoa(it.indent))
		kb.WriteByte(',')
		if it.ordered {
			kb.WriteByte('o')
		}
		kb.WriteByte(0)
		for _, child := range it.blocks {
			child.writeCacheKey(kb)
		}
		kb.WriteByte(2)
	}
	if b.loose {
		kb.WriteByte('L')
	}
	kb.WriteByte(1)
	for _, a := range b.aligns {
		kb.WriteString(strconv.Itoa(a))
		kb.WriteByte(',')
	}
	kb.WriteByte(0)
	for _, row := range b.rows {
		for _, cell := range row {
			field(cell)
		}
		kb.WriteByte(2)
	}
	kb.WriteByte(1)
	for _, child := range b.inner {
		child.writeCacheKey(kb)
	}
	kb.WriteByte(3)
}

// parseMdBlocks parses lines into top-level blocks.
func parseMdBlocks(lines []string) []mdBlock {
	var blocks []mdBlock
	i := 0
	for i < len(lines) {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			i++
			continue
		}
		// Fenced code block.
		if fence, ok := mdFence(line); ok {
			lang := fence
			var code []string
			i++
			for i < len(lines) && !mdFenceClose(lines[i]) {
				code = append(code, lines[i])
				i++
			}
			if i < len(lines) {
				i++ // closing fence
			}
			blocks = append(blocks, mdBlock{kind: "code", lang: lang, lines: code})
			continue
		}
		// ATX heading.
		if level, text, ok := mdATX(line); ok {
			blocks = append(blocks, mdBlock{kind: "heading", level: level, text: text})
			i++
			continue
		}
		// Block quote.
		if strings.HasPrefix(strings.TrimLeft(line, " "), ">") {
			var inner []string
			for i < len(lines) {
				l := lines[i]
				t := strings.TrimLeft(l, " ")
				if strings.HasPrefix(t, ">") {
					inner = append(inner, strings.TrimPrefix(t[1:], " "))
					i++
					continue
				}
				break
			}
			blocks = append(blocks, mdBlock{kind: "quote", inner: parseMdBlocks(inner)})
			continue
		}
		// List.
		if _, _, _, ok := mdListMarker(line); ok {
			var items []mdListItem
			loose := false
			for i < len(lines) {
				l := lines[i]
				if strings.TrimSpace(l) == "" {
					// A blank line inside a list: loose if
					// another item follows.
					j := i + 1
					for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
						j++
					}
					if j < len(lines) {
						if _, _, _, ok := mdListMarker(lines[j]); ok {
							loose = true
						}
					}
					i = j
					continue
				}
				indent, marker, content, ok := mdListMarker(l)
				if !ok {
					break
				}
				contentCol := indent + len(marker) + 1
				if len(items) > 0 && indent < items[0].indent {
					break
				}
				_ = contentCol
				// Gather the item's lines: the first line's
				// content plus continuation lines indented to
				// the content column.
				var cl []string
				cl = append(cl, content)
				i++
				for i < len(lines) {
					l2 := lines[i]
					if strings.TrimSpace(l2) == "" {
						// A blank line ends the item unless
						// the next line continues it.
						j := i + 1
						for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
							j++
						}
						if j < len(lines) && mdIndentOf(lines[j]) >= contentCol {
							cl = append(cl, "")
							i = j
							continue
						}
						break
					}
					if mdIndentOf(l2) >= contentCol {
						cl = append(cl, l2[minInt(contentCol, len(l2)):])
						i++
						continue
					}
					break
				}
				// Task box: "[ ]" / "[x]" at the content start.
				task := -1
				if len(cl) > 0 {
					if strings.HasPrefix(cl[0], "[ ] ") {
						task = 0
						cl[0] = cl[0][4:]
					} else if strings.HasPrefix(cl[0], "[x] ") || strings.HasPrefix(cl[0], "[X] ") {
						task = 1
						cl[0] = cl[0][4:]
					}
				}
				ordered := false
				num := 0
				// The marker ends with "." or ")" ("1.", "2)"):
				// a digit at the start is what makes it ordered.
				if len(marker) > 0 && marker[0] >= '0' && marker[0] <= '9' {
					ordered = true
					num, _ = strconv.Atoi(strings.TrimRight(marker, ". )"))
				}
				items = append(items, mdListItem{task: task, ordered: ordered, num: num, blocks: parseMdBlocks(cl), indent: indent})
			}
			blocks = append(blocks, mdBlock{kind: "list", items: items, loose: loose})
			continue
		}
		// Table: a "| … |" line followed by a delimiter row.
		if strings.Contains(line, "|") && i+1 < len(lines) {
			if aligns, ok := mdTableDelim(lines[i+1]); ok && mdTableRow(line) != nil {
				var rows [][]string
				rows = append(rows, mdTableRow(line))
				i += 2
				for i < len(lines) && mdTableRow(lines[i]) != nil {
					rows = append(rows, mdTableRow(lines[i]))
					i++
				}
				blocks = append(blocks, mdBlock{kind: "table", aligns: aligns, rows: rows})
				continue
			}
		}
		// Rule: "---", "***", "___" or "- - -" (a "---" after a
		// paragraph line is a setext underline instead; the
		// paragraph branch below claims that first).
		if mdRule(line) {
			blocks = append(blocks, mdBlock{kind: "rule"})
			i++
			continue
		}
		// Paragraph: consecutive lines until a blank line or
		// another block. A following "===" / "---" line makes
		// it a setext heading.
		var para []string
		for i < len(lines) {
			l := lines[i]
			if strings.TrimSpace(l) == "" {
				break
			}
			if _, _, ok := mdATX(l); ok {
				break
			}
			if _, ok := mdFence(l); ok {
				break
			}
			if strings.HasPrefix(strings.TrimLeft(l, " "), ">") {
				break
			}
			if _, _, _, ok := mdListMarker(l); ok {
				break
			}
			if mdRule(l) {
				break
			}
			if strings.Contains(l, "|") && i+1 < len(lines) {
				if _, ok := mdTableDelim(lines[i+1]); ok {
					break
				}
			}
			para = append(para, l)
			i++
			// Setext underline after this line?
			if i < len(lines) {
				if u, level, ok := mdSetext(lines[i]); ok {
					blocks = append(blocks, mdBlock{kind: "heading", level: level, text: strings.Join(para, " "), underline: u})
					para = nil
					i++
					break
				}
			}
		}
		if len(para) > 0 {
			blocks = append(blocks, mdBlock{kind: "para", lines: para})
		}
	}
	return blocks
}

// render renders one block to styled lines of at most width cells.
// base is the surrounding style (the quote style inside quotes).
func (b mdBlock) render(width int, base mdAttr, muted bool) []string {
	switch b.kind {
	case "heading":
		attr := mdPick(muted, mdHeadingAttr)
		if b.level == 1 {
			attr = mdPick(muted, mdHeading1Attr)
		}
		out := wrapSpans(parseInline(b.text, attr, muted), width)
		if b.underline != "" {
			out = append(out, renderSpans([]mdSpan{{b.underline, attr}}))
		}
		return out
	case "code":
		var out []string
		for _, l := range b.lines {
			var spans []mdSpan
			if b.lang == "" {
				// Plain code: literal text, no inline markup.
				spans = []mdSpan{{l, base}}
			} else {
				for _, seg := range highlightLine(l, codeLang(b.lang)) {
					fg := seg.fg
					if muted {
						// Thinking stays plain: no syntax colours.
						fg = fgMuted
					} else if fg == hlDefault {
						// ocd's code default is the markdown
						// text colour, not white.
						fg = mdTextColor
					}
					spans = append(spans, mdSpan{seg.text, mdAttr{fg: fg, italic: seg.italic}})
				}
			}
			out = append(out, wrapSpans(spans, width)...)
		}
		if len(out) == 0 {
			return []string{""}
		}
		return out
	case "rule":
		return []string{renderSpans([]mdSpan{{strings.Repeat("─", width), base}})}
	case "quote":
		inner := renderMdBlocks(b.inner, width-2, mdPick(muted, mdQuoteAttr), muted)
		if len(inner) == 0 {
			inner = []string{""}
		}
		var out []string
		bar := renderSpans([]mdSpan{{"│", mdPick(muted, mdAttr{fg: mdQuoteBarColor})}})
		for _, l := range inner {
			if l == "" {
				out = append(out, bar)
			} else {
				out = append(out, bar+" "+l)
			}
		}
		return out
	case "list":
		return b.renderList(width, muted)
	case "table":
		return b.renderTable(width, muted)
	default: // para
		var out []string
		for _, l := range b.lines {
			out = append(out, wrapSpans(parseInline(l, base, muted), width)...)
		}
		return out
	}
}

// renderMdBlocks renders blocks with one blank row between them.
func renderMdBlocks(blocks []mdBlock, width int, base mdAttr, muted bool) []string {
	var out []string
	for i, b := range blocks {
		if i > 0 {
			out = append(out, "")
		}
		out = append(out, renderMdBlockCached(b, width, base, muted)...)
	}
	return out
}

// renderList renders a list: markers in the list colour ("-" or
// right-aligned numbers, then the task box), content in a second
// column; a loose list puts a row between items and between an
// item's blocks (ocd ui/markdown.rs list).
func (b mdBlock) renderList(width int, muted bool) []string {
	// Marker width: numbers right-aligned on their right.
	mw := 1
	if len(b.items) > 0 && b.items[0].ordered {
		maxNum := 0
		for _, it := range b.items {
			if it.num > maxNum {
				maxNum = it.num
			}
		}
		mw = len(strconv.Itoa(maxNum)) + 1 // digits + "."
	}
	gap := 0
	if b.loose {
		gap = 1
	}
	var out []string
	for i, it := range b.items {
		if i > 0 {
			for k := 0; k < gap; k++ {
				out = append(out, "")
			}
		}
		number := "-"
		if it.ordered {
			number = fmt.Sprintf("%*s", mw, fmt.Sprintf("%d.", it.num))
		}
		task := ""
		switch it.task {
		case 0:
			task = " ☐"
		case 1:
			task = " ☑"
		}
		label := number + task + " "
		lw := lipgloss.Width(label)
		content := renderMdBlocksGap(it.blocks, width-lw, mdPick(muted, mdTextAttr), gap, muted)
		if len(content) == 0 {
			content = []string{""}
		}
		for k, r := range content {
			if k == 0 {
				out = append(out, renderSpans([]mdSpan{{label, mdPick(muted, mdListAttr)}})+r)
			} else if r == "" {
				out = append(out, "")
			} else {
				out = append(out, strings.Repeat(" ", lw)+r)
			}
		}
	}
	return out
}

// renderMdBlocksGap renders blocks with gap blank rows between them.
func renderMdBlocksGap(blocks []mdBlock, width int, base mdAttr, gap int, muted bool) []string {
	var out []string
	for i, b := range blocks {
		if i > 0 {
			for k := 0; k < gap; k++ {
				out = append(out, "")
			}
		}
		out = append(out, renderMdBlockCached(b, width, base, muted)...)
	}
	return out
}

// renderTable renders a full-width grid table (ocd
// ui/markdown.rs table): border.base borders, a header in the
// heading style, columns aligned as the delimiter row says.
func (b mdBlock) renderTable(width int, muted bool) []string {
	cols := len(b.aligns)
	if cols == 0 || len(b.rows) == 0 {
		return nil
	}
	pad := 1
	// Intrinsic widths: content + 2 cells of padding.
	intrinsic := make([]int, cols)
	for c := range intrinsic {
		intrinsic[c] = 1 + pad*2
	}
	for _, row := range b.rows {
		for c := 0; c < cols && c < len(row); c++ {
			w := 0
			for _, l := range wrapSpans(parseInline(row[c], mdTextAttr, muted), 1<<20) {
				if lipgloss.Width(l) > w {
					w = lipgloss.Width(l)
				}
			}
			if w+pad*2 > intrinsic[c] {
				intrinsic[c] = w + pad*2
			}
		}
	}
	maxContent := width - (cols + 1)
	if maxContent < 1 {
		maxContent = 1
	}
	total := 0
	for _, w := range intrinsic {
		total += w
	}
	var widths []int
	switch {
	case total == maxContent:
		widths = intrinsic
	case total < maxContent:
		// Full width: share the extra evenly.
		extra := maxContent - total
		share, rem := extra/cols, extra%cols
		widths = make([]int, cols)
		for i, w := range intrinsic {
			widths[i] = w + share
			if i < rem {
				widths[i]++
			}
		}
	default:
		widths = allocateProportional(intrinsic, maxContent, 1+pad*2)
	}
	border := func(s string) string {
		return renderSpans([]mdSpan{{s, mdPick(muted, mdBorderAttr)}})
	}
	rule := func(l, m, r string) string {
		var sb strings.Builder
		sb.WriteString(l)
		for i, w := range widths {
			sb.WriteString(strings.Repeat("─", w))
			if i+1 == cols {
				sb.WriteString(r)
			} else {
				sb.WriteString(m)
			}
		}
		return border(sb.String())
	}
	var out []string
	out = append(out, rule("┌", "┬", "┐"))
	for ri, row := range b.rows {
		var laid [][]string
		for c := 0; c < cols; c++ {
			cell := ""
			if c < len(row) {
				cell = row[c]
			}
			attr := mdTextAttr
			if ri == 0 {
				attr = mdHeadingAttr
			}
			laid = append(laid, wrapSpans(parseInline(cell, mdPick(muted, attr), muted), widths[c]-pad*2))
		}
		h := 1
		for _, l := range laid {
			if len(l) > h {
				h = len(l)
			}
		}
		for li := 0; li < h; li++ {
			var sb strings.Builder
			sb.WriteString(border("│"))
			for c, w := range widths {
				inner := w - pad*2
				line := ""
				if li < len(laid[c]) {
					line = laid[c][li]
				}
				lw := lipgloss.Width(line)
				free := inner - lw
				if free < 0 {
					free = 0
				}
				left := 0
				switch b.aligns[c] {
				case 2:
					left = free
				case 1:
					left = free / 2
				}
				sb.WriteString(strings.Repeat(" ", pad+left))
				sb.WriteString(line)
				sb.WriteString(strings.Repeat(" ", free-left+pad))
				sb.WriteString(border("│"))
			}
			out = append(out, sb.String())
		}
		if ri+1 < len(b.rows) {
			out = append(out, rule("├", "┼", "┤"))
		} else {
			out = append(out, rule("└", "┴", "┘"))
		}
	}
	return out
}

// allocateProportional is ocd ui/markdown.rs
// allocate_proportional (text-table-width.ts): shrinks columns
// toward min, the wide ones most.
func allocateProportional(widths []int, target, min int) []int {
	base := make([]int, len(widths))
	total := 0
	for i, w := range widths {
		if w < min {
			w = min
		}
		base[i] = w
		total += w
	}
	capacity := make([]int, len(widths))
	for i, w := range base {
		capacity[i] = w - min
	}
	n := len(base)
	growth := make([]int, n)
	available := target - min*n
	if available < 0 {
		available = 0
	}
	if available > total-min*n {
		available = total - min*n
	}
	if available == 0 {
		out := make([]int, n)
		for i := range out {
			out[i] = min
		}
		return out
	}
	if available == total-min*n {
		return base
	}
	// sqrt weights, narrowest first.
	type act struct {
		i, w int
		wt   float64
	}
	var active []act
	for i, w := range capacity {
		if w > 0 {
			active = append(active, act{i, w, sqrtFloat(float64(w))})
		}
	}
	for i := 0; i < len(active); i++ {
		for j := i + 1; j < len(active); j++ {
			if active[j].wt < active[i].wt {
				active[i], active[j] = active[j], active[i]
			}
		}
	}
	allEqual := len(active) == n
	if allEqual {
		for _, c := range capacity {
			if c != capacity[0] {
				allEqual = false
			}
		}
	}
	if allEqual {
		share, rem := available/n, available%n
		out := make([]int, n)
		for i := range out {
			out[i] = min + share
			if i < rem {
				out[i]++
			}
		}
		return out
	}
	remaining := float64(available)
	totalWeight := 0.0
	for _, a := range active {
		totalWeight += a.wt
	}
	for _, a := range active {
		if remaining/totalWeight <= a.wt {
			break
		}
		growth[a.i] = a.w
		remaining -= float64(a.w)
		totalWeight -= a.wt
	}
	level := remaining / totalWeight
	for _, a := range active {
		if growth[a.i] == a.w {
			continue
		}
		g := int(level * a.wt)
		if g > a.w {
			g = a.w
		}
		growth[a.i] = g
	}
	cmp := func(lg, lc, rg, rc int) int {
		l := int64(lg) * int64(lg) * int64(rc)
		r := int64(rg) * int64(rg) * int64(lc)
		switch {
		case l < r:
			return -1
		case l > r:
			return 1
		}
		return 0
	}
	allocated := 0
	for _, g := range growth {
		allocated += g
	}
	for allocated > available {
		worst := -1
		for i := 0; i < n; i++ {
			if growth[i] == 0 {
				continue
			}
			better := worst < 0
			if !better {
				c := cmp(growth[i], capacity[i], growth[worst], capacity[worst])
				better = c > 0 || (c == 0 && i > worst)
			}
			if better {
				worst = i
			}
		}
		if worst < 0 {
			break
		}
		growth[worst]--
		allocated--
	}
	for allocated < available {
		best := -1
		for i := 0; i < n; i++ {
			if growth[i] >= capacity[i] {
				continue
			}
			better := best < 0
			if !better {
				better = cmp(growth[i]+1, capacity[i], growth[best]+1, capacity[best]) < 0
			}
			if better {
				best = i
			}
		}
		if best < 0 {
			break
		}
		growth[best]++
		allocated++
	}
	out := make([]int, n)
	for i, g := range growth {
		out[i] = g + min
	}
	return out
}

func sqrtFloat(f float64) float64 {
	// Newton's method; the value only orders columns.
	if f <= 0 {
		return 0
	}
	x := f
	for i := 0; i < 20; i++ {
		x = (x + f/x) / 2
	}
	return x
}

// --- block recognisers -----------------------------------------------------

// mdFence reports whether line opens a fenced code block and its
// info string (the language, first word).
func mdFence(line string) (string, bool) {
	t := strings.TrimLeft(line, " ")
	if !strings.HasPrefix(t, "```") {
		return "", false
	}
	info := strings.TrimSpace(t[3:])
	if i := strings.IndexAny(info, " \t"); i >= 0 {
		info = info[:i]
	}
	return info, true
}

func mdFenceClose(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "```")
}

// mdATX reports whether line is an ATX heading ("# …").
func mdATX(line string) (int, string, bool) {
	t := strings.TrimLeft(line, " ")
	i := 0
	for i < len(t) && t[i] == '#' {
		i++
	}
	if i == 0 || i > 6 {
		return 0, "", false
	}
	if i < len(t) && t[i] != ' ' && t[i] != '\t' {
		return 0, "", false
	}
	text := strings.TrimSpace(t[i:])
	// A trailing run of "#" after a space is decoration.
	if j := strings.LastIndex(text, " #"); j >= 0 && strings.Trim(text[j+1:], "#") == "" {
		text = strings.TrimSpace(text[:j])
	}
	return i, text, true
}

// mdSetext reports whether line is a setext underline ("===" for
// H1, "---" for H2) and returns the run as written.
func mdSetext(line string) (string, int, bool) {
	t := strings.TrimSpace(line)
	if t == "" {
		return "", 0, false
	}
	if strings.Trim(t, "=") == "" {
		return t, 1, true
	}
	if strings.Trim(t, "-") == "" {
		return t, 2, true
	}
	return "", 0, false
}

// mdRule reports whether line is a horizontal rule.
func mdRule(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	nospace := strings.ReplaceAll(t, " ", "")
	if len(nospace) >= 3 {
		if strings.Trim(nospace, "-") == "" || strings.Trim(nospace, "_") == "" || strings.Trim(nospace, "*") == "" {
			return true
		}
	}
	return false
}

// mdListMarker reports whether line starts a list item: its indent,
// the marker ("-" or "1.") and the content after it.
func mdListMarker(line string) (indent int, marker, content string, ok bool) {
	indent = mdIndentOf(line)
	t := line[indent:]
	if len(t) == 0 {
		return 0, "", "", false
	}
	if t[0] == '-' || t[0] == '*' || t[0] == '+' {
		if len(t) > 1 && (t[1] == ' ' || t[1] == '\t') {
			return indent, t[:1], strings.TrimLeft(t[1:], " \t"), true
		}
		return 0, "", "", false
	}
	// Ordered: digits + "." or ")".
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i > 0 && i < len(t) && (t[i] == '.' || t[i] == ')') && i+1 < len(t) && (t[i+1] == ' ' || t[i+1] == '\t') {
		return indent, t[:i+1], strings.TrimLeft(t[i+1:], " \t"), true
	}
	return 0, "", "", false
}

// mdIndentOf is the number of leading spaces (tabs already expanded).
func mdIndentOf(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// mdTableDelim reports whether line is a table delimiter row and
// returns the column alignments (0 left, 1 center, 2 right).
func mdTableDelim(line string) ([]int, bool) {
	row := mdTableRow(line)
	if row == nil {
		return nil, false
	}
	aligns := make([]int, len(row))
	for i, c := range row {
		c = strings.TrimSpace(c)
		if c == "" || strings.Trim(c, "-:") != "" {
			return nil, false
		}
		left := strings.HasPrefix(c, ":")
		right := strings.HasSuffix(c, ":")
		switch {
		case left && right:
			aligns[i] = 1
		case right:
			aligns[i] = 2
		default:
			aligns[i] = 0
		}
	}
	return aligns, true
}

// mdTableRow splits a "| a | b |" row into cells, or nil.
func mdTableRow(line string) []string {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "|") {
		return nil
	}
	t = strings.TrimSuffix(t, "|")
	if !strings.Contains(t, "|") {
		return nil
	}
	parts := strings.Split(t, "|")
	cells := make([]string, 0, len(parts))
	for i, p := range parts {
		if i == 0 && strings.TrimSpace(p) == "" {
			continue
		}
		cells = append(cells, strings.TrimSpace(p))
	}
	return cells
}

// codeLang maps a fence info string to highlightLine's filetype
// ("go" gets the full tokenizer; anything else the generic
// fallback; "" is plain text).
func codeLang(lang string) string {
	switch strings.ToLower(lang) {
	case "go", "golang":
		return "go"
	case "":
		return ""
	default:
		return lang
	}
}

// codeLang maps a fence info string to highlightLine's filetype
