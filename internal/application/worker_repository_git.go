package application

import (
	"context"
	"fmt"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"sort"
	"strings"
	"time"
)

// repositoryScanSaveReserve is kept from the operation timeout to save the scan.
const repositoryScanSaveReserve = 5 * time.Second

// branchCompareTimeout keeps one hanging comparison from using the whole scan.
const branchCompareTimeout = 8 * time.Second

// observeRepositoryGit inventories every non-default branch of one attached
// code repository. A branch is associated with an Integration only when the
// branch binding is explicit; otherwise its commits remain unlinked evidence
// for an agent to review and attach later.
func (s *Service) observeRepositoryGit(ctx context.Context, op domain.ExternalOperation, token string) error {
	st, err := s.State(ctx)
	if err != nil {
		return err
	}
	binding := repositoryBinding(&st, op.RepositoryID)
	if binding == nil || binding.ProductID != op.ProductID || !repositoryGitInventoryRole(binding.Role) {
		return s.finish(ctx, op, token, "BLOCKED", "attached code repository missing", nil)
	}
	conn, err := scopedConnection(&st, binding.ConnectionID, op.ProductID)
	if err != nil {
		return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
	}
	provider := s.providerFor(conn.Config)
	branches, err := provider.Branches(ctx, conn.Config, repositoryLocator(&st, *binding))
	if err != nil {
		return s.finish(ctx, op, token, "FAILED", "repository branch discovery failed: "+err.Error(), nil)
	}
	baseName := configuredBase(*binding)
	var base delivery.BranchInfo
	for _, branch := range branches {
		if branch.Name == baseName {
			base = branch
			break
		}
	}
	if base.Name == "" || base.SHA == "" {
		return s.finish(ctx, op, token, "BLOCKED", "configured base branch is missing", nil)
	}
	linked := map[string]string{}
	for _, in := range st.Integrations {
		if in.ProductID != op.ProductID {
			continue
		}
		for _, branch := range in.Branches {
			if branch.RepositoryID == op.RepositoryID {
				linked[branch.Name] = in.ID
			}
		}
	}
	// A branch already compared at this head and base needs no provider call.
	// The rest go new and moved heads first, then the longest unread, so a
	// repository that needs several passes still reaches every branch.
	compared := map[string]bool{}
	knownHead := map[string]bool{}
	lastRead := map[string]time.Time{}
	for _, old := range st.GitObservations {
		if old.ProductID != op.ProductID || old.RepositoryID != op.RepositoryID {
			continue
		}
		knownHead[old.Branch+"\x00"+old.HeadCommit] = true
		if old.MainCommit == base.SHA {
			compared[old.Branch+"\x00"+old.HeadCommit] = true
		}
		if old.ObservedAt.After(lastRead[old.Branch]) {
			lastRead[old.Branch] = old.ObservedAt
		}
	}
	pending := make([]delivery.BranchInfo, 0, len(branches))
	unchanged := 0
	for _, branch := range branches {
		if branch.Name == baseName || branch.SHA == "" {
			continue
		}
		if compared[branch.Name+"\x00"+branch.SHA] {
			unchanged++
			continue
		}
		pending = append(pending, branch)
	}
	sort.SliceStable(pending, func(i, j int) bool {
		iKnown, jKnown := knownHead[pending[i].Name+"\x00"+pending[i].SHA], knownHead[pending[j].Name+"\x00"+pending[j].SHA]
		if iKnown != jKnown {
			return !iKnown
		}
		return lastRead[pending[i].Name].Before(lastRead[pending[j].Name])
	})
	now := time.Now().UTC()
	observations := make([]domain.GitObservation, 0, len(pending))
	type branchFailure struct {
		name string
		err  error
	}
	failures := []branchFailure{}
	// Stop early enough to save what was read; the next pass takes the rest.
	compareCtx, cancel := ctx, context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		compareCtx, cancel = context.WithDeadline(ctx, deadline.Add(-repositoryScanSaveReserve))
	}
	defer cancel()
	remaining := 0
	for i, branch := range pending {
		if compareCtx.Err() != nil {
			remaining = len(pending) - i
			break
		}
		branchCtx, cancelBranch := context.WithTimeout(compareCtx, branchCompareTimeout)
		comparison, compareErr := provider.Compare(branchCtx, conn.Config, repositoryLocator(&st, *binding), base.SHA, branch.SHA)
		cancelBranch()
		if compareErr != nil {
			if compareCtx.Err() != nil {
				remaining = len(pending) - i
				break
			}
			failures = append(failures, branchFailure{branch.Name, compareErr})
			continue
		}
		integrationID := linked[branch.Name]
		featureID := ""
		if integrationID != "" {
			if in := integration(&st, integrationID); in != nil {
				featureID = in.FeatureID
			}
		}
		meta := domain.Meta{ID: id(), ProductID: op.ProductID, FeatureID: featureID, Actor: "worker/git-inventory", CreatedAt: now, UpdatedAt: now}
		observations = append(observations, domain.GitObservation{Meta: meta, IntegrationID: integrationID, RepositoryID: op.RepositoryID, Branch: branch.Name, HeadCommit: branch.SHA, MainCommit: base.SHA, Ahead: comparison.Ahead, Behind: comparison.Behind, Status: comparison.Status, Commits: comparison.Commits, ObservedAt: now})
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if remaining > 0 && len(observations) == 0 && len(failures) == 0 {
		return s.finish(ctx, op, token, "FAILED", "repository scan timed out before the first branch comparison", map[string]string{"remaining_branches": fmt.Sprintf("%d", remaining)})
	}
	if len(failures) > 0 && len(observations) == 0 && unchanged == 0 {
		return s.finish(ctx, op, token, "FAILED", fmt.Sprintf("compare %s failed: %v", failures[0].name, failures[0].err), map[string]string{"failed_branches": fmt.Sprintf("%d", len(failures))})
	}
	if err := s.updateWorkerScoped(ctx, domain.StateMutationScope{AppendCollections: []string{"git_observations"}}, func(current *domain.State) error {
		lease := operationByID(current, op.ID)
		if lease == nil || lease.LeaseOwner != token {
			return invalid("operation lease lost")
		}
		for _, observation := range observations {
			duplicate := false
			for _, old := range current.GitObservations {
				if old.ProductID == observation.ProductID && old.RepositoryID == observation.RepositoryID && old.Branch == observation.Branch && old.HeadCommit == observation.HeadCommit && old.MainCommit == observation.MainCommit {
					duplicate = true
					break
				}
			}
			if !duplicate {
				current.GitObservations = append(current.GitObservations, observation)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	unlinked := 0
	for _, observation := range observations {
		if observation.IntegrationID == "" {
			for _, commit := range observation.Commits {
				if strings.TrimSpace(commit.SHA) != "" {
					unlinked++
				}
			}
		}
	}
	detail := fmt.Sprintf("Scanned %d branches; recorded %d unlinked commits", len(observations)+unchanged, unlinked)
	if remaining > 0 {
		detail += fmt.Sprintf("; %d branches left for the next pass", remaining)
	}
	if len(failures) > 0 {
		detail += fmt.Sprintf("; %d branches failed", len(failures))
	}
	for i, failure := range failures {
		if i == 5 {
			break
		}
		message := []rune(failure.err.Error())
		if len(message) > 120 {
			message = message[:120]
		}
		detail += fmt.Sprintf("; %s: %s", failure.name, string(message))
	}
	return s.finish(ctx, op, token, "SUCCEEDED", detail, map[string]string{
		"branches":           fmt.Sprintf("%d", len(observations)+unchanged),
		"unlinked_commits":   fmt.Sprintf("%d", unlinked),
		"unchanged_branches": fmt.Sprintf("%d", unchanged),
		"remaining_branches": fmt.Sprintf("%d", remaining),
		"failed_branches":    fmt.Sprintf("%d", len(failures)),
	})
}
