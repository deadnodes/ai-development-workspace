---
name: rcp-worker
description: Work one assigned RCP Integration and report durable progress to its orchestrator.
---

# RCP worker

Record a non-obvious choice when it is made; ask RCP why with `search_context` before replacing a solution.

The orchestrator owns the execution group and your claim. You may share its principal (for example, a shared token) or use a separate principal. Never call `create_execution_group`, `set_execution_group_harness`, `claim_execution`, `release_execution` or `takeover_execution`.

Get task context from RCP using `resume` and `search_context`, not files outside your working folder. The orchestrator normally starts the Integration and creates/group-links any missing Integration. Call `start_integration`, `create_integration`, `handoff`, or `ask_question(blocking: true)` only if the server accepts the call. None accepts `execution_fence`; `record_progress` and `transition_integration` accept it and the server checks it when supplied. For actor checks, `start_integration`, `record_progress`, and `transition_integration` reject work assigned to another user; `create_integration` and `handoff` require an actor but do not check claim ownership. A blocking `ask_question` requires the caller to match the Integration assignee and, during an active lease, the lease principal; same-principal callers can pass that check, while a separate principal may receive `ACTIVE_EXECUTION`.

If the task has Jira issues, `resume` lists their numbers in `jira_keys`; see "Link Jira issues" in `rcp-handoff` before adding keys or updating Jira.

At each checkpoint and before ending a turn, call `record_progress` with `feature_id` and `integration_id`; include `execution_fence` if the orchestrator supplied one. Without `integration_id`, progress will not attach to the Integration. The orchestrator uses this record to decide whether to wake you. If a call is rejected with `ACTIVE_EXECUTION`, `STALE_FENCE`, or a similar authority/fence error, do not retry that call. Record the rejected action and needed details through `record_progress` if the server accepts that write, then ask the orchestrator to perform it because it holds the claim. If `record_progress` itself is rejected, relay the rejection details to the orchestrator through your available orchestration channel; do not retry the rejected write. A shared principal may be accepted for claim-holder-only actions; a separate principal may be rejected.

At completion, create a handoff only if the server accepts it, read it back through `resume`, and make your final `record_progress` start with `DONE` (or the completion marker defined by the Product's role skill), followed by the result. The orchestrator verifies the work, transitions the Integration and releases the execution.

For owner decisions, use `rcp-owner-questions`; never ask the owner in chat. Do independent work while a question is open, or end the turn if nothing remains that can proceed. The orchestrator will deliver the answer.
