// Package gitlab registers GitLab as a read-only git host.
package gitlab

import (
	"regexp"
	"strings"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

// Projects may sit in nested groups.
var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)

// Config validates the create command.
func Config(data map[string]any) (string, delivery.Connection, error) {
	var in struct {
		Name     string `json:"name"`
		BaseURL  string `json:"base_url"`
		TokenRef string `json:"token_ref"`
		CARef    string `json:"ca_ref"`
	}
	if err := plugin.Decode(data, &in); err != nil {
		return "", delivery.Connection{}, err
	}
	if strings.TrimSpace(in.Name) == "" || !strings.HasPrefix(in.TokenRef, "file:/") || !plugin.SecretRef(in.TokenRef) || !plugin.HTTPSBase(in.BaseURL) {
		return "", delivery.Connection{}, plugin.Invalid("name, HTTPS base_url and file:/run/secrets token_ref required")
	}
	if in.CARef != "" && !strings.HasPrefix(in.CARef, "file:/") {
		return "", delivery.Connection{}, plugin.Invalid("ca_ref must reference a PEM file under RCP_SECRET_DIR")
	}
	return in.Name, delivery.Connection{ProviderKind: "gitlab", APIURL: strings.TrimRight(in.BaseURL, "/"), TokenRef: in.TokenRef, CARef: in.CARef}, nil
}

func New(client delivery.GitHost) plugin.Plugin {
	str := map[string]any{"type": "string"}
	connection := plugin.ConnectionKind{
		Kind: "gitlab", Title: "GitLab", Action: "create_gitlab_connection", Config: Config,
		Fields: []plugin.Field{
			{Name: "name", Label: "Name", Required: true},
			{Name: "base_url", Label: "Base URL", Required: true, Hint: "HTTPS"},
			{Name: "token_ref", Label: "Token reference", Required: true, Hint: "file:/run/secrets/..."},
			{Name: "ca_ref", Label: "CA reference", Hint: "Optional PEM file"},
		},
		Git: &plugin.GitRules{
			Repository: func(_ delivery.Connection, name string) bool { return repositoryName.MatchString(name) },
			WebURL: func(c delivery.Connection, name, discovered string) string {
				if discovered != "" {
					return discovered
				}
				return strings.TrimRight(c.APIURL, "/") + "/" + name
			},
		},
	}
	if client != nil {
		connection.Client = client
	}
	return plugin.Plugin{
		ID: "gitlab", Title: "GitLab", About: "Read-only repositories, merge requests and pipelines.",
		InUse:       func(*domain.State) bool { return true },
		Busy:        plugin.GitHostBusy("gitlab"),
		Connections: []plugin.ConnectionKind{connection},
		Actions: []plugin.Action{{
			Name: "create_gitlab_connection", Required: []string{"name", "base_url", "token_ref"},
			Properties: map[string]any{"base_url": str, "token_ref": str, "ca_ref": str},
			Guide:      connectionGuide, MutableCollections: []string{"github_connections"}, AppendCollections: []string{"connection_grants", "events"},
		}},
	}
}
