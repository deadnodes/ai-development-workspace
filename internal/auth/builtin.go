package auth

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var builtinLoginPage = template.Must(template.New("login").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Sign in</title><style>body{font:17px system-ui;max-width:520px;margin:12vh auto;padding:24px}input,button{font:inherit;padding:10px}label{display:block;margin:1rem 0}</style><h1>Sign in</h1>{{if .Error}}<p role="alert">Invalid token.</p>{{end}}<form method="post" action="/auth/login"><label>Token <input name="token" type="password" required autocomplete="current-password"></label><input type="hidden" name="return_to" value="{{.ReturnTo}}"><button type="submit">Sign in</button></form></html>`))

func (m *Manager) builtinLogin(w http.ResponseWriter, r *http.Request) {
	m.builtinLoginWithBeforeSessionInsert(w, r, nil)
}

// The callback is an internal seam for deterministic tests of changes between
// token lookup and session creation.
func (m *Manager) builtinLoginWithBeforeSessionInsert(w http.ResponseWriter, r *http.Request, beforeInsert func()) {
	ret := safeReturn(r.URL.Query().Get("return_to"))
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = builtinLoginPage.Execute(w, struct {
			ReturnTo string
			Error    bool
		}{ReturnTo: ret})
		return
	}
	if !method(w, r, "POST", m.Mode()) {
		return
	}
	if r.Header.Get("Origin") != m.config.PublicURL {
		m.fail(w, 403, "origin_rejected")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if r.ParseForm() != nil {
		m.fail(w, 400, "invalid_request")
		return
	}
	token := r.PostForm.Get("token")
	ret = safeReturn(r.PostForm.Get("return_to"))
	var p Principal
	keyID := ""
	if equal(hash(token), hash(m.config.BootstrapToken)) {
		p = Principal{ID: "human/admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "write", "deploy", "admin"}}
	} else if strings.HasPrefix(token, "rcpa_") {
		lookupErr := m.store.update(r.Context(), func(st *authState) error {
			p, keyID, _ = builtinSignInPrincipal(st, token, m.config.Products)
			return nil
		})
		if lookupErr != nil {
			m.fail(w, 503, "authentication_unavailable")
			return
		}
	}
	if p.ID == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(401)
		_ = builtinLoginPage.Execute(w, struct {
			ReturnTo string
			Error    bool
		}{ReturnTo: ret, Error: true})
		return
	}
	if beforeInsert != nil {
		beforeInsert()
	}
	raw, valid, err := m.createBuiltinSession(r.Context(), token, keyID, p)
	if err != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if !valid {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(401)
		_ = builtinLoginPage.Execute(w, struct {
			ReturnTo string
			Error    bool
		}{ReturnTo: ret, Error: true})
		return
	}
	setCookie(w, sessionCookie, raw, m.config.SessionTTL)
	http.Redirect(w, r, ret, http.StatusSeeOther)
}

func builtinSignInPrincipal(st *authState, token string, products []string) (Principal, string, bool) {
	for id, a := range st.Agents {
		if a.Info.RevokedAt != nil || !a.Info.SignIn || !equal(a.Verifier, hash(token)) {
			continue
		}
		u, ok := st.Users[a.Owner]
		if a.Owner == "human/admin" {
			u = userRecord{ID: a.Owner, Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "write", "deploy", "admin"}}
			ok = true
		}
		if !ok || u.DisabledAt != nil {
			return Principal{}, "", false
		}
		p := Principal{ID: u.ID, Owner: u.ID, Kind: "human", Role: "member", Products: intersection(a.Info.Products, u.Products), Permissions: intersection(a.Info.Permissions, u.Permissions)}
		if u.Role == "admin" && intersects(a.Info.Permissions, []string{"admin"}) {
			p.Permissions = unique(append(p.Permissions, "admin"))
			if isAdmin(p) {
				p.Role = "admin"
			}
		}
		return p, id, true
	}
	return Principal{}, "", false
}

func sameStrings(a, b []string) bool {
	return len(a) == len(b) && subset(a, b) && subset(b, a)
}

func (m *Manager) createBuiltinSession(ctx context.Context, token, keyID string, principal Principal) (string, bool, error) {
	raw := randomToken()
	valid := true
	err := m.store.update(ctx, func(st *authState) error {
		if keyID != "" {
			current, currentKeyID, ok := builtinSignInPrincipal(st, token, m.config.Products)
			if !ok || currentKeyID != keyID || current.ID != principal.ID || current.Owner != principal.Owner || current.Role != principal.Role || !sameStrings(current.Products, principal.Products) || !sameStrings(current.Permissions, principal.Permissions) {
				valid = false
				return nil
			}
			principal = current
		}
		st.Sessions[hash(raw)] = session{Principal: principal, KeyID: keyID, Expires: time.Now().Add(m.config.SessionTTL)}
		return nil
	})
	return raw, valid, err
}
func safeReturn(s string) string {
	u, e := url.Parse(s)
	if e != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\\r\n") {
		return "/"
	}
	if strings.HasPrefix(s, "/auth/") && !strings.HasPrefix(s, "/auth/device?") {
		return "/"
	}
	return s
}

func intersection(a, b []string) []string {
	if intersects(a, []string{"*"}) {
		return unique(b)
	}
	if intersects(b, []string{"*"}) {
		return unique(a)
	}
	var out []string
	for _, x := range a {
		if intersects([]string{x}, b) {
			out = append(out, x)
		}
	}
	return unique(out)
}
func isAdmin(p Principal) bool { return intersects(p.Permissions, []string{"admin"}) }
func isInstanceAdmin(p Principal) bool {
	return p.Kind == "human" && isAdmin(p) && intersects(p.Products, []string{"*"})
}
func (m *Manager) builtinManage(w http.ResponseWriter, r *http.Request, p Principal, raw string) {
	if m.config.Mode != "builtin" {
		http.NotFound(w, r)
		return
	}
	switch r.URL.Path {
	case "/auth/users":
		if !isInstanceAdmin(p) {
			m.fail(w, 403, "admin_required")
			return
		}
		if r.Method == http.MethodGet {
			var users []userRecord
			e := m.store.update(r.Context(), func(s *authState) error {
				for _, u := range s.Users {
					users = append(users, u)
				}
				return nil
			})
			if e != nil {
				m.fail(w, 503, "authentication_unavailable")
				return
			}
			jsonResponse(w, 200, map[string]any{"users": users})
			return
		}
		if !method(w, r, "POST", m.Mode()) {
			return
		}
		var q struct {
			Name, Role            string
			Products, Permissions []string
		}
		if !decodeJSON(w, r, &q, m.Mode()) {
			return
		}
		q.Name = strings.TrimSpace(q.Name)
		if q.Name == "" || (q.Role != "admin" && q.Role != "member") {
			m.fail(w, 400, "invalid_user")
			return
		}
		if len(q.Products) == 0 {
			q.Products = m.config.Products
		}
		if len(q.Permissions) == 0 {
			q.Permissions = []string{"read"}
		}
		if !subset(q.Products, p.Products) || !subset(q.Permissions, p.Permissions) || !scopeAllowed(q.Permissions) || (q.Role != "admin" && intersects(q.Permissions, []string{"admin"})) {
			m.fail(w, 400, "invalid_scope")
			return
		}
		u := userRecord{ID: "human/" + randomToken()[:8], Name: q.Name, Role: q.Role, Products: unique(q.Products), Permissions: unique(q.Permissions), CreatedAt: time.Now()}
		if q.Role == "admin" {
			u.Permissions = unique(append(u.Permissions, "admin"))
		}
		if m.store.update(r.Context(), func(s *authState) error { s.Users[u.ID] = u; return nil }) != nil {
			m.fail(w, 503, "authentication_unavailable")
			return
		}
		jsonResponse(w, 201, u)
	case "/auth/users/disable":
		if !isInstanceAdmin(p) {
			m.fail(w, 403, "admin_required")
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
		now := time.Now()
		found := false
		err := m.store.update(r.Context(), func(s *authState) error {
			u, ok := s.Users[q.ID]
			if ok {
				u.DisabledAt = &now
				s.Users[q.ID] = u
				found = true
				for k, v := range s.Sessions {
					if v.Principal.ID == q.ID {
						delete(s.Sessions, k)
					}
				}
			}
			return nil
		})
		if err != nil {
			m.fail(w, 503, "authentication_unavailable")
			return
		}
		if !found {
			m.fail(w, 404, "user_not_found")
			return
		}
		jsonResponse(w, 200, map[string]bool{"ok": true})
	case "/auth/keys":
		if !method(w, r, "POST", m.Mode()) {
			return
		}
		var q struct {
			Name                  string `json:"name"`
			Permissions, Products []string
			UserID                string `json:"user_id"`
			SignIn                bool   `json:"sign_in"`
		}
		if !decodeJSON(w, r, &q, m.Mode()) {
			return
		}
		owner := p.ID
		if q.UserID != "" {
			if !isInstanceAdmin(p) {
				m.fail(w, 403, "admin_required")
				return
			}
			owner = q.UserID
		}
		if q.SignIn && (!isInstanceAdmin(p) || q.UserID == "") {
			m.fail(w, 403, "sign_in_key_requires_admin_user")
			return
		}
		var u userRecord
		if owner != "human/admin" {
			e := m.store.update(r.Context(), func(s *authState) error { u = s.Users[owner]; return nil })
			if e != nil || u.ID == "" || u.DisabledAt != nil {
				m.fail(w, 404, "user_not_found")
				return
			}
		} else {
			u = userRecord{ID: owner, Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "write", "deploy", "admin"}}
		}
		if q.Name == "" {
			m.fail(w, 400, "invalid_request")
			return
		}
		if len(q.Products) == 0 {
			q.Products = u.Products
		}
		if len(q.Permissions) == 0 {
			q.Permissions = []string{"read"}
		}
		if !subset(q.Products, u.Products) || !subset(q.Permissions, u.Permissions) || !subset(q.Products, p.Products) || !subset(q.Permissions, p.Permissions) {
			m.fail(w, 400, "invalid_scope")
			return
		}
		token := "rcpa_" + randomToken()
		id := "agent/" + randomToken()[:10]
		a := agent{ID: id, Name: q.Name, Products: unique(q.Products), Permissions: unique(q.Permissions), SignIn: q.SignIn, CreatedAt: time.Now()}
		if m.store.update(r.Context(), func(s *authState) error {
			s.Agents[id] = agentRecord{Info: a, Owner: owner, Verifier: hash(token)}
			return nil
		}) != nil {
			m.fail(w, 503, "authentication_unavailable")
			return
		}
		jsonResponse(w, 201, map[string]any{"agent": a, "token": token})
	}
}
func scopeAllowed(v []string) bool {
	for _, x := range v {
		if x != "read" && x != "write" && x != "deploy" && x != "admin" {
			return false
		}
	}
	return len(v) > 0
}
