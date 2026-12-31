# Reading Jira issues

RCP stores issue keys. The optional Jira plugin reads titles and statuses for Features in Products with a granted Jira connection; RCP never writes to Jira, changes a Feature's lifecycle, or changes the agent's issue role. With no connection or with the plugin off, no Jira request is made and stored values stay; an answer that arrives after the plugin is switched off or the grant is removed is dropped. For other Jira work use your own Jira tools.

When the plugin is on for a Product, the Feature's Jira issues tab shows each value's source, the last Jira read time and any read error.

Create a connection in Settings or with `create_jira_connection`, then grant it to a Product with `grant_connection`. Use one Jira connection per Product. Provide `name`, HTTPS `base_url`, `kind` (`cloud` or `server`), and `token_ref` (`file:/run/secrets/...` or `env:RCP_JIRA_...`); `ca_ref` is an optional absolute PEM file reference. Cloud also needs `email_ref` as `env:RCP_JIRA_EMAIL`, `env:JIRA_EMAIL`, or an absolute `file:` reference. Jira Server does not use email. Create an instance connection as an administrator; the command may include `product_id` for its first grant.

Jira Cloud reads with `POST /rest/api/3/issue/bulkfetch`, a read-only bulk request. A scoped Cloud token needs `read:jira-work` and the base URL `https://api.atlassian.com/ex/jira/{cloudId}`. A classic token uses the site URL, such as `https://jira.example.com`, and has all rights of its account; use a service account that can only browse the needed projects. Jira Server reads with `GET /rest/api/2/search` using a personal access token of an account with browse rights. Connection tests use read-only GET requests. A pass runs every minute by default (`RCP_JIRA_POLL_INTERVAL=0` disables it; a nonzero value must be at least 30 seconds). It reads at most 100 due keys per connection. A failed connection does not stop another; it pauses for five minutes, keeps its error visible to the administrator in Settings and in `list_plugins`, and retries immediately after its configuration changes.

For Cloud, set `RCP_JIRA_EMAIL` and `RCP_JIRA_TOKEN` in the server environment, then create the connection:

```json
{"action":"create_jira_connection","data":{"name":"Issues","base_url":"https://jira.example.com","kind":"cloud","email_ref":"env:RCP_JIRA_EMAIL","token_ref":"env:RCP_JIRA_TOKEN"}}
```

An agent-supplied title or status belongs to the agent. Set `status_source: "jira"` without `status` to hand the current status to RCP; `title_source: "jira"` works the same way. RCP keeps the current value until Jira answers. Empty values are eligible for reading. Planned and active Features are read again after an hour. Completed Features are read once successfully; errors are retried after 24 hours. Archived Features are never read. Statuses written by agents can grow old because RCP does not replace agent-owned values.
