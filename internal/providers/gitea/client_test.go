package gitea

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fake(t *testing.T, kind string, handler http.HandlerFunc) (*Provider, delivery.Connection) {
	t.Helper()
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("private-test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCP_SECRET_DIR", dir)
	httpClient := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "token private-test-token" {
			t.Errorf("unsafe request: %s %q", r.Method, r.Header.Get("Authorization"))
		}
		w := httptest.NewRecorder()
		handler(w, r)
		return w.Result(), nil
	})}
	return NewWithClient(httpClient), delivery.Connection{ProviderKind: kind, APIURL: "https://git.example/prefix", TokenRef: "file:" + token}
}

func answer(w http.ResponseWriter, total string, value any) {
	if total != "" {
		w.Header().Set("X-Total-Count", total)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func TestRepositoryLocatorCacheAndBranchEscaping(t *testing.T) {
	lookup := 0
	branchPath := ""
	p, c := fake(t, "forgejo", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/prefix/api/v1/repositories/42":
			lookup++
			answer(w, "", map[string]any{"id": 42, "full_name": "owner/repo"})
		case strings.HasPrefix(r.URL.Path, "/prefix/api/v1/repos/owner/repo/branches/"):
			branchPath = r.URL.EscapedPath()
			answer(w, "", map[string]any{"name": "feature/work", "commit": map[string]any{"id": strings.Repeat("a", 40)}})
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	})
	for range 2 {
		if _, err := p.ObserveBranch(context.Background(), c, "42", "feature/work"); err != nil {
			t.Fatal(err)
		}
	}
	if lookup != 1 || !strings.HasSuffix(branchPath, "/feature%2Fwork") {
		t.Fatalf("lookup=%d escaped=%q", lookup, branchPath)
	}
	p.repoMu.Lock()
	for key, value := range p.repos {
		value.until = time.Now().Add(-time.Second)
		p.repos[key] = value
	}
	p.repoMu.Unlock()
	if _, err := p.ObserveBranch(context.Background(), c, "42", "feature/work"); err != nil || lookup != 2 {
		t.Fatalf("expired cache: lookups=%d err=%v", lookup, err)
	}
	if _, err := p.ObserveBranch(context.Background(), c, "42", "other"); err == nil {
		t.Fatal("accepted the head of another branch")
	}
	if _, err := p.ObserveBranch(context.Background(), c, "owner/repo/extra", "x"); err == nil {
		t.Fatal("accepted invalid locator")
	}
}

func TestPagingUsesTotalNotShortPage(t *testing.T) {
	pages := 0
	p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) {
		pages++
		if r.URL.Query().Get("limit") != "50" {
			t.Errorf("limit %q", r.URL.Query().Get("limit"))
		}
		if r.URL.Query().Get("page") == "1" {
			answer(w, "2", []any{map[string]any{"id": 1, "full_name": "o/a"}})
		} else {
			answer(w, "2", []any{map[string]any{"id": 2, "full_name": "o/b"}})
		}
	})
	repos, err := p.DiscoverRepositories(context.Background(), c)
	if err != nil || len(repos) != 2 || pages != 2 {
		t.Fatalf("repos=%+v pages=%d err=%v", repos, pages, err)
	}
}

func TestNullListRowFails(t *testing.T) {
	p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) { answer(w, "1", []any{nil}) })
	if _, err := p.DiscoverRepositories(context.Background(), c); err == nil || !strings.Contains(err.Error(), "invalid list row") {
		t.Fatalf("null row error=%v", err)
	}
}

func TestNullListFails(t *testing.T) {
	p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) { answer(w, "", nil) })
	if _, err := p.DiscoverRepositories(context.Background(), c); err == nil || !strings.Contains(err.Error(), "invalid list response") {
		t.Fatalf("null list error=%v", err)
	}
}

func pull(number int, branch string, headID, baseID int64) map[string]any {
	return map[string]any{"number": number, "state": "open", "head": map[string]any{"ref": branch, "label": branch, "sha": "a", "repo_id": headID}, "base": map[string]any{"ref": "main", "repo_id": baseID}}
}

func TestPullRequestDeletedBranchForkAndAGit(t *testing.T) {
	p, c := fake(t, "forgejo", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prefix/api/v1/repos/o/r/pulls":
			good := pull(1, "feature", 42, 42)
			good["head"].(map[string]any)["ref"] = "refs/pull/1/head"
			fork := pull(2, "feature", -1, 42)
			agit := pull(3, "feature", 42, 42)
			agit["flow"] = 1
			answer(w, "4", []any{good, fork, pull(4, "feature", 99, 42), agit})
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	})
	prs, err := p.DiscoverBranchPullRequests(context.Background(), c, "o/r", "feature")
	if err != nil || len(prs) != 1 || prs[0].Head != "feature" {
		t.Fatalf("prs=%+v err=%v", prs, err)
	}
}

func TestOldServerHeadFilterFallsBackAndBoundsOpen(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(strconv.FormatBool(bound), func(t *testing.T) {
			openPages, filteredPages, closedPages := 0, 0, 0
			p, c := fake(t, "forgejo", func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				switch {
				case q.Get("head") != "":
					filteredPages++
					answer(w, "1", []any{pull(99, "other", 42, 42)})
				case q.Get("state") == "open":
					openPages++
					if bound || openPages == 1 {
						answer(w, "", []any{pull(openPages, "feature", 42, 42)})
					} else {
						answer(w, "", []any{})
					}
				case q.Get("state") == "closed":
					closedPages++
					answer(w, "1", []any{pull(1, "feature", 42, 42)})
				default:
					t.Errorf("unexpected %s", r.URL)
					http.NotFound(w, r)
				}
			})
			prs, err := p.DiscoverBranchPullRequests(context.Background(), c, "o/r", "feature")
			if bound {
				if err == nil || !strings.Contains(err.Error(), "pagination exceeded 20 pages") || closedPages != 0 {
					t.Fatalf("bound: prs=%v closed=%d err=%v", prs, closedPages, err)
				}
			} else if err != nil || len(prs) != 1 || openPages != 2 || filteredPages != 1 || closedPages != 1 {
				t.Fatalf("fallback: prs=%v counts=%d/%d/%d err=%v", prs, filteredPages, openPages, closedPages, err)
			}
		})
	}
}

func TestUnprovedFilteredListFallsBackToOpenList(t *testing.T) {
	p, c := fake(t, "forgejo", func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query(); {
		case q.Get("head") == "" && q.Get("state") == "open":
			answer(w, "1", []any{pull(3, "feature", 42, 42)})
		case q.Get("head") == "":
			answer(w, "0", []any{})
		case q.Get("page") == "1":
			answer(w, "5000", []any{pull(2, "feature", 42, 42)})
		default:
			answer(w, "5000", []any{pull(99, "other", 42, 42)})
		}
	})
	prs, err := p.DiscoverBranchPullRequests(context.Background(), c, "o/r", "feature")
	if err != nil || len(prs) != 1 || prs[0].Number != 3 {
		t.Fatalf("prs=%+v err=%v", prs, err)
	}
}

func TestCompareDetectsIgnoredNotAndTruncatedBehind(t *testing.T) {
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, ignored := range []bool{false, true} {
		t.Run(strconv.FormatBool(ignored), func(t *testing.T) {
			p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get("not") == base {
					sha := head
					if ignored {
						sha = base
					}
					answer(w, "1", []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "change"}}})
				} else {
					answer(w, "2", []any{map[string]any{"sha": base}})
				}
			})
			out, err := p.Compare(context.Background(), c, "o/r", base, head)
			if ignored {
				if err == nil || !strings.Contains(err.Error(), "ignored not filter") {
					t.Fatalf("ignored filter: %v", err)
				}
			} else if err != nil || out.Ahead != 1 || out.Behind != 1 || !out.BehindTruncated {
				t.Fatalf("compare: %+v %v", out, err)
			}
		})
	}
}

func TestCompareEqualAvoidsCommitRequests(t *testing.T) {
	sha := strings.Repeat("a", 40)
	p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
		http.NotFound(w, r)
	})
	out, err := p.Compare(context.Background(), c, "o/r", sha, sha)
	if err != nil || out.Status != "identical" {
		t.Fatalf("compare=%+v err=%v", out, err)
	}
}

func TestObservePullRequestReviews(t *testing.T) {
	for _, reviewCode := range []int{200, 403, 404, 429} {
		t.Run(strconv.Itoa(reviewCode), func(t *testing.T) {
			p, c := fake(t, "forgejo", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/prefix/api/v1/repos/o/r/pulls/7":
					v := pull(7, "feature", 42, 42)
					v["state"] = "closed"
					v["merged"] = true
					v["merge_commit_sha"] = "merge"
					v["user"] = map[string]any{"login": "author"}
					answer(w, "", v)
				case "/prefix/api/v1/repos/o/r/pulls/7/reviews":
					if reviewCode != 200 {
						w.Header().Set("Retry-After", "120")
						w.WriteHeader(reviewCode)
						return
					}
					answer(w, "3", []any{map[string]any{"id": 1, "state": "APPROVED", "user": map[string]any{"login": "alice"}}, map[string]any{"id": 2, "state": "REQUEST_CHANGES", "user": map[string]any{"login": "alice"}}, map[string]any{"id": 3, "state": "APPROVED", "user": map[string]any{"login": "bob"}}})
				default:
					t.Errorf("unexpected %s", r.URL)
					http.NotFound(w, r)
				}
			})
			out, err := p.ObservePullRequest(context.Background(), c, "o/r", 7)
			if reviewCode == 429 {
				var limit *delivery.RateLimitError
				if !errors.As(err, &limit) || limit.RetryAfter != 2*time.Minute {
					t.Fatalf("rate limit %v", err)
				}
			} else if err != nil || out.State != "MERGED" || out.Author != "author" || out.ApprovalsCount != map[bool]int{true: 1, false: 0}[reviewCode == 200] || reviewCode == 200 && out.ApprovalState != "not_approved" || reviewCode != 200 && out.ApprovalState != "unknown" {
				t.Fatalf("PR=%+v err=%v", out, err)
			}
		})
	}
}

func TestObservePullRequestDeletedFork(t *testing.T) {
	p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prefix/api/v1/repos/o/r/pulls/7":
			answer(w, "", pull(7, "feature", -1, 42))
		case "/prefix/api/v1/repos/o/r/pulls/7/reviews":
			answer(w, "0", []any{})
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	})
	got, err := p.ObservePullRequest(context.Background(), c, "o/r", 7)
	if err != nil || got.HeadRepositoryID != -1 || got.BaseRepositoryID != 42 {
		t.Fatalf("deleted fork: %+v, %v", got, err)
	}
}

func TestDismissedReviewsDoNotCount(t *testing.T) {
	p, c := fake(t, "forgejo", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prefix/api/v1/repos/o/r/pulls/7":
			answer(w, "", pull(7, "feature", 42, 42))
		case "/prefix/api/v1/repos/o/r/pulls/7/reviews":
			answer(w, "3", []any{
				map[string]any{"id": 1, "state": "APPROVED", "user": map[string]any{"login": "alice"}},
				map[string]any{"id": 2, "state": "APPROVED", "dismissed": true, "user": map[string]any{"login": "alice"}},
				map[string]any{"id": 3, "state": "REQUEST_CHANGES", "dismissed": true, "user": map[string]any{"login": "bob"}},
			})
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	})
	got, err := p.ObservePullRequest(context.Background(), c, "o/r", 7)
	if err != nil || got.ApprovalsCount != 0 || len(got.Approvers) != 0 || got.ApprovalState != "unknown" {
		t.Fatalf("dismissed reviews: %+v, %v", got, err)
	}
}

func TestPartialReviewsKeepCountsButNotApprovalDecision(t *testing.T) {
	for _, later := range []string{"forbidden", "page bound"} {
		t.Run(later, func(t *testing.T) {
			p, c := fake(t, "forgejo", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/prefix/api/v1/repos/o/r/pulls/7":
					answer(w, "", pull(7, "feature", 42, 42))
				case "/prefix/api/v1/repos/o/r/pulls/7/reviews":
					if r.URL.Query().Get("page") != "1" && later == "forbidden" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					answer(w, "", []any{
						map[string]any{"id": 1, "state": "APPROVED", "user": map[string]any{"login": "alice"}},
						map[string]any{"id": 2, "state": "REQUEST_CHANGES", "user": map[string]any{"login": "bob"}},
					})
				default:
					t.Errorf("unexpected %s", r.URL)
					http.NotFound(w, r)
				}
			})
			got, err := p.ObservePullRequest(context.Background(), c, "o/r", 7)
			if err != nil || got.ApprovalState != "unknown" || got.ApprovalsCount != 1 || len(got.Approvers) != 1 || got.Approvers[0] != "alice" {
				t.Fatalf("partial reviews: %+v, %v", got, err)
			}
		})
	}
}

func TestCommitStatusPagingAndRelativeURL(t *testing.T) {
	sha := strings.Repeat("a", 40)
	pages := 0
	p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) {
		pages++
		switch pages {
		case 1:
			answer(w, "2", map[string]any{"total_count": 1, "statuses": []any{map[string]any{"id": 1, "context": "build", "status": "success", "target_url": "/o/r/actions/1"}}})
		case 2:
			answer(w, "2", map[string]any{"total_count": 1, "statuses": []any{map[string]any{"id": 2, "context": "build", "status": "failure"}}})
		default:
			t.Errorf("extra page %d", pages)
			answer(w, "", map[string]any{"statuses": []any{}})
		}
	})
	out, err := p.CommitStatus(context.Background(), c, "o/r", sha)
	if err != nil || out.State != "failed" || pages != 2 || len(out.Statuses) != 1 {
		t.Fatalf("status=%+v pages=%d err=%v", out, pages, err)
	}
	if got := targetURL(c, "/o/r/actions/1"); got != "https://git.example/o/r/actions/1" {
		t.Fatalf("relative URL=%q", got)
	}
	if got := targetURL(c, "https://user:pass@git.example/x"); got != "" {
		t.Fatalf("unsafe URL=%q", got)
	}
}

func TestCommitStatusIncompleteAndMissingHeader(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, status := range []string{"success", "skipped", "pending"} {
		t.Run(status, func(t *testing.T) {
			pages := 0
			p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) {
				pages++
				answer(w, "", map[string]any{"total_count": 1, "statuses": []any{map[string]any{"id": int64(pages), "context": "build", "status": status}}})
			})
			out, err := p.CommitStatus(context.Background(), c, "o/r", sha)
			want := "unknown"
			if status == "pending" {
				want = "pending"
			}
			if err != nil || out.State != want || pages != 4 {
				t.Fatalf("status=%+v pages=%d err=%v", out, pages, err)
			}
		})
	}
}

func TestStatusAccessAndTransportErrors(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, code := range []int{403, 404, 429} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			p, c := fake(t, "forgejo", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "2000")
				w.WriteHeader(code)
				_, _ = io.WriteString(w, "private-test-token")
			})
			_, err := p.CommitStatus(context.Background(), c, "o/r", sha)
			if err == nil || strings.Contains(err.Error(), "private-test-token") {
				t.Fatalf("leaked token: %v", err)
			}
			if code == 429 {
				var limit *delivery.RateLimitError
				if !errors.As(err, &limit) || limit.RetryAfter != 15*time.Minute {
					t.Fatalf("limit %v", err)
				}
			} else if !errors.Is(err, delivery.ErrNoStatusData) {
				t.Fatalf("status error %v", err)
			}
		})
	}
}

func TestBranchNotFoundAndConnectionTitle(t *testing.T) {
	for _, kind := range []string{"gitea", "forgejo"} {
		t.Run(kind, func(t *testing.T) {
			p, c := fake(t, kind, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
			_, err := p.ObserveBranch(context.Background(), c, "o/r", "missing")
			if !errors.Is(err, delivery.ErrNotFound) || !strings.HasPrefix(err.Error(), title(c)+" GET") {
				t.Fatalf("not found=%v", err)
			}
		})
	}
}

func TestTransportSafety(t *testing.T) {
	p, c := fake(t, "gitea", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("case") {
		case "redirect":
			w.Header().Set("Location", "https://other.example/token")
			w.WriteHeader(http.StatusFound)
		case "oversize":
			_, _ = io.WriteString(w, strings.Repeat("x", (4<<20)+1))
		default:
			answer(w, "", map[string]any{"id": 1})
		}
	})
	if p.client.Timeout != 30*time.Second || p.client.CheckRedirect == nil {
		t.Fatal("client timeout or redirect policy missing")
	}
	outside := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(outside, []byte("outside-test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, url, token, reason string }{
		{"HTTP", "http://git.example", c.TokenRef, "invalid base URL"},
		{"outside secret", c.APIURL, "file:" + outside, "credential unavailable"},
		{"redirect", c.APIURL, c.TokenRef, "HTTP 302"},
		{"oversize", c.APIURL, c.TokenRef, "response too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := c
			conn.APIURL, conn.TokenRef = tc.url, tc.token
			endpoint := "/user?case=" + tc.name
			if tc.name == "outside secret" || tc.name == "HTTP" {
				endpoint = "/user"
			}
			_, err := p.request(context.Background(), conn, endpoint, nil)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("error=%v, want %q", err, tc.reason)
			}
		})
	}
}

func TestRetryAfterDefaultsAndHTTPDate(t *testing.T) {
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	if retryAfter("", now) != time.Minute || retryAfter(now.Add(2*time.Minute).Format(http.TimeFormat), now) != 2*time.Minute {
		t.Fatal("Retry-After fallback or HTTP date")
	}
}

func TestCustomCACachesClient(t *testing.T) {
	p, c := fake(t, "forgejo", func(http.ResponseWriter, *http.Request) {})
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(filepath.Dir(strings.TrimPrefix(c.TokenRef, "file:")), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	c.CARef = "file:" + ca
	first, err := p.httpClient(c)
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.httpClient(c)
	if err != nil || first != second || first.Transport.(*http.Transport).TLSClientConfig.RootCAs == nil {
		t.Fatalf("CA client not cached: %v", err)
	}
}
