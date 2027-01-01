package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/time/rate"
)

const testEmergencyToken = "emergency-token-random-fixture-at-least-32-characters"

func emergencyConfig(t *testing.T) Config {
	t.Helper()
	c := configFor(t, "https://127.0.0.1:1")
	c.EmergencyToken = testEmergencyToken
	return c
}

func emergencyPost(m *Manager, token, origin string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "https://rcp.example/auth/emergency", strings.NewReader("token="+url.QueryEscape(token)))
	r.RemoteAddr = "127.0.0.1:4321"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func emergencyCookie(t *testing.T, m *Manager) *http.Cookie {
	t.Helper()
	w := emergencyPost(m, testEmergencyToken, "https://rcp.example", nil)
	if w.Code != 303 {
		t.Fatalf("emergency sign-in: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	t.Fatal("session cookie absent")
	return nil
}

func TestEmergencyConfigurationRefusals(t *testing.T) {
	c := emergencyConfig(t)
	if encoded, err := json.Marshal(c); err != nil || strings.Contains(string(encoded), testEmergencyToken) {
		t.Fatalf("config JSON exposed emergency token: %s %v", encoded, err)
	}
	if strings.Contains(fmt.Sprintf("%+v %#v", c, c), testEmergencyToken) {
		t.Fatal("formatted config exposed emergency token")
	}
	for name, change := range map[string]func(*Config){
		"short":               func(c *Config) { c.EmergencyToken = "short" },
		"builtin":             func(c *Config) { c.Mode = "builtin"; c.BootstrapToken = strings.Repeat("b", 40) },
		"local":               func(c *Config) { c.Mode = "local" },
		"bootstrap-equal":     func(c *Config) { c.BootstrapToken = c.EmergencyToken },
		"client-secret-equal": func(c *Config) { c.ClientSecret = c.EmergencyToken },
	} {
		t.Run(name, func(t *testing.T) {
			v := c
			change(&v)
			if e := v.validate(); e == nil || strings.Contains(e.Error(), testEmergencyToken) {
				t.Fatalf("config error: %v", e)
			}
		})
	}
	without := c
	without.EmergencyToken = ""
	if _, e := New(context.Background(), without); e == nil {
		t.Fatal("provider outage without emergency token started")
	}
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
}

func TestEmergencyRouteSessionAuditAndRefusals(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	m, e := New(context.Background(), emergencyConfig(t))
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	w := call(t, m, nil, "GET", "/auth/emergency", "", nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `type="password"`) || w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("Referrer-Policy") != "same-origin" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("emergency page: %d %s", w.Code, w.Body.String())
	}
	if w := emergencyPost(m, testEmergencyToken, "", nil); w.Code != 403 {
		t.Fatalf("missing Origin accepted: %d", w.Code)
	}
	if w := emergencyPost(m, testEmergencyToken, "https://other.example", nil); w.Code != 403 {
		t.Fatalf("foreign Origin accepted: %d", w.Code)
	}
	if w := emergencyPost(m, "wrong", "https://rcp.example", nil); w.Code != 401 || !strings.Contains(w.Body.String(), "Invalid token.") {
		t.Fatalf("wrong token: %d %s", w.Code, w.Body.String())
	}
	cookie := emergencyCookie(t, m)
	if strings.Contains(logs.String(), testEmergencyToken) || !strings.Contains(logs.String(), "level=WARN") || strings.Contains(w.Body.String(), testEmergencyToken) {
		t.Fatal("token leaked or warning absent")
	}
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.MaxAge != 3600 {
		t.Fatalf("cookie flags: %+v", cookie)
	}
	if w := emergencyPost(m, strings.Repeat("x", 9000), "https://rcp.example", nil); w.Code != 400 {
		t.Fatalf("oversized form: %d", w.Code)
	}
	w = call(t, m, nil, "GET", "/auth/me", "", cookie, "")
	if w.Code != 200 {
		t.Fatalf("me: %d %s", w.Code, w.Body.String())
	}
	me := parseBody(t, w)
	p := me["principal"].(map[string]any)
	if p["id"] != EmergencyAdminID || p["role"] != "admin" || p["kind"] != "human" || me["emergency_expires_at"] == nil || me["name"] != nil || me["email"] != nil {
		t.Fatalf("wrong emergency identity: %v", me)
	}
	for _, path := range []string{"/auth/device/approve", "/auth/agents/transfer", "/auth/people/link", "/auth/people/unlink", "/auth/users/enable", "/auth/users/products", "/auth/keys"} {
		w := call(t, m, nil, "POST", path, `{}`, cookie, "")
		if w.Code != 403 || parseBody(t, w)["error"] != "emergency_session" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	device := call(t, m, nil, "POST", "/auth/device/code", `{"name":"pending","scope":"read","products":["*"]}`, nil, "")
	if device.Code != 200 {
		t.Fatalf("device code: %d %s", device.Code, device.Body.String())
	}
	code := parseBody(t, device)["user_code"].(string)
	approval := call(t, m, nil, "GET", "/auth/device?user_code="+url.QueryEscape(code), "", cookie, "")
	if approval.Code != 200 || strings.Contains(approval.Body.String(), "Approve this agent") || strings.Contains(approval.Body.String(), "Service agent") || !strings.Contains(approval.Body.String(), "Deny") || !strings.Contains(approval.Body.String(), "pending") || !strings.Contains(approval.Body.String(), "Permissions") {
		t.Fatalf("emergency approval page: %d %s", approval.Code, approval.Body.String())
	}
	denial := call(t, m, nil, "POST", "/auth/device/deny", `{"user_code":"`+code+`"}`, cookie, "")
	if denial.Code != 200 {
		t.Fatalf("deny code: %d %s", denial.Code, denial.Body.String())
	}
	if w := call(t, m, nil, "GET", "/auth/changes", "", cookie, ""); w.Code != 200 {
		t.Fatalf("emergency cannot see changes: %d", w.Code)
	}
	changes, e := m.store.listChanges(context.Background(), 0)
	if e != nil || len(changes) < 2 || changes[0].Action != "emergency_sign_in" || changes[0].ByID != EmergencyAdminID || changes[1].Action != "emergency_sign_in_refused" {
		t.Fatalf("audit: %v %v", changes, e)
	}
	var detail map[string]any
	if e := json.Unmarshal(changes[0].Details, &detail); e != nil || detail["session_end"] == nil || strings.Contains(string(changes[0].Details), testEmergencyToken) {
		t.Fatalf("audit details: %s %v", changes[0].Details, e)
	}
	if e := m.store.update(context.Background(), func(st *authState) error {
		if _, ok := st.Users[EmergencyAdminID]; ok {
			t.Error("virtual user stored")
		}
		if st.Version != 2 {
			t.Errorf("record version %d", st.Version)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if _, reason := m.personRights(&authState{Users: map[string]userRecord{}}, EmergencyAdminID); reason == "" {
		t.Fatal("older reader would grant rights")
	}
	if w := call(t, m, nil, "POST", "/auth/logout", `{}`, cookie, ""); w.Code != 200 {
		t.Fatalf("emergency sign-out: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "GET", "/auth/me", "", cookie, ""); w.Code != 401 {
		t.Fatalf("signed-out session accepted: %d", w.Code)
	}
	m.config.EmergencyToken = ""
	unknown := call(t, m, nil, "GET", "/auth/unknown", "", nil, "")
	off := call(t, m, nil, "GET", "/auth/emergency", "", nil, "")
	if off.Code != unknown.Code || off.Body.String() != unknown.Body.String() {
		t.Fatalf("off OIDC route differs from unknown: %d/%d", off.Code, unknown.Code)
	}
	if got, want := call(t, m, nil, "POST", "/auth/emergency", `{}`, nil, ""), call(t, m, nil, "POST", "/auth/unknown", `{}`, nil, ""); got.Code != want.Code || got.Body.String() != want.Body.String() {
		t.Fatalf("off OIDC POST differs from unknown: %d/%d", got.Code, want.Code)
	}
}

type discoveryTransport struct {
	up      atomic.Bool
	issuer  string
	invalid atomic.Bool
	calls   atomic.Int64
	delay   atomic.Int64
	started chan struct{}
}

func (d *discoveryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	d.calls.Add(1)
	if delay := time.Duration(d.delay.Load()); delay > 0 {
		if d.started != nil {
			select {
			case d.started <- struct{}{}:
			default:
			}
		}
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	status, body := 503, `unavailable`
	if d.up.Load() {
		status = 200
		if d.invalid.Load() {
			body = `{"issuer":"` + d.issuer + `"}`
		} else {
			body = `{"issuer":"` + d.issuer + `","authorization_endpoint":"` + d.issuer + `/authorize","token_endpoint":"` + d.issuer + `/token","jwks_uri":"` + d.issuer + `/keys","id_token_signing_alg_values_supported":["RS256"]}`
		}
	}
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestEmergencyDiscoveryAttemptSurvivesFirstRequestCancellation(t *testing.T) {
	c := emergencyConfig(t)
	c.IssuerURL = "https://issuer.example"
	d := &discoveryTransport{issuer: c.IssuerURL, started: make(chan struct{}, 1)}
	m, err := New(oidc.ClientContext(context.Background(), &http.Client{Transport: d}), c)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.discoveryTimeout = 150 * time.Millisecond
	m.discoveryPause = 30 * time.Millisecond
	d.delay.Store(int64(120 * time.Millisecond))
	m.providers[0].discoveryMu.Lock()
	m.providers[0].lastDiscoveryAttempt = time.Now().Add(-4 * time.Second)
	m.providers[0].discoveryMu.Unlock()
	start := time.Now()
	var wg sync.WaitGroup
	results := make(chan int, 8)
	callLogin := func(ctx context.Context) {
		defer wg.Done()
		r := httptest.NewRequest("GET", "https://rcp.example/auth/login", nil).WithContext(ctx)
		w := httptest.NewRecorder()
		m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
		results <- w.Code
	}
	first, cancel := context.WithCancel(context.Background())
	wg.Add(1)
	go callLogin(first)
	select {
	case <-d.started:
	case <-time.After(time.Second):
		t.Fatal("discovery did not begin")
	}
	for i := 0; i < 7; i++ {
		wg.Add(1)
		go callLogin(context.Background())
	}
	cancel()
	wg.Wait()
	close(results)
	for status := range results {
		if status != http.StatusServiceUnavailable {
			t.Errorf("login status %d", status)
		}
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Errorf("waiters took %s, want about one attempt", elapsed)
	}
	if calls := d.calls.Load(); calls != 2 {
		t.Errorf("discovery calls %d, want startup and one recovery attempt", calls)
	}
}

func TestEmergencyRefusalAuditAtMostOncePerMinute(t *testing.T) {
	m, err := New(context.Background(), emergencyConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.store.db.Exec(`CREATE TABLE auth_private_writes (count INTEGER NOT NULL); INSERT INTO auth_private_writes VALUES (0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.store.db.Exec(`CREATE TRIGGER count_auth_private_writes AFTER UPDATE ON rcp_auth_private BEGIN UPDATE auth_private_writes SET count=count+1; END`); err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	m.now = func() time.Time { return base }
	for i := 0; i < 3; i++ {
		if w := emergencyPost(m, "wrong", "https://rcp.example", nil); w.Code != 401 {
			t.Fatalf("wrong attempt %d: %d", i, w.Code)
		}
	}
	if w := emergencyPost(m, "wrong", "https://rcp.example", &http.Cookie{Name: sessionCookie, Value: "invalid-session"}); w.Code != 401 {
		t.Fatalf("wrong attempt with invalid session cookie: %d", w.Code)
	}
	bearer := httptest.NewRequest("POST", "https://rcp.example/auth/emergency", strings.NewReader("token=wrong"))
	bearer.Header.Set("Origin", "https://rcp.example")
	bearer.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	bearer.Header.Set("Authorization", "Bearer rcpa_invalid")
	bearerResult := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(bearerResult, bearer)
	if bearerResult.Code != 401 {
		t.Fatalf("wrong attempt with invalid agent key: %d", bearerResult.Code)
	}
	rows, err := m.store.listChanges(context.Background(), 0)
	if err != nil || len(rows) != 1 || rows[0].Action != "emergency_sign_in_refused" {
		t.Fatalf("refusal changes: %v %v", rows, err)
	}
	var writes int
	if err := m.store.db.QueryRow(`SELECT count FROM auth_private_writes`).Scan(&writes); err != nil || writes != 1 {
		t.Fatalf("auth private writes after refused attempts: %d %v", writes, err)
	}
	m.now = func() time.Time { return base.Add(time.Minute) }
	if w := emergencyPost(m, "wrong", "https://rcp.example", nil); w.Code != 401 {
		t.Fatalf("next-minute attempt: %d", w.Code)
	}
	rows, err = m.store.listChanges(context.Background(), 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("next-minute refusal changes: %v %v", rows, err)
	}
}

func TestEmergencyProviderStartupRecoveryAndConcurrentLogin(t *testing.T) {
	c := emergencyConfig(t)
	c.IssuerURL = "https://issuer.example"
	d := &discoveryTransport{issuer: c.IssuerURL}
	ctx := oidc.ClientContext(context.Background(), &http.Client{Transport: d})
	without := c
	without.EmergencyToken = ""
	if _, err := New(ctx, without); err == nil {
		t.Fatal("startup accepted unavailable provider without token")
	}
	m, err := New(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if w := call(t, m, nil, "GET", "/auth/login", "", nil, ""); w.Code != 503 || !strings.Contains(w.Body.String(), `/auth/emergency`) {
		t.Fatalf("unavailable login: %d %s", w.Code, w.Body.String())
	}
	d.up.Store(true)
	m.providers[0].discoveryMu.Lock()
	m.providers[0].lastDiscoveryAttempt = time.Now().Add(-4 * time.Second)
	m.providers[0].discoveryMu.Unlock()
	var wg sync.WaitGroup
	bad := make(chan int, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := call(t, m, nil, "GET", "/auth/login", "", nil, "")
			if w.Code != 302 || !strings.HasPrefix(w.Header().Get("Location"), c.IssuerURL+"/authorize") {
				bad <- w.Code
			}
		}()
	}
	wg.Wait()
	close(bad)
	for code := range bad {
		t.Errorf("recovered login status %d", code)
	}
	if d.calls.Load() != 3 {
		t.Fatalf("discovery calls %d, want startup without token, startup with token, recovery once", d.calls.Load())
	}
	// A responding provider with invalid metadata must fail startup even with a token.
	d.invalid.Store(true)
	if _, err := New(ctx, emergencyConfigForPath(c, t)); err == nil {
		t.Fatal("invalid provider metadata accepted")
	}
	d.invalid.Store(false)
	d.issuer = "https://mismatch.example"
	if _, err := New(ctx, emergencyConfigForPath(c, t)); err == nil {
		t.Fatal("issuer mismatch accepted")
	}
}

func emergencyConfigForPath(c Config, t *testing.T) Config {
	c.FilePath = t.TempDir() + "/auth.db"
	return c
}

func TestEmergencyDisableRevokeAndAttention(t *testing.T) {
	m, err := New(context.Background(), emergencyConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	now := time.Now()
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Users["human/victim"] = userRecord{ID: "human/victim", Role: "member", Products: []string{"*"}, Permissions: []string{"read"}, LastSignIn: &now}
		st.Users["human/normal-admin"] = userRecord{ID: "human/normal-admin", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "admin"}, LastSignIn: &now}
		st.Agents["agent/key"] = agentRecord{Owner: "human/victim", Verifier: hash("rcpa_test"), Info: agent{ID: "agent/key", Name: "key", Products: []string{"*"}, Permissions: []string{"read"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cookie := emergencyCookie(t, m)
	if w := call(t, m, nil, "POST", "/auth/users/disable", `{"id":"human/victim"}`, cookie, ""); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "POST", "/auth/agents/revoke", `{"id":"agent/key"}`, cookie, ""); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	rows, err := m.store.listChanges(context.Background(), 0)
	if err != nil || len(rows) != 3 || rows[0].Action != "revoke" || rows[1].Action != "disable" || rows[0].ByID != EmergencyAdminID || rows[1].ByID != EmergencyAdminID {
		t.Fatalf("disable/revoke audit: %v %v", rows, err)
	}
	admin := WithPrincipal(context.Background(), Principal{ID: "human/normal-admin", Owner: "human/normal-admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "admin"}})
	items, err := m.EmergencySignInAttention(admin, "p")
	if err != nil || len(items) != 1 || items[0]["reason"] != "EMERGENCY_SIGN_IN" || items[0]["session_end"] == "" {
		t.Fatalf("attention: %v %v", items, err)
	}
	if items, err = m.EmergencySignInAttention(WithPrincipal(context.Background(), Principal{ID: EmergencyAdminID, Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin"}}), "p"); err != nil || len(items) != 0 {
		t.Fatalf("emergency saw normal-admin attention: %v %v", items, err)
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		for i := 0; i < 25; i++ {
			if err := st.appendChange(now, EmergencyAdminID, "emergency_sign_in", map[string]any{"session_end": now.Add(time.Hour).UTC().Format(time.RFC3339)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	items, err = m.EmergencySignInAttention(admin, "p")
	if err != nil || len(items) != 20 {
		t.Fatalf("attention cap: %d %v", len(items), err)
	}
	ids := map[any]bool{}
	for _, item := range items {
		if ids[item["id"]] {
			t.Fatal("duplicate sign-in attention")
		}
		ids[item["id"]] = true
	}
	m.now = func() time.Time { return now.Add(8 * 24 * time.Hour) }
	if items, err = m.EmergencySignInAttention(admin, "p"); err != nil || len(items) != 0 {
		t.Fatalf("old attention: %v %v", items, err)
	}
}

func TestEmergencySessionExpiryChangeAndOff(t *testing.T) {
	c := emergencyConfig(t)
	c.SessionTTL = 10 * time.Minute
	m, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	start := time.Now()
	m.now = func() time.Time { return start }
	cookie := emergencyCookie(t, m)
	if cookie.MaxAge != 600 {
		t.Fatalf("cookie lifetime %d", cookie.MaxAge)
	}
	var end time.Time
	if err := m.store.update(context.Background(), func(st *authState) error { end = st.Sessions[hash(cookie.Value)].Expires; return nil }); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return start.Add(5 * time.Minute) }
	if w := call(t, m, nil, "GET", "/auth/me", "", cookie, ""); w.Code != 200 {
		t.Fatalf("mid-session read: %d", w.Code)
	}
	if err := m.store.update(context.Background(), func(st *authState) error {
		if !st.Sessions[hash(cookie.Value)].Expires.Equal(end) {
			t.Error("emergency session prolonged")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return start.Add(11 * time.Minute) }
	if w := call(t, m, nil, "GET", "/auth/me", "", cookie, ""); w.Code != 401 {
		t.Fatalf("expired session: %d", w.Code)
	}
	m.now = time.Now
	cookie = emergencyCookie(t, m)
	if e := m.Close(); e != nil {
		t.Fatal(e)
	}
	c.EmergencyToken = strings.Repeat("N", 40)
	changed, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	if w := call(t, changed, nil, "GET", "/auth/me", "", cookie, ""); w.Code != 401 {
		t.Fatalf("changed token session: %d", w.Code)
	}
	changed.Close()
	c.EmergencyToken = ""
	// A builtin reader of the same record also rejects the virtual identity.
	c.Mode = "builtin"
	c.BootstrapToken = strings.Repeat("B", 40)
	c.IssuerURL = ""
	c.ClientID = ""
	c.ClientSecret = ""
	c.AdminRoles = nil
	c.AllowedRoles = nil
	builtin, e := New(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer builtin.Close()
	if w := call(t, builtin, nil, "GET", "/auth/me", "", cookie, ""); w.Code != 401 {
		t.Fatalf("builtin accepted emergency session: %d", w.Code)
	}
	unknown := call(t, builtin, nil, "GET", "/auth/unknown", "", nil, "")
	off := call(t, builtin, nil, "GET", "/auth/emergency", "", nil, "")
	if off.Code != unknown.Code || off.Body.String() != unknown.Body.String() {
		t.Fatalf("disabled route differs from unknown: %d %s; %d %s", off.Code, off.Body.String(), unknown.Code, unknown.Body.String())
	}
}

func TestEmergencyIdentityCannotBeLinkedOrOwnAccess(t *testing.T) {
	m, err := New(context.Background(), emergencyConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	now := time.Now()
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Users["human/normal-admin"] = userRecord{ID: "human/normal-admin", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "admin"}, LastSignIn: &now}
		// Even an imported or damaged row must not make the reserved ID linkable.
		st.Users[EmergencyAdminID] = userRecord{ID: EmergencyAdminID, Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "admin"}, LastSignIn: &now}
		st.Sessions[hash("normal-admin-session")] = session{PersonID: "human/normal-admin", Expires: now.Add(time.Hour)}
		st.Agents["agent/old"] = agentRecord{Owner: "human/admin", Info: agent{ID: "agent/old", Products: []string{"*"}, Permissions: []string{"read"}}}
		if m.livingOwner(st, EmergencyAdminID) {
			t.Error("emergency is a living owner")
		}
		if _, reason := m.resolvePerson(st, EmergencyAdminID); reason == "" {
			t.Error("reserved identity resolved as a person")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: sessionCookie, Value: "normal-admin-session"}
	for _, body := range []string{`{"account":"` + EmergencyAdminID + `","person":"human/admin"}`, `{"account":"human/normal-admin","person":"` + EmergencyAdminID + `"}`} {
		w := call(t, m, nil, "POST", "/auth/people/link", body, cookie, "")
		if w.Code != 403 || parseBody(t, w)["error"] != "emergency_identity" {
			t.Fatalf("reserved identity linked: %d %s", w.Code, w.Body.String())
		}
	}
	if w := call(t, m, nil, "POST", "/auth/users/disable", `{"id":"`+EmergencyAdminID+`"}`, cookie, ""); w.Code != 404 || parseBody(t, w)["error"] != "user_not_found" {
		t.Fatalf("reserved identity disabled: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, m, nil, "POST", "/auth/agents/transfer", `{"id":"agent/old","to":"`+EmergencyAdminID+`"}`, cookie, ""); w.Code != 409 || parseBody(t, w)["error"] != "target_not_living" {
		t.Fatalf("agent transferred to reserved identity: %d %s", w.Code, w.Body.String())
	}
}

func TestEmergencyAuditFailureAndLimiter(t *testing.T) {
	m, e := New(context.Background(), emergencyConfig(t))
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	m.global = rate.NewLimiter(0, 0)
	if w := emergencyPost(m, "wrong", "https://rcp.example", nil); w.Code != 429 {
		t.Fatalf("rate limit: %d", w.Code)
	}
	rows, e := m.store.listChanges(context.Background(), 0)
	if e != nil || len(rows) != 0 {
		t.Fatalf("limited attempt audited: %v %v", rows, e)
	}
	m.global = rate.NewLimiter(20, 100)
	if _, e := m.store.db.Exec(`DROP TABLE rcp_auth_changes`); e != nil {
		t.Fatal(e)
	}
	if w := emergencyPost(m, testEmergencyToken, "https://rcp.example", nil); w.Code != 503 || len(w.Result().Cookies()) != 0 {
		t.Fatalf("audit failure made a session: %d", w.Code)
	}
	if w := emergencyPost(m, "wrong", "https://rcp.example", nil); w.Code != 503 {
		t.Fatalf("refusal audit failure: %d", w.Code)
	}
	if e := m.store.update(context.Background(), func(st *authState) error {
		if len(st.Sessions) != 0 {
			t.Error("session committed without audit")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}

func TestEmergencyPostgresAuditAndSession(t *testing.T) {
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
	schema := "auth_emergency_test_" + strings.ToLower(hash(randomToken())[:16])
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	c := emergencyConfig(t)
	c.DatabaseURL = u.String()
	c.FilePath = ""
	m, err := New(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	cookie := emergencyCookie(t, m)
	if w := call(t, m, nil, "GET", "/auth/me", "", cookie, ""); w.Code != 200 {
		t.Fatalf("postgres emergency session: %d", w.Code)
	}
	rows, err := m.store.recentEmergencySignIns(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil || len(rows) != 1 || rows[0].ByID != EmergencyAdminID {
		t.Fatalf("postgres audit: %v %v", rows, err)
	}
}
