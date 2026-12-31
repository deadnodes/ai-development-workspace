package application

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"

	"releasecontrol/internal/buildconfig"
	"releasecontrol/internal/buildregistry"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/providers/forgejo"
	"releasecontrol/internal/providers/github"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type DeploymentSource interface {
	IsAncestor(context.Context, buildconfig.Connection, string, string, string) (bool, error)
	CommitStatus(context.Context, buildconfig.Connection, string, string) (forgejo.CommitStatus, error)
}
type DeploymentRegistry interface {
	HeadDigest(context.Context, buildconfig.Registry, string, string) error
}
type DeploymentGitOps interface {
	ProposeDeployment(context.Context, buildconfig.GitOps, github.DeployPlan) (github.DeployProposal, error)
	FindDeployment(context.Context, buildconfig.GitOps, string) (github.DeployPR, error)
	DeploymentBranchHead(context.Context, buildconfig.GitOps, string) (string, error)
	ReadDeployment(context.Context, buildconfig.GitOps, int) (github.DeployPR, error)
	VerifyDeployment(context.Context, buildconfig.GitOps, github.DeployPlan, github.DeployPR) error
	MergeDeployment(context.Context, buildconfig.GitOps, int, string) (string, error)
}
type deploymentReconcilerProvider interface {
	DeploymentAppliedOnMain(context.Context, buildconfig.GitOps, github.DeployPlan) (string, bool, error)
	CloseDeployment(context.Context, buildconfig.GitOps, int) error
	DeleteDeploymentBranch(context.Context, buildconfig.GitOps, string) error
}
type deployRuntime struct {
	runtime  DeploymentRuntime
	source   DeploymentSource
	registry DeploymentRegistry
	gitops   DeploymentGitOps
	mu       sync.Mutex
}

func (s *Service) ConfigureDeployments(source DeploymentSource, registry DeploymentRegistry, gitops DeploymentGitOps, runtime ...DeploymentRuntime) error {
	if s.builds == nil || source == nil || registry == nil || gitops == nil {
		return invalid("deployment adapters and build authority required")
	}
	s.deployments = &deployRuntime{source: source, registry: registry, gitops: gitops}
	if len(runtime) > 0 {
		s.deployments.runtime = runtime[0]
	}
	return nil
}
func deploymentTerminal(d domain.Deployment) bool {
	return d.Status == "SUCCEEDED" || d.Status == "FAILED"
}

func deploymentReconciliationAttention(st domain.State, productID string, now time.Time, threshold time.Duration) []map[string]any {
	var items []map[string]any
	for _, d := range st.Deployments {
		if d.ProductID != productID || d.Status != "RECONCILIATION_REQUIRED" {
			continue
		}
		changed := d.StatusChangedAt
		if changed.IsZero() {
			changed = d.UpdatedAt
		}
		item := map[string]any{"id": d.ID, "reason": "DEPLOYMENT_RECONCILIATION_REQUIRED", "profile_id": d.ProfileID, "failure_code": d.FailureCode, "age_seconds": max(int64(0), int64(now.Sub(changed).Seconds()))}
		if threshold > 0 {
			item["auto_closes_at"] = changed.Add(threshold)
		}
		items = append(items, item)
	}
	return items
}
func deploymentEvent(st *domain.State, d domain.Deployment, action string) {
	st.Events = append(st.Events, domain.Event{ID: id(), Action: action, Actor: d.Actor, At: d.UpdatedAt, EntityID: d.ID, ProductID: d.ProductID, Data: domain.Command{Action: action, ProductID: d.ProductID, ID: d.ID, Actor: d.Actor, Data: map[string]any{"ci_evidence": d.CIEvidence, "ci_pr_number": d.CIPRNumber, "ci_pr_head_sha": d.CIPRHeadSHA, "status": d.Status, "failure_code": d.FailureCode, "rollout_verified": d.RolloutVerified, "rollout_failure": d.RolloutFailure, "rollout_deadline": d.RolloutDeadline, "merged_at": d.MergedAt, "pr_url": d.PRURL, "merge_commit_sha": d.MergeCommitSHA}}})
}
func (s *Service) DeployBuild(ctx context.Context, in domain.DeployBuildRequest) (domain.Deployment, error) {
	var out domain.Deployment
	if err := s.requireWorkers("deploy_build"); err != nil {
		return out, err
	}
	if in.ProductID == "" || in.BuildID == "" || in.EnvironmentID != "dev" || len(in.RequestKey) > 128 {
		return out, invalid("deploy_build requires Product, build and dev environment; production rejected")
	}
	if e := s.authorizeProductMutation(ctx, "write", in.ProductID); e != nil {
		return out, e
	}
	if e := s.preflightPlugin(ctx, "delivery", in.ProductID); e != nil {
		return out, e
	}
	if s.builds == nil || s.deployments == nil {
		return out, invalid("deployments not configured")
	}
	// Preflight borrows state only; provider I/O happens after the view is released.
	preflight := true
	var current domain.Deployment
	var profile buildconfig.Profile
	var sourceSHA, rollbackCheck string
	var checkErr error
	var ancestor bool
	candidates := map[string]string{}
	superseded := map[string]string{}
	evaluate := func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		if !preflight {
			if err := s.requirePlugin(st, "delivery", in.ProductID); err != nil {
				return err
			}
		}
		for _, r := range st.DeploymentReceipts {
			if in.RequestKey != "" && r.ProductID == in.ProductID && r.RequestKey == in.RequestKey {
				if r.BuildID != in.BuildID || r.EnvironmentID != in.EnvironmentID {
					return invalid("REQUEST_KEY_CONFLICT")
				}
				for _, d := range st.Deployments {
					if d.ID == r.DeploymentID && d.ProductID == in.ProductID {
						out = d
						return nil
					}
				}
				return invalid("deployment receipt missing handle")
			}
		}
		if in.AllowRollback {
			n := utf8.RuneCountInString(strings.TrimSpace(in.Reason))
			if n < 8 || n > 500 {
				return invalid("allow_rollback requires reason (8–500 trimmed runes)")
			}
		} else if in.Reason != "" {
			return invalid("reason requires allow_rollback")
		}
		var b domain.Build
		var buildPosition int
		for index, v := range st.Builds {
			if v.ID == in.BuildID && v.ProductID == in.ProductID {
				b = v
				buildPosition = index
				break
			}
		}
		if b.ID == "" {
			return missing("build", in.BuildID)
		}
		p, ok := s.builds.config.Profile(b.ProfileID)
		if ok && p.RequireSecurityGate && b.SecurityStatus != "PASS" {
			status := b.SecurityStatus
			if status == "" {
				status = "PENDING"
			}
			return invalid("SECURITY_GATE_NOT_PASSED: build security_status=%s", status)
		}
		if automatic, _ := ctx.Value(autoDeployKey{}).(bool); automatic {
			if !ok || b.Branch != p.DefaultBranch {
				return invalid("automatic delivery requires default branch")
			}
			h := s.builds.autoHeadSnapshot(p.ID)
			if h == nil || h.seen != b.SourceSHA || h.observed.IsZero() || time.Since(h.observed) > 2*time.Minute || time.Now().Before(h.observed) {
				return invalid("automatic delivery requires fresh default branch head")
			}
			// Revalidate the newest successful handle both before and after external
			// ancestry I/O; a concurrently completed build takes precedence.
			for index, newer := range st.Builds {
				if newer.ProductID != b.ProductID || newer.ProfileID != b.ProfileID || newer.Branch != b.Branch || newer.SourceSHA != b.SourceSHA || newer.Status != "SUCCEEDED" || newer.RestoreQuarantined {
					continue
				}
				if order := compareBuildAge(newer, b); order > 0 || order == 0 && index > buildPosition {
					return invalid("AUTO_DEPLOY_SUPERSEDED: newer successful build exists")
				}
			}
		}
		gitopsAuthority, gitopsOK := s.builds.config.DevGitOps()
		if !ok || p.ProductID != in.ProductID || len(p.Deployments["dev"].Files) == 0 || !gitopsOK {
			return invalid("Dev target not configured")
		}
		if !buildconfig.SHA.MatchString(b.SourceSHA) || b.Status != "SUCCEEDED" || b.RestoreQuarantined || !s.builds.buildAuthorityMatches(p.ID, b.AuthorityHash) || len(b.Images) != len(p.Images) {
			return invalid("successful build with current authority required")
		}
		origin, _ := url.Parse(s.builds.config.Registry(p.RegistryID).Origin)
		identities := []string{}
		seen := map[string]bool{}
		for _, image := range b.Images {
			configured := ""
			for _, i := range p.Images {
				if i.ID == image.ID {
					configured = i.Repository
				}
			}
			prefix := origin.Host + "/" + configured + ":"
			ref, digest, ok := strings.Cut(image.ImageRef, "@")
			if configured == "" || seen[image.ID] || !ok || digest != image.Digest || !deployDigest(image.Digest) || !strings.HasPrefix(ref, prefix) || !validResolvedTag(strings.TrimPrefix(ref, prefix)) {
				return invalid("invalid build image provenance")
			}
			seen[image.ID] = true
			identities = append(identities, image.ID+"@"+image.Digest)
		}
		sort.Strings(identities)
		identity := buildFingerprint(identities)
		bind := func(d domain.Deployment) {
			if !preflight && in.RequestKey != "" {
				st.DeploymentReceipts = append(st.DeploymentReceipts, domain.DeploymentReceipt{Meta: domain.Meta{ID: id(), ProductID: in.ProductID, Actor: attributedActor(ctx, "agent"), CreatedAt: time.Now().UTC()}, RequestKey: in.RequestKey, BuildID: in.BuildID, EnvironmentID: in.EnvironmentID, DeploymentID: d.ID})
			}
		}
		for _, d := range st.Deployments {
			if d.ProductID == in.ProductID && d.EnvironmentID == "dev" && d.ProfileID == p.ID && d.Identity == identity && s.builds.deploymentAuthorityMatches(d.ProfileID, d.AuthorityHash) && !deploymentTerminal(d) {
				out = d
				bind(d)
				return nil
			}
		}
		candidate := domain.Deployment{EnvironmentID: in.EnvironmentID, ProfileID: p.ID, GitOpsRepository: gitopsAuthority.Repository}
		for _, f := range p.Deployments["dev"].Files {
			candidate.TargetFiles = append(candidate.TargetFiles, f.Path)
		}
		for _, d := range st.Deployments {
			if !deploymentTerminal(d) && d.EnvironmentID == in.EnvironmentID && (d.Identity != identity || !s.builds.deploymentAuthorityMatches(d.ProfileID, d.AuthorityHash)) && (d.ProfileID == p.ID || deploymentOverlap(s.builds.config, candidate, d)) {
				if d.ProductID == in.ProductID && d.ProfileID == p.ID && (d.Status == "PENDING_CHECKS" || d.Status == "VERIFYING_ROLLOUT") {
					if preflight {
						candidates[d.ID] = d.SourceSHA
						continue
					}
					if d.SourceSHA != "" && superseded[d.ID] == d.SourceSHA {
						continue
					}
				}
				if d.ProductID != in.ProductID {
					return invalid("DEPLOYMENT_IN_PROGRESS: another product's deployment holds overlapping target files")
				}
				return invalid("DEPLOYMENT_IN_PROGRESS: deployment %s build %s status %s", d.ID, d.BuildID, d.Status)
			}
		}
		latest := latestDevDeployment(st, in.ProductID, p.ID)
		if preflight {
			current, profile, sourceSHA = copyDeployment(latest), p, b.SourceSHA
			return nil
		}
		if latest.ID != current.ID || b.SourceSHA != sourceSHA || p.ID != profile.ID {
			return invalid("DEPLOYMENT_STATE_CHANGED: retry deploy_build")
		}
		if current.ID != "" && current.SourceSHA != b.SourceSHA {
			if checkErr != nil {
				if !in.AllowRollback {
					return invalid("ROLLBACK_CHECK_UNAVAILABLE: %v", checkErr)
				}
				rollbackCheck = "unavailable"
			} else if ancestor {
				if !in.AllowRollback {
					return invalid("ROLLBACK_REFUSED: build %.12s is an ancestor of deployed %.12s (deployment %s); pass allow_rollback=true with reason to override", b.SourceSHA, current.SourceSHA, current.ID)
				}
				rollbackCheck = "ancestor"
			}
		}
		now := time.Now().UTC()
		out = domain.Deployment{Meta: domain.Meta{ID: id(), ProductID: in.ProductID, Actor: attributedActor(ctx, "agent"), CreatedAt: now, UpdatedAt: now}, BuildID: b.ID, ProfileID: p.ID, EnvironmentID: "dev", RequestKey: in.RequestKey, AuthorityHash: s.builds.deploymentHashes[p.ID], Identity: identity, Status: "PENDING_CHECKS", Images: append([]domain.BuildImage(nil), b.Images...), SourceSHA: b.SourceSHA, RunURL: b.RunURL, Deadline: now.Add(time.Duration(s.builds.config.TimeoutSeconds) * time.Second)}
		out.Trigger = autoTrigger(out.Actor)
		out.GitOpsRepository = gitopsAuthority.Repository
		for _, f := range p.Deployments["dev"].Files {
			if !slices.Contains(out.TargetFiles, f.Path) {
				out.TargetFiles = append(out.TargetFiles, f.Path)
			}
		}
		sort.Strings(out.TargetFiles)
		if rollbackCheck != "" {
			out.RollbackFromSHA, out.RollbackFromDeploymentID, out.OverrideReason = current.SourceSHA, current.ID, strings.TrimSpace(in.Reason)
		}
		out.Branch = "rcp/deploy/" + out.ID
		for i := range st.Deployments {
			d := &st.Deployments[i]
			if d.ProductID != in.ProductID || d.ProfileID != p.ID || d.EnvironmentID != in.EnvironmentID || d.Status != "PENDING_CHECKS" && d.Status != "VERIFYING_ROLLOUT" || d.SourceSHA == "" || superseded[d.ID] != d.SourceSHA {
				continue
			}
			d.Status, d.FailureCode, d.SupersededBy = "FAILED", "SUPERSEDED", out.ID
			d.UpdatedAt, d.FinishedAt = now, &now
			audit := *d
			audit.Actor = out.Actor
			deploymentEvent(st, audit, "supersede_deployment")
			supersedeEventData(st, d.SupersededBy, d.SourceSHA, out.SourceSHA)
		}
		st.Deployments = append(st.Deployments, out)
		bind(out)
		deploymentEvent(st, out, "deploy_build")
		if rollbackCheck != "" {
			data := st.Events[len(st.Events)-1].Data.Data
			data["allow_rollback"], data["reason"] = true, out.OverrideReason
			data["rollback_from_sha"], data["rollback_from_deployment_id"], data["rollback_check"] = out.RollbackFromSHA, out.RollbackFromDeploymentID, rollbackCheck
		}
		return nil
	}
	if err := s.view(ctx, evaluate); err != nil {
		return domain.Deployment{}, err
	}
	if out.ID == "" && current.ID != "" && current.SourceSHA != sourceSHA {
		checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		ancestor, checkErr = s.deployments.source.IsAncestor(checkCtx, s.builds.config.Connection(profile.ConnectionID), profile.Repository, sourceSHA, current.SourceSHA)
		cancel()
	}
	if out.ID == "" {
		superseded = checkSuperseded(ctx, s.deployments.source, s.builds.config.Connection(profile.ConnectionID), profile.Repository, sourceSHA, candidates)
	}
	preflight = false
	out = domain.Deployment{}
	err := s.store.Update(ctx, evaluate)
	return out, err
}

func latestDevDeployment(st *domain.State, product, profile string) domain.Deployment {
	var latest domain.Deployment
	stamp := func(d domain.Deployment) time.Time {
		if d.FinishedAt != nil {
			return *d.FinishedAt
		}
		return d.UpdatedAt
	}
	for _, d := range st.Deployments {
		if d.ProductID == product && d.ProfileID == profile && d.EnvironmentID == "dev" && d.Status == "SUCCEEDED" && (latest.ID == "" || stamp(d).After(stamp(latest)) || stamp(d).Equal(stamp(latest)) && d.ID > latest.ID) {
			latest = d
		}
	}
	return latest
}
func deployDigest(s string) bool {
	if len(s) != 71 || !strings.HasPrefix(s, "sha256:") {
		return false
	}
	for _, c := range s[7:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func validResolvedTag(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.-", c)) {
			return false
		}
	}
	return s[0] != '.' && s[0] != '-'
}
func (s *Service) GetDeployment(ctx context.Context, in domain.DeploymentLookup) (domain.Deployment, error) {
	if in.ProductID == "" || in.DeploymentID == "" {
		return domain.Deployment{}, invalid("Product and deployment required")
	}
	if e := authorize(ctx, "read", in.ProductID); e != nil {
		return domain.Deployment{}, e
	}
	var out domain.Deployment
	err := s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		for _, d := range st.Deployments {
			if d.ProductID == in.ProductID && d.ID == in.DeploymentID {
				out = copyDeployment(d)
				return nil
			}
		}
		return missing("deployment", in.DeploymentID)
	})
	return out, err
}

type deploymentCursor struct{ Product, Environment, Profile, After string }

func (s *Service) ListDeployments(ctx context.Context, in domain.ListDeploymentsRequest) (domain.DeploymentPage, error) {
	out := domain.DeploymentPage{Items: []domain.Deployment{}}
	if in.ProductID == "" || in.Limit < 0 || in.Limit > 100 || in.EnvironmentID != "" && in.EnvironmentID != "dev" {
		return out, invalid("invalid deployment scope or bounds")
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
		var c deploymentCursor
		if len(in.Cursor) > 2048 || e != nil || json.Unmarshal(raw, &c) != nil || c.Product != in.ProductID || c.Environment != in.EnvironmentID || c.Profile != in.ProfileID {
			return out, invalid("invalid deployment cursor")
		}
		after = c.After
	}
	err := s.view(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, in.ProductID); err != nil {
			return err
		}
		deployments := append([]domain.Deployment(nil), st.Deployments...)
		sort.Slice(deployments, func(i, j int) bool { return deployments[i].ID < deployments[j].ID })
		for _, d := range deployments {
			if d.ProductID != in.ProductID || in.EnvironmentID != "" && d.EnvironmentID != in.EnvironmentID || in.ProfileID != "" && d.ProfileID != in.ProfileID || d.ID <= after {
				continue
			}
			if len(out.Items) == in.Limit {
				raw, _ := json.Marshal(deploymentCursor{in.ProductID, in.EnvironmentID, in.ProfileID, out.Items[len(out.Items)-1].ID})
				out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
				break
			}
			out.Items = append(out.Items, copyDeployment(d))
		}
		return nil
	})
	return out, err
}
func (s *Service) advanceDeployment(ctx context.Context, old domain.Deployment, next *domain.Deployment, claim bool) error {
	return s.store.Update(ctx, func(st *domain.State) error {
		if err := requireProductRead(ctx, st, old.ProductID); err != nil {
			return err
		}
		for i, current := range st.Deployments {
			if current.ID != old.ID {
				continue
			}
			if deploymentTerminal(current) {
				return invalid("only active deployments may be advanced")
			}
			if buildFingerprint(current) != buildFingerprint(old) {
				return invalid("deployment changed")
			}
			if claim {
				for _, other := range st.Deployments {
					if other.ID != old.ID && !deploymentTerminal(other) && other.Status != "PENDING_CHECKS" && deploymentOverlap(s.builds.config, old, other) {
						return invalid("deployment target busy")
					}
				}
			}
			now := time.Now().UTC()
			if current.Status != next.Status {
				next.StatusChangedAt = now
			}
			if next.StatusChangedAt.IsZero() {
				next.StatusChangedAt = now
			}
			next.UpdatedAt = now
			st.Deployments[i] = *next
			deploymentEvent(st, *next, "observe_deployment")
			return nil
		}
		return missing("deployment", old.ID)
	})
}
func deploymentOverlap(_ *buildconfig.Config, a, b domain.Deployment) bool {
	if a.EnvironmentID != b.EnvironmentID {
		return false
	}
	if a.GitOpsRepository != "" && b.GitOpsRepository != "" && a.GitOpsRepository != b.GitOpsRepository {
		return false
	}
	if len(a.TargetFiles) == 0 || len(b.TargetFiles) == 0 {
		return true
	}
	for _, path := range a.TargetFiles {
		if slices.Contains(b.TargetFiles, path) {
			return true
		}
	}
	return false
}
func ciVerdict(v forgejo.CommitStatus, required []string) (green, failed bool, contexts map[string]string) {
	contexts = map[string]string{}
	for _, s := range v.Statuses {
		if _, exists := contexts[s.Context]; !exists {
			contexts[s.Context] = ciContextState(s)
		}
	}
	if len(required) == 0 {
		// Forgejo's combined state reports cancelled Actions jobs as failures.
		// Recompute from latest contexts when cancellation is present.
		if slices.ContainsFunc(v.Statuses, func(s forgejo.StatusContext) bool { return contexts[s.Context] == "cancelled" }) {
			green = len(contexts) > 0
			for _, state := range contexts {
				green = green && state == "success"
				failed = failed || state == "failure" || state == "error"
			}
			return
		}
		return v.State == "success", v.State == "failure" || v.State == "error", contexts
	}
	green = true
	for _, key := range required {
		state := contexts[key]
		if state != "success" {
			green = false
		}
		if state == "failure" || state == "error" {
			failed = true
		}
	}
	return
}
func deploymentPlan(d domain.Deployment, p buildconfig.Profile) github.DeployPlan {
	plan := github.DeployPlan{ID: d.ID, Branch: d.Branch, ExpectedHead: d.HeadSHA, ProposalBaseSHA: d.ProposalBaseSHA}
	evidence, _ := json.Marshal(d.CIContexts)
	plan.Body = fmt.Sprintf("RCP Dev deployment %s\nBuild: %s\nSource SHA: %s\nRun: %s\nCI state: %s\nCI contexts: %s\nChecked: %v\nRegistry checked: %v\n", d.ID, d.BuildID, d.SourceSHA, d.RunURL, d.CIState, evidence, d.CheckedAt, d.RegistryCheckedAt)
	plan.Body += fmt.Sprintf("CI evidence: %s; PR: %d; head: %s\n", d.CIEvidence, d.CIPRNumber, d.CIPRHeadSHA)
	for _, i := range d.Images {
		plan.Body += fmt.Sprintf("Image %s: %s; digest %s\n", i.ID, i.ImageRef, i.Digest)
	}
	byPath := map[string][]github.DeployTag{}
	for _, f := range p.Deployments["dev"].Files {
		for _, i := range d.Images {
			if i.ID == f.ImageID {
				ref, _, _ := strings.Cut(i.ImageRef, "@")
				tag := ref[strings.LastIndex(ref, ":")+1:]
				value := strings.ReplaceAll(strings.ReplaceAll(f.TagFormat, "{tag}", tag), "{digest}", i.Digest)
				if f.Format == "container_image" {
					value = tag + "@" + i.Digest
				}
				byPath[f.Path] = append(byPath[f.Path], github.DeployTag{Repository: f.ImageRepository, Value: value, MinMatches: f.MinMatches, Format: f.Format})
			}
		}
	}
	paths := []string{}
	for path := range byPath {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		plan.Files = append(plan.Files, github.DeployFile{Path: path, Tags: byPath[path]})
	}
	return plan
}
func failedDeployment(d domain.Deployment, code string) domain.Deployment {
	d.Status = "FAILED"
	d.FailureCode = code
	now := time.Now().UTC()
	d.StatusChangedAt = now
	d.FinishedAt = &now
	return d
}
func succeededDeployment(d domain.Deployment) domain.Deployment {
	d.Status = "SUCCEEDED"
	d.FailureCode = ""
	d.UncertainAction = ""
	now := time.Now().UTC()
	d.StatusChangedAt = now
	d.FinishedAt = &now
	return d
}
func mergeConflict(e error) bool {
	var api *github.APIError
	return errors.As(e, &api) && (api.Status == 405 || api.Status == 409)
}
func (s *Service) DispatchDeploymentsOnce(ctx context.Context) error {
	a := s.deployments
	if a == nil || !a.mu.TryLock() {
		return nil
	}
	defer a.mu.Unlock()
	st, e := s.deploymentSnapshot(ctx)
	if e != nil {
		return e
	}
	sort.SliceStable(st.Deployments, func(i, j int) bool {
		if (st.Deployments[i].Status == "VERIFYING_ROLLOUT") != (st.Deployments[j].Status == "VERIFYING_ROLLOUT") {
			return st.Deployments[j].Status == "VERIFYING_ROLLOUT"
		}
		if st.Deployments[i].CreatedAt.Equal(st.Deployments[j].CreatedAt) {
			return st.Deployments[i].ID < st.Deployments[j].ID
		}
		return st.Deployments[i].CreatedAt.Before(st.Deployments[j].CreatedAt)
	})
	type verification struct {
		deployment domain.Deployment
		profile    buildconfig.Profile
		next       domain.Deployment
	}
	var verifications []verification
	for _, d := range st.Deployments {
		if deploymentTerminal(d) {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		changed := d.StatusChangedAt
		if changed.IsZero() {
			changed = d.UpdatedAt
		}
		threshold := time.Duration(s.builds.config.StaleTimeoutSeconds()) * time.Second
		if threshold > 0 && !changed.IsZero() && time.Since(changed) >= threshold {
			p, ok := s.builds.config.Profile(d.ProfileID)
			g, gok := s.builds.config.DevGitOps()
			if !ok || !gok || p.ProductID != d.ProductID || d.EnvironmentID != "dev" || !s.builds.deploymentAuthorityMatches(d.ProfileID, d.AuthorityHash) {
				continue
			}
			durationText := threshold.String()
			if threshold == 2*time.Hour {
				durationText = "2h"
			}
			reason := fmt.Sprintf("status %s unchanged for %s", d.Status, durationText)
			next, resolution, err := s.resolveDeployment(ctx, d, p, g, reason, "STALE_TIMEOUT")
			if err != nil {
				// Provider errors are transient; leave the current handle untouched.
				slog.Warn("stale deployment resolution failed", "deployment_id", d.ID, "error", delivery.SafeRolloutReason(err.Error()))
				continue
			}
			next.Actor = "system/stale-watchdog"
			if err = s.advanceDeployment(ctx, d, &next, false); err != nil {
				return err
			}
			if err = s.store.Update(ctx, func(state *domain.State) error {
				deploymentEvent(state, next, "stale_close_deployment")
				ev := &state.Events[len(state.Events)-1]
				ev.Data.Data["previous_status"] = d.Status
				ev.Data.Data["age_seconds"] = int64(time.Since(changed).Seconds())
				ev.Data.Data["resolution"] = resolution
				return nil
			}); err != nil {
				return err
			}
			continue
		}
		p, ok := s.builds.config.Profile(d.ProfileID)
		g, gok := s.builds.config.DevGitOps()
		if !ok || !gok || !s.builds.deploymentAuthorityMatches(d.ProfileID, d.AuthorityHash) || p.ProductID != d.ProductID || d.EnvironmentID != "dev" {
			if d.FailureCode != "DEPLOYMENT_AUTHORITY_CHANGED" {
				next := d
				if d.Status == "PENDING_CHECKS" {
					next = failedDeployment(d, "DEPLOYMENT_AUTHORITY_CHANGED")
				} else {
					next.Status = "RECONCILIATION_REQUIRED"
					next.FailureCode = "DEPLOYMENT_AUTHORITY_CHANGED"
				}
				if e = s.advanceDeployment(ctx, d, &next, false); e != nil {
					slog.Warn("deployment observation failed", "deployment_id", d.ID, "error", delivery.SafeRolloutReason(e.Error()))
					return e
				}
			}
			continue
		}
		if d.Status == "VERIFYING_ROLLOUT" {
			verifications = append(verifications, verification{deployment: d, profile: p})
			continue
		}
		if e = s.processDeployment(ctx, d, p, g); e != nil {
			slog.Warn("deployment observation failed", "deployment_id", d.ID, "error", delivery.SafeRolloutReason(e.Error()))
			return e
		}
	}
	// All observations share one pass budget, including time waiting for a worker.
	checkCtx, cancel := context.WithTimeout(ctx, rolloutTickTimeout)
	defer cancel()
	var wg sync.WaitGroup
	jobs := make(chan int)
	for range min(4, len(verifications)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				v := &verifications[i]
				v.next = s.observeDeploymentRollout(checkCtx, v.deployment, v.profile)
			}
		}()
	}
	for i := range verifications {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	// Use the caller context for persistence: an expired observation budget must
	// neither discard results nor prevent the following build dispatch.
	var verificationErrors []error
	for _, v := range verifications {
		if e := s.advanceDeployment(ctx, v.deployment, &v.next, false); e != nil {
			slog.Warn("deployment observation failed", "deployment_id", v.deployment.ID, "error", delivery.SafeRolloutReason(e.Error()))
			verificationErrors = append(verificationErrors, e)
		}
	}
	if err := s.watchMainCI(ctx); err != nil {
		verificationErrors = append(verificationErrors, err)
	}
	if err := s.watchBuildCI(ctx); err != nil {
		verificationErrors = append(verificationErrors, err)
	}
	return errors.Join(verificationErrors...)
}
func (s *Service) processDeployment(ctx context.Context, d domain.Deployment, p buildconfig.Profile, g buildconfig.GitOps) error {
	a := s.deployments
	if d.Status == "VERIFYING_ROLLOUT" {
		return s.verifyDeploymentRollout(ctx, d, p)
	}
	save := func(next domain.Deployment, claim bool) error {
		e := s.advanceDeployment(ctx, d, &next, claim)
		if e == nil {
			d = next
		}
		return e
	}
	if d.Status == "PENDING_CHECKS" {
		observe := p.CIGate == nil || p.CIGate.DevMode == "" || p.CIGate.DevMode == "observe"
		v, e := a.source.CommitStatus(ctx, s.builds.config.Connection(p.ConnectionID), p.Repository, d.SourceSHA)
		if e != nil && !observe {
			next := d
			next.FailureCode = "CI_UNAVAILABLE"
			if time.Now().After(d.Deadline) && !errors.Is(e, forgejo.ErrStatusPageLimit) {
				next = failedDeployment(next, "CI_NOT_GREEN")
			}
			return save(next, false)
		}
		green, failed, contexts := false, false, map[string]string{}
		if e == nil {
			green, failed, contexts = ciVerdict(trustedCIStatus(v, p), p.RequiredStatusContexts)
		}
		next := d
		now := time.Now().UTC()
		next.CheckedAt = &now
		next.CIEvidence, next.CIPRNumber, next.CIPRHeadSHA = "", 0, ""
		next.MainCIState, next.MainCICheckedAt = "", nil
		if e == nil {
			next.CIState = v.State
		} else {
			next.CIState = "unavailable"
		}
		next.CIContexts = contexts
		next.FailureCode = ""
		if green {
			next.CIEvidence = "main"
		} else if observe {
			next.CIEvidence = "observe"
		} else if !failed {
			if err := s.acceptPRTree(ctx, &next, p); err == nil && next.CIEvidence == "pr_tree" {
				green = true
			}
		}
		if !observe && (failed || !green && now.After(d.Deadline)) {
			return save(failedDeployment(next, "CI_NOT_GREEN"), false)
		}
		if !observe && !green {
			return save(next, false)
		}
		for _, i := range d.Images {
			repo := ""
			for _, image := range p.Images {
				if image.ID == i.ID {
					repo = image.Repository
				}
			}
			if e = a.registry.HeadDigest(ctx, s.builds.config.Registry(p.RegistryID), repo, i.Digest); e != nil {
				if errors.Is(e, buildregistry.ErrMissing) {
					return save(failedDeployment(next, "ARTIFACT_MISSING"), false)
				}
				next.FailureCode = "REGISTRY_UNAVAILABLE"
				if time.Now().After(d.Deadline) {
					next = failedDeployment(next, "ARTIFACT_UNAVAILABLE")
				}
				return save(next, false)
			}
		}
		registryNow := time.Now().UTC()
		next.RegistryCheckedAt = &registryNow
		next.Status = "PROPOSING"
		if e = save(next, true); e != nil {
			return nil
		}
	}
	if d.Status == "PROPOSING" {
		if p.RequireSecurityGate {
			passed := false
			_ = s.view(ctx, func(st *domain.State) error {
				for _, build := range st.Builds {
					if build.ID == d.BuildID && build.ProductID == d.ProductID {
						passed = build.SecurityStatus == "PASS"
						break
					}
				}
				return nil
			})
			if !passed {
				return save(failedDeployment(d, "SECURITY_GATE_NOT_PASSED"), false)
			}
		}
		verified := s.deploymentSignatures(ctx, d, p)
		next := d
		next.SignatureVerified = verified
		if s.builds.config.Signing != nil && s.builds.config.Signing.RequireSignatureForDeploy && !verified {
			return save(failedDeployment(next, "SIGNATURE_MISSING"), false)
		}
		// Persist uncertainty before every mutating compound request.
		next.Status = "RECONCILIATION_REQUIRED"
		next.UncertainAction = "propose"
		next.FailureCode = "PR_UNCERTAIN"
		if e := save(next, false); e != nil {
			return e
		}
		proposal, e := a.gitops.ProposeDeployment(ctx, g, deploymentPlan(d, p))
		if e != nil {
			if errors.Is(e, github.ErrTargetMissing) {
				return save(failedDeployment(d, "GITOPS_TARGET_MISSING"), false)
			}
			return nil
		}
		next = d
		next.BaseSHA = proposal.BaseSHA
		next.ProposalBaseSHA = proposal.BaseSHA
		if proposal.AlreadyApplied {
			next.AlreadyApplied = true
			return save(s.mergedDeployment(next, p), false)
		}
		next.PRNumber = proposal.PR.Number
		next.PRURL = proposal.PR.URL
		next.HeadSHA = proposal.HeadSHA
		next.Status = "MERGING"
		next.UncertainAction = ""
		next.FailureCode = ""
		if e = save(next, false); e != nil {
			return e
		}
	}
	if d.Status == "RECONCILIATION_REQUIRED" {
		if d.UncertainAction == "restored" {
			return nil
		}
		pr, e := a.gitops.FindDeployment(ctx, g, d.Branch)
		if e != nil {
			if errors.Is(e, github.ErrNotFound) && d.UncertainAction == "propose" {
				_, headErr := a.gitops.DeploymentBranchHead(ctx, g, d.Branch)
				if headErr != nil && !errors.Is(headErr, github.ErrNotFound) {
					return nil
				}
				if errors.Is(headErr, github.ErrNotFound) {
					if time.Now().Before(d.Deadline) && d.RetryCount < 2 {
						next := d
						next.Status, next.UncertainAction, next.FailureCode = "PROPOSING", "", ""
						next.RetryCount++
						return save(next, false)
					}
					return save(failedDeployment(d, "PR_NOT_CREATED"), false)
				}
				if !time.Now().Before(d.Deadline) {
					return save(failedDeployment(d, "PR_NOT_CREATED"), false)
				}
				return nil
			}
			return nil
		}
		if pr.Head.Ref != d.Branch || pr.Base.Ref != "main" || pr.Head.Repo.FullName != g.Repository || pr.Base.Repo.FullName != g.Repository {
			if d.UncertainAction == "propose" && !time.Now().Before(d.Deadline) {
				return save(failedDeployment(d, "GITOPS_SCOPE_CHANGED"), false)
			}
			return nil
		}
		if d.HeadSHA == "" {
			if !time.Now().Before(d.Deadline) {
				return save(failedDeployment(d, "PR_UNCERTAIN_EXPIRED"), false)
			}
			return nil
		}
		if pr.Head.SHA != d.HeadSHA {
			return save(failedDeployment(d, "GITOPS_SCOPE_CHANGED"), false)
		}
		next := d
		next.PRNumber = pr.Number
		next.PRURL = pr.URL
		if pr.Merged {
			if !buildconfig.SHA.MatchString(pr.MergeSHA) {
				if !time.Now().Before(d.Deadline) {
					return save(failedDeployment(d, "PR_NOT_CREATED"), false)
				}
				return nil
			}
			next.HeadSHA = pr.Head.SHA
			if d.UncertainAction != "merge" {
				if e := a.gitops.VerifyDeployment(ctx, g, deploymentPlan(next, p), pr); e != nil {
					return nil
				}
			}
			next.MergeCommitSHA = pr.MergeSHA
			return save(s.mergedDeployment(next, p), false)
		}
		if pr.State != "open" {
			if d.UncertainAction == "merge" {
				return save(failedDeployment(next, "MERGE_CONFLICT"), false)
			}
			return save(failedDeployment(next, "MERGE_CONFLICT"), false)
		}
		if d.UncertainAction == "merge" {
			if time.Since(d.UpdatedAt) < 2*time.Minute {
				return nil
			}
			if d.RetryCount >= 3 {
				if !time.Now().Before(d.Deadline) {
					return save(failedDeployment(next, "MERGE_UNCERTAIN_EXPIRED"), false)
				}
				return nil
			}
			if e := a.gitops.VerifyDeployment(ctx, g, deploymentPlan(next, p), pr); e != nil {
				return nil
			}
			next.RetryCount++
			if e = save(next, false); e != nil {
				return e
			}
			sha, err := a.gitops.MergeDeployment(ctx, g, d.PRNumber, d.HeadSHA)
			if err == nil {
				next = d
				next.MergeCommitSHA = sha
				return save(s.mergedDeployment(next, p), false)
			}
			if mergeConflict(err) {
				return save(failedDeployment(d, "MERGE_CONFLICT"), false)
			}
			return nil
		}
		next.HeadSHA = pr.Head.SHA
		next.Status = "MERGING"
		next.UncertainAction = ""
		next.FailureCode = ""
		if e = save(next, false); e != nil {
			return e
		}
	}
	if d.Status != "MERGING" {
		return nil
	}
	pr, e := a.gitops.ReadDeployment(ctx, g, d.PRNumber)
	if e != nil {
		return nil
	}
	if pr.Merged {
		if pr.Head.SHA != d.HeadSHA || !buildconfig.SHA.MatchString(pr.MergeSHA) {
			return nil
		}
		next := d
		next.MergeCommitSHA = pr.MergeSHA
		return save(s.mergedDeployment(next, p), false)
	}
	e = a.gitops.VerifyDeployment(ctx, g, deploymentPlan(d, p), pr)
	if e == nil {
		next := d
		next.Status = "RECONCILIATION_REQUIRED"
		next.UncertainAction = "merge"
		next.FailureCode = "MERGE_UNCERTAIN"
		if e = save(next, false); e != nil {
			return e
		}
		sha, err := a.gitops.MergeDeployment(ctx, g, d.PRNumber, d.HeadSHA)
		if err == nil {
			next = d
			next.MergeCommitSHA = sha
			return save(s.mergedDeployment(next, p), false)
		}
		if !mergeConflict(err) {
			return nil
		}
		e = err
	}
	if mergeConflict(e) {
		if d.RetryCount >= 1 {
			return save(failedDeployment(d, "MERGE_CONFLICT"), false)
		}
		next := d
		next.RetryCount++
		next.Status = "PROPOSING"
		next.UncertainAction = ""
		next.FailureCode = ""
		return save(next, false)
	}
	if errors.Is(e, github.ErrConflict) {
		return save(failedDeployment(d, "GITOPS_SCOPE_CHANGED"), false)
	}
	return nil
}
