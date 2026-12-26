<h1 align="center">Pipkin CLI</h1>

<p align="center"><strong>Your agentic AI allowance, at a glance.</strong></p>

<p align="center">
  <img src="docs/images/badge-works-with-codex.svg" alt="Works with Codex" height="28">
  <img src="docs/images/badge-works-with-claude-code.svg" alt="Works with Claude Code" height="28">
</p>

Pipkin is a small USB display for your desk. It shows how much of your Claude and
Codex allowance you have left, and when it resets, so you don't have to dig
through settings in the middle of your work.

This repository holds the helper that runs on your computer and keeps the display
up to date. Pipkin uses your existing command-line sign-ins. You don't need
a Pipkin account, API keys or another subscription.

## What you need

- A Pipkin display, either a kit or one you've built from a 2.8-inch CYD or 4-inch
  ES3C40P board.
- A USB **data** cable. Some cables only carry power and won't work.
- A Mac, Windows PC or Linux computer.
- For ChatGPT, install [Codex CLI](https://learn.chatgpt.com/docs/cli) and
  sign in with `codex login`.
- For Claude, install [Claude Code](https://code.claude.com/docs/en/setup) and
  sign in with `claude auth login`. Usage currently requires a 2.1 build
  from 2.1.358 onwards.

Install just the CLI for each service you use. Check that its account and
workspace match the desktop app. On Windows, Pipkin needs native `.exe`
launchers for the provider CLIs. We've tested usage, task indicators and USB
reconnection on physical displays with macOS and Windows 11. Linux hardware
testing is still pending.

## Install

You'll paste one line into a terminal window. After that, Pipkin looks after
itself.

**Mac:** open **Terminal** (press ⌘ Space, type *Terminal*, then press Return),
paste this line and press Return:

```sh
curl -fsSL https://pipkin.io/install.sh | sh
```

**Windows:** open **PowerShell** from the Start menu, paste this line and press
Enter:

```powershell
irm https://pipkin.io/install.ps1 | iex
```

**Linux:** run the Mac command in your terminal.

Then plug in your display. Your numbers appear shortly, and Pipkin starts by
itself each time you sign in to your computer.

Run `pipkin usage` to check the sign-ins. The upgrade from 2.2.1 replaces
Pipkin's direct access to saved credentials. No new Keychain approval for
Pipkin is needed.

## Optional task and usage updates

Claude Code task detection works with the CLI alone. For Codex tasks, run
`pipkin integrations codex`. To include Question cards, also run
`pipkin integrations questions`. The latter passes every submitted prompt
through the local hook in memory. Pipkin saves no prompt or answer text.

Review Pipkin's commands in **Codex Settings → Hooks** and start a new local
chat. In Claude Code, `pipkin integrations claude` installs an optional mod
that prompts an earlier usage check when limits change. Start a new local
Code session to load it. Run `pipkin integrations status` to check setup or
`pipkin integrations remove` to undo it. See [data sources](docs/data-sources.md)
for coverage and privacy details.

## What the display shows

Pipkin shows remaining session and weekly allowances when available. Some
Codex plans have only a weekly limit. Blue dots show active tasks and amber
dots show tasks waiting for you. The reset badge shows available resets.
Claude's count is a last-known balance. To refresh it on a personal plan,
open **Settings → Usage** in Claude Desktop and allow time for Pipkin's next
check. On Windows, Claude Desktop can lock the reset balance while it runs.
If the badge is missing or out of date, open **Settings → Usage**, then quit
Claude Desktop from the system tray when your work is finished. Run
`pipkin usage` before reopening Desktop. The display picks up the saved
balance on its next check. Session and weekly bars work independently.

If **Stale Reading** appears intermittently on Windows, check that the PC's
clock is correct. In **Settings → Time & language → Date & time**, choose
**Sync now** and allow a few minutes for the next reading.

The display goes to sleep with your computer and wakes up with it. On Mac and
Windows, it also switches off when your screens do. If you unplug it, it
reconnects on its own when you plug it back in.

If a sign-in expires, sign in again with the corresponding CLI and run
`pipkin restart` to check immediately.

## Handy commands

You won't need these day to day, but they're there if something looks off. Type
them into a terminal window. On Windows, open a new PowerShell window after
installing so it can find `pipkin`.

| Command | What it does |
| --- | --- |
| `pipkin status` | Checks Pipkin, your display and your allowance |
| `pipkin usage` | Shows your Claude and Codex allowance right now |
| `pipkin tasks` | Checks local CLI and desktop tasks |
| `pipkin integrations status` | Checks the optional hooks and mod |
| `pipkin restart` | Restarts Pipkin if the display stops updating |
| `pipkin update` | Updates Pipkin to the latest version |
| `pipkin flash` | Installs or updates the display's firmware |
| `pipkin uninstall` | Removes Pipkin from your computer |

Run `pipkin` on its own for a quick status check, or `pipkin help` to see every
command. Task counts can include both terminal and local desktop sessions.
Long silent tasks, remote work and conversations already open when you set up
hooks can be missed.

On a Mac or Linux, if the terminal says `pipkin: command not found`, use the
command the installer printed, or `~/.local/bin/pipkin`.

## Updating your display

The display's firmware gets improvements too. With the display plugged in, run:

```sh
pipkin flash
```

Pipkin downloads the latest firmware, shows you what it's about to do, and only
goes ahead once you say yes. Updates keep your display's settings, and
`pipkin update` tells you when new firmware is out. The same command sets up a
display you've built yourself. The [firmware guide](docs/firmware.md)
covers supported boards and troubleshooting.

## Privacy

The installed CLIs handle provider authentication. Pipkin asks them for usage
and checks the account and workspace. It also checks local Claude caches for
reading times and banked resets. Task detection uses the local Claude Code
session list and optional Codex hooks. Pipkin saves opaque task identifiers
and statuses, never transcripts. There's no telemetry or Pipkin server
receiving readings. Pipkin uses GitHub to download updates, firmware and the
tool that installs firmware. If you're signed in with GitHub CLI (`gh`), `pipkin flash` uses it to
look up the firmware release. The [data sources guide](docs/data-sources.md) has
the details.

## For developers

Run `pipkin usage --json` or `pipkin tasks --json` to use the readings in
your own scripts or dashboards. See the
[JSON output reference](docs/output.md).
The display talks a simple text [protocol](https://github.com/damian-w/pipkin/blob/main/docs/protocol.md) over USB serial.

To build from source, install the Go version listed in [go.mod](go.mod), then run:

```sh
go test ./...
go build -o pipkin .
./pipkin install
```

On Windows, use `go build -o pipkin.exe .` and `.\pipkin.exe install`. The code lives
in [internal/pipkin](internal/pipkin), with [main.go](main.go) as the entry point.

<p>
  <img src="docs/images/badge-licence.svg" alt="Licence: noncommercial" height="28">
  <img src="docs/images/badge-runs-on.svg" alt="Runs on macOS, Linux and Windows" height="28">
</p>

## Licence

Pipkin's firmware, CLI, installers and documentation are source-available under the
[PolyForm Noncommercial License 1.0.0](LICENSE). You may use, build, modify and share
them for noncommercial purposes, including personal use, study and hobby projects.
Include the licence and its `Required Notice` line when sharing. Selling Pipkin or
products built from it needs separate permission.

If you own a Pipkin, whether a kit or one you've built yourself, you may also use this
software with it for any purpose, including paid work. See the
[terms of use](https://pipkin.io/terms).

Third-party components keep their own licences; see the
[firmware notices](https://github.com/damian-w/pipkin/blob/main/assets/NOTICE.md) and
[CLI notices](https://github.com/damian-w/pipkin-cli/blob/main/NOTICE.md).

Codex is a trademark of OpenAI. Claude and Claude Code are trademarks of Anthropic.
Pipkin is an independent product and is not affiliated with or endorsed by either
company.
