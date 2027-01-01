package auth

import (
	"context"
	"fmt"
	"time"
)

var serviceStopWords = map[string]string{
	"owner_disabled":         "the responsible person is disabled",
	"owner_no_access":        "the responsible person has no access",
	"owner_sign_in_required": "the responsible person must sign in",
}

// stoppedAt is when agents of this person stopped for the given reason, or nil
// when the record does not say, as after an unlink.
func (m *Manager) stoppedAt(owner userRecord, reason string) *time.Time {
	switch reason {
	case "owner_disabled":
		return owner.DisabledAt
	case "owner_no_access":
		return owner.NoAccessAt
	case "owner_sign_in_required":
		return m.ownerDeadline(owner)
	}
	return nil
}

// ServiceAgentAttention is evaluated only by the product attention query. It
// reads current person rights so an administrator's personal key can receive
// the same warning as that administrator's browser session.
func (m *Manager) ServiceAgentAttention(ctx context.Context, product string) ([]map[string]any, error) {
	items := []map[string]any{}
	if m == nil || m.config.Mode != "oidc" || product == "" {
		return items, nil
	}
	caller, ok := FromContext(ctx)
	if !ok || caller.Kind != "human" && caller.Kind != "agent" || caller.Service || !intersects(caller.Products, []string{"*", product}) {
		return items, nil
	}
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
		if reason != "" || person.ID != caller.Owner && caller.Kind == "agent" || person.Role != "admin" || !intersects(person.Permissions, []string{"admin"}) {
			return nil
		}
		now := m.now()
		for _, a := range st.Agents {
			if !a.Service || a.Info.RevokedAt != nil || !intersects(a.Info.Products, []string{"*", product}) {
				continue
			}
			_, stopped := m.agentPrincipal(st, a, now)
			owner, _ := m.resolvePerson(st, a.Owner)
			var stopAt *time.Time
			why, reasonCode := stopped, "SERVICE_AGENT_STOPPED"
			if stopped == "" {
				stopAt = m.ownerDeadline(owner)
				if stopAt == nil {
					continue
				}
				window := *m.config.OwnerMaxIdle / 4
				if window > 7*24*time.Hour {
					window = 7 * 24 * time.Hour
				}
				if now.Before(stopAt.Add(-window)) {
					continue
				}
				why, reasonCode = "owner_sign_in_required", "SERVICE_AGENT_STOPS_SOON"
			} else {
				stopAt = m.stoppedAt(owner, stopped)
			}
			responsible := owner.ID
			if responsible == "" {
				responsible = a.Owner
			}
			when := ""
			if stopAt != nil {
				when = " on " + stopAt.UTC().Format("2006-01-02 15:04 UTC")
			}
			state := "stopped" + when + ": "
			if stopped == "" {
				state = "stops" + when + ": "
			}
			detail := fmt.Sprintf("Service agent %q (%s) %s%s (%s).", a.Info.Name, a.Purpose, state, serviceStopWords[why], responsible)
			item := map[string]any{
				"id": a.Info.ID, "reason": reasonCode, "name": a.Info.Name,
				"purpose": a.Purpose, "responsible": responsible, "why": why,
				"detail":           detail,
				"suggested_action": "Hand over this service agent to a living person or revoke access.",
			}
			if stopAt != nil {
				item["stops_at"] = stopAt.UTC().Format(time.RFC3339)
			}
			items = append(items, item)
		}
		return nil
	})
	return items, err
}
