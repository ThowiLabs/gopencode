package mcpserver

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Secrets live in ~/.gopencode/mcpserver.json, mode 0600, written
// atomically: the persistent global token (rotatable from the
// settings screen or Ctrl+R in the connection dialog — no
// command arguments), the registry (agents.go: linked agents
// and created clients with their own PINs) and, later, the
// OAuth clients and hashed tokens.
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
	// identityAliases maps a rotated-out global token's
	// identity fingerprint to its replacement's, for this
	// process only: a request authenticated just before a
	// rotation that registers or resolves afterwards lands on
	// the migrated identity instead of resurrecting the old
	// one. Fingerprints only, never tokens.
	identityAliases map[string]string
}

// identityMigration is one stable client identity re-keyed by
// a global-token rotation (old id -> new id).
type identityMigration struct {
	from string
	to   string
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

// credentialFingerprint is the identity fingerprint of one
// credential: the truncated SHA-256 stableClientID embeds.
func credentialFingerprint(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:8])
}

// splitClientID splits a stable client id into its identity
// name and credential fingerprint ("client:<name>:<fp>").
func splitClientID(id string) (name, fingerprint string, ok bool) {
	rest, found := strings.CutPrefix(id, "client:")
	if !found {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, ':')
	if i <= 0 || i == len(rest)-1 {
		return "", "", false
	}
	return rest[:i], rest[i+1:], true
}

// canonicalClientIDLocked maps a stable identity minted under
// a rotated-out global token to its current identity, following
// the alias chain. Created-client ids and current identities
// pass through unchanged. The caller holds s.mu.
func (s *secretStore) canonicalClientIDLocked(id string) string {
	name, fingerprint, ok := splitClientID(id)
	if !ok {
		return id
	}
	seen := map[string]bool{}
	for {
		next, found := s.identityAliases[fingerprint]
		if !found || seen[fingerprint] {
			break
		}
		seen[fingerprint] = true
		fingerprint = next
	}
	return "client:" + name + ":" + fingerprint
}

// CanonicalClientID is canonicalClientIDLocked for callers
// outside the store (session-less identity resolution, live
// client/task migration after a rotation).
func (s *secretStore) CanonicalClientID(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.canonicalClientIDLocked(id)
}

// mergeAgentRecords folds src into dst when a rotation lands
// two registry entries on one identity (a split identity from
// an earlier token, or a hand-edited file): task counts add,
// first/last seen span both, the later sighting's reported
// name and version win, and a custom name survives when dst
// has none.
func mergeAgentRecords(dst, src agentRecord) agentRecord {
	dst.TasksTotal += src.TasksTotal
	if !src.FirstSeen.IsZero() && (dst.FirstSeen.IsZero() || src.FirstSeen.Before(dst.FirstSeen)) {
		dst.FirstSeen = src.FirstSeen
	}
	if src.LastSeen.After(dst.LastSeen) {
		dst.LastSeen = src.LastSeen
		if src.ReportedName != "" {
			dst.ReportedName = src.ReportedName
		}
		if src.Version != "" {
			dst.Version = src.Version
		}
	}
	if dst.CustomName == "" {
		dst.CustomName = src.CustomName
	}
	return dst
}

// RotateAndMigrate mints a new global token, invalidating the
// old one at once (the next request with it is a 401), and
// re-keys every auto-linked agent whose identity carries the
// old token's fingerprint to the same identity name under the
// new token — custom name, history and task count preserved —
// so a reconnected global-token client is the same agent.
// Created clients and their PINs are untouched. With no token
// yet (rotating while stopped before first start) it mints the
// first token and migrates any linked entries a legacy file
// carries. The token and registry persist in one atomic write;
// a failure rolls memory and document back, so the old token
// keeps working. It returns the identity migrations for the
// host/server live state to re-key.
func (s *secretStore) RotateAndMigrate() ([]identityMigration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	token, err := mintToken()
	if err != nil {
		return nil, err
	}
	for token == s.token || s.pinTakenLocked(token) {
		if token, err = mintToken(); err != nil {
			return nil, err
		}
	}
	oldFingerprint := ""
	if s.token != "" {
		oldFingerprint = credentialFingerprint(s.token)
	}
	newFingerprint := credentialFingerprint(token)

	var migrations []identityMigration
	aliases := map[string]string{}
	var agents []agentRecord
	index := map[string]int{}
	appendAgent := func(rec agentRecord) {
		if i, exists := index[rec.ID]; exists {
			agents[i] = mergeAgentRecords(agents[i], rec)
			return
		}
		index[rec.ID] = len(agents)
		agents = append(agents, rec)
	}
	for _, rec := range s.agents {
		if rec.created() {
			appendAgent(rec)
			continue
		}
		name, fingerprint, ok := splitClientID(rec.ID)
		migrate := false
		switch {
		case oldFingerprint != "" && ok && fingerprint == oldFingerprint:
			migrate = true
		case oldFingerprint == "":
			// No current token to match: any linked entry
			// is legacy state that must follow the token
			// being minted now.
			migrate = true
			if !ok {
				name = normalizeClientName(rec.ReportedName)
				if name == "" {
					name = "mcp client"
				}
			}
		}
		if !migrate {
			appendAgent(rec)
			continue
		}
		migrated := rec
		migrated.ID = "client:" + name + ":" + newFingerprint
		if i, exists := index[migrated.ID]; exists && agents[i].created() {
			// A created entry squatting on the target id
			// (hand-edited file): merging would hand its
			// PIN identity to a linked agent. Refuse; a
			// retry mints a different fingerprint.
			return nil, fmt.Errorf("cannot regenerate PIN: identity collision in %s; try again", secretsFile)
		}
		if migrated.ID != rec.ID {
			migrations = append(migrations, identityMigration{from: rec.ID, to: migrated.ID})
		}
		if ok && fingerprint != newFingerprint {
			aliases[fingerprint] = newFingerprint
		}
		appendAgent(migrated)
	}
	if oldFingerprint != "" && oldFingerprint != newFingerprint {
		aliases[oldFingerprint] = newFingerprint
	}

	prevToken := s.token
	prevAgents := s.agents
	prevTokenRaw, hadToken := s.doc["token"]
	prevAgentsRaw, hadAgents := s.doc["agents"]
	s.token = token
	s.agents = agents
	err = s.marshalAgentsLocked()
	if err == nil {
		err = s.saveLocked()
	}
	if err != nil {
		s.token = prevToken
		s.agents = prevAgents
		if hadToken {
			s.doc["token"] = prevTokenRaw
		} else {
			delete(s.doc, "token")
		}
		if hadAgents {
			s.doc["agents"] = prevAgentsRaw
		} else {
			delete(s.doc, "agents")
		}
		return nil, err
	}
	if s.identityAliases == nil {
		s.identityAliases = map[string]string{}
	}
	for from, to := range aliases {
		s.identityAliases[from] = to
	}
	return migrations, nil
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
