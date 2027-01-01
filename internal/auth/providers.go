package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const googleIssuer = "https://accounts.google.com"

var (
	providerName  = regexp.MustCompile(`^[a-z][a-z0-9]{0,31}$`)
	entraTenantID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	// Labels of the kinds with a preset. Any other provider is kind "oidc".
	kindLabels = map[string]string{"entra": "Microsoft Entra ID", "keycloak": "Keycloak", "google": "Google"}
)

// ProviderConfig is one sign-in provider. Kind "google" admits people by
// verified address or Workspace domain, because Google sends no roles. Every
// other kind admits them by roles only.
type ProviderConfig struct {
	Name, Kind, Label                          string
	IssuerURL, ClientID                        string
	ClientSecret                               string `json:"-"`
	RolesClaim                                 string
	AllowedRoles, AdminRoles, Scopes           []string
	AllowedDomains, AllowedEmails, AdminEmails []string
}

func (p ProviderConfig) String() string   { return "auth.ProviderConfig{name=" + p.Name + "}" }
func (p ProviderConfig) GoString() string { return p.String() }

// env names the variable an operator sets for this provider.
func (p ProviderConfig) env(field string) string {
	if p.Name == "" {
		return "RCP_OIDC_" + field
	}
	return "RCP_OIDC_" + strings.ToUpper(p.Name) + "_" + field
}

// logName never reaches a person's page.
func (p ProviderConfig) logName() string {
	if p.Name == "" {
		return "default"
	}
	return p.Name
}

// callbackPath is distinct for each named provider, so an answer of one
// provider cannot be taken for an answer of another.
func (p ProviderConfig) callbackPath() string {
	if p.Name == "" {
		return callbackPath
	}
	return callbackPath + "/" + p.Name
}

// providers returns the configured list, or the single RCP_OIDC_* provider.
func (c Config) providers() []ProviderConfig {
	if len(c.Providers) != 0 {
		return c.Providers
	}
	return []ProviderConfig{{Kind: "oidc", IssuerURL: c.IssuerURL, ClientID: c.ClientID, ClientSecret: c.ClientSecret, RolesClaim: c.RolesClaim, AllowedRoles: c.AllowedRoles, AdminRoles: c.AdminRoles, Scopes: c.Scopes}}
}

func parseScopes(name, raw string) ([]string, error) {
	scopes := strings.Fields(raw)
	if len(scopes) == 0 || strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) && r != ' ' }) {
		return nil, fmt.Errorf("%s must be space-separated printable scopes containing openid", name)
	}
	return scopes, nil
}

func validateScopes(name string, scopes []string) error {
	if len(scopes) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, scope := range scopes {
		if scope == "" || seen[scope] {
			return fmt.Errorf("%s contains an empty or duplicate scope", name)
		}
		for _, ch := range scope {
			if ch < '!' || ch > '~' || ch == '"' || ch == '\'' || ch == '\\' {
				return fmt.Errorf("%s contains an invalid scope", name)
			}
		}
		seen[scope] = true
	}
	if !seen["openid"] {
		return fmt.Errorf("%s requires openid", name)
	}
	return nil
}

// providersFromEnv reads RCP_OIDC_PROVIDERS and the variables of each name. A
// variable that nothing reads is refused: a typing error in an admission rule
// must not pass unnoticed.
func providersFromEnv(names []string) ([]ProviderConfig, error) {
	read := map[string]bool{"RCP_OIDC_PROVIDERS": true}
	var out []ProviderConfig
	for _, name := range names {
		if !providerName.MatchString(name) {
			return nil, errors.New("RCP_OIDC_PROVIDERS names must be lowercase letters and digits, starting with a letter")
		}
		p := ProviderConfig{Name: name}
		get := func(field string) string {
			key := p.env(field)
			read[key] = true
			return strings.TrimSpace(os.Getenv(key))
		}
		p.Kind = get("KIND")
		if p.Kind == "" {
			p.Kind = "oidc"
			if kindLabels[name] != "" {
				p.Kind = name
			}
		}
		if p.Label = get("LABEL"); p.Label == "" {
			if p.Label = kindLabels[p.Kind]; p.Label == "" {
				p.Label = name
			}
		}
		p.ClientID, p.ClientSecret = get("CLIENT_ID"), get("CLIENT_SECRET")
		switch p.Kind {
		case "google":
			p.IssuerURL = googleIssuer
			p.AllowedDomains = csv(strings.ToLower(get("ALLOWED_DOMAINS")))
			p.AllowedEmails = csv(strings.ToLower(get("ALLOWED_EMAILS")))
			p.AdminEmails = csv(strings.ToLower(get("ADMIN_EMAILS")))
		case "entra":
			tenant := get("TENANT_ID")
			if !entraTenantID.MatchString(tenant) {
				return nil, fmt.Errorf("%s must be the directory (tenant) ID of one organization, not a domain name, common or organizations", p.env("TENANT_ID"))
			}
			p.IssuerURL = "https://login.microsoftonline.com/" + strings.ToLower(tenant) + "/v2.0"
			p.RolesClaim = "roles"
		case "keycloak", "oidc":
			p.IssuerURL = get("ISSUER_URL")
			p.RolesClaim = "realm_access.roles"
		default:
			return nil, fmt.Errorf("%s must be entra, keycloak, google or oidc", p.env("KIND"))
		}
		if p.Kind != "google" {
			if claim := get("ROLES_CLAIM"); claim != "" {
				p.RolesClaim = claim
			}
			p.AllowedRoles, p.AdminRoles = csv(get("ALLOWED_ROLES")), csv(get("ADMIN_ROLES"))
		}
		get("SCOPES")
		if raw := os.Getenv(p.env("SCOPES")); raw != "" {
			var err error
			if p.Scopes, err = parseScopes(p.env("SCOPES"), raw); err != nil {
				return nil, err
			}
		}
		out = append(out, p)
	}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "RCP_OIDC_") && value != "" && !read[key] {
			return nil, fmt.Errorf("%s is not used with this RCP_OIDC_PROVIDERS list; check the provider name, its kind and the spelling", key)
		}
	}
	return out, nil
}

// validateNamed checks what only a listed provider has.
func (c Config) validateNamed() error {
	if len(c.Providers) == 0 {
		return nil
	}
	if c.IssuerURL != "" || c.ClientID != "" || c.ClientSecret != "" || len(c.AllowedRoles)+len(c.AdminRoles)+len(c.Scopes) != 0 {
		return errors.New("use either RCP_OIDC_PROVIDERS or the single provider variables, not both")
	}
	names, issuers, labels := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range c.Providers {
		if !providerName.MatchString(p.Name) || names[p.Name] {
			return errors.New("RCP_OIDC_PROVIDERS contains an invalid or duplicate name")
		}
		// A person is issuer plus subject, so two sets of rules for one issuer
		// would overwrite each other at every sign-in.
		if issuers[p.IssuerURL] {
			return fmt.Errorf("sign-in provider %s repeats the issuer of another provider", p.Name)
		}
		if labels[p.Label] {
			return fmt.Errorf("%s must differ from the label of another provider", p.env("LABEL"))
		}
		names[p.Name], issuers[p.IssuerURL], labels[p.Label] = true, true, true
		if (p.Kind == "google" || p.Kind == "entra") && p.ClientSecret == "" {
			return fmt.Errorf("%s is required", p.env("CLIENT_SECRET"))
		}
	}
	return nil
}

func (p ProviderConfig) validate() error {
	if err := validateScopes(p.env("SCOPES"), p.Scopes); err != nil {
		return err
	}
	if p.Kind != "google" {
		if len(p.AllowedDomains)+len(p.AllowedEmails)+len(p.AdminEmails) != 0 {
			return fmt.Errorf("sign-in provider %s admits people by roles only", p.logName())
		}
		if p.ClientID == "" || len(p.AllowedRoles)+len(p.AdminRoles) == 0 {
			return fmt.Errorf("OIDC mode requires %s and allowed/admin roles", p.env("CLIENT_ID"))
		}
		return nil
	}
	if len(p.AllowedRoles)+len(p.AdminRoles) != 0 {
		return errors.New("Google sends no roles; use allowed domains or emails")
	}
	if p.ClientID == "" || len(p.AllowedDomains)+len(p.AllowedEmails)+len(p.AdminEmails) == 0 {
		return fmt.Errorf("Google sign-in requires %s and at least one of %s, %s, %s", p.env("CLIENT_ID"), p.env("ALLOWED_DOMAINS"), p.env("ALLOWED_EMAILS"), p.env("ADMIN_EMAILS"))
	}
	if len(p.Scopes) != 0 && !slices.Contains(p.Scopes, "email") {
		return fmt.Errorf("%s requires email for Google", p.env("SCOPES"))
	}
	for _, domain := range p.AllowedDomains {
		if strings.ContainsAny(domain, "@*/: ") || !strings.Contains(domain, ".") {
			return fmt.Errorf("%s must list plain domain names", p.env("ALLOWED_DOMAINS"))
		}
		if domain == "gmail.com" || domain == "googlemail.com" {
			return fmt.Errorf("%s cannot admit all of Gmail; list the addresses in %s", p.env("ALLOWED_DOMAINS"), p.env("ALLOWED_EMAILS"))
		}
	}
	for _, email := range slices.Concat(p.AllowedEmails, p.AdminEmails) {
		if local, domain, ok := strings.Cut(email, "@"); !ok || local == "" || !strings.Contains(domain, ".") || strings.ContainsAny(email, "* ") || strings.Contains(domain, "@") {
			return fmt.Errorf("%s and %s must list full addresses", p.env("ALLOWED_EMAILS"), p.env("ADMIN_EMAILS"))
		}
	}
	return nil
}

// admit decides from the verified ID token alone.
func (p ProviderConfig) admit(claims map[string]any) (allowed, admin bool) {
	if p.Kind != "google" {
		roles := claimStrings(claims, p.RolesClaim)
		admin = intersects(roles, p.AdminRoles)
		return admin || intersects(roles, p.AllowedRoles), admin
	}
	domain, _ := claims["hd"].(string)
	domain = strings.ToLower(domain)
	email, _ := claims["email"].(string)
	email = strings.ToLower(email)
	// Google vouches for an address only in Gmail or in a Workspace domain. Any
	// other address may have changed hands since it was verified.
	if verified, _ := claims["email_verified"].(bool); !verified || domain == "" && !strings.HasSuffix(email, "@gmail.com") {
		email = ""
	}
	admin = email != "" && slices.Contains(p.AdminEmails, email)
	return admin || email != "" && slices.Contains(p.AllowedEmails, email) || domain != "" && slices.Contains(p.AllowedDomains, domain), admin
}

// identityProvider is a configured provider with its discovered endpoints.
type identityProvider struct {
	ProviderConfig
	mu                   sync.RWMutex
	oauth                oauth2.Config
	verifier             *oidc.IDTokenVerifier
	provider             *oidc.Provider
	discoveryMu          sync.Mutex
	lastDiscoveryAttempt time.Time
}

func (p *identityProvider) snapshot() (oauth2.Config, *oidc.IDTokenVerifier, *oidc.Provider) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.oauth, p.verifier, p.provider
}

func (p *identityProvider) discover(ctx context.Context, publicURL string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	provider, err := oidc.NewProvider(ctx, p.IssuerURL)
	if err != nil {
		return err
	}
	var metadata struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if provider.Claims(&metadata) != nil || !validProviderEndpoint(provider.Endpoint().AuthURL) || !validProviderEndpoint(provider.Endpoint().TokenURL) || !validProviderEndpoint(metadata.JWKSURL) {
		return errProviderConfiguration
	}
	scopes := p.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	oauth := oauth2.Config{ClientID: p.ClientID, ClientSecret: p.ClientSecret, Endpoint: provider.Endpoint(), RedirectURL: publicURL + p.callbackPath(), Scopes: scopes}
	p.mu.Lock()
	p.verifier = provider.Verifier(&oidc.Config{ClientID: p.ClientID})
	p.provider = provider
	p.oauth = oauth
	p.mu.Unlock()
	return nil
}

func (m *Manager) providerByName(name string) *identityProvider {
	for _, p := range m.providers {
		if p.Name == name {
			return p
		}
	}
	return nil
}
