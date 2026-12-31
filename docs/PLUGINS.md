# RCP as a core with plugins

RCP keeps the knowledge about each Feature and the decisions of people and agents, so that anyone can learn why something was done this way and not only what the code does.

Status: accepted design. The lookup work in step 1 is in progress in its own session. Step 2 is done. Every part below is judged by the first sentence. What answers "why" is core. What only adds evidence is a plugin that can be switched off. Decisions are recorded when they are made, with rejected options and blockers. An agent can ask RCP why a Feature exists and why it is built this way.

## Core, always on

- **Knowledge:** Features, Integrations, decisions with reasons, discoveries, constraints, questions and answers, checks, handoff, search.
- **Links to changes:** repositories, merge requests, commits and the links from them to Features. Core owns the records and one git interface; it knows no git host by name.
- **Product shape:** Products, components, environments and issue keys as plain descriptions.
- **Base:** users and access, the lease on an Integration, event log, connections and grants, backup, page shell, Settings.

## Parts of RCP that become plugins

This table maps existing parts of RCP to the planned plugins. Only Jenkins is a plugin today; the others move in later steps.

| Plugin | Needs | Covers |
| --- | --- | --- |
| `github`, `gitlab` (later `forgejo`, `gitea`, `bitbucket`) | | Git interface, history, reviews |
| `jira` (new) | | Reads issue title and status; the role stays with the agent |
| `jenkins` | | Watched jobs and their builds |
| `builds` | git | Build profiles, pipelines, CI triage |
| `delivery` | builds | Deployments, compositions, GitOps writes |
| `candidate-dev` | delivery, workers | Reservation, baseline, restoration |
| `releases` | delivery | Scenarios, candidates, production promotion |
| `registry` | | Inventory, retention, pins, signatures |
| `runtime` | | Cluster observers and reports |
| `workers` | | Native jobs and their history |
| `orchestration` | | Execution groups, supervisor, idle policy |
| `code-index`, `intelligence` | | Code map; AI tasks |
| `workspace`, `external-systems` | | Local checkouts; systems outside RCP |

`git` in "Needs" means any git host that is on. Forgejo builds stay in `builds`: the build service and the git host are configured separately today.

## Contract

Plugins are compiled into the binary and listed in one table at start. No third-party code is loaded at run time. The contract has only fields a moved plugin uses:

```go
type Plugin struct {
    ID, Title, About string
    Page        string                       // path below web/static
    InUse       func(*domain.State) bool
    Connections []ConnectionKind
    Actions     []Action
    Jobs        []Job
    Pipelines   *PipelineSource
    Guide       string
}
```

These parts are agreed and come with the first plugin that needs them:

- needed plugins: Settings says "Delivery is stopped: needs Builds", and it returns together with Builds;
- a busy check: if a build or deployment is running, the switch is refused with its name, because nobody would finish or check it;
- own HTTP routes, MCP tools, skills and settings;
- Git, build and GitOps interfaces that a connection client may implement, so a read-only host has no stub methods. An unknown connection kind then becomes an error; today it silently becomes GitHub.

RCP gives a plugin a `Host` for the core operations it uses. HTTP calls run outside the state transaction. Plugins do not import each other; a test checks the imports.

Core checks the role before it calls a handler, so access rules stay in one place. Plugin records stay fields of `domain.State`: both databases derive from it, and a new collection needs no migration.

One runner starts the plugin jobs. A job that fails, panics or times out is logged and shown in Settings, and the others continue.

## Switching

`set_plugin` (instance administrator) stores the choice for the installation, `set_product_plugin` (whoever may change the Product's visibility) for one Product. It takes effect without a restart. A plugin works when it is on and everything it needs works.

When a plugin is off:

- the page does not load its module, so its tabs, buttons, forms and Settings fields do not exist;
- its commands and guide text are absent from the MCP schema and the tools fingerprint changes. For a plugin that is off only for one Product they stay, and the command is refused;
- its jobs do not start;
- its commands answer `Plugin "Jenkins" is off. An administrator can switch it on in Settings.`;
- its records, connections and grants stay and return when it is switched on. Data in core records, such as issue titles, stays visible.

## Upgrade

Only explicit choices are stored. Without one, a plugin is on if `InUse` finds its own records, connection or environment file. So an existing installation keeps what it uses, one with only GitLab will lose build and delivery buttons, and a new plugin such as Jira starts off. Git hosts will always be on by default, because a new installation needs an entry point.

## Page

Plain ES modules need no build step. The security policy allows scripts from the server.

The shell reads `GET /api/plugins` and imports only modules on for the selected Product. A plugin sets `Page` to a path below `web/static` and exports the plain values the shell uses. Jenkins exports `pipelineSource` with its filters, query parameters and table. Settings shows one list with switches, jobs and connection forms built from fields.

Each tab loads its own data when opened. A plugin's collections leave `/api/ui-state` when it moves. On a measured installation that response is 1.34 MB, and 88% of it is `git_observations`.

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

1. **"Why" lookup and decision fields** (700, own session, in progress): rejected options, what the decision replaces, who confirmed it, link to the change.
2. **Contract, switch, job runner, Settings list; `jenkins` moves as proof** (1,400, done). It is small and read-only, yet has a connection, secret, job, commands and page part.
3. **`builds`, `delivery`** (1,500). First only described by the contract and switched; code moves to its own package when next edited. A GitLab-only installation loses the extra buttons here.
4. **Git hosts**, one PR each: `github` and `gitlab` with data loaded per tab (1,200), GitHub history (500), `forgejo` and `gitea` as one client (900), `bitbucket` Cloud (800). The new hosts are read-only: branches, merge requests, commits, checks.
5. **Remaining plugins**, two or three per PR (600 to 800 each). `candidate-dev` goes last: it is about 10,800 lines tied to workers and delivery.

`jira` runs in parallel in its own session and needs only step 2.

## What Jira needs from step 2

One `jira` value with a connection kind (name, URL, cloud or server, email, token and CA references), one job, one guide paragraph and one page module that adds source, date and error to the core "Jira issues" tab. It uses the shared connection store and grants, so it needs no `jira_connections` collection. It writes issue title and status through the core function, which keeps the merge rules.
