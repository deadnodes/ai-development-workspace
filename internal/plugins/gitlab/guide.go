package gitlab

import "releasecontrol/internal/agentguide"

var connectionGuide = agentguide.ToolEntry{
	Name: "create_gitlab_connection", Kind: "execute_action", Area: "delivery",
	Purpose:   "Register a read-only GitLab API v4 connection.",
	When:      "Use with a mounted token file and optional custom CA PEM; pass references only.",
	Inputs:    []agentguide.Field{{Name: "action", Type: "string", Required: true, Meaning: "Exact action name"}, {Name: "actor", Type: "string", Required: false, Meaning: "Attribution"}, {Name: "product_id", Type: "string", Required: false, Meaning: "Optional Product; creates its initial grant"}, {Name: "data", Type: "object", Required: true, Meaning: "Action fields"}, {Name: "name", Type: "string", Required: true, Meaning: "Connection label"}, {Name: "base_url", Type: "string", Required: true, Meaning: "GitLab HTTPS base URL"}, {Name: "token_ref", Type: "string", Required: true, Meaning: "file: reference under RCP_SECRET_DIR"}, {Name: "ca_ref", Type: "string", Required: false, Meaning: "Optional file: CA PEM reference"}},
	Output:    "Instance GitLab connection; grants and imports are separate commands.",
	Errors:    []agentguide.ErrorInfo{{Code: "VALIDATION", Meaning: "Requires a name, safe HTTPS base URL and file references; never pass secret contents."}},
	Example:   `{"action":"create_gitlab_connection","data":{"name":"GitLab","base_url":"https://gitlab.example","token_ref":"file:/run/secrets/gitlab-token"}}`,
	Related:   []string{"grant_connection", "import_repository"},
	Authority: "Stores secret references only; supports read-only repository observations and does not enable MR snapshots or write operations.",
}
