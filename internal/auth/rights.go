package auth

import (
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// builtinPersonID is the sole shape rule for pre-provider identities.
func builtinPersonID(id string) bool {
	return id == "human/admin" || strings.HasPrefix(id, "human/") && utf8.RuneCountInString(strings.TrimPrefix(id, "human/")) == 8
}

func (m *Manager) linkedAccount(st *authState, person string) string {
	if m.config.Mode != "oidc" {
		return ""
	}
	for account, link := range st.Links {
		if link.Person == person {
			return account
		}
	}
	return ""
}

// resolvePerson is the only source of effective person identity and facts.
// The pointer leaves both persisted user records untouched.
func (m *Manager) resolvePerson(st *authState, id string) (userRecord, string) {
	if id == EmergencyAdminID {
		return userRecord{}, "owner_no_access"
	}
	if m.config.Mode == "builtin" && id == "human/admin" {
		return userRecord{ID: id, Role: "admin", Products: []string{"*"}, ProductsAssigned: true, Permissions: []string{"read", "write", "deploy", "admin"}}, ""
	}
	if m.config.Mode == "oidc" {
		accountID := ""
		personID := id
		if !builtinPersonID(id) {
			if link, ok := st.Links[id]; ok {
				accountID, personID = id, link.Person
			}
		} else {
			accountID = m.linkedAccount(st, id)
		}
		if accountID != "" {
			account, aok := st.Users[accountID]
			person, pok := st.Users[personID]
			if !aok || !pok {
				return userRecord{}, "owner_no_access"
			}
			effective := account
			effective.ID = personID
			effective.FormerIDs = []string{accountID}
			if person.DisabledAt != nil {
				effective.DisabledAt = person.DisabledAt
			}
			if person.IdleSince != nil && (effective.IdleSince == nil || person.IdleSince.After(*effective.IdleSince)) {
				effective.IdleSince = person.IdleSince
			}
			if person.ProductsAssigned {
				effective.Products, effective.ProductsAssigned = person.Products, true
			}
			effective.Products = m.effectiveProducts(effective)
			return effective, ""
		}
	}
	u, ok := st.Users[id]
	if !ok {
		return userRecord{}, "owner_no_access"
	}
	if m.config.Mode == "oidc" && builtinPersonID(id) || m.config.Mode == "builtin" && !builtinPersonID(id) {
		u.Role = "member"
		u.Permissions = removeString(u.Permissions, "admin")
	}
	if m.config.Mode == "builtin" && !builtinPersonID(id) && !u.ProductsAssigned && len(u.Products) == 0 {
		u.Products = m.config.Products
	}
	u.Products = m.effectiveProducts(u)
	return u, ""
}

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
	u, reason := m.resolvePerson(st, id)
	if reason != "" {
		return userRecord{}, reason
	}
	if u.DisabledAt != nil {
		return userRecord{}, "owner_disabled"
	}
	if u.NoAccessAt != nil {
		return userRecord{}, "owner_no_access"
	}
	return u, ""
}

func (m *Manager) livingOwner(st *authState, id string) bool {
	if id == EmergencyAdminID {
		return false
	}
	if m.config.Mode != "oidc" {
		_, reason := m.personRights(st, id)
		return reason == ""
	}
	u, reason := m.personRights(st, id)
	if deadline := m.ownerDeadline(u); deadline != nil && !m.now().Before(*deadline) {
		return false
	}
	return reason == "" && u.LastSignIn != nil && (!builtinPersonID(id) || m.linkedAccount(st, id) != "")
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
	if a.Service {
		// The builtin administrator is virtual: its stored record may be disabled.
		if stored, ok := st.Users[a.Owner]; ok && stored.DisabledAt != nil {
			return Principal{}, "owner_disabled"
		}
		// An unlinked person has no account that could answer for the agent.
		if m.config.Mode == "oidc" && !m.livingOwner(st, a.Owner) {
			return Principal{}, "owner_no_access"
		}
	}
	p := Principal{ID: a.Info.ID, Owner: u.ID, Kind: "agent", Service: a.Service, Role: "member", Products: intersection(a.Info.Products, u.Products), Permissions: intersection(a.Info.Permissions, u.Permissions), FormerIDs: u.FormerIDs}
	if u.Role != "admin" || a.Service {
		p.Permissions = removeString(p.Permissions, "admin")
	}
	if deadline != nil {
		window := *m.config.OwnerMaxIdle / 4
		if window > 7*24*time.Hour {
			window = 7 * 24 * time.Hour
		}
		if !now.Before(deadline.Add(-window)) {
			link := m.config.PublicURL + "/auth/login"
			who := "the person who connected this agent"
			if a.Service {
				who = "the responsible person"
			}
			p.AgentAccessWarning = &AgentAccessWarning{StopsAt: *deadline, Owner: u.ID, SignInURL: link, Message: fmt.Sprintf("This agent and all other agents of the same person stop at %s. Ask %s to open %s and sign in before that.", deadline.Format(time.RFC3339), who, link)}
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
	if s.PersonID == EmergencyAdminID {
		if m.config.Mode != "oidc" || m.config.EmergencyToken == "" || s.EmergencyMAC == "" || !equal(s.EmergencyMAC, m.mac("emergency-session", m.config.EmergencyToken)) {
			return Principal{}
		}
		return Principal{ID: EmergencyAdminID, Owner: EmergencyAdminID, Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "write", "deploy", "admin"}}
	}
	if m.config.Mode == "oidc" && builtinPersonID(s.PersonID) || m.config.Mode == "builtin" && !builtinPersonID(s.PersonID) {
		return Principal{}
	}
	u, reason := m.personRights(st, s.PersonID)
	if reason != "" {
		return Principal{}
	}
	p := Principal{ID: u.ID, Owner: u.ID, Kind: "human", Role: u.Role, Products: u.Products, Permissions: u.Permissions, FormerIDs: u.FormerIDs}
	if s.KeyID != "" {
		a, ok := st.Agents[s.KeyID]
		owner, _ := m.resolvePerson(st, a.Owner)
		if !ok || a.Service || a.Info.RevokedAt != nil || !a.Info.SignIn || owner.ID != u.ID {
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
