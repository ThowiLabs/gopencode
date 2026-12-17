package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

// Sharing a file out to an external client (the host side of
// module.TaskHost.ShareFile): the generic machinery a server
// module's share_file tool rides on, queued FIFO with tasks
// and direct calls in module_host.go. The module owns the
// temporary link (registry, per-file token, expiry); the host
// owns everything that touches the filesystem and the
// permission policy, so the deny rules are the tools' own —
// never a copy in the module.
//
// The gates, in order: the path resolves against gopencode's
// working directory and must stay inside it after symlinks
// (a traversal or a symlink pointing out is refused), be a
// regular file, and fit maxShareFileBytes; sensitive files
// (.env, private keys, user read-deny rules) are refused by
// the same denyReason the read tool uses, even in full
// access; then full access auto-accepts the share — remote
// work never prompts, whatever /settings says for local
// turns. After the check the path is resolved and checked
// again before the snapshot is read, so a symlink swapped
// while the share ran cannot smuggle another file out.

// maxShareFileBytes caps one shared snapshot: 25 MiB. The
// snapshot lives in the server module's memory until the link
// expires, so the cap is a memory bound as much as a policy.
const maxShareFileBytes = 25 << 20

// resolveSharePath resolves path against cwd and returns the
// final target after symlinks, which must stay inside cwd
// (also symlink-resolved, so a project reached through a
// symlink still contains its own files). The returned info
// describes the final target.
func resolveSharePath(cwd, path string) (string, os.FileInfo, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil, fmt.Errorf("path is required")
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", nil, err
	}
	if resolved, err := filepath.EvalSymlinks(absCwd); err == nil {
		absCwd = resolved
	}
	target := path
	if !filepath.IsAbs(target) {
		target = filepath.Join(absCwd, target)
	}
	target = filepath.Clean(target)
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, fmt.Errorf("file not found: %s", path)
		}
		return "", nil, fmt.Errorf("resolving %s: %w", path, err)
	}
	rel, err := filepath.Rel(absCwd, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", nil, fmt.Errorf("path is outside the working directory: %s", path)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("not a regular file: %s", path)
	}
	if info.Size() > maxShareFileBytes {
		return "", nil, fmt.Errorf("file is too large to share: %s is %d bytes (max %d)", path, info.Size(), maxShareFileBytes)
	}
	return resolved, info, nil
}

// shareDenyReason is the read deny policy applied to a share:
// the requested path and the resolved target both go through
// denyReason("read", ...), so a sensitive name linking to an
// innocent file and an innocent name linking to a sensitive
// file are both refused, exactly as a read of either would
// be. "" when nothing denies it.
func shareDenyReason(requested, resolved string, rules permissionRuleset) string {
	if reason := denyReason("read", requested, rules); reason != "" {
		return reason
	}
	return denyReason("read", resolved, rules)
}

// shareSnapshot runs one share on its executor goroutine:
// resolve and deny-check, auto-accept under the full-access
// policy, then resolve and check again and read the snapshot.
// gate is the call's own permission gate (waitPermAskCmd is
// armed by the caller, like a direct call); it is never
// consulted, because remote shares never prompt.
func shareSnapshot(ctx context.Context, cwd, permMode string, gate *permissionGate, sessionID string, rules permissionRuleset, req module.ShareFileRequest) (module.ShareFileResult, error) {
	resolved, _, err := resolveSharePath(cwd, req.Path)
	if err != nil {
		return module.ShareFileResult{}, err
	}
	if reason := shareDenyReason(req.Path, resolved, rules); reason != "" {
		return module.ShareFileResult{}, shareDeniedError(req.Path, reason)
	}
	// The deny reason (and any user share_file rule) names the
	// file by its path inside the project, slash-separated.
	resource := req.Path
	if rel, err := filepath.Rel(cwd, resolved); err == nil && !strings.HasPrefix(rel, "..") {
		resource = filepath.ToSlash(rel)
	}
	ask := makePolicyAsk(permMode, cwd, gate, sessionID, rules)
	decision, err := ask(ctx, "share_file", resource)
	if err != nil {
		// The same wording a direct call's row shows: a
		// decline reads as declined, a deny rule carries
		// its reason.
		return module.ShareFileResult{}, fmt.Errorf("%s", directErrorText(err))
	}
	if decision != "once" && decision != "always" {
		return module.ShareFileResult{}, fmt.Errorf("permission rejected by user: share_file %s", resource)
	}
	// Accepted: resolve and check again — the file that gets
	// snapshotted is the file that was checked, even if a
	// symlink moved meanwhile.
	resolved, _, err = resolveSharePath(cwd, req.Path)
	if err != nil {
		return module.ShareFileResult{}, err
	}
	if reason := shareDenyReason(req.Path, resolved, rules); reason != "" {
		return module.ShareFileResult{}, shareDeniedError(req.Path, reason)
	}
	if err := ctx.Err(); err != nil {
		return module.ShareFileResult{}, err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return module.ShareFileResult{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxShareFileBytes+1))
	if err != nil {
		return module.ShareFileResult{}, err
	}
	if len(data) > maxShareFileBytes {
		return module.ShareFileResult{}, fmt.Errorf("file is too large to share: %s exceeds %d bytes", req.Path, maxShareFileBytes)
	}
	return module.ShareFileResult{
		SessionID: sessionID,
		Name:      filepath.Base(resolved),
		Data:      data,
	}, nil
}

// shareExpiryText is the trace's expiry phrase: "15m", "1h",
// "90s" — the lifetime the module will give the link.
func shareExpiryText(d time.Duration) string {
	switch {
	case d <= 0:
		return "15m"
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	default:
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
}

// shareDeniedError is a sensitive-file refusal with the
// human reason in front ("sensitive file (.env / private
// key): permission denied by rule …"), so the client sees
// why, not only which rule.
func shareDeniedError(path, reason string) error {
	return fmt.Errorf("%s: %w", denyReasonText(reason), &PermissionDeniedError{
		Action: "share_file", Resource: path,
		Reason: denyReasonText(reason), Rule: reason,
	})
}

// --- upload reservations (request_upload) --------------------
//
// The reverse of a share: the host reserves a destination
// for bytes the client will PUT later. The reservation is
// pure validation — the target may not exist yet, parent
// directories inside the working directory are created when
// the file lands (by the module's PUT handler, after it
// re-validates the destination directory). There is no size
// limit: the PUT streams straight to disk.

// resolveUploadTarget resolves path against cwd for an
// upload destination that need not exist yet: the longest
// existing ancestor is symlink-resolved and must stay inside
// cwd (also symlink-resolved), and the remaining components
// are appended lexically. A target that exists as a
// directory is refused; a target that exists as a symlink
// resolves through it and must stay inside too. The
// returned path is absolute and clean.
func resolveUploadTarget(cwd, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("path is required")
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absCwd); err == nil {
		absCwd = resolved
	}
	target := path
	if !filepath.IsAbs(target) {
		target = filepath.Join(absCwd, target)
	}
	target = filepath.Clean(target)
	if outsideCwd(absCwd, target) {
		return "", fmt.Errorf("path is outside the working directory: %s", path)
	}
	// Walk up to the longest existing ancestor, resolving
	// it, then re-append the components that do not exist
	// yet (they cannot be symlinks).
	var rest []string
	cur := target
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if outsideCwd(absCwd, resolved) {
				return "", fmt.Errorf("path is outside the working directory: %s", path)
			}
			joined := resolved
			for _, seg := range rest {
				joined = filepath.Join(joined, seg)
			}
			joined = filepath.Clean(joined)
			if outsideCwd(absCwd, joined) {
				return "", fmt.Errorf("path is outside the working directory: %s", path)
			}
			if info, err := os.Stat(joined); err == nil && info.IsDir() {
				return "", fmt.Errorf("not a file: %s", path)
			}
			return joined, nil
		}
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("resolving %s: %w", path, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("file not found: %s", path)
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

// outsideCwd reports whether target (absolute, clean) lies
// outside cwd (absolute, clean, symlink-resolved).
func outsideCwd(cwd, target string) bool {
	rel, err := filepath.Rel(cwd, target)
	return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// uploadDenyReason is the write deny policy applied to an
// upload reservation: user deny rules for the "write"
// action on the requested and resolved paths, plus the
// sensitive-read basename set (.env, private keys) as a
// write guard for uploads. The guard is deliberately
// stricter than the local write tool, which the default
// policy does not deny those paths: an upload is an
// unattended byte stream from a remote client, and
// overwriting credential material is irreversible, so the
// host closes that vector cheaply. The parity gap is
// explicit, not hidden: a connected client can still
// overwrite .env through the direct `write` tool — this
// guard closes the upload vector only, and extending the
// deny to `write` generally is a separate policy decision.
// Gopencode's own settings live in the config directory,
// outside the working directory, so confinement already
// refuses them. "" when nothing denies it.
func uploadDenyReason(requested, resolved string, rules permissionRuleset) string {
	if reason := denyReason("write", requested, rules); reason != "" {
		return reason
	}
	if reason := denyReason("write", resolved, rules); reason != "" {
		return reason
	}
	if isSensitiveRead(requested) || isSensitiveRead(resolved) {
		return "default:write:sensitive"
	}
	return ""
}

// uploadReserve runs one upload reservation on its executor
// goroutine: resolve and deny-check, auto-accept under the
// full-access policy, then resolve and check again — the
// destination that gets reserved is the one that was
// checked, even if a symlink moved meanwhile. Parent
// directories are not created here: they are created when
// the file lands, after the PUT handler re-validates the
// destination directory. gate is the call's own permission
// gate (waitPermAskCmd is armed by the caller, like a
// direct call); it is never consulted, because remote
// uploads never prompt.
func uploadReserve(ctx context.Context, cwd, permMode string, gate *permissionGate, sessionID string, rules permissionRuleset, req module.RequestUploadRequest) (module.RequestUploadResult, error) {
	resolved, err := resolveUploadTarget(cwd, req.Path)
	if err != nil {
		return module.RequestUploadResult{}, err
	}
	if reason := uploadDenyReason(req.Path, resolved, rules); reason != "" {
		return module.RequestUploadResult{}, uploadDeniedError(req.Path, reason)
	}
	// The deny reason (and any user request_upload rule)
	// names the file by its path inside the project,
	// slash-separated.
	resource := req.Path
	if rel, err := filepath.Rel(cwd, resolved); err == nil && !strings.HasPrefix(rel, "..") {
		resource = filepath.ToSlash(rel)
	}
	ask := makePolicyAsk(permMode, cwd, gate, sessionID, rules)
	decision, err := ask(ctx, "request_upload", resource)
	if err != nil {
		// The same wording a direct call's row shows: a
		// decline reads as declined, a deny rule carries
		// its reason.
		return module.RequestUploadResult{}, fmt.Errorf("%s", directErrorText(err))
	}
	if decision != "once" && decision != "always" {
		return module.RequestUploadResult{}, fmt.Errorf("permission rejected by user: request_upload %s", resource)
	}
	// Accepted: resolve and check again — the file that
	// gets reserved is the file that was checked, even if
	// a symlink moved meanwhile.
	resolved, err = resolveUploadTarget(cwd, req.Path)
	if err != nil {
		return module.RequestUploadResult{}, err
	}
	if reason := uploadDenyReason(req.Path, resolved, rules); reason != "" {
		return module.RequestUploadResult{}, uploadDeniedError(req.Path, reason)
	}
	if err := ctx.Err(); err != nil {
		return module.RequestUploadResult{}, err
	}
	return module.RequestUploadResult{
		SessionID:    sessionID,
		Name:         filepath.Base(resolved),
		ResolvedPath: resolved,
	}, nil
}

// uploadDeniedError is a sensitive-file refusal for an
// upload reservation, mirroring shareDeniedError with the
// request_upload action.
func uploadDeniedError(path, reason string) error {
	return fmt.Errorf("%s: %w", denyReasonText(reason), &PermissionDeniedError{
		Action: "request_upload", Resource: path,
		Reason: denyReasonText(reason), Rule: reason,
	})
}
