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
// access; then the /settings permission mode decides through
// makePolicyAsk with its own "share_file" action — not
// "read", whose read-only default would never prompt, because
// handing a file out is exfiltration, not observation. In ask
// mode the panel names the file and the call waits; a user
// allow rule for share_file settles it silently, like any
// action. After approval the path is resolved and checked
// again before the snapshot is read, so a symlink swapped
// while the panel was open cannot smuggle another file out.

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
// resolve and deny-check, ask through the /settings policy,
// then resolve and check again and read the snapshot. gate is
// the call's own permission gate (waitPermAskCmd is armed by
// the caller, like a direct call).
func shareSnapshot(ctx context.Context, cwd, permMode string, gate *permissionGate, sessionID string, rules permissionRuleset, req module.ShareFileRequest) (module.ShareFileResult, error) {
	resolved, _, err := resolveSharePath(cwd, req.Path)
	if err != nil {
		return module.ShareFileResult{}, err
	}
	if reason := shareDenyReason(req.Path, resolved, rules); reason != "" {
		return module.ShareFileResult{}, shareDeniedError(req.Path, reason)
	}
	// The panel (and any user share_file rule) names the file
	// by its path inside the project, slash-separated.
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
	// Approved: resolve and check again — the file the user
	// approved is the file that gets snapshotted, even if a
	// symlink moved while the panel was open.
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
