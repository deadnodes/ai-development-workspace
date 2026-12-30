package persistence

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"releasecontrol/internal/domain"
)

func assertHistoryScopeJSONKeys(t *testing.T, migrated, normal []byte) {
	t.Helper()
	var migratedKeys, normalKeys map[string]json.RawMessage
	if err := json.Unmarshal(migrated, &migratedKeys); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(normal, &normalKeys); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"product_id", "repository_id", "integration_id"} {
		_, migratedHas := migratedKeys[key]
		_, normalHas := normalKeys[key]
		if migratedHas != normalHas || migratedHas && string(migratedKeys[key]) != string(normalKeys[key]) {
			t.Errorf("JSON key %s: migrated=%s normal=%s", key, migratedKeys[key], normalKeys[key])
		}
	}
}

func normalHistoryDocuments(t *testing.T, store *SQLiteStore, ctx context.Context) map[string][]byte {
	t.Helper()
	if err := store.Update(ctx, func(st *domain.State) error {
		for i := range st.Repositories {
			st.Repositories[i].Role = "APPLICATION"
		}
		st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "normal-mr", Actor: "test"}, RegisteredRepositoryID: "rr"})
		st.BaseCommits = append(st.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "normal-base", Actor: "test"}, RegisteredRepositoryID: "rr"})
		st.RepositoryHistorySyncs = append(st.RepositoryHistorySyncs, domain.RepositoryHistorySync{Meta: domain.Meta{ID: "normal-sync", Actor: "test"}, RegisteredRepositoryID: "rr"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	docs := map[string][]byte{}
	for _, id := range []string{"normal-mr", "normal-base", "normal-sync"} {
		var raw []byte
		if err := store.db.QueryRowContext(ctx, "SELECT document FROM records WHERE id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		docs[id] = raw
	}
	return docs
}

func TestRepositoryHistoryRegistryMigrationSQLite(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	store, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, kind, product, document string }{
		{"repo-a", "repositories", "p1", `{"id":"repo-a","product_id":"p1","registered_repository_id":"rr","role":"APPLICATION"}`},
		{"repo-b", "repositories", "p2", `{"id":"repo-b","product_id":"p2","registered_repository_id":"rr","role":"APPLICATION"}`},
		{"mr-old", "merge_request_observations", "p1", `{"id":"mr-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","integration_id":"","iid":7,"title":"old","provider_updated_at":"2026-01-01T01:00:00+02:00","updated_at":"2026-01-01T01:00:00+02:00"}`},
		{"mr-new", "merge_request_observations", "p2", `{"id":"mr-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","integration_id":"","iid":7,"title":"new","provider_updated_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}`},
		{"base-old", "base_commits", "p1", `{"id":"base-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","branch":"main","sha":"abc","updated_at":"2026-01-01T01:00:00+02:00"}`},
		{"base-new", "base_commits", "p2", `{"id":"base-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","branch":"main","sha":"abc","updated_at":"2026-01-01T00:00:00Z"}`},
		{"mr-sync-old", "repository_history_syncs", "p1", `{"id":"mr-sync-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"merge_requests","since":"2026-01-01T01:00:00+02:00","cursor":"2026-01-02T00:00:00Z","backfill_done":true,"last_error":"old"}`},
		{"mr-sync-new", "repository_history_syncs", "p2", `{"id":"mr-sync-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","kind":"merge_requests","since":"2026-01-01T00:00:00Z","cursor":"2026-02-02T00:00:00Z","backfill_done":true}`},
		{"base-sync-old", "repository_history_syncs", "p1", `{"id":"base-sync-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"base_commits","branch":"main","since":"2026-01-01T00:00:00Z","cursor":"2026-01-03T00:00:00Z","backfill_done":true,"head_sha":"old-head","last_error":"old error","last_error_at":"2026-01-04T00:00:00Z","last_success_at":"2026-01-15T00:00:00Z"}`},
		{"base-sync-new", "repository_history_syncs", "p2", `{"id":"base-sync-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","kind":"base_commits","branch":"main","since":"2026-02-01T00:00:00Z","cursor":"2026-03-01T00:00:00Z","backfill_done":true,"head_sha":"new-head","target_sha":"target","page":3,"last_error":"new error","last_error_at":"2026-03-02T00:00:00Z","last_success_at":"2026-02-01T00:00:00Z"}`},
		{"base-sync-single", "repository_history_syncs", "p1", `{"id":"base-sync-single","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"base_commits","branch":"trunk","since":"2026-01-02T00:00:00Z","cursor":"2026-01-05T00:00:00Z","backfill_done":true,"head_sha":"single-head","target_sha":"single-target","page":4,"last_success_at":"2026-02-02T00:00:00Z"}`},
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
	if len(state.RepositoryHistorySyncs) != 3 {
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
	mainSync, singleSync := domain.RepositoryHistorySync{}, domain.RepositoryHistorySync{}
	for _, sync := range state.RepositoryHistorySyncs {
		if sync.Kind == "base_commits" && sync.Branch == "main" {
			mainSync = sync
		}
		if sync.Kind == "base_commits" && sync.Branch == "trunk" {
			singleSync = sync
		}
	}
	earliest, _ := time.Parse(time.RFC3339, "2026-01-01T00:00:00Z")
	if mainSync.ID != "base-sync-new" || !mainSync.Since.Equal(earliest) || !mainSync.Cursor.Equal(earliest) || mainSync.BackfillDone || mainSync.HeadSHA != "" || mainSync.TargetSHA != "" || mainSync.Page != 0 || mainSync.LastError != "" || !mainSync.LastErrorAt.IsZero() {
		t.Fatalf("multirow base sync was not restarted at earliest since: %+v", mainSync)
	}
	singleSince, _ := time.Parse(time.RFC3339, "2026-01-02T00:00:00Z")
	singleCursor, _ := time.Parse(time.RFC3339, "2026-01-05T00:00:00Z")
	if singleSync.ID != "base-sync-single" || !singleSync.Since.Equal(singleSince) || !singleSync.Cursor.Equal(singleCursor) || !singleSync.BackfillDone || singleSync.HeadSHA != "single-head" || singleSync.TargetSHA != "single-target" || singleSync.Page != 4 {
		t.Fatalf("single-row base sync state changed: %+v", singleSync)
	}
	if len(state.HistoryLinks) != 1 || state.HistoryLinks[0].ID != "link-feature" || state.HistoryLinks[0].RegisteredRepositoryID != "rr" || state.HistoryLinks[0].RepositoryID != "" {
		t.Fatalf("links: %+v", state.HistoryLinks)
	}
	normal := normalHistoryDocuments(t, store, ctx)
	for _, row := range []struct{ id, normalID string }{{"mr-new", "normal-mr"}, {"base-new", "normal-base"}, {"base-sync-new", "normal-sync"}} {
		var raw []byte
		if err := store.db.QueryRowContext(ctx, "SELECT document FROM records WHERE id=?", row.id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		assertHistoryScopeJSONKeys(t, raw, normal[row.normalID])
	}
}

func TestRepositoryHistoryRegistryMigrationPostgres(t *testing.T) {
	store := retrievalPostgres(t)
	ctx := context.Background()
	for _, row := range []struct{ id, kind, product, document string }{
		{"repo-a", "repositories", "p1", `{"id":"repo-a","product_id":"p1","registered_repository_id":"rr","role":"APPLICATION"}`},
		{"repo-b", "repositories", "p2", `{"id":"repo-b","product_id":"p2","registered_repository_id":"rr","role":"APPLICATION"}`},
		{"mr-old", "merge_request_observations", "p1", `{"id":"mr-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","integration_id":"","iid":7,"title":"old","provider_updated_at":"2026-01-01T01:00:00+02:00","updated_at":"2026-01-01T01:00:00+02:00"}`},
		{"mr-new", "merge_request_observations", "p2", `{"id":"mr-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","integration_id":"","iid":7,"title":"new","provider_updated_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}`},
		{"base-old", "base_commits", "p1", `{"id":"base-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","branch":"main","sha":"abc","updated_at":"2026-01-01T01:00:00+02:00"}`},
		{"base-new", "base_commits", "p2", `{"id":"base-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","branch":"main","sha":"abc","updated_at":"2026-01-01T00:00:00Z"}`},
		{"mr-sync-old", "repository_history_syncs", "p1", `{"id":"mr-sync-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"merge_requests","since":"2026-01-01T01:00:00+02:00","cursor":"2026-01-02T00:00:00Z","backfill_done":true,"last_error":"old"}`},
		{"mr-sync-new", "repository_history_syncs", "p2", `{"id":"mr-sync-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","kind":"merge_requests","since":"2026-01-01T00:00:00Z","cursor":"2026-02-02T00:00:00Z","backfill_done":true}`},
		{"base-sync-old", "repository_history_syncs", "p1", `{"id":"base-sync-old","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"base_commits","branch":"main","since":"2026-01-01T00:00:00Z","cursor":"2026-01-03T00:00:00Z","backfill_done":true,"head_sha":"old-head","last_error":"old error","last_error_at":"2026-01-04T00:00:00Z","last_success_at":"2026-01-15T00:00:00Z"}`},
		{"base-sync-new", "repository_history_syncs", "p2", `{"id":"base-sync-new","product_id":"p2","repository_id":"repo-b","registered_repository_id":"rr","kind":"base_commits","branch":"main","since":"2026-02-01T00:00:00Z","cursor":"2026-03-01T00:00:00Z","backfill_done":true,"head_sha":"new-head","target_sha":"target","page":3,"last_error":"new error","last_error_at":"2026-03-02T00:00:00Z","last_success_at":"2026-02-01T00:00:00Z"}`},
		{"base-sync-single", "repository_history_syncs", "p1", `{"id":"base-sync-single","product_id":"p1","repository_id":"repo-a","registered_repository_id":"rr","kind":"base_commits","branch":"trunk","since":"2026-01-02T00:00:00Z","cursor":"2026-01-05T00:00:00Z","backfill_done":true,"head_sha":"single-head","target_sha":"single-target","page":4,"last_success_at":"2026-02-02T00:00:00Z"}`},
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
	if len(state.RepositoryHistorySyncs) != 3 {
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
	mainSync, singleSync := domain.RepositoryHistorySync{}, domain.RepositoryHistorySync{}
	for _, sync := range state.RepositoryHistorySyncs {
		if sync.Kind == "base_commits" && sync.Branch == "main" {
			mainSync = sync
		}
		if sync.Kind == "base_commits" && sync.Branch == "trunk" {
			singleSync = sync
		}
	}
	earliest, _ := time.Parse(time.RFC3339, "2026-01-01T00:00:00Z")
	if mainSync.ID != "base-sync-new" || !mainSync.Since.Equal(earliest) || !mainSync.Cursor.Equal(earliest) || mainSync.BackfillDone || mainSync.HeadSHA != "" || mainSync.TargetSHA != "" || mainSync.Page != 0 || mainSync.LastError != "" || !mainSync.LastErrorAt.IsZero() {
		t.Fatalf("multirow base sync was not restarted at earliest since: %+v", mainSync)
	}
	singleSince, _ := time.Parse(time.RFC3339, "2026-01-02T00:00:00Z")
	singleCursor, _ := time.Parse(time.RFC3339, "2026-01-05T00:00:00Z")
	if singleSync.ID != "base-sync-single" || !singleSync.Since.Equal(singleSince) || !singleSync.Cursor.Equal(singleCursor) || !singleSync.BackfillDone || singleSync.HeadSHA != "single-head" || singleSync.TargetSHA != "single-target" || singleSync.Page != 4 {
		t.Fatalf("single-row base sync state changed: %+v", singleSync)
	}
	if len(state.HistoryLinks) != 1 || state.HistoryLinks[0].ID != "link-feature" || state.HistoryLinks[0].RegisteredRepositoryID != "rr" {
		t.Fatalf("links: %+v", state.HistoryLinks)
	}
	if err := store.Update(ctx, func(st *domain.State) error {
		for i := range st.Repositories {
			st.Repositories[i].Role = "APPLICATION"
		}
		st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "normal-mr", Actor: "test"}, RegisteredRepositoryID: "rr"})
		st.BaseCommits = append(st.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "normal-base", Actor: "test"}, RegisteredRepositoryID: "rr"})
		st.RepositoryHistorySyncs = append(st.RepositoryHistorySyncs, domain.RepositoryHistorySync{Meta: domain.Meta{ID: "normal-sync", Actor: "test"}, RegisteredRepositoryID: "rr"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	normal := map[string][]byte{}
	for _, id := range []string{"normal-mr", "normal-base", "normal-sync"} {
		var raw []byte
		if err := store.pool.QueryRow(ctx, "SELECT document FROM records WHERE id=$1", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		normal[id] = raw
	}
	for _, row := range []struct{ id, normalID string }{{"mr-new", "normal-mr"}, {"base-new", "normal-base"}, {"base-sync-new", "normal-sync"}} {
		var raw []byte
		if err := store.pool.QueryRow(ctx, "SELECT document FROM records WHERE id=$1", row.id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		assertHistoryScopeJSONKeys(t, raw, normal[row.normalID])
	}
}
