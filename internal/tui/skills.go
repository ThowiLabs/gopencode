package tui

// Claude Code skills, phase 0: frontmatter + catalog.
//
// gopencode already had a `skill` tool (tools_agent.go) that loaded a
// skill's SKILL.md by id from .gopencode/skills or
// ~/.config/gopencode/skills — but the model never knew which skills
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
	ID           string
	Name         string
	Description  string
	Source       string // "project", "global" or "claude-code"
	Dir          string
	ArgumentHint string
	AllowedTools []string
}

// skillSourceLabel is the human-readable source for /skills.
func skillSourceLabel(source string) string {
	switch source {
	case "project":
		return "project (.gopencode/skills)"
	case "global":
		return "global (~/.config/gopencode/skills)"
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

// skillInfoForDir parses one skill directory's SKILL.md into a
// skillInfo. The id is the directory name; the display name is
// the frontmatter name when present, else the id. A missing or
// unreadable SKILL.md reports false.
func skillInfoForDir(dir, source string) (skillInfo, bool) {
	body, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return skillInfo{}, false
	}
	fm, _ := parseSkillFrontmatter(string(body))
	id := filepath.Base(dir)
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
	}, true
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
// is the order skillDirectories returns). A skill whose
// frontmatter name does not match its directory name is reported
// and ignored (phase 1); until then the directory name is the id.
func listSkillsInfo(workdir string) []skillInfo {
	seen := map[string]bool{}
	var out []skillInfo
	for _, dir := range skillDirectories(workdir) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, en := range entries {
			if !en.IsDir() || seen[en.Name()] {
				continue
			}
			info, ok := skillInfoForDir(filepath.Join(dir, en.Name()), skillSourceForDir(workdir, filepath.Join(dir, en.Name())))
			if !ok {
				continue
			}
			seen[en.Name()] = true
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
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
	b.WriteString("Available skills — use the skill tool with the id when the task matches a skill's description (the skill's instructions load into the conversation):\n")
	for _, s := range skills {
		desc := s.Description
		if desc == "" {
			desc = s.Name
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

// renderSkillResult renders what the model receives when it
// activates a skill: the SKILL.md body without its frontmatter,
// the skill directory (so read paths under it resolve), and the
// references list with one line each. Unknown allowed-tools names
// are warned about here from phase 3 on.
func renderSkillResult(info skillInfo, body string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Skill %s (%s):\n\n%s", info.ID, info.Dir, strings.TrimRight(body, "\n"))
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
	return strings.TrimRight(b.String(), "\n")
}
