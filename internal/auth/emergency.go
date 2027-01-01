package auth

import (
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

var emergencyLoginPage = template.Must(template.New("emergency-login").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Emergency sign-in</title><style>body{font:17px system-ui;max-width:520px;margin:12vh auto;padding:24px}input,button{font:inherit;padding:10px}label{display:block;margin:1rem 0}</style><h1>Emergency sign-in</h1>{{if .Error}}<p role="alert">Invalid token.</p>{{end}}<form method="post" action="/auth/emergency"><label>Token <input name="token" type="password" required autocomplete="current-password"></label><input type="hidden" name="return_to" value="{{.ReturnTo}}"><button type="submit">Sign in</button></form></html>`))

func emergencyPage(w http.ResponseWriter, status int, ret string, invalid bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = emergencyLoginPage.Execute(w, struct {
		ReturnTo string
		Error    bool
	}{ret, invalid})
}

// The emergency identity has a closed route list. New auth routes must be
// reviewed here before an emergency session can use them.
func emergencyAllowed(method, path string) bool {
	if !strings.HasPrefix(path, "/auth/") {
		// Repository discovery is registered as GET but refreshes stored data.
		if strings.HasPrefix(path, "/api/connections/") && strings.HasSuffix(path, "/repositories") {
			return false
		}
		return (method == http.MethodGet || method == http.MethodHead) && path != "/mcp" && !strings.HasPrefix(path, "/mcp/")
	}
	switch method + " " + path {
	case "GET /auth/me", "GET /auth/device", "POST /auth/device/deny",
		"GET /auth/agents", "POST /auth/agents/revoke", "GET /auth/changes",
		"POST /auth/names", "GET /auth/users", "POST /auth/users/disable",
		"POST /auth/logout":
		return true
	}
	return false
}

func (m *Manager) emergencyLogin(w http.ResponseWriter, r *http.Request) {
	ret := safeReturn(r.URL.Query().Get("return_to"))
	if r.Method == http.MethodGet {
		emergencyPage(w, http.StatusOK, ret, false)
		return
	}
	if !method(w, r, http.MethodPost, m.Mode()) {
		return
	}
	if r.Header.Get("Origin") != m.config.PublicURL {
		m.fail(w, http.StatusForbidden, "origin_rejected")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if r.ParseForm() != nil || len(r.PostForm["token"]) != 1 {
		m.fail(w, http.StatusBadRequest, "invalid_request")
		return
	}
	token := r.PostForm.Get("token")
	ret = safeReturn(r.PostForm.Get("return_to"))
	valid := equal(m.mac("emergency-check", token), m.mac("emergency-check", m.config.EmergencyToken))
	if !valid {
		slog.Warn("emergency sign-in refused")
		m.refusalMu.Lock()
		if m.now().Sub(m.lastRefusal) >= time.Minute {
			if err := m.store.update(r.Context(), func(st *authState) error {
				return st.appendChange(m.now(), "system/auth", "emergency_sign_in_refused", map[string]any{})
			}); err != nil {
				m.refusalMu.Unlock()
				m.fail(w, http.StatusServiceUnavailable, "authentication_unavailable")
				return
			}
			m.lastRefusal = m.now()
		}
		m.refusalMu.Unlock()
		emergencyPage(w, http.StatusUnauthorized, ret, true)
		return
	}
	raw := randomToken()
	ttl := min(m.config.SessionTTL, time.Hour)
	expires := m.now().Add(ttl)
	if err := m.store.update(r.Context(), func(st *authState) error {
		if len(st.Sessions) >= 4096 {
			return errProviderUnavailable
		}
		st.Sessions[hash(raw)] = session{PersonID: EmergencyAdminID, Expires: expires, EmergencyMAC: m.mac("emergency-session", m.config.EmergencyToken)}
		return st.appendChange(m.now(), EmergencyAdminID, "emergency_sign_in", map[string]any{"session_end": expires.UTC().Format(time.RFC3339)})
	}); err != nil {
		m.fail(w, http.StatusServiceUnavailable, "authentication_unavailable")
		return
	}
	setCookie(w, sessionCookie, raw, ttl)
	http.Redirect(w, r, ret, http.StatusSeeOther)
}
