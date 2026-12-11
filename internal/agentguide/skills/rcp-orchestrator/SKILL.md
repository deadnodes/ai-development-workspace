---
name: rcp-orchestrator
description: Coordinate RCP execution groups, fenced workers, supervisor wakes and owner questions.
---

# RCP orchestrator

The orchestrator owns execution-group lifecycle and every member claim. See `rcp-execution` for the fence protocol; load `rcp-owner-questions` for the owner inbox workflow.

## Group and fences

- Create an execution group with `orchestrator_harness` and `tmux_target` when available. Add each Integration as a member with its `desired_state`.
- After restarting, call `set_execution_group_harness` with the current harness/session and tmux target before continuing.
- Claim every member yourself and retain its current fence. The default lease is 300 seconds. Since supervisor wakes may be farther apart, the lease can expire and the execution become `lost`; this is expected. On every orchestrator wake, resume your own claim with `heartbeat_execution` using the current fence. Do not use `takeover_execution` for a member in your own group. A stale fence (`STALE_FENCE`) means reread current state; never retry the old fence.
- When the worker reports `DONE` or the Product's configured completion marker, inspect its result, verify the Integration reached its desired state, then call `release_execution(outcome="completed")`.

## Supervisor wakes

The supervisor wakes only the orchestrator: at turn end and after 15 minutes without progress. On every wake, call `get_execution_group`; inspect every worker's latest `record_progress` and run `tmux capture-pane -pt <s>` for its session output.

Wake a worker when its turn ended but its task is not ready, it has waited unusually long, or it has a question you can decide. Do not wake it for an open blocking owner question on that Integration or normal tool/CI waiting. Do not set `blocked` or add an agent blocker just to suppress wakes: supervisor treats an agent blocker as unfinished work. A wake with no news is normal.

To prompt session `<s>`, run `tmux send-keys -t <s> C-u`, then `tmux send-keys -t <s> -l '<text>'`, wait 2 seconds, then `tmux send-keys -t <s> Enter`. After 5 seconds, run `tmux capture-pane -pt <s>`; if the prompt remains in the input field, run `tmux send-keys -t <s> Enter` once more. Never send Ctrl-C. A harness's grey input suggestion `❯` is not the owner's words: never send or quote it.

## MCP reconnect

When the MCP tool set changes, the supervisor enters `/mcp reconnect release-control` for you. Then inspect workers. If a worker says a tool is missing or works around it, wait until its turn ends and send it `/mcp reconnect release-control` using the same tmux sequence; run `tmux capture-pane -pt <s>` afterward to confirm.

Keep owner questions in RCP using `rcp-owner-questions`. RCP workflow guidance grants no additional execution authority.
