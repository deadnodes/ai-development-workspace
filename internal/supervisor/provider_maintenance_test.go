package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type providerMaintenanceAdapter struct {
	fakeAdapter
	calls int
	err   error
}

func (a *providerMaintenanceAdapter) MaintainProviders(context.Context) error {
	a.calls++
	return a.err
}

func TestProviderMaintenanceRunsWithoutEventsAndThrottlesAttempts(t *testing.T) {
	config := testConfig(t, "http://localhost:8000")
	config.QuotaFallbackPath = "/host/helper"
	adapter := &providerMaintenanceAdapter{err: errors.New("temporarily unavailable")}
	s, err := New(config, adapter)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.Now = func() time.Time { return now }
	if err := s.maintainProviders(context.Background()); err == nil || adapter.calls != 1 {
		t.Fatalf("maintenance not called without events: %d %v", adapter.calls, err)
	}
	now = now.Add(59 * time.Second)
	if err := s.maintainProviders(context.Background()); err != nil || adapter.calls != 1 {
		t.Fatalf("failed maintenance spun before cooldown: %d %v", adapter.calls, err)
	}
	now = now.Add(time.Second)
	adapter.err = nil
	if err := s.maintainProviders(context.Background()); err != nil || adapter.calls != 2 {
		t.Fatalf("maintenance did not retry after minute: %d %v", adapter.calls, err)
	}
	if len(adapter.requests) != 0 || len(s.wakes) != 0 {
		t.Fatal("provider maintenance manufactured execution evidence")
	}
}

func TestProviderMaintenanceRequiresHookAndAllowedClaude(t *testing.T) {
	for _, hook := range []bool{false, true} {
		config := testConfig(t, "http://localhost:8000")
		if hook {
			config.QuotaFallbackPath = "/host/helper"
			config.AllowedKinds = []string{"codex"}
		}
		adapter := &providerMaintenanceAdapter{}
		s, err := New(config, adapter)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.maintainProviders(context.Background()); err != nil || adapter.calls != 0 {
			t.Fatalf("disabled maintenance called helper: %d %v", adapter.calls, err)
		}
	}
}

func TestProviderMaintenanceHelperProtocol(t *testing.T) {
	adapter, _, log := quotaAdapter(t, `printf '{"maintained":0}'`, false)
	arguments := filepath.Join(t.TempDir(), "arguments")
	t.Setenv("QUOTA_ARGS", arguments)
	writeFake(t, adapter.Config.QuotaFallbackPath, `printf '%s' "$*" > "$QUOTA_ARGS"
cat > "$QUOTA_REQUEST"
printf '{"maintained":0}'
`)
	if err := adapter.MaintainProviders(context.Background()); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(arguments)
	if err != nil || string(args) != "--maintain" {
		t.Fatalf("wrong maintenance invocation: %s %v", args, err)
	}
	data, err := os.ReadFile(os.Getenv("QUOTA_REQUEST"))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		AllowedKinds []string `json:"allowed_kinds"`
	}
	if err := json.Unmarshal(data, &payload); err != nil || len(payload.AllowedKinds) != len(adapter.Config.AllowedKinds) || strings.Contains(string(data), "session_ref") {
		t.Fatalf("unsafe maintenance request: %s %v", data, err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("maintenance adapter touched tmux directly")
	}
}

func TestProviderMaintenanceRejectsMalformedResults(t *testing.T) {
	for _, output := range []string{"null", "[]", "{} {}", "invalid"} {
		adapter, _, _ := quotaAdapter(t, "printf '"+output+"'", false)
		if err := adapter.MaintainProviders(context.Background()); err == nil {
			t.Fatalf("accepted malformed maintenance output %q", output)
		}
	}
}

func TestProviderMaintenanceInheritedPipeIsBounded(t *testing.T) {
	adapter, _, _ := quotaAdapter(t, "sleep 2 & printf '{}'", false)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := adapter.MaintainProviders(ctx); err == nil {
		t.Fatal("accepted timed-out maintenance")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("maintenance child stalled supervisor for %s", elapsed)
	}
}
