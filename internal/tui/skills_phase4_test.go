package tui

// Tests for gopencode skills, phase 4: plugin .toml commands and
// the persistent skill mode (session.skillMode + footer + stop
// phrases).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withPluginCommands installs cmds as the process-wide registry
// for the test and restores the previous registry afterwards.
func withPluginCommands(t *testing.T, cmds []pluginCommand) {
	t.Helper()
	prev := pluginCommandRegistry
	pluginCommandRegistry = cmds
	t.Cleanup(func() { pluginCommandRegistry = prev })
}

func TestParsePluginCommandToml(t *testing.T) {
	data, err := os.ReadFile("/tmp/ponytail-pro/commands/ponytail.toml")
	if err != nil {
		t.Skip("ponytail-pro not extracted in /tmp")
	}
	desc, prompt, ok := parsePluginCommandToml(data)
	if !ok {
		t.Fatal("ponytail.toml did not parse")
	}
	if !strings.HasPrefix(desc, "Cambia el nivel de intensidad ponytail") {
		t.Errorf("description = %q", desc)
	}
	if !strings.Contains(prompt, "{{args}}") || !strings.Contains(prompt, "YAGNI") {
		t.Errorf("prompt = %q, want {{args}} and the ponytail rules", prompt)
	}
	desc, prompt, ok = parsePluginCommandToml([]byte("description = \"Do it\"\nprompt = \"Do {{args}} now\"\n"))
	if !ok || desc != "Do it" || prompt != "Do {{args}} now" {
		t.Errorf("simple toml = (%q, %q, %v)", desc, prompt, ok)
	}
	if _, _, ok := parsePluginCommandToml([]byte("description = \"No prompt here\"\n")); ok {
		t.Error("toml without a prompt parsed as a command")
	}
}

func TestLoadPluginCommands(t *testing.T) {
	home, _ := testHome(t)
	workdir := t.TempDir()
	// A project command shadows the Claude Code one of the same
	// name; the plugin's other commands still load.
	writeToml := func(dir, name, desc, prompt string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte("description = \""+desc+"\"\nprompt = \""+prompt+"\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeToml(filepath.Join(workdir, ".gopencode", "commands"), "ponytail", "Project ponytail", "Project {{args}}")
	writeToml(filepath.Join(home, ".claude", "plugins", "ponytail-pro", "commands"), "ponytail", "Plugin ponytail", "Plugin {{args}}")
	writeToml(filepath.Join(home, ".claude", "plugins", "ponytail-pro", "commands"), "ponytail-audit", "Audit", "Audita {{args}}")
	cmds := loadPluginCommands(workdir)
	byName := map[string]pluginCommand{}
	for _, c := range cmds {
		byName[c.Name] = c
	}
	if len(cmds) != 2 {
		t.Fatalf("loadPluginCommands = %v, want ponytail + ponytail-audit", cmds)
	}
	if byName["ponytail"].Prompt != "Project {{args}}" {
		t.Errorf("ponytail prompt = %q, want the project one (precedence)", byName["ponytail"].Prompt)
	}
	if byName["ponytail-audit"].Prompt != "Audita {{args}}" {
		t.Errorf("ponytail-audit prompt = %q", byName["ponytail-audit"].Prompt)
	}
}

func TestPonytailModeCommand(t *testing.T) {
	_, _ = testHome(t)
	m := New(t.TempDir())
	m.cwd = t.TempDir()
	writeSkill(t, filepath.Join(m.cwd, ".gopencode", "skills"), "ponytail", testSkillFrontmatter)
	withPluginCommands(t, []pluginCommand{{Name: "ponytail", Description: "Ponytail", Prompt: "Cambia a modo ponytail {{args}}."}})

	ok, _ := m.runSlashCommandArgs("ponytail", []string{"lite"})
	if !ok {
		t.Fatal("/ponytail not handled")
	}
	if !m.cur().skillMode.active() || m.cur().skillMode.label() != "ponytail lite" {
		t.Errorf("skillMode = %+v, want ponytail lite", m.cur().skillMode)
	}
	if meta := m.metadataSegs(); !strings.Contains(stripANSI(meta), "ponytail lite") {
		t.Errorf("metadata = %q, want the mode in the footer", stripANSI(meta))
	}
	// The mode rides in the system prompt of the next turn.
	parts := agentSystemPromptParts("build", agentPromptInfo{ModelName: "auto", ProviderID: "fake", ModelID: "auto", Workdir: m.cwd, SkillMode: m.cur().skillMode})
	joined := strings.Join(parts, "\n\n")
	if !strings.Contains(joined, "Active skill mode: ponytail lite") || !strings.Contains(joined, "desarrollador senior perezoso") {
		t.Errorf("system prompt = %q, want the mode part with the skill body", joined)
	}
	// /ponytail full changes the level; /ponytail off clears it.
	if _, _ = m.runSlashCommandArgs("ponytail", []string{"full"}); m.cur().skillMode.Level != "full" {
		t.Errorf("skillMode after /ponytail full = %+v", m.cur().skillMode)
	}
	if _, _ = m.runSlashCommandArgs("ponytail", []string{"off"}); m.cur().skillMode.active() {
		t.Errorf("skillMode after /ponytail off = %+v, want inactive", m.cur().skillMode)
	}
	// /ponytail with no level activates the default (full).
	if _, _ = m.runSlashCommandArgs("ponytail", nil); m.cur().skillMode.label() != "ponytail full" {
		t.Errorf("skillMode after bare /ponytail = %+v, want ponytail full", m.cur().skillMode)
	}
	// "stop ponytail" as a plain message turns it off without a
	// turn; "modo normal" does the same.
	if !m.handleSkillModeStop("stop ponytail") || m.cur().skillMode.active() {
		t.Errorf("handleSkillModeStop(stop ponytail) did not clear %+v", m.cur().skillMode)
	}
	if _, _ = m.runSlashCommandArgs("ponytail", []string{"lite"}); !m.handleSkillModeStop("modo normal") || m.cur().skillMode.active() {
		t.Errorf("handleSkillModeStop(modo normal) did not clear %+v", m.cur().skillMode)
	}
	// An unrelated message does not touch the mode.
	if _, _ = m.runSlashCommandArgs("ponytail", []string{"lite"}); m.handleSkillModeStop("sigue así") {
		t.Error("an unrelated message stopped the mode")
	}
	if !m.cur().skillMode.active() {
		t.Error("an unrelated message cleared the mode")
	}
	// Without the skill installed, /ponytail refuses instead of
	// showing a mode with no instructions behind it (fresh HOME
	// and config, so no global copy counts, and a fresh workdir,
	// so no project copy counts either).
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m2 := New(t.TempDir())
	m2.cwd = t.TempDir()
	withPluginCommands(t, []pluginCommand{{Name: "ponytail", Description: "Ponytail", Prompt: "Cambia a modo ponytail {{args}}."}})
	if _, _ = m2.runSlashCommandArgs("ponytail", []string{"lite"}); m2.cur().skillMode.active() {
		t.Error("/ponytail lite activated the mode without the skill installed")
	}
	last := m2.cur().messages[len(m2.cur().messages)-1]
	if !strings.Contains(last.Body, "no está instalada") {
		t.Errorf("/ponytail without skill = %q, want the not-installed message", last.Body)
	}
}

func TestPluginOneShotCommand(t *testing.T) {
	m := New(t.TempDir())
	m.cwd = t.TempDir()
	// No provider for this session's model, so no turn starts.
	m.cur().model = "nope/nothing"
	withPluginCommands(t, []pluginCommand{
		{Name: "ponytail-audit", Description: "Audit", Prompt: "Audita {{args}} como un senior."},
	})
	// The prompt is injected as the user message, and the mode is
	// untouched.
	ok, cmd := m.runSlashCommandArgs("ponytail-audit", []string{"todo el repo"})
	if !ok {
		t.Fatal("/ponytail-audit not handled")
	}
	if cmd != nil {
		t.Errorf("/ponytail-audit returned a command %v with no provider", cmd)
	}
	last := m.cur().messages[len(m.cur().messages)-1]
	if last.Role != "user" || last.Body != "Audita todo el repo como un senior." {
		t.Errorf("one-shot message = %+v, want the prompt with args", last)
	}
	if m.cur().skillMode.active() {
		t.Error("a one-shot command touched the skill mode")
	}
	// isKnownSlash + the popup know the plugin command.
	if !isKnownSlash("ponytail-audit") {
		t.Error("isKnownSlash(ponytail-audit) = false")
	}
	found := false
	for _, c := range slashFiltered("ponytail-aud") {
		if c.name == "ponytail-audit" {
			found = true
		}
	}
	if !found {
		t.Error("slashFiltered(ponytail-aud) has no ponytail-audit row")
	}
}
