package tui

import (
	"fmt"
	"image/color"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// --- piece 6: diff engine --------------------------------------------------

// TestDiffParse checks the unified-diff parser (ocd diff::parse):
// hunk headers, line kinds and old/new numbers.
func TestDiffParse(t *testing.T) {
	hunks := parsePatch(patchMainGo)
	if len(hunks) != 1 {
		t.Fatalf("main.go: got %d hunks, want 1", len(hunks))
	}
	h := hunks[0]
	if h.header != "@@ -1,9 +1,10 @@" {
		t.Errorf("header = %q, want \"@@ -1,9 +1,10 @@\"", h.header)
	}
	var add, del, ctx int
	for _, l := range h.lines {
		switch l.kind {
		case diffAdd:
			add++
			if l.newNum == 0 {
				t.Error("added line must have a new number")
			}
			if l.oldNum != 0 {
				t.Error("added line must not have an old number")
			}
		case diffRemove:
			del++
			if l.oldNum == 0 {
				t.Error("removed line must have an old number")
			}
		case diffContext:
			ctx++
			if l.oldNum == 0 || l.newNum == 0 {
				t.Error("context line must have both numbers")
			}
		}
	}
	if add != 3 || del != 2 {
		t.Errorf("main.go lines: +%d -%d, want +3 -2", add, del)
	}
	if ctx != 7 {
		t.Errorf("main.go context lines = %d, want 7", ctx)
	}
	// big.go has two hunks (ocd's CONTEXT_LINES=12 keeps them apart).
	if hunks := parsePatch(patchBigGo); len(hunks) != 2 {
		t.Errorf("big.go: got %d hunks, want 2", len(hunks))
	}
	// The new file has no old side at all.
	hunks = parsePatch(patchNewfileGo)
	if len(hunks) != 1 || len(hunks[0].lines) != 5 {
		t.Fatalf("newfile.go: got %d hunks / %d lines, want 1 / 5", len(hunks), len(hunks[0].lines))
	}
	for _, l := range hunks[0].lines {
		if l.kind != diffAdd || l.oldNum != 0 {
			t.Error("newfile.go lines must all be additions with no old number")
		}
	}
}

// TestDiffCounts checks the +N -M counts (ocd diff::counts).
func TestDiffCounts(t *testing.T) {
	for _, tc := range []struct {
		patch       string
		add, del    int
	}{
		{patchMainGo, 3, 2},
		{patchBigGo, 2, 2},
		{patchNewfileGo, 5, 0},
		{patchNestedGo, 0, 5},
		{patchUtilGo, 3, 3},
	} {
		if a, d := diffCounts(tc.patch); a != tc.add || d != tc.del {
			t.Errorf("counts = +%d -%d, want +%d -%d", a, d, tc.add, tc.del)
		}
	}
}

// diffRowsText renders diff rows and returns their visible text.
func diffRowsText(t *testing.T, patch string, width int, split bool) []string {
	t.Helper()
	rows, _ := renderDiffRows(parsePatch(patch), width, split, 0, wrapWord, "go")
	var out []string
	for _, r := range rows {
		if lipglossWidth(r) != width {
			t.Errorf("diff row width = %d, want %d", lipglossWidth(r), width)
		}
		out = append(out, stripANSI(r))
	}
	return out
}

func lipglossWidth(s string) int {
	return len([]rune(stripANSI(s)))
}

// TestDiffRenderUnified checks the unified rendering (ocd
// render_rows): the gutter with the line number and the +/- sign,
// the hunk header (only for hunks after the first, like ocd), the
// syntax colours, and the italic keywords.
func TestDiffRenderUnified(t *testing.T) {
	rows, _ := renderDiffRows(parsePatch(patchMainGo), 109, false, 0, wrapWord, "go")
	if len(rows) == 0 {
		t.Fatal("no diff rows rendered")
	}
	// The first row is the first context line: ocd renders the
	// hunk header only for hunks after the first.
	if !strings.Contains(stripANSI(rows[0]), "package main") {
		t.Errorf("first row = %q, want the first context line", stripANSI(rows[0]))
	}
	// big.go has two hunks: the second hunk's header row uses
	// the hunk colour (#828BB8).
	rows, _ = renderDiffRows(parsePatch(patchBigGo), 109, false, 0, wrapWord, "go")
	var hunk string
	for _, r := range rows {
		if strings.Contains(stripANSI(r), "@@ -26,15 +26,15 @@") {
			hunk = r
		}
	}
	if hunk == "" {
		t.Fatal("no second-hunk header row found")
	}
	if !strings.Contains(hunk, "38;2;130;139;184") {
		t.Error("hunk header must use the #828BB8 hunk colour")
	}
	rows, _ = renderDiffRows(parsePatch(patchMainGo), 109, false, 0, wrapWord, "go")
	plain := strings.Join(func() []string {
		var p []string
		for _, r := range rows {
			p = append(p, stripANSI(r))
		}
		return p
	}(), "\n")
	for _, want := range []string{
		"hello world", "hello world!", "brand new line", "fourth line added",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("unified diff missing %q", want)
		}
	}
	// A removed line: the "-" sign in #E26A75 on the removed
	// gutter background (#2D1F26), and the code syntax-highlighted
	// (keywords italic, like ocd's syntect theme).
	var removed string
	for _, r := range rows {
		if strings.Contains(stripANSI(r), "hello world") && !strings.Contains(stripANSI(r), "hello world!") {
			removed = r
		}
	}
	if removed == "" {
		t.Fatal("no removed line row found")
	}
	if !strings.Contains(removed, "\x1b[38;2;226;106;117m") {
		t.Error("removed line sign must use the #E26A75 colour")
	}
	if !strings.Contains(removed, "48;2;45;31;38") {
		t.Error("removed line gutter must use the #2D1F26 background")
	}
	// An added line: the "+" sign in #B8DB87 on #1B2B34.
	var added string
	for _, r := range rows {
		if strings.Contains(stripANSI(r), "brand new line") {
			added = r
		}
	}
	if added == "" {
		t.Fatal("no added line row found")
	}
	if !strings.Contains(added, "\x1b[38;2;184;219;135m") {
		t.Error("added line sign must use the #B8DB87 colour")
	}
	if !strings.Contains(added, "48;2;27;43;52") {
		t.Error("added line gutter must use the #1B2B34 background")
	}
	// Keywords render italic in ocd (func, package, return...).
	var kw string
	for _, r := range rows {
		if strings.Contains(stripANSI(r), "func main") {
			kw = r
		}
	}
	if kw == "" {
		t.Fatal("no \"func main\" row found")
	}
	if !strings.Contains(kw, "\x1b[3;38;2;157;124;216m") {
		t.Error("the func keyword must render italic like ocd")
	}
}

// TestDiffRenderSplit checks the split rendering (ocd render_rows
// with view == split): a modified file shows two gutters (old on
// the left, new on the right), while an added or deleted file stays
// unified even in split mode.
func TestDiffRenderSplit(t *testing.T) {
	rows := diffRowsText(t, patchMainGo, 109, true)
	plain := strings.Join(rows, "\n")
	if !strings.Contains(plain, "hello world!") || !strings.Contains(plain, "brand new line") {
		t.Error("split diff must show the added lines")
	}
	// A context row in split mode shows both numbers: the old
	// number on the left and the new number on the right.
	var ctx string
	for _, r := range rows {
		if strings.Contains(r, "package main") {
			ctx = r
		}
	}
	if ctx == "" {
		t.Fatal("no context row with \"package main\" found")
	}
	// "package main" is line 1 on both sides: the row must show
	// the number 1 twice (once per gutter).
	if strings.Count(ctx, "1") < 2 {
		t.Errorf("split context row = %q, want both gutters to show 1", ctx)
	}
	// An added file renders unified even when split is on: its
	// rows have a single gutter, so "package main" (line 1) shows
	// the number 1 only once.
	rows = diffRowsText(t, patchNewfileGo, 109, true)
	ctx = ""
	for _, r := range rows {
		if strings.Contains(r, "package main") {
			ctx = r
		}
	}
	if ctx == "" {
		t.Fatal("no newfile context row found")
	}
	if strings.Count(ctx, "1") != 1 {
		t.Errorf("added-file split row = %q, want a single gutter", ctx)
	}
}

// TestDiffTree checks the file tree (ocd diffview::tree_rows): the
// order follows the tree (directories first, files sorted), and a
// single-child directory chain collapses (src/deep).
func TestDiffTree(t *testing.T) {
	files := sampleDiffFiles()
	rows := treeRows(files)
	var names []string
	for _, r := range rows {
		names = append(names, r.name)
	}
	// The rows follow the tree: "src" has files directly under it
	// (big/main/newfile/util) as well as the "deep" subdir, so the
	// chain does not collapse (ocd only collapses a dir with no
	// files and a single subdir) — src and deep are separate rows.
	want := []string{"src", "deep", "nested.go", "big.go", "main.go", "newfile.go", "util.go"}
	if len(names) != len(want) {
		t.Fatalf("tree rows = %v, want %v", names, want)
	}
	for i, w := range want {
		if names[i] != w {
			t.Errorf("tree row %d = %q, want %q", i, names[i], w)
		}
	}
	// patchOrder is the tree order restricted to files.
	order := patchOrder(files)
	var paths []string
	for _, i := range order {
		paths = append(paths, files[i].path)
	}
	wantPaths := []string{
		"src/deep/nested.go", "src/big.go", "src/main.go", "src/newfile.go", "src/util.go",
	}
	for i, w := range wantPaths {
		if paths[i] != w {
			t.Errorf("patch order %d = %q, want %q", i, paths[i], w)
		}
	}
	// The deleted file's status is kept.
	if files[0].status != "deleted" || files[0].additions != 0 || files[0].deletions != 5 {
		t.Errorf("nested.go = %+v, want deleted +0 -5", files[0])
	}
}

// TestDiffSettings checks the Diffs settings accessors (the section
// already exists in /settings): view auto/split/unified, wrapping,
// file tree and single patch.
func TestDiffSettings(t *testing.T) {
	m := New("/tmp/gopencode-work")
	if got := m.diffView(); got != "auto" {
		t.Errorf("diffView = %q, want \"auto\"", got)
	}
	// auto: split only when the transcript is wider than 120.
	if m.diffSplitView(116) {
		t.Error("auto view at width 116 must be unified")
	}
	if !m.diffSplitView(156) {
		t.Error("auto view at width 156 must be split")
	}
	m.setDiffSetting("Layout", "split")
	if !m.diffSplitView(116) {
		t.Error("split view must be split at any width")
	}
	m.setDiffSetting("Layout", "unified")
	if m.diffSplitView(156) {
		t.Error("unified view must never split")
	}
	m.setDiffSetting("Layout", "auto")
	if got := m.diffWrapMode(); got != wrapWord {
		t.Errorf("diffWrapMode = %v, want word", got)
	}
	m.setDiffSetting("Wrapping", "none")
	if got := m.diffWrapMode(); got != wrapNone {
		t.Errorf("diffWrapMode = %v, want none", got)
	}
	m.setDiffSetting("Wrapping", "word")
	if !m.diffTreeEnabled() {
		t.Error("file tree must be on by default")
	}
	m.setDiffSetting("File tree", "off")
	if m.diffTreeEnabled() {
		t.Error("file tree must be off after setting it off")
	}
	m.setDiffSetting("File tree", "on")
	if m.diffSingle() {
		t.Error("single patch must be off by default")
	}
	m.setDiffSetting("Single patch", "on")
	if !m.diffSingle() {
		t.Error("single patch must be on after setting it on")
	}
}

// --- piece 6: the viewer ---------------------------------------------------

func diffModel(t *testing.T) Model {
	t.Helper()
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	m.openDiff()
	return m
}

// TestDiffViewerKeys checks the viewer shortcuts (ocd diffview keymap):
// j/k scroll, n/p move between files, m marks reviewed, v/s/b write
// the settings, gg goes to the top, q and esc close.
func TestDiffViewerKeys(t *testing.T) {
	m := diffModel(t)
	if m.diff == nil {
		t.Fatal("openDiff must set the viewer")
	}
	// j scrolls down, k back up.
	m = typeText(t, m, "j")
	if m.diff.scroll != 1 {
		t.Errorf("scroll = %d after j, want 1", m.diff.scroll)
	}
	m = typeText(t, m, "k")
	if m.diff.scroll != 0 {
		t.Errorf("scroll = %d after k, want 0", m.diff.scroll)
	}
	// n selects the next file in tree order. The current file at
	// the top is nested.go (index 0), so the first n goes to
	// big.go (index 1).
	m = typeText(t, m, "n")
	if m.diff.selected != 1 {
		t.Errorf("selected = %d after n, want 1 (big.go)", m.diff.selected)
	}
	m = typeText(t, m, "n")
	if m.diff.selected != 2 {
		t.Errorf("selected = %d after second n, want 2 (main.go)", m.diff.selected)
	}
	m = typeText(t, m, "p")
	if m.diff.selected != 1 {
		t.Errorf("selected = %d after p, want 1 (big.go)", m.diff.selected)
	}
	// m marks the selected file reviewed: the counter becomes 1/5.
	m = typeText(t, m, "m")
	if !m.diff.reviewed["src/big.go"] {
		t.Error("m must mark big.go reviewed")
	}
	view := stripANSI(m.View())
	if !strings.Contains(view, "1/5") {
		t.Error("counter must read 1/5 after marking one file reviewed")
	}
	// s toggles single patch and writes the setting.
	m = typeText(t, m, "s")
	if !m.diffSingle() {
		t.Error("single patch must be on after s")
	}
	m = typeText(t, m, "s")
	if m.diffSingle() {
		t.Error("single patch must be off after second s")
	}
	// b toggles the file tree and writes the setting.
	m = typeText(t, m, "b")
	if m.diffTreeEnabled() {
		t.Error("file tree must be off after b")
	}
	m = typeText(t, m, "b")
	if !m.diffTreeEnabled() {
		t.Error("file tree must be on after second b")
	}
	// gg goes to the top.
	m = typeText(t, m, "j")
	m = typeText(t, m, "gg")
	if m.diff.scroll != 0 {
		t.Errorf("scroll = %d after gg, want 0", m.diff.scroll)
	}
	// q closes the viewer.
	m = typeText(t, m, "q")
	if m.diff != nil {
		t.Error("q must close the viewer")
	}
	// esc closes it too.
	m = diffModel(t)
	m = press(t, m, tea.KeyEscape)
	if m.diff != nil {
		t.Error("esc must close the viewer")
	}
}

// TestDiffViewerToggleView checks the v shortcut (ocd diffview
// toggle_view): it only works when split is available (pane >=
// 100 cells), so this runs at 160 wide where the pane is 116.
func TestDiffViewerToggleView(t *testing.T) {
	m := New("/tmp/gopencode-work")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	m = updated.(Model)
	m.openDiff()
	if got := m.diffSetting("Layout"); got != "auto" {
		t.Fatalf("Layout = %q, want \"auto\"", got)
	}
	// auto at 160 is split, so v switches to unified.
	m = typeText(t, m, "v")
	if got := m.diffSetting("Layout"); got != "unified" {
		t.Errorf("Layout = %q after v, want \"unified\"", got)
	}
	m = typeText(t, m, "v")
	if got := m.diffSetting("Layout"); got != "split" {
		t.Errorf("Layout = %q after second v, want \"split\"", got)
	}
	// At 120 with the tree the pane is 86 < 100, so v is a no-op
	// (ocd: toggle_view is disabled when split is unavailable).
	m = diffModel(t)
	m = typeText(t, m, "v")
	if got := m.diffSetting("Layout"); got != "auto" {
		t.Errorf("Layout = %q after v at 120, want \"auto\" (no-op)", got)
	}
}

// TestDiffViewerHelpAndSource checks the "?" shortcuts dialog and
// the "d" source dialog (ocd open_diff_help / diff_source_selected).
func TestDiffViewerHelpAndSource(t *testing.T) {
	m := diffModel(t)
	m = typeText(t, m, "?")
	if m.dialog.kind != dialogDiffHelp {
		t.Fatalf("dialog kind = %v after ?, want dialogDiffHelp", m.dialog.kind)
	}
	view := stripANSI(m.View())
	for _, want := range []string{
		"Diff shortcuts", "Next file", "Split / unified", "Close diff viewer",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("help dialog missing %q", want)
		}
	}
	m = press(t, m, tea.KeyEscape)
	if m.dialog.kind != dialogNone {
		t.Error("esc must close the help dialog")
	}
	if m.diff == nil {
		t.Fatal("closing the help dialog must keep the viewer open")
	}
	// d opens the source select; picking Committed changes the
	// header label to "Committed".
	m = typeText(t, m, "d")
	if m.dialog.kind != dialogDiffSource {
		t.Fatalf("dialog kind = %v after d, want dialogDiffSource", m.dialog.kind)
	}
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogNone {
		t.Error("enter must close the source dialog")
	}
	if m.diff.mode != "committed" {
		t.Errorf("diff mode = %q, want \"committed\"", m.diff.mode)
	}
	view = stripANSI(m.View())
	if !strings.Contains(view, "Committed") {
		t.Error("viewer header must read Committed after switching the source")
	}
}

// TestDiffViewerMouse checks the wheel (3 lines per notch, the
// transcript speed) and clicking a tree row (selects the file).
func TestDiffViewerMouse(t *testing.T) {
	m := diffModel(t)
	m = mouse(t, m, tea.MouseMsg{X: 60, Y: 16, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.diff.scroll != 3 {
		t.Errorf("scroll = %d after one wheel tick, want 3", m.diff.scroll)
	}
	// Click the "main.go" tree row (tree rows start at row 2,
	// after the header): selects main.go (file index 2).
	view := stripANSI(m.View())
	y := rowWith(t, view, "main.go")
	if y < 0 {
		t.Fatal("no main.go row in the viewer")
	}
	m = click(t, m, 10, y)
	if m.diff.selected != 2 {
		t.Errorf("selected = %d after clicking main.go, want 2", m.diff.selected)
	}
}

// TestDiffViewerSingle checks single-patch mode: only the selected
// file's card is shown (the tree still lists every file, and the
// counter stays reviewed/total over all files — ocd's single
// capture shows the tree and "0/5").
func TestDiffViewerSingle(t *testing.T) {
	m := diffModel(t)
	m.setDiffSetting("Single patch", "on")
	m.diff.selected = 2 // main.go
	view := stripANSI(m.View())
	if !strings.Contains(view, "src/main.go") {
		t.Error("single mode must show the selected file's card")
	}
	if strings.Contains(view, "src/util.go") {
		t.Error("single mode must not show the other files' cards")
	}
	if strings.Contains(view, "src/big.go") {
		t.Error("single mode must not show the other files' cards")
	}
	if !strings.Contains(view, "0/5") {
		t.Error("single mode counter must stay 0/5 (all files)")
	}
}

// TestDiffViewerRenders checks the viewer renders like ocd at
// 120x32: the tree header with the counter, the visible card
// headers with their +N -M counts, and the tree footer. (The
// "escape close" footer only exists in compact mode, and the
// main.go/newfile.go cards are below the fold at this size.)
func TestDiffViewerRenders(t *testing.T) {
	m := diffModel(t)
	view := stripANSI(m.View())
	for _, want := range []string{
		"All · vs main", "0/5",
		"src/deep/nested.go", "+0 -5",
		"src/big.go", "+2 -2",
		"? help",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("viewer missing %q", want)
		}
	}
}

// TestDiffViewerCompact checks the compact viewer at 80x24 (ocd's
// compact layout): no tree, and the "escape close" footer with
// "? see all" on the last row.
func TestDiffViewerCompact(t *testing.T) {
	m := New("/tmp/gopencode-work")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m = updated.(Model)
	m.openDiff()
	view := stripANSI(m.View())
	lines := strings.Split(view, "\n")
	if len(lines) != 24 {
		t.Fatalf("compact viewer has %d rows, want 24", len(lines))
	}
	footer := lines[23]
	if !strings.Contains(footer, "escape close") {
		t.Errorf("compact footer = %q, want \"escape close\"", footer)
	}
	if !strings.Contains(footer, "? see all") {
		t.Errorf("compact footer = %q, want \"? see all\"", footer)
	}
	if !strings.Contains(view, "All · vs main") {
		t.Error("compact viewer must keep the header")
	}
}

// --- live-diff phase 4: /diff per turn ------------------------------------

// lastTurnMessages builds a session with an earlier turn (one edit,
// must be ignored) and a last turn with 2 edits + 1 write, plus a
// read row and a failed edit row (both must be ignored).
func lastTurnMessages() []Message {
	oldBlock := ".old-a { color: red; }\n.old-b { color: orange; }\n.old-c { color: yellow; }\n.old-d { color: green; }\n.old-e { color: blue; }\n.old-f { color: indigo; }\n.old-g { color: violet; }\n.old-h { color: gray; }"
	newBlock := ".new-a { color: crimson; }\n.new-b { color: coral; }\n.new-c { color: gold; }\n.new-d { color: lime; }\n.new-e { color: skyblue; }\n.new-f { color: purple; }\n.new-g { color: magenta; }\n.new-h { color: silver; }"
	hello := "<!DOCTYPE html>\n<html>\n<head>\n<title>Hello</title>\n</head>\n<body>\n<h1>Hello, world</h1>\n<p>A new page.</p>\n<p>Twelve lines, all new.</p>\n<p>That makes twelve.</p>\n</body>\n</html>\n"
	return []Message{
		{Role: "user", Body: "earlier turn"},
		{Role: "tool", Title: "edit", Body: "old.html",
			Patch: buildUnifiedDiff("a\nb\n", "a\nB\n", 1, 1, 3)},
		{Role: "user", Body: "Cambia los colores y crea hello.html"},
		{Role: "assistant", Body: "Listo."},
		{Role: "tool", Title: "read", Body: "page.html", Detail: "(24 lines)"},
		{Role: "tool", Title: "edit", Body: "page.html",
			Patch: buildUnifiedDiff(oldBlock, newBlock, 1, 1, 3)},
		{Role: "tool", Title: "edit", Body: "landing.html",
			Patch: buildUnifiedDiff("<div>floaty</div>\n", "<div>drift</div>\n", 1, 1, 3)},
		{Role: "tool", Title: "edit", Body: "broken.html", failed: true,
			Detail: "oldString not found",
			Patch: buildUnifiedDiff("x\n", "y\n", 1, 1, 3)},
		{Role: "tool", Title: "write", Body: "hello.html",
			Detail: "Created file successfully: hello.html (123 bytes)",
			Patch:  buildUnifiedDiff("", hello, 1, 1, 3)},
	}
}

// TestLastTurnDiffFiles checks the phase 4 source: 2 edits + 1
// write in the last turn become 3 cards with their +N -M; the
// earlier turn's edit, the read row and the failed edit are
// ignored; the new file is "added", the edits "modified".
func TestLastTurnDiffFiles(t *testing.T) {
	files := lastTurnDiffFiles(lastTurnMessages())
	if len(files) != 3 {
		t.Fatalf("lastTurnDiffFiles = %d files, want 3", len(files))
	}
	want := []struct {
		path, status string
		add, del     int
	}{
		{"page.html", "modified", 8, 8},
		{"landing.html", "modified", 1, 1},
		{"hello.html", "added", 12, 0},
	}
	for i, w := range want {
		f := files[i]
		if f.path != w.path || f.status != w.status || f.additions != w.add || f.deletions != w.del {
			t.Errorf("file %d = %+v, want path %q status %q +%d -%d",
				i, f, w.path, w.status, w.add, w.del)
		}
		if !strings.Contains(f.patch, "@@") {
			t.Errorf("file %d patch = %q, want hunks", i, f.patch)
		}
	}
}

// TestLastTurnDiffFilesMergesSameFile checks two edits to the same
// path in one turn merge into a single card with summed counts
// and both hunks.
func TestLastTurnDiffFilesMergesSameFile(t *testing.T) {
	msgs := []Message{
		{Role: "user", Body: "edit twice"},
		{Role: "tool", Title: "edit", Body: "a.html",
			Patch: buildUnifiedDiff("one\n", "ONE\n", 1, 1, 3)},
		{Role: "tool", Title: "edit", Body: "a.html",
			Patch: buildUnifiedDiff("two\n", "TWO\n", 5, 5, 3)},
		{Role: "tool", Title: "patch", Files: []diffFile{
			{path: "b.html", status: "modified",
				patch: buildUnifiedDiff("x\n", "y\n", 1, 1, 3)},
		}},
		{Role: "tool", Title: "patch", Files: []diffFile{
			{path: "b.html", status: "modified",
				patch: buildUnifiedDiff("p\n", "q\n", 9, 9, 3)},
		}},
	}
	files := lastTurnDiffFiles(msgs)
	if len(files) != 2 {
		t.Fatalf("lastTurnDiffFiles = %d files, want 2 (a.html + b.html)", len(files))
	}
	if files[0].path != "a.html" || files[0].additions != 2 || files[0].deletions != 2 {
		t.Errorf("a.html = %+v, want +2 -2 merged", files[0])
	}
	if got := strings.Count(files[0].patch, "@@ -"); got != 2 {
		t.Errorf("a.html patch has %d hunks, want 2", got)
	}
	if files[1].path != "b.html" || files[1].additions != 2 || files[1].deletions != 2 {
		t.Errorf("b.html = %+v, want +2 -2 merged from the two patch rows", files[1])
	}
}

// TestLastTurnDiffFilesEmpty checks the fallbacks: no messages, a
// turn with no file changes, and only an earlier turn leave the
// source empty (the viewer then opens the git diff instead).
func TestLastTurnDiffFilesEmpty(t *testing.T) {
	if got := lastTurnDiffFiles(nil); len(got) != 0 {
		t.Errorf("no messages = %d files, want 0", len(got))
	}
	msgs := []Message{
		{Role: "user", Body: "just read"},
		{Role: "tool", Title: "read", Body: "README.md", Detail: "(10 lines)"},
		{Role: "tool", Title: "bash", Body: "go test ./...", Detail: "ok"},
	}
	if got := lastTurnDiffFiles(msgs); len(got) != 0 {
		t.Errorf("read/bash turn = %d files, want 0", len(got))
	}
	// A write with no patch (old persisted row) is not a change
	// the viewer can show.
	msgs = append(msgs,
		Message{Role: "user", Body: "write again"},
		Message{Role: "tool", Title: "write", Body: "x.html", Detail: "Wrote file successfully: x.html (3 bytes)"},
	)
	if got := lastTurnDiffFiles(msgs); len(got) != 0 {
		t.Errorf("patch-less write = %d files, want 0", len(got))
	}
}

// TestDiffViewerLastTurnSource checks /diff after a turn with file
// changes: the viewer opens on "Last turn" with the 3 cards and
// their counts (no "vs main" base), and the source dialog switches
// back to the git diff and back to the last turn.
func TestDiffViewerLastTurnSource(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	m.cur().messages = lastTurnMessages()
	m.openDiff()
	if m.diff == nil {
		t.Fatal("openDiff must set the viewer")
	}
	if m.diff.mode != diffSourceLastTurn {
		t.Errorf("diff mode = %q, want %q", m.diff.mode, diffSourceLastTurn)
	}
	if len(m.diff.files) != 3 {
		t.Fatalf("viewer files = %d, want 3", len(m.diff.files))
	}
	view := stripANSI(m.View())
	for _, want := range []string{
		"Last turn", "0/3",
		"page.html", "landing.html", "hello.html",
		"+8 -8",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("viewer missing %q", want)
		}
	}
	if strings.Contains(view, "vs main") {
		t.Error("Last turn header must not show a git base")
	}
	// The source dialog lists Last turn; picking All switches to
	// the git diff (5 sample files), picking Last turn restores
	// the 3 turn files.
	// The source dialog opens with the selection on the current
	// source (Last turn, row 3); one Down wraps to All (row 0).
	m = typeText(t, m, "d")
	if m.dialog.kind != dialogDiffSource {
		t.Fatalf("dialog kind = %v after d, want dialogDiffSource", m.dialog.kind)
	}
	view = stripANSI(m.View())
	if !strings.Contains(view, "Last turn") || !strings.Contains(view, "previous turn") {
		t.Error("source dialog must list the Last turn source")
	}
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyEnter) // wraps to All (branch)
	if m.diff.mode != "branch" {
		t.Errorf("diff mode = %q after picking All, want \"branch\"", m.diff.mode)
	}
	if len(m.diff.files) != 5 {
		t.Errorf("git source files = %d, want 5 sample files", len(m.diff.files))
	}
	view = stripANSI(m.View())
	if !strings.Contains(view, "All · vs main") {
		t.Error("viewer header must read \"All · vs main\" after switching to git")
	}
	m = typeText(t, m, "d")
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyEnter) // sel 3 = Last turn
	if m.diff.mode != diffSourceLastTurn {
		t.Errorf("diff mode = %q after picking Last turn, want %q", m.diff.mode, diffSourceLastTurn)
	}
	if len(m.diff.files) != 3 {
		t.Errorf("Last turn files = %d after switching back, want 3", len(m.diff.files))
	}
}

// TestDiffViewerLastTurnNoGitRepo checks the phase 4 source needs
// no git: in a working directory without a .git, /diff still opens
// on the last turn's files.
func TestDiffViewerLastTurnNoGitRepo(t *testing.T) {
	dir := t.TempDir() // no .git in it; the source reads no repo
	t.Chdir(dir)
	m := New(dir)
	m = size120x32(t, m)
	m.cur().messages = lastTurnMessages()
	m.openDiff()
	if m.diff == nil {
		t.Fatal("openDiff must set the viewer")
	}
	if m.diff.mode != diffSourceLastTurn {
		t.Errorf("diff mode = %q in a non-git dir, want %q", m.diff.mode, diffSourceLastTurn)
	}
	if len(m.diff.files) != 3 {
		t.Errorf("viewer files = %d in a non-git dir, want 3", len(m.diff.files))
	}
}

// TestDiffViewerNoLastTurnFallsBackToGit checks a turn without
// file changes opens the git viewer exactly as before.
func TestDiffViewerNoLastTurnFallsBackToGit(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	m.cur().messages = []Message{
		{Role: "user", Body: "just read"},
		{Role: "tool", Title: "read", Body: "README.md", Detail: "(10 lines)"},
	}
	m.openDiff()
	if m.diff.mode != "branch" {
		t.Errorf("diff mode = %q after a no-change turn, want \"branch\"", m.diff.mode)
	}
	if len(m.diff.files) != 5 {
		t.Errorf("viewer files = %d, want 5 sample (git) files", len(m.diff.files))
	}
	view := stripANSI(m.View())
	if !strings.Contains(view, "All · vs main") {
		t.Error("viewer header must read \"All · vs main\" after a no-change turn")
	}
}

// --- piece 7: full output (collapse + expand) ------------------------------

// TestDiffCollapseShell checks the collapsed shell preview (ocd
// collapse_shell): the command to 2 lines, the output to the tail
// with the "(N earlier lines)" label.
func TestDiffCollapseShell(t *testing.T) {
	msgs := sampleMessages()
	long := msgs[6]
	if long.Title != "bash" || long.Body != "go test ./..." {
		t.Fatalf("sample message 6 = %+v, want the long bash", long)
	}
	cmd, out, overflow := collapseShell("$ "+long.Body, strings.TrimSpace(long.Detail), 10, 10*maxInt(20, 116-8))
	if !overflow {
		t.Error("the long bash output must overflow the preview")
	}
	if cmd != "$ go test ./..." {
		t.Errorf("collapsed command = %q", cmd)
	}
	if !strings.HasPrefix(out, "(8 earlier lines)\n") {
		t.Errorf("collapsed output = %q, want the \"(8 earlier lines)\" label first", out)
	}
	tail := strings.Split(out, "\n")[1:]
	if len(tail) != 7 {
		t.Errorf("collapsed output tail = %d lines, want 7", len(tail))
	}
	if !strings.Contains(tail[0], "tree") || !strings.Contains(tail[len(tail)-1], "source") {
		t.Errorf("collapsed output tail = %v, want the last 7 lines", tail)
	}
	// A short output does not overflow: no label, full output.
	if _, out, overflow := collapseShell("$ go version", "go1.23.0 windows/amd64", 10, 10*maxInt(20, 116-8)); overflow || out != "go1.23.0 windows/amd64" {
		t.Errorf("short bash collapse = %q (overflow %v), want the full output", out, overflow)
	}
}

// TestDiffEditTranscript checks the edit block in the transcript
// (ocd render_tool "edit"): the "← Edit <path>" header and the full
// diff body, always shown (no toggle).
func TestDiffEditTranscript(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	// Scroll to the edit block: the markdown answer (piece 9)
	// pushes it below the first screen.
	m, _ = toolRow(t, m, "edit", "src/main.go")
	view := stripANSI(m.View())
	// The viewport only shows the edit block's first rows; the
	// whole diff is checked below via renderMessage.
	for _, want := range []string{
		"← Edit src/main.go",
		"hello world!", "brand new line",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("transcript edit block missing %q", want)
		}
	}
	// The write and patch blocks render the same way.
	write := Message{Role: "tool", Title: "write", Body: "src/newfile.go", Detail: "package main\n\nfunc NewFeature() {}"}
	rows := m.renderMessage(write, 116, "build")
	plain := strings.Join(func() []string {
		var p []string
		for _, r := range rows {
			p = append(p, stripANSI(r))
		}
		return p
	}(), "\n")
	if !strings.Contains(plain, "# Wrote src/newfile.go") {
		t.Errorf("write block = %q, want the \"# Wrote\" header", plain)
	}
	if !strings.Contains(plain, "NewFeature") || !strings.Contains(plain, "1") {
		t.Errorf("write block = %q, want the numbered content", plain)
	}
	patch := Message{Role: "tool", Title: "patch", Files: sampleDiffFiles()[:2]}
	rows = m.renderMessage(patch, 116, "build")
	plain = strings.Join(func() []string {
		var p []string
		for _, r := range rows {
			p = append(p, stripANSI(r))
		}
		return p
	}(), "\n")
	// change_counts omits the zero side: the deleted file shows
	// "-5 lines", not "+0 -5 lines".
	if !strings.Contains(plain, "# Deleted src/deep/nested.go") || !strings.Contains(plain, "-5 lines") {
		t.Errorf("patch block = %q, want the deleted file with its counts", plain)
	}
	if !strings.Contains(plain, "← Patched src/big.go") {
		t.Errorf("patch block = %q, want the patched file header", plain)
	}
	// The edit block rendered on its own starts collapsed: the
	// header carries the +3 -2 counts, the first 10 diff lines
	// show, and the rest hides behind the footer (the viewport
	// only shows its first rows).
	edit := Message{Role: "tool", Title: "edit", Body: "src/main.go", Patch: patchMainGo}
	rows = m.renderMessage(edit, 116, "build")
	plain = strings.Join(func() []string {
		var p []string
		for _, r := range rows {
			p = append(p, stripANSI(r))
		}
		return p
	}(), "\n")
	for _, want := range []string{"← Edit src/main.go", "+3 -2", "hello world!", "brand new line", "(2 more lines, Ctrl+O to expand)"} {
		if !strings.Contains(plain, want) {
			t.Errorf("collapsed edit block missing %q", want)
		}
	}
	if strings.Contains(plain, "fourth line added") {
		t.Errorf("collapsed edit block = %q, want the lines past the preview hidden", plain)
	}
	// Expanded, the whole diff shows.
	edit.expanded = true
	rows = m.renderMessage(edit, 116, "build")
	plain = strings.Join(func() []string {
		var p []string
		for _, r := range rows {
			p = append(p, stripANSI(r))
		}
		return p
	}(), "\n")
	for _, want := range []string{"← Edit src/main.go", "hello world!", "brand new line", "fourth line added"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expanded edit block missing %q", want)
		}
	}
	if strings.Contains(plain, "more lines") {
		t.Errorf("expanded edit block = %q, want no collapsed footer", plain)
	}
}

// TestRenderReadToolBlock: a read of a file renders as a block
// with its content and line numbers (like write), collapsed to a
// preview behind a "(N more lines, click to expand)" label;
// a directory listing stays the old one-liner.
func TestRenderReadToolBlock(t *testing.T) {
	m := New("/tmp/gopencode-work")
	plain := func(msg Message) string {
		rows := m.renderMessage(msg, 116, "build")
		var p []string
		for _, r := range rows {
			p = append(p, stripANSI(r))
		}
		return strings.Join(p, "\n")
	}
	// Expanded: the whole content, numbered, visible.
	detail := "1: <h1>Hello</h1>\n2: <p>Old text</p>\n3: <p>Keep me</p>"
	got := plain(Message{Role: "tool", Title: "read", Body: "page.html", Detail: detail, expanded: true})
	for _, want := range []string{"→ Read page.html", "Hello", "Old text", "Keep me"} {
		if !strings.Contains(got, want) {
			t.Errorf("expanded read block = %q, want %q", got, want)
		}
	}
	// Offset reads keep the real file line numbers.
	got = plain(Message{Role: "tool", Title: "read", Body: "web.html", Detail: "105: late line\n106: later", expanded: true})
	if !strings.Contains(got, "105") || !strings.Contains(got, "late line") {
		t.Errorf("offset read block = %q, want line 105 shown", got)
	}
	// Collapsed: the first 10 lines and the more-lines label.
	var b strings.Builder
	for i := 1; i <= 15; i++ {
		fmt.Fprintf(&b, "%d: line %d\n", i, i)
	}
	got = plain(Message{Role: "tool", Title: "read", Body: "big.html", Detail: strings.TrimRight(b.String(), "\n")})
	if !strings.Contains(got, "line 1") || strings.Contains(got, "line 15") {
		t.Errorf("collapsed read block = %q, want the first lines only", got)
	}
	if !strings.Contains(got, "(5 more lines, click to expand)") {
		t.Errorf("collapsed read block = %q, want the more-lines label", got)
	}
	// A directory listing stays a one-liner, one entry per line.
	got = plain(Message{Role: "tool", Title: "read", Body: "Desktop", Detail: "dir\tfoo\nfile\tbar.html"})
	if !strings.Contains(got, "→ Read Desktop") || strings.Contains(got, "more lines") {
		t.Errorf("directory read = %q, want the old one-liner", got)
	}
}

// TestParseReadDetail: the "N: " prefixes are stripped and the
// numbers kept; lines without one (the truncation notice) keep
// no number.
func TestParseReadDetail(t *testing.T) {
	lines := parseReadDetail("1: <h1>Hello</h1>\n2: 12: foo\n... (truncated: file is 37431 bytes, showing the first 200000)")
	if len(lines) != 3 {
		t.Fatalf("lines = %+v, want 3", lines)
	}
	if lines[0].num != 1 || lines[0].text != "<h1>Hello</h1>" {
		t.Errorf("lines[0] = %+v, want num 1, text <h1>Hello</h1>", lines[0])
	}
	if lines[1].num != 2 || lines[1].text != "12: foo" {
		t.Errorf("lines[1] = %+v, want num 2, text 12: foo", lines[1])
	}
	if lines[2].num != 0 || !strings.HasPrefix(lines[2].text, "... (truncated:") {
		t.Errorf("lines[2] = %+v, want no number, the truncation notice", lines[2])
	}
	if isReadDirListing("dir\tfoo\nfile\tbar.html") != true || isReadDirListing("1: hello") != false {
		t.Error("isReadDirListing misclassified a listing or a file")
	}
}

// TestSegsToCellsDropsCarriageReturn: a raw \r is a terminal
// control character, not a printable cell. CRLF lines (a Windows
// checkout) carry one at the end; if it became a cell, the
// terminal would move the cursor to column 0 mid-row and the fill
// spaces would overwrite the start of the line.
func TestSegsToCellsDropsCarriageReturn(t *testing.T) {
	cells := segsToCells([]hlSeg{{text: "package modal\r", fg: fgBase}, {text: "\r", fg: fgBase}})
	for _, c := range cells {
		if c.r == '\r' {
			t.Fatalf("segsToCells kept a \\r cell: %v", cells)
		}
	}
	if len(cells) != len("package modal") {
		t.Errorf("segsToCells returned %d cells, want %d", len(cells), len("package modal"))
	}
}

// --- buildUnifiedDiff (live-diff phase 0) ----------------------------------

// TestBuildUnifiedDiffSimpleBlock: one changed line in the middle
// of a file yields a single hunk with 3 context lines on each
// side and real line numbers, in the format parsePatch reads.
func TestBuildUnifiedDiffSimpleBlock(t *testing.T) {
	oldText := "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n"
	newText := "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello world\")\n}\n"
	got := buildUnifiedDiff(oldText, newText, 1, 1, 3)
	want := "@@ -3,5 +3,5 @@\n import \"fmt\"\n \n func main() {\n-\tfmt.Println(\"hello\")\n+\tfmt.Println(\"hello world\")\n }"
	if got != want {
		t.Fatalf("buildUnifiedDiff =\n%s\nwant\n%s", got, want)
	}
	// The built diff parses back into the same change: 3 context
	// lines before, the -/+ pair, and the closing brace.
	hunks := parsePatch(got)
	if len(hunks) != 1 || len(hunks[0].lines) != 6 {
		t.Fatalf("parsePatch(built) = %d hunks, %d lines, want 1 hunk of 6 lines", len(hunks), len(hunks[0].lines))
	}
	if add, del := diffCounts(got); add != 1 || del != 1 {
		t.Errorf("diffCounts(built) = +%d -%d, want +1 -1", add, del)
	}
}

// TestBuildUnifiedDiffNoChange: identical texts produce an empty
// diff (nothing to show), not an empty hunk.
func TestBuildUnifiedDiffNoChange(t *testing.T) {
	if got := buildUnifiedDiff("a\nb\n", "a\nb\n", 1, 1, 3); got != "" {
		t.Errorf("identical texts = %q, want empty", got)
	}
	if got := buildUnifiedDiff("", "", 1, 1, 3); got != "" {
		t.Errorf("empty texts = %q, want empty", got)
	}
}

// TestBuildUnifiedDiffNewFile: a file with no old content diffs
// as all additions starting at line 1.
func TestBuildUnifiedDiffNewFile(t *testing.T) {
	got := buildUnifiedDiff("", "package main\n\nfunc main() {}\n", 1, 1, 3)
	want := "@@ -0,0 +1,3 @@\n+package main\n+\n+func main() {}"
	if got != want {
		t.Fatalf("new file diff =\n%s\nwant\n%s", got, want)
	}
	if add, del := diffCounts(got); add != 3 || del != 0 {
		t.Errorf("diffCounts(new file) = +%d -%d, want +3 -0", add, del)
	}
}

// TestBuildUnifiedDiffDeletedFile: deleting a file diffs as all
// removals.
func TestBuildUnifiedDiffDeletedFile(t *testing.T) {
	got := buildUnifiedDiff("one\ntwo\n", "", 1, 1, 3)
	want := "@@ -1,2 +0,0 @@\n-one\n-two"
	if got != want {
		t.Fatalf("deleted file diff =\n%s\nwant\n%s", got, want)
	}
}

// TestBuildUnifiedDiffTwoHunks: changes separated by more than
// 2*context unchanged lines become separate hunks with their own
// real line numbers.
func TestBuildUnifiedDiffTwoHunks(t *testing.T) {
	var oldB, newB strings.Builder
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&oldB, "line %d\n", i)
		if i == 2 {
			fmt.Fprintf(&newB, "line 2 changed\n")
		} else if i == 18 {
			fmt.Fprintf(&newB, "line 18 changed\n")
		} else {
			fmt.Fprintf(&newB, "line %d\n", i)
		}
	}
	got := buildUnifiedDiff(oldB.String(), newB.String(), 1, 1, 3)
	hunks := parsePatch(got)
	if len(hunks) != 2 {
		t.Fatalf("two distant changes = %d hunks, want 2:\n%s", len(hunks), got)
	}
	if hunks[0].header != "@@ -1,5 +1,5 @@" || hunks[1].header != "@@ -15,6 +15,6 @@" {
		t.Errorf("hunk headers = %q, %q, want @@ -1,5 +1,5 @@ and @@ -15,6 +15,6 @@", hunks[0].header, hunks[1].header)
	}
}

// TestBuildUnifiedDiffCRLF: the user's files are CRLF; the diff
// works on the LF view (like applyEdit) and never leaks a \r
// into the output, while the line numbers still match the file.
func TestBuildUnifiedDiffCRLF(t *testing.T) {
	oldText := "one\r\ntwo\r\nthree\r\nfour\r\n"
	newText := "one\r\nTWO\r\nthree\r\nfour\r\n"
	got := buildUnifiedDiff(oldText, newText, 1, 1, 3)
	if strings.Contains(got, "\r") {
		t.Fatalf("CRLF diff leaks \\r:\n%q", got)
	}
	want := "@@ -1,4 +1,4 @@\n one\n-two\n+TWO\n three\n four"
	if got != want {
		t.Fatalf("CRLF diff =\n%s\nwant\n%s", got, want)
	}
}

// TestBuildUnifiedDiffLCSInsideBlock: when the middle of a change
// shares lines, the LCS keeps them as context instead of showing
// the whole block as removed+added.
func TestBuildUnifiedDiffLCSInsideBlock(t *testing.T) {
	oldText := "a\nb\nc\nd\ne\n"
	newText := "a\nB\nc\nd\nE\n"
	got := buildUnifiedDiff(oldText, newText, 1, 1, 3)
	hunks := parsePatch(got)
	if len(hunks) != 1 {
		t.Fatalf("LCS diff = %d hunks, want 1:\n%s", len(hunks), got)
	}
	if add, del := diffCounts(got); add != 2 || del != 2 {
		t.Errorf("diffCounts = +%d -%d, want +2 -2 (b->B, e->E, a/c/d kept)", add, del)
	}
	var ctx []string
	for _, l := range hunks[0].lines {
		if l.kind == diffContext {
			ctx = append(ctx, l.text)
		}
	}
	if strings.Join(ctx, ",") != "a,c,d" {
		t.Errorf("context lines = %v, want [a c d]", ctx)
	}
}

// TestCollapseDiffHunks: the collapsed preview keeps the first
// 10 diff lines and reports the rest.
func TestCollapseDiffHunks(t *testing.T) {
	var oldB, newB strings.Builder
	for i := 1; i <= 15; i++ {
		fmt.Fprintf(&oldB, "old %d\n", i)
		fmt.Fprintf(&newB, "new %d\n", i)
	}
	hunks := parsePatch(buildUnifiedDiff(oldB.String(), newB.String(), 1, 1, 3))
	visible, more := collapseDiffHunks(hunks, 10)
	kept := 0
	for _, h := range visible {
		kept += len(h.lines)
	}
	if kept != 10 || more != 20 {
		t.Errorf("collapse kept %d lines with %d more, want 10 and 20", kept, more)
	}
	visible, more = collapseDiffHunks(hunks, 100)
	if more != 0 || len(visible) != len(hunks) {
		t.Errorf("collapse under the limit cut %d lines, want none cut", more)
	}
}

// --- word-level emphasis (live-diff phase 3) -------------------------------

// TestDiffChangedRange checks the changed-middle ranges: the
// common prefix and suffix (by rune) are excluded, the suffix
// never overlaps the prefix, and either side may be empty.
func TestDiffChangedRange(t *testing.T) {
	for _, tc := range []struct {
		old, new string
		oS, oE   int
		nS, nE   int
	}{
		// The user's real case: one word inside a long line.
		{"animation: floaty 2s infinite;", "animation: drift 2s infinite;", 11, 17, 11, 16},
		// Identical texts: nothing changed.
		{"same line", "same line", 9, 9, 9, 9},
		// Pure insertion at the end / pure deletion.
		{"helper", "helper v2", 6, 6, 6, 9},
		{"helper v2", "helper", 6, 9, 6, 6},
		// Whole line changed, no common prefix or suffix.
		{"aaaa", "bbbb", 0, 4, 0, 4},
		// Empty sides.
		{"", "new", 0, 0, 0, 3},
		{"old", "", 0, 3, 0, 0},
		{"", "", 0, 0, 0, 0},
		// Suffix must not overlap the prefix: "ab" -> "aab"
		// shares the "a" prefix, the "b" suffix, and inserts
		// one "a" — the second "a" is not also a suffix.
		{"ab", "aab", 1, 1, 1, 2},
		// Unicode: runes, not bytes — "café" differs in the
		// last rune only, and the emoji prefix is 1 rune.
		{"// café floaty", "// café drift", 8, 14, 8, 13},
		{"🎉 old", "🎉 new", 2, 5, 2, 5},
		// Shared prefix and suffix with nothing between on
		// one side: the quotes stay, only " v2" is added.
		// `return "helper"` is 15 runes: prefix 14
		// (`return "helper`), suffix 1 (the closing quote).
		{`return "helper"`, `return "helper v2"`, 14, 14, 14, 17},
	} {
		oS, oE, nS, nE := diffChangedRange(tc.old, tc.new)
		if oS != tc.oS || oE != tc.oE || nS != tc.nS || nE != tc.nE {
			t.Errorf("diffChangedRange(%q, %q) = (%d,%d,%d,%d), want (%d,%d,%d,%d)",
				tc.old, tc.new, oS, oE, nS, nE, tc.oS, tc.oE, tc.nS, tc.nE)
		}
	}
}

// TestEmphasizeSegs checks that marking a rune range splits the
// highlighted segments at the boundaries and marks only the
// middle piece, including across a segment boundary (the keyword
// "return" ends where the changed range starts).
func TestEmphasizeSegs(t *testing.T) {
	segs := []hlSeg{
		{text: "return ", fg: hlKeyword, italic: true},
		{text: `"helper v2"`, fg: hlString},
	}
	got := emphasizeSegs(segs, 14, 17)
	var marked, plain string
	for _, s := range got {
		if s.emph {
			marked += s.text
		} else {
			plain += s.text
		}
	}
	if marked != " v2" {
		t.Errorf("emphasized = %q, want %q", marked, " v2")
	}
	if plain != `return "helper"` {
		t.Errorf("plain = %q, want %q", plain, `return "helper"`)
	}
	// An empty range marks nothing.
	if got := emphasizeSegs(segs, 5, 5); len(got) != len(segs) {
		t.Errorf("empty range split %d segs into %d", len(segs), len(got))
	}
	// A range covering a whole segment marks it entire.
	got = emphasizeSegs(segs, 0, 7)
	if len(got) != 2 || !got[0].emph || got[1].emph {
		t.Errorf("whole-segment range = %+v, want only the first seg emphasized", got)
	}
}

// diffEmphCells renders a patch and returns the visible text of
// each row plus its cells, for emphasis assertions.
func diffEmphCells(t *testing.T, patch string, width int, split bool) ([]string, [][]cell) {
	t.Helper()
	rows, _ := renderDiffRows(parsePatch(patch), width, split, 0, wrapWord, "")
	var texts []string
	var cells [][]cell
	for _, r := range rows {
		texts = append(texts, stripANSI(r))
		cells = append(cells, parseLine(r))
	}
	return texts, cells
}

// emphRunes returns the runes of the cells carrying the emphasis
// background, in row order, and whether any cell is bold.
func emphRunes(cells [][]cell) (string, bool) {
	var b strings.Builder
	bold := false
	for _, row := range cells {
		for _, c := range row {
			if c.bg == colorOf(diffEmphAddedBG) || c.bg == colorOf(diffEmphRemovedBG) {
				b.WriteRune(c.ch)
				if c.bold {
					bold = true
				}
			}
		}
	}
	return b.String(), bold
}

// cellAt returns the cell for the rune at index i of the row's
// visible text (parseLine yields one cell per visible rune).
func cellAt(row []cell, text, word string) (cell, bool) {
	i := strings.Index(text, word)
	if i < 0 {
		return cell{}, false
	}
	// Index is in bytes; the rows under test are ASCII here,
	// and the unicode case uses emphRunes instead.
	return row[i], true
}

const wordEditPatch = "@@ -1,5 +1,5 @@\n" +
	" <div class=\"hero\">\n" +
	"-<div class=\"hero-badge\" style=\"animation: floaty 2s ease-in-out infinite;\">Cobranza</div>\n" +
	"+<div class=\"hero-badge\" style=\"animation: drift 2s ease-in-out infinite;\">Cobranza</div>\n" +
	" <p>Texto que se queda igual.</p>\n" +
	" </body>"

// TestDiffWordEmphasisUnified: in a clear 1:1 pair, only the
// changed word carries the emphasis background + bold —
// "floaty" on the removed line, "drift" on the added line —
// while the shared prefix and suffix keep the plain line
// background.
func TestDiffWordEmphasisUnified(t *testing.T) {
	texts, cells := diffEmphCells(t, wordEditPatch, 120, false)
	var removed, added int
	for i, txt := range texts {
		if strings.Contains(txt, "floaty") {
			removed = i
		}
		if strings.Contains(txt, "drift") {
			added = i
		}
	}
	if removed == 0 || added == 0 {
		t.Fatalf("no floaty/drift rows in:\n%s", strings.Join(texts, "\n"))
	}
	for _, tc := range []struct {
		row  int
		word string
		bg   color.Color
	}{
		{removed, "floaty", diffEmphRemovedBG},
		{added, "drift", diffEmphAddedBG},
	} {
		c, ok := cellAt(cells[tc.row], texts[tc.row], tc.word)
		if !ok {
			t.Fatalf("word %q not found in row %q", tc.word, texts[tc.row])
		}
		if c.bg != colorOf(tc.bg) {
			t.Errorf("%q cell bg = %+v, want emphasis %+v", tc.word, c.bg, colorOf(tc.bg))
		}
		if !c.bold {
			t.Errorf("%q cell must be bold", tc.word)
		}
	}
	// The shared prefix ("animation: ") and suffix
	// (" 2s ease-in-out") stay on the plain line background.
	c, _ := cellAt(cells[removed], texts[removed], "animation")
	if c.bg != colorOf(diffCodeRemoved) {
		t.Errorf("shared prefix bg = %+v, want plain removed %+v", c.bg, colorOf(diffCodeRemoved))
	}
	if c.bold {
		t.Error("shared prefix must not be bold")
	}
	c, _ = cellAt(cells[added], texts[added], "ease-in-out")
	if c.bg != colorOf(diffCodeAdded) {
		t.Errorf("shared suffix bg = %+v, want plain added %+v", c.bg, colorOf(diffCodeAdded))
	}
	// Context lines get no emphasis at all.
	for i, txt := range texts {
		if strings.Contains(txt, "Texto que se queda") {
			for _, c := range cells[i] {
				if c.bg == colorOf(diffEmphAddedBG) || c.bg == colorOf(diffEmphRemovedBG) {
					t.Errorf("context line carries emphasis: %q", txt)
				}
			}
		}
	}
}

// TestDiffWordEmphasisNoPair: in a longer run (2 removes + 2
// adds) the pairing is not evident, so no line gets emphasis —
// the plain per-line highlight stays.
func TestDiffWordEmphasisNoPair(t *testing.T) {
	patch := "@@ -1,6 +1,6 @@\n" +
		" context\n" +
		"-old one floaty\n" +
		"-old two floaty\n" +
		"+new one drift\n" +
		"+new two drift\n" +
		" context\n"
	_, cells := diffEmphCells(t, patch, 120, false)
	if got, _ := emphRunes(cells); got != "" {
		t.Errorf("multi-line run emphasized %q, want no emphasis", got)
	}
}

// TestDiffWordEmphasisSplit: the split view pairs the sides
// visually already, so it gets no word emphasis (unified only).
func TestDiffWordEmphasisSplit(t *testing.T) {
	_, cells := diffEmphCells(t, wordEditPatch, 120, true)
	if got, _ := emphRunes(cells); got != "" {
		t.Errorf("split view emphasized %q, want no emphasis", got)
	}
}

// TestDiffWordEmphasisNarrow: at 80 columns the long line wraps
// onto several visual rows; the emphasis survives the wrap —
// the emphasized runes across all rows still spell exactly the
// two changed words, and they stay bold.
func TestDiffWordEmphasisNarrow(t *testing.T) {
	_, cells := diffEmphCells(t, wordEditPatch, 80, false)
	got, bold := emphRunes(cells)
	if got != "floatydrift" {
		t.Errorf("emphasized runes at 80 cols = %q, want %q", got, "floatydrift")
	}
	if !bold {
		t.Error("emphasized runes at 80 cols must be bold")
	}
}

// TestDiffWordEmphasisUnicode: emphasis ranges are rune-based,
// so a line with an emoji and accents emphasizes the right word.
func TestDiffWordEmphasisUnicode(t *testing.T) {
	patch := "@@ -1,3 +1,3 @@\n" +
		" context\n" +
		"-// 🎉 café floaty\n" +
		"+// 🎉 café drift\n" +
		" context\n"
	_, cells := diffEmphCells(t, patch, 120, false)
	got, _ := emphRunes(cells)
	if got != "floatydrift" {
		t.Errorf("unicode emphasized runes = %q, want %q", got, "floatydrift")
	}
}

// --- highlightLine: trailing backslash in string ---------------------------

// highlightSegsText joins the segment texts back into the line.
func highlightSegsText(segs []hlSeg) string {
	var b strings.Builder
	for _, s := range segs {
		b.WriteString(s.text)
	}
	return b.String()
}

// TestHighlightLineTrailingBackslashGeneric is the user's crash:
// a 28-byte line starting with '"' and ending with '\' panicked
// with "slice bounds out of range [:29] with length 28" because
// the string scanner skipped the escape with j += 2 past len(line).
func TestHighlightLineTrailingBackslashGeneric(t *testing.T) {
	line := "\"" + strings.Repeat("a", 26) + "\\"
	if len(line) != 28 {
		t.Fatalf("fixture line is %d bytes, want 28", len(line))
	}
	segs := highlightLine(line, "")
	if got := highlightSegsText(segs); got != line {
		t.Errorf("segments join to %q, want %q", got, line)
	}
	if len(segs) != 1 || segs[0].fg != hlString {
		t.Errorf("got %d segments, want one hlString segment covering the whole line", len(segs))
	}
}

// TestHighlightGoLineTrailingBackslash is the same panic shape
// through the Go tokenizer (highlightGoLine).
func TestHighlightGoLineTrailingBackslash(t *testing.T) {
	line := "\"" + strings.Repeat("a", 26) + "\\"
	segs := highlightLine(line, "go")
	if got := highlightSegsText(segs); got != line {
		t.Errorf("segments join to %q, want %q", got, line)
	}
	if len(segs) != 1 || segs[0].fg != hlString {
		t.Errorf("got %d segments, want one hlString segment covering the whole line", len(segs))
	}
}

// TestHighlightLineTrailingBackslashMidLine: the string starts
// mid-line and the backslash is still the last byte.
func TestHighlightLineTrailingBackslashMidLine(t *testing.T) {
	for _, ft := range []string{"", "go"} {
		line := "x := \"abc\\"
		segs := highlightLine(line, ft)
		if got := highlightSegsText(segs); got != line {
			t.Errorf("filetype %q: segments join to %q, want %q", ft, got, line)
		}
		last := segs[len(segs)-1]
		if last.fg != hlString || last.text != "\"abc\\" {
			t.Errorf("filetype %q: last segment = %q (fg %v), want %q as hlString", ft, last.text, last.fg, "\"abc\\")
		}
	}
}

// TestHighlightLineTrailingBackslashMultibyte: multibyte runes
// inside the string must not shift the byte indices.
func TestHighlightLineTrailingBackslashMultibyte(t *testing.T) {
	for _, ft := range []string{"", "go"} {
		line := "\"subtítulos\\"
		segs := highlightLine(line, ft)
		if got := highlightSegsText(segs); got != line {
			t.Errorf("filetype %q: segments join to %q, want %q", ft, got, line)
		}
		if len(segs) != 1 || segs[0].fg != hlString {
			t.Errorf("filetype %q: got %d segments, want one hlString segment covering the whole line", ft, len(segs))
		}
	}
}

// TestHighlightLineClosedString: normally closed strings, and a
// string ending in an escaped backslash, still tokenise as one
// string segment (no behaviour change from the fix).
func TestHighlightLineClosedString(t *testing.T) {
	for _, ft := range []string{"", "go"} {
		for _, line := range []string{"\"abc\"", "\"abc\\\\\""} {
			segs := highlightLine(line, ft)
			if got := highlightSegsText(segs); got != line {
				t.Errorf("filetype %q line %q: segments join to %q", ft, line, got)
			}
			if len(segs) != 1 || segs[0].fg != hlString {
				t.Errorf("filetype %q line %q: got %d segments, want one hlString segment", ft, line, len(segs))
			}
		}
	}
}
