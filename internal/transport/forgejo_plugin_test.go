package transport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"releasecontrol/internal/application"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/plugin"
)

type commandGateService struct {
	Service
	activeReads int
}

func (*commandGateService) PluginCatalog() []plugin.Plugin {
	return []plugin.Plugin{{ID: "forgejo", Title: "Forgejo", Owns: plugin.Owns{Commands: []string{"create_forgejo_connection"}}}}
}
func (s *commandGateService) ActivePlugins(context.Context) ([]plugin.Plugin, error) {
	s.activeReads++
	return nil, nil
}
func (*commandGateService) Plugins(context.Context, string) (any, error) { return nil, nil }

func TestCommandPluginOffReadsActiveStateOnlyForOwnedAction(t *testing.T) {
	svc := &commandGateService{}
	if err := commandPluginOff(context.Background(), svc, "create_product"); err != nil || svc.activeReads != 0 {
		t.Fatalf("core action: reads=%d err=%v", svc.activeReads, err)
	}
	if err := commandPluginOff(context.Background(), svc, "create_forgejo_connection"); err == nil || svc.activeReads != 1 {
		t.Fatalf("plugin action: reads=%d err=%v", svc.activeReads, err)
	}
}

func TestForgejoOffConnectionActionExplainsSettingsThroughHTTPAndMCP(t *testing.T) {
	store, err := persistence.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "forgejo-off.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := New(application.New(store), Options{})
	agent := auth.WithPrincipal(context.Background(), auth.Principal{ID: "agent/reader", Kind: "agent", Role: "member", Products: []string{"*"}, Permissions: []string{"read", "write"}})
	const want = `Plugin "Forgejo" is off. An administrator can switch it on in Settings.`
	const command = `{"action":"create_forgejo_connection","data":{"name":"Reader","base_url":"https://git.example","token_ref":"file:/run/secrets/reader"}}`
	req := httptest.NewRequest(http.MethodPost, "http://localhost/api/commands", strings.NewReader(command)).WithContext(agent)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var response struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusUnprocessableEntity || response.Error != want {
		t.Fatalf("HTTP off action: %d %s", rec.Code, rec.Body.String())
	}
	raw, _, err := codeRPC(agent, handler, "tools/call", map[string]any{"name": "execute", "arguments": map[string]any{"action": "create_forgejo_connection", "data": map[string]any{"name": "Reader", "base_url": "https://git.example", "token_ref": "file:/run/secrets/reader"}}})
	if err != nil || !strings.Contains(string(raw), `Plugin \"Forgejo\" is off. An administrator can switch it on in Settings.`) {
		t.Fatalf("MCP off action: %s, %v", raw, err)
	}
}
