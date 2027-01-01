package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// EmergencySignInAttention follows the service-agent attention caller boundary.
func (m *Manager) EmergencySignInAttention(ctx context.Context, product string) ([]map[string]any, error) {
	items := []map[string]any{}
	if m == nil || m.config.Mode != "oidc" || product == "" {
		return items, nil
	}
	caller, ok := FromContext(ctx)
	if !ok || caller.Service || IsEmergencySession(caller) || caller.Kind != "human" && caller.Kind != "agent" || !intersects(caller.Products, []string{"*", product}) {
		return items, nil
	}
	allowed := false
	err := m.store.update(ctx, func(st *authState) error {
		personID := caller.ID
		if caller.Kind == "agent" {
			a, found := st.Agents[caller.ID]
			if !found || a.Service || a.Info.RevokedAt != nil {
				return nil
			}
			owner, reason := m.resolvePerson(st, a.Owner)
			if reason != "" || owner.ID != caller.Owner {
				return nil
			}
			personID = a.Owner
		}
		person, reason := m.personRights(st, personID)
		allowed = reason == "" && (caller.Kind == "human" || person.ID == caller.Owner) && person.Role == "admin" && intersects(person.Permissions, []string{"admin"})
		return nil
	})
	if err != nil || !allowed {
		return items, err
	}
	rows, err := m.store.recentEmergencySignIns(ctx, m.now().Add(-7*24*time.Hour))
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		var detail struct {
			SessionEnd string `json:"session_end"`
		}
		if json.Unmarshal(row.Details, &detail) != nil {
			continue
		}
		items = append(items, map[string]any{
			"id":          fmt.Sprintf("emergency-sign-in-%d", row.ID),
			"reason":      "EMERGENCY_SIGN_IN",
			"at":          row.At.UTC().Format(time.RFC3339),
			"session_end": detail.SessionEnd,
			"detail":      "An emergency administrator signed in.",
		})
	}
	return items, nil
}
