package jira

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/secretfile"
)

func jiraTLSFixture(t *testing.T, kind string, handler http.HandlerFunc) (*Client, string) {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	t.Setenv("RCP_SECRET_DIR", dir)
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(dir, "ca"), cert, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("secret-token"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{Kind: kind, BaseURL: srv.URL + "/proxy/", Email: "reader@jira.example.com", TokenRef: "file:" + filepath.Join(dir, "token"), CARef: "file:" + filepath.Join(dir, "ca")})
	if err != nil {
		t.Fatal(err)
	}
	return c, dir
}

func TestCloudReadAndErrors(t *testing.T) {
	ctx := context.Background()
	mode := "ok"
	calls := 0
	c, dir := jiraTLSFixture(t, "cloud", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("reader@jira.example.com:secret-token")) {
			t.Errorf("bad auth")
		}
		if r.URL.Path == "/proxy/rest/api/3/mypermissions" {
			if r.Method != "GET" || r.URL.Query().Get("permissions") != "BROWSE_PROJECTS" {
				t.Errorf("bad permission request: %s", r.URL)
			}
			if mode == "anonymous" {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"permissions":{"BROWSE_PROJECTS":{"havePermission":true}}}`)
			return
		}
		if r.URL.Path != "/proxy/rest/api/3/issue/bulkfetch" || r.Method != "POST" {
			t.Errorf("bad read path: %s %s", r.Method, r.URL)
		}
		var body struct {
			Keys   []string `json:"issueIdsOrKeys"`
			Fields []string `json:"fields"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Keys) != 2 || strings.Join(body.Fields, ",") != "summary,status" {
			t.Errorf("bad body: %+v", body)
		}
		switch mode {
		case "ok":
			fmt.Fprint(w, `{"issues":[{"key":"PROJ-1","fields":{"summary":"Issue","status":{"name":"Open","statusCategory":{"key":"new"}}}},{"key":"PROJ-9","fields":{"summary":"Moved"}}]}`)
		case "empty":
			fmt.Fprint(w, `{"issues":[]}`)
		case "anonymous":
			fmt.Fprint(w, `{"issues":[]}`)
		case "issueErrors":
			fmt.Fprint(w, `{"issues":[],"issueErrors":[{"issueIdOrKey":"PROJ-1"}]}`)
		case "broken":
			fmt.Fprint(w, `private-body-secret`)
		case "large":
			fmt.Fprint(w, strings.Repeat("x", 4<<20+1))
		case "redirect":
			http.Redirect(w, r, "https://jira.example.com/", 302)
		default:
			var status int
			fmt.Sscanf(mode, "%d", &status)
			w.WriteHeader(status)
			fmt.Fprint(w, "private-body-secret")
		}
	})
	got, err := c.ReadIssues(ctx, []string{"PROJ-1", "PROJ-2"})
	if err != nil || len(got) != 1 || got["PROJ-1"].Category != "new" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	for _, mode = range []string{"empty", "anonymous", "issueErrors", "401", "403", "429", "500", "broken", "large", "redirect"} {
		_, err = c.ReadIssues(ctx, []string{"PROJ-1", "PROJ-2"})
		if mode == "empty" || mode == "issueErrors" {
			if err != nil {
				t.Fatalf("%s: %v", mode, err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%s: expected error", mode)
		}
		for _, secret := range []string{"secret-token", "reader@jira.example.com", "private-body-secret"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("%s leaked secret: %v", mode, err)
			}
		}
	}
	if calls < 10 {
		t.Fatalf("calls=%d", calls)
	}
	mode = "empty"
	writeForeignCA(t, dir)
	if _, err := c.ReadIssues(ctx, []string{"PROJ-1", "PROJ-2"}); err == nil || err.Error() != "Jira not reachable" {
		t.Fatalf("foreign CA: %v", err)
	}
}

func TestServerPagingAndReferences(t *testing.T) {
	ctx := context.Background()
	pages := 0
	expectedToken := "secret-token"
	c, dir := jiraTLSFixture(t, "server", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+expectedToken {
			t.Errorf("bad bearer")
		}
		if r.URL.Path != "/proxy/rest/api/2/search" || r.Method != "GET" {
			t.Errorf("bad path")
		}
		q := r.URL.Query()
		if q.Get("jql") != `key in ("PROJ-1","PROJ-2")` || q.Get("fields") != "summary,status" || q.Get("maxResults") != "2" || q.Get("validateQuery") != "false" {
			t.Errorf("bad query: %v", q)
		}
		pages++
		if q.Get("startAt") == "0" {
			fmt.Fprint(w, `{"total":2,"issues":[{"key":"PROJ-1","fields":{"summary":"One","status":{"name":"Open"}}}]}`)
		} else {
			fmt.Fprint(w, `{"total":2,"issues":[{"key":"PROJ-2","fields":{"summary":"Two","status":{"name":"Done"}}}]}`)
		}
	})
	got, err := c.ReadIssues(ctx, []string{"PROJ-1", "PROJ-2"})
	if err != nil || pages != 2 || len(got) != 2 {
		t.Fatalf("pages=%d got=%+v err=%v", pages, got, err)
	}
	expectedToken = "rotated-token"
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(expectedToken), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReadIssues(ctx, []string{"PROJ-1", "PROJ-2"}); err != nil || pages != 4 {
		t.Fatalf("rotated token: pages=%d err=%v", pages, err)
	}
	if _, err := c.ReadIssues(ctx, []string{`PROJ-1") OR x`}); err == nil {
		t.Fatal("JQL injection accepted")
	}
	t.Setenv("RCP_JIRA_TOKEN", "rotated")
	if b, err := secretfile.Resolve("env:RCP_JIRA_TOKEN", "RCP_JIRA_", "JIRA_"); err != nil || string(b) != "rotated" {
		t.Fatalf("env: %s %v", b, err)
	}
	for _, ref := range []string{"env:OTHER_TOKEN", "file:" + filepath.Join(dir, "nested", "token"), "file:" + filepath.Join(t.TempDir(), "token")} {
		if _, err := secretfile.Resolve(ref, "RCP_JIRA_", "JIRA_"); err == nil {
			t.Fatalf("accepted %s", ref)
		}
	}
	if _, err := New(Config{Kind: "cloud", BaseURL: "https://jira.example.com/?q=1", Email: "reader@jira.example.com", TokenRef: "env:RCP_JIRA_TOKEN"}); err == nil {
		t.Fatal("query accepted")
	}
	if _, err := New(Config{Kind: "cloud", BaseURL: "https://jira.example.com/#", Email: "reader@jira.example.com", TokenRef: "env:RCP_JIRA_TOKEN"}); err == nil {
		t.Fatal("empty fragment accepted")
	}
}

func TestServerReadFailures(t *testing.T) {
	ctx := context.Background()
	mode := "unknown"
	c, dir := jiraTLSFixture(t, "server", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("bad bearer")
		}
		if r.URL.Path == "/proxy/rest/api/2/myself" {
			if r.Method != "GET" {
				t.Errorf("bad test method")
			}
			if mode == "anonymous" {
				w.WriteHeader(401)
				return
			}
			if mode == "nameless" {
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, `{"name":"reader"}`)
			return
		}
		if r.URL.Path != "/proxy/rest/api/2/search" || r.Method != "GET" || r.URL.Query().Get("fields") != "summary,status" {
			t.Errorf("bad search request: %s %s", r.Method, r.URL)
		}
		switch mode {
		case "unknown", "anonymous", "nameless":
			fmt.Fprint(w, `{"total":0,"issues":[]}`)
		case "moved":
			fmt.Fprint(w, `{"total":1,"issues":[{"key":"PROJ-9","fields":{"summary":"Moved"}}]}`)
		case "broken":
			fmt.Fprint(w, `private-body-secret`)
		case "large":
			fmt.Fprint(w, strings.Repeat("x", (4<<20)+1))
		case "redirect":
			http.Redirect(w, r, "https://jira.example.com/", 302)
		default:
			var status int
			fmt.Sscanf(mode, "%d", &status)
			w.WriteHeader(status)
			fmt.Fprint(w, "private-body-secret")
		}
	})
	for _, variant := range []string{"unknown", "moved", "anonymous", "nameless", "401", "403", "429", "500", "broken", "large", "redirect"} {
		mode = variant
		got, err := c.ReadIssues(ctx, []string{"PROJ-1", "PROJ-2"})
		if variant == "unknown" || variant == "moved" {
			if err != nil || len(got) != 0 {
				t.Fatalf("%s: %+v %v", variant, got, err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%s: expected error", variant)
		}
		for _, secret := range []string{"secret-token", "reader@jira.example.com", "private-body-secret"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("%s leaked secret: %v", variant, err)
			}
		}
	}
	mode = "unknown"
	writeForeignCA(t, dir)
	if _, err := c.ReadIssues(ctx, []string{"PROJ-1", "PROJ-2"}); err == nil || err.Error() != "Jira not reachable" {
		t.Fatalf("foreign CA: %v", err)
	}
}

// writeForeignCA replaces the CA file. Every httptest server shares one
// certificate, so a foreign CA needs its own key.
func writeForeignCA(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ca"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
}
