package auth

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// An emergency session disables everybody; the holder of the bootstrap token
// brings back an administrator whose account is linked to human/admin.
func TestEmergencyLockoutRecoveryThroughBuiltin(t *testing.T) {
	f := newIssuer(t)
	f.claims = map[string]any{"realm_access": map[string]any{"roles": []string{"rcp-user", "rcp-admin"}}}
	c := configFor(t, f.server.URL)
	c.EmergencyToken = testEmergencyToken
	bc := Config{Mode: "builtin", PublicURL: c.PublicURL, BootstrapToken: strings.Repeat("b", 40), Products: c.Products, EncryptionKey: c.EncryptionKey, FilePath: c.FilePath, SessionTTL: c.SessionTTL}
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
	if err != nil || len(rows) == 0 || rows[0].Action != "enable" || rows[0].ByID != "human/admin" || string(rows[0].Details) != `{"id":"human/admin"}` {
		t.Fatalf("enable is not recorded: %v %v", rows, err)
	}
	_ = b.Close()

	m = makeManager(t, f, c)
	back := want(m, loginHuman(t, m, f).Value, "me after recovery", "GET", "/auth/me", "", 200)["principal"].(map[string]any)
	if back["id"] != "human/admin" || back["role"] != "admin" {
		t.Fatalf("recovered principal: %v", back)
	}
	key(m, 200)
}
