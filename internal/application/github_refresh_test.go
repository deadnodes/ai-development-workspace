package application

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/providers/github"
)

type githubRefreshTransport func(*http.Request) (*http.Response, error)

func (f githubRefreshTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubRefreshSnapshotAndStatusBudget(t *testing.T) {
	for _, mode := range []string{"available", "no data", "limited", "draft"} {
		t.Run(mode, func(t *testing.T) {
			s, m, _ := externalFixture(t)
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("RCP_REFRESH_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})))
			t.Setenv("RCP_GITHUB_API_URL", "https://host.example")
			config := &connection(&m.state, "conn").Config
			config.APIURL, config.PrivateKeyRef = "https://host.example", "env:RCP_REFRESH_KEY"
			integration(&m.state, "i").PullRequests = []domain.PullRequest{{ID: "7", RepositoryID: "source", Status: "open"}}
			checks, statuses := 0, 0
			client := &http.Client{Transport: githubRefreshTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
				switch {
				case r.URL.Path == "/app/installations/2/access_tokens":
					write(map[string]any{"token": "test", "expires_at": time.Now().Add(time.Hour)})
				case r.URL.Path == "/repositories/42":
					write(map[string]any{"id": 42, "full_name": "owner/source"})
				case r.URL.Path == "/repos/owner/source/pulls":
					write([]any{})
				case r.URL.Path == "/repos/owner/source/pulls/7":
					state, merged := "closed", true
					if mode == "draft" {
						state, merged = "open", false
					}
					write(map[string]any{"number": 7, "state": state, "merged": merged, "draft": mode == "draft", "title": "Merged change", "user": map[string]any{"login": "author"}, "merged_by": map[string]any{"login": "merger"}, "head": map[string]any{"ref": "feature/work", "sha": shaHead, "repo": map[string]any{"id": 42}}, "base": map[string]any{"ref": "main", "repo": map[string]any{"id": 42}}})
				case strings.HasSuffix(r.URL.Path, "/branches/feature%2Fwork"), strings.HasSuffix(r.URL.Path, "/branches/feature/work"):
					write(map[string]any{"name": "feature/work", "commit": map[string]any{"sha": shaHead}})
				case strings.HasSuffix(r.URL.Path, "/branches/main"):
					write(map[string]any{"name": "main", "commit": map[string]any{"sha": shaBase}})
				case strings.Contains(r.URL.Path, "/compare/"):
					write(map[string]any{"ahead_by": 1, "behind_by": 0, "status": "ahead", "base_commit": map[string]any{"sha": shaBase}, "commits": []any{map[string]any{"sha": shaHead}}})
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					checks++
					if mode == "no data" {
						w.WriteHeader(403)
					} else if mode == "limited" {
						w.Header().Set("Retry-After", "5")
						w.WriteHeader(429)
					} else {
						write(map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"id": 1, "name": "build", "status": "completed", "conclusion": "success"}}})
					}
				case strings.HasSuffix(r.URL.Path, "/status"):
					statuses++
					write(map[string]any{"total_count": 0, "statuses": []any{}})
				default:
					t.Errorf("unexpected GitHub request %s", r.URL)
					w.WriteHeader(404)
				}
				return w.Result(), nil
			})}
			setGitHubProvider(s, github.NewWithClient(client))
			refresh := func() {
				exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
				tickNow(t, s, m)
			}
			refresh()
			want := "SUCCEEDED"
			if mode == "limited" {
				want = "FAILED"
			}
			if got := m.state.Operations[len(m.state.Operations)-1].Status; got != want {
				t.Fatalf("refresh status %s, want %s: %+v", got, want, m.state.Operations)
			}
			if checks != 1 || statuses != map[string]int{"available": 1, "no data": 1, "limited": 0, "draft": 1}[mode] {
				t.Fatalf("status endpoint calls checks=%d statuses=%d", checks, statuses)
			}
			if mode == "limited" {
				return
			}
			if len(m.state.MergeRequestObservations) != 1 || m.state.MergeRequestObservations[0].Author != "author" || m.state.MergeRequestObservations[0].MergedBy != "merger" {
				t.Fatalf("merge request rows: %+v", m.state.MergeRequestObservations)
			}
			if mode == "draft" {
				row := m.state.MergeRequestObservations[0]
				graph, err := featureGraph(m.state, "f")
				if err != nil || row.State != "open" || !row.Draft || len(graph.Repositories) == 0 || len(graph.Repositories[0].PullRequests) != 1 || graph.Repositories[0].PullRequests[0].Status != "DRAFT" {
					t.Fatalf("draft row=%+v graph=%+v err=%v", row, graph, err)
				}
			}
			wantStatuses := 1
			if mode == "no data" {
				wantStatuses = 0
			}
			if len(m.state.CommitStatusObservations) != wantStatuses {
				t.Fatalf("status rows: %+v", m.state.CommitStatusObservations)
			}
			refresh()
			if len(m.state.MergeRequestObservations) != 1 || len(m.state.CommitStatusObservations) != wantStatuses {
				t.Fatalf("unchanged refresh added rows: %+v %+v", m.state.MergeRequestObservations, m.state.CommitStatusObservations)
			}
		})
	}
}
