package tui

// Claude Code skills, phase 0: frontmatter + catalog.
//
// gopencode already had a `skill` tool (tools_agent.go) that loaded a
// skill's SKILL.md by id from .gopencode/skills or
// ~/.gopencode/skills — but the model never knew which skills
// existed (no catalog ever reached the system prompt) and the raw
// SKILL.md, YAML frontmatter included, was handed to it. This file
// closes both gaps, following the Agent Skills spec (agentskills.io)
// and Claude Code's progressive disclosure:
//
//   - Layer 1, always in context: the catalog — one line per skill,
//     "id: description" — injected into the system prompt
//     (skillCatalogText, wired in agentSystemPromptParts).
//   - Layer 2, on activation: the SKILL.md body WITHOUT its
//     frontmatter, plus the list of references/ files with one line
//     each, so the model can pick which one to read (layer 3, with
//     the plain read tool — that already works, the path lives under
//     the skill directory handleSkill returns).
//
// The frontmatter parser is hand-written on purpose: go.mod has no
// YAML dependency, and the fields gopencode needs are a flat
// `key: value` map plus the folded (`>`) and literal (`|`) block
// styles for description. Unknown keys are ignored; a file without
// frontmatter parses as an empty frontmatter with the whole body.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// skillFrontmatter is the parsed YAML frontmatter of a SKILL.md:
// the fields gopencode uses. AllowedTools is parsed here (a
// comma-separated string, a [bracketed] list, or a "- item" block
// list) but only enforced from phase 3 on; until then it is
// carried on skillInfo for display.
type skillFrontmatter struct {
	Name          string
	Description   string
	ArgumentHint  string
	License       string
	AllowedTools  []string
	HasFrontmatter bool
}

// skillInfo is one discovered skill: its id (the directory name),
// its display name and description from the frontmatter, where it
// was found, and its directory on disk.
type skillInfo struct {
	ID             string
	Name           string
	Description    string
	Source         string // "project", "global" or "claude-code"
	Dir            string
	ArgumentHint   string
	AllowedTools   []string
	UnknownAllowed []string // allowed-tools names with no gopencode equivalent
}

// skillSourceLabel is the human-readable source for /skills.
func skillSourceLabel(source string) string {
	switch source {
	case "project":
		return "project (.gopencode/skills)"
	case "global":
		return "global (~/.gopencode/skills)"
	case "claude-code":
		return "Claude Code (~/.claude)"
	default:
		return source
	}
}

// skillReference is one file under a skill's references/:
// its path relative to the skill directory and its first
// non-empty line, so the model can tell what it covers without
// opening it.
type skillReference struct {
	Rel       string // e.g. "references/stacks/go.md"
	FirstLine string
}

// parseSkillFrontmatter splits the YAML frontmatter off a SKILL.md
// body and parses it. The frontmatter is the block between the
// leading "---" line and the next "---" line; without it the whole
// body is returned with an empty frontmatter. Values may be plain,
// single- or double-quoted, folded (">": continuation lines joined
// with a space) or literal ("|": joined with newlines).
func parseSkillFrontmatter(content string) (skillFrontmatter, string) {
	var fm skillFrontmatter
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r") != "---" {
		return fm, content
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r") == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return fm, content
	}
	fm.HasFrontmatter = true
	body := strings.Join(lines[end+1:], "\n")
	// Parse the frontmatter lines: "key: value", indented
	// continuation lines belonging to the previous key, and
	// "- item" lines belonging to a list key (allowed-tools).
	type kv struct {
		key     string
		value   string
		literal bool // "|" style: continuations join with "\n"
	}
	var pairs []kv
	cur := -1
	for _, raw := range lines[1:end] {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "- ") && cur >= 0 {
				// A list item: append it as a comma-separated
				// value on the current key, so the allowed-tools
				// splitter below handles every shape the same.
				item := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
				if pairs[cur].value == "" {
					pairs[cur].value = item
				} else {
					pairs[cur].value += ", " + item
				}
				continue
			}
			if cur >= 0 {
				if pairs[cur].literal {
					pairs[cur].value += "\n" + trimmed
				} else {
					pairs[cur].value += " " + trimmed
				}
			}
			continue
		}
		colon := strings.Index(line, ":")
		if colon < 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		value := strings.TrimSpace(line[colon+1:])
		literal := false
		switch value {
		case ">", ">-":
			value = ""
		case "|", "|-":
			value = ""
			literal = true
		default:
			value = unquoteSkillValue(value)
		}
		pairs = append(pairs, kv{key: key, value: value, literal: literal})
		cur = len(pairs) - 1
	}
	for _, p := range pairs {
		switch p.key {
		case "name":
			fm.Name = p.value
		case "description":
			fm.Description = strings.TrimSpace(p.value)
		case "argument-hint":
			fm.ArgumentHint = p.value
		case "license":
			fm.License = p.value
		case "allowed-tools":
			fm.AllowedTools = splitSkillToolList(p.value)
		}
	}
	return fm, body
}

// unquoteSkillValue strips one layer of matching single or double
// quotes from a frontmatter scalar.
func unquoteSkillValue(v string) string {
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return v[1 : len(v)-1]
		}
	}
	return v
}

// splitSkillToolList splits an allowed-tools value: "Read, Grep",
// "[Read, Grep]", or the comma-joined form the block-list parser
// produces. Empty items are dropped.
func splitSkillToolList(v string) []string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "[")
	v = strings.TrimSuffix(v, "]")
	var out []string
	for _, item := range strings.Split(v, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// skillDirInfo parses one skill directory like skillInfoForDir,
// but enforces the spec's name rule: when the frontmatter name is
// present and differs from the directory name, the skill is
// unusable — ok is false and mismatched is true, so the caller can
// report the directory and ignore it instead of silently using a
// skill under the wrong id.
func skillDirInfo(dir, source string) (info skillInfo, ok bool, mismatched bool) {
	body, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return skillInfo{}, false, false
	}
	fm, _ := parseSkillFrontmatter(string(body))
	id := filepath.Base(dir)
	if fm.Name != "" && fm.Name != id {
		return skillInfo{}, false, true
	}
	name := fm.Name
	if name == "" {
		name = id
	}
	return skillInfo{
		ID:           id,
		Name:         name,
		Description:  fm.Description,
		Source:       source,
		Dir:          dir,
		ArgumentHint: fm.ArgumentHint,
		AllowedTools: fm.AllowedTools,
	}, true, false
}

// skillMismatchWarning renders the report for one ignored skill
// directory (the spec: a directory whose frontmatter name does not
// match its name is reported and ignored).
func skillMismatchWarning(dir, name string) string {
	return fmt.Sprintf("ignored %s: its frontmatter name is %q, which does not match the directory name %q (the spec requires them to match)", dir, name, filepath.Base(dir))
}

// listSkillsInfoWithWarnings returns every discovered skill — id,
// name, description, source — sorted by id, de-duplicated (the
// project one wins on a name clash, then global, then Claude Code,
// which is the order skillDirectories returns), plus one warning
// per ignored directory whose frontmatter name mismatches its
// directory name.
func listSkillsInfoWithWarnings(workdir string) ([]skillInfo, []string) {
	seen := map[string]bool{}
	var out []skillInfo
	var warnings []string
	for _, dir := range skillDirectories(workdir) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, en := range entries {
			if !en.IsDir() || seen[en.Name()] {
				continue
			}
			cand := filepath.Join(dir, en.Name())
			info, ok, mismatched := skillDirInfo(cand, skillSourceForDir(workdir, cand))
			if mismatched {
				fm, _ := parseSkillFrontmatter(readSkillFile(cand))
				warnings = append(warnings, skillMismatchWarning(cand, fm.Name))
				// Not marked seen: a valid skill of the same
				// name in a later directory still counts.
				continue
			}
			if !ok {
				continue
			}
			seen[en.Name()] = true
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, warnings
}

// readSkillFile reads a skill directory's SKILL.md, or "" when it
// cannot be read (the mismatch-warning path, which already knows
// the file exists).
func readSkillFile(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return ""
	}
	return string(b)
}

// skillSourceForDir reports which discovery source a skill
// directory belongs to: the project's .gopencode/skills first,
// then the global gopencode directory, then the Claude Code
// directories (phase 1 adds those; until then only the first two
// can occur).
func skillSourceForDir(workdir, dir string) string {
	dirs := skillDirectories(workdir)
	if len(dirs) > 0 && dirHasPrefix(dir, dirs[0]) {
		return "project"
	}
	if len(dirs) > 1 && dirHasPrefix(dir, dirs[1]) {
		return "global"
	}
	return "claude-code"
}

func dirHasPrefix(dir, prefix string) bool {
	dir = filepath.Clean(dir)
	prefix = filepath.Clean(prefix)
	return dir == prefix || strings.HasPrefix(dir, prefix+string(filepath.Separator))
}

// listSkillsInfo returns every discovered skill — id, name,
// description, source — sorted by id, de-duplicated (the project
// one wins on a name clash, then global, then Claude Code, which
// is the order skillDirectories returns). It is the warning-free
// view of listSkillsInfoWithWarnings (skills.go); /skills shows
// the warnings too.
func listSkillsInfo(workdir string) []skillInfo {
	infos, _ := listSkillsInfoWithWarnings(workdir)
	return infos
}

// skillsListText renders the /skills list: one line per skill with
// its id, source and description, plus the mismatch warnings for
// ignored directories.
func skillsListText(workdir string) string {
	infos, warnings := listSkillsInfoWithWarnings(workdir)
	var b strings.Builder
	if len(infos) == 0 {
		b.WriteString("No skills installed yet.\n\nInstall one with /skill install <id|path> (copies it to the global skills directory, or add \"project\" to install it in this project), or place a skill directory with a SKILL.md in .gopencode/skills. Skills from Claude Code (~/.claude/skills and ~/.claude/plugins/*/skills/*) are listed here read-only and can be installed the same way.")
	} else {
		fmt.Fprintf(&b, "Skills (%d):\n", len(infos))
		for _, s := range infos {
			desc := s.Description
			if desc == "" {
				desc = s.Name
			}
			// The argument hint shows here too (phase 3): it is
			// what the skill's slash command takes, e.g.
			// /ponytail lite.
			if s.ArgumentHint != "" {
				desc += " (arguments " + s.ArgumentHint + ")"
			}
			fmt.Fprintf(&b, "- %s [%s] — %s\n", s.ID, skillSourceLabel(s.Source), desc)
		}
	}
	for _, w := range warnings {
		fmt.Fprintf(&b, "\nWarning: %s.", w)
	}
	return strings.TrimRight(b.String(), "\n")
}

// installSkill copies a skill into the global skills directory
// (or the project's, when dest is "project"). src is a skill id —
// looked up in every discovery directory, Claude Code included —
// or a path to a skill directory. The Claude Code directories are
// never written to: installing copies FROM them. It returns the
// confirmation text for the transcript.
func installSkill(workdir, src, dest string) (string, error) {
	var srcDir string
	if strings.Contains(src, string(filepath.Separator)) || strings.Contains(src, "/") {
		abs, err := filepath.Abs(src)
		if err != nil {
			return "", fmt.Errorf("skill install: bad path %q", src)
		}
		srcDir = abs
	} else {
		srcDir = findSkill(workdir, src)
		if srcDir == "" {
			available := listSkills(workdir)
			if len(available) == 0 {
				return "", fmt.Errorf("skill install: no skill named %q found (no skills installed yet)", src)
			}
			return "", fmt.Errorf("skill install: no skill named %q found (available skills: %s)", src, strings.Join(available, ", "))
		}
	}
	info, ok, mismatched := skillDirInfo(srcDir, skillSourceForDir(workdir, srcDir))
	if mismatched {
		fm, _ := parseSkillFrontmatter(readSkillFile(srcDir))
		return "", fmt.Errorf("skill install: %s", skillMismatchWarning(srcDir, fm.Name))
	}
	if !ok {
		return "", fmt.Errorf("skill install: %q is not a skill directory (no SKILL.md in it)", src)
	}
	var destBase string
	var destLabel string
	switch dest {
	case "", "global":
		dirs := skillDirectories(workdir)
		if len(dirs) < 2 {
			return "", fmt.Errorf("skill install: no global skills directory available")
		}
		destBase = dirs[1]
		destLabel = "global (~/.gopencode/skills)"
	case "project":
		destBase = filepath.Join(workdir, ".gopencode", "skills")
		destLabel = "project (.gopencode/skills)"
	default:
		return "", fmt.Errorf("skill install: unknown destination %q (want \"global\" or \"project\")", dest)
	}
	destDir := filepath.Join(destBase, info.ID)
	if filepath.Clean(srcDir) == filepath.Clean(destDir) {
		return "", fmt.Errorf("skill install: %q is already installed in %s", info.ID, destLabel)
	}
	if err := os.RemoveAll(destDir); err != nil {
		return "", fmt.Errorf("skill install: could not clear %s: %w", destDir, err)
	}
	if err := copyDirSkill(srcDir, destDir); err != nil {
		return "", fmt.Errorf("skill install: could not copy %q: %w", info.ID, err)
	}
	return fmt.Sprintf("Installed skill %q to %s (%s).", info.ID, destLabel, destDir), nil
}

// runSkillSlash runs /skill: "install" copies a skill into the
// global (or project) skills directory, and "seed" installs the
// bundled default skills (the ponytail seed set plus the
// gopencode self-knowledge skill) on demand —
// including any seed skill missing from disk — and reports what
// was installed vs already present. Anything else prints the
// usage.
func (m *Model) runSkillSlash(args []string) tea.Cmd {
	var body string
	if len(args) >= 1 && args[0] == "seed" {
		// The catalog is rebuilt from disk on every turn
		// (skillCatalogText in the system prompt), and /skills
		// lists from disk too, so the installed skills are
		// visible immediately with no restart.
		rep, err := installSeedSkills(true)
		body = seedInstallText(rep, err)
	} else if len(args) >= 2 && args[0] == "install" {
		dest := "global"
		if len(args) >= 3 {
			dest = args[2]
		}
		if msg, err := installSkill(m.cwd, args[1], dest); err != nil {
			body = "skill install failed: " + err.Error()
		} else {
			body = msg
		}
	} else {
		body = "Usage: /skill install <id|path> [global|project]\n       /skill seed\n\n\"install\" copies a skill into the global skills directory (~/.gopencode/skills), or into this project's .gopencode/skills with \"project\". The id can be any skill /skills lists, including Claude Code skills; a path must point at a skill directory with a SKILL.md.\n\n\"seed\" installs the bundled default skills (the ponytail set plus the gopencode self-knowledge skill) into the global skills directory, including any that are missing from disk, and reports what was installed vs already present. The skills are available immediately — no restart needed."
	}
	m.appendToSession(m.cur(), Message{Role: "system", Body: body})
	m.resize()
	return nil
}

// copyDirSkill copies a whole directory tree (the skill: SKILL.md,
// references/, scripts/, assets/) to dst, creating dst. Only
// regular files are copied; symlinks and special files are
// skipped, so a skill cannot smuggle a link out of its directory.
func copyDirSkill(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// claudeToolToGopencode maps Claude Code allowed-tools names to
// gopencode tool names (case-insensitive). A frontmatter name with
// no entry here is unknown: ignored with a warning, never fatal.
var claudeToolToGopencode = map[string]string{
	"read":  "read",
	"edit":  "edit",
	"write": "write",
	"glob":  "glob",
	"grep":  "grep",
	"bash":  "shell",
}

// skillGatedTools are the gopencode tools an allowed-tools list
// can restrict: the file and shell tools the Claude Code names
// map to. Every other tool (skill, question, todowrite, task, MCP
// tools) is not in the mapping and is never gated by a skill.
var skillGatedTools = map[string]bool{
	"read": true, "edit": true, "write": true,
	"glob": true, "grep": true, "shell": true,
}

// mapAllowedTools maps a frontmatter allowed-tools list to the
// gopencode tool names it allows, plus the names with no
// equivalent (reported, not failed). The display names are the
// original frontmatter names that mapped, for error messages.
func mapAllowedTools(names []string) (allowed map[string]bool, display []string, unknown []string) {
	allowed = map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if mapped, ok := claudeToolToGopencode[strings.ToLower(n)]; ok {
			if !allowed[mapped] {
				display = append(display, n)
			}
			allowed[mapped] = true
			continue
		}
		unknown = append(unknown, n)
	}
	return allowed, display, unknown
}

// skillAllowance is the per-turn allowlist a skill activation
// sets: after handleSkill loads a skill with allowed-tools, only
// those tools may run for the rest of the turn (the executor is
// created per turn, so the allowance dies with it).
type skillAllowance struct {
	skillID string
	allowed map[string]bool
	display []string // frontmatter names, for error messages
}

// setSkillAllowance records the allowlist of an activated skill on
// the executor. The loop dispatches calls in parallel, so the
// allowance is guarded by the executor's skillMu.
func (e *realToolExecutor) setSkillAllowance(skillID string, allowed map[string]bool, display []string) {
	e.skillMu.Lock()
	defer e.skillMu.Unlock()
	e.skillAllowance = &skillAllowance{skillID: skillID, allowed: allowed, display: display}
}

// checkSkillAllowance rejects a gated tool call that the active
// skill's allowed-tools does not allow. It is a clear error the
// loop feeds back to the model ("error: …"), so the model sees
// the refusal and can react instead of the turn dying. Ungated
// tools, and every call with no skill active, pass.
func (e *realToolExecutor) checkSkillAllowance(tool string) error {
	if tool == "bash" {
		tool = "shell"
	}
	e.skillMu.Lock()
	defer e.skillMu.Unlock()
	a := e.skillAllowance
	if a == nil || !skillGatedTools[tool] || a.allowed[tool] {
		return nil
	}
	return fmt.Errorf("skill %s allows only %s: %s is not allowed (allowed-tools: %s)", a.skillID, strings.Join(a.display, ", "), tool, strings.Join(a.display, ", "))
}

// skillCatalogText renders layer 1 of progressive disclosure: one
// line per skill, "id: description", for the system prompt. Empty
// when no skills are installed, so the prompt is unchanged for
// users without skills.
func skillCatalogText(workdir string) string {
	skills := listSkillsInfo(workdir)
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Available skills — use the skill tool with the id when the task matches a skill's description (the skill's instructions load into the conversation); call the skill tool with no id to list the installed skills:\n")
	for _, s := range skills {
		desc := s.Description
		if desc == "" {
			desc = s.Name
		}
		// The argument hint rides on the catalog line, so the
		// model sees it where it sees the skill (phase 3).
		if s.ArgumentHint != "" {
			desc += " (arguments " + s.ArgumentHint + ")"
		}
		fmt.Fprintf(&b, "- %s: %s\n", s.ID, desc)
	}
	return strings.TrimRight(b.String(), "\n")
}

// listSkillReferences lists a skill's references/ files (walked
// recursively, so references/stacks/go.md is found too), each with
// its first non-empty line — the one-line summary the model uses
// to pick which reference to read. The first line is stripped of
// leading markdown heading marks.
func listSkillReferences(dir string) []skillReference {
	root := filepath.Join(dir, "references")
	var out []skillReference
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		first := ""
		inComment := false
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if inComment {
				// Inside a multi-line <!-- ... --> block:
				// skip until the closing -->.
				if strings.Contains(line, "-->") {
					inComment = false
				}
				continue
			}
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "<!--") {
				// A leading HTML comment (ponytail's
				// references all start with one) is provenance,
				// not a summary: skip it, and a multi-line one
				// entirely.
				if !strings.Contains(line, "-->") {
					inComment = true
				}
				continue
			}
			first = strings.TrimLeft(line, "# ")
			break
		}
		out = append(out, skillReference{Rel: filepath.ToSlash(rel), FirstLine: first})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out
}

// listSkillScripts lists a skill's scripts/ files (walked
// recursively), relative to the skill directory: the scripts the
// model may run with the shell tool, under the normal permission
// gate — never run without asking.
func listSkillScripts(dir string) []string {
	root := filepath.Join(dir, "scripts")
	var out []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return nil
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(out)
	return out
}

// renderSkillResult renders what the model receives when it
// activates a skill: the SKILL.md body without its frontmatter,
// the skill directory (so read paths under it resolve), and the
// references list with one line each. Unknown allowed-tools names
// are warned about here from phase 3 on.
func renderSkillResult(info skillInfo, body string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Skill %s (%s):\n\n%s", info.ID, info.Dir, strings.TrimRight(body, "\n"))
	if len(info.AllowedTools) > 0 {
		fmt.Fprintf(&b, "\n\nAllowed tools for this turn (allowed-tools): %s — other file and shell tools are not allowed while this skill is active.", strings.Join(info.AllowedTools, ", "))
	}
	if len(info.UnknownAllowed) > 0 {
		fmt.Fprintf(&b, "\n\nNote: allowed-tools %s have no gopencode equivalent and were ignored.", strings.Join(info.UnknownAllowed, ", "))
	}
	if refs := listSkillReferences(info.Dir); len(refs) > 0 {
		b.WriteString("\n\nReferences — read one with the read tool when it is relevant to the task; do not load them all:\n")
		for _, r := range refs {
			if r.FirstLine != "" {
				fmt.Fprintf(&b, "- %s — %s\n", r.Rel, r.FirstLine)
			} else {
				fmt.Fprintf(&b, "- %s\n", r.Rel)
			}
		}
	}
	if scripts := listSkillScripts(info.Dir); len(scripts) > 0 {
		b.WriteString("\n\nScripts — run one with the shell tool when the task needs it (permission applies as usual):\n")
		for _, s := range scripts {
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
