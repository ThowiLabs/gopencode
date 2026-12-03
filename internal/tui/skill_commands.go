package tui

// Claude Code skills, phase 4: plugin slash commands (.toml) and
// the persistent skill mode.
//
// A Claude Code plugin ships commands/*.toml — description + prompt
// with {{args}} — which become slash commands in gopencode. Most
// are one-shot: the prompt is injected as a user message and a
// turn starts. /ponytail is different: it manages the session's
// persistent skill mode (session.skillMode), which stays active
// until "stop ponytail", "modo normal" or "/ponytail off" — the
// skill's SKILL.md then rides in the system prompt of every turn
// (agentSystemPromptParts) and the mode shows in the composer
// footer ("Build · modelo · ponytail full").
//
// Commands are discovered from .gopencode/commands (project),
// ~/.config/gopencode/commands (global) and — read-only —
// ~/.claude/plugins/*/commands/*.toml, in that precedence order.
// They live in a process-wide registry refreshed at startup
// (refreshPluginCommands), like the tool registry: the slash
// popup and isKnownSlash read it, so a plugin command behaves
// like a built-in one.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// skillModeState is one session's persistent skill mode: the skill
// id plus its level (ponytail's lite/full/ultra, "" when the skill
// has no levels). The zero value means no mode is active.
type skillModeState struct {
	ID    string
	Level string
}

func (s skillModeState) active() bool { return s.ID != "" }

// label is the footer's mode text: "ponytail full".
func (s skillModeState) label() string {
	if s.Level == "" {
		return s.ID
	}
	return s.ID + " " + s.Level
}

// pluginCommand is one commands/*.toml file: its slash name (the
// file name without .toml), its description for the popup, and its
// prompt template ({{args}} is the user's arguments).
type pluginCommand struct {
	Name        string
	Description string
	Prompt      string
	Source      string // directory the .toml file lives in
}

// parsePluginCommandToml parses a commands/*.toml file: the
// `description = "..."` and `prompt = "..."` lines (double- or
// single-quoted, with \" and \\ escapes). Anything else is
// ignored; a file without a prompt is not a command.
func parsePluginCommandToml(data []byte) (description, prompt string, ok bool) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		value, good := parseTomlString(strings.TrimSpace(line[eq+1:]))
		if !good {
			continue
		}
		switch key {
		case "description":
			description = value
		case "prompt":
			prompt = value
		}
	}
	if prompt == "" {
		return "", "", false
	}
	return description, prompt, true
}

// parseTomlString parses one TOML basic ("...") or literal ('...')
// string. Escapes in a basic string are decoded (\", \\, \n, \t);
// an unterminated or unquoted value reports false.
func parseTomlString(s string) (string, bool) {
	if len(s) < 2 {
		return "", false
	}
	quote := s[0]
	if quote != '"' && quote != '\'' {
		return "", false
	}
	if s[len(s)-1] != quote {
		return "", false
	}
	inner := s[1 : len(s)-1]
	if quote == '\'' {
		return inner, true
	}
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c != '\\' || i+1 >= len(inner) {
			b.WriteByte(c)
			continue
		}
		switch inner[i+1] {
		case '"':
			b.WriteByte('"')
		case '\\':
			b.WriteByte('\\')
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		default:
			b.WriteByte(inner[i+1])
		}
		i++
	}
	return b.String(), true
}

// pluginCommandDirectories are where commands/*.toml files are
// discovered, in precedence order: project, global, then each
// Claude Code plugin's commands/ (read-only).
func pluginCommandDirectories(workdir string) []string {
	dirs := []string{filepath.Join(workdir, ".gopencode", "commands")}
	if cfg, err := os.UserConfigDir(); err == nil {
		dirs = append(dirs, filepath.Join(cfg, "gopencode", "commands"))
	} else if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".config", "gopencode", "commands"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		plugins, _ := filepath.Glob(filepath.Join(home, ".claude", "plugins", "*", "commands"))
		sort.Strings(plugins)
		dirs = append(dirs, plugins...)
	}
	return dirs
}

// loadPluginCommands discovers every commands/*.toml file, sorted
// by name, de-duplicated (the first directory wins on a name
// clash, in pluginCommandDirectories order).
func loadPluginCommands(workdir string) []pluginCommand {
	seen := map[string]bool{}
	var out []pluginCommand
	for _, dir := range pluginCommandDirectories(workdir) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, en := range entries {
			if en.IsDir() || !strings.HasSuffix(en.Name(), ".toml") {
				continue
			}
			name := strings.TrimSuffix(en.Name(), ".toml")
			if seen[name] {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, en.Name()))
			if err != nil {
				continue
			}
			desc, prompt, ok := parsePluginCommandToml(data)
			if !ok {
				continue
			}
			seen[name] = true
			out = append(out, pluginCommand{Name: name, Description: desc, Prompt: prompt, Source: dir})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// pluginCommandRegistry is the process-wide plugin commands,
// refreshed at startup (New) for the working directory.
var pluginCommandRegistry []pluginCommand

// refreshPluginCommands reloads the registry for workdir.
func refreshPluginCommands(workdir string) {
	pluginCommandRegistry = loadPluginCommands(workdir)
}

// findPluginCommand returns a registered plugin command by name.
func findPluginCommand(name string) (pluginCommand, bool) {
	for _, c := range pluginCommandRegistry {
		if c.Name == name {
			return c, true
		}
	}
	return pluginCommand{}, false
}

// skillModePromptPart renders the persistent mode's system-prompt
// part: the skill's SKILL.md body (without frontmatter) as session
// instructions, so every turn of the session works under the mode
// until the user turns it off. Empty when no mode is active or the
// skill is not installed.
func skillModePromptPart(workdir string, mode skillModeState) string {
	if !mode.active() {
		return ""
	}
	dir := findSkill(workdir, mode.ID)
	if dir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return ""
	}
	_, body := parseSkillFrontmatter(string(raw))
	return fmt.Sprintf("Active skill mode: %s. These instructions stay in effect for the whole session, until the user turns the mode off (\"stop %s\" or \"modo normal\"):\n\n%s",
		mode.label(), mode.ID, strings.TrimSpace(body))
}

// handleSkillModeStop turns a persistent skill mode off when the
// user types "stop <id>", "stop" or "modo normal" as a plain
// message. It reports whether it handled the text (the message is
// then not sent to the model). A one-shot skill load never touches
// the mode.
func (m *Model) handleSkillModeStop(text string) bool {
	mode := m.cur().skillMode
	if !mode.active() {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(text))
	if norm != "stop "+strings.ToLower(mode.ID) && norm != "stop" && norm != "modo normal" {
		return false
	}
	m.cur().skillMode = skillModeState{}
	m.append(Message{Role: "system", Body: fmt.Sprintf("Modo %s desactivado. Vuelvo al modo normal.", mode.label())})
	return true
}

// runPonytailCommand runs /ponytail [lite|full|ultra|off]: it
// manages the session skill mode locally, without starting a turn.
// No level keeps the current one (or activates the default, full,
// when the mode was off); off clears it. The skill must be
// installed — otherwise the mode would show in the footer with no
// instructions behind it.
func (m *Model) runPonytailCommand(arg string) tea.Cmd {
	s := m.cur()
	level := strings.ToLower(strings.TrimSpace(arg))
	switch level {
	case "off":
		s.skillMode = skillModeState{}
		m.append(Message{Role: "system", Body: "Modo ponytail desactivado. Vuelvo al modo normal."})
	case "lite", "full", "ultra":
		if findSkill(m.cwd, "ponytail") == "" {
			m.append(Message{Role: "system", Body: "La skill ponytail no está instalada. Instálala con /skill install ponytail o colócala en .gopencode/skills."})
			break
		}
		s.skillMode = skillModeState{ID: "ponytail", Level: level}
		m.append(Message{Role: "system", Body: fmt.Sprintf("Modo ponytail %s activado para esta sesión: el cambio más pequeño que resuelve el problema completo, sin sobre-ingeniería. Apágalo con \"stop ponytail\", \"modo normal\" o /ponytail off.", level)})
	case "":
		if s.skillMode.active() {
			m.append(Message{Role: "system", Body: fmt.Sprintf("Modo ponytail %s sigue activo.", s.skillMode.Level)})
			break
		}
		if findSkill(m.cwd, "ponytail") == "" {
			m.append(Message{Role: "system", Body: "La skill ponytail no está instalada. Instálala con /skill install ponytail o colócala en .gopencode/skills."})
			break
		}
		s.skillMode = skillModeState{ID: "ponytail", Level: "full"}
		m.append(Message{Role: "system", Body: "Modo ponytail full activado para esta sesión: el cambio más pequeño que resuelve el problema completo, sin sobre-ingeniería. Apágalo con \"stop ponytail\", \"modo normal\" o /ponytail off."})
	default:
		m.append(Message{Role: "system", Body: fmt.Sprintf("Nivel ponytail %q no válido (lite, full, ultra u off).", level)})
	}
	m.resize()
	return nil
}

// runPluginCommand runs a plugin slash command: /ponytail manages
// the persistent mode locally; every other command injects its
// prompt ({{args}} replaced by the user's arguments) as a user
// message and starts a turn, so the model works under it. A
// one-shot never touches the session's skill mode.
func (m *Model) runPluginCommand(cmd pluginCommand, args []string) tea.Cmd {
	if cmd.Name == "ponytail" {
		return m.runPonytailCommand(strings.Join(args, " "))
	}
	prompt := strings.ReplaceAll(cmd.Prompt, "{{args}}", strings.Join(args, " "))
	if strings.TrimSpace(prompt) == "" {
		prompt = cmd.Description
	}
	m.append(Message{Role: "user", Body: prompt})
	return m.startAgentLoop()
}
