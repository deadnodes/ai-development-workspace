package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/time/rate"
	"releasecontrol/internal/sqlitefile"
)

func peopleManager(t *testing.T, mode string, limit time.Duration) (*Manager, time.Time) {
	t.Helper()
	c := Config{Mode: mode, PublicURL: "https://rcp.example", Products: []string{"p", "q"}, EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), FilePath: filepath.Join(t.TempDir(), "auth.db"), SessionTTL: time.Hour, BootstrapToken: strings.Repeat("b", 40)}
	if mode == "oidc" {
		c.OwnerMaxIdle = &limit
		c.BootstrapToken = ""
	}
	s, err := openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	m := &Manager{config: c, store: s, now: func() time.Time { return now }, limits: map[string]*rate.Limiter{}, global: rate.NewLimiter(rate.Inf, 1000)}
	return m, now
}

func seedPeople(t *testing.T, m *Manager, now time.Time) (string, *http.Cookie) {
	t.Helper()
	token := "rcpa_" + randomToken()
	user := userRecord{ID: "human/owner", Role: "admin", Products: []string{"p", "q"}, Permissions: []string{"read", "write", "deploy", "admin"}, LastSignIn: &now, CreatedAt: now}
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Users[user.ID] = user
		st.Agents["agent/one"] = agentRecord{Info: agent{ID: "agent/one", Name: "one", Products: []string{"p", "q"}, Permissions: []string{"read", "write", "deploy", "admin"}, CreatedAt: now}, Owner: user.ID, Verifier: hash(token)}
		st.Sessions[hash("person-session")] = session{PersonID: user.ID, Expires: now.Add(time.Hour)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return token, &http.Cookie{Name: sessionCookie, Value: "person-session"}
}

func updatePerson(t *testing.T, m *Manager, fn func(*authState)) {
	t.Helper()
	if err := m.store.update(context.Background(), func(st *authState) error { fn(st); return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestEffectiveProductsNeverWidensAStoredList(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		assigned bool
		stored   []string
		want     string
	}{
		{"oidc", false, nil, "*"},
		{"oidc", false, []string{"p"}, "p"}, // written by a program without the field
		{"oidc", true, nil, ""},
		{"oidc", true, []string{"p"}, "p"},
		{"builtin", false, nil, ""},
		{"builtin", true, []string{}, ""},
	} {
		m := &Manager{config: Config{Mode: tc.mode, Products: []string{"*"}}}
		got := m.effectiveProducts(userRecord{Products: tc.stored, ProductsAssigned: tc.assigned})
		if got == nil || strings.Join(got, ",") != tc.want {
			t.Fatalf("%+v: got %#v", tc, got)
		}
	}
}

func TestCurrentPersonRefusalsAndNarrowing(t *testing.T) {
	limit := 24 * time.Hour
	for _, tc := range []struct {
		name                  string
		mutate                func(*authState, time.Time)
		human, agent          int
		reason                string
		products, permissions []string
	}{
		{"baseline", nil, 200, 200, "", []string{"p", "q"}, []string{"admin", "deploy", "read", "write"}},
		{"disabled", func(st *authState, n time.Time) { u := st.Users["human/owner"]; u.DisabledAt = &n; st.Users[u.ID] = u }, 401, 401, "owner_disabled", nil, nil},
		{"no_access", func(st *authState, n time.Time) { u := st.Users["human/owner"]; u.NoAccessAt = &n; st.Users[u.ID] = u }, 401, 401, "owner_no_access", nil, nil},
		{"missing", func(st *authState, _ time.Time) { delete(st.Users, "human/owner") }, 401, 401, "owner_no_access", nil, nil},
		{"products_narrowed", func(st *authState, _ time.Time) {
			u := st.Users["human/owner"]
			u.Products = []string{"p"}
			u.ProductsAssigned = true
			st.Users[u.ID] = u
		}, 200, 200, "", []string{"p"}, []string{"admin", "deploy", "read", "write"}},
		{"permission_narrowed", func(st *authState, _ time.Time) {
			u := st.Users["human/owner"]
			u.Permissions = []string{"read"}
			st.Users[u.ID] = u
		}, 200, 200, "", []string{"p", "q"}, []string{"read"}},
		{"admin_removed", func(st *authState, _ time.Time) { u := st.Users["human/owner"]; u.Role = "member"; st.Users[u.ID] = u }, 200, 200, "", []string{"p", "q"}, []string{"deploy", "read", "write"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, now := peopleManager(t, "oidc", limit)
			token, cookie := seedPeople(t, m, now)
			if tc.mutate != nil {
				updatePerson(t, m, func(st *authState) { tc.mutate(st, now) })
			}
			for _, subject := range []struct {
				name   string
				cookie *http.Cookie
				token  string
				want   int
			}{{"human", cookie, "", tc.human}, {"agent", nil, token, tc.agent}} {
				w := call(t, m, nil, "GET", "/api/ui-state", "", subject.cookie, subject.token)
				if w.Code != subject.want {
					t.Fatalf("%s status %d, want %d: %s", subject.name, w.Code, subject.want, w.Body.String())
				}
				if w.Code == 401 {
					if body := parseBody(t, w); subject.name == "agent" && body["reason"] != tc.reason {
						t.Fatalf("reason: %#v", body)
					}
					continue
				}
				p := parseBody(t, w)["principal"].(map[string]any)
				if subject.name == "agent" && p["role"] != "member" {
					t.Fatalf("agent role: %#v", p)
				}
				for key, want := range map[string][]string{"products": tc.products, "permissions": tc.permissions} {
					got := p[key].([]any)
					if len(got) != len(want) {
						t.Fatalf("%s %s: %#v", subject.name, key, got)
					}
					for _, v := range want {
						found := false
						for _, item := range got {
							if item == v {
								found = true
							}
						}
						if !found {
							t.Fatalf("%s missing %s in %s", subject.name, v, key)
						}
					}
				}
			}
		})
	}
}

func TestOwnerDeadlineBoundaryAndRevival(t *testing.T) {
	f := newIssuer(t)
	c := configFor(t, f.server.URL)
	limit := 24 * time.Hour
	c.OwnerMaxIdle = &limit
	m := makeManager(t, f, c)
	now := time.Now().UTC().Truncate(time.Second)
	clock := now.Add(24*time.Hour - time.Second)
	m.now = func() time.Time { return now }
	ownerCookie := loginHuman(t, m, f)
	me := call(t, m, f, "GET", "/auth/me", "", ownerCookie, "")
	ownerID := parseBody(t, me)["principal"].(map[string]any)["id"].(string)
	token := "rcpa_" + randomToken()
	updatePerson(t, m, func(st *authState) {
		st.Agents["agent/revival"] = agentRecord{Info: agent{ID: "agent/revival", Products: []string{"p"}, Permissions: []string{"read"}, CreatedAt: now}, Owner: ownerID, Verifier: hash(token)}
	})
	m.now = func() time.Time { return clock }
	if w := call(t, m, f, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("one step before: %d", w.Code)
	}
	clock = now.Add(24 * time.Hour)
	if w := call(t, m, f, "GET", "/api/ui-state", "", nil, token); w.Code != 401 || parseBody(t, w)["reason"] != "owner_sign_in_required" {
		t.Fatalf("at deadline: %d %s", w.Code, w.Body.String())
	}
	loginHuman(t, m, f)
	if w := call(t, m, f, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("sign-in did not revive same key: %d", w.Code)
	}
	clock = clock.Add(24 * time.Hour)
	if w := call(t, m, f, "GET", "/api/ui-state", "", nil, token); w.Code != 401 {
		t.Fatalf("second deadline: %d", w.Code)
	}
	code := randomToken()
	userCode := "ABCDEF"
	updatePerson(t, m, func(st *authState) {
		st.Devices[hash(code)] = device{Name: "another agent", UserHash: m.mac("user-code", normalizeCode(userCode)), Status: "pending", Products: []string{"p"}, Permissions: []string{"read"}, Expires: clock.Add(time.Hour)}
		st.Sessions[hash("person-session")] = session{PersonID: ownerID, Expires: clock.Add(time.Hour)}
	})
	w := call(t, m, f, "POST", "/auth/device/approve", `{"user_code":"`+userCode+`"}`, &http.Cookie{Name: sessionCookie, Value: "person-session"}, "")
	if w.Code != 200 {
		t.Fatalf("approve: %d %s", w.Code, w.Body.String())
	}
	if w = call(t, m, f, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("approval did not revive all keys: %d %s", w.Code, w.Body.String())
	}
}

func TestOwnerLimitValidationAndZero(t *testing.T) {
	t.Setenv("RCP_AUTH_MODE", "oidc")
	t.Setenv("RCP_AUTH_OWNER_MAX_IDLE", "secret-token-example")
	if _, err := ConfigFromEnvForData(""); err == nil || err.Error() != "RCP_AUTH_OWNER_MAX_IDLE must be a Go duration" || strings.Contains(err.Error(), "secret-token-example") {
		t.Fatalf("owner limit parse error leaked value: %v", err)
	}
	for _, value := range []time.Duration{-time.Hour, time.Hour, 23 * time.Hour, 8761 * time.Hour} {
		c := Config{Mode: "oidc", OwnerMaxIdle: &value}
		if c.validate() == nil {
			t.Fatalf("accepted %s", value)
		}
	}
	for _, mode := range []string{"builtin", "local"} {
		v := time.Duration(0)
		if (Config{Mode: mode, OwnerMaxIdle: &v}).validate() == nil {
			t.Fatalf("%s accepted owner limit", mode)
		}
	}
	t.Setenv("RCP_AUTH_MODE", "local")
	t.Setenv("RCP_PUBLIC_URL", "")
	t.Setenv("RCP_OIDC_ISSUER_URL", "")
	t.Setenv("RCP_OIDC_CLIENT_ID", "")
	t.Setenv("RCP_AUTH_OWNER_MAX_IDLE", "")
	if c, err := ConfigFromEnvForData(""); err != nil || c.OwnerMaxIdle != nil {
		t.Fatalf("empty owner limit should be unset: config=%#v error=%v", c.OwnerMaxIdle, err)
	}
	m, now := peopleManager(t, "oidc", 0)
	token, _ := seedPeople(t, m, now)
	m.now = func() time.Time { return now.Add(100 * 365 * 24 * time.Hour) }
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("zero limit refused key: %d", w.Code)
	}
	if w := call(t, m, nil, "GET", "/auth/agents", "", nil, token); w.Code != 403 {
		t.Fatalf("agent listed humans: %d", w.Code)
	}
}

func TestAgentWarningWindow(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	token, cookie := seedPeople(t, m, now)
	request := httptest.NewRequest("GET", "https://rcp.example/api/ui-state", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	deadline := now.Add(24 * time.Hour)
	window := 6 * time.Hour
	for _, tc := range []struct {
		name    string
		at      time.Time
		warning bool
		valid   bool
	}{
		{"before_window", deadline.Add(-window - time.Second), false, true},
		{"at_window", deadline.Add(-window), true, true},
		{"before_deadline", deadline.Add(-time.Second), true, true},
		{"at_deadline", deadline, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.now = func() time.Time { return tc.at }
			p, _, reason, err := m.authenticate(request)
			if err != nil {
				t.Fatal(err)
			}
			if (p.ID != "") != tc.valid {
				t.Fatalf("principal=%#v reason=%q", p, reason)
			}
			if tc.valid && (p.AgentAccessWarning != nil) != tc.warning {
				t.Fatalf("warning=%#v", p.AgentAccessWarning)
			}
			if tc.warning && (p.AgentAccessWarning.Owner != "human/owner" || !p.AgentAccessWarning.StopsAt.Equal(deadline) || p.AgentAccessWarning.SignInURL != "https://rcp.example/auth/login") {
				t.Fatalf("wrong warning: %#v", p.AgentAccessWarning)
			}
			if tc.warning {
				want := "This agent and all other agents of the same person stop at " + deadline.Format(time.RFC3339) + ". Ask the person who connected this agent to open https://rcp.example/auth/login and sign in before that."
				if p.AgentAccessWarning.Message != want {
					t.Fatalf("warning message %q, want %q", p.AgentAccessWarning.Message, want)
				}
			}
		})
	}
	m.now = func() time.Time { return now }
	humanRequest := httptest.NewRequest("GET", "https://rcp.example/auth/me", nil)
	humanRequest.AddCookie(cookie)
	p, _, _, err := m.authenticate(humanRequest)
	if err != nil || p.ID == "" || p.AgentAccessWarning != nil {
		t.Fatalf("human warning: %#v %v", p, err)
	}
	m.config.OwnerMaxIdle = new(time.Duration)
	m.now = func() time.Time { return now.Add(100 * 24 * time.Hour) }
	p, _, _, err = m.authenticate(request)
	if err != nil || p.ID == "" || p.AgentAccessWarning != nil {
		t.Fatalf("zero-limit warning: %#v %v", p, err)
	}
}

func TestDeviceApprovalPageExplainsCurrentRightsAndOwnerLimit(t *testing.T) {
	for _, tc := range []struct {
		name, mode, limitText string
		limit                 time.Duration
	}{
		{"oidc_days", "oidc", ", or when you do not sign in for 2 days", 48 * time.Hour},
		{"oidc_hours", "oidc", ", or when you do not sign in for 36 hours", 36 * time.Hour},
		{"oidc_zero", "oidc", "", 0},
		{"builtin", "builtin", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, now := peopleManager(t, tc.mode, tc.limit)
			code := "ABCDE-FGHIJ"
			if err := m.store.update(context.Background(), func(st *authState) error {
				st.Devices["pending"] = device{Name: "test agent", UserHash: m.mac("user-code", normalizeCode(code)), Status: "pending", Products: []string{"p"}, Permissions: []string{"read"}, Expires: now.Add(time.Hour)}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			p := Principal{ID: "human/owner", Kind: "human", Products: []string{"p"}, Permissions: []string{"read"}}
			r := httptest.NewRequest(http.MethodGet, "https://rcp.example/auth/device?user_code="+code, nil)
			w := httptest.NewRecorder()
			m.devicePage(w, r, p, "session")
			if w.Code != http.StatusOK {
				t.Fatalf("device page: %d %s", w.Code, w.Body.String())
			}
			want := "The agent gets its own key and at most your current rights. It stops when you are disabled or lose access" + tc.limitText + ". Signing out does not stop it. Revoke it in your account when it is no longer needed."
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("approval page missing %q: %s", want, w.Body.String())
			}
			if tc.limitText == "" && strings.Contains(w.Body.String(), "when you do not sign in") {
				t.Fatalf("unexpected owner limit on approval page: %s", w.Body.String())
			}
		})
	}
}

func TestOwnerLimitOffOnResetsIdleSinceOnce(t *testing.T) {
	m, now := peopleManager(t, "oidc", 0)
	c := m.config
	token, _ := seedPeople(t, m, now)
	old := now.Add(-100 * 24 * time.Hour)
	updatePerson(t, m, func(st *authState) {
		u := st.Users["human/owner"]
		u.LastSignIn = &old
		u.IdleSince = &old
		st.Users[u.ID] = u
	})
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	limit := 24 * time.Hour
	c.OwnerMaxIdle = &limit
	before := time.Now()
	s, err := openStore(context.Background(), c)
	after := time.Now()
	if err != nil {
		t.Fatal(err)
	}
	var first time.Time
	if err = s.update(context.Background(), func(st *authState) error {
		u := st.Users["human/owner"]
		if !st.OwnerLimit || u.IdleSince == nil {
			t.Fatal("limit not activated")
		}
		first = *u.IdleSince
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if first.Before(before.Add(-time.Second)) || first.After(after.Add(time.Second)) {
		t.Fatalf("idle start not reset: %s", first)
	}
	active := &Manager{config: c, store: s, now: time.Now}
	if w := call(t, active, nil, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("old key stopped at limit activation: %d", w.Code)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.update(context.Background(), func(st *authState) error {
		if !st.Users["human/owner"].IdleSince.Equal(first) {
			t.Fatal("second start moved idle start")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	zero := time.Duration(0)
	c.OwnerMaxIdle = &zero
	s, err = openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.update(context.Background(), func(st *authState) error {
		if st.OwnerLimit {
			t.Fatal("off transition not stored")
		}
		u := st.Users["human/owner"]
		u.IdleSince = &old
		st.Users[u.ID] = u
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	c.OwnerMaxIdle = &limit
	s, err = openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.update(context.Background(), func(st *authState) error {
		if !st.OwnerLimit || !st.Users["human/owner"].IdleSince.After(old) {
			t.Fatal("off-to-on did not reset idle start")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUnauthorizedGeneralBytesAndMatchedReasons(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	token, _ := seedPeople(t, m, now)
	request := func(header, cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://rcp.example/api/ui-state", nil)
		if header != "" {
			r.Header.Set("Authorization", header)
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
		return w
	}
	general := request("", "")
	if general.Code != 401 {
		t.Fatal(general.Code)
	}
	if general.Header().Get("WWW-Authenticate") != "" {
		t.Fatal("unexpected WWW-Authenticate challenge")
	}
	for _, v := range []struct{ header, cookie string }{{"Bearer rcpa_unknown", ""}, {"Bearer broken", ""}, {"Bearer " + strings.Repeat("x", 129), ""}, {"Basic " + token, ""}, {"", "dead-session"}, {"Bearer " + strings.Repeat("rcpa_", 30), ""}} {
		w := request(v.header, v.cookie)
		if !bytes.Equal(w.Body.Bytes(), general.Body.Bytes()) {
			t.Fatalf("general 401 changed for %q: %s", v.header, w.Body.String())
		}
	}
	command := "release-control login --url https://rcp.example"
	if body := parseBody(t, general); body["login_command"] != command || body["reason"] != nil || body["message"] != "This request has no valid agent key or session. To get an agent key run: "+command {
		t.Fatalf("general body: %#v", body)
	}
	for _, tc := range []struct {
		name, reason, message string
		mutate                func(*authState)
	}{
		{"revoked", "agent_revoked", "This agent key was revoked. To get a new one run: " + command, func(st *authState) { a := st.Agents["agent/one"]; a.Info.RevokedAt = &now; st.Agents[a.Info.ID] = a }},
		{"disabled", "owner_disabled", "The person this agent belongs to is disabled. An administrator can enable the person, or another person can connect this agent with: " + command, func(st *authState) { u := st.Users["human/owner"]; u.DisabledAt = &now; st.Users[u.ID] = u }},
		{"no_access", "owner_no_access", "The person this agent belongs to has no access to this service now. The key works again after the person signs in with an allowed role, or another person can connect this agent with: " + command, func(st *authState) { u := st.Users["human/owner"]; u.NoAccessAt = &now; st.Users[u.ID] = u }},
		{"sign_in", "owner_sign_in_required", "The person this agent belongs to has not signed in for too long. Ask them to open https://rcp.example/auth/login and sign in: the same key then works again.", func(st *authState) {
			u := st.Users["human/owner"]
			v := now.Add(-24 * time.Hour)
			u.LastSignIn = &v
			st.Users[u.ID] = u
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mm, n := peopleManager(t, "oidc", 24*time.Hour)
			known, _ := seedPeople(t, mm, n)
			updatePerson(t, mm, tc.mutate)
			w := call(t, mm, nil, "GET", "/api/ui-state", "", nil, known)
			body := parseBody(t, w)
			if w.Code != 401 || body["reason"] != tc.reason || body["message"] != tc.message {
				t.Fatalf("matched reason: %d %#v", w.Code, body)
			}
			if tc.reason == "owner_sign_in_required" && body["sign_in_url"] != "https://rcp.example/auth/login" {
				t.Fatalf("missing sign-in URL: %#v", body)
			}
			wrong := call(t, mm, nil, "GET", "/api/ui-state", "", nil, "rcpa_wrong")
			if parseBody(t, wrong)["reason"] != nil {
				t.Fatalf("wrong verifier disclosed reason: %s", wrong.Body.String())
			}
		})
	}
}

func TestBuiltinEnableClearsOnlyDisabled(t *testing.T) {
	m, now := peopleManager(t, "builtin", 0)
	token, _ := seedPeople(t, m, now)
	updatePerson(t, m, func(st *authState) {
		st.Sessions[hash("builtin-admin")] = session{PersonID: "human/admin", Expires: now.Add(time.Hour)}
	})
	admin := &http.Cookie{Name: sessionCookie, Value: "builtin-admin"}
	w := call(t, m, nil, "POST", "/auth/users/disable", `{"id":"human/owner"}`, admin, "")
	if w.Code != 200 {
		t.Fatalf("builtin disable: %d %s", w.Code, w.Body.String())
	}
	if w = call(t, m, nil, "GET", "/api/ui-state", "", nil, token); parseBody(t, w)["reason"] != "owner_disabled" {
		t.Fatalf("builtin agent did not stop: %s", w.Body.String())
	}
	w = call(t, m, nil, "POST", "/auth/users/enable", `{"id":"human/owner"}`, admin, "")
	if w.Code != 200 {
		t.Fatalf("builtin enable: %d %s", w.Code, w.Body.String())
	}
	if w = call(t, m, nil, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("builtin agent did not resume: %d", w.Code)
	}
}

func TestPeopleEndpointsAndAgentStatuses(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	m.config.BootstrapToken = strings.Repeat("b", 40)
	token, ownerCookie := seedPeople(t, m, now)
	updatePerson(t, m, func(st *authState) {
		st.Users["human/admin2"] = userRecord{ID: "human/admin2", Role: "admin", Permissions: []string{"read", "admin"}, LastSignIn: &now}
		st.Sessions[hash("admin-session")] = session{PersonID: "human/admin2", Expires: now.Add(time.Hour)}
		st.Users["human/member"] = userRecord{ID: "human/member", Role: "member", Permissions: []string{"read"}}
		st.Sessions[hash("member-session")] = session{PersonID: "human/member", Expires: now.Add(time.Hour)}
	})
	adminCookie := &http.Cookie{Name: sessionCookie, Value: "admin-session"}
	memberCookie := &http.Cookie{Name: sessionCookie, Value: "member-session"}
	for _, tc := range []struct {
		path, method, body string
		cookie             *http.Cookie
		token              string
		want               int
	}{
		{"/auth/users", "GET", "", memberCookie, "", 403},
		{"/auth/users/disable", "POST", `{"id":"human/owner"}`, memberCookie, "", 403},
		{"/auth/users/enable", "POST", `{"id":"human/owner"}`, memberCookie, "", 403},
		{"/auth/users", "GET", "", nil, token, 403},
		{"/auth/users/disable", "POST", `{"id":"human/owner"}`, nil, token, 403},
		{"/auth/users/enable", "POST", `{"id":"human/owner"}`, nil, token, 403},
		{"/auth/users", "GET", "", nil, m.config.BootstrapToken, 403},
		{"/auth/users/disable", "POST", `{"id":"human/owner"}`, nil, m.config.BootstrapToken, 403},
		{"/auth/users/enable", "POST", `{"id":"human/owner"}`, nil, m.config.BootstrapToken, 403},
		{"/auth/users", "POST", `{"name":"test"}`, adminCookie, "", 404},
		{"/auth/keys", "POST", `{"name":"test"}`, adminCookie, "", 404},
		{"/auth/users/disable", "POST", `{"id":"human/admin2"}`, adminCookie, "", 400},
	} {
		w := call(t, m, nil, tc.method, tc.path, tc.body, tc.cookie, tc.token)
		if w.Code != tc.want {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
		if tc.want == 400 && parseBody(t, w)["error"] != "cannot_change_self" {
			t.Fatalf("self-disable: %s", w.Body.String())
		}
	}
	w := call(t, m, nil, "GET", "/auth/users", "", adminCookie, "")
	if w.Code != 200 {
		t.Fatalf("people list: %d %s", w.Code, w.Body.String())
	}
	users := parseBody(t, w)["users"].([]any)
	for i := 1; i < len(users); i++ {
		if users[i-1].(map[string]any)["id"].(string) > users[i].(map[string]any)["id"].(string) {
			t.Fatal("unstable people order")
		}
	}
	w = call(t, m, nil, "POST", "/auth/users/disable", `{"id":"human/owner"}`, adminCookie, "")
	if w.Code != 200 {
		t.Fatalf("disable owner: %d %s", w.Code, w.Body.String())
	}
	if w = call(t, m, nil, "GET", "/auth/me", "", ownerCookie, ""); w.Code != 401 {
		t.Fatalf("disabled session: %d", w.Code)
	}
	if w = call(t, m, nil, "GET", "/api/ui-state", "", nil, token); parseBody(t, w)["reason"] != "owner_disabled" {
		t.Fatalf("disabled agent: %s", w.Body.String())
	}
	w = call(t, m, nil, "GET", "/auth/agents", "", adminCookie, "")
	agents := parseBody(t, w)["agents"].([]any)
	if agents[0].(map[string]any)["status"] != "owner_disabled" {
		t.Fatalf("agent status: %#v", agents)
	}
	w = call(t, m, nil, "POST", "/auth/users/enable", `{"id":"human/owner"}`, adminCookie, "")
	if w.Code != 200 {
		t.Fatalf("enable owner: %d", w.Code)
	}
	if w = call(t, m, nil, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("enabled owner agent: %d", w.Code)
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users["human/owner"]
		u.NoAccessAt = &now
		u.DisabledAt = &now
		st.Users[u.ID] = u
	})
	w = call(t, m, nil, "POST", "/auth/users/enable", `{"id":"human/owner"}`, adminCookie, "")
	if w.Code != 200 {
		t.Fatalf("enable no-access person: %d", w.Code)
	}
	if w = call(t, m, nil, "GET", "/api/ui-state", "", nil, token); parseBody(t, w)["reason"] != "owner_no_access" {
		t.Fatalf("enable cleared no-access: %s", w.Body.String())
	}
}

func TestPeopleMutationRechecksCurrentAdministrator(t *testing.T) {
	for _, tc := range []struct {
		name, path, target string
		loseRights         func(*userRecord, time.Time)
	}{
		{"disabled_admin_enable_other", "/auth/users/enable", "human/owner", func(u *userRecord, now time.Time) { u.DisabledAt = &now }},
		{"disabled_admin_enable_self", "/auth/users/enable", "human/admin2", func(u *userRecord, now time.Time) { u.DisabledAt = &now }},
		{"disabled_admin_disable_other", "/auth/users/disable", "human/owner", func(u *userRecord, now time.Time) { u.DisabledAt = &now }},
		{"lost_role_enable_other", "/auth/users/enable", "human/owner", func(u *userRecord, _ time.Time) { u.Role = "member" }},
		{"lost_role_disable_other", "/auth/users/disable", "human/owner", func(u *userRecord, _ time.Time) { u.Role = "member" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, now := peopleManager(t, "oidc", 24*time.Hour)
			seedPeople(t, m, now)
			adminCookie := &http.Cookie{Name: sessionCookie, Value: "admin-session"}
			updatePerson(t, m, func(st *authState) {
				st.Users["human/admin2"] = userRecord{ID: "human/admin2", Role: "admin", Permissions: []string{"read", "admin"}, LastSignIn: &now}
				st.Sessions[hash(adminCookie.Value)] = session{PersonID: "human/admin2", Expires: now.Add(time.Hour)}
			})
			r := httptest.NewRequest("POST", "https://rcp.example"+tc.path, strings.NewReader(`{"id":"`+tc.target+`"}`))
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(adminCookie)
			principal, _, _, err := m.authenticate(r)
			if err != nil || !m.peopleAdmin(principal) {
				t.Fatalf("initial administrator: %#v %v", principal, err)
			}
			var before userRecord
			updatePerson(t, m, func(st *authState) {
				u := st.Users["human/admin2"]
				tc.loseRights(&u, now)
				st.Users[u.ID] = u
				if tc.target == "human/owner" && tc.path == "/auth/users/enable" {
					target := st.Users[tc.target]
					target.DisabledAt = &now
					st.Users[tc.target] = target
				}
				before = st.Users[tc.target]
			})
			w := httptest.NewRecorder()
			m.peopleManage(w, r, principal)
			if w.Code != 403 || parseBody(t, w)["error"] != "admin_required" {
				t.Fatalf("stale administrator accepted: %d %s", w.Code, w.Body.String())
			}
			updatePerson(t, m, func(st *authState) {
				if after := st.Users[tc.target]; !reflect.DeepEqual(after, before) {
					t.Fatalf("target changed: before=%#v after=%#v", before, after)
				}
			})
		})
	}
}

func TestDeviceApprovalChecksCurrentPersonAndRedemption(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	_, cookie := seedPeople(t, m, now)
	code := randomToken()
	userCode := "ABCDEF"
	seed := func(status string) {
		updatePerson(t, m, func(st *authState) {
			st.Devices[hash(code)] = device{Name: "device", UserHash: m.mac("user-code", normalizeCode(userCode)), Status: status, Owner: "human/owner", Products: []string{"p"}, Permissions: []string{"read"}, Expires: now.Add(time.Hour)}
		})
	}
	seed("pending")
	r := httptest.NewRequest("POST", "https://rcp.example/auth/device/approve", strings.NewReader(`{"user_code":"`+userCode+`"}`))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(cookie)
	p, _, _, err := m.authenticate(r)
	if err != nil || p.ID == "" {
		t.Fatalf("initial auth: %v %#v", err, p)
	}
	updatePerson(t, m, func(st *authState) { u := st.Users["human/owner"]; u.DisabledAt = &now; st.Users[u.ID] = u })
	w := httptest.NewRecorder()
	m.deviceApprove(w, r, p)
	if w.Code != 403 {
		t.Fatalf("disabled between auth and approve: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) { u := st.Users["human/owner"]; u.DisabledAt = nil; st.Users[u.ID] = u })
	seed("approved")
	updatePerson(t, m, func(st *authState) { u := st.Users["human/owner"]; u.DisabledAt = &now; st.Users[u.ID] = u })
	grant := `{"grant_type":"` + deviceGrant + `","device_code":"` + code + `"}`
	w = call(t, m, nil, "POST", "/auth/device/token", grant, nil, "")
	if parseBody(t, w)["error"] != "access_denied" {
		t.Fatalf("disabled approved code redeemed: %s", w.Body.String())
	}
	updatePerson(t, m, func(st *authState) { u := st.Users["human/owner"]; u.DisabledAt = nil; st.Users[u.ID] = u })
	w = call(t, m, nil, "POST", "/auth/device/token", grant, nil, "")
	if w.Code != 200 {
		t.Fatalf("redeem: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) { u := st.Users["human/owner"]; u.NoAccessAt = &now; st.Users[u.ID] = u })
	w = call(t, m, nil, "POST", "/auth/device/token", grant, nil, "")
	if parseBody(t, w)["error"] != "access_denied" {
		t.Fatalf("retried disabled code redeemed: %s", w.Body.String())
	}
}

func TestStartupRestoresApprovedDeviceOwnerBeforeRedemption(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	code := randomToken()
	owner := "human/device-only"
	updatePerson(t, m, func(st *authState) {
		st.Devices[hash(code)] = device{Status: "approved", Owner: owner, Products: []string{"p"}, Permissions: []string{"read"}, Expires: now.Add(time.Hour)}
	})
	if err := m.store.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(context.Background(), m.config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m.store = s
	if s.startupOwners != 1 || s.startupAgents != 0 {
		t.Fatalf("unconfirmed counts: owners=%d agents=%d", s.startupOwners, s.startupAgents)
	}
	updatePerson(t, m, func(st *authState) {
		u, ok := st.Users[owner]
		if !ok || u.LastSignIn != nil || u.ID != owner {
			t.Fatalf("unconfirmed device owner: %#v", u)
		}
	})
	grant := `{"grant_type":"` + deviceGrant + `","device_code":"` + code + `"}`
	w := call(t, m, nil, "POST", "/auth/device/token", grant, nil, "")
	if w.Code != 200 || parseBody(t, w)["access_token"] == nil {
		t.Fatalf("approved grant did not survive startup: %d %s", w.Code, w.Body.String())
	}
}

// These test-only types mirror the original record layout independently of the
// current structs. A v1 fixture must not gain new fields as the code evolves.
type testV1Principal struct {
	ID          string   `json:"id"`
	Owner       string   `json:"owner"`
	Kind        string   `json:"kind"`
	Role        string   `json:"role"`
	Products    []string `json:"products"`
	Permissions []string `json:"permissions"`
}
type testV1LoginFlow struct {
	Nonce, Verifier, ReturnTo string
	Expires                   time.Time
}
type testV1Session struct {
	Principal testV1Principal
	KeyID     string
	Expires   time.Time
}
type testV1Agent struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Owner       string     `json:"-"`
	Verifier    string     `json:"-"`
	Products    []string   `json:"products"`
	Permissions []string   `json:"permissions"`
	SignIn      bool       `json:"sign_in,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
}
type testV1AgentRecord struct {
	Info            testV1Agent
	Owner, Verifier string
}
type testV1User struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Role        string     `json:"role"`
	Products    []string   `json:"products"`
	Permissions []string   `json:"permissions"`
	CreatedAt   time.Time  `json:"created_at"`
	DisabledAt  *time.Time `json:"disabled_at,omitempty"`
}
type testV1Device struct {
	Name, UserHash, Status, AgentID, Owner string
	Products, Permissions                  []string
	Expires, LastPoll                      time.Time
	Interval, Attempts                     int
}
type testV1State struct {
	Version  int
	Flows    map[string]testV1LoginFlow
	Sessions map[string]testV1Session
	Agents   map[string]testV1AgentRecord
	Devices  map[string]testV1Device
	Users    map[string]testV1User
}

func v1Fixture(mode string, now time.Time) (testV1State, string) {
	token := "rcpa_fixture-key"
	owner := "human/orphan"
	if mode == "builtin" {
		owner = "human/12345678"
	}
	st := testV1State{Version: 1, Flows: map[string]testV1LoginFlow{}, Sessions: map[string]testV1Session{}, Agents: map[string]testV1AgentRecord{}, Devices: map[string]testV1Device{}, Users: map[string]testV1User{}}
	st.Agents["agent/old"] = testV1AgentRecord{Info: testV1Agent{ID: "agent/old", Name: "old agent", Products: []string{"p"}, Permissions: []string{"read"}, SignIn: mode == "builtin", CreatedAt: now}, Owner: owner, Verifier: hash(token)}
	st.Devices["device-old"] = testV1Device{Name: "old device", Status: "denied", Expires: now.Add(time.Hour)}
	st.Sessions[hash("old-session")] = testV1Session{Principal: testV1Principal{ID: owner, Owner: owner, Kind: "human", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}}, KeyID: func() string {
		if mode == "builtin" {
			return "agent/old"
		}
		return ""
	}(), Expires: now.Add(time.Hour)}
	if mode == "builtin" {
		st.Users[owner] = testV1User{ID: owner, Name: "member", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}, CreatedAt: now}
		st.Agents["agent/admin-old"] = testV1AgentRecord{Info: testV1Agent{ID: "agent/admin-old", Name: "admin agent", Products: []string{"*"}, Permissions: []string{"read"}, CreatedAt: now}, Owner: "human/admin", Verifier: hash("rcpa_admin-key")}
		st.Sessions[hash("admin-session-old")] = testV1Session{Principal: testV1Principal{ID: "human/admin", Owner: "human/admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "write", "deploy", "admin"}}, Expires: now.Add(time.Hour)}
	}
	return st, token
}

func sealTestV1(t *testing.T, s *privateStore, plain []byte) []byte {
	t.Helper()
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	return s.aead.Seal(nonce, nonce, plain, []byte("rcp-auth-private-v1"))
}
func v1Read(t *testing.T, s *privateStore, payload []byte) (testV1State, error) {
	t.Helper()
	n := s.aead.NonceSize()
	if len(payload) < n {
		return testV1State{}, errors.New("invalid auth state schema")
	}
	plain, err := s.aead.Open(nil, payload[:n], payload[n:], []byte("rcp-auth-private-v1"))
	if err != nil {
		return testV1State{}, err
	}
	d := json.NewDecoder(bytes.NewReader(plain))
	d.DisallowUnknownFields()
	var old testV1State
	if err = d.Decode(&old); err != nil {
		return old, err
	}
	if err = d.Decode(&struct{}{}); err != io.EOF {
		return old, errors.New("trailing auth data")
	}
	if old.Version != 1 || old.Flows == nil || old.Sessions == nil || old.Agents == nil || old.Devices == nil {
		return old, errors.New("invalid auth state schema")
	}
	return old, nil
}
func sqliteAuthBytes(t *testing.T, path string) []byte {
	t.Helper()
	db, err := sqlitefile.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var b []byte
	if err = db.QueryRow("SELECT payload FROM rcp_auth_private WHERE id=1").Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}
func insertV1SQLite(t *testing.T, originalStore *privateStore, c Config, plain []byte) []byte {
	t.Helper()
	db, err := sqlitefile.Open(context.Background(), c.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	payload := sealTestV1(t, originalStore, plain)
	if _, err = db.Exec("UPDATE rcp_auth_private SET payload=$1 WHERE id=1", payload); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestVersionOneUpgradeSQLiteAndReturn(t *testing.T) {
	for _, mode := range []string{"oidc", "builtin"} {
		t.Run(mode, func(t *testing.T) {
			m, now := peopleManager(t, mode, 24*time.Hour)
			c := m.config
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			fixture, token := v1Fixture(mode, now)
			plain, err := json.Marshal(fixture)
			if err != nil {
				t.Fatal(err)
			}
			original := insertV1SQLite(t, m.store, c, plain)
			fileCopy, err := os.ReadFile(c.FilePath)
			if err != nil {
				t.Fatal(err)
			}
			upgraded, err := openStore(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			upgradedManager := &Manager{config: c, store: upgraded, now: time.Now, limits: map[string]*rate.Limiter{}, global: rate.NewLimiter(rate.Inf, 1000)}
			if w := call(t, upgradedManager, nil, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
				t.Fatalf("v1 agent stopped: %d %s", w.Code, w.Body.String())
			}
			wantSession := 401
			if mode == "builtin" {
				wantSession = 200
			}
			if w := call(t, upgradedManager, nil, "GET", "/auth/me", "", &http.Cookie{Name: sessionCookie, Value: "old-session"}, ""); w.Code != wantSession {
				t.Fatalf("v1 session: %d want %d", w.Code, wantSession)
			}
			if mode == "builtin" {
				if w := call(t, upgradedManager, nil, "GET", "/auth/me", "", &http.Cookie{Name: sessionCookie, Value: "admin-session-old"}, ""); w.Code != 200 {
					t.Fatalf("virtual admin session: %d", w.Code)
				}
			}
			var idle *time.Time
			if err := upgraded.update(context.Background(), func(st *authState) error {
				if st.Version != 2 || len(st.Devices) != 1 || len(st.Agents) != len(fixture.Agents) {
					t.Fatalf("migration lost records: %#v", st)
				}
				if mode == "oidc" {
					u, ok := st.Users["human/orphan"]
					if !ok || u.LastSignIn != nil || u.Role != "member" || len(u.Products) != 0 || u.ProductsAssigned || u.IdleSince == nil {
						t.Fatalf("unconfirmed owner: %#v", u)
					}
					idle = u.IdleSince
				} else if u := st.Users["human/12345678"]; !u.ProductsAssigned {
					t.Fatalf("v1 builtin user lost explicit assignment: %#v", u)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			newBytes := sqliteAuthBytes(t, c.FilePath)
			if _, err := v1Read(t, upgraded, newBytes); err == nil {
				t.Fatal("v1 decoder accepted v2")
			}
			if err := upgraded.Close(); err != nil {
				t.Fatal(err)
			}
			again, err := openStore(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "oidc" {
				if err := again.update(context.Background(), func(st *authState) error {
					if st.Users["human/orphan"].ProductsAssigned || !st.Users["human/orphan"].IdleSince.Equal(*idle) {
						t.Fatal("second start moved IdleSince")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			} else if err := again.update(context.Background(), func(st *authState) error {
				if !st.Users["human/12345678"].ProductsAssigned {
					t.Fatal("explicit product assignment did not survive reload")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := again.Close(); err != nil {
				t.Fatal(err)
			}
			// Restore the stopped SQLite file as the documented return procedure does.
			for _, suffix := range []string{"", "-wal", "-shm"} {
				if err := os.Remove(c.FilePath + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(c.FilePath, fileCopy, 0600); err != nil {
				t.Fatal(err)
			}
			check, err := sqlitefile.Open(context.Background(), c.FilePath)
			if err != nil {
				t.Fatal(err)
			}
			var restored []byte
			if err = check.QueryRow("SELECT payload FROM rcp_auth_private WHERE id=1").Scan(&restored); err != nil {
				t.Fatal(err)
			}
			check.Close()
			if !bytes.Equal(restored, original) {
				t.Fatal("SQLite restore changed old payload")
			}
			if _, err := v1Read(t, m.store, restored); err != nil {
				t.Fatalf("old decoder refused restored copy: %v", err)
			}
		})
	}
}

func TestVersionOneUpgradeKeepsExpiredDeviceAtCommit(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	c := m.config
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	fixture, _ := v1Fixture("oidc", now)
	oldExpiry := now.Add(-2 * time.Hour)
	d := fixture.Devices["device-old"]
	d.Expires = oldExpiry
	fixture.Devices["device-old"] = d
	plain, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	insertV1SQLite(t, m.store, c, plain)
	s, err := openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.decode(sqliteAuthBytes(t, c.FilePath))
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != 2 || !st.Devices["device-old"].Expires.Equal(oldExpiry) {
		t.Fatal("version 1 device changed during upgrade")
	}
}

func TestVersionOneOIDCUpgradeWithoutUsers(t *testing.T) {
	for _, users := range []string{"missing", "null"} {
		t.Run(users, func(t *testing.T) {
			m, now := peopleManager(t, "oidc", 24*time.Hour)
			c := m.config
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			fixture, token := v1Fixture("oidc", now)
			plain, err := json.Marshal(fixture)
			if err != nil {
				t.Fatal(err)
			}
			if users == "missing" {
				plain = bytes.Replace(plain, []byte(`,"Users":{}`), nil, 1)
			} else {
				plain = bytes.Replace(plain, []byte(`"Users":{}`), []byte(`"Users":null`), 1)
			}
			if bytes.Contains(plain, []byte(`"Users":{}`)) {
				t.Fatal("fixture still has Users map")
			}
			insertV1SQLite(t, m.store, c, plain)
			s, err := openStore(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			upgraded := &Manager{config: c, store: s, now: func() time.Time { return now }, limits: map[string]*rate.Limiter{}, global: rate.NewLimiter(rate.Inf, 1000)}
			if w := call(t, upgraded, nil, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
				t.Fatalf("legacy agent unavailable: %d %s", w.Code, w.Body.String())
			}
			st, err := s.decode(sqliteAuthBytes(t, c.FilePath))
			if err != nil || st.Version != 2 || st.Users["human/orphan"].ID != "human/orphan" {
				t.Fatalf("owner not upgraded: %#v %v", st.Users, err)
			}
		})
	}
}

func TestVersionTwoReadAllowsFutureFieldsButRequiresMaps(t *testing.T) {
	m, _ := peopleManager(t, "builtin", 0)
	base, err := json.Marshal(emptyState())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		plain      []byte
		wantStatus int
	}{
		{"future_fields", append(append([]byte{}, base[:len(base)-1]...), []byte(`,"Future":{"nested":true}}`)...), 401},
		{"version_three", bytes.Replace(base, []byte(`"Version":2`), []byte(`"Version":3`), 1), 401},
		{"missing_users", bytes.Replace(base, []byte(`,"Users":{}`), nil, 1), 503},
		{"null_agents", bytes.Replace(base, []byte(`"Agents":{}`), []byte(`"Agents":null`), 1), 503},
		{"version_four", bytes.Replace(base, []byte(`"Version":2`), []byte(`"Version":4`), 1), 401},
		{"wrong_version", bytes.Replace(base, []byte(`"Version":2`), []byte(`"Version":5`), 1), 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := sealTestV1(t, m.store, tc.plain)
			if _, err := m.store.db.Exec(`UPDATE rcp_auth_private SET payload=$1 WHERE id=1`, payload); err != nil {
				t.Fatal(err)
			}
			w := call(t, m, nil, "GET", "/api/ui-state", "", &http.Cookie{Name: sessionCookie, Value: "dead"}, "")
			if w.Code != tc.wantStatus {
				t.Fatalf("read status %d for %s: %s", w.Code, tc.name, w.Body.String())
			}
		})
	}
}

func TestVersionOneStrictFailureLeavesSQLiteBytes(t *testing.T) {
	m, now := peopleManager(t, "oidc", 24*time.Hour)
	c := m.config
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	fixture, _ := v1Fixture("oidc", now)
	valid, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		plain []byte
	}{
		{"unknown_field", append(append([]byte{}, valid[:len(valid)-1]...), []byte(`,"Unknown":true}`)...)},
		{"nested_unknown_field", bytes.Replace(valid, []byte(`"name":"old agent"`), []byte(`"name":"old agent","Unknown":true`), 1)},
		{"broken_payload", []byte(`{"Version":1,"Flows":{}`)},
		{"missing_map", []byte(`{"Version":1,"Flows":{},"Sessions":{},"Agents":{},"Users":{}}`)},
		{"trailing_data", append(append([]byte{}, valid...), []byte(` {}`)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "nested_unknown_field" && bytes.Equal(tc.plain, valid) {
				t.Fatal("fixture mutation did not match nested field")
			}
			original := insertV1SQLite(t, m.store, c, tc.plain)
			_, err := openStore(context.Background(), c)
			if err == nil {
				t.Fatal("invalid v1 payload upgraded")
			}
			if strings.Contains(err.Error(), "human/orphan") || strings.Contains(err.Error(), "old agent") {
				t.Fatalf("record content in error: %v", err)
			}
			if got := sqliteAuthBytes(t, c.FilePath); !bytes.Equal(got, original) {
				t.Fatal("failed upgrade changed bytes")
			}
		})
	}
	insertV1SQLite(t, m.store, c, valid)
	before := sqliteAuthBytes(t, c.FilePath)
	badKey := c
	badKey.EncryptionKey = []byte("abcdef0123456789abcdef0123456789")
	if _, err := openStore(context.Background(), badKey); err == nil {
		t.Fatal("wrong key started")
	}
	if got := sqliteAuthBytes(t, c.FilePath); !bytes.Equal(got, before) {
		t.Fatal("wrong key changed bytes")
	}
}

const pgAuthCopyBeforeV2 = "CREATE TABLE rcp_auth_private_before_v2 AS TABLE rcp_auth_private;"
const pgAuthReturnV1 = "BEGIN;\nDELETE FROM rcp_auth_private;\nINSERT INTO rcp_auth_private SELECT * FROM rcp_auth_private_before_v2;\nCOMMIT;"

func TestDocumentedPostgresReturnSQL(t *testing.T) {
	doc, err := os.ReadFile("../../docs/AUTHENTICATION.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{pgAuthCopyBeforeV2, pgAuthReturnV1} {
		if strings.Count(string(doc), sql) != 1 {
			t.Fatalf("document must contain SQL exactly once: %q", sql)
		}
	}
}

func TestVersionOnePostgresCopyUpgradeAndReturn(t *testing.T) {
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
	schema := "auth_v1_test_" + strings.ToLower(hash(randomToken())[:16])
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
	c := Config{Mode: "builtin", PublicURL: "https://rcp.example", Products: []string{"p"}, BootstrapToken: strings.Repeat("b", 40), EncryptionKey: []byte("0123456789abcdef0123456789abcdef"), DatabaseURL: u.String(), SessionTTL: time.Hour}
	s, err := openStore(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	fixture, token := v1Fixture("builtin", time.Now().UTC())
	plain, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	before := sealTestV1(t, s, plain)
	if _, err = s.pool.Exec(ctx, "UPDATE rcp_auth_private SET payload=$1 WHERE id=1", before); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	working, err := pgxpool.New(ctx, c.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer working.Close()
	if _, err = working.Exec(ctx, pgAuthCopyBeforeV2); err != nil {
		t.Fatal(err)
	}
	upgraded, err := openStore(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{config: c, store: upgraded, now: time.Now, limits: map[string]*rate.Limiter{}, global: rate.NewLimiter(rate.Inf, 1000)}
	if w := call(t, m, nil, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("migrated Postgres key: %d", w.Code)
	}
	var v2 []byte
	if err = upgraded.pool.QueryRow(ctx, "SELECT payload FROM rcp_auth_private WHERE id=1").Scan(&v2); err != nil {
		t.Fatal(err)
	}
	if _, err = v1Read(t, upgraded, v2); err == nil {
		t.Fatal("v1 decoder accepted v2 Postgres record")
	}
	if err = upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	tx, err := working.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	parts := strings.Split(pgAuthReturnV1, "\n")
	for _, statement := range parts[1:3] {
		if _, err = tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var restored []byte
	if err = working.QueryRow(ctx, "SELECT payload FROM rcp_auth_private WHERE id=1").Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, before) {
		t.Fatal("Postgres return did not restore bytes")
	}
	if _, err = v1Read(t, s, restored); err != nil {
		t.Fatalf("old decoder refused restored record: %v", err)
	}
}

func TestStartupLogContainsCountsOnly(t *testing.T) {
	f := newIssuer(t)
	c := configFor(t, f.server.URL)
	s, err := openStore(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	secretID := "human/private-subject-identifier"
	secretToken := "rcpa_private-token"
	if err = s.update(context.Background(), func(st *authState) error {
		st.Agents["agent/private-id"] = agentRecord{Info: agent{ID: "agent/private-id", Name: "private name", CreatedAt: time.Now()}, Owner: secretID, Verifier: hash(secretToken)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	var capture bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&capture, nil)))
	defer slog.SetDefault(old)
	m, err := New(oidc.ClientContext(context.Background(), f.server.Client()), c)
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	line := capture.String()
	if !strings.Contains(line, "level=INFO msg=\"auth owner startup\"") || !strings.Contains(line, "unconfirmed_owners=1") || !strings.Contains(line, "unconfirmed_agents=1") || !strings.Contains(line, "owner_max_idle=720h0m0s") {
		t.Fatalf("missing startup counts: %q", line)
	}
	for _, s := range []string{secretID, secretToken, "agent/private-id", "private name"} {
		if strings.Contains(line, s) {
			t.Fatalf("startup log disclosed private data: %q", line)
		}
	}
}

func TestOIDCRoleLossAndRegainUsesCurrentPerson(t *testing.T) {
	f := newIssuer(t)
	c := configFor(t, f.server.URL)
	m := makeManager(t, f, c)
	first := loginHuman(t, m, f)
	me := call(t, m, f, "GET", "/auth/me", "", first, "")
	id := parseBody(t, me)["principal"].(map[string]any)["id"].(string)
	updatePerson(t, m, func(st *authState) {
		if st.Users[id].ProductsAssigned {
			t.Fatal("new OIDC person has an explicit product assignment")
		}
	})
	token := "rcpa_" + randomToken()
	updatePerson(t, m, func(st *authState) {
		u := st.Users[id]
		u.Products = []string{"p"}
		u.ProductsAssigned = true
		st.Users[id] = u
		st.Agents["agent/role-test"] = agentRecord{Info: agent{ID: "agent/role-test", Products: []string{"p", "q"}, Permissions: []string{"read", "write"}, CreatedAt: time.Now()}, Owner: id, Verifier: hash(token)}
	})
	callback := func() *httptest.ResponseRecorder {
		state, cookie := startLogin(t, m, f)
		return call(t, m, f, "GET", "/auth/callback?code=valid&state="+state, "", cookie, "")
	}
	f.claims = map[string]any{"realm_access": map[string]any{"roles": []string{"unrelated"}}}
	w := callback()
	if w.Code != 403 || parseBody(t, w)["error"] != "role_required" {
		t.Fatalf("lost role callback: %d %s", w.Code, w.Body.String())
	}
	if w = call(t, m, f, "GET", "/auth/me", "", first, ""); w.Code != 401 {
		t.Fatalf("old session retained lost role: %d", w.Code)
	}
	if w = call(t, m, f, "GET", "/api/ui-state", "", nil, token); parseBody(t, w)["reason"] != "owner_no_access" {
		t.Fatalf("agent retained lost role: %s", w.Body.String())
	}
	var firstNoAccess time.Time
	updatePerson(t, m, func(st *authState) { firstNoAccess = *st.Users[id].NoAccessAt })
	w = callback()
	if w.Code != 403 {
		t.Fatalf("repeat role loss: %d", w.Code)
	}
	updatePerson(t, m, func(st *authState) {
		if !st.Users[id].NoAccessAt.Equal(firstNoAccess) {
			t.Fatal("later role loss moved NoAccessAt")
		}
	})
	f.claims = map[string]any{"sub": "unknown-subject", "realm_access": map[string]any{"roles": []string{"unrelated"}}}
	w = callback()
	if w.Code != 403 {
		t.Fatalf("unknown roleless subject: %d", w.Code)
	}
	updatePerson(t, m, func(st *authState) {
		if len(st.Users) != 1 {
			t.Fatalf("stored unknown roleless person: %d", len(st.Users))
		}
	})
	f.claims = nil
	second := loginHuman(t, m, f)
	if w = call(t, m, f, "GET", "/api/ui-state", "", nil, token); w.Code != 200 {
		t.Fatalf("sign-in did not revive same agent: %d %s", w.Code, w.Body.String())
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users[id]
		if u.NoAccessAt != nil || !u.ProductsAssigned || len(u.Products) != 1 || u.Products[0] != "p" {
			t.Fatalf("regain changed explicit scope: %#v", u)
		}
		now := time.Now()
		u.DisabledAt = &now
		st.Users[id] = u
	})
	var beforeDisabled userRecord
	var beforeSessions int
	updatePerson(t, m, func(st *authState) {
		beforeDisabled = st.Users[id]
		beforeSessions = len(st.Sessions)
	})
	w = callback()
	if w.Code != 403 || parseBody(t, w)["error"] != "user_disabled" {
		t.Fatalf("disabled callback: %d %s", w.Code, w.Body.String())
	}
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == sessionCookie && cookie.Value != "" {
			t.Fatalf("disabled callback issued a session: %#v", cookie)
		}
	}
	if w = call(t, m, f, "GET", "/auth/me", "", second, ""); w.Code != 401 {
		t.Fatalf("disabled retained session: %d", w.Code)
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users[id]
		if !reflect.DeepEqual(u, beforeDisabled) || len(st.Sessions) != beforeSessions {
			t.Fatalf("disabled callback changed record: %#v", u)
		}
	})
}
