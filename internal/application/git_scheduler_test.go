package application

import (
	"context"
	"errors"
	"fmt"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAutomaticGitScopeAndBackoff(t *testing.T) {
	s, m, _ := externalFixture(t)
	now := time.Now().UTC()
	interval := 2 * time.Minute
	in := integration(&m.state, "i")
	in.Owner = "agent/test"
	in.Status = "working"
	in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
	run := func() {
		t.Helper()
		if err := s.ScheduleGitRefresh(context.Background(), now, interval); err != nil {
			t.Fatal(err)
		}
	}
	run()
	n := len(m.state.Operations)
	if n != 1 || m.state.Operations[0].RequestedBy != autoGitActor {
		t.Fatal(m.state.Operations)
	}
	run()
	if len(m.state.Operations) != n {
		t.Fatal("duplicate pending")
	}
	m.state.Operations[0].Status = "FAILED"
	finished := now
	m.state.Operations[0].FinishedAt = &finished
	now = now.Add(3 * time.Minute)
	run()
	if len(m.state.Operations) != n {
		t.Fatal("backoff ignored")
	}
	now = now.Add(8 * time.Minute)
	run()
	if len(m.state.Operations) != n+1 {
		t.Fatal("backoff never expires")
	}
	// Captured revisions / mere repository membership are not active branch claims.
	in = integration(&m.state, "i")
	in.Branches = nil
	in.PullRequests = nil
	if (&Service{}).autoGitEligible(&m.state, *in) {
		t.Fatal("historical revision activates polling")
	}
	in.Status = "ready"
	in.PullRequests = []domain.PullRequest{{RepositoryID: "source", ID: "1", Status: "open"}}
	if !(&Service{}).autoGitEligible(&m.state, *in) {
		t.Fatal("pending review ignored")
	}
	in.PullRequests[0].Status = "merged"
	if (&Service{}).autoGitEligible(&m.state, *in) {
		t.Fatal("closed PR activates polling")
	}
	in.PullRequests[0].Status = "open"
	in.PullRequests[0].RepositoryID = "unknown"
	if (&Service{}).autoGitEligible(&m.state, *in) {
		t.Fatal("unconfigured repository activates polling")
	}
	in.PullRequests[0].RepositoryID = "source"
	feature(&m.state, in.FeatureID).Status = "completed"
	if (&Service{}).autoGitEligible(&m.state, *in) {
		t.Fatal("completed feature polled")
	}
}

type scopedGitFake struct {
	*fakeDelivery
	deletedBranch bool
}

func (f *scopedGitFake) ObserveBranch(_ context.Context, _ delivery.Connection, _ string, branch string) (delivery.BranchInfo, error) {
	if f.deletedBranch && branch == "feature/work" {
		return delivery.BranchInfo{}, delivery.ErrNotFound
	}
	sha := shaHead
	if branch == "main" {
		sha = shaBase
	}
	return delivery.BranchInfo{Name: branch, SHA: sha}, nil
}
func (f *scopedGitFake) DiscoverBranchPullRequests(context.Context, delivery.Connection, string, string) ([]delivery.PullRequestObservation, error) {
	if f.deletedBranch {
		return nil, nil
	}
	return []delivery.PullRequestObservation{{Number: 7, URL: "https://github.com/owner/source/pull/7", State: "OPEN"}}, nil
}
func (f *scopedGitFake) ObservePullRequest(context.Context, delivery.Connection, string, int) (delivery.PullRequestObservation, error) {
	return delivery.PullRequestObservation{Number: 7, URL: "https://github.com/owner/source/pull/7", State: "OPEN", Head: "feature/work", Base: "main", HeadSHA: shaHead}, nil
}
func TestAutomaticGitDiscoversPRAndObservesBoundBranch(t *testing.T) {
	s, m, f := externalFixture(t)
	s.provider = &scopedGitFake{fakeDelivery: f}
	in := integration(&m.state, "i")
	in.Owner = "agent/test"
	in.Status = "working"
	in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
	if err := s.ScheduleGitRefresh(context.Background(), time.Now().UTC(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	in = integration(&m.state, "i")
	if len(in.PullRequests) != 1 || in.PullRequests[0].ID != "7" || len(m.state.GitObservations) != 1 || m.state.Operations[0].Status != "SUCCEEDED" {
		t.Fatalf("PR=%+v op=%+v", in.PullRequests, m.state.Operations)
	}
}

func TestAutomaticGitTreatsDeletedBranchAsBenign(t *testing.T) {
	s, m, f := externalFixture(t)
	s.provider = &scopedGitFake{fakeDelivery: f, deletedBranch: true}
	in := integration(&m.state, "i")
	in.Owner = "agent/test"
	in.Status = "working"
	in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
	if err := s.ScheduleGitRefresh(context.Background(), time.Now().UTC(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	op := m.state.Operations[0]
	if op.Status != "SUCCEEDED" || !strings.Contains(op.Detail, "skipped 1 deleted branch") {
		t.Fatalf("deleted branch treated as failure: %+v", op)
	}
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	if len(value.([]map[string]any)) != 0 {
		t.Fatalf("deleted branch created attention: %v", value)
	}
}

func TestDeletedBranch404IsNotAttention(t *testing.T) {
	s, m, _ := externalFixture(t)
	now := time.Now().UTC()
	m.state.Operations = []domain.ExternalOperation{{
		Meta: domain.Meta{ID: "deleted", ProductID: "p", CreatedAt: now},
		Kind: "REFRESH_GIT", Status: "FAILED", FinishedAt: &now,
		Detail: "branch observation failed: GitHub GET returned HTTP 404",
	}}
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	if len(value.([]map[string]any)) != 0 {
		t.Fatalf("deleted branch 404 remained actionable: %v", value)
	}
}

type inventoryGitFake struct{ *fakeDelivery }

type failingInventoryGitFake struct {
	*inventoryGitFake
	broken  int
	healthy bool
	onError func()
}

func (f *failingInventoryGitFake) Branches(context.Context, delivery.Connection, string) ([]delivery.BranchInfo, error) {
	branches := []delivery.BranchInfo{{Name: "main", SHA: shaBase}}
	for i := 0; i < f.broken; i++ {
		branches = append(branches, delivery.BranchInfo{Name: fmt.Sprintf("broken-%d", i), SHA: fmt.Sprintf("bad%d", i)})
	}
	if f.healthy {
		branches = append(branches, delivery.BranchInfo{Name: "feature/work", SHA: strings.Repeat("c", 40)})
	}
	return branches, nil
}

func (f *failingInventoryGitFake) Compare(ctx context.Context, c delivery.Connection, repo, base, head string) (delivery.CompareResult, error) {
	if strings.HasPrefix(head, "bad") {
		if f.onError != nil {
			f.onError()
		}
		return delivery.CompareResult{}, errors.New("broken " + strings.Repeat("ж", 5) + strings.Repeat("x", 300))
	}
	return f.inventoryGitFake.Compare(ctx, c, repo, base, head)
}

func (f *inventoryGitFake) Branches(context.Context, delivery.Connection, string) ([]delivery.BranchInfo, error) {
	return []delivery.BranchInfo{{Name: "feature/work", SHA: strings.Repeat("c", 40)}, {Name: "main", SHA: shaBase}}, nil
}

func (f *inventoryGitFake) Compare(_ context.Context, _ delivery.Connection, _ string, base, head string) (delivery.CompareResult, error) {
	return delivery.CompareResult{BaseSHA: base, HeadSHA: head, Ahead: 1, Status: "ahead", Commits: []delivery.CommitInfo{{SHA: head, Message: "Unlinked repository work", URL: "https://example.test/commit/" + head}}}, nil
}

func TestRepositoryGitRefreshFindsUnlinkedCommit(t *testing.T) {
	s, m, f := externalFixture(t)
	s.provider = &inventoryGitFake{f}
	if err := s.ScheduleRepositoryGitRefresh(context.Background(), time.Now().UTC(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if len(m.state.Operations) != 1 || m.state.Operations[0].Kind != "REFRESH_REPOSITORY_GIT" {
		t.Fatalf("operations=%+v", m.state.Operations)
	}
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(m.state.GitObservations) != 1 || m.state.GitObservations[0].IntegrationID != "" {
		t.Fatalf("observations=%+v", m.state.GitObservations)
	}
	items := unlinkedGitCommits(m.state, "p", usualProducts(&m.state))
	if len(items) != 1 || items[0]["reason"] != "UNLINKED_GIT_COMMIT" {
		t.Fatalf("unlinked=%v", items)
	}
}

func TestRepositoryGitCompareFailuresArePartial(t *testing.T) {
	for _, tc := range []struct {
		name         string
		broken       int
		healthy      bool
		cancel       bool
		status       string
		observations int
		failed       string
		named        int
	}{
		{name: "no failures", healthy: true, status: "SUCCEEDED", observations: 1, failed: "0"},
		{name: "one broken branch", broken: 1, healthy: true, status: "SUCCEEDED", observations: 1, failed: "1", named: 1},
		{name: "only five are named", broken: 7, healthy: true, status: "SUCCEEDED", observations: 1, failed: "7", named: 5},
		{name: "every branch broken", broken: 2, status: "FAILED", failed: "2", named: 1},
		{name: "cancelled", broken: 1, healthy: true, cancel: true, status: "RUNNING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, f := externalFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			provider := &failingInventoryGitFake{inventoryGitFake: &inventoryGitFake{f}, broken: tc.broken, healthy: tc.healthy}
			if tc.cancel {
				provider.onError = cancel
			}
			s.provider = provider
			op := domain.ExternalOperation{Meta: domain.Meta{ID: "op", ProductID: "p", CreatedAt: time.Now().UTC()}, Kind: "REFRESH_REPOSITORY_GIT", RepositoryID: "source", Status: "RUNNING", LeaseOwner: "lease"}
			m.state.Operations = []domain.ExternalOperation{op}
			err := s.observeRepositoryGit(ctx, op, "lease")
			if tc.cancel != errors.Is(err, context.Canceled) || !tc.cancel && err != nil {
				t.Fatalf("err=%v", err)
			}
			got := m.state.Operations[0]
			if got.Status != tc.status || len(m.state.GitObservations) != tc.observations {
				t.Fatalf("status=%s detail=%q observations=%d", got.Status, got.Detail, len(m.state.GitObservations))
			}
			if named := strings.Count(got.Detail, "broken ж"); named != tc.named || !utf8.ValidString(got.Detail) {
				t.Fatalf("named=%d detail=%q", named, got.Detail)
			}
			if tc.failed == "" {
				if len(m.state.OperationSteps) != 0 {
					t.Fatalf("steps=%+v", m.state.OperationSteps)
				}
				return
			}
			if evidence := m.state.OperationSteps[len(m.state.OperationSteps)-1].Evidence; evidence["failed_branches"] != tc.failed {
				t.Fatalf("evidence=%v", evidence)
			}
			if tc.broken == 0 && strings.Contains(got.Detail, "failed") {
				t.Fatalf("detail=%q", got.Detail)
			}
		})
	}
}

func TestRepositoryGitScanSkipsUnchangedAndResumesAfterTimeout(t *testing.T) {
	s, m, f := externalFixture(t)
	calls := []string{}
	provider := &slowInventoryGitFake{inventoryGitFake: &inventoryGitFake{f}, calls: &calls, block: "head-2"}
	s.provider = provider
	scan := func(ctx context.Context, opID string) domain.ExternalOperation {
		op := domain.ExternalOperation{Meta: domain.Meta{ID: opID, ProductID: "p", CreatedAt: time.Now().UTC()}, Kind: "REFRESH_REPOSITORY_GIT", RepositoryID: "source", Status: "RUNNING", LeaseOwner: "lease"}
		m.state.Operations = []domain.ExternalOperation{op}
		if err := s.observeRepositoryGit(ctx, op, "lease"); err != nil {
			t.Fatal(err)
		}
		return m.state.Operations[0]
	}
	ctx, cancel := context.WithTimeout(context.Background(), repositoryScanSaveReserve+100*time.Millisecond)
	defer cancel()
	if got := scan(ctx, "first"); got.Status != "SUCCEEDED" || len(m.state.GitObservations) != 2 || !strings.Contains(got.Detail, "2 branches left") {
		t.Fatalf("status=%s detail=%q observations=%d", got.Status, got.Detail, len(m.state.GitObservations))
	}
	provider.block, calls = "", nil
	// The comparison that used up the time goes last.
	if got := scan(context.Background(), "second"); got.Status != "SUCCEEDED" || strings.Join(calls, ",") != "head-3,head-2" || len(m.state.GitObservations) != 4 {
		t.Fatalf("status=%s calls=%v observations=%d", got.Status, calls, len(m.state.GitObservations))
	}
	calls = nil
	if got := scan(context.Background(), "third"); got.Status != "SUCCEEDED" || len(calls) != 0 || len(m.state.GitObservations) != 4 {
		t.Fatalf("status=%s calls=%v observations=%d", got.Status, calls, len(m.state.GitObservations))
	}
}

type slowInventoryGitFake struct {
	*inventoryGitFake
	calls *[]string
	block string
	fail  map[string]bool
	heads map[int]string
}

func (f *slowInventoryGitFake) Branches(context.Context, delivery.Connection, string) ([]delivery.BranchInfo, error) {
	branches := []delivery.BranchInfo{{Name: "main", SHA: shaBase}}
	for i := 0; i < 4; i++ {
		head := fmt.Sprintf("head-%d", i)
		if f.heads[i] != "" {
			head = f.heads[i]
		}
		branches = append(branches, delivery.BranchInfo{Name: fmt.Sprintf("feature-%d", i), SHA: head})
	}
	return branches, nil
}

func (f *slowInventoryGitFake) Compare(ctx context.Context, c delivery.Connection, repo, base, head string) (delivery.CompareResult, error) {
	*f.calls = append(*f.calls, head)
	if f.fail[head] {
		return delivery.CompareResult{}, errors.New("broken")
	}
	if head == f.block {
		<-ctx.Done()
		return delivery.CompareResult{}, ctx.Err()
	}
	return f.inventoryGitFake.Compare(ctx, c, repo, base, head)
}

func TestRepositoryGitScheduleReachesTheTail(t *testing.T) {
	const repositories = 40
	st := domain.EmptyState()
	st.GitHubConnections = []domain.GitHubConnection{{Meta: domain.Meta{ID: "conn"}}}
	st.ConnectionGrants = []domain.ConnectionGrant{{Meta: domain.Meta{ID: "grant", ProductID: "p"}, ConnectionID: "conn"}}
	for i := 0; i < repositories; i++ {
		name := fmt.Sprintf("repo-%02d", i)
		st.RepositoryBindings = append(st.RepositoryBindings, domain.RepositoryBinding{Meta: domain.Meta{ID: name, ProductID: "p"}, RepositoryID: name, ConnectionID: "conn", Role: "APPLICATION"})
	}
	now := time.Now().UTC()
	scanned := map[string]bool{}
	for tick := 0; tick < 14; tick++ {
		for _, op := range (&Service{}).planRepositoryGitRefresh(&st, now, 2*time.Minute).operations {
			finished := now.Add(time.Second)
			op.ID, op.Status, op.FinishedAt = fmt.Sprintf("%d-%s", tick, op.RepositoryID), "SUCCEEDED", &finished
			st.Operations = append(st.Operations, op)
			scanned[op.RepositoryID] = true
		}
		now = now.Add(15 * time.Second)
	}
	if len(scanned) != repositories {
		t.Fatalf("scanned %d of %d repositories", len(scanned), repositories)
	}
}

func TestRepositoryGitScanMovesFailedBranchesBack(t *testing.T) {
	s, m, f := externalFixture(t)
	calls := []string{}
	fake := &slowInventoryGitFake{inventoryGitFake: &inventoryGitFake{f}, calls: &calls, fail: map[string]bool{"head-0": true, "head-1": true}}
	s.provider = fake
	scan := func(want string) string {
		calls = nil
		op := domain.ExternalOperation{Meta: domain.Meta{ID: "op", ProductID: "p", CreatedAt: time.Now().UTC()}, Kind: "REFRESH_REPOSITORY_GIT", RepositoryID: "source", Status: "RUNNING", LeaseOwner: "lease"}
		m.state.Operations = []domain.ExternalOperation{op}
		if err := s.observeRepositoryGit(context.Background(), op, "lease"); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(calls, ","); got != want {
			t.Fatalf("calls=%s want=%s", got, want)
		}
		return m.state.Operations[0].Status
	}
	if status := scan("head-0,head-1,head-2,head-3"); status != "SUCCEEDED" {
		t.Fatal(status)
	}
	// Nothing needed could be read, although two branches are unchanged.
	if status := scan("head-0,head-1"); status != "FAILED" {
		t.Fatal(status)
	}
	// A new head goes before branches that failed.
	fake.heads = map[int]string{3: "head-3b"}
	if status := scan("head-3b,head-0,head-1"); status != "SUCCEEDED" {
		t.Fatal(status)
	}
	// Returning to the older head is a new latest observation.
	fake.heads = nil
	scan("head-3,head-0,head-1")
	if got := latestBranchObservations(m.state.GitObservations, "p", "source")["feature-3"].HeadCommit; got != "head-3" {
		t.Fatalf("latest head=%s", got)
	}
}
