package auth

import (
	"fmt"
	"net/http"
	"time"
)

func (m *Manager) currentSessionPrincipal(st *authState, r *http.Request) Principal {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return Principal{}
	}
	s, ok := st.Sessions[hash(cookie.Value)]
	if !ok || !m.now().Before(s.Expires) {
		return Principal{}
	}
	return m.sessionPrincipal(st, s)
}

// personRights is the one current-rights rule for both protected modes.
// A builtin bootstrap administrator is virtual and intentionally has no row.
func (m *Manager) personRights(st *authState, id string) (userRecord, string) {
	if m.config.Mode == "builtin" && id == "human/admin" {
		return userRecord{ID: id, Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "write", "deploy", "admin"}}, ""
	}
	u, ok := st.Users[id]
	if !ok {
		return userRecord{}, "owner_no_access"
	}
	if u.DisabledAt != nil {
		return userRecord{}, "owner_disabled"
	}
	if u.NoAccessAt != nil {
		return userRecord{}, "owner_no_access"
	}
	u.Products = m.effectiveProducts(u)
	return u, ""
}

// effectiveProducts never opens anything because a list is empty: the configured
// default is only for an OIDC person whom nobody has given a list yet.
func (m *Manager) effectiveProducts(u userRecord) []string {
	if m.config.Mode == "oidc" && !u.ProductsAssigned && len(u.Products) == 0 {
		return m.config.Products
	}
	if u.Products == nil {
		return []string{}
	}
	return u.Products
}

func (m *Manager) ownerDeadline(u userRecord) *time.Time {
	if m.config.Mode != "oidc" || m.config.OwnerMaxIdle == nil || *m.config.OwnerMaxIdle == 0 {
		return nil
	}
	base := u.LastSignIn
	if u.IdleSince != nil && (base == nil || u.IdleSince.After(*base)) {
		base = u.IdleSince
	}
	if base == nil {
		return nil
	}
	d := base.Add(*m.config.OwnerMaxIdle)
	return &d
}

func (m *Manager) agentPrincipal(st *authState, a agentRecord, now time.Time) (Principal, string) {
	u, reason := m.personRights(st, a.Owner)
	if reason != "" {
		return Principal{}, reason
	}
	deadline := m.ownerDeadline(u)
	if deadline != nil && !now.Before(*deadline) {
		return Principal{}, "owner_sign_in_required"
	}
	p := Principal{ID: a.Info.ID, Owner: a.Owner, Kind: "agent", Role: "member", Products: intersection(a.Info.Products, u.Products), Permissions: intersection(a.Info.Permissions, u.Permissions)}
	if u.Role != "admin" {
		p.Permissions = removeString(p.Permissions, "admin")
	}
	if deadline != nil {
		window := *m.config.OwnerMaxIdle / 4
		if window > 7*24*time.Hour {
			window = 7 * 24 * time.Hour
		}
		if !now.Before(deadline.Add(-window)) {
			link := m.config.PublicURL + "/auth/login"
			p.AgentAccessWarning = &AgentAccessWarning{StopsAt: *deadline, Owner: a.Owner, SignInURL: link, Message: fmt.Sprintf("This agent and all other agents of the same person stop at %s. Ask the person who connected this agent to open %s and sign in before that.", deadline.Format(time.RFC3339), link)}
		}
	}
	return p, ""
}

func removeString(items []string, target string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item != target {
			out = append(out, item)
		}
	}
	return out
}

func (m *Manager) sessionPrincipal(st *authState, s session) Principal {
	u, reason := m.personRights(st, s.PersonID)
	if reason != "" {
		return Principal{}
	}
	p := Principal{ID: u.ID, Owner: u.ID, Kind: "human", Role: u.Role, Products: u.Products, Permissions: u.Permissions}
	if s.KeyID != "" {
		a, ok := st.Agents[s.KeyID]
		if !ok || a.Info.RevokedAt != nil || !a.Info.SignIn || a.Owner != u.ID {
			return Principal{}
		}
		p.Products = intersection(a.Info.Products, u.Products)
		p.Permissions = intersection(a.Info.Permissions, u.Permissions)
		p.Role = "member"
		if u.Role == "admin" && intersects(a.Info.Permissions, []string{"admin"}) && isAdmin(p) {
			p.Role = "admin"
		}
	}
	if u.Role != "admin" {
		p.Permissions = removeString(p.Permissions, "admin")
		p.Role = "member"
	}
	return p
}
