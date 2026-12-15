# RCP supervisor (macOS)

The supervisor is a separate process from the Release Control server. Run it on
the Mac mini that owns the interactive Claude Code or Codex sessions. It polls
the configured Product event queues, claims due deliveries, wakes the exact
registered session once per cycle, and records the adapter outcome.

## Build and configure

Build with `make build` or directly with `go build -o ~/bin/rcp-supervisor ./cmd/supervisor`.
Create `~/.config/release-control/supervisor.json` with mode `0600`:

```json
{
  "rcp_url": "https://rcp.example.com",
  "profile": "default",
  "supervisor_id": "mini-orchestrator",
  "product_ids": ["PRODUCT_ID"],
  "mcp_server_name": "release-control",
  "poll_interval": "15s",
  "idle_window": "5s",
  "wake_timeout": "120s",
  "verify_for": "5s",
  "submit_delay": "800ms",
  "idle_rate_limit": "15m",
  "owner_blocked_rate_limit": "4h",
  "active_markers": ["esc to interrupt", "background task", "bashes running", "agents running", "shells running", "Working ("],
  "headless_kinds": [],
  "allowed_kinds": ["codex", "claude_code", "claude_desktop", "ccr", "other"]
}
```

Set `token_env` instead of `profile` only when a separately managed environment
variable supplies the bearer token. Do not place token values in this file.
With `profile`, the supervisor resolves the same encrypted credential managed by
`release-control login`; it does not print or persist the token. Optional
`rate_limit` overrides the default of six idle windows per session. Optional
`state_file` selects where the non-secret last-wake timestamps are stored. The
`tmux_path`, `codex_path`, `claude_path`, and `pgrep_path` fields can pin command
paths. Defaults are resolved using the launchd `PATH`.

## MCP tool changes

Once per poll cycle the supervisor reads `/healthz` and compares its
`mcp_tools_fingerprint` with the saved value in the state file. The first poll
only records the fingerprint. When it changes, the supervisor enumerates
registered execution-group and user orchestrators for the
configured Products. It sends `/mcp reconnect <mcp_server_name>` only to
`claude_code` orchestrators with a valid registered tmux target. With the optional
provider-routing hook below, Codex registrations also pass through saved-route
resolution; the command is sent only if the selected provider is Claude Code.
Other harnesses are skipped. Workers are not included in the orchestrator listing.

Reconnect uses the same idle and busy checks as other tmux wakes. An active or
busy pane is skipped/failed. Delivery is confirmed only when the pane capture
contains a new case-insensitive occurrence of `reconnected to <mcp_server_name>` after Enter;
older occurrences do not count. An unconfirmed pane remains pending in the state
file and is retried on later poll cycles; a confirmed send is issued once for
that fingerprint. Two registrations with the same tmux target produce one send.
Set `mcp_server_name` to the MCP server's configured client name; it defaults to
`release-control` and accepts letters, digits, `-`, and `_`.

Each human runs their own supervisor with their own agent token on a host and
tmux server they own. A registered wake target is trusted only within that
supervisor's own tmux server. Do not share a tmux server between humans.
Event polling and delivery are filtered by that human's
Integration assignments. `work_available` events are visible and deliverable
only to the registered user or an agent owned by that user. A service principal
can still see and deliver existing Integration events across assignments.
`headless_kinds` defaults to empty, so only registered tmux sessions are woken.
Opt in per kind (currently `codex` and `claude_code`) only when headless resume is
intended; the process-list guard cannot see an interactive TUI whose session ID
is absent from its argv, so enabling headless can start a second session.

Run once in a terminal with `~/bin/rcp-supervisor -config ~/.config/release-control/supervisor.json`.
The process handles SIGTERM and Ctrl-C. It continues polling after transient
HTTP errors.

## tmux session convention

Use one named tmux session for each orchestrator, for example `orch-backend` or
`orch-platform`. Register the orchestrator harness on the execution group at
creation (`orchestrator_harness`) or with `set_execution_group_harness`. The
registration contains `kind` and `tmux_target` (and `session_ref` when available).
Re-register it after every restart that creates a new harness session. Member
executor harnesses on execution claims are for display and turn-end observation,
never wake targets. Keep the orchestrator in that pane
and attach to the same session from another Mac:

Adding unassigned work to a group assigns it to the group's human owner in the
same transaction. Work assigned to another user cannot be added; group turn-end
and wake routing skip members whose current assignee is not the group owner.

For work without a group orchestrator harness, also use `register_user_orchestrator`
with the same harness. Use a Product-specific registration or omit the Product
for a single registration across the caller's visible Products. `work_available`
wakes the session with a fixed prompt to read `next_work` and the question inbox.
A question continuation also points to the event's triggering `question_ids`.
No question text is sent to the terminal by the supervisor. Replacing a group
harness or removing a member retires pending blocker wakes for the old target
and reroutes them to the current eligible target.

```sh
ssh -t <host> tmux attach -t orch-backend
```

The supervisor resolves the registered target to a local tmux session and pane
ID before delivery. Captures, paste, and Enter all use that pane ID even if the
active pane changes. Rate limits use the tmux session ID, not the target alias.
The supervisor waits for stable pane contents and checks the last 15 lines for
busy, permission and provider-limit indicators. Every event-backed message uses
one bracketed paste of the exact batch followed by one Enter after
`submit_delay` (default `800ms`). Missing bracketed paste mode sends nothing and
retains the pending change. An old `[RCP supervisor]` transcript never substitutes
for the new batch. Delivery requires the case-insensitive `esc to interrupt`
marker within `verify_for`; event-backed messages never retry Enter blindly.
Uncertain delivery remains journaled for explicit reconciliation. This records
delivery evidence, never task completion. Legacy adapter calls without event
provenance retain their separate interactive retry behavior.

Missing bracketed paste mode is acknowledged as retryable `failed`, never
terminal `unsupported`. For an active mixed batch, each guarded event receives
`skipped_active`; ordinary task events receive retryable `failed`. Every claim
is acknowledged using that event's supported outcome, with its server retry
delay preserved and its local observation pending until a later delivery.

### Idle and stuck orchestrator wakes

The five `group_*` idle events and legacy `execution_stalled` use the same
active-pane guard, separate from explicit turn-end continuation. When stall
and member staleness overlap, the supervisor uses one guarded wake. Before
typing, the supervisor checks the last 15 lines of two pane captures for the
case-insensitive busy marker and configured `active_markers`. Changing output,
active background tasks, and panes displaying a marker are left alone. The
supervisor ACKs `skipped_active`; RCP records the skip without escalation and
retries after the product's `idle_after` (10 minutes if that check is disabled),
provided the condition still holds. Heartbeats defer group inactivity checks,
but not per-member staleness. Accepted progress refreshes both checks even
for waiting or unclaimed members. `group_member_stale` detects unfinished members
with no `record_progress` for 15 minutes by default; the Product policy can
override that interval or set `member_stale_after_seconds` to zero to disable it.

Batches containing only group idle events share a per-session limit of one
attempt per 15 minutes (`idle_rate_limit`). Mixed actionable batches and task
continuations use `rate_limit`. Owner reminders use their own
per-session limit of one per four hours (`owner_blocked_rate_limit`). Both
timestamps survive a supervisor restart in `state_file`; an active skip does
not use the local rate limit. Locally rate-limited events are left unclaimed.

Guarded idle wakes require a registered tmux pane; there is no headless fallback.
The prompt contains at most 20 unique affected task lines, aggregating reasons
for repeated tasks. Whole previews are budgeted before claiming: an event that
would exceed the task budget remains pending/due for a later cycle. The server
exposes at most 10 members per idle preview. A larger `member_total` produces an
explicit event/group lookup instruction to inspect remaining members against
that event's condition, without restarting waiting or unrelated work. Owner
reminders explicitly forbid resuming owner-blocked work. No agent transcript
enters the prompt.
If RCP supplies a configured orchestrator skill, the prompt includes the exact
`get_agent_skill` call and asks the orchestrator to check and wake its stuck
executors. An owner reminder still forbids waking owner-blocked work.

On the orchestrator host, install the connection with
`release-control connect --harness both --codex-notify --codex-auto-approve --profile default`.
When running Codex TUI with `-a never`, configure the RCP server under
`mcp_servers.<name>.default_tools_approval_mode = "approve"`; without this,
every MCP call fails with “requires approval, but approval policy is never”.
On first start in a new directory, Codex may also ask to trust the folder and
approve hooks. Complete those prompts before expecting supervisor wakes to run.

## Turn-end hooks

Turn-end hooks continue to report `report_turn_end` to the server with the
registered `harness_kind`, exact `session_ref`, and turn ID when available.
Claude Code's `Stop` hook and Codex's `agent-turn-complete` notify event are the
expected sources. The server applies its debounce and emits
`execution_continuation_required`; the supervisor only handles the resulting
durable event. The supervisor batches by the server-computed `wake_target`.
Every member event, including stalled and turn-end continuation, targets the
first open containing group with a registered orchestrator harness. Without one,
RCP uses the assignee's Product-specific or global user orchestrator; if neither
exists, the event escalates with no target and the supervisor ACKs unsupported.
The supervisor never wakes an executor. `verify_for` limits post-send verification
(default: `wake_timeout`); the whole wake is bounded by `wake_timeout`.

## Mac mini installation runbook

On the mini, from a checkout of this repository, build and configure the agent:

```sh
mkdir -p ~/bin ~/.config/release-control ~/Library/Logs ~/Library/LaunchAgents
go build -o ~/bin/rcp-supervisor ./cmd/supervisor
chmod 700 ~/bin/rcp-supervisor
cat > ~/.config/release-control/supervisor.json <<'JSON'
{
  "rcp_url": "https://rcp.example.com",
  "profile": "default",
  "supervisor_id": "mini-orchestrator",
  "product_ids": ["PRODUCT_ID"],
  "mcp_server_name": "release-control",
  "poll_interval": "15s",
  "idle_window": "5s",
  "wake_timeout": "120s",
  "verify_for": "5s",
  "submit_delay": "800ms",
  "allowed_kinds": ["codex", "claude_code"],
  "headless_kinds": []
}
JSON
chmod 600 ~/.config/release-control/supervisor.json
```

Log in once with the installed CLI (`release-control login --url
https://rcp.example.com --profile default`) and complete its browser approval.
Start the orchestrator in its persistent tmux pane, for example:

```sh
tmux new -s orch-backend
```

Have the orchestrator register the group's `orchestrator_harness` with
`tmux_target` set to the exact pane `orch-backend:0.1` through `create_execution_group` or
`set_execution_group_harness`. It claims each member separately with
`claim_execution`. Install the provided plist, replacing `OWNER` with the
mini's short account name:

```sh
cp deploy/launchd/com.deadnodes.rcp-supervisor.plist ~/Library/LaunchAgents/
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.deadnodes.rcp-supervisor.plist
launchctl kickstart -k gui/$(id -u)/com.deadnodes.rcp-supervisor
tail -f ~/Library/Logs/rcp-supervisor.log
```

From a MacBook, attach to the same orchestrator session:

```sh
ssh -t <mini-host> tmux attach -t orch-backend
```

Run a harmless delivery smoke check on the mini with
`scripts/supervisor-smoke.sh orch-backend:0.1`.

## launchd

Copy `deploy/launchd/com.deadnodes.rcp-supervisor.plist` to
`~/Library/LaunchAgents/`, replace `OWNER` with the account's short home-folder
name, create `~/Library/Logs`, and load it:

```sh
mkdir -p ~/Library/LaunchAgents ~/Library/Logs
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.deadnodes.rcp-supervisor.plist
launchctl kickstart -k gui/$(id -u)/com.deadnodes.rcp-supervisor
```

Logs go to `~/Library/Logs/rcp-supervisor.log`. The plist `PATH` includes
`/opt/homebrew/bin` and `~/.local/bin`. To unload:

```sh
launchctl bootout gui/$(id -u)/com.deadnodes.rcp-supervisor
```

## Harness support and limits

| Registered kind | Wake path | Limit |
|---|---|---|
| `codex` | tmux; optional headless `codex exec resume <session_ref> <message>` | Headless requires `headless_kinds: ["codex"]`; process guard is best effort. |
| `claude_code` | tmux; optional headless `claude -p --resume <session_ref> <message>` | Requires `headless_kinds: ["claude_code"]` and CLI auth available to launchd. |
| `claude_desktop` | tmux only | No supported out-of-process Desktop API; without tmux this is acknowledged unsupported. |
| `ccr` | tmux only | No generic router resume protocol is assumed. |
| `other` | tmux only | Adapter-specific wake protocol is not assumed. |

### Limits

Register an orchestrator harness with an exact pane target, either
`session:window.pane` (for example `orch-backend:0.1`) or `%pane_id`. A bare
session target resolves to that session's active pane when delivery occurs, so
pane focus changes can redirect a wake. Run one orchestrator per tmux session;
cooldowns are tracked per session. Headless resume is not used for orchestrator
wakes: every orchestrator must have a tmux target.

The supervisor never scrapes agent session stores. Session refs must be
registered by their owning orchestrator. tmux detection is pane-content based;
it cannot prove semantic readiness. The headless process guard is a best-effort
process-list check, not an OS lock. `pgrep -f <session_ref>` cannot see an
interactive TUI started without the ID in argv. Keep `headless_kinds` empty on
machines hosting interactive sessions to prevent a second copy. ACK records delivery outcome; the RCP event
remains unresolved until its cause clears.

## Manual smoke test

On the Mac mini, run `scripts/supervisor-smoke.sh orch-backend:0.1`. The script
prints the pane before and after sending a harmless prompt. It does not call RCP
or use a configured supervisor credential.

# Harness turn-end hook

The optional `scripts/hooks/rcp-turn-end.sh` reports completed agent turns to
`POST /api/commands`. Configure `rcp_url`, `token_file`, `product_id`, and
`harness_kind` (`codex` or `claude_code`) in JSON. Codex accepts a config path
before its appended JSON payload:

```sh
codex -c 'notify=["/path/rcp-turn-end.sh", "--config", "/path/turn-end.json"]'
```

Without `--config`, it reads `${RCP_HOOK_CONFIG:-$HOME/.config/release-control/turn-end.json}`.
The `RCP_URL`, `RCP_TOKEN_FILE`, `RCP_PRODUCT_ID`, and `RCP_HARNESS_KIND`
environment variables override config values. The token file should have mode
`600`. Codex's `thread-id` is read from the notify JSON argument; Claude Code's
`session_id` is read from Stop-hook JSON on stdin. If `$TMUX` is set, it also
reports the current tmux session name. Failures are logged to `$RCP_HOOK_LOG`,
defaulting to `~/Library/Logs/rcp-turn-end.log`, and do not interrupt the agent.

Codex config example:

```toml
notify = ["/path/rcp-turn-end.sh", "--config", "/path/turn-end.json"]
```

For Claude Code, add a Stop hook to `.claude/settings.json`:

```json
{
  "hooks": {
    "Stop": [{
      "hooks": [{ "type": "command", "command": "/path/to/rcp-turn-end.sh" }]
    }]
  }
}
```

Codex notify reports are ignored unless their `type` is `agent-turn-complete`.


Execution completion means each Integration reaches its `desired_state` and then
`release_execution(outcome=completed)` is recorded by the orchestrator. After
idle expiry, the orchestrator checks its workers and handles any lease renewal
or takeover before dispatching more work.
Every fenced progress write and transition must include `execution_fence`.
An orchestrator turn-end does not end a member execution with its own different
harness; that executor can resume `exited_incomplete` with its valid fence.

### Features without an executor

The supervisor backfills once at startup with `raise_unstaffed_feature_events`
for every configured Product. The event is emitted when an active feature has
unfinished integrations and none has a live execution; one unresolved event per
feature is delivered to the owning execution group's orchestrator, the latest
Product group with a harness, or a registered user orchestrator. A new claim,
open owner question, feature closure, or completion of all integrations resolves
the event with `feature staffed or closed` evidence.

## Subscription quota routing

The optional absolute executable path `quota_fallback_path` enables host-local
Claude Code ↔ Codex routing. For example, after installing the reviewed
`scripts/rcp-quota-fallback.py` helper on the Mac mini:

```json
{
  "quota_fallback_path": "/Users/me/bin/rcp-quota-fallback"
}
```

Keep the other supervisor settings. This is an external host adapter, not a
server-side model provider or a change to release authorization. The official
`openai/codex-plugin-cc` plugin supplies Claude-side delegation and transcript
transfer. The supervisor's own executable hook resolves the available provider
without requiring a new model turn from the exhausted provider.

The supervisor calls the helper for both Claude Code and Codex tmux wakes with
one JSON object on stdin:

```json
{
  "kind": "codex",
  "session_ref": "current-session",
  "tmux_target": "orch:0.0",
  "pane_id": "%1",
  "group_id": "group-id",
  "quota_blocked": false,
  "allowed_kinds": ["claude_code", "codex"],
  "route_only": false
}
```

The request contains no credential, event body or wake prompt. The helper must
use host-owned configuration, validate the source process/pane and provider
availability, and enforce `allowed_kinds` before quiescing a writer. It must
refuse a transition while the source has active tool/executor descendants.
Preserve the original transcript and session; never kill active work to obtain
another provider. A durable local lock, canonical pane identity and saved routes
prevent duplicate writers and survive supervisor restarts.

The helper resolves one final selected harness:

```json
{
  "kind": "claude_code",
  "session_ref": "replacement-session",
  "tmux_target": "claude-return:0.0"
}
```

Either `claude_code` or `codex` is accepted when allowed by configuration. The
target must be an existing exact named `session:window.pane` with a valid session
reference. An identical healthy source identity/pane means unchanged; a blocked
source or conflicting identity in that same pane is rejected. An empty `{}`
also means unchanged and is accepted only for a healthy source. The adapter binds
the selected pane and applies ordinary idle/paste/acceptance checks without
calling the helper recursively.

The helper prints exactly one JSON object on stdout, limited to 16 KiB. The
call shares the wake timeout, with at most 250 ms to close inherited output pipes
after cancellation or process exit. Nonzero exits, malformed responses,
unavailable provider quota and invalid targets fail without claiming delivery.
Recent explicit subscription-limit UI blocks submission before sending and during
acceptance verification, including when the routing hook is disabled.

For MCP reconnects the helper receives `route_only: true`: it must only resolve
an existing route and perform no quota-driven transition. The adapter sends
`/mcp reconnect` only when the selected kind is Claude Code; it never types that
command into Codex. A pending reconnect can retry after the active provider
returns to Claude.

### Automatic return without a wake event

When the hook is configured and Claude Code is allowed, the supervisor attempts
provider maintenance before polling Products, at most once per minute. It invokes
the same executable with `--maintain`, with stdin:

```json
{"allowed_kinds":["claude_code","codex"]}
```

The helper returns one bounded JSON object, such as `{"maintained":0}`. This
path does not create an execution event, claim/ACK a delivery or fabricate progress.
The helper considers only its saved orchestrator routes, persists its own cooldown,
and checks availability and safe idle state before a return. Active Codex work
continues until a safe checkpoint. A return must use current RCP context or a
verified fresh checkpoint, never resume an old Claude writer that could repeat
stale work. The helper must freeze the selected source before starting its
replacement and must retain recovery evidence on any partial failure.

Maintenance failures are throttled for a minute and logged without provider
output. The hook still receives subsequent normal wakes, so saved routing and
availability checks remain effective between maintenance attempts. Provider
routing never spends API credits as a substitute for subscription availability.

### Targeted task change batches

`batch_window` defaults to `30s` (allowed `0s`–`10m`). The clock starts at
first observation and is not reset by each poll. The supervisor collects all
due event pages before dispatching; each owner/target batch contains at most
20 event changes, with at most 20 unique task lines (reasons for the same task
share one line). Owner-blocked reminders remain separate. Overflow remains due for a later cycle. Only server-validated
claims are sent. Task prompts name Integration, fence, condition generation and
the specific reconciliation/report action; a stopped turn is never automatic
completion. Existing turn-end hooks supply Stop evidence through RCP. No agent
transcripts or session stores are inspected.

The private `state_file` stores hashed semantic identities, minimal task refs,
first-seen timestamps and `pending`, `sending`, `delivered` or `unknown` delivery
status. Unchanged delivered conditions do not wake again after cooldown or
restart. A new execution fence, condition generation or group progress clock
rearms delivery. Owner escalation retains its separate periodic policy.
Background activity, permission prompts and provider limits defer delivery.
A persisted send intent, crash or uncertain post-send observation suppresses
blind terminal replay and requires operator reconciliation; `unknown` is not a
successful delivery. The supervisor logs uncertain delivery with group and item
count. Inspect its state file and the current RCP events before manually
recovering; do not clear the file to retry every task. A delivery ACK never
completes an Integration or resolves its underlying condition.

The delta journal retains at most 4,096 semantic identities. At capacity, new
identities remain unclaimed in RCP and a warning reports deferred delivery;
existing pending entries can still proceed. Delivered and unknown identities are
never evicted automatically: absence from a due page is not proof that a task
condition was resolved. Operator reconciliation/archival of this local journal is
required at capacity. This deliberate backpressure preserves deduplication over
silently replaying old work; it does not mark deferred work complete.
