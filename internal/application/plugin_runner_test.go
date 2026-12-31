package application

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"releasecontrol/internal/auth"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

func TestPluginRunnerIsolatesFailurePanicAndTimeoutAndHidesStatusFromMember(t *testing.T) {
	s := New(&memoryStore{state: domain.EmptyState()})
	var successes atomic.Int32
	const interval = 15 * time.Millisecond
	s.plugins = []plugin.Plugin{{ID: "test", Title: "Test", InUse: func(*domain.State) bool { return true }, Jobs: []plugin.Job{
		{Name: "fails", Interval: interval, Timeout: 30 * time.Millisecond, Run: func(context.Context, plugin.Host) error { return errors.New("failed") }},
		{Name: "panics", Interval: interval, Timeout: 30 * time.Millisecond, Run: func(context.Context, plugin.Host) error { panic("boom") }},
		{Name: "hangs", Interval: interval, Timeout: 30 * time.Millisecond, Run: func(ctx context.Context, _ plugin.Host) error { <-ctx.Done(); return ctx.Err() }},
		{Name: "succeeds", Interval: interval, Timeout: 30 * time.Millisecond, Run: func(context.Context, plugin.Host) error { successes.Add(1); return nil }},
	}}}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	s.RunPluginJobs(ctx)
	if successes.Load() < 2 {
		t.Fatalf("healthy job delayed by failures: %d runs", successes.Load())
	}
	deadline := time.After(time.Second)
	for {
		s.pluginRuntime.mu.Lock()
		running := false
		for _, status := range s.pluginRuntime.jobs {
			running = running || status.Running
		}
		s.pluginRuntime.mu.Unlock()
		if !running {
			break
		}
		select {
		case <-deadline:
			t.Fatal("responsive jobs did not return after shutdown")
		case <-time.After(time.Millisecond):
		}
	}
	admin := pluginAdminContext()
	value, err := s.Plugins(admin, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var listed []struct {
		Jobs []struct {
			Name      string     `json:"name"`
			LastRun   *time.Time `json:"last_run"`
			LastError string     `json:"last_error"`
			Running   bool       `json:"running"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil || len(listed) != 1 || len(listed[0].Jobs) != 4 {
		t.Fatalf("administrator jobs = %s, %v", raw, err)
	}
	wantErrors := map[string]string{"fails": "failed", "panics": "panic: boom", "hangs": "context deadline exceeded", "succeeds": ""}
	for _, job := range listed[0].Jobs {
		if job.LastRun == nil || job.Running || !strings.Contains(job.LastError, wantErrors[job.Name]) {
			t.Fatalf("job status = %+v", job)
		}
	}
	member := auth.WithPrincipal(context.Background(), auth.Principal{ID: "human/member", Kind: "human", Role: "member", Permissions: []string{"read"}})
	value, err = s.Plugins(member, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "jobs") || strings.Contains(string(raw), "failed") || strings.Contains(string(raw), "boom") {
		t.Fatalf("member saw job status: %s", raw)
	}
}

func TestPluginRunnerDoesNotOverlapJobIgnoringCancellation(t *testing.T) {
	s := New(&memoryStore{state: domain.EmptyState()})
	var starts atomic.Int32
	block := make(chan struct{})
	returned := make(chan struct{})
	s.plugins = []plugin.Plugin{{ID: "test", Title: "Test", InUse: func(*domain.State) bool { return true }, Jobs: []plugin.Job{{
		Name: "blocked", Interval: 5 * time.Millisecond, Timeout: 10 * time.Millisecond,
		Run: func(context.Context, plugin.Host) error {
			starts.Add(1)
			<-block
			close(returned)
			return nil
		},
	}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Millisecond)
	defer cancel()
	finished := make(chan struct{})
	go func() { s.RunPluginJobs(ctx); close(finished) }()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("shutdown waited for a job ignoring cancellation")
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("job started %d times before returning", got)
	}
	s.pluginRuntime.mu.Lock()
	status := s.pluginRuntime.jobs["test/blocked"]
	s.pluginRuntime.mu.Unlock()
	if !status.Running || status.LastError != context.DeadlineExceeded.Error() {
		t.Fatalf("timeout was not reported while job remained running: %+v", status)
	}
	close(block)
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("blocked job did not return")
	}
	deadline := time.After(time.Second)
	for {
		s.pluginRuntime.mu.Lock()
		running := s.pluginRuntime.jobs["test/blocked"].Running
		s.pluginRuntime.mu.Unlock()
		if !running {
			break
		}
		select {
		case <-deadline:
			t.Fatal("job remained marked running after return")
		case <-time.After(time.Millisecond):
		}
	}
}
