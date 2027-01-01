package auth

import (
	"errors"
	"net/http"
	"strconv"
)

var previewOnly = errors.New("preview only")

func (m *Manager) currentPeopleAdmin(st *authState, r *http.Request, expected Principal) (Principal, string) {
	current := m.currentSessionPrincipal(st, r)
	if current.ID == "" || current.ID != expected.ID || !m.peopleAdmin(current) {
		return Principal{}, "stale_administrator"
	}
	return current, ""
}

func (m *Manager) linkPerson(w http.ResponseWriter, r *http.Request, p Principal) {
	if m.config.Mode != "oidc" {
		m.fail(w, 404, "builtin_mode")
		return
	}
	if !method(w, r, "POST", m.Mode()) {
		return
	}
	if p.Kind != "human" {
		m.fail(w, 403, "agent_key")
		return
	}
	if !m.peopleAdmin(p) {
		m.fail(w, 403, "not_administrator")
		return
	}
	var q struct {
		Account string `json:"account"`
		Person  string `json:"person"`
		Preview bool   `json:"preview"`
	}
	if !decodeJSON(w, r, &q, m.Mode()) {
		return
	}
	var result map[string]any
	code := ""
	err := m.store.update(r.Context(), func(st *authState) error {
		current, c := m.currentPeopleAdmin(st, r, p)
		if c != "" {
			code = c
			return nil
		}
		if q.Account == EmergencyAdminID || q.Person == EmergencyAdminID {
			code = "emergency_identity"
			return nil
		}
		if q.Account == q.Person {
			code = "same_account_and_person"
			return nil
		}
		if builtinPersonID(q.Account) {
			code = "account_is_builtin"
			return nil
		}
		if !builtinPersonID(q.Person) {
			code = "person_is_account"
			return nil
		}
		account, ok := st.Users[q.Account]
		if !ok {
			code = "account_unknown"
			return nil
		}
		if account.LastSignIn == nil {
			code = "account_never_signed_in"
			return nil
		}
		if account.DisabledAt != nil {
			code = "account_disabled"
			return nil
		}
		if account.NoAccessAt != nil {
			code = "account_no_access"
			return nil
		}
		if _, ok := st.Links[q.Account]; ok {
			code = "account_already_linked"
			return nil
		}
		person, ok := st.Users[q.Person]
		if !ok && q.Person != "human/admin" {
			code = "person_unknown"
			return nil
		}
		if m.linkedAccount(st, q.Person) != "" {
			code = "person_already_linked"
			return nil
		}
		if q.Person == "human/admin" && (account.Role != "admin" || !intersects(account.Permissions, []string{"admin"})) {
			code = "administrator_account_required"
			return nil
		}
		if q.Account == currentSessionAccount(st, r) && person.DisabledAt != nil {
			code = "cannot_link_self_to_disabled"
			return nil
		}
		if !covers(current.Products, m.effectiveProducts(account)) || ok && !covers(current.Products, m.effectiveProducts(person)) {
			code = "outside_your_products"
			return nil
		}
		if !ok {
			// Without an idle start, keys left after an unlink would have no limit.
			now := m.now()
			person = userRecord{ID: q.Person, Role: "member", ProductsAssigned: false, CreatedAt: now, IdleSince: &now}
		}
		link := linkRecord{Person: q.Person, By: current.ID, At: m.now()}
		if !ok {
			st.Users[q.Person] = person
		}
		st.Links[q.Account] = link
		if q.Preview {
			result = m.linkPreview(st, q.Account, q.Person)
			return previewOnly
		}
		st.Version = max(st.Version, 3) // never lower a record that already has service agents
		result = m.linkPreview(st, q.Account, q.Person)
		return st.appendChange(link.At, current.ID, "link", map[string]any{"account": q.Account, "person": q.Person})
	})
	if err != nil && !errors.Is(err, previewOnly) {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if code != "" {
		m.fail(w, linkStatus(code), code)
		return
	}
	if q.Preview {
		m.addPrivateProductCounts(r, result, q.Person, q.Account)
	}
	jsonResponse(w, 200, result)
}

func currentSessionAccount(st *authState, r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return st.Sessions[hash(c.Value)].PersonID
}

func linkStatus(code string) int {
	switch code {
	case "account_unknown", "person_unknown":
		return 404
	case "same_account_and_person", "account_is_builtin", "person_is_account", "account_never_signed_in":
		return 400
	case "not_administrator", "stale_administrator", "cannot_link_self_to_disabled", "outside_your_products", "administrator_account_required", "account_no_access", "account_disabled", "emergency_identity":
		return 403
	default:
		return 409
	}
}

func (m *Manager) linkPreview(st *authState, accountID, personID string) map[string]any {
	account := st.Users[accountID]
	person := st.Users[personID]
	effective, _ := m.resolvePerson(st, accountID)
	agents := []map[string]any{}
	for _, a := range st.Agents {
		if a.Owner != accountID && a.Owner != personID {
			continue
		}
		from := "account"
		if a.Owner == personID {
			from = "person"
		}
		status := "active"
		if a.Info.RevokedAt != nil {
			status = "revoked"
		} else if _, reason := m.agentPrincipal(st, a, m.now()); reason != "" {
			status = reason
		}
		agents = append(agents, map[string]any{"id": a.Info.ID, "name": a.Info.Name, "from": from, "status": status})
	}
	return map[string]any{
		"person":  map[string]any{"id": personID, "name": person.Name},
		"account": map[string]any{"id": accountID, "name": account.Name, "email": account.Email},
		"role":    effective.Role, "products": effective.Products, "permissions": effective.Permissions,
		"disabled": effective.DisabledAt != nil, "agents": agents,
		"private_products": map[string]any{"person": nil, "account": nil},
	}
}

func (m *Manager) addPrivateProductCounts(r *http.Request, result map[string]any, person, account string) {
	if m.privateProductCounter == nil {
		return
	}
	counts := result["private_products"].(map[string]any)
	if n, err := m.privateProductCounter(r.Context(), person); err == nil {
		counts["person"] = n
	}
	if n, err := m.privateProductCounter(r.Context(), account); err == nil {
		counts["account"] = n
	}
}

func (m *Manager) unlinkPerson(w http.ResponseWriter, r *http.Request, p Principal) {
	if m.config.Mode != "oidc" {
		m.fail(w, 404, "builtin_mode")
		return
	}
	if !method(w, r, "POST", m.Mode()) {
		return
	}
	if p.Kind != "human" {
		m.fail(w, 403, "agent_key")
		return
	}
	if !m.peopleAdmin(p) {
		m.fail(w, 403, "not_administrator")
		return
	}
	var q struct {
		Account string `json:"account"`
		Disable bool   `json:"disable"`
	}
	if !decodeJSON(w, r, &q, m.Mode()) {
		return
	}
	code := ""
	err := m.store.update(r.Context(), func(st *authState) error {
		current, c := m.currentPeopleAdmin(st, r, p)
		if c != "" {
			code = c
			return nil
		}
		link, ok := st.Links[q.Account]
		if !ok {
			code = "account_not_linked"
			return nil
		}
		account, aok := st.Users[q.Account]
		person, pok := st.Users[link.Person]
		if !aok || !pok {
			code = "link_incomplete"
			return nil
		}
		effective, _ := m.resolvePerson(st, q.Account)
		// The account returns to its own Products. Only its owner may take back
		// what this administrator could not grant: they had it before the link.
		if !covers(current.Products, effective.Products) || q.Account != currentSessionAccount(st, r) && !covers(current.Products, m.effectiveProducts(account)) {
			code = "outside_your_products"
			return nil
		}
		if q.Disable && !covers(current.Products, m.effectiveProducts(person)) {
			code = "outside_your_products"
			return nil
		}
		if person.DisabledAt != nil {
			account.DisabledAt = person.DisabledAt
		}
		st.Users[q.Account] = account
		delete(st.Links, q.Account)
		// Service agents answer to the person. One approved for the account
		// before the link was shown under the person too, and stays there.
		for id, a := range st.Agents {
			if a.Service && a.Owner == q.Account {
				a.Owner = link.Person
				st.Agents[id] = a
			}
		}
		for key, d := range st.Devices {
			if d.Service && d.Owner == q.Account {
				d.Owner = link.Person
				st.Devices[key] = d
			}
		}
		details := map[string]any{"account": q.Account, "person": link.Person}
		// In one step: after an administrator unlinks their own account they may
		// no longer have the rights to disable the person.
		if q.Disable {
			if person.DisabledAt == nil {
				now := m.now()
				person.DisabledAt = &now
				st.Users[link.Person] = person
			}
			details["disabled"] = true
		}
		return st.appendChange(m.now(), current.ID, "unlink", details)
	})
	if err != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if code != "" {
		m.fail(w, linkStatus(code), code)
		return
	}
	jsonResponse(w, 200, map[string]bool{"ok": true})
}

func (m *Manager) transferAgent(w http.ResponseWriter, r *http.Request, p Principal) {
	if m.config.Mode != "oidc" {
		m.fail(w, 404, "builtin_mode")
		return
	}
	if !method(w, r, "POST", m.Mode()) {
		return
	}
	if p.Kind != "human" {
		m.fail(w, 403, "agent_key")
		return
	}
	if !m.peopleAdmin(p) {
		m.fail(w, 403, "not_administrator")
		return
	}
	var q struct {
		ID      string `json:"id"`
		To      string `json:"to"`
		Preview bool   `json:"preview"`
	}
	if !decodeJSON(w, r, &q, m.Mode()) {
		return
	}
	code := ""
	var result map[string]any
	serviceTransfer := false
	err := m.store.update(r.Context(), func(st *authState) error {
		current, c := m.currentPeopleAdmin(st, r, p)
		if c != "" {
			code = c
			return nil
		}
		a, ok := st.Agents[q.ID]
		if !ok {
			code = "agent_not_found"
			return nil
		}
		if a.Info.RevokedAt != nil {
			code = "agent_revoked"
			return nil
		}
		serviceTransfer = a.Service
		if !a.Service && m.livingOwner(st, a.Owner) {
			code = "owner_is_living"
			return nil
		}
		if !m.livingOwner(st, q.To) {
			code = "target_not_living"
			return nil
		}
		to, _ := m.personRights(st, q.To)
		if owner, _ := m.resolvePerson(st, a.Owner); a.Service && owner.ID == to.ID {
			code = "same_person"
			return nil
		}
		products := intersection(a.Info.Products, to.Products)
		permissions := intersection(a.Info.Permissions, to.Permissions)
		if to.Role != "admin" || a.Service {
			permissions = removeString(permissions, "admin")
		}
		if len(products) == 0 || len(permissions) == 0 {
			code = "empty_intersection"
			return nil
		}
		if !covers(current.Products, products) {
			code = "outside_your_products"
			return nil
		}
		result = map[string]any{"id": q.ID, "from": a.Owner, "to": to.ID, "products": products, "permissions": permissions}
		if q.Preview {
			return previewOnly
		}
		a.Owner, a.Info.Products, a.Info.Permissions, a.Info.SignIn = to.ID, products, permissions, false
		st.Agents[q.ID] = a
		for key, s := range st.Sessions {
			if s.KeyID == q.ID {
				delete(st.Sessions, key)
			}
		}
		return st.appendChange(m.now(), current.ID, "transfer", result)
	})
	if err != nil && !errors.Is(err, previewOnly) {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if code != "" {
		m.fail(w, transferStatus(code), code)
		return
	}
	if serviceTransfer {
		result["private_products"] = nil
	}
	if serviceTransfer && m.privateProductCounter != nil {
		// The counter uses agent membership for service agents and exact ownership
		// for people. It is read outside the private-auth transaction.
		count, err := m.privateProductCounter(r.Context(), q.ID)
		if err == nil {
			result["private_products"] = count
		}
	}
	jsonResponse(w, 200, result)
}

func transferStatus(code string) int {
	switch code {
	case "agent_not_found":
		return 404
	case "not_administrator", "stale_administrator", "outside_your_products":
		return 403
	default:
		return 409
	}
}

func (m *Manager) changes(w http.ResponseWriter, r *http.Request, p Principal) {
	if m.config.Mode != "oidc" {
		m.fail(w, 404, "builtin_mode")
		return
	}
	if !method(w, r, "GET", m.Mode()) {
		return
	}
	if p.Kind != "human" {
		m.fail(w, 403, "agent_key")
		return
	}
	if !m.peopleAdmin(p) {
		m.fail(w, 403, "not_administrator")
		return
	}
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		var err error
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			m.fail(w, 400, "invalid_before")
			return
		}
	}
	code := ""
	if err := m.store.update(r.Context(), func(st *authState) error { _, code = m.currentPeopleAdmin(st, r, p); return nil }); err != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if code != "" {
		m.fail(w, 403, code)
		return
	}
	rows, err := m.store.listChanges(r.Context(), before)
	if err != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	jsonResponse(w, 200, map[string]any{"changes": rows})
}
