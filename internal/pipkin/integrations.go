package pipkin

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

func parseIntegrations(args []string) error {
	if len(args) == 1 && slices.Contains([]string{"status", "codex", "questions", "claude", "remove"}, args[0]) {
		return nil
	}
	return errUsage
}

func integrationsCommand(args []string, out io.Writer) error {
	if err := parseIntegrations(args); err != nil {
		return err
	}
	action := args[0]
	if action == "status" {
		codex, err := codexIntegration(action)
		claude, other := claudeIntegration(action)
		_, output := fmt.Fprintf(out, "Codex hooks: %s\nClaude Code mod: %s\n", codex, claude)
		return errors.Join(err, other, output)
	}
	lock, err := lockInstallation()
	if err != nil {
		return commandLockError("configure", err)
	}
	defer lock.Close()
	if action == "remove" {
		if err := removeIntegrations(); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "Pipkin integrations removed. Start new local sessions for the change to take effect.")
		return err
	}
	if info, err := os.Lstat(installedBinary()); err != nil || !info.Mode().IsRegular() {
		return errors.New("run 'pipkin install' before adding integrations")
	}
	if err := ensureEventDir(); err != nil {
		return err
	}
	provider := action
	if action == "questions" {
		provider = "codex"
	}
	message, err := manageIntegration(provider, action)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, message)
	return err
}

// Both callers hold the installation lock. Skip profiles the user never enabled.
func removeIntegrations() error {
	if _, err := os.Lstat(eventDir()); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := privateDir(eventDir()); err != nil {
		return err
	}
	_, codex := manageIntegration("codex", "remove")
	_, claude := manageIntegration("claude", "remove")
	return errors.Join(codex, claude)
}

func manageIntegration(provider, action string) (string, error) {
	marker := filepath.Join(eventDir(), "integrations-"+provider)
	info, err := os.Lstat(marker)
	missing := errors.Is(err, os.ErrNotExist)
	if !missing && (err != nil || !info.Mode().IsRegular() || info.Size() != 0) {
		return "", fmt.Errorf("could not verify Pipkin's %s integration marker", provider)
	}
	if missing {
		if action == "remove" {
			return "", nil
		}
		if err := writeFileAtomic(marker, nil, 0o600); err != nil {
			return "", err
		}
	}
	update := codexIntegration
	if provider == "claude" {
		update = claudeIntegration
	}
	result, err := update(action)
	if missing && err != nil || action == "remove" && err == nil {
		err = errors.Join(err, os.Remove(marker))
	}
	return result, err
}

// Never follow a provider configuration link or create an integration in a
// working directory when launched without a home.
func checkIntegrationDirs(dirs ...string) error {
	if !filepath.IsAbs(homeDir()) {
		return errors.New("cannot determine your home folder")
	}
	for _, dir := range dirs {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return fmt.Errorf("expected a local folder at %s", terminalText(dir))
		}
	}
	return nil
}

func readIntegrationFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file at %s", terminalText(path))
	}
	return readFileBounded(path, 2<<20)
}

type hookObject = map[string]any

var errCodexHooks = errors.New("could not read ~/.codex/hooks.json safely. Check its format and try again")

// Another tool may add handlers to a group that Pipkin created. Match only
// the command for this installation, leaving other handlers in their order.
func editCodexEvent(hooks hookObject, event, cmd string, add, remove bool) (bool, error) {
	groups, ok := hooks[event].([]any)
	if _, exists := hooks[event]; exists && !ok {
		return false, errCodexHooks
	}
	found := false
	keep := groups[:0]
	for _, value := range groups {
		group, _ := value.(hookObject)
		handlers, ok := group["hooks"].([]any)
		if !ok {
			return false, errCodexHooks
		}
		rest := slices.DeleteFunc(handlers, func(value any) bool {
			entry, _ := value.(hookObject)
			match := entry["type"] == "command" && entry["command"] == cmd
			found = found || match
			return match && remove
		})
		if len(rest) != len(handlers) {
			if len(rest) == 0 {
				continue
			}
			group["hooks"] = rest
		}
		keep = append(keep, group)
	}
	if found && remove {
		if len(keep) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = keep
		}
	} else if !found && add {
		group := hookObject{"hooks": []any{hookObject{"type": "command", "command": cmd, "timeout": 2, "statusMessage": "Pipkin"}}}
		if matcher := questionMatchers[event]; matcher != "" {
			group["matcher"] = matcher
		}
		hooks[event] = append(groups, group)
	}
	return found, nil
}

func codexIntegration(action string) (string, error) {
	dir := filepath.Join(homeDir(), ".codex")
	if action != "remove" && filepath.Clean(envOr("CODEX_HOME", dir)) != dir {
		return "unsupported profile", errors.New("Codex hooks require the default CODEX_HOME")
	}
	if err := checkIntegrationDirs(dir); err != nil {
		return "unknown", err
	}
	path := filepath.Join(dir, "hooks.json")
	data, err := readIntegrationFile(path)
	if err != nil {
		return "unknown", err
	}
	config := hookObject{}
	if data != nil {
		// Avoid merging duplicate keys or rounding unrelated numeric settings.
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if !jsontext.Value(data).IsValid() || decoder.Decode(&config) != nil || config == nil {
			return "unknown", errCodexHooks
		}
	}
	hooks, ok := config["hooks"].(hookObject)
	if _, exists := config["hooks"]; exists && !ok {
		return "unknown", errCodexHooks
	}
	if !ok {
		hooks = hookObject{}
		config["hooks"] = hooks
	}
	changed := false
	count := func(events map[string]string, command, install string) (int, error) {
		cmd := commandHintFor(runtime.GOOS, installedBinary(), false, command, "--home", appDir())
		n := 0
		for event := range events {
			found, err := editCodexEvent(hooks, event, cmd, action == install, action == "remove")
			if err != nil {
				return 0, err
			}
			if found {
				n++
			}
		}
		if action == "remove" && n > 0 || action == install && n < len(events) {
			changed = true
		}
		return n, nil
	}
	base, err := count(hookStates, "hook", "codex")
	if err != nil {
		return "unknown", err
	}
	if action == "questions" && base != len(hookStates) {
		return "", errors.New("run 'pipkin integrations codex' before enabling Question cards")
	}
	cards, err := count(questionMatchers, "question-hook", "questions")
	if err != nil {
		return "unknown", err
	}
	if changed {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		if current, err := readIntegrationFile(path); err != nil || !bytes.Equal(data, current) {
			return "", errors.New("Codex hooks changed during setup. Try again")
		}
		if err := writeJSON(path, config); err != nil {
			return "", err
		}
	}
	if action == "status" {
		return fmt.Sprintf("%d/%d activity, %d/%d questions configured. Check trust in Codex Settings → Hooks.", base, len(hookStates), cards, len(questionMatchers)), nil
	}
	message := "Review Pipkin's commands in Codex Settings → Hooks, then start a new local session."
	if action == "questions" {
		message = "Question hooks receive every submitted prompt locally in memory. " + message
	}
	return message, nil
}

//go:embed integration_claude.js
var claudeMod string

func claudeIntegration(action string) (string, error) {
	dir := filepath.Join(homeDir(), ".claude")
	if action != "remove" && filepath.Clean(envOr("CLAUDE_CONFIG_DIR", dir)) != dir {
		return "unsupported profile", errors.New("the Claude Code mod requires the default CLAUDE_CONFIG_DIR")
	}
	skills := filepath.Join(dir, "skills")
	root := filepath.Join(skills, "pipkin")
	if err := checkIntegrationDirs(dir, skills, root, filepath.Join(root, ".claude-plugin"), filepath.Join(root, "hooks")); err != nil {
		return "unknown", err
	}
	encoded, _ := json.Marshal(filepath.ToSlash(eventDir()))
	files := map[string]string{
		".claude-plugin/plugin.json": `{"name":"pipkin","displayName":"Pipkin","version":"0.1.0","author":{"name":"Pipkin"},"description":"Notify Pipkin when local Claude Code usage changes."}` + "\n",
		"hooks/hooks.json":           `{"modules":["./register.js"]}` + "\n",
		"hooks/register.js":          strings.Replace(claudeMod, `"PIPKIN_EVENT_DIR"`, string(encoded), 1),
	}
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		if action != "claude" {
			return "absent", nil
		}
		if err := os.MkdirAll(skills, 0o700); err != nil {
			return "", err
		}
		stage, err := os.MkdirTemp(skills, ".pipkin-*")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(stage)
		for name, content := range files {
			if err := writeFileAtomic(filepath.Join(stage, name), []byte(content), 0o600); err != nil {
				return "", err
			}
		}
		if err := os.Rename(stage, root); err != nil {
			return "", err
		}
		return "Pipkin mod installed. Start a new local Claude Code session.", nil
	}
	for name, content := range files {
		current, err := readIntegrationFile(filepath.Join(root, name))
		if err != nil || string(current) != content {
			return "modified", errors.New("~/.claude/skills/pipkin differs from this installation. Move it aside before trying again")
		}
	}
	if action == "remove" {
		for name := range files {
			if err := os.Remove(filepath.Join(root, name)); err != nil {
				return "", err
			}
		}
		// Only remove empty folders. Leave any user additions in place.
		os.Remove(filepath.Join(root, ".claude-plugin"))
		os.Remove(filepath.Join(root, "hooks"))
		os.Remove(root)
	}
	return "installed", nil
}
