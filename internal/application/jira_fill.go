package application

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/providers/jira"
)

const missingJiraIssue = "Jira did not return this issue: unknown key, moved to another project, or no access"

func jiraWants(issue domain.JiraIssue) bool {
	return issue.Title == "" || issue.Status == "" || issue.TitleSource == "jira" || issue.StatusSource == "jira"
}

func jiraDue(f domain.Feature, issue domain.JiraIssue, now time.Time) bool {
	if f.Status == "archived" || !jiraWants(issue) {
		return false
	}
	if issue.ReadAt == nil {
		return true
	}
	if f.Status == "completed" {
		return issue.ReadError != "" && !now.Before(issue.ReadAt.Add(24*time.Hour))
	}
	return !now.Before(issue.ReadAt.Add(time.Hour))
}

func jiraIssueForKey(f domain.Feature, key string) domain.JiraIssue {
	for _, issue := range f.JiraIssues {
		if issue.Key == key {
			return issue
		}
	}
	return domain.JiraIssue{Key: key}
}

func jiraCut(value string, n int) string {
	r := []rune(strings.TrimSpace(value))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

func jiraCategory(value string) string {
	switch value {
	case "new", "indeterminate", "done":
		return value
	}
	return ""
}

// ReadJiraIssues fills missing Jira titles and statuses, and refreshes the ones RCP
// filled itself, for at most 100 issues of the given Products.
// allowed is asked again when the answer is saved: a Product may lose the plugin or
// the connection while Jira answers.
// A reader error changes nothing, so the caller must wait before the next call.
func (s *Service) ReadJiraIssues(ctx context.Context, reader jira.Reader, productIDs []string, allowed func(st *domain.State, productID string) bool, now time.Time) error {
	products := make(map[string]bool, len(productIDs))
	for _, id := range productIDs {
		products[id] = true
	}
	type dueKey struct {
		key string
		at  *time.Time
	}
	due := map[string]dueKey{}
	err := s.view(ctx, func(st *domain.State) error {
		for _, f := range st.Features {
			if !products[f.ProductID] || f.Status == "archived" {
				continue
			}
			for _, key := range f.JiraKeys {
				issue := jiraIssueForKey(f, key)
				if !jiraDue(f, issue, now) {
					continue
				}
				prior, ok := due[key]
				if !ok || issue.ReadAt == nil || prior.at != nil && issue.ReadAt.Before(*prior.at) {
					due[key] = dueKey{key, issue.ReadAt}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	selected := make([]dueKey, 0, len(due))
	for _, item := range due {
		selected = append(selected, item)
	}
	sort.Slice(selected, func(i, j int) bool {
		a, b := selected[i], selected[j]
		if a.at == nil || b.at == nil {
			if a.at == nil && b.at == nil {
				return a.key < b.key
			}
			return a.at == nil
		}
		if a.at.Equal(*b.at) {
			return a.key < b.key
		}
		return a.at.Before(*b.at)
	})
	if len(selected) > 100 {
		selected = selected[:100]
	}
	if len(selected) == 0 {
		return nil
	}
	keys := make([]string, len(selected))
	for i, item := range selected {
		keys[i] = item.key
	}
	values, err := reader.ReadIssues(ctx, keys)
	if err != nil {
		return err
	}
	now = now.UTC()
	apply := func(st *domain.State) error {
		for id := range products {
			products[id] = allowed(st, id)
		}
		for fi := range st.Features {
			f := &st.Features[fi]
			if !products[f.ProductID] || f.Status == "archived" {
				continue
			}
			var changed []string
			cloned := false
			for _, key := range keys {
				if !slices.Contains(f.JiraKeys, key) {
					continue
				}
				old := jiraIssueForKey(*f, key)
				if !jiraDue(*f, old, now) {
					continue
				}
				if !cloned {
					f.JiraIssues = slices.Clone(f.JiraIssues)
					cloned = true
				}
				issue := old
				value, found := values[key]
				if found {
					if old.Title == "" || old.TitleSource == "jira" {
						if title := jiraCut(value.Title, 500); title != "" {
							issue.Title = title
							issue.TitleSource = "jira"
						}
					}
					if old.Status == "" || old.StatusSource == "jira" {
						if status := jiraCut(value.Status, 100); status != "" {
							issue.Status = status
							issue.StatusSource = "jira"
							issue.StatusCategory = jiraCategory(value.Category)
							issue.StatusAt = &now
						}
					}
					issue.ReadError = ""
				} else {
					issue.ReadError = missingJiraIssue
				}
				issue.ReadAt = &now
				if issue.Title != old.Title || issue.Status != old.Status || issue.StatusCategory != old.StatusCategory {
					changed = append(changed, key)
				}
				foundIndex := -1
				for i := range f.JiraIssues {
					if f.JiraIssues[i].Key == key {
						foundIndex = i
						break
					}
				}
				if foundIndex < 0 {
					f.JiraIssues = append(f.JiraIssues, issue)
				} else {
					f.JiraIssues[foundIndex] = issue
				}
			}
			if cloned {
				f.JiraIssues = jiraIssuesInKeyOrder(f.JiraKeys, f.JiraIssues)
			}
			if len(changed) > 0 {
				st.Events = append(st.Events, domain.Event{ID: id(), Action: "read_jira_issues", Actor: "system/jira", At: now, EntityID: f.ID, ProductID: f.ProductID, FeatureID: f.ID, Data: domain.Command{Action: "read_jira_issues", Actor: "system/jira", ProductID: f.ProductID, FeatureID: f.ID, Data: map[string]any{"keys": changed}}})
			}
		}
		return nil
	}
	if scoped, ok := s.store.(interface {
		UpdateScoped(context.Context, domain.StateMutationScope, func(*domain.State) error) error
	}); ok {
		return scoped.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"features"}, AppendCollections: []string{"events"}}, apply)
	}
	return s.store.Update(ctx, apply)
}
