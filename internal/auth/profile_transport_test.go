package auth_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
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
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"releasecontrol/internal/application"
	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/transport"
)

type bearerTransport struct {
	base  http.RoundTripper
	token string
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(copy)
}

func TestProviderProfileStaysOutsideProductAndMCPData(t *testing.T) {
	const name = "Unique Person profile test"
	const email = "unique.profile@example.test"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	nonce, challenge := "", ""
	var issuer *httptest.Server
	issuer = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": issuer.URL, "authorization_endpoint": issuer.URL + "/authorize", "token_endpoint": issuer.URL + "/token", "jwks_uri": issuer.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "test", Algorithm: "RS256", Use: "sig"}}})
		case "/token":
			_ = r.ParseForm()
			v := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if r.PostForm.Get("code") != "valid" || base64.RawURLEncoding.EncodeToString(v[:]) != challenge {
				w.WriteHeader(400)
				return
			}
			signer, e := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "test"}}, nil)
			if e != nil {
				t.Error(e)
				return
			}
			claims := map[string]any{"iss": issuer.URL, "sub": "private-subject", "aud": "rcp-test", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce, "realm_access": map[string]any{"roles": []string{"rcp-admin"}}, "name": name, "email": email}
			raw, _ := json.Marshal(claims)
			signed, _ := signer.Sign(raw)
			compact, _ := signed.CompactSerialize()
			json.NewEncoder(w).Encode(map[string]any{"access_token": "provider-access-token", "token_type": "Bearer", "id_token": compact})
		default:
			http.NotFound(w, r)
		}
	}))
	defer issuer.Close()
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := application.New(store)
	for _, command := range []domain.Command{{Action: "create_product", ID: "p", Actor: "setup", Data: map[string]any{"name": "Product"}}, {Action: "create_feature", ID: "f", ProductID: "p", Actor: "setup", Data: map[string]any{"title": "Feature", "goal": "Test profile isolation"}}} {
		if _, err := svc.Execute(ctx, command); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(oldLogger)
	cfg := auth.Config{Mode: "oidc", PublicURL: "https://rcp.example", IssuerURL: issuer.URL, ClientID: "rcp-test", AllowedRoles: []string{"rcp-admin"}, AdminRoles: []string{"rcp-admin"}, Products: []string{"*"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db"), SessionTTL: time.Hour}
	manager, err := auth.New(oidc.ClientContext(ctx, issuer.Client()), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	handler := manager.Wrap(transport.New(svc, transport.Options{AllowedHosts: []string{"rcp.example"}}))
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(oidc.ClientContext(r.Context(), issuer.Client())))
	}))
	defer app.Close()
	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	request := func(method, path, body string, cookie *http.Cookie, token string) (int, []byte, *http.Response) {
		t.Helper()
		req, e := http.NewRequest(method, app.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		req.Host = "rcp.example"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
			if method == "POST" {
				req.Header.Set("Origin", cfg.PublicURL)
			}
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		data, e := io.ReadAll(response.Body)
		response.Body.Close()
		if e != nil {
			t.Fatal(e)
		}
		return response.StatusCode, data, response
	}
	status, _, login := request("GET", "/auth/login", "", nil, "")
	if status != 302 {
		t.Fatalf("login %d", status)
	}
	location, e := url.Parse(login.Header.Get("Location"))
	if e != nil {
		t.Fatal(e)
	}
	mu.Lock()
	nonce = location.Query().Get("nonce")
	challenge = location.Query().Get("code_challenge")
	mu.Unlock()
	flow := login.Cookies()[0]
	status, _, callback := request("GET", "/auth/callback?code=valid&state="+url.QueryEscape(location.Query().Get("state")), "", flow, "")
	if status != 303 {
		t.Fatalf("callback %d", status)
	}
	var session *http.Cookie
	for _, cookie := range callback.Cookies() {
		if cookie.Name == "__Host-rcp_session" {
			session = cookie
		}
	}
	if session == nil {
		t.Fatal("no session")
	}
	status, me, _ := request("GET", "/auth/me", "", session, "")
	if status != 200 || !bytes.Contains(me, []byte(name)) || !bytes.Contains(me, []byte(email)) {
		t.Fatalf("profile missing from private auth response: %d %s", status, me)
	}
	status, device, _ := request("POST", "/auth/device/code", `{"name":"Agent","scope":"read","products":["p"]}`, nil, "")
	if status != 200 {
		t.Fatalf("device %d %s", status, device)
	}
	var code map[string]any
	if err := json.Unmarshal(device, &code); err != nil {
		t.Fatal(err)
	}
	status, approval, _ := request("POST", "/auth/device/approve", `{"user_code":"`+code["user_code"].(string)+`"}`, session, "")
	if status != 200 {
		t.Fatalf("approve %d %s", status, approval)
	}
	status, issued, _ := request("POST", "/auth/device/token", `{"grant_type":"urn:ietf:params:oauth:grant-type:device_code","device_code":"`+code["device_code"].(string)+`"}`, nil, "")
	if status != 200 {
		t.Fatalf("redeem %d %s", status, issued)
	}
	var keyResult map[string]any
	if err := json.Unmarshal(issued, &keyResult); err != nil {
		t.Fatal(err)
	}
	agentToken := keyResult["access_token"].(string)
	assertClean := func(label string, data []byte) {
		t.Helper()
		if bytes.Contains(data, []byte(name)) || bytes.Contains(data, []byte(email)) {
			t.Fatalf("%s leaked profile: %s", label, data)
		}
	}
	status, unauthorized, _ := request("GET", "/api/ui-state", "", nil, "unknown-key")
	if status != 401 {
		t.Fatalf("unknown key %d %s", status, unauthorized)
	}
	assertClean("401", unauthorized)
	status, agentState, _ := request("GET", "/api/ui-state", "", nil, agentToken)
	if status != 200 {
		t.Fatalf("agent state %d %s", status, agentState)
	}
	assertClean("agent state", agentState)
	for _, path := range []string{"/api/ui-state", "/api/ui-state?product_id=p", "/api/products/p/context", "/api/features/f/context", "/api/products/p/workspace-config", "/api/context/search?product_id=p&query=profile"} {
		status, data, _ := request("GET", path, "", session, "")
		if status != 200 {
			t.Fatalf("human %s %d %s", path, status, data)
		}
		assertClean(path, data)
	}
	status, backup, _ := request("POST", "/api/backups/export", "", session, "")
	if status != 200 {
		t.Fatalf("backup %d %s", status, backup)
	}
	archive, err := gzip.NewReader(bytes.NewReader(backup))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(archive)
	archive.Close()
	if err != nil {
		t.Fatal(err)
	}
	assertClean("backup", plain)
	mcpClient := &http.Client{Transport: bearerTransport{base: http.DefaultTransport, token: agentToken}}
	mcpSession, e := mcp.NewClient(&mcp.Implementation{Name: "profile-test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: app.URL + "/mcp", HTTPClient: mcpClient, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer mcpSession.Close()
	for _, tc := range []struct {
		name string
		args map[string]any
	}{{"get_project_context", map[string]any{"product_id": "p"}}, {"resume", map[string]any{"feature_id": "f"}}, {"search_context", map[string]any{"product_id": "p", "query": "profile"}}} {
		result, e := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
		if e != nil {
			t.Fatal(e)
		}
		if result.IsError {
			t.Fatalf("%s returned tool error: %+v", tc.name, result)
		}
		raw, e := json.Marshal(result)
		if e != nil {
			t.Fatal(e)
		}
		assertClean(tc.name, raw)
	}
	assertClean("log", logs.Bytes())
	if bytes.Contains(logs.Bytes(), []byte("provider-access-token")) {
		t.Fatal("provider access token logged")
	}
	authBytes, err := os.ReadFile(cfg.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(authBytes, []byte("provider-access-token")) || bytes.Contains(authBytes, []byte(name)) || bytes.Contains(authBytes, []byte(email)) {
		t.Fatal("private auth record contains plaintext profile or access token")
	}
}
