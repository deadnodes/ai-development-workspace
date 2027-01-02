package persistence

import (
	"context"
	"encoding/json"
	"path/filepath"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"strings"
	"testing"
	"time"
)

type uiTestStore interface {
	Update(context.Context, func(*domain.State) error) error
	ReadUIState(context.Context, domain.UIStateRequest) (domain.UIState, error)
	ReadFeatureBranchState(context.Context, domain.FeatureBranchStateRequest) (domain.FeatureBranchState, error)
}

func uiTestStores(t *testing.T, check func(*testing.T, uiTestStore)) {
	t.Helper()
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			if backend == "postgres" {
				check(t, retrievalPostgres(t))
				return
			}
			store, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "ui.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(store.Close)
			check(t, store)
		})
	}
}

func TestFeatureBranchStateLatestScopedAndSmall(t *testing.T) {
	uiTestStores(t, func(t *testing.T, store uiTestStore) {
		ctx := context.Background()
		observed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		observation := func(id, product, integration, branch, head string, ahead, behind int, truncated bool) domain.GitObservation {
			return domain.GitObservation{Meta: domain.Meta{ID: id, ProductID: product}, IntegrationID: integration,
				RepositoryID: "repo", Branch: branch, HeadCommit: head, MainCommit: "main", Ahead: ahead, Behind: behind,
				BehindTruncated: truncated, Status: "ahead", ObservedAt: observed,
				Commits: []delivery.CommitInfo{{SHA: head, Message: "commit-list-must-stay-in-db"}}}
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}, {Meta: domain.Meta{ID: "q"}, Name: "Q"}}
			st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "F", Status: "planned"}, {Meta: domain.Meta{ID: "g", ProductID: "p"}, Title: "G", Status: "planned"}}
			st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "i", ProductID: "p", FeatureID: "f"}, Title: "I", Status: "planned"}, {Meta: domain.Meta{ID: "j", ProductID: "p", FeatureID: "g"}, Title: "J", Status: "planned"}}
			st.GitObservations = []domain.GitObservation{
				observation("old", "p", "i", "work", "old-head", 1, 0, false),
				observation("other-branch", "p", "i", "other", "other-head", 2, 0, false),
				observation("other-feature", "p", "j", "work", "foreign-head", 3, 0, false),
				observation("other-product", "q", "i", "work", "wrong-product-head", 4, 0, false),
				observation("z-tie", "p", "i", "work", "tie-head", 4, 0, false),
				observation("new", "p", "i", "work", "new-head", 5, 2, true),
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		out, err := store.ReadFeatureBranchState(ctx, domain.FeatureBranchStateRequest{FeatureID: "f"})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Items) != 2 || out.Items[0].Branch != "other" || out.Items[1].Branch != "work" || out.Items[1].HeadCommit != "new-head" || out.Items[1].Behind != 2 || !out.Items[1].BehindTruncated {
			t.Fatalf("latest branches: %+v", out.Items)
		}
		body, err := json.Marshal(out)
		if err != nil || strings.Contains(string(body), "commits") || strings.Contains(string(body), "commit-list-must-stay-in-db") {
			t.Fatalf("commits leaked in %s: %v", body, err)
		}
		if out.Items[1].ObservedAt != observed {
			t.Fatalf("observation time: %+v", out.Items[1])
		}
		// Equal-position observations choose the larger ID.
		if s, ok := store.(*Store); ok {
			_, err = s.pool.Exec(ctx, `UPDATE records SET position=(SELECT position FROM records WHERE id='new') WHERE id='z-tie'`)
		} else {
			_, err = store.(*SQLiteStore).db.ExecContext(ctx, `UPDATE records SET position=(SELECT position FROM records WHERE id='new') WHERE id='z-tie'`)
		}
		if err != nil {
			t.Fatal(err)
		}
		tied, err := store.ReadFeatureBranchState(ctx, domain.FeatureBranchStateRequest{FeatureID: "f"})
		if err != nil || len(tied.Items) != 2 || tied.Items[1].HeadCommit != "tie-head" {
			t.Fatalf("equal-position branch: %+v, %v", tied.Items, err)
		}
		empty, err := store.ReadFeatureBranchState(ctx, domain.FeatureBranchStateRequest{FeatureID: "g"})
		if err != nil || len(empty.Items) != 1 || empty.Items[0].HeadCommit != "foreign-head" {
			t.Fatalf("other Feature branches: %+v, %v", empty, err)
		}
	})
}
