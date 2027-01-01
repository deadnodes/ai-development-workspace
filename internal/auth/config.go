// Package auth provides an isolated, encrypted authentication boundary. Auth
// records are deliberately absent from domain.State and its backup/export APIs.
package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"releasecontrol/internal/sqlitefile"
)

var ErrForbidden = errors.New("forbidden")

const EmergencyAdminID = "human/emergency-admin"

func IsEmergencySession(p Principal) bool { return p.Kind == "human" && p.ID == EmergencyAdminID }

type Principal struct {
	ID                 string              `json:"id"`
	Owner              string              `json:"owner"`
	Kind               string              `json:"kind"`
	Service            bool                `json:"service,omitempty"`
	Role               string              `json:"role"`
	Products           []string            `json:"products"`
	Permissions        []string            `json:"permissions"`
	FormerIDs          []string            `json:"-"`
	AgentAccessWarning *AgentAccessWarning `json:"-"`
}
type AgentAccessWarning struct {
	StopsAt   time.Time `json:"stops_at"`
	Owner     string    `json:"owner"`
	SignInURL string    `json:"sign_in_url"`
	Message   string    `json:"message"`
}
type principalKey struct{}
type localAdminKey struct{}

func WithLocalAdmin(ctx context.Context) context.Context {
	return context.WithValue(ctx, localAdminKey{}, true)
}

func IsLocalAdmin(ctx context.Context) bool {
	_, authenticated := FromContext(ctx)
	return !authenticated && ctx.Value(localAdminKey{}) == true
}

func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

type Config struct {
	Mode, PublicURL, IssuerURL, ClientID, ClientSecret string
	RolesClaim                                         string
	AllowedRoles, AdminRoles, Products, Scopes         []string
	EncryptionKey                                      []byte
	DatabaseURL, FilePath, BootstrapToken              string
	EmergencyToken                                     string `json:"-"`
	SessionTTL                                         time.Duration
	OwnerMaxIdle                                       *time.Duration
}

func (c Config) String() string       { return "auth.Config{mode=" + c.Mode + "}" }
func (c Config) GoString() string     { return c.String() }
func (c Config) LogValue() slog.Value { return slog.StringValue(c.String()) }

func ConfigFromEnv() (Config, error) {
	return ConfigFromEnvForData(os.Getenv("RCP_DATA_PATH"))
}

func ConfigFromEnvForData(domainPath string) (Config, error) {
	c := Config{Mode: os.Getenv("RCP_AUTH_MODE"), PublicURL: os.Getenv("RCP_PUBLIC_URL"), IssuerURL: os.Getenv("RCP_OIDC_ISSUER_URL"), ClientID: os.Getenv("RCP_OIDC_CLIENT_ID"), ClientSecret: os.Getenv("RCP_OIDC_CLIENT_SECRET"), RolesClaim: os.Getenv("RCP_OIDC_ROLES_CLAIM"), AllowedRoles: csv(os.Getenv("RCP_OIDC_ALLOWED_ROLES")), AdminRoles: csv(os.Getenv("RCP_OIDC_ADMIN_ROLES")), Products: csv(os.Getenv("RCP_AUTH_PRODUCTS")), DatabaseURL: os.Getenv("DATABASE_URL"), FilePath: os.Getenv("RCP_AUTH_FILE"), BootstrapToken: os.Getenv("RCP_AUTH_BOOTSTRAP_TOKEN"), EmergencyToken: os.Getenv("RCP_AUTH_EMERGENCY_TOKEN"), SessionTTL: 8 * time.Hour}
	if raw, set := os.LookupEnv("RCP_OIDC_SCOPES"); set {
		if c.Mode == "builtin" {
			return c, errors.New("RCP_OIDC_* variables are not allowed in builtin mode")
		}
		c.Scopes = strings.Fields(raw)
		badSeparator := false
		for _, r := range raw {
			if unicode.IsSpace(r) && r != ' ' {
				badSeparator = true
			}
		}
		if badSeparator || len(c.Scopes) == 0 {
			return c, errors.New("RCP_OIDC_SCOPES must be space-separated printable scopes containing openid")
		}
	}
	if c.Mode == "" {
		c.Mode = "local"
		if c.IssuerURL != "" || c.ClientID != "" || c.PublicURL != "" {
			return c, errors.New("RCP_AUTH_MODE=oidc must be explicit when OIDC/public URL is configured")
		}
	}
	if key := os.Getenv("RCP_AUTH_ENCRYPTION_KEY"); key != "" {
		var err error
		c.EncryptionKey, err = base64.StdEncoding.DecodeString(key)
		if err != nil {
			return c, errors.New("RCP_AUTH_ENCRYPTION_KEY must be base64")
		}
	}
	if c.RolesClaim == "" {
		c.RolesClaim = "realm_access.roles"
	}
	if len(c.Products) == 0 {
		c.Products = []string{"*"}
	}
	if value := os.Getenv("RCP_AUTH_SESSION_TTL"); value != "" {
		var err error
		c.SessionTTL, err = time.ParseDuration(value)
		if err != nil {
			return c, fmt.Errorf("RCP_AUTH_SESSION_TTL: %w", err)
		}
	}
	if value := os.Getenv("RCP_AUTH_OWNER_MAX_IDLE"); value != "" {
		v, err := time.ParseDuration(value)
		if err != nil {
			return c, errors.New("RCP_AUTH_OWNER_MAX_IDLE must be a Go duration")
		}
		c.OwnerMaxIdle = &v
	}
	if (c.Mode == "oidc" || c.Mode == "builtin") && c.DatabaseURL == "" && c.FilePath != "" {
		if domainPath == "" {
			var err error
			domainPath, err = sqlitefile.DefaultPath()
			if err != nil {
				return c, err
			}
		}
		privateAbs, err := filepath.Abs(c.FilePath)
		if err != nil {
			return c, err
		}
		domainAbs, err := filepath.Abs(domainPath)
		if err != nil {
			return c, err
		}
		privateInfo, privateErr := os.Stat(privateAbs)
		domainInfo, domainErr := os.Stat(domainAbs)
		if privateAbs == domainAbs || (privateErr == nil && domainErr == nil && os.SameFile(privateInfo, domainInfo)) {
			return c, errors.New("RCP_AUTH_FILE must differ from RCP_DATA_PATH")
		}
	}
	return c, c.validate()
}
func csv(s string) []string {
	var r []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			r = append(r, v)
		}
	}
	return r
}
func (c Config) validate() error {
	if c.EmergencyToken != "" {
		if c.Mode != "oidc" {
			return errors.New("RCP_AUTH_EMERGENCY_TOKEN requires oidc mode")
		}
		if len(c.EmergencyToken) < 32 {
			return errors.New("RCP_AUTH_EMERGENCY_TOKEN must contain at least 32 random characters")
		}
		if equal(hash(c.EmergencyToken), hash(c.BootstrapToken)) || equal(hash(c.EmergencyToken), hash(c.ClientSecret)) {
			return errors.New("RCP_AUTH_EMERGENCY_TOKEN must differ from other credentials")
		}
	}
	if len(c.Scopes) != 0 {
		seen := map[string]bool{}
		for _, scope := range c.Scopes {
			if scope == "" || seen[scope] {
				return errors.New("RCP_OIDC_SCOPES contains an empty or duplicate scope")
			}
			for _, ch := range scope {
				if ch < '!' || ch > '~' || ch == '"' || ch == '\'' || ch == '\\' {
					return errors.New("RCP_OIDC_SCOPES contains an invalid scope")
				}
			}
			seen[scope] = true
		}
		if !seen["openid"] {
			return errors.New("RCP_OIDC_SCOPES requires openid")
		}
	}
	if c.Mode != "oidc" && c.OwnerMaxIdle != nil {
		return errors.New("RCP_AUTH_OWNER_MAX_IDLE is only allowed in oidc mode")
	}
	if c.Mode == "oidc" && c.OwnerMaxIdle != nil && *c.OwnerMaxIdle != 0 && (*c.OwnerMaxIdle < 24*time.Hour || *c.OwnerMaxIdle > 8760*time.Hour) {
		return errors.New("RCP_AUTH_OWNER_MAX_IDLE must be 0 or between 24h and 8760h")
	}
	if c.Mode == "local" {
		return nil
	}
	if c.Mode != "oidc" && c.Mode != "builtin" {
		return errors.New("RCP_AUTH_MODE must be local, oidc or builtin")
	}
	urls := map[string]string{"RCP_PUBLIC_URL": c.PublicURL}
	if c.Mode == "oidc" {
		urls["RCP_OIDC_ISSUER_URL"] = c.IssuerURL
	}
	for name, raw := range urls {
		u, e := url.Parse(raw)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("%s must be an absolute HTTPS URL without credentials/query/fragment", name)
		}
		if name == "RCP_PUBLIC_URL" && u.Path != "" && u.Path != "/" {
			return errors.New("RCP_PUBLIC_URL must use the origin root")
		}
	}
	if c.Mode == "builtin" {
		if c.IssuerURL != "" || c.ClientID != "" || c.ClientSecret != "" || len(c.Scopes) != 0 || os.Getenv("RCP_OIDC_ROLES_CLAIM") != "" || os.Getenv("RCP_OIDC_ALLOWED_ROLES") != "" || os.Getenv("RCP_OIDC_ADMIN_ROLES") != "" {
			return errors.New("RCP_OIDC_* variables are not allowed in builtin mode")
		}
		if len(c.EncryptionKey) != 32 || len(c.BootstrapToken) < 32 || (c.DatabaseURL == "" && c.FilePath == "") {
			return errors.New("builtin mode requires a 32-byte encryption key, bootstrap token (at least 32 characters), and DATABASE_URL or RCP_AUTH_FILE")
		}
		if c.SessionTTL < time.Minute || c.SessionTTL > 24*time.Hour {
			return errors.New("auth session TTL must be between 1m and 24h")
		}
		return nil
	}
	if c.ClientID == "" || len(c.EncryptionKey) != 32 || (len(c.AllowedRoles) == 0 && len(c.AdminRoles) == 0) {
		return errors.New("OIDC mode requires client ID, 32-byte encryption key and allowed/admin roles")
	}
	if c.DatabaseURL == "" && c.FilePath == "" {
		return errors.New("OIDC mode requires DATABASE_URL or a separate RCP_AUTH_FILE")
	}
	if c.SessionTTL < time.Minute || c.SessionTTL > 24*time.Hour {
		return errors.New("auth session TTL must be between 1m and 24h")
	}
	if c.BootstrapToken != "" && len(c.BootstrapToken) < 32 {
		return errors.New("bootstrap token must contain at least 32 random characters")
	}
	return nil
}
