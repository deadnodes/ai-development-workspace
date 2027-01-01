package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/time/rate"
)

const testTenant = "11111111-2222-3333-4444-555555555555"
const testEntraIssuer = "https://login.microsoftonline.com/" + testTenant + "/v2.0"
const testKeycloakIssuer = "https://keycloak.example/realms/main"

// fakeProviders answers for the real provider addresses, so the presets are
// tested with the issuers they produce.
type fakeProviders struct {
	t      *testing.T
	key    *rsa.PrivateKey
	down   map[string]bool
	claims map[string]any
	calls  int
	// The last authorization request, checked again at the token endpoint.
	nonce, challenge, redirect string
}

func (f *fakeProviders) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	issuer := ""
	for _, known := range []string{googleIssuer, testEntraIssuer, testKeycloakIssuer} {
		if strings.HasPrefix(r.URL.String(), known+"/") {
			issuer = known
		}
	}
	switch {
	case issuer == "" || f.down[issuer]:
		w.WriteHeader(503)
	case strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration"):
		jsonResponse(w, 200, map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	case strings.HasSuffix(r.URL.Path, "/keys"):
		jsonResponse(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &f.key.PublicKey, KeyID: "test", Algorithm: "RS256", Use: "sig"}}})
	case strings.HasSuffix(r.URL.Path, "/token"):
		_ = r.ParseForm()
		v := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(v[:]) != f.challenge || r.PostForm.Get("redirect_uri") != f.redirect {
			w.WriteHeader(400)
			break
		}
		claims := map[string]any{"iss": issuer, "sub": "subject", "aud": "client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": f.nonce}
		maps.Copy(claims, f.claims)
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: f.key, KeyID: "test"}}, nil)
		if err != nil {
			return nil, err
		}
		payload, _ := json.Marshal(claims)
		signed, _ := signer.Sign(payload)
		token, _ := signed.CompactSerialize()
		jsonResponse(w, 200, map[string]any{"access_token": "secret", "token_type": "Bearer", "id_token": token})
	default:
		w.WriteHeader(404)
	}
	response := w.Result()
	response.Request = r
	return response, nil
}

func setProviderEnv(t *testing.T, extra map[string]string) {
	t.Helper()
	env := map[string]string{
		"RCP_AUTH_MODE": "oidc", "RCP_PUBLIC_URL": "https://rcp.example", "DATABASE_URL": "",
		"RCP_AUTH_FILE":                   filepath.Join(t.TempDir(), "auth.db"),
		"RCP_AUTH_ENCRYPTION_KEY":         base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
		"RCP_OIDC_PROVIDERS":              "entra, keycloak, google",
		"RCP_OIDC_ENTRA_TENANT_ID":        testTenant,
		"RCP_OIDC_ENTRA_CLIENT_ID":        "client",
		"RCP_OIDC_ENTRA_CLIENT_SECRET":    "entra-secret",
		"RCP_OIDC_ENTRA_ALLOWED_ROLES":    "rcp-user",
		"RCP_OIDC_ENTRA_ADMIN_ROLES":      "rcp-admin",
		"RCP_OIDC_KEYCLOAK_ISSUER_URL":    testKeycloakIssuer,
		"RCP_OIDC_KEYCLOAK_CLIENT_ID":     "client",
		"RCP_OIDC_KEYCLOAK_ALLOWED_ROLES": "rcp-user",
		"RCP_OIDC_GOOGLE_CLIENT_ID":       "client",
		"RCP_OIDC_GOOGLE_CLIENT_SECRET":   "google-secret",
		"RCP_OIDC_GOOGLE_ALLOWED_DOMAINS": "Example.com",
		"RCP_OIDC_GOOGLE_ALLOWED_EMAILS":  "guest@gmail.com,old@other.example",
		"RCP_OIDC_GOOGLE_ADMIN_EMAILS":    "boss@example.com",
	}
	maps.Copy(env, extra)
	for key, value := range env {
		t.Setenv(key, value)
	}
}

func providersManager(t *testing.T, extra map[string]string, down ...string) (*Manager, *fakeProviders, error) {
	t.Helper()
	setProviderEnv(t, extra)
	c, err := ConfigFromEnvForData(filepath.Join(t.TempDir(), "domain.db"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeProviders{t: t, key: key, down: map[string]bool{}}
	for _, issuer := range down {
		f.down[issuer] = true
	}
	m, err := New(oidc.ClientContext(context.Background(), &http.Client{Transport: f}), c)
	if err == nil {
		t.Cleanup(func() { _ = m.Close() })
	}
	return m, f, err
}

func (f *fakeProviders) call(m *Manager, method, path, body string, cookie *http.Cookie, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://rcp.example"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
		r.Header.Set("Origin", "https://rcp.example")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r = r.WithContext(oidc.ClientContext(r.Context(), &http.Client{Transport: f}))
	// Each request is a new peer: the limits are tested elsewhere.
	f.calls++
	r.RemoteAddr = fmt.Sprintf("192.0.2.1%d:1", f.calls)
	m.global.SetBurst(1000)
	m.global.SetLimit(rate.Inf)
	w := httptest.NewRecorder()
	m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })).ServeHTTP(w, r)
	return w
}

func (f *fakeProviders) start(m *Manager, path string) (url.Values, *http.Cookie) {
	f.t.Helper()
	w := f.call(m, "GET", path, "", nil, "")
	if w.Code != 302 {
		f.t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
	}
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		f.t.Fatal(err)
	}
	q := location.Query()
	f.nonce, f.challenge, f.redirect = q.Get("nonce"), q.Get("code_challenge"), q.Get("redirect_uri")
	return q, w.Result().Cookies()[0]
}

func (f *fakeProviders) signIn(m *Manager, provider string, claims map[string]any) *httptest.ResponseRecorder {
	f.t.Helper()
	f.claims = claims
	q, cookie := f.start(m, "/auth/login?provider="+provider)
	return f.call(m, "GET", "/auth/callback/"+provider+"?code=valid&state="+q.Get("state"), "", cookie, "")
}

func sessionOf(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == sessionCookie && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatalf("no session: %d %s", w.Code, w.Body.String())
	return nil
}

func rolesClaims(provider, role string) map[string]any {
	if provider == "keycloak" {
		return map[string]any{"realm_access": map[string]any{"roles": []string{role}}}
	}
	return map[string]any{"roles": []string{role}}
}

// Every provider leads from a device code to a working key of that device.
func TestDeviceKeyThroughEachProvider(t *testing.T) {
	m, f, err := providersManager(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	people := map[string]bool{}
	for provider, claims := range map[string]map[string]any{
		"entra":    rolesClaims("entra", "rcp-user"),
		"keycloak": rolesClaims("keycloak", "rcp-user"),
		"google":   {"iss": "accounts.google.com", "hd": "example.com", "email": "ann@example.com", "email_verified": true},
	} {
		device := parseBody(t, f.call(m, "POST", "/auth/device/code", `{"name":"laptop"}`, nil, ""))
		page, _ := url.Parse(device["verification_uri_complete"].(string))
		w := f.call(m, "GET", page.RequestURI(), "", nil, "")
		if w.Code != 303 {
			t.Fatalf("device page without a session: %d", w.Code)
		}
		w = f.call(m, "GET", w.Header().Get("Location"), "", nil, "")
		link := ""
		for _, part := range strings.Split(w.Body.String(), `href="`)[1:] {
			if href, _, _ := strings.Cut(part, `"`); strings.Contains(href, "provider="+provider) {
				link = strings.ReplaceAll(href, "&amp;", "&")
			}
		}
		if w.Code != 200 || strings.Count(w.Body.String(), "<a href=") != 3 || link == "" {
			t.Fatalf("choice of provider: %d %s", w.Code, w.Body.String())
		}
		f.claims = claims
		q, cookie := f.start(m, link)
		if q.Get("redirect_uri") != "https://rcp.example/auth/callback/"+provider || (q.Get("prompt") == "select_account") != (provider == "google") {
			t.Fatalf("authorization request of %s: %v", provider, q)
		}
		w = f.call(m, "GET", "/auth/callback/"+provider+"?code=valid&state="+q.Get("state"), "", cookie, "")
		if w.Code != 303 || w.Header().Get("Location") != page.RequestURI() {
			t.Fatalf("%s lost the device page: %d %q %s", provider, w.Code, w.Header().Get("Location"), w.Body.String())
		}
		session := sessionOf(t, w)
		if w = f.call(m, "POST", "/auth/device/approve", `{"user_code":"`+device["user_code"].(string)+`"}`, session, ""); w.Code != 200 {
			t.Fatalf("approve: %d %s", w.Code, w.Body.String())
		}
		w = f.call(m, "POST", "/auth/device/token", `{"grant_type":"`+deviceGrant+`","device_code":"`+device["device_code"].(string)+`"}`, nil, "")
		key, _ := parseBody(t, w)["access_token"].(string)
		if w = f.call(m, "GET", "/api/any", "", nil, key); w.Code != 204 {
			t.Fatalf("%s device key: %d %s", provider, w.Code, w.Body.String())
		}
		me := parseBody(t, f.call(m, "GET", "/auth/me", "", session, ""))
		people[me["user_id"].(string)] = true
	}
	if len(people) != 3 {
		t.Fatalf("one subject at three providers must be three people: %v", people)
	}
	// Google names its issuer with and without the scheme: still one person.
	w := f.signIn(m, "google", map[string]any{"iss": googleIssuer, "hd": "example.com", "email": "ann@example.com", "email_verified": true})
	if me := parseBody(t, f.call(m, "GET", "/auth/me", "", sessionOf(t, w), "")); !people[me["user_id"].(string)] {
		t.Fatal("the form of the Google issuer changed the person")
	}
}

func TestProviderAdmission(t *testing.T) {
	m, f, err := providersManager(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	google := func(hd, email string, verified any) map[string]any {
		claims := map[string]any{"email": email, "email_verified": verified, "roles": []string{"rcp-admin"}}
		if hd != "" {
			claims["hd"] = hd
		}
		return claims
	}
	for name, tc := range map[string]struct {
		provider string
		claims   map[string]any
		role     string
	}{
		"entra admin":                       {"entra", rolesClaims("entra", "rcp-admin"), "admin"},
		"entra without a role":              {"entra", map[string]any{"email": "boss@example.com", "email_verified": true, "hd": "example.com"}, ""},
		"entra groups overage":              {"entra", map[string]any{"_claim_names": map[string]any{"groups": "src1"}, "_claim_sources": map[string]any{"src1": map[string]any{"endpoint": "https://graph.example/getMemberObjects"}}}, ""},
		"keycloak ignores the entra claim":  {"keycloak", rolesClaims("entra", "rcp-user"), ""},
		"keycloak has no admin role":        {"keycloak", rolesClaims("keycloak", "rcp-admin"), ""},
		"google domain":                     {"google", google("example.com", "ann@example.com", true), "member"},
		"google admin":                      {"google", google("example.com", "Boss@Example.com", true), "admin"},
		"google gmail guest":                {"google", google("", "guest@gmail.com", true), "member"},
		"google other gmail":                {"google", google("", "stranger@gmail.com", true), ""},
		"google domain only in the address": {"google", google("", "ann@example.com", true), ""},
		"google admin without a domain":     {"google", google("", "boss@example.com", true), ""},
		"google address may be stale":       {"google", google("", "old@other.example", true), ""},
		"google unverified":                 {"google", google("", "guest@gmail.com", false), ""},
		"google verified as text":           {"google", google("", "guest@gmail.com", "true"), ""},
		"google other domain":               {"google", google("evil.example", "ann@evil.example", true), ""},
	} {
		t.Run(name, func(t *testing.T) {
			tc.claims["sub"] = name
			w := f.signIn(m, tc.provider, tc.claims)
			if tc.role == "" {
				want := "role_required"
				if tc.provider == "google" {
					want = "account_not_allowed"
				}
				if w.Code != 403 || parseBody(t, w)["error"] != want {
					t.Fatalf("admitted: %d %s", w.Code, w.Body.String())
				}
				return
			}
			me := parseBody(t, f.call(m, "GET", "/auth/me", "", sessionOf(t, w), ""))
			if got := me["principal"].(map[string]any)["role"]; got != tc.role {
				t.Fatalf("role %v", got)
			}
		})
	}
	admin := sessionOf(t, f.signIn(m, "entra", map[string]any{"sub": "entra admin", "roles": []string{"rcp-admin"}}))
	users := f.call(m, "GET", "/auth/users", "", admin, "").Body.String()
	if !strings.Contains(users, `"provider":"Microsoft Entra ID"`) || !strings.Contains(users, `"provider":"Google"`) {
		t.Fatalf("people without a provider: %s", users)
	}
}

func TestProviderAnswersStayApart(t *testing.T) {
	m, f, err := providersManager(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.claims = rolesClaims("entra", "rcp-user")
	for name, callback := range map[string]string{
		"another provider's path": "/auth/callback/keycloak?code=valid",
		"the unnamed path":        "/auth/callback?code=valid",
		"an unknown path":         "/auth/callback/other?code=valid",
		"another issuer":          "/auth/callback/entra?code=valid&iss=" + url.QueryEscape(testKeycloakIssuer),
	} {
		q, cookie := f.start(m, "/auth/login?provider=entra")
		w := f.call(m, "GET", callback+"&state="+q.Get("state"), "", cookie, "")
		if w.Code != 400 || parseBody(t, w)["error"] != "invalid_state" {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	q, cookie := f.start(m, "/auth/login?provider=entra")
	sessionOf(t, f.call(m, "GET", "/auth/callback/entra?code=valid&iss="+url.QueryEscape(testEntraIssuer)+"&state="+q.Get("state"), "", cookie, ""))
	// A hostile return address never reaches the page of choices.
	w := f.call(m, "GET", "/auth/login?provider=nope&return_to="+url.QueryEscape(`//evil.example/"><script>`), "", nil, "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "evil") || strings.Contains(w.Body.String(), "nope") {
		t.Fatalf("choices: %d %s", w.Code, w.Body.String())
	}
}

func TestOneUnreachableProviderLeavesTheOthers(t *testing.T) {
	m, f, err := providersManager(t, nil, testKeycloakIssuer)
	if err != nil {
		t.Fatal(err)
	}
	sessionOf(t, f.signIn(m, "entra", rolesClaims("entra", "rcp-user")))
	w := f.call(m, "GET", "/auth/login?provider=keycloak", "", nil, "")
	if w.Code != 503 || !strings.Contains(w.Body.String(), `href="/auth/login"`) || strings.Contains(w.Body.String(), "/auth/emergency") {
		t.Fatalf("unreachable provider: %d %s", w.Code, w.Body.String())
	}
	f.down[testKeycloakIssuer] = false
	m.providerByName("keycloak").lastDiscoveryAttempt = time.Time{}
	sessionOf(t, f.signIn(m, "keycloak", rolesClaims("keycloak", "rcp-user")))
	if _, _, err = providersManager(t, nil, testKeycloakIssuer, testEntraIssuer, googleIssuer); err == nil || err.Error() != "sign-in provider discovery failed: entra: http_503" {
		t.Fatalf("start without any provider: %v", err)
	}
}

func TestProviderConfigRefusals(t *testing.T) {
	for name, tc := range map[string]struct{ key, value, want string }{
		"misspelled rule":         {"RCP_OIDC_GOOGLE_ALLOWED_DOMAIN", "x.example", "RCP_OIDC_GOOGLE_ALLOWED_DOMAIN"},
		"roles for google":        {"RCP_OIDC_GOOGLE_ALLOWED_ROLES", "user", "RCP_OIDC_GOOGLE_ALLOWED_ROLES"},
		"email for entra":         {"RCP_OIDC_ENTRA_ALLOWED_EMAILS", "a@b.example", "RCP_OIDC_ENTRA_ALLOWED_EMAILS"},
		"single provider as well": {"RCP_OIDC_CLIENT_ID", "client", "RCP_OIDC_CLIENT_ID"},
		"common tenant":           {"RCP_OIDC_ENTRA_TENANT_ID", "common", "RCP_OIDC_ENTRA_TENANT_ID"},
		"tenant domain":           {"RCP_OIDC_ENTRA_TENANT_ID", "contoso.onmicrosoft.com", "RCP_OIDC_ENTRA_TENANT_ID"},
		"entra secret":            {"RCP_OIDC_ENTRA_CLIENT_SECRET", "", "RCP_OIDC_ENTRA_CLIENT_SECRET"},
		"no roles":                {"RCP_OIDC_KEYCLOAK_ALLOWED_ROLES", "", "roles"},
		"http issuer":             {"RCP_OIDC_KEYCLOAK_ISSUER_URL", "http://keycloak.example", "RCP_OIDC_KEYCLOAK_ISSUER_URL"},
		"all of gmail":            {"RCP_OIDC_GOOGLE_ALLOWED_DOMAINS", "gmail.com", "Gmail"},
		"wildcard domain":         {"RCP_OIDC_GOOGLE_ALLOWED_DOMAINS", "*", "RCP_OIDC_GOOGLE_ALLOWED_DOMAINS"},
		"not an address":          {"RCP_OIDC_GOOGLE_ADMIN_EMAILS", "boss", "RCP_OIDC_GOOGLE_ADMIN_EMAILS"},
		"google without email":    {"RCP_OIDC_GOOGLE_SCOPES", "openid profile", "RCP_OIDC_GOOGLE_SCOPES"},
		"duplicate name":          {"RCP_OIDC_PROVIDERS", "entra,keycloak,google,google", "duplicate"},
		"bad name":                {"RCP_OIDC_PROVIDERS", "entra,key-cloak,google", "RCP_OIDC_PROVIDERS"},
		"unknown kind":            {"RCP_OIDC_KEYCLOAK_KIND", "saml", "RCP_OIDC_KEYCLOAK_KIND"},
		"same issuer twice":       {"RCP_OIDC_KEYCLOAK_ISSUER_URL", googleIssuer, "issuer"},
		"same label twice":        {"RCP_OIDC_KEYCLOAK_LABEL", "Google", "RCP_OIDC_"},
		"builtin mode":            {"RCP_AUTH_MODE", "builtin", "builtin"},
		"no mode":                 {"RCP_AUTH_MODE", "", "explicit"},
		"shared emergency token":  {"RCP_AUTH_EMERGENCY_TOKEN", "google-secret-that-is-at-least-32-characters", "differ"},
	} {
		t.Run(name, func(t *testing.T) {
			extra := map[string]string{tc.key: tc.value}
			if name == "shared emergency token" {
				extra["RCP_OIDC_GOOGLE_CLIENT_SECRET"] = tc.value
			}
			setProviderEnv(t, extra)
			if _, err := ConfigFromEnvForData(""); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "-secret") {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	setProviderEnv(t, nil)
	if _, err := ConfigFromEnvForData(""); err != nil {
		t.Fatal(err)
	}
}
