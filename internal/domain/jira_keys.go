package domain

import (
	"fmt"
	"regexp"
	"strings"
)

var jiraKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}-[1-9][0-9]{0,9}$`)

// NormalizeJiraKeys validates and canonicalizes Jira issue keys while preserving their order.
func NormalizeJiraKeys(keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	if len(keys) > 50 {
		return nil, fmt.Errorf("too many Jira keys (%d); maximum is 50", len(keys))
	}
	out := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, value := range keys {
		key := strings.ToUpper(strings.TrimSpace(value))
		if !jiraKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("invalid Jira key %q; give an issue key such as PROJ-123, not a link", value)
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
