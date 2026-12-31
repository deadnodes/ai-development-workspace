package auth

import (
	"net/http"
	"sort"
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
				products := u.Products
				if len(products) == 0 {
					products = m.config.Products
				}
				row := map[string]any{"id": u.ID, "name": u.Name, "role": u.Role, "products": products, "permissions": u.Permissions, "created_at": u.CreatedAt, "disabled_at": u.DisabledAt, "last_sign_in": u.LastSignIn, "no_access_at": u.NoAccessAt, "confirmed": u.LastSignIn != nil}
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
		ID string `json:"id"`
	}
	if !decodeJSON(w, r, &q, m.Mode()) {
		return
	}
	found := false
	code := ""
	err := m.store.update(r.Context(), func(st *authState) error {
		current := m.currentSessionPrincipal(st, r)
		if current.ID != p.ID || !m.peopleAdmin(current) {
			code = "admin_required"
			return nil
		}
		if m.config.Mode == "oidc" && r.URL.Path == "/auth/users/disable" && q.ID == current.ID {
			code = "cannot_disable_self"
			return nil
		}
		u, ok := st.Users[q.ID]
		if !ok {
			return nil
		}
		found = true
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
		} else {
			u.DisabledAt = nil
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
		if code == "cannot_disable_self" {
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
