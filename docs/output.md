# JSON output reference

Use `pipkin usage --json` for a fresh reading or `pipkin status --json` for the
background helper's cached snapshot. Neither command needs a USB display.
Use `pipkin tasks --json` for a fresh check of local task signals.
The schema is defined by [`Status`](../internal/pipkin/helper.go),
[`Reading`](../internal/pipkin/readings.go) and
[`TaskSnapshot`](../internal/pipkin/tasks.go). Examples below use invented data.

## Commands and errors

| Command | Result |
| --- | --- |
| `pipkin usage --json` | Collects both providers independently. Initializes local configuration if needed; leaves the helper snapshot, retry schedule and display alone. On Windows a verified Claude reset balance can update the local reset cache. |
| `pipkin status --json` | Reads the saved snapshot and replaces `pid` with the current helper PID or zero. Does not contact providers or probe USB. |
| `pipkin tasks --json` | Checks Claude Code and local Codex hook events within five seconds. Leaves the helper snapshot unchanged. |
| `pipkin usage` | Human-readable fresh usage and provider errors. |
| `pipkin status` | Human-readable helper, display, cached allowance and task counts. Does not create files. |
| `pipkin tasks` | Human-readable task counts per app. |

JSON commands write one indented object and a newline to stdout. Read the whole
object after the command exits and keep stderr separate. Text output and object
key order are not interfaces.

| Exit status | Meaning |
| --- | --- |
| `0` | Command completed. Provider data can still be unavailable; inspect `states` and errors for allowance or provider `coverage` for tasks. Cached status may have `pid: 0`. |
| `1` | Command failed, for example due to invalid arguments, unreadable configuration or a missing/malformed snapshot. stderr contains `pipkin: ...`; no JSON error envelope is emitted. |
| `2` | Unknown command; stderr contains an error and a suggested command or help. Suggestions never run a command. |

`status --json` reports a missing or unreadable snapshot as “no helper snapshot
yet” and suggests `usage --json`. Provider errors alone do not change the exit
status of `usage --json`.

Text output is for people and can change between releases. `usage` prints a
progress line to stderr only in an interactive terminal, never in JSON mode.

## Snapshot

`schema_version` is `1`, independent of the software and USB protocol versions.
Ignore unknown optional keys within this schema; reject an unsupported schema
version. Providers are keyed as `codex` and `claude` and can appear independently.

| Field | Type / presence | Meaning |
| --- | --- | --- |
| `schema_version` | Integer, always | JSON schema version. |
| `version` | String, always | CLI version for fresh usage; writing helper's version for cached status. |
| `pid` | Integer, always | Fresh usage emits `0`; cached status reports the current helper PID or `0`. |
| `device` | Object or null, always | Fresh usage emits null. Helper snapshots contain `{}`, a connection or an error. |
| `states` | Provider → string; omitted when empty | Collection state for each provider that has completed a read. |
| `readings` | Provider → reading, always | Fresh usage includes both providers, with placeholders on failure. Helper startup may have `{}` or only one provider. |
| `codex_error`, `claude_error` | String; omitted when empty | Latest collection error. Wording is not a stable error code. |
| `updated` | Unix seconds, always | Collection start time for fresh usage; last changed snapshot time for the helper. |
| `tasks` | Task snapshot; omitted before the first check and in fresh usage | See [tasks](#tasks). Independent of allowance availability. |

A connected `device` contains string fields `port`, `firmware` and `board`, the
display's board as its firmware reports it: `esp32-2432s028r` for the 2.8-inch
CYD or `es3c40p` for the 4-inch ES3C40P. A failed
port-open attempt can supply `error`. `{}` means no recorded connection or error;
null means USB was not inspected. A cached connection is last known, especially
when `pid` is zero. It does not indicate provider availability.

## Provider states and freshness

| State | Meaning |
| --- | --- |
| `available` | A subscription reading was collected. Individual metrics may still be missing; the provider app need not be open. |
| `unavailable` | Networking, permissions, missing or unsupported CLI, malformed data or another collection error. The helper retains its last quota and observation time. Fresh usage has no previous quota. |
| `signed_out` | No usable sign-in, an expired sign-in, incompatible auth mode or confirmed account mismatch. Previous quota and identity are cleared. |
| Key absent | The helper has not finished its first collection for this provider. |

Treat an unfamiliar state as unknown. JSON has no `stale`, `loading`, retry time
or in-flight flag. Use `observed` for reading age, `updated` for snapshot age and
`pid` for helper status. Reading a cache never makes its contents fresh. If a
reset has passed, retain the last allowance and show “Awaiting refresh.” Do not
refill a gauge until the provider confirms new usage.

The firmware marks readings stale after five minutes. A JSON consumer may use
that threshold too; failed refreshes warrant “Last known” even sooner. Missing
or future `observed` values mean unknown age or clock skew. A stopped helper can
leave a valid snapshot whose provider and USB states are historical.

The helper polls each provider about four minutes after a successful read.
A Codex stop or Claude measurement can prompt an earlier check, at most
once a minute per provider. Concurrent signals are combined. Provider reads
have a 45-second budget. A timeout retries after thirty seconds. Other
failures normally wait fifteen minutes. Wake and clock changes request
fresh data. The two providers need not share an observation time.

For a continuously visible UI, read cached status and update countdowns locally.
Repeated `usage --json` calls make new requests without the helper's backoff.

## Tasks

`pipkin tasks --json` returns `schema_version: 1`, `observed_at` (Unix seconds,
when the check finished) and `providers`, keyed by `claude` and `codex`. Each
provider has a `coverage` and a `tasks` list:

| `coverage` | Meaning |
| --- | --- |
| `partial` | Tasks were seen. Others may have been missed. |
| `unavailable` | Nothing usable was seen: the app may be closed, incompatible or slow to answer. `tasks` is `null`. |
| `unsupported` | Reserved for a source that cannot run on this system. `tasks` is `null`. |

Each task has exactly these fields:

| Field | Meaning |
| --- | --- |
| `id` | Stable opaque ID, unique per provider. Contains no title, path or prompt. |
| `updated_at` | The source update time in Unix seconds. Both current collectors emit `null`. |
| `status` | `working`, `needs_attention`, `blocked`, `idle` or `unknown`. |

| `status` | Meaning |
| --- | --- |
| `working` | The app reports the task is running. |
| `needs_attention` | The task is waiting for you: an approval, a question or other input. |
| `blocked` | Reserved for a confirmed blocked task. Neither current collector infers this from an error. |
| `idle` | The engine reports idle or the turn ended. Success is unknown. |
| `unknown` | The task exists but its state can't be determined. |

Count tasks by status and show only the counts you have. Coverage is never
complete, so a missing status doesn't mean zero and the list has no total.
Treat unfamiliar `coverage` values as unavailable and unfamiliar statuses as
`unknown`.

Claude Code lists local interactive sessions, including terminal and desktop
Code work. Pipkin excludes its own usage probes and ambiguous process IDs.
Codex counts sessions seen by the [optional hooks](data-sources.md#optional-integrations).
Question cards require separate opt-in. A skipped card can stay pending until
the turn ends or the signal expires. A plain-text reply may leave a card
pending. A Codex observation expires after five minutes without a new signal.
An idle engine may still have a question open in the UI.

While awake, the helper checks both sources about every two seconds. It
updates the snapshot on changes and at least every 15 seconds. Sleep and
wake discard earlier results. When stopped, or if a check is 45 seconds old
or in the future, `status --json` preserves `observed_at` and reports
`tasks: null` with unavailable or unsupported coverage. The display also
expires counts after 45 seconds.

`pipkin tasks` never updates the cache or the display. The helper sends the
display only each provider's coverage and its working, needs-attention and
blocked counts, when they change and at least every 15 seconds. See the
[display protocol](https://github.com/damian-w/pipkin/blob/main/docs/protocol.md#local-tasks).

```json
{
  "schema_version": 1,
  "observed_at": 1800000000,
  "providers": {
    "claude": {"coverage": "unavailable", "tasks": null},
    "codex": {
      "coverage": "partial",
      "tasks": [
        {"id": "codex:opaque-example", "updated_at": null, "status": "needs_attention"}
      ]
    }
  }
}
```

## Reading fields

| Field | Type / presence | Meaning |
| --- | --- | --- |
| `source` | String; omitted when empty | Usage source, for diagnostics. |
| `plan` | String; omitted when empty | Provider's plan label; no fixed enumeration. |
| `account` | String, always | Opaque installation-scoped identity, or `codex`/`claude` when unknown. |
| `observed` | Unix seconds; omitted when zero | Codex App Server read time or verified Claude usage time. Missing means unknown age. |
| `session`, `weekly` | Window or null, always | Session and weekly allowance. Null means no known window. |
| `session_no_cap` | Boolean; emitted only when true | Confirmed weekly-only Codex plan; `session` is null. |
| `models` | Name → window; omitted when empty | Additional model/scoped limits, which can overlap main limits. |
| `extra_usage` | Object; omitted when unavailable | Claude's provider-reported extra usage. |
| `credits` | Object; omitted when unavailable | Codex's provider-reported credits. |
| `reports_banked` | Boolean; emitted only when true | The reading supports reporting reset grants. |
| `banked` | Nonnegative integer; omitted when unknown | Available reset grants; zero is a known balance. |
| `banked_observed` | Unix seconds, optional | Date of the Claude Desktop reset inventory. Independent of `observed`. |
| `reset_grants` | Array; omitted when empty or unavailable | Claude reset types, counts and expiration dates. |

Optional objects are omitted when unavailable; readers should also tolerate null.
Missing or null readings can occur. No missing metric should be converted to
zero.

### Source and account

Sources are `codex-app-server` and `claude-code`. Previously saved snapshots
may have different source names. Account references hash an installation
salt, the user and the workspace. References may change after upgrading
from 2.2.1 or resetting the configuration. Clear history on account changes.
Never merge readings based on equal percentages or a placeholder account.

### Allowance windows

| Field | Type / presence | Meaning |
| --- | --- | --- |
| `used` | Integer, always | Tenths of a percent used, rounded and clamped to `0..1000`. |
| `reset` | Unix seconds; omitted when unknown | Absolute reset time, within `1577836800..4102444800`. |
| `seconds` | Positive integer; omitted when unknown | Window duration, not a countdown. Codex accepts up to 366 days. |
| `not_started` | Boolean; emitted only when true | Confirmed idle session. Takes precedence over `used`. |

Calculate the number and gauge from the same remaining value:

```text
remaining_percent = (1000 - used) / 10
remaining_ratio   = (1000 - used) / 1000
```

`used: 235` means 76.5% remaining; `0` means 100%; `1000` means 0%.
For `not_started: true`, show “Starts with your first message” without a numeric
gauge or countdown. Claude reports this only for exactly zero utilization and an
explicit null reset. Zero usage with a valid reset remains an active window.

Null session with `session_no_cap: true` means “No session cap”; other null
windows mean “Unknown.” There is no weekly no-cap flag. Use supplied durations
instead of deriving entitlements from plan names. Claude normalizes sessions to
18,000 seconds and weekly/model windows to 604,800 seconds; Codex classifies its
windows by returned duration.

Countdowns use `max(0, reset - nowUnixSeconds)`. Convert seconds to milliseconds
only where a UI API requires it. Missing reset means no countdown; passed reset
means “Awaiting refresh.” JSON does not expose a window ID.

Model keys are dynamic, such as `sonnet`, `opus` or `codex_spark_weekly`. Each
value follows the window contract. Show them separately; do not add percentages
or subtract model usage from the main limit.

### Claude extra usage

| Field | Type / presence | Meaning |
| --- | --- | --- |
| `enabled` | Boolean, always | Provider reports extra usage enabled; defaults to false when omitted upstream. |
| `used` | Number or null, always | Amount used in the named currency. |
| `limit` | Positive number or null, always | Reported cap. |
| `remaining` | Number or null, always | `max(0, limit - used)` when both are known. |
| `currency` | String; omitted when empty | Provider currency or `USD` by default. Amounts are already converted from cents. |
| `reset` | Unix seconds; omitted when unknown | Extra-usage reset, independent of allowance windows. |

A source cap of zero means uncapped and becomes null, as do missing/invalid
caps. JSON cannot distinguish these cases: show “No reported cap,” not a zero
cap or confirmed unlimited usage. Disabled extra usage should read “Off.”

### Codex credits and banked resets

Credits contain `has_credits` (boolean or null), `unlimited` (boolean) and
`balance` (nonnegative number or null), all always emitted. Balance is in provider
credit units, with no USD conversion. Unlimited takes precedence; otherwise show
the known balance, including zero. A reported absence of credits with no balance
normalizes to zero. Available credits with a null balance mean “Balance unknown.”

Banked resets are separate from credits and monetary usage. `reports_banked: true` without `banked` means an unknown balance; an absent flag does not prove
the plan has no resets. Both providers set the flag on successful reads. Claude uses a
separately dated personal Desktop cache, skips expired grants and caps the sum at
1,000,000. The USB writer caps either provider's count at 1,000,000. Neither
credits nor reset grants have purchase or redemption controls in the CLI.

### Claude reset grants

| Field | Type / presence | Meaning |
| --- | --- | --- |
| `type` | String, always | `full`, `fable` or `unknown`. |
| `remaining` | Positive integer, always | Resets left on this grant, capped at 1,000,000. |
| `expires_at` | Unix seconds; omitted when unknown | Grant expiration, within `1577836800..4102444800`. |

Only unexpired grants with resets left are included. Missing or invalid inventory
omits `reset_grants`; use `reports_banked` and `banked` to distinguish an unknown
balance from zero.

## Examples

Fresh usage with known optional metrics and a missing Claude weekly reset:

```json
{
  "schema_version": 1,
  "version": "2.0.0",
  "pid": 0,
  "device": null,
  "states": {"codex": "available", "claude": "available"},
  "readings": {
    "codex": {
      "source": "codex-app-server",
      "plan": "pro",
      "account": "c1111111111111111",
      "observed": 1790683202,
      "session": {"used": 235, "reset": 1790686800, "seconds": 18000},
      "weekly": {"used": 412, "reset": 1791115200, "seconds": 604800},
      "models": {"codex_spark_weekly": {"used": 200, "seconds": 604800}},
      "credits": {"has_credits": true, "unlimited": false, "balance": 120.5},
      "reports_banked": true,
      "banked": 2
    },
    "claude": {
      "source": "claude-code",
      "plan": "max",
      "account": "a2222222222222222",
      "observed": 1790683203,
      "session": {"used": 133, "reset": 1790694000, "seconds": 18000},
      "weekly": {"used": 500, "seconds": 604800},
      "extra_usage": {"enabled": true, "used": 12.5, "limit": 50, "remaining": 37.5, "currency": "USD"},
      "reports_banked": true,
      "banked": 0,
      "banked_observed": 1790680000
    }
  },
  "updated": 1790683200
}
```

Cached status after a Codex refresh error and Claude sign-out. Codex's observation
time remains unchanged; Claude's old quota is cleared. If the helper stops,
`status --json` returns the same cached fields with `pid: 0`.

```json
{
  "schema_version": 1,
  "version": "2.0.0",
  "pid": 4321,
  "device": {"port": "COM9", "firmware": "2.1.0", "board": "esp32-2432s028r"},
  "states": {"codex": "unavailable", "claude": "signed_out"},
  "readings": {
    "codex": {
      "source": "codex-app-server",
      "plan": "pro",
      "account": "c1111111111111111",
      "observed": 1790683202,
      "session": {"used": 235, "reset": 1790686800, "seconds": 18000},
      "weekly": {"used": 412, "reset": 1791115200, "seconds": 604800},
      "models": {"codex_spark_weekly": {"used": 200, "seconds": 604800}},
      "credits": {"has_credits": true, "unlimited": false, "balance": 120.5},
      "reports_banked": true,
      "banked": 2
    },
    "claude": {"account": "claude", "session": null, "weekly": null}
  },
  "codex_error": "Can't reach Codex. Check your internet connection.",
  "claude_error": "Sign in with a subscription using claude auth login.",
  "updated": 1790684400
}
```

Startup can emit empty `readings`, `{}` for `device` and no `states`. Show a
waiting state. Fresh failures emit provider placeholders with null session and
weekly values, corresponding states/errors and no `observed`.

## Display integrations

Show remaining allowance, reset countdown and age for each provider. Keep zero,
unknown, no cap, not started and last known distinct. Use text/icons alongside
colour and give screen readers the remaining percentage. Keep helper, USB and
provider status separate. Escape provider-controlled labels and errors.
Use `codex login` or `claude auth login` to renew a sign-in.

JSON is not a USB packet. The helper sends session/weekly windows, account,
observation time and banked resets using the [display protocol](https://github.com/damian-w/pipkin/blob/main/docs/protocol.md).
Claude windows and banked resets use separate patches after an initial full
snapshot. Windows use their verified date when available. Claude's cached
reset count uses `observed=null` on USB. Use `banked_observed` in JSON to
check its age. Codex resets share their allowance timestamp.
Plan, source, models, credits, extra usage, reset grant details and JSON errors
stay on the computer.
Unknown serial keys are rejected by the firmware, so adding display metrics
requires a coordinated protocol/firmware update. See the
[shared packet fixture](../internal/pipkin/testdata/helper_packets.txt).
