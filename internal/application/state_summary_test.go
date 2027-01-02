package application

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"releasecontrol/internal/domain"
)

// summaryStore serves metadata only: a full Read panics through pageStore.
type summaryStore struct {
	pageStore
	features int
	lost     bool
}

func (s *summaryStore) ReadStateMetadata(_ context.Context, q domain.StateMetadataRequest) (domain.StateMetadata, error) {
	if q.Collection == "products" {
		return domain.StateMetadata{Items: []domain.StateCard{{ID: "p", Name: "p"}}}, nil
	}
	if s.lost && q.AfterID != "" {
		return domain.StateMetadata{}, domain.ErrReadScopeNotFound
	}
	out := domain.StateMetadata{Product: &domain.StateCard{ID: "p"}}
	for i := 0; i < s.features && len(out.Items) < q.Limit; i++ {
		if id := fmt.Sprintf("f%05d", i); id > q.AfterID {
			out.Items = append(out.Items, domain.StateCard{ID: id, ProductID: "p", Title: "T", RecordedStatus: "completed"})
		}
	}
	return out, nil
}

func TestStateSummaryLimitAndConcurrentChange(t *testing.T) {
	for _, extra := range []int{0, 1} {
		got, err := New(&summaryStore{features: domain.MaxStateSummaryFeatures + extra}).StateSummary(context.Background())
		if err != nil || len(got.Features) != domain.MaxStateSummaryFeatures || got.Truncated != (extra == 1) {
			t.Fatalf("extra=%d: %d features, truncated=%v, %v", extra, len(got.Features), got.Truncated, err)
		}
	}
	if _, err := New(&summaryStore{features: 200, lost: true}).StateSummary(context.Background()); !errors.Is(err, ErrConflict) {
		t.Fatalf("a record lost between pages must ask for a retry: %v", err)
	}
}
