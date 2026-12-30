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
	for _, binding := range st.RepositoryBindings {
		if !repositoryAttached(st, binding.RepositoryID) {
			continue
		}
		if current := repositoryBinding(st, binding.RepositoryID); current != nil && current.ID == binding.ID {
			bindings = append(bindings, binding)
		}
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].RepositoryID == bindings[j].RepositoryID {
			return bindings[i].ID < bindings[j].ID
		}
		return bindings[i].RepositoryID < bindings[j].RepositoryID
	})
	return bindings
}
