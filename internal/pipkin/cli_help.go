package pipkin

import (
	"fmt"
	"strings"
)

const statusHelp = `
Also shows your Claude Code and Codex tasks. Doesn't contact Claude or Codex.
Running 'pipkin' on its own shows the same view.

  --json  Print the saved status as JSON
`

const tasksHelp = `
Reads local CLI and desktop activity. Codex needs hooks. Run
'pipkin help integrations' to set them up. Coverage is partial.

  --json  Print each task's status as JSON
`

const usageHelp = `
Sign in with 'codex login' and 'claude auth login' for the providers you use.
Includes model limits, credits and extra usage when available.

  --json  Print every allowance field as JSON
`

const stopHelp = `
The display stops updating. Run 'pipkin start' to resume sooner.
`

const uninstallHelp = `
Removes Pipkin's integrations, settings and logs. Keeps your CLI sign-ins.
`

const installHelp = `
Installs Pipkin and starts it each time you log in. Run it again to repair
Pipkin. Sign in with 'codex login' and 'claude auth login' as needed.
For optional updates, run 'pipkin help integrations'.
`

const updateHelp = `
Your settings and sign-ins are kept. If newer display firmware is available,
run 'pipkin flash' to install it.
`

const integrationsHelp = `
  status     Inspect the integration setup without changing it
  codex      Register five Codex hooks for local task activity
  questions  Add three hooks for Question cards after setting up codex
  claude     Install a Claude Code mod to signal allowance refreshes
  remove     Remove Pipkin's hooks and mod

Review new hooks in Codex, then start a new local session. The optional
questions hooks pass every submitted prompt through Pipkin in memory.
Pipkin saves no prompt or answer text. Claude task counts need no mod.
`

const flashHelp = `
Downloads the latest firmware, checks your display and asks before writing.
Updates keep your settings. With several displays connected, it asks which one
to flash. Keep the USB cable plugged in until it finishes; Ctrl-C is safe until
writing starts.

  --reinstall        Write the same version again to repair a failed update
  --port PORT        Choose a port, e.g. /dev/cu.usbserial-110 or COM9
  --version VERSION  Install a specific firmware version

Guide: github.com/damian-w/pipkin-cli/blob/main/docs/firmware.md
`

type cliOptionError struct{ message string }

func (e *cliOptionError) Error() string { return e.message }

func invalidCLIOption(value string) error {
	label := "unexpected argument"
	if strings.HasPrefix(value, "-") {
		label = "unknown option"
	}
	return &cliOptionError{fmt.Sprintf("%s %q", label, terminalText(value))}
}

func suggestCLICommand(name string, commands []cliCommand) string {
	name = strings.ToLower(name)
	if len(name) > 64 {
		return ""
	}
	prefix, matches := "", 0
	for _, command := range commands {
		if command.summary != "" && name != "" && strings.HasPrefix(command.name, name) {
			prefix, matches = command.name, matches+1
		}
	}
	if matches == 1 {
		return prefix
	}
	if matches > 1 {
		return ""
	}
	best, score, tied := "", 3, false
	for _, command := range commands {
		if command.summary == "" {
			continue
		}
		distance := cliEditDistance(name, command.name)
		if distance < score {
			best, score, tied = command.name, distance, false
		} else if distance == score {
			tied = true
		}
	}
	if tied {
		return ""
	}
	return best
}

func cliEditDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for i := range row {
		row[i] = i
	}
	for i := range len(a) {
		previous := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := 0
			if a[i] != b[j] {
				cost = 1
			}
			next := min(row[j+1]+1, row[j]+1, previous+cost)
			previous, row[j+1] = row[j+1], next
		}
	}
	return row[len(b)]
}
