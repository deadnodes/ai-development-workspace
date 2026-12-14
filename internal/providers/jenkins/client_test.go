package jenkins

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"releasecontrol/internal/delivery"
)

func fixture(t *testing.T, handler http.HandlerFunc) (*Provider, delivery.Connection) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", root)
	if err := os.WriteFile(filepath.Join(root, "auth"), []byte("reader:secret-token"), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	return NewWithClient(server.Client()), delivery.Connection{ProviderKind: "jenkins", APIURL: server.URL, TokenRef: "file:" + filepath.Join(root, "auth")}
}
func TestReadJobAndStatusImageMapping(t *testing.T) {
	p, c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/job/folder/job/app/api/json" {
			t.Errorf("path %s", r.URL.Path)
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "reader" || p != "secret-token" {
			t.Error("missing basic auth")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"_class":"hudson.model.FreeStyleProject","builds":[{"number":7,"url":"https://jenkins/job/7/","result":"SUCCESS","timestamp":1700000000000,"duration":1234,"description":"image ghcr.io/acme/app:v1","actions":[{"_class":"hudson.plugins.git.util.BuildData","lastBuiltRevision":{"SHA1":"abc","branch":[{"name":"refs/remotes/origin/main"}]}},{"_class":"hudson.model.ParametersAction","parameters":[{"name":"IMAGE","value":"registry.example/acme/app:tag"}]}],"changeSets":[{"items":[{"commitId":"abc","author":{"fullName":"Ada"}}]}]}]}`))
	})
	builds, err := p.ReadJob(context.Background(), c, "folder/app", "IMAGE")
	if err != nil {
		t.Fatal(err)
	}
	if len(builds) != 1 || builds[0].Status != "success" || builds[0].Branch != "main" || builds[0].SHA != "abc" || builds[0].Author != "Ada" || builds[0].Image != "registry.example/acme/app:tag" {
		t.Fatalf("unexpected build: %+v", builds)
	}
}
func TestRejectRedirectOversizeAndHideToken(t *testing.T) {
	t.Run("redirect", func(t *testing.T) {
		p, c := fixture(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "https://other.example/", 302) })
		if _, e := p.ReadJob(context.Background(), c, "app", ""); e == nil || !strings.Contains(e.Error(), "302") {
			t.Fatalf("redirect result: %v", e)
		}
	})
	t.Run("oversize", func(t *testing.T) {
		p, c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			_, _ = w.Write([]byte(strings.Repeat("x", maxResponse+1)))
		})
		if _, e := p.ReadJob(context.Background(), c, "app", ""); e == nil || !strings.Contains(e.Error(), "too large") {
			t.Fatalf("oversize result: %v", e)
		}
	})
	t.Run("401", func(t *testing.T) {
		p, c := fixture(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401); _, _ = w.Write([]byte("denied")) })
		if _, e := p.ReadJob(context.Background(), c, "app", ""); e == nil || strings.Contains(e.Error(), "secret-token") {
			t.Fatalf("credential leaked: %v", e)
		}
	})
}
func TestValidateJobPath(t *testing.T) {
	for _, v := range []string{"", "/app", "app/", "app//x", "../app", "a/b/c/d/e/f/g/h/i/j/k"} {
		if _, e := ValidateJobPath(v); e == nil {
			t.Errorf("accepted %q", v)
		}
	}
	if _, e := ValidateJobPath("folder/app/main"); e != nil {
		t.Fatal(e)
	}
}
func TestNormalizeResult(t *testing.T) {
	cases := map[string]string{"SUCCESS": "success", "FAILURE": "failed", "ABORTED": "cancelled", "UNSTABLE": "attention", "NOT_BUILT": "skipped"}
	for raw, want := range cases {
		if got := normalizeResult(&raw, false); got != want {
			t.Errorf("%s => %s", raw, got)
		}
	}
	if got := normalizeResult(nil, true); got != "running" {
		t.Fatal(got)
	}
	if got := normalizeResult(nil, false); got != "pending" {
		t.Fatal(got)
	}
}

func TestMultibranchParentReadsFiveBuildsFromEachChild(t *testing.T) {
	p, c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/folder/job/multi/api/json":
			_, _ = w.Write([]byte(`{"_class":"org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject","jobs":[{"name":"main","_class":"WorkflowJob"},{"name":"release","_class":"WorkflowJob"}]}`))
		case "/job/folder/job/multi/job/main/api/json", "/job/folder/job/multi/job/release/api/json":
			_, _ = w.Write([]byte(`{"_class":"WorkflowJob","builds":[{"number":3,"url":"https://jenkins/job/3/","result":"UNSTABLE","timestamp":1700000000000,"duration":2000,"actions":[]}]}`))
		default:
			t.Errorf("unexpected Jenkins path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	builds, err := p.ReadJob(context.Background(), c, "folder/multi", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(builds) != 2 {
		t.Fatalf("want two child builds, got %+v", builds)
	}
	got := map[string]Build{}
	for _, b := range builds {
		got[b.JobPath] = b
	}
	for _, name := range []string{"folder/multi/main", "folder/multi/release"} {
		b, ok := got[name]
		if !ok || b.Branch != strings.TrimPrefix(name, "folder/multi/") || b.Status != "attention" {
			t.Errorf("bad child build %s: %+v", name, b)
		}
	}
}

func TestImageDetectedFromDescriptionWithoutActions(t *testing.T) {
	raw := apiBuild{Number: 9, Description: "built registry.example:5000/team/api:v2", Result: nil}
	got := parse(raw, "app", "")
	if got.Image != "registry.example:5000/team/api:v2" || got.Status != "pending" {
		t.Fatalf("unexpected description image/status: %+v", got)
	}
	raw.Description = "built registry.example:5000/team/api"
	if got := parse(raw, "app", ""); got.Image != "" {
		t.Fatalf("untagged image accepted: %s", got.Image)
	}
}

func TestAllMutationProviderMethodsAreUnsupported(t *testing.T) {
	p := New()
	if _, err := p.Dispatch(context.Background(), delivery.Connection{}, delivery.BuildRequest{}); err != ErrUnsupported {
		t.Fatalf("Dispatch: %v", err)
	}
	if _, err := p.ApplyGitOps(context.Background(), delivery.Connection{}, delivery.GitOpsApply{}); err != ErrUnsupported {
		t.Fatalf("ApplyGitOps: %v", err)
	}
}

func TestReadJobEscapesEachPathSegment(t *testing.T) {
	p, c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/job/folder%20one/job/app/api/json" {
			t.Errorf("path was not safely escaped: %s", r.URL.EscapedPath())
		}
		_, _ = w.Write([]byte(`{"_class":"hudson.model.FreeStyleProject","builds":[]}`))
	})
	if _, err := p.ReadJob(context.Background(), c, "folder one/app", ""); err != nil {
		t.Fatal(err)
	}
}

func TestMultibranchSingleChildGetsBranchAndDeepChildIsRejected(t *testing.T) {
	p, c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/multi/api/json", "/job/a/job/b/job/c/job/d/job/e/job/f/job/g/job/h/job/i/job/multi/api/json":
			_, _ = w.Write([]byte(`{"_class":"org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject","jobs":[{"name":"main","_class":"WorkflowJob"}]}`))
		case "/job/multi/job/main/api/json":
			_, _ = w.Write([]byte(`{"_class":"WorkflowJob","builds":[{"number":1,"url":"https://jenkins/job/1/","result":"SUCCESS","timestamp":1700000000000,"duration":1000,"actions":[]}]}`))
		default:
			t.Errorf("unexpected Jenkins path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	builds, err := p.ReadJob(context.Background(), c, "multi", "")
	if err != nil || len(builds) != 1 || builds[0].Branch != "main" || builds[0].JobPath != "multi/main" {
		t.Fatalf("single child: %v %+v", err, builds)
	}
	if _, err := p.ReadJob(context.Background(), c, "a/b/c/d/e/f/g/h/i/multi", ""); err == nil {
		t.Fatal("child beyond the path depth limit must fail instead of reading the Jenkins root")
	}
}

func TestOrganizationFolderIsRejected(t *testing.T) {
	p, c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"_class":"jenkins.branch.OrganizationFolder","jobs":[{"name":"repo","_class":"WorkflowMultiBranchProject"}]}`))
	})
	if _, err := p.ReadJob(context.Background(), c, "org", ""); err == nil || !strings.Contains(err.Error(), "organization folders") {
		t.Fatalf("want organization folder rejection, got %v", err)
	}
}

func TestParsePairsBranchWithSHAAndReadsFreestyleChangeSet(t *testing.T) {
	var b apiBuild
	raw := `{"number":4,"url":"https://jenkins/job/4/","result":"SUCCESS","timestamp":1700000000000,"actions":[
		{"_class":"hudson.plugins.git.util.BuildData","lastBuiltRevision":{"SHA1":"aaaa","branch":[{"name":"origin/main"}]}},
		{"_class":"hudson.plugins.git.util.BuildData","lastBuiltRevision":{"SHA1":"bbbb","branch":[{"name":"origin/feature"}]}}],
		"changeSet":{"items":[{"commitId":"bbbb","author":{"fullName":"Dev Person"}}]}}`
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	v := parse(b, "feature", "")
	if v.SHA != "bbbb" || v.Branch != "feature" || v.Author != "Dev Person" {
		t.Fatalf("got %+v", v)
	}
	v = parse(b, "freestyle", "")
	if v.SHA != "aaaa" || v.Branch != "main" {
		t.Fatalf("fallback must pair first SHA with its branch, got %+v", v)
	}
}

func TestParseAuthorFollowsChosenRevision(t *testing.T) {
	var b apiBuild
	raw := `{"number":5,"result":"SUCCESS","timestamp":1700000000000,"actions":[
		{"lastBuiltRevision":{"SHA1":"lib1","branch":[{"name":"origin/main"}]}},
		{"lastBuiltRevision":{"SHA1":"app1","branch":[{"name":"origin/feature"}]}}],
		"changeSets":[{"items":[{"commitId":"lib1","author":{"fullName":"Library Dev"}}]},{"items":[{"commitId":"app1","author":{"fullName":"App Dev"}}]}]}`
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	if v := parse(b, "feature", ""); v.SHA != "app1" || v.Author != "App Dev" {
		t.Fatalf("got %+v", v)
	}
}

func TestParseAuthorIgnoresOtherCheckoutWithoutMatch(t *testing.T) {
	var b apiBuild
	raw := `{"number":6,"result":"SUCCESS","timestamp":1700000000000,"actions":[
		{"lastBuiltRevision":{"SHA1":"app2","branch":[{"name":"origin/feature"}]}},
		{"causes":[{"userId":"alice","userName":"Alice"}]}],
		"changeSets":[{"items":[{"commitId":"app1","author":{"fullName":"App Dev"}}]},{"items":[{"commitId":"lib9","author":{"fullName":"Library Dev"}}]}]}`
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	if v := parse(b, "feature", ""); v.SHA != "app2" || v.Author != "Alice" {
		t.Fatalf("got %+v", v)
	}
}
