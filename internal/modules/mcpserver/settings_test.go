package mcpserver

// Tests for the preferences screen rows (settings.go): what
// the section declares stopped and running, persistence into
// the mcpServer block (unknown keys survive, a damaged
// document is an error), validation that does not persist,
// applies-on-restart declaration, and restart/stop/connection
// actions. No real tunnel: every start runs tunnel:false.

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/gopencode/internal/module"
)

func settingsOpts(dir string) module.StartOptions {
	return module.StartOptions{ConfigDir: dir, WorkingDir: "/work", AppVersion: "dev-test"}
}

func writeSettings(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readSettingsDoc(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func rowByID(t *testing.T, section module.SettingsSection, id string) module.SettingRow {
	t.Helper()
	for _, r := range section.Rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("section has no row %q (rows: %+v)", id, section.Rows)
	return module.SettingRow{}
}

func TestSettingsSectionStopped(t *testing.T) {
	dir := t.TempDir()
	mod := &Module{}
	section, err := mod.Settings(settingsOpts(dir))
	if err != nil {
		t.Fatal(err)
	}
	if section.Title != "MCP server" || section.Note != "" {
		t.Errorf("section = %q note %q, want MCP server, no note", section.Title, section.Note)
	}
	if got := rowByID(t, section, rowStatus); got.Kind != module.SettingInfo || got.Detail != "stopped" {
		t.Errorf("status row = %+v, want info/stopped", got)
	}
	if got := rowByID(t, section, rowConnection); got.Kind != module.SettingAction || got.Detail != "stopped" {
		t.Errorf("connection row = %+v, want action/stopped", got)
	}
	if got := rowByID(t, section, rowTunnel); got.Kind != module.SettingToggle || got.Value != "on" || got.Section != "Connection" {
		t.Errorf("tunnel row = %+v, want toggle on in Connection", got)
	}
	if got := rowByID(t, section, rowPort); got.Kind != module.SettingText || got.Value != "8765" {
		t.Errorf("port row = %+v, want text 8765", got)
	}
	if got := rowByID(t, section, rowIdle); got.Kind != module.SettingChoice || got.Value != "60s" {
		t.Errorf("idle row = %+v, want choice 60s", got)
	}
	for _, r := range section.Rows {
		if r.ID == rowRestart || r.ID == rowStop {
			t.Errorf("row %q present while stopped, want restart/stop only while running", r.ID)
		}
	}
}

func TestSettingsPersistPreferences(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"futureOpt":true,"mcpServer":{"port":0,"idleSeconds":45,"tunnel":true,"fullControl":true}}`)
	mod := &Module{}
	host := newFakeHost()
	opts := settingsOpts(dir)

	// The hand-edited idle value outside the cycle is inserted.
	section, err := mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	idle := rowByID(t, section, rowIdle)
	if idle.Value != "45s" {
		t.Errorf("idle value = %q, want the hand-edited 45s", idle.Value)
	}
	found := false
	for _, v := range idle.Values {
		if v == "45s" {
			found = true
		}
	}
	if !found {
		t.Errorf("idle values = %v, want 45s inserted into the cycle", idle.Values)
	}

	if _, err := mod.SettingAction(context.Background(), host, opts, rowTunnel, "off", false); err != nil {
		t.Fatal(err)
	}
	if _, err := mod.SettingAction(context.Background(), host, opts, rowPort, "9999", false); err != nil {
		t.Fatal(err)
	}
	if _, err := mod.SettingAction(context.Background(), host, opts, rowIdle, "5m", false); err != nil {
		t.Fatal(err)
	}
	doc := readSettingsDoc(t, dir)
	if doc["futureOpt"] != true {
		t.Error("unknown top-level key did not survive")
	}
	block, _ := doc["mcpServer"].(map[string]any)
	if block["tunnel"] != false || block["port"] != float64(9999) || block["idleSeconds"] != float64(300) {
		t.Errorf("mcpServer block = %v, want tunnel false, port 9999, idleSeconds 300", block)
	}
	if block["fullControl"] != true {
		t.Error("unknown key inside mcpServer did not survive")
	}
	cfg, err := loadConfig(dir)
	if err != nil || cfg.Tunnel || cfg.Port != 9999 || cfg.IdleAfter != 300*time.Second {
		t.Errorf("loadConfig = %+v, %v", cfg, err)
	}
}

func TestSettingsInvalidPortDoesNotPersist(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"mcpServer":{"port":8765,"idleSeconds":60,"tunnel":false}}`)
	mod := &Module{}
	for _, bad := range []string{"70000", "-1", "abc", ""} {
		result, err := mod.SettingAction(context.Background(), newFakeHost(), settingsOpts(dir), rowPort, bad, false)
		if err != nil {
			t.Fatalf("port %q: %v", bad, err)
		}
		if result.Prompt == nil || result.Prompt.Error == "" || result.Prompt.Initial != bad {
			t.Errorf("port %q: prompt = %+v, want the prompt back with an error and the typed value", bad, result.Prompt)
		}
	}
	cfg, err := loadConfig(dir)
	if err != nil || cfg.Port != 8765 {
		t.Errorf("port after invalid edits = %d, %v; want 8765 unchanged", cfg.Port, err)
	}
}

func TestSettingsDamagedDocumentIsAnError(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"mcpServer":`)
	mod := &Module{}
	if _, err := mod.SettingAction(context.Background(), newFakeHost(), settingsOpts(dir), rowTunnel, "off", false); err == nil {
		t.Fatal("saving over a damaged settings.json succeeded, want an error")
	}
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"mcpServer":` {
		t.Errorf("damaged document was overwritten: %q", data)
	}
}

func TestSettingsRunningAppliesOnRestartAndRestartApplies(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	mod := &Module{}
	host := newFakeHost()
	opts := settingsOpts(dir)
	info, err := mod.Start(host, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mod.Stop(context.Background()) })

	section, err := mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowByID(t, section, rowStatus); !strings.HasPrefix(got.Detail, "running · "+info.Address) {
		t.Errorf("status detail = %q, want running at %s", got.Detail, info.Address)
	}
	if got := rowByID(t, section, rowConnection); got.Detail != "local only" {
		t.Errorf("connection detail = %q, want local only (tunnel off)", got.Detail)
	}
	rowByID(t, section, rowRestart)
	rowByID(t, section, rowStop)
	if section.Note != "" {
		t.Errorf("note = %q, want none while saved matches running", section.Note)
	}

	// Change the port while running: declared, not applied.
	// A free fixed port, so the restart below binds it exactly.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fixedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if _, err := mod.SettingAction(context.Background(), host, opts, rowPort, strconv.Itoa(fixedPort), false); err != nil {
		t.Fatal(err)
	}
	section, err = mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowByID(t, section, rowPort); got.Detail != strconv.Itoa(fixedPort)+" · applies on restart" {
		t.Errorf("port detail = %q, want applies-on-restart declaration", got.Detail)
	}
	if section.Note == "" || !strings.Contains(section.Note, "apply after restart") {
		t.Errorf("note = %q, want the restart summary", section.Note)
	}
	if got := mod.Status().Address; got != info.Address {
		t.Errorf("running address = %q, want unchanged %q before restart", got, info.Address)
	}

	// Idle applies live.
	if _, err := mod.SettingAction(context.Background(), host, opts, rowIdle, "never", false); err != nil {
		t.Fatal(err)
	}
	if got := mod.Status().IdleAfter; got != 0 {
		t.Errorf("running IdleAfter = %v, want 0 (never) applied live", got)
	}

	// Restart applies the saved port.
	result, err := mod.SettingAction(context.Background(), host, opts, rowRestart, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status == nil || !result.Status.Running {
		t.Fatalf("restart status = %+v, want running", result.Status)
	}
	if want := "127.0.0.1:" + strconv.Itoa(fixedPort); mod.Status().Address != want {
		t.Errorf("address after restart = %q, want %q", mod.Status().Address, want)
	}
	section, err = mod.Settings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowByID(t, section, rowPort); got.Detail != "" {
		t.Errorf("port detail after restart = %q, want no declaration", got.Detail)
	}

	// Stop from the screen.
	result, err = mod.SettingAction(context.Background(), host, opts, rowStop, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status == nil || result.Status.Running || mod.Status().Running {
		t.Errorf("after stop: result status %+v, module running %v", result.Status, mod.Status().Running)
	}
}

func TestSettingsConnectionStartsAndDisabledRefuses(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"mcpServer":{"port":0,"idleSeconds":60,"tunnel":false}}`)
	mod := &Module{}
	host := newFakeHost()
	opts := settingsOpts(dir)

	disabled := opts
	disabled.ModuleDisabled = true
	result, err := mod.SettingAction(context.Background(), host, disabled, rowConnection, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Dialog != nil || mod.Status().Running {
		t.Error("connection action started a disabled module's server")
	}
	if !strings.Contains(result.Message, "disabled") {
		t.Errorf("message = %q, want the disabled refusal", result.Message)
	}

	result, err = mod.SettingAction(context.Background(), host, opts, rowConnection, "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mod.Stop(context.Background()) })
	if result.Dialog == nil || result.Dialog.CopyText == "" {
		t.Fatalf("connection dialog = %+v, want the URL dialog", result.Dialog)
	}
	if !mod.Status().Running {
		t.Error("connection action did not start the server")
	}
	joined := strings.Join(result.Dialog.Lines, "\n")
	if !strings.Contains(joined, "global token") || !strings.Contains(joined, fullAccessLine) ||
		strings.Contains(joined, "Preferences:") || len(result.Dialog.Lines) > 5 ||
		len(result.Dialog.KeyActions) != 1 || result.Dialog.KeyActions[0].Key != "ctrl+r" {
		t.Errorf("connection dialog not short:\n%s", joined)
	}
	// Preferences stay editable while disabled.
	if _, err := mod.SettingAction(context.Background(), host, disabled, rowTunnel, "on", false); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(dir)
	if err != nil || !cfg.Tunnel {
		t.Errorf("tunnel after disabled edit = %v, %v; want on persisted", cfg.Tunnel, err)
	}
}
