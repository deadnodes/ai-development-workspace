package application

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"releasecontrol/internal/buildconfig"
	"releasecontrol/internal/buildregistry"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/imagesigning"
	"releasecontrol/internal/providers/forgejo"
	"sort"
	"sync"
	"time"
)

// ForgejoBuildProvider keeps provider execution replaceable without duplicating policy.
type ForgejoBuildProvider interface {
	IsAncestor(context.Context, buildconfig.Connection, string, string, string) (bool, error)
	BranchHead(context.Context, buildconfig.Connection, string, string) (string, error)
	CommitExists(context.Context, buildconfig.Connection, string, string) error
	Dispatch(context.Context, buildconfig.Connection, string, string, string, string, string) (forgejo.Run, error)
	GetRun(context.Context, buildconfig.Connection, string, int64) (forgejo.Run, error)
	ListRuns(context.Context, buildconfig.Connection, string, string, forgejo.Filter) (forgejo.Page, error)
}
type BuildRegistry interface {
	Resolve(context.Context, buildconfig.Registry, string, string) (buildregistry.Artifact, error)
}
type imageSigner interface {
	Publish(context.Context, buildconfig.Registry, string, string, buildconfig.SigningKey, string, string, string, imagesigning.Predicate) (int, error)
	Verify(context.Context, buildconfig.Registry, string, string, string, buildconfig.SigningKey) bool
	Inspect(context.Context, buildconfig.Registry, string, string, string) (string, error)
	SecurityEvidence(context.Context, buildconfig.Registry, string, string, string) (imagesigning.SecurityEvidence, error)
}
type buildRuntime struct {
	signer           imageSigner
	signingMu        sync.Mutex
	autoHeadsMu      sync.RWMutex
	autoHeads        map[string]*autoHead
	autoDone         map[string]bool
	legacyGlobal     string
	buildHashes      map[string]string
	deploymentHashes map[string]string
	config           *buildconfig.Config
	provider         ForgejoBuildProvider
	registry         BuildRegistry
	mu               sync.Mutex
}

// ConfigureBuilds is startup operator authority, never a client command.
func (s *Service) ConfigureBuilds(c *buildconfig.Config, p ForgejoBuildProvider, r BuildRegistry) error {
	raw, e := json.Marshal(c)
	if e != nil {
		return e
	}
	var copy buildconfig.Config
	if json.Unmarshal(raw, &copy) != nil {
		return invalid("invalid build authority")
	}
	// Marshal omits an explicit zero from the optional JSON field; retain its
	// presence marker so zero continues to disable the watchdog after copying.
	copy.StaleOperationSeconds = c.StaleOperationSeconds
	if c.StaleOperationSecondsConfigured() {
		copy.MarkStaleOperationSecondsConfigured()
	}
	if e = copy.Validate(); e != nil {
		return e
	}
	s.executionDefaults = &copy
	if p == nil || r == nil {
		return invalid("build adapters required")
	}
	hashConfig := copy
	hashConfig.Signing = nil
	// The watchdog is lifecycle policy, not provider authority. Keep it out of
	// the legacy global fingerprint so adding/changing its threshold does not
	// invalidate existing build and deployment authority hashes.
	hashConfig.StaleOperationSeconds = 0
	// Execution policy is not build authority. Keep its fields zero and omitted
	// so legacy global fingerprints remain byte-identical to the pre-execution form.
	hashConfig.ReconcileInterval = 0
	hashConfig.HeartbeatInterval = 0
	hashConfig.LeaseTTL = 0
	hashConfig.StalledTimeout = 0
	hashConfig.NotifyRetrySeconds = 0
	hashConfig.MaxBackoffSeconds = 0
	hashConfig.EscalateAfterAttempts = 0
	hashConfig.EscalateAfterDelivered = 0
	hashConfig.TurnEndDebounceSeconds = 0
	a := &buildRuntime{legacyGlobal: buildFingerprint(struct {
		buildconfig.Config
		Rollout *buildconfig.RolloutConfig `json:"rollout,omitempty"`
	}{hashConfig, rolloutAuthority(copy.Profiles, copy.Rollout)}), buildHashes: map[string]string{}, deploymentHashes: map[string]string{}, config: &copy, provider: p, registry: r}
	// Build scope: every Profile field except Deployments, RequiredStatusContexts, CIGate, AutoDeployDev
	// and RequireSecurityGate (enabling the gate must not orphan builds made before it);
	// Connection ID, Kind, APIURL, Owner, TokenRef; Pool ID and MaxInFlight; Registry ID, Origin,
	// InsecureHTTP; global TimeoutSeconds and RunLookbackSeconds.
	// Deployment scope adds optional CIGate, RequiredStatusContexts, the profile's dev target,
	// and DevGitOps (all fields) and registry. Unrelated profiles and unreferenced
	// resources are excluded.
	for _, profile := range copy.Profiles {
		buildProfile := profile
		buildProfile.AutoDeployDev = nil
		buildProfile.RequireSecurityGate = false
		buildProfile.CIGate = nil
		buildProfile.Deployments = nil
		buildProfile.RequiredStatusContexts = nil
		pool := buildconfig.Pool{ID: profile.PoolID, MaxInFlight: copy.Capacity(profile.PoolID)}
		registry := copy.Registry(profile.RegistryID)
		hash := buildFingerprint(struct {
			Profile                            buildconfig.Profile
			Connection                         buildconfig.Connection
			Pool                               buildconfig.Pool
			Registry                           buildconfig.Registry
			TimeoutSeconds, RunLookbackSeconds int
		}{buildProfile, copy.Connection(profile.ConnectionID), pool, registry, copy.TimeoutSeconds, copy.RunLookbackSeconds})
		a.buildHashes[profile.ID] = hash
		gitops, _ := copy.DevGitOps()
		a.deploymentHashes[profile.ID] = buildFingerprint(struct {
			AutoDeployDev          *bool                      `json:",omitempty"`
			CIGate                 *buildconfig.CIGate        `json:",omitempty"`
			Rollout                *buildconfig.RolloutConfig `json:",omitempty"`
			BuildAuthority         string
			RequiredStatusContexts []string
			Dev                    buildconfig.DeploymentTarget
			GitOps                 buildconfig.GitOps
			Registry               buildconfig.Registry
		}{profile.AutoDeployDev, profile.CIGate, rolloutAuthority([]buildconfig.Profile{profile}, copy.Rollout), hash, profile.RequiredStatusContexts, profile.Deployments["dev"], gitops, registry})
	}
	a.signer = imagesigning.New()
	s.builds = a
	return nil
}

// Legacy global hashes remain valid only while the complete config is unchanged.
// This compatibility shim can be dropped once pre-profile-authority records expire.
func (a *buildRuntime) buildAuthorityMatches(profileID, hash string) bool {
	current := a.buildHashes[profileID]
	return current != "" && (hash == current || hash == a.legacyGlobal)
}
func (a *buildRuntime) deploymentAuthorityMatches(profileID, hash string) bool {
	current := a.deploymentHashes[profileID]
	return current != "" && (hash == current || hash == a.legacyGlobal)
}

func buildActive(b domain.Build) bool {
	return !b.RestoreQuarantined && (b.Status == "DISPATCHED" || b.Status == "RUNNING" || b.Status == "RECONCILIATION_REQUIRED")
}
func branchBuildKey(b domain.Build) string {
	return b.ProductID + "\x00" + b.ProfileID + "\x00" + b.Branch
}
func waitingBuildID(builds []domain.Build, b domain.Build) string {
	if b.Branch == "" || b.Status != "QUEUED" {
		return ""
	}
	for _, x := range builds {
		if x.ProductID == b.ProductID && x.ProfileID == b.ProfileID && x.Branch == b.Branch && buildActive(x) {
			return x.ID
		}
	}
	return ""
}
func (s *Service) coalesceQueuedBranches(ctx context.Context) error {
	snapshot, err := s.buildSnapshot(ctx)
	if err != nil {
		return err
	}
	newest := map[string]domain.Build{}
	queued := map[string]domain.Build{}
	for _, b := range snapshot.Builds {
		if b.Status == "QUEUED" && !b.RestoreQuarantined && b.Branch != "" {
			queued[b.ID] = b
			k := branchBuildKey(b)
			old, ok := newest[k]
			if !ok || compareBuildAge(b, old) >= 0 {
				newest[k] = b
			}
		}
	}
	// Nothing to coalesce: avoid a store write on every dispatcher tick.
	if len(queued) == len(newest) {
		return nil
	}
	return s.store.Update(ctx, func(st *domain.State) error {
		current := make(map[string]domain.Build, len(st.Builds))
		for _, b := range st.Builds {
			current[b.ID] = b
		}
		now := time.Now().UTC()
		for i := range st.Builds {
			b := &st.Builds[i]
			n, ok := newest[branchBuildKey(*b)]
			old, captured := queued[b.ID]
			currentOld, oldExists := current[b.ID]
			currentNewest, newestExists := current[n.ID]
			if ok && captured && oldExists && newestExists && b.ID != n.ID && b.SourceSHA != n.SourceSHA && b.Status == "QUEUED" && b.UpdatedAt.Equal(old.UpdatedAt) && currentOld.Status == "QUEUED" && currentNewest.Status == "QUEUED" && currentNewest.UpdatedAt.Equal(n.UpdatedAt) {
				b.Status, b.FailureCode, b.SupersededBy = "CANCELLED", "SUPERSEDED", n.ID
				b.UpdatedAt, b.FinishedAt = now, &now
				buildEvent(st, *b, "supersede_build")
				supersedeEventData(st, n.ID, b.SourceSHA, n.SourceSHA)
				st.Events[len(st.Events)-1].Data.Data["reason"] = "branch_newer_queued"
			}
		}
		return nil
	})
}
func buildStatus(s string) bool { return domain.ValidStatus("build", s) }

func buildEvent(st *domain.State, b domain.Build, action string) {
	st.Events = append(st.Events, domain.Event{ID: id(), Action: action, Actor: b.Actor, At: b.UpdatedAt, EntityID: b.ID, ProductID: b.ProductID, Data: domain.Command{Action: action, ProductID: b.ProductID, ID: b.ID, Actor: b.Actor, Data: map[string]any{"status": b.Status}}})
}
func (s *Service) QueueBuild(ctx context.Context, in domain.QueueBuildRequest) (domain.Build, error) {
	var out domain.Build
	if err := s.requireWorkers("queue_build"); err != nil {
		return out, err
	}
	if in.ProductID == "" {
		return out, invalid("product_id required")
	}
	if e := s.authorizeProductMutation(ctx, "write", in.ProductID); e != nil {
		return out, e
	}
	if e := s.preflightPlugin(ctx, "builds", in.ProductID); e != nil {
		return out, e
	}
	a := s.builds
	if a == nil {
		return out, invalid("builds not configured")
	}
	p, ok := a.config.Profile(in.ProfileID)
	if !ok || p.ProductID != in.ProductID {
		return out, invalid("profile not configured for Product")
	}
	if in.Branch != "" && in.SHA != "" {
		return out, invalid("branch and sha are mutually exclusive")
	}
	_, automatic := ctx.Value(autoHeadKey{}).(autoHeadObservation)
	if len(in.RequestKey) > 128 && (!automatic || len(in.RequestKey) > 256) {
		return out, invalid("invalid request_key")
	}
	if in.SHA != "" {
		if !buildconfig.SHA.MatchString(in.SHA) {
			return out, invalid("invalid sha")
		}
	} else {
		if in.Branch == "" {
			in.Branch = p.DefaultBranch
		}
		if !buildconfig.Branch(in.Branch) {
			return out, invalid("invalid branch")
		}
	}
	// Receipts bind normalized selectors; a branch's resolved SHA is historical
	// evidence, not a selector to resolve again on replay.
	replay := func(st *domain.State) (bool, error) {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return true, err
		}
		for _, receipt := range st.BuildReceipts {
			if in.RequestKey != "" && receipt.ProductID == in.ProductID && receipt.RequestKey == in.RequestKey {
				if receipt.Workflow != p.Workflow || receipt.ProfileID != p.ID || receipt.Branch != in.Branch || in.SHA != "" && receipt.SourceSHA != in.SHA {
					return true, invalid("REQUEST_KEY_CONFLICT")
				}
				for _, b := range st.Builds {
					if b.ID == receipt.BuildID {
						out = b
						return true, nil
					}
				}
				return true, invalid("build receipt missing handle")
			}
		}
		return false, nil
	}
	if in.RequestKey != "" {
		var found bool
		err := s.view(ctx, func(st *domain.State) error {
			var err error
			found, err = replay(st)
			if found {
				out = copyBuild(out)
			}
			return err
		})
		if err != nil || found {
			return out, err
		}
	}
	head := in.SHA
	var e error
	if head != "" {
		if e = a.provider.CommitExists(ctx, a.config.Connection(p.ConnectionID), p.Repository, head); e != nil {
			return out, invalid("commit observation failed")
		}
	} else {
		if observed, ok := ctx.Value(autoHeadKey{}).(autoHeadObservation); ok && observed.profile == p.ID && observed.branch == in.Branch {
			head = observed.sha
		} else {
			head, e = a.provider.BranchHead(ctx, a.config.Connection(p.ConnectionID), p.Repository, in.Branch)
		}
		if e != nil {
			return out, errors.New("build branch observation failed")
		}
		if !buildconfig.SHA.MatchString(head) {
			return out, invalid("invalid provider HEAD")
		}
	}
	// Copy candidates under the view, then perform provider I/O without store locks.
	// For a branch request, the observed branch head is the newest intent regardless
	// of ancestry. SHA requests have no branch queue to coalesce.
	e = s.store.Update(ctx, func(st *domain.State) error {
		if !productExists(st, in.ProductID) {
			return missing("product", in.ProductID)
		}
		if err := s.requirePlugin(st, "builds", in.ProductID); err != nil {
			return err
		}
		// Recheck atomically in case another request bound the key during I/O.
		if found, err := replay(st); found {
			return err
		}
		bind := func(b domain.Build) {
			if in.RequestKey != "" {
				st.BuildReceipts = append(st.BuildReceipts, domain.BuildReceipt{Meta: domain.Meta{ID: id(), ProductID: in.ProductID, Actor: attributedActor(ctx, "agent"), CreatedAt: time.Now().UTC()}, RequestKey: in.RequestKey, BuildID: b.ID, Workflow: p.Workflow, ProfileID: p.ID, Branch: in.Branch, SourceSHA: head})
			}
		}

		var previous *domain.Build
		for i := range st.Builds {
			b := &st.Builds[i]
			if b.ProfileID == p.ID && b.ProductID == in.ProductID && b.SourceSHA == head && (!automatic || b.Branch == in.Branch) && b.Workflow == p.Workflow && a.buildAuthorityMatches(b.ProfileID, b.AuthorityHash) {
				preGateSuccessfulBuild := b.Status == "SUCCEEDED" && p.RequireSecurityGate && b.SecurityStatus == ""
				promotionRejectedSuccessfulBuild := b.Status == "SUCCEEDED" && hasRejectedPromotion(st.ProdPromotions, b.ID)
				if !b.RestoreQuarantined && b.Status != "FAILED" && b.Status != "CANCELLED" && !preGateSuccessfulBuild && !promotionRejectedSuccessfulBuild {
					out = *b
					bind(out)
					return nil
				}
				previous = b
			}
		}
		if previous != nil && in.RequestKey == "" {
			return invalid("new request_key required to retry failed/cancelled, restored, pre-gate, or promotion-rejected successful build")
		}
		now := time.Now().UTC()
		actor := attributedActor(ctx, "agent")
		out = domain.Build{Meta: domain.Meta{ID: id(), ProductID: in.ProductID, Actor: actor, CreatedAt: now, UpdatedAt: now}, AuthorityHash: a.buildHashes[p.ID], ConnectionID: p.ConnectionID, ConnectionAPIURL: a.config.Connection(p.ConnectionID).APIURL, ProfileID: p.ID, PoolID: p.PoolID, Repository: p.Repository, Workflow: p.Workflow, Branch: in.Branch, SourceSHA: head, RequestKey: in.RequestKey, Status: "QUEUED", QueuedAt: now}
		out.Trigger = autoTrigger(actor)
		bind(out)
		for i := range st.Builds {
			b := &st.Builds[i]
			if in.Branch == "" || b.ProductID != in.ProductID || b.ProfileID != p.ID || b.Branch != in.Branch || b.Status != "QUEUED" || b.SourceSHA == "" || b.SourceSHA == head {
				continue
			}
			b.Status, b.FailureCode, b.SupersededBy = "CANCELLED", "SUPERSEDED", out.ID
			b.UpdatedAt, b.FinishedAt = now, &now
			audit := *b
			audit.Actor = actor
			buildEvent(st, audit, "supersede_build")
			supersedeEventData(st, b.SupersededBy, b.SourceSHA, head)
			st.Events[len(st.Events)-1].Data.Data["reason"] = "branch_newer_queued"
		}
		st.Builds = append(st.Builds, out)
		buildEvent(st, out, "queue_build")
		return nil
	})
	return out, e
}

func hasRejectedPromotion(promotions []domain.ProdPromotion, buildID string) bool {
	for _, promotion := range promotions {
		for _, item := range promotion.Items {
			if item.BuildID == buildID && item.Result == "REJECTED" {
				return true
			}
		}
	}
	return false
}
func (s *Service) GetBuild(ctx context.Context, in domain.BuildLookup) (domain.Build, error) {
	if in.ProductID == "" || in.BuildID == "" {
		return domain.Build{}, invalid("product_id and build_id required")
	}
	if e := authorize(ctx, "read", in.ProductID); e != nil {
		return domain.Build{}, e
	}
	var out domain.Build
	err := s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		for _, b := range st.Builds {
			if b.ID == in.BuildID && b.ProductID == in.ProductID {
				out = copyBuild(b)
				out.WaitingForBuildID = waitingBuildID(st.Builds, b)
				return nil
			}
		}
		return missing("build", in.BuildID)
	})
	return out, err
}
func (s *Service) CancelBuild(ctx context.Context, in domain.BuildLookup) (domain.Build, error) {
	var out domain.Build
	if in.ProductID == "" || in.BuildID == "" {
		return out, invalid("product_id and build_id required")
	}
	e := s.store.Update(ctx, func(st *domain.State) error {
		if err := authorizeScopedMutation(ctx, st, "write", in.ProductID); err != nil {
			return err
		}
		for i := range st.Builds {
			b := &st.Builds[i]
			if b.ID != in.BuildID || b.ProductID != in.ProductID {
				continue
			}
			if !buildCanCancel(*b) {
				return invalid("only QUEUED builds may be cancelled")
			}
			now := time.Now().UTC()
			b.Status = "CANCELLED"
			b.StatusChangedAt = now
			b.UpdatedAt = now
			b.FinishedAt = &now
			out = *b
			eventBuild := out
			eventBuild.Actor = attributedActor(ctx, "agent")
			buildEvent(st, eventBuild, "cancel_build")
			return nil
		}
		return missing("build", in.BuildID)
	})
	return out, e
}

func buildCanCancel(b domain.Build) bool { return b.Status == "QUEUED" }
func buildCanClose(b domain.Build) bool {
	return b.Status == "DISPATCHED" || b.Status == "RUNNING" || b.Status == "RECONCILIATION_REQUIRED"
}

// CloseBuild abandons an active handle without changing any provider evidence.
func (s *Service) CloseBuild(ctx context.Context, in domain.CloseBuildRequest) (domain.Build, error) {
	var out domain.Build
	if in.ProductID == "" || in.BuildID == "" {
		return out, invalid("product_id and build_id required")
	}
	if e := s.authorizeProductMutation(ctx, "admin", in.ProductID); e != nil {
		return out, e
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if n := utf8.RuneCountInString(in.Reason); n < 8 || n > 500 {
		return out, invalid("reason must contain 8..500 characters")
	}
	if len(in.RequestKey) > 128 {
		return out, invalid("invalid request_key")
	}
	old, err := s.GetBuild(ctx, domain.BuildLookup{ProductID: in.ProductID, BuildID: in.BuildID})
	if err != nil {
		return out, err
	}
	err = s.store.Update(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		for i, b := range st.Builds {
			if b.ID != in.BuildID || b.ProductID != in.ProductID {
				continue
			}
			if in.RequestKey != "" {
				for _, event := range st.Events {
					if event.Action == "close_build" && event.ProductID == in.ProductID && event.EntityID == in.BuildID {
						command := event.Data
						if command.Data["request_key"] == in.RequestKey {
							if command.Data["reason"] != in.Reason {
								return invalid("REQUEST_KEY_CONFLICT")
							}
							out = copyBuild(b)
							return nil
						}
					}
				}
			}
			if b.Status != old.Status || !b.UpdatedAt.Equal(old.UpdatedAt) {
				return invalid("build changed")
			}
			if b.Status == "QUEUED" {
				return invalid("use cancel_build for QUEUED builds")
			}
			if !buildCanClose(b) {
				return invalid("only active builds may be closed")
			}
			now := time.Now().UTC()
			next := b
			next.Status, next.FailureCode, next.FailureMessage = "FAILED", "OPERATOR_CLOSED", in.Reason
			next.StatusChangedAt = now
			next.UpdatedAt, next.FinishedAt = now, &now
			st.Builds[i] = next
			audit := next
			audit.Actor = attributedActor(ctx, "agent")
			buildEvent(st, audit, "close_build")
			event := &st.Events[len(st.Events)-1]
			command := event.Data
			command.Data["reason"] = in.Reason
			command.Data["request_key"] = in.RequestKey
			command.Data["previous_status"] = b.Status
			command.Data["previous_failure_code"] = b.FailureCode
			command.Data["provider_run_id"] = b.ProviderRunID
			event.Data = command
			out = copyBuild(next)
			return nil
		}
		return missing("build", in.BuildID)
	})
	return out, err
}
func (s *Service) ListBuildProfiles(ctx context.Context, productID string) ([]buildconfig.Profile, error) {
	if productID == "" {
		return nil, invalid("product_id required")
	}
	if e := authorize(ctx, "read", productID); e != nil {
		return nil, e
	}
	if err := s.requireProductAccess(ctx, productID); err != nil {
		return nil, err
	}
	out := []buildconfig.Profile{}
	if s.builds != nil {
		for _, p := range s.builds.config.Profiles {
			if p.ProductID == productID {
				p.TagCandidates = slices.Clone(p.TagCandidates)
				p.Images = slices.Clone(p.Images)
				out = append(out, p)
			}
		}
	}
	return out, nil
}

type buildCursor struct{ Product, Profile, Status, After string }

func (s *Service) ListBuilds(ctx context.Context, in domain.ListBuildsRequest) (domain.BuildPage, error) {
	out := domain.BuildPage{Items: []domain.Build{}}
	if in.ProductID == "" || in.Limit < 0 || in.Limit > 100 || in.Status != "" && !buildStatus(in.Status) {
		return out, invalid("invalid build list scope or bounds")
	}
	if e := authorize(ctx, "read", in.ProductID); e != nil {
		return out, e
	}
	if in.Limit == 0 {
		in.Limit = 25
	}
	after := ""
	if in.Cursor != "" {
		raw, e := base64.RawURLEncoding.DecodeString(in.Cursor)
		var c buildCursor
		if len(in.Cursor) > 2048 || e != nil || json.Unmarshal(raw, &c) != nil || c.Product != in.ProductID || c.Profile != in.ProfileID || c.Status != in.Status {
			return out, invalid("invalid build cursor")
		}
		after = c.After
	}
	err := s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		builds := slices.Clone(st.Builds)
		sort.Slice(builds, func(i, j int) bool { return builds[i].ID < builds[j].ID })
		for _, b := range builds {
			if b.ProductID != in.ProductID || in.ProfileID != "" && b.ProfileID != in.ProfileID || in.Status != "" && b.Status != in.Status || b.ID <= after {
				continue
			}
			if len(out.Items) == in.Limit {
				raw, _ := json.Marshal(buildCursor{in.ProductID, in.ProfileID, in.Status, out.Items[len(out.Items)-1].ID})
				out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
				break
			}
			item := copyBuild(b)
			item.WaitingForBuildID = waitingBuildID(st.Builds, b)
			out.Items = append(out.Items, item)
		}
		return nil
	})
	return out, err
}
func buildFingerprint(p any) string {
	b, _ := json.Marshal(p)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

var errBuildPoolFull = invalid("build pool full")
var errBuildBranchActive = invalid("build branch already active")
var errBuildTerminal = invalid("build is terminal")

// advanceBuild uses CAS so cancellation/concurrent pollers cannot overwrite newer evidence.
func (s *Service) advanceBuild(ctx context.Context, old, next domain.Build, admit bool) (err error) {
	defer func() {
		if err != nil && !errors.Is(err, errBuildPoolFull) && !errors.Is(err, errBuildBranchActive) && !errors.Is(err, errBuildTerminal) {
			slog.Warn("build transition failed", "build_id", old.ID, "from_status", old.Status, "to_status", next.Status, "error", err.Error())
		}
	}()
	if reflect.DeepEqual(old, next) {
		return nil
	}
	next.WaitingForBuildID = ""
	return s.store.Update(ctx, func(st *domain.State) error {
		for i, b := range st.Builds {
			if b.ID != old.ID {
				continue
			}
			// Terminal evidence is immutable, even when a caller re-read it as its CAS base.
			if b.Status == "SUCCEEDED" || b.Status == "FAILED" || b.Status == "CANCELLED" {
				return errBuildTerminal
			}
			if b.Status != old.Status || !b.UpdatedAt.Equal(old.UpdatedAt) {
				return invalid("build changed")
			}
			if admit {
				if old.Branch != "" {
					for _, v := range st.Builds {
						if v.ID != old.ID && v.ProductID == old.ProductID && v.ProfileID == old.ProfileID && v.Branch == old.Branch && buildActive(v) {
							return errBuildBranchActive
						}
					}
				}
				n := 0
				for _, v := range st.Builds {
					if v.PoolID == old.PoolID && buildActive(v) {
						n++
					}
				}
				if n >= s.builds.config.Capacity(old.PoolID) {
					return errBuildPoolFull
				}
			}
			if next.Status == "SUCCEEDED" && s.builds.config.Signing != nil {
				next.SigningStatus = "PENDING"
				next.SigningStartedAt = time.Now().UTC()
			}
			next.UpdatedAt = time.Now().UTC()
			if b.Status != next.Status {
				next.StatusChangedAt = next.UpdatedAt
			} else if next.StatusChangedAt.IsZero() {
				next.StatusChangedAt = next.UpdatedAt
			}
			st.Builds[i] = next
			buildEvent(st, next, "observe_build")
			return nil
		}
		return missing("build", old.ID)
	})
}
func (s *Service) buildProviderUnavailable(ctx context.Context, b domain.Build, cause error) error {
	n := b
	n.ProviderUnavailable = true
	n.LastError = "Forgejo run listing unavailable"
	if errors.Is(cause, errBuildRunBound) {
		n.LastError = errBuildRunBound.Error()
	}
	return s.advanceBuild(ctx, b, n, false)
}
func matching(r forgejo.Run, b domain.Build) bool {
	sha, _ := r.DispatchInputs()
	return r.ID > 0 && r.Workflow == b.Workflow && r.EffectiveEvent() == "workflow_dispatch" && sha == b.SourceSHA
}
func usable(r forgejo.Run) bool {
	return r.Status == "waiting" || r.Status == "running" || r.Status == "success"
}

var errBuildRunBound = errors.New("build run listing page cap reached before time window ended")

// Forgejo lists runs newest first. Active gates deliberately have no time cutoff.
func (a *buildRuntime) runs(ctx context.Context, p buildconfig.Profile, filter forgejo.Filter, since time.Time) ([]forgejo.Run, error) {
	out := []forgejo.Run{}
	for page := 1; page <= 10; page++ {
		filter.Page, filter.Limit, filter.Event = page, 50, "workflow_dispatch"
		v, e := a.provider.ListRuns(ctx, a.config.Connection(p.ConnectionID), p.Repository, p.Workflow, filter)
		if e != nil {
			return nil, e
		}
		for _, run := range v.Runs {
			if !since.IsZero() && !run.Created.IsZero() && run.Created.Before(since) {
				return out, nil
			}
			out = append(out, run)
		}
		if len(v.Runs) < 50 || v.Total > 0 && len(out) >= v.Total {
			return out, nil
		}
	}
	return nil, errBuildRunBound
}

var errRevision = errors.New("artifact revision mismatch")

func dispatchRequestID(r forgejo.Run) string { _, requestID := r.DispatchInputs(); return requestID }
func (a *buildRuntime) artifact(ctx context.Context, p buildconfig.Profile, sha string) ([]domain.BuildImage, error) {
	origin, err := url.Parse(a.config.Registry(p.RegistryID).Origin)
	if err != nil || origin.Host == "" {
		return nil, errors.New("invalid registry origin")
	}
	for _, template := range p.TagCandidates {
		tag := buildconfig.ExpandTag(template, sha)
		images := []domain.BuildImage{}
		missing := false
		for _, image := range p.Images {
			v, e := a.registry.Resolve(ctx, a.config.Registry(p.RegistryID), image.Repository, tag)
			if errors.Is(e, buildregistry.ErrMissing) {
				missing = true
				continue
			}
			if e != nil {
				return nil, e
			}
			if v.Revision != sha {
				return nil, errRevision
			}
			images = append(images, domain.BuildImage{ID: image.ID, ImageRef: origin.Host + "/" + image.Repository + ":" + tag + "@" + v.Digest, Digest: v.Digest})
		}
		if !missing {
			return images, nil
		}
	}
	return nil, buildregistry.ErrMissing
}
func artifactBuild(b domain.Build, images []domain.BuildImage) domain.Build {
	now := time.Now().UTC()
	b.FinishedAt = &now
	b.Images = images
	b.LastError = ""
	b.ProviderUnavailable = false
	b.Status = "SUCCEEDED"
	b.FailureCode = ""
	b.FailureMessage = ""
	return b
}
func failedBuild(b domain.Build, code string) domain.Build {
	now := time.Now().UTC()
	b.Status = "FAILED"
	b.StatusChangedAt = now
	b.FailureCode = code
	b.FailureMessage = code
	b.FinishedAt = &now
	return b
}
func (s *Service) observeBuild(ctx context.Context, b domain.Build, p buildconfig.Profile, r forgejo.Run) error {
	next := b
	next.FailureCode = ""
	next.FailureMessage = ""
	if !matching(r, b) {
		next.Status = "RECONCILIATION_REQUIRED"
		next.FailureCode = "RUN_SOURCE_MISMATCH"
		return s.advanceBuild(ctx, b, next, false)
	}
	next.ProviderUnavailable = false
	next.LastError = ""
	next.ProviderRunID = r.ID
	next.RunURL = r.URL
	next.RunStatus = r.Status
	if !r.Started.IsZero() {
		next.StartedAt = &r.Started
	}
	switch r.Status {
	case "waiting":
		next.Status = "DISPATCHED"
	case "running":
		next.Status = "RUNNING"
	case "success":
		v, e := s.builds.artifact(ctx, p, b.SourceSHA)
		if errors.Is(e, buildregistry.ErrMissing) {
			next = failedBuild(next, "ARTIFACT_MISSING")
		} else if errors.Is(e, errRevision) {
			next = failedBuild(next, "ARTIFACT_REVISION_MISMATCH")
		} else if e != nil {
			return nil
		} else {
			next = artifactBuild(next, v)
		}

	case "cancelled":
		now := time.Now().UTC()
		next.Status = "CANCELLED"
		next.FinishedAt = &now
	case "failure", "skipped", "blocked":
		next = failedBuild(next, "RUN_FAILED")
	default:
		next.Status = "RECONCILIATION_REQUIRED"
		next.FailureCode = "RUN_STATUS_UNKNOWN"
	}
	return s.advanceBuild(ctx, b, next, false)
}

// Changed authority can observe an existing run, but can never accept its artifacts
// or dispatch again. Unlocatable runs release admission after timeout plus grace.
func (s *Service) reconcileChangedBuildAuthority(ctx context.Context, b domain.Build, p buildconfig.Profile, configured bool) error {
	a := s.builds
	next := b
	next.Status = "RECONCILIATION_REQUIRED"
	next.FailureCode = "BUILD_AUTHORITY_CHANGED"
	next.FailureMessage = "BUILD_AUTHORITY_CHANGED"
	located := false
	// A missing original connection identity cannot safely locate an old run.
	connection := a.config.Connection(p.ConnectionID)
	if configured && p.Repository == b.Repository && b.ConnectionID != "" && p.ConnectionID == b.ConnectionID && connection.ID != "" && b.ConnectionAPIURL != "" && connection.APIURL == b.ConnectionAPIURL && b.ProviderRunID > 0 {
		r, err := a.provider.GetRun(ctx, connection, b.Repository, b.ProviderRunID)
		located = true
		if err != nil {
			next.ProviderUnavailable = true
			next.LastError = "Forgejo run listing unavailable"
		} else {
			next.ProviderUnavailable = false
			next.LastError = ""
			next.RunStatus = r.Status
			switch r.Status {
			case "success", "failure", "cancelled", "skipped", "blocked":
				next = failedBuild(next, "BUILD_AUTHORITY_CHANGED")
				if !r.Stopped.IsZero() {
					next.FinishedAt = &r.Stopped
				}
			}
		}
	}
	since := b.QueuedAt
	if b.DispatchedAt != nil {
		since = *b.DispatchedAt
	}
	if next.Status != "FAILED" && !located && time.Since(since) > time.Duration(a.config.TimeoutSeconds)*time.Second+buildReconciliationGrace {
		next = failedBuild(next, "BUILD_AUTHORITY_CHANGED")
	}
	if b.Status != next.Status || b.FailureCode != next.FailureCode {
		slog.Warn("build authority changed", "build_id", b.ID, "from_status", b.Status, "to_status", next.Status, "run_status", next.RunStatus)
	}
	return s.advanceBuild(ctx, b, next, false)
}

// DispatchBuildsOnce performs bounded external I/O outside Store transactions. Intent
// is persisted before dispatch; a crash in that window can only reconcile, never retry.
func (s *Service) DispatchBuildsOnce(ctx context.Context) error {
	a := s.builds
	if a == nil {
		return nil
	}
	if !a.mu.TryLock() {
		return nil
	}
	defer a.mu.Unlock()
	s.pollAutoBuilds(ctx, time.Now().UTC())
	defer s.autoDeployBuilds(ctx)
	blockedPools := map[string]bool{}
	// Reconcile concurrent/restored duplicate branch queues atomically before dispatch.
	if e := s.coalesceQueuedBranches(ctx); e != nil {
		return e
	}
	st, e := s.buildSnapshot(ctx)
	if e != nil {
		return e
	}
	sort.SliceStable(st.Builds, func(i, j int) bool {
		return st.Builds[i].QueuedAt.Before(st.Builds[j].QueuedAt)
	})
	activeBranches := map[string]string{}
	for _, b := range st.Builds {
		if b.Branch != "" && buildActive(b) {
			activeBranches[branchBuildKey(b)] = b.ID
		}
	}
	for _, b := range st.Builds {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if b.RestoreQuarantined {
			continue
		}
		if b.Status == "QUEUED" || buildActive(b) {
			threshold := time.Duration(a.config.StaleTimeoutSeconds()) * time.Second
			changed := b.StatusChangedAt
			if changed.IsZero() {
				changed = b.UpdatedAt
			}
			if threshold > 0 && !changed.IsZero() && time.Since(changed) >= threshold {
				next := b
				code := "STALE_TIMEOUT"
				if b.Status == "QUEUED" {
					next.Status = "CANCELLED"
				} else {
					next.Status = "FAILED"
				}
				next.FailureCode = code
				now := time.Now().UTC()
				next.FinishedAt = &now
				if e = s.advanceBuild(ctx, b, next, false); e != nil {
					return e
				}
				if e = s.store.Update(ctx, func(state *domain.State) error {
					copy := next
					copy.Actor = "system/stale-watchdog"
					buildEvent(state, copy, "stale_close_build")
					ev := &state.Events[len(state.Events)-1]
					ev.Data.Data["previous_status"] = b.Status
					ev.Data.Data["age_seconds"] = int64(time.Since(changed).Seconds())
					ev.Data.Data["resolution"] = next.Status
					return nil
				}); e != nil {
					return e
				}
				continue
			}
		}
		p, ok := a.config.Profile(b.ProfileID)
		if !ok || p.ProductID != b.ProductID || p.Repository != b.Repository || p.Workflow != b.Workflow || p.PoolID != b.PoolID || !a.buildAuthorityMatches(b.ProfileID, b.AuthorityHash) {
			if b.Status == "QUEUED" {
				if e = s.advanceBuild(ctx, b, failedBuild(b, "BUILD_AUTHORITY_CHANGED"), false); e != nil {
					return e
				}
			} else if buildActive(b) {
				if e = s.reconcileChangedBuildAuthority(ctx, b, p, ok); e != nil {
					return e
				}
			}
			continue
		}
		if !buildconfig.SHA.MatchString(b.SourceSHA) {
			if b.Status == "QUEUED" {
				if e = s.advanceBuild(ctx, b, failedBuild(b, "INVALID_BUILD_SOURCE"), false); e != nil {
					return e
				}
			}
			continue
		}
		if buildActive(b) {
			if b.Status == "RECONCILIATION_REQUIRED" && b.DispatchedAt != nil && time.Since(*b.DispatchedAt) > time.Duration(a.config.TimeoutSeconds)*time.Second+buildReconciliationGrace {
				if e = s.expireReconciliation(ctx, b, p); e != nil {
					return e
				}
				continue
			}
			if b.DispatchedAt != nil && time.Since(*b.DispatchedAt) > time.Duration(a.config.TimeoutSeconds)*time.Second && b.Status != "RECONCILIATION_REQUIRED" {
				n := b
				n.Status = "RECONCILIATION_REQUIRED"
				n.FailureCode = "BUILD_TIMEOUT"
				if e = s.advanceBuild(ctx, b, n, false); e != nil {
					return e
				}
				continue
			}
			if b.ProviderRunID > 0 {
				r, e := a.provider.GetRun(ctx, a.config.Connection(p.ConnectionID), p.Repository, b.ProviderRunID)
				if e == nil {
					if b.FailureCode == "BUILD_TIMEOUT" && (r.Status == "waiting" || r.Status == "running") {
						continue
					}
					if e = s.observeBuild(ctx, b, p, r); e != nil {
						return e
					}
				}
				continue
			}
			runs, e := a.runs(ctx, p, forgejo.Filter{}, b.QueuedAt.Add(-2*time.Minute))
			if e != nil {
				if e = s.buildProviderUnavailable(ctx, b, e); e != nil {
					return e
				}
				continue
			}
			if b.LastError != "" {
				n := b
				n.LastError = ""
				n.ProviderUnavailable = false
				if e = s.advanceBuild(ctx, b, n, false); e != nil {
					return e
				}
				previousStatus := b.Status
				b, e = s.GetBuild(ctx, domain.BuildLookup{ProductID: b.ProductID, BuildID: b.ID})
				if e != nil {
					return e
				}
				if !buildActive(b) || b.Status != previousStatus {
					continue
				}
			}
			for _, r := range runs {
				if matching(r, b) && dispatchRequestID(r) == b.ID {
					if e = s.observeBuild(ctx, b, p, r); e != nil {
						return e
					}
					break
				}
			}
			continue
		}
		if b.Status != "QUEUED" {
			continue
		}
		heldByBranch := b.Branch != "" && activeBranches[branchBuildKey(b)] != ""

		// Held branch builds may still complete from the registry and never block
		// unrelated work in their shared pool.
		if !heldByBranch && blockedPools[b.PoolID] {
			continue
		}
		v, re := a.artifact(ctx, p, b.SourceSHA)
		if re == nil {
			n := artifactBuild(b, v)
			n.Reused = "registry"
			if e = s.advanceBuild(ctx, b, n, false); e != nil {
				return e
			}
			continue
		}
		if errors.Is(re, errRevision) {
			if e = s.advanceBuild(ctx, b, failedBuild(b, "ARTIFACT_REVISION_MISMATCH"), false); e != nil {
				return e
			}
			continue
		}
		if heldByBranch {
			continue
		}
		// A waiting head blocks younger queued work in this pool.
		blockedPools[b.PoolID] = true
		if !errors.Is(re, buildregistry.ErrMissing) {
			slog.Warn("build registry lookup failed; pool stays blocked", "build_id", b.ID, "profile_id", b.ProfileID, "error", re.Error())
			continue
		}
		runs, e := a.runs(ctx, p, forgejo.Filter{}, time.Now().UTC().Add(-time.Duration(a.config.RunLookbackSeconds)*time.Second))
		sourceRunCount := len(runs)
		if e == nil {
			for _, status := range []string{"waiting", "running"} {
				var active []forgejo.Run
				active, e = a.runs(ctx, p, forgejo.Filter{Status: status}, time.Time{})
				if e != nil {
					break
				}
				runs = append(runs, active...)
			}
		}
		if e != nil {
			if e = s.buildProviderUnavailable(ctx, b, e); e != nil {
				return e
			}
			continue
		}
		if b.LastError != "" {
			n := b
			n.LastError = ""
			n.ProviderUnavailable = false
			if e = s.advanceBuild(ctx, b, n, false); e != nil {
				return e
			}
			previousStatus := b.Status
			b, e = s.GetBuild(ctx, domain.BuildLookup{ProductID: b.ProductID, BuildID: b.ID})
			if e != nil {
				return e
			}
			if b.RestoreQuarantined || b.Status != previousStatus || b.Status != "QUEUED" {
				continue
			}
		}
		fresh, err := s.buildSnapshot(ctx)
		if err != nil {
			return err
		}
		var match *forgejo.Run
		busy := false
		for i := range runs {
			r := &runs[i]
			if i < sourceRunCount && matching(*r, b) && usable(*r) && (match == nil || r.ID > match.ID) {
				match = r
			}
			if r.Workflow == p.Workflow && r.EffectiveEvent() == "workflow_dispatch" && (r.Status == "waiting" || r.Status == "running") {
				owned := false
				for _, owner := range fresh.Builds {
					ownerProfile, configured := a.config.Profile(owner.ProfileID)
					if configured && a.buildAuthorityMatches(owner.ProfileID, owner.AuthorityHash) && ownerProfile.ConnectionID == p.ConnectionID && owner.Repository == b.Repository && owner.PoolID == b.PoolID && owner.Workflow == b.Workflow && owner.ProviderRunID == r.ID && buildActive(owner) {
						owned = true
						break
					}
				}
				if !owned {
					busy = true
				}
			}
		}

		if match != nil {
			n := b
			now := time.Now().UTC()
			n.DispatchedAt = &now
			n.Status = "DISPATCHED"
			n.Reused = "run"
			n.ProviderRunID = match.ID
			n.RunURL = match.URL
			n.RunStatus = match.Status
			if e = s.advanceBuild(ctx, b, n, true); e != nil {
				continue
			}
			if b.Branch != "" {
				activeBranches[branchBuildKey(b)] = b.ID
			}
			delete(blockedPools, b.PoolID)
			continue
		}
		if busy {
			continue
		}

		n := b
		now := time.Now().UTC()
		n.Status = "RECONCILIATION_REQUIRED"
		n.DispatchedAt = &now
		n.FailureCode = "DISPATCH_UNCERTAIN"
		if e = s.advanceBuild(ctx, b, n, true); e != nil {
			continue
		}
		if b.Branch != "" {
			activeBranches[branchBuildKey(b)] = b.ID
		}
		delete(blockedPools, b.PoolID)
		// Verify admission still holds before contacting the provider.
		current, e := s.GetBuild(ctx, domain.BuildLookup{ProductID: b.ProductID, BuildID: b.ID})
		if e != nil {
			return e
		}
		if !buildActive(current) || current.ID != n.ID || current.Status != n.Status || current.FailureCode != n.FailureCode ||
			current.DispatchedAt == nil || !current.DispatchedAt.Equal(*n.DispatchedAt) {
			continue
		}
		// advanceBuild assigns UpdatedAt when persisting the admitted intent.
		// Keep that intent as the CAS base even if an operator closes it during dispatch.
		n.UpdatedAt = current.UpdatedAt
		r, e := a.provider.Dispatch(ctx, a.config.Connection(p.ConnectionID), p.Repository, p.Workflow, p.DispatchRef, b.SourceSHA, b.ID)
		next := n
		if e != nil {
			var uncertain *forgejo.Uncertain
			if errors.As(e, &uncertain) {
				slog.Warn("build dispatch uncertain", "build_id", b.ID, "profile_id", b.ProfileID)
				continue
			}
			next = failedBuild(next, "DISPATCH_REJECTED")
		} else {
			next.Status = "DISPATCHED"
			next.ProviderRunID = r.ID
			next.RunURL = r.URL
			next.RunStatus = r.Status
			next.FailureCode = ""
		}
		if e = s.advanceBuild(ctx, n, next, false); e != nil {
			return e
		}
	}
	return nil
}

// RunBuilds is owned by the server context and does not spawn executors.
func (s *Service) RunBuilds(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		buildsOn, deliveryOn := true, true
		if err := s.view(ctx, func(st *domain.State) error {
			buildsOn, deliveryOn = s.Enabled(st, "builds", ""), s.Enabled(st, "delivery", "")
			return nil
		}); err != nil {
			buildsOn, deliveryOn = false, false
		}
		if deliveryOn {
			if err := s.DispatchDeploymentsOnce(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("deployment observation failed", "error", delivery.SafeRolloutReason(err.Error()))
			}
		}
		if buildsOn {
			if err := s.DispatchBuildsOnce(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("build queue observation failed")
			}
			if err := s.SignBuildsOnce(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("signing observation failed")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// The grace is additional time for delayed provider visibility after the deadline.
const buildReconciliationGrace = 10 * time.Minute

func (s *Service) expireReconciliation(ctx context.Context, b domain.Build, p buildconfig.Profile) error {
	a := s.builds
	keep := func() error {
		next := b
		next.ProviderUnavailable = false
		next.LastError = ""
		return s.advanceBuild(ctx, b, next, false)
	}
	// Preserve terminal evidence and self-heal known runs before considering expiry.
	if b.ProviderRunID > 0 {
		r, err := a.provider.GetRun(ctx, a.config.Connection(p.ConnectionID), p.Repository, b.ProviderRunID)
		if err != nil {
			return s.buildProviderUnavailable(ctx, b, err)
		}
		if matching(r, b) && (usable(r) || r.Status == "failure" || r.Status == "cancelled" || r.Status == "skipped" || r.Status == "blocked") {
			if b.FailureCode == "BUILD_TIMEOUT" && (r.Status == "waiting" || r.Status == "running") {
				return keep()
			}
			return s.observeBuild(ctx, b, p, r)
		}
	} else {
		// A lost dispatch response has no run ID. Reconcile the request across
		// terminal runs too, using the same time window as ordinary observation.
		runs, err := a.runs(ctx, p, forgejo.Filter{}, b.QueuedAt.Add(-2*time.Minute))
		if err != nil {
			return s.buildProviderUnavailable(ctx, b, err)
		}
		for _, r := range runs {
			if matching(r, b) && dispatchRequestID(r) == b.ID {
				return s.observeBuild(ctx, b, p, r)
			}
		}
	}
	for _, status := range []string{"waiting", "running"} {
		runs, err := a.runs(ctx, p, forgejo.Filter{Status: status}, time.Time{})
		if err != nil {
			return s.buildProviderUnavailable(ctx, b, err)
		}
		for _, r := range runs {
			sha, _ := r.DispatchInputs()
			if r.Workflow == b.Workflow && r.EffectiveEvent() == "workflow_dispatch" && (r.Status == "waiting" || r.Status == "running") && (sha == b.SourceSHA || b.ProviderRunID > 0 && r.ID == b.ProviderRunID) {
				return keep()
			}
		}
	}
	next := failedBuild(b, "RECONCILIATION_TIMEOUT")
	next.ProviderUnavailable = false
	next.LastError = ""
	return s.advanceBuild(ctx, b, next, false)
}

// Keep the build contribution bounded independently of other attention sources.
func buildReconciliationAttention(st domain.State, productID string, now time.Time) []map[string]any {
	builds := []domain.Build{}
	for _, b := range st.Builds {
		if b.ProductID == productID && b.Status == "RECONCILIATION_REQUIRED" {
			builds = append(builds, b)
		}
	}
	sort.Slice(builds, func(i, j int) bool { return builds[i].ID < builds[j].ID })
	if len(builds) > 100 {
		builds = builds[:100]
	}
	items := []map[string]any{}
	for _, b := range builds {
		since := b.StatusChangedAt
		if since.IsZero() {
			since = b.UpdatedAt
		}
		age := max(int64(0), int64(now.Sub(since)/time.Second))
		item := map[string]any{"id": b.ID, "reason": "BUILD_RECONCILIATION_REQUIRED", "profile_id": b.ProfileID, "failure_code": b.FailureCode, "age_seconds": age}
		items = append(items, item)
	}
	return items
}

func rolloutAuthority(profiles []buildconfig.Profile, config buildconfig.RolloutConfig) *buildconfig.RolloutConfig {
	for _, p := range profiles {
		for _, target := range p.Deployments {
			for _, f := range target.Files {
				if f.Rollout != nil {
					return &config
				}
			}
		}
	}
	return nil
}
