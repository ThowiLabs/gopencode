package mcpserver

import (
	"fmt"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// /login-mcp: the MCP clients list, borrowed from /login's
// provider list (add / edit / delete) but for the clients
// that connect to gopencode — ChatGPT web, Claude web, Muse
// web — not for providers. It lists the one registry
// (agents.go): created clients (own PIN, made here) and
// auto-linked agents (global token, linked by connecting),
// distinguishable on every row. Add MCP client prompts for a
// name, generates the client's PIN, starts the server when
// stopped and shows the connection dialog with the URL
// carrying that PIN; Enter edits a name (duplicate names arm
// the two-Enter replace, exactly like the settings list —
// one shared implementation); c on a created client shows
// its connection URL again; ctrl+d/x deletes/forgets in two
// steps (a created delete revokes the PIN at once, tabs and
// tasks stay). Opening the list never starts the server.

const loginMCPCommand = "login-mcp"

// runLoginMCP opens the MCP clients list.
func (m *Module) runLoginMCP(opts module.StartOptions, args []string) (module.CommandResult, error) {
	if len(args) > 0 {
		return module.CommandResult{}, fmt.Errorf("/login-mcp takes no arguments")
	}
	dialog, err := m.clientsListDialog(opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	return module.CommandResult{List: dialog}, nil
}

// addClient applies the Add prompt's submit: validate the
// name, create the client with its PIN (a held name arms the
// two-Enter replace and creates nothing yet), start the
// server when stopped, and show the connection dialog over
// the refreshed list. A server that fails to start does not
// un-create the client: the list returns with the failure
// named, and c on the client retries.
func (m *Module) addClient(host module.TaskHost, opts module.StartOptions, value string, confirmed bool) (module.CommandResult, error) {
	name, err := parseCustomName(value)
	if err == nil && name == "" {
		err = fmt.Errorf("Name must not be empty.")
	}
	if err != nil {
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Add MCP client", Initial: value, RowID: "add-client",
			Error: err.Error(),
		}}, nil
	}
	store, err := m.agentsStore(opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	out, err := store.CreateClient(name, confirmed, time.Now())
	if err != nil {
		return module.CommandResult{}, err
	}
	if out.duplicate != nil {
		return module.CommandResult{Prompt: &module.TextPrompt{
			Title: "Add MCP client", Initial: value, RowID: "add-client",
			Note:    duplicateNameNote(name, *out.duplicate),
			Confirm: true,
		}}, nil
	}
	message := "Created MCP client " + out.agent.displayName() + " with its own PIN."
	if out.displaced != nil && out.displacedDeleted && out.displaced.created() {
		message += " Created client " + out.displaced.displayName() + " was deleted and its PIN no longer works."
	} else if out.displaced != nil && out.displacedDeleted {
		message += " Linked agent " + out.displaced.displayName() + " was forgotten."
	} else if out.displaced != nil {
		message += fmt.Sprintf(" %s lost the name and shows as %s again.",
			out.displaced.ReportedName, out.displaced.displayName())
		m.refreshLiveClientNames(*out.displaced)
	}
	return m.clientDialogResult(host, opts, listLoginMCP, out.agent, message)
}

// clientURLResult is c on a created client: its connection
// dialog again, starting the server first when stopped. A
// disabled module (the settings list stays editable while
// disabled) refuses to start a server the user disabled.
func (m *Module) clientURLResult(host module.TaskHost, opts module.StartOptions, variant, rowID string) (module.CommandResult, error) {
	store, err := m.agentsStore(opts)
	if err != nil {
		return module.CommandResult{}, err
	}
	rec, found := store.Agent(rowID)
	if !found || !rec.created() {
		dialog, err := m.registryListDialog(opts, variant)
		if err != nil {
			return module.CommandResult{}, err
		}
		return module.CommandResult{
			List:    dialog,
			Message: "That created client is no longer in the registry.",
		}, nil
	}
	return m.clientDialogResult(host, opts, variant, rec, "")
}

// clientDialogResult starts the server when stopped and
// answers with the client's connection dialog over the
// refreshed list (Esc returns to it), the new status for the
// strip, and message in the transcript. When the server
// cannot start — or the module is disabled — the list alone
// returns with the reason named; the client and its PIN
// exist either way.
func (m *Module) clientDialogResult(host module.TaskHost, opts module.StartOptions, variant string, rec agentRecord, message string) (module.CommandResult, error) {
	list, err := m.registryListDialog(opts, variant)
	if err != nil {
		return module.CommandResult{}, err
	}
	list.SelectedID = rec.ID
	if opts.ModuleDisabled {
		if message != "" {
			message += " "
		}
		return module.CommandResult{
			List:    list,
			Message: message + "MCP server module is disabled — enable it in its settings screen to start the server.",
		}, nil
	}
	wasRunning := m.Status().Running
	if _, err := m.Start(host, opts); err != nil {
		if message != "" {
			message += " "
		}
		return module.CommandResult{
			List:    list,
			Message: message + "MCP server could not start: " + err.Error(),
		}, nil
	}
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()
	if srv == nil {
		return module.CommandResult{List: list, Message: message}, nil
	}
	// The registry may have moved since rec was read (a
	// rename in between): show the current entry.
	if current, found := srv.store.Agent(rec.ID); found {
		rec = current
	}
	// This client's dialog is the one a tunnel-state refresh
	// must rebuild (the public URL lands in it live).
	srv.noteShownDialog(rec.ID)
	st := m.Status()
	result := module.CommandResult{
		Dialog:  srv.clientDialog(rec),
		List:    list,
		Status:  &st,
		Message: message,
	}
	if !wasRunning && result.Message == "" {
		result.Message = "MCP server running at " + st.URL
		if st.PublicURL != "" {
			result.Message = "MCP server running at " + st.PublicURL
		}
	}
	return result, nil
}
