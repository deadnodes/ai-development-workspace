package application

import (
	"context"
	"errors"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

// This table records the connection creation rights before plugin ownership moves.
func TestGitConnectionCreationRights(t *testing.T) {
	actions := []struct {
		name string
		data map[string]any
	}{
		{"create_github_connection", map[string]any{"name": "GitHub", "app_id": 1, "installation_id": 2, "private_key_ref": "env:TEST_KEY", "owner": "owner"}},
		{"create_gitlab_connection", map[string]any{"name": "GitLab", "base_url": "https://gitlab.example", "token_ref": "file:/run/secrets/token"}},
		{"create_gitea_connection", map[string]any{"name": "Gitea", "base_url": "https://gitea.example", "token_ref": "file:/run/secrets/token"}},
		{"create_forgejo_connection", map[string]any{"name": "Forgejo", "base_url": "https://forgejo.example", "token_ref": "file:/run/secrets/token"}},
	}
	principals := []struct {
		name    string
		value   auth.Principal
		allowed bool
	}{
		{"instance admin", auth.Principal{ID: "human/admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin"}}, true},
		{"product admin", auth.Principal{ID: "human/product-admin", Kind: "human", Role: "admin", Products: []string{"p"}, Permissions: []string{"admin"}}, false},
		{"writer", auth.Principal{ID: "human/writer", Kind: "human", Role: "member", Products: []string{"p"}, Permissions: []string{"read", "write"}}, false},
		{"reader", auth.Principal{ID: "human/reader", Kind: "human", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}}, false},
		{"agent", auth.Principal{ID: "agent/worker", Kind: "agent", Role: "member", Products: []string{"p"}, Permissions: []string{"read", "write", "admin"}}, false},
		{"other product", auth.Principal{ID: "human/other", Kind: "human", Role: "admin", Products: []string{"q"}, Permissions: []string{"admin"}}, false},
	}
	for _, action := range actions {
		for _, principal := range principals {
			for _, withProduct := range []bool{false, true} {
				t.Run(action.name+"/"+principal.name+"/product="+map[bool]string{false: "none", true: "p"}[withProduct], func(t *testing.T) {
					s, store := fixture(t)
					store.state.PluginChoices = append(store.state.PluginChoices,
						domain.PluginChoice{PluginID: "gitea", Enabled: true},
						domain.PluginChoice{PluginID: "forgejo", Enabled: true})
					productID := ""
					if withProduct {
						productID = "p"
					}
					ctx := auth.WithPrincipal(context.Background(), principal.value)
					_, err := s.Execute(ctx, domain.Command{Action: action.name, ID: "connection", ProductID: productID, Data: action.data})
					if principal.allowed && err != nil {
						t.Fatal(err)
					}
					if !principal.allowed && !errors.Is(err, auth.ErrForbidden) {
						t.Fatalf("want forbidden, got %v", err)
					}
				})
			}
		}
	}
}
