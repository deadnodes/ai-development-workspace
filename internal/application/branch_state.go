package application

import (
	"context"
	"errors"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"slices"
)

type branchStateReader interface {
	ReadFeatureBranchState(context.Context, domain.FeatureBranchStateRequest) (domain.FeatureBranchState, error)
}

func (s *Service) FeatureBranchState(ctx context.Context, feature string) (domain.FeatureBranchState, error) {
	var empty domain.FeatureBranchState
	if err := authorize(ctx, "read", ""); err != nil {
		return empty, err
	}
	if !stateID(feature) {
		return empty, invalid("invalid UI scope")
	}
	q := domain.FeatureBranchStateRequest{FeatureID: feature}
	if p, ok := auth.FromContext(ctx); ok && !instanceAdmin(p) && !slices.Contains(p.Products, "*") {
		q.RestrictProducts = true
		q.AllowedProductIDs = append([]string{}, p.Products...)
	}
	reader, ok := s.store.(branchStateReader)
	if !ok {
		return empty, invalid("bounded branch state reader unavailable")
	}
	out, err := reader.ReadFeatureBranchState(ctx, q)
	if errors.Is(err, domain.ErrReadScopeNotFound) {
		return empty, missing("feature", feature)
	}
	return out, err
}
