package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gopimage "github.com/ThowiLabs/gopencode/internal/image"
	"github.com/ThowiLabs/gopencode/internal/mcpproto"
	"github.com/ThowiLabs/gopencode/internal/module"
)

// share_file and the temporary download endpoint (full
// control only, like the direct tools: with it off the tool
// does not exist in tools/list and calling it is an
// unknown-tool error). Reading a file out to the web is
// exfiltration, so it rides the same opt-in; the host takes
// the snapshot under the /settings permission policy (its own
// "share_file" action, read deny rules for sensitive files,
// path confined to the working directory), serialized FIFO
// with tasks and direct calls and visible live in the
// client's tab. This file owns only the link: an in-memory
// registry id -> {snapshot bytes, mime, expiry, uses left,
// owner}, served at GET /files/{id}?token=… on the same mux,
// so it works through the public tunnel URL and on localhost
// alike, under the same Host guard.
//
// The token is per file (32 random bytes, like the ids),
// never the server token: leaking a file URL gives that one
// snapshot until it expires or its uses run out, not the
// server. Only explicitly shared files exist here — no
// listing, unpredictable ids, and the GET carries no path at
// all, so there is nothing to traverse. Unknown id, bad
// token, expired and exhausted all answer the same bare 404.
// The registry dies with the server (and is cleared when full
// control is turned off): a link never outlives the run that
// minted it, and through the tunnel it also dies with the
// tunnel URL.
//
// An image share returns all three forms at once, because web
// clients disagree on what they render: the MCP image block
// (normalized, max side 1568 px, at most 1 MiB), the temporary
// URL with the original bytes, and a text summary (name,
// dimensions, mime, size, expiry, URL). What a given web
// client actually shows its model is unverified until the
// user tests it per client; the URL always serves the file.

const (
	// shareFileMaxBytes mirrors the host's snapshot cap, for
	// the tool description; the host enforces it.
	shareFileMaxBytes = 25 << 20
	// defaultShareExpiry / maxShareExpiry bound the link
	// lifetime; defaultShareUses / maxShareUses its downloads
	// (clients retry and range-request, so one use would
	// break on the first retry; every GET counts, ranges
	// included).
	defaultShareExpiry = 15 * time.Minute
	maxShareExpiry     = time.Hour
	defaultShareUses   = 5
	maxShareUses       = 100
	// maxSharedFiles bounds the registry (each entry holds a
	// snapshot of up to shareFileMaxBytes in memory); expired
	// entries are pruned before the bound is applied.
	maxSharedFiles = 64
	// Image-block normalization targets: max side ~1568 px,
	// at most 1 MiB of image bytes.
	shareImageMaxSide  = 1568
	shareImageMaxBytes = 1 << 20
)

// sharedFile is one registry entry: the snapshot and its
// link's terms. tokenHash is the SHA-256 of the per-file
// token (the raw token is only ever in the URL handed to the
// client), compared in constant time.
type sharedFile struct {
	name      string
	mime      string
	data      []byte
	owner     string // client id that shared it
	tokenHash [sha256.Size]byte
	expires   time.Time
	usesLeft  int
}

// fileRegistry is the in-memory link registry. now is
// injectable for tests.
type fileRegistry struct {
	mu    sync.Mutex
	files map[string]*sharedFile
	now   func() time.Time
}

func newFileRegistry() *fileRegistry {
	return &fileRegistry{files: map[string]*sharedFile{}, now: time.Now}
}

// register mints an id and a per-file token for one snapshot.
// It fails when the registry is full of live links.
func (r *fileRegistry) register(name, mimeType string, data []byte, owner string, expiry time.Duration, uses int) (id, token string, expires time.Time, err error) {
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
	if len(r.files) >= maxSharedFiles {
		return "", "", time.Time{}, fmt.Errorf("too many shared files (%d live links); wait for some to expire", maxSharedFiles)
	}
	r.files[id] = &sharedFile{
		name:      name,
		mime:      mimeType,
		data:      data,
		owner:     owner,
		tokenHash: sha256.Sum256([]byte(token)),
		expires:   expires,
		usesLeft:  uses,
	}
	return id, token, expires, nil
}

// pruneLocked drops expired entries; the caller holds mu.
func (r *fileRegistry) pruneLocked(now time.Time) {
	for id, f := range r.files {
		if !now.Before(f.expires) || f.usesLeft <= 0 {
			delete(r.files, id)
		}
	}
}

// take resolves one download: the entry, with one use spent,
// or false for unknown id, bad token, expired and exhausted
// alike — indistinguishable to the caller. A bad token spends
// nothing and deletes nothing.
func (r *fileRegistry) take(id, token string) (*sharedFile, bool) {
	presented := sha256.Sum256([]byte(token))
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.files[id]
	if !ok {
		return nil, false
	}
	if !r.now().Before(f.expires) || f.usesLeft <= 0 {
		delete(r.files, id)
		return nil, false
	}
	if subtle.ConstantTimeCompare(presented[:], f.tokenHash[:]) != 1 {
		return nil, false
	}
	f.usesLeft--
	out := *f
	if f.usesLeft <= 0 {
		delete(r.files, id)
	}
	return &out, true
}

// clear drops every live link (full control turned off: the
// links it minted die with it).
func (r *fileRegistry) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files = map[string]*sharedFile{}
}

// handleFile serves GET /files/{id}?token=…: the same Host
// guard as /mcp (loopback or the current tunnel host), then
// the registry. Every miss is the same bare 404 — no body, no
// hint which part was wrong. With full control off no link
// resolves either (turning it off cleared the registry; this
// is the belt to that braces).
func (s *server) handleFile(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackHost(r.Host) && r.Host != s.tunnelHost() {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/files/")
	if r.Method != http.MethodGet || id == "" || strings.Contains(id, "/") || !s.isFullControl() {
		writeFileNotFound(w)
		return
	}
	f, ok := s.files.take(id, r.URL.Query().Get("token"))
	if !ok {
		writeFileNotFound(w)
		return
	}
	disposition := "attachment"
	if strings.HasPrefix(f.mime, "image/") {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", f.mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", disposition+"; "+contentDispositionFilename(f.name))
	// ServeContent answers Range requests (each one already
	// spent a use in take) and sets Content-Length; the zero
	// modtime keeps it from ever answering 304.
	http.ServeContent(w, r, f.name, time.Time{}, bytes.NewReader(f.data))
}

// writeFileNotFound is the one answer every bad download
// gets: bare 404, no body.
func writeFileNotFound(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
}

// contentDispositionFilename is the filename parameter pair:
// an ASCII fallback plus the RFC 5987 UTF-8 form, so a name
// with spaces or accents survives the download.
func contentDispositionFilename(name string) string {
	var ascii strings.Builder
	for _, r := range name {
		if r >= 0x20 && r < 0x7f && r != '"' && r != '\\' {
			ascii.WriteRune(r)
		} else {
			ascii.WriteByte('_')
		}
	}
	fallback := ascii.String()
	if fallback == "" {
		fallback = "file"
	}
	return fmt.Sprintf("filename=%q; filename*=UTF-8''%s", fallback, mimeRFC5987(name))
}

// mimeRFC5987 percent-encodes a filename for filename*=,
// keeping the RFC 5987 attr-char set.
func mimeRFC5987(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
		case strings.ContainsRune("!#$&+-.^_`|~", rune(c)):
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// fileURLs builds the download URLs for one link: the public
// tunnel URL when the tunnel is up (the one a web client can
// reach), the loopback URL always. url is the preferred one.
func (s *server) fileURLs(id, token string) (url, localURL, publicURL string) {
	suffix := "/files/" + id + "?token=" + token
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

// shareFileTool is the share_file entry of tools/list, present
// only while full control is on (toolDefinitions).
func shareFileTool() mcpproto.Tool {
	return mcpproto.Tool{
		Name:  "share_file",
		Title: "Share a file (full control)",
		Description: "Share one file from gopencode's working directory through a temporary download URL " +
			"with its own token, served by this server (through the public tunnel when it is up, and on " +
			"localhost). The URL serves a snapshot taken now, even if the file changes later; it expires " +
			"(default 15 minutes, max 1 hour) after a bounded number of downloads (default 5, max 100; " +
			"every GET counts, range requests included) and dies with the server, the tunnel, or full " +
			"control being turned off. The path must stay inside the working directory after symlinks, " +
			"be a regular file of at most 25 MiB, and not be a sensitive file (.env, private keys are " +
			"always refused). It runs visibly in your tab under the user's /settings permission mode " +
			"(in ask mode the user approves the share on screen), queued FIFO with tasks and direct " +
			"calls. For an image you get all three: an MCP image block (normalized to at most 1568 px " +
			"per side and 1 MiB), the URL with the original bytes, and a text summary. Pass session_id " +
			"to share from a specific tab of yours (list_sessions marks yours:true); omit it for your " +
			"default tab. The agent does not see shares in its history.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"path":{"type":"string","description":"File to share, relative to gopencode's working directory (or absolute inside it)."},` +
			`"session_id":{"type":"string","description":"Optional: share in this tab of yours (list_sessions with yours:true). Omit for your default tab."},` +
			`"expires_seconds":{"type":"number","description":"Link lifetime in seconds, 1-3600 (default 900)."},` +
			`"max_uses":{"type":"number","description":"Downloads before the link dies, 1-100 (default 5). Every GET counts."}},` +
			`"required":["path"],"additionalProperties":false}`),
		Annotations: &mcpproto.ToolAnnotations{
			Title: "Share a file (full control)", ReadOnlyHint: true, OpenWorldHint: true,
		},
	}
}

// toolShareFile runs one share through the host (FIFO,
// permission-gated, visible), registers the snapshot, and
// answers URL + summary, plus the normalized image block for
// an image. Progress notifications stream while it queues or
// waits for approval, when the client asked for them.
func (s *server) toolShareFile(ctx context.Context, cl *client, raw json.RawMessage, progress progressFunc) mcpproto.ToolResult {
	var args struct {
		Path           string   `json:"path"`
		SessionID      string   `json:"session_id"`
		ExpiresSeconds *float64 `json:"expires_seconds"`
		MaxUses        *float64 `json:"max_uses"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	if strings.TrimSpace(args.Path) == "" {
		return mcpproto.ErrorResult("path is required")
	}
	expiry := defaultShareExpiry
	if args.ExpiresSeconds != nil {
		if *args.ExpiresSeconds < 1 || *args.ExpiresSeconds > maxShareExpiry.Seconds() {
			return mcpproto.ErrorResult(fmt.Sprintf("expires_seconds must be between 1 and %d", int(maxShareExpiry.Seconds())))
		}
		expiry = time.Duration(*args.ExpiresSeconds * float64(time.Second))
	}
	uses := defaultShareUses
	if args.MaxUses != nil {
		if *args.MaxUses < 1 || *args.MaxUses > maxShareUses || *args.MaxUses != float64(int(*args.MaxUses)) {
			return mcpproto.ErrorResult(fmt.Sprintf("max_uses must be a whole number between 1 and %d", maxShareUses))
		}
		uses = int(*args.MaxUses)
	}
	s.touch(module.ActivityShare)
	type outcome struct {
		result module.ShareFileResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := s.host.ShareFile(ctx, module.ShareFileRequest{
			Client:    cl.info,
			SessionID: args.SessionID,
			Path:      args.Path,
			ExpiresIn: expiry,
			MaxUses:   uses,
		})
		done <- outcome{result, err}
	}()
	var ticker *time.Ticker
	var tick <-chan time.Time
	if progress != nil {
		progress(0, 0, "queued: share_file")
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
			progress(time.Since(started).Seconds(), 0, "running: share_file")
		}
	}
	s.touch(module.ActivityShare)
	if out.err != nil {
		return mcpproto.ErrorResult(out.err.Error())
	}
	s.mu.Lock()
	cl.sessionID = out.result.SessionID
	s.mu.Unlock()

	name := out.result.Name
	data := out.result.Data
	mimeType := sharedFileMIME(name, data)
	id, token, expires, err := s.files.register(name, mimeType, data, cl.info.ID, expiry, uses)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	url, localURL, publicURL := s.fileURLs(id, token)

	structured := map[string]any{
		"name":               name,
		"url":                url,
		"local_url":          localURL,
		"mime":               mimeType,
		"size":               len(data),
		"session_id":         out.result.SessionID,
		"expires_at":         expires.Format(time.RFC3339),
		"expires_in_seconds": int(expiry.Seconds()),
		"max_uses":           uses,
	}
	if publicURL != "" {
		structured["public_url"] = publicURL
	}
	summary := fmt.Sprintf("Shared %s (%s, %d bytes). Temporary download URL (expires %s, max %d downloads): %s",
		name, mimeType, len(data), expires.Format(time.RFC3339), uses, url)
	if publicURL != "" && localURL != url {
		summary += "\nLocalhost URL: " + localURL
	}

	content := []mcpproto.ContentPart{}
	if strings.HasPrefix(mimeType, "image/") {
		width, height := imageDimensions(data, mimeType)
		if width > 0 && height > 0 {
			structured["width"] = width
			structured["height"] = height
			summary = fmt.Sprintf("Shared %s (%dx%d, %s, %d bytes). Temporary download URL with the original (expires %s, max %d downloads): %s",
				name, width, height, mimeType, len(data), expires.Format(time.RFC3339), uses, url)
			if publicURL != "" && localURL != url {
				summary += "\nLocalhost URL: " + localURL
			}
		}
		block, blockMIME, bw, bh, err := normalizedImageBlock(name, data, mimeType)
		if err == nil && block != "" {
			content = append(content, mcpproto.ContentPart{Type: "image", Data: block, MimeType: blockMIME})
			structured["image_block"] = true
			structured["image_block_mime"] = blockMIME
			if bw > 0 && bh > 0 {
				structured["image_block_width"] = bw
				structured["image_block_height"] = bh
			}
		} else {
			structured["image_block"] = false
			summary += "\nNo image block could be produced for this file; use the URL."
		}
	}
	content = append(content, mcpproto.ContentPart{Type: "text", Text: summary})
	rawStructured, err := json.Marshal(structured)
	if err != nil {
		return mcpproto.ErrorResult(err.Error())
	}
	return mcpproto.ToolResult{Content: content, StructuredContent: rawStructured}
}

// normalizedImageBlock is the MCP image block's payload:
// internal/image.Normalize at the share targets (max side
// 1568 px, at most 1 MiB of image bytes), base64. The
// original bytes are what the URL serves; this copy is sized
// for a model context.
func normalizedImageBlock(name string, data []byte, mimeType string) (block, blockMIME string, width, height int, err error) {
	limits := gopimage.Limits{
		AutoResize:     true,
		MaxWidth:       shareImageMaxSide,
		MaxHeight:      shareImageMaxSide,
		MaxBase64Bytes: (shareImageMaxBytes + 2) / 3 * 4,
	}
	out, outMIME, w, h, err := gopimage.Normalize(data, mimeType, limits, name)
	if err != nil {
		return "", "", 0, 0, err
	}
	return base64.StdEncoding.EncodeToString(out), outMIME, w, h, nil
}

// imageDimensions reads an image's pixel size without decoding
// it all: stdlib DecodeConfig for PNG/JPEG/GIF, the header
// fields for BMP and WebP (no stdlib decoder). 0,0 when the
// size cannot be read (the summary then omits dimensions).
func imageDimensions(data []byte, mimeType string) (int, int) {
	switch mimeType {
	case "image/bmp":
		if len(data) >= 26 {
			w := int32(binary.LittleEndian.Uint32(data[18:22]))
			h := int32(binary.LittleEndian.Uint32(data[22:26]))
			if h < 0 {
				h = -h
			}
			return int(w), int(h)
		}
		return 0, 0
	case "image/webp":
		return webpDimensions(data)
	default:
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return 0, 0
		}
		return cfg.Width, cfg.Height
	}
}

// webpDimensions parses the three WebP header forms: VP8X
// (canvas size minus one, 24-bit LE), VP8L (14-bit fields
// after the 0x2f signature) and lossy VP8 (14-bit fields
// after the frame tag and start code).
func webpDimensions(data []byte) (int, int) {
	if len(data) < 21 || string(data[12:15]) != "VP8" {
		return 0, 0
	}
	switch data[15] {
	case 'X':
		if len(data) < 30 {
			return 0, 0
		}
		w := 1 + int(data[24]) + int(data[25])<<8 + int(data[26])<<16
		h := 1 + int(data[27]) + int(data[28])<<8 + int(data[29])<<16
		return w, h
	case 'L':
		if len(data) < 25 || data[20] != 0x2f {
			return 0, 0
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1
	case ' ':
		if len(data) < 30 || data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0
		}
		w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff)
		h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
		return w, h
	}
	return 0, 0
}

// sharedFileMIME is the Content-Type a snapshot is served
// with: the extension's type verified against the content
// sniff, so a misnamed file is not served as what it is not
// (with nosniff, the declared type is what a browser obeys).
// Image magic wins over the extension; an image extension
// without image magic falls back to the sniff; a specific
// sniff wins over a generic extension; a textual extension
// (JSON, Markdown, CSV — sniffed as text/plain) keeps its
// type; anything unresolved is application/octet-stream.
func sharedFileMIME(name string, data []byte) string {
	if magic := gopimage.DetectMIME(data, ""); magic != "" {
		return magic
	}
	ext := ""
	if byExt := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); byExt != "" {
		ext = strings.TrimSpace(strings.Split(byExt, ";")[0])
	}
	sniff := http.DetectContentType(data)
	sniff = strings.TrimSpace(strings.Split(sniff, ";")[0])
	switch {
	case strings.HasPrefix(ext, "image/"):
		// Claimed image, no image magic: believe the bytes.
		if sniff != "" {
			return sniff
		}
		return "application/octet-stream"
	case ext == "":
		if sniff != "" {
			return sniff
		}
		return "application/octet-stream"
	case sniff == "application/octet-stream" || sniff == "":
		return ext
	case sniff == "text/plain" && isTextualMIME(ext):
		return ext
	case sniff == "text/html" && ext != "text/html":
		// Markup in a file not named as markup: serve it as
		// the inert type its name claims, never as HTML.
		return ext
	default:
		return sniff
	}
}

// isTextualMIME reports whether ext is a text format the
// content sniff reports as text/plain.
func isTextualMIME(ext string) bool {
	if strings.HasPrefix(ext, "text/") {
		return true
	}
	switch ext {
	case "application/json", "application/xml", "application/javascript",
		"application/x-sh", "application/yaml", "image/svg+xml":
		return true
	}
	return false
}
