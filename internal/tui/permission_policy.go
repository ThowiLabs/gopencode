package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// --- permission policy (Fase 2: permisos) ----------------------------------
//
// Port of opencode's permission system
// (packages/core/src/permission.ts, permission/policy.ts,
// shell/permissions.ts, shell/parse.ts), reproduced as behaviour,
// not copied code:
//
//   - Rules are {action, resource, effect} with effect allow/ask/
//     deny. Evaluation follows opencode's lattice: deny beats ask
//     beats allow (policy.evaluateAll), and a deny wins no matter
//     where it comes from — including over "full access" and over
//     a saved "always allow".
//   - With no rule matching, opencode asks. gopencode's defaults
//     below settle the read-only tools to allow (the standing
//     Phase-1 finding: opencode allows all except *.env), so read,
//     grep, glob and list never prompt; mutations ask.
//   - A user decline is a TYPED error (opencode's
//     Permission.DeclinedError): the step must be interrupted
//     (STEP_INTERRUPTED), not fed back to the model as a tool
//     result for it to retry the same call. A decline WITH
//     feedback is a second typed error (opencode's
//     CorrectedError): it becomes a tool failure carrying the
//     feedback, so the model continues with the correction.
//   - Shell "Always allow" saves one pattern per subcommand
//     (opencode's shell scanner: `git status` approves `git
//     status`, not all of `git`), and the scanner also reports
//     the directories a command touches: a command that reaches
//     outside the project is never auto-allowed.
//
// WIRING (agent.go, landed Fase 2 parte 2 oleada 3): startAgentLoop
// builds the executor with
//
//	exec = newRealToolExecutor(m.cwd, makePolicyAsk(m.permMode, m.cwd, gate, s.id, loadPermissionRuleset()))
//
// and runAgentLoop stops the turn on a PermissionDeniedError
// (opencode's STEP_INTERRUPTED): the denied call's tool row shows
// "The user declined this tool call" (or the rule's message for a
// deny rule), the round's context is cancelled so tools still
// pending on the permission panel or still running settle at once
// as "Tool execution interrupted", the loop emits an
// "interrupted" event (no further rounds, no retry, the refusal
// never reaches the model as a tool message), and the TUI renders
// it as a "Step interrupted: …" system line. The turn ends like
// an error (no footer, no persist, no inbox steer). A
// PermissionCorrectedError needs no loop change: fed back as a
// tool error ("error: <feedback>") it already reads as the user's
// correction and the turn continues.
//
// One deliberate deviation from opencode: opencode converts a
// rule deny (BlockedError) into a Tool.Error and feeds it back,
// continuing the step; gopencode stops the turn on ANY denial,
// rule or prompt — a deny rule is a hard line the user set, and a
// model that keeps retrying it burns rounds. If that ever needs
// the opencode behaviour, the change is one case in runAgentLoop's
// dispatch: treat a Rule != "" denial like a corrected error
// instead of recording deniedErr.

// permissionEffect is the outcome of evaluating one tool call
// against the rules: allow it silently, ask the user, or refuse
// it without asking.
type permissionEffect int

const (
	effectAllow permissionEffect = iota
	effectAsk
	effectDeny
)

// permissionRule is one allow/deny rule: an action ("read",
// "shell", "*", …) and a resource pattern (a path, a shell
// subcommand prefix like "git status *", or "*" for everything).
// It is opencode's Permission.Rule minus the effect, which lives
// in which list the rule sits in (Allow vs Deny).
type permissionRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
}

// permissionRuleset is the user's rules from settings.json: the
// persisted "always allow" patterns plus the deny rules. The
// defaults (below) are not stored; they apply under the user's
// rules.
type permissionRuleset struct {
	Allow []permissionRule
	Deny  []permissionRule
}

// --- typed denial errors ---------------------------------------------------

// PermissionDeniedError is a refused tool call: either the user
// rejected it at the prompt (Rule == "") or a deny rule matched
// (Rule holds the rule, e.g. "default:read:*.env" or
// "user:shell:rm -rf / *"). The loop must STOP the turn on this
// error (opencode's DeclinedError → STEP_INTERRUPTED), never feed
// it back as a tool result: the model would just retry the same
// call. Use errors.As / IsPermissionDenied to detect it — never
// match on the message text.
type PermissionDeniedError struct {
	Action   string
	Resource string
	Reason   string // human reason: "rejected by user", "sensitive file", …
	Rule     string // matched deny rule, "" for a prompt rejection
}

func (e *PermissionDeniedError) Error() string {
	if e.Rule != "" {
		return fmt.Sprintf("permission denied by rule %s: %s %s", e.Rule, e.Action, e.Resource)
	}
	return fmt.Sprintf("permission rejected by user: %s %s", e.Action, e.Resource)
}

// Is reports whether target is a *PermissionDeniedError, so
// errors.Is(err, &PermissionDeniedError{}) also works.
func (e *PermissionDeniedError) Is(target error) bool {
	_, ok := target.(*PermissionDeniedError)
	return ok
}

// IsPermissionDenied reports whether err is (or wraps) a
// PermissionDeniedError — a refusal the turn must stop on.
func IsPermissionDenied(err error) bool {
	var denied *PermissionDeniedError
	return errors.As(err, &denied)
}

// PermissionCorrectedError is a rejection WITH feedback: the user
// said no and told the model what to do differently (opencode's
// CorrectedError, whose message IS the feedback). Unlike a plain
// denial it does NOT stop the turn: the loop feeds it back as a
// tool error ("error: <feedback>") and the model continues with
// the correction instead of retrying the same call blind.
type PermissionCorrectedError struct {
	Action   string
	Resource string
	Feedback string
}

func (e *PermissionCorrectedError) Error() string { return e.Feedback }

// IsPermissionCorrected reports whether err is (or wraps) a
// PermissionCorrectedError.
func IsPermissionCorrected(err error) bool {
	var corrected *PermissionCorrectedError
	return errors.As(err, &corrected)
}

// DenialFeedback returns the user's correction for a corrected
// rejection, or ("", false) for any other error.
func DenialFeedback(err error) (string, bool) {
	var corrected *PermissionCorrectedError
	if errors.As(err, &corrected) {
		return corrected.Feedback, true
	}
	return "", false
}

// rejectDecision builds the gate decision string for a rejection
// with feedback. The panel has no feedback input yet, so plain
// rejects send "reject"; when the panel gains one it sends
// rejectDecision(feedback) and the ask wrapper turns it into a
// PermissionCorrectedError.
func rejectDecision(feedback string) string {
	if strings.TrimSpace(feedback) == "" {
		return "reject"
	}
	return "reject:" + strings.TrimSpace(feedback)
}

// wrapPermissionAsk converts a plain ask function (which returns
// the decision string "once"/"always"/"reject") into one that
// returns TYPED errors for rejections: "reject" becomes a
// PermissionDeniedError (stop the turn), "reject:<feedback>"
// becomes a PermissionCorrectedError (feed the feedback back).
// Gate/context errors pass through unchanged.
func wrapPermissionAsk(ask PermissionAskFunc) PermissionAskFunc {
	return func(ctx context.Context, action, resource string) (string, error) {
		decision, err := ask(ctx, action, resource)
		if err != nil {
			return "", err
		}
		switch decision {
		case "once", "always":
			return decision, nil
		default:
			if feedback, ok := strings.CutPrefix(decision, "reject:"); ok {
				return "", &PermissionCorrectedError{Action: action, Resource: resource, Feedback: strings.TrimSpace(feedback)}
			}
			return "", &PermissionDeniedError{Action: action, Resource: resource, Reason: "rejected by user"}
		}
	}
}

// --- wildcard matching (opencode util/wildcard.ts) -------------------------
//
// `*` matches any run of characters, `?` one character, and a
// trailing " *" makes the preceding space-plus-rest optional, so
// "git status *" matches both "git status" and "git status
// --short". Backslashes are normalised to "/" first, and on
// Windows matching ignores case (opencode's default there).

func wildcardMatch(input, pattern string) bool {
	ignoreCase := runtime.GOOS == "windows"
	return wildcardMatchCase(input, pattern, ignoreCase)
}

func wildcardMatchCase(input, pattern string, ignoreCase bool) bool {
	normalized := strings.ReplaceAll(input, "\\", "/")
	escaped := strings.ReplaceAll(pattern, "\\", "/")
	var b strings.Builder
	for _, r := range escaped {
		switch r {
		case '.', '+', '^', '$', '{', '}', '(', ')', '|', '[', ']', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteRune(r)
		}
	}
	reStr := b.String()
	if strings.HasSuffix(reStr, " .*") {
		reStr = reStr[:len(reStr)-3] + "( .*)?"
	}
	flags := "(?s)"
	if ignoreCase {
		flags += "i"
	}
	re, err := regexp.Compile(flags + "^" + reStr + "$")
	if err != nil {
		return false
	}
	return re.MatchString(normalized)
}

// --- defaults --------------------------------------------------------------

// readOnlyActions are allowed by default: they only observe, so
// opencode's standing default lets them through without a prompt.
// Everything else asks unless a rule says otherwise.
var readOnlyActions = map[string]bool{
	"read": true,
	"grep": true,
	"glob": true,
	"list": true,
}

// sensitiveReadBasenames are the file names a read may never open,
// even in full-access mode: environment files and private key
// material. Matched against every path segment, so .env files in
// any directory are covered. (opencode's standing default: "allows
// all except *.env".)
var sensitiveReadBasenames = []string{
	".env", ".env.*",
	"*.pem", "*.key",
	"id_rsa*", "id_ed25519*", "id_ecdsa*", "id_dsa*",
	"*.p12", "*.pfx", "*.kdbx",
}

// isSensitiveRead reports whether a read path touches a sensitive
// file (any path segment matches a sensitive basename glob).
func isSensitiveRead(path string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(path, "\\", "/"), "/") {
		for _, pat := range sensitiveReadBasenames {
			if wildcardMatch(seg, pat) {
				return true
			}
		}
	}
	return false
}

// defaultShellDenyPatterns are the destructive shell commands
// that are always refused, whatever the user allowed before.
// They are matched against each subcommand of the command (see
// shellSubcommands), with wildcard semantics, so "rm -rf / *"
// refuses "rm -rf /" and "rm -rf / --no-preserve-root" but NOT
// "rm -rf /tmp/build" (that is a scoped delete, not a wipe).
var defaultShellDenyPatterns = []string{
	"rm -rf / *",     // wipe the filesystem root
	"rm -rf .. *",    // wipe the parent directory
	"rm -rf ../*",    // wipe a path above the project
	"rm -rf ~ *",     // wipe the home directory
	"rm -rf ~/*",     // wipe inside the home directory
	"rm -rf $HOME *", // wipe $HOME (also ${HOME} below)
	"rm -rf ${HOME} *",
	"mkfs*",         // format a filesystem (mkfs, mkfs.ext4, …)
	"dd *of=/dev/*", // write raw to a device
	"format *",      // Windows FORMAT.COM
}

// defaultShellDenyReason names the deny rule for an error message.
// Deny patterns carry full arguments ("rm -rf / *"), so they are
// matched against each whole segment of the command, not against
// the short permission prefix ("rm" alone would never match).
func defaultShellDenyReason(cmd string) (string, bool) {
	for _, seg := range shellSegments(cmd) {
		for _, pat := range defaultShellDenyPatterns {
			if wildcardMatch(seg, pat) {
				return "default:shell:" + pat, true
			}
		}
	}
	return "", false
}

// shellSegments returns the command's segments with whitespace
// collapsed, for matching rules that name full arguments.
func shellSegments(command string) []string {
	var out []string
	for _, seg := range splitShellSegments(command) {
		out = append(out, strings.Join(strings.Fields(seg), " "))
	}
	return out
}

// --- rule matching ---------------------------------------------------------

// matches reports whether the rule covers an action/resource
// pair. A "*" action covers every action. For shell the resource
// is matched against the whole command and against each of its
// subcommands, so "git status *" covers "git status --short" but
// not "git push", and a compound command is only covered when
// every subcommand is (see evaluatePermission).
func (r permissionRule) matches(action, resource string) bool {
	if r.Action != "*" && r.Action != action {
		return false
	}
	if action == "shell" || action == "bash" {
		// Full-argument rules ("rm -rf / *") match whole segments;
		// the whole compound command is NOT matched at once: a
		// prefix pattern like "git status *" would otherwise
		// match "git status && git push" (the " *" tail swallows
		// " && git push") and approve a command it never named.
		for _, seg := range shellSegments(resource) {
			if wildcardMatch(seg, r.Resource) {
				return true
			}
		}
		// Prefix rules ("git status *") match subcommand prefixes.
		for _, sub := range shellSubcommands(resource) {
			if wildcardMatch(sub, r.Resource) {
				return true
			}
		}
		return false
	}
	return wildcardMatch(resource, r.Resource)
}

// evaluatePermission settles one tool call: deny wins over allow
// (opencode's effect lattice), user rules are checked before the
// defaults, and a shell allow only counts when every subcommand
// of a compound command is allowed and no mentioned directory
// escapes the workdir.
func evaluatePermission(action, resource, workdir string, rules permissionRuleset) permissionEffect {
	// 1. Deny: user deny rules, then the built-in ones.
	for _, r := range rules.Deny {
		if r.matches(action, resource) {
			return effectDeny
		}
	}
	if action == "read" && isSensitiveRead(resource) {
		return effectDeny
	}
	if action == "shell" || action == "bash" {
		if _, denied := defaultShellDenyReason(resource); denied {
			return effectDeny
		}
	}
	// 2. Allow: user allow rules, then the read-only defaults.
	if action == "shell" || action == "bash" {
		if shellAllowedByRules(resource, rules.Allow) && !shellEscapesWorkdir(resource, workdir) {
			return effectAllow
		}
	} else {
		for _, r := range rules.Allow {
			if r.matches(action, resource) {
				return effectAllow
			}
		}
		if readOnlyActions[action] {
			return effectAllow
		}
	}
	// 3. Nothing settled it: ask.
	return effectAsk
}

// shellAllowedByRules reports whether every subcommand of the
// command matches some allow rule. A compound command is only
// auto-allowed when all of it is.
func shellAllowedByRules(command string, allow []permissionRule) bool {
	subs := shellSubcommands(command)
	if len(subs) == 0 {
		return false
	}
	for _, sub := range subs {
		matched := false
		for _, r := range allow {
			if r.Action != "*" && r.Action != "shell" && r.Action != "bash" {
				continue
			}
			// Only the subcommand prefix is matched: matching
			// the whole compound command would let "git status
			// *" approve "git status && git push".
			if wildcardMatch(sub, r.Resource) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// denyReason returns the rule that denies a call, for the typed
// error: "user:<action>:<resource>" for a user deny rule,
// "default:read:*.env" / "default:shell:<pattern>" for built-ins.
func denyReason(action, resource string, rules permissionRuleset) string {
	for _, r := range rules.Deny {
		if r.matches(action, resource) {
			return "user:" + r.Action + ":" + r.Resource
		}
	}
	if action == "read" && isSensitiveRead(resource) {
		return "default:read:*.env"
	}
	if action == "shell" || action == "bash" {
		if reason, denied := defaultShellDenyReason(resource); denied {
			return reason
		}
	}
	return ""
}

// --- shell subcommands (opencode shell/parse.ts) ---------------------------
//
// A permission prefix names what a command does: "docker ps -a"
// approves "docker ps", not all of "docker". The prefix is the
// program plus its subcommand word for programs in twoWordPrograms
// (git, go, npm, docker, …), plus a second word for the
// three-word programs (aws, gcloud, gh, …) and the known
// "prog sub" pairs that run three words deep (git remote, docker
// compose, npm run, …); anything else keeps one word. This is the
// same table opencode's shell scanner uses (TWO_WORD, THREE_WORD,
// THREE_PAIR), trimmed to the programs that matter here.

// twoWordPrograms: the prefix is program + subcommand.
var twoWordPrograms = map[string]bool{
	"bazel": true, "brew": true, "bun": true, "cargo": true,
	"cdk": true, "cf": true, "cmake": true, "composer": true,
	"consul": true, "crictl": true, "deno": true, "docker": true,
	"eksctl": true, "firebase": true, "flyctl": true, "git": true,
	"go": true, "gradle": true, "helm": true, "heroku": true,
	"hugo": true, "ip": true, "kind": true, "kubectl": true,
	"kustomize": true, "make": true, "mc": true, "minikube": true,
	"mongosh": true, "mysql": true, "mvn": true, "ng": true,
	"npm": true, "npx": true, "nvm": true, "nx": true,
	"openssl": true, "pip": true, "pipenv": true, "pnpm": true,
	"poetry": true, "podman": true, "psql": true, "pulumi": true,
	"python": true, "pyenv": true, "rake": true, "rbenv": true,
	"redis-cli": true, "rustup": true, "serverless": true,
	"skaffold": true, "sls": true, "sst": true, "swift": true,
	"systemctl": true, "terraform": true, "tmux": true, "turbo": true,
	"ufw": true, "vault": true, "vercel": true, "volta": true,
	"wp": true, "yarn": true,
}

// threeWordPrograms: the prefix runs two words past the program
// (gcloud compute instances …).
var threeWordPrograms = map[string]bool{
	"aws": true, "az": true, "doctl": true, "gcloud": true,
	"gh": true, "sfdx": true,
}

// threeWordPairs: "program subcommand" pairs whose subcommand runs
// a third word deep (git remote add …, docker compose up …).
var threeWordPairs = map[string]bool{
	"bun run": true, "bun x": true, "cargo add": true,
	"cargo run": true, "consul kv": true, "deno task": true,
	"docker builder": true, "docker compose": true,
	"docker container": true, "docker image": true,
	"docker network": true, "docker volume": true,
	"eksctl create": true, "git config": true, "git remote": true,
	"git stash": true, "ip addr": true, "ip link": true,
	"ip netns": true, "ip route": true, "kind create": true,
	"kubectl kustomize": true, "kubectl rollout": true,
	"mc admin": true, "npm exec": true, "npm init": true,
	"npm run": true, "npm view": true, "openssl req": true,
	"openssl x509": true, "pnpm dlx": true, "pnpm exec": true,
	"pnpm run": true, "podman container": true,
	"podman image": true, "pulumi stack": true,
	"terraform workspace": true, "vault auth": true,
	"vault kv": true, "yarn dlx": true, "yarn run": true,
}

// splitShellSegments splits a command on the shell's command
// separators (&&, ||, ;, |, newline), respecting single and
// double quotes and backslash escapes. Redirects and
// substitutions are left in place: they belong to the segment
// they appear in, and a segment that cannot be split cleanly
// stays whole (fail closed: it will not match an allow pattern
// it was not written for).
func splitShellSegments(command string) []string {
	var segments []string
	var cur strings.Builder
	var quote byte // 0, '\'' or '"'
	escaped := false
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			segments = append(segments, s)
		}
		cur.Reset()
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		switch {
		case c == '\\' && quote != '\'':
			cur.WriteByte(c)
			escaped = true
		case quote != 0 && c == quote:
			quote = 0
			cur.WriteByte(c)
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
			cur.WriteByte(c)
		case quote == 0 && (c == ';' || c == '\n'):
			flush()
		case quote == 0 && c == '|':
			// "||" and "|" both separate; "&" is handled below.
			flush()
			if i+1 < len(command) && command[i+1] == '|' {
				i++
			}
		case quote == 0 && c == '&':
			flush()
			if i+1 < len(command) && command[i+1] == '&' {
				i++
			}
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return segments
}

// shellWords tokenizes one command segment the way a shell would
// for its words: quotes group words and are stripped, backslash
// escapes the next character. Empty segments yield no words.
func shellWords(segment string) []string {
	var words []string
	var cur strings.Builder
	var quote byte
	escaped := false
	have := false
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			have = true
			continue
		}
		switch {
		case c == '\\' && quote != '\'':
			escaped = true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
			have = true
		case quote == 0 && (c == ' ' || c == '\t'):
			if have {
				words = append(words, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteByte(c)
			have = true
		}
	}
	if have {
		words = append(words, cur.String())
	}
	return words
}

// shellPrefix is opencode's prefix(): the program plus its
// subcommand words for one segment's words. Flags are never part
// of a prefix: "git --no-pager status" prefixes to "git status".
// Leading VAR=value assignments and the sudo/command/builtin/time
// wrappers are skipped first.
func shellPrefix(words []string) string {
	i := 0
	for i < len(words) {
		w := words[i]
		if strings.Contains(w, "=") && !strings.HasPrefix(w, "-") && i == 0 {
			// VAR=value assignment before the program.
			i++
			continue
		}
		break
	}
	for i < len(words) {
		switch words[i] {
		case "sudo", "command", "builtin", "time":
			i++
		default:
			goto head
		}
	}
head:
	words = words[i:]
	if len(words) == 0 {
		return ""
	}
	// The subcommand is the first non-flag word after the program.
	var rest []string
	for _, w := range words[1:] {
		if strings.HasPrefix(w, "-") {
			continue
		}
		rest = append(rest, w)
	}
	head := words[0]
	if len(rest) > 1 && threeWordPairs[head+" "+rest[0]] {
		return head + " " + rest[0] + " " + rest[1]
	}
	if threeWordPrograms[head] {
		if len(rest) >= 2 {
			return head + " " + rest[0] + " " + rest[1]
		}
		if len(rest) == 1 {
			return head + " " + rest[0]
		}
		return head
	}
	if twoWordPrograms[head] {
		if len(rest) >= 1 {
			return head + " " + rest[0]
		}
		return head
	}
	return head
}

// shellSubcommands returns one permission prefix per subcommand of
// a shell command, e.g. "git status && npm test" → ["git status",
// "npm test"]. A command the splitter cannot analyse yields its
// whole text as a single subcommand, so an allow pattern can only
// match it by naming the whole thing.
func shellSubcommands(command string) []string {
	var subs []string
	for _, seg := range splitShellSegments(command) {
		if p := shellPrefix(shellWords(seg)); p != "" {
			subs = append(subs, p)
		}
	}
	if len(subs) == 0 {
		if strings.TrimSpace(command) != "" {
			return []string{strings.TrimSpace(command)}
		}
		return nil
	}
	return subs
}

// shellSavePatterns is what "Always allow" saves for a shell
// command: one "<prefix> *" pattern per subcommand, exactly
// opencode's save ("git status *" approves "git status" with any
// further arguments, not all of git). This replaces the old
// "<first word> *" pattern, which approved the whole program.
func shellSavePatterns(command string) []string {
	var out []string
	for _, sub := range shellSubcommands(command) {
		out = append(out, sub+" *")
	}
	return out
}

// --- directory validation --------------------------------------------------
//
// opencode's shell scanner also reports the directories a command
// touches, and asks for external_directory when one lies outside
// the project. gopencode's version: a command that mentions a
// directory outside the workdir is never auto-allowed by a saved
// pattern — it falls through to asking, even when its subcommand
// matches. Tokens that are flags, globs, variables, URLs or plain
// file names are not directories; only path-like tokens count.

// shellEscapesWorkdir reports whether the command mentions a
// directory outside workdir (an absolute path outside it, a
// relative path that climbs above it, or ~ outside it). An empty
// workdir disables the check (no project to escape from).
func shellEscapesWorkdir(command, workdir string) bool {
	if strings.TrimSpace(workdir) == "" {
		return false
	}
	absWork, err := filepath.Abs(workdir)
	if err != nil {
		return false
	}
	absWork = filepath.Clean(absWork)
	for _, seg := range splitShellSegments(command) {
		for _, w := range shellWords(seg) {
			dir, ok := shellDirToken(w)
			if !ok {
				continue
			}
			if !dirInsideWorkdir(dir, absWork) {
				return true
			}
		}
	}
	return false
}

// shellDirToken extracts a directory-looking token: an absolute
// path, a path with a separator, ".", ".." or a "~" path. Flags,
// globs, variables and URLs are not directories.
func shellDirToken(w string) (string, bool) {
	if w == "" || strings.HasPrefix(w, "-") {
		return "", false
	}
	if strings.ContainsAny(w, "*?[") || strings.Contains(w, "$") {
		return "", false
	}
	if strings.Contains(w, "://") {
		return "", false
	}
	if w == "." || w == ".." || strings.HasPrefix(w, "../") || strings.HasPrefix(w, "~/") || w == "~" {
		return w, true
	}
	if strings.Contains(w, "/") || strings.Contains(w, "\\") {
		return w, true
	}
	return "", false
}

// dirInsideWorkdir resolves dir against the workdir and reports
// whether it stays inside it (or is the workdir itself).
func dirInsideWorkdir(dir, absWork string) bool {
	if strings.HasPrefix(dir, "~/") || dir == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, strings.TrimPrefix(dir, "~"))
		} else {
			return false
		}
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(absWork, dir)
	}
	dir = filepath.Clean(dir)
	if dir == absWork {
		return true
	}
	rel, err := filepath.Rel(absWork, dir)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// --- the policy ask function -----------------------------------------------

// makePolicyAsk builds the permission ask function for one turn:
// the replacement for makeTurnAsk (tools.go), with the full
// policy applied before the gate is ever consulted.
//
//   - a deny rule (user or built-in) refuses at once with a typed
//     PermissionDeniedError, without prompting — and it wins even
//     in full-access mode, like opencode's deny-first evaluation.
//   - full access auto-accepts everything else, never prompting.
//   - a default or saved allow settles the call without a prompt
//     (read/grep/glob/list, and saved shell subcommand patterns
//     whose directories stay inside the project).
//   - anything else goes through the turn's gate, and a rejection
//     there comes back as a typed PermissionDeniedError (or a
//     PermissionCorrectedError when the user rejects with
//     feedback), via wrapPermissionAsk.
//
// The mode and the rules are captured at turn start, so a mode or
// settings change mid-turn cannot race the loop goroutine.
func makePolicyAsk(permMode, workdir string, gate *permissionGate, sessionID string, rules permissionRuleset) PermissionAskFunc {
	base := func(ctx context.Context, action, resource string) (string, error) {
		if reason := denyReason(action, resource, rules); reason != "" {
			return "", &PermissionDeniedError{Action: action, Resource: resource, Reason: denyReasonText(reason), Rule: reason}
		}
		if permMode == permFull {
			return "always", nil
		}
		switch evaluatePermission(action, resource, workdir, rules) {
		case effectAllow:
			return "always", nil
		case effectDeny:
			// Unreachable: denyReason above already handled it.
			return "", &PermissionDeniedError{Action: action, Resource: resource, Reason: "denied by permission policy"}
		default:
			return gate.ask(ctx, action, resource, sessionID)
		}
	}
	return wrapPermissionAsk(base)
}

// denyReasonText turns a deny rule id into the human reason for
// the typed error.
func denyReasonText(reason string) string {
	switch {
	case reason == "default:read:*.env":
		return "sensitive file (.env / private key)"
	case reason == "default:write:sensitive":
		return "sensitive file (.env / private key)"
	case strings.HasPrefix(reason, "default:shell:"):
		return "destructive shell command"
	case strings.HasPrefix(reason, "user:"):
		return "denied by user rule"
	default:
		return "denied by permission policy"
	}
}
