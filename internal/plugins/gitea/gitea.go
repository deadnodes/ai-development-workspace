package gitea

import (
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// fileRef also accepts an absolute path of the server's platform, such as file:C:\rcp\token.
func fileRef(ref string) bool {
	path, ok := strings.CutPrefix(ref, "file:")
	return ok && len(path) > 1 && (strings.HasPrefix(path, "/") || filepath.IsAbs(path)) && !strings.ContainsAny(path, "\r\n")
}

func config(kind string, data map[string]any) (string, delivery.Connection, error) {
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
	if strings.TrimSpace(in.Name) == "" || !fileRef(in.TokenRef) || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/api/v1") {
		return "", delivery.Connection{}, plugin.Invalid("name, HTTPS base_url without /api/v1 and file:/run/secrets token_ref required")
	}
	if in.CARef != "" && !fileRef(in.CARef) {
		return "", delivery.Connection{}, plugin.Invalid("ca_ref must reference a PEM file under RCP_SECRET_DIR")
	}
	return in.Name, delivery.Connection{ProviderKind: kind, APIURL: strings.TrimRight(in.BaseURL, "/"), TokenRef: in.TokenRef, CARef: in.CARef}, nil
}

func New(client delivery.GitHost) plugin.Plugin { return build("gitea", "Gitea", client) }

func NewForgejo(client delivery.GitHost) plugin.Plugin { return build("forgejo", "Forgejo", client) }

func build(kind, title string, client delivery.GitHost) plugin.Plugin {
	str := func() map[string]any { return map[string]any{"type": "string"} }
	action := "create_" + kind + "_connection"
	connection := plugin.ConnectionKind{
		Kind: kind, Title: title, Action: action,
		Config: func(data map[string]any) (string, delivery.Connection, error) { return config(kind, data) },
		Git: &plugin.GitRules{
			ValidName: func(_ delivery.Connection, name string) bool { return repositoryName.MatchString(name) },
			WebURL: func(c delivery.Connection, name, discovered string) string {
				if discovered != "" {
					return discovered
				}
				return strings.TrimRight(c.APIURL, "/") + "/" + name
			},
		},
		Fields: []plugin.Field{
			{Name: "name", Label: "Name", Required: true},
			{Name: "base_url", Label: "Base URL", Required: true, Hint: "HTTPS base URL without /api/v1"},
			{Name: "token_ref", Label: "Token reference", Required: true, Hint: "Token needs read:user and read:repository"},
			{Name: "ca_ref", Label: "CA reference", Hint: "Optional CA PEM file reference"},
		},
	}
	connection.Client = plugin.GitClient(client)
	about := "Read-only " + title + " repository, branch, merge request and commit status observations."
	if kind == "forgejo" {
		about += " Forgejo builds are configured separately."
	}
	return plugin.Plugin{
		ID: kind, Title: title, About: about,
		InUse: func(st *domain.State) bool {
			for _, c := range st.GitHubConnections {
				if c.Config.Kind() == kind {
					return true
				}
			}
			return false
		},
		Busy:        plugin.BusyGitHost(kind),
		Connections: []plugin.ConnectionKind{connection},
		Actions: []plugin.Action{{
			Name: action, Scope: "", Required: []string{"name", "base_url", "token_ref"},
			Properties: map[string]any{"base_url": str(), "token_ref": str(), "ca_ref": str()},
			Guide:      guide(kind, title), MutableCollections: []string{"github_connections"}, AppendCollections: []string{"connection_grants", "events"},
		}},
	}
}
