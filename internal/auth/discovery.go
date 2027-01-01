package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

var (
	errProviderUnavailable   = errors.New("sign-in provider unavailable")
	errProviderConfiguration = errors.New("invalid sign-in provider configuration")
)

var unavailablePage = template.Must(template.New("provider-unavailable").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Sign-in provider unavailable</title><style>body{font:17px system-ui;max-width:520px;margin:12vh auto;padding:24px;line-height:1.5}</style><h1>Sign-in provider unavailable</h1><p>Please try again later.</p><p><a href="/auth/emergency">Emergency sign-in</a></p></html>`))

func (m *Manager) providerUnavailablePage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = unavailablePage.Execute(w, nil)
}

// discoveryFailure names the kind of failure for the log. The error text stays
// out of it, because it can carry the body of the provider's answer.
func discoveryFailure(err error) string {
	text := err.Error()
	var certificate *tls.CertificateVerificationError
	var dns *net.DNSError
	var netErr net.Error
	switch {
	case strings.Contains(text, "oidc: issuer did not match"):
		return "issuer_mismatch"
	case strings.Contains(text, "failed to decode provider discovery object"):
		return "invalid_document"
	case errors.Is(err, errProviderConfiguration):
		return "invalid_configuration"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &certificate):
		return "certificate"
	case errors.As(err, &dns):
		return "dns"
	case errors.Is(err, context.Canceled), errors.As(err, &netErr):
		return "connection"
	}
	// go-oidc returns non-200 discovery responses as "<status>: <body>".
	if len(text) >= 3 {
		if code, err := strconv.Atoi(text[:3]); err == nil && code >= 100 && code <= 599 {
			return "http_" + text[:3]
		}
	}
	return "other"
}

func providerUnavailable(err error) bool {
	switch reason := discoveryFailure(err); reason {
	case "timeout", "certificate", "dns", "connection", "http_429":
		return true
	default:
		return strings.HasPrefix(reason, "http_5")
	}
}

func (m *Manager) discover(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, m.discoveryTimeout)
	defer cancel()
	provider, err := oidc.NewProvider(ctx, m.config.IssuerURL)
	if err != nil {
		return err
	}
	var metadata struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if provider.Claims(&metadata) != nil || !validProviderEndpoint(provider.Endpoint().AuthURL) || !validProviderEndpoint(provider.Endpoint().TokenURL) || !validProviderEndpoint(metadata.JWKSURL) {
		return errProviderConfiguration
	}
	scopes := m.config.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	oauth := oauth2.Config{ClientID: m.config.ClientID, ClientSecret: m.config.ClientSecret, Endpoint: provider.Endpoint(), RedirectURL: m.config.PublicURL + "/auth/callback", Scopes: scopes}
	m.providerMu.Lock()
	m.verifier = provider.Verifier(&oidc.Config{ClientID: m.config.ClientID})
	m.provider = provider
	m.oauth = oauth
	m.providerMu.Unlock()
	return nil
}

func validProviderEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == ""
}

func (m *Manager) providerSnapshot() (oauth2.Config, *oidc.IDTokenVerifier, *oidc.Provider) {
	m.providerMu.RLock()
	defer m.providerMu.RUnlock()
	return m.oauth, m.verifier, m.provider
}

func (m *Manager) ensureProvider(_ context.Context) error {
	if _, _, p := m.providerSnapshot(); p != nil {
		return nil
	}
	m.discoveryMu.Lock()
	defer m.discoveryMu.Unlock()
	if _, _, p := m.providerSnapshot(); p != nil {
		return nil
	}
	if time.Since(m.lastDiscoveryAttempt) < m.discoveryPause {
		return errProviderUnavailable
	}
	defer func() { m.lastDiscoveryAttempt = time.Now() }()
	if err := m.discover(m.discoveryValues); err != nil {
		slog.Warn("sign-in provider unavailable", "reason", discoveryFailure(err))
		return errProviderUnavailable
	}
	return nil
}
