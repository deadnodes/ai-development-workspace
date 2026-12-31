package transport_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/transport"
)

func TestDecisionSearchHTTPReferences(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "route.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Update(ctx, func(st *domain.State) error {
		st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
		st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Gateway", Goal: "Renew certificates", Status: "planned"}}
		st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "d", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Caddy", Reason: "Automatic renewal", Paths: []string{"deploy/Caddyfile"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/context/search?product_id=p&path=deploy", nil)
	request.Host = "localhost"
	transport.New(application.New(store), transport.Options{}).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	var out domain.ContextSearchResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Decisions) != 1 || out.Decisions[0].MatchedBy != "path" || len(out.Features) != 1 || len(out.Items) != 0 {
		t.Fatalf("route: %+v", out)
	}
}
