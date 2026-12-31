package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/providers/jira"
)

type jiraReaderFunc func(context.Context, []string) (map[string]jira.Issue, error)

func (f jiraReaderFunc) ReadIssues(ctx context.Context, keys []string) (map[string]jira.Issue, error) {
	return f(ctx, keys)
}

func TestJiraMergeSources(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	old := now.Add(-time.Hour)
	current := []domain.JiraIssue{{Key: "PROJ-1", Title: "Old", Status: "Open", StatusAt: &old, ReadAt: &old, ReadError: "old error", StatusCategory: "new"}}
	cases := []struct {
		name                                                       string
		input                                                      map[string]any
		wantTitle, wantStatus, titleSource, statusSource, category string
		wantRead                                                   bool
		bad                                                        bool
	}{
		{"handover", map[string]any{"title_source": "jira", "status_source": "jira"}, "Old", "Open", "jira", "jira", "new", false, false},
		{"agent values", map[string]any{"title": "Agent", "status": "Done"}, "Agent", "Done", "", "", "", false, false},
		{"clear", map[string]any{"title": "", "status": ""}, "", "", "", "", "", false, false},
		{"value and source", map[string]any{"title": "Agent", "title_source": "jira"}, "", "", "", "", "", false, true},
		{"invalid source", map[string]any{"status_source": "agent"}, "", "", "", "", "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := map[string]any{"key": "PROJ-1"}
			for k, v := range tc.input {
				item[k] = v
			}
			_, issues, err := mergeJiraIssues([]any{item}, []string{"PROJ-1"}, current, now)
			if (err != nil) != tc.bad {
				t.Fatalf("error: %v", err)
			}
			if tc.bad {
				return
			}
			if tc.name == "clear" {
				if len(issues) != 0 {
					t.Fatalf("issues: %+v", issues)
				}
				return
			}
			if len(issues) != 1 {
				t.Fatalf("issues: %+v", issues)
			}
			i := issues[0]
			if i.Title != tc.wantTitle || i.Status != tc.wantStatus || i.TitleSource != tc.titleSource || i.StatusSource != tc.statusSource || i.StatusCategory != tc.category || (i.ReadAt != nil) != tc.wantRead {
				t.Fatalf("issue: %+v", i)
			}
		})
	}
	if got := jiraIssuesInKeyOrder([]string{"PROJ-1"}, []domain.JiraIssue{{Key: "PROJ-1", ReadError: "missing"}}); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestJiraDue(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	old := now.Add(-time.Hour)
	recent := now.Add(-59 * time.Minute)
	day := now.Add(-24 * time.Hour)
	issue := domain.JiraIssue{Key: "PROJ-1", TitleSource: "jira", Title: "Old", Status: "Open"}
	for _, tc := range []struct {
		name, status, readError string
		at                      *time.Time
		want                    bool
	}{
		{"never", "active", "", nil, true}, {"hour", "active", "", &old, true}, {"early", "active", "", &recent, false},
		{"completed success", "completed", "", &old, false}, {"completed error early", "completed", "missing", &old, false}, {"completed retry", "completed", "missing", &day, true}, {"archived", "archived", "", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := issue
			i.ReadAt = tc.at
			i.ReadError = tc.readError
			if got := jiraDue(domain.Feature{Status: tc.status}, i, now); got != tc.want {
				t.Fatalf("due=%v", got)
			}
		})
	}
}

func TestJiraFillAllStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		ctx := context.Background()
		s := New(store)
		exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "Product"}})
		exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "Feature", "goal": "Goal", "jira_keys": []string{"PROJ-1"}}})
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		calls := 0
		reader := jiraReaderFunc(func(_ context.Context, keys []string) (map[string]jira.Issue, error) {
			calls++
			if !reflect.DeepEqual(keys, []string{"PROJ-1"}) {
				t.Fatalf("keys: %v", keys)
			}
			return map[string]jira.Issue{"PROJ-1": {Title: "Issue", Status: "Open", Category: "new"}}, nil
		})
		if err := s.ReadJiraIssues(ctx, reader, []string{"p"}, everyProduct, now); err != nil {
			t.Fatal(err)
		}
		st, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f := feature(&st, "f")
		if f == nil || len(f.JiraIssues) != 1 {
			t.Fatalf("feature: %+v", f)
		}
		i := f.JiraIssues[0]
		if i.Title != "Issue" || i.Status != "Open" || i.TitleSource != "jira" || i.StatusSource != "jira" || i.StatusCategory != "new" || i.ReadAt == nil || i.StatusAt == nil || len(st.Events) == 0 {
			t.Fatalf("issue: %+v", i)
		}
		readEvent := st.Events[len(st.Events)-1]
		dataJSON, _ := json.Marshal(readEvent.Data.Data)
		if readEvent.Action != "read_jira_issues" || readEvent.Actor != "system/jira" || readEvent.ProductID != "p" || readEvent.FeatureID != "f" || string(dataJSON) != `{"keys":["PROJ-1"]}` {
			t.Fatalf("read event: %+v", readEvent)
		}
		eventCount := len(st.Events)
		summary, err := s.ResumeSummary(ctx, "f")
		if err != nil {
			t.Fatal(err)
		}
		row := summary.(map[string]any)["feature"].(map[string]any)["jira_issues"].([]map[string]any)[0]
		if row["title_source"] != "jira" || row["status_category"] != "new" || row["read_at"] == nil {
			t.Fatalf("summary: %+v", row)
		}
		full, err := s.Resume(ctx, "f")
		if err != nil {
			t.Fatal(err)
		}
		featureJSON, _ := json.Marshal(full.(map[string]any)["feature"])
		var fullFeature domain.Feature
		if err := json.Unmarshal(featureJSON, &fullFeature); err != nil {
			t.Fatal(err)
		}
		if fullFeature.JiraIssues[0].StatusSource != "jira" {
			t.Fatal("full context lost source")
		}
		contextState, err := s.contextState(ctx, "p", "f")
		if err != nil || len(contextState.Features) != 1 || contextState.Features[0].JiraIssues[0].ReadAt == nil {
			t.Fatalf("context: %+v %v", contextState.Features, err)
		}
		if _, ok := store.(uiStateReader); ok {
			ui, err := s.UIState(ctx, "p", "f")
			if err != nil {
				t.Fatal(err)
			}
			if f := feature(&ui.State, "f"); f == nil || len(f.JiraIssues) != 1 || f.JiraIssues[0].StatusCategory != "new" {
				t.Fatalf("UI feature: %+v", f)
			}
		}
		if _, ok := store.(stateMetadataReader); ok {
			page, err := s.StatePage(ctx, domain.StatePageRequest{ProductID: "p"})
			if err != nil || len(page.Items) != 1 || page.Items[0].ID != "f" {
				t.Fatalf("get_state: %+v %v", page, err)
			}
		}
		if err := s.ReadJiraIssues(ctx, reader, []string{"p"}, everyProduct, now.Add(30*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatalf("calls=%d", calls)
		}
		if err := s.ReadJiraIssues(ctx, reader, []string{"p"}, everyProduct, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		st, err = s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Events) != eventCount {
			t.Fatalf("unchanged values added event: %d -> %d", eventCount, len(st.Events))
		}
		categoryReader := jiraReaderFunc(func(context.Context, []string) (map[string]jira.Issue, error) {
			return map[string]jira.Issue{"PROJ-1": {Title: "Issue", Status: "Open", Category: "done"}}, nil
		})
		if err := s.ReadJiraIssues(ctx, categoryReader, []string{"p"}, everyProduct, now.Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		st, err = s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Events) != eventCount+1 || st.Events[len(st.Events)-1].Action != "read_jira_issues" || feature(&st, "f").JiraIssues[0].StatusCategory != "done" {
			t.Fatalf("category-only event absent: %+v", st.Events)
		}
	})
}

func TestJiraFillConflictErrorAndBatch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := &memoryStore{domain.EmptyState()}
	s := New(store)
	store.state.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}}, {Meta: domain.Meta{ID: "other"}}}
	keys := make([]string, 101)
	for i := range keys {
		keys[i] = fmt.Sprintf("PROJ-%d", i+1)
	}
	store.state.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Status: "active", JiraKeys: keys}, {Meta: domain.Meta{ID: "shared", ProductID: "p"}, Status: "active", JiraKeys: []string{"PROJ-1"}}, {Meta: domain.Meta{ID: "other", ProductID: "other"}, Status: "active", JiraKeys: []string{"PROJ-1"}}}
	completedRead := now.Add(-48 * time.Hour)
	store.state.Features = append(store.state.Features, domain.Feature{Meta: domain.Meta{ID: "completed", ProductID: "p"}, Status: "completed", JiraKeys: []string{"PROJ-1"}, JiraIssues: []domain.JiraIssue{{Key: "PROJ-1", Title: "Old", TitleSource: "jira", Status: "Done", StatusSource: "jira", ReadAt: &completedRead}}})
	before := store.state
	if err := s.ReadJiraIssues(ctx, jiraReaderFunc(func(context.Context, []string) (map[string]jira.Issue, error) {
		return nil, errors.New("reader failed")
	}), []string{"p"}, everyProduct, now); err == nil {
		t.Fatal("expected error")
	}
	if !reflect.DeepEqual(before, store.state) {
		t.Fatal("reader error changed state")
	}
	var batches [][]string
	reader := jiraReaderFunc(func(_ context.Context, got []string) (map[string]jira.Issue, error) {
		batches = append(batches, append([]string(nil), got...))
		if len(batches) == 1 {
			store.state.Features[0].JiraIssues = []domain.JiraIssue{{Key: "PROJ-1", Status: "Agent"}}
		}
		out := map[string]jira.Issue{}
		for _, key := range got {
			out[key] = jira.Issue{Title: "Issue", Status: "Open"}
		}
		return out, nil
	})
	if err := s.ReadJiraIssues(ctx, reader, []string{"p"}, everyProduct, now); err != nil {
		t.Fatal(err)
	}
	if len(batches[0]) != 100 || batches[0][0] != "PROJ-1" {
		t.Fatalf("batch: %d %v", len(batches[0]), batches[0][:1])
	}
	if i := jiraIssueForKey(store.state.Features[0], "PROJ-1"); i.Status != "Agent" || i.Title != "Issue" {
		t.Fatalf("agent write lost: %+v", i)
	}
	if i := jiraIssueForKey(store.state.Features[1], "PROJ-1"); i.Status != "Open" {
		t.Fatalf("shared key not filled: %+v", i)
	}
	if len(store.state.Features[2].JiraIssues) != 0 {
		t.Fatal("other product touched")
	}
	if i := jiraIssueForKey(store.state.Features[3], "PROJ-1"); i.Title != "Old" || i.Status != "Done" || !i.ReadAt.Equal(completedRead) {
		t.Fatalf("completed issue reread: %+v", i)
	}
	if err := s.ReadJiraIssues(ctx, reader, []string{"p"}, everyProduct, now); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 || len(batches[1]) != 1 {
		t.Fatalf("batches: %v", batches)
	}
}

func TestJiraFillCompletedAndMissing(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	before := now.Add(-48 * time.Hour)
	store := &memoryStore{domain.EmptyState()}
	store.state.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p", UpdatedAt: before}, Revision: 7, Status: "completed", CompletedAt: &before, ReviewedAt: &before, ReviewedBy: "reviewer", JiraKeys: []string{"PROJ-2", "PROJ-1"}}}
	s := New(store)
	if err := s.ReadJiraIssues(ctx, jiraReaderFunc(func(context.Context, []string) (map[string]jira.Issue, error) {
		return map[string]jira.Issue{"PROJ-1": {Title: "  Issue  ", Status: "Done", Category: "done"}}, nil
	}), []string{"p"}, everyProduct, now); err != nil {
		t.Fatal(err)
	}
	f := store.state.Features[0]
	if len(f.JiraIssues) != 2 || f.JiraIssues[0].Key != "PROJ-2" || f.JiraIssues[1].Key != "PROJ-1" {
		t.Fatalf("issue order: %+v", f.JiraIssues)
	}
	if f.Status != "completed" || !f.CompletedAt.Equal(before) || !f.ReviewedAt.Equal(before) || f.ReviewedBy != "reviewer" || f.Revision != 7 || !f.UpdatedAt.Equal(before) {
		t.Fatalf("lifecycle changed: %+v", f)
	}
	if i := jiraIssueForKey(f, "PROJ-2"); i.ReadError != missingJiraIssue || i.ReadAt == nil {
		t.Fatalf("missing issue: %+v", i)
	}
	if i := jiraIssueForKey(f, "PROJ-1"); i.Title != "Issue" || i.StatusCategory != "done" {
		t.Fatalf("found issue: %+v", i)
	}
	called := false
	if err := s.ReadJiraIssues(ctx, jiraReaderFunc(func(context.Context, []string) (map[string]jira.Issue, error) { called = true; return nil, nil }), []string{"p"}, everyProduct, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("completed issue retried too early")
	}
}

func TestJiraSummaryKeepsFiftyEnrichedIssues(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := &memoryStore{domain.EmptyState()}
	f := domain.Feature{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Feature", Status: "active"}
	for i := 1; i <= 50; i++ {
		key := fmt.Sprintf("PROJ-%d", i)
		f.JiraKeys = append(f.JiraKeys, key)
		f.JiraIssues = append(f.JiraIssues, domain.JiraIssue{Key: key, Title: strings.Repeat("Ж", 500), TitleSource: "jira", Role: "part", Status: strings.Repeat("Ж", 100), StatusSource: "jira", StatusCategory: "indeterminate", StatusAt: &now, ReadAt: &now, ReadError: missingJiraIssue})
	}
	store.state.Features = []domain.Feature{f}
	result, err := New(store).ResumeSummary(context.Background(), "f")
	if err != nil {
		t.Fatal(err)
	}
	issueRows := result.(map[string]any)["feature"].(map[string]any)["jira_issues"].([]map[string]any)
	if len(issueRows) != 50 {
		t.Fatalf("only %d issues fit", len(issueRows))
	}
}

func everyProduct(*domain.State, string) bool { return true }
