package supervisor

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/transport"
)

// This fixture uses the real command handler and SQLite application. Only pane
// readiness and clock advancement are controlled; no ACK semantics are mocked.
type deliveryLifecycle struct {
	t       *testing.T
	store   *persistence.SQLiteStore
	service *application.Service
	client  *http.Client
}

func newDeliveryLifecycle(t *testing.T, count int) *deliveryLifecycle {
	t.Helper()
	store, err := persistence.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "lifecycle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	service := application.New(store)
	fixture := &deliveryLifecycle{t: t, store: store, service: service, client: &http.Client{Transport: handlerTransport{transport.New(service, transport.Options{})}}}
	fixture.post(domain.Command{Action: "create_product", ID: "product1", Data: map[string]any{"name": "Delivery lifecycle"}})
	fixture.post(domain.Command{Action: "create_feature", ID: "feature1", ProductID: "product1", Data: map[string]any{"title": "Delivery lifecycle", "goal": "Recover deferred terminal delivery"}})
	ids := []string{"task1"}
	if count == 2 {
		ids = append(ids, "task2")
	}
	for _, id := range ids {
		fixture.post(domain.Command{Action: "create_integration", ID: id, FeatureID: "feature1", Data: map[string]any{"title": id, "objective": "Verify delivery"}})
	}
	fixture.post(domain.Command{Action: "create_execution_group", ProductID: "product1", Data: map[string]any{"name": "group", "orchestrator_id": "orch", "orchestrator_harness": map[string]any{"kind": "codex", "tmux_target": "orch"}, "integration_ids": ids}})
	return fixture
}

func (f *deliveryLifecycle) post(command domain.Command) {
	f.t.Helper()
	command.Actor = "test/lifecycle"
	raw, _ := json.Marshal(command)
	response, err := f.client.Post("http://localhost:8000/api/commands", "application/json", strings.NewReader(string(raw)))
	if err != nil {
		f.t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		var body any
		_ = json.NewDecoder(response.Body).Decode(&body)
		f.t.Fatalf("%s HTTP%d: %v", command.Action, response.StatusCode, body)
	}
}
func (f *deliveryLifecycle) events(due bool) []domain.ExecutionEvent {
	f.t.Helper()
	path := "http://localhost:8000/api/products/product1/execution-events?unresolved_only=true"
	if due {
		path += "&due_only=true"
	}
	response, err := f.client.Get(path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Items []domain.ExecutionEvent `json:"items"`
	}
	if err = json.NewDecoder(response.Body).Decode(&result); err != nil {
		f.t.Fatal(err)
	}
	return result.Items
}
func (f *deliveryLifecycle) advanceDue() {
	f.t.Helper()
	if err := f.store.Update(context.Background(), func(state *domain.State) error {
		past := time.Now().UTC().Add(-time.Second)
		for index := range state.ExecutionEvents {
			state.ExecutionEvents[index].Delivery.NextAttemptAt = past
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}
func (f *deliveryLifecycle) supervisor(adapter Adapter) *Supervisor {
	f.t.Helper()
	config := testConfig(f.t, "http://localhost:8000")
	config.RateLimit = "0s"
	supervisor, err := New(config, adapter)
	if err != nil {
		f.t.Fatal(err)
	}
	supervisor.Client.Transport = f.client.Transport
	return supervisor
}
func (f *deliveryLifecycle) cycle(supervisor *Supervisor) {
	f.t.Helper()
	if err := supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
		f.t.Fatal(err)
	}
}

func TestDeliveryRealServerMissingPasteModeRemainsRetryableUntilReady(t *testing.T) {
	fixture := newDeliveryLifecycle(t, 1)
	dir := t.TempDir()
	mode, pane, log := filepath.Join(dir, "mode"), filepath.Join(dir, "pane"), filepath.Join(dir, "commands")
	_ = os.WriteFile(mode, []byte("0"), 0600)
	_ = os.WriteFile(pane, []byte("ready"), 0600)
	t.Setenv("LIFECYCLE_MODE", mode)
	t.Setenv("LIFECYCLE_PANE", pane)
	t.Setenv("TMUX_LOG", log)
	tmux := filepath.Join(dir, "tmux")
	writeFakeTmux(t, tmux, `printf '%s\n' "$*" >> "$TMUX_LOG"
case "$1" in capture-pane) cat "$LIFECYCLE_PANE";; display-message) cat "$LIFECYCLE_MODE";; send-keys) if [ "$4" = Enter ]; then printf 'esc to interrupt\n' > "$LIFECYCLE_PANE"; fi;; esac`)
	config := testConfig(t, "http://localhost:8000")
	config.TmuxPath = tmux
	config.RateLimit = "0s"
	supervisor, err := New(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	supervisor.Client.Transport = fixture.client.Transport
	fixture.cycle(supervisor)
	events := fixture.events(false)
	if len(events) != 1 || events[0].Delivery.Terminal || len(events[0].Acknowledgements) != 1 || events[0].Acknowledgements[0].Outcome != "failed" || supervisor.observations[deltaKey(events[0])].Status != "pending" {
		t.Fatalf("missing mode retired event: %+v", events)
	}
	raw, _ := os.ReadFile(log)
	if strings.Contains(string(raw), "set-buffer") || strings.Contains(string(raw), "send-keys") {
		t.Fatal("terminal mutated before paste mode ready")
	}
	if len(fixture.events(true)) != 0 {
		t.Fatal("server retry delay was bypassed")
	}
	_ = os.WriteFile(mode, []byte("1"), 0600)
	fixture.advanceDue()
	fixture.cycle(supervisor)
	events = fixture.events(false)
	if len(events) != 1 || events[0].Delivery.Terminal || len(events[0].Acknowledgements) != 2 || events[0].Acknowledgements[1].Outcome != "delivered" || events[0].Resolution.ResolvedAt != nil {
		t.Fatalf("restored mode failed delivery lifecycle: %+v", events)
	}
}

func TestDeliveryRealServerActiveMixedBatchAcknowledgesEveryClaimAndRecovers(t *testing.T) {
	fixture := newDeliveryLifecycle(t, 2)
	for _, id := range []string{"task1", "task2"} {
		fixture.post(domain.Command{Action: "claim_execution", ProductID: "product1", IntegrationID: id, Data: map[string]any{"orchestrator_id": "orch", "agent_id": "worker"}})
	}
	fixture.post(domain.Command{Action: "report_execution", ProductID: "product1", IntegrationID: "task1", Data: map[string]any{"fence": float64(1), "state": "exited_incomplete", "reason": "turn ended"}})
	if err := fixture.store.Update(context.Background(), func(state *domain.State) error {
		old := time.Now().UTC().Add(-time.Hour)
		for index := range state.IntegrationExecutions {
			if state.IntegrationExecutions[index].IntegrationID == "task2" {
				state.IntegrationExecutions[index].LastProgress = &old
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.ReconcileExecutionsOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	adapter := &fakeAdapter{results: []WakeResult{{Outcome: SkippedActive, Detail: "active pane"}, {Outcome: Delivered, Detail: "ready"}}}
	supervisor := fixture.supervisor(adapter)
	fixture.cycle(supervisor)
	events := fixture.events(false)
	if len(events) != 2 || len(adapter.requests) != 1 {
		t.Fatalf("expected real mixed batch: %+v", events)
	}
	for _, event := range events {
		expected := "failed"
		if domain.IsGuardedExecutionWake(event.Type) {
			expected = "skipped_active"
		}
		if event.Delivery.Terminal || len(event.Acknowledgements) != 1 || event.Acknowledgements[0].Outcome != expected || supervisor.observations[deltaKey(event)].Status != "pending" {
			t.Fatalf("invalid ACK or retired mixed claim: %+v", event)
		}
	}
	if len(fixture.events(true)) != 0 {
		t.Fatal("ACK retry delays ignored")
	}
	fixture.advanceDue()
	fixture.cycle(supervisor)
	for _, event := range fixture.events(false) {
		if event.Delivery.Terminal || len(event.Acknowledgements) != 2 || event.Acknowledgements[1].Outcome != "delivered" || event.Resolution.ResolvedAt != nil {
			t.Fatalf("mixed recovery failed: %+v", event)
		}
	}
	if len(adapter.requests) != 2 {
		t.Fatal("deferred mixed batch never recovered")
	}
}
