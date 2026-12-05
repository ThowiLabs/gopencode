package tui

// The /keys screen (plan-routing-mode §5): one row per named key
// of one provider — name, masked key, state, active mark — with
// add (single name+key, or a multi-key "name:key" paste), test
// (Whoami / GET /v1/models), enable/disable, delete with
// confirmation, Enter to set active, ctrl+up/ctrl+down to reorder
// priority, "p" to switch provider, "i" JSON import (pasted JSON
// or a file path) and "x" JSON export.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// dialogKeys is the /keys dialog kind (a gopencode-only addition
// above 100, like dialogModules: it does not renumber the
// ocd-cloned kinds).
const dialogKeys dialogKind = 103

// keysState is the /keys screen's state: which provider it shows
// and which mode it is in (list, add, import, result).
type keysState struct {
	providerID   string
	mode         string // "list", "add", "import", "result"
	addName      string
	addKeys      string
	addFocus     int // 0 name, 1 keys
	addCursor    [2]int
	importText   string
	importCursor int
	result       []string
	err          string
}

// openKeys opens /keys for a provider ("" = the current session's
// provider, else the first provider with keys, else the first
// provider at all).
func (m *Model) openKeys(providerID string) {
	if providerID == "" {
		if k := prefsKeyForSession(m.cur().model); k.Provider != "" {
			providerID = k.Provider
		}
	}
	if m.findCustomProvider(providerID) == nil {
		providerID = ""
		for _, p := range m.providers {
			if len(p.Keys()) > 0 {
				providerID = p.ID
				break
			}
		}
	}
	if providerID == "" && len(m.providers) > 0 {
		providerID = m.providers[0].ID
	}
	m.keysView = &keysState{providerID: providerID, mode: "list"}
	m.dialog = Dialog{kind: dialogKeys, sel: 0, filter: ""}
	m.deleteArmed = ""
}

// keysProvider is the provider the /keys screen shows, or nil.
func (m *Model) keysProvider() *customProvider {
	if m.keysView == nil {
		return nil
	}
	return m.findCustomProvider(m.keysView.providerID)
}

// keyStatus is one key's state line for /keys: active, cooling
// down with the remaining time, disabled, or healthy.
func (m *Model) keyStatus(p *customProvider, k NamedKey) string {
	if p.ActiveKey().Name == k.Name && k.Name != "" {
		return "active"
	}
	if k.Disabled {
		return "disabled"
	}
	if r := m.routing[p.ID]; r != nil {
		if d := r.cooldownLeft(k.Name); d > 0 {
			return "cooling down " + formatCooldownLeft(d)
		}
	}
	if until, ok := loadRoutingCooldowns()[p.ID][k.Name]; ok {
		if d := time.Until(until); d > 0 {
			return "cooling down " + formatCooldownLeft(d)
		}
	}
	return "healthy"
}

// formatCooldownLeft renders a remaining cooldown ("12m", "45s").
func formatCooldownLeft(d time.Duration) string {
	if d >= time.Minute {
		return fmt.Sprintf("%dm", int(d.Minutes()+0.5))
	}
	return fmt.Sprintf("%ds", int(d.Seconds()+0.5))
}

// keysDialog builds the /keys list dialog: one row per key.
func (m *Model) keysDialog() *listDialog {
	p := m.keysProvider()
	name := ""
	if p != nil {
		name = p.Name
	}
	var rows []dialogRow
	if p != nil {
		for _, k := range p.Keys() {
			label := k.Name
			if p.ActiveKey().Name == k.Name {
				label = "▪ " + label
			}
			rows = append(rows, dialogRow{
				label:  label,
				detail: maskKey(k.Key) + " · " + m.keyStatus(p, k),
				action: "key:" + k.Name,
			})
		}
	}
	d := &listDialog{
		title: "API keys — " + name, headerRight: "esc", indent: 4,
		list:       flattenList([]dialogSection{{rows: rows}}),
		maxVisible: 10,
		footer: &dialogFooter{
			left:  []footerPart{{text: "add"}, {text: " a", muted: true}, {text: "  test"}, {text: " t", muted: true}, {text: "  enable"}, {text: " e", muted: true}, {text: "  delete"}, {text: " d", muted: true}},
			right: []footerPart{{text: "import"}, {text: " i", muted: true}, {text: "  export"}, {text: " x", muted: true}, {text: "  provider"}, {text: " p", muted: true}},
		},
		footerTrail: true,
	}
	if p == nil || len(rows) == 0 {
		d.empty = "No keys yet — press a to add one"
	}
	return d
}

// keysRenderRows builds the /keys rows for the non-list modes
// (add, import, result): prompt-style rows, no selectable list.
func (m *Model) keysRenderRows() []string {
	v := m.keysView
	switch v.mode {
	case "add":
		return m.keysAddRows()
	case "import":
		return m.promptDialogRows("Import keys", "Paste JSON or a .json file path", v.importText, v.importCursor)
	case "result":
		d := &listDialog{title: "Keys", titleWhite: true, headerRight: "esc/enter", indent: 3, width: dialogWidth}
		rows := []string{d.blankRow(), d.headerRow(), d.blankRow()}
		for _, line := range v.result {
			for _, w := range wrapText(line, dialogWidth-6) {
				rows = append(rows, dialogSpaces(3)+w+dialogSpaces(dialogWidth-3-len([]rune(w))))
			}
		}
		rows = append(rows, d.blankRow())
		return rows
	default:
		return nil
	}
}

// keysAddRows builds the add form: Name and Keys fields (the
// Keys field takes one key, or several "name:key" entries
// separated by commas, spaces or newlines).
func (m *Model) keysAddRows() []string {
	d := &listDialog{title: "Add API key", titleWhite: true, headerRight: "esc", indent: 3, width: dialogWidth}
	v := m.keysView
	rows := []string{d.blankRow(), d.headerRow(), d.blankRow()}
	rows = append(rows, m.keysAddFieldRow(0, "Name", v.addName, v.addCursor[0], false))
	rows = append(rows, m.keysAddFieldRow(1, "Keys", v.addKeys, v.addCursor[1], true))
	rows = append(rows, d.blankRow())
	if v.err != "" {
		rows = append(rows, dialogSpaces(3)+lipgloss.NewStyle().Foreground(errorFG).Background(dialogBG).Render(truncateWidth(v.err, d.w()-6))+dialogSpaces(d.w()-3-len([]rune(truncateWidth(v.err, d.w()-6)))))
		rows = append(rows, d.blankRow())
	}
	rows = append(rows, dialogSpaces(3)+dlgStyle(fgMuted, false).Render("Tab switches field · Enter adds · one key, or name:key pairs separated by commas")+dialogSpaces(3))
	rows = append(rows, d.blankRow())
	return rows
}

// keysAddFieldRow renders one add-form field (label 10 wide, the
// value with a cursor block on the focused field; the Keys field
// is masked with •).
func (m *Model) keysAddFieldRow(i int, label, value string, cursor int, masked bool) string {
	d := &listDialog{indent: 3, width: dialogWidth}
	v := m.keysView
	runes := []rune(value)
	if masked {
		for j := range runes {
			runes[j] = '•'
		}
	}
	inner := d.w() - 3 - 10 - 3
	cur := cursor
	if cur < 0 {
		cur = 0
	}
	if cur > len(runes) {
		cur = len(runes)
	}
	start := 0
	if cur-(inner-1) > start {
		start = cur - (inner - 1)
	}
	shown := runes[start:]
	if len(shown) > inner {
		shown = shown[:inner]
	}
	curInShown := cur - start
	var b strings.Builder
	b.WriteString(dialogSpaces(3))
	b.WriteString(dlgStyle(fgMuted, false).Render(label))
	b.WriteString(dialogSpaces(10 - len([]rune(label))))
	cursorStyle := lipgloss.NewStyle().Foreground(dialogBG).Background(fgBase)
	focused := v.addFocus == i
	for j, r := range shown {
		if focused && j == curInShown {
			b.WriteString(cursorStyle.Render(string(r)))
		} else {
			b.WriteString(dlgStyle(fgBase, false).Render(string(r)))
		}
	}
	if focused && curInShown >= len(shown) {
		b.WriteString(cursorStyle.Render(" "))
		used := 3 + 10 + len(shown) + 1
		b.WriteString(dialogSpaces(d.w() - used))
	} else {
		b.WriteString(dialogSpaces(d.w() - 3 - 10 - len(shown)))
	}
	return b.String()
}

// keysHandleKey handles one key in the /keys dialog. It returns a
// command for the async key test, else nil.
func (m *Model) keysHandleKey(msg tea.KeyMsg) tea.Cmd {
	v := m.keysView
	if v == nil {
		m.closeDialog()
		return nil
	}
	switch v.mode {
	case "result":
		// Any key closes the result and returns to the list.
		v.mode = "list"
		v.result = nil
		return nil
	case "import":
		switch msg.String() {
		case "esc":
			v.mode = "list"
			v.importText = ""
			v.importCursor = 0
			return nil
		case "enter":
			res, err := m.importKeys(v.importText)
			v.importText = ""
			v.importCursor = 0
			if err != nil {
				v.result = []string{"Import failed: " + err.Error()}
			} else {
				lines := []string{fmt.Sprintf("Imported %d, updated %d.", res.Imported, res.Updated)}
				lines = append(lines, res.Skipped...)
				v.result = lines
			}
			v.mode = "result"
			return nil
		}
		v.importText, v.importCursor = promptEdit(v.importText, v.importCursor, msg)
		return nil
	case "add":
		switch msg.String() {
		case "esc":
			v.mode = "list"
			v.err = ""
			return nil
		case "tab", "shift+tab":
			v.addFocus = 1 - v.addFocus
			return nil
		case "enter":
			if v.addFocus == 0 {
				v.addFocus = 1
				return nil
			}
			return m.keysAddSubmit()
		}
		if v.addFocus == 0 {
			v.addName, v.addCursor[0] = promptEdit(v.addName, v.addCursor[0], msg)
		} else {
			v.addKeys, v.addCursor[1] = promptEdit(v.addKeys, v.addCursor[1], msg)
		}
		return nil
	}
	// List mode.
	p := m.keysProvider()
	keys := []NamedKey{}
	if p != nil {
		keys = p.Keys()
	}
	clampSel := func() {
		if m.dialog.sel < 0 {
			m.dialog.sel = 0
		}
		if m.dialog.sel >= len(keys) && len(keys) > 0 {
			m.dialog.sel = len(keys) - 1
		}
	}
	switch msg.String() {
	case "esc":
		m.closeDialog()
		return nil
	case "up":
		if m.dialog.sel > 0 {
			m.dialog.sel--
		}
		return nil
	case "down":
		if m.dialog.sel < len(keys)-1 {
			m.dialog.sel++
		}
		return nil
	case "ctrl+up", "ctrl+down":
		// Reorder priority: move the selected key.
		clampSel()
		if p == nil || len(keys) < 2 || m.dialog.sel < 0 || m.dialog.sel >= len(keys) {
			return nil
		}
		other := m.dialog.sel - 1
		if msg.String() == "ctrl+down" {
			other = m.dialog.sel + 1
		}
		if other < 0 || other >= len(keys) {
			return nil
		}
		keys[m.dialog.sel], keys[other] = keys[other], keys[m.dialog.sel]
		p.setKeys(keys)
		m.persistProviderKeys(p)
		m.dialog.sel = other
		return nil
	case "enter":
		// Set the selected key active.
		clampSel()
		if p == nil || m.dialog.sel < 0 || m.dialog.sel >= len(keys) {
			return nil
		}
		name := keys[m.dialog.sel].Name
		saveRoutingActive(p.ID, name)
		if r := m.routing[p.ID]; r != nil {
			r.setActive(name)
		}
		p.APIKey = keys[m.dialog.sel].Key
		m.append(Message{Role: "system", Body: "Active key for " + p.Name + " is now " + name + "."})
		return nil
	case "a":
		v.mode = "add"
		v.addName, v.addKeys, v.addFocus = "", "", 0
		v.addCursor = [2]int{0, 0}
		v.err = ""
		return nil
	case "t":
		// Test the selected key (Whoami / GET /v1/models).
		clampSel()
		if p == nil || m.dialog.sel < 0 || m.dialog.sel >= len(keys) {
			return nil
		}
		return m.keysTestCmd(*p, keys[m.dialog.sel])
	case "e":
		// Enable/disable the selected key.
		clampSel()
		if p == nil || m.dialog.sel < 0 || m.dialog.sel >= len(keys) {
			return nil
		}
		k := keys[m.dialog.sel]
		k.Disabled = !k.Disabled
		keys[m.dialog.sel] = k
		p.setKeys(keys)
		m.persistProviderKeys(p)
		if k.Disabled && p.ActiveKey().Name == k.Name {
			saveRoutingActive(p.ID, "")
		}
		return nil
	case "d":
		// Delete, two-step confirm (like the session list).
		clampSel()
		if p == nil || m.dialog.sel < 0 || m.dialog.sel >= len(keys) {
			return nil
		}
		name := keys[m.dialog.sel].Name
		if m.deleteArmed != name {
			m.deleteArmed = name
			m.append(Message{Role: "system", Body: "Press d again to delete key " + name + "."})
			return nil
		}
		m.deleteArmed = ""
		if p.removeKey(name) {
			m.persistProviderKeys(p)
			if loadRoutingActive()[p.ID] == name {
				saveRoutingActive(p.ID, "")
			}
			m.append(Message{Role: "system", Body: "Deleted key " + name + " from " + p.Name + "."})
		}
		clampSel()
		return nil
	case "i":
		v.mode = "import"
		v.importText = ""
		v.importCursor = 0
		return nil
	case "x":
		// Export all keys as JSON (0600), with the secrets
		// warning: the file holds keys in clear text.
		path, err := m.exportKeys()
		if err != nil {
			v.result = []string{"Export failed: " + err.Error()}
		} else {
			total := 0
			for _, pr := range m.providers {
				total += len(pr.Keys())
			}
			v.result = []string{
				fmt.Sprintf("Exported %d keys to %s", total, path),
				"Warning: this file contains secrets — keep it private.",
			}
		}
		v.mode = "result"
		return nil
	case "p":
		// Switch provider: cycle the provider list.
		if len(m.providers) == 0 {
			return nil
		}
		idx := 0
		for i, pr := range m.providers {
			if pr.ID == v.providerID {
				idx = i
				break
			}
		}
		v.providerID = m.providers[(idx+1)%len(m.providers)].ID
		m.dialog.sel = 0
		return nil
	}
	return nil
}

// keysAddSubmit saves the add form: a named single key, or a
// multi-key "name:key" paste when the name field is empty.
func (m *Model) keysAddSubmit() tea.Cmd {
	v := m.keysView
	p := m.keysProvider()
	if p == nil {
		v.err = "No provider selected"
		return nil
	}
	var entries []NamedKey
	if name := strings.TrimSpace(v.addName); name != "" {
		key := strings.TrimSpace(v.addKeys)
		if key == "" {
			v.err = "Enter a key"
			return nil
		}
		entries = []NamedKey{{Name: name, Key: key}}
	} else {
		entries = parseMultiKey(v.addKeys)
	}
	if len(entries) == 0 {
		v.err = "Enter a key, or name:key pairs"
		return nil
	}
	added := 0
	for _, e := range entries {
		if p.upsertKey(e) {
			added++
		}
	}
	m.persistProviderKeys(p)
	m.maybeEnableRouting(p)
	v.mode = "list"
	v.addName, v.addKeys = "", ""
	v.addCursor = [2]int{0, 0}
	m.append(Message{Role: "system", Body: fmt.Sprintf("Added %d key(s) to %s.", added, p.Name)})
	return nil
}

// keysTestMsg is the result of a /keys key test.
type keysTestMsg struct {
	providerID string
	name       string
	err        error
}

// keysTestCmd verifies one key: Whoami for a module provider,
// GET /v1/models for a custom provider.
func (m *Model) keysTestCmd(p customProvider, k NamedKey) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var err error
		if p.ModuleID != "" && m.modules != nil {
			if mod, ok := m.modules.Provider(p.ModuleID); ok {
				if verifier, ok := mod.(module.KeyVerifier); ok {
					err = verifier.VerifyKey(ctx, k.Key)
				} else {
					err = fmt.Errorf("this module cannot verify keys")
				}
			} else {
				err = fmt.Errorf("module not registered")
			}
		} else {
			_, err = fetchOpenAIModels(p.BaseURL, k.Key)
		}
		return keysTestMsg{providerID: p.ID, name: k.Name, err: err}
	}
}

// keysDirectArgs handles "/keys add Ana:key" and "/keys del Luis"
// (the current provider). Anything else opens the screen.
func (m *Model) keysDirectArgs(args []string) (bool, tea.Cmd) {
	if len(args) == 0 {
		m.openKeys("")
		return true, nil
	}
	p := m.keysProvider()
	if p == nil {
		// No /keys screen open yet: default to the current
		// session's provider, else the first provider.
		if k := prefsKeyForSession(m.cur().model); k.Provider != "" {
			p = m.findCustomProvider(k.Provider)
		}
		if p == nil && len(m.providers) > 0 {
			p = &m.providers[0]
		}
		if p == nil {
			m.append(Message{Role: "system", Body: "No provider configured."})
			return true, nil
		}
	}
	switch args[0] {
	case "add":
		if len(args) < 2 {
			m.append(Message{Role: "system", Body: "Usage: /keys add Name:key"})
			return true, nil
		}
		entries := parseMultiKey(strings.Join(args[1:], " "))
		if len(entries) == 0 {
			m.append(Message{Role: "system", Body: "Usage: /keys add Name:key"})
			return true, nil
		}
		for _, e := range entries {
			p.upsertKey(e)
		}
		m.persistProviderKeys(p)
		m.maybeEnableRouting(p)
		m.append(Message{Role: "system", Body: fmt.Sprintf("Added %d key(s) to %s.", len(entries), p.Name)})
		return true, nil
	case "del", "delete":
		if len(args) < 2 {
			m.append(Message{Role: "system", Body: "Usage: /keys del Name"})
			return true, nil
		}
		if p.removeKey(args[1]) {
			m.persistProviderKeys(p)
			m.append(Message{Role: "system", Body: "Deleted key " + args[1] + " from " + p.Name + "."})
		} else {
			m.append(Message{Role: "system", Body: "No key named " + args[1] + " on " + p.Name + "."})
		}
		return true, nil
	default:
		m.openKeys("")
		return true, nil
	}
}
