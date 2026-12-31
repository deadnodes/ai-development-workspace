package application

import (
	"context"
	"fmt"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"slices"
	"testing"
	"time"
)

func TestUnlinkedGitCommitsRemainAttentionUntilLinked(t *testing.T) {
	now := time.Now().UTC()
	state := domain.EmptyState()
	state.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "Product"}}
	state.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo", ProductID: "p"}, Name: "service"}}
	state.GitObservations = []domain.GitObservation{{Meta: domain.Meta{ID: "obs", ProductID: "p"}, RepositoryID: "repo", Branch: "codex/work", HeadCommit: "head", MainCommit: "base", ObservedAt: now, Commits: []delivery.CommitInfo{{SHA: "head", Message: "Unlinked work", URL: "https://example.test/commit/head"}}}}
	items := unlinkedGitCommits(state, "p", usualProducts(&state))
	if len(items) != 1 || items[0]["reason"] != "UNLINKED_GIT_COMMIT" {
		t.Fatalf("items=%v", items)
	}
	state.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "i", ProductID: "p"}, Commits: []domain.Commit{{RepositoryID: "repo", SHA: "head"}}}}
	if got := unlinkedGitCommits(state, "p", usualProducts(&state)); len(got) != 0 {
		t.Fatalf("linked commit still requires attention: %v", got)
	}
}

func TestAttentionSummarizesUnlinkedCommitsPerRepository(t *testing.T) {
	now := time.Now().UTC()
	state := domain.EmptyState()
	state.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}}}
	state.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo", ProductID: "p"}, Name: "group/app"}}
	for i := 0; i < 8; i++ {
		state.GitObservations = append(state.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: fmt.Sprintf("obs-%d", i), ProductID: "p"}, RepositoryID: "repo", Branch: fmt.Sprintf("topic-%d", i), ObservedAt: now, Commits: []delivery.CommitInfo{{SHA: fmt.Sprintf("sha-%d", i), Message: "unlinked", AuthoredAt: now.Add(time.Duration(i) * time.Minute)}}})
	}
	items := unlinkedGitCommitAttention(unlinkedGitCommits(state, "p", usualProducts(&state)))
	if len(items) != 1 || items[0]["reason"] != "UNLINKED_GIT_COMMITS" || items[0]["count"] != 8 || len(items[0]["examples"].([]map[string]any)) != 5 || items[0]["suggested_action"] != "Call get_unlinked_git_commits for the full list." {
		t.Fatalf("repository attention=%v", items)
	}
	examples := items[0]["examples"].([]map[string]any)
	if examples[0]["commit"] != "sha-7" {
		t.Fatalf("newest commit was not first: %v", examples[0])
	}
}

func TestListAttentionReturnsRepositorySummary(t *testing.T) {
	s, m, _ := externalFixture(t)
	now := time.Now().UTC()
	for i := 0; i < 8; i++ {
		m.state.GitObservations = append(m.state.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: fmt.Sprintf("obs-%d", i), ProductID: "p"}, RepositoryID: "source", Branch: fmt.Sprintf("topic-%d", i), ObservedAt: now.Add(time.Duration(i) * time.Minute), Commits: []delivery.CommitInfo{{SHA: fmt.Sprintf("sha-%d", i), Message: "unlinked"}}})
	}
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, item := range value.([]map[string]any) {
		if item["reason"] == "UNLINKED_GIT_COMMITS" {
			count++
			if item["repository_id"] != "source" || item["count"] != 8 || len(item["examples"].([]map[string]any)) != 5 {
				t.Fatalf("attention item=%v", item)
			}
		}
	}
	if count != 1 {
		t.Fatalf("repository summaries=%d", count)
	}
}

func BenchmarkUnlinkedGitCommitsRepeatedObservations(b *testing.B) {
	state := domain.EmptyState()
	state.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}}}
	state.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo", ProductID: "p"}, Name: "group/app"}}
	commits := make([]delivery.CommitInfo, 1000)
	for i := range commits {
		commits[i] = delivery.CommitInfo{SHA: fmt.Sprintf("commit-%04d", i), Message: "unlinked change"}
	}
	for i := 0; i < 50; i++ {
		state.GitObservations = append(state.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: fmt.Sprintf("observation-%02d", i), ProductID: "p"}, RepositoryID: "repo", Branch: fmt.Sprintf("branch-%02d", i), Commits: commits})
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		unlinkedGitCommits(state, "p", usualProducts(&state))
	}
}

func TestUnlinkedGitCommitsSkipRepositoryWithAnotherUsualProduct(t *testing.T) {
	state := domain.EmptyState()
	state.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}}, {Meta: domain.Meta{ID: "q"}}}
	state.RegisteredRepositories = []domain.RegisteredRepository{{Meta: domain.Meta{ID: "rr"}, DefaultProductID: "q"}}
	state.Repositories = []domain.Repository{
		{Meta: domain.Meta{ID: "repo-p", ProductID: "p"}, RegisteredRepositoryID: "rr", Name: "group/app"},
		{Meta: domain.Meta{ID: "repo-q", ProductID: "q"}, RegisteredRepositoryID: "rr", Name: "group/app"},
	}
	state.GitObservations = []domain.GitObservation{{Meta: domain.Meta{ID: "obs", ProductID: "p"}, RepositoryID: "repo-p", Branch: "topic", Commits: []delivery.CommitInfo{{SHA: "stray", Message: "Unlinked"}}}}
	if got := unlinkedGitCommits(state, "p", usualProducts(&state)); len(got) != 0 {
		t.Fatalf("foreign usual Product repository remained in the unlinked queue: %v", got)
	}
}

func TestUnlinkedGitCommitsSkipDetachedRepository(t *testing.T) {
	state := domain.EmptyState()
	detachedAt := time.Now().UTC()
	state.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}}}
	state.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo", ProductID: "p"}, DetachedAt: &detachedAt}}
	state.GitObservations = []domain.GitObservation{{Meta: domain.Meta{ID: "obs", ProductID: "p"}, RepositoryID: "repo", Branch: "topic", Commits: []delivery.CommitInfo{{SHA: "stray", Message: "Unlinked"}}}}
	if got := unlinkedGitCommits(state, "p", usualProducts(&state)); len(got) != 0 {
		t.Fatalf("detached repository remained in the unlinked queue: %v", got)
	}
}

func TestUnlinkedBranchDriftIsNotActionableAttention(t *testing.T) {
	s, m, _ := externalFixture(t)
	now := time.Now().UTC()
	m.state.GitObservations = []domain.GitObservation{{
		Meta:         domain.Meta{ID: "stale", ProductID: "p", CreatedAt: now},
		RepositoryID: "source", Branch: "codex/old-work", MainCommit: "base", HeadCommit: "head",
		Ahead: 3, Behind: 12, Status: "diverged", ObservedAt: now,
	}}
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range value.([]map[string]any) {
		if item["reason"] == "BRANCH_BEHIND" || item["reason"] == "BRANCH_DIVERGED" {
			t.Fatalf("unlinked stale branch became actionable: %v", item)
		}
	}
}

func TestBranchDriftRemainsGitContextNotOperationsAttention(t *testing.T) {
	s, m, _ := externalFixture(t)
	now := time.Now().UTC()
	in := integration(&m.state, "i")
	in.Status = "working"
	in.Owner = "agent/test"
	m.state.GitObservations = []domain.GitObservation{{
		Meta:          domain.Meta{ID: "active-drift", ProductID: "p", FeatureID: "f", CreatedAt: now},
		IntegrationID: "i", RepositoryID: "source", Branch: "codex/active-work", MainCommit: "base", HeadCommit: "head",
		Ahead: 2, Behind: 4, Status: "diverged", ObservedAt: now,
	}}
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range value.([]map[string]any) {
		if item["id"] == "active-drift" || item["reason"] == "BRANCH_BEHIND" || item["reason"] == "BRANCH_DIVERGED" {
			t.Fatalf("branch drift became an Operations attention item: %v", item)
		}
	}
	gitState, err := s.Query(context.Background(), "get_integration_git", "i")
	if err != nil || len(gitState.(map[string]any)["observations"].([]domain.GitObservation)) != 1 {
		t.Fatalf("branch drift was lost from Git context: %v", gitState)
	}
}

func TestAttentionGroupsRepositoryRefreshFailuresAndSuppressesLaterSuccess(t *testing.T) {
	s, m, _ := externalFixture(t)
	now := time.Now().UTC()
	failure := func(id, kind string, at time.Time) domain.ExternalOperation {
		finished := at
		return domain.ExternalOperation{Meta: domain.Meta{ID: id, ProductID: "p", CreatedAt: at}, Kind: kind, RepositoryID: "source", EnvironmentID: "dev", ApplicationID: "app", Status: "FAILED", FinishedAt: &finished}
	}
	m.state.Operations = append(m.state.Operations,
		failure("git-1", "REFRESH_REPOSITORY_GIT", now),
		failure("git-2", "REFRESH_REPOSITORY_GIT", now.Add(time.Second)),
		failure("runtime-1", "REFRESH_RUNTIME", now),
		failure("other-1", "INTELLIGENCE", now),
	)
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	items := value.([]map[string]any)
	seen := map[string]map[string]any{}
	for _, item := range items {
		seen[item["id"].(string)] = item
	}
	git := seen["git-2"]
	if git == nil || git["reason"] != "GIT_SYNC_FAILED" || git["count"] != 2 || git["repository_id"] != "source" {
		t.Fatalf("repository failure attention=%v", items)
	}
	if runtime := seen["runtime-1"]; runtime == nil || runtime["reason"] != "RUNTIME_REFRESH_FAILED" {
		t.Fatalf("runtime refresh was misclassified: %v", items)
	}
	if other := seen["other-1"]; other == nil || other["reason"] != "OPERATION_FAILED" {
		t.Fatalf("non-deployment operation was misclassified: %v", items)
	}
	partialAt := now.Add(1500 * time.Millisecond)
	m.state.Operations = append(m.state.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: "git-partial", ProductID: "p", CreatedAt: partialAt}, Kind: "REFRESH_REPOSITORY_GIT", RepositoryID: "source", Status: "SUCCEEDED", FinishedAt: &partialAt})
	m.state.OperationSteps = append(m.state.OperationSteps, domain.OperationStep{OperationID: "git-partial", Evidence: map[string]string{"failed_branches": "1", "remaining_branches": "0"}})
	value, err = s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(value.([]map[string]any), func(item map[string]any) bool { return item["id"] == "git-2" }) {
		t.Fatal("a partial scan hid the repository failure")
	}
	successAt := now.Add(2 * time.Second)
	m.state.Operations = append(m.state.Operations,
		domain.ExternalOperation{Meta: domain.Meta{ID: "git-ok", ProductID: "p", CreatedAt: successAt}, Kind: "REFRESH_REPOSITORY_GIT", RepositoryID: "source", Status: "SUCCEEDED", FinishedAt: &successAt},
		domain.ExternalOperation{Meta: domain.Meta{ID: "runtime-ok", ProductID: "p", CreatedAt: successAt}, Kind: "REFRESH_RUNTIME", EnvironmentID: "dev", ApplicationID: "app", Status: "SUCCEEDED", FinishedAt: &successAt},
	)
	value, err = s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	runtimeKept := false
	for _, item := range value.([]map[string]any) {
		if item["id"] == "git-2" {
			t.Fatalf("later refresh success did not clear attention: %v", item)
		}
		runtimeKept = runtimeKept || item["id"] == "runtime-1"
	}
	if !runtimeKept {
		t.Fatal("a runtime refresh failure disappeared")
	}
}
