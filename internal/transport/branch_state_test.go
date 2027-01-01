package transport_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"releasecontrol/internal/application"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/transport"
	"strings"
	"testing"
	"time"
)

func TestFeatureBranchStateHTTPAndScope(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "branch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Update(ctx, func(st *domain.State) error {
		st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}, {Meta: domain.Meta{ID: "private"}, Name: "Private", Visibility: "private", Owner: "human/owner"}}
		st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "F", Status: "planned"}, {Meta: domain.Meta{ID: "empty", ProductID: "p"}, Title: "Empty", Status: "planned"}, {Meta: domain.Meta{ID: "hidden", ProductID: "private"}, Title: "Hidden", Status: "planned"}}
		st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "i", ProductID: "p", FeatureID: "f"}, Title: "I", Status: "planned"}}
		st.GitObservations = []domain.GitObservation{{Meta: domain.Meta{ID: "o", ProductID: "p"}, IntegrationID: "i", RepositoryID: "repo", Branch: "work", HeadCommit: "head", MainCommit: "main", Ahead: 2, Status: "ahead", ObservedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Commits: []delivery.CommitInfo{{SHA: "secret-commit-list"}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	base := transport.New(application.New(store), transport.Options{AllowedHosts: []string{"example.com"}})
	get := func(id, scope string) (int, []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/features/"+id+"/branch-state", nil)
		products := []string{"p"}
		if scope == "none" {
			products = []string{"other"}
		}
		principal := auth.Principal{ID: "human/outsider", Kind: "human", Role: "member", Products: products, Permissions: []string{"read"}}
		recorder := httptest.NewRecorder()
		base.ServeHTTP(recorder, req.WithContext(auth.WithPrincipal(req.Context(), principal)))
		return recorder.Code, recorder.Body.Bytes()
	}
	code, body := get("f", "p")
	var out domain.FeatureBranchState
	if code != 200 || json.Unmarshal(body, &out) != nil || len(out.Items) != 1 || out.Items[0].HeadCommit != "head" || strings.Contains(string(body), "commits") || strings.Contains(string(body), "secret-commit-list") {
		t.Fatalf("visible read: %d %s", code, body)
	}
	code, body = get("empty", "p")
	if code != 200 || !strings.Contains(string(body), `"items":[]`) {
		t.Fatalf("empty branch state: %d %s", code, body)
	}
	var missingBody string
	for _, tc := range []struct{ id, products string }{{"unknown", "p"}, {"hidden", "p"}, {"f", "none"}} {
		code, body = get(tc.id, tc.products)
		if code != 404 || strings.Contains(string(body), "Private") {
			t.Fatalf("unavailable Feature %s: %d %s", tc.id, code, body)
		}
		var failure map[string]string
		if err := json.Unmarshal(body, &failure); err != nil {
			t.Fatal(err)
		}
		normalized := strings.ReplaceAll(failure["error"], `"`+tc.id+`"`, `"MISSING"`)
		if missingBody == "" {
			missingBody = normalized
		} else if normalized != missingBody {
			t.Fatalf("unavailable Features differ: %s / %s", missingBody, normalized)
		}
	}
	code, body = get("bad%20id", "p")
	if code != 422 {
		t.Fatalf("invalid ID: %d %s", code, body)
	}
}
