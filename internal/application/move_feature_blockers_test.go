package application

import (
	"reflect"
	"testing"
	"time"

	"releasecontrol/internal/domain"
)

// The rows are synthetic and real stores reject some of them, so the plan is
// checked on the memory store; the plan reads State the same way for every store.
func TestMoveFeatureEveryBlockingCollection(t *testing.T) {
	{
		var store Store = &memoryStore{state: domain.EmptyState()}
		s, ctx := moveFeatureFixture(t, store)
		if _, err := s.Execute(ctx, domain.Command{Action: "create_integration", Actor: "test", ID: "owned-integration", FeatureID: "moving", Data: map[string]any{"title": "Plan", "objective": "Plan"}}); err != nil {
			t.Fatal(err)
		}
		stateType := reflect.TypeOf(domain.State{})
		rows := map[string]bool{}
		for i := 0; i < stateType.NumField(); i++ {
			name := stateType.Field(i).Name
			if moveFeatureCollections[name] == moveBlocked {
				rows[name] = true
			}
		}
		for name, policy := range moveFeatureCollections {
			if policy == moveBlocked && !rows[name] {
				t.Errorf("blocking collection %s has no test row", name)
			}
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			v := reflect.ValueOf(st).Elem()
			for i := 0; i < v.NumField(); i++ {
				field := v.Field(i)
				name := v.Type().Field(i).Name
				if moveFeatureCollections[name] != moveBlocked {
					continue
				}
				row := reflect.New(field.Type().Elem()).Elem()
				setMoveFeatureReferences(row, "moving")
				setMoveFeatureIDs(row, name)
				if name == "ExecutionGroups" {
					row.Set(reflect.ValueOf(domain.ExecutionGroup{ID: "block-group", ProductID: "old", Name: "block-group", MemberIntegrationIDs: []string{"owned-integration"}, Revisions: []domain.ExecutionGroupRevision{{Revision: 1, MemberIntegrationIDs: []string{"owned-integration"}}}}))
				}
				field.Set(reflect.Append(field, row))
			}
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
		got := map[string]int{}
		for _, item := range preview.BlockedBy {
			got[item.Kind] += item.Count
		}
		for name := range rows {
			if got[name] != 1 {
				t.Errorf("dry run blocker %s = %d, want 1", name, got[name])
			}
		}
		if len(got) != len(rows) {
			t.Errorf("unexpected blocker rows: %+v", got)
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
	}
}

func setMoveFeatureIDs(v reflect.Value, label string) {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < v.NumField(); i++ {
		f, name := v.Field(i), v.Type().Field(i).Name
		if !f.CanSet() {
			continue
		}
		if f.Kind() == reflect.String && name == "ID" {
			f.SetString("block-" + label)
			continue
		}
		if f.Kind() == reflect.String && name == "ProductID" {
			f.SetString("old")
		}
		if f.Kind() == reflect.String && name == "Name" {
			f.SetString("block-" + label)
		}
		if f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.String && (name == "IntegrationIDs" || name == "MemberIntegrationIDs") {
			f.Set(reflect.ValueOf([]string{"owned-integration"}))
			continue
		}
		if f.Kind() == reflect.Struct || f.Kind() == reflect.Pointer {
			setMoveFeatureIDs(f, label)
		}
	}
}

func setMoveFeatureReferences(v reflect.Value, featureID string) {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if !f.CanSet() && !f.CanInterface() {
			continue
		}
		name := v.Type().Field(i).Name
		if f.CanSet() && f.Kind() == reflect.String && name == "FeatureID" {
			f.SetString(featureID)
		}
		if f.CanSet() && f.Kind() == reflect.String && name == "IntegrationID" {
			f.SetString("owned-integration")
		}
		if f.CanSet() && f.Kind() == reflect.String && name == "State" {
			f.SetString("running")
		}
		if f.Kind() == reflect.Struct || f.Kind() == reflect.Pointer {
			setMoveFeatureReferences(f, featureID)
		}
	}
}

func TestMoveFeatureExecutionAndEventBlockersAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if _, err := s.Execute(ctx, domain.Command{Action: "create_integration", Actor: "test", ID: "owned-integration", FeatureID: "moving", Data: map[string]any{"title": "Plan", "objective": "Plan"}}); err != nil {
			t.Fatal(err)
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			st.IntegrationExecutions = append(st.IntegrationExecutions, domain.IntegrationExecution{ID: "running", ProductID: "old", IntegrationID: "owned-integration", DesiredState: "ready", State: "running"})
			st.ExecutionEvents = append(st.ExecutionEvents, domain.ExecutionEvent{ID: "open", ProductID: "old", FeatureID: "moving", IntegrationID: "owned-integration"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		preview, err := moveFeature(t, s, ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(preview.BlockedBy) != 2 {
			t.Fatalf("unfinished execution rows did not block: %+v", preview.BlockedBy)
		}
		// The lease is still held after the Integration reached the desired status.
		if err := store.Update(ctx, func(st *domain.State) error { st.Integrations[0].Status = "ready"; return nil }); err != nil {
			t.Fatal(err)
		}
		for state, blocks := range map[string]bool{"running": true, "waiting_external": true, "blocked": true, "paused": true, "stalled": true, "lost": false, "exited_incomplete": false, "unassigned": false, "cancelled": false, "completed": false} {
			if got := !integrationExecutionFinished(&domain.State{Integrations: []domain.Integration{{Meta: domain.Meta{ID: "i"}, Status: "ready"}}}, domain.IntegrationExecution{IntegrationID: "i", DesiredState: "ready", State: state}); got != blocks {
				t.Errorf("%s execution blocks = %v, want %v", state, got, blocks)
			}
		}
		before, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := moveFeature(t, s, ctx, false); err == nil {
			t.Fatal("unfinished execution move succeeded")
		}
		after, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatal("refused execution move changed state")
		}
		if err := store.Update(ctx, func(st *domain.State) error {
			now := time.Now().UTC()
			st.IntegrationExecutions[0].State = "completed"
			st.ExecutionEvents[0].Resolution.ResolvedAt = &now
			st.ExecutionEvents = append(st.ExecutionEvents, domain.ExecutionEvent{ID: "resolved", ProductID: "old", FeatureID: "moving", IntegrationID: "owned-integration", Resolution: domain.ExecutionEventResolution{ResolvedAt: &now}})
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
		if after.IntegrationExecutions[0].ProductID != "new" || after.ExecutionEvents[0].ProductID != "new" || after.ExecutionEvents[1].ProductID != "new" {
			t.Fatalf("finished rows did not move: %+v %+v", after.IntegrationExecutions, after.ExecutionEvents)
		}
	})
}

func TestMoveFeatureIgnoresSharedHistoryRowsAcrossStores(t *testing.T) {
	privateReviewStores(t, func(t *testing.T, store Store) {
		s, ctx := moveFeatureFixture(t, store)
		if err := store.Update(ctx, func(st *domain.State) error {
			st.MergeRequestObservations = append(st.MergeRequestObservations, domain.MergeRequestObservation{Meta: domain.Meta{ID: "shared-mr"}})
			st.BaseCommits = append(st.BaseCommits, domain.BaseCommit{Meta: domain.Meta{ID: "shared-base"}})
			st.RepositoryHistorySyncs = append(st.RepositoryHistorySyncs, domain.RepositoryHistorySync{Meta: domain.Meta{ID: "shared-sync"}})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		preview, err := moveFeature(t, s, ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range preview.BlockedBy {
			t.Fatalf("shared row blocked: %+v", b)
		}
		for _, m := range preview.Moves {
			if m.Kind == "MergeRequestObservations" || m.Kind == "BaseCommits" || m.Kind == "RepositoryHistorySyncs" {
				t.Fatalf("shared row counted as moved: %+v", m)
			}
		}
		if _, err := moveFeature(t, s, ctx, false); err != nil {
			t.Fatal(err)
		}
		after, err := store.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if after.MergeRequestObservations[0].ProductID != "" || after.BaseCommits[0].ProductID != "" || after.RepositoryHistorySyncs[0].ProductID != "" {
			t.Fatal("shared history scope changed")
		}
	})
}

func TestMoveFeatureGateWithEnvironmentBlocks(t *testing.T) {
	var store Store = &memoryStore{state: domain.EmptyState()}
	s, ctx := moveFeatureFixture(t, store)
	for environment, blocks := range map[string]bool{"": false, "stage": true} {
		if err := store.Update(ctx, func(st *domain.State) error {
			st.Gates = []domain.Gate{{Meta: domain.Meta{ID: "gate", ProductID: "old", FeatureID: "moving"}, Title: "Check", Blocking: true, EnvironmentID: environment}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		preview, err := moveFeature(t, s, ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(preview.BlockedBy) > 0; got != blocks {
			t.Fatalf("environment %q: blocked=%+v", environment, preview.BlockedBy)
		}
	}
}
