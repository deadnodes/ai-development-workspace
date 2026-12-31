# Connect a project to the Control Plane

For direct SQLite stdio without a running server or credentials, see [Standalone MCP setup](STANDALONE.md#on-demand-mcp-for-codex-and-claude).

## Agent setup in one pass

Check Go 1.24+, Node.js, Git, tmux, Codex CLI and Claude Code. Build with
`make build` (or `GOCACHE=/private/tmp/rcp-gocache go build -o bin/release-control ./cmd/server`).
For a protected service, run `./bin/release-control login --url https://CONTROL_HOST --profile default`
and have the owner approve the browser sign-in. Then run
`./bin/release-control connect --url https://CONTROL_HOST --workspace /PATH/TO/PROJECT --product-id PRODUCT_ID --harness both`
and `./bin/release-control doctor --url https://CONTROL_HOST --profile default --product-id PRODUCT_ID --workspace /PATH/TO/PROJECT`.

Connect writes `.codex/`, `.claude/`, `.mcp.json` and `~/.config/release-control`. An agent sandbox (Codex `workspace-write`) denies writes to `.codex/`; ask the owner to approve running this one command outside the sandbox.

Orchestrators driven by `codex exec` or `codex -a never` need `--token-env NAME --codex-auto-approve`: Codex then connects to `/mcp` directly with `bearer_token_env_var`. Codex ignores auto-approval for stdio MCP servers, so a `--profile` (stdio proxy) connection works only in interactive sessions.
Restart the agent to load MCP tools, then call `get_project_context` and
`get_tool_guide`. Configure the optional supervisor on its orchestrator host using
[SUPERVISOR.md](SUPERVISOR.md).

Owner prompt: “Build and connect this project to Release Control Plane using the repository instructions, verify the connection, and load the project context.”

Service installation maintenance: [updates, daily checks, backups and rollback](UPDATES.md).

Run once in the project that agents will edit:

```sh
./bin/release-control connect \
  --url http://127.0.0.1:8090 \
  --workspace /absolute/path/to/project \
  --product-id PRODUCT_ID \
  --harness both
```

The `connect` command does not start a server or open a database. The server must already be running. Without `--product-id`, automatic selection uses only the existing bounded MCP `get_state {"limit":2}` query. It requires exactly one valid Product, Product scope with no foreign parents, a present `has_more:false` and consistent count/cursor metadata. Unavailable, ambiguous or malformed discovery requires an explicit Product ID; there is no `/api/state` fallback. The installer checks `/api/agent-kit`, validates all six built-in skill names, frontmatter and content checksums, then checks the selected Product's scoped context identity before any file writes. Explicit Product selection skips listing and retains the 2-MiB scoped context response limit. Duplicate JSON fields and invalid encoding in discovery or context are refused before installation.

## Sign in an independent agent

For an OIDC-protected remote server, first enroll a separate agent:

```sh
/absolute/path/to/release-control login \
  --url https://control.example.test \
  --profile default --name "Codex workstation" \
  --products PRODUCT_ID --scope "read write"

/absolute/path/to/release-control connect \
  --url https://control.example.test \
  --workspace /absolute/path/to/project \
  --product-id PRODUCT_ID --profile default
```

Open the displayed verification URL, sign in through your identity provider,
check the short code, name, Product grants and permissions, and explicitly approve
that agent. The CLI waits for approval and saves an independent persistent agent
credential. Browser logout or expiry does not terminate an approved agent; revoke
it from **Your account → Independent agents** when access should end. Add `deploy`
to the requested scope only when the agent needs deployment permission and your
account is allowed to grant it.

If the server rejects a local program request with 401, the program shows the
server's sign-in or access reason and command when available. After the owner
signs in again, the same saved agent key can work on the next MCP call.

Login and connect never print or write the token to project configuration. The
local `token` subcommand emits the saved credential on stdout for the hook process;
it does not log or persist that value. The token is encrypted
with AES-GCM in a profile bound to the exact server URL, under
`~/.release-control/`. The directory is private (`0700`); encrypted profiles and
the independent per-user encryption key are `0600` files. Symlinks and insecure
permissions are rejected. Keep that directory outside repositories and backups
shared with other users. Encryption protects copied credential records; someone
who can read both the key and records as your OS user can decrypt them.

The generated Codex and Claude entries launch the absolute `release-control` executable
with `mcp --url … --profile …` when using a saved profile. Both subprocesses load
their credential on every start and use stdio MCP with authenticated Streamable HTTP.
This works after restarting Codex and does not depend on its inherited shell
environment or an active human login. Keep the executable at its installed path,
or pass `connect --executable /absolute/path/to/release-control` for a permanent
installation. Re-run `login` with the same profile to replace a revoked credential.
Remote authentication requires HTTPS; HTTP is accepted only for explicit
loopback URLs (`localhost`, `127.0.0.1`, `::1`).

For an existing environment-managed token, the explicit alternative is:

```sh
./bin/release-control connect \
  --url https://control.example.test \
  --workspace /absolute/path/to/project \
  --product-id PRODUCT_ID --token-env RC_TOKEN
```

`RC_TOKEN` must already be set. This mode saves only the environment variable name
and generates a stdio entry; the MCP process and hook must inherit that variable.
Do not combine `--token-env` and `--profile`, and avoid raw credentials in URLs or
shell arguments. Without either flag, `connect` uses the saved default profile
when present and otherwise connects to a local server without a credential.

## Installed files

| File | Purpose |
| --- | --- |
| `.codex/config.toml` | Project-scoped MCP entry that launches the credential-loading stdio subprocess. |
| `.agents/skills/rcp-handoff/SKILL.md` | Canonical handoff/checkpoint skill for project agents. |
| `.agents/skills/rcp-delivery/SKILL.md` | Distinct Feature-delivery skill preserving repository adoption and existing execution policy. |
| `.claude/skills/rcp-handoff/SKILL.md` | The same canonical handoff skill for the project skill directory. |
| `.claude/skills/rcp-delivery/SKILL.md` | The same canonical delivery skill for the project skill directory. |
| `.agents/skills/rcp-execution/SKILL.md` | Fenced execution protocol. |
| `.claude/skills/rcp-execution/SKILL.md` | The same canonical execution skill for Claude Code. |
| `.agents/skills/rcp-orchestrator/SKILL.md` | RCP execution-group, supervisor and worker coordination mechanics. |
| `.claude/skills/rcp-orchestrator/SKILL.md` | The same canonical orchestrator mechanics for Claude Code. |
| `.agents/skills/rcp-worker/SKILL.md` | RCP Integration progress and handoff mechanics for assigned workers. |
| `.claude/skills/rcp-worker/SKILL.md` | The same canonical worker mechanics for Claude Code. |
| `.agents/skills/rcp-owner-questions/SKILL.md` | RCP owner question queue protocol. |
| `.claude/skills/rcp-owner-questions/SKILL.md` | The same canonical owner question protocol for Claude Code. |
| `.mcp.json` | Project-scoped Claude Code stdio MCP server entry. |
| `.claude/settings.json` | Merged Claude Code `Stop` hook configuration. |
| `AGENTS.md` | Managed block binding this project to the Product and instructing agents to resume, record progress, and hand off. |
| `CLAUDE.md` | The same managed binding and role instructions when Claude is selected. |
| `.release-control.json` | Binding: base URL, Product ID, MCP server name and optional credential profile or token environment reference. |

`--harness` accepts `codex`, `claude`, or `both` (default). Skills are installed for both harnesses. The installer also writes `~/.config/release-control/turn-end-PRODUCT_ID.json` with mode 0600 and installs the shared hook under `~/.local/share/release-control/hooks/`. The hook config stores a profile, environment-variable name, or token-file reference, never the credential value. Codex always prints the exact `notify = [...]` line; pass `--codex-notify` to merge it into the project's `.codex/config.toml`. Existing unrelated TOML/JSON keys, hooks and AGENTS.md content are preserved. An unmanaged raw skill may be adopted only when its bytes exactly match the incoming canonical snapshot; differing user content refuses the entire installation. Conflicting unmanaged MCP entries, malformed configuration and symlinked installation paths are refused. Project and hook writes roll back on ordinary failures; this is not a multi-file crash transaction.

`--harness codex` skips Claude MCP/settings changes; `--harness claude` skips Codex MCP changes. `--codex-notify` is optional. The installer does not change global harness configuration, trust settings or global skills. Review project-local changes with Git before committing them. Binding files contain no token value but may contain a private server URL or Product ID; decide whether they belong in that repository.

On orchestrator hosts running Codex with `-a never`, connect with
`--harness both --codex-notify --codex-auto-approve --profile default`.
`--codex-auto-approve` sets `default_tools_approval_mode = "approve"` in the
managed MCP entry so Codex can call MCP tools. Codex notify does not inherit
environment variables, so use a saved profile for its turn-end hook;
`--token-env` is unsuitable for Codex notify.

## Activate in Codex

Trust the project through Codex's normal trust flow, then **start a new chat or reload MCP configuration**. This command does not retroactively attach tools to an already-running chat.

Each independent Git repository is a project scope. If a workspace contains nested independent repositories, run `connect` for each repository where Codex should load the MCP entry and workflow skills; a connection at the parent directory may not be inherited across repository boundaries.

Once connected, agents should discover the Product, resume the relevant Feature/Integration before editing, record decisions and verification as they work, use `rcp-handoff` for checkpoints/pause/transfer, and use `rcp-delivery` to inspect or deliver a Feature within its existing repository adoption, human approval and execution boundaries. The metastore remains authoritative; the installed files are connection instructions, not a replacement state file.


Automatic discovery uses a separate same-origin HTTP client with no redirects,
reconnect retries or standalone SSE and a 15-second context/HTTP timeout. Its
complete response body is capped at 128 KiB for every status/content type,
including errors and unknown/chunked lengths; an individual SSE event has the
same cap. Oversize is an error, not silent truncation. Raw SSE message JSON is
validated before SDK decoding can overwrite duplicate fields; supported framing
includes multiline data, LF/CRLF/bare CR, an initial BOM, comments and EOF.
The service exposes bundled skills via `get_agent_skill` and fixed MCP
resources with SHA-256 metadata. Public snapshot repository/commit/path/checksum
provenance is tracked in `internal/agentguide/skills/provenance.json`.

### Publish and load product role skills

Run `release-control skill push --product P --dir DIR --url URL` (or set `RCP_URL`).
The directory contains `SKILL.md` with `name` and `description` in YAML frontmatter;
other regular UTF-8 files are uploaded as attachments by relative path. Add
`--dry-run` to validate locally without contacting RCP. Use an owner or admin
credential (`--profile` or `--token-env`); the default profile is tried otherwise.
RCP does not seed any product skills.

The Product owner sets `orchestrator_skill` and `worker_skill` through
`set_product_agent_roles`. `connect` prints each exact role's
`get_agent_skill(name="SKILL", product_id="P")` call and puts it in the managed
instructions. Run `connect` again to update the snippets after role changes, or
look up the current assignment in `get_project_context` or `get_agent_kit`.
Agents load only their role skill and write its included files to the paths
specified by its Markdown, within the authorized workspace. `connect` does not
install or execute product skill attachments.
