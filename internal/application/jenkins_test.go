package application

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"releasecontrol/internal/domain"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

func TestWatchJenkinsJobValidationAndUnwatch(t *testing.T) {
	s, m := fixture(t)
	exec(t, s, domain.Command{Action: "create_jenkins_connection", ID: "jenkins", Data: map[string]any{"name": "CI", "base_url": "https://jenkins.example", "token_ref": "file:/run/secrets/token"}})
	reject(t, s, domain.Command{Action: "watch_jenkins_job", ID: "bad", ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": "app"}})
	exec(t, s, domain.Command{Action: "grant_connection", ID: "grant", ProductID: "p", Data: map[string]any{"connection_id": "jenkins"}})
	for _, path := range []string{"../app", "folder//app"} {
		reject(t, s, domain.Command{Action: "watch_jenkins_job", ID: "badpath", ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": path}})
	}
	exec(t, s, domain.Command{Action: "create_repository", ID: "repo", ProductID: "p", Data: map[string]any{"name": "source", "url": "https://example.test/source"}})
	reject(t, s, domain.Command{Action: "watch_jenkins_job", ID: "cross", ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": "app", "repository_id": "other"}})
	exec(t, s, domain.Command{Action: "watch_jenkins_job", ID: "job", ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": "folder/app", "repository_id": "repo"}})
	reject(t, s, domain.Command{Action: "watch_jenkins_job", ID: "dup", ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": "folder/app"}})
	m.state.JenkinsBuildObservations = append(m.state.JenkinsBuildObservations, domain.JenkinsBuildObservation{Meta: domain.Meta{ID: "obs", ProductID: "p"}, JobID: "job"})
	exec(t, s, domain.Command{Action: "unwatch_jenkins_job", ID: "unwatch", ProductID: "p", Data: map[string]any{"job_id": "job"}})
	if len(m.state.JenkinsJobs) != 0 || len(m.state.JenkinsBuildObservations) != 0 {
		t.Fatal("unwatch retained job or observations")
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
	s, m := fixture(t)
	exec(t, s, domain.Command{Action: "create_jenkins_connection", ID: "jenkins", ProductID: "p", Data: map[string]any{"name": "CI", "base_url": srv.URL, "token_ref": "file:" + token}})
	exec(t, s, domain.Command{Action: "watch_jenkins_job", ID: "job", ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": "app"}})
	s.ConfigureJenkinsProvider(jenkinsprovider.NewWithClient(srv.Client()))
	if _, err := s.Query(context.Background(), "test_connection", "jenkins"); err != nil {
		t.Fatalf("Jenkins test connection: %v", err)
	}
	at := time.Now().UTC()
	if err := s.PollJenkinsOnce(context.Background(), at, 0); err != nil {
		t.Fatal(err)
	}
	if len(m.state.JenkinsBuildObservations) != 1 || m.state.JenkinsBuildObservations[0].Status != "success" {
		t.Fatalf("poll did not persist build: %+v", m.state.JenkinsBuildObservations)
	}
	if err := s.PollJenkinsOnce(context.Background(), at.Add(time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	if len(m.state.JenkinsBuildObservations) != 1 || !m.state.JenkinsBuildObservations[0].LastSeenAt.Equal(at) {
		t.Fatalf("replay must not rewrite the row: %+v", m.state.JenkinsBuildObservations)
	}
	body = `{"_class":"hudson.model.FreeStyleProject","builds":[{"number":1,"url":"https://jenkins/job/1/","result":"FAILURE","timestamp":1700000000000,"duration":1000,"actions":[]}]}`
	if err := s.PollJenkinsOnce(context.Background(), at.Add(2*time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	if len(m.state.JenkinsBuildObservations) != 1 || m.state.JenkinsBuildObservations[0].Status != "failed" {
		t.Fatalf("changed build not updated in place: %+v", m.state.JenkinsBuildObservations)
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
	s, m := fixture(t)
	exec(t, s, domain.Command{Action: "create_jenkins_connection", ID: "jenkins", ProductID: "p", Data: map[string]any{"name": "CI", "base_url": srv.URL, "token_ref": "file:" + token}})
	for _, path := range []string{"fail", "good"} {
		exec(t, s, domain.Command{Action: "watch_jenkins_job", ID: path, ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": path}})
	}
	s.ConfigureJenkinsProvider(jenkinsprovider.NewWithClient(srv.Client()))
	if err := s.PollJenkinsOnce(context.Background(), time.Now().UTC(), 0); err != nil {
		t.Fatal(err)
	}
	jobs := map[string]domain.JenkinsJob{}
	for _, j := range m.state.JenkinsJobs {
		jobs[j.JobPath] = j
	}
	if jobs["fail"].LastError == "" || jobs["good"].LastError != "" || len(m.state.JenkinsBuildObservations) != 1 || m.state.JenkinsBuildObservations[0].JobPath != "good" {
		t.Fatalf("poll did not isolate job errors: jobs=%+v builds=%+v", jobs, m.state.JenkinsBuildObservations)
	}
}

func TestApplyJenkinsPollKeepsMultibranchChildPaths(t *testing.T) {
	st := domain.EmptyState()
	job := domain.JenkinsJob{Meta: domain.Meta{ID: "job", ProductID: "p"}, ConnectionID: "c", JobPath: "app"}
	st.JenkinsJobs = []domain.JenkinsJob{job}
	builds := []jenkinsprovider.Build{{Number: 1, JobPath: "app/main", ContentHash: "a"}, {Number: 1, JobPath: "app/feature", ContentHash: "b"}}
	now := time.Now().UTC()
	applyJenkinsPoll(&st, job, builds, "", now)
	if !jenkinsJobChanged(&st, job, builds, "") && len(st.JenkinsBuildObservations) == 2 {
		applyJenkinsPoll(&st, job, builds, "", now.Add(time.Minute))
	} else {
		t.Fatalf("first poll: %+v", st.JenkinsBuildObservations)
	}
	if len(st.JenkinsBuildObservations) != 2 || st.JenkinsBuildObservations[0].JobPath != "app/main" || st.JenkinsBuildObservations[1].JobPath != "app/feature" {
		t.Fatalf("child builds duplicated or merged: %+v", st.JenkinsBuildObservations)
	}
}

func TestWatchJenkinsJobRejectsBeyondCapacity(t *testing.T) {
	s, m := fixture(t)
	exec(t, s, domain.Command{Action: "create_jenkins_connection", ID: "jenkins", ProductID: "p", Data: map[string]any{"name": "CI", "base_url": "https://jenkins.example", "token_ref": "file:/run/secrets/token"}})
	for i := 0; i < maxJenkinsJobs; i++ {
		m.state.JenkinsJobs = append(m.state.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: "j" + strconv.Itoa(i), ProductID: "p"}, ConnectionID: "jenkins", JobPath: "job" + strconv.Itoa(i)})
	}
	reject(t, s, domain.Command{Action: "watch_jenkins_job", ID: "over", ProductID: "p", Data: map[string]any{"connection_id": "jenkins", "job_path": "one-more"}})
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
	applyJenkinsPoll(&st, parent, b, "", now)
	applyJenkinsPoll(&st, child, b, "", now)
	if len(st.JenkinsBuildObservations) != 2 || st.JenkinsBuildObservations[1].RepositoryID != "repo" {
		t.Fatalf("overlapping watches merged: %+v", st.JenkinsBuildObservations)
	}
}
