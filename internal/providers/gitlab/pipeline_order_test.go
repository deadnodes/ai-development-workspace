package gitlab

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"releasecontrol/internal/delivery"
)

func TestCommitStatusRequestsNewestPipelineIDs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("invented-token"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RCP_SECRET_DIR", dir)
	sha := strings.Repeat("a", 40)
	var pipelineQuery string
	client := &http.Client{Transport: failingRoundTripper(func(r *http.Request) (*http.Response, error) {
		body := `[]`
		if strings.HasSuffix(r.URL.Path, "/pipelines") {
			pipelineQuery = r.URL.RawQuery
			var rows []string
			if r.URL.Query().Get("order_by") == "id" {
				for id := 12; id >= 3; id-- {
					status := "failed"
					if id == 12 {
						status = "success"
					}
					rows = append(rows, fmt.Sprintf(`{"id":%d,"status":%q}`, id, status))
				}
			} else {
				for id := 2; id <= 11; id++ {
					rows = append(rows, fmt.Sprintf(`{"id":%d,"status":"failed"}`, id))
				}
			}
			body = "[" + strings.Join(rows, ",") + "]"
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	c := delivery.Connection{APIURL: "https://gitlab.example.test", TokenRef: "file:" + filepath.Join(dir, "token")}
	got, err := NewWithClient(client).CommitStatus(context.Background(), c, "project", sha)
	if err != nil {
		t.Fatal(err)
	}
	q, err := http.NewRequest(http.MethodGet, "https://gitlab.example.test/?"+pipelineQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	if q.URL.Query().Get("sha") != sha || q.URL.Query().Get("order_by") != "id" || q.URL.Query().Get("sort") != "desc" || q.URL.Query().Get("per_page") != "10" {
		t.Fatalf("pipeline query: %s", pipelineQuery)
	}
	if len(got.Pipelines) != 10 || got.Pipelines[0].ID != 12 || got.State != "passed" {
		t.Fatalf("newest pipeline not selected: %+v", got)
	}
}
