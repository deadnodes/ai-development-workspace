package application

import (
	"context"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

type scriptedStatusGit struct {
	*fakeDelivery
	sha     string
	answers []delivery.CommitStatusSummary
	noData  bool
	reads   int
	onRead  func()
}

func (p *scriptedStatusGit) ObserveBranch(ctx context.Context, c delivery.Connection, repo, branch string) (delivery.BranchInfo, error) {
	if branch == "feature/work" && p.sha != "" {
		return delivery.BranchInfo{Name: branch, SHA: p.sha}, nil
	}
	return p.fakeDelivery.ObserveBranch(ctx, c, repo, branch)
}

func (p *scriptedStatusGit) CommitStatus(_ context.Context, _ delivery.Connection, _ string, sha string) (delivery.CommitStatusSummary, error) {
	p.reads++
	if p.onRead != nil {
		p.onRead()
	}
	if p.noData {
		return delivery.CommitStatusSummary{}, delivery.ErrNoStatusData
	}
	answer := p.answers[0]
	if len(p.answers) > 1 {
		p.answers = p.answers[1:]
	}
	answer.SHA = sha
	return answer, nil
}

func statusRefreshFixture(t *testing.T, host string) (*Service, *memoryStore, *scriptedStatusGit) {
	t.Helper()
	s, m, f := externalFixture(t)
	p := &scriptedStatusGit{fakeDelivery: f, answers: []delivery.CommitStatusSummary{{State: "passed", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}}}
	in := integration(&m.state, "i")
	in.Owner, in.Status = "agent/test", "working"
	in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
	if host == "gitlab" {
		connection(&m.state, "conn").Config.ProviderKind = "gitlab"
		configureGitLabProvider(s, p)
	} else {
		setGitHubProvider(s, p)
	}
	return s, m, p
}

func refreshStatus(t *testing.T, s *Service, m *memoryStore, automatic bool) {
	t.Helper()
	exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
	if automatic {
		m.state.Operations[len(m.state.Operations)-1].RequestedBy = autoGitActor
	}
	tickNow(t, s, m)
	if op := m.state.Operations[len(m.state.Operations)-1]; op.Status != "SUCCEEDED" {
		t.Fatalf("refresh: %+v", op)
	}
}

func seededStatus(m *memoryStore, state string, observed, seen time.Time) *domain.CommitStatusObservation {
	row := domain.CommitStatusObservation{Meta: domain.Meta{ID: "seed-status", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), ConnectionRef: "conn", ProviderBaseURL: connection(&m.state, "conn").Config.APIURL, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: state, Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, ObservedAt: observed, LastSeenAt: seen}
	m.state.CommitStatusObservations = []domain.CommitStatusObservation{row}
	return &m.state.CommitStatusObservations[0]
}

func TestAutomaticCommitStatusNeedsTwoEqualReads(t *testing.T) {
	for _, host := range []string{"github", "gitlab"} {
		for _, changed := range []bool{false, true} {
			t.Run(host+map[bool]string{false: "/equal", true: "/changed"}[changed], func(t *testing.T) {
				s, m, p := statusRefreshFixture(t, host)
				if changed {
					p.answers = []delivery.CommitStatusSummary{{State: "passed"}, {State: "failed"}, {State: "failed"}}
				}
				refreshStatus(t, s, m, true)
				refreshStatus(t, s, m, true)
				if got := len(m.state.CommitStatusObservations); got != map[bool]int{false: 1, true: 2}[changed] {
					t.Fatalf("rows after second read = %d, changed = %v", got, changed)
				}
				seen := m.state.CommitStatusObservations[len(m.state.CommitStatusObservations)-1].LastSeenAt
				refreshStatus(t, s, m, true)
				want := 2
				if changed {
					want = 3
				}
				if p.reads != want {
					t.Fatalf("status reads = %d, want %d", p.reads, want)
				}
				if !changed && !m.state.CommitStatusObservations[0].LastSeenAt.Equal(seen) {
					t.Fatal("skipped read changed LastSeenAt")
				}
			})
		}
	}
}

func TestAutomaticCommitStatusReadPolicy(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name, state          string
		age, seenAfter       time.Duration
		statuses             []delivery.CommitStatusItem
		pipelines            []delivery.PipelineSummary
		newSHA, manual, read bool
	}{
		{name: "pending", state: "pending", age: 10 * time.Minute, read: true},
		{name: "failed check running", state: "failed", age: 10 * time.Minute, seenAfter: time.Second, statuses: []delivery.CommitStatusItem{{Status: "running"}}, read: true},
		{name: "new SHA", state: "passed", age: 10 * time.Minute, seenAfter: time.Second, newSHA: true, read: true},
		{name: "manual final", state: "passed", age: 10 * time.Minute, seenAfter: time.Second, manual: true, read: true},
		{name: "unknown young", state: "unknown", age: 59 * time.Minute, read: true},
		{name: "unknown old", state: "unknown", age: 61 * time.Minute},
		{name: "latest pipeline passed", state: "passed", age: 10 * time.Minute, seenAfter: time.Second, pipelines: []delivery.PipelineSummary{{Status: "passed"}, {Status: "running"}}},
		{name: "latest pipeline running", state: "passed", age: 10 * time.Minute, seenAfter: time.Second, pipelines: []delivery.PipelineSummary{{Status: "running"}}, read: true},
	}
	for _, host := range []string{"github", "gitlab"} {
		for _, tc := range tests {
			t.Run(host+"/"+tc.name, func(t *testing.T) {
				s, m, p := statusRefreshFixture(t, host)
				observed := now.Add(-tc.age)
				row := seededStatus(m, tc.state, observed, observed.Add(tc.seenAfter))
				row.Statuses, row.Pipelines = tc.statuses, tc.pipelines
				if tc.newSHA {
					p.sha = shaBase
				}
				refreshStatus(t, s, m, !tc.manual)
				if (p.reads == 1) != tc.read {
					t.Fatalf("status reads = %d, want read %v", p.reads, tc.read)
				}
			})
		}
	}
}

func TestManualRestartedCommitStatusRemainsOpen(t *testing.T) {
	s, m, p := statusRefreshFixture(t, "github")
	old := time.Now().UTC().Add(-10 * time.Minute)
	seededStatus(m, "passed", old, old.Add(time.Second))
	p.answers = []delivery.CommitStatusSummary{{State: "running"}, {State: "passed"}, {State: "passed"}}
	refreshStatus(t, s, m, false)
	refreshStatus(t, s, m, true)
	refreshStatus(t, s, m, true)
	refreshStatus(t, s, m, true)
	if p.reads != 3 || len(m.state.CommitStatusObservations) != 3 || !m.state.CommitStatusObservations[2].LastSeenAt.After(m.state.CommitStatusObservations[2].ObservedAt) {
		t.Fatalf("restarted CI reads=%d rows=%+v", p.reads, m.state.CommitStatusObservations)
	}
}

func TestNoCommitStatusDataOnlySeedsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name        string
		age         time.Duration
		known, race bool
		reads, rows int
	}{
		{name: "new", reads: 2, rows: 1},
		{name: "old unknown", age: 61 * time.Minute, reads: 0, rows: 1},
		{name: "known", known: true, reads: 1, rows: 1},
		{name: "concurrent known", race: true, reads: 1, rows: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, p := statusRefreshFixture(t, "github")
			p.noData = true
			if tc.age > 0 || tc.known {
				state := "unknown"
				if tc.known {
					state = "passed"
				}
				at := time.Now().UTC().Add(-tc.age)
				seededStatus(m, state, at, at)
			}
			if tc.race {
				p.onRead = func() { seededStatus(m, "passed", time.Now().UTC(), time.Now().UTC()) }
			}
			refreshStatus(t, s, m, true)
			if tc.name == "new" {
				if len(m.state.CommitStatusObservations) != 1 {
					t.Fatalf("no data rows: %+v", m.state.CommitStatusObservations)
				}
				row := m.state.CommitStatusObservations[0]
				if row.State != "unknown" || row.Pipelines == nil || row.Statuses == nil {
					t.Fatalf("no data row: %+v", row)
				}
				refreshStatus(t, s, m, true)
			}
			if p.reads != tc.reads || len(m.state.CommitStatusObservations) != tc.rows || tc.known && m.state.CommitStatusObservations[0].State != "passed" || tc.race && m.state.CommitStatusObservations[0].State != "passed" {
				t.Fatalf("reads=%d rows=%+v", p.reads, m.state.CommitStatusObservations)
			}
		})
	}
}

func TestFinalCommitStatusRemainsVisibleAfterFreshness(t *testing.T) {
	for _, tc := range []struct {
		name, state, want string
		final             bool
	}{
		{name: "final passed", state: "passed", want: "passed", final: true},
		{name: "single passed", state: "passed", want: "unknown"},
		{name: "running", state: "running", want: "unknown", final: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := statusRefreshFixture(t, "github")
			in := integration(&m.state, "i")
			in.PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", Status: "open"}}
			at := time.Now().UTC().Add(-10 * time.Minute)
			seen := at
			if tc.final {
				seen = at.Add(time.Second)
			}
			row := seededStatus(m, tc.state, at, seen)
			m.state.MergeRequestObservations = []domain.MergeRequestObservation{{Meta: domain.Meta{ID: "mr", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: row.RegisteredRepositoryID, ProviderBaseURL: row.ProviderBaseURL, IID: 17, State: "open", HeadSHA: shaHead, ObservedAt: at, LastSeenAt: at}}
			graph, err := featureGraph(m.state, "f")
			if err != nil {
				t.Fatal(err)
			}
			git, err := s.Query(context.Background(), "get_integration_git", "i")
			if err != nil {
				t.Fatal(err)
			}
			projected := git.(map[string]any)["commit_statuses"].([]GitCommitStatusProjection)[0]
			if graph.Repositories[0].PullRequests[0].PipelineState != tc.want || projected.State != tc.want || !projected.ObservedAt.Equal(at) || !projected.LastSeenAt.Equal(seen) {
				t.Fatalf("graph=%+v git=%+v", graph.Repositories[0].PullRequests[0], projected)
			}
		})
	}
}
