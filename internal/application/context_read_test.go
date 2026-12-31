package application

import (
	"context"
	"encoding/json"
	"fmt"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"strings"
	"testing"
	"unicode/utf8"
)

type summaryContextStore struct {
	fullReads int
	st        domain.State
}

func (s *summaryContextStore) Read(context.Context) (domain.State, error) {
	s.fullReads++
	return s.st, nil
}

// View is the cached snapshot, not a full read.
func (s *summaryContextStore) View(_ context.Context, fn func(*domain.State) error) error {
	return fn(&s.st)
}
func (s *summaryContextStore) Update(context.Context, func(*domain.State) error) error { return nil }
func (s *summaryContextStore) ReadContext(context.Context, string, string) (domain.State, error) {
	return s.st, nil
}
func TestResumeSummaryBoundedAndScoped(t *testing.T) {
	st := domain.EmptyState()
	st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: strings.Repeat("界", 10000), Goal: strings.Repeat("界", 10000)})
	for n := 0; n < 150; n++ {
		st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: strings.Repeat("i", 100), FeatureID: "f", ProductID: "p"}, Title: strings.Repeat("界", 10000), Objective: strings.Repeat("界", 10000)})
	}
	for n := 0; n < 25; n++ {
		st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: "memory", FeatureID: "f", ProductID: "p"}, Body: strings.Repeat("界", 10000), Completed: []string{strings.Repeat("界", 10000)}, Next: []string{"next-action"}})
	}
	store := &summaryContextStore{st: st}
	out, err := New(store).ResumeSummary(context.Background(), "f")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if len(raw) > 32<<10 {
		t.Fatalf("summary %d bytes", len(raw))
	}
	if store.fullReads != 0 {
		t.Fatal("read full store")
	}
	m := out.(map[string]any)
	if m["projection"] != "bounded_feature_summary" || m["integrations_truncated"] != true || m["memories_truncated"] != true {
		t.Fatalf("missing explicit projection bounds: %v", m)
	}
	ctx := auth.WithPrincipal(context.Background(), auth.Principal{Kind: "agent", ID: "a", Permissions: []string{"read"}, Products: []string{"other"}})
	if _, err = New(store).ResumeSummary(ctx, "f"); err == nil {
		t.Fatal("cross-product feature exposed")
	}
}

func TestResumeSummaryIncludesExcerptedJiraIssueTitles(t *testing.T) {
	st := domain.EmptyState()
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Feature", Goal: "Goal", JiraKeys: []string{"PROJ-1"}, JiraIssues: []domain.JiraIssue{{Key: "PROJ-1", Title: strings.Repeat("界", 200), Role: "idea", Status: "Open"}}}}
	out, err := New(&summaryContextStore{st: st}).ResumeSummary(context.Background(), "f")
	if err != nil {
		t.Fatal(err)
	}
	f := out.(map[string]any)["feature"].(map[string]any)
	issues := f["jira_issues"].([]map[string]any)
	if len(issues) != 1 || len([]rune(issues[0]["title"].(string))) != 160 {
		t.Fatalf("unexpected Jira summary: %#v", issues)
	}
}

func TestResumeSummaryDecisionFields(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "F"}}
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "d", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "D", Reason: "R", Rejected: []domain.RejectedOption{{Option: "other", Reason: strings.Repeat("界", 250)}}, ForcedBy: strings.Repeat("界", 450), DecidedBy: "owner", Paths: []string{"a", "b"}, Commit: "abcdef1234567890", MergeRequest: "owner/repo#12"}}
	out, err := New(&summaryContextStore{st: st}).ResumeSummary(context.Background(), "f")
	if err != nil {
		t.Fatal(err)
	}
	memories := out.(map[string]any)["memories"].([]map[string]any)
	row := memories[0]
	options := row["rejected"].([]domain.RejectedOption)
	if len(options) != 1 || len([]rune(options[0].Reason)) != 200 || len([]rune(row["forced_by"].(string))) != 400 || row["decided_by"] != "owner" || row["commit"] != "abcdef1234567890" || row["merge_request"] != "owner/repo#12" {
		t.Fatalf("decision summary: %+v", row)
	}
	if _, ok := row["replaces"]; ok {
		t.Fatal("empty replaces included")
	}
}

func TestProjectContextSummaryBoundedAndNoDocuments(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "Product"}}
	st.ProjectKnowledge = []domain.ProjectKnowledge{{Meta: domain.Meta{ProductID: "p"}, Overview: strings.Repeat("界", 10000), Instructions: strings.Repeat("界", 10000), Parameters: map[string]string{"control_plane.installed_commit": "abc", "control_plane.installation": strings.Repeat("界", 10000)}}}
	for n := 0; n < 100; n++ {
		st.Repositories = append(st.Repositories, domain.Repository{Meta: domain.Meta{ID: "r", ProductID: "p"}, Name: strings.Repeat("界", 10000), URL: strings.Repeat("界", 10000)})
	}
	store := &summaryContextStore{st: st}
	out, err := New(store).ProjectContextSummary(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if len(b) > 32<<10 {
		t.Fatalf("project summary %d bytes", len(b))
	}
	if store.fullReads != 0 {
		t.Fatal("read full store")
	}
	m := out.(map[string]any)
	if m["documents_omitted"] != true {
		t.Fatal("document omissions not explicit")
	}
	k := m["knowledge"].(map[string]any)
	if k["parameters"].(map[string]string)["control_plane.installed_commit"] != "abc" {
		t.Fatal("installation revision lost")
	}
}

func TestKnowledgeSearchSummaryBoundedUTF8AndHTTPFull(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "Product"}}
	k := domain.ProjectKnowledge{Meta: domain.Meta{ProductID: "p"}}
	for n := 0; n < 80; n++ {
		k.Nodes = append(k.Nodes, domain.KnowledgeNode{Meta: domain.Meta{ID: fmt.Sprintf("node-%d", n), ProductID: "p"}, Kind: "fact", Title: strings.Repeat("界", 1000), Content: strings.Repeat("界", 10000) + "needle-mark" + strings.Repeat("😀", 10000), Status: "active"})
	}
	st.ProjectKnowledge = []domain.ProjectKnowledge{k}
	store := &summaryContextStore{st: st}
	svc := New(store)
	out, err := svc.SearchKnowledgeSummary(context.Background(), "p", "needle-mark", 50)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if len(b) > 32<<10 || !utf8.Valid(b) {
		t.Fatalf("invalid/large search summary:%d", len(b))
	}
	m := out.(map[string]any)
	if m["nodes_truncated"] != true || m["content_excerpted"] != true {
		t.Fatal("truncation not explicit")
	}
	if !strings.Contains(string(b), "needle-mark") {
		t.Fatal("snippet lost matching text")
	}
	if strings.Contains(string(b), strings.Repeat("界", 1000)) {
		t.Fatal("large source document leaked")
	}
	if store.fullReads != 0 {
		t.Fatal("full state read")
	}
	full, err := svc.SearchKnowledge(context.Background(), "p", "needle-mark", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.(map[string]any)["nodes"].([]domain.KnowledgeNode)[0].Content) <= 20000 {
		t.Fatal("explicit full context lost content")
	}
}

func TestResumeDropsJiraIssuesThatDoNotFit(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "Product"}}
	f := domain.Feature{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Feature", Goal: "Goal"}
	for i := range 50 {
		key := fmt.Sprintf("PROJ-%d", i+1)
		f.JiraKeys = append(f.JiraKeys, key)
		f.JiraIssues = append(f.JiraIssues, domain.JiraIssue{Key: key, Title: strings.Repeat("😀", 160), Status: "Open"})
	}
	st.Features = []domain.Feature{f}
	out, err := New(&memoryStore{state: st}).ResumeSummary(context.Background(), "f")
	if err != nil {
		t.Fatal(err)
	}
	got := out.(map[string]any)["feature"].(map[string]any)
	if shown := len(got["jira_issues"].([]map[string]any)); shown == 0 || shown == 50 || got["jira_issues_truncated"] != true || len(got["jira_keys"].([]string)) != 50 {
		t.Fatalf("shown %d of 50, truncated %v", shown, got["jira_issues_truncated"])
	}
}
