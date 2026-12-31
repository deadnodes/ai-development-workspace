package transport_test

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/transport"
	"testing"
)

func TestBrowserSnapshotUsesBoundedProjectionAndAuth(t *testing.T) {
	ctx := context.Background()
	store, e := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "ui.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	svc := application.New(store)
	_, e = svc.Execute(ctx, domain.Command{Action: "create_product", ID: "p", Actor: "test", Data: map[string]any{"name": "Product"}})
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(transport.New(svc, transport.Options{Token: "test-only"}))
	defer server.Close()
	get := func(path, token, etag string) (int, string, []byte) {
		t.Helper()
		r, _ := http.NewRequest("GET", server.URL+path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		r.Header.Set("If-None-Match", etag)
		resp, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("ETag"), b
	}
	code, _, _ := get("/api/ui-state?product_id=p", "", "")
	if code != 401 {
		t.Fatal("UI read bypassed auth")
	}
	code, tag, b := get("/api/ui-state?product_id=p", "test-only", "")
	if code != 200 || tag == "" {
		t.Fatalf("code %d: %s", code, b)
	}
	var out domain.UIState
	if e = json.Unmarshal(b, &out); e != nil {
		t.Fatal(e)
	}
	if out.Projection.Kind != "bounded_browser" || len(out.Products) != 1 || len(out.Events) != 0 {
		t.Fatal("unexpected projection")
	}
	code, _, b = get("/api/ui-state?product_id=p", "test-only", tag)
	if code != 304 || len(b) != 0 {
		t.Fatal("conditional UI snapshot failed")
	}
	code, _, _ = get("/api/ui-state?product_id=p&product_id=q", "test-only", "")
	if code != 400 {
		t.Fatal("ambiguous scope accepted")
	}
	full, e := store.Read(ctx)
	if e != nil || len(full.Events) != 1 {
		t.Fatal("full history not preserved")
	}
}

func TestBrowserSnapshotIsCompressedAndCarriesTheOpenFeature(t *testing.T) {
	ctx := context.Background()
	store, e := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "ui.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	svc := application.New(store)
	for _, c := range []domain.Command{
		{Action: "create_product", ID: "p", Actor: "test", Data: map[string]any{"name": "Product"}},
		{Action: "create_feature", ID: "f", ProductID: "p", Actor: "test", Data: map[string]any{"title": "Feature", "goal": "Goal", "jira_issues": []any{map[string]any{"key": "PROJ-1", "title": "Issue", "role": "idea", "status": "Open"}}}},
	} {
		if _, e = svc.Execute(ctx, c); e != nil {
			t.Fatal(e)
		}
	}
	server := httptest.NewServer(transport.New(svc, transport.Options{Token: "test-only"}))
	defer server.Close()
	get := func(path, encoding string) (domain.Feature, string) {
		t.Helper()
		r, _ := http.NewRequest("GET", server.URL+path, nil)
		r.Header.Set("Authorization", "Bearer test-only")
		r.Header.Set("Accept-Encoding", encoding)
		resp, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		body := io.Reader(resp.Body)
		if resp.Header.Get("Content-Encoding") == "gzip" {
			if body, e = gzip.NewReader(resp.Body); e != nil {
				t.Fatal(e)
			}
		}
		var out domain.UIState
		if e = json.NewDecoder(body).Decode(&out); e != nil || len(out.Features) != 1 {
			t.Fatalf("features %d, %v", len(out.Features), e)
		}
		return out.Features[0], resp.Header.Get("Content-Encoding")
	}
	open := "/api/ui-state?product_id=p&feature_id=f"
	for encoding, want := range map[string]string{"gzip, br": "gzip", "identity": "", "gzip;q=0": ""} {
		f, got := get(open, encoding)
		if got != want {
			t.Fatalf("Accept-Encoding %q answered %q", encoding, got)
		}
		if f.Goal != "Goal" || len(f.JiraIssues) != 1 || f.JiraIssues[0].Title != "Issue" || f.JiraIssues[0].Role != "idea" || f.JiraIssues[0].Status != "Open" {
			t.Fatalf("open Feature is not complete: %+v", f)
		}
	}
	// The page relies on this: without feature_id the record is short.
	if f, _ := get("/api/ui-state?product_id=p", "gzip"); f.Goal != "" || len(f.JiraIssues) != 0 {
		t.Fatalf("the Feature list is no longer short: %+v", f)
	}
}
