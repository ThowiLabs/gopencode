package tui

// Recovered tests: the coverage lost when internal/tui/model_test.go
// was accidentally overwritten and rebuilt (2026-12-02). The
// production code was untouched; these tests re-guard the behaviours
// the lost tests covered. They live in this separate file on purpose:
// model_test.go must not be overwritten again.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	lipgloss "charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// --- helpers local to the recovered tests -------------------------------

// sendRunes sends one KeyRunes message (possibly with control runes,
// like the NUL a lone Ctrl key produces on Windows) to the model.
func sendRunes(t *testing.T, m Model, rs ...rune) Model {
	t.Helper()
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: rs})
	return updated.(Model)
}

// writeTestFile creates path (parents included) with content.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mentionDir builds a temp working directory for "@" popup tests:
// README.md, docs/guide.md, main.go and src/app.go.
func mentionDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "README.md"), "# readme\n")
	writeTestFile(t, filepath.Join(dir, "docs", "guide.md"), "# guide\n")
	writeTestFile(t, filepath.Join(dir, "main.go"), "package main\n")
	writeTestFile(t, filepath.Join(dir, "src", "app.go"), "package src\n")
	return dir
}

// mentionModel returns a sized model rooted at dir, with the "@"
// file list read from it.
func mentionModel(t *testing.T, dir string) Model {
	t.Helper()
	return size120x32(t, New(dir))
}

// openModelsDialog opens the /models dialog and returns the model.
func openModelsDialog(t *testing.T, m Model) Model {
	t.Helper()
	m = typeText(t, m, "/models")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogModels {
		t.Fatalf("dialog = %v, want the models dialog", m.dialog.kind)
	}
	return m
}

// openExportDialog opens the /export dialog and returns the model.
func openExportDialog(t *testing.T, m Model) Model {
	t.Helper()
	m = typeText(t, m, "/export")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogExport {
		t.Fatalf("dialog = %v, want the export dialog", m.dialog.kind)
	}
	return m
}

// openSessionsDialog opens the session selector and returns it.
func openSessionsDialog(t *testing.T, m Model) Model {
	t.Helper()
	m = typeText(t, m, "/sessions")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogSessions {
		t.Fatalf("dialog = %v, want the session selector", m.dialog.kind)
	}
	return m
}

// backupModelPrefsFile saves the real model.json (if any) and
// returns a restore function for the test's cleanup.
func backupModelPrefsFile(t *testing.T) func() {
	t.Helper()
	path := modelPrefsFile()
	orig, err := os.ReadFile(path)
	existed := err == nil
	return func() {
		if existed {
			_ = os.WriteFile(path, orig, 0o644)
		} else {
			_ = os.Remove(path)
		}
	}
}

// backupSessionStateFile does the same for state.json (session scope).
func backupSessionStateFile(t *testing.T) func() {
	t.Helper()
	path := sessionStateFile()
	orig, err := os.ReadFile(path)
	existed := err == nil
	return func() {
		if existed {
			_ = os.WriteFile(path, orig, 0o644)
		} else {
			_ = os.Remove(path)
		}
	}
}

// resetPrefs isolates the model from the ambient model.json: the
// favorite tests start from zero favorites.
func resetPrefs(m Model) Model {
	m.prefs = modelPrefs{raw: map[string]any{}}
	return m
}

// dialogRowWithStar returns the stripped rendered dialog row
// containing label, and whether it carries the "*" favorite marker.
func dialogRowWithStar(t *testing.T, m Model, label string) (string, bool) {
	t.Helper()
	for _, row := range m.dialogRenderRows() {
		plain := stripANSI(row)
		if strings.Contains(plain, label) {
			return plain, strings.Contains(plain, "*")
		}
	}
	t.Fatalf("no dialog row with %q", label)
	return "", false
}

// --- "@" file-mention popup (11) -----------------------------------------

func TestMentionPopupListsFilesInOcdOrder(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@")
	if !m.mentionActive() {
		t.Fatal("mention popup must be active after typing @")
	}
	got := m.mentionItems()
	// Breadth-first walk order (ocd's file_find): root entries in
	// ReadDir order, then each directory's children.
	want := []string{"README.md", "docs//", "main.go", "src//", "docs/guide.md", "src/app.go"}
	if len(got) != len(want) {
		t.Fatalf("mentionItems = %v, want %v", displays(got), want)
	}
	for i, w := range want {
		if got[i].display != w {
			t.Errorf("mentionItems[%d] = %q, want %q", i, got[i].display, w)
		}
	}
	// The rendered popup shows the same rows, in the same order.
	view := stripANSI(render120x32(t, m))
	for _, w := range want {
		if !strings.Contains(view, w) {
			t.Errorf("mention popup view missing %q", w)
		}
	}
}

func displays(items []mentionItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.display
	}
	return out
}

func TestMentionPopupDirsFirst(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "README.md"), "# readme\n")
	writeTestFile(t, filepath.Join(dir, "data", "inner.txt"), "inner\n")
	writeTestFile(t, filepath.Join(dir, "data.txt"), "data\n")
	writeTestFile(t, filepath.Join(dir, "zebra.go"), "package main\n")
	m := mentionModel(t, dir)
	m = typeText(t, m, "@dat")
	got := m.mentionItems()
	if len(got) != 3 {
		t.Fatalf("mentionItems(@dat) = %v, want [data// data.txt data/inner.txt]", displays(got))
	}
	// The directory sorts first even though the file matches in a
	// better tier (basename substring beats path substring).
	if !got[0].dir || got[0].display != "data//" {
		t.Errorf("mentionItems[0] = %+v, want the data// directory first", got[0])
	}
	if got[1].value != "data.txt" || got[1].dir {
		t.Errorf("mentionItems[1] = %+v, want the data.txt file", got[1])
	}
	if got[2].value != "data/inner.txt" {
		t.Errorf("mentionItems[2] = %+v, want data/inner.txt", got[2])
	}
}

func TestMentionPopupEmptyQueryListsFiles(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@")
	got := m.mentionItems()
	if len(got) != 6 {
		t.Fatalf("mentionItems(@) = %v, want all 6 files", displays(got))
	}
	view := stripANSI(render120x32(t, m))
	viewHas(t, view, "README.md", "docs//", "main.go", "src//")
}

func TestMentionPopupNoMatchRow(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@zzzqqq")
	if len(m.mentionItems()) != 0 {
		t.Fatalf("mentionItems(@zzzqqq) = %v, want none", displays(m.mentionItems()))
	}
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "No matching files, agents, or references") {
		t.Error("mention popup must show the no-match row")
	}
}

func TestMentionPopupRespectsGitignoreAndGitDir(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeTestFile(t, filepath.Join(dir, ".gitignore"), "ignored.log\n")
	writeTestFile(t, filepath.Join(dir, "ignored.log"), "noise\n")
	writeTestFile(t, filepath.Join(dir, "keep.txt"), "keep\n")
	m := mentionModel(t, dir)
	m = typeText(t, m, "@")
	got := m.mentionItems()
	for _, it := range got {
		if it.value == ".git" || strings.HasPrefix(it.value, ".git/") {
			t.Errorf("mention list must exclude .git, got %q", it.value)
		}
		if it.value == "ignored.log" {
			t.Errorf("mention list must respect .gitignore, got %q", it.value)
		}
	}
	found := false
	for _, it := range got {
		if it.value == "keep.txt" {
			found = true
		}
	}
	if !found {
		t.Errorf("mention list = %v, want keep.txt in it", displays(got))
	}
	// The same holds through the popup: typing "@" never shows
	// the ignored entries.
	m = typeText(t, m, "@")
	view := stripANSI(render120x32(t, m))
	if strings.Contains(view, "ignored.log") || strings.Contains(view, ".git/HEAD") {
		t.Error("mention popup view must not show ignored or .git entries")
	}
}

func TestMentionPopupEnterInserts(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@read")
	if len(m.mentionItems()) != 1 || m.mentionItems()[0].value != "README.md" {
		t.Fatalf("mentionItems(@read) = %v, want [README.md]", displays(m.mentionItems()))
	}
	m = press(t, m, tea.KeyEnter)
	if got := m.textarea.Value(); got != "@README.md" {
		t.Errorf("textarea after Enter = %q, want %q", got, "@README.md")
	}
	if m.mentionActive() {
		t.Error("mention popup must close after Enter inserts")
	}
}

func TestMentionPopupEscDismissesAndTypingReopens(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@read")
	if !m.mentionActive() {
		t.Fatal("mention popup must be active after typing @read")
	}
	m = press(t, m, tea.KeyEsc)
	if m.mentionActive() {
		t.Error("Esc must dismiss the mention popup")
	}
	if got := m.textarea.Value(); got != "@read" {
		t.Errorf("textarea after Esc = %q, want the text kept", got)
	}
	// Typing more reopens it for the new text (ocd dismissed_text).
	m = typeText(t, m, "m")
	if !m.mentionActive() {
		t.Error("typing after an Esc dismissal must reopen the mention popup")
	}
	if got := m.textarea.Value(); got != "@readm" {
		t.Errorf("textarea = %q, want %q", got, "@readm")
	}
}

func TestMentionPopupTabDescendsIntoDirectory(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@src")
	items := m.mentionItems()
	if len(items) == 0 || !items[0].dir || items[0].display != "src//" {
		t.Fatalf("mentionItems(@src) = %v, want src// first", displays(items))
	}
	m = press(t, m, tea.KeyTab)
	// Tab on a directory inserts "@src//" and KEEPS the popup
	// open on the new query (ocd re-runs file_find on it, which
	// matches nothing, so the no-match row shows).
	if got := m.textarea.Value(); got != "@src//" {
		t.Errorf("textarea after Tab = %q, want %q", got, "@src//")
	}
	if !m.mentionActive() {
		t.Error("Tab into a directory must keep the mention popup open")
	}
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "No matching files, agents, or references") {
		t.Error("descended popup must show the no-match row for \"src//\"")
	}
}

func TestMentionPopupArrowsMoveSelection(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@")
	if m.mentionSel != 0 {
		t.Fatalf("mentionSel = %d, want 0 initially", m.mentionSel)
	}
	m = press(t, m, tea.KeyDown)
	if m.mentionSel != 1 {
		t.Errorf("mentionSel = %d after Down, want 1", m.mentionSel)
	}
	m = press(t, m, tea.KeyDown)
	if m.mentionSel != 2 {
		t.Errorf("mentionSel = %d after Down Down, want 2", m.mentionSel)
	}
	m = press(t, m, tea.KeyUp)
	if m.mentionSel != 1 {
		t.Errorf("mentionSel = %d after Up, want 1", m.mentionSel)
	}
	// Up from the first row wraps to the last.
	m = press(t, m, tea.KeyUp)
	m = press(t, m, tea.KeyUp)
	if m.mentionSel != len(m.mentionItems())-1 {
		t.Errorf("mentionSel = %d after wrapping Up, want %d (last)", m.mentionSel, len(m.mentionItems())-1)
	}
}

func TestMentionPopupClickInserts(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@read")
	items := m.mentionItems()
	if len(items) != 1 {
		t.Fatalf("mentionItems(@read) = %v, want 1 row", displays(items))
	}
	top := m.composerTopY() - len(mentionPopupRows(m.promptWidth(), items, m.mentionSel))
	m = click(t, m, m.promptX()+5, top)
	if got := m.textarea.Value(); got != "@README.md" {
		t.Errorf("textarea after clicking the row = %q, want %q", got, "@README.md")
	}
	if m.mentionActive() {
		t.Error("mention popup must close after a click inserts")
	}
}

func TestMentionPopupSlashWinsOverMention(t *testing.T) {
	m := mentionModel(t, mentionDir(t))
	// "/" opens the slash popup; typing "@" into it must NOT open
	// the "@" popup (ocd: "/" wins when both triggers could apply
	// — the "@" is not preceded by whitespace, and the slash popup
	// stays in charge).
	m = typeText(t, m, "/")
	if !m.slashActive() {
		t.Fatal("slash popup must be active after typing /")
	}
	m = typeText(t, m, "@")
	if got := m.textarea.Value(); got != "/@" {
		t.Fatalf("textarea = %q, want %q", got, "/@")
	}
	if !m.slashActive() {
		t.Error("slash popup must stay active after typing @ into it")
	}
	if m.mentionActive() {
		t.Error("the mention popup must not open while the slash popup is active")
	}
	view := stripANSI(render120x32(t, m))
	if strings.Contains(view, "No matching files, agents, or references") {
		t.Error("view must not show the mention no-match row while the slash popup wins")
	}
}

// --- ghost text / placeholder (8) ------------------------------------------

func TestGhostFromHistory(t *testing.T) {
	// The ghost completes with the most recent earlier user
	// message starting with the input, case-insensitively.
	m := sessionModel(t)
	// A newer user message with the same prefix wins over the
	// older one ("Explain this repo in one paragraph").
	m.sessions[0].messages = append(m.sessions[0].messages,
		Message{Role: "user", Body: "Explain the tests too"})
	m = typeText(t, m, "explain")
	if got := m.ghostSuggestion(); got != " the tests too" {
		t.Errorf("ghostSuggestion = %q, want the remainder of the most recent matching message", got)
	}
	// Lowercase input matches the capitalised message too.
	m = sessionModel(t)
	m = typeText(t, m, "explain")
	if got := m.ghostSuggestion(); got != " this repo in one paragraph" {
		t.Errorf("ghostSuggestion = %q, want the Explain remainder", got)
	}
}

func TestGhostAcceptRight(t *testing.T) {
	m := sessionModel(t)
	m = typeText(t, m, "Explain")
	if m.ghostSuggestion() == "" {
		t.Fatal("ghost must be present before accepting it")
	}
	m = press(t, m, tea.KeyRight)
	if got := m.textarea.Value(); got != "Explain this repo in one paragraph" {
		t.Errorf("textarea after → = %q, want the completed message", got)
	}
}

func TestGhostTabAccepts(t *testing.T) {
	m := sessionModel(t)
	m = typeText(t, m, "Explain")
	if m.ghostSuggestion() == "" {
		t.Fatal("ghost must be present for this test")
	}
	// Tab accepts the ghost: it is the inline suggestion, and
	// Tab is the standard inline-accept key (ocd: Tab only
	// completes a suggestion; with no suggestion it does nothing).
	m = press(t, m, tea.KeyTab)
	if got := m.textarea.Value(); got != "Explain this repo in one paragraph" {
		t.Errorf("textarea after Tab = %q, want the completed message", got)
	}
	if m.cur().mode != "build" {
		t.Errorf("mode = %q after Tab, want build (Tab must not cycle the agent)", m.cur().mode)
	}
}

func TestGhostHiddenWithPopups(t *testing.T) {
	// Control: with no popup the ghost is there.
	m := sessionModel(t)
	m = typeText(t, m, "Explain")
	if m.ghostSuggestion() == "" {
		t.Fatal("ghost must be present with no popup open")
	}
	// With the "/" popup open there is no ghost.
	m = sessionModel(t)
	m = typeText(t, m, "/")
	if got := m.ghostSuggestion(); got != "" {
		t.Errorf("ghost with the slash popup open = %q, want none", got)
	}
	// With the "@" popup open there is no ghost.
	m = mentionModel(t, mentionDir(t))
	m = typeText(t, m, "@")
	if got := m.ghostSuggestion(); got != "" {
		t.Errorf("ghost with the mention popup open = %q, want none", got)
	}
	// With a dialog open there is no ghost either.
	m = sessionModel(t)
	m = typeText(t, m, "Explain")
	m = press(t, m, tea.KeyCtrlP)
	if m.dialog.kind != dialogPalette {
		t.Fatalf("dialog = %v, want the palette", m.dialog.kind)
	}
	if got := m.ghostSuggestion(); got != "" {
		t.Errorf("ghost with a dialog open = %q, want none", got)
	}
}

func TestGhostOnlyAtCursorEnd(t *testing.T) {
	m := sessionModel(t)
	m = typeText(t, m, "Explain")
	if m.ghostSuggestion() == "" {
		t.Fatal("ghost must be present at the end of the input")
	}
	// Move the cursor left: the ghost disappears (it would not
	// continue the text under the cursor).
	m = press(t, m, tea.KeyLeft)
	if got := m.ghostSuggestion(); got != "" {
		t.Errorf("ghost with the cursor mid-input = %q, want none", got)
	}
	// Back at the end (Right moves the cursor: there is no ghost
	// to accept while the cursor is not at the end) it returns.
	m = press(t, m, tea.KeyRight)
	if got := m.ghostSuggestion(); got != " this repo in one paragraph" {
		t.Errorf("ghost back at the end = %q, want the remainder", got)
	}
}

func TestGhostNoMatch(t *testing.T) {
	m := sessionModel(t)
	m = typeText(t, m, "Zzz no such message")
	if got := m.ghostSuggestion(); got != "" {
		t.Errorf("ghostSuggestion = %q, want none for unmatched input", got)
	}
	// A full message has no remainder to complete with.
	m = sessionModel(t)
	m = typeText(t, m, "Explain this repo in one paragraph")
	if got := m.ghostSuggestion(); got != "" {
		t.Errorf("ghostSuggestion = %q, want none for a complete message", got)
	}
}

func TestPlaceholderRotationTexts(t *testing.T) {
	// ocd's three placeholder texts, in order.
	want := []string{
		`Ask anything… "Fix a TODO in the codebase"`,
		`Ask anything… "What is the tech stack of this project?"`,
		`Ask anything… "Fix broken tests"`,
	}
	for i, w := range want {
		if got := placeholderText(i); got != w {
			t.Errorf("placeholderText(%d) = %q, want %q", i, got, w)
		}
	}
	// The home view shows one of them.
	m := New("/tmp/gopencode-work")
	view := render120x32(t, m)
	found := false
	for _, w := range want {
		if strings.Contains(view, w) {
			found = true
		}
	}
	if !found {
		t.Errorf("home view shows none of ocd's three placeholders: %q", stripANSI(view))
	}
}

func TestPlaceholderIsOneOfThreeAndRotates(t *testing.T) {
	m := New("/tmp/gopencode-work")
	seen := map[string]bool{}
	for i := 0; i < 12; i++ {
		m.rotatePlaceholder()
		seen[m.textarea.Placeholder] = true
	}
	for ph := range seen {
		ok := false
		for i := 0; i < 3; i++ {
			if ph == placeholderText(i) {
				ok = true
			}
		}
		if !ok {
			t.Errorf("placeholder %q is not one of ocd's three", ph)
		}
	}
	if len(seen) < 2 {
		t.Error("rotatePlaceholder never changed the placeholder in 12 tries")
	}
}

// --- cells (1) --------------------------------------------------------------

func TestCellsUnderlineRoundTrip(t *testing.T) {
	// An underlined run survives parse -> emit -> parse with its
	// text and its underline flag intact.
	styled := lipgloss.NewStyle().Underline(true).Foreground(lipgloss.Color("#FFFFFF")).Render("underlined")
	cells := parseLine(styled)
	if len(cells) != len([]rune("underlined")) {
		t.Fatalf("parseLine gave %d cells, want %d", len(cells), len([]rune("underlined")))
	}
	for i, c := range cells {
		if !c.underline {
			t.Fatalf("cell %d (%q) lost its underline", i, string(c.ch))
		}
	}
	out := renderCells(cells)
	if !strings.Contains(out, "underlined") {
		t.Errorf("renderCells lost the text: %q", out)
	}
	again := parseLine(out)
	if len(again) != len(cells) {
		t.Fatalf("round trip gave %d cells, want %d", len(again), len(cells))
	}
	for i, c := range again {
		if !c.underline {
			t.Fatalf("round-tripped cell %d (%q) lost its underline", i, string(c.ch))
		}
		if c.ch != cells[i].ch {
			t.Fatalf("round-tripped cell %d = %q, want %q", i, string(c.ch), string(cells[i].ch))
		}
	}
	// Plain cells stay non-underlined through the same round trip.
	plain := parseLine("plain")
	if plain[0].underline {
		t.Error("a plain cell must not be underlined")
	}
	if got := stripANSI(renderCells(plain)); got != "plain" {
		t.Errorf("plain round trip = %q, want %q", got, "plain")
	}
}

// --- /export (9) ------------------------------------------------------------

func TestExportInSlashPopup(t *testing.T) {
	// The "/" popup lists 49 commands, including /export
	// ("/modules" added in module phase 1).
	if got := len(slashCommands); got != 51 {
		t.Fatalf("slashCommands has %d entries, want 51", got)
	}
	found := false
	for _, c := range slashCommands {
		if c.name == "export" {
			found = true
		}
	}
	if !found {
		t.Fatal("slashCommands has no /export entry")
	}
	m := sessionModel(t)
	m = typeText(t, m, "/exp")
	view := render120x32(t, m)
	viewHas(t, view, "/export", "Export session transcript")
	if strings.Contains(view, "/agents") {
		t.Error("filtered popup must not show /agents for \"/exp\"")
	}
}

func TestExportToggleJson(t *testing.T) {
	m := openExportDialog(t, sessionModel(t))
	// Defaults: markdown, project, thinking + tools included.
	if m.exportOpts.json {
		t.Fatal("export must default to markdown, not json")
	}
	if defs := m.exportOpts.defs(); len(defs) != 4 {
		t.Fatalf("markdown defs = %d rows, want 4 (format, location, thinking, tools)", len(defs))
	}
	// → on Format (sel 0) switches to json: Sanitize replaces
	// Thinking + Tools.
	m = press(t, m, tea.KeyRight)
	if !m.exportOpts.json {
		t.Error("→ on Format must switch the export to json")
	}
	defs := m.exportOpts.defs()
	if len(defs) != 3 || defs[2].key != "sanitize" {
		t.Errorf("json defs = %v, want [format location sanitize]", defs)
	}
	view := render120x32(t, m)
	viewHas(t, view, "Sanitize")
	if strings.Contains(view, "Thinking") {
		t.Error("json export must not show the Thinking row")
	}
	// ← switches back to markdown.
	m = press(t, m, tea.KeyLeft)
	if m.exportOpts.json {
		t.Error("← on Format must switch the export back to markdown")
	}
}

func TestExportSaveToFile(t *testing.T) {
	dir := t.TempDir()
	m := openExportDialog(t, sessionModel(t))
	m.exportDirOverride = dir
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogExportResult {
		t.Fatalf("dialog = %v after Enter, want the export result dialog", m.dialog.kind)
	}
	if m.exportPath == "" {
		t.Fatal("exportPath is empty after saving")
	}
	base := filepath.Base(m.exportPath)
	if !strings.HasPrefix(base, "session-") || !strings.HasSuffix(base, ".md") {
		t.Errorf("exportPath = %q, want session-<uuid>.md", m.exportPath)
	}
	data, err := os.ReadFile(m.exportPath)
	if err != nil {
		t.Fatalf("exported file unreadable: %v", err)
	}
	content := string(data)
	for _, want := range []string{
		"# New session",
		"## User",
		"Explain this repo in one paragraph",
		"## Assistant",
		"## Tool: grep",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("exported markdown missing %q in:\n%s", want, content)
		}
	}
	view := render120x32(t, m)
	viewHas(t, view, "Session exported", "Saved to")
}

func TestExportSaveJson(t *testing.T) {
	dir := t.TempDir()
	m := openExportDialog(t, sessionModel(t))
	m.exportDirOverride = dir
	m = press(t, m, tea.KeyRight) // Format -> json
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogExportResult {
		t.Fatalf("dialog = %v after Enter, want the export result dialog", m.dialog.kind)
	}
	if !strings.HasSuffix(m.exportPath, ".json") {
		t.Errorf("exportPath = %q, want a .json file", m.exportPath)
	}
	data, err := os.ReadFile(m.exportPath)
	if err != nil {
		t.Fatalf("exported file unreadable: %v", err)
	}
	var doc struct {
		Session struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"session"`
		Messages []struct {
			Role string `json:"role"`
			Body string `json:"body"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("exported JSON is invalid: %v\n%s", err, data)
	}
	if doc.Session.Title != "New session" {
		t.Errorf("json session title = %q, want %q", doc.Session.Title, "New session")
	}
	if len(doc.Messages) == 0 {
		t.Fatal("json export has no messages")
	}
	roles := map[string]bool{}
	for _, msg := range doc.Messages {
		roles[msg.Role] = true
	}
	for _, want := range []string{"user", "assistant", "tool"} {
		if !roles[want] {
			t.Errorf("json export has no %q message", want)
		}
	}
}

func TestExportToolsExcluded(t *testing.T) {
	dir := t.TempDir()
	m := openExportDialog(t, sessionModel(t))
	m.exportDirOverride = dir
	// Down to Tools (Format 0, Location 1, Thinking 2, Tools 3)
	// and toggle it off.
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown)
	if m.dialog.sel != 3 {
		t.Fatalf("dialog.sel = %d, want 3 (Tools)", m.dialog.sel)
	}
	m = press(t, m, tea.KeyRight)
	if m.exportOpts.tools {
		t.Fatal("Tools must be off after toggling it")
	}
	m = press(t, m, tea.KeyEnter)
	data, err := os.ReadFile(m.exportPath)
	if err != nil {
		t.Fatalf("exported file unreadable: %v", err)
	}
	content := string(data)
	if strings.Contains(content, "## Tool:") {
		t.Errorf("export with Tools off must not contain tool sections:\n%s", content)
	}
	if !strings.Contains(content, "## User") || !strings.Contains(content, "## Assistant") {
		t.Errorf("export with Tools off must keep user/assistant sections:\n%s", content)
	}
}

func TestExportLocationTemp(t *testing.T) {
	m := openExportDialog(t, sessionModel(t))
	// Down to Location (sel 1) and toggle it to temp.
	m = press(t, m, tea.KeyDown)
	if m.dialog.sel != 1 {
		t.Fatalf("dialog.sel = %d, want 1 (Location)", m.dialog.sel)
	}
	m = press(t, m, tea.KeyRight)
	if !m.exportOpts.temp {
		t.Fatal("Location must be temp after toggling it")
	}
	if got := m.exportDir(); got != os.TempDir() {
		t.Errorf("exportDir = %q, want the temp dir %q", got, os.TempDir())
	}
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogExportResult {
		t.Fatalf("dialog = %v after Enter, want the result dialog", m.dialog.kind)
	}
	if got := filepath.Dir(m.exportPath); got != os.TempDir() {
		t.Errorf("exportPath dir = %q, want the temp dir %q", got, os.TempDir())
	}
	t.Cleanup(func() { _ = os.Remove(m.exportPath) })
}

func TestExportCopyOptions(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	withClipboardBuffer(t)
	m := openExportDialog(t, sessionModel(t))
	// c copies the export to the clipboard (OSC52) and closes
	// the dialog with a "Copied to clipboard" line.
	m = typeText(t, m, "c")
	if m.dialog.kind != dialogNone {
		t.Errorf("dialog = %v after c, want it closed", m.dialog.kind)
	}
	msgs := m.cur().messages
	if len(msgs) == 0 || msgs[len(msgs)-1].Body != "Copied to clipboard" {
		t.Errorf("last message = %v, want \"Copied to clipboard\"", msgs)
	}
	if m.exportPath != "" {
		t.Errorf("exportPath = %q after copy, want no file written", m.exportPath)
	}
}

func TestExportMouse(t *testing.T) {
	withTerminal(t, "xterm-256color", "", "")
	withClipboardBuffer(t)
	dir := t.TempDir()
	m := openExportDialog(t, sessionModel(t))
	m.exportDirOverride = dir
	rows, _ := m.exportRenderRowsWithMap()
	footerY := dialogTop + len(rows) - 2
	dx := dialogXFor(120, dialogExport)
	// Click "copy" (rel x 28-35): the dialog closes with the
	// copied message, no file is written.
	m = click(t, m, dx+31, footerY)
	if m.dialog.kind != dialogNone {
		t.Errorf("dialog = %v after clicking copy, want it closed", m.dialog.kind)
	}
	msgs := m.cur().messages
	if len(msgs) == 0 || msgs[len(msgs)-1].Body != "Copied to clipboard" {
		t.Errorf("last message = %v, want \"Copied to clipboard\"", msgs)
	}
	// Reopen and click "save to file" (rel x 36-56): the file is
	// written and the result dialog opens.
	m = openExportDialog(t, m)
	m.exportDirOverride = dir
	rows, _ = m.exportRenderRowsWithMap()
	footerY = dialogTop + len(rows) - 2
	m = click(t, m, dx+45, footerY)
	if m.dialog.kind != dialogExportResult {
		t.Fatalf("dialog = %v after clicking save to file, want the result dialog", m.dialog.kind)
	}
	if _, err := os.Stat(m.exportPath); err != nil {
		t.Errorf("exported file %q missing after mouse save: %v", m.exportPath, err)
	}
}

func TestExportResultWrap(t *testing.T) {
	// ocd's wrap: the path breaks after a hyphen when the next
	// chunk would overflow the 54-cell line (the "session-…"
	// path breaks after "4ac0-").
	path := "/tmp/gopencode-test/session-1b9a580a-a70f-4ac0-abec-1234567890abcdef.md"
	runs := []textRun{
		{text: "Saved to ", fg: "#FFFFFF"},
		{text: path, fg: "#808080", underline: true},
	}
	lines := wrapRuns(runs, 54)
	if len(lines) < 2 {
		t.Fatalf("wrapRuns gave %d lines, want the path split over 2+", len(lines))
	}
	var joined strings.Builder
	brokeAfterHyphen := false
	for _, line := range lines {
		var sb strings.Builder
		for _, r := range line {
			sb.WriteString(r.text)
		}
		text := sb.String()
		joined.WriteString(text)
		if w := len([]rune(text)); w > 54 {
			t.Errorf("wrapped line is %d cells wide, want <= 54: %q", w, text)
		}
		if strings.HasSuffix(text, "-") {
			brokeAfterHyphen = true
		}
	}
	if joined.String() != "Saved to "+path {
		t.Errorf("wrapped text = %q, want %q", joined.String(), "Saved to "+path)
	}
	if !brokeAfterHyphen {
		t.Error("no wrapped line ends with a hyphen: the path must break after one")
	}
	// The same wrap in the result dialog itself.
	m := sessionModel(t)
	m.exportPath = path
	m.dialog = Dialog{kind: dialogExportResult, sel: 0}
	rows := m.exportResultRenderRows()
	view := stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(view, "Session exported") {
		t.Error("result dialog must say \"Session exported\"")
	}
	hyphenBreak := false
	for _, row := range strings.Split(view, "\n") {
		if strings.HasSuffix(strings.TrimRight(row, " "), "-") {
			hyphenBreak = true
		}
	}
	if !hyphenBreak {
		t.Error("result dialog must split the long path after a hyphen")
	}
}

// --- models / sessions (7) --------------------------------------------------

func TestModelsFavoriteToggle(t *testing.T) {
	restore := backupModelPrefsFile(t)
	defer restore()
	m := resetPrefs(sessionModel(t))
	m.providers = []customProvider{tenModelProvider()}
	m = openModelsDialog(t, m)
	if m.dialog.sel != 0 {
		t.Fatalf("dialog.sel = %d, want 0 (alpha)", m.dialog.sel)
	}
	// ctrl+f favorites alpha: the "*" marker appears and
	// the footer flips to "unfavorite", the list stays visible.
	m = press(t, m, tea.KeyCtrlF)
	if !m.prefs.isFavorite(modelKey{Provider: "acme", Model: "alpha"}) {
		t.Error("alpha must be a favorite after ctrl+f")
	}
	rows := m.dialogRows()
	if len(rows) == 0 || !rows[0].fav {
		t.Errorf("dialogRows()[0].fav = %v, want the * marker on alpha", rows)
	}
	if _, star := dialogRowWithStar(t, m, "alpha"); !star {
		t.Error("the alpha row must render the \"*\" marker after ctrl+f")
	}
	view := render120x32(t, m)
	viewHas(t, view, "Search models", "alpha", "unfavorite")
	// ctrl+f again unfavorites it: the marker goes away and the
	// footer flips back to "favorite".
	m = press(t, m, tea.KeyCtrlF)
	if m.prefs.isFavorite(modelKey{Provider: "acme", Model: "alpha"}) {
		t.Error("alpha must not be a favorite after a second ctrl+f")
	}
	if _, star := dialogRowWithStar(t, m, "alpha"); star {
		t.Error("the alpha row must lose the \"*\" marker after a second ctrl+f")
	}
	view = render120x32(t, m)
	if !strings.Contains(stripANSI(view), "favorite") || strings.Contains(stripANSI(view), "unfavorite") {
		t.Errorf("footer after unfavoriting must read \"favorite\": %q", stripANSI(view))
	}
}

func TestModelsFavoritePersistsAndSorts(t *testing.T) {
	restore := backupModelPrefsFile(t)
	defer restore()
	m := resetPrefs(sessionModel(t))
	m.providers = []customProvider{tenModelProvider()}
	m = openModelsDialog(t, m)
	// Favorite alpha (row 0), then the last model in the
	// provider order (juliet, row 9).
	m = press(t, m, tea.KeyCtrlF)
	for i := 0; i < 9; i++ {
		m = press(t, m, tea.KeyDown)
	}
	rows := m.dialogRows()
	if rows[m.dialog.sel].label != "juliet" {
		t.Fatalf("selected = %q, want %q", rows[m.dialog.sel].label, "juliet")
	}
	m = press(t, m, tea.KeyCtrlF)
	// The choices persist in model.json.
	saved := loadModelPrefs()
	if !saved.isFavorite(modelKey{Provider: "acme", Model: "alpha"}) || !saved.isFavorite(modelKey{Provider: "acme", Model: "juliet"}) {
		t.Errorf("saved favorites = %v, want both models in model.json", saved.Favorite)
	}
	// Reopening the dialog sorts favorites first (most recently
	// favorited first), ahead of every non-favorite — and the
	// favorited models do not appear a second time in the
	// provider section.
	m = press(t, m, tea.KeyEsc)
	m = openModelsDialog(t, m)
	rows = m.dialogRows()
	if len(rows) != 10 {
		t.Fatalf("dialogRows = %d rows, want 10 (2 favorites + 8 others)", len(rows))
	}
	if rows[0].label != "juliet" || rows[1].label != "alpha" {
		t.Errorf("first rows = %q, %q, want the two favorites first", rows[0].label, rows[1].label)
	}
	if !rows[0].fav || !rows[1].fav || rows[2].fav {
		t.Errorf("fav flags = %v %v %v, want true true false", rows[0].fav, rows[1].fav, rows[2].fav)
	}
	for _, label := range []string{"juliet", "alpha"} {
		n := 0
		for _, r := range rows {
			if r.label == label {
				n++
			}
		}
		if n != 1 {
			t.Errorf("model %q appears %d times, want 1 (no duplicate in the provider section)", label, n)
		}
	}
}

func TestModelsCtrlAOpensAuth(t *testing.T) {
	m := openModelsDialog(t, sessionModel(t))
	// ctrl+a in the models dialog opens the provider list
	// ("Connect an integration"), like ocd's model.dialog.provider.
	m = press(t, m, tea.KeyCtrlA)
	if m.dialog.kind != dialogAuth {
		t.Fatalf("dialog = %v after ctrl+a, want the auth dialog", m.dialog.kind)
	}
	view := render120x32(t, m)
	// Only the sections with a real auth flow: Custom and
	// Modules (CommandCode) — the dead Popular / Services
	// rows are gone by user order.
	viewHas(t, view, "Connect an integration", "Custom", "Modules", "Command Code")
}

func TestSessionScopeToggle(t *testing.T) {
	restore := backupSessionStateFile(t)
	defer restore()
	m := openSessionsDialog(t, twoSessions(t))
	initial := m.sessAll
	// The footer names the other scope ("all projects" while
	// showing this directory's sessions).
	d := m.currentDialog()
	if d == nil || len(d.footer.left) == 0 {
		t.Fatal("session dialog has no footer")
	}
	wantHint := "all projects"
	if initial {
		wantHint = "current directory"
	}
	if d.footer.left[0].text != wantHint {
		t.Errorf("scope hint = %q, want %q", d.footer.left[0].text, wantHint)
	}
	m = press(t, m, tea.KeyCtrlA)
	if m.sessAll == initial {
		t.Error("ctrl+a must toggle the session scope")
	}
	d = m.currentDialog()
	if d.title != "Search sessions" {
		t.Errorf("title = %q after toggling to all projects, want %q", d.title, "Search sessions")
	}
	if d.footer.left[0].text != "current directory" {
		t.Errorf("scope hint = %q, want %q", d.footer.left[0].text, "current directory")
	}
	// The choice persists in state.json.
	if got := loadSessionScope(); got != m.sessAll {
		t.Errorf("saved scope = %v, want %v", got, m.sessAll)
	}
	// Toggling back restores the first scope and title.
	m = press(t, m, tea.KeyCtrlA)
	if m.sessAll != initial {
		t.Error("second ctrl+a must restore the initial scope")
	}
	if !strings.HasPrefix(m.currentDialog().title, "Search sessions in ") {
		t.Errorf("title = %q after toggling back, want \"Search sessions in <project>\"", m.currentDialog().title)
	}
}

func TestSessionDeleteArmed(t *testing.T) {
	m := openSessionsDialog(t, twoSessions(t))
	otherID := m.sessions[0].id // the non-active session survives
	// First ctrl+d arms the selected session: its row shows the
	// confirm prompt in the destructive style.
	m = press(t, m, tea.KeyCtrlD)
	if m.deleteArmed == "" {
		t.Fatal("first ctrl+d must arm the delete")
	}
	rows := m.dialogRows()
	if rows[m.dialog.sel].label != "Press ctrl+d again to confirm" {
		t.Errorf("armed row = %q, want the confirm prompt", rows[m.dialog.sel].label)
	}
	if !rows[m.dialog.sel].danger {
		t.Error("the armed row must be in the destructive style")
	}
	// Second ctrl+d on the same row deletes it; the list stays open.
	m = press(t, m, tea.KeyCtrlD)
	if len(m.sessions) != 1 {
		t.Fatalf("sessions = %d after confirming, want 1", len(m.sessions))
	}
	if m.sessions[0].id != otherID {
		t.Errorf("remaining session = %q, want %q (the other one)", m.sessions[0].id, otherID)
	}
	if m.dialog.kind != dialogSessions {
		t.Errorf("dialog = %v after delete, want the session list still open", m.dialog.kind)
	}
	if m.deleteArmed != "" {
		t.Error("deleteArmed must clear after the delete")
	}
}

func TestSessionRename(t *testing.T) {
	m := openSessionsDialog(t, twoSessions(t))
	target := m.sessions[1].id // row 0 is the active (most recent) session
	// ctrl+r opens the rename prompt for the selected session.
	m = press(t, m, tea.KeyCtrlR)
	if m.dialog.kind != dialogRename {
		t.Fatalf("dialog = %v after ctrl+r, want the rename prompt", m.dialog.kind)
	}
	if m.renameTarget != target {
		t.Errorf("renameTarget = %q, want %q", m.renameTarget, target)
	}
	// Clear the old title, type the new one, Enter applies it.
	old := m.renameValue
	for range []rune(old) {
		m = press(t, m, tea.KeyBackspace)
	}
	if m.renameValue != "" {
		t.Fatalf("renameValue = %q after clearing, want empty", m.renameValue)
	}
	m = typeText(t, m, "Renamed session")
	m = press(t, m, tea.KeyEnter)
	var renamed *Session
	for i := range m.sessions {
		if m.sessions[i].id == target {
			renamed = &m.sessions[i]
		}
	}
	if renamed == nil {
		t.Fatal("renamed session is gone")
	}
	if renamed.title != "Renamed session" || !renamed.customTitle {
		t.Errorf("renamed session = %+v, want title %q with customTitle", *renamed, "Renamed session")
	}
	// Back in the session list, the row shows the new title.
	if m.dialog.kind != dialogSessions {
		t.Fatalf("dialog = %v after rename, want back in the session list", m.dialog.kind)
	}
	found := false
	for _, r := range m.dialogRows() {
		if r.label == "Renamed session" {
			found = true
		}
	}
	if !found {
		t.Errorf("session list rows = %v, want the renamed title", m.dialogRows())
	}
}

func TestSessionRenameEscCancels(t *testing.T) {
	m := openSessionsDialog(t, twoSessions(t))
	target := m.sessions[1].id
	m = press(t, m, tea.KeyCtrlR)
	if m.dialog.kind != dialogRename {
		t.Fatalf("dialog = %v after ctrl+r, want the rename prompt", m.dialog.kind)
	}
	m = typeText(t, m, " (changed)")
	m = press(t, m, tea.KeyEsc)
	// Esc cancels: back in the session list, title untouched.
	if m.dialog.kind != dialogSessions {
		t.Fatalf("dialog = %v after Esc, want back in the session list", m.dialog.kind)
	}
	for i := range m.sessions {
		if m.sessions[i].id == target {
			if m.sessions[i].title != "New session" || m.sessions[i].customTitle {
				t.Errorf("session title = %q (custom=%v) after Esc, want it unchanged", m.sessions[i].title, m.sessions[i].customTitle)
			}
		}
	}
	if m.renameValue != "" {
		t.Errorf("renameValue = %q after Esc, want it cleared", m.renameValue)
	}
}

// --- lone Ctrl on Windows (4) ----------------------------------------------

func TestDialogFilterIgnoresCtrlAlone(t *testing.T) {
	m := sessionModel(t)
	m.providers = []customProvider{tenModelProvider()}
	m = openModelsDialog(t, m)
	// A lone Ctrl key arrives as KeyRunes ['\x00'] on Windows
	// (Bubble Tea's coninput reader): it must not change the
	// filter or empty the list.
	m = sendRunes(t, m, 0)
	if m.dialog.filter != "" {
		t.Errorf("filter = %q after a lone Ctrl, want empty", m.dialog.filter)
	}
	if got := len(m.dialogRows()); got != 10 {
		t.Errorf("dialog rows = %d after a lone Ctrl, want 10 (list intact)", got)
	}
	// Neither do other lone control keys (Ctrl-A's 0x01, DEL).
	m = sendRunes(t, m, 0x01)
	m = sendRunes(t, m, 0x7f)
	if m.dialog.filter != "" || len(m.dialogRows()) != 10 {
		t.Errorf("filter = %q rows = %d after control runes, want \"\" and 10", m.dialog.filter, len(m.dialogRows()))
	}
	// Typing a real letter afterwards still filters normally.
	m = typeText(t, m, "b")
	if m.dialog.filter != "b" {
		t.Errorf("filter = %q after typing b, want %q", m.dialog.filter, "b")
	}
	if got := len(m.dialogRows()); got == 0 || got == 10 {
		t.Errorf("dialog rows = %d after filtering by b, want a non-empty subset", got)
	}
}

func TestDialogFilterIgnoresControlRunes(t *testing.T) {
	m := sessionModel(t)
	m.providers = []customProvider{tenModelProvider()}
	m = openModelsDialog(t, m)
	// A mixed message (NUL + a printable rune) keeps only the
	// printable rune: the filter becomes "b", never "\x00b".
	m = sendRunes(t, m, 0, 'b')
	if m.dialog.filter != "b" {
		t.Errorf("filter = %q after NUL+b, want %q", m.dialog.filter, "b")
	}
	// A control-only message never reaches the filter at all.
	m2 := sessionModel(t)
	m2.providers = []customProvider{tenModelProvider()}
	m = openModelsDialog(t, m2)
	m = sendRunes(t, m, 0, 0x01, 0x7f)
	if m.dialog.filter != "" {
		t.Errorf("filter = %q after control-only runes, want empty", m.dialog.filter)
	}
	if got := len(m.dialogRows()); got != 10 {
		t.Errorf("dialog rows = %d after control-only runes, want 10", got)
	}
}

func TestModelsFavoriteAfterCtrlAlone(t *testing.T) {
	restore := backupModelPrefsFile(t)
	defer restore()
	m := resetPrefs(sessionModel(t))
	m.providers = []customProvider{tenModelProvider()}
	m = openModelsDialog(t, m)
	// Ctrl alone, then ctrl+f (on Windows the chord arrives as
	// two events: Ctrl down, then F): the favorite still lands
	// and the list stays visible.
	m = sendRunes(t, m, 0)
	m = press(t, m, tea.KeyCtrlF)
	if !m.prefs.isFavorite(modelKey{Provider: "acme", Model: "alpha"}) {
		t.Error("alpha must be a favorite after Ctrl alone + ctrl+f")
	}
	if got := len(m.dialogRows()); got != 10 {
		t.Errorf("dialog rows = %d after Ctrl alone + ctrl+f, want 10 (list intact)", got)
	}
	view := render120x32(t, m)
	viewHas(t, view, "Search models", "alpha", "unfavorite")
}

func TestTextareaIgnoresCtrlAlone(t *testing.T) {
	m := size120x32(t, New("/tmp/gopencode-work"))
	m = typeText(t, m, "hi")
	m = sendRunes(t, m, 0)
	if got := m.textarea.Value(); got != "hi" {
		t.Errorf("textarea = %q after a lone Ctrl, want %q", got, "hi")
	}
	m = sendRunes(t, m, 0, 0)
	if got := m.textarea.Value(); got != "hi" {
		t.Errorf("textarea = %q after two lone Ctrls, want %q", got, "hi")
	}
	// Real typing afterwards still lands.
	m = typeText(t, m, "!")
	if got := m.textarea.Value(); got != "hi!" {
		t.Errorf("textarea = %q after typing !, want %q", got, "hi!")
	}
}

// --- home tab strip (2) ------------------------------------------------------

func TestHomeTabStripTwoSessions(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	m.newSessionTab()
	m.resize()
	if !m.homeStripShown() {
		t.Fatal("homeStripShown must be true with 2 sessions")
	}
	view := stripANSI(render120x32(t, m))
	rows := strings.Split(view, "\n")
	if len(rows) != 32 {
		t.Fatalf("home view has %d lines, want 32", len(rows))
	}
	strip := rows[0]
	// Both tabs are on row 0, the selected one marked with the
	// " + " indicator (ocd's "+" new-session tab).
	if got := strings.Count(strip, "New session"); got != 2 {
		t.Errorf("tab strip %q has %d \"New session\" tabs, want 2", strip, got)
	}
	if got := strings.Count(strip, " + "); got != 1 {
		t.Errorf("tab strip %q has %d \" + \" indicators, want 1 (the selected tab)", strip, got)
	}
	// No trailing " + " new-tab button on home (the selected tab
	// IS the new-session affordance): the row ends with a tab —
	// with the tab's visible × close mark.
	if got := strings.TrimRight(strip, " "); !strings.HasSuffix(got, "×") {
		t.Errorf("tab strip %q must end with a tab's ×, not a trailing + button", strip)
	}
	if got := strings.Count(strip, "×"); got != 2 {
		t.Errorf("tab strip %q has %d × marks, want 2 (one per tab)", strip, got)
	}
}

func TestHomeComposerTop(t *testing.T) {
	// composerTopY must match the row the composer really sits
	// on (the placeholder row is composerTop+1), with 1 session
	// and with 2 sessions (the tab strip shifts the layout).
	for _, n := range []int{1, 2} {
		m := New("/tmp/gopencode-work")
		m = size120x32(t, m)
		for i := 1; i < n; i++ {
			m.newSessionTab()
		}
		m.resize()
		view := render120x32(t, m)
		row := rowWith(t, view, "Ask anything")
		if row != m.composerTopY()+1 {
			t.Errorf("with %d session(s): placeholder row = %d, composerTopY()+1 = %d",
				n, row, m.composerTopY()+1)
		}
		if row < 0 {
			t.Errorf("with %d session(s): no placeholder row in the home view", n)
		}
	}
}

// --- slash /mod filter (1) ----------------------------------------------------

func TestSlashModFiltersEight(t *testing.T) {
	// "/mod" filters to exactly the 9 model commands: ocd's 7
	// plus "/modules" (a name-prefix match, listed right after
	// "/models"), including /review (matched through its
	// description) and /keys (matched through "routing mode").
	got := slashFiltered("mod")
	want := []string{"models", "modules", "effort", "keys", "thinking", "variants", "automation", "btw", "review"}
	if len(got) != len(want) {
		t.Fatalf("slashFiltered(mod) = %v, want the 9 model commands", names(got))
	}
	for i, w := range want {
		if got[i].name != w {
			t.Errorf("slashFiltered(mod)[%d] = %q, want %q", i, got[i].name, w)
		}
	}
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/mod")
	view := render120x32(t, m)
	viewHas(t, view, "/models", "/effort", "/thinking", "/variants", "/automation", "/btw", "/review")
	if strings.Contains(view, "/agents") {
		t.Error("filtered popup must not show /agents for \"/mod\"")
	}
}

func names(cmds []slashCommand) []string {
	out := make([]string, len(cmds))
	for i, c := range cmds {
		out[i] = c.name
	}
	return out
}
