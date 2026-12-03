// AGENTS.md / CLAUDE.md discovery and injection.
//
// This ports opencode's instruction discovery (packages/core/src/
// instruction-discovery.ts, session/instructions.ts,
// session/cwd-instructions.ts, config/plugin/instruction.ts) in
// behaviour, not in code: gopencode is pure Go and has no plugin
// system, no database and no watcher, so discovery is a plain
// filesystem walk done once per turn, and the discovered files are
// rendered into the system prompt as one block.
//
// Opencode's rules, reproduced here:
//
//   - Per directory, AGENTS.md wins; CLAUDE.md stands in for it
//     only in a directory that has no AGENTS.md
//     (instruction-discovery.ts: filenames()).
//   - The walk starts at the working directory and climbs to the
//     filesystem root, stopping inclusively at $HOME when the
//     workdir sits under it (config/plugin/instruction.ts: the
//     ancestor walk stops at home, else at the project root).
//     Nearest files come first in the render order.
//   - The global file comes first, before every project file
//     (instruction-discovery.ts: "config adds global then
//     nearest-to-farthest project files"). Opencode's global is
//     ~/.config/opencode/AGENTS.md, with ~/.claude/CLAUDE.md as
//     the fallback when the global AGENTS.md is missing; the
//     gopencode analogue is ~/.config/gopencode/AGENTS.md
//     (configDir(), prefs.go) with the same ~/.claude/CLAUDE.md
//     fallback.
//   - One file is capped at 512 KiB (instructions.ts: MAX_BYTES);
//     an oversized file is skipped, never truncated into the
//     prompt. A missing or unreadable file is skipped silently.
//   - Render format, verbatim from instruction-discovery.ts
//     render(): "Instructions from: <path>\n<content>", one block
//     per file, joined with a blank line.
//
// WIRING (not done here — agent.go is owned by another agent):
// opencode assembles the request as system: [agent system prompt,
// Instructions.join(initial)] (session/model-request.ts:
// baseTranscript) — the instructions are a SECOND system part
// after the agent's own system prompt, present only when there
// is something to inject. Gopencode's loop takes a single system
// string, so the equivalent is one call in startAgentLoop
// (agent.go), where sysPrompt is built:
//
//	sysPrompt := systemPromptWithInstructions(
//	    agentSystemPrompt(mode, agentPromptInfo{...}), m.cwd)
//
// That appends the block after the agent prompt, separated by a
// blank line, and returns the prompt unchanged when nothing was
// discovered. Re-discovering per turn (instead of caching) is
// deliberate: a file created or edited between turns is picked
// up by the next turn, which is what opencode's watcher +
// re-read achieves. Task subagents get the same treatment
// through subagentSystemPrompt (tools_agent.go), which is built
// from agentSystemPrompt — the wiring agent should apply the
// same call there if subagents are meant to see the files.
//
// NOT ported: opencode's per-read discovery (instructions.ts:
// discover(), which walks up from a file a read tool just
// opened, skipping the cwd the session already covers), the
// live watcher that re-injects on file change mid-turn, and the
// "removed/changed" update messages. Those need the session
// store and the event bus, which land with SQLite persistence.
package tui

import (
	"os"
	"path/filepath"
	"strings"
)

// maxInstructionBytes is opencode's MAX_BYTES
// (session/instructions.ts): one instruction file larger than
// this is skipped, not truncated.
const maxInstructionBytes = 512 * 1024

// instructionFileNames is the per-directory priority order:
// AGENTS.md first, CLAUDE.md only as its stand-in
// (instruction-discovery.ts: filenames()).
var instructionFileNames = []string{"AGENTS.md", "CLAUDE.md"}

// instructionFile is one discovered instruction file: its
// absolute path and its full text.
type instructionFile struct {
	Path    string
	Content string
}

// readInstructionFile reads one candidate path. It reports false
// (not an error) when the file is missing, is a directory, is
// over the size cap, or cannot be read — opencode treats all of
// those as "no file here" and keeps walking.
func readInstructionFile(path string) (instructionFile, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() > maxInstructionBytes {
		return instructionFile{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) > maxInstructionBytes {
		return instructionFile{}, false
	}
	return instructionFile{Path: path, Content: string(b)}, true
}

// globalInstructionFile returns opencode's global instruction
// file for gopencode: ~/.config/gopencode/AGENTS.md, falling
// back to ~/.claude/CLAUDE.md when the global AGENTS.md is
// missing (config/plugin/instruction.ts). The second return is
// false when neither exists.
func globalInstructionFile() (instructionFile, bool) {
	if d := configDir(); d != "" {
		if f, ok := readInstructionFile(filepath.Join(d, "AGENTS.md")); ok {
			return f, true
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if f, ok := readInstructionFile(filepath.Join(home, ".claude", "CLAUDE.md")); ok {
			return f, true
		}
	}
	return instructionFile{}, false
}

// discoverInstructionFiles walks up from workdir collecting the
// instruction files opencode would inject for a session there:
// the global file first, then one file per ancestor directory,
// nearest first. The walk stops inclusively at $HOME when the
// workdir is under it, otherwise at the filesystem root. A file
// already collected (the global file can also sit on the walk
// when the workdir is under the config dir) is not repeated.
func discoverInstructionFiles(workdir string) []instructionFile {
	var out []instructionFile
	seen := map[string]bool{}
	add := func(f instructionFile) {
		if seen[f.Path] {
			return
		}
		seen[f.Path] = true
		out = append(out, f)
	}
	if f, ok := globalInstructionFile(); ok {
		add(f)
	}
	abs, err := filepath.Abs(workdir)
	if err != nil {
		return out
	}
	abs = filepath.Clean(abs)
	stop := ""
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		home = filepath.Clean(home)
		if abs == home || strings.HasPrefix(abs, home+string(filepath.Separator)) {
			stop = home
		}
	}
	for dir := abs; ; dir = filepath.Dir(dir) {
		for _, name := range instructionFileNames {
			if f, ok := readInstructionFile(filepath.Join(dir, name)); ok {
				add(f)
				break // one file per directory: AGENTS.md wins
			}
		}
		if stop != "" && dir == stop {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	return out
}

// renderInstructions renders discovered files exactly as
// opencode does (instruction-discovery.ts: render()): one
// "Instructions from: <path>" block per file, joined with a
// blank line. Empty input renders "".
func renderInstructions(files []instructionFile) string {
	blocks := make([]string, 0, len(files))
	for _, f := range files {
		blocks = append(blocks, "Instructions from: "+f.Path+"\n"+f.Content)
	}
	return strings.Join(blocks, "\n\n")
}

// instructionsBlock discovers the instruction files for
// workdir and renders them as the block to inject, or "" when
// there is nothing to inject.
func instructionsBlock(workdir string) string {
	return renderInstructions(discoverInstructionFiles(workdir))
}

// injectInstructions appends the rendered instruction block to
// the system prompt, separated by a blank line — the
// single-string equivalent of opencode's second system part
// (model-request.ts: system: [agent prompt, instructions]).
// With no files the prompt is returned unchanged.
func injectInstructions(sysPrompt string, files []instructionFile) string {
	block := renderInstructions(files)
	if block == "" {
		return sysPrompt
	}
	return sysPrompt + "\n\n" + block
}

// systemPromptWithInstructions is the one-call wiring helper
// for startAgentLoop (agent.go): discover the instruction files
// for workdir and append them to the system prompt. See the
// package doc above for the exact call site.
func systemPromptWithInstructions(sysPrompt, workdir string) string {
	return injectInstructions(sysPrompt, discoverInstructionFiles(workdir))
}
