package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
	"golang.org/x/time/rate"
)

type testIssuer struct {
	server           *httptest.Server
	key              *rsa.PrivateKey
	nonce, challenge string
	claims           map[string]any
	mu               sync.Mutex
	pkceVerified     bool
	publishUserInfo  bool
	userinfo         map[string]any
	userinfoStatus   int
	userinfoCalls    int
}

func newIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	f := &testIssuer{key: key}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			metadata := map[string]any{"issuer": f.server.URL, "authorization_endpoint": f.server.URL + "/authorize", "token_endpoint": f.server.URL + "/token", "jwks_uri": f.server.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}}
			if f.publishUserInfo {
				metadata["userinfo_endpoint"] = f.server.URL + "/userinfo"
			}
			jsonResponse(w, 200, metadata)
		case "/userinfo":
			f.userinfoCalls++
			if r.Header.Get("Authorization") != "Bearer provider-secret-not-persisted" {
				w.WriteHeader(401)
				return
			}
			if f.userinfoStatus != 0 {
				w.WriteHeader(f.userinfoStatus)
				return
			}
			jsonResponse(w, 200, f.userinfo)
		case "/keys":
			jsonResponse(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &f.key.PublicKey, KeyID: "test", Algorithm: "RS256", Use: "sig"}}})
		case "/token":
			_ = r.ParseForm()
			v := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if r.PostForm.Get("code") != "valid" || base64.RawURLEncoding.EncodeToString(v[:]) != f.challenge || r.PostForm.Get("redirect_uri") != "https://rcp.example/auth/callback" {
				jsonResponse(w, 400, map[string]string{"error": "invalid_grant"})
				return
			}
			f.pkceVerified = true
			claims := map[string]any{"iss": f.server.URL, "sub": "private-subject-123", "aud": "rcp-test", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": f.nonce, "realm_access": map[string]any{"roles": []string{"rcp-user"}}}
			for k, v := range f.claims {
				claims[k] = v
			}
			signer, e := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: f.key, KeyID: "test"}}, nil)
			if e != nil {
				t.Error(e)
				return
			}
			payload, _ := json.Marshal(claims)
			obj, _ := signer.Sign(payload)
			signed, _ := obj.CompactSerialize()
			jsonResponse(w, 200, map[string]any{"access_token": "provider-secret-not-persisted", "token_type": "Bearer", "id_token": signed})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}
func configFor(t *testing.T, issuer string) Config {
	t.Helper()
	return Config{Mode: "oidc", PublicURL: "https://rcp.example", IssuerURL: issuer, ClientID: "rcp-test", RolesClaim: "realm_access.roles", AllowedRoles: []string{"rcp-user"}, AdminRoles: []string{"rcp-admin"}, Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db"), SessionTTL: time.Hour}
}

func TestBuiltinBootstrapUsersKeysDisableAndRestart(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("b", 40), Products: []string{"p"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db"), SessionTTL: time.Hour}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	badLogin := httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token=wrong&return_to=%2F"))
	badLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badLogin.Header.Set("Origin", c.PublicURL)
	badLogin.RemoteAddr = "127.0.0.1:1000"
	badW := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(badW, badLogin)
	if badW.Code != 401 || !strings.HasPrefix(badW.Header().Get("Content-Type"), "text/html") || !strings.Contains(badW.Body.String(), "Invalid token.") || !strings.Contains(badW.Body.String(), `name="return_to" value="/"`) {
		t.Fatalf("bad token login: %d %s", badW.Code, badW.Body.String())
	}
	root := httptest.NewRequest("GET", c.PublicURL+"/", nil)
	root.RemoteAddr = "127.0.0.1:1000"
	rootW := httptest.NewRecorder()
	m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })).ServeHTTP(rootW, root)
	if rootW.Code != 303 || !strings.HasPrefix(rootW.Header().Get("Location"), "/auth/login") {
		t.Fatalf("root not redirected to login: %d %s", rootW.Code, rootW.Header().Get("Location"))
	}
	login := httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token="+c.BootstrapToken+"&return_to=%2F"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login.Header.Set("Origin", c.PublicURL)
	login.RemoteAddr = "127.0.0.1:1000"
	w := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, login)
	if w.Code != 303 {
		t.Fatalf("bootstrap login %d %s", w.Code, w.Body.String())
	}
	cookie := w.Result().Cookies()[0]
	w = call(t, m, nil, "GET", "/auth/me", "", cookie, "")
	if w.Code != 200 || parseBody(t, w)["auth_mode"] != "builtin" {
		t.Fatalf("me %d %s", w.Code, w.Body.String())
	}
	principal := parseBody(t, w)["principal"].(map[string]any)
	if got := principal["products"].([]any); len(got) != 1 || got[0] != "*" {
		t.Fatalf("bootstrap product scope: %#v", got)
	}
	w = call(t, m, nil, "POST", "/auth/keys", `{"name":"bootstrap-key","products":["*"],"permissions":["read"]}`, cookie, "")
	if w.Code != 201 {
		t.Fatalf("bootstrap wildcard key: %d %s", w.Code, w.Body.String())
	}
	if got := parseBody(t, w)["agent"].(map[string]any)["products"].([]any); len(got) != 1 || got[0] != "*" {
		t.Fatalf("bootstrap key product scope: %#v", got)
	}
	w = call(t, m, nil, "POST", "/auth/users", `{"name":"member","role":"member","permissions":["read"]}`, cookie, "")
	if w.Code != 201 {
		t.Fatalf("create user %d %s", w.Code, w.Body.String())
	}
	user := parseBody(t, w)
	if got := user["products"].([]any); len(got) != 1 || got[0] != "p" {
		t.Fatalf("new user default product scope: %#v", got)
	}
	// An explicit empty list is none, never the configured default, for both roles.
	for _, role := range []string{"member", "admin"} {
		w = call(t, m, nil, "POST", "/auth/users", `{"name":"none","role":"`+role+`","products":[],"permissions":["read"]}`, cookie, "")
		if w.Code != 201 || len(parseBody(t, w)["products"].([]any)) != 0 {
			t.Fatalf("explicit empty product scope for %s: %d %s", role, w.Code, w.Body.String())
		}
		if w = call(t, m, nil, "POST", "/auth/keys", `{"name":"none","user_id":"`+parseBody(t, w)["id"].(string)+`","products":["*"],"permissions":["read"]}`, cookie, ""); w.Code != 400 {
			t.Fatalf("key wider than an empty person %s: %d %s", role, w.Code, w.Body.String())
		}
	}
	id := user["id"].(string)
	w = call(t, m, nil, "POST", "/auth/keys", `{"name":"key","user_id":"`+id+`","products":["p"],"permissions":["read"],"sign_in":true}`, cookie, "")
	if w.Code != 201 {
		t.Fatalf("create key %d %s", w.Code, w.Body.String())
	}
	token := parseBody(t, w)["token"].(string)
	w = call(t, m, nil, "POST", "/auth/keys", `{"name":"too-wide","user_id":"`+id+`","products":["p"],"permissions":["deploy"]}`, cookie, "")
	if w.Code != 400 {
		t.Fatalf("key exceeded owner scope: %d", w.Code)
	}
	r := httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token="+url.QueryEscape(token)+"&return_to=%2F"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", c.PublicURL)
	r.RemoteAddr = "127.0.0.1:1000"
	w = httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 303 {
		t.Fatalf("user key login %d", w.Code)
	}
	memberCookie := w.Result().Cookies()[0]
	// A user API key without sign_in stays agent-only and cannot mint a browser session.
	apiKeyResp := call(t, m, nil, "POST", "/auth/keys", `{"name":"agent-only","user_id":"`+id+`","products":["p"],"permissions":["read"]}`, cookie, "")
	apiToken := parseBody(t, apiKeyResp)["token"].(string)
	apiLogin := httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token="+url.QueryEscape(apiToken)))
	apiLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	apiLogin.Header.Set("Origin", c.PublicURL)
	apiLogin.RemoteAddr = "127.0.0.1:1000"
	apiLoginW := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(apiLoginW, apiLogin)
	if apiLoginW.Code != 401 {
		t.Fatalf("agent key opened human session: %d", apiLoginW.Code)
	}
	if got := intersection([]string{"p"}, []string{"*"}); len(got) != 1 || got[0] != "p" {
		t.Fatalf("wildcard intersection: %#v", got)
	}
	w = call(t, m, nil, "GET", "/auth/users", "", memberCookie, "")
	if w.Code != 403 {
		t.Fatalf("member listed users: %d", w.Code)
	}
	if got := call(t, m, nil, "GET", "/api/state", "", nil, token); got.Code != 200 {
		t.Fatalf("issued key rejected: %d %s", got.Code, got.Body.String())
	}
	// Revoking the key invalidates browser sessions created by that key.
	keyID := ""
	_ = m.store.update(context.Background(), func(st *authState) error {
		for k, v := range st.Agents {
			if v.Verifier == hash(token) {
				keyID = k
			}
		}
		return nil
	})
	if keyID == "" {
		t.Fatal("sign-in key record missing")
	}
	if got := call(t, m, nil, "POST", "/auth/agents/revoke", `{"id":"`+keyID+`"}`, cookie, ""); got.Code != 200 {
		t.Fatalf("revoke sign-in key: %d", got.Code)
	}
	if got := call(t, m, nil, "GET", "/auth/me", "", memberCookie, ""); got.Code != 401 {
		t.Fatalf("revoked key session remains active: %d", got.Code)
	}
	w = call(t, m, nil, "POST", "/auth/users/disable", `{"id":"`+id+`"}`, cookie, "")
	if w.Code != 200 {
		t.Fatalf("disable %d %s", w.Code, w.Body.String())
	}
	r = httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token="+url.QueryEscape(token)+"&return_to=%2F"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", c.PublicURL)
	r.RemoteAddr = "127.0.0.1:1000"
	w = httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("disabled key login %d", w.Code)
	}
	r = httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token="+url.QueryEscape(c.BootstrapToken)))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = "127.0.0.1:1000"
	w = httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("missing origin accepted: %d", w.Code)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m2, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m2.Close()
	w = call(t, m2, nil, "GET", "/auth/users", "", cookie, "")
	if w.Code != 200 {
		t.Fatalf("users not persisted across restart: %d %s", w.Code, w.Body.String())
	}
}

func TestBuiltinConfigValidation(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("x", 32), EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db"), SessionTTL: time.Hour}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Config){"public-url": func(v *Config) { v.PublicURL = "http://rcp.example" }, "bootstrap": func(v *Config) { v.BootstrapToken = "short" }, "encryption": func(v *Config) { v.EncryptionKey = []byte("short") }, "storage": func(v *Config) { v.FilePath = "" }, "oidc-vars": func(v *Config) { v.IssuerURL = "https://issuer.example" }} {
		t.Run(name, func(t *testing.T) {
			v := c
			mutate(&v)
			if err := v.validate(); err == nil {
				t.Fatal("invalid builtin config accepted")
			}
		})
	}
}
func makeManager(t *testing.T, f *testIssuer, c Config) *Manager {
	t.Helper()
	m, e := New(oidc.ClientContext(context.Background(), f.server.Client()), c)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}
func call(t *testing.T, m *Manager, f *testIssuer, method, path, body string, cookie *http.Cookie, token string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "https://rcp.example"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:4321"
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
		r.Header.Set("Origin", "https://rcp.example")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if f != nil {
		r = r.WithContext(oidc.ClientContext(r.Context(), f.server.Client()))
	}
	w := httptest.NewRecorder()
	m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := FromContext(r.Context())
		jsonResponse(w, 200, map[string]any{"principal": p, "authenticated": ok})
	})).ServeHTTP(w, r)
	return w
}
func parseBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var b map[string]any
	if e := json.Unmarshal(w.Body.Bytes(), &b); e != nil {
		t.Fatalf("invalid JSON %s: %v", w.Body.String(), e)
	}
	return b
}
func startLogin(t *testing.T, m *Manager, f *testIssuer) (string, *http.Cookie) {
	t.Helper()
	w := call(t, m, f, "GET", "/auth/login?return_to=%2F", "", nil, "")
	if w.Code != 302 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	u, e := url.Parse(w.Header().Get("Location"))
	if e != nil {
		t.Fatal(e)
	}
	f.nonce = u.Query().Get("nonce")
	f.challenge = u.Query().Get("code_challenge")
	if u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("missing S256 PKCE")
	}
	return u.Query().Get("state"), w.Result().Cookies()[0]
}
func loginHuman(t *testing.T, m *Manager, f *testIssuer) *http.Cookie {
	t.Helper()
	state, cookie := startLogin(t, m, f)
	w := call(t, m, f, "GET", "/auth/callback?code=valid&state="+state, "", cookie, "")
	if w.Code != 303 {
		t.Fatalf("callback: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Fatal("unsafe cookie")
			}
			return c
		}
	}
	t.Fatal("missing session")
	return nil
}
func TestOIDCChecksAndCookieSecurity(t *testing.T) {
	f := newIssuer(t)
	for _, tc := range []struct {
		name                    string
		claims                  map[string]any
		mutateState, mutatePKCE bool
		want                    int
	}{{"valid", nil, false, false, 303}, {"issuer", map[string]any{"iss": "https://attacker.example"}, false, false, 401}, {"audience", map[string]any{"aud": "other-client"}, false, false, 401}, {"nonce", map[string]any{"nonce": "wrong"}, false, false, 401}, {"expired", map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}, false, false, 401}, {"no-role", map[string]any{"realm_access": map[string]any{"roles": []string{"unrelated"}}}, false, false, 403}, {"state", nil, true, false, 400}, {"pkce", nil, false, true, 401}} {
		t.Run(tc.name, func(t *testing.T) {
			m := makeManager(t, f, configFor(t, f.server.URL))
			f.claims = tc.claims
			state, cookie := startLogin(t, m, f)
			if tc.mutateState {
				state = "wrong"
			}
			if tc.mutatePKCE {
				f.challenge = "wrong"
			}
			w := call(t, m, f, "GET", "/auth/callback?code=valid&state="+state, "", cookie, "")
			if w.Code != tc.want {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
			if tc.want == 401 {
				want := "invalid_identity"
				if tc.name == "pkce" {
					want = "invalid_code"
				}
				if body := parseBody(t, w); body["error"] != want || body["login_command"] != nil {
					t.Fatalf("callback error: %#v", body)
				}
			}
			if tc.want == 303 && !f.pkceVerified {
				t.Fatal("PKCE not verified")
			}
			if tc.want == 303 {
				replay := call(t, m, f, "GET", "/auth/callback?code=valid&state="+state, "", cookie, "")
				if replay.Code != 400 {
					t.Fatal("callback replay accepted")
				}
			}
		})
	}
}

type callbackTokenTransport func(*http.Request) (*http.Response, error)

func (f callbackTokenTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOIDCCallbackProviderRefusals(t *testing.T) {
	c := Config{Mode: "oidc", PublicURL: "https://rcp.example", EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
	store, err := openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{config: c, store: store, providers: []*identityProvider{{oauth: oauth2.Config{ClientID: "client", RedirectURL: c.PublicURL + "/auth/callback", Scopes: []string{"openid", "profile", "email"}, Endpoint: oauth2.Endpoint{TokenURL: "https://invalid.example/token"}}}}}
	t.Cleanup(func() { _ = m.Close() })
	startFlow := func() (string, *http.Cookie) {
		t.Helper()
		state := randomToken()
		if err := m.store.update(context.Background(), func(st *authState) error {
			st.Flows[hash(state)] = loginFlow{Nonce: "nonce", Verifier: "verifier", Expires: time.Now().Add(time.Minute)}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return state, &http.Cookie{Name: flowCookie, Value: state}
	}
	tokenCalls := 0
	client := &http.Client{Transport: callbackTokenTransport(func(*http.Request) (*http.Response, error) {
		tokenCalls++
		return nil, http.ErrUseLastResponse
	})}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	request := func(state, providerError, accept string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		u := "/auth/callback?" + url.Values{
			"state":             {state},
			"code":              {"valid"},
			"error":             {providerError},
			"error_description": {"<script>secret description</script>"},
			"error_uri":         {"https://invalid.example/<script>"},
		}.Encode()
		r := httptest.NewRequest("GET", "https://rcp.example"+u, nil)
		r.Header.Set("Accept", accept)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r = r.WithContext(context.WithValue(r.Context(), oauth2.HTTPClient, client))
		w := httptest.NewRecorder()
		m.callback(w, r)
		return w
	}
	state, cookie := startFlow()
	logs.Reset()
	w := request("wrong", "invalid_scope", "application/json", cookie)
	if w.Code != 400 || parseBody(t, w)["error"] != "invalid_state" || logs.Len() != 0 {
		t.Fatalf("wrong state leaked provider error: %d %s %s", w.Code, w.Body.String(), logs.String())
	}
	if w = request("", "invalid_scope", "application/json", cookie); w.Code != 400 || parseBody(t, w)["error"] != "invalid_state" || logs.Len() != 0 {
		t.Fatalf("missing state leaked provider error: %d %s %s", w.Code, w.Body.String(), logs.String())
	}
	if w = request(state, "invalid_scope", "application/json", nil); w.Code != 400 || parseBody(t, w)["error"] != "invalid_state" || logs.Len() != 0 {
		t.Fatalf("missing cookie leaked provider error: %d %s %s", w.Code, w.Body.String(), logs.String())
	}
	missing := "missing-flow"
	if w = request(missing, "invalid_scope", "application/json", &http.Cookie{Name: flowCookie, Value: missing}); w.Code != 400 || parseBody(t, w)["error"] != "invalid_state" || logs.Len() != 0 {
		t.Fatalf("missing flow leaked provider error: %d %s %s", w.Code, w.Body.String(), logs.String())
	}
	for _, tc := range []struct {
		providerError, code, title, message, logCode string
		status                                       int
	}{
		{"invalid_scope", "invalid_scope", "Sign-in did not finish", "allow profile and email for this client or set RCP_OIDC_SCOPES=openid", "invalid_scope", 400},
		{"access_denied", "access_denied", "Sign-in was refused", "refused the sign-in or it was cancelled", "access_denied", 403},
		{"server_error", "provider_error", "Sign-in did not finish", "administrator can see the error code in the server log", "server_error", 400},
		{"<script>hostile</script>", "provider_error", "Sign-in did not finish", "administrator can see the error code in the server log", "unrecognized", 400},
		{strings.Repeat("a", 65), "provider_error", "Sign-in did not finish", "administrator can see the error code in the server log", "unrecognized", 400},
	} {
		t.Run(tc.code+"/"+tc.logCode, func(t *testing.T) {
			state, cookie := startFlow()
			beforeCalls := tokenCalls
			logs.Reset()
			w := request(state, tc.providerError, "text/html", cookie)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.title) || !strings.Contains(w.Body.String(), tc.message) || !strings.Contains(w.Body.String(), tc.code) {
				t.Fatalf("HTML refusal: %d %s", w.Code, w.Body.String())
			}
			for _, c := range w.Result().Cookies() {
				if c.Name == sessionCookie {
					t.Fatal("refusal set session cookie")
				}
			}
			if tokenCalls != beforeCalls {
				t.Fatal("refusal with code called token endpoint")
			}
			if !strings.Contains(logs.String(), "error="+tc.logCode) || tc.code == "invalid_scope" && !strings.Contains(logs.String(), "scopes=\"openid profile email\"") || strings.Contains(logs.String(), "secret description") || strings.Contains(logs.String(), tc.providerError) && tc.logCode == "unrecognized" || strings.Contains(w.Body.String(), "<script>") || strings.Contains(w.Body.String(), "secret description") || strings.Contains(w.Body.String(), "hostile") || strings.Contains(w.Body.String(), "error_uri") {
				t.Fatalf("unsafe refusal output: %s / %s", w.Body.String(), logs.String())
			}
			logs.Reset()
			replay := request(state, tc.providerError, "application/json", cookie)
			if replay.Code != 400 || parseBody(t, replay)["error"] != "invalid_state" || logs.Len() != 0 {
				t.Fatalf("flow reused: %d %s", replay.Code, replay.Body.String())
			}
		})
	}
	state, cookie = startFlow()
	flowHash := hash(state)
	if err := m.store.update(context.Background(), func(st *authState) error {
		flow := st.Flows[flowHash]
		flow.Expires = time.Now().Add(-time.Minute)
		st.Flows[flowHash] = flow
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	w = request(state, "invalid_scope", "application/json", cookie)
	if w.Code != 400 || parseBody(t, w)["error"] != "invalid_state" || logs.Len() != 0 {
		t.Fatalf("expired state leaked provider error: %d %s %s", w.Code, w.Body.String(), logs.String())
	}
	state, cookie = startFlow()
	logs.Reset()
	w = request(state, "<script>hostile</script>", "application/json", cookie)
	if w.Code != 400 || parseBody(t, w)["error"] != "provider_error" || strings.Contains(w.Body.String(), "secret description") || strings.Contains(w.Body.String(), "hostile") || strings.Contains(w.Body.String(), "error_uri") || strings.Contains(logs.String(), state) || strings.Contains(logs.String(), "code=valid") || strings.Contains(logs.String(), "hostile") {
		t.Fatalf("unsafe JSON refusal: %d %s %s", w.Code, w.Body.String(), logs.String())
	}
	state, cookie = startFlow()
	beforeCalls := tokenCalls
	logs.Reset()
	duplicate := "/auth/callback?" + url.Values{"state": {state}, "code": {"valid"}, "error": {"", "invalid_scope"}}.Encode()
	r := httptest.NewRequest("GET", "https://rcp.example"+duplicate, nil)
	r.AddCookie(cookie)
	r = r.WithContext(context.WithValue(r.Context(), oauth2.HTTPClient, client))
	w = httptest.NewRecorder()
	m.callback(w, r)
	if w.Code != 400 || parseBody(t, w)["error"] != "invalid_scope" || tokenCalls != beforeCalls || !strings.Contains(logs.String(), "error=invalid_scope") {
		t.Fatalf("later nonempty provider error was bypassed: %d %s %s", w.Code, w.Body.String(), logs.String())
	}
	m.providers[0].oauth.Scopes = []string{"openid", "custom"}
	state, cookie = startFlow()
	logs.Reset()
	w = request(state, "invalid_scope", "application/json", cookie)
	if w.Code != 400 || parseBody(t, w)["error"] != "invalid_scope" || !strings.Contains(logs.String(), "scopes=\"openid custom\"") {
		t.Fatalf("configured scopes missing from warning: %d %s %s", w.Code, w.Body.String(), logs.String())
	}
}
func startDevice(t *testing.T, m *Manager, f *testIssuer) map[string]any {
	t.Helper()
	w := call(t, m, f, "POST", "/auth/device/code", `{"name":"Test agent","scope":"read write deploy"}`, nil, "")
	if w.Code != 200 {
		t.Fatalf("device code %d %s", w.Code, w.Body.String())
	}
	return parseBody(t, w)
}
func tokenBody(d map[string]any) string {
	b, _ := json.Marshal(map[string]any{"grant_type": deviceGrant, "device_code": d["device_code"]})
	return string(b)
}
func approve(t *testing.T, m *Manager, f *testIssuer, cookie *http.Cookie, d map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"user_code": d["user_code"]})
	w := call(t, m, f, "POST", "/auth/device/approve", string(b), cookie, "")
	if w.Code != 200 {
		t.Fatalf("approve %d %s", w.Code, w.Body.String())
	}
}
func TestDeviceConcurrentRecoveryRevokeLogoutAndRestart(t *testing.T) {
	f := newIssuer(t)
	c := configFor(t, f.server.URL)
	m := makeManager(t, f, c)
	human := loginHuman(t, m, f)
	d := startDevice(t, m, f)
	approve(t, m, f, human, d)
	m.global = rate.NewLimiter(rate.Inf, 100)
	m.limits = map[string]*rate.Limiter{"127.0.0.1": rate.NewLimiter(rate.Inf, 100)}
	var wg sync.WaitGroup
	tokens := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := call(t, m, f, "POST", "/auth/device/token", tokenBody(d), nil, "")
			if w.Code != 200 {
				t.Errorf("redeem %d %s", w.Code, w.Body.String())
				return
			}
			tokens <- parseBody(t, w)["access_token"].(string)
		}()
	}
	wg.Wait()
	close(tokens)
	var token string
	for v := range tokens {
		if token != "" && token != v {
			t.Fatal("recovery minted different token")
		}
		token = v
	}
	if token == "" {
		t.Fatal("no token")
	}
	w := call(t, m, f, "GET", "/auth/agents", "", human, "")
	list := parseBody(t, w)["agents"].([]any)
	if len(list) != 1 {
		t.Fatalf("got %d agents", len(list))
	}
	id := list[0].(map[string]any)["id"].(string)
	if w = call(t, m, f, "GET", "/api/state", "", nil, token); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w = call(t, m, f, "POST", "/auth/logout", "{}", human, ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w = call(t, m, f, "GET", "/api/state", "", human, ""); w.Code != 401 {
		t.Fatal("logout session still works")
	}
	if w = call(t, m, f, "GET", "/api/state", "", nil, token); w.Code != 200 {
		t.Fatal("logout revoked independent agent")
	}
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}
	disk, e := os.ReadFile(c.FilePath)
	if e != nil {
		t.Fatal(e)
	}
	for _, secret := range []string{token, "private-subject-123", "Test agent", d["device_code"].(string), human.Value} {
		if strings.Contains(string(disk), secret) {
			t.Fatalf("plaintext persisted: %s", secret)
		}
	}
	m2 := makeManager(t, f, c)
	if w = call(t, m2, f, "GET", "/api/state", "", nil, token); w.Code != 200 {
		t.Fatal("agent did not survive restart")
	}
	human2 := loginHuman(t, m2, f)
	w = call(t, m2, f, "POST", "/auth/agents/revoke", `{"id":"`+id+`"}`, human2, "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call(t, m2, f, "GET", "/api/state", "", nil, token); w.Code != 401 {
		t.Fatal("revoked token accepted")
	}
	if w = call(t, m2, f, "POST", "/auth/device/token", tokenBody(d), nil, ""); parseBody(t, w)["error"] != "access_denied" {
		t.Fatal("recovered revoked token")
	}
}
func TestDevicePendingSlowdownExpiryDenialAndCSRF(t *testing.T) {
	f := newIssuer(t)
	m := makeManager(t, f, configFor(t, f.server.URL))
	human := loginHuman(t, m, f)
	d := startDevice(t, m, f)
	for _, want := range []string{"authorization_pending", "slow_down"} {
		w := call(t, m, f, "POST", "/auth/device/token", tokenBody(d), nil, "")
		if parseBody(t, w)["error"] != want {
			t.Fatal(w.Body.String())
		}
	}
	r := httptest.NewRequest("POST", "https://rcp.example/auth/device/approve", strings.NewReader(`{"user_code":"`+d["user_code"].(string)+`"}`))
	r.AddCookie(human)
	r.Header.Set("Origin", "https://attacker.example")
	w := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin approval allowed")
	}
	w = call(t, m, f, "POST", "/auth/device/deny", `{"user_code":"`+d["user_code"].(string)+`"}`, human, "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = call(t, m, f, "POST", "/auth/device/token", tokenBody(d), nil, "")
	if parseBody(t, w)["error"] != "access_denied" {
		t.Fatal(w.Body.String())
	}
	_ = m.store.update(context.Background(), func(st *authState) error {
		v := st.Devices[hash(d["device_code"].(string))]
		v.Expires = time.Now().Add(-time.Second)
		st.Devices[hash(d["device_code"].(string))] = v
		return nil
	})
	w = call(t, m, f, "POST", "/auth/device/token", tokenBody(d), nil, "")
	if parseBody(t, w)["error"] != "expired_token" {
		t.Fatal(w.Body.String())
	}
}
func TestScopeAndServiceCannotApprove(t *testing.T) {
	f := newIssuer(t)
	c := configFor(t, f.server.URL)
	c.Products = []string{"product-a"}
	c.BootstrapToken = strings.Repeat("b", 40)
	m := makeManager(t, f, c)
	// Product scope is now checked at approval, after the person is known.
	for _, body := range []string{`{"name":"bad","scope":"admin"}`} {
		w := call(t, m, f, "POST", "/auth/device/code", body, nil, "")
		if w.Code != 400 {
			t.Fatal("invalid scope accepted")
		}
	}
	w := call(t, m, f, "POST", "/auth/device/approve", `{"user_code":"ANY"}`, nil, c.BootstrapToken)
	if w.Code != 403 {
		t.Fatal("bootstrap can impersonate human")
	}
	w = call(t, m, f, "GET", "/auth/me", "", nil, c.BootstrapToken)
	p := parseBody(t, w)["principal"].(map[string]any)
	if p["kind"] != "service" {
		t.Fatal("wrong bootstrap kind")
	}
}
func TestConfigFailsClosedAndWrongKey(t *testing.T) {
	c := configFor(t, "https://issuer.example")
	for _, change := range []func(*Config){func(c *Config) { c.PublicURL = "http://rcp.example" }, func(c *Config) { c.EncryptionKey = nil }, func(c *Config) { c.AllowedRoles = nil; c.AdminRoles = nil }, func(c *Config) { c.FilePath = "" }, func(c *Config) { c.ClientID = "" }} {
		bad := c
		change(&bad)
		if bad.validate() == nil {
			t.Fatal("incomplete config accepted")
		}
	}
	s, e := openStore(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	_ = s.Close()
	c.EncryptionKey = []byte("different-secret-different-secret")
	if _, e = openStore(context.Background(), c); e == nil {
		t.Fatal("wrong encryption key accepted")
	}
	t.Setenv("RCP_AUTH_MODE", "")
	t.Setenv("RCP_PUBLIC_URL", "https://rcp.example")
	if _, e = ConfigFromEnv(); e == nil {
		t.Fatal("public URL silently enabled local mode")
	}
}
func TestUnauthenticatedBoundaryAndReturnURL(t *testing.T) {
	f := newIssuer(t)
	m := makeManager(t, f, configFor(t, f.server.URL))
	for _, path := range []string{"/api/state", "/api/commands", "/mcp", "/auth/me"} {
		w := call(t, m, f, "GET", path, "", nil, "")
		if w.Code != 401 {
			t.Fatalf("unauthenticated %s: %d", path, w.Code)
		}
	}
	w := call(t, m, f, "GET", "/auth/login?return_to=https://attacker.example", "", nil, "")
	u, _ := url.Parse(w.Header().Get("Location"))
	state := u.Query().Get("state")
	_ = m.store.update(context.Background(), func(st *authState) error {
		if st.Flows[hash(state)].ReturnTo != "/" {
			t.Fatal("external return accepted")
		}
		return nil
	})
}
func TestPrivatePostgresRestart(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured; PostgreSQL not verified")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	schema := "auth_test_" + strings.ToLower(hash(randomToken())[:16])
	if _, err = pool.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme == "" {
		t.Fatal("TEST_DATABASE_URL must use URL syntax")
	}
	q := parsed.Query()
	q.Set("search_path", schema)
	parsed.RawQuery = q.Encode()
	c := configFor(t, "https://issuer.example")
	c.DatabaseURL = parsed.String()
	s, err := openStore(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	err = s.update(ctx, func(st *authState) error {
		st.Sessions[hash("postgres-session")] = session{PersonID: "test-human", Expires: time.Now().Add(time.Hour)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.update(ctx, func(st *authState) error {
		if st.Sessions[hash("postgres-session")].PersonID != "test-human" {
			t.Fatal("session not persisted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var payload []byte
	if err = s.pool.QueryRow(ctx, "SELECT payload FROM rcp_auth_private WHERE id=1").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "test-human") || strings.Contains(string(payload), "postgres-session") {
		t.Fatal("plaintext PostgreSQL auth payload")
	}
}

func TestDevicePageReferrerPolicySupportsNativeApprovalWithoutWeakeningCSRF(t *testing.T) {
	f := newIssuer(t)
	m := makeManager(t, f, configFor(t, f.server.URL))
	human := loginHuman(t, m, f)
	device := startDevice(t, m, f)
	code := device["user_code"].(string)
	page := call(t, m, f, http.MethodGet, "/auth/device?user_code="+url.QueryEscape(code), "", human, "")
	if page.Code != http.StatusOK {
		t.Fatalf("device page: %d", page.Code)
	}
	if got := page.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("native form requires same-origin referrer policy, got %q", got)
	}
	csrf := m.mac("csrf", human.Value)
	if !strings.Contains(page.Body.String(), `name="csrf_token" value="`+csrf+`"`) {
		t.Fatal("device page missing session-bound CSRF form field")
	}
	form := url.Values{"user_code": {code}, "csrf_token": {csrf}}.Encode()
	for _, origin := range []string{"null", "https://attacker.example", "https://rcp.example"} {
		req := httptest.NewRequest(http.MethodPost, "https://rcp.example/auth/device/approve", strings.NewReader(form))
		req.AddCookie(human)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		response := httptest.NewRecorder()
		m.Wrap(http.NotFoundHandler()).ServeHTTP(response, req)
		if origin != "https://rcp.example" {
			if response.Code != http.StatusForbidden {
				t.Fatalf("origin %q accepted despite valid CSRF: %d", origin, response.Code)
			}
		} else if response.Code != http.StatusOK {
			t.Fatalf("native same-origin form failed: %d %s", response.Code, response.Body.String())
		}
	}
}

func TestBuiltinDisableStoreErrorReturns503(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("z", 40), Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	// An unavailable backing store must fail closed with 503.
	_ = m.store.db.Close()
	p := Principal{ID: "human/admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin", "read"}}
	req := httptest.NewRequest("POST", "/auth/users/disable", strings.NewReader(`{"id":"human/missing"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(WithPrincipal(req.Context(), p))
	w := httptest.NewRecorder()
	m.peopleManage(w, req, p)
	if w.Code != 503 {
		t.Fatalf("store failure status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestBuiltinAdminCannotCreateWiderUserOrKey(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("q", 40), Products: []string{"p"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	admin := Principal{ID: "human/admin", Kind: "human", Role: "admin", Products: []string{"p"}, Permissions: []string{"read", "admin"}}
	for _, tc := range []struct{ path, body string }{{"/auth/users", `{"name":"too-wide","role":"member","products":["p"],"permissions":["deploy"]}`}, {"/auth/keys", `{"name":"too-wide","products":["p"],"permissions":["deploy"]}`}} {
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		m.builtinManage(w, req, admin, "")
		want := 400
		if tc.path == "/auth/users" {
			want = 403
		}
		if w.Code != want {
			t.Fatalf("%s exceeded caller rights: got %d want %d: %s", tc.path, w.Code, want, w.Body.String())
		}
	}
}

func TestBuiltinSignInRequiresHumanAdminAndAttenuatesReadOnlyAdmin(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("h", 40), Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db"), SessionTTL: time.Hour}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	login := func(token string) *http.Cookie {
		r := httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token="+url.QueryEscape(token)))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", c.PublicURL)
		r.RemoteAddr = "127.0.0.1:1000"
		w := httptest.NewRecorder()
		m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
		if w.Code != 303 {
			t.Fatalf("login %d: %s", w.Code, w.Body.String())
		}
		return w.Result().Cookies()[0]
	}
	root := login(c.BootstrapToken)
	adminAgentResp := call(t, m, nil, "POST", "/auth/keys", `{"name":"admin-agent","products":["p"],"permissions":["read","admin"]}`, root, "")
	adminAgent := parseBody(t, adminAgentResp)["token"].(string)
	if got := call(t, m, nil, "POST", "/auth/keys", `{"name":"forged-sign-in","user_id":"human/admin","products":["p"],"permissions":["read"],"sign_in":true}`, nil, adminAgent); got.Code != 403 {
		t.Fatalf("agent issued sign-in key: %d %s", got.Code, got.Body.String())
	}
	if got := call(t, m, nil, "GET", "/auth/users", "", nil, adminAgent); got.Code != 403 {
		t.Fatalf("agent accessed users: %d", got.Code)
	}
	readonlyResp := call(t, m, nil, "POST", "/auth/keys", `{"name":"read-only-admin","user_id":"human/admin","products":["p"],"permissions":["read"],"sign_in":true}`, root, "")
	readonlyToken := parseBody(t, readonlyResp)["token"].(string)
	otherUser := call(t, m, nil, "POST", "/auth/users", `{"name":"member","role":"member","products":["p"],"permissions":["read"]}`, root, "")
	otherID := parseBody(t, otherUser)["id"].(string)
	otherKeyResp := call(t, m, nil, "POST", "/auth/keys", `{"name":"other","user_id":"`+otherID+`","products":["p"],"permissions":["read"]}`, root, "")
	otherKeyID := parseBody(t, otherKeyResp)["agent"].(map[string]any)["id"].(string)
	readSession := login(readonlyToken)
	me := call(t, m, nil, "GET", "/auth/me", "", readSession, "")
	principal := parseBody(t, me)["principal"].(map[string]any)
	if principal["role"] != "member" {
		t.Fatalf("reduced admin key retained role %v", principal["role"])
	}
	agents := call(t, m, nil, "GET", "/auth/agents", "", readSession, "")
	if agents.Code != 200 || strings.Contains(agents.Body.String(), otherKeyID) {
		t.Fatalf("read-only admin listed other user's key: %d %s", agents.Code, agents.Body.String())
	}
	if got := call(t, m, nil, "POST", "/auth/agents/revoke", `{"id":"`+otherKeyID+`"}`, readSession, ""); got.Code != 404 {
		t.Fatalf("read-only admin revoked other user's key: %d", got.Code)
	}
	productAdminResp := call(t, m, nil, "POST", "/auth/keys", `{"name":"product-admin","user_id":"human/admin","products":["p"],"permissions":["read","admin"],"sign_in":true}`, root, "")
	productAdminToken := parseBody(t, productAdminResp)["token"].(string)
	productAdmin := login(productAdminToken)
	agents = call(t, m, nil, "GET", "/auth/agents", "", productAdmin, "")
	if agents.Code != 200 || strings.Contains(agents.Body.String(), otherKeyID) {
		t.Fatalf("product admin listed another user's key: %d %s", agents.Code, agents.Body.String())
	}
	if got := call(t, m, nil, "POST", "/auth/agents/revoke", `{"id":"`+otherKeyID+`"}`, productAdmin, ""); got.Code != 404 {
		t.Fatalf("product admin revoked another user's key: %d", got.Code)
	}
	rootAgents := call(t, m, nil, "GET", "/auth/agents", "", root, "")
	if rootAgents.Code != 200 || !strings.Contains(rootAgents.Body.String(), otherKeyID) {
		t.Fatalf("instance admin cannot list another user's key: %d %s", rootAgents.Code, rootAgents.Body.String())
	}
	if got := call(t, m, nil, "POST", "/auth/agents/revoke", `{"id":"`+otherKeyID+`"}`, root, ""); got.Code != 200 {
		t.Fatalf("instance admin cannot revoke another user's key: %d %s", got.Code, got.Body.String())
	}
}

func TestBuiltinAdminAgentBearerRemainsMember(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("j", 40), Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	root := loginBuiltinTest(t, m, c.BootstrapToken, c.PublicURL)
	key := call(t, m, nil, "POST", "/auth/keys", `{"name":"admin-agent","products":["p"],"permissions":["read","write","admin"]}`, root, "")
	if key.Code != 201 {
		t.Fatalf("create key %d %s", key.Code, key.Body.String())
	}
	token := parseBody(t, key)["token"].(string)
	me := call(t, m, nil, "GET", "/auth/me", "", nil, token)
	if me.Code != 200 {
		t.Fatalf("agent identity %d %s", me.Code, me.Body.String())
	}
	principal := parseBody(t, me)["principal"].(map[string]any)
	if principal["kind"] != "agent" || principal["role"] != "member" {
		t.Fatalf("agent identity was elevated: %#v", principal)
	}
}

func TestBuiltinScopedAdminCannotManageInstanceUsers(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("k", 40), Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	outside := userRecord{ID: "human/outside", Name: "outside", Role: "member", Products: []string{"q"}, Permissions: []string{"read"}}
	if e = m.store.update(context.Background(), func(s *authState) error { s.Users[outside.ID] = outside; return nil }); e != nil {
		t.Fatal(e)
	}
	scoped := Principal{ID: "human/scoped-admin", Kind: "human", Role: "admin", Products: []string{"p"}, Permissions: []string{"admin", "read"}}
	for _, tc := range []struct{ method, path, body string }{{"GET", "/auth/users", ""}, {"POST", "/auth/users/disable", `{"id":"human/outside"}`}, {"POST", "/auth/keys", `{"name":"sign-in","user_id":"human/outside","sign_in":true,"products":["q"],"permissions":["read"]}`}} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if tc.path == "/auth/keys" {
			m.builtinManage(w, req, scoped, "")
		} else {
			m.peopleManage(w, req, scoped)
		}
		if w.Code != 403 {
			t.Fatalf("scoped admin %s %s returned %d: %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestBuiltinSignInStoreLookupFailureReturns503(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("l", 40), Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	token := "rcpa_valid-but-store-unavailable"
	if e = m.store.update(context.Background(), func(s *authState) error {
		s.Agents["agent/login"] = agentRecord{Info: agent{ID: "agent/login", SignIn: true}, Owner: "human/admin", Verifier: hash(token)}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if e = m.store.db.Close(); e != nil {
		t.Fatal(e)
	}
	req := httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token="+url.QueryEscape(token)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", c.PublicURL)
	req.RemoteAddr = "127.0.0.1:1000"
	w := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, req)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "authentication_unavailable") {
		t.Fatalf("lookup outage response %d %s", w.Code, w.Body.String())
	}
}

func loginBuiltinTest(t *testing.T, m *Manager, token, origin string) *http.Cookie {
	t.Helper()
	r := httptest.NewRequest("POST", origin+"/auth/login", strings.NewReader("token="+url.QueryEscape(token)))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", origin)
	r.RemoteAddr = "127.0.0.1:1000"
	w := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 303 {
		t.Fatalf("login %d %s", w.Code, w.Body.String())
	}
	return w.Result().Cookies()[0]
}

func TestBuiltinSignInRejectsKeyRevokedAfterLookup(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("r", 40), Products: []string{"p"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	token := "rcpa_race-sign-in-key"
	if e = m.store.update(context.Background(), func(st *authState) error {
		st.Agents["agent/race"] = agentRecord{Info: agent{ID: "agent/race", SignIn: true, Products: []string{"p"}, Permissions: []string{"read"}}, Owner: "human/admin", Verifier: hash(token)}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	req := httptest.NewRequest("POST", c.PublicURL+"/auth/login", strings.NewReader("token="+url.QueryEscape(token)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", c.PublicURL)
	req.RemoteAddr = "127.0.0.1:1000"
	w := httptest.NewRecorder()
	m.builtinLoginWithBeforeSessionInsert(w, req, func() {
		if err := m.store.update(context.Background(), func(st *authState) error {
			a := st.Agents["agent/race"]
			now := time.Now()
			a.Info.RevokedAt = &now
			st.Agents["agent/race"] = a
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key login status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), "Invalid token.") {
		t.Fatalf("revoked key did not return sign-in form: %s", w.Body.String())
	}
	sessions := 0
	if e = m.store.update(context.Background(), func(st *authState) error { sessions = len(st.Sessions); return nil }); e != nil {
		t.Fatal(e)
	}
	if sessions != 0 {
		t.Fatalf("revoked key created %d session(s)", sessions)
	}
}

func TestBuiltinDeviceCodeDefersProductScopeToApprover(t *testing.T) {
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("s", 40), Products: []string{"p"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	code := call(t, m, nil, "POST", "/auth/device/code", `{"name":"agent","scope":"read","products":["q"]}`, nil, "")
	if code.Code != 200 {
		t.Fatalf("builtin device code was pre-filtered: %d %s", code.Code, code.Body.String())
	}
	deviceCodeResult := parseBody(t, code)
	approval := httptest.NewRequest("POST", c.PublicURL+"/auth/device/approve", strings.NewReader(`{"user_code":"`+deviceCodeResult["user_code"].(string)+`"}`))
	approval.Header.Set("Content-Type", "application/json")
	approval.RemoteAddr = "127.0.0.1:1000"
	approver := Principal{ID: "human/limited1", Kind: "human", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}}
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Users[approver.ID] = userRecord{ID: approver.ID, Role: approver.Role, Products: approver.Products, Permissions: approver.Permissions}
		st.Sessions[hash("limited-session")] = session{PersonID: approver.ID, Expires: time.Now().Add(time.Hour)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	approval.AddCookie(&http.Cookie{Name: sessionCookie, Value: "limited-session"})
	w := httptest.NewRecorder()
	m.deviceApprove(w, approval, approver)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_scope") {
		t.Fatalf("approver without q grant was accepted: %d %s", w.Code, w.Body.String())
	}
}

func TestLocalDeviceCodeStillFiltersConfiguredProducts(t *testing.T) {
	m, e := New(context.Background(), Config{Mode: "local", Products: []string{"p"}})
	if e != nil {
		t.Fatal(e)
	}
	req := httptest.NewRequest("POST", "/auth/device/code", strings.NewReader(`{"name":"agent","products":["q"]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	m.deviceCode(w, req)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_scope") {
		t.Fatalf("local device code accepted unconfigured product: %d %s", w.Code, w.Body.String())
	}
}
