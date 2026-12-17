package mcpserver

import (
	"crypto/rand"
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
// /start-mcp --rotate-token) and, later, the OAuth clients and
// hashed tokens. Unknown keys are preserved across writes so a
// newer gopencode's fields survive an older binary.
type secretStore struct {
	mu   sync.Mutex
	path string
	doc  map[string]json.RawMessage
	// token is the current static token, loaded or minted.
	token string
}

const secretsFile = "mcpserver.json"

// openStore loads (or creates) the secrets file in configDir,
// minting a token on first use.
func openStore(configDir string) (*secretStore, error) {
	if configDir == "" {
		return nil, fmt.Errorf("no config directory for %s", secretsFile)
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return nil, err
	}
	s := &secretStore{path: filepath.Join(configDir, secretsFile), doc: map[string]json.RawMessage{}}
	data, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &s.doc); err != nil {
			// A damaged secrets file must not silently mint a
			// new token and lock every client out without a
			// word: fail loud, keep the file untouched.
			return nil, fmt.Errorf("%s is damaged (%v); fix or delete it", secretsFile, err)
		}
		// Tighten a legacy file that was created permissive.
		_ = os.Chmod(s.path, 0o600)
	case os.IsNotExist(err):
	default:
		return nil, err
	}
	if raw, ok := s.doc["token"]; ok {
		_ = json.Unmarshal(raw, &s.token)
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

// Check reports whether candidate is the current token, in
// constant time.
func (s *secretStore) Check(candidate string) bool {
	if candidate == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) == 1
}

// saveLocked writes the document atomically with mode 0600.
// Callers hold s.mu (openStore is single-threaded).
func (s *secretStore) saveLocked() error {
	raw, err := json.Marshal(s.token)
	if err != nil {
		return err
	}
	s.doc["token"] = raw
	data, err := json.MarshalIndent(s.doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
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
