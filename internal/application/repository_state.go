package application

import (
	"sort"

	"releasecontrol/internal/domain"
)

func repositoryAttached(st *domain.State, repositoryID string) bool {
	repository := repositoryByID(st, repositoryID)
	return repository == nil || repository.DetachedAt == nil
}

func currentRepositoryBindings(st *domain.State) []domain.RepositoryBinding {
	bindings := make([]domain.RepositoryBinding, 0, len(st.Repositories))
	detached := map[string]bool{}
	for _, repository := range st.Repositories {
		if repository.DetachedAt != nil {
			detached[repository.ID] = true
		}
	}
	seen := map[string]bool{}
	for i := len(st.RepositoryBindings) - 1; i >= 0; i-- {
		binding := st.RepositoryBindings[i]
		if seen[binding.RepositoryID] || detached[binding.RepositoryID] {
			continue
		}
		seen[binding.RepositoryID] = true
		bindings = append(bindings, binding)
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].RepositoryID == bindings[j].RepositoryID {
			return bindings[i].ID < bindings[j].ID
		}
		return bindings[i].RepositoryID < bindings[j].RepositoryID
	})
	return bindings
}

func historyRepositoryIDs(st *domain.State) map[string]string {
	ids := make(map[string]string, len(st.Repositories))
	for _, repository := range st.Repositories {
		ids[repository.ID] = repository.ID
		if repository.RegisteredRepositoryID != "" {
			ids[repository.ID] = repository.RegisteredRepositoryID
		}
	}
	return ids
}
