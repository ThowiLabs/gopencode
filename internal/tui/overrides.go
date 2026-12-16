package tui

// Model override from flags or environment variables: pick the
// provider and model for this process only, without the TUI —
// for scripts, tests and CI. Today the only way is writing
// providers.json / model.json by hand; the override is the
// same selection, spelled on the command line or in the
// environment, and it never persists (model.json keeps the
// saved selection, so the next launch without it goes back).
//
// Precedence, highest first: CLI flag > environment variable >
// persisted selection (model.json "selected") > default (the
// first model of the first provider). The flag and the env var
// merge per field: --model wins over GOPCODE_MODEL, while
// GOPCODE_BASE_URL still pins the provider when no --provider
// or --base-url flag is given.
//
//   GOPCODE_MODEL     model id: "provider/model", or a bare id
//                     that names exactly one model
//   GOPCODE_PROVIDER  provider id (its first model, unless a
//                     model is also given)
//   GOPCODE_BASE_URL  base URL of a configured OpenAI-compatible
//                     provider (its first model, unless a model
//                     is also given)
//
// A base URL must match a configured provider: an unknown one
// fails with the provider list instead of silently creating a
// provider entry. A model that does not exist on the selected
// provider fails the same way, listing the available models.

import (
	"fmt"
	"os"
	"strings"
)

// Env var names for the model override.
const (
	envModel    = "GOPCODE_MODEL"
	envProvider = "GOPCODE_PROVIDER"
	envBaseURL  = "GOPCODE_BASE_URL"
)

// ModelOverride is a non-persisted model selection from CLI
// flags or environment variables. The zero value names nothing:
// the caller falls back to the persisted selection.
type ModelOverride struct {
	Model    string
	Provider string
	BaseURL  string
}

// Empty reports whether the override names nothing.
func (o ModelOverride) Empty() bool {
	return o.Model == "" && o.Provider == "" && o.BaseURL == ""
}

// OverrideFromEnv reads the model override from the
// environment (GOPCODE_MODEL, GOPCODE_PROVIDER,
// GOPCODE_BASE_URL), trimmed; unset vars read as "".
func OverrideFromEnv() ModelOverride {
	return ModelOverride{
		Model:    strings.TrimSpace(os.Getenv(envModel)),
		Provider: strings.TrimSpace(os.Getenv(envProvider)),
		BaseURL:  strings.TrimSpace(os.Getenv(envBaseURL)),
	}
}

// MergeModelOverride merges a flag override over an env
// override: each field takes the flag when set, else the env
// value. A flag and an env var may pin different fields (e.g.
// --model with GOPCODE_BASE_URL); when they pin the same
// thing differently, resolveModelOverride reports the
// conflict instead of guessing.
func MergeModelOverride(flag, env ModelOverride) ModelOverride {
	out := env
	if flag.Model != "" {
		out.Model = flag.Model
	}
	if flag.Provider != "" {
		out.Provider = flag.Provider
	}
	if flag.BaseURL != "" {
		out.BaseURL = flag.BaseURL
	}
	return out
}

// normalizeBaseURL trims whitespace and a trailing slash, so a
// stored base URL and a flag/env value that differ only in a
// trailing slash still match. The stored value is kept as
// entered; only the comparison normalizes.
func normalizeBaseURL(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}

// resolveModelOverride resolves an override to a session model
// id ("provider/model"). "" with a nil error means no override:
// the caller falls back to the persisted selection (or the
// default first model). An error carries the short reason; the
// caller prints listHeadlessModels after it, so the user sees
// what --model/--provider/--base-url (or the env vars) may name.
func (m *Model) resolveModelOverride(o ModelOverride) (string, error) {
	if o.Empty() {
		return "", nil
	}
	// Pin the provider: a base URL names one by its URL, a
	// provider id by its id; both must agree when both are set.
	var pinned *customProvider
	if o.BaseURL != "" {
		want := normalizeBaseURL(o.BaseURL)
		for i := range m.providers {
			if m.providers[i].ModuleID != "" {
				continue // modules have no base URL
			}
			if normalizeBaseURL(m.providers[i].BaseURL) == want {
				pinned = &m.providers[i]
				break
			}
		}
		if pinned == nil {
			return "", fmt.Errorf("unknown base URL %q", o.BaseURL)
		}
	}
	if o.Provider != "" {
		var byID *customProvider
		for i := range m.providers {
			if m.providers[i].ID == o.Provider {
				byID = &m.providers[i]
				break
			}
		}
		if byID == nil {
			return "", fmt.Errorf("unknown provider %q", o.Provider)
		}
		if pinned != nil && pinned.ID != byID.ID {
			return "", fmt.Errorf("base URL %q is provider %q, not provider %q", o.BaseURL, pinned.ID, o.Provider)
		}
		pinned = byID
	}
	if o.Model != "" {
		if i := strings.Index(o.Model, "/"); i >= 0 {
			provID := o.Model[:i]
			if pinned != nil && pinned.ID != provID {
				return "", fmt.Errorf("model %q belongs to provider %q, not provider %q", o.Model, provID, pinned.ID)
			}
			if _, ok := m.providerForModel(o.Model); !ok {
				return "", fmt.Errorf("unknown model %q", o.Model)
			}
			return o.Model, nil
		}
		// Bare model id: within the pinned provider when one
		// is set, else across all providers; ambiguous is an
		// error (the caller must say provider/model).
		var matches []string
		for _, p := range m.providers {
			if pinned != nil && p.ID != pinned.ID {
				continue
			}
			for _, mid := range p.Models {
				if mid == o.Model {
					matches = append(matches, p.ID+"/"+mid)
				}
			}
		}
		switch len(matches) {
		case 0:
			return "", fmt.Errorf("unknown model %q", o.Model)
		case 1:
			return matches[0], nil
		default:
			return "", fmt.Errorf("model %q matches several providers: %s (use provider/model)", o.Model, strings.Join(matches, ", "))
		}
	}
	// No model: the pinned provider's first model.
	if len(pinned.Models) == 0 {
		return "", fmt.Errorf("provider %q has no models", pinned.ID)
	}
	return pinned.ID + "/" + pinned.Models[0], nil
}

// ProvidersList renders the configured providers and their
// models, for an unknown-model/provider/base-URL error on
// startup: the user sees what --model/--provider/--base-url
// (or the env vars) may name.
func (m *Model) ProvidersList() string {
	return listHeadlessModels(m)
}

// ApplyStartupModelOverride resolves a flag/env override and
// makes it the active session's model for this process only:
// prefs.Selected (model.json) is never touched, so the next
// launch without the override goes back to the saved selection.
// New tabs inherit the current tab's model, so they use the
// override too. The footer already shows the session's model
// ("Build · <model>"), so the override is visible there. An
// empty override is a no-op.
func (m *Model) ApplyStartupModelOverride(o ModelOverride) error {
	id, err := m.resolveModelOverride(o)
	if err != nil {
		return err
	}
	if id == "" {
		return nil
	}
	if len(m.sessions) > 0 {
		m.sessions[m.active].model = id
	}
	return nil
}
