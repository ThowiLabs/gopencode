package tui

import (
	"sort"
	"strconv"
	"strings"
)

// --- advanced settings (gopencode-only) ------------------------------------
//
// The extended settings screen (/settings -> Advanced -> "Advanced
// settings") holds gopencode's own options, beyond ocd's 1:1 copy.
// It reuses the base settings' registry type (setting in dialog.go)
// and renderer, so adding a new option is adding one row to
// defaultAdvancedSettings() below — no render code changes.
//
// The screen follows ocd's settings-dialog style: sections, values
// that cycle with Enter, and a description of the selected row at
// the bottom. Esc goes back to the base /settings dialog.

// defaultAdvancedSettings is the registry of the extended screen's
// options, in display order.
func defaultAdvancedSettings() []setting {
	return []setting{
		{"Permissions", "Permissions mode", []string{permAsk, permFull}, 0, "Ask first, or full access: read, write, cd, run commands"},
		{"Advanced", "Max steps", maxStepsValues, 2, "Maximum tool rounds per turn before the model summarizes in text"},
	}
}

// advancedSettingsFor builds the registry with the Permissions
// mode row set to mode (loaded from settings.json) and the Max
// steps row set to maxSteps.
func advancedSettingsFor(mode string, maxSteps int) []setting {
	settings := defaultAdvancedSettings()
	for i := range settings {
		if settings[i].title == "Permissions mode" {
			for j, v := range settings[i].values {
				if v == mode {
					settings[i].idx = j
					break
				}
			}
		}
		if settings[i].title == "Max steps" {
			settings[i].values, settings[i].idx = maxStepsRowValues(maxSteps)
		}
	}
	return settings
}

// maxStepsRowValues returns the Max steps row's cycle values with
// n inserted (numerically sorted) when it is not one of them, and
// n's index — so a value hand-edited into settings.json still
// shows honestly on the row instead of displaying a different
// cycle value while the loop uses the stored one.
func maxStepsRowValues(n int) ([]string, int) {
	n = clampMaxSteps(n)
	want := strconv.Itoa(n)
	for i, v := range maxStepsValues {
		if v == want {
			return maxStepsValues, i
		}
	}
	vals := append(append([]string{}, maxStepsValues...), want)
	sort.Slice(vals, func(i, j int) bool {
		a, _ := strconv.Atoi(vals[i])
		b, _ := strconv.Atoi(vals[j])
		return a < b
	})
	for i, v := range vals {
		if v == want {
			return vals, i
		}
	}
	return vals, 0
}

// selectedAdvancedSetting returns the advanced setting under the
// dialog selection (like selectedSetting for the base dialog).
func (m *Model) selectedAdvancedSetting() *setting {
	if m.dialog.kind != dialogAdvancedSettings {
		return nil
	}
	q := strings.ToLower(m.dialog.filter)
	var visible []*setting
	for i := range m.advancedSettings {
		if q != "" && !strings.Contains(strings.ToLower(m.advancedSettings[i].title), q) {
			continue
		}
		visible = append(visible, &m.advancedSettings[i])
	}
	if m.dialog.sel < 0 || m.dialog.sel >= len(visible) {
		return nil
	}
	return visible[m.dialog.sel]
}

// syncAdvancedPermissionsRow sets the Advanced screen's
// Permissions mode row to m.permMode.
func (m *Model) syncAdvancedPermissionsRow() {
	for i := range m.advancedSettings {
		if m.advancedSettings[i].title == "Permissions mode" {
			for j, v := range m.advancedSettings[i].values {
				if v == m.permMode {
					m.advancedSettings[i].idx = j
					break
				}
			}
		}
	}
}

// setMaxSteps applies a round cap: the Advanced screen's Max
// steps row follows it, and the choice persists in settings.json.
// The next turn's loop reads it (loadMaxSteps).
func (m *Model) setMaxSteps(n int) {
	n = clampMaxSteps(n)
	for i := range m.advancedSettings {
		if m.advancedSettings[i].title == "Max steps" {
			m.advancedSettings[i].values, m.advancedSettings[i].idx = maxStepsRowValues(n)
		}
	}
	saveMaxSteps(n)
}

// setPermissionsMode applies a permissions mode: both registries
// (the base /settings Permissions row and the Advanced screen's
// Permissions mode row) follow it, and the choice persists in
// settings.json.
func (m *Model) setPermissionsMode(mode string) {
	if mode != permAsk && mode != permFull {
		mode = permAsk
	}
	m.permMode = mode
	m.syncAdvancedPermissionsRow()
	m.syncSettingsPermissionsRow()
	savePermissionsMode(mode)
}
