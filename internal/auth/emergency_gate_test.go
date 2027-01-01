package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Keep this list aligned with manager.go: adding an auth route requires an
// explicit emergency decision even if the route is publicly accessible.
func TestEmergencyRouteGate(t *testing.T) {
	m, err := New(context.Background(), emergencyConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	cookie := emergencyCookie(t, m)
	allowed := map[string]string{
		"/auth/me": "GET", "/auth/device": "GET", "/auth/device/deny": "POST",
		"/auth/agents": "GET", "/auth/agents/revoke": "POST", "/auth/changes": "GET",
		"/auth/names": "POST", "/auth/users": "GET", "/auth/users/disable": "POST",
		"/auth/logout": "POST",
	}
	// Served before any session is read, so they carry none of its rights.
	public := []string{"/auth/login", "/auth/callback", "/auth/emergency", "/auth/device/code", "/auth/device/token"}
	refused := []string{
		"/auth/device/approve", "/auth/agents/transfer",
		"/auth/people/link", "/auth/people/unlink", "/auth/users/enable",
		"/auth/users/products", "/auth/keys",
	}
	source, err := os.ReadFile("manager.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{}
	for _, match := range regexp.MustCompile(`"(/auth/[a-z/]+[a-z])"`).FindAllStringSubmatch(string(source), -1) {
		routes[match[1]] = true
	}
	for path := range allowed {
		delete(routes, path)
	}
	for _, path := range append(public, refused...) {
		delete(routes, path)
	}
	if len(routes) != 0 {
		t.Fatalf("new auth routes need an emergency gate decision: %v", routes)
	}
	for _, path := range refused {
		if !strings.Contains(string(source), `"`+path+`"`) {
			t.Fatalf("stale refused auth route: %s", path)
		}
	}
	for path := range allowed {
		if !strings.Contains(string(source), `"`+path+`"`) {
			t.Fatalf("stale allowed auth route: %s", path)
		}
	}
	methods := []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	check := func(method, path string, wantAllowed, wantNext bool) {
		t.Helper()
		r := httptest.NewRequest(method, "https://rcp.example"+path, strings.NewReader(`{}`))
		r.Header.Set("Origin", "https://rcp.example")
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		nextCalled := false
		m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nextCalled = true
			w.WriteHeader(http.StatusNoContent)
		})).ServeHTTP(w, r)
		if nextCalled != wantNext {
			t.Errorf("%s %s: next called %t, want %t", method, path, nextCalled, wantNext)
		}
		isGateRefusal := w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), `"error":"emergency_session"`)
		if isGateRefusal == wantAllowed {
			t.Errorf("%s %s: status %d, body %s", method, path, w.Code, w.Body.String())
		}
	}
	for _, path := range refused {
		for _, method := range methods {
			check(method, path, false, false)
		}
	}
	for path, allowedMethod := range allowed {
		if path == "/auth/logout" {
			continue
		}
		for _, method := range methods {
			check(method, path, method == allowedMethod, false)
		}
	}
	for _, path := range []string{"/auth/future", "/mcp", "/mcp/stream", "/api/connections/id/repositories"} {
		for _, method := range methods {
			check(method, path, false, false)
		}
	}
	for _, method := range methods {
		check(method, "/api/future", method == "GET" || method == "HEAD", method == "GET" || method == "HEAD")
	}
	check("GET", "/", true, true)
	check("HEAD", "/static/app.js", true, true)
	for _, method := range methods {
		if method != "POST" {
			check(method, "/auth/logout", false, false)
		}
	}
	check("POST", "/auth/logout", true, false)

	// Normal sign-in stays open once the provider is back.
	r := httptest.NewRequest("GET", "https://rcp.example/auth/login", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	m.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code == http.StatusForbidden || strings.Contains(w.Body.String(), "emergency_session") {
		t.Fatalf("normal sign-in refused: %d %s", w.Code, w.Body.String())
	}
}
