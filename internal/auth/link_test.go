package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const linkAdmin = "human/" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const linkAccount = "human/" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
const linkOther = "human/" + "ccccccccccccccccccccccccccccccccccccccccccc"
const linkPersonID = "human/12345678"

func TestBuiltinPersonIDUsesCharacterShape(t *testing.T) {
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"human/admin", true}, {"human/12345678", true}, {"human/1234567", false},
		{"human/123456789", false}, {"human/éééé", false}, {"human/éééééééé", true},
		{"agent/12345678", false},
	} {
		if got := builtinPersonID(tc.id); got != tc.want {
			t.Fatalf("%q: got %v want %v", tc.id, got, tc.want)
		}
	}
}

func linkFixture(t *testing.T) (*Manager, *http.Cookie) {
	t.Helper()
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	admin := userRecord{ID: linkAdmin, Name: "Admin", Role: "admin", Products: []string{"*"}, ProductsAssigned: true, Permissions: []string{"read", "write", "deploy", "admin"}, LastSignIn: &now}
	account := userRecord{ID: linkAccount, Name: "Provider", Email: "provider@example.test", Role: "member", Products: []string{"p"}, ProductsAssigned: true, Permissions: []string{"read", "write"}, LastSignIn: &now}
	other := userRecord{ID: linkOther, Name: "Other", Role: "member", Products: []string{"p"}, ProductsAssigned: true, Permissions: []string{"read", "write"}, LastSignIn: &now}
	person := userRecord{ID: linkPersonID, Name: "Old", Role: "admin", Products: []string{"p", "q"}, ProductsAssigned: true, Permissions: []string{"read", "write", "deploy", "admin"}}
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Users[admin.ID], st.Users[account.ID], st.Users[other.ID], st.Users[person.ID] = admin, account, other, person
		st.Sessions[hash("admin-session")] = session{PersonID: linkAdmin, Expires: now.Add(time.Hour)}
		st.Sessions[hash("account-session")] = session{PersonID: linkAccount, Expires: now.Add(time.Hour)}
		st.Sessions[hash("other-session")] = session{PersonID: linkOther, Expires: now.Add(time.Hour)}
		st.Agents["agent/old"] = agentRecord{Info: agent{ID: "agent/old", Name: "Old key", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: linkPersonID, Verifier: hash("rcpa_old")}
		st.Agents["agent/new"] = agentRecord{Info: agent{ID: "agent/new", Name: "New key", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: linkAccount, Verifier: hash("rcpa_new")}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return m, &http.Cookie{Name: sessionCookie, Value: "admin-session"}
}

func linkCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	if w.Code == 200 {
		return ""
	}
	return parseBody(t, w)["error"].(string)
}

func TestLinkPointerPreviewSessionsAgentsAndUnlink(t *testing.T) {
	m, admin := linkFixture(t)
	body := `{"account":"` + linkAccount + `","person":"` + linkPersonID + `","preview":true}`
	if w := call(t, m, nil, "POST", "/auth/people/link", body, admin, ""); w.Code != 200 {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if st.Version != 2 || len(st.Links) != 0 {
			t.Fatalf("preview wrote state: v%d links=%v", st.Version, st.Links)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rows, err := m.store.listChanges(context.Background(), 0); err != nil || len(rows) != 0 {
		t.Fatalf("preview audit: %v %v", rows, err)
	}
	body = `{"account":"` + linkAccount + `","person":"` + linkPersonID + `"}`
	if w := call(t, m, nil, "POST", "/auth/people/link", body, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if st.Version != 3 || st.Links[linkAccount].Person != linkPersonID || st.Users[linkPersonID].Name != "Old" || st.Users[linkAccount].Name != "Provider" {
			t.Fatalf("pointer changed records: %#v", st.Links)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	if err := m.store.db.QueryRow(`SELECT payload FROM rcp_auth_private WHERE id=1`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	nonceSize := m.store.aead.NonceSize()
	plain, err := m.store.aead.Open(nil, sealed[:nonceSize], sealed[nonceSize:], []byte("rcp-auth-private-v1"))
	if err != nil {
		t.Fatal(err)
	}
	var oldEnvelope struct{ Version int }
	if err := json.Unmarshal(plain, &oldEnvelope); err != nil {
		t.Fatal(err)
	}
	if oldEnvelope.Version == 2 {
		t.Fatal("version 2 reader would accept linked state and drop Links")
	}
	accountCookie := &http.Cookie{Name: sessionCookie, Value: "account-session"}
	me := call(t, m, nil, "GET", "/auth/me", "", accountCookie, "")
	if me.Code != 200 {
		t.Fatalf("linked session: %d %s", me.Code, me.Body.String())
	}
	principal := parseBody(t, me)["principal"].(map[string]any)
	if principal["id"] != linkPersonID || principal["role"] != "member" || parseBody(t, me)["name"] != "Provider" || strings.Contains(me.Body.String(), "former_ids") {
		t.Fatalf("effective identity: %s", me.Body.String())
	}
	for _, token := range []string{"rcpa_old", "rcpa_new"} {
		w := call(t, m, nil, "GET", "/api/ui-state", "", nil, token)
		if w.Code != 200 || parseBody(t, w)["principal"].(map[string]any)["owner"] != linkPersonID {
			t.Fatalf("linked agent %s: %d %s", token, w.Code, w.Body.String())
		}
	}
	list := call(t, m, nil, "GET", "/auth/agents", "", accountCookie, "")
	if list.Code != 200 || len(parseBody(t, list)["agents"].([]any)) != 2 {
		t.Fatalf("agents: %d %s", list.Code, list.Body.String())
	}
	names := call(t, m, nil, "POST", "/auth/names", `{"ids":["`+linkPersonID+`","`+linkAccount+`"]}`, accountCookie, "")
	got := parseBody(t, names)["names"].(map[string]any)
	if got[linkPersonID].(map[string]any)["name"] != "Provider" || got[linkAccount].(map[string]any)["name"] != "Provider" {
		t.Fatalf("names: %s", names.Body.String())
	}
	users := call(t, m, nil, "GET", "/auth/users", "", admin, "")
	if users.Code != 200 || len(parseBody(t, users)["users"].([]any)) != 4 {
		t.Fatalf("users: %d %s", users.Code, users.Body.String())
	}
	bootstrapShown := false
	for _, raw := range parseBody(t, users)["users"].([]any) {
		row := raw.(map[string]any)
		if row["id"] == "human/admin" {
			bootstrapShown = row["kind"] == "builtin" && row["role"] == "member" && row["living"] == false
		}
	}
	if !bootstrapShown {
		t.Fatalf("builtin administrator missing: %s", users.Body.String())
	}
	if w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/auth/me", "", accountCookie, ""); w.Code != 200 || parseBody(t, w)["principal"].(map[string]any)["id"] != linkAccount {
		t.Fatalf("unlinked session: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_old"); w.Code != 200 || parseBody(t, w)["principal"].(map[string]any)["owner"] != linkPersonID {
		t.Fatalf("old agent: %d %s", w.Code, w.Body.String())
	}
	rows, err := m.store.listChanges(context.Background(), 0)
	if err != nil || len(rows) != 2 || rows[0].Action != "unlink" || rows[1].Action != "link" {
		t.Fatalf("changes: %v %v", rows, err)
	}
}

func TestLinkCreatesBootstrapAdministratorOnlyOnSave(t *testing.T) {
	m, admin := linkFixture(t)
	body := `{"account":"` + linkAdmin + `","person":"human/admin","preview":true}`
	if w := call(t, m, nil, "POST", "/auth/people/link", body, admin, ""); w.Code != 200 {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if _, ok := st.Users["human/admin"]; ok {
			t.Fatal("preview created administrator record")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAdmin+`","person":"human/admin"}`, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		u := st.Users["human/admin"]
		if u.ID != "human/admin" || u.Role != "member" || u.ProductsAssigned || len(u.Permissions) != 0 {
			t.Fatalf("unexpected inherited rights: %+v", u)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := call(t, m, nil, "GET", "/auth/me", "", admin, ""); w.Code != 200 || parseBody(t, w)["principal"].(map[string]any)["id"] != "human/admin" {
		t.Fatalf("linked admin session: %d %s", w.Code, w.Body.String())
	}
	// Keys left after an unlink must have a limit, and the page must know it.
	w := call(t, m, nil, "GET", "/auth/users", "", admin, "")
	for _, row := range parseBody(t, w)["users"].([]any) {
		u := row.(map[string]any)
		if want := u["id"] == "human/admin"; want != (u["stops_at_after_unlink"] != nil) {
			t.Fatalf("limit after unlink: %v", u)
		}
	}
}

func TestLinkedOwnerDeadlineUsesLaterIdleStart(t *testing.T) {
	m, admin := linkFixture(t)
	accountStart := m.now().Add(-2 * time.Hour)
	personStart := m.now().Add(-time.Hour)
	updatePerson(t, m, func(st *authState) {
		a := st.Users[linkAccount]
		a.IdleSince = &accountStart
		a.LastSignIn = nil
		st.Users[linkAccount] = a
		p := st.Users[linkPersonID]
		p.IdleSince = &personStart
		st.Users[linkPersonID] = p
	})
	// Restore a provider sign-in after setting the older account clock.
	updatePerson(t, m, func(st *authState) {
		a := st.Users[linkAccount]
		signed := m.now().Add(-3 * time.Hour)
		a.LastSignIn = &signed
		st.Users[linkAccount] = a
	})
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		u, reason := m.personRights(st, linkPersonID)
		if reason != "" || u.IdleSince == nil || !u.IdleSince.Equal(personStart) {
			t.Fatalf("idle start: %+v %s", u, reason)
		}
		deadline := m.ownerDeadline(u)
		if deadline == nil || !deadline.Equal(personStart.Add(24*time.Hour)) {
			t.Fatalf("deadline: %v", deadline)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledOtherLinkAndAdministratorSelfUnlink(t *testing.T) {
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		p := st.Users[linkPersonID]
		now := m.now()
		p.DisabledAt = &now
		st.Users[linkPersonID] = p
	})
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("disabled other link: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/auth/me", "", &http.Cookie{Name: sessionCookie, Value: "account-session"}, ""); w.Code != 401 {
		t.Fatalf("disabled link enabled account: %d", w.Code)
	}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_new"); w.Code != 401 || parseBody(t, w)["reason"] != "owner_disabled" {
		t.Fatalf("disabled link agent: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("unlink disabled: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/auth/me", "", &http.Cookie{Name: sessionCookie, Value: "account-session"}, ""); w.Code != 401 {
		t.Fatalf("unlink enabled the account: %d", w.Code)
	}

	self, cookie := linkFixture(t)
	if w := call(t, self, nil, "POST", "/auth/people/link", `{"account":"`+linkAdmin+`","person":"`+linkPersonID+`"}`, cookie, ""); w.Code != 200 {
		t.Fatalf("self link: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, self, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAdmin+`"}`, cookie, ""); w.Code != 200 {
		t.Fatalf("self unlink: %d %s", w.Code, w.Body.String())
	}
	if err := self.store.update(context.Background(), func(st *authState) error {
		if len(st.Links) != 0 || st.Version != 3 {
			t.Fatalf("self unlink state: %+v", st.Links)
		}
		if u := st.Users[linkAdmin]; len(u.Products) != 1 || u.Products[0] != "*" {
			t.Fatalf("a wrong link left the administrator narrower: %v", u.Products)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUnlinkRefusesProductsOutsideAdministratorScope(t *testing.T) {
	m, admin := linkFixture(t)
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) { u := st.Users[linkAdmin]; u.Products = []string{"p"}; st.Users[linkAdmin] = u })
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, "")); got != "outside_your_products" {
		t.Fatalf("unlink scope: %s", got)
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if st.Links[linkAccount].Person != linkPersonID {
			t.Fatal("refused unlink removed pointer")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rows, err := m.store.listChanges(context.Background(), 0); err != nil || len(rows) != 1 || rows[0].Action != "link" {
		t.Fatalf("refused unlink audit: %v %v", rows, err)
	}
}

func TestUnlinkRefusesAccountProductsOutsideAdministratorScope(t *testing.T) {
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		person := st.Users[linkPersonID]
		person.Products = []string{"p"}
		st.Users[linkPersonID] = person
		account := st.Users[linkAccount]
		account.Products = []string{"p", "q"}
		st.Users[linkAccount] = account
	})
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) { u := st.Users[linkAdmin]; u.Products = []string{"p"}; st.Users[linkAdmin] = u })
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, "")); got != "outside_your_products" {
		t.Fatalf("unlink widened the account: %s", got)
	}
}

func TestKeyOfOverdueOwnerHasNoLivingOwner(t *testing.T) {
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		old := m.now().Add(-48 * time.Hour)
		u := st.Users[linkAccount]
		u.LastSignIn, u.IdleSince = &old, nil
		st.Users[linkAccount] = u
	})
	body := `{"id":"agent/new","to":"` + linkOther + `","preview":true}`
	if w := call(t, m, nil, "POST", "/auth/agents/transfer", body, admin, ""); w.Code != 200 {
		t.Fatalf("overdue owner: %d %s", w.Code, w.Body.String())
	}
	body = `{"id":"agent/old","to":"` + linkAccount + `","preview":true}`
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/agents/transfer", body, admin, "")); got != "target_not_living" {
		t.Fatalf("overdue target: %s", got)
	}
}

func TestLinkedUseDefaultRefusesAccountRightsOutsideAdminScope(t *testing.T) {
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		account := st.Users[linkAccount]
		account.Products = []string{"q"}
		st.Users[linkAccount] = account
		person := st.Users[linkPersonID]
		person.Products = []string{"p"}
		st.Users[linkPersonID] = person
	})
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	m.config.Products = []string{"q"}
	updatePerson(t, m, func(st *authState) { u := st.Users[linkAdmin]; u.Products = []string{"p"}; st.Users[linkAdmin] = u })
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/users/products", `{"id":"`+linkPersonID+`","use_default":true}`, admin, "")); got != "outside_your_products" {
		t.Fatalf("widened through default: %s", got)
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if !st.Users[linkPersonID].ProductsAssigned {
			t.Fatal("refused default cleared assignment")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLinkRefusals(t *testing.T) {
	base := `{"account":"` + linkAccount + `","person":"` + linkPersonID + `","preview":true}`
	for _, tc := range []struct {
		name, body, code string
		mutate           func(*authState, time.Time)
		cookie           string
	}{
		{"same", `{"account":"` + linkAccount + `","person":"` + linkAccount + `","preview":true}`, "same_account_and_person", nil, ""},
		{"builtin account", `{"account":"` + linkPersonID + `","person":"human/87654321","preview":true}`, "account_is_builtin", nil, ""},
		{"person account", `{"account":"` + linkAccount + `","person":"` + linkOther + `","preview":true}`, "person_is_account", nil, ""},
		{"unknown account", `{"account":"human/` + strings.Repeat("z", 43) + `","person":"` + linkPersonID + `","preview":true}`, "account_unknown", nil, ""},
		{"never signed", base, "account_never_signed_in", func(st *authState, _ time.Time) {
			u := st.Users[linkAccount]
			u.LastSignIn = nil
			st.Users[linkAccount] = u
		}, ""},
		{"disabled account", base, "account_disabled", func(st *authState, n time.Time) {
			u := st.Users[linkAccount]
			u.DisabledAt = &n
			st.Users[linkAccount] = u
		}, ""},
		{"no access account", base, "account_no_access", func(st *authState, n time.Time) {
			u := st.Users[linkAccount]
			u.NoAccessAt = &n
			st.Users[linkAccount] = u
		}, ""},
		{"unknown person", `{"account":"` + linkAccount + `","person":"human/87654321","preview":true}`, "person_unknown", nil, ""},
		{"account linked", base, "account_already_linked", func(st *authState, n time.Time) {
			st.Links[linkAccount] = linkRecord{Person: linkPersonID, At: n}
			st.Version = 3
		}, ""},
		{"person linked", base, "person_already_linked", func(st *authState, n time.Time) {
			st.Links[linkOther] = linkRecord{Person: linkPersonID, At: n}
			st.Version = 3
		}, ""},
		{"admin person needs provider admin", `{"account":"` + linkAccount + `","person":"human/admin","preview":true}`, "administrator_account_required", nil, ""},
		{"self disabled", `{"account":"` + linkAdmin + `","person":"` + linkPersonID + `","preview":true}`, "cannot_link_self_to_disabled", func(st *authState, n time.Time) {
			u := st.Users[linkPersonID]
			u.DisabledAt = &n
			st.Users[linkPersonID] = u
		}, ""},
		{"member", base, "not_administrator", nil, "other-session"},
		{"outside scope", base, "outside_your_products", func(st *authState, _ time.Time) {
			u := st.Users[linkAdmin]
			u.Products = []string{"p"}
			st.Users[linkAdmin] = u
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, admin := linkFixture(t)
			if tc.mutate != nil {
				updatePerson(t, m, func(st *authState) { tc.mutate(st, *st.Users[linkAdmin].LastSignIn) })
			}
			if tc.cookie != "" {
				admin = &http.Cookie{Name: sessionCookie, Value: tc.cookie}
			}
			w := call(t, m, nil, "POST", "/auth/people/link", tc.body, admin, "")
			if got := linkCode(t, w); got != tc.code {
				t.Fatalf("got %q want %q: %d %s", got, tc.code, w.Code, w.Body.String())
			}
			rows, err := m.store.listChanges(context.Background(), 0)
			if err != nil || len(rows) != 0 {
				t.Fatalf("refusal audited: %v %v", rows, err)
			}
		})
	}
	// The handler's second check refuses an administrator whose session changed
	// after initial request authentication.
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) { u := st.Users[linkAdmin]; u.Role = "member"; st.Users[linkAdmin] = u })
	r := httptest.NewRequest("POST", "https://rcp.example/auth/people/link", strings.NewReader(base))
	r.AddCookie(admin)
	w := httptest.NewRecorder()
	m.linkPerson(w, r, Principal{ID: linkAdmin, Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin"}})
	if got := linkCode(t, w); got != "stale_administrator" {
		t.Fatalf("stale admin: %s", w.Body.String())
	}
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/people/link", base, nil, "rcpa_new")); got != "agent_key" {
		t.Fatalf("agent key: %s", got)
	}
	builtin, _ := peopleManager(t, "builtin", 0)
	r = httptest.NewRequest("POST", "https://rcp.example/auth/people/link", strings.NewReader(base))
	w = httptest.NewRecorder()
	builtin.linkPerson(w, r, Principal{ID: "human/admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin"}})
	if got := linkCode(t, w); got != "builtin_mode" {
		t.Fatalf("builtin: %s", got)
	}
}

func TestStaleAdministratorReadsNothing(t *testing.T) {
	m, cookie := linkFixture(t)
	updatePerson(t, m, func(st *authState) { u := st.Users[linkAdmin]; u.Role = "member"; st.Users[linkAdmin] = u })
	p := Principal{ID: linkAdmin, Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin"}}
	for path, read := range map[string]func(http.ResponseWriter, *http.Request, Principal){"/auth/changes": m.changes, "/auth/users": m.peopleManage} {
		r := httptest.NewRequest("GET", "https://rcp.example"+path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		read(w, r, p)
		if got := linkCode(t, w); got != "stale_administrator" {
			t.Fatalf("%s: %s", path, got)
		}
	}
}

func TestTransferNarrowingAndAuditRollback(t *testing.T) {
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		a := st.Agents["agent/old"]
		a.Info.Products, a.Info.Permissions, a.Info.SignIn = []string{"p", "q"}, []string{"read", "deploy", "admin"}, true
		st.Agents["agent/old"] = a
	})
	preview := `{"id":"agent/old","to":"` + linkOther + `","preview":true}`
	w := call(t, m, nil, "POST", "/auth/agents/transfer", preview, admin, "")
	if w.Code != 200 {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	if rows, _ := m.store.listChanges(context.Background(), 0); len(rows) != 0 {
		t.Fatalf("preview audited: %v", rows)
	}
	w = call(t, m, nil, "POST", "/auth/agents/transfer", `{"id":"agent/old","to":"`+linkOther+`"}`, admin, "")
	if w.Code != 200 {
		t.Fatalf("transfer: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		a := st.Agents["agent/old"]
		if a.Owner != linkOther || a.Info.SignIn || !sameStrings(a.Info.Products, []string{"p"}) || !sameStrings(a.Info.Permissions, []string{"read"}) {
			t.Fatalf("transfer state: %+v", a)
		}
		// A new owner who gets more later does not widen the key.
		u := st.Users[linkOther]
		u.Role, u.Products, u.Permissions = "admin", []string{"*"}, []string{"read", "write", "deploy", "admin"}
		st.Users[linkOther] = u
		if got, reason := m.agentPrincipal(st, a, m.now()); reason != "" || !sameStrings(got.Products, []string{"p"}) || !sameStrings(got.Permissions, []string{"read"}) {
			t.Fatalf("key widened with its owner: %+v %s", got, reason)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/agents/transfer", preview, admin, "")); got != "owner_is_living" {
		t.Fatalf("living owner: %s", got)
	}
	if rows, _ := m.store.listChanges(context.Background(), 0); len(rows) != 1 || rows[0].Action != "transfer" {
		t.Fatalf("audit: %v", rows)
	}

	m2, admin2 := linkFixture(t)
	if _, err := m2.store.db.Exec(`DROP TABLE rcp_auth_changes`); err != nil {
		t.Fatal(err)
	}
	w = call(t, m2, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin2, "")
	if w.Code != 503 {
		t.Fatalf("audit failure allowed link: %d %s", w.Code, w.Body.String())
	}
	if err := m2.store.update(context.Background(), func(st *authState) error {
		if st.Version != 2 || len(st.Links) != 0 {
			t.Fatalf("failed audit committed link: %+v", st.Links)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTransferRefusalsAndUnlinkCannotWiden(t *testing.T) {
	for _, tc := range []struct {
		name, body, code, cookie string
		mutate                   func(*authState, time.Time)
	}{
		{"missing", `{"id":"agent/missing","to":"` + linkOther + `","preview":true}`, "agent_not_found", "", nil},
		{"revoked", `{"id":"agent/old","to":"` + linkOther + `","preview":true}`, "agent_revoked", "", func(st *authState, n time.Time) {
			a := st.Agents["agent/old"]
			a.Info.RevokedAt = &n
			st.Agents["agent/old"] = a
		}},
		{"living", `{"id":"agent/new","to":"` + linkOther + `","preview":true}`, "owner_is_living", "", nil},
		{"target dead", `{"id":"agent/old","to":"` + linkPersonID + `","preview":true}`, "target_not_living", "", nil},
		{"target disabled", `{"id":"agent/old","to":"` + linkOther + `","preview":true}`, "target_not_living", "", func(st *authState, n time.Time) { u := st.Users[linkOther]; u.DisabledAt = &n; st.Users[linkOther] = u }},
		{"target no access", `{"id":"agent/old","to":"` + linkOther + `","preview":true}`, "target_not_living", "", func(st *authState, n time.Time) { u := st.Users[linkOther]; u.NoAccessAt = &n; st.Users[linkOther] = u }},
		{"empty rights", `{"id":"agent/old","to":"` + linkOther + `","preview":true}`, "empty_intersection", "", func(st *authState, _ time.Time) {
			a := st.Agents["agent/old"]
			a.Info.Products = []string{"q"}
			st.Agents["agent/old"] = a
		}},
		{"outside scope", `{"id":"agent/old","to":"` + linkOther + `","preview":true}`, "outside_your_products", "", func(st *authState, _ time.Time) {
			u := st.Users[linkAdmin]
			u.Products = []string{"q"}
			st.Users[linkAdmin] = u
		}},
		{"member", `{"id":"agent/old","to":"` + linkOther + `","preview":true}`, "not_administrator", "other-session", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, admin := linkFixture(t)
			if tc.mutate != nil {
				updatePerson(t, m, func(st *authState) { tc.mutate(st, *st.Users[linkAdmin].LastSignIn) })
			}
			if tc.cookie != "" {
				admin = &http.Cookie{Name: sessionCookie, Value: tc.cookie}
			}
			w := call(t, m, nil, "POST", "/auth/agents/transfer", tc.body, admin, "")
			if got := linkCode(t, w); got != tc.code {
				t.Fatalf("got %s want %s: %d %s", got, tc.code, w.Code, w.Body.String())
			}
			if rows, err := m.store.listChanges(context.Background(), 0); err != nil || len(rows) != 0 {
				t.Fatalf("refusal recorded: %v %v", rows, err)
			}
		})
	}
	m, admin := linkFixture(t)
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, "")); got != "account_not_linked" {
		t.Fatalf("unlinked refusal: %s", got)
	}
	updatePerson(t, m, func(st *authState) {
		person := st.Users[linkPersonID]
		person.ProductsAssigned = false
		person.Products = nil
		st.Users[linkPersonID] = person
	})
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		u := st.Users[linkAccount]
		if !u.ProductsAssigned || len(u.Products) != 1 || u.Products[0] != "p" {
			t.Fatalf("unlink widened account: %+v", u)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/auth/people/unlink", "/auth/agents/transfer"} {
		body := `{"account":"` + linkAccount + `"}`
		if path == "/auth/agents/transfer" {
			body = `{"id":"agent/old","to":"` + linkOther + `","preview":true}`
		}
		if got := linkCode(t, call(t, m, nil, "POST", path, body, nil, "rcpa_new")); got != "agent_key" {
			t.Fatalf("%s agent key: %s", path, got)
		}
		builtin, _ := peopleManager(t, "builtin", 0)
		r := httptest.NewRequest("POST", "https://rcp.example"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		p := Principal{ID: "human/admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin"}}
		if path == "/auth/people/unlink" {
			builtin.unlinkPerson(w, r, p)
		} else {
			builtin.transferAgent(w, r, p)
		}
		if got := linkCode(t, w); got != "builtin_mode" {
			t.Fatalf("%s builtin: %s", path, got)
		}
	}
	for _, path := range []string{"/auth/people/unlink", "/auth/agents/transfer"} {
		stale, cookie := linkFixture(t)
		if path == "/auth/people/unlink" {
			if w := call(t, stale, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, cookie, ""); w.Code != 200 {
				t.Fatalf("setup link: %d", w.Code)
			}
		}
		updatePerson(t, stale, func(st *authState) { u := st.Users[linkAdmin]; u.Role = "member"; st.Users[linkAdmin] = u })
		body := `{"account":"` + linkAccount + `"}`
		if path == "/auth/agents/transfer" {
			body = `{"id":"agent/old","to":"` + linkOther + `","preview":true}`
		}
		r := httptest.NewRequest("POST", "https://rcp.example"+path, strings.NewReader(body))
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		p := Principal{ID: linkAdmin, Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin"}}
		if path == "/auth/people/unlink" {
			stale.unlinkPerson(w, r, p)
		} else {
			stale.transferAgent(w, r, p)
		}
		if got := linkCode(t, w); got != "stale_administrator" {
			t.Fatalf("%s stale: %s", path, got)
		}
	}
}

func TestLinkPreviewPrivateCountsAreOptional(t *testing.T) {
	m, admin := linkFixture(t)
	body := `{"account":"` + linkAccount + `","person":"` + linkPersonID + `","preview":true}`
	preview := func() map[string]any {
		t.Helper()
		w := call(t, m, nil, "POST", "/auth/people/link", body, admin, "")
		if w.Code != 200 {
			t.Fatalf("preview: %d %s", w.Code, w.Body.String())
		}
		return parseBody(t, w)["private_products"].(map[string]any)
	}
	if counts := preview(); counts["person"] != nil || counts["account"] != nil {
		t.Fatalf("missing counter: %v", counts)
	}
	m.SetPrivateProductCounter(func(_ context.Context, id string) (int, error) {
		if id == linkPersonID {
			return 0, errors.New("unavailable")
		}
		return 2, nil
	})
	if counts := preview(); counts["person"] != nil || counts["account"] != float64(2) {
		t.Fatalf("failing counter: %v", counts)
	}
	if rows, err := m.store.listChanges(context.Background(), 0); err != nil || len(rows) != 0 {
		t.Fatalf("preview recorded: %v %v", rows, err)
	}
}

func TestLinkedPeopleMutationsAndChangeAccess(t *testing.T) {
	m, admin := linkFixture(t)
	account := &http.Cookie{Name: sessionCookie, Value: "account-session"}
	if w := call(t, m, nil, "POST", "/auth/people/link", `{"account":"`+linkAccount+`","person":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "POST", "/auth/users/products", `{"id":"`+linkPersonID+`","products":["q"]}`, admin, ""); w.Code != 200 {
		t.Fatalf("products: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if st.Users[linkAccount].Products[0] != "q" || st.Users[linkPersonID].Products[0] != "q" {
			t.Fatal("explicit Products missed a record")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := call(t, m, nil, "POST", "/auth/users/disable", `{"id":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/auth/me", "", account, ""); w.Code != 401 {
		t.Fatalf("disabled session: %d", w.Code)
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if st.Users[linkAccount].DisabledAt == nil || st.Users[linkPersonID].DisabledAt == nil || st.Sessions[hash(account.Value)].PersonID != "" {
			t.Fatal("disable missed linked account or session")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	updatePerson(t, m, func(st *authState) {
		st.Sessions[hash("account-session2")] = session{PersonID: linkAccount, Expires: m.now().Add(time.Hour)}
		st.Sessions[hash("builtin-session2")] = session{PersonID: linkPersonID, Expires: m.now().Add(time.Hour)}
	})
	if w := call(t, m, nil, "POST", "/auth/users/enable", `{"id":"`+linkPersonID+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("enable: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if st.Users[linkAccount].DisabledAt != nil || st.Users[linkPersonID].DisabledAt != nil || st.Sessions[hash("account-session2")].PersonID != "" || st.Sessions[hash("builtin-session2")].PersonID != "" {
			t.Fatal("enable missed linked account")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := call(t, m, nil, "POST", "/auth/people/unlink", `{"account":"`+linkAccount+`"}`, admin, ""); w.Code != 200 {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		u := st.Users[linkAccount]
		if !u.ProductsAssigned || len(u.Products) != 1 || u.Products[0] != "q" {
			t.Fatalf("unlink failed to retain person assignment: %+v", u)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := call(t, m, nil, "GET", "/auth/changes", "", admin, ""); w.Code != 200 || len(parseBody(t, w)["changes"].([]any)) != 2 {
		t.Fatalf("changes: %d %s", w.Code, w.Body.String())
	}
	if got := linkCode(t, call(t, m, nil, "GET", "/auth/changes", "", &http.Cookie{Name: sessionCookie, Value: "other-session"}, "")); got != "not_administrator" {
		t.Fatalf("member changes: %s", got)
	}
	if got := linkCode(t, call(t, m, nil, "GET", "/auth/changes", "", nil, "rcpa_new")); got != "agent_key" {
		t.Fatalf("agent changes: %s", got)
	}
	if got := linkCode(t, call(t, m, nil, "GET", "/auth/changes?before=bad", "", admin, "")); got != "invalid_before" {
		t.Fatalf("before: %s", got)
	}
}

func TestOwnerRevokeIsAuditedWithoutProfile(t *testing.T) {
	m, _ := linkFixture(t)
	owner := &http.Cookie{Name: sessionCookie, Value: "account-session"}
	w := call(t, m, nil, "POST", "/auth/agents/revoke", `{"id":"agent/new"}`, owner, "")
	if w.Code != 200 {
		t.Fatalf("owner revoke: %d %s", w.Code, w.Body.String())
	}
	rows, err := m.store.listChanges(context.Background(), 0)
	if err != nil || len(rows) != 1 || rows[0].Action != "revoke" || rows[0].ByID != linkAccount {
		t.Fatalf("revoke audit: %v %v", rows, err)
	}
	if strings.Contains(string(rows[0].Details), "Provider") || strings.Contains(string(rows[0].Details), "example.test") || strings.Contains(string(rows[0].Details), "rcpa_new") {
		t.Fatalf("profile or key in audit: %s", rows[0].Details)
	}
}

func TestModeSwitchRefusesOldBrowserSessionsAndKeepsAgentGrace(t *testing.T) {
	m, now := peopleManager(t, "builtin", 0)
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Users[linkPersonID] = userRecord{ID: linkPersonID, Role: "admin", Products: []string{"p"}, ProductsAssigned: true, Permissions: []string{"read", "admin"}}
		st.Users[linkAccount] = userRecord{ID: linkAccount, Role: "admin", Products: []string{"p"}, ProductsAssigned: true, Permissions: []string{"read", "admin"}, LastSignIn: &now}
		st.Sessions[hash("old-browser")] = session{PersonID: linkPersonID, Expires: now.Add(time.Hour)}
		st.Sessions[hash("provider-browser")] = session{PersonID: linkAccount, Expires: now.Add(time.Hour)}
		st.Agents["agent/legacy"] = agentRecord{Info: agent{ID: "agent/legacy", Products: []string{"p"}, Permissions: []string{"read", "admin"}}, Owner: linkPersonID, Verifier: hash("rcpa_legacy")}
		st.Agents["agent/provider"] = agentRecord{Info: agent{ID: "agent/provider", Products: []string{"p"}, Permissions: []string{"read", "admin"}}, Owner: linkAccount, Verifier: hash("rcpa_provider")}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := call(t, m, nil, "GET", "/auth/me", "", &http.Cookie{Name: sessionCookie, Value: "provider-browser"}, ""); w.Code != 401 {
		t.Fatalf("account browser in builtin: %d", w.Code)
	}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_provider"); w.Code != 200 || len(parseBody(t, w)["principal"].(map[string]any)["permissions"].([]any)) != 1 {
		t.Fatalf("account agent in builtin: %d %s", w.Code, w.Body.String())
	}
	c := m.config
	c.Mode = "oidc"
	limit := 24 * time.Hour
	c.OwnerMaxIdle = &limit
	if err := m.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	m.store, m.config = store, c
	if err := m.store.update(context.Background(), func(st *authState) error {
		if _, ok := st.Sessions[hash("old-browser")]; ok {
			t.Fatal("startup retained builtin session")
		}
		if st.Users[linkPersonID].IdleSince == nil {
			t.Fatal("startup missed grace period")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := call(t, m, nil, "GET", "/auth/me", "", &http.Cookie{Name: sessionCookie, Value: "old-browser"}, ""); w.Code != 401 {
		t.Fatalf("builtin browser in oidc: %d", w.Code)
	}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_legacy"); w.Code != 200 || len(parseBody(t, w)["principal"].(map[string]any)["permissions"].([]any)) != 1 {
		t.Fatalf("builtin agent grace: %d %s", w.Code, w.Body.String())
	}
}

func TestVersionFourBoundary(t *testing.T) {
	m, _ := linkFixture(t)
	if err := m.store.update(context.Background(), func(st *authState) error { st.Version = 3; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if st.Version != 3 {
			t.Fatal("version 3 refused")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.store.update(context.Background(), func(st *authState) error { st.Version = 4; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := m.store.update(context.Background(), func(st *authState) error { return nil }); err != nil {
		t.Fatal("version 4 refused", err)
	}
	if err := m.store.update(context.Background(), func(st *authState) error { st.Version = 5; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := m.store.update(context.Background(), func(st *authState) error { return nil }); err == nil {
		t.Fatal("version 5 accepted")
	}
}
