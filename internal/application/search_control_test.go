package application

import (
	"context"
	"path/filepath"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"testing"
)

func TestSearchContextControlCharactersSQLite(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	err = store.Update(ctx, func(st *domain.State) error {
		st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
		st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "a b", Status: "planned"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := New(store).SearchContext(ctx, domain.ContextSearchRequest{ProductID: "p", Query: "a\x00b"})
	if err != nil || len(got.Items) != 1 || got.Items[0].ID != "f" {
		t.Fatalf("control query: %+v %v", got, err)
	}
}
