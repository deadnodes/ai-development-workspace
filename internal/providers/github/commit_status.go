package github

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"releasecontrol/internal/delivery"
)

var _ delivery.CommitStatusObserver = (*Provider)(nil)

type statusEntry struct {
	item   delivery.CommitStatusItem
	at     time.Time
	id     int64
	source string
}

func checkState(status, conclusion string) string {
	switch status {
	case "queued", "waiting", "requested", "pending":
		return "pending"
	case "in_progress":
		return "running"
	case "completed":
		switch conclusion {
		case "success", "neutral":
			return "passed"
		case "failure", "timed_out", "action_required", "startup_failure":
			return "failed"
		case "cancelled":
			return "canceled"
		case "skipped":
			return "skipped"
		}
	}
	return "unknown"
}

func commitState(state string) string {
	switch state {
	case "success":
		return "passed"
	case "failure", "error":
		return "failed"
	case "pending":
		return "pending"
	default:
		return "unknown"
	}
}

func noStatusAccess(err error) bool {
	var limited *delivery.RateLimitError
	if errors.As(err, &limited) {
		return false
	}
	var api *APIError
	return errors.As(err, &api) && (api.Status == 403 || api.Status == 404)
}

func (p *Provider) CommitStatus(ctx context.Context, c delivery.Connection, repository, sha string) (delivery.CommitStatusSummary, error) {
	out := delivery.CommitStatusSummary{SHA: sha, State: "unknown", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}
	if len(sha) != 40 || !fullSHA.MatchString(sha) {
		return out, errors.New("commit status requires exact 40-character SHA")
	}
	repo, err := p.repository(ctx, c, repository)
	if err != nil {
		return out, err
	}
	if _, err = p.token(ctx, c); err != nil {
		return out, err
	}
	ctx = delivery.WithCachedAuthentication(ctx)
	var checks struct {
		Total int `json:"total_count"`
		Runs  []struct {
			ID         int64     `json:"id"`
			Name       string    `json:"name"`
			Status     string    `json:"status"`
			Conclusion string    `json:"conclusion"`
			URL        string    `json:"html_url"`
			Started    time.Time `json:"started_at"`
			Completed  time.Time `json:"completed_at"`
			Created    time.Time `json:"created_at"`
			Updated    time.Time `json:"updated_at"`
		} `json:"check_runs"`
	}
	path := fmt.Sprintf("/repos/%s/commits/%s", repo, sha)
	checkErr := p.request(ctx, c, "GET", path+"/check-runs?per_page=50", nil, &checks)
	if checkErr != nil && !noStatusAccess(checkErr) {
		return out, checkErr
	}
	var statuses struct {
		Total int `json:"total_count"`
		Rows  []struct {
			ID      int64     `json:"id"`
			Name    string    `json:"context"`
			State   string    `json:"state"`
			URL     string    `json:"target_url"`
			Updated time.Time `json:"updated_at"`
			Created time.Time `json:"created_at"`
		} `json:"statuses"`
	}
	statusErr := p.request(ctx, c, "GET", path+"/status?per_page=50", nil, &statuses)
	if statusErr != nil && !noStatusAccess(statusErr) {
		return out, statusErr
	}
	if (checkErr != nil || statusErr != nil) && len(checks.Runs) == 0 && len(statuses.Rows) == 0 {
		return out, delivery.ErrNoStatusData
	}
	incomplete := checkErr != nil || statusErr != nil || checks.Total > len(checks.Runs) || statuses.Total > len(statuses.Rows) || len(checks.Runs) > 50 || len(statuses.Rows) > 50
	if len(checks.Runs) > 50 {
		checks.Runs = checks.Runs[:50]
	}
	if len(statuses.Rows) > 50 {
		statuses.Rows = statuses.Rows[:50]
	}
	latest := map[string]statusEntry{}
	add := func(name string, item delivery.CommitStatusItem, at time.Time, id int64, source string) {
		old, ok := latest[name]
		if !ok || source == old.source && (id > old.id || id == old.id && at.After(old.at)) || source != old.source && (at.After(old.at) || at.Equal(old.at) && id > old.id) {
			latest[name] = statusEntry{item: item, at: at, id: id, source: source}
		}
	}
	for _, run := range checks.Runs {
		at := run.Updated
		if at.IsZero() {
			at = run.Created
		}
		if at.IsZero() {
			at = run.Completed
		}
		if at.IsZero() {
			at = run.Started
		}
		add(run.Name, delivery.CommitStatusItem{Name: run.Name, Status: checkState(run.Status, run.Conclusion), URL: run.URL}, at, run.ID, "check")
	}
	for _, status := range statuses.Rows {
		at := status.Updated
		if at.IsZero() {
			at = status.Created
		}
		add(status.Name, delivery.CommitStatusItem{Name: status.Name, Status: commitState(status.State), URL: status.URL}, at, status.ID, "status")
	}
	names := make([]string, 0, len(latest))
	for name := range latest {
		names = append(names, name)
	}
	sort.Strings(names)
	states := make([]string, 0, len(names))
	for _, name := range names {
		item := latest[name].item
		states = append(states, item.Status)
		if len(out.Statuses) < 50 {
			out.Statuses = append(out.Statuses, item)
		}
	}
	out.State = delivery.AggregateStatus(states)
	if incomplete && (out.State == "passed" || out.State == "skipped") {
		out.State = "unknown"
	}
	return out, nil
}
