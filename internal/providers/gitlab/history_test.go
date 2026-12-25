package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
)

func TestMergeRequestHistoryPagesAndForks(t *testing.T) {
	after := time.Date(2026, 1, 2, 3, 4, 5, 678e6, time.UTC)
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !strings.HasSuffix(r.URL.Path, "/projects/42/merge_requests") || q.Get("state") != "all" || q.Get("scope") != "all" || q.Get("order_by") != "updated_at" || q.Get("sort") != "asc" || q.Get("updated_after") != "2026-01-02T03:04:05.678Z" {
			t.Errorf("unexpected request %s", r.URL)
		}
		rows := []map[string]any{}
		count := 100
		if q.Get("page") == "2" {
			count = 1
		}
		for i := range count {
			rows = append(rows, map[string]any{"iid": i + 1, "source_project_id": 99, "target_project_id": 42, "state": "merged", "description": "RCP-Feature: F", "squash_commit_sha": "squash", "sha": "head", "updated_at": after})
		}
		_ = json.NewEncoder(w).Encode(rows)
	})
	items, more, err := p.ListUpdatedPullRequests(context.Background(), c, "42", after, 1)
	if err != nil || !more || len(items) != 100 {
		t.Fatalf("items=%d more=%v err=%v", len(items), more, err)
	}
	if items[0].State != "merged" || items[0].MergeSHA != "squash" || items[0].Description != "RCP-Feature: F" {
		t.Fatalf("%+v", items[0])
	}
	if items, more, err = p.ListUpdatedPullRequests(context.Background(), c, "42", after, 2); err != nil || more || len(items) != 1 {
		t.Fatalf("items=%d more=%v err=%v", len(items), more, err)
	}
}

func TestMergeRequestCommitsAreBounded(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		rows := []map[string]any{}
		for i := range 100 {
			rows = append(rows, map[string]any{"id": fmt.Sprintf("%s-%d", r.URL.Query().Get("page"), i), "message": "m"})
		}
		_ = json.NewEncoder(w).Encode(rows)
	})
	commits, err := p.PullRequestCommits(context.Background(), c, "42", 7)
	if err != nil || len(commits) != 2000 || commits[249].Message != "m" || commits[250].Message != "" || commits[1999].SHA != "20-99" {
		t.Fatalf("commits=%d err=%v", len(commits), err)
	}
}

func TestRateLimitCarriesRetryAfter(t *testing.T) {
	header := "7"
	c, p := fixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", header)
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, _, err := p.ListUpdatedPullRequests(context.Background(), c, "42", time.Now(), 1)
	var limited *delivery.RateLimitError
	var api *APIError
	if !errors.As(err, &limited) || limited.RetryAfter != 7*time.Second || !errors.As(err, &api) || api.Status != 429 {
		t.Fatalf("%#v", err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{"": time.Minute, "junk": time.Minute, "0": time.Second, "86400": 15 * time.Minute, now.Add(90 * time.Second).Format(http.TimeFormat): 90 * time.Second, now.Add(-time.Hour).Format(http.TimeFormat): time.Second} {
		if got := retryAfter(value, now); got != want {
			t.Fatalf("%q: got %s want %s", value, got, want)
		}
	}
}

func TestBaseCommitRequests(t *testing.T) {
	sha := strings.Repeat("a", 40)
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case strings.HasSuffix(r.URL.Path, "/repository/commits/"+sha):
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/repository/commits/gone"):
			w.WriteHeader(http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/repository/commits/broken"):
			w.WriteHeader(http.StatusBadGateway)
		case q.Get("ref_name") == "old..new" && q.Get("since") == "", q.Get("ref_name") == "new" && q.Get("since") == "2026-01-02T03:04:05Z":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": sha, "message": "m", "author_name": "dev", "committed_date": "2026-01-03T00:00:00Z"}})
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	since := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, from := range []string{"", "old"} {
		commits, more, err := p.ListCommits(context.Background(), c, "42", from, "new", since, 1)
		if err != nil || more || len(commits) != 1 || commits[0].SHA != sha || commits[0].CommittedAt.IsZero() {
			t.Fatalf("%+v %v %v", commits, more, err)
		}
	}
	if ok, err := p.CommitExists(context.Background(), c, "42", sha); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := p.CommitExists(context.Background(), c, "42", "gone"); err != nil || ok {
		t.Fatal(ok, err)
	}
	if _, err := p.CommitExists(context.Background(), c, "42", "broken"); err == nil {
		t.Fatal("a provider error was taken for a missing commit")
	}
}
