package github

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
)

func TestCommitStatusReadsChecksAndStatuses(t *testing.T) {
	sha := strings.Repeat("a", 40)
	run := func(name, status, conclusion string) map[string]any {
		return map[string]any{"name": name, "status": status, "conclusion": conclusion}
	}
	ok := map[string]any{"total_count": 1, "check_runs": []any{run("test", "completed", "success")}}
	for _, tc := range []struct {
		name             string
		checks, statuses any
		code, statusCode int
		header           [2]string
		state            string
		err              error
		wait             time.Duration
	}{
		{name: "both pass", checks: ok, statuses: map[string]any{"total_count": 1, "statuses": []any{map[string]any{"context": "ci", "state": "success"}}}, state: "passed"},
		{name: "a status fails", checks: ok, statuses: map[string]any{"total_count": 1, "statuses": []any{map[string]any{"context": "ci", "state": "error"}}}, state: "failed"},
		{name: "a check runs", checks: map[string]any{"total_count": 1, "check_runs": []any{run("test", "in_progress", "")}}, state: "running"},
		{name: "unread checks do not pass", checks: map[string]any{"total_count": 101, "check_runs": []any{run("test", "completed", "success")}}, state: "unknown"},
		{name: "statuses not permitted", checks: ok, statusCode: 403, state: "passed"},
		{name: "checks not permitted", code: 403, err: delivery.ErrStatusUnavailable},
		{name: "checks not found", code: 404, err: delivery.ErrStatusUnavailable},
		{name: "secondary limit", code: 403, header: [2]string{"Retry-After", "120"}, wait: 2 * time.Minute},
		{name: "primary limit", code: 403, header: [2]string{"X-RateLimit-Remaining", "0"}, wait: time.Minute},
		{name: "too many requests", code: 429, header: [2]string{"Retry-After", "86400"}, wait: 15 * time.Minute},
		{name: "limit on statuses", checks: ok, statusCode: 429, wait: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, c, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				body, code := tc.checks, tc.code
				switch r.URL.Path {
				case "/repos/acme/app/commits/" + sha + "/check-runs":
				case "/repos/acme/app/commits/" + sha + "/status":
					body, code = tc.statuses, tc.statusCode
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
				if tc.header[0] != "" {
					w.Header().Set(tc.header[0], tc.header[1])
				}
				if code != 0 {
					w.WriteHeader(code)
					return
				}
				if body == nil {
					body = map[string]any{}
				}
				jsonOut(w, body)
			})
			got, err := p.CommitStatus(context.Background(), c, "acme/app", sha)
			if tc.wait != 0 {
				var limited *delivery.RateLimitError
				if !errors.As(err, &limited) || limited.RetryAfter != tc.wait || !errors.Is(err, ErrUnauthorized) && tc.code == 403 {
					t.Fatalf("rate limit: %#v", err)
				}
				return
			}
			if !errors.Is(err, tc.err) || got.State != tc.state || tc.err == nil && len(got.Statuses) == 0 {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
