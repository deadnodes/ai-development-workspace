package persistence

import (
	"context"
	"path/filepath"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

func TestReferenceClosureCyclesAndJournalIdentities(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var s interface {
				Update(context.Context, func(*domain.State) error) error
				ReadReferences(context.Context, []string) (domain.State, error)
			}
			if backend == "postgres" {
				s = retrievalPostgres(t)
			} else {
				local, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "rcp.sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				defer local.Close()
				s = local
			}
			ctx := context.Background()
			if err := s.Update(ctx, func(st *domain.State) error {
				st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
				st.Operations = []domain.ExternalOperation{{Meta: domain.Meta{ID: "root", ProductID: "p"}, ParentID: "parent", Status: "SUCCEEDED"}, {Meta: domain.Meta{ID: "parent", ProductID: "p"}, ParentID: "root", EnvironmentID: "env", Status: "SUCCEEDED"}, {Meta: domain.Meta{ID: "audit-ref", ProductID: "p"}, ParentID: "foreign-event", Status: "SUCCEEDED"}}
				st.Environments = []domain.Environment{{Meta: domain.Meta{ID: "env", ProductID: "p"}, Name: "Production metadata"}}
				st.EnvironmentBindings = []domain.EnvironmentBinding{{Meta: domain.Meta{ID: "binding", ProductID: "p"}, EnvironmentID: "env", Purpose: "PROD"}}
				st.Events = []domain.Event{{ID: "foreign-event", ProductID: "other", Action: "record_progress"}, {ID: "unrelated", ProductID: "other", Action: "record_progress"}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			refs, err := s.ReadReferences(ctx, []string{"root", "audit-ref"})
			if err != nil {
				t.Fatal(err)
			}
			if len(refs.Operations) != 3 || len(refs.Environments) != 1 || len(refs.EnvironmentBindings) != 1 || len(refs.Events) != 1 || refs.Events[0].ID != "foreign-event" || len(refs.Products) != 0 {
				t.Fatalf("incorrect reference closure: %+v", refs)
			}
		})
	}
}

func TestReferenceReadsHideGlobalRepositoryHistoryFromProductReaders(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var s interface {
				Update(context.Context, func(*domain.State) error) error
				ReadReferences(context.Context, []string) (domain.State, error)
			}
			if backend == "postgres" {
				s = retrievalPostgres(t)
			} else {
				local, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "rcp.sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				defer local.Close()
				s = local
			}
			if err := s.Update(context.Background(), func(st *domain.State) error {
				st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "Product"}}
				st.MergeRequestObservations = []domain.MergeRequestObservation{{Meta: domain.Meta{ID: "mr-global"}, RegisteredRepositoryID: "rr", IID: 7}}
				st.BaseCommits = []domain.BaseCommit{{Meta: domain.Meta{ID: "commit-global"}, RegisteredRepositoryID: "rr", Branch: "main", CommitInfo: delivery.CommitInfo{SHA: "abc"}}}
				st.RepositoryHistorySyncs = []domain.RepositoryHistorySync{{Meta: domain.Meta{ID: "sync-global"}, RegisteredRepositoryID: "rr", Kind: "merge_requests"}}
				st.HistoryLinks = []domain.HistoryLink{{Meta: domain.Meta{ID: "link-global"}, RegisteredRepositoryID: "rr", MergeRequest: 7}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ids := []string{"mr-global", "commit-global", "sync-global", "link-global"}
			reader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}})
			if _, err := s.ReadReferences(reader, ids); err == nil {
				t.Fatal("Product reader could read global repository history by ID")
			}
			admin := auth.WithPrincipal(context.Background(), auth.Principal{ID: "admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin", "read"}})
			state, err := s.ReadReferences(admin, ids)
			if err != nil || len(state.MergeRequestObservations) != 1 || len(state.BaseCommits) != 1 || len(state.RepositoryHistorySyncs) != 1 || len(state.HistoryLinks) != 1 {
				t.Fatalf("instance admin could not read raw global history: %+v %v", state, err)
			}
		})
	}
}
