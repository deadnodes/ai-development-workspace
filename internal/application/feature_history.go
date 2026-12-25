package application

import (
	"sort"

	"releasecontrol/internal/domain"
)

// featureHistory lists the merge requests of a Feature and the base commits that
// came without one, newest first. A commit of a merge request is not repeated.
func featureHistory(st *domain.State, productID, featureID string, limit int) domain.FeatureHistory {
	out := domain.FeatureHistory{MergeRequests: []domain.MergeRequestItem{}, Commits: []domain.CommitItem{}}
	names := historyRepositoryNames(st, productID)
	linker := newHistoryLinker(st, productID)
	for i := range st.MergeRequestObservations {
		r := &st.MergeRequestObservations[i]
		if r.ProductID != productID || r.IntegrationID != "" {
			continue
		}
		if link := linker.mergeRequest(r); link.FeatureID == featureID {
			out.MergeRequests = append(out.MergeRequests, mergeRequestItem(r, names[r.RepositoryID], link))
		}
	}
	mergeRequests := mergeRequestsByCommit(st, productID)
	for i := range st.BaseCommits {
		r := &st.BaseCommits[i]
		if r.ProductID != productID {
			continue
		}
		mr := mergeRequests[baseCommitKey(r.RegisteredRepositoryID, r.Branch, r.SHA)]
		link := linker.commit(r.RepositoryID, r.SHA, r.Message, r.FeatureRefs, mr)
		// A commit linked by hand to another Feature than its merge request is
		// shown there on its own.
		underMergeRequest := mr != nil && linker.mergeRequest(mr).FeatureID == featureID
		if link.FeatureID == featureID && !underMergeRequest {
			out.Commits = append(out.Commits, commitItem(r, names[r.RepositoryID], mr, link))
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
