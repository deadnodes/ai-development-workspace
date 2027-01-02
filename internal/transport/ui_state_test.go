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
	"time"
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

func TestBrowserSnapshotETagIgnoresUnfinishedAndForeignRefreshes(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			var store application.Store
			if backend == "sqlite" {
				s, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "etag.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				store = s
			} else {
				s, err := persistence.Open(ctx, isolatedDatabase(t))
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				store = s
			}
			if err := store.Update(ctx, func(st *domain.State) error {
				st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
				st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Open", Status: "active"}, {Meta: domain.Meta{ID: "g", ProductID: "p"}, Title: "Other", Status: "active"}}
				st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "i", ProductID: "p", FeatureID: "f"}, Title: "I", Objective: "Full objective", Status: "working"}, {Meta: domain.Meta{ID: "j", ProductID: "p", FeatureID: "g"}, Title: "J", Objective: "Hidden objective", Status: "working", Commits: []domain.Commit{{RepositoryID: "repo", SHA: "one"}, {RepositoryID: "repo", SHA: "two"}}}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			handler := transport.New(application.New(store), transport.Options{AllowedHosts: []string{"example.com"}})
			read := func(tag string) (int, string) {
				t.Helper()
				r := httptest.NewRequest("GET", "/api/ui-state?product_id=p&feature_id=f", nil)
				r.Header.Set("If-None-Match", tag)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != 200 && w.Code != 304 {
					t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
				}
				return w.Code, w.Header().Get("ETag")
			}
			_, tag := read("")
			raw := httptest.NewRecorder()
			handler.ServeHTTP(raw, httptest.NewRequest("GET", "/api/ui-state?product_id=p&feature_id=f", nil))
			var payload struct {
				Integrations []map[string]json.RawMessage `json:"integrations"`
			}
			if err := json.Unmarshal(raw.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			for _, integration := range payload.Integrations {
				var id string
				_ = json.Unmarshal(integration["id"], &id)
				if id == "i" && integration["objective"] == nil {
					t.Fatal("open Integration was shortened")
				}
				if id == "j" {
					var commits []json.RawMessage
					if err := json.Unmarshal(integration["commits"], &commits); err != nil || len(commits) != 1 || len(integration) != 8 || integration["objective"] != nil {
						t.Fatalf("short HTTP Integration shape: %v, %v", integration, err)
					}
				}
			}
			mutate := func(id, integration, status string) {
				t.Helper()
				if err := store.Update(ctx, func(st *domain.State) error {
					st.Operations = append(st.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: id, ProductID: "p", FeatureID: "g"}, Kind: "REFRESH_GIT", IntegrationID: integration, Status: status})
					st.OperationSteps = append(st.OperationSteps, domain.OperationStep{Meta: domain.Meta{ID: "step-" + id, ProductID: "p"}, OperationID: id, Status: status})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if code, _ := read(tag); code != 304 {
					t.Fatalf("%s %s changed ETag", integration, status)
				}
			}
			advance := func(id, status string) {
				t.Helper()
				if err := store.Update(ctx, func(st *domain.State) error {
					for n := range st.Operations {
						if st.Operations[n].ID == id {
							st.Operations[n].Status = status
							st.Operations[n].Attempts++
							st.Operations[n].LeaseUntil = time.Now().UTC()
						}
					}
					for n := range st.OperationSteps {
						if st.OperationSteps[n].OperationID == id {
							st.OperationSteps[n].Status = status
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if code, _ := read(tag); code != 304 {
					t.Fatalf("%s %s changed ETag", id, status)
				}
			}
			mutate("foreign", "j", "PENDING")
			advance("foreign", "RUNNING")
			advance("foreign", "SUCCEEDED")
			mutate("open", "i", "PENDING")
			advance("open", "RUNNING")
			advance("open", "FAILED")
			if err := store.Update(ctx, func(st *domain.State) error {
				st.IntegrationExecutions = []domain.IntegrationExecution{{ID: "execution", ProductID: "p", IntegrationID: "i", DesiredState: "ready", State: "running", Fence: 1}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if code, _ := read(tag); code != 304 {
				t.Fatal("execution heartbeat changed ETag")
			}
			if err := store.Update(ctx, func(st *domain.State) error {
				heartbeat := time.Now().UTC()
				st.IntegrationExecutions[0].LastHeartbeat = &heartbeat
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if code, _ := read(tag); code != 304 {
				t.Fatal("later execution heartbeat changed ETag")
			}
			if err := store.Update(ctx, func(st *domain.State) error {
				st.Operations = append(st.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: "open-success", ProductID: "p", FeatureID: "g"}, Kind: "REFRESH_GIT", IntegrationID: "i", Status: "SUCCEEDED"})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if code, next := read(tag); code != 200 || next == tag {
				t.Fatal("successful open Feature refresh did not change ETag")
			}
		})
	}
}
