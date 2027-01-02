package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"strings"
	"testing"
	"time"
)

type fakePRObserver struct {
	*fakeDelivery
	fail  bool
	calls int
}

func (p *fakePRObserver) ObservePullRequest(_ context.Context, _ delivery.Connection, _ string, n int) (delivery.PullRequestObservation, error) {
	p.calls++
	if p.fail {
		return delivery.PullRequestObservation{}, errors.New("permission denied")
	}
	return delivery.PullRequestObservation{Number: n, State: "MERGED", Title: "Completed change", Head: "deleted-feature", Base: "main", HeadSHA: shaHead, MergeSHA: shaBase}, nil
}

type fakeGitLabMRProvider struct {
	*fakeDelivery
	calls         int
	approval      string
	state         string
	pipelineState string
}

func (p *fakeGitLabMRProvider) ObservePullRequest(_ context.Context, _ delivery.Connection, _ string, iid int) (delivery.PullRequestObservation, error) {
	p.calls++
	approval := p.approval
	if approval == "" {
		approval = "unknown"
	}
	state := p.state
	if state == "" {
		state = "open"
	}
	return delivery.PullRequestObservation{Number: iid, State: state, Title: "MR", Head: "feature/work", Base: "main", HeadSHA: shaHead, ApprovalState: approval, ApprovalsCount: map[string]int{"approved": 1}[approval]}, nil
}
func (p *fakeGitLabMRProvider) CommitStatus(_ context.Context, _ delivery.Connection, _ string, sha string) (delivery.CommitStatusSummary, error) {
	state := p.pipelineState
	if state == "" {
		state = "passed"
	}
	return delivery.CommitStatusSummary{SHA: sha, State: state, Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, nil
}

func TestRefreshGitLabLinkedMRDoesNotBlockBranchObservations(t *testing.T) {
	s, m, f := externalFixture(t)
	connection(&m.state, "conn").Config.ProviderKind = "gitlab"
	in := integration(&m.state, "i")
	in.PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://gitlab.example/team/service/-/merge_requests/17", Status: "open"}}
	p := &fakeGitLabMRProvider{fakeDelivery: f}
	configureGitLabProvider(s, p)
	exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
	tickNow(t, s, m)
	if len(m.state.Operations) != 1 || m.state.Operations[0].Status != "SUCCEEDED" {
		t.Fatalf("GitLab MR blocked Git refresh: %#v", m.state.Operations)
	}
	if p.calls != 1 || len(m.state.GitObservations) != 1 || len(m.state.MergeRequestObservations) != 1 || m.state.GitObservations[0].Branch != "feature/work" {
		t.Fatalf("expected branch and MR observations, calls=%d observations=%#v MRs=%#v", p.calls, m.state.GitObservations, m.state.MergeRequestObservations)
	}
	if integration(&m.state, "i").PullRequests[0].Status != "open" || domain.ValidateStateStatuses(m.state) != nil {
		t.Fatalf("GitLab MR state is invalid in domain state: %+v", integration(&m.state, "i").PullRequests)
	}
}

func TestGitSnapshotsKeepAttachedRegistryIdentityAfterProjectRename(t *testing.T) {
	s, m, f := externalFixture(t)
	connection(&m.state, "conn").Config.ProviderKind = "gitlab"
	integration(&m.state, "i").PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://gitlab.example/owner/source/-/merge_requests/17", Status: "open"}}
	registeredID := m.state.Repositories[0].RegisteredRepositoryID
	f.repositoryName = "owner/renamed-source"
	p := &fakeGitLabMRProvider{fakeDelivery: f}
	configureGitLabProvider(s, p)
	if _, err := s.Query(context.Background(), "discover_repositories", "conn"); err != nil {
		t.Fatal(err)
	}
	if registered := registeredRepository(&m.state, "conn", "owner/renamed-source"); registered == nil || registered.ID != registeredID {
		t.Fatalf("discovery did not rename the registered project in place: %+v", registered)
	}
	exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
	tickNow(t, s, m)
	if len(m.state.MergeRequestObservations) != 1 || len(m.state.CommitStatusObservations) != 1 {
		t.Fatalf("expected MR and status snapshots after rename, MR=%+v status=%+v", m.state.MergeRequestObservations, m.state.CommitStatusObservations)
	}
	if m.state.MergeRequestObservations[0].RegisteredRepositoryID != registeredID || m.state.CommitStatusObservations[0].RegisteredRepositoryID != registeredID {
		t.Fatalf("snapshot registry IDs did not use attached repository identity: MR=%+v status=%+v", m.state.MergeRequestObservations[0], m.state.CommitStatusObservations[0])
	}
	graph, err := featureGraph(m.state, "f")
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.Repositories) == 0 || len(graph.Repositories[0].PullRequests) != 1 || graph.Repositories[0].PullRequests[0].Evidence != "observed" {
		t.Fatalf("graph did not match renamed repository snapshot: %+v", graph.Repositories)
	}
}

func TestFeatureGraphChoosesStatusByLastSeenAcrossIntegrations(t *testing.T) {
	_, m, _ := externalFixture(t)
	in := integration(&m.state, "i")
	in.PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://gitlab.example/mr/17", Status: "open"}}
	second := *in
	second.Meta.ID = "i2"
	second.Position++
	m.state.Integrations = append(m.state.Integrations, second)
	registeredID := m.state.Repositories[0].RegisteredRepositoryID
	base := time.Now().UTC().Add(-time.Minute)
	m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "linked-head", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: registeredID, IID: 17, URL: "https://gitlab.example/mr/17", State: "open", HeadSHA: shaHead, ObservedAt: base, LastSeenAt: base})
	rows := []domain.CommitStatusObservation{
		{Meta: domain.Meta{ID: "a-passed", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: registeredID, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: "passed"}, ObservedAt: base, LastSeenAt: base.Add(2 * time.Minute)},
		{Meta: domain.Meta{ID: "b-failed", ProductID: "p", FeatureID: "f"}, IntegrationID: "i2", RepositoryID: "source", RegisteredRepositoryID: registeredID, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: "failed"}, ObservedAt: base.Add(time.Minute), LastSeenAt: base.Add(time.Minute)},
	}
	m.state.CommitStatusObservations = rows
	graph, err := featureGraph(m.state, "f")
	if err != nil {
		t.Fatal(err)
	}
	pr := graph.Repositories[0].PullRequests[0]
	if pr.PipelineState != "passed" || pr.PipelineObservedAt != gitTime(base) {
		t.Fatalf("graph did not choose A's re-seen passed snapshot: %+v", pr)
	}
}

func TestScopedMemberReadsGitLabMRAndCommitStatusWithoutRegistryRows(t *testing.T) {
	s, m, _ := externalFixture(t)
	m.state.Products[0].Visibility = "private"
	m.state.Products[0].Members = []string{"member"}
	connection(&m.state, "conn").Config.ProviderKind = "gitlab"
	integration(&m.state, "i").PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://gitlab.example/owner/source/-/merge_requests/17", Status: "open"}}
	attachment := m.state.Repositories[0]
	binding := repositoryBinding(&m.state, "source")
	if attachment.RegisteredRepositoryID == "" || binding == nil {
		t.Fatal("fixture missing attachment registry identity or repository binding")
	}
	at := time.Now().UTC()
	m.state.MergeRequestObservations = []domain.MergeRequestObservation{{Meta: domain.Meta{ID: "scoped-mr", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: attachment.RegisteredRepositoryID, ConnectionRef: binding.ConnectionID, IID: 17, URL: "https://gitlab.example/owner/source/-/merge_requests/17", State: "open", HeadSHA: shaHead, ApprovalState: "approved", ApprovalsCount: 2, Approvers: []string{"alice", "bob"}, ObservedAt: at, LastSeenAt: at}}
	m.state.CommitStatusObservations = []domain.CommitStatusObservation{{Meta: domain.Meta{ID: "scoped-status", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: attachment.RegisteredRepositoryID, ConnectionRef: binding.ConnectionID, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: "passed", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, ObservedAt: at, LastSeenAt: at}}
	ctx := auth.WithPrincipal(context.Background(), auth.Principal{ID: "member", Kind: "human", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}})
	scoped, err := scopedState(ctx, m.state)
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped.RegisteredRepositories) != 0 || scoped.Repositories[0].RegisteredRepositoryID != attachment.RegisteredRepositoryID {
		t.Fatalf("test scope did not hide registry while preserving attachment identity: registry=%+v repositories=%+v", scoped.RegisteredRepositories, scoped.Repositories)
	}
	graphValue, err := s.Query(ctx, "get_feature_graph", "f")
	if err != nil {
		t.Fatal(err)
	}
	graph := graphValue.(*FeatureGraph)
	pr := graph.Repositories[0].PullRequests[0]
	if pr.ApprovalState != "approved" || pr.ApprovalsCount != 2 || pr.PipelineState != "passed" {
		t.Fatalf("scoped feature graph lost MR/status evidence: %+v", pr)
	}
	gitValue, err := s.Query(ctx, "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	git := gitValue.(map[string]any)
	mrs := git["merge_requests"].([]domain.MergeRequestObservation)
	statuses := git["commit_statuses"].([]GitCommitStatusProjection)
	if len(mrs) != 1 || mrs[0].ApprovalState != "approved" || len(statuses) != 1 || statuses[0].State != "passed" {
		t.Fatalf("scoped integration Git query lost MR/status evidence: MRs=%+v statuses=%+v", mrs, statuses)
	}
}

func TestGitLabSnapshotsAppendWhenContentReturnsToEarlierValue(t *testing.T) {
	s, m, f := externalFixture(t)
	connection(&m.state, "conn").Config.ProviderKind = "gitlab"
	integration(&m.state, "i").PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://gitlab.example/team/service/-/merge_requests/17", Status: "open"}}
	p := &fakeGitLabMRProvider{fakeDelivery: f}
	configureGitLabProvider(s, p)
	refresh := func() {
		exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
		tickNow(t, s, m)
		if err := domain.ValidateStateStatuses(m.state); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	p.pipelineState = "failed"
	p.state = "closed"
	refresh()
	p.pipelineState = "passed"
	p.state = "open"
	refresh()
	if len(m.state.CommitStatusObservations) != 3 || len(m.state.MergeRequestObservations) != 3 {
		t.Fatalf("repeated old content was incorrectly deduped: statuses=%+v MRs=%+v", m.state.CommitStatusObservations, m.state.MergeRequestObservations)
	}
	if m.state.CommitStatusObservations[2].State != "passed" || m.state.MergeRequestObservations[2].State != "open" {
		t.Fatal("third snapshot did not retain returned content")
	}
	g, err := featureGraph(m.state, "f")
	if err != nil {
		t.Fatal(err)
	}
	pr := g.Repositories[0].PullRequests[0]
	if pr.PipelineState != "passed" || pr.Status != "OPEN" {
		t.Fatalf("projection did not choose latest observation: %+v", pr)
	}
	query, err := s.Query(context.Background(), "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	statuses := query.(map[string]any)["commit_statuses"].([]GitCommitStatusProjection)
	if len(statuses) != 1 || statuses[0].State != "passed" {
		t.Fatalf("scoped query chose stale status: %+v", statuses)
	}
	mergeRequests := query.(map[string]any)["merge_requests"].([]domain.MergeRequestObservation)
	if len(mergeRequests) != 1 || mergeRequests[0].State != "open" {
		t.Fatalf("scoped query chose stale MR: %+v", mergeRequests)
	}
}

func TestGitLabMRAndCommitStatusSnapshotsDeduplicateByContent(t *testing.T) {
	s, m, f := externalFixture(t)
	connection(&m.state, "conn").Config.ProviderKind = "gitlab"
	integration(&m.state, "i").PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://gitlab.example/team/service/-/merge_requests/17", Status: "open"}}
	p := &fakeGitLabMRProvider{fakeDelivery: f}
	configureGitLabProvider(s, p)
	refresh := func() {
		exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
		tickNow(t, s, m)
		if m.state.Operations[len(m.state.Operations)-1].Status != "SUCCEEDED" {
			t.Fatalf("refresh failed: %+v", m.state.Operations[len(m.state.Operations)-1])
		}
	}
	refresh()
	oldSeen := time.Now().Add(-10 * time.Minute)
	oldMRID, oldStatusID := m.state.MergeRequestObservations[0].ID, m.state.CommitStatusObservations[0].ID
	m.state.MergeRequestObservations[0].ObservedAt = oldSeen
	m.state.MergeRequestObservations[0].LastSeenAt = oldSeen
	m.state.CommitStatusObservations[0].ObservedAt = oldSeen
	m.state.CommitStatusObservations[0].LastSeenAt = oldSeen
	refresh()
	if len(m.state.MergeRequestObservations) != 1 || len(m.state.CommitStatusObservations) != 1 {
		t.Fatalf("exact replay added snapshots MR=%d status=%d", len(m.state.MergeRequestObservations), len(m.state.CommitStatusObservations))
	}
	if !m.state.MergeRequestObservations[0].LastSeenAt.After(oldSeen) || !m.state.CommitStatusObservations[0].LastSeenAt.After(oldSeen) || m.state.MergeRequestObservations[0].ID != oldMRID || m.state.CommitStatusObservations[0].ID != oldStatusID {
		t.Fatal("identical observations did not advance last_seen_at in place")
	}
	p.approval = "approved"
	refresh()
	if len(m.state.MergeRequestObservations) != 2 || len(m.state.CommitStatusObservations) != 1 {
		t.Fatalf("changed content dedup incorrect MR=%d status=%d", len(m.state.MergeRequestObservations), len(m.state.CommitStatusObservations))
	}
	g, err := featureGraph(m.state, "f")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Repositories) == 0 || len(g.Repositories[0].PullRequests) == 0 || g.Repositories[0].PullRequests[0].ApprovalState != "approved" || g.Repositories[0].PullRequests[0].PipelineState != "passed" {
		t.Fatalf("projection did not return latest MR/status: %+v", g.Repositories)
	}
	gitState, err := s.Query(context.Background(), "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	result := gitState.(map[string]any)
	if len(result["merge_requests"].([]domain.MergeRequestObservation)) != 1 || len(result["commit_statuses"].([]GitCommitStatusProjection)) != 1 {
		t.Fatalf("scoped Git query missing summaries: %+v", result)
	}
}

func TestGitObservationDedupIsIntegrationScoped(t *testing.T) {
	s, m, f := externalFixture(t)
	connection(&m.state, "conn").Config.ProviderKind = "gitlab"
	in := integration(&m.state, "i")
	in.PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://gitlab.example/team/service/-/merge_requests/17", Status: "open"}}
	second := *in
	second.Meta.ID = "i2"
	second.Position++
	m.state.Integrations = append(m.state.Integrations, second)
	p := &fakeGitLabMRProvider{fakeDelivery: f}
	configureGitLabProvider(s, p)
	for _, iid := range []string{"i", "i2"} {
		exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: iid})
		tickNow(t, s, m)
	}
	if len(m.state.MergeRequestObservations) != 2 || m.state.MergeRequestObservations[0].IntegrationID == m.state.MergeRequestObservations[1].IntegrationID || len(m.state.CommitStatusObservations) != 2 {
		t.Fatalf("snapshots lost Integration scope: MR=%+v status=%+v", m.state.MergeRequestObservations, m.state.CommitStatusObservations)
	}
	for _, iid := range []string{"i", "i2"} {
		value, err := s.Query(context.Background(), "get_integration_git", iid)
		if err != nil {
			t.Fatal(err)
		}
		query := value.(map[string]any)
		if len(query["merge_requests"].([]domain.MergeRequestObservation)) != 1 || len(query["commit_statuses"].([]GitCommitStatusProjection)) != 1 {
			t.Fatalf("scope %s did not receive its MR and status snapshots", iid)
		}
	}
}

func TestGitQueryKeepsSameIIDAndSHAAcrossRepositories(t *testing.T) {
	s, m, _ := externalFixture(t)
	base := time.Now().UTC()
	for i, repo := range []struct{ attached, registered string }{{"source", "registered-source"}, {"source-two", "registered-two"}} {
		m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: fmt.Sprintf("mr-%d", i), ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: repo.attached, RegisteredRepositoryID: repo.registered, IID: 17, State: "open", ObservedAt: base.Add(time.Duration(i) * time.Second), LastSeenAt: base})
		m.state.CommitStatusObservations = append(m.state.CommitStatusObservations, domain.CommitStatusObservation{Meta: domain.Meta{ID: fmt.Sprintf("status-%d", i), ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: repo.attached, RegisteredRepositoryID: repo.registered, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: "passed", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, ObservedAt: base.Add(time.Duration(i) * time.Second), LastSeenAt: base})
	}
	value, err := s.Query(context.Background(), "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	result := value.(map[string]any)
	if len(result["merge_requests"].([]domain.MergeRequestObservation)) != 2 {
		t.Fatalf("MR IID collapsed across repositories: %+v", result["merge_requests"])
	}
	statuses := result["commit_statuses"].([]GitCommitStatusProjection)
	if len(statuses) != 2 || statuses[0].SHA != shaHead || statuses[1].SHA != shaHead || statuses[0].RepositoryID == statuses[1].RepositoryID {
		t.Fatalf("SHA collapsed across repositories: %+v", statuses)
	}
}

func TestGitQuerySeparatesProviderInstances(t *testing.T) {
	s, m, _ := externalFixture(t)
	base := time.Now().UTC()
	for i, providerBase := range []string{"https://gitlab-one.example/api/v4", "https://gitlab-two.example/api/v4"} {
		meta := domain.Meta{ID: fmt.Sprintf("instance-%d", i), ProductID: "p", FeatureID: "f"}
		m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, domain.MergeRequestObservation{Meta: meta, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: "same-repo", ProviderBaseURL: providerBase, IID: 17, State: "open", ObservedAt: base.Add(time.Duration(i) * time.Second), LastSeenAt: base})
		m.state.CommitStatusObservations = append(m.state.CommitStatusObservations, domain.CommitStatusObservation{Meta: meta, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: "same-repo", ProviderBaseURL: providerBase, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: "passed", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, ObservedAt: base.Add(time.Duration(i) * time.Second), LastSeenAt: base})
	}
	value, err := s.Query(context.Background(), "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	result := value.(map[string]any)
	if got := result["merge_requests"].([]domain.MergeRequestObservation); len(got) != 2 || got[0].ProviderBaseURL == got[1].ProviderBaseURL {
		t.Fatalf("MR provider instances collapsed: %+v", got)
	}
	if got := result["commit_statuses"].([]GitCommitStatusProjection); len(got) != 2 {
		t.Fatalf("status provider instances collapsed: %+v", got)
	}
}

func TestFeatureGraphMatchesProviderInstanceAndCopiesObservedURL(t *testing.T) {
	_, m, _ := externalFixture(t)
	integration(&m.state, "i").PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://gitlab.example/owner/source/-/merge_requests/17", Status: "open"}}
	registered := registeredRepository(&m.state, "conn", "owner/source")
	if registered == nil {
		t.Fatal("registered repository missing")
	}
	binding := repositoryBinding(&m.state, "source")
	if binding == nil {
		t.Fatal("repository binding missing")
	}
	base := time.Now().UTC()
	for i, item := range []struct{ providerBase, connectionRef, state, url, status string }{
		{registered.ProviderAPIURL, binding.ConnectionID, "open", "https://gitlab.example/observed/17", "passed"},
		{"https://other-gitlab.example/api/v4", "other-connection", "closed", "https://other-gitlab.example/17", "failed"},
	} {
		at := base.Add(time.Duration(i) * time.Second)
		meta := domain.Meta{ID: fmt.Sprintf("mr-instance-%d", i), ProductID: "p", FeatureID: "f"}
		m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, domain.MergeRequestObservation{Meta: meta, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: registered.ID, ProviderBaseURL: item.providerBase, ConnectionRef: item.connectionRef, IID: 17, URL: item.url, State: item.state, HeadSHA: shaHead, ObservedAt: at, LastSeenAt: at})
		m.state.CommitStatusObservations = append(m.state.CommitStatusObservations, domain.CommitStatusObservation{Meta: meta, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: registered.ID, ProviderBaseURL: item.providerBase, ConnectionRef: item.connectionRef, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: item.status, Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, ObservedAt: at, LastSeenAt: at})
	}
	graph, err := featureGraph(m.state, "f")
	if err != nil {
		t.Fatal(err)
	}
	pr := graph.Repositories[0].PullRequests[0]
	if pr.URL != "https://gitlab.example/observed/17" || pr.Status != "OPEN" || pr.PipelineState != "passed" {
		t.Fatalf("graph used another provider instance or lost observed URL: %+v", pr)
	}
}

func TestIntegrationGitCapsOrderByLastSeen(t *testing.T) {
	s, m, _ := externalFixture(t)
	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 51; i++ {
		observed := base.Add(time.Duration(i) * time.Second)
		seen := observed
		if i == 0 {
			seen = time.Now().UTC()
		}
		m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: fmt.Sprintf("mr-cap-%d", i), ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: "repo", IID: i + 1, State: "open", ObservedAt: observed, LastSeenAt: seen})
		m.state.CommitStatusObservations = append(m.state.CommitStatusObservations, domain.CommitStatusObservation{Meta: domain.Meta{ID: fmt.Sprintf("status-cap-%d", i), ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: "repo", CommitStatusSummary: delivery.CommitStatusSummary{SHA: fmt.Sprintf("%040x", i+1), State: "passed", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, ObservedAt: observed, LastSeenAt: seen})
	}
	value, err := s.Query(context.Background(), "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	result := value.(map[string]any)
	mrs := result["merge_requests"].([]domain.MergeRequestObservation)
	statuses := result["commit_statuses"].([]GitCommitStatusProjection)
	if len(mrs) != 50 || mrs[0].IID != 1 || len(statuses) != 50 || statuses[0].SHA != fmt.Sprintf("%040x", 1) {
		t.Fatalf("cap did not prioritize most recently seen snapshots; first MR=%+v first status=%+v", mrs[0], statuses[0])
	}
}

func TestStaleCommitStatusProjectsUnknownInGraphAndGitQuery(t *testing.T) {
	s, m, _ := externalFixture(t)
	pr := domain.PullRequest{ID: "17", RepositoryID: "source", URL: "https://git.example/mr/17", Status: "open"}
	integration(&m.state, "i").PullRequests = []domain.PullRequest{pr}
	seen := time.Now().UTC().Add(-10 * time.Minute)
	binding := repositoryBinding(&m.state, "source")
	registered := registeredRepository(&m.state, binding.ConnectionID, binding.FullName)
	m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "mr-stale", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: registered.ID, IID: 17, State: "open", HeadSHA: shaHead, ObservedAt: seen, LastSeenAt: seen})
	m.state.CommitStatusObservations = append(m.state.CommitStatusObservations, domain.CommitStatusObservation{Meta: domain.Meta{ID: "stale-status", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: registered.ID, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: "passed", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, ObservedAt: seen, LastSeenAt: seen})
	g, err := featureGraph(m.state, "f")
	if err != nil {
		t.Fatal(err)
	}
	projected := g.Repositories[0].PullRequests[0]
	if projected.PipelineState != "unknown" || projected.PipelineLastKnownState != "passed" || projected.PipelineLastSeenAt == "" {
		t.Fatalf("stale feature graph status: %+v", projected)
	}
	value, err := s.Query(context.Background(), "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	status := value.(map[string]any)["commit_statuses"].([]GitCommitStatusProjection)[0]
	if status.State != "unknown" || status.LastKnownState != "passed" || status.LastSeenAt.IsZero() {
		t.Fatalf("stale scoped status: %+v", status)
	}
}

func TestRefreshGitLinkedPRWithoutBranch(t *testing.T) {
	for _, mode := range []string{"pr-only", "both", "failure", "released"} {
		t.Run(mode, func(t *testing.T) {
			s, m, f := externalFixture(t)
			if mode != "both" {
				m.state.IntegrationRevisions = nil
			}
			in := integration(&m.state, "i")
			in.PullRequests = []domain.PullRequest{{ID: "7", RepositoryID: "source", URL: "https://github.com/owner/source/pull/7", Status: "open"}}
			if mode == "released" {
				in.Status = "released"
			}
			p := &fakePRObserver{fakeDelivery: f, fail: mode == "failure"}
			setGitHubProvider(s, p)
			exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
			tickNow(t, s, m)
			op := m.state.Operations[0]
			if mode == "failure" {
				if op.Status != "FAILED" || len(m.state.Memories) != 0 {
					t.Fatal("failed observation was published", op)
				}
				return
			}
			if op.Status != "SUCCEEDED" || p.calls != 1 {
				t.Fatal(op)
			}
			if mode != "both" && (len(m.state.GitObservations) != 0 || len(m.state.IntegrationRevisions) != 0 || len(in.Branches) != 0) {
				t.Fatal("PR observation created deployable source")
			}
			if mode == "both" && len(m.state.GitObservations) != 1 {
				t.Fatal("branch observation lost")
			}
			graph, err := featureGraph(m.state, "f")
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, r := range graph.Repositories {
				for _, pr := range r.PullRequests {
					if pr.ID == "7" {
						found = true
						if pr.Status != "MERGED" || pr.SourceBranch != "deleted-feature" || pr.MergeSHA != shaBase || pr.ObservedAt == "" {
							t.Fatal(pr)
						}
					}
				}
			}
			gitState, err := s.Query(context.Background(), "get_integration_git", "i")
			if err != nil {
				t.Fatal(err)
			}
			if len(gitState.(map[string]any)["pull_requests"].([]GraphPullRequest)) != 1 {
				t.Fatal("MCP git context missing PR")
			}
			if !found {
				t.Fatal("PR absent from graph")
			}
			want := "merged"
			if mode == "released" {
				want = "open"
			}
			if integration(&m.state, "i").PullRequests[0].Status != want {
				t.Fatal("wrong persisted snapshot status")
			}
		})
	}
}

func TestSuccessfulGitRefreshClearsOnlyOlderFailedAttention(t *testing.T) {
	s, m, _ := externalFixture(t)
	now := time.Now().UTC()
	older := now.Add(-time.Minute)
	later := now.Add(time.Minute)
	m.state.Operations = []domain.ExternalOperation{
		{Meta: domain.Meta{ID: "old", ProductID: "p", CreatedAt: older}, IntegrationID: "i", Kind: "REFRESH_GIT", Status: "FAILED", FinishedAt: &older},
		{Meta: domain.Meta{ID: "ok", ProductID: "p", CreatedAt: now}, IntegrationID: "i", Kind: "REFRESH_GIT", Status: "SUCCEEDED", FinishedAt: &now},
		{Meta: domain.Meta{ID: "new", ProductID: "p", CreatedAt: later}, IntegrationID: "i", Kind: "REFRESH_GIT", Status: "FAILED", FinishedAt: &later},
	}
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(value)
	if strings.Contains(string(body), `"id":"old"`) || !strings.Contains(string(body), `"id":"new"`) {
		t.Fatal(string(body))
	}
	if len(m.state.Operations) != 3 {
		t.Fatal("history removed")
	}
}
