package jira

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	provider "releasecontrol/internal/providers/jira"
)

type host struct{ state domain.State }

type failingHost struct {
	*host
	err error
}

func (h *failingHost) View(context.Context, func(*domain.State) error) error { return h.err }

func (h *host) View(_ context.Context, fn func(*domain.State) error) error { return fn(&h.state) }
func (h *host) UpdateScoped(_ context.Context, _ domain.StateMutationScope, fn func(*domain.State) error) error {
	return fn(&h.state)
}
func (h *host) Enabled(st *domain.State, _, product string) bool {
	return plugin.List{New(nil, 0)}.On(st, New(nil, 0), product)
}
func (h *host) GrantedConnection(st *domain.State, id, product string) (*domain.GitHubConnection, error) {
	for i := range st.GitHubConnections {
		c := &st.GitHubConnections[i]
		if c.ID != id {
			continue
		}
		for _, g := range st.ConnectionGrants {
			if g.ConnectionID == id && g.ProductID == product {
				return c, nil
			}
		}
		return nil, errors.New("not granted")
	}
	return nil, errors.New("missing")
}
func (*host) Repository(*domain.State, string, string) bool { return false }

func fixture() *host {
	h := &host{state: domain.EmptyState()}
	h.state.Products = []domain.Product{{Meta: domain.Meta{ID: "p1"}}, {Meta: domain.Meta{ID: "p2"}}, {Meta: domain.Meta{ID: "p3"}}}
	for _, id := range []string{"a", "b"} {
		h.state.GitHubConnections = append(h.state.GitHubConnections, domain.GitHubConnection{Meta: domain.Meta{ID: id}, Name: id, Config: delivery.Connection{ProviderKind: "jira", APIURL: "https://jira.example.com", JiraKind: "server", TokenRef: "env:RCP_JIRA_TEST"}})
	}
	h.state.ConnectionGrants = []domain.ConnectionGrant{{Meta: domain.Meta{ProductID: "p1"}, ConnectionID: "a"}, {Meta: domain.Meta{ProductID: "p2"}, ConnectionID: "b"}}
	return h
}

func TestConfigValidation(t *testing.T) {
	base := map[string]any{"name": "Issues", "base_url": "https://jira.example.com/", "kind": "cloud", "email_ref": "env:RCP_JIRA_EMAIL", "token_ref": "env:RCP_JIRA_TOKEN"}
	name, c, e := Config(base)
	if e != nil || name != "Issues" || c.JiraKind != "cloud" || c.EmailRef != "env:RCP_JIRA_EMAIL" || c.APIURL != "https://jira.example.com" {
		t.Fatalf("%q %+v %v", name, c, e)
	}
	for _, tc := range []struct {
		field string
		value any
	}{
		{"name", ""}, {"base_url", "http://secret.example.com"}, {"kind", "unknown-secret"}, {"email_ref", "secret-email"}, {"token_ref", "env:SECRET_TOKEN"}, {"ca_ref", "file:relative-secret"},
		{"token_ref", "env:RCP_JIRA_"}, {"token_ref", "file:relative-secret"},
	} {
		data := map[string]any{}
		for k, v := range base {
			data[k] = v
		}
		data[tc.field] = tc.value
		if tc.field == "ca_ref" {
			data[tc.field] = tc.value
		}
		_, _, err := Config(data)
		message := strings.ToLower(err.Error())
		if !errors.Is(err, domain.ErrValidation) || !(strings.Contains(message, tc.field) || strings.Contains(message, strings.ReplaceAll(tc.field, "_", " "))) || strings.Contains(message, "secret") {
			t.Fatalf("%s: %v", tc.field, err)
		}
	}
	server := map[string]any{"name": "Server", "base_url": "https://jira.example.com", "kind": "server", "token_ref": "file:/run/secrets/jira"}
	if _, c, e := Config(server); e != nil || c.EmailRef != "" {
		t.Fatalf("server: %+v %v", c, e)
	}
	server["email_ref"], server["ca_ref"] = "", ""
	if _, _, e := Config(server); e != nil {
		t.Fatalf("server empty optional fields: %v", e)
	}
	server["email_ref"] = "env:RCP_JIRA_EMAIL"
	if _, _, e := Config(server); e == nil || !strings.Contains(e.Error(), "email_ref") {
		t.Fatalf("server email: %v", e)
	}
}

func TestJobScopesConflictsAndSwitches(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := fixture()
	calls := []string{}
	p := NewWithClock(func(_ context.Context, _ provider.Reader, products []string, _ func(*domain.State, string) bool, _ time.Time) error {
		calls = append(calls, strings.Join(products, ","))
		if len(calls) == 1 {
			h.state.PluginChoices = append(h.state.PluginChoices, domain.PluginChoice{Meta: domain.Meta{ProductID: "p2"}, PluginID: "jira", Enabled: false})
		}
		return nil
	}, 0, func() time.Time { return now })
	if e := p.Jobs[0].Run(context.Background(), h); e != nil || len(calls) != 1 || calls[0] != "p1" {
		t.Fatalf("switch during pass: %v %v", calls, e)
	}
	h.state.PluginChoices = nil
	h.state.ConnectionGrants = append(h.state.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ProductID: "p1"}, ConnectionID: "b"})
	calls = nil
	if e := p.Jobs[0].Run(context.Background(), h); e == nil || !strings.Contains(e.Error(), "a, b") || len(calls) != 1 || calls[0] != "p2" {
		t.Fatalf("conflict: %v %v", calls, e)
	}
	h.state.PluginChoices = []domain.PluginChoice{{PluginID: "jira", Enabled: false}}
	calls = nil
	if e := p.Jobs[0].Run(context.Background(), h); e != nil || len(calls) != 0 {
		t.Fatalf("installation off: %v %v", calls, e)
	}
	h.state.PluginChoices = nil
	h.state.GitHubConnections = nil
	calls = nil
	if e := p.Jobs[0].Run(context.Background(), h); e != nil || len(calls) != 0 {
		t.Fatalf("no connection: %v %v", calls, e)
	}
	h = fixture()
	h.state.ConnectionGrants = nil
	if e := p.Jobs[0].Run(context.Background(), h); e != nil || len(calls) != 0 {
		t.Fatalf("no grant: %v %v", calls, e)
	}
}

func TestFailurePauseKeepsErrorAndOtherConnectionRuns(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := fixture()
	counts := map[string]int{}
	p := NewWithClock(func(_ context.Context, _ provider.Reader, products []string, _ func(*domain.State, string) bool, _ time.Time) error {
		id := products[0]
		counts[id]++
		if id == "p1" {
			return errors.New("Jira refused credentials")
		}
		return nil
	}, 0, func() time.Time { return now })
	for range 2 {
		e := p.Jobs[0].Run(context.Background(), h)
		if e == nil || !strings.Contains(e.Error(), "connection a: Jira refused credentials") {
			t.Fatalf("error: %v", e)
		}
	}
	if counts["p1"] != 1 || counts["p2"] != 2 {
		t.Fatal(counts)
	}
	h.state.GitHubConnections[0].Config.APIURL = "https://new.example.com"
	_ = p.Jobs[0].Run(context.Background(), h)
	if counts["p1"] != 2 {
		t.Fatal(counts)
	}
	now = now.Add(5 * time.Minute)
	_ = p.Jobs[0].Run(context.Background(), h)
	if counts["p1"] != 3 {
		t.Fatal(counts)
	}
}

func TestJiraStateErrorWrapsCause(t *testing.T) {
	cause := errors.New("store unavailable")
	p := New(func(context.Context, provider.Reader, []string, func(*domain.State, string) bool, time.Time) error {
		return nil
	}, 0)
	if err := p.Jobs[0].Run(context.Background(), &failingHost{host: fixture(), err: cause}); !errors.Is(err, cause) || !strings.Contains(err.Error(), "Jira state unavailable") {
		t.Fatalf("state error: %v", err)
	}
}
