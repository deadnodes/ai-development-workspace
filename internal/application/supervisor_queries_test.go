package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
)

// This is the former Query path, retained as a byte-for-byte JSON oracle.
func oldSupervisorQuery(s *Service, ctx context.Context, name, id string) (any, error) {
	if name == "list_supervisor_orchestrators" {
		if id == "" {
			return nil, invalid("product_id required")
		}
		if err := authorize(ctx, "read", id); err != nil {
			return nil, err
		}
	}
	authoritative, err := s.readDerivedState(ctx)
	if err != nil {
		return nil, err
	}
	st, err := scopedState(ctx, authoritative)
	if err != nil {
		return nil, err
	}
	if name == "list_supervisor_orchestrators" {
		if !slices.ContainsFunc(st.Products, func(product domain.Product) bool { return product.ID == id }) {
			return nil, missing("product", id)
		}
		items := make([]domain.ExecutionHarness, 0)
		for _, group := range st.ExecutionGroups {
			if group.ProductID == id && group.ClosedAt == nil && group.OrchestratorHarness.Kind != "" && groupIdleOwnerVisible(ctx, group.Owner) {
				items = append(items, group.OrchestratorHarness)
			}
		}
		user := workUser(ctx)
		for _, registration := range authoritative.UserOrchestrators {
			if registration.UnregisteredAt == nil && (registration.UserID == user || workUserMatches(ctx, registration.UserID)) &&
				(registration.ProductID == id || registration.ProductID == "") && registrationVisible(&authoritative, registration, id) {
				items = append(items, registration.Harness)
			}
		}
		return map[string]any{"items": items}, nil
	}
	if name == "list_executions" {
		if !productExists(&st, id) {
			return nil, missing("product", id)
		}
		items := []domain.IntegrationExecution{}
		for _, ex := range st.IntegrationExecutions {
			if ex.ProductID == id {
				items = append(items, ex)
			}
		}
		return items, nil
	}
	var options struct {
		Cursor         string `json:"cursor"`
		Type           string `json:"type"`
		Limit          int    `json:"limit"`
		UnresolvedOnly bool   `json:"unresolved_only"`
		DueOnly        bool   `json:"due_only"`
	}
	productID := id
	if strings.HasPrefix(id, "{") {
		var envelope struct {
			ProductID      string `json:"product_id"`
			Cursor         string `json:"cursor"`
			Type           string `json:"type"`
			Limit          int    `json:"limit"`
			UnresolvedOnly bool   `json:"unresolved_only"`
			DueOnly        bool   `json:"due_only"`
		}
		if err := json.Unmarshal([]byte(id), &envelope); err != nil {
			return nil, invalid("invalid event query")
		}
		productID = envelope.ProductID
		options.Cursor = envelope.Cursor
		options.Type = envelope.Type
		options.Limit = envelope.Limit
		options.UnresolvedOnly = envelope.UnresolvedOnly
		options.DueOnly = envelope.DueOnly
	}
	if !productExists(&st, productID) {
		return nil, missing("product", productID)
	}
	if options.Limit < 0 || options.Limit > 100 {
		return nil, invalid("limit must be between 1 and 100")
	}
	if options.Limit == 0 {
		options.Limit = 100
	}
	items := []domain.ExecutionEvent{}
	product := productByID(st, productID)
	now := time.Now().UTC()
	var cursorTime time.Time
	var cursorID string
	if options.Cursor != "" {
		var ok bool
		cursorTime, cursorID, ok = parseExecutionEventCursor(options.Cursor)
		if !ok {
			return nil, invalid("invalid cursor")
		}
	}
	for _, ev := range st.ExecutionEvents {
		if ev.ProductID != productID {
			continue
		}
		if options.Type != "" && ev.Type != options.Type {
			continue
		}
		if !executionEventVisibleTo(ctx, &st, ev) {
			continue
		}
		if options.UnresolvedOnly && ev.Resolution.ResolvedAt != nil {
			continue
		}
		if options.Cursor != "" && (ev.CreatedAt.Before(cursorTime) || ev.CreatedAt.Equal(cursorTime) && ev.ID <= cursorID) {
			continue
		}
		if options.DueOnly && (ev.Resolution.ResolvedAt != nil || ev.Delivery.Terminal || now.Before(ev.Delivery.NextAttemptAt) || !groupWakeCurrent(&authoritative, ev) || (domain.IsGroupIdleEvent(ev.Type) && !groupIdleEventCurrent(&authoritative, ev, now))) {
			continue
		}
		ev.OrchestratorSkill = ""
		ev.GroupIdleEpisode = ""
		if product != nil && product.AgentRoles != nil {
			ev.OrchestratorSkill = product.AgentRoles.OrchestratorSkill
		}
		items = append(items, ev)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	return executionEventPage(items, options.Limit, options.DueOnly)
}

func supervisorFixture(t *testing.T) (*Service, *persistence.SQLiteStore) {
	t.Helper()
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "supervisor.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	past := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	future := time.Date(2040, 1, 2, 0, 0, 0, 0, time.UTC)
	one, two := int64(1), int64(2)
	fence, timeout := uint64(7), 23
	err = store.Update(ctx, func(st *domain.State) error {
		st.Products = []domain.Product{
			{Meta: domain.Meta{ID: "p"}, Name: "Public", AgentRoles: &domain.AgentRoles{OrchestratorSkill: "role-p"}},
			{Meta: domain.Meta{ID: "private"}, Name: "Private", Visibility: "private", Owner: "alice", Members: []string{"bob"}},
			{Meta: domain.Meta{ID: "other"}, Name: "Other"},
		}
		st.Integrations = []domain.Integration{
			{Meta: domain.Meta{ID: "i-a", ProductID: "p"}, Status: "planned", Assignee: "alice"},
			{Meta: domain.Meta{ID: "i-b", ProductID: "p"}, Status: "planned", Assignee: "bob"},
			{Meta: domain.Meta{ID: "i-c", ProductID: "private"}, Status: "planned", Assignee: "alice"},
		}
		st.IntegrationExecutions = []domain.IntegrationExecution{
			{ID: "ex-a", ProductID: "p", IntegrationID: "i-a", State: "blocked", DesiredState: "ready", LeaseUntil: &past, LastHeartbeat: &past, LastProgress: &past, ClaimedAt: &past, TurnEndAt: &past, BlockerFence: &fence, StalledTimeoutSeconds: &timeout, Reconciliation: domain.ExecutionReconciliation{Since: &past}},
			{ID: "ex-c", ProductID: "private", IntegrationID: "i-c", State: "unassigned", DesiredState: "ready"},
		}
		st.ExecutionGroups = []domain.ExecutionGroup{
			{ID: "g-a", ProductID: "p", Owner: "alice", OrchestratorHarness: domain.ExecutionHarness{Kind: "codex", SessionRef: "a"}, Revisions: []domain.ExecutionGroupRevision{{Revision: 1}}},
			{ID: "g-b", ProductID: "p", Owner: "bob", OrchestratorHarness: domain.ExecutionHarness{Kind: "codex", SessionRef: "b"}, Revisions: []domain.ExecutionGroupRevision{{Revision: 1}}},
		}
		st.UserOrchestrators = []domain.UserOrchestrator{
			{Meta: domain.Meta{ID: "r-a", ProductID: "p"}, UserID: "alice", Products: []string{"p"}, Harness: domain.ExecutionHarness{Kind: "codex", SessionRef: "user-a"}},
			{Meta: domain.Meta{ID: "r-b", ProductID: "p"}, UserID: "bob", Products: []string{"p"}, Harness: domain.ExecutionHarness{Kind: "codex", SessionRef: "user-b"}},
			{Meta: domain.Meta{ID: "r-c"}, UserID: "alice", Products: []string{"other"}, Harness: domain.ExecutionHarness{Kind: "codex", SessionRef: "user-other"}},
			{Meta: domain.Meta{ID: "r-d"}, UserID: "mallory", Products: []string{"*"}, Harness: domain.ExecutionHarness{Kind: "codex", SessionRef: "user-outside"}},
		}
		st.ExecutionEvents = []domain.ExecutionEvent{
			{ID: "e-3", ProductID: "p", IntegrationID: "i-a", Type: "execution_lost", CreatedAt: past.Add(3 * time.Hour), Delivery: domain.ExecutionEventDelivery{NextAttemptAt: past, LastAttemptAt: &past, AcknowledgedAt: &past}, Resolution: domain.ExecutionEventResolution{ResolvedAt: &past}, QuestionIDs: []string{}, GroupIDs: []string{}},
			{ID: "e-1", ProductID: "p", IntegrationID: "i-a", Type: "execution_lost", CreatedAt: past, Delivery: domain.ExecutionEventDelivery{NextAttemptAt: past, LastAttemptAt: &past, AcknowledgedAt: &past}, QuestionIDs: []string{"q"}, ReadQuestionIDs: []string{"q"}, GroupIDs: []string{"g-a"}, Acknowledgements: []domain.ExecutionEventAck{{DeliveryID: "d", At: past}}},
			{ID: "e-2", ProductID: "p", IntegrationID: "i-b", Type: "execution_stalled", CreatedAt: past.Add(time.Hour), Delivery: domain.ExecutionEventDelivery{NextAttemptAt: future}},
			{ID: "e-4", ProductID: "p", Owner: "alice", Type: domain.EventGroupIdle, WakeTarget: domain.ExecutionWakeTarget{GroupID: "g-a"}, CreatedAt: past.Add(4 * time.Hour), GroupIdle: &domain.ExecutionGroupIdlePayload{Members: []domain.ExecutionGroupIdleMember{{IntegrationID: "i-a", SecondsSinceLastProgress: &one, SecondsSinceHeartbeat: &two, ProgressClockAt: &past}}}, Delivery: domain.ExecutionEventDelivery{NextAttemptAt: past}},
			{ID: "e-5", ProductID: "p", Type: domain.EventFeatureUnstaffed, CreatedAt: past.Add(5 * time.Hour), FeatureUnstaffed: &domain.ExecutionFeatureUnstaffedPayload{Integrations: []domain.ExecutionFeatureUnstaffedIntegration{{ID: "i-a"}}}, Delivery: domain.ExecutionEventDelivery{NextAttemptAt: past}},
			{ID: "e-6", ProductID: "p", Owner: "alice", Type: "work_available", CreatedAt: past.Add(6 * time.Hour), Delivery: domain.ExecutionEventDelivery{NextAttemptAt: past}},
			{ID: "e-7", ProductID: "private", IntegrationID: "i-c", Type: "execution_lost", CreatedAt: past.Add(7 * time.Hour)},
		}
		group := &st.ExecutionGroups[0]
		group.CreatedAt, group.TurnEndAt = past, &past
		group.MemberIntegrationIDs = []string{"i-a"}
		group.Revisions[0].CreatedAt = past
		group.Revisions[0].MemberIntegrationIDs = []string{"i-a"}
		evaluation, members := evaluateGroupIdle(st, *group, time.Now().UTC())
		idle := &st.ExecutionEvents[3]
		idle.WakeTarget = groupWakeTarget(*group)
		idle.GroupIdle.GroupID = group.ID
		idle.GroupIdle.GroupActivityAt = evaluation.GroupActivityAt
		idle.GroupIdleEpisode = groupIdleEpisode(idle.Type, evaluation, members)
		stale := *idle
		stale.ID, stale.GroupIdleEpisode = "e-8", "stale-episode"
		st.ExecutionEvents = append(st.ExecutionEvents, stale)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return New(store), store
}

func supervisorContexts() map[string]context.Context {
	base := context.Background()
	principal := func(id, owner, kind, role string, products, permissions []string) context.Context {
		return auth.WithPrincipal(base, auth.Principal{ID: id, Owner: owner, Kind: kind, Role: role, Products: products, Permissions: permissions})
	}
	return map[string]context.Context{
		"local":     base,
		"bootstrap": principal("service/bootstrap", "", "service", "admin", []string{"*"}, []string{"admin"}),
		"admin":     principal("admin", "", "human", "admin", []string{"*"}, []string{"admin"}),
		"alice":     principal("alice", "", "human", "member", []string{"p", "private"}, []string{"read"}),
		"agent":     principal("agent-a", "alice", "agent", "member", []string{"p"}, []string{"read"}),
		"bob":       principal("bob", "", "human", "member", []string{"p", "private"}, []string{"read"}),
		"foreign":   principal("mallory", "", "human", "member", []string{"p", "private"}, []string{"read"}),
	}
}

func compareSupervisorQuery(t *testing.T, s *Service, ctx context.Context, name, id string) any {
	t.Helper()
	got, gotErr := s.Query(ctx, name, id)
	want, wantErr := oldSupervisorQuery(s, ctx, name, id)
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || (gotErr != nil && wantErr != nil && (errors.Is(gotErr, ErrValidation) != errors.Is(wantErr, ErrValidation) || errors.Is(gotErr, ErrNotFound) != errors.Is(wantErr, ErrNotFound) || errors.Is(gotErr, auth.ErrForbidden) != errors.Is(wantErr, auth.ErrForbidden))) {
		t.Fatalf("%s %s: error got %v, want %v", name, id, gotErr, wantErr)
	}
	a, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("%s %s: got %s, want %s", name, id, a, b)
	}
	return got
}

func TestSupervisorQueriesMatchOldPath(t *testing.T) {
	s, _ := supervisorFixture(t)
	for label, ctx := range supervisorContexts() {
		t.Run(label, func(t *testing.T) {
			for _, product := range []string{"p", "private", "other", "missing"} {
				compareSupervisorQuery(t, s, ctx, "list_executions", product)
				compareSupervisorQuery(t, s, ctx, "list_supervisor_orchestrators", product)
			}
			compareSupervisorQuery(t, s, ctx, "list_supervisor_orchestrators", "")
			for _, query := range []string{
				"p", "private", "other", "missing", `{"product_id":"p","limit":2}`, `{"product_id":"p","type":"execution_lost"}`,
				`{"product_id":"p","unresolved_only":true}`, `{"product_id":"p","due_only":true}`, `{"product_id":"p","type":"group_idle"}`,
				`{"product_id":"p","type":"feature_unstaffed"}`, `{"product_id":"p","limit":101}`, `{"product_id":"p","limit":-1}`,
				`{"product_id":"p","cursor":"bad"}`, `{"product_id":"p","limit":"bad"}`, `{"product_id":`,
			} {
				compareSupervisorQuery(t, s, ctx, "list_execution_events", query)
			}
			cursor := ""
			for page := 0; page < 10; page++ {
				query, _ := json.Marshal(map[string]any{"product_id": "p", "limit": 2, "cursor": cursor})
				value := compareSupervisorQuery(t, s, ctx, "list_execution_events", string(query))
				if value == nil {
					break
				}
				next := value.(map[string]any)["next_cursor"].(string)
				if next == "" {
					break
				}
				cursor = next
			}
		})
	}
}

func TestSupervisorDueOnlyCurrentIdle(t *testing.T) {
	s, _ := supervisorFixture(t)
	page := compareSupervisorQuery(t, s, supervisorContexts()["alice"], "list_execution_events", `{"product_id":"p","due_only":true}`).(map[string]any)
	ids := map[string]bool{}
	for _, event := range page["items"].([]domain.ExecutionEvent) {
		ids[event.ID] = true
	}
	if !ids["e-4"] || ids["e-8"] {
		t.Fatalf("current idle event missing or stale event present: %v", ids)
	}
}

func supervisorEventsFixture(t *testing.T, events []domain.ExecutionEvent) *Service {
	t.Helper()
	store, err := persistence.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Update(context.Background(), func(st *domain.State) error {
		st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "Public"}}
		st.Integrations = []domain.Integration{{Meta: domain.Meta{ID: "i-a", ProductID: "p"}, Status: "planned", Assignee: "alice"}}
		st.ExecutionEvents = events
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return New(store)
}

func TestSupervisorDueOnlyBytePages(t *testing.T) {
	now := time.Now().UTC()
	largeReason := strings.Repeat("&", domain.MaxExecutionEventPageBytes)
	s := supervisorEventsFixture(t, []domain.ExecutionEvent{
		{ID: "third", ProductID: "p", IntegrationID: "i-a", Type: "execution_continuation_required", CreatedAt: now.Add(3 * time.Second), Reason: strings.Repeat("&", 90000)},
		{ID: "large", ProductID: "p", IntegrationID: "i-a", Type: "execution_continuation_required", CreatedAt: now, Reason: largeReason},
		{ID: "second", ProductID: "p", IntegrationID: "i-a", Type: "execution_continuation_required", CreatedAt: now.Add(2 * time.Second), Reason: strings.Repeat("&", 90000)},
		{ID: "first", ProductID: "p", IntegrationID: "i-a", Type: "execution_continuation_required", CreatedAt: now.Add(time.Second), Reason: strings.Repeat("&", 90000)},
	})
	cursor, ids, pages := "", []string{}, 0
	for {
		query, _ := json.Marshal(map[string]any{"product_id": "p", "due_only": true, "limit": 10, "cursor": cursor})
		page := compareSupervisorQuery(t, s, supervisorContexts()["alice"], "list_execution_events", string(query)).(map[string]any)
		raw, err := json.Marshal(page)
		if err != nil || len(raw)+1 > domain.MaxExecutionEventPageBytes {
			t.Fatalf("page size %d: %v", len(raw), err)
		}
		items := page["items"].([]domain.ExecutionEvent)
		if len(items) == 0 {
			t.Fatal("empty page")
		}
		for _, event := range items {
			ids = append(ids, event.ID)
			if event.ID == "large" && (event.Reason != "" || event.Type != "execution_continuation_required") {
				t.Fatal("oversized first event was not compacted")
			}
		}
		pages++
		cursor = page["next_cursor"].(string)
		if cursor == "" {
			break
		}
		if pages > 4 {
			t.Fatal("cursor did not finish")
		}
	}
	if pages < 2 || !slices.Equal(ids, []string{"large", "first", "second", "third"}) {
		t.Fatalf("byte pages = %d, ids = %v", pages, ids)
	}
}

func TestSupervisorEventOrderAndLimit(t *testing.T) {
	when := time.Date(2020, 1, 3, 0, 0, 0, 0, time.UTC)
	s := supervisorEventsFixture(t, []domain.ExecutionEvent{
		{ID: "z", ProductID: "p", IntegrationID: "i-a", CreatedAt: when.Add(time.Second)},
		{ID: "b", ProductID: "p", IntegrationID: "i-a", CreatedAt: when},
		{ID: "c", ProductID: "p", IntegrationID: "i-a", CreatedAt: when.Add(2 * time.Second)},
		{ID: "a", ProductID: "p", IntegrationID: "i-a", CreatedAt: when},
	})
	cursor, ids := "", []string{}
	for range 2 {
		query, _ := json.Marshal(map[string]any{"product_id": "p", "limit": 2, "cursor": cursor})
		page := compareSupervisorQuery(t, s, supervisorContexts()["alice"], "list_execution_events", string(query)).(map[string]any)
		for _, event := range page["items"].([]domain.ExecutionEvent) {
			ids = append(ids, event.ID)
		}
		cursor = page["next_cursor"].(string)
	}
	if cursor != "" || !slices.Equal(ids, []string{"a", "b", "z", "c"}) {
		t.Fatalf("ordered pages = %v, cursor = %q", ids, cursor)
	}
}

type noReadSupervisorStore struct{ *persistence.SQLiteStore }

func (*noReadSupervisorStore) Read(context.Context) (domain.State, error) {
	return domain.State{}, errors.New("Read called")
}

func TestSupervisorQueriesUseView(t *testing.T) {
	_, sqlite := supervisorFixture(t)
	s := New(&noReadSupervisorStore{sqlite})
	for _, name := range []string{"list_execution_events", "list_executions", "list_supervisor_orchestrators"} {
		if _, err := s.Query(context.Background(), name, "p"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func mutateAnswer(v reflect.Value) {
	if !v.IsValid() {
		return
	}
	for v.Kind() == reflect.Interface {
		copy := reflect.New(v.Elem().Type()).Elem()
		copy.Set(v.Elem())
		mutateAnswer(copy)
		v.Set(copy)
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			mutateAnswer(v.Elem())
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			mutateAnswer(v.Index(i))
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			item := reflect.New(v.Type().Elem()).Elem()
			item.Set(v.MapIndex(key))
			mutateAnswer(item)
			v.SetMapIndex(key, item)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) && v.CanSet() {
			v.Set(reflect.ValueOf(v.Interface().(time.Time).Add(time.Hour)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).CanSet() {
				mutateAnswer(v.Field(i))
			}
		}
	case reflect.String:
		if v.CanSet() {
			v.SetString("changed")
		}
	case reflect.Bool:
		if v.CanSet() {
			v.SetBool(!v.Bool())
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if v.CanSet() {
			v.SetInt(v.Int() + 1)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if v.CanSet() {
			v.SetUint(v.Uint() + 1)
		}
	}
}

func TestSupervisorAnswersDoNotAliasSQLiteView(t *testing.T) {
	s, store := supervisorFixture(t)
	before, err := store.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"list_execution_events", "list_executions", "list_supervisor_orchestrators"} {
		answer, err := s.Query(context.Background(), name, "p")
		if err != nil {
			t.Fatal(err)
		}
		value := reflect.New(reflect.TypeOf(answer)).Elem()
		value.Set(reflect.ValueOf(answer))
		mutateAnswer(value)
	}
	var after domain.State
	if err := store.View(context.Background(), func(st *domain.State) error { after = *st; return nil }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("answer mutated borrowed SQLite state")
	}
}

func TestSupervisorQueriesRaceWithSQLiteWrites(t *testing.T) {
	s, store := supervisorFixture(t)
	ctx := context.Background()
	answer, err := s.Query(ctx, "list_execution_events", "p")
	if err != nil {
		t.Fatal(err)
	}
	questions := answer.(map[string]any)["items"].([]domain.ExecutionEvent)[0].QuestionIDs
	var group sync.WaitGroup
	group.Add(3)
	go func() {
		defer group.Done()
		for i := 0; i < 10000; i++ {
			questions[0] = fmt.Sprint(i)
		}
	}()
	go func() {
		defer group.Done()
		for i := 0; i < 40; i++ {
			if err := store.Update(ctx, func(st *domain.State) error {
				st.Products[0].Description = fmt.Sprint(i)
				st.ExecutionEvents[1].QuestionIDs[0] = fmt.Sprint(i)
				return nil
			}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	go func() {
		defer group.Done()
		for i := 0; i < 40; i++ {
			for _, name := range []string{"list_execution_events", "list_executions", "list_supervisor_orchestrators"} {
				answer, err := s.Query(ctx, name, "p")
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := json.Marshal(answer); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}()
	group.Wait()
}
