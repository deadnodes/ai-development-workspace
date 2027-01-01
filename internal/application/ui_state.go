package application

import (
	"context"
	"errors"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"slices"
)

type uiStateReader interface {
	ReadUIState(context.Context, domain.UIStateRequest) (domain.UIState, error)
}

func (s *Service) UIState(ctx context.Context, product, feature string) (domain.UIState, error) {
	if err := authorize(ctx, "read", ""); err != nil {
		return domain.UIState{}, err
	}
	if (product != "" && !stateID(product)) || (feature != "" && !stateID(feature)) {
		return domain.UIState{}, invalid("invalid UI scope")
	}
	q := domain.UIStateRequest{ProductID: product, FeatureID: feature}
	if p, ok := auth.FromContext(ctx); ok && !instanceAdmin(p) && !slices.Contains(p.Products, "*") {
		q.RestrictProducts = true
		q.AllowedProductIDs = append([]string{}, p.Products...)
	}
	reader, ok := s.store.(uiStateReader)
	if !ok {
		return domain.UIState{}, invalid("bounded UI reader unavailable")
	}
	out, err := reader.ReadUIState(ctx, q)
	if errors.Is(err, domain.ErrReadScopeNotFound) {
		if feature != "" {
			return domain.UIState{}, missing("feature", feature)
		}
		return domain.UIState{}, missing("product", product)
	}
	if err != nil {
		return out, err
	}
	out.State, err = scopedState(ctx, out.State)
	if err != nil {
		return domain.UIState{}, err
	}
	derive(&out.State)
	if slices.Contains(out.Projection.Truncated, "checks") || slices.Contains(out.Projection.Truncated, "results") ||
		slices.Contains(out.Projection.Truncated, "findings") || slices.Contains(out.Projection.Truncated, "external_scopes") {
		// Missing gate evidence can make a derived pass look authoritative.
		for i := range out.Gates {
			if out.Gates[i].Result == "passed" {
				out.Gates[i].Result = "unknown"
			}
		}
	}
	return out, nil
}
