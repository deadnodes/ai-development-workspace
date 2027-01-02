package gitea

import "releasecontrol/internal/agentguide"

func guide(kind, title string) agentguide.ToolEntry {
	action := "create_" + kind + "_connection"
	return agentguide.ToolEntry{
		Name: action, Kind: "execute_action", Area: "delivery",
		Purpose: "Register a read-only " + title + " API connection.",
		When:    "Use with a mounted token file that has read:user and read:repository, and an optional custom CA PEM; pass references only.",
		Inputs: []agentguide.Field{
			{Name: "action", Type: "string", Required: true, Meaning: "Exact action name"},
			{Name: "actor", Type: "string", Meaning: "Attribution"},
			{Name: "product_id", Type: "string", Meaning: "Optional Product; creates its initial grant"},
			{Name: "data", Type: "object", Required: true, Meaning: "Action fields"},
			{Name: "name", Type: "string", Required: true, Meaning: "Connection label"},
			{Name: "base_url", Type: "string", Required: true, Meaning: "HTTPS base URL without /api/v1"},
			{Name: "token_ref", Type: "string", Required: true, Meaning: "file: reference under RCP_SECRET_DIR; token needs read:user and read:repository"},
			{Name: "ca_ref", Type: "string", Meaning: "Optional file: CA PEM reference"},
		},
		Output:    "Instance " + title + " connection; grants and imports are separate commands.",
		Errors:    []agentguide.ErrorInfo{{Code: "VALIDATION", Meaning: "Requires a name, safe HTTPS base URL and file references; never pass secret contents."}},
		Example:   `{"action":"` + action + `","data":{"name":"` + title + `","base_url":"https://git.example","token_ref":"file:/run/secrets/git-token"}}`,
		Related:   []string{"grant_connection", "import_repository"},
		Authority: "Stores secret references only; supports read-only repository and merge request snapshots, but no write operations.",
	}
}
