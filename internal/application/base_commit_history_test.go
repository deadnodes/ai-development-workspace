package application

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

// commitFake is a linear base branch, oldest commit first. Like the provider it
// answers with an empty list for a commit it does not have.
type commitFake struct {
	*historyFake
	branch           []delivery.CommitInfo
	err              error
	pages            int
	observedBranches []string
}

func (f *commitFake) index(sha string) int {
	return slices.IndexFunc(f.branch, func(c delivery.CommitInfo) bool { return c.SHA == sha })
}

func (f *commitFake) ObserveBranch(_ context.Context, _ delivery.Connection, _ string, branch string) (delivery.BranchInfo, error) {
	f.observedBranches = append(f.observedBranches, branch)
	if f.err != nil {
		return delivery.BranchInfo{}, f.err
	}
	return delivery.BranchInfo{Name: branch, SHA: f.branch[len(f.branch)-1].SHA}, nil
}

func (f *commitFake) DiscoverBranchPullRequests(context.Context, delivery.Connection, string, string) ([]delivery.PullRequestObservation, error) {
	return nil, nil
}

func (f *commitFake) CommitExists(_ context.Context, _ delivery.Connection, _, sha string) (bool, error) {
	return f.index(sha) >= 0, nil
}

func (f *commitFake) ListCommits(_ context.Context, _ delivery.Connection, _, from, to string, since time.Time, page int) ([]delivery.CommitInfo, bool, error) {
	f.pages++
	rows := []delivery.CommitInfo{}
	if from != "" && f.index(from) < 0 {
		return rows, false, nil
	}
	for i := f.index(to); i >= 0 && f.branch[i].SHA != from; i-- {
		if from != "" || !f.branch[i].CommittedAt.Before(since) {
			rows = append(rows, f.branch[i])
		}
	}
	start := min((page-1)*100, len(rows))
	rows = rows[start:min(start+100, len(rows))]
	return rows, len(rows) == 100, nil
}

func commitFixture(t *testing.T) (*Service, *memoryStore, *commitFake) {
	t.Helper()
	s, m, f, _, _ := historyFixture(t)
	fake := &commitFake{historyFake: f}
	setGitHubProvider(s, fake)
	// One repository is enough here.
	m.state.RepositoryBindings = slices.DeleteFunc(m.state.RepositoryBindings, func(b domain.RepositoryBinding) bool { return b.RepositoryID != "source" })
	return s, m, fake
}

func (f *commitFake) push(count int, at time.Time) {
	for range count {
		n := len(f.branch)
		f.branch = append(f.branch, delivery.CommitInfo{SHA: fmt.Sprintf("%s-%d", at.Format("0102"), n), Message: fmt.Sprintf("Commit %d", n), Author: "dev", CommittedAt: at})
	}
}

func recordedCommits(t *testing.T, m *memoryStore) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, row := range m.state.BaseCommits {
		if out[row.SHA] {
			t.Fatalf("commit %s recorded twice", row.SHA)
		}
		out[row.SHA] = true
	}
	return out
}

func TestBaseCommitsBackfillSurvivesRestartAndPushes(t *testing.T) {
	s, m, f := commitFixture(t)
	f.push(1, historyNow.AddDate(-1, 0, 0))
	f.push(1130, historyNow.Add(-time.Hour))
	for pass := range 4 {
		s = NewWithProvider(m, f)
		syncHistory(t, s, historyNow.Add(time.Duration(pass)*time.Minute))
		if pass == 0 {
			if len(m.state.BaseCommits) != 500 {
				t.Fatalf("one pass took %d commits", len(m.state.BaseCommits))
			}
			f.push(3, historyNow)
		}
	}
	got := recordedCommits(t, m)
	if len(got) != 1133 || got[f.branch[0].SHA] {
		t.Fatalf("recorded %d commits, the one before the window: %v", len(got), got[f.branch[0].SHA])
	}
	before, pages := snapshotHash(m.state), f.pages
	syncHistory(t, s, historyNow.Add(5*time.Minute))
	if snapshotHash(m.state) != before || f.pages != pages {
		t.Fatal("a pass without new commits read pages or wrote state")
	}
	// An old commit merged today is outside the window but is recorded.
	f.push(1, historyNow.AddDate(-2, 0, 0))
	syncHistory(t, s, historyNow.Add(6*time.Minute))
	if !recordedCommits(t, m)[f.branch[len(f.branch)-1].SHA] {
		t.Fatal("an old commit merged today was missed")
	}
}

func TestBaseCommitsKeepTheirBranchWhenBaseChanges(t *testing.T) {
	s, m, f := commitFixture(t)
	f.push(700, historyNow.Add(-2*time.Hour))
	syncHistory(t, s, historyNow)
	repositoryBinding(&m.state, "source").BaseBranch = "trunk"
	syncHistory(t, s, historyNow.Add(time.Minute))
	f.push(1, historyNow)
	syncHistory(t, s, historyNow.Add(2*time.Minute))
	branches := map[string]int{}
	for _, row := range m.state.BaseCommits {
		branches[row.Branch]++
	}
	if branches["main"] != 500 || branches["trunk"] != 700 {
		t.Fatalf("%v", branches)
	}
}

func TestBaseCommitsForcePush(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during backfill %v", during), func(t *testing.T) {
			s, m, f := commitFixture(t)
			f.push(3, historyNow.Add(-2*time.Hour))
			if during {
				f.push(700, historyNow.Add(-2*time.Hour))
			}
			syncHistory(t, s, historyNow)
			// The whole branch is replaced and the old commits are removed.
			f.branch = nil
			f.push(5, historyNow.AddDate(0, 0, -1))
			syncHistory(t, s, historyNow.Add(time.Minute))
			syncHistory(t, s, historyNow.Add(2*time.Minute))
			got := recordedCommits(t, m)
			for _, commit := range f.branch {
				if !got[commit.SHA] {
					t.Fatalf("commit %s is missing after a force push", commit.SHA)
				}
			}
			if len(got) <= 5 {
				t.Fatal("history of replaced commits was removed")
			}
		})
	}
}

func TestBaseCommitErrorDoesNotStopMergeRequests(t *testing.T) {
	s, m, f := commitFixture(t)
	f.err = fmt.Errorf("branch unavailable")
	f.items[repositoryLocator(&m.state, *repositoryBinding(&m.state, "source"))] = []delivery.PullRequestObservation{historyMR(1, historyNow.Add(-time.Hour))}
	syncHistory(t, s, historyNow)
	if len(historyRows(m)) != 1 {
		t.Fatal("merge requests were not read")
	}
	i := historySyncIndex(&m.state, historyRepositoryID(&m.state, "source"), baseCommitHistory, "main")
	if i < 0 || m.state.RepositoryHistorySyncs[i].LastError != "branch unavailable" {
		t.Fatalf("%+v", m.state.RepositoryHistorySyncs)
	}
}

func TestListCommitsNamesTheMergeRequest(t *testing.T) {
	s, m, f := commitFixture(t)
	f.branch = []delivery.CommitInfo{
		{SHA: "commit-7", Message: "Own commit", Author: "dev", CommittedAt: historyNow.Add(-40 * time.Hour)},
		{SHA: "squash-7", Message: "Squashed", Author: "dev", CommittedAt: historyNow.Add(-5 * time.Hour)},
		{SHA: "merge-7", Message: "Merge", Author: "Lead", CommittedAt: historyNow.Add(-5 * time.Hour)},
		{SHA: "commit-8", Message: "From an open one", Author: "dev", CommittedAt: historyNow.Add(-4 * time.Hour)},
		{SHA: "direct", Message: "Direct push\n\nRCP-Feature: feature", Author: "dev", CommittedAt: historyNow.Add(-3 * time.Hour)},
	}
	merged := historyMR(7, historyNow.Add(-5*time.Hour))
	merged.State, merged.MergeSHA, merged.SquashSHA, merged.MergedAt, merged.URL = "merged", "merge-7", "squash-7", historyNow.Add(-5*time.Hour), "https://gitlab.example/mr/7"
	// The same commit reached another branch first.
	earlier := historyMR(7, historyNow.Add(-30*time.Hour))
	earlier.Number, earlier.State, earlier.Base, earlier.HeadSHA, earlier.MergedAt = 6, "merged", "develop", "commit-7", historyNow.Add(-30*time.Hour)
	f.items[repositoryLocator(&m.state, *repositoryBinding(&m.state, "source"))] = []delivery.PullRequestObservation{earlier, merged, historyMR(8, historyNow.Add(-4*time.Hour))}
	syncHistory(t, s, historyNow)
	list := func(in domain.ListCommitsRequest) string {
		t.Helper()
		in.ProductID = "p"
		all := []string{}
		for {
			page, err := s.ListCommits(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range page.Items {
				all = append(all, fmt.Sprintf("%s:%d", item.SHA, item.MergeRequestNumber))
				if item.SHA == "commit-7" && (!item.LandedAt.Equal(merged.MergedAt) || item.MergeRequestURL != merged.URL) {
					t.Fatalf("%+v", item)
				}
				if item.SHA == "direct" && strings.Join(item.FeatureRefs, "") != "feature" {
					t.Fatalf("%+v", item)
				}
			}
			if in.Cursor = page.NextCursor; in.Cursor == "" {
				slices.Sort(all)
				return strings.Join(all, " ")
			}
		}
	}
	for _, tc := range []struct {
		in   domain.ListCommitsRequest
		want string
	}{
		{domain.ListCommitsRequest{Limit: 2}, "commit-7:7 commit-8:0 direct:0 merge-7:7 squash-7:7"},
		{domain.ListCommitsRequest{MergeRequest: "without"}, "commit-8:0 direct:0"},
		{domain.ListCommitsRequest{MergeRequest: "with", Author: "lead"}, "merge-7:7"},
		{domain.ListCommitsRequest{LandedFrom: historyNow.Add(-6 * time.Hour).Format(time.RFC3339), LandedTo: historyNow.Add(-4 * time.Hour).Format(time.RFC3339)}, "commit-7:7 merge-7:7 squash-7:7"},
		{domain.ListCommitsRequest{Query: "direct PUSH"}, "direct:0"},
		{domain.ListCommitsRequest{Query: "squash-"}, "squash-7:7"},
	} {
		if got := list(tc.in); got != tc.want {
			t.Fatalf("%+v: got %s want %s", tc.in, got, tc.want)
		}
	}
	for _, in := range []domain.ListCommitsRequest{{}, {ProductID: "p", MergeRequest: "maybe"}, {ProductID: "p", LandedTo: "x"}, {ProductID: "p", Cursor: "x"}} {
		if _, err := s.ListCommits(context.Background(), in); err == nil {
			t.Fatalf("accepted %+v", in)
		}
	}
}
