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
	c.EmergencyToken = testEmergencyToken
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
	step(t, m, "GET /auth/emergency", call(t, m, f, "GET", "/auth/emergency", "", nil, ""), 200)
	step(t, m, "POST /auth/emergency", emergencyPost(m, testEmergencyToken, c.PublicURL, nil), 303)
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
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_service"); w.Code != 200 {
		t.Fatalf("linked: %d", w.Code)
	}
	if w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_service"); w.Code != 401 || parseBody(t, w)["reason"] != "owner_no_access" {
		t.Fatalf("unlinked: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_old"); w.Code != 200 {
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
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_service"); w.Code != 401 || parseBody(t, w)["reason"] != "owner_disabled" {
		t.Fatalf("builtin revived a disabled responsible person: %d %s", w.Code, w.Body.String())
	}
}

// An agent approved for the account before the link is shown under the person,
// so unlinking must stop it as the page says, and it must follow a new link.
func TestUnlinkKeepsServiceAgentWithPerson(t *testing.T) {
	m, admin := linkFixture(t)
	var off time.Duration
	m.config.OwnerMaxIdle = &off
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		st.Agents["agent/service"] = agentRecord{Info: agent{ID: "agent/service", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: linkAccount, Verifier: hash("rcpa_service"), Service: true, Purpose: "Check builds"}
	})
	post := func(path, body string) {
		t.Helper()
		if w := call(t, m, nil, "POST", path, body, admin, ""); w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	state := func(token string) int { return call(t, m, nil, "GET", "/api/ui-state", "", nil, token).Code }
	post("/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`)
	post("/auth/people/unlink", `{"account":"`+linkAccount+`"}`)
	if state("rcpa_service") != 401 {
		t.Fatal("service agent works after unlink")
	}
	if state("rcpa_new") != 200 {
		t.Fatal("personal agent of the account stopped")
	}
	post("/auth/people/link", `{"account":"`+linkOther+`","person":"`+linkPersonID+`"}`)
	if state("rcpa_service") != 200 {
		t.Fatal("service agent did not follow the person to the new account")
	}
}

// An administrator who unlinks their own account loses the Products of the
// person, so disabling the person must be part of the same change.
func TestUnlinkDisablesPersonInOneStep(t *testing.T) {
	m, _ := linkFixture(t)
	var off time.Duration
	m.config.OwnerMaxIdle = &off
	updatePerson(t, m, func(st *authState) {
		u := st.Users[linkAccount]
		u.Role, u.Permissions = "admin", []string{"read", "write", "admin"}
		st.Users[linkAccount] = u
		p := st.Users[linkPersonID]
		p.Products = []string{"q"}
		st.Users[linkPersonID] = p
		a := st.Agents["agent/old"]
		a.Info.Products = []string{"q"}
		st.Agents["agent/old"] = a
		st.Version = 3
		st.Links[linkAccount] = linkRecord{Person: linkPersonID, At: m.now(), By: linkAdmin}
	})
	own := &http.Cookie{Name: sessionCookie, Value: "account-session"}
	if w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`","disable":true}`, own, ""); w.Code != 200 {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_old"); w.Code != 401 || parseBody(t, w)["reason"] != "owner_disabled" {
		t.Fatalf("key of the disabled person: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		if st.Users[linkPersonID].DisabledAt == nil || st.Users[linkAccount].DisabledAt != nil {
			t.Fatal("wrong record disabled")
		}
	})
}

// A repeated exchange answers for the key as it is now, not for the person who
// was responsible when the code was approved.
func TestIssuedKeyRetryFollowsHandover(t *testing.T) {
	m, admin := linkFixture(t)
	deviceCode, userCode := seedServiceDevice(t, m, "agent", []string{"p"}, []string{"read", "write"})
	if w := call(t, m, nil, "POST", "/auth/device/approve", serviceApproval(userCode, "Check builds", linkOther), admin, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	exchange := func() *httptest.ResponseRecorder {
		return call(t, m, nil, "POST", "/auth/device/token", `{"grant_type":"`+deviceGrant+`","device_code":"`+deviceCode+`"}`, nil, "")
	}
	if w := exchange(); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users[linkAccount]
		u.Permissions = []string{"read"}
		st.Users[linkAccount] = u
		now := m.now()
		old := st.Users[linkOther]
		old.DisabledAt = &now
		st.Users[linkOther] = old
	})
	if w := exchange(); w.Code != 400 || parseBody(t, w)["error"] != "access_denied" {
		t.Fatalf("stopped key: %d %s", w.Code, w.Body.String())
	}
	id := ""
	updatePerson(t, m, func(st *authState) { id = st.Devices[hash(deviceCode)].AgentID })
	if w := call(t, m, nil, "POST", "/auth/agents/transfer", `{"id":"`+id+`","to":"`+linkAccount+`"}`, admin, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := exchange(); w.Code != 200 || parseBody(t, w)["scope"] != "read" {
		t.Fatalf("handed over key: %d %s", w.Code, w.Body.String())
	}
}

// A code approved for the account but not redeemed yet follows the same rule.
func TestUnlinkStopsApprovedServiceCode(t *testing.T) {
	m, admin := linkFixture(t)
	deviceCode, userCode := seedServiceDevice(t, m, "agent", []string{"p"}, []string{"read"})
	for _, step := range [][2]string{
		{"/auth/device/approve", serviceApproval(userCode, "Check builds", linkAccount)},
		{"/auth/people/link", `{"account":"` + linkAccount + `","person":"` + linkPersonID + `"}`},
		{"/auth/people/unlink", `{"account":"` + linkAccount + `"}`},
	} {
		if w := call(t, m, nil, "POST", step[0], step[1], admin, ""); w.Code != 200 {
			t.Fatalf("%s: %d %s", step[0], w.Code, w.Body.String())
		}
	}
	w := call(t, m, nil, "POST", "/auth/device/token", `{"grant_type":"`+deviceGrant+`","device_code":"`+deviceCode+`"}`, nil, "")
	if w.Code != 400 || parseBody(t, w)["error"] != "access_denied" {
		t.Fatalf("code redeemed after unlink: %d %s", w.Code, w.Body.String())
	}
}

// Disabling during unlink needs the rights that disabling alone needs.
func TestUnlinkDisableKeepsProductScope(t *testing.T) {
	m, _ := linkFixture(t)
	m.config.Products = []string{"p", "q"}
	updatePerson(t, m, func(st *authState) {
		limited := st.Users[linkOther]
		limited.Role, limited.Permissions = "admin", []string{"read", "write", "admin"}
		st.Users[linkOther] = limited
		p := st.Users[linkPersonID]
		p.Products, p.ProductsAssigned = nil, false
		st.Users[linkPersonID] = p
		st.Version = 3
		st.Links[linkAccount] = linkRecord{Person: linkPersonID, At: m.now(), By: linkAdmin}
	})
	limited := &http.Cookie{Name: sessionCookie, Value: "other-session"}
	w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`","disable":true}`, limited, "")
	if w.Code != 403 || parseBody(t, w)["error"] != "outside_your_products" {
		t.Fatalf("disabled a person outside the administrator's Products: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		if st.Users[linkPersonID].DisabledAt != nil || st.Links[linkAccount].Person != linkPersonID {
			t.Fatal("refusal changed the record")
		}
	})
	if w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, limited, ""); w.Code != 200 {
		t.Fatalf("plain unlink: %d %s", w.Code, w.Body.String())
	}
}
