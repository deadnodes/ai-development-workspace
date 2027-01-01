package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/application"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/plugins"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

type pluginRoundTrip func(*http.Request) (*http.Response, error)

func (fn pluginRoundTrip) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestJenkinsOffAndOnAreLiveAcrossHTTPAndMCPWithoutChangingStoredEvidence(t *testing.T) {
	ctx := context.Background()
	secretDir := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", secretDir)
	tokenPath := filepath.Join(secretDir, "jenkins-token")
	if err := os.WriteFile(tokenPath, []byte("reader:token"), 0600); err != nil {
		t.Fatal(err)
	}
	requests := 0
	client := jenkinsprovider.NewWithClient(&http.Client{Transport: pluginRoundTrip(func(req *http.Request) (*http.Response, error) {
		requests++
		user, password, ok := req.BasicAuth()
		if req.Method != http.MethodGet || req.URL.Path != "/api/json" || !ok || user != "reader" || password != "token" {
			return nil, errors.New("unexpected Jenkins connection test request")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"mode":"NORMAL"}`)), Request: req}, nil
	})})
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "switch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	if err := store.Update(ctx, func(st *domain.State) error {
		st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product"})
		st.GitHubConnections = append(st.GitHubConnections, domain.GitHubConnection{Meta: domain.Meta{ID: "c"}, Name: "CI", Config: delivery.Connection{ProviderKind: "jenkins", APIURL: "https://ci.example", TokenRef: "file:" + tokenPath}})
		st.ConnectionGrants = append(st.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ID: "g", ProductID: "p"}, ConnectionID: "c"})
		st.JenkinsJobs = append(st.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: "j", ProductID: "p"}, ConnectionID: "c", JobPath: "original"})
		st.JenkinsBuildObservations = append(st.JenkinsBuildObservations, domain.JenkinsBuildObservation{Meta: domain.Meta{ID: "b", ProductID: "p"}, ConnectionID: "c", JobID: "j", JobPath: "original", Number: 1, Status: "success", StartedAt: now, ObservedAt: now, LastSeenAt: now, ContentHash: "hash"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	service := application.New(store)
	service.ConfigurePlugins(plugins.Config{JenkinsProvider: client})
	handler := New(service, Options{LocalAdmin: true})
	request := func(method, path, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	fingerprint := func() string {
		_, body := request("GET", "/healthz", "")
		var health struct {
			Fingerprint string `json:"mcp_tools_fingerprint"`
		}
		if err := json.Unmarshal([]byte(body), &health); err != nil {
			t.Fatal(err)
		}
		return health.Fingerprint
	}
	onFingerprint := fingerprint()
	if status, body := request("GET", "/api/plugins?product_id=p", ""); status != 200 || !strings.Contains(body, `"connection_kinds"`) || !strings.Contains(body, `"commands"`) || !strings.Contains(body, `"page":"plugins/jenkins.js"`) || !strings.Contains(body, `"page":"plugins/jira.js"`) || strings.Contains(body, tokenPath) {
		t.Fatalf("plugin listing: %d %s", status, body)
	}
	call := func(name string, args map[string]any) string {
		t.Helper()
		raw, _, err := codeRPC(ctx, handler, "tools/call", map[string]any{"name": name, "arguments": args})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if body := call("list_plugins", map[string]any{"product_id": "p"}); !strings.Contains(body, `"connection_kinds"`) || strings.Contains(body, tokenPath) {
		t.Fatalf("MCP plugin listing: %s", body)
	}
	const offText = `Plugin "Jenkins" is off. An administrator can switch it on in Settings.`
	hasOffText := func(body string) bool {
		var response struct {
			Error string `json:"error"`
		}
		return json.Unmarshal([]byte(body), &response) == nil && response.Error == offText
	}
	if status, body := request("POST", "/api/commands", `{"action":"set_plugin","data":{"plugin_id":"jenkins","enabled":false}}`); status != 200 {
		t.Fatalf("switch off: %d %s", status, body)
	}
	offFingerprint := fingerprint()
	if offFingerprint == "" || offFingerprint == onFingerprint {
		t.Fatal("off fingerprint did not change")
	}
	before, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := request("POST", "/api/commands", `{"action":"unwatch_jenkins_job","product_id":"p","data":{"job_id":"j"}}`); status != 422 || !hasOffText(body) {
		t.Fatalf("off HTTP command: %d %s", status, body)
	}
	if status, body := request("GET", "/api/pipelines?product_id=p&source=jenkins", ""); status != 422 || !hasOffText(body) {
		t.Fatalf("off HTTP pipeline: %d %s", status, body)
	}
	if status, body := request("POST", "/api/connections/c/test", ""); status != 422 || !hasOffText(body) {
		t.Fatalf("off connection test: %d %s", status, body)
	}
	if requests != 0 {
		t.Fatalf("off connection test called provider %d times", requests)
	}
	if body := call("execute", map[string]any{"action": "unwatch_jenkins_job", "product_id": "p", "data": map[string]any{"job_id": "j"}}); !strings.Contains(body, `Plugin \"Jenkins\" is off`) {
		t.Fatalf("off MCP command: %s", body)
	}
	if body := call("list_pipelines", map[string]any{"product_id": "p", "source": "jenkins"}); !strings.Contains(body, `Plugin \"Jenkins\" is off`) {
		t.Fatalf("off MCP pipeline: %s", body)
	}
	after, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !equalJSON(before.GitHubConnections, after.GitHubConnections) || !equalJSON(before.ConnectionGrants, after.ConnectionGrants) || !equalJSON(before.JenkinsJobs, after.JenkinsJobs) || !equalJSON(before.JenkinsBuildObservations, after.JenkinsBuildObservations) {
		t.Fatal("off plugin changed stored evidence")
	}
	if body := call("execute", map[string]any{"action": "set_plugin", "data": map[string]any{"plugin_id": "jenkins", "enabled": true}}); strings.Contains(body, `"isError":true`) {
		t.Fatalf("switch on through MCP: %s", body)
	}
	if fingerprint() != onFingerprint {
		t.Fatal("on fingerprint did not return")
	}
	if status, body := request("POST", "/api/connections/c/test", ""); status != 200 || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("on connection test: %d %s", status, body)
	}
	if requests != 1 {
		t.Fatalf("on connection test called provider %d times", requests)
	}
	connected, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !connected.GitHubConnections[0].Connected || connected.GitHubConnections[0].LastTestedAt == nil || connected.GitHubConnections[0].Config.TokenRef != "file:"+tokenPath {
		t.Fatal("successful connection test did not record status or preserve secret reference")
	}
	if status, body := request("GET", "/api/pipelines?product_id=p&source=jenkins", ""); status != 200 || !strings.Contains(body, `"jenkins_builds"`) || !strings.Contains(body, `"id":"b"`) {
		t.Fatalf("on HTTP pipeline: %d %s", status, body)
	}
	if body := call("list_pipelines", map[string]any{"product_id": "p", "source": "jenkins"}); !strings.Contains(body, `jenkins_builds`) || !strings.Contains(body, `"id":"b"`) {
		t.Fatalf("on MCP pipeline: %s", body)
	}
	if status, body := request("POST", "/api/commands", `{"action":"watch_jenkins_job","product_id":"p","id":"http-job","data":{"connection_id":"c","job_path":"http-job"}}`); status != 200 {
		t.Fatalf("on HTTP command: %d %s", status, body)
	}
	if body := call("execute", map[string]any{"action": "watch_jenkins_job", "product_id": "p", "id": "mcp-job", "data": map[string]any{"connection_id": "c", "job_path": "mcp-job"}}); strings.Contains(body, `"isError":true`) {
		t.Fatalf("on MCP command: %s", body)
	}
	final, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(final.JenkinsJobs) != 3 || len(final.JenkinsBuildObservations) != 1 {
		t.Fatalf("on commands did not retain original evidence: jobs=%d builds=%d", len(final.JenkinsJobs), len(final.JenkinsBuildObservations))
	}
}

func equalJSON(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func TestPluginToolCatalogue(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "catalogue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := application.New(store)
	if _, err := service.Execute(ctx, domain.Command{Action: "set_plugin", Actor: "human/admin", Data: map[string]any{"plugin_id": "jenkins", "enabled": true}}); err != nil {
		t.Fatal(err)
	}
	tools, err := codeTools(ctx, New(service, Options{}))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, tool := range tools {
		found[tool.Name] = true
	}
	for _, name := range []string{"list_plugins", "execute", "list_pipelines"} {
		if !found[name] {
			t.Fatalf("missing %s", name)
		}
	}
	active, err := service.ActivePlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	core := map[string]bool{}
	for _, row := range CommandSchema()["oneOf"].([]any) {
		core[row.(map[string]any)["properties"].(map[string]any)["action"].(map[string]any)["const"].(string)] = true
	}
	added := map[string]bool{}
	for _, row := range CommandSchemaFor(active)["oneOf"].([]any) {
		name := row.(map[string]any)["properties"].(map[string]any)["action"].(map[string]any)["const"].(string)
		if !core[name] {
			added[name] = true
		}
	}
	if len(added) != 5 || !added["create_github_connection"] || !added["create_gitlab_connection"] || !added["create_jenkins_connection"] || !added["watch_jenkins_job"] || !added["unwatch_jenkins_job"] {
		t.Fatalf("plugin action delta: %v", added)
	}
}

func TestJiraCatalogueSwitchAndConnectionlessBaseline(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "jira-catalogue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := application.New(store)
	handler := New(service, Options{LocalAdmin: true})
	fingerprint := func() string {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "http://localhost/healthz", nil))
		var value struct {
			Fingerprint string `json:"mcp_tools_fingerprint"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &value) != nil {
			t.Fatalf("health: %d %s", rec.Code, rec.Body.String())
		}
		return value.Fingerprint
	}
	before := fingerprint()
	active, err := service.ActivePlugins(ctx)
	if err != nil || len(active) != 2 || active[0].ID != "github" || active[1].ID != "gitlab" || len(pluginGuides(active)) != 2 {
		t.Fatalf("connectionless baseline: %v %+v", err, active)
	}
	if _, err := service.Execute(ctx, domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "jira", "enabled": true}}); err != nil {
		t.Fatal(err)
	}
	on := fingerprint()
	if on == before {
		t.Fatal("fingerprint did not change")
	}
	active, err = service.ActivePlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	guide := fmt.Sprint(pluginGuides(active))
	if !strings.Contains(guide, "create_jira_connection") || !strings.Contains(guide, "one granted Jira connection") {
		t.Fatalf("guide: %s", guide)
	}
	if !strings.Contains(fmt.Sprint(CommandSchemaFor(active)), "create_jira_connection") {
		t.Fatal("Jira action missing")
	}
	if _, err := service.Execute(ctx, domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "jira", "enabled": false}}); err != nil {
		t.Fatal(err)
	}
	if fingerprint() != before {
		t.Fatal("off fingerprint differs from baseline")
	}
	active, err = service.ActivePlugins(ctx)
	if err != nil || len(active) != 2 || active[0].ID != "github" || active[1].ID != "gitlab" || len(pluginGuides(active)) != 2 {
		t.Fatalf("off catalogue: %v %+v", err, active)
	}
}
