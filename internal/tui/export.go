package tui

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
)

// --- /export dialog (piece 3) ---------------------------------------------
//
// ocd's export flow (crates/oc-tui/src/app/commands.rs: export_list,
// export_list_change, export_session, export_result; ui/dialog.rs
// ExportOptions / export_result): a Select dialog with the Format
// and Location rows, then an "Options" section (Thinking + Tools
// for markdown, Sanitize for json), and a raised footer band with
// "copy c" and "save to file enter". Enter saves the transcript to
// a file in the working directory (or the temp dir) named
// session-<uuid>.md|json and opens a result dialog ("Saved to …"
// with the path underlined, "copy path c" in the footer). c in the
// options dialog copies the export to the clipboard; Enter saves.
// Esc closes.

// exportOptions is the state of the export options dialog. The
// defaults match ocd's DialogExportOptions::default: json=false,
// thinking=true, tools=true, sanitize=false, focus=0, temp=false.
type exportOptions struct {
	json     bool // format: markdown (false) or json (true)
	temp     bool // location: project (false) or temp (true)
	thinking bool
	tools    bool
	sanitize bool
}

func defaultExportOptions() exportOptions {
	return exportOptions{thinking: true, tools: true}
}

type exportOptionDef struct {
	key   string // "format", "location", "thinking", "tools", "sanitize"
	label string
}

// defs is the row list for the current format: Format, Location,
// then (markdown) Thinking + Tools or (json) Sanitize.
func (o exportOptions) defs() []exportOptionDef {
	defs := []exportOptionDef{
		{key: "format", label: "Format"},
		{key: "location", label: "Location"},
	}
	if o.json {
		return append(defs, exportOptionDef{key: "sanitize", label: "Sanitize"})
	}
	return append(defs,
		exportOptionDef{key: "thinking", label: "Thinking"},
		exportOptionDef{key: "tools", label: "Tools"},
	)
}

// value is the choice text of a row (ocd choice_text without the
// ‹ › / padding: "markdown", "project", "include", "off", …).
func (o exportOptions) value(def exportOptionDef) string {
	switch def.key {
	case "format":
		if o.json {
			return "json"
		}
		return "markdown"
	case "location":
		if o.temp {
			return "temp"
		}
		return "project"
	case "thinking":
		if o.thinking {
			return "include"
		}
		return "exclude"
	case "tools":
		if o.tools {
			return "include"
		}
		return "exclude"
	case "sanitize":
		if o.sanitize {
			return "on"
		}
		return "off"
	}
	return ""
}

// exportRows returns the selectable rows of the options dialog
// (for dialogRows(): up/down and the mouse wheel).
func (m *Model) exportRows() []dialogRow {
	var rows []dialogRow
	for _, d := range m.exportOpts.defs() {
		rows = append(rows, dialogRow{label: d.label, action: "export-opt:" + d.key})
	}
	return rows
}

// exportToggle flips the option at the given row index. Toggling
// Format keeps the selection on Format (ocd: the selection stays
// on the row it was on; the row list just shortens/lengthens).
func (m *Model) exportToggle(idx int) {
	defs := m.exportOpts.defs()
	if idx < 0 || idx >= len(defs) {
		return
	}
	switch defs[idx].key {
	case "format":
		m.exportOpts.json = !m.exportOpts.json
	case "location":
		m.exportOpts.temp = !m.exportOpts.temp
	case "thinking":
		m.exportOpts.thinking = !m.exportOpts.thinking
	case "tools":
		m.exportOpts.tools = !m.exportOpts.tools
	case "sanitize":
		m.exportOpts.sanitize = !m.exportOpts.sanitize
	}
}

// exportOptionRow renders one option row, 60 cells wide: the bar
// (accent ┃ on the dialog bg) when selected, the label at indent 4
// and the choice value right-aligned ending 2 cells from the edge
// (ocd dialog.rs Select: choice_text "‹ v ›" when active, "  v  "
// otherwise; the row box ends at w-1 with the list inset).
func exportOptionRow(def exportOptionDef, value string, selected bool) string {
	w := dialogWidth
	var val string
	if selected {
		val = "‹ " + value + " ›"
	} else {
		val = "  " + value + "  "
	}
	fill := w - 1 - 3 - len(def.label) - len([]rune(val)) - 2
	if fill < 0 {
		fill = 0
	}
	var b strings.Builder
	if selected {
		b.WriteString(lipgloss.NewStyle().Foreground(accent).Background(dialogBG).Render("┃"))
		b.WriteString(selectedSpaces(3))
		b.WriteString(selStyle(fgBase, false).Render(def.label))
		b.WriteString(selectedSpaces(fill))
		b.WriteString(selStyle(fgBase, false).Render(val))
		b.WriteString(selectedSpaces(2))
	} else {
		b.WriteString(dialogSpaces(1))
		b.WriteString(dialogSpaces(3))
		b.WriteString(dlgStyle(fgBase, false).Render(def.label))
		b.WriteString(dialogSpaces(fill))
		b.WriteString(dlgStyle(fgMuted, false).Render(val))
		b.WriteString(dialogSpaces(2))
	}
	return b.String()
}

// exportRenderRowsWithMap renders the options dialog (60 wide) and
// the row->option-index map for mouse hit-testing. Layout, measured
// from the ocd capture at 120x32: blank, header ("Export session"
// white + "esc" muted, indent 4), blank, Format, Location, blank,
// "Options" (muted bold, indent 4), Thinking/Tools (or Sanitize),
// blank, footer band (blank, content, blank) on #202020. The
// footer group is right-aligned: " copy c   save to file enter "
// with "copy" starting at rel 29.
func (m *Model) exportRenderRowsWithMap() ([]string, []int) {
	var rows []string
	var rowSel []int
	add := func(row string, selIdx int) {
		rows = append(rows, row)
		rowSel = append(rowSel, selIdx)
	}
	add(dialogSpaces(dialogWidth), -1)
	title := "Export session"
	fill := dialogWidth - 4 - len(title) - len("esc") - 4
	add(dialogSpaces(4)+dlgStyle(fgBase, false).Render(title)+dialogSpaces(fill)+dlgStyle(fgMuted, false).Render("esc")+dialogSpaces(4), -1)
	add(dialogSpaces(dialogWidth), -1)
	defs := m.exportOpts.defs()
	for i, def := range defs[:2] {
		add(exportOptionRow(def, m.exportOpts.value(def), m.dialog.sel == i), i)
	}
	add(dialogSpaces(dialogWidth), -1)
	add(dialogSpaces(4)+dlgStyle(fgMuted, true).Render("Options")+dialogSpaces(dialogWidth-4-len("Options")), -1)
	for i, def := range defs[2:] {
		add(exportOptionRow(def, m.exportOpts.value(def), m.dialog.sel == 2+i), 2+i)
	}
	add(dialogSpaces(dialogWidth), -1)
	// Footer band (ocd footer_band, band_inset 3, inner 54): the
	// group is right-aligned, items boxed with one pad cell on each
	// side and one pad cell between them.
	add(footerSpaces(dialogWidth), -1)
	group := footStyle(bgRaised).Render(" ") +
		footStyle(fgBase).Render("copy") + footStyle(fgMuted).Render(" c") +
		footStyle(bgRaised).Render("   ") +
		footStyle(fgBase).Render("save to file") + footStyle(fgMuted).Render(" enter") +
		footStyle(bgRaised).Render(" ")
	add(footerSpaces(3)+footerSpaces(dialogWidth-6-29)+group+footerSpaces(3), -1)
	add(footerSpaces(dialogWidth), -1)
	return rows, rowSel
}

// exportFooterHit maps a click on the options dialog's footer
// content row to an action: "copy" (rel x 28-35, the " copy c "
// box) or "save" (rel x 36-56, the " save to file enter " box).
// relX is the dialog-relative column, row is the dialog-relative
// row; ok is false when the click is not on the footer content row.
func (m *Model) exportFooterHit(relX, relY int) (string, bool) {
	rows, _ := m.exportRenderRowsWithMap()
	if relY != len(rows)-2 {
		return "", false
	}
	switch {
	case relX >= 28 && relX <= 35:
		return "copy", true
	case relX >= 36 && relX <= 56:
		return "save", true
	}
	return "", false
}

// --- result dialog ---------------------------------------------------------

// textRun is a styled span for the result dialog's wrapped body.
type textRun struct {
	text      string
	fg        string // hex colour, e.g. "#FFFFFF"
	underline bool
}

// wrapRuns wraps styled runs to the given width, breaking after a
// hyphen when the next chunk would overflow (ocd's wrap: the path
// "session-1b9a580a-a70f-4ac0-abec-…" breaks after "4ac0-" because
// "abec-" would exceed the 54-cell line).
func wrapRuns(runs []textRun, width int) [][]textRun {
	type rcell struct {
		ch        rune
		fg        string
		underline bool
	}
	var cells []rcell
	for _, r := range runs {
		for _, ch := range r.text {
			cells = append(cells, rcell{ch, r.fg, r.underline})
		}
	}
	runsFromCells := func(cs []rcell) []textRun {
		var out []textRun
		for _, c := range cs {
			if len(out) > 0 && out[len(out)-1].fg == c.fg && out[len(out)-1].underline == c.underline {
				out[len(out)-1].text += string(c.ch)
			} else {
				out = append(out, textRun{text: string(c.ch), fg: c.fg, underline: c.underline})
			}
		}
		return out
	}
	var lines [][]textRun
	for len(cells) > 0 {
		if len(cells) <= width {
			lines = append(lines, runsFromCells(cells))
			break
		}
		br := -1
		for i := 0; i < width && i < len(cells); i++ {
			if cells[i].ch == '-' {
				br = i
			}
		}
		var line []rcell
		if br >= 0 {
			line, cells = cells[:br+1], cells[br+1:]
		} else {
			line, cells = cells[:width], cells[width:]
		}
		lines = append(lines, runsFromCells(line))
	}
	return lines
}

// exportResultRenderRows renders the result dialog (ocd
// export_result, a TextDialog 60 wide, indent 3): blank, header
// ("Session exported" white + "esc" muted), blank, the body
// ("Saved to " white + the path muted and underlined, wrapped at
// 54), blank, footer band with "copy path c" right-aligned (ending
// rel 56). After c, the footer reads "copied ✓" in success green.
func (m *Model) exportResultRenderRows() []string {
	var rows []string
	add := func(row string) { rows = append(rows, row) }
	add(dialogSpaces(dialogWidth))
	title := "Session exported"
	fill := dialogWidth - 3 - len(title) - len("esc") - 3
	add(dialogSpaces(3) + dlgStyle(fgBase, false).Render(title) + dialogSpaces(fill) + dlgStyle(fgMuted, false).Render("esc") + dialogSpaces(3))
	add(dialogSpaces(dialogWidth))
	runs := []textRun{
		{text: "Saved to ", fg: "#FFFFFF"},
		{text: m.exportPath, fg: "#808080", underline: true},
	}
	for _, line := range wrapRuns(runs, 54) {
		var b strings.Builder
		b.WriteString(dialogSpaces(3))
		used := 3
		for _, r := range line {
			st := lipgloss.NewStyle().Foreground(lipgloss.Color(r.fg)).Background(dialogBG)
			if r.underline {
				st = st.Underline(true)
			}
			b.WriteString(st.Render(r.text))
			used += len([]rune(r.text))
		}
		b.WriteString(dialogSpaces(dialogWidth - used))
		add(b.String())
	}
	add(dialogSpaces(dialogWidth))
	add(footerSpaces(dialogWidth))
	if m.exportCopied {
		content := footStyle(successFG).Render("copied") + footStyle(successFG).Render(" ✓")
		add(footerSpaces(3) + footerSpaces(dialogWidth-6-8) + content + footerSpaces(3))
	} else {
		content := footStyle(fgBase).Render("copy path") + footStyle(fgMuted).Render(" c")
		add(footerSpaces(3) + footerSpaces(dialogWidth-6-11) + content + footerSpaces(3))
	}
	add(footerSpaces(dialogWidth))
	return rows
}

// exportFooterHitAt maps an absolute click to an export footer
// action ("copy"/"save").
func (m *Model) exportFooterHitAt(x, y int) (string, bool) {
	return m.exportFooterHit(x-dialogXFor(m.width, dialogExport), y-dialogTop)
}

// exportResultFooterHit reports whether a click on the result
// dialog's footer content row lands on "copy path" (rel x 46-56).
func (m *Model) exportResultFooterHit(relX, relY int) bool {
	rows := m.exportResultRenderRows()
	if relY != len(rows)-2 {
		return false
	}
	return relX >= 46 && relX <= 56
}

// exportResultFooterHitAt reports whether an absolute click lands
// on the result dialog's "copy path".
func (m *Model) exportResultFooterHitAt(x, y int) bool {
	return m.exportResultFooterHit(x-dialogXFor(m.width, dialogExportResult), y-dialogTop)
}

// --- writing the file ------------------------------------------------------

// exportDir is the directory the export file goes to: the working
// directory for location=project, the temp dir for location=temp.
// exportDirOverride (tests only) wins over both.
func (m *Model) exportDir() string {
	if m.exportDirOverride != "" {
		return m.exportDirOverride
	}
	if m.exportOpts.temp {
		return os.TempDir()
	}
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	return dir
}

// exportSaveToFile writes the transcript (markdown or json) to
// session-<uuid>.md|json in the export dir and opens the result
// dialog. On failure it closes the dialog and reports a system
// message instead.
func (m *Model) exportSaveToFile() {
	var name string
	var data []byte
	if m.exportOpts.json {
		name = "session-" + newUUIDv4() + ".json"
		data = m.exportJSON()
	} else {
		name = "session-" + newUUIDv4() + ".md"
		data = m.exportMarkdown()
	}
	path := filepath.Join(m.exportDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		m.closeDialog()
		m.append(Message{Role: "system", Body: "Export failed: " + err.Error()})
		return
	}
	m.exportPath = path
	m.exportCopied = false
	m.dialog = Dialog{kind: dialogExportResult, sel: 0}
}

// exportCopyOptions is c in the options dialog: ocd copies the
// export to the clipboard and closes the dialogs with a "Copied to
// clipboard" toast. The copy is a real OSC52 write now
// (clipboard.go). When the terminal cannot do OSC52 the dialog
// still closes, but the message says so honestly instead of
// claiming the copy happened.
func (m *Model) exportCopyOptions() {
	var data []byte
	if m.exportOpts.json {
		data = m.exportJSON()
	} else {
		data = m.exportMarkdown()
	}
	m.closeDialog()
	if copyToClipboard(string(data)) {
		m.append(Message{Role: "system", Body: "Copied to clipboard"})
	} else {
		m.append(Message{Role: "system", Body: "Clipboard is not supported by this terminal — nothing was copied. Use Enter to save the export to a file instead."})
	}
}

// exportCopyPath is c in the result dialog: ocd copies the saved
// file's path and the footer becomes "copied ✓". The footer only
// changes when the copy really happened; otherwise the message
// says the terminal cannot do it, with the path itself so it can
// still be copied by hand.
func (m *Model) exportCopyPath() {
	if m.exportPath == "" {
		return
	}
	if copyToClipboard(m.exportPath) {
		m.exportCopied = true
	} else {
		m.append(Message{Role: "system", Body: "Clipboard is not supported by this terminal — the export path was not copied: " + m.exportPath})
	}
}

// exportMarkdown renders the session transcript as markdown:
// a header with the session id and timestamps, then one section
// per message. Thinking and tool messages are dropped when their
// option is off; sanitize strips ANSI escape sequences.
func (m *Model) exportMarkdown() []byte {
	s := m.cur()
	var b strings.Builder
	b.WriteString("# " + s.title + " - " + s.created.Format(time.RFC3339) + "\n")
	b.WriteString("**Session ID:** " + s.id + "\n")
	b.WriteString("**Created:** " + s.created.Format("1/2/2006, 3:04:05 PM") + "\n")
	b.WriteString("**Updated:** " + time.Now().Format("1/2/2006, 3:04:05 PM") + "\n")
	b.WriteString("---\n")
	for _, msg := range s.messages {
		body := msg.Body
		if m.exportOpts.sanitize {
			body = stripANSIEscapes(body)
		}
		switch msg.Role {
		case "user":
			// An external client's message is named as such
			// ("## User (ChatGPT via MCP)"); a local one stays
			// plain "## User", even in a client's tab.
			heading := "## User"
			if msg.OriginClient != "" {
				heading += " (" + msg.OriginClient
				if msg.OriginKind != "" {
					heading += " via " + strings.ToUpper(msg.OriginKind)
				}
				heading += ")"
			}
			b.WriteString(heading + "\n" + body + "\n")
		case "assistant":
			b.WriteString("## Assistant\n" + body + "\n")
		case "tool":
			if !m.exportOpts.tools {
				continue
			}
			b.WriteString("## Tool: " + msg.Title + "\n" + body + "\n")
		case "thinking":
			if !m.exportOpts.thinking {
				continue
			}
			b.WriteString("## Thinking\n" + body + "\n")
		case "system":
			b.WriteString("## System\n" + body + "\n")
		case "compaction":
			// The checkpoint is the conversation's condensed
			// memory: the export carries the summary itself
			// (Detail), not just the one-line notice (Body).
			summary := msg.Detail
			if m.exportOpts.sanitize {
				summary = stripANSIEscapes(summary)
			}
			b.WriteString("## Compaction\n" + summary + "\n")
		case "footer":
			// UI chrome (model footer lines), not transcript content.
		default:
			b.WriteString("## " + msg.Title + "\n" + body + "\n")
		}
	}
	return []byte(b.String())
}

// exportJSONMsg is one message in the exported JSON transcript.
type exportJSONMsg struct {
	Role         string `json:"role"`
	Title        string `json:"title,omitempty"`
	Body         string `json:"body"`
	OriginClient string `json:"origin_client,omitempty"`
	OriginKind   string `json:"origin_kind,omitempty"`
}

// exportJSON renders the session transcript as pretty JSON.
func (m *Model) exportJSON() []byte {
	s := m.cur()
	doc := struct {
		Session struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Created string `json:"created"`
		} `json:"session"`
		Messages []exportJSONMsg `json:"messages"`
	}{}
	doc.Session.ID = s.id
	doc.Session.Title = s.title
	doc.Session.Created = s.created.Format(time.RFC3339)
	for _, msg := range s.messages {
		body := msg.Body
		if m.exportOpts.sanitize {
			body = stripANSIEscapes(body)
		}
		if msg.Role == "footer" {
			continue
		}
		if msg.Role == "tool" && !m.exportOpts.tools {
			continue
		}
		if msg.Role == "thinking" && !m.exportOpts.thinking {
			continue
		}
		doc.Messages = append(doc.Messages, exportJSONMsg{Role: msg.Role, Title: msg.Title, Body: body, OriginClient: msg.OriginClient, OriginKind: msg.OriginKind})
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return []byte("{}")
	}
	return append(data, '\n')
}

// stripANSIEscapes removes ANSI escape sequences from s.
func stripANSIEscapes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && !(s[j] >= 0x40 && s[j] <= 0x7e) {
				j++
			}
			if j < len(s) {
				i = j + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// newUUIDv4 is a random UUID v4 in lowercase with hyphens, the
// format ocd's random_uuid produces for export file names.
func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
