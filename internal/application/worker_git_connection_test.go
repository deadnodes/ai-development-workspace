package application

import (
	"context"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

type connectionRefreshGit struct {
	*fakeGitLabMRProvider
	noStatus    bool
	onStatus    func()
	statusReads int
}

func (p *connectionRefreshGit) CommitStatus(ctx context.Context, c delivery.Connection, repo, sha string) (delivery.CommitStatusSummary, error) {
	p.statusReads++
	if p.onStatus != nil {
		p.onStatus()
	}
	if p.noStatus {
		return delivery.CommitStatusSummary{}, delivery.ErrNoStatusData
	}
	return p.fakeGitLabMRProvider.CommitStatus(ctx, c, repo, sha)
}

func TestGitRefreshKeepsEachConnectionSnapshot(t *testing.T) {
	s, m, fake := externalFixture(t)
	primary := connection(&m.state, "conn")
	primary.Config.ProviderKind = "gitlab"
	other := *primary
	other.ID = "conn-b"
	m.state.GitHubConnections = append(m.state.GitHubConnections, other)
	m.state.ConnectionGrants = append(m.state.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ID: "grant-b", ProductID: "p"}, ConnectionID: other.ID})
	in := integration(&m.state, "i")
	in.PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://example.invalid/mr/17", Status: "open"}}
	p := &connectionRefreshGit{fakeGitLabMRProvider: &fakeGitLabMRProvider{fakeDelivery: fake}}
	configureGitLabProvider(s, p)

	refresh := func(automatic bool) {
		t.Helper()
		refreshStatus(t, s, m, automatic)
	}
	p.approval, p.pipelineState = "approved", "passed"
	refresh(false)
	if len(m.state.MergeRequestObservations) != 1 || len(m.state.CommitStatusObservations) != 1 {
		t.Fatal("first connection did not record both observations")
	}
	old := time.Now().UTC().Add(-time.Minute)
	m.state.MergeRequestObservations[0].ObservedAt, m.state.MergeRequestObservations[0].LastSeenAt = old, old
	m.state.CommitStatusObservations[0].ObservedAt, m.state.CommitStatusObservations[0].LastSeenAt = old, old
	aMRID, aStatusID := m.state.MergeRequestObservations[0].ID, m.state.CommitStatusObservations[0].ID

	repositoryBinding(&m.state, "source").ConnectionID = "conn-b"
	p.approval, p.pipelineState = "unknown", "failed"
	refresh(false)
	if len(m.state.MergeRequestObservations) != 2 || len(m.state.CommitStatusObservations) != 2 {
		t.Fatalf("second connection lost a snapshot: MRs=%d statuses=%d", len(m.state.MergeRequestObservations), len(m.state.CommitStatusObservations))
	}
	bMRSeen := m.state.MergeRequestObservations[1].LastSeenAt
	bStatus := &m.state.CommitStatusObservations[1]
	bStatus.ObservedAt = time.Now().UTC().Add(-time.Minute / 2)
	bStatus.LastSeenAt = bStatus.ObservedAt.Add(time.Second)
	bStatusSeen := bStatus.LastSeenAt

	repositoryBinding(&m.state, "source").ConnectionID = "conn"
	p.approval, p.pipelineState = "approved", "passed"
	refresh(true)
	mrs, statuses := m.state.MergeRequestObservations, m.state.CommitStatusObservations
	if len(mrs) != 2 || len(statuses) != 2 || mrs[0].ID != aMRID || statuses[0].ID != aStatusID || !mrs[0].LastSeenAt.After(old) || !statuses[0].LastSeenAt.After(old) || !mrs[1].LastSeenAt.Equal(bMRSeen) || !statuses[1].LastSeenAt.Equal(bStatusSeen) {
		t.Fatalf("return to A did not refresh only A: MRs=%+v statuses=%+v", mrs, statuses)
	}
	gitValue, err := s.Query(context.Background(), "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	git := gitValue.(map[string]any)
	gitMRs := git["merge_requests"].([]domain.MergeRequestObservation)
	gitStatuses := git["commit_statuses"].([]GitCommitStatusProjection)
	if len(gitMRs) != 1 || gitMRs[0].ApprovalState != "approved" || len(gitStatuses) != 1 || gitStatuses[0].State != "passed" {
		t.Fatalf("Git state did not show A: MRs=%+v statuses=%+v", gitMRs, gitStatuses)
	}
	graphValue, err := s.Query(context.Background(), "get_feature_graph", "f")
	if err != nil {
		t.Fatal(err)
	}
	pr := graphValue.(*FeatureGraph).Repositories[0].PullRequests[0]
	if pr.ApprovalState != "approved" || pr.PipelineState != "passed" {
		t.Fatalf("feature graph did not show A: %+v", pr)
	}

	m.state.CommitStatusObservations = m.state.CommitStatusObservations[:1]
	repositoryBinding(&m.state, "source").ConnectionID = "conn-b"
	p.noStatus = true
	reads := p.statusReads
	refresh(true)
	if p.statusReads != reads+1 {
		t.Fatalf("B did not read status after only A had a row: reads=%d", p.statusReads)
	}
	if len(m.state.CommitStatusObservations) != 1 || m.state.CommitStatusObservations[0].State != "passed" {
		t.Fatalf("no status data hid known result: %+v", m.state.CommitStatusObservations)
	}
	gitValue, err = s.Query(context.Background(), "get_integration_git", "i")
	if err != nil {
		t.Fatal(err)
	}
	gitStatuses = gitValue.(map[string]any)["commit_statuses"].([]GitCommitStatusProjection)
	if len(gitStatuses) != 1 || gitStatuses[0].State != "passed" {
		t.Fatalf("Git state hid A after B had no data: %+v", gitStatuses)
	}
	known := m.state.CommitStatusObservations[0]
	m.state.CommitStatusObservations = nil
	p.onStatus = func() {
		m.state.CommitStatusObservations = append(m.state.CommitStatusObservations, known)
		p.onStatus = nil
	}
	refresh(false)
	if len(m.state.CommitStatusObservations) != 1 || m.state.CommitStatusObservations[0].ID != known.ID {
		t.Fatalf("concurrent known result was hidden by unknown: %+v", m.state.CommitStatusObservations)
	}
}

func TestAutomaticRefreshKeepsFinalStatusOfItsConnection(t *testing.T) {
	s, m, f := externalFixture(t)
	p := &connectionRefreshGit{fakeGitLabMRProvider: &fakeGitLabMRProvider{fakeDelivery: f}}
	connection(&m.state, "conn").Config.ProviderKind = "gitlab"
	configureGitLabProvider(s, p)
	now := time.Now().UTC()
	final := *seededStatus(m, "passed", now.Add(-2*time.Minute), now.Add(-time.Minute))
	other := final
	other.ID, other.ConnectionRef, other.State = "other", "conn-b", "failed"
	other.ObservedAt, other.LastSeenAt = now.Add(-time.Second), now.Add(-time.Second)
	m.state.CommitStatusObservations = []domain.CommitStatusObservation{final, other}
	in := integration(&m.state, "i")
	in.Owner, in.Status = "agent/test", "working"
	in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
	refreshStatus(t, s, m, true)
	if p.statusReads != 0 || len(m.state.CommitStatusObservations) != 2 || len(m.state.GitObservations) != 1 {
		t.Fatalf("reads=%d rows=%d", p.statusReads, len(m.state.CommitStatusObservations))
	}
}
