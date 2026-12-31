package jenkins

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return fn(request) }

func TestPollJenkinsSkipsInstallationAndProductOffWithoutNetworkRequest(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", root)
	token := filepath.Join(root, "token")
	if err := os.WriteFile(token, []byte("reader:secret"), 0600); err != nil {
		t.Fatal(err)
	}
	requests := map[string]int{}
	client := jenkinsprovider.NewWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests[req.URL.Path]++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"_class":"hudson.model.FreeStyleProject","builds":[{"number":1,"url":"https://jenkins.example/job/build/1/","result":"SUCCESS","timestamp":1700000000000,"duration":1000,"actions":[]}]}`)), Request: req}, nil
	})})
	h := &testHost{state: domain.EmptyState()}
	h.state.GitHubConnections = append(h.state.GitHubConnections, testConnection("conn", "", "https://jenkins.example", "file:"+token))
	for _, entry := range []struct{ product, path string }{{"p1", "one"}, {"p2", "two"}} {
		h.state.ConnectionGrants = append(h.state.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ProductID: entry.product}, ConnectionID: "conn"})
		h.state.JenkinsJobs = append(h.state.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: entry.path, ProductID: entry.product}, ConnectionID: "conn", JobPath: entry.path})
	}
	h.state.PluginChoices = append(h.state.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ProductID: "p1"}, PluginID: "jenkins", Enabled: false})
	if err := PollOnce(context.Background(), h, client, time.Now().UTC(), 0); err != nil {
		t.Fatal(err)
	}
	if requests["/job/one/api/json"] != 0 || requests["/job/two/api/json"] == 0 {
		t.Fatalf("Product off did not isolate polling: %v", requests)
	}
	if h.updates != 1 {
		t.Fatalf("first polling pass wrote %d times, want one", h.updates)
	}
	requests = map[string]int{}
	h.state.PluginChoices = append(h.state.PluginChoices, domain.PluginChoice{PluginID: "jenkins", Enabled: false})
	if err := PollOnce(context.Background(), h, client, time.Now().UTC(), 0); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 0 {
		t.Fatalf("installation off called Jenkins: %v", requests)
	}
	if h.updates != 1 {
		t.Fatalf("installation off wrote state: %d updates", h.updates)
	}
	requests = map[string]int{}
	h.state.PluginChoices[0].Enabled = true // Product p1
	h.state.PluginChoices[1].Enabled = true // installation
	if err := PollOnce(context.Background(), h, client, time.Now().UTC(), 0); err != nil {
		t.Fatal(err)
	}
	if requests["/job/one/api/json"] == 0 || requests["/job/two/api/json"] == 0 {
		t.Fatalf("switching on did not resume both watched jobs: %v", requests)
	}
	if h.updates != 2 {
		t.Fatalf("unchanged replay rewrote a build: %d updates, want two", h.updates)
	}
}

func TestPollJenkinsStopsRequestsAfterPluginSwitchOffDuringPass(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", root)
	token := filepath.Join(root, "token")
	if err := os.WriteFile(token, []byte("reader:secret"), 0600); err != nil {
		t.Fatal(err)
	}
	h := &testHost{state: domain.EmptyState()}
	h.state.GitHubConnections = append(h.state.GitHubConnections, testConnection("conn", "p", "https://jenkins.example", "file:"+token))
	for _, path := range []string{"one", "two"} {
		h.state.JenkinsJobs = append(h.state.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: path, ProductID: "p"}, ConnectionID: "conn", JobPath: path})
	}
	requests := []string{}
	client := jenkinsprovider.NewWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.Path)
		h.state.PluginChoices = append(h.state.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ProductID: "p"}, PluginID: "jenkins", Enabled: false})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"_class":"hudson.model.FreeStyleProject","builds":[]}`)), Request: req}, nil
	})})
	if err := PollOnce(context.Background(), h, client, time.Now().UTC(), 0); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0] != "/job/one/api/json" {
		t.Fatalf("requests after switch-off: %v", requests)
	}
}

func TestJenkinsConnectionConfigPreservesValidation(t *testing.T) {
	name, cfg, err := Config(map[string]any{"name": " CI ", "base_url": "https://jenkins.example/", "token_ref": "file:/run/secrets/token"})
	if err != nil || name != "CI" || cfg.ProviderKind != "jenkins" || cfg.APIURL != "https://jenkins.example" {
		t.Fatalf("config = %q %+v %v", name, cfg, err)
	}
	for _, data := range []map[string]any{
		{"name": "CI", "base_url": "http://jenkins.example", "token_ref": "file:/run/secrets/token"},
		{"name": "CI", "base_url": "https://jenkins.example", "token_ref": "env:TOKEN"},
		{"name": "CI", "base_url": "https://jenkins.example", "token_ref": "file:/run/secrets/token", "unknown": "x"},
	} {
		if _, _, err := Config(data); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("invalid config accepted: %v", data)
		}
	}
}

type testHost struct {
	state   domain.State
	updates int
}

func (h *testHost) View(_ context.Context, fn func(*domain.State) error) error {
	return fn(&h.state)
}
func (h *testHost) UpdateScoped(_ context.Context, _ domain.StateMutationScope, fn func(*domain.State) error) error {
	if err := fn(&h.state); err != nil {
		return err
	}
	h.updates++
	return nil
}
func (h *testHost) Enabled(st *domain.State, _ string, productID string) bool {
	return plugin.List{New(nil, 0, 0)}.On(st, New(nil, 0, 0), productID)
}
func (h *testHost) GrantedConnection(st *domain.State, id, productID string) (*domain.GitHubConnection, error) {
	for i := range st.GitHubConnections {
		c := &st.GitHubConnections[i]
		if c.ID == id {
			if c.ProductID == productID {
				return c, nil
			}
			for _, grant := range st.ConnectionGrants {
				if grant.ConnectionID == id && grant.ProductID == productID {
					return c, nil
				}
			}
			return nil, invalid("product has no grant for instance connection")
		}
	}
	return nil, invalid("product connection grant required")
}
func (h *testHost) Repository(st *domain.State, id, productID string) bool {
	for _, r := range st.Repositories {
		if r.ID == id && r.ProductID == productID {
			return true
		}
	}
	return false
}

func testConnection(id, productID, baseURL, tokenRef string) domain.GitHubConnection {
	return domain.GitHubConnection{Meta: domain.Meta{ID: id, ProductID: productID}, Name: "CI", Config: delivery.Connection{ID: id, ProviderKind: "jenkins", APIURL: baseURL, TokenRef: tokenRef}}
}

func TestWatchJenkinsJobValidationAndUnwatch(t *testing.T) {
	h := &testHost{state: domain.EmptyState()}
	h.state.GitHubConnections = append(h.state.GitHubConnections, testConnection("jenkins", "", "https://jenkins.example", "file:/run/secrets/token"))
	cmd := domain.Command{Action: "watch_jenkins_job", ID: "job", ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": "folder/app", "repository_id": "repo"}}
	m := domain.Meta{ID: "job", ProductID: "p"}
	if _, err := watch(context.Background(), h, &h.state, cmd, m); err == nil {
		t.Fatal("watch without grant accepted")
	}
	h.state.ConnectionGrants = append(h.state.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ProductID: "p"}, ConnectionID: "jenkins"})
	for _, path := range []string{"../app", "folder//app"} {
		cmd.Data["job_path"] = path
		if _, err := watch(context.Background(), h, &h.state, cmd, m); err == nil {
			t.Fatalf("invalid path %q accepted", path)
		}
	}
	cmd.Data["job_path"] = "folder/app"
	if _, err := watch(context.Background(), h, &h.state, cmd, m); err == nil {
		t.Fatal("cross-product repository accepted")
	}
	h.state.Repositories = append(h.state.Repositories, domain.Repository{Meta: domain.Meta{ID: "repo", ProductID: "p"}})
	if _, err := watch(context.Background(), h, &h.state, cmd, m); err != nil {
		t.Fatal(err)
	}
	if _, err := watch(context.Background(), h, &h.state, cmd, m); err == nil {
		t.Fatal("duplicate watch accepted")
	}
	h.state.JenkinsBuildObservations = append(h.state.JenkinsBuildObservations, domain.JenkinsBuildObservation{Meta: domain.Meta{ID: "obs", ProductID: "p"}, JobID: "job"})
	if _, err := unwatch(context.Background(), h, &h.state, domain.Command{ProductID: "p", Data: map[string]any{"job_id": "job"}}, m); err != nil {
		t.Fatal(err)
	}
	if len(h.state.JenkinsJobs) != 0 || len(h.state.JenkinsBuildObservations) != 0 {
		t.Fatal("unwatch retained job or observations")
	}
}

func TestWatchJenkinsJobRejectsBeyondCapacity(t *testing.T) {
	h := &testHost{state: domain.EmptyState()}
	h.state.GitHubConnections = append(h.state.GitHubConnections, testConnection("jenkins", "p", "https://jenkins.example", "file:/run/secrets/token"))
	for i := 0; i < maxJobs; i++ {
		h.state.JenkinsJobs = append(h.state.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: "j" + strconv.Itoa(i), ProductID: "p"}, ConnectionID: "jenkins", JobPath: "job" + strconv.Itoa(i)})
	}
	if _, err := watch(context.Background(), h, &h.state, domain.Command{ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": "one-more"}}, domain.Meta{}); err == nil {
		t.Fatal("watch over capacity accepted")
	}
}

func TestApplyJenkinsPollKeepsMultibranchChildPaths(t *testing.T) {
	st := domain.EmptyState()
	job := domain.JenkinsJob{Meta: domain.Meta{ID: "job", ProductID: "p"}, ConnectionID: "c", JobPath: "app"}
	st.JenkinsJobs = []domain.JenkinsJob{job}
	builds := []jenkinsprovider.Build{{Number: 1, JobPath: "app/main", ContentHash: "a"}, {Number: 1, JobPath: "app/feature", ContentHash: "b"}}
	now := time.Now().UTC()
	applyPoll(&st, job, builds, "", now)
	if !jobChanged(&st, job, builds, "") && len(st.JenkinsBuildObservations) == 2 {
		applyPoll(&st, job, builds, "", now.Add(time.Minute))
	} else {
		t.Fatalf("first poll: %+v", st.JenkinsBuildObservations)
	}
	if len(st.JenkinsBuildObservations) != 2 || st.JenkinsBuildObservations[0].JobPath != "app/main" || st.JenkinsBuildObservations[1].JobPath != "app/feature" {
		t.Fatalf("child builds duplicated or merged: %+v", st.JenkinsBuildObservations)
	}
}

func TestRetainedJenkinsBuildsSkipsWhatRetentionWouldPrune(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	var builds []jenkinsprovider.Build
	for i := 1; i <= 6; i++ {
		builds = append(builds, jenkinsprovider.Build{JobPath: "app", Number: i, StartedAt: old})
	}
	builds = append(builds, jenkinsprovider.Build{JobPath: "app", Number: 7, StartedAt: now.Add(-time.Hour)})
	builds = append(builds, jenkinsprovider.Build{JobPath: "other", Number: 1, StartedAt: old})
	got := map[string]bool{}
	for _, b := range retainedJenkinsBuilds(builds, now, 48*time.Hour) {
		got[b.JobPath+"#"+strconv.Itoa(b.Number)] = true
	}
	want := []string{"app#7", "app#6", "app#5", "other#1"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for _, k := range want {
		if !got[k] {
			t.Fatalf("missing %s in %v", k, got)
		}
	}
	if len(retainedJenkinsBuilds(builds, now, 0)) != len(builds) {
		t.Fatal("retention 0 must keep everything")
	}
}

func TestOverlappingWatchesKeepSeparateObservations(t *testing.T) {
	st := domain.EmptyState()
	parent := domain.JenkinsJob{Meta: domain.Meta{ID: "parent", ProductID: "p"}, ConnectionID: "c", JobPath: "app"}
	child := domain.JenkinsJob{Meta: domain.Meta{ID: "child", ProductID: "p"}, ConnectionID: "c", JobPath: "app/main", RepositoryID: "repo"}
	st.JenkinsJobs = []domain.JenkinsJob{parent, child}
	b := []jenkinsprovider.Build{{Number: 1, JobPath: "app/main", ContentHash: "a"}}
	now := time.Now().UTC()
	applyPoll(&st, parent, b, "", now)
	applyPoll(&st, child, b, "", now)
	if len(st.JenkinsBuildObservations) != 2 || st.JenkinsBuildObservations[1].RepositoryID != "repo" {
		t.Fatalf("overlapping watches merged: %+v", st.JenkinsBuildObservations)
	}
}

func TestPollJenkinsWritesChangedBuildAndReplays(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("secret references are container file:/ paths")
	}
	root := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", root)
	token := filepath.Join(root, "token")
	if err := os.WriteFile(token, []byte("reader:secret"), 0600); err != nil {
		t.Fatal(err)
	}
	body := `{"_class":"hudson.model.FreeStyleProject","builds":[{"number":1,"url":"https://jenkins/job/1/","result":"SUCCESS","timestamp":1700000000000,"duration":1000,"actions":[]}]}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	h := &testHost{state: domain.EmptyState()}
	h.state.GitHubConnections = append(h.state.GitHubConnections, testConnection("jenkins", "p", srv.URL, "file:"+token))
	h.state.JenkinsJobs = append(h.state.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: "job", ProductID: "p"}, ConnectionID: "jenkins", JobPath: "app"})
	client := jenkinsprovider.NewWithClient(srv.Client())
	if err := client.TestConnection(context.Background(), h.state.GitHubConnections[0].Config); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if err := PollOnce(context.Background(), h, client, at, 0); err != nil {
		t.Fatal(err)
	}
	if len(h.state.JenkinsBuildObservations) != 1 || h.state.JenkinsBuildObservations[0].Status != "success" {
		t.Fatalf("poll did not persist build: %+v", h.state.JenkinsBuildObservations)
	}
	if err := PollOnce(context.Background(), h, client, at.Add(time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	if len(h.state.JenkinsBuildObservations) != 1 || !h.state.JenkinsBuildObservations[0].LastSeenAt.Equal(at) || h.updates != 1 {
		t.Fatalf("replay must not rewrite the row: %+v updates=%d", h.state.JenkinsBuildObservations, h.updates)
	}
	body = `{"_class":"hudson.model.FreeStyleProject","builds":[{"number":1,"url":"https://jenkins/job/1/","result":"FAILURE","timestamp":1700000000000,"duration":1000,"actions":[]}]}`
	if err := PollOnce(context.Background(), h, client, at.Add(2*time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	if len(h.state.JenkinsBuildObservations) != 1 || h.state.JenkinsBuildObservations[0].Status != "failed" {
		t.Fatalf("changed build not updated in place: %+v", h.state.JenkinsBuildObservations)
	}
}

func TestPollJenkinsStoresPerJobErrorAndContinues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("secret references are container file:/ paths")
	}
	root := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", root)
	token := filepath.Join(root, "token")
	if err := os.WriteFile(token, []byte("reader:secret"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/job/fail/api/json" {
			http.Error(w, "denied", 503)
			return
		}
		_, _ = w.Write([]byte(`{"_class":"hudson.model.FreeStyleProject","builds":[{"number":2,"url":"https://jenkins/job/2/","result":"SUCCESS","timestamp":1700000000000,"duration":1000,"actions":[]}]}`))
	}))
	defer srv.Close()
	h := &testHost{state: domain.EmptyState()}
	h.state.GitHubConnections = append(h.state.GitHubConnections, testConnection("jenkins", "p", srv.URL, "file:"+token))
	for _, path := range []string{"fail", "good"} {
		h.state.JenkinsJobs = append(h.state.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: path, ProductID: "p"}, ConnectionID: "jenkins", JobPath: path})
	}
	if err := PollOnce(context.Background(), h, jenkinsprovider.NewWithClient(srv.Client()), time.Now().UTC(), 0); err != nil {
		t.Fatal(err)
	}
	jobs := map[string]domain.JenkinsJob{}
	for _, j := range h.state.JenkinsJobs {
		jobs[j.JobPath] = j
	}
	if jobs["fail"].LastError == "" || jobs["good"].LastError != "" || len(h.state.JenkinsBuildObservations) != 1 || h.state.JenkinsBuildObservations[0].JobPath != "good" {
		t.Fatalf("poll did not isolate job errors: jobs=%+v builds=%+v", jobs, h.state.JenkinsBuildObservations)
	}
}
