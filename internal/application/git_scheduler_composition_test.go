package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugins"
)

type compositionRefreshRaceStore struct {
	Store
	mutate func()
}

func TestCompositionRefreshSkipsOffProductAndContinues(t *testing.T) {
	s, m, provider := featurePatchFixture(t)
	exec(t, s, domain.Command{Action: "create_product", ID: "p2", Data: map[string]any{"name": "Second"}})
	exec(t, s, domain.Command{Action: "grant_connection", ProductID: "p2", Data: map[string]any{"connection_id": "conn"}})
	for _, repo := range []struct{ id, role string }{{"source2", "APPLICATION"}, {"gitops2", "GITOPS"}} {
		name := "owner/source"
		if repo.role == "GITOPS" {
			name = "owner/gitops"
		}
		exec(t, s, domain.Command{Action: "import_repository", ID: repo.id, ProductID: "p2", Data: map[string]any{"connection_id": "conn", "full_name": name, "role": repo.role, "default_branch": "main"}})
	}
	exec(t, s, domain.Command{Action: "create_feature", ID: "f2", ProductID: "p2", Data: map[string]any{"title": "Feature", "goal": "Goal"}})
	exec(t, s, domain.Command{Action: "create_integration", ID: "i2", FeatureID: "f2", Data: map[string]any{"title": "Slice", "objective": "Ship", "repositories": []string{"source2"}}})
	exec(t, s, domain.Command{Action: "create_application", ID: "component2", ProductID: "p2", Data: map[string]any{"name": "Component", "repository_id": "source2"}})
	exec(t, s, domain.Command{Action: "create_environment", ID: "dev2", ProductID: "p2", Data: map[string]any{"name": "Dev", "cluster": "local", "namespace": "dev2"}})
	exec(t, s, domain.Command{Action: "configure_component", ProductID: "p2", Data: map[string]any{"application_id": "component2", "connection_id": "conn", "workflow": "build.yml", "rebuild_missing": true, "image_repository": "ghcr.io/owner/component2"}})
	exec(t, s, domain.Command{Action: "configure_environment", ProductID: "p2", Data: map[string]any{"environment_id": "dev2", "application_id": "component2", "purpose": "DEV", "connection_id": "conn", "repository_id": "gitops2", "ref": "main", "path": "app2.yaml", "image_field": "spec.values.image.repository", "digest_field": "spec.values.image.tag", "allow_deploy": true, "gitops_mode": "PR"}})
	exec(t, s, domain.Command{Action: "record_integration_revision", ID: "rev2", IntegrationID: "i2", Data: map[string]any{"repository_id": "source2", "branch": "feature/work", "base_commit": shaBase, "head_commit": shaHead, "commits": []string{shaHead}}})
	exec(t, s, domain.Command{Action: "plan_composition", ID: "baseline2", ProductID: "p2", Data: map[string]any{"name": "Baseline", "environment_id": "dev2", "components": []domain.CompositionComponent{component("component2", "rev2")}}})
	exec(t, s, domain.Command{Action: "select_composition", ID: "baseline2"})
	for _, composition := range []string{"baseline", "baseline2"} {
		compositionByID(&m.state, composition).AutoRefresh = true
		parent := exec(t, s, domain.Command{Action: "reconcile_composition", ID: composition}).(domain.ExternalOperation)
		operationByID(&m.state, parent.ID).Status = "SUCCEEDED"
	}
	exec(t, s, domain.Command{Action: "record_integration_revision", ID: "rev2-new", IntegrationID: "i2", Data: map[string]any{"repository_id": "source2", "branch": "feature/work", "base_commit": shaBase, "head_commit": shaHead, "commits": []string{shaHead}}})
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
	m.state.PluginChoices = append(m.state.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ID: "off", ProductID: "p"}, PluginID: "delivery", Enabled: false})
	count := len(m.state.Operations)
	if err := s.ScheduleCompositionRefresh(context.Background(), time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if len(m.state.Operations) != count+1 || m.state.Operations[count].ProductID != "p2" {
		t.Fatalf("other Product was not refreshed: %+v", m.state.Operations[count:])
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	if err := s.RunGitScheduler(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("Git scheduler stopped early: %v", err)
	}
	m.state.PluginChoices[0].Enabled = true
	racing := NewWithProvider(&compositionRefreshRaceStore{Store: m, mutate: func() { m.state.PluginChoices[0].Enabled = false }}, provider)
	racing.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
	if err := racing.ScheduleCompositionRefresh(context.Background(), time.Now(), time.Minute); err != nil {
		t.Fatalf("switch during refresh stopped the pass: %v", err)
	}
	for _, op := range m.state.Operations[count+1:] {
		if op.Kind == "COMPOSE" && op.ProductID == "p" {
			t.Fatal("off Product refreshed after switch")
		}
	}
	m.state.PluginChoices[0].Enabled = true
	if err := s.ScheduleCompositionRefresh(context.Background(), time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if len(m.state.Operations) <= count+1 || m.state.Operations[len(m.state.Operations)-1].ProductID != "p" {
		t.Fatal("switched-on Product did not resume refresh")
	}
}

func (s *compositionRefreshRaceStore) View(ctx context.Context, fn func(*domain.State) error) error {
	st, err := s.Store.Read(ctx)
	if err != nil {
		return err
	}
	err = fn(&st)
	if s.mutate != nil {
		mutate := s.mutate
		s.mutate = nil
		mutate()
	}
	return err
}

func TestCompositionRefreshAllEligibleEnvironments(t *testing.T) {
	for _, race := range []bool{false, true} {
		name := "both stale"
		if race {
			name = "first selection races"
		}
		t.Run(name, func(t *testing.T) {
			s, m, provider := featurePatchFixture(t)
			flowEnvironment(t, s, "test", "TEST")
			flowPlan(t, s, "test-baseline", "test", "rev", "b1")
			parents := map[string]string{}
			for _, target := range []struct{ env, composition string }{{"dev", "baseline"}, {"test", "test-baseline"}} {
				compositionByID(&m.state, target.composition).AutoRefresh = true
				parent := exec(t, s, domain.Command{Action: "reconcile_composition", ID: target.composition}).(domain.ExternalOperation)
				operationByID(&m.state, parent.ID).Status = "SUCCEEDED"
				parents[target.env] = parent.ID
			}
			scheduler := s
			if race {
				scheduler = NewWithProvider(&compositionRefreshRaceStore{Store: m, mutate: func() {
					environmentByID(&m.state, "dev").SelectionGeneration++
				}}, provider)
			}
			before := len(m.state.Operations)
			if err := scheduler.ScheduleCompositionRefresh(context.Background(), time.Now(), time.Minute); err != nil {
				t.Fatal(err)
			}
			want := 2
			if race {
				want = 1
			}
			if got := len(m.state.Operations) - before; got != want {
				t.Fatalf("queued %d refreshes, want %d", got, want)
			}
			seen := map[string]bool{}
			for _, op := range m.state.Operations[before:] {
				if seen[op.EnvironmentID] || op.Kind != "COMPOSE" || op.SourceRetentionParentID != parents[op.EnvironmentID] {
					t.Fatalf("unexpected refresh: %+v", op)
				}
				seen[op.EnvironmentID] = true
				comp := compositionByID(&m.state, environmentByID(&m.state, op.EnvironmentID).DesiredCompositionID)
				if comp == nil || !comp.AutoRefresh || len(comp.RevisionSnapshots) != 2 || comp.RevisionSnapshots[0].ID != "a2" || comp.RevisionSnapshots[1].ID != "b2" {
					t.Fatalf("refresh did not capture latest revisions: %+v", comp)
				}
			}
			if !seen["test"] || (!race && !seen["dev"]) {
				t.Fatalf("missing refreshed environment: %v", seen)
			}
		})
	}
}
