package application

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

func fillItem(key, status string) domain.FillFeatureItem {
	return domain.FillFeatureItem{Title: "Work " + key, Problem: "Problem", Goal: "Goal", JiraKeys: []string{key}, Status: status}
}

func TestOrdinaryCompletedFeatureKeepsCompletionChecksAndDateClearing(t *testing.T) {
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
	if f := feature(&m.state, "ordinary-completed"); f.CompletedAt != nil {
		t.Fatalf("archived ordinary Feature retained completed_at: %v", f.CompletedAt)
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
	if _, err := s.ReviewFeature(readOnly, created[0].ID, "reader"); !errors.Is(err, auth.ErrForbidden) {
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
	if _, err = s.ReviewFeature(context.Background(), f.ID, "agent/a"); err != nil {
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
	if _, err = s.ReviewFeature(context.Background(), f.ID, "other"); err != nil || len(m.state.Events) != count {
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
		if _, err := work.service.ReviewFeature(work.owner, featureID, ""); err != nil {
			t.Fatal(err)
		}
		check(false)
	})
}
