# Mac mini subscription routing

The supervisor wakes orchestrators. Its opt-in `quota_fallback_path` resolves
Claude and Codex registrations to the current exact provider pane. A private
journal retains process, session and pane identities across retries and cycles.

## Availability and automatic return

Claude quota exhaustion transfers an idle, MCP-only Claude process group into
Codex through the official `openai/codex-plugin-cc` transcript importer. The
original Claude stays frozen. Codex uses ordinary subscription windows; the router
never enables reset credits, paid credit settings or API-key fallback.

New Claude sessions run under a persistent job-control parent with a separate
agent PGID. The parent stays alive when the agent freezes, so tmux cannot silently
resume it. Existing direct-pane legacy Claudes cannot safely use that freeze;
their forward transfer remains fail-closed rather than starting a parallel writer.

Claude recovery uses a small actual request with the configured model and existing
`claude.ai` subscription authentication: no tools/MCP, one turn, fixed response.
`--restricted` preserves subscription login; `--bare` skips OAuth/keychain and
cannot probe a subscription. Failure never means ready. A reported reset time
only schedules a fresh probe. Success expires after120seconds; failed checks
retry at most every5minutes or shortly after an explicitly reported reset.
API-key accounts are rejected. Probes consume a small amount of subscription use.

The native supervisor checks orchestrator return once/minute even without events.
It never wakes or switches workers directly. The orchestrator invokes
`~/bin/rcp-quota-fallback --maintain-workers` on wakes for worker return. Each tick
attempts one route including failures, with a persisted round-robin cursor.
Minimum Codex dwell is5minutes to prevent rapid provider flapping.

The helper certifies the live Codex managed server over its private Unix
WebSocket: runtime idle, completed last turn, no background terminals or loaded
descendant agents. The UI must also be stable. The router lock serializes managed
input; the completed idle turn is rechecked, then only the exact TUI is gracefully
closed. tmux auto-resumes stopped direct pane children, so SIGSTOP is not used as
a Codex barrier. The shared backend and unrelated
threads receive no signals. remain-on-exit preserves the saved pane address.

After the TUI exits, the helper rechecks that exact thread and completed turn,
then archives only that idle thread through the native server lifecycle API.
History is preserved. An archive acknowledgement alone is insufficient: actual
unloading is verified separately, including on retries after a crash.

Claude starts only after the same completed Codex turn is actually `notLoaded`
and absent from the backend's loaded-thread list. A fresh Claude receives a bounded
historical checkpoint plus the authoritative RCP group or worker brief, registers
its new harness and reads current state/fences. Old Claude is not continued with
stale queued input. Later limits create linked cycles; stale registrations still
resolve through saved identities to the current route.

## Installation

Use an isolated dependency environment, not system Python packages:

```sh
uv venv ~/.local/share/release-control/provider-router-venv
uv pip install --python ~/.local/share/release-control/provider-router-venv/bin/python \
  -r scripts/requirements-provider-router.txt
```

Install scripts/rcp-quota-fallback.sh as `~/bin/rcp-quota-fallback`; install its
Python implementation as `~/bin/rcp-quota-fallback.py`. Place rcp_codex_runtime.py,
rcp-claude-quota-probe.py and rcp-quota-probe.mjs alongside it. Install
rcp-start-worker.sh as `~/bin/rcp-start-worker`. Executables are mode700;
config, journal and checkpoints are private. Preserve the old launcher backup.

Install rcp-agent-parent.sh as `~/bin/rcp-agent-parent` and set claude_parent_path
to it. The helper locates the actual Claude child by exact UUID/pane/PID metadata,
not by assuming the pane parent is the model process.

Private config `~/.config/release-control/quota-fallback.json` includes workspace,
tmux/Claude/Codex/Node paths, plugin_root, probe_path, python_path,
claude_probe_path, claude_model and state_file. Supervisor retains the absolute
quota_fallback_path and a180second wake_timeout for graceful unloading. RCP's
supplemental `mac-provider-routing` skill delivers the launcher/operating rules;
Product role assignments remain unchanged.

## Operation and recovery

```sh
~/bin/rcp-quota-fallback --status          # Codex windows
~/bin/rcp-quota-fallback --claude-status   # cached/fresh Claude probe
~/bin/rcp-quota-fallback --routes          # original and returned identities
~/bin/rcp-quota-fallback --select-provider # new independent worker preference
```

Forward Claude-to-Codex creation saves `replacement_prepared`, the imported
thread UUID and the deterministic replacement session name before tmux starts.
A lost creation acknowledgement is recovered by ordinary wakes or periodic
maintenance: require exactly one pane in that predeclared session, then verify
its actual executable, exact thread argument, PID and UTC process birth before
saving `started`. Existing legacy `imported` records use the same verification.
Adoption needs no new quota probe; creating a missing replacement still does.
Unknown/wrong identities fail closed, without respawn, overwrite or source CONT.
Both recovery entry points enforce the allowed provider list.

New Codex workers persist a unique thread UUID BEFORE any process/model starts.
The temporary creator materializes that UUID with one fixed host registration
history item and a persisted read before closing. This starts no model/tool turn;
otherwise an empty thread can disappear before another client resumes it.
Registration is saved before bootstrap is durably queued. Interrupted launches
reconcile that same identity without a second writer. Existing blocked workers
transfer through `--switch-worker w-NAME:0.0`; the returned replacement is woken
by the orchestrator.

Worker bootstrap is an outbox with an immutable prompt, SHA256 and client message
UUID. Connection/setup failures leave `prepared` retryable. Immediately before
the native queue write the helper saves `inflight`; a matching pending queue
item or persisted user-message receipt confirms `queued`/`delivered`. A lost
acknowledgement is reconciled through those receipts, including on
`--reconcile-worker`. The old attempted flag is never treated as delivery proof.
The native API does not deduplicate enqueue calls. If a write may have happened
and neither receipt is yet visible, the helper keeps an explicit `unknown`
pending state and fails the launch/reconciliation visibly. It keeps checking
for a receipt on retry, without blindly submitting the brief twice. Do not clear
that state or issue a second manual bootstrap while delivery is unresolved.

Return stages persist before process changes. Interrupted successor transfers
retry their saved source identity. Return retries certify the same completed
turn/backend; recreated pane/PID/session identities are rejected. If Claude loses
availability after Codex unloads and no Claude return pane exists, the same Codex
thread is explicitly unarchived after the same checkpoint/backend checks, then
restored into its verified dead pane. This avoids the CLI's interactive archived
conversation prompt. No force flag is used: tmux
atomically refuses a live replacement. Rollback is journaled and retryable.
An existing/unknown Claude pane forbids rollback. Uncertainty fails closed.
After a create-before-save crash, the helper first adopts the predeclared exact
Claude UUID/pane/process, even if a new subscription probe would fail. Readiness
only gates creating a new Claude; a wrong or incomplete existing identity defers
without rolling back Codex or starting another Claude.

Never manually CONT archived Claude or revive old Codex alongside its replacement.
Preserve `~/.config/release-control/quota-routes.json`. Backups live under
`~/work/github/outputs/provider-fallback/backups/`. Integrate the task branch before
an upstream supervisor replacement drops this config/protocol support. No RCP
server or production deployment is involved.

Validation:

```sh
go test -race ./internal/supervisor ./cmd/supervisor
go vet ./...
~/.local/share/release-control/provider-router-venv/bin/python \
  -m unittest discover -s scripts -p 'test_rcp_*.py'
node --check scripts/rcp-quota-probe.mjs
sh -n scripts/rcp-start-worker.sh
```
