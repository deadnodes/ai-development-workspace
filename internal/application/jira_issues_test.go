package application

import (
	"context"
	"testing"
	"time"

	"releasecontrol/internal/domain"
)

func TestFeatureJiraIssuesMergeClearOrderAndRemoval(t *testing.T) {
	s, store, _ := flowFixture(t)
	exec(t, s, domain.Command{Action: "create_feature", ID: "jira-f", ProductID: "p", Data: map[string]any{"title": "Feature", "goal": "Goal", "jira_keys": []string{"PROJ-1", "PROJ-2"}, "jira_issues": []any{map[string]any{"key": "PROJ-2", "title": " second ", "role": "part", "status": "Open"}}}})
	f := store.state.Features[len(store.state.Features)-1]
	if len(f.JiraKeys) != 2 || len(f.JiraIssues) != 1 || f.JiraIssues[0].Key != "PROJ-2" || f.JiraIssues[0].Title != "second" || f.JiraIssues[0].StatusAt == nil {
		t.Fatalf("unexpected initial Jira details: %+v", f)
	}
	// An old time, because two quick writes can share one tick of the Windows clock.
	prior := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f.JiraIssues[0].StatusAt = &prior
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: "jira-f", Data: map[string]any{"add_jira_keys": []string{"PROJ-3"}, "jira_issues": []any{map[string]any{"key": "PROJ-2", "role": "fix", "status": "Open"}, map[string]any{"key": "PROJ-3", "title": "third", "status": "In Progress"}}}})
	f = store.state.Features[len(store.state.Features)-1]
	if len(f.JiraKeys) != 3 || f.JiraKeys[0] != "PROJ-1" || f.JiraKeys[1] != "PROJ-2" || f.JiraKeys[2] != "PROJ-3" || len(f.JiraIssues) != 2 || f.JiraIssues[0].Title != "second" || f.JiraIssues[0].Role != "fix" || f.JiraIssues[0].StatusAt == nil || !f.JiraIssues[0].StatusAt.After(prior) {
		t.Fatalf("merge/order/status timestamp failed: %+v", f)
	}
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: "jira-f", Data: map[string]any{"jira_issues": []any{map[string]any{"key": "PROJ-2", "title": "", "role": "", "status": ""}}}})
	f = store.state.Features[len(store.state.Features)-1]
	if len(f.JiraIssues) != 1 || f.JiraIssues[0].Key != "PROJ-3" || len(f.JiraKeys) != 3 {
		t.Fatalf("clear failed: %+v", f)
	}
	exec(t, s, domain.Command{Action: "update_feature", FeatureID: "jira-f", Data: map[string]any{"jira_keys": []string{"PROJ-3"}}})
	f = store.state.Features[len(store.state.Features)-1]
	if len(f.JiraIssues) != 1 || f.JiraIssues[0].Key != "PROJ-3" {
		t.Fatalf("removed key details retained or order changed: %+v", f.JiraIssues)
	}
}

func TestFeatureJiraIssuesRejectInvalidRoleAndCallerFields(t *testing.T) {
	s, _, _ := flowFixture(t)
	for _, issue := range []map[string]any{{"key": "PROJ-1", "role": "other"}, {"key": "PROJ-1", "status_at": "2026-01-01T00:00:00Z"}, {"key": "PROJ-1", "surprise": true}} {
		reject(t, s, domain.Command{Action: "create_feature", ProductID: "p", Data: map[string]any{"title": "Feature", "goal": "Goal", "jira_issues": []any{issue}}})
	}
}

func TestJiraOnlyLabelEditPreservesCompletedAndArchivedFields(t *testing.T) {
	s, store, _ := flowFixture(t)
	completed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	archived := domain.Feature{Meta: domain.Meta{ID: "archived", ProductID: "p", CreatedAt: completed, UpdatedAt: completed}, Title: "Archived", Goal: "Goal", Status: "archived", ArchivedFrom: "completed", CompletedAt: &completed, JiraKeys: []string{"PROJ-1"}}
	finished := domain.Feature{Meta: domain.Meta{ID: "completed", ProductID: "p", CreatedAt: completed, UpdatedAt: completed}, Title: "Completed", Goal: "Goal", Status: "completed", CompletedAt: &completed}
	store.state.Features = append(store.state.Features, finished, archived)
	for _, id := range []string{"completed", "archived"} {
		before := store.state.Features[len(store.state.Features)-1]
		if id == "completed" {
			before = store.state.Features[len(store.state.Features)-2]
		}
		exec(t, s, domain.Command{Action: "update_feature", FeatureID: id, Data: map[string]any{"jira_issues": []any{map[string]any{"key": "PROJ-2", "status": "Done"}}}})
		var after domain.Feature
		for _, f := range store.state.Features {
			if f.ID == id {
				after = f
			}
		}
		if after.Status != before.Status || after.ArchivedFrom != before.ArchivedFrom || after.CompletedAt == nil || !after.CompletedAt.Equal(*before.CompletedAt) {
			t.Fatalf("label edit changed lifecycle for %s: before=%+v after=%+v", id, before, after)
		}
	}
}

func TestFillFeaturesStoresJiraIssueDetailsAndAddsKeys(t *testing.T) {
	s, store, _ := flowFixture(t)
	items := []domain.FillFeatureItem{{Title: "Filled", Problem: "Problem", Goal: "Goal", JiraKeys: []string{"FILL-31"}, JiraIssues: []domain.JiraIssueInput{{Key: "FILL-32", Title: strPtr("Issue title"), Role: strPtr("idea"), Status: strPtr("Open")}}, Status: "planned"}}
	results, err := s.FillFeatures(context.Background(), "p", "agent", items)
	if err != nil {
		t.Fatal(err)
	}
	f := store.state.Features[len(store.state.Features)-1]
	if len(f.JiraKeys) != 2 || f.JiraKeys[1] != "FILL-32" || len(f.JiraIssues) != 1 || f.JiraIssues[0].StatusAt == nil || len(results) != 1 || !results[0].Created {
		t.Fatalf("unexpected fill result=%+v feature=%+v", results, f)
	}
}

func strPtr(v string) *string { return &v }

func TestResumeReadsJiraIssuesFromEveryStore(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s := New(store)
		exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "Product"}})
		exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "Feature", "goal": "Goal", "jira_issues": []any{map[string]any{"key": "PROJ-1", "title": "Issue", "role": "idea", "status": "Open"}}}})
		out, err := s.ResumeSummary(context.Background(), "f")
		if err != nil {
			t.Fatal(err)
		}
		issues := out.(map[string]any)["feature"].(map[string]any)["jira_issues"].([]map[string]any)
		if len(issues) != 1 || issues[0]["title"] != "Issue" || issues[0]["role"] != "idea" || issues[0]["status"] != "Open" || issues[0]["status_at"].(*time.Time) == nil {
			t.Fatalf("issues = %+v", issues)
		}
	})
}
