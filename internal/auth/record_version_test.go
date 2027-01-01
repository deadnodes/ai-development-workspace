package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// No sign-in action may lower the record version: the next read would refuse
// the record and nobody could sign in. Every route of manager.go is used here
// in a mode where it succeeds.
func TestNoActionLowersRecordVersion(t *testing.T) {
	used := map[string]bool{}
	step := func(t *testing.T, m *Manager, name string, w *httptest.ResponseRecorder, want int) {
		t.Helper()
		path, _, _ := strings.Cut(strings.Fields(name)[1], "?")
		used[path] = true
		if w.Code != want {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if err := m.store.update(context.Background(), func(st *authState) error {
			if st.Version != 4 {
				t.Fatalf("%s left version %d", name, st.Version)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s left a record that cannot be read: %v", name, err)
		}
	}

	f := newIssuer(t)
	c := configFor(t, f.server.URL)
	limit := 30 * 24 * time.Hour
	c.OwnerMaxIdle = &limit
	m := makeManager(t, f, c)
	now := time.Now().UTC()
	all := []string{"read", "write", "deploy"}
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		st.Users[linkAccount] = userRecord{ID: linkAccount, Role: "member", Products: []string{"p"}, ProductsAssigned: true, Permissions: all, LastSignIn: &now}
		st.Users[linkOther] = userRecord{ID: linkOther, Role: "member", Products: []string{"p"}, ProductsAssigned: true, Permissions: all, LastSignIn: &now}
		st.Users[linkPersonID] = userRecord{ID: linkPersonID, Role: "member", Products: []string{"p"}, ProductsAssigned: true, Permissions: all}
	})
	f.claims = map[string]any{"realm_access": map[string]any{"roles": []string{"rcp-admin"}}}
	admin := loginHuman(t, m, f)
	used["/auth/callback"] = true
	get := func(path string) {
		t.Helper()
		step(t, m, "GET "+path, call(t, m, f, "GET", path, "", admin, ""), 200)
	}
	post := func(path, body string, want int) map[string]any {
		t.Helper()
		w := call(t, m, f, "POST", path, body, admin, "")
		step(t, m, "POST "+path, w, want)
		if w.Code == 200 {
			return parseBody(t, w)
		}
		return nil
	}
	step(t, m, "GET /auth/login", call(t, m, f, "GET", "/auth/login", "", nil, ""), 302)
	get("/auth/me")

	code := post("/auth/device/code", `{"name":"Robot","scope":"read","products":["p"]}`, 200)
	get("/auth/device?user_code=" + code["user_code"].(string))
	post("/auth/device/approve", serviceApproval(code["user_code"].(string), "Check builds", linkOther), 200)
	key := post("/auth/device/token", `{"grant_type":"`+deviceGrant+`","device_code":"`+code["device_code"].(string)+`"}`, 200)["access_token"].(string)
	denied := post("/auth/device/code", `{"name":"Other"}`, 200)
	post("/auth/device/deny", `{"user_code":"`+denied["user_code"].(string)+`"}`, 200)
	step(t, m, "GET /auth/me", call(t, m, f, "GET", "/auth/me", "", nil, key), 200)

	var id string
	updatePerson(t, m, func(st *authState) {
		for agentID, a := range st.Agents {
			if a.Service {
				id = agentID
			}
		}
	})
	get("/auth/agents")
	get("/auth/users")
	get("/auth/changes")
	post("/auth/names", `{"ids":["`+linkOther+`"]}`, 200)
	post("/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`","preview":true}`, 200)
	post("/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, 200)
	post("/auth/agents/transfer", `{"id":"`+id+`","to":"`+linkPersonID+`","preview":true}`, 200)
	post("/auth/agents/transfer", `{"id":"`+id+`","to":"`+linkPersonID+`"}`, 200)
	post("/auth/people/unlink", `{"account":"`+linkAccount+`"}`, 200)
	post("/auth/users/products", `{"id":"`+linkOther+`","products":["p","q"]}`, 200)
	post("/auth/users/disable", `{"id":"`+linkOther+`"}`, 200)
	post("/auth/users/enable", `{"id":"`+linkOther+`"}`, 200)
	post("/auth/agents/revoke", `{"id":"`+id+`"}`, 200)
	post("/auth/logout", `{}`, 200)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	// The same record after a restart in builtin mode, then in OIDC again.
	b := Config{Mode: "builtin", PublicURL: c.PublicURL, BootstrapToken: strings.Repeat("b", 40), Products: []string{"p"}, EncryptionKey: c.EncryptionKey, FilePath: c.FilePath, SessionTTL: time.Hour}
	bm, err := New(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", b.PublicURL+"/auth/login", strings.NewReader("token="+b.BootstrapToken))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", b.PublicURL)
	w := httptest.NewRecorder()
	bm.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	step(t, bm, "POST /auth/login", w, 303)
	admin = w.Result().Cookies()[0]
	step(t, bm, "POST /auth/users", call(t, bm, nil, "POST", "/auth/users", `{"name":"Kim","role":"member","products":["p"]}`, admin, ""), 201)
	step(t, bm, "POST /auth/keys", call(t, bm, nil, "POST", "/auth/keys", `{"name":"key","products":["p"],"permissions":["read"]}`, admin, ""), 201)
	if err := bm.Close(); err != nil {
		t.Fatal(err)
	}
	m = makeManager(t, f, c)
	step(t, m, "GET /auth/login", call(t, m, f, "GET", "/auth/login", "", nil, ""), 302)

	source, err := os.ReadFile("manager.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`"(/auth/[a-z/]*[a-z])"`).FindAllStringSubmatch(string(source), -1) {
		if !used[match[1]] {
			t.Errorf("%s is not covered: add it here", match[1])
		}
	}
}

func TestUpdateRefusesLowerRecordVersion(t *testing.T) {
	m, _ := linkFixture(t)
	updatePerson(t, m, func(st *authState) { st.Version = 4 })
	if err := m.store.update(context.Background(), func(st *authState) error { st.Version = 3; return nil }); err == nil {
		t.Fatal("version went down")
	}
	updatePerson(t, m, func(st *authState) {
		if st.Version != 4 {
			t.Fatalf("version %d", st.Version)
		}
	})
}

// With no sign-in limit nothing else would ever stop an agent whose person was
// unlinked, and builtin mode would revive one whose administrator is disabled.
func TestServiceAgentStopsWithoutLivingResponsible(t *testing.T) {
	m, admin := linkFixture(t)
	var off time.Duration
	m.config.OwnerMaxIdle = &off
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		st.Agents["agent/service"] = agentRecord{Info: agent{ID: "agent/service", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: linkPersonID, Verifier: hash("rcpa_service"), Service: true, Purpose: "Check builds"}
	})
	if w := call(t, m, nil, "GET", "/api/state", "", nil, "rcpa_service"); w.Code != 200 {
		t.Fatalf("linked: %d", w.Code)
	}
	if w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/api/state", "", nil, "rcpa_service"); w.Code != 401 || parseBody(t, w)["reason"] != "owner_no_access" {
		t.Fatalf("unlinked: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/api/state", "", nil, "rcpa_old"); w.Code != 200 {
		t.Fatalf("personal agent changed: %d", w.Code)
	}

	updatePerson(t, m, func(st *authState) {
		now := m.now()
		st.Users["human/admin"] = userRecord{ID: "human/admin", Role: "member", DisabledAt: &now}
		a := st.Agents["agent/service"]
		a.Owner = "human/admin"
		st.Agents["agent/service"] = a
	})
	m.config.Mode = "builtin"
	if w := call(t, m, nil, "GET", "/api/state", "", nil, "rcpa_service"); w.Code != 401 || parseBody(t, w)["reason"] != "owner_disabled" {
		t.Fatalf("builtin revived a disabled responsible person: %d %s", w.Code, w.Body.String())
	}
}
