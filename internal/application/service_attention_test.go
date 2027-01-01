package application

import (
	"context"
	"testing"

	"releasecontrol/internal/domain"
)

type countingServiceAgentAttention struct{ calls int }

func (p *countingServiceAgentAttention) ServiceAgentAttention(_ context.Context, product string) ([]map[string]any, error) {
	p.calls++
	return []map[string]any{{"id": "agent/service", "reason": "SERVICE_AGENT_STOPPED", "product": product}}, nil
}

func TestServiceAgentAttentionOnlyOnAttentionQuery(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P", Visibility: "shared"}}
	s := New(&memoryStore{st})
	provider := &countingServiceAgentAttention{}
	s.ConfigureServiceAgentAttention(provider)
	if _, err := s.State(context.Background()); err != nil {
		t.Fatal(err)
	}
	if provider.calls != 0 {
		t.Fatalf("attention provider called outside attention query: %d", provider.calls)
	}
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	items := value.([]map[string]any)
	if provider.calls != 1 || len(items) != 1 || items[0]["reason"] != "SERVICE_AGENT_STOPPED" {
		t.Fatalf("attention seam calls=%d items=%v", provider.calls, items)
	}
}
