package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/plugins"
)

// A new registered surface must either be assigned to a compiled plugin or
// deliberately added to the core inventory below.
func TestRegisteredSurfaceOwnership(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "ownership.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := application.New(store)
	svc.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
	all := svc.PluginCatalog()
	if err := store.Update(ctx, func(st *domain.State) error {
		for _, p := range all {
			st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ID: "choice-" + p.ID}, PluginID: p.ID, Enabled: true})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	active, err := svc.ActivePlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owned := map[string]map[string]bool{"commands": {}, "tools": {}, "routes": {}}
	for _, p := range all {
		for _, name := range p.Owns.Commands {
			owned["commands"][name] = true
		}
		for _, action := range p.Actions {
			owned["commands"][action.Name] = true
		}
		for _, name := range p.Owns.Tools {
			owned["tools"][name] = true
		}
		for _, name := range p.Owns.Routes {
			owned["routes"][name] = true
		}
	}
	core := map[string]map[string]bool{
		"commands": names(coreCommands),
		"tools":    names(coreTools),
		"routes":   names(coreRoutes),
	}
	check := func(kind string, registered []string) {
		t.Helper()
		missing := []string{}
		for _, name := range registered {
			if !owned[kind][name] && !core[kind][name] {
				missing = append(missing, name)
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			t.Errorf("registered %s without plugin owner or explicit core entry: %q", kind, missing)
		}
	}
	commandNames := []string{}
	for _, raw := range CommandSchemaFor(active)["oneOf"].([]any) {
		branch := raw.(map[string]any)
		name := branch["properties"].(map[string]any)["action"].(map[string]any)["const"].(string)
		commandNames = append(commandNames, name)
	}
	check("commands", commandNames)
	routes := []string{}
	handler := newServer(svc, Options{}, func(pattern string) { routes = append(routes, pattern) })
	check("routes", slices.Compact(routes))
	tools, err := codeTools(ctx, handler)
	if err != nil {
		t.Fatal(err)
	}
	toolNames := make([]string, 0, len(tools))
	for _, tool := range tools {
		toolNames = append(toolNames, tool.Name)
	}
	check("tools", toolNames)
}

func TestBuildDeliveryInUseCatalogueMatchesUnswitchedService(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "in-use.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Update(ctx, func(st *domain.State) error {
		st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product"})
		st.Builds = append(st.Builds, domain.Build{Meta: domain.Meta{ID: "b", ProductID: "p"}, Status: "SUCCEEDED"})
		st.Deployments = append(st.Deployments, domain.Deployment{Meta: domain.Meta{ID: "d", ProductID: "p"}, Status: "SUCCEEDED"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	legacy := application.New(store)
	configured := application.New(store)
	configured.ConfigurePlugins(plugins.Config{})
	legacyHTTP := New(legacy, Options{LocalAdmin: true})
	configuredHTTP := New(configured, Options{LocalAdmin: true})
	legacyTools, err := codeTools(ctx, legacyHTTP)
	if err != nil {
		t.Fatal(err)
	}
	configuredTools, err := codeTools(ctx, configuredHTTP)
	if err != nil {
		t.Fatal(err)
	}
	left, _ := json.Marshal(legacyTools)
	right, _ := json.Marshal(configuredTools)
	if !bytes.Equal(left, right) {
		t.Fatal("all-in-use MCP tools differ from unswitched service")
	}
	get := func(handler http.Handler, path string) []byte {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, recorder.Code, recorder.Body.String())
		}
		return recorder.Body.Bytes()
	}
	for _, path := range []string{"/api/schema", "/api/statuses", "/api/agent-kit"} {
		if before, after := get(legacyHTTP, path), get(configuredHTTP, path); !bytes.Equal(before, after) {
			t.Errorf("all-in-use %s differs from unswitched service", path)
		}
	}
	for _, name := range []string{"get_tool_guide", "get_agent_kit", "get_status_schema"} {
		args := map[string]any{}
		before, _, err := codeRPC(ctx, legacyHTTP, "tools/call", map[string]any{"name": name, "arguments": args})
		if err != nil {
			t.Fatal(err)
		}
		after, _, err := codeRPC(ctx, configuredHTTP, "tools/call", map[string]any{"name": name, "arguments": args})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Errorf("all-in-use %s differs from unswitched service", name)
		}
	}
}

func TestOffPipelineSources(t *testing.T) {
	for _, tc := range []struct {
		name, source, off string
		config            plugins.Config
		jenkins           bool
	}{
		{"jenkins", "jenkins", "Jenkins", plugins.Config{BuildsConfigured: true}, false},
		{"rcp", "rcp", "Builds", plugins.Config{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "pipeline.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := store.Update(ctx, func(st *domain.State) error {
				st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Reader"})
				st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ID: "jenkins-choice"}, PluginID: "jenkins", Enabled: tc.jenkins})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			svc := application.New(store)
			svc.ConfigurePlugins(tc.config)
			handler := New(svc, Options{LocalAdmin: true})
			want := `Plugin \"` + tc.off + `\" is off`
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://localhost/api/pipelines?product_id=p&source="+tc.source, nil))
			if recorder.Code != 422 || !strings.Contains(recorder.Body.String(), want) {
				t.Fatalf("HTTP source: %d %s", recorder.Code, recorder.Body.String())
			}
			if tc.source == "rcp" {
				raw, _, err := codeRPC(ctx, handler, "tools/call", map[string]any{"name": "list_pipelines", "arguments": map[string]any{"product_id": "p", "source": tc.source}})
				if err != nil || !strings.Contains(string(raw), want) {
					t.Fatalf("MCP source: %v %s", err, raw)
				}
			}
		})
	}
}

func TestBothOffPipelineSourcesThroughMCP(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "pipeline.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Update(ctx, func(st *domain.State) error {
		st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Reader"})
		st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ID: "jenkins-choice"}, PluginID: "jenkins", Enabled: false})
		st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ID: "builds-choice"}, PluginID: "builds", Enabled: false})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	svc := application.New(store)
	svc.ConfigurePlugins(plugins.Config{})
	handler := New(svc, Options{LocalAdmin: true})
	for _, tc := range []struct {
		name, source, off string
	}{
		{"jenkins", "jenkins", "Jenkins"},
		{"rcp", "rcp", "Builds"},
		{"no source", "", "Builds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"product_id": "p"}
			if tc.source != "" {
				args["source"] = tc.source
			}
			raw, _, err := codeRPC(ctx, handler, "tools/call", map[string]any{"name": "list_pipelines", "arguments": args})
			want := `Plugin \"` + tc.off + `\" is off`
			if err != nil || !strings.Contains(string(raw), want) {
				t.Fatalf("MCP source: %v %s", err, raw)
			}
		})
	}
}

func names(list string) map[string]bool {
	out := map[string]bool{}
	for _, name := range strings.Split(strings.ReplaceAll(list, "\n", "|"), "|") {
		if name = strings.TrimSpace(name); name != "" {
			out[name] = true
		}
	}
	return out
}

const coreCommands = `
add_blocker | add_check | add_product_member | adopt_product_ownership | answer_questions
ask_question | assign_integration | cancel_intelligence_task | classify_repository | complete_integration
create_application | create_environment | create_external_system | create_feature | create_gate
create_github_connection | create_gitlab_connection | create_integration | create_integration_branch | create_product
create_repository | create_system_relationship | decide_dependency | delete_agent_skill | delete_product
detach_repository | fill_features | grant_connection | handoff | import_repository
link_repository_history | move_feature | propose_dependency | protect_integration_revision | queue_intelligence_task
record_check_result | record_decision | record_discovery | record_finding | record_integration_revision
record_progress | refresh_integration_git | refresh_repository_git | register_user_orchestrator | remove_product_member
request_dependency_decision | request_idea_promotion | resolve_blocker | resolve_finding | review_feature
set_external_scope | set_idea_promotion | set_plugin | set_product_agent_roles | set_product_idle_policy
set_product_plugin | set_product_visibility | set_repository_default_product | start_integration | transition_integration
unassign_integration | unlink_repository_history | unregister_user_orchestrator | update_environment | update_external_system
update_feature | update_integration | upsert_agent_skill | upsert_code_index | withdraw_question
`
const coreTools = `
ack_execution_event | add_execution_group_member | claim_execution | claim_execution_event_delivery | create_backup
create_execution_group | create_integration_branch | delete_agent_skill | execute | export_workspace_configuration
get_agent_kit | get_agent_skill | get_attention_required | get_backup_capabilities | get_code_api
get_code_file_outline | get_code_index_status | get_code_map | get_context_excerpt | get_dependency_graph
get_execution_group | get_feature_graph | get_git_state | get_integration_context
get_intelligence_task | get_local_git_state | get_operation | get_product_configuration | get_project_context
get_question | get_state | get_status_schema | get_tool_guide | get_unlinked_git_commits
graph_neighbors | heartbeat_execution | import_workspace_configuration | list_commits | list_execution_events
list_executions | list_merge_requests | list_pipelines | list_plugins | list_questions
list_unlinked_work | match_local_repositories | next_work | plan_local_git_sync | protect_integration_revision
raise_unstaffed_feature_events | record_local_git_sync | release_execution | remove_execution_group_member | report_execution
report_turn_end | report_turn_start | resolve_execution_event | restore_backup | resume
scan_workspace | search_code | search_context | search_product_knowledge | set_desired_state
set_execution_group_harness | set_product_agent_roles | set_product_idle_policy | set_product_stalled_timeout | set_project_knowledge
status_overview | sync_pull_request_review | takeover_execution | upsert_agent_skill | upsert_code_index
upsert_product_knowledge
`
const coreRoutes = `
/ | /mcp | GET /api/agent-kit | GET /api/attention | GET /api/code-sdk/rcp.ts
GET /api/code/map | GET /api/code/outline | GET /api/code/repositories | GET /api/code/search | GET /api/code/status
GET /api/commits | GET /api/connections/{id}/repositories | GET /api/context/excerpt | GET /api/context/graph | GET /api/context/search
GET /api/execution-groups/{id} | GET /api/features/{id}/branch-state | GET /api/features/{id}/context | GET /api/features/{id}/graph | GET /api/integrations/{id}/context
GET /api/integrations/{id}/git | GET /api/intelligence-tasks/{id} | GET /api/merge-requests | GET /api/next-work | GET /api/operations/{id}
GET /api/pipelines | GET /api/plugins | GET /api/products/{id}/configuration | GET /api/products/{id}/context | GET /api/products/{id}/dependency-graph
GET /api/products/{id}/execution-events | GET /api/products/{id}/executions | GET /api/products/{id}/knowledge/search | GET /api/products/{id}/local-checkouts/{checkout}/git | GET /api/products/{id}/supervisor-orchestrators
GET /api/products/{id}/unlinked-git-commits | GET /api/products/{id}/workspace-config | GET /api/questions | GET /api/questions/{id} | GET /api/repositories/{id}/branches
GET /api/schema | GET /api/state | GET /api/status-overview | GET /api/statuses | GET /api/tools
GET /api/ui-state | GET /api/unlinked-work | GET /healthz | POST /api/backups/export | POST /api/backups/restore
POST /api/code/index | POST /api/commands | POST /api/connections/{id}/test | POST /api/local-git/plan | POST /api/local-git/record
POST /api/products/{id}/knowledge | POST /api/products/{id}/knowledge/nodes | POST /api/reviews/sync | POST /api/tools/{name} | POST /api/workspaces/import
POST /api/workspaces/match | POST /api/workspaces/scan
`
