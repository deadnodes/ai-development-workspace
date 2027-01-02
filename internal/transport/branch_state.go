package transport

import (
	"context"
	"net/http"

	"releasecontrol/internal/domain"
)

type branchStateService interface {
	FeatureBranchState(context.Context, string) (domain.FeatureBranchState, error)
}

func featureBranchState(service Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reader, ok := service.(branchStateService)
		if !ok {
			write(w, http.StatusNotImplemented, map[string]string{"error": "branch state reader unavailable"})
			return
		}
		v, err := reader.FeatureBranchState(r.Context(), r.PathValue("id"))
		respond(w, v, err)
	}
}
