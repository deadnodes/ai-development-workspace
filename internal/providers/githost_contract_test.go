// Package providers checks that every git host client keeps the same contract.
package providers

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/providers/github"
	"releasecontrol/internal/providers/gitlab"
)

var (
	baseSHA = strings.Repeat("a", 40)
	headSHA = strings.Repeat("b", 40)
)

// answers maps an API path, with its query when one is needed, to a recorded
// body. What is not listed answers an empty second page or 404.
func serve(t *testing.T, tls bool, answers map[string]string) *httptest.Server {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := answers[r.URL.EscapedPath()+"?"+r.URL.RawQuery]; ok {
			fmt.Fprint(w, body)
			return
		}
		body, ok := answers[r.URL.EscapedPath()]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, strings.NewReplacer("BASE", baseSHA, "HEAD", headSHA).Replace(body))
	})
	server := httptest.NewServer(handler)
	if tls {
		server.Close()
		server = httptest.NewTLSServer(handler)
	}
	t.Cleanup(server.Close)
	return server
}

func githubHost(t *testing.T) (delivery.GitHost, delivery.Connection) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCP_TEST_APP_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})))
	pull := `{"number":7,"html_url":"https://host.example/team/app/7","title":"Change","body":"Why","state":"closed","merged":true,"merge_commit_sha":"BASE","created_at":"2026-09-01T00:00:00Z","updated_at":"2026-09-03T00:00:00Z","merged_at":"2026-09-02T00:00:00Z","user":{"login":"author"},"merged_by":{"login":"merger"},"head":{"ref":"feature/work","sha":"HEAD","repo":{"id":42,"full_name":"team/app"}},"base":{"ref":"main","repo":{"id":42}}}`
	server := serve(t, false, map[string]string{
		"/app/installations/22/access_tokens":                  `{"token":"test","expires_at":"2099-01-01T00:00:00Z"}`,
		"/installation/repositories":                           `{"total_count":1,"repositories":[{"id":42,"full_name":"team/app","default_branch":"main","clone_url":"https://host.example/team/app.git"}]}`,
		"/repos/team/app/branches":                             `[{"name":"main","commit":{"sha":"BASE"}},{"name":"feature/work","commit":{"sha":"HEAD"}}]`,
		"/repos/team/app/branches/feature%2Fwork":              `{"name":"feature/work","commit":{"sha":"HEAD"}}`,
		"/repos/team/app/pulls":                                "[" + pull + "]",
		"/repos/team/app/pulls/7":                              pull,
		"/repos/team/app/compare/" + baseSHA + "..." + headSHA: `{"status":"ahead","ahead_by":1,"behind_by":0,"base_commit":{"sha":"BASE"},"commits":[{"sha":"HEAD","commit":{"message":"Change"}}]}`,
		"/repos/team/app/commits/" + headSHA + "/check-runs":   `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"failure"}]}`,
		"/repos/team/app/commits/" + headSHA + "/status":       `{"total_count":0,"statuses":[]}`,
	})
	t.Setenv("RCP_GITHUB_API_URL", server.URL)
	return github.New(), delivery.Connection{AppID: 11, InstallationID: 22, PrivateKeyRef: "env:RCP_TEST_APP_KEY", APIURL: server.URL, Owner: "team"}
}

func gitlabHost(t *testing.T) (delivery.GitHost, delivery.Connection) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCP_SECRET_DIR", dir)
	merge := `{"iid":7,"source_project_id":42,"target_project_id":42,"web_url":"https://host.example/team/app/7","title":"Change","description":"Why","state":"merged","source_branch":"feature/work","target_branch":"main","sha":"HEAD","merge_commit_sha":"BASE","created_at":"2026-09-01T00:00:00Z","updated_at":"2026-09-03T00:00:00Z","merged_at":"2026-09-02T00:00:00Z","author":{"username":"author"},"merge_user":{"username":"merger"}}`
	project := "/projects/team%2Fapp"
	answers := map[string]string{}
	for path, body := range map[string]string{
		"/projects":                      `[{"id":42,"path_with_namespace":"team/app","default_branch":"main","http_url_to_repo":"https://host.example/team/app.git","visibility":"private"}]`,
		project:                          `{"id":42}`,
		project + "/repository/branches": `[{"name":"main","commit":{"id":"BASE"}},{"name":"feature/work","commit":{"id":"HEAD"}}]`,
		project + "/repository/branches/feature%2Fwork":          `{"name":"feature/work","commit":{"id":"HEAD"}}`,
		project + "/merge_requests":                              "[" + merge + "]",
		project + "/merge_requests/7":                            merge,
		project + "/merge_requests/7/approvals":                  `{}`,
		project + "/repository/commits":                          `[]`,
		project + "/repository/commits/" + headSHA + "/statuses": `[]`,
		project + "/pipelines":                                   `[{"id":1,"status":"failed","ref":"feature/work"}]`,
	} {
		answers["/api/v4"+path] = body
	}
	ahead := "/api/v4" + project + "/repository/commits?ref_name=" + baseSHA + ".." + headSHA + "&per_page=100&page=1"
	answers[ahead] = `[{"id":"` + headSHA + `","message":"Change"}]`
	server := serve(t, true, answers)
	return gitlab.NewWithClient(server.Client()), delivery.Connection{ProviderKind: "gitlab", APIURL: server.URL, TokenRef: "file:" + filepath.Join(dir, "token")}
}

func TestGitHostContract(t *testing.T) {
	for name, fixture := range map[string]func(*testing.T) (delivery.GitHost, delivery.Connection){"github": githubHost, "gitlab": gitlabHost} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			host, c := fixture(t)
			repositories, err := host.DiscoverRepositories(ctx, c)
			if err != nil || len(repositories) != 1 || repositories[0].ID != 42 || repositories[0].FullName != "team/app" || repositories[0].DefaultBranch != "main" {
				t.Errorf("discovery: %+v %v", repositories, err)
			}
			branches, err := host.Branches(ctx, c, "team/app")
			if err != nil || len(branches) != 2 || branches[0].Name != "main" || branches[0].SHA != baseSHA || branches[1].SHA != headSHA {
				t.Errorf("branches: %+v %v", branches, err)
			}
			branch, err := host.ObserveBranch(ctx, c, "team/app", "feature/work")
			if err != nil || branch.Name != "feature/work" || branch.SHA != headSHA {
				t.Errorf("branch: %+v %v", branch, err)
			}
			if _, err := host.ObserveBranch(ctx, c, "team/app", "gone"); err == nil {
				t.Error("a missing branch was observed")
			}
			compared, err := host.Compare(ctx, c, "team/app", baseSHA, headSHA)
			if err != nil || compared.Ahead != 1 || compared.Behind != 0 || compared.Status != "ahead" || len(compared.Commits) != 1 || compared.Commits[0].SHA != headSHA {
				t.Errorf("compare: %+v %v", compared, err)
			}
			pull, err := host.ObservePullRequest(ctx, c, "team/app", 7)
			if err != nil || pull.Number != 7 || !strings.EqualFold(pull.State, "merged") || pull.Head != "feature/work" || pull.Base != "main" || pull.HeadSHA != headSHA || pull.MergeSHA != baseSHA {
				t.Errorf("pull request: %+v %v", pull, err)
			}
			if pull.Author != "author" || pull.MergedBy != "merger" || pull.Description != "Why" || pull.UpdatedAt.IsZero() || pull.MergedAt.IsZero() {
				t.Errorf("people and dates: %+v", pull)
			}
			found, err := host.DiscoverBranchPullRequests(ctx, c, "team/app", "feature/work")
			if err != nil || len(found) != 1 || found[0].Number != 7 || found[0].Author != "author" {
				t.Errorf("branch pull requests: %+v %v", found, err)
			}
			status, err := host.(delivery.CommitStatusObserver).CommitStatus(ctx, c, "team/app", headSHA)
			if err != nil || status.SHA != headSHA || status.State != "failed" {
				t.Errorf("status: %+v %v", status, err)
			}
		})
	}
}

func TestGitLabOffersNoWriteParts(t *testing.T) {
	var client any = gitlab.New()
	if _, ok := client.(delivery.BuildHost); ok {
		t.Error("GitLab claims to run builds")
	}
	if _, ok := client.(delivery.GitOpsHost); ok {
		t.Error("GitLab claims to write GitOps")
	}
	if _, ok := client.(delivery.RefProvider); ok {
		t.Error("GitLab claims to create branches")
	}
}
