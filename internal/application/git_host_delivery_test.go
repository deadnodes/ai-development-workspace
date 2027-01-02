package application

import (
	"context"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

// Keep the GitLab fake's method set limited to the required read interface.
type readOnlyGitLab struct{ delivery.GitHost }

type refGitLab struct {
	delivery.GitHost
	calls int
}

type countedReviewHost struct {
	delivery.Provider
	calls int
}

func (g *countedReviewHost) PullRequestReview(context.Context, delivery.Connection, string, int) (delivery.PullRequestReview, error) {
	g.calls++
	return delivery.PullRequestReview{}, nil
}

func (g *refGitLab) EnsureRef(_ context.Context, _ delivery.Connection, _, _, sha string) (string, error) {
	g.calls++
	return sha, nil
}

func gitLabConnection(t *testing.T, s *Service) delivery.Connection {
	t.Helper()
	exec(t, s, domain.Command{Action: "create_gitlab_connection", ID: "gl", ProductID: "p", Data: map[string]any{"name": "GitLab", "base_url": "https://gitlab.example", "token_ref": "file:/run/secrets/gitlab-token"}})
	st, err := s.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return connection(&st, "gl").Config
}

func TestGitHostManagedBranchRefusalAndRouting(t *testing.T) {
	for _, routed := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "routed"}[routed], func(t *testing.T) {
			s, m, _ := externalFixture(t)
			gh := &refFixture{}
			setGitHubProvider(s, gh)
			gl := &refGitLab{GitHost: &fakeDelivery{}}
			if routed {
				configureGitLabProvider(s, gl)
			} else {
				configureGitLabProvider(s, &readOnlyGitLab{GitHost: &fakeDelivery{}})
			}
			config := gitLabConnection(t, s)
			in := integration(&m.state, "i")
			in.Repositories = []string{"source"}
			in.Branches = nil
			exec(t, s, domain.Command{Action: "create_integration_branch", ID: "managed", IntegrationID: "i", Data: map[string]any{"application_id": "component", "base_commit": shaBase, "approve": true}})
			binding := repositoryBinding(&m.state, "source")
			binding.ConnectionID = "gl"
			op := &m.state.Operations[0]
			op.Sources[0].Connection = config
			op.Sources[0].Plan.Repository = repositoryLocator(&m.state, *binding)
			gh.branchCalls = 0
			tickNow(t, s, m)
			op = &m.state.Operations[0]
			if gh.branchCalls != 0 || gh.calls != 0 {
				t.Fatal("GitHub received a GitLab ref call")
			}
			if routed {
				if op.Status != "SUCCEEDED" || gl.calls != 1 {
					t.Fatalf("GitLab ref routing: status=%s calls=%d detail=%s", op.Status, gl.calls, op.Detail)
				}
			} else if op.Status != "FAILED" || op.DeploymentState != "BLOCKED" || !strings.Contains(op.Detail, "GitLab connections cannot create branches") {
				t.Fatalf("GitLab ref refusal: %+v", *op)
			}
		})
	}
}

func TestGitHostDeployRefusesMissingSourceAndGitOpsParts(t *testing.T) {
	for _, target := range []string{"source", "gitops"} {
		t.Run(target, func(t *testing.T) {
			s, m, gh := externalFixture(t)
			configureGitLabProvider(s, &readOnlyGitLab{GitHost: &fakeDelivery{}})
			config := gitLabConnection(t, s)
			exec(t, s, deployCommand())
			op := &m.state.Operations[0]
			if target == "source" {
				componentBuild(&m.state, "component").ConnectionID = "gl"
				op.Snapshot.Build.ConnectionID = "gl"
				op.Snapshot.SourceConnection = config
			} else {
				environmentBinding(&m.state, "dev", "component").ConnectionID = "gl"
				op.Snapshot.Target.ConnectionID = "gl"
				op.Snapshot.GitOpsConnection = config
			}
			gh.branchCalls = 0
			tickNow(t, s, m)
			op = &m.state.Operations[0]
			want := "GitLab connections cannot run builds"
			if target == "gitops" {
				want = "GitLab connections cannot write GitOps"
			}
			if op.Status != "FAILED" || op.DeploymentState != "BLOCKED" || !strings.Contains(op.Detail, want) || gh.branchCalls != 0 || gh.dispatches != 0 || gh.applies != 0 {
				t.Fatalf("GitLab deploy refusal: %+v; GitHub calls=%d/%d/%d", *op, gh.branchCalls, gh.dispatches, gh.applies)
			}
		})
	}
}

func TestGitHostReviewSyncRefusesGitLab(t *testing.T) {
	s, m, _ := externalFixture(t)
	gh := &countedReviewHost{Provider: &fakeDelivery{}}
	setGitHubProvider(s, gh)
	configureGitLabProvider(s, &readOnlyGitLab{GitHost: &fakeDelivery{}})
	gitLabConnection(t, s)
	repositoryBinding(&m.state, "source").ConnectionID = "gl"
	_, err := s.SyncReview(context.Background(), "agent", "i", "source", 1, nil, true)
	if err == nil || !strings.Contains(err.Error(), "GitLab connections cannot sync reviews") || gh.calls != 0 {
		t.Fatalf("review routing: %v; GitHub calls=%d", err, gh.calls)
	}
}

func TestGitHostCompositionRefusesMixedSourcesBeforeWrites(t *testing.T) {
	s, m, gh := flowFixture(t)
	configureGitLabProvider(s, &readOnlyGitLab{GitHost: &fakeDelivery{repositoryName: "owner/other", repositoryURL: "https://gitlab.example/owner/other.git"}})
	gitLabConnection(t, s)
	if _, err := s.Query(context.Background(), "discover_repositories", "gl"); err != nil {
		t.Fatal(err)
	}
	exec(t, s, domain.Command{Action: "import_repository", ID: "gl-source", ProductID: "p", Data: map[string]any{"connection_id": "gl", "full_name": "owner/other", "role": "APPLICATION", "default_branch": "main"}})
	exec(t, s, domain.Command{Action: "create_application", ID: "gl-component", ProductID: "p", Data: map[string]any{"name": "Other component", "repository_id": "gl-source"}})
	exec(t, s, domain.Command{Action: "configure_component", ProductID: "p", Data: map[string]any{"application_id": "gl-component", "connection_id": "gl", "workflow": "build.yml", "rebuild_missing": true, "image_repository": "ghcr.io/owner/component"}})
	exec(t, s, domain.Command{Action: "configure_environment", ProductID: "p", Data: map[string]any{"environment_id": "dev", "application_id": "gl-component", "purpose": "DEV", "connection_id": "conn", "repository_id": "gitops", "ref": "main", "path": "other.yaml", "image_field": "spec.values.image.repository", "digest_field": "spec.values.image.tag", "allow_deploy": true, "gitops_mode": "PR"}})
	exec(t, s, domain.Command{Action: "create_feature", ID: "gl-feature", ProductID: "p", Data: map[string]any{"title": "Other", "goal": "Other source"}})
	exec(t, s, domain.Command{Action: "create_integration", ID: "gl-integration", FeatureID: "gl-feature", Data: map[string]any{"title": "Other", "objective": "Other source"}})
	exec(t, s, domain.Command{Action: "record_integration_revision", ID: "gl-rev", IntegrationID: "gl-integration", Data: map[string]any{"repository_id": "gl-source", "branch": "feature/work", "base_commit": shaBase, "head_commit": shaHead, "commits": []string{shaHead}}})
	exec(t, s, domain.Command{Action: "plan_composition", ID: "mixed", ProductID: "p", Data: map[string]any{"name": "mixed", "environment_id": "dev", "components": []domain.CompositionComponent{component("component", "rev"), component("gl-component", "gl-rev")}}})
	id := flowStart(t, s, m, "mixed")
	beforeRefs := len(gh.branches)
	tickNow(t, s, m)
	op := operationByID(&m.state, id)
	if op.Status != "FAILED" || op.DeploymentState != "BLOCKED" || !strings.Contains(op.Detail, "GitLab connections cannot compose sources") || len(gh.plans) != 0 || len(gh.branches) != beforeRefs {
		t.Fatalf("mixed source wrote before capability check: status=%s detail=%q compositions=%d refs=%d", op.Status, op.Detail, len(gh.plans), len(gh.branches)-beforeRefs)
	}
}

func TestOldGitHubConnectionRunsManagedBranch(t *testing.T) {
	_, m, _ := externalFixture(t)
	gh := &refFixture{}
	s := NewWithProvider(m, gh)
	in := integration(&m.state, "i")
	in.Repositories = []string{"source"}
	in.Branches = nil
	if connection(&m.state, "conn").Config.ProviderKind != "" {
		t.Fatal("old GitHub connection has a stored kind")
	}
	exec(t, s, domain.Command{Action: "create_integration_branch", ID: "managed", IntegrationID: "i", Data: map[string]any{"application_id": "component", "base_commit": shaBase, "approve": true}})
	tickNow(t, s, m)
	if m.state.Operations[0].Status != "SUCCEEDED" || gh.calls != 1 || connection(&m.state, "conn").Config.ProviderKind != "" {
		t.Fatalf("old GitHub connection changed or did not run: %+v", m.state.Operations[0])
	}
}

func TestGitHostDirectDeploySurvivesConnectionEdit(t *testing.T) {
	for _, phase := range []string{"BUILD_LOOKUP", "APPLY_UNCERTAIN"} {
		t.Run(phase, func(t *testing.T) {
			s, m, provider := externalFixture(t)
			exec(t, s, deployCommand())
			if phase == "BUILD_LOOKUP" {
				tickNow(t, s, m)
				op := &m.state.Operations[0]
				op.Phase, op.Status = "BUILD_LOOKUP", "BUILDING"
			} else {
				provider.applyLost = true
				for i := 0; i < 10 && m.state.Operations[0].Phase != phase; i++ {
					tickNow(t, s, m)
				}
				if m.state.Operations[0].Phase != phase {
					t.Fatalf("did not reach %s: %+v", phase, m.state.Operations[0])
				}
			}
			connection(&m.state, "conn").Config.Owner = "new-owner"
			runDelivery(t, s, m)
			if m.state.Operations[0].Status != "SUCCEEDED" || m.state.Operations[0].DeploymentState != "GITOPS_APPLIED" {
				t.Fatalf("%s did not recover: %+v", phase, m.state.Operations[0])
			}
		})
	}
}

func TestGitHostCompositionChecksDeploymentPartsBeforeRefs(t *testing.T) {
	s, m, github := flowFixture(t)
	configureGitLabProvider(s, &readOnlyGitLab{GitHost: &fakeDelivery{}})
	gitLabConnection(t, s)
	repositoryBinding(&m.state, "gitops").ConnectionID = "gl"
	environmentBinding(&m.state, "dev", "component").ConnectionID = "gl"
	flowPlan(t, s, "gitlab-gitops", "dev", "rev")
	id := flowStart(t, s, m, "gitlab-gitops")
	before := len(github.branches)
	tickNow(t, s, m)
	op := operationByID(&m.state, id)
	if op.Status != "FAILED" || op.DeploymentState != "BLOCKED" || !strings.Contains(op.Detail, "GitLab connections cannot write GitOps") || len(github.branches) != before || len(github.plans) != 0 {
		t.Fatalf("composition wrote before deployment check: status=%s detail=%q refs=%d compositions=%d", op.Status, op.Detail, len(github.branches)-before, len(github.plans))
	}
}

func TestGitHostCheckUnavailableKeepsFailureCode(t *testing.T) {
	s, store, _, github := checksFixture(t, "local")
	defer store.Close()
	job := checksQueue(t, s, time.Time{})
	setGitHubProvider(s, &fakeDelivery{})
	checkTick(t, s, store)
	state, err := store.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	op := operationByID(&state, job.CheckOperationID)
	if op.Status != "FAILED" || op.Error != "CHECK_PROVIDER_UNAVAILABLE" || github.creates != 0 || github.updates != 0 || github.finds != 0 || github.reads != 0 {
		t.Fatalf("unexpected check result: status=%s error=%s GitHub calls=%d/%d/%d/%d", op.Status, op.Error, github.creates, github.updates, github.finds, github.reads)
	}
}
