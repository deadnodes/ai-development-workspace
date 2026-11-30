package supervisor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQuotaBlockedOnlyRecentProviderUI(t *testing.T) {
	for _, marker := range []string{
		"⚠ Usage limit reached · limit resets 2pm",
		"You've hit your 5-hour limit · resets 2pm",
		"You've hit your usage limit. Upgrade your plan.",
		"You have reached your ChatGPT usage limit",
	} {
		if !paneQuotaBlocked([]byte(marker)) {
			t.Fatalf("missed limit %q", marker)
		}
		if paneQuotaBlocked([]byte(marker + "\n" + strings.Repeat("healthy output\n", 9))) {
			t.Fatalf("stale limit blocked work: %q", marker)
		}
	}
	for _, quoted := range []string{"❯ Usage limit reached", "> You've hit your usage limit", "Feature: Usage limit reached", "echo Usage limit reached"} {
		if paneQuotaBlocked([]byte(quoted)) {
			t.Fatalf("quoted text authorized provider takeover: %q", quoted)
		}
	}
	if paneQuotaBlocked([]byte("rate_limit=15m\nReady")) {
		t.Fatal("wake throttling was mistaken for subscription quota")
	}
}

func quotaAdapter(t *testing.T, helperBody string, blocked bool) (ExecAdapter, WakeRequest, string) {
	t.Helper()
	dir := t.TempDir()
	config := testConfig(t, "http://localhost:8000")
	config.SubmitFor = time.Millisecond
	config.TmuxPath = filepath.Join(dir, "tmux")
	config.QuotaFallbackPath = filepath.Join(dir, "fallback")
	log := filepath.Join(dir, "tmux.log")
	source, replacement := filepath.Join(dir, "source"), filepath.Join(dir, "replacement")
	t.Setenv("QUOTA_TMUX_LOG", log)
	t.Setenv("QUOTA_SOURCE", source)
	t.Setenv("QUOTA_REPLACEMENT", replacement)
	t.Setenv("QUOTA_REQUEST", filepath.Join(dir, "request.json"))
	text := "Ready\n"
	if blocked {
		text = "⚠ Usage limit reached · limit resets 2pm\n"
	}
	if err := os.WriteFile(source, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, []byte("Codex ready\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeFake(t, config.TmuxPath, `printf '%s\n' "$*" >> "$QUOTA_TMUX_LOG"
case "$1" in
display)
  case "$4" in
    codex-fallback:0.0) printf '%%2 $2 codex-fallback\n';;
    orch:0.0) printf '%%1 $1 orch\n';;
    *) exit 1;;
  esac;;
capture-pane)
  case "$4" in
    %1) cat "$QUOTA_SOURCE";;
    %2) cat "$QUOTA_REPLACEMENT";;
    *) exit 1;;
  esac;;
display-message) test "$4" = %2 && printf '1\n';;
set-buffer) exit 0;;
send-keys)
  test "$3" = %2 || exit 9
  case "$4" in Enter) printf 'esc to interrupt\n' > "$QUOTA_REPLACEMENT";; esac;;
*) exit 9;;
esac`)
	writeFake(t, config.QuotaFallbackPath, `cat > "$QUOTA_REQUEST"
`+helperBody)
	request := WakeRequest{Kind: "claude_code", SessionRef: "claude-session-1234", TmuxTarget: "orch:0.0", GroupID: "group1234", Message: "[RCP supervisor] resume work"}
	return ExecAdapter{Config: config}, request, log
}

func TestQuotaFallbackDeliversOnlyToCodexAndSendsBoundedIdentity(t *testing.T) {
	for _, blocked := range []bool{true, false} {
		t.Run(map[bool]string{true: "quota", false: "sticky"}[blocked], func(t *testing.T) {
			adapter, request, log := quotaAdapter(t, `printf '{"kind":"codex","session_ref":"codex-session-1234","tmux_target":"codex-fallback:0.0"}'`, blocked)
			result := adapter.Wake(context.Background(), request)
			if result.Outcome != Delivered {
				t.Fatalf("result %+v", result)
			}
			commands, err := os.ReadFile(log)
			if err != nil || !strings.Contains(string(commands), "send-keys -t %2") || strings.Contains(string(commands), "send-keys -t %1") {
				t.Fatalf("unsafe routing: %s (%v)", commands, err)
			}
			data, err := os.ReadFile(os.Getenv("QUOTA_REQUEST"))
			if err != nil {
				t.Fatal(err)
			}
			var payload quotaFallbackRequest
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.QuotaBlocked != blocked || payload.PaneID != "%1" || payload.GroupID != request.GroupID || strings.Contains(string(data), "resume work") {
				t.Fatalf("wrong helper payload: %s", data)
			}
		})
	}
}

func TestQuotaFallbackFailsClosed(t *testing.T) {
	for name, body := range map[string]string{
		"both exhausted": `printf '{}'`,
		"failed helper":  "exit 1",
		"malformed":      `printf 'not json'`,
		"extra output":   `printf '{} {}'`,
		"extra field":    `printf '{"kind":"codex","session_ref":"codex-session-1234","tmux_target":"codex-fallback:0.0","command":"bad"}'`,
		"wrong kind":     `printf '{"kind":"claude_code","session_ref":"codex-session-1234","tmux_target":"codex-fallback:0.0"}'`,
		"same pane":      `printf '{"kind":"codex","session_ref":"codex-session-1234","tmux_target":"orch:0.0"}'`,
		"alias only":     `printf '{"kind":"codex","session_ref":"codex-session-1234","tmux_target":"codex-fallback"}'`,
		"shell target":   `printf '{"kind":"codex","session_ref":"codex-session-1234","tmux_target":"codex-fallback:0.0;bad"}'`,
		"oversized":      "head -c 17000 /dev/zero",
	} {
		t.Run(name, func(t *testing.T) {
			adapter, request, log := quotaAdapter(t, body, true)
			result := adapter.Wake(context.Background(), request)
			commands, _ := os.ReadFile(log)
			if result.Outcome != Failed || strings.Contains(string(commands), "send-keys") || strings.Contains(string(commands), "set-buffer") {
				t.Fatalf("unsafe result %+v commands %s", result, commands)
			}
		})
	}
}

func TestQuotaFallbackDoesNotRunOnActiveOrMCPReconnectPane(t *testing.T) {
	for _, reconnect := range []bool{false, true} {
		adapter, request, log := quotaAdapter(t, "exit 9", true)
		if reconnect {
			request.Confirmation = "reconnected to release-control"
		} else {
			if err := os.WriteFile(os.Getenv("QUOTA_SOURCE"), []byte("Usage limit reached\nesc to interrupt\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		result := adapter.Wake(context.Background(), request)
		if _, err := os.Stat(os.Getenv("QUOTA_REQUEST")); !os.IsNotExist(err) {
			t.Fatal("helper ran during active work or MCP reconnect")
		}
		commands, _ := os.ReadFile(log)
		if result.Outcome == Delivered || strings.Contains(string(commands), "send-keys") {
			t.Fatalf("unsafe result %+v commands %s", result, commands)
		}
	}
}

func TestQuotaFallbackCodexBlockedNeverSubmits(t *testing.T) {
	adapter, request, log := quotaAdapter(t, "exit 9", true)
	request.Kind = "codex"
	result := adapter.Wake(context.Background(), request)
	commands, _ := os.ReadFile(log)
	if result.Outcome != Failed || strings.Contains(string(commands), "send-keys") {
		t.Fatalf("quota was reported accepted: %+v %s", result, commands)
	}
	if _, err := os.Stat(os.Getenv("QUOTA_REQUEST")); !os.IsNotExist(err) {
		t.Fatal("Codex quota recursively invoked fallback")
	}
}

func TestQuotaFallbackConfigRequiresAbsolutePath(t *testing.T) {
	for _, path := range []string{"fallback", "/tmp/fallback\nargument"} {
		config := testConfig(t, "http://localhost:8000")
		config.QuotaFallbackPath = path
		if config.Normalize() == nil {
			t.Fatalf("accepted unsafe path %q", path)
		}
	}
}

func TestQuotaFallbackCancellationNeverSubmits(t *testing.T) {
	adapter, request, log := quotaAdapter(t, "sleep 1", true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := adapter.Wake(ctx, request)
	commands, _ := os.ReadFile(log)
	if result.Outcome == Delivered || strings.Contains(string(commands), "send-keys") {
		t.Fatalf("cancelled fallback submitted %+v %s", result, commands)
	}
}

func TestQuotaFallbackRespectsAllowedKindsBeforeCallingHelper(t *testing.T) {
	adapter, request, log := quotaAdapter(t, "exit 9", true)
	adapter.Config.AllowedKinds = []string{"claude_code"}
	result := adapter.Wake(context.Background(), request)
	commands, _ := os.ReadFile(log)
	if result.Outcome != Failed || strings.Contains(string(commands), "send-keys") {
		t.Fatalf("disallowed fallback submitted: %+v %s", result, commands)
	}
	if _, err := os.Stat(os.Getenv("QUOTA_REQUEST")); !os.IsNotExist(err) {
		t.Fatal("helper could suspend source for a disallowed provider")
	}
}

func TestQuotaFallbackInheritedPipeIsBounded(t *testing.T) {
	adapter, request, log := quotaAdapter(t, "sleep 2 & printf '{}'", true)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	result := adapter.Wake(ctx, request)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("helper descendant stalled wake for %s", elapsed)
	}
	commands, _ := os.ReadFile(log)
	if result.Outcome == Delivered || strings.Contains(string(commands), "send-keys") {
		t.Fatalf("timed out helper submitted: %+v %s", result, commands)
	}
}
