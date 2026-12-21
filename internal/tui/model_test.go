package tui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	lipgloss "charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"
)

// render120x32 renders the model at the reference size (120x32, the
// size of the ocd captures) and returns the plain view string.
func render120x32(t *testing.T, m Model) string {
	t.Helper()
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	mm, ok := updated.(Model)
	if !ok {
		t.Fatal("Update did not return a Model")
	}
	return mm.View()
}

func TestHomeScreen(t *testing.T) {
	// A fresh install has no provider configured (the compiled-in
	// CommandCode catalog has no key), so no model is selected
	// and the footer reads "No model" until /login.
	isolateConfigDir(t)
	t.Setenv("COMMANDCODE_API_KEY", "")
	m := New("/tmp/gopencode-work")
	if m.cur().model != "" {
		t.Errorf("clean-install startup model = %q, want none", m.cur().model)
	}
	view := render120x32(t, m)
	lines := strings.Split(view, "\n")
	if len(lines) != 32 {
		t.Fatalf("home view has %d lines, want 32", len(lines))
	}
	for _, want := range []string{
		"Ask anything…",
		"Build",
		"No model",
		"shift+tab",
		"ctrl+p",
		"dev",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("home view missing %q", want)
		}
	}
	if strings.Contains(view, "New session") {
		t.Error("home view must not show a tab strip")
	}
	if strings.Contains(view, "beam-contributor") || strings.Contains(view, "Command Code") {
		t.Error("clean-install home view must not preselect a CommandCode model")
	}
}

func TestSessionView(t *testing.T) {
	m := sessionModel(t)
	view := stripANSI(render120x32(t, m))
	for _, want := range []string{
		"New session",
		"Sample follow-up",
		"$ go test ./...",
		"(8 earlier lines)",
		"go1.23.0 windows/amd64",
		"Build",
		"claude-sonnet-4-5",
		"shift+tab",
		"ctrl+p",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("session view missing %q", want)
		}
	}
	// ocd's placeholder_text returns "" in a session: no placeholder.
	if strings.Contains(view, "Ask anything") {
		t.Error("session view must not show the home placeholder")
	}
	// Scroll to the top for the first messages: the user
	// message and the markdown answer (piece 9: the first
	// assistant message is a heading, a bold word, a list and a
	// Go code block now, so the tool rows sit below the first
	// screen).
	m.viewport.GotoTop()
	view = stripANSI(m.View())
	for _, want := range []string{
		"Explain this repo in one paragraph",
		"Summary",
		"pure-Go",
		"Fast static builds",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("session view top missing %q", want)
		}
	}
	// Scroll down to the tool rows.
	m, _ = toolRow(t, m, "grep", "repo")
	view = stripANSI(m.View())
	for _, want := range []string{"Grep", "(3 matches)"} {
		if !strings.Contains(view, want) {
			t.Errorf("session view tools missing %q", want)
		}
	}
	m, _ = toolRow(t, m, "read", "README.md")
	view = stripANSI(m.View())
	if !strings.Contains(view, "Read README.md") {
		t.Error("session view tools missing \"Read README.md\"")
	}
	m, _ = toolRow(t, m, "edit", "src/main.go")
	view = stripANSI(m.View())
	if !strings.Contains(view, "← Edit src/main.go") {
		t.Error("session view tools missing \"← Edit src/main.go\"")
	}
	// No 3-row title bar with "#" and token stats (that was the
	// old design; ocd shows a tab strip instead).
	if strings.Contains(view, "# Explain") {
		t.Error("session view must not show a \"# <title>\" title bar")
	}
	if strings.Contains(view, "12,480") {
		t.Error("session view must not show token stats")
	}
}

func TestRunningStrip(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m.sessions[0].running = true
	m.sessions[0].busySecs = 2
	view := render120x32(t, m)
	for _, want := range []string{
		"Waiting for",
		"esc",
		"interrupt",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("running view missing %q", want)
		}
	}
}

// typeText sends printable runes to the model, one key at a time,
// then flushes the burst the way the timer fires in the real
// program once typing stops.
func typeText(t *testing.T, m Model, s string) Model {
	t.Helper()
	for _, r := range s {
		var updated tea.Model
		if r == ' ' {
			// The real key parser sends a space as KeySpace,
			// not KeyRunes (bubbletea key.go).
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
		} else {
			updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		m = updated.(Model)
	}
	return flushBurst(t, m)
}

// press sends one special key to the model.
func press(t *testing.T, m Model, k tea.KeyType) Model {
	t.Helper()
	updated, _ := m.Update(tea.KeyMsg{Type: k})
	return updated.(Model)
}

// stripANSI removes SGR escape sequences so tests check the visible
// text (multi-colour rows split the text with colour changes).
var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

// viewHas checks that the rendered view contains all wanted strings.
func viewHas(t *testing.T, view string, wants ...string) {
	t.Helper()
	plain := stripANSI(view)
	for _, want := range wants {
		if !strings.Contains(plain, want) {
			t.Errorf("view missing %q", want)
		}
	}
}

func TestSlashPopup(t *testing.T) {
	isolateConfigDir(t)
	t.Setenv("COMMANDCODE_API_KEY", "")
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/")
	view := render120x32(t, m)
	// The popup shows the first 10 commands (ocd shows at most 10).
	// "/compact" sorts into the first 10 (agents, auth,
	// automation, btw, cd, clear, compact, connect, continue,
	// credits), pushing "/debug" out.
	viewHas(t, view, "/agents", "Switch agent", "/compact", "Compact context into a summary")
	if strings.Contains(view, "/models") {
		t.Error("popup must show only the first 10 commands, not /models")
	}
	if strings.Contains(view, "/debug") {
		t.Error("popup must show only the first 10 commands, not /debug")
	}
	if strings.Contains(view, "Unknown command") {
		t.Error("slash popup must not show an error")
	}
	// Filtered: "/mod" shows only the model commands (7 in ocd:
	// models, effort, thinking, variants, automation, btw, review)
	// plus "/modules".
	m = typeText(t, m, "mod")
	view = render120x32(t, m)
	viewHas(t, view, "/models", "/modules", "/effort", "/thinking", "/variants", "/automation", "/btw", "/review")
	if strings.Contains(view, "/agents") {
		t.Error("filtered popup must not show /agents for \"/mod\"")
	}
	// The full list is ocd's commands plus the gopencode-only
	// additions ("/compact", "/background", "/modules",
	// "/rewind", "/skill", ...): 50 entries.
	if got := len(slashCommands); got != 50 {
		t.Errorf("slashCommands has %d entries, want 50", got)
	}
	// Enter accepts the highlighted command: the models dialog opens.
	// With no provider configured it is empty and asks for
	// /login: no CommandCode catalog, no fake models.
	m = press(t, m, tea.KeyEnter)
	view = render120x32(t, m)
	viewHas(t, view, "Search models", "No models available", "/login", "connect integration")
	for _, fake := range []string{"Big Pickle", "Free models", "Seaglass", "Tidepool", "OpenCode"} {
		if strings.Contains(view, fake) {
			t.Errorf("models dialog must not show fake model %q", fake)
		}
	}
}

func TestPalette(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = press(t, m, tea.KeyCtrlP)
	view := render120x32(t, m)
	viewHas(t, view, "Search commands", "Suggested", "Switch model", "ctrl+x m", "Open settings", "Session", "New session", "Clear session")
}

func TestHelpDialog(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/help")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	viewHas(t, view, "Help", "Press ctrl+p", "ok")
	// Esc closes it.
	m = press(t, m, tea.KeyEsc)
	view = render120x32(t, m)
	if strings.Contains(view, "Press ctrl+p") {
		t.Error("help dialog must close on esc")
	}
}

func TestAgentsDialog(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/agents")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	viewHas(t, view, "Search agents", "build", "plan")
	// Down selects plan; Enter switches the agent.
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyEnter)
	view = render120x32(t, m)
	viewHas(t, view, "Plan")
}

func TestModelsDialog(t *testing.T) {
	isolateConfigDir(t)
	t.Setenv("COMMANDCODE_API_KEY", "")
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/models")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	// Clean install, no provider configured: the list is empty
	// and asks for /login — the compiled-in CommandCode catalog
	// is not shown without a key.
	viewHas(t, view, "Search models", "No models available", "/login", "connect integration")
	if strings.Contains(stripANSI(view), "beam-contributor") {
		t.Error("clean-install models dialog must not list CommandCode models")
	}
	// With a CommandCode key configured, its catalog lists as
	// before, Beam first.
	m.closeDialog()
	t.Setenv("COMMANDCODE_API_KEY", "user_test-key")
	m2 := New("/tmp/gopencode-work")
	m2 = typeText(t, m2, "/models")
	m2 = press(t, m2, tea.KeyEnter)
	view = render120x32(t, m2)
	viewHas(t, view, "Search models", "Command Code", "reflection/beam-contributor:free (go)", "connect integration")
	m = m2
	for _, fake := range []string{"Big Pickle", "Free", "Seaglass", "Tidepool", "OpenCode", "Text · 200K"} {
		if strings.Contains(stripANSI(view), fake) {
			t.Errorf("models dialog must not show %q", fake)
		}
	}
	// With the module disabled the list is empty again: only the
	// empty note and the option to connect a provider.
	m.closeDialog()
	m.setModuleDisabled("commandcode", true)
	m = typeText(t, m, "/models")
	m = press(t, m, tea.KeyEnter)
	view = render120x32(t, m)
	viewHas(t, view, "Search models", "No models available", "connect integration")
	// ctrl+a opens "Connect an integration" from the empty dialog.
	m = press(t, m, tea.KeyCtrlA)
	view = render120x32(t, m)
	viewHas(t, view, "Connect an integration")
}

func TestThemeDialog(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/themes")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	viewHas(t, view, "Search themes", "opencode", "monokai", "nord")
}

func TestAuthDialog(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/auth")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	// Only the sections with a real auth flow remain: Custom
	// (edit/add a custom provider) and Modules (CommandCode:
	// paste an API key, log in with the browser). The dead
	// Popular / Services rows are gone — deliberate deviation
	// from ocd 1:1, ordered by the user.
	viewHas(t, view, "Connect an integration", "Custom", "Add custom provider", "Modules", "Command Code")
	for _, dead := range []string{"Popular", "OpenCode", "OpenAI", "Anthropic", "Claude Agent", "GitHub Copilot", "Google", "Services", "302.AI"} {
		if strings.Contains(stripANSI(view), dead) {
			t.Errorf("auth dialog must not show dead provider %q", dead)
		}
	}
}

func TestSettingsDialog(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	viewHas(t, view, "Search settings", "Appearance", "Theme", "opencode", "Color mode", "system", "Session", "Sidebar")
	// Enter on Theme opens the theme dialog.
	m = press(t, m, tea.KeyEnter)
	view = render120x32(t, m)
	viewHas(t, view, "Search themes")
}

func TestUnknownCommand(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = typeText(t, m, "/zzz")
	m = press(t, m, tea.KeyEnter)
	view := render120x32(t, m)
	viewHas(t, view, "Unknown command")
}

// --- mouse and sessions ----------------------------------------------------

// size120x32 sizes the model at the reference size and returns it.
func size120x32(t *testing.T, m Model) Model {
	t.Helper()
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	return updated.(Model)
}

// mouse sends one mouse event to the model.
func mouse(t *testing.T, m Model, msg tea.MouseMsg) Model {
	t.Helper()
	updated, _ := m.Update(msg)
	return updated.(Model)
}

// click simulates a left-button click (press + release) at x, y.
func click(t *testing.T, m Model, x, y int) Model {
	t.Helper()
	m = mouse(t, m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = mouse(t, m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	return m
}

// twoSessions returns a sized model with two sessions, each with a
// transcript (so the tab strip is visible in both).
func twoSessions(t *testing.T) Model {
	t.Helper()
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	m.newSessionTab()
	m.sessions[1].messages = sampleMessages()
	m.resize()
	return m
}

func TestMouseClickTabSwitch(t *testing.T) {
	m := twoSessions(t)
	if m.active != 1 {
		t.Fatalf("active = %d, want 1", m.active)
	}
	// Two 32-wide tabs: tab 0 at x 0..31, tab 1 at 32..63.
	m = click(t, m, 10, 0)
	if m.active != 0 {
		t.Errorf("click on tab 0: active = %d, want 0", m.active)
	}
	m = click(t, m, 40, 0)
	if m.active != 1 {
		t.Errorf("click on tab 1: active = %d, want 1", m.active)
	}
}

func TestMouseClickNewTab(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	// One 32-wide tab: the " + " button is at x 32..34.
	m = click(t, m, 33, 0)
	if len(m.sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(m.sessions))
	}
	if m.active != 1 {
		t.Errorf("active = %d, want 1 (the new tab)", m.active)
	}
}

func TestMouseMiddleClickClosesTab(t *testing.T) {
	m := twoSessions(t)
	m = mouse(t, m, tea.MouseMsg{X: 40, Y: 0, Button: tea.MouseButtonMiddle, Action: tea.MouseActionPress})
	if len(m.sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 after middle-click", len(m.sessions))
	}
	if m.active != 0 {
		t.Errorf("active = %d, want 0", m.active)
	}
}

// --- visible tab close mark (×) --------------------------------------------
// ocd has no visible × on tabs; this is a deliberate addition beyond
// ocd 1:1, ordered by the user.

func TestTabCloseMarkRendered(t *testing.T) {
	m := twoSessions(t)
	view := stripANSI(render120x32(t, m))
	strip := strings.Split(view, "\n")[0]
	// One × per tab (two 32-wide tabs).
	if got := strings.Count(strip, "×"); got != 2 {
		t.Errorf("tab strip %q has %d × marks, want 2 (one per tab)", strip, got)
	}
	// The × sits at the right end of each tab: tab 0 at x 0..31,
	// tab 1 at 32..63.
	if kind, i := m.tabHit(30); kind != "close" || i != 0 {
		t.Errorf("tabHit(30) = (%q, %d), want (\"close\", 0)", kind, i)
	}
	if kind, i := m.tabHit(31); kind != "close" || i != 0 {
		t.Errorf("tabHit(31) = (%q, %d), want (\"close\", 0)", kind, i)
	}
	if kind, i := m.tabHit(29); kind != "tab" || i != 0 {
		t.Errorf("tabHit(29) = (%q, %d), want (\"tab\", 0)", kind, i)
	}
	if kind, i := m.tabHit(62); kind != "close" || i != 1 {
		t.Errorf("tabHit(62) = (%q, %d), want (\"close\", 1)", kind, i)
	}
	if kind, i := m.tabHit(40); kind != "tab" || i != 1 {
		t.Errorf("tabHit(40) = (%q, %d), want (\"tab\", 1)", kind, i)
	}
}

func TestMouseClickTabCloseX(t *testing.T) {
	m := twoSessions(t)
	// Click the × of tab 0 (x 30..31): the tab closes, the other
	// stays, and the closed session is kept for Recently closed.
	m = click(t, m, 31, 0)
	if len(m.sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 after clicking the ×", len(m.sessions))
	}
	if m.active != 0 {
		t.Errorf("active = %d, want 0", m.active)
	}
	if len(m.closed) != 1 {
		t.Errorf("closed = %d, want 1 (the closed tab is kept)", len(m.closed))
	}
	// Clicking the rest of a tab still switches to it, not close.
	m = twoSessions(t)
	m = click(t, m, 10, 0)
	if len(m.sessions) != 2 || m.active != 0 {
		t.Errorf("click on tab body: sessions = %d, active = %d, want 2, 0", len(m.sessions), m.active)
	}
}

func TestMouseClickTabCloseXPressReleaseElsewhere(t *testing.T) {
	m := twoSessions(t)
	m = mouse(t, m, tea.MouseMsg{X: 31, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = mouse(t, m, tea.MouseMsg{X: 10, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	if len(m.sessions) != 2 {
		t.Errorf("sessions = %d, want 2 (press on ×, release elsewhere must not close)", len(m.sessions))
	}
}

func TestMouseClickTabCloseXOnlyTab(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	// The only tab's × (x 30..31): at least one session always
	// remains, so it is replaced by a fresh empty one.
	m = click(t, m, 31, 0)
	if len(m.sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 after closing the only tab", len(m.sessions))
	}
	if m.sessions[0].title != "New session" {
		t.Errorf("remaining tab title = %q, want a fresh \"New session\"", m.sessions[0].title)
	}
}

func TestMouseRightClickTabMenu(t *testing.T) {
	m := twoSessions(t)
	m = mouse(t, m, tea.MouseMsg{X: 40, Y: 0, Button: tea.MouseButtonRight, Action: tea.MouseActionPress})
	if m.tabMenu == nil {
		t.Fatal("right-click on a tab must open the tab menu")
	}
	view := m.View()
	viewHas(t, view, "New session", "Rename", "Copy session ID", "Close")
	// Click the "Close" row (menu opens at x 40, y 1; Close is row 3).
	m = click(t, m, 42, 4)
	if m.tabMenu != nil {
		t.Error("tab menu must close after running an item")
	}
	if len(m.sessions) != 1 {
		t.Errorf("sessions = %d, want 1 after Close", len(m.sessions))
	}
}

func TestMouseRightClickTabMenuCloseOthers(t *testing.T) {
	m := twoSessions(t)
	keep := m.sessions[0].id
	// Right-click tab 0 (x 10); the menu opens at x 10, y 1.
	m = mouse(t, m, tea.MouseMsg{X: 10, Y: 0, Button: tea.MouseButtonRight, Action: tea.MouseActionPress})
	if m.tabMenu == nil {
		t.Fatal("right-click on a tab must open the tab menu")
	}
	view := m.View()
	viewHas(t, view, "Close Others")
	// Close Others is row 4 (New session, Rename, Copy session
	// ID, Close, Close Others).
	m = click(t, m, 12, 5)
	if m.tabMenu != nil {
		t.Error("tab menu must close after running an item")
	}
	if len(m.sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 after Close Others", len(m.sessions))
	}
	if m.sessions[0].id != keep {
		t.Error("the remaining tab is not the right-clicked one")
	}
	if m.active != 0 {
		t.Errorf("active = %d, want 0 (the right-clicked tab)", m.active)
	}
}

func TestCtrlXNewSession(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	m = press(t, m, tea.KeyCtrlX)
	m = typeText(t, m, "n")
	if len(m.sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(m.sessions))
	}
	if m.active != 1 {
		t.Errorf("active = %d, want 1", m.active)
	}
}

func TestCtrlXSessionList(t *testing.T) {
	m := twoSessions(t)
	m = press(t, m, tea.KeyCtrlX)
	m = typeText(t, m, "l")
	if m.dialog.kind != dialogSessions {
		t.Fatalf("dialog = %v, want the session selector", m.dialog.kind)
	}
	view := m.View()
	viewHas(t, view, "Search sessions in", "Today", "New session")
}

func TestSessionsDialogSwitch(t *testing.T) {
	m := twoSessions(t)
	m = typeText(t, m, "/sessions")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogSessions {
		t.Fatalf("dialog = %v, want the session selector", m.dialog.kind)
	}
	// Rows are most recent first: row 0 is the active session,
	// row 1 is the other one. Down + Enter switches to it.
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogNone {
		t.Error("session selector must close after Enter")
	}
	if m.active != 0 {
		t.Errorf("active = %d, want 0 after picking the other session", m.active)
	}
}

func TestSessionDraftPreserved(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	m = typeText(t, m, "hello")
	m.newSessionTab()
	m.sessions[1].messages = sampleMessages()
	m.resize()
	m = typeText(t, m, "world")
	// Back to the first tab: the draft is still "hello".
	m = click(t, m, 10, 0)
	if got := m.textarea.Value(); got != "hello" {
		t.Errorf("draft in tab 0 = %q, want %q", got, "hello")
	}
	m = click(t, m, 40, 0)
	if got := m.textarea.Value(); got != "world" {
		t.Errorf("draft in tab 1 = %q, want %q", got, "world")
	}
}

func TestMouseWheelScroll(t *testing.T) {
	m := New("/tmp/gopencode-work")
	for i := 0; i < 30; i++ {
		m.sessions[0].messages = append(m.sessions[0].messages,
			Message{Role: "user", Body: "question"},
			Message{Role: "assistant", Body: "answer"})
	}
	m = size120x32(t, m)
	top := m.viewport.YOffset
	if top <= 0 {
		t.Fatalf("YOffset = %d, want > 0 at the bottom of a long transcript", top)
	}
	m = mouse(t, m, tea.MouseMsg{X: 10, Y: 5, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if m.viewport.YOffset >= top {
		t.Errorf("wheel up: YOffset = %d, want < %d", m.viewport.YOffset, top)
	}
	m = mouse(t, m, tea.MouseMsg{X: 10, Y: 5, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.viewport.YOffset != top {
		t.Errorf("wheel down: YOffset = %d, want %d (back to the bottom)", m.viewport.YOffset, top)
	}
}

func TestMouseDialogRowClick(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m = size120x32(t, m)
	m = press(t, m, tea.KeyCtrlP)
	if m.dialog.kind != dialogPalette {
		t.Fatalf("dialog = %v, want the palette", m.dialog.kind)
	}
	// Find the rendered row of "Open settings" in the palette.
	sel := -1
	for i, r := range m.dialogRows() {
		if r.label == "Open settings" {
			sel = i
		}
	}
	if sel < 0 {
		t.Fatal("palette has no Open settings row")
	}
	rel := -1
	_, rowSel := m.dialogRenderRowsWithMap()
	for i, s := range rowSel {
		if s == sel {
			rel = i
		}
	}
	if rel < 0 {
		t.Fatal("Open settings row is not rendered")
	}
	m = click(t, m, dialogX(120)+5, dialogTop+rel)
	if m.dialog.kind != dialogSettings {
		t.Errorf("dialog = %v, want the settings dialog after clicking Open settings", m.dialog.kind)
	}
}

func TestMouseSlashPopupClick(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	m = typeText(t, m, "/")
	if !m.slashActive() {
		t.Fatal("slash popup must be active after typing /")
	}
	popup := slashPopupRows(m.promptWidth(), "", 0)
	if len(popup) < 2 {
		t.Fatalf("popup has %d rows, want >= 2", len(popup))
	}
	// Row 1 is /auth; the popup sits directly above the composer.
	top := m.composerTopY() - len(popup)
	m = click(t, m, m.promptX()+5, top+1)
	if got := m.textarea.Value(); got != "/auth" {
		t.Errorf("textarea = %q, want %q after clicking /auth", got, "/auth")
	}
}

func TestMouseToolToggle(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	// The short bash (message 5) starts collapsed as a preview
	// block (ocd: bash starts collapsed); clicking expands it.
	if m.sessions[0].messages[5].expanded {
		t.Fatal("short bash must start collapsed")
	}
	m, y := toolRow(t, m, "bash", "$ go version")
	before := stripANSI(m.View())
	m = click(t, m, 10, y)
	if !m.sessions[0].messages[5].expanded {
		t.Error("click on the short bash must expand it")
	}
	// The click refreshes the transcript to the bottom, so scroll
	// back to the short bash before checking its output.
	m, _ = toolRow(t, m, "bash", "$ go version")
	after := stripANSI(m.View())
	if !strings.Contains(after, "go1.23.0 windows/amd64") {
		t.Error("expanded short bash must still show its output")
	}
	if !strings.Contains(before, "go1.23.0 windows/amd64") {
		t.Error("collapsed short bash must show its output too")
	}
	// Clicking the edit diff toggles it: edit blocks start
	// collapsed to a preview (live-diff phase 0) and expand on
	// click, like bash/read.
	m, y = toolRow(t, m, "edit", "src/main.go")
	if m.sessions[0].messages[4].expanded {
		t.Fatal("edit must start collapsed")
	}
	m = click(t, m, 10, y)
	if !m.sessions[0].messages[4].expanded {
		t.Error("clicking an edit tool call must expand it")
	}
	// The click refreshes the transcript to the bottom, so scroll
	// back to the edit before checking its content: the expanded
	// diff shows the lines past the collapsed preview.
	m, y = toolRow(t, m, "edit", "src/main.go")
	view := stripANSI(m.View())
	if !strings.Contains(view, "fourth line added") {
		t.Error("expanded edit diff must show the lines past the collapsed preview")
	}
	// Clicking again collapses it back to the preview.
	m = click(t, m, 10, y)
	if m.sessions[0].messages[4].expanded {
		t.Error("clicking an expanded edit tool call must collapse it again")
	}
}

// TestMouseReadToggle: clicking a read tool call expands/collapses
// its content block, like bash.
func TestMouseReadToggle(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = []Message{
		{Role: "user", Body: "read it"},
		{Role: "tool", Title: "read", Body: "big.html", Detail: "1: one\n2: two\n3: three\n4: four\n5: five\n6: six\n7: seven\n8: eight\n9: nine\n10: ten\n11: eleven\n12: twelve"},
		{Role: "assistant", Body: "Done."},
		{Role: "footer", Body: "auto"},
	}
	m = size120x32(t, m)
	if m.sessions[0].messages[1].expanded {
		t.Fatal("read block must start collapsed")
	}
	m, y := toolRow(t, m, "read", "Read big.html")
	m = click(t, m, 10, y)
	if !m.sessions[0].messages[1].expanded {
		t.Error("click on the read block must expand it")
	}
	m, _ = toolRow(t, m, "read", "Read big.html")
	view := stripANSI(m.View())
	if !strings.Contains(view, "twelve") {
		t.Error("expanded read block must show its last lines")
	}
	m, y = toolRow(t, m, "read", "Read big.html")
	m = click(t, m, 10, y)
	if m.sessions[0].messages[1].expanded {
		t.Error("second click on the read block must collapse it")
	}
}

func TestMouseOffIgnoresClicks(t *testing.T) {
	m := twoSessions(t)
	for i := range m.settings {
		if m.settings[i].title == "Mouse" {
			m.settings[i].idx = 0 // off
		}
	}
	m = click(t, m, 10, 0)
	if m.active != 1 {
		t.Errorf("active = %d, want 1: clicks must be ignored when Mouse is off", m.active)
	}
}

func TestMouseComposerClickPlacesCursor(t *testing.T) {
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	m = size120x32(t, m)
	m = typeText(t, m, "hello")
	// The composer input row is at composerTop+1; the textarea
	// starts at promptX+3 (bar + 2-space padding). Click after the
	// first char, then type: the char must land at position 1.
	m = click(t, m, m.promptX()+3+1, m.composerTopY()+1)
	m = typeText(t, m, "X")
	if got := m.textarea.Value(); got != "hXello" {
		t.Errorf("textarea = %q, want %q: the click must place the cursor", got, "hXello")
	}
}

// --- helpers and tests reconstructed from the pre-compaction file --
// (model_test.go was accidentally overwritten during this session;
// the tests below are rewritten from the recorded behaviour — the
// zip base at ~/workspace/gopencode-stage1.zip is the stage-1
// version — and guard the same behaviours the originals did).

// sessionModel returns a sized model with the demo transcript.
func sessionModel(t *testing.T) Model {
	t.Helper()
	m := New("/tmp/gopencode-work")
	m.sessions[0].messages = sampleMessages()
	return size120x32(t, m)
}

// rowWith returns the screen row (0-based) containing needle in the
// stripped view, or -1.
func rowWith(t *testing.T, view, needle string) int {
	t.Helper()
	for i, line := range strings.Split(stripANSI(view), "\n") {
		if strings.Contains(line, needle) {
			return i
		}
	}
	return -1
}

// messageRow returns the screen row of the message of the given role
// whose rendered line contains needle, scrolling the transcript so
// it is visible. It returns the updated model: the row is only valid
// for it.
func messageRow(t *testing.T, m Model, role, needle string) (Model, int) {
	t.Helper()
	lines, owners := m.transcriptLines()
	li := -1
	for i, l := range lines {
		if owners[i] < 0 {
			continue
		}
		if m.sessions[0].messages[owners[i]].Role == role && strings.Contains(stripANSI(l), needle) {
			li = i
			break
		}
	}
	if li < 0 {
		t.Fatalf("no %s message row %q in the transcript", role, needle)
	}
	if li < m.viewport.YOffset || li >= m.viewport.YOffset+m.viewport.Height {
		off := li - 2
		if off < 0 {
			off = 0
		}
		m.viewport.YOffset = off
		m.syncFollow()
	}
	view := stripANSI(m.View())
	y := rowWith(t, view, needle)
	if y < 0 {
		t.Fatalf("no %q row in the session view", needle)
	}
	return m, y
}

// toolRow returns the screen row of the tool call whose command
// line contains needle, scrolling the transcript so it is visible.
// It returns the updated model: the row is only valid for it.
func toolRow(t *testing.T, m Model, title, needle string) (Model, int) {
	t.Helper()
	lines, owners := m.transcriptLines()
	li := -1
	for i, l := range lines {
		if owners[i] < 0 {
			continue
		}
		msg := m.sessions[0].messages[owners[i]]
		if msg.Role == "tool" && msg.Title == title && strings.Contains(stripANSI(l), needle) {
			li = i
			break
		}
	}
	if li < 0 {
		t.Fatalf("no %s tool row %q in the transcript", title, needle)
	}
	if li < m.viewport.YOffset || li >= m.viewport.YOffset+m.viewport.Height {
		off := li - 2
		if off < 0 {
			off = 0
		}
		m.viewport.YOffset = off
		m.syncFollow()
	}
	view := stripANSI(m.View())
	y := rowWith(t, view, needle)
	if y < 0 {
		t.Fatalf("no %q row in the session view", needle)
	}
	return m, y
}

// rightClick sends a right-button click at x, y.
func rightClick(t *testing.T, m Model, x, y int) Model {
	t.Helper()
	m = mouse(t, m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonRight, Action: tea.MouseActionPress})
	m = mouse(t, m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonRight, Action: tea.MouseActionRelease})
	return m
}

// rightClickTool right-clicks the tool call whose command line
// contains needle (scrolling it into view first).
func rightClickTool(t *testing.T, m Model, title, needle string) Model {
	t.Helper()
	m, y := toolRow(t, m, title, needle)
	return rightClick(t, m, 10, y)
}

// assistantRow returns the screen row of the first assistant
// message, scrolling it into view.
func assistantRow(t *testing.T, m Model) (Model, int) {
	t.Helper()
	// The first assistant message is the markdown showcase
	// (piece 9): "pure-Go" is its bold word.
	return messageRow(t, m, "assistant", "pure-Go")
}

func TestTabAloneDoesNothing(t *testing.T) {
	m := sessionModel(t)
	if m.cur().mode != "build" {
		t.Fatalf("mode = %q, want build", m.cur().mode)
	}
	// ocd: plain Tab with no popup open does nothing — only
	// Shift+Tab cycles the agent. It also inserts no literal
	// tab into the text.
	m = typeText(t, m, "hello")
	m = press(t, m, tea.KeyTab)
	if m.cur().mode != "build" {
		t.Errorf("mode = %q after Tab, want build (Tab must not cycle the agent)", m.cur().mode)
	}
	if got := m.textarea.Value(); got != "hello" {
		t.Errorf("textarea after Tab = %q, want \"hello\" (no literal tab)", got)
	}
	m = press(t, m, tea.KeyTab)
	if m.cur().mode != "build" {
		t.Errorf("mode = %q after Tab Tab, want build", m.cur().mode)
	}
}

func TestShiftTabCyclesAgent(t *testing.T) {
	m := sessionModel(t)
	// Only Shift+Tab cycles the agent (ocd: plain Tab does
	// nothing with no popup open).
	m = press(t, m, tea.KeyShiftTab)
	if m.cur().mode != "plan" {
		t.Errorf("mode = %q after Shift+Tab, want plan", m.cur().mode)
	}
	m = press(t, m, tea.KeyShiftTab)
	if m.cur().mode != "build" {
		t.Errorf("mode = %q after Shift+Tab twice, want build", m.cur().mode)
	}
}

func TestSlashTabRunsNoArgCommand(t *testing.T) {
	// ocd complete: Tab on a no-arg command runs it at once.
	m := sessionModel(t)
	m = typeText(t, m, "/mod")
	m = press(t, m, tea.KeyTab)
	view := render120x32(t, m)
	viewHas(t, view, "Search models")
	if m.textarea.Value() != "" {
		t.Errorf("textarea after slash Tab = %q, want empty (command ran)", m.textarea.Value())
	}
}

func TestSlashTabFillsArgsCommand(t *testing.T) {
	// ocd complete: Tab on a command with args fills "/name "
	// and closes the popup instead of running it.
	m := sessionModel(t)
	m = typeText(t, m, "/cd")
	m = press(t, m, tea.KeyTab)
	if got := m.textarea.Value(); got != "/cd " {
		t.Errorf("textarea after slash Tab = %q, want \"/cd \"", got)
	}
	if m.slashActive() {
		t.Error("slash popup must be closed after Tab fills \"/cd \"")
	}
	if m.cur().mode != "build" {
		t.Errorf("mode = %q after slash Tab, want build", m.cur().mode)
	}
}

func TestGhostSuggestion(t *testing.T) {
	// The ghost is the remainder of the most recent earlier user
	// message starting with the input (case-insensitive prefix).
	m := sessionModel(t)
	m = typeText(t, m, "Explain")
	if got := m.ghostSuggestion(); got != " this repo in one paragraph" {
		t.Errorf("ghostSuggestion = %q, want %q", got, " this repo in one paragraph")
	}
	// → accepts it.
	m = press(t, m, tea.KeyRight)
	if got := m.textarea.Value(); got != "Explain this repo in one paragraph" {
		t.Errorf("textarea after → = %q, want the full message", got)
	}
	// Tab accepts the ghost too (the standard inline-accept key).
	m = sessionModel(t)
	m = typeText(t, m, "Explain")
	m = press(t, m, tea.KeyTab)
	if got := m.textarea.Value(); got != "Explain this repo in one paragraph" {
		t.Errorf("textarea after Tab = %q, want the completed message", got)
	}
	if m.cur().mode != "build" {
		t.Errorf("mode = %q after Tab, want build (Tab must not cycle the agent)", m.cur().mode)
	}
}

func TestPlaceholderRotation(t *testing.T) {
	// ocd's three placeholder texts, in order.
	if got := placeholderText(0); got != "Ask anything… \"Fix a TODO in the codebase\"" {
		t.Errorf("placeholderText(0) = %q", got)
	}
	if got := placeholderText(1); got != "Ask anything… \"What is the tech stack of this project?\"" {
		t.Errorf("placeholderText(1) = %q", got)
	}
	if got := placeholderText(2); got != "Ask anything… \"Fix broken tests\"" {
		t.Errorf("placeholderText(2) = %q", got)
	}
	// The home placeholder is one of the three, and rotating picks
	// another one of the three.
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

func TestMentionFilter(t *testing.T) {
	items := []mentionItem{
		{display: "README.md", value: "README.md"},
		{display: "src/", value: "src/", dir: true},
		{display: "src/main.go", value: "src/main.go"},
	}
	got := mentionFiltered(items, "read")
	if len(got) != 1 || got[0].value != "README.md" {
		t.Errorf("mentionFiltered(read) = %v, want [README.md]", got)
	}
	got = mentionFiltered(items, "src")
	if len(got) != 2 {
		t.Errorf("mentionFiltered(src) = %v, want the two src entries", got)
	}
	// The popup opens on "@" and inserting a file completes the
	// token (the file list is synthetic here: the test working
	// directory has no files of its own).
	m := sessionModel(t)
	m.mentionFiles = items
	m = typeText(t, m, "@read")
	if !m.mentionActive() {
		t.Fatal("mention popup must be active after typing @read")
	}
	gotItems := m.mentionItems()
	if len(gotItems) != 1 || gotItems[0].value != "README.md" {
		t.Errorf("mentionItems = %v, want [README.md]", gotItems)
	}
	m.mentionInsert(gotItems[0], true)
	if got := m.textarea.Value(); got != "@README.md" {
		t.Errorf("textarea after insert = %q, want %q", got, "@README.md")
	}
}

func TestExportDialog(t *testing.T) {
	m := sessionModel(t)
	m = typeText(t, m, "/export")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogExport {
		t.Fatalf("dialog = %v, want the export dialog", m.dialog.kind)
	}
	view := render120x32(t, m)
	viewHas(t, view, "Export session")
	// Esc closes it.
	m = press(t, m, tea.KeyEsc)
	if m.dialog.kind != dialogNone {
		t.Error("export dialog must close on esc")
	}
}

func TestBtwDialog(t *testing.T) {
	m := sessionModel(t)
	m = typeText(t, m, "/btw")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogBtw {
		t.Fatalf("dialog = %v, want the /btw prompt", m.dialog.kind)
	}
	view := render120x32(t, m)
	viewHas(t, view, "/btw", "Ask anything")
	// Typing a question and Enter submits it (the value clears).
	m = typeText(t, m, "What is this?")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogNone {
		t.Error("/btw prompt must close after Enter")
	}
	if m.btwValue != "" {
		t.Errorf("btwValue = %q after submit, want it cleared", m.btwValue)
	}
}

func TestPermissionPanel(t *testing.T) {
	m := sessionModel(t)
	m = rightClickTool(t, m, "bash", "$ go version")
	if m.permission == nil {
		t.Fatal("right-click on the bash tool must open the permission panel")
	}
	if !m.cur().running {
		t.Error("session must be running while the permission is pending")
	}
	view := render120x32(t, m)
	viewHas(t, view, "Permission required", "Shell command", "$ go version",
		"Allow once", "Always allow", "Reject",
		"ctrl+f", "fullscreen", "select", "enter", "confirm",
		"Waiting for permission…")
	// The busy strip has no interrupt hint while a permission is
	// pending (ocd Phase::Permission hides the key).
	if strings.Contains(view, "to interrupt") {
		t.Error("permission busy strip must not show \"to interrupt\"")
	}
	// ocd's own test strings (app/tests.rs permission_prompt):
	// the options and hints as rendered (items boxed with one pad
	// cell on each side, one pad cell between them).
	plain := stripANSI(view)
	// The option boxes sit one cell apart (ocd permission_lines:
	// each " label " box plus one pad cell between boxes), so the
	// labels are three cells apart in the rendered row.
	if !strings.Contains(plain, "Allow once   Always allow   Reject") {
		t.Error("permission band must read \"Allow once   Always allow   Reject\"")
	}
	if !strings.Contains(plain, "ctrl+f fullscreen  ⇆ select  enter confirm") {
		t.Error("permission band hints must read \"ctrl+f fullscreen  ⇆ select  enter confirm\"")
	}
	// → selects "Always allow": the body shows the always_lines.
	m = press(t, m, tea.KeyRight)
	if m.permission.sel != 1 {
		t.Fatalf("sel = %d, want 1 (always)", m.permission.sel)
	}
	view = render120x32(t, m)
	viewHas(t, view, "This will always allow the following patterns for this project.", "- go version *")
	// Enter confirms "always".
	m = press(t, m, tea.KeyEnter)
	if m.permission != nil {
		t.Error("permission panel must close after Enter")
	}
	if m.permOutcome != "always" {
		t.Errorf("permOutcome = %q, want \"always\"", m.permOutcome)
	}
	if m.cur().running {
		t.Error("session must stop running after the permission resolves")
	}
	view = render120x32(t, m)
	viewHas(t, view, "Always allowed: go version *")
	// Esc rejects (ocd: Esc on a permission = reject).
	m = rightClickTool(t, m, "bash", "$ go version")
	m = press(t, m, tea.KeyEscape)
	if m.permOutcome != "reject" {
		t.Errorf("permOutcome = %q after Esc, want \"reject\"", m.permOutcome)
	}
	// Piece 10: the tool was scrolled up to, so ocd keeps the
	// scroll position when the outcome line arrives; scroll
	// back down to see it.
	m.viewport.GotoBottom()
	m.syncFollow()
	view = render120x32(t, m)
	viewHas(t, view, "Rejected: $ go version")
	// Enter on "Allow once" allows once.
	m = rightClickTool(t, m, "bash", "$ go version")
	m = press(t, m, tea.KeyEnter)
	if m.permOutcome != "once" {
		t.Errorf("permOutcome = %q after Enter on once, want \"once\"", m.permOutcome)
	}
	m.viewport.GotoBottom()
	m.syncFollow()
	view = render120x32(t, m)
	viewHas(t, view, "Allowed once: $ go version")
	// ctrl+c rejects too (ocd permission_key app.exit).
	m = rightClickTool(t, m, "bash", "$ go version")
	m = press(t, m, tea.KeyCtrlC)
	if m.permOutcome != "reject" {
		t.Errorf("permOutcome = %q after ctrl+c, want \"reject\"", m.permOutcome)
	}
	// ← wraps from once to reject.
	m = rightClickTool(t, m, "bash", "$ go version")
	m = press(t, m, tea.KeyLeft)
	if m.permission.sel != 2 {
		t.Errorf("sel = %d after ← from once, want 2 (reject)", m.permission.sel)
	}
}

// TestPermissionPendingDialogStaysUsable: a dialog open when a
// permission arrives stays usable — its keys win over the panel,
// the ask stays pending (the turn stays paused), and closing the
// dialog hands the keys back to the panel.
func TestPermissionPendingDialogStaysUsable(t *testing.T) {
	m := sessionModel(t)
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	if m.dialog.kind != dialogSettings {
		t.Fatalf("dialog = %v, want the settings dialog", m.dialog.kind)
	}
	bashIdx := -1
	for i, msg := range m.sessions[0].messages {
		if msg.Role == "tool" && msg.Title == "bash" {
			bashIdx = i
			break
		}
	}
	if bashIdx < 0 {
		t.Fatal("sample messages have no bash tool call")
	}
	// The permission arrives while the dialog is open (the
	// loop-driven ask, not a mouse click: a click outside the
	// dialog would close it first).
	m.requestPermissionForTool(bashIdx)
	if m.permission == nil {
		t.Fatal("permission panel must open while the dialog is open")
	}
	// Dialog keys still work: Down moves the settings selection
	// and the permission stays pending.
	sel := m.dialog.sel
	m = press(t, m, tea.KeyDown)
	if len(m.dialogRows()) > 1 && m.dialog.sel == sel {
		t.Error("Down must move the settings selection while a permission is pending")
	}
	if m.permission == nil {
		t.Error("permission must stay pending while the dialog is open")
	}
	if m.permOutcome != "" {
		t.Errorf("permOutcome = %q, want it unset while pending", m.permOutcome)
	}
	// The pending permission stays visible: the status strip
	// says so and the panel renders under the dialog.
	view := render120x32(t, m)
	viewHas(t, view, "Waiting for permission…", "Permission required")
	// Esc closes the dialog; the permission is still pending.
	m = press(t, m, tea.KeyEsc)
	if m.dialog.kind != dialogNone {
		t.Error("Esc must close the settings dialog while a permission is pending")
	}
	if m.permission == nil {
		t.Fatal("permission must still be pending after the dialog closes")
	}
	// Keys go to the panel again: Enter allows once.
	m = press(t, m, tea.KeyEnter)
	if m.permission != nil {
		t.Error("permission panel must close after Enter")
	}
	if m.permOutcome != "once" {
		t.Errorf("permOutcome = %q, want \"once\"", m.permOutcome)
	}
	// ctrl+c with a dialog open and a permission pending rejects
	// the permission (ocd permission_key) instead of quitting.
	m = typeText(t, m, "/settings")
	m = press(t, m, tea.KeyEnter)
	m.requestPermissionForTool(bashIdx)
	m = press(t, m, tea.KeyCtrlC)
	if m.permOutcome != "reject" {
		t.Errorf("permOutcome = %q after ctrl+c, want \"reject\"", m.permOutcome)
	}
	if m.permission != nil {
		t.Error("permission panel must close after ctrl+c rejects it")
	}
	if m.dialog.kind != dialogSettings {
		t.Error("ctrl+c must not close the dialog, only reject the permission")
	}
}

func TestPermissionMouse(t *testing.T) {
	m := sessionModel(t)
	m = rightClickTool(t, m, "bash", "$ go version")
	// Hover over "Always allow" selects it (band row, option box
	// at rel 16-29 -> abs x 18-31).
	top := m.composerTopY()
	bandY := top + len(m.permissionRows(m.width-4)) - 2
	m = mouse(t, m, tea.MouseMsg{X: 20, Y: bandY, Action: tea.MouseActionMotion})
	if m.permission.sel != 1 {
		t.Errorf("sel = %d after hovering Always allow, want 1", m.permission.sel)
	}
	// Click on "Reject" (rel 31-38 -> abs x 33-40) confirms it.
	// The panel grew by one row when "Always allow" was hovered
	// (the always_lines replace the tool line), so the band row
	// is recomputed here.
	bandY = top + len(m.permissionRows(m.width-4)) - 2
	m = click(t, m, 35, bandY)
	if m.permOutcome != "reject" {
		t.Errorf("permOutcome = %q after clicking Reject, want \"reject\"", m.permOutcome)
	}
}

func TestQuestionPanel(t *testing.T) {
	m := sessionModel(t)
	m, y := assistantRow(t, m)
	m = rightClick(t, m, 10, y)
	if m.question == nil {
		t.Fatal("right-click on an assistant message must open the question form")
	}
	if !m.cur().running {
		t.Error("session must be running while the question is pending")
	}
	view := render120x32(t, m)
	viewHas(t, view, "Question", "Which approach should I take for this change?",
		"1. Keep the current structure", "2. Split into smaller modules",
		"3. Rewrite from scratch", "4. Type your own answer",
		"Waiting for your answer…", "select", "submit", "dismiss")
	if strings.Contains(view, "to interrupt") {
		t.Error("question busy strip must not show \"to interrupt\"")
	}
	// ↓ then Enter submits the second option.
	m = press(t, m, tea.KeyDown)
	if m.question.row != 1 {
		t.Fatalf("row = %d, want 1", m.question.row)
	}
	m = press(t, m, tea.KeyEnter)
	if m.question != nil {
		t.Error("question form must close after Enter")
	}
	if m.questOutcome != "Split into smaller modules" {
		t.Errorf("questOutcome = %q", m.questOutcome)
	}
	// Piece 10: the answer line arrives while scrolled up to
	// the assistant message; scroll back down to see it.
	m.viewport.GotoBottom()
	m.syncFollow()
	view = render120x32(t, m)
	viewHas(t, view, "Answer: Split into smaller modules")
	// Digit 2 submits the second option at once.
	m, y = assistantRow(t, m)
	m = rightClick(t, m, 10, y)
	m = typeText(t, m, "2")
	if m.questOutcome != "Split into smaller modules" {
		t.Errorf("questOutcome = %q after digit 2", m.questOutcome)
	}
	// Enter on the custom row starts editing; typing + Enter
	// submits the custom answer.
	m, y = assistantRow(t, m)
	m = rightClick(t, m, 10, y)
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown)
	m = press(t, m, tea.KeyDown)
	if m.question.row != 3 {
		t.Fatalf("row = %d, want 3 (custom)", m.question.row)
	}
	m = press(t, m, tea.KeyEnter)
	if !m.question.editing {
		t.Error("Enter on the custom row must start editing")
	}
	view = render120x32(t, m)
	if !strings.Contains(view, "close") {
		t.Error("editing a custom answer must show \"esc close\"")
	}
	m = typeText(t, m, "Custom answer")
	m = press(t, m, tea.KeyEnter)
	if m.questOutcome != "Custom answer" {
		t.Errorf("questOutcome = %q, want \"Custom answer\"", m.questOutcome)
	}
	// Esc dismisses the question.
	m, y = assistantRow(t, m)
	m = rightClick(t, m, 10, y)
	m = press(t, m, tea.KeyEscape)
	if m.questOutcome != "dismissed" {
		t.Errorf("questOutcome = %q after Esc, want \"dismissed\"", m.questOutcome)
	}
	if m.question != nil {
		t.Error("question form must close after Esc")
	}
}

func TestQuestionMouse(t *testing.T) {
	m := sessionModel(t)
	m, y := assistantRow(t, m)
	m = rightClick(t, m, 10, y)
	top := m.composerTopY()
	// Option rows start at panel row 4 (bar, title, blank, prompt).
	m = click(t, m, 10, top+5)
	if m.question.row != 1 {
		t.Errorf("row = %d after clicking option 2, want 1", m.question.row)
	}
	if m.question == nil {
		t.Error("clicking a question row must only select it, not submit")
	}
	m = click(t, m, 10, top+4)
	if m.question.row != 0 {
		t.Errorf("row = %d after clicking option 1, want 0", m.question.row)
	}
}

func TestEscDoesNotRepeatStage1Message(t *testing.T) {
	m := sessionModel(t)
	// A known-but-unimplemented command appends the stage-1
	// notice once ("/usage" has no engine behind it yet).
	m = typeText(t, m, "/usage")
	m = press(t, m, tea.KeyEnter)
	n := strings.Count(stripANSI(render120x32(t, m)), "not available in this stage-1 skeleton")
	if n != 1 {
		t.Fatalf("stage-1 message appears %d times, want 1", n)
	}
	// Esc must not add another one.
	m = press(t, m, tea.KeyEscape)
	n = strings.Count(stripANSI(render120x32(t, m)), "not available in this stage-1 skeleton")
	if n != 1 {
		t.Errorf("stage-1 message appears %d times, want 1 (Esc must not add one)", n)
	}
}

// ------------------------------------------------------------------
// Pieces 8, 9 and 10: busy phases, markdown, ocd-like scroll.
// ------------------------------------------------------------------

// mdCell finds the first cell of needle in the rendered lines and
// returns it, so tests can check its colour and style.
func mdCell(t *testing.T, lines []string, needle string) cell {
	t.Helper()
	for _, line := range lines {
		plain := stripANSI(line)
		if i := strings.Index(plain, needle); i < 0 {
			continue
		} else {
			ri := len([]rune(plain[:i]))
			cells := parseLine(line)
			if ri < len(cells) {
				return cells[ri]
			}
		}
	}
	t.Fatalf("no %q in rendered lines %q", needle, lines)
	return cell{}
}

func TestBusyPhrases(t *testing.T) {
	m := sessionModel(t)
	m.providers = []customProvider{{ID: "acme", Name: "Acme", Models: []string{"acme-1"}}}
	m.sessions[0].model = "acme/acme-1"
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"sending"}, "Sending…"},
		{[]string{"setup"}, "Setting up…"},
		{[]string{"mcp"}, "Connecting to MCP servers…"},
		{[]string{}, ""},
		{[]string{"waiting"}, ""},
		{[]string{"thinking"}, "Thinking…"},
		{[]string{"thinking", "Researching the repo"}, "Thinking: Researching the repo…"},
		{[]string{"writing"}, "Writing…"},
		{[]string{"preparing", "Grep"}, "Preparing Grep…"},
		{[]string{"running", "Running tests"}, "Running tests…"},
		{[]string{"shell", "go test ./..."}, "Running shell…"},
		{[]string{"retrying", "2"}, "Retrying in 5s (attempt 2)…"}, // pinned below
		{[]string{"compacting"}, "Compacting…"},
	}
	for _, tc := range cases {
		m.setDemoBusy(tc.args)
		got := m.cur().busyPhrase(time.Now().UnixMilli())
		if !strings.Contains(got, tc.want) {
			t.Errorf("phase %v: busyPhrase = %q, want it to contain %q", tc.args, got, tc.want)
		}
	}
	// The default phase has no phrase of its own: busyLine falls
	// back to "Waiting for <model>…" (ocd's waiting phrase).
	m.setDemoBusy([]string{"waiting"})
	if got := stripANSI(m.busyLine(116, "esc")); !strings.Contains(got, "Waiting for Acme-1…") {
		t.Errorf("waiting busyLine = %q, want it to contain %q", got, "Waiting for Acme-1…")
	}
	// The retry countdown is pinned to a second boundary so the
	// test reads exactly 5s (busyPhrase truncates "now" down to
	// the second, like ocd's countdown).
	m.setDemoBusy([]string{"retrying", "2"})
	nowMs := time.Now().UnixMilli()
	m.cur().busyRetryAt = nowMs - nowMs%1000 + 5000
	if got := m.cur().busyPhrase(nowMs); !strings.Contains(got, "Retrying in 5s (attempt 2)…") {
		t.Errorf("pinned retrying busyPhrase = %q, want %q", got, "Retrying in 5s (attempt 2)…")
	}
	// The shell phase carries the command on the detail row.
	m.setDemoBusy([]string{"shell", "go test ./..."})
	if got := m.cur().busyDetail(); got != "go test ./..." {
		t.Errorf("shell busyDetail = %q, want %q", got, "go test ./...")
	}
	// Only retrying is a warning phase (ocd busy.rs: warning is
	// retrying, permission and question only).
	m.setDemoBusy([]string{"retrying", "1"})
	if !m.cur().busyWarning() {
		t.Error("retrying must be a warning phase")
	}
	m.setDemoBusy([]string{"thinking"})
	if m.cur().busyWarning() {
		t.Error("thinking must not be a warning phase")
	}
	// A llama.cpp patient wait names the server, waiting and
	// retrying alike, so a multi-minute wait reads as what
	// it is (the elapsed time rides in the busyLine details).
	m.setDemoBusy([]string{"waiting"})
	m.cur().busyPatient = true
	if got := stripANSI(m.busyLine(116, "esc")); !strings.Contains(got, "Waiting for llama.cpp…") {
		t.Errorf("patient waiting busyLine = %q, want it to contain %q", got, "Waiting for llama.cpp…")
	}
	m.setDemoBusy([]string{"retrying", "14"})
	m.cur().busyPatient = true
	nowMs = time.Now().UnixMilli()
	m.cur().busyRetryAt = nowMs - nowMs%1000 + 32000
	if got := m.cur().busyPhrase(nowMs); !strings.Contains(got, "Waiting for llama.cpp — retrying in 32s (attempt 14)…") {
		t.Errorf("patient retrying busyPhrase = %q, want the llama.cpp wait phrase", got)
	}
}

func TestFormatElapsedAndTokens(t *testing.T) {
	// formatElapsed takes milliseconds (ocd's elapsed is a
	// Duration); busyLine passes busySecs * 1000.
	for _, tc := range []struct {
		ms   int64
		want string
	}{
		{0, "0s"}, {12000, "12s"}, {59000, "59s"}, {65000, "1m 05s"},
		{125000, "2m 05s"}, {3600000, "1h 00m"}, {7380000, "2h 03m"},
	} {
		if got := formatElapsed(tc.ms); got != tc.want {
			t.Errorf("formatElapsed(%d) = %q, want %q", tc.ms, got, tc.want)
		}
	}
	for _, tc := range []struct {
		n    float64
		want string
	}{
		{0, "0"}, {950, "950"}, {999, "999"}, {1000, "1k"},
		{1200, "1.2k"}, {12345, "12.3k"}, {123456, "123k"},
		{999499, "999k"}, {1000000, "1M"}, {3400000, "3.4M"},
	} {
		if got := formatTokens(tc.n); got != tc.want {
			t.Errorf("formatTokens(%v) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestBusyLineFit(t *testing.T) {
	m := sessionModel(t)
	m.setDemoBusy([]string{"waiting"})
	m.cur().busyTokens = 12345
	// A narrow strip must fit: the phrase is truncated but the
	// elapsed time is always kept (ocd busy.rs line()).
	line := m.busyLine(30, "esc")
	if w := lipgloss.Width(line); w > 30 {
		t.Errorf("busyLine width = %d at width 30", w)
	}
	if !strings.Contains(stripANSI(line), "(0s") {
		t.Errorf("busyLine = %q, want it to keep the elapsed time", stripANSI(line))
	}
	// At full width the tokens and the hint both fit.
	line = m.busyLine(116, "esc")
	plain := stripANSI(line)
	if !strings.Contains(plain, "12.3k tokens") || !strings.Contains(plain, "esc to interrupt") {
		t.Errorf("busyLine = %q, want tokens and the interrupt hint", plain)
	}
}

func TestSpinnerTick(t *testing.T) {
	m := sessionModel(t)
	m.setDemoBusy([]string{"thinking"})
	if m.spinnerFrame != 0 {
		t.Fatalf("spinnerFrame = %d, want 0 before any tick", m.spinnerFrame)
	}
	updated, _ := m.Update(spinnerTickMsg{})
	m = updated.(Model)
	if m.spinnerFrame != 1 {
		t.Errorf("spinnerFrame = %d after one tick, want 1", m.spinnerFrame)
	}
	// The per-second tick counts the elapsed busy time.
	updated, _ = m.Update(secondTickMsg{})
	m = updated.(Model)
	if m.cur().busySecs != 1 {
		t.Errorf("busySecs = %d after one second tick, want 1", m.cur().busySecs)
	}
}

// TestKnightRiderAnimates: the running footer is a Knight Rider
// sweep, not a static frame — the bright square must move across
// the cells as the spinner frame advances, and come back after a
// full ping-pong period (14 frames).
func TestKnightRiderAnimates(t *testing.T) {
	const bright = "\x1b[38;2;118;153;254m" // #7699FE
	frames := make([]string, 15)
	for f := range frames {
		frames[f] = knightRider(f)
		plain := stripANSI(frames[f])
		if strings.Count(plain, "■") != 4 || strings.Count(plain, "⬝") != 4 {
			t.Errorf("knightRider(%d) = %q, want 4 squares + 4 dots", f, plain)
		}
	}
	if frames[0] == frames[1] {
		t.Errorf("knightRider(0) == knightRider(1): the footer never changes")
	}
	if strings.Index(frames[0], bright) == strings.Index(frames[4], bright) {
		t.Errorf("bright square did not move between frames 0 and 4")
	}
	if frames[0] != frames[14] {
		t.Errorf("knightRider(0) != knightRider(14): ping-pong period is not 14 frames")
	}
	// Every frame in a sweep differs from its neighbour.
	for f := 0; f < 14; f++ {
		if frames[f] == frames[f+1] {
			t.Errorf("knightRider(%d) == knightRider(%d): stuck mid-sweep", f, f+1)
		}
	}
}

func TestInterruptEsc(t *testing.T) {
	m := sessionModel(t)
	m.setDemoBusy([]string{"waiting"})
	m = press(t, m, tea.KeyEscape)
	if !m.cur().interruptArmed {
		t.Fatal("first esc must arm the interrupt")
	}
	if !m.cur().running {
		t.Error("first esc must not stop the turn yet")
	}
	// While armed the strip shows "esc again to interrupt".
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "esc again to interrupt") {
		t.Errorf("armed busy strip = %q, want \"esc again to interrupt\"", view)
	}
	m = press(t, m, tea.KeyEscape)
	if m.cur().running {
		t.Error("second esc must stop the turn")
	}
	if m.cur().interruptArmed {
		t.Error("interrupt must disarm after stopping")
	}
}

func TestDemoBusyCommand(t *testing.T) {
	m := sessionModel(t)
	m = typeText(t, m, "/demo busy waiting")
	m = press(t, m, tea.KeyEnter)
	if !m.cur().running {
		t.Fatal("/demo busy must start the busy state")
	}
	if m.cur().busyPhase != "waiting" {
		t.Errorf("busyPhase = %q, want %q", m.cur().busyPhase, "waiting")
	}
	view := stripANSI(render120x32(t, m))
	if !strings.Contains(view, "Waiting for") {
		t.Error("busy demo view must show the waiting phrase")
	}
	// Plain /demo stops the busy state again.
	m = typeText(t, m, "/demo")
	m = press(t, m, tea.KeyEnter)
	if m.cur().running {
		t.Error("plain /demo must stop the busy state")
	}
}

func TestMarkdownRender(t *testing.T) {
	lines := renderMarkdown(sampleMarkdownAnswer, 113)
	// The heading is purple and bold (ocd markdown.heading).
	c := mdCell(t, lines, "Summary")
	if c.fg != rgbOf(157, 124, 216) || !c.bold {
		t.Errorf("heading cell = fg %v bold %v, want (157,124,216) bold", c.fg, c.bold)
	}
	// Bold is amber and bold.
	c = mdCell(t, lines, "pure-Go")
	if c.fg != rgbOf(245, 167, 66) || !c.bold {
		t.Errorf("bold cell = fg %v bold %v, want (245,167,66) bold", c.fg, c.bold)
	}
	// List markers are peach.
	c = mdCell(t, lines, "- A Bubble Tea")
	if c.fg != rgbOf(250, 178, 131) {
		t.Errorf("list marker cell fg = %v, want (250,178,131)", c.fg)
	}
	// Inline code is green.
	c = mdCell(t, lines, "go build")
	if c.fg != rgbOf(127, 216, 143) {
		t.Errorf("inline code cell fg = %v, want (127,216,143)", c.fg)
	}
	// The Go block is syntax-highlighted (ocd ui/highlight.rs):
	// keywords purple italic, the func name peach, the call red,
	// the string green.
	c = mdCell(t, lines, "package")
	if c.fg != rgbOf(157, 124, 216) || !c.italic {
		t.Errorf("keyword cell = fg %v italic %v, want (157,124,216) italic", c.fg, c.italic)
	}
	c = mdCell(t, lines, "main()")
	if c.fg != rgbOf(250, 178, 131) {
		t.Errorf("func name cell fg = %v, want (250,178,131)", c.fg)
	}
	c = mdCell(t, lines, "Println")
	if c.fg != rgbOf(224, 108, 117) {
		t.Errorf("func call cell fg = %v, want (224,108,117)", c.fg)
	}
	c = mdCell(t, lines, "\"hello\"")
	if c.fg != rgbOf(127, 216, 143) {
		t.Errorf("string cell fg = %v, want (127,216,143)", c.fg)
	}
	// The plain text keeps its spaces: wrapping must never glue
	// words together across span boundaries ("pure-Go rewrite",
	// "package main", "Use gopencode to run it."). A code block
	// keeps its indentation: the tab in the source renders as
	// two spaces before "fmt.Println" (ocd's tab expansion).
	plain := stripANSI(strings.Join(lines, "\n"))
	for _, want := range []string{
		"This repo is a pure-Go rewrite of the opencode TUI. It has:",
		"package main",
		"func main() {",
		"  fmt.Println(\"hello\")",
		"Use gopencode to run it.",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("markdown plain text missing %q in %q", want, plain)
		}
	}
	// No rendered line exceeds the width.
	for _, line := range lines {
		if w := lipgloss.Width(line); w > 113 {
			t.Errorf("markdown line width %d > 113: %q", w, stripANSI(line))
		}
	}
}

const sampleMarkdownSecond = `# Title

Some *italic* and ~~struck~~ text.

> A quoted line

---

1. First item
2. Second item

| Name | Value |
| ---- | ----- |
| Foo  | Bar   |

See [the docs](https://example.com) for details.

A setext heading
================

- [ ] Todo item
- [x] Done item
`

func TestMarkdownSecondExample(t *testing.T) {
	lines := renderMarkdown(sampleMarkdownSecond, 113)
	// H1 is purple, bold and underlined.
	c := mdCell(t, lines, "Title")
	if c.fg != rgbOf(157, 124, 216) || !c.bold || !c.underline {
		t.Errorf("H1 cell = fg %v bold %v underline %v, want (157,124,216) bold underline", c.fg, c.bold, c.underline)
	}
	// Italic is pale amber and italic.
	c = mdCell(t, lines, "italic")
	if c.fg != rgbOf(229, 192, 123) || !c.italic {
		t.Errorf("italic cell = fg %v italic %v, want (229,192,123) italic", c.fg, c.italic)
	}
	// Strikethrough is grey with SGR 9.
	c = mdCell(t, lines, "struck")
	if c.fg != rgbOf(128, 128, 128) || !c.strike {
		t.Errorf("strike cell = fg %v strike %v, want (128,128,128) strike", c.fg, c.strike)
	}
	// The quote bar is white.
	c = mdCell(t, lines, "│")
	if c.fg != rgbOf(255, 255, 255) {
		t.Errorf("quote bar cell fg = %v, want white", c.fg)
	}
	// The rule spans the full width.
	found := false
	for _, line := range lines {
		if plain := stripANSI(line); len([]rune(plain)) == 113 && strings.HasPrefix(plain, "─") {
			found = true
		}
	}
	if !found {
		t.Error("no full-width rule line in the second example")
	}
	// Ordered markers are peach.
	c = mdCell(t, lines, "1. First")
	if c.fg != rgbOf(250, 178, 131) {
		t.Errorf("ordered marker cell fg = %v, want (250,178,131)", c.fg)
	}
	// Table borders are dark grey, the header is heading-styled.
	c = mdCell(t, lines, "│ Name")
	if c.fg != rgbOf(72, 72, 72) {
		t.Errorf("table border cell fg = %v, want (72,72,72)", c.fg)
	}
	c = mdCell(t, lines, "Name")
	if c.fg != rgbOf(157, 124, 216) || !c.bold {
		t.Errorf("table header cell = fg %v bold %v, want (157,124,216) bold", c.fg, c.bold)
	}
	// The link label is cyan and underlined, the URL peach and
	// underlined.
	c = mdCell(t, lines, "the docs")
	if c.fg != rgbOf(86, 182, 194) || !c.underline {
		t.Errorf("link label cell = fg %v underline %v, want (86,182,194) underline", c.fg, c.underline)
	}
	c = mdCell(t, lines, "(https://example.com)")
	if c.fg != rgbOf(250, 178, 131) || !c.underline {
		t.Errorf("link URL cell = fg %v underline %v, want (250,178,131) underline", c.fg, c.underline)
	}
	// The setext underline row is heading-styled.
	c = mdCell(t, lines, "================")
	if c.fg != rgbOf(157, 124, 216) || !c.bold {
		t.Errorf("setext underline cell = fg %v bold %v, want (157,124,216) bold", c.fg, c.bold)
	}
	// Task boxes render as ☐ / ☑.
	plain := stripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "☐ Todo item") || !strings.Contains(plain, "☑ Done item") {
		t.Errorf("task list = %q, want ☐/☑ boxes", plain)
	}
	// The plain text keeps its spaces, including the ordered
	// markers ("1. First item", not "- First item").
	for _, want := range []string{
		"Some italic and struck text.",
		"1. First item",
		"2. Second item",
		"See the docs (https://example.com) for details.",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("markdown plain text missing %q in %q", want, plain)
		}
	}
}

func TestAssistantIndent(t *testing.T) {
	m := sessionModel(t)
	view := stripANSI(render120x32(t, m))
	// The assistant message and the inline tool rows sit at
	// x=5 (ocd pad(3) inside the 2-cell inset), the tool
	// continuations at x=7.
	for _, row := range strings.Split(view, "\n") {
		if strings.Contains(row, "Summary") {
			if !strings.HasPrefix(row, "     Summary") {
				t.Errorf("assistant row = %q, want it to start at x=5", row)
			}
		}
		if strings.Contains(row, "✱ Grep") {
			if !strings.HasPrefix(row, "     ✱ Grep") {
				t.Errorf("tool row = %q, want it to start at x=5", row)
			}
		}
	}
}

func TestWheelThreeLines(t *testing.T) {
	m := sessionModel(t)
	top := m.viewport.YOffset
	if top <= 0 {
		t.Fatalf("YOffset = %d, want > 0 at the bottom", top)
	}
	// One wheel notch is exactly 3 lines (ocd scroll.speed 3.0).
	m = mouse(t, m, tea.MouseMsg{X: 10, Y: 5, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if got := top - m.viewport.YOffset; got != 3 {
		t.Errorf("wheel up moved %d lines, want 3", got)
	}
	m = mouse(t, m, tea.MouseMsg{X: 10, Y: 5, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	if m.viewport.YOffset != top {
		t.Errorf("wheel down: YOffset = %d, want %d (back to the bottom)", m.viewport.YOffset, top)
	}
}

func TestPageKeys(t *testing.T) {
	m := sessionModel(t)
	h := m.viewport.Height // 23 at 120x32
	top := m.viewport.YOffset
	if top <= 0 {
		t.Fatalf("YOffset = %d, want > 0 at the bottom", top)
	}
	// PgUp/PgDn move half the height (ocd session.page.up/down).
	m = press(t, m, tea.KeyPgUp)
	if got := top - m.viewport.YOffset; got != h/2 {
		t.Errorf("PgUp moved %d lines, want %d (h/2)", got, h/2)
	}
	m = press(t, m, tea.KeyPgDown)
	if m.viewport.YOffset != top {
		t.Errorf("PgDn: YOffset = %d, want %d (back to the bottom)", m.viewport.YOffset, top)
	}
	// Home/End jump to the top/bottom (ocd session.first/last).
	m = press(t, m, tea.KeyHome)
	if m.viewport.YOffset != 0 {
		t.Errorf("Home: YOffset = %d, want 0", m.viewport.YOffset)
	}
	m = press(t, m, tea.KeyEnd)
	if m.viewport.YOffset != top {
		t.Errorf("End: YOffset = %d, want %d", m.viewport.YOffset, top)
	}
	// alt+ctrl+u/d move a quarter page, alt+ctrl+y/e one line
	// (bubbletea spells the chord "alt+ctrl+…", ocd "ctrl+alt+…").
	m = press(t, m, tea.KeyHome)
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlD, Alt: true})
	m = updated.(Model)
	if m.viewport.YOffset != maxInt(1, h/4) {
		t.Errorf("alt+ctrl+d: YOffset = %d, want %d (h/4)", m.viewport.YOffset, maxInt(1, h/4))
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlE, Alt: true})
	m = updated.(Model)
	if m.viewport.YOffset != maxInt(1, h/4)+1 {
		t.Errorf("alt+ctrl+e: YOffset = %d, want %d", m.viewport.YOffset, maxInt(1, h/4)+1)
	}
}

func TestScrollKeysDoNotType(t *testing.T) {
	m := sessionModel(t)
	top := m.viewport.YOffset
	// In ocd the prompt has focus: j/k/u/d/space/f/b type into
	// the composer and must not scroll the transcript (the old
	// bubbles viewport keymap did scroll on them).
	m = typeText(t, m, "jkud fb")
	if m.viewport.YOffset != top {
		t.Errorf("typing scroll keys: YOffset = %d, want %d (unchanged)", m.viewport.YOffset, top)
	}
	if got := m.textarea.Value(); got != "jkud fb" {
		t.Errorf("composer = %q, want the typed text", got)
	}
}

func TestJumpIndicator(t *testing.T) {
	m := sessionModel(t)
	// At the bottom there is no jump indicator.
	view := stripANSI(render120x32(t, m))
	if strings.Contains(view, "Jump to latest ↓") {
		t.Error("jump indicator must not show at the bottom")
	}
	// Scrolled up it appears on the strip row (1 + height),
	// right-aligned two cells from the edge (ocd view.rs).
	m = press(t, m, tea.KeyPgUp)
	view = stripANSI(render120x32(t, m))
	rows := strings.Split(view, "\n")
	jumpY := 1 + m.viewport.Height
	if jumpY >= len(rows) || !strings.Contains(rows[jumpY], "Jump to latest ↓") {
		t.Fatalf("jump indicator missing on row %d: %q", jumpY, rows)
	}
	if x := strings.Index(rows[jumpY], "Jump to latest ↓"); x != m.width-2-len([]rune("Jump to latest ↓")) {
		t.Errorf("jump indicator at x=%d, want %d", x, m.width-2-len([]rune("Jump to latest ↓")))
	}
	// Back at the bottom it disappears again.
	m = press(t, m, tea.KeyEnd)
	view = stripANSI(render120x32(t, m))
	if strings.Contains(view, "Jump to latest ↓") {
		t.Error("jump indicator must disappear at the bottom")
	}
}

func TestJumpClick(t *testing.T) {
	m := sessionModel(t)
	m = press(t, m, tea.KeyPgUp)
	top := m.viewport.YOffset
	jumpY := 1 + m.viewport.Height
	jumpX := m.width - 2 - len([]rune("Jump to latest ↓")) + 2
	m = click(t, m, jumpX, jumpY)
	if m.viewport.YOffset == top {
		t.Error("clicking Jump to latest must scroll to the bottom")
	}
	if !m.followBottom {
		t.Error("clicking Jump to latest must resume following the bottom")
	}
	view := stripANSI(render120x32(t, m))
	if strings.Contains(view, "Jump to latest ↓") {
		t.Error("jump indicator must disappear after jumping to the bottom")
	}
}

func TestNewContentKeepsScroll(t *testing.T) {
	m := sessionModel(t)
	m = press(t, m, tea.KeyPgUp)
	y := m.viewport.YOffset
	// New content while scrolled up must not move the window
	// (ocd keeps scroll_from_bottom).
	m.append(Message{Role: "assistant", Body: "A late answer."})
	if m.viewport.YOffset != y {
		t.Errorf("new content: YOffset = %d, want %d (unchanged)", m.viewport.YOffset, y)
	}
}

func TestSubmitJumpsBottom(t *testing.T) {
	m := sessionModel(t)
	m = press(t, m, tea.KeyPgUp)
	if m.viewport.YOffset == 0 {
		t.Fatal("PgUp must move off the bottom for this test")
	}
	// Submitting resets the scroll (ocd: submit resets
	// scroll_from_bottom), so the sent message lands at the
	// bottom. The Enter is a typed one, after a pause since
	// the typed text — back-to-back keys count as a paste
	// burst and would insert a newline instead of submitting.
	// The Enter is deferred (see pasteEnterDelay), so flush
	// its timer to complete the submit.
	m = typeText(t, m, "hello")
	m.lastKeyAt = time.Now().Add(-time.Second)
	m = press(t, m, tea.KeyEnter)
	m = flushEnterTimer(t, m)
	lines, _ := m.transcriptLines()
	maxOff := len(lines) - m.viewport.Height
	if m.viewport.YOffset != maxOff {
		t.Errorf("after submit: YOffset = %d, want %d (bottom)", m.viewport.YOffset, maxOff)
	}
}

func TestScrollPerSession(t *testing.T) {
	m := sessionModel(t)
	m = press(t, m, tea.KeyPgUp)
	y1 := m.viewport.YOffset
	// A second session starts at the bottom; switching back
	// restores the first session's scroll position.
	m.newSessionTab()
	m.sessions[1].messages = sampleMessages()
	m.resize()
	if m.viewport.YOffset != m.transcriptLen-m.viewport.Height {
		t.Errorf("new session: YOffset = %d, want the bottom", m.viewport.YOffset)
	}
	m.switchSessionIndex(0)
	if m.viewport.YOffset != y1 {
		t.Errorf("back on session 1: YOffset = %d, want %d (restored)", m.viewport.YOffset, y1)
	}
	if m.followBottom {
		t.Error("session 1 must not follow the bottom after restoring a scrolled-up position")
	}
	m.switchSessionIndex(1)
	lines, _ := m.transcriptLines()
	if m.viewport.YOffset != len(lines)-m.viewport.Height {
		t.Errorf("back on session 2: YOffset = %d, want the bottom", m.viewport.YOffset)
	}
}
