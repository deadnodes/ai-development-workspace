package providers_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/providers/gitea"
	"releasecontrol/internal/providers/github"
	"releasecontrol/internal/providers/gitlab"
)

type recorderTransport func(*http.Request) (*http.Response, error)

func (f recorderTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHostContract(t *testing.T) {
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, kind := range []string{"github", "gitlab", "gitea", "forgejo"} {
		t.Run(kind, func(t *testing.T) {
			var host delivery.GitHost
			var conn delivery.Connection
			repo := "owner/source"
			handler := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
				if kind == "github" {
					switch {
					case r.URL.Path == "/app/installations/2/access_tokens":
						write(map[string]any{"token": "test", "expires_at": time.Now().Add(time.Hour)})
					case r.URL.Path == "/installation/repositories":
						write(map[string]any{"repositories": []any{map[string]any{"id": 42, "full_name": repo, "default_branch": "main"}}})
					case r.URL.Path == "/repos/owner/source/branches":
						write([]any{map[string]any{"name": "feature/work", "commit": map[string]any{"sha": head}}})
					case strings.HasPrefix(r.URL.Path, "/repos/owner/source/branches/"):
						write(map[string]any{"name": "feature/work", "commit": map[string]any{"sha": head}})
					case strings.HasPrefix(r.URL.Path, "/repos/owner/source/compare/"):
						write(map[string]any{"ahead_by": 1, "behind_by": 0, "status": "ahead", "base_commit": map[string]any{"sha": base}, "commits": []any{map[string]any{"sha": head}}})
					case r.URL.Path == "/repos/owner/source/pulls":
						write([]any{map[string]any{"number": 7, "head": map[string]any{"ref": "feature/work", "repo": map[string]any{"full_name": repo}}}})
					case r.URL.Path == "/repos/owner/source/pulls/7":
						write(map[string]any{"number": 7, "state": "closed", "merged": true, "user": map[string]any{"login": "author"}, "merged_by": map[string]any{"login": "merger"}, "head": map[string]any{"ref": "feature/work", "sha": head, "repo": map[string]any{"id": 42}}, "base": map[string]any{"ref": "main", "repo": map[string]any{"id": 42}}})
					default:
						t.Errorf("unexpected GitHub request %s", r.URL)
						http.NotFound(w, r)
					}
					return
				}
				if kind == "gitea" || kind == "forgejo" {
					switch {
					case r.URL.Path == "/api/v1/user":
						write(map[string]any{"id": 1})
					case r.URL.Path == "/api/v1/user/repos":
						w.Header().Set("X-Total-Count", "1")
						write([]any{map[string]any{"id": 42, "full_name": "owner/source", "default_branch": "main"}})
					case r.URL.Path == "/api/v1/repositories/42":
						write(map[string]any{"id": 42, "full_name": "owner/source"})
					case r.URL.Path == "/api/v1/repos/owner/source/branches":
						w.Header().Set("X-Total-Count", "1")
						write([]any{map[string]any{"name": "feature/work", "commit": map[string]any{"id": head}}})
					case strings.HasPrefix(r.URL.Path, "/api/v1/repos/owner/source/branches/"):
						write(map[string]any{"name": "feature/work", "commit": map[string]any{"id": head}})
					case r.URL.Path == "/api/v1/repos/owner/source/commits":
						rows := []any{}
						if r.URL.Query().Get("sha") == head {
							rows = append(rows, map[string]any{"sha": head, "commit": map[string]any{"message": "change"}})
						}
						w.Header().Set("X-Total-Count", fmt.Sprint(len(rows)))
						write(rows)
					case r.URL.Path == "/api/v1/repos/owner/source/pulls":
						w.Header().Set("X-Total-Count", "1")
						write([]any{map[string]any{"number": 7, "state": "open", "head": map[string]any{"label": "feature/work", "sha": head, "repo_id": 42}, "base": map[string]any{"ref": "main", "repo_id": 42}}})
					case r.URL.Path == "/api/v1/repos/owner/source/pulls/7":
						write(map[string]any{"number": 7, "state": "closed", "merged": true, "user": map[string]any{"login": "author"}, "merged_by": map[string]any{"login": "merger"}, "head": map[string]any{"label": "feature/work", "sha": head, "repo_id": 42}, "base": map[string]any{"ref": "main", "repo_id": 42}})
					case r.URL.Path == "/api/v1/repos/owner/source/pulls/7/reviews":
						w.Header().Set("X-Total-Count", "0")
						write([]any{})
					default:
						t.Errorf("unexpected %s request %s", kind, r.URL)
						http.NotFound(w, r)
					}
					return
				}
				switch {
				case r.URL.Path == "/api/v4/user":
					write(map[string]any{"id": 1})
				case r.URL.Path == "/api/v4/projects":
					write([]any{map[string]any{"id": 42, "path_with_namespace": repo, "default_branch": "main"}})
				case r.URL.Path == "/api/v4/projects/42/repository/branches":
					write([]any{map[string]any{"name": "feature/work", "commit": map[string]any{"id": head}}})
				case strings.HasPrefix(r.URL.Path, "/api/v4/projects/42/repository/branches/"):
					write(map[string]any{"name": "feature/work", "commit": map[string]any{"id": head}})
				case r.URL.Path == "/api/v4/projects/42/repository/commits":
					rows := []any{}
					if r.URL.Query().Get("ref_name") == base+".."+head {
						rows = append(rows, map[string]any{"id": head, "message": "change"})
					}
					write(rows)
				case r.URL.Path == "/api/v4/projects/42/merge_requests":
					write([]any{map[string]any{"iid": 7, "source_project_id": 42, "source_branch": "feature/work", "target_branch": "main", "sha": head, "state": "opened"}})
				case r.URL.Path == "/api/v4/projects/42/merge_requests/7":
					write(map[string]any{"iid": 7, "source_project_id": 42, "source_branch": "feature/work", "target_branch": "main", "sha": head, "state": "merged", "author": map[string]any{"username": "author"}, "merge_user": map[string]any{"username": "merger"}})
				case r.URL.Path == "/api/v4/projects/42/merge_requests/7/approvals":
					write(map[string]any{"approved": false})
				default:
					t.Errorf("unexpected GitLab request %s", r.URL)
					http.NotFound(w, r)
				}
			}
			client := &http.Client{Transport: recorderTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				handler(w, r)
				return w.Result(), nil
			})}
			if kind == "github" {
				t.Setenv("RCP_GITHUB_API_URL", "https://host.example")
				key, err := rsa.GenerateKey(rand.Reader, 2048)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("RCP_GIT_CONTRACT_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})))
				conn = delivery.Connection{AppID: 1, InstallationID: 2, PrivateKeyRef: "env:RCP_GIT_CONTRACT_KEY", Owner: "owner", APIURL: "https://host.example"}
				host = github.NewWithClient(client)
			} else {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "token"), []byte("test"), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("RCP_SECRET_DIR", dir)
				conn = delivery.Connection{ProviderKind: kind, TokenRef: "file:" + filepath.Join(dir, "token"), APIURL: "https://host.example"}
				if kind == "gitlab" {
					host = gitlab.NewWithClient(client)
				} else {
					host = gitea.NewWithClient(client)
				}
				repo = "42"
			}
			ctx := context.Background()
			if err := host.TestConnection(ctx, conn); err != nil {
				t.Fatal(err)
			}
			repos, err := host.DiscoverRepositories(ctx, conn)
			if err != nil || len(repos) != 1 {
				t.Fatalf("discovery: %+v %v", repos, err)
			}
			branches, err := host.Branches(ctx, conn, repo)
			if err != nil || len(branches) != 1 || branches[0].SHA != head {
				t.Fatalf("branches: %+v %v", branches, err)
			}
			branch, err := host.ObserveBranch(ctx, conn, repo, "feature/work")
			if err != nil || branch.SHA != head {
				t.Fatalf("branch: %+v %v", branch, err)
			}
			comparison, err := host.Compare(ctx, conn, repo, base, head)
			if err != nil || comparison.Ahead != 1 {
				t.Fatalf("compare: %+v %v", comparison, err)
			}
			prs, err := host.DiscoverBranchPullRequests(ctx, conn, repo, "feature/work")
			if err != nil || len(prs) != 1 || prs[0].Number != 7 {
				t.Fatalf("pull requests: %+v %v", prs, err)
			}
			pr, err := host.ObservePullRequest(ctx, conn, repo, 7)
			if err != nil || pr.Number != 7 || pr.HeadSHA != head || pr.Author != "author" || pr.MergedBy != "merger" {
				t.Fatalf("pull request: %+v %v", pr, err)
			}
		})
	}
}
