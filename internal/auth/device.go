package auth

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

func (m *Manager) deviceCode(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST", m.Mode()) {
		return
	}
	var req struct {
		Name     string   `json:"name"`
		Scope    string   `json:"scope"`
		Products []string `json:"products"`
	}
	if !decodeJSON(w, r, &req, m.Mode()) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 120 {
		m.fail(w, 400, "invalid_request")
		return
	}
	scopes := strings.Fields(req.Scope)
	if len(scopes) == 0 {
		scopes = []string{"read", "write"}
	}
	scopes = unique(scopes)
	for _, v := range scopes {
		if v != "read" && v != "write" && v != "deploy" {
			m.fail(w, 400, "invalid_scope")
			return
		}
	}
	if len(req.Products) == 0 {
		req.Products = m.config.Products
	}
	req.Products = unique(req.Products)
	if m.config.Mode == "local" && !subset(req.Products, m.config.Products) {
		m.fail(w, 400, "invalid_scope")
		return
	}
	raw := randomToken()
	userBytes := make([]byte, 7)
	if _, e := rand.Read(userBytes); e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	user := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(userBytes)
	user = user[:5] + "-" + user[5:]
	d := device{Name: req.Name, UserHash: m.mac("user-code", normalizeCode(user)), Status: "pending", Products: req.Products, Permissions: scopes, Expires: time.Now().Add(10 * time.Minute), Interval: 5}
	full := false
	e := m.store.update(r.Context(), func(st *authState) error {
		if len(st.Devices) >= 4096 {
			full = true
			return nil
		}
		st.Devices[hash(raw)] = d
		return nil
	})
	if e != nil || full {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	uri := m.config.PublicURL + "/auth/device"
	jsonResponse(w, 200, map[string]any{"device_code": raw, "user_code": user, "verification_uri": uri, "verification_uri_complete": uri + "?user_code=" + url.QueryEscape(user), "expires_in": 600, "interval": 5})
}
func unique(v []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range v {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
func subset(want, allowed []string) bool {
	if len(want) == 0 {
		return false
	}
	if intersects(allowed, []string{"*"}) {
		return true
	}
	for _, v := range want {
		if !intersects(allowed, []string{v}) {
			return false
		}
	}
	return true
}
func normalizeCode(s string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "-", ""))
}
func (m *Manager) deviceToken(w http.ResponseWriter, r *http.Request) {
	if !method(w, r, "POST", m.Mode()) {
		return
	}
	var req struct {
		GrantType  string `json:"grant_type"`
		DeviceCode string `json:"device_code"`
	}
	if !decodeJSON(w, r, &req, m.Mode()) {
		return
	}
	if req.GrantType != deviceGrant {
		m.fail(w, 400, "unsupported_grant_type")
		return
	}
	if len(req.DeviceCode) != 43 {
		m.fail(w, 400, "invalid_grant")
		return
	}
	token := "rcpa_" + m.mac("agent-token", req.DeviceCode)
	code := ""
	var scopes []string
	e := m.store.update(r.Context(), func(st *authState) error {
		key := hash(req.DeviceCode)
		d, ok := st.Devices[key]
		now := m.now()
		if !ok {
			code = "invalid_grant"
			return nil
		}
		if !now.Before(d.Expires) {
			code = "expired_token"
			return nil
		}
		if d.Status == "denied" {
			code = "access_denied"
			return nil
		}
		if d.Status == "issued" {
			// The key may have been handed over since: its own record decides.
			a, ok := st.Agents[d.AgentID]
			if !ok || a.Info.RevokedAt != nil {
				code = "access_denied"
				return nil
			}
			if _, reason := m.personRights(st, a.Owner); reason != "" || a.Service && !m.livingOwner(st, a.Owner) {
				code = "access_denied"
				return nil
			}
			scopes = a.Info.Permissions
			return nil
		}
		if d.Status == "approved" {
			owner, reason := m.personRights(st, d.Owner)
			if reason != "" || d.Service && (!m.livingOwner(st, d.Owner) || !subset(d.Products, owner.Products) || !subset(d.Permissions, owner.Permissions)) {
				code = "access_denied"
				return nil
			}
		}
		if !d.LastPoll.IsZero() && now.Sub(d.LastPoll) < time.Duration(d.Interval)*time.Second {
			d.Interval += 5
			if d.Interval > 60 {
				d.Interval = 60
			}
			d.LastPoll = now
			st.Devices[key] = d
			code = "slow_down"
			return nil
		}
		d.LastPoll = now
		if d.Status != "approved" {
			st.Devices[key] = d
			code = "authorization_pending"
			return nil
		}
		id := "agent/" + randomToken()
		a := agent{ID: id, Name: d.Name, Products: d.Products, Permissions: d.Permissions, CreatedAt: now}
		st.Agents[id] = agentRecord{Info: a, Owner: d.Owner, Verifier: hash(token), Service: d.Service, Purpose: d.Purpose}
		d.AgentID = id
		d.Status = "issued"
		st.Devices[key] = d
		scopes = d.Permissions
		if d.Service {
			return st.appendChange(now, d.ApprovedBy, "service_agent", map[string]any{"id": id, "responsible": d.Owner})
		}
		return nil
	})
	if e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if code != "" {
		m.fail(w, 400, code)
		return
	}
	jsonResponse(w, 200, map[string]any{"access_token": token, "token_type": "Bearer", "scope": strings.Join(scopes, " ")})
}

func validServicePurpose(purpose string) bool {
	if !utf8.ValidString(purpose) || utf8.RuneCountInString(purpose) < 1 || utf8.RuneCountInString(purpose) > 200 {
		return false
	}
	for _, r := range purpose {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

var approvalPage = template.Must(template.New("device").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Authorize agent · Release Control Plane</title><style>body{font:17px system-ui;max-width:680px;margin:12vh auto;padding:24px;line-height:1.6}button,input,select{font:inherit;padding:10px}button{cursor:pointer}code{overflow-wrap:anywhere}</style><h1>Authorize an agent</h1>{{if .Device}}{{if .CanApprove}}<p>Only approve a code displayed by an agent you started.</p>{{end}}<dl><dt>Code</dt><dd><code>{{.Code}}</code></dd><dt>Agent name (supplied by agent)</dt><dd>{{.Device.Name}}</dd><dt>Permissions</dt><dd>{{range .Device.Permissions}}<code>{{.}}</code> {{end}}</dd><dt>Products</dt><dd>{{range .Device.Products}}<code>{{.}}</code> {{end}}</dd></dl>{{if .CanApprove}}<p>The agent gets its own key and at most your current rights. It stops when you are disabled or lose access{{if .IdleLimit}}, or when you do not sign in for {{.IdleLimit}}{{end}}. Signing out does not stop it. Revoke it in your account when it is no longer needed.</p>{{end}}<form method="post" action="/auth/device/deny"><input type="hidden" name="csrf_token" value="{{.CSRF}}"><input type="hidden" name="user_code" value="{{.Code}}">{{if .CanApprove}}{{if .ServiceAdmin}}<p>For automation choose a service agent: the same rules then follow the responsible person instead of you.</p><p><label>Kind <select name="service"><option value="false" selected>My agent</option><option value="true">Service agent</option></select></label></p><p><label>Purpose <input name="purpose" maxlength="200" autocomplete="off"></label></p><p><label>Responsible person <select name="responsible"><option value="">Choose a person</option>{{range .People}}<option value="{{.ID}}">{{.Name}} ({{.ID}})</option>{{end}}</select></label></p>{{end}}<button type="submit" formaction="/auth/device/approve">Approve this agent</button>{{end}}<button type="submit">Deny</button></form>{{else}}<form method="get" action="/auth/device"><label>Agent verification code <input name="user_code" required maxlength="24" autocomplete="off"></label><button>Continue</button></form>{{end}}</html>`))

func human(w http.ResponseWriter, p Principal, mode ...string) bool {
	if p.Kind != "human" {
		failureMode(w, 403, "human_session_required", firstMode(mode))
		return false
	}
	return true
}
func (m *Manager) devicePage(w http.ResponseWriter, r *http.Request, p Principal, raw string) {
	if !method(w, r, "GET", m.Mode()) || !human(w, p, m.Mode()) || m.limited(w, r) {
		return
	}
	code := r.URL.Query().Get("user_code")
	var d *device
	serviceAdmin := m.config.Mode == "oidc" && m.peopleAdmin(p) && !IsEmergencySession(p)
	people := []userRecord{}
	if code != "" {
		if len(code) > 24 {
			m.fail(w, 400, "invalid_user_code")
			return
		}
		e := m.store.update(r.Context(), func(st *authState) error {
			if serviceAdmin {
				if _, adminCode := m.currentPeopleAdmin(st, r, p); adminCode == "" {
					for id := range st.Users {
						person, _ := m.resolvePerson(st, id)
						if person.ID == id && m.livingOwner(st, id) {
							people = append(people, person)
						}
					}
				} else {
					serviceAdmin = false
				}
			}
			for _, v := range st.Devices {
				if equal(v.UserHash, m.mac("user-code", normalizeCode(code))) && time.Now().Before(v.Expires) && v.Status == "pending" {
					copy := v
					d = &copy
					break
				}
			}
			return nil
		})
		if e != nil {
			m.fail(w, 503, "authentication_unavailable")
			return
		}
		if d == nil {
			m.fail(w, 400, "invalid_user_code")
			return
		}
		if !subset(d.Products, p.Products) || !subset(d.Permissions, p.Permissions) {
			m.fail(w, 403, "invalid_scope")
			return
		}
		sort.Slice(people, func(i, j int) bool { return people[i].ID < people[j].ID })
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	idleLimit := ""
	if m.config.Mode == "oidc" && m.config.OwnerMaxIdle != nil && *m.config.OwnerMaxIdle > 0 {
		limit := *m.config.OwnerMaxIdle
		if limit%(24*time.Hour) == 0 {
			idleLimit = fmt.Sprintf("%d days", limit/(24*time.Hour))
		} else {
			idleLimit = fmt.Sprintf("%g hours", limit.Hours())
		}
	}
	_ = approvalPage.Execute(w, struct {
		Device       *device
		Code, CSRF   string
		IdleLimit    string
		ServiceAdmin bool
		CanApprove   bool
		People       []userRecord
	}{d, code, m.mac("csrf", raw), idleLimit, serviceAdmin, !IsEmergencySession(p), people})
}
func (m *Manager) deviceApprove(w http.ResponseWriter, r *http.Request, p Principal) {
	if !method(w, r, "POST", m.Mode()) || !human(w, p, m.Mode()) || m.limited(w, r) {
		return
	}
	var req struct {
		UserCode    string          `json:"user_code"`
		Service     bool            `json:"service"`
		Purpose     json.RawMessage `json:"purpose"`
		Responsible json.RawMessage `json:"responsible"`
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if r.ParseForm() != nil {
			m.fail(w, 400, "invalid_request")
			return
		}
		req.UserCode = r.PostForm.Get("user_code")
		switch r.PostForm.Get("service") {
		case "true":
			req.Service = true
		case "", "false":
		default:
			m.fail(w, 400, "invalid_request")
			return
		}
		if value := r.PostForm.Get("purpose"); value != "" {
			req.Purpose, _ = json.Marshal(value)
		}
		if value := r.PostForm.Get("responsible"); value != "" {
			req.Responsible, _ = json.Marshal(value)
		}
	} else if !decodeJSON(w, r, &req, m.Mode()) {
		return
	}
	if r.URL.Path == "/auth/device/deny" {
		req.Service, req.Purpose, req.Responsible = false, nil, nil
	}
	if len(req.UserCode) > 24 || req.UserCode == "" {
		m.fail(w, 400, "invalid_user_code")
		return
	}
	if !req.Service && (req.Purpose != nil || req.Responsible != nil) || req.Service && m.config.Mode != "oidc" {
		m.fail(w, 400, "invalid_request")
		return
	}
	purpose := ""
	responsible := ""
	if req.Service {
		if !m.peopleAdmin(p) {
			m.fail(w, 403, "not_administrator")
			return
		}
		if json.Unmarshal(req.Purpose, &purpose) != nil || json.Unmarshal(req.Responsible, &responsible) != nil {
			m.fail(w, 400, "invalid_request")
			return
		}
		purpose = strings.TrimSpace(purpose)
		if !validServicePurpose(purpose) || responsible == "" {
			m.fail(w, 400, "invalid_request")
			return
		}
	}
	code := "invalid_user_code"
	e := m.store.update(r.Context(), func(st *authState) error {
		current := m.currentSessionPrincipal(st, r)
		if current.ID == "" || current.Kind != "human" || current.ID != p.ID {
			code = "human_session_required"
			return nil
		}
		for k, d := range st.Devices {
			if !equal(d.UserHash, m.mac("user-code", normalizeCode(req.UserCode))) {
				continue
			}
			if !m.now().Before(d.Expires) {
				code = "expired_token"
				return nil
			}
			d.Attempts++
			if d.Status != "pending" || d.Attempts > 10 {
				st.Devices[k] = d
				code = "invalid_grant"
				return nil
			}
			if !subset(d.Products, current.Products) || !subset(d.Permissions, current.Permissions) {
				st.Devices[k] = d
				code = "invalid_scope"
				return nil
			}
			if req.Service {
				admin, c := m.currentPeopleAdmin(st, r, p)
				if c != "" {
					st.Devices[k] = d
					code = c
					return nil
				}
				if !m.livingOwner(st, responsible) {
					st.Devices[k] = d
					code = "responsible_not_living"
					return nil
				}
				owner, _ := m.personRights(st, responsible)
				if !subset(d.Products, owner.Products) || !subset(d.Permissions, owner.Permissions) {
					st.Devices[k] = d
					code = "responsible_lacks_rights"
					return nil
				}
				d.Service, d.Purpose, d.ApprovedBy = true, purpose, admin.ID
				d.Owner = owner.ID
				st.Version = 4
			}
			d.Status = "approved"
			if r.URL.Path == "/auth/device/deny" {
				d.Status = "denied"
			}
			if !req.Service {
				d.Owner = p.ID
			}
			st.Devices[k] = d
			if m.config.Mode == "oidc" && d.Status == "approved" {
				accountID := currentSessionAccount(st, r)
				u := st.Users[accountID]
				now := m.now()
				u.LastSignIn = &now
				st.Users[accountID] = u
			}
			code = ""
			break
		}
		return nil
	})
	if e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if code != "" {
		status := 400
		if code == "human_session_required" || code == "not_administrator" || code == "stale_administrator" || code == "responsible_lacks_rights" {
			status = 403
		}
		m.fail(w, status, code)
		return
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>Agent authorization</title><p>Decision saved. Return to your agent.</p>"))
		return
	}
	jsonResponse(w, 200, map[string]bool{"ok": true})
}
func (m *Manager) listAgents(w http.ResponseWriter, r *http.Request, p Principal) {
	if !method(w, r, "GET", m.Mode()) || !human(w, p, m.Mode()) {
		return
	}
	out := []map[string]any{}
	e := m.store.update(r.Context(), func(st *authState) error {
		for _, a := range st.Agents {
			owner, _ := m.resolvePerson(st, a.Owner)
			if owner.ID == p.ID || m.crossOwnerAgentAdmin(p) {
				status := "active"
				if a.Info.RevokedAt != nil {
					status = "revoked"
				} else {
					_, reason := m.agentPrincipal(st, a, m.now())
					if reason != "" {
						status = reason
					}
				}
				u, _ := m.resolvePerson(st, a.Owner)
				row := map[string]any{"id": a.Info.ID, "name": a.Info.Name, "products": a.Info.Products, "permissions": a.Info.Permissions, "sign_in": a.Info.SignIn && !a.Service, "service": a.Service, "purpose": a.Purpose, "created_at": a.Info.CreatedAt, "revoked_at": a.Info.RevokedAt, "owner": u.ID, "status": status, "owner_confirmed": u.LastSignIn != nil, "owner_living": m.livingOwner(st, a.Owner)}
				if m.peopleAdmin(p) {
					row["owner_name"] = u.Name
				}
				if at := m.stoppedAt(u, status); a.Service && at != nil {
					row["stopped_at"] = at
				}
				if d := m.ownerDeadline(u); d != nil {
					row["stops_at"] = d
				}
				out = append(out, row)
			}
		}
		return nil
	})
	if e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i]["created_at"].(time.Time), out[j]["created_at"].(time.Time)
		if a.Equal(b) {
			return out[i]["id"].(string) < out[j]["id"].(string)
		}
		return a.Before(b)
	})
	body := map[string]any{"agents": out}
	if m.config.Mode == "oidc" {
		body["owner_max_idle_seconds"] = int64(m.config.OwnerMaxIdle.Seconds())
	}
	jsonResponse(w, 200, body)
}
func (m *Manager) revokeAgent(w http.ResponseWriter, r *http.Request, p Principal) {
	if !method(w, r, "POST", m.Mode()) || !human(w, p, m.Mode()) {
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if !decodeJSON(w, r, &req, m.Mode()) {
		return
	}
	found := false
	e := m.store.update(r.Context(), func(st *authState) error {
		a, ok := st.Agents[req.ID]
		owner, _ := m.resolvePerson(st, a.Owner)
		current := m.currentSessionPrincipal(st, r)
		if current.ID == "" || current.ID != p.ID || !ok || (owner.ID != current.ID && !m.crossOwnerAgentAdmin(current)) {
			return nil
		}
		found = true
		if a.Info.RevokedAt == nil {
			now := time.Now()
			a.Info.RevokedAt = &now
			st.Agents[req.ID] = a
			for k, v := range st.Sessions {
				if v.KeyID == req.ID {
					delete(st.Sessions, k)
				}
			}
			return st.appendChange(now, current.ID, "revoke", map[string]any{"id": req.ID, "owner": owner.ID})
		}
		return nil
	})
	if e != nil {
		m.fail(w, 503, "authentication_unavailable")
		return
	}
	if !found {
		m.fail(w, 404, "agent_not_found")
		return
	}
	jsonResponse(w, 200, map[string]bool{"ok": true})
}

// crossOwnerAgentAdmin may list and revoke other principals' keys. Builtin
// mode scopes users per product, so only an instance-wide human admin
// qualifies there; local and OIDC keep the role-based rule.
func (m *Manager) crossOwnerAgentAdmin(p Principal) bool {
	if m.config.Mode == "builtin" {
		return isInstanceAdmin(p)
	}
	return p.Kind == "human" && p.Role == "admin" && intersects(p.Permissions, []string{"admin"})
}
