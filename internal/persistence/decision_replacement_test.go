package persistence

import (
	"context"
	"path/filepath"
	"testing"

	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
)

func TestDecisionReplacementPersistsScopedRows(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			var store application.Store
			if backend == "postgres" {
				store = retrievalPostgres(t)
			} else {
				s, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "decisions.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				store = s
			}
			svc := application.New(store)
			run := func(c domain.Command) domain.Memory {
				t.Helper()
				c.Actor = "agent"
				v, err := svc.Execute(ctx, c)
				if err != nil {
					t.Fatal(err)
				}
				if m, ok := v.(domain.Memory); ok {
					return m
				}
				return domain.Memory{}
			}
			run(domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "Product"}})
			run(domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "Gateway", "goal": "Certificate renewal"}})
			first := run(domain.Command{Action: "record_decision", FeatureID: "f", Data: map[string]any{"title": "Caddy", "reason": "Automatic renewal", "paths": []string{"deploy/Caddyfile"}}})
			second := run(domain.Command{Action: "record_decision", FeatureID: "f", Data: map[string]any{"title": "Keep Caddy", "reason": "Still fits", "replaces": first.ID}})
			state, err := store.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var old, current *domain.Memory
			for i := range state.Memories {
				if state.Memories[i].ID == first.ID {
					old = &state.Memories[i]
				}
				if state.Memories[i].ID == second.ID {
					current = &state.Memories[i]
				}
			}
			if old == nil || current == nil || old.Status != "replaced" || old.ReplacedBy != second.ID || current.Replaces != first.ID {
				t.Fatalf("persisted pair: %+v %+v", old, current)
			}
			out, err := svc.SearchContext(ctx, domain.ContextSearchRequest{ProductID: "p", Path: "deploy"})
			if err != nil || len(out.Decisions) != 2 || out.Decisions[0].ID != second.ID || out.Decisions[0].MatchedBy != "replaces" || out.Decisions[1].ID != first.ID {
				t.Fatalf("search: %+v %v", out, err)
			}
		})
	}
}
