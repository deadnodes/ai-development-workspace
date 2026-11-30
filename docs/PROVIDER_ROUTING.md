# Mac mini subscription routing

The RCP supervisor wakes orchestrators only. `quota_fallback_path` enables a
trusted, local helper. The helper uses the official `openai/codex-plugin-cc`
plugin's transcript importer and account API. It never reads bearer tokens,
consumes rate-limit reset credits, changes approval policy or enables paid usage.

Installed on mini:

- `~/bin/rcp-quota-fallback`, `~/bin/rcp-quota-probe.mjs`
- `~/bin/rcp-start-worker`
- private config `~/.config/release-control/quota-fallback.json`
- private journal `~/.config/release-control/quota-routes.json`
- supervisor config `quota_fallback_path: /Users/vtikhonov/bin/rcp-quota-fallback`
- official plugin `codex@openai-codex`, version 1.0.6

The helper freezes the exact Claude foreground process group only after its
identity, idle status and MCP-only child tree have been checked. The full tree is
checked again after STOP. Unknown commands, delegated jobs and source identity
changes defer the handoff. The original Claude transcript and tmux pane remain.
Codex resumes the imported thread in a distinct pane. Every later wake checks
the original freeze and the replacement Codex PID, start time, thread and quota.

`~/bin/rcp-quota-fallback --status` reports ordinary subscription availability.
`--routes` reports only source/replacement targets and thread IDs.
`--select-provider` selects the provider for a NEW worker. The old installed
`start-worker.sh` delegates to `~/bin/rcp-start-worker`; its original is backed up
under `~/work/github/outputs/provider-fallback/backups/`.

Existing workers remain the orchestrator's responsibility. At a quota-blocked
idle checkpoint it may run:

```sh
~/bin/rcp-quota-fallback --switch-worker w-NAME:0.0
```

This performs the same safe transcript handoff and returns the replacement tmux
target. The orchestrator then wakes that target using its existing RCP context
and fence; it monitors the replacement from `--routes`. The supervisor does not
wake workers. The supplemental Product skill `mac-provider-routing` stores this
launcher and policy in RCP; Product role assignments are unchanged.

The choice is sticky. If Codex is unavailable, wake delivery fails and is retried
by the normal supervisor policy; a quota error never counts as an accepted turn.
Automatic Codex-to-Claude return is not implemented. A source Claude session
must NEVER be continued while its Codex replacement can work.

## Recovery

The journal is fail-closed. A crash during `prepared` is retried after exact
source identity validation. An interrupted transcript import is retried using
the official importer. A crash between creating a tmux replacement and saving
its identity requires operator inspection; an existing unknown session is never
adopted. Deleted/replaced panes, changed PIDs and unexpected children also require
inspection. Do not delete journal entries or send CONT merely to clear an error.

To return to Claude, first checkpoint the replacement in RCP, stop all of its
delegated commands and exit that Codex TUI. Verify that the replacement cannot
write, the saved source PID/start time still match, the source tree remains
stopped, and Claude's reset time has passed. Only then may the operator continue
that exact source group and remove its route under the helper's file lock.
Clear any buffered prompt before using the original pane. Keep the journal
backup and record the recovery in RCP. There is deliberately no blind rollback
command that can create a second writer.

Validation:

```sh
go test -race ./internal/supervisor ./cmd/supervisor
go vet ./internal/supervisor ./cmd/supervisor
python3 -m unittest discover -s scripts -p test_rcp_quota_fallback.py
node --check scripts/rcp-quota-probe.mjs
sh -n scripts/rcp-start-worker.sh
```
