package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// An emergency session disables everybody; the holder of the bootstrap token
// brings back an administrator whose account is linked to human/admin.
func TestEmergencyLockoutRecoveryThroughBuiltin(t *testing.T) {
	lockoutRecovery(t, nil)
}

func lockoutRecovery(t *testing.T, storage func(*Config)) {
	t.Helper()
	f := newIssuer(t)
	f.claims = map[string]any{"realm_access": map[string]any{"roles": []string{"rcp-user", "rcp-admin"}}}
	c := configFor(t, f.server.URL)
	if storage != nil {
		storage(&c)
	}
	c.EmergencyToken = testEmergencyToken
	bc := Config{Mode: "builtin", PublicURL: c.PublicURL, BootstrapToken: strings.Repeat("b", 40), Products: c.Products, EncryptionKey: c.EncryptionKey, DatabaseURL: c.DatabaseURL, FilePath: c.FilePath, SessionTTL: c.SessionTTL}
	m := makeManager(t, f, c)
	want := func(m *Manager, cookie string, name, method, path, body string, code int) map[string]any {
		t.Helper()
		w := call(t, m, f, method, path, body, &http.Cookie{Name: sessionCookie, Value: cookie}, "")
		if w.Code != code {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		return parseBody(t, w)
	}
	key := func(m *Manager, code int) {
		t.Helper()
		if w := call(t, m, f, "GET", "/api/products", "", nil, "rcpa_service"); w.Code != code {
			t.Fatalf("service agent: %d %s", w.Code, w.Body.String())
		}
	}
	builtinAdministrator := func(m *Manager, cookie string) map[string]any {
		t.Helper()
		for _, row := range want(m, cookie, "list", "GET", "/auth/users", "", 200)["users"].([]any) {
			if row := row.(map[string]any); row["id"] == "human/admin" {
				return row
			}
		}
		return nil
	}

	admin := loginHuman(t, m, f).Value
	account := want(m, admin, "me", "GET", "/auth/me", "", 200)["principal"].(map[string]any)["id"].(string)
	want(m, admin, "link", "POST", "/auth/people/link", `{"account":"`+account+`","person":"human/admin","preview":false}`, 200)
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		st.Agents["agent/service"] = agentRecord{Info: agent{ID: "agent/service", Name: "service", Products: []string{"*"}, Permissions: []string{"read"}}, Service: true, Purpose: "Build", Owner: "human/admin", Verifier: hash("rcpa_service")}
	})
	key(m, 200)
	want(m, emergencyCookie(t, m).Value, "emergency disable", "POST", "/auth/users/disable", `{"id":"human/admin"}`, 200)
	key(m, 401)
	_ = m.Close()

	b := makeManager(t, f, bc)
	root := loginBuiltinTest(t, b, bc.BootstrapToken, bc.PublicURL).Value
	key(b, 401)
	if row := builtinAdministrator(b, root); row == nil || row["disabled_at"] == nil {
		t.Fatalf("disabled builtin administrator is not listed: %v", row)
	}
	// Nobody but the builtin administrator, and nothing but enabling.
	member := want(b, root, "create member", "POST", "/auth/users", `{"name":"member","role":"member","permissions":["read"]}`, 201)["id"].(string)
	issued := want(b, root, "member key", "POST", "/auth/keys", `{"name":"member","user_id":"`+member+`","products":["*"],"permissions":["read"],"sign_in":true}`, 201)["token"].(string)
	memberSession := loginBuiltinTest(t, b, issued, bc.PublicURL).Value
	want(b, memberSession, "member enables", "POST", "/auth/users/enable", `{"id":"human/admin"}`, 403)
	want(b, root, "disable", "POST", "/auth/users/disable", `{"id":"human/admin"}`, 400)
	want(b, root, "products", "POST", "/auth/users/products", `{"id":"human/admin","products":["p"]}`, 400)
	if row := builtinAdministrator(b, root); row == nil || row["disabled_at"] == nil {
		t.Fatalf("refused request enabled the record: %v", row)
	}
	want(b, root, "enable account", "POST", "/auth/users/enable", `{"id":"`+account+`"}`, 200)
	want(b, root, "enable builtin administrator", "POST", "/auth/users/enable", `{"id":"human/admin"}`, 200)
	want(b, root, "session after enabling", "GET", "/auth/me", "", 200)
	key(b, 200)
	if row := builtinAdministrator(b, root); row != nil {
		t.Fatalf("working builtin administrator is listed: %v", row)
	}
	for _, path := range []string{"enable", "disable"} {
		want(b, root, path+" again", "POST", "/auth/users/"+path, `{"id":"human/admin"}`, 400)
	}
	rows, err := b.store.listChanges(context.Background(), 0)
	if err != nil || len(rows) == 0 || rows[0].Action != "enable" || rows[0].ByID != "human/admin" {
		t.Fatalf("enable is not recorded: %v %v", rows, err)
	}
	// PostgreSQL reformats jsonb, so compare the value and not its text.
	var details map[string]any
	if err := json.Unmarshal(rows[0].Details, &details); err != nil || len(details) != 1 || details["id"] != "human/admin" {
		t.Fatalf("enable details: %s %v", rows[0].Details, err)
	}
	_ = b.Close()

	m = makeManager(t, f, c)
	back := want(m, loginHuman(t, m, f).Value, "me after recovery", "GET", "/auth/me", "", 200)["principal"].(map[string]any)
	if back["id"] != "human/admin" || back["role"] != "admin" {
		t.Fatalf("recovered principal: %v", back)
	}
	key(m, 200)
}

func TestEmergencyLockoutRecoveryPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured; PostgreSQL not verified")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	schema := "auth_recovery_test_" + strings.ToLower(hash(randomToken())[:16])
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
			t.Errorf("drop PostgreSQL test schema: %v", err)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		t.Fatal("TEST_DATABASE_URL must be URL syntax")
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	lockoutRecovery(t, func(c *Config) {
		c.DatabaseURL = u.String()
		c.FilePath = ""
	})
	var exists bool
	if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+pgx.Identifier{schema, "rcp_auth_private"}.Sanitize()+" WHERE id=1)").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("PostgreSQL auth state row missing")
	}
}
