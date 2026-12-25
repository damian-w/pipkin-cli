package pipkin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func integrationFixture(t *testing.T) func(string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PIPKIN_HOME", filepath.Join(home, "Pipkin's $HOME"))
	removalTestMarkers(t, appDir())
	return func(action string) string {
		t.Helper()
		var output bytes.Buffer
		if err := integrationsCommand([]string{action}, &output); err != nil {
			t.Fatal(err)
		}
		return output.String()
	}
}

func TestIntegrationsMergeAndRemoveOnlyThisInstall(t *testing.T) {
	run := integrationFixture(t)
	if status := run("status"); !strings.Contains(status, "0/5") {
		t.Fatal(status)
	}
	if _, err := os.Stat(eventDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("status should be read-only")
	}
	if integrationsCommand([]string{"questions"}, io.Discard) == nil {
		t.Fatal("accepted questions without lifecycle hooks")
	}
	path := filepath.Join(homeDir(), ".codex", "hooks.json")
	const original = `{"test":9007199254740993,"hooks":{"Stop":[{"hooks":[{"type":"command","command":"other"}]}]}}`
	if err := writeFileAtomic(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	run("codex")
	if status := run("status"); !strings.Contains(status, "5/5 activity, 0/3") {
		t.Fatal(status)
	}
	run("questions")
	run("codex")
	run("questions")
	var cfg struct {
		Hooks map[string][]struct {
			Matcher string
			Hooks   []struct {
				Type, Command, StatusMessage string
				Timeout                      int
			}
		}
	}
	if err := readJSON(path, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Hooks) != 8 || len(cfg.Hooks["Stop"]) != 2 {
		t.Fatal(cfg)
	}
	for event, groups := range cfg.Hooks {
		command := "hook"
		if _, ok := questionMatchers[event]; ok {
			command = "question-hook"
		}
		group := groups[len(groups)-1]
		if group.Matcher != questionMatchers[event] || len(group.Hooks) != 1 {
			t.Fatal(group)
		}
		handler := group.Hooks[0]
		if handler.Timeout != 2 || handler.Type != "command" || handler.StatusMessage != "Pipkin" ||
			handler.Command != commandHintFor(runtime.GOOS, installedBinary(), false, command, "--home", appDir()) {
			t.Fatal(handler)
		}
	}
	// A separate tool extends Pipkin's own group after registration.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"timeout": 2`), []byte(`"timeout": 2, "type": "command"}, {"command": "later"`), 1)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	run("remove")
	run("remove")
	data, err = os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("9007199254740993")) || !bytes.Contains(data, []byte("other")) || !bytes.Contains(data, []byte("later")) || bytes.Contains(data, []byte("--home")) {
		t.Fatalf("unexpected hooks after removal %s (%v)", data, err)
	}
}

func TestIntegrationsRefuseUnsafeSettings(t *testing.T) {
	run := integrationFixture(t)
	path := filepath.Join(homeDir(), ".codex", "hooks.json")
	for _, data := range []string{"", "null", "{}{}", `{"hooks":null}`, `{"hooks":{},"hooks":{}}`, `{"hooks":{"Stop":[{}]}}`} {
		if err := writeFileAtomic(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if integrationsCommand([]string{"codex"}, io.Discard) == nil {
			t.Fatalf("accepted malformed settings %q", data)
		}
		if after, err := os.ReadFile(path); err != nil || string(after) != data {
			t.Fatalf("changed settings %s (%v)", after, err)
		}
	}
	run("remove") // These unrelated settings must never block uninstall.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(configPath(), path); err == nil && integrationsCommand([]string{"codex"}, io.Discard) == nil {
		t.Fatal("followed a symlink")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	if integrationsCommand([]string{"claude"}, io.Discard) == nil {
		t.Fatal("accepted a custom provider profile")
	}
}

func TestIntegrationsClaudeModOwnership(t *testing.T) {
	run := integrationFixture(t)
	root := filepath.Join(homeDir(), ".claude", "skills", "pipkin")
	path := filepath.Join(root, "hooks", "register.js")
	run("claude")
	run("claude")
	var manifest struct{ Name, DisplayName string }
	if err := readJSON(filepath.Join(root, ".claude-plugin", "plugin.json"), &manifest); err != nil ||
		manifest.Name != "pipkin" || manifest.DisplayName != "Pipkin" {
		t.Fatalf("unexpected Claude mod identity: %+v (%v)", manifest, err)
	}
	data, err := os.ReadFile(path)
	dir, _ := json.Marshal(filepath.ToSlash(eventDir()))
	if err != nil || !bytes.Contains(data, dir) || bytes.Contains(data, []byte("PIPKIN_EVENT_DIR")) {
		t.Fatalf("mod points at the wrong directory (%v)", err)
	}
	if err := os.WriteFile(path, []byte("custom"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"claude", "remove"} {
		if integrationsCommand([]string{action}, io.Discard) == nil {
			t.Fatal("accepted a modified plugin")
		}
	}
	if unchanged, err := os.ReadFile(path); err != nil || string(unchanged) != "custom" {
		t.Fatal("overwrote user changes")
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	run("remove")
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("plugin still present")
	}
}
