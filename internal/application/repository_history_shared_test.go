package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

func attachSharedRepository(t *testing.T, s *Service, productID, repositoryID, base string) {
	t.Helper()
	exec(t, s, domain.Command{Action: "create_product", ID: productID, Data: map[string]any{"name": "Product " + productID}})
	exec(t, s, domain.Command{Action: "grant_connection", ProductID: productID, Data: map[string]any{"connection_id": "conn"}})
	exec(t, s, domain.Command{Action: "import_repository", ID: repositoryID, ProductID: productID, Data: map[string]any{"connection_id": "conn", "full_name": "owner/source", "role": "APPLICATION", "default_branch": "main", "base_branch": base}})
}

func TestUsualProductInScopedGitReads(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		service := New(store)
		reader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Role: "member", Products: []string{"p", "q"}, Permissions: []string{"read"}})
		if err := store.Update(context.Background(), func(st *domain.State) error {
			st.Products = append(st.Products,
				domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product P", Visibility: "shared"},
				domain.Product{Meta: domain.Meta{ID: "q"}, Name: "Product Q", Visibility: "shared"},
			)
			st.Features = append(st.Features,
				domain.Feature{Meta: domain.Meta{ID: "fp", ProductID: "p"}, Title: "Feature P", Status: "active"},
				domain.Feature{Meta: domain.Meta{ID: "fq", ProductID: "q"}, Title: "Feature Q", Status: "active"},
			)
			st.RegisteredRepositories = append(st.RegisteredRepositories, domain.RegisteredRepository{Meta: domain.Meta{ID: "registered"}, DefaultProductID: "p"})
			for _, product := range []string{"p", "q"} {
				st.Repositories = append(st.Repositories, domain.Repository{Meta: domain.Meta{ID: "repo-" + product, ProductID: product}, RegisteredRepositoryID: "registered", Name: "source", Role: "APPLICATION"})
				st.GitObservations = append(st.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: "observation-" + product, ProductID: product}, RepositoryID: "repo-" + product, Branch: "work", Status: "unknown", Commits: []delivery.CommitInfo{{SHA: "commit-" + product, Message: "unlinked change"}}})
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, product := range []string{"p", "q"} {
			items, err := service.Query(reader, "get_unlinked_git_commits", product)
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if product == "q" {
				want = 0
			}
			if len(items.([]map[string]any)) != want {
				t.Fatalf("%s unlinked commits = %#v", product, items)
			}
			attention, err := service.Query(reader, "list_attention", product)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(unlinkedAttentionOnly(attention)); got != want {
				t.Fatalf("%s attention unlinked count = %d, want %d", product, got, want)
			}
			featureID := "f" + product
			resume, err := service.Resume(reader, featureID)
			if err != nil {
				t.Fatal(err)
			}
			resumeMap := resume.(map[string]any)
			if got := len(resumeMap["unlinked_git_commits"].([]map[string]any)); got != want {
				t.Fatalf("%s resume unlinked count = %d, want %d", product, got, want)
			}
			project, err := service.ProjectContextSummary(reader, product)
			if err != nil {
				t.Fatal(err)
			}
			repositories := project.(map[string]any)["repositories"].([]map[string]any)
			if len(repositories) != 1 || repositories[0]["usual"] != (product == "p") {
				t.Fatalf("%s repository usual flag = %#v", product, repositories)
			}
		}
		privateReader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "private-reader", Kind: "human", Role: "member", Products: []string{"q"}, Permissions: []string{"read"}})
		items, err := service.Query(privateReader, "get_unlinked_git_commits", "q")
		if err != nil || len(items.([]map[string]any)) != 0 {
			t.Fatalf("reader without usual Product access received commits: %#v %v", items, err)
		}
		attention, err := service.Query(privateReader, "list_attention", "q")
		if err != nil || len(unlinkedAttentionOnly(attention)) != 0 {
			t.Fatalf("attention leaked commits from hidden usual Product: %#v %v", attention, err)
		}
		resume, err := service.Resume(privateReader, "fq")
		if err != nil || len(resume.(map[string]any)["unlinked_git_commits"].([]map[string]any)) != 0 {
			t.Fatalf("resume leaked commits from hidden usual Product: %#v %v", resume, err)
		}
		project, err := service.ProjectContextSummary(privateReader, "q")
		if err != nil {
			t.Fatal(err)
		}
		for _, answer := range []any{items, attention, resume, project} {
			encoded, _ := json.Marshal(answer)
			if strings.Contains(string(encoded), "Product P") {
				t.Fatalf("hidden usual Product was named: %s", encoded)
			}
		}
	})
}

func unlinkedAttentionOnly(value any) []map[string]any {
	rows, _ := value.([]map[string]any)
	out := []map[string]any{}
	for _, row := range rows {
		if row["reason"] == "UNLINKED_GIT_COMMITS" {
			out = append(out, row)
		}
	}
	return out
}

func TestListHistoryRejectsDetachedRepository(t *testing.T) {
	s, m, _, _, _ := historyFixture(t)
	addMR(m, 12, func(*domain.MergeRequestObservation) {})
	m.state.BaseCommits = append(m.state.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "base-detached"}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), Branch: "main", CommitInfo: delivery.CommitInfo{SHA: "sha-detached"}})
	detachedAt := historyNow
	repositoryByID(&m.state, "source").DetachedAt = &detachedAt
	if _, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", RepositoryID: "source"}); err == nil || !strings.Contains(err.Error(), "repository is not attached to Product") {
		t.Fatalf("detached merge request repository error = %v", err)
	}
	if _, err := s.ListCommits(context.Background(), domain.ListCommitsRequest{ProductID: "p", RepositoryID: "source"}); err == nil || !strings.Contains(err.Error(), "repository is not attached to Product") {
		t.Fatalf("detached commit repository error = %v", err)
	}
}

func TestFeatureHistoryNamesDetachedRepository(t *testing.T) {
	_, m, _, _, _ := historyFixture(t)
	addMR(m, 12, func(*domain.MergeRequestObservation) {})
	source := repositoryByID(&m.state, "source")
	source.Name = "group/app"
	featureID := ""
	for _, f := range m.state.Features {
		if f.ProductID == "p" {
			featureID = f.ID
		}
	}
	m.state.HistoryLinks = append(m.state.HistoryLinks, domain.HistoryLink{Meta: domain.Meta{ID: "link", ProductID: "p", FeatureID: featureID}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), MergeRequest: 12})
	detachedAt := historyNow
	source.DetachedAt = &detachedAt
	history := featureHistory(&m.state, "p", featureID, 10)
	if len(history.MergeRequests) != 1 || history.MergeRequests[0].RepositoryID != "source" || history.MergeRequests[0].Repository != "group/app" {
		t.Fatalf("detached repository history = %+v", history.MergeRequests)
	}
}

func TestSaveHistoryDoesNotDuplicateBaseCommitsOnReplay(t *testing.T) {
	s, m, _, _, _ := historyFixture(t)
	target, _, err := s.historyTarget(context.Background(), historyRepositoryID(&m.state, "source"), "main", baseCommitHistory)
	if err != nil {
		t.Fatal(err)
	}
	commit := domain.BaseCommit{Meta: domain.Meta{ID: "base-replay"}, RegisteredRepositoryID: target.registeredID, Branch: "main", CommitInfo: delivery.CommitInfo{SHA: "sha-replay"}}
	next := target.sync
	next.Branch = "main"
	if err := s.saveHistory(context.Background(), target, next, nil, []domain.BaseCommit{commit}, nil, historyNow); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, row := range m.state.BaseCommits {
		if row.RegisteredRepositoryID == target.registeredID && row.Branch == "main" && row.SHA == "sha-replay" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("first page save stored %d copies", count)
	}
	if err := s.saveHistory(context.Background(), target, next, nil, []domain.BaseCommit{commit}, nil, historyNow); err != nil {
		t.Fatal(err)
	}
	replayed := 0
	for _, row := range m.state.BaseCommits {
		if row.RegisteredRepositoryID == target.registeredID && row.Branch == "main" && row.SHA == "sha-replay" {
			replayed++
		}
	}
	if replayed != count {
		t.Fatalf("replayed page changed row count from %d to %d: %+v", count, replayed, m.state.BaseCommits)
	}
}

func TestSharedRepositoryHistoryIsReadOnceAndUsesUsualProduct(t *testing.T) {
	s, m, provider, source, _ := historyFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	if registeredRepositoryByID(&m.state, historyRepositoryID(&m.state, "source")).DefaultProductID != "p" {
		t.Fatal("first import did not set the usual Product")
	}
	provider.items[source] = []delivery.PullRequestObservation{historyMR(9, historyNow.Add(-time.Hour))}
	readCount := 0
	provider.onList = func(repository string, _ int) {
		if repository == source {
			readCount++
		}
	}
	syncHistory(t, s, historyNow)
	if readCount != 1 {
		t.Fatalf("shared repository read %d times", readCount)
	}
	if rows := historyRows(m); len(rows) != 1 || rows[9].ProductID != "" || rows[9].RepositoryID != "" {
		t.Fatalf("history rows: %+v", rows)
	}
	pageA, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", Limit: 20})
	if err != nil || len(pageA.Items) != 1 || pageA.Items[0].RepositoryID != "source" || pageA.Items[0].RegisteredRepositoryID == "" {
		t.Fatalf("Product A list: %+v %v", pageA, err)
	}
	pageB, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "product-b", Limit: 20})
	if err != nil || len(pageB.Items) != 0 {
		t.Fatalf("non-usual Product list: %+v %v", pageB, err)
	}
	pageB, err = s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "product-b", RepositoryID: "repo-b", Limit: 20})
	if err != nil || len(pageB.Items) != 1 || pageB.Items[0].RepositoryID != "repo-b" {
		t.Fatalf("repository-specific list: %+v %v", pageB, err)
	}
	if _, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", RepositoryID: "repo-b", Limit: 20}); err == nil || strings.Contains(err.Error(), "product-b") {
		t.Fatalf("Product A could read with another Product's repository ID: %v", err)
	}
	if _, err := s.ListCommits(context.Background(), domain.ListCommitsRequest{ProductID: "p", RepositoryID: "repo-b", Limit: 20}); err == nil || strings.Contains(err.Error(), "product-b") {
		t.Fatalf("Product A could read commits with another Product's repository ID: %v", err)
	}

	result, err := s.Execute(context.Background(), domain.Command{Action: "set_repository_default_product", Actor: "agent/test", ProductID: "product-b", ID: "repo-b"})
	if err != nil || !result.(domain.Repository).Usual {
		t.Fatalf("default action did not return the Product repository as usual: %+v %v", result, err)
	}
	pageA, _ = s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", Limit: 20})
	pageB, _ = s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "product-b", Limit: 20})
	if len(pageA.Items) != 0 || len(pageB.Items) != 1 {
		t.Fatalf("usual Product change not applied: A=%+v B=%+v", pageA.Items, pageB.Items)
	}
	contextB, err := s.ProjectContextSummary(context.Background(), "product-b")
	if err != nil {
		t.Fatal(err)
	}
	repositories := contextB.(map[string]any)["repositories"].([]map[string]any)
	if len(repositories) != 1 || repositories[0]["usual"] != true {
		t.Fatalf("usual flag missing: %#v", repositories)
	}
	registeredRepositoryByID(&m.state, historyRepositoryID(&m.state, "source")).DefaultProductID = ""
	pageA, _ = s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", Limit: 20})
	pageB, _ = s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "product-b", Limit: 20})
	if len(pageA.Items) != 1 || len(pageB.Items) != 1 {
		t.Fatalf("unlinked history without a usual Product should appear in both attachments: A=%+v B=%+v", pageA.Items, pageB.Items)
	}
}

func TestListHistoryPageAcrossManyRepositoriesAndCommits(t *testing.T) {
	s, m, _, _, _ := historyFixture(t)
	for i := 0; i < 300; i++ {
		productID := []string{"p", "product-b", "product-c"}[i%3]
		repositoryID := fmt.Sprintf("repo-%03d", i)
		if productID != "p" && !slices.ContainsFunc(m.state.Products, func(p domain.Product) bool { return p.ID == productID }) {
			m.state.Products = append(m.state.Products, domain.Product{Meta: domain.Meta{ID: productID}, Name: "Product " + productID})
		}
		m.state.Repositories = append(m.state.Repositories, domain.Repository{Meta: domain.Meta{ID: repositoryID, ProductID: productID}, RegisteredRepositoryID: "registered-" + repositoryID, Name: repositoryID})
		m.state.RegisteredRepositories = append(m.state.RegisteredRepositories, domain.RegisteredRepository{Meta: domain.Meta{ID: "registered-" + repositoryID}})
		m.state.RepositoryBindings = append(m.state.RepositoryBindings, domain.RepositoryBinding{Meta: domain.Meta{ID: "binding-" + repositoryID, ProductID: productID}, RepositoryID: repositoryID, FullName: "group/" + repositoryID, BaseBranch: "main"})
		if productID == "p" {
			for n := 0; n < 200; n++ {
				m.state.BaseCommits = append(m.state.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: fmt.Sprintf("commit-%03d-%03d", i, n)}, RegisteredRepositoryID: "registered-" + repositoryID, Branch: "main", CommitInfo: delivery.CommitInfo{SHA: fmt.Sprintf("sha-%03d-%03d", i, n), Message: "commit"}})
			}
		}
	}
	page, err := s.ListCommits(context.Background(), domain.ListCommitsRequest{ProductID: "p", Limit: 25})
	if err != nil || len(page.Items) != 25 || page.NextCursor == "" {
		t.Fatalf("first history page: count=%d cursor=%q err=%v", len(page.Items), page.NextCursor, err)
	}
	if page.Items[0].ID != "commit-297-199" || page.Items[24].ID == page.Items[0].ID {
		t.Fatalf("unexpected page ordering/content: first=%q last=%q", page.Items[0].ID, page.Items[24].ID)
	}
}

func TestImportRepositorySetsUsualProductAndDefaultActionPermission(t *testing.T) {
	s, m, _ := externalFixture(t)
	registeredID := historyRepositoryID(&m.state, "source")
	if got := usualProduct(&m.state, registeredID); got != "p" {
		t.Fatalf("first import usual Product = %q", got)
	}
	registeredRepositoryByID(&m.state, registeredID).DefaultProductID = ""
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	if got := registeredRepositoryByID(&m.state, registeredID).DefaultProductID; got != "p" {
		t.Fatalf("single existing attachment did not become usual: %q", got)
	}
	registeredRepositoryByID(&m.state, registeredID).DefaultProductID = ""
	attachSharedRepository(t, s, "product-c", "repo-c", "main")
	if got := registeredRepositoryByID(&m.state, registeredID).DefaultProductID; got != "" {
		t.Fatalf("multiple existing attachments set a usual Product: %q", got)
	}
	registeredRepositoryByID(&m.state, registeredID).DefaultProductID = "p"

	writeOnly := auth.WithPrincipal(context.Background(), auth.Principal{ID: "writer", Kind: "human", Products: []string{"product-b"}, Permissions: []string{"read", "write"}})
	if _, err := s.Execute(writeOnly, domain.Command{Action: "set_repository_default_product", ProductID: "product-b", ID: "repo-b"}); err == nil {
		t.Fatal("write permission bypassed import-level repository administration permission")
	}
	selectedOnly := auth.WithPrincipal(context.Background(), auth.Principal{ID: "selected-admin", Kind: "human", Role: "admin", Products: []string{"product-b"}, Permissions: []string{"admin", "read", "write"}})
	if _, err := s.Execute(selectedOnly, domain.Command{Action: "set_repository_default_product", ProductID: "product-b", ID: "repo-b"}); err == nil || strings.Contains(err.Error(), "p") {
		t.Fatalf("setting a usual Product without permission in the current usual Product was not refused generically: %v", err)
	}
	admin := auth.WithPrincipal(context.Background(), auth.Principal{ID: "admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin", "read", "write"}})
	if _, err := s.Execute(admin, domain.Command{Action: "set_repository_default_product", ProductID: "product-b", ID: "repo-b"}); err != nil {
		t.Fatal(err)
	}
	if got := usualProduct(&m.state, registeredID); got != "product-b" {
		t.Fatalf("default action did not update usual Product: %q", got)
	}
}

func TestSharedRepositoryReadsDistinctBaseBranches(t *testing.T) {
	s, m, provider := commitFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "trunk")
	provider.push(3, historyNow.Add(-time.Hour))
	syncHistory(t, s, historyNow)
	if len(provider.observedBranches) != 2 || provider.observedBranches[0] != "trunk" || provider.observedBranches[1] != "main" {
		t.Fatalf("branches read: %v", provider.observedBranches)
	}
	branches := map[string]int{}
	for _, row := range m.state.BaseCommits {
		branches[row.Branch]++
	}
	if branches["main"] != 3 || branches["trunk"] != 3 {
		t.Fatalf("commit branches: %v", branches)
	}
	page, err := s.ListCommits(context.Background(), domain.ListCommitsRequest{ProductID: "p", Limit: 20})
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("main branch list: %d %v", len(page.Items), err)
	}
	page, err = s.ListCommits(context.Background(), domain.ListCommitsRequest{ProductID: "product-b", RepositoryID: "repo-b", Limit: 20})
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("repository-specific trunk branch list: %d %v", len(page.Items), err)
	}
	page, err = s.ListCommits(context.Background(), domain.ListCommitsRequest{ProductID: "product-b", Limit: 20})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("unlinked commits leaked outside the usual Product: %d %v", len(page.Items), err)
	}
}

func TestCurrentRepositoryBindingWinsHistoryBranchAndConnection(t *testing.T) {
	s, m, _, _, _ := historyFixture(t)
	registeredID := historyRepositoryID(&m.state, "source")
	old := *repositoryBinding(&m.state, "source")
	old.ID, old.ConnectionID, old.BaseBranch = "old-binding", "old-connection", "legacy"
	m.state.RepositoryBindings = append(m.state.RepositoryBindings, old)
	current := old
	current.ID, current.ConnectionID, current.BaseBranch, current.FullName = "current-binding", "conn", "main", "group/current"
	m.state.RepositoryBindings = append(m.state.RepositoryBindings, current)
	addMR(m, 88, func(*domain.MergeRequestObservation) {})

	bindings := currentRepositoryBindings(&m.state)
	if len(bindings) != 2 || !slices.ContainsFunc(bindings, func(binding domain.RepositoryBinding) bool { return binding.ID == "current-binding" }) {
		t.Fatalf("current bindings: %+v", bindings)
	}
	page, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", Limit: 20})
	if err != nil || len(page.Items) != 1 || page.Items[0].Repository != "group/current" {
		t.Fatalf("history name did not use current full name: %+v %v", page.Items, err)
	}
	legacy, provider, err := s.historyTarget(context.Background(), registeredID, "legacy", baseCommitHistory)
	if err != nil || provider != nil || legacy.binding.ID != "" {
		t.Fatalf("old base branch remained active: target=%+v provider=%v err=%v", legacy, provider, err)
	}
	target, provider, err := s.historyTarget(context.Background(), registeredID, "main", baseCommitHistory)
	if err != nil || provider == nil || target.binding.ID != "current-binding" || target.conn.ID != "conn" {
		t.Fatalf("current branch/connection not selected: target=%+v provider=%v err=%v", target, provider, err)
	}
}

func TestHistoryTargetUsesUsualConnectionAndStableFallback(t *testing.T) {
	s, m, _, _, _ := historyFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	registeredID := historyRepositoryID(&m.state, "source")
	registeredRepositoryByID(&m.state, registeredID).DefaultProductID = "product-b"
	bConnection := *connection(&m.state, "conn")
	bConnection.Meta.ID, bConnection.ProductID = "conn-b", "product-b"
	m.state.GitHubConnections = append(m.state.GitHubConnections, bConnection)
	repositoryBinding(&m.state, "repo-b").ConnectionID = "conn-b"

	target, _, err := s.historyTarget(context.Background(), registeredID, "", mergeRequestHistory)
	if err != nil || target.binding.ProductID != "product-b" || target.conn.ID != "conn-b" {
		t.Fatalf("usual Product connection was not preferred: %+v %v", target, err)
	}

	m.state.Products = append(m.state.Products, domain.Product{Meta: domain.Meta{ID: "a-product"}, Name: "Product A"})
	m.state.Repositories = append(m.state.Repositories, domain.Repository{Meta: domain.Meta{ID: "repo-a", ProductID: "a-product"}, RegisteredRepositoryID: registeredID, Name: "owner/source"})
	m.state.RepositoryBindings = append(m.state.RepositoryBindings, domain.RepositoryBinding{Meta: domain.Meta{ID: "binding-a", ProductID: "a-product"}, RepositoryID: "repo-a", ConnectionID: "conn", FullName: "owner/source", Role: "APPLICATION", BaseBranch: "trunk", DefaultBranch: "main"})
	m.state.ConnectionGrants = append(m.state.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ProductID: "a-product"}, ConnectionID: "conn"})
	repositoryBinding(&m.state, "repo-b").ConnectionID = "missing"

	target, _, err = s.historyTarget(context.Background(), registeredID, "", mergeRequestHistory)
	if err != nil || target.binding.ProductID != "a-product" {
		t.Fatalf("fallback connection order was not stable: %+v %v", target, err)
	}
	target, _, err = s.historyTarget(context.Background(), registeredID, "trunk", baseCommitHistory)
	if err != nil || target.binding.ProductID != "a-product" {
		t.Fatalf("base branch used an attachment with another branch: %+v %v", target, err)
	}
	target, _, err = s.historyTarget(context.Background(), registeredID, "main", baseCommitHistory)
	if err != nil || target.binding.ProductID != "p" {
		t.Fatalf("main base branch used the invalid usual connection or wrong attachment: %+v %v", target, err)
	}
}

func TestSaveHistoryRechecksLiveConnectionAttachment(t *testing.T) {
	s, m, _, _, _ := historyFixture(t)
	registeredID := historyRepositoryID(&m.state, "source")
	target, _, err := s.historyTarget(context.Background(), registeredID, "", mergeRequestHistory)
	if err != nil {
		t.Fatal(err)
	}
	m.state.RepositoryBindings = nil
	row := domain.MergeRequestObservation{Meta: domain.Meta{ID: "detached-mr"}, RegisteredRepositoryID: registeredID, IID: 9}
	next := domain.RepositoryHistorySync{Since: historyNow, Cursor: historyNow}
	if err := s.saveHistory(context.Background(), target, next, []domain.MergeRequestObservation{row}, nil, nil, historyNow); err != nil {
		t.Fatal(err)
	}
	if len(m.state.MergeRequestObservations) != 0 || len(m.state.RepositoryHistorySyncs) != 0 {
		t.Fatalf("detached repository history was saved: MRs=%+v syncs=%+v", m.state.MergeRequestObservations, m.state.RepositoryHistorySyncs)
	}
}

func TestCrossProductLinkVisibilityAndRulePrecedence(t *testing.T) {
	s, m := linkFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	m.state.Features = append(m.state.Features,
		domain.Feature{Meta: domain.Meta{ID: "feature-b", ProductID: "product-b"}, Title: "Feature B", Status: "active", JiraKeys: []string{"BKEY-1"}},
		domain.Feature{Meta: domain.Meta{ID: "archived", ProductID: "p"}, Title: "Archived", Status: "archived", JiraKeys: []string{"ARCH-1"}})
	addMR(m, 30, func(r *domain.MergeRequestObservation) {
		r.Title, r.FeatureRefs = "BKEY-1 change", []string{"feature-b"}
	})
	page, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", RepositoryID: "source", Limit: 20})
	if err != nil || len(page.Items) != 1 || page.Items[0].FeatureID != "feature-b" || page.Items[0].ProductID != "product-b" {
		t.Fatalf("cross Product link: %+v %v", page.Items, err)
	}
	withoutRepo, _ := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", Limit: 20})
	if len(withoutRepo.Items) != 0 {
		t.Fatalf("foreign linked row appeared unlinked: %+v", withoutRepo.Items)
	}

	limited := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Products: []string{"p"}, Permissions: []string{"read"}})
	hidden, err := s.ListMergeRequests(limited, domain.ListMergeRequestsRequest{ProductID: "p", RepositoryID: "source", Limit: 20})
	if err != nil || len(hidden.Items) != 1 || !hidden.Items[0].LinkedElsewhere || hidden.Items[0].FeatureID != "" || hidden.Items[0].ProductID != "" || hidden.Items[0].IntegrationID != "" || hidden.Items[0].LinkRule != "" {
		t.Fatalf("hidden link: %+v %v", hidden.Items, err)
	}
	body, _ := json.Marshal(hidden)
	if strings.Contains(string(body), "feature-b") || strings.Contains(string(body), "Feature B") {
		t.Fatalf("hidden Product leaked: %s", body)
	}
	linked, err := s.ListMergeRequests(limited, domain.ListMergeRequestsRequest{ProductID: "p", RepositoryID: "source", Link: "linked", Limit: 20})
	if err != nil || len(linked.Items) != 1 || !linked.Items[0].LinkedElsewhere {
		t.Fatalf("linked filter omitted a hidden link: %+v %v", linked.Items, err)
	}

	// Ambiguous candidates from another Product are removed without exposing their IDs.
	m.state.Features = append(m.state.Features,
		domain.Feature{Meta: domain.Meta{ID: "duplicate-b", ProductID: "product-b"}, Title: "Duplicate", Status: "active", JiraKeys: []string{"DUP-1"}},
		domain.Feature{Meta: domain.Meta{ID: "duplicate-c", ProductID: "product-b"}, Title: "Duplicate", Status: "active", JiraKeys: []string{"DUP-1"}})
	addMR(m, 32, func(r *domain.MergeRequestObservation) { r.Title = "DUP-1" })
	hiddenCandidates, err := s.ListMergeRequests(limited, domain.ListMergeRequestsRequest{ProductID: "p", RepositoryID: "source", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundHiddenCandidates := false
	for _, item := range hiddenCandidates.Items {
		if item.Number == 32 {
			foundHiddenCandidates = item.HiddenCandidates && len(item.Candidates) == 0
			if strings.Contains(item.Title, "duplicate-") || strings.Contains(item.Title, "Duplicate") {
				t.Fatalf("hidden candidate title leaked: %+v", item)
			}
		}
	}
	if !foundHiddenCandidates {
		t.Fatalf("hidden candidates were not redacted: %+v", hiddenCandidates.Items)
	}
	hiddenCandidateJSON, _ := json.Marshal(hiddenCandidates)
	if strings.Contains(string(hiddenCandidateJSON), "duplicate-b") || strings.Contains(string(hiddenCandidateJSON), "duplicate-c") || strings.Contains(string(hiddenCandidateJSON), "Duplicate") {
		t.Fatalf("hidden candidate data leaked: %s", hiddenCandidateJSON)
	}
	manualState := m.state
	manualState.HistoryLinks = []domain.HistoryLink{{Meta: domain.Meta{ID: "manual-p", ProductID: "p", FeatureID: "alpha"}, RegisteredRepositoryID: historyRepositoryID(&m.state, "source"), MergeRequest: 30}}
	featureHistory := featureHistoryForContext(limited, &manualState, "p", "alpha", 20)
	featureHistoryJSON, _ := json.Marshal(featureHistory)
	if strings.Contains(string(featureHistoryJSON), "feature-b") || strings.Contains(string(featureHistoryJSON), "Feature B") {
		t.Fatalf("feature history leaked a hidden Feature reference: %s", featureHistoryJSON)
	}

	noBWrite := auth.WithPrincipal(context.Background(), auth.Principal{ID: "writer", Kind: "human", Products: []string{"p"}, Permissions: []string{"read", "write"}})
	if _, err := s.Execute(noBWrite, domain.Command{Action: "link_repository_history", ProductID: "p", FeatureID: "alpha", Data: map[string]any{"repository_id": "source", "merge_request": 30}}); err == nil || strings.Contains(err.Error(), "product-b") {
		t.Fatalf("cross Product link refusal: %v", err)
	}
	if _, err := s.Execute(noBWrite, domain.Command{Action: "unlink_repository_history", ProductID: "p", Data: map[string]any{"repository_id": "source", "merge_request": 30, "automatic": true}}); err == nil || strings.Contains(err.Error(), "product-b") {
		t.Fatalf("cross Product unlink refusal: %v", err)
	}
	registered := historyRepositoryID(&m.state, "source")
	if _, err := s.Execute(noBWrite, domain.Command{Action: "unlink_repository_history", ProductID: "p", Data: map[string]any{"repository_id": registered, "merge_request": 30}}); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "list_merge_requests") {
		t.Fatalf("registered repository ID refusal: %v", err)
	}
	withBoth := auth.WithPrincipal(context.Background(), auth.Principal{ID: "writer", Kind: "human", Products: []string{"p", "product-b"}, Permissions: []string{"read", "write"}})
	if _, err := s.Execute(withBoth, domain.Command{Action: "link_repository_history", ProductID: "product-b", FeatureID: "feature-b", Data: map[string]any{"repository_id": "repo-b", "merge_request": 30}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(withBoth, domain.Command{Action: "unlink_repository_history", ProductID: "p", Data: map[string]any{"repository_id": "source", "merge_request": 30}}); err != nil {
		t.Fatal(err)
	}
	if len(m.state.HistoryLinks) != 1 || m.state.HistoryLinks[0].FeatureID != "" {
		t.Fatalf("cross Product unlink did not replace the global decision: %+v", m.state.HistoryLinks)
	}

	m.state.Features = append(m.state.Features,
		domain.Feature{Meta: domain.Meta{ID: "title-a", ProductID: "p"}, Title: "Title A", Status: "active", JiraKeys: []string{"AKEY-1"}},
		domain.Feature{Meta: domain.Meta{ID: "title-b", ProductID: "product-b"}, Title: "Title B", Status: "active", JiraKeys: []string{"TKEY-1"}})
	addMR(m, 31, func(r *domain.MergeRequestObservation) {
		r.Title, r.SourceBranch, r.Commits = "AKEY-1 TKEY-1", "feature/BKEY-1", []delivery.CommitInfo{{Message: "BKEY-1"}}
	})
	page, _ = s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", RepositoryID: "source", Limit: 20})
	for _, item := range page.Items {
		if item.Number == 31 && (item.FeatureID != "feature-b" || item.LinkRule != "jira_key") {
			t.Fatalf("Jira place precedence: %+v", item.HistoryLinkResult)
		}
	}
	addMR(m, 33, func(r *domain.MergeRequestObservation) {
		r.Title, r.SourceBranch = "Change", "topic"
		r.Commits = []delivery.CommitInfo{{Message: "AKEY-1"}, {Message: "TKEY-1"}}
	})
	page, _ = s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p", RepositoryID: "source", Limit: 20})
	for _, item := range page.Items {
		if item.Number == 33 && (item.FeatureID != "" || item.LinkRule != "jira_key" || strings.Join(item.Candidates, ",") != "title-a,title-b") {
			t.Fatalf("commit messages were not evaluated as one Jira place: %+v", item.HistoryLinkResult)
		}
	}
}

func TestHistoryLinkAuthorizationFollowsCommitMergeRequestAndDecodesJSONNumber(t *testing.T) {
	s, m := linkFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	m.state.Features = append(m.state.Features, domain.Feature{Meta: domain.Meta{ID: "feature-b", ProductID: "product-b"}, Status: "active"})
	registeredID := historyRepositoryID(&m.state, "source")
	addMR(m, 42, func(row *domain.MergeRequestObservation) {
		row.FeatureRefs = []string{"feature-b"}
		row.Commits = []delivery.CommitInfo{{SHA: "commit-42", Message: "change"}}
	})
	m.state.BaseCommits = append(m.state.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "base-42"}, RegisteredRepositoryID: registeredID, Branch: "main", CommitInfo: delivery.CommitInfo{SHA: "commit-42", Message: "change"}})
	caller := auth.WithPrincipal(context.Background(), auth.Principal{ID: "writer", Kind: "human", Products: []string{"p"}, Permissions: []string{"read", "write"}})
	for _, data := range []map[string]any{
		{"repository_id": "source", "merge_request": json.Number("42")},
		{"repository_id": "source", "commit": "commit-42"},
	} {
		_, err := s.Execute(caller, domain.Command{Action: "link_repository_history", ProductID: "p", FeatureID: "alpha", Data: data})
		if err == nil || !strings.Contains(err.Error(), "history record is linked in another Product") {
			t.Fatalf("cross-Product merge request link was not protected: %v", err)
		}
	}
}

func TestArchivedFeatureAndDuplicateCrossProductKey(t *testing.T) {
	s, m := linkFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	m.state.Features = append(m.state.Features,
		domain.Feature{Meta: domain.Meta{ID: "archived", ProductID: "p"}, Title: "Archived", Status: "archived", JiraKeys: []string{"ARCH-1"}},
		domain.Feature{Meta: domain.Meta{ID: "same-key-b", ProductID: "product-b"}, Title: "Other", Status: "active", JiraKeys: []string{"ABC-12"}},
		domain.Feature{Meta: domain.Meta{ID: "feature-b", ProductID: "product-b"}, Title: "Feature B", Status: "active", JiraKeys: []string{"BKEY-1"}})
	addMR(m, 45, func(r *domain.MergeRequestObservation) { r.Title = "ARCH-1" })
	if got := linkOf(t, s, 45); got != "|||" {
		t.Fatalf("archived Feature linked automatically: %q", got)
	}
	if _, err := s.Execute(context.Background(), domain.Command{Action: "link_repository_history", ProductID: "p", FeatureID: "archived", Actor: "agent", Data: map[string]any{"repository_id": "source", "merge_request": 45}}); err != nil {
		t.Fatal(err)
	}
	if got := linkOf(t, s, 45); got != "archived||manual|" {
		t.Fatalf("manual link to archived Feature did not work: %q", got)
	}
	addMR(m, 41, func(r *domain.MergeRequestObservation) { r.Title = "ABC-12" })
	if got := linkOf(t, s, 41); got != "||jira_key|alpha,same-key-b" {
		t.Fatalf("cross Product duplicate key: %q", got)
	}
	addMR(m, 42, func(r *domain.MergeRequestObservation) {
		r.Title, r.Commits = "ABC-123", []delivery.CommitInfo{{Message: "BKEY-1"}}
	})
	if got := linkOf(t, s, 42); got != "beta||jira_key|" {
		t.Fatalf("title did not win over commit message: %q", got)
	}
}
