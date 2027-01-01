package github

import (
	"context"
	"errors"
	"net/http"
	"sort"

	"releasecontrol/internal/delivery"
)

const maxCommitStatuses = 50

// CommitStatus reads the latest check runs and commit statuses of one commit.
// Without the permission for checks it answers ErrStatusUnavailable.
func (p *Provider) CommitStatus(ctx context.Context, c delivery.Connection, repository, sha string) (delivery.CommitStatusSummary, error) {
	out := delivery.CommitStatusSummary{SHA: sha, Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}
	if !checkSHA.MatchString(sha) {
		return out, errors.New("invalid GitHub commit SHA")
	}
	repo, err := p.repository(ctx, c, repository)
	if err != nil {
		return out, err
	}
	var checks struct {
		Total int `json:"total_count"`
		Runs  []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			URL        string `json:"html_url"`
		} `json:"check_runs"`
	}
	base := "/repos/" + repo + "/commits/" + sha
	if err := p.request(ctx, c, "GET", base+"/check-runs?filter=latest&per_page=100", nil, &checks); err != nil {
		if unreadable(err) {
			return out, delivery.ErrStatusUnavailable
		}
		return out, err
	}
	var combined struct {
		Total    int `json:"total_count"`
		Statuses []struct {
			Context string `json:"context"`
			State   string `json:"state"`
			URL     string `json:"target_url"`
		} `json:"statuses"`
	}
	// An App may read checks and not commit statuses; then checks stand alone.
	if err := p.request(ctx, c, "GET", base+"/status?per_page=100", nil, &combined); err != nil {
		if !unreadable(err) {
			return out, err
		}
		if len(checks.Runs) == 0 {
			return out, delivery.ErrStatusUnavailable
		}
	}
	states := []string{}
	for _, run := range checks.Runs {
		state := run.Status
		if state == "completed" {
			state = run.Conclusion
		}
		out.Statuses = append(out.Statuses, delivery.CommitStatusItem{Name: run.Name, Status: normalizeStatus(state), URL: run.URL})
	}
	for _, status := range combined.Statuses {
		out.Statuses = append(out.Statuses, delivery.CommitStatusItem{Name: status.Context, Status: normalizeStatus(status.State), URL: status.URL})
	}
	for _, item := range out.Statuses {
		states = append(states, item.Status)
	}
	if checks.Total > len(checks.Runs) || combined.Total > len(combined.Statuses) {
		states = append(states, "unknown") // what was not read must not pass
	}
	out.State = delivery.AggregateStatus(states)
	sort.SliceStable(out.Statuses, func(i, j int) bool {
		a, b := out.Statuses[i], out.Statuses[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.URL < b.URL
	})
	if len(out.Statuses) > maxCommitStatuses {
		out.Statuses = out.Statuses[:maxCommitStatuses]
	}
	return out, nil
}

func unreadable(err error) bool {
	var limited *delivery.RateLimitError
	var api *APIError
	return !errors.As(err, &limited) && errors.As(err, &api) && (api.Status == http.StatusForbidden || api.Status == http.StatusNotFound)
}

func normalizeStatus(state string) string {
	switch state {
	case "success", "neutral":
		return "passed"
	case "failure", "error", "timed_out", "action_required", "startup_failure":
		return "failed"
	case "in_progress":
		return "running"
	case "queued", "pending", "requested", "waiting":
		return "pending"
	case "cancelled":
		return "canceled"
	case "skipped":
		return "skipped"
	}
	return "unknown"
}
