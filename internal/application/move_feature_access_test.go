package application

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

func TestMoveFeatureAccessAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, _ := moveFeatureFixture(t, store)
		base := auth.Principal{ID: "member", Kind: "human", Role: "member", Products: []string{"old", "new"}, Permissions: []string{"read", "write"}}
		for _, tc := range []struct {
			name      string
			principal auth.Principal
			target    string
		}{
			{"no source write", auth.Principal{ID: "source-read", Kind: "human", Role: "member", Products: []string{"old", "new"}, Permissions: []string{"read"}}, "new"},
			{"no target write", auth.Principal{ID: "target-read", Kind: "human", Role: "member", Products: []string{"old", "new"}, Permissions: []string{"read"}}, "new"},
			{"target hidden", auth.Principal{ID: "limited", Kind: "human", Role: "member", Products: []string{"old"}, Permissions: []string{"read", "write"}}, "new"},
		} {
			ctx := auth.WithPrincipal(context.Background(), tc.principal)
			_, err := s.Execute(ctx, domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: tc.target, Data: map[string]any{"dry_run": true, "attach_repositories": false}})
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: got %v, want indistinguishable missing Feature", tc.name, err)
			}
		}
		for _, visibility := range []string{"shared", "private"} {
			if err := store.Update(context.Background(), func(st *domain.State) error {
				st.Products[0].Visibility = "private"
				st.Products[0].Owner = "owner"
				st.Products[0].Members = []string{"member", "other"}
				st.Products[1].Visibility = visibility
				st.Products[1].Owner = "member"
				if visibility == "private" {
					st.Products[1].Members = []string{"other"}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			member := base
			member.ID = "other"
			if _, err := s.Execute(auth.WithPrincipal(context.Background(), member), domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "new", Data: map[string]any{"dry_run": true, "attach_repositories": false}}); visibility == "shared" && !errors.Is(err, ErrNotFound) {
				t.Fatalf("non-owner moved private Feature to shared Product: %v", err)
			} else if visibility == "private" && err != nil {
				t.Fatalf("private-to-private move by member failed: %v", err)
			}
		}
		if err := store.Update(context.Background(), func(st *domain.State) error { st.Products[1].Visibility = "shared"; return nil }); err != nil {
			t.Fatal(err)
		}
		owner := base
		owner.ID = "owner"
		if _, err := s.Execute(auth.WithPrincipal(context.Background(), owner), domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "new", Data: map[string]any{"dry_run": true, "attach_repositories": false}}); err != nil {
			t.Fatalf("private owner could not move to shared Product: %v", err)
		}
	})
}

func TestMoveFeatureRepositoryAttachmentLifecycleAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.GitHubConnections = []domain.GitHubConnection{{Meta: domain.Meta{ID: "conn"}, Connected: true, Config: delivery.Connection{ID: "conn", ProviderKind: "github", APIURL: "https://api.github.com", Owner: "team"}}}
			st.ConnectionGrants = []domain.ConnectionGrant{{Meta: domain.Meta{ID: "grant", ProductID: "new"}, ConnectionID: "conn"}}
			st.RegisteredRepositories = []domain.RegisteredRepository{{Meta: domain.Meta{ID: "registered"}, ConnectionID: "conn", FullName: "team/app", DefaultBranch: "main"}}
			st.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "source-repo", ProductID: "old"}, RegisteredRepositoryID: "registered", Name: "team/app", Role: "APPLICATION"}}
			st.RepositoryBindings = []domain.RepositoryBinding{{Meta: domain.Meta{ID: "binding", ProductID: "old"}, RepositoryID: "source-repo", ConnectionID: "conn", FullName: "team/app", Role: "APPLICATION", DefaultBranch: "main"}}
			st.Features[0].Repositories = []string{"source-repo"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		initial, err := store.Read(ctx)
		if err != nil || registeredRepositoryByID(&initial, "registered") == nil {
			t.Fatalf("repository fixture missing registered identity: %+v %v", initial.RegisteredRepositories, err)
		}
		missing, err := moveFeature(t, s, ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(missing.Repositories) != 1 || missing.Repositories[0].Status != "missing" {
			t.Fatalf("repository without attachment not reported: %+v", missing.Repositories)
		}
		if _, err := moveFeature(t, s, ctx, false); err == nil {
			t.Fatal("missing repository attachment allowed")
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Repositories = append(st.Repositories, domain.Repository{Meta: domain.Meta{ID: "target-repo", ProductID: "new"}, RegisteredRepositoryID: "registered", Name: "team/app", Role: "APPLICATION"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		kept, err := moveFeature(t, s, ctx, true)
		if err != nil || kept.Repositories[0].Status != "kept" {
			t.Fatalf("existing attachment not kept: %+v %v", kept, err)
		}
		if err := store.Update(ctx, func(st *domain.State) error { st.Repositories[1].DetachedAt = timePointerForMove(); return nil }); err != nil {
			t.Fatal(err)
		}
		attach := func(dry bool) (domain.MoveFeatureResult, error) {
			v, err := s.Execute(ctx, domain.Command{Action: "move_feature", Actor: "test", FeatureID: "moving", ProductID: "new", Data: map[string]any{"dry_run": dry, "attach_repositories": true}})
			if err != nil {
				return domain.MoveFeatureResult{}, err
			}
			return v.(domain.MoveFeatureResult), nil
		}
		if refused, err := moveFeature(t, s, ctx, true); err != nil || refused.Repositories[0].Status != "missing" {
			t.Fatalf("detached attachment offered without the flag: %+v %v", refused, err)
		}
		reattach, err := attach(true)
		if err != nil || reattach.Repositories[0].Status != "to_attach" {
			t.Fatalf("detached attachment not scheduled: %+v %v", reattach, err)
		}
		before, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		principal := auth.Principal{ID: "limited", Kind: "human", Role: "member", Products: []string{"old", "new"}, Permissions: []string{"read", "write"}}
		if _, err := s.Execute(auth.WithPrincipal(ctx, principal), domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "new", Data: map[string]any{"dry_run": false, "attach_repositories": true}}); err == nil {
			t.Fatal("attachment without import permission succeeded")
		}
		after, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatal("failed attachment changed state")
		}
		moved, err := attach(false)
		if err != nil || moved.Feature.ProductID != "new" || moved.Repositories[0].Status != "attached" {
			t.Fatalf("move with attachment: %+v %v", moved, err)
		}
		after, err = store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		attached := 0
		for _, repo := range after.Repositories {
			if repo.ProductID == "new" && repo.RegisteredRepositoryID == "registered" && repo.DetachedAt == nil {
				attached++
				if !reflect.DeepEqual(feature(&after, "moving").Repositories, []string{repo.ID}) {
					t.Fatalf("Feature does not name the attached repository: %+v", feature(&after, "moving"))
				}
			}
		}
		if attached != 1 {
			t.Fatalf("attached repositories = %d, want 1: %+v", attached, after.Repositories)
		}
		if _, err := attach(false); err != nil {
			t.Fatalf("repeated move: %v", err)
		}
		repeated, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(after, repeated) {
			t.Fatal("repeated move wrote state or an event")
		}
	})
}

func TestMoveFeatureSecondAttachmentFailureAndNoopWritesAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.GitHubConnections = []domain.GitHubConnection{{Meta: domain.Meta{ID: "conn-a"}, Connected: true, Config: delivery.Connection{ID: "conn-a", ProviderKind: "github", APIURL: "https://api.github.com", Owner: "team"}}, {Meta: domain.Meta{ID: "conn-b"}, Connected: false, Config: delivery.Connection{ID: "conn-b", ProviderKind: "github", APIURL: "https://api.github.com", Owner: "team"}}}
			st.ConnectionGrants = []domain.ConnectionGrant{{Meta: domain.Meta{ID: "grant-a", ProductID: "new"}, ConnectionID: "conn-a"}, {Meta: domain.Meta{ID: "grant-b", ProductID: "new"}, ConnectionID: "conn-b"}}
			st.RegisteredRepositories = []domain.RegisteredRepository{{Meta: domain.Meta{ID: "reg-a"}, ConnectionID: "conn-a", FullName: "team/a", DefaultBranch: "main"}, {Meta: domain.Meta{ID: "reg-b"}, ConnectionID: "conn-b", FullName: "team/b", DefaultBranch: "main"}}
			st.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "repo-a", ProductID: "old"}, RegisteredRepositoryID: "reg-a", Name: "team/a", Role: "APPLICATION"}, {Meta: domain.Meta{ID: "repo-b", ProductID: "old"}, RegisteredRepositoryID: "reg-b", Name: "team/b", Role: "APPLICATION"}}
			st.RepositoryBindings = []domain.RepositoryBinding{{Meta: domain.Meta{ID: "bind-a", ProductID: "old"}, RepositoryID: "repo-a", ConnectionID: "conn-a", FullName: "team/a", Role: "APPLICATION", DefaultBranch: "main"}, {Meta: domain.Meta{ID: "bind-b", ProductID: "old"}, RepositoryID: "repo-b", ConnectionID: "conn-b", FullName: "team/b", Role: "APPLICATION", DefaultBranch: "main"}}
			st.Features[0].Repositories = []string{"repo-a", "repo-b"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		before, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := moveFeature(t, s, ctx, false); err == nil {
			t.Fatal("move without attach did not reject missing repos")
		}
		after, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatal("failed move changed store")
		}
		if _, err := s.Execute(ctx, domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "new", Data: map[string]any{"dry_run": false, "attach_repositories": true}}); err == nil {
			t.Fatal("second attachment failure accepted")
		}
		after, err = store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatal("second attachment failure left partial attachment")
		}
		previewValue, err := s.Execute(ctx, domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "new", Data: map[string]any{"dry_run": true, "attach_repositories": true}})
		if err != nil {
			t.Fatal(err)
		}
		preview := previewValue.(domain.MoveFeatureResult)
		if len(preview.BlockedBy) != 1 {
			t.Fatalf("dry run did not report unavailable connection: %+v", preview)
		}
		after, err = store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatal("dry run wrote state")
		}
	})
}

func timePointerForMove() *time.Time { now := time.Now().UTC(); return &now }

// Real stores authorize authenticated callers on a partial read before the write,
// so every kind of caller has to complete a real move, not only a dry run.
func TestMoveFeatureAuthenticatedCallersCompleteAcrossStores(t *testing.T) {
	for name, principal := range map[string]auth.Principal{
		"member": {ID: "member", Kind: "human", Role: "member", Products: []string{"old", "new"}, Permissions: []string{"read", "write"}},
		"agent":  {ID: "agent/one", Owner: "member", Kind: "agent", Products: []string{"old", "new"}, Permissions: []string{"read", "write"}},
		"admin":  {ID: "admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "write", "admin"}},
	} {
		t.Run(name, func(t *testing.T) {
			privateReviewStores(t, func(t *testing.T, store Store) {
				s, ctx := moveFeatureFixture(t, store)
				caller := auth.WithPrincipal(context.Background(), principal)
				if _, err := moveFeature(t, s, caller, false); err != nil {
					t.Fatal(err)
				}
				after, err := store.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				last := after.Events[len(after.Events)-1]
				if feature(&after, "moving").ProductID != "new" || last.Action != "move_feature" || last.ProductID != "new" {
					t.Fatalf("move not recorded: %+v %+v", feature(&after, "moving"), last)
				}
				if _, err := moveFeature(t, s, auth.WithPrincipal(context.Background(), auth.Principal{ID: "reader", Kind: "human", Role: "member", Products: []string{"old", "new"}, Permissions: []string{"read"}}), false); !errors.Is(err, ErrNotFound) {
					t.Fatalf("reader moved the Feature: %v", err)
				}
			})
		})
	}
}
