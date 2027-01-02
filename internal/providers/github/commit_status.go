package github

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"releasecontrol/internal/delivery"
)

var _ delivery.CommitStatusObserver = (*Provider)(nil)

type statusEntry struct {
	item  delivery.CommitStatusItem
	id    int64
	suite int64
}

func (e statusEntry) open() bool { return e.item.Status == "pending" || e.item.Status == "running" }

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
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			URL        string `json:"html_url"`
			Suite      struct {
				ID int64 `json:"id"`
			} `json:"check_suite"`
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
			ID    int64  `json:"id"`
			Name  string `json:"context"`
			State string `json:"state"`
			URL   string `json:"target_url"`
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
	// A name repeats in other workflows and in commit statuses. Those results are
	// independent: only a rerun in the same check suite replaces an older one.
	latest := map[string]statusEntry{}
	add := func(key string, entry statusEntry) {
		if old, ok := latest[key]; !ok || entry.id > old.id {
			latest[key] = entry
		}
	}
	for _, run := range checks.Runs {
		item := delivery.CommitStatusItem{Name: run.Name, Status: checkState(run.Status, run.Conclusion), URL: run.URL}
		add(fmt.Sprintf("check/%d/%s", run.Suite.ID, run.Name), statusEntry{item: item, id: run.ID, suite: run.Suite.ID})
	}
	for _, status := range statuses.Rows {
		item := delivery.CommitStatusItem{Name: status.Name, Status: commitState(status.State), URL: status.URL}
		add("status/"+status.Name, statusEntry{item: item, id: status.ID})
	}
	entries := make([]statusEntry, 0, len(latest))
	for _, entry := range latest {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		// Unfinished checks come first: the limit below must not cut them off.
		if a.open() != b.open() {
			return a.open()
		}
		if a.item.Name != b.item.Name {
			return a.item.Name < b.item.Name
		}
		if a.suite != b.suite {
			return a.suite < b.suite
		}
		return a.id < b.id
	})
	states := make([]string, 0, len(entries))
	for _, entry := range entries {
		states = append(states, entry.item.Status)
		if len(out.Statuses) < 50 {
			out.Statuses = append(out.Statuses, entry.item)
		}
	}
	out.State = delivery.AggregateStatus(states)
	// A check that was not read can still outrank these states, but never a failure.
	if incomplete && (out.State == "passed" || out.State == "skipped" || out.State == "canceled") {
		out.State = "unknown"
	}
	return out, nil
}
