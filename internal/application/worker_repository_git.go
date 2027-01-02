package application

import (
	"context"
	"errors"
	"fmt"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"sort"
	"strings"
	"sync"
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
	scan, blocked, err := s.repositoryScanView(ctx, op)
	if err != nil {
		return err
	}
	if blocked != nil {
		return s.finish(ctx, op, token, "BLOCKED", blocked.Error(), nil)
	}
	provider, err := s.gitHost(scan.connection)
	if err != nil {
		return s.finish(ctx, op, token, "BLOCKED", err.Error(), nil)
	}
	branches, err := provider.Branches(ctx, scan.connection, scan.locator)
	if err != nil {
		return s.finish(ctx, op, token, "FAILED", "repository branch discovery failed: "+err.Error(), nil)
	}
	baseName, latest := scan.base, scan.latest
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
	// A branch whose latest observation has this head and base needs no provider
	// call. The rest go in the order: not failed recently, new or moved heads,
	// longest unread, so several passes reach every branch.
	repositoryKey := op.ProductID + "/" + op.RepositoryID
	failedAt := s.branchFailures.get(repositoryKey)
	pending := make([]delivery.BranchInfo, 0, len(branches))
	unchanged := 0
	for _, branch := range branches {
		if branch.Name == baseName || branch.SHA == "" {
			continue
		}
		if old, ok := latest[branch.Name]; ok && old.HeadCommit == branch.SHA && old.MainCommit == base.SHA {
			unchanged++
			continue
		}
		pending = append(pending, branch)
	}
	sort.SliceStable(pending, func(i, j int) bool {
		a, b := pending[i], pending[j]
		if aFailed, bFailed := failedAt[a], failedAt[b]; !aFailed.Equal(bFailed) {
			return aFailed.Before(bFailed)
		}
		if aMoved, bMoved := latest[a.Name].HeadCommit != a.SHA, latest[b.Name].HeadCommit != b.SHA; aMoved != bMoved {
			return aMoved
		}
		return latest[a.Name].ObservedAt.Before(latest[b.Name].ObservedAt)
	})
	stillFailing := map[delivery.BranchInfo]time.Time{}
	for _, branch := range pending {
		if at, ok := failedAt[branch]; ok {
			stillFailing[branch] = at
		}
	}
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
		comparison, compareErr := provider.Compare(branchCtx, scan.connection, scan.locator, base.SHA, branch.SHA)
		cancelBranch()
		if compareErr != nil {
			if compareCtx.Err() != nil {
				// It may be the one that hangs: let the others go first next time.
				stillFailing[branch] = time.Now()
				remaining = len(pending) - i
				break
			}
			failures = append(failures, branchFailure{branch.Name, compareErr})
			stillFailing[branch] = time.Now()
			continue
		}
		delete(stillFailing, branch)
		link := scan.linked[branch.Name]
		meta := domain.Meta{ID: id(), ProductID: op.ProductID, FeatureID: link.featureID, Actor: "worker/git-inventory", CreatedAt: now, UpdatedAt: now}
		observations = append(observations, domain.GitObservation{Meta: meta, IntegrationID: link.integrationID, RepositoryID: op.RepositoryID, Branch: branch.Name, HeadCommit: branch.SHA, MainCommit: base.SHA, Ahead: comparison.Ahead, Behind: comparison.Behind, BehindTruncated: comparison.BehindTruncated, Status: comparison.Status, Commits: comparison.Commits, ObservedAt: now})
	}
	s.branchFailures.set(repositoryKey, stillFailing)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if remaining > 0 && len(observations) == 0 && len(failures) == 0 {
		return s.finish(ctx, op, token, "FAILED", "repository scan timed out before the first branch comparison", map[string]string{"remaining_branches": fmt.Sprintf("%d", remaining)})
	}
	if len(failures) > 0 && len(observations) == 0 {
		return s.finish(ctx, op, token, "FAILED", fmt.Sprintf("compare %s failed: %v", failures[0].name, failures[0].err), map[string]string{"failed_branches": fmt.Sprintf("%d", len(failures))})
	}
	if err := s.updateWorkerScoped(ctx, domain.StateMutationScope{AppendCollections: []string{"git_observations"}}, func(current *domain.State) error {
		lease := operationByID(current, op.ID)
		if lease == nil || lease.LeaseOwner != token {
			return invalid("operation lease lost")
		}
		saved := latestBranchObservations(current.GitObservations, op.ProductID, op.RepositoryID)
		for _, observation := range observations {
			// Only the latest row counts: a branch may return to an older head.
			if old, ok := saved[observation.Branch]; ok && old.HeadCommit == observation.HeadCommit && old.MainCommit == observation.MainCommit {
				continue
			}
			current.GitObservations = append(current.GitObservations, observation)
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

type branchLink struct{ integrationID, featureID string }

type repositoryScan struct {
	connection    delivery.Connection
	locator, base string
	linked        map[string]branchLink
	latest        map[string]domain.GitObservation
}

// repositoryScanView copies what the scan reads after the store lock is
// released. blocked says why the repository cannot be scanned.
func (s *Service) repositoryScanView(ctx context.Context, op domain.ExternalOperation) (scan repositoryScan, blocked, err error) {
	err = s.view(ctx, func(st *domain.State) error {
		binding := repositoryBinding(st, op.RepositoryID)
		if binding == nil || binding.ProductID != op.ProductID || !repositoryGitInventoryRole(binding.Role) {
			blocked = errors.New("attached code repository missing")
			return nil
		}
		conn, err := scopedConnection(st, binding.ConnectionID, op.ProductID)
		if err != nil {
			blocked = err
			return nil
		}
		scan = repositoryScan{connection: conn.Config, locator: repositoryLocator(st, *binding), base: configuredBase(*binding), linked: map[string]branchLink{}}
		for _, in := range st.Integrations {
			if in.ProductID != op.ProductID {
				continue
			}
			for _, branch := range in.Branches {
				if branch.RepositoryID == op.RepositoryID {
					scan.linked[branch.Name] = branchLink{in.ID, in.FeatureID}
				}
			}
		}
		scan.latest = latestBranchObservations(st.GitObservations, op.ProductID, op.RepositoryID)
		for name, row := range scan.latest {
			scan.latest[name] = domain.GitObservation{HeadCommit: row.HeadCommit, MainCommit: row.MainCommit, ObservedAt: row.ObservedAt}
		}
		return nil
	})
	return scan, blocked, err
}

func latestBranchObservations(rows []domain.GitObservation, productID, repositoryID string) map[string]domain.GitObservation {
	latest := map[string]domain.GitObservation{}
	for _, row := range rows {
		if row.ProductID != productID || row.RepositoryID != repositoryID {
			continue
		}
		if old, ok := latest[row.Branch]; !ok || !row.ObservedAt.Before(old.ObservedAt) {
			latest[row.Branch] = row
		}
	}
	return latest
}

// branchFailureLog keeps when a branch comparison last failed, per repository.
// It only orders the next scan, so memory is enough: after a restart failed
// branches are tried in the usual order once.
type branchFailureLog struct {
	mu     sync.Mutex
	failed map[string]map[delivery.BranchInfo]time.Time
}

func (l *branchFailureLog) get(repositoryKey string) map[delivery.BranchInfo]time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed[repositoryKey]
}

func (l *branchFailureLog) set(repositoryKey string, failed map[delivery.BranchInfo]time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(failed) == 0 {
		delete(l.failed, repositoryKey)
		return
	}
	if l.failed == nil {
		l.failed = map[string]map[delivery.BranchInfo]time.Time{}
	}
	l.failed[repositoryKey] = failed
}
