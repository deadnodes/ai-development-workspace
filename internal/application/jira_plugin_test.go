package application

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	"releasecontrol/internal/plugins"
	"releasecontrol/internal/providers/jira"
)

func TestJiraPluginCommandGrantAndRead(t *testing.T) {
	for _, kind := range []string{"cloud", "server"} {
		t.Run(kind, func(t *testing.T) {
			var requestsMu sync.Mutex
			requests := []string{}
			observed := func() []string {
				requestsMu.Lock()
				defer requestsMu.Unlock()
				return append([]string(nil), requests...)
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestsMu.Lock()
				requests = append(requests, r.Method+" "+r.URL.Path)
				requestsMu.Unlock()
				if kind == "cloud" {
					if r.Method == "GET" && r.URL.Path == "/rest/api/3/mypermissions" {
						fmt.Fprint(w, `{"permissions":{"BROWSE_PROJECTS":{"havePermission":true}}}`)
						return
					}
					if r.Method != "POST" || r.URL.Path != "/rest/api/3/issue/bulkfetch" {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					}
					fmt.Fprint(w, `{"issues":[{"key":"PROJ-1","fields":{"summary":"Jira title","status":{"name":"Open","statusCategory":{"key":"new"}}}},{"key":"PROJ-2","fields":{"summary":"Provider title","status":{"name":"Done","statusCategory":{"key":"done"}}}}]}`)
				} else {
					if r.Method == "GET" && r.URL.Path == "/rest/api/2/myself" {
						fmt.Fprint(w, `{"name":"reader"}`)
						return
					}
					if r.Method != "GET" || r.URL.Path != "/rest/api/2/search" {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					}
					fmt.Fprint(w, `{"total":2,"issues":[{"key":"PROJ-1","fields":{"summary":"Jira title","status":{"name":"Open","statusCategory":{"key":"new"}}}},{"key":"PROJ-2","fields":{"summary":"Provider title","status":{"name":"Done","statusCategory":{"key":"done"}}}}]}`)
				}
			}))
			defer server.Close()
			root := t.TempDir()
			t.Setenv("RCP_SECRET_DIR", root)
			if e := os.WriteFile(filepath.Join(root, "ca"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(filepath.Join(root, "token"), []byte("fake-token"), 0600); e != nil {
				t.Fatal(e)
			}
			m := &memoryStore{state: domain.EmptyState()}
			s := New(m)
			s.ConfigurePlugins(plugins.Config{JiraRead: s.ReadJiraIssues})
			exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "Product"}})
			exec(t, s, domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "jira", "enabled": true}})
			data := map[string]any{"name": "Issues", "base_url": server.URL, "kind": kind, "token_ref": "file:" + filepath.Join(root, "token"), "ca_ref": "file:" + filepath.Join(root, "ca")}
			if kind == "cloud" {
				if e := os.WriteFile(filepath.Join(root, "email"), []byte("reader@example.com"), 0600); e != nil {
					t.Fatal(e)
				}
				data["email_ref"] = "file:" + filepath.Join(root, "email")
			}
			exec(t, s, domain.Command{Action: "create_jira_connection", ID: "c", Data: data})
			exec(t, s, domain.Command{Action: "grant_connection", ProductID: "p", Data: map[string]any{"connection_id": "c"}})
			if _, e := s.Query(context.Background(), "test_connection", "c"); e != nil {
				t.Fatalf("test connection: %v", e)
			}
			exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "Feature", "goal": "Goal", "jira_keys": []string{"PROJ-1", "PROJ-2"}, "jira_issues": []any{map[string]any{"key": "PROJ-2", "title": "Agent title"}}}})
			p := jiraOf(s)
			if e := p.Jobs[0].Run(context.Background(), s); e != nil {
				t.Fatal(e)
			}
			f := feature(&m.state, "f")
			if f == nil || len(f.JiraIssues) != 2 {
				t.Fatalf("issues: %+v", f)
			}
			first := f.JiraIssues[0]
			second := f.JiraIssues[1]
			if first.Title != "Jira title" || first.Status != "Open" || first.TitleSource != "jira" || first.StatusSource != "jira" || first.ReadAt == nil {
				t.Fatalf("first: %+v", first)
			}
			if second.Title != "Agent title" || second.TitleSource != "" || second.Status != "Done" || second.StatusSource != "jira" {
				t.Fatalf("agent value: %+v", second)
			}
			if got := observed(); len(got) != 2 || !strings.HasPrefix(got[0], "GET ") {
				t.Fatalf("requests: %v", got)
			}
			if e := s.ReadJiraIssues(context.Background(), nil, []string{"p"}, everyProduct, *first.ReadAt); e != nil {
				t.Fatalf("nothing due should not use reader: %v", e)
			}
			exec(t, s, domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "jira", "enabled": false}})
			if e := p.Jobs[0].Run(context.Background(), s); e != nil || len(observed()) != 2 {
				t.Fatalf("off: %v %v", observed(), e)
			}
			if f := feature(&m.state, "f"); f.JiraIssues[0].Title != "Jira title" {
				t.Fatalf("off lost title: %+v", f.JiraIssues)
			}
			exec(t, s, domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "jira", "enabled": true}})
			if e := p.Jobs[0].Run(context.Background(), s); e != nil || len(observed()) != 2 {
				t.Fatalf("too soon: %v %v", observed(), e)
			}
			past := time.Now().Add(-2 * time.Hour)
			m.state.Features[0].JiraIssues[0].ReadAt = &past
			if e := p.Jobs[0].Run(context.Background(), s); e != nil || len(observed()) != 3 {
				t.Fatalf("read did not resume: %v %v", observed(), e)
			}
			if strings.Contains(fmt.Sprint(m.state.Events), "fake-token") {
				t.Fatal("event leaked token")
			}
		})
	}
}

func TestJiraProviderErrorsStaySafeInJobStatus(t *testing.T) {
	for _, code := range []int{401, 500} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			const token, email, body = "fake-private-token", "reader@example.com", "private-answer-body"
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code); fmt.Fprint(w, body) }))
			defer server.Close()
			root := t.TempDir()
			t.Setenv("RCP_SECRET_DIR", root)
			for name, value := range map[string][]byte{"ca": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), "token": []byte(token), "email": []byte(email)} {
				if e := os.WriteFile(filepath.Join(root, name), value, 0600); e != nil {
					t.Fatal(e)
				}
			}
			m := &memoryStore{state: domain.EmptyState()}
			s := New(m)
			s.ConfigurePlugins(plugins.Config{JiraRead: s.ReadJiraIssues})
			exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "Product"}})
			exec(t, s, domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "jira", "enabled": true}})
			exec(t, s, domain.Command{Action: "create_jira_connection", ID: "c", ProductID: "p", Data: map[string]any{"name": "Issues", "base_url": server.URL, "kind": "cloud", "email_ref": "file:" + filepath.Join(root, "email"), "token_ref": "file:" + filepath.Join(root, "token"), "ca_ref": "file:" + filepath.Join(root, "ca")}})
			exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "Feature", "goal": "Goal", "jira_keys": []string{"PROJ-1"}}})
			p := jiraOf(s)
			s.runPluginJob(context.Background(), p, p.Jobs[0])
			listing, e := s.Plugins(pluginAdminContext(), "")
			if e != nil {
				t.Fatal(e)
			}
			raw, _ := json.Marshal(listing)
			want := "Jira refused credentials"
			if code == 500 {
				want = "Jira HTTP 500"
			}
			if !strings.Contains(string(raw), want) {
				t.Fatalf("missing reason: %s", raw)
			}
			state, e := s.State(context.Background())
			if e != nil {
				t.Fatal(e)
			}
			stateRaw, _ := json.Marshal(state)
			for _, v := range []string{token, email, body} {
				if strings.Contains(string(raw), v) || strings.Contains(string(stateRaw), v) {
					t.Fatalf("provider data leaked: %s / %s", raw, stateRaw)
				}
			}
		})
	}
}

func TestJiraConnectionCannotImportRepository(t *testing.T) {
	m := &memoryStore{state: domain.EmptyState()}
	s := New(m)
	exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "Product"}})
	exec(t, s, domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "jira", "enabled": true}})
	exec(t, s, domain.Command{Action: "create_jira_connection", ID: "c", ProductID: "p", Data: map[string]any{"name": "Issues", "base_url": "https://jira.example.com", "kind": "server", "token_ref": "file:/run/secrets/jira"}})
	reject(t, s, domain.Command{Action: "import_repository", ProductID: "p", Data: map[string]any{"connection_id": "c", "full_name": "owner/repo", "url": "https://example.com/owner/repo", "role": "APPLICATION", "default_branch": "main"}})
}

func TestJiraAnswerIsDroppedWhenAccessEndsDuringRequest(t *testing.T) {
	for name, stop := range map[string]func(*domain.State){
		"plugin off for the installation": func(st *domain.State) {
			st.PluginChoices = []domain.PluginChoice{{PluginID: "jira", Enabled: false}}
		},
		"plugin off for the Product": func(st *domain.State) {
			st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ProductID: "p"}, PluginID: "jira", Enabled: false})
		},
		"grant removed":   func(st *domain.State) { st.ConnectionGrants = nil },
		"nothing changed": func(*domain.State) {},
	} {
		t.Run(name, func(t *testing.T) {
			m := &memoryStore{state: domain.EmptyState()}
			s := New(m)
			answer := jiraReaderFunc(func(context.Context, []string) (map[string]jira.Issue, error) {
				stop(&m.state)
				return map[string]jira.Issue{"PROJ-1": {Title: "Jira title", Status: "Open"}}, nil
			})
			s.ConfigurePlugins(plugins.Config{JiraRead: func(ctx context.Context, _ jira.Reader, products []string, allowed func(*domain.State, string) bool, now time.Time) error {
				return s.ReadJiraIssues(ctx, answer, products, allowed, now)
			}})
			exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "Product"}})
			exec(t, s, domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "jira", "enabled": true}})
			exec(t, s, domain.Command{Action: "create_jira_connection", ID: "c", ProductID: "p", Data: map[string]any{"name": "Issues", "base_url": "https://jira.example.com", "kind": "server", "token_ref": "file:/run/secrets/jira"}})
			exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "Feature", "goal": "Goal", "jira_keys": []string{"PROJ-1"}}})
			events := len(m.state.Events)
			if e := jiraOf(s).Jobs[0].Run(context.Background(), s); e != nil {
				t.Fatal(e)
			}
			saved := len(feature(&m.state, "f").JiraIssues) > 0 && len(m.state.Events) > events
			untouched := len(feature(&m.state, "f").JiraIssues) == 0 && len(m.state.Events) == events
			if want := name == "nothing changed"; want && !saved || !want && !untouched {
				t.Fatalf("issues %+v, new events %d", feature(&m.state, "f").JiraIssues, len(m.state.Events)-events)
			}
		})
	}
}

func jiraOf(s *Service) plugin.Plugin {
	p, _ := s.pluginByID("jira")
	return p
}
