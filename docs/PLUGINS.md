# RCP as a core with plugins

RCP keeps the knowledge about each Feature and the decisions of people and agents, so that anyone can learn why something was done this way and not only what the code does.

Status: design accepted by the coordinator, not implemented. Every part below is judged by that sentence. What answers "why" is core. What only adds evidence is a plugin that can be switched off.

## Core, always on

- **Knowledge:** Features, Integrations, decisions with reasons, discoveries, constraints, questions and answers, checks, handoff, search.
- **Links to changes:** repositories, merge requests, commits and the links from them to Features. Core owns the records and one git interface; it knows no git host by name.
- **Product shape:** Products, components, environments and issue keys as plain descriptions.
- **Base:** users and access, the lease on an Integration, event log, connections and grants, backup, page shell, Settings.

## Plugins found in the code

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

Plugins are compiled into the binary and listed in one table at start. No third-party code is loaded at run time. A plugin is a value, and every field except `ID` and `Title` is optional:

```go
type Plugin struct {
    ID, Title, About string
    Requires    []string
    PerProduct  bool                         // a Product may switch it off
    InUse       func(*domain.State) bool     // default when nobody chose
    Busy        func(*domain.State) string   // why it cannot be switched off now
    Settings    []Field                      // drawn by core, checked by the plugin
    Connections []ConnectionKind             // fields, Validate, Test, Client
    Actions     []Action                     // name, schema, required role, handler
    Routes      []Route                      // same, for HTTP reads
    Tools       []Tool                       // MCP tool and its guide entry
    Guide       string                       // paragraph for agents
    Skills      []string
    Jobs        []Job                        // interval, timeout, Run(ctx, Host)
    Page        string                       // ES module with page contributions
}
```

`ConnectionKind.Client` returns one Go value. Git, build and GitOps are interfaces that value may implement, so a read-only host has no stub methods. An unknown kind is an error; today it silently becomes GitHub.

RCP gives a plugin a `Host`: read and update state inside the caller's rights, functions that write core records by core rules (for example issue fields in a Feature), secret by reference, HTTP client with the connection's CA, event log, clock. HTTP calls run outside the state transaction. Plugins do not import each other; they meet through the interfaces in core. A test checks the imports.

Core checks the role before it calls a handler, so access rules stay in one place. Plugin records stay fields of `domain.State`: both databases derive from it, and a new collection needs no migration.

One runner replaces the hand-written loops in `main.go`. A job that fails, panics or times out is logged and shown in Settings, and the others continue. Today one error ends the whole git scheduler.

## Switching

`set_plugin` (instance administrator) stores the choice for the installation, `set_product_plugin` (whoever may change the Product's visibility) for one Product. It takes effect without a restart. A plugin works when it is on and everything it needs works.

When a plugin is off:

- the page does not load its module, so its tabs, buttons, forms and Settings fields do not exist;
- its MCP tools, guide text and skills are absent and the tools fingerprint changes. For a plugin that is off only for one Product they stay, and the command is refused;
- its jobs do not start;
- its commands and routes answer `Plugin "Builds" is off. An administrator can switch it on in Settings.`;
- its records, connections and grants stay and return when it is switched on. Data in core records, such as issue titles, stays visible.

Dependent plugins are not rewritten. Settings shows "Delivery is stopped: needs Builds" and it returns together with Builds. Before switching off, the page names what will stop. If a build or deployment is running, the switch is refused with its name, because nobody would finish or check it.

## Upgrade

Only explicit choices are stored. Without one, a plugin is on if `InUse` finds its environment file or its own records. So an existing installation keeps what it uses, one with only GitLab loses build and delivery buttons, and a new plugin such as Jira starts off. Git hosts are always on by default, because a new installation needs an entry point. A server test covers each case.

## Page

Plain ES modules without a build step are enough: the page is about 240 KB of plain scripts, the security policy already allows scripts from the server, and a module can call the existing global functions, so files can move one at a time. A framework would mean rewriting everything first.

The shell reads `GET /api/plugins` and imports the modules that are on. A module registers its parts: navigation entries with routes, Product and Feature tabs, Integration panels, and forms with fields, option lists and value conversion. This replaces about 60 `typeof x === 'function'` checks and the route list repeated in three places. Settings gets one list of plugins: switch, state, last error, own fields and connections.

Each tab loads its own data when opened. A plugin's collections leave `/api/ui-state` when it moves. On a measured installation that response is 1.34 MB, and 88% of it is `git_observations`.

**Feature page.** The first tab is "Why": goal and problem, decisions with reason, author and date, constraints and discoveries, open questions, then linked merge requests and commits. Handoff and issues follow. Plugin tabs, such as Delivery graph and Workers, come after it. A Feature without decisions says so: "No decision is recorded for this Feature", never an empty block. Today the page opens on Delivery graph and the decisions are on the last tab.

## Can RCP answer "why is this code like this" today?

| Start from | Today | Missing | Size, lines |
| --- | --- | --- | --- |
| Merge request, commit | GitLab only: `list_commits` gives the Feature, then `resume` gives decisions | One lookup from SHA or merge request to decisions | 350 |
| Same, GitHub | Only commits and pull requests recorded on an Integration | History reader | 500 |
| File | Nothing: a path finds no Feature | `git blame` in the agent's checkout gives the SHA, then the same lookup; no storage needed | 100 |
| Decision | Reason is required | Rejected options, what it replaces, who confirmed it, link to the change | 250 |

## Order

Every PR works alone; steps 1 to 4 are one PR each. Sizes are estimates in changed lines with tests.

1. **Feature page opens on "Why"** (300), including the plain message when no decision is recorded. It needs no plugin.
2. **Contract, switch, job runner, Settings list; `jenkins` moves as proof** (1,400). It is small and read-only, yet has a connection, secret, job, commands and page part.
3. **`builds`, `delivery`** (1,500). First only described by the contract and switched; code moves to its own package when next edited. A GitLab-only installation loses the extra buttons here.
4. **"Why" lookup and decision fields** (700): rejected options, what the decision replaces, who confirmed it, link to the change.
5. **Git hosts**, one PR each: `github` and `gitlab` with data loaded per tab (1,200), GitHub history (500), `forgejo` and `gitea` as one client (900), `bitbucket` Cloud (800). The new hosts are read-only: branches, merge requests, commits, checks.
6. **Remaining plugins**, two or three per PR (600 to 800 each). `candidate-dev` goes last: it is about 10,800 lines tied to workers and delivery.

`jira` runs in parallel in its own session and needs only step 2.

## What Jira needs from step 2

One `jira` value with a connection kind (name, URL, cloud or server, email, token and CA references), one job, one guide paragraph and one page module that adds source, date and error to the core "Jira issues" tab. It uses the shared connection store and grants, so it needs no `jira_connections` collection. It writes issue title and status through the core function, which keeps the merge rules.
