package application

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"releasecontrol/internal/domain"
)

// mergeJiraIssues applies supplied issue details by key and adds unknown keys.
// Agent values remain agent-owned unless explicitly handed over.
func mergeJiraIssues(raw any, keys []string, current []domain.JiraIssue, now time.Time) ([]string, []domain.JiraIssue, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, nil, invalid("jira_issues must be a list of issue objects")
	}
	var inputs []domain.JiraIssueInput
	if err := decodeStrict(b, &inputs); err != nil {
		return nil, nil, err
	}
	if inputs == nil {
		return nil, nil, invalid("jira_issues must be a list")
	}
	for i := range inputs {
		inputs[i].Key = strings.ToUpper(strings.TrimSpace(inputs[i].Key))
		if inputs[i].Key == "" {
			return nil, nil, invalid("jira_issues[%d].key is required", i)
		}
		if inputs[i].Title != nil {
			*inputs[i].Title = strings.TrimSpace(*inputs[i].Title)
			if len([]rune(*inputs[i].Title)) > 500 {
				return nil, nil, invalid("jira_issues[%d].title must be at most 500 characters", i)
			}
		}
		if inputs[i].Role != nil && *inputs[i].Role != "" && !slices.Contains([]string{"idea", "part", "fix", "test"}, *inputs[i].Role) {
			return nil, nil, invalid("jira_issues[%d].role must be idea, part, fix or test", i)
		}
		if inputs[i].Status != nil {
			*inputs[i].Status = strings.TrimSpace(*inputs[i].Status)
			if len([]rune(*inputs[i].Status)) > 100 {
				return nil, nil, invalid("jira_issues[%d].status must be at most 100 characters", i)
			}
		}
		for _, source := range []*string{inputs[i].TitleSource, inputs[i].StatusSource} {
			if source != nil && *source != "jira" {
				return nil, nil, invalid("jira_issues[%d] source must be jira", i)
			}
		}
		if inputs[i].Title != nil && inputs[i].TitleSource != nil || inputs[i].Status != nil && inputs[i].StatusSource != nil {
			return nil, nil, invalid("jira_issues[%d] cannot supply a value and its source together", i)
		}
		keys = append(keys, inputs[i].Key)
	}
	keys, err = domain.NormalizeJiraKeys(keys)
	if err != nil {
		return nil, nil, invalid("%v", err)
	}
	byKey := make(map[string]domain.JiraIssue, len(current)+len(inputs))
	for _, issue := range current {
		byKey[issue.Key] = issue
	}
	for _, in := range inputs {
		issue := byKey[in.Key]
		issue.Key = in.Key
		readSoon := false
		if in.Title != nil {
			if *in.Title == "" && issue.Title != "" {
				readSoon = true
			}
			issue.Title = *in.Title
			issue.TitleSource = ""
		}
		if in.TitleSource != nil {
			readSoon = true
			if issue.Title != "" {
				issue.TitleSource = "jira"
			} else {
				issue.TitleSource = ""
			}
		}
		if in.Role != nil {
			issue.Role = *in.Role
		}
		if in.Status != nil {
			if *in.Status == "" && issue.Status != "" {
				readSoon = true
			}
			issue.Status = *in.Status
			issue.StatusSource = ""
			issue.StatusCategory = ""
			if issue.Status == "" {
				issue.StatusAt = nil
			} else {
				at := now.UTC()
				issue.StatusAt = &at
			}
		}
		if in.StatusSource != nil {
			readSoon = true
			if issue.Status != "" {
				issue.StatusSource = "jira"
			} else {
				issue.StatusSource = ""
			}
		}
		if readSoon || issue.Title != "" && issue.Status != "" && issue.TitleSource == "" && issue.StatusSource == "" {
			issue.ReadAt = nil
			issue.ReadError = ""
		}
		byKey[in.Key] = issue
	}
	merged := make([]domain.JiraIssue, 0, len(byKey))
	for _, issue := range byKey {
		merged = append(merged, issue)
	}
	return keys, jiraIssuesInKeyOrder(keys, merged), nil
}

// jiraIssuesInKeyOrder keeps the details of the given keys only, in their
// order. A key without details has no entry.
func jiraIssuesInKeyOrder(keys []string, issues []domain.JiraIssue) []domain.JiraIssue {
	byKey := make(map[string]domain.JiraIssue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	var out []domain.JiraIssue
	for _, key := range keys {
		if issue := byKey[key]; issue.Title != "" || issue.Role != "" || issue.Status != "" || issue.ReadError != "" || issue.ReadAt != nil {
			out = append(out, issue)
		}
	}
	return out
}
