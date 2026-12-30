package application

import (
	"context"
	"slices"
	"testing"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
)

func TestMoveFeatureReadsFollowCurrentProductAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Events = append(st.Events, domain.Event{ID: "before-move", Action: "update_feature", EntityID: "moving", FeatureID: "moving", ProductID: "old"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := moveFeature(t, s, ctx, false); err != nil {
			t.Fatal(err)
		}
		newReader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "new-reader", Kind: "human", Role: "member", Products: []string{"new"}, Permissions: []string{"read"}})
		oldReader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "old-reader", Kind: "human", Role: "member", Products: []string{"old"}, Permissions: []string{"read"}})
		for _, tc := range []struct {
			ctx        context.Context
			product    string
			hasFeature bool
		}{{newReader, "new", true}, {oldReader, "old", false}} {
			state, err := s.State(tc.ctx)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, f := range state.Features {
				if f.ID == "moving" {
					found = true
				}
			}
			if found != tc.hasFeature {
				t.Fatalf("state scope %s found feature=%v", tc.product, found)
			}
			if tc.product == "new" && len(state.Events) == 0 {
				t.Fatal("new Product state omitted old Feature event")
			}
			if tc.product == "old" {
				for _, e := range state.Events {
					if e.ID == "before-move" {
						t.Fatal("old Product state retained moved Feature event")
					}
				}
			}
			_, err = s.Resume(tc.ctx, "moving")
			if tc.hasFeature && err != nil {
				t.Fatalf("resume in target: %v", err)
			}
			if !tc.hasFeature && err == nil {
				t.Fatal("old Product resumed moved Feature")
			}
			page, err := s.ListMergeRequests(tc.ctx, domain.ListMergeRequestsRequest{ProductID: tc.product})
			if err != nil || len(page.Items) != 0 {
				t.Fatalf("list_merge_requests in %s: %+v %v", tc.product, page, err)
			}
		}
	})
}

func TestMoveFeaturePrivateAndDeletedEventsAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "hidden"}, Owner: "private-owner", Visibility: "private", Name: "Hidden"})
			st.Events = append(st.Events, domain.Event{ID: "hidden-event", Action: "update_feature", EntityID: "hidden-feature", FeatureID: "hidden-feature", ProductID: "hidden"}, domain.Event{ID: "deleted-event", Action: "update_feature", EntityID: "deleted-feature", FeatureID: "deleted-feature", ProductID: "deleted"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		admin := auth.WithPrincipal(context.Background(), auth.Principal{ID: "administrator", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin", "read"}})
		state, err := s.State(admin)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range state.Events {
			if e.ID == "hidden-event" || e.ID == "deleted-event" {
				t.Fatalf("hidden or deleted Product event visible: %+v", e)
			}
		}
		if reader, ok := store.(referenceReader); ok {
			refs, err := reader.ReadReferences(admin, []string{"hidden-feature", "deleted-feature"})
			if err == nil {
				for _, e := range refs.Events {
					if e.ID == "hidden-event" || e.ID == "deleted-event" {
						t.Fatalf("hidden/deleted event in ReadReferences: %+v", e)
					}
				}
			}
		}
	})
}

func TestMoveFeatureHistoryInUIAndPrivateSourceAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if err := store.Update(ctx, func(st *domain.State) error {
			for i := range st.Products {
				if st.Products[i].ID == "old" {
					st.Products[i].Visibility, st.Products[i].Owner = "private", "owner"
				}
			}
			st.ExternalSystems = append(st.ExternalSystems, domain.ExternalSystem{Meta: domain.Meta{ID: "system"}, Name: "System"})
			st.ExternalScopes = append(st.ExternalScopes, domain.ExternalScope{Meta: domain.Meta{ID: "scope", ProductID: "old", FeatureID: "moving"}, ExternalSystemIDs: []string{"system"}, RelationshipIDs: []string{}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		admin := func(id string) context.Context {
			return auth.WithPrincipal(context.Background(), auth.Principal{ID: id, Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "write", "admin"}})
		}
		if _, err := moveFeature(t, s, admin("owner"), false); err != nil {
			t.Fatal(err)
		}
		moved, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if moved.ExternalScopes[0].ProductID != "new" {
			t.Fatalf("external scope stayed in the source Product: %+v", moved.ExternalScopes)
		}
		actions := func(events []domain.Event) map[string]bool {
			out := map[string]bool{}
			for _, event := range events {
				if event.FeatureID == "moving" {
					out[event.Action] = true
				}
			}
			return out
		}
		for id, sees := range map[string]bool{"owner": true, "stranger": false} {
			state, err := s.State(admin(id))
			if err != nil {
				t.Fatal(err)
			}
			if got := actions(state.Events); got["create_feature"] != sees || got["move_feature"] != sees {
				t.Fatalf("%s: private history visible = %v, want %v", id, got, sees)
			}
			if _, ok := store.(*memoryStore); ok {
				continue
			}
			ui, err := s.UIState(admin(id), "new", "moving")
			if err != nil {
				t.Fatal(err)
			}
			if got := actions(ui.State.Events); got["create_feature"] != sees || got["move_feature"] != sees {
				t.Fatalf("%s: Feature page history = %v, want %v", id, got, sees)
			}
			if len(ui.State.Features) != 1 || ui.State.Features[0].ID != "moving" {
				t.Fatalf("%s: moved Feature is missing from its page: %+v", id, ui.State.Features)
			}
		}
		// Deleting the private source must not open what was written in it.
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Products = slices.DeleteFunc(st.Products, func(p domain.Product) bool { return p.ID == "old" })
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		state, err := s.State(admin("stranger"))
		if err != nil {
			t.Fatal(err)
		}
		if got := actions(state.Events); len(got) != 0 {
			t.Fatalf("private history visible after the source was deleted: %v", got)
		}
		if _, ok := store.(*memoryStore); !ok {
			ui, err := s.UIState(admin("stranger"), "new", "moving")
			if err != nil {
				t.Fatal(err)
			}
			if got := actions(ui.State.Events); len(got) != 0 {
				t.Fatalf("Feature page shows private history after the source was deleted: %v", got)
			}
		}
		if reader, ok := store.(referenceReader); ok {
			raw, err := store.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, event := range raw.Events {
				if event.FeatureID != "moving" {
					continue
				}
				if refs, err := reader.ReadReferences(admin("stranger"), []string{event.ID}); err == nil && len(refs.Events) != 0 {
					t.Fatalf("ReadReferences opened private event %s: %+v", event.Action, refs.Events)
				}
			}
		}
	})
}

func TestMoveFeatureKeepsSystemRelationshipsInPlace(t *testing.T) {
	state := domain.EmptyState()
	state.Products = []domain.Product{{Meta: domain.Meta{ID: "old"}}, {Meta: domain.Meta{ID: "new"}}}
	state.Features = []domain.Feature{{Meta: domain.Meta{ID: "f", ProductID: "old"}}}
	state.ExternalScopes = []domain.ExternalScope{{Meta: domain.Meta{ID: "scope", ProductID: "old", FeatureID: "f"}, RelationshipIDs: []string{"relationship"}}}
	plan, err := planMoveFeature(state, "f", "new", false)
	if err != nil || len(plan.result.BlockedBy) != 1 || plan.result.BlockedBy[0].Kind != "ExternalScopes" {
		t.Fatalf("scope with a source Product relationship did not block: %+v %v", plan.result.BlockedBy, err)
	}
}
