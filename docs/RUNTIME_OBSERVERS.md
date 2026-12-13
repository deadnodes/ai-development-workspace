# Read-only Flux and Kubernetes observation

Set `RCP_OBSERVERS_FILE` to a server-local JSON file. Mount it and referenced
credentials read-only in Docker. The server polls every 30 seconds, without
running kubectl or changing cluster resources. Omit the variable to disable.

```json
[
  {
    "product_id": "example",
    "environment_id": "dev-id",
    "application_id": "backend-id",
    "api_url": "https://kubernetes.example:6443",
    "ca_file": "/run/secrets/cluster-ca.pem",
    "token_file": "/run/secrets/cluster-token",
    "flux_namespace": "flux-system",
    "kustomization": "applications",
    "namespace": "example-dev",
    "deployment": "backend",
    "container": "backend"
  }
]
```

Alternatively use `client_cert_file` and `client_key_file` references for mutual
TLS. No plaintext credentials are stored in domain records. Tokens are reread
on each request so mounted service-account token rotation works. Client cert/CA
rotation requires server restart. HTTPS certificate verification is required;
redirects are not followed. Never mount an entire personal kubeconfig merely to
supply broad administrator access. Use credentials granting read-only access to
the configured Flux Kustomization, Deployment and namespace Pods.

Evidence is attached to the latest successful GitOps operation for the configured
Product/environment/component and appears through existing environment/context
HTTP and MCP reads (`runtime_observations`). `details` contains observed Flux
revision, actual runtime image IDs and expected commit/digest. An observation's
commit/digest identifies the deployment being checked; it is not a claim that
these were observed unless `healthy` is true and evidence matches.

Healthy requires Flux Ready at the current generation and exactly the operation's
GitOps commit, a current fully rolled-out Deployment, positive desired replicas,
and all selected Pods ready/running with the configured container running the
expected immutable digest. Missing RBAC, missing resources, wrong revisions,
wrong digests and empty/scaled-to-zero workloads never mean healthy. Deployment
selectors with matchExpressions currently remain unknown. Newer Flux revisions
are not inferred to contain an earlier commit. If a tag resolves to a multi-arch
index but Pods report a platform digest, the mismatch remains not-ready: platform
manifest provenance support is a separate extension.

Evidence is append-only on changes; unchanged polls update freshness only.
The existing runtime worker consumes the same evidence as externally recorded
checks. A configured observer does not itself trigger builds, GitOps writes or
releases. Before a successful Control Plane GitOps operation exists, it has no
operation to attribute evidence to and writes nothing.

Observers consider only legacy DEPLOY ExternalOperations with `GitOpsResult`,
not Forgejo `Deployment` records created by `deploy_build`.

## Recording, freshness and retention

The legacy deployment observer records `record_runtime_observation` only when
`healthy`, `details`, `gitops_commit` or `artifact_digest` differs from the latest
observation for that `(operation_id, target)`, or no observation exists.
`target` is the stable `cluster|flux_namespace/kustomization|namespace/deployment/container`
key from observer configuration. The cluster discriminator is the resolved API
server URL host:port, or `in-cluster` for in-cluster authentication. Context names
do not identify clusters. Overlong tails are SHA-256 hashed to stay within 300 characters.
Several workloads may share one Product/environment/component and operation without
overwriting each other's baseline. Legacy observations have an empty target and
are never a baseline for a targeted observer. The command also accepts optional
`data.target` (at most 300 characters); omission records an empty target. Time alone never creates
another record. An unhealthy/unknown observer result is still an observation;
a cancelled poll is not. Changed evidence retains the existing command and audit
semantics.

Every completed poll touches a separate lightweight freshness store. PostgreSQL
migration **008_runtime_observation_freshness.sql** creates
`runtime_observation_freshness(operation_id, observation_id, observed_at, healthy)`.
Migration **009_runtime_observation_freshness_target.sql** adds `target` with an
empty default and changes the primary key to `(operation_id, target)`; one upsert
updates liveness without a control revision, State copy or cache invalidation.
SQLite uses dedicated runtime report tables. Stores without the optional interface
skip freshness. Freshness is operational metadata outside State, so full State
exports/backups do not carry heartbeats. A restored instance needs a new poll.
Environment state, operation and feature-graph queries expose `observed_at` alongside
unchanged provenance `created_at`. Read-time retention/attention and release-note
baseline checks use the later timestamp only for the latest observation for an
`(operation_id, target)` and only when its observation identity and health match the heartbeat. Historical observations
retain their recorded timestamp. Freshness reads fail closed on errors.

Historical ordering, worker reconciliation, release-time evidence and retention's
reconciliation witnesses continue to use `created_at`: these compare provenance,
not current liveness. Transaction-only retention evaluations in baseline capture,
restoration and registry-inventory admission have no external heartbeat read;
they conservatively use recorded timestamps. They can report stale evidence until
new change evidence exists. Pure domain evaluations likewise need an explicitly
supplied freshness map. Runtime snapshots have their own `runtime.observed_at`
and are independent of legacy observation heartbeats.

An hourly pass (also when observers are paused/unconfigured) prunes observations
older than `RCP_RUNTIME_OBSERVATION_RETENTION`, a Go duration defaulting to `48h`.
The same rule applies to Git branch, merge request, commit status, and runtime
snapshot history: per scope key the latest three rows are always retained, and
other rows older than the configured cutoff are deleted. Runtime observations
keep their release and artifact witness protections. Runtime snapshots are only
current-state evidence (older ones merely count as stale), so only snapshots
referenced by a kept Argo CD sync event are protected. Commit statuses are keyed
per commit SHA. Branch observations of force-pushed or deleted branches age out
like the rest: unlinked-commit discovery covers the retained window only. Argo CD sync history
continues to use its existing inline latest-three and 48-hour rule.
The minimum nonzero value is `24h`; `0` disables pruning. It deletes at most 5,000
rows per pass, retaining the latest per `(operation_id, target)` and per product/environment/app,
one historical witness per operation/digest (retention's protected image roots),
reconciliation and release-time witnesses per observation target, and evidence matching active artifact
pins. Existing audit history remains append-only. A borrowed-view plan skips idle
writes; a scoped transaction revalidates only the selected IDs using linear reference
indexes and emits one `prune_observation_history`
summary event with per-collection `deleted` counts and `cutoff` for an actual deletion batch.

The legacy GitOps `RuntimeObserver` does not use Argo CD targets. It skips Argo-only targets without a Deployment workload; Argo CD observation is available through runtime snapshots and cannot verify candidate DEV runtime.
