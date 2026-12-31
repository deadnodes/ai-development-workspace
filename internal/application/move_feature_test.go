package application

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

func copyMoveState(t *testing.T, state domain.State) domain.State {
	t.Helper()
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var copy domain.State
	if err := json.Unmarshal(data, &copy); err != nil {
		t.Fatal(err)
	}
	return copy
}

func TestMoveFeatureMergeRequestPreviewAndAttach(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		for _, attach := range []bool{false, true} {
			t.Run(map[bool]string{false: "without_attach", true: "with_attach"}[attach], func(t *testing.T) {
				seedMoveMergeRequests(t, store)
				service := New(store)
				preview := exec(t, service, domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "target", Data: map[string]any{"dry_run": true, "attach_repositories": attach}}).(domain.MoveFeatureResult)
				if len(preview.UnlinkedMergeRequests) != map[bool]int{false: 2, true: 1}[attach] || len(preview.NewlyLinkedMergeRequests) != 1 || preview.NewlyLinkedMergeRequests[0].Number != 2 {
					t.Fatalf("preview merge requests = %+v", preview)
				}
				if !containsMergeRequestNumber(preview.UnlinkedMergeRequests, 5) {
					t.Fatalf("ambiguous target link was not listed as unlinked: %+v", preview.UnlinkedMergeRequests)
				}
				for _, item := range preview.UnlinkedMergeRequests {
					if item.Number == 3 || item.Number == 4 {
						t.Fatalf("manual or ambiguous merge request listed as lost: %+v", item)
					}
				}
				status := "links_lost"
				if attach {
					status = "to_attach"
				}
				if !containsMoveStatus(preview.Repositories, status) {
					t.Fatalf("repository status %q missing: %+v", status, preview.Repositories)
				}
				if !attach && containsMoveStatus(preview.Repositories, "missing") {
					t.Fatalf("warning-only repository was marked missing: %+v", preview.Repositories)
				}
				moved := exec(t, service, domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "target", Data: map[string]any{"dry_run": false, "attach_repositories": attach}}).(domain.MoveFeatureResult)
				if !reflect.DeepEqual(moved.UnlinkedMergeRequests, preview.UnlinkedMergeRequests) || !reflect.DeepEqual(moved.NewlyLinkedMergeRequests, preview.NewlyLinkedMergeRequests) {
					t.Fatalf("move differs from preview: preview=%+v move=%+v", preview, moved)
				}
				state, err := store.Read(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				linker := newHistoryLinker(&state)
				for i := range state.MergeRequestObservations {
					mr := &state.MergeRequestObservations[i]
					if mr.IID == 3 {
						link := linker.mergeRequest(mr)
						if link.FeatureID != "moving" || link.LinkRule != "manual" {
							t.Fatalf("manual link did not survive: %+v", link)
						}
					}
					if mr.IID == 4 {
						link := linker.mergeRequest(mr)
						if link.FeatureID != "" || len(link.Candidates) != 2 {
							t.Fatalf("ambiguous target link = %+v", link)
						}
					}
					if mr.IID == 5 && attach {
						link := linker.mergeRequest(mr)
						if link.FeatureID != "" || len(link.Candidates) != 2 {
							t.Fatalf("source request became a unique target link: %+v", link)
						}
					}
				}
				if attach && !containsMoveStatus(moved.Repositories, "attached") {
					t.Fatalf("attached repository status missing: %+v", moved.Repositories)
				}
				repeat := exec(t, service, domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "target", Data: map[string]any{"dry_run": false, "attach_repositories": attach}}).(domain.MoveFeatureResult)
				if len(repeat.UnlinkedMergeRequests) != 0 || len(repeat.NewlyLinkedMergeRequests) != 0 {
					t.Fatalf("repeat move changed merge request links: %+v", repeat)
				}
			})
		}
	})
}

func seedMoveMergeRequests(t *testing.T, store Store) {
	t.Helper()
	if err := store.Update(context.Background(), func(st *domain.State) error {
		*st = domain.EmptyState()
		st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "source"}, Name: "Source", Visibility: "shared"}, domain.Product{Meta: domain.Meta{ID: "target"}, Name: "Target", Visibility: "shared"})
		st.Features = append(st.Features,
			domain.Feature{Meta: domain.Meta{ID: "moving", ProductID: "source"}, Title: "Moving", Status: "active", JiraKeys: []string{"ABC-1", "ABC-2"}},
			domain.Feature{Meta: domain.Meta{ID: "other", ProductID: "target"}, Title: "Other", Status: "active", JiraKeys: []string{"ABC-1"}},
		)
		st.RegisteredRepositories = append(st.RegisteredRepositories,
			domain.RegisteredRepository{Meta: domain.Meta{ID: "registered-source"}, FullName: "group/source"},
			domain.RegisteredRepository{Meta: domain.Meta{ID: "registered-target"}, FullName: "group/target"},
		)
		st.Repositories = append(st.Repositories,
			domain.Repository{Meta: domain.Meta{ID: "repo-source", ProductID: "source"}, RegisteredRepositoryID: "registered-source", Name: "group/source", Role: "APPLICATION"},
			domain.Repository{Meta: domain.Meta{ID: "repo-target", ProductID: "target"}, RegisteredRepositoryID: "registered-target", Name: "group/target", Role: "APPLICATION"},
		)
		st.GitHubConnections = append(st.GitHubConnections, domain.GitHubConnection{Meta: domain.Meta{ID: "conn"}, Connected: true, Config: delivery.Connection{ID: "conn", Owner: "group"}})
		st.ConnectionGrants = append(st.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ID: "grant", ProductID: "target"}, ConnectionID: "conn"})
		st.RepositoryBindings = append(st.RepositoryBindings,
			domain.RepositoryBinding{Meta: domain.Meta{ID: "binding-source", ProductID: "source"}, RepositoryID: "repo-source", ConnectionID: "conn", FullName: "group/source", Role: "APPLICATION", BaseBranch: "main", DefaultBranch: "main"},
			domain.RepositoryBinding{Meta: domain.Meta{ID: "binding-target", ProductID: "target"}, RepositoryID: "repo-target", ConnectionID: "conn", FullName: "group/target", Role: "APPLICATION", BaseBranch: "main", DefaultBranch: "main"},
		)
		for _, row := range []struct {
			id, registered, title string
			number                int
		}{{"source-linked", "registered-source", "ABC-2 change", 1}, {"target-new", "registered-target", "ABC-2 change", 2}, {"target-ambiguous", "registered-target", "ABC-1 change", 4}, {"source-manual", "registered-source", "unkeyed change", 3}, {"source-ambiguous", "registered-source", "ABC-1 change", 5}} {
			st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: row.id}, RegisteredRepositoryID: row.registered, IID: row.number, URL: "https://git.example/merge_requests/" + row.id, Title: row.title, State: "opened"})
		}
		st.HistoryLinks = append(st.HistoryLinks, domain.HistoryLink{Meta: domain.Meta{ID: "manual", ProductID: "source", FeatureID: "moving"}, RegisteredRepositoryID: "registered-source", MergeRequest: 3})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func containsMoveStatus(repositories []domain.MoveFeatureRepository, status string) bool {
	for _, repository := range repositories {
		if repository.Status == status {
			return true
		}
	}
	return false
}

func containsMergeRequestNumber(items []domain.MoveFeatureMergeRequest, number int) bool {
	for _, item := range items {
		if item.Number == number {
			return true
		}
	}
	return false
}

func TestMoveFeatureCollectionPolicyCoversState(t *testing.T) {
	typeOfState := reflect.TypeOf(domain.State{})
	for i := 0; i < typeOfState.NumField(); i++ {
		name := typeOfState.Field(i).Name
		if _, ok := moveFeatureCollections[name]; !ok {
			t.Errorf("State collection %s has no move policy", name)
		}
	}
}

func TestMoveFeatureAcrossPrivateReviewStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		service := New(store)
		ctx := context.Background()
		for _, product := range []string{"old", "new"} {
			if _, err := service.Execute(ctx, domain.Command{Action: "create_product", ID: product, Actor: "test", Data: map[string]any{"name": product}}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "create_feature", ID: "moving", ProductID: "old", Actor: "test", Data: map[string]any{"title": "Move", "goal": "Move records"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "create_integration", ID: "moving-integration", FeatureID: "moving", Actor: "test", Data: map[string]any{"title": "Plan", "objective": "Plan"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Execute(ctx, domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "new", Actor: "test", Data: map[string]any{"dry_run": false}}); err != nil {
			t.Fatal(err)
		}
		state, err := service.State(ctx)
		if err != nil || len(state.Features) != 1 || state.Features[0].ProductID != "new" || len(state.Integrations) != 1 || state.Integrations[0].ProductID != "new" {
			t.Fatalf("move was not persisted: %+v %v", state, err)
		}
		if _, err := service.Resume(ctx, "moving"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMoveFeatureRejectsIDsInDataOnDryRun(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	service := New(store)
	for _, product := range []string{"old", "new"} {
		exec(t, service, domain.Command{Action: "create_product", ID: product, Data: map[string]any{"name": product}})
	}
	exec(t, service, domain.Command{Action: "create_feature", ID: "moving", ProductID: "old", Data: map[string]any{"title": "Move", "goal": "Move"}})
	for _, key := range []string{"feature_id", "product_id"} {
		if _, err := service.Execute(context.Background(), domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "new", Data: map[string]any{"dry_run": true, key: "other"}}); err == nil {
			t.Fatalf("accepted %s in command data", key)
		}
	}
}

func TestMoveFeatureDependencyProductFollowsFromFeature(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	service := New(store)
	for _, product := range []string{"old", "new"} {
		exec(t, service, domain.Command{Action: "create_product", ID: product, Data: map[string]any{"name": product}})
	}
	for _, feature := range []struct{ id, product string }{{"moving", "old"}, {"staying", "old"}} {
		exec(t, service, domain.Command{Action: "create_feature", ID: feature.id, ProductID: feature.product, Data: map[string]any{"title": feature.id, "goal": "Move"}})
	}
	store.state.FeatureDependencies = []domain.FeatureDependency{
		{Meta: domain.Meta{ID: "from-moving", ProductID: "old"}, FromFeatureID: "moving", ToFeatureID: "staying"},
		{Meta: domain.Meta{ID: "to-moving", ProductID: "old"}, FromFeatureID: "staying", ToFeatureID: "moving"},
	}
	if _, err := service.Execute(context.Background(), domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "new", Actor: "test", Data: map[string]any{"dry_run": false}}); err != nil {
		t.Fatal(err)
	}
	if store.state.FeatureDependencies[0].ProductID != "new" || store.state.FeatureDependencies[1].ProductID != "old" {
		t.Fatalf("dependency Product did not follow from_feature_id: %+v", store.state.FeatureDependencies)
	}
}

func TestDeletedProductFeatureEventIsHiddenFromAdministrator(t *testing.T) {
	store := &memoryStore{state: domain.State{Events: []domain.Event{{ID: "orphan-event", ProductID: "deleted-product", FeatureID: "deleted-feature", Action: "update_feature"}}}}
	service := New(store)
	ctx := auth.WithPrincipal(context.Background(), auth.Principal{Kind: "human", ID: "admin", Role: "admin", Products: []string{"*"}, Permissions: []string{"admin"}})
	state, err := service.State(ctx)
	if err != nil || len(state.Events) != 0 {
		t.Fatalf("deleted Product event remained visible: %+v %v", state.Events, err)
	}
}

func TestMoveFeatureSameProductDoesNotWrite(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	s := New(store)
	exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "P"}})
	created := exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "F", "goal": "G"}}).(domain.Feature)
	before := copyMoveState(t, store.state)
	got, err := s.Execute(context.Background(), domain.Command{Action: "move_feature", Actor: "human/local", FeatureID: created.ID, ProductID: "p", Data: map[string]any{"dry_run": false, "attach_repositories": false}})
	if err != nil {
		t.Fatal(err)
	}
	if got.(domain.MoveFeatureResult).Feature.ID != created.ID || !reflect.DeepEqual(before, store.state) {
		t.Fatal("same Product move changed state", got)
	}
}

func TestMoveFeatureMovesIDsAndPreservesOldEventProduct(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	s := New(store)
	exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "P"}})
	exec(t, s, domain.Command{Action: "create_product", ID: "q", Data: map[string]any{"name": "Q"}})
	exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "F", "goal": "G"}})
	store.state.Events = append(store.state.Events, domain.Event{ID: "legacy-feature-event", Action: "approve_idea_promotion", EntityID: "f", ProductID: "p"})
	exec(t, s, domain.Command{Action: "create_integration", ID: "i", FeatureID: "f", Data: map[string]any{"title": "I", "objective": "O"}})
	exec(t, s, domain.Command{Action: "record_discovery", FeatureID: "f", Data: map[string]any{"title": "Memory", "body": "Context"}})
	beforeEvents := len(store.state.Events)
	oldEvents := copyMoveState(t, store.state).Events
	got := exec(t, s, domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": false, "attach_repositories": false}}).(domain.MoveFeatureResult)
	if got.Feature.ID != "f" || got.Feature.ProductID != "q" || store.state.Features[0].ID != "f" || store.state.Features[0].ProductID != "q" {
		t.Fatalf("move changed identity or Product: %+v %+v", got, store.state.Features)
	}
	if len(store.state.Integrations) != 1 || store.state.Integrations[0].ID != "i" || store.state.Integrations[0].ProductID != "q" || len(store.state.Memories) != 1 || store.state.Memories[0].ProductID != "q" {
		t.Fatalf("Feature records did not move: %+v %+v", store.state.Integrations, store.state.Memories)
	}
	if now := copyMoveState(t, store.state).Events[:beforeEvents]; !reflect.DeepEqual(now, oldEvents) {
		t.Fatalf("move rewrote old events: %+v", now)
	}
	if len(store.state.Events) != beforeEvents+1 || store.state.Events[len(store.state.Events)-1].Action != "move_feature" || store.state.Events[len(store.state.Events)-1].ProductID != "q" {
		t.Fatalf("event provenance: %+v", store.state.Events)
	}
	moveEvent := store.state.Events[len(store.state.Events)-1]
	if moveEvent.Data.Data["from_product_id"] != "p" || moveEvent.Data.Data["to_product_id"] != "q" {
		t.Fatalf("move event lacks product provenance: %+v", moveEvent)
	}
	afterMove := copyMoveState(t, store.state)
	if _, err := s.Execute(context.Background(), domain.Command{Action: "move_feature", Actor: "human/local", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": false, "attach_repositories": false}}); err != nil || !reflect.DeepEqual(afterMove, store.state) {
		t.Fatalf("repeated move changed state: %v", err)
	}
	reader := auth.WithPrincipal(context.Background(), auth.Principal{Kind: "human", ID: "reader", Role: "member", Products: []string{"q"}, Permissions: []string{"read"}})
	projected, err := s.State(reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(projected.Events) != 1 || len(projected.Features) != 1 {
		t.Fatalf("reader of the target Product alone sees source Product events or no Feature: %+v", projected)
	}
	both := auth.WithPrincipal(context.Background(), auth.Principal{Kind: "human", ID: "both", Role: "member", Products: []string{"p", "q"}, Permissions: []string{"read"}})
	if projected, err = s.State(both); err != nil || len(projected.Events) != len(store.state.Events) {
		t.Fatalf("reader of both Products lost events: %+v %v", projected.Events, err)
	}
	oldReader := auth.WithPrincipal(context.Background(), auth.Principal{Kind: "human", ID: "old-reader", Role: "member", Products: []string{"p"}, Permissions: []string{"read"}})
	projected, err = s.State(oldReader)
	if err != nil {
		t.Fatal(err)
	}
	if len(projected.Events) != 1 || len(projected.Features) != 0 {
		t.Fatalf("old Product can still see moved Feature: %+v", projected)
	}
}

func TestMoveFeatureDryRunDoesNotWrite(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	s := New(store)
	exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "P"}})
	exec(t, s, domain.Command{Action: "create_product", ID: "q", Data: map[string]any{"name": "Q"}})
	exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "F", "goal": "G"}})
	store.state.ScenarioRuns = append(store.state.ScenarioRuns, domain.ScenarioRun{Meta: domain.Meta{ID: "run", ProductID: "p", FeatureID: "f"}})
	before := copyMoveState(t, store.state)
	got, err := s.Execute(context.Background(), domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": true, "attach_repositories": false}})
	if err != nil {
		t.Fatal(err)
	}
	result := got.(domain.MoveFeatureResult)
	if result.Feature.ProductID != "p" || len(result.BlockedBy) != 1 || result.BlockedBy[0].Kind != "ScenarioRuns" || result.BlockedBy[0].Count != 1 || !reflect.DeepEqual(before, store.state) {
		t.Fatal("dry run wrote state", got)
	}
}

func TestMoveFeatureRepositoryAttachmentUsesImportPath(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	s := New(store)
	exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "P"}})
	exec(t, s, domain.Command{Action: "create_product", ID: "q", Data: map[string]any{"name": "Q"}})
	exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "F", "goal": "G"}})
	store.state.GitHubConnections = []domain.GitHubConnection{{Meta: domain.Meta{ID: "connection"}, Connected: true, Config: delivery.Connection{ID: "connection", ProviderKind: "github", APIURL: "https://api.github.com", Owner: "team"}}}
	store.state.ConnectionGrants = []domain.ConnectionGrant{{Meta: domain.Meta{ID: "grant", ProductID: "q"}, ConnectionID: "connection"}}
	store.state.RegisteredRepositories = []domain.RegisteredRepository{{Meta: domain.Meta{ID: "registered"}, ConnectionID: "connection", FullName: "team/app", DefaultBranch: "main"}}
	store.state.Repositories = []domain.Repository{{Meta: domain.Meta{ID: "source-repo", ProductID: "p"}, RegisteredRepositoryID: "registered", Name: "team/app", Role: "LIBRARY", Note: "shared package"}}
	store.state.RepositoryBindings = []domain.RepositoryBinding{{Meta: domain.Meta{ID: "binding", ProductID: "p"}, RepositoryID: "source-repo", ConnectionID: "connection", FullName: "team/app", Role: "LIBRARY", DefaultBranch: "main", BaseBranch: "stable"}}
	store.state.Features[0].Repositories = []string{"source-repo"}
	store.state.MergeRequestObservations = []domain.MergeRequestObservation{{Meta: domain.Meta{ID: "mr"}, RepositoryID: "source-repo", RegisteredRepositoryID: "registered", IID: 7, Title: "Move context", State: "merged"}}
	store.state.HistoryLinks = []domain.HistoryLink{{Meta: domain.Meta{ID: "manual", ProductID: "p", FeatureID: "f"}, RepositoryID: "source-repo", RegisteredRepositoryID: "registered", MergeRequest: 7}}
	store.state.GitHubConnections = append(store.state.GitHubConnections, domain.GitHubConnection{Meta: domain.Meta{ID: "connection-2"}, Connected: false, Config: delivery.Connection{ID: "connection-2", ProviderKind: "github", APIURL: "https://api.github.com", Owner: "team"}})
	store.state.ConnectionGrants = append(store.state.ConnectionGrants, domain.ConnectionGrant{Meta: domain.Meta{ID: "grant-2", ProductID: "q"}, ConnectionID: "connection-2"})
	store.state.RegisteredRepositories = append(store.state.RegisteredRepositories, domain.RegisteredRepository{Meta: domain.Meta{ID: "registered-2"}, ConnectionID: "connection-2", FullName: "team/second", DefaultBranch: "main"})
	store.state.Repositories = append(store.state.Repositories, domain.Repository{Meta: domain.Meta{ID: "source-repo-2", ProductID: "p"}, RegisteredRepositoryID: "registered-2", Name: "team/second", Role: "APPLICATION"})
	store.state.RepositoryBindings = append(store.state.RepositoryBindings, domain.RepositoryBinding{Meta: domain.Meta{ID: "binding-2", ProductID: "p"}, RepositoryID: "source-repo-2", ConnectionID: "connection-2", FullName: "team/second", Role: "APPLICATION", DefaultBranch: "main"})
	store.state.Features[0].Repositories = append(store.state.Features[0].Repositories, "source-repo-2")
	before := copyMoveState(t, store.state)
	if _, err := s.Execute(context.Background(), domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": false, "attach_repositories": false}}); err == nil {
		t.Fatal("missing repository attachment was accepted")
	}
	if !reflect.DeepEqual(before, store.state) {
		for i := 0; i < reflect.TypeOf(before).NumField(); i++ {
			field := reflect.TypeOf(before).Field(i).Name
			if !reflect.DeepEqual(reflect.ValueOf(before).Field(i).Interface(), reflect.ValueOf(store.state).Field(i).Interface()) {
				t.Logf("changed collection %s before=%+v after=%+v", field, reflect.ValueOf(before).Field(i).Interface(), reflect.ValueOf(store.state).Field(i).Interface())
			}
		}
		t.Fatal("refused move wrote state")
	}
	preview, err := s.Execute(context.Background(), domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": true, "attach_repositories": true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.(domain.MoveFeatureResult).Repositories) != 2 || preview.(domain.MoveFeatureResult).Repositories[0].Status != "to_attach" {
		t.Fatal(preview)
	}
	if _, err := s.Execute(context.Background(), domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": false, "attach_repositories": true}}); err == nil {
		t.Fatal("invalid second connection did not fail the move")
	}
	if !reflect.DeepEqual(before, store.state) {
		t.Fatal("mid-move failure left the first attachment behind")
	}
	store.state.GitHubConnections[1].Connected = true
	moved := exec(t, s, domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": false, "attach_repositories": true}}).(domain.MoveFeatureResult)
	if moved.Feature.ProductID != "q" || len(store.state.Repositories) != 4 {
		t.Fatalf("repository was not attached: %+v", store.state.Repositories)
	}
	attached := store.state.Repositories[2]
	if attached.ProductID != "q" || attached.RegisteredRepositoryID != "registered" || attached.Role != "LIBRARY" || attached.Note != "shared package" || store.state.Features[0].Repositories[0] != attached.ID {
		t.Fatalf("attachment did not preserve source mapping: %+v %+v", attached, store.state.Features[0])
	}
	if store.state.HistoryLinks[0].ProductID != "q" || store.state.HistoryLinks[0].RepositoryID != attached.ID {
		t.Fatalf("manual history link was not remapped: %+v", store.state.HistoryLinks[0])
	}
	page, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "q"})
	if err != nil || len(page.Items) != 1 || page.Items[0].FeatureID != "f" || page.Items[0].RepositoryID != attached.ID {
		t.Fatalf("target merge request history: %+v %v", page, err)
	}
	oldPage, err := s.ListMergeRequests(context.Background(), domain.ListMergeRequestsRequest{ProductID: "p"})
	if err != nil || len(oldPage.Items) != 0 {
		t.Fatalf("old Product still lists moved Feature history: %+v %v", oldPage, err)
	}
	resume, err := s.Resume(context.Background(), "f")
	if err != nil || reflect.ValueOf(resume.(map[string]any)["feature"]).Field(0).Interface().(domain.Feature).ProductID != "q" {
		t.Fatalf("resume did not follow current Product: %+v %v", resume, err)
	}
}

func TestMoveFeaturePermissionsAndPrivateOwnerRule(t *testing.T) {
	store := &memoryStore{state: domain.EmptyState()}
	s := New(store)
	exec(t, s, domain.Command{Action: "create_product", ID: "p", Data: map[string]any{"name": "P"}})
	exec(t, s, domain.Command{Action: "create_product", ID: "q", Data: map[string]any{"name": "Q"}})
	exec(t, s, domain.Command{Action: "create_feature", ID: "f", ProductID: "p", Data: map[string]any{"title": "F", "goal": "G"}})
	base := auth.Principal{Kind: "human", Role: "member", Products: []string{"p", "q"}, Permissions: []string{"read", "write"}}
	limited := base
	limited.ID = "limited"
	limited.Products = []string{"p"}
	if _, err := s.Execute(auth.WithPrincipal(context.Background(), limited), domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": true, "attach_repositories": false}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing target right should look missing: %v", err)
	}
	store.state.Products[0].Visibility, store.state.Products[0].Owner, store.state.Products[0].Members = "private", "owner", []string{"member"}
	member := base
	member.ID = "member"
	if _, err := s.Execute(auth.WithPrincipal(context.Background(), member), domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": true, "attach_repositories": false}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-owner moved private Feature to shared Product: %v", err)
	}
	owner := base
	owner.ID = "owner"
	if _, err := s.Execute(auth.WithPrincipal(context.Background(), owner), domain.Command{Action: "move_feature", FeatureID: "f", ProductID: "q", Data: map[string]any{"dry_run": false, "attach_repositories": false}}); err != nil {
		t.Fatalf("source owner could not move private Feature: %v", err)
	}
}

func moveFeatureFixture(t *testing.T, store Store) (*Service, context.Context) {
	t.Helper()
	s := New(store)
	ctx := context.Background()
	privateReviewCreate(t, s, ctx, "old", "shared")
	privateReviewCreate(t, s, ctx, "new", "shared")
	if _, err := s.Execute(ctx, domain.Command{Action: "create_feature", ID: "moving", ProductID: "old", Actor: "test", Data: map[string]any{"title": "Move", "goal": "Move"}}); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func moveFeature(t *testing.T, s *Service, ctx context.Context, dry bool) (domain.MoveFeatureResult, error) {
	t.Helper()
	v, err := s.Execute(ctx, domain.Command{Action: "move_feature", Actor: "test", FeatureID: "moving", ProductID: "new", Data: map[string]any{"dry_run": dry, "attach_repositories": false}})
	if err != nil {
		return domain.MoveFeatureResult{}, err
	}
	return v.(domain.MoveFeatureResult), nil
}

func TestMoveFeatureOwnedRowsBlockersAndIdentityAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if _, err := s.Execute(ctx, domain.Command{Action: "create_integration", ID: "integration", FeatureID: "moving", Actor: "test", Data: map[string]any{"title": "Plan", "objective": "Plan"}}); err != nil {
			t.Fatal(err)
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			meta := func(id string) domain.Meta { return domain.Meta{ID: id, ProductID: "old", FeatureID: "moving"} }
			st.Memories = append(st.Memories, domain.Memory{Meta: meta("memory"), Kind: "question", Status: "open", Title: "Question", Question: &domain.QuestionDetails{Kind: "question", AskedBy: "test", AddressedTo: "owner"}})
			st.Gates = append(st.Gates, domain.Gate{Meta: meta("gate"), IntegrationIDs: []string{"integration"}, Result: "pending"})
			st.Checks = append(st.Checks, domain.Check{Meta: meta("check"), GateID: "gate"})
			st.Results = append(st.Results, domain.CheckResult{Meta: meta("result"), CheckID: "check", Result: "passed"})
			st.Findings = append(st.Findings, domain.Finding{Meta: meta("finding"), ResultID: "result", Status: "open"})
			st.HistoryLinks = append(st.HistoryLinks, domain.HistoryLink{Meta: meta("history")})
			st.ReviewSyncs = append(st.ReviewSyncs, domain.ReviewSync{Meta: meta("review"), IntegrationID: "integration", Status: "NO_FINDINGS_OBSERVED"})
			st.Operations = append(st.Operations, domain.ExternalOperation{Meta: meta("operation"), IntegrationID: "integration", Kind: "REFRESH_GIT", Status: "SUCCEEDED"})
			st.OperationSteps = append(st.OperationSteps, domain.OperationStep{Meta: meta("step"), OperationID: "operation", Status: "SUCCEEDED"})
			st.IntegrationExecutions = append(st.IntegrationExecutions, domain.IntegrationExecution{ID: "execution", ProductID: "old", IntegrationID: "integration", DesiredState: "ready", State: "running"})
			st.ExecutionEvents = append(st.ExecutionEvents, domain.ExecutionEvent{ID: "resolved-event", ProductID: "old", FeatureID: "moving", IntegrationID: "integration"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		before, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := moveFeature(t, s, ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(preview.BlockedBy) != 2 || preview.BlockedBy[0].Kind != "ExecutionEvents" || preview.BlockedBy[1].Kind != "IntegrationExecutions" {
			t.Fatalf("unexpected blockers: %+v", preview.BlockedBy)
		}
		if _, err := moveFeature(t, s, ctx, false); err == nil {
			t.Fatal("blocked move succeeded")
		}
		after, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatal("refused move changed state")
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			now := time.Now().UTC()
			st.IntegrationExecutions[0].State = "completed"
			st.ExecutionEvents[0].Resolution.ResolvedAt = &now
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := moveFeature(t, s, ctx, false); err != nil {
			t.Fatal(err)
		}
		after, err = store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, rows := range [][]struct{ id, product string }{
			{{after.Integrations[0].ID, after.Integrations[0].ProductID}}, {{after.Memories[0].ID, after.Memories[0].ProductID}}, {{after.Gates[0].ID, after.Gates[0].ProductID}}, {{after.Checks[0].ID, after.Checks[0].ProductID}}, {{after.Results[0].ID, after.Results[0].ProductID}}, {{after.Findings[0].ID, after.Findings[0].ProductID}}, {{after.HistoryLinks[0].ID, after.HistoryLinks[0].ProductID}}, {{after.ReviewSyncs[0].ID, after.ReviewSyncs[0].ProductID}}, {{after.Operations[0].ID, after.Operations[0].ProductID}}, {{after.OperationSteps[0].ID, after.OperationSteps[0].ProductID}}, {{after.IntegrationExecutions[0].ID, after.IntegrationExecutions[0].ProductID}}, {{after.ExecutionEvents[0].ID, after.ExecutionEvents[0].ProductID}},
		} {
			if rows[0].id == "" || rows[0].product != "new" {
				t.Fatalf("row did not move with ID: %+v", rows)
			}
		}
	})
}

func TestMoveFeatureOwnershipSearchAndProductReadsAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, moveFeatureSearchStore{Store: store})
		if _, err := s.Execute(ctx, domain.Command{Action: "create_feature", ID: "staying", ProductID: "old", Actor: "test", Data: map[string]any{"title": "Stay", "goal": "Stay"}}); err != nil {
			t.Fatal(err)
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: "moving-memory", ProductID: "old", FeatureID: "moving"}, Kind: "decision", Title: "Move target marker", Body: "Move target marker"}, domain.Memory{Meta: domain.Meta{ID: "staying-memory", ProductID: "old", FeatureID: "staying"}, Kind: "decision", Title: "Stay marker", Body: "Stay marker"}, domain.Memory{Meta: domain.Meta{ID: "shared-memory", ProductID: "old"}, Kind: "decision", Title: "Shared marker", Body: "Shared marker"})
			st.FeatureDependencies = append(st.FeatureDependencies, domain.FeatureDependency{Meta: domain.Meta{ID: "outgoing", ProductID: "old"}, FromFeatureID: "moving", ToFeatureID: "staying", Status: "accepted"}, domain.FeatureDependency{Meta: domain.Meta{ID: "incoming", ProductID: "old"}, FromFeatureID: "staying", ToFeatureID: "moving", Status: "accepted"})
			st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "shared-mr"}, RepositoryID: "unused", IntegrationID: ""})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := moveFeature(t, s, ctx, false); err != nil {
			t.Fatal(err)
		}
		st, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.Memories[0].ProductID != "new" || st.Memories[1].ProductID != "old" || st.Memories[2].ProductID != "old" {
			t.Fatalf("ownership or shared-row scope changed: %+v", st.Memories)
		}
		if st.FeatureDependencies[0].ProductID != "new" || st.FeatureDependencies[1].ProductID != "old" {
			t.Fatalf("dependency direction incorrect: %+v", st.FeatureDependencies)
		}
		if st.MergeRequestObservations[0].Meta.ProductID != "" {
			t.Fatalf("shared history moved: %+v", st.MergeRequestObservations[0])
		}
		newReader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "new-reader", Kind: "human", Role: "member", Products: []string{"new"}, Permissions: []string{"read"}})
		oldReader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "old-reader", Kind: "human", Role: "member", Products: []string{"old"}, Permissions: []string{"read"}})
		newState, err := s.State(newReader)
		if err != nil {
			t.Fatal(err)
		}
		oldState, err := s.State(oldReader)
		if err != nil {
			t.Fatal(err)
		}
		if len(newState.Features) != 1 || newState.Features[0].ID != "moving" || len(oldState.Features) != 1 || oldState.Features[0].ID != "staying" {
			t.Fatalf("Product feature visibility: new=%+v old=%+v", newState.Features, oldState.Features)
		}
		for _, tc := range []struct {
			ctx           context.Context
			product, want string
		}{{newReader, "new", "moving"}, {oldReader, "old", "staying"}} {
			page, err := s.ListMergeRequests(tc.ctx, domain.ListMergeRequestsRequest{ProductID: tc.product})
			if err != nil || len(page.Items) != 0 {
				t.Fatalf("list_merge_requests %s: %+v %v", tc.product, page, err)
			}
		}
		for _, tc := range []struct {
			ctx                context.Context
			product, query, id string
		}{{newReader, "new", "Move target marker", "moving-memory"}, {oldReader, "old", "Stay marker", "staying-memory"}} {
			got, err := s.SearchContext(tc.ctx, domain.ContextSearchRequest{ProductID: tc.product, Query: tc.query, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, item := range got.Items {
				if item.ID == tc.id || item.ID == "moving" && tc.id == "moving-memory" {
					found = true
				}
			}
			if !found {
				t.Fatalf("search %s missing expected Feature or memory: %+v", tc.product, got.Items)
			}
		}
		movedSearch, err := s.SearchContext(newReader, domain.ContextSearchRequest{ProductID: "new", Query: "Move", Limit: 10})
		if err != nil || len(movedSearch.Items) != 2 || movedSearch.Items[0].ID != "moving" || movedSearch.Items[1].ID != "moving-memory" {
			t.Fatalf("new Product search did not find moved Feature: %+v %v", movedSearch, err)
		}
		oldSearch, err := s.SearchContext(oldReader, domain.ContextSearchRequest{ProductID: "old", Query: "Move", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range oldSearch.Items {
			if item.ID == "moving" {
				t.Fatalf("old Product search found moved Feature: %+v", oldSearch.Items)
			}
		}
		if _, err := s.Resume(newReader, "moving"); err != nil {
			t.Fatal(err)
		}
	})
}

type moveFeatureSearchStore struct{ Store }

func (s moveFeatureSearchStore) SearchContext(ctx context.Context, q domain.ContextSearchRequest) (domain.ContextSearchResult, error) {
	st, err := s.Read(ctx)
	if err != nil {
		return domain.ContextSearchResult{}, err
	}
	out := domain.ContextSearchResult{Items: []domain.ContextCard{}}
	for _, f := range st.Features {
		if f.ProductID == q.ProductID && strings.Contains(strings.ToLower(f.Title+" "+f.Goal), strings.ToLower(q.Query)) {
			out.Items = append(out.Items, domain.ContextCard{ID: f.ID, Kind: "feature", ProductID: f.ProductID, Title: f.Title})
		}
	}
	for _, m := range st.Memories {
		if m.ProductID == q.ProductID && strings.Contains(strings.ToLower(m.Title+" "+m.Body), strings.ToLower(q.Query)) {
			out.Items = append(out.Items, domain.ContextCard{ID: m.ID, Kind: "memory", ProductID: m.ProductID, FeatureID: m.FeatureID, Title: m.Title})
		}
	}
	if len(out.Items) > q.Limit {
		out.Items = out.Items[:q.Limit]
	}
	return out, nil
}
func (s moveFeatureSearchStore) ContextExcerpt(context.Context, domain.ContextExcerptRequest) (domain.ContextExcerpt, error) {
	return domain.ContextExcerpt{}, nil
}
func (s moveFeatureSearchStore) GraphNeighbors(context.Context, domain.GraphNeighborsRequest) (domain.GraphNeighborsResult, error) {
	return domain.GraphNeighborsResult{}, nil
}

func TestMoveFeatureArchiveRestoreAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if _, err := s.Execute(ctx, domain.Command{Action: "update_feature", Actor: "test", FeatureID: "moving", Data: map[string]any{"status": "archived"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := moveFeature(t, s, ctx, false); err != nil {
			t.Fatal(err)
		}
		state, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if state.Features[0].Status != "archived" || state.Features[0].ArchivedFrom != "active" {
			t.Fatalf("archive provenance changed during move: %+v", state.Features[0])
		}
		if _, err := s.Execute(ctx, domain.Command{Action: "update_feature", Actor: "test", FeatureID: "moving", Data: map[string]any{"status": "active"}}); err != nil {
			t.Fatal(err)
		}
		state, err = store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if state.Features[0].ProductID != "new" || state.Features[0].Status != "active" || state.Features[0].ArchivedFrom != "" {
			t.Fatalf("restore did not recover pre-archive status: %+v", state.Features[0])
		}
	})
}

func TestMoveFeatureEventScopeAndPrivateProductVisibilityAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Events = append(st.Events, domain.Event{ID: "old-feature-event", Action: "update_feature", EntityID: "moving", FeatureID: "moving", ProductID: "old"})
			st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "hidden"}, Owner: "secret-owner", Visibility: "private", Name: "Hidden"})
			st.Events = append(st.Events, domain.Event{ID: "hidden-event", Action: "update_feature", EntityID: "hidden-feature", FeatureID: "hidden-feature", ProductID: "hidden"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := moveFeature(t, s, ctx, false); err != nil {
			t.Fatal(err)
		}
		newReader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "new-reader", Kind: "human", Role: "member", Products: []string{"new"}, Permissions: []string{"read"}})
		bothReader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "both-reader", Kind: "human", Role: "member", Products: []string{"old", "new"}, Permissions: []string{"read"}})
		oldReader := auth.WithPrincipal(context.Background(), auth.Principal{ID: "old-reader", Kind: "human", Role: "member", Products: []string{"old"}, Permissions: []string{"read"}})
		newState, err := s.State(newReader)
		if err != nil {
			t.Fatal(err)
		}
		oldState, err := s.State(oldReader)
		if err != nil {
			t.Fatal(err)
		}
		bothState, err := s.State(bothReader)
		if err != nil {
			t.Fatal(err)
		}
		contains := func(events []domain.Event, id string) bool {
			for _, event := range events {
				if event.ID == id {
					return true
				}
			}
			return false
		}
		if !contains(bothState.Events, "old-feature-event") || contains(newState.Events, "old-feature-event") || contains(oldState.Events, "old-feature-event") {
			t.Fatalf("moved Feature event needs both Products: both=%+v new=%+v old=%+v", bothState.Events, newState.Events, oldState.Events)
		}
		admin := auth.WithPrincipal(context.Background(), auth.Principal{ID: "instance-admin", Kind: "human", Role: "admin", Products: []string{"*"}, Permissions: []string{"read", "admin"}})
		adminState, err := s.State(admin)
		if err != nil {
			t.Fatal(err)
		}
		if contains(adminState.Events, "hidden-event") {
			t.Fatalf("private Product event leaked to instance administrator: %+v", adminState.Events)
		}
		if reader, ok := store.(referenceReader); ok {
			refs, err := reader.ReadReferences(admin, []string{"hidden-feature"})
			if err == nil && contains(refs.Events, "hidden-event") {
				t.Fatalf("private Product event leaked from ReadReferences: %+v", refs.Events)
			}
		}
	})
}

// The branch of an Integration is no evidence where it is the base branch.
func TestMoveFeaturePreviewUsesTargetBaseBranch(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		if err := store.Update(context.Background(), func(st *domain.State) error {
			st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: "source"}, Name: "Source", Visibility: "shared"}, domain.Product{Meta: domain.Meta{ID: "target"}, Name: "Target", Visibility: "shared"})
			st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: "moving", ProductID: "source"}, Title: "Moving", Status: "active"})
			st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: "work", ProductID: "source", FeatureID: "moving"}, Title: "Work", Status: "planned", Branches: []domain.Branch{{RepositoryID: "repo-source", Name: "release"}}})
			st.RegisteredRepositories = append(st.RegisteredRepositories, domain.RegisteredRepository{Meta: domain.Meta{ID: "registered"}, FullName: "group/app"})
			for product, base := range map[string]string{"source": "main", "target": "release"} {
				st.Repositories = append(st.Repositories, domain.Repository{Meta: domain.Meta{ID: "repo-" + product, ProductID: product}, RegisteredRepositoryID: "registered", Name: "group/app", Role: "APPLICATION"})
				st.RepositoryBindings = append(st.RepositoryBindings, domain.RepositoryBinding{Meta: domain.Meta{ID: "binding-" + product, ProductID: product}, RepositoryID: "repo-" + product, FullName: "group/app", Role: "APPLICATION", BaseBranch: base, DefaultBranch: "main"})
			}
			st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "mr"}, RegisteredRepositoryID: "registered", IID: 1, SourceBranch: "release"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		preview := exec(t, New(store), domain.Command{Action: "move_feature", FeatureID: "moving", ProductID: "target", Data: map[string]any{"dry_run": true}}).(domain.MoveFeatureResult)
		if !containsMergeRequestNumber(preview.UnlinkedMergeRequests, 1) {
			t.Fatalf("lost branch link is not in the preview: %+v", preview)
		}
		state, err := store.Read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if in := integration(&state, "work"); in.ProductID != "source" || in.Branches[0].RepositoryID != "repo-source" {
			t.Fatalf("preview changed the Integration: %+v", in)
		}
	})
}
