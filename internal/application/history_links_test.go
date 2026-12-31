package application

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

func linkFixture(t *testing.T) (*Service, *memoryStore) {
	t.Helper()
	s, m, f := commitFixture(t)
	f.push(1, historyNow.Add(-time.Hour))
	m.state.Features = append(m.state.Features,
		domain.Feature{Meta: domain.Meta{ID: "alpha", ProductID: "p"}, Title: "Alpha", Status: "active", JiraKeys: []string{"ABC-12", "MY_APP-7"}},
		domain.Feature{Meta: domain.Meta{ID: "beta", ProductID: "p"}, Title: "Beta", Status: "active", JiraKeys: []string{"ABC-123", "SHARED-1"}},
		domain.Feature{Meta: domain.Meta{ID: "gamma", ProductID: "p"}, Title: "Gamma", Goal: "g", Problem: "p", Status: "active", JiraKeys: []string{"SHARED-1"}},
		domain.Feature{Meta: domain.Meta{ID: "foreign", ProductID: "other"}, Title: "Foreign", Status: "active", JiraKeys: []string{"OUT-1"}})
	m.state.Integrations = append(m.state.Integrations, domain.Integration{Meta: domain.Meta{ID: "beta-work", ProductID: "p", FeatureID: "beta"}, JiraKeys: []string{"WORK-5"},
		Branches:     []domain.Branch{{RepositoryID: "source", Name: "work"}, {RepositoryID: "source", Name: "main"}},
		PullRequests: []domain.PullRequest{{RepositoryID: "source", ID: "40"}},
		Commits:      []domain.Commit{{RepositoryID: "source", SHA: "known-commit"}}})
	return s, m
}

// addMR stores a merged request as the synchronization would.
func addMR(m *memoryStore, number int, change func(*domain.MergeRequestObservation)) {
	row := domain.MergeRequestObservation{Meta: domain.Meta{ID: fmt.Sprintf("mr-%d", number)}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), IID: number,
		Title: "Change", SourceBranch: "topic", TargetBranch: "main", State: "merged", HeadSHA: fmt.Sprintf("head-%d", number), ProviderUpdatedAt: historyNow, ProviderMergedAt: historyNow}
	change(&row)
	m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, row)
}

func linkOf(t *testing.T, s *Service, number int) string {
	t.Helper()
	page, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.Number == number {
			return strings.Join([]string{item.FeatureID, item.IntegrationID, item.LinkRule, strings.Join(item.Candidates, ",")}, "|")
		}
	}
	t.Fatalf("merge request %d is not listed", number)
	return ""
}

func TestMergeRequestLinkRules(t *testing.T) {
	type row = domain.MergeRequestObservation
	for name, tc := range map[string]struct {
		change func(*row)
		want   string
	}{
		"no evidence":                {func(r *row) {}, "|||"},
		"feature line":               {func(r *row) { r.FeatureRefs = []string{"alpha"} }, "alpha||feature_line|"},
		"line wins over a key":       {func(r *row) { r.FeatureRefs, r.Title = []string{"alpha"}, "ABC-123 fix" }, "alpha||feature_line|"},
		"two lines":                  {func(r *row) { r.FeatureRefs, r.Title = []string{"beta", "alpha"}, "ABC-12" }, "||feature_line|alpha,beta"},
		"feature of another product": {func(r *row) { r.FeatureRefs = []string{"foreign"} }, "|||"},
		"unknown feature, then key":  {func(r *row) { r.FeatureRefs, r.Title = []string{"nope"}, "ABC-12" }, "alpha||jira_key|"},
		"branch of an integration":   {func(r *row) { r.SourceBranch = "work" }, "beta|beta-work|integration|"},
		"base branch is no evidence": {func(r *row) { r.SourceBranch = "main" }, "|||"},
		"recorded number":            {func(r *row) { r.IID = 40 }, "beta|beta-work|integration|"},
		"recorded commit":            {func(r *row) { r.Commits = []delivery.CommitInfo{{SHA: "known-commit"}} }, "beta|beta-work|integration|"},
		"integration before key":     {func(r *row) { r.SourceBranch, r.Title = "work", "ABC-12" }, "beta|beta-work|integration|"},
		"other repository":           {func(r *row) { r.SourceBranch, r.RegisteredRepositoryID = "work", "elsewhere" }, "|||"},
		"whole key":                  {func(r *row) { r.Title = "ABC-123: longer" }, "beta||jira_key|"},
		"key in the branch":          {func(r *row) { r.SourceBranch = "feature/abc-12-login" }, "alpha||jira_key|"},
		"key after an underscore":    {func(r *row) { r.SourceBranch = "feature_ABC-12_login" }, "alpha||jira_key|"},
		"key with an underscore":     {func(r *row) { r.SourceBranch = "fix_my_app-7" }, "alpha||jira_key|"},
		"key in a commit":            {func(r *row) { r.Commits = []delivery.CommitInfo{{SHA: "x", Message: "[WORK-5] part"}} }, "beta|beta-work|jira_key|"},
		"parts of other keys":        {func(r *row) { r.Title = "XABC-12 ABC-1234 ABC-12b ABC-012" }, "|||"},
		"key of two features":        {func(r *row) { r.Title = "SHARED-1" }, "||jira_key|beta,gamma"},
		"two keys":                   {func(r *row) { r.Title = "ABC-12 ABC-123" }, "||jira_key|alpha,beta"},
		"key of another product":     {func(r *row) { r.Title = "OUT-1" }, "|||"},
	} {
		t.Run(name, func(t *testing.T) {
			s, m := linkFixture(t)
			if name == "other repository" {
				m.state.Repositories = append(m.state.Repositories, domain.Repository{Meta: domain.Meta{ID: "elsewhere", ProductID: "p"}, Name: "elsewhere"})
				m.state.RepositoryBindings = append(m.state.RepositoryBindings, domain.RepositoryBinding{Meta: domain.Meta{ID: "elsewhere-binding", ProductID: "p"}, RepositoryID: "elsewhere", ConnectionID: "conn", FullName: "owner/elsewhere", BaseBranch: "main", DefaultBranch: "main"})
			}
			number := 5
			addMR(m, number, func(r *row) { tc.change(r); number = r.IID })
			if got := linkOf(t, s, number); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestDetachedRepositoryHistoryLinksAreRefused(t *testing.T) {
	s, m := linkFixture(t)
	addMR(m, 62, func(*domain.MergeRequestObservation) {})
	m.state.BaseCommits = append(m.state.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "base-link"}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), Branch: "main", CommitInfo: delivery.CommitInfo{SHA: "sha-link"}})
	detachedAt := historyNow
	repositoryByID(&m.state, "source").DetachedAt = &detachedAt
	for _, command := range []domain.Command{
		{Action: "link_repository_history", Actor: "agent", ProductID: "p", FeatureID: "alpha", Data: map[string]any{"repository_id": "source", "merge_request": 62}},
		{Action: "unlink_repository_history", Actor: "agent", ProductID: "p", Data: map[string]any{"repository_id": "source", "merge_request": 62}},
	} {
		if _, err := s.Execute(context.Background(), command); err == nil || !strings.Contains(err.Error(), "repository is detached") {
			t.Fatalf("%s error = %v", command.Action, err)
		}
	}
}

func TestListUnlinkedWorkIssueKeyRules(t *testing.T) {
	for _, tc := range []struct {
		name, title, branch, message string
		prefixes                     []string
		want                         []string
	}{
		{"whole number", "NEW-12", "", "", nil, []string{"NEW-12"}},
		{"not a longer number", "NEW-123", "", "", nil, []string{"NEW-123"}},
		{"branch only", "Change", "fix/NEW-12-work", "", nil, []string{"NEW-12"}},
		{"two title keys", "NEW-12 and NEW-123", "", "", nil, []string{"NEW-12", "NEW-123"}},
		{"CVE is not an issue key", "CVE-2026-1234", "", "", nil, []string{""}},
		{"lower known prefix", "abc-77 fix", "", "", nil, []string{"ABC-77"}},
		{"lower unknown prefix", "xyz-12 fix", "", "", nil, []string{""}},
		{"lower explicit prefix", "xyz-12 fix", "", "", []string{"XYZ"}, []string{"XYZ-12"}},
		{"zero issue number", "ABC-0", "", "", nil, []string{""}},
		{"long prefix", "ABCDEFGHIJKLMNOPQRSTUVWXYZABCDEFGHIJK-12", "", "", nil, []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := linkFixture(t)
			addMR(m, 70, func(r *domain.MergeRequestObservation) {
				r.Title, r.SourceBranch, r.Commits = tc.title, tc.branch, []delivery.CommitInfo{{Message: tc.message}}
			})
			page, err := s.ListUnlinkedWork(context.Background(), domain.ListUnlinkedWorkRequest{ProductID: "p", KeyPrefixes: tc.prefixes})
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, g := range page.Items {
				got = append(got, g.Key)
			}
			slices.Sort(got)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("keys %v want %v", got, want)
			}
		})
	}
}

func TestVisibleAmbiguousHistoryLinkDoesNotMutateLinkerCache(t *testing.T) {
	s, m := linkFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	m.state.Features = append(m.state.Features, domain.Feature{Meta: domain.Meta{ID: "hidden-candidate", ProductID: "product-b"}, Title: "Hidden", JiraKeys: []string{"SHARED-1"}, Status: "active"})
	addMR(m, 73, func(r *domain.MergeRequestObservation) { r.Title = "SHARED-1" })
	ctx := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Products: []string{"p"}, Permissions: []string{"read"}})
	linker := newHistoryLinker(&m.state)
	row := &m.state.MergeRequestObservations[len(m.state.MergeRequestObservations)-1]
	first := visibleHistoryLink(ctx, &m.state, "p", linker.mergeRequest(row), linker.products)
	second := visibleHistoryLink(ctx, &m.state, "p", linker.mergeRequest(row), linker.products)
	if !reflect.DeepEqual(first, second) || !slices.Equal(first.Candidates, []string{"beta", "gamma"}) || !first.HiddenCandidates {
		t.Fatalf("repeated visible answers differ: first=%+v second=%+v", first, second)
	}
}

func TestAddJiraKeysKeepsExistingKeys(t *testing.T) {
	s, m := linkFixture(t)
	addMR(m, 74, func(r *domain.MergeRequestObservation) { r.Title = "NEW-1 follow-up" })
	done := feature(&m.state, "alpha")
	done.Goal, done.Status, done.CompletedAt = "g", "completed", &historyNow
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: "alpha", Data: map[string]any{"add_jira_keys": []string{"new-1", "ABC-12"}}})
	got := feature(&m.state, "alpha")
	if !slices.Equal(got.JiraKeys, []string{"ABC-12", "MY_APP-7", "NEW-1"}) || got.Status != "completed" || !got.CompletedAt.Equal(historyNow) {
		t.Fatalf("feature = %+v", got)
	}
	if link := linkOf(t, s, 74); link != "alpha||jira_key|" {
		t.Fatalf("link = %s", link)
	}
	full := []string{}
	for i := range 50 {
		full = append(full, fmt.Sprintf("FULL-%d", i+1))
	}
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: "alpha", Data: map[string]any{"jira_keys": full}})
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: "alpha", Data: map[string]any{"add_jira_keys": []string{"FULL-1"}}})
	reject(t, s, domain.Command{Action: "update_feature", FeatureID: "alpha", Data: map[string]any{"add_jira_keys": []string{"FULL-51"}}})
	reject(t, s, domain.Command{Action: "update_feature", FeatureID: "alpha", Data: map[string]any{"add_jira_keys": []string{"A-1"}, "jira_keys": []string{"A-2"}}})
	reject(t, s, domain.Command{Action: "update_feature", FeatureID: "alpha", Data: map[string]any{"add_jira_keys": []string{"not a key"}}})
}

func TestListUnlinkedWorkSkipsMergeRequestsThatNeedNoFeature(t *testing.T) {
	s, m := linkFixture(t)
	addMR(m, 73, func(r *domain.MergeRequestObservation) { r.Title = "Autotest for login" })
	listed := func() bool {
		t.Helper()
		page, err := s.ListUnlinkedWork(context.Background(), domain.ListUnlinkedWorkRequest{ProductID: "p"})
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(page.Items, func(g domain.UnlinkedWorkGroup) bool {
			return slices.ContainsFunc(g.MergeRequests, func(r domain.UnlinkedMergeRequest) bool { return r.Number == 73 })
		})
	}
	unlink := func(data map[string]any) {
		t.Helper()
		data["repository_id"], data["merge_request"] = "source", 73
		if _, err := s.Execute(context.Background(), domain.Command{Action: "unlink_repository_history", Actor: "agent", ProductID: "p", Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	if !listed() {
		t.Fatal("unlinked merge request is missing")
	}
	unlink(map[string]any{})
	if listed() {
		t.Fatal("merge request without a needed Feature is still listed")
	}
	unlink(map[string]any{"automatic": true})
	if !listed() {
		t.Fatal("merge request returned to the rules is missing")
	}
}

func TestListUnlinkedWorkIncludesAmbiguousLinkCandidates(t *testing.T) {
	s, m := linkFixture(t)
	addMR(m, 72, func(r *domain.MergeRequestObservation) { r.Title = "SHARED-1" })
	page, err := s.ListUnlinkedWork(context.Background(), domain.ListUnlinkedWorkRequest{ProductID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range page.Items {
		if group.Key == "SHARED-1" {
			ids := []string{}
			for _, f := range group.ExistingFeatures {
				ids = append(ids, f.ID)
			}
			slices.Sort(ids)
			if !slices.Equal(ids, []string{"beta", "gamma"}) {
				t.Fatalf("candidates %v", ids)
			}
			return
		}
	}
	t.Fatal("SHARED-1 group missing")
}

func TestListUnlinkedWorkLinkProblemsAndStablePriorityOrder(t *testing.T) {
	s, m := linkFixture(t)
	m.state.Products = append(m.state.Products, domain.Product{Meta: domain.Meta{ID: "product-b"}, Name: "Product B"})
	m.state.Features = append(m.state.Features,
		domain.Feature{Meta: domain.Meta{ID: "archived", ProductID: "p"}, Title: "Archived", Status: "archived", JiraKeys: []string{"ARCH-1"}},
		domain.Feature{Meta: domain.Meta{ID: "remote", ProductID: "product-b"}, Title: "Remote", Status: "active", JiraKeys: []string{"REMOTE-1"}},
		domain.Feature{Meta: domain.Meta{ID: "both-archived", ProductID: "p"}, Title: "Old", Status: "archived", JiraKeys: []string{"BOTH-1"}},
		domain.Feature{Meta: domain.Meta{ID: "both-a", ProductID: "p"}, Title: "A", Status: "active", JiraKeys: []string{"BOTH-1"}},
		domain.Feature{Meta: domain.Meta{ID: "both-b", ProductID: "p"}, Title: "B", Status: "active", JiraKeys: []string{"BOTH-1"}},
	)
	for iid, title := range map[int]string{89: "BOTH-1", 90: "ARCH-1", 91: "REMOTE-1", 92: "ARCH-2", 93: "ZZZ-1"} {
		addMR(m, iid, func(r *domain.MergeRequestObservation) { r.Title = title })
	}
	page, err := s.ListUnlinkedWork(context.Background(), domain.ListUnlinkedWorkRequest{ProductID: "p", Limit: 1})
	if err != nil || len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	all := append([]domain.UnlinkedWorkGroup{}, page.Items...)
	for cursor := page.NextCursor; cursor != ""; {
		page, err = s.ListUnlinkedWork(context.Background(), domain.ListUnlinkedWorkRequest{ProductID: "p", Limit: 1, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page.Items...)
		cursor = page.NextCursor
	}
	positions := map[string]int{}
	for i, group := range all {
		positions[group.Key] = i
		switch group.Key {
		case "ARCH-1":
			if group.LinkProblem != "feature_archived" {
				t.Fatalf("archived link problem=%q", group.LinkProblem)
			}
		case "BOTH-1":
			if group.LinkProblem != "" || len(group.ExistingFeatures) != 3 {
				t.Fatalf("a linkable Feature exists: %+v", group)
			}
		case "REMOTE-1":
			if group.LinkProblem != "repository_not_attached" {
				t.Fatalf("repository link problem=%q", group.LinkProblem)
			}
		}
	}
	if len(positions) != 5 || !(positions["ARCH-2"] < positions["ARCH-1"] && positions["ARCH-1"] < positions["ZZZ-1"]) {
		t.Fatalf("unexpected stable group order: %#v", positions)
	}
}

func TestUnlinkedWorkMatchesUnlinkedMergeRequestListingForSharedRepository(t *testing.T) {
	s, m := linkFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	productByID(m.state, "product-b").Visibility = "private"
	productByID(m.state, "product-b").Owner = "alice"
	m.state.Features = append(m.state.Features, domain.Feature{Meta: domain.Meta{ID: "hidden-shared", ProductID: "product-b"}, Title: "Hidden", Status: "active", JiraKeys: []string{"SHARED-1"}})
	addMR(m, 74, func(r *domain.MergeRequestObservation) { r.Title = "SHARED-1" })
	addMR(m, 75, func(r *domain.MergeRequestObservation) { r.Title = "No key" })
	ctx := context.Background()
	compare := func(want int) {
		t.Helper()
		listed, err := s.ListMergeRequests(ctx, domain.ListMergeRequestsRequest{ProductID: "p", Link: "unlinked", Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		groups, err := s.ListUnlinkedWork(ctx, domain.ListUnlinkedWorkRequest{ProductID: "p", Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		listedIDs := []string{}
		for _, item := range listed.Items {
			listedIDs = append(listedIDs, item.ID)
		}
		groupIDs := []string{}
		for _, group := range groups.Items {
			for _, item := range group.MergeRequests {
				groupIDs = append(groupIDs, item.ID)
			}
		}
		slices.Sort(listedIDs)
		slices.Sort(groupIDs)
		if !slices.Equal(listedIDs, groupIDs) || len(groupIDs) != want {
			t.Fatalf("unlinked rows differ: list=%v groups=%v want=%d", listedIDs, groupIDs, want)
		}
	}
	compare(2)
	registeredID := historyRepositoryID(&m.state, "source")
	registeredRepositoryByID(&m.state, registeredID).DefaultProductID = "product-b"
	compare(0)
	registeredRepositoryByID(&m.state, registeredID).DefaultProductID = ""
	compare(2)
}

func TestListUnlinkedWorkCapsMergeRequestsPerGroup(t *testing.T) {
	s, m := linkFixture(t)
	for n := 1; n <= 25; n++ {
		addMR(m, n, func(r *domain.MergeRequestObservation) {
			r.Title = "BATCH-1"
			r.ProviderUpdatedAt = historyNow.Add(time.Duration(n) * time.Minute)
		})
	}
	page, err := s.ListUnlinkedWork(context.Background(), domain.ListUnlinkedWorkRequest{ProductID: "p", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Key != "BATCH-1" || len(page.Items[0].MergeRequests) != 20 || page.Items[0].MergeRequestsTotal != 25 {
		t.Fatalf("group cap: %+v", page)
	}
}

func TestListUnlinkedWorkHandlesLargeHistory(t *testing.T) {
	s, m := linkFixture(t)
	for n := 1; n <= 10000; n++ {
		addMR(m, n, func(r *domain.MergeRequestObservation) {
			r.Title = "BATCH-1"
			r.ProviderUpdatedAt = historyNow.Add(time.Duration(n) * time.Second)
		})
	}
	page, err := s.ListUnlinkedWork(context.Background(), domain.ListUnlinkedWorkRequest{ProductID: "p", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Key != "BATCH-1" || len(page.Items[0].MergeRequests) != 20 {
		t.Fatalf("large history result: groups=%d rows=%d", len(page.Items), len(page.Items[0].MergeRequests))
	}
}

func TestListUnlinkedWorkDoesNotNameHiddenFeatures(t *testing.T) {
	s, m := linkFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	m.state.Features = append(m.state.Features, domain.Feature{Meta: domain.Meta{ID: "hidden-key", ProductID: "product-b"}, Title: "Secret", Status: "active", JiraKeys: []string{"NEW-12"}})
	addMR(m, 71, func(r *domain.MergeRequestObservation) { r.Title = "NEW-12" })
	ctx := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Products: []string{"p"}, Permissions: []string{"read"}})
	page, err := s.ListUnlinkedWork(ctx, domain.ListUnlinkedWorkRequest{ProductID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range page.Items {
		if g.Key == "NEW-12" && (len(g.ExistingFeatures) != 0 || len(g.MentionedIn) != 0) {
			t.Fatalf("hidden Feature leaked: %+v", g)
		}
	}
}

func TestLinksFollowJiraKeyChanges(t *testing.T) {
	s, m := linkFixture(t)
	addMR(m, 5, func(r *domain.MergeRequestObservation) { r.Title = "NEW-1 later" })
	if got := linkOf(t, s, 5); got != "|||" {
		t.Fatal(got)
	}
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: "gamma", Data: map[string]any{"jira_keys": []string{"NEW-1"}}})
	if got := linkOf(t, s, 5); got != "gamma||jira_key|" {
		t.Fatal(got)
	}
}

func TestManualLinkWinsAndStays(t *testing.T) {
	s, m := linkFixture(t)
	f := s.provider.(*commitFake)
	mr := historyMR(5, historyNow.Add(-time.Hour))
	mr.Title = "ABC-12"
	at := repositoryLocator(&m.state, *repositoryBinding(&m.state, "source"))
	f.items[at] = []delivery.PullRequestObservation{mr}
	syncHistory(t, s, historyNow)
	if got := linkOf(t, s, 5); got != "alpha||jira_key|" {
		t.Fatal(got)
	}
	mrData := map[string]any{"repository_id": "source", "merge_request": 5}
	exec(t, s, domain.Command{Action: "link_repository_history", FeatureID: "gamma", Data: mrData})
	mr.Title, mr.UpdatedAt = "ABC-12 ABC-123", historyNow
	f.items[at] = []delivery.PullRequestObservation{mr}
	syncHistory(t, s, historyNow.Add(time.Minute))
	if got := linkOf(t, s, 5); got != "gamma||manual|" {
		t.Fatal(got)
	}
	exec(t, s, domain.Command{Action: "unlink_repository_history", ProductID: "p", Data: mrData})
	if got := linkOf(t, s, 5); got != "||manual|" || len(m.state.HistoryLinks) != 1 {
		t.Fatal(got, m.state.HistoryLinks)
	}
	exec(t, s, domain.Command{Action: "unlink_repository_history", ProductID: "p", Data: map[string]any{"repository_id": "source", "merge_request": 5, "automatic": true}})
	if got := linkOf(t, s, 5); got != "||jira_key|alpha,beta" || len(m.state.HistoryLinks) != 0 {
		t.Fatal(got, m.state.HistoryLinks)
	}
	sha := f.branch[0].SHA
	exec(t, s, domain.Command{Action: "link_repository_history", FeatureID: "beta", Data: map[string]any{"repository_id": "source", "commit": strings.ToUpper(sha)}})
	page, err := s.ListCommits(context.Background(), domain.ListCommitsRequest{ProductID: "p", FeatureID: "beta"})
	if err != nil || len(page.Items) != 1 || page.Items[0].SHA != sha || page.Items[0].LinkRule != "manual" {
		t.Fatalf("%+v %v", page.Items, err)
	}
	for name, command := range map[string]domain.Command{
		"foreign feature":  {Action: "link_repository_history", FeatureID: "foreign", Data: mrData},
		"product mismatch": {Action: "link_repository_history", ProductID: "other", FeatureID: "beta", Data: mrData},
		"foreign product":  {Action: "unlink_repository_history", ProductID: "other", Data: mrData},
		"unknown request":  {Action: "link_repository_history", FeatureID: "beta", Data: map[string]any{"repository_id": "source", "merge_request": 99}},
		"unknown commit":   {Action: "link_repository_history", FeatureID: "beta", Data: map[string]any{"repository_id": "source", "commit": "nope"}},
		"both":             {Action: "link_repository_history", FeatureID: "beta", Data: map[string]any{"repository_id": "source", "merge_request": 5, "commit": sha}},
		"neither":          {Action: "link_repository_history", FeatureID: "beta", Data: map[string]any{"repository_id": "source"}},
	} {
		if _, err := s.Execute(context.Background(), command); err == nil {
			t.Fatalf("accepted %s", name)
		}
	}
}

func TestVisibleHistoryCandidatesDoNotMutateLinkerCache(t *testing.T) {
	_, m := linkFixture(t)
	m.state.Features = append(m.state.Features, domain.Feature{Meta: domain.Meta{ID: "secret-feature", ProductID: "product-b"}, Status: "active"})
	reader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Products: []string{"p"}, Permissions: []string{"read"}})
	link := domain.HistoryLinkResult{Candidates: []string{"alpha", "secret-feature"}}
	products := newHistoryLinker(&m.state).products
	first := visibleHistoryLink(reader, &m.state, "p", link, products)
	second := visibleHistoryLink(reader, &m.state, "p", link, products)
	if !slices.Equal(first.Candidates, []string{"alpha"}) || !slices.Equal(second.Candidates, first.Candidates) || !first.HiddenCandidates || !second.HiddenCandidates {
		t.Fatalf("candidate visibility changed between reads: first=%+v second=%+v", first, second)
	}
}

func TestTwoCommitsOfOneMergeRequestKeepHiddenCandidateResult(t *testing.T) {
	s, m := linkFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	m.state.Features = append(m.state.Features,
		domain.Feature{Meta: domain.Meta{ID: "visible-duplicate", ProductID: "p"}, Status: "active", JiraKeys: []string{"DUP-1"}},
		domain.Feature{Meta: domain.Meta{ID: "hidden-duplicate", ProductID: "product-b"}, Status: "active", JiraKeys: []string{"DUP-1"}})
	registeredID := historyRepositoryID(&m.state, "source")
	addMR(m, 55, func(row *domain.MergeRequestObservation) {
		row.Title = "DUP-1"
		row.Commits = []delivery.CommitInfo{{SHA: "commit-a", Message: "first"}, {SHA: "commit-b", Message: "second"}}
	})
	for _, sha := range []string{"commit-a", "commit-b"} {
		m.state.BaseCommits = append(m.state.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: sha}, RegisteredRepositoryID: registeredID, Branch: "main", CommitInfo: delivery.CommitInfo{SHA: sha, Message: sha}})
	}
	reader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Products: []string{"p"}, Permissions: []string{"read"}})
	page, err := s.ListCommits(reader, domain.ListCommitsRequest{ProductID: "p", Limit: 20})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("commits: %+v %v", page, err)
	}
	for _, item := range page.Items {
		if !item.HiddenCandidates || !slices.Equal(item.Candidates, []string{"visible-duplicate"}) {
			t.Fatalf("candidate result for %s changed: %+v", item.SHA, item.HistoryLinkResult)
		}
	}
}

func TestFeatureShowsItsHistoryOnce(t *testing.T) {
	s, m := linkFixture(t)
	registered := historyRepositoryID(&m.state, "source")
	for sha, message := range map[string]string{"in-mr": "part ABC-12", "direct": "ABC-12 direct", "stray": "no key"} {
		m.state.BaseCommits = append(m.state.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "c-" + sha}, RegisteredRepositoryID: registered, Branch: "main", CommitInfo: delivery.CommitInfo{SHA: sha, Message: message, CommittedAt: historyNow}})
	}
	m.state.BaseCommits = append(m.state.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "direct-trunk"}, RegisteredRepositoryID: registered, Branch: "trunk", CommitInfo: delivery.CommitInfo{SHA: "direct", Message: "ABC-12 direct", CommittedAt: historyNow}})
	addMR(m, 5, func(r *domain.MergeRequestObservation) {
		r.Title, r.Commits = "ABC-12 login", []delivery.CommitInfo{{SHA: "in-mr", Message: "part ABC-12"}}
	})
	addMR(m, 6, func(r *domain.MergeRequestObservation) {
		r.Title, r.Commits = "Loose", []delivery.CommitInfo{{SHA: "loose", Message: "part"}}
	})
	history := featureHistory(&m.state, "p", "alpha", 50)
	if history.MergeRequestsTotal != 1 || history.CommitsTotal != 1 || history.MergeRequests[0].Number != 5 || history.Commits[0].SHA != "direct" {
		t.Fatalf("%+v", history)
	}
	// Linked by hand to the Feature of its merge request, it is still shown once.
	m.state.HistoryLinks = []domain.HistoryLink{{Meta: domain.Meta{ID: "l", ProductID: "p", FeatureID: "alpha"}, RepositoryID: "source", Commit: "in-mr"}}
	if again := featureHistory(&m.state, "p", "alpha", 50); again.CommitsTotal != 1 {
		t.Fatalf("%+v", again)
	}
	m.state.HistoryLinks[0].FeatureID = "beta"
	if other := featureHistory(&m.state, "p", "beta", 50); other.CommitsTotal != 1 || other.MergeRequestsTotal != 0 {
		t.Fatalf("%+v", other)
	}
	m.state.HistoryLinks = nil
	list := func(in domain.ListCommitsRequest) string {
		in.ProductID = "p"
		page, err := s.ListCommits(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, item := range page.Items {
			out = append(out, item.SHA+":"+item.LinkRule)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	if got := list(domain.ListCommitsRequest{FeatureID: "alpha"}); got != "direct:jira_key in-mr:merge_request" {
		t.Fatal(got)
	}
	if got := list(domain.ListCommitsRequest{Link: "unlinked"}); got != "stray:" {
		t.Fatal(got)
	}
	unlinked, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", Link: "unlinked"})
	if err != nil || len(unlinked.Items) != 1 || unlinked.Items[0].Number != 6 {
		t.Fatalf("%+v %v", unlinked.Items, err)
	}
	m.state.GitObservations = []domain.GitObservation{{Meta: domain.Meta{ID: "o", ProductID: "p"}, RepositoryID: "source", Branch: "topic", Commits: []delivery.CommitInfo{{SHA: "loose"}, {SHA: "keyed", Message: "ABC-12"}, {SHA: "stray"}}}}
	if items := unlinkedGitCommits(m.state, "p", usualProducts(&m.state)); len(items) != 1 || items[0]["commit"] != "stray" {
		t.Fatalf("%v", items)
	}
	for name, read := range map[string]func() (any, error){
		"resume":  func() (any, error) { return s.Resume(context.Background(), "alpha") },
		"summary": func() (any, error) { return s.ResumeSummary(context.Background(), "alpha") },
		"graph":   func() (any, error) { return s.Query(context.Background(), "get_feature_graph", "alpha") },
	} {
		value, err := read()
		raw, _ := json.Marshal(value)
		if err != nil || !strings.Contains(string(raw), "ABC-12 login") || !strings.Contains(string(raw), "ABC-12 direct") {
			t.Fatalf("%s: %v %.300s", name, err, raw)
		}
	}
	if _, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", Link: "unlinked", FeatureID: "alpha"}); err == nil {
		t.Fatal("accepted unlinked together with a Feature")
	}
}

func TestSearchContextFindsMergeRequests(t *testing.T) {
	_, m := linkFixture(t)
	addMR(m, 5, func(r *domain.MergeRequestObservation) { r.Title = "ABC-12 login" })
	store := &historySearchStore{memoryStore: m}
	name := historyRepositoryNames(&m.state, "p")["source"]
	for query, want := range map[string]int{"abc-12": 1, "Login": 1, name + "!5": 1, name + "!55": 0, "absent": 0} {
		out, err := New(store).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: query})
		if err != nil || len(out.MergeRequests) != want {
			t.Fatalf("%s: %+v %v", query, out.MergeRequests, err)
		}
	}
}

type historySearchStore struct{ *memoryStore }

func (historySearchStore) SearchContext(context.Context, domain.ContextSearchRequest) (domain.ContextSearchResult, error) {
	return domain.ContextSearchResult{}, nil
}
func (historySearchStore) ContextExcerpt(context.Context, domain.ContextExcerptRequest) (domain.ContextExcerpt, error) {
	return domain.ContextExcerpt{}, nil
}
func (historySearchStore) GraphNeighbors(context.Context, domain.GraphNeighborsRequest) (domain.GraphNeighborsResult, error) {
	return domain.GraphNeighborsResult{}, nil
}

func TestHistoryLinkPermissions(t *testing.T) {
	s, m := linkFixture(t)
	addMR(m, 5, func(*domain.MergeRequestObservation) {})
	as := func(product string, permissions ...string) context.Context {
		return auth.WithPrincipal(context.Background(), auth.Principal{ID: "agent/x", Kind: "agent", Role: "member", Products: []string{product}, Permissions: permissions})
	}
	data := map[string]any{"repository_id": "source", "merge_request": 5}
	for i, command := range []domain.Command{{Action: "link_repository_history", FeatureID: "alpha", Data: data}, {Action: "unlink_repository_history", ProductID: "p", Data: data}} {
		for name, ctx := range map[string]context.Context{"reader": as("p", "read"), "other product": as("other", "read", "write")} {
			if _, err := s.Execute(ctx, command); err == nil {
				t.Fatalf("%s may %s", name, command.Action)
			}
		}
		if _, err := s.Execute(as("p", "read", "write"), command); err != nil {
			t.Fatalf("a member may not %s: %v", command.Action, err)
		}
		if got := linkOf(t, s, 5); got != []string{"alpha||manual|", "||manual|"}[i] {
			t.Fatal(got)
		}
	}
}

func TestResumeSaysWhereTheOtherMergeRequestsAre(t *testing.T) {
	s, m := linkFixture(t)
	rest := func() (any, bool) {
		t.Helper()
		out, err := s.ResumeSummary(context.Background(), "alpha")
		if err != nil {
			t.Fatal(err)
		}
		value, found := out.(map[string]any)["merge_requests"].(map[string]any)["rest"]
		return value, found
	}
	for i := range 10 {
		addMR(m, 200+i, func(r *domain.MergeRequestObservation) { r.Title = "ABC-12" })
	}
	if value, found := rest(); found {
		t.Fatalf("all merge requests are shown, got %v", value)
	}
	addMR(m, 210, func(r *domain.MergeRequestObservation) { r.Title = "ABC-12" })
	if value, _ := rest(); value != "newest 10 shown; read all with list_merge_requests and feature_id" {
		t.Fatalf("rest = %v", value)
	}
}
