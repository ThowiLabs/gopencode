package tui

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"

	lipgloss "charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// Browser login (Studio) for a provider module (login.go in the
// module): the callback server binds first, the browser opens,
// and the dialog waits for Studio to post the key back — or for
// the user to paste one, like the /auth prompt. The key Studio
// posts is verified with /alpha/whoami before it is saved; a
// pasted key goes through the /auth save path unchanged.

// dialogModuleBrowserLogin is the browser-login dialog kind
// (like dialogCredits: a gopencode-only addition above 100 that
// does not renumber the ocd-cloned kinds).
const dialogModuleBrowserLogin dialogKind = 102

// moduleLoginVerifyTimeout bounds the /alpha/whoami check of a
// Studio-issued key.
const moduleLoginVerifyTimeout = 15 * time.Second

// moduleBrowserLoginState is one Studio browser login in flight.
type moduleBrowserLoginState struct {
	moduleID      string
	moduleName    string
	attempt       module.BrowserLoginAttempt
	browserOpened bool
	// err is a callback/verification failure, shown in the
	// dialog with the paste fallback still available.
	err string
	// copyFocus is Tab focus: false edits the paste field
	// (Enter submits), true focuses the Copy link button
	// (Enter copies the URL). A bare "c" cannot copy: the
	// paste field eats it as part of a key.
	copyFocus bool
	// copied is set after a successful copy; copyFailed after
	// a copy the terminal could not do (no OSC52).
	copied     bool
	copyFailed bool
}

// moduleBrowserLoginDoneMsg is the result of the wait command:
// the verified key Studio posted, or the failure.
type moduleBrowserLoginDoneMsg struct {
	moduleID string
	key      string
	err      error
}

// openBrowser opens the URL in the user's browser, best effort:
// the login dialog shows the URL either way, so a failure here
// never blocks the login. It runs the platform opener directly
// (rundll32 on Windows, open on macOS, xdg-open on Linux) —
// opening a browser is the documented login flow, not an
// external tool the module runs.
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// rundll32 takes the URL as one argument: no shell
		// parsing, so the & in the query string is safe.
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

// openModuleBrowserLoginDialog opens the browser-login dialog for
// a provider module. The paste field always opens empty: the
// saved key (when there is one) is never shown back.
func (m *Model) openModuleBrowserLoginDialog(id string, attempt module.BrowserLoginAttempt, opened bool) {
	name := id
	if p := m.findCustomProvider(id); p != nil {
		name = p.Name
	}
	m.moduleLogin = &moduleBrowserLoginState{moduleID: id, moduleName: name, attempt: attempt, browserOpened: opened}
	m.moduleAuthID = id
	m.moduleAuthValue = ""
	m.moduleAuthCursor = 0
	m.dialog = Dialog{kind: dialogModuleBrowserLogin}
}

// cancelModuleBrowserLogin cancels a login in flight (Esc): the
// callback server closes, so a late Studio POST cannot save a
// key after the user walked away.
func (m *Model) cancelModuleBrowserLogin() {
	if m.moduleLogin != nil && m.moduleLogin.attempt != nil {
		_ = m.moduleLogin.attempt.Close()
	}
	m.moduleLogin = nil
	m.moduleAuthValue = ""
	m.moduleAuthCursor = 0
	m.closeDialog()
}

// moduleBrowserLoginSubmit saves a key pasted in the login dialog
// (the /auth save path, unverified like pasting in /auth) and
// cancels the pending callback first, so a late Studio POST
// cannot save over the pasted key.
func (m *Model) moduleBrowserLoginSubmit() {
	if m.moduleLogin != nil && m.moduleLogin.attempt != nil {
		_ = m.moduleLogin.attempt.Close()
	}
	m.moduleLogin = nil
	m.moduleAuthSubmit()
}

// moduleBrowserLoginCopyLink copies the Studio URL with the
// shared OSC52 helper (clipboard.go). On success the dialog says
// so; on a terminal without OSC52 support nothing is copied and
// the dialog says so honestly, with the URL already shown above
// as plain text to copy by hand (the export.go fallback pattern).
func (m *Model) moduleBrowserLoginCopyLink() {
	if m.moduleLogin == nil || m.moduleLogin.attempt == nil {
		return
	}
	if copyToClipboard(m.moduleLogin.attempt.URL()) {
		m.moduleLogin.copied = true
		m.moduleLogin.copyFailed = false
	} else {
		m.moduleLogin.copied = false
		m.moduleLogin.copyFailed = true
	}
}

// moduleBrowserLoginButtonRow is the dialog's button row: Copy
// link on the left, Submit on the right (promptDialogRows draws
// Submit alone; this replaces that row). The focused button is
// white on #23344B, the other muted.
func (m *Model) moduleBrowserLoginButtonRow() string {
	copyFocused := m.moduleLogin != nil && m.moduleLogin.copyFocus
	var copyBtn, submitBtn string
	if copyFocused {
		copyBtn = lipgloss.NewStyle().Foreground(fgBase).Background(selectedBG).Render(" Copy link ")
		submitBtn = dlgStyle(fgMuted, false).Render(" Submit ")
	} else {
		copyBtn = dlgStyle(fgMuted, false).Render(" Copy link ")
		submitBtn = lipgloss.NewStyle().Foreground(fgBase).Background(selectedBG).Render(" Submit ")
	}
	return dialogSpaces(dialogWidth-3-12-1-8) + copyBtn + dialogSpaces(1) + submitBtn + dialogSpaces(3)
}

// waitModuleBrowserLoginCmd waits for Studio to post the key
// back, then verifies it with /alpha/whoami before reporting
// it: a key that does not verify is an error, not a save.
func (m *Model) waitModuleBrowserLoginCmd(id string, attempt module.BrowserLoginAttempt, mod module.ProviderModule) tea.Cmd {
	return func() tea.Msg {
		key, err := attempt.Wait(context.Background())
		if err != nil {
			return moduleBrowserLoginDoneMsg{moduleID: id, err: err}
		}
		if verifier, ok := mod.(module.KeyVerifier); ok {
			ctx, cancel := context.WithTimeout(context.Background(), moduleLoginVerifyTimeout)
			defer cancel()
			if verr := verifier.VerifyKey(ctx, key); verr != nil {
				return moduleBrowserLoginDoneMsg{moduleID: id, err: verr}
			}
		}
		return moduleBrowserLoginDoneMsg{moduleID: id, key: key}
	}
}

// moduleBrowserLoginRenderRows builds the browser-login dialog
// rows: the prompt dialog (title, masked paste field, Submit)
// with the Studio URL and the wait status inserted between the
// header and the paste field.
func (m *Model) moduleBrowserLoginRenderRows() []string {
	masked := strings.Repeat("•", len([]rune(m.moduleAuthValue)))
	name := "Command Code"
	if m.moduleLogin != nil {
		name = m.moduleLogin.moduleName
	}
	base := m.promptDialogRows(name+" browser login", "Paste API key (user_...)", masked, m.moduleAuthCursor)
	// base is [blank, header, blank, value, blank, submit, blank]:
	// the URL and status go after the header's blank.
	d := &listDialog{width: dialogWidth}
	inner := dialogWidth - 2*3
	var extra []string
	if m.moduleLogin != nil && m.moduleLogin.browserOpened {
		extra = append(extra, dialogSpaces(3)+dlgStyle(fgMuted, false).Render("Opened in your browser:"))
	} else {
		extra = append(extra, dialogSpaces(3)+dlgStyle(fgMuted, false).Render("Open this URL in your browser:"))
	}
	if m.moduleLogin != nil {
		for _, line := range wrapText(m.moduleLogin.attempt.URL(), inner) {
			extra = append(extra, dialogSpaces(3)+line)
		}
	}
	extra = append(extra, d.blankRow())
	if m.moduleLogin != nil && m.moduleLogin.err != "" {
		extra = append(extra, dialogSpaces(3)+dlgStyle(fgMuted, false).Render(truncateWidth("Could not verify the key: "+m.moduleLogin.err, inner)))
	} else {
		extra = append(extra, dialogSpaces(3)+dlgStyle(fgMuted, false).Render("Waiting for the browser… (or paste a key below)"))
	}
	if m.moduleLogin != nil && m.moduleLogin.copied {
		extra = append(extra, dialogSpaces(3)+lipgloss.NewStyle().Foreground(successFG).Background(dialogBG).Render("Link copied"))
	}
	if m.moduleLogin != nil && m.moduleLogin.copyFailed {
		for _, line := range wrapText("Clipboard is not supported by this terminal — nothing was copied. Copy the URL above by hand.", inner) {
			extra = append(extra, dialogSpaces(3)+line)
		}
	}
	extra = append(extra, dialogSpaces(3)+dlgStyle(fgMuted, false).Render("Tab: Copy link"))
	extra = append(extra, d.blankRow())
	rows := append(append([]string{}, base[:3]...), extra...)
	rows = append(rows, base[3:]...)
	// The prompt's Submit row becomes the two-button row: Copy
	// link + Submit (second to last: the last row is blank).
	rows[len(rows)-2] = m.moduleBrowserLoginButtonRow()
	return rows
}
