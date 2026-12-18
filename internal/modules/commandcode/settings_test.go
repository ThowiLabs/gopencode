package commandcode

// Tests for the preferences screen (settings.go): the rows the
// module declares, persistence into the commandcode block
// (unknown keys survive, defaults remove the block, a damaged
// document is an error), CMD_ZDR=1 forcing, and the transport
// reading the module's own key from TransportOpts.ConfigDir.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func TestCommandCodeSettingsPersistence(t *testing.T) {
	dir := t.TempDir()
	if zdr, effort := loadSettings(dir); zdr || effort != "" {
		t.Errorf("loadSettings() = %v %q, want false \"\"", zdr, effort)
	}
	// An unrelated key and an unknown key inside the block
	// survive a save.
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"futureOpt":true,"commandcode":{"future":1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveSettings(dir, true, "high"); err != nil {
		t.Fatal(err)
	}
	if zdr, effort := loadSettings(dir); !zdr || effort != "high" {
		t.Errorf("loadSettings() = %v %q, want true \"high\"", zdr, effort)
	}
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["futureOpt"] != true {
		t.Error("unknown top-level key did not survive")
	}
	if block, _ := doc["commandcode"].(map[string]any); block["future"] != float64(1) {
		t.Errorf("commandcode block = %v, want the unknown key kept", block)
	}
	// An invalid effort is dropped instead of persisted, and
	// the default pair removes the module's keys.
	if err := saveSettings(dir, false, "ultra"); err != nil {
		t.Fatal(err)
	}
	if _, effort := loadSettings(dir); effort != "" {
		t.Errorf("effort = %q after \"ultra\", want \"\"", effort)
	}
	data, err = os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	block, _ := doc["commandcode"].(map[string]any)
	if _, ok := block["zdr"]; ok {
		t.Error("zdr key kept at the default")
	}
	if _, ok := block["effort"]; ok {
		t.Error("effort key kept at the default")
	}
	// A damaged document is an error, never overwritten.
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"commandcode":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveSettings(dir, true, ""); err == nil {
		t.Fatal("saving over a damaged settings.json succeeded, want an error")
	}
}

func TestCommandCodeSettingsRowsAndActions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CMD_ZDR", "")
	p := Provider{}
	opts := module.StartOptions{ConfigDir: dir}
	section, err := p.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if section.Title != "Command Code" || len(section.Rows) != 2 {
		t.Fatalf("section = %+v, want Command Code with 2 rows", section)
	}
	if section.Rows[0].ID != rowZDR || section.Rows[0].Kind != module.SettingToggle || section.Rows[0].Value != "off" {
		t.Errorf("zdr row = %+v, want toggle off", section.Rows[0])
	}
	if section.Rows[1].ID != rowEffort || section.Rows[1].Kind != module.SettingChoice || section.Rows[1].Value != "default" {
		t.Errorf("effort row = %+v, want choice default", section.Rows[1])
	}
	result, err := p.SettingAction(context.Background(), nil, opts, rowZDR, "on", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Section == nil || result.Section.Rows[0].Value != "on" {
		t.Errorf("section after toggle = %+v, want zdr on", result.Section)
	}
	if _, err := p.SettingAction(context.Background(), nil, opts, rowEffort, "low", false); err != nil {
		t.Fatal(err)
	}
	if zdr, effort := loadSettings(dir); !zdr || effort != "low" {
		t.Errorf("persisted = %v %q, want true \"low\"", zdr, effort)
	}
	if _, err := p.SettingAction(context.Background(), nil, opts, rowEffort, "ultra", false); err == nil {
		t.Error("invalid effort accepted, want an error")
	}
	if _, err := p.SettingAction(context.Background(), nil, opts, "nope", "", false); err == nil {
		t.Error("unknown row accepted, want an error")
	}
}

// TestCommandCodeZDRFromEnv: CMD_ZDR=1 forces ZDR on (only
// "1"), the row declares it, and a transport built with the
// config dir carries it.
func TestCommandCodeZDRFromEnv(t *testing.T) {
	dir := t.TempDir()
	p := Provider{}
	opts := module.StartOptions{ConfigDir: dir}
	t.Setenv("CMD_ZDR", "1")
	section, err := p.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if section.Rows[0].Value != "on" || section.Rows[0].Detail != "on · CMD_ZDR=1" {
		t.Errorf("zdr row with CMD_ZDR=1 = %+v, want on declared as forced", section.Rows[0])
	}
	tr, err := p.NewTransport("user_test", module.TransportOpts{ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if rt, ok := tr.(*routingTransport); !ok || !rt.zdr {
		t.Errorf("transport zdr = %v, want on from CMD_ZDR=1", tr)
	}
	t.Setenv("CMD_ZDR", "yes")
	section, err = p.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if section.Rows[0].Value != "off" {
		t.Errorf("zdr row with CMD_ZDR=yes = %+v, want off (only \"1\" turns it on)", section.Rows[0])
	}
}

// TestCommandCodeTransportReadsSavedSettings: with a config
// dir, the transport takes ZDR/effort from the saved
// commandcode block, not from the opts the TUI passed.
func TestCommandCodeTransportReadsSavedSettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CMD_ZDR", "")
	if err := saveSettings(dir, true, "high"); err != nil {
		t.Fatal(err)
	}
	tr, err := Provider{}.NewTransport("user_test", module.TransportOpts{ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	rt, ok := tr.(*routingTransport)
	if !ok {
		t.Fatalf("transport = %T, want *routingTransport", tr)
	}
	if !rt.zdr || rt.effort != "high" {
		t.Errorf("transport zdr/effort = %v %q, want true \"high\" from settings.json", rt.zdr, rt.effort)
	}
}
