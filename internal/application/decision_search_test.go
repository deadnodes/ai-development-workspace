package application

import (
	"context"
	"encoding/json"
	"fmt"
	"releasecontrol/internal/domain"
	"strings"
	"testing"
	"time"
)

type decisionSearchStore struct {
	retrievalOnlyStore
	state domain.State
	cards []domain.ContextCard
}

func (s *decisionSearchStore) View(_ context.Context, fn func(*domain.State) error) error {
	return fn(&s.state)
}
func (s *decisionSearchStore) SearchContext(_ context.Context, _ domain.ContextSearchRequest) (domain.ContextSearchResult, error) {
	items := s.cards
	if items == nil {
		items = []domain.ContextCard{}
	}
	return domain.ContextSearchResult{Items: items}, nil
}

func TestSearchContextDecisions(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P", Visibility: "shared"}, {Meta: domain.Meta{ID: "q"}, Name: "Q", Visibility: "private", Owner: "A"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Ingress"}, {Meta: domain.Meta{ID: "other", ProductID: "q"}, Title: "Other"}}
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "caddy", ProductID: "p", FeatureID: "f", Actor: "agent/test", CreatedAt: time.Now()}, Kind: "decision", Title: "Caddy на входе вместо nginx", Reason: "Автоматический сертификат обновляется без ручной работы"},
		{Meta: domain.Meta{ID: "foreign", ProductID: "q", FeatureID: "other"}, Kind: "decision", Title: "Redis decision"}}
	s := New(&decisionSearchStore{state: st})
	for _, q := range []string{"почему не nginx", "why caddy", "сертификат"} {
		out, e := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: q})
		if e != nil || len(out.Decisions) != 1 || out.Decisions[0].ID != "caddy" {
			t.Fatalf("%q: %+v %v", q, out, e)
		}
	}
	for _, q := range []string{"почему redis", "почему выбрали postgres", "why this decision"} {
		out, e := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: q})
		if e != nil || len(out.Decisions) != 0 || out.DecisionsNote != noDecisionNote {
			t.Fatalf("%q: %+v %v", q, out, e)
		}
	}
	out, e := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: "caddy postgres"})
	if e != nil || len(out.DecisionsMissingWords) != 1 || out.DecisionsMissingWords[0] != "postgres" {
		t.Fatalf("missing: %+v %v", out, e)
	}
	a, _ := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", FeatureID: "other", Query: "caddy"})
	b, _ := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", FeatureID: "unknown", Query: "caddy"})
	ba, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	if string(ba) != string(bb) {
		t.Fatalf("foreign feature differs from unknown: %s / %s", ba, bb)
	}
	limited := userCtx("C", "human", "", "member")
	_, e1 := s.SearchContext(limited, domain.ContextSearchRequest{ProductID: "q", Query: "redis"})
	_, e2 := s.SearchContext(limited, domain.ContextSearchRequest{ProductID: "unknown", Query: "redis"})
	if e1 == nil || e2 == nil || strings.ReplaceAll(e1.Error(), "q", "unknown") != e2.Error() {
		t.Fatalf("private/unknown errors differ: %v / %v", e1, e2)
	}
	owner, e := s.SearchContext(userCtx("A", "human", "", "member"), domain.ContextSearchRequest{ProductID: "q", Query: "redis"})
	if e != nil || len(owner.Decisions) != 1 || owner.Decisions[0].ID != "foreign" {
		t.Fatalf("owner: %+v %v", owner, e)
	}
	privateFeature, _ := s.SearchContext(limited, domain.ContextSearchRequest{ProductID: "p", FeatureID: "other", Query: "redis"})
	unknownFeature, _ := s.SearchContext(limited, domain.ContextSearchRequest{ProductID: "p", FeatureID: "unknown", Query: "redis"})
	pa, _ := json.Marshal(privateFeature)
	pu, _ := json.Marshal(unknownFeature)
	if string(pa) != string(pu) {
		t.Fatalf("feature leak: %s / %s", pa, pu)
	}
}

func TestSearchContextDecisionBounds(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: strings.Repeat("界", 200)}}
	for i := 0; i < 20; i++ {
		st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: fmt.Sprintf("d%02d", i), ProductID: "p", FeatureID: "f", CreatedAt: time.Unix(int64(i), 0)}, Kind: "decision", Title: "caddy " + strings.Repeat("界", 300), Body: strings.Repeat("русский text ", 100), Reason: strings.Repeat("certificate ", 100)})
	}
	cards := make([]domain.ContextCard, 20)
	for i := range cards {
		cards[i] = domain.ContextCard{ID: fmt.Sprintf("card%02d", i), ProductID: "p", Title: "Card", Snippet: strings.Repeat("x", 2200)}
	}
	s := New(&decisionSearchStore{state: st, cards: cards})
	out, e := s.SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: "caddy", Limit: 20})
	if e != nil {
		t.Fatal(e)
	}
	if out.DecisionsTotal != 20 || !out.DecisionsTruncated || len(out.Decisions) >= 10 || len(out.Decisions) == 0 {
		t.Fatalf("bounds: %d %d %t", out.DecisionsTotal, len(out.Decisions), out.DecisionsTruncated)
	}
	for _, d := range out.Decisions {
		if !d.TextTruncated || len([]rune(d.Body)) != 1000 || len([]rune(d.Reason)) != 600 || len([]rune(d.Title)) != 256 || len([]rune(d.FeatureTitle)) != 128 {
			t.Fatalf("text: %+v", d)
		}
	}
	if !strings.Contains(out.DecisionsNote, fmt.Sprintf("Showing %d of 20 matching decisions; use narrower words or feature_id.", len(out.Decisions))) || !strings.Contains(out.DecisionsNote, "Some text is cut; read the full text with get_context_excerpt and the decision id.") {
		t.Fatalf("note: %q", out.DecisionsNote)
	}
	data, _ := json.Marshal(out)
	if len(data) > ContextRetrievalMaxBytes {
		t.Fatalf("budget: %d", len(data))
	}
}

func TestSearchContextDecisionCountNote(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	for i := 0; i < 11; i++ {
		st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: fmt.Sprintf("d%02d", i), ProductID: "p"}, Kind: "decision", Title: "caddy"})
	}
	out, e := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: "caddy"})
	if e != nil || len(out.Decisions) != 10 || out.DecisionsNote != "Showing 10 of 11 matching decisions; use narrower words or feature_id." {
		t.Fatalf("note: %+v %v", out, e)
	}
}

func TestSearchContextDecisionExactKey(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "later", ProductID: "p"}, Kind: "decision", Title: "RCP-1234"}}
	out, err := New(&decisionSearchStore{state: st}).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: "RCP-123"})
	if err != nil || len(out.Decisions) != 0 || out.DecisionsNote != noDecisionNote {
		t.Fatalf("key prefix: %+v %v", out, err)
	}
}

type releasingDecisionStore struct {
	decisionSearchStore
	released bool
}

func (s *releasingDecisionStore) View(_ context.Context, fn func(*domain.State) error) error {
	err := fn(&s.state)
	if !s.released {
		s.state.Memories = nil
		s.state.Features = nil
		s.released = true
	}
	return err
}
func TestSearchContextDecisionCopiesSnapshot(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P"}}
	st.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "p"}, Title: "Gateway"}}
	st.Memories = []domain.Memory{{Meta: domain.Meta{ID: "d", ProductID: "p", FeatureID: "f"}, Kind: "decision", Title: "Caddy", Reason: "Automatic certificate"}}
	store := &releasingDecisionStore{decisionSearchStore: decisionSearchStore{state: st}}
	out, err := New(store).SearchContext(context.Background(), domain.ContextSearchRequest{ProductID: "p", Query: "certificate"})
	if err != nil || len(out.Decisions) != 1 || out.Decisions[0].FeatureTitle != "Gateway" || !store.released {
		t.Fatalf("snapshot copy: %+v %v", out, err)
	}
}
