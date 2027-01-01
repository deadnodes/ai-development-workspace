package application

import (
	"context"
	"errors"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

func userCtx(id, kind, owner, role string) context.Context {
	return auth.WithPrincipal(context.Background(), auth.Principal{ID: id, Kind: kind, Owner: owner, Role: role, Products: []string{"*"}, Permissions: []string{"read", "write", "deploy", "admin"}})
}

func TestLocalSharedProductCanBeClaimedAfterEnablingOIDC(t *testing.T) {
	for _, owner := range []string{"", "local"} {
		store := &memoryStore{domain.EmptyState()}
		local := NewStandalone(store)
		product, err := local.InitializeWorkspaceProduct(auth.WithLocalAdmin(context.Background()), "Local project")
		if err != nil || product.ID == "" || product.Owner != "" || product.Visibility != "shared" {
			t.Fatalf("new local shared product has unexpected owner or visibility: %+v (%v)", product, err)
		}
		store.state.Products[0].Owner = owner
		server := New(store)
		alice := userCtx("oidc-alice", "human", "", "admin")
		claim := domain.Command{Action: "adopt_product_ownership", ProductID: product.ID}
		if _, err := server.Execute(alice, claim); err != nil || store.state.Products[0].Owner != "oidc-alice" {
			t.Fatalf("could not claim shared product with owner %q: %v", owner, err)
		}
		if _, err := server.Execute(userCtx("oidc-bob", "human", "", "admin"), claim); !errors.Is(err, auth.ErrForbidden) {
			t.Fatalf("claimed product could be taken by another user: %v", err)
		}
		if _, err := server.Execute(alice, domain.Command{Action: "add_product_member", ProductID: product.ID, Data: map[string]any{"user_id": "oidc-bob"}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrivateProductStateAndCommandScope(t *testing.T) {
	m := &memoryStore{domain.EmptyState()}
	s := New(m)
	owner := userCtx("alice", "human", "", "member")
	if _, err := s.Execute(owner, domain.Command{Action: "create_product", ID: "private-p", Data: map[string]any{"name": "Private", "visibility": "private"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(owner, domain.Command{Action: "create_feature", ID: "private-f", ProductID: "private-p", Data: map[string]any{"title": "Secret Feature", "goal": "secret"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(owner, domain.Command{Action: "create_product", ID: "shared-p", Data: map[string]any{"name": "Shared"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(owner, domain.Command{Action: "add_product_member", ProductID: "private-p", Data: map[string]any{"user_id": "bob"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		see  bool
	}{{"owner", owner, true}, {"member", userCtx("bob", "human", "", "member"), true}, {"agent-owner", userCtx("agent/a", "agent", "alice", "member"), true}, {"outsider", userCtx("charlie", "human", "", "member"), false}, {"agent-outsider", userCtx("agent/c", "agent", "charlie", "member"), false}, {"admin", userCtx("dana", "human", "", "admin"), false}, {"bootstrap", userCtx("service/bootstrap", "service", "", "admin"), true}, {"local", context.Background(), true}} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := s.State(tc.ctx)
			if err != nil {
				t.Fatal(err)
			}
			got := false
			for _, p := range st.Products {
				if p.ID == "private-p" {
					got = true
				}
			}
			if got != tc.see {
				t.Fatalf("private visibility=%v want %v", got, tc.see)
			}
			for _, f := range st.Features {
				if f.ID == "private-f" && !tc.see {
					t.Fatal("private feature leaked")
				}
			}
			if len(st.Products) == 0 {
				t.Fatal("shared product hidden")
			}
		})
	}
	for _, caller := range []context.Context{userCtx("charlie", "human", "", "member"), userCtx("agent/c", "agent", "charlie", "member"), userCtx("dana", "human", "", "admin")} {
		_, err := s.Execute(caller, domain.Command{Action: "create_feature", ProductID: "private-p", Data: map[string]any{"title": "probe", "goal": "probe"}})
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("write should look missing, got %v", err)
		}
	}
}

func TestServiceAgentProductBoundary(t *testing.T) {
	store := &memoryStore{domain.EmptyState()}
	service := New(store)
	owner := userCtx("human/person000", "human", "", "member")
	caller := auth.WithPrincipal(context.Background(), auth.Principal{ID: "agent/service", Kind: "agent", Service: true, Owner: "human/person000", Role: "member", Products: []string{"*"}, Permissions: []string{"read", "write"}, FormerIDs: []string{"human/account000"}})
	if _, err := service.Execute(owner, domain.Command{Action: "create_product", ID: "private-p", Data: map[string]any{"name": "Private", "visibility": "private"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Execute(caller, domain.Command{Action: "create_product", ID: "service-private", Data: map[string]any{"name": "Forbidden", "visibility": "private"}}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("service agent created a private Product: %v", err)
	}
	if _, err := service.Execute(caller, domain.Command{Action: "create_product", ID: "service-shared", Data: map[string]any{"name": "Shared"}}); err != nil {
		t.Fatal(err)
	}
	if got := store.state.Products[1].Owner; got != "human/person000" {
		t.Fatalf("shared Product owner=%q, want responsible person", got)
	}
	if err := store.Update(context.Background(), func(st *domain.State) error {
		st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "unowned"}, Name: "Unowned", Visibility: "shared"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Execute(caller, domain.Command{Action: "adopt_product_ownership", ProductID: "unowned"}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("service agent adopted Product ownership: %v", err)
	}
	for _, visibility := range []string{"shared", "private"} {
		_, err := service.ImportWorkspace(caller, "agent/service", WorkspaceConfiguration{Format: "release-control-workspace", Product: domain.Product{Meta: domain.Meta{ID: "import-" + visibility}, Name: "Import", Visibility: visibility}})
		if !errors.Is(err, auth.ErrForbidden) {
			t.Fatalf("service agent imported %s Product: %v", visibility, err)
		}
	}
	if _, err := service.Execute(caller, domain.Command{Action: "create_feature", ID: "hidden-f", ProductID: "private-p", Data: map[string]any{"title": "Hidden", "goal": "Hidden"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("service agent wrote responsible person's private Product: %v", err)
	}
	if _, err := service.Execute(owner, domain.Command{Action: "add_product_member", ProductID: "private-p", Data: map[string]any{"user_id": "agent/service"}}); err != nil {
		t.Fatal(err)
	}
	visible, err := service.State(caller)
	if err != nil || len(visible.Products) != 3 {
		t.Fatalf("explicit service membership visibility: products=%d error=%v", len(visible.Products), err)
	}
	for _, command := range []domain.Command{
		{Action: "set_product_visibility", ProductID: "private-p", Data: map[string]any{"visibility": "shared"}},
		{Action: "add_product_member", ProductID: "private-p", Data: map[string]any{"user_id": "human/other000"}},
		{Action: "remove_product_member", ProductID: "private-p", Data: map[string]any{"user_id": "agent/service"}},
	} {
		if _, err := service.Execute(caller, command); !errors.Is(err, auth.ErrForbidden) {
			t.Fatalf("service agent changed private Product via %s: %v", command.Action, err)
		}
	}
}

func TestLinkedPersonRetainsBothPrivateProductIdentities(t *testing.T) {
	store := &memoryStore{domain.EmptyState()}
	service := New(store)
	personID, accountID := "human/person000", "human/account000"
	person := auth.WithPrincipal(context.Background(), auth.Principal{ID: personID, Kind: "human", Role: "member", Products: []string{"*"}, Permissions: []string{"read", "write"}})
	account := auth.WithPrincipal(context.Background(), auth.Principal{ID: accountID, Kind: "human", Role: "member", Products: []string{"*"}, Permissions: []string{"read", "write"}})
	linked := auth.WithPrincipal(context.Background(), auth.Principal{ID: personID, Kind: "human", Role: "member", Products: []string{"*"}, Permissions: []string{"read", "write"}, FormerIDs: []string{accountID}})
	agent := auth.WithPrincipal(context.Background(), auth.Principal{ID: "agent/key", Owner: personID, Kind: "agent", Role: "member", Products: []string{"*"}, Permissions: []string{"read", "write"}, FormerIDs: []string{accountID}})
	third := userCtx("human/third0000", "human", "", "member")
	for _, tc := range []struct {
		ctx context.Context
		id  string
	}{
		{person, "person-product"}, {account, "account-product"},
	} {
		if _, err := service.Execute(tc.ctx, domain.Command{Action: "create_product", ID: tc.id, Data: map[string]any{"name": tc.id, "visibility": "private"}}); err != nil {
			t.Fatal(err)
		}
	}
	assertProducts := func(ctx context.Context, want ...string) {
		t.Helper()
		state, err := service.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, product := range state.Products {
			seen[product.ID] = true
		}
		if len(seen) != len(want) {
			t.Fatalf("visible products %v, want %v", seen, want)
		}
		for _, id := range want {
			if !seen[id] {
				t.Fatalf("missing visible product %s from %v", id, seen)
			}
		}
	}
	assertProducts(account, "account-product")
	assertProducts(linked, "person-product", "account-product")
	assertProducts(agent, "person-product", "account-product")
	assertProducts(third)
	if _, err := service.Execute(linked, domain.Command{Action: "create_product", ID: "new-product", Data: map[string]any{"name": "New", "visibility": "private"}}); err != nil {
		t.Fatal(err)
	}
	if got := store.state.Products[2].Owner; got != personID {
		t.Fatalf("new private product owner = %s, want old person ID", got)
	}
	if _, err := service.Execute(linked, domain.Command{Action: "set_product_visibility", ProductID: "account-product", Data: map[string]any{"visibility": "shared"}}); err != nil {
		t.Fatalf("linked person could not manage account-owned product: %v", err)
	}
	if _, err := service.Execute(third, domain.Command{Action: "set_product_visibility", ProductID: "person-product", Data: map[string]any{"visibility": "shared"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("third person changed hidden product: %v", err)
	}
	// Restore privacy before checking the unlink projection.
	if _, err := service.Execute(linked, domain.Command{Action: "set_product_visibility", ProductID: "account-product", Data: map[string]any{"visibility": "private"}}); err != nil {
		t.Fatal(err)
	}
	assertProducts(person, "person-product", "new-product")
	assertProducts(account, "account-product")
	assertProducts(third)
}

func TestPrivateProductLifecycleAndOwnerRules(t *testing.T) {
	m := &memoryStore{domain.EmptyState()}
	s := New(m)
	alice := userCtx("alice", "human", "", "member")
	bob := userCtx("bob", "human", "", "member")
	if _, err := s.Execute(alice, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "P", "visibility": "private"}}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"add_product_member", "add_product_member"} {
		if _, err := s.Execute(alice, domain.Command{Action: action, ProductID: "p", Data: map[string]any{"user_id": "bob"}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.state.Products[0].Members) != 1 {
		t.Fatalf("membership not idempotent: %#v", m.state.Products[0].Members)
	}
	if _, err := s.Execute(bob, domain.Command{Action: "remove_product_member", ProductID: "p", Data: map[string]any{"user_id": "alice"}}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("non-owner member removal: %v", err)
	}
	if _, err := s.Execute(alice, domain.Command{Action: "remove_product_member", ProductID: "p", Data: map[string]any{"user_id": "alice"}}); err == nil {
		t.Fatal("owner removal accepted")
	}
	if _, err := s.Execute(alice, domain.Command{Action: "set_product_visibility", ProductID: "p", Data: map[string]any{"visibility": "shared"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(bob, domain.Command{Action: "set_product_visibility", ProductID: "p", Data: map[string]any{"visibility": "private"}}); err == nil {
		t.Fatal("non-owner changed visibility")
	}
	if _, err := s.Execute(alice, domain.Command{Action: "set_product_visibility", ProductID: "p", Data: map[string]any{"visibility": "private"}}); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateProductRequiresResolvableUser(t *testing.T) {
	s, _ := fixture(t)
	ctx := auth.WithPrincipal(context.Background(), auth.Principal{ID: "agent/no-owner", Kind: "agent", Products: []string{"*"}, Permissions: []string{"read", "write"}})
	_, err := s.Execute(ctx, domain.Command{Action: "create_product", Data: map[string]any{"name": "P", "visibility": "private"}})
	if !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("want forbidden, got %v", err)
	}
}

func TestSharedProductCanBeClaimedAndBootstrapCanManage(t *testing.T) {
	m := &memoryStore{domain.EmptyState()}
	s := New(m)
	if _, err := s.Execute(context.Background(), domain.Command{Action: "create_product", Actor: "setup", ID: "p", Data: map[string]any{"name": "Shared"}}); err != nil {
		t.Fatal(err)
	}
	alice := userCtx("alice", "human", "", "member")
	if _, err := s.Execute(alice, domain.Command{Action: "adopt_product_ownership", ProductID: "p"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(alice, domain.Command{Action: "set_product_visibility", ProductID: "p", Data: map[string]any{"visibility": "private"}}); err != nil {
		t.Fatal(err)
	}
	if m.state.Products[0].Owner != "alice" {
		t.Fatalf("owner not assigned: %#v", m.state.Products[0])
	}
	bootstrap := userCtx("service/bootstrap", "service", "", "admin")
	if _, err := s.Execute(bootstrap, domain.Command{Action: "add_product_member", ProductID: "p", Data: map[string]any{"user_id": "bob"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(bootstrap, domain.Command{Action: "set_product_visibility", ProductID: "p", Data: map[string]any{"visibility": "shared"}}); err != nil {
		t.Fatal(err)
	}
}
