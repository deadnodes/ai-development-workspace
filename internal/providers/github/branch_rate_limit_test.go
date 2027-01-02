package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
)

type refLimitTransport func(*http.Request) (*http.Response, error)

func (f refLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestEnsureRefRateLimitCanRepeatWithoutDuplicateCreate(t *testing.T) {
	for _, refused := range []string{"post", "read_after_post"} {
		t.Run(refused, func(t *testing.T) {
			sha := strings.Repeat("a", 40)
			clock := time.Now().UTC()
			posts, creates, reads := 0, 0, 0
			ref := ""
			client := &http.Client{Transport: refLimitTransport(func(req *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				switch {
				case req.Method == "GET" && strings.Contains(req.URL.Path, "/git/ref/heads/"):
					reads++
					if refused == "read_after_post" && creates == 1 && reads == 2 {
						w.Header().Set("Retry-After", "3")
						w.WriteHeader(429)
					} else if ref == "" {
						w.WriteHeader(404)
					} else {
						json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/rcp/revisions/rev", "object": map[string]string{"type": "commit", "sha": ref}})
					}
				case req.Method == "POST" && strings.HasSuffix(req.URL.Path, "/git/refs"):
					posts++
					if refused == "post" && posts == 1 {
						w.Header().Set("Retry-After", "3")
						w.WriteHeader(429)
					} else {
						creates++
						ref = sha
						w.WriteHeader(201)
					}
				default:
					t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(400)
				}
				return w.Result(), nil
			})}
			p := NewWithClient(client)
			p.now = func() time.Time { return clock }
			c := delivery.Connection{AppID: 11, InstallationID: 22, PrivateKeyRef: "env:RCP_FAKE", APIURL: "https://api.github.com", Owner: "acme"}
			p.tokens["https://api.github.com|11|22|env:RCP_FAKE"] = cachedToken{value: "invented-token", expires: clock.Add(time.Hour)}
			if _, err := p.EnsureRef(context.Background(), c, "acme/repo", "rcp/revisions/rev", sha); err == nil {
				t.Fatal("rate limit was hidden")
			} else {
				var limit *delivery.RateLimitError
				if !errors.As(err, &limit) || limit.RetryAfter <= 0 {
					t.Fatalf("not a rate limit: %v", err)
				}
			}
			if refused == "post" && creates != 0 || refused == "read_after_post" && creates != 1 {
				t.Fatalf("wrong create count after refusal: %d", creates)
			}
			clock = clock.Add(4 * time.Second)
			if got, err := p.EnsureRef(context.Background(), c, "acme/repo", "rcp/revisions/rev", sha); err != nil || got != sha {
				t.Fatalf("repeat got=%q err=%v", got, err)
			}
			if creates != 1 || posts != map[string]int{"post": 2, "read_after_post": 1}[refused] {
				t.Fatalf("duplicate or missing create: posts=%d creates=%d", posts, creates)
			}
		})
	}
}
