package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"releasecontrol/internal/domain"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUIStateUnreadCollectionsAreEmpty(t *testing.T) {
	collections := []string{"builds", "deployments", "build_receipts", "feature_dependencies", "user_orchestrators", "product_agent_skills", "integration_executions", "execution_groups", "artifact_signatures", "deployment_receipts", "registry_inventories", "artifact_pins", "native_quarantines", "review_syncs", "delivery_build_runs", "jenkins_jobs"}
	uiTestStores(t, func(t *testing.T, store uiTestStore) {
		ctx := context.Background()
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for n, key := range collections {
			id := fmt.Sprintf("record-%d", n)
			doc := fmt.Sprintf(`{"id":%q,"product_id":"p"}`, id)
			var err error
			switch db := store.(type) {
			case *SQLiteStore:
				_, err = db.db.ExecContext(ctx, `INSERT INTO records(id,kind,product_id,document,position) VALUES (?,?,?,?,?)`, id, key, "p", doc, n+1)
			case *Store:
				_, err = db.pool.Exec(ctx, `INSERT INTO records(id,kind,product_id,document,position) VALUES ($1,$2,$3,$4,$5)`, id, key, "p", doc, n+1)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		out, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p"})
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]json.RawMessage
		if err = json.Unmarshal(b, &payload); err != nil {
			t.Fatal(err)
		}
		for _, key := range collections {
			var records []json.RawMessage
			if len(payload[key]) > 0 && json.Unmarshal(payload[key], &records) != nil || !slices.Contains(uiOmitted, key) || len(records) != 0 {
				t.Fatalf("%s carried records: %s", key, payload[key])
			}
		}
	})
}

func TestUIStateRefreshSelectionAcrossStores(t *testing.T) {
	uiTestStores(t, func(t *testing.T, store uiTestStore) {
		ctx := context.Background()
		now := time.Now().UTC()
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
			st.Features = []domain.Feature{{Meta: domain.Meta{ID: "open", ProductID: "p"}, Title: "Open", Status: "active"}, {Meta: domain.Meta{ID: "other", ProductID: "p"}, Title: "Other", Status: "active"}}
			st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "moved", ProductID: "p", FeatureID: "open"}, Title: "Moved", Status: "working"}, {Meta: domain.Meta{ID: "foreign", ProductID: "p", FeatureID: "other"}, Title: "Foreign", Status: "working"}}
			for n, item := range []struct{ id, kind, integration, environment, status string }{
				{"old-success", "REFRESH_GIT", "moved", "", "SUCCEEDED"},
				{"failed", "REFRESH_GIT", "moved", "", "FAILED"},
				{"pending", "REFRESH_GIT", "moved", "", "PENDING"},
				{"foreign-success", "REFRESH_GIT", "foreign", "", "SUCCEEDED"},
				{"runtime-old", "REFRESH_RUNTIME", "", "env", "SUCCEEDED"},
				{"runtime-new", "REFRESH_RUNTIME", "", "env", "RUNNING"},
			} {
				st.Operations = append(st.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: item.id, ProductID: "p", FeatureID: "other", CreatedAt: now.Add(time.Duration(n) * time.Second)}, Kind: item.kind, IntegrationID: item.integration, EnvironmentID: item.environment, Status: item.status})
				st.OperationSteps = append(st.OperationSteps, domain.OperationStep{Meta: domain.Meta{ID: "step-" + item.id, ProductID: "p"}, OperationID: item.id, Status: item.status})
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		out, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p", FeatureID: "open"})
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{}
		for _, op := range out.Operations {
			ids[op.ID] = true
		}
		if !ids["old-success"] || !ids["runtime-new"] || ids["failed"] || ids["pending"] || ids["foreign-success"] || ids["runtime-old"] {
			t.Fatalf("refresh selection: %v", ids)
		}
		for _, step := range out.OperationSteps {
			if !ids[step.OperationID] {
				t.Fatalf("step from omitted refresh: %s", step.OperationID)
			}
		}
		withoutFeature, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p"})
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range withoutFeature.Operations {
			if op.Kind == "REFRESH_GIT" {
				t.Fatal("Git refresh appeared without an open Feature")
			}
		}
	})
}

func TestUIStateOpenIntegrationsOutsideWindow(t *testing.T) {
	uiTestStores(t, func(t *testing.T, store uiTestStore) {
		ctx := context.Background()
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
			st.Features = []domain.Feature{{Meta: domain.Meta{ID: "open", ProductID: "p"}, Title: "Open", Status: "active"}, {Meta: domain.Meta{ID: "other", ProductID: "p"}, Title: "Other", Status: "active"}}
			st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: "old", ProductID: "p", FeatureID: "open"}, Title: "Old", Objective: "Full objective", Status: "working", Branches: []domain.Branch{{RepositoryID: "repo", Name: "work"}}})
			for n := 0; n <= uiCollectionLimit; n++ {
				st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: fmt.Sprintf("new-%04d", n), ProductID: "p", FeatureID: "other"}, Title: "Other", Objective: "Do not send", Status: "working", Commits: []domain.Commit{{RepositoryID: "repo", SHA: "one"}, {RepositoryID: "repo", SHA: "two"}}})
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		out, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p", FeatureID: "open"})
		if err != nil {
			t.Fatal(err)
		}
		var old, other *domain.Integration
		for n := range out.Integrations {
			i := &out.Integrations[n]
			if i.ID == "old" {
				old = i
			} else if i.FeatureID == "other" {
				other = i
			}
		}
		if old == nil || old.Objective != "Full objective" || len(old.Branches) != 1 {
			t.Fatal("old open Integration was not complete")
		}
		if out.Integrations[len(out.Integrations)-1].ID != "old" {
			t.Fatal("open Integration was not appended after the window")
		}
		if other == nil || other.Objective != "" || len(other.Commits) != 1 {
			t.Fatalf("other Integration was not short: %+v", other)
		}
		if !slices.Contains(out.Projection.Truncated, "integrations") {
			t.Fatal("1000 window was not marked")
		}
	})
}

func TestUIStateRefreshKindsHaveSeparateWindows(t *testing.T) {
	uiTestStores(t, func(t *testing.T, store uiTestStore) {
		ctx := context.Background()
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
			st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Open", Status: "active"}}
			for n := 0; n <= 100; n++ {
				integration := fmt.Sprintf("i-%03d", n)
				environment := fmt.Sprintf("e-%03d", n)
				st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: integration, ProductID: "p", FeatureID: "f"}, Title: integration, Status: "working"})
				st.Operations = append(st.Operations,
					domain.ExternalOperation{Meta: domain.Meta{ID: fmt.Sprintf("git-%03d", n), ProductID: "p"}, Kind: "REFRESH_GIT", IntegrationID: integration, Status: "SUCCEEDED"},
					domain.ExternalOperation{Meta: domain.Meta{ID: fmt.Sprintf("runtime-%03d", n), ProductID: "p"}, Kind: "REFRESH_RUNTIME", EnvironmentID: environment, Status: "RUNNING"})
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		out, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p", FeatureID: "f"})
		if err != nil {
			t.Fatal(err)
		}
		git, runtime := 0, 0
		for _, op := range out.Operations {
			switch op.Kind {
			case "REFRESH_GIT":
				git++
			case "REFRESH_RUNTIME":
				runtime++
			}
		}
		if git != 100 || runtime != 100 {
			t.Fatalf("refresh windows: Git=%d runtime=%d", git, runtime)
		}
	})
}

func TestUIStateOpenIntegrationSurvivesByteBudget(t *testing.T) {
	uiTestStores(t, func(t *testing.T, store uiTestStore) {
		ctx := context.Background()
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
			st.Features = []domain.Feature{{Meta: domain.Meta{ID: "open", ProductID: "p"}, Title: "Open", Status: "active"}}
			st.Integrations = []domain.Integration{
				{Meta: domain.Meta{ID: "other-old", ProductID: "p", FeatureID: "other"}, Title: strings.Repeat("a", 4<<20), Status: "working"},
				{Meta: domain.Meta{ID: "other-new", ProductID: "p", FeatureID: "other"}, Title: strings.Repeat("b", 4<<20), Status: "working"},
				{Meta: domain.Meta{ID: "open-i", ProductID: "p", FeatureID: "open"}, Title: "Open work", Objective: "Full objective", Status: "working"},
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		out, err := store.ReadUIState(ctx, domain.UIStateRequest{ProductID: "p", FeatureID: "open"})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Integrations) != 2 || out.Integrations[0].ID != "other-new" || out.Integrations[1].ID != "open-i" || out.Integrations[1].Objective != "Full objective" || !slices.Contains(out.Projection.Truncated, "integrations") {
			t.Fatalf("byte budget: %v, truncated %v", out.Integrations, out.Projection.Truncated)
		}
	})
}
