package persistence_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"releasecontrol/internal/application"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
)

func TestMergeRequestSnapshotProviderTimesDoNotShadowMeta(t *testing.T) {
	metaCreated := time.Date(2026, 12, 1, 1, 2, 3, 0, time.UTC)
	providerCreated := metaCreated.Add(-24 * time.Hour)
	in := domain.MergeRequestObservation{Meta: domain.Meta{ID: "mr", ProductID: "p", CreatedAt: metaCreated, UpdatedAt: metaCreated.Add(time.Minute)}, ProviderCreatedAt: providerCreated, ProviderUpdatedAt: providerCreated.Add(time.Hour), ProviderMergedAt: providerCreated.Add(2 * time.Hour)}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out domain.MergeRequestObservation
	if err = json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Meta.CreatedAt.Equal(metaCreated) || !out.Meta.UpdatedAt.Equal(metaCreated.Add(time.Minute)) || !out.ProviderCreatedAt.Equal(providerCreated) || !out.ProviderUpdatedAt.Equal(providerCreated.Add(time.Hour)) || !out.ProviderMergedAt.Equal(providerCreated.Add(2*time.Hour)) {
		t.Fatalf("snapshot timestamps did not round trip independently: %+v json=%s", out, data)
	}
}

func TestSQLiteArgoSyncEventsPersistAndPrunedRowsStayDeletedAfterReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "argo.db")
	store, err := persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Update(ctx, func(st *domain.State) error {
		st.ArgoCDSyncEvents = append(st.ArgoCDSyncEvents, domain.ArgoCDSyncEvent{Meta: domain.Meta{ID: "keep", ProductID: "p"}, EnvironmentID: "e", HistoryID: 4, Revision: "chart-1.2.3"}, domain.ArgoCDSyncEvent{Meta: domain.Meta{ID: "pruned", ProductID: "p"}, EnvironmentID: "e", HistoryID: 3, Revision: "sha"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"argocd_sync_events"}}, func(st *domain.State) error { st.ArgoCDSyncEvents = st.ArgoCDSyncEvents[:1]; return nil }); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.ArgoCDSyncEvents) != 1 || got.ArgoCDSyncEvents[0].ID != "keep" {
		t.Fatalf("pruned record survived reopen: %+v", got.ArgoCDSyncEvents)
	}
}

func TestSQLiteFeatureJiraIssueRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jira-issues.db")
	store, err := persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 31, 10, 11, 12, 0, time.UTC)
	if err = store.Update(ctx, func(st *domain.State) error {
		st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Feature", Goal: "Goal", Status: "active", JiraKeys: []string{"PROJ-1"}, JiraIssues: []domain.JiraIssue{{Key: "PROJ-1", Title: "Issue", Role: "idea", Status: "Open", StatusAt: &at}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Features) != 1 || len(got.Features[0].JiraIssues) != 1 || got.Features[0].JiraIssues[0].StatusAt == nil || !got.Features[0].JiraIssues[0].StatusAt.Equal(at) {
		t.Fatalf("Jira issue did not round trip: %+v", got.Features)
	}
}

func TestSQLiteRestartRollbackAndDomainValidation(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nested", "state.db")
	store, err := persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { store.Close() }()
	svc := application.New(store)
	if _, err = svc.Execute(ctx, domain.Command{Action: "create_product", ID: "p", Actor: "agent", Data: map[string]any{"name": "Local product"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Execute(ctx, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Actor: "agent", Data: map[string]any{"title": "Context", "goal": "Persist"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, func(st *domain.State) error {
		st.Events = append(st.Events, domain.Event{ID: "provenance", Action: "close_deployment", Actor: "agent"})
		seen := time.Now().UTC()
		meta := domain.Meta{ID: "mr-snapshot", ProductID: "p", FeatureID: "f", Actor: "worker"}
		st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: meta, RepositoryID: "repo", RegisteredRepositoryID: "registry", ProviderBaseURL: "https://gitlab.example", IID: 7, State: "opened", ApprovalState: "unknown", Approvers: []string{}, LastSeenAt: seen})
		st.CommitStatusObservations = append(st.CommitStatusObservations, domain.CommitStatusObservation{Meta: domain.Meta{ID: "status-snapshot", ProductID: "p", FeatureID: "f", Actor: "worker"}, RepositoryID: "repo", RegisteredRepositoryID: "registry", ProviderBaseURL: "https://gitlab.example", CommitStatusSummary: delivery.CommitStatusSummary{SHA: "abc", State: "unknown", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, LastSeenAt: seen})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for index, mutate := range []func(*domain.State) error{
		func(s *domain.State) error {
			s.Features[0].Title = "must rollback"
			return errors.New("callback rejected")
		},
		func(s *domain.State) error { s.Features[0].Status = "invented"; return nil },
		func(s *domain.State) error { s.Events[0].Actor = "tampered"; return nil },
		func(s *domain.State) error { s.Events = append(s.Events, before.Events[0]); return nil },
		func(s *domain.State) error { s.Features = append(s.Features, s.Features[0]); return nil },
	} {
		if err = store.Update(ctx, mutate); err == nil {
			t.Fatalf("invalid transaction %d accepted", index)
		}
	}
	if err := store.Update(ctx, func(st *domain.State) error { st.Products = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	after, err := store.Read(ctx)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("failed update changed persisted state", err)
	}
	after.Features[0].Title = "caller mutation"
	store.Close()
	store, err = persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := store.Read(ctx)
	if err != nil || !reflect.DeepEqual(before, restored) {
		t.Fatal("restart changed state", err)
	}
	backup, err := application.New(store).CreateBackup(ctx, "agent")
	if err != nil {
		t.Fatal(err)
	}
	destination, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "dest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	if _, err = application.New(destination).RestoreBackup(ctx, "agent", backup.ArchiveBase64, backup.SHA256); err != nil {
		t.Fatal(err)
	}
	moved, err := destination.Read(ctx)
	if err != nil || len(moved.Events) != len(before.Events)+1 || len(moved.Features) != 1 || len(moved.MergeRequestObservations) != 1 || len(moved.CommitStatusObservations) != 1 || moved.MergeRequestObservations[0].LastSeenAt.IsZero() || moved.CommitStatusObservations[0].LastSeenAt.IsZero() {
		t.Fatal("portable backup lost history", err)
	}
}

func TestSQLiteGitSnapshotLastSeenCanAdvanceWithoutChangingIdentity(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "last-seen.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	seen := time.Now().UTC().Add(-10 * time.Minute)
	if err = store.UpdateScoped(ctx, domain.StateMutationScope{AppendCollections: []string{"merge_request_observations", "commit_status_observations"}}, func(st *domain.State) error {
		st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "mr", ProductID: "p"}, IntegrationID: "i", IID: 4, ContentHash: "same", LastSeenAt: seen})
		st.CommitStatusObservations = append(st.CommitStatusObservations, domain.CommitStatusObservation{Meta: domain.Meta{ID: "status", ProductID: "p"}, IntegrationID: "i", CommitStatusSummary: delivery.CommitStatusSummary{SHA: "abc", State: "passed"}, ContentHash: "same", LastSeenAt: seen})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"merge_request_observations", "commit_status_observations"}}, func(st *domain.State) error {
		st.MergeRequestObservations[0].LastSeenAt = seen.Add(10 * time.Minute)
		st.CommitStatusObservations[0].LastSeenAt = seen.Add(10 * time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.MergeRequestObservations) != 1 || len(st.CommitStatusObservations) != 1 || st.MergeRequestObservations[0].ID != "mr" || st.CommitStatusObservations[0].ID != "status" || !st.MergeRequestObservations[0].LastSeenAt.After(seen) || !st.CommitStatusObservations[0].LastSeenAt.After(seen) {
		t.Fatalf("last seen update changed identity or failed to persist: %+v %+v", st.MergeRequestObservations, st.CommitStatusObservations)
	}
}

func TestSQLiteObservationCollectionsDeleteAndStayDeletedAfterReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "observation-retention.db")
	store, err := persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	rows := domain.StateMutationScope{AppendCollections: []string{"git_observations", "merge_request_observations", "commit_status_observations", "jenkins_build_observations", "runtime_snapshots"}}
	if err = store.UpdateScoped(ctx, rows, func(st *domain.State) error {
		st.GitObservations = append(st.GitObservations, domain.GitObservation{Meta: domain.Meta{ID: "g", ProductID: "p"}, Status: "unknown"})
		st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "m", ProductID: "p"}})
		st.CommitStatusObservations = append(st.CommitStatusObservations, domain.CommitStatusObservation{Meta: domain.Meta{ID: "c", ProductID: "p"}})
		st.JenkinsBuildObservations = append(st.JenkinsBuildObservations, domain.JenkinsBuildObservation{Meta: domain.Meta{ID: "j", ProductID: "p"}, JobID: "job", JobPath: "folder/app", Number: 1})
		st.RuntimeSnapshots = append(st.RuntimeSnapshots, domain.RuntimeSnapshot{Meta: domain.Meta{ID: "s", ProductID: "p"}, ReferenceComparison: "UNKNOWN", Comparison: "UNKNOWN", Runtime: delivery.RuntimeSnapshot{Health: "UNKNOWN"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	kinds := []string{"git_observations", "merge_request_observations", "commit_status_observations", "jenkins_build_observations", "runtime_snapshots"}
	if err = store.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: kinds}, func(st *domain.State) error {
		st.GitObservations = nil
		st.MergeRequestObservations = nil
		st.CommitStatusObservations = nil
		st.JenkinsBuildObservations = nil
		st.RuntimeSnapshots = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	st, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.GitObservations)+len(st.MergeRequestObservations)+len(st.CommitStatusObservations)+len(st.JenkinsBuildObservations)+len(st.RuntimeSnapshots) != 0 {
		t.Fatalf("deleted history reappeared after reopen: %+v", st)
	}
}
func TestSQLiteConcurrentUpdatesAndCancelledWait(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "shared #.sqlite")
	opened := make(chan struct {
		store *persistence.SQLiteStore
		err   error
	}, 1)
	go func() {
		store, err := persistence.OpenSQLite(ctx, path)
		opened <- struct {
			store *persistence.SQLiteStore
			err   error
		}{store, err}
	}()
	store, err := persistence.OpenSQLite(ctx, path)
	other := <-opened
	if other.store != nil {
		defer other.store.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if other.err != nil {
		t.Fatal(other.err)
	}
	services := []*application.Service{application.New(store), application.New(other.store)}
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := services[i%2].Execute(ctx, domain.Command{Action: "create_product", ID: fmt.Sprintf("p%d", i), Actor: "agent", Data: map[string]any{"name": fmt.Sprintf("Product %d", i)}})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	state, err := store.Read(ctx)
	if err != nil || len(state.Products) != 24 || len(state.Events) != 24 {
		t.Fatal("concurrent update lost data", err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() { done <- store.Update(ctx, func(*domain.State) error { close(entered); <-release; return nil }) }()
	<-entered
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	called := false
	if err := store.Update(cancelled, func(*domain.State) error { called = true; return nil }); !errors.Is(err, context.Canceled) || called {
		t.Fatal("cancelled writer was executed", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	store.Close()
	if _, err := store.Read(ctx); err == nil {
		t.Fatal("read accepted after close")
	}
}
func TestSQLiteRejectsBoltFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	original := append(make([]byte, 16), 0xed, 0xda, 0x0c, 0xed)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if store, err := persistence.OpenSQLite(context.Background(), path); err == nil {
		store.Close()
		t.Fatal("bbolt file accepted")
	} else if !strings.Contains(err.Error(), "bbolt support was removed") {
		t.Fatal(err)
	}
	if actual, err := os.ReadFile(path); err != nil || !reflect.DeepEqual(original, actual) {
		t.Fatalf("source file changed: %v", err)
	}
}

func TestSQLiteKnowledgeUpsertsRemainSingleRecordAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "knowledge.db")
	store, err := persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	svc := application.New(store)
	if _, err = svc.Execute(ctx, domain.Command{Action: "create_product", ID: "p", Actor: "agent", Data: map[string]any{"name": "Product"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		_, err = svc.UpsertKnowledgeNode(ctx, "p", "agent", domain.KnowledgeNode{Meta: domain.Meta{ID: fmt.Sprintf("n-%d", i)}, Kind: "fact", Title: "Fact", Content: "content"})
		if err != nil {
			t.Fatal(err)
		}
	}
	store.Close()
	store, err = persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ProjectKnowledge) != 1 || len(state.ProjectKnowledge[0].Nodes) != 50 {
		t.Fatalf("reopened knowledge records=%d nodes=%d", len(state.ProjectKnowledge), len(state.ProjectKnowledge[0].Nodes))
	}
}

func TestSQLiteJenkinsCollectionsReopenAndPrune(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jenkins.sqlite")
	store, err := persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateScoped(ctx, domain.StateMutationScope{AppendCollections: []string{"jenkins_jobs", "jenkins_build_observations"}}, func(st *domain.State) error {
		st.JenkinsJobs = append(st.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: "job", ProductID: "p"}, ConnectionID: "conn", JobPath: "folder/app"})
		st.JenkinsBuildObservations = append(st.JenkinsBuildObservations, domain.JenkinsBuildObservation{Meta: domain.Meta{ID: "build", ProductID: "p"}, JobID: "job", ConnectionID: "conn", JobPath: "folder/app", Number: 4})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.Read(ctx)
	if err != nil || len(state.JenkinsJobs) != 1 || len(state.JenkinsBuildObservations) != 1 {
		t.Fatalf("Jenkins state lost after reopen: jobs=%+v builds=%+v err=%v", state.JenkinsJobs, state.JenkinsBuildObservations, err)
	}
	if err = store.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"jenkins_build_observations"}}, func(st *domain.State) error { st.JenkinsBuildObservations = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state, err = store.Read(ctx)
	if err != nil || len(state.JenkinsJobs) != 1 || len(state.JenkinsBuildObservations) != 0 {
		t.Fatalf("pruned Jenkins rows reappeared: jobs=%+v builds=%+v err=%v", state.JenkinsJobs, state.JenkinsBuildObservations, err)
	}
}
