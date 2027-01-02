package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

// historyFake serves merge requests the way the provider does: by update time,
// inclusive, 100 a page.
type historyFake struct {
	*fakeDelivery
	items       map[string][]delivery.PullRequestObservation
	listErr     map[string]error
	commitsErr  map[int]error
	commitReads int
	lists       int
	onList      func(repo string, page int)
}

func (f *historyFake) ListUpdatedPullRequests(_ context.Context, _ delivery.Connection, repo string, after time.Time, page int) ([]delivery.PullRequestObservation, bool, error) {
	f.lists++
	if err := f.listErr[repo]; err != nil {
		return nil, false, err
	}
	rows := []delivery.PullRequestObservation{}
	for _, v := range f.items[repo] {
		if !v.UpdatedAt.Before(after) {
			rows = append(rows, v)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].UpdatedAt.Before(rows[j].UpdatedAt) })
	start := min((page-1)*100, len(rows))
	end := min(start+100, len(rows))
	rows = rows[start:end]
	if f.onList != nil {
		f.onList(repo, page)
	}
	return rows, len(rows) == 100, nil
}

func (f *historyFake) PullRequestCommits(_ context.Context, _ delivery.Connection, _ string, number int) ([]delivery.CommitInfo, error) {
	f.commitReads++
	if err := f.commitsErr[number]; err != nil {
		return nil, err
	}
	return []delivery.CommitInfo{{SHA: fmt.Sprintf("commit-%d", number), Message: "Change\n\nRCP-Feature: from-commit\r\n"}}, nil
}

var historyNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func historyMR(number int, updated time.Time) delivery.PullRequestObservation {
	return delivery.PullRequestObservation{Number: number, Title: fmt.Sprintf("Change %d", number), State: "open", Head: fmt.Sprintf("branch-%d", number), Base: "main", HeadSHA: fmt.Sprintf("head-%d", number), Author: "dev", CreatedAt: updated, UpdatedAt: updated}
}

func historyFixture(t *testing.T) (*Service, *memoryStore, *historyFake, string, string) {
	t.Helper()
	s, m, f := externalFixture(t)
	fake := &historyFake{fakeDelivery: f, items: map[string][]delivery.PullRequestObservation{}, listErr: map[string]error{}, commitsErr: map[int]error{}}
	setGitHubProvider(s, fake)
	return s, m, fake, repositoryLocator(&m.state, *repositoryBinding(&m.state, "source")), repositoryLocator(&m.state, *repositoryBinding(&m.state, "gitops"))
}

func syncHistory(t *testing.T, s *Service, now time.Time) {
	t.Helper()
	if err := s.SyncRepositoryHistoryOnce(context.Background(), now, time.Time{}, historyNow.AddDate(0, 0, -90)); err != nil {
		t.Fatal(err)
	}
}

func historyRows(m *memoryStore) map[int]domain.MergeRequestObservation {
	out := map[int]domain.MergeRequestObservation{}
	for _, row := range m.state.MergeRequestObservations {
		if row.IntegrationID == "" {
			if _, twice := out[row.IID]; twice {
				panic("merge request recorded twice")
			}
			out[row.IID] = row
		}
	}
	return out
}

func TestRepositoryHistoryFollowsMergeRequestWithoutIntegration(t *testing.T) {
	s, m, f, source, _ := historyFixture(t)
	mr := historyMR(7, historyNow.Add(-time.Hour))
	mr.Description = "Text\nRCP-Feature: from-description\nsee RCP-Feature: not-a-line of its own"
	f.items[source] = []delivery.PullRequestObservation{mr}
	syncHistory(t, s, historyNow)
	first := historyRows(m)[7]
	if first.State != "open" || first.RepositoryID != "" || first.ProductID != "" || len(first.Commits) != 1 || strings.Join(first.FeatureRefs, ",") != "from-commit,from-description" {
		t.Fatalf("%+v", first)
	}
	for i, state := range []string{"closed", "open", "merged"} {
		mr.State, mr.UpdatedAt = state, historyNow.Add(time.Duration(i)*time.Minute)
		if state == "merged" {
			mr.MergeSHA, mr.MergedBy, mr.MergedAt = "merge-sha", "lead", mr.UpdatedAt
		}
		f.items[source] = []delivery.PullRequestObservation{mr}
		syncHistory(t, s, historyNow.Add(time.Duration(i+1)*2*time.Minute))
		if got := historyRows(m)[7]; got.State != state || got.ID != first.ID || !got.CreatedAt.Equal(first.CreatedAt) {
			t.Fatalf("after %s: %+v", state, got)
		}
	}
	if got := historyRows(m)[7]; got.MergeSHA != "merge-sha" || got.MergedBy != "lead" || got.ProviderMergedAt.IsZero() {
		t.Fatalf("%+v", got)
	}
	if f.commitReads != 1 {
		t.Fatalf("commits read %d times for one head", f.commitReads)
	}
	mr.HeadSHA, mr.UpdatedAt = "head-new", historyNow.Add(time.Hour)
	f.items[source] = []delivery.PullRequestObservation{mr}
	syncHistory(t, s, historyNow.Add(time.Hour))
	if f.commitReads != 2 {
		t.Fatalf("a new head must reread commits, reads=%d", f.commitReads)
	}
}

func TestRepositoryHistoryBoundsDescriptionButReadsFeatureRefsFromFullText(t *testing.T) {
	s, m, f, source, _ := historyFixture(t)
	description := strings.Repeat("界", 4000) + "\nRCP-Feature: feature-from-tail"
	mr := historyMR(17, historyNow.Add(-time.Hour))
	mr.Description = description
	f.items[source] = []delivery.PullRequestObservation{mr}
	syncHistory(t, s, historyNow)
	row := historyRows(m)[17]
	if len(row.Description) > mergeRequestDescriptionMaxBytes || !utf8.ValidString(row.Description) || !strings.HasSuffix(row.Description, mergeRequestDescriptionMarker) {
		t.Fatalf("description is not safely bounded: bytes=%d", len(row.Description))
	}
	if !slices.Contains(row.FeatureRefs, "feature-from-tail") {
		t.Fatalf("full description was not scanned: %v", row.FeatureRefs)
	}
	firstHash := row.ContentHash
	mr.Description = "different provider description"
	mr.UpdatedAt = mr.UpdatedAt.Add(time.Minute)
	f.items[source] = []delivery.PullRequestObservation{mr}
	syncHistory(t, s, historyNow.Add(2*time.Minute))
	if got := historyRows(m)[17]; got.ContentHash == firstHash {
		t.Fatal("description change did not change content hash")
	}
}

func TestRepositoryHistoryBackfillsDescriptionWithoutReadingSameHeadCommits(t *testing.T) {
	s, m, f, source, _ := historyFixture(t)
	mr := historyMR(18, historyNow.Add(-time.Hour))
	f.items[source] = []delivery.PullRequestObservation{mr}
	syncHistory(t, s, historyNow)
	if f.commitReads != 1 {
		t.Fatalf("initial commit reads=%d", f.commitReads)
	}
	row := historyRows(m)[18]
	row.Description = ""
	mr.Description = "Description recorded by the migration pass"
	mr.UpdatedAt = mr.UpdatedAt.Add(time.Minute)
	f.items[source] = []delivery.PullRequestObservation{mr}
	syncHistory(t, s, historyNow.Add(2*time.Minute))
	if got := historyRows(m)[18]; got.Description != mr.Description {
		t.Fatalf("description not backfilled: %q", got.Description)
	}
	if f.commitReads != 1 {
		t.Fatalf("same-head read fetched commits again: %d", f.commitReads)
	}
}

func TestRepositoryHistoryQuietPassWritesNothing(t *testing.T) {
	s, m, f, source, _ := historyFixture(t)
	f.items[source] = []delivery.PullRequestObservation{historyMR(1, historyNow.Add(-time.Hour))}
	syncHistory(t, s, historyNow)
	before := snapshotHash(m.state)
	syncHistory(t, s, historyNow.Add(2*time.Minute))
	if snapshotHash(m.state) != before {
		t.Fatal("a pass without changes wrote state")
	}
	syncHistory(t, s, historyNow.Add(11*time.Minute))
	if i := historySyncIndex(&m.state, historyRepositoryID(&m.state, "source"), mergeRequestHistory, ""); !m.state.RepositoryHistorySyncs[i].LastSuccessAt.Equal(historyNow.Add(11 * time.Minute)) {
		t.Fatal("last success is not refreshed")
	}
}

func TestRepositoryHistoryBackfillLosesNothing(t *testing.T) {
	start := historyNow.Add(-48 * time.Hour)
	for _, tc := range []struct {
		name  string
		total int
		at    func(int) time.Time
	}{
		{"different times", 1230, func(i int) time.Time { return start.Add(time.Duration(i) * time.Second) }},
		{"one time for all", 730, func(int) time.Time { return start }},
		{"runs of equal times", 1230, func(i int) time.Time { return start.Add(time.Duration(i/170) * time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, f, source, _ := historyFixture(t)
			for i := range tc.total {
				f.items[source] = append(f.items[source], historyMR(i+1, tc.at(i)))
			}
			moved := false
			f.onList = func(repo string, page int) {
				// While pages are read, someone updates the oldest merge request.
				if tc.name == "different times" && repo == source && !moved && f.lists > 1 {
					moved = true
					items := append([]delivery.PullRequestObservation(nil), f.items[source]...)
					items[0].UpdatedAt, items[0].Title = historyNow.Add(-time.Minute), "updated during paging"
					f.items[source] = items
				}
			}
			passes := 0
			for ; passes < 10; passes++ {
				// A new service has no memory of the previous pass: a restart.
				s = NewWithProvider(m, f)
				syncHistory(t, s, historyNow.Add(time.Duration(passes)*time.Minute))
				if i := historySyncIndex(&m.state, historyRepositoryID(&m.state, "source"), mergeRequestHistory, ""); m.state.RepositoryHistorySyncs[i].BackfillDone {
					break
				}
			}
			rows := historyRows(m)
			for i := range tc.total {
				if _, ok := rows[i+1]; !ok {
					t.Fatalf("merge request %d is missing, %d of %d recorded", i+1, len(rows), tc.total)
				}
			}
			if moved != (rows[1].Title == "updated during paging") || moved != (tc.name == "different times") {
				t.Fatal("update made during paging was lost")
			}
			if tc.name == "different times" && passes == 0 {
				t.Fatal("one repository must not take the whole pass")
			}
		})
	}
}

func TestRepositoryHistoryFailuresStayIsolated(t *testing.T) {
	s, m, f, source, gitops := historyFixture(t)
	f.listErr[source] = errors.New(strings.Repeat("x", 400))
	f.items[gitops] = []delivery.PullRequestObservation{historyMR(1, historyNow.Add(-3*time.Hour)), historyMR(2, historyNow.Add(-2*time.Hour)), historyMR(3, historyNow.Add(-time.Hour))}
	f.commitsErr[2] = errors.New("commits unavailable")
	syncHistory(t, s, historyNow)
	state := func(repository string) domain.RepositoryHistorySync {
		return m.state.RepositoryHistorySyncs[historySyncIndex(&m.state, historyRepositoryID(&m.state, repository), mergeRequestHistory, "")]
	}
	if got := state("source"); len(got.LastError) != 300 || !got.LastErrorAt.Equal(historyNow) || !got.LastSuccessAt.IsZero() {
		t.Fatalf("%+v", got)
	}
	if got := state("gitops"); got.LastError != "commits unavailable" || !got.Cursor.Equal(historyNow.Add(-3*time.Hour)) || got.BackfillDone {
		t.Fatalf("cursor passed an unread merge request: %+v", got)
	}
	if rows := historyRows(m); len(rows) != 1 || rows[1].IID != 1 {
		t.Fatalf("%+v", rows)
	}
	before := snapshotHash(m.state)
	syncHistory(t, s, historyNow.Add(time.Minute))
	if snapshotHash(m.state) != before {
		t.Fatal("the same error was written again")
	}
	delete(f.listErr, source)
	f.commitsErr[2] = delivery.ErrNotFound
	syncHistory(t, s, historyNow.Add(2*time.Minute))
	if rows := historyRows(m); len(rows) != 3 || len(rows[2].Commits) != 0 {
		t.Fatalf("%+v", rows)
	}
	if state("source").LastError != "" || state("gitops").LastError != "" || !state("gitops").BackfillDone {
		t.Fatalf("%+v", m.state.RepositoryHistorySyncs)
	}
}

func TestRepositoryHistoryWaitsAfterRateLimit(t *testing.T) {
	s, m, f, _, gitops := historyFixture(t)
	f.items[gitops] = []delivery.PullRequestObservation{historyMR(1, historyNow.Add(-time.Hour))}
	f.listErr[gitops] = &delivery.RateLimitError{RetryAfter: 5 * time.Minute, Err: errors.New("HTTP 429")}
	syncHistory(t, s, historyNow)
	if f.lists != 1 {
		t.Fatalf("the connection was asked %d times after the limit", f.lists)
	}
	delete(f.listErr, gitops)
	syncHistory(t, s, historyNow.Add(4*time.Minute))
	if f.lists != 1 {
		t.Fatal("asked again before the time given by the provider")
	}
	syncHistory(t, s, historyNow.Add(5*time.Minute))
	if len(historyRows(m)) != 1 {
		t.Fatal("reading did not resume")
	}
}

func TestRepositoryHistoryEarlierSinceRepeatsBackfill(t *testing.T) {
	s, m, f, source, _ := historyFixture(t)
	f.items[source] = []delivery.PullRequestObservation{historyMR(1, historyNow.AddDate(-1, 0, 0)), historyMR(2, historyNow.Add(-time.Hour))}
	syncHistory(t, s, historyNow)
	if len(historyRows(m)) != 1 {
		t.Fatal("default window must not include last year")
	}
	if err := s.SyncRepositoryHistoryOnce(context.Background(), historyNow.Add(time.Minute), historyNow.AddDate(-2, 0, 0), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if len(historyRows(m)) != 2 {
		t.Fatal("an earlier start did not repeat the backfill")
	}
}

func TestRepositoryHistorySurvivesRetentionAndKeepsIntegrationsClean(t *testing.T) {
	s, m, f, source, _ := historyFixture(t)
	old := historyMR(1, historyNow.AddDate(0, -2, 0))
	f.items[source] = []delivery.PullRequestObservation{old}
	syncHistory(t, s, historyNow)
	for i := range 5 {
		old.UpdatedAt, old.Title = old.UpdatedAt.Add(time.Hour), fmt.Sprintf("title %d", i)
		f.items[source] = []delivery.PullRequestObservation{old}
		m.state.RepositoryHistorySyncs[historySyncIndex(&m.state, historyRepositoryID(&m.state, "source"), mergeRequestHistory, "")].Cursor = old.UpdatedAt
		syncHistory(t, s, historyNow.Add(time.Duration(i+1)*time.Minute))
	}
	if err := s.PruneRuntimeObservations(context.Background(), historyNow.AddDate(1, 0, 0), 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	if rows := historyRows(m); len(rows) != 1 || rows[1].Title != "title 4" || len(m.state.RepositoryHistorySyncs) != 2 {
		t.Fatalf("%+v %+v", rows, m.state.RepositoryHistorySyncs)
	}
	raw, err := s.Query(context.Background(), "get_integration_context", "i")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%+v", raw), "title 4") {
		t.Fatal("repository history is shown as Integration data")
	}
}

func TestListMergeRequestsFiltersAndPages(t *testing.T) {
	s, _, f, source, gitops := historyFixture(t)
	for i := 1; i <= 5; i++ {
		mr := historyMR(i, historyNow.Add(-time.Duration(10-i)*time.Hour))
		if i == 5 {
			mr.State, mr.Author = "merged", "Lead"
		}
		f.items[source] = append(f.items[source], mr)
	}
	f.items[gitops] = []delivery.PullRequestObservation{historyMR(9, historyNow.Add(-time.Hour))}
	syncHistory(t, s, historyNow)
	list := func(in domain.ListMergeRequestsRequest) (string, domain.MergeRequestPage) {
		t.Helper()
		in.ProductID = "p"
		page, err := s.ListMergeRequests(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		numbers := []string{}
		for _, item := range page.Items {
			numbers = append(numbers, fmt.Sprint(item.Number))
		}
		return strings.Join(numbers, ","), page
	}
	for _, tc := range []struct {
		in   domain.ListMergeRequestsRequest
		want string
	}{
		{domain.ListMergeRequestsRequest{}, "9,5,4,3,2,1"},
		{domain.ListMergeRequestsRequest{RepositoryID: "gitops"}, "9"},
		{domain.ListMergeRequestsRequest{State: "merged"}, "5"},
		{domain.ListMergeRequestsRequest{Author: "lead"}, "5"},
		{domain.ListMergeRequestsRequest{Query: "BRANCH-3"}, "3"},
		{domain.ListMergeRequestsRequest{Query: "owner/source!4"}, "4"},
		{domain.ListMergeRequestsRequest{UpdatedFrom: historyNow.Add(-8 * time.Hour).Format(time.RFC3339), UpdatedTo: historyNow.Add(-6 * time.Hour).Format(time.RFC3339)}, "3,2"},
		{domain.ListMergeRequestsRequest{UpdatedFrom: "2026-03-02"}, ""},
	} {
		if got, _ := list(tc.in); got != tc.want {
			t.Fatalf("%+v: got %s want %s", tc.in, got, tc.want)
		}
	}
	seen, cursor := []string{}, ""
	for {
		got, page := list(domain.ListMergeRequestsRequest{Limit: 4, Cursor: cursor})
		seen = append(seen, got)
		if len(page.Sync) != 2 || !page.Sync[0].BackfillDone {
			t.Fatalf("%+v", page.Sync)
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
		if _, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", State: "open", Cursor: cursor}); err == nil {
			t.Fatal("a cursor of other filters was accepted")
		}
	}
	if strings.Join(seen, "|") != "9,5,4,3|2,1" {
		t.Fatal(seen)
	}
	for _, in := range []domain.ListMergeRequestsRequest{{}, {ProductID: "p", State: "opened"}, {ProductID: "p", Limit: 101}, {ProductID: "p", UpdatedFrom: "yesterday"}, {ProductID: "p", Cursor: "x"}} {
		if _, err := s.ListMergeRequests(context.Background(), in); err == nil {
			t.Fatalf("accepted %+v", in)
		}
	}
}

func TestListMergeRequestsDescriptionIsOptInAndBounded(t *testing.T) {
	s, m, _, _, _ := historyFixture(t)
	for i := 1; i <= 21; i++ {
		description := "provider description"
		if i == 21 {
			description = ""
		}
		m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: fmt.Sprint(i)}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), IID: i, Title: "MR", ProviderUpdatedAt: historyNow.Add(time.Duration(i) * time.Minute), Description: description})
	}
	without, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if len(without.Items) != 21 {
		t.Fatalf("default list size=%d", len(without.Items))
	}
	raw, err := json.Marshal(without.Items[0])
	if err != nil || strings.Contains(string(raw), `"description"`) {
		t.Fatalf("description was not omitted: %s, %v", raw, err)
	}
	with, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", WithDescription: true})
	if err != nil || len(with.Items) != 20 || with.NextCursor == "" {
		t.Fatalf("description list: count=%d cursor=%q err=%v", len(with.Items), with.NextCursor, err)
	}
	foundEmpty := false
	foundDescription := false
	for _, item := range with.Items {
		if item.Description == nil {
			continue
		}
		if *item.Description == "" {
			foundEmpty = true
		} else if *item.Description == "provider description" {
			foundDescription = true
		}
	}
	if !foundEmpty || !foundDescription {
		t.Fatal("requested empty description was omitted")
	}
	if _, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", WithDescription: true, Limit: 21}); err == nil {
		t.Fatal("limit greater than 20 accepted with descriptions")
	}
}

// More merge requests than one pass reads may have been updated within the
// overlap: reading them again must not use up the pass.
func TestRepositoryHistoryPassesABusyOverlap(t *testing.T) {
	s, m, f, source, _ := historyFixture(t)
	syncHistory(t, s, historyNow)
	for n := range 1200 {
		f.items[source] = append(f.items[source], historyMR(n+1, historyNow.Add(time.Duration(n)*time.Second/8)))
	}
	for pass := range 4 {
		syncHistory(t, s, historyNow.Add(time.Duration(pass+3)*time.Minute))
	}
	if got := len(historyRows(m)); got != 1200 {
		t.Fatalf("stuck after %d merge requests", got)
	}
}
