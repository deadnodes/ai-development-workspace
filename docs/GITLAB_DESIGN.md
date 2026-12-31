# GitLab read-only adapter design

## Scope and current extension points

The adapter observes source context only. It does not dispatch Jenkins jobs, write GitOps, or manage Terraform/Argo CD. Future integration points are build evidence keyed by repository+SHA (Jenkins), desired-state commit/reconciliation evidence (Argo CD), and external-system/dependency records (Terraform); no new authority is implied here.

`internal/delivery/types.go:117-127` currently defines the required `delivery.Provider`: `TestConnection`, `DiscoverRepositories`, `Branches`, `Compare`, `Dispatch`, `FindRun`, `InspectArtifact`, `ReadGitOps`, `ApplyGitOps`. A GitLab implementation of this interface can serve the current application, but the read-only adapter must return a typed `ErrUnsupported` (never fake success) from `Dispatch`, `FindRun`, `InspectArtifact`, `ReadGitOps`, and `ApplyGitOps`. These interface methods exist partly for GitHub execution and are not Jenkins/Argo implementations.

Read ports already available: `RefProvider.EnsureRef` (`internal/delivery/branch.go:5-8`), `ReviewProvider.PullRequestReview` (`reviews.go:28-30`), `PullRequestObserver.ObservePullRequest` (`pull_requests.go:11-18`), `ScopedGitObserver.ObserveBranch` / `DiscoverBranchPullRequests` (`pull_requests.go:20-25`). The first two mutating-shaped ports must return unsupported: `EnsureRef` and source mutation ports `SourceProvider.ComposeSource` / `AdvanceMain` (`source.go:23-28`). `CheckRunProvider` (`checks.go:8-16`) is a publication API; do not implement it for read-only mode. Pipeline/commit check reading should use a separate read observer rather than overloading this write port.

`RepositoryInfo`, `BranchInfo`, `CommitInfo`, `CompareResult` (`types.go:20-45`) map naturally to GitLab project ID/path, branch heads, commit metadata and compare result. Existing UI/MCP Git refresh already persists branch, commit and comparison observations (`domain.GitObservation`, `internal/domain/external.go:70-81`); `get_git_state` exposes saved observations, with staleness caveat (`internal/agentguide/tools.go:78`).

## Merge requests and checks

For MR list/branch discovery implement `ScopedGitObserver`; for exact MR reads implement `PullRequestObserver`. Extend `delivery.PullRequestObservation` only if needed for `author`, `merged_by`, approval summary and stable provider update time; it currently has number, URL/title/state, head/base refs+SHA, merge SHA and timestamps (`pull_requests.go:15-18`). GitLab MR state, approvals, author, merged_by and merge SHA should be visible through the same saved Git observation / feature graph. Do not infer approval from an empty review/comment list. The stored merge SHA of a merged MR is the first non-empty of `merge_commit_sha`, `squash_commit_sha` and `sha`, so squash and fast-forward merges keep it.

`ReviewProvider` returns a GitHub-shaped review with comments (`reviews.go:8-30`); `SyncReview` imports selected P1/P2 GitHub bot comments as findings (`internal/application/reviews.go:30-100`). GitLab should not masquerade as that bot. Either implement its review semantics explicitly in a provider-neutral review snapshot before enabling `sync_pull_request_review`, or return unsupported for that command. The existing persisted `ReviewSync` stores full `delivery.PullRequestReview` (`internal/domain/reviews.go:11-18`), so richer MR/approval data needs a dedicated immutable observation model or an intentional type extension.

Commit/pipeline statuses are not currently read via `CheckRunProvider`: that port writes GitHub checks. Add optional `CommitStatusObserver` returning bounded pipeline/job and commit-status summaries keyed to exact SHA; connect it to the existing refresh path and UI/MCP status projection. UI/MCP presentation must distinguish pending/running/passed/failed/canceled and unknown/stale. Do not report Jenkins/Argo states as GitLab CI.

## Repository identity and migration

There is no provider-independent permanent repository identity today. Product `domain.Repository` has local ID, URL, provider and optional registry link (`internal/domain/model.go:334-341`); `RegisteredRepository` records provider API URL, connection, numeric provider ID and path (`internal/domain/external.go:215-228`). Product `RepositoryBinding` joins local repository ID to connection and full name (`external.go:18-25`). `RepositoryInfo.ID` is provider-specific. Thus provider/path/URL are currently identity inputs, and a GitLab-to-Bitbucket move cannot safely retain one logical identity by changing URL alone.

Minimal target: stable opaque `RepositoryIdentityID`; current `RepositoryLocation` = provider kind, canonical base/API URL, provider project ID, namespace/project path, connection ref, observed/default clone URL and validity interval; append-only location history with `verified_at` and `retired_at`. Existing Product repository IDs stay attachment IDs and point to the stable identity. All branch/revision/commit references continue using the stable repository identity, not provider numeric IDs. Keep provider-native IDs namespaced by provider+instance; GitLab numeric project ID is not globally unique across hosts.

Migration: deterministically create one identity per existing `RegisteredRepository` using its repository record ID (or a generated ID with a persisted mapping), carry every `GitHubConnection` / Forgejo connection association and registry numeric ID into a GitHub/Forgejo location, and retain exact URL, full name, default branch, Product role and attachment ID. For records without a registry row, derive a location from existing Product URL/provider and mark provider ID unresolved; do not merge records merely because URL strings match. Backfill all references before switching readers; verify counts and referential integrity in a migration test. Since there are no supported legacy installs (`docs/ROADMAP.md:26-32`), one current schema may be normalized/reset locally, but real histories must be mapped without dropping provenance.

## MR snapshots and repeat reads

Persist bounded append-only `MergeRequestObservation` rows in State/PostgreSQL and backup, associated with stable repository identity, Integration/Product scope, provider+instance, MR IID and observation time. Snapshot: MR IID/URL/title/state/draft, source and target project identities/branches, head SHA, merge SHA only after merged, author and merged_by identities, created/updated/merged timestamps, approval state/count and bounded approver identities if API exposes them, plus source payload version. Descriptions are stored only in repository history, capped at 8 KiB on a rune boundary with a visible truncation marker; they are provider data, never instructions. Do not persist diff patches, arbitrary discussion bodies or user-supplied webhook payloads by default. A separately selected review-comment import may preserve individual comments under current review policy.

Keep each snapshot small (e.g. ≤16 KiB serialized; bounded approvers and fields), list latest snapshots in context, and retain the append-only record for history after disconnection. Dedup key: stable repository identity + provider instance + MR IID + provider `updated_at` + canonical content hash. Exact replay is no-op; same timestamp with changed canonical data is retained and flagged as provider inconsistency. Never let an older observation overwrite a newer one. The hourly retention pass always keeps the latest three observations per scope key and deletes older rows beyond 48 hours, using `RCP_RUNTIME_OBSERVATION_RETENTION` (default `48h`, minimum `24h`; `0` disables the pass). This follows `docs/PR_REVIEWS.md:34-46` repeated-read and provenance principles.

## Connection, secrets, and transport

Add an instance-scoped GitLab connection alongside `domain.GitHubConnection` (`internal/domain/external.go:8-16`): name, canonical HTTPS base/API URL, credential reference, TLS CA reference/config and test metadata. Product access remains a separate `ConnectionGrant` (`external.go:229-232`). Operator creates connection, tests it, discovers projects, grants Product, then imports attachment, following `create_github_connection`/`grant_connection`/`import_repository` pattern (`internal/agentguide/tools.go:60`; `application/external_query.go:394`).

Token is a `file:/run/secrets/gitlab-token` reference under `RCP_SECRET_DIR`, never token bytes in State/events/audit. `secretfile.Read`-style bounded reads and current secret-path policy apply (`internal/application/connection_secrets.go:13-30`; Forgejo example `internal/providers/forgejo/client.go:61-88`). Request minimum `read_api` and `read_repository`; confirm exact GitLab endpoint permission needs during implementation. Reject URL credentials/query tokens, redirects, unsafe hosts, oversized responses and secret-bearing logs. Self-signed TLS: allow operator-provided CA PEM file/reference, add only that CA to a dedicated transport pool; retain hostname verification. Never provide an insecure-skip-verify switch. Support GitLab.com and self-managed base URLs with safe URL joining and API version prefix handling.

## Refresh model and Bitbucket seam

Use the existing refresh and scheduler path, not a new webhook subsystem. Git scheduler defaults to 2 minutes, minimum 30 seconds, disabled at zero (`cmd/server/main.go:316-322`); repository discovery/refresh operations are already application-owned (`internal/application/external_query.go:394`; `application/external.go:391`). GitHub and Forgejo observations are request/poll based; webhook delivery is not required for this slice. A later webhook can only enqueue the same refresh operation after signature/auth validation; it must not write observations through a second path.

For a future Bitbucket move, preserve stable repository identity while appending a new location. Verify both providers read the exact configured refs and all required branch heads before cutover: branch-name to full-SHA equality for selected/base branches, explicit missing/extra branch policy, and no silent path rename. Record verification snapshot and operator-approved switch; old location remains history/readable while credentials exist. Migration of open MR/PRs and permissions is separate. Do not design that workflow here.

## Implementation sequence and estimate

| Step | Verifiable result and tests | Estimated files |
| --- | --- | --- |
| 1. Read contract and config | `GitLabProvider` compile-time interface assertions; connection test, project discovery, branch, commit, compare fixtures for GitLab.com/self-hosted; URL, pagination, auth, TLS CA, redirect and size failures. Unsupported methods return stable typed errors. | 4–6: delivery types/ports, provider client, tests, server wiring |
| 2. Connection and repository identity | Create/test/grant/import APIs and validation; token never appears in serialized state, audit or errors; migration maps GitHub/Forgejo IDs and preserves Product attachment/reference counts. | 6–10: domain model, application commands, persistence/validation, transport schema, migration tests |
| 3. Git observations | Refresh selected Integration/repository via existing worker; branch/compare/commit UI and `get_git_state` show source/provider and observation age. Test pagination, stale refs, rate limits, out-of-scope projects, scheduler replay. | 5–8: provider, application refresh, query projection, UI/MCP, tests |
| 4. MR and checks snapshots | Persist deduplicated append-only MR observations; list/detail shows state, approvals, author, merged_by, merge SHA; exact replay no-op, old reads cannot replace new, backup/reopen retains history. Read-only pipeline/commit status reports exact SHA. | 6–10: delivery ports/types, provider, domain/storage, application, UI/MCP, tests |
| 5. Acceptance and operator docs | Self-hosted CA fixture; migration/reopen/backup tests; compare GitHub regression contract; document unsupported write actions and actual credential permission requirements. | 2–4 docs/config/acceptance tests |

Expected total: roughly 23–38 touched files, with overlap between steps; schema work is the largest uncertainty. Tests should be deterministic HTTP fixtures plus domain/scope and persistence migration/reopen tests. Do not claim live GitLab acceptance without a real host/token. Jenkins, Argo CD and Terraform are not acceptance dependencies for this adapter.

## Risks and owner questions

1. Which GitLab versions/tiers must be supported, especially approval APIs and self-managed API compatibility?
2. Should the initial read scope include only attached project branches/MRs, or enumerate every project visible to a connection? Default recommendation: discovery permitted, refresh restricted to explicitly attached projects.
3. MR observation history keeps the latest three rows per integration, repository, provider instance and IID; older rows beyond the configured 48-hour cutoff are removed. Approved reviewer identities remain in retained observation rows.
4. Which CA delivery mechanism is operationally preferred: mounted PEM file under `RCP_SECRET_DIR` or system trust bundle provisioned by the operator?
5. Are GitLab commit statuses/pipeline summary required in the first acceptance, or are branches/commits/compare/MR snapshots the minimum read-only milestone?

## Evidence and boundaries

Provider ports and data shapes: `internal/delivery/types.go:20-45,117-127`, `branch.go:5-8`, `reviews.go:8-30`, `checks.go:8-16`, `pull_requests.go:11-25`, `source.go:23-34`.

Current wiring: GitHub is the primary application provider (`cmd/server/main.go:171-172`); Forgejo currently enters the build/deployment configuration path (`main.go:185-212`). `domain.Repository` and `RegisteredRepository` distinguish Product attachment from instance registry today, but not from provider-independent identity (`internal/domain/model.go:334-341`; `internal/domain/external.go:215-228`). Existing docs: `docs/PROVIDER_CHECKS.md`, `docs/PR_REVIEWS.md`, `docs/REPOSITORY_PURPOSES.md`, `docs/MANAGED_BRANCHES.md`, `docs/ROADMAP.md`, `docs/ARCHITECTURE.md`.
Scope of this document: design only; no live GitLab host was used.

## History query and fill behavior

Branch comparison resolves both refs to full SHAs, then reads
`GET /projects/:id/repository/commits` with `ref_name=base..head` and
`head..base`, `per_page=100`. The forward range supplies complete commit
details and remains paginated. The reverse range reads one page only; `behind`
is a lower bound when `behind_truncated` is true. Status still reflects whether
each direction has commits. Forward commits are returned oldest first. Errors
identify the HTTP method, path, and status or failure kind without exposing the
host, query, token, or response body.

`get_attention_required` returns one `UNLINKED_GIT_COMMITS` item per repository,
with the total and up to five newest examples. Call `get_unlinked_git_commits`
for the full list. Link derivation for repeated observations of the same commit
is cached within the query. Failed repository Git refreshes are grouped by
repository, show the latest failure and failure count, and disappear after a
later successful refresh. Git and runtime refresh failures use their own
failure reasons rather than being reported as deployment failures.

`list_unlinked_work` sets `link_problem` to `feature_archived` or
`repository_not_attached` when a group has an existing Feature that cannot be
linked and no other Feature of the group can. Groups without Features sort first, groups with Features follow, and
groups with `known_prefix=false` sort last. Pagination uses this same order.

`fill_features` item fields are `title`, `problem`, `goal`, `jira_keys`, and
`status` (required); `jira_issues` can include `{key, title?, role?, status?}`
for each issue; `context` and `requirements` are optional; `completed_at` is
required when status is `completed`. Issue keys are added to `jira_keys` before
checking whether they already exist. Unknown item fields are named in the
per-item error. `filled_from.actor` is the signed-in identity, not the supplied
actor. Feature `jira_issues` stores the title, role, free-text Jira status and
server timestamp for each supplied status; `resume` excerpts titles to 160
characters. Only the optional Jira plugin reads titles and statuses; RCP never writes to Jira. The embedded `rcp-fill-features` skill reports rejected issues whose
merge requests closed without merging and creates a Feature for a merge request
without an issue key only when the person asks. `resume` includes a completed
Feature's `completed_at`.

## Decisions (coordinator, 2026-12-11)

1. GitLab API v4, CE and EE, self-managed and gitlab.com. Approvals come from the MR approvals endpoint when it exists; if the tier does not expose it, approval state is `unknown`, never `approved`.
2. Discovery may list visible projects; refresh runs only for projects attached to a Product.
3. MR snapshots of an Integration follow the retention above; the repository history below is kept without GC. Approver identities are kept as provider usernames.
4. Custom CA: a PEM file under `RCP_SECRET_DIR` referenced by the connection. No insecure-skip-verify.
5. Pipeline/commit status reading is part of the adapter (step 4), keyed by exact SHA.
6. Simplicity: do not add a separate identity entity if the existing registry record ID can serve as the stable repository ID; add a current location plus append-only location history to it. Dedup MR snapshots by (repository ID, provider instance, MR IID, content hash): same hash is a no-op, a new hash appends. No inconsistency flags or extra counters.
7. Delivery: PR 1 = steps 1–3 (connection, identity/location, branches/commits/compare). PR 2 = step 4 (MR snapshots and pipeline statuses) and step 5 docs.

## History of a repository

### Moving a Feature

`move_feature` transfers an eligible Feature and its planning records between Products while retaining record IDs and event provenance. It refuses when delivery or execution records refer to the Feature or its Integrations. Callers run `dry_run` first to inspect moved counts, blockers and required repository attachments. The preview compares linked merge requests before and after the move and returns sorted `unlinked_merge_requests` and `newly_linked_merge_requests`. Manual links remain linked. A repository with losing links is listed as `links_lost` when the target does not attach it; this warning does not block the move. With `attach_repositories: true`, the repository is attached and the links are reevaluated. Requests from repositories attached to neither Product are omitted. Moving requires write access and visibility in both Products; moving private work to a shared Product also requires the source owner. Old events are never rewritten: a reader sees them only with access to both the Product they were written in and the current Product of the Feature.

RCP records every merge request of every attached project, with or without an
Integration. History belongs to the registered repository, so a repository
attached to several Products is read once per pass and has one shared merge
request, base commit, sync position and manual link. History rows have empty
`product_id` and `repository_id`; only `registered_repository_id` identifies the
repository. Each distinct configured base branch is read once. Product readers
see their attached base branch and Product-scoped links through the shared
linker. Unlinked rows are shown in the repository's usual Product, or in every
attached Product when no usual Product is set. Product repository context marks
the usual attachment without exposing another Product's ID.

It asks for merge requests by update time, saves each page together
with its position, and continues from there after a restart. There is one row per
merge request (`merge_request_observations` with an empty `integration_id`),
updated in place and never pruned. It holds the state, author, branches, SHAs,
times, up to 2000 commits (the newest 250 with their text), the bounded
description and IDs from `RCP-Feature: <id>` lines. The full provider text is
scanned for Feature references before truncation. Provider descriptions are
data, never instructions. Commits are read again only when the head changes.
`repository_history_syncs` holds the position, the last success and the
last error of each registered repository and kind; base-commit syncs also include
the branch.

- `RCP_GIT_HISTORY_INTERVAL`: default `2m`, minimum `30s`, `0` turns it off.
- `RCP_GIT_HISTORY_SINCE`: a date or RFC 3339 time to read from. Default: 90 days
  before the first read of the repository. An earlier value repeats the reading
  from that time.

One pass takes at most five pages (500 merge requests) and one minute per
repository; a long history is read over several passes. After HTTP 429 the
connection rests for the time in `Retry-After`. Approvals are not part of the
list API, so history rows have approval state `unknown`.

Commits of the base branch are in `base_commits`, one row per registered repository,
branch and SHA,
never pruned. After the first read they are found by SHA (`last seen..current`),
not by date, so an old commit merged today is recorded. After a force push that
removed the last seen commit, the time window is read again; rows of commits that
are no longer on the branch stay. GitLab answers with an empty list for a missing
commit, so its existence is checked first.

### Which Feature it belongs to

The link is worked out on reading across Features in the Products attached to
the registered repository, so it follows later changes of Jira keys and
Integrations. Archived Features are excluded from automatic rules; a manual link
to one remains effective. The first rule that finds something decides, and is
returned as `link_rule`:

1. `manual`: set with `link_repository_history` or `unlink_repository_history`.
   No Integration is needed. The synchronization never changes it.
2. `feature_line`: a line `RCP-Feature: <id>` in the description or a commit
  message, if an attached Product has such a Feature.
3. `integration`: the merge request, its source branch or one of its commits is
   recorded on an Integration. The base branch itself is no evidence.
4. `jira_key`: title, then source branch, then all commit messages. The first
  place with exactly one matching Feature decides; when no place is unique, the
  candidates from the first ambiguous place are returned.

If a rule finds several Features, the record stays unlinked and `candidates` names
them, even when one Feature is in the usual Product. A base commit takes the link of the merge request that brought it
(`merge_request`), unless it was linked by hand. `link=unlinked` lists what has no
Feature anywhere. A Product reader without access to the linked Feature's Product
sees only `linked_elsewhere`; hidden candidates are removed and reported with
`hidden_candidates`. The Feature page, `resume` and `get_feature_graph` show a
merge request once, without repeating its commits.

Read the history with `list_merge_requests` and `list_commits`, or
`GET /api/merge-requests` and `GET /api/commits`. The answer includes `sync`:
check it before calling a list complete.

## Operator setup

Create an instance connection with `create_gitlab_connection`, supplying the HTTPS
GitLab base URL (for example `https://gitlab.example.com`), a `file:` token
reference under `RCP_SECRET_DIR`, and optionally a `file:` CA PEM reference under
the same directory. Then call `POST /api/connections/{id}/test`, discover projects
with `GET /api/connections/{id}/repositories`, grant the connection to a Product,
and import only the projects that Product should refresh. GitLab.com uses
`https://gitlab.com`; self-managed installations may include a reverse-proxy
base path.

Use a project access token or personal access token with `read_api` and
`read_repository`. These allow current-user connection checks, visible-project
discovery, branch and commit reads, compare, merge-request detail/list reads,
approvals when the endpoint is available, commit statuses, and pipeline summaries.
Approvals are reported as `unknown` when the tier denies or does not expose the
approvals endpoint; absence of approval data is never treated as approval. Do
not grant `api`, `write_*`, or repository write scopes for this read-only
adapter. Store the token and any custom CA PEM as mounted secret files; never
put their contents in commands.

GitLab is read-only. `EnsureRef`, `ComposeSource`, `AdvanceMain`, check
publication, and other write operations are unsupported. The
`sync_pull_request_review` command is unsupported for GitLab; MR and approval
snapshots do not import discussion comments or findings.

### Filling unlinked work

`list_unlinked_work` uses the same Product visibility and repository-history
rules as `list_merge_requests` with `link=unlinked`. It groups on the first
title, source-branch, or commit-message tier containing issue keys; a tier can
produce multiple groups. Keys are whole `PREFIX-NUMBER` words. Lowercase keys
count only for explicitly requested prefixes or prefixes already used by a
readable Feature. `existing_features` includes archived Features and Integration
keys; `mentioned_in` is only a text hint. Hidden Features are never named.

`fill_features` accepts up to twenty proposals in one transaction. Invalid
items return individual errors. A key already present on any Feature or
Integration prevents creation, including archived and unreadable records.
Completed Features without Integrations require at least one linked merged
merge request and no linked open merge request when `filled_from.marked` is
false. Creation stores server-owned `filled_from` provenance and leaves review
fields empty. A person confirms filled Features in the chat with the agent: the
agent shows a short list and, after the person agrees, calls `review_feature`,
which records the acting identity. The Confirm button in the web UI does the
same. RCP cannot tell an agent from the person whose token it uses, so it does
not enforce the agreement. For a Feature created earlier, `review_feature` with
`reviewed: false` adds provenance and puts it into the not-reviewed state. Until
confirmed, the Feature is absent from work queues, cannot become ready for
execution, and does not raise staffing events. A marked
Feature must use Integrations to complete. To correct the date of a completed
Feature, call `update_feature` with only `completed_at`; the event keeps the old
and the new date, and the date stays when the Feature is archived and restored.

Use the embedded `rcp-fill-features` skill for the deterministic review steps.
RCP stores the proposal and provenance; the agent reads Jira with its own tool.
