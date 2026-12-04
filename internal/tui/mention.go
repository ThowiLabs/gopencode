package tui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
)

// The "@" file-mention autocomplete popup, cloned 1:1 from ocd
// (crates/oc-tui/src/app/input.rs after_edit / open_autocomplete
// "reference", app/view.rs draw_autocomplete, and the live captures
// of ocd at 120x32 in /tmp/ocd-test).
//
// Behaviour measured live:
//   - typing "@" opens the popup above the composer; the trigger is
//     the last "@" before the cursor that starts the input or
//     follows whitespace, with no whitespace after it.
//   - the popup lists files and directories under the working
//     directory (hidden files included, ".git" excluded, .gitignore
//     respected — verified: ".git/HEAD" and an ignored file never
//     appear). Directories display with a trailing "/", and because
//     the server path already ends in "/", ocd renders them with a
//     double slash ("src//"); the inserted value is the plain path
//     ("src/").
//   - rows: left rail ┃ (accent when selected, #484848 otherwise),
//     content on #202020 (selected #23344B), right rail ┃ #484848;
//     display in base white, no description and no label on file
//     rows (ocd's file items carry neither). Up to 10 rows; with no
//     match a single muted row reads "No matching files, agents, or
//     references".
//   - ranking (fits every live sample: @m, @s, @h, @re, @.g, @ig):
//     directories first, then files; within each group, substring
//     matches in the basename first, then substring matches in the
//     full path, then subsequence matches in the basename, then in
//     the path; inside a tier, by the match position in the full
//     path, ties keeping the breadth-first walk order. An empty
//     query lists everything (directories first, walk order).
//   - Enter inserts "@<path>" and closes the popup; Tab on a
//     directory inserts "@<display>" ("@src//") and keeps the popup
//     open on the new query (ocd re-runs file_find on it, which
//     matches nothing, so the popup shows the no-match row); Tab on
//     a file inserts it like Enter; Esc dismisses the popup for the
//     current text (ocd's dismissed_text: typing more reopens it).
//   - a mouse click on a row inserts it, like the "/" popup.
//   - stage-1 scope: files only. ocd also lists skills, agents and
//     references above the files (e.g. "@report", "@explore" for
//     "@re"); gopencode has no such data yet, so those rows are
//     absent here and the file rows move up.

// mentionItem is one row of the "@" popup.
type mentionItem struct {
	display string // shown: "README.md", "src//"
	value   string // inserted after "@": "README.md", "src/"
	dir     bool
}

// maxMentionFiles caps the directory walk: the popup only ever
// shows 10 rows, so there is no point walking a huge tree.
const maxMentionFiles = 2000

// refreshMentionFiles re-reads the working directory listing used
// by the "@" popup (breadth-first, os.ReadDir order within each
// level, ".git" skipped, .gitignore respected).
func (m *Model) refreshMentionFiles() {
	m.mentionFiles = listMentionFiles(m.cwd)
}

// listMentionFiles walks dir breadth-first and returns every file
// and directory as a relative path ("src/app.go", "src/").
func listMentionFiles(dir string) []mentionItem {
	var out []mentionItem
	// Each level's directories are queued for the next level, so
	// the walk is breadth-first (ocd's file_find order).
	type queueEntry struct {
		rel string // "" for the root
		ign []gitignoreFile
	}
	queue := []queueEntry{{rel: "", ign: nil}}
	for len(queue) > 0 && len(out) < maxMentionFiles {
		cur := queue[0]
		queue = queue[1:]
		full := dir
		if cur.rel != "" {
			full = filepath.Join(dir, cur.rel)
		}
		entries, err := os.ReadDir(full)
		if err != nil {
			continue
		}
		// A .gitignore in this directory applies to its subtree.
		ign := cur.ign
		if _, err := os.Stat(filepath.Join(full, ".gitignore")); err == nil {
			if gf, err := loadGitignore(filepath.Join(full, ".gitignore"), cur.rel); err == nil {
				ign = append(append([]gitignoreFile{}, ign...), gf)
			}
		}
		for _, e := range entries {
			name := e.Name()
			rel := name
			if cur.rel != "" {
				rel = cur.rel + "/" + name
			}
			if e.IsDir() {
				if name == ".git" {
					continue
				}
				if gitignoreMatch(ign, rel, true) {
					continue
				}
				out = append(out, mentionItem{display: rel + "//", value: rel + "/", dir: true})
				if len(out) >= maxMentionFiles {
					break
				}
				queue = append(queue, queueEntry{rel: rel, ign: ign})
			} else {
				if gitignoreMatch(ign, rel, false) {
					continue
				}
				out = append(out, mentionItem{display: rel, value: rel})
			}
		}
	}
	return out
}

// --- .gitignore ------------------------------------------------------------

// gitignoreFile is one parsed .gitignore, with the directory it
// lives in ("" for the root) as its base.
type gitignoreFile struct {
	base     string // "" for the root .gitignore
	patterns []gitignorePattern
}

type gitignorePattern struct {
	negated  bool
	dirOnly  bool
	anchored bool // contains a "/" (other than the trailing one)
	pattern  string
}

// loadGitignore parses a .gitignore file: blank lines and "#"
// comments are skipped, "!" negates, a trailing "/" matches
// directories only.
func loadGitignore(path, base string) (gitignoreFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return gitignoreFile{}, err
	}
	gf := gitignoreFile{base: base}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, " \r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := gitignorePattern{}
		if strings.HasPrefix(line, "!") {
			p.negated = true
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			p.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if strings.HasPrefix(line, "/") {
			p.anchored = true
			line = strings.TrimPrefix(line, "/")
		} else if strings.Contains(line, "/") {
			p.anchored = true
		}
		p.pattern = line
		gf.patterns = append(gf.patterns, p)
	}
	return gf, nil
}

// gitignoreMatch reports whether rel (a path relative to the working
// directory, "src/app.go" or "src/") is ignored: the last matching
// pattern wins (later files override earlier ones, "!" re-includes).
// Only the common gitignore shapes are supported (basename globs,
// anchored paths, "**"); nested .gitignore files are honoured via
// their base directory.
func gitignoreMatch(files []gitignoreFile, rel string, isDir bool) bool {
	ignored := false
	for _, gf := range files {
		sub := rel
		if gf.base != "" {
			if rel != gf.base && !strings.HasPrefix(rel, gf.base+"/") {
				continue
			}
			sub = strings.TrimPrefix(rel, gf.base+"/")
		}
		for _, p := range gf.patterns {
			if p.dirOnly && !isDir {
				continue
			}
			if p.anchored {
				if matchGitignorePath(p.pattern, sub) {
					ignored = !p.negated
				}
			} else if matchGitignorePath(p.pattern, filepath.Base(sub)) || matchGitignorePath(p.pattern, sub) {
				ignored = !p.negated
			}
		}
	}
	return ignored
}

// matchGitignorePath matches a gitignore pattern against a path:
// "**" crosses directories, "*" and "?" stay inside one segment.
func matchGitignorePath(pattern, path string) bool {
	pp := strings.Split(pattern, "/")
	sp := strings.Split(path, "/")
	return matchGitignoreSegments(pp, sp)
}

func matchGitignoreSegments(pp, sp []string) bool {
	if len(pp) == 0 {
		return len(sp) == 0
	}
	if pp[0] == "**" {
		for i := 0; i <= len(sp); i++ {
			if matchGitignoreSegments(pp[1:], sp[i:]) {
				return true
			}
		}
		return false
	}
	if len(sp) == 0 {
		return false
	}
	if ok, _ := filepath.Match(pp[0], sp[0]); !ok {
		return false
	}
	return matchGitignoreSegments(pp[1:], sp[1:])
}

// --- fuzzy filter ----------------------------------------------------------

// mentionFiltered ranks the directory listing for the query (see
// the header comment for the ranking model). An empty query lists
// everything in walk order. At most 10 rows, like ocd.
func mentionFiltered(items []mentionItem, query string) []mentionItem {
	if query == "" {
		if len(items) > 10 {
			return items[:10]
		}
		return items
	}
	q := strings.ToLower(query)
	type scored struct {
		it   mentionItem
		tier int // 0 basename substring, 1 path substring, 2 basename subseq, 3 path subseq
		pos  int // match position in the full path
		idx  int // walk order (stable tie-break)
	}
	var out []scored
	for i, it := range items {
		path := strings.ToLower(it.value)
		base := path
		if j := strings.LastIndex(path, "/"); j >= 0 {
			base = path[j+1:]
		}
		tier, pos := -1, 0
		if j := strings.Index(base, q); j >= 0 {
			tier, pos = 0, strings.Index(path, q)
		} else if j := strings.Index(path, q); j >= 0 {
			tier, pos = 1, j
		} else if _, ok := subseqIndex(base, q); ok {
			tier, pos = 2, subseqPathPos(path, q)
		} else if _, ok := subseqIndex(path, q); ok {
			tier, pos = 3, subseqPathPos(path, q)
		}
		if tier >= 0 {
			out = append(out, scored{it, tier, pos, i})
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].it.dir != out[b].it.dir {
			return out[a].it.dir
		}
		if out[a].tier != out[b].tier {
			return out[a].tier < out[b].tier
		}
		if out[a].pos != out[b].pos {
			return out[a].pos < out[b].pos
		}
		return out[a].idx < out[b].idx
	})
	n := len(out)
	if n > 10 {
		n = 10
	}
	res := make([]mentionItem, n)
	for i := 0; i < n; i++ {
		res[i] = out[i].it
	}
	return res
}

// subseqIndex reports whether q is a subsequence of s and the index
// of its first matched character.
func subseqIndex(s, q string) (int, bool) {
	first := -1
	j := 0
	for i := 0; i < len(s) && j < len(q); i++ {
		if s[i] == q[j] {
			if first < 0 {
				first = i
			}
			j++
		}
	}
	return first, j == len(q)
}

// subseqPathPos is the index of the first character of q's
// subsequence match in s (q is known to be a subsequence).
func subseqPathPos(s, q string) int {
	i, _ := subseqIndex(s, q)
	return i
}

// --- trigger ---------------------------------------------------------------

// cursorOffset is the cursor position in runes of the composer text
// (bubbles/textarea LineInfo; single-line composer in this stage).
func (m Model) cursorOffset() int {
	li := m.textarea.LineInfo()
	off := li.StartColumn + li.ColumnOffset
	if v := len([]rune(m.textarea.Value())); off > v {
		return v
	}
	if off < 0 {
		return 0
	}
	return off
}

// mentionTrigger finds the "@" that opens the popup: the last "@"
// before the cursor that starts the input or follows whitespace,
// with no whitespace after it (ocd after_edit). It returns the rune
// index of the "@" and the query after it.
func (m Model) mentionTrigger() (int, string, bool) {
	runes := []rune(m.textarea.Value())
	before := runes[:m.cursorOffset()]
	i := -1
	for k := len(before) - 1; k >= 0; k-- {
		if before[k] == '@' {
			i = k
			break
		}
	}
	if i < 0 {
		return 0, "", false
	}
	if i > 0 && !isSpaceRune(before[i-1]) {
		return 0, "", false
	}
	q := string(before[i+1:])
	if strings.Contains(q, " ") || strings.Contains(q, "\t") || strings.Contains(q, "\n") {
		return 0, "", false
	}
	return i, q, true
}

func isSpaceRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r'
}

// mentionActive reports whether the "@" popup should be shown.
func (m Model) mentionActive() bool {
	if _, _, ok := m.mentionTrigger(); !ok {
		return false
	}
	// Esc-dismissed for the current text (ocd dismissed_text).
	if m.mentionDismissed != "" && m.textarea.Value() == m.mentionDismissed {
		return false
	}
	return true
}

// mentionItems is the filtered popup content for the current query.
func (m Model) mentionItems() []mentionItem {
	_, q, ok := m.mentionTrigger()
	if !ok {
		return nil
	}
	return mentionFiltered(m.mentionFiles, q)
}

// mentionInsert replaces the "@<query>" token with "@<value>" and
// places the cursor after it. With dismiss=true the popup stays
// closed for the new text (Enter / click / Tab on a file); with
// dismiss=false it stays open (Tab on a directory, to descend).
func (m *Model) mentionInsert(item mentionItem, dismiss bool) {
	trig, _, ok := m.mentionTrigger()
	if !ok {
		return
	}
	runes := []rune(m.textarea.Value())
	ins := []rune("@" + item.value)
	if !dismiss {
		ins = []rune("@" + item.display)
	}
	cur := m.cursorOffset()
	var out []rune
	out = append(out, runes[:trig]...)
	out = append(out, ins...)
	out = append(out, runes[cur:]...)
	m.textarea.SetValue(string(out))
	m.textarea.CursorEnd()
	// CursorEnd puts the cursor at the very end; move it back to
	// just after the inserted text when there was trailing text.
	m.textarea.SetCursor(trig + len(ins))
	if dismiss {
		m.mentionDismissed = m.textarea.Value()
		m.mentionSel = 0
		// An image file picked from the "@" popup attaches to
		// the composer (vision.go): the "@<path>" token stays
		// in the text and submit() rewrites it to "[Image N]".
		m.attachImageFile(item.value)
	}
	m.syncComposerHeight()
}

// --- popup rows ------------------------------------------------------------

// mentionPopupRows builds the "@" popup rows (ocd draw_autocomplete
// for file items: rail ┃, " " + display, right rail ┃; no
// description, no label). With no match it is the single muted
// "No matching files, agents, or references" row.
func mentionPopupRows(width int, items []mentionItem, sel int) []string {
	barSel := lipgloss.NewStyle().Foreground(accent).Render("┃")
	barPlain := lipgloss.NewStyle().Foreground(scrollFG).Render("┃")
	scroll := lipgloss.NewStyle().Foreground(scrollFG).Render("┃")
	if len(items) == 0 {
		msg := truncateWidth("No matching files, agents, or references", width-4)
		content := lipgloss.NewStyle().Foreground(fgMuted).Background(bgRaised).Render(" "+msg) +
			raisedSpaces(maxInt(0, width-2-1-lipgloss.Width(msg)))
		return []string{barPlain + content + scroll}
	}
	if sel < 0 {
		sel = 0
	}
	if sel >= len(items) {
		sel = len(items) - 1
	}
	const maxVisible = 10
	start := 0
	if len(items) > maxVisible {
		// ocd: start = selected - (h-1).
		start = sel - (maxVisible - 1)
		if start < 0 {
			start = 0
		}
	}
	end := start + maxVisible
	if end > len(items) {
		end = len(items)
	}
	var rows []string
	for i := start; i < end; i++ {
		it := items[i]
		selected := i == sel
		bg := bgRaised
		if selected {
			bg = selectedBG
		}
		paint := func(s string, st lipgloss.Style) string { return st.Background(bg).Render(s) }
		bar := barPlain
		if selected {
			bar = barSel
		}
		disp := truncateWidth(it.display, width-4)
		content := paint(" ", lipgloss.NewStyle().Foreground(fgBase)) +
			paint(disp, lipgloss.NewStyle().Foreground(fgBase)) +
			paint(strings.Repeat(" ", maxInt(0, width-2-1-len([]rune(disp)))), lipgloss.NewStyle().Foreground(fgBase))
		rows = append(rows, bar+content+scroll)
	}
	return rows
}
