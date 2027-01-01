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

type countingEmergencyAttention struct {
	countingServiceAgentAttention
	emergencyCalls int
}

func (p *countingEmergencyAttention) EmergencySignInAttention(_ context.Context, product string) ([]map[string]any, error) {
	p.emergencyCalls++
	return []map[string]any{{"id": "emergency:1", "reason": "EMERGENCY_SIGN_IN", "product": product}}, nil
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

func TestEmergencyAttentionUsesExistingProviderOnlyOnAttentionQuery(t *testing.T) {
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "P", Visibility: "shared"}}
	s := New(&memoryStore{st})
	provider := &countingEmergencyAttention{}
	s.ConfigureServiceAgentAttention(provider)
	if _, err := s.State(context.Background()); err != nil {
		t.Fatal(err)
	}
	if provider.calls != 0 || provider.emergencyCalls != 0 {
		t.Fatal("attention provider called outside attention query")
	}
	value, err := s.Query(context.Background(), "list_attention", "p")
	if err != nil {
		t.Fatal(err)
	}
	items := value.([]map[string]any)
	if provider.calls != 1 || provider.emergencyCalls != 1 || len(items) != 2 || items[0]["reason"] != "SERVICE_AGENT_STOPPED" || items[1]["reason"] != "EMERGENCY_SIGN_IN" {
		t.Fatalf("provider calls=%d/%d items=%v", provider.calls, provider.emergencyCalls, items)
	}
}
