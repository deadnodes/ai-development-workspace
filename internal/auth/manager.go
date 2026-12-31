package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"golang.org/x/time/rate"
)

const sessionCookie = "__Host-rcp_session"
const flowCookie = "__Host-rcp_login"

type Manager struct {
	config   Config
	now      func() time.Time
	store    *privateStore
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	limitsMu sync.Mutex
	limits   map[string]*rate.Limiter
	global   *rate.Limiter
}

func New(ctx context.Context, c Config) (*Manager, error) {
	if c.Mode == "" {
		if c.PublicURL != "" || c.IssuerURL != "" || c.ClientID != "" {
			return nil, errors.New("OIDC mode must be explicit")
		}
		c.Mode = "local"
	}
	if c.SessionTTL == 0 {
		c.SessionTTL = 8 * time.Hour
	}
	if c.RolesClaim == "" {
		c.RolesClaim = "realm_access.roles"
	}
	if len(c.Products) == 0 {
		c.Products = []string{"*"}
	}
	if c.Mode == "oidc" && c.OwnerMaxIdle == nil {
		v := 720 * time.Hour
		c.OwnerMaxIdle = &v
	}
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	if e := c.validate(); e != nil {
		return nil, e
	}
	m := &Manager{config: c, now: time.Now, limits: map[string]*rate.Limiter{}, global: rate.NewLimiter(20, 100)}
	if !m.Enabled() {
		return m, nil
	}
	if c.Mode == "oidc" {
		provider, e := oidc.NewProvider(ctx, c.IssuerURL)
		if e != nil {
			return nil, e
		}
		m.verifier = provider.Verifier(&oidc.Config{ClientID: c.ClientID})
		m.oauth = oauth2.Config{ClientID: c.ClientID, ClientSecret: c.ClientSecret, Endpoint: provider.Endpoint(), RedirectURL: c.PublicURL + "/auth/callback", Scopes: []string{oidc.ScopeOpenID}}
	}
	var e error
	m.store, e = openStore(ctx, c)
	if e != nil {
		return nil, e
	}
	if c.Mode == "oidc" {
		slog.Info("auth owner startup", "unconfirmed_owners", m.store.startupOwners, "unconfirmed_agents", m.store.startupAgents, "owner_max_idle", *c.OwnerMaxIdle)
	}
	return m, nil
}
func (m *Manager) Enabled() bool { return m.config.Mode == "oidc" || m.config.Mode == "builtin" }
func (m *Manager) Mode() string  { return m.config.Mode }
func (m *Manager) fail(w http.ResponseWriter, status int, code string) {
	jsonResponse(w, status, map[string]string{"error": code, "auth_mode": m.Mode()})
}
func (m *Manager) unauthorized(w http.ResponseWriter, reason string) {
	command := "release-control login --url " + m.config.PublicURL
	body := map[string]string{"error": "unauthorized", "auth_mode": m.Mode(), "login_command": command, "message": "This request has no valid agent key or session. To get an agent key run: " + command}
	if reason != "" {
		body["reason"] = reason
		switch reason {
		case "agent_revoked":
			body["message"] = "This agent key was revoked. To get a new one run: " + command
		case "owner_disabled":
			body["message"] = "The person this agent belongs to is disabled. An administrator can enable the person, or another person can connect this agent with: " + command
		case "owner_no_access":
			body["message"] = "The person this agent belongs to has no access to this service now. The key works again after the person signs in with an allowed role, or another person can connect this agent with: " + command
		case "owner_sign_in_required":
			body["sign_in_url"] = m.config.PublicURL + "/auth/login"
			body["message"] = "The person this agent belongs to has not signed in for too long. Ask them to open " + body["sign_in_url"] + " and sign in: the same key then works again."
		}
	}
	jsonResponse(w, 401, body)
}
func (m *Manager) Close() error {
	if m.store != nil {
		return m.store.Close()
	}
	return nil
}
func randomToken() string {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
func hash(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:]) }
func (m *Manager) mac(label, v string) string {
	h := hmac.New(sha256.New, m.config.EncryptionKey)
	h.Write([]byte(label))
	h.Write([]byte{0})
	h.Write([]byte(v))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}
func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func jsonResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func failure(w http.ResponseWriter, status int, code string) {
	failureMode(w, status, code, "oidc")
}
func failureMode(w http.ResponseWriter, status int, code, mode string) {
	jsonResponse(w, status, map[string]string{"error": code, "auth_mode": mode})
}
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, mode ...string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if e := dec.Decode(v); e != nil {
		failureMode(w, 400, "invalid_request", firstMode(mode))
		return false
	}
	if e := dec.Decode(&struct{}{}); e != io.EOF {
		failureMode(w, 400, "invalid_request", firstMode(mode))
		return false
	}
	return true
}
func firstMode(mode []string) string {
	if len(mode) > 0 && mode[0] != "" {
		return mode[0]
	}
	return "oidc"
}
func (m *Manager) limited(w http.ResponseWriter, r *http.Request) bool {
	host, _, e := net.SplitHostPort(r.RemoteAddr)
	if e != nil {
		host = r.RemoteAddr
	}
	m.limitsMu.Lock()
	lim := m.limits[host]
	if lim == nil {
		if len(m.limits) >= 4096 {
			m.limits = map[string]*rate.Limiter{}
		}
		lim = rate.NewLimiter(rate.Every(time.Second), 20)
		m.limits[host] = lim
	}
	ok := m.global.Allow() && lim.Allow()
	m.limitsMu.Unlock()
	if !ok {
		w.Header().Set("Retry-After", "5")
		m.fail(w, 429, "slow_down")
	}
	return !ok
}
func protected(path string) bool {
	return path == "/mcp" || strings.HasPrefix(path, "/mcp/") || path == "/api" || strings.HasPrefix(path, "/api/")
}
func (m *Manager) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.Enabled() {
			if r.URL.Path == "/auth/me" {
				jsonResponse(w, 200, map[string]any{"auth_mode": "local", "principal": nil})
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if protected(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
		}
		if strings.HasPrefix(r.URL.Path, "/auth/") {
			w.Header().Set("Cache-Control", "no-store")
			// Keep device codes off external referrers while allowing browsers to
			// send a same-origin Origin on native approval form submissions.
			w.Header().Set("Referrer-Policy", "same-origin")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
		}
		if m.config.Mode == "builtin" && (r.URL.Path == "/auth/login" || r.URL.Path == "/auth/callback") {
			if m.limited(w, r) {
				return
			}
			if r.URL.Path == "/auth/login" {
				m.builtinLogin(w, r)
			} else {
				http.NotFound(w, r)
			}
			return
		}
		if r.URL.Path == "/auth/login" || r.URL.Path == "/auth/callback" || r.URL.Path == "/auth/device/code" || r.URL.Path == "/auth/device/token" {
			if m.limited(w, r) {
				return
			}
			switch r.URL.Path {
			case "/auth/login":
				m.login(w, r)
			case "/auth/callback":
				m.callback(w, r)
			case "/auth/device/code":
				m.deviceCode(w, r)
			case "/auth/device/token":
				m.deviceToken(w, r)
			}
			return
		}
		p, raw, reason, e := m.authenticate(r)
		if e != nil {
			m.fail(w, 503, "authentication_unavailable")
			return
		}
		if p.ID == "" {
			if r.URL.Path == "/auth/device" && r.Method == http.MethodGet {
				http.Redirect(w, r, "/auth/login?return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				return
			}
			if m.config.Mode == "builtin" && r.Method == http.MethodGet && (r.URL.Path == "/" || r.URL.Path == "/index.html") {
				http.Redirect(w, r, "/auth/login?return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				return
			}
			if protected(r.URL.Path) || strings.HasPrefix(r.URL.Path, "/auth/") {
				m.unauthorized(w, reason)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		r = r.WithContext(WithPrincipal(r.Context(), p))
		if p.Kind == "human" && r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" {
			if !m.csrfOK(r, raw) {
				m.fail(w, 403, "csrf_failed")
				return
			}
		}
		switch r.URL.Path {
		case "/auth/me":
			if !method(w, r, "GET", m.Mode()) {
				return
			}
			userID := p.ID
			if p.Kind == "agent" {
				userID = p.Owner
			}
			body := map[string]any{"auth_mode": m.Mode(), "principal": p, "user_id": userID}
			if raw != "" {
				body["csrf_token"] = m.mac("csrf", raw)
			}
			jsonResponse(w, 200, body)
		case "/auth/logout":
			m.logout(w, r, raw)
		case "/auth/device":
			m.devicePage(w, r, p, raw)
		case "/auth/device/approve", "/auth/device/deny":
			m.deviceApprove(w, r, p)
		case "/auth/agents":
			m.listAgents(w, r, p)
		case "/auth/agents/revoke":
			m.revokeAgent(w, r, p)
		case "/auth/users", "/auth/users/disable", "/auth/users/enable":
			if r.URL.Path == "/auth/users" && r.Method == http.MethodPost {
				if m.config.Mode == "builtin" {
					m.builtinManage(w, r, p, raw)
				} else {
					http.NotFound(w, r)
				}
			} else {
				m.peopleManage(w, r, p)
			}
		case "/auth/keys":
			m.builtinManage(w, r, p, raw)
		default:
			if strings.HasPrefix(r.URL.Path, "/auth/") {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		}
	})
}
func method(w http.ResponseWriter, r *http.Request, want string, mode ...string) bool {
	if r.Method == want {
		return true
	}
	w.Header().Set("Allow", want)
	failureMode(w, 405, "method_not_allowed", firstMode(mode))
	return false
}
func (m *Manager) authenticate(r *http.Request) (Principal, string, string, error) {
	var p Principal
	if header := r.Header.Get("Authorization"); header != "" {
		parts := strings.Fields(header)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			return p, "", "", nil
		}
		token := parts[1]
		if m.config.BootstrapToken != "" && equal(hash(token), hash(m.config.BootstrapToken)) {
			return Principal{ID: "service/bootstrap", Kind: "service", Role: "admin", Products: m.config.Products, Permissions: []string{"read", "write", "deploy", "admin"}}, "", "", nil
		}
		if !strings.HasPrefix(token, "rcpa_") || len(token) > 128 {
			return p, "", "", nil
		}
		reason := ""
		e := m.store.update(r.Context(), func(st *authState) error {
			for _, a := range st.Agents {
				if equal(a.Verifier, hash(token)) {
					if a.Info.RevokedAt != nil {
						reason = "agent_revoked"
						break
					}
					p, reason = m.agentPrincipal(st, a, m.now())
					break
				}
			}
			return nil
		})
		return p, "", reason, e
	}
	cookie, e := r.Cookie(sessionCookie)
	if e != nil || len(cookie.Value) > 128 {
		return p, "", "", nil
	}
	e = m.store.update(r.Context(), func(st *authState) error {
		if s, ok := st.Sessions[hash(cookie.Value)]; ok && m.now().Before(s.Expires) {
			p = m.sessionPrincipal(st, s)
		}
		return nil
	})
	if p.ID == "" {
		return p, "", "", e
	}
	return p, cookie.Value, "", e
}
func (m *Manager) csrfOK(r *http.Request, raw string) bool {
	origin := r.Header.Get("Origin")
	if origin != "" {
		return equal(origin, m.config.PublicURL)
	}
	provided := r.Header.Get("X-CSRF-Token")
	if provided == "" && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		r.Body = http.MaxBytesReader(nil, r.Body, 8192)
		if r.ParseForm() != nil {
			return false
		}
		provided = r.PostForm.Get("csrf_token")
	}
	return raw != "" && equal(provided, m.mac("csrf", raw))
}
func setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: int(ttl.Seconds())})
}
func clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
}
func (m *Manager) login(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "GET", m.Mode()) {
		return
	}
	state, nonce, verifier := randomToken(), randomToken(), oauth2.GenerateVerifier()
	returnTo := r.URL.Query().Get("return_to")
	u, e := url.Parse(returnTo)
	if e != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(returnTo, "/") || strings.HasPrefix(returnTo, "//") || strings.ContainsAny(returnTo, "\\\r\n") {
		returnTo = "/"
	}
	if strings.HasPrefix(returnTo, "/auth/") && !strings.HasPrefix(returnTo, "/auth/device?") {
		returnTo = "/"
	}
	e = m.store.update(r.Context(), func(st *authState) error {
		if len(st.Flows) >= 4096 {
			return errors.New("login capacity")
		}
		st.Flows[hash(state)] = loginFlow{Nonce: nonce, Verifier: verifier, ReturnTo: returnTo, Expires: time.Now().Add(10 * time.Minute)}
		return nil
	})
	if e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	setCookie(w, flowCookie, state, 10*time.Minute)
	http.Redirect(w, r, m.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}
func (m *Manager) callback(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "GET", m.Mode()) {
		return
	}
	state := r.URL.Query().Get("state")
	cookie, e := r.Cookie(flowCookie)
	if e != nil || state == "" || len(state) > 128 || !equal(cookie.Value, state) {
		m.fail(w, 400, "invalid_state")
		return
	}
	clearCookie(w, flowCookie)
	var flow loginFlow
	e = m.store.update(r.Context(), func(st *authState) error { flow = st.Flows[hash(state)]; delete(st.Flows, hash(state)); return nil })
	if e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if flow.Nonce == "" || !time.Now().Before(flow.Expires) {
		m.fail(w, 400, "invalid_state")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	token, e := m.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(flow.Verifier))
	if e != nil {
		m.fail(w, 401, "invalid_code")
		return
	}
	rawID, ok := token.Extra("id_token").(string)
	if !ok {
		m.fail(w, 401, "invalid_identity")
		return
	}
	id, e := m.verifier.Verify(ctx, rawID)
	if e != nil || id.Subject == "" || !equal(id.Nonce, flow.Nonce) {
		m.fail(w, 401, "invalid_identity")
		return
	}
	var claims map[string]any
	if id.Claims(&claims) != nil {
		m.fail(w, 401, "invalid_identity")
		return
	}
	roles := claimStrings(claims, m.config.RolesClaim)
	admin := intersects(roles, m.config.AdminRoles)
	allowed := admin || intersects(roles, m.config.AllowedRoles)
	role := "member"
	permissions := []string{"read", "write", "deploy"}
	if admin {
		role = "admin"
		permissions = append(permissions, "admin")
	}
	personID := "human/" + m.mac("subject", id.Issuer+"\x00"+id.Subject)
	sessionToken := randomToken()
	blocked := false
	e = m.store.update(ctx, func(st *authState) error {
		now := m.now()
		u, known := st.Users[personID]
		if known && u.DisabledAt != nil {
			blocked = true
			return nil
		}
		if !allowed {
			if known {
				if u.NoAccessAt == nil {
					u.NoAccessAt = &now
					st.Users[personID] = u
				}
				for key, s := range st.Sessions {
					if s.PersonID == personID {
						delete(st.Sessions, key)
					}
				}
			}
			return nil
		}
		if len(st.Sessions) >= 4096 {
			return errors.New("session capacity")
		}
		if !known {
			u = userRecord{ID: personID, ProductsAssigned: false, CreatedAt: now}
		}
		u.Role, u.Permissions, u.LastSignIn, u.NoAccessAt = role, permissions, &now, nil
		st.Users[personID] = u
		st.Sessions[hash(sessionToken)] = session{PersonID: personID, Expires: now.Add(m.config.SessionTTL)}
		return nil
	})
	if e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if blocked {
		m.fail(w, 403, "user_disabled")
		return
	}
	if !allowed {
		m.fail(w, 403, "role_required")
		return
	}
	setCookie(w, sessionCookie, sessionToken, m.config.SessionTTL)
	http.Redirect(w, r, flow.ReturnTo, http.StatusSeeOther)
}
func claimStrings(claims map[string]any, path string) []string {
	var v any = claims
	for _, key := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[key]
	}
	values, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, v := range values {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
func intersects(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}
func (m *Manager) logout(w http.ResponseWriter, r *http.Request, raw string) {
	if !method(w, r, "POST", m.Mode()) {
		return
	}
	if raw == "" {
		m.fail(w, 403, "human_session_required")
		return
	}
	if e := m.store.update(r.Context(), func(st *authState) error { delete(st.Sessions, hash(raw)); return nil }); e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	clearCookie(w, sessionCookie)
	jsonResponse(w, 200, map[string]bool{"ok": true})
}
