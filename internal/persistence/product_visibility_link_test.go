package persistence

import (
	"context"
	"path/filepath"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

func TestPrivateProductLinkedIdentityAcrossStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var store interface {
				Update(context.Context, func(*domain.State) error) error
				ReadProductAccess(context.Context, string) (bool, error)
				CountPrivateProducts(context.Context, string) (int, error)
			}
			if backend == "postgres" {
				store = retrievalPostgres(t)
			} else {
				s, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "state.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				store = s
			}
			if err := store.Update(context.Background(), func(st *domain.State) error {
				st.Products = []domain.Product{
					{Meta: domain.Meta{ID: "person-product"}, Visibility: "private", Owner: "human/person000"},
					{Meta: domain.Meta{ID: "account-product"}, Visibility: "private", Owner: "human/account000"},
					{Meta: domain.Meta{ID: "third-product"}, Visibility: "private", Owner: "human/third0000"},
					{Meta: domain.Meta{ID: "member-product"}, Visibility: "private", Owner: "human/fourth00", Members: []string{"human/account000"}},
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			person := auth.WithPrincipal(context.Background(), auth.Principal{ID: "human/person000", Kind: "human", FormerIDs: []string{"human/account000"}})
			account := auth.WithPrincipal(context.Background(), auth.Principal{ID: "human/account000", Kind: "human"})
			linkedAgent := auth.WithPrincipal(context.Background(), auth.Principal{ID: "agent/linked", Kind: "agent", Owner: "human/person000", FormerIDs: []string{"human/account000"}})
			serviceAgent := auth.WithPrincipal(context.Background(), auth.Principal{ID: "agent/service", Kind: "agent", Service: true, Owner: "human/person000", FormerIDs: []string{"human/account000"}})
			third := auth.WithPrincipal(context.Background(), auth.Principal{ID: "human/third0000", Kind: "human"})
			unknown := auth.WithPrincipal(context.Background(), auth.Principal{ID: "human/person000", Kind: "unknown"})
			for _, tc := range []struct {
				name string
				ctx  context.Context
				want map[string]bool
			}{
				{"before-link-account", account, map[string]bool{"account-product": true, "member-product": true}},
				{"linked-person", person, map[string]bool{"person-product": true, "account-product": true, "member-product": true}},
				{"linked-agent", linkedAgent, map[string]bool{"person-product": true, "account-product": true, "member-product": true}},
				{"service-agent-without-explicit-membership", serviceAgent, map[string]bool{}},
				{"unlinked-person", auth.WithPrincipal(context.Background(), auth.Principal{ID: "human/person000", Kind: "human"}), map[string]bool{"person-product": true}},
				{"after-unlink-account", account, map[string]bool{"account-product": true, "member-product": true}},
				{"third", third, map[string]bool{"third-product": true}},
				{"unknown-principal-kind", unknown, map[string]bool{}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					for _, id := range []string{"person-product", "account-product", "third-product", "member-product"} {
						visible, err := store.ReadProductAccess(tc.ctx, id)
						if err != nil || visible != tc.want[id] {
							t.Fatalf("%s visibility=%v, want %v, error=%v", id, visible, tc.want[id], err)
						}
					}
				})
			}
			for _, owner := range []string{"human/person000", "human/account000", "human/third0000"} {
				count, err := store.CountPrivateProducts(third, owner)
				if err != nil || count != 1 {
					t.Fatalf("count for %s = %d, error=%v", owner, count, err)
				}
			}
			if !auth.PersonIDMatches(serviceAgent, "human/person000") || !auth.PersonIDMatches(serviceAgent, "human/account000") {
				t.Fatal("service work identity lost its responsible person's IDs")
			}
			if err := store.Update(context.Background(), func(st *domain.State) error {
				st.Products[2].Members = []string{"agent/service"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"person-product", "account-product", "member-product"} {
				visible, err := store.ReadProductAccess(serviceAgent, id)
				if err != nil || visible {
					t.Fatalf("service agent gained implicit private access to %s: visible=%v error=%v", id, visible, err)
				}
			}
			visible, err := store.ReadProductAccess(serviceAgent, "third-product")
			if err != nil || !visible {
				t.Fatalf("explicit agent membership did not open private Product: visible=%v error=%v", visible, err)
			}
			count, err := store.CountPrivateProducts(serviceAgent, "agent/service")
			if err != nil || count != 1 {
				t.Fatalf("service agent private membership count=%d error=%v", count, err)
			}
		})
	}
}
