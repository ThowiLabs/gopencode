package tui

// Shell output collapsing, ported from ocd's
// crates/oc-tui/src/ui/transcript.rs (collapse_tool_output,
// collapse_tail, collapse_command, collapse_shell).
//
// A bash tool call shows its command and output in full when
// expanded, and the collapsed preview when not: the command is cut
// to 2 lines and the output to the last lines with a
// "(N earlier lines)" label. There is no one-line collapse in ocd:
// a bash call is always a block.

import (
	"image/color"
	"fmt"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
)

// collapseToolOutput cuts output to maxLines/maxChars, appending …
// to the last visible line (ocd collapse_tool_output). It returns
// the preview and whether anything was cut.
func collapseToolOutput(output string, maxLines, maxChars int) (string, bool) {
	lines := strings.Split(output, "\n")
	if len(lines) <= maxLines && len([]rune(output)) <= maxChars {
		return output, false
	}
	visible := make([]string, 0, maxLines)
	for _, l := range lines {
		if len(visible) >= maxLines {
			break
		}
		visible = append(visible, l)
	}
	if len(lines) > maxLines && len(visible) > 0 {
		visible[len(visible)-1] += "…"
	}
	preview := strings.Join(visible, "\n")
	if len([]rune(preview)) > maxChars {
		cut := []rune(preview)
		if maxChars > 1 {
			cut = cut[:maxChars-1]
		} else {
			cut = cut[:0]
		}
		return string(cut) + "…", true
	}
	return preview, true
}

// collapseTail keeps the last maxLines-1 lines of output behind a
// "(N earlier lines)" label (ocd collapse_tail).
func collapseTail(output string, maxLines, maxChars int) string {
	lines := strings.Split(output, "\n")
	if len(lines) <= maxLines && len([]rune(output)) <= maxChars {
		return output
	}
	count := len(lines) - (maxLines - 1)
	if count < 1 {
		count = 1
	}
	unit := "lines"
	if count == 1 {
		unit = "line"
	}
	label := "(" + itoa(count) + " earlier " + unit + ")"
	if maxLines <= 1 {
		return label
	}
	tail := lines[maxInt(0, len(lines)-(maxLines-1)):]
	preview := []rune(strings.Join(tail, "\n"))
	available := maxChars - len([]rune(label)) - 1
	if available <= 0 {
		return label
	}
	if len(preview) > available {
		preview = preview[len(preview)-available:]
	}
	return label + "\n" + string(preview)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// collapseCommand cuts a command to maxLines lines of at most
// lineW cells (ocd collapse_command). It returns the cut command,
// whether anything was cut, and how many lines the result uses.
func collapseCommand(input string, maxLines, lineW int) (string, bool, int) {
	var visible []rune
	lines := 1
	w := 0
	overflow := false
	for _, g := range input {
		if g == '\n' {
			if lines >= maxLines {
				overflow = true
				break
			}
			visible = append(visible, g)
			lines++
			w = 0
			continue
		}
		if w+1 > lineW {
			if lines >= maxLines {
				overflow = true
				break
			}
			lines++
			w = 0
		}
		visible = append(visible, g)
		w++
	}
	if !overflow {
		return input, false, lines
	}
	return string(visible), true, lines
}

// collapseShell collapses a shell command and its output to the
// preview ocd shows when the call is not expanded (ocd
// collapse_shell): the command to 2 lines, the output to the tail.
// It returns the collapsed command, the collapsed output, and
// whether anything overflowed.
func collapseShell(input, output string, maxLines, maxChars int) (string, string, bool) {
	if input == "" {
		_, of := collapseToolOutput(output, maxLines, maxChars)
		if of {
			return "", collapseTail(output, maxLines, maxChars), of
		}
		return "", output, of
	}
	cmdLines := maxLines
	if cmdLines > 2 {
		cmdLines = 2
	}
	lineChars := maxChars / maxInt(1, maxLines)
	if lineChars < 1 {
		lineChars = 1
	}
	cmd, cmdOf, used := collapseCommand(input, cmdLines, lineChars)
	if output == "" {
		return cmd, "", cmdOf
	}
	lines := maxLines - (used + 1)
	if lines < 1 {
		lines = 1
	}
	chars := maxChars - len([]rune(cmd)) - 2
	if chars < 1 {
		chars = 1
	}
	_, of := collapseToolOutput(output, lines, chars)
	if of {
		return cmd, collapseTail(output, lines, chars), true
	}
	return cmd, output, cmdOf || of
}

// --- transcript tool blocks (ocd transcript::block) -----------------------
// A block is: a bar-only row, the header section, a bar-only row
// between sections, the body lines, and a bar-only row. The bar is
// #080808 on #141414; the content sits after 2 cells of padding.

func toolBlockRow(width int) string {
	return darkBarSeg() + blockSpaces(width-1)
}

// toolBlockLine renders one body/header line: bar + pad 2 + content
// + fill to width (all on #141414).
func toolBlockLine(width int, content string) string {
	fill := width - 3 - lipgloss.Width(content)
	if fill < 0 {
		fill = 0
	}
	return darkBarSeg() + blockSpaces(2) + content + blockSpaces(fill)
}

// toolBlockDiffRow renders one diff row inside a block (ocd
// diff_body): bar + pad 2 + pad 1 + diff (width-7) + pad right 3.
func toolBlockDiffRow(width int, diffRow string) string {
	return darkBarSeg() + blockSpaces(2) + blockSpaces(1) + diffRow + blockSpaces(3)
}

// wrapPlainText wraps plain text with ocd's wrap (split on hard
// newlines first, like text::wrap).
func wrapPlainText(text string, width int, mode wrapMode) []string {
	var out []string
	for _, para := range strings.Split(text, "\n") {
		cells := segsToCells([]hlSeg{{text: para, fg: fgBase}})
		for _, wr := range wrapCells(cells, width, mode) {
			var b strings.Builder
			for _, c := range wr {
				b.WriteRune(c.r)
			}
			out = append(out, b.String())
		}
	}
	return out
}

// wrapHlSegs wraps highlighted segments (Word) keeping the colour
// of each cell.
func wrapHlSegs(segs []hlSeg, width int) [][]hlSeg {
	cells := segsToCells(segs)
	var out [][]hlSeg
	for _, wr := range wrapCells(cells, width, wrapWord) {
		var row []hlSeg
		for _, c := range wr {
			if n := len(row); n > 0 && row[n-1].fg == c.fg && row[n-1].italic == c.italic {
				row[n-1].text += string(c.r)
			} else {
				row = append(row, hlSeg{text: string(c.r), fg: c.fg, italic: c.italic})
			}
		}
		out = append(out, row)
	}
	return out
}

// renderHlSegs renders highlighted segments as one styled string
// on the given background.
func renderHlSegs(segs []hlSeg, bg color.Color) string {
	var b strings.Builder
	for _, s := range segs {
		st := lipgloss.NewStyle().Foreground(s.fg).Background(bg)
		if s.italic {
			st = st.Italic(true)
		}
		b.WriteString(st.Render(s.text))
	}
	return b.String()
}

func blockText(s string, fg color.Color) string {
	return lipgloss.NewStyle().Foreground(fg).Background(bgBlock).Render(s)
}

// renderBashTool renders a bash tool call (ocd shell_display): a
// block with the command (Word-wrapped when expanded, Char-wrapped
// and cut to 2 lines when collapsed), a blank row, and the output
// (Word-wrapped, muted). Expanded shows command and output in full;
// collapsed shows the collapse_shell preview.
func (m *Model) renderBashTool(msg Message, width int) []string {
	input := "$ " + msg.Body
	if msg.executing {
		// A shell command still running: the command line
		// itself carries the spinner + elapsed time, so the
		// row visibly animates in the transcript while the
		// command runs quietly — the shell's output is only
		// collected (persistentShell.run) and lands when the
		// command finishes, so without this the block would
		// sit static for the whole run (screenshot 382).
		// Composed into the input before wrapping, so the
		// wrapped rows still measure what the terminal shows.
		input = m.spinnerGlyph() + " " + input + m.liveToolElapsed()
	}
	output := strings.TrimSpace(msg.Detail)
	maxLines := 10
	maxChars := maxLines * maxInt(20, width-8)
	var cmd, out string
	if msg.expanded {
		cmd, out = input, output
	} else {
		cmd, out, _ = collapseShell(input, output, maxLines, maxChars)
	}
	inner := width - 5
	mode := wrapWord
	if !msg.expanded {
		mode = wrapChar
	}
	cmdLines := wrapPlainText(cmd, inner, mode)
	if !msg.expanded && len(cmdLines) > 2 {
		cmdLines = cmdLines[:2]
	}
	var body []string
	for _, l := range cmdLines {
		body = append(body, toolBlockLine(width, blockText(l, fgBase)))
	}
	if out != "" {
		body = append(body, toolBlockRow(width))
		for _, l := range wrapPlainText(out, inner, wrapWord) {
			body = append(body, toolBlockLine(width, blockText(l, fgMuted)))
		}
	}
	rows := []string{toolBlockRow(width)}
	rows = append(rows, body...)
	rows = append(rows, toolBlockRow(width))
	return rows
}

// renderToolHeader renders a block header ("← Edit <path>",
// "# Wrote <path>"): the label + path, muted, truncated like ocd's
// path_header and Word-wrapped at the inner width.
func (m *Model) renderToolHeader(label, path string, width int) []string {
	max := width - 6 - len([]rune(label))
	if max < 2 {
		max = 2
	}
	header := label + " " + truncateFilePath(path, max)
	var out []string
	for _, l := range wrapPlainText(header, width-5, wrapWord) {
		out = append(out, toolBlockLine(width, blockText(l, fgMuted)))
	}
	return out
}

// diffCountsLabel renders the "+N -M" counts suffix of a diff
// header (ocd change_counts, without the " lines" unit): added
// in diff green, removed in diff red, muted when a side is 0.
func diffCountsLabel(add, del int) string {
	if add == 0 && del == 0 {
		return ""
	}
	var b strings.Builder
	if add > 0 {
		b.WriteString(lipgloss.NewStyle().Foreground(diffAddedText).Background(bgBlock).Render("+" + itoa(add)))
	}
	if add > 0 && del > 0 {
		b.WriteString(lipgloss.NewStyle().Foreground(fgBase).Background(bgBlock).Render(" "))
	}
	if del > 0 {
		b.WriteString(lipgloss.NewStyle().Foreground(diffRemovedText).Background(bgBlock).Render("-" + itoa(del)))
	}
	return b.String()
}

// renderToolHeaderCounts renders a block header like
// renderToolHeader, with the "+N -M" diff counts after the path
// (the header stays one line when it fits: the path is truncated
// to leave room for the counts).
func (m *Model) renderToolHeaderCounts(label, path string, add, del, width int) []string {
	counts := diffCountsLabel(add, del)
	if counts == "" {
		return m.renderToolHeader(label, path, width)
	}
	countsW := lipgloss.Width(counts)
	max := width - 6 - len([]rune(label)) - countsW - 1
	if max < 2 {
		max = 2
	}
	header := label + " " + truncateFilePath(path, max)
	wrapW := width - 5 - countsW
	if wrapW < 1 {
		wrapW = 1
	}
	lines := wrapPlainText(header, wrapW, wrapWord)
	var out []string
	for i, l := range lines {
		content := blockText(l, fgMuted)
		if i == 0 {
			content += blockText(" ", fgMuted) + counts
		}
		out = append(out, toolBlockLine(width, content))
	}
	return out
}

// renderEditTool renders an edit tool call (ocd render_tool "edit"):
// a block with the "← Edit <path>" header (+N -M counts) and the
// diff body. Collapsed (the default) it shows the first
// diffCollapsedLines diff lines behind a "(N more lines, Ctrl+O
// to expand)" footer; expanded (click, like bash/read) it shows
// the whole diff.
func (m *Model) renderEditTool(msg Message, width int) []string {
	hunks := parsePatch(msg.Patch)
	add, del := diffCounts(msg.Patch)
	out := []string{toolBlockRow(width)}
	out = append(out, m.renderToolHeaderCounts("← Edit", msg.Body, add, del, width)...)
	out = append(out, toolBlockRow(width))
	visible, more := hunks, 0
	if !msg.expanded {
		visible, more = collapseDiffHunks(hunks, diffCollapsedLines)
	}
	rows, _ := renderDiffRows(visible, width-7, m.diffSplitView(width), 0, m.diffWrapMode(), filetypeFor(msg.Body))
	for _, r := range rows {
		out = append(out, toolBlockDiffRow(width, r))
	}
	if more > 0 {
		out = append(out, toolBlockLine(width, blockText(fmt.Sprintf("(%d more lines, Ctrl+O to expand)", more), fgMuted)))
	}
	out = append(out, toolBlockRow(width))
	return out
}

// renderWriteTool renders a write tool call (ocd render_tool
// "write"): a block with the "# Wrote <path>" header (+N -M
// counts) and the diff against the previous content — or, for a
// turn saved before the diff existed (Patch empty), the old
// behaviour: the result text rendered as the file content with
// line numbers.
func (m *Model) renderWriteTool(msg Message, width int) []string {
	if msg.Patch != "" {
		hunks := parsePatch(msg.Patch)
		add, del := diffCounts(msg.Patch)
		out := []string{toolBlockRow(width)}
		out = append(out, m.renderToolHeaderCounts("# Wrote", msg.Body, add, del, width)...)
		out = append(out, toolBlockRow(width))
		visible, more := hunks, 0
		if !msg.expanded {
			visible, more = collapseDiffHunks(hunks, diffCollapsedLines)
		}
		rows, _ := renderDiffRows(visible, width-7, m.diffSplitView(width), 0, m.diffWrapMode(), filetypeFor(msg.Body))
		for _, r := range rows {
			out = append(out, toolBlockDiffRow(width, r))
		}
		if more > 0 {
			out = append(out, toolBlockLine(width, blockText(fmt.Sprintf("(%d more lines, Ctrl+O to expand)", more), fgMuted)))
		}
		out = append(out, toolBlockRow(width))
		return out
	}
	content := msg.Detail
	lines := strings.Split(content, "\n")
	nw := maxInt(3, len(itoa(len(lines))))
	codeW := width - 5 - nw - 1
	if codeW < 1 {
		codeW = 1
	}
	out := []string{toolBlockRow(width)}
	out = append(out, m.renderToolHeader("# Wrote", msg.Body, width)...)
	out = append(out, toolBlockRow(width))
	// A pending write has no content yet (Detail is empty): the
	// numbered loop below would render one stray "1" line for the
	// empty string, so there is nothing to number until the
	// result arrives.
	if content != "" {
		for i, l := range lines {
			wrapped := wrapHlSegs(highlightLine(l, filetypeFor(msg.Body)), codeW)
			for k, wl := range wrapped {
				var prefix string
				if k == 0 {
					prefix = fmt.Sprintf("%*d ", nw, i+1)
				} else {
					prefix = strings.Repeat(" ", nw+1)
				}
				row := toolBlockLine(width, blockText(prefix, fgMuted)+renderHlSegs(wl, bgBlock))
				out = append(out, row)
			}
		}
	}
	out = append(out, toolBlockRow(width))
	return out
}

// --- read tool ------------------------------------------------------------
// A read of a file shows the file content in a block (ocd
// render_tool "read"): a "→ Read <path>" header and the lines
// with their numbers, highlighted like write. The content in
// Detail already carries opencode's "<n>: <content>" prefixes
// (runRead); they are stripped and re-rendered so wrapped lines
// get a blank gutter and the original file line numbers survive
// offset reads. Collapsed shows the first lines behind a
// "(N more lines, click to expand)" label; expanded shows the
// whole file. A directory listing is not file content: it stays
// a one-liner (see isReadDirListing, rendered by the default
// case in renderMessage).

// readCollapsedLines is how many lines of a read block show while
// collapsed (bash previews 10 lines the same way).
const readCollapsedLines = 10

// readLine is one line of a read result: its file line number (0
// when the line has none, e.g. the truncation notice) and its
// text without the prefix.
type readLine struct {
	num  int
	text string
}

// parseReadDetail splits a read result into numbered lines. A
// line starting with "<digits>: " contributes that number and
// the rest; anything else (the truncation notice) keeps no
// number.
func parseReadDetail(detail string) []readLine {
	var out []readLine
	for _, l := range strings.Split(detail, "\n") {
		if i := strings.Index(l, ": "); i > 0 {
			if n, err := strconv.Atoi(l[:i]); err == nil {
				out = append(out, readLine{num: n, text: l[i+2:]})
				continue
			}
		}
		out = append(out, readLine{text: l})
	}
	return out
}

// isReadDirListing reports whether a read result is a directory
// listing: one "dir\t<name>" / "file\t<name>" line per entry, no
// line numbers.
func isReadDirListing(detail string) bool {
	if detail == "" {
		return false
	}
	for _, l := range strings.Split(detail, "\n") {
		if l == "" {
			continue
		}
		if !strings.HasPrefix(l, "dir\t") && !strings.HasPrefix(l, "file\t") {
			return false
		}
	}
	return true
}

// renderReadTool renders a read tool call: a block with the
// "→ Read <path>" header and the file content with line numbers.
func (m *Model) renderReadTool(msg Message, width int) []string {
	lines := parseReadDetail(msg.Detail)
	maxNum := 0
	for _, l := range lines {
		if l.num > maxNum {
			maxNum = l.num
		}
	}
	nw := maxInt(3, len(itoa(maxNum)))
	codeW := width - 5 - nw - 1
	if codeW < 1 {
		codeW = 1
	}
	out := []string{toolBlockRow(width)}
	out = append(out, m.renderToolHeader("→ Read", msg.Body, width)...)
	out = append(out, toolBlockRow(width))
	visible := lines
	more := 0
	if !msg.expanded && len(lines) > readCollapsedLines {
		visible = lines[:readCollapsedLines]
		more = len(lines) - readCollapsedLines
	}
	// A pending read has no content yet (Detail is empty):
	// parseReadDetail("") yields one empty line, which would
	// render as a stray blank row under the header — the same
	// stray-line quirk as the pending write (renderWriteTool).
	if msg.Detail != "" {
		for _, l := range visible {
		wrapped := wrapHlSegs(highlightLine(l.text, filetypeFor(msg.Body)), codeW)
		for k, wl := range wrapped {
			var prefix string
			if k == 0 && l.num > 0 {
				prefix = fmt.Sprintf("%*d ", nw, l.num)
			} else {
				prefix = strings.Repeat(" ", nw+1)
			}
			row := toolBlockLine(width, blockText(prefix, fgMuted)+renderHlSegs(wl, bgBlock))
			out = append(out, row)
		}
	}
	}
	if more > 0 {
		label := fmt.Sprintf("(%d more lines, click to expand)", more)
		out = append(out, toolBlockLine(width, blockText(label, fgMuted)))
	}
	out = append(out, toolBlockRow(width))
	return out
}

// diffCollapsedLines is how many diff lines of an edit/write/
// patch block show while collapsed (the same 10 as a read
// preview); the rest hides behind a "(N more lines, Ctrl+O to
// expand)" footer. The limit counts diff lines, not rendered
// rows, so a long wrapped line still counts as one.
const diffCollapsedLines = 10

// previewDiffTail keeps the last maxLines diff lines of a
// provisional diff as one hunk without line numbers: the live
// preview shows what is arriving now (tail -f), and the file has
// not been read yet, so no line is known. A single hunk renders
// no @@ header row (renderDiffRows only shows headers between
// hunks), and zeroed numbers leave the gutter blank.
func previewDiffTail(hunks []diffHunk, maxLines int) []diffHunk {
	var lines []diffLine
	for _, h := range hunks {
		lines = append(lines, h.lines...)
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	for i := range lines {
		lines[i].oldNum = 0
		lines[i].newNum = 0
	}
	if len(lines) == 0 {
		return nil
	}
	return []diffHunk{{lines: lines}}
}

// renderPendingDiffTool renders an edit/write call whose
// arguments are still streaming in (live-diff phase 1): the same
// block header as the finished row, with the provisional diff
// below — the last diffCollapsedLines lines of what has arrived
// so far, no line numbers (the file has not been read yet), and a
// muted "…" while more text is still coming. The preview is
// provisional: the completed call discards it, and the result
// replaces it with the real diff.
func (m *Model) renderPendingDiffTool(msg Message, width int) []string {
	label := "← Edit"
	if msg.Title == "write" {
		label = "# Wrote"
	}
	out := []string{toolBlockRow(width)}
	out = append(out, m.renderToolHeader(label, msg.Body, width)...)
	out = append(out, toolBlockRow(width))
	hunks := previewDiffTail(parsePatch(msg.PendingDiff), diffCollapsedLines)
	rows, _ := renderDiffRows(hunks, width-7, m.diffSplitView(width), 0, m.diffWrapMode(), filetypeFor(msg.Body))
	for _, r := range rows {
		out = append(out, toolBlockDiffRow(width, r))
	}
	out = append(out, toolBlockLine(width, blockText("…", fgMuted)))
	out = append(out, toolBlockRow(width))
	return out
}

// collapseDiffHunks keeps the first maxLines diff lines of hunks
// (a hunk header rides along with its lines) and reports how
// many lines were cut. A hunk cut mid-way keeps its original
// header — its @@ counts describe the whole hunk, and the
// footer below discloses the cut.
func collapseDiffHunks(hunks []diffHunk, maxLines int) ([]diffHunk, int) {
	total := 0
	for _, h := range hunks {
		total += len(h.lines)
	}
	if total <= maxLines {
		return hunks, 0
	}
	var out []diffHunk
	kept := 0
	for _, h := range hunks {
		if kept >= maxLines {
			break
		}
		room := maxLines - kept
		if len(h.lines) <= room {
			out = append(out, h)
			kept += len(h.lines)
			continue
		}
		out = append(out, diffHunk{header: h.header, lines: h.lines[:room]})
		kept += room
	}
	return out, total - kept
}

// renderPatchTool renders a patch tool call (ocd render_tool "patch"
// via patched_files): one block per file with the "# Created" /
// "# Deleted" / "← Patched" header and the diff (or the "+N -M
// lines" counts when there is no patch), separated by blank lines.
func (m *Model) renderPatchTool(msg Message, width int) []string {
	var out []string
	for i, f := range msg.Files {
		if i > 0 {
			out = append(out, "")
		}
		label := "← Patched"
		switch f.status {
		case "added":
			label = "# Created"
		case "deleted":
			label = "# Deleted"
		}
		// A file with a diff shows its +N -M counts in the
		// header, collapsed or not (live-diff phase 2) — the
		// same header edit/write already have; a file without
		// a diff keeps the plain header and the "+N -M lines"
		// body below.
		hasPatch := f.status != "deleted" && strings.Contains(f.patch, "@@")
		out = append(out, toolBlockRow(width))
		if hasPatch {
			add, del := diffCounts(f.patch)
			out = append(out, m.renderToolHeaderCounts(label, f.path, add, del, width)...)
		} else {
			out = append(out, m.renderToolHeader(label, f.path, width)...)
		}
		out = append(out, toolBlockRow(width))
		if hasPatch {
			hunks := parsePatch(f.patch)
			visible, more := hunks, 0
			if !msg.expanded {
				visible, more = collapseDiffHunks(hunks, diffCollapsedLines)
			}
			rows, _ := renderDiffRows(visible, width-7, m.diffSplitView(width), 0, m.diffWrapMode(), filetypeFor(f.path))
			for _, r := range rows {
				out = append(out, toolBlockDiffRow(width, r))
			}
			if more > 0 {
				out = append(out, toolBlockLine(width, blockText(fmt.Sprintf("(%d more lines, Ctrl+O to expand)", more), fgMuted)))
			}
		} else {
			if line := patchCountsLine(f); line != "" {
				out = append(out, toolBlockLine(width, line))
			}
		}
		out = append(out, toolBlockRow(width))
	}
	return out
}

// patchCountsLine renders the "+N -M lines" counts body of a patch
// file without a diff (ocd change_counts).
func patchCountsLine(f diffFile) string {
	if f.additions == 0 && f.deletions == 0 {
		return ""
	}
	var b strings.Builder
	if f.additions > 0 {
		b.WriteString(lipgloss.NewStyle().Foreground(diffAddedText).Background(bgBlock).Render("+" + itoa(f.additions)))
	}
	if f.additions > 0 && f.deletions > 0 {
		b.WriteString(lipgloss.NewStyle().Foreground(fgBase).Background(bgBlock).Render(" "))
	}
	if f.deletions > 0 {
		b.WriteString(lipgloss.NewStyle().Foreground(diffRemovedText).Background(bgBlock).Render("-" + itoa(f.deletions)))
	}
	unit := " lines"
	if f.additions+f.deletions == 1 {
		unit = " line"
	}
	b.WriteString(lipgloss.NewStyle().Foreground(fgBase).Background(bgBlock).Render(unit))
	return b.String()
}

// renderTodoTool renders a todowrite call (ocd transcript.rs
// "todowrite"): once completed with a non-empty list, the list
// as a "# Todos" block — one item per row, the marker beside
// the word-wrapped content (util/todo.rs todo_item: in_progress
// in warning amber, cancelled faint and struck through, the
// rest muted). A cleared list and a failed update are the
// inline ⚙ rows; a call still running shows the spinner row.
func (m *Model) renderTodoTool(msg Message, width int) []string {
	if msg.executing {
		return wrapToolLine(m.liveToolLine("Updating todos…"), width)
	}
	if len(msg.Todos) == 0 {
		label := "Cleared todos"
		if !todoWriteSucceeded(msg.Detail) {
			label = "Todo update failed"
		}
		return wrapToolLine("⚙ "+label, width)
	}
	return renderTodoBlock(msg.Todos, width)
}

// renderTodoBlock is the "# Todos" block on its own, so the
// transcript can also show the session's live list when no
// todowrite row carries it (transcriptLines in model.go).
func renderTodoBlock(todos []todoItem, width int) []string {
	inner := width - 5
	if inner < 5 {
		inner = 5
	}
	out := []string{toolBlockRow(width)}
	out = append(out, toolBlockLine(width, blockText("# Todos", fgMuted)))
	out = append(out, toolBlockRow(width))
	for _, todo := range todos {
		fg := fgMuted
		switch todo.Status {
		case "in_progress":
			fg = warningFG
		case "cancelled":
			fg = fgFaint
		}
		marker := todoMarker(todo.Status) + " "
		for i, line := range wrapPlainText(todo.Content, inner-len([]rune(marker)), wrapWord) {
			head := marker
			if i > 0 {
				head = strings.Repeat(" ", len([]rune(marker)))
			}
			content := lipgloss.NewStyle().Foreground(fg).Background(bgBlock)
			if todo.Status == "cancelled" {
				content = content.Strikethrough(true)
			}
			out = append(out, toolBlockLine(width,
				blockText(head, fg)+content.Render(line)))
		}
	}
	out = append(out, toolBlockRow(width))
	return out
}
