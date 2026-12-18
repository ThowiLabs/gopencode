package tui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
)

// --- dialog rendering ------------------------------------------------------

// Dialog geometry: centred, top row 8 (measured from every ocd
// dialog capture at 120x32). ocd's dialog sizes (ui/dialog.rs):
// Medium 60 (most dialogs), Large 88 (the session list).
const dialogWidth = 60
const dialogTop = 8

func dialogX(w int) int {
	return dialogXFor(w, dialogNone)
}

// dialogWidthFor is the dialog width for a kind: the session list
// is ocd's Large dialog (88), everything else is Medium (60).
func dialogWidthFor(kind dialogKind) int {
	if kind == dialogSessions {
		return 88
	}
	return dialogWidth
}

// dialogXFor is the centred x of a dialog of the given kind,
// clamped to the terminal (ocd: min(size, term_width - 2)).
func dialogXFor(w int, kind dialogKind) int {
	dw := dialogWidthFor(kind)
	if dw > w-2 {
		dw = w - 2
	}
	if dw < 10 {
		dw = 10
	}
	x := (w - dw) / 2
	if x < 0 {
		x = 0
	}
	return x
}

const (
	lineBlank = iota
	lineSection
	lineItem
)

type listLine struct {
	kind int
	name string // section header
	row  dialogRow
}

type listDialog struct {
	title       string // header title
	titleWhite  bool   // title in white (vs muted search header)
	headerRight string // "esc" or "esc/enter"
	indent      int    // 3 (help) or 4
	width       int    // dialog width in cells (0 = Medium 60)
	subtitle    string
	searchRow   bool
	searchInTitle bool // the header is the search input (ocd's Select search_in_title): the title is its muted placeholder, the typed filter shows in white
	headerFilter string // the filter text shown in the header when searchInTitle
	preFiltered bool // the list is already filtered (skip the renderer's label filter)
	info        string
	footer      *dialogFooter
	footerTrail bool // footer band trailing blank row (help, models)
	desc        string // settings: description of the selected item
	descLines   []string // module settings: the description wrapped over several rows (desc stays the ocd single row)
	selValueWhite bool // settings-style dialog: the selected row's value is white (ocd's choice_text)
	helpBody    []string // help dialog: body text rows
	trailingBlank bool // agents/auth: blank row at the end
	empty       string // shown (muted) when the list has no items
	preFooterBlank bool // blank row between the list and the footer band
	list        []listLine
	maxVisible  int // visible list rows (0 = all)
}

// w is the dialog's width in cells: the explicit width, or the
// Medium default (60).
func (d *listDialog) w() int {
	if d.width > 0 {
		return d.width
	}
	return dialogWidth
}

type dialogFooter struct {
	left  []footerPart
	right []footerPart
}

type footerPart struct {
	text  string
	muted bool
}

// dlgStyle builds a lipgloss style with the given fg on the dialog bg.
func dlgStyle(fg color.Color, bold bool) lipgloss.Style {
	s := lipgloss.NewStyle().Foreground(fg).Background(dialogBG)
	if bold {
		s = s.Bold(true)
	}
	return s
}

func selStyle(fg color.Color, bold bool) lipgloss.Style {
	s := lipgloss.NewStyle().Foreground(fg).Background(selectedBG)
	if bold {
		s = s.Bold(true)
	}
	return s
}

func footStyle(fg color.Color) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(fg).Background(bgRaised)
}

func (d *listDialog) blankRow() string { return dialogSpaces(d.w()) }

func (d *listDialog) headerRow() string {
	title := d.title
	right := d.headerRight
	titleStyle := dlgStyle(fgMuted, false)
	if d.titleWhite {
		titleStyle = dlgStyle(fgBase, false)
	}
	if d.searchInTitle {
		// The header is the search input (ocd's Select
		// search_in_title): the title is its muted placeholder,
		// the typed filter shows in white.
		if d.headerFilter != "" {
			title = d.headerFilter
			titleStyle = dlgStyle(fgBase, false)
		}
	}
	fill := d.w() - d.indent - len(title) - len(right) - d.indent
	if fill < 0 {
		fill = 0
	}
	return dialogSpaces(d.indent) + titleStyle.Render(title) + dialogSpaces(fill) + dlgStyle(fgMuted, false).Render(right) + dialogSpaces(d.indent)
}

func (d *listDialog) sectionRow(name string) string {
	return dialogSpaces(d.indent) + dlgStyle(fgMuted, true).Render(name) + dialogSpaces(d.w()-d.indent-len(name))
}

func (d *listDialog) textRow(s string) string {
	return dialogSpaces(d.indent) + dlgStyle(fgMuted, false).Render(s) + dialogSpaces(d.w()-d.indent-len(s))
}

// infoRow renders the models info line ("Text · 200K"): the ·
// separator is #444444, the rest muted.
func (d *listDialog) infoRow() string {
	parts := strings.Split(d.info, "·")
	var b strings.Builder
	b.WriteString(dialogSpaces(d.indent))
	for i, p := range parts {
		if i > 0 {
			b.WriteString(dlgStyle(dotFG, false).Render("·"))
		}
		b.WriteString(dlgStyle(fgMuted, false).Render(p))
	}
	used := d.indent + len([]rune(d.info))
	b.WriteString(dialogSpaces(d.w() - used))
	return b.String()
}

// descRow renders the settings description in #B0B0B0.
func (d *listDialog) descRow() string {
	return dialogSpaces(d.indent) + dlgStyle(descFG, false).Render(d.desc) + dialogSpaces(d.w()-d.indent-len([]rune(d.desc)))
}

// itemRow renders one selectable row. Selected rows get the #23344B
// background and the accent bar at the left edge; the label sits at
// the indent; a ▪ marker (current model/theme/agent) sits at
// indent-2; details are right-aligned (palette shortcuts, settings
// values) or at a fixed column (agents descriptions). A favorited
// model shows ocd's "*" footer marker, right-aligned (ending 4
// cells from the edge) in the accent colour, kept on the selected
// row too (dialog.rs: the footer keeps its colour when selected).
// A row armed for delete (danger) uses ocd's destructive style:
// red #EF6C6C background, dark #080808 text.
func (d *listDialog) itemRow(r dialogRow, selected bool) string {
	bg := dialogSpaces
	txt := dlgStyle
	if selected {
		bg = selectedSpaces
		txt = selStyle
	}
	if r.danger {
		bg = func(n int) string {
			if n <= 0 {
				return ""
			}
			return lipgloss.NewStyle().Background(dangerBG).Render(strings.Repeat(" ", n))
		}
		txt = func(fg color.Color, bold bool) lipgloss.Style {
			return lipgloss.NewStyle().Foreground(dangerFG).Background(dangerBG)
		}
	}
	var b strings.Builder
	if selected {
		// The bar sits on the row's own background (dialog bg
		// normally, the destructive bg on an armed row); ocd's
		// bar is in the row's own background only when the row
		// has one.
		barBG := dialogBG
		barFG := accent
		if r.danger {
			// ocd draws the armed row's bar in the
			// destructive colour (red #EF6C6C) on the dialog
			// background.
			barFG = dangerBG
		}
		b.WriteString(lipgloss.NewStyle().Foreground(barFG).Background(barBG).Render("┃"))
	} else {
		b.WriteString(bg(1))
	}
	// Cells 1..indent-1, with the ▪ marker at indent-2.
	markerBG := dialogBG
	if selected {
		markerBG = selectedBG
	}
	if r.marker {
		b.WriteString(bg(d.indent - 3))
		b.WriteString(lipgloss.NewStyle().Foreground(accent).Background(markerBG).Render("▪"))
		b.WriteString(bg(1))
	} else {
		b.WriteString(bg(d.indent - 1))
	}
	// Label (white; grey on a muted module-list row) + detail.
	used := d.indent
	label := r.label
	labelFG := fgBase
	if r.muted {
		labelFG = fgMuted
	}
	b.WriteString(txt(labelFG, false).Render(label))
	used += len([]rune(label))
	if r.detail != "" {
		if r.detailInline {
			// The description follows the label with one space
			// (agents dialog), truncated at 46 chars (ocd: the
			// build description ends at dialog col 55, plan at 54).
			dc := fgMuted
			if selected {
				dc = detailFG
			}
			b.WriteString(bg(1))
			detail := truncateWidth(r.detail, 46)
			b.WriteString(txt(dc, false).Render(detail))
			used += 1 + len([]rune(detail))
		} else if r.detailAt > 0 {
			// Fixed-column detail (agents): muted, or #93A2B7
			// when selected, truncated at the right edge.
			col := r.detailAt
			if col < used {
				col = used
			}
			b.WriteString(bg(col - used))
			detail := truncateWidth(r.detail, d.w()-col)
			dc := fgMuted
			if selected {
				dc = detailFG
			}
			b.WriteString(txt(dc, false).Render(detail))
			used = col + len(detail)
		} else {
			// Right-aligned detail ending 4 cells from the edge.
			right := 4
			detail := r.detail
			// The ↵ after a picker value (settings Theme) is only
			// shown on the selected row (ocd's choice_text: "  {v} ↵"
			// when active and opening a picker, "  {v}  " otherwise).
			// The value is right-aligned on its own; the ↵ is
			// appended after it, 2 cells past the right margin.
			extra := ""
			if r.label == "Theme" && selected {
				extra = " ↵"
			}
			fill := d.w() - right - used - len([]rune(detail))
			if fill < 0 {
				fill = 0
			}
			b.WriteString(bg(fill))
			dc := fgMuted
			// A module list row's tone colours its detail
			// (module.RowTone*): green up, amber degraded,
			// grey not running.
			switch r.tone {
			case "success":
				dc = successFG
			case "warning":
				dc = warningFG
			}
			if d.selValueWhite && selected {
				dc = fgBase
			}
			if d.title == "Search commands" && selected {
				// Palette shortcuts are #93A2B7 only on the
				// selected row, muted #808080 elsewhere.
				dc = detailFG
			}
			b.WriteString(txt(dc, false).Render(detail))
			if extra != "" {
				b.WriteString(txt(dc, false).Render(extra))
			}
			used = d.w() - right + len([]rune(extra))
		}
	}
	if r.fav {
		// ocd's favorite marker: "*" right-aligned, ending 4
		// cells from the right edge, accent #7699FE on the row's
		// own background (kept on the selected row too).
		fill := d.w() - 4 - used - 1
		if fill >= 0 {
			b.WriteString(bg(fill))
			markerBG := dialogBG
			if selected {
				markerBG = selectedBG
			}
			if r.danger {
				markerBG = dangerBG
			}
			b.WriteString(lipgloss.NewStyle().Foreground(accent).Background(markerBG).Render("*"))
			used = d.w() - 4
		}
	}
	b.WriteString(bg(d.w() - used))
	return b.String()
}

func (d *listDialog) footerBlankRow() string { return footerSpaces(d.w()) }

func (d *listDialog) footerRow(f *dialogFooter) string {
	// Left parts then right parts, both indented 4 from the edges.
	left := ""
	leftW := 0
	for _, p := range f.left {
		st := footStyle(fgBase)
		if p.muted {
			st = footStyle(fgMuted)
		}
		left += st.Render(p.text)
		leftW += len(p.text)
	}
	right := ""
	rightW := 0
	for _, p := range f.right {
		st := footStyle(fgBase)
		if p.muted {
			st = footStyle(fgMuted)
		}
		right += st.Render(p.text)
		rightW += len(p.text)
	}
	fill := d.w() - 4 - leftW - rightW - d.indent
	if fill < 0 {
		fill = 0
	}
	return footerSpaces(4) + left + footerSpaces(fill) + right + footerSpaces(d.indent)
}

// visibleList returns the flattened list lines for the dialog.
func flattenList(sections []dialogSection) []listLine {
	var out []listLine
	for i, s := range sections {
		if i > 0 {
			out = append(out, listLine{kind: lineBlank})
		}
		if s.header != "" {
			out = append(out, listLine{kind: lineSection, name: s.header})
		}
		for _, r := range s.rows {
			out = append(out, listLine{kind: lineItem, row: r})
		}
	}
	return out
}

// selectableIndexes returns the indexes (into the flattened list)
// of the selectable item rows.
func selectableIndexes(list []listLine) []int {
	var out []int
	for i, l := range list {
		if l.kind == lineItem {
			out = append(out, i)
		}
	}
	return out
}

// renderListDialog builds the dialog's 60-wide rows for the current
// dialog state (selection + filter). The list area scrolls so the
// selection stays visible.
func renderListDialog(dlg *listDialog, sel int, filter string) []string {
	rows, _ := renderListDialogWithMap(dlg, sel, filter)
	return rows
}

// renderListDialogWithMap is renderListDialog plus, for each
// rendered row, the index of the selectable row it shows (-1 for
// headers, blanks and other non-selectable rows). Mouse hit-testing
// uses it to map a click to a dialog row.
func renderListDialogWithMap(dlg *listDialog, sel int, filter string) ([]string, []int) {
	var rows []string
	var rowSel []int
	// The search-in-title header shows the typed filter.
	if dlg.searchInTitle {
		dlg.headerFilter = filter
	}
	add := func(row string, selIdx int) {
		rows = append(rows, row)
		rowSel = append(rowSel, selIdx)
	}
	add(dlg.blankRow(), -1)
	add(dlg.headerRow(), -1)
	if dlg.subtitle != "" {
		add(dlg.textRow(dlg.subtitle), -1)
	}
	add(dlg.blankRow(), -1)
	if dlg.searchRow {
		if filter != "" {
			add(dialogSpaces(dlg.indent)+dlgStyle(fgBase, false).Render(filter)+dialogSpaces(dlg.w()-dlg.indent-len(filter)), -1)
		} else {
			add(dlg.textRow("Search"), -1)
		}
		add(dlg.blankRow(), -1)
	}
	if len(dlg.helpBody) > 0 {
		for _, line := range dlg.helpBody {
			add(dlg.textRow(line), -1)
		}
		add(dlg.blankRow(), -1)
	}
	// List window.
	list := dlg.list
	selIdxs := selectableIndexes(list)
	selPos := make(map[int]int, len(selIdxs))
	for pos, li := range selIdxs {
		selPos[li] = pos
	}
	if sel < 0 {
		sel = 0
	}
	if sel >= len(selIdxs) {
		sel = len(selIdxs) - 1
	}
	if sel < 0 {
		sel = 0
	}
	selLine := -1
	if len(selIdxs) > 0 {
		selLine = selIdxs[sel]
	}
	start := 0
	if dlg.maxVisible > 0 && len(list) > dlg.maxVisible {
		end := dlg.maxVisible
		if selLine >= start+end {
			start = selLine - end + 1
		}
		if selLine < start {
			start = selLine
		}
		if start+end > len(list) {
			start = len(list) - end
		}
		if start < 0 {
			start = 0
		}
		end = start + dlg.maxVisible
		if end > len(list) {
			end = len(list)
		}
		list = list[start:end]
		selLine -= start
	}
	if len(list) == 0 && dlg.empty != "" {
		// Empty list: a muted note in place of the list (ocd's
		// session list shows "No sessions available").
		add(dlg.textRow(dlg.empty), -1)
	} else {
		for i, l := range list {
			switch l.kind {
			case lineBlank:
				add(dlg.blankRow(), -1)
			case lineSection:
				add(dlg.sectionRow(l.name), -1)
			case lineItem:
				add(dlg.itemRow(l.row, i == selLine), selPos[start+i])
			}
		}
	}
	if dlg.info != "" {
		add(dlg.blankRow(), -1)
		add(dlg.infoRow(), -1)
		if dlg.footer != nil {
			// The footer_tail gap: one blank row between the
			// info line and the footer band (ocd models: info
			// row 25, blank 26, footer 27-29).
			add(dlg.blankRow(), -1)
		}
	}
	if dlg.desc != "" {
		add(dlg.blankRow(), -1)
		add(dlg.descRow(), -1)
		add(dlg.blankRow(), -1)
	}
	if len(dlg.descLines) > 0 {
		add(dlg.blankRow(), -1)
		for _, line := range dlg.descLines {
			add(dialogSpaces(dlg.indent)+dlgStyle(descFG, false).Render(line)+dialogSpaces(dlg.w()-dlg.indent-len([]rune(line))), -1)
		}
		add(dlg.blankRow(), -1)
	}
	if dlg.preFooterBlank {
		// Blank row between the list and the footer band (ocd's
		// session list: item row, blank, footer band).
		add(dlg.blankRow(), -1)
	}
	if dlg.footer != nil {
		add(dlg.footerBlankRow(), -1)
		add(dlg.footerRow(dlg.footer), -1)
		if dlg.footerTrail {
			add(dlg.footerBlankRow(), -1)
		}
	}
	if dlg.trailingBlank {
		add(dlg.blankRow(), -1)
	}
	return rows, rowSel
}
