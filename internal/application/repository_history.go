package application

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"sort"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

const (
	mergeRequestHistory       = "merge_requests"
	baseCommitHistory         = "base_commits"
	historyPagesPerPass       = 5
	historyRepositoryTimeout  = time.Minute
	historyOverlap            = 5 * time.Minute
	historySuccessRefresh     = 10 * time.Minute
	historyCommitMessageRunes = 2000
)

type historyTarget struct {
	binding      domain.RepositoryBinding
	conn         domain.GitHubConnection
	locator      string
	registeredID string
	kind         string
	sync         domain.RepositoryHistorySync
	known        map[int]domain.MergeRequestObservation
}

// SyncRepositoryHistoryOnce records every merge request and every commit of the
// base branch of every attached repository, with or without an Integration. It
// saves each page together with its position, so a restart loses and repeats
// nothing. The two kinds are read apart: one can fail without the other.
// A pass that finds no change writes nothing except an occasional LastSuccessAt.
// A zero since means defaultSince for repositories that were never read; a set
// since that is earlier than the stored one starts the backfill again from it.
func (s *Service) SyncRepositoryHistoryOnce(ctx context.Context, now, since, defaultSince time.Time) error {
	targets := []struct{ registeredID, branch string }{}
	if err := s.view(ctx, func(st *domain.State) error {
		seen := map[string]bool{}
		for _, b := range currentRepositoryBindings(st) {
			registeredID := historyRepositoryID(st, b.RepositoryID)
			key := registeredID + "/" + configuredBase(b)
			if !seen[key] {
				seen[key] = true
				targets = append(targets, struct{ registeredID, branch string }{registeredID, configuredBase(b)})
			}
		}
		return nil
	}); err != nil {
		return err
	}
	var failed error
	mergeRequestRead := map[string]bool{}
	for _, item := range targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, kind := range []string{mergeRequestHistory, baseCommitHistory} {
			if kind == mergeRequestHistory && mergeRequestRead[item.registeredID] {
				continue
			}
			if kind == mergeRequestHistory {
				mergeRequestRead[item.registeredID] = true
			}
			if kind == baseCommitHistory && item.branch == "" {
				continue
			}
			target, provider, err := s.historyTarget(ctx, item.registeredID, item.branch, kind)
			if err != nil {
				return err
			}
			if provider == nil || now.Before(s.historyPausedUntil[target.conn.ID]) {
				continue
			}
			switch {
			case target.sync.Since.IsZero():
				target.sync.Since = defaultSince
				if !since.IsZero() {
					target.sync.Since = since
				}
				target.sync.Cursor = target.sync.Since
			case !since.IsZero() && since.Before(target.sync.Since):
				target.sync.Since, target.sync.Cursor, target.sync.BackfillDone = since, since, false
				target.sync.HeadSHA, target.sync.TargetSHA, target.sync.Page = "", "", 0
			}
			if p, ok := provider.(delivery.PullRequestHistoryObserver); ok && kind == mergeRequestHistory {
				failed = errors.Join(failed, s.syncMergeRequests(ctx, p, target, now))
			}
			if p, ok := provider.(commitHistoryProvider); ok && kind == baseCommitHistory {
				failed = errors.Join(failed, s.syncBaseCommits(ctx, p, target, now))
			}
		}
	}
	return failed
}

type commitHistoryProvider interface {
	delivery.CommitHistoryObserver
	delivery.ScopedGitObserver
}

// historyTarget returns a nil provider when the repository cannot be read.
func (s *Service) historyTarget(ctx context.Context, registeredID, branch, kind string) (historyTarget, delivery.Provider, error) {
	var out historyTarget
	var provider delivery.Provider
	err := s.view(ctx, func(st *domain.State) error {
		bindings := []domain.RepositoryBinding{}
		for _, candidate := range currentRepositoryBindings(st) {
			if historyRepositoryID(st, candidate.RepositoryID) == registeredID && (kind != baseCommitHistory || configuredBase(candidate) == branch) {
				bindings = append(bindings, candidate)
			}
		}
		if len(bindings) == 0 {
			return nil
		}
		usual := usualProduct(st, registeredID)
		sort.SliceStable(bindings, func(i, j int) bool {
			if bindings[i].ProductID == usual && bindings[j].ProductID != usual {
				return true
			}
			if bindings[j].ProductID == usual && bindings[i].ProductID != usual {
				return false
			}
			return bindings[i].ProductID < bindings[j].ProductID
		})
		var binding *domain.RepositoryBinding
		var conn *domain.GitHubConnection
		for i := range bindings {
			if candidate, e := scopedConnection(st, bindings[i].ConnectionID, bindings[i].ProductID); e == nil {
				binding, conn = &bindings[i], candidate
				break
			}
		}
		if binding == nil {
			return nil
		}
		provider = s.providerFor(conn.Config)
		out = historyTarget{binding: *binding, conn: *conn, kind: kind, locator: repositoryLocator(st, *binding), registeredID: registeredID, known: map[int]domain.MergeRequestObservation{}}
		if i := historySyncIndex(st, out.registeredID, kind, branch); i >= 0 {
			out.sync = st.RepositoryHistorySyncs[i]
		}
		if kind != mergeRequestHistory {
			return nil
		}
		for _, row := range st.MergeRequestObservations {
			if isHistoryRow(row, out.registeredID) {
				out.known[row.IID] = row
			}
		}
		return nil
	})
	return out, provider, err
}

func (s *Service) syncMergeRequests(ctx context.Context, provider delivery.PullRequestHistoryObserver, t historyTarget, now time.Time) error {
	readCtx, cancel := context.WithTimeout(ctx, historyRepositoryTimeout)
	defer cancel()
	from, seen := t.sync.Cursor, time.Time{}
	if t.sync.BackfillDone {
		seen = from
		from = from.Add(-historyOverlap)
	}
	// Pages are addressed by update time, because an update moves a merge request
	// to the end of the list. A page number is needed only when more than one page
	// has the same update time; such a run is always read to its end. Known limit:
	// an update inside such a run while it is being read can hide one neighbour
	// until that neighbour is updated. Pages of the overlap are not counted:
	// otherwise a pass could end before it reaches anything new.
	for page, read, left := 1, 0, historyPagesPerPass; left > 0 || page > 1; read++ {
		if from.After(seen) {
			left--
		}
		items, more, err := provider.ListUpdatedPullRequests(readCtx, t.conn.Config, t.locator, from, page)
		rows := []domain.MergeRequestObservation{}
		next := t.sync
		for _, item := range items {
			row, changed, commitsErr := s.historyRow(readCtx, provider, t, item, now)
			if commitsErr != nil {
				err = commitsErr
				break
			}
			if changed {
				rows = append(rows, row)
				t.known[row.IID] = row
			}
			if item.UpdatedAt.After(next.Cursor) {
				next.Cursor = item.UpdatedAt
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			s.pauseHistory(t, err, now)
			if readCtx.Err() != nil && (read > 0 || len(rows) > 0) {
				// Only this pass ran out of time; the next one continues.
				err = nil
			}
			return s.saveHistory(ctx, t, next, rows, nil, err, now)
		}
		if !more {
			next.BackfillDone = true
		}
		if err := s.saveHistory(ctx, t, next, rows, nil, nil, now); err != nil {
			return err
		}
		t.sync = next
		if !more {
			return nil
		}
		if last := items[len(items)-1].UpdatedAt; last.After(from) {
			from, page = last, 1
		} else {
			page++
		}
	}
	return nil
}

// syncBaseCommits reads by SHA, not by date: an old commit merged today has an
// old date. Only the first read, and the one after a force push that removed the
// last seen commit, is limited by Since.
func (s *Service) syncBaseCommits(ctx context.Context, provider commitHistoryProvider, t historyTarget, now time.Time) error {
	readCtx, cancel := context.WithTimeout(ctx, historyRepositoryTimeout)
	defer cancel()
	next := t.sync
	fail := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.pauseHistory(t, err, now)
		return s.saveHistory(ctx, t, next, nil, nil, err, now)
	}
	if next.TargetSHA == "" {
		next.Branch = configuredBase(t.binding)
		head, err := provider.ObserveBranch(readCtx, t.conn.Config, t.locator, next.Branch)
		if err != nil {
			return fail(err)
		}
		if head.SHA == "" {
			return fail(errors.New("base branch has no commit"))
		}
		if head.SHA == next.HeadSHA {
			return s.saveHistory(ctx, t, next, nil, nil, nil, now)
		}
		next.TargetSHA, next.Page = head.SHA, 1
	} else if exists, err := provider.CommitExists(readCtx, t.conn.Config, t.locator, next.TargetSHA); err != nil {
		return fail(err)
	} else if !exists {
		// Removed while it was being read: the next pass takes the new head.
		next.TargetSHA, next.Page = "", 0
		return s.saveHistory(ctx, t, next, nil, nil, nil, now)
	}
	if next.HeadSHA != "" {
		exists, err := provider.CommitExists(readCtx, t.conn.Config, t.locator, next.HeadSHA)
		if err != nil {
			return fail(err)
		}
		if !exists {
			next.HeadSHA, next.Page, next.BackfillDone = "", 1, false
		}
	}
	for read := range historyPagesPerPass {
		items, more, err := provider.ListCommits(readCtx, t.conn.Config, t.locator, next.HeadSHA, next.TargetSHA, next.Since, next.Page)
		if err != nil && read > 0 && readCtx.Err() != nil && ctx.Err() == nil {
			// Only this pass ran out of time; earlier pages are saved.
			return nil
		}
		if err != nil {
			return fail(err)
		}
		rows := make([]domain.BaseCommit, 0, len(items))
		for _, item := range items {
			refs := featureRefs([]string{item.Message})
			item.Message = historyMessage(item.Message)
			rows = append(rows, domain.BaseCommit{Meta: domain.Meta{ID: id(), Actor: "system/git-history", CreatedAt: now, UpdatedAt: now}, RegisteredRepositoryID: t.registeredID, Branch: next.Branch, CommitInfo: item, FeatureRefs: refs})
			if item.CommittedAt.After(next.Cursor) {
				next.Cursor = item.CommittedAt
			}
		}
		if more {
			next.Page++
		} else {
			next.HeadSHA, next.TargetSHA, next.Page, next.BackfillDone = next.TargetSHA, "", 0, true
		}
		if err := s.saveHistory(ctx, t, next, nil, rows, nil, now); err != nil || !more {
			return err
		}
		t.sync = next
	}
	return nil
}

func (s *Service) pauseHistory(t historyTarget, err error, now time.Time) {
	var limited *delivery.RateLimitError
	if errors.As(err, &limited) {
		s.historyPausedUntil[t.conn.ID] = now.Add(limited.RetryAfter)
	}
}

// historyMessage keeps the end of a long message too: trailer lines are there.
func historyMessage(text string) string {
	if message := []rune(text); len(message) > historyCommitMessageRunes {
		return string(message[:historyCommitMessageRunes-500]) + "\n…\n" + string(message[len(message)-500:])
	}
	return text
}

// historyRow reads the commits only when the head moved.
func (s *Service) historyRow(ctx context.Context, provider delivery.PullRequestHistoryObserver, t historyTarget, v delivery.PullRequestObservation, now time.Time) (domain.MergeRequestObservation, bool, error) {
	old, known := t.known[v.Number]
	if known && v.UpdatedAt.Before(old.ProviderUpdatedAt) {
		return old, false, nil
	}
	if v.ApprovalState == "" {
		v.ApprovalState = "unknown"
	}
	row := mergeRequestRow(domain.Meta{ID: id(), Actor: "system/git-history", CreatedAt: now, UpdatedAt: now}, "", t.registeredID, t.binding, &t.conn, v, now)
	row.RepositoryID = ""
	row.SquashSHA = v.SquashSHA
	row.Description = boundedMergeRequestDescription(v.Description)
	texts := []string{v.Description}
	if known && old.HeadSHA == v.HeadSHA {
		row.Commits = old.Commits
		for _, commit := range old.Commits {
			texts = append(texts, commit.Message)
		}
	} else {
		commits, err := provider.PullRequestCommits(ctx, t.conn.Config, t.locator, v.Number)
		if err != nil && !errors.Is(err, delivery.ErrNotFound) {
			return row, false, err
		}
		for _, commit := range commits {
			commit.Message = historyMessage(commit.Message)
			texts = append(texts, commit.Message)
			row.Commits = append(row.Commits, commit)
		}
	}
	row.FeatureRefs = featureRefs(texts)
	row.ContentHash = snapshotHash([]any{row.ContentHash, row.Description, row.SquashSHA, row.Commits, row.FeatureRefs})
	if known {
		row.ID, row.CreatedAt = old.ID, old.CreatedAt
	}
	return row, !known || row.ContentHash != old.ContentHash, nil
}

func (s *Service) saveHistory(ctx context.Context, t historyTarget, next domain.RepositoryHistorySync, rows []domain.MergeRequestObservation, commits []domain.BaseCommit, readErr error, now time.Time) error {
	if readErr == nil {
		next.LastError, next.LastErrorAt = "", time.Time{}
		if now.Sub(next.LastSuccessAt) >= historySuccessRefresh {
			next.LastSuccessAt = now
		}
	} else if text := historyError(readErr); text != next.LastError {
		next.LastError, next.LastErrorAt = text, now
	}
	if len(rows) == 0 && len(commits) == 0 && next == t.sync && next.ID != "" {
		return nil
	}
	// Base commits can be many: do not make the store copy what is not changed.
	scope := domain.StateMutationScope{MutableCollections: []string{"repository_history_syncs"}}
	if len(rows) > 0 {
		scope.MutableCollections = append(scope.MutableCollections, "merge_request_observations")
	}
	if len(commits) > 0 {
		scope.AppendCollections = []string{"base_commits"}
	}
	return s.updateWorkerScoped(ctx, scope, func(st *domain.State) error {
		// The repository may have been detached or moved while it was being read.
		attached := false
		for _, binding := range currentRepositoryBindings(st) {
			if historyRepositoryID(st, binding.RepositoryID) == t.registeredID && binding.ConnectionID == t.conn.ID {
				if _, err := scopedConnection(st, binding.ConnectionID, binding.ProductID); err == nil {
					attached = true
					break
				}
			}
		}
		if !attached {
			return nil
		}
		if len(commits) > 0 {
			known := map[string]bool{}
			for _, row := range st.BaseCommits {
				if row.RegisteredRepositoryID == t.registeredID && row.Branch == next.Branch {
					known[row.SHA] = true
				}
			}
			for _, row := range commits {
				if !known[row.SHA] {
					known[row.SHA] = true
					st.BaseCommits = append(st.BaseCommits, row)
				}
			}
		}
		at := map[int]int{}
		for i, row := range st.MergeRequestObservations {
			if isHistoryRow(row, t.registeredID) {
				at[row.IID] = i
			}
		}
		for _, row := range rows {
			if i, ok := at[row.IID]; ok {
				row.ID, row.CreatedAt = st.MergeRequestObservations[i].ID, st.MergeRequestObservations[i].CreatedAt
				st.MergeRequestObservations[i] = row
				continue
			}
			at[row.IID] = len(st.MergeRequestObservations)
			st.MergeRequestObservations = append(st.MergeRequestObservations, row)
		}
		i := historySyncIndex(st, t.registeredID, t.kind, next.Branch)
		if i < 0 {
			i = len(st.RepositoryHistorySyncs)
			st.RepositoryHistorySyncs = append(st.RepositoryHistorySyncs, domain.RepositoryHistorySync{Meta: domain.Meta{ID: id(), Actor: "system/git-history", CreatedAt: now}})
		}
		next.Meta = st.RepositoryHistorySyncs[i].Meta
		next.UpdatedAt = now
		next.RepositoryID, next.RegisteredRepositoryID, next.Kind = "", t.registeredID, t.kind
		st.RepositoryHistorySyncs[i] = next
		return nil
	})
}

func isHistoryRow(row domain.MergeRequestObservation, registeredID string) bool {
	return row.IntegrationID == "" && row.ProductID == "" && row.RegisteredRepositoryID == registeredID
}

func historySyncIndex(st *domain.State, registeredID, kind, branch string) int {
	return slices.IndexFunc(st.RepositoryHistorySyncs, func(v domain.RepositoryHistorySync) bool {
		return v.ProductID == "" && v.RegisteredRepositoryID == registeredID && v.Kind == kind && (kind != baseCommitHistory || v.Branch == branch)
	})
}

// historyRepositoryID stays the same when the project is renamed or moved.
func historyRepositoryID(st *domain.State, repositoryID string) string {
	for _, repo := range st.Repositories {
		if repo.ID == repositoryID && repo.RegisteredRepositoryID != "" {
			return repo.RegisteredRepositoryID
		}
	}
	return repositoryID
}

func attachedProducts(st *domain.State, registeredID string) []string {
	set := map[string]bool{}
	for _, repository := range st.Repositories {
		if repository.DetachedAt == nil && historyRepositoryID(st, repository.ID) == registeredID {
			set[repository.ProductID] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func registeredRepositoryByID(st *domain.State, repositoryID string) *domain.RegisteredRepository {
	for i := range st.RegisteredRepositories {
		if st.RegisteredRepositories[i].ID == repositoryID {
			return &st.RegisteredRepositories[i]
		}
	}
	return nil
}

func usualProduct(st *domain.State, registeredID string) string {
	registered := registeredRepositoryByID(st, registeredID)
	attached := attachedProducts(st, registeredID)
	if registered != nil && slices.Contains(attached, registered.DefaultProductID) {
		return registered.DefaultProductID
	}
	if len(attached) == 1 {
		return attached[0]
	}
	return ""
}

func historyError(err error) string {
	text := []rune(err.Error())
	return string(text[:min(len(text), 300)])
}

var featureRefLine = regexp.MustCompile(`(?m)^[ \t]*RCP-Feature:[ \t]*([A-Za-z0-9_-]{1,128})[ \t\r]*$`)

// featureRefs only collects IDs; provider text is data and is never followed.
func featureRefs(texts []string) []string {
	var out []string
	for _, text := range texts {
		for _, match := range featureRefLine.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(out, match[1]) && len(out) < 20 {
				out = append(out, match[1])
			}
		}
	}
	sort.Strings(out)
	return out
}
