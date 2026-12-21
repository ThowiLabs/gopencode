package tui

// `gopencode providers` subcommands: manage custom providers
// without the TUI, for scripts, tests and CI — add one to
// providers.json, or list what is configured. `add` mirrors
// the /login provider form (name, base URL, API key, context
// window, extra body): it probes the endpoint at once (GET
// {baseURL}/v1/models) and saves the provider with the models
// it reports, like the form does. A probe failure saves
// nothing. `list` prints every configured provider with its
// models, module providers included, so a harness can discover
// what --model/--provider/--base-url may name.
//
// Exit codes: 0 done, 1 the endpoint could not be reached or
// providers.json could not be written, 2 a usage error (a bad
// flag, a missing or invalid field, or a duplicate without
// --force).

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
	"github.com/ThowiLabs/gopencode/internal/modules"
)

const (
	providersExitOK    = 0
	providersExitError = 1
	providersExitUsage = 2
)

const providersUsage = `Usage:
  gopencode providers <command> [flags]

Commands:
  add    add a custom provider to providers.json
  list   print the configured providers and their models

Run "gopencode providers <command> --help" for the command's flags.
`

const providersAddUsage = `Usage:
  gopencode providers add --name <name> --base-url <url> [--api-key <key>] [--ctx-window <n>] [--extra-body <json>] [--force]

Add a custom OpenAI-compatible provider to providers.json: the
endpoint is probed at once (GET {baseURL}/v1/models) and the
provider is saved with the models it reports, like the /login
form. The API key is optional; --ctx-window sets the context
window in tokens (empty = the endpoint decides). --extra-body
sets the request-body overlay (a JSON object, e.g.
{"chat_template_kwargs":{"enable_thinking":false}}); with
--force and no --extra-body, the saved overlay is kept. The
write is atomic and providers.json is kept 0600 (it holds API keys).

A provider with the same name or base URL already saved is an
error unless --force replaces it; a name whose id belongs to a
module provider (e.g. CommandCode) is always refused.

Exit codes:
  0  the provider was added
  1  the endpoint could not be reached, or providers.json could
     not be written
  2  usage error: a missing or invalid flag, or a provider with
     the same name or base URL already exists (use --force to
     replace it)
`

const providersListUsage = `Usage:
  gopencode providers list

Print the configured providers and their models, one provider
per block, models as provider/model. Module providers (e.g.
CommandCode) are listed too, marked as modules.
`

// errProvidersHelp is the parse signal for --help (and -h):
// the caller prints the command's usage on stdout and exits 0.
var errProvidersHelp = errors.New("help requested")

// RunProviders runs the `providers` subcommand: parses the
// command and returns the process exit code.
func RunProviders(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, providersUsage)
		return providersExitUsage
	}
	switch args[0] {
	case "add":
		return runProvidersAdd(args[1:], stdout, stderr)
	case "list":
		return runProvidersList(args[1:], stdout, stderr)
	case "--help", "-h", "help":
		fmt.Fprint(stdout, providersUsage)
		return providersExitOK
	default:
		fmt.Fprintf(stderr, "gopencode: unknown providers command %q\n\n%s", args[0], providersUsage)
		return providersExitUsage
	}
}

// --- add ---------------------------------------------------------------

// providersAddArgs are the parsed `providers add` arguments.
type providersAddArgs struct {
	name         string
	baseURL      string
	apiKey       string
	ctxWindow    int
	extraBody    map[string]json.RawMessage
	extraBodySet bool
	force        bool
}

// parseProvidersAddArgs parses the `providers add` arguments.
// A parse failure is a usage error.
func parseProvidersAddArgs(args []string) (providersAddArgs, error) {
	var out providersAddArgs
	fs := flag.NewFlagSet("providers add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("name", "", "provider name")
	baseURL := fs.String("base-url", "", "base URL of the provider")
	apiKey := fs.String("api-key", "", "API key (may be empty)")
	ctxWindow := fs.String("ctx-window", "", "context window in tokens")
	extraBody := fs.String("extra-body", "", "request-body overlay as a JSON object")
	force := fs.Bool("force", false, "replace a provider with the same name or base URL")
	help := fs.Bool("help", false, "show help")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return out, errProvidersHelp
		}
		return out, err
	}
	if *help {
		return out, errProvidersHelp
	}
	if fs.NArg() > 0 {
		return out, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	out.name = strings.TrimSpace(*name)
	out.baseURL = strings.TrimSpace(*baseURL)
	out.apiKey = *apiKey
	out.force = *force
	if w := strings.TrimSpace(*ctxWindow); w != "" {
		n, err := strconv.Atoi(w)
		if err != nil || n <= 0 {
			return out, fmt.Errorf("invalid --ctx-window %q: must be a number of tokens", *ctxWindow)
		}
		out.ctxWindow = n
	}
	if s := strings.TrimSpace(*extraBody); s != "" {
		eb, err := validateExtraBody([]byte(s))
		if err != nil {
			return out, fmt.Errorf("invalid --extra-body %q: %v", *extraBody, err)
		}
		out.extraBody = eb
		out.extraBodySet = true
	}
	return out, nil
}

// moduleProviderIDs are the ids of the compiled-in module
// providers (CommandCode today): a custom provider may not
// take one, or it would shadow the module in /models.
func moduleProviderIDs() map[string]bool {
	reg := module.NewRegistry()
	modules.RegisterAll(reg)
	ids := map[string]bool{}
	for _, p := range reg.Providers() {
		ids[p.ID()] = true
	}
	return ids
}

// runProvidersAdd validates the arguments, probes the endpoint
// for its model list, and saves the provider.
func runProvidersAdd(args []string, stdout, stderr io.Writer) int {
	opts, err := parseProvidersAddArgs(args)
	if err == errProvidersHelp {
		fmt.Fprint(stdout, providersAddUsage)
		return providersExitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "gopencode: %v\n\n%s", err, providersAddUsage)
		return providersExitUsage
	}
	if err := EnsureConfigDirMigrated(); err != nil {
		fmt.Fprintf(stderr, "gopencode: warning: config could not be migrated to ~/.gopencode: %v (using the old location)\n", err)
	}
	// Validation, same rules as the provider form
	// (customFormSubmit): a name, an http(s) base URL.
	if opts.name == "" {
		fmt.Fprintf(stderr, "gopencode: a provider name is required (--name)\n\n%s", providersAddUsage)
		return providersExitUsage
	}
	if opts.baseURL == "" {
		fmt.Fprintf(stderr, "gopencode: a base URL is required (--base-url)\n\n%s", providersAddUsage)
		return providersExitUsage
	}
	if !strings.HasPrefix(opts.baseURL, "http://") && !strings.HasPrefix(opts.baseURL, "https://") {
		fmt.Fprintf(stderr, "gopencode: base URL must start with http:// or https://\n\n%s", providersAddUsage)
		return providersExitUsage
	}
	id := customProviderID(opts.name)
	if moduleProviderIDs()[id] {
		fmt.Fprintf(stderr, "gopencode: provider id %q belongs to a module provider: pick another name\n\n%s", id, providersAddUsage)
		return providersExitUsage
	}
	providers, loadErr := loadCustomProviders()
	if loadErr != nil {
		// A provider in the file has a bad extraBody: rewriting
		// the file would drop it, so refuse to add anything
		// until the file is fixed.
		fmt.Fprintf(stderr, "gopencode: %v\n", loadErr)
		return providersExitError
	}
	var conflict *customProvider
	for i := range providers {
		if providers[i].ID == id || normalizeBaseURL(providers[i].BaseURL) == normalizeBaseURL(opts.baseURL) {
			conflict = &providers[i]
			break
		}
	}
	if conflict != nil && !opts.force {
		fmt.Fprintf(stderr, "gopencode: provider %q already exists (name %q, base URL %q): use --force to replace it\n", conflict.ID, conflict.Name, conflict.BaseURL)
		return providersExitUsage
	}
	// Probe the endpoint for its model list, like the form's
	// submit: a failure saves nothing, so a mistyped URL never
	// leaves a provider with no models behind.
	infos, err := fetchOpenAIModelsDetailed(opts.baseURL, opts.apiKey)
	if err != nil {
		fmt.Fprintf(stderr, "gopencode: %v\n", err)
		return providersExitError
	}
	p := customProvider{
		ID:            id,
		Name:          opts.name,
		BaseURL:       opts.baseURL,
		APIKey:        opts.apiKey,
		ContextWindow: opts.ctxWindow,
		ExtraBody:     opts.extraBody,
		LastRefresh:   time.Now(),
	}
	for _, info := range infos {
		p.Models = append(p.Models, info.ID)
		if info.Context > 0 {
			if p.ModelCtx == nil {
				p.ModelCtx = map[string]int{}
			}
			p.ModelCtx[info.ID] = info.Context
		}
	}
	nctx, llama := probeServerProps(opts.baseURL, opts.apiKey, modelsRefreshTimeout)
	if nctx > 0 {
		p.ServerCtx = nctx
	}
	if llama != nil {
		p.LlamaCpp = llama
	}
	if conflict != nil {
		// --force: replace the conflicting entry in place,
		// keeping its id (like the TUI edit keeps editID), so
		// favorites, recents and the selected model keep
		// working. Without --extra-body the saved overlay is
		// kept too: a re-add must not silently drop it.
		p.ID = conflict.ID
		if !opts.extraBodySet {
			p.ExtraBody = conflict.ExtraBody
		}
		for i := range providers {
			if providers[i].ID == conflict.ID {
				providers[i] = p
				break
			}
		}
	} else {
		providers = append(providers, p)
	}
	saveCustomProviders(providers)
	// saveCustomProviders reports no error, so read the file
	// back and confirm the provider landed: a failed write
	// must not report success.
	saved, _ := loadCustomProviders()
	found := false
	for _, sp := range saved {
		if sp.ID == p.ID {
			found = true
			break
		}
	}
	if !found {
		fmt.Fprintln(stderr, "gopencode: providers.json could not be written")
		return providersExitError
	}
	fmt.Fprintf(stdout, "Added provider %s (%s) — %s with %d model(s):\n", p.ID, p.Name, p.BaseURL, len(p.Models))
	for _, mid := range p.Models {
		fmt.Fprintf(stdout, "  %s/%s\n", p.ID, mid)
	}
	return providersExitOK
}

// --- list --------------------------------------------------------------

// runProvidersList prints the configured providers and their
// models: custom providers from providers.json plus the
// compiled-in module providers, in the order the TUI shows
// them (New loads both, custom first by name).
func runProvidersList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("providers list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	help := fs.Bool("help", false, "show help")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, providersListUsage)
			return providersExitOK
		}
		fmt.Fprintf(stderr, "gopencode: %v\n\n%s", err, providersListUsage)
		return providersExitUsage
	}
	if *help {
		fmt.Fprint(stdout, providersListUsage)
		return providersExitOK
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "gopencode: unexpected argument %q\n\n%s", fs.Arg(0), providersListUsage)
		return providersExitUsage
	}
	if err := EnsureConfigDirMigrated(); err != nil {
		fmt.Fprintf(stderr, "gopencode: warning: config could not be migrated to ~/.gopencode: %v (using the old location)\n", err)
	}
	m := New(".")
	if err := m.ProvidersLoadError(); err != nil {
		fmt.Fprintf(stderr, "gopencode: warning: %v (provider skipped)\n", err)
	}
	if len(m.providers) == 0 {
		fmt.Fprintln(stdout, "No providers are configured.")
		return providersExitOK
	}
	for _, p := range m.providers {
		if p.ModuleID != "" {
			fmt.Fprintf(stdout, "%s (%s) — module\n", p.ID, p.Name)
		} else {
			fmt.Fprintf(stdout, "%s (%s) — %s\n", p.ID, p.Name, p.BaseURL)
		}
		for _, mid := range p.Models {
			fmt.Fprintf(stdout, "  %s/%s\n", p.ID, mid)
		}
	}
	return providersExitOK
}
