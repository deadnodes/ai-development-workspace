# Reading Jira issues

RCP can read an issue's title and status. It does not write to Jira, change a Feature's lifecycle, or change the agent's issue role. The connection and its settings do not exist yet, so a running server never calls Jira today.

Jira Cloud reads with `POST /rest/api/3/issue/bulkfetch`. This POST only reads: it asks for many issues in one request. A scoped Cloud token needs `read:jira-work` and the base URL `https://api.atlassian.com/ex/jira/{cloudId}`. A classic token has the rights of its account, so use a service account that can only browse the needed projects. Jira Server uses a personal access token of an account with those browse rights.

An agent-supplied title or status belongs to the agent. Set `status_source: "jira"` without `status` to hand the current status to RCP; `title_source: "jira"` works the same way. RCP keeps the current value until Jira answers. Empty values are eligible for reading. Planned and active Features are read again after an hour. Completed Features are read once successfully; errors are retried after 24 hours. Archived Features are never read. Statuses written by agents can grow old because RCP does not replace agent-owned values.
