package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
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

// The former query body is the full-state reference.
func (s *Service) oldWorkQuery(ctx context.Context, name, input string) (any, error) {
	if err := authorize(ctx, "read", ""); err != nil {
		return nil, err
	}
	var options workQueryInput
	if name != "get_question" && input != "" {
		if !strings.HasPrefix(input, "{") {
			options.ProductID = input
		} else if err := json.Unmarshal([]byte(input), &options); err != nil {
			return nil, invalid("invalid work query")
		}
	}
	if options.Limit < 0 || options.Limit > 100 {
		return nil, invalid("limit must be between 1 and 100")
	}
	if options.Limit == 0 {
		options.Limit = 25
	}
	var output any
	err := s.view(ctx, func(raw *domain.State) error {
		st, err := oldScopedState(ctx, *raw)
		if err != nil {
			return err
		}
		visible := func(productID string) bool { return productExists(&st, productID) }
		if options.ProductID != "" && !visible(options.ProductID) {
			return missing("product", options.ProductID)
		}
		if options.FeatureID != "" {
			parent := feature(&st, options.FeatureID)
			if parent == nil || options.ProductID != "" && parent.ProductID != options.ProductID {
				return missing("feature", options.FeatureID)
			}
		}
		user, now := workUser(ctx), nowUTC()
		switch name {
		case "get_question":
			question := questionByID(&st, input)
			if question == nil {
				return missing("question", input)
			}
			output = presentQuestion(&st, *question, now, ctx)
		case "list_questions":
			if options.Kind != "" && !slices.Contains([]string{"question", "conflict", "decision", "owner_action"}, options.Kind) {
				return invalid("invalid question kind")
			}
			if options.Status == "" {
				options.Status = "open"
			}
			if !domain.ValidStatus("question", options.Status) {
				return invalid("invalid question status")
			}
			me := options.AddressedTo == "" || options.AddressedTo == "me"
			if me {
				options.AddressedTo = user
			}
			cursorTime, cursorID, valid := parseExecutionEventCursor(options.Cursor)
			if options.Cursor != "" && !valid {
				return invalid("invalid question cursor")
			}
			rows := []domain.Memory{}
			for _, memory := range st.Memories {
				if memory.Kind == "question" && memory.Question != nil && memory.Status == options.Status && (memory.Question.AddressedTo == options.AddressedTo || me && workUserMatches(ctx, memory.Question.AddressedTo)) && (options.Kind == "" || memory.Question.Kind == options.Kind) && (options.ProductID == "" || memory.ProductID == options.ProductID) && (options.FeatureID == "" || memory.FeatureID == options.FeatureID) && (memory.CreatedAt.After(cursorTime) || memory.CreatedAt.Equal(cursorTime) && memory.ID > cursorID) {
					if memory.Status == "open" && memory.Question.DecisionFor == "idea_promotion" && !decisionMatches(&memory, feature(&st, memory.FeatureID), nil) {
						continue
					}
					rows = append(rows, memory)
				}
			}
			sort.Slice(rows, func(left, right int) bool {
				if rows[left].CreatedAt.Equal(rows[right].CreatedAt) {
					return rows[left].ID < rows[right].ID
				}
				return rows[left].CreatedAt.Before(rows[right].CreatedAt)
			})
			next := ""
			if len(rows) > options.Limit {
				rows = rows[:options.Limit]
				last := rows[len(rows)-1]
				next = last.CreatedAt.Format(time.RFC3339Nano) + "|" + last.ID
			}
			items := make([]questionView, 0, len(rows))
			for _, row := range rows {
				items = append(items, presentQuestion(&st, row, now, ctx))
			}
			output = map[string]any{"items": items, "next_cursor": next}
		case "get_dependency_graph":
			if options.ProductID == "" {
				return invalid("product_id is required")
			}
			output = dependencyGraph(raw, options, visible)
		case "next_work":
			items, skipped := []workItem{}, []workItem{}
			if user != "" {
				items, skipped = nextWorkForContext(ctx, raw, user, options.ProductID, visible, options.Limit)
			}
			output = map[string]any{"product_id": options.ProductID, "items": items, "skipped": skipped}
		case "status_overview":
			output = statusOverview(ctx, &st, user, options.ProductID, now)
		default:
			return fmt.Errorf("unknown work query: %s", name)
		}
		return nil
	})
	if err == nil && name == "get_question" {
		if scoped, ok := s.store.(interface {
			UpdateScoped(context.Context, domain.StateMutationScope, func(*domain.State) error) error
		}); ok {
			reader := workUser(ctx)
			err = scoped.UpdateScoped(ctx, domain.StateMutationScope{MutableCollections: []string{"execution_events"}, AppendCollections: []string{"events"}}, func(st *domain.State) error {
				resolveQuestionContinuationRead(ctx, st, input, reader, nowUTC())
				return nil
			})
		}
	}
	return output, err
}

func workQueryFixture(t *testing.T) (*Service, *persistence.SQLiteStore) {
	t.Helper()
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "work.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	err = store.Update(ctx, func(st *domain.State) error {
		for _, product := range []struct{ id, visibility, owner string }{{"public", "", "owner"}, {"private", "private", "owner"}} {
			st.Products = append(st.Products, domain.Product{Meta: domain.Meta{ID: product.id}, Name: product.id, Visibility: product.visibility, Owner: product.owner, Members: []string{"member"}})
			id := product.id
			st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: id + "-feature", ProductID: id, CreatedAt: base, UpdatedAt: base}, Title: id + " feature", Status: "ready_for_execution"})
			st.Integrations = append(st.Integrations, domain.Integration{Meta: domain.Meta{ID: id + "-integration", ProductID: id, FeatureID: id + "-feature"}, Title: id + " integration", Status: "planned", Assignee: "owner"})
			st.Findings = append(st.Findings, domain.Finding{Meta: domain.Meta{ID: id + "-finding", ProductID: id, FeatureID: id + "-feature"}, Title: id + " finding", Status: "open"})
			st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: id + "-memory", ProductID: id, FeatureID: id + "-feature", CreatedAt: base}, Kind: "decision", Title: id + " memory"})
			for n, kind := range []string{"question", "conflict", "decision", "owner_action"} {
				for statusIndex, status := range []string{"open", "answered", "withdrawn"} {
					questionID := fmt.Sprintf("%s-question-%d-%d", id, n, statusIndex)
					question := &domain.QuestionDetails{Kind: kind, AddressedTo: "owner", AskedBy: "member", ContextRefs: []string{id + "-feature", id + "-integration", id + "-memory", id + "-finding"}, Blocking: true}
					if status == "answered" {
						question.Answer = &domain.QuestionAnswer{Text: "done", AnsweredBy: "owner", AnsweredAt: base}
					}
					st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: questionID, ProductID: id, FeatureID: id + "-feature", CreatedAt: base.Add(time.Duration(n*3+statusIndex) * time.Minute)}, IntegrationID: id + "-integration", Kind: "question", Status: status, Title: questionID, Question: question})
				}
			}
			st.IntegrationExecutions = append(st.IntegrationExecutions, domain.IntegrationExecution{ID: id + "-execution", ProductID: id, IntegrationID: id + "-integration", DesiredState: "ready", State: "blocked", BlockerRef: id + "-question-0-0"})
		}
		st.FeatureDependencies = []domain.FeatureDependency{
			{Meta: domain.Meta{ID: "accepted", ProductID: "public"}, FromFeatureID: "public-feature", ToFeatureID: "private-feature", Status: "accepted"},
			{Meta: domain.Meta{ID: "proposed", ProductID: "private"}, FromFeatureID: "private-feature", ToFeatureID: "public-feature", Status: "proposed"},
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return New(store), store
}

func workQueryContexts() map[string]context.Context {
	contexts := map[string]context.Context{"local": context.Background()}
	add := func(name, kind, role, id, owner string, products, permissions []string) {
		contexts[name] = auth.WithPrincipal(context.Background(), auth.Principal{Kind: kind, Role: role, ID: id, Owner: owner, Products: products, Permissions: permissions})
	}
	add("bootstrap", "service", "admin", "service/bootstrap", "", []string{"*"}, []string{"admin"})
	add("admin", "human", "admin", "admin", "", []string{"*"}, []string{"admin"})
	add("member", "human", "member", "member", "", []string{"public", "private"}, []string{"read"})
	add("owner", "human", "member", "owner", "", []string{"public", "private"}, []string{"read"})
	add("outsider", "human", "member", "outsider", "", []string{"public", "private"}, []string{"read"})
	add("agent", "agent", "member", "agent", "owner", []string{"public", "private"}, []string{"read"})
	add("service", "service", "member", "service/example", "", []string{"public", "private"}, []string{"read"})
	add("token-one", "human", "member", "owner", "", []string{"public"}, []string{"read"})
	add("token-all", "human", "member", "owner", "", []string{"*"}, []string{"read"})
	add("forbidden", "human", "member", "owner", "", []string{"*"}, nil)
	return contexts
}

func normalizeWorkAnswer(value any) string {
	b, _ := json.Marshal(value)
	var decoded any
	_ = json.Unmarshal(b, &decoded)
	var strip func(any)
	strip = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			delete(v, "age_seconds")
			for _, child := range v {
				strip(child)
			}
		case []any:
			for _, child := range v {
				strip(child)
			}
		}
	}
	strip(decoded)
	b, _ = json.Marshal(decoded)
	return string(b)
}

func compareWorkQuery(t *testing.T, s *Service, ctx context.Context, name, input string) any {
	t.Helper()
	got, gotErr := s.queryWork(ctx, name, input)
	want, wantErr := s.oldWorkQuery(ctx, name, input)
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || errors.Is(gotErr, ErrValidation) != errors.Is(wantErr, ErrValidation) || errors.Is(gotErr, ErrNotFound) != errors.Is(wantErr, ErrNotFound) || errors.Is(gotErr, auth.ErrForbidden) != errors.Is(wantErr, auth.ErrForbidden) {
		t.Fatalf("%s %s: error got %v, want %v", name, input, gotErr, wantErr)
	}
	if a, b := normalizeWorkAnswer(got), normalizeWorkAnswer(want); a != b {
		t.Fatalf("%s %s: got %s, want %s", name, input, a, b)
	}
	return got
}

func TestWorkQueriesMatchOldPath(t *testing.T) {
	s, _ := workQueryFixture(t)
	inputs := []string{"", "public", "private", "missing", `{"product_id":"public"}`, `{"product_id":"private"}`, `{"product_id":"missing"}`, `{"feature_id":"public-feature"}`, `{"feature_id":"private-feature"}`, `{"feature_id":"missing"}`, `{"product_id":"public","feature_id":"private-feature"}`, `{"product_id":"private","feature_id":"public-feature"}`, `{"limit":-1}`, `{"limit":101}`, `{"limit":1}`, `{"limit":100}`, "{bad"}
	names := []string{"get_dependency_graph", "next_work", "status_overview", "list_questions"}
	for caller, ctx := range workQueryContexts() {
		for _, name := range names {
			for _, input := range inputs {
				compareWorkQuery(t, s, ctx, name, input)
			}
		}
		for _, id := range []string{"public-question-0-0", "private-question-0-0", "missing"} {
			compareWorkQuery(t, s, ctx, "get_question", id)
		}
		for _, kind := range []string{"question", "conflict", "decision", "owner_action", "bad"} {
			for _, status := range []string{"open", "answered", "withdrawn", "bad"} {
				for _, addressed := range []string{"", "me", "owner", "outsider"} {
					input := fmt.Sprintf(`{"kind":%q,"status":%q,"addressed_to":%q,"limit":2}`, kind, status, addressed)
					compareWorkQuery(t, s, ctx, "list_questions", input)
				}
			}
		}
		compareWorkQuery(t, s, ctx, "list_questions", `{"cursor":"bad"}`)
		for _, id := range []string{"public", "private"} {
			input := fmt.Sprintf(`{"product_id":%q,"include_proposed":true}`, id)
			compareWorkQuery(t, s, ctx, "get_dependency_graph", input)
			cursor := ""
			ended := false
			for page := 0; page < 20; page++ {
				input := fmt.Sprintf(`{"product_id":%q,"addressed_to":"owner","limit":1,"cursor":%q}`, id, cursor)
				answer := compareWorkQuery(t, s, ctx, "list_questions", input)
				if answer == nil {
					ended = true
					break
				}
				next := answer.(map[string]any)["next_cursor"].(string)
				if next == "" {
					ended = true
					break
				}
				if next == cursor {
					t.Fatalf("%s cursor did not advance", caller)
				}
				cursor = next
			}
			if !ended {
				t.Fatalf("%s %s pages did not end", caller, id)
			}
		}
	}
}

func TestWorkQuestionFindingReferenceVisibility(t *testing.T) {
	s, _ := workQueryFixture(t)
	contexts := workQueryContexts()
	for _, id := range []string{"public", "private"} {
		got, err := s.queryWork(contexts["owner"], "get_question", id+"-question-0-0")
		if err != nil {
			t.Fatal(err)
		}
		refs := got.(questionView).Context
		if !slices.ContainsFunc(refs, func(ref questionReference) bool { return ref.ID == id+"-finding" && ref.Title == id+" finding" }) {
			t.Fatalf("%s finding reference missing: %#v", id, refs)
		}
	}
	got, err := s.queryWork(contexts["outsider"], "get_question", "private-question-0-0")
	if got != nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("private question visible to outsider: %v %v", got, err)
	}
}

func TestWorkScopeCollections(t *testing.T) {
	raw := domain.EmptyState()
	v := reflect.ValueOf(&raw).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if f.Kind() == reflect.Slice {
			f.Set(reflect.MakeSlice(f.Type(), 1, 1))
		}
	}
	allowed := map[string]map[string]bool{
		"get_question":         {"Products": true, "Features": true, "Integrations": true, "IntegrationExecutions": true, "Memories": true, "Findings": true},
		"list_questions":       {"Products": true, "Features": true, "Integrations": true, "IntegrationExecutions": true, "Memories": true, "Findings": true},
		"status_overview":      {"Products": true, "Features": true, "Integrations": true, "IntegrationExecutions": true, "Memories": true},
		"next_work":            {"Products": true, "Features": true},
		"get_dependency_graph": {"Products": true, "Features": true},
	}
	for name, fields := range allowed {
		scoped := reflect.ValueOf(workScope(&raw, name))
		for i := 0; i < scoped.NumField(); i++ {
			field := scoped.Type().Field(i).Name
			if (scoped.Field(i).Kind() == reflect.Slice && !scoped.Field(i).IsNil()) != fields[field] {
				t.Fatalf("%s includes %s=%v", name, field, !scoped.Field(i).IsNil())
			}
		}
	}
}

// The filter allocates a new list of the visible rows, so a query that filters
// the journal allocates at least the size of these events.
func TestWorkQueriesDoNotFilterTheJournal(t *testing.T) {
	s, store := workQueryFixture(t)
	const events = 20000
	if err := store.Update(context.Background(), func(st *domain.State) error {
		for n := range events {
			st.Events = append(st.Events, domain.Event{ID: fmt.Sprint("event-", n), ProductID: "public"})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	journal := uint64(events * reflect.TypeFor[domain.Event]().Size())
	ctx := workQueryContexts()["owner"]
	allocated := func(call func() error) uint64 {
		t.Helper()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if err := call(); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	full := allocated(func() error {
		return s.view(ctx, func(st *domain.State) error { _, err := scopedState(ctx, *st); return err })
	})
	if full < journal {
		t.Fatalf("the full filter allocated %d bytes, the journal has %d", full, journal)
	}
	for _, name := range []string{"status_overview", "next_work", "list_questions", "get_dependency_graph"} {
		if got := allocated(func() error { _, err := s.queryWork(ctx, name, "public"); return err }); got > journal/4 {
			t.Errorf("%s allocated %d bytes, the journal has %d", name, got, journal)
		}
	}
}

func TestWorkQueriesParallelReadsAndWrites(t *testing.T) {
	s, store := workQueryFixture(t)
	ctx := workQueryContexts()["owner"]
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for reader := 0; reader < 4; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				for _, name := range []string{"status_overview", "next_work", "list_questions", "get_dependency_graph"} {
					input := `{"product_id":"public","addressed_to":"owner","limit":2}`
					answer, err := s.queryWork(ctx, name, input)
					if err == nil {
						// The answer shares nested lists with the cached state; read them after the lock.
						_, err = json.Marshal(answer)
					}
					if err != nil {
						errs <- err
						return
					}
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 12; i++ {
			if err := store.Update(ctx, func(st *domain.State) error {
				st.Products[0].Name = fmt.Sprintf("public-%d", i)
				for n := range st.Memories {
					if question := st.Memories[n].Question; question != nil {
						question.ContextRefs[0] = fmt.Sprintf("ref-%d", i)
					}
				}
				return nil
			}); err != nil {
				errs <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
