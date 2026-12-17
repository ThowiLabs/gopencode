package module_test

import (
	"context"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/openai"
)

// stubProvider is the phase-1 example module: a provider module
// with two models, used to prove the registry and the listing
// machinery without a real module (CommandCode arrives in phase
// 2). It lives only in tests — no fake module ships in the
// binary.
type stubProvider struct{}

func (stubProvider) ID() string      { return "stub" }
func (stubProvider) Name() string    { return "Stub" }
func (stubProvider) Version() string { return "0.1-test" }
func (stubProvider) Models() []module.ModelInfo {
	return []module.ModelInfo{
		{ID: "stub/small", Name: "Stub Small", ContextWindow: 8192, MaxOutput: 1024, ToolCall: true},
		{ID: "stub/big", Name: "Stub Big", ContextWindow: 262144, MaxOutput: 65536, Free: true},
	}
}
func (stubProvider) Transport() string { return "stub-wire" }
func (stubProvider) NewTransport(apiKey string, opts module.TransportOpts) (module.ChatTransport, error) {
	return openai.NewClient("http://127.0.0.1:9", apiKey), nil
}
func (stubProvider) AuthMethods() []module.AuthMethod {
	return []module.AuthMethod{{ID: "env", Label: "Environment variable STUB_API_KEY", EnvVar: "STUB_API_KEY"}}
}

func TestRegistryRegisterAndLookup(t *testing.T) {
	reg := module.NewRegistry()
	if err := reg.Register(stubProvider{}); err != nil {
		t.Fatalf("Register stub: %v", err)
	}
	if got := len(reg.All()); got != 1 {
		t.Fatalf("All() = %d modules, want 1", got)
	}
	p, ok := reg.Provider("stub")
	if !ok {
		t.Fatal("Provider(\"stub\") not found")
	}
	if p.Name() != "Stub" || p.Version() != "0.1-test" {
		t.Fatalf("provider = %s %s, want Stub 0.1-test", p.Name(), p.Version())
	}
	if got := len(p.Models()); got != 2 {
		t.Fatalf("Models() = %d, want 2", got)
	}
	if _, ok := reg.Provider("missing"); ok {
		t.Fatal("Provider(\"missing\") found, want not found")
	}
	if got := len(reg.Providers()); got != 1 {
		t.Fatalf("Providers() = %d, want 1", got)
	}
}

func TestRegistryRejectsInvalid(t *testing.T) {
	reg := module.NewRegistry()
	if err := reg.Register(nil); err == nil {
		t.Error("Register(nil) accepted, want an error")
	}
	if err := reg.Register(emptyIDModule{}); err == nil {
		t.Error("Register with empty id accepted, want an error")
	}
	if err := reg.Register(stubProvider{}); err != nil {
		t.Fatalf("Register stub: %v", err)
	}
	if err := reg.Register(stubProvider{}); err == nil {
		t.Error("Register duplicate id accepted, want an error")
	}
	if got := len(reg.All()); got != 1 {
		t.Fatalf("All() = %d modules after rejected registers, want 1", got)
	}
}

type emptyIDModule struct{}

func (emptyIDModule) ID() string      { return "" }
func (emptyIDModule) Name() string    { return "Empty" }
func (emptyIDModule) Version() string { return "0" }

// stubServer is a command+server module: the non-provider shape
// the host interface exists for. It opens no socket.
type stubServer struct{ id, command string }

func (s stubServer) ID() string      { return s.id }
func (s stubServer) Name() string    { return "Stub Server" }
func (s stubServer) Version() string { return "0.1-test" }
func (s stubServer) Commands() []module.CommandInfo {
	return []module.CommandInfo{{Name: s.command, Description: "Start the stub"}}
}
func (s stubServer) RunCommand(ctx context.Context, host module.TaskHost, opts module.StartOptions, name string, args []string) (module.CommandResult, error) {
	return module.CommandResult{Message: "stub"}, nil
}
func (s stubServer) Start(host module.TaskHost, opts module.StartOptions) (module.ServerInfo, error) {
	return module.ServerInfo{}, nil
}
func (s stubServer) Stop(ctx context.Context) error { return nil }
func (s stubServer) Status() module.ServerStatus    { return module.ServerStatus{} }

func TestRegistryCommandAndServerModules(t *testing.T) {
	reg := module.NewRegistry()
	if err := reg.Register(stubProvider{}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(stubServer{id: "srv", command: "start-srv"}); err != nil {
		t.Fatal(err)
	}
	if m, ok := reg.Module("srv"); !ok || m.Name() != "Stub Server" {
		t.Fatalf("Module(srv) = %v, %v", m, ok)
	}
	if _, ok := reg.Module("missing"); ok {
		t.Fatal("Module(missing) found, want not found")
	}
	if got := reg.CommandModules(); len(got) != 1 || got[0].ID() != "srv" {
		t.Fatalf("CommandModules() = %v, want only srv", got)
	}
	if got := reg.ServerModules(); len(got) != 1 || got[0].ID() != "srv" {
		t.Fatalf("ServerModules() = %v, want only srv", got)
	}
	// Providers still list only provider modules: a server module
	// never becomes a model provider.
	if got := reg.Providers(); len(got) != 1 || got[0].ID() != "stub" {
		t.Fatalf("Providers() = %v, want only stub", got)
	}
}

func TestRegistryRejectsBadCommands(t *testing.T) {
	reg := module.NewRegistry()
	for _, cmd := range []string{"", "/start", "two words", "tab\tname"} {
		if err := reg.Register(stubServer{id: "bad", command: cmd}); err == nil {
			t.Errorf("Register command %q accepted, want an error", cmd)
		}
	}
	if err := reg.Register(stubServer{id: "one", command: "start-x"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(stubServer{id: "two", command: "start-x"}); err == nil {
		t.Fatal("Register duplicate command accepted, want an error")
	}
	if got := len(reg.All()); got != 1 {
		t.Fatalf("All() = %d after rejected registers, want 1", got)
	}
}
