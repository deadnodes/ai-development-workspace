package gitlab

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
)

type failingRoundTripper func(*http.Request) (*http.Response, error)

func (f failingRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRotatedTLSFixture(t *testing.T, handler http.HandlerFunc) (*httptest.Server, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "GitLab fixture"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server, certPEM
}

func fixture(t *testing.T, handler http.HandlerFunc) (delivery.Connection, *Provider) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("fixture-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCP_SECRET_DIR", dir)
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	return delivery.Connection{APIURL: server.URL, TokenRef: "file:" + filepath.Join(dir, "token")}, NewWithClient(server.Client())
}

func TestMRObservationMergeIdentity(t *testing.T) {
	for _, tc := range []struct{ name, state, merge, squash, sha, mergeUser, mergedBy, wantSHA, wantUser string }{
		{"merge commit", "merged", "merge", "", "head", "", "", "merge", ""},
		{"squash", "merged", "", "squash", "head", "", "", "squash", ""},
		{"fast forward", "merged", "", "", "head", "", "", "head", ""},
		{"open", "opened", "", "squash", "head", "", "", "", ""},
		{"merge user", "merged", "merge", "", "head", "preferred", "fallback", "merge", "preferred"},
		{"merged by fallback", "merged", "merge", "", "head", "", "fallback", "merge", "fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v mergeRequestAPI
			v.State, v.MergeSHA, v.SquashSHA, v.SHA = tc.state, tc.merge, tc.squash, tc.sha
			v.MergeUser.Username, v.MergedBy.Username = tc.mergeUser, tc.mergedBy
			got := mrObservation(v)
			if got.MergeSHA != tc.wantSHA || got.MergedBy != tc.wantUser {
				t.Fatalf("got merge SHA/user %q/%q", got.MergeSHA, got.MergedBy)
			}
		})
	}
}

func TestDiscoveryBranchesCompareAndPagination(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "fixture-secret" {
			http.Error(w, "unauthorized", 401)
			return
		}
		switch {
		case r.URL.Path == "/api/v4/user":
			fmt.Fprint(w, `{"id":1}`)
		case r.URL.Path == "/api/v4/projects":
			if r.URL.Query().Get("membership") != "true" {
				http.Error(w, "discovery must be limited to member projects", http.StatusBadRequest)
				return
			}
			if r.URL.Query().Get("page") == "1" {
				rows := make([]string, 100)
				for i := range rows {
					rows[i] = `{"id":9,"path_with_namespace":"g/p","default_branch":"main","http_url_to_repo":"https://gitlab.test/g/p.git","visibility":"private"}`
				}
				fmt.Fprint(w, "["+strings.Join(rows, ",")+"]")
			} else {
				fmt.Fprint(w, `[{"id":9,"path_with_namespace":"g/p","default_branch":"main","http_url_to_repo":"https://gitlab.test/g/p.git","visibility":"private"}]`)
			}
		case strings.HasSuffix(r.URL.Path, "/repository/branches"):
			fmt.Fprint(w, `[{"name":"main","protected":true,"commit":{"id":"base"}}]`)
		case strings.HasSuffix(r.URL.Path, "/repository/commits"):
			if r.URL.Query().Get("ref_name") == "base..head" {
				fmt.Fprint(w, `[{"id":"head","message":"change","author_name":"A","web_url":"https://gitlab.test/commit/head"}]`)
			} else {
				fmt.Fprint(w, `[]`)
			}
		case strings.Contains(r.URL.Path, "/repository/branches/"):
			sha := "base"
			if strings.Contains(r.URL.Path, "feature/work") {
				sha = "head"
			}
			fmt.Fprintf(w, `{"name":"main","commit":{"id":%q}}`, sha)
		default:
			http.NotFound(w, r)
		}
	})
	if err := p.TestConnection(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	repos, err := p.DiscoverRepositories(context.Background(), c)
	if err != nil || len(repos) != 101 || !repos[0].Private {
		t.Fatalf("discovery: %d %v", len(repos), err)
	}
	branches, err := p.Branches(context.Background(), c, "g/p")
	if err != nil || len(branches) != 1 || branches[0].SHA != "base" {
		t.Fatalf("branches: %#v %v", branches, err)
	}
	got, err := p.Compare(context.Background(), c, "g/p", "main", "feature/work")
	if err != nil || got.Ahead != 1 || got.HeadSHA != "head" || len(got.Commits) != 1 {
		t.Fatalf("compare: %#v %v", got, err)
	}
}

func TestCompareUsesCommitSHAsAndCountsBothDirections(t *testing.T) {
	base := strings.Repeat("a", 40)
	head := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name, status  string
		ahead, behind int
	}{{"identical", "identical", 0, 0}, {"ahead", "ahead", 2, 0}, {"behind", "behind", 0, 3}, {"diverged", "diverged", 1, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/repository/branches/") {
					t.Errorf("full SHA unexpectedly looked up as branch: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if !strings.HasSuffix(r.URL.Path, "/repository/commits") {
					t.Errorf("unexpected request path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				calls++
				ref := r.URL.Query().Get("ref_name")
				if ref != base+".."+head && ref != head+".."+base {
					t.Errorf("commit list used unexpected range %q", ref)
				}
				count := tc.ahead
				if ref == head+".."+base {
					count = tc.behind
				}
				commits := make([]string, count)
				for i := range commits {
					commits[i] = fmt.Sprintf(`{"id":"commit-%d","message":"change"}`, i)
				}
				fmt.Fprintf(w, `[%s]`, strings.Join(commits, ","))
			})
			got, err := p.Compare(context.Background(), c, "group/project", base, head)
			if err != nil {
				t.Fatal(err)
			}
			if calls != 2 || got.BaseSHA != base || got.HeadSHA != head || got.Ahead != tc.ahead || got.Behind != tc.behind || got.Status != tc.status {
				t.Fatalf("calls=%d comparison=%#v", calls, got)
			}
		})
	}
}

func TestCompareTimeoutIsError(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Query().Get("ref_name"), strings.Repeat("a", 40)+"..") {
			fmt.Fprint(w, `[{"id":"ahead-commit","message":"complete commit data"}]`)
		} else {
			fmt.Fprint(w, `[]`)
		}
	})
	got, err := p.Compare(context.Background(), c, "group/project", strings.Repeat("a", 40), strings.Repeat("b", 40))
	if err != nil {
		t.Fatal(err)
	}
	if got.Ahead != 1 || got.Behind != 0 || got.Status != "ahead" || len(got.Commits) != 1 {
		t.Fatalf("expected commit counts despite diff timeout, got %#v", got)
	}
}

func TestCredentialReadsKubernetesProjectedSecretSymlink(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", root)
	version := "..2026_12_11_00_00_00.0000000000"
	if err := os.Mkdir(filepath.Join(root, version), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, version, "token"), []byte("projected-token"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(version, filepath.Join(root, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/token", filepath.Join(root, "token")); err != nil {
		t.Fatal(err)
	}
	got, err := credential("file:" + filepath.Join(root, "token"))
	if err != nil {
		t.Fatal(err)
	}
	if got != "projected-token" {
		t.Fatalf("unexpected projected token %q", got)
	}
}

func TestAuthenticatedCompareCountsMoreThan100Commits(t *testing.T) {
	const count = 150
	commits := make([]string, count)
	for i := range commits {
		commits[i] = fmt.Sprintf(`{"id":"commit-%d","message":"change"}`, i)
	}
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "fixture-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/repository/commits") {
			t.Errorf("unexpected request path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("ref_name") == strings.Repeat("a", 40)+".."+strings.Repeat("b", 40) {
			start := (atoiPage(r.URL.Query().Get("page")) - 1) * 100
			end := min(start+100, len(commits))
			fmt.Fprintf(w, `[%s]`, strings.Join(commits[start:end], ","))
		} else {
			fmt.Fprint(w, `[]`)
		}
	})
	got, err := p.Compare(context.Background(), c, "group/project", strings.Repeat("a", 40), strings.Repeat("b", 40))
	if err != nil {
		t.Fatal(err)
	}
	if got.Ahead != count || got.Behind != 0 || got.Status != "ahead" || len(got.Commits) != count || got.Commits[0].SHA != "commit-149" {
		t.Fatalf("expected exact authenticated counts, got %#v", got)
	}
}

func TestCompareTruncatesBackwardRangeAfterFirstPage(t *testing.T) {
	const behind = 5955
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	rows := make([]string, behind)
	for i := range rows {
		rows[i] = fmt.Sprintf(`{"id":"behind-%d","message":"change"}`, i)
	}
	calls := map[string]int{}
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		rangeName := r.URL.Query().Get("ref_name")
		calls[rangeName]++
		if rangeName == base+".."+head {
			fmt.Fprint(w, `[{"id":"ahead","message":"change"}]`)
			return
		}
		if rangeName != head+".."+base {
			t.Errorf("unexpected range %q", rangeName)
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("page") != "1" {
			t.Errorf("unexpected backward page %q", r.URL.Query().Get("page"))
		}
		end := min(100, behind)
		fmt.Fprintf(w, `[%s]`, strings.Join(rows[:end], ","))
	})
	result, err := p.Compare(context.Background(), c, "group/project", base, head)
	if err != nil {
		t.Fatal(err)
	}
	if result.Ahead != 1 || result.Behind != 100 || !result.BehindTruncated || result.Status != "diverged" || len(result.Commits) != 1 || calls[base+".."+head] != 1 || calls[head+".."+base] != 1 {
		t.Fatalf("comparison=%+v calls=%v", result, calls)
	}
}

func TestCompareBackwardRangeUnderPageIsExact(t *testing.T) {
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	calls := 0
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref_name") == base+".."+head {
			fmt.Fprint(w, `[]`)
			return
		}
		calls++
		rows := strings.TrimSuffix(strings.Repeat(`{"id":"behind","message":"change"},`, 99), ",")
		fmt.Fprintf(w, `[%s]`, rows)
	})
	result, err := p.Compare(context.Background(), c, "group/project", base, head)
	if err != nil || result.Behind != 99 || result.BehindTruncated || result.Status != "behind" || calls != 1 {
		t.Fatalf("comparison=%+v calls=%d err=%v", result, calls, err)
	}
}

func TestCompareCommitRangePageBoundFailsClearly(t *testing.T) {
	row := `{"id":"commit","message":"change"}`
	page := `[` + strings.TrimSuffix(strings.Repeat(row+",", 100), ",") + `]`
	calls := 0
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprint(w, page)
	})
	_, err := p.Compare(context.Background(), c, "group/project", strings.Repeat("a", 40), strings.Repeat("b", 40))
	if err == nil || !strings.Contains(err.Error(), "pagination exceeded 100 pages") || !strings.Contains(err.Error(), "GET /projects/:id/repository/commits") || calls != compareCommitPageBound {
		t.Fatalf("page bound calls=%d err=%v", calls, err)
	}
}

func atoiPage(value string) int {
	var page int
	_, _ = fmt.Sscanf(value, "%d", &page)
	if page < 1 {
		return 1
	}
	return page
}
func TestErrorsRedirectAndBoundedResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{{"401", 401, "secret response body", "HTTP 401"}, {"404", 404, "secret response body", "HTTP 404"}, {"429", 429, "secret response body", "HTTP 429"}, {"large", 200, strings.Repeat("x", (4<<20)+1), "response too large"}} {
		t.Run(tc.name, func(t *testing.T) {
			c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			err := p.TestConnection(context.Background(), c)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "GET /user") || strings.Contains(err.Error(), "fixture-secret") || strings.Contains(err.Error(), "secret response body") || strings.Contains(err.Error(), "https://") {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}

func TestRequestTimeoutAndConnectionErrorsNameMethodAndPath(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := p.TestConnection(ctx, c); err == nil || !strings.Contains(err.Error(), "GET /user: timeout") {
		t.Fatalf("timeout error=%v", err)
	}
	p.client.Transport = failingRoundTripper(func(*http.Request) (*http.Response, error) { return nil, errors.New("private connection detail") })
	if err := p.TestConnection(context.Background(), c); err == nil || !strings.Contains(err.Error(), "GET /user: connection failure") || strings.Contains(err.Error(), "private connection detail") {
		t.Fatalf("connection error=%v", err)
	}
}
func TestRedirectIsRejectedAndUnsupportedIsTyped(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	defer target.Close()
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) })
	if err := p.TestConnection(context.Background(), c); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect error: %v", err)
	}
	if _, err := p.Dispatch(context.Background(), c, delivery.BuildRequest{}); err != ErrUnsupported {
		t.Fatalf("unsupported: %v", err)
	}
}

func TestCustomCAPEM(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", dir)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"id":1}`) }))
	defer server.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), ca, 0600); err != nil {
		t.Fatal(err)
	}
	c := delivery.Connection{APIURL: server.URL, TokenRef: "file:" + filepath.Join(dir, "token"), CARef: "file:" + filepath.Join(dir, "ca.pem")}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("fixture-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	p := New()
	if err := p.TestConnection(context.Background(), c); err != nil {
		t.Fatalf("custom CA request failed: %v", err)
	}
	client, err := p.httpClient(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.TestConnection(context.Background(), c); err != nil {
		t.Fatalf("reused custom CA request failed: %v", err)
	}
	clientAgain, err := p.httpClient(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.caClient) != 1 || clientAgain != client {
		t.Fatal("custom CA transport was recreated for the same connection")
	}
}

func TestCustomCAPEMRotationAtSameReference(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("fixture-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	first, firstCA := newRotatedTLSFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"id":1}`) })
	second, secondCA := newRotatedTLSFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"id":1}`) })
	caPath := filepath.Join(dir, "ca.pem")
	caRef := "file:" + caPath
	if err := os.WriteFile(caPath, firstCA, 0600); err != nil {
		t.Fatal(err)
	}
	p := New()
	connection := delivery.Connection{APIURL: first.URL, TokenRef: "file:" + filepath.Join(dir, "token"), CARef: caRef}
	if err := p.TestConnection(context.Background(), connection); err != nil {
		t.Fatal(err)
	}
	firstClient, err := p.httpClient(connection)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caPath, secondCA, 0600); err != nil {
		t.Fatal(err)
	}
	connection.APIURL = second.URL
	if err := p.TestConnection(context.Background(), connection); err != nil {
		t.Fatalf("rotated CA was not loaded: %v", err)
	}
	secondClient, err := p.httpClient(connection)
	if err != nil {
		t.Fatal(err)
	}
	if firstClient == secondClient || len(p.caClient) != 2 {
		t.Fatal("rotated PEM reused the old CA transport")
	}
}

func TestMergeRequestApprovalsAndBranchDiscovery(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/merge_requests/17/approvals"):
			fmt.Fprint(w, `{"approvals_required":2,"approvals_left":0,"approved_by":[{"user":{"username":"alice"}},{"user":{"username":"bob"}}]}`)
		case strings.HasSuffix(r.URL.Path, "/merge_requests/17"):
			fmt.Fprint(w, `{"iid":17,"web_url":"https://gitlab.test/mr/17","title":"Title","state":"opened","draft":true,"source_branch":"feature/x","target_branch":"main","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-02T00:00:00Z","author":{"username":"author"}}`)
		case strings.Contains(r.URL.Path, "/merge_requests"):
			if r.URL.Query().Get("source_branch") != "feature/x" {
				t.Errorf("source branch query missing: %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `[{"iid":17,"source_project_id":42,"source_branch":"feature/x","target_branch":"main","state":"opened"},{"iid":18,"source_project_id":99,"source_branch":"feature/x","target_branch":"main","state":"opened"}]`)
		case strings.Contains(r.URL.Path, "/projects/group/project"):
			fmt.Fprint(w, `{"id":42}`)
		default:
			http.NotFound(w, r)
		}
	})
	v, err := p.ObservePullRequest(context.Background(), c, "group/project", 17)
	if err != nil {
		t.Fatal(err)
	}
	if v.Number != 17 || v.State != "open" || !v.Draft || v.Author != "author" || v.ApprovalState != "approved" || v.ApprovalsCount != 2 || len(v.Approvers) != 2 {
		t.Fatalf("MR=%+v", v)
	}
	rows, err := p.DiscoverBranchPullRequests(context.Background(), c, "group/project", "feature/x")
	if err != nil || len(rows) != 1 || rows[0].Number != 17 || rows[0].State != "open" {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}

func TestGitLabMRStateNormalization(t *testing.T) {
	for raw, want := range map[string]string{"opened": "open", "merged": "merged", "closed": "closed", "locked": "closed"} {
		if got := normalizeMRState(raw); got != want {
			t.Errorf("normalizeMRState(%q)=%q want %q", raw, got, want)
		}
	}
}

func TestMergeRequestApprovalsForbiddenIsUnknown(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/approvals") {
			http.Error(w, "forbidden", 403)
			return
		}
		fmt.Fprint(w, `{"iid":3,"state":"opened","source_branch":"f","target_branch":"main","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
	})
	v, err := p.ObservePullRequest(context.Background(), c, "project", 3)
	if err != nil || v.ApprovalState != "unknown" {
		t.Fatalf("MR=%+v err=%v", v, err)
	}
}

func TestMergeRequestApprovalPayloadFieldRules(t *testing.T) {
	for _, tc := range []struct{ name, payload, want string }{
		{"explicit true wins", `{"approved":true,"approvals_left":2}`, "approved"},
		{"explicit false wins", `{"approved":false,"approvals_left":0}`, "not_approved"},
		{"zero left", `{"approvals_required":1,"approvals_left":0,"approved_by":[{"user":{"username":"x"}}]}`, "approved"},
		{"remaining", `{"approvals_required":2,"approvals_left":1}`, "not_approved"},
		{"missing decision fields", `{"approvals_required":0,"approved_by":[]}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/approvals") {
					fmt.Fprint(w, tc.payload)
					return
				}
				fmt.Fprint(w, `{"iid":3,"state":"opened","source_branch":"f","target_branch":"main","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
			})
			v, err := p.ObservePullRequest(context.Background(), c, "project", 3)
			if err != nil || v.ApprovalState != tc.want {
				t.Fatalf("MR=%+v err=%v", v, err)
			}
		})
	}
}

func TestCommitStatusNormalisationAndBounds(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/statuses") {
			fmt.Fprint(w, `[{"name":"s","status":"success","target_url":"https://status"}]`)
			return
		}
		var rows []map[string]any
		for i := 0; i < 12; i++ {
			status := "running"
			if i == 0 {
				status = "failed"
			}
			rows = append(rows, map[string]any{"id": i, "web_url": "https://pipe", "status": status, "ref": "main", "updated_at": "2026-12-01T00:00:00Z"})
		}
		b, _ := json.Marshal(rows)
		w.Write(b)
	})
	v, err := p.CommitStatus(context.Background(), c, "project", strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	if v.State != "running" || len(v.Pipelines) != 10 || len(v.Statuses) != 1 || v.Statuses[0].Status != "passed" {
		t.Fatalf("summary=%+v", v)
	}
}

func TestCommitStatusSuccessfulRetryOverridesFailedPipeline(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/statuses") {
			fmt.Fprint(w, `[{"id":21,"name":"build","status":"success","pipeline_id":11,"created_at":"2026-12-02T00:00:00Z"},{"id":20,"name":"build","status":"failed","pipeline_id":10,"created_at":"2026-12-01T00:00:00Z"}]`)
			return
		}
		fmt.Fprint(w, `[{"id":10,"status":"failed","updated_at":"2026-12-01T00:00:00Z"},{"id":11,"status":"success","updated_at":"2026-12-02T00:00:00Z"}]`)
	})
	v, err := p.CommitStatus(context.Background(), c, "project", strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	if v.State != "passed" || len(v.Pipelines) != 2 || v.Pipelines[0].ID != 11 || len(v.Statuses) != 0 {
		t.Fatalf("retry state incorrectly retained failure: %+v", v)
	}
}

func TestCommitStatusAllowedFailureJobDoesNotOverrideSuccessfulPipeline(t *testing.T) {
	c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/statuses") {
			fmt.Fprint(w, `[{"id":31,"name":"lint","status":"failed","allow_failure":true,"pipeline_id":12,"created_at":"2026-12-02T00:00:00Z"},{"id":30,"name":"build","status":"success","pipeline_id":12,"created_at":"2026-12-02T00:00:00Z"}]`)
			return
		}
		fmt.Fprint(w, `[{"id":12,"status":"success","updated_at":"2026-12-02T00:00:00Z"}]`)
	})
	v, err := p.CommitStatus(context.Background(), c, "project", strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	if v.State != "passed" || len(v.Statuses) != 0 {
		t.Fatalf("pipeline job overrode pipeline state: %+v", v)
	}
}

func TestGitLabStatusStateMapping(t *testing.T) {
	for raw, want := range map[string]string{"pending": "pending", "preparing": "pending", "running": "running", "success": "passed", "failed": "failed", "canceled": "canceled", "manual": "pending", "skipped": "skipped", "unknown-from-future": "unknown"} {
		if got := normalizeStatus(raw); got != want {
			t.Errorf("normalizeStatus(%q)=%q want %q", raw, got, want)
		}
	}
}

func TestAggregateStatusPrecedence(t *testing.T) {
	for _, tc := range []struct {
		states []string
		want   string
	}{
		{[]string{"passed", "unknown"}, "unknown"},
		{[]string{"canceled", "passed"}, "canceled"},
		{[]string{"unknown", "pending", "failed"}, "failed"},
		{[]string{"passed", "running"}, "running"},
		{[]string{"skipped", "skipped"}, "skipped"},
		{[]string{"skipped", "passed"}, "passed"},
		{nil, "unknown"},
	} {
		if got := aggregateStatus(tc.states); got != tc.want {
			t.Errorf("aggregateStatus(%v)=%q want %q", tc.states, got, tc.want)
		}
	}
}
