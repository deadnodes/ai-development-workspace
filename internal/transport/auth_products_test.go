package transport_test

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"releasecontrol/internal/application"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/sqlitefile"
	"releasecontrol/internal/transport"
)

const productSessionCookie = "__Host-rcp_session"

func productHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func productAuthState(t *testing.T, c auth.Config, change func(map[string]any)) {
	t.Helper()
	block, err := aes.NewCipher(c.EncryptionKey)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlitefile.Open(context.Background(), c.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var payload []byte
	if err := db.QueryRow("SELECT payload FROM rcp_auth_private WHERE id=1").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	plain, err := aead.Open(nil, payload[:aead.NonceSize()], payload[aead.NonceSize():], []byte("rcp-auth-private-v1"))
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(plain, &state); err != nil {
		t.Fatal(err)
	}
	change(state)
	plain, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	payload = aead.Seal(nonce, nonce, plain, []byte("rcp-auth-private-v1"))
	if _, err := db.Exec("UPDATE rcp_auth_private SET payload=? WHERE id=1", payload); err != nil {
		t.Fatal(err)
	}
}

func productAuthFixture(t *testing.T, c auth.Config, issuer *productIssuer) (*auth.Manager, http.Handler) {
	t.Helper()
	ctx := context.Background()
	if issuer != nil {
		ctx = oidc.ClientContext(ctx, issuer.server.Client())
	}
	m, err := auth.New(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	store, err := persistence.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "products.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.Update(context.Background(), func(st *domain.State) error {
		*st = domain.EmptyState()
		st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "p"}, {Meta: domain.Meta{ID: "q"}, Name: "q"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return m, transport.New(application.New(store), transport.Options{AllowedHosts: []string{"rcp.example"}})
}

func productRequest(t *testing.T, m *auth.Manager, next http.Handler, issuer *productIssuer, path, cookie, key string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", "https://rcp.example"+path, nil)
	r.RemoteAddr = "127.0.0.1:3030"
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: productSessionCookie, Value: cookie})
	}
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	if issuer != nil {
		r = r.WithContext(oidc.ClientContext(r.Context(), issuer.server.Client()))
	}
	w := httptest.NewRecorder()
	m.Wrap(next).ServeHTTP(w, r)
	return w
}
func productPost(t *testing.T, m *auth.Manager, next http.Handler, path, cookie, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "https://rcp.example"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://rcp.example")
	r.AddCookie(&http.Cookie{Name: productSessionCookie, Value: cookie})
	w := httptest.NewRecorder()
	m.Wrap(next).ServeHTTP(w, r)
	return w
}

func productVisible(t *testing.T, m *auth.Manager, next http.Handler, issuer *productIssuer, cookie, key string, want bool) {
	t.Helper()
	w := productRequest(t, m, next, issuer, "/api/ui-state", cookie, key)
	if w.Code != 200 {
		t.Fatalf("state: %d %s", w.Code, w.Body.String())
	}
	var state struct {
		Products []domain.Product `json:"products"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	wantCount := 0
	if want {
		wantCount = 2
	}
	if len(state.Products) != wantCount {
		t.Fatalf("visible products: %v, want both=%v", state.Products, want)
	}
	for _, id := range []string{"p", "q"} {
		w = productRequest(t, m, next, issuer, "/api/products/"+id+"/context", cookie, key)
		wantStatus := http.StatusForbidden
		if want {
			wantStatus = http.StatusOK
		}
		if w.Code != wantStatus {
			t.Fatalf("product %s read: %d %s, want %d", id, w.Code, w.Body.String(), wantStatus)
		}
	}
}

func productUser(id string, assigned bool) map[string]any {
	return map[string]any{"id": id, "role": "member", "products": []string{}, "products_assigned": assigned, "permissions": []string{"read"}, "created_at": time.Now()}
}

func productAgent(id, owner, token string, products []string, signIn bool) map[string]any {
	return map[string]any{"Info": map[string]any{"id": id, "name": id, "products": products, "permissions": []string{"read"}, "sign_in": signIn, "created_at": time.Now()}, "Owner": owner, "Verifier": productHash(token)}
}

func productSession(id, key string) map[string]any {
	return map[string]any{"PersonID": id, "KeyID": key, "Expires": time.Now().Add(time.Hour)}
}

func TestBuiltinEmptyProductsCannotReadThroughHTTP(t *testing.T) {
	const builtinID = "human/12345678"
	for _, assigned := range []bool{true, false} {
		t.Run(map[bool]string{true: "assigned", false: "unassigned"}[assigned], func(t *testing.T) {
			c := auth.Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("b", 40), Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
			m, next := productAuthFixture(t, c, nil)
			key := "rcpa_empty-owner-key"
			productAuthState(t, c, func(st map[string]any) {
				st["Users"].(map[string]any)[builtinID] = productUser(builtinID, assigned)
				st["Sessions"].(map[string]any)[productHash("empty-session")] = productSession(builtinID, "")
				st["Sessions"].(map[string]any)[productHash("key-session")] = productSession(builtinID, "agent/wild")
				st["Sessions"].(map[string]any)[productHash("admin-session")] = productSession("human/admin", "")
				st["Agents"].(map[string]any)["agent/wild"] = productAgent("agent/wild", builtinID, key, []string{"*"}, true)
			})
			productVisible(t, m, next, nil, "empty-session", "", false)
			productVisible(t, m, next, nil, "key-session", "", false)
			productVisible(t, m, next, nil, "", key, false)
			w := productRequest(t, m, next, nil, "/auth/users", "admin-session", "")
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"products":[]`) || !strings.Contains(w.Body.String(), `"products_assigned":true`) {
				t.Fatalf("users effective empty list: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

type productIssuer struct {
	server           *httptest.Server
	key              *rsa.PrivateKey
	nonce, challenge string
}

func newProductIssuer(t *testing.T) *productIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &productIssuer{key: key}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": f.server.URL, "authorization_endpoint": f.server.URL + "/authorize", "token_endpoint": f.server.URL + "/token", "jwks_uri": f.server.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &f.key.PublicKey, KeyID: "test", Algorithm: "RS256", Use: "sig"}}})
		case "/token":
			_ = r.ParseForm()
			challenge := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(challenge[:]) != f.challenge {
				w.WriteHeader(400)
				return
			}
			claims := map[string]any{"iss": f.server.URL, "sub": "subject", "aud": "rcp-test", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": f.nonce, "realm_access": map[string]any{"roles": []string{"rcp-user"}}}
			signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: f.key, KeyID: "test"}}, nil)
			if err != nil {
				t.Error(err)
				return
			}
			body, _ := json.Marshal(claims)
			signed, err := signer.Sign(body)
			if err != nil {
				t.Error(err)
				return
			}
			jwt, err := signed.CompactSerialize()
			if err != nil {
				t.Error(err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access", "token_type": "Bearer", "id_token": jwt})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func productLogin(t *testing.T, m *auth.Manager, next http.Handler, issuer *productIssuer) string {
	t.Helper()
	w := productRequest(t, m, next, issuer, "/auth/login", "", "")
	if w.Code != 302 {
		t.Fatalf("OIDC login: %d %s", w.Code, w.Body.String())
	}
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	issuer.nonce, issuer.challenge = u.Query().Get("nonce"), u.Query().Get("code_challenge")
	state := u.Query().Get("state")
	r := httptest.NewRequest("GET", "https://rcp.example/auth/callback?code=valid&state="+url.QueryEscape(state), nil)
	r.RemoteAddr = "127.0.0.1:3030"
	for _, cookie := range w.Result().Cookies() {
		r.AddCookie(cookie)
	}
	r = r.WithContext(oidc.ClientContext(r.Context(), issuer.server.Client()))
	w = httptest.NewRecorder()
	m.Wrap(next).ServeHTTP(w, r)
	if w.Code != 303 {
		t.Fatalf("OIDC callback: %d %s", w.Code, w.Body.String())
	}
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == productSessionCookie {
			return cookie.Value
		}
	}
	t.Fatal("OIDC callback did not issue session")
	return ""
}

func productOIDCConfig(t *testing.T, f *productIssuer) auth.Config {
	return auth.Config{Mode: "oidc", PublicURL: "https://rcp.example", IssuerURL: f.server.URL, ClientID: "rcp-test", AllowedRoles: []string{"rcp-user"}, AdminRoles: []string{"rcp-admin"}, Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
}

func productSubjectID(c auth.Config, f *productIssuer) string {
	h := hmac.New(sha256.New, c.EncryptionKey)
	h.Write([]byte("subject"))
	h.Write([]byte{0})
	h.Write([]byte(f.server.URL + "\x00subject"))
	return "human/" + base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func TestOIDCProductsAssignmentThroughHTTP(t *testing.T) {
	f := newProductIssuer(t)
	c := productOIDCConfig(t, f)
	m, next := productAuthFixture(t, c, f)
	session := productLogin(t, m, next, f)
	productVisible(t, m, next, f, session, "", true)
	id := productSubjectID(c, f)
	productAuthState(t, c, func(st map[string]any) {
		u := st["Users"].(map[string]any)[id].(map[string]any)
		if u["products_assigned"] != false {
			t.Fatalf("new OIDC user assignment: %v", u)
		}
		st["Sessions"].(map[string]any)[productHash("admin-session")] = productSession("human/admin-record", "")
		st["Users"].(map[string]any)["human/admin-record"] = map[string]any{"id": "human/admin-record", "role": "admin", "products": []string{"*"}, "products_assigned": true, "permissions": []string{"read", "admin"}, "created_at": time.Now()}
		st["Agents"].(map[string]any)["agent/wild"] = productAgent("agent/wild", id, "rcpa_oidc-wild", []string{"*"}, false)
		st["Agents"].(map[string]any)["agent/named"] = productAgent("agent/named", id, "rcpa_oidc-named", []string{"p"}, false)
	})
	w := productPost(t, m, next, "/auth/users/products", "admin-session", `{"id":"`+id+`","products":[]}`)
	if w.Code != 200 {
		t.Fatalf("remove products: %d %s", w.Code, w.Body.String())
	}
	for _, key := range []string{"", "rcpa_oidc-wild", "rcpa_oidc-named"} {
		cookie := ""
		if key == "" {
			cookie = session
		}
		productVisible(t, m, next, f, cookie, key, false)
	}
	w = productRequest(t, m, next, f, "/auth/users", "admin-session", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"products":[]`) {
		t.Fatalf("OIDC users empty list: %d %s", w.Code, w.Body.String())
	}
	newSession := productLogin(t, m, next, f)
	productVisible(t, m, next, f, newSession, "", false)
	productVisible(t, m, next, f, "", "rcpa_oidc-wild", false)
	productVisible(t, m, next, f, "", "rcpa_oidc-named", false)
	w = productPost(t, m, next, "/auth/users/products", "admin-session", `{"id":"`+id+`","use_default":true}`)
	if w.Code != 200 {
		t.Fatalf("restore default: %d %s", w.Code, w.Body.String())
	}
	productVisible(t, m, next, f, newSession, "", true)
	productVisible(t, m, next, f, "", "rcpa_oidc-wild", true)
	if got := productRequest(t, m, next, f, "/api/products/p/context", "", "rcpa_oidc-named"); got.Code != 200 {
		t.Fatalf("named agent not restored: %d %s", got.Code, got.Body.String())
	}
	w = productPost(t, m, next, "/auth/users/products", "admin-session", `{"id":"`+id+`","products":[]}`)
	if w.Code != 200 {
		t.Fatalf("remove again: %d %s", w.Code, w.Body.String())
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	productAuthState(t, c, func(st map[string]any) {
		u := st["Users"].(map[string]any)[id].(map[string]any)
		if u["products_assigned"] != true || len(u["products"].([]any)) != 0 {
			t.Fatalf("assignment was not saved: %v", u)
		}
	})
	m, err := auth.New(oidc.ClientContext(context.Background(), f.server.Client()), c)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	productVisible(t, m, next, f, newSession, "", false)
}

func TestVersionOneBuiltinEmptyProductsStayEmptyInBothModes(t *testing.T) {
	for _, mode := range []string{"builtin", "oidc"} {
		t.Run(mode, func(t *testing.T) {
			var f *productIssuer
			if mode == "oidc" {
				f = newProductIssuer(t)
			}
			c := auth.Config{Mode: "builtin", PublicURL: "https://rcp.example", BootstrapToken: strings.Repeat("b", 40), Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db")}
			if f != nil {
				c = productOIDCConfig(t, f)
			}
			m, next := productAuthFixture(t, c, f)
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			id := "human/12345678"
			if f != nil {
				id = productSubjectID(c, f)
			}
			productAuthState(t, c, func(st map[string]any) {
				st["Version"] = 1
				delete(st, "OwnerLimit")
				delete(st, "Links")
				st["Users"] = map[string]any{id: map[string]any{"id": id, "name": "legacy", "role": "member", "products": []string{}, "permissions": []string{"read"}, "created_at": time.Now()}}
				st["Sessions"] = map[string]any{productHash("legacy-session"): map[string]any{"Principal": map[string]any{"id": id, "owner": id, "kind": "human", "role": "member", "products": []string{}, "permissions": []string{"read"}}, "KeyID": "", "Expires": time.Now().Add(time.Hour)}}
				st["Agents"] = map[string]any{"agent/legacy": productAgent("agent/legacy", id, "rcpa_legacy", []string{"*"}, false)}
			})
			ctx := context.Background()
			if f != nil {
				ctx = oidc.ClientContext(ctx, f.server.Client())
			}
			m, err := auth.New(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			if f == nil {
				productVisible(t, m, next, nil, "legacy-session", "", false)
			}
			productVisible(t, m, next, f, "", "rcpa_legacy", false)
			if f != nil {
				session := productLogin(t, m, next, f)
				productVisible(t, m, next, f, session, "", false)
			}
			productAuthState(t, c, func(st map[string]any) {
				if st["Version"] != float64(2) || st["Users"].(map[string]any)[id].(map[string]any)["products_assigned"] != true {
					t.Fatalf("v1 user was not explicitly assigned: %v", st["Users"])
				}
			})
		})
	}
}
