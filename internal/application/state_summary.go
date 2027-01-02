package application

import (
	"context"
	"errors"
	"fmt"

	"releasecontrol/internal/domain"
)

// StateSummary walks get_state pages, so it shares their access rules and never
// loads the full State.
func (s *Service) StateSummary(ctx context.Context) (domain.StateSummary, error) {
	out := domain.StateSummary{Features: []domain.FeatureSummary{}}
	err := s.eachStateCard(ctx, "", func(product domain.StateCard) (bool, error) {
		err := s.eachStateCard(ctx, product.ID, func(f domain.StateCard) (bool, error) {
			if len(out.Features) == domain.MaxStateSummaryFeatures {
				out.Truncated = true
				return false, nil
			}
			out.Features = append(out.Features, domain.FeatureSummary{ID: f.ID, Title: f.Title, Status: f.RecordedStatus})
			return true, nil
		})
		return !out.Truncated, err
	})
	if err != nil {
		return domain.StateSummary{}, err
	}
	return out, nil
}

// eachStateCard visits Products, or the Features of one Product, until visit
// returns false.
func (s *Service) eachStateCard(ctx context.Context, productID string, visit func(domain.StateCard) (bool, error)) error {
	in := domain.StatePageRequest{ProductID: productID, Limit: 100}
	for {
		page, err := s.StatePage(ctx, in)
		if errors.Is(err, ErrNotFound) {
			// A Product or the last record of a page left between two reads.
			return fmt.Errorf("%w: state changed while it was read; retry", ErrConflict)
		}
		if err != nil {
			return err
		}
		for _, card := range page.Items {
			more, err := visit(card)
			if err != nil || !more {
				return err
			}
		}
		if !page.Pagination.HasMore {
			return nil
		}
		in.Cursor = page.Pagination.NextCursor
	}
}
