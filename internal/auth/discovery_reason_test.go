package auth

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEmergencyDiscoveryFailureReasonInLog(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	defer untrusted.Close()
	untrusted.Config.ErrorLog = slog.NewLogLogger(slog.NewTextHandler(io.Discard, nil), slog.LevelInfo)
	answer := func(status string, code int, body string) transportFunc {
		return func(*http.Request) (*http.Response, error) {
			return &http.Response{Status: status, StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	const private = "private-provider-answer"
	for _, tc := range []struct {
		reason    string
		transport http.RoundTripper
		starts    bool
	}{
		{"http_503", answer("503 Service Unavailable", 503, private), true},
		{"http_404", answer("404 Not Found", 404, private), false},
		{"invalid_document", answer("200 OK", 200, private), false},
		{"issuer_mismatch", answer("200 OK", 200, `{"issuer":"https://`+private+`"}`), false},
		{"certificate", http.DefaultTransport, true},
		{"dns", transportFunc(func(*http.Request) (*http.Response, error) {
			return nil, &net.DNSError{Err: private, Name: "issuer", IsNotFound: true}
		}), true},
		{"connection", transportFunc(func(*http.Request) (*http.Response, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: io.ErrClosedPipe}
		}), true},
		{"timeout", transportFunc(func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded }), true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			c := emergencyConfig(t)
			c.IssuerURL = untrusted.URL
			refusing := emergencyConfigForPath(c, t)
			if tc.starts {
				refusing.EmergencyToken = ""
			}
			if _, err := New(oidc.ClientContext(context.Background(), &http.Client{Transport: tc.transport}), refusing); err == nil || err.Error() != "sign-in provider discovery failed: "+tc.reason {
				t.Fatalf("refused startup: %v", err)
			}
			if tc.starts {
				logs.Reset()
				m, err := New(oidc.ClientContext(context.Background(), &http.Client{Transport: tc.transport}), c)
				if err != nil {
					t.Fatal(err)
				}
				defer m.Close()
				if got := logs.String(); strings.Count(got, "reason="+tc.reason+"\n") != 1 || strings.Contains(got, private) {
					t.Fatalf("startup log: %s", got)
				}
			}
			m, err := New(oidc.ClientContext(context.Background(), &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
				return nil, &net.DNSError{}
			})}), emergencyConfigForPath(c, t))
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			m.discoveryValues = oidc.ClientContext(context.Background(), &http.Client{Transport: tc.transport})
			m.providers[0].lastDiscoveryAttempt = time.Time{}
			logs.Reset()
			for range 2 {
				w := call(t, m, nil, "GET", "/auth/login", "", nil, "")
				if w.Code != 503 || strings.Contains(w.Body.String(), tc.reason) || strings.Contains(w.Body.String(), private) {
					t.Fatalf("page: %d %s", w.Code, w.Body.String())
				}
			}
			if got := logs.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "reason="+tc.reason+"\n") || strings.Contains(got, private) {
				t.Fatalf("log: %s", got)
			}
		})
	}
}
