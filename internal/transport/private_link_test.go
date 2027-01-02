package transport_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"releasecontrol/internal/application"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/transport"
)

func TestLinkedPrivateProductsThroughHTTPBothStores(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var store application.Store
			if backend == "sqlite" {
				s, err := persistence.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "data.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(s.Close)
				store = s
			} else {
				s, err := persistence.Open(context.Background(), isolatedDatabase(t))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(s.Close)
				store = s
			}
			service := application.New(store)
			handler := transport.New(service, transport.Options{AllowedHosts: []string{"rcp.example"}})
			personID, accountID, otherID := "human/12345678", "human/"+strings.Repeat("a", 43), "human/"+strings.Repeat("z", 43)
			principal := func(id, owner, kind string, former ...string) auth.Principal {
				return auth.Principal{ID: id, Owner: owner, Kind: kind, Role: "member", Products: []string{"*"}, Permissions: []string{"read", "write"}, FormerIDs: former}
			}
			person := principal(personID, personID, "human")
			account := principal(accountID, accountID, "human")
			linked := principal(personID, personID, "human", accountID)
			agent := principal("agent/one", personID, "agent", accountID)
			other := principal(otherID, otherID, "human")
			request := func(p auth.Principal, method, path, body string) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest(method, "https://rcp.example"+path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				r = r.WithContext(auth.WithPrincipal(r.Context(), p))
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w
			}
			create := func(p auth.Principal, id string) {
				t.Helper()
				body := `{"action":"create_product","id":"` + id + `","data":{"name":"` + id + `","visibility":"private"}}`
				w := request(p, "POST", "/api/commands", body)
				if w.Code != 200 {
					t.Fatalf("create %s: %d %s", id, w.Code, w.Body.String())
				}
			}
			create(person, "person-private")
			create(account, "account-private")
			create(linked, "linked-private")
			state, err := store.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range state.Products {
				if p.ID == "linked-private" && p.Owner != personID {
					t.Fatalf("new product owner %q", p.Owner)
				}
			}
			assertVisible := func(p auth.Principal, want ...string) {
				t.Helper()
				w := request(p, "GET", "/api/ui-state", "")
				if w.Code != 200 {
					t.Fatalf("state: %d %s", w.Code, w.Body.String())
				}
				var got struct {
					Products []domain.Product `json:"products"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				seen := map[string]bool{}
				for _, product := range got.Products {
					seen[product.ID] = true
				}
				if len(seen) != len(want) {
					t.Fatalf("visible %#v want %#v", seen, want)
				}
				for _, id := range want {
					if !seen[id] {
						t.Fatalf("%s hidden from %s", id, p.ID)
					}
				}
			}
			assertVisible(linked, "person-private", "account-private", "linked-private")
			assertVisible(agent, "person-private", "account-private", "linked-private")
			assertVisible(other)
			assertVisible(person, "person-private", "linked-private")
			assertVisible(account, "account-private")
		})
	}
}
