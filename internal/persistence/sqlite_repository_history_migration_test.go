package persistence

import (
	"context"
	"path/filepath"
	"testing"
)

func TestRepositoryHistoryRegistryMigrationSQLite(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	store, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, kind, product, document string }{
		{"repo-a", "repositories", "p1", `{"id":"repo-a","product_id":"p1","registered_repository_id":"rr"}`},
		{"repo-b", "repositories", "p2", `{"id":"repo-b","product_id":"p2","registered_repository_id":"rr"}`},
		{"mr-old", "merge_request_observations", "p1", `{"id":"mr-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","integration_id":"","iid":7,"title":"old","provider_updated_at":"2026-01-01T01:00:00+02:00","updated_at":"2026-01-01T01:00:00+02:00"}`},
		{"mr-new", "merge_request_observations", "p2", `{"id":"mr-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","integration_id":"","iid":7,"title":"new","provider_updated_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}`},
		{"base-old", "base_commits", "p1", `{"id":"base-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","branch":"main","sha":"abc","updated_at":"2026-01-01T01:00:00+02:00"}`},
		{"base-new", "base_commits", "p2", `{"id":"base-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","branch":"main","sha":"abc","updated_at":"2026-01-01T00:00:00Z"}`},
		{"mr-sync-old", "repository_history_syncs", "p1", `{"id":"mr-sync-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"merge_requests","since":"2026-01-01T01:00:00+02:00","cursor":"2026-01-02T00:00:00Z","backfill_done":true,"last_error":"old"}`},
		{"mr-sync-new", "repository_history_syncs", "p2", `{"id":"mr-sync-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","kind":"merge_requests","since":"2026-01-01T00:00:00Z","cursor":"2026-02-02T00:00:00Z","backfill_done":true}`},
		{"base-sync-old", "repository_history_syncs", "p1", `{"id":"base-sync-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"base_commits","branch":"main"}`},
		{"base-sync-new", "repository_history_syncs", "p2", `{"id":"base-sync-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","kind":"base_commits","branch":"main","last_success_at":"2026-02-01T00:00:00Z"}`},
		{"link-none", "history_links", "p1", `{"id":"link-none","product_id":"p1","repository_id":"repo-a","merge_request":7}`},
		{"link-feature", "history_links", "p2", `{"id":"link-feature","product_id":"p2","feature_id":"f","repository_id":"repo-b","merge_request":7,"updated_at":"2026-02-01T00:00:00Z"}`},
	} {
		if _, err := store.db.ExecContext(ctx, "INSERT INTO records(id,kind,product_id,document) VALUES(?,?,?,?)", row.id, row.kind, row.product, row.document); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.ExecContext(ctx, "PRAGMA user_version=6"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var productID string
	if err := store.db.QueryRowContext(ctx, "SELECT product_id FROM records WHERE id='mr-new'").Scan(&productID); err != nil || productID != "" {
		t.Fatalf("global merge request product_id = %q, err=%v", productID, err)
	}
	state, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.MergeRequestObservations) != 1 || state.MergeRequestObservations[0].ID != "mr-new" || state.MergeRequestObservations[0].ProductID != "" || state.MergeRequestObservations[0].RepositoryID != "" {
		t.Fatalf("merge requests: %+v", state.MergeRequestObservations)
	}
	if len(state.BaseCommits) != 1 || state.BaseCommits[0].ID != "base-new" || state.BaseCommits[0].ProductID != "" || state.BaseCommits[0].RepositoryID != "" {
		t.Fatalf("base commits: %+v", state.BaseCommits)
	}
	if len(state.RepositoryHistorySyncs) != 2 {
		t.Fatalf("syncs: %+v", state.RepositoryHistorySyncs)
	}
	for _, sync := range state.RepositoryHistorySyncs {
		if sync.ProductID != "" || sync.RepositoryID != "" {
			t.Fatalf("sync scope: %+v", sync)
		}
		if sync.Kind == "merge_requests" && (sync.BackfillDone || !sync.Cursor.Equal(sync.Since) || sync.LastError != "") {
			t.Fatalf("merge sync: %+v", sync)
		}
	}
	if len(state.HistoryLinks) != 1 || state.HistoryLinks[0].ID != "link-feature" || state.HistoryLinks[0].RegisteredRepositoryID != "rr" || state.HistoryLinks[0].RepositoryID != "" {
		t.Fatalf("links: %+v", state.HistoryLinks)
	}
}

func TestRepositoryHistoryRegistryMigrationPostgres(t *testing.T) {
	store := retrievalPostgres(t)
	ctx := context.Background()
	for _, row := range []struct{ id, kind, product, document string }{
		{"repo-a", "repositories", "p1", `{"id":"repo-a","product_id":"p1","registered_repository_id":"rr"}`},
		{"repo-b", "repositories", "p2", `{"id":"repo-b","product_id":"p2","registered_repository_id":"rr"}`},
		{"mr-old", "merge_request_observations", "p1", `{"id":"mr-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","integration_id":"","iid":7,"title":"old","provider_updated_at":"2026-01-01T01:00:00+02:00","updated_at":"2026-01-01T01:00:00+02:00"}`},
		{"mr-new", "merge_request_observations", "p2", `{"id":"mr-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","integration_id":"","iid":7,"title":"new","provider_updated_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}`},
		{"base-old", "base_commits", "p1", `{"id":"base-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","branch":"main","sha":"abc","updated_at":"2026-01-01T01:00:00+02:00"}`},
		{"base-new", "base_commits", "p2", `{"id":"base-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","branch":"main","sha":"abc","updated_at":"2026-01-01T00:00:00Z"}`},
		{"mr-sync-old", "repository_history_syncs", "p1", `{"id":"mr-sync-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"merge_requests","since":"2026-01-01T01:00:00+02:00","cursor":"2026-01-02T00:00:00Z","backfill_done":true,"last_error":"old"}`},
		{"mr-sync-new", "repository_history_syncs", "p2", `{"id":"mr-sync-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","kind":"merge_requests","since":"2026-01-01T00:00:00Z","cursor":"2026-02-02T00:00:00Z","backfill_done":true}`},
		{"base-sync-old", "repository_history_syncs", "p1", `{"id":"base-sync-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"base_commits","branch":"main"}`},
		{"base-sync-new", "repository_history_syncs", "p2", `{"id":"base-sync-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","kind":"base_commits","branch":"main","last_success_at":"2026-02-01T00:00:00Z"}`},
		{"link-none", "history_links", "p1", `{"id":"link-none","product_id":"p1","repository_id":"repo-a","merge_request":7}`},
		{"link-feature", "history_links", "p2", `{"id":"link-feature","product_id":"p2","feature_id":"f","repository_id":"repo-b","merge_request":7,"updated_at":"2026-02-01T00:00:00Z"}`},
	} {
		if _, err := store.pool.Exec(ctx, "INSERT INTO records(id,kind,product_id,document) VALUES($1,$2,$3,$4::jsonb)", row.id, row.kind, row.product, row.document); err != nil {
			t.Fatal(err)
		}
	}
	sql, err := migrations.ReadFile("migrations/014_repository_history_registry.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	var productID string
	if err := store.pool.QueryRow(ctx, "SELECT product_id FROM records WHERE id='mr-new'").Scan(&productID); err != nil || productID != "" {
		t.Fatalf("global merge request product_id = %q, err=%v", productID, err)
	}
	state, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.MergeRequestObservations) != 1 || state.MergeRequestObservations[0].ID != "mr-new" || state.MergeRequestObservations[0].ProductID != "" || state.MergeRequestObservations[0].RepositoryID != "" {
		t.Fatalf("merge requests: %+v", state.MergeRequestObservations)
	}
	if len(state.BaseCommits) != 1 || state.BaseCommits[0].ID != "base-new" || state.BaseCommits[0].ProductID != "" || state.BaseCommits[0].RepositoryID != "" {
		t.Fatalf("base commits: %+v", state.BaseCommits)
	}
	if len(state.RepositoryHistorySyncs) != 2 {
		t.Fatalf("syncs: %+v", state.RepositoryHistorySyncs)
	}
	for _, sync := range state.RepositoryHistorySyncs {
		if sync.ProductID != "" || sync.RepositoryID != "" {
			t.Fatalf("sync scope: %+v", sync)
		}
		if sync.Kind == "merge_requests" && (sync.BackfillDone || !sync.Cursor.Equal(sync.Since) || sync.LastError != "") {
			t.Fatalf("merge sync: %+v", sync)
		}
	}
	if len(state.HistoryLinks) != 1 || state.HistoryLinks[0].ID != "link-feature" || state.HistoryLinks[0].RegisteredRepositoryID != "rr" {
		t.Fatalf("links: %+v", state.HistoryLinks)
	}
}
