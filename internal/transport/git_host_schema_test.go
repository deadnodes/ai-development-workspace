package transport

import (
	"reflect"
	"testing"

	"releasecontrol/internal/plugins"
)

func TestGitHostActionsOwnTheirSchema(t *testing.T) {
	find := func(schema map[string]any, name string) map[string]any {
		for _, raw := range schema["oneOf"].([]any) {
			branch := raw.(map[string]any)
			if branch["properties"].(map[string]any)["action"].(map[string]any)["const"] == name {
				return branch
			}
		}
		return nil
	}
	active := CommandSchemaFor(plugins.Default(plugins.Config{}))
	bare := CommandSchemaFor(nil)
	for _, tc := range []struct {
		name     string
		required []string
	}{
		{"create_github_connection", []string{"name", "app_id", "installation_id", "private_key_ref", "owner"}},
		{"create_gitlab_connection", []string{"name", "base_url", "token_ref"}},
		{"create_gitea_connection", []string{"name", "base_url", "token_ref"}},
		{"create_forgejo_connection", []string{"name", "base_url", "token_ref"}},
	} {
		if find(bare, tc.name) != nil {
			t.Fatalf("%s remains in the core schema", tc.name)
		}
		branch := find(active, tc.name)
		if branch == nil {
			t.Fatalf("%s missing with plugins on", tc.name)
		}
		if got := branch["properties"].(map[string]any)["data"].(map[string]any)["required"]; !reflect.DeepEqual(got, tc.required) {
			t.Fatalf("%s required fields = %v", tc.name, got)
		}
		if got := branch["required"]; !reflect.DeepEqual(got, []string{"action", "data"}) {
			t.Fatalf("%s envelope = %v", tc.name, got)
		}
	}
	data := active["properties"].(map[string]any)["data"].(map[string]any)["properties"].(map[string]any)
	for _, name := range []string{"app_id", "installation_id"} {
		if got := data[name].(map[string]any)["type"]; got != "integer" {
			t.Fatalf("%s type = %v", name, got)
		}
	}
}
