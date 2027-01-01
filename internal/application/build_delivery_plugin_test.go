package application

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/buildregistry"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/plugins"
)

func TestBuildDeliverySwitchBusyAndNeeds(t *testing.T) {
	s, store := fixture(t)
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
	admin := pluginAdminContext()
	store.state.Products[0].Owner = "human/admin"
	turn := func(action, pluginID, productID string, enabled bool) error {
		_, err := s.Execute(admin, domain.Command{Action: action, ProductID: productID, Actor: "human/admin", Data: map[string]any{"plugin_id": pluginID, "enabled": enabled}})
		return err
	}
	store.state.Products = append(store.state.Products, domain.Product{Meta: domain.Meta{ID: "other"}, Owner: "human/admin"})
	store.state.Builds = append(store.state.Builds, domain.Build{Meta: domain.Meta{ID: "b", ProductID: "other"}, ProfileID: "profile", Status: "RUNNING"})
	if err := turn("set_product_plugin", "builds", "p", false); err != nil {
		t.Fatalf("other Product's build blocked switch: %v", err)
	}
	if err := turn("set_plugin", "builds", "", false); err == nil || !strings.Contains(err.Error(), "build b (profile) is running") {
		t.Fatalf("installation busy refusal = %v", err)
	}
	if s.Enabled(&store.state, "delivery", "p") {
		t.Fatal("delivery should stop with Product Builds")
	}
	listing, err := s.Plugins(admin, "p")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(listing)
	if !strings.Contains(string(raw), `"installation_on":true,"product_on":false`) || !strings.Contains(string(raw), `"stopped_by":"Builds"`) {
		t.Fatalf("effective plugin listing: %s", raw)
	}
	if err := turn("set_product_plugin", "builds", "p", true); err != nil {
		t.Fatal(err)
	}
	if !s.Enabled(&store.state, "delivery", "p") {
		t.Fatal("delivery should resume with Builds")
	}
	store.state.Deployments = append(store.state.Deployments, domain.Deployment{Meta: domain.Meta{ID: "d", ProductID: "p"}, Status: "MERGING"})
	if err := turn("set_product_plugin", "builds", "p", false); err == nil || !strings.Contains(err.Error(), "deployment d is running") {
		t.Fatalf("dependent delivery busy refusal = %v", err)
	}
	if err := turn("set_product_plugin", "delivery", "p", false); err == nil || !strings.Contains(err.Error(), "deployment d is running") {
		t.Fatalf("delivery busy refusal = %v", err)
	}
	store.state.Deployments[0].Status = "SUCCEEDED"
	store.state.Operations = append(store.state.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: "git", ProductID: "p"}, Kind: "REFRESH_GIT", Status: "RUNNING"})
	store.state.ArtifactSignatures = append(store.state.ArtifactSignatures, domain.ArtifactSignature{Meta: domain.Meta{ID: "sig", ProductID: "p"}, Status: "PENDING"})
	store.state.WorkerAttempts = append(store.state.WorkerAttempts, domain.WorkerAttempt{Meta: domain.Meta{ID: "attempt", ProductID: "p"}, Status: "RUNNING"})
	if err := turn("set_product_plugin", "delivery", "p", false); err != nil {
		t.Fatalf("inactive work blocked switch: %v", err)
	}
	if err := turn("set_product_plugin", "builds", "p", false); err != nil {
		t.Fatal(err)
	}
	if err := turn("set_product_plugin", "builds", "p", true); err != nil || s.Enabled(&store.state, "delivery", "p") {
		t.Fatalf("explicit Delivery off did not persist: %v", err)
	}
}

func TestPluginAttentionRespectsProductSwitches(t *testing.T) {
	s, store, _, _ := buildFixture(t)
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
	old := time.Now().UTC().Add(-time.Hour)
	store.state.Builds = append(store.state.Builds, domain.Build{Meta: domain.Meta{ID: "failed-build", ProductID: "p"}, Status: "RECONCILIATION_REQUIRED", StatusChangedAt: old})
	store.state.Deployments = append(store.state.Deployments, domain.Deployment{Meta: domain.Meta{ID: "stale-deployment", ProductID: "p"}, Status: "RECONCILIATION_REQUIRED", StatusChangedAt: old})
	store.state.Operations = append(store.state.Operations,
		domain.ExternalOperation{Meta: domain.Meta{ID: "failed-delivery", ProductID: "p", CreatedAt: old}, Kind: "COMPOSE", Status: "FAILED"},
		domain.ExternalOperation{Meta: domain.Meta{ID: "failed-git", ProductID: "p", CreatedAt: old}, Kind: "REFRESH_REPOSITORY_GIT", RepositoryID: "repo", Status: "FAILED"},
	)
	store.state.Memories = append(store.state.Memories, domain.Memory{Meta: domain.Meta{ID: "open-question", ProductID: "p"}, Kind: "question", Status: "open", Title: "Decision needed", Question: &domain.QuestionDetails{AddressedTo: "local"}})
	check := func(want, absent []string) {
		t.Helper()
		value, err := s.Query(context.Background(), "list_attention", "p")
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, item := range value.([]map[string]any) {
			seen[item["id"].(string)] = true
		}
		for _, id := range want {
			if !seen[id] {
				t.Fatalf("missing %s: %v", id, value)
			}
		}
		for _, id := range absent {
			if seen[id] {
				t.Fatalf("unexpected %s: %v", id, value)
			}
		}
	}
	check([]string{"failed-build", "stale-deployment", "failed-delivery", "failed-git", "question:open-question"}, nil)
	store.state.PluginChoices = append(store.state.PluginChoices,
		domain.PluginChoice{Meta: domain.Meta{ProductID: "p"}, PluginID: "builds", Enabled: false},
		domain.PluginChoice{Meta: domain.Meta{ProductID: "p"}, PluginID: "delivery", Enabled: false},
	)
	check([]string{"failed-git", "question:open-question"}, []string{"failed-build", "stale-deployment", "failed-delivery"})
}

func TestPipelineRespectsProductDeliverySwitch(t *testing.T) {
	s, store, _, _ := buildFixture(t)
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
	queued := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	buildFinished := queued.Add(2 * time.Minute)
	deployFinished := queued.Add(7 * time.Minute)
	store.state.Builds = append(store.state.Builds, domain.Build{
		Meta: domain.Meta{ID: "successful-build", ProductID: "p", CreatedAt: queued}, ProfileID: "app", Status: "SUCCEEDED", CIState: "success", QueuedAt: queued, FinishedAt: &buildFinished,
	})
	store.state.Deployments = append(store.state.Deployments, domain.Deployment{
		Meta: domain.Meta{ID: "failed-deployment", ProductID: "p", CreatedAt: queued.Add(3 * time.Minute)}, BuildID: "successful-build", ProfileID: "app", EnvironmentID: "dev", Status: "FAILED", FinishedAt: &deployFinished,
	})
	list := func(query string) domain.PipelinePage {
		t.Helper()
		page, err := s.ListPipelines(context.Background(), domain.ListPipelinesRequest{ProductID: "p", Query: query})
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	hasDeployStage := func(stages []domain.PipelineStage) bool {
		for _, stage := range stages {
			if stage.Kind == "deploy" {
				return true
			}
		}
		return false
	}
	on := list("")
	if len(on.Items) != 1 || on.Items[0].Status != "failed" || len(on.Items[0].Deployments) != 1 || on.Items[0].Deployments[0].ID != "failed-deployment" || len(on.Environments) != 1 || on.Environments[0] != "dev" || !hasDeployStage(on.Items[0].Stages) || on.Items[0].FinishedAt == nil || !on.Items[0].FinishedAt.Equal(deployFinished) || on.Items[0].DurationSeconds != 420 {
		t.Fatalf("delivery on pipeline: %+v", on)
	}
	if got := list("failed-deployment"); len(got.Items) != 1 {
		t.Fatalf("delivery on deployment search: %+v", got)
	}
	store.state.PluginChoices = append(store.state.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ProductID: "p"}, PluginID: "delivery", Enabled: false})
	off := list("")
	if len(off.Items) != 1 || off.Items[0].Status != "success" || len(off.Items[0].Deployments) != 0 || len(off.Environments) != 0 || hasDeployStage(off.Items[0].Stages) || off.Items[0].FinishedAt == nil || !off.Items[0].FinishedAt.Equal(buildFinished) || off.Items[0].DurationSeconds != 120 {
		t.Fatalf("delivery off pipeline: %+v", off)
	}
	if got := list("failed-deployment"); len(got.Items) != 0 {
		t.Fatalf("delivery off deployment search: %+v", got)
	}
	if got := list("successful-build"); len(got.Items) != 1 {
		t.Fatalf("delivery off build search: %+v", got)
	}
}

func TestProductOffChecksDerivedCommandScope(t *testing.T) {
	s, store, _, _ := buildFixture(t)
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
	store.state.Products = append(store.state.Products, domain.Product{Meta: domain.Meta{ID: "other"}, Name: "Other"})
	store.state.PluginChoices = append(store.state.PluginChoices,
		domain.PluginChoice{PluginID: "builds", Meta: domain.Meta{ProductID: "p"}, Enabled: false},
		domain.PluginChoice{PluginID: "delivery", Meta: domain.Meta{ProductID: "p"}, Enabled: false})
	store.state.Compositions = append(store.state.Compositions, domain.Composition{Meta: domain.Meta{ID: "comp", ProductID: "p"}})
	store.state.Operations = append(store.state.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: "op", ProductID: "p"}})
	if kit, err := s.AgentKit(context.Background(), "p"); err != nil || kit.DeliverySkill.Name != "rcp-delivery" {
		t.Fatalf("Product switch hid installation skill: %v", err)
	}
	if _, err := s.AgentSkill(context.Background(), "p", "rcp-delivery"); err != nil {
		t.Fatalf("Product switch hid skill lookup: %v", err)
	}
	if _, err := s.QueueBuild(context.Background(), domain.QueueBuildRequest{ProductID: "p", ProfileID: "app"}); err == nil || !strings.Contains(err.Error(), "Plugin \"Builds\" is off for this Product") {
		t.Errorf("direct QueueBuild = %v", err)
	}
	if _, err := s.DeployBuild(context.Background(), domain.DeployBuildRequest{ProductID: "p", BuildID: "b", EnvironmentID: "dev"}); err == nil || !strings.Contains(err.Error(), "Plugin \"Delivery\" is off for this Product") {
		t.Errorf("direct DeployBuild = %v", err)
	}
	for _, command := range []domain.Command{
		{Action: "configure_component", ProductID: "p", Data: map[string]any{}},
		{Action: "configure_component", FeatureID: "f", Data: map[string]any{}},
		{Action: "configure_component", IntegrationID: "i", Data: map[string]any{}},
		{Action: "deploy_integration", ProductID: "p", Data: map[string]any{}},
		{Action: "deploy_integration", FeatureID: "f", Data: map[string]any{}},
		{Action: "create_hotfix", FeatureID: "f", Data: map[string]any{"title": "Fix", "objective": "Fix"}},
		{Action: "deploy_integration", IntegrationID: "i", Data: map[string]any{"environment_id": "dev"}},
		{Action: "select_composition", ID: "comp", Data: map[string]any{}},
		{Action: "record_runtime_observation", ID: "op", Data: map[string]any{}},
	} {
		command.Actor = "agent"
		owner := "Delivery"
		if command.Action == "configure_component" {
			owner = "Builds"
		}
		if _, err := s.Execute(context.Background(), command); err == nil || !strings.Contains(err.Error(), "Plugin \""+owner+"\" is off for this Product") {
			t.Errorf("%s did not use derived Product switch: %v", command.Action, err)
		}
	}
	for _, action := range []string{"configure_component", "deploy_integration"} {
		_, err := s.Execute(context.Background(), domain.Command{Action: action, Actor: "agent", ProductID: "other", Data: map[string]any{}})
		if err != nil && strings.Contains(err.Error(), "Plugin ") {
			t.Errorf("other Product %s was switched off: %v", action, err)
		}
	}
}

func TestOwnedCommandsNeedProductFeatureOrIntegrationScope(t *testing.T) {
	s, store := fixture(t)
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
	store.state.PluginChoices = append(store.state.PluginChoices,
		domain.PluginChoice{PluginID: "builds", Meta: domain.Meta{ProductID: "p"}, Enabled: false},
		domain.PluginChoice{PluginID: "delivery", Meta: domain.Meta{ProductID: "p"}, Enabled: false})
	for _, p := range s.PluginCatalog() {
		if p.ID != "builds" && p.ID != "delivery" {
			continue
		}
		for _, action := range p.Owns.Commands {
			t.Run(action, func(t *testing.T) {
				before := len(store.state.Events)
				_, err := s.Execute(context.Background(), domain.Command{Action: action, ID: "f", Actor: "agent", Data: map[string]any{}})
				if err == nil || len(store.state.Events) != before {
					t.Fatalf("unscoped owned command started: %v", err)
				}
			})
		}
	}
}

func TestUnknownOwnedCommandScopeDependsOnProductSwitch(t *testing.T) {
	s, store := fixture(t)
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true})
	command := domain.Command{Action: "configure_component", FeatureID: "missing", Actor: "agent", Data: map[string]any{}}
	if _, err := s.Execute(context.Background(), command); err == nil || strings.Contains(err.Error(), "product_id, feature_id or integration_id required") {
		t.Fatalf("missing Feature changed an unswitched installation: %v", err)
	}
	store.state.PluginChoices = append(store.state.PluginChoices, domain.PluginChoice{PluginID: "builds", Meta: domain.Meta{ProductID: "p"}, Enabled: false})
	if _, err := s.Execute(context.Background(), command); err == nil || !strings.Contains(err.Error(), "product_id, feature_id or integration_id required") {
		t.Fatalf("missing Feature with an off Product = %v", err)
	}
}

func TestCommandProductPrefersIntegrationToFeature(t *testing.T) {
	st := domain.EmptyState()
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "feature-product"}}}
	st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "i", ProductID: "integration-product"}}}
	if got := commandProduct(&st, domain.Command{FeatureID: "f", IntegrationID: "i"}); got != "integration-product" {
		t.Fatalf("command Product = %q", got)
	}
}

func TestBuildDeliveryBusySwitchMatrix(t *testing.T) {
	type busyCase struct {
		name, pluginID string
		add            func(*domain.State)
	}
	cases := []busyCase{}
	for _, status := range []string{"QUEUED", "DISPATCHED", "RUNNING", "RECONCILIATION_REQUIRED"} {
		cases = append(cases, busyCase{
			"build " + status, "builds", func(st *domain.State) {
				st.Builds = append(st.Builds, domain.Build{Meta: domain.Meta{ID: "b", ProductID: "p"}, Status: status})
			},
		})
	}
	for _, status := range []string{"PENDING_CHECKS", "PROPOSING", "MERGING", "VERIFYING_ROLLOUT", "RECONCILIATION_REQUIRED"} {
		cases = append(cases, busyCase{
			"deployment " + status, "delivery", func(st *domain.State) {
				st.Deployments = append(st.Deployments, domain.Deployment{Meta: domain.Meta{ID: "d", ProductID: "p"}, Status: status})
			},
		})
	}
	cases = append(cases, []busyCase{
		{"worker job", "builds", func(st *domain.State) {
			st.WorkerJobs = append(st.WorkerJobs, domain.WorkerJob{Meta: domain.Meta{ID: "j", ProductID: "p"}, Status: "CLAIMED"})
		}},
		{"publication", "builds", func(st *domain.State) {
			st.WorkerJobs = append(st.WorkerJobs, domain.WorkerJob{Meta: domain.Meta{ID: "j", ProductID: "p"}, Capability: "registry_publish", Status: "RUNNING"})
		}},
		{"delivery operation", "delivery", func(st *domain.State) {
			st.Operations = append(st.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: "o", ProductID: "p"}, Kind: "DEPLOY", Status: "PENDING"})
		}},
		{"reservation", "delivery", func(st *domain.State) {
			st.Operations = append(st.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: "r", ProductID: "p"}, Kind: "DEV_RESERVATION", Status: "SUCCEEDED"})
		}},
		{"restoration", "delivery", func(st *domain.State) {
			st.Operations = append(st.Operations, domain.ExternalOperation{Meta: domain.Meta{ID: "r", ProductID: "p"}, Kind: "DEV_CANDIDATE_RESTORATION", Status: "RUNNING"})
		}},
		{"promotion", "delivery", func(st *domain.State) {
			lease := time.Now().Add(time.Minute)
			st.ProdPromotions = append(st.ProdPromotions, domain.ProdPromotion{Meta: domain.Meta{ID: "p1", ProductID: "p"}, Status: "CLAIMED", ClaimID: "claim", LeaseExpiresAt: &lease})
		}},
	}...)
	for _, tc := range cases {
		for _, scope := range []string{"installation", "Product"} {
			t.Run(tc.name+"/"+scope, func(t *testing.T) {
				s, store := fixture(t)
				s.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
				store.state.Products[0].Owner = "human/admin"
				tc.add(&store.state)
				action, productID := "set_plugin", ""
				if scope == "Product" {
					action, productID = "set_product_plugin", "p"
				}
				_, err := s.Execute(pluginAdminContext(), domain.Command{Action: action, ProductID: productID, Actor: "human/admin", Data: map[string]any{"plugin_id": tc.pluginID, "enabled": false}})
				if err == nil || !strings.Contains(err.Error(), "cannot be switched off") {
					t.Fatalf("busy switch = %v", err)
				}
			})
		}
	}
}

func TestDeliverySwitchIgnoresExpiredPromotionClaims(t *testing.T) {
	for _, attempts := range []int{2, 3} {
		t.Run(fmt.Sprint(attempts), func(t *testing.T) {
			s, store := fixture(t)
			s.ConfigurePlugins(plugins.Config{BuildsConfigured: true, DeliveryConfigured: true})
			store.state.Products[0].Owner = "human/admin"
			lease := time.Now().Add(-time.Minute)
			store.state.ProdPromotions = append(store.state.ProdPromotions, domain.ProdPromotion{Meta: domain.Meta{ID: "promotion", ProductID: "p"}, Status: "CLAIMED", ClaimID: "claim", Attempts: attempts, LeaseExpiresAt: &lease})
			_, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_product_plugin", ProductID: "p", Actor: "human/admin", Data: map[string]any{"plugin_id": "delivery", "enabled": false}})
			if err != nil {
				t.Fatalf("expired claim blocked switch: %v", err)
			}
		})
	}
}

func TestProductOffAutomaticBuildDoesNotPoll(t *testing.T) {
	s, _, forgejo, registry := buildFixture(t)
	config := buildConfig()
	auto := true
	config.Profiles[0].AutoBuild = &auto
	if err := s.ConfigureBuilds(config, forgejo, registry); err != nil {
		t.Fatal(err)
	}
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true})
	st, err := s.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ProductID: "p"}, PluginID: "builds", Enabled: false})
	if err := s.store.Update(context.Background(), func(current *domain.State) error { current.PluginChoices = st.PluginChoices; return nil }); err != nil {
		t.Fatal(err)
	}
	s.pollAutoBuilds(context.Background(), time.Now().UTC())
	if forgejo.branchCalls != 0 {
		t.Fatalf("off Product polled provider %d times", forgejo.branchCalls)
	}
	if err := s.store.Update(context.Background(), func(current *domain.State) error { current.PluginChoices[0].Enabled = true; return nil }); err != nil {
		t.Fatal(err)
	}
	s.pollAutoBuilds(context.Background(), time.Now().UTC())
	if forgejo.branchCalls == 0 {
		t.Fatal("automatic build did not resume after switch on")
	}
}

func TestRunBuildsResumesAfterInstallationSwitch(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "loop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := New(store)
	if _, err := s.Execute(ctx, domain.Command{Action: "create_product", ID: "p", Actor: "agent", Data: map[string]any{"name": "Product"}}); err != nil {
		t.Fatal(err)
	}
	forgejo := &fakeForgejo{head: strings.Repeat("a", 40)}
	registry := &fakeBuildRegistry{err: buildregistry.ErrMissing}
	config := buildConfig()
	auto := true
	config.Profiles[0].AutoBuild = &auto
	if err := s.ConfigureBuilds(config, forgejo, registry); err != nil {
		t.Fatal(err)
	}
	s.ConfigurePlugins(plugins.Config{BuildsConfigured: true})
	s.builds.setAutoHead("app", &autoHead{seen: strings.Repeat("b", 40), observed: time.Now().Add(-time.Hour)})
	turn := func(enabled bool) {
		t.Helper()
		if _, err := s.Execute(pluginAdminContext(), domain.Command{Action: "set_plugin", Actor: "human/admin", Data: map[string]any{"plugin_id": "builds", "enabled": enabled}}); err != nil {
			t.Fatal(err)
		}
	}
	turn(false)
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); s.RunBuilds(loopCtx) }()
	defer func() { cancel(); <-done }()
	time.Sleep(100 * time.Millisecond) // allow the first, disabled iteration to finish
	before, err := store.Read(ctx)
	if err != nil || len(before.Builds) != 0 {
		t.Fatalf("disabled loop started work: %d builds, %v", len(before.Builds), err)
	}
	turn(true)
	deadline := time.After(17 * time.Second)
	for {
		current, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(current.Builds) > 0 {
			return
		}
		select {
		case <-deadline:
			t.Fatal("same RunBuilds loop did not resume after switch on")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestProductOffRuntimeObserverDoesNotObserve(t *testing.T) {
	st := domain.EmptyState()
	st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}})
	st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{PluginID: "delivery", Enabled: false, Meta: domain.Meta{ID: "choice", ProductID: "p"}})
	st.Operations = append(st.Operations, domain.ExternalOperation{
		Meta: domain.Meta{ID: "op", ProductID: "p"}, EnvironmentID: "env", ApplicationID: "app", Status: "SUCCEEDED",
		GitOpsResult: &delivery.GitOpsResult{CommitSHA: "commit"}, Artifact: &delivery.ArtifactResult{Digest: "digest"},
	})
	store := &memoryStore{state: st}
	svc := New(store)
	svc.ConfigurePlugins(plugins.Config{DeliveryConfigured: true})
	observer := &fakeRuntimeObserver{target: delivery.RuntimeTarget{ProductID: "p", EnvironmentID: "env", ApplicationID: "app"}}
	if err := svc.ObserveRuntimeOnce(context.Background(), []delivery.RuntimeObserver{observer}); err != nil {
		t.Fatal(err)
	}
	if observer.calls != 0 || len(store.state.RuntimeObservations) != 0 {
		t.Fatalf("off Product was observed: calls=%d observations=%d", observer.calls, len(store.state.RuntimeObservations))
	}
}

func TestWorkerSelectionFinishesAdmittedWork(t *testing.T) {
	st := domain.EmptyState()
	st.Operations = []domain.ExternalOperation{
		{Meta: domain.Meta{ID: "deploy", ProductID: "p"}, Kind: "DEPLOY", Status: "PENDING"},
		{Meta: domain.Meta{ID: "git", ProductID: "p"}, Kind: "REFRESH_GIT", Status: "PENDING"},
	}
	index, ok := selectWorkerCandidate(&st, time.Now().UTC(), true, false, false)
	if !ok || st.Operations[index].ID != "deploy" {
		t.Fatalf("worker selection = %d, %v", index, ok)
	}
}

func TestGitLabOnlyCoreCallsWorkWithPluginsOff(t *testing.T) {
	svc, store := fixture(t)
	svc.ConfigureGitLabProvider(&fakeDelivery{repositoryURL: "https://gitlab.example/source.git"})
	svc.ConfigurePlugins(plugins.Config{})
	ctx := context.Background()
	exec(t, svc, domain.Command{Action: "create_gitlab_connection", ID: "gl", ProductID: "p", Data: map[string]any{
		"name": "GitLab", "base_url": "https://gitlab.example", "token_ref": "file:/run/secrets/test-token",
	}})
	if _, err := svc.Query(ctx, "discover_repositories", "gl"); err != nil {
		t.Fatalf("core connection discovery: %v", err)
	}
	exec(t, svc, domain.Command{Action: "import_repository", ID: "repo", ProductID: "p", Data: map[string]any{
		"connection_id": "gl", "full_name": "owner/source", "role": "APPLICATION", "default_branch": "main",
	}})
	if _, err := svc.Query(ctx, "get_feature_graph", "f"); err != nil {
		t.Fatalf("core Feature graph: %v", err)
	}
	if _, err := svc.ListMergeRequests(ctx, domain.ListMergeRequestsRequest{ProductID: "p"}); err != nil {
		t.Fatalf("core merge requests: %v", err)
	}
	exec(t, svc, domain.Command{Action: "refresh_repository_git", ID: "refresh", ProductID: "p", Data: map[string]any{"repository_id": "repo"}})
	if len(store.state.Operations) != 1 || store.state.Operations[0].Kind != "REFRESH_REPOSITORY_GIT" {
		t.Fatalf("core Git refresh was not queued: %+v", store.state.Operations)
	}
}
