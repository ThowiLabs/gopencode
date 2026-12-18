package mcpserver

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Secrets live in ~/.gopencode/mcpserver.json, mode 0600, written
// atomically: the persistent static token (rotatable with
// /start-mcp --rotate-token), the registry (agents.go: linked
// agents and created clients with their own PINs) and, later,
// the OAuth clients and hashed tokens.
// Unknown keys are preserved across writes so a newer
// gopencode's fields survive an older binary. A damaged file
// (bad JSON, a malformed agents value) is a visible error and
// is never overwritten: silently minting a new token or
// dropping the registry would lock every client out, or forget
// every linked agent, without a word.
type secretStore struct {
	mu   sync.Mutex
	path string
	doc  map[string]json.RawMessage
	// token is the current static token, loaded or minted.
	// It is "" only in a store loaded read-only for the
	// registry while the server is stopped (loadStore) when
	// the file has no token yet; saveLocked then leaves the
	// token key exactly as it was.
	token string
	// agents is the linked-agents registry, in first-seen
	// order (agents.go).
	agents []agentRecord
}

const secretsFile = "mcpserver.json"

// loadStore reads the secrets file in configDir without
// creating or minting anything: a missing file is an empty
// store (no token, no agents), so opening the settings screen
// with the server stopped shows the persisted registry and
// creates nothing on disk. Saving through it (forgetting an
// agent while stopped) writes the document back atomically,
// preserving the token and unknown keys as they were.
func loadStore(configDir string) (*secretStore, error) {
	if configDir == "" {
		return nil, fmt.Errorf("no config directory for %s", secretsFile)
	}
	s := &secretStore{path: filepath.Join(configDir, secretsFile), doc: map[string]json.RawMessage{}}
	data, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &s.doc); err != nil {
			return nil, fmt.Errorf("%s is damaged (%v); fix or delete it", secretsFile, err)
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
	if raw, ok := s.doc["token"]; ok {
		_ = json.Unmarshal(raw, &s.token)
	}
	agents, err := parseAgents(s.doc["agents"])
	if err != nil {
		return nil, fmt.Errorf("%s is damaged (%v); fix or delete it", secretsFile, err)
	}
	for _, a := range agents {
		if a.created() && s.token != "" && a.PIN == s.token {
			// One credential cannot be both the global
			// token and a created client's PIN: which
			// identity it authenticates would be a coin
			// flip. Damage, never overwritten.
			return nil, fmt.Errorf("%s is damaged (a created client's PIN equals the global token); fix or delete it", secretsFile)
		}
	}
	s.agents = agents
	return s, nil
}

// openStore loads (or creates) the secrets file in configDir,
// minting a token on first use. A legacy file without the
// agents key loads with an empty registry.
func openStore(configDir string) (*secretStore, error) {
	if configDir == "" {
		return nil, fmt.Errorf("no config directory for %s", secretsFile)
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return nil, err
	}
	s, err := loadStore(configDir)
	if err != nil {
		return nil, err
	}
	if s.token == "" {
		token, err := mintToken()
		if err != nil {
			return nil, err
		}
		s.token = token
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// mintToken returns a fresh 32-byte token, base64url-encoded.
func mintToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// Token returns the current static token.
func (s *secretStore) Token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// Rotate mints a new token, invalidating the old one at once,
// and persists it.
func (s *secretStore) Rotate() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	token, err := mintToken()
	if err != nil {
		return "", err
	}
	prev := s.token
	s.token = token
	if err := s.saveLocked(); err != nil {
		s.token = prev
		return "", err
	}
	return token, nil
}

// Authenticate reports what candidate authenticates as: the
// global token (created zero, ok), one created client's PIN
// (that registry entry, ok), or nothing. Every credential is
// compared as a SHA-256 digest in constant time and the scan
// never exits early on a match, so timing reveals neither
// which credential matched nor how much of it was right.
// Auth reads the live registry: deleting a created client
// revokes its PIN for the very next request.
func (s *secretStore) Authenticate(candidate string) (created agentRecord, isPIN, ok bool) {
	if candidate == "" {
		return agentRecord{}, false, false
	}
	digest := sha256.Sum256([]byte(candidate))
	s.mu.Lock()
	defer s.mu.Unlock()
	match := 0
	if s.token != "" {
		tokenDigest := sha256.Sum256([]byte(s.token))
		match |= subtle.ConstantTimeCompare(digest[:], tokenDigest[:])
	}
	for _, a := range s.agents {
		if !a.created() {
			continue
		}
		pinDigest := sha256.Sum256([]byte(a.PIN))
		if subtle.ConstantTimeCompare(digest[:], pinDigest[:]) == 1 {
			created = a
			isPIN = true
			match = 1
		}
	}
	if match != 1 {
		return agentRecord{}, false, false
	}
	return created, isPIN, true
}

// saveLocked writes the document atomically with mode 0600.
// Callers hold s.mu (openStore is single-threaded). The token
// key is written only when a token is loaded or minted, so a
// registry-only save while stopped never invents or clears
// one.
func (s *secretStore) saveLocked() error {
	if s.token != "" {
		raw, err := json.Marshal(s.token)
		if err != nil {
			return err
		}
		s.doc["token"] = raw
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
