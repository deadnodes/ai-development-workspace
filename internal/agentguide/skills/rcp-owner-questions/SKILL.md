---
name: rcp-owner-questions
description: Ask the owner through RCP's durable question queue and resume from validated answers.
---

# RCP owner questions

Ask the owner only through RCP. The holder of the Integration claim (normally the orchestrator) should call `ask_question` with both `feature_id` and `integration_id`, and `blocking: true`. A worker may make the call only if the server accepts it; shared-principal workers may be accepted, while a separate principal can be rejected with `ACTIVE_EXECUTION`. If rejected, do not retry: send the complete question text and context through `record_progress` for the orchestrator to ask. If `record_progress` is also rejected, relay the question and rejection details to the orchestrator through your available orchestration channel. Write a self-contained question: what decision/action is needed, why, options with consequences, recommendation, and `context_refs` to RCP records.

For an owner action, use `kind: owner_action` with either a ready-to-run `script` or `url` plus `look_for`, and include `why`, `blocks` and `verify`. Record the question ID in `record_progress`.

After asking, continue independent work. If none can proceed, end your turn; do not wait in a loop or poll on a timer. The owner's answer wakes the orchestrator as `Owner answered questions: <ids>`. The orchestrator passes the ID to you; fetch the answer with `get_question` and continue. If the owner answered in chat, the orchestrator records the exact words with `answer_questions` and validation. Withdraw stale questions with `withdraw_question` and a reason.

Do not ask owner questions in chat. In chat, only report that N questions are queued. A chat answer does not authorize production work.
