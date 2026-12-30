package application

import (
	"context"
	"slices"
	"strings"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

func fillItem(key, status string) domain.FillFeatureItem {
	return domain.FillFeatureItem{Title: "Work " + key, Problem: "Problem", Goal: "Goal", JiraKeys: []string{key}, Status: status}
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
	count := len(m.state.Events)
	if _, err = s.ReviewFeature(context.Background(), f.ID, "other"); err != nil || len(m.state.Events) != count {
		t.Fatalf("repeat review changed or failed: %v", err)
	}
}
