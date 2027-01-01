package application_test

import (
	"context"
	"fmt"
	"path/filepath"
	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"slices"
	"strings"
	"testing"
)

func TestUIStateFeatureScopeAndHistoryBudget(t *testing.T) {
	ctx := context.Background()
	store, e := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "ui.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	e = store.Update(ctx, func(s *domain.State) error {
		s.Products = append(s.Products, domain.Product{Meta: domain.Meta{ID: "a"}, Name: "A"}, domain.Product{Meta: domain.Meta{ID: "b"}, Name: "B"})
		s.Features = append(s.Features, domain.Feature{Meta: domain.Meta{ID: "f", ProductID: "b"}, Title: "Feature", Status: "active"})
		for i := 0; i < 120; i++ {
			s.Memories = append(s.Memories, domain.Memory{Meta: domain.Meta{ID: fmtID(i), ProductID: "b", FeatureID: "f"}, Kind: "progress", Body: "evidence"})
		}
		s.RuntimeObservations = append(s.RuntimeObservations, domain.RuntimeObservation{Meta: domain.Meta{ID: "raw", ProductID: "b"}})
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	out, e := application.New(store).UIState(ctx, "a", "f")
	if e != nil {
		t.Fatal(e)
	}
	if out.Projection.ProductID != "b" || len(out.Memories) != 100 || len(out.RuntimeObservations) != 0 || len(out.Features) != 1 || len(out.Products) != 2 {
		t.Fatalf("bad projection: scope=%s memories=%d raw=%d", out.Projection.ProductID, len(out.Memories), len(out.RuntimeObservations))
	}
	if len(out.Projection.Truncated) != 1 || out.Projection.Truncated[0] != "memories:progress" {
		t.Fatal("history truncation not disclosed")
	}
	full, e := store.Read(ctx)
	if e != nil || len(full.Memories) != 120 || len(full.RuntimeObservations) != 1 {
		t.Fatal("projection changed source data")
	}
}
func fmtID(i int) string { return fmt.Sprintf("m%03d", i) }

func TestUIStateGateResultWithTruncatedFindings(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		large      bool
	}{
		{name: "old open finding dropped", want: "unknown", large: true},
		{name: "complete findings", want: "passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "ui.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			err = store.Update(ctx, func(st *domain.State) error {
				st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "p"}, Name: "Product"})
				st.Gates = append(st.Gates, domain.Gate{Meta: domain.Meta{ID: "g", ProductID: "p"}, Title: "Gate", Result: "pending"})
				st.Checks = append(st.Checks, domain.Check{Meta: domain.Meta{ID: "c", ProductID: "p"}, GateID: "g", Title: "Check"})
				st.Results = append(st.Results, domain.CheckResult{Meta: domain.Meta{ID: "r", ProductID: "p"}, CheckID: "c", Result: "passed"})
				if tc.large {
					st.Findings = append(st.Findings,
						domain.Finding{Meta: domain.Meta{ID: "old", ProductID: "p"}, Status: "open", GateIDs: []string{"g"}, Body: strings.Repeat("o", 4<<20)},
						domain.Finding{Meta: domain.Meta{ID: "new", ProductID: "p"}, Status: "resolved", Body: strings.Repeat("n", 4<<20)},
					)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			out, err := application.New(store).UIState(ctx, "p", "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.large && (!slices.Contains(out.Projection.Truncated, "findings") || len(out.Findings) != 1 || out.Findings[0].ID != "new") {
				t.Fatalf("old finding was not dropped: truncated=%v findings=%v", out.Projection.Truncated, out.Findings)
			}
			if len(out.Gates) != 1 || out.Gates[0].Result != tc.want {
				t.Fatalf("gate result = %v, want %s", out.Gates, tc.want)
			}
		})
	}
}
