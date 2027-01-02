package plugins

import (
	"strings"
	"testing"

	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

func TestBuildDeliveryDefaults(t *testing.T) {
	tests := []struct {
		name             string
		config           Config
		state            domain.State
		builds, delivery bool
	}{
		{name: "empty", state: domain.EmptyState()},
		{name: "build file", config: Config{BuildsConfigured: true}, state: domain.EmptyState(), builds: true},
		{name: "finished deployment", state: domain.State{Deployments: []domain.Deployment{{Meta: domain.Meta{ID: "d", ProductID: "p"}, Status: "SUCCEEDED"}}}, builds: true, delivery: true},
		{name: "worker file", config: Config{BuildsConfigured: true}, state: domain.EmptyState(), builds: true},
		{name: "observers", config: Config{DeliveryConfigured: true}, state: domain.EmptyState(), builds: true, delivery: true},
		{name: "github reader", state: domain.State{GitHubConnections: []domain.GitHubConnection{{Meta: domain.Meta{ID: "c"}}}, RegisteredRepositories: []domain.RegisteredRepository{{Meta: domain.Meta{ID: "r"}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			all := plugin.List(All(tt.config))
			b, _ := all.ByID("builds")
			d, _ := all.ByID("delivery")
			if got := all.On(&tt.state, b, ""); got != tt.builds {
				t.Errorf("builds = %v, want %v", got, tt.builds)
			}
			if got := all.On(&tt.state, d, ""); got != tt.delivery {
				t.Errorf("delivery = %v, want %v", got, tt.delivery)
			}
		})
	}
}

func TestGitHostConnectionKinds(t *testing.T) {
	all := plugin.List(Default(Config{}))
	for _, tt := range []struct {
		kind            string
		data            map[string]any
		valid, invalid  string
		web, discovered string
	}{
		{kind: "github", data: map[string]any{"name": "GitHub", "app_id": 1, "installation_id": 2, "owner": "deadnodes", "private_key_ref": "file:/run/secrets/github.pem"}, valid: "Deadnodes/app", invalid: "other/app", web: "https://github.com/Deadnodes/app", discovered: "https://elsewhere.invalid/ignored"},
		{kind: "gitlab", data: map[string]any{"name": "GitLab", "base_url": "https://gitlab.example", "token_ref": "file:/run/secrets/gitlab-token"}, valid: "group/sub/app", invalid: "app", web: "https://gitlab.example/group/sub/app", discovered: "https://gitlab.example/renamed/app"},
		{kind: "gitea", data: map[string]any{"name": "Gitea", "base_url": "https://gitea.example", "token_ref": "file:/run/secrets/gitea-token"}, valid: "owner/app", invalid: "group/sub/app", web: "https://gitea.example/owner/app", discovered: "https://gitea.example/renamed/app"},
		{kind: "forgejo", data: map[string]any{"name": "Forgejo", "base_url": "https://forgejo.example", "token_ref": "file:/run/secrets/forgejo-token"}, valid: "owner/app", invalid: "group/sub/app", web: "https://forgejo.example/owner/app", discovered: "https://forgejo.example/renamed/app"},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			p, ok := all.ByID(tt.kind)
			if !ok || len(p.Connections) != 1 || len(p.Actions) != 1 || p.Connections[0].Git == nil || p.Connections[0].Client != nil {
				t.Fatalf("incomplete nil-client plugin: %+v", p)
			}
			initial := all.On(&domain.State{}, p, "")
			if initial != (tt.kind == "github" || tt.kind == "gitlab") {
				t.Fatalf("unexpected default state: on=%v", initial)
			}
			if tt.kind == "gitea" || tt.kind == "forgejo" {
				own := domain.State{GitHubConnections: []domain.GitHubConnection{{Config: delivery.Connection{ProviderKind: tt.kind}}}}
				otherKind := "gitea"
				if tt.kind == "gitea" {
					otherKind = "forgejo"
				}
				other := domain.State{GitHubConnections: []domain.GitHubConnection{{Config: delivery.Connection{ProviderKind: otherKind}}}}
				if !all.On(&own, p, "") || all.On(&other, p, "") {
					t.Fatal("plugin must turn on only for its own connection")
				}
			}
			name, c, err := p.Connections[0].Config(tt.data)
			if err != nil || name != tt.data["name"] || c.Kind() != tt.kind {
				t.Fatalf("config = %q, %+v, %v", name, c, err)
			}
			if tt.kind == "github" && c.ProviderKind != "" {
				t.Fatalf("GitHub config was normalized: %+v", c)
			}
			rules := p.Connections[0].Git
			if !rules.ValidName(c, tt.valid) || rules.ValidName(c, tt.invalid) {
				t.Fatal("repository name rule")
			}
			if got := rules.WebURL(c, tt.valid, ""); got != tt.web {
				t.Fatalf("default URL = %q", got)
			}
			want := tt.web
			if tt.kind != "github" {
				want = tt.discovered
			}
			if got := rules.WebURL(c, tt.valid, tt.discovered); got != want {
				t.Fatalf("discovered URL = %q", got)
			}
			if _, _, err := p.Connections[0].Config(map[string]any{"unexpected": true}); err == nil || !strings.Contains(err.Error(), "invalid fields") {
				t.Fatalf("strict config error = %v", err)
			}
			if tt.kind == "gitea" || tt.kind == "forgejo" {
				bad := map[string]any{"name": "Host", "base_url": "https://git.example/api/v1", "token_ref": "file:/run/secrets/token"}
				if _, _, err := p.Connections[0].Config(bad); err == nil {
					t.Fatal("base_url with /api/v1 accepted")
				}
			}
		})
	}
}

func TestGitHostGuidesKeepRequiredFields(t *testing.T) {
	var entries []agentguide.ToolEntry
	for _, p := range Default(Config{}) {
		for _, action := range p.Actions {
			entries = append(entries, action.Guide)
		}
	}
	guide := agentguide.RegistryWith(entries)
	for _, tt := range []struct {
		name, field, typ string
	}{
		{name: "create_github_connection", field: "app_id", typ: "integer"},
		{name: "create_gitlab_connection", field: "token_ref", typ: "string"},
		{name: "create_gitea_connection", field: "token_ref", typ: "string"},
		{name: "create_forgejo_connection", field: "token_ref", typ: "string"},
	} {
		found := false
		for _, entry := range guide {
			if entry.Name != tt.name {
				continue
			}
			for _, field := range entry.Inputs {
				if field.Name == tt.field {
					found = field.Required && field.Type == tt.typ
				}
			}
		}
		if !found {
			t.Fatalf("%s guide lost required %s (%s)", tt.name, tt.field, tt.typ)
		}
	}
}

func TestCompiledPluginDependenciesHaveNoCycle(t *testing.T) {
	all := plugin.List(All(Config{}))
	visiting, visited := map[string]bool{}, map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if visiting[id] {
			t.Fatalf("plugin dependency cycle at %s", id)
		}
		if visited[id] {
			return
		}
		p, ok := all.ByID(id)
		if !ok {
			t.Fatalf("unknown dependency %s", id)
		}
		visiting[id] = true
		for _, need := range p.Needs {
			visit(need)
		}
		delete(visiting, id)
		visited[id] = true
	}
	for _, p := range all {
		visit(p.ID)
	}
}
