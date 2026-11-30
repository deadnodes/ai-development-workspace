package supervisor

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

type ExecAdapter struct{ Config Config }

var (
	tmuxPaneID    = regexp.MustCompile(`^%[0-9]+$`)
	tmuxSessionID = regexp.MustCompile(`^\$[0-9]+$`)
)

func (a ExecAdapter) bind(ctx context.Context, target string) tmuxBinding {
	if !ValidTmuxTarget(target) {
		return tmuxBinding{}
	}
	ctx, cancel := context.WithTimeout(ctx, a.Config.WakeFor)
	defer cancel()
	name, _, _ := strings.Cut(target, ":")
	output, err := a.output(ctx, a.configPath(a.Config.TmuxPath, "tmux"), "display", "-p", "-t", target, "#{pane_id} #{session_id} #{session_name}")
	fields := strings.Fields(string(output))
	if err != nil || len(fields) != 3 || !tmuxPaneID.MatchString(fields[0]) || !tmuxSessionID.MatchString(fields[1]) || fields[2] != name {
		return tmuxBinding{}
	}
	return tmuxBinding{pane: fields[0], session: fields[1]}
}

func (a ExecAdapter) Wake(ctx context.Context, req WakeRequest) WakeResult {
	wakeCtx, cancelWake := context.WithTimeout(ctx, a.Config.WakeFor)
	defer cancelWake()
	if req.TmuxTarget != "" && !ValidTmuxTarget(req.TmuxTarget) {
		return WakeResult{Outcome: Unsupported, Detail: "invalid tmux target"}
	}
	if !req.bound {
		req.tmux = a.bind(wakeCtx, req.TmuxTarget)
	}
	if req.tmux.pane != "" {
		return a.wakeTmux(wakeCtx, req, req.tmux.pane)
	}
	if req.IdleCheck {
		return WakeResult{Outcome: Unsupported, Detail: "idle check requires an available tmux pane"}
	}
	if !a.headlessAllowed(req.Kind) {
		return WakeResult{Outcome: Unsupported, Detail: "headless fallback disabled"}
	}
	if !ValidSessionRef(req.SessionRef) {
		return WakeResult{Outcome: Unsupported, Detail: "invalid or missing session_ref"}
	}
	path, args := "", []string{}
	switch req.Kind {
	case "codex":
		path = a.configPath(a.Config.CodexPath, "codex")
		args = []string{"exec", "resume", req.SessionRef, req.Message}
	case "claude_code":
		path = a.configPath(a.Config.ClaudePath, "claude")
		args = []string{"-p", "--resume", req.SessionRef, req.Message}
	default:
		return WakeResult{Outcome: Unsupported, Detail: "no headless adapter for harness kind"}
	}
	if live, err := a.sessionLive(wakeCtx, req.SessionRef); err != nil {
		return WakeResult{Outcome: Failed, Detail: "process check failed"}
	} else if live {
		return WakeResult{Outcome: Failed, Detail: "busy"}
	}
	cmdCtx, cancel := context.WithTimeout(wakeCtx, a.Config.WakeFor)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, path, args...)
	if err := cmd.Run(); err != nil {
		if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
			return WakeResult{Outcome: Failed, Detail: "wake timed out"}
		}
		return WakeResult{Outcome: Failed, Detail: "headless wake failed"}
	}
	return WakeResult{Outcome: Delivered, Detail: "headless wake accepted"}
}

func (a ExecAdapter) wakeTmux(ctx context.Context, req WakeRequest, paneID string) WakeResult {
	if a.Config.QuotaFallbackPath == "" || (req.Kind != "claude_code" && req.Kind != "codex") {
		return a.wakeTmuxSelected(ctx, req, paneID)
	}
	before, err := a.capture(ctx, paneID)
	if err != nil {
		return WakeResult{Outcome: Failed, Detail: "tmux pane unavailable"}
	}
	// The helper resolves a complete route once. Do not recursively invoke it
	// after switching: that would permit an unbounded Claude/Codex chain.
	if (req.Kind == "claude_code" || req.Kind == "codex") && a.Config.QuotaFallbackPath != "" {
		routed, routeErr := a.quotaFallback(ctx, req, paneID, before)
		if routeErr != nil {
			return WakeResult{Outcome: Failed, Detail: "quota fallback unavailable"}
		}
		if routed != nil {
			return a.wakeTmuxSelected(ctx, *routed, routed.tmux.pane)
		}
	}
	return a.wakeTmuxSelected(ctx, req, paneID)
}

func (a ExecAdapter) wakeTmuxSelected(ctx context.Context, req WakeRequest, paneID string) WakeResult {
	before, err := a.capture(ctx, paneID)
	if err != nil {
		return WakeResult{Outcome: Failed, Detail: "tmux pane unavailable"}
	}
	if req.Confirmation != "" && req.Kind != "claude_code" {
		return WakeResult{Outcome: Unsupported, Detail: "MCP reconnect requires Claude Code"}
	}
	if panePermissionBlocked(before) {
		return WakeResult{Outcome: Failed, Detail: "permission prompt"}
	}
	if paneQuotaBlocked(before) {
		return WakeResult{Outcome: Failed, Detail: "provider usage limit reached"}
	}
	if paneActive(before, a.Config.ActiveMarkers) && (req.IdleCheck || !paneBusy(before)) {
		return WakeResult{Outcome: SkippedActive, Detail: "active pane"}
	}
	if paneBusy(before) {
		return WakeResult{Outcome: Failed, Detail: "busy"}
	}
	confirmationCount := 0
	if req.Confirmation != "" {
		confirmation := strings.ToLower(req.Confirmation)
		confirmationCount = strings.Count(strings.ToLower(string(before)), confirmation)
	}
	if err = waitDuration(ctx, a.Config.IdleFor); err != nil {
		return WakeResult{Outcome: Failed, Detail: "idle check interrupted"}
	}
	after, err := a.capture(ctx, paneID)
	if err != nil {
		return WakeResult{Outcome: Failed, Detail: "tmux pane unavailable"}
	}
	if panePermissionBlocked(after) {
		return WakeResult{Outcome: Failed, Detail: "permission prompt"}
	}
	if paneQuotaBlocked(after) {
		return WakeResult{Outcome: Failed, Detail: "provider usage limit reached"}
	}
	if (req.IdleCheck && paneHash(before) != paneHash(after)) || paneActive(after, a.Config.ActiveMarkers) && (req.IdleCheck || !paneBusy(after)) {
		return WakeResult{Outcome: SkippedActive, Detail: "active or changing pane"}
	}
	if paneBusy(after) || paneHash(before) != paneHash(after) {
		return WakeResult{Outcome: Failed, Detail: "busy"}
	}
	protectedPaste := req.IdleCheck || len(req.Events) > 0
	if protectedPaste {
		pasteMode, modeErr := a.output(ctx, a.configPath(a.Config.TmuxPath, "tmux"), "display-message", "-p", "-t", paneID, "#{bracket_paste_flag}")
		if modeErr != nil || strings.TrimSpace(string(pasteMode)) != "1" {
			return WakeResult{Outcome: Unsupported, Detail: "event wake requires bracketed paste mode"}
		}
		buffer := "rcp-idle-" + rand.Text()
		if err = a.run(ctx, a.configPath(a.Config.TmuxPath, "tmux"), "set-buffer", "-b", buffer, req.Message, ";", "paste-buffer", "-dpr", "-b", buffer, "-t", paneID); err != nil {
			return WakeResult{Outcome: Failed, Detail: "tmux paste failed"}
		}
	} else if !containsLastLines(after, "[RCP supervisor]", 8) {
		if err = a.run(ctx, a.configPath(a.Config.TmuxPath, "tmux"), "send-keys", "-t", paneID, "-l", req.Message); err != nil {
			return WakeResult{Outcome: Failed, Detail: "tmux send failed"}
		}
		if err = waitDuration(ctx, a.Config.SubmitFor); err != nil {
			return WakeResult{Outcome: Failed, Detail: "tmux submit interrupted"}
		}
	}
	if protectedPaste && waitDuration(ctx, a.Config.SubmitFor) != nil {
		return WakeResult{Outcome: Failed, Detail: "tmux submit interrupted"}
	}
	if err = a.run(ctx, a.configPath(a.Config.TmuxPath, "tmux"), "send-keys", "-t", paneID, "Enter"); err != nil {
		return WakeResult{Outcome: Failed, Detail: "tmux enter failed"}
	}
	verifyFor := a.Config.VerifyFor
	if req.VerifyTimeout > 0 {
		verifyFor = req.VerifyTimeout
	}
	if verifyFor <= 0 {
		verifyFor = a.Config.WakeFor
	}
	verifyCtx, cancelVerify := context.WithTimeout(ctx, verifyFor)
	defer cancelVerify()
	retryAt := time.Now().Add(3 * time.Second)
	retried := false
	for {
		pane, e := a.capture(verifyCtx, paneID)
		if e == nil && paneQuotaBlocked(pane) {
			return WakeResult{Outcome: Failed, Detail: "delivery uncertain: provider usage limit reached"}
		}
		if e == nil && req.Confirmation != "" && strings.Count(strings.ToLower(string(pane)), strings.ToLower(req.Confirmation)) > confirmationCount {
			return WakeResult{Outcome: Delivered, Detail: "confirmation observed"}
		}
		if e == nil && req.Confirmation == "" && paneBusy(pane) {
			return WakeResult{Outcome: Delivered, Detail: "tmux wake observed"}
		}
		if !req.IdleCheck && len(req.Events) == 0 && !retried && !time.Now().Before(retryAt) {
			if err = a.run(verifyCtx, a.configPath(a.Config.TmuxPath, "tmux"), "send-keys", "-t", paneID, "Enter"); err != nil {
				return WakeResult{Outcome: Failed, Detail: "tmux retry enter failed"}
			}
			retried = true
		}
		select {
		case <-verifyCtx.Done():
			return WakeResult{Outcome: Failed, Detail: "wake not observed"}
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (a ExecAdapter) headlessAllowed(kind string) bool {
	for _, k := range a.Config.HeadlessKinds {
		if k == kind {
			return true
		}
	}
	return false
}

func containsLastLines(p []byte, message string, count int) bool {
	lines := strings.Split(strings.TrimRight(string(p), "\n"), "\n")
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	for _, line := range lines {
		if strings.Contains(line, message) {
			return true
		}
	}
	return false
}

func (a ExecAdapter) capture(ctx context.Context, target string) ([]byte, error) {
	return a.output(ctx, a.configPath(a.Config.TmuxPath, "tmux"), "capture-pane", "-p", "-t", target)
}
func (a ExecAdapter) sessionLive(ctx context.Context, ref string) (bool, error) {
	cmd := exec.CommandContext(ctx, a.configPath(a.Config.PgrepPath, "pgrep"), "-f", ref)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}
func (a ExecAdapter) output(ctx context.Context, path string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &bytes.Buffer{}
	err := cmd.Run()
	if err != nil {
		return nil, err
	}
	if out.Len() > 1<<20 {
		return nil, errors.New("command output too large")
	}
	return out.Bytes(), nil
}
func (a ExecAdapter) run(ctx context.Context, path string, args ...string) error {
	return exec.CommandContext(ctx, path, args...).Run()
}
func (a ExecAdapter) configPath(configured, fallback string) string {
	if configured != "" {
		return configured
	}
	return fallback
}
func paneBusy(p []byte) bool {
	return paneActive(p, nil)
}

func paneActive(p []byte, markers []string) bool {
	lower := []byte(strings.ToLower(string(p)))
	if containsLastLines(lower, "esc to interrupt", 15) {
		return true
	}
	for _, marker := range markers {
		if containsLastLines(lower, strings.ToLower(marker), 15) {
			return true
		}
	}
	return false
}
func waitDuration(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func panePermissionBlocked(p []byte) bool {
	lower := []byte(strings.ToLower(string(p)))
	for _, marker := range []string{"do you want to allow", "would you like to run", "requires approval", "allow once", "allow for this session", "always allow", "mcp server to run tool", "do you want to proceed?", "yes, and don't ask again"} {
		if containsLastLines(lower, marker, 15) {
			return true
		}
	}
	return false
}
