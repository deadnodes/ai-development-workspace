package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/domain"
)

func TestDeltaBurstAcrossPagesDebouncedBoundedAndOverflowRetained(t *testing.T) {
	now := time.Now().UTC()
	config := testConfig(t, "http://localhost:8000")
	config.BatchWindow = "30s"
	config.RateLimit = "0s"
	adapter := &fakeAdapter{}
	supervisor, err := New(config, adapter)
	if err != nil {
		t.Fatal(err)
	}
	supervisor.Now = func() time.Time { return now }
	var events []domain.ExecutionEvent
	for i := 0; i < 25; i++ {
		event := testEvent(fmt.Sprintf("event%d", i), "codex", "session-12345678", "orch:0.1", "group1", "execution_continuation_required")
		event.IntegrationID = fmt.Sprintf("task%d", i)
		events = append(events, event)
	}
	api := &fakeRCP{}
	supervisor.Client.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			api.ServeHTTP(w, r)
			return
		}
		page, cursor := events[:12], "second"
		if r.URL.Query().Get("cursor") == "second" {
			page, cursor = events[12:], ""
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": page, "next_cursor": cursor})
	})}
	cycle := func() {
		t.Helper()
		if err := supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
			t.Fatal(err)
		}
	}
	cycle()
	now = now.Add(29 * time.Second)
	cycle()
	if len(adapter.requests) != 0 || api.claims != 0 {
		t.Fatal("debounce consumed delivery")
	}
	now = now.Add(time.Second)
	cycle()
	if len(adapter.requests) != 1 || len(adapter.requests[0].Events) != 20 || api.claims != 20 {
		t.Fatalf("not one bounded cross-page batch: wakes=%d claims=%d", len(adapter.requests), api.claims)
	}
	cycle()
	if len(adapter.requests) != 2 || len(adapter.requests[1].Events) != 5 || api.claims != 25 {
		t.Fatalf("overflow lost: wakes=%d claims=%d", len(adapter.requests), api.claims)
	}
	if strings.Contains(adapter.requests[0].Message, "continue every member") || !strings.Contains(adapter.requests[0].Message, "Stop is not completion") {
		t.Fatal(adapter.requests[0].Message)
	}
}

func TestDeltaUnknownAndDeliveredSurviveRestartWhileNewGenerationRearms(t *testing.T) {
	for _, result := range []WakeResult{{Outcome: Delivered}, {Outcome: Failed, Detail: "wake not observed"}} {
		t.Run(string(result.Outcome), func(t *testing.T) {
			adapter := &fakeAdapter{results: []WakeResult{result}}
			event := testEvent("event1", "codex", "session-12345678", "orch:0.1", "group1", "execution_continuation_required")
			event.Fence = 3
			event.ConditionGeneration = 7
			supervisor, api := runCycle(t, []domain.ExecutionEvent{event}, adapter)
			config := supervisor.Config
			config.RateLimit = "0s"
			restarted, err := New(config, adapter)
			if err != nil {
				t.Fatal(err)
			}
			if err = restarted.loadState(); err != nil {
				t.Fatal(err)
			}
			restarted.Client.Transport = supervisor.Client.Transport
			// Recreated event identity is not a new semantic task change.
			api.events[0].ID = "regenerated"
			if err = restarted.Cycle(context.Background(), "product1", "test-token"); err != nil {
				t.Fatal(err)
			}
			if len(adapter.requests) != 1 {
				t.Fatal("unchanged task replayed after restart")
			}
			api.events[0].ConditionGeneration++
			if err = restarted.Cycle(context.Background(), "product1", "test-token"); err != nil {
				t.Fatal(err)
			}
			if len(adapter.requests) != 2 {
				t.Fatal("new generation suppressed by previous delivery")
			}
		})
	}
}

func TestDeltaPendingWaitsAndSendingIntentRemainConservative(t *testing.T) {
	for _, result := range []WakeResult{{Outcome: SkippedActive}, {Outcome: Failed, Detail: "permission prompt"}, {Outcome: Failed, Detail: "provider usage limit reached"}, {Outcome: Failed, Detail: "busy"}} {
		t.Run(result.Detail+string(result.Outcome), func(t *testing.T) {
			adapter := &fakeAdapter{results: []WakeResult{result}}
			event := testEvent("event1", "codex", "session-12345678", "orch:0.1", "group1", "execution_continuation_required")
			supervisor, api := runCycle(t, []domain.ExecutionEvent{event}, adapter)
			supervisor.Config.RateFor = 0
			if supervisor.observations[deltaKey(event)].Status != "pending" {
				t.Fatal("deferred observation lost")
			}
			if err := supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
				t.Fatal(err)
			}
			if len(adapter.requests) != 2 || len(api.acks) != 2 {
				t.Fatal("deferred task did not resume")
			}
			supervisor.setDeltaStatus([]domain.ExecutionEvent{event}, "sending")
			if err := supervisor.saveState(); err != nil {
				t.Fatal(err)
			}
			restarted, err := New(supervisor.Config, adapter)
			if err != nil {
				t.Fatal(err)
			}
			if err = restarted.loadState(); err != nil {
				t.Fatal(err)
			}
			restarted.Client.Transport = supervisor.Client.Transport
			if err = restarted.Cycle(context.Background(), "product1", "test-token"); err != nil {
				t.Fatal(err)
			}
			if len(adapter.requests) != 2 {
				t.Fatal("crash intent replayed")
			}
		})
	}
}

func TestDeltaScopeAndStableProgressIdentity(t *testing.T) {
	event := idleTestEvent(domain.EventGroupMemberStale, time.Now().UTC())
	initial := deltaKey(event)
	event.ID = "recreated"
	event.Delivery.Attempts = 22
	age := int64(99999)
	event.GroupIdle.Members[0].SecondsSinceLastProgress = &age
	if deltaKey(event) != initial {
		t.Fatal("elapsed time or retry rearmed unchanged work")
	}
	clock := time.Now().UTC()
	event.GroupIdle.Members[0].ProgressClockAt = &clock
	if deltaKey(event) == initial {
		t.Fatal("meaningful progress failed to rearm")
	}
	event.Owner = "another-owner"
	if deltaKey(event) == initial {
		t.Fatal("owner identity not isolated")
	}
	adapter := &fakeAdapter{}
	_, api := runCycle(t, []domain.ExecutionEvent{{ProductID: "another-product", ID: "foreign"}}, adapter)
	if len(adapter.requests) != 0 || api.claims != 0 {
		t.Fatal("foreign product delivered")
	}
}

// A real isolated tmux server and inert stdin receiver exercise terminal
// delivery, without contacting any model or touching the operator's sessions.
func TestDeltaRealTmuxIsolatedBatchSmoke(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	dir := t.TempDir()
	socket := filepath.Join("/tmp", fmt.Sprintf("rcp-batch-%d-%d.sock", os.Getpid(), time.Now().UnixNano()))
	receiver := filepath.Join(dir, "receiver.py")
	captured := filepath.Join(dir, "raw-input")
	program := `import os,sys,time,tty
f=sys.stdin.fileno()
tty.setraw(f)
sys.stdout.write("\x1b[?2004hfixture ready\r\n");sys.stdout.flush()
data=b""
while not data.endswith(b"\r"):
 data+=os.read(f,4096)
with open(sys.argv[1],"wb") as out:out.write(data)
sys.stdout.write("\r\nesc to interrupt\r\n");sys.stdout.flush()
time.sleep(30)
`
	if err = os.WriteFile(receiver, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, tmux, append([]string{"-S", socket}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture tmux: %v %s", err, output)
		}
		return output
	}
	run("-f", "/dev/null", "new-session", "-d", "-s", "fixture", python, receiver, captured)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, tmux, "-S", socket, "kill-server").Run()
	})
	ready := false
	for i := 0; i < 100; i++ {
		if strings.Contains(string(run("capture-pane", "-p", "-t", "fixture")), "fixture ready") {
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		t.Fatal("fixture receiver never ready")
	}
	config := testConfig(t, "http://localhost:8000")
	config.SubmitDelay = "1ms"
	config.TmuxPath = filepath.Join(dir, "tmux-wrapper")
	writeFake(t, config.TmuxPath, fmt.Sprintf("exec %q -S %q \"$@\"", tmux, socket))
	supervisor, err := New(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := &fakeRCP{}
	supervisor.Client.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			api.ServeHTTP(w, r)
			return
		}
		event := testEvent("first", "codex", "session-12345678", "fixture:0.0", "group1", "execution_continuation_required")
		event.IntegrationID = "task1"
		cursor := "second"
		if r.URL.Query().Get("cursor") == "second" {
			event.ID = "second"
			event.IntegrationID = "task2"
			cursor = ""
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []domain.ExecutionEvent{event}, "next_cursor": cursor})
	})}
	if err = supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	if len(api.acks) != 2 || api.acks[0].Outcome != string(Delivered) || api.acks[1].Outcome != string(Delivered) {
		t.Fatalf("fixture batch ACK: %+v pane=%q", api.acks, run("capture-pane", "-p", "-t", "fixture"))
	}
	if err = supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	if api.claims != 2 {
		t.Fatal("unchanged real tmux batch claimed twice")
	}
	raw, err := os.ReadFile(captured)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "\x1b[200~") != 1 || strings.Count(string(raw), "\x1b[201~") != 1 || strings.Count(string(raw), "\r") != 1 || !strings.HasPrefix(string(raw), "\x1b[200~[RCP supervisor]") || !strings.HasSuffix(string(raw), "\x1b[201~\r") || !strings.Contains(string(raw), "\ntask1:") || !strings.Contains(string(raw), "\ntask2:") {
		t.Fatalf("batch was not one complete protected paste plus submit: %q", raw)
	}

}

func TestDeltaMixedTaskReasonsAndGroupsUseOneScopedBatch(t *testing.T) {
	turn := testEvent("turn", "codex", "session-12345678", "orch:0.1", "group1", "execution_continuation_required")
	stalled := testEvent("stall", "codex", "session-12345678", "orch:0.1", "group2", "execution_stalled")
	stalled.IntegrationID = "stalled-task"
	member := idleTestEvent(domain.EventGroupMemberStale, time.Now().UTC())
	member.WakeTarget = turn.WakeTarget
	member.GroupIdle.GroupID = "group1"
	member.GroupIdle.Members = []domain.ExecutionGroupIdleMember{{IntegrationID: "payload-task", NextAction: "resume"}, {IntegrationID: turn.IntegrationID, NextAction: "claim"}}
	member.GroupIdle.MemberTotal = 2
	adapter := &fakeAdapter{}
	_, api := runCycle(t, []domain.ExecutionEvent{turn, stalled, member}, adapter)
	if len(adapter.requests) != 1 || len(api.acks) != 3 || !adapter.requests[0].IdleCheck {
		t.Fatalf("mixed batch split: %+v %+v", adapter.requests, api.acks)
	}
	message := adapter.requests[0].Message
	for _, required := range []string{"group_id=group1", "group_id=group2", "stalled-task:", "payload-task:", "integration:"} {
		if !strings.Contains(message, required) {
			t.Fatalf("missing %s: %s", required, message)
		}
	}
	if strings.Count(message, "\nintegration:") != 1 || strings.Contains(message, "follow each member") || strings.Contains(message, "continue every member") {
		t.Fatal(message)
	}
}

func TestDeltaPermissionMenusDeferWithoutTerminalMutation(t *testing.T) {
	for _, pane := range []string{
		"Allow the codebase-memory-mcp MCP server to run tool \"list_projects\"?\n1. Yes, just this once\n2. Yes, and remember for this session\n3. No",
		"Allow for this session\nAlways allow",
		"Do you want to proceed?\n1. Yes\n2. No",
	} {
		t.Run(pane[:min(len(pane), 24)], func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "commands")
			capture := filepath.Join(dir, "capture")
			_ = os.WriteFile(capture, []byte(pane), 0600)
			t.Setenv("TMUX_LOG", log)
			t.Setenv("DELTA_CAPTURE", capture)
			tmux := filepath.Join(dir, "tmux")
			writeFakeTmux(t, tmux, `printf '%s\n' "$*" >> "$TMUX_LOG"
case "$1" in capture-pane) cat "$DELTA_CAPTURE";; *) exit 7;; esac`)
			config := testConfig(t, "http://localhost:8000")
			config.TmuxPath = tmux
			adapter := ExecAdapter{Config: config}
			result := adapter.Wake(context.Background(), WakeRequest{Kind: "codex", TmuxTarget: "orch", Message: "[RCP supervisor] changed task", Events: []domain.ExecutionEvent{{ID: "new"}}})
			raw, _ := os.ReadFile(log)
			if result.Detail != "permission prompt" || strings.Contains(string(raw), "send-keys") || strings.Contains(string(raw), "paste-buffer") {
				t.Fatalf("permission menu mutated: %+v %s", result, raw)
			}
		})
	}
}

func TestDeltaTypesExactChangedTextDespiteOldSupervisorTranscript(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "commands")
	pane := filepath.Join(dir, "pane")
	_ = os.WriteFile(pane, []byte("[RCP supervisor] old result\nDone\n> "), 0600)
	t.Setenv("TMUX_LOG", log)
	t.Setenv("DELTA_PANE", pane)
	tmux := filepath.Join(dir, "tmux")
	writeFakeTmux(t, tmux, `printf '%s\n' "$*" >> "$TMUX_LOG"
case "$1" in capture-pane) cat "$DELTA_PANE";; display-message) printf '1\n';; send-keys) if [ "$4" = Enter ]; then printf 'esc to interrupt\n' > "$DELTA_PANE"; fi;; esac`)
	config := testConfig(t, "http://localhost:8000")
	config.TmuxPath = tmux
	result := (ExecAdapter{Config: config}).Wake(context.Background(), WakeRequest{Kind: "codex", TmuxTarget: "orch", Message: "[RCP supervisor] exact NEW task delta", Events: []domain.ExecutionEvent{{ID: "new"}}})
	raw, _ := os.ReadFile(log)
	if result.Outcome != Delivered || !strings.Contains(string(raw), "set-buffer -b") || !strings.Contains(string(raw), "[RCP supervisor] exact NEW task delta") || strings.Contains(string(raw), "send-keys -t %1 -l") {
		t.Fatalf("fresh delta not typed: %+v %s", result, raw)
	}
}

func TestDeltaJournalCapacityDefersNewWorkWithoutEvictingDedupOrUnknown(t *testing.T) {
	config := testConfig(t, "http://localhost:8000")
	adapter := &fakeAdapter{}
	supervisor, err := New(config, adapter)
	if err != nil {
		t.Fatal(err)
	}
	supervisor.observations = map[string]deltaObservation{}
	for i := 0; i < maxDeltaObservations; i++ {
		supervisor.observations[fmt.Sprintf("retained-%d", i)] = deltaObservation{Status: "delivered"}
	}
	supervisor.observations["retained-0"] = deltaObservation{Status: "unknown"}
	api := &fakeRCP{events: []domain.ExecutionEvent{testEvent("new", "codex", "session-12345678", "orch", "group1", "execution_continuation_required")}}
	supervisor.Client.Transport = handlerTransport{api}
	if err = supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	if len(supervisor.observations) != maxDeltaObservations || supervisor.observations["retained-0"].Status != "unknown" || len(adapter.requests) != 0 || api.claims != 0 {
		t.Fatal("journal overflow evicted history or delivered untracked input")
	}
	restarted, err := New(config, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err = restarted.loadState(); err != nil {
		t.Fatal(err)
	}
	if len(restarted.observations) != maxDeltaObservations {
		t.Fatal("bounded journal failed restart")
	}
}

func TestDeltaWholeIdlePreviewsBudgetedBeforeClaimsAndDeliveredLater(t *testing.T) {
	var events []domain.ExecutionEvent
	for g := 0; g < 3; g++ {
		event := idleTestEvent(domain.EventGroupMemberStale, time.Now().UTC())
		event.ID = fmt.Sprintf("event%d", g)
		event.WakeTarget.GroupID = fmt.Sprintf("group%d", g)
		event.GroupIdle.GroupID = event.WakeTarget.GroupID
		event.GroupIdle.Members = nil
		event.GroupIdle.MemberTotal = 10
		for i := 0; i < 10; i++ {
			event.GroupIdle.Members = append(event.GroupIdle.Members, domain.ExecutionGroupIdleMember{IntegrationID: fmt.Sprintf("task-%d-%d", g, i), NextAction: "resume"})
		}
		events = append(events, event)
	}
	adapter := &fakeAdapter{}
	supervisor, api := runCycle(t, events, adapter)
	supervisor.Config.IdleRateFor = 0
	if api.claims != 2 || len(adapter.requests) != 1 || len(adapter.requests[0].Events) != 2 {
		t.Fatalf("overflow event claimed before capacity: %d %+v", api.claims, adapter.requests)
	}
	if supervisor.observations[deltaKey(events[2])].Status != "pending" {
		t.Fatal("omitted whole event was acknowledged")
	}
	if err := supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	if len(adapter.requests) != 2 || api.claims != 3 || !strings.Contains(adapter.requests[1].Message, "task-2-9:") {
		t.Fatal("whole event overflow did not deliver remaining task references")
	}
}

func TestDeltaUnavailablePasteModeDefersBeforeSendAndRetriesSafely(t *testing.T) {
	dir := t.TempDir()
	mode := filepath.Join(dir, "mode")
	pane := filepath.Join(dir, "pane")
	log := filepath.Join(dir, "commands")
	_ = os.WriteFile(mode, []byte("0"), 0600)
	_ = os.WriteFile(pane, []byte("ready"), 0600)
	t.Setenv("DELTA_MODE", mode)
	t.Setenv("DELTA_PANE", pane)
	t.Setenv("TMUX_LOG", log)
	tmux := filepath.Join(dir, "tmux")
	writeFakeTmux(t, tmux, `printf '%s\n' "$*" >> "$TMUX_LOG"
case "$1" in capture-pane) cat "$DELTA_PANE";; display-message) cat "$DELTA_MODE";; send-keys) if [ "$4" = Enter ]; then printf 'esc to interrupt\n' > "$DELTA_PANE"; fi;; esac`)
	config := testConfig(t, "http://localhost:8000")
	config.TmuxPath = tmux
	config.RateLimit = "0s"
	supervisor, err := New(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	event := testEvent("event", "codex", "session-12345678", "orch", "group1", "execution_continuation_required")
	api := &fakeRCP{events: []domain.ExecutionEvent{event}}
	supervisor.Client.Transport = handlerTransport{api}
	if err = supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(log)
	if supervisor.observations[deltaKey(event)].Status != "pending" || strings.Contains(string(raw), "set-buffer") || strings.Contains(string(raw), "send-keys") {
		t.Fatalf("missing paste mode mutated terminal or lost pending task: %s", raw)
	}
	_ = os.WriteFile(mode, []byte("1"), 0600)
	if err = supervisor.Cycle(context.Background(), "product1", "test-token"); err != nil {
		t.Fatal(err)
	}
	if supervisor.observations[deltaKey(event)].Status != "delivered" || api.acks[len(api.acks)-1].Outcome != string(Delivered) {
		t.Fatalf("paste mode recovery did not deliver: %+v", api.acks)
	}
}
