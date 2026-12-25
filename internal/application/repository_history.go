package application

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

const (
	mergeRequestHistory       = "merge_requests"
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
	sync         domain.RepositoryHistorySync
	known        map[int]domain.MergeRequestObservation
}

// SyncRepositoryHistoryOnce records every merge request of every attached
// repository, with or without an Integration. It reads by update time and saves
// each page together with its cursor, so a restart loses and repeats nothing.
// A pass that finds no change writes nothing except an occasional LastSuccessAt.
// A zero since means defaultSince for repositories that were never read; a set
// since that is earlier than the stored one starts the backfill again from it.
func (s *Service) SyncRepositoryHistoryOnce(ctx context.Context, now, since, defaultSince time.Time) error {
	ids := []string{}
	if err := s.view(ctx, func(st *domain.State) error {
		seen := map[string]bool{}
		for _, b := range st.RepositoryBindings {
			key := b.ProductID + "/" + historyRepositoryID(st, b.RepositoryID)
			if !seen[key] {
				seen[key] = true
				ids = append(ids, b.RepositoryID)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	var failed error
	for _, repositoryID := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		target, provider, err := s.historyTarget(ctx, repositoryID)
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
		}
		if err := s.syncMergeRequests(ctx, provider, target, now); err != nil {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// historyTarget returns a nil provider when the repository cannot be read this way.
func (s *Service) historyTarget(ctx context.Context, repositoryID string) (historyTarget, delivery.PullRequestHistoryObserver, error) {
	var out historyTarget
	var provider delivery.PullRequestHistoryObserver
	err := s.view(ctx, func(st *domain.State) error {
		binding := repositoryBinding(st, repositoryID)
		if binding == nil {
			return nil
		}
		conn, err := scopedConnection(st, binding.ConnectionID, binding.ProductID)
		if err != nil {
			return nil
		}
		provider, _ = s.providerFor(conn.Config).(delivery.PullRequestHistoryObserver)
		if provider == nil {
			return nil
		}
		out = historyTarget{binding: *binding, conn: *conn, locator: repositoryLocator(st, *binding), registeredID: historyRepositoryID(st, repositoryID), known: map[int]domain.MergeRequestObservation{}}
		if i := historySyncIndex(st, binding.ProductID, out.registeredID); i >= 0 {
			out.sync = st.RepositoryHistorySyncs[i]
		}
		for _, row := range st.MergeRequestObservations {
			if isHistoryRow(row, binding.ProductID, out.registeredID) {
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
			var limited *delivery.RateLimitError
			if errors.As(err, &limited) {
				s.historyPausedUntil[t.conn.ID] = now.Add(limited.RetryAfter)
			}
			if readCtx.Err() != nil && (read > 0 || len(rows) > 0) {
				// Only this pass ran out of time; the next one continues.
				err = nil
			}
			return s.saveHistory(ctx, t, next, rows, err, now)
		}
		if !more {
			next.BackfillDone = true
		}
		if err := s.saveHistory(ctx, t, next, rows, nil, now); err != nil {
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

// historyRow reads the commits only when the head moved.
func (s *Service) historyRow(ctx context.Context, provider delivery.PullRequestHistoryObserver, t historyTarget, v delivery.PullRequestObservation, now time.Time) (domain.MergeRequestObservation, bool, error) {
	old, known := t.known[v.Number]
	if known && v.UpdatedAt.Before(old.ProviderUpdatedAt) {
		return old, false, nil
	}
	if v.ApprovalState == "" {
		v.ApprovalState = "unknown"
	}
	row := mergeRequestRow(domain.Meta{ID: id(), ProductID: t.binding.ProductID, Actor: "system/git-history", CreatedAt: now, UpdatedAt: now}, "", t.registeredID, t.binding, &t.conn, v, now)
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
			// Keep the end too: that is where trailer lines are.
			if message := []rune(commit.Message); len(message) > historyCommitMessageRunes {
				commit.Message = string(message[:historyCommitMessageRunes-500]) + "\n…\n" + string(message[len(message)-500:])
			}
			texts = append(texts, commit.Message)
			row.Commits = append(row.Commits, commit)
		}
	}
	row.FeatureRefs = featureRefs(texts)
	row.ContentHash = snapshotHash([]any{row.ContentHash, row.Commits, row.FeatureRefs})
	if known {
		row.ID, row.CreatedAt = old.ID, old.CreatedAt
	}
	return row, !known || row.ContentHash != old.ContentHash, nil
}

func (s *Service) saveHistory(ctx context.Context, t historyTarget, next domain.RepositoryHistorySync, rows []domain.MergeRequestObservation, readErr error, now time.Time) error {
	if readErr == nil {
		next.LastError, next.LastErrorAt = "", time.Time{}
		if now.Sub(next.LastSuccessAt) >= historySuccessRefresh {
			next.LastSuccessAt = now
		}
	} else if text := historyError(readErr); text != next.LastError {
		next.LastError, next.LastErrorAt = text, now
	}
	if len(rows) == 0 && next == t.sync && next.ID != "" {
		return nil
	}
	return s.updateWorkerScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"merge_request_observations", "repository_history_syncs"}}, func(st *domain.State) error {
		// The repository may have been detached or moved while it was being read.
		binding := repositoryBinding(st, t.binding.RepositoryID)
		if binding == nil || binding.ConnectionID != t.conn.ID || historyRepositoryID(st, t.binding.RepositoryID) != t.registeredID {
			return nil
		}
		if _, err := scopedConnection(st, binding.ConnectionID, binding.ProductID); err != nil {
			return nil
		}
		at := map[int]int{}
		for i, row := range st.MergeRequestObservations {
			if isHistoryRow(row, t.binding.ProductID, t.registeredID) {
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
		i := historySyncIndex(st, t.binding.ProductID, t.registeredID)
		if i < 0 {
			i = len(st.RepositoryHistorySyncs)
			st.RepositoryHistorySyncs = append(st.RepositoryHistorySyncs, domain.RepositoryHistorySync{Meta: domain.Meta{ID: id(), ProductID: t.binding.ProductID, Actor: "system/git-history", CreatedAt: now}})
		}
		next.Meta = st.RepositoryHistorySyncs[i].Meta
		next.UpdatedAt = now
		next.RepositoryID, next.RegisteredRepositoryID, next.Kind = t.binding.RepositoryID, t.registeredID, mergeRequestHistory
		st.RepositoryHistorySyncs[i] = next
		return nil
	})
}

func isHistoryRow(row domain.MergeRequestObservation, productID, registeredID string) bool {
	return row.IntegrationID == "" && row.ProductID == productID && row.RegisteredRepositoryID == registeredID
}

func historySyncIndex(st *domain.State, productID, registeredID string) int {
	return slices.IndexFunc(st.RepositoryHistorySyncs, func(v domain.RepositoryHistorySync) bool {
		return v.ProductID == productID && v.RegisteredRepositoryID == registeredID && v.Kind == mergeRequestHistory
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
