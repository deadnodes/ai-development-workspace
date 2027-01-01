// Package github registers GitHub as a git host.
package github

import (
	"regexp"
	"strings"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// Config validates the create command. The provider kind stays empty: running
// operations compare stored configs exactly.
func Config(data map[string]any) (string, delivery.Connection, error) {
	var in struct {
		Name                  string `json:"name"`
		AppID                 int64  `json:"app_id"`
		InstallationID        int64  `json:"installation_id"`
		PrivateKeyRef         string `json:"private_key_ref"`
		Owner                 string `json:"owner"`
		APIURL                string `json:"api_url"`
		RegistryCredentialRef string `json:"registry_credential_ref"`
	}
	if err := plugin.Decode(data, &in); err != nil {
		return "", delivery.Connection{}, err
	}
	if strings.TrimSpace(in.Name) == "" || in.AppID <= 0 || in.InstallationID <= 0 || in.Owner == "" || !plugin.SecretRef(in.PrivateKeyRef) {
		return "", delivery.Connection{}, plugin.Invalid("name, app_id, installation_id, owner and env:/file: private_key_ref required")
	}
	if in.APIURL == "" {
		in.APIURL = "https://api.github.com"
	}
	if !plugin.HTTPSBase(in.APIURL) {
		return "", delivery.Connection{}, plugin.Invalid("api_url must be an HTTPS API origin/base")
	}
	if in.RegistryCredentialRef != "" {
		return "", delivery.Connection{}, plugin.Invalid("permanent registry credentials are not supported; use the correlated Actions report")
	}
	return in.Name, delivery.Connection{AppID: in.AppID, InstallationID: in.InstallationID, PrivateKeyRef: in.PrivateKeyRef, Owner: in.Owner, APIURL: strings.TrimRight(in.APIURL, "/")}, nil
}

// New describes the plugin. Its client is the default host client that core
// was built with, because candidate Dev code still uses that one directly.
func New() plugin.Plugin {
	str, integer := map[string]any{"type": "string"}, map[string]any{"type": "integer"}
	return plugin.Plugin{
		ID: "github", Title: "GitHub", About: "Repositories, pull requests, builds and GitOps through a GitHub App.",
		InUse: func(*domain.State) bool { return true },
		Busy:  plugin.GitHostBusy(delivery.DefaultHostKind),
		Connections: []plugin.ConnectionKind{{
			Kind: delivery.DefaultHostKind, Title: "GitHub", Action: "create_github_connection", Config: Config,
			Fields: []plugin.Field{
				{Name: "name", Label: "Name", Required: true},
				{Name: "app_id", Label: "App ID", Type: "integer", Required: true},
				{Name: "installation_id", Label: "Installation ID", Type: "integer", Required: true},
				{Name: "owner", Label: "Owner", Required: true, Hint: "User or organization of the installation"},
				{Name: "private_key_ref", Label: "Private key reference", Required: true, Hint: "env:VARIABLE_NAME or file:/absolute/path"},
				{Name: "api_url", Label: "API URL", Hint: "https://api.github.com when empty"},
			},
			Git: &plugin.GitRules{
				Repository: func(c delivery.Connection, name string) bool {
					return repositoryName.MatchString(name) && strings.EqualFold(strings.Split(name, "/")[0], c.Owner)
				},
				WebURL: func(_ delivery.Connection, name, _ string) string { return "https://github.com/" + name },
			},
		}},
		Actions: []plugin.Action{{
			Name: "create_github_connection", Required: []string{"name", "app_id", "installation_id", "private_key_ref", "owner"},
			Properties: map[string]any{"app_id": integer, "installation_id": integer, "private_key_ref": str, "owner": str, "api_url": str, "registry_credential_ref": str},
			Guide:      connectionGuide, MutableCollections: []string{"github_connections"}, AppendCollections: []string{"connection_grants", "events"},
		}},
	}
}
