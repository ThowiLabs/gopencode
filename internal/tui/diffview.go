package tui

// Diff viewer, ported from ocd's crates/oc-tui/src/app/diffview.rs
// (draw_diff, draw_diff_in, draw_diff_patches, diff_lines,
// draw_diff_tree, diff_command, diff_click, open_diff_help,
// open_diff_source) and crates/oc-tui/src/keymap/defs.rs (the
// diff.* bindings).
//
// The viewer is always full-screen in this stage (ocd's home route;
// the session side panel is not implemented yet). Esc/q returns to
// the view it came from. The `v`/`b`/`s` keys write back to the
// Diffs settings (Layout/File tree/Single patch), like ocd writes
// them to the user config.

import (
	"image/color"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// diffViewer is ocd's DiffViewer (only the fields this stage uses).
type diffViewer struct {
	mode    string // "branch" | "committed" | "working"
	base    string // "main"
	files   []diffFile
	selected int // file index, -1 = none
	scroll  int
	reviewed map[string]bool
	exhausted int // -1 = none (single mode: last file reviewed)
	// Cached layout from the last render (ocd's dv.total/viewport/
	// file_starts/hunk_starts/scroll).
	total    int
	viewport int
	starts   []diffFileStart
	hunks    []int
	headers  map[int][2]string // file index -> (h0, h1) rows
	gPending bool
	gPendingAt time.Time
	returnTo string // "home" or "session"
}

type diffFileStart struct {
	file  int
	start int
}

const diffFullLayoutMinWidth = 88 // FILE_TREE_MIN_WIDTH + inset*2 + panel split/2
const diffMinSplitWidth = 100

func newDiffViewer(returnTo string) *diffViewer {
	return &diffViewer{
		mode:      "branch",
		base:      "main",
		files:     sampleDiffFiles(),
		selected:  -1,
		reviewed:  map[string]bool{},
		exhausted: -1,
		returnTo:  returnTo,
	}
}

func (m *Model) openDiff() {
	returnTo := "home"
	if len(m.cur().messages) > 0 {
		returnTo = "session"
	}
	m.diff = newDiffViewer(returnTo)
	// Live-diff phase 4: the viewer opens on the last turn when
	// it touched files, and on the git diff (as before) when it
	// did not.
	if files := lastTurnDiffFiles(m.cur().messages); len(files) > 0 {
		m.diff.mode = diffSourceLastTurn
		m.diff.files = files
	}
	m.closeDialog()
}

// diffSourceLastTurn is the /diff source for the previous turn
// (live-diff phase 4): the edit/write/patch rows of the last turn,
// rebuilt from the Patch/Files already persisted on the messages —
// never from git, so it works in a working directory with no repo
// at all. A turn starts after the last user message; a slash
// command like /diff is never appended as a user message, so
// opening the viewer cannot empty its own source.
const diffSourceLastTurn = "lastturn"

// lastTurnDiffFiles collects the last turn's changed files as
// viewer cards, one per path, with +N -M from the rows' diffs.
// Rows of an earlier turn are ignored (everything before the last
// user message); pending or failed rows never ran, so they carry
// no diff; read/bash rows touch no file. Two rows touching the
// same path merge into one card: their patches concatenate (every
// patch is hunks only, built by buildUnifiedDiff) and their
// counts add up.
func lastTurnDiffFiles(messages []Message) []diffFile {
	start := 0
	for i, msg := range messages {
		if msg.Role == "user" {
			start = i + 1
		}
	}
	var out []diffFile
	byPath := map[string]int{}
	merge := func(path, status, patch string) {
		path = strings.TrimSpace(path)
		if path == "" || strings.TrimSpace(patch) == "" {
			return
		}
		add, del := diffCounts(patch)
		if i, ok := byPath[path]; ok {
			f := &out[i]
			// The net status wins: created (or deleted) in
			// the turn beats merely modified.
			if status == "added" || status == "deleted" {
				f.status = status
			}
			f.patch = strings.TrimRight(f.patch, "\n") + "\n" + strings.TrimLeft(patch, "\n")
			f.additions += add
			f.deletions += del
			return
		}
		byPath[path] = len(out)
		out = append(out, diffFile{path: path, status: status, patch: patch, additions: add, deletions: del})
	}
	for _, msg := range messages[start:] {
		if msg.Role != "tool" || msg.pending || msg.failed {
			continue
		}
		switch msg.Title {
		case "edit":
			merge(msg.Body, "modified", msg.Patch)
		case "write":
			// handleWrite reports "Created file
			// successfully" for a new file and "Wrote file
			// successfully" for an overwrite; the Detail
			// is that result text.
			status := "modified"
			if strings.HasPrefix(msg.Detail, "Created") {
				status = "added"
			}
			merge(msg.Body, status, msg.Patch)
		case "patch":
			for _, f := range msg.Files {
				merge(f.path, f.status, f.patch)
			}
		}
	}
	return out
}

// setDiffSource switches the viewer to a source (ocd
// diff_source_selected): the git sources show the branch diff, the
// Last turn source shows the previous turn's files rebuilt from
// the messages (lastTurnDiffFiles). The file set changes with the
// source, so the reviewed marks, selection and scroll reset with
// it.
func (m *Model) setDiffSource(mode string) {
	if m.diff == nil {
		return
	}
	m.diff.mode = mode
	if mode == diffSourceLastTurn {
		m.diff.files = lastTurnDiffFiles(m.cur().messages)
	} else {
		m.diff.files = sampleDiffFiles()
	}
	m.diff.reviewed = map[string]bool{}
	m.diff.selected = -1
	m.diff.scroll = 0
	m.diff.exhausted = -1
}

func (m *Model) closeDiff() {
	m.diff = nil
}

// --- layout ---------------------------------------------------------------

type diffLayout struct {
	compact   bool
	treeShown bool
	treeW     int
	inset     int
	paneX     int
	paneW     int
	cw        int
	split     bool
	contentY  int
	contentH  int
	viewY     int
	viewH     int
	footerH   int
}

func (m *Model) diffLayout() diffLayout {
	w, h := m.width, m.height
	compact := w < diffFullLayoutMinWidth
	inset := 2
	if compact {
		inset = 0
	}
	footerH := 0
	if compact {
		footerH = 1
	}
	treeShown := !compact && m.diffTreeEnabled() && len(m.diff.files) > 0
	treeW := 0
	if treeShown {
		treeW = w / 4
		if treeW < 30 {
			treeW = 30
		}
		if treeW > 40 {
			treeW = 40
		}
	}
	contentY := 0
	if !treeShown {
		contentY = 1
	}
	contentH := h - footerH - contentY
	if contentH < 0 {
		contentH = 0
	}
	paneX := treeW
	paneW := w - treeW
	cw := paneW - inset*2
	if cw < 0 {
		cw = 0
	}
	return diffLayout{
		compact:   compact,
		treeShown: treeShown,
		treeW:     treeW,
		inset:     inset,
		paneX:     paneX,
		paneW:     paneW,
		cw:        cw,
		split:     m.diffViewerSplit(cw),
		contentY:  contentY,
		contentH:  contentH,
		viewY:     contentY + 1,
		viewH:     contentH - 1,
		footerH:   footerH,
	}
}

// diffSourceLabel is ocd diffview::source_label: (label, description).
func diffSourceLabel(mode string) (string, string) {
	switch mode {
	case "committed":
		return "Committed", "Branch commits only"
	case "working":
		return "Uncommitted", "Local changes only"
	case diffSourceLastTurn:
		return "Last turn", "Changes from the previous turn"
	default:
		return "All", "Branch + local changes"
	}
}

// diffDetail is ocd diffview::diff_detail for the header.
func (m *Model) diffDetail() string {
	// The Last turn source has no base to diff against.
	if m.diff.mode == diffSourceLastTurn {
		return ""
	}
	if m.diff.mode == "working" {
		return "vs HEAD"
	}
	return "vs " + strings.TrimPrefix(strings.TrimPrefix(m.diff.base, "refs/heads/"), "refs/remotes/")
}

// diffHeaderText is the viewer header: the source label, plus the
// base ("vs main" / "vs HEAD") for the git sources. The Last turn
// source shows the label alone.
func (m *Model) diffHeaderText() string {
	label, _ := diffSourceLabel(m.diff.mode)
	if detail := m.diffDetail(); detail != "" {
		return label + " · " + detail
	}
	return label
}

// diffVisibleFiles is ocd diffview::visible_files.
func (m *Model) diffVisibleFiles() []int {
	order := patchOrder(m.diff.files)
	if m.diffSingle() {
		sel := m.diff.selected
		if sel < 0 && len(order) > 0 {
			sel = order[0]
		}
		if sel < 0 {
			return nil
		}
		return []int{sel}
	}
	return order
}

// diffCurrentFile is ocd diffview::diff_current_file.
func (m *Model) diffCurrentFile() int {
	for i := len(m.diff.starts) - 1; i >= 0; i-- {
		if m.diff.starts[i].start <= m.diff.scroll {
			return m.diff.starts[i].file
		}
	}
	if len(m.diff.starts) > 0 {
		return m.diff.starts[0].file
	}
	return -1
}

// diffEnsureCache populates the cached card rows (starts, hunks,
// headers, total, viewport) the key and mouse handlers need. The
// renderer calls it too; it is pure (a function of the size, the
// settings and the diff state).
func (m *Model) diffEnsureCache() {
	d := m.diff
	l := m.diffLayout()
	lines, starts, hunks, headers := m.diffCardRows(l)
	d.total = len(lines)
	viewH := l.viewH
	if viewH < 0 {
		viewH = 0
	}
	d.viewport = viewH
	d.starts = starts
	d.hunks = hunks
	d.headers = headers
	if maxScroll := d.total - d.viewport; maxScroll < 0 {
		d.scroll = 0
	} else if d.scroll > maxScroll {
		d.scroll = maxScroll
	}
}

// --- card rows (ocd diffview::diff_lines) ---------------------------------

// diffCardRows builds the patch column rows (full pane width,
// insets included) plus file starts, hunk starts and each file's
// header rows.
func (m *Model) diffCardRows(l diffLayout) ([]string, []diffFileStart, []int, map[int][2]string) {
	d := m.diff
	var out []string
	var starts []diffFileStart
	var hunks []int
	headers := map[int][2]string{}
	visible := m.diffVisibleFiles()
	surface := bgBase // l.surface: full screen keeps the base background
	for k, fi := range visible {
		f := d.files[fi]
		reviewed := d.reviewed[f.path]
		card := diffBG
		if reviewed {
			card = bgRaised
		}
		if k > 0 {
			out = append(out, diffGapRow(l, card, "▄", surface))
		}
		starts = append(starts, diffFileStart{file: fi, start: len(out)})
		// Header row h0: left_pad + dir + name + fill + counts.
		leftPad := 1
		if l.compact {
			leftPad = 2
		}
		var right []cell
		if reviewed {
			right = append(right, cell{ch: '✓', fg: colorOf(fgMuted), bg: colorOf(card)})
			right = append(right, cell{ch: ' ', fg: colorOf(fgMuted), bg: colorOf(card)})
		}
		addStr := "+" + itoa(f.additions)
		delStr := " -" + itoa(f.deletions)
		addFG := diffAddedText
		delFG := diffRemovedText
		if reviewed {
			addFG, delFG = fgMuted, fgMuted
		}
		for _, r := range addStr {
			right = append(right, cell{ch: r, fg: colorOf(addFG), bg: colorOf(card)})
		}
		for _, r := range delStr {
			right = append(right, cell{ch: r, fg: colorOf(delFG), bg: colorOf(card)})
		}
		rw := len(right)
		countsW := len(itoa(f.additions)) + len(itoa(f.deletions)) + 5
		if reviewed {
			countsW += 2
		}
		path := truncateFilePath(f.path, maxInt(1, l.cw-countsW-2))
		dir, name := "", path
		if i := strings.LastIndex(path, "/"); i >= 0 {
			dir, name = path[:i+1], path[i+1:]
		}
		var hs []cell
		for _, r := range strings.Repeat(" ", leftPad) {
			hs = append(hs, cell{ch: r, fg: rgbOf(8, 8, 8), bg: colorOf(card)})
		}
		nameFG := fgBase
		if reviewed {
			nameFG = fgMuted
		}
		for _, r := range dir {
			hs = append(hs, cell{ch: r, fg: colorOf(fgMuted), bg: colorOf(card)})
		}
		for _, r := range name {
			hs = append(hs, cell{ch: r, fg: colorOf(nameFG), bg: colorOf(card)})
		}
		fill := l.cw - len(hs) - rw - 1
		for i := 0; i < fill; i++ {
			hs = append(hs, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(card)})
		}
		hs = append(hs, right...)
		h0 := diffCardRow(l, hs, card, surface)
		var h1 string
		if reviewed {
			h1 = diffGapRow(l, card, "▀", surface)
		} else {
			h1 = diffCardRow(l, nil, card, surface)
		}
		headers[fi] = [2]string{h0, h1}
		out = append(out, h0, h1)
		if reviewed {
			continue
		}
		gutterPad := 0
		if l.compact {
			gutterPad = 1
		}
		split := l.split && f.status == "modified"
		hunks0 := parsePatch(f.patch)
		baseLine := len(out)
		rendered, hunkRows := renderDiffRows(hunks0, l.cw, split, gutterPad, wrapChar, filetypeFor(f.path))
		for _, r := range hunkRows {
			hunks = append(hunks, baseLine+r)
		}
		for _, line := range rendered {
			out = append(out, diffCardRow(l, parseLine(line), card, surface))
		}
	}
	return out, starts, hunks, headers
}

// diffCardRow wraps card cells in the pane insets (ocd diff_lines
// row()): surface insets around the card's cells, cells without a
// background take the card background.
func diffCardRow(l diffLayout, segs []cell, card color.Color, surface color.Color) string {
	var row []cell
	for i := 0; i < l.inset; i++ {
		row = append(row, cell{ch: ' ', fg: colorOf(surface), bg: colorOf(surface)})
	}
	used := 0
	for _, c := range segs {
		if !c.bg.hasColor {
			c.bg = colorOf(card)
		}
		row = append(row, c)
		used++
	}
	for i := used; i < l.cw; i++ {
		row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(card)})
	}
	for i := 0; i < l.inset; i++ {
		row = append(row, cell{ch: ' ', fg: colorOf(surface), bg: colorOf(surface)})
	}
	return renderCells(row)
}

// diffGapRow is ocd diff_lines gap(): a half row of base background,
// the card's colour over its width.
func diffGapRow(l diffLayout, card color.Color, glyph string, surface color.Color) string {
	var row []cell
	for i := 0; i < l.inset; i++ {
		row = append(row, cell{ch: []rune(glyph)[0], fg: colorOf(surface), bg: colorOf(bgBase)})
	}
	for i := 0; i < l.cw; i++ {
		row = append(row, cell{ch: []rune(glyph)[0], fg: colorOf(card), bg: colorOf(bgBase)})
	}
	for i := 0; i < l.inset; i++ {
		row = append(row, cell{ch: []rune(glyph)[0], fg: colorOf(surface), bg: colorOf(bgBase)})
	}
	return renderCells(row)
}

// --- full view ------------------------------------------------------------

// renderDiffView renders the whole viewer (ocd draw_diff_in).
func (m *Model) renderDiffView() []string {
	d := m.diff
	l := m.diffLayout()
	w, h := m.width, m.height
	rows := make([]string, h)
	for i := range rows {
		rows[i] = baseSpaces(w)
	}
	// No-tree header (row 0).
	if !l.treeShown {
		top := 0
		x := 2
		right := w - 2
		if l.compact {
			right = w - 1
		}
		label, _ := diffSourceLabel(d.mode)
		count := itoa(len(d.reviewed)) + "/" + itoa(len(d.files))
		segs := m.diffHeaderText()
		room := right - x - len(count) - 1
		if room < 0 {
			room = 0
		}
		segRunes := []rune(segs)
		if len(segRunes) > room {
			segRunes = segRunes[:room]
		}
		row := make([]cell, 0, w)
		for i := 0; i < x; i++ {
			row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bgBase)})
		}
		for _, r := range segRunes {
			fg := colorOf(fgMuted)
			row = append(row, cell{ch: r, fg: fg, bg: colorOf(bgBase)})
		}
		// The label is bold in ocd (action.secondary); the cells
		// builder marks bold per cell.
		for i := 0; i < len(label) && i < len(row)-x; i++ {
			row[x+i].bold = true
		}
		for len(row) < right-len(count) {
			row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bgBase)})
		}
		for _, r := range count {
			row = append(row, cell{ch: r, fg: colorOf(fgMuted), bg: colorOf(bgBase)})
		}
		for len(row) < w {
			row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bgBase)})
		}
		if !l.compact {
			row[w-1] = cell{ch: '?', fg: colorOf(fgBase), bg: colorOf(bgBase)}
		}
		rows[top] = renderCells(row)
	}
	// Cards (and their top edge).
	lines, starts, hunks, headers := m.diffCardRows(l)
	total := len(lines)
	viewH := l.viewH
	if viewH < 0 {
		viewH = 0
	}
	d.total = total
	d.viewport = viewH
	d.starts = starts
	d.hunks = hunks
	d.headers = headers
	scroll := d.scroll
	if maxScroll := total - viewH; maxScroll < 0 {
		scroll = 0
	} else if scroll > maxScroll {
		scroll = maxScroll
	}
	d.scroll = scroll
	// Fixed top edge: the colour of the card at the top of the view.
	edge := diffBG
	for i := len(starts) - 1; i >= 0; i-- {
		if starts[i].start <= scroll {
			if d.reviewed[d.files[starts[i].file].path] {
				edge = bgRaised
			}
			break
		}
	}
	edgeRow := make([]cell, 0, w)
	for i := 0; i < l.paneX+l.inset; i++ {
		edgeRow = append(edgeRow, cell{ch: ' ', fg: colorOf(bgBase), bg: colorOf(bgBase)})
	}
	for i := 0; i < l.paneW-l.inset*2; i++ {
		edgeRow = append(edgeRow, cell{ch: ' ', fg: colorOf(edge), bg: colorOf(edge)})
	}
	for len(edgeRow) < w {
		edgeRow = append(edgeRow, cell{ch: ' ', fg: colorOf(bgBase), bg: colorOf(bgBase)})
	}
	if l.contentY < h {
		rows[l.contentY] = renderCells(edgeRow)
	}
	// Card rows in the view.
	for i := 0; i < viewH; i++ {
		y := l.viewY + i
		if y >= h {
			break
		}
		li := scroll + i
		if li >= len(lines) {
			break
		}
		cells := parseLine(lines[li])
		row := make([]cell, 0, w)
		for x := 0; x < l.paneX; x++ {
			row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bgBase)})
		}
		row = append(row, cells...)
		for len(row) < w {
			row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bgBase)})
		}
		rows[y] = renderCells(row)
	}
	// Sticky header: the card containing the top line sticks to the
	// top while the scroll is inside it.
	for i := len(starts) - 1; i >= 0; i-- {
		fi, start := starts[i].file, starts[i].start
		if start > scroll {
			continue
		}
		end := total
		for _, s := range starts {
			if s.start > start && s.start-1 < end {
				end = s.start - 1
			}
		}
		if scroll > start && scroll+2 <= end {
			if h0h1, ok := headers[fi]; ok {
				for k := 0; k < 2; k++ {
					y := l.viewY + k
					if y >= h {
						break
					}
					cells := parseLine(h0h1[k])
					row := make([]cell, 0, w)
					for x := 0; x < l.paneX; x++ {
						row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bgBase)})
					}
					row = append(row, cells...)
					for len(row) < w {
						row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bgBase)})
					}
					rows[y] = renderCells(row)
				}
			}
		}
		break
	}
	// File tree.
	if l.treeShown {
		m.renderDiffTree(rows, l)
	}
	// Compact footer.
	if l.compact {
		y := h - 1
		row := make([]cell, 0, w)
		for i := 0; i < w; i++ {
			row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(bgBase)})
		}
		left := "escape"
		for i, r := range left {
			row[2+i] = cell{ch: r, fg: rgbOf(35, 52, 75), bg: colorOf(bgBase)}
		}
		for i, r := range " close" {
			row[2+len(left)+i] = cell{ch: r, fg: colorOf(fgMuted), bg: colorOf(bgBase)}
		}
		right := "? see all"
		x := w - 1 - len(right)
		for i, r := range right {
			fg := colorOf(fgMuted)
			if i == 0 {
				fg = colorOf(fgBase)
			}
			row[x+i] = cell{ch: r, fg: fg, bg: colorOf(bgBase)}
		}
		rows[y] = renderCells(row)
	}
	return rows
}

// renderDiffTree draws the file tree pane (ocd draw_diff_tree).
func (m *Model) renderDiffTree(rows []string, l diffLayout) {
	d := m.diff
	w := m.width
	// Tree pane background.
	for y := l.contentY; y < l.contentY+l.contentH && y < len(rows); y++ {
		cells := parseLine(rows[y])
		for x := 0; x < l.treeW && x < len(cells); x++ {
			cells[x].bg = colorOf(diffBG)
			cells[x].fg = colorOf(diffBG)
		}
		rows[y] = renderCells(cells)
	}
	innerX := 2
	innerY := l.contentY + 1
	innerW := l.treeW - 4
	innerH := l.contentH - 2
	if innerW < 1 || innerH < 1 {
		return
	}
	label, _ := diffSourceLabel(d.mode)
	count := itoa(len(d.reviewed)) + "/" + itoa(len(d.files))
	// Header row.
	{
		y := innerY
		row := parseLine(rows[y])
		for len(row) < w {
			row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(diffBG)})
		}
		segs := m.diffHeaderText()
		room := innerW - len(count) - 1
		if room < 0 {
			room = 0
		}
		segRunes := []rune(segs)
		if len(segRunes) > room {
			segRunes = segRunes[:room]
		}
		for i, r := range segRunes {
			row[innerX+i] = cell{ch: r, fg: colorOf(fgMuted), bg: colorOf(diffBG)}
		}
		for i := 0; i < len([]rune(label)); i++ {
			row[innerX+i].bold = true
		}
		cx := innerX + innerW - len(count)
		for i, r := range count {
			row[cx+i] = cell{ch: r, fg: colorOf(fgMuted), bg: colorOf(diffBG)}
		}
		rows[y] = renderCells(row)
	}
	// Tree rows.
	tree := treeRows(d.files)
	contentW := innerW - 2 // minus FILE_TREE_STATUS_WIDTH + 1
	footerH := 3
	listH := innerH - 2 - footerH
	if listH < 0 {
		listH = 0
	}
	selectedRow := 0
	if d.selected >= 0 {
		for i, r := range tree {
			if r.file == d.selected {
				selectedRow = i
				break
			}
		}
	}
	start := 0
	if listH > 0 {
		start = selectedRow - (listH - 1)
		if start < 0 {
			start = 0
		}
	}
	for i, r := range tree {
		if i < start {
			continue
		}
		if i-start >= listH {
			break
		}
		y := innerY + 2 + (i - start)
		if y >= len(rows) {
			break
		}
		row := parseLine(rows[y])
		for len(row) < w {
			row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(diffBG)})
		}
		indent := strings.Repeat("│ ", min(r.depth, maxInt(0, (contentW-3)/2)))
		marker := "▾ "
		if r.file >= 0 {
			marker = "≡ "
		}
		nw := contentW - len([]rune(indent)) - len([]rune(marker))
		if nw < 0 {
			nw = 0
		}
		name := r.name
		if r.file >= 0 {
			name = truncateFilePath(r.name, nw)
		} else {
			name = truncateChain(r.name, nw)
		}
		reviewed := false
		if r.file >= 0 {
			reviewed = d.reviewed[d.files[r.file].path]
		}
		isSelected := r.file >= 0 && r.file == d.selected
		nameFG := fgBase
		if r.file < 0 {
			nameFG = fgMuted
		} else if isSelected {
			nameFG = accent
		} else if reviewed {
			nameFG = fgMuted
		}
		x := innerX
		for _, ch := range indent {
			row[x] = cell{ch: ch, fg: colorOf(diffTreeRail), bg: colorOf(diffBG)}
			x++
		}
		for _, ch := range marker {
			row[x] = cell{ch: ch, fg: colorOf(diffTreeFaint), bg: colorOf(diffBG)}
			x++
		}
		for _, ch := range name {
			c := cell{ch: ch, fg: colorOf(nameFG), bg: colorOf(diffBG)}
			if isSelected {
				c.bold = true
			}
			row[x] = c
			x++
		}
		if r.file >= 0 {
			status := "?"
			switch d.files[r.file].status {
			case "modified":
				status = "M"
			case "added":
				status = "A"
			case "deleted":
				status = "D"
			}
			if reviewed {
				status = "✓"
			}
			sc := fgMuted
			if !reviewed {
				switch d.files[r.file].status {
				case "added":
					sc = diffAddedText
				case "deleted":
					sc = diffRemovedText
				}
			}
			sx := innerX + innerW - 1
			row[sx] = cell{ch: []rune(status)[0], fg: colorOf(sc), bg: colorOf(diffBG)}
		}
		rows[y] = renderCells(row)
	}
	// Footer: "? help" two rows above the inner bottom.
	{
		y := innerY + innerH - 2
		if y >= 0 && y < len(rows) {
			row := parseLine(rows[y])
			for len(row) < w {
				row = append(row, cell{ch: ' ', fg: rgbOf(8, 8, 8), bg: colorOf(diffBG)})
			}
			row[innerX] = cell{ch: '?', fg: colorOf(fgBase), bg: colorOf(diffBG)}
			for i, r := range " help" {
				row[innerX+1+i] = cell{ch: r, fg: colorOf(fgMuted), bg: colorOf(diffBG)}
			}
			rows[y] = renderCells(row)
		}
	}
}

// --- keys (ocd diffview::diff_command) ------------------------------------

func (m *Model) diffScrollTo(line int) {
	d := m.diff
	maxScroll := d.total - d.viewport
	if maxScroll < 0 {
		maxScroll = 0
	}
	if line < 0 {
		line = 0
	}
	if line > maxScroll {
		line = maxScroll
	}
	d.scroll = line
}

func (m *Model) diffHandleKey(msg tea.KeyMsg) bool {
	d := m.diff
	if d == nil {
		return false
	}
	m.diffEnsureCache()
	// The `gg` first-file sequence: a lone `g` arms it for 2s
	// (ocd's keymap matches the two-key sequence); any other key
	// clears the pending `g`.
	if msg.String() == "g" {
		if d.gPending && time.Since(d.gPendingAt) <= 2*time.Second {
			d.gPending = false
			m.diffScrollTo(0)
		} else {
			d.gPending = true
			d.gPendingAt = time.Now()
		}
		return true
	}
	d.gPending = false
	switch msg.String() {
	case "esc", "q":
		m.closeDiff()
		return true
	case "j", "down":
		m.diffScrollTo(d.scroll + 1)
		return true
	case "k", "up":
		m.diffScrollTo(d.scroll - 1)
		return true
	case "pagedown", "ctrl+f":
		m.diffScrollTo(d.scroll + maxInt(1, d.viewport))
		return true
	case "pageup", "ctrl+b":
		m.diffScrollTo(d.scroll - maxInt(1, d.viewport))
		return true
	case "ctrl+d":
		m.diffScrollTo(d.scroll + maxInt(1, d.viewport)/2)
		return true
	case "ctrl+u":
		m.diffScrollTo(d.scroll - maxInt(1, d.viewport)/2)
		return true
	case "home":
		m.diffScrollTo(0)
		return true
	case "end", "G":
		m.diffScrollTo(1 << 30)
		return true
	case "]":
		for _, h := range d.hunks {
			if h > d.scroll {
				m.diffScrollTo(h)
				break
			}
		}
		return true
	case "[":
		for i := len(d.hunks) - 1; i >= 0; i-- {
			if d.hunks[i] < d.scroll {
				m.diffScrollTo(d.hunks[i])
				break
			}
		}
		return true
	case "n", "alt+down":
		m.diffNextFile(1)
		return true
	case "p", "alt+up":
		m.diffNextFile(-1)
		return true
	case "b":
		l := m.diffLayout()
		if l.compact {
			return true
		}
		if m.diffTreeEnabled() {
			m.setDiffSetting("File tree", "off")
		} else {
			m.setDiffSetting("File tree", "on")
		}
		return true
	case "s":
		cur := d.selected
		if cur < 0 {
			cur = m.diffCurrentFile()
		}
		if cur < 0 {
			if order := patchOrder(d.files); len(order) > 0 {
				cur = order[0]
			}
		}
		d.selected = cur
		if m.diffSingle() {
			m.setDiffSetting("Single patch", "off")
		} else {
			m.setDiffSetting("Single patch", "on")
		}
		m.diffScrollTo(0)
		return true
	case "d":
		m.openDialog(dialogDiffSource)
		return true
	case "v":
		l := m.diffLayout()
		if l.cw < diffMinSplitWidth {
			return true
		}
		if l.split {
			m.setDiffSetting("Layout", "unified")
		} else {
			m.setDiffSetting("Layout", "split")
		}
		return true
	case "m":
		m.diffMarkReviewed()
		return true
	case "?":
		m.openDialog(dialogDiffHelp)
		return true
	case "f":
		// Fullscreen toggle: only the session panel has one;
		// this viewer is already full-screen.
		return true
	}
	// Any other key is swallowed: while the viewer is open the
	// composer does not see keys.
	return true
}

// diffNextFile moves to the next/previous file (ocd
// diff.next_file/diff.previous_file).
func (m *Model) diffNextFile(dir int) {
	d := m.diff
	order := patchOrder(d.files)
	if len(order) == 0 {
		return
	}
	cur := d.selected
	if cur < 0 {
		cur = m.diffCurrentFile()
	}
	next := order[0]
	if cur >= 0 {
		for i, f := range order {
			if f == cur {
				j := i + dir
				if j < 0 {
					j = 0
				}
				if j >= len(order) {
					j = len(order) - 1
				}
				next = order[j]
				break
			}
		}
	}
	d.selected = next
	d.exhausted = -1
	if m.diffSingle() {
		m.diffScrollTo(0)
		return
	}
	for _, s := range d.starts {
		if s.file == next {
			m.diffScrollTo(s.start)
			return
		}
	}
}

// diffMarkReviewed toggles the current file reviewed (ocd
// diff.mark_reviewed); in single mode it advances to the next file,
// and stays put on the last one (exhausted).
func (m *Model) diffMarkReviewed() {
	d := m.diff
	cur := d.selected
	if cur < 0 {
		cur = m.diffCurrentFile()
	}
	if cur < 0 || cur == d.exhausted {
		return
	}
	f := d.files[cur]
	reviewed := d.reviewed[f.path]
	if reviewed {
		delete(d.reviewed, f.path)
	} else {
		d.reviewed[f.path] = true
	}
	if m.diffSingle() && !reviewed {
		order := patchOrder(d.files)
		next := cur
		for i, fi := range order {
			if fi == cur && i+1 < len(order) {
				next = order[i+1]
			}
		}
		d.selected = next
		if next == cur {
			d.exhausted = cur
		} else {
			d.exhausted = -1
		}
	} else {
		d.selected = cur
	}
}

// diffFileClick selects a file from the tree or a card header (ocd
// diff_click "diff.file:N").
func (m *Model) diffFileClick(fi int) {
	d := m.diff
	d.selected = fi
	d.exhausted = -1
	if m.diffSingle() {
		m.diffScrollTo(0)
		return
	}
	for _, s := range d.starts {
		if s.file == fi {
			m.diffScrollTo(s.start)
			return
		}
	}
}

// --- mouse ------------------------------------------------------------------

// diffMouseAt maps a viewer coordinate to an action: it returns
// ("close"|"help"|"source"|"file", fileIndex).
func (m *Model) diffMouseAt(x, y int) (string, int) {
	m.diffEnsureCache()
	d := m.diff
	l := m.diffLayout()
	w, h := m.width, m.height
	// Compact footer: left closes, right opens help.
	if l.compact && y == h-1 {
		if x >= 2 && x < 2+len("escape close") {
			return "close", -1
		}
		if x >= w-1-len("? see all") {
			return "help", -1
		}
		return "", -1
	}
	// No-tree header: the label opens the source dialog, the '?'
	// opens help (ocd's hit is the label room, not the count).
	if !l.treeShown && y == 0 {
		if x == w-1 && !l.compact {
			return "help", -1
		}
		right := w - 2
		if l.compact {
			right = w - 1
		}
		if x >= 2 && x < right-len("0/5")-1 {
			return "source", -1
		}
		return "", -1
	}
	if l.treeShown {
		// Tree header: the label opens the source dialog.
		if y == l.contentY+1 && x >= 2 && x < l.treeW-2 {
			return "source", -1
		}
		// Tree footer: "? help".
		if y == l.contentY+l.contentH-3 && x >= 2 && x < 2+len("? help") {
			return "help", -1
		}
		// Tree rows: select the file.
		tree := treeRows(d.files)
		innerY := l.contentY + 1
		innerH := l.contentH - 2
		listH := innerH - 2 - 3
		if listH < 0 {
			listH = 0
		}
		selectedRow := 0
		if d.selected >= 0 {
			for i, r := range tree {
				if r.file == d.selected {
					selectedRow = i
					break
				}
			}
		}
		start := 0
		if listH > 0 {
			start = selectedRow - (listH - 1)
			if start < 0 {
				start = 0
			}
		}
		if y >= innerY+2 && x < l.treeW {
			idx := start + (y - (innerY + 2))
			if idx >= 0 && idx < len(tree) && tree[idx].file >= 0 {
				return "file", tree[idx].file
			}
			return "", -1
		}
	}
	// Card headers: select the file.
	if y >= l.viewY && y < l.viewY+l.viewH {
		li := d.scroll + (y - l.viewY)
		for _, s := range d.starts {
			if s.start == li {
				return "file", s.file
			}
		}
	}
	return "", -1
}

// diffMouseWheel scrolls the viewer 3 lines per tick (the transcript
// wheel speed).
func (m *Model) diffMouseWheel(up bool) {
	m.diffEnsureCache()
	if up {
		m.diffScrollTo(m.diff.scroll - 3)
	} else {
		m.diffScrollTo(m.diff.scroll + 3)
	}
}

// --- help dialog ------------------------------------------------------------

// diffHelpRows builds the "Diff shortcuts" dialog rows (ocd
// open_diff_help: a centred TextDialog, title + close label, groups
// Review/Scroll/View, key column 17 + 2 spaces + label).
func (m *Model) diffHelpRows() []string {
	l := m.diffLayout()
	single := m.diffSingle()
	view := [][2]string{
		{"v", "Split / unified"},
		{"s", "All files / single file"},
	}
	if !l.compact {
		view = append(view, [2]string{"b", "Show / hide file tree"})
	}
	view = append(view, [2]string{"d", "Switch diff source"})
	view = append(view, [2]string{"escape / q", "Close diff viewer"})
	markLabel := "Review + collapse / reopen"
	if single {
		markLabel = "Review + next / reopen"
	}
	groups := []struct {
		title string
		rows  [][2]string
	}{
		{"Review", [][2]string{
			{"n / alt+↓", "Next file"},
			{"p / alt+↑", "Previous file"},
			{"m", markLabel},
			{"] / [", "Next / previous change"},
			{"right-click", "File menu (heading or tree)"},
		}},
		{"Scroll", [][2]string{
			{"j / k", "Down / up"},
			{"ctrl+d / ctrl+u", "Half page down / up"},
			{"pgdn / pgup", "Page down / up"},
			{"g g / shift+g", "First / last"},
		}},
		{"View", view},
	}
	d := &listDialog{
		title: "Diff shortcuts", titleWhite: true, headerRight: "esc close", indent: 3,
	}
	var rows []string
	rows = append(rows, d.blankRow())
	rows = append(rows, d.headerRow())
	rows = append(rows, d.blankRow())
	for gi, g := range groups {
		if gi > 0 {
			rows = append(rows, d.blankRow())
		}
		// Section titles are bold base in ocd (the shared
		// sectionRow is muted+bold, for the settings lists).
		rows = append(rows, dialogSpaces(3)+dlgStyle(fgBase, true).Render(g.title)+dialogSpaces(dialogWidth-3-len(g.title)))
		for _, r := range g.rows {
			key := r[0]
			if len(key) < 17 {
				key += strings.Repeat(" ", 17-len(key))
			}
			line := lipgloss.NewStyle().Foreground(fgBase).Background(dialogBG).Render(key) +
				lipgloss.NewStyle().Foreground(fgBase).Background(dialogBG).Render("  ") +
				lipgloss.NewStyle().Foreground(fgMuted).Background(dialogBG).Render(r[1])
			rows = append(rows, dialogSpaces(3)+line+dialogSpaces(dialogWidth-3-lipgloss.Width(key)-2-lipgloss.Width(r[1])))
		}
	}
	rows = append(rows, d.blankRow())
	return rows
}

// diffHelpTop returns the top row for the vertically centred help
// dialog (ocd Dialog::text with centered=true).
func (m *Model) diffHelpTop() int {
	rows := m.diffHelpRows()
	top := (m.height - len(rows)) / 2
	if top < 0 {
		top = 0
	}
	return top
}

// --- source dialog ----------------------------------------------------------

// diffSourceDialog builds the "Diff source" select dialog (ocd
// open_diff_source, without the Base row: stage 1 offers the three
// git sources; the branch picker is not implemented yet). The
// fourth row is the live-diff phase 4 source: the previous turn's
// changes, rebuilt from the messages instead of git.
func (m *Model) diffSourceDialog() *listDialog {
	modes := []string{"branch", "committed", "working", diffSourceLastTurn}
	var rows []dialogRow
	var lines []listLine
	for _, mode := range modes {
		label, desc := diffSourceLabel(mode)
		padded := label
		for len(padded) < 11 {
			padded += " "
		}
		rows = append(rows, dialogRow{
			label:        padded,
			detail:       desc,
			detailInline: true,
			marker:       mode == m.diff.mode,
			action:       "diff-source:" + mode,
		})
		lines = append(lines, listLine{kind: lineItem, row: rows[len(rows)-1]})
	}
	return &listDialog{
		title: "Diff source", titleWhite: true, headerRight: "esc", indent: 4,
		list:          lines,
		trailingBlank: true,
	}
}
