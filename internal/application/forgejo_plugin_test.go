package application

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/buildregistry"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/plugins"
	giteaprovider "releasecontrol/internal/providers/gitea"
)

func forgejoPluginFixture(t *testing.T) (*Service, *persistence.SQLiteStore, string, string, string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "token fake-reader-token" {
			t.Errorf("unexpected provider request %s %s", r.Method, r.URL.Path)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/user":
			fmt.Fprint(w, `{"id":1,"login":"reader"}`)
		case "/api/v1/user/repos":
			w.Header().Set("X-Total-Count", "1")
			if r.URL.Query().Get("page") == "1" {
				fmt.Fprintf(w, `[{"id":42,"full_name":"owner/repo","default_branch":"main","clone_url":%q,"private":true}]`, "https://example.invalid/owner/repo.git")
			} else {
				fmt.Fprint(w, `[]`)
			}
		default:
			t.Errorf("unexpected provider path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	secretDir := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", secretDir)
	for name, content := range map[string][]byte{
		"token": []byte("fake-reader-token"),
		"ca":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
	} {
		if err := os.WriteFile(filepath.Join(secretDir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := persistence.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "forgejo-plugin.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	s := New(store)
	s.ConfigurePlugins(plugins.Config{Gitea: giteaprovider.New()})
	return s, store, server.URL, "file:" + filepath.Join(secretDir, "token"), "file:" + filepath.Join(secretDir, "ca")
}

func forgejoPluginRow(t *testing.T, s *Service, kind string) map[string]any {
	t.Helper()
	catalogue, err := s.Plugins(pluginAdminContext(), "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(catalogue)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row["id"] == kind {
			return row
		}
	}
	t.Fatalf("plugin %s missing from catalogue", kind)
	return nil
}

func TestForgejoOffConnectionRefusalPriority(t *testing.T) {
	s := New(&memoryStore{state: domain.EmptyState()})
	s.ConfigurePlugins(plugins.Config{Gitea: giteaprovider.New()})
	command := domain.Command{Action: "create_forgejo_connection", Data: map[string]any{"name": "Reader", "base_url": "https://git.example", "token_ref": "file:/run/secrets/reader"}}
	agent := pluginPrincipal("agent/worker", "agent", "member", []string{"*"})
	if _, err := s.Execute(agent, command); !errors.Is(err, auth.ErrForbidden) || err.Error() != "forbidden" {
		t.Fatalf("agent refusal = %v", err)
	}
	if _, err := s.Execute(pluginAdminContext(), command); err == nil || err.Error() != `Plugin "Forgejo" is off. An administrator can switch it on in Settings.` {
		t.Fatalf("administrator refusal = %v", err)
	}
}

func TestForgejoGiteaFirstConnectionFromZero(t *testing.T) {
	for _, kind := range []string{"forgejo", "gitea"} {
		t.Run(kind, func(t *testing.T) {
			s, store, base, token, ca := forgejoPluginFixture(t)
			ctx := context.Background()
			command := domain.Command{Action: "create_" + kind + "_connection", ID: "conn", Data: map[string]any{"name": "Reader", "base_url": base, "token_ref": token, "ca_ref": ca}}
			if row := forgejoPluginRow(t, s, kind); row["installation_on"] != false {
				t.Fatalf("new plugin is on: %+v", row)
			}
			// Connection creation rights are checked before the plugin gate for agents.
			agent := pluginPrincipal("agent/worker", "agent", "member", []string{"*"})
			if _, err := s.Execute(agent, command); !errors.Is(err, auth.ErrForbidden) {
				t.Fatalf("agent off refusal = %v, want forbidden", err)
			}
			if _, err := s.Execute(pluginAdminContext(), command); err == nil || !strings.Contains(err.Error(), `Plugin "`+strings.ToUpper(kind[:1])+kind[1:]+`" is off. An administrator can switch it on in Settings.`) {
				t.Fatalf("administrator off refusal = %v", err)
			}
			state, err := store.Read(ctx)
			if err != nil || len(state.GitHubConnections) != 0 {
				t.Fatalf("off connection persisted: %v %+v", err, state.GitHubConnections)
			}
			if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": kind, "enabled": true}}); err != nil {
				t.Fatal(err)
			}
			row := forgejoPluginRow(t, s, kind)
			kinds, ok := row["connection_kinds"].([]any)
			if row["installation_on"] != true || !ok || len(kinds) != 1 || row["existing_connections"] != nil {
				t.Fatalf("enabled catalogue: %+v", row)
			}
			form := kinds[0].(map[string]any)
			if form["kind"] != kind || form["action"] != command.Action || len(form["fields"].([]any)) != 4 {
				t.Fatalf("connection form: %+v", form)
			}
			if _, err := s.Execute(pluginAdminContext(), command); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Query(ctx, "test_connection", "conn"); err != nil {
				t.Fatalf("test connection: %v", err)
			}
			if _, err := s.Query(ctx, "discover_repositories", "conn"); err != nil {
				t.Fatalf("discover repositories: %v", err)
			}
			state, err = store.Read(ctx)
			if err != nil || len(state.RegisteredRepositories) != 1 || state.RegisteredRepositories[0].ProviderKind != kind {
				t.Fatalf("registered repository: %v %+v", err, state.RegisteredRepositories)
			}
			if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": kind, "enabled": false}}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Query(ctx, "discover_repositories", "conn"); !errors.Is(err, ErrPluginOff) || !strings.Contains(err.Error(), "An administrator can switch it on in Settings.") {
				t.Fatalf("off discovery = %v", err)
			}
			state, err = store.Read(ctx)
			if err != nil || len(state.GitHubConnections) != 1 || len(state.RegisteredRepositories) != 1 {
				t.Fatalf("off lost records: %v", err)
			}
			if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": kind, "enabled": true}}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Query(ctx, "discover_repositories", "conn"); err != nil {
				t.Fatalf("re-enabled discovery: %v", err)
			}
		})
	}
}

func TestForgejoGiteaExistingConnectionTurnsPluginOn(t *testing.T) {
	for _, kind := range []string{"forgejo", "gitea"} {
		t.Run(kind, func(t *testing.T) {
			s, store, base, token, _ := forgejoPluginFixture(t)
			if err := store.Update(context.Background(), func(st *domain.State) error {
				st.GitHubConnections = append(st.GitHubConnections, domain.GitHubConnection{Meta: domain.Meta{ID: "old"}, Config: delivery.Connection{ProviderKind: kind, APIURL: base, TokenRef: token}})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if row := forgejoPluginRow(t, s, kind); row["installation_on"] != true {
				t.Fatalf("existing connection did not enable plugin: %+v", row)
			}
		})
	}
}

func TestForgejoBuildConfigurationAndJobsSurviveGitPluginSwitch(t *testing.T) {
	s, store, base, token, ca := forgejoPluginFixture(t)
	ctx := pluginAdminContext()
	if _, err := s.Execute(ctx, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "Product"}}); err != nil {
		t.Fatal(err)
	}
	config := buildConfig()
	// A build connection names the same secret file by its bare name.
	config.Connections[0].APIURL, config.Connections[0].TokenRef = base, filepath.Base(token)
	buildClient := &fakeForgejo{head: strings.Repeat("a", 40)}
	if err := s.ConfigureBuilds(config, buildClient, &fakeBuildRegistry{err: buildregistry.ErrMissing}); err != nil {
		t.Fatal(err)
	}
	// The server marks builds as configured when it starts with a builds file.
	s.ConfigurePlugins(plugins.Config{Gitea: giteaprovider.New(), BuildsConfigured: true})
	if row := forgejoPluginRow(t, s, "forgejo"); row["installation_on"] != false {
		t.Fatalf("build config enabled git plugin: %+v", row)
	}
	first, err := s.QueueBuild(ctx, domain.QueueBuildRequest{ProductID: "p", ProfileID: "app", SHA: strings.Repeat("a", 40), RequestKey: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, func(st *domain.State) error {
		now := time.Now().UTC()
		st.Builds[0].Status = "RUNNING"
		st.Builds[0].StartedAt = &now
		st.Builds[0].StatusChangedAt = now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	beforeConfig, _ := json.Marshal(s.builds.config)
	before, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "forgejo", "enabled": true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "create_forgejo_connection", ID: "conn", Data: map[string]any{"name": "Reader", "base_url": base, "token_ref": token, "ca_ref": ca}}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"test_connection", "discover_repositories"} {
		if _, err := s.Query(ctx, query, "conn"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "forgejo", "enabled": false}}); err != nil {
		t.Fatalf("queued build blocked git plugin switch: %v", err)
	}
	if row := forgejoPluginRow(t, s, "forgejo"); row["installation_on"] != false {
		t.Fatalf("plugin stayed on: %+v", row)
	}
	second, err := s.QueueBuild(ctx, domain.QueueBuildRequest{ProductID: "p", ProfileID: "app", SHA: strings.Repeat("b", 40), RequestKey: "second"})
	if err != nil {
		t.Fatalf("queue while git plugin off: %v", err)
	}
	if second.ID == first.ID {
		t.Fatal("second build was not queued")
	}
	if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_plugin", Data: map[string]any{"plugin_id": "forgejo", "enabled": true}}); err != nil {
		t.Fatal(err)
	}
	afterConfig, _ := json.Marshal(s.builds.config)
	after, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeConfig) != string(afterConfig) || !reflect.DeepEqual(before.Builds[0], after.Builds[0]) || len(after.Builds) != 2 {
		t.Fatalf("build configuration or stored job changed: config %s -> %s; jobs %+v -> %+v", beforeConfig, afterConfig, before.Builds, after.Builds)
	}
}
