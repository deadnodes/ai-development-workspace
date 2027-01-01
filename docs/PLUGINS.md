# RCP as a core with plugins

RCP keeps the knowledge about each Feature and the decisions of people and agents, so that anyone can learn why something was done this way and not only what the code does.

Status: accepted design. GitHub, GitLab, Jenkins, Jira, Builds and Delivery can be switched off on the server and page. Every part below is judged by the first sentence. What answers "why" is core. What only adds evidence is a plugin that can be switched off. Decisions are recorded when they are made, with rejected options and blockers. An agent can ask RCP why a Feature exists and why it is built this way.

## Core, always on

- **Knowledge:** Features, Integrations, decisions with reasons, discoveries, constraints, questions and answers, checks, handoff, search.
- **Links to changes:** repositories, merge requests, commits and the links from them to Features. Core owns the records and one git interface; it knows no git host by name.
- **Product shape:** Products, components, environments and issue keys as plain descriptions.
- **Base:** users and access, the lease on an Integration, event log, connections and grants, backup, page shell, Settings.

## Parts of RCP that become plugins

This table is the target. GitHub, GitLab, Jenkins, Jira, Builds and Delivery exist today; the other parts follow in later steps.

| Plugin | Needs | Covers |
| --- | --- | --- |
| `github`, `gitlab` (done; later `forgejo`, `gitea`, `bitbucket`) | | Connection, git interface, history, reviews |
| `jira` (done) | | Reads issue title and status; the role stays with the agent |
| `jenkins` | | Watched jobs and their builds |
| `builds` | | Build profiles, pipelines, CI triage |
| `delivery` | builds | Deployments, compositions, GitOps writes |
| `candidate-dev` | delivery, workers | Reservation, baseline, restoration |
| `releases` | delivery | Scenarios, candidates, production promotion |
| `registry` | | Inventory, retention, pins, signatures |
| `runtime` | | Cluster observers and reports |
| `workers` | | Native jobs and their history |
| `orchestration` | | Execution groups, supervisor, idle policy |
| `code-index`, `intelligence` | | Code map; AI tasks |
| `workspace`, `external-systems` | | Local checkouts; systems outside RCP |

Forgejo builds stay in `builds`: the build service and the git host are configured separately today.

Until the later steps, two switches cover more than their row says. Builds also covers `registry` and `workers`. Delivery also covers `candidate-dev`, `releases` and `runtime`. Components, environments and Git reading are core and stay when both are off.

## Contract

Plugins are compiled into the binary and listed in one table at start. No third-party code is loaded at run time. The contract has only fields a moved plugin uses:

```go
type Plugin struct {
    ID, Title, About string
    Page        string                       // path below web/static
    InUse       func(*domain.State) bool
    Needs       []string                     // plugin IDs
    Owns        Owns                         // command, tool, route, skill, status names
    Busy        func(*domain.State, string) string // running work for Product or all
    Connections []ConnectionKind
    Actions     []Action
    Jobs        []Job
    Pipelines   *PipelineSource
    Guide       string
}
```

These parts are agreed for later plugins:

- own HTTP routes, MCP tools, skills and settings.

### Git hosts

A git host is a `ConnectionKind` with `Git` rules: how a repository name is checked and how its web address is built. Its client must implement `delivery.GitHost`: test the connection, list repositories, read branches and their merge requests, compare. Everything else is a small optional interface that core looks for when it needs it: commit statuses, history, reviews, builds, GitOps writes, branch and source writes. A read-only host has no stub methods, and a command that needs a missing part answers, for example, `GitLab connections cannot write GitOps`.

Core finds the client by the kind of the connection in one place. An empty kind means GitHub, because old connections are stored without one; it is never filled in, since running operations compare stored connections exactly. An unknown kind is an error.

GitHub reads checks and commit statuses of a merge request with the permissions the App already has. Without read access to them the status is shown as unavailable and the merge request is still saved.

RCP gives a plugin a `Host` for the core operations it uses. HTTP calls run outside the state transaction. Plugins do not import each other; a test checks the imports.

Core checks the role before it calls a handler, so access rules stay in one place. Plugin records stay fields of `domain.State`: both databases derive from it, and a new collection needs no migration.

One runner starts the plugin jobs. A job that fails, panics or times out is logged and shown in Settings, and the others continue.

## Switching

`set_plugin` (instance administrator) stores the choice for the installation, `set_product_plugin` (whoever may change the Product's visibility) for one Product. It takes effect without a restart; only an open `release-control mcp` session (`--data` or `--url`) lists its tools once and must be reopened. A plugin works when it is on and everything it needs works.

When a plugin is off:

- the page does not load its module, so its tabs, buttons, forms and Settings fields do not exist;
- its commands and guide text are absent from the MCP schema and the tools fingerprint changes. For a plugin that is off only for one Product they stay, and the command is refused;
- its jobs do not start;
- its commands answer `Plugin "Jenkins" is off. An administrator can switch it on in Settings.`;
- its records, connections and grants stay and return when it is switched on. Data in core records, such as issue titles, stays visible.

Switching off is refused while that plugin or an enabled dependent has work in progress. For a git host that is an operation through one of its connections. For Builds that is a build, a worker job or a publication; for Delivery a deployment, an operation that writes GitOps, a reserved candidate Dev or a promotion a worker holds. The installation switch looks at every Product, the Product switch only at its own. Signatures that wait do not block: they continue after switching on.

## Upgrade

Only explicit choices are stored. Without one, a plugin is on if `InUse` finds its own records, connection or environment file. So an existing installation keeps what it uses, one with only GitLab will lose build and delivery buttons, and a new plugin such as Jira starts off. Git hosts are always on by default, because a new installation needs an entry point.

## Page

Plain ES modules need no build step. The security policy allows scripts from the server.

The shell reads `GET /api/plugins` and imports only modules on for the selected Product. A plugin sets `Page` to a path below `web/static` and exports the plain values the shell uses. Jenkins exports `pipelineSource` with its filters, query parameters and table. Jira exports `jiraIssues` for the source, read time and error column. Settings shows one list with switches, jobs and connection forms built from fields.
The first paint waits up to 0.7 seconds for the plugin catalogue and applies a later answer when it comes; later switch changes update the page without a reload. Builds and Delivery sections and requests appear only while their plugin works for the selected Product; Git branches and merge requests remain available.

Tabs load their own data when opened. `/api/ui-state` no longer carries execution events or branch observations. Branch state loads with Work & history. Above the size limit, the heaviest lists are shortened and named in `projection.truncated`. A gate that looks passed on shortened lists is shown as unknown.

The Feature page opens on Delivery graph. Work & history keeps the goal, decisions, constraints, handoff and worker history. Jira issues has its own tab when keys exist.

## Can RCP answer "why is this code like this" today?

| Start from | Today | Missing | Size, lines |
| --- | --- | --- | --- |
| Merge request, commit | GitLab only: `list_commits` gives the Feature, then `resume` gives decisions | One lookup from SHA or merge request to decisions | 350 |
| Same, GitHub | Only commits and pull requests recorded on an Integration | History reader | 500 |
| File | Nothing: a path finds no Feature | `git blame` in the agent's checkout gives the SHA, then the same lookup; no storage needed | 100 |
| Decision | Reason is required | Rejected options, what it replaces, who confirmed it, link to the change | 250 |

## Order

Every PR works alone. Sizes are estimates in changed lines with tests.

1. **"Why" lookup and decision fields** (700, done): rejected options, what the decision replaces, who confirmed it, link to the change.
2. **Contract, switch, job runner, Settings list; `jenkins` moves as proof** (1,400, done). It is small and read-only, yet has a connection, secret, job, commands and page part.
3. **`builds`, `delivery`** (done). Their code stays where it is; each plugin lists the commands, tools, routes, skills and statuses it owns, and one mechanism hides or refuses them. The page follows the same switches, so an installation that only reads Git has no build or delivery controls.
4. **Git hosts**, one PR each: `github` and `gitlab` (done), GitHub history (500), `forgejo` and `gitea` as one client (900), `bitbucket` Cloud (800). The new hosts are read-only: branches, merge requests, commits, checks.
5. **Remaining plugins**, two or three per PR (600 to 800 each). `candidate-dev` goes last: it is about 10,800 lines tied to workers and delivery.

`jira` runs in parallel in its own session and needs only step 2.

## What Jira needs from step 2

Jira uses the shared connection store and grants. Its job reads titles and statuses through the core merge rules; its page module adds source, read time and error to the "Jira issues" tab when on for the Product.
