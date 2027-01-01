package application

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugins"
)

// hostFake is a git host without builds and GitOps. It counts its calls.
type hostFake struct {
	delivery.GitHost
	base      *fakeDelivery
	calls     int
	statusErr error
	statuses  []string
}

func newHostFake() *hostFake { return &hostFake{base: &fakeDelivery{}} }

func (h *hostFake) TestConnection(context.Context, delivery.Connection) error {
	h.calls++
	return nil
}
func (h *hostFake) DiscoverRepositories(ctx context.Context, c delivery.Connection) ([]delivery.RepositoryInfo, error) {
	h.calls++
	return h.base.DiscoverRepositories(ctx, c)
}
func (h *hostFake) Branches(ctx context.Context, c delivery.Connection, repo string) ([]delivery.BranchInfo, error) {
	h.calls++
	return h.base.Branches(ctx, c, repo)
}
func (h *hostFake) ObserveBranch(ctx context.Context, c delivery.Connection, repo, branch string) (delivery.BranchInfo, error) {
	h.calls++
	return h.base.ObserveBranch(ctx, c, repo, branch)
}
func (h *hostFake) Compare(ctx context.Context, c delivery.Connection, repo, base, head string) (delivery.CompareResult, error) {
	h.calls++
	return h.base.Compare(ctx, c, repo, base, head)
}
func (h *hostFake) DiscoverBranchPullRequests(context.Context, delivery.Connection, string, string) ([]delivery.PullRequestObservation, error) {
	h.calls++
	return []delivery.PullRequestObservation{{Number: 7, State: "open", URL: "https://host.example/7"}}, nil
}
func (h *hostFake) ObservePullRequest(_ context.Context, _ delivery.Connection, _ string, number int) (delivery.PullRequestObservation, error) {
	h.calls++
	return delivery.PullRequestObservation{Number: number, State: "open", Title: "Change", Head: "feature/work", Base: "main", HeadSHA: shaHead, Author: "author"}, nil
}
func (h *hostFake) CommitStatus(_ context.Context, _ delivery.Connection, _, sha string) (delivery.CommitStatusSummary, error) {
	h.calls++
	h.statuses = append(h.statuses, sha)
	return delivery.CommitStatusSummary{SHA: sha, State: "passed"}, h.statusErr
}

// githubFake is a full default host that reads like hostFake.
type githubFake struct {
	*hostFake
	delivery.BuildHost
	delivery.GitOpsHost
}

func newGitHubFake() *githubFake {
	h := newHostFake()
	return &githubFake{hostFake: h, BuildHost: h.base, GitOpsHost: h.base}
}

func switchPlugin(t *testing.T, s *Service, id, productID string, on bool) {
	t.Helper()
	action := "set_plugin"
	if productID != "" {
		action = "set_product_plugin"
	}
	c := domain.Command{Action: action, ProductID: productID, Actor: "agent", Data: map[string]any{"plugin_id": id, "enabled": on}}
	if _, err := s.Execute(auth.WithLocalAdmin(context.Background()), c); err != nil {
		t.Fatal(err)
	}
}

// twoHosts has a Product with one repository on each host.
func twoHosts(t *testing.T) (*Service, *memoryStore, *githubFake, *hostFake) {
	t.Helper()
	s, m, _ := externalFixture(t)
	hub, lab := newGitHubFake(), newHostFake()
	s.provider = hub
	useGitLab(s, lab)
	exec(t, s, domain.Command{Action: "create_gitlab_connection", ID: "gl", ProductID: "p", Data: map[string]any{"name": "GitLab", "base_url": "https://gitlab.example", "token_ref": "file:/run/secrets/token"}})
	exec(t, s, domain.Command{Action: "import_repository", ID: "lab", ProductID: "p", Data: map[string]any{"connection_id": "gl", "full_name": "group/nested/app", "role": "APPLICATION", "default_branch": "main"}})
	in := integration(&m.state, "i")
	in.Repositories = []string{"source", "lab"}
	in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}, {RepositoryID: "lab", Name: "feature/work"}}
	in.Owner, in.Status = "agent", "working"
	m.state.Operations = nil
	return s, m, hub, lab
}

func lastOperation(m *memoryStore) domain.ExternalOperation {
	return m.state.Operations[len(m.state.Operations)-1]
}

func TestUnknownConnectionKindNeverReachesGitHub(t *testing.T) {
	s, m, hub, _ := twoHosts(t)
	connection(&m.state, "conn").Config.ProviderKind = "svn"
	ctx := context.Background()
	for _, query := range []string{"test_connection", "discover_repositories", "list_branches"} {
		id := "conn"
		if query == "list_branches" {
			id = "source"
		}
		if _, err := s.Query(ctx, query, id); err == nil || !strings.Contains(err.Error(), `unknown connection kind "svn"`) {
			t.Errorf("%s: %v", query, err)
		}
	}
	if _, err := s.State(ctx); err != nil {
		t.Errorf("state: %v", err)
	}
	if err := s.ScheduleRepositoryGitRefresh(ctx, time.Now(), time.Minute); err != nil {
		t.Errorf("schedule: %v", err)
	}
	exec(t, s, deployCommand())
	for range 6 {
		for i := range m.state.Operations {
			m.state.Operations[i].NextAttemptAt, m.state.Operations[i].LeaseUntil = time.Time{}, time.Time{}
		}
		if _, err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range m.state.Operations {
		if op.RepositoryID != "lab" && (!terminalOperation(op.Status) || !strings.Contains(op.Detail, `unknown connection kind "svn"`)) {
			t.Errorf("%s: %s %s", op.Kind, op.Status, op.Detail)
		}
	}
	if hub.calls != 0 || hub.base.branchCalls != 0 {
		t.Fatalf("unknown kind reached GitHub %d times", hub.calls)
	}
}

type refFake struct{ *fakeDelivery }

func (refFake) EnsureRef(_ context.Context, _ delivery.Connection, _, _, sha string) (string, error) {
	return sha, nil
}

func TestStoredGitHubConnectionKeepsItsEmptyKind(t *testing.T) {
	s, m, f := externalFixture(t)
	s.provider = refFake{f}
	before := connection(&m.state, "conn").Config
	if before.ProviderKind != "" {
		t.Fatalf("new GitHub connection stores kind %q", before.ProviderKind)
	}
	integration(&m.state, "i").Repositories = []string{"source"}
	exec(t, s, domain.Command{Action: "protect_integration_revision", ID: "pin", IntegrationID: "i", Data: map[string]any{"application_id": "component", "revision_id": "rev", "approve": true}})
	if _, err := s.Query(context.Background(), "test_connection", "conn"); err != nil {
		t.Fatal(err)
	}
	// The operation compares its copy of the connection with the stored one.
	tickNow(t, s, m)
	if op := lastOperation(m); op.Status != "SUCCEEDED" || !reflect.DeepEqual(op.Sources[0].Connection, before) {
		t.Fatalf("running operation: %s %s", op.Status, op.Detail)
	}
	if !reflect.DeepEqual(connection(&m.state, "conn").Config, before) {
		t.Fatal("stored connection config changed")
	}
}

func TestGitHubPullRequestsGetRowsAndOneStatusRead(t *testing.T) {
	s, m, hub, _ := twoHosts(t)
	integration(&m.state, "i").Branches = integration(&m.state, "i").Branches[:1]
	exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
	tickNow(t, s, m)
	if op := lastOperation(m); op.Status != "SUCCEEDED" {
		t.Fatalf("refresh: %s %s", op.Status, op.Detail)
	}
	if len(m.state.MergeRequestObservations) != 1 || m.state.MergeRequestObservations[0].Author != "author" || m.state.MergeRequestObservations[0].ConnectionRef != "conn" {
		t.Fatalf("pull request rows: %+v", m.state.MergeRequestObservations)
	}
	if len(hub.statuses) != 1 || len(m.state.CommitStatusObservations) != 1 {
		t.Fatalf("one commit was read %d times, %d rows", len(hub.statuses), len(m.state.CommitStatusObservations))
	}
}

func TestUnreadableChecksAndRateLimitInRefresh(t *testing.T) {
	s, m, hub, _ := twoHosts(t)
	integration(&m.state, "i").Branches = integration(&m.state, "i").Branches[:1]
	hub.statusErr = delivery.ErrStatusUnavailable
	exec(t, s, domain.Command{Action: "refresh_integration_git", ID: "first", IntegrationID: "i"})
	tickNow(t, s, m)
	if op := lastOperation(m); op.Status != "SUCCEEDED" || len(m.state.CommitStatusObservations) != 0 || len(m.state.GitObservations) != 1 || len(m.state.MergeRequestObservations) != 1 {
		t.Fatalf("no permission for checks: %s %s, %d status rows", op.Status, op.Detail, len(m.state.CommitStatusObservations))
	}
	hub.statusErr = &delivery.RateLimitError{RetryAfter: 5 * time.Minute, Err: errors.New("HTTP 403")}
	exec(t, s, domain.Command{Action: "refresh_integration_git", ID: "second", IntegrationID: "i"})
	tickNow(t, s, m)
	op := lastOperation(m)
	if terminalOperation(op.Status) || time.Until(op.NextAttemptAt) < 4*time.Minute || !strings.Contains(op.Detail, "waiting 5m0s") {
		t.Fatalf("rate limit did not pause: %s %s next %s", op.Status, op.Detail, op.NextAttemptAt)
	}
	hub.statusErr = nil
	tickNow(t, s, m)
	if op := lastOperation(m); op.Status != "SUCCEEDED" || len(m.state.CommitStatusObservations) != 1 {
		t.Fatalf("refresh did not resume: %s %s", op.Status, op.Detail)
	}
}

func TestSwitchedOffHostStopsAndTheOtherWorks(t *testing.T) {
	for _, tc := range []struct{ plugin, title, product, offRepo, offConn, onRepo, onConn string }{
		{"github", "GitHub", "", "source", "conn", "lab", "gl"}, {"github", "GitHub", "p", "source", "conn", "lab", "gl"},
		{"gitlab", "GitLab", "", "lab", "gl", "source", "conn"}, {"gitlab", "GitLab", "p", "lab", "gl", "source", "conn"},
	} {
		t.Run(tc.plugin+"/"+tc.product, func(t *testing.T) {
			s, m, hub, lab := twoHosts(t)
			ctx := context.Background()
			off, on := hub.hostFake, lab
			if tc.plugin == "gitlab" {
				off, on = lab, hub.hostFake
			}
			exec(t, s, domain.Command{Action: "refresh_repository_git", ID: "queued", ProductID: "p", Data: map[string]any{"repository_id": tc.offRepo}})
			connections, grants := len(m.state.GitHubConnections), len(m.state.ConnectionGrants)
			switchPlugin(t, s, tc.plugin, tc.product, false) // a queued refresh does not hold the switch
			tickNow(t, s, m)
			if op := *operationByID(&m.state, "queued"); op.Status != "CANCELLED" || !strings.Contains(op.Detail, `Plugin "`+tc.title+`" is off`) {
				t.Fatalf("queued refresh: %s %s", op.Status, op.Detail)
			}
			calls := []func() error{
				func() error { _, err := s.Query(ctx, "list_branches", tc.offRepo); return err },
				func() error {
					_, err := s.Execute(ctx, domain.Command{Action: "import_repository", Actor: "agent", ProductID: "p", Data: map[string]any{"connection_id": tc.offConn, "full_name": "owner/other", "role": "APPLICATION", "default_branch": "main"}})
					return err
				},
			}
			if tc.product == "" {
				calls = append(calls,
					func() error { _, err := s.Query(ctx, "test_connection", tc.offConn); return err },
					func() error { _, err := s.Query(ctx, "discover_repositories", tc.offConn); return err })
			}
			for i, call := range calls {
				if err := call(); !errors.Is(err, ErrPluginOff) {
					t.Errorf("call %d: %v", i, err)
				}
			}
			if target, host, err := s.historyTarget(ctx, historyRepositoryID(&m.state, tc.offRepo), "", mergeRequestHistory); err != nil || host != nil {
				t.Errorf("history of a switched-off host: %+v %v", target, err)
			}
			if _, err := s.Query(ctx, "list_branches", tc.onRepo); err != nil {
				t.Errorf("other host: %v", err)
			}
			if err := s.ScheduleRepositoryGitRefresh(ctx, time.Now().Add(time.Hour), time.Minute); err != nil {
				t.Fatal(err)
			}
			for _, op := range m.state.Operations[1:] {
				if op.RepositoryID != tc.onRepo {
					t.Errorf("scheduled %s for %s", op.Kind, op.RepositoryID)
				}
			}
			m.state.Operations = nil
			exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
			tickNow(t, s, m)
			if op := lastOperation(m); op.Status != "SUCCEEDED" || len(m.state.GitObservations) != 1 || m.state.GitObservations[0].RepositoryID != tc.onRepo {
				t.Errorf("mixed refresh: %s %s %+v", op.Status, op.Detail, m.state.GitObservations)
			}
			if off.calls != 0 || on.calls == 0 {
				t.Errorf("calls: off %d, on %d", off.calls, on.calls)
			}
			if len(m.state.GitHubConnections) != connections || len(m.state.ConnectionGrants) != grants {
				t.Error("switching off removed records")
			}
			switchPlugin(t, s, tc.plugin, tc.product, true)
			if _, err := s.Query(ctx, "list_branches", tc.offRepo); err != nil || off.calls == 0 {
				t.Errorf("did not resume: %v", err)
			}
		})
	}
}

func TestDeliveryStopsAtSwitchedOffHost(t *testing.T) {
	s, m, hub, _ := twoHosts(t)
	exec(t, s, deployCommand())
	running := func() error {
		_, err := s.Execute(context.Background(), domain.Command{Action: "set_plugin", Actor: "agent", Data: map[string]any{"plugin_id": "github", "enabled": false}})
		return err
	}
	if err := running(); err == nil || !strings.Contains(err.Error(), "operation deploy is running") {
		t.Fatalf("running delivery did not hold the switch: %v", err)
	}
	switchPlugin(t, s, "gitlab", "", false) // the other host is free
	m.state.Operations = nil
	switchPlugin(t, s, "github", "p", false)
	cmd := deployCommand()
	cmd.ID = "off"
	exec(t, s, cmd)
	tickNow(t, s, m)
	if op := lastOperation(m); op.Status != "FAILED" || op.DeploymentState != "BLOCKED" || !strings.Contains(op.Detail, `Plugin "GitHub" is off for this Product`) {
		t.Fatalf("delivery: %s %s", op.Status, op.Detail)
	}
	if hub.calls != 0 || hub.base.branchCalls != 0 {
		t.Fatal("switched-off host was called")
	}
}

func TestDeliveryThroughGitLabNamesTheMissingPart(t *testing.T) {
	s, m, hub, lab := twoHosts(t)
	exec(t, s, deployCommand())
	m.state.Operations[0].Snapshot.GitOpsConnection = connection(&m.state, "gl").Config
	tickNow(t, s, m)
	if op := lastOperation(m); op.DeploymentState != "BLOCKED" || !strings.Contains(op.Detail, "GitLab connections cannot write GitOps") {
		t.Fatalf("delivery: %s %s", op.DeploymentState, op.Detail)
	}
	if hub.calls != 0 || lab.calls != 0 || hub.base.branchCalls != 0 {
		t.Fatalf("external calls before the refusal: GitHub %d, GitLab %d", hub.calls, lab.calls)
	}
}

func TestGitReadsWithBuildsAndDeliveryOff(t *testing.T) {
	s, _, _, lab := twoHosts(t)
	s.ConfigurePlugins(plugins.Config{GitLab: lab})
	switchPlugin(t, s, "delivery", "", false)
	switchPlugin(t, s, "builds", "", false)
	for _, repository := range []string{"source", "lab"} {
		if _, err := s.Query(context.Background(), "list_branches", repository); err != nil {
			t.Errorf("%s: %v", repository, err)
		}
	}
}

func TestCreateConnectionRightsAreEqualForBothHosts(t *testing.T) {
	data := map[string]map[string]any{
		"create_github_connection": {"name": "Hub", "app_id": 1, "installation_id": 2, "private_key_ref": "env:KEY", "owner": "owner"},
		"create_gitlab_connection": {"name": "Lab", "base_url": "https://gitlab.example", "token_ref": "file:/run/secrets/token"},
	}
	human := func(role string) context.Context {
		return auth.WithPrincipal(context.Background(), auth.Principal{ID: "human/" + role, Kind: "human", Role: role, Products: []string{"*"}, Permissions: []string{"read", "write", "deploy", "admin"}})
	}
	for action, fields := range data {
		for _, tc := range []struct {
			name, product string
			ctx           context.Context
			allowed       bool
		}{
			{"admin", "", human("admin"), true}, {"admin with Product", "p", human("admin"), true},
			{"member", "", human("member"), false}, {"member with Product", "p", human("member"), false},
			{"agent", "", agentContext("read", "write", "deploy", "admin"), false}, {"agent with Product", "p", agentContext("read", "write", "deploy", "admin"), false},
		} {
			s, m := fixture(t)
			_, err := s.Execute(tc.ctx, domain.Command{Action: action, ProductID: tc.product, Data: fields})
			if tc.allowed && err != nil || !tc.allowed && !errors.Is(err, auth.ErrForbidden) {
				t.Errorf("%s by %s: %v", action, tc.name, err)
			}
			if tc.allowed && (tc.product != "") != (len(m.state.ConnectionGrants) == 1) {
				t.Errorf("%s by %s: %d grants", action, tc.name, len(m.state.ConnectionGrants))
			}
		}
	}
}
