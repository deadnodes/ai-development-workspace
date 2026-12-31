package transport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/application"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/plugins"
)

func TestGitReaderOnlyHidesBuildAndDeliveryServerSurfaces(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "reader.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Update(ctx, func(st *domain.State) error {
		st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Reader"})
		st.GitHubConnections = append(st.GitHubConnections, domain.GitHubConnection{Meta: domain.Meta{ID: "gitlab"}, Config: delivery.Connection{ProviderKind: "gitlab"}})
		st.RegisteredRepositories = append(st.RegisteredRepositories, domain.RegisteredRepository{Meta: domain.Meta{ID: "repo"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	legacy := application.New(store)
	service := application.New(store)
	service.ConfigurePlugins(plugins.Config{})
	handler := New(service, Options{LocalAdmin: true})
	legacyHandler := New(legacy, Options{LocalAdmin: true})
	request := func(h http.Handler, path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil))
		return rec.Code, rec.Body.String()
	}
	tools, err := codeTools(ctx, handler)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "queue_build" || tool.Name == "deploy_build" || tool.Name == "list_pipelines" {
			t.Fatalf("off tool listed: %s", tool.Name)
		}
	}
	if status, body := request(handler, "/api/schema"); status != 200 || strings.Contains(body, `"const":"configure_component"`) || strings.Contains(body, `"const":"deploy_integration"`) {
		t.Fatalf("off schema: %d %s", status, body)
	}
	if status, body := request(handler, "/api/statuses"); status != 200 || strings.Contains(body, `"build":`) || strings.Contains(body, `"deployment":`) {
		t.Fatalf("off statuses: %d %s", status, body)
	}
	if status, body := request(handler, "/api/builds?product_id=p"); status != 422 || !strings.Contains(body, `Plugin \"Builds\" is off`) {
		t.Fatalf("off route: %d %s", status, body)
	}
	if status, body := request(handler, "/api/pipelines?product_id=p"); status != 422 || !strings.Contains(body, `Plugin \"Builds\" is off`) {
		t.Fatalf("off pipelines: %d %s", status, body)
	}
	if status, body := request(handler, "/api/environments/dev/state"); status != 422 || !strings.Contains(body, `Plugin \"Delivery\" is off`) {
		t.Fatalf("off environment state: %d %s", status, body)
	}
	if status, body := request(handler, "/api/public/prod-signatures/sha256:"+strings.Repeat("a", 64)); status != 422 || !strings.Contains(body, `Plugin \"Builds\" is off`) {
		t.Fatalf("off public signature: %d %s", status, body)
	}
	for _, name := range []string{"get_operation", "get_feature_graph", "get_integration_context"} {
		found := false
		for _, tool := range tools {
			if tool.Name == name {
				found = true
				if containsDeliveryWord(tool.Description) {
					t.Errorf("off MCP description %s: %s", name, tool.Description)
				}
			}
		}
		if !found {
			t.Errorf("core tool %s missing", name)
		}
	}
	active, err := service.ActivePlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"get_operation", "get_feature_graph", "get_integration_context", "GET /api/operations/{id}", "GET /api/features/{id}/graph", "GET /api/integrations/{id}/context"} {
		entry := agentguide.ToolGuideFiltered(name, "", pluginGuides(active), blockedGuides(service.PluginCatalog(), active)).(agentguide.ToolEntry)
		if containsDeliveryWord(entry.Purpose) {
			t.Errorf("off guide purpose %s: %s", name, entry.Purpose)
		}
	}
	_, offKit := request(handler, "/api/agent-kit")
	if strings.Contains(offKit, `"delivery_skill"`) || strings.Contains(offKit, `rcp-delivery`) {
		t.Fatalf("off kit includes delivery skill: %s", offKit)
	}
	_, legacyKit := request(legacyHandler, "/api/agent-kit")
	var before, after map[string]any
	if err := json.Unmarshal([]byte(legacyKit), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(offKit), &after); err != nil {
		t.Fatal(err)
	}
	if before["instructions"] == after["instructions"] {
		t.Fatal("off instructions did not change")
	}
	for _, name := range []string{"queue_build", "deploy_build"} {
		raw, _, err := codeRPC(ctx, handler, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"product_id": "p"}})
		if err != nil || !strings.Contains(string(raw), `Plugin \"`) {
			t.Fatalf("off MCP %s: %v %s", name, err, raw)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://localhost/api/tools/"+name, strings.NewReader(`{"product_id":"p"}`)))
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), `Plugin \"`) {
			t.Fatalf("off HTTP tool %s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	for _, call := range []map[string]any{
		{"name": "execute", "arguments": map[string]any{"action": "deploy_integration", "product_id": "p", "data": map[string]any{}}},
		{"name": "get_tool_guide", "arguments": map[string]any{}},
	} {
		raw, _, err := codeRPC(ctx, handler, "tools/call", call)
		if err != nil || call["name"] == "execute" && !strings.Contains(string(raw), `Plugin \"Delivery\" is off`) || call["name"] == "get_tool_guide" && strings.Contains(string(raw), `"queue_build"`) {
			t.Fatalf("off MCP surface %v: %v %s", call["name"], err, raw)
		}
	}
	rec := httptest.NewRecorder()
	command := httptest.NewRequest(http.MethodPost, "http://localhost/api/commands", strings.NewReader(`{"action":"configure_component","actor":"agent","product_id":"p","data":{}}`))
	command.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, command)
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), `Plugin \"Builds\" is off`) {
		t.Fatalf("off HTTP command: %d %s", rec.Code, rec.Body.String())
	}
	if status, body := request(handler, "/api/code-sdk/rcp.ts"); status != 200 || strings.Contains(body, "queue_build") {
		t.Fatalf("off SDK: %d", status)
	}
}

func containsDeliveryWord(value string) bool {
	value = strings.ToLower(value)
	for _, word := range []string{"composition", "deploy", "gitops", "artifact"} {
		if strings.Contains(value, word) {
			return true
		}
	}
	return false
}
