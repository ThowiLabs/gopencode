package tui

// Stage 2, phase A: the file tools — edit, write, glob, grep, list
// and apply_patch. edit registers before write, like opencode,
// whose plugins load alphabetically (edit < write): a small
// model takes the first tool that fits, so edit must come first
// or partial changes get rewritten whole with write.
//
// The names, descriptions and parameters follow the original
// opencode (packages/core/src/tool/plugin/write.ts, edit.ts,
// glob.ts, grep.ts, patch.ts, plus tool/patch.txt and
// tool/patch-grammar.txt), trimmed to what this executor actually
// does. Two deliberate deviations:
//
//   - opencode has NO list tool: read lists directories there.
//     gopencode adds list anyway (a plain directory listing with
//     an optional name pattern), because the plan agent and the
//     model ask for it and read's listing is line-capped.
//   - opencode names the patch tool "patch"; gopencode registers
//     it as "apply_patch" so the name says what it does.
//
// glob and grep are native Go (filepath.WalkDir + regexp): no
// ripgrep binary is bundled or executed, keeping the single
// static binary. Both respect .gitignore and skip hidden files
// by default, like ripgrep does.
//
// Registration happens in init() here, in this file only — no
// other file is touched. Plan mode gets the read-only tools
// (glob, grep, list); write, edit and apply_patch are build-only.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

// --- registration ----------------------------------------------------------

func init() {
	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "edit",
			Description: "Edit the contents of a file by finding and replacing exact text. " +
				"When editing text from Read output, preserve the exact indentation (tabs or spaces) and omit the line-number prefix, such as `1: `. " +
				"Never include the prefix in oldString or newString. Write line breaks as \\n; the file's existing CRLF or LF line endings are matched and preserved. " +
				"The edit fails if oldString is not found. By default, oldString must identify a UNIQUE location. " +
				"Multiple matches FAIL unless replaceAll is true. Add more surrounding context to disambiguate, or set replaceAll to true to replace every occurrence. " +
				"Use replaceAll when the change should apply to every occurrence, such as renaming a variable.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "File to edit",
					},
					"oldString": map[string]any{
						"type":        "string",
						"description": "Exact text to find and replace",
					},
					"newString": map[string]any{
						"type":        "string",
						"description": "Text to replace oldString with (must differ from oldString)",
					},
					"replaceAll": map[string]any{
						"type":        "boolean",
						"description": "Whether to replace every occurrence of oldString. When false, oldString must match exactly once. Defaults to false.",
					},
				},
				"required": []string{"path", "oldString", "newString"},
			},
			Strict: boolPtr(false),
		},
	}, false, handleEdit)

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "write",
			Description: "Writes a file to the local filesystem, overwriting if one exists.\n\n" +
				"Missing parent directories are created automatically.\n\n" +
				"Use this tool to create new files or overwrite existing files. For partial changes, use the edit tool instead.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Path to the file to write to",
					},
					"content": map[string]any{
						"type":        "string",
						"description": "Content to write to the file",
					},
				},
				"required": []string{"path", "content"},
			},
			Strict: boolPtr(false),
		},
	}, false, handleWrite)

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name:        "glob",
			Description: `Search file paths using a glob pattern (examples: "**/*.ts", "src/**/*.tsx").`,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pattern": map[string]any{
						"type":        "string",
						"description": "Glob pattern to match files against",
					},
					"path": map[string]any{
						"type":        "string",
						"description": "Directory to search. Defaults to the current working directory.",
					},
					"hidden": map[string]any{
						"type":        "boolean",
						"description": "Include hidden files and directories (default: false).",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of matching files to return (default: 100).",
					},
				},
				"required": []string{"pattern"},
			},
			Strict: boolPtr(false),
		},
	}, true, textHandler(handleGlob))

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "grep",
			Description: "Search file contents using regular expression syntax or literal text matching. " +
				"Use it to locate specific code, symbols, or text patterns, and narrow searches with `path` or `include`. " +
				"Returns matching file paths, line numbers, and line previews.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pattern": map[string]any{
						"type":        "string",
						"description": "Regular expression or literal text to match in file contents.",
					},
					"path": map[string]any{
						"type":        "string",
						"description": "File or directory to search. Defaults to the current working directory.",
					},
					"include": map[string]any{
						"type":        "string",
						"description": `Glob pattern to filter files (for example, "*.js" or "*.{ts,tsx}")`,
					},
					"literal": map[string]any{
						"type":        "boolean",
						"description": "Treat `pattern` as exact text instead of a regular expression (default: false).",
					},
					"caseSensitive": map[string]any{
						"type":        "boolean",
						"description": "Use case-sensitive matching (default: true).",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of matching lines to return (default: 100).",
					},
				},
				"required": []string{"pattern"},
			},
			Strict: boolPtr(false),
		},
	}, true, textHandler(handleGrep))

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name:        "list",
			Description: "List the entries of a directory, one per line, with their kind (file or dir). Optionally filter entry names with a glob pattern.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Directory to list. Defaults to the current working directory.",
					},
					"pattern": map[string]any{
						"type":        "string",
						"description": "Optional glob pattern to filter entry names (for example, \"*.go\").",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of entries to return (default: 100).",
					},
				},
				"required": []string{},
			},
			Strict: boolPtr(false),
		},
	}, true, textHandler(handleList))

	registerTool(openai.Tool{
		Type: "function",
		Function: openai.ToolFunction{
			Name: "apply_patch",
			Description: "Use the `apply_patch` tool to edit files. Your patch language is a stripped-down, file-oriented diff format designed to be easy to parse and safe to apply. You can think of it as a high-level envelope:\n\n" +
				"*** Begin Patch\n[ one or more file sections ]\n*** End Patch\n\n" +
				"Within that envelope, you get a sequence of file operations. You MUST include a header to specify the action you are taking. Each operation starts with one of three headers:\n\n" +
				"*** Add File: <path> - create a new file. Every following line is a + line (the initial contents).\n" +
				"*** Delete File: <path> - remove an existing file. Nothing follows.\n" +
				"*** Update File: <path> - patch an existing file in place (optionally with a rename).\n\n" +
				"Example patch:\n\n```\n*** Begin Patch\n*** Add File: hello.txt\n+Hello world\n*** Update File: src/app.py\n*** Move to: src/main.py\n@@ def greet():\n-print(\"Hi\")\n+print(\"Hello, world!\")\n*** Delete File: obsolete.txt\n*** End Patch\n```\n\n" +
				"It is important to remember:\n\n- You must include a header with your intended action (Add/Delete/Update)\n- You must prefix new lines with `+` even when creating a new file",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"patchText": map[string]any{
						"type":        "string",
						"description": "The full patch text describing add, update, and delete operations",
					},
				},
				"required": []string{"patchText"},
			},
			Strict: boolPtr(false),
		},
	}, false, handleApplyPatch)
}

// --- shared helpers --------------------------------------------------------

// defaultSearchLimit is opencode's DEFAULT_SEARCH_LIMIT (100):
// the default cap on glob/grep results.
const defaultSearchLimit = 100

// resolveWorkPath resolves a tool path against the executor's
// working directory. Absolute paths are used as-is.
func resolveWorkPath(e *realToolExecutor, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(e.workdir, path)
}

// relDisplay renders an absolute path as the model gave it:
// relative to the working directory when it is inside it, so
// results read like opencode's relative paths.
func relDisplay(e *realToolExecutor, full string) string {
	if rel, err := filepath.Rel(e.workdir, full); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(full)
}

// --- write -----------------------------------------------------------------

func handleWrite(e *realToolExecutor, ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return ToolResult{}, fmt.Errorf("write: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.Path) == "" {
		return ToolResult{}, fmt.Errorf("write: missing \"path\"")
	}
	if err := e.checkPermission(ctx, "write", in.Path); err != nil {
		return ToolResult{}, err
	}
	full := resolveWorkPath(e, in.Path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return ToolResult{}, fmt.Errorf("write %s: %w", in.Path, err)
	}
	_, statErr := os.Stat(full)
	existed := statErr == nil
	perm := os.FileMode(0o644)
	if existed {
		if info, err := os.Stat(full); err == nil {
			perm = info.Mode().Perm()
		}
	}
	// The diff is against the content before the write: read it
	// now, while it still exists (a new file diffs as all +).
	var oldContent string
	if existed {
		if data, err := os.ReadFile(full); err == nil {
			oldContent = string(data)
		}
	}
	if err := os.WriteFile(full, []byte(in.Content), perm); err != nil {
		return ToolResult{}, fmt.Errorf("write %s: %w", in.Path, err)
	}
	verb := "Created"
	if existed {
		verb = "Wrote"
	}
	return ToolResult{
		Text:  fmt.Sprintf("%s file successfully: %s (%d bytes)", verb, in.Path, len(in.Content)),
		Patch: buildUnifiedDiff(oldContent, in.Content, 1, 1, 3),
	}, nil
}

// --- edit ------------------------------------------------------------------

// editArgs accepts both opencode's oldString/newString and the
// snake_case spellings, so either form works.
type editArgs struct {
	Path       string `json:"path"`
	OldString  string `json:"oldString"`
	NewString  string `json:"newString"`
	OldText    string `json:"old_text"`
	NewText    string `json:"new_text"`
	ReplaceAll bool   `json:"replaceAll"`
}

func handleEdit(e *realToolExecutor, ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var in editArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return ToolResult{}, fmt.Errorf("edit: could not parse arguments: %w", err)
	}
	oldStr, newStr := in.OldString, in.NewString
	if oldStr == "" {
		oldStr = in.OldText
	}
	if newStr == "" {
		newStr = in.NewText
	}
	if strings.TrimSpace(in.Path) == "" {
		return ToolResult{}, fmt.Errorf("edit: missing \"path\"")
	}
	if oldStr == "" {
		return ToolResult{}, fmt.Errorf("edit: oldString must not be empty. Use write to create or overwrite a file.")
	}
	if oldStr == newStr {
		return ToolResult{}, fmt.Errorf("edit: No changes to apply: oldString and newString are identical.")
	}
	if err := e.checkPermission(ctx, "edit", in.Path); err != nil {
		return ToolResult{}, err
	}
	full := resolveWorkPath(e, in.Path)
	info, err := os.Stat(full)
	if err != nil {
		return ToolResult{}, fmt.Errorf("edit: File not found: %s", in.Path)
	}
	if info.IsDir() {
		return ToolResult{}, fmt.Errorf("edit: Path is a directory, not a file: %s", in.Path)
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return ToolResult{}, fmt.Errorf("edit %s: %w", in.Path, err)
	}
	source := string(raw)
	replaced, count, failMsg := applyEdit(source, oldStr, newStr, in.ReplaceAll)
	if failMsg != "" {
		return ToolResult{}, fmt.Errorf("edit: %s", failMsg)
	}
	if count == 0 {
		hint := ""
		if len(strings.TrimSpace(newStr)) >= 20 && strings.Contains(source, newStr) {
			hint = " newString is already in the file, so this edit may already be applied."
		}
		return ToolResult{}, fmt.Errorf("edit: Could not find oldString in %s. It must match exactly, including whitespace and indentation.%s", in.Path, hint)
	}
	if count > 1 && !in.ReplaceAll {
		return ToolResult{}, fmt.Errorf("edit: Found %d matches for oldString, but expected exactly one. Add more surrounding context to make oldString unique, or set replaceAll to true to replace every occurrence.", count)
	}
	if replaced == source {
		return ToolResult{}, fmt.Errorf("edit: No changes to apply: the edit leaves %s unchanged.", in.Path)
	}
	if err := os.WriteFile(full, []byte(replaced), info.Mode().Perm()); err != nil {
		return ToolResult{}, fmt.Errorf("edit %s: %w", in.Path, err)
	}
	noun := "replacement"
	if count != 1 {
		noun = "replacements"
	}
	// The diff is built from the before/after contents with
	// real line numbers: buildUnifiedDiff trims the common
	// prefix/suffix lines, so a small edit in a big file yields
	// one hunk with context (replaceAll: one hunk per zone).
	return ToolResult{
		Text:  fmt.Sprintf("Edited %s (%d %s)", in.Path, count, noun),
		Patch: buildUnifiedDiff(source, replaced, 1, 1, 3),
	}, nil
}

// applyEdit replaces oldStr with newStr in source and reports how
// many matches there were. It first tries an exact match on the
// raw bytes (so a strings pair that differs only in \r edits the
// line endings themselves, like opencode); otherwise it matches
// against the LF view the model sees from Read, and writes the
// result back with the file's dominant line ending. opencode
// preserves endings per region and retries with unicode/trailing
// whitespace variants — gopencode does not; a miss is a miss.
// The returned fail message is non-empty only for a hard failure
// (none here: a miss is reported by count == 0).
func applyEdit(source, oldStr, newStr string, replaceAll bool) (string, int, string) {
	if strings.Contains(source, oldStr) {
		count := strings.Count(source, oldStr)
		n := count
		if !replaceAll {
			n = 1
		}
		return strings.Replace(source, oldStr, newStr, n), count, ""
	}
	// LF view: match ignoring \r, then restore the dominant ending.
	view := strings.ReplaceAll(source, "\r\n", "\n")
	search := strings.ReplaceAll(oldStr, "\r\n", "\n")
	repl := strings.ReplaceAll(newStr, "\r\n", "\n")
	if !strings.Contains(view, search) {
		return source, 0, ""
	}
	count := strings.Count(view, search)
	n := count
	if !replaceAll {
		n = 1
	}
	out := strings.Replace(view, search, repl, n)
	if strings.Count(source, "\r\n") > strings.Count(source, "\n")-strings.Count(source, "\r\n") {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, count, ""
}

// --- glob matching ---------------------------------------------------------

// globToRegexp converts a glob pattern to a regexp: ** crosses
// directories, * and ? stay inside one path segment, [...] is a
// character class and {a,b} is an alternation. The result is
// anchored (full match).
func globToRegexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); {
		c := pattern[i]
		switch c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				// "**/" matches zero or more directories;
				// a trailing "**" matches everything below.
				if i+2 < len(pattern) && pattern[i+2] == '/' {
					b.WriteString("(?:[^/]+/)*")
					i += 3
				} else {
					b.WriteString(".*")
					i += 2
				}
			} else {
				b.WriteString("[^/]*")
				i++
			}
		case '?':
			b.WriteString("[^/]")
			i++
		case '[':
			j := i + 1
			if j < len(pattern) && pattern[j] == '!' {
				j++
			}
			if j < len(pattern) && pattern[j] == ']' {
				j++
			}
			for j < len(pattern) && pattern[j] != ']' {
				j++
			}
			if j >= len(pattern) {
				b.WriteString("\\[")
				i++
				continue
			}
			class := pattern[i+1 : j]
			class = strings.ReplaceAll(class, "\\", "\\\\")
			if strings.HasPrefix(class, "!") {
				b.WriteString("[^" + class[1:] + "]")
			} else {
				b.WriteString("[" + class + "]")
			}
			i = j + 1
		case '{':
			j := strings.Index(pattern[i:], "}")
			if j < 0 {
				b.WriteString("\\{")
				i++
				continue
			}
			inner := pattern[i+1 : i+j]
			parts := strings.Split(inner, ",")
			b.WriteString("(?:")
			for k, p := range parts {
				if k > 0 {
					b.WriteString("|")
				}
				sub, err := globToRegexp(p)
				if err != nil {
					return nil, err
				}
				// Strip the ^...$ anchors of the sub-pattern.
				s := sub.String()
				b.WriteString(strings.TrimSuffix(strings.TrimPrefix(s, "^"), "$"))
			}
			b.WriteString(")")
			i += j + 1
		case '\\':
			if i+1 < len(pattern) {
				b.WriteString(regexp.QuoteMeta(string(pattern[i+1])))
				i += 2
			} else {
				b.WriteString("\\\\")
				i++
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
			i++
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// globMatch reports whether rel (a slash-separated path relative
// to the search root) matches the pattern. A pattern without a
// slash matches the base name at any depth, like ripgrep.
func globMatch(pattern, rel string) bool {
	re, err := globToRegexp(pattern)
	if err != nil {
		return false
	}
	if !strings.Contains(pattern, "/") {
		return re.MatchString(filepath.Base(rel))
	}
	return re.MatchString(rel)
}

// --- .gitignore ------------------------------------------------------------

// ignoreRule is one parsed .gitignore line: pattern (relative to
// the .gitignore's directory), whether it is negated (!), dir-only
// (trailing /), and whether it is anchored (contains a slash
// other than the trailing one, or starts with /).
type ignoreRule struct {
	pattern  string
	negated  bool
	dirOnly  bool
	anchored bool
	re       *regexp.Regexp
}

func parseIgnoreLine(line string) (ignoreRule, bool) {
	// Trailing spaces are stripped unless escaped; leading spaces
	// are literal in git, but no real .gitignore relies on them.
	line = strings.TrimRight(line, " ")
	if line == "" || strings.HasPrefix(line, "#") {
		return ignoreRule{}, false
	}
	r := ignoreRule{}
	if strings.HasPrefix(line, "!") {
		r.negated = true
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly = true
		line = strings.TrimSuffix(line, "/")
	}
	if strings.HasPrefix(line, "/") {
		r.anchored = true
		line = strings.TrimPrefix(line, "/")
	} else if strings.Contains(line, "/") {
		r.anchored = true
	}
	r.pattern = line
	re, err := globToRegexp(line)
	if err != nil {
		return ignoreRule{}, false
	}
	r.re = re
	return r, true
}

// ignoreSet is the .gitignore rules of one directory, applied to
// paths relative to that directory.
type ignoreSet struct {
	rules []ignoreRule
}

func loadIgnoreSet(dir string) ignoreSet {
	var set ignoreSet
	data, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		return set
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if r, ok := parseIgnoreLine(line); ok {
			set.rules = append(set.rules, r)
		}
	}
	return set
}

// match reports whether rel (slash-separated, relative to the
// set's directory) is ignored by this set, and whether any rule
// matched at all (a negated match un-ignores). Parent segments
// are checked as directories, so a dir-only pattern like
// "build/" ignores everything below build/, like git does.
func (s ignoreSet) match(rel string, isDir bool) (ignored, matched bool) {
	check := func(p string, dir bool) {
		for _, r := range s.rules {
			if r.dirOnly && !dir {
				continue
			}
			var m bool
			if r.anchored {
				m = r.re.MatchString(p)
			} else {
				m = r.re.MatchString(filepath.Base(p))
			}
			if m {
				ignored = !r.negated
				matched = true
			}
		}
	}
	parts := strings.Split(rel, "/")
	for k := 1; k < len(parts); k++ {
		check(strings.Join(parts[:k], "/"), true)
	}
	check(rel, isDir)
	return ignored, matched
}

// ignoreStack tracks the .gitignore sets from the search root down
// to the directory being walked; a path is ignored when any set
// ignores it (a deeper negated rule can un-ignore it).
type ignoreStack struct {
	sets []ignoreSet // sets[i] belongs to the i-th path segment depth
	dirs []string    // directory rel paths the sets belong to
}

func (s *ignoreStack) push(dir, rel string) {
	s.sets = append(s.sets, loadIgnoreSet(dir))
	s.dirs = append(s.dirs, rel)
}

func (s *ignoreStack) pop() {
	s.sets = s.sets[:len(s.sets)-1]
	s.dirs = s.dirs[:len(s.dirs)-1]
}

// ignored checks every set from the root down: rel is relative to
// the search root, and each set sees it relative to its own dir.
// The deepest set with a matching rule wins, like git.
func (s *ignoreStack) ignored(rel string, isDir bool) bool {
	ignored := false
	for i, set := range s.sets {
		base := s.dirs[i]
		sub := rel
		if base != "" && base != "." {
			if rel == base {
				continue
			} else if strings.HasPrefix(rel, base+"/") {
				sub = strings.TrimPrefix(rel, base+"/")
			} else {
				continue
			}
		}
		if ign, matched := set.match(sub, isDir); matched {
			ignored = ign
		}
	}
	return ignored
}

// --- file walking ----------------------------------------------------------

// walkOptions controls the shared file walk for glob and grep.
type walkOptions struct {
	hidden  bool // include hidden files and directories
	include string
}

// walkFiles walks root recursively (sorted, deterministic) calling
// fn for each file (not directory). Hidden entries and .git are
// skipped unless hidden is set; .gitignore rules are respected.
// The include glob, when set, filters file names. The walk
// respects ctx: when it is cancelled (esc in the TUI cancels the
// turn's context) the walk stops at the next entry and returns the
// context error, so a grep/glob over a huge tree dies immediately
// instead of walking on — opencode's ripgrep calls are interrupted
// the same way (the session's abort signal kills the child).
func walkFiles(ctx context.Context, root string, opts walkOptions, fn func(rel, full string) error) error {
	var stack ignoreStack
	return walkDir(ctx, root, ".", &stack, opts, fn)
}

func walkDir(ctx context.Context, dir, rel string, stack *ignoreStack, opts walkOptions, fn func(rel, full string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		// An unreadable subdirectory is skipped, like ripgrep;
		// only the search root itself is a hard error.
		if rel == "." {
			return err
		}
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	stack.push(dir, rel)
	defer stack.pop()
	for _, en := range entries {
		// Check cancellation per entry: a walk over thousands of
		// files must stop within one entry of the user pressing
		// esc, not at the next directory boundary.
		if err := ctx.Err(); err != nil {
			return err
		}
		name := en.Name()
		childRel := name
		if rel != "." {
			childRel = rel + "/" + name
		}
		isDir := en.IsDir()
		if name == ".git" {
			continue
		}
		if !opts.hidden && strings.HasPrefix(name, ".") {
			continue
		}
		if stack.ignored(childRel, isDir) {
			continue
		}
		full := filepath.Join(dir, name)
		if isDir {
			if err := walkDir(ctx, full, childRel, stack, opts, fn); err != nil {
				return err
			}
			continue
		}
		if opts.include != "" && !globMatch(opts.include, childRel) {
			continue
		}
		if err := fn(childRel, full); err != nil {
			return err
		}
	}
	return nil
}

// --- glob ------------------------------------------------------------------

func handleGlob(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Pattern string  `json:"pattern"`
		Path    string  `json:"path"`
		Hidden  bool    `json:"hidden"`
		Limit   float64 `json:"limit"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("glob: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.Pattern) == "" {
		return "", fmt.Errorf("glob: missing \"pattern\"")
	}
	if _, err := globToRegexp(in.Pattern); err != nil {
		return "", fmt.Errorf("glob: Invalid glob in pattern %s: %v", in.Pattern, err)
	}
	limit := int(in.Limit)
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if err := e.checkPermission(ctx, "glob", in.Pattern); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("glob: search cancelled: %w", err)
	}
	root := e.workdir
	if in.Path != "" {
		root = resolveWorkPath(e, in.Path)
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("glob: Search path is not a directory: %s", in.Path)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("glob: Search path is not a directory: %s", in.Path)
	}
	var matches []string
	truncated := false
	err = walkFiles(ctx, root, walkOptions{hidden: in.Hidden}, func(rel, full string) error {
		if len(matches) >= limit {
			truncated = true
			return nil
		}
		if globMatch(in.Pattern, rel) {
			matches = append(matches, rel)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", fmt.Errorf("glob: search cancelled: %w", err)
		}
		return "", fmt.Errorf("glob: Unable to find files matching %s: %w", in.Pattern, err)
	}
	sort.Strings(matches)
	lines := matches
	if len(lines) == 0 {
		lines = []string{"No files found"}
	}
	out := strings.Join(lines, "\n")
	if truncated {
		out += fmt.Sprintf("\n\n(Results are truncated: showing first %d results. Consider using a more specific path or pattern.)", len(matches))
	}
	return out, nil
}

// --- grep ------------------------------------------------------------------

// maxGrepLineChars is opencode/ripgrep's MAX_LINE_CHARS (2000): a
// longer matching line is previewed as a window around its first
// match.
const maxGrepLineChars = 2000

func handleGrep(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Pattern       string  `json:"pattern"`
		Path          string  `json:"path"`
		Include       string  `json:"include"`
		Literal       bool    `json:"literal"`
		CaseSensitive *bool   `json:"caseSensitive"`
		Limit         float64 `json:"limit"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("grep: could not parse arguments: %w", err)
	}
	if strings.TrimSpace(in.Pattern) == "" {
		return "", fmt.Errorf("grep: Pattern must not be empty")
	}
	caseSensitive := true
	if in.CaseSensitive != nil {
		caseSensitive = *in.CaseSensitive
	}
	pattern := in.Pattern
	if in.Literal {
		pattern = regexp.QuoteMeta(pattern)
	}
	if !caseSensitive {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("grep: Invalid regex pattern: %v", err)
	}
	if in.Include != "" {
		if _, err := globToRegexp(in.Include); err != nil {
			return "", fmt.Errorf("grep: Invalid glob in include %s: %v", in.Include, err)
		}
	}
	limit := int(in.Limit)
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if err := e.checkPermission(ctx, "grep", in.Pattern); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("grep: search cancelled: %w", err)
	}
	root := e.workdir
	if in.Path != "" {
		root = resolveWorkPath(e, in.Path)
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("grep: path not found: %s", in.Path)
	}
	var lines []string
	truncated := false
	count := 0
	searchFile := func(rel, full string) error {
		if count >= limit {
			truncated = true
			return nil
		}
		// A single huge file must stop too: check before the
		// read and while scanning its lines, not only between
		// files.
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return nil // unreadable file: skip, like ripgrep
		}
		if isBinary(data) {
			return nil
		}
		for i, rawLine := range strings.Split(string(data), "\n") {
			if i%64 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			if count >= limit {
				truncated = true
				return nil
			}
			line := strings.TrimSuffix(rawLine, "\r")
			loc := re.FindStringIndex(line)
			if loc == nil {
				continue
			}
			lines = append(lines, fmt.Sprintf("%s:%d:%s", rel, i+1, grepLinePreview(line, loc[0])))
			count++
		}
		return nil
	}
	if info.IsDir() {
		err = walkFiles(ctx, root, walkOptions{include: in.Include}, searchFile)
	} else {
		rel := relDisplay(e, root)
		if in.Include == "" || globMatch(in.Include, rel) {
			err = searchFile(rel, root)
		}
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", fmt.Errorf("grep: search cancelled: %w", err)
		}
		return "", fmt.Errorf("grep: Unable to grep for %s: %w", in.Pattern, err)
	}
	if len(lines) == 0 {
		return "No matches found", nil
	}
	out := strings.Join(lines, "\n")
	if truncated {
		out += fmt.Sprintf("\n\n(Results are truncated: showing first %d results. Consider using a more specific path or pattern.)", count)
	}
	return out, nil
}

// isBinary reports whether data looks binary (a NUL byte in the
// first 8 KB), so grep skips it like ripgrep does.
func isBinary(data []byte) bool {
	n := len(data)
	if n > 8192 {
		n = 8192
	}
	for i := 0; i < n; i++ {
		if data[i] == 0 {
			return true
		}
	}
	return false
}

// grepLinePreview shortens a matching line longer than
// maxGrepLineChars to a window around its first match.
func grepLinePreview(line string, matchAt int) string {
	if len(line) <= maxGrepLineChars {
		return line
	}
	start := matchAt - maxGrepLineChars/2
	if start < 0 {
		start = 0
	}
	if start > len(line)-maxGrepLineChars {
		start = len(line) - maxGrepLineChars
	}
	end := start + maxGrepLineChars
	out := line[start:end]
	if start > 0 {
		out = "..." + out
	}
	if end < len(line) {
		out += "..."
	}
	return out
}

// --- list ------------------------------------------------------------------

func handleList(e *realToolExecutor, ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Path    string  `json:"path"`
		Pattern string  `json:"pattern"`
		Limit   float64 `json:"limit"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("list: could not parse arguments: %w", err)
	}
	limit := int(in.Limit)
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if in.Pattern != "" {
		if _, err := globToRegexp(in.Pattern); err != nil {
			return "", fmt.Errorf("list: Invalid glob in pattern %s: %v", in.Pattern, err)
		}
	}
	dir := in.Path
	if dir == "" {
		dir = "."
	}
	if err := e.checkPermission(ctx, "list", dir); err != nil {
		return "", err
	}
	full := resolveWorkPath(e, dir)
	info, err := os.Stat(full)
	if err != nil {
		return "", fmt.Errorf("list %s: %w", dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("list: Path is not a directory: %s", dir)
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return "", fmt.Errorf("list %s: %w", dir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var lines []string
	truncated := false
	for _, en := range entries {
		if len(lines) >= limit {
			truncated = true
			break
		}
		if in.Pattern != "" && !globMatch(in.Pattern, en.Name()) {
			continue
		}
		kind := "file"
		if en.IsDir() {
			kind = "dir"
		}
		lines = append(lines, fmt.Sprintf("%s\t%s", kind, en.Name()))
	}
	if len(lines) == 0 {
		return "No entries found", nil
	}
	out := strings.Join(lines, "\n")
	if truncated {
		out += fmt.Sprintf("\n\n(Results are truncated: showing first %d entries.)", len(lines))
	}
	return out, nil
}

// --- apply_patch -----------------------------------------------------------

// patchHunk is one parsed operation of an opencode patch
// (tool/patch-grammar.txt): add, delete or update a file.
type patchHunk struct {
	kind      string // "add", "delete", "update"
	path      string
	movePath  string
	contents  string // add: the new file contents
	chunks    []patchChunk
	endOfFile bool // an update chunk ended with "*** End of File"
}

// patchChunk is one @@ block of an update hunk: an optional
// context line (the text after @@) plus the prefixed lines.
type patchChunk struct {
	context string
	lines   []patchLine
}

// patchLine is one line of a chunk: ' ' context, '-' removal,
// '+' addition.
type patchLine struct {
	kind byte // ' ', '-', '+'
	text string
}

// parseOpencodePatch parses the opencode patch format
// (patch-grammar.txt). It returns an error for anything outside
// the grammar: missing envelope, a bad header, an add line
// without its '+' prefix, or a change line without a ' ', '-'
// or '+' prefix.
func parseOpencodePatch(text string) ([]patchHunk, error) {
	lines := strings.Split(text, "\n")
	// A trailing newline makes a final empty line; drop it.
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) < 2 || lines[0] != "*** Begin Patch" {
		return nil, fmt.Errorf("patch verification failed: patch must start with \"*** Begin Patch\"")
	}
	if lines[len(lines)-1] != "*** End Patch" {
		return nil, fmt.Errorf("patch verification failed: patch must end with \"*** End Patch\"")
	}
	lines = lines[1 : len(lines)-1]
	var hunks []patchHunk
	i := 0
	for i < len(lines) {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "*** Add File: "):
			path := strings.TrimSpace(strings.TrimPrefix(line, "*** Add File: "))
			if path == "" {
				return nil, fmt.Errorf("patch verification failed: \"*** Add File:\" needs a path")
			}
			i++
			var contents []string
			for i < len(lines) && !strings.HasPrefix(lines[i], "*** ") {
				if !strings.HasPrefix(lines[i], "+") {
					return nil, fmt.Errorf("patch verification failed: line in \"Add File: %s\" does not start with '+': %q", path, lines[i])
				}
				contents = append(contents, lines[i][1:])
				i++
			}
			content := strings.Join(contents, "\n")
			if content != "" && !strings.HasSuffix(content, "\n") {
				content += "\n"
			}
			hunks = append(hunks, patchHunk{kind: "add", path: path, contents: content})
		case strings.HasPrefix(line, "*** Delete File: "):
			path := strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File: "))
			if path == "" {
				return nil, fmt.Errorf("patch verification failed: \"*** Delete File:\" needs a path")
			}
			hunks = append(hunks, patchHunk{kind: "delete", path: path})
			i++
		case strings.HasPrefix(line, "*** Update File: "):
			path := strings.TrimSpace(strings.TrimPrefix(line, "*** Update File: "))
			if path == "" {
				return nil, fmt.Errorf("patch verification failed: \"*** Update File:\" needs a path")
			}
			i++
			hunk := patchHunk{kind: "update", path: path}
			if i < len(lines) && strings.HasPrefix(lines[i], "*** Move to: ") {
				hunk.movePath = strings.TrimSpace(strings.TrimPrefix(lines[i], "*** Move to: "))
				i++
			}
			for i < len(lines) && !strings.HasPrefix(lines[i], "*** ") {
				if !strings.HasPrefix(lines[i], "@@") {
					return nil, fmt.Errorf("patch verification failed: expected \"@@\" context in \"Update File: %s\", got %q", path, lines[i])
				}
				chunk := patchChunk{context: strings.TrimSpace(strings.TrimPrefix(lines[i], "@@"))}
				i++
				for i < len(lines) {
					l := lines[i]
					if l == "*** End of File" {
						hunk.endOfFile = true
						i++
						break
					}
					if strings.HasPrefix(l, "*** ") || strings.HasPrefix(l, "@@") {
						break
					}
					if len(l) == 0 || (l[0] != ' ' && l[0] != '-' && l[0] != '+') {
						return nil, fmt.Errorf("patch verification failed: change line in \"Update File: %s\" must start with ' ', '-' or '+': %q", path, l)
					}
					chunk.lines = append(chunk.lines, patchLine{kind: l[0], text: l[1:]})
					i++
				}
				hunk.chunks = append(hunk.chunks, chunk)
			}
			if len(hunk.chunks) == 0 {
				return nil, fmt.Errorf("patch verification failed: \"Update File: %s\" has no changes", path)
			}
			hunks = append(hunks, hunk)
		case strings.TrimSpace(line) == "":
			i++
		default:
			return nil, fmt.Errorf("patch verification failed: unexpected line: %q", line)
		}
	}
	return hunks, nil
}

// deriveOpencodePatch applies one update hunk's chunks to the
// file's lines. Each chunk's old lines are its @@ context (when
// given) plus its ' ' and '-' lines; they must match
// consecutively in the file, searched forward from the previous
// chunk. The new lines are the @@ context plus the ' ' and '+'
// lines. A chunk ending with "*** End of File" must match at the
// end of the file.
func deriveOpencodePatch(path string, chunks []patchChunk, endOfFile bool, original string) (string, error) {
	lines := strings.Split(original, "\n")
	// Split keeps a trailing empty element when the file ends
	// with \n; keep it so the round-trip is exact.
	pos := 0
	for ci, chunk := range chunks {
		var oldLines, newLines []string
		if chunk.context != "" {
			oldLines = append(oldLines, chunk.context)
			newLines = append(newLines, chunk.context)
		}
		for _, l := range chunk.lines {
			switch l.kind {
			case ' ':
				oldLines = append(oldLines, l.text)
				newLines = append(newLines, l.text)
			case '-':
				oldLines = append(oldLines, l.text)
			case '+':
				newLines = append(newLines, l.text)
			}
		}
		if len(oldLines) == 0 {
			// A pure-addition chunk: insert at the current
			// position (after the previous chunk).
			if pos > len(lines) {
				pos = len(lines)
			}
			lines = append(lines[:pos], append(newLines, lines[pos:]...)...)
			pos += len(newLines)
			continue
		}
		found := -1
		for start := pos; start+len(oldLines) <= len(lines); start++ {
			match := true
			for k := range oldLines {
				if lines[start+k] != oldLines[k] {
					match = false
					break
				}
			}
			if match {
				found = start
				break
			}
		}
		if found < 0 {
			return "", fmt.Errorf("patch verification failed: could not find context in %s (chunk %d): %q", path, ci+1, firstLine(strings.Join(oldLines, "\n")))
		}
		if endOfFile && ci == len(chunks)-1 {
			// The file ends at its last line; a trailing "" from
			// the final newline is not a line.
			endPos := len(lines)
			if endPos > 0 && lines[endPos-1] == "" {
				endPos--
			}
			if found+len(oldLines) != endPos {
				return "", fmt.Errorf("patch verification failed: \"*** End of File\" in %s but the file continues after the matched context", path)
			}
		}
		next := make([]string, 0, len(lines)-len(oldLines)+len(newLines))
		next = append(next, lines[:found]...)
		next = append(next, newLines...)
		next = append(next, lines[found+len(oldLines):]...)
		lines = next
		pos = found + len(newLines)
	}
	return strings.Join(lines, "\n"), nil
}

func handleApplyPatch(e *realToolExecutor, ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var in struct {
		PatchText  string `json:"patchText"`
		PatchText2 string `json:"patch_text"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return ToolResult{}, fmt.Errorf("apply_patch: could not parse arguments: %w", err)
	}
	patchText := in.PatchText
	if patchText == "" {
		patchText = in.PatchText2
	}
	if patchText == "" {
		return ToolResult{}, fmt.Errorf("apply_patch: patchText is required")
	}
	hunks, err := parseOpencodePatch(patchText)
	if err != nil {
		return ToolResult{}, err
	}
	if len(hunks) == 0 {
		return ToolResult{}, fmt.Errorf("apply_patch: patch rejected: empty patch")
	}
	// Prepare everything first (read + derive), so a bad hunk
	// fails before any file is touched — opencode prepares the
	// whole patch before writing anything.
	type prepared struct {
		hunk     patchHunk
		content  string // new contents for add/update; "" for delete
		original string // contents before this hunk, for the diff
	}
	var preparedHunks []prepared
	seen := map[string]string{} // path -> in-patch contents (later hunks see earlier ones)
	deleted := map[string]bool{}
	for _, hunk := range hunks {
		if err := e.checkPermission(ctx, "apply_patch", hunk.path); err != nil {
			return ToolResult{}, err
		}
		full := resolveWorkPath(e, hunk.path)
		switch hunk.kind {
		case "add":
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return ToolResult{}, fmt.Errorf("apply_patch: %w", err)
			}
			preparedHunks = append(preparedHunks, prepared{hunk: hunk, content: hunk.contents})
			seen[hunk.path] = hunk.contents
			delete(deleted, hunk.path)
		case "delete":
			if deleted[hunk.path] {
				return ToolResult{}, fmt.Errorf("apply_patch: patch verification failed: Failed to delete %s: file does not exist", hunk.path)
			}
			var original string
			if prev, ok := seen[hunk.path]; ok {
				original = prev
			} else if _, err := os.Stat(full); err != nil {
				return ToolResult{}, fmt.Errorf("apply_patch: patch verification failed: Failed to delete %s: file does not exist", hunk.path)
			} else if data, err := os.ReadFile(full); err == nil {
				original = string(data)
			}
			preparedHunks = append(preparedHunks, prepared{hunk: hunk, original: original})
			seen[hunk.path] = ""
			deleted[hunk.path] = true
		case "update":
			var original string
			if deleted[hunk.path] {
				return ToolResult{}, fmt.Errorf("apply_patch: patch verification failed: Failed to read file to update %s: file does not exist", hunk.path)
			}
			if prev, ok := seen[hunk.path]; ok {
				original = prev
			} else {
				data, err := os.ReadFile(full)
				if err != nil {
					return ToolResult{}, fmt.Errorf("apply_patch: patch verification failed: Failed to read file to update %s: file does not exist", hunk.path)
				}
				original = string(data)
			}
			updated, err := deriveOpencodePatch(hunk.path, hunk.chunks, hunk.endOfFile, original)
			if err != nil {
				return ToolResult{}, err
			}
			preparedHunks = append(preparedHunks, prepared{hunk: hunk, content: updated, original: original})
			if hunk.movePath != "" && hunk.movePath != hunk.path {
				seen[hunk.path] = ""
				deleted[hunk.path] = true
				seen[hunk.movePath] = updated
				delete(deleted, hunk.movePath)
			} else {
				seen[hunk.path] = updated
			}
		}
	}
	// Apply.
	var summary []string
	var files []diffFile
	for _, p := range preparedHunks {
		full := resolveWorkPath(e, p.hunk.path)
		switch p.hunk.kind {
		case "add", "update":
			target := full
			if p.hunk.kind == "update" && p.hunk.movePath != "" && p.hunk.movePath != p.hunk.path {
				target = resolveWorkPath(e, p.hunk.movePath)
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					return ToolResult{}, fmt.Errorf("apply_patch: %w", err)
				}
			}
			if err := os.WriteFile(target, []byte(p.content), 0o644); err != nil {
				return ToolResult{}, fmt.Errorf("apply_patch: Failed to write %s: %w", p.hunk.path, err)
			}
			if p.hunk.kind == "update" && p.hunk.movePath != "" && p.hunk.movePath != p.hunk.path {
				_ = os.Remove(full)
				summary = append(summary, "M "+p.hunk.movePath)
			} else if p.hunk.kind == "add" {
				summary = append(summary, "A "+p.hunk.path)
			} else {
				summary = append(summary, "M "+p.hunk.path)
			}
		case "delete":
			if err := os.Remove(full); err != nil {
				return ToolResult{}, fmt.Errorf("apply_patch: Failed to delete %s: %w", p.hunk.path, err)
			}
			summary = append(summary, "D "+p.hunk.path)
		}
		// One diff entry per touched file: the renderPatchTool
		// block shows this patch (moved files under the target
		// path, like the summary above).
		path := p.hunk.path
		status := "modified"
		switch p.hunk.kind {
		case "add":
			status = "added"
		case "delete":
			status = "deleted"
		case "update":
			if p.hunk.movePath != "" && p.hunk.movePath != p.hunk.path {
				path = p.hunk.movePath
			}
		}
		patch := buildUnifiedDiff(p.original, p.content, 1, 1, 3)
		add, del := diffCounts(patch)
		files = append(files, diffFile{path: path, status: status, patch: patch, additions: add, deletions: del})
	}
	return ToolResult{
		Text:  "Success. Updated the following files:\n" + strings.Join(summary, "\n"),
		Files: files,
	}, nil
}
