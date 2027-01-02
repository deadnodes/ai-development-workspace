package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/plugins"
)

type noReadGitRefreshStore struct {
	*persistence.SQLiteStore
	t *testing.T
}

func (s *noReadGitRefreshStore) Read(context.Context) (domain.State, error) {
	s.t.Fatal("refresh copied the full state")
	return domain.State{}, nil
}

type viewRefreshProvider struct {
	*fakeDelivery
	started     chan struct{}
	release     chan struct{}
	statusCalls int
	locators    []string
	branchPRs   bool
	fail        bool
}

func (p *viewRefreshProvider) Compare(ctx context.Context, c delivery.Connection, locator, base, head string) (delivery.CompareResult, error) {
	if p.started != nil {
		close(p.started)
		<-p.release
	}
	p.locators = append(p.locators, locator)
	if p.fail {
		return delivery.CompareResult{}, errors.New("invented compare failure")
	}
	return delivery.CompareResult{Ahead: 1, Status: "ahead", Commits: []delivery.CommitInfo{{SHA: head}}}, nil
}

func (p *viewRefreshProvider) ObservePullRequest(_ context.Context, _ delivery.Connection, locator string, n int) (delivery.PullRequestObservation, error) {
	p.locators = append(p.locators, locator)
	return delivery.PullRequestObservation{Number: n, URL: "https://example.invalid/pr/7", Title: "Change", State: "OPEN", Head: "feature/work", Base: "main", HeadSHA: shaHead}, nil
}

func (p *viewRefreshProvider) DiscoverBranchPullRequests(context.Context, delivery.Connection, string, string) ([]delivery.PullRequestObservation, error) {
	if p.branchPRs {
		return []delivery.PullRequestObservation{{Number: 7, URL: "https://example.invalid/pr/7", State: "OPEN"}}, nil
	}
	return nil, nil
}

func (p *viewRefreshProvider) CommitStatus(_ context.Context, _ delivery.Connection, locator, sha string) (delivery.CommitStatusSummary, error) {
	p.statusCalls++
	p.locators = append(p.locators, locator)
	return delivery.CommitStatusSummary{SHA: sha, State: "passed", Pipelines: []delivery.PipelineSummary{{Status: "passed"}}, Statuses: []delivery.CommitStatusItem{{Name: "check", Status: "passed"}}}, nil
}

func gitViewService(store Store, p *viewRefreshProvider) *Service {
	s := NewWithProvider(store, p)
	s.ConfigurePlugins(plugins.Config{GitHub: p, GitLab: p, Gitea: p})
	return s
}

func gitViewSeed(t *testing.T, kind, mode string) domain.State {
	t.Helper()
	_, m, _ := externalFixture(t)
	st := cloneWorkerState(t, m.state)
	connection(&st, "conn").Config.ProviderKind = kind
	in := integration(&st, "i")
	in.Owner, in.Status = "agent/test", "working"
	in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
	in.PullRequests = []domain.PullRequest{{RepositoryID: "source", ID: "7", URL: "https://example.invalid/pr/7", Status: "open"}}
	switch mode {
	case "manual-revision":
		in.Branches = nil
		in.PullRequests = nil
	case "automatic-closed":
		in.PullRequests[0].Status = "closed"
		old := domain.CommitStatusObservation{Meta: domain.Meta{ID: "old", ProductID: "p"}, IntegrationID: "i", RegisteredRepositoryID: historyRepositoryID(&st, "source"), ConnectionRef: "conn", ProviderBaseURL: connection(&st, "conn").Config.APIURL, CommitStatusSummary: delivery.CommitStatusSummary{SHA: shaHead, State: "passed", Pipelines: []delivery.PipelineSummary{{Status: "passed"}}}, ObservedAt: time.Now().Add(-time.Minute), LastSeenAt: time.Now()}
		pending := old
		pending.ID, pending.State, pending.LastSeenAt = "earlier", "pending", old.ObservedAt
		st.CommitStatusObservations = append(st.CommitStatusObservations, pending)
		st.CommitStatusObservations = append(st.CommitStatusObservations, old)
	case "detached", "scan-detached":
		now := time.Now()
		repositoryByID(&st, "source").DetachedAt = &now
	case "no-grant", "scan-no-grant":
		connection(&st, "conn").ProductID = "other"
		st.ConnectionGrants = nil
	case "renamed":
		repositoryBinding(&st, "source").FullName = "old/name"
		st.RegisteredRepositories[0].FullName = "new/name"
	case "last-binding", "scan-last-binding":
		st.RegisteredRepositories[0].ProviderRepositoryID = 0
		st.RepositoryBindings = append(st.RepositoryBindings, domain.RepositoryBinding{Meta: domain.Meta{ID: "later", ProductID: "p"}, RepositoryID: "source", ConnectionID: "conn", FullName: "new/name", Role: "APPLICATION", DefaultBranch: "main"})
	case "missing":
		st.Integrations = nil
	case "ineligible":
		in.Owner, in.PullRequests = "", nil
	case "mixed-off":
		st.GitHubConnections = append(st.GitHubConnections, domain.GitHubConnection{Meta: domain.Meta{ID: "off-conn", ProductID: "p"}, Config: delivery.Connection{ProviderKind: "gitlab"}})
		st.RepositoryBindings = append(st.RepositoryBindings, domain.RepositoryBinding{Meta: domain.Meta{ID: "off-binding", ProductID: "p"}, RepositoryID: "off-repo", ConnectionID: "off-conn", FullName: "example/off", Role: "APPLICATION", DefaultBranch: "main"})
		st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ID: "off-choice", ProductID: "p"}, PluginID: "gitlab", Enabled: false})
		in.Branches = append([]domain.Branch{{RepositoryID: "off-repo", Name: "feature/off"}}, in.Branches...)
	case "scan-unchanged":
		st.GitObservations = append(st.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: "prior", ProductID: "p"}, RepositoryID: "source", Branch: "feature/work", HeadCommit: shaHead, MainCommit: shaBase, Status: "ahead", ObservedAt: time.Now().Add(-time.Minute), Commits: []delivery.CommitInfo{{SHA: shaHead}}})
	case "scan-links":
		feature := st.Features[0]
		feature.ID = "f2"
		st.Features = append(st.Features, feature)
		linked := *in
		linked.ID, linked.FeatureID = "i2", "f2"
		foreign := linked
		foreign.ID, foreign.ProductID = "foreign", "other"
		st.Integrations = append(st.Integrations, linked, foreign)
	}
	opKind := "REFRESH_GIT"
	if strings.HasPrefix(mode, "scan") {
		opKind = "REFRESH_REPOSITORY_GIT"
	}
	op := workerOp("refresh", opKind, time.Time{})
	op.ProductID, op.IntegrationID, op.RepositoryID = "p", "i", "source"
	if mode == "automatic-closed" || mode == "ineligible" {
		op.RequestedBy = autoGitActor
	}
	st.Operations = []domain.ExternalOperation{op}
	return st
}

func gitViewTick(t *testing.T, s *Service) {
	t.Helper()
	worked, err := s.Tick(context.Background())
	if err != nil || !worked {
		t.Fatalf("Tick: worked=%v err=%v", worked, err)
	}
}

// The expected values were first taken from the code that read the full copy.
func TestGitRefreshViewKeepsResults(t *testing.T) {
	const observed = "Observed 1 branches and 1 pull requests without modifying source history"
	const branchOnly = "Observed 1 branches and 0 pull requests without modifying source history"
	const scanned = "Scanned 1 branches; recorded 0 unlinked commits"
	linked := []string{"feature/work i f"}
	for _, tc := range []struct {
		kind, mode, deployment, detail string
		locators                       []string
		observations                   []string // branch, Integration, Feature
		mergeRequests, statuses        int
		statusCalls, revisions         int
	}{
		{"github", "normal", "SUCCEEDED", observed, []string{"42", "42", "42"}, linked, 1, 1, 1, 1},
		{"gitlab", "normal", "SUCCEEDED", observed, []string{"42", "42", "42"}, linked, 1, 1, 1, 1},
		{"gitea", "normal", "SUCCEEDED", observed, []string{"42", "42", "42"}, linked, 1, 1, 1, 1},
		{"github", "manual-revision", "SUCCEEDED", branchOnly, []string{"42", "42"}, linked, 0, 1, 1, 1},
		{"github", "automatic-closed", "SUCCEEDED", branchOnly, []string{"42"}, linked, 0, 2, 0, 1},
		{"github", "detached", "BLOCKED", "pull request repository has no imported provider binding", nil, nil, 0, 0, 0, 1},
		{"github", "no-grant", "BLOCKED", "validation: product has no grant for instance connection", nil, nil, 0, 0, 0, 1},
		{"github", "renamed", "SUCCEEDED", observed, []string{"42", "42", "42"}, linked, 1, 1, 1, 1},
		{"github", "last-binding", "SUCCEEDED", observed, []string{"new/name", "new/name", "new/name"}, linked, 1, 1, 1, 1},
		{"github", "missing", "FAILED", "integration missing", nil, nil, 0, 0, 0, 1},
		{"github", "ineligible", "SUCCEEDED", "Automatic Git scope is no longer active", nil, nil, 0, 0, 0, 1},
		{"github", "mixed-off", "SUCCEEDED", observed, []string{"42", "42", "42"}, linked, 1, 1, 1, 1},
		{"github", "scan", "SUCCEEDED", scanned, []string{"42"}, linked, 0, 0, 0, 1},
		{"gitlab", "scan", "SUCCEEDED", scanned, []string{"42"}, linked, 0, 0, 0, 1},
		{"gitea", "scan", "SUCCEEDED", scanned, []string{"42"}, linked, 0, 0, 0, 1},
		{"github", "scan-failed", "FAILED", "compare feature/work failed: invented compare failure", []string{"42"}, nil, 0, 0, 0, 1},
		{"github", "scan-detached", "BLOCKED", "attached code repository missing", nil, nil, 0, 0, 0, 1},
		{"github", "scan-no-grant", "BLOCKED", "validation: product has no grant for instance connection", nil, nil, 0, 0, 0, 1},
		{"github", "scan-last-binding", "SUCCEEDED", scanned, []string{"new/name"}, linked, 0, 0, 0, 1},
		{"github", "scan-unchanged", "SUCCEEDED", scanned, nil, []string{"feature/work  "}, 0, 0, 0, 1},
		{"github", "scan-links", "SUCCEEDED", scanned, []string{"42"}, []string{"feature/work i2 f2"}, 0, 0, 0, 1},
	} {
		t.Run(tc.kind+"/"+tc.mode, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "state.db")
			sqlite, err := persistence.OpenSQLite(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer sqlite.Close()
			seed := gitViewSeed(t, tc.kind, tc.mode)
			if err := sqlite.Update(ctx, func(st *domain.State) error { *st = seed; return nil }); err != nil {
				t.Fatal(err)
			}
			provider := &viewRefreshProvider{fakeDelivery: &fakeDelivery{}, fail: tc.mode == "scan-failed", branchPRs: tc.mode == "automatic-closed"}
			gitViewTick(t, gitViewService(&noReadGitRefreshStore{SQLiteStore: sqlite, t: t}, provider))
			got, err := sqlite.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			op := got.Operations[0]
			observations := []string{}
			for _, row := range got.GitObservations {
				observations = append(observations, strings.Join([]string{row.Branch, row.IntegrationID, row.FeatureID}, " "))
			}
			if op.DeploymentState != tc.deployment || op.Detail != tc.detail {
				t.Errorf("operation %s %q", op.DeploymentState, op.Detail)
			}
			if !slices.Equal(provider.locators, tc.locators) || !slices.Equal(observations, tc.observations) {
				t.Errorf("read %q, observed %q", provider.locators, observations)
			}
			if len(got.MergeRequestObservations) != tc.mergeRequests || len(got.CommitStatusObservations) != tc.statuses || provider.statusCalls != tc.statusCalls || len(got.IntegrationRevisions) != tc.revisions {
				t.Errorf("merge requests %d, statuses %d, status calls %d, revisions %d", len(got.MergeRequestObservations), len(got.CommitStatusObservations), provider.statusCalls, len(got.IntegrationRevisions))
			}
			// A refresh that changed the borrowed state would differ from the file.
			other, err := persistence.OpenSQLite(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			stored, err := other.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cached, _ := json.Marshal(got)
			file, _ := json.Marshal(stored)
			if string(cached) != string(file) {
				t.Error("the cached state differs from the stored one")
			}
		})
	}
}

func TestGitRefreshViewKeepsConcurrentIntegrationEdit(t *testing.T) {
	for _, mode := range []string{"normal", "scan"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			sqlite, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer sqlite.Close()
			seed := gitViewSeed(t, "github", mode)
			if err := sqlite.Update(ctx, func(st *domain.State) error { *st = seed; return nil }); err != nil {
				t.Fatal(err)
			}
			provider := &viewRefreshProvider{fakeDelivery: &fakeDelivery{}, started: make(chan struct{}), release: make(chan struct{})}
			s := gitViewService(&noReadGitRefreshStore{SQLiteStore: sqlite, t: t}, provider)
			done := make(chan error, 1)
			go func() { _, err := s.Tick(ctx); done <- err }()
			select {
			case <-provider.started:
			case <-time.After(5 * time.Second):
				t.Fatal("provider was not called")
			}
			if _, err := s.Execute(ctx, domain.Command{Action: "update_integration", Actor: "agent", IntegrationID: "i", Data: map[string]any{"title": "Concurrent title", "branches": []domain.Branch{{RepositoryID: "source", Name: "feature/work"}, {RepositoryID: "source", Name: "feature/next"}}}}); err != nil {
				t.Fatal(err)
			}
			before, err := sqlite.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(before.GitObservations) != 0 {
				t.Fatal("refresh mutated the cached state during provider call")
			}
			close(provider.release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			after, err := sqlite.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			in := integration(&after, "i")
			if in.Title != "Concurrent title" || len(in.Branches) != 2 || len(after.GitObservations) != 1 {
				t.Fatalf("concurrent edit lost: %+v observations=%d", in, len(after.GitObservations))
			}
		})
	}
}

func TestRepositoryScanReadsLongestUnreadFirst(t *testing.T) {
	s, m, f := externalFixture(t)
	calls := []string{}
	setGitHubProvider(s, &slowInventoryGitFake{inventoryGitFake: &inventoryGitFake{f}, calls: &calls})
	now := time.Now().UTC()
	// Same heads, older base: only the age of the last reading orders them.
	for i, age := range []time.Duration{time.Hour, 3 * time.Hour, 2 * time.Hour, 4 * time.Hour} {
		m.state.GitObservations = append(m.state.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: fmt.Sprint("old-", i), ProductID: "p"}, RepositoryID: "source", Branch: fmt.Sprintf("feature-%d", i), HeadCommit: fmt.Sprintf("head-%d", i), MainCommit: "older", ObservedAt: now.Add(-age)})
	}
	op := workerOp("scan", "REFRESH_REPOSITORY_GIT", time.Time{})
	op.ProductID, op.RepositoryID = "p", "source"
	m.state.Operations = []domain.ExternalOperation{op}
	gitViewTick(t, s)
	if got := strings.Join(calls, ","); got != "head-3,head-1,head-2,head-0" {
		t.Fatalf("order %s", got)
	}
}
