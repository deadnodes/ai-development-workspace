# Controlled statuses

Statuses are a finite domain contract, not arbitrary labels or a configurable workflow engine. The application validates values and transitions for both humans and agents; HTTP, MCP and the UI share that domain layer.

Discover the complete current catalog and transition graph with `GET /api/statuses` or MCP `get_status_schema {}`. The response contains `catalog` and `transitions`. `/api/schema` and the MCP `execute` schema also constrain client-writable status values. The UI loads the domain catalog and only offers the current state and permitted next states. The page shows a status in plain words (`active` and `working` read “In progress”, `ready_for_execution` reads “Ready to start”); the stored value is unchanged and appears in the tooltip.

| Entity | Statuses |
| --- | --- |
| Feature | idea, ready_for_execution, planned, active, blocked, completed, archived |
| Integration | planned, working, implemented, verifying, ready, released |
| Question memory | open, answered, withdrawn |
| Deployment | PENDING_CHECKS, PROPOSING, MERGING, VERIFYING_ROLLOUT, SUCCEEDED, FAILED, RECONCILIATION_REQUIRED |

Build source CI is an independent observation (`ci_state`: pending, success,
failure, cancelled). A failure is `BUILD_CI_FAILED` attention on the newest
non-superseded build for a product/profile/branch; a later green poll recovers
it. Dev deployments observe CI by default and continue on pending/failure;
profiles can explicitly select `ci_gate.dev_mode: block` to retain the old gate.

A Feature’s completed state describes implementation scope; it does not imply production delivery. An Integration’s ready state means readiness checks passed; it does not mean released. `start_integration`, `transition_integration` and `complete_integration` retain their application guards. Clients cannot assign released through plan edits or generic transitions: successful release execution records it. The graph describes potential transitions, not permission to bypass dependencies, blockers or verification.

Check outcomes, findings, operations, deployment states and other server-owned states use the same catalog endpoint. Record their dedicated engineering actions and evidence instead of attempting direct status edits. Existing persisted data is validated by the domain; unknown values require an explicit audited repair rather than silent acceptance as a new lifecycle state.

## Command transition rules

Same-state requests are idempotent. Unknown spellings, capitalization and whitespace variants are rejected rather than normalized.

| Integration from | Permitted command targets |
| --- | --- |
| planned | working |
| working | planned, implemented, verifying, ready |
| implemented | planned, working, verifying, ready |
| verifying | planned, working, implemented, ready |
| ready | working, verifying |
| released | none; create a new hotfix Integration |

Every route into `ready` evaluates dependencies, blockers, findings and configured verification gates. Returning to earlier work does not erase recorded checks or handoffs. Editing ready work resets it to working. Adding or reopening work reopens a completed Feature to active.

Features can start as `idea`, `planned` or `active` (the default). An idea can be promoted to `ready_for_execution` or archived. A ready idea can return to `idea`, enter `active`, or be archived. A planned Feature can move to idea, ready for execution, active, blocked or archived. Active cannot move to ready for execution; it can move to blocked, completed or archived. Blocked can move to active, planned or archived; completed can reopen to active or be archived; archived can move to active or planned. Completion requires at least one Integration, all ready/released, with current readiness checks satisfied for ready work. A Feature created by `fill_features` and without Integrations may complete when at least one linked merge request is merged and none is open, provided `filled_from.marked` is false. A marked Feature must complete through Integrations. Features awaiting review do not appear in work queues and cannot become ready for execution.

Questions move from `open` to `answered` or `withdrawn` only through the dedicated commands. Both terminal states resolve an execution blocker. See [Questions and ideas](QUESTIONS_AND_IDEAS.md) for owner and agent authorization.

Persistence and backup restore validate current records and typed snapshots. Historical event payloads and opaque external provider responses retain their original vocabulary as provenance; they cannot extend the Control Plane's status catalog. `deployment_state` may be empty before the first worker step. Other required lifecycle fields cannot be empty.
