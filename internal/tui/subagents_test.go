package tui

// Tests for the subagents on/off switch (claude-skills phase 6):
// settings.json "subagents", the task tool not being declared to
// the model when off, and a direct task call failing with a clear
// error.

import (
	"context"
	"strings"
	"testing"

	"github.com/ThowiLabs/gopencode/internal/openai"
)

func TestSubagentsSettingPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if !loadSubagentsEnabled() {
		t.Error("loadSubagentsEnabled() = false with no settings, want the default on")
	}
	saveSubagentsEnabled(false)
	if loadSubagentsEnabled() {
		t.Error("loadSubagentsEnabled() = true after saving off")
	}
	saveSubagentsEnabled(true)
	if !loadSubagentsEnabled() {
		t.Error("loadSubagentsEnabled() = false after saving on")
	}
}

func TestSubagentsOffHidesTaskTool(t *testing.T) {
	prev := subagentsDisabled
	defer setSubagentsDisabled(prev)

	setSubagentsDisabled(false)
	if !toolDeclared("task", registeredToolsForMode("build")) {
		t.Error("task is not declared with subagents on")
	}
	if !strings.Contains(agentSystemPromptBase("build", agentPromptInfo{ModelName: "auto", ProviderID: "fake", ModelID: "auto", Workdir: t.TempDir()}), "task") {
		t.Error("system prompt does not mention task with subagents on")
	}

	setSubagentsDisabled(true)
	if toolDeclared("task", registeredToolsForMode("build")) {
		t.Error("task is still declared with subagents off")
	}
	if strings.Contains(agentSystemPromptBase("build", agentPromptInfo{ModelName: "auto", ProviderID: "fake", ModelID: "auto", Workdir: t.TempDir()}), "**task**") {
		t.Error("system prompt still lists the task tool with subagents off")
	}
	// The other registered tools are untouched by the switch.
	for _, name := range []string{"question", "todowrite", "skill"} {
		if !toolDeclared(name, registeredToolsForMode("build")) {
			t.Errorf("tool %q disappeared with subagents off", name)
		}
	}
}

func toolDeclared(name string, tools []openai.Tool) bool {
	for _, tool := range tools {
		if tool.Function.Name == name {
			return true
		}
	}
	return false
}

func TestSubagentsOffDirectTaskCallFails(t *testing.T) {
	prev := subagentsDisabled
	defer setSubagentsDisabled(prev)
	setSubagentsDisabled(true)
	exec := newRealToolExecutor(t.TempDir(), nil)
	_, err := exec.Execute(context.Background(), openai.ToolCall{
		Function: openai.FunctionCall{Name: "task", Arguments: `{"description":"do it","prompt":"do it"}`},
	})
	if err == nil || !strings.Contains(err.Error(), "subagents disabled") {
		t.Errorf("task with subagents off = %v, want a 'subagents disabled' error", err)
	}
}

func TestSubagentsAdvancedRow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s := advancedSettingsFor(permAsk, defaultMaxSteps, false, false, "")
	var row *setting
	for i := range s {
		if s[i].title == "Subagents" {
			row = &s[i]
		}
	}
	if row == nil {
		t.Fatal("no Subagents row in the advanced settings")
	}
	if row.values[row.idx] != "off" {
		t.Errorf("Subagents row = %q, want off", row.values[row.idx])
	}
	// The setter moves the row and persists; a fresh load sees it.
	m := New(t.TempDir())
	m.setSubagentsEnabled(false)
	if loadSubagentsEnabled() {
		t.Error("loadSubagentsEnabled() = true after setSubagentsEnabled(false)")
	}
	if !subagentsDisabled {
		t.Error("process-wide switch still on after setSubagentsEnabled(false)")
	}
	m.setSubagentsEnabled(true)
	if !loadSubagentsEnabled() || subagentsDisabled {
		t.Error("setSubagentsEnabled(true) did not restore the switch")
	}
}
