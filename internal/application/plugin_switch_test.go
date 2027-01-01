package application

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
)

func pluginAdminContext() context.Context {
	return auth.WithPrincipal(context.Background(), auth.Principal{ID: "human/admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin", "read", "write"}})
}

func pluginPrincipal(id, kind, role string, products []string) context.Context {
	return auth.WithPrincipal(context.Background(), auth.Principal{ID: id, Kind: kind, Role: role, Products: products, Permissions: []string{"read", "write", "admin"}})
}

func pluginCommand(action, productID string, enabled bool) domain.Command {
	return domain.Command{Action: action, ProductID: productID, Data: map[string]any{"plugin_id": "jenkins", "enabled": enabled}}
}

func pluginConnection(id, productID string) domain.GitHubConnection {
	return domain.GitHubConnection{Meta: domain.Meta{ID: id, ProductID: productID}, Name: "CI", Config: delivery.Connection{ID: id, ProviderKind: "jenkins", APIURL: "https://jenkins.example", TokenRef: "file:/run/secrets/token"}}
}

func TestPluginUpgradeDefaultsAndExplicitChoicesSQLite(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "plugins.db")
	store, err := persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	testPluginUpgradeChoices(t, store)
	store.Close()
	store, err = persistence.OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	st, err := store.Read(ctx)
	if err != nil || len(st.PluginChoices) != 1 || !st.PluginChoices[0].Enabled {
		t.Fatalf("choice not durable: %+v %v", st.PluginChoices, err)
	}
	ids, err := New(store).ActivePlugins(ctx)
	if err != nil || len(ids) != 3 || ids[0].ID != "jenkins" || ids[1].ID != "github" || ids[2].ID != "gitlab" {
		t.Fatalf("reopened plugin set = %v, %v", ids, err)
	}
}

func TestPluginUpgradeDefaultsAndExplicitChoicesPostgreSQL(t *testing.T) {
	store := privatePostgresFixture(t)
	testPluginUpgradeChoices(t, store)
}

func testPluginUpgradeChoices(t *testing.T, store Store) {
	t.Helper()
	ctx := context.Background()
	s := New(store)
	check := func(wantJenkins bool) {
		t.Helper()
		ids, err := s.ActivePlugins(ctx)
		want := []string{"github", "gitlab"}
		if wantJenkins {
			want = append([]string{"jenkins"}, want...)
		}
		if err != nil || len(ids) != len(want) {
			t.Fatalf("plugin set = %v, want %v: %v", ids, want, err)
		}
		for i, p := range ids {
			if p.ID != want[i] {
				t.Fatalf("plugin set = %v, want %v", ids, want)
			}
		}
	}
	check(false) // empty installation has both git hosts
	if err := store.Update(ctx, func(st *domain.State) error {
		st.GitHubConnections = append(st.GitHubConnections, pluginConnection("conn", ""))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(true) // upgrade of a used installation
	if err := store.Update(ctx, func(st *domain.State) error {
		st.PluginChoices = append(st.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ID: "choice"}, PluginID: "jenkins", Enabled: false})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(false) // explicit off overrides connection
	if err := store.Update(ctx, func(st *domain.State) error {
		st.GitHubConnections = nil
		st.PluginChoices[0].Enabled = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(true) // explicit on overrides unused default
}

func TestPluginAccessMatrixAndPrivateProductLooksMissing(t *testing.T) {
	s, m := fixture(t)
	m.state.Products[0].Owner = "human/owner"
	m.state.Products[0].Visibility = "private"
	m.state.Products[0].Members = []string{"human/member"}
	m.state.Products = append(m.state.Products, domain.Product{Meta: domain.Meta{ID: "other"}, Owner: "human/other", Visibility: "private"})
	m.state.GitHubConnections = append(m.state.GitHubConnections, pluginConnection("conn", ""))
	member := pluginPrincipal("human/member", "human", "member", []string{"p", "other"})
	owner := pluginPrincipal("human/owner", "human", "member", []string{"p", "other"})
	agent := pluginPrincipal("agent/owner", "agent", "admin", []string{"*"})
	admin := pluginAdminContext()
	for name, ctx := range map[string]context.Context{"member": member, "owner": owner, "agent": agent} {
		if _, err := s.Execute(ctx, pluginCommand("set_plugin", "", false)); !errors.Is(err, auth.ErrForbidden) {
			t.Errorf("%s set_plugin: %v", name, err)
		}
	}
	if _, err := s.Execute(admin, pluginCommand("set_plugin", "", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(owner, pluginCommand("set_product_plugin", "p", false)); err != nil {
		t.Fatalf("own Product switch: %v", err)
	}
	if _, err := s.Execute(member, pluginCommand("set_product_plugin", "p", true)); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("member switched Product: %v", err)
	}
	unknown := pluginCommand("set_product_plugin", "p", true)
	unknown.Data["plugin_id"] = "unknown"
	if _, err := s.Execute(member, unknown); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("member learned plugin validation before access check: %v", err)
	}
	if _, err := s.Execute(owner, pluginCommand("set_product_plugin", "other", false)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("invisible private Product leaked: %v", err)
	}
	if _, err := s.Plugins(owner, "other"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("invisible private Product listed: %v", err)
	}
}

func TestProductVisibilityAndPluginChoiceAllowOwnerAgentButNotMissingPrincipal(t *testing.T) {
	for _, action := range []string{"set_product_visibility", "set_product_plugin"} {
		t.Run(action, func(t *testing.T) {
			s, store := fixture(t)
			store.state.Products[0].Owner = "human/owner"
			ownerAgent := auth.WithPrincipal(context.Background(), auth.Principal{
				ID: "agent/owner", Owner: "human/owner", Kind: "agent", Role: "member",
				Products: []string{"p"}, Permissions: []string{"read", "write"},
			})
			command := domain.Command{Action: action, ProductID: "p", Data: map[string]any{"visibility": "private"}}
			if action == "set_product_plugin" {
				store.state.GitHubConnections = append(store.state.GitHubConnections, pluginConnection("conn", ""))
				command = pluginCommand(action, "p", false)
			}
			if _, err := s.Execute(context.Background(), command); !errors.Is(err, auth.ErrForbidden) {
				t.Fatalf("missing principal: %v", err)
			}
			if _, err := s.Execute(ownerAgent, command); err != nil {
				t.Fatalf("owner agent: %v", err)
			}
		})
	}
}

func TestProductPluginOffRefusesOwnCommandsButKeepsOtherProduct(t *testing.T) {
	s, m := fixture(t)
	m.state.Products = append(m.state.Products, domain.Product{Meta: domain.Meta{ID: "p2"}, Name: "Second"})
	m.state.GitHubConnections = append(m.state.GitHubConnections, pluginConnection("conn", ""))
	m.state.ConnectionGrants = append(m.state.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ID: "g1", ProductID: "p"}, ConnectionID: "conn"}, domain.ConnectionGrant{Meta: domain.Meta{ID: "g2", ProductID: "p2"}, ConnectionID: "conn"})
	admin := auth.WithLocalAdmin(context.Background())
	if _, err := s.Execute(admin, pluginCommand("set_product_plugin", "p", false)); err != nil {
		t.Fatal(err)
	}
	command := func(productID string) domain.Command {
		return domain.Command{Action: "watch_jenkins_job", Actor: "agent/test", ProductID: productID, Data: map[string]any{"connection_id": "conn", "job_path": "app"}}
	}
	if _, err := s.Execute(admin, command("p")); err == nil || !strings.Contains(err.Error(), `Plugin "Jenkins" is off for this Product. It can be switched on in Settings.`) {
		t.Fatalf("off Product command: %v", err)
	}
	// Core derives the Product from a Feature or an Integration of the command.
	m.state.JenkinsJobs = append(m.state.JenkinsJobs, domain.JenkinsJob{Meta: domain.Meta{ID: "kept", ProductID: "p"}, ConnectionID: "conn", JobPath: "kept"})
	for _, scoped := range []domain.Command{{FeatureID: "f"}, {IntegrationID: "i"}} {
		scoped.Action, scoped.Actor, scoped.Data = "unwatch_jenkins_job", "agent/test", map[string]any{"job_id": "kept"}
		if _, err := s.Execute(admin, scoped); err == nil || !strings.Contains(err.Error(), "off for this Product") {
			t.Fatalf("off Product through %+v: %v", scoped, err)
		}
	}
	if len(m.state.JenkinsJobs) != 1 {
		t.Fatalf("off Product lost its job: %+v", m.state.JenkinsJobs)
	}
	m.state.JenkinsJobs = nil
	if _, err := s.Execute(admin, command("p2")); err != nil {
		t.Fatalf("on Product command: %v", err)
	}
	if len(m.state.JenkinsJobs) != 1 || m.state.JenkinsJobs[0].ProductID != "p2" {
		t.Fatalf("wrong Product mutated: %+v", m.state.JenkinsJobs)
	}
	if _, err := s.Execute(admin, pluginCommand("set_plugin", "", false)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(admin, pluginCommand("set_product_plugin", "p", true)); err == nil || !strings.Contains(err.Error(), "off for the installation") {
		t.Fatalf("Product on while installation off: %v", err)
	}
}

func TestPluginOffPreservesObservationRetentionRows(t *testing.T) {
	s, m := fixture(t)
	m.state.GitHubConnections = append(m.state.GitHubConnections, pluginConnection("conn", ""))
	at := time.Now().UTC().Add(-72 * time.Hour)
	for _, productID := range []string{"p", "p2"} {
		for i := 1; i <= 6; i++ {
			m.state.JenkinsBuildObservations = append(m.state.JenkinsBuildObservations, domain.JenkinsBuildObservation{Meta: domain.Meta{ID: productID + strconv.Itoa(i), ProductID: productID}, ConnectionID: "conn", JobID: productID + "job", JobPath: "app", Number: i, StartedAt: at, ObservedAt: at})
		}
	}
	m.state.Products = append(m.state.Products, domain.Product{Meta: domain.Meta{ID: "p2"}, Name: "Second"})
	admin := auth.WithLocalAdmin(context.Background())
	if _, err := s.Execute(admin, pluginCommand("set_product_plugin", "p", false)); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneRuntimeObservations(context.Background(), time.Now().UTC(), 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, row := range m.state.JenkinsBuildObservations {
		count[row.ProductID]++
	}
	if count["p"] != 6 || count["p2"] != 3 {
		t.Fatalf("Product-off retention: %v", count)
	}
	if _, err := s.Execute(admin, pluginCommand("set_plugin", "", false)); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneRuntimeObservations(context.Background(), time.Now().UTC(), 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(m.state.JenkinsBuildObservations) != 9 {
		t.Fatalf("installation-off retention pruned rows: %d", len(m.state.JenkinsBuildObservations))
	}
}

func TestPluginOffRowsDoNotUseUpTheRetentionLimit(t *testing.T) {
	s, m := fixture(t)
	m.state.GitHubConnections = append(m.state.GitHubConnections, pluginConnection("conn", ""))
	at := time.Now().UTC().Add(-72 * time.Hour)
	for i := 1; i <= 5010; i++ {
		m.state.JenkinsBuildObservations = append(m.state.JenkinsBuildObservations, domain.JenkinsBuildObservation{Meta: domain.Meta{ID: "b" + strconv.Itoa(i), ProductID: "p"}, ConnectionID: "conn", JobID: "job", JobPath: "app", Number: i, StartedAt: at, ObservedAt: at})
	}
	for i := 1; i <= 6; i++ {
		m.state.RuntimeSnapshots = append(m.state.RuntimeSnapshots, domain.RuntimeSnapshot{Meta: domain.Meta{ID: "s" + strconv.Itoa(i), ProductID: "p"}, EnvironmentID: "e", ApplicationID: "a", Runtime: delivery.RuntimeSnapshot{ObservedAt: at.Add(time.Duration(i) * time.Minute)}})
	}
	if _, err := s.Execute(auth.WithLocalAdmin(context.Background()), pluginCommand("set_plugin", "", false)); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneRuntimeObservations(context.Background(), time.Now().UTC(), 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(m.state.JenkinsBuildObservations) != 5010 || len(m.state.RuntimeSnapshots) == 6 {
		t.Fatalf("builds %d, snapshots %d", len(m.state.JenkinsBuildObservations), len(m.state.RuntimeSnapshots))
	}
}
