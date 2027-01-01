package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	errProviderUnavailable   = errors.New("sign-in provider unavailable")
	errProviderConfiguration = errors.New("invalid sign-in provider configuration")
)

var unavailablePage = template.Must(template.New("provider-unavailable").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Sign-in provider unavailable</title><style>body{font:17px system-ui;max-width:520px;margin:12vh auto;padding:24px;line-height:1.5}</style><h1>Sign-in provider unavailable</h1><p>Please try again later.</p>{{if .Others}}<p><a href="/auth/login">Sign in another way</a></p>{{end}}{{if .Emergency}}<p><a href="/auth/emergency">Emergency sign-in</a></p>{{end}}</html>`))

func (m *Manager) providerUnavailablePage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = unavailablePage.Execute(w, struct{ Others, Emergency bool }{len(m.providers) > 1, m.config.EmergencyToken != ""})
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

func validProviderEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == ""
}

func (m *Manager) ensureProvider(p *identityProvider) error {
	if _, _, ready := p.snapshot(); ready != nil {
		return nil
	}
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	if _, _, ready := p.snapshot(); ready != nil {
		return nil
	}
	if time.Since(p.lastDiscoveryAttempt) < m.discoveryPause {
		return errProviderUnavailable
	}
	defer func() { p.lastDiscoveryAttempt = time.Now() }()
	if err := p.discover(m.discoveryValues, m.config.PublicURL, m.discoveryTimeout); err != nil {
		slog.Warn("sign-in provider unavailable", "provider", p.logName(), "reason", discoveryFailure(err))
		return errProviderUnavailable
	}
	return nil
}

// discoverAll runs at startup. A provider that is only unreachable may recover
// later, as long as another provider or the emergency sign-in works meanwhile.
// A provider that answers wrongly stops the start.
func (m *Manager) discoverAll(ctx context.Context) error {
	ready, failed := 0, ""
	for _, p := range m.providers {
		err := p.discover(ctx, m.config.PublicURL, m.discoveryTimeout)
		if err == nil {
			ready++
			continue
		}
		// The caller logs this error, so it must not carry the answer.
		reason := discoveryFailure(err)
		if p.Name != "" {
			reason = p.Name + ": " + reason
		}
		if !providerUnavailable(err) {
			return fmt.Errorf("sign-in provider discovery failed: %s", reason)
		}
		if failed == "" {
			failed = reason
		}
		p.lastDiscoveryAttempt = time.Now()
		slog.Warn("sign-in provider unavailable at startup", "provider", p.logName(), "emergency_sign_in", m.config.EmergencyToken != "", "reason", discoveryFailure(err))
	}
	if ready == 0 && m.config.EmergencyToken == "" {
		return fmt.Errorf("sign-in provider discovery failed: %s", failed)
	}
	return nil
}

var chooserPage = template.Must(template.New("provider-chooser").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Sign in · Release Control Plane</title><style>body{font:17px system-ui;max-width:420px;margin:12vh auto;padding:24px;line-height:1.5}a{display:block;margin:12px 0;padding:12px 16px;border:1px solid #767676;border-radius:8px;color:inherit;text-decoration:none}a:hover,a:focus{background:#8882}</style><h1>Sign in</h1>{{range .}}<a href="{{.URL}}">Continue with {{.Label}}</a>{{end}}</html>`))

// chooseProvider lets a person pick one of several providers and keeps the
// page they came for, such as the approval of a device code.
func (m *Manager) chooseProvider(w http.ResponseWriter, returnTo string) {
	type choice struct{ URL, Label string }
	choices := []choice{}
	for _, p := range m.providers {
		choices = append(choices, choice{"/auth/login?" + url.Values{"provider": {p.Name}, "return_to": {returnTo}}.Encode(), p.Label})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = chooserPage.Execute(w, choices)
}
