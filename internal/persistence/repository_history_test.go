package persistence_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"releasecontrol/internal/application"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
)

func isolatedPostgres(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured; PostgreSQL history persistence skipped")
	}
	ctx := context.Background()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := pgx.Identifier{fmt.Sprintf("history_test_%d", time.Now().UnixNano())}
	if _, err = pool.Exec(ctx, "CREATE SCHEMA "+schema.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer pool.Close()
		if _, err := pool.Exec(ctx, "DROP SCHEMA "+schema.Sanitize()+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	q := u.Query()
	q.Set("search_path", schema[0])
	u.RawQuery = q.Encode()
	return u.String()
}

type historyStore interface {
	application.Store
	UpdateScoped(context.Context, domain.StateMutationScope, func(*domain.State) error) error
	Close()
}

func TestRepositoryHistoryPersistsAndMovesWithBackup(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, kind := range []string{"sqlite", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			var open func() historyStore
			if kind == "sqlite" {
				path := filepath.Join(t.TempDir(), "history.sqlite")
				open = func() historyStore {
					store, err := persistence.OpenSQLite(ctx, path)
					if err != nil {
						t.Fatal(err)
					}
					return store
				}
			} else {
				dsn := isolatedPostgres(t)
				open = func() historyStore {
					store, err := persistence.Open(ctx, dsn)
					if err != nil {
						t.Fatal(err)
					}
					return store
				}
			}
			store := open()
			svc := application.New(store)
			for _, id := range []string{"p", "other"} {
				if _, err := svc.Execute(ctx, domain.Command{Action: "create_product", ID: id, Actor: "agent", Data: map[string]any{"name": id}}); err != nil {
					t.Fatal(err)
				}
			}
			scope := domain.StateMutationScope{MutableCollections: []string{"merge_request_observations", "repository_history_syncs", "history_links"}, AppendCollections: []string{"base_commits"}}
			if err := store.UpdateScoped(ctx, scope, func(st *domain.State) error {
				for _, product := range []string{"p", "other"} {
					st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "mr-" + product, ProductID: product}, IID: 7, State: "open", Commits: []delivery.CommitInfo{{SHA: "c", Message: "m"}}, FeatureRefs: []string{"f"}})
					st.HistoryLinks = append(st.HistoryLinks, domain.HistoryLink{Meta: domain.Meta{ID: "link-" + product, ProductID: product}, RepositoryID: "r", MergeRequest: 7})
					st.BaseCommits = append(st.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "commit-" + product, ProductID: product}, Branch: "main", CommitInfo: delivery.CommitInfo{SHA: "s", CommittedAt: at}})
					st.RepositoryHistorySyncs = append(st.RepositoryHistorySyncs, domain.RepositoryHistorySync{Meta: domain.Meta{ID: "sync-" + product, ProductID: product}, Kind: "merge_requests", Cursor: at})
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateScoped(ctx, scope, func(st *domain.State) error {
				for i := range st.MergeRequestObservations {
					st.MergeRequestObservations[i].State = "merged"
					st.RepositoryHistorySyncs[i].Cursor = at.Add(time.Hour)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			store.Close()
			store = open()
			defer func() { store.Close() }()
			check := func(name string, st domain.State, want int) {
				t.Helper()
				if len(st.MergeRequestObservations) != want || len(st.RepositoryHistorySyncs) != want || len(st.BaseCommits) != want || len(st.HistoryLinks) != want || st.HistoryLinks[0].MergeRequest != 7 {
					t.Fatalf("%s: merge requests=%d syncs=%d commits=%d", name, len(st.MergeRequestObservations), len(st.RepositoryHistorySyncs), len(st.BaseCommits))
				}
				if commit := st.BaseCommits[0]; commit.SHA != "s" || !commit.CommittedAt.Equal(at) {
					t.Fatalf("%s: %+v", name, commit)
				}
				if row := st.MergeRequestObservations[0]; row.State != "merged" || len(row.Commits) != 1 || len(row.FeatureRefs) != 1 || !st.RepositoryHistorySyncs[0].Cursor.Equal(at.Add(time.Hour)) {
					t.Fatalf("%s: %+v %+v", name, row, st.RepositoryHistorySyncs[0])
				}
			}
			st, err := store.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			check("reopen", st, 2)
			svc = application.New(store)
			backup, err := svc.CreateBackup(ctx, "agent")
			if err != nil {
				t.Fatal(err)
			}
			target, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "target.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			if _, err := application.New(target).RestoreBackup(ctx, "agent", backup.ArchiveBase64, backup.SHA256); err != nil {
				t.Fatal(err)
			}
			if st, err = target.Read(ctx); err != nil {
				t.Fatal(err)
			}
			check("restore", st, 2)
			if _, err := svc.Execute(ctx, domain.Command{Action: "delete_product", ProductID: "other", Actor: "agent", Data: map[string]any{"name": "other"}}); err != nil {
				t.Fatal(err)
			}
			if st, err = store.Read(ctx); err != nil {
				t.Fatal(err)
			}
			check("delete product", st, 1)
		})
	}
}
