package module

import "context"

// Module preferences in the settings UI.
//
// A module that implements SettingsModule declares its own
// preference rows; the TUI renders them generically in the
// module's screen (/settings -> Advanced -> Modules -> <module>)
// and dispatches edits back. The TUI never knows what a row
// means: rows, ids and values are opaque strings, exactly like
// ListRow. The module is the only source of truth for its
// values — Settings is asked when the screen opens and after
// every edit, so a row can show live state and a hand-edited
// settings.json value shows as it is — and the module persists
// its own top-level key in settings.json; the TUI never writes
// a module's values. Deleting the module deletes its section
// with it (nobody declares the rows); disabling it keeps the
// section visible, muted and editable, so it can be configured
// before enabling.

// Setting kinds: the control a SettingRow renders as.
const (
	// SettingToggle: Value is "on"/"off"; Enter flips it.
	SettingToggle = "toggle"
	// SettingChoice: Value is one of Values; Enter cycles.
	SettingChoice = "choice"
	// SettingText: Value is free text; Enter opens the text
	// prompt prefilled, submit sends the typed value.
	SettingText = "text"
	// SettingAction: Enter runs it (no value). A destructive
	// action sets Confirm on the row: the first Enter arms it
	// in the TUI (ConfirmLabel/ConfirmDescription, destructive
	// style), only the second Enter dispatches with
	// confirmed=true, and any other key/Esc disarms.
	SettingAction = "action"
	// SettingList: Enter opens a sub-list (SettingsResult.List,
	// the existing ListDialog); Detail carries the summary.
	SettingList = "list"
	// SettingInfo: read-only state; Enter does nothing,
	// Description explains.
	SettingInfo = "info"
)

// SettingsModule is a module that contributes preferences to
// the settings UI. SettingAction runs one row edit/action on
// the TUI update loop, like RunCommand/ListAction, so it must
// not call host methods that wait for the loop. value is the
// new value for toggle/choice/text rows ("" for action and
// list rows); confirmed is an armed confirmation's second
// Enter: the text prompt's (TextPrompt.Confirm — the same
// text) or a Confirm action row's, false otherwise. Validation is
// the module's: an invalid value is
// not persisted — the module returns the section unchanged
// with a Message, or the prompt with Error when the value came
// from text. A disabled module's SettingAction still runs
// (preferences stay editable; StartOptions.ModuleDisabled
// tells the module, so an action that needs the module live
// can refuse with a clear message instead of starting
// something the user disabled).
type SettingsModule interface {
	Module
	Settings(opts StartOptions) (SettingsSection, error)
	SettingAction(ctx context.Context, host TaskHost, opts StartOptions, rowID, value string, confirmed bool) (SettingsResult, error)
}

// SettingsSection is one module's preference screen.
type SettingsSection struct {
	Title string // "MCP server"
	// Note is a one-line warning under the title ("" = none),
	// e.g. "Running — changes apply after restart".
	Note string
	Rows []SettingRow
}

// SettingRow is one preference row. ID is the module's stable
// reference, handed back on an edit. Section groups rows under
// a header ("" = no header). Detail overrides the
// right-aligned value display when set (e.g. "on · applies on
// restart"). Description is the selected row's text under the
// list, like base settings. Danger renders the row in the
// destructive style; Muted renders the label grey. Confirm
// (action rows) makes Enter two-step in the TUI: the first
// Enter arms the row — ConfirmLabel (or "Press Enter again to
// confirm") in the destructive style, ConfirmDescription (or
// Description) below — any other key/Esc disarms, and only the
// second Enter dispatches with confirmed=true.
type SettingRow struct {
	ID                 string
	Section            string
	Label              string
	Kind               string
	Value              string
	Values             []string
	Detail             string
	Description        string
	Danger             bool
	Muted              bool
	Confirm            bool
	ConfirmLabel       string
	ConfirmDescription string
}

// TextPrompt asks the TUI for one line of text (the rename
// prompt, generic): title, prefilled value, and the row/action
// the submitted text goes back to — a settings row
// (SettingsResult.Prompt, submitted through SettingAction) or
// a list row's action (CommandResult.Prompt, submitted
// through PromptModule.PromptAction). Error shows on the
// prompt (the custom-provider form pattern) and keeps it open;
// Note is the armed-confirmation line ("Name X is already
// used… press Enter again to replace it") and Confirm marks
// that submitting this prompt as-is is that confirmation:
// the TUI passes confirmed=true only while the Note is
// showing and the text is untouched — editing the text
// clears Note, Error and Confirm, and Esc cancels the whole
// prompt, returning to the screen or list it came from.
type TextPrompt struct {
	Title   string
	Initial string
	RowID   string
	Error   string
	Note    string
	Confirm bool
	// Secret masks the typed value on screen (• per rune, the
	// /login API-key pattern): for prompts that collect a
	// credential. The submitted text is the real value; only
	// the rendering is masked. Placeholder shows muted while
	// the input is empty.
	Secret      bool
	Placeholder string
}

// SettingsResult is what an edit produced: a refreshed
// section (the screen redraws keeping selection), a sub-list
// to open, a text prompt to open, a dialog to show, and/or a
// message for the transcript. Mirrors CommandResult; Status
// and Strip ride along for server modules whose edit changed
// live state (a restart, a stop). Esc from a sub-list, dialog
// or prompt opened from the module's screen returns to that
// screen, refreshed. ClientMigrations and Trace mirror
// CommandResult's: host client state re-keyed synchronously,
// and a green system row naming TraceActor.
type SettingsResult struct {
	Section          *SettingsSection
	List             *ListDialog
	Prompt           *TextPrompt
	Dialog           *CommandDialog
	Message          string
	Status           *ServerStatus
	Strip            *string
	ClientMigrations []ClientMigration
	Trace            string
	TraceActor       ClientInfo
}

// SettingsModules returns the registered modules that
// contribute preferences to the settings UI, in registration
// order. A module without SettingsModule still appears in the
// Modules section with only the host rows (Enabled, Version).
func (r *Registry) SettingsModules() []SettingsModule {
	var out []SettingsModule
	for _, m := range r.modules {
		if sm, ok := m.(SettingsModule); ok {
			out = append(out, sm)
		}
	}
	return out
}
