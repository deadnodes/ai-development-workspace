package gitlab

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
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
		case strings.HasSuffix(r.URL.Path, "/repository/compare"):
			if r.URL.Query().Get("from") == "main" {
				fmt.Fprint(w, `{"commits":[{"id":"head","message":"change","author_name":"A","web_url":"https://gitlab.test/commit/head"}]}`)
			} else {
				fmt.Fprint(w, `{"commits":[]}`)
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
				if !strings.HasSuffix(r.URL.Path, "/repository/compare") {
					t.Errorf("unexpected request path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				calls++
				from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
				if (from != base || to != head) && (from != head || to != base) {
					t.Errorf("compare used unexpected refs from=%q to=%q", from, to)
				}
				count := tc.ahead
				if from == head {
					count = tc.behind
				}
				commits := make([]string, count)
				for i := range commits {
					commits[i] = fmt.Sprintf(`{"id":"commit-%d","message":"change"}`, i)
				}
				fmt.Fprintf(w, `{"commits":[%s]}`, strings.Join(commits, ","))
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
		if r.URL.Query().Get("from") == strings.Repeat("a", 40) {
			fmt.Fprint(w, `{"compare_timeout":true,"commits":[{"id":"ahead-commit","message":"complete commit data"}]}`)
		} else {
			fmt.Fprint(w, `{"compare_timeout":true,"commits":[]}`)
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
		if !strings.HasSuffix(r.URL.Path, "/repository/compare") {
			t.Errorf("unexpected request path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("from") == strings.Repeat("a", 40) {
			fmt.Fprintf(w, `{"commits":[%s]}`, strings.Join(commits, ","))
		} else {
			fmt.Fprint(w, `{"commits":[]}`)
		}
	})
	got, err := p.Compare(context.Background(), c, "group/project", strings.Repeat("a", 40), strings.Repeat("b", 40))
	if err != nil {
		t.Fatal(err)
	}
	if got.Ahead != count || got.Behind != 0 || got.Status != "ahead" {
		t.Fatalf("expected exact authenticated counts, got %#v", got)
	}
}
func TestErrorsRedirectAndBoundedResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{{"401", 401, "no", "HTTP 401"}, {"404", 404, "no", "HTTP 404"}, {"429", 429, "no", "HTTP 429"}, {"large", 200, strings.Repeat("x", (4<<20)+1), "exceeds bounds"}} {
		t.Run(tc.name, func(t *testing.T) {
			c, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			err := p.TestConnection(context.Background(), c)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "fixture-secret") {
				t.Fatalf("unexpected error %v", err)
			}
		})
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
