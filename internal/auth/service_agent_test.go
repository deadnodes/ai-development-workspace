package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func seedServiceDevice(t *testing.T, m *Manager, name string, products, permissions []string) (string, string) {
	t.Helper()
	deviceCode := randomToken()
	userCode := "SERVICE-CODE"
	updatePerson(t, m, func(st *authState) {
		st.Devices[hash(deviceCode)] = device{Name: name, UserHash: m.mac("user-code", normalizeCode(userCode)), Status: "pending", Products: products, Permissions: permissions, Expires: m.now().Add(time.Hour)}
	})
	return deviceCode, userCode
}

func serviceApproval(userCode, purpose, responsible string) string {
	b, _ := json.Marshal(map[string]any{"user_code": userCode, "service": true, "purpose": purpose, "responsible": responsible})
	return string(b)
}

func TestServiceAgentApprovalIssueAndAudit(t *testing.T) {
	m, admin := linkFixture(t)
	privateName := "private-person-UniqueΦ"
	privatePurpose := "ops <script>alert(1)</script>"
	privateEmail := "private-person-unique@example.test"
	deviceCode, userCode := seedServiceDevice(t, m, privateName, []string{"p"}, []string{"read", "write"})
	responsibleSigned := m.now().Add(-10 * time.Minute)
	updatePerson(t, m, func(st *authState) {
		u := st.Users[linkAdmin]
		old := m.now().Add(-time.Hour)
		u.LastSignIn = &old
		st.Users[linkAdmin] = u
		responsible := st.Users[linkOther]
		responsible.LastSignIn = &responsibleSigned
		responsible.Name, responsible.Email = privateName, privateEmail
		st.Users[linkOther] = responsible
	})
	if w := call(t, m, nil, "POST", "/auth/device/approve", serviceApproval(userCode, "  "+privatePurpose+"  ", linkOther), admin, ""); w.Code != 200 {
		t.Fatalf("approval: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		d := st.Devices[hash(deviceCode)]
		if st.Version != 4 || !d.Service || d.Status != "approved" || d.Owner != linkOther || d.ApprovedBy != linkAdmin || d.Purpose != privatePurpose || !st.Users[linkAdmin].LastSignIn.Equal(m.now()) || !st.Users[linkOther].LastSignIn.Equal(responsibleSigned) {
			t.Fatalf("approved state: version=%d device=%+v", st.Version, d)
		}
	})
	if rows, err := m.store.listChanges(context.Background(), 0); err != nil || len(rows) != 0 {
		t.Fatalf("audit before issue: %v %v", rows, err)
	}
	var logged bytes.Buffer
	priorLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(priorLogger)
	w := call(t, m, nil, "POST", "/auth/device/token", `{"grant_type":"`+deviceGrant+`","device_code":"`+deviceCode+`"}`, nil, "")
	if w.Code != 200 {
		t.Fatalf("issue: %d %s", w.Code, w.Body.String())
	}
	token := parseBody(t, w)["access_token"].(string)
	w = call(t, m, nil, "GET", "/api/ui-state", "", nil, token)
	if w.Code != 200 {
		t.Fatalf("service key: %d %s", w.Code, w.Body.String())
	}
	p := parseBody(t, w)["principal"].(map[string]any)
	if p["service"] != true || p["owner"] != linkOther || p["role"] != "member" || strings.Contains(w.Body.String(), privateName) || strings.Contains(w.Body.String(), privateEmail) || strings.Contains(w.Body.String(), privatePurpose) {
		t.Fatalf("principal: %s", w.Body.String())
	}
	for _, cookie := range []*http.Cookie{admin, {Name: sessionCookie, Value: "other-session"}} {
		w = call(t, m, nil, "GET", "/auth/agents", "", cookie, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"service":true`) || !strings.Contains(w.Body.String(), `"purpose":"ops \u003cscript\u003e`) {
			t.Fatalf("agent list: %d %s", w.Code, w.Body.String())
		}
	}
	rows, err := m.store.listChanges(context.Background(), 0)
	if err != nil || len(rows) != 1 || rows[0].Action != "service_agent" || rows[0].ByID != linkAdmin || bytes.Contains(rows[0].Details, []byte(privateName)) || bytes.Contains(rows[0].Details, []byte(privateEmail)) || bytes.Contains(rows[0].Details, []byte(privatePurpose)) {
		t.Fatalf("audit: %v %v", rows, err)
	}
	if strings.Contains(logged.String(), privateName) || strings.Contains(logged.String(), privateEmail) || strings.Contains(logged.String(), privatePurpose) {
		t.Fatalf("private values entered log: %s", logged.String())
	}
	var details map[string]string
	if json.Unmarshal(rows[0].Details, &details) != nil || details["responsible"] != linkOther || !strings.HasPrefix(details["id"], "agent/") {
		t.Fatalf("audit details: %s", rows[0].Details)
	}
}

func TestServiceAgentApprovalRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, purpose, responsible, code, cookie string
		products, permissions                    []string
		mutate                                   func(*authState, time.Time)
	}{
		{"member forged", "ops", linkOther, "not_administrator", "other-session", []string{"p"}, []string{"read"}, nil},
		{"empty purpose", "  ", linkOther, "invalid_request", "", []string{"p"}, []string{"read"}, nil},
		{"control purpose", "ops\nnow", linkOther, "invalid_request", "", []string{"p"}, []string{"read"}, nil},
		{"long purpose", strings.Repeat("é", 201), linkOther, "invalid_request", "", []string{"p"}, []string{"read"}, nil},
		{"missing responsible", "ops", "", "invalid_request", "", []string{"p"}, []string{"read"}, nil},
		{"unknown responsible", "ops", "human/unknown", "responsible_not_living", "", []string{"p"}, []string{"read"}, nil},
		{"disabled responsible", "ops", linkOther, "responsible_not_living", "", []string{"p"}, []string{"read"}, func(st *authState, n time.Time) { u := st.Users[linkOther]; u.DisabledAt = &n; st.Users[linkOther] = u }},
		{"no access responsible", "ops", linkOther, "responsible_not_living", "", []string{"p"}, []string{"read"}, func(st *authState, n time.Time) { u := st.Users[linkOther]; u.NoAccessAt = &n; st.Users[linkOther] = u }},
		{"unsigned responsible", "ops", linkOther, "responsible_not_living", "", []string{"p"}, []string{"read"}, func(st *authState, _ time.Time) {
			u := st.Users[linkOther]
			u.LastSignIn = nil
			st.Users[linkOther] = u
		}},
		{"responsible lacks product", "ops", linkOther, "responsible_lacks_rights", "", []string{"q"}, []string{"read"}, nil},
		{"responsible lacks permission", "ops", linkOther, "responsible_lacks_rights", "", []string{"p"}, []string{"deploy"}, nil},
		{"admin lacks product", "ops", linkOther, "invalid_scope", "", []string{"p"}, []string{"read"}, func(st *authState, _ time.Time) {
			u := st.Users[linkAdmin]
			u.Products = []string{"q"}
			st.Users[linkAdmin] = u
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, admin := linkFixture(t)
			deviceCode, userCode := seedServiceDevice(t, m, "agent", tc.products, tc.permissions)
			if tc.mutate != nil {
				updatePerson(t, m, func(st *authState) { tc.mutate(st, m.now()) })
			}
			if tc.cookie != "" {
				admin = &http.Cookie{Name: sessionCookie, Value: tc.cookie}
			}
			w := call(t, m, nil, "POST", "/auth/device/approve", serviceApproval(userCode, tc.purpose, tc.responsible), admin, "")
			if got := linkCode(t, w); got != tc.code {
				t.Fatalf("got %s want %s: %d %s", got, tc.code, w.Code, w.Body.String())
			}
			updatePerson(t, m, func(st *authState) {
				if st.Version != 2 || st.Devices[hash(deviceCode)].Status != "pending" {
					t.Fatalf("refusal changed state: version=%d device=%+v", st.Version, st.Devices[hash(deviceCode)])
				}
			})
		})
	}
}

func TestServiceAgentApprovalRechecksAdministratorInStore(t *testing.T) {
	m, admin := linkFixture(t)
	_, userCode := seedServiceDevice(t, m, "agent", []string{"p"}, []string{"read"})
	r := httptest.NewRequest("POST", "/auth/device/approve", strings.NewReader(serviceApproval(userCode, "ops", linkOther)))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(admin)
	p := Principal{ID: linkAdmin, Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "admin"}}
	updatePerson(t, m, func(st *authState) { u := st.Users[linkAdmin]; u.Role = "member"; st.Users[linkAdmin] = u })
	w := httptest.NewRecorder()
	m.deviceApprove(w, r, p)
	if got := linkCode(t, w); got != "stale_administrator" {
		t.Fatalf("stale administrator: %d %s", w.Code, w.Body.String())
	}
}

func TestServiceAgentDenialDoesNotRaiseVersion(t *testing.T) {
	m, admin := linkFixture(t)
	deviceCode, userCode := seedServiceDevice(t, m, "agent", []string{"p"}, []string{"read"})
	w := call(t, m, nil, "POST", "/auth/device/deny", serviceApproval(userCode, "ops", linkOther), admin, "")
	if w.Code != 200 {
		t.Fatalf("deny: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		d := st.Devices[hash(deviceCode)]
		if st.Version != 2 || d.Status != "denied" || d.Service {
			t.Fatalf("denial promoted record: version=%d device=%+v", st.Version, d)
		}
	})
}

func TestServiceAgentIssueRechecksResponsibleAndAdmin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*authState, time.Time)
	}{
		{"disabled", func(st *authState, n time.Time) { u := st.Users[linkOther]; u.DisabledAt = &n; st.Users[linkOther] = u }},
		{"product removed", func(st *authState, _ time.Time) {
			u := st.Users[linkOther]
			u.Products = []string{"q"}
			st.Users[linkOther] = u
		}},
		{"permission removed", func(st *authState, _ time.Time) {
			u := st.Users[linkOther]
			u.Permissions = []string{"write"}
			st.Users[linkOther] = u
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, admin := linkFixture(t)
			deviceCode, userCode := seedServiceDevice(t, m, "agent", []string{"p"}, []string{"read"})
			if w := call(t, m, nil, "POST", "/auth/device/approve", serviceApproval(userCode, "ops", linkOther), admin, ""); w.Code != 200 {
				t.Fatal(w.Body.String())
			}
			updatePerson(t, m, func(st *authState) { tc.mutate(st, m.now()) })
			w := call(t, m, nil, "POST", "/auth/device/token", `{"grant_type":"`+deviceGrant+`","device_code":"`+deviceCode+`"}`, nil, "")
			if got := linkCode(t, w); got != "access_denied" {
				t.Fatalf("issued despite change: %d %s", w.Code, w.Body.String())
			}
			updatePerson(t, m, func(st *authState) {
				if len(st.Agents) != 2 || st.Devices[hash(deviceCode)].Status != "approved" {
					t.Fatalf("failed issue changed state: agents=%d device=%+v", len(st.Agents), st.Devices[hash(deviceCode)])
				}
			})
		})
	}
}

func TestServiceAgentTransferKeepsAndNarrowsKey(t *testing.T) {
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		a := st.Agents["agent/new"]
		a.Service, a.Purpose = true, "automation"
		a.Info.Products, a.Info.Permissions = []string{"p", "q"}, []string{"read", "write"}
		st.Agents["agent/new"] = a
		original := st.Users[linkAccount]
		original.Products = []string{"p", "q"}
		st.Users[linkAccount] = original
		u := st.Users[linkOther]
		u.Permissions = []string{"read"}
		st.Users[linkOther] = u
	})
	m.SetPrivateProductCounter(func(_ context.Context, id string) (int, error) {
		if id != "agent/new" {
			t.Fatalf("counter id %s", id)
		}
		return 2, nil
	})
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/agents/transfer", `{"id":"agent/new","to":"`+linkAccount+`","preview":true}`, admin, "")); got != "same_person" {
		t.Fatalf("same person: %s", got)
	}
	preview := call(t, m, nil, "POST", "/auth/agents/transfer", `{"id":"agent/new","to":"`+linkOther+`","preview":true}`, admin, "")
	if preview.Code != 200 || parseBody(t, preview)["private_products"] != float64(2) {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
	}
	w := call(t, m, nil, "POST", "/auth/agents/transfer", `{"id":"agent/new","to":"`+linkOther+`"}`, admin, "")
	if w.Code != 200 {
		t.Fatalf("transfer: %d %s", w.Code, w.Body.String())
	}
	w = call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_new")
	if w.Code != 200 || parseBody(t, w)["principal"].(map[string]any)["owner"] != linkOther {
		t.Fatalf("same key stopped: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		a := st.Agents["agent/new"]
		if !a.Service || a.Owner != linkOther || !sameStrings(a.Info.Products, []string{"p"}) || !sameStrings(a.Info.Permissions, []string{"read"}) {
			t.Fatalf("transfer state: %+v", a)
		}
		u := st.Users[linkOther]
		u.Permissions = []string{"read", "write", "deploy", "admin"}
		u.Role = "admin"
		st.Users[linkOther] = u
	})
	w = call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_new")
	if got := parseBody(t, w)["principal"].(map[string]any)["permissions"].([]any); len(got) != 1 || got[0] != "read" {
		t.Fatalf("key widened: %s", w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users[linkOther]
		n := m.now()
		u.DisabledAt = &n
		st.Users[linkOther] = u
	})
	w = call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_new")
	if w.Code != 401 || parseBody(t, w)["reason"] != "owner_disabled" {
		t.Fatalf("disabled owner key: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) { u := st.Users[linkOther]; u.DisabledAt = nil; st.Users[linkOther] = u })
	if w = call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_new"); w.Code != 200 {
		t.Fatalf("same key did not recover: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) { u := st.Users[linkOther]; u.Role = "member"; st.Users[linkOther] = u })
	if got := linkCode(t, call(t, m, nil, "POST", "/auth/agents/transfer", `{"id":"agent/new","to":"`+linkAccount+`","preview":true}`, &http.Cookie{Name: sessionCookie, Value: "other-session"}, "")); got != "not_administrator" {
		t.Fatalf("responsible transferred without admin: %s", got)
	}
	if w := call(t, m, nil, "POST", "/auth/agents/revoke", `{"id":"agent/new"}`, &http.Cookie{Name: sessionCookie, Value: "other-session"}, ""); w.Code != 200 {
		t.Fatalf("responsible could not revoke: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_new"); w.Code != 401 || parseBody(t, w)["reason"] != "agent_revoked" {
		t.Fatalf("revoked key works: %d %s", w.Code, w.Body.String())
	}
}

func TestServiceAgentTransferRejectsLinkedSamePerson(t *testing.T) {
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		st.Links[linkAccount] = linkRecord{Person: linkPersonID}
		a := st.Agents["agent/new"]
		a.Owner, a.Service, a.Purpose = linkPersonID, true, "automation"
		st.Agents[a.Info.ID] = a
	})
	for _, target := range []string{linkPersonID, linkAccount} {
		for _, preview := range []bool{true, false} {
			body, _ := json.Marshal(map[string]any{"id": "agent/new", "to": target, "preview": preview})
			if got := linkCode(t, call(t, m, nil, "POST", "/auth/agents/transfer", string(body), admin, "")); got != "same_person" {
				t.Fatalf("same linked person through %s preview=%v: %s", target, preview, got)
			}
		}
	}
}

func TestServiceAgentCannotBecomeAdministratorOrSignIn(t *testing.T) {
	m, _ := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		st.Agents["agent/service"] = agentRecord{Info: agent{ID: "agent/service", Products: []string{"*"}, Permissions: []string{"read", "admin"}, SignIn: true}, Owner: linkAdmin, Verifier: hash("rcpa_service"), Service: true, Purpose: "ops"}
	})
	w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_service")
	if w.Code != 200 || strings.Contains(w.Body.String(), `"admin"`) {
		t.Fatalf("service admin: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if p := m.sessionPrincipal(st, session{PersonID: linkAdmin, KeyID: "agent/service"}); p.ID != "" {
			t.Fatalf("service browser session: %+v", p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.config.Mode = "builtin"
	m.store.mode = "builtin"
	w = call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_service")
	if w.Code != 200 || strings.Contains(w.Body.String(), `"admin"`) || parseBody(t, w)["principal"].(map[string]any)["service"] != true {
		t.Fatalf("service rights after mode return: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if _, _, ok := m.builtinSignInPrincipal(st, "rcpa_service"); ok {
			t.Fatal("service key signed in after mode return")
		}
		if st.Version != 4 {
			t.Fatalf("version fell back: %d", st.Version)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestServiceAgentStopsForResponsiblePerson(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		mutate       func(*userRecord, time.Time)
	}{
		{"disabled", "owner_disabled", func(u *userRecord, n time.Time) { u.DisabledAt = &n }},
		{"no access", "owner_no_access", func(u *userRecord, n time.Time) { u.NoAccessAt = &n }},
		{"sign in overdue", "owner_sign_in_required", func(u *userRecord, n time.Time) { old := n.Add(-24 * time.Hour); u.LastSignIn = &old }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := linkFixture(t)
			updatePerson(t, m, func(st *authState) {
				st.Version = 4
				a := st.Agents["agent/new"]
				a.Service = true
				st.Agents["agent/new"] = a
				u := st.Users[linkAccount]
				tc.mutate(&u, m.now())
				st.Users[linkAccount] = u
			})
			w := call(t, m, nil, "GET", "/api/ui-state", "", nil, "rcpa_new")
			if w.Code != 401 || parseBody(t, w)["reason"] != tc.reason {
				t.Fatalf("service did not stop: %d %s", w.Code, w.Body.String())
			}
		})
	}
	m, _ := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		a := st.Agents["agent/new"]
		a.Service = true
		st.Agents["agent/new"] = a
		u := st.Users[linkAccount]
		withinWarning := m.now().Add(-20 * time.Hour)
		u.LastSignIn = &withinWarning
		st.Users[linkAccount] = u
	})
	r := httptest.NewRequest("GET", "/api/ui-state", nil)
	r.Header.Set("Authorization", "Bearer rcpa_new")
	p, _, reason, err := m.authenticate(r)
	if err != nil || reason != "" || p.AgentAccessWarning == nil || p.AgentAccessWarning.Owner != linkAccount || !strings.Contains(p.AgentAccessWarning.Message, "Ask the responsible person") || strings.Contains(p.AgentAccessWarning.Message, "person who connected") {
		t.Fatalf("warning: %+v %q %v", p.AgentAccessWarning, reason, err)
	}
}

func TestServiceAgentApprovalPageAndModeRefusals(t *testing.T) {
	m, admin := linkFixture(t)
	_, userCode := seedServiceDevice(t, m, `<img src=x onerror=alert(1)>`, []string{"p"}, []string{"read"})
	page := call(t, m, nil, "GET", "/auth/device?user_code="+url.QueryEscape(userCode), "", admin, "")
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Service agent") || strings.Contains(page.Body.String(), `<img src=x onerror=alert(1)>`) || !strings.Contains(page.Body.String(), "&lt;img") {
		t.Fatalf("admin page: %d %s", page.Code, page.Body.String())
	}
	member := &http.Cookie{Name: sessionCookie, Value: "other-session"}
	page = call(t, m, nil, "GET", "/auth/device?user_code="+url.QueryEscape(userCode), "", member, "")
	if page.Code != 200 || strings.Contains(page.Body.String(), "Service agent") || strings.Contains(page.Body.String(), `name="responsible"`) {
		t.Fatalf("member saw choice: %d %s", page.Code, page.Body.String())
	}
	for _, body := range []string{
		`{"user_code":"` + userCode + `","purpose":"ops"}`,
		`{"user_code":"` + userCode + `","responsible":"` + linkOther + `"}`,
		`{"user_code":"` + userCode + `","purpose":null}`,
		`{"user_code":"` + userCode + `","responsible":null}`,
	} {
		if got := linkCode(t, call(t, m, nil, "POST", "/auth/device/approve", body, admin, "")); got != "invalid_request" {
			t.Fatalf("fields without service: %s", got)
		}
	}
	for _, mode := range []string{"builtin", "local"} {
		t.Run(mode, func(t *testing.T) {
			other, now := peopleManager(t, mode, 0)
			_ = now
			req := httptest.NewRequest("POST", "/auth/device/approve", strings.NewReader(`{"user_code":"CODE","service":true,"purpose":"ops","responsible":"human/person"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			other.deviceApprove(w, req, Principal{ID: "human/admin", Kind: "human", Role: "admin", Permissions: []string{"admin"}})
			if got := linkCode(t, w); got != "invalid_request" {
				t.Fatalf("service in %s: %s", mode, got)
			}
		})
	}
}

func TestServiceAgentRecordVersionBoundary(t *testing.T) {
	for _, version := range []int{2, 3} {
		t.Run(string(rune('0'+version)), func(t *testing.T) {
			m, _ := linkFixture(t)
			if err := m.store.update(context.Background(), func(st *authState) error {
				st.Version = version
				st.Agents["agent/service"] = agentRecord{Info: agent{ID: "agent/service"}, Service: true}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := m.store.update(context.Background(), func(st *authState) error { return nil }); err == nil {
				t.Fatal("lower version accepted service agent")
			}
		})
	}
	m, _ := linkFixture(t)
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Devices["approved"] = device{Status: "approved", Service: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.store.update(context.Background(), func(st *authState) error { return nil }); err == nil {
		t.Fatal("lower version accepted approved service device")
	}
}

func TestServiceAgentPostgresVersionFourBoundary(t *testing.T) {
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
	schema := "auth_service_test_" + strings.ToLower(hash(randomToken())[:16])
	if _, err = pool.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		t.Fatal("TEST_DATABASE_URL must be URL syntax")
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	c := m.config
	c.FilePath, c.DatabaseURL = "", u.String()
	s, err := openStore(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	m.config, m.store = c, s
	defer func() { _ = m.store.Close() }()
	updatePerson(t, m, func(st *authState) {
		st.Users[linkAdmin] = userRecord{ID: linkAdmin, Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "admin"}, LastSignIn: &now}
		st.Users[linkOther] = userRecord{ID: linkOther, Role: "member", Products: []string{"p"}, Permissions: []string{"read"}, LastSignIn: &now}
		st.Sessions[hash("admin-session")] = session{PersonID: linkAdmin, Expires: now.Add(time.Hour)}
	})
	_, userCode := seedServiceDevice(t, m, "agent", []string{"p"}, []string{"read"})
	if w := call(t, m, nil, "POST", "/auth/device/approve", serviceApproval(userCode, "ops", linkOther), &http.Cookie{Name: sessionCookie, Value: "admin-session"}, ""); w.Code != 200 {
		t.Fatalf("PostgreSQL approval: %d %s", w.Code, w.Body.String())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(ctx, c)
	if err != nil {
		t.Fatal("version 4 did not reopen", err)
	}
	m.store = reopened
	if err := reopened.update(ctx, func(st *authState) error {
		if st.Version != 4 {
			t.Fatalf("version after reopen: %d", st.Version)
		}
		st.Version = 3
		return nil
	}); err == nil {
		t.Fatal("PostgreSQL record version went down")
	}
	// Write the lower version past the guard: the read must refuse it too.
	var payload []byte
	if err := reopened.pool.QueryRow(ctx, `SELECT payload FROM rcp_auth_private WHERE id=1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	st, err := reopened.decode(payload)
	if err != nil {
		t.Fatal(err)
	}
	st.Version = 3
	if payload, err = reopened.encode(st); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.pool.Exec(ctx, `UPDATE rcp_auth_private SET payload=$1 WHERE id=1`, payload); err != nil {
		t.Fatal(err)
	}
	if err := reopened.update(ctx, func(st *authState) error { return nil }); err == nil {
		t.Fatal("PostgreSQL accepted approved service device at version 3")
	}
}

// A link made after the first service agent must not lower the record version:
// the next read would refuse the record and nobody could sign in.
func TestLinkKeepsServiceAgentRecordVersion(t *testing.T) {
	m, admin := linkFixture(t)
	updatePerson(t, m, func(st *authState) {
		st.Version = 4
		st.Agents["agent/service"] = agentRecord{Info: agent{ID: "agent/service", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: linkOther, Verifier: hash("rcpa_service"), Service: true, Purpose: "Check builds"}
	})
	body := `{"account":"` + linkAccount + `","person":"` + linkPersonID + `"}`
	if w := call(t, m, nil, "POST", "/auth/people/link", body, admin, ""); w.Code != 200 {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if st.Version != 4 || !st.Agents["agent/service"].Service || st.Links[linkAccount].Person != linkPersonID {
			t.Fatalf("record after link: v%d %+v", st.Version, st.Links)
		}
		return nil
	}); err != nil {
		t.Fatal("record refused after a link:", err)
	}
}
