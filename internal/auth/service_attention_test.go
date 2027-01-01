package auth

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestServiceAgentAttentionCallerAndProductBoundary(t *testing.T) {
	m, now := peopleManager(t, "oidc", 48*time.Hour)
	adminID, memberID, responsibleID := "human/admin-account", "human/member-account", "human/responsible-account"
	privateName := "Person-Secret-Unique"
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Version = 4
		st.Users[adminID] = userRecord{ID: adminID, Name: privateName, Email: "private-unique@example.test", Role: "admin", Products: []string{"p", "q"}, Permissions: []string{"read", "admin"}, LastSignIn: &now}
		st.Users[memberID] = userRecord{ID: memberID, Role: "member", Products: []string{"p", "q"}, Permissions: []string{"read"}, LastSignIn: &now}
		st.Users[responsibleID] = userRecord{ID: responsibleID, Name: "Other-Secret-Unique", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}, DisabledAt: &now, LastSignIn: &now}
		st.Agents["agent/service"] = agentRecord{Info: agent{ID: "agent/service", Name: "Build notifier", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: responsibleID, Service: true, Purpose: "Check builds"}
		st.Agents["agent/admin-key"] = agentRecord{Info: agent{ID: "agent/admin-key", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: adminID}
		st.Agents["agent/member-key"] = agentRecord{Info: agent{ID: "agent/member-key", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: memberID}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	principal := func(id, owner, kind, role string, service bool, products ...string) context.Context {
		return WithPrincipal(context.Background(), Principal{ID: id, Owner: owner, Kind: kind, Role: role, Service: service, Products: products, Permissions: []string{"read"}})
	}
	for _, tc := range []struct {
		name, product string
		ctx           context.Context
		want          bool
	}{
		{"administrator-browser", "p", principal(adminID, adminID, "human", "admin", false, "p", "q"), true},
		{"administrator-personal-agent", "p", principal("agent/admin-key", adminID, "agent", "member", false, "p"), true},
		{"member-browser", "p", principal(memberID, memberID, "human", "member", false, "p"), false},
		{"member-agent", "p", principal("agent/member-key", memberID, "agent", "member", false, "p"), false},
		{"service-agent", "p", principal("agent/service", responsibleID, "agent", "member", true, "p"), false},
		{"other-product", "q", principal(adminID, adminID, "human", "admin", false, "p", "q"), false},
		{"no-common-product", "p", principal(adminID, adminID, "human", "admin", false, "q"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := m.ServiceAgentAttention(tc.ctx, tc.product)
			if err != nil {
				t.Fatal(err)
			}
			if (len(items) == 1) != tc.want {
				t.Fatalf("attention=%v want item=%v", items, tc.want)
			}
			if tc.want {
				if items[0]["reason"] != "SERVICE_AGENT_STOPPED" || items[0]["why"] != "owner_disabled" || items[0]["responsible"] != responsibleID {
					t.Fatalf("wrong stop item: %v", items[0])
				}
				body, _ := json.Marshal(items)
				for _, secret := range []string{privateName, "private-unique@example.test", "Other-Secret-Unique"} {
					if strings.Contains(string(body), secret) {
						t.Fatalf("person profile leaked in attention: %s", body)
					}
				}
			}
		})
	}
	const linkedAdminPerson = "human/12345678"
	updatePerson(t, m, func(st *authState) {
		st.Users[linkedAdminPerson] = userRecord{ID: linkedAdminPerson, Role: "member", Products: []string{"p"}, Permissions: []string{"read"}}
		st.Links[adminID] = linkRecord{Person: linkedAdminPerson}
	})
	linkedAgent := principal("agent/admin-key", linkedAdminPerson, "agent", "member", false, "p")
	if items, err := m.ServiceAgentAttention(linkedAgent, "p"); err != nil || len(items) != 1 {
		t.Fatalf("linked administrator's personal agent lost attention: %v %v", items, err)
	}
	updatePerson(t, m, func(st *authState) { u := st.Users[adminID]; u.Role = "member"; st.Users[adminID] = u })
	for _, ctx := range []context.Context{principal(adminID, adminID, "human", "admin", false, "p"), principal("agent/admin-key", adminID, "agent", "member", false, "p")} {
		items, err := m.ServiceAgentAttention(ctx, "p")
		if err != nil || len(items) != 0 {
			t.Fatalf("stale administrator got attention: %v %v", items, err)
		}
	}
}

func TestServiceAgentAttentionUpcomingDeadline(t *testing.T) {
	m, now := peopleManager(t, "oidc", 48*time.Hour)
	last := now.Add(-42 * time.Hour)
	if err := m.store.update(context.Background(), func(st *authState) error {
		st.Version = 4
		st.Users["human/admin-account"] = userRecord{ID: "human/admin-account", Role: "admin", Products: []string{"p"}, Permissions: []string{"read", "admin"}, LastSignIn: &now}
		st.Users["human/responsible-account"] = userRecord{ID: "human/responsible-account", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}, LastSignIn: &last}
		st.Agents["agent/service"] = agentRecord{Info: agent{ID: "agent/service", Name: "Night build", Products: []string{"p"}, Permissions: []string{"read"}}, Owner: "human/responsible-account", Service: true, Purpose: "Check builds"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx := WithPrincipal(context.Background(), Principal{ID: "human/admin-account", Owner: "human/admin-account", Kind: "human", Role: "admin", Products: []string{"p"}, Permissions: []string{"read", "admin"}})
	items, err := m.ServiceAgentAttention(ctx, "p")
	if err != nil || len(items) != 1 || items[0]["reason"] != "SERVICE_AGENT_STOPS_SOON" || items[0]["why"] != "owner_sign_in_required" || items[0]["stops_at"] == nil {
		t.Fatalf("upcoming stop attention: %v %v", items, err)
	}
	// The page prints only this sentence, so it must carry everything.
	for _, want := range []string{"Night build", "Check builds", "human/responsible-account", "must sign in", last.Add(48 * time.Hour).UTC().Format("2006-01-02 15:04 UTC")} {
		if !strings.Contains(items[0]["detail"].(string), want) {
			t.Fatalf("detail lacks %q: %s", want, items[0]["detail"])
		}
	}
	updatePerson(t, m, func(st *authState) {
		u := st.Users["human/responsible-account"]
		u.LastSignIn = &now
		st.Users[u.ID] = u
	})
	items, err = m.ServiceAgentAttention(ctx, "p")
	if err != nil || len(items) != 0 {
		t.Fatalf("recent sign-in did not clear warning: %v %v", items, err)
	}
}

func TestStoppedAtFollowsReason(t *testing.T) {
	m, now := peopleManager(t, "oidc", 48*time.Hour)
	disabled, noAccess := now.Add(-time.Hour), now.Add(-2*time.Hour)
	u := userRecord{DisabledAt: &disabled, NoAccessAt: &noAccess, LastSignIn: &now}
	for reason, want := range map[string]time.Time{"owner_disabled": disabled, "owner_no_access": noAccess, "owner_sign_in_required": now.Add(48 * time.Hour)} {
		if got := m.stoppedAt(u, reason); got == nil || !got.Equal(want) {
			t.Fatalf("%s: %v, want %v", reason, got, want)
		}
	}
	for _, reason := range []string{"active", "revoked"} {
		if got := m.stoppedAt(u, reason); got != nil {
			t.Fatalf("%s: %v", reason, got)
		}
	}
}
