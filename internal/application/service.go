package application

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/buildconfig"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	"releasecontrol/internal/plugins"
	"releasecontrol/internal/workerconfig"
	"releasecontrol/internal/workspace"
	"slices"
	"strings"
	"time"
)

var ErrValidation = domain.ErrValidation
var ErrNotFound = domain.ErrNotFound
var ErrConflict = domain.ErrConflict

type Store interface {
	Read(context.Context) (domain.State, error)
	Update(context.Context, func(*domain.State) error) error
}
type ServiceAgentAttentionProvider interface {
	ServiceAgentAttention(context.Context, string) ([]map[string]any, error)
}
type Service struct {
	serviceAgentAttention    ServiceAgentAttentionProvider
	historyPausedUntil       map[string]time.Time // by connection; only the history loop uses it
	branchFailures           *branchFailureLog
	standalone               bool
	prodPublicKey            string
	prodPromotionNotify      chan struct{}
	runtimeFreshnessSnapshot map[string]time.Time
	builds                   *buildRuntime
	deployments              *deployRuntime
	intelligence             IntelligenceProvider
	// Native deadline seam is private and defaults to wall time; never caller/config controlled.
	nativeAuthorityNow func() time.Time
	promotionNow       func() time.Time
	// Restoration proposal deadline decisions only; read/proof/unlock clocks stay real.
	restorationAuthorityNow func() time.Time
	externalWorkers         *workerconfig.Authority
	runtimeObservers        []delivery.RuntimeSnapshotObserver
	workspaceRoot           string
	store                   Store
	codeMemory              *memoryCodeIndexes
	executionDefaults       *buildconfig.Config
	provider                delivery.Provider
	gitlabProvider          delivery.Provider
	plugins                 []plugin.Plugin
	pluginRuntime           *pluginRuntime
	workerID                string
}

func (s *Service) ConfigureServiceAgentAttention(provider ServiceAgentAttentionProvider) {
	s.serviceAgentAttention = provider
}

// ConfigureGitLabProvider enables read-only GitLab connections independently of the default delivery provider.
func (s *Service) ConfigureGitLabProvider(provider delivery.Provider) { s.gitlabProvider = provider }
func (s *Service) providerFor(c delivery.Connection) delivery.Provider {
	if c.ProviderKind == "gitlab" && s.gitlabProvider != nil {
		return s.gitlabProvider
	}
	if _, kind, ok := s.pluginForConnectionKind(c.ProviderKind); ok {
		provider, _ := kind.Client.(delivery.Provider)
		return provider
	}
	return s.provider
}

func (s *Service) nativeNow() time.Time {
	if s.nativeAuthorityNow != nil {
		return s.nativeAuthorityNow().UTC()
	}
	return time.Now().UTC()
}
func (s *Service) restorationWriteNow() time.Time {
	if s.restorationAuthorityNow != nil {
		return s.restorationAuthorityNow().UTC()
	}
	return time.Now().UTC()
}
func New(store Store) *Service {
	s := &Service{historyPausedUntil: map[string]time.Time{}, branchFailures: &branchFailureLog{}, store: store, workerID: id(), prodPromotionNotify: make(chan struct{}, 1), pluginRuntime: &pluginRuntime{jobs: map[string]pluginJobStatus{}}, plugins: plugins.Default(plugins.Config{})}
	s.codeMemory = &memoryCodeIndexes{view: s.view, records: make(map[codeMemoryKey]codeMemoryRecord)}
	return s
}
func NewWithProvider(store Store, provider delivery.Provider) *Service {
	s := New(store)
	s.provider = provider
	return s
}
func (s *Service) readDerivedState(ctx context.Context) (domain.State, error) {
	st, err := s.store.Read(ctx)
	if err == nil {
		derive(&st)
	}
	return st, err
}
func (s *Service) State(ctx context.Context) (domain.State, error) {
	st, err := s.readDerivedState(ctx)
	if err != nil {
		return st, err
	}
	return scopedState(ctx, st)
}
func id() string { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func invalid(f string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrValidation, fmt.Sprintf(f, args...))
}
func missing(kind, id string) error { return fmt.Errorf("%w: %s %q", ErrNotFound, kind, id) }
func decode(data map[string]any, v any) error {
	b, e := json.Marshal(data)
	if e != nil {
		return invalid("invalid data")
	}
	return decodeStrict(b, v)
}
func decodeStrict(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return invalid("invalid fields: %v", e)
	}
	return nil
}
func decodeWritable(data map[string]any, v any, fields ...string) error {
	for key := range data {
		if !slices.Contains(fields, key) {
			return invalid("field %s cannot be supplied in data", key)
		}
	}
	return decode(data, v)
}
func (s *Service) Execute(ctx context.Context, c domain.Command) (any, error) {
	if c.Action == "move_feature" {
		var input domain.MoveFeatureRequest
		if err := decode(c.Data, &input); err != nil {
			return nil, err
		}
		st, err := s.store.Read(ctx)
		if err != nil {
			return nil, err
		}
		if authErr := authorizeCommand(ctx, st, c, true); authErr != nil {
			return nil, authErr
		}
		if authErr := authorizeCommandExtra(ctx, &st, c); authErr != nil {
			return nil, authErr
		}
		if input.DryRun {
			out, applyErr := planMoveFeatureCommand(&st, c)
			return out, applyErr
		}
	}
	if c.Action == "fill_features" {
		var input struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := decodeWritable(c.Data, &input, "items"); err != nil {
			return nil, err
		}
		// Each item is decoded alone, so a malformed one fails only itself.
		items := make([]domain.FillFeatureItem, len(input.Items))
		for i, raw := range input.Items {
			if err := decodeStrict(raw, &items[i]); err != nil {
				items[i] = domain.FillFeatureItem{DecodeError: err.Error()}
			}
		}
		return s.FillFeatures(ctx, c.ProductID, c.Actor, items)
	}
	if c.Action == "review_feature" {
		for key := range c.Data {
			if key != "reviewed" {
				return nil, invalid("field %s cannot be supplied in data", key)
			}
		}
		reviewed := true
		if value, supplied := c.Data["reviewed"]; supplied {
			var ok bool
			if reviewed, ok = value.(bool); !ok {
				return nil, invalid("reviewed must be a boolean")
			}
		}
		return s.ReviewFeature(ctx, c.FeatureID, c.Actor, reviewed)
	}
	if c.Action == "upsert_code_index" {
		if c.ID != "" || c.FeatureID != "" || c.IntegrationID != "" || c.GateID != "" || c.CheckID != "" || c.ResultID != "" {
			return nil, invalid("upsert_code_index takes only a product scope")
		}
		var data struct {
			RepositoryID string           `json:"repository_id"`
			Document     domain.CodeIndex `json:"document"`
		}
		if err := decode(c.Data, &data); err != nil {
			return nil, err
		}
		return s.UpsertCodeIndex(ctx, domain.CodeIndexWrite{ProductID: c.ProductID, RepositoryID: data.RepositoryID, Actor: c.Actor, Document: data.Document})
	}
	if workerCommand(c.Action) {
		if err := s.requireWorkers(c.Action); err != nil {
			return nil, err
		}
	}
	c.Actor = attributedActor(ctx, c.Actor)
	request := *s
	if c.Action == "queue_intelligence_task" {
		freshness, err := s.loadRuntimeFreshness(ctx)
		if err != nil {
			return nil, err
		}
		request.runtimeFreshnessSnapshot = freshness
	}
	wrapped := commandAuthorizationStore{Store: s.store, owner: s, command: c}
	if _, a, ok := s.pluginForAction(c.Action); ok {
		wrapped.action = &a
	}
	request.store = wrapped
	if _, owned := s.pluginForCommand(c.Action); owned {
		if err := s.view(ctx, func(st *domain.State) error {
			if err := authorizeCommand(ctx, *st, c, true); err != nil {
				return err
			}
			return s.commandPluginError(st, c)
		}); err != nil {
			return nil, err
		}
	}
	if _, authenticated := auth.FromContext(ctx); authenticated {
		if err := request.store.(commandAuthorizationStore).authorizePreflight(ctx); err != nil {
			return nil, err
		}
	}
	return request.executeCommand(ctx, c, nil)
}
func (s *Service) executeCommand(ctx context.Context, c domain.Command, origin *composeRefreshOrigin) (any, error) {
	if c.Action == "set_plugin" || c.Action == "set_product_plugin" {
		return s.executePluginChoice(ctx, c)
	}
	if slices.Contains(domain.WorkActions, c.Action) {
		return s.executeWorkCommand(ctx, c)
	}
	if c.Action == "adopt_product_ownership" || c.Action == "set_product_visibility" || c.Action == "add_product_member" || c.Action == "remove_product_member" {
		return s.executeProductMembership(ctx, c)
	}
	if c.Action == "assign_integration" || c.Action == "unassign_integration" {
		return s.executeAssignment(ctx, c)
	}
	if executionAction(c.Action) {
		return s.executeExecutionCommand(ctx, c)
	}
	if c.Action == "queue_intelligence_task" || c.Action == "cancel_intelligence_task" {
		return s.executeIntelligence(ctx, c)
	}
	if restorationAction(c.Action) {
		return s.executeDevRestoration(ctx, c)
	}
	if c.Action == "capture_candidate_dev_baseline" {
		return s.executeDevBaseline(ctx, c)
	}
	if c.Action == "verify_candidate_dev_runtime" {
		return s.executeDevRuntime(ctx, c)
	}
	if c.Action == "deploy_candidate_dev" {
		return s.executeDevActivation(ctx, c)
	}
	if c.Action == "reserve_candidate_dev" || c.Action == "release_candidate_dev" {
		return s.executeDevReservation(ctx, c)
	}
	if c.Action == "prepare_release_candidate" {
		if _, present := c.Data["main_sources"]; present {
			return s.executeMainCandidate(ctx, c)
		}
	}
	if c.Action == "cancel_native_delivery" {
		return s.cancelNativeDelivery(ctx, c)
	}
	if c.Action == "queue_worker_publication" || c.Action == "reconcile_worker_publication" {
		return s.executeNativePublication(ctx, c)
	}
	if c.Action == "refresh_registry_inventory" {
		return s.refreshRegistryInventory(ctx, c)
	}
	if c.Action == "queue_worker_job" || c.Action == "cancel_worker_job" || c.Action == "reconcile_worker_job" {
		return s.executeWorkerCommand(ctx, c)
	}
	var result any
	var pluginAction *plugin.Action
	var applyPlugin func(*domain.State, domain.Command, domain.Meta) (any, error)
	if p, a, ok := s.pluginForAction(c.Action); ok {
		pluginAction = &a
		if a.Apply != nil {
			applyPlugin = func(st *domain.State, c domain.Command, m domain.Meta) (any, error) {
				return a.Apply(ctx, s, st, c, m)
			}
		} else {
			for _, kind := range p.Connections {
				if kind.Action == c.Action {
					applyPlugin = func(st *domain.State, c domain.Command, m domain.Meta) (any, error) {
						name, config, err := kind.Config(c.Data)
						if err != nil {
							return nil, err
						}
						return createConnectionWithGrant(st, c, m, name, config)
					}
					break
				}
			}
		}
		apply := applyPlugin
		applyPlugin = func(st *domain.State, c domain.Command, m domain.Meta) (any, error) {
			// Here the command has the Product of its Feature or Integration.
			if err := s.pluginOffError(st, p, c.ProductID); err != nil {
				return nil, err
			}
			return apply(st, c, m)
		}
	}
	store := s.store
	if authorized, ok := store.(commandAuthorizationStore); ok {
		authorized.checkCreationIdentity = true
		store = authorized
	} else {
		wrapped := commandAuthorizationStore{Store: store, owner: s, command: c, checkCreationIdentity: true}
		wrapped.action = pluginAction
		store = wrapped
	}
	err := store.Update(ctx, func(st *domain.State) error {
		if c.Action == "configure_component" && c.Data["mode"] == "NATIVE" {
			component, _ := c.Data["application_id"].(string)
			profile, _ := c.Data["profile"].(string)
			image, _ := c.Data["image_repository"].(string)
			if !s.externalWorkers.AllowsNativeComponent(c.ProductID, component, profile, image) {
				return invalid("native component requires exact operator publication configuration")
			}
		}
		var err error
		result, err = applyAuthorizedOrigin(ctx, st, c, s.externalWorkers, origin, applyPlugin)
		if err == nil && (c.Action == "complete_integration" || c.Action == "transition_integration") {
			if child := integration(st, c.IntegrationID); child != nil && (domain.ValidStatus("integration", child.Status) && slices.Contains([]string{"ready", "released"}, child.Status) || slices.Contains([]string{"completed", "closed", "cancelled"}, child.Status)) {
				raiseUnstaffedFeature(st, child.FeatureID, time.Now().UTC(), child.ID)
			}
		}
		if err == nil && (c.Action == "record_progress" || c.Action == "transition_integration") {
			if _, ok := c.Data["execution_fence"]; ok {
				ex := executionFor(st, c.IntegrationID)
				if ex != nil && executionFence(c.Data, "execution_fence") == ex.Fence {
					now := time.Now().UTC()
					if ex.State == "running" || ex.State == "lost" || ex.State == "stalled" || ex.State == "exited_incomplete" {
						if err := checkExecutionRenewal(ctx, st, ex, now); err != nil {
							return err
						}
					}
					if ex.State == "lost" || ex.State == "stalled" || ex.State == "exited_incomplete" {
						executionCondition(st, ex, "running", false, "", now)
					}
					if ex.State == "running" {
						until := extendLease(now, time.Duration(ex.LeaseTTLSeconds)*time.Second, ex.LeaseUntil)
						ex.LeaseUntil = &until
						ex.LastHeartbeat = &now
						ex.LastProgress = &now
					}
				}
			}
		}
		return err
	})
	if err == nil && c.Action == "delete_product" {
		s.codeMemory.deleteProduct(c.ProductID)
	}
	return result, err
}
func meta(c domain.Command) domain.Meta {
	i := c.ID
	if i == "" {
		i = id()
	}
	n := time.Now().UTC()
	return domain.Meta{ID: i, ProductID: c.ProductID, FeatureID: c.FeatureID, Actor: c.Actor, CreatedAt: n, UpdatedAt: n}
}
func feature(st *domain.State, id string) *domain.Feature {
	for i := range st.Features {
		if st.Features[i].ID == id {
			return &st.Features[i]
		}
	}
	return nil
}
func integration(st *domain.State, id string) *domain.Integration {
	for i := range st.Integrations {
		if st.Integrations[i].ID == id {
			return &st.Integrations[i]
		}
	}
	return nil
}
func gate(st *domain.State, id string) *domain.Gate {
	for i := range st.Gates {
		if st.Gates[i].ID == id {
			return &st.Gates[i]
		}
	}
	return nil
}
func check(st *domain.State, id string) *domain.Check {
	for i := range st.Checks {
		if st.Checks[i].ID == id {
			return &st.Checks[i]
		}
	}
	return nil
}
func result(st *domain.State, id string) *domain.CheckResult {
	for i := range st.Results {
		if st.Results[i].ID == id {
			return &st.Results[i]
		}
	}
	return nil
}
func productExists(st *domain.State, id string) bool {
	for _, p := range st.Products {
		if p.ID == id {
			return true
		}
	}
	return false
}
func repositories(st *domain.State, ids []string, p string) error {
	for _, i := range ids {
		r := repositoryByID(st, i)
		if r == nil || r.ProductID != p || !repositoryAttached(st, i) {
			return invalid("repository %q is not in product", i)
		}
	}
	return nil
}

func repositoriesWithRetained(st *domain.State, ids []string, p string, retained []string) error {
	for _, repositoryID := range ids {
		r := repositoryByID(st, repositoryID)
		if r == nil || r.ProductID != p || r.DetachedAt != nil && !slices.Contains(retained, repositoryID) {
			return invalid("repository %q is not in product", repositoryID)
		}
	}
	return nil
}
func env(st *domain.State, i, p string) error {
	if i == "" {
		return nil
	}
	for _, e := range st.Environments {
		if e.ID == i && e.ProductID == p {
			return nil
		}
	}
	return invalid("environment is not in product")
}
func refs(st *domain.State, ids []string, f string) error {
	for _, i := range ids {
		v := integration(st, i)
		if v == nil || v.FeatureID != f {
			return invalid("integration %q is not in feature", i)
		}
	}
	return nil
}

// latest is the last recorded result of a check. Results are stored in
// append order, which stays correct when the clock is coarse or moves back.
func latest(st *domain.State, c string) *domain.CheckResult {
	for i := len(st.Results) - 1; i >= 0; i-- {
		if st.Results[i].CheckID == c {
			return &st.Results[i]
		}
	}
	return nil
}
func gateResult(st *domain.State, g domain.Gate) string {
	if !externalGateEvidenceCurrent(st, g) {
		return "pending"
	}
	count := 0
	for _, c := range st.Checks {
		if c.GateID != g.ID {
			continue
		}
		count++
		r := latest(st, c.ID)
		if r == nil {
			return "pending"
		}
		if r.Result != "passed" {
			return r.Result
		}
		if g.Commit != "" && r.Commit != g.Commit {
			return "stale"
		}
		if g.Deployment != "" && r.Deployment != g.Deployment {
			return "stale"
		}
		if g.EnvironmentID != "" && r.EnvironmentID != g.EnvironmentID {
			return "stale"
		}
	}
	if count == 0 {
		return "pending"
	}
	for _, f := range st.Findings {
		if f.Status == "open" && slices.Contains(f.GateIDs, g.ID) {
			return "blocked"
		}
	}
	return "passed"
}
func derive(st *domain.State) {
	for i := range st.RegisteredRepositories {
		r := &st.RegisteredRepositories[i]
		if r.CurrentLocation != nil {
			continue
		}
		conn := connection(st, r.ConnectionID)
		if conn == nil {
			continue
		}
		kind := conn.Config.ProviderKind
		if kind == "" {
			kind = "github"
		}
		verified := r.ObservedAt
		base := r.ProviderAPIURL
		if base == "" {
			base = conn.Config.APIURL
		}
		r.ProviderKind, r.BaseURL, r.ConnectionRef = kind, strings.TrimRight(base, "/"), r.ConnectionID
		r.CurrentLocation = &domain.RepositoryLocation{ProviderKind: kind, BaseURL: r.BaseURL, ProviderProjectID: r.ProviderRepositoryID, Path: r.FullName, ConnectionRef: r.ConnectionID, URL: r.URL, VerifiedAt: verified}
	}
	for i := range st.Gates {
		st.Gates[i].Result = gateResult(st, st.Gates[i])
	}
}
func readiness(st *domain.State, in domain.Integration) error {
	for _, d := range in.Dependencies {
		v := integration(st, d)
		if v == nil || (v.Status != "ready" && v.Status != "released") {
			return invalid("dependency %s is not ready", d)
		}
	}
	for _, m := range st.Memories {
		if m.Kind == "blocker" && m.Status == "open" && m.FeatureID == in.FeatureID && (m.IntegrationID == "" || m.IntegrationID == in.ID) {
			return invalid("open blocker %s", m.ID)
		}
	}
	for _, f := range st.Findings {
		if f.Status == "open" && f.FeatureID == in.FeatureID && (slices.Contains(f.IntegrationIDs, in.ID) || (len(f.IntegrationIDs) == 0 && f.BlocksRelease)) {
			return invalid("open finding %s", f.ID)
		}
	}
	for _, g := range st.Gates {
		if g.FeatureID != in.FeatureID || !g.Blocking || !slices.Contains(g.IntegrationIDs, in.ID) {
			continue
		}
		if gateResult(st, g) != "passed" {
			return invalid("gate %s is not passing", g.ID)
		}
		if len(in.Commits) > 0 {
			for _, c := range st.Checks {
				if c.GateID != g.ID {
					continue
				}
				r := latest(st, c.ID)
				matched := false
				for _, commit := range in.Commits {
					if r != nil && r.Commit == commit.SHA {
						matched = true
					}
				}
				if !matched {
					return invalid("check %s evidence does not match integration commits", c.ID)
				}
			}
		}
	}
	return nil
}
func validateIntegration(st *domain.State, in domain.Integration, old *domain.Integration) error {
	if !domain.ValidStatus("integration", in.Status) {
		return invalid("invalid integration status %q", in.Status)
	}
	for _, pr := range in.PullRequests {
		if !domain.ValidStatus("pull_request", pr.Status) {
			return invalid("invalid pull request status %q", pr.Status)
		}
	}
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Objective) == "" {
		return invalid("title and objective required")
	}
	if err := refs(st, in.Dependencies, in.FeatureID); err != nil {
		return err
	}
	if f := feature(st, in.FeatureID); f != nil && len(f.Repositories) > 0 {
		for _, repo := range in.Repositories {
			if !slices.Contains(f.Repositories, repo) {
				return invalid("integration repository outside feature scope")
			}
		}
	}
	retained := []string{}
	if old != nil {
		retained = integrationRepositoryReferences(*old)
	}
	if err := repositoriesWithRetained(st, in.Repositories, in.ProductID, retained); err != nil {
		return err
	}
	allowedRepository := func(repo string) error {
		if len(in.Repositories) > 0 && !slices.Contains(in.Repositories, repo) {
			return invalid("Git reference repository outside integration scope")
		}
		if f := feature(st, in.FeatureID); f != nil && len(f.Repositories) > 0 && !slices.Contains(f.Repositories, repo) {
			return invalid("Git reference repository outside feature scope")
		}
		return nil
	}
	for _, b := range in.Branches {
		if err := allowedRepository(b.RepositoryID); err != nil {
			return err
		}
		if err := repositoriesWithRetained(st, []string{b.RepositoryID}, in.ProductID, retained); err != nil {
			return err
		}
	}
	for _, c := range in.Commits {
		if err := allowedRepository(c.RepositoryID); err != nil {
			return err
		}
		if c.SHA == "" {
			return invalid("commit sha required")
		}
		if err := repositoriesWithRetained(st, []string{c.RepositoryID}, in.ProductID, retained); err != nil {
			return err
		}
	}
	for _, pr := range in.PullRequests {
		if err := allowedRepository(pr.RepositoryID); err != nil {
			return err
		}
		if err := repositoriesWithRetained(st, []string{pr.RepositoryID}, in.ProductID, retained); err != nil {
			return err
		}
	}
	var visit func(string, map[string]bool) bool
	visit = func(i string, seen map[string]bool) bool {
		if i == in.ID {
			return true
		}
		if seen[i] {
			return false
		}
		seen[i] = true
		v := integration(st, i)
		if v != nil {
			for _, d := range v.Dependencies {
				if visit(d, seen) {
					return true
				}
			}
		}
		return false
	}
	for _, d := range in.Dependencies {
		if visit(d, map[string]bool{}) {
			return invalid("dependency cycle")
		}
	}
	return nil
}

func integrationRepositoryReferences(in domain.Integration) []string {
	ids := append([]string(nil), in.Repositories...)
	for _, branch := range in.Branches {
		ids = append(ids, branch.RepositoryID)
	}
	for _, commit := range in.Commits {
		ids = append(ids, commit.RepositoryID)
	}
	for _, pullRequest := range in.PullRequests {
		ids = append(ids, pullRequest.RepositoryID)
	}
	return ids
}
func apply(st *domain.State, c domain.Command) (any, error) { return applyAuthorized(st, c, nil) }
func applyAuthorized(st *domain.State, c domain.Command, authority *workerconfig.Authority) (any, error) {
	return applyAuthorizedOrigin(context.Background(), st, c, authority, nil, nil)
}
func applyAuthorizedOrigin(ctx context.Context, st *domain.State, c domain.Command, authority *workerconfig.Authority, origin *composeRefreshOrigin, applyPlugin func(*domain.State, domain.Command, domain.Meta) (any, error)) (any, error) {
	if strings.TrimSpace(c.Actor) == "" {
		return nil, invalid("actor required")
	}
	if !slices.Contains(domain.Actions, c.Action) && applyPlugin == nil {
		return nil, invalid("unknown action")
	}
	for _, key := range []string{"id", "product_id", "feature_id", "integration_id", "gate_id", "check_id", "result_id", "actor", "created_at", "updated_at", "resolution", "fix_commit", "desired_composition_id", "desired_operation_id", "selection_generation", "reservation_epoch", "dev_reservation", "reservation_quarantined", "reservation_mutation_intent"} {
		if _, exists := c.Data[key]; exists {
			return nil, invalid("field %s cannot be supplied in data", key)
		}
	}
	if _, ok := c.Data["execution_unfenced"]; ok {
		return nil, invalid("execution_unfenced is server-managed")
	}
	if _, ok := c.Data["execution_fence"]; ok && c.Action != "record_progress" && c.Action != "transition_integration" {
		return nil, invalid("execution_fence is only valid for Integration progress or transition")
	}
	for key := range c.Data {
		if key != strings.ToLower(key) {
			return nil, invalid("data field %s must use snake_case", key)
		}
	}
	if _, ok := c.Data["status"]; ok && !slices.Contains([]string{"create_feature", "update_feature", "transition_integration"}, c.Action) {
		return nil, invalid("status is server-managed for %s", c.Action)
	}
	if _, ok := c.Data["result"]; ok && !slices.Contains([]string{"record_check_result", "record_scenario_run"}, c.Action) {
		return nil, invalid("result is server-managed for %s", c.Action)
	}
	if err := reservationCommandAllowed(st, c); err != nil {
		return nil, err
	}
	operationCount := len(st.Operations)
	m := meta(c)
	if c.Action == "record_progress" || c.Action == "transition_integration" {
		if ex := executionFor(st, c.IntegrationID); ex != nil {
			if _, ok := c.Data["execution_fence"]; ok {
				if executionFence(c.Data, "execution_fence") != ex.Fence {
					return nil, invalid("STALE_FENCE")
				}
			} else if ex.State == "running" {
				c.Data["execution_unfenced"] = true
			}
		}
	}
	var out any
	if c.IntegrationID != "" {
		v := integration(st, c.IntegrationID)
		if v == nil {
			return nil, missing("integration", c.IntegrationID)
		}
		if c.FeatureID != "" && c.FeatureID != v.FeatureID {
			return nil, invalid("integration feature mismatch")
		}
		c.FeatureID = v.FeatureID
	}
	if c.FeatureID != "" {
		f := feature(st, c.FeatureID)
		if f == nil {
			return nil, missing("feature", c.FeatureID)
		}
		if c.ProductID != "" && c.ProductID != f.ProductID && c.Action != "move_feature" {
			return nil, invalid("feature product mismatch")
		}
		if c.Action != "move_feature" {
			c.ProductID = f.ProductID
		}
	}
	m.ProductID = c.ProductID
	m.FeatureID = c.FeatureID
	if c.Action == "update_environment_feature" {
		if op, err := replayFeatureUpdate(st, c); err != nil {
			return nil, err
		} else if op != nil {
			return *op, nil
		}
	}
	// A caller may supply both the durable intent key and a stable creation ID.
	// Only that exact scoped DEPLOY reaches the ordinary typed replay/hash check;
	// all other collisions retain the global entity-ID protection below.
	sameDeliveryRetry := false
	if c.ID != "" && (c.Action == "deploy_integration" || c.Action == "deploy_existing_artifact") {
		key, _ := c.Data["request_key"].(string)
		if workerRequestKey.MatchString(key) {
			for _, op := range st.Operations {
				if op.ID == c.ID && op.Kind == "DEPLOY" && op.ProductID == c.ProductID && op.IntegrationID == c.IntegrationID && op.RequestKey == key {
					sameDeliveryRetry = true
					break
				}
			}
		}
	}

	if c.ID != "" && !sameDeliveryRetry && commandNeedsNewID(c) {
		if stateHasID(*st, c.ID) {
			return nil, invalid("id already exists")
		}

	}

	featurePreviousCompletedAt := ""
	switch c.Action {
	case "upsert_agent_skill", "delete_agent_skill", "set_product_agent_roles":
		var err error
		out, err = changeProductAgentSkills(ctx, st, c, m)
		if err != nil {
			return nil, err
		}
		if skill, ok := out.(domain.ProductAgentSkill); ok {
			m.ID = skill.ID
			c.Data = map[string]any{"name": skill.Name, "version": skill.Version, "sha256": skill.SHA256}
		}
	case "pin_artifact", "release_artifact_pin":
		var changed bool
		var err error
		out, m, changed, err = applyArtifactPin(st, c, m)
		if err != nil {
			return nil, err
		}
		if !changed {
			return out, nil
		}
	case "claim_composition_conflict", "record_conflict_resolution", "verify_conflict_resolution":
		var err error
		out, m, err = applyCompositionConflict(st, c, m)
		if err != nil {
			return nil, err
		}
	case "create_integration_branch", "protect_integration_revision":
		var err error
		out, m, err = applyManagedBranch(st, c, m)
		if err != nil {
			return nil, err
		}
	case "classify_repository":
		var input struct {
			Role string  `json:"role"`
			Note *string `json:"note"`
		}
		if err := decode(c.Data, &input); err != nil {
			return nil, err
		}
		if !slices.Contains(domain.RepositoryRoles(), input.Role) {
			return nil, invalid("invalid repository role")
		}
		if input.Note != nil && !validRepositoryNote(*input.Note) {
			return nil, invalid("repository note must be valid text up to 500 characters")
		}
		var repo *domain.Repository
		for i := range st.Repositories {
			if st.Repositories[i].ID == c.ID {
				repo = &st.Repositories[i]
			}
		}
		if repo == nil {
			return nil, missing("repository", c.ID)
		}
		if !repositoryAttached(st, repo.ID) {
			return nil, invalid("repository is detached")
		}
		if c.ProductID != "" && repo.ProductID != c.ProductID {
			return nil, invalid("repository outside product")
		}
		for _, app := range st.Applications {
			if app.RepositoryID == repo.ID && !domain.RepositoryAllows(input.Role, domain.ComponentKind(app)) {
				return nil, invalid("role conflicts with existing component %s", app.ID)
			}
		}
		for _, target := range st.EnvironmentBindings {
			if target.RepositoryID == repo.ID && input.Role != "GITOPS" {
				return nil, invalid("repository has GitOps deployment mappings")
			}
		}
		repo.Role = input.Role
		if input.Note != nil {
			repo.Note = *input.Note
		}
		repo.Actor = c.Actor
		repo.UpdatedAt = m.UpdatedAt
		m.ProductID = repo.ProductID
		if old := repositoryBinding(st, repo.ID); old != nil {
			next := *old
			next.Meta = m
			next.ID = id()
			next.Role = input.Role
			st.RepositoryBindings = append(st.RepositoryBindings, next)
		}
		out = *repo
	case "configure_artifact_retention":
		var err error
		out, m, err = applyRetention(st, c, m)
		if err != nil {
			return nil, err
		}
	case "configure_publication", "record_package_artifact":
		var err error
		out, m, err = applyPublication(st, c, m)
		if err != nil {
			return nil, err
		}
	case "create_test_scenario", "revise_test_scenario", "record_scenario_run":
		var err error
		out, m, err = applyScenario(st, c, m)
		if err != nil {
			return nil, err
		}
	case "update_environment_feature", "assemble_environment", "reconcile_composition", "prepare_release_candidate", "promote_release_candidate", "create_hotfix", "record_runtime_observation":
		var err error
		out, m, err = applyFlow(st, c, m, authority, origin)
		if err != nil {
			return nil, err
		}
	case "create_external_system", "update_external_system", "create_system_relationship", "set_external_scope":
		var err error
		out, m, err = applyExternalSystems(st, c, m)
		if err != nil {
			return nil, err
		}
	case "link_repository_history", "unlink_repository_history":
		var err error
		out, m, err = applyHistoryLink(st, c, m)
		if err != nil {
			return nil, err
		}
	case "refresh_environment_runtime", "grant_connection", "create_github_connection", "create_gitlab_connection", "import_repository", "detach_repository", "set_repository_default_product", "configure_component", "configure_environment", "refresh_integration_git", "refresh_repository_git", "deploy_integration", "deploy_existing_artifact":
		var err error
		out, m, err = applyExternal(st, c, m, authority)
		if err != nil {
			return nil, err
		}
	case "create_application", "record_integration_revision", "plan_composition", "select_composition":
		var err error
		out, m, err = applyComposition(st, c, m)
		if err != nil {
			return nil, err
		}
	case "delete_product":
		if err := deleteProduct(st, c); err != nil {
			return nil, err
		}
		m.ID = c.ProductID
		out = map[string]string{"deleted_product_id": c.ProductID}
	case "create_product":
		if productIDRetired(st, m.ID) {
			if auth.RequiresExistingProduct(ctx) {
				return nil, missing("product", m.ID)
			}
			return nil, invalid("product ID is no longer available")
		}
		v := domain.Product{}
		if e := decodeWritable(c.Data, &v, "name", "description", "visibility"); e != nil {
			return nil, e
		}
		v.Meta = m
		if strings.TrimSpace(v.Name) == "" {
			return nil, invalid("name required")
		}
		if v.Visibility == "" {
			v.Visibility = "shared"
		}
		if v.Visibility != "shared" && v.Visibility != "private" {
			return nil, invalid("visibility must be shared or private")
		}
		v.IdeaPromotion = "ask_owner"
		v.Owner, _ = auth.PrivateProductViewer(ctx)
		if principal, ok := auth.FromContext(ctx); ok && principal.Kind == "agent" && principal.Service {
			if v.Visibility == "private" {
				return nil, auth.ErrForbidden
			}
			v.Owner = principal.Owner
		}
		if v.Visibility == "private" && auth.IsLocalAdmin(ctx) {
			v.Owner = "local"
		}
		if v.Visibility == "private" && v.Owner == "" {
			return nil, fmt.Errorf("%w: PRIVATE_PRODUCT_REQUIRES_USER", auth.ErrForbidden)
		}
		m.ProductID = v.ID
		st.Products = append(st.Products, v)
		out = v
	case "create_feature", "update_feature":
		var v domain.Feature
		var old *domain.Feature
		if c.Action == "update_feature" {
			old = feature(st, c.FeatureID)
			if old == nil {
				return nil, missing("feature", c.FeatureID)
			}
			if old.CompletedAt != nil {
				featurePreviousCompletedAt = old.CompletedAt.UTC().Format(time.RFC3339Nano)
			}
			v = *old
			v.JiraKeys = slices.Clone(old.JiraKeys)
			v.Requirements = slices.Clone(old.Requirements)
			v.Constraints = slices.Clone(old.Constraints)
			v.Repositories = slices.Clone(old.Repositories)
			if old.Priority != nil {
				priority := *old.Priority
				v.Priority = &priority
			}
			m = old.Meta
			m.Actor = c.Actor
			m.UpdatedAt = time.Now().UTC()
		} else {
			v.Status = "active"
			if !productExists(st, c.ProductID) {
				return nil, missing("product", c.ProductID)
			}
		}
		featureData := c.Data
		approvalID := ""
		completedAtText, completedAtSupplied := c.Data["completed_at"]
		if approval, present := c.Data["approval_question_id"]; present && old != nil {
			var ok bool
			if approvalID, ok = approval.(string); !ok || approvalID == "" {
				return nil, invalid("approval_question_id must be a nonempty question ID")
			}
			featureData = make(map[string]any, len(c.Data)-1)
			for key, value := range c.Data {
				if key != "approval_question_id" {
					featureData[key] = value
				}
			}
		}
		if completedAtSupplied {
			copyData := make(map[string]any, len(featureData)-1)
			for key, value := range featureData {
				if key != "completed_at" {
					copyData[key] = value
				}
			}
			featureData = copyData
		}
		if added, present := featureData["add_jira_keys"]; present && old != nil {
			if _, both := featureData["jira_keys"]; both {
				return nil, invalid("give either jira_keys or add_jira_keys")
			}
			var in struct {
				Keys []string `json:"add_jira_keys"`
			}
			if err := decode(map[string]any{"add_jira_keys": added}, &in); err != nil {
				return nil, err
			}
			copyData := make(map[string]any, len(featureData))
			for key, value := range featureData {
				if key != "add_jira_keys" {
					copyData[key] = value
				}
			}
			copyData["jira_keys"] = append(slices.Clone(old.JiraKeys), in.Keys...)
			featureData = copyData
		}
		jiraIssuesRaw, jiraIssuesSupplied := featureData["jira_issues"]
		jiraOnly := old != nil && len(featureData) > 0
		for key := range featureData {
			if key != "jira_keys" && key != "jira_issues" {
				jiraOnly = false
			}
		}
		jiraData := make(map[string]any, len(featureData))
		for key, value := range featureData {
			if key != "jira_issues" {
				jiraData[key] = value
			}
		}
		if e := decodeWritable(jiraData, &v, "title", "problem", "goal", "requirements", "constraints", "context", "repositories", "owner", "status", "priority", "jira_keys"); e != nil {
			return nil, e
		}
		jiraKeys, err := domain.NormalizeJiraKeys(v.JiraKeys)
		if err != nil {
			return nil, invalid("%v", err)
		}
		v.JiraKeys = jiraKeys
		if jiraIssuesSupplied {
			v.JiraKeys, v.JiraIssues, err = mergeJiraIssues(jiraIssuesRaw, v.JiraKeys, v.JiraIssues, m.UpdatedAt)
			if err != nil {
				return nil, err
			}
		} else {
			v.JiraIssues = jiraIssuesInKeyOrder(v.JiraKeys, v.JiraIssues)
		}
		completedAtOnly := old != nil && completedAtSupplied && len(c.Data) == 1
		var requestedCompletedAt *time.Time
		if completedAtSupplied {
			text, ok := completedAtText.(string)
			if !ok || text == "" {
				return nil, invalid("completed_at must be a date or RFC3339 time")
			}
			if v.Status != "completed" {
				return nil, invalid("completed_at is only valid for completed Features")
			}
			at, err := domain.ParseTimeOrDate(text)
			if err != nil || at.After(nowUTC()) {
				return nil, invalid("completed_at must be a valid date or RFC3339 time not in the future")
			}
			requestedCompletedAt = &at
		}
		v.Meta = m
		v.FeatureID = ""
		if old == nil {
			v.Revision = 1
		} else if !sameFeatureContent(old, &v) {
			// Approvals pin the revision; only changed content invalidates them,
			// not Jira keys or an edit that repeats what is there.
			v.Revision++
		}
		if !domain.ValidStatus("feature", v.Status) {
			return nil, invalid("invalid feature status %q", v.Status)
		}
		if old == nil && v.Status != "planned" && v.Status != "active" && v.Status != "idea" {
			return nil, invalid("new feature must be planned, active or idea")
		}
		if old != nil && !domain.CanTransition("feature", old.Status, v.Status) {
			return nil, invalid("feature transition %s -> %s is not allowed", old.Status, v.Status)
		}
		if old != nil && old.Status != v.Status && slices.Contains([]string{"blocked", "idea", "archived"}, v.Status) {
			if err := requireFeatureIneligibilityAuthority(ctx, st, old); err != nil {
				return nil, err
			}
		}
		if old != nil && old.Status != v.Status && old.Status == "archived" {
			restore := featureRestoreStatus(st, old)
			warning := ""
			if !domain.ValidStatus("feature", restore) || restore == "archived" {
				warning = "Prior feature status could not be recovered"
			} else if restore == "completed" && !(old.FilledFrom != nil && !old.FilledFrom.Marked && !featureHasIntegrations(st, old.ID) && old.CompletedAt != nil) && featureCompletionReady(st, v.ID) != nil {
				warning = "Prior completed status no longer satisfies completion requirements"
			}
			if warning != "" {
				restore = "planned"
			}
			if v.Status != restore {
				return nil, invalid("archived feature must be restored to %s", restore)
			}
			if warning != "" {
				if !isWorkDecisionOwner(ctx, productByID(*st, v.ProductID)) {
					return nil, fmt.Errorf("%w: OWNER_APPROVAL_REQUIRED", auth.ErrForbidden)
				}
				const action = "feature_restore_warning"
				st.Events = append(st.Events, domain.Event{ID: id(), Action: action, Actor: c.Actor, At: m.UpdatedAt, EntityID: v.ID, ProductID: v.ProductID, FeatureID: v.ID, Data: domain.Command{Action: action, Actor: c.Actor, Data: map[string]any{"warning": warning, "status": restore}}})
			}
			v.ArchivedFrom = ""
		} else if old != nil && old.Status != v.Status && v.Status == "archived" {
			v.ArchivedFrom = old.Status
		}
		if old != nil && old.Status != v.Status && old.Status != "archived" && v.Status == "ready_for_execution" {
			if old.AwaitingReview() {
				return nil, invalid("filled Feature must be reviewed before ready_for_execution")
			}
			product := productByID(*st, v.ProductID)
			if err := canApproveWork(ctx, st, product, old, nil, approvalID, "ready_for_execution"); err != nil {
				return nil, err
			}
		}
		filledWithoutIntegrations := old != nil && old.FilledFrom != nil && !old.FilledFrom.Marked && !featureHasIntegrations(st, old.ID)
		restoringFilledCompletion := filledWithoutIntegrations && old.Status == "archived" && v.Status == "completed" && old.CompletedAt != nil
		skipCompletionCheck := restoringFilledCompletion || filledWithoutIntegrations && old.Status == "completed"
		if v.Status == "completed" && !jiraOnly && !completedAtOnly {
			if old == nil || old.Status != "completed" {
				if old != nil && old.Status == "archived" && old.CompletedAt != nil {
					v.CompletedAt = copyTime(old.CompletedAt)
				} else {
					v.CompletedAt = &m.UpdatedAt
				}
			}
			if !skipCompletionCheck {
				if err := featureCompletionReady(st, v.ID); err != nil {
					return nil, err
				}
			}
		} else if old != nil && old.Status == "completed" && v.Status != "completed" && v.Status != "archived" {
			v.CompletedAt = nil
		}
		if requestedCompletedAt != nil {
			v.CompletedAt = requestedCompletedAt
		}
		if strings.TrimSpace(v.Title) == "" || strings.TrimSpace(v.Goal) == "" {
			return nil, invalid("title and goal required")
		}
		if !jiraOnly {
			retained := []string(nil)
			if old != nil {
				retained = old.Repositories
			}
			if e := repositoriesWithRetained(st, v.Repositories, v.ProductID, retained); e != nil {
				return nil, e
			}
		}
		if old != nil {
			*old = v
			if !jiraOnly {
				supersedeIdeaDecisions(st, old, c.Actor, m.UpdatedAt)
			}
			for _, child := range st.Integrations {
				if !jiraOnly && child.FeatureID == v.ID {
					if err := validateIntegration(st, child, &child); err != nil {
						return nil, err
					}
				}
			}
		} else {
			st.Features = append(st.Features, v)
		}
		out = v
	case "move_feature":
		var err error
		out, m, err = applyMoveFeature(st, c, m)
		if err != nil {
			return nil, err
		}
	case "create_integration", "update_integration":
		if _, supplied := c.Data["assignee"]; supplied {
			return nil, invalid("use assign_integration to set assignee")
		}
		var v domain.Integration
		var old *domain.Integration
		if c.Action == "update_integration" {
			old = integration(st, c.IntegrationID)
			if old == nil {
				return nil, missing("integration", c.IntegrationID)
			}
			jiraOnly := len(c.Data) == 1
			_, hasJira := c.Data["jira_keys"]
			jiraOnly = jiraOnly && hasJira
			if old.Status == "released" && !jiraOnly {
				return nil, invalid("released integration is immutable")
			}
			v = *old
			v.JiraKeys = slices.Clone(old.JiraKeys)
			m = old.Meta
			m.Actor = c.Actor
			m.UpdatedAt = time.Now().UTC()
			v.Dependencies = slices.Clone(old.Dependencies)
			v.Commits = slices.Clone(old.Commits)
			v.AcceptanceCriteria = slices.Clone(old.AcceptanceCriteria)
			v.Branches = slices.Clone(old.Branches)
			v.Repositories = slices.Clone(old.Repositories)
			v.PullRequests = slices.Clone(old.PullRequests)
			v.Completed = slices.Clone(old.Completed)
			v.Remaining = slices.Clone(old.Remaining)
			v.WorkingAreas = slices.Clone(old.WorkingAreas)
		} else {
			if feature(st, c.FeatureID) == nil {
				return nil, missing("feature", c.FeatureID)
			}
			v.Status = "planned"
		}
		if e := decodeWritable(c.Data, &v, "title", "objective", "rationale", "dependencies", "acceptance_criteria", "owner", "repositories", "branches", "commits", "pull_requests", "completed", "remaining", "working_areas", "position", "jira_keys"); e != nil {
			return nil, e
		}
		jiraKeys, err := domain.NormalizeJiraKeys(v.JiraKeys)
		if err != nil {
			return nil, invalid("%v", err)
		}
		v.JiraKeys = jiraKeys
		jiraOnly := old != nil && len(c.Data) == 1 && func() bool { _, ok := c.Data["jira_keys"]; return ok }()
		v.Meta = m
		if old != nil && !jiraOnly && (old.Status == "ready" || !slices.Equal(old.Dependencies, v.Dependencies) || !slices.Equal(old.Commits, v.Commits) || !slices.Equal(old.AcceptanceCriteria, v.AcceptanceCriteria) || !slices.Equal(old.Repositories, v.Repositories)) {
			if err := rejectForeignWork(ctx, old); err != nil {
				return nil, err
			}
		}
		if !jiraOnly {
			if e := validateIntegration(st, v, old); e != nil {
				return nil, e
			}
		}
		if old != nil && v.Status == "ready" && !jiraOnly {
			if err := guardFeatureStart(ctx, st, &v); err != nil {
				return nil, err
			}
			v.Status = "working"
			if parent := feature(st, v.FeatureID); parent != nil && parent.Status == "completed" {
				parent.Status = "active"
				parent.CompletedAt = nil
				parent.UpdatedAt = m.UpdatedAt
				parent.Revision++
			}
		}
		if old != nil {
			*old = v
		} else {
			st.Integrations = append(st.Integrations, v)
			if parent := feature(st, v.FeatureID); parent != nil && parent.Status == "completed" {
				parent.Status = "active"
				parent.CompletedAt = nil
				parent.UpdatedAt = m.UpdatedAt
				parent.Revision++
			}
		}
		out = v
	case "start_integration", "complete_integration", "transition_integration":
		v := integration(st, c.IntegrationID)
		if v == nil {
			return nil, missing("integration", c.IntegrationID)
		}
		if err := rejectForeignWork(ctx, v); err != nil {
			return nil, err
		}
		if v.Status == "released" {
			return nil, invalid("released integration is immutable")
		}
		status, _ := c.Data["status"].(string)
		if c.Action == "start_integration" {
			status = "working"
		}
		if c.Action == "complete_integration" {
			status = "ready"
		}
		if !domain.CanTransition("integration", v.Status, status) || status == "released" {
			return nil, invalid("integration transition %s -> %s is not allowed", v.Status, status)
		}
		if status == "ready" {
			if e := readiness(st, *v); e != nil {
				return nil, e
			}
		}
		if status == "working" && v.Status != "working" {
			if err := guardFeatureStart(ctx, st, v); err != nil {
				return nil, err
			}
		}
		v.Status = status
		if status != "ready" {
			if parent := feature(st, v.FeatureID); parent != nil && parent.Status == "completed" {
				parent.Status = "active"
				parent.CompletedAt = nil
				parent.UpdatedAt = time.Now().UTC()
				parent.Revision++
			}
		}
		if status == "working" {
			v.Owner = c.Actor
		}
		v.Actor = c.Actor
		v.UpdatedAt = m.UpdatedAt
		out = *v
		m = v.Meta
	case "record_progress", "record_decision", "record_discovery", "add_blocker", "handoff":
		if feature(st, c.FeatureID) == nil {
			return nil, missing("feature", c.FeatureID)
		}
		v := domain.Memory{}
		memoryData := c.Data
		if c.Action == "record_progress" {
			memoryData = map[string]any{}
			for k, val := range c.Data {
				if k != "execution_fence" && k != "execution_unfenced" {
					memoryData[k] = val
				}
			}
		}
		fields := []string{"title", "body", "reason", "completed", "current", "remaining", "next", "warnings", "commit", "deployment", "session"}
		if c.Action == "add_blocker" {
			fields = append(fields, "owner")
		}
		if c.Action == "record_decision" {
			fields = append(fields, "rejected", "forced_by", "decided_by", "replaces", "paths", "merge_request")
		}
		if e := decodeWritable(memoryData, &v, fields...); e != nil {
			return nil, e
		}
		v.Meta = m
		v.IntegrationID = c.IntegrationID
		v.Kind = map[string]string{"record_progress": "progress", "record_decision": "decision", "record_discovery": "discovery", "add_blocker": "blocker", "handoff": "handoff"}[c.Action]
		if v.Kind == "blocker" {
			v.Status = "open"
		}
		if v.Title == "" && v.Body == "" && v.Current == "" && len(v.Completed) == 0 && len(v.Next) == 0 {
			return nil, invalid("memory content required")
		}
		if v.Kind == "decision" && v.Reason == "" {
			return nil, invalid("decision reason required")
		}
		if v.Kind == "decision" {
			if err := validateDecision(&v); err != nil {
				return nil, err
			}
			if v.DecidedBy != "" && v.DecidedBy != c.Actor {
				if err := requirePersonsWord(ctx); err != nil {
					return nil, fmt.Errorf("decided_by: %w", err)
				}
			}
			if v.Replaces != "" {
				old := decisionMemory(st, v.Replaces)
				if old == nil || old.Kind != "decision" || old.ProductID != m.ProductID {
					return nil, missing("decision", v.Replaces)
				}
				if old.ReplacedBy != "" {
					current := old
					for n := 0; n < len(st.Memories) && current.ReplacedBy != ""; n++ {
						next := decisionMemory(st, current.ReplacedBy)
						if next == nil || next.ProductID != m.ProductID {
							return nil, invalid("decision %s was replaced by a decision outside this Product", v.Replaces)
						}
						current = next
					}
					return nil, invalid("decision %s is already replaced by %s", v.Replaces, current.ID)
				}
				old.Status, old.ReplacedBy, old.UpdatedAt = "replaced", v.ID, m.UpdatedAt
			}
		}
		if c.Action == "record_progress" && c.IntegrationID != "" {
			in := integration(st, c.IntegrationID)
			if err := rejectForeignWork(ctx, in); err != nil {
				return nil, err
			}
			if in.Status == "released" {
				return nil, invalid("released integration is immutable")
			}
			if _, ok := c.Data["completed"]; ok {
				in.Completed = v.Completed
			}
			if _, ok := c.Data["remaining"]; ok {
				in.Remaining = v.Remaining
			}
			in.UpdatedAt = m.UpdatedAt
			in.LastRecordedProgress = &m.UpdatedAt
			if ex := executionFor(st, c.IntegrationID); ex != nil {
				if ex.State == "running" && c.Data["execution_unfenced"] != true {
					ex.LastProgress = &m.UpdatedAt
				}
			}
		}
		st.Memories = append(st.Memories, v)
		out = v
	case "resolve_blocker":
		found := false
		for i := range st.Memories {
			v := &st.Memories[i]
			if v.ID != c.ID || v.Kind != "blocker" {
				continue
			}
			if v.Status != "open" {
				return nil, invalid("blocker already resolved")
			}
			body, _ := c.Data["body"].(string)
			if body == "" {
				return nil, invalid("resolution body required")
			}
			v.Status = "resolved"
			v.Resolution = body
			v.UpdatedAt = m.UpdatedAt
			m = v.Meta
			out = *v
			found = true
		}
		if !found {
			return nil, missing("blocker", c.ID)
		}
	case "create_gate":
		if feature(st, c.FeatureID) == nil {
			return nil, missing("feature", c.FeatureID)
		}
		v := domain.Gate{Blocking: true}
		if e := decodeWritable(c.Data, &v, "title", "reason", "integration_ids", "position", "blocking", "environment_id", "commit", "deployment"); e != nil {
			return nil, e
		}
		v.Meta = m
		v.Result = "pending"
		if v.Title == "" || v.Reason == "" || len(v.IntegrationIDs) == 0 {
			return nil, invalid("title, reason and integration_ids required")
		}
		if e := refs(st, v.IntegrationIDs, v.FeatureID); e != nil {
			return nil, e
		}
		if e := env(st, v.EnvironmentID, v.ProductID); e != nil {
			return nil, e
		}
		st.Gates = append(st.Gates, v)
		out = v
	case "add_check":
		g := gate(st, c.GateID)
		if g == nil {
			return nil, missing("gate", c.GateID)
		}
		v := domain.Check{}
		if e := decodeWritable(c.Data, &v, "title", "mechanism", "instructions"); e != nil {
			return nil, e
		}
		m.ProductID = g.ProductID
		m.FeatureID = g.FeatureID
		v.Meta = m
		v.GateID = g.ID
		if v.Title == "" || v.Mechanism == "" {
			return nil, invalid("title and mechanism required")
		}
		st.Checks = append(st.Checks, v)
		out = v
	case "record_check_result":
		ch := check(st, c.CheckID)
		if ch == nil {
			return nil, missing("check", c.CheckID)
		}
		if _, set := c.Data["external_scope_id"]; set {
			return nil, invalid("external_scope_id is set by the server")
		}
		v := domain.CheckResult{}
		if e := decodeWritable(c.Data, &v, "result", "commit", "environment_id", "deployment", "steps", "observations", "logs", "artifacts"); e != nil {
			return nil, e
		}
		m.ProductID = ch.ProductID
		m.FeatureID = ch.FeatureID
		v.Meta = m
		v.CheckID = ch.ID
		scopeID := currentGateScopeID(st, ch.GateID)
		v.ExternalScopeID = &scopeID
		if v.Commit == "" && v.Deployment == "" {
			return nil, invalid("tested commit or deployment required")
		}
		if !domain.ValidStatus("check_result", v.Result) {
			return nil, invalid("invalid check result")
		}
		if e := env(st, v.EnvironmentID, v.ProductID); e != nil {
			return nil, e
		}
		st.Results = append(st.Results, v)
		out = v
	case "record_finding":
		r := result(st, c.ResultID)
		if r == nil {
			return nil, missing("result", c.ResultID)
		}
		if r.Result != "failed" && r.Result != "blocked" {
			return nil, invalid("findings require failed or blocked result")
		}
		v := domain.Finding{BlocksRelease: true}
		if e := decodeWritable(c.Data, &v, "title", "severity", "body", "integration_ids", "gate_ids", "blocks_release"); e != nil {
			return nil, e
		}
		m.ProductID = r.ProductID
		m.FeatureID = r.FeatureID
		v.Meta = m
		v.ResultID = r.ID
		v.ReviewSource = nil
		v.Status = "open"
		v.Resolution = ""
		v.FixCommit = ""
		if v.Title == "" || v.Severity == "" {
			return nil, invalid("title and severity required")
		}
		if e := refs(st, v.IntegrationIDs, v.FeatureID); e != nil {
			return nil, e
		}
		if len(v.GateIDs) == 0 {
			v.GateIDs = []string{check(st, r.CheckID).GateID}
		}
		for _, i := range v.GateIDs {
			g := gate(st, i)
			if g == nil || g.FeatureID != v.FeatureID {
				return nil, invalid("finding gate outside feature")
			}
		}
		st.Findings = append(st.Findings, v)
		out = v
	case "resolve_finding":
		found := false
		for i := range st.Findings {
			v := &st.Findings[i]
			if v.ID != c.ID {
				continue
			}
			if v.Status != "open" {
				return nil, invalid("finding already resolved")
			}
			body, _ := c.Data["body"].(string)
			if body == "" {
				return nil, invalid("resolution body required")
			}
			v.Status = "resolved"
			v.Resolution = body
			v.FixCommit, _ = c.Data["commit"].(string)
			v.UpdatedAt = m.UpdatedAt
			m = v.Meta
			out = *v
			found = true
		}
		if !found {
			return nil, missing("finding", c.ID)
		}
	case "create_environment", "update_environment":
		var v domain.Environment
		var old *domain.Environment
		if c.Action == "update_environment" {
			for i := range st.Environments {
				if st.Environments[i].ID == c.ID {
					old = &st.Environments[i]
				}
			}
			if old == nil {
				return nil, missing("environment", c.ID)
			}
			v = *old
			m = old.Meta
			m.Actor = c.Actor
			m.UpdatedAt = time.Now().UTC()
		} else if !productExists(st, c.ProductID) {
			return nil, missing("product", c.ProductID)
		}
		if e := decodeWritable(c.Data, &v, "name", "cluster", "namespace", "parameters", "desired", "reconciled", "runtime", "composition"); e != nil {
			return nil, e
		}
		v.Meta = m
		v.Name = strings.TrimSpace(v.Name)
		v.Cluster = strings.TrimSpace(v.Cluster)
		v.Namespace = strings.TrimSpace(v.Namespace)
		if v.Name == "" {
			return nil, invalid("name required")
		}
		for _, existing := range st.Environments {
			if existing.ID != v.ID && existing.ProductID == v.ProductID && strings.EqualFold(strings.TrimSpace(existing.Name), v.Name) {
				return nil, invalid("environment name already exists in product")
			}
		}
		if old != nil && (old.Cluster != v.Cluster || old.Namespace != v.Namespace) {
			if e := selectionAllowed(st, old.ID); e != nil {
				return nil, e
			}
			if e := advanceSelection(&v); e != nil {
				return nil, e
			}
			v.DesiredCompositionID = ""
			v.DesiredOperationID = ""
		}
		if old != nil {
			*old = v
		} else {
			st.Environments = append(st.Environments, v)
		}
		out = v
	case "create_repository":
		if !productExists(st, c.ProductID) {
			return nil, missing("product", c.ProductID)
		}
		v := domain.Repository{Role: "APPLICATION"}
		if e := decodeWritable(c.Data, &v, "name", "url", "provider", "role", "note"); e != nil {
			return nil, e
		}
		v.Meta = m
		if !slices.Contains(domain.RepositoryRoles(), v.Role) {
			return nil, invalid("invalid repository role")
		}
		if !validRepositoryNote(v.Note) {
			return nil, invalid("repository note must be valid text up to 500 characters")
		}
		if v.Name == "" || v.URL == "" {
			return nil, invalid("name and url required")
		}
		if workspace.CloneURLHasCredentials(v.URL) {
			return nil, invalid("repository clone URL must not contain credentials, query parameters or a fragment")
		}
		st.Repositories = append(st.Repositories, v)
		out = v
	case "plan_release":
		if !productExists(st, c.ProductID) {
			return nil, missing("product", c.ProductID)
		}
		v := domain.Release{}
		if e := decodeWritable(c.Data, &v, "name", "integration_ids", "excluded_integration_ids", "notes"); e != nil {
			return nil, e
		}
		v.Meta = m
		v.Status = "planned"
		v.Snapshots = []domain.Integration{}
		if v.Name == "" || len(v.IntegrationIDs) == 0 {
			return nil, invalid("name and integration_ids required")
		}
		for _, i := range v.IntegrationIDs {
			in := integration(st, i)
			if in == nil || in.ProductID != v.ProductID {
				return nil, invalid("integration outside product")
			}
			if in.Status != "ready" && in.Status != "released" {
				return nil, invalid("release integration must be ready")
			}
			if e := readiness(st, *in); e != nil {
				return nil, e
			}
			v.Snapshots = append(v.Snapshots, *in)
			for _, dep := range in.Dependencies {
				d := integration(st, dep)
				if d.Status != "released" && !slices.Contains(v.IntegrationIDs, dep) {
					return nil, invalid("release excludes unreleased dependency %s", dep)
				}
			}
		}
		for _, i := range v.ExcludedIntegrationIDs {
			in := integration(st, i)
			if in == nil || in.ProductID != v.ProductID || slices.Contains(v.IntegrationIDs, i) {
				return nil, invalid("invalid excluded integration")
			}
		}
		st.Releases = append(st.Releases, v)
		out = v
	case "record_release":
		if !productExists(st, c.ProductID) {
			return nil, missing("product", c.ProductID)
		}
		v := domain.Release{Status: "released", RecordedExternally: true}
		if e := decodeWritable(c.Data, &v, "name", "environment_id", "integration_ids", "excluded_integration_ids", "notes", "evidence", "source_commits", "artifact_digests", "gitops_commits"); e != nil {
			return nil, e
		}
		if v.Name == "" || len(v.IntegrationIDs) == 0 || v.EnvironmentID == "" {
			return nil, invalid("name, environment_id and integration_ids required")
		}
		foundEnvironment := false
		for _, environment := range st.Environments {
			if environment.ID != v.EnvironmentID {
				continue
			}
			if environment.ProductID != c.ProductID {
				return nil, invalid("release environment outside product")
			}
			foundEnvironment = true
			break
		}
		if !foundEnvironment {
			return nil, missing("environment", v.EnvironmentID)
		}
		v.Meta = m
		v.ProductID = c.ProductID
		v.Status = "released"
		v.RecordedExternally = true
		v.Snapshots = []domain.Integration{}
		seen := map[string]bool{}
		for _, integrationID := range v.IntegrationIDs {
			if seen[integrationID] {
				return nil, invalid("duplicate release integration")
			}
			seen[integrationID] = true
			in := integration(st, integrationID)
			if in == nil || in.ProductID != c.ProductID {
				return nil, invalid("release integration outside product")
			}
			v.Snapshots = append(v.Snapshots, *in)
		}
		for _, integrationID := range v.ExcludedIntegrationIDs {
			in := integration(st, integrationID)
			if in == nil || in.ProductID != c.ProductID || seen[integrationID] {
				return nil, invalid("invalid excluded integration")
			}
		}
		st.Releases = append(st.Releases, v)
		out = v
	default:
		if applyPlugin != nil {
			var err error
			out, err = applyPlugin(st, c, m)
			if err != nil {
				return nil, err
			}
		}
	}
	if c.Action == "create_feature" || c.Action == "update_feature" {
		m.FeatureID = m.ID
	}
	for i := operationCount; i < len(st.Operations); i++ {
		op := &st.Operations[i]
		if e := environmentByID(st, op.EnvironmentID); e != nil {
			op.ReservationEpoch = e.ReservationEpoch
		}
		if returned, ok := out.(domain.ExternalOperation); ok && returned.ID == op.ID {
			out = *op
		}
	}
	eventAt := time.Now().UTC()
	if c.Action == "move_feature" {
		if moved, ok := out.(domain.MoveFeatureResult); ok && moved.FromProductID != "" && moved.FromProductID != moved.ToProductID {
			if c.Data == nil {
				c.Data = map[string]any{}
			}
			c.Data["from_product_id"], c.Data["to_product_id"] = moved.FromProductID, moved.ToProductID
		}
	}
	if c.Action == "release_artifact_pin" {
		eventAt = m.UpdatedAt
	}
	c.ProductID = m.ProductID
	eventCommand := c
	if c.Action == "update_feature" {
		if _, supplied := c.Data["completed_at"]; supplied {
			data := make(map[string]any, len(c.Data)+1)
			for key, value := range c.Data {
				data[key] = value
			}
			data["previous_completed_at"] = featurePreviousCompletedAt
			if current := feature(st, c.FeatureID); current != nil && current.CompletedAt != nil {
				data["completed_at"] = current.CompletedAt.UTC().Format(time.RFC3339Nano)
			}
			eventCommand.Data = data
		}
	}
	if c.Action != "move_feature" || m.ProductID != "" {
		st.Events = append(st.Events, domain.Event{ID: id(), Action: c.Action, Actor: c.Actor, At: eventAt, EntityID: m.ID, ProductID: m.ProductID, FeatureID: m.FeatureID, Data: eventCommand})
	}
	derive(st)
	return out, nil
}

func commandNeedsNewID(c domain.Command) bool {
	return c.ID != "" && !slices.Contains([]string{"release_artifact_pin", "update_feature", "update_integration", "start_integration", "complete_integration", "transition_integration", "resolve_blocker", "resolve_finding", "update_environment", "select_composition", "update_external_system", "reconcile_composition", "promote_release_candidate", "record_runtime_observation", "classify_repository", "detach_repository", "set_repository_default_product"}, c.Action)
}

// Resolve embedded Meta.ID paths once. FieldByName per retained record allocates
// and turns a simple identity check into a large-state hot path.
var stateIDPaths = func() [][]int {
	typ := reflect.TypeOf(domain.State{})
	paths := make([][]int, typ.NumField())
	for i := range paths {
		field, ok := typ.Field(i).Type.Elem().FieldByName("ID")
		if !ok {
			panic("State collection has no ID")
		}
		paths[i] = field.Index
	}
	return paths
}()

func stateHasID(st domain.State, id string) bool {
	value := reflect.ValueOf(st)
	for i, path := range stateIDPaths {
		field := value.Field(i)
		for j := 0; j < field.Len(); j++ {
			if field.Index(j).FieldByIndex(path).String() == id {
				return true
			}
		}
	}
	return false
}
