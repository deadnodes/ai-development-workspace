package auth

import (
	"context"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

var errProviderUnavailable = errors.New("sign-in provider unavailable")

var unavailablePage = template.Must(template.New("provider-unavailable").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Sign-in provider unavailable</title><style>body{font:17px system-ui;max-width:520px;margin:12vh auto;padding:24px;line-height:1.5}</style><h1>Sign-in provider unavailable</h1><p>Please try again later.</p><p><a href="/auth/emergency">Emergency sign-in</a></p></html>`))

func (m *Manager) providerUnavailablePage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = unavailablePage.Execute(w, nil)
}

func providerUnavailable(err error) bool {
	if strings.Contains(err.Error(), "oidc: issuer did not match") || strings.Contains(err.Error(), "failed to decode provider discovery object") {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	// go-oidc returns non-200 discovery responses as "<status>: <body>".
	if len(err.Error()) >= 4 {
		code, parseErr := strconv.Atoi(err.Error()[:3])
		return parseErr == nil && (code == 429 || code >= 500 && code <= 599)
	}
	return false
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
		return errors.New("invalid sign-in provider configuration")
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
		return errProviderUnavailable
	}
	return nil
}
