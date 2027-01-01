package gitlab

import (
	"net/url"
	"regexp"
	"strings"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)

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
	u, err := url.Parse(in.BaseURL)
	if strings.TrimSpace(in.Name) == "" || !strings.HasPrefix(in.TokenRef, "file:/") || !plugin.SecretRef(in.TokenRef) || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", delivery.Connection{}, plugin.Invalid("name, HTTPS base_url and file:/run/secrets token_ref required")
	}
	if in.CARef != "" && !strings.HasPrefix(in.CARef, "file:/") {
		return "", delivery.Connection{}, plugin.Invalid("ca_ref must reference a PEM file under RCP_SECRET_DIR")
	}
	return in.Name, delivery.Connection{ProviderKind: "gitlab", APIURL: strings.TrimRight(in.BaseURL, "/"), TokenRef: in.TokenRef, CARef: in.CARef}, nil
}

func New(client delivery.GitHost) plugin.Plugin {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	connection := plugin.ConnectionKind{
		Kind: "gitlab", Title: "GitLab", Action: "create_gitlab_connection", Config: Config,
		Git: &plugin.GitRules{
			ValidName: func(_ delivery.Connection, name string) bool { return repositoryName.MatchString(name) },
			WebURL: func(c delivery.Connection, name, discovered string) string {
				if discovered != "" {
					return discovered
				}
				return strings.TrimRight(c.APIURL, "/") + "/" + name
			},
			MergeRequestRows: true,
		},
		Fields: []plugin.Field{{Name: "name", Label: "Name", Required: true}, {Name: "base_url", Label: "Base URL", Required: true}, {Name: "token_ref", Label: "Token reference", Required: true}, {Name: "ca_ref", Label: "CA reference"}},
	}
	connection.Client = plugin.GitClient(client)
	return plugin.Plugin{
		ID: "gitlab", Title: "GitLab", About: "Read-only GitLab repository, branch and merge request observations.", InUse: func(*domain.State) bool { return true }, Busy: plugin.BusyGitHost("gitlab"),
		Connections: []plugin.ConnectionKind{connection},
		Actions:     []plugin.Action{{Name: "create_gitlab_connection", Scope: "", Required: []string{"name", "base_url", "token_ref"}, Properties: map[string]any{"base_url": str(), "token_ref": str(), "ca_ref": str()}, Guide: guide, MutableCollections: []string{"github_connections"}, AppendCollections: []string{"connection_grants", "events"}}},
	}
}
