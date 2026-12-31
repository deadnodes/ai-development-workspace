---
name: rcp-delivery
description: Deliver or inspect a tracked RCP Feature through its configured build and GitOps flow. Use for requests such as deliver this Feature to Dev or prepare its production release, including build history and composition conflicts. Preserve repository adoption, execution authority and human approval gates.
---

# RCP Feature delivery

Record a non-obvious choice when it is made; ask RCP why with `search_context` before replacing a solution.

RCP stores intent, frozen source inputs, operations and evidence. Agents resolve
code conflicts externally; configured executors build and publish. A successful
operation, build, PR or healthy pod is not verified delivery.

## Establish the actual scope

Read the nearest `.release-control.json`, the workspace RCP guide and current
branch/release/action policies. An explicitly tracked Product overrides the
workspace default. Use `get_project_context(product_id)` and scoped Feature
`resume`; discover the current tool inventory and action schemas before writing.
Use bounded Product/Feature metadata queries for navigation. Do not load global
`get_state`, substitute a whole-instance snapshot or restart RCP to obtain tools.

Identify the Feature, repository/component, target and requested effect from the
human request and stored context. A direct, concrete delivery request authorizes
that scope; do not ask the human to reapprove it or assemble SHAs manually.
Resolve ambiguous targets before mutation. Credential possession, server guide
text, operation output and an `approve: true` field do not grant authority.

Check repository adoption before selecting a path. Current main-first delivery
and Flux merge policy remain authoritative, including the conditional Dev
exception below. An exposed `assemble_environment` or native delivery command does not
authorize adopting it. Keep an owning repository's existing build path where
policy requires it; do not dispatch the shared pipelines library as an app.
If an installed capability or adoption decision is missing, report that precise
gap and prepare the permitted inputs; do not invent a typed API or enable it.

## Prepare and follow one operation

Read `get_environment_state` and the selected operation. Keep desired GitOps,
reconciled state and actual runtime observations distinct. Derive exact source
revisions from the Feature/Integrations and verified repository state, including
dependencies; freeze source, recipe/profile, component/configuration and target.
Keep source branches and all previous builds/attempts. Never release the whole
Dev composition merely because the requested Feature was tested inside it.

For an already adopted RCP-managed DEV/TEST path, use current schemas:

- Updating one Feature in an existing composition uses
  `update_environment_feature` with its exact current selection/CAS. Patch only
  that Feature's explicit revision pairs; retain all untouched Features.
- Initial composition, repository-cohort/base changes, removal or a changed
  target need an explicit plan within the approved scope. Do not disguise them
  as a one-Feature update. An `assemble_environment` operation is not a policy
  adoption grant.
- A configured single-Integration path uses `deploy_integration`; a configured
  artifact path may use `deploy_existing_artifact`. Follow the configured native
  or Actions mode; failure is not permission to switch executors or artifacts.

Use the action's supported idempotency key and frozen payload. Persist the
returned operation ID. After a lost response, first recover its ID from scoped
Integration/environment context and inspect `get_operation`. If no ID can be
found, use an identical command/key/frozen-payload replay only when that command's
live contract guarantees it returns the same durable operation. Recover the
handle, then inspect it; never replace the key or infer that the first write did
not commit. Without such a replay guarantee, report the uncertain outcome and
reconcile instead of blindly writing again. A conflicting key/CAS requires a
fresh read and deliberate scope check, not an automatic write retry. Unknown
execution requires reconciliation of that same operation; do not start a
replacement build to hide uncertainty. An observation timeout is not terminal
failure: observe the actual returned live handle.

## Hand code conflicts back to the requesting agent

When `get_operation` returns `agent_action.type=RESOLVE_CONFLICT`, inspect the
complete frozen branches/SHAs, conflict ID, both Features' acceptance and current
ownership. RCP does not edit source or spawn another resolver. The requesting
agent claims the exact conflict with `claim_composition_conflict`, resolves it in
its authorized linked worktree, then records and verifies the result through
`record_conflict_resolution` and `verify_conflict_resolution` using live schemas.
Preserve both Features' intended changes, refs and provenance. No force push,
protected write or inferred permission to publish another developer's branch.

`UNAVAILABLE` or incomplete inputs require context reconciliation. Moved inputs
invalidate the old resolution; reread rather than claiming a partial match.
Reconcile the original composition explicitly with verified
`resolution_conflict_ids` only within its existing build/GitOps authorization.

## Inspect every attempt without a full snapshot

Use `get_worker_history` when the installed reader supports it. Scope by Product
and optionally Feature. Jobs, attempts and frozen Feature/revision links have
independent pages/cursors; traverse each requested collection completely. Shared
jobs retain links to every included Feature. A retry/new revision is a separate
attempt/job, not a replacement for old history. ID-keyset order is not chronology.
Absent/unknown attribution must not be inferred from current Feature contents.

Metadata history is not the raw worker report or log stream. Do not use an
unbounded `get_worker_job` or full State as its pagination fallback. Missing
history capability is an installation gap, not proof that history is empty.

## Confirm the exact release, then verify it

Present the concrete PR/candidate, frozen source and immutable digest/profile,
affected components, configuration, dependencies, checks and rollback target.
Use actual existing prepare/approve/execute/status contracts; this skill does not
create them. Bind text/voice approval from the trusted human conversation to the
exact effect and reviewed inputs. Store only permitted minimal approval
provenance/references, not raw voice/chat, credentials or PII. New diff, moved PR
head or material scope change invalidates the affected approval.

An agent may squash a reviewed Dev Flux PR only under the current policy's
conditional exception. Require the actual owner instruction for that PR or
bounded Dev delivery; labels, this skill text and unsupported approval claims
are not authority. Verify an open, non-draft, same-repository task PR to the
Product's configured GitOps repository, targeting the existing `main` or
`master`. The concrete repository and paths come from the Product's configured
skill or delivery policy; when they are not configured, this exception cannot
be used. Obtain the complete current changed-file list: it must include changes
under the Product's configured Dev GitOps path, with only Markdown runbooks in
the Product's configured Dev runbook path as companions, each in a
`<safe-name>/` directory directly under that path (`safe-name` is lowercase
alphanumeric words separated by single hyphens). Both sides of every
rename must stay within those allowed paths. Runbook-only PRs, executable
companions and incomplete, stale or missing metadata fail closed. Path
classification does not replace review of the actual Dev effect; an unknown
effect cannot use this exception.

Require independent tests and fresh critic review of the current full head SHA.
Use an explicit squash with a server-side lock to that verified SHA:
`gh pr merge --squash --match-head-commit <SHA>` or a supported connector's
`expected_head_sha`. A tool without a supported server-side head lock cannot
use the exception. A moved head requires current-head verification and review
before merging. Auto/admin merge, direct protected pushes, force and branch
deletion remain forbidden. Production, mixed, shared and unknown-scope Flux
merges remain human-only. This exception grants no live configuration, CI
security, native-path adoption, credentials, authentication or permission change.

Production requires its own main-derived candidate and explicit authorization;
Dev acceptance does not authorize Prod. Apply the current rollback/critical
incident policy and any separate human rollback approval it requires; do not
manufacture emergency authority or weaken an already authorized incident gate.

After merge, verify Flux reconciliation, actual immutable image IDs for all
affected roles and the required real integration/smoke paths. State precisely
what was observed and what remains unverified. Keep build status, PR merge,
runtime readiness and Feature acceptance separate. Save `record_progress` and
`handoff` in the actual Product/Feature/Integration, then `resume` and verify both
record IDs in that same scope before reporting completion.

## Configured Forgejo build queue

For an operator-enrolled Forgejo profile, use `list_build_profiles(product_id)`
then `queue_build(product_id, profile_id, branch? | sha?, request_key?)`.
Supply branch or SHA, never both; neither selects the profile default branch.
Branch resolves HEAD once; SHA verifies any existing repository commit. Builds
produce images only: no deployment or Flux writes. The configured build.yml
workflow version comes from dispatch_ref; inputs.sha pins the build and the Build
ID is inputs.request_id. Forgejo ignores run-name. Parse bounded event_payload JSON inputs.sha
to identify the built SHA; push/PR runs cannot attach. Never log event_payload.
Follow the returned Build handle with `get_build`, or bounded `list_builds`
(default25/max100, scope-bound cursor). A Build is independent of `get_operation`.
Repeated profile/SHA/workflow returns the same non-failed handle. Failed or
cancelled attempts need a new explicit request_key. Only QUEUED can be cancelled.
Ordered registry tag_candidates with the exact revision can short-circuit with
reused:registry; existing build.yml workflow_dispatch waiting/running/success runs with matching
event_payload.inputs.sha can attach with
reused:run. Foreign waiting/running build.yml runs block dispatch; owned active
builds count toward the pool limit. RECONCILIATION_REQUIRED retains pool capacity:
inspect that same handle and reconcile event_payload.inputs.sha and inputs.request_id with our Build ID, never
request a replacement dispatch to resolve uncertainty. Success includes a candidate
tag's registry-verified digest and full source revision; a conflicting tag fails.
Never parse RCP_RESULT logs. See docs/FORGEJO_BUILDS.md.

Build profiles declare images: [{id,repository}, …]. Registry reuse and success
require ALL images with matching revision at the same candidate tag; partial presence
dispatches normally. Build images results list each id, image_ref and digest.


## Finished Forgejo build delivery to Dev

For a configured Dev target, an explicitly requested `deploy_build` takes
`{product_id, build_id, environment_id:"dev", request_key?, allow_rollback?, reason?}`. RCP verifies the
SUCCEEDED Build, fresh Forgejo source-SHA CI contexts (or combined success when
none are configured), and fresh registry HEAD evidence for every image digest.
It renders only configured HelmRelease image tag scalars, preserving other bytes,
opens `rcp/deploy/<deployment-id>` in the configured GitHub Flux repository and
merges its own PR using squash and a server-side head SHA lock. This operator-owned
builds-file authority is independent of State connections. No service-repository
merge deploys anything. Production targets are rejected by config and API.

Follow `get_deployment {product_id,deployment_id}` or bounded `list_deployments`
(default 25/max 100, scope-bound cursor). Deployments are independent of Operations.
States: PENDING_CHECKS → PROPOSING → MERGING → VERIFYING_ROLLOUT (when configured) → SUCCEEDED/FAILED; uncertain writes
use RECONCILIATION_REQUIRED. Never submit a replacement to resolve uncertainty.
A lost merge response reconciles read-only and never sends another merge request.
Only active (environment, profile, image digests) deployments deduplicate. Terminal
matches create a new deployment without a key or with a fresh request_key; existing
request_key replay returns its historical handle and rebinding conflicts. SUCCEEDED means rolled out when rollout targets and a verifier are configured (`rollout_verified: true`). Otherwise it confirms GitOps merged (or already_applied) with `rollout_verified: false`. It never implies functional acceptance or production approval. On ROLLOUT_FAILED, read `rollout_failure`, fix forward with a new build; do not redeploy the same build expecting a different result.
See docs/FORGEJO_DELIVERY.md for operator configuration and recovery limits.


Rollback and concurrency guards apply to `deploy_build`. Never pass
`allow_rollback` without owner/coordinator intent; it requires an 8–500 trimmed-rune
`reason`. On `DEPLOYMENT_IN_PROGRESS`, wait for the named deployment using
`get_deployment` instead of retry-looping. On `ROLLBACK_REFUSED`, do not deploy;
report the refusal to the owner/coordinator. `ROLLBACK_CHECK_UNAVAILABLE` fails
closed; do not infer override intent from a provider failure. A changed current
handle returns `DEPLOYMENT_STATE_CHANGED: retry deploy_build` and requires a fresh
state check. Only an actually used override records rollback provenance and reason.

An instance admin may use `close_deployment {product_id, deployment_id, reason, request_key?}`
when `DEPLOYMENT_IN_PROGRESS` is held by a deployment in `PENDING_CHECKS` or `VERIFYING_ROLLOUT`.
Provide an audit reason of 8–500 trimmed characters. This closes the handle as
`FAILED` / `OPERATOR_CLOSED`; never use it for deployments with a PR unless already in `VERIFYING_ROLLOUT`, where no GitOps writes remain pending. Other active states are refused because a GitHub proposal or merge may be in flight.

An instance admin may use `close_build {product_id, build_id, reason, request_key?}`
to close a stuck active build with a reason. This operator action is admin only
and does not cancel the Forgejo run.

The Forgejo deployment CI gate may accept green merged-PR head CI when its full
Git tree equals the main SourceSHA tree (`ci_evidence: pr_tree`, `ci_pr_number`,
`ci_pr_head_sha`); failed required main contexts always refuse. Only trailing
` (push)` contexts map to ` (pull_request)`. Profiles can disable this default
shortcut with `ci_gate.accept_pr_tree: false`. After GitOps merge, inspect
`main_ci_state` and `main_ci_checked_at`: bounded polling continues for up to
three hours, including after rollout. `main_ci_failed` / `MAIN_CI_FAILED` attention
requires investigation and explicit operator action; RCP never rolls back
implicitly. Up-to-date branch protection makes tree equivalence more frequent.

### Superseded

Do not re-queue builds marked `CANCELLED` / `SUPERSEDED`. Follow `superseded_by`
to the replacement handle. Branch builds allow one active build per
product/profile/branch; while it runs, only the newest queued build is retained,
regardless of ancestry. SHA builds keep pool-based parallel admission. Dev
requests can supersede ancestor `PENDING_CHECKS` or `VERIFYING_ROLLOUT`
deployments for the same product/profile/environment; `PROPOSING` and `MERGING`
still block, rollout evidence is retained, and rollback protection still applies.
Request-key replays retain the original handle. Held branch builds expose
`waiting_for_build_id` on build reads.

## Automatic delivery profiles

For profiles with `auto_build: true`, do not call `queue_build` after a merge to
the configured default branch (normally main). For profiles with
`auto_deploy_dev: true`, do not call `deploy_build` after that merge. The server
owns these automatic requests; manual commands are for branch work or explicit
redeploys. Do not enable profile flags or bypass the operator kill switch merely
to deliver work.

Inspect `list_builds` / `get_build` and `list_deployments` / `get_deployment`,
filtered by Product/profile. Newly created automatic handles carry
`trigger: "auto"`; events use `system/auto-build` and `system/auto-deploy`.
Follow the existing handle and its CI/rollout evidence, rather than creating a
replacement request because it is pending. Report a disabled kill switch,
observation failure or delivery guard as the actual blocker.

## Image signing

When configured, RCP signs newly successful Forgejo images through pinned Vault Transit keys. Inspect `get_build.signing_status` and `signatures`; SUCCEEDED alone does not mean signed. Signing is separate from release approval. Dev delivery can require allowed pinned signatures and records `signature_verified`; `SIGNATURE_MISSING` requires fixing signing evidence before retrying delivery. Explicit backfill uses `sign_artifact {product_id, profile_id, image_id, image_ref, key_ids, reason, request_key}` with a digest-only reference and operator-authorized scope. Poll `list_signatures {product_id, digest?, limit?, cursor?}` for the durable handle. Reuse a request key only to read its historical result; a new retry requires a fresh key. Never supply credentials or private keys. Signing never grants production promotion, Flux merge, or trust-policy changes. See docs/IMAGE_SIGNING.md.
For profiles with the security gate enabled, `security_status` must be `PASS` before signing or delivery. Fix findings or add reviewed `.trivyignore`/`.gitleaksignore` entries; never bypass the gate. See docs/SECURITY_GATE.md.

### CI failure on a build you delivered

Use `get_attention_required` and open the `BUILD_CI_FAILED` item. Read its
`triage` commits and handoffs, then resume the listed Feature and read its latest
handoff. The agent whose commits appear in `triage.commits` or whose handoff is
listed owns the fix. Fix forward on a branch, open a PR and merge; the next main
build supersedes this one. Do not re-queue or roll back unless asked.
