package application

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugins"
)

func TestGitHostSwitchGatesCoreReadsAndRefresh(t *testing.T) {
	for _, host := range []string{"github", "gitlab"} {
		for _, scope := range []string{"installation", "product"} {
			t.Run(host+"/"+scope, func(t *testing.T) {
				s, m, gh := externalFixture(t)
				m.state.Products[0].Owner = "human/admin"
				gl := &fakeDelivery{repositoryName: "team/service", repositoryURL: "https://gitlab.example/team/service.git"}
				s.ConfigurePlugins(plugins.Config{GitLab: gl})
				exec(t, s, domain.Command{Action: "create_gitlab_connection", ID: "gl", ProductID: "p", Data: map[string]any{"name": "GitLab", "base_url": "https://gitlab.example", "token_ref": "file:/run/secrets/token"}})
				if _, err := s.Query(context.Background(), "discover_repositories", "gl"); err != nil {
					t.Fatal(err)
				}
				exec(t, s, domain.Command{Action: "import_repository", ID: "gl-source", ProductID: "p", Data: map[string]any{"connection_id": "gl", "full_name": "team/service", "role": "APPLICATION", "default_branch": "main"}})
				offConnection, offRepo, onRepo, offClient := "conn", "source", "gl-source", gh
				if host == "gitlab" {
					offConnection, offRepo, onRepo, offClient = "gl", "gl-source", "source", gl
				}
				in := integration(&m.state, "i")
				in.Branches = []domain.Branch{{RepositoryID: offRepo, Name: "feature/work"}, {RepositoryID: onRepo, Name: "feature/work"}}
				in.Status = "working"
				in.Owner = "agent/test"
				command := domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": host, "enabled": false}}
				if scope == "product" {
					command.Action, command.ProductID = "set_product_plugin", "p"
				}
				if _, err := s.Execute(pluginAdminContext(), command); err != nil {
					t.Fatal(err)
				}
				plan := planRepositoryGitRefresh(&m.state, time.Now().UTC(), time.Minute)
				for _, op := range plan.operations {
					if op.RepositoryID == offRepo {
						t.Fatal("scheduler queued an off host")
					}
				}
				if len(plan.operations) == 0 {
					t.Fatal("scheduler skipped the on host")
				}
				offID := historyRepositoryID(&m.state, offRepo)
				_, historyClient, err := s.historyTarget(context.Background(), offID, "main", "BASE_COMMITS")
				if err != nil || historyClient != nil {
					t.Fatalf("off history target: client=%v error=%v", historyClient, err)
				}
				beforeConnections, beforeGrants, beforeRepos := len(m.state.GitHubConnections), len(m.state.ConnectionGrants), len(m.state.Repositories)
				beforeCalls := offClient.testCalls + offClient.discoverCalls + offClient.branchCalls
				for _, query := range []struct{ name, id string }{{"test_connection", offConnection}, {"discover_repositories", offConnection}, {"list_branches", offRepo}} {
					_, err := s.Query(context.Background(), query.name, query.id)
					if scope == "product" && query.name != "list_branches" {
						if err != nil {
							t.Errorf("unscoped %s: %v", query.name, err)
						}
						continue
					}
					if !errors.Is(err, ErrPluginOff) {
						t.Errorf("%s: want plugin off, got %v", query.name, err)
					}
				}
				if scope == "product" {
					beforeCalls = offClient.testCalls + offClient.discoverCalls + offClient.branchCalls
				}
				name := "owner/new"
				if host == "gitlab" {
					name = "team/new"
				}
				if _, err := s.Execute(context.Background(), domain.Command{Action: "import_repository", Actor: "agent", ID: "off-import", ProductID: "p", Data: map[string]any{"connection_id": offConnection, "full_name": name, "role": "APPLICATION", "default_branch": "main"}}); !errors.Is(err, ErrPluginOff) {
					t.Errorf("import: want plugin off, got %v", err)
				}
				create := "create_github_connection"
				if host == "gitlab" {
					create = "create_gitlab_connection"
				}
				if _, err := s.Execute(context.Background(), domain.Command{Action: create, Actor: "agent", ID: "new-connection", ProductID: "p"}); !errors.Is(err, ErrPluginOff) {
					t.Errorf("create: want plugin off, got %v", err)
				}
				if host == "github" {
					deploy := deployCommand()
					deploy.Actor = "agent"
					if _, err := s.Execute(context.Background(), deploy); !errors.Is(err, ErrPluginOff) || gh.dispatches != 0 {
						t.Errorf("deploy used off host: error=%v dispatches=%d", err, gh.dispatches)
					}
				}
				if len(m.state.GitHubConnections) != beforeConnections || len(m.state.ConnectionGrants) != beforeGrants || len(m.state.Repositories) != beforeRepos {
					t.Fatal("off host changed records or grants")
				}
				if calls := offClient.testCalls + offClient.discoverCalls + offClient.branchCalls; calls != beforeCalls {
					t.Fatalf("off host made provider calls: %d to %d", beforeCalls, calls)
				}
				exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
				tickNow(t, s, m)
				if op := m.state.Operations[len(m.state.Operations)-1]; op.Status != "SUCCEEDED" {
					t.Fatalf("mixed host refresh: %+v", op)
				}
				if len(m.state.GitObservations) == 0 {
					t.Fatal("on host was not read")
				}
				if calls := offClient.testCalls + offClient.discoverCalls + offClient.branchCalls; calls != beforeCalls {
					t.Fatalf("mixed refresh read off host: %d to %d", beforeCalls, calls)
				}
				exec(t, s, domain.Command{Action: "create_integration", ID: "off-only", FeatureID: "f", Data: map[string]any{"title": "Off host", "objective": "Check refresh"}})
				integration(&m.state, "off-only").Branches = []domain.Branch{{RepositoryID: offRepo, Name: "feature/work"}}
				exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "off-only"})
				tickNow(t, s, m)
				if op := m.state.Operations[len(m.state.Operations)-1]; op.DeploymentState != "BLOCKED" || !strings.Contains(op.Detail, "off") {
					t.Fatalf("off-only refresh: %+v", op)
				}
				command.Data = map[string]any{"plugin_id": host, "enabled": true}
				if _, err := s.Execute(pluginAdminContext(), command); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Query(context.Background(), "list_branches", offRepo); err != nil {
					t.Fatalf("host did not resume: %v", err)
				}
			})
		}
	}
}

func TestQueuedRepositoryRefreshBlocksWhenHostSwitchesOff(t *testing.T) {
	for _, scope := range []string{"installation", "product"} {
		t.Run(scope, func(t *testing.T) {
			s, m, f := externalFixture(t)
			m.state.Products[0].Owner = "human/admin"
			exec(t, s, domain.Command{Action: "refresh_repository_git", ProductID: "p", Data: map[string]any{"repository_id": "source"}})
			command := domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "github", "enabled": false}}
			if scope == "product" {
				command.Action, command.ProductID = "set_product_plugin", "p"
			}
			if _, err := s.Execute(pluginAdminContext(), command); err != nil {
				t.Fatal(err)
			}
			before := f.branchCalls
			tickNow(t, s, m)
			if op := m.state.Operations[0]; op.DeploymentState != "BLOCKED" || !strings.Contains(op.Detail, `Plugin "GitHub" is off`) {
				t.Fatalf("queued refresh: %+v", op)
			}
			if f.branchCalls != before {
				t.Fatal("queued refresh called the off host")
			}
		})
	}
}

func TestGitRefreshWorksWithBuildsAndDeliveryOff(t *testing.T) {
	s, m, _ := externalFixture(t)
	m.state.Products[0].Owner = "human/admin"
	gl := &fakeDelivery{repositoryName: "team/service"}
	s.ConfigurePlugins(plugins.Config{GitLab: gl})
	exec(t, s, domain.Command{Action: "create_gitlab_connection", ID: "gl", ProductID: "p", Data: map[string]any{"name": "GitLab", "base_url": "https://gitlab.example", "token_ref": "file:/run/secrets/token"}})
	if _, err := s.Query(context.Background(), "discover_repositories", "gl"); err != nil {
		t.Fatal(err)
	}
	exec(t, s, domain.Command{Action: "import_repository", ID: "gl-source", ProductID: "p", Data: map[string]any{"connection_id": "gl", "full_name": "team/service", "role": "APPLICATION", "default_branch": "main"}})
	integration(&m.state, "i").Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}, {RepositoryID: "gl-source", Name: "feature/work"}}
	for _, name := range []string{"delivery", "builds"} {
		if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": name, "enabled": false}}); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
	tickNow(t, s, m)
	if op := m.state.Operations[0]; op.Status != "SUCCEEDED" || len(m.state.GitObservations) != 2 {
		t.Fatalf("git refresh with delivery plugins off: op=%+v observations=%d", op, len(m.state.GitObservations))
	}
}

func TestRefreshAttentionSkipsOffRevisionOnlyHost(t *testing.T) {
	s, m, _ := externalFixture(t)
	m.state.Products[0].Owner = "human/admin"
	m.state.Operations = append(m.state.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: "failed", ProductID: "p"}, Kind: "REFRESH_GIT", IntegrationID: "i", Status: "FAILED"})
	if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_product_plugin", ProductID: "p", Data: map[string]any{"plugin_id": "github", "enabled": false}}); err != nil {
		t.Fatal(err)
	}
	if !refreshGitHostOff(&m.state, m.state.Operations[0]) {
		t.Fatal("revision-only Integration was left in attention while its host is off")
	}
}
