package websearch

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// /login-search: engine keys managed from the TUI, borrowed
// from /login's provider list — Enter on an engine opens the
// masked key prompt, ctrl+d/x deletes the saved key in two
// steps, Esc closes. The relay row configures a
// FreeLLMAPI/gollm relay by hand (base URL, then unified key)
// for when no configured provider is recognized as one.
// Saved keys live in ~/.gopencode/search.json (0600, store.go)
// and win over the environment, which stays as a fallback.

const loginSearchCommand = "login-search"

func (m *Module) Commands() []module.CommandInfo {
	return []module.CommandInfo{{
		Name:        loginSearchCommand,
		Description: "Configure web search engines and keys",
	}}
}

func (m *Module) RunCommand(ctx context.Context, host module.TaskHost, opts module.StartOptions, name string, args []string) (module.CommandResult, error) {
	if name != loginSearchCommand {
		return module.CommandResult{}, fmt.Errorf("unknown command %q", name)
	}
	if len(args) > 0 {
		return module.CommandResult{}, fmt.Errorf("/login-search takes no arguments")
	}
	dialog, err := m.loginDialog(opts.ConfigDir)
	if err != nil {
		return module.CommandResult{}, err
	}
	return module.CommandResult{List: dialog}, nil
}

// loginDialog builds the engine list with each row's state:
// saved key (masked), environment key, keyless, or no key.
func (m *Module) loginDialog(configDir string) (*module.ListDialog, error) {
	store, err := loadStore(configDir)
	if err != nil {
		return nil, err
	}
	rows := []module.ListRow{m.relayRow(store)}
	for _, e := range engines {
		rows = append(rows, m.engineRow(store, e))
	}
	return &module.ListDialog{
		Title:         "Search engines",
		Note:          "Saved keys win over the environment.",
		Rows:          rows,
		ConfirmDelete: true,
	}, nil
}

func (m *Module) relayRow(store *searchStore) module.ListRow {
	row := module.ListRow{
		ID: "relay", Label: "FreeLLMAPI / gollm relay",
		EnterAction: "edit-relay", EnterLabel: "configure",
		Description: "Searched first. A FreeLLMAPI/gollm provider is auto-detected; set one here if not.",
	}
	switch {
	case store.relay != nil:
		row.Detail = store.relay.BaseURL + " · key " + maskKey(store.relay.APIKey)
		row.Tone = module.RowToneSuccess
		row.DeleteAction = "delete-relay"
		row.DeleteLabel = "delete"
	case m.envRelay() != nil:
		row.Detail = "from environment"
		row.Tone = module.RowToneSuccess
	default:
		row.Detail = "not configured"
		row.Muted = true
	}
	if until, cooling := m.coolingDown("relay"); cooling {
		row.Detail += " · cooling down until " + until.Format("15:04")
	}
	return row
}

func (m *Module) engineRow(store *searchStore, e engine) module.ListRow {
	row := module.ListRow{
		ID: e.id, Label: e.name,
		EnterAction: "edit-key", EnterLabel: "add key",
		Description: "Failover engine. Saved key wins; " + strings.Join(e.envVars, " / ") + " is the fallback.",
	}
	switch saved := strings.TrimSpace(store.keys[e.id]); {
	case saved != "":
		row.Detail = "key " + maskKey(saved)
		row.Tone = module.RowToneSuccess
		row.EnterLabel = "replace key"
		row.DeleteAction = "delete-key"
		row.DeleteLabel = "delete"
	case e.envKey(m.getenv) != "":
		row.Detail = "key from environment"
		row.Tone = module.RowToneSuccess
	case e.keyless:
		row.Detail = "no key needed"
		row.Tone = module.RowToneSuccess
		row.EnterLabel = "add key (optional)"
		row.Description = "Answers without a key; saving one raises its limits."
	default:
		row.Detail = "no key"
		row.Muted = true
	}
	if until, cooling := m.coolingDown(e.id); cooling {
		row.Detail += " · cooling down until " + until.Format("15:04")
	}
	return row
}

// ListAction runs one row action: Enter opens the masked key
// prompt (or the relay base-URL prompt), delete removes the
// saved key/relay and refreshes the list.
func (m *Module) ListAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, action, rowID string) (module.CommandResult, error) {
	switch action {
	case "edit-key":
		e, ok := engineByID(rowID)
		if !ok {
			return module.CommandResult{}, fmt.Errorf("unknown search engine %q", rowID)
		}
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: e.name + " API key", RowID: "key:" + e.id,
			Secret: true, Placeholder: "Paste API key",
		}}, nil
	case "edit-relay":
		store, err := loadStore(opts.ConfigDir)
		if err != nil {
			return module.CommandResult{}, err
		}
		initial := ""
		if store.relay != nil {
			initial = store.relay.BaseURL
		}
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Relay base URL", RowID: "relay-url", Initial: initial,
			Placeholder: "http://localhost:3001/v1",
		}}, nil
	case "delete-key", "delete-relay":
		store, err := loadStore(opts.ConfigDir)
		if err != nil {
			return module.CommandResult{}, err
		}
		if action == "delete-key" {
			delete(store.keys, rowID)
		} else {
			store.relay = nil
		}
		if err := store.save(); err != nil {
			return module.CommandResult{}, err
		}
		dialog, err := m.loginDialog(opts.ConfigDir)
		if err != nil {
			return module.CommandResult{}, err
		}
		dialog.SelectedID = rowID
		return module.CommandResult{List: dialog}, nil
	}
	return module.CommandResult{}, fmt.Errorf("unknown action %q", action)
}

// PromptAction applies one submitted prompt: an engine key, the
// relay base URL (which chains to the masked unified-key
// prompt), or the relay key. Saving returns to the refreshed
// list with the row selected.
func (m *Module) PromptAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, promptID, value string, confirmed bool) (module.CommandResult, error) {
	value = strings.TrimSpace(value)
	switch {
	case strings.HasPrefix(promptID, "key:"):
		id := strings.TrimPrefix(promptID, "key:")
		e, ok := engineByID(id)
		if !ok {
			return module.CommandResult{}, fmt.Errorf("unknown search engine %q", id)
		}
		if value == "" {
			return module.CommandResult{Prompt: &module.TextPrompt{
				Title: e.name + " API key", RowID: promptID, Secret: true,
				Placeholder: "Paste API key", Error: "Key must not be empty.",
			}}, nil
		}
		store, err := loadStore(opts.ConfigDir)
		if err != nil {
			return module.CommandResult{}, err
		}
		store.keys[id] = value
		if err := store.save(); err != nil {
			return module.CommandResult{}, err
		}
		return m.backToList(opts.ConfigDir, id, e.name+" key saved.")
	case promptID == "relay-url":
		if err := validateRelayURL(value); err != nil {
			return module.CommandResult{Prompt: &module.TextPrompt{
				Title: "Relay base URL", RowID: promptID, Initial: value,
				Placeholder: "http://localhost:3001/v1", Error: err.Error(),
			}}, nil
		}
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Relay API key", Secret: true, Placeholder: "Paste unified key",
			RowID: "relay-key:" + base64.RawURLEncoding.EncodeToString([]byte(value)),
		}}, nil
	case strings.HasPrefix(promptID, "relay-key:"):
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(promptID, "relay-key:"))
		if err != nil {
			return module.CommandResult{}, fmt.Errorf("relay prompt expired; run /login-search again")
		}
		if value == "" {
			return module.CommandResult{Prompt: &module.TextPrompt{
				Title: "Relay API key", RowID: promptID, Secret: true,
				Placeholder: "Paste unified key", Error: "Key must not be empty.",
			}}, nil
		}
		store, err := loadStore(opts.ConfigDir)
		if err != nil {
			return module.CommandResult{}, err
		}
		store.relay = &relayConfig{BaseURL: string(raw), APIKey: value}
		if err := store.save(); err != nil {
			return module.CommandResult{}, err
		}
		return m.backToList(opts.ConfigDir, "relay", "Relay saved; it is searched first.")
	}
	return module.CommandResult{}, fmt.Errorf("unknown prompt %q", promptID)
}

func (m *Module) backToList(configDir, selectedID, message string) (module.CommandResult, error) {
	dialog, err := m.loginDialog(configDir)
	if err != nil {
		return module.CommandResult{}, err
	}
	dialog.SelectedID = selectedID
	return module.CommandResult{List: dialog, Message: message}, nil
}

func validateRelayURL(value string) error {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("Enter a base URL like http://localhost:3001/v1.")
	}
	return nil
}

func engineByID(id string) (engine, bool) {
	for _, e := range engines {
		if e.id == id {
			return e, true
		}
	}
	return engine{}, false
}
