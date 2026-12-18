package commandcode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// The Command Code preferences screen (/settings -> Advanced ->
// Modules -> Command Code), through the generic SettingsModule
// seam. These two rows used to be hard-coded in the TUI's
// Advanced screen, with the TUI reading/writing the
// "commandcode" key and passing the values into every
// transport; now the module declares the rows, persists its
// own key, and reads it when building a transport
// (TransportOpts.ConfigDir). Deleting the module deletes the
// rows with it; the saved values stay in settings.json,
// untouched, if it ever returns.

var _ module.SettingsModule = Provider{}

// Row ids of the preferences screen (opaque to the TUI).
const (
	rowZDR    = "zdr"
	rowEffort = "effort"
)

// efforts are the valid reasoning-effort values ("" = default:
// the gateway's own choice).
var efforts = []string{"low", "medium", "high", "xhigh", "max"}

func validEffort(effort string) bool {
	if effort == "" {
		return true
	}
	for _, e := range efforts {
		if e == effort {
			return true
		}
	}
	return false
}

// loadSettings reads the commandcode block from settings.json
// in configDir (false/"" when absent or invalid, like the
// other settings loaders; a damaged document loads as the
// defaults and only fails when saving over it would destroy
// it — saveSettings).
func loadSettings(configDir string) (zdr bool, effort string) {
	if configDir == "" {
		return false, ""
	}
	data, err := os.ReadFile(filepath.Join(configDir, "settings.json"))
	if err != nil || len(data) == 0 {
		return false, ""
	}
	var doc struct {
		CommandCode *struct {
			ZDR    *bool   `json:"zdr"`
			Effort *string `json:"effort"`
		} `json:"commandcode"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.CommandCode == nil {
		return false, ""
	}
	if doc.CommandCode.ZDR != nil {
		zdr = *doc.CommandCode.ZDR
	}
	if doc.CommandCode.Effort != nil && validEffort(*doc.CommandCode.Effort) {
		effort = *doc.CommandCode.Effort
	}
	return zdr, effort
}

// saveSettings persists the options into the commandcode block,
// preserving every other key in the document and inside the
// block. Only non-default values are saved; when both are
// default the block's own keys are removed (the block itself
// only when nothing else lives in it). A damaged document is
// an error, never overwritten (the tunnels pattern).
func saveSettings(configDir string, zdr bool, effort string) error {
	if configDir == "" {
		return fmt.Errorf("no config directory to save Command Code preferences in")
	}
	if !validEffort(effort) {
		effort = ""
	}
	path := filepath.Join(configDir, "settings.json")
	doc := map[string]any{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil && len(data) > 0:
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("settings.json is damaged: %w", err)
		}
		if doc == nil {
			doc = map[string]any{}
		}
	case err != nil && !os.IsNotExist(err):
		return fmt.Errorf("reading settings.json: %w", err)
	}
	block := map[string]any{}
	if raw, ok := doc["commandcode"]; ok {
		existing, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("settings.json commandcode is not an object; fix it by hand")
		}
		block = existing
	}
	if zdr {
		block["zdr"] = true
	} else {
		delete(block, "zdr")
	}
	if effort != "" {
		block["effort"] = effort
	} else {
		delete(block, "effort")
	}
	if len(block) == 0 {
		delete(doc, "commandcode")
	} else {
		doc["commandcode"] = block
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// zdrFromEnv reports CMD_ZDR=1 in the environment, like the
// CLI: only "1" turns zero data retention on, and it forces
// the effective value whatever the saved preference says.
func zdrFromEnv() bool {
	return os.Getenv("CMD_ZDR") == "1"
}

// effectiveSettings is the saved pair with CMD_ZDR=1 applied:
// what a transport built now would use.
func effectiveSettings(configDir string) (zdr bool, effort string) {
	zdr, effort = loadSettings(configDir)
	if zdrFromEnv() {
		zdr = true
	}
	return zdr, effort
}

// Settings declares the preference rows from the saved values.
func (Provider) Settings(opts module.StartOptions) (module.SettingsSection, error) {
	savedZDR, effort := loadSettings(opts.ConfigDir)
	zdrValue := "off"
	zdrDetail := ""
	if savedZDR || zdrFromEnv() {
		zdrValue = "on"
	}
	if zdrFromEnv() && !savedZDR {
		// The row shows the effective value and says why:
		// toggling the saved preference cannot turn ZDR off
		// while the environment forces it.
		zdrDetail = "on · CMD_ZDR=1"
	}
	effortValue := effort
	if effortValue == "" {
		effortValue = "default"
	}
	return module.SettingsSection{
		Title: ModuleName,
		Rows: []module.SettingRow{
			{
				ID: rowZDR, Label: "Zero data retention", Kind: module.SettingToggle,
				Value: zdrValue, Detail: zdrDetail,
				Description: "Command Code keeps no prompts or replies (a model with no ZDR upstream is refused). CMD_ZDR=1 forces it on.",
			},
			{
				ID: rowEffort, Label: "Reasoning effort", Kind: module.SettingChoice,
				Value:       effortValue,
				Values:      []string{"default", "low", "medium", "high", "xhigh", "max"},
				Description: "Reasoning depth for Command Code models that offer it (default: the gateway's own choice).",
			},
		},
	}, nil
}

// SettingAction runs one preference edit: load the pair, change
// one half, persist. The next turn's transport reads the saved
// values (NewTransport), so no restart is needed.
func (p Provider) SettingAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, rowID, value string, confirmed bool) (module.SettingsResult, error) {
	zdr, effort := loadSettings(opts.ConfigDir)
	switch rowID {
	case rowZDR:
		if value != "on" && value != "off" {
			return module.SettingsResult{}, fmt.Errorf("zero data retention value %q is not on/off", value)
		}
		zdr = value == "on"
	case rowEffort:
		if value == "default" {
			value = ""
		}
		if !validEffort(value) {
			return module.SettingsResult{}, fmt.Errorf("reasoning effort value %q is not a tier", value)
		}
		effort = value
	default:
		return module.SettingsResult{}, fmt.Errorf("unknown Command Code setting %q", rowID)
	}
	if err := saveSettings(opts.ConfigDir, zdr, effort); err != nil {
		return module.SettingsResult{}, err
	}
	section, err := p.Settings(opts)
	if err != nil {
		return module.SettingsResult{}, err
	}
	return module.SettingsResult{Section: &section}, nil
}
