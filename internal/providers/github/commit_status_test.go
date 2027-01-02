package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
)

type statusTransport func(*http.Request) (*http.Response, error)

func (f statusTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func statusFixture(t *testing.T, handler func(http.ResponseWriter, *http.Request)) (*Provider, delivery.Connection) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCP_STATUS_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})))
	t.Setenv("RCP_GITHUB_API_URL", "https://host.example")
	client := &http.Client{Transport: statusTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if strings.Contains(r.URL.Path, "/access_tokens") {
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "test-token-" + strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens"), "expires_at": time.Now().Add(time.Hour)})
		} else {
			handler(w, r)
		}
		return w.Result(), nil
	})}
	return NewWithClient(client), delivery.Connection{AppID: 1, InstallationID: 2, PrivateKeyRef: "env:RCP_STATUS_KEY", APIURL: "https://host.example", Owner: "owner"}
}

func TestCheckConclusions(t *testing.T) {
	for _, tc := range []struct{ status, conclusion, want string }{
		{"queued", "", "pending"}, {"waiting", "", "pending"}, {"requested", "", "pending"}, {"pending", "", "pending"},
		{"in_progress", "", "running"}, {"completed", "success", "passed"}, {"completed", "neutral", "passed"},
		{"completed", "failure", "failed"}, {"completed", "timed_out", "failed"}, {"completed", "action_required", "failed"},
		{"completed", "startup_failure", "failed"}, {"completed", "cancelled", "canceled"}, {"completed", "skipped", "skipped"},
		{"completed", "stale", "unknown"}, {"unexpected", "", "unknown"},
	} {
		if got := checkState(tc.status, tc.conclusion); got != tc.want {
			t.Errorf("%s/%s: %s, want %s", tc.status, tc.conclusion, got, tc.want)
		}
	}
}

func TestCommitStatusBoundedAndIncomplete(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name                         string
		checkCode, statusCode, total int
		want                         string
		noData                       bool
	}{
		{"mixed", 200, 200, 2, "failed", false},
		{"newer queued", 200, 200, 2, "pending", false},
		{"one denied", 403, 200, 0, "unknown", false},
		{"failure seen with denial", 200, 403, 2, "failed", false},
		{"both denied", 403, 403, 0, "", true},
		{"denied and empty", 403, 200, 0, "", true},
		{"more runs", 200, 200, 3, "unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			p, c := statusFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Query().Get("per_page") != "50" {
					t.Errorf("unbounded request: %s", r.URL)
				}
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					if tc.checkCode != 200 {
						w.WriteHeader(tc.checkCode)
						return
					}
					conclusion, runState := "failure", "completed"
					if tc.name == "more runs" {
						conclusion = "success"
					}
					if tc.name == "newer queued" {
						conclusion, runState = "", "queued"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": tc.total, "check_runs": []any{
						map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": "success", "completed_at": "2026-01-01T00:00:00Z"},
						map[string]any{"id": 2, "name": "build", "status": runState, "conclusion": conclusion},
					}})
				case strings.HasSuffix(r.URL.Path, "/status"):
					if tc.statusCode != 200 {
						w.WriteHeader(tc.statusCode)
						return
					}
					rows := []any{}
					if tc.name != "denied and empty" {
						rows = append(rows, map[string]any{"id": 3, "context": "lint", "state": "success", "updated_at": "2026-01-01T00:00:00Z"})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(rows), "statuses": rows})
				default:
					t.Errorf("unexpected endpoint %s", r.URL)
					w.WriteHeader(404)
				}
			})
			got, err := p.CommitStatus(context.Background(), c, "owner/repo", sha)
			if tc.noData {
				if !errors.Is(err, delivery.ErrNoStatusData) {
					t.Fatalf("error: %v", err)
				}
				return
			}
			if err != nil || got.State != tc.want || calls != 2 || len(got.Pipelines) != 0 {
				t.Fatalf("state=%+v calls=%d err=%v", got, calls, err)
			}
			if tc.name == "mixed" && (len(got.Statuses) != 2 || got.Statuses[0].Name != "build" || got.Statuses[0].Status != "failed" || got.Statuses[1].Name != "lint") {
				t.Fatalf("statuses: %+v", got.Statuses)
			}
		})
	}
}

func TestCommitStatusResolvesRepositoryID(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, code := range []int{200, 403, 404} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			calls := 0
			p, c := statusFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/repositories/42" {
					if code == 200 && strings.HasPrefix(r.URL.Path, "/repos/owner/renamed/commits/") {
						_ = json.NewEncoder(w).Encode(map[string]any{})
						return
					}
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				w.WriteHeader(code)
				if code == 200 {
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "owner/renamed"})
				}
			})
			_, err := p.CommitStatus(context.Background(), c, "42", sha)
			if code == 200 && (err != nil || calls != 3) {
				t.Fatalf("resolved repository: calls=%d err=%v", calls, err)
			}
			if code != 200 {
				var api *APIError
				if !errors.As(err, &api) || api.Status != code || calls != 1 {
					t.Fatalf("repository lookup: calls=%d err=%v", calls, err)
				}
			}
		})
	}
}

func TestCommitStatusTokenDenialIsNotNoData(t *testing.T) {
	p, c := statusFixture(t, func(http.ResponseWriter, *http.Request) {})
	calls := 0
	p.client.Transport = statusTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/app/installations/2/access_tokens" {
			t.Errorf("unexpected request after token denial: %s", r.URL.Path)
		}
		w := httptest.NewRecorder()
		w.WriteHeader(http.StatusForbidden)
		return w.Result(), nil
	})
	_, err := p.CommitStatus(context.Background(), c, "owner/repo", strings.Repeat("a", 40))
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusForbidden || errors.Is(err, delivery.ErrNoStatusData) || calls != 1 {
		t.Fatalf("token denial: calls=%d err=%v", calls, err)
	}
}

func TestGitHubRateLimitPausesInstallation(t *testing.T) {
	for _, code := range []int{403, 429} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			calls := map[int64]int{}
			clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			p, c := statusFixture(t, func(w http.ResponseWriter, r *http.Request) {
				installation := int64(2)
				if strings.HasSuffix(r.Header.Get("Authorization"), "-3") {
					installation = 3
				}
				calls[installation]++
				if installation == 2 && calls[installation] == 1 {
					if code == 403 {
						w.Header().Set("X-RateLimit-Remaining", "0")
					}
					w.Header().Set("Retry-After", "5")
					w.WriteHeader(code)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"repositories": []any{}})
			})
			p.now = func() time.Time { return clock }
			_, err := p.DiscoverRepositories(context.Background(), c)
			var limited *delivery.RateLimitError
			var api *APIError
			if !errors.As(err, &limited) || !errors.As(err, &api) || api.Status != code || limited.RetryAfter != 5*time.Second {
				t.Fatalf("rate error: %v", err)
			}
			_, err = p.DiscoverRepositories(context.Background(), c)
			if !errors.As(err, &limited) || limited.RetryAfter != 5*time.Second || calls[c.InstallationID] != 1 {
				t.Fatalf("pause: calls=%d err=%v", calls[c.InstallationID], err)
			}
			clock = clock.Add(2 * time.Second)
			_, err = p.DiscoverRepositories(context.Background(), c)
			if !errors.As(err, &limited) || limited.RetryAfter != 3*time.Second || calls[c.InstallationID] != 1 {
				t.Fatalf("remaining pause: calls=%d err=%v", calls[c.InstallationID], err)
			}
			other := c
			other.InstallationID = 3
			if _, err := p.DiscoverRepositories(context.Background(), other); err != nil {
				t.Fatalf("another installation paused: %v", err)
			}
			clock = clock.Add(3 * time.Second)
			if _, err := p.DiscoverRepositories(context.Background(), c); err != nil || calls[c.InstallationID] != 2 {
				t.Fatalf("resume: calls=%d err=%v", calls[c.InstallationID], err)
			}
		})
	}
}

func TestPlain403IsNotRateLimit(t *testing.T) {
	calls := 0
	p, c := statusFixture(t, func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(403) })
	for range 2 {
		_, err := p.DiscoverRepositories(context.Background(), c)
		var api *APIError
		var limited *delivery.RateLimitError
		if !errors.As(err, &api) || api.Status != 403 || errors.As(err, &limited) {
			t.Fatalf("plain 403: %v", err)
		}
	}
	if calls != 2 {
		t.Fatalf("plain 403 paused requests: %d", calls)
	}
}

func TestTokenRateLimitPausesBeforeAuthentication(t *testing.T) {
	p, c := statusFixture(t, func(http.ResponseWriter, *http.Request) {})
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return clock }
	calls := 0
	p.client.Transport = statusTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
		} else if strings.Contains(r.URL.Path, "/access_tokens") {
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "test", "expires_at": time.Now().Add(time.Hour)})
		} else {
			_ = json.NewEncoder(w).Encode(map[string]any{"repositories": []any{}})
		}
		return w.Result(), nil
	})
	for range 2 {
		_, err := p.DiscoverRepositories(context.Background(), c)
		var limited *delivery.RateLimitError
		if !errors.As(err, &limited) {
			t.Fatalf("token rate limit: %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("paused token retried: %d", calls)
	}
	clock = clock.Add(3 * time.Second)
	if _, err := p.DiscoverRepositories(context.Background(), c); err != nil || calls != 3 {
		t.Fatalf("token retry: calls=%d err=%v", calls, err)
	}
}

func TestPullRequestNullPeopleAndBody(t *testing.T) {
	p, c := statusFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/owner/repo/pulls/1" {
			t.Errorf("unexpected path %s", r.URL)
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 1, "state": "open", "draft": true, "user": nil, "merged_by": nil, "body": nil, "head": map[string]any{"ref": "work", "sha": strings.Repeat("a", 40)}, "base": map[string]any{"ref": "main"}})
	})
	pr, err := p.ObservePullRequest(context.Background(), c, "owner/repo", 1)
	if err != nil || pr.State != "DRAFT" || !pr.Draft || pr.ApprovalState != "unknown" || pr.Author != "" || pr.MergedBy != "" || pr.Description != "" {
		t.Fatalf("null pull request: %+v %v", pr, err)
	}
}

func TestShorterRateLimitKeepsLongerPause(t *testing.T) {
	p := NewWithClient(&http.Client{})
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return clock }
	for _, seconds := range []string{"60", "1"} {
		_ = p.rateLimit("installation", http.Header{"Retry-After": {seconds}}, &APIError{Status: 429})
	}
	clock = clock.Add(30 * time.Second)
	var limited *delivery.RateLimitError
	if err := p.paused("installation"); !errors.As(err, &limited) || limited.RetryAfter != 30*time.Second {
		t.Fatalf("pause was shortened: %v", err)
	}
}

func TestCommitStatusKeepsEqualNamesApart(t *testing.T) {
	run := func(id, suite int, conclusion string) map[string]any {
		return map[string]any{"id": id, "name": "build", "status": "completed", "conclusion": conclusion, "check_suite": map[string]any{"id": suite}}
	}
	for _, tc := range []struct {
		name     string
		runs     []any
		statuses []any
		want     string
		items    int
	}{
		{"status does not hide a failed check", []any{run(1, 1, "failure")}, []any{map[string]any{"id": 9, "context": "build", "state": "success"}}, "failed", 2},
		{"another workflow does not hide a failed check", []any{run(1, 1, "failure"), run(2, 2, "success")}, []any{}, "failed", 2},
		{"a rerun replaces the old result", []any{run(1, 1, "failure"), run(2, 1, "success")}, []any{}, "passed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, c := statusFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/check-runs") {
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(tc.runs), "check_runs": tc.runs})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(tc.statuses), "statuses": tc.statuses})
			})
			got, err := p.CommitStatus(context.Background(), c, "owner/repo", strings.Repeat("a", 40))
			if err != nil || got.State != tc.want || len(got.Statuses) != tc.items {
				t.Fatalf("summary=%+v err=%v", got, err)
			}
		})
	}
}

func TestCommitStatusLimitKeepsUnfinishedChecks(t *testing.T) {
	runs := []any{}
	for id := 1; id <= 50; id++ {
		runs = append(runs, map[string]any{"id": id, "name": fmt.Sprintf("check-%02d", id), "status": "completed", "conclusion": "failure"})
	}
	p, c := statusFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "statuses": []any{map[string]any{"id": 99, "context": "zzz", "state": "pending"}}})
	})
	got, err := p.CommitStatus(context.Background(), c, "owner/repo", strings.Repeat("a", 40))
	if err != nil || got.State != "failed" || len(got.Statuses) != 50 || got.Statuses[0].Name != "zzz" {
		t.Fatalf("state=%s items=%d first=%+v err=%v", got.State, len(got.Statuses), got.Statuses[0], err)
	}
}

func TestIncompleteCommitStatusKeepsOnlyFailure(t *testing.T) {
	for conclusion, want := range map[string]string{"success": "unknown", "cancelled": "unknown", "failure": "failed"} {
		p, c := statusFixture(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/check-runs") {
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "check_runs": []any{map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": conclusion}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "statuses": []any{}})
		})
		got, err := p.CommitStatus(context.Background(), c, "owner/repo", strings.Repeat("a", 40))
		if err != nil || got.State != want {
			t.Fatalf("%s: state=%s want=%s err=%v", conclusion, got.State, want, err)
		}
	}
}
