# Provider plugins

Status: design, not implemented. Git is the entry point and every git host
connects the same way. Build and delivery are separate and optional.

## Today

- `delivery.Provider` mixes git reads, builds and GitOps. GitLab and Jenkins
  return `ErrUnsupported` for most of it.
- Integration refresh and history choose the provider by connection. Build and
  deploy steps always call the default GitHub provider, even for the source
  repository of another host. A connection with an unknown kind also gets GitHub.
- Forgejo is only a build executor (`RCP_BUILDS_FILE`). It cannot be connected
  as a git host. Only GitLab has the merge request and base commit history that
  links work to Features; GitHub has single PR and branch reads.

## Interfaces

`delivery.Provider` is replaced by four small interfaces in `internal/delivery`:

| Interface | Methods |
| --- | --- |
| `Connector` | `TestConnection` |
| `GitProvider` | `Connector`, `DiscoverRepositories`, `Branches`, `Compare` |
| `BuildProvider` | `Dispatch`, `FindRun`, `InspectArtifact` |
| `GitOpsProvider` | `ReadGitOps`, `ApplyGitOps` |

The optional interfaces stay as they are: `ScopedGitObserver`,
`PullRequestObserver`, `PullRequestHistoryObserver`, `CommitHistoryObserver`,
`CommitStatusObserver`, `SourceProvider`, `GitOpsPRProvider` and the others.
GitLab and Jenkins lose their `ErrUnsupported` stubs. The unused target
contracts in `internal/domain/providers.go` have the same names and no callers;
PR A deletes them.

## What a connection can do

One table in `internal/application/provider_kinds.go`, filled at startup:

| Kind | Git | Build | GitOps | Connection needs |
| --- | --- | --- | --- | --- |
| `github` (also empty) | yes | Actions | yes | App, installation, owner |
| `gitlab` | yes | no | no | URL, token |
| `forgejo`, `gitea` (PR B) | yes | no | no | URL, token |
| `bitbucket` (PR B) | yes | no | no | workspace, token |
| `jenkins` | no | history only | no | URL, token |

A row holds the label, the providers, the repository name rule and whether
merge request snapshots are stored. It replaces the `ProviderKind` comparisons.
Capabilities come from the row and are returned with the connection when it is
read; they are never stored. An unknown kind is an error, not GitHub.

Build and deploy steps take the provider from the connection already frozen in
the operation: git and build from `SourceConnection`, GitOps from
`GitOpsConnection`. `configure_component` with Actions requires a connection
that builds; `configure_environment` requires one with GitOps. Forgejo Actions
builds keep their own startup configuration and client.

## When build or delivery is absent

One function decides per Product; the page and agents use the same answer:

- build: a component build, or a build profile of this Product;
- deploy: an environment mapping with writes enabled, or a profile with a
  deployment target.

| Place | Absent | Present |
| --- | --- | --- |
| Integration panel | "Git"; branches, commits, merge requests | "Git & delivery" as today |
| "Build & deploy DEV" | hidden | shown when the component build and DEV/TEST mapping both exist |
| Delivery page | setup forms and past records only | as today |
| `resume`, `get_project_context` | `delivery: {build: false, deploy: false}`, no empty build or deploy lists | same field with `true`, lists as today |
| Agent instructions | "load `rcp-delivery` only when `delivery` says so" | same text |

Past builds and deployments always stay visible. Labels say "Git connection";
"GitHub App" stays only on the GitHub form. The MCP tool list does not change.

## Old records

No migration and no renames. `github_connections`, `GitHubConnection`,
`provider_kind` and all existing actions stay; an empty kind means GitHub. New
hosts use one new action, `create_git_connection`, with `kind`, `name`,
`base_url`, `workspace`, `token_ref` and `ca_ref`. A build or GitOps mapping
already saved on a host that cannot do it stays readable and fails with a clear
message instead of calling GitHub.

## Gitea, Forgejo and Bitbucket (PR B)

**Gitea and Forgejo** share one new read-only client. The Forgejo build client
covers branch head, commit check, commit range and status, but has no repository
or pull request lists, no custom CA and another connection type, so it stays
separate. Forgejo 15 has no date filter for commits or pull requests: the client
reads newest first and stops at the date. Page limit is 50.

**Bitbucket Cloud** only, read only. The workspace is required: the list across
workspaces is gone (HTTP 404). The token file holds `email:token` (Basic) or an
access token (Bearer). Pull requests return 12-character hashes, so the client
resolves full SHAs with extra requests; the first history read of a large
repository can reach the hourly limit and continues after the pause. There is no
numeric repository ID, so a renamed repository must be attached again.

**Bitbucket Data Center** has a different API and needs its own client. It is
not in PR B: there is no server to check it against. It would be one more row.

All of them implement the same history interfaces as GitLab, so merge requests
link to Features by the same code and rules. Secret file reading and the custom
CA client are now repeated in GitLab and Jenkins; PR B moves them to one helper
instead of adding more copies.

## Order

1. PR A: interfaces, table, routing by connection, page and `resume`. Existing
   GitHub, Forgejo, GitLab and Jenkins tests pass unchanged in meaning. New
   tests: unknown kind, GitLab source with GitHub GitOps, Product without delivery.
2. PR B: shared helper, Gitea/Forgejo, Bitbucket Cloud, `create_git_connection`
   and its form; a fake server for each host.
3. Not in this task: the same merge request history for GitHub.

Switching features on and off per installation is separate work. This table lists
git hosts and is not a plugin system. A later switch can use the same
"is it present" function, so PR A does not block it.
