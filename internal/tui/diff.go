package tui

// Diff engine, ported from ocd's crates/oc-tui/src/ui/diff.rs
// (parse, counts, header_digits, render_rows) and
// crates/oc-tui/src/ui/text.rs (wrap), plus the file tree from
// crates/oc-tui/src/app/diffview.rs (tree_rows, patch_order,
// truncate_chain) and the path truncation from
// crates/oc-tui/src/util/locale.rs (truncate_file_path).
//
// The viewer (diffview.go) and the transcript edit/write/patch
// blocks (model.go) both render through here, so the colours,
// gutters and wrapping stay identical to ocd in both places.

import (
	"image/color"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
)

// --- diff colours (ocd theme: diff.*) -------------------------------------

var (
	diffAddedText    = lipgloss.Color("#4FD6BE") // +N counts, added status
	diffRemovedText  = lipgloss.Color("#C53B53") // -M counts, deleted status
	diffHunkHeader   = lipgloss.Color("#828BB8") // @@ header rows
	diffLineNumText  = lipgloss.Color("#8F8F8F") // gutter numbers
	diffAddedSign    = lipgloss.Color("#B8DB87") // + sign
	diffRemovedSign  = lipgloss.Color("#E26A75") // - sign
	diffGutterAdded  = lipgloss.Color("#1B2B34")
	diffGutterRemoved = lipgloss.Color("#2D1F26")
	diffCodeAdded    = lipgloss.Color("#20303B")
	diffCodeRemoved  = lipgloss.Color("#37222C")
	diffBG           = lipgloss.Color("#141414") // diff.bg_context
	// Word-level emphasis (live-diff phase 3): the changed
	// segment inside a paired -/+ line. No new palette: the
	// background reuses the +/- sign colours (brighter than the
	// line backgrounds, so the word stands out from its line)
	// and the foreground reuses diff.bg_context, dark on bright,
	// plus bold. Claude Code does the same: the differing words
	// get a stronger background than the rest of the line.
	diffEmphAddedBG   = lipgloss.Color("#B8DB87") // == diffAddedSign
	diffEmphRemovedBG = lipgloss.Color("#E26A75") // == diffRemovedSign
	diffEmphFG        = lipgloss.Color("#141414") // == diffBG
	diffTreeFaint    = lipgloss.Color("#4F4F4F") // tree markers
	diffTreeRail     = lipgloss.Color("#343434") // tree indent rails
)

// --- patch model ------------------------------------------------------------

type diffKind int

const (
	diffContext diffKind = iota
	diffAdd
	diffRemove
)

type diffLine struct {
	kind   diffKind
	oldNum int // 0 = none
	newNum int // 0 = none
	text   string
}

// diffOp is one step of a line diff built by buildUnifiedDiff:
// a context, added or removed line with its text.
type diffOp struct {
	kind diffKind
	text string
}

type diffHunk struct {
	header string
	lines  []diffLine
}

type diffFile struct {
	path      string
	status    string // "added" | "deleted" | "modified"
	patch     string
	additions int
	deletions int
}

var hunkHeaderRe = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
var hunkHeaderFullRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// parsePatch parses a unified diff into hunks (ocd diff::parse).
func parsePatch(patch string) []diffHunk {
	var hunks []diffHunk
	oldNum, newNum := 0, 0
	for _, line := range strings.Split(patch, "\n") {
		if m := hunkHeaderRe.FindStringSubmatch(line); m != nil {
			fmt.Sscanf(m[1], "%d", &oldNum)
			fmt.Sscanf(m[2], "%d", &newNum)
			hunks = append(hunks, diffHunk{header: line})
			continue
		}
		if len(hunks) == 0 {
			continue
		}
		if strings.HasPrefix(line, `\ No newline`) {
			continue
		}
		h := &hunks[len(hunks)-1]
		if rest, ok := strings.CutPrefix(line, "+"); ok {
			h.lines = append(h.lines, diffLine{kind: diffAdd, newNum: newNum, text: rest})
			newNum++
		} else if rest, ok := strings.CutPrefix(line, "-"); ok {
			h.lines = append(h.lines, diffLine{kind: diffRemove, oldNum: oldNum, text: rest})
			oldNum++
		} else {
			rest := strings.TrimPrefix(line, " ")
			h.lines = append(h.lines, diffLine{kind: diffContext, oldNum: oldNum, newNum: newNum, text: rest})
			oldNum++
			newNum++
		}
	}
	return hunks
}

// diffCounts counts added/removed lines, excluding ---/+++ headers
// (ocd diff::counts).
func diffCounts(patch string) (add, del int) {
	for _, line := range strings.Split(patch, "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		if strings.HasPrefix(line, "+") {
			add++
		} else if strings.HasPrefix(line, "-") {
			del++
		}
	}
	return add, del
}

// --- unified diff construction (live-diff phase 0) -------------------------
//
// diff.go used to only PARSE unified diffs (ocd diff::parse); nothing
// built one from two texts. buildUnifiedDiff closes that gap for the
// executor: edit/write/apply_patch hand it the before/after contents
// and get back a unified diff parsePatch understands, with real line
// numbers and 3 lines of context. No git is involved: the diff is
// built from the texts the executor already read, never from
// `git diff`.

// diffLCSMaxCells caps the line-LCS table (diffMiddle): beyond it
// the changed middle is emitted as one remove run followed by one
// add run instead of a minimal diff. A whole file rewritten from
// scratch lands here, and a block diff is exactly right for it.
const diffLCSMaxCells = 4_000_000

// splitDiffLines splits text into lines on the LF view: CRLF
// becomes LF (like applyEdit's view, so CRLF files diff on the
// lines the model sees without touching their endings), a
// trailing newline adds no empty line, and empty text has no
// lines.
func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// lineDiff computes the ops turning oldLines into newLines:
// common prefix/suffix lines stay context, and inside the
// changed middle a line LCS splits the block into -/+ runs
// (diffMiddle). The result is a flat op list, one op per line.
func lineDiff(oldLines, newLines []string) []diffOp {
	p := 0
	for p < len(oldLines) && p < len(newLines) && oldLines[p] == newLines[p] {
		p++
	}
	s := 0
	for s < len(oldLines)-p && s < len(newLines)-p &&
		oldLines[len(oldLines)-1-s] == newLines[len(newLines)-1-s] {
		s++
	}
	ops := make([]diffOp, 0, maxInt(len(oldLines), len(newLines)))
	for _, l := range oldLines[:p] {
		ops = append(ops, diffOp{kind: diffContext, text: l})
	}
	ops = append(ops, diffMiddle(oldLines[p:len(oldLines)-s], newLines[p:len(newLines)-s])...)
	for _, l := range oldLines[len(oldLines)-s:] {
		ops = append(ops, diffOp{kind: diffContext, text: l})
	}
	return ops
}

// diffMiddle diffs two line slices with no common prefix or
// suffix: a line LCS when the table stays under diffLCSMaxCells,
// else one remove run followed by one add run (the block-level
// fallback — a whole file rewritten from scratch).
func diffMiddle(oldMid, newMid []string) []diffOp {
	if len(oldMid) == 0 {
		ops := make([]diffOp, 0, len(newMid))
		for _, l := range newMid {
			ops = append(ops, diffOp{kind: diffAdd, text: l})
		}
		return ops
	}
	if len(newMid) == 0 {
		ops := make([]diffOp, 0, len(oldMid))
		for _, l := range oldMid {
			ops = append(ops, diffOp{kind: diffRemove, text: l})
		}
		return ops
	}
	if (len(oldMid)+1)*(len(newMid)+1) > diffLCSMaxCells {
		ops := make([]diffOp, 0, len(oldMid)+len(newMid))
		for _, l := range oldMid {
			ops = append(ops, diffOp{kind: diffRemove, text: l})
		}
		for _, l := range newMid {
			ops = append(ops, diffOp{kind: diffAdd, text: l})
		}
		return ops
	}
	// Prefix LCS table: dp[i][j] is the LCS length of
	// oldMid[:i] and newMid[:j].
	n, m := len(oldMid), len(newMid)
	dp := make([]int, (n+1)*(m+1))
	at := func(i, j int) int { return dp[i*(m+1)+j] }
	for i := 1; i <= n; i++ {
		for j := 1; j <= m; j++ {
			if oldMid[i-1] == newMid[j-1] {
				dp[i*(m+1)+j] = at(i-1, j-1) + 1
			} else if at(i-1, j) >= at(i, j-1) {
				dp[i*(m+1)+j] = at(i-1, j)
			} else {
				dp[i*(m+1)+j] = at(i, j-1)
			}
		}
	}
	// Backtrack from (n, m); the ops come out reversed.
	var rev []diffOp
	for i, j := n, m; i > 0 || j > 0; {
		switch {
		case i > 0 && j > 0 && oldMid[i-1] == newMid[j-1]:
			rev = append(rev, diffOp{kind: diffContext, text: oldMid[i-1]})
			i--
			j--
		case j > 0 && (i == 0 || at(i, j-1) >= at(i-1, j)):
			rev = append(rev, diffOp{kind: diffAdd, text: newMid[j-1]})
			j--
		default:
			rev = append(rev, diffOp{kind: diffRemove, text: oldMid[i-1]})
			i--
		}
	}
	ops := make([]diffOp, 0, len(rev))
	for i := len(rev) - 1; i >= 0; i-- {
		ops = append(ops, rev[i])
	}
	return ops
}

// buildUnifiedDiff builds a unified diff between oldText and
// newText, in the format parsePatch reads (@@ -a,b +c,d @@ hunks
// with ' '/'-'/'+' lines). oldStart/newStart are the 1-based
// line numbers of the first lines of oldText/newText in their
// files; context is the number of context lines around each
// change (3, the standard). Changes separated by more than
// 2*context unchanged lines become separate hunks; identical
// texts produce an empty diff.
func buildUnifiedDiff(oldText, newText string, oldStart, newStart, context int) string {
	if context < 0 {
		context = 0
	}
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	ops := lineDiff(oldLines, newLines)
	var changes []int
	for i, op := range ops {
		if op.kind != diffContext {
			changes = append(changes, i)
		}
	}
	if len(changes) == 0 {
		return ""
	}
	// Group changes into hunks: two changes share a hunk when
	// the unchanged gap between them fits in both sides'
	// context (<= 2*context lines).
	type hunkRange struct{ start, end int } // [start, end) in ops
	var hunks []hunkRange
	start := changes[0]
	prev := changes[0]
	for _, c := range changes[1:] {
		if c-prev-1 > 2*context {
			hunks = append(hunks, hunkRange{start: maxInt(0, start-context), end: minInt(len(ops), prev+context+1)})
			start = c
		}
		prev = c
	}
	hunks = append(hunks, hunkRange{start: maxInt(0, start-context), end: minInt(len(ops), prev+context+1)})
	var b strings.Builder
	for _, h := range hunks {
		// Line numbers of the hunk's first lines: walk the ops
		// before it. A side with no lines in the hunk starts
		// at the line before it (the unified-diff convention
		// for a 0-count side, e.g. @@ -0,0 +1,N @@).
		oldNum, newNum := oldStart, newStart
		for _, op := range ops[:h.start] {
			if op.kind != diffAdd {
				oldNum++
			}
			if op.kind != diffRemove {
				newNum++
			}
		}
		oldCount, newCount := 0, 0
		for _, op := range ops[h.start:h.end] {
			if op.kind != diffAdd {
				oldCount++
			}
			if op.kind != diffRemove {
				newCount++
			}
		}
		oldHdr, newHdr := oldNum, newNum
		if oldCount == 0 {
			oldHdr = oldNum - 1
		}
		if newCount == 0 {
			newHdr = newNum - 1
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", oldHdr, oldCount, newHdr, newCount)
		for _, op := range ops[h.start:h.end] {
			switch op.kind {
			case diffAdd:
				b.WriteString("+")
			case diffRemove:
				b.WriteString("-")
			default:
				b.WriteString(" ")
			}
			b.WriteString(op.text)
			b.WriteString("\n")
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func diffDigits(n int) int {
	if n < 1 {
		n = 1
	}
	return len(fmt.Sprint(n))
}

// diffHeaderDigits is ocd diff::header_digits: the digits of the last
// line any hunk header's range reaches on either side.
func diffHeaderDigits(hunks []diffHunk) int {
	max := int64(1)
	for _, h := range hunks {
		m := hunkHeaderFullRe.FindStringSubmatch(h.header)
		if m == nil {
			continue
		}
		num := func(i int, def int64) int64 {
			if m[i] == "" {
				return def
			}
			var v int64
			fmt.Sscanf(m[i], "%d", &v)
			return v
		}
		if v := num(1, 0) + num(2, 1) - 1; v > max {
			max = v
		}
		if v := num(3, 0) + num(4, 1) - 1; v > max {
			max = v
		}
	}
	return len(fmt.Sprint(max))
}

// --- Go syntax highlighting -------------------------------------------------
// Approximation of ocd's syntect highlighting for Go, measured from
// live ocd captures (colours, not the grammar): keywords and builtin
// types #9D7CD8, strings #7FD88F, comments #808080, numbers and
// booleans #F5A742, function names in definitions #FAB283, function
// calls #E06C75, operators (including '.') #56B6C2, punctuation
// #EEEEEE, everything else #FFFFFF. Other languages get the generic
// fallback (strings, comments, numbers).

type hlSeg struct {
	text   string
	fg     color.Color
	italic bool // keywords render italic in ocd's syntect theme
	emph   bool // word-level emphasis (live-diff phase 3): this
	// segment is the changed middle of a paired -/+ line and
	// renders with the emphasis background + bold
}

var (
	hlKeyword   = lipgloss.Color("#9D7CD8")
	hlString    = lipgloss.Color("#7FD88F")
	hlComment   = lipgloss.Color("#808080")
	hlNumber    = lipgloss.Color("#F5A742")
	hlFuncDef   = lipgloss.Color("#FAB283")
	hlFuncCall  = lipgloss.Color("#E06C75")
	hlOperator  = lipgloss.Color("#56B6C2")
	hlPunct     = lipgloss.Color("#EEEEEE")
	hlDefault   = lipgloss.Color("#FFFFFF")
)

var goKeywords = map[string]bool{
	"package": true, "import": true, "func": true, "return": true,
	"if": true, "else": true, "for": true, "range": true, "var": true,
	"const": true, "type": true, "struct": true, "interface": true,
	"switch": true, "case": true, "break": true, "continue": true,
	"go": true, "defer": true, "map": true, "chan": true,
	"select": true, "default": true, "fallthrough": true, "goto": true,
	// builtin types and constants take the keyword colour in ocd
	"string": true, "int": true, "int8": true, "int16": true,
	"int32": true, "int64": true, "uint": true, "uint8": true,
	"uint16": true, "uint32": true, "uint64": true, "uintptr": true,
	"bool": true, "byte": true, "rune": true, "float32": true,
	"float64": true, "complex64": true, "complex128": true,
	"error": true, "any": true, "true": false, "false": false,
	"nil": false, "iota": false,
}

// clampSpan returns line[i:j] with the bounds clamped into
// [0, len(line)], so a bad span can never panic the highlighter.
func clampSpan(line string, i, j int) string {
	if i < 0 {
		i = 0
	}
	if j > len(line) {
		j = len(line)
	}
	if i > j {
		i = j
	}
	return line[i:j]
}

func isGoIdentStart(r byte) bool {
	return r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

func isGoIdent(r byte) bool {
	return isGoIdentStart(r) || r >= '0' && r <= '9'
}

// highlightGoLine tokenises one (tab-expanded) Go source line.
func highlightGoLine(line string) []hlSeg {
	var segs []hlSeg
	push := func(text string, fg color.Color) {
		if text == "" {
			return
		}
		// Keywords (and builtin types, which share the keyword
		// colour) render italic in ocd's syntect theme.
		italic := fg == hlKeyword
		if n := len(segs); n > 0 && segs[n-1].fg == fg && segs[n-1].italic == italic && !segs[n-1].emph {
			segs[n-1].text += text
			return
		}
		segs = append(segs, hlSeg{text: text, fg: fg, italic: italic})
	}
	i := 0
	expectFuncName := false
	for i < len(line) {
		c := line[i]
		// Line comment: the rest of the line.
		if c == '/' && i+1 < len(line) && line[i+1] == '/' {
			push(line[i:], hlComment)
			break
		}
		// String, raw string and rune literals.
		if c == '"' || c == '`' || c == '\'' {
			j := i + 1
			for j < len(line) {
				if c != '`' && line[j] == '\\' {
					j += 2
					if j > len(line) {
						j = len(line)
					}
					continue
				}
				if line[j] == c {
					j++
					break
				}
				j++
			}
			push(clampSpan(line, i, j), hlString)
			i = j
			continue
		}
		// Numbers.
		if c >= '0' && c <= '9' {
			j := i
			for j < len(line) && (isGoIdent(line[j]) || line[j] == '.') {
				j++
			}
			push(clampSpan(line, i, j), hlNumber)
			i = j
			continue
		}
		// Identifiers and keywords.
		if isGoIdentStart(c) {
			j := i
			for j < len(line) && isGoIdent(line[j]) {
				j++
			}
			word := clampSpan(line, i, j)
			if word == "true" || word == "false" || word == "nil" || word == "iota" {
				push(word, hlNumber)
			} else if goKeywords[word] {
				push(word, hlKeyword)
				if word == "func" {
					expectFuncName = true
				}
			} else if expectFuncName {
				push(word, hlFuncDef)
				expectFuncName = false
			} else {
				// A call: identifier followed by '('.
				k := j
				for k < len(line) && line[k] == ' ' {
					k++
				}
				if k < len(line) && line[k] == '(' {
					push(word, hlFuncCall)
				} else {
					push(word, hlDefault)
				}
			}
			i = j
			continue
		}
		// A receiver in parens after `func`: the next identifier
		// is the function name.
		if expectFuncName && c == '(' {
			depth := 0
			j := i
			for j < len(line) {
				if line[j] == '(' {
					depth++
				} else if line[j] == ')' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
			push(clampSpan(line, i, j), hlPunct)
			i = j
			// After a receiver, an identifier is the name; a '('
			// means an anonymous func.
			k := i
			for k < len(line) && line[k] == ' ' {
				k++
			}
			if k >= len(line) || line[k] != '(' {
				continue
			}
			expectFuncName = false
			continue
		}
		if expectFuncName && c != ' ' && c != '\t' {
			// A non-space after `func` that is not the name
			// (or a receiver, handled above) ends the
			// expectation; spaces between `func` and the name
			// do not (ocd: "func Nested()" colours Nested as
			// the definition, not a call).
			expectFuncName = false
		}
		switch {
		case c == '.':
			push(string(c), hlOperator)
		case strings.ContainsRune("+-*/%=<>!&|^~", rune(c)):
			push(string(c), hlOperator)
		case strings.ContainsRune("(){}[],;:", rune(c)):
			push(string(c), hlPunct)
		default:
			// A byte >= 0x80 starts a multi-byte rune, not
			// a one-byte character: decoding one rune at a
			// time keeps it whole. Pushing string(byte)
			// would shred it into its UTF-8 bytes as
			// latin-1 runes — "subtítulos" showing as
			// "subtÃ­tulos" (screenshot 384) — and the
			// shredded soft hyphen then measures zero
			// cells for lipgloss while the terminal renders
			// it as one, so the row wraps and scrolls the
			// frame. ASCII falls through to the i++ below.
			if c >= 0x80 {
				r, size := utf8.DecodeRuneInString(line[i:])
				push(string(r), hlDefault)
				i += size
				continue
			}
			push(string(c), hlDefault)
		}
		i++
	}
	return segs
}

// highlightLine highlights one code line for the given filetype
// ("go" gets the full tokenizer; anything else gets strings,
// comments and numbers only). Tabs are expanded to two spaces first
// (ocd ui/text.rs cells()).
func highlightLine(line, filetype string) []hlSeg {
	line = strings.ReplaceAll(line, "\t", "  ")
	if filetype == "go" {
		return highlightGoLine(line)
	}
	// Generic fallback.
	var segs []hlSeg
	push := func(text string, fg color.Color) {
		if text == "" {
			return
		}
		if n := len(segs); n > 0 && segs[n-1].fg == fg && !segs[n-1].italic && !segs[n-1].emph {
			segs[n-1].text += text
			return
		}
		segs = append(segs, hlSeg{text: text, fg: fg})
	}
	i := 0
	for i < len(line) {
		c := line[i]
		if c == '/' && i+1 < len(line) && line[i+1] == '/' {
			push(line[i:], hlComment)
			break
		}
		if c == '"' || c == '\'' || c == '`' {
			j := i + 1
			for j < len(line) {
				if line[j] == '\\' {
					j += 2
					if j > len(line) {
						j = len(line)
					}
					continue
				}
				if line[j] == c {
					j++
					break
				}
				j++
			}
			push(clampSpan(line, i, j), hlString)
			i = j
			continue
		}
		if c >= '0' && c <= '9' {
			j := i
			for j < len(line) && (isGoIdent(line[j]) || line[j] == '.') {
				j++
			}
			push(clampSpan(line, i, j), hlNumber)
			i = j
			continue
		}
		// A byte >= 0x80 starts a multi-byte rune: decode it
		// whole (see highlightGoLine) instead of shredding it
		// into its UTF-8 bytes as latin-1 runes.
		if c >= 0x80 {
			r, size := utf8.DecodeRuneInString(line[i:])
			push(string(r), hlDefault)
			i += size
			continue
		}
		push(string(c), hlDefault)
		i++
	}
	return segs
}

// filetypeFor returns ocd's highlight filetype for a path (only
// "go" is highlighted in full here).
func filetypeFor(path string) string {
	if strings.HasSuffix(path, ".go") {
		return "go"
	}
	return ""
}

// --- wrapping (ocd ui/text.rs wrap) ----------------------------------------

type wrapMode int

const (
	wrapWord wrapMode = iota
	wrapChar
	wrapNone
)

type wrapCell struct {
	r      rune
	fg     color.Color
	italic bool
	emph   bool // word-level emphasis: render with the emphasis
	// background + bold (diff.go side(), live-diff phase 3)
}

// wrapCells wraps styled cells (ocd text::wrap): Word tokenises
// words/spaces (a space that does not fit breaks the line and is
// discarded; a word longer than the width breaks by grapheme), Char
// breaks anywhere, None truncates.
func wrapCells(cells []wrapCell, width int, mode wrapMode) [][]wrapCell {
	if width < 1 {
		width = 1
	}
	switch mode {
	case wrapNone:
		if len(cells) > width {
			cells = cells[:width]
		}
		return [][]wrapCell{cells}
	case wrapChar:
		var out [][]wrapCell
		for len(cells) > 0 {
			n := width
			if n > len(cells) {
				n = len(cells)
			}
			out = append(out, cells[:n])
			cells = cells[n:]
		}
		if len(out) == 0 {
			out = [][]wrapCell{{}}
		}
		return out
	}
	// Word wrap (ocd text::wrap, token by token).
	var out [][]wrapCell
	var line []wrapCell
	used := 0
	flushLine := func() {
		out = append(out, line)
		line = nil
		used = 0
	}
	i := 0
	for i < len(cells) {
		space := cells[i].r == ' '
		j := i
		for j < len(cells) && (cells[j].r == ' ') == space {
			j++
		}
		tok := cells[i:j]
		tw := len(tok)
		i = j
		if space {
			if used+tw <= width {
				used += tw
				line = append(line, tok...)
			} else {
				// Break at the space; drop it.
				flushLine()
			}
			continue
		}
		if used+tw <= width {
			used += tw
			line = append(line, tok...)
			continue
		}
		if tw <= width {
			// Trim trailing spaces of the current line.
			for len(line) > 0 && line[len(line)-1].r == ' ' {
				line = line[:len(line)-1]
				used--
			}
			if len(line) > 0 {
				flushLine()
			}
			line = append([]wrapCell(nil), tok...)
			used = tw
			continue
		}
		// Word longer than the width: break by grapheme.
		for _, c := range tok {
			if used+1 > width && len(line) > 0 {
				flushLine()
			}
			used++
			line = append(line, c)
		}
	}
	flushLine()
	if len(out) == 0 {
		out = [][]wrapCell{{}}
	}
	return out
}

// normalizeSoftHyphen replaces U+00AD (soft hyphen) with "-".
// Lipgloss measures a soft hyphen as zero cells, but real
// terminals (Windows Terminal, tmux) render it as a hyphen, one
// cell — the same class as the tab bug (screenshot 374): a row
// the app measured as fitting is one cell too wide on screen,
// wraps, and scrolls the frame on every repaint, leaving stale
// rows behind and the dock missing (screenshot 384: the soft
// hyphen arrived double-encoded inside "subtítulos" in a diff
// context line). The hyphen is what the terminal already shows
// for the character, so the text looks the same — only the
// measurement becomes true. One rune in, one rune out, so rune
// ranges (word emphasis, truncation) stay aligned.
func normalizeSoftHyphen(s string) string {
	return strings.ReplaceAll(s, "\u00ad", "-")
}

// normalizeSoftHyphenRune is the per-rune form for the cell
// builders below, which iterate runes instead of strings.
func normalizeSoftHyphenRune(r rune) rune {
	if r == '\u00ad' {
		return '-'
	}
	return r
}

func segsToCells(segs []hlSeg) []wrapCell {
	var cells []wrapCell
	for _, s := range segs {
		for _, r := range s.text {
			r = normalizeSoftHyphenRune(r)
			if r == '\r' {
				// A carriage return is a terminal control
				// character, not a printable cell: left in,
				// it moves the cursor to column 0 mid-row
				// and the fill spaces painted after the
				// text overwrite the start of the line,
				// while the row's right side is never
				// painted at all. CRLF files (a Windows
				// checkout) carry one at the end of every
				// read line, which is how read blocks came
				// out showing only the tails of lines with
				// black bars on the right.
				continue
			}
			if r == '\t' {
				// Same class of bug, the other way round:
				// lipgloss counts a tab as zero cells, but
				// the terminal advances to the next
				// multiple of 8 — up to 8 cells. A row the
				// app measured as fitting (a shell line of
				// `cat` on a tab-indented Go file) wraps
				// onto a second physical row, so the frame
				// scrolls on every 80 ms spinner repaint
				// and stale copies of the status strip and
				// the footer pile up on screen (screenshot
				// 374). ocd renders a tab as two spaces,
				// like highlightGoLine already does.
				cells = append(cells, wrapCell{r: ' ', fg: s.fg, italic: s.italic, emph: s.emph}, wrapCell{r: ' ', fg: s.fg, italic: s.italic, emph: s.emph})
				continue
			}
			cells = append(cells, wrapCell{r: r, fg: s.fg, italic: s.italic, emph: s.emph})
		}
	}
	return cells
}

func cellsToString(cells []cell) string {
	return renderCells(cells)
}

// --- word-level emphasis (live-diff phase 3) -------------------------------
//
// In a paired -/+ line (one removed line immediately followed by
// one added line, a clear 1:1 pair), Claude Code highlights the
// words that changed inside the line instead of only colouring the
// whole line. diffChangedRange finds that changed middle: the
// common prefix and suffix (by rune, so unicode is safe) are
// unchanged, the middle is what changed. emphasizeSegs marks that
// middle in the highlighted segments; side() renders marked cells
// with the emphasis background + bold. Only the unified view gets
// emphasis: in split view the two sides are already paired
// visually, and in a longer -/+ run the pairing is ambiguous, so
// those lines keep the plain per-line highlight.

// diffChangedRange returns the [start, end) rune ranges of the
// changed middle of old vs new: the common prefix and suffix are
// excluded, and the suffix never overlaps the prefix. Either range
// may be empty (a pure insertion or deletion); identical texts
// give two empty ranges.
func diffChangedRange(old, new string) (oStart, oEnd, nStart, nEnd int) {
	or := []rune(old)
	nr := []rune(new)
	p := 0
	for p < len(or) && p < len(nr) && or[p] == nr[p] {
		p++
	}
	s := 0
	for s < len(or)-p && s < len(nr)-p &&
		or[len(or)-1-s] == nr[len(nr)-1-s] {
		s++
	}
	return p, len(or) - s, p, len(nr) - s
}

// emphasizeSegs marks the segments overlapping the [start, end)
// rune range (in the same text the segs were highlighted from) as
// emphasized, splitting segments at the range boundaries. A
// start >= end range marks nothing and returns segs unchanged.
func emphasizeSegs(segs []hlSeg, start, end int) []hlSeg {
	if start >= end {
		return segs
	}
	var out []hlSeg
	pos := 0 // rune offset of the current segment
	for _, s := range segs {
		r := []rune(s.text)
		segStart, segEnd := pos, pos+len(r)
		pos = segEnd
		if segEnd <= start || segStart >= end {
			out = append(out, s)
			continue
		}
		// Split the segment at the range boundaries: up to
		// three pieces, the middle one emphasized.
		lo := maxInt(0, start-segStart)
		hi := minInt(len(r), end-segStart)
		if lo > 0 {
			out = append(out, hlSeg{text: string(r[:lo]), fg: s.fg, italic: s.italic})
		}
		out = append(out, hlSeg{text: string(r[lo:hi]), fg: s.fg, italic: s.italic, emph: true})
		if hi < len(r) {
			out = append(out, hlSeg{text: string(r[hi:]), fg: s.fg, italic: s.italic})
		}
	}
	return out
}

// diffEmphBG is the emphasis background for a changed line kind:
// the sign colour of that side, brighter than the line background.
func diffEmphBG(kind diffKind) color.Color {
	if kind == diffAdd {
		return diffEmphAddedBG
	}
	return diffEmphRemovedBG
}

// --- diff row rendering (ocd diff::render_rows) ----------------------------

// renderDiffRows renders hunks into rows of exactly width cells
// (ocd render_viewer/render). split selects the split layout,
// gutterPad is the viewer gutter padding (0 in the transcript),
// wrap selects the wrap mode (Char in the viewer; Word/None in the
// transcript, from diffs.wrap), filetype selects the highlighter.
// It returns the rows plus the row index of each hunk start.
func renderDiffRows(hunks []diffHunk, width int, split bool, gutterPad int, wrap wrapMode, filetype string) ([]string, []int) {
	if width < 1 {
		width = 1
	}
	var leftDigits, rightDigits, unifiedDigits int
	{
		oldMax, newMax, uniMax := 1, 1, 1
		for _, h := range hunks {
			for _, l := range h.lines {
				if l.kind != diffAdd && l.oldNum > oldMax {
					oldMax = l.oldNum
				}
				if l.kind != diffRemove && l.newNum > newMax {
					newMax = l.newNum
				}
				n := l.newNum
				if l.kind == diffRemove {
					n = l.oldNum
				}
				if n > uniMax {
					uniMax = n
				}
			}
		}
		min := diffHeaderDigits(hunks)
		leftDigits = maxInt(diffDigits(oldMax), min)
		rightDigits = maxInt(diffDigits(newMax), min)
		unifiedDigits = maxInt(diffDigits(uniMax), min)
	}
	nw := unifiedDigits
	if split {
		nw = maxInt(leftDigits, rightDigits)
	}
	gutter := func(num int, kind *diffKind, extra int, first bool) []cell {
		var gbg color.Color
		var signFG color.Color
		sign := " "
		switch {
		case kind != nil && *kind == diffAdd:
			gbg, signFG, sign = diffGutterAdded, diffAddedSign, "+"
		case kind != nil && *kind == diffRemove:
			gbg, signFG, sign = diffGutterRemoved, diffRemovedSign, "-"
		default:
			gbg, signFG = diffBG, diffLineNumText
		}
		if !first || kind == nil {
			sign = " "
		}
		numStr := ""
		if first && num > 0 {
			numStr = fmt.Sprintf("%*d", nw, num)
		}
		var out []cell
		pad := strings.Repeat(" ", gutterPad+1) + numStr
		if numStr == "" {
			pad = strings.Repeat(" ", gutterPad+1+nw)
		}
		for _, r := range pad {
			out = append(out, cell{ch: r, fg: rgbOf(143, 143, 143), bg: colorOf(gbg)})
		}
		for _, r := range " " + sign {
			out = append(out, cell{ch: r, fg: colorOf(signFG), bg: colorOf(gbg)})
		}
		for _, r := range strings.Repeat(" ", 1+extra) {
			out = append(out, cell{ch: r, fg: rgbOf(8, 8, 8), bg: colorOf(gbg)})
		}
		return out
	}
	gutterW := func(extra int) int { return gutterPad + 1 + nw + 2 + 1 + extra }
	codeBG := func(kind diffKind) color.Color {
		switch kind {
		case diffAdd:
			return diffCodeAdded
		case diffRemove:
			return diffCodeRemoved
		default:
			return diffBG
		}
	}
	// One side of a row: gutter + wrapped code, padded to w cells.
	side := func(l *diffLine, code []hlSeg, num int, w, extra int) [][]cell {
		if l == nil {
			row := make([]cell, w)
			for i := range row {
				row[i] = cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(diffBG)}
			}
			return [][]cell{row}
		}
		bg := codeBG(l.kind)
		codeW := w - gutterW(extra)
		if codeW < 1 {
			codeW = 1
		}
		var codeCells []wrapCell
		for _, s := range code {
			for _, r := range s.text {
				// A soft hyphen measures zero cells for
				// lipgloss but renders as one hyphen on a
				// real terminal (see normalizeSoftHyphen):
				// without this the wrapped row is one cell
				// wider on screen than the padding accounts
				// for, and the frame scrolls.
				r = normalizeSoftHyphenRune(r)
				codeCells = append(codeCells, wrapCell{r: r, fg: s.fg, italic: s.italic, emph: s.emph})
			}
		}
		wrapped := wrapCells(codeCells, codeW, wrap)
		var rows [][]cell
		for i, wr := range wrapped {
			row := gutter(num, &l.kind, extra, i == 0)
			used := 0
			for _, wc := range wr {
				// Word-level emphasis (live-diff phase 3):
				// the changed segment keeps its runes but
				// gets the emphasis background, a dark
				// foreground and bold, so it stands out
				// from the rest of its line. Each rune
				// carries its own flag, so the emphasis
				// survives wrapping onto several rows.
				fg, bgc, bold := colorOf(wc.fg), colorOf(bg), false
				if wc.emph {
					fg, bgc, bold = colorOf(diffEmphFG), colorOf(diffEmphBG(l.kind)), true
				}
				row = append(row, cell{ch: wc.r, fg: fg, bg: bgc, italic: wc.italic, bold: bold})
				used++
			}
			for k := used; k < codeW; k++ {
				row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bg)})
			}
			rows = append(rows, row[:min(len(row), w)])
			// Pad short rows (gutter + code shorter than w).
			for len(rows[len(rows)-1]) < w {
				rows[len(rows)-1] = append(rows[len(rows)-1], cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bg)})
			}
		}
		return rows
	}
	hlLines := func(lines []diffLine) [][]hlSeg {
		out := make([][]hlSeg, len(lines))
		for i, l := range lines {
			out[i] = highlightLine(l.text, filetype)
		}
		return out
	}

	var out []string
	var starts []int
	for hi, h := range hunks {
		starts = append(starts, len(out))
		if hi > 0 {
			// Hunk header row: " " + header, hunk colour on bg_context.
			text := " " + normalizeSoftHyphen(h.header)
			row := make([]cell, 0, width)
			for _, r := range text {
				row = append(row, cell{ch: r, fg: colorOf(diffHunkHeader), bg: colorOf(diffBG)})
			}
			for len(row) < width {
				row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(diffBG)})
			}
			out = append(out, cellsToString(row[:width]))
		}
		if !split {
			hl := hlLines(h.lines)
			// Word-level emphasis (live-diff phase 3): a
			// remove immediately followed by an add is a
			// clear 1:1 pair only when neither side belongs
			// to a longer run — a remove run of 2+ or an
			// add run of 2+ has no evident pairing, so
			// those lines keep the plain per-line
			// highlight. Ranges are computed on the
			// tab-expanded text, the same text
			// highlightLine tokenised.
			for i := 0; i+1 < len(h.lines); i++ {
				if h.lines[i].kind != diffRemove || h.lines[i+1].kind != diffAdd {
					continue
				}
				if i > 0 && h.lines[i-1].kind == diffRemove {
					continue
				}
				if i+2 < len(h.lines) && h.lines[i+2].kind == diffAdd {
					continue
				}
				oldExp := strings.ReplaceAll(h.lines[i].text, "\t", "  ")
				newExp := strings.ReplaceAll(h.lines[i+1].text, "\t", "  ")
				oS, oE, nS, nE := diffChangedRange(oldExp, newExp)
				hl[i] = emphasizeSegs(hl[i], oS, oE)
				hl[i+1] = emphasizeSegs(hl[i+1], nS, nE)
			}
			for i, l := range h.lines {
				l := l
				num := l.newNum
				if l.kind == diffRemove {
					num = l.oldNum
				}
				for _, r := range side(&l, hl[i], num, width, 0) {
					out = append(out, cellsToString(r))
				}
			}
			continue
		}
		// Split: pair removals with additions within each run.
		type pair struct{ left, right *diffLine }
		var rows []pair
		ls := h.lines
		for i := 0; i < len(ls); {
			if ls[i].kind == diffContext {
				rows = append(rows, pair{&ls[i], &ls[i]})
				i++
				continue
			}
			var dels, adds []*diffLine
			for i < len(ls) && ls[i].kind == diffRemove {
				dels = append(dels, &ls[i])
				i++
			}
			for i < len(ls) && ls[i].kind == diffAdd {
				adds = append(adds, &ls[i])
				i++
			}
			for k := 0; k < maxInt(len(dels), len(adds)); k++ {
				var l, r *diffLine
				if k < len(dels) {
					l = dels[k]
				}
				if k < len(adds) {
					r = adds[k]
				}
				rows = append(rows, pair{l, r})
			}
		}
		leftW := (width + 1) / 2
		rightW := width - leftW
		var leftLines, rightLines []diffLine
		for _, p := range rows {
			if p.left != nil {
				leftLines = append(leftLines, *p.left)
			}
			if p.right != nil {
				rightLines = append(rightLines, *p.right)
			}
		}
		lh := hlLines(leftLines)
		rh := hlLines(rightLines)
		li, ri := 0, 0
		for _, p := range rows {
			var lcode, rcode []hlSeg
			var lnum, rnum int
			if p.left != nil {
				lcode = lh[li]
				li++
				lnum = p.left.oldNum
			}
			if p.right != nil {
				rcode = rh[ri]
				ri++
				rnum = p.right.newNum
			}
			left := side(p.left, lcode, lnum, leftW, nw-leftDigits)
			right := side(p.right, rcode, rnum, rightW, nw-rightDigits)
			for k := 0; k < maxInt(len(left), len(right)); k++ {
				var row []cell
				if k < len(left) {
					row = append(row, left[k]...)
				} else {
					row = append(row, side(nil, nil, 0, leftW, nw-leftDigits)[0]...)
				}
				if k < len(right) {
					row = append(row, right[k]...)
				} else {
					row = append(row, side(nil, nil, 0, rightW, nw-rightDigits)[0]...)
				}
				out = append(out, cellsToString(row[:min(len(row), width)]))
			}
		}
	}
	return out, starts
}

// colorOf converts a colour value to the cells rgb type (via
// the 16-bit RGBA components).
func colorOf(c color.Color) rgb {
	r, g, b, _ := c.RGBA()
	return rgbOf(int(r>>8), int(g>>8), int(b>>8))
}

// --- file tree (ocd diffview::tree_rows) -----------------------------------

type diffTreeRow struct {
	depth int
	name  string
	file  int // index into files, -1 for a directory
}

func treeRows(files []diffFile) []diffTreeRow {
	type node struct {
		dirs  map[string]*node
		files [][2]interface{} // (name, index)
	}
	root := &node{dirs: map[string]*node{}}
	for i, f := range files {
		parts := strings.FieldsFunc(f.path, func(r rune) bool { return r == '/' })
		cur := root
		for _, p := range parts[:len(parts)-1] {
			if cur.dirs[p] == nil {
				cur.dirs[p] = &node{dirs: map[string]*node{}}
			}
			cur = cur.dirs[p]
		}
		cur.files = append(cur.files, [2]interface{}{parts[len(parts)-1], i})
	}
	var out []diffTreeRow
	var walk func(n *node, depth int)
	walk = func(n *node, depth int) {
		// Directories first, in code-unit order; single-child
		// chains collapse (a/b/c).
		names := make([]string, 0, len(n.dirs))
		for name := range n.dirs {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			child := n.dirs[name]
			chain := name
			c := child
			for len(c.files) == 0 && len(c.dirs) == 1 {
				for n2, next := range c.dirs {
					chain += "/" + n2
					c = next
				}
			}
			out = append(out, diffTreeRow{depth: depth, name: chain, file: -1})
			walk(c, depth+1)
		}
		files := append([][2]interface{}(nil), n.files...)
		sort.Slice(files, func(a, b int) bool {
			na := files[a][0].(string)
			nb := files[b][0].(string)
			if na != nb {
				return na < nb
			}
			return files[a][1].(int) < files[b][1].(int)
		})
		for _, f := range files {
			out = append(out, diffTreeRow{depth: depth, name: f[0].(string), file: f[1].(int)})
		}
	}
	walk(root, 0)
	return out
}

// patchOrder returns the file indexes in tree order (ocd
// diffview::patch_order).
func patchOrder(files []diffFile) []int {
	var out []int
	for _, r := range treeRows(files) {
		if r.file >= 0 {
			out = append(out, r.file)
		}
	}
	return out
}

// truncateChain collapses a long directory chain to …/c/d (ocd
// diffview::truncate_chain).
func truncateChain(name string, max int) string {
	// A soft hyphen in a directory name measures zero cells
	// for lipgloss but renders as one hyphen (see
	// normalizeSoftHyphen): normalise it before the rune
	// counting below, or the chain overflows its column.
	name = normalizeSoftHyphen(name)
	if len([]rune(name)) <= max {
		return name
	}
	var kept []string
	width := len([]rune("…/"))
	segs := strings.Split(name, "/")
	for i := len(segs) - 1; i >= 0; i-- {
		next := len([]rune(segs[i]))
		if len(kept) > 0 {
			next++
		}
		if width+next > max {
			break
		}
		kept = append([]string{segs[i]}, kept...)
		width += next
	}
	if len(kept) == 0 {
		return truncateFilePath(name, max)
	}
	return "…/" + strings.Join(kept, "/")
}

// truncateFilePath truncates a path to at most max cells, keeping the
// end (ocd locale::truncate_file_path).
func truncateFilePath(value string, max int) string {
	// A soft hyphen in a path measures zero cells for lipgloss
	// but renders as one hyphen (see normalizeSoftHyphen):
	// normalise it before the rune counting below, or the path
	// overflows the header row it is measured for.
	value = normalizeSoftHyphen(value)
	if max == 0 {
		return ""
	}
	if len([]rune(value)) <= max {
		return value
	}
	sep := "/"
	if !strings.Contains(value, "/") && strings.Contains(value, `\`) {
		sep = `\`
	}
	root := ""
	if strings.HasPrefix(value, "/") {
		root = "/"
	}
	source := strings.TrimPrefix(value, root)
	var segments []string
	for _, s := range strings.Split(source, sep) {
		if s != "" {
			segments = append(segments, s)
		}
	}
	basename := value
	if len(segments) > 0 {
		basename = segments[len(segments)-1]
	}
	if len(segments) < 2 {
		rw := len([]rune(root))
		if rw >= max {
			return string([]rune(root)[:min(max, rw)])
		}
		return root + truncateBasename(basename, max-rw)
	}
	prefix := root + "…" + sep
	pw := len([]rune(prefix))
	if max <= pw {
		return string([]rune(prefix)[:min(max, pw)])
	}
	bw := max - pw
	compact := truncateBasename(basename, bw)
	if compact != basename {
		return prefix + compact
	}
	selected := []string{basename}
	sw := 1
	w := pw + len([]rune(basename))
	for i := len(segments) - 2; i >= 0; i-- {
		seg := segments[i]
		next := len([]rune(seg)) + sw
		if w+next > max {
			available := max - w - sw
			if available > 1 {
				r := []rune(seg)
				if available-1 < len(r) {
					r = r[:available-1]
				}
				selected = append([]string{string(r) + "…"}, selected...)
			}
			break
		}
		selected = append([]string{seg}, selected...)
		w += next
	}
	return prefix + strings.Join(selected, sep)
}

func truncateBasename(value string, max int) string {
	r := []rune(value)
	if len(r) <= max {
		return value
	}
	if max <= 1 {
		if max <= 0 {
			return ""
		}
		return "…"
	}
	return string(r[:max-1]) + "…"
}

// --- sample data: /tmp/diffrepo, the reference repo ------------------------
// The five files and their exact patches (git diff -U12, the same
// context ocd uses: CONTEXT_LINES=12), so the viewer can be verified
// 1:1 against the live ocd captures of that repo.

const patchNestedGo = `--- a/src/deep/nested.go
+++ /dev/null
@@ -1,5 +0,0 @@
-package deep
-
-func Nested() string {
-	return "nested"
-}`

const patchBigGo = `--- a/src/big.go
+++ b/src/big.go
@@ -1,14 +1,14 @@
 package main
-
+func line1() int { return 1001 }
 func line1() int { return 1 }
 func line2() int { return 2 }
 func line3() int { return 3 }
 func line4() int { return 4 }
 func line5() int { return 5 }
 func line6() int { return 6 }
 func line7() int { return 7 }
 func line8() int { return 8 }
 func line9() int { return 9 }
 func line10() int { return 10 }
 func line11() int { return 11 }
 func line12() int { return 12 }
@@ -26,15 +26,15 @@ func line23() int { return 23 }
 func line24() int { return 24 }
 func line25() int { return 25 }
 func line26() int { return 26 }
 func line27() int { return 27 }
 func line28() int { return 28 }
 func line29() int { return 29 }
 func line30() int { return 30 }
 func line31() int { return 31 }
 func line32() int { return 32 }
 func line33() int { return 33 }
 func line34() int { return 34 }
 func line35() int { return 35 }
-func line36() int { return 36 }
+func line37() int { return 3737 }
 func line37() int { return 37 }
 func line38() int { return 38 }`

const patchMainGo = `--- a/src/main.go
+++ b/src/main.go
@@ -1,9 +1,10 @@
 package main
 
 import "fmt"
 
 func main() {
-	fmt.Println("hello world")
-	fmt.Println("second line")
+	fmt.Println("hello world!")
+	fmt.Println("brand new line")
 	fmt.Println("third line")
+	fmt.Println("fourth line added")
 }`

const patchNewfileGo = `--- /dev/null
+++ b/src/newfile.go
@@ -0,0 +1,5 @@
+package main
+
+func NewFeature() {
+	// brand new file
+}`

const patchUtilGo = `--- a/src/util.go
+++ b/src/util.go
@@ -1,9 +1,9 @@
 package main
 
 func helper() string {
-	return "helper"
+	return "helper v2"
 }
 
-func unused() int {
-	return 42
+func extra() bool {
+	return true
 }`

// sampleDiffFiles returns the five /tmp/diffrepo files with their
// counts derived from the patch, like ocd's FileDiff.
func sampleDiffFiles() []diffFile {
	raw := []struct {
		path   string
		status string
		patch  string
	}{
		{"src/deep/nested.go", "deleted", patchNestedGo},
		{"src/big.go", "modified", patchBigGo},
		{"src/main.go", "modified", patchMainGo},
		{"src/newfile.go", "added", patchNewfileGo},
		{"src/util.go", "modified", patchUtilGo},
	}
	var out []diffFile
	for _, r := range raw {
		a, d := diffCounts(r.patch)
		out = append(out, diffFile{path: r.path, status: r.status, patch: r.patch, additions: a, deletions: d})
	}
	return out
}

// --- settings accessors (the Diffs section already exists) -----------------

func (m *Model) diffSetting(title string) string {
	for _, s := range m.settings {
		if s.section == "Diffs" && s.title == title {
			if len(s.values) > 0 {
				return s.values[s.idx]
			}
			return ""
		}
	}
	return ""
}

func (m *Model) setDiffSetting(title, value string) {
	for i := range m.settings {
		if m.settings[i].section == "Diffs" && m.settings[i].title == title {
			for j, v := range m.settings[i].values {
				if v == value {
					m.settings[i].idx = j
					return
				}
			}
		}
	}
}

// diffView returns the configured diff view: auto/split/unified.
func (m *Model) diffView() string {
	if v := m.diffSetting("Layout"); v != "" {
		return v
	}
	return "auto"
}

// diffWrapMode returns the configured wrap mode for diffs.
func (m *Model) diffWrapMode() wrapMode {
	if m.diffSetting("Wrapping") == "none" {
		return wrapNone
	}
	return wrapWord
}

func (m *Model) diffTreeEnabled() bool {
	return m.diffSetting("File tree") != "off"
}

func (m *Model) diffSingle() bool {
	return m.diffSetting("Single patch") == "on"
}

// diffSplitView reports whether the transcript shows split diffs
// (ocd transcript::split_view): unified -> false, split -> true,
// auto -> width > 120 (width = transcript width).
func (m *Model) diffSplitView(width int) bool {
	switch m.diffView() {
	case "unified":
		return false
	case "split":
		return true
	default:
		return width > 120
	}
}

// diffViewerSplit reports whether the viewer shows split diffs for a
// pane of the given width (ocd diffview::diff_view_split): split
// needs a pane of at least 100 cells, and the view must not be
// "unified".
func (m *Model) diffViewerSplit(paneW int) bool {
	if paneW < 100 {
		return false
	}
	return m.diffView() != "unified"
}
