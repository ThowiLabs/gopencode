// Custom instructions embedded at build time.
//
// gopencode is built once per employee variant: the same binary
// with all the tools, but a different prompt file embedded, so
// each build can limit what its agent may or may not do (for
// example: read-only, only one folder, never run shell commands).
// The prompt lives in custom_prompt.txt next to this file and is
// embedded with //go:embed — plain text, no codegen, no escaping.
//
// The file is committed EMPTY, so a plain `go build` (or a build
// without -PromptFile) produces the default binary with no custom
// instructions at all, and the embed can never fail on a missing
// file. build.ps1 / build.sh (repo root) copy the chosen prompt
// file over custom_prompt.txt, build, and restore it to empty in
// a finally/trap — the repo is left clean, and forgetting the flag
// can only produce the default build, never a stale variant.
//
// Why //go:embed instead of -ldflags -X or a generated .go file:
// -X cannot carry multi-line text reliably (and quoting it on
// Windows is painful), and a generated .go file needs a codegen
// step plus Go string escaping for arbitrary prompt text. Embed
// takes the file as-is and the standard toolchain does the rest.
package tui

import (
	_ "embed"
	"strings"
)

//go:embed custom_prompt.txt
var embeddedCustomPrompt string

// customPromptText is the prompt embedded at build time, trimmed.
// Empty (the default) means no custom instructions.
func customPromptText() string {
	return strings.TrimSpace(embeddedCustomPrompt)
}

// agentSystemPromptWithCustom builds the system prompt for the
// mode with an explicit custom prompt (empty means none). Tests
// use this directly: the embed is fixed at compile time, so the
// only way to exercise both variants in one test run is to pass
// the custom text in.
func agentSystemPromptWithCustom(mode string, info agentPromptInfo, custom string) string {
	prompt := agentSystemPromptBase(mode, info)
	custom = strings.TrimSpace(custom)
	if custom == "" {
		return prompt
	}
	// After opencode's prompt (and its Tools section), so the
	// variant's limits and instructions have the last word in
	// the turn. The base prompt ends with a newline, so this
	// adds exactly one blank line before the section.
	return prompt + "\n# Custom instructions\n" + custom + "\n"
}
