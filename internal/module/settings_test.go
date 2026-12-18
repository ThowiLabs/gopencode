package module_test

import (
	"context"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// stubSettingsModule is a module with preferences, used to
// prove Registry.SettingsModules picks exactly the modules
// that declare rows.
type stubSettingsModule struct{ id string }

func (s stubSettingsModule) ID() string      { return s.id }
func (s stubSettingsModule) Name() string    { return "Stub Settings" }
func (s stubSettingsModule) Version() string { return "0.1-test" }
func (s stubSettingsModule) Settings(opts module.StartOptions) (module.SettingsSection, error) {
	return module.SettingsSection{Title: "Stub Settings"}, nil
}
func (s stubSettingsModule) SettingAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, rowID, value string, confirmed bool) (module.SettingsResult, error) {
	return module.SettingsResult{}, nil
}

func TestRegistrySettingsModules(t *testing.T) {
	reg := module.NewRegistry()
	if err := reg.Register(stubProvider{}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(stubSettingsModule{id: "prefs"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(stubServer{id: "srv", command: "start-srv"}); err != nil {
		t.Fatal(err)
	}
	got := reg.SettingsModules()
	if len(got) != 1 || got[0].ID() != "prefs" {
		t.Fatalf("SettingsModules() = %v, want only prefs", got)
	}
}
