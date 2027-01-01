package application

import (
	"context"
	"encoding/json"
	"path/filepath"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"testing"
	"time"
)

func TestEqualTimeGitSnapshotsChooseRecordingOrder(t *testing.T) {
	for _, providerKind := range []string{"github", "gitlab"} {
		t.Run(providerKind, func(t *testing.T) {
			s, m, _ := externalFixture(t)
			connection(&m.state, "conn").Config.ProviderKind = providerKind
			feature(&m.state, "f").Repositories = []string{"source"}
			integration(&m.state, "i").PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://example.test/merge/17", Status: "open"}}
			registeredID := ""
			for _, repo := range m.state.Repositories {
				if repo.ID == "source" {
					registeredID = repo.RegisteredRepositoryID
				}
			}
			at := time.Now().UTC().Truncate(time.Second)
			mr := domain.MergeRequestObservation{Meta: domain.Meta{ID: "z-old", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: registeredID, ConnectionRef: "conn", IID: 17, State: "closed", HeadSHA: "head", ObservedAt: at, LastSeenAt: at}
			newMR := mr
			newMR.ID, newMR.State = "a-new", "open"
			status := domain.CommitStatusObservation{Meta: domain.Meta{ID: "z-status", ProductID: "p", FeatureID: "f"}, IntegrationID: "i", RepositoryID: "source", RegisteredRepositoryID: registeredID, ConnectionRef: "conn", CommitStatusSummary: delivery.CommitStatusSummary{SHA: "head", State: "failed"}, ObservedAt: at, LastSeenAt: at}
			newStatus := status
			newStatus.ID, newStatus.State = "a-status", "passed"
			m.state.MergeRequestObservations = append(m.state.MergeRequestObservations, mr, newMR)
			m.state.CommitStatusObservations = append(m.state.CommitStatusObservations, status, newStatus)
			checkGraph := func(t *testing.T, st domain.State, wantMR, wantStatus bool) {
				t.Helper()
				g, err := featureGraph(st, "f")
				if err != nil {
					t.Fatal(err)
				}
				pr := g.Repositories[0].PullRequests[0]
				if wantMR && pr.Status != "OPEN" || wantStatus && pr.PipelineState != "passed" {
					t.Fatalf("graph chose old equal-time snapshot: %+v", pr)
				}
			}
			query := func(t *testing.T, service *Service, wantMR, wantStatus bool) {
				t.Helper()
				result, err := service.Query(context.Background(), "get_integration_git", "i")
				if err != nil {
					t.Fatal(err)
				}
				git := result.(map[string]any)
				mrs := git["merge_requests"].([]domain.MergeRequestObservation)
				statuses := git["commit_statuses"].([]GitCommitStatusProjection)
				if wantMR && (len(mrs) != 1 || mrs[0].ID != "a-new") || wantStatus && (len(statuses) != 1 || statuses[0].State != "passed") {
					t.Fatalf("query chose old equal-time snapshot: %+v %+v", mrs, statuses)
				}
			}
			t.Run("graph_merge_request", func(t *testing.T) { checkGraph(t, m.state, true, false) })
			t.Run("graph_commit_status", func(t *testing.T) { checkGraph(t, m.state, false, true) })
			t.Run("query_merge_request", func(t *testing.T) { query(t, s, true, false) })
			t.Run("query_commit_status", func(t *testing.T) { query(t, s, false, true) })
			path := filepath.Join(t.TempDir(), "observations.db")
			store, err := persistence.OpenSQLite(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Update(context.Background(), func(st *domain.State) error { *st = m.state; return nil }); err != nil {
				t.Fatal(err)
			}
			store.Close()
			store, err = persistence.OpenSQLite(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			reloaded, err := store.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if reloaded.MergeRequestObservations[0].ID != "z-old" || reloaded.MergeRequestObservations[1].ID != "a-new" {
				t.Fatalf("SQLite changed recording order: %+v", reloaded.MergeRequestObservations)
			}
			t.Run("sqlite_reload_merge_request", func(t *testing.T) { checkGraph(t, reloaded, true, false) })
			t.Run("sqlite_reload_query", func(t *testing.T) { query(t, New(store), true, true) })
		})
	}
}

func TestEqualTimeRecordedPullRequestChoosesLastMemory(t *testing.T) {
	_, m, _ := externalFixture(t)
	feature(&m.state, "f").Repositories = []string{"source"}
	integration(&m.state, "i").PullRequests = []domain.PullRequest{{ID: "17", RepositoryID: "source", URL: "https://example.test/merge/17", Status: "open"}}
	for _, row := range []struct{ id, title string }{{"z-old", "old"}, {"a-new", "new"}} {
		body, _ := json.Marshal([]GraphPullRequest{{URL: "https://example.test/merge/17", SourceBranch: "topic", TargetBranch: "main", Title: row.title, ObservedAt: "2027-01-01T00:00:00Z"}})
		m.state.Memories = append(m.state.Memories, domain.Memory{Meta: domain.Meta{ID: row.id, ProductID: "p", FeatureID: "f"}, IntegrationID: "i", Body: string(body)})
	}
	g, err := featureGraph(m.state, "f")
	if err != nil || g.Repositories[0].PullRequests[0].Title != "new" {
		t.Fatalf("old memory won: %+v %v", g, err)
	}
}

func TestEqualSecondBranchChoosesLastObservation(t *testing.T) {
	_, m, _ := externalFixture(t)
	feature(&m.state, "f").Repositories = []string{"source"}
	at := time.Now().UTC().Truncate(time.Second)
	for _, row := range []struct{ id, head string }{{"z-old", "old"}, {"a-new", "new"}} {
		m.state.GitObservations = append(m.state.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: row.id, ProductID: "p"}, IntegrationID: "i", RepositoryID: "source", Branch: "topic", HeadCommit: row.head, ObservedAt: at})
	}
	g, err := featureGraph(m.state, "f")
	if err != nil {
		t.Fatal(err)
	}
	for _, branch := range g.Repositories[0].Branches {
		if branch.Name == "topic" {
			if branch.HeadCommit != "new" {
				t.Fatalf("old branch observation won: %+v", branch)
			}
			return
		}
	}
	t.Fatal("missing branch")
}

func TestEqualTimeUnlinkedCommitChoosesLastObservation(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}}}
	st.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo", ProductID: "p"}}}
	at := time.Now().UTC().Truncate(time.Second)
	for _, row := range []struct{ id, message string }{{"z-old", "old"}, {"a-new", "new"}} {
		st.GitObservations = append(st.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: row.id, ProductID: "p"}, RepositoryID: "repo", Branch: "topic", ObservedAt: at, Commits: []delivery.CommitInfo{{SHA: "sha", Message: row.message}}})
	}
	items := unlinkedGitCommits(st, "p", usualProducts(&st))
	if len(items) != 1 || items[0]["message"] != "new" {
		t.Fatalf("old unlinked observation won: %+v", items)
	}
}

func TestBranchKeepsNewestWithinOneSecond(t *testing.T) {
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	// Recorded out of order inside one second: the later time still wins.
	m, f := branchOrderState(t, at.Add(900*time.Millisecond), at.Add(100*time.Millisecond))
	g, err := featureGraph(m, f)
	if err != nil {
		t.Fatal(err)
	}
	for _, branch := range g.Repositories[0].Branches {
		if branch.Name == "topic" {
			if branch.HeadCommit != "first" {
				t.Fatalf("older observation won: %+v", branch)
			}
			return
		}
	}
	t.Fatal("missing branch")
}

func branchOrderState(t *testing.T, first, second time.Time) (domain.State, string) {
	t.Helper()
	_, m, _ := externalFixture(t)
	feature(&m.state, "f").Repositories = []string{"source"}
	for _, row := range []struct {
		id string
		at time.Time
	}{{"first", first}, {"second", second}} {
		m.state.GitObservations = append(m.state.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: row.id, ProductID: "p"}, IntegrationID: "i", RepositoryID: "source", Branch: "topic", HeadCommit: row.id, ObservedAt: row.at})
	}
	return m.state, "f"
}
