package websearch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Saved search configuration lives in ~/.gopencode/search.json,
// mode 0600, written atomically — the mcpserver.json pattern:
// engine keys the user added from /login-search (like provider
// keys in /login) and an optional manually configured
// FreeLLMAPI/gollm relay. Unknown keys are preserved across
// writes so a newer gopencode's fields survive an older
// binary. A damaged file is a visible error and is never
// overwritten: silently dropping saved keys would look like
// the engines un-configured themselves.
const searchFile = "search.json"

// relayConfig is a manually configured relay: base URL (with
// or without /v1) plus the unified key.
type relayConfig struct {
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
}

// searchStore is the loaded search.json document.
type searchStore struct {
	path string
	doc  map[string]json.RawMessage
	keys map[string]string // engine id -> saved key
	// relay is nil when no manual relay is saved.
	relay *relayConfig
}

// loadStore reads search.json in configDir without creating
// anything: a missing file (or no config dir) is an empty
// store. A damaged file is an error naming it.
func loadStore(configDir string) (*searchStore, error) {
	s := &searchStore{doc: map[string]json.RawMessage{}, keys: map[string]string{}}
	if configDir == "" {
		return s, nil
	}
	s.path = filepath.Join(configDir, searchFile)
	data, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &s.doc); err != nil {
			return nil, fmt.Errorf("%s is damaged (%v); fix or delete it", searchFile, err)
		}
		if s.doc == nil {
			s.doc = map[string]json.RawMessage{}
		}
		// Tighten a legacy file that was created permissive.
		_ = os.Chmod(s.path, 0o600)
	case os.IsNotExist(err):
		return s, nil
	default:
		return nil, err
	}
	if raw, ok := s.doc["keys"]; ok {
		if err := json.Unmarshal(raw, &s.keys); err != nil {
			return nil, fmt.Errorf("%s is damaged (%v); fix or delete it", searchFile, err)
		}
		if s.keys == nil {
			s.keys = map[string]string{}
		}
	}
	if raw, ok := s.doc["relay"]; ok {
		var relay relayConfig
		if err := json.Unmarshal(raw, &relay); err != nil {
			return nil, fmt.Errorf("%s is damaged (%v); fix or delete it", searchFile, err)
		}
		if relay.BaseURL != "" && relay.APIKey != "" {
			s.relay = &relay
		}
	}
	return s, nil
}

// save writes the document atomically with mode 0600,
// preserving unknown keys.
func (s *searchStore) save() error {
	if s.path == "" {
		return fmt.Errorf("no config directory for %s", searchFile)
	}
	if len(s.keys) > 0 {
		raw, err := json.Marshal(s.keys)
		if err != nil {
			return err
		}
		s.doc["keys"] = raw
	} else {
		delete(s.doc, "keys")
	}
	if s.relay != nil {
		raw, err := json.Marshal(s.relay)
		if err != nil {
			return err
		}
		s.doc["relay"] = raw
	} else {
		delete(s.doc, "relay")
	}
	data, err := json.MarshalIndent(s.doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(s.path, 0o600)
	return nil
}

// maskKey renders a saved key for display: bullets plus the
// last four characters, never the key itself.
func maskKey(key string) string {
	key = strings.TrimSpace(key)
	if len(key) <= 4 {
		return "••••"
	}
	return "••••" + key[len(key)-4:]
}
