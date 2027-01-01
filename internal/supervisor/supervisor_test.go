package supervisor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/transport"
)

type fakeAdapter struct {
	mu       sync.Mutex
	results  []WakeResult
	requests []WakeRequest
}

func (f *fakeAdapter) Wake(_ context.Context, r WakeRequest) WakeResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r)
	if r.TmuxTarget == "" && r.Kind != "codex" && r.Kind != "claude_code" {
		return WakeResult{Outcome: Unsupported, Detail: "no headless adapter"}
	}
	if len(f.results) > 0 {
		x := f.results[0]
		f.results = f.results[1:]
		return x
	}
	return WakeResult{Outcome: Delivered, Detail: "ok"}
}

type fakeRCP struct {
	mu        sync.Mutex
	events    []domain.ExecutionEvent
	claims    int
	backfills []string
	acks      []domain.ExecutionEventAck
}

func (f *fakeRCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer test-token" {
		http.Error(w, "unauthorized", 401)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/healthz":
		_ = json.NewEncoder(w).Encode(map[string]string{"mcp_tools_fingerprint": strings.Repeat("a", 64)})
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "execution-events"):
		_ = json.NewEncoder(w).Encode(map[string]any{"items": f.events, "next_cursor": ""})
	case r.Method == http.MethodPost:
		var c domain.Command
		if json.NewDecoder(r.Body).Decode(&c) != nil {
			http.Error(w, "bad json", 400)
			return
		}
		switch c.Action {
		case "raise_unstaffed_feature_events":
			f.backfills = append(f.backfills, c.ProductID)
			_ = json.NewEncoder(w).Encode(0)
		case "claim_execution_event_delivery":
			f.claims++
			_ = json.NewEncoder(w).Encode("delivery-" + c.Data["event_id"].(string))
		case "ack_execution_event":
			f.acks = append(f.acks, domain.ExecutionEventAck{Outcome: c.Data["outcome"].(string), Detail: c.Data["detail"].(string)})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.Error(w, "unknown", 422)
		}
	default:
		http.NotFound(w, r)
	}
}

func testEvent(id, kind, session, target, group, typ string) domain.ExecutionEvent {
	return domain.ExecutionEvent{ID: id, ProductID: "product1", IntegrationID: "integration", GroupIDs: []string{group}, Type: typ, Reason: "UNTRUSTED reason must not enter prompt", HarnessKind: kind, SessionRef: session, TmuxTarget: target, WakeTarget: domain.ExecutionWakeTarget{Kind: kind, SessionRef: session, TmuxTarget: target, Source: "group_orchestrator", GroupID: group}}
}
func testConfig(t *testing.T, base string) Config {
	t.Helper()
	c := Config{RCPURL: base, TokenEnv: "RCP_TEST_TOKEN", SupervisorID: "test-supervisor", ProductIDs: []string{"product1"}, StateFile: filepath.Join(t.TempDir(), "state.json"), IdleWindow: "1ms", WakeTimeout: "5s", VerifyWindow: "200ms", RateLimit: "30s"}
	if err := c.Normalize(); err != nil {
		t.Fatal(err)
	}
	return c
}

type handlerTransport struct{ handler http.Handler }

func (transport handlerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	transport.handler.ServeHTTP(recorder, request)
	return recorder.Result(), nil
}

func runCycle(t *testing.T, events []domain.ExecutionEvent, a interface {
	Wake(context.Context, WakeRequest) WakeResult
}) (*Supervisor, *fakeRCP) {
	t.Helper()
	api := &fakeRCP{events: events}
	c := testConfig(t, "http://localhost:8000")
	s, err := New(c, a)
	if err != nil {
		t.Fatal(err)
	}
	s.Client.Transport = handlerTransport{api}
	if err = s.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	return s, api
}

type aliasBindingAdapter struct{ fakeAdapter }

func (a *aliasBindingAdapter) bind(_ context.Context, target string) tmuxBinding {
	if target == "alias-a" || target == "alias-b" {
		return tmuxBinding{session: "canonical-session", pane: "%7"}
	}
	return tmuxBinding{}
}

func TestCycleIdleTmuxDeliveryAndOneWakeForSession(t *testing.T) {
	a := &fakeAdapter{}
	events := []domain.ExecutionEvent{testEvent("e1", "codex", "session-12345678", "orch:0.1", "aabbccdd", "execution_unassigned"), testEvent("e2", "codex", "session-12345678", "orch:0.1", "aabbccdd", "execution_lost")}
	s, api := runCycle(t, events, a)
	if len(a.requests) != 1 || len(api.acks) != 2 || api.acks[0].Outcome != "delivered" || api.acks[1].Outcome != "delivered" {
		t.Fatalf("wake=%d ack=%+v", len(a.requests), api.acks)
	}
	if !strings.Contains(a.requests[0].Message, "2 events: execution_unassigned, execution_lost") || strings.Contains(a.requests[0].Message, "UNTRUSTED") {
		t.Fatalf("unsafe or incomplete message: %s", a.requests[0].Message)
	}
	if _, err := os.Stat(s.Config.StateFile); err != nil {
		t.Fatal("wake state not persisted", err)
	}
}

func TestMemberWakeNeverTargetsAnExecutorAndValidatesSkillReminder(t *testing.T) {
	for _, test := range []struct {
		target, skill, product string
		wake, reminder         bool
	}{
		{"executor", "team-orchestrator", "product1", false, false},
		{"user_orchestrator", "team-orchestrator", "product1", true, true},
		{"group_orchestrator", "team-orchestrator", "product1", true, true},
		{"group_orchestrator", "", "product1", true, false},
		{"group_orchestrator", "unsafe\nskill", "product1", true, false},
		{"group_orchestrator", "team-orchestrator", "unsafe\nproduct", true, false},
	} {
		event := testEvent("member-wake", "codex", "session-12345678", "orch:0.1", "group-id", "execution_stalled")
		event.WakeTarget.Source = test.target
		event.OrchestratorSkill = test.skill
		event.ProductID = test.product
		if test.target == "user_orchestrator" {
			event.WakeTarget.GroupID = ""
		}
		adapter := &fakeAdapter{}
		_, api := runCycle(t, []domain.ExecutionEvent{event}, adapter)
		if (len(adapter.requests) == 1) != test.wake || len(api.acks) != 1 {
			t.Fatalf("%+v: wakes=%+v acks=%+v", test, adapter.requests, api.acks)
		}
		if test.wake && strings.Contains(adapter.requests[0].Message, "Load get_agent_skill(") != test.reminder {
			t.Fatalf("%+v: %s", test, adapter.requests[0].Message)
		}
		if !test.wake && api.acks[0].Outcome != string(Unsupported) {
			t.Fatalf("executor target was not rejected: %+v", api.acks[0])
		}
	}
}

func TestStandaloneBlockerWakeRequiresTypedCause(t *testing.T) {
	for _, cause := range []domain.ExecutionEventCause{"", domain.ExecutionCauseBlockerResolved} {
		t.Run(string(cause), func(t *testing.T) {
			adapter := &fakeAdapter{}
			event := testEvent("event", "codex", "session-12345678", "orch:0.1", "", "execution_continuation_required")
			event.GroupIDs, event.Reason, event.Cause = nil, "blocker resolved", cause
			if cause == domain.ExecutionCauseBlockerResolved {
				event.WakeTarget.Source = "user_orchestrator"
			} else {
				event.WakeTarget.Source = "executor"
			}
			_, api := runCycle(t, []domain.ExecutionEvent{event}, adapter)
			if cause == "" {
				if len(adapter.requests) != 0 || len(api.acks) != 1 || api.acks[0].Outcome != "unsupported" {
					t.Fatalf("caller text admitted wake: %+v %+v", adapter.requests, api.acks)
				}
			} else if len(adapter.requests) != 1 || !strings.Contains(adapter.requests[0].Message, "fenced resume") {
				t.Fatalf("typed wake not delivered: %+v %+v", adapter.requests, api.acks)
			}
		})
	}
}

func TestWorkAvailableUsesRegisteredTargetAndFixedPrompt(t *testing.T) {
	adapter := &fakeAdapter{}
	event := testEvent("work-event", "codex", "session-12345678", "orch:0.1", "", "work_available")
	event.Cause = domain.ExecutionCauseQueueAvailable
	event.WakeTarget.Source = "user_orchestrator"
	event.IntegrationID, event.GroupIDs = "", nil
	_, api := runCycle(t, []domain.ExecutionEvent{event}, adapter)
	if len(adapter.requests) != 1 || len(api.acks) != 1 || api.acks[0].Outcome != "delivered" {
		t.Fatalf("wake=%+v, ack=%+v", adapter.requests, api.acks)
	}
	request := adapter.requests[0]
	if !strings.Contains(request.Message, "next_work") || !strings.Contains(request.Message, "list_questions") || strings.Contains(request.Message, "UNTRUSTED") {
		t.Fatalf("unexpected wake message: %s", request.Message)
	}
}

func TestFeatureUnstaffedEventsBatchIntoOnePrompt(t *testing.T) {
	adapter := &fakeAdapter{}
	events := []domain.ExecutionEvent{}
	for _, id := range []string{"featureA", "featureB"} {
		event := testEvent("event-"+id, "codex", "session-12345678", "orch:0.1", "group-id", domain.EventFeatureUnstaffed)
		event.FeatureID = id
		event.IntegrationID = ""
		event.FeatureUnstaffed = &domain.ExecutionFeatureUnstaffedPayload{FeatureTitle: "Feature " + id, IntegrationTotal: 1, Integrations: []domain.ExecutionFeatureUnstaffedIntegration{{ID: "integration" + id, Status: "planned", Title: "Slice " + id}}}
		events = append(events, event)
	}
	supervisor, api := runCycle(t, events, adapter)
	if len(adapter.requests) != 1 {
		t.Fatalf("expected one batch wake, got %+v; claims=%d acks=%+v group=%q valid=%v allowed=%v kinds=%v", adapter.requests, api.claims, api.acks, wakeGroup(events[0]), validOrchestratorWake(events[0]), supervisor.allowed("codex"), supervisor.Config.AllowedKinds)
	}
	message := adapter.requests[0].Message
	for _, want := range []string{"Фичи без исполнителя (2)", "фича featureA «Feature featureA»: нет исполнителя, осталось: integrationfeatureA planned «Slice featureA»", "фича featureB «Feature featureB»: нет исполнителя, осталось: integrationfeatureB planned «Slice featureB»"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q in prompt: %s", want, message)
		}
	}
}

func TestFeatureUnstaffedAliasesBatchByResolvedPane(t *testing.T) {
	adapter := &aliasBindingAdapter{}
	events := []domain.ExecutionEvent{}
	for _, pair := range []struct{ id, target string }{{"one", "alias-a"}, {"two", "alias-b"}} {
		event := testEvent("event-"+pair.id, "codex", "session-12345678", pair.target, "group-id", domain.EventFeatureUnstaffed)
		event.FeatureID, event.IntegrationID = "feature-"+pair.id, ""
		event.FeatureUnstaffed = &domain.ExecutionFeatureUnstaffedPayload{FeatureTitle: "Feature", IntegrationTotal: 1}
		events = append(events, event)
	}
	runCycle(t, events, adapter)
	if len(adapter.requests) != 1 {
		t.Fatalf("alias targets produced %d messages: %+v", len(adapter.requests), adapter.requests)
	}
}

func TestFeatureUnstaffedPromptShowsOmittedIntegrations(t *testing.T) {
	event := testEvent("event", "codex", "session-12345678", "orch:0.1", "group-id", domain.EventFeatureUnstaffed)
	event.FeatureID, event.IntegrationID = "feature1", ""
	event.FeatureUnstaffed = &domain.ExecutionFeatureUnstaffedPayload{FeatureTitle: "Feature", IntegrationTotal: 4, Integrations: []domain.ExecutionFeatureUnstaffedIntegration{{ID: "i1", Status: "planned", Title: "One"}}}
	message := featureUnstaffedPrompt([]struct {
		ev domain.ExecutionEvent
		id string
	}{{ev: event, id: "delivery"}})
	if !strings.Contains(message, "; и ещё 3") {
		t.Fatalf("omitted integration count missing: %s", message)
	}
}

func TestRunBackfillsEveryConfiguredProductBeforePolling(t *testing.T) {
	api := &fakeRCP{}
	c := testConfig(t, "http://localhost:8000")
	c.ProductIDs = []string{"product1", "product2"}
	c.PollEvery = time.Hour
	if err := os.Setenv("RCP_TEST_TOKEN", "test-token"); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("RCP_TEST_TOKEN")
	s, err := New(c, &fakeAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	s.Client.Transport = handlerTransport{api}
	ctx, cancel := context.WithCancel(context.Background())
	// Cancel after observing both backfills; the first ordinary cycle then exits.
	apiAfterBackfills := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeHTTP(w, r)
		api.mu.Lock()
		complete := len(api.backfills) == 2
		api.mu.Unlock()
		if complete {
			cancel()
		}
	})
	s.Client.Transport = handlerTransport{apiAfterBackfills}
	if err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(api.backfills) != 2 || api.backfills[0] != "product1" || api.backfills[1] != "product2" {
		t.Fatalf("backfills=%v", api.backfills)
	}
}

func TestQuestionContinuationPointsToTriggeringAnswers(t *testing.T) {
	adapter := &fakeAdapter{}
	event := testEvent("questionEvent", "codex", "session-12345678", "orch:0.1", "", "work_available")
	event.Cause = domain.ExecutionCauseQuestionContinuation
	event.WakeTarget.Source = "user_orchestrator"
	event.IntegrationID, event.GroupIDs = "", nil
	runCycle(t, []domain.ExecutionEvent{event}, adapter)
	if len(adapter.requests) != 1 {
		t.Fatalf("wake=%+v", adapter.requests)
	}
	message := adapter.requests[0].Message
	if !strings.Contains(message, "question_ids on event questionEvent") || !strings.Contains(message, "list_execution_events") || !strings.Contains(message, "get_question") || strings.Contains(message, "UNTRUSTED") {
		t.Fatalf("unexpected wake message: %s", message)
	}
}

func TestCycleAgainstRealTransportAndLocalApplicationStore(t *testing.T) {
	ctx := context.Background()
	store, err := persistence.OpenSQLite(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := application.New(store)
	base := "http://localhost:8000"
	client := &http.Client{Transport: handlerTransport{transport.New(svc, transport.Options{})}}
	post := func(c domain.Command, out any) {
		t.Helper()
		raw, _ := json.Marshal(c)
		res, e := client.Post(base+"/api/commands", "application/json", strings.NewReader(string(raw)))
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s: HTTP %d", c.Action, res.StatusCode)
		}
		if out != nil {
			if e = json.NewDecoder(res.Body).Decode(out); e != nil {
				t.Fatal(e)
			}
		}
	}
	var product struct {
		ID string `json:"id"`
	}
	post(domain.Command{Action: "create_product", Actor: "test", Data: map[string]any{"name": "Supervisor contract"}}, &product)
	var feature struct {
		ID string `json:"id"`
	}
	post(domain.Command{Action: "create_feature", Actor: "test", ProductID: product.ID, Data: map[string]any{"title": "Execution", "problem": "test", "goal": "test"}}, &feature)
	var integration struct {
		ID string `json:"id"`
	}
	post(domain.Command{Action: "create_integration", Actor: "test", FeatureID: feature.ID, Data: map[string]any{"title": "Harness", "objective": "test"}}, &integration)
	var group domain.ExecutionGroup
	post(domain.Command{Action: "create_execution_group", Actor: "test", ProductID: product.ID, Data: map[string]any{"name": "group", "orchestrator_id": "orch", "orchestrator_harness": map[string]any{"kind": "codex", "tmux_target": "orch-e2e"}, "integration_ids": []string{integration.ID}}}, &group)
	if group.ID == "" {
		t.Fatal("group not created")
	}
	eventURL := base + "/api/products/" + product.ID + "/execution-events?due_only=true&unresolved_only=true"
	response, e := client.Get(eventURL)
	if e != nil {
		t.Fatal(e)
	}
	var due struct {
		Items []domain.ExecutionEvent `json:"items"`
	}
	e = json.NewDecoder(response.Body).Decode(&due)
	response.Body.Close()
	if e != nil {
		t.Fatal(e)
	}
	if len(due.Items) != 1 {
		t.Fatalf("due events: %+v", due.Items)
	}
	a := &fakeAdapter{}
	c := testConfig(t, base)
	c.ProductIDs = []string{product.ID}
	c.HeadlessKinds = nil
	if err = c.Normalize(); err != nil {
		t.Fatal(err)
	}
	sup, err := New(c, a)
	if err != nil {
		t.Fatal(err)
	}
	sup.Client.Transport = client.Transport
	if err = sup.Cycle(ctx, product.ID, "test-token"); err != nil {
		t.Fatal(err)
	}
	if len(a.requests) != 1 || a.requests[0].GroupID != group.ID || a.requests[0].TmuxTarget != "orch-e2e" || len(a.requests[0].Events) != 1 || a.requests[0].Events[0].WakeTarget.Source != "group_orchestrator" {
		t.Fatalf("wakes: %+v", a.requests)
	}
	response, e = client.Get(strings.Replace(eventURL, "?due_only=true&", "?", 1))
	if e != nil {
		t.Fatal(e)
	}
	var remaining struct {
		Items []domain.ExecutionEvent `json:"items"`
	}
	e = json.NewDecoder(response.Body).Decode(&remaining)
	response.Body.Close()
	if e != nil {
		t.Fatal(e)
	}
	if len(remaining.Items) != 1 || len(remaining.Items[0].Acknowledgements) != 1 || remaining.Items[0].Acknowledgements[0].Outcome != "delivered" {
		t.Fatalf("server ack: %+v", remaining.Items)
	}
	response, e = client.Get(base + "/api/execution-groups/" + group.ID)
	if e != nil {
		t.Fatal(e)
	}
	defer response.Body.Close()
	var got struct {
		Group domain.ExecutionGroup `json:"group"`
	}
	if e = json.NewDecoder(response.Body).Decode(&got); e != nil {
		t.Fatal(e)
	}
	if got.Group.ID != group.ID || got.Group.OrchestratorHarness.TmuxTarget != "orch-e2e" {
		t.Fatalf("group readback: %+v", got.Group)
	}
	var integration2 struct {
		ID string `json:"id"`
	}
	post(domain.Command{Action: "create_integration", Actor: "test", FeatureID: feature.ID, Data: map[string]any{"title": "No orchestrator", "objective": "test"}}, &integration2)
	var group2 domain.ExecutionGroup
	post(domain.Command{Action: "create_execution_group", Actor: "test", ProductID: product.ID, Data: map[string]any{"name": "no orchestrator", "orchestrator_id": "orch", "integration_ids": []string{integration2.ID}}}, &group2)
	if err = sup.Cycle(ctx, product.ID, "test-token"); err != nil {
		t.Fatal(err)
	}
	if len(a.requests) != 1 {
		t.Fatalf("empty target unexpectedly woke: %+v", a.requests)
	}
	response, e = client.Get(base + "/api/products/" + product.ID + "/execution-events?unresolved_only=true")
	if e != nil {
		t.Fatal(e)
	}
	var all struct {
		Items []domain.ExecutionEvent `json:"items"`
	}
	e = json.NewDecoder(response.Body).Decode(&all)
	response.Body.Close()
	if e != nil {
		t.Fatal(e)
	}
	foundEscalated := false
	for _, ev := range all.Items {
		if ev.IntegrationID == integration2.ID {
			if ev.WakeTarget != (domain.ExecutionWakeTarget{}) {
				t.Fatalf("unexpected wake target: %+v", ev.WakeTarget)
			}
			if len(ev.Acknowledgements) == 0 || ev.Acknowledgements[len(ev.Acknowledgements)-1].Outcome != "unsupported" || !ev.EscalationRequired {
				t.Fatalf("unsupported event not escalated: %+v", ev)
			}
			foundEscalated = true
		}
	}
	if !foundEscalated {
		t.Fatal("missing unassigned event without orchestrator harness")
	}
}

func TestRCPResponseAllowsAdditiveFields(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[],"next_cursor":"","new_server_field":true}`))
	})
	c := testConfig(t, "http://localhost:8000")
	s, err := New(c, &fakeAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	s.Client.Transport = handlerTransport{api}
	var response struct {
		Items      []domain.ExecutionEvent `json:"items"`
		NextCursor string                  `json:"next_cursor"`
	}
	if err = s.request(context.Background(), http.MethodGet, "/events", "test-token", nil, &response); err != nil {
		t.Fatalf("additive server field rejected: %v", err)
	}
}

func TestBusyTmuxFailedThenDelivered(t *testing.T) {
	a := &fakeAdapter{results: []WakeResult{{Outcome: Failed, Detail: "busy"}, {Outcome: Delivered, Detail: "ok"}}}
	ev := []domain.ExecutionEvent{testEvent("e1", "codex", "session-12345678", "orch", "aabbccdd", "execution_continuation_required")}
	s, api := runCycle(t, ev, a)
	if api.acks[0].Outcome != "failed" || api.acks[0].Detail != "busy" {
		t.Fatalf("busy ack: %+v", api.acks[0])
	}
	if err := s.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	if len(a.requests) != 2 || api.acks[1].Outcome != "delivered" {
		t.Fatalf("second cycle: requests=%d ack=%+v", len(a.requests), api.acks)
	}
}

func TestUnsupportedAndInvalidSessionAreAcknowledged(t *testing.T) {
	for _, tc := range []struct {
		name, kind, session string
		want                string
	}{{"unsupported", "claude_desktop", "session-12345678", "unsupported"}, {"invalid", "codex", "short", "unsupported"}} {
		t.Run(tc.name, func(t *testing.T) {
			a := &fakeAdapter{}
			_, api := runCycle(t, []domain.ExecutionEvent{testEvent("e1", tc.kind, tc.session, "", "aabbccdd", "execution_unassigned")}, a)
			wantCalls := 0
			if tc.name == "unsupported" {
				wantCalls = 1
			}
			if len(a.requests) != wantCalls || api.acks[0].Outcome != tc.want {
				t.Fatalf("wake=%d ack=%+v", len(a.requests), api.acks)
			}
		})
	}
}

func TestRateLimitSurvivesRestart(t *testing.T) {
	a := &fakeAdapter{}
	api := &fakeRCP{events: []domain.ExecutionEvent{testEvent("e1", "codex", "session-12345678", "", "aabbccdd", "execution_continuation_required")}}
	c := testConfig(t, "http://localhost:8000")
	s, err := New(c, a)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.Client.Transport = handlerTransport{api}
	s.Now = func() time.Time { return now }
	if err = s.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(c, a)
	if err != nil {
		t.Fatal(err)
	}
	restarted.Now = func() time.Time { return now.Add(time.Second) }
	restarted.Client.Transport = s.Client.Transport
	if err = restarted.loadState(); err != nil {
		t.Fatal(err)
	}
	if err = restarted.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	if len(a.requests) != 1 || api.acks[len(api.acks)-1].Detail != "rate limited" {
		t.Fatalf("restart double-wake: %d, %+v", len(a.requests), api.acks)
	}
}

func writeFake(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
}

func writeFakeTmux(t *testing.T, path, body string) {
	t.Helper()
	writeFake(t, path, `if [ "$1" = display ]; then
  if [ -n "$TMUX_LOG" ]; then printf 'display\n' >> "$TMUX_LOG"; fi
  printf '%%1 $2 %s\n' "${4%%:*}"
  exit 0
fi
`+body)
}
func TestHeadlessFallbackAndLiveProcessGuard(t *testing.T) {
	dir := t.TempDir()
	tmuxLog := filepath.Join(dir, "tmux.log")
	codexLog := filepath.Join(dir, "codex.log")
	pgrepLog := filepath.Join(dir, "pgrep.log")
	writeFake(t, filepath.Join(dir, "tmux"), "printf '%s\\n' \"$*\" >> \"$TMUX_LOG\"\nexit 1\n")
	writeFake(t, filepath.Join(dir, "pgrep"), "printf '%s\\n' \"$*\" >> \"$PGREP_LOG\"\nexit \"${PGREP_EXIT:-1}\"\n")
	writeFake(t, filepath.Join(dir, "codex"), "printf '%s\\n' \"$*\" >> \"$CODEX_LOG\"\nexit 0\n")
	t.Setenv("TMUX_LOG", tmuxLog)
	t.Setenv("PGREP_LOG", pgrepLog)
	t.Setenv("CODEX_LOG", codexLog)
	c := Config{TmuxPath: filepath.Join(dir, "tmux"), PgrepPath: filepath.Join(dir, "pgrep"), CodexPath: filepath.Join(dir, "codex"), WakeFor: 5 * time.Second, VerifyFor: 200 * time.Millisecond, IdleFor: time.Millisecond, HeadlessKinds: []string{"codex"}}
	req := WakeRequest{Kind: "codex", SessionRef: "session-12345678", TmuxTarget: "orch", Message: "safe"}
	a := ExecAdapter{Config: c}
	if got := a.Wake(context.Background(), req); got.Outcome != Delivered {
		t.Fatalf("fallback: %+v", got)
	}
	if raw, _ := os.ReadFile(codexLog); !strings.Contains(string(raw), "exec resume session-12345678 safe") {
		t.Fatalf("argv not recorded: %s", raw)
	}
	t.Setenv("PGREP_EXIT", "0")
	if got := a.Wake(context.Background(), req); got.Outcome != Failed || got.Detail != "busy" {
		t.Fatalf("live process not guarded: %+v", got)
	}
	if raw, _ := os.ReadFile(codexLog); strings.Count(string(raw), "exec resume") != 1 {
		t.Fatalf("woke live session: %s", raw)
	}
}

func TestHeadlessFallbackDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	writeFake(t, filepath.Join(dir, "tmux"), "case \"$1\" in has-session) exit 1;; esac\n")
	writeFake(t, filepath.Join(dir, "codex"), "exit 0\n")
	r := (ExecAdapter{Config: Config{TmuxPath: filepath.Join(dir, "tmux"), CodexPath: filepath.Join(dir, "codex"), WakeFor: time.Second}}).Wake(context.Background(), WakeRequest{Kind: "codex", SessionRef: "session-12345678", TmuxTarget: "orch", Message: "hi"})
	if r.Outcome != Unsupported || r.Detail != "headless fallback disabled" {
		t.Fatalf("default was not tmux-only: %+v", r)
	}
}

func TestTmuxAdapterRequiresIdleAndVerifiesPaneChange(t *testing.T) {
	dir := t.TempDir()
	state, log := filepath.Join(dir, "pane"), filepath.Join(dir, "argv")
	if err := os.WriteFile(state, []byte("idle prompt"), 0600); err != nil {
		t.Fatal(err)
	}
	writeFakeTmux(t, filepath.Join(dir, "tmux"), "printf '%s\\n' \"$*\" >> \"$TMUX_LOG\"\ncase \"$1\" in capture-pane) cat \"$PANE\";; send-keys) case \"$*\" in *' -l '*) printf 'working\\n' > \"$PANE\";; *Enter*) printf 'Codex: esc to interrupt\\n' > \"$PANE\";; esac;; esac\n")
	t.Setenv("TMUX_LOG", log)
	t.Setenv("PANE", state)
	a := ExecAdapter{Config: Config{TmuxPath: filepath.Join(dir, "tmux"), IdleFor: time.Millisecond, SubmitFor: time.Millisecond, WakeFor: 2 * time.Second}}
	r := a.Wake(context.Background(), WakeRequest{Kind: "codex", SessionRef: "session-12345678", TmuxTarget: "orch:0.1", Message: "literal safe"})
	if r.Outcome != Delivered {
		t.Fatalf("idle tmux wake: %+v", r)
	}
	if err := os.WriteFile(state, []byte("Claude: Esc to interrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	r = a.Wake(context.Background(), WakeRequest{Kind: "codex", SessionRef: "session-12345678", TmuxTarget: "orch:0.1", Message: "safe"})
	if r.Outcome != Failed || r.Detail != "busy" {
		t.Fatalf("busy tmux pane: %+v", r)
	}
}

func TestTmuxWakeVerificationBusyMarkerAndUnconsumedFalsePositive(t *testing.T) {
	for _, tc := range []struct {
		name, final string
		want        Outcome
	}{
		{"busy marker", "Claude Esc to interrupt", Delivered},
		{"still typed", "idle prompt\\nliteral safe", Failed},
		{"wrapped typed message", "idle prompt\\n[RCP supervisor] a long message\\nthat wraps across lines", Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pane := filepath.Join(dir, "pane")
			_ = os.WriteFile(pane, []byte("idle prompt"), 0600)
			// The send operation changes the pane to include the typed line; only the
			// post-Enter scripted output determines whether that line was consumed.
			writeFakeTmux(t, filepath.Join(dir, "tmux"), "case \"$1\" in capture-pane) cat \"$PANE\";; send-keys) case \"$*\" in *' -l '*) printf 'idle prompt\\nliteral safe\\n' > \"$PANE\";; *Enter*) printf '"+strings.ReplaceAll(tc.final, "\\n", "\\n")+"\\n' > \"$PANE\";; esac;; esac\n")
			t.Setenv("PANE", pane)
			a := ExecAdapter{Config: Config{TmuxPath: filepath.Join(dir, "tmux"), IdleFor: time.Millisecond, SubmitFor: time.Millisecond, WakeFor: 5 * time.Second, VerifyFor: 200 * time.Millisecond}}
			got := a.Wake(context.Background(), WakeRequest{Kind: "codex", TmuxTarget: "orch", Message: "literal safe"})
			if got.Outcome != tc.want {
				t.Fatalf("got %+v", got)
			}
			if tc.want == Failed && got.Detail != "wake not observed" {
				t.Fatalf("wrong failure: %+v", got)
			}
		})
	}
}

func TestTmuxWakeConfirmationRequiresNewOutput(t *testing.T) {
	for _, tc := range []struct {
		name, initial, final string
		want                 Outcome
	}{
		{"new confirmation", "idle", "idle\nReconnected to release-control", Delivered},
		{"success confirmation", "idle", "idle\nSuccessfully reconnected to release-control", Delivered},
		{"old confirmation", "idle\nReconnected to release-control", "idle\nReconnected to release-control", Failed},
		{"old success confirmation", "idle\nSuccessfully reconnected to release-control", "idle\nSuccessfully reconnected to release-control", Failed},
		{"no confirmation", "idle", "idle", Failed},
		{"busy without confirmation", "idle", "Claude: Esc to interrupt", Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pane := filepath.Join(dir, "pane")
			_ = os.WriteFile(pane, []byte(tc.initial), 0600)
			writeFakeTmux(t, filepath.Join(dir, "tmux"), `case "$1" in
display) printf '%%1 $1 orch\n';;
display-message) printf '1\n';;
capture-pane) cat "$PANE";;
send-keys) case "$*" in *" -l "*) printf 'typed\\n' >> "$PANE";; *Enter*) printf '`+tc.final+`\\n' > "$PANE";; esac;;
esac
`)
			t.Setenv("PANE", pane)
			a := ExecAdapter{Config: Config{TmuxPath: filepath.Join(dir, "tmux"), IdleFor: time.Millisecond, SubmitFor: time.Millisecond, WakeFor: time.Second, VerifyFor: 30 * time.Millisecond}}
			got := a.Wake(context.Background(), WakeRequest{Kind: "claude_code", TmuxTarget: "orch", Message: "/mcp reconnect release-control", Confirmation: "reconnected to release-control", IdleCheck: true})
			if got.Outcome != tc.want {
				t.Fatalf("got %+v", got)
			}
			if tc.want == Failed && got.Detail != "wake not observed" {
				t.Fatalf("wrong failure: %+v", got)
			}
		})
	}
}

// A busy host can make one tmux read outlast the whole verification window.
// The read must finish and count instead of being killed with the window.
func TestTmuxWakeVerificationFinishesSlowRead(t *testing.T) {
	for _, tc := range []struct {
		name, final, confirmation string
		want                      Outcome
	}{
		{"confirmation", "Reconnected to release-control", "reconnected to release-control", Delivered},
		{"busy marker", "esc to interrupt", "", Delivered},
		{"no new output", "idle", "", Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pane := filepath.Join(dir, "pane")
			_ = os.WriteFile(pane, []byte("idle"), 0600)
			writeFakeTmux(t, filepath.Join(dir, "tmux"), `case "$1" in
capture-pane) if [ -e "$PANE.entered" ]; then sleep 0.2; fi; cat "$PANE";;
send-keys) case "$*" in *Enter*) printf '`+tc.final+`\n' > "$PANE"; : > "$PANE.entered";; esac;;
esac
`)
			t.Setenv("PANE", pane)
			a := ExecAdapter{Config: Config{TmuxPath: filepath.Join(dir, "tmux"), IdleFor: time.Millisecond, SubmitFor: time.Millisecond, WakeFor: 10 * time.Second, VerifyFor: 20 * time.Millisecond}}
			got := a.Wake(context.Background(), WakeRequest{Kind: "claude_code", TmuxTarget: "orch", Message: "wake", Confirmation: tc.confirmation})
			if got.Outcome != tc.want {
				t.Fatalf("got %+v", got)
			}
			if tc.want == Failed && got.Detail != "wake not observed" {
				t.Fatalf("wrong failure: %+v", got)
			}
		})
	}
}

func TestTmuxWakeRetriesSwallowedEnter(t *testing.T) {
	dir := t.TempDir()
	pane, calls := filepath.Join(dir, "pane"), filepath.Join(dir, "enters")
	_ = os.WriteFile(pane, []byte("idle prompt"), 0600)
	writeFakeTmux(t, filepath.Join(dir, "tmux"), `case "$1" in
capture-pane) cat "$PANE";;
send-keys) case "$*" in *" -l "*) printf 'typed wrapped\nmessage\n' > "$PANE";; *Enter*) n=0; test -f "$ENTERS" && n=$(cat "$ENTERS"); n=$((n+1)); printf '%s' "$n" > "$ENTERS"; if [ "$n" -ge 2 ]; then printf 'Codex: Esc to Interrupt\n' > "$PANE"; fi;; esac;;
esac
`)
	t.Setenv("PANE", pane)
	t.Setenv("ENTERS", calls)
	a := ExecAdapter{Config: Config{TmuxPath: filepath.Join(dir, "tmux"), IdleFor: time.Millisecond, SubmitFor: time.Millisecond, WakeFor: 5 * time.Second, VerifyFor: 4 * time.Second}}
	got := a.Wake(context.Background(), WakeRequest{Kind: "codex", TmuxTarget: "orch", Message: "[RCP supervisor] a long message that wraps"})
	if got.Outcome != Delivered || got.Detail != "tmux wake observed" {
		t.Fatalf("retry failed to deliver: %+v", got)
	}
	if raw, _ := os.ReadFile(calls); string(raw) != "2" {
		t.Fatalf("expected exactly one Enter retry, got %q", raw)
	}
}

func TestTmuxWakeSubmitsLeftoverWithoutTypingDuplicate(t *testing.T) {
	dir := t.TempDir()
	pane, log := filepath.Join(dir, "pane"), filepath.Join(dir, "argv")
	_ = os.WriteFile(pane, []byte("idle\n[RCP supervisor] previous pending message"), 0600)
	writeFakeTmux(t, filepath.Join(dir, "tmux"), `printf '%s\n' "$*" >> "$TMUX_LOG"
case "$1" in capture-pane) cat "$PANE";; send-keys) case "$*" in *Enter*) printf 'Codex: esc to interrupt\n' > "$PANE";; esac;; esac
`)
	t.Setenv("PANE", pane)
	t.Setenv("TMUX_LOG", log)
	a := ExecAdapter{Config: Config{TmuxPath: filepath.Join(dir, "tmux"), IdleFor: time.Millisecond, SubmitFor: time.Millisecond, WakeFor: 2 * time.Second, VerifyFor: time.Second}}
	got := a.Wake(context.Background(), WakeRequest{Kind: "codex", TmuxTarget: "orch", Message: "[RCP supervisor] duplicate must not be typed"})
	if got.Outcome != Delivered {
		t.Fatalf("leftover wake not submitted: %+v", got)
	}
	raw, _ := os.ReadFile(log)
	if strings.Contains(string(raw), "-l") || strings.Count(string(raw), "Enter") != 1 {
		t.Fatalf("expected only one Enter, got %s", raw)
	}
}

func TestMessageUsesOnlyValidatedFields(t *testing.T) {
	a := &fakeAdapter{}
	ev := testEvent("secret-event-id", "codex", "session-12345678", "", "not-valid!", "bad type with secrets")
	ev.GroupIDs = []string{"aabbccdd"}
	_, api := runCycle(t, []domain.ExecutionEvent{ev}, a)
	if len(a.requests) != 0 || len(api.acks) != 1 || api.acks[0].Outcome != "unsupported" {
		t.Fatalf("invalid orchestrator target admitted: %+v %+v", a.requests, api.acks)
	}
}

func TestConfigDefaultsAndTmuxValidation(t *testing.T) {
	c := Config{RCPURL: "https://example.invalid", SupervisorID: "sup", ProductIDs: []string{"product"}}
	if err := c.Normalize(); err != nil {
		t.Fatal(err)
	}
	if c.PollEvery != 15*time.Second || c.IdleFor != 5*time.Second || c.WakeFor != 120*time.Second || c.SubmitFor != 800*time.Millisecond {
		t.Fatalf("defaults: %+v", c)
	}
	if c.MCPServerName != "release-control" {
		t.Fatalf("MCP server default = %q", c.MCPServerName)
	}
	for _, v := range []string{"orch", "orch:0.1", "session_a"} {
		if !ValidTmuxTarget(v) {
			t.Fatalf("rejected %q", v)
		}
	}
	for _, v := range []string{"", "bad target", "x/0", "a" + strings.Repeat("x", 64)} {
		if ValidTmuxTarget(v) {
			t.Fatalf("accepted %q", v)
		}
	}
}

func TestMCPServerNameValidation(t *testing.T) {
	for _, name := range []string{"release-control", "rcp_server-1"} {
		c := Config{RCPURL: "https://example.invalid", SupervisorID: "sup", ProductIDs: []string{"product"}, MCPServerName: name}
		if err := c.Normalize(); err != nil {
			t.Fatalf("accepted name %q failed: %v", name, err)
		}
	}
	c := Config{RCPURL: "https://example.invalid", SupervisorID: "sup", ProductIDs: []string{"product"}, MCPServerName: "bad name"}
	if err := c.Normalize(); err == nil {
		t.Fatal("accepted invalid MCP server name")
	}
}

func TestAnsweredQuestionIDsAreInTheWakeMessage(t *testing.T) {
	adapter := &fakeAdapter{}
	event := testEvent("answerEvent", "codex", "session-12345678", "orch:0.1", "", "work_available")
	event.Cause = domain.ExecutionCauseQuestionContinuation
	event.WakeTarget.Source = "user_orchestrator"
	event.IntegrationID, event.GroupIDs = "", nil
	event.QuestionIDs = []string{"ab6d57c6be4792fdf5f529b03ba9737c", "bad id; rm -rf /"}
	runCycle(t, []domain.ExecutionEvent{event}, adapter)
	if len(adapter.requests) != 1 {
		t.Fatalf("wake=%+v", adapter.requests)
	}
	message := adapter.requests[0].Message
	if !strings.Contains(message, "Owner answered questions: ab6d57c6be4792fdf5f529b03ba9737c.") || strings.Contains(message, "rm -rf") {
		t.Fatalf("unexpected wake message: %s", message)
	}
}
