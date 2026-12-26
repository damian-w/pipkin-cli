# Data sources and privacy

## Existing sign-ins

Install the CLI for each provider you use and sign in with a subscription.
The helper uses the local CLI profile, which can differ from the desktop app.
Check both the account and the selected workspace if the numbers differ.

| Provider | Setup | Check |
| --- | --- | --- |
| ChatGPT | [Codex CLI](https://learn.chatgpt.com/docs/cli) and `codex login` | `codex login status` |
| Claude | [Claude Code](https://code.claude.com/docs/en/setup) and `claude auth login` | `claude auth status` |

Run `pipkin usage` to check the result. If the background helper can't find
a CLI, compare `pipkin status` with `pipkin usage`. The service can have a
different PATH and profile from your shell. Pipkin checks absolute PATH
entries, `~/.local/bin` and on macOS also `/opt/homebrew/bin` and
`/usr/local/bin`. It ignores the current directory. Windows needs native
`.exe` launchers. Shell aliases and `.cmd` wrappers don't work.

### Upgrading from 2.2.1

Pipkin no longer reads cookie databases, decrypts app credentials or requests
Keychain access. An older updater can still print its previous Keychain
instructions during the upgrade. No authorization step is needed for the
new helper. Run `pipkin integrations codex` to enable Codex task detection.
Provider account references and task IDs may change once during migration.

## Allowances and freshness

Pipkin starts short-lived CLI processes in your home directory with a limited
environment. It omits API keys from the invoking shell and discards stderr.
The CLIs manage credentials, may contact their providers, and can return
cached results. Pipkin checks the CLI identity before and after a read.
A sign-out or confirmed identity change clears the previous balance.

- **Codex** uses App Server over standard input and output. Pipkin calls
  `account/read` and `account/rateLimits/read` to get the plan, windows,
  model limits, credits and available reset count where reported.
- **Claude Code** uses the experimental `get_usage` control request in safe
  mode with tools and session persistence disabled. No model prompt is sent.
  Pipkin requires a 2.1 build at or above 2.1.358 and requests
  `skip_behaviors` to avoid history analysis. Other release lines need
  verification before use.
- **Claude reading time** comes from the reported breakdown when available.
  If missing on Pro or Max, Pipkin reads up to 2 MiB from `~/.claude.json`
  or `$CLAUDE_CONFIG_DIR/.claude.json` in memory. This mixed configuration
  file can include unrelated settings. Pipkin extracts only account fields
  and cached usage. It accepts the timestamp only when account UUIDs,
  email, organization, normalized limits and extra usage match. The reading
  otherwise has unknown age.
- **Claude banked resets** come from one matching Claude Desktop usage
  cache entry on personal Pro and Max plans. Pipkin verifies its key and
  response date, and filters expired, spent, paused and future grants.
  On Windows, Pipkin supports the packaged app's Chromium blockfile cache in
  `%LOCALAPPDATA%\Claude-Data\claude_pzs8sxrjxfjjc`. Pipkin checks the index
  bucket for the signed-in organization and verifies the complete usage key
  before reading its response. It ignores incomplete or changing records.
  Some Windows builds use a three-file SQLite cache (`SQLCacheWal3`) that
  Desktop locks while running. Pipkin reads the matching entry through
  Windows' built-in SQLite library after a clean exit. It verifies both the
  key and checksums and skips files with pending journal changes.

  To refresh a Windows balance, open **Settings → Usage**, quit Desktop
  from the system tray when safe, then run `pipkin usage` before reopening
  it. The helper also checks on its usual schedule. On Windows both commands
  share a private `cache/claude-resets.json` in Pipkin's folder. It holds
  one account's opaque identifier, plan, grant details, total and original
  observation time. On a lock, Pipkin can reuse a matching balance after
  dropping expired grants. It clears the previous balance on confirmed
  sign-out, account change or plan change. Without a verified balance
  the count remains unknown.

  A reset used elsewhere can still appear until Desktop refreshes its
  cache and Pipkin reads it again. `pipkin usage` shows the balance's own
  age. The display receives the last-known total with unknown age so an old
  inventory cannot trigger a warning for fresh usage.

The helper checks again roughly four minutes after a success. Optional
signals can bring that forward to once per minute per provider during work.
An earlier request must finish first. The CLI protocols and cache formats can
change. The [output reference](output.md) explains unavailable data and retries.

## Data handling

The provider CLIs handle subscription traffic. Pipkin sends no telemetry.
There is no Pipkin server receiving usage, conversation text or credentials.

Installation and `pipkin update` download CLI releases from GitHub.
`pipkin update` also checks GitHub for newer display firmware, using the
version your display last reported. It never probes or flashes the display.

When you run `pipkin flash`, Pipkin asks the GitHub CLI (`gh`) to look up the
firmware release using your existing github.com sign-in. If that request
can't run or fails, Pipkin checks anonymously. GitHub CLI handles authentication.
Pipkin downloads the firmware files and the pinned Espressif flashing tool
directly from GitHub without adding credentials. These requests never include
Claude or Codex credentials or usage readings. See the [firmware guide](firmware.md).

Saved readings and output identify accounts with an
installation-specific hashed value, not a name, email address, provider account ID
or credential. Error messages omit provider response bodies and secrets.

Pipkin reads usage and the account information needed to verify it. It does not
submit model requests, redeem resets, purchase credits, or change subscription
settings.

## Tasks

The helper reads local activity about every two seconds while awake. Counts
can include terminal and local desktop sessions together. Task status is
independent of quota identity. Remote sessions, Claude Chat and Cowork are
outside the tested coverage. A missing task never proves a job finished.

- **Claude Code** uses `claude agents --json`. Pipkin counts interactive
  sessions once, excludes its own usage checks and skips ambiguous process
  IDs. An idle engine can still have an unanswered message on screen.
- **Codex** needs local hooks. App Server has no inventory of the other app's
  open chats. Pipkin observes model requests, permission requests, stops,
  interruptions and session ends. A model retry can follow an error, so the
  helper can't reliably label a task blocked. A silent task drops out after
  five minutes. On macOS, pre-wake events are ignored.
- **Question cards** require the optional Question hooks. They cover
  structured tool calls and replies. A plain-text question has no reliable
  signal. Skipping a card or typing a separate message may leave the marker
  pending until the turn ends or the observation expires.

### Optional integrations

Use the default provider profiles. Installation and updates do not enable
integrations automatically. These commands modify only the selected setup.

| Command | Effect |
| --- | --- |
| `pipkin integrations status` | Inspect the configured hooks and mod. Check hook trust separately in Codex. |
| `pipkin integrations codex` | Add five lifecycle hooks to `~/.codex/hooks.json`. |
| `pipkin integrations questions` | After the five above, add `PreToolUse`, `PostToolUse` and `UserPromptSubmit`. |
| `pipkin integrations claude` | Install a local mod in `~/.claude/skills/pipkin`. It writes a time signal when rate limits change. The verified CLI remains the source of allowances. |
| `pipkin integrations remove` | Remove this installation's hooks and mod. Keep other handlers. |

In **Codex Settings → Hooks**, review only the commands pointing at the
installed Pipkin binary with `hook` or `question-hook` and your Pipkin home.
Pipkin sets the Codex hook status message and the Claude Code mod display
name to **Pipkin**. Codex may show the command path during review.
Start new local sessions after setup or removal. Existing sessions can keep
their previous settings. Run `pipkin tasks` during a turn to check detection.

Hook payloads can contain private text. The optional Question hooks receive
**every submitted prompt** in memory to recognize an answer envelope. Pipkin
saves only hashed identifiers, status, timestamps and empty Question markers
in its private `events` directory. It never decides permissions or sends a
reply. It does not read transcripts. Over USB, task packets contain only
coverage, time and counts. See [task JSON](output.md#tasks).

## Local files and controls

Pipkin keeps settings, helper/display status, its latest usage snapshot and a
diagnostic log in `~/Library/Application Support/Pipkin` on macOS,
`~/.local/share/pipkin` on Linux, or `%LOCALAPPDATA%\Pipkin` on Windows. `PIPKIN_HOME`
can override this location; Linux also respects `XDG_DATA_HOME`.

Snapshots can include plan, allowance and model limits, reading and reset times,
banked resets and their types and expiration dates, the hashed account reference
and other provider-reported usage details, plus task statuses, saved when they
change and at least every 15 seconds. Raw provider responses are not saved.
Logs can include diagnostic errors, local file paths and
display connection details. Each snapshot replaces the previous one, and the log
rotates as it grows. Pipkin does not upload or cloud-sync
these files; they remain until removed.

If `config.json` is damaged, `pipkin install` saves a private
`config.json.backup-*` copy and starts fresh settings. Other commands leave it
untouched and ask you to run `pipkin install`. On macOS and Linux, the installer
prints any PATH command for you to paste; it never edits shell startup files.

`pipkin stop` pauses automatic checks until you next log in to this computer or
run `pipkin start`. Separately configured hooks can keep writing events
while the helper is stopped. Use `pipkin integrations remove` to disable them.
`pipkin uninstall` removes the integrations, helper, automatic startup and Pipkin's folder,
leaving provider sign-ins intact. To avoid deleting the wrong thing, it refuses
a folder that doesn't look like Pipkin's, contains other files or links, or is
your home or current folder.

## Output and display support

The [output reference](output.md) covers JSON fields, units, missing values,
provider states, freshness and errors, and [what the display receives](output.md#display-integrations).

## Compatibility

Pipkin supports macOS, Linux and Windows on AMD64 and ARM64. Automated tests run
on all three operating systems.
