package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/url"
	"os"
	"path/filepath"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"slices"
	"strings"
	"testing"
	"time"
)

// Explicit opt-in read-only measurement against the operator's existing dataset.
func TestUIStateLargeInstallationReadOnly(t *testing.T) {
	url := os.Getenv("RCP_UI_READONLY_DATABASE_URL")
	if url == "" {
		t.Skip("RCP_UI_READONLY_DATABASE_URL not supplied")
	}
	pool, e := pgxpool.New(context.Background(), url)
	s := &Store{pool: pool}
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	start := time.Now()
	out, e := s.ReadUIState(context.Background(), domain.UIStateRequest{ProductID: "deadnodes"})
	if e != nil {
		t.Fatal(e)
	}
	b, e := json.Marshal(out)
	if e != nil {
		t.Fatal(e)
	}
	var sizes map[string]json.RawMessage
	_ = json.Unmarshal(b, &sizes)
	for k, v := range sizes {
		if len(v) > 100000 {
			t.Logf("%s=%d bytes", k, len(v))
		}
	}
	t.Logf("UI projection: %s, %d bytes, %d products, %d features, %d operations", time.Since(start), len(b), len(out.Products), len(out.Features), len(out.Operations))
	if len(out.RuntimeObservations) != 0 || len(out.Events) != 0 || len(out.Memories) != 0 {
		t.Fatal("unrequested raw history loaded")
	}
	if len(b) > 8<<20 {
		t.Fatal("oversize browser projection")
	}
}

func TestUIBudgetIncludesAppendedHistory(t *testing.T) {
	groups := map[string][]json.RawMessage{"products": {json.RawMessage(`{"id":"p","name":"P"}`)}, "events": {json.RawMessage(`{"id":"e","data":"` + strings.Repeat("x", 8<<20) + `"}`)}}
	p := uiProjection(domain.UIStateRequest{ProductID: "p"})
	if e := budgetUIGroups(groups, &p); e != nil {
		t.Fatal(e)
	}
	if len(groups["events"]) != 0 || len(groups["products"]) != 1 || !slices.Contains(p.Truncated, "events") {
		t.Fatal("appended audit escaped budget or mutable record removed")
	}
}

func TestUIBudgetMarksDroppedMemoryKind(t *testing.T) {
	groups := map[string][]json.RawMessage{
		"products": {json.RawMessage(`{"id":"p","name":"P"}`)},
		"memories": {json.RawMessage(`{"id":"d","kind":"decision","body":"` + strings.Repeat("x", 8<<20) + `"}`)},
	}
	p := uiProjection(domain.UIStateRequest{ProductID: "p"})
	if err := budgetUIGroups(groups, &p); err != nil {
		t.Fatal(err)
	}
	if len(groups["memories"]) != 0 || !slices.Contains(p.Truncated, "memories:decision") || slices.Contains(p.Truncated, "memories") {
		t.Fatalf("dropped decision truncation: %v", p.Truncated)
	}
}

func TestUIStateMemoryWindowPerKind(t *testing.T) {
	ctx := context.Background()
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var read func() (domain.UIState, error)
			if backend == "sqlite" {
				store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "memory-window.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				_, err = store.db.ExecContext(ctx, `INSERT INTO records(id,kind,product_id,feature_id,document,position) VALUES ('p','products','','','{"id":"p","name":"P"}',0),('f','features','p','','{"id":"f","product_id":"p","title":"F","status":"active"}',0),('decision','memories','p','f','{"id":"decision","product_id":"p","feature_id":"f","kind":"decision","title":"Old decision"}',1)`)
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 101; i++ {
					id := fmt.Sprintf("progress-%03d", i)
					doc := fmt.Sprintf(`{"id":%q,"product_id":"p","feature_id":"f","kind":"progress","title":%q}`, id, id)
					if _, err = store.db.ExecContext(ctx, `INSERT INTO records(id,kind,product_id,feature_id,document,position) VALUES (?,'memories','p','f',?,?)`, id, doc, i+2); err != nil {
						t.Fatal(err)
					}
				}
				read = func() (domain.UIState, error) {
					return store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p", FeatureID: "f"})
				}
			} else {
				dsn := os.Getenv("TEST_DATABASE_URL")
				if dsn == "" {
					t.Skip("TEST_DATABASE_URL not configured")
				}
				u, err := url.Parse(dsn)
				if err != nil || !strings.HasSuffix(u.Path, "_tests") {
					t.Fatal("dedicated *_tests database required")
				}
				admin, err := pgx.Connect(ctx, dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer admin.Close(ctx)
				schema := fmt.Sprintf("ui_memory_%d", time.Now().UnixNano())
				quoted := pgx.Identifier{schema}.Sanitize()
				if _, err = admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
					t.Fatal(err)
				}
				defer admin.Exec(ctx, "DROP SCHEMA "+quoted+" CASCADE")
				q := u.Query()
				q.Set("search_path", schema)
				u.RawQuery = q.Encode()
				store, err := Open(ctx, u.String())
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				_, err = store.pool.Exec(ctx, `INSERT INTO records(id,kind,product_id,feature_id,document,position) VALUES ('p','products','','','{"id":"p","name":"P"}',0),('f','features','p','','{"id":"f","product_id":"p","title":"F","status":"active"}',0),('decision','memories','p','f','{"id":"decision","product_id":"p","feature_id":"f","kind":"decision","title":"Old decision"}',1)`)
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 101; i++ {
					id := fmt.Sprintf("progress-%03d", i)
					doc := fmt.Sprintf(`{"id":%q,"product_id":"p","feature_id":"f","kind":"progress","title":%q}`, id, id)
					if _, err = store.pool.Exec(ctx, `INSERT INTO records(id,kind,product_id,feature_id,document,position) VALUES ($1,'memories','p','f',$2,$3)`, id, doc, i+2); err != nil {
						t.Fatal(err)
					}
				}
				read = func() (domain.UIState, error) {
					return store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p", FeatureID: "f"})
				}
			}
			out, err := read()
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Memories) != 101 || out.Memories[0].ID != "decision" || out.Memories[1].ID != "progress-001" || out.Memories[100].ID != "progress-100" {
				t.Fatalf("memory window lost a kind or position order: %d memories", len(out.Memories))
			}
			if !slices.Contains(out.Projection.Truncated, "memories:progress") || slices.Contains(out.Projection.Truncated, "memories:decision") || slices.Contains(out.Projection.Truncated, "memories") {
				t.Fatalf("truncation flags: %v", out.Projection.Truncated)
			}
		})
	}
}

func TestUIStateOmitsGitObservationHistories(t *testing.T) {
	for _, collection := range []string{"git_observations", "merge_request_observations", "commit_status_observations"} {
		if !slices.Contains(uiOmitted, collection) {
			t.Fatalf("UI state must omit scoped Git history collection %q", collection)
		}
	}
}

func TestUIStateOmitsSnapshotsWhileScopedReadRetainsThem(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "ui-observations.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	meta := domain.Meta{ID: "mr", ProductID: "p", Actor: "worker"}
	mr, err := json.Marshal(domain.MergeRequestObservation{Meta: meta, RepositoryID: "r", RegisteredRepositoryID: "registry", IID: 8, State: "opened", LastSeenAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	status, err := json.Marshal(domain.CommitStatusObservation{Meta: domain.Meta{ID: "status", ProductID: "p", Actor: "worker"}, RepositoryID: "r", RegisteredRepositoryID: "registry", CommitStatusSummary: delivery.CommitStatusSummary{SHA: "abc", State: "passed", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}, LastSeenAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(ctx, `INSERT INTO records(id,kind,product_id,document,position) VALUES ('p','products','', '{"id":"p","name":"P"}',0),('mr','merge_request_observations','p',?,0),('status','commit_status_observations','p',?,0)`, string(mr), string(status)); err != nil {
		t.Fatal(err)
	}
	ui, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ui.MergeRequestObservations) != 0 || len(ui.CommitStatusObservations) != 0 {
		t.Fatal("observation histories were included in UI projection")
	}
	scoped, err := store.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped.MergeRequestObservations) != 1 || len(scoped.CommitStatusObservations) != 1 {
		t.Fatal("scoped state read lost observation snapshots")
	}
}

func TestSQLiteRuntimeLatestKeyIncludesArgoApplication(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "ui-argo.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	docs := make([]string, 2)
	for i, app := range []string{"app-a", "app-b"} {
		v := domain.RuntimeSnapshot{Meta: domain.Meta{ID: fmt.Sprintf("snap-%d", i), ProductID: "p"}, EnvironmentID: "e", ApplicationID: "component", Runtime: delivery.RuntimeSnapshot{EnvironmentID: "e", ApplicationID: "component", ArgoCD: &delivery.RuntimeArgoCDSnapshot{Namespace: "argocd", Application: app}}}
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		docs[i] = string(b)
	}
	if _, err = store.db.ExecContext(ctx, `INSERT INTO records(id,kind,product_id,document,position) VALUES ('p','products','', '{"id":"p","name":"P"}',0),('snap-0','runtime_snapshots','p',?,1),('snap-1','runtime_snapshots','p',?,2)`, docs[0], docs[1]); err != nil {
		t.Fatal(err)
	}
	out, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.RuntimeSnapshots) != 2 {
		t.Fatalf("Argo targets collapsed in UI latest query: %d", len(out.RuntimeSnapshots))
	}
}

func TestSQLiteUIStateIncludesBoundedArgoSyncHistory(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "ui-argo-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err = store.db.ExecContext(ctx, `INSERT INTO records(id,kind,product_id,document,position) VALUES ('p','products','', '{"id":"p","name":"P"}',0)`); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 205; i++ {
		v := domain.ArgoCDSyncEvent{Meta: domain.Meta{ID: fmt.Sprintf("ev-%03d", i), ProductID: "p"}, EnvironmentID: "e", ApplicationID: "component", HistoryID: int64(i), DeployedAt: base.Add(time.Duration(i) * time.Minute)}
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		if _, err = store.db.ExecContext(ctx, `INSERT INTO records(id,kind,product_id,document,position) VALUES (?,'argocd_sync_events','p',?,?)`, v.ID, string(b), i+1); err != nil {
			t.Fatal(err)
		}
	}
	out, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.ArgoCDSyncEvents) != 200 || out.ArgoCDSyncEvents[0].ID != "ev-204" {
		t.Fatalf("browser Argo history not bounded to newest 200: %d", len(out.ArgoCDSyncEvents))
	}
}

func TestLocalUIStatePinsSelectedFeatureOutsideNavigationWindow(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "ui.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Update(ctx, func(st *domain.State) error {
		st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product"})
		st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: "older", ProductID: "p"}, Title: "Selected old feature", Goal: "Keep me", JiraKeys: []string{"RCP-22"}, Status: "active"})
		for i := 0; i < uiCollectionLimit+1; i++ {
			id := fmt.Sprintf("newer-%04d", i)
			st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: id, ProductID: "p"}, Title: id, Status: "active"})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, err := store.ReadUIState(ctx, domain.UIStateRequest{FeatureID: "older"})
	if err != nil {
		t.Fatal(err)
	}
	for _, feature := range out.Features {
		if feature.ID == "older" {
			if feature.Goal != "Keep me" || len(feature.JiraKeys) != 1 || feature.JiraKeys[0] != "RCP-22" {
				t.Fatal("selected feature was reduced to a navigation header")
			}
			return
		}
	}
	t.Fatal("selected older feature missing from bounded navigation projection")
}

func TestPostgresUIHeadersAndOperationAppendOrder(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	u, e := url.Parse(dsn)
	if e != nil || !strings.HasSuffix(u.Path, "_tests") {
		t.Fatal("dedicated *_tests database required")
	}
	ctx := context.Background()
	admin, e := pgx.Connect(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer admin.Close(ctx)
	schema := fmt.Sprintf("ui_read_%d", time.Now().UnixNano())
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, e = admin.Exec(ctx, "CREATE SCHEMA "+quoted); e != nil {
		t.Fatal(e)
	}
	defer admin.Exec(ctx, "DROP SCHEMA "+quoted+" CASCADE")
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	s, e := Open(ctx, u.String())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	_, e = s.pool.Exec(ctx, `INSERT INTO records(id,kind,product_id,feature_id,document,position) VALUES
 ('p','products','','','{"id":"p","name":"Product"}',0),
 ('other','products','','',jsonb_build_object('id','other','name','Other','description',repeat('x',9000000)),1),
 ('f','features','p','',jsonb_build_object('id','f','product_id','p','title','Selected','status','active','goal','Editable goal'),0),
 ('foreign','features','other','',jsonb_build_object('id','foreign','product_id','other','title','Foreign navigation','status','active','context',repeat('x',9000000)),1),
 ('refresh','operations','p','',jsonb_build_object('id','refresh','product_id','p','kind','REFRESH_GIT','status','SUCCEEDED'),300);
 INSERT INTO records(id,kind,product_id,feature_id,document,position) SELECT 'op'||lpad(n::text,3,'0'),'operations','p','',jsonb_build_object('id','op'||lpad(n::text,3,'0'),'product_id','p','kind','DEPLOY','status','SUCCEEDED'),n FROM generate_series(0,249) AS n;`)
	if e != nil {
		t.Fatal(e)
	}
	out, e := s.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p", FeatureID: "f"})
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(out)
	if len(b) > 100000 {
		t.Fatalf("unrelated full documents leaked: %d bytes", len(b))
	}
	for _, f := range out.Features {
		if f.ID == "f" && f.Goal != "Editable goal" {
			t.Fatal("selected editable feature lost full fields")
		}
		if f.ID == "foreign" && f.Context != "" {
			t.Fatal("foreign navigation includes full text")
		}
	}
	if len(out.Operations) != 201 || out.Operations[0].ID != "op050" || out.Operations[len(out.Operations)-1].ID != "refresh" {
		t.Fatal("newest window not restored to source append order")
	}
	latest := ""
	for _, o := range out.Operations {
		if o.Kind == "DEPLOY" {
			latest = o.ID
		}
	}
	if latest != "op249" {
		t.Fatal("UI reverse/slice would show old operation")
	}
}
