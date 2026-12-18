package mcpserver

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// The MCP server's preferences screen (/settings -> Advanced ->
// Modules -> MCP server), through the generic SettingsModule
// seam: this module declares the rows and persists its own
// mcpServer key in settings.json (config.go); the TUI renders
// and dispatches without knowing what a row means. Deleting
// the module deletes the section with it.
//
// When changes apply is declared row by row, never discovered:
// port and public tunnel are read only at Start, so while the
// server runs with different saved values their rows say
// "applies on restart" and the section note summarizes it, with
// Restart MCP server on the same screen to apply them. The
// idle timeout applies live (the running server's copy is
// updated on save). Enabled is a host row; while disabled the
// preferences stay editable but Connection URL refuses to
// start a server the user disabled.

var _ module.SettingsModule = (*Module)(nil)

// Row ids of the preferences screen (opaque to the TUI).
const (
	rowStatus     = "status"
	rowConnection = "connection"
	rowTunnel     = "tunnel"
	rowPort       = "port"
	rowAgents     = "agents"
	rowRegenerate = "regenerate-pin"
	rowIdle       = "idle"
	rowRestart    = "restart"
	rowStop       = "stop"
)

// idleChoices are the Idle timeout cycle values, in seconds;
// 0 is "never". A hand-edited value outside the list is
// inserted into the cycle (idleRowValues), so the row shows
// the stored value honestly instead of a different one.
var idleChoices = []int{30, 60, 300, 900, 0}

func idleLabel(seconds int) string {
	switch {
	case seconds == 0:
		return "never"
	case seconds > 60 && seconds%60 == 0:
		return fmt.Sprintf("%dm", seconds/60)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}

// idleRowValues returns the cycle labels with seconds inserted
// (by duration, "never" last) when it is not already a choice.
func idleRowValues(seconds int) []string {
	vals := append([]int(nil), idleChoices...)
	found := false
	for _, v := range vals {
		if v == seconds {
			found = true
		}
	}
	if !found {
		vals = append(vals, seconds)
		sort.Slice(vals, func(i, j int) bool {
			// 0 ("never") sorts last, not first.
			a, b := vals[i], vals[j]
			if a == 0 {
				return false
			}
			if b == 0 {
				return true
			}
			return a < b
		})
	}
	labels := make([]string, len(vals))
	for i, v := range vals {
		labels[i] = idleLabel(v)
	}
	return labels
}

// idleSecondsForLabel is the reverse of idleLabel for the
// cycle values the row can send back.
func idleSecondsForLabel(label string) (int, bool) {
	for _, v := range idleChoices {
		if idleLabel(v) == label {
			return v, true
		}
	}
	if strings.HasSuffix(label, "m") {
		if n, err := strconv.Atoi(strings.TrimSuffix(label, "m")); err == nil && n > 0 {
			return n * 60, true
		}
	}
	if strings.HasSuffix(label, "s") {
		if n, err := strconv.Atoi(strings.TrimSuffix(label, "s")); err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// publicHost is the tunnel host of a public URL, for the
// Connection URL row's detail (host only, never the token).
func publicHost(publicURL string) string {
	host := strings.TrimPrefix(publicURL, "https://")
	host = strings.TrimPrefix(host, "http://")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	return host
}

// Settings declares the preferences rows from the saved config
// and the live server state. A config error (an invalid port
// hand-edited into settings.json) does not hide the screen:
// the rows still render from what was read and the note says
// what is wrong, so the value can be fixed here.
func (m *Module) Settings(opts module.StartOptions) (module.SettingsSection, error) {
	cfg, cfgErr := loadConfig(opts.ConfigDir)
	st := m.Status()
	section := module.SettingsSection{Title: ModuleName}
	if cfgErr != nil {
		section.Note = cfgErr.Error()
	}

	statusDetail := "stopped"
	statusDesc := "The server is stopped. Connection URL below starts it, like /start-mcp."
	if st.Running {
		statusDetail = fmt.Sprintf("running · %s · %d clients", st.Address, st.Clients)
		if st.Clients == 1 {
			statusDetail = fmt.Sprintf("running · %s · 1 client", st.Address)
		}
		statusDesc = "FULL ACCESS: anyone with the URL and token can call harness tools directly and queue tasks — no permission prompts; deny rules still apply."
	}
	section.Rows = append(section.Rows, module.SettingRow{
		ID: rowStatus, Label: "Status", Kind: module.SettingInfo,
		Detail: statusDetail, Description: statusDesc,
	})

	connDetail := "stopped"
	connDesc := "Enter starts the server and opens the connection dialog with the URL to paste into a web client."
	if st.Running {
		connDetail = "local only"
		if host := publicHost(st.PublicURL); host != "" {
			connDetail = host
		}
		connDesc = "Enter opens the connection dialog with the current URL (Copy link). The token URL is a password."
	}
	if opts.ModuleDisabled {
		connDesc = "The module is disabled: enable it above before starting the server."
	}
	section.Rows = append(section.Rows, module.SettingRow{
		ID: rowConnection, Label: "Connection URL", Kind: module.SettingAction,
		Detail: connDetail, Description: connDesc,
	})

	// Network rows: saved vs running. A difference while running
	// is declared on the row and summarized in the note.
	restartPending := false
	var running serverConfig
	if st.Running {
		m.mu.Lock()
		if m.server != nil {
			running = m.server.configSnapshot()
		}
		m.mu.Unlock()
	}
	tunnelRow := module.SettingRow{
		ID: rowTunnel, Section: "Connection", Label: "Public tunnel (Gradio)",
		Kind: module.SettingToggle, Value: onOff(cfg.Tunnel),
		Description: "Temporary public https URL for web clients. Off: loopback only — point your own tunnel (e.g. Cloudflare) at the local port.",
	}
	if st.Running && cfg.Tunnel != running.Tunnel {
		tunnelRow.Detail = tunnelRow.Value + " · applies on restart"
		restartPending = true
	}
	section.Rows = append(section.Rows, tunnelRow)

	portRow := module.SettingRow{
		ID: rowPort, Section: "Connection", Label: "Port",
		Kind: module.SettingText, Value: strconv.Itoa(cfg.Port),
		Description: "Loopback port to listen on. 0 asks the OS for an ephemeral port; a taken port falls back to ephemeral and says so.",
	}
	if st.Running && cfg.Port != running.Port {
		portRow.Detail = portRow.Value + " · applies on restart"
		restartPending = true
	}
	section.Rows = append(section.Rows, portRow)

	// Linked agents: the persisted registry joined with live
	// connections (agents.go), readable with the server
	// stopped. A damaged registry is declared on the row and
	// in the note, never hidden and never overwritten.
	agentsRow := module.SettingRow{
		ID: rowAgents, Section: "Agents", Label: "Linked agents",
		Kind:        module.SettingList,
		Description: "Created clients (own PIN, made in /login-mcp) and agents linked by connecting with the global token, like /login lists providers: connected or last seen, their tabs, Enter renames (a taken name asks Enter again to replace it), c on a created client shows its connection URL, ctrl+d deletes/forgets (a created delete revokes its PIN).",
	}
	if views, _, err := m.agentsView(opts); err != nil {
		agentsRow.Detail = "unavailable"
		agentsRow.Description = "Could not read the linked agents: " + err.Error()
		if section.Note == "" {
			section.Note = err.Error()
		} else {
			section.Note += " · " + err.Error()
		}
	} else {
		agentsRow.Detail = linkedSummary(views)
	}
	section.Rows = append(section.Rows, agentsRow)

	// Regenerate PIN: the global token, two-step confirmed by
	// the TUI (first Enter arms, second executes). Always
	// present — rotating while stopped mints the token for
	// the next start, and a disabled module's credential is
	// still manageable.
	section.Rows = append(section.Rows, module.SettingRow{
		ID: rowRegenerate, Section: "Agents", Label: "Regenerate PIN",
		Kind: module.SettingAction, Detail: "global token",
		Description:        "Mint a new global token. Clients using the old global URL disconnect and must reconnect with the new URL; created clients keep their PINs. Works while stopped too.",
		Confirm:            true,
		ConfirmLabel:       "Press Enter again to regenerate PIN",
		ConfirmDescription: "Every client connected with the global token will be disconnected and must use the new URL. Created clients and their PINs are unaffected.",
	})

	idleSeconds := int(cfg.IdleAfter / time.Second)
	section.Rows = append(section.Rows, module.SettingRow{
		ID: rowIdle, Section: "Server", Label: "Idle timeout",
		Kind: module.SettingChoice, Value: idleLabel(idleSeconds),
		Values:      idleRowValues(idleSeconds),
		Description: "Without a task or request for this long, the status strip row goes static; the server keeps listening. Applies at once.",
	})

	if st.Running {
		section.Rows = append(section.Rows,
			module.SettingRow{
				ID: rowRestart, Section: "Server", Label: "Restart MCP server",
				Kind:        module.SettingAction,
				Description: "Stop and start again with the saved preferences, applying port/tunnel changes. Connected clients must reconnect; the tunnel URL changes.",
			},
			module.SettingRow{
				ID: rowStop, Section: "Server", Label: "Stop MCP server",
				Kind:        module.SettingAction,
				Description: "Stop the server and cancel its queued/running remote tasks, like /stop-mcp. Project tunnels keep running.",
			},
		)
	}
	if restartPending && section.Note == "" {
		section.Note = "Running — changes apply after restart"
	}
	return section, nil
}

// sectionResult is a refreshed section for the TUI to redraw.
func (m *Module) sectionResult(opts module.StartOptions) *module.SettingsSection {
	section, _ := m.Settings(opts)
	return &section
}

// savePreference loads the saved config, applies one edit and
// persists it (config.go). The running server is untouched
// except for the idle timeout, which applies live.
func (m *Module) savePreference(opts module.StartOptions, edit func(*serverConfig)) error {
	// A validation error from loadConfig (a hand-edited port
	// out of range) must not block the edit that fixes it:
	// cfg carries what was read, the edit applies on top, and
	// saveConfig still refuses a damaged document.
	cfg, _ := loadConfig(opts.ConfigDir)
	edit(&cfg)
	if err := saveConfig(opts.ConfigDir, cfg); err != nil {
		return err
	}
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	if srv != nil {
		srv.setIdleAfter(cfg.IdleAfter)
	}
	return nil
}

// SettingAction runs one preferences edit/action. confirmed
// is the second Enter of a Confirm row (Regenerate PIN) or an
// armed text-prompt confirmation; an unconfirmed Regenerate
// PIN dispatch never rotates.
func (m *Module) SettingAction(ctx context.Context, host module.TaskHost, opts module.StartOptions, rowID, value string, confirmed bool) (module.SettingsResult, error) {
	switch rowID {
	case rowTunnel:
		if value != "on" && value != "off" {
			return module.SettingsResult{}, fmt.Errorf("public tunnel value %q is not on/off", value)
		}
		if err := m.savePreference(opts, func(cfg *serverConfig) { cfg.Tunnel = value == "on" }); err != nil {
			return module.SettingsResult{}, err
		}
		return module.SettingsResult{Section: m.sectionResult(opts)}, nil
	case rowPort:
		port, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || port < 0 || port > 65535 {
			// The prompt stays open with the error; nothing
			// was persisted.
			return module.SettingsResult{
				Section: m.sectionResult(opts),
				Prompt: &module.TextPrompt{
					Title: "Port", Initial: value, RowID: rowPort,
					Error: "Port must be a number from 0 to 65535 (0 = ephemeral).",
				},
			}, nil
		}
		if err := m.savePreference(opts, func(cfg *serverConfig) { cfg.Port = port }); err != nil {
			return module.SettingsResult{}, err
		}
		return module.SettingsResult{Section: m.sectionResult(opts)}, nil
	case rowIdle:
		seconds, ok := idleSecondsForLabel(value)
		if !ok {
			return module.SettingsResult{}, fmt.Errorf("idle timeout value %q is not a choice", value)
		}
		if err := m.savePreference(opts, func(cfg *serverConfig) {
			cfg.IdleAfter = time.Duration(seconds) * time.Second
		}); err != nil {
			return module.SettingsResult{}, err
		}
		result := module.SettingsResult{Section: m.sectionResult(opts)}
		if st := m.Status(); st.Running {
			result.Status = &st
		}
		return result, nil
	case rowConnection:
		if opts.ModuleDisabled {
			return module.SettingsResult{
				Section: m.sectionResult(opts),
				Message: "MCP server module is disabled — enable it in its settings screen first.",
			}, nil
		}
		wasRunning := m.Status().Running
		info, err := m.Start(host, opts)
		if err != nil {
			return module.SettingsResult{
				Section: m.sectionResult(opts),
				Message: "MCP server could not start: " + err.Error(),
			}, nil
		}
		m.mu.Lock()
		srv := m.server
		m.mu.Unlock()
		var dialog *module.CommandDialog
		if srv != nil {
			srv.noteShownDialog("")
			dialog = srv.startDialog()
		} else {
			dialog = &module.CommandDialog{
				ID:       "mcp-server",
				Title:    "MCP server",
				Lines:    []string{"Local URL · global token:", info.TokenURL, "", fullAccessLine},
				CopyText: info.TokenURL,
			}
		}
		st := m.Status()
		result := module.SettingsResult{
			Section: m.sectionResult(opts),
			Dialog:  dialog,
			Status:  &st,
		}
		if !wasRunning {
			result.Message = "MCP server running at " + info.URL
			if info.PublicURL != "" {
				result.Message = "MCP server running at " + info.PublicURL
			}
		}
		return result, nil
	case rowAgents:
		dialog, err := m.agentsListDialog(opts)
		if err != nil {
			return module.SettingsResult{
				Section: m.sectionResult(opts),
				Message: "Linked agents unavailable: " + err.Error(),
			}, nil
		}
		return module.SettingsResult{
			Section: m.sectionResult(opts),
			List:    dialog,
		}, nil
	case rowRegenerate:
		if !confirmed {
			// The TUI arms without dispatching; this is
			// the module-side guard.
			return module.SettingsResult{Section: m.sectionResult(opts)}, nil
		}
		dialog, status, migrations, note, err := m.rotateGlobalPIN(opts)
		if err != nil {
			return module.SettingsResult{
				Section: m.sectionResult(opts),
				Message: "PIN could not be regenerated: " + err.Error(),
			}, nil
		}
		section := m.sectionResult(opts)
		if note != "" {
			if section.Note == "" {
				section.Note = note
			} else {
				section.Note += " · " + note
			}
		}
		return module.SettingsResult{
			Section:          section,
			Dialog:           dialog,
			Status:           status,
			ClientMigrations: migrations,
			Trace:            rotationTrace,
			TraceActor:       module.ClientInfo{Name: "user"},
		}, nil
	case rowRestart:
		if opts.ModuleDisabled {
			return module.SettingsResult{
				Section: m.sectionResult(opts),
				Message: "MCP server module is disabled — enable it in its settings screen first.",
			}, nil
		}
		if err := m.Stop(ctx); err != nil {
			return module.SettingsResult{}, err
		}
		info, err := m.Start(host, opts)
		if err != nil {
			// Never "applied" halfway: the server is stopped
			// and the message says so.
			st := module.ServerStatus{}
			return module.SettingsResult{
				Section: m.sectionResult(opts),
				Status:  &st,
				Message: "MCP server stopped — restart failed: " + err.Error(),
			}, nil
		}
		st := m.Status()
		message := "MCP server restarted at " + info.URL
		if info.PublicURL != "" {
			message = "MCP server restarted at " + info.PublicURL
		}
		return module.SettingsResult{
			Section: m.sectionResult(opts),
			Status:  &st,
			Message: message,
		}, nil
	case rowStop:
		if err := m.Stop(ctx); err != nil {
			return module.SettingsResult{}, err
		}
		st := module.ServerStatus{}
		return module.SettingsResult{
			Section: m.sectionResult(opts),
			Status:  &st,
			Message: "MCP server stopped.",
		}, nil
	}
	return module.SettingsResult{}, fmt.Errorf("unknown MCP server setting %q", rowID)
}
