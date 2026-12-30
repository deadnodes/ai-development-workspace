package application

import (
	"context"
	"sort"

	"releasecontrol/internal/domain"
)

func featureHistoryForContext(ctx context.Context, st *domain.State, productID, featureID string, limit int) domain.FeatureHistory {
	history := featureHistory(st, productID, featureID, limit)
	for i := range history.MergeRequests {
		history.MergeRequests[i].FeatureRefs = visibleFeatureRefs(ctx, st, productID, history.MergeRequests[i].FeatureRefs)
	}
	for i := range history.Commits {
		history.Commits[i].FeatureRefs = visibleFeatureRefs(ctx, st, productID, history.Commits[i].FeatureRefs)
	}
	return history
}

// featureHistory lists the merge requests of a Feature and the base commits that
// came without one, newest first. A commit of a merge request is not repeated.
func featureHistory(st *domain.State, productID, featureID string, limit int) domain.FeatureHistory {
	out := domain.FeatureHistory{MergeRequests: []domain.MergeRequestItem{}, Commits: []domain.CommitItem{}}
	names := historyRepositoryNames(st, productID)
	linker := newHistoryLinker(st, productID)
	for i := range st.MergeRequestObservations {
		r := &st.MergeRequestObservations[i]
		if r.ProductID != "" || r.IntegrationID != "" {
			continue
		}
		if link := linker.mergeRequest(r); link.FeatureID == featureID {
			repoID, name := historyItemRepository(st, productID, r.RegisteredRepositoryID, names)
			out.MergeRequests = append(out.MergeRequests, mergeRequestItem(r, repoID, name, link))
		}
	}
	mergeRequests := mergeRequestsByCommit(st, "")
	seen := map[string]bool{}
	for i := range st.BaseCommits {
		r := &st.BaseCommits[i]
		if r.ProductID != "" {
			continue
		}
		mr := mergeRequests[baseCommitKey(r.RegisteredRepositoryID, r.Branch, r.SHA)]
		link := linker.commit(r.RegisteredRepositoryID, r.SHA, r.Message, r.FeatureRefs, mr)
		// A commit linked by hand to another Feature than its merge request is
		// shown there on its own.
		underMergeRequest := mr != nil && linker.mergeRequest(mr).FeatureID == featureID
		if link.FeatureID == featureID && !underMergeRequest && !seen[r.RegisteredRepositoryID+"/"+r.SHA] {
			seen[r.RegisteredRepositoryID+"/"+r.SHA] = true
			repoID, name := historyItemRepository(st, productID, r.RegisteredRepositoryID, names)
			out.Commits = append(out.Commits, commitItem(r, repoID, name, mr, link))
		}
	}
	sort.Slice(out.MergeRequests, func(i, j int) bool {
		a, b := out.MergeRequests[i], out.MergeRequests[j]
		return mergeRequestBefore(b.UpdatedAt, b.ID, a.UpdatedAt, a.ID)
	})
	sort.Slice(out.Commits, func(i, j int) bool {
		a, b := out.Commits[i], out.Commits[j]
		return mergeRequestBefore(b.LandedAt, b.ID, a.LandedAt, a.ID)
	})
	out.MergeRequestsTotal, out.CommitsTotal = len(out.MergeRequests), len(out.Commits)
	out.MergeRequests = out.MergeRequests[:min(limit, len(out.MergeRequests))]
	out.Commits = out.Commits[:min(limit, len(out.Commits))]
	return out
}

func historyItemRepository(st *domain.State, productID, registeredID string, names map[string]string) (string, string) {
	for _, repo := range st.Repositories {
		if repo.ProductID == productID && historyRepositoryID(st, repo.ID) == registeredID {
			return repo.ID, names[repo.ID]
		}
	}
	return "", ""
}
