package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// quotaFallbackRequest deliberately excludes event text, prompts and credentials.
// The host helper owns local process quiescence, provider health and sticky state.
type quotaFallbackRequest struct {
	Kind         string `json:"kind"`
	SessionRef   string `json:"session_ref"`
	TmuxTarget   string `json:"tmux_target"`
	PaneID       string `json:"pane_id"`
	GroupID      string `json:"group_id"`
	QuotaBlocked bool   `json:"quota_blocked"`
}

type quotaFallbackTarget struct {
	Kind       string `json:"kind"`
	SessionRef string `json:"session_ref"`
	TmuxTarget string `json:"tmux_target"`
}

var exactFallbackTarget = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*:[0-9]+\.[0-9]+$`)

func (a ExecAdapter) quotaFallback(ctx context.Context, req WakeRequest, paneID string, before []byte) (*WakeRequest, error) {
	blocked := paneQuotaBlocked(before)
	if !slices.Contains(a.Config.AllowedKinds, "codex") {
		if blocked {
			return nil, errors.New("fallback provider is not allowed")
		}
		return nil, nil
	}
	// A stale quota message must never authorize takeover during active work.
	if blocked {
		if paneActive(before, a.Config.ActiveMarkers) || waitDuration(ctx, a.Config.IdleFor) != nil {
			return nil, errors.New("source is active")
		}
		after, err := a.capture(ctx, paneID)
		if err != nil || paneHash(before) != paneHash(after) {
			return nil, errors.New("source is changing")
		}
	}
	payload, err := json.Marshal(quotaFallbackRequest{
		Kind: req.Kind, SessionRef: req.SessionRef, TmuxTarget: req.TmuxTarget,
		PaneID: paneID, GroupID: req.GroupID, QuotaBlocked: blocked,
	})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, a.Config.QuotaFallbackPath)
	// A helper descendant must not hold stdout open past cancellation or exit.
	cmd.WaitDelay = 250 * time.Millisecond
	cmd.Stdin = bytes.NewReader(payload)
	var output boundedQuotaOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return nil, errors.New("quota helper failed")
	}
	var target quotaFallbackTarget
	decoder := json.NewDecoder(bytes.NewReader(output.Bytes()))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&target) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid quota helper response")
	}
	if target == (quotaFallbackTarget{}) {
		if blocked {
			return nil, errors.New("provider unavailable")
		}
		return nil, nil
	}
	if target.Kind != "codex" || !ValidSessionRef(target.SessionRef) || !ValidTmuxTarget(target.TmuxTarget) || !exactFallbackTarget.MatchString(target.TmuxTarget) {
		return nil, errors.New("invalid fallback target")
	}
	binding := a.bind(ctx, target.TmuxTarget)
	if binding.pane == "" || binding.pane == paneID {
		return nil, errors.New("fallback pane unavailable or unchanged")
	}
	routed := req
	routed.Kind, routed.SessionRef, routed.TmuxTarget = target.Kind, target.SessionRef, target.TmuxTarget
	routed.bound, routed.tmux = true, binding
	return &routed, nil
}

type boundedQuotaOutput struct{ bytes.Buffer }

func (b *boundedQuotaOutput) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 16<<10 {
		return 0, errors.New("quota helper output exceeds limit")
	}
	return b.Buffer.Write(p)
}

// Only recent rendered provider UI counts. Old transcript messages must not
// trigger a switch after the provider is healthy again.
func paneQuotaBlocked(p []byte) bool {
	lines := strings.Split(strings.TrimRight(strings.ToLower(string(p)), "\n"), "\n")
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	for _, line := range lines {
		// Rendered warning/assistant prefixes may precede the footer, but input,
		// quotes, titles and shell/code output must not authorize takeover.
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "⚠⏺⎿• "))
		for _, marker := range []string{
			"usage limit reached", "you've hit your usage limit",
			"you have hit your usage limit", "you have reached your usage limit",
			"you've hit your 5-hour limit", "you've hit your weekly limit",
			"you have reached your chatgpt usage limit",
		} {
			if strings.HasPrefix(line, marker) {
				return true
			}
		}
	}
	return false
}
