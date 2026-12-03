package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// --- defaults ---------------------------------------------------------------

func TestPermissionDefaults(t *testing.T) {
	empty := permissionRuleset{}
	allow := func(action, resource string) {
		if got := evaluatePermission(action, resource, "/proj", empty); got != effectAllow {
			t.Errorf("%s %s = %v, want allow", action, resource, got)
		}
	}
	ask := func(action, resource string) {
		if got := evaluatePermission(action, resource, "/proj", empty); got != effectAsk {
			t.Errorf("%s %s = %v, want ask", action, resource, got)
		}
	}
	deny := func(action, resource string) {
		if got := evaluatePermission(action, resource, "/proj", empty); got != effectDeny {
			t.Errorf("%s %s = %v, want deny", action, resource, got)
		}
	}

	// Read-only tools never prompt by default.
	allow("read", "README.md")
	allow("read", "src/main.go")
	allow("grep", "TODO")
	allow("glob", "**/*.go")
	allow("list", ".")
	// …except sensitive files, which are denied outright.
	deny("read", ".env")
	deny("read", "config/.env.local")
	deny("read", ".env.production")
	deny("read", "key.pem")
	deny("read", "id_rsa")
	deny("read", "secrets/id_ed25519")
	deny("read", "cert.p12")
	// Mutations ask.
	ask("write", "README.md")
	ask("edit", "README.md")
	ask("shell", "go version")
	ask("shell", "git status")
	ask("task", "build the thing")
	ask("todowrite", "*")
}

// --- deny beats allow -------------------------------------------------------

func TestPermissionDenyBeatsAllow(t *testing.T) {
	rules := permissionRuleset{
		Allow: []permissionRule{
			{Action: "read", Resource: "*"},
			{Action: "shell", Resource: "rm *"},
		},
		Deny: []permissionRule{
			{Action: "shell", Resource: "go *"},
		},
	}
	// A blanket read allow does not open .env: the built-in deny wins.
	if got := evaluatePermission("read", ".env", "/proj", rules); got != effectDeny {
		t.Errorf("read .env with blanket allow = %v, want deny", got)
	}
	if got := evaluatePermission("read", "README.md", "/proj", rules); got != effectAllow {
		t.Errorf("read README.md with blanket allow = %v, want allow", got)
	}
	// A saved shell allow does not open a destructive command.
	if got := evaluatePermission("shell", "rm -rf /", "/proj", rules); got != effectDeny {
		t.Errorf("shell rm -rf / with rm allow = %v, want deny", got)
	}
	// A user deny beats a user allow for the same command.
	rules.Allow = append(rules.Allow, permissionRule{Action: "shell", Resource: "go *"})
	if got := evaluatePermission("shell", "go version", "/proj", rules); got != effectDeny {
		t.Errorf("shell go version with allow+deny = %v, want deny", got)
	}
	// …but only for the denied command.
	if got := evaluatePermission("shell", "go test ./...", "/proj", permissionRuleset{
		Allow: []permissionRule{{Action: "shell", Resource: "go test *"}},
		Deny:  []permissionRule{{Action: "shell", Resource: "go version *"}},
	}); got != effectAllow {
		t.Errorf("shell go test with unrelated deny = %v, want allow", got)
	}
}

func TestPermissionDenyReason(t *testing.T) {
	rules := permissionRuleset{Deny: []permissionRule{{Action: "shell", Resource: "go *"}}}
	if got := denyReason("shell", "go version", rules); got != "user:shell:go *" {
		t.Errorf("deny reason = %q, want user:shell:go *", got)
	}
	if got := denyReason("read", ".env", permissionRuleset{}); got != "default:read:*.env" {
		t.Errorf("deny reason = %q, want default:read:*.env", got)
	}
	if got := denyReason("shell", "rm -rf /", permissionRuleset{}); got != "default:shell:rm -rf / *" {
		t.Errorf("deny reason = %q, want default:shell:rm -rf / *", got)
	}
	if got := denyReason("read", "README.md", permissionRuleset{}); got != "" {
		t.Errorf("deny reason = %q, want empty", got)
	}
}

// --- typed rejection --------------------------------------------------------

func TestWrapPermissionAskTypedRejection(t *testing.T) {
	ask := wrapPermissionAsk(func(_ context.Context, _, _ string) (string, error) {
		return "reject", nil
	})
	_, err := ask(context.Background(), "shell", "rm -rf /tmp")
	var denied *PermissionDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("reject error = %T %v, want *PermissionDeniedError", err, err)
	}
	if !IsPermissionDenied(err) {
		t.Error("IsPermissionDenied(reject) = false, want true")
	}
	if denied.Action != "shell" || denied.Resource != "rm -rf /tmp" {
		t.Errorf("denied = %+v, want shell rm -rf /tmp", denied)
	}
	if !strings.Contains(err.Error(), "rejected by user") {
		t.Errorf("denied message = %q, want the user-rejection text", err.Error())
	}
	// errors.Is also works via the Is method.
	if !errors.Is(err, &PermissionDeniedError{}) {
		t.Error("errors.Is(err, &PermissionDeniedError{}) = false")
	}
}

func TestWrapPermissionAskFeedback(t *testing.T) {
	ask := wrapPermissionAsk(func(_ context.Context, _, _ string) (string, error) {
		return "reject:use the write tool instead", nil
	})
	_, err := ask(context.Background(), "shell", "echo hi > x")
	var corrected *PermissionCorrectedError
	if !errors.As(err, &corrected) {
		t.Fatalf("reject-with-feedback error = %T %v, want *PermissionCorrectedError", err, err)
	}
	if IsPermissionDenied(err) {
		t.Error("a corrected rejection must NOT be a PermissionDeniedError (it continues the turn)")
	}
	feedback, ok := DenialFeedback(err)
	if !ok || feedback != "use the write tool instead" {
		t.Errorf("DenialFeedback = %q, %v, want the feedback text", feedback, ok)
	}
	// The error message IS the feedback: fed back as a tool error
	// the model reads it as the user's correction.
	if err.Error() != "use the write tool instead" {
		t.Errorf("corrected message = %q, want the feedback", err.Error())
	}
}

func TestWrapPermissionAskPassThrough(t *testing.T) {
	ask := wrapPermissionAsk(func(_ context.Context, _, _ string) (string, error) {
		return "once", nil
	})
	if d, err := ask(context.Background(), "shell", "go version"); err != nil || d != "once" {
		t.Errorf("once = %q, %v, want once with no error", d, err)
	}
	wantErr := context.DeadlineExceeded
	askErr := wrapPermissionAsk(func(_ context.Context, _, _ string) (string, error) {
		return "", wantErr
	})
	if _, err := askErr(context.Background(), "shell", "go version"); err != wantErr {
		t.Errorf("gate error = %v, want it passed through unchanged", err)
	}
}

// --- subcommand patterns ----------------------------------------------------

func TestShellSavePatternsPerSubcommand(t *testing.T) {
	cases := map[string][]string{
		"git status":                    {"git status *"},
		"go test ./...":                 {"go test *"},
		"git status && npm test":        {"git status *", "npm test *"},
		"docker compose up -d":          {"docker compose up *"},
		"git remote add origin":         {"git remote add *"},
		"gcloud compute instances list": {"gcloud compute instances *"},
		"ls -la":                        {"ls *"},
		"git --no-pager status":         {"git status *"},
		"sudo git status":               {"git status *"},
		"npm run build":                 {"npm run build *"},
		"echo hi":                       {"echo *"},
	}
	for cmd, want := range cases {
		got := shellSavePatterns(cmd)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("shellSavePatterns(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func TestShellPatternMatching(t *testing.T) {
	rules := permissionRuleset{
		Allow: []permissionRule{{Action: "shell", Resource: "git status *"}},
	}
	allow := func(cmd string) {
		if got := evaluatePermission("shell", cmd, "/proj", rules); got != effectAllow {
			t.Errorf("shell %q = %v, want allow", cmd, got)
		}
	}
	ask := func(cmd string) {
		if got := evaluatePermission("shell", cmd, "/proj", rules); got != effectAsk {
			t.Errorf("shell %q = %v, want ask", cmd, got)
		}
	}
	allow("git status")
	allow("git status --short")
	// A different subcommand of the same program is NOT covered.
	ask("git push")
	ask("git diff --stat")
	// A compound command is only allowed when ALL of it is.
	ask("git status && git push")
	ask("git status && git diff")
	// The old broad "<first word> *" pattern still works (migration
	// compat): it approves the whole program.
	legacy := permissionRuleset{
		Allow: []permissionRule{{Action: "shell", Resource: "go *"}},
	}
	if got := evaluatePermission("shell", "go test ./...", "/proj", legacy); got != effectAllow {
		t.Errorf("legacy go * on go test = %v, want allow", got)
	}
}

func TestShellDenyPatterns(t *testing.T) {
	empty := permissionRuleset{}
	deny := func(cmd string) {
		if got := evaluatePermission("shell", cmd, "/proj", empty); got != effectDeny {
			t.Errorf("shell %q = %v, want deny", cmd, got)
		}
	}
	ask := func(cmd string) {
		if got := evaluatePermission("shell", cmd, "/proj", empty); got != effectAsk {
			t.Errorf("shell %q = %v, want ask (not deny)", cmd, got)
		}
	}
	deny("rm -rf /")
	deny("rm -rf / --no-preserve-root")
	deny("echo hi && rm -rf /")
	deny("rm -rf ~")
	deny("rm -rf ~/")
	deny("rm -rf $HOME")
	deny("mkfs.ext4 /dev/sda1")
	deny("dd if=/dev/zero of=/dev/sda bs=1M")
	deny("format C:")
	// Scoped deletes are NOT wipes: they ask, they are not denied.
	ask("rm -rf /tmp/build")
	ask("rm -rf ./dist")
	ask("rm -rf build")
	ask("dd if=x of=out.img")
}

// --- directory validation ---------------------------------------------------

func TestShellDirectoryValidation(t *testing.T) {
	workdir := t.TempDir()
	rules := permissionRuleset{
		Allow: []permissionRule{{Action: "shell", Resource: "ls *"}},
	}
	allow := func(cmd string) {
		if got := evaluatePermission("shell", cmd, workdir, rules); got != effectAllow {
			t.Errorf("shell %q in workdir = %v, want allow", cmd, got)
		}
	}
	ask := func(cmd string) {
		if got := evaluatePermission("shell", cmd, workdir, rules); got != effectAsk {
			t.Errorf("shell %q in workdir = %v, want ask", cmd, got)
		}
	}
	allow("ls .")
	allow("ls ./src")
	allow("ls src")
	// A directory outside the project blocks the auto-allow.
	ask("ls /etc")
	ask("ls ../outside")
	ask("ls ~/notes")
	ask("cd /tmp && ls")
	// …but only when there IS a workdir to escape from.
	if got := evaluatePermission("shell", "ls /etc", "", rules); got != effectAllow {
		t.Errorf("shell ls /etc with no workdir = %v, want allow (no check)", got)
	}
}

// --- the policy ask function ------------------------------------------------

func TestMakePolicyAskDefaults(t *testing.T) {
	gate := newPermissionGate()
	defer gate.close()
	rules := permissionRuleset{
		Allow: []permissionRule{{Action: "shell", Resource: "git status *"}},
		Deny:  []permissionRule{{Action: "shell", Resource: "npm *"}},
	}
	ask := makePolicyAsk(permAsk, "/proj", gate, "s1", rules)
	ctx := context.Background()

	// Read-only: allowed without ever touching the gate.
	if d, err := ask(ctx, "read", "README.md"); err != nil || d != "always" {
		t.Errorf("read ask = %q, %v, want always", d, err)
	}
	// Sensitive read: denied at once, no prompt.
	if _, err := ask(ctx, "read", ".env"); !IsPermissionDenied(err) {
		t.Errorf("read .env ask = %v, want PermissionDeniedError", err)
	}
	// Saved shell pattern: allowed without a prompt.
	if d, err := ask(ctx, "shell", "git status --short"); err != nil || d != "always" {
		t.Errorf("git status ask = %q, %v, want always", d, err)
	}
	// User deny rule: refused at once, no prompt.
	if _, err := ask(ctx, "shell", "npm test"); !IsPermissionDenied(err) {
		t.Errorf("npm test ask = %v, want PermissionDeniedError", err)
	}
	// Built-in shell deny: refused at once, no prompt.
	if _, err := ask(ctx, "shell", "rm -rf /"); !IsPermissionDenied(err) {
		t.Errorf("rm -rf / ask = %v, want PermissionDeniedError", err)
	}
	select {
	case <-gate.askCh:
		t.Fatal("defaults/denies must not reach the gate")
	default:
	}
}

func TestMakePolicyAskGateRejectIsTyped(t *testing.T) {
	gate := newPermissionGate()
	defer gate.close()
	ask := makePolicyAsk(permAsk, "/proj", gate, "s1", permissionRuleset{})
	ctx := context.Background()
	decided := make(chan error, 1)
	go func() {
		_, err := ask(ctx, "shell", "go version")
		decided <- err
	}()
	var pending *permissionAsk
	select {
	case pending = <-gate.askCh:
	case <-time.After(2 * time.Second):
		t.Fatal("write-like call never reached the gate")
	}
	pending.reply <- "reject"
	select {
	case err := <-decided:
		if !IsPermissionDenied(err) {
			t.Fatalf("gate reject = %v, want a typed PermissionDeniedError", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ask did not return after the reject")
	}
}

func TestMakePolicyAskFullAccess(t *testing.T) {
	gate := newPermissionGate()
	defer gate.close()
	ask := makePolicyAsk(permFull, "/proj", gate, "s1", permissionRuleset{})
	ctx := context.Background()
	// Full access auto-accepts mutations without prompting…
	if d, err := ask(ctx, "write", "x.go"); err != nil || d != "always" {
		t.Errorf("full-access write = %q, %v, want always", d, err)
	}
	if d, err := ask(ctx, "shell", "go version"); err != nil || d != "always" {
		t.Errorf("full-access shell = %q, %v, want always", d, err)
	}
	// …but a deny still wins over full access.
	if _, err := ask(ctx, "read", ".env"); !IsPermissionDenied(err) {
		t.Errorf("full-access read .env = %v, want PermissionDeniedError", err)
	}
	if _, err := ask(ctx, "shell", "rm -rf /"); !IsPermissionDenied(err) {
		t.Errorf("full-access rm -rf / = %v, want PermissionDeniedError", err)
	}
	select {
	case <-gate.askCh:
		t.Fatal("full access must not reach the gate")
	default:
	}
}

// --- persistence + migration ------------------------------------------------

func TestPermissionSavePatterns(t *testing.T) {
	if got := permissionSave("shell", "git status"); strings.Join(got, ",") != "git status *" {
		t.Errorf("permissionSave(shell git status) = %v, want [git status *]", got)
	}
	if got := permissionSave("shell", "go test ./... && npm test"); strings.Join(got, ",") != "go test *,npm test *" {
		t.Errorf("permissionSave(compound) = %v, want [go test *, npm test *]", got)
	}
	if got := permissionSave("read", "README.md"); strings.Join(got, ",") != "README.md" {
		t.Errorf("permissionSave(read) = %v, want [README.md]", got)
	}
}

func TestMigrateAllowedPermissions(t *testing.T) {
	doc := map[string]any{"allowedPermissions": []any{
		"go *", "  git   status * ", "", "go *", "README.md", "README.md",
	}}
	if !migrateAllowedPermissions(doc) {
		t.Error("a dirty legacy list should report changed")
	}
	got, _ := doc["allowedPermissions"].([]any)
	var strs []string
	for _, v := range got {
		strs = append(strs, v.(string))
	}
	want := []string{"go *", "git status *", "README.md"}
	if strings.Join(strs, ",") != strings.Join(want, ",") {
		t.Errorf("migrated = %v, want %v", strs, want)
	}
	// A clean list is untouched.
	clean := map[string]any{"allowedPermissions": []any{"go *", "git status *"}}
	if migrateAllowedPermissions(clean) {
		t.Error("a clean list should report unchanged")
	}
}

func TestDenyRulesPersist(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	saveDeniedPermission(permissionRule{Action: "shell", Resource: "npm *"})
	saveDeniedPermission(permissionRule{Action: "shell", Resource: "npm *"}) // dup: no-op
	saveDeniedPermission(permissionRule{Action: "read", Resource: "secrets/*"})
	rules := loadPermissionRuleset()
	if len(rules.Deny) != 2 {
		t.Fatalf("deny rules = %v, want 2", rules.Deny)
	}
	if got := evaluatePermission("shell", "npm test", "/proj", rules); got != effectDeny {
		t.Errorf("persisted npm deny = %v, want deny", got)
	}
	// The old string list still loads through the old loader.
	saveAllowedPermission("go *")
	if got := loadAllowedPermissions(); len(got) != 1 || got[0] != "go *" {
		t.Errorf("allowed patterns after deny save = %v, want [go *]", got)
	}
	// …and through the new one, as a shell prefix rule.
	rules = loadPermissionRuleset()
	if len(rules.Allow) != 1 || rules.Allow[0] != (permissionRule{Action: "shell", Resource: "go *"}) {
		t.Errorf("allow rules = %v, want [{shell go *}]", rules.Allow)
	}
}

// --- wildcard matching ------------------------------------------------------

func TestWildcardMatch(t *testing.T) {
	cases := []struct {
		input, pattern string
		want           bool
	}{
		{"git status", "git status *", true},
		{"git status --short", "git status *", true},
		{"git push", "git status *", false},
		{"README.md", "README.md", true},
		{"other.md", "README.md", false},
		{".env", ".env.*", false}, // ".env" has no dot-suffix
		{".env.local", ".env.*", true},
		{"key.pem", "*.pem", true},
		{"id_rsa", "id_rsa*", true},
		{"id_rsa.pub", "id_rsa*", true},
		{"rm -rf /", "rm -rf / *", true},
		{"rm -rf / --no-preserve-root", "rm -rf / *", true},
		{"rm -rf /tmp", "rm -rf / *", false},
		{"dd if=x of=/dev/sda", "dd *of=/dev/*", true},
		{"dd if=x of=out.img", "dd *of=/dev/*", false},
	}
	for _, c := range cases {
		if got := wildcardMatch(c.input, c.pattern); got != c.want {
			t.Errorf("wildcardMatch(%q, %q) = %v, want %v", c.input, c.pattern, got, c.want)
		}
	}
}

// --- demo (screenshot evidence) ---------------------------------------------

// TestPermissionPolicyDemo prints the policy's decisions for the
// calls the user cares about: a plain read needs no prompt, a
// *.env read is blocked, a destructive shell command is blocked,
// and a saved subcommand pattern is allowed. It asserts every
// line it prints, so the screenshot is a real run, not a fixture.
func TestPermissionPolicyDemo(t *testing.T) {
	rules := permissionRuleset{
		Allow: []permissionRule{{Action: "shell", Resource: "git status *"}},
	}
	rows := []struct{ action, resource string }{
		{"read", "README.md"},
		{"read", ".env"},
		{"read", "src/main.go"},
		{"grep", "TODO"},
		{"shell", "git status"},
		{"shell", "git push"},
		{"shell", "rm -rf /"},
		{"write", "index.html"},
	}
	want := []permissionEffect{
		effectAllow, effectDeny, effectAllow, effectAllow,
		effectAllow, effectAsk, effectDeny, effectAsk,
	}
	names := map[permissionEffect]string{
		effectAllow: "ALLOW  (no prompt)",
		effectAsk:   "ASK    (prompt)",
		effectDeny:  "DENY   (blocked, no prompt)",
	}
	for i, row := range rows {
		got := evaluatePermission(row.action, row.resource, "/proj", rules)
		fmt.Printf("%-6s %-14s -> %s\n", row.action, row.resource, names[got])
		if got != want[i] {
			t.Errorf("%s %s = %v, want %v", row.action, row.resource, got, want[i])
		}
	}
}
