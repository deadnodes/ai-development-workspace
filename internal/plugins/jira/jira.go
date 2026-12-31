// Package jira connects the optional read-only Jira issue observer to core.
package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"releasecontrol/internal/agentguide"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	provider "releasecontrol/internal/providers/jira"
)

type ReadIssues func(ctx context.Context, reader provider.Reader, productIDs []string, allowed func(st *domain.State, productID string) bool, now time.Time) error

func invalid(field string) error { return fmt.Errorf("%w: invalid %s", domain.ErrValidation, field) }

var envName = regexp.MustCompile(`^(RCP_JIRA_|JIRA_)[A-Za-z0-9_]+$`)

func reference(value string, allowEnv bool) bool {
	if strings.HasPrefix(value, "file:") {
		path := strings.TrimPrefix(value, "file:")
		return (strings.HasPrefix(path, "/") || filepath.IsAbs(path)) && !strings.ContainsAny(path, "\r\n")
	}
	if allowEnv && strings.HasPrefix(value, "env:") {
		return envName.MatchString(strings.TrimPrefix(value, "env:"))
	}
	return false
}

// Config validates a create command without echoing credential or URL values.
func Config(data map[string]any) (string, delivery.Connection, error) {
	var in struct {
		Name     string `json:"name"`
		BaseURL  string `json:"base_url"`
		Kind     string `json:"kind"`
		EmailRef string `json:"email_ref"`
		TokenRef string `json:"token_ref"`
		CARef    string `json:"ca_ref"`
	}
	b, err := json.Marshal(data)
	if err != nil {
		return "", delivery.Connection{}, invalid("data")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil {
		return "", delivery.Connection{}, invalid("data fields")
	}
	if strings.TrimSpace(in.Name) == "" {
		return "", delivery.Connection{}, invalid("name")
	}
	if !reference(in.TokenRef, true) {
		return "", delivery.Connection{}, invalid("token_ref")
	}
	if in.CARef != "" && !reference(in.CARef, false) {
		return "", delivery.Connection{}, invalid("ca_ref")
	}
	if in.Kind == "server" && in.EmailRef != "" {
		return "", delivery.Connection{}, invalid("email_ref")
	}
	if in.Kind == "cloud" {
		if !reference(in.EmailRef, true) {
			return "", delivery.Connection{}, invalid("email_ref")
		}
	}
	if _, err := provider.New(provider.Config{Kind: in.Kind, BaseURL: in.BaseURL, Email: in.EmailRef, TokenRef: in.TokenRef, CARef: in.CARef}); err != nil {
		return "", delivery.Connection{}, fmt.Errorf("%w: %s", domain.ErrValidation, err)
	}
	return strings.TrimSpace(in.Name), delivery.Connection{ProviderKind: "jira", APIURL: strings.TrimRight(in.BaseURL, "/"), JiraKind: in.Kind, EmailRef: in.EmailRef, TokenRef: in.TokenRef, CARef: in.CARef}, nil
}

type connectionClient struct{}

func (connectionClient) TestConnection(ctx context.Context, c delivery.Connection) error {
	client, err := provider.New(provider.Config{Kind: c.JiraKind, BaseURL: c.APIURL, Email: c.EmailRef, TokenRef: c.TokenRef, CARef: c.CARef})
	if err != nil {
		return errors.New("invalid Jira connection")
	}
	return client.Test(ctx)
}

type failure struct {
	config  delivery.Connection
	until   time.Time
	message string
}
type observer struct {
	mu       sync.Mutex
	failures map[string]failure
	now      func() time.Time
	read     ReadIssues
}

func New(read ReadIssues, interval time.Duration) plugin.Plugin {
	return NewWithClock(read, interval, time.Now)
}

// NewWithClock lets tests advance retry time without sleeping.
func NewWithClock(read ReadIssues, interval time.Duration, now func() time.Time) plugin.Plugin {
	if now == nil {
		now = time.Now
	}
	o := &observer{failures: map[string]failure{}, now: now, read: read}
	str := func() map[string]any { return map[string]any{"type": "string"} }
	guide := agentguide.ToolEntry{
		Name: "create_jira_connection", Kind: "execute_action", Area: "delivery",
		Purpose: "Register a read-only Jira connection.", When: "Use one granted Jira connection per Product; an instance administrator creates it.",
		Inputs: []agentguide.Field{{Name: "action", Type: "string", Required: true, Meaning: "create_jira_connection"}, {Name: "data", Type: "object", Required: true, Meaning: "name, HTTPS base_url, kind (cloud or server), token_ref, Cloud email_ref, optional ca_ref"}, {Name: "product_id", Type: "string", Meaning: "Optional initial Product grant"}},
		Output: "Instance Jira connection with an optional Product grant.", Errors: []agentguide.ErrorInfo{{Code: "VALIDATION", Meaning: "Invalid URL, kind, email or secret reference."}},
		Example: `{"action":"create_jira_connection","data":{"name":"Issues","base_url":"https://jira.example.com","kind":"server","token_ref":"file:/run/secrets/jira"}}`,
		Related: []string{"grant_connection"}, Authority: "Reads issue titles and statuses; never writes to Jira.",
	}
	return plugin.Plugin{
		ID: "jira", Title: "Jira", About: "Reads issue titles and statuses.", Page: "plugins/jira.js",
		InUse: func(st *domain.State) bool {
			for _, c := range st.GitHubConnections {
				if c.Config.ProviderKind == "jira" {
					return true
				}
			}
			return false
		},
		Connections: []plugin.ConnectionKind{{Kind: "jira", Title: "Jira", Action: "create_jira_connection", Config: Config, Client: connectionClient{}, Fields: []plugin.Field{{Name: "name", Label: "Name", Required: true}, {Name: "base_url", Label: "Base URL", Required: true, Hint: "HTTPS"}, {Name: "kind", Label: "Kind", Required: true, Hint: "cloud or server"}, {Name: "email_ref", Label: "Email reference", Hint: "Cloud only; env:RCP_JIRA_EMAIL or file:/run/secrets/..."}, {Name: "token_ref", Label: "Token reference", Required: true, Hint: "file:/run/secrets/... or env:RCP_JIRA_..."}, {Name: "ca_ref", Label: "CA reference", Hint: "Optional PEM file"}}}},
		Actions:     []plugin.Action{{Name: "create_jira_connection", Scope: "", Required: []string{"name", "base_url", "kind", "token_ref"}, Properties: map[string]any{"base_url": str(), "kind": str(), "email_ref": str(), "token_ref": str(), "ca_ref": str()}, Guide: guide, MutableCollections: []string{"github_connections"}, AppendCollections: []string{"connection_grants", "events"}}},
		Jobs:        []plugin.Job{{Name: "jira_read", Interval: interval, Timeout: 10 * time.Minute, Run: o.run}},
		Guide:       "The Jira plugin is on. RCP reads titles and statuses of keys in jira_keys for Products with a granted Jira connection. Leave out a title or status you do not know. A value you send stays yours and is not refreshed; to hand one over, send title_source or status_source as \"jira\" without the value. RCP never writes to Jira.",
	}
}

type row struct {
	name     string
	config   delivery.Connection
	products []string
}

func collect(ctx context.Context, host plugin.Host) (map[string]row, []string, error) {
	rows := map[string]row{}
	conflicts := []string{}
	err := host.View(ctx, func(st *domain.State) error {
		if !host.Enabled(st, "jira", "") {
			return nil
		}
		owners := map[string][]string{}
		for _, c := range st.GitHubConnections {
			if c.Config.ProviderKind != "jira" {
				continue
			}
			for _, p := range st.Products {
				if !host.Enabled(st, "jira", p.ID) {
					continue
				}
				if _, e := host.GrantedConnection(st, c.ID, p.ID); e == nil {
					owners[p.ID] = append(owners[p.ID], c.ID)
				}
			}
		}
		for product, ids := range owners {
			if len(ids) < 2 {
				continue
			}
			names := make([]string, 0, len(ids))
			for _, id := range ids {
				for _, c := range st.GitHubConnections {
					if c.ID == id {
						names = append(names, c.Name)
						break
					}
				}
			}
			slices.Sort(names)
			conflicts = append(conflicts, fmt.Sprintf("Product %s has multiple Jira connections: %s; leave one connection granted", product, strings.Join(names, ", ")))
		}
		for _, c := range st.GitHubConnections {
			if c.Config.ProviderKind != "jira" {
				continue
			}
			r := row{name: c.Name, config: c.Config}
			for _, p := range st.Products {
				if len(owners[p.ID]) == 1 && owners[p.ID][0] == c.ID {
					r.products = append(r.products, p.ID)
				}
			}
			slices.Sort(r.products)
			if len(r.products) > 0 {
				rows[c.ID] = r
			}
		}
		return nil
	})
	slices.Sort(conflicts)
	return rows, conflicts, err
}

func (o *observer) run(ctx context.Context, host plugin.Host) error {
	if o.read == nil {
		return nil
	}
	rows, conflicts, err := collect(ctx, host)
	if err != nil {
		return fmt.Errorf("Jira state unavailable: %w", err)
	}
	problems := make([]error, 0, len(conflicts))
	seenConflicts := map[string]bool{}
	for _, c := range conflicts {
		problems = append(problems, errors.New(c))
		seenConflicts[c] = true
	}
	ids := make([]string, 0, len(rows))
	for id := range rows {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		fresh, freshConflicts, e := collect(ctx, host)
		if e != nil {
			problems = append(problems, fmt.Errorf("Jira connection %s: state unavailable: %w", rows[id].name, e))
			continue
		}
		for _, conflict := range freshConflicts {
			if !seenConflicts[conflict] {
				problems = append(problems, errors.New(conflict))
				seenConflicts[conflict] = true
			}
		}
		r, ok := fresh[id]
		if !ok {
			continue
		}
		// A grant added during the pass must not make this pass read a new Product.
		products := []string{}
		for _, product := range r.products {
			if slices.Contains(rows[id].products, product) {
				products = append(products, product)
			}
		}
		if len(products) == 0 {
			continue
		}
		o.mu.Lock()
		prior, failed := o.failures[id]
		if failed && prior.config != r.config {
			delete(o.failures, id)
			failed = false
		}
		if failed && o.now().Before(prior.until) {
			o.mu.Unlock()
			problems = append(problems, fmt.Errorf("Jira connection %s: %s", r.name, prior.message))
			continue
		}
		o.mu.Unlock()
		client, e := provider.New(provider.Config{Kind: r.config.JiraKind, BaseURL: r.config.APIURL, Email: r.config.EmailRef, TokenRef: r.config.TokenRef, CARef: r.config.CARef})
		if e == nil {
			e = o.read(ctx, client, products, func(st *domain.State, product string) bool {
				_, err := host.GrantedConnection(st, id, product)
				return err == nil && host.Enabled(st, "jira", product)
			}, o.now())
		}
		if e != nil {
			msg := e.Error()
			o.mu.Lock()
			o.failures[id] = failure{config: r.config, until: o.now().Add(5 * time.Minute), message: msg}
			o.mu.Unlock()
			problems = append(problems, fmt.Errorf("Jira connection %s: %s", r.name, msg))
		} else {
			o.mu.Lock()
			delete(o.failures, id)
			o.mu.Unlock()
		}
	}
	return errors.Join(problems...)
}
