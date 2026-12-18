package mcpserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/gopencode/internal/mcpproto"
	"github.com/ThowiLabs/gopencode/internal/module"
)

// request_upload and the temporary upload endpoint: the
// reverse of share_file. A client that wants to send a file
// asks for an upload URL; the bytes go over plain HTTP to
// that URL (PUT), never through MCP JSON-RPC — same
// architecture as share_file, reversed.
//
// The host reserves the destination first (RequestUpload,
// FIFO with tasks and direct calls, visible as a green tool
// row + trace): path resolved against gopencode's working
// directory and confined to it after symlinks, parent
// directories inside it created when the file lands. The
// module then mints a per-upload token and serves the PUT:
// the body streams straight to a temp file in the
// destination directory (io.Copy, never buffered in memory)
// and is atomically renamed into place, so there is no
// upload size limit. Disk fill is the honest risk of that
// requirement — noted here and in the module README, not
// capped.
//
// The token is per upload (32 random bytes, like the ids),
// never the server token: leaking an upload URL gives that
// one destination until it expires or its single use is
// spent, not the server. Only explicitly requested uploads
// exist — no listing, unpredictable ids, and the PUT carries
// no path at all, so there is nothing to traverse. Unknown
// id, bad token, expired and consumed all answer the same
// bare 404. A failed or interrupted PUT does not consume the
// token: the temp file is removed and the client may retry
// the same URL until it expires.
//
// The destination is re-validated at PUT time (the parent
// directory is symlink-resolved and must still be inside
// the working directory) because a symlink could move
// between the reservation and the PUT; renaming over a
// symlink replaces the link, never its target. An
// interrupted upload leaves a .gopencode-upload-* temp file
// in the destination directory for the user to delete.
//
// Deny, decided from the deny code: the target is checked
// with denyReason("write", …) on the requested and resolved
// paths (user deny rules apply), plus the sensitive-read
// basename set (.env, private keys) as a write guard for
// uploads. The guard is deliberately stricter than the local
// write tool, which the default policy does not deny those
// paths: an upload is an unattended byte stream from a
// remote client, and overwriting credential material is
// irreversible. The parity gap is explicit: a connected
// client can still overwrite .env through the direct `write`
// tool — this guard closes the upload vector only, and
// extending the deny to `write` generally is a separate
// policy decision. Gopencode's own settings live in the
// config directory, outside the working directory, so
// confinement already refuses them.

const (
	// defaultUploadExpiry / maxUploadExpiry bound the
	// link lifetime, like share_file's.
	defaultUploadExpiry = 15 * time.Minute
	maxUploadExpiry     = time.Hour
	// maxPendingUploads bounds the registry (each entry is
	// a small record — the bytes live on disk, not here);
	// expired entries are pruned before the bound is
	// applied.
	maxPendingUploads = 64
)

// pendingUpload is one registry entry: the reserved
// destination and its link's terms. tokenHash is the
// SHA-256 of the per-upload token (the raw token is only
// ever in the URL handed to the client), compared in
// constant time.
type pendingUpload struct {
	dest      string // resolved absolute destination
	relPath   string // slash-separated path inside cwd, for display
	name      string
	owner     module.ClientInfo
	sessionID string
	tokenHash [sha256.Size]byte
	expires   time.Time
}

// uploadRegistry is the in-memory upload-link registry. now
// is injectable for tests.
type uploadRegistry struct {
	mu      sync.Mutex
	uploads map[string]*pendingUpload
	now     func() time.Time
}

func newUploadRegistry() *uploadRegistry {
	return &uploadRegistry{uploads: map[string]*pendingUpload{}, now: time.Now}
}

// migrateOwners re-keys link owners after a global-token
// rotation; the links themselves are not revoked.
func (r *uploadRegistry) migrateOwners(canonical func(string) string) []identityMigration {
	r.mu.Lock()
	defer r.mu.Unlock()
	var migrations []identityMigration
	for _, up := range r.uploads {
		if to := canonical(up.owner.ID); to != up.owner.ID {
			migrations = append(migrations, identityMigration{from: up.owner.ID, to: to})
			up.owner.ID = to
		}
		if up.owner.OriginID != "" {
			up.owner.OriginID = canonical(up.owner.OriginID)
		}
	}
	return migrations
}

// register mints an id and a per-upload token for one
// reserved destination. It fails when the registry is full
// of live links.
func (r *uploadRegistry) register(dest, relPath, name string, owner module.ClientInfo, sessionID string, expiry time.Duration) (id, token string, expires time.Time, err error) {
	id, err = randomID()
	if err != nil {
		return "", "", time.Time{}, err
	}
	token, err = randomID()
	if err != nil {
		return "", "", time.Time{}, err
	}
	now := r.now()
	expires = now.Add(expiry)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(now)
	if len(r.uploads) >= maxPendingUploads {
		return "", "", time.Time{}, fmt.Errorf("too many pending uploads (%d live links); wait for some to expire", maxPendingUploads)
	}
	r.uploads[id] = &pendingUpload{
		dest:      dest,
		relPath:   relPath,
		name:      name,
		owner:     owner,
		sessionID: sessionID,
		tokenHash: sha256.Sum256([]byte(token)),
		expires:   expires,
	}
	return id, token, expires, nil
}

// pruneLocked drops expired entries; the caller holds mu.
func (r *uploadRegistry) pruneLocked(now time.Time) {
	for id, up := range r.uploads {
		if !now.Before(up.expires) {
			delete(r.uploads, id)
		}
	}
}

// lookup resolves one upload: the entry, or false for
// unknown id, bad token and expired alike —
// indistinguishable to the caller. A bad token spends
// nothing and deletes nothing, and lookup never consumes:
// only a successful PUT does.
func (r *uploadRegistry) lookup(id, token string) (*pendingUpload, bool) {
	presented := sha256.Sum256([]byte(token))
	r.mu.Lock()
	defer r.mu.Unlock()
	up, ok := r.uploads[id]
	if !ok {
		return nil, false
	}
	if !r.now().Before(up.expires) {
		delete(r.uploads, id)
		return nil, false
	}
	if subtle.ConstantTimeCompare(presented[:], up.tokenHash[:]) != 1 {
		return nil, false
	}
	out := *up
	return &out, true
}

// consume spends one upload link: a successful PUT deletes
// the entry, so the URL is single-use.
func (r *uploadRegistry) consume(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.uploads, id)
}

// requestUploadTool is the request_upload entry of
// tools/list, always present for a connected client
// (toolDefinitions).
func requestUploadTool() mcpproto.Tool {
	return mcpproto.Tool{
		Name:  "request_upload",
		Title: "Request an upload URL",
		Description: "Ask for a temporary URL to send one file into gopencode's working directory: PUT the file bytes " +
			"to the returned URL (plain HTTP, not through MCP). The URL is single-use (one successful upload " +
			"consumes it; a failed or interrupted attempt does not) and expires (default 15 minutes, max 1 hour); " +
			"it carries its own token, never the server token. There is no upload size limit — the bytes stream " +
			"straight to disk. The path must stay inside the working directory after symlinks (traversal and " +
			"symlink-outside are refused), parent directories inside it are created as needed, and sensitive " +
			"files (.env, private keys) are always refused as upload targets. It runs visibly in your tab with " +
			"full access (no permission prompts; deny rules always win), queued FIFO with tasks and direct " +
			"calls. Pass session_id to request the upload in a specific tab (any session from " +
			"list_sessions, the user's window included — full access); omit it for your default tab. " +
			"The agent does not see upload requests in its history.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"path":{"type":"string","description":"Destination file, relative to gopencode's working directory (or absolute inside it). Parent directories inside the working directory are created as needed."},` +
			`"session_id":{"type":"string","description":"Optional: request the upload in this tab (any session_id from list_sessions — full access). Omit for your default tab."},` +
			`"expires_seconds":{"type":"number","description":"Link lifetime in seconds, 1-3600 (default 900)."}},` +
			`"required":["path"],"additionalProperties":false}`),
		Annotations: &mcpproto.ToolAnnotations{
			Title: "Request an upload URL", DestructiveHint: true, OpenWorldHint: true,
		},
	}
}

// uploadURLs builds the upload URLs for one link: the public
// tunnel URL when the tunnel is up (the one a web client can
// reach), the loopback URL always. url is the preferred one.
func (s *server) uploadURLs(id, token string) (url, localURL, publicURL string) {
	suffix := "/files/upload/" + id + "?token=" + token
	localURL = "http://" + s.address + suffix
	s.mu.Lock()
	tunnel := s.tunnelURL
	s.mu.Unlock()
	if tunnel != "" {
		publicURL = tunnel + suffix
		return publicURL, localURL, publicURL
	}
	return localURL, localURL, ""
}

// toolRequestUpload runs one upload request through the host
// (FIFO, full access, visible), registers the reservation,
// and answers the temporary PUT URL. Progress notifications
// stream while it queues, when the client asked for them.
func (s *server) toolRequestUpload(ctx context.Context, cl *client, raw json.RawMessage, progress progressFunc) mcpproto.ToolResult {
	var args struct {
		Path           string   `json:"path"`
		SessionID      string   `json:"session_id"`
		ExpiresSeconds *float64 `json:"expires_seconds"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if strings.TrimSpace(args.Path) == "" {
		return mcpproto.ErrorResult("path is required")
	}
	expiry := defaultUploadExpiry
	if args.ExpiresSeconds != nil {
		if *args.ExpiresSeconds < 1 || *args.ExpiresSeconds > maxUploadExpiry.Seconds() {
			return mcpproto.ErrorResult(fmt.Sprintf("expires_seconds must be between 1 and %d", int(maxUploadExpiry.Seconds())))
		}
		expiry = time.Duration(*args.ExpiresSeconds * float64(time.Second))
	}
	s.touch(module.ActivityUpload)
	type outcome struct {
		result module.RequestUploadResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := s.host.RequestUpload(ctx, module.RequestUploadRequest{
			Client:    cl.info,
			SessionID: args.SessionID,
			Path:      args.Path,
			ExpiresIn: expiry,
		})
		done <- outcome{result, err}
	}()
	var ticker *time.Ticker
	var tick <-chan time.Time
	if progress != nil {
		progress(0, 0, "queued: request_upload")
		ticker = time.NewTicker(2 * time.Second)
		tick = ticker.C
		defer ticker.Stop()
	}
	started := time.Now()
	var out outcome
wait:
	for {
		select {
		case out = <-done:
			break wait
		case <-tick:
			progress(time.Since(started).Seconds(), 0, "running: request_upload")
		}
	}
	s.touch(module.ActivityUpload)
	if out.err != nil {
		return mcpproto.ErrorResult(out.err.Error())
	}
	s.mu.Lock()
	cl.sessionID = out.result.SessionID
	s.mu.Unlock()

	relPath := out.result.Name
	if rel, err := filepath.Rel(s.opts.WorkingDir, out.result.ResolvedPath); err == nil && !strings.HasPrefix(rel, "..") {
		relPath = filepath.ToSlash(rel)
	}
	id, token, expires, err := s.uploads.register(out.result.ResolvedPath, relPath, out.result.Name, cl.info, out.result.SessionID, expiry)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	url, localURL, publicURL := s.uploadURLs(id, token)

	structured := map[string]any{
		"name":               out.result.Name,
		"url":                url,
		"local_url":          localURL,
		"method":             "PUT",
		"path":               args.Path,
		"session_id":         out.result.SessionID,
		"expires_at":         expires.Format(time.RFC3339),
		"expires_in_seconds": int(expiry.Seconds()),
		"single_use":         true,
	}
	if publicURL != "" {
		structured["public_url"] = publicURL
	}
	summary := fmt.Sprintf("Upload URL for %s (single use, expires %s, no size limit). PUT the file bytes to: %s",
		out.result.Name, expires.Format(time.RFC3339), url)
	if publicURL != "" && localURL != url {
		summary += "\nLocalhost URL: " + localURL
	}
	rawStructured, err := json.Marshal(structured)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	return mcpproto.ToolResult{
		Content:           []mcpproto.ContentPart{{Type: "text", Text: summary}},
		StructuredContent: rawStructured,
	}
}

// uploadSizeText is the human size for a landed upload:
// "1,234 bytes", "2.5 MB" — the trace's size phrase.
func uploadSizeText(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d bytes", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
	}
}

// uploadInsideCwd reports whether target (absolute, clean)
// lies inside cwd (absolute, clean, symlink-resolved).
func uploadInsideCwd(cwd, target string) bool {
	rel, err := filepath.Rel(cwd, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// uploadDirStillInside resolves the longest existing
// ancestor of dir and reports whether it stays inside cwd:
// the PUT-time re-validation, catching a symlink swapped
// into the parent chain after the reservation. A
// non-existent dir validates through its nearest existing
// ancestor; only a resolved ancestor outside cwd fails it.
func uploadDirStillInside(resolvedCwd, dir string) bool {
	cur := dir
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return uploadInsideCwd(resolvedCwd, resolved)
		}
		if !os.IsNotExist(err) {
			return false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

// uploadFlightStart records one PUT streaming now and
// names it on the strip ("ChatGPT · Uploading foo.png…");
// several at once read as a count.
func (s *server) uploadFlightStart(id, text string) {
	s.uploadStripMu.Lock()
	s.uploadInFlight[id] = text
	strip := ""
	if len(s.uploadInFlight) == 1 {
		strip = text
	} else if len(s.uploadInFlight) > 1 {
		strip = fmt.Sprintf("%d uploads in flight", len(s.uploadInFlight))
	}
	s.uploadStripMu.Unlock()
	s.host.Activity(module.ActivityEvent{
		ModuleID: ModuleID,
		Kind:     module.ActivityUpload,
		Status:   s.status(),
		Strip:    &strip,
	})
}

// uploadFlightEnd drops one finished PUT from the strip:
// the strip clears when none is in flight, or names what
// is left. The deferred call in handleUpload runs on every
// exit, so a failed upload never leaves a stale row — and
// neither does a server stop mid-upload, because
// http.Shutdown waits for the handler.
func (s *server) uploadFlightEnd(id string) {
	s.uploadStripMu.Lock()
	delete(s.uploadInFlight, id)
	strip := ""
	if len(s.uploadInFlight) == 1 {
		for _, text := range s.uploadInFlight {
			strip = text
		}
	} else if len(s.uploadInFlight) > 1 {
		strip = fmt.Sprintf("%d uploads in flight", len(s.uploadInFlight))
	}
	s.uploadStripMu.Unlock()
	s.host.Activity(module.ActivityEvent{
		ModuleID: ModuleID,
		Kind:     module.ActivityUpload,
		Status:   s.status(),
		Strip:    &strip,
	})
}

// handleUpload serves PUT /files/upload/{id}?token=…: the
// same Host guard as /mcp (allowedHost), then the registry. Every miss is the same bare 404
// as a download miss — no body, no hint which part was
// wrong. A validated PUT streams its body to a temp file in
// the destination directory (no size limit, never buffered
// in memory), re-validates the destination directory, and
// atomically renames it into place; only then is the token
// consumed. A failed or interrupted PUT removes the temp
// file and keeps the token, so the client may retry the
// same URL until it expires.
func (s *server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if !s.allowedHost(r) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/files/upload/")
	if r.Method != http.MethodPut || id == "" || strings.Contains(id, "/") {
		writeFileNotFound(w)
		return
	}
	up, ok := s.uploads.lookup(id, r.URL.Query().Get("token"))
	if !ok {
		writeFileNotFound(w)
		return
	}
	s.touch(module.ActivityUpload)
	actor := sanitizeClientName(s.displayNameFor(up.owner))
	if actor == "" {
		actor = "External client"
	}
	s.uploadFlightStart(id, actor+" · Uploading "+up.name+"…")
	defer s.uploadFlightEnd(id)

	dir := filepath.Dir(up.dest)
	// Re-validate before creating anything: a parent
	// component swapped to a symlink pointing outside
	// after the reservation must not make MkdirAll create
	// directories out there.
	if !uploadDirStillInside(s.resolvedCwd, dir) {
		http.Error(w, "destination no longer inside the working directory", http.StatusInternalServerError)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		http.Error(w, "cannot create directory", http.StatusInternalServerError)
		return
	}
	if !uploadDirStillInside(s.resolvedCwd, dir) {
		http.Error(w, "destination no longer inside the working directory", http.StatusInternalServerError)
		return
	}
	tmp, err := os.CreateTemp(dir, ".gopencode-upload-*")
	if err != nil {
		http.Error(w, "cannot create file", http.StatusInternalServerError)
		return
	}
	tmpName := tmp.Name()
	written, copyErr := io.Copy(tmp, r.Body)
	if copyErr != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		s.uploadFailedTrace(up, copyErr)
		http.Error(w, "upload interrupted", http.StatusInternalServerError)
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		s.uploadFailedTrace(up, err)
		http.Error(w, "cannot write file", http.StatusInternalServerError)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		s.uploadFailedTrace(up, err)
		http.Error(w, "cannot write file", http.StatusInternalServerError)
		return
	}
	// Renaming over a symlink replaces the link, never its
	// target, so a destination swapped to a symlink after
	// the reservation cannot redirect the bytes elsewhere.
	if err := os.Rename(tmpName, up.dest); err != nil {
		_ = os.Remove(tmpName)
		s.uploadFailedTrace(up, err)
		http.Error(w, "cannot write file", http.StatusInternalServerError)
		return
	}
	s.uploads.consume(id)
	s.touch(module.ActivityUpload)
	owner := up.owner
	owner.Name = s.displayNameFor(owner)
	actorName := sanitizeClientName(owner.Name)
	if actorName == "" {
		actorName = "External client"
	}
	s.host.Activity(module.ActivityEvent{
		ModuleID:  ModuleID,
		Kind:      module.ActivityUpload,
		Status:    s.status(),
		SessionID: up.sessionID,
		Trace: fmt.Sprintf("%s uploaded %s (%s) to %s.",
			actorName, up.name, uploadSizeText(written), up.relPath),
		TraceActor: owner,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	raw, err := json.Marshal(map[string]any{
		"ok":   true,
		"path": up.relPath,
		"size": written,
	})
	if err != nil {
		return
	}
	_, _ = w.Write(raw)
}

// uploadFailedTrace leaves the green system row a failed
// upload leaves in the client's tab: who tried, what, and
// why — the token is not consumed, so the client may retry
// the same URL.
func (s *server) uploadFailedTrace(up *pendingUpload, err error) {
	owner := up.owner
	owner.Name = s.displayNameFor(owner)
	actorName := sanitizeClientName(owner.Name)
	if actorName == "" {
		actorName = "External client"
	}
	s.host.Activity(module.ActivityEvent{
		ModuleID:  ModuleID,
		Kind:      module.ActivityUpload,
		Status:    s.status(),
		SessionID: up.sessionID,
		Trace: fmt.Sprintf("%s's upload of %s failed: %s.",
			actorName, up.name, err),
		TraceActor: owner,
	})
}
