package auth

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

func (m *Manager) peopleAdmin(p Principal) bool {
	if p.Kind != "human" {
		return false
	}
	if m.config.Mode == "builtin" {
		return isInstanceAdmin(p)
	}
	return p.Role == "admin" && intersects(p.Permissions, []string{"admin"})
}

func (m *Manager) peopleManage(w http.ResponseWriter, r *http.Request, p Principal) {
	if !m.peopleAdmin(p) {
		m.fail(w, 403, "admin_required")
		return
	}
	if r.URL.Path == "/auth/users" {
		if !method(w, r, "GET", m.Mode()) {
			return
		}
		users := []map[string]any{}
		err := m.store.update(r.Context(), func(st *authState) error {
			for _, u := range st.Users {
				products := m.effectiveProducts(u)
				row := map[string]any{"id": u.ID, "name": u.Name, "email": u.Email, "role": u.Role, "products": products, "products_assigned": m.config.Mode == "builtin" || u.ProductsAssigned, "permissions": u.Permissions, "created_at": u.CreatedAt, "disabled_at": u.DisabledAt, "last_sign_in": u.LastSignIn, "no_access_at": u.NoAccessAt, "confirmed": u.LastSignIn != nil}
				if d := m.ownerDeadline(u); d != nil {
					row["stops_at"] = d
				}
				users = append(users, row)
			}
			return nil
		})
		if err != nil {
			m.fail(w, 503, "authentication_unavailable")
			return
		}
		sort.Slice(users, func(i, j int) bool { return users[i]["id"].(string) < users[j]["id"].(string) })
		jsonResponse(w, 200, map[string]any{"users": users})
		return
	}
	if !method(w, r, "POST", m.Mode()) {
		return
	}
	var q struct {
		ID         string          `json:"id"`
		Products   json.RawMessage `json:"products"`
		UseDefault *bool           `json:"use_default"`
	}
	limit := int64(8192)
	if r.URL.Path == "/auth/users/products" {
		limit = 512 * 1024
	}
	if !decodeJSONLimit(w, r, &q, limit, m.Mode()) {
		return
	}
	if r.URL.Path != "/auth/users/products" && (q.Products != nil || q.UseDefault != nil) {
		m.fail(w, 400, "invalid_request")
		return
	}
	var products []string
	if r.URL.Path == "/auth/users/products" {
		provided := q.Products != nil && strings.TrimSpace(string(q.Products)) != "null"
		useDefault := q.UseDefault != nil && *q.UseDefault
		if provided == useDefault || (q.UseDefault != nil && !useDefault) || (useDefault && m.config.Mode != "oidc") {
			m.fail(w, 400, "invalid_request")
			return
		}
		if provided && (q.Products[0] != '[' || json.Unmarshal(q.Products, &products) != nil || !validProducts(products)) {
			m.fail(w, 400, "invalid_products")
			return
		}
	}
	found := false
	code := ""
	err := m.store.update(r.Context(), func(st *authState) error {
		current := m.currentSessionPrincipal(st, r)
		if current.ID != p.ID || !m.peopleAdmin(current) {
			code = "admin_required"
			return nil
		}
		if q.ID == current.ID {
			code = "cannot_change_self"
			return nil
		}
		u, ok := st.Users[q.ID]
		if !ok {
			return nil
		}
		found = true
		if !covers(current.Products, m.effectiveProducts(u)) {
			code = "outside_your_products"
			return nil
		}
		if r.URL.Path == "/auth/users/disable" {
			if u.DisabledAt == nil {
				now := m.now()
				u.DisabledAt = &now
			}
			for key, s := range st.Sessions {
				if s.PersonID == q.ID {
					delete(st.Sessions, key)
				}
			}
		} else if r.URL.Path == "/auth/users/enable" {
			u.DisabledAt = nil
		} else if r.URL.Path == "/auth/users/products" {
			want := products
			if q.UseDefault != nil && *q.UseDefault {
				want = m.config.Products
			}
			if !covers(current.Products, want) {
				code = "outside_your_products"
				return nil
			}
			if q.UseDefault != nil && *q.UseDefault {
				u.Products = []string{}
				u.ProductsAssigned = false
			} else {
				u.Products = unique(products)
				u.ProductsAssigned = true
			}
		} else {
			code = "invalid_request"
			return nil
		}
		st.Users[q.ID] = u
		return nil
	})
	if err != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if code != "" {
		status := 403
		if code == "cannot_change_self" {
			status = 400
		}
		m.fail(w, status, code)
		return
	}
	if !found {
		m.fail(w, 404, "user_not_found")
		return
	}
	jsonResponse(w, 200, map[string]bool{"ok": true})
}
func covers(own, want []string) bool { return len(want) == 0 || subset(want, own) }
func validProducts(products []string) bool {
	if len(products) > 200 {
		return false
	}
	for _, product := range products {
		if !utf8.ValidString(product) || utf8.RuneCountInString(product) == 0 || utf8.RuneCountInString(product) > 200 {
			return false
		}
		for _, r := range product {
			if unicode.IsSpace(r) || unicode.IsControl(r) {
				return false
			}
		}
	}
	return true
}

func (m *Manager) names(w http.ResponseWriter, r *http.Request, p Principal) {
	if !method(w, r, "POST", m.Mode()) || !human(w, p, m.Mode()) {
		return
	}
	var q struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSONLimit(w, r, &q, 65536, m.Mode()) {
		return
	}
	if len(q.IDs) < 1 || len(q.IDs) > 200 {
		m.fail(w, 400, "invalid_ids")
		return
	}
	names := map[string]any{}
	if err := m.store.update(r.Context(), func(st *authState) error {
		for _, id := range q.IDs {
			if strings.HasPrefix(id, "human/") {
				u, ok := st.Users[id]
				if ok && u.Name != "" {
					names[id] = map[string]string{"name": u.Name}
				}
				continue
			}
			if !strings.HasPrefix(id, "agent/") {
				continue
			}
			a, ok := st.Agents[id]
			if ok && a.Info.Name != "" {
				// The builtin bootstrap administrator has no record, so no owner name.
				names[id] = map[string]string{"name": a.Info.Name, "owner": a.Owner, "owner_name": st.Users[a.Owner].Name}
			}
		}
		return nil
	}); err != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	jsonResponse(w, 200, map[string]any{"names": names})
}
