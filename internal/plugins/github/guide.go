package github

import "releasecontrol/internal/agentguide"

var connectionGuide = agentguide.ToolEntry{
	Name: "create_github_connection", Kind: "execute_action", Area: "delivery",
	Purpose:   "Register a GitHub App installation reference for provider operations.",
	When:      "Use after creating the GitHub App and installation; pass a secret reference, never the private key value.",
	Inputs:    []agentguide.Field{{Name: "action", Type: "string", Required: true, Meaning: "Exact action name"}, {Name: "actor", Type: "string", Required: false, Meaning: "Attribution"}, {Name: "product_id", Type: "string", Required: false, Meaning: "Optional Product; creates its initial grant when supplied"}, {Name: "data", Type: "object", Required: true, Meaning: "Action fields"}, {Name: "name", Type: "string", Required: true, Meaning: "Connection label"}, {Name: "app_id", Type: "integer", Required: true, Meaning: "Positive GitHub App ID"}, {Name: "installation_id", Type: "integer", Required: true, Meaning: "Positive installation ID"}, {Name: "owner", Type: "string", Required: true, Meaning: "GitHub owner"}, {Name: "private_key_ref", Type: "string", Required: true, Meaning: "env: or file: secret reference"}, {Name: "api_url", Type: "string", Required: false, Meaning: "HTTPS API origin/base; defaults to api.github.com"}, {Name: "registry_credential_ref", Type: "string", Required: false, Meaning: "Rejected; permanent registry credentials are unsupported"}},
	Output:    "Instance GitHubConnection record; optional Product grant is recorded separately.",
	Errors:    []agentguide.ErrorInfo{{Code: "VALIDATION", Meaning: "Messages include 'name, app_id, installation_id, owner and env:/file: private_key_ref required', 'api_url must be an HTTPS API origin/base', and 'permanent registry credentials are not supported; use the correlated Actions report'; fix configuration and never pass secret material."}, {Code: "NOT_FOUND", Meaning: "Optional Product ID is unknown; verify scope."}},
	Example:   `{"action":"create_github_connection","data":{"name":"GitHub","app_id":123,"installation_id":456,"owner":"team","private_key_ref":"file:/run/secrets/github.pem"}}`,
	Related:   []string{"grant_connection", "import_repository", "configure_component"},
	Authority: "Registers a secret reference only; does not validate credentials, grant another Product access, or run provider operations.",
}
