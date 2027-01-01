package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

type timeoutUserInfoTransport struct{ base http.RoundTripper }

func (t timeoutUserInfoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/userinfo" {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return t.base.RoundTrip(r)
}

func TestScopesRefusalsAndDefault(t *testing.T) {
	c := configFor(t, "https://issuer.example")
	for _, scopes := range [][]string{{"profile", "email"}, {"openid", "openid"}, {"openid", "bad\"scope"}, {"openid", "bad'scope"}, {"openid", "bad\\scope"}, {"openid", "bad scope"}, {"openid", "é"}, {"openid", ""}} {
		c.Scopes = scopes
		if err := c.validate(); err == nil {
			t.Fatalf("accepted scopes %#v", scopes)
		}
	}
	c.Scopes = []string{"openid", "profile", "email"}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	f := newIssuer(t)
	m := makeManager(t, f, configFor(t, f.server.URL))
	_, _ = startLogin(t, m, f)
	if got := strings.Join(m.providers[0].oauth.Scopes, " "); got != "openid profile email" {
		t.Fatalf("default scopes %q", got)
	}
	t.Setenv("RCP_AUTH_MODE", "builtin")
	t.Setenv("RCP_OIDC_SCOPES", "openid")
	if _, err := ConfigFromEnvForData(""); err == nil || !strings.Contains(err.Error(), "RCP_OIDC") {
		t.Fatalf("builtin accepted scopes: %v", err)
	}
	t.Setenv("RCP_AUTH_MODE", "oidc")
	t.Setenv("RCP_OIDC_SCOPES", "openid\tprofile")
	if _, err := ConfigFromEnvForData(""); err == nil || !strings.Contains(err.Error(), "RCP_OIDC_SCOPES") {
		t.Fatalf("accepted tab separator: %v", err)
	}
}

func TestIdentityClaimsUserInfoAndRetention(t *testing.T) {
	f := newIssuer(t)
	f.publishUserInfo = true
	f.userinfo = map[string]any{"sub": "private-subject-123", "name": "Info Person", "email": "info@example.test", "realm_access": map[string]any{"roles": []string{"rcp-admin"}}}
	m := makeManager(t, f, configFor(t, f.server.URL))
	f.claims = map[string]any{"preferred_username": "Token Person", "email": " token@example.test "}
	cookie := loginHuman(t, m, f)
	me := parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "Token Person" || me["email"] != "token@example.test" {
		t.Fatalf("token claims: %#v", me)
	}
	if me["principal"].(map[string]any)["role"] != "member" {
		t.Fatal("UserInfo elevated role")
	}
	firstID := me["principal"].(map[string]any)["id"]
	if f.userinfoCalls != 0 {
		t.Fatal("UserInfo called despite complete token")
	}
	f.claims = map[string]any{"name": "Primary Person", "preferred_username": "Secondary Person", "email": "primary@example.test"}
	cookie = loginHuman(t, m, f)
	me = parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "Primary Person" {
		t.Fatalf("name priority: %#v", me)
	}
	f.claims = map[string]any{"name": "Token Name", "email": ""}
	cookie = loginHuman(t, m, f)
	me = parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "Token Name" || me["email"] != "info@example.test" {
		t.Fatalf("partial UserInfo fallback: %#v", me)
	}
	f.claims = map[string]any{"name": "", "preferred_username": "", "email": ""}
	cookie = loginHuman(t, m, f)
	me = parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "Info Person" || me["email"] != "info@example.test" || f.userinfoCalls != 2 {
		t.Fatalf("UserInfo fallback: %#v calls=%d", me, f.userinfoCalls)
	}
	f.userinfo = map[string]any{"sub": "another-subject", "name": "Wrong Person", "email": "wrong@example.test"}
	cookie = loginHuman(t, m, f)
	me = parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "Info Person" || me["email"] != "info@example.test" || me["principal"].(map[string]any)["id"] != firstID {
		t.Fatalf("different UserInfo subject overwrote values: %#v", me)
	}
	f.userinfoStatus = 500
	cookie = loginHuman(t, m, f)
	me = parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "Info Person" || me["email"] != "info@example.test" {
		t.Fatalf("UserInfo failure blocked/cleared sign-in: %#v", me)
	}
	f.userinfoStatus = 0
	state, flow := startLogin(t, m, f)
	client := f.server.Client()
	client.Transport = timeoutUserInfoTransport{base: client.Transport}
	m.userInfoTimeout = 20 * time.Millisecond
	started := time.Now()
	ctx := oidc.ClientContext(context.Background(), client)
	r := httptest.NewRequest("GET", "https://rcp.example/auth/callback?code=valid&state="+state, nil).WithContext(ctx)
	r.AddCookie(flow)
	w := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 303 {
		t.Fatalf("UserInfo timeout blocked sign-in: %d %s", w.Code, w.Body.String())
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("UserInfo delayed callback: %v", elapsed)
	}
	f.publishUserInfo = false
	// A later token without profile claims keeps the values already stored.
	cookie = loginHuman(t, m, f)
	me = parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "Info Person" || me["email"] != "info@example.test" {
		t.Fatalf("missing claims cleared values: %#v", me)
	}
	f.userinfoStatus = 500
	f.claims = map[string]any{"sub": "new-subject", "email": "new@example.test"}
	cookie = loginHuman(t, m, f)
	me = parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "" || me["email"] != "new@example.test" {
		t.Fatalf("missing name blocked sign-in: %#v", me)
	}
	f.userinfoStatus = 0
	f.userinfo = map[string]any{"sub": "new-subject", "name": "Info Person", "realm_access": map[string]any{"roles": []string{"rcp-admin"}}}
	f.claims = map[string]any{"sub": "new-subject", "realm_access": map[string]any{"roles": []string{"unrelated"}}}
	state, flow = startLogin(t, m, f)
	w = call(t, m, f, "GET", "/auth/callback?code=valid&state="+state, "", flow, "")
	if w.Code != 403 || parseBody(t, w)["error"] != "role_required" {
		t.Fatalf("UserInfo admitted roleless token: %d %s", w.Code, w.Body.String())
	}
}

func TestRolesClaimHasOneReading(t *testing.T) {
	const url = "https://rcp.example/claims/roles"
	admin, other := []string{"rcp-admin"}, []string{"unrelated"}
	nested := func(v any) map[string]any { return map[string]any{"roles": v} }
	for _, tc := range []struct {
		name, claim string
		claims      map[string]any
		want        string
	}{
		{"path", "realm_access.roles", map[string]any{"realm_access": nested(admin)}, "admin"},
		{"path with one string", "realm_access.roles", map[string]any{"realm_access": nested("rcp-admin")}, "admin"},
		{"top level name does not beat the path", "realm_access.roles", map[string]any{"realm_access.roles": admin, "realm_access": nested(other)}, ""},
		{"top level name does not replace a missing path", "realm_access.roles", map[string]any{"realm_access.roles": admin}, ""},
		{"URL name", url, map[string]any{url: admin}, "admin"},
		{"URL name is not a path", url, map[string]any{"https://rcp": map[string]any{"example/claims/roles": admin}}, ""},
		{"wrong type", "realm_access.roles", map[string]any{"realm_access": nested(42)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIssuer(t)
			c := configFor(t, f.server.URL)
			c.RolesClaim = tc.claim
			m := makeManager(t, f, c)
			f.claims = tc.claims
			if tc.claims["realm_access"] == nil {
				f.claims["realm_access"] = map[string]any{}
			}
			state, flow := startLogin(t, m, f)
			w := call(t, m, f, "GET", "/auth/callback?code=valid&state="+state, "", flow, "")
			if tc.want == "" {
				if w.Code != 403 || parseBody(t, w)["error"] != "role_required" {
					t.Fatalf("accepted: %d %s", w.Code, w.Body.String())
				}
				return
			}
			if w.Code != 303 {
				t.Fatalf("refused: %d %s", w.Code, w.Body.String())
			}
			for _, cookie := range w.Result().Cookies() {
				if cookie.Name == sessionCookie {
					me := parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
					if me["principal"].(map[string]any)["role"] != tc.want {
						t.Fatalf("role: %#v", me)
					}
					return
				}
			}
			t.Fatal("no session")
		})
	}
}

func TestEmailSanitizationAndPrivatePersistence(t *testing.T) {
	input := "  " + strings.Repeat("é", 199) + "\x00\nZmore"
	got := cleanProfileText(input)
	if len([]rune(got)) != 200 || !strings.HasSuffix(got, "Z") || strings.ContainsAny(got, "\x00\n") {
		t.Fatalf("email not clean: %q", got)
	}
	if got := cleanProfileText("a\xffb@example.test"); got != "ab@example.test" {
		t.Fatalf("invalid UTF-8: %q", got)
	}
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	updatePerson(t, m, func(st *authState) {
		st.Users["human/one"] = userRecord{ID: "human/one", Email: got, Name: "Person", CreatedAt: now}
	})
	var stored string
	updatePerson(t, m, func(st *authState) { stored = st.Users["human/one"].Email })
	if stored != got {
		t.Fatal("email lost in version 2 update")
	}
}
func TestProfileTextRejectsFormattingAndNonprintable(t *testing.T) {
	input := "  A\u202eB\u200bC\u0301\t\n D\xff  "
	if got := cleanProfileText(input); got != "ABĆ D" {
		t.Fatalf("profile text: %q", got)
	}
	if got := cleanProfileText(strings.Repeat("😀", 201)); len([]rune(got)) != 200 {
		t.Fatalf("profile limit: %d", len([]rune(got)))
	}
}

func TestOIDCCallbackStoresCleanNameAndEmail(t *testing.T) {
	f := newIssuer(t)
	m := makeManager(t, f, configFor(t, f.server.URL))
	f.claims = map[string]any{"name": "  A\u202eB\u200bC\t  ", "email": "  a\u202eb@example.test  "}
	cookie := loginHuman(t, m, f)
	me := parseBody(t, call(t, m, f, "GET", "/auth/me", "", cookie, ""))
	if me["name"] != "ABC" || me["email"] != "ab@example.test" {
		t.Fatalf("callback profile: %#v", me)
	}
}

func TestOIDCCallbackHTMLFailure(t *testing.T) {
	f := newIssuer(t)
	m := makeManager(t, f, configFor(t, f.server.URL))
	for _, tc := range []struct {
		code   string
		status int
		want   string
	}{
		{"invalid_state", 400, "Start again"},
		{"role_required", 403, "Your account has no role that allows access. Ask your administrator."},
		{"user_disabled", 403, "Your account is disabled."},
		{"invalid_identity", 401, "Please try again later."},
	} {
		r := httptest.NewRequest("GET", "https://rcp.example/auth/callback", nil)
		r.Header.Set("Accept", "text/html,application/xhtml+xml")
		w := httptest.NewRecorder()
		m.callbackFail(w, r, tc.status, tc.code)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) || !strings.Contains(w.Body.String(), `href="/auth/login"`) || !strings.Contains(w.Body.String(), tc.code) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("html %s: %d %s", tc.code, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "issuer.example") || strings.Contains(w.Body.String(), "<script") {
			t.Fatalf("unsafe callback HTML: %s", w.Body.String())
		}
		r.Header.Set("Accept", "application/json")
		w = httptest.NewRecorder()
		m.callbackFail(w, r, tc.status, tc.code)
		if w.Code != tc.status || parseBody(t, w)["error"] != tc.code {
			t.Fatalf("json %s: %d %s", tc.code, w.Code, w.Body.String())
		}
	}
	f.claims = map[string]any{"sub": "roleless", "realm_access": map[string]any{"roles": []string{"other"}}}
	state, flow := startLogin(t, m, f)
	r := httptest.NewRequest("GET", "https://rcp.example/auth/callback?code=valid&state="+state, nil)
	r.AddCookie(flow)
	r.Header.Set("Accept", "text/html")
	r = r.WithContext(oidc.ClientContext(r.Context(), f.server.Client()))
	w := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Sign-in was refused") || w.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("browser refusal: %d %s", w.Code, w.Body.String())
	}
}

func TestWildcardAdminCanDisableEmptyProducts(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	_, admin := seedPeople(t, m, now)
	updatePerson(t, m, func(st *authState) {
		u := st.Users["human/owner"]
		u.Products = []string{"*"}
		u.ProductsAssigned = true
		st.Users[u.ID] = u
		st.Users["human/empty"] = userRecord{ID: "human/empty", Role: "member", Products: []string{}, ProductsAssigned: true}
	})
	w := call(t, m, nil, "POST", "/auth/users/disable", `{"id":"human/empty"}`, admin, "")
	if w.Code != 200 {
		t.Fatalf("disable empty Products: %d %s", w.Code, w.Body.String())
	}
	w = call(t, m, nil, "POST", "/auth/users/enable", `{"id":"human/empty"}`, admin, "")
	if w.Code != 200 {
		t.Fatalf("enable empty Products: %d %s", w.Code, w.Body.String())
	}
	w = call(t, m, nil, "POST", "/auth/users/products", `{"id":"human/empty","products":[]}`, admin, "")
	if w.Code != 200 {
		t.Fatalf("retain empty Products: %d %s", w.Code, w.Body.String())
	}
}

func TestPeopleProductsRefusalsAndLiveRights(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	m.config.BootstrapToken = strings.Repeat("b", 40)
	_, admin := seedPeople(t, m, now)
	member := &http.Cookie{Name: sessionCookie, Value: "member-session"}
	agentToken := "rcpa_" + randomToken()
	fullToken := "rcpa_" + randomToken()
	updatePerson(t, m, func(st *authState) {
		st.Users["human/member"] = userRecord{ID: "human/member", Role: "member", Products: []string{"p", "q"}, Permissions: []string{"read"}, Name: "Member"}
		st.Sessions[hash(member.Value)] = session{PersonID: "human/member", Expires: now.Add(time.Hour)}
		st.Agents["agent/member"] = agentRecord{Info: agent{ID: "agent/member", Name: "Agent", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: "human/member", Verifier: hash(agentToken)}
		st.Agents["agent/full"] = agentRecord{Info: agent{ID: "agent/full", Name: "Full agent", Products: []string{"p", "q"}, Permissions: []string{"read"}}, Owner: "human/member", Verifier: hash(fullToken)}
	})
	post := func(cookie *http.Cookie, token, body string) *httptest.ResponseRecorder {
		return call(t, m, nil, "POST", "/auth/users/products", body, cookie, token)
	}
	for _, tc := range []struct {
		name, body string
		cookie     *http.Cookie
		token      string
		status     int
		code       string
	}{
		{"anonymous", `{"id":"human/member","products":["p"]}`, nil, "", 401, "unauthorized"},
		{"member", `{"id":"human/owner","products":["p"]}`, member, "", 403, "admin_required"},
		{"agent", `{"id":"human/member","products":["p"]}`, nil, agentToken, 403, "admin_required"},
		{"service", `{"id":"human/member","products":["p"]}`, nil, m.config.BootstrapToken, 403, "admin_required"},
		{"self", `{"id":"human/owner","products":["p"]}`, admin, "", 400, "cannot_change_self"},
		{"missing_products", `{"id":"human/member"}`, admin, "", 400, "invalid_request"},
		{"null_products", `{"id":"human/member","products":null}`, admin, "", 400, "invalid_request"},
		{"both", `{"id":"human/member","products":[],"use_default":true}`, admin, "", 400, "invalid_request"},
		{"both_nonarray", `{"id":"human/member","products":{},"use_default":true}`, admin, "", 400, "invalid_request"},
		{"false_default", `{"id":"human/member","use_default":false}`, admin, "", 400, "invalid_request"},
		{"empty_entry", `{"id":"human/member","products":[""]}`, admin, "", 400, "invalid_products"},
		{"space", `{"id":"human/member","products":["bad name"]}`, admin, "", 400, "invalid_products"},
		{"control", `{"id":"human/member","products":["bad\nname"]}`, admin, "", 400, "invalid_products"},
		{"too_long", `{"id":"human/member","products":["` + strings.Repeat("a", 201) + `"]}`, admin, "", 400, "invalid_products"},
		{"oversized_body", `{"id":"human/member","products":["` + strings.Repeat("x", 512*1024) + `"]}`, admin, "", 400, "invalid_request"},
		{"too_many", func() string {
			b, _ := json.Marshal(map[string]any{"id": "human/member", "products": func() []string {
				v := make([]string, 201)
				for i := range v {
					v[i] = "p"
				}
				return v
			}()})
			return string(b)
		}(), admin, "", 400, "invalid_products"},
		{"missing", `{"id":"human/unknown","products":["p"]}`, admin, "", 404, "user_not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := post(tc.cookie, tc.token, tc.body)
			if w.Code != tc.status || parseBody(t, w)["error"] != tc.code {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
	if w := post(admin, "", `{"id":"human/member","products":null,"use_default":true}`); w.Code != 200 {
		t.Fatalf("null products should leave use_default as the only operation: %d %s", w.Code, w.Body.String())
	}
	for _, products := range [][]string{{"p"}, {"p", "q"}} {
		b, _ := json.Marshal(map[string]any{"id": "human/member", "products": products})
		if w := post(admin, "", string(b)); w.Code != 200 {
			t.Fatalf("assign %v: %d %s", products, w.Code, w.Body.String())
		}
		me := parseBody(t, call(t, m, nil, "GET", "/auth/me", "", member, ""))["principal"].(map[string]any)
		if len(me["products"].([]any)) != len(products) {
			t.Fatalf("session rights: %#v", me)
		}
		a := parseBody(t, call(t, m, nil, "GET", "/auth/me", "", nil, agentToken))["principal"].(map[string]any)
		if len(a["products"].([]any)) != 1 || a["products"].([]any)[0] != "p" {
			t.Fatalf("agent widened: %#v", a)
		}
		full := parseBody(t, call(t, m, nil, "GET", "/auth/me", "", nil, fullToken))["principal"].(map[string]any)
		if len(full["products"].([]any)) != len(products) {
			t.Fatalf("agent did not lose/restore Product: %#v", full)
		}
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users["human/owner"]
		u.Products = []string{"p"}
		u.ProductsAssigned = true
		st.Users[u.ID] = u
	})
	for _, body := range []string{`{"id":"human/member","products":["p"]}`, `{"id":"human/member","use_default":true}`} {
		w := post(admin, "", body)
		if w.Code != 403 || parseBody(t, w)["error"] != "outside_your_products" {
			t.Fatalf("scoped admin changed wider person/default: %d %s", w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/auth/users/disable", "/auth/users/enable"} {
		w := call(t, m, nil, "POST", path, `{"id":"human/member"}`, admin, "")
		if w.Code != 403 || parseBody(t, w)["error"] != "outside_your_products" {
			t.Fatalf("scoped admin %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	selfEnable := call(t, m, nil, "POST", "/auth/users/enable", `{"id":"human/owner"}`, admin, "")
	if selfEnable.Code != 400 || parseBody(t, selfEnable)["error"] != "cannot_change_self" {
		t.Fatalf("self enable: %d %s", selfEnable.Code, selfEnable.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users["human/member"]
		u.Products = []string{"p"}
		u.ProductsAssigned = true
		st.Users[u.ID] = u
	})
	w := post(admin, "", `{"id":"human/member","products":["q"]}`)
	if w.Code != 403 || parseBody(t, w)["error"] != "outside_your_products" {
		t.Fatalf("assigned wider scope: %d %s", w.Code, w.Body.String())
	}
	w = post(admin, "", `{"id":"human/member","use_default":true}`)
	if w.Code != 403 || parseBody(t, w)["error"] != "outside_your_products" {
		t.Fatalf("default widened scope: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users["human/owner"]
		u.Products = []string{"p", "q"}
		u.ProductsAssigned = true
		st.Users[u.ID] = u
	})
	w = post(admin, "", `{"id":"human/member","use_default":true}`)
	if w.Code != 200 {
		t.Fatalf("default assignment: %d %s", w.Code, w.Body.String())
	}
	users := parseBody(t, call(t, m, nil, "GET", "/auth/users", "", admin, ""))["users"].([]any)
	for _, row := range users {
		u := row.(map[string]any)
		if u["id"] == "human/member" && u["products_assigned"] != false {
			t.Fatalf("default flag: %#v", u)
		}
	}
	staleRequest := httptest.NewRequest("POST", "https://rcp.example/auth/users/products", strings.NewReader(`{"id":"human/member","products":["p"]}`))
	staleRequest.Header.Set("Content-Type", "application/json")
	staleRequest.AddCookie(admin)
	stalePrincipal, _, _, err := m.authenticate(staleRequest)
	if err != nil || !m.peopleAdmin(stalePrincipal) {
		t.Fatalf("failed to capture current admin: %#v %v", stalePrincipal, err)
	}
	updatePerson(t, m, func(st *authState) { u := st.Users["human/owner"]; u.Role = "member"; st.Users[u.ID] = u })
	w = httptest.NewRecorder()
	m.peopleManage(w, staleRequest, stalePrincipal)
	if w.Code != 403 || parseBody(t, w)["error"] != "admin_required" {
		t.Fatalf("stale admin: %d %s", w.Code, w.Body.String())
	}
}

func TestNamesOnlyVisibleToHuman(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	m.config.BootstrapToken = strings.Repeat("b", 40)
	_, cookie := seedPeople(t, m, now)
	agentToken := "rcpa_" + randomToken()
	updatePerson(t, m, func(st *authState) {
		u := st.Users["human/owner"]
		u.Name = "<b>Alice</b>"
		u.Email = "alice@example.test"
		st.Users[u.ID] = u
		st.Users["human/foreign"] = userRecord{ID: "human/foreign", Name: "Foreign", Products: []string{"foreign"}}
		st.Users["human/disabled"] = userRecord{ID: "human/disabled", Name: "Disabled", Products: []string{}, ProductsAssigned: true, DisabledAt: &now}
		st.Users["human/unnamed"] = userRecord{ID: "human/unnamed", Products: []string{"p"}}
		st.Agents["agent/one"] = agentRecord{Info: agent{ID: "agent/one", Name: "<img src=x>", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: "human/owner", Verifier: hash(agentToken)}
		st.Agents["agent/disabled"] = agentRecord{Info: agent{ID: "agent/disabled", Name: "Former agent", Products: []string{"foreign"}}, Owner: "human/disabled"}
	})
	w := call(t, m, nil, "POST", "/auth/names", `{"ids":["human/owner","agent/one","human/foreign","human/disabled","agent/disabled","human/unnamed","human/missing"]}`, cookie, "")
	if w.Code != 200 {
		t.Fatalf("names: %d %s", w.Code, w.Body.String())
	}
	names := parseBody(t, w)["names"].(map[string]any)
	if len(names) != 5 || names["human/foreign"].(map[string]any)["name"] != "Foreign" || names["human/disabled"].(map[string]any)["name"] != "Disabled" || names["agent/disabled"].(map[string]any)["owner_name"] != "Disabled" || names["human/owner"].(map[string]any)["name"] != "<b>Alice</b>" || names["agent/one"].(map[string]any)["owner_name"] != "<b>Alice</b>" || strings.Contains(w.Body.String(), "alice@example.test") {
		t.Fatalf("names leak: %#v", names)
	}
	users := parseBody(t, call(t, m, nil, "GET", "/auth/users", "", cookie, ""))["users"].([]any)
	foundEmail := false
	for _, row := range users {
		u := row.(map[string]any)
		if u["id"] == "human/owner" {
			foundEmail = u["email"] == "alice@example.test"
		}
	}
	if !foundEmail {
		t.Fatal("admin user list omitted email")
	}
	agents := parseBody(t, call(t, m, nil, "GET", "/auth/agents", "", cookie, ""))["agents"].([]any)
	ownerNames := map[string]any{}
	for _, row := range agents {
		ownerNames[row.(map[string]any)["id"].(string)] = row.(map[string]any)["owner_name"]
	}
	if ownerNames["agent/one"] != "<b>Alice</b>" {
		t.Fatalf("admin agent owner name: %#v", agents)
	}
	updatePerson(t, m, func(st *authState) {
		st.Agents["agent/bootstrap"] = agentRecord{Info: agent{ID: "agent/bootstrap", Name: "Root key"}, Owner: "human/admin", Verifier: hash("unused-bootstrap")}
	})
	bootstrap := parseBody(t, call(t, m, nil, "POST", "/auth/names", `{"ids":["agent/bootstrap"]}`, cookie, ""))["names"].(map[string]any)["agent/bootstrap"]
	if bootstrap == nil || bootstrap.(map[string]any)["name"] != "Root key" || bootstrap.(map[string]any)["owner_name"] != "" {
		t.Fatalf("agent of a person without a record: %#v", bootstrap)
	}
	agentMe := parseBody(t, call(t, m, nil, "GET", "/auth/me", "", nil, agentToken))
	if _, ok := agentMe["name"]; ok {
		t.Fatalf("agent me disclosed name: %#v", agentMe)
	}
	if _, ok := agentMe["email"]; ok {
		t.Fatalf("agent me disclosed email: %#v", agentMe)
	}
	ids := make([]string, 200)
	for i := range ids {
		ids[i] = "human/owner"
	}
	batch, _ := json.Marshal(map[string]any{"ids": ids})
	if got := call(t, m, nil, "POST", "/auth/names", string(batch), cookie, ""); got.Code != 200 {
		t.Fatalf("200 ids refused: %d %s", got.Code, got.Body.String())
	}
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		token  string
		body   string
		status int
	}{
		{"agent", nil, agentToken, `{"ids":["human/owner"]}`, 403},
		{"service", nil, m.config.BootstrapToken, `{"ids":["human/owner"]}`, 403},
		{"anonymous", nil, "", `{"ids":["human/owner"]}`, 401},
		{"empty", cookie, "", `{"ids":[]}`, 400},
		{"too_many", cookie, "", func() string {
			v := make([]string, 201)
			for i := range v {
				v[i] = "human/owner"
			}
			b, _ := json.Marshal(map[string]any{"ids": v})
			return string(b)
		}(), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := call(t, m, nil, "POST", "/auth/names", tc.body, tc.cookie, tc.token)
			if got.Code != tc.status {
				t.Fatalf("%d %s", got.Code, got.Body.String())
			}
		})
	}
	r := httptest.NewRequest("POST", "https://rcp.example/auth/names", strings.NewReader(`{"ids":["human/owner"]}`))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(cookie)
	csrf := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(csrf, r)
	if csrf.Code != 403 || parseBody(t, csrf)["error"] != "csrf_failed" {
		t.Fatalf("names accepted missing CSRF: %d %s", csrf.Code, csrf.Body.String())
	}
}

func TestOIDCDeviceProductOutsideDefaultNeedsCurrentApproval(t *testing.T) {
	f := newIssuer(t)
	c := configFor(t, f.server.URL)
	c.Products = []string{"p"}
	m := makeManager(t, f, c)
	human := loginHuman(t, m, f)
	id := parseBody(t, call(t, m, f, "GET", "/auth/me", "", human, ""))["principal"].(map[string]any)["id"].(string)
	w := call(t, m, f, "POST", "/auth/device/code", `{"name":"agent","scope":"read","products":["q"]}`, nil, "")
	if w.Code != 200 {
		t.Fatalf("prechecked configured defaults: %d %s", w.Code, w.Body.String())
	}
	d := parseBody(t, w)
	w = call(t, m, f, "POST", "/auth/device/approve", `{"user_code":"`+d["user_code"].(string)+`"}`, human, "")
	if w.Code != 400 || parseBody(t, w)["error"] != "invalid_scope" {
		t.Fatalf("unassigned product approved: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users[id]
		u.Products = []string{"q"}
		u.ProductsAssigned = true
		st.Users[id] = u
	})
	w = call(t, m, f, "POST", "/auth/device/approve", `{"user_code":"`+d["user_code"].(string)+`"}`, human, "")
	if w.Code != 200 {
		t.Fatalf("assigned product refused: %d %s", w.Code, w.Body.String())
	}
}

func TestBuiltinProductsChange(t *testing.T) {
	m, _ := peopleManager(t, "builtin", 0)
	const memberID = "human/12345678"
	root := &http.Cookie{Name: sessionCookie, Value: "root-session"}
	member := &http.Cookie{Name: sessionCookie, Value: "member-session"}
	updatePerson(t, m, func(st *authState) {
		st.Users[memberID] = userRecord{ID: memberID, Name: "Member", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}}
		st.Sessions[hash(root.Value)] = session{PersonID: "human/admin", Expires: time.Now().Add(time.Hour)}
		st.Sessions[hash(member.Value)] = session{PersonID: memberID, Expires: time.Now().Add(time.Hour)}
	})
	w := call(t, m, nil, "POST", "/auth/users/products", `{"id":"human/12345678","products":["q"]}`, root, "")
	if w.Code != 200 {
		t.Fatalf("builtin assignment: %d %s", w.Code, w.Body.String())
	}
	me := parseBody(t, call(t, m, nil, "GET", "/auth/me", "", member, ""))["principal"].(map[string]any)
	if got := me["products"].([]any); len(got) != 1 || got[0] != "q" {
		t.Fatalf("builtin session unchanged: %#v", me)
	}
	maximum := make([]string, 200)
	for i := range maximum {
		maximum[i] = strings.Repeat("😀", 200)
	}
	boundary, _ := json.Marshal(map[string]any{"id": memberID, "products": maximum})
	w = call(t, m, nil, "POST", "/auth/users/products", string(boundary), root, "")
	if w.Code != 200 {
		t.Fatalf("valid 200 by 200 product list refused: %d %s", w.Code, w.Body.String())
	}
	w = call(t, m, nil, "POST", "/auth/users/products", `{"id":"human/12345678","products":[]}`, root, "")
	if w.Code != 200 {
		t.Fatalf("builtin default: %d %s", w.Code, w.Body.String())
	}
	me = parseBody(t, call(t, m, nil, "GET", "/auth/me", "", member, ""))["principal"].(map[string]any)
	if got := me["products"].([]any); len(got) != 0 {
		t.Fatalf("builtin empty scope: %#v", me)
	}
	w = call(t, m, nil, "POST", "/auth/users/products", `{"id":"human/12345678","use_default":true}`, root, "")
	if w.Code != 400 || parseBody(t, w)["error"] != "invalid_request" {
		t.Fatalf("builtin accepted default: %d %s", w.Code, w.Body.String())
	}
}

func TestAgentWarningOmitsOwnerProfile(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	token, _ := seedPeople(t, m, now)
	const name, email = "Unique Owner Profile", "unique.owner@example.test"
	updatePerson(t, m, func(st *authState) { u := st.Users["human/owner"]; u.Name = name; u.Email = email; st.Users[u.ID] = u })
	m.now = func() time.Time { return now.Add(20 * time.Hour) }
	r := httptest.NewRequest("GET", "https://rcp.example/api/state", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	p, _, _, err := m.authenticate(r)
	if err != nil || p.AgentAccessWarning == nil {
		t.Fatalf("warning missing: %#v %v", p, err)
	}
	if strings.Contains(p.AgentAccessWarning.Message, name) || strings.Contains(p.AgentAccessWarning.Message, email) {
		t.Fatalf("warning leaked profile: %#v", p.AgentAccessWarning)
	}
}
