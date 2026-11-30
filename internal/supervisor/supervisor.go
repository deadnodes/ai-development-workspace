package supervisor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"releasecontrol/internal/agentconnect"
	"releasecontrol/internal/domain"
)

type Outcome string

const (
	Delivered     Outcome = "delivered"
	Failed        Outcome = "failed"
	Unsupported   Outcome = "unsupported"
	SkippedActive Outcome = "skipped_active"
)

type WakeResult struct {
	Outcome Outcome
	Detail  string
}
type WakeRequest struct {
	Kind, SessionRef, TmuxTarget, GroupID, Message string
	Confirmation                                   string
	VerifyTimeout                                  time.Duration
	Events                                         []domain.ExecutionEvent
	IdleCheck                                      bool
	bound                                          bool
	tmux                                           tmuxBinding
}
type Adapter interface {
	Wake(context.Context, WakeRequest) WakeResult
}
type tmuxBinding struct{ pane, session string }

type sessionBatch struct {
	key     string
	request WakeRequest
	events  []domain.ExecutionEvent
}

type Supervisor struct {
	Config                Config
	Client                *http.Client
	Adapter               Adapter
	Now                   func() time.Time
	mu                    sync.Mutex
	wakes                 map[string]time.Time
	mcpToolsFingerprint   string
	mcpReconnectPending   map[string]domain.ExecutionHarness
	observations          map[string]deltaObservation
	providerMaintenanceAt time.Time
}

func New(c Config, adapter Adapter) (*Supervisor, error) {
	if err := c.Normalize(); err != nil {
		return nil, err
	}
	if c.StateFile == "" {
		return nil, errors.New("state_file is required")
	}
	if adapter == nil {
		adapter = ExecAdapter{Config: c}
	}
	return &Supervisor{Config: c, Client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirects forbidden") }}, Adapter: adapter, Now: time.Now, wakes: map[string]time.Time{}, mcpReconnectPending: map[string]domain.ExecutionHarness{}}, nil
}

func credential(c Config) (string, error) {
	return agentconnect.ResolveCredential(c.RCPURL, c.Profile, c.TokenEnv)
}

func (s *Supervisor) Run(ctx context.Context) error {
	token, err := credential(s.Config)
	if err != nil {
		return err
	}
	if err = s.loadState(); err != nil {
		return err
	}
	for _, product := range s.Config.ProductIDs {
		if err := s.request(ctx, http.MethodPost, "/api/commands", token, command("raise_unstaffed_feature_events", product, s.Config.SupervisorID, map[string]any{}), nil); err != nil {
			slog.Error("supervisor feature backfill failed", "product_id", product, "error", err)
		}
	}
	ticker := time.NewTicker(s.Config.PollEvery)
	defer ticker.Stop()
	for {
		if err := s.maintainProviders(ctx); err != nil {
			slog.Error("supervisor provider maintenance deferred", "error", err)
		}
		for _, product := range s.Config.ProductIDs {
			if err := s.Cycle(ctx, product, token); err != nil {
				slog.Error("supervisor poll failed", "product_id", product, "error", err)
			}
		}
		if err := s.reconnectMCPTools(ctx, token); err != nil {
			slog.Error("supervisor MCP reconnect poll failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (s *Supervisor) maintainProviders(ctx context.Context) error {
	if s.Config.QuotaFallbackPath == "" || !s.allowed("claude_code") {
		return nil
	}
	maintainer, ok := s.Adapter.(interface {
		MaintainProviders(context.Context) error
	})
	if !ok {
		return nil
	}
	now := s.Now()
	s.mu.Lock()
	if !s.providerMaintenanceAt.IsZero() && now.Sub(s.providerMaintenanceAt) < time.Minute {
		s.mu.Unlock()
		return nil
	}
	// Throttle attempts as well as successes; the helper persists its own route
	// cooldown and crash recovery, without changing execution-event evidence.
	s.providerMaintenanceAt = now
	s.mu.Unlock()
	return maintainer.MaintainProviders(ctx)
}

func (s *Supervisor) Cycle(ctx context.Context, productID, token string) error {
	cursor := ""
	var collected []domain.ExecutionEvent
	limit := 100
	seenCursors := map[string]bool{}
	activePanes := map[string]bool{}
	for {
		var result struct {
			Items      []domain.ExecutionEvent `json:"items"`
			NextCursor string                  `json:"next_cursor"`
		}
		query := fmt.Sprintf("?due_only=true&unresolved_only=true&limit=%d", limit)
		if cursor != "" {
			query += "&cursor=" + url.QueryEscape(cursor)
		}
		path := "/api/products/" + url.PathEscape(productID) + "/execution-events" + query
		if err := s.request(ctx, http.MethodGet, path, token, nil, &result); err != nil {
			if errors.Is(err, errResponseTooLarge) && limit > 1 {
				limit = max(1, limit/2)
				continue
			}
			return err
		}
		if result.NextCursor != "" && seenCursors[result.NextCursor] {
			return errors.New("RCP cursor did not advance")
		}
		collected = append(collected, result.Items...)
		if result.NextCursor == "" {
			eligible, err := s.observeDeltas(productID, collected)
			if err != nil {
				return err
			}
			return s.dispatchPage(ctx, productID, token, eligible, activePanes)
		}
		cursor = result.NextCursor
		seenCursors[cursor] = true
	}
}

func (s *Supervisor) dispatchPage(ctx context.Context, productID, token string, events []domain.ExecutionEvent, activePanes map[string]bool) error {
	batches := map[string]*sessionBatch{}
	bindings := map[string]tmuxBinding{}
	resolver, hasResolver := s.Adapter.(interface {
		bind(context.Context, string) tmuxBinding
	})
	for _, ev := range events {
		wake := ev.WakeTarget
		request := WakeRequest{Kind: wake.Kind, SessionRef: wake.SessionRef, TmuxTarget: wake.TmuxTarget, IdleCheck: domain.IsGuardedExecutionWake(ev.Type)}
		sessionKey, paneKey := wake.Kind+"|"+wake.SessionRef, wake.TmuxTarget
		if hasResolver && wake.TmuxTarget != "" && s.allowed(wake.Kind) && validOrchestratorWake(ev) {
			binding, resolved := bindings[wake.TmuxTarget]
			if !resolved {
				binding = resolver.bind(ctx, wake.TmuxTarget)
				bindings[wake.TmuxTarget] = binding
			}
			request.bound, request.tmux = true, binding
			if binding.pane != "" {
				sessionKey, paneKey = "tmux:"+binding.session, binding.pane
			}
		}
		category := "0|"
		if ev.Type == domain.EventGroupOwnerBlocked {
			category = "2|owner-blocked|"
		}
		key := productID + "|" + ev.Owner + "|" + category + sessionKey
		batchKey := key + "|" + paneKey
		if !validOrchestratorWake(ev) {
			batchKey += "|unsupported"
		}
		b := batches[batchKey]
		if b == nil {
			b = &sessionBatch{key: key, request: request}
			batches[batchKey] = b
		}
		b.request.IdleCheck = b.request.IdleCheck || request.IdleCheck
		b.events = append(b.events, ev)
	}
	keys := make([]string, 0, len(batches))
	for k := range batches {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		b := batches[key]
		if err := s.deliverBatch(ctx, productID, token, b, activePanes); err != nil {
			return err
		}
	}
	return nil
}

// deliverBatch claims every event before waking once, then records the same durable outcome for each claim.
func (s *Supervisor) deliverBatch(ctx context.Context, productID, token string, batch *sessionBatch, activePanes map[string]bool) error {
	request, key, events := batch.request, batch.key, batch.events
	events = boundedDeltaEvents(events)
	if len(events) == 0 {
		return nil
	}
	if request.IdleCheck {
		limit := s.Config.IdleRateFor
		for _, event := range events {
			if !domain.IsGroupIdleEvent(event.Type) {
				limit = s.Config.RateFor
				break
			}
		}
		if events[0].Type == domain.EventGroupOwnerBlocked {
			limit = s.Config.OwnerRateFor
		}
		s.mu.Lock()
		last := s.wakes[key]
		s.mu.Unlock()
		if !last.IsZero() && s.Now().Sub(last) < limit {
			return nil
		}
	}
	claimed := make([]struct {
		ev domain.ExecutionEvent
		id string
	}, 0, len(events))
	for _, ev := range events {
		var out string
		cmd := command("claim_execution_event_delivery", productID, s.Config.SupervisorID, map[string]any{"event_id": ev.ID, "supervisor_id": s.Config.SupervisorID})
		if err := s.request(ctx, http.MethodPost, "/api/commands", token, cmd, &out); err != nil {
			continue
		}
		if out != "" {
			if !validOrchestratorWake(ev) {
				data := map[string]any{"event_id": ev.ID, "delivery_id": out, "supervisor_id": s.Config.SupervisorID, "outcome": string(Unsupported), "detail": "missing valid orchestrator target"}
				if err := s.request(ctx, http.MethodPost, "/api/commands", token, command("ack_execution_event", productID, s.Config.SupervisorID, data), nil); err != nil {
					return err
				}
				continue
			}
			claimed = append(claimed, struct {
				ev domain.ExecutionEvent
				id string
			}{ev, out})
		}
	}
	if len(claimed) == 0 {
		return nil
	}
	result := WakeResult{Outcome: Unsupported, Detail: "unsupported"}
	var stateErr error
	if !s.allowed(request.Kind) {
		result = WakeResult{Outcome: Unsupported, Detail: "harness kind not allowed"}
	} else if request.TmuxTarget == "" && request.SessionRef == "" {
		result = WakeResult{Outcome: Unsupported, Detail: "missing session_ref and tmux_target"}
	} else if request.IdleCheck {
		now := s.Now()
		var affected []domain.ExecutionEvent
		for _, delivery := range claimed {
			affected = append(affected, delivery.ev)
		}
		request.GroupID = wakeGroup(affected[0])
		if affected[0].Type == domain.EventGroupOwnerBlocked {
			request.Message = groupIdlePrompt(affected[0], now)
		} else {
			request.Message = targetedDeltaPrompt(affected)
			var answered []string
			for _, event := range affected {
				if workAvailabilityWake(event) {
					request.Message += " Call next_work and list_questions as your current principal for the triggering work-availability change."
				}
				for _, questionID := range event.QuestionIDs {
					if idPattern.MatchString(questionID) && !slices.Contains(answered, questionID) && len(answered) < 10 {
						answered = append(answered, questionID)
					}
				}
			}
			if len(answered) > 0 {
				request.Message += " Owner answered questions: " + strings.Join(answered, ", ") + ". Call get_question for each, then reconcile only affected work."
			}
			if reminder := orchestratorSkillReminder(affected[0]); reminder != "" {
				request.Message += " " + reminder
			}
		}

		if request.Message != "" && ValidTmuxTarget(request.TmuxTarget) {
			for _, delivery := range claimed {
				request.Events = append(request.Events, delivery.ev)
			}
			paneKey := request.tmux.pane
			if paneKey == "" {
				paneKey = request.TmuxTarget
			}
			if activePanes[paneKey] {
				result = WakeResult{Outcome: SkippedActive, Detail: "active pane"}
			} else {
				result = s.wakeDelta(ctx, request)
				if result.Outcome == SkippedActive {
					activePanes[paneKey] = true
				}
			}
			if result.Outcome == Delivered || result.Outcome == Failed {
				s.mu.Lock()
				s.wakes[key] = now
				s.mu.Unlock()
				stateErr = s.saveState()
			}
		} else {
			result.Detail = "idle wake requires valid group payload and tmux target"
		}
	} else {
		groupID := ""
		workAvailable, resolvedBlocker := false, false
		for _, delivery := range claimed {
			workAvailable = workAvailable || workAvailabilityWake(delivery.ev)
			resolvedBlocker = resolvedBlocker || blockerResolutionWake(delivery.ev)
			if groupID == "" {
				groupID = wakeGroup(delivery.ev)
			}
		}
		if !ValidSessionRef(request.SessionRef) && request.TmuxTarget == "" {
			result = WakeResult{Outcome: Unsupported, Detail: "invalid session_ref"}
		} else {
			var affected []domain.ExecutionEvent
			for _, delivery := range claimed {
				affected = append(affected, delivery.ev)
			}
			message := targetedDeltaPrompt(affected)

			if resolvedBlocker && groupID == "" {
				for _, delivery := range claimed {
					if blockerResolutionWake(delivery.ev) {
						message += " A blocker was resolved. Call next_work as the current assignee and follow the fenced resume item for integration_id=" + delivery.ev.IntegrationID + "."
					}
				}
			}
			if workAvailable {
				message += " Call next_work and list_questions as your current principal. Follow the fenced next action on resume items, claim eligible unstarted integrations, and plan ready features with no integrations."
			}
			var answered []string
			for _, delivery := range claimed {
				for _, questionID := range delivery.ev.QuestionIDs {
					if idPattern.MatchString(questionID) && !slices.Contains(answered, questionID) && len(answered) < 10 {
						answered = append(answered, questionID)
					}
				}
			}
			if len(answered) > 0 {
				message += " Owner answered questions: " + strings.Join(answered, ", ") + ". Call get_question for each to read the answer, then continue the affected work."
			} else {
				for _, delivery := range claimed {
					if delivery.ev.Cause == domain.ExecutionCauseQuestionContinuation && idPattern.MatchString(delivery.ev.ID) {
						message += " Read question_ids on event " + delivery.ev.ID + " via list_execution_events in this product. Call get_question for each ID to read the triggering answer or withdrawal."
						break
					}
				}
			}
			if reminder := orchestratorSkillReminder(claimed[0].ev); reminder != "" {
				message += " " + reminder
			}
			featuresOnly := true
			for _, delivery := range claimed {
				featuresOnly = featuresOnly && delivery.ev.Type == domain.EventFeatureUnstaffed
			}
			if featuresOnly {
				message = featureUnstaffedPrompt(claimed)
			}
			s.mu.Lock()
			last := s.wakes[key]
			now := s.Now()
			limited := !last.IsZero() && now.Sub(last) < s.Config.RateFor
			s.mu.Unlock()
			if limited {
				result = WakeResult{Outcome: Failed, Detail: "rate limited"}
			} else {
				for _, c := range claimed {
					request.Events = append(request.Events, c.ev)
				}
				request.GroupID, request.Message = groupID, message
				result = s.wakeDelta(ctx, request)
				if result.Detail != "busy" {
					s.mu.Lock()
					s.wakes[key] = now
					s.mu.Unlock()
					if err := s.saveState(); err != nil {
						return err
					}
				}
			}
		}
	}
	for _, c := range claimed {
		// Active-pane is a shared delivery observation; only guarded event types
		// support skipped_active ACKs. Other tasks retain ordinary retry/backoff.
		outcome := result.Outcome
		if outcome == SkippedActive && !domain.IsGuardedExecutionWake(c.ev.Type) {
			outcome = Failed
		}
		data := map[string]any{"event_id": c.ev.ID, "delivery_id": c.id, "supervisor_id": s.Config.SupervisorID, "outcome": string(outcome), "detail": result.Detail}
		if err := s.request(ctx, http.MethodPost, "/api/commands", token, command("ack_execution_event", productID, s.Config.SupervisorID, data), nil); err != nil {
			return err
		}
	}
	return stateErr
}

var idleIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func groupIdlePrompt(event domain.ExecutionEvent, now time.Time) string {
	payload := event.GroupIdle
	if payload == nil || event.WakeTarget.Source != "group_orchestrator" || payload.GroupID != event.WakeTarget.GroupID || !idleIDPattern.MatchString(payload.GroupID) || len(payload.Members) == 0 {
		return ""
	}
	minutes := max(0, now.Sub(payload.GroupActivityAt)/time.Minute)
	instruction := "Reconcile the listed members against current state/fence; check stopped results and record outcome/status/report. Continue only actionable listed work. Stop is not completion."
	if event.Type == domain.EventGroupOwnerBlocked {
		instruction = "Remind the owner about the outstanding questions or blockers. Do not resume work."
	}
	var prompt strings.Builder
	if event.Type == domain.EventGroupMemberStale {
		fmt.Fprintf(&prompt, "[RCP supervisor] Group %s: %d unfinished members without recent recorded progress. Call get_execution_group with group_id=%s. %s", payload.GroupID, payload.MemberTotal, payload.GroupID, instruction)
	} else {
		fmt.Fprintf(&prompt, "[RCP supervisor] Group %s: %d unfinished members, no recorded activity for %d min. Call get_execution_group with group_id=%s. %s", payload.GroupID, payload.MemberTotal, minutes, payload.GroupID, instruction)
	}
	reminder := orchestratorSkillReminder(event)
	for _, member := range payload.Members[:min(len(payload.Members), domain.MaxExecutionIdlePreview)] {
		if !idleIDPattern.MatchString(member.IntegrationID) {
			continue
		}
		state, action := member.State, member.NextAction
		switch state {
		case "unassigned", "claimed", "running", "waiting_external", "blocked", "stalled", "lost", "exited_incomplete", "paused":
		default:
			state = "unknown"
		}
		switch action {
		case "none", "claim", "wait", "resume", "takeover", "advance", "continue":
		default:
			action = "unknown"
		}
		age := "unknown"
		if member.SecondsSinceLastProgress != nil && *member.SecondsSinceLastProgress >= 0 {
			age = fmt.Sprintf("%ds", *member.SecondsSinceLastProgress)
		}
		fmt.Fprintf(&prompt, "\n%s %s progress %s next %s", member.IntegrationID, state, age, action)
	}
	if reminder != "" {
		prompt.WriteByte('\n')
		prompt.WriteString(reminder)
	}
	return prompt.String()
}

func orchestratorSkillReminder(event domain.ExecutionEvent) string {
	if !domain.ValidAgentSkillName(event.OrchestratorSkill) || !domain.ValidAgentRoleProductID(event.ProductID) {
		return ""
	}
	reminder := fmt.Sprintf("Load get_agent_skill(name=%q, product_id=%q) if not loaded, check your executors and wake stuck ones.", event.OrchestratorSkill, event.ProductID)
	if event.Type == domain.EventGroupOwnerBlocked {
		reminder += " Do not wake owner-blocked work."
	}
	return reminder
}

func featureUnstaffedPrompt(claimed []struct {
	ev domain.ExecutionEvent
	id string
}) string {
	shown := min(10, len(claimed))
	message := fmt.Sprintf("[RCP supervisor] Фичи без исполнителя (%d). Для каждой: resume(feature_id), вникни в контекст, оцени что осталось и что устарело, спланируй интеграции, поставь в свою execution group и раздай исполнителям; устаревшее закрой с причиной.", len(claimed))
	for _, delivery := range claimed[:shown] {
		event, payload := delivery.ev, delivery.ev.FeatureUnstaffed
		if !idleIDPattern.MatchString(event.FeatureID) {
			continue
		}
		featureTitle := ""
		var integrations []string
		if payload != nil {
			featureTitle = cleanEventTitle(payload.FeatureTitle)
			for _, in := range payload.Integrations {
				if !idleIDPattern.MatchString(in.ID) {
					continue
				}
				integrations = append(integrations, fmt.Sprintf("%s %s «%s»", in.ID, cleanEventTitle(in.Status), cleanEventTitle(in.Title)))
			}
		}
		message += fmt.Sprintf("\nфича %s «%s»: нет исполнителя, осталось: %s", event.FeatureID, featureTitle, strings.Join(integrations, "; "))
		if payload != nil && payload.IntegrationTotal > len(payload.Integrations) {
			message += fmt.Sprintf("; и ещё %d", payload.IntegrationTotal-len(payload.Integrations))
		}
	}
	if len(claimed) > shown {
		message += fmt.Sprintf("\nи ещё %d — list_execution_events type=feature_unstaffed", len(claimed)-shown)
	}
	if reminder := orchestratorSkillReminder(claimed[0].ev); reminder != "" {
		message += " " + reminder
	}
	return message
}

func cleanEventTitle(value string) string {
	var b strings.Builder
	for _, r := range value {
		if unicode.IsControl(r) {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	return truncateRunes(strings.Join(strings.Fields(b.String()), " "), 80)
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func (s *Supervisor) allowed(k string) bool {
	for _, v := range s.Config.AllowedKinds {
		if v == k {
			return true
		}
	}
	return false
}
func blockerResolutionWake(event domain.ExecutionEvent) bool {
	return event.Type == "execution_continuation_required" && event.Cause == domain.ExecutionCauseBlockerResolved && idPattern.MatchString(event.IntegrationID)
}

func workAvailabilityWake(event domain.ExecutionEvent) bool {
	return event.Type == "work_available" && (event.Cause == domain.ExecutionCauseQueueAvailable || event.Cause == domain.ExecutionCauseQuestionContinuation)
}

func wakeGroup(event domain.ExecutionEvent) string {
	if event.WakeTarget.Source == "group_orchestrator" && idleIDPattern.MatchString(event.WakeTarget.GroupID) {
		return event.WakeTarget.GroupID
	}
	return ""
}

func validOrchestratorWake(event domain.ExecutionEvent) bool {
	return wakeGroup(event) != "" || event.WakeTarget.Source == "user_orchestrator" && !domain.IsGroupIdleEvent(event.Type)
}

func safeEventType(t string) string {
	switch t {
	case "execution_lost", "execution_stalled", "execution_unassigned", "execution_continuation_required", "work_available", domain.EventFeatureUnstaffed:
		return t
	}
	return "unknown"
}

func command(action, product, supervisor string, data map[string]any) domain.Command {
	return domain.Command{Action: action, Actor: "supervisor/" + supervisor, ProductID: product, Data: data}
}

var errResponseTooLarge = errors.New("RCP response exceeds byte limit")

func (s *Supervisor) request(ctx context.Context, method, path, token string, in, out any) error {
	u, err := url.Parse(s.Config.RCPURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()) != nil && net.ParseIP(u.Hostname()).IsLoopback()))) {
		return errors.New("invalid RCP URL")
	}
	var body io.Reader
	if in != nil {
		b, e := json.Marshal(in)
		if e != nil {
			return errors.New("cannot encode request")
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.Config.RCPURL, "/")+path, body)
	if err != nil {
		return errors.New("cannot create RCP request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := s.Client.Do(req)
	if err != nil {
		return errors.New("RCP request failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("RCP request rejected (%d)", res.StatusCode)
	}
	if out == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, domain.MaxExecutionEventPageBytes+1))
	if err != nil {
		return errors.New("invalid RCP response")
	}
	if len(raw) > domain.MaxExecutionEventPageBytes {
		return errResponseTooLarge
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if err = d.Decode(out); err != nil || d.Decode(new(any)) != io.EOF {
		return errors.New("invalid RCP response")
	}
	return nil
}

type persistedState struct {
	Wakes               map[string]time.Time               `json:"wakes"`
	Observations        map[string]deltaObservation        `json:"observations,omitempty"`
	MCPToolsFingerprint string                             `json:"mcp_tools_fingerprint,omitempty"`
	MCPReconnectPending map[string]domain.ExecutionHarness `json:"mcp_reconnect_pending,omitempty"`
}

const mcpReconnectVerifyTimeout = 10 * time.Second

func (s *Supervisor) currentMCPReconnectTargets(ctx context.Context, token string) (map[string]domain.ExecutionHarness, error) {
	targets := map[string]domain.ExecutionHarness{}
	for _, productID := range s.Config.ProductIDs {
		var result struct {
			Items []domain.ExecutionHarness `json:"items"`
		}
		path := "/api/products/" + url.PathEscape(productID) + "/supervisor-orchestrators"
		if err := s.request(ctx, http.MethodGet, path, token, nil, &result); err != nil {
			return nil, err
		}
		for _, h := range result.Items {
			if !s.allowed(h.Kind) || (h.Kind != "claude_code" && !(h.Kind == "codex" && s.Config.QuotaFallbackPath != "")) {
				slog.Info("skipping MCP reconnect for unsupported orchestrator", "kind", h.Kind)
				continue
			}
			if h.TmuxTarget == "" || !ValidTmuxTarget(h.TmuxTarget) {
				slog.Info("skipping MCP reconnect without valid tmux target", "kind", h.Kind)
				continue
			}
			targetKey := "target:" + h.TmuxTarget
			if _, exists := targets[targetKey]; !exists {
				targets[targetKey] = h
			}
		}
	}
	return targets, nil
}

func (s *Supervisor) reconnectMCPTools(ctx context.Context, token string) error {
	var health struct {
		Fingerprint string `json:"mcp_tools_fingerprint"`
	}
	if err := s.request(ctx, http.MethodGet, "/healthz", token, nil, &health); err != nil {
		return err
	}
	if len(health.Fingerprint) != 64 {
		return errors.New("invalid MCP tools fingerprint")
	}
	s.mu.Lock()
	previous := s.mcpToolsFingerprint
	hasPending := len(s.mcpReconnectPending) > 0
	s.mu.Unlock()
	if previous == "" {
		s.mu.Lock()
		s.mcpToolsFingerprint = health.Fingerprint
		s.mu.Unlock()
		return s.saveState()
	}
	var targets map[string]domain.ExecutionHarness
	if previous != health.Fingerprint || hasPending {
		var err error
		targets, err = s.currentMCPReconnectTargets(ctx, token)
		if err != nil {
			return err
		}
	}
	if previous != health.Fingerprint {
		s.mu.Lock()
		s.mcpToolsFingerprint = health.Fingerprint
		s.mcpReconnectPending = targets
		s.mu.Unlock()
		if err := s.saveState(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	pending := make(map[string]domain.ExecutionHarness, len(s.mcpReconnectPending))
	for key, value := range s.mcpReconnectPending {
		pending[key] = value
	}
	s.mu.Unlock()
	if len(pending) == 0 {
		return nil
	}
	for target := range pending {
		if _, current := targets[target]; !current {
			slog.Info("dropping stale MCP reconnect target", "target", target)
			s.mu.Lock()
			delete(s.mcpReconnectPending, target)
			s.mu.Unlock()
			delete(pending, target)
		}
	}
	if len(pending) == 0 {
		return s.saveState()
	}
	keys := make([]string, 0, len(pending))
	for key := range pending {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, target := range keys {
		h := targets[target]
		request := WakeRequest{Kind: h.Kind, SessionRef: h.SessionRef, TmuxTarget: h.TmuxTarget, Message: "/mcp reconnect " + s.Config.MCPServerName, Confirmation: "reconnected to " + strings.ToLower(s.Config.MCPServerName), VerifyTimeout: mcpReconnectVerifyTimeout, IdleCheck: true}
		result := s.wakeDelta(ctx, request)
		if result.Outcome == Delivered {
			s.mu.Lock()
			delete(s.mcpReconnectPending, target)
			s.mu.Unlock()
			if err := s.saveState(); err != nil {
				return err
			}
		} else {
			slog.Info("MCP reconnect remains pending", "kind", h.Kind, "outcome", result.Outcome, "detail", result.Detail)
		}
	}
	return nil
}

func (s *Supervisor) loadState() error {
	if s.Config.StateFile == "" {
		return errors.New("state_file required")
	}
	if err := os.MkdirAll(filepath.Dir(s.Config.StateFile), 0700); err != nil {
		return err
	}
	raw, err := os.ReadFile(s.Config.StateFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var state persistedState
	if err = json.Unmarshal(raw, &state); err != nil {
		return errors.New("invalid supervisor state file")
	}
	if state.Wakes == nil {
		state.Wakes = map[string]time.Time{}
	}
	if state.MCPReconnectPending == nil {
		state.MCPReconnectPending = map[string]domain.ExecutionHarness{}
	}
	s.mu.Lock()
	s.wakes = state.Wakes
	s.observations = state.Observations
	s.mcpToolsFingerprint = state.MCPToolsFingerprint
	s.mcpReconnectPending = state.MCPReconnectPending
	s.mu.Unlock()
	return nil
}
func (s *Supervisor) saveState() error {
	s.mu.Lock()
	state := persistedState{Observations: map[string]deltaObservation{}, Wakes: map[string]time.Time{}, MCPToolsFingerprint: s.mcpToolsFingerprint, MCPReconnectPending: map[string]domain.ExecutionHarness{}}
	for k, v := range s.observations {
		state.Observations[k] = v
	}
	for k, v := range s.wakes {
		state.Wakes[k] = v
	}
	for k, v := range s.mcpReconnectPending {
		state.MCPReconnectPending[k] = v
	}
	s.mu.Unlock()
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(s.Config.StateFile), 0700); err != nil {
		return err
	}
	tmp := s.Config.StateFile + ".tmp"
	if err = os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	if err = os.Chmod(tmp, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.Config.StateFile)
}

var tmuxTargetPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func ValidTmuxTarget(v string) bool { return tmuxTargetPattern.MatchString(v) }
func paneHash(b []byte) string      { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
