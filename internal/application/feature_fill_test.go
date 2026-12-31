package application

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

func fillItem(key, status string) domain.FillFeatureItem {
	return domain.FillFeatureItem{Title: "Work " + key, Problem: "Problem", Goal: "Goal", JiraKeys: []string{key}, Status: status}
}

func TestOrdinaryCompletedFeatureKeepsCompletionChecksAndDateInArchive(t *testing.T) {
	s, m := linkFixture(t)
	completedAt := historyNow
	m.state.Features = append(m.state.Features, domain.Feature{Meta: domain.Meta{ID: "ordinary-completed", ProductID: "p"}, Title: "Ordinary", Goal: "Goal", Status: "completed", CompletedAt: &completedAt})
	m.state.Integrations = append(m.state.Integrations, domain.Integration{Meta: domain.Meta{ID: "ordinary-integration", ProductID: "p", FeatureID: "ordinary-completed"}, Title: "Work", Objective: "Do work", Status: "planned"})
	if _, err := s.Execute(context.Background(), domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "ordinary-completed", Data: map[string]any{"title": "Still done", "status": "completed"}}); err == nil || !strings.Contains(err.Error(), "integrations ready or released") {
		t.Fatalf("completed edit ignored Integration regression: %v", err)
	}
	if _, err := s.Execute(context.Background(), domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "ordinary-completed", Data: map[string]any{"status": "archived"}}); err != nil {
		t.Fatalf("archive completed Feature: %v", err)
	}
	if f := feature(&m.state, "ordinary-completed"); f.CompletedAt == nil || !f.CompletedAt.Equal(completedAt) {
		t.Fatalf("archive changed completed_at: %v", f.CompletedAt)
	}
}

func TestFilledFeatureChecksCompletionUntilAlreadyCompletedWithoutIntegrations(t *testing.T) {
	s, m := linkFixture(t)
	created, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{fillItem("NEEDS-1", "active")})
	if err != nil || !created[0].Created {
		t.Fatalf("create filled Feature: %+v %v", created, err)
	}
	if _, err := s.Execute(context.Background(), domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: created[0].ID, Data: map[string]any{"status": "completed"}}); err == nil || !strings.Contains(err.Error(), "at least one merged merge request") {
		t.Fatalf("filled Feature bypassed completion on transition: %v", err)
	}
	withIntegration, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{fillItem("NEEDS-2", "active")})
	if err != nil || !withIntegration[0].Created {
		t.Fatalf("create second filled Feature: %+v %v", withIntegration, err)
	}
	m.state.Integrations = append(m.state.Integrations, domain.Integration{Meta: domain.Meta{ID: "filled-integration", ProductID: "p", FeatureID: withIntegration[0].ID}, Title: "Work", Objective: "Do work", Status: "planned"})
	if _, err := s.Execute(context.Background(), domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: withIntegration[0].ID, Data: map[string]any{"status": "completed"}}); err == nil || !strings.Contains(err.Error(), "integrations ready or released") {
		t.Fatalf("filled Feature with Integration skipped completion gate: %v", err)
	}
}

func TestFillFeaturesIsIdempotentAcrossProductsAndArchive(t *testing.T) {
	s, m := linkFixture(t)
	item := fillItem("NEW-10", "planned")
	first, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{item})
	if err != nil || !first[0].Created {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{item})
	if err != nil || second[0].Created || second[0].ID != first[0].ID {
		t.Fatalf("second: %+v %v", second, err)
	}
	archived := domain.Feature{Meta: domain.Meta{ID: "archived-key", ProductID: "p"}, Title: "Archived", Goal: "Goal", Status: "archived", JiraKeys: []string{"OLD-1"}}
	m.state.Features = append(m.state.Features, archived)
	got, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{fillItem("OLD-1", "active")})
	if err != nil || got[0].Created || got[0].ID != "archived-key" {
		t.Fatalf("archive duplicate: %+v %v", got, err)
	}
	other := domain.Feature{Meta: domain.Meta{ID: "other-key", ProductID: "other"}, Title: "Other", Goal: "Goal", Status: "active", JiraKeys: []string{"OTHER-2"}}
	m.state.Features = append(m.state.Features, other)
	got, err = s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{fillItem("OTHER-2", "active")})
	if err != nil || got[0].Created || got[0].ProductID != "other" {
		t.Fatalf("cross Product: %+v %v", got, err)
	}
	reader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Products: []string{"p"}, Permissions: []string{"read", "write"}})
	got, err = s.FillFeatures(reader, "p", "agent/a", []domain.FillFeatureItem{fillItem("OTHER-2", "active")})
	if err != nil || got[0].Created || !got[0].ExistsElsewhere || got[0].ID != "" || got[0].Title != "" {
		t.Fatalf("hidden duplicate: %+v %v", got, err)
	}
}

func TestFillFeaturesItemErrorsDoNotAbortBatch(t *testing.T) {
	s, _ := linkFixture(t)
	items := []domain.FillFeatureItem{fillItem("BATCH-1", "active"), fillItem("BATCH-2", "invalid"), fillItem("BATCH-3", "planned")}
	got, err := s.FillFeatures(context.Background(), "p", "agent/a", items)
	if err != nil || len(got) != 3 || !got[0].Created || got[1].Created || got[1].Error == "" || !got[2].Created {
		t.Fatalf("results=%+v err=%v", got, err)
	}
}

func TestFillFeaturesMalformedItemFailsAlone(t *testing.T) {
	s, _ := linkFixture(t)
	item := func(key string, extra map[string]any) map[string]any {
		out := map[string]any{"title": key, "problem": "p", "goal": "g", "jira_keys": []string{key}, "status": "active"}
		for name, value := range extra {
			out[name] = value
		}
		return out
	}
	items := []any{item("SHAPE-1", nil), item("SHAPE-2", map[string]any{"requirements": 123}), item("SHAPE-3", map[string]any{"unknown": true}), "not an object", item("SHAPE-4", nil)}
	out, err := s.Execute(context.Background(), domain.Command{Action: "fill_features", Actor: "agent/a", ProductID: "p", Data: map[string]any{"items": items}})
	if err != nil {
		t.Fatal(err)
	}
	got := out.([]domain.FillFeatureResult)
	for i, wantCreated := range []bool{true, false, false, false, true} {
		if got[i].Created != wantCreated || (got[i].Error == "") != wantCreated {
			t.Fatalf("item %d: %+v", i, got[i])
		}
	}
	if !strings.Contains(got[2].Error, "unknown") {
		t.Fatalf("unknown item field was not named: %q", got[2].Error)
	}
}

func TestResumeIncludesCompletedAt(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		ctx, completedAt := context.Background(), historyNow
		s := New(store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product"})
			st.Features = append(st.Features,
				domain.Feature{Meta: domain.Meta{ID: "done", ProductID: "p"}, Title: "Done", Goal: "Goal", Status: "completed", CompletedAt: &completedAt},
				domain.Feature{Meta: domain.Meta{ID: "open", ProductID: "p"}, Title: "Open", Goal: "Goal", Status: "active"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		// HTTP serves the full context, MCP the summary; each reads the store its own way.
		for name, resume := range map[string]func(context.Context, string) (any, error){"full": s.Resume, "summary": s.ResumeSummary} {
			for id, want := range map[string]*time.Time{"done": &completedAt, "open": nil} {
				result, err := resume(ctx, id)
				if err != nil {
					t.Fatal(name, id, err)
				}
				raw, err := json.Marshal(result)
				if err != nil {
					t.Fatal(name, id, err)
				}
				var projected struct {
					Feature struct {
						CompletedAt *time.Time `json:"completed_at"`
					} `json:"feature"`
				}
				if err := json.Unmarshal(raw, &projected); err != nil {
					t.Fatal(name, id, err)
				}
				got := projected.Feature.CompletedAt
				if (got == nil) != (want == nil) || got != nil && !got.Equal(*want) {
					t.Fatalf("%s resume of %s: completed_at=%v want %v", name, id, got, want)
				}
			}
		}
	})
}

func TestFailedCompletedFillLeavesNoFeatureEventOrLinkerEntry(t *testing.T) {
	s, m := linkFixture(t)
	failed := fillItem("RETRY-1", "completed")
	failed.CompletedAt = "2026-02-01"
	got, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{failed, fillItem("RETRY-1", "planned")})
	if err != nil || len(got) != 2 || got[0].Created || got[0].Error == "" || !got[1].Created {
		t.Fatalf("results=%+v err=%v", got, err)
	}
	count := 0
	for _, f := range m.state.Features {
		if hasAnyKey(f.JiraKeys, []string{"RETRY-1"}) {
			count++
			if f.ID != got[1].ID {
				t.Fatalf("failed Feature remained: %+v", f)
			}
		}
	}
	events := 0
	for _, event := range m.state.Events {
		if event.Action == "fill_features" && event.FeatureID == got[1].ID {
			events++
		}
	}
	if count != 1 || events != 1 || got[1].ID == "" {
		t.Fatalf("features=%d events=%d result=%+v", count, events, got)
	}
}

func TestFillFeaturesUsesReadableDuplicateAndEnforcesProductAccess(t *testing.T) {
	s, m := linkFixture(t)
	attachSharedRepository(t, s, "product-b", "repo-b", "main")
	productByID(m.state, "product-b").Visibility = "private"
	productByID(m.state, "product-b").Owner = "alice"
	m.state.Features = append(m.state.Features,
		domain.Feature{Meta: domain.Meta{ID: "aaa-hidden", ProductID: "product-b"}, Title: "Hidden", Status: "active", JiraKeys: []string{"DUP-1"}},
		domain.Feature{Meta: domain.Meta{ID: "mmm-visible", ProductID: "p"}, Title: "Visible first", Status: "active", JiraKeys: []string{"DUP-1"}},
		domain.Feature{Meta: domain.Meta{ID: "zzz-visible", ProductID: "p"}, Title: "Visible", Status: "active", JiraKeys: []string{"DUP-1"}})
	readerWriter := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Products: []string{"p"}, Permissions: []string{"read", "write"}})
	got, err := s.FillFeatures(readerWriter, "p", "agent/a", []domain.FillFeatureItem{fillItem("DUP-1", "planned")})
	if err != nil || got[0].ID != "mmm-visible" || got[0].ExistsElsewhere {
		t.Fatalf("readable duplicate was not preferred: %+v %v", got, err)
	}
	readOnly := auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Products: []string{"p"}, Permissions: []string{"read"}})
	if _, err := s.FillFeatures(readOnly, "p", "agent/a", []domain.FillFeatureItem{fillItem("NO-1", "planned")}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("read-only caller filled a Feature: %v", err)
	}
	if _, err := s.FillFeatures(readOnly, "product-b", "agent/a", []domain.FillFeatureItem{fillItem("NO-3", "planned")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("caller wrote to a hidden Product: %v", err)
	}
	if _, err := s.FillFeatures(context.Background(), "missing-product", "agent/a", []domain.FillFeatureItem{fillItem("NO-2", "planned")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown Product did not return NOT_FOUND: %v", err)
	}
	created, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{fillItem("REVIEW-1", "planned")})
	if err != nil || !created[0].Created {
		t.Fatalf("create filled Feature: %+v %v", created, err)
	}
	if _, err := s.ReviewFeature(readOnly, created[0].ID, "reader", true); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("read-only caller reviewed a Feature: %v", err)
	}
}

func TestFilledCompletionRequiresMergedAndNoOpenMergeRequests(t *testing.T) {
	s, m := linkFixture(t)
	addMR(m, 81, func(r *domain.MergeRequestObservation) { r.Title = "DONE-1"; r.State = "open" })
	got, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{func() domain.FillFeatureItem {
		x := fillItem("DONE-1", "completed")
		x.CompletedAt = "2026-02-01"
		return x
	}()})
	if err != nil || got[0].Created || !strings.Contains(got[0].Error, "open merge requests") {
		t.Fatalf("open request: %+v %v", got, err)
	}
	m.state.MergeRequestObservations[len(m.state.MergeRequestObservations)-1].State = "closed"
	addMR(m, 82, func(r *domain.MergeRequestObservation) { r.Title = "DONE-1"; r.State = "merged" })
	addMR(m, 83, func(r *domain.MergeRequestObservation) { r.Title = "DONE-1"; r.State = "closed" })
	item := fillItem("DONE-1", "completed")
	item.CompletedAt = "2026-02-01"
	got, err = s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{item})
	if err != nil || !got[0].Created || got[0].LinkedMergeRequests != 3 {
		t.Fatalf("closed plus merged: %+v %v", got, err)
	}
	f := feature(&m.state, got[0].ID)
	want, _ := domain.ParseTimeOrDate(item.CompletedAt)
	if f.CompletedAt == nil || !f.CompletedAt.Equal(want) || f.FilledFrom == nil || len(f.FilledFrom.MergeRequests) != 3 || f.ReviewedAt != nil || f.ReviewedBy != "" {
		t.Fatalf("provenance: %+v", f)
	}
	original := *f.CompletedAt
	if _, err = s.Execute(context.Background(), domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: f.ID, Data: map[string]any{"title": "Changed after completion", "status": "completed"}}); err != nil {
		t.Fatal(err)
	}
	if f = feature(&m.state, f.ID); f.CompletedAt == nil || !f.CompletedAt.Equal(original) {
		t.Fatal("completion date changed on completed edit")
	}
	if _, err = s.Execute(context.Background(), domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: f.ID, Data: map[string]any{"status": "archived"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Execute(context.Background(), domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: f.ID, Data: map[string]any{"status": "completed"}}); err != nil {
		t.Fatalf("restore completed: %v", err)
	}
	if f = feature(&m.state, f.ID); f.Status != "completed" || f.CompletedAt == nil || !f.CompletedAt.Equal(original) {
		t.Fatalf("restore: %+v", f)
	}
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: f.ID, Data: map[string]any{"status": "active"}})
	if f = feature(&m.state, f.ID); f.CompletedAt != nil {
		t.Fatal("reopened Feature keeps its completion date")
	}
}

func TestUnreviewedFilledFeatureBlocksWorkUntilReview(t *testing.T) {
	s, m := linkFixture(t)
	got, err := s.FillFeatures(context.Background(), "p", "agent/a", []domain.FillFeatureItem{fillItem("QUEUE-1", "active")})
	if err != nil || !got[0].Created {
		t.Fatal(got, err)
	}
	f := feature(&m.state, got[0].ID)
	child := domain.Integration{Meta: domain.Meta{ID: "queue-integration", ProductID: "p", FeatureID: f.ID}, Title: "Implement", Objective: "Do it", Status: "planned"}
	m.state.Integrations = append(m.state.Integrations, child)
	if items, _ := nextWork(&m.state, "agent/a", "p", func(string) bool { return true }, 10); slices.ContainsFunc(items, func(i workItem) bool { return i.FeatureID == f.ID }) {
		t.Fatalf("unreviewed work: %+v", items)
	}
	if _, ok := unstaffedFeatureEligible(&m.state, f); ok {
		t.Fatal("unreviewed Feature considered unstaffed")
	}
	registration := domain.UserOrchestrator{Meta: domain.Meta{ID: "registration", ProductID: "p"}, UserID: "agent/a", Products: []string{"p"}, Harness: domain.ExecutionHarness{Kind: "codex", SessionRef: "session"}}
	m.state.UserOrchestrators = append(m.state.UserOrchestrators, registration)
	before := len(m.state.ExecutionEvents)
	raiseWorkEvent(&m.state, &registration, domain.ExecutionEvent{ProductID: "p", FeatureID: f.ID, IntegrationID: child.ID}, nowUTC())
	if len(m.state.ExecutionEvents) != before {
		t.Fatal("unreviewed Feature raised work_available")
	}
	wakeUserContinuation(&m.state, "agent/a", domain.ExecutionEvent{ProductID: "p", FeatureID: f.ID, IntegrationID: child.ID}, nowUTC())
	if len(m.state.ExecutionEvents) != before {
		t.Fatal("an answered question woke the owner of an unreviewed Feature")
	}
	if raiseUnstaffedFeature(&m.state, f.ID, nowUTC()) || len(m.state.ExecutionEvents) != before {
		t.Fatal("unreviewed Feature raised feature_unstaffed")
	}
	if _, err = s.Execute(context.Background(), domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: f.ID, Data: map[string]any{"status": "ready_for_execution"}}); err == nil {
		t.Fatal("unreviewed Feature became ready")
	}
	if _, err = s.ReviewFeature(context.Background(), f.ID, "agent/a", true); err != nil {
		t.Fatal(err)
	}
	f = feature(&m.state, f.ID)
	if items, _ := nextWork(&m.state, "agent/a", "p", func(string) bool { return true }, 10); !slices.ContainsFunc(items, func(i workItem) bool { return i.FeatureID == f.ID }) {
		t.Fatalf("reviewed work: %+v", items)
	}
	if _, ok := unstaffedFeatureEligible(&m.state, f); !ok {
		t.Fatal("reviewed Feature not eligible for unstaffed check")
	}
	if !raiseUnstaffedFeature(&m.state, f.ID, nowUTC()) {
		t.Fatal("reviewed Feature did not raise feature_unstaffed")
	}
	before = len(m.state.ExecutionEvents)
	raiseWorkEvent(&m.state, &registration, domain.ExecutionEvent{ProductID: "p", FeatureID: f.ID, IntegrationID: child.ID}, nowUTC())
	if len(m.state.ExecutionEvents) != before+1 {
		t.Fatal("reviewed Feature did not raise work_available")
	}
	wakeUserContinuation(&m.state, "agent/a", domain.ExecutionEvent{ProductID: "p", FeatureID: f.ID, IntegrationID: child.ID}, nowUTC())
	if len(m.state.ExecutionEvents) != before+2 {
		t.Fatal("an answered question did not wake the owner of a reviewed Feature")
	}
	count := len(m.state.Events)
	if _, err = s.ReviewFeature(context.Background(), f.ID, "other", true); err != nil || len(m.state.Events) != count {
		t.Fatalf("repeat review changed or failed: %v", err)
	}
}

func TestReviewStateReachesBoundedReadersStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		if _, ok := store.(uiStateReader); !ok {
			t.Skip("store has no bounded readers")
		}
		work := ownerWorkReviewOnStore(t, store)
		filled, err := work.service.FillFeatures(work.owner, "p", "", []domain.FillFeatureItem{fillItem("FILL-1", "active")})
		if err != nil || !filled[0].Created {
			t.Fatalf("fill: %+v %v", filled, err)
		}
		featureID := filled[0].ID
		check := func(want bool) {
			t.Helper()
			for _, selected := range []string{"", featureID} {
				ui, err := work.service.UIState(work.owner, "p", selected)
				if err != nil {
					t.Fatal(err)
				}
				i := slices.IndexFunc(ui.Features, func(f domain.Feature) bool { return f.ID == featureID })
				if i < 0 || ui.Features[i].AwaitingReview() != want {
					t.Fatalf("UI state (selected %q) awaiting review is not %v: %+v", selected, want, ui.Features)
				}
			}
			summary, err := work.service.ResumeSummary(work.owner, featureID)
			if err != nil {
				t.Fatal(err)
			}
			if got := summary.(map[string]any)["feature"].(map[string]any)["not_reviewed"]; got != want {
				t.Fatalf("resume not_reviewed = %v, want %v", got, want)
			}
		}
		check(true)
		if _, err := work.service.ReviewFeature(work.owner, featureID, "", true); err != nil {
			t.Fatal(err)
		}
		check(false)
		if _, err := work.service.Execute(work.owner, domain.Command{Action: "review_feature", FeatureID: featureID, Data: map[string]any{"reviewed": false}}); err != nil {
			t.Fatal(err)
		}
		check(true)
		state, err := work.service.store.Read(work.owner)
		if err != nil {
			t.Fatal(err)
		}
		cleared := feature(&state, featureID)
		if cleared.ReviewedAt != nil || cleared.ReviewedBy != "" {
			t.Fatalf("review fields were not cleared: %+v", cleared)
		}
		if _, err := work.service.Execute(work.owner, domain.Command{Action: "review_feature", FeatureID: featureID}); err != nil {
			t.Fatal(err)
		}
		check(false)
	})
}

func TestReviewFeatureFalseRecordsCurrentlyLinkedMergeRequests(t *testing.T) {
	s, m := linkFixture(t)
	m.state.Features = append(m.state.Features, domain.Feature{Meta: domain.Meta{ID: "earlier", ProductID: "p"}, Title: "Earlier", Goal: "Goal", Status: "active", JiraKeys: []string{"MIGRATE-1"}})
	addMR(m, 91, func(row *domain.MergeRequestObservation) { row.Title = "MIGRATE-1" })
	marked, err := s.ReviewFeature(context.Background(), "earlier", "agent/a", false)
	if err != nil {
		t.Fatal(err)
	}
	if marked.FilledFrom == nil || !marked.FilledFrom.Marked || !slices.Equal(marked.FilledFrom.MergeRequests, []domain.FeatureMergeRequestRef{{Repository: "owner/source", Number: 91}}) {
		t.Fatalf("marked provenance: %+v", marked.FilledFrom)
	}
}

func TestReviewFeatureCanMarkEarlierFeatureNotReviewedAndConfirm(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		ctx := context.Background()
		service := New(store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product"})
			st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: "ordinary", ProductID: "p"}, Title: "Earlier work", Goal: "Goal", JiraKeys: []string{"ABC-12"}, Status: "active"})
			st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: "marked-no-integration", ProductID: "p"}, Title: "Earlier work", Goal: "Goal", Status: "active", FilledFrom: &domain.FeatureFillProvenance{Marked: true}})
			st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: "work", ProductID: "p", FeatureID: "ordinary"}, Title: "Work", Objective: "Do it", Status: "planned"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		result, err := service.Execute(ctx, domain.Command{Action: "review_feature", FeatureID: "ordinary", Actor: "agent/a", Data: map[string]any{"reviewed": false}})
		if err != nil {
			t.Fatal(err)
		}
		marked := result.(domain.Feature)
		if !marked.AwaitingReview() || marked.FilledFrom == nil || !marked.FilledFrom.Marked || !slices.Equal(marked.FilledFrom.JiraKeys, []string{"ABC-12"}) || marked.FilledFrom.Actor != "agent/a" || marked.FilledFrom.At.IsZero() || marked.ReviewedAt != nil || marked.ReviewedBy != "" {
			t.Fatalf("mark: %+v", marked)
		}
		state, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		eventCount := len(state.Events)
		if _, err := service.Execute(ctx, domain.Command{Action: "review_feature", FeatureID: "ordinary", Data: map[string]any{"reviewed": false}}); err != nil {
			t.Fatal(err)
		}
		state, _ = store.Read(ctx)
		if len(state.Events) != eventCount {
			t.Fatal("repeated not-reviewed call wrote an event")
		}
		if items := nextWorkFromStore(t, store, "agent/a", "p"); slices.ContainsFunc(items, func(i workItem) bool { return i.FeatureID == "ordinary" }) {
			t.Fatalf("marked Feature appeared in work: %+v", items)
		}
		if err := featureCompletionError(t, store, "ordinary"); err == nil || !strings.Contains(err.Error(), "requires all integrations ready or released") {
			t.Fatalf("marked Feature completed without ready integration: %v", err)
		}
		if err := featureCompletionError(t, store, "marked-no-integration"); err == nil || !strings.Contains(err.Error(), "requires integrations") {
			t.Fatalf("marked Feature used no-Integration completion exception: %v", err)
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Integrations[0].Status = "released"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := featureCompletionError(t, store, "ordinary"); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "review_feature", FeatureID: "ordinary", Actor: "agent/a", Data: map[string]any{"reviewed": true}}); err != nil {
			t.Fatal(err)
		}
		state, err = store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		confirmed := feature(&state, "ordinary")
		if confirmed.AwaitingReview() || confirmed.ReviewedAt == nil || confirmed.ReviewedBy != "agent/a" {
			t.Fatalf("confirm: %+v", confirmed)
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: "work-active", ProductID: "p", FeatureID: "ordinary"}, Title: "Work", Objective: "Do it", Status: "planned"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if items := nextWorkFromStore(t, store, "agent/a", "p"); !slices.ContainsFunc(items, func(i workItem) bool { return i.FeatureID == "ordinary" }) {
			t.Fatalf("confirmed Feature did not appear in work: %+v", items)
		}
	})
}

func featureCompletionError(t *testing.T, store Store, featureID string) error {
	t.Helper()
	state, err := store.Read(context.Background())
	if err != nil {
		return err
	}
	return featureCompletionReady(&state, featureID)
}

func nextWorkFromStore(t *testing.T, store Store, user, product string) []workItem {
	t.Helper()
	state, err := store.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items, _ := nextWork(&state, user, product, func(string) bool { return true }, 10)
	return items
}

func TestReviewFeatureFalseRefusesReadyAndUnfinishedExecutionAndIsIdempotent(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		ctx := context.Background()
		service := New(store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product"})
			st.Features = append(st.Features,
				domain.Feature{Meta: domain.Meta{ID: "ready", ProductID: "p"}, Title: "Ready", Goal: "Goal", Status: "ready_for_execution"},
				domain.Feature{Meta: domain.Meta{ID: "running", ProductID: "p"}, Title: "Running", Goal: "Goal", Status: "active"})
			st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: "running-i", ProductID: "p", FeatureID: "running"}, Status: "working"})
			st.IntegrationExecutions = append(st.IntegrationExecutions, domain.IntegrationExecution{ID: "execution", ProductID: "p", IntegrationID: "running-i", DesiredState: "ready", State: "running"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"ready", "running"} {
			if _, err := service.Execute(ctx, domain.Command{Action: "review_feature", FeatureID: id, Data: map[string]any{"reviewed": false}}); err == nil || !strings.Contains(err.Error(), "cannot mark a Feature not reviewed") {
				t.Fatalf("%s refusal: %v", id, err)
			}
		}
		if err := store.Update(ctx, func(st *domain.State) error { st.IntegrationExecutions[0].State = "cancelled"; return nil }); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "review_feature", FeatureID: "running", Data: map[string]any{"reviewed": false}}); err != nil {
			t.Fatalf("cancelled work cannot return to review: %v", err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "review_feature", FeatureID: "ready", Data: map[string]any{"reviewed": nil}}); err == nil || !strings.Contains(err.Error(), "reviewed must be a boolean") {
			t.Fatalf("null reviewed value accepted: %v", err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "review_feature", FeatureID: "ordinary-missing", Data: map[string]any{"reviewed": false}}); err == nil {
			t.Fatal("unknown Feature accepted")
		}
	})
}

func TestCompletedAtDateOnlyUpdateAndRestorePrivateStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		ctx := context.Background()
		service := New(store)
		original := nowUTC().AddDate(0, 0, -20).Truncate(time.Second)
		want, _ := domain.ParseTimeOrDate("2026-03-14")
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product"})
			st.Features = append(st.Features,
				domain.Feature{Meta: domain.Meta{ID: "active", ProductID: "p"}, Title: "Active", Goal: "Goal", Status: "active"},
				domain.Feature{Meta: domain.Meta{ID: "completed", ProductID: "p"}, Title: "Done", Goal: "Goal", Status: "completed", CompletedAt: &original},
				domain.Feature{Meta: domain.Meta{ID: "filled", ProductID: "p"}, Title: "Filled done", Goal: "Goal", Status: "completed", CompletedAt: &original, FilledFrom: &domain.FeatureFillProvenance{JiraKeys: []string{"ABC-12"}, MergeRequests: []domain.FeatureMergeRequestRef{}, Actor: "agent/a", At: original}})
			st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: "not-ready", ProductID: "p", FeatureID: "completed"}, Title: "Integration", Objective: "Work", Status: "working"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "completed", Data: map[string]any{"completed_at": nowUTC().AddDate(0, 0, 1).Format(time.RFC3339)}}); err == nil || !strings.Contains(err.Error(), "future") {
			t.Fatalf("future date refusal: %v", err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "active", Data: map[string]any{"completed_at": "2026-03-14"}}); err == nil || !strings.Contains(err.Error(), "only valid for completed") {
			t.Fatalf("active date refusal: %v", err)
		}
		updated, err := service.Execute(ctx, domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "completed", Data: map[string]any{"completed_at": "2026-03-14"}})
		if err != nil {
			t.Fatalf("date-only edit reran completion check: %v", err)
		}
		if got := updated.(domain.Feature); got.Status != "completed" || got.CompletedAt == nil || !got.CompletedAt.Equal(want) {
			t.Fatalf("date-only edit: %+v", got)
		}
		state, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		last := state.Events[len(state.Events)-1].Data.Data
		if last["previous_completed_at"] != original.Format(time.RFC3339Nano) || last["completed_at"] != want.Format(time.RFC3339Nano) {
			t.Fatalf("date event data: %+v", last)
		}
		rfc3339At := nowUTC().AddDate(0, 0, -3).Truncate(time.Second)
		updated, err = service.Execute(ctx, domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "completed", Data: map[string]any{"completed_at": rfc3339At.Format(time.RFC3339)}})
		if err != nil || updated.(domain.Feature).CompletedAt == nil || !updated.(domain.Feature).CompletedAt.Equal(rfc3339At) {
			t.Fatalf("RFC3339 date edit: %+v %v", updated, err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "filled", Data: map[string]any{"completed_at": "2026-03-14"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "filled", Data: map[string]any{"status": "archived"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "update_feature", Actor: "agent/a", FeatureID: "filled", Data: map[string]any{"status": "completed"}}); err != nil {
			t.Fatalf("restore: %v", err)
		}
		state, err = store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := feature(&state, "filled"); got.CompletedAt == nil || !got.CompletedAt.Equal(want) {
			t.Fatalf("restored date: %+v", got)
		}
	})
}
