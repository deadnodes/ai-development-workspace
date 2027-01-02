package github

import (
	"net/url"
	"regexp"
	"strings"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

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
	u, err := url.Parse(in.APIURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", delivery.Connection{}, plugin.Invalid("api_url must be an HTTPS API origin/base")
	}
	if in.RegistryCredentialRef != "" {
		return "", delivery.Connection{}, plugin.Invalid("permanent registry credentials are not supported; use the correlated Actions report")
	}
	return in.Name, delivery.Connection{AppID: in.AppID, InstallationID: in.InstallationID, PrivateKeyRef: in.PrivateKeyRef, Owner: in.Owner, APIURL: strings.TrimRight(in.APIURL, "/")}, nil
}

func New(client delivery.GitHost) plugin.Plugin {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	connection := plugin.ConnectionKind{
		Kind: "github", Title: "GitHub", Action: "create_github_connection", Config: Config,
		Git: &plugin.GitRules{
			ValidName: func(c delivery.Connection, name string) bool {
				return repositoryName.MatchString(name) && strings.EqualFold(strings.Split(name, "/")[0], c.Owner)
			},
			WebURL: func(_ delivery.Connection, name, _ string) string { return "https://github.com/" + name },
		},
		Fields: []plugin.Field{{Name: "name", Label: "Name", Required: true}, {Name: "app_id", Label: "App ID", Type: "number", Required: true}, {Name: "installation_id", Label: "Installation ID", Type: "number", Required: true}, {Name: "owner", Label: "Owner", Required: true}, {Name: "private_key_ref", Label: "Private key reference", Required: true}, {Name: "api_url", Label: "API URL"}, {Name: "registry_credential_ref", Label: "Registry credential reference"}},
	}
	connection.Client = plugin.GitClient(client)
	return plugin.Plugin{
		ID: "github", Title: "GitHub", About: "GitHub repository, branch and pull request observations.", InUse: func(*domain.State) bool { return true }, Busy: plugin.BusyGitHost("github"),
		Connections: []plugin.ConnectionKind{connection},
		Actions:     []plugin.Action{{Name: "create_github_connection", Scope: "", Required: []string{"name", "app_id", "installation_id", "private_key_ref", "owner"}, Properties: map[string]any{"app_id": map[string]any{"type": "integer"}, "installation_id": map[string]any{"type": "integer"}, "private_key_ref": str(), "owner": str(), "api_url": str(), "registry_credential_ref": str()}, Guide: guide, MutableCollections: []string{"github_connections"}, AppendCollections: []string{"connection_grants", "events"}}},
	}
}
