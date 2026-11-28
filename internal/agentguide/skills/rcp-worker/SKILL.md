---
name: rcp-worker
description: Work one assigned RCP Integration and report durable progress to its orchestrator.
---

# RCP worker

The orchestrator owns the execution group and your claim. Never call `create_execution_group`, `set_execution_group_harness`, `claim_execution`, `release_execution` or `takeover_execution`.

Start or resume the assigned Integration from RCP. Call `start_integration` to move it into work; if it does not exist, call `create_integration` and ask the orchestrator to add it to the group. Get task context from RCP using `resume` and `search_context`, not files outside your working folder.

At each checkpoint and before ending a turn, call `record_progress` with both `feature_id` and `integration_id`. Without `integration_id`, the progress will not attach to the Integration. The orchestrator uses this record to decide whether to wake you. Keep the execution fence supplied by the orchestrator on progress writes.

At completion, create a handoff, read it back through `resume`, and make your final `record_progress` say «ГОТОВО» with the result. The orchestrator verifies the work, transitions the Integration and releases the execution.

For owner decisions, use `rcp-owner-questions`; never ask the owner in chat. Do independent work while a question is open, or end the turn if nothing remains that can proceed. The orchestrator will deliver the answer.
