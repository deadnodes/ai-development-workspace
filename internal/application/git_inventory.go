package application

import (
	"encoding/json"
	"releasecontrol/internal/domain"
	"sort"
	"strings"
	"time"
)

// unlinkedGitCommits derives an agent-facing queue from persisted repository
// observations. It never guesses a Feature: a commit is linked only when an
// Integration, revision, linked branch, or recorded PR provenance names it, or a
// rule of historyLinker finds its Feature. Commits of a recorded merge request are
// left out: list_merge_requests shows them as one item.
func unlinkedGitCommits(st domain.State, productID string, usual map[string]string) []map[string]any {
	linker := newHistoryLinker(&st)
	linked := map[string]bool{}
	mark := func(repositoryID, sha string) {
		if repositoryID != "" && sha != "" {
			if registeredID := linker.repoIDs[repositoryID]; registeredID != "" {
				repositoryID = registeredID
			}
			linked[repositoryID+"/"+sha] = true
		}
	}
	for _, in := range st.Integrations {
		if in.ProductID != productID {
			continue
		}
		for _, commit := range in.Commits {
			mark(commit.RepositoryID, commit.SHA)
		}
	}
	for _, revision := range st.IntegrationRevisions {
		if revision.ProductID != productID {
			continue
		}
		mark(revision.RepositoryID, revision.HeadCommit)
		for _, sha := range revision.Commits {
			mark(revision.RepositoryID, sha)
		}
	}
	for _, observation := range st.GitObservations {
		if observation.ProductID != productID || observation.IntegrationID == "" {
			continue
		}
		for _, commit := range observation.Commits {
			mark(observation.RepositoryID, commit.SHA)
		}
	}
	// Provider PR observations are stored in structured progress memories so
	// source/target/merge provenance survives branch deletion.
	for _, memory := range st.Memories {
		if memory.ProductID != productID || memory.IntegrationID == "" {
			continue
		}
		var records []struct {
			RepositoryID string `json:"repository_id"`
			HeadSHA      string `json:"head_sha"`
			MergeSHA     string `json:"merge_sha"`
		}
		if json.Unmarshal([]byte(memory.Body), &records) == nil {
			for _, record := range records {
				mark(record.RepositoryID, record.HeadSHA)
				mark(record.RepositoryID, record.MergeSHA)
			}
		}
	}

	for i := range st.MergeRequestObservations {
		mr := &st.MergeRequestObservations[i]
		if mr.ProductID != "" || mr.IntegrationID != "" {
			continue
		}
		for _, sha := range []string{mr.HeadSHA, mr.MergeSHA, mr.SquashSHA} {
			mark(mr.RegisteredRepositoryID, sha)
		}
		for _, commit := range mr.Commits {
			mark(mr.RegisteredRepositoryID, commit.SHA)
		}
	}
	repositories := make(map[string]*domain.Repository, len(st.Repositories))
	names := make(map[string]string, len(st.Repositories))
	knownRepositories := make(map[string]bool, len(st.Repositories))
	for i := range st.Repositories {
		repositories[st.Repositories[i].ID] = &st.Repositories[i]
		names[st.Repositories[i].ID] = st.Repositories[i].Name
		knownRepositories[st.Repositories[i].ID] = true
	}
	for _, binding := range st.RepositoryBindings {
		if !knownRepositories[binding.RepositoryID] && names[binding.RepositoryID] == "" {
			names[binding.RepositoryID] = binding.FullName
		}
	}
	for repositoryID := range names {
		if names[repositoryID] == "" {
			names[repositoryID] = repositoryID
		}
	}

	items := map[string]map[string]any{}
	commitLinked := map[string]bool{}
	// Walk the full observation history. Compare results normally contain all
	// commits between base and branch head, but retaining older observations
	// also keeps commits visible after a branch is force-updated or deleted.
	for _, observation := range st.GitObservations {
		repository := repositories[observation.RepositoryID]
		if observation.ProductID != productID || observation.IntegrationID != "" || repository != nil && repository.DetachedAt != nil {
			continue
		}
		registeredID := linker.repoIDs[observation.RepositoryID]
		if registeredID == "" {
			registeredID = observation.RepositoryID
		}
		if usual := usual[registeredID]; usual != "" && usual != productID {
			continue
		}
		for _, commit := range observation.Commits {
			if commit.SHA == "" || linked[registeredID+"/"+commit.SHA] {
				continue
			}
			key := observation.RepositoryID + "/" + commit.SHA
			isLinked, checked := commitLinked[key]
			if !checked {
				isLinked = linker.commit(observation.RepositoryID, commit.SHA, commit.Message, featureRefs([]string{commit.Message}), nil).FeatureID != ""
				commitLinked[key] = isLinked
			}
			if isLinked {
				continue
			}
			item := items[key]
			if item == nil {
				item = map[string]any{
					"id":               "unlinked:" + key,
					"reason":           "UNLINKED_GIT_COMMIT",
					"product_id":       productID,
					"repository_id":    observation.RepositoryID,
					"repository":       names[observation.RepositoryID],
					"commit":           commit.SHA,
					"message":          commit.Message,
					"author":           commit.Author,
					"url":              commit.URL,
					"observed_at":      observation.ObservedAt,
					"authored_at":      commit.AuthoredAt,
					"branches":         []string{},
					"suggested_action": "Ask the agent to attach this commit to a Feature/Integration.",
				}
				items[key] = item
			} else if observedAt, ok := item["observed_at"].(time.Time); ok && !observation.ObservedAt.Before(observedAt) {
				item["message"] = commit.Message
				item["author"] = commit.Author
				item["url"] = commit.URL
				item["observed_at"] = observation.ObservedAt
			}
			branches := item["branches"].([]string)
			if !containsString(branches, observation.Branch) {
				item["branches"] = append(branches, observation.Branch)
			}
		}
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		branches := item["branches"].([]string)
		sort.Strings(branches)
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i]["id"].(string) < result[j]["id"].(string)
	})
	return result
}

func unlinkedGitCommitAttention(commits []map[string]any) []map[string]any {
	byRepository := map[string][]map[string]any{}
	for _, commit := range commits {
		repositoryID, _ := commit["repository_id"].(string)
		byRepository[repositoryID] = append(byRepository[repositoryID], commit)
	}
	repositories := make([]string, 0, len(byRepository))
	for id := range byRepository {
		repositories = append(repositories, id)
	}
	sort.Strings(repositories)
	out := make([]map[string]any, 0, len(repositories))
	for _, id := range repositories {
		items := byRepository[id]
		sort.Slice(items, func(i, j int) bool {
			a, _ := items[i]["authored_at"].(time.Time)
			b, _ := items[j]["authored_at"].(time.Time)
			if !a.Equal(b) {
				return a.After(b)
			}
			return items[i]["commit"].(string) < items[j]["commit"].(string)
		})
		if len(items) > 5 {
			items = items[:5]
		}
		out = append(out, map[string]any{
			"id": "unlinked-repository:" + id, "reason": "UNLINKED_GIT_COMMITS",
			"repository_id": id, "repository": items[0]["repository"], "count": len(byRepository[id]),
			"examples": items, "suggested_action": "Call get_unlinked_git_commits for the full list.",
		})
	}
	return out
}

func inventoryRepositoryName(st domain.State, repositoryID string) string {
	for _, repository := range st.Repositories {
		if repository.ID == repositoryID {
			return repository.Name
		}
	}
	for _, binding := range st.RepositoryBindings {
		if binding.RepositoryID == repositoryID {
			return binding.FullName
		}
	}
	return repositoryID
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if strings.EqualFold(value, wanted) {
			return true
		}
	}
	return false
}
