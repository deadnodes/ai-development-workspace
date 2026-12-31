package plugins

import (
	"testing"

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
